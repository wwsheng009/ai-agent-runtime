package agentmailboxadapter

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/outputdrain"
	"github.com/wwsheng009/ai-agent-runtime/internal/shelljob"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

func TestBackgroundJobReportCreatesTerminalMailboxMessage(t *testing.T) {
	finished := time.Now().UTC()
	exit := 0
	job := background.Job{
		ID:           "job-1",
		SessionID:    "session-1",
		Command:      "go test ./...",
		Status:       background.StatusCompleted,
		ExitCode:     &exit,
		FinishedAt:   &finished,
		StateVersion: 3,
		Metadata: map[string]interface{}{
			background.JobMetadataParentSessionID:    "session-1",
			background.JobMetadataParentTurnID:       "turn-1",
			background.JobMetadataFinalizationPolicy: string(background.JobPolicyRequired),
		},
	}

	message, ok, err := BackgroundJobReport(job, "ok\n")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, agentmailbox.KindTerminal, message.Kind)
	require.Equal(t, agentmailbox.StatusCompleted, message.Status)
	require.Equal(t, "job-1", message.TaskID)
	require.Equal(t, "session-1", message.ParentSessionID)
	require.Equal(t, "turn-1", message.OriginTurnID)
	require.Contains(t, message.Summary, "go test ./...")
	require.Contains(t, message.Summary, "exit_code: 0")
	require.Equal(t, "ok", message.ResultBody)
	require.Equal(t, "background_job:job-1", message.ResultRef)
}

func TestBackgroundJobReportSkipsNonTerminalJob(t *testing.T) {
	_, ok, err := BackgroundJobReport(background.Job{ID: "job-1", Status: background.StatusRunning}, "")
	require.NoError(t, err)
	require.False(t, ok)
}

func TestRequiredJobsOnlyExposeCommandNamesAndLivePromotionDeadlines(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "jobs.sqlite")
	manager := background.NewManager(background.Config{StorePath: path})
	t.Cleanup(func() { _ = manager.Close() })
	store, err := background.NewSQLiteStore(&background.StoreConfig{Path: path})
	require.NoError(t, err)
	defer store.Close()
	now := time.Now().UTC()
	until := now.Add(background.PromotedShellWaitBudget)
	save := func(id, command, turn string, status background.JobStatus, promoted bool) {
		md := map[string]any{
			background.JobMetadataParentSessionID: "parent", background.JobMetadataParentTurnID: turn,
			background.JobMetadataFinalizationPolicy: "required",
		}
		if promoted {
			md[background.JobMetadataShellWaitUntil] = until.Format(time.RFC3339Nano)
		}
		require.NoError(t, store.SaveJob(ctx, background.Job{
			ID: id, SessionID: "parent", Status: status, Command: command, Metadata: md,
			CreatedAt: now.Add(-time.Minute), StartedAt: &now,
		}))
	}
	save("shell", "du -sh /private | sort -h", "turn", background.StatusRunning, true)
	save("explicit", "TOKEN=private ./run", "turn", background.StatusRunning, false)
	save("done", "/private/run", "turn", background.StatusCompleted, true)
	save("different", "other", "previous", background.StatusRunning, true)
	jobs, err := requiredJobs(ctx, manager, "parent", "turn")
	require.NoError(t, err)
	require.Len(t, jobs, 3)
	for _, job := range jobs {
		switch job.ID {
		case "shell":
			require.Equal(t, "du", job.CommandName)
			require.True(t, job.StartedAt.Equal(now))
			require.True(t, job.WaitUntil.Equal(until))
		case "explicit", "done":
			require.Empty(t, job.CommandName)
			require.Zero(t, job.WaitUntil)
		default:
			t.Fatalf("foreign job: %s", job.ID)
		}
	}
}

