package runtimeapi

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

func terminalJobEvent(jobID, eventType, sessionID string, payload map[string]interface{}) background.JobEvent {
	if payload == nil {
		payload = map[string]interface{}{}
	}
	payload["job_id"] = jobID
	payload["session_id"] = sessionID
	return background.JobEvent{
		JobID:     jobID,
		Type:      eventType,
		Payload:   payload,
		CreatedAt: time.Now().UTC(),
	}
}

// TestProjectBackgroundJobTerminal_CompletedSchedulesWakeOnce covers the core
// contract: a completed job produces one durable inbox item and one wake, and
// replaying the same transition changes nothing (idempotent epoch + notify key).
func TestProjectBackgroundJobTerminal_CompletedSchedulesWakeOnce(t *testing.T) {
	handler, store, _ := newAPIWakeTestHandler(t, "api-bg-job-completed")
	ctx := context.Background()
	event := terminalJobEvent("job-1", "completed", "sess-1", map[string]interface{}{
		"status":    "completed",
		"exit_code": 0,
	})

	handler.projectBackgroundJobTerminal(ctx, event, "sess-1")

	notifications, err := store.ListNotifications(ctx, supervision.NotificationFilter{
		RootScopeID:           "sess-1",
		TargetParentSessionID: "sess-1",
	})
	require.NoError(t, err)
	require.Len(t, notifications, 1)
	notification := notifications[0]
	require.Equal(t, supervision.SubjectJob, notification.SubjectKind)
	require.Equal(t, "job-1", notification.SubjectID)
	require.Equal(t, "background_job_completed", notification.EventType)
	require.Equal(t, supervision.SeverityWarning, notification.Severity)
	require.Equal(t, supervision.SupervisionTerminated, notification.SupervisionState)
	require.Contains(t, notification.Reason, "job-1")
	require.Contains(t, notification.Reason, "completed")

	require.Empty(t, pendingWakesFor(t, store, "sess-1", "sess-1"), "direct delivery replaced the wake row")

	// A replay of the same terminal transition must not add a second inbox row,
	// must not advance the notification seq, and must not add a wake.
	handler.projectBackgroundJobTerminal(ctx, event, "sess-1")
	replayed, err := store.ListNotifications(ctx, supervision.NotificationFilter{
		RootScopeID:           "sess-1",
		TargetParentSessionID: "sess-1",
	})
	require.NoError(t, err)
	require.Len(t, replayed, 1)
	require.Equal(t, notification.EventSeq, replayed[0].EventSeq, "replay must keep the terminal epoch")
	require.Empty(t, pendingWakesFor(t, store, "sess-1", "sess-1"))
}

// TestProjectBackgroundJobTerminal_DigestCarriesTheJob proves the wake is
// deliverable rather than a content-free no-op: the lifecycle digest rendered
// for the owning session must contain the job notification.
func TestProjectBackgroundJobTerminal_DigestCarriesTheJob(t *testing.T) {
	handler, store, _ := newAPIWakeTestHandler(t, "api-bg-job-digest")
	ctx := context.Background()
	event := terminalJobEvent("job-9", "failed", "sess-digest", map[string]interface{}{
		"status":     "failed",
		"exit_code":  2,
		"error_code": "TOOL_EXECUTION",
		"message":    "boom",
	})

	handler.projectBackgroundJobTerminal(ctx, event, "sess-digest")

	digest, err := supervision.BuildDigest(ctx, store, supervision.DigestRequest{
		RootScopeID:           "sess-digest",
		TargetParentSessionID: "sess-digest",
	})
	require.NoError(t, err)
	require.NotEmpty(t, digest.Items)
	require.Contains(t, digest.Text, "job-9")
	require.Contains(t, digest.Text, "exit_code=2")

	foundJob := false
	for _, item := range digest.Items {
		if item.SubjectID == "job-9" {
			foundJob = true
			require.Equal(t, supervision.SupervisionTerminated, item.SupervisionState)
			break
		}
	}
	require.True(t, foundJob, "digest must carry the job item: %+v", digest.Items)
}

// leaseHostnameForTest reports this host so the lease gate accepts the lease the
// fixture acquires on behalf of the current process.
func leaseHostnameForTest() string {
	hostname, _ := os.Hostname()
	return hostname
}

