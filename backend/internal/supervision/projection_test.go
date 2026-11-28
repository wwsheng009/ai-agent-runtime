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

	first, err := ProjectLifecycle(ctx, store, nil, event)
	require.NoError(t, err)
	acknowledged, err := store.AcknowledgeNotification(ctx, first.NotificationID, time.Now().UTC(), first.Version)
	require.NoError(t, err)
	require.True(t, acknowledged)

	afterAck, err := store.GetNotification(ctx, first.NotificationID)
	require.NoError(t, err)
	resolved, err := store.ResolveNotification(ctx, first.NotificationID, ResolutionClosed, time.Now().UTC(), afterAck.Version)
	require.NoError(t, err)
	require.True(t, resolved)

	replayed, err := ProjectLifecycle(ctx, store, nil, event)
	require.NoError(t, err)
	require.Equal(t, first.NotificationID, replayed.NotificationID)
	require.Equal(t, DecisionAcknowledged, replayed.DecisionState)
	require.Equal(t, ResolutionClosed, replayed.ResolutionState)
}

func TestProjectLifecycleReplayDoesNotWakeAcknowledgedParent(t *testing.T) {
	store := newTestStore(t, "supervision-projection-replay-no-wake")
	wakes := NewWakeScheduler(store, WakeSchedulerConfig{})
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

	first, err := ProjectLifecycle(ctx, store, wakes, event)
	require.NoError(t, err)
	pending, err := store.ListWakePending(ctx, WakeFilter{RootScopeID: "root-1"})
	require.NoError(t, err)
	require.Len(t, pending, 1, "a new critical decision must wake the parent")
	require.NoError(t, store.ResolveWakePending(ctx, pending[0].WakeID))

	acknowledged, err := store.AcknowledgeNotification(ctx, first.NotificationID, time.Now().UTC(), first.Version)
	require.NoError(t, err)
	require.True(t, acknowledged)

	replayed, err := ProjectLifecycle(ctx, store, wakes, event)
	require.NoError(t, err)
	require.Equal(t, DecisionAcknowledged, replayed.DecisionState)
	require.Equal(t, ResolutionUnresolved, replayed.ResolutionState)

	pending, err = store.ListWakePending(ctx, WakeFilter{RootScopeID: "root-1"})
	require.NoError(t, err)
	require.Empty(t, pending, "acknowledged idempotent replay must not schedule another parent turn")
}

func TestProjectAgentCompletionIdentityDistinguishesReusedChildRuns(t *testing.T) {
	store := newTestStore(t, "supervision-agent-completion-identity")
	ctx := context.Background()
	root := "root-child-identity"
	parent := "parent-child-identity"
	child := "child-reused"

	first, err := ProjectAgentCompletionWithIdentity(
		ctx, store, nil, root, parent, child, "completed", "session_end",
		AgentCompletionIdentity{
			ParentTurnID:    "turn-1",
			ParentEpisodeID: "ep-1",
			TerminalEventID: "run-1",
		},
	)
	require.NoError(t, err)
	second, err := ProjectAgentCompletionWithIdentity(
		ctx, store, nil, root, parent, child, "completed", "session_end",
		AgentCompletionIdentity{
			ParentTurnID:    "turn-2",
			ParentEpisodeID: "ep-2",
			TerminalEventID: "run-2",
		},
	)
	require.NoError(t, err)
	require.NotEqual(t, first.NotificationID, second.NotificationID,
		"a resumed child session's second completion must not collapse into the first row")
	require.NotEqual(t, first.EventSeq, second.EventSeq)
}

func TestProjectAgentCompletionWakeCarriesParentIdentity(t *testing.T) {
	store := newTestStore(t, "supervision-agent-completion-wake-identity")
	wakes := NewWakeScheduler(store, WakeSchedulerConfig{})
	ctx := context.Background()
	_, err := ProjectAgentCompletionWithIdentity(
		ctx, store, wakes, "root-child-wake", "parent-child-wake", "child-failed", "failed", "session_end",
		AgentCompletionIdentity{
			ParentTurnID:    "turn-child-wake",
			ParentEpisodeID: "ep-child-wake",
			TerminalEventID: "run-failed",
		},
	)
	require.NoError(t, err)
	pending, err := store.ListWakePending(ctx, WakeFilter{
		RootScopeID:           "root-child-wake",
		TargetParentSessionID: "parent-child-wake",
		UnclaimedOnly:         true,
	})
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, "turn-child-wake", pending[0].ParentTurnID)
	require.Equal(t, "ep-child-wake", pending[0].ParentEpisodeID)
	require.Equal(t, "turn-child-wake", pending[0].TurnID)
}

func TestProjectAgentCompletionCarriesRequiredAdmissionPolicy(t *testing.T) {
	store := newTestStore(t, "supervision-agent-completion-policy")
	wakes := NewWakeScheduler(store, WakeSchedulerConfig{})
	ctx := context.Background()

	_, err := ProjectAgentCompletion(ctx, store, wakes, "root-1", "parent-1", "child-1", "failed", "session_end")
	require.NoError(t, err)
	pending, err := store.ListWakePending(ctx, WakeFilter{
		RootScopeID:           "root-1",
		TargetParentSessionID: "parent-1",
		UnclaimedOnly:         true,
	})
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, "required", pending[0].FinalizationPolicy)
	require.Equal(t, "child-1", pending[0].ObligationID)
}
