package toolbroker

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	runtimeexecutor "github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/output"
)

func brokerInteractiveEchoCommand() string {
	switch runtimeexecutor.DefaultUserShell().Type {
	case runtimeexecutor.ShellTypePowerShell, runtimeexecutor.ShellTypePwsh:
		return `while ($null -ne ($line = [Console]::ReadLine())) { Write-Output ("echo:" + $line) }`
	}
	return `while IFS= read -r line; do printf 'echo:%s\n' "$line"; done`
}

func TestBrokerWriteStdinRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" && runtimeexecutor.DefaultUserShell().Type == runtimeexecutor.ShellTypeCmd {
		t.Skip("interactive stdin echo is not portable under cmd.exe")
	}
	ctx := context.Background()
	manager := background.NewManager(background.Config{LogDir: filepath.Join(t.TempDir(), "logs")})
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	broker := &Broker{Background: manager}

	raw, _, err := broker.Execute(ctx, "session-write-stdin", ToolJobStart, map[string]interface{}{
		"command":     brokerInteractiveEchoCommand(),
		"interactive": true,
	})
	require.NoError(t, err)
	result, ok := raw.(BackgroundTaskResult)
	require.True(t, ok)
	require.NotEmpty(t, result.JobID)

	out, metadata, err := broker.Execute(ctx, "session-write-stdin", ToolJobInput, map[string]interface{}{
		"job_id":        result.JobID,
		"chars":         "hello\n",
		"yield_time_ms": 5000,
	})
	require.NoError(t, err)
	rendered, ok := out.(map[string]interface{})
	require.True(t, ok)
	assert.Contains(t, rendered["output"], "echo:hello")
	assert.Equal(t, "output", metadata["wait_condition"])

	// Test the actual model boundary: the generic JSON reducer otherwise
	// returns only key names, hiding both stdout and the resume cursor.
	envelope, err := output.NewGateway(nil).Process(ctx, output.RawToolResult{
		SessionID: "session-write-stdin", ToolName: ToolJobInput, ToolCallID: "exchange",
		Content: out, Metadata: metadata,
	})
	require.NoError(t, err)
	body := output.RenderToolResultContentForModel(out, "", envelope)
	var visible background.TerminalReadResult
	require.NoError(t, json.Unmarshal([]byte(body), &visible), body)
	require.Equal(t, result.JobID, visible.JobID)
	require.Equal(t, rendered["output"], visible.Output)
	require.Equal(t, metadata["next_offset"], visible.NextOffset)
	require.Equal(t, "output", visible.WaitCondition)
	require.Equal(t, int64(len(visible.Output)), visible.NextOffset)

	_, err = manager.CloseTerminal(ctx, result.JobID)
	require.NoError(t, err)
	tail, _, err := broker.Execute(ctx, "session-write-stdin", ToolJobOutput, map[string]any{
		"job_id": visible.JobID, "offset": visible.NextOffset,
	})
	require.NoError(t, err)
	page := tail.(TaskOutputResult)
	require.NotContains(t, page.Output, "echo:hello")
	require.Equal(t, page.TotalOutputBytes, page.NextOffset)
	require.NotNil(t, page.ExitCode)
}

func TestJobInputCloseReturnsOutputWrittenAtEOF(t *testing.T) {
	if runtimeexecutor.DefaultUserShell().Type == runtimeexecutor.ShellTypeCmd {
		t.Skip("interactive stdin echo is not portable under cmd.exe")
	}
	ctx := t.Context()
	broker := newBackgroundTestBroker(t)
	raw, _, err := broker.Execute(ctx, "session-close", ToolJobStart, map[string]any{
		"command": brokerInteractiveEchoCommand() + "; echo after-eof; exit 7", "interactive": true,
	})
	require.NoError(t, err)
	id := raw.(BackgroundTaskResult).JobID
	// A resumed session may have the real job ID but no local alias.
	broker.SessionContextStore = &depthContextStore{}
	raw, meta, err := broker.Execute(ctx, "session-close", ToolJobInput, map[string]any{
		"job_id": id, "chars": "last\n", "close_stdin": true, "yield_time_ms": 250,
	})
	require.NoError(t, err)
	body := output.RenderToolResultContentForModel(raw, "", &output.Envelope{ToolName: ToolJobInput, Metadata: meta})
	var receipt background.TerminalReadResult
	require.NoError(t, json.Unmarshal([]byte(body), &receipt))
	require.Equal(t, id, receipt.JobID)
	require.Equal(t, id, meta["job_alias"])
	require.Contains(t, receipt.Output, "echo:last")
	require.Contains(t, receipt.Output, "after-eof")
	require.Equal(t, "completed", receipt.Status)
	require.True(t, receipt.Exited)
	require.Equal(t, "exit", receipt.WaitCondition)
	require.Equal(t, 7, meta["job_exit_code"])
	require.NotNil(t, receipt.ExitCode)
	require.Equal(t, 7, *receipt.ExitCode)
	require.EqualValues(t, len(receipt.Output), receipt.NextOffset)
	tail, _, err := broker.Execute(ctx, "session-close", ToolJobOutput, map[string]any{
		"job_id": receipt.JobID, "offset": receipt.NextOffset,
	})
	require.NoError(t, err)
	require.Empty(t, tail.(TaskOutputResult).Output)
	require.Equal(t, receipt.NextOffset, tail.(TaskOutputResult).TotalOutputBytes)
}

