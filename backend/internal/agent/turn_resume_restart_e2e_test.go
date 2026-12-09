package agent

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// TestTurnResumeSurvivesRestartMidDelivery is the cross-restart acceptance case
// for U4: a process dies after leasing/injecting but before MarkTurnRunning.
// A brand-new service built over the same durable store must recover the
// expired lease, converge to running, and not inject twice.
func TestTurnResumeSurvivesRestartMidDelivery(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "restart-mid-delivery.db")

	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{Path: path})
	require.NoError(t, err)

	seedAgentSettleBatch(t, store, "batch-restart", subagentbatch.BatchCompleted)
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID: "turn-restart", EpisodeID: "ep-restart", SessionID: "sess-restart",
		RootScopeID: "sess-restart", ObligationIDs: []string{"batch-restart"},
	}))

	stateStore := store.(subagentbatch.TurnStateStore)
	record, found, err := stateStore.GetTurn(ctx, "sess-restart", "turn-restart")
	require.NoError(t, err)
	require.True(t, found)

	// Simulate the dead process: it leased the turn with a short window that has
	// since expired, and never marked running.
	crashedAt := time.Now().UTC().Add(-2 * time.Minute)
	_, won, err := stateStore.TryLeaseTurn(ctx, "sess-restart", "turn-restart",
		"dead-process", record.Version, crashedAt, crashedAt.Add(subagentbatch.TurnResumeLeaseWindow))
	require.NoError(t, err)
	require.True(t, won)
	require.NoError(t, store.Close())

	// Reopen: this is the surviving process.
	reopened, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })

	injected := 0
	service := supervision.TurnResumeService{Host: supervision.TurnResumeHost{
		Batches: reopened,
		InjectResume: func(context.Context, supervision.ResumeDelivery) error {
			injected++
			return nil
		},
	}}
	recovered, err := service.RecoverExpired(ctx, time.Now().UTC(), 16)
	require.NoError(t, err)
	require.Equal(t, 1, recovered, "the dead process's lease must be recovered")
	require.Equal(t, 1, injected)

	reopenedState := reopened.(subagentbatch.TurnStateStore)
	final, found, err := reopenedState.GetTurn(ctx, "sess-restart", "turn-restart")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusRunning, final.Status)
	require.Empty(t, final.LeaseOwner)

	// A subsequent pass must be a no-op (no double injection).
	recovered, err = service.RecoverExpired(ctx, time.Now().UTC(), 16)
	require.NoError(t, err)
	require.Zero(t, recovered)
	require.Equal(t, 1, injected)
}