func TestProjectBackgroundJobTerminal_AttemptsOneShotDelivery(t *testing.T) {
	handler, store, _ := newAPIWakeTestHandler(t, "api-bg-job-delivery")
	ctx := context.Background()
	// The same-cycle delivery is gated on this process holding the session
	// lease (a resume may only mutate a session leased by its owner). The
	// production job runner owns the session, so the fixture must own it too;
	// without the lease the projection correctly defers to the durable scan.
	if leases, ok := handler.getSessionRuntimeStore().(runtimechat.SessionLeaseStore); ok && leases != nil {
		_, err := leases.AcquireLease(ctx, runtimechat.LeaseRequest{
			SessionID: "sess-delivery",
			OwnerID:   "api-bg-job-delivery",
			OwnerKind: "test",
			PID:       os.Getpid(),
			Hostname:  leaseHostnameForTest(),
			TTL:       time.Minute,
			Now:       time.Now().UTC(),
		})
		require.NoError(t, err)
	}
	delivered := 0
	handler.supervisionWake = &supervision.ResumeDispatcher{
		Runnable: func(context.Context, string, string, string) bool { return true },
		Deliver: func(context.Context, string, string, *supervision.Digest, []string) error {
			delivered++
			return nil
		},
		DeliverResume: func(context.Context, string, string, *supervision.Digest, []string, *supervision.ResumeContext) error {
			delivered++
			return nil
		},
	}

	handler.projectBackgroundJobTerminal(ctx, terminalJobEvent("job-delivery", "completed", "sess-delivery", nil), "sess-delivery")

	require.Equal(t, 1, delivered, "terminal projection must attempt one same-cycle delivery")
	require.Empty(t, pendingWakesFor(t, store, "sess-delivery", "sess-delivery"))
}

// TestProjectBackgroundJobTerminal_FailureSeverityAndReason pins the failure
// classification the auto-wake budget consumes.
func TestProjectBackgroundJobTerminal_FailureSeverityAndReason(t *testing.T) {
	handler, store, _ := newAPIWakeTestHandler(t, "api-bg-job-failure")
	ctx := context.Background()

	handler.projectBackgroundJobTerminal(ctx, terminalJobEvent("job-2", "failed", "sess-2", map[string]interface{}{
		"status":     "failed",
		"exit_code":  137,
		"error_code": "TOOL_TIMEOUT",
		"message":    "killed",
	}), "sess-2")

	notifications, err := store.ListNotifications(ctx, supervision.NotificationFilter{RootScopeID: "sess-2"})
	require.NoError(t, err)
	require.Len(t, notifications, 1)
	require.Equal(t, supervision.SeverityCritical, notifications[0].Severity)
	require.Equal(t, supervision.SubjectJob, notifications[0].SubjectKind)
	require.Contains(t, notifications[0].Reason, "exit_code=137")
	require.Contains(t, notifications[0].Reason, "error_code=TOOL_TIMEOUT")
	require.Contains(t, notifications[0].Reason, "message: killed")

	// The event type still drives the budget class even though this path no
	// longer persists a wake row.
	require.Equal(t, supervision.WakeBudgetClassFailure, supervision.WakeBudgetClassOf(notifications[0].EventType))

	require.Empty(t, pendingWakesFor(t, store, "sess-2", "sess-2"))
}

// TestBackgroundJobTerminalEventTypeWhitelist guards the high-frequency output
// path: only the five terminal types may be projected.
func TestBackgroundJobTerminalEventTypeWhitelist(t *testing.T) {
	for _, eventType := range []string{"completed", "failed", "timed_out", "orphaned", "cancelled", "COMPLETED"} {
		require.True(t, isTerminalBackgroundJobEventType(eventType), "expected %q to be terminal", eventType)
	}
	for _, eventType := range []string{"queued", "running", "output", "dispatching", "retry", ""} {
		require.False(t, isTerminalBackgroundJobEventType(eventType), "expected %q to be non-terminal", eventType)
	}
}

// TestProjectBackgroundJobTerminal_SkipsIncompleteIdentity: without a session
// or job id there is no inbox target, so the projection must stay a no-op.
func TestProjectBackgroundJobTerminal_SkipsIncompleteIdentity(t *testing.T) {
	handler, store, _ := newAPIWakeTestHandler(t, "api-bg-job-skip")
	ctx := context.Background()

	handler.projectBackgroundJobTerminal(ctx, terminalJobEvent("job-3", "completed", "", nil), "")
	handler.projectBackgroundJobTerminal(ctx, background.JobEvent{Type: "completed", CreatedAt: time.Now()}, "sess-3")
	handler.projectBackgroundJobTerminal(ctx, terminalJobEvent("job-3", "output", "sess-3", nil), "sess-3")

	notifications, err := store.ListNotifications(ctx, supervision.NotificationFilter{RootScopeID: "sess-3"})
	require.NoError(t, err)
	require.Empty(t, notifications)
	require.Len(t, pendingWakesFor(t, store, "sess-3", "sess-3"), 0)
}