func TestJobInputEscapedPageResumesAtVisibleByte(t *testing.T) {
	text := strings.Repeat("中🙂<&\n\x00", 9000)
	exit := 7
	exchange := &background.TerminalReadResult{
		JobID: "job_real", Status: "completed", Exited: true, ExitCode: &exit,
		Output: text, Offset: 12, NextOffset: 12 + int64(len(text)), WaitCondition: "output",
	}
	raw, meta, err := jobInputResult("job_ref_1", exchange)
	require.NoError(t, err)
	envelope, err := output.NewGateway(nil).Process(t.Context(), output.RawToolResult{
		ToolName: ToolJobInput, ToolCallID: "input", Content: raw, Metadata: meta,
	})
	require.NoError(t, err)
	body := output.RenderToolResultContentForModel(raw, "", envelope)
	require.LessOrEqual(t, len(body), jobOutputBudget)
	var page TaskOutputResult
	require.NoError(t, json.Unmarshal([]byte(body), &page))
	require.Equal(t, "job_ref_1", page.JobID)
	require.Equal(t, "job_real", meta["job_id"])
	require.Equal(t, 7, meta["job_exit_code"])
	require.Equal(t, exchange.Offset, meta["job_output_start"])
	require.Equal(t, exchange.NextOffset, page.TotalOutputBytes)
	require.Less(t, page.NextOffset, page.TotalOutputBytes)
	require.Equal(t, page.NextOffset, meta["next_offset"])
	require.NotEmpty(t, page.Output)
	require.Equal(t, text[:page.NextOffset-exchange.Offset], page.Output)
	require.Contains(t, page.NextAction, "job_output")
}

func TestBrokerJobStartDifferentCommandWhileInteractiveIsBusyResult(t *testing.T) {
	if runtime.GOOS == "windows" && runtimeexecutor.DefaultUserShell().Type == runtimeexecutor.ShellTypeCmd {
		t.Skip("interactive stdin echo is not portable under cmd.exe")
	}
	ctx := context.Background()
	manager := background.NewManager(background.Config{LogDir: filepath.Join(t.TempDir(), "logs")})
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	broker := &Broker{Background: manager, SessionContextStore: &depthContextStore{}}

	raw, startMeta, err := broker.Execute(ctx, "session-busy", ToolJobStart, map[string]interface{}{
		"command":     brokerInteractiveEchoCommand(),
		"interactive": true,
	})
	require.NoError(t, err)
	first, ok := raw.(BackgroundTaskResult)
	require.True(t, ok)
	require.NotEmpty(t, first.JobID)

	rawBusy, metadata, err := broker.Execute(ctx, "session-busy", ToolJobStart, map[string]interface{}{
		"command":     "another-command --flag",
		"interactive": true,
	})
	require.NoError(t, err, "slot busy must be a content result, not a hard failure")
	busy, ok := rawBusy.(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, true, busy["busy"])
	require.NotEqual(t, startMeta["job_id"], first.JobID)
	require.Equal(t, startMeta["job_id"], metadata["occupying_job_id"])
	require.Equal(t, first.JobID, busy["job_id"])
	require.Equal(t, first.JobID, busy["occupying_job_id"])
	require.Contains(t, busy["next_action"], first.JobID)
	require.Equal(t, true, metadata["busy"])

	// 同命令重试仍幂等复用，且 already_open 对调用方显式可见。
	rawReuse, reuseMetadata, err := broker.Execute(ctx, "session-busy", ToolJobStart, map[string]interface{}{
		"command":     brokerInteractiveEchoCommand(),
		"interactive": true,
	})
	require.NoError(t, err)
	reused, ok := rawReuse.(BackgroundTaskResult)
	require.True(t, ok)
	require.Equal(t, first.JobID, reused.JobID)
	require.True(t, reused.AlreadyOpen)
	require.Equal(t, true, reuseMetadata["already_open"])
}

func TestBrokerWriteStdinOnOneShotJobIsContentResult(t *testing.T) {
	ctx := context.Background()
	manager := background.NewManager(background.Config{LogDir: filepath.Join(t.TempDir(), "logs")})
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	broker := &Broker{Background: manager}

	raw, _, err := broker.Execute(ctx, "session-one-shot", ToolJobStart, map[string]interface{}{
		"command": "echo ok",
	})
	require.NoError(t, err)
	result, ok := raw.(BackgroundTaskResult)
	require.True(t, ok)
	require.NotEmpty(t, result.JobID)

	out, metadata, err := broker.Execute(ctx, "session-one-shot", ToolJobInput, map[string]interface{}{
		"job_id": result.JobID,
		"chars":  "x\n",
	})
	require.NoError(t, err)
	rendered, ok := out.(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, false, rendered["ok"])
	assert.Equal(t, "NOT_INTERACTIVE", metadata["error_code"])
}
