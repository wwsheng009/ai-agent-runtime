package agent

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// TestTurnResumeE2E exercises the real run-end path: park -> terminal ->
// Nudge (running) -> consume results -> settleParkedTurnOnRunEnd -> done.
func TestTurnResumeE2E(t *testing.T) {
	ctx := context.Background()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "turn-resume-e2e.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ag := NewAgentWithLLM(&Config{Name: "turn-resume-e2e", Model: "gpt-4"}, nil, llm.NewLLMRuntime(nil))
	ag.SetSubagentBatchCoordinator(NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store}))
	loop := &ReActLoop{agent: ag}

	seedAgentSettleBatch(t, store, "batch-e2e", subagentbatch.BatchCompleted)
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID: "turn-e2e", EpisodeID: "ep-e2e", SessionID: "sess-1",
		RootScopeID: "sess-1", ObligationIDs: []string{"batch-e2e"},
	}))

	injected := 0
	service := supervision.TurnResumeService{Host: supervision.TurnResumeHost{
		Batches: store,
		InjectResume: func(context.Context, supervision.ResumeDelivery) error {
			injected++
			return nil
		},
	}}
	result, err := service.Nudge(ctx, "sess-1", "turn-e2e")
	require.NoError(t, err)
	require.True(t, result.Injected)
	running, ok, err := store.GetTurnSuspension(ctx, "sess-1", "turn-e2e")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, subagentbatch.TurnStatusRunning, running.Status)

	markParkedResultsConsumedForTest(t, store, "sess-1", "turn-e2e")
	loop.settleParkedTurnOnRunEnd(ctx, "sess-1", "turn-e2e")

	// Done rows leave the "still parked" read and stay reachable for audit
	// through the unfiltered TurnStateStore read.
	done, ok, err := store.(subagentbatch.TurnStateStore).GetTurn(ctx, "sess-1", "turn-e2e")
	require.NoError(t, err)
	require.True(t, ok, "run-end must preserve the completed row for audit")
	require.Equal(t, subagentbatch.TurnStatusDone, done.Status)
	require.True(t, done.ResultsConsumed)
	require.False(t, done.CompletedAt.IsZero(), "run-end must write completed_at")
	require.Equal(t, 1, injected)
}
