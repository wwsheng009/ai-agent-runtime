package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPruneNotificationsKeepsLatestCompletionAndUnresolvedRows(t *testing.T) {
	store := newTestStore(t, "notification-retention")
	ctx := context.Background()
	root := "root-retention"
	parent := "parent-retention"

	// child-a: running marker followed by a newer closed success row. The
	// running marker is resolved but superseded, so it is eligible.
	_, err := ProjectAgentSessionRunning(ctx, store, root, parent, "child-a", AgentCompletionIdentity{
		ParentTurnID: "turn-a", ParentEpisodeID: "ep-a", TerminalEventID: "run-a-start",
	})
	require.NoError(t, err)
	_, err = ProjectAgentCompletionWithIdentity(ctx, store, nil, root, parent, "child-a", "completed", "session_end", AgentCompletionIdentity{
		ParentTurnID: "turn-a", ParentEpisodeID: "ep-a", TerminalEventID: "run-a-done",
	})
	require.NoError(t, err)

	// child-b: unresolved failure row must never be pruned.
	_, err = ProjectAgentCompletionWithIdentity(ctx, store, nil, root, parent, "child-b", "failed", "session_end", AgentCompletionIdentity{
		ParentTurnID: "turn-b", ParentEpisodeID: "ep-b", TerminalEventID: "run-b-failed",
	})
	require.NoError(t, err)

	pruner, ok := interface{}(store).(NotificationPruner)
	require.True(t, ok)
	removed, err := pruner.PruneNotifications(ctx, time.Now().UTC().Add(time.Hour))
	require.NoError(t, err)
	require.EqualValues(t, 1, removed, "only the superseded running marker is eligible")

	rows, err := store.ListNotifications(ctx, NotificationFilter{
		SubjectKind:     SubjectAgentSession,
		SubjectID:       "child-a",
		IncludeResolved: true,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "agent_completed", rows[0].EventType)

	rows, err = store.ListNotifications(ctx, NotificationFilter{
		SubjectKind:     SubjectAgentSession,
		SubjectID:       "child-b",
		IncludeResolved: true,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1, "unresolved failure evidence must survive retention")
	require.Equal(t, ResolutionUnresolved, rows[0].ResolutionState)
}