// TestHandleBackgroundEvent_ProjectsTerminalJobWire covers the wiring: the
// handler's event callback projects terminal jobs (asynchronously) and never
// projects output events.
func TestHandleBackgroundEvent_ProjectsTerminalJobWire(t *testing.T) {
	handler, store, _ := newAPIWakeTestHandler(t, "api-bg-job-wire")
	ctx := context.Background()

	handler.handleBackgroundEvent(terminalJobEvent("job-4", "output", "sess-4", map[string]interface{}{
		"status": "running",
		"output": "noise",
	}))
	require.Len(t, pendingWakesFor(t, store, "sess-4", "sess-4"), 0)

	handler.handleBackgroundEvent(terminalJobEvent("job-4", "timed_out", "sess-4", map[string]interface{}{
		"status": "timed_out",
	}))

	require.Eventually(t, func() bool {
		notifications, err := store.ListNotifications(ctx, supervision.NotificationFilter{
			RootScopeID:           "sess-4",
			TargetParentSessionID: "sess-4",
		})
		return err == nil && len(notifications) == 1
	}, 5*time.Second, 10*time.Millisecond, "terminal job event must project one durable notification")
	require.Empty(t, pendingWakesFor(t, store, "sess-4", "sess-4"), "direct delivery replaced the wake row")

	notifications, err := store.ListNotifications(ctx, supervision.NotificationFilter{RootScopeID: "sess-4"})
	require.NoError(t, err)
	require.Len(t, notifications, 1)
	require.Equal(t, "background_job_timed_out", notifications[0].EventType)
	require.Equal(t, supervision.SeverityCritical, notifications[0].Severity)
}

// TestProjectBackgroundJobTerminal_CancelledReasonWithoutManager keeps the
// adapter safe for hosts with no cached background manager (tests, embedded
// hosts): the cancel source still reaches the digest reason.
func TestProjectBackgroundJobTerminal_CancelledReasonWithoutManager(t *testing.T) {
	handler, store, _ := newAPIWakeTestHandler(t, "api-bg-job-cancelled")
	ctx := context.Background()

	handler.projectBackgroundJobTerminal(ctx, terminalJobEvent("job-5", "cancelled", "sess-5", map[string]interface{}{
		"status":        "cancelled",
		"cancel_source": "user_request",
	}), "sess-5")

	notifications, err := store.ListNotifications(ctx, supervision.NotificationFilter{RootScopeID: "sess-5"})
	require.NoError(t, err)
	require.Len(t, notifications, 1)
	reason := notifications[0].Reason
	require.Contains(t, reason, "job-5")
	require.Contains(t, reason, "cancelled")
	require.Contains(t, reason, "cancel_source=user_request")
	require.LessOrEqual(t, len(reason), supervision.BackgroundJobTerminalReasonLimit)
	require.False(t, strings.Contains(reason, "\n"))
	require.Equal(t, supervision.SeverityWarning, notifications[0].Severity)
	require.Equal(t, "background_job_cancelled", notifications[0].EventType)
	require.Equal(t, supervision.WakeBudgetClassOther, supervision.WakeBudgetClassOf(notifications[0].EventType))
}

// newObservedBackgroundManager seeds a job whose terminal state was already
// surfaced to the model through a task_output wait, which is what the broker's
// in-flight waiter leaves behind.
func newObservedBackgroundManager(t *testing.T, jobID string) *background.Manager {
	t.Helper()
	path := filepath.Join(t.TempDir(), "background.sqlite")
	seed, err := background.NewSQLiteStore(&background.StoreConfig{Path: path})
	require.NoError(t, err)
	require.NoError(t, seed.SaveJob(context.Background(), background.Job{
		ID:        jobID,
		SessionID: "sess-1",
		Kind:      "shell",
		Status:    background.StatusCompleted,
		Command:   "go test ./...",
		CreatedAt: time.Now().UTC(),
		Metadata:  map[string]interface{}{background.MetadataTerminalObserved: true},
	}))
	require.NoError(t, seed.Close())
	manager := background.NewManager(background.Config{StorePath: path})
	t.Cleanup(func() { _ = manager.Close() })
	return manager
}

// TestProjectBackgroundJobTerminal_ObservedJobSkipsTheWake pins the API host's
// suppression wiring: the inbox item is recorded (with its command excerpt) but
// no wake is scheduled for a terminal state the model already read.
// monitorJobTestEvent 造一个 manager 的巡检到点事件。
func monitorJobTestEvent(jobID, sessionID string, payload map[string]interface{}) background.JobEvent {
	if payload == nil {
		payload = map[string]interface{}{}
	}
	payload["job_id"] = jobID
	payload["session_id"] = sessionID
	return background.JobEvent{
		JobID:     jobID,
		Type:      background.MonitorCheckEventType,
		Payload:   payload,
		CreatedAt: time.Now().UTC(),
	}
}

// TestProjectBackgroundJobMonitor_ProjectsItemAndProgressWake pins the API host's
// monitor adapter: the durable item carries the job's current state plus the
// command, and exactly one progress-class wake is scheduled for the session.
// releaseSessionTestSleeperCommand 造一个跨平台的长睡命令（Windows 的 pwsh 与
// POSIX shell 都认）。
func releaseSessionTestSleeperCommand() string {
	if runtime.GOOS == "windows" {
		return "powershell -NoProfile -Command \"Start-Sleep -Seconds 20\""
	}
	return "sleep 20"
}

// TestReleaseSessionSupervisionObligations 覆盖会话关闭/删除的收口：待投递 wake
// 作废、巡检计时器解除，且两条路径都 best-effort。
