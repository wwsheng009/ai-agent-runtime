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

// TestTurnResumeFailureOutcomeReleasesParent pins the U4 acceptance rule that a
// terminally FAILED child still releases the parked parent: the parent is woken
// with a consumable failure result instead of staying parked forever. A failed
// obligation must never be treated as "still pending".
func TestTurnResumeFailureOutcomeReleasesParent(t *testing.T) {
	ctx := context.Background()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "turn-resume-failure.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ag := NewAgentWithLLM(&Config{Name: "turn-resume-failure", Model: "gpt-4"}, nil, llm.NewLLMRuntime(nil))
	ag.SetSubagentBatchCoordinator(NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store}))

	seedAgentSettleBatch(t, store, "batch-failed", subagentbatch.BatchFailed)
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID: "turn-failed", EpisodeID: "ep-failed", SessionID: "sess-failed",
		RootScopeID: "sess-failed", ObligationIDs: []string{"batch-failed"},
	}))

	var delivered []supervision.ResumeDelivery
	service := supervision.TurnResumeService{Host: supervision.TurnResumeHost{
		Batches: store,
		InjectResume: func(_ context.Context, delivery supervision.ResumeDelivery) error {
			delivered = append(delivered, delivery)
			return nil
		},
	}}
	result, err := service.Nudge(ctx, "sess-failed", "turn-failed")
	require.NoError(t, err)
	require.True(t, result.Injected, "a terminally failed child must release the parent")

	running, ok, err := store.GetTurnSuspension(ctx, "sess-failed", "turn-failed")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, subagentbatch.TurnStatusRunning, running.Status)

	// The parent must have been handed a failure-bearing resume, not a silent one.
	require.Len(t, delivered, 1)
	require.False(t, delivered[0].Partial)
	var failedSeen bool
	for _, view := range delivered[0].Views {
		if view.ID == "batch-failed" {
			failedSeen = true
			require.Equal(t, subagentbatch.ObligationFailed, view.State)
			require.True(t, view.Terminal)
		}
	}
	require.True(t, failedSeen, "resume must carry the failed obligation view")
}

// TestTurnResumeCanceledOutcomeReleasesParent is the cancellation counterpart:
// a terminally canceled child releases the parent with a canceled view.
func TestTurnResumeCanceledOutcomeReleasesParent(t *testing.T) {
	ctx := context.Background()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "turn-resume-canceled.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ag := NewAgentWithLLM(&Config{Name: "turn-resume-canceled", Model: "gpt-4"}, nil, llm.NewLLMRuntime(nil))
	ag.SetSubagentBatchCoordinator(NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store}))
	_ = ag

	seedAgentSettleBatch(t, store, "batch-canceled", subagentbatch.BatchCanceled)
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID: "turn-canceled", EpisodeID: "ep-canceled", SessionID: "sess-canceled",
		RootScopeID: "sess-canceled", ObligationIDs: []string{"batch-canceled"},
	}))

	var delivered []supervision.ResumeDelivery
	service := supervision.TurnResumeService{Host: supervision.TurnResumeHost{
		Batches: store,
		InjectResume: func(_ context.Context, delivery supervision.ResumeDelivery) error {
			delivered = append(delivered, delivery)
			return nil
		},
	}}
	result, err := service.Nudge(ctx, "sess-canceled", "turn-canceled")
	require.NoError(t, err)
	require.True(t, result.Injected)

	require.Len(t, delivered, 1)
	var canceledSeen bool
	for _, view := range delivered[0].Views {
		if view.ID == "batch-canceled" {
			canceledSeen = true
			require.Equal(t, subagentbatch.ObligationCanceled, view.State)
			require.True(t, view.Terminal)
		}
	}
	require.True(t, canceledSeen, "resume must carry the canceled obligation view")
}
