package supervision

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TestTurnResumeCrashWindow simulates a process death after the first delivery
// was injected but before MarkTurnRunning: the row is left delivering with an
// expired lease. Recovery must release it, re-nudge it, and leave exactly one
// running transition.
func TestTurnResumeCrashWindow(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "crash-window")
	for _, id := range []string{"batch-running", "batch-wait"} {
		_, err := store.UpdateBatch(ctx, id, -1, func(b *subagentbatch.SubagentBatch) {
			b.Status = subagentbatch.BatchCompleted
		})
		require.NoError(t, err)
	}
	stateStore := store.(subagentbatch.TurnStateStore)
	record, found, err := stateStore.GetTurn(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, found)

	// First delivery leased the turn, injected the resume, then the process
	// died before MarkTurnRunning. The durable row is the crash evidence.
	crashedAt := time.Now().UTC().Add(-time.Minute)
	leased, won, err := stateStore.TryLeaseTurn(ctx, park.SessionID, park.TurnID,
		"crashed-owner", record.Version, crashedAt, crashedAt.Add(subagentbatch.TurnResumeLeaseWindow))
	require.NoError(t, err)
	require.True(t, won)
	require.Equal(t, subagentbatch.TurnStatusDelivering, leased.Status)
	require.Equal(t, "crashed-owner", leased.LeaseOwner)

	var injected int32
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		InjectResume: func(_ context.Context, _ ResumeDelivery) error {
			atomic.AddInt32(&injected, 1)
			return nil
		},
	}}
	recovered, err := service.RecoverExpired(ctx, time.Now().UTC(), 16)
	require.NoError(t, err)
	require.Equal(t, 1, recovered, "the expired crash lease is released and retried")
	require.Equal(t, int32(1), atomic.LoadInt32(&injected), "recovery injects the resume exactly once")

	final, found, err := stateStore.GetTurn(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusRunning, final.Status)
	require.Empty(t, final.LeaseOwner, "a successful re-delivery clears the crash lease")

	// A second recovery pass must not inject again.
	recovered, err = service.RecoverExpired(ctx, time.Now().UTC(), 16)
	require.NoError(t, err)
	require.Zero(t, recovered)
	require.Equal(t, int32(1), atomic.LoadInt32(&injected))
}
