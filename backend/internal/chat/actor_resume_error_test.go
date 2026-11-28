package chat

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

type suspensionReadErrorBatchStore struct {
	subagentbatch.BatchStore
	err error
}

func (s *suspensionReadErrorBatchStore) GetTurnSuspension(context.Context, string, string) (*subagentbatch.TurnSuspension, bool, error) {
	return nil, false, s.err
}

type runtimeStateReadErrorStore struct {
	RuntimeStateStore
	err error
}

func (s *runtimeStateReadErrorStore) LoadState(context.Context, string) (*RuntimeState, error) {
	return nil, s.err
}

func TestSuspensionReadErrorPreservesCachedTurnAndRejectsNewEpisode(t *testing.T) {
	h := newResumeEpisodeHarness(t)
	ctx := context.Background()
	h.seedSuspendedTurn(t, "turn_parked")

	h.apiAgent.SetSubagentBatchCoordinator(agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{
		Store: &suspensionReadErrorBatchStore{
			BatchStore: h.batches,
			err:        errors.New("suspension read failed"),
		},
	}))

	turnID, err := h.actor.nextTurnIDChecked(ctx)
	require.Error(t, err)
	require.Empty(t, turnID, "an unreadable suspension must not mint a replacement turn")
	require.Equal(t, "turn_parked", h.actor.cachedSuspendedTurnID(),
		"the cached candidate is evidence to preserve, not permission to clear")

	// Recovery is retryable: once the durable read works again, the same turn
	// identity is admitted without changing the parked episode.
	h.apiAgent.SetSubagentBatchCoordinator(agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{
		Store: h.batches,
	}))
	turnID, err = h.actor.nextTurnIDChecked(ctx)
	require.NoError(t, err)
	require.Equal(t, "turn_parked", turnID)
}

func TestColdRuntimeStateReadErrorDoesNotLookLikeAbsentSuspension(t *testing.T) {
	h := newResumeEpisodeHarness(t)
	ctx := context.Background()

	// Keep only an empty in-memory projection so the checked resolver must use
	// the durable runtime-state read.
	h.actor.mu.Lock()
	h.actor.state = &RuntimeState{
		SessionID: h.session.ID,
		Status:    SessionIdle,
	}
	h.actor.mu.Unlock()
	h.actor.stateStore = &runtimeStateReadErrorStore{
		RuntimeStateStore: h.store,
		err:               errors.New("runtime state read failed"),
	}

	turnID, err := h.actor.nextTurnIDChecked(ctx)
	require.Error(t, err)
	require.Empty(t, turnID, "a cold-cache read failure is not evidence of a new turn")
}

func TestAbandonSuspendedTurnKeepsCacheOnSuspensionReadError(t *testing.T) {
	h := newResumeEpisodeHarness(t)
	ctx := context.Background()
	h.seedSuspendedTurn(t, "turn_parked")
	h.actor.adoptSuspendedTurnID(ctx, "turn_parked")
	h.apiAgent.SetSubagentBatchCoordinator(agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{
		Store: &suspensionReadErrorBatchStore{
			BatchStore: h.batches,
			err:        errors.New("suspension read failed"),
		},
	}))

	result, err := h.actor.AbandonSuspendedTurn(ctx, "turn_parked", "user interrupt")
	require.Error(t, err)
	require.Nil(t, result)
	require.Equal(t, "turn_parked", h.actor.cachedSuspendedTurnID(),
		"abandon must remain retryable after an unreadable durable record")
}

func TestStartSessionRunSuspensionReadErrorDoesNotMintEpisodeOrStartProvider(t *testing.T) {
	h := newResumeEpisodeHarness(t)
	ctx := context.Background()
	turnID := "turn_startup_suspension_error"
	provider := &failingLLMProvider{
		name: "startup-suspension-error-provider",
		err:  errors.New("provider must not be called"),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	require.NoError(t, runtime.RegisterProviderAlias("test-model", provider.Name()))
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "startup-suspension-error-agent",
		Provider: provider.Name(),
		Model:    "test-model",
		MaxSteps: 2,
	}, nil, runtime)
	apiAgent.SetSubagentBatchCoordinator(agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{
		Store: &suspensionReadErrorBatchStore{
			BatchStore: h.batches,
			err:        errors.New("suspension read failed during startup"),
		},
	}))
	h.actor.agent = apiAgent
	h.actor.llmRuntime = runtime
	require.NoError(t, h.actor.updateState(ctx, func(state *RuntimeState) error {
		state.Status = SessionRunning
		state.CurrentTurnID = turnID
		state.CurrentEpisodeID = ""
		state.TurnPhase = ParentTurnPhaseRunning
		return nil
	}))

	reply := make(chan SubmitResult, 1)
	run := h.actor.claimSessionRun(turnID, nil, reply)
	h.actor.startSessionRun(ctx, h.session, "must not execute", false, turnID, nil, nil, nil, reply, false, run)

	select {
	case result := <-reply:
		require.Nil(t, result.Result)
		require.Error(t, result.Err)
		require.Contains(t, result.Err.Error(), "resolve episode")
	case <-time.After(2 * time.Second):
		t.Fatal("startSessionRun did not return after episode resolution failed")
	}
	require.Empty(t, provider.requests, "episode resolution failure must happen before provider execution")
	state := h.actor.StateForInspection()
	require.NotNil(t, state)
	require.Equal(t, SessionStopped, state.Status)
	require.Equal(t, turnID, state.CurrentTurnID)
	require.Equal(t, ParentTurnPhaseFinalizing, state.TurnPhase)
}
