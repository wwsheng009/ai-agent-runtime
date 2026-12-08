package supervision

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestNudgeMarksSettlementRunningWhenAllTerminal(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "nudge-settled")
	for _, id := range []string{"batch-running", "batch-wait"} {
		_, err := store.UpdateBatch(ctx, id, -1, func(b *subagentbatch.SubagentBatch) {
			b.Status = subagentbatch.BatchCompleted
		})
		require.NoError(t, err)
	}
	drains := 0
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		Drain: func(rootScopeID, sessionID string) {
			drains++
			require.Equal(t, "sess-partial", sessionID)
			require.Equal(t, "sess-partial", rootScopeID)
		},
	}}
	result, err := service.Nudge(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, result.Settled)
	require.True(t, result.Armed)
	require.Equal(t, 1, drains)

	loaded, found, err := store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusRunning, loaded.Status)
}

func TestNudgeReportsPartialWhenStillRunning(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "nudge-partial")
	var reports []PartialReport
	service := TurnResumeService{Host: TurnResumeHost{
		Batches:       store,
		PartialReport: func(_ context.Context, report PartialReport) error { reports = append(reports, report); return nil },
	}}
	result, err := service.Nudge(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.False(t, result.Settled)
	require.True(t, result.Partial)
	require.Len(t, reports, 1)
	require.Equal(t, "batch-done", reports[0].Delta[0].ID)
}

func TestNudgeMissingTurnIsNoOp(t *testing.T) {
	ctx := context.Background()
	store := newAdmissionBatchStore(t, "nudge-missing")
	service := TurnResumeService{Host: TurnResumeHost{Batches: store}}
	result, err := service.Nudge(ctx, "sess-missing", "turn-missing")
	require.NoError(t, err)
	require.False(t, result.Found)
	require.False(t, result.Settled)
	require.False(t, result.Partial)
}

// TestNudgeNoInjectorRespectsRunnableGate pins that the runnable/lease gate is
// not limited to injected deliveries: a no-injector host drains after marking
// the turn running, so it must leave a busy parent parked.
func TestNudgeNoInjectorRespectsRunnableGate(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "nudge-runnable-gate")
	for _, id := range []string{"batch-running", "batch-wait"} {
		_, err := store.UpdateBatch(ctx, id, -1, func(b *subagentbatch.SubagentBatch) {
			b.Status = subagentbatch.BatchCompleted
		})
		require.NoError(t, err)
	}
	drains := 0
	service := TurnResumeService{Host: TurnResumeHost{
		Batches:  store,
		Runnable: func(context.Context, string, string, string) bool { return false },
		Drain:    func(string, string) { drains++ },
	}}
	result, err := service.Nudge(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.False(t, result.Settled)
	require.False(t, result.Armed)
	require.Zero(t, drains)
	loaded, found, err := store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusParked, loaded.Status)

	service.Host.Runnable = func(context.Context, string, string, string) bool { return true }
	result, err = service.Nudge(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, result.Armed)
	require.Equal(t, 1, drains)
	loaded, found, err = store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusRunning, loaded.Status)
}
