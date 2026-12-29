package tools

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/output"
	"github.com/wwsheng009/ai-agent-runtime/internal/shelljob"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

type pagedShellRuntime struct {
	fakeShellJobRuntime
	raw   string
	reads []int64
}

func (r *pagedShellRuntime) ReadShell(_ context.Context, _ string, offset int64, limit int) (ShellJobOutput, error) {
	r.reads = append(r.reads, offset)
	total := int64(len(r.raw))
	end := min(total, offset+int64(limit))
	return ShellJobOutput{Output: r.raw[offset:end], NextOffset: end, TotalOutputBytes: total, Status: "completed"}, nil
}

func TestBashJobFirstLargeCaptureSeeksRealTail(t *testing.T) {
	raw := "BEGIN\n" + strings.Repeat("长日志", 140000) + "FINAL: 失败\n"
	for _, withStore := range []bool{false, true} {
		t.Run(fmt.Sprintf("store=%v", withStore), func(t *testing.T) {
			ctx := toolctx.WithSessionID(context.Background(), "owner")
			if withStore {
				ctx = artifactReadContext(newArtifactReadTestStore(t), "owner")
			}
			runtime := &pagedShellRuntime{raw: raw}
			tool := NewBashTool()
			tool.SetShellJobRuntime(runtime)
			result, err := tool.Execute(ctx, map[string]any{"command": "echo test"})
			require.NoError(t, err)
			require.True(t, result.Success, result.Error)
			require.False(t, runtime.forgotten)
			require.Len(t, runtime.reads, 2)
			require.Greater(t, runtime.reads[1], int64(len(raw)-shellOutputBudgetBytes))
			require.LessOrEqual(t, len(result.Content), shellOutputBudgetBytes)
			require.True(t, utf8.ValidString(result.Content))
			require.Contains(t, result.Content, "BEGIN")
			require.True(t, strings.HasSuffix(result.Content, "FINAL: 失败\n"))
			require.NotContains(t, result.Content, "artifact_read")
			require.NotContains(t, result.Metadata, "artifact_source_id")
			require.Equal(t, false, result.Metadata["output_capture_complete"])
			require.Equal(t, int64(len(raw)), result.Metadata["total_output_bytes"])
			cursor := result.Metadata["job_output_offset"].(int64)
			require.Equal(t, cursor, result.Metadata["next_offset"])
			require.Equal(t, true, result.Metadata["is_truncated"])
			require.Contains(t, result.Content, raw[:cursor]+"\n[output window:")
			require.Contains(t, result.Content, fmt.Sprintf("job_output job_id=job_fake offset=%d", cursor))
		})
	}
}

func TestBashJobFirstArchiveBeforeForget(t *testing.T) {
	for _, broken := range []bool{false, true} {
		t.Run(fmt.Sprintf("store_closed=%v", broken), func(t *testing.T) {
			store := newArtifactReadTestStore(t)
			ctx := artifactReadContext(store, "owner")
			if broken {
				require.NoError(t, store.Close())
			}
			raw := "BEGIN\n" + strings.Repeat("x", 40<<10) + "FINAL"
			runtime := &pagedShellRuntime{raw: raw}
			tool := NewBashTool()
			tool.SetShellJobRuntime(runtime)
			result, err := tool.Execute(ctx, map[string]any{"command": "echo test"})
			require.NoError(t, err)
			require.True(t, result.Success)
			require.Equal(t, !broken, runtime.forgotten)
			if broken {
				require.Contains(t, result.Metadata, "artifact_error")
				require.NotContains(t, result.Metadata, "artifact_id")
				cursor := result.Metadata["next_offset"].(int64)
				require.Contains(t, result.Content, raw[:cursor]+"\n[output window:")
				require.Contains(t, result.Content, fmt.Sprintf("job_output job_id=job_fake offset=%d", cursor))
				require.True(t, strings.HasSuffix(result.Content, "FINAL"))
				return
			}
			id := result.Metadata["artifact_id"].(string)
			record, err := store.Get(ctx, id)
			require.NoError(t, err)
			require.True(t, strings.HasSuffix(record.Content, raw))
			env, err := output.NewGateway(store).Process(ctx, output.RawToolResult{
				SessionID: "owner", ToolName: "shell", Content: result.Content,
				Metadata: map[string]any{"tool_metadata": result.Metadata},
			})
			require.NoError(t, err)
			require.Empty(t, env.ArtifactIDs)
			body := output.RenderToolResultContentForModel(result.Content, "", env)
			require.LessOrEqual(t, len(body), shellOutputBudgetBytes)
			require.Contains(t, body, "FINAL")
			require.Contains(t, body, id)
		})
	}
}

func TestBashJobFirstSmallCapRetainsReadableJob(t *testing.T) {
	manager := background.NewManager(background.Config{LogDir: t.TempDir(), MaxOutputBytes: 8})
	defer manager.Close()
	ctx := artifactReadContext(newArtifactReadTestStore(t), "owner")
	tool := NewBashTool()
	tool.SetShellJobRuntime(shelljob.NewManagerRuntime(manager))
	raw := "BEGIN-" + strings.Repeat("1234567890", 12) + "-FINAL"
	result, err := tool.Execute(ctx, map[string]any{"command": "echo " + raw, "output_bytes_cap": 32})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Contains(t, result.Content, "BEGIN-")
	require.Contains(t, result.Content, "-FINAL")
	jobID := result.Metadata["job_id"].(string)
	require.Contains(t, result.Content, "job_output job_id="+jobID+" offset=16")
	page, err := manager.ReadOutput(ctx, background.TaskOutputArgs{JobID: jobID, Offset: 16, Limit: 80})
	require.NoError(t, err)
	require.Equal(t, raw[16:96], page.Output)
	require.Equal(t, int64(96), page.NextOffset)
	require.Zero(t, page.OutputBaseOffset, "the log survives ring eviction")
}
