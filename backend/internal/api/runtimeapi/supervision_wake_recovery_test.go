package runtimeapi

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

func projectAPIWakeTestLifecycle(t *testing.T, handler *Handler, store supervision.Store, scheduler *supervision.WakeScheduler, root, parent, subject string) {
	t.Helper()
	_, err := supervision.ProjectLifecycle(context.Background(), store, scheduler, supervision.LifecycleProjection{
		RootScopeID:           root,
		TargetParentSessionID: parent,
		SubjectKind:           supervision.SubjectAgentRun,
		SubjectID:             subject,
		EventType:             supervision.WakeReasonLifecycleFailed,
		Severity:              supervision.SeverityCritical,
		SupervisionState:      supervision.SupervisionTerminated,
		Reason:                "durable recovery fixture",
	})
	require.NoError(t, err)
}

// TestAPIWakeRecoverySweepTurnsDurableRowIntoEdge pins the lost-edge recovery
// path: scheduling a durable wake does not itself notify the host, so the
// maintenance sweep must scan the wake table and enqueue the same dispatcher
// path an event edge would use.
func TestAPIWakeRecoverySweepTurnsDurableRowIntoEdge(t *testing.T) {
	handler, store, scheduler := newAPIWakeTestHandler(t, "api-wake-recovery-sweep")
	ctx := context.Background()
	projectAPIWakeTestLifecycle(t, handler, store, scheduler, "recovery-root", "recovery-parent", "recovery-child")

	var deliveries int
	handler.supervisionWakeMu.Lock()
	handler.supervisionWake = &supervision.ResumeDispatcher{
		Wakes:    scheduler,
		Runnable: func(context.Context, string, string, string) bool { return true },
		Deliver: func(context.Context, string, string, *supervision.Digest, []string) error {
			deliveries++
			return nil
		},
	}
	handler.supervisionWakeMu.Unlock()

	require.Equal(t, 1, handler.requestPendingSupervisionWakeDrains(ctx),
		"one durable target must produce one coalesced dispatcher edge")
	require.Eventually(t, func() bool { return deliveries == 1 }, 5*time.Second, 10*time.Millisecond)

	pending, err := store.ListWakePending(ctx, supervision.WakeFilter{
		RootScopeID:           "recovery-root",
		TargetParentSessionID: "recovery-parent",
	})
	require.NoError(t, err)
	require.Empty(t, pending)
}

// TestAPITurnEndWakeGateIncludesSubmittingRows pins the crash-window gate: a
// wake stranded in `submitting` is invisible to claimed_at IS NULL and would
// otherwise block the turn-end drain that exists to recover it.
func TestAPITurnEndWakeGateIncludesSubmittingRows(t *testing.T) {
	handler, store, scheduler := newAPIWakeTestHandler(t, "api-wake-turnend-submitting")
	ctx := context.Background()
	projectAPIWakeTestLifecycle(t, handler, store, scheduler, "turnend-root", "turnend-parent", "turnend-child")

	pending, err := store.ListWakePending(ctx, supervision.WakeFilter{
		RootScopeID:           "turnend-root",
		TargetParentSessionID: "turnend-parent",
	})
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.NoError(t, store.MarkWakeDeliverySubmitting(ctx, []string{pending[0].WakeID}, false))

	require.True(t, handler.apiTurnEndWakeDrainAllowed(ctx, "turnend-root", "turnend-parent"),
		"a submitting lifecycle wake must reopen the turn-end recovery gate")

	// An accepted prompt without a marker repair is already in flight and must
	// not authorize a duplicate turn.
	require.NoError(t, store.MarkWakeDeliveryAccepted(ctx, []string{pending[0].WakeID}, false))
	require.False(t, handler.apiTurnEndWakeDrainAllowed(ctx, "turnend-root", "turnend-parent"))
}
