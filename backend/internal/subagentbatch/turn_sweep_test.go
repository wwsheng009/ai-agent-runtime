package subagentbatch

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTurnSweepRotatesAcrossRestartWithoutChangingTurnFacts(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sweep.db")
	raw, err := NewSQLiteBatchStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	state := raw.(TurnStateStore)
	before := make(map[string]*TurnSuspension)
	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("turn-%d", i)
		require.NoError(t, raw.ParkTurnSuspension(ctx, &TurnSuspension{
			SessionID: "parent", TurnID: id, EpisodeID: "episode",
			ParkedAt: time.Now().Add(-time.Hour), ObligationIDs: []string{"agent_session:missing"},
		}))
		row, found, err := state.GetTurn(ctx, "parent", id)
		require.NoError(t, err)
		require.True(t, found)
		if i < 2 {
			matched, err := raw.(TurnAttentionStore).RequireTurnAttention(ctx, row, time.Now())
			require.NoError(t, err)
			require.True(t, matched)
			row, _, err = state.GetTurn(ctx, "parent", id)
			require.NoError(t, err)
		}
		before[id] = row
	}
	rows, err := raw.(TurnSweepStore).TakeTurnSweep(ctx, 2)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	first := map[string]bool{rows[0].TurnID: true, rows[1].TurnID: true}
	require.NoError(t, raw.Close())
	raw, err = NewSQLiteBatchStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	state = raw.(TurnStateStore)
	rows, err = raw.(TurnSweepStore).TakeTurnSweep(ctx, 2)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, row := range rows {
		require.False(t, first[row.TurnID], "restart must not select the unchanged oldest window again")
	}
	for id, expected := range before {
		row, _, err := state.GetTurn(ctx, "parent", id)
		require.NoError(t, err)
		require.Equal(t, expected, row, "rotation is not progress, a lease, consumption or completion")
	}
	rows, err = raw.(TurnSweepStore).TakeTurnSweep(ctx, 2)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, row := range rows {
		require.True(t, first[row.TurnID], "attention records remain revisitable")
	}
}

func TestTurnSweepFailedRotationRollsBackSelection(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "sweep-rollback.db")
	for _, id := range []string{"a", "b"} {
		require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
			SessionID: "parent", TurnID: id, ParkedAt: time.Now(),
		}))
	}
	db, err := store.(*sqliteBatchStore).dbc(ctx)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `CREATE TRIGGER reject_rotation BEFORE UPDATE OF sweep_seq ON turn_suspensions
WHEN NEW.turn_id = 'b' BEGIN SELECT RAISE(ABORT, 'rotation failed'); END`)
	require.NoError(t, err)
	_, err = store.(TurnSweepStore).TakeTurnSweep(ctx, 2)
	require.ErrorContains(t, err, "rotation failed")
	var selected int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM turn_suspensions WHERE sweep_seq <> 0`).Scan(&selected))
	require.Zero(t, selected, "partial rotation cannot hide the rest of the selected window")
}