func TestBackgroundJobReportSQLiteReplay(t *testing.T) {
	ctx := toolctx.WithJobMailbox(toolctx.WithSessionID(context.Background(), "parent"), "parent", "turn", "episode")
	dir := t.TempDir()
	box, err := agentmailbox.OpenSQLiteStore(filepath.Join(dir, "mail.sqlite"))
	require.NoError(t, err)
	defer box.Close()
	terminal := make(chan background.JobEvent, 1)
	cfg := background.Config{
		StorePath: filepath.Join(dir, "jobs.sqlite"), LogDir: filepath.Join(dir, "logs"),
		EventHandler: func(event background.JobEvent) {
			if background.IsTerminalStatus(background.JobStatus(event.Type)) {
				terminal <- event
			}
		},
	}
	manager := background.NewManager(cfg)
	t.Cleanup(func() { _ = manager.Close() })
	run, err := shelljob.Execute(ctx, shelljob.NewManagerRuntime(manager), shelljob.Request{
		SessionID: "parent", Command: "echo promoted-shell", Workdir: dir, WaitTimeout: time.Nanosecond,
	})
	require.NoError(t, err)
	require.True(t, run.Required)
	// WaitJob and output_drain can both be visible before the terminal CAS
	// increments StateVersion. Project at the same barrier as the live host.
	select {
	case event := <-terminal:
		require.Equal(t, run.JobID, event.JobID)
		require.Equal(t, string(background.StatusCompleted), event.Type)
	case <-time.After(20 * time.Second):
		t.Fatal("missing terminal job event")
	}
	live, err := manager.GetJob(ctx, run.JobID)
	require.NoError(t, err)
	require.NotNil(t, live)
	require.IsType(t, outputdrain.Ledger{}, live.Metadata["output_drain"])
	tail, available, err := manager.ReadOutputTail(ctx, run.JobID, agentmailbox.DefaultMaxResultBodyBytes)
	require.NoError(t, err)
	require.True(t, available)
	first, ok, err := BackgroundJobReport(*live, tail)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "promoted-shell", first.ResultBody)
	require.False(t, first.Partial)
	require.NoError(t, DeliverBackgroundJobReport(ctx, box, manager, *live))
	pending, err := box.ListPendingMessages(ctx, time.Now().UTC(), 10)
	require.NoError(t, err)
	require.Len(t, pending, 1)

	require.NoError(t, manager.Close())
	manager = background.NewManager(cfg)
	rows, err := manager.ListJobs(ctx, background.JobFilter{SessionID: "parent"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.IsType(t, map[string]interface{}{}, rows[0].Metadata["output_drain"])
	require.NotEmpty(t, rows[0].Metadata[background.JobMetadataShellWaitUntil])
	recoveredTail, available, err := manager.ReadOutputTail(ctx, run.JobID, agentmailbox.DefaultMaxResultBodyBytes)
	require.NoError(t, err)
	require.True(t, available)
	replay, ok, err := BackgroundJobReport(rows[0], recoveredTail)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, first.MessageID, replay.MessageID)
	require.NoError(t, DeliverBackgroundJobReport(ctx, box, manager, rows[0]))
	require.True(t, agentmailbox.SameMessagePayload(first, replay))
	pending, err = box.ListPendingMessages(ctx, time.Now().UTC(), 10)
	require.NoError(t, err)
	require.Len(t, pending, 1)
}

func TestBackgroundJobReportTailBoundaries(t *testing.T) {
	const limit = agentmailbox.DefaultMaxResultBodyBytes
	finished := time.Now().UTC()
	for _, tc := range []struct {
		name, output string
		absorbed     int
		partial      bool
	}{
		{"blank lines", "", 6, false},
		{"exact fit", strings.Repeat("x", limit), limit, false},
		{"trimmed CRLF", strings.Repeat("x", limit-2), limit, false},
		{"trimmed clipped tail", "done", limit + 1, true},
		{"oversize UTF8", strings.Repeat("汉", limit) + "判定", 3*limit + 6, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := background.Job{ID: "job", SessionID: "s", Status: background.StatusCompleted, FinishedAt: &finished,
				Metadata: map[string]any{"output_drain": outputdrain.Ledger{Version: 1, AbsorbedBytes: int64(tc.absorbed)}}}
			msg, ok, err := BackgroundJobReport(job, tc.output)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, tc.partial, msg.Partial)
			require.LessOrEqual(t, len(msg.ResultBody), limit)
			require.True(t, utf8.ValidString(msg.ResultBody))
			require.True(t, strings.HasSuffix(tc.output, msg.ResultBody))
			raw, err := json.Marshal(job.Metadata)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(raw, &job.Metadata))
			replay, _, err := BackgroundJobReport(job, tc.output)
			require.NoError(t, err)
			require.True(t, agentmailbox.SameMessagePayload(msg, replay))
		})
	}
}

func TestBackgroundJobReportMarksTailAsPartial(t *testing.T) {
	exit := 0
	job := background.Job{
		ID:        "job-tail",
		SessionID: "session-1",
		Status:    background.StatusCompleted,
		ExitCode:  &exit,
		Metadata: map[string]interface{}{
			"output_drain": map[string]interface{}{
				"absorbed_bytes": float64(agentmailbox.DefaultMaxResultBodyBytes + 100),
			},
		},
	}

	message, ok, err := BackgroundJobReport(job, strings.Repeat("x", agentmailbox.DefaultMaxResultBodyBytes))
	require.NoError(t, err)
	require.True(t, ok)
	require.True(t, message.Partial, "a bounded output tail must be marked partial")
}

func TestBackgroundJobReportExposesNonZeroProcessExit(t *testing.T) {
	exit := 2
	job := background.Job{
		ID:        "job-exit",
		SessionID: "session-1",
		Command:   "go test ./...",
		Status:    background.StatusCompleted,
		ExitCode:  &exit,
	}

	message, ok, err := BackgroundJobReport(job, "failure output")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, agentmailbox.StatusCompleted, message.Status,
		"process termination remains a completed job lifecycle state")
	require.Equal(t, "non_zero_exit", message.ErrorClass)
	require.Contains(t, message.Summary, "exit_code: 2")
}
