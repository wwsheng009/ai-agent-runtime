package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestProjectLifecycleReplayDoesNotReopenResolvedDecision(t *testing.T) {
	store := newTestStore(t, "supervision-projection-replay-monotonic")
	ctx := context.Background()
	event := LifecycleProjection{
		RootScopeID:           "root-1",
		TargetParentSessionID: "parent-1",
		SubjectKind:           SubjectAgentRun,
		SubjectID:             "batch-1",
		SubjectVersion:        3,
		EventType:             "subagent.batch.failed",
		Severity:              SeverityCritical,
		SupervisionState:      SupervisionBlocked,
		Reason:                "provider unavailable",
		ResolutionState:       ResolutionUnresolved,
	}

	first, err := ProjectLifecycle(ctx, store, event)
	require.NoError(t, err)
	acknowledged, err := store.AcknowledgeNotification(ctx, first.NotificationID, time.Now().UTC(), first.Version)
	require.NoError(t, err)
	require.True(t, acknowledged)

	afterAck, err := store.GetNotification(ctx, first.NotificationID)
	require.NoError(t, err)
	resolved, err := store.ResolveNotification(ctx, first.NotificationID, ResolutionClosed, time.Now().UTC(), afterAck.Version)
	require.NoError(t, err)
	require.True(t, resolved)

	replayed, err := ProjectLifecycle(ctx, store, event)
	require.NoError(t, err)
	require.Equal(t, first.NotificationID, replayed.NotificationID)
	require.Equal(t, DecisionAcknowledged, replayed.DecisionState)
	require.Equal(t, ResolutionClosed, replayed.ResolutionState)
}

func TestProjectLifecycleCriticalDeliveryHonorsNotifiedMarker(t *testing.T) {
	store := newTestStore(t, "supervision-projection-notified-marker")
	ctx := context.Background()
	event := LifecycleProjection{
		RootScopeID:           "root-notified",
		TargetParentSessionID: "parent-notified",
		SubjectKind:           SubjectAgentRun,
		SubjectID:             "run-notified",
		SubjectVersion:        1,
		EventType:             "progress_stalled",
		Severity:              SeverityCritical,
		SupervisionState:      SupervisionStalled,
		Reason:                "no progress",
	}
	deliveries := 0
	deliver := func(context.Context, Notification, WakeRequest) (bool, error) {
		deliveries++
		return true, nil
	}

	first, err := ProjectLifecycleWithCriticalDelivery(ctx, store, event, deliver)
	require.NoError(t, err)
	require.Equal(t, 1, deliveries)

	// The host accepts the delivery and writes the durable marker. Re-projecting
	// the same event_seq must not run the resume/nudge path again.
	marked, err := store.MarkNotificationNotified(ctx, first.NotificationID, first.EventSeq, time.Now().UTC())
	require.NoError(t, err)
	require.True(t, marked)
	_, err = ProjectLifecycleWithCriticalDelivery(ctx, store, event, deliver)
	require.NoError(t, err)
	require.Equal(t, 1, deliveries, "an accepted event_seq must be delivered once")

	// A newer event gets a new event_seq and is due again.
	event.SubjectVersion++
	_, err = ProjectLifecycleWithCriticalDelivery(ctx, store, event, deliver)
	require.NoError(t, err)
	require.Equal(t, 2, deliveries, "a newer event_seq must not be suppressed by the old marker")
}

func TestProjectAgentCompletionIdentityDistinguishesReusedChildRuns(t *testing.T) {
	store := newTestStore(t, "supervision-agent-completion-identity")
	ctx := context.Background()
	root := "root-child-identity"
	parent := "parent-child-identity"
	child := "child-reused"

	first, err := ProjectAgentCompletionWithIdentity(
		ctx, store, root, parent, child, "completed", "session_end",
		AgentCompletionIdentity{
			ParentTurnID:    "turn-1",
			ParentEpisodeID: "ep-1",
			TerminalEventID: "run-1",
			CompletionRef:   "mailbox-run-1",
		},
	)
	require.NoError(t, err)
	second, err := ProjectAgentCompletionWithIdentity(
		ctx, store, root, parent, child, "completed", "session_end",
		AgentCompletionIdentity{
			ParentTurnID:    "turn-2",
			ParentEpisodeID: "ep-2",
			TerminalEventID: "run-2",
			CompletionRef:   "mailbox-run-2",
		},
	)
	require.NoError(t, err)
	require.NotEqual(t, first.NotificationID, second.NotificationID,
		"a resumed child session's second completion must not collapse into the first row")
	require.NotEqual(t, first.EventSeq, second.EventSeq)
	for _, notification := range []Notification{first, second} {
		stored, err := store.GetNotification(ctx, notification.NotificationID)
		require.NoError(t, err)
		require.Equal(t, notification.DiagnosticRef, stored.DiagnosticRef)
	}
	require.Equal(t, "mailbox-run-1", first.DiagnosticRef)
	require.Equal(t, "mailbox-run-2", second.DiagnosticRef)
}
