package subagentbatch

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newJoinTestStore(t *testing.T, name string) BatchStore {
	t.Helper()
	store, err := NewSQLiteBatchStore(&StoreConfig{
		DSN: "file:" + name + "?mode=memory&cache=shared",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedJoinBatch(t *testing.T, store BatchStore, batchID, sessionID string, status BatchStatus) {
	t.Helper()
	now := time.Now().UTC()
	_, err := store.CreateBatch(context.Background(), &SubagentBatch{
		BatchID:         batchID,
		RootScopeID:     sessionID,
		ParentSessionID: sessionID,
		ParentTurnID:    "turn-join",
		ExecutionMode:   ExecutionModeBackground,
		Status:          status,
		TaskCount:       1,
		CreatedAt:       now,
		UpdatedAt:       now,
	}, nil)
	require.NoError(t, err)
}

// TestJoinTurnObligationsStrictVsSettle pins the one join's two readings:
// a vanished batch is skipped by the settle/sweep reading but blocks the strict
// resume reading; a missing child/team/job row blocks both.
func TestJoinTurnObligationsStrictVsSettle(t *testing.T) {
	ctx := context.Background()
	store := newJoinTestStore(t, "join-verdict")
	seedJoinBatch(t, store, "batch-ok", "sess-join", BatchCompleted)

	t.Run("missing batch is skipped by settle but blocks resume", func(t *testing.T) {
		record := &TurnSuspension{
			TurnID:        "turn-join",
			SessionID:     "sess-join",
			ObligationIDs: []string{"batch-ok", "batch-gone"},
			ResumeQueue:   []string{"batch-ok", "batch-gone"},
		}
		verdict, err := JoinTurnObligations(ctx, store, record, ObligationResolvers{})
		require.NoError(t, err)
		require.Equal(t, 2, verdict.Total)
		require.Equal(t, 1, verdict.Known)
		require.Equal(t, 1, verdict.Terminal)
		require.Equal(t, 1, verdict.MissingBatch)
		require.Zero(t, verdict.Unresolved)
		require.True(t, verdict.AllTerminal(false), "settle/sweep keeps the batch-GC rule")
		require.False(t, verdict.AllTerminal(true), "a resume gate never starts over an unreadable batch")
	})

	t.Run("missing child session blocks both readings", func(t *testing.T) {
		record := &TurnSuspension{
			TurnID:        "turn-join",
			SessionID:     "sess-join",
			ObligationIDs: []string{"agent_session:child-1"},
		}
		verdict, err := JoinTurnObligations(ctx, store, record, ObligationResolvers{})
		require.NoError(t, err)
		require.Equal(t, 1, verdict.Total)
		require.Equal(t, 1, verdict.Unresolved)
		require.False(t, verdict.AllTerminal(false))
		require.False(t, verdict.AllTerminal(true))
	})

	t.Run("zero obligations never settles", func(t *testing.T) {
		verdict, err := JoinTurnObligations(ctx, store, &TurnSuspension{TurnID: "turn-join"}, ObligationResolvers{})
		require.NoError(t, err)
		require.Zero(t, verdict.Total)
		require.False(t, verdict.AllTerminal(false))
		require.False(t, verdict.AllTerminal(true))
	})

	t.Run("pending batch keeps both readings open", func(t *testing.T) {
		seedJoinBatch(t, store, "batch-running", "sess-join", BatchRunning)
		record := &TurnSuspension{
			TurnID:        "turn-join",
			SessionID:     "sess-join",
			ObligationIDs: []string{"batch-ok", "batch-running"},
			ResumeQueue:   []string{"batch-ok", "batch-running"},
		}
		verdict, err := JoinTurnObligations(ctx, store, record, ObligationResolvers{})
		require.NoError(t, err)
		require.Equal(t, 2, verdict.Known)
		require.Equal(t, 1, verdict.Terminal)
		require.Equal(t, 1, verdict.Pending)
		require.False(t, verdict.AllTerminal(false))
		require.False(t, verdict.AllTerminal(true))
	})

	t.Run("progress projection reuses the same verdict", func(t *testing.T) {
		record := &TurnSuspension{
			TurnID:        "turn-join",
			SessionID:     "sess-join",
			ObligationIDs: []string{"batch-ok", "batch-gone"},
			ResumeQueue:   []string{"batch-ok", "batch-gone"},
		}
		progress, err := CountObligationProgressWithResolvers(ctx, store, record, ObligationResolvers{})
		require.NoError(t, err)
		require.Equal(t, 2, progress.Total)
		require.Equal(t, 1, progress.Terminal)
		require.False(t, progress.AllTerminal())
	})
}
