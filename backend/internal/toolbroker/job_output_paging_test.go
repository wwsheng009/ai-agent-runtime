package toolbroker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/output"
)

func TestJobOutputPagesRebuildEscapedLogAfterRendering(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db := filepath.Join(dir, "jobs.db")
	logPath := filepath.Join(dir, "job_page.log")
	full := "中" + strings.Repeat("文", 12000) + strings.Repeat("\x00<&\"\\\n", 7000) + "FINAL: 通过"
	require.NoError(t, os.WriteFile(logPath, []byte(full), 0o600))
	store, err := background.NewSQLiteStore(&background.StoreConfig{Path: db})
	require.NoError(t, err)
	now, exit := time.Now().UTC(), 0
	job := background.Job{
		ID: "job_page", SessionID: "owner", Command: "echo test", Kind: "shell", LogPath: logPath,
		Status: background.StatusCompleted, CreatedAt: now, FinishedAt: &now, ExitCode: &exit,
	}
	require.NoError(t, store.SaveJob(ctx, job))
	require.NoError(t, store.Close())
	manager := background.NewManager(background.Config{StorePath: db, LogDir: dir})
	defer manager.Close()
	broker := &Broker{Background: manager}

	var rebuilt strings.Builder
	for i := 0; rebuilt.Len() < len(full); i++ {
		args := map[string]any{"job_id": job.ID, "offset": rebuilt.Len()}
		switch i {
		case 0:
			args["limit"] = 1
		case 1:
			args["limit"] = 1 << 30
			args["wait"] = "exit"
		}
		raw, meta, err := broker.Execute(ctx, job.SessionID, ToolJobOutput, args)
		require.NoError(t, err)
		require.Equal(t, exit, meta["job_exit_code"])
		envelope, err := output.NewGateway(nil).Process(ctx, output.RawToolResult{
			SessionID: job.SessionID, ToolName: ToolJobOutput, ToolCallID: "read", Content: raw, Metadata: meta,
		})
		require.NoError(t, err)
		body := output.RenderToolResultContentForModel(raw, "", envelope)
		require.LessOrEqual(t, len(body), jobOutputBudget)
		var page TaskOutputResult
		require.NoError(t, json.Unmarshal([]byte(body), &page))
		require.Contains(t, body, `"waited_ms"`)
		if i == 1 {
			require.Equal(t, "exit", page.WaitCondition)
			require.Equal(t, meta["waited_ms"], page.WaitedMs)
		} else {
			require.Equal(t, "immediate", page.WaitCondition)
			require.Zero(t, page.WaitedMs)
		}
		require.NotEmpty(t, page.Output)
		require.True(t, utf8.ValidString(raw.(TaskOutputResult).Output))
		if i == 0 {
			require.Equal(t, "中", page.Output)
		}
		rebuilt.WriteString(page.Output)
		require.Equal(t, int64(rebuilt.Len()), page.NextOffset)
		require.Equal(t, page.NextOffset, meta["next_offset"])
		require.Equal(t, int64(len(full)), page.TotalOutputBytes)
	}
	require.Equal(t, full, rebuilt.String())
}

func TestJobOutputWaitsForCompleteUTF8AtLiveEOF(t *testing.T) {
	const full = "a中🙂b"
	var rebuilt strings.Builder
	for end := 1; end <= len(full); end++ {
		page := TaskOutputResult{
			Status: "running", Output: full[rebuilt.Len():end],
			NextOffset: int64(end), TotalOutputBytes: int64(end),
		}
		require.NoError(t, fitJobOutputPage(&page, 1))
		require.True(t, utf8.ValidString(page.Output))
		rebuilt.WriteString(page.Output)
		require.EqualValues(t, rebuilt.Len(), page.NextOffset)
		if !utf8.ValidString(full[:end]) {
			require.Empty(t, page.Output)
			require.Less(t, page.NextOffset, page.TotalOutputBytes)
		}
	}
	require.Equal(t, full, rebuilt.String())

	// A genuinely malformed final byte at a terminal EOF must not stall.
	page := TaskOutputResult{Status: "completed", Output: "\xe4", NextOffset: 1, TotalOutputBytes: 1}
	require.NoError(t, fitJobOutputPage(&page, 1))
	require.EqualValues(t, 1, page.NextOffset)
}
