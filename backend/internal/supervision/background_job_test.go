package supervision

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBackgroundJobTerminalDisposition(t *testing.T) {
	cases := map[string]struct {
		eventType   string
		severity    Severity
		state       SupervisionState
		schedulable bool
	}{
		"completed":   {"background_job_completed", SeverityWarning, SupervisionTerminated, true},
		"failed":      {"background_job_failed", SeverityCritical, SupervisionTerminated, true},
		"timed_out":   {"background_job_timed_out", SeverityCritical, SupervisionTimedOut, true},
		"orphaned":    {"background_job_orphaned", SeverityCritical, SupervisionOrphaned, true},
		"cancelled":   {"background_job_cancelled", SeverityWarning, SupervisionTerminated, true},
		"interrupted": {"background_job_interrupted", SeverityCritical, SupervisionTerminated, true},
		"expired":     {"background_job_expired", SeverityWarning, SupervisionTerminated, true},
		"abandoned":   {"background_job_abandoned", SeverityWarning, SupervisionTerminated, true},
		"FAILED":      {"background_job_failed", SeverityCritical, SupervisionTerminated, true},
		"running":     {"", "", "", false},
		"output":      {"", "", "", false},
		"":            {"", "", "", false},
	}
	for status, want := range cases {
		eventType, severity, state := BackgroundJobTerminalDisposition(status)
		require.Equal(t, want.eventType, eventType, "status %q", status)
		require.Equal(t, want.severity, severity, "status %q", status)
		require.Equal(t, want.state, state, "status %q", status)
		require.Equal(t, want.schedulable, IsTerminalBackgroundJobStatus(status), "status %q", status)
	}
}

// TestProjectBackgroundJobTerminal_SchedulesBudgetedWakeOnce pins the wake
// identity: one notification, one pending wake, and a replay with the same
// epoch changes nothing.
// TestProjectBackgroundJobTerminal_FailureClassesShareTheFailureBudget keeps
// the budget classification explicit, since it decides whether a job terminal
// wake can be starved by other failure wakes.
func TestProjectBackgroundJobTerminal_FailureClassesShareTheFailureBudget(t *testing.T) {
	require.Equal(t, WakeBudgetClassFailure, WakeBudgetClassOf("background_job_failed"))
	require.Equal(t, WakeBudgetClassFailure, WakeBudgetClassOf("background_job_timed_out"))
	require.Equal(t, WakeBudgetClassOther, WakeBudgetClassOf("background_job_completed"))
	require.Equal(t, WakeBudgetClassOther, WakeBudgetClassOf("background_job_cancelled"))
	require.Equal(t, WakeBudgetClassOther, WakeBudgetClassOf("background_job_orphaned"))
}

func TestFormatBackgroundJobTerminalReason(t *testing.T) {
	reason := FormatBackgroundJobTerminalReason(BackgroundJobTerminalInput{
		JobID:        "job-7",
		Status:       "timed_out",
		Command:      "sleep   600",
		ErrorCode:    "TOOL_TIMEOUT",
		Message:      "no output for 10m\nsecond line",
		CancelSource: "timeout",
	})
	require.Contains(t, reason, "background job job-7 timed_out")
	require.Contains(t, reason, "command: sleep 600")
	require.Contains(t, reason, "error_code=TOOL_TIMEOUT")
	require.Contains(t, reason, "message: no output for 10m second line")
	require.Contains(t, reason, "cancel_source=timeout")
	require.NotContains(t, reason, "\n")

	long := strings.Repeat("x", 500)
	reason = FormatBackgroundJobTerminalReason(BackgroundJobTerminalInput{JobID: "job-8", Status: "completed", Command: long})
	require.LessOrEqual(t, len([]rune(reason)), BackgroundJobTerminalReasonLimit)
	require.True(t, strings.HasSuffix(reason, "…"), "truncated reasons must be marked: %q", reason)
	require.LessOrEqual(t, strings.Count(reason, "command: "), 1)
}

// TestFormatBackgroundJobTerminalReason_RedactsCredentials pins the observed
// leak (2026-10-22): a job started through a remote wrapper carried
// `AICLI_REMOTE_TOKEN=...` in its command, and the preflight digest printed the
// token verbatim into the parent prompt.
func TestFormatBackgroundJobTerminalReason_RedactsCredentials(t *testing.T) {
	reason := FormatBackgroundJobTerminalReason(BackgroundJobTerminalInput{
		JobID:   "job-secret",
		Status:  "failed",
		Command: "wsl -d Ubuntu -- bash -lc 'exec env AICLI_REMOTE_TOKEN=0123456789abcdef API_KEY=sk-live-42 /tmp/aicli run'",
	})
	require.NotContains(t, reason, "0123456789abcdef", "the env token value must never reach the model")
	require.NotContains(t, reason, "sk-live-42", "flag/env secrets are redacted by key fragment")
	require.Contains(t, reason, "AICLI_REMOTE_TOKEN=***")
	require.Contains(t, reason, "API_KEY=***")
	require.Contains(t, reason, "wsl -d Ubuntu", "non-secret command context stays diagnosable")

	// Values are only redacted when the key looks like a secret: an ordinary
	// assignment must survive so the command stays recognizable.
	plain := FormatBackgroundJobTerminalReason(BackgroundJobTerminalInput{
		JobID: "job-plain", Status: "completed", Command: "env MODE=test go test ./...",
	})
	require.Contains(t, plain, "MODE=test")
}

// TestProjectBackgroundJobTerminal_ZeroEpochStaysIdempotent guards the host
// that forgets to pass an epoch: the projection must synthesize one instead of
// leaving SubjectVersion at 0 (which the store would reject or coalesce).
func TestProjectBackgroundJobTerminal_ZeroEpochStaysIdempotent(t *testing.T) {
	store := newTestStore(t, "background-job-zero-epoch")
	ctx := context.Background()
	notification, err := ProjectBackgroundJobTerminal(ctx, store, nil, BackgroundJobTerminalInput{
		RootScopeID:           "root-1",
		TargetParentSessionID: "parent-1",
		JobID:                 "job-1",
		Status:                "failed",
	})
	require.NoError(t, err)
	require.Greater(t, notification.SubjectVersion, int64(0))
	require.True(t, notification.SubjectVersion <= time.Now().UTC().UnixNano())
}

// TestProjectBackgroundJobTerminal_ObservedJobSkipsTheWake pins the
// suppression semantics: the durable inbox item is still recorded (the job
// outcome must never be lost), but no wake is scheduled because the model
// already holds the same evidence from a task_output wait.
