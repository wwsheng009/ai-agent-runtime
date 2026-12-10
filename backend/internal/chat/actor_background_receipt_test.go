package chat

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
)

type backgroundReceiptProvider struct {
	*llm.MockProvider
	started chan context.Context
	release chan struct{}
}

func (p *backgroundReceiptProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	p.started <- ctx
	select {
	case <-p.release:
		return &llm.LLMResponse{Content: "resumed parent complete", Model: req.Model}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *backgroundReceiptProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	response, err := p.Call(ctx, req)
	if err != nil {
		return nil, err
	}
	chunks := make(chan llm.StreamChunk, 2)
	chunks <- llm.StreamChunk{Type: llm.EventTypeText, Content: response.Content}
	chunks <- llm.StreamChunk{Type: llm.EventTypeDone, Done: true}
	close(chunks)
	return chunks, nil
}

func newBackgroundReceiptActor(t *testing.T) (*SessionActor, *backgroundReceiptProvider) {
	t.Helper()
	storage := NewInMemoryStorage()
	session := NewSession("background-receipt")
	require.NoError(t, storage.Save(context.Background(), session))
	provider := &backgroundReceiptProvider{
		MockProvider: llm.NewMockProvider("mock", 0),
		started:      make(chan context.Context, 1), release: make(chan struct{}),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "mock", DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider("mock", provider))
	apiAgent := agent.NewAgentWithLLM(&agent.Config{Name: "background-receipt", Provider: "mock", Model: "test-model", MaxSteps: 3}, nil, runtime)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent: apiAgent, LLMRuntime: runtime, SessionStore: storage, StateStore: NewInMemoryRuntimeStore(32),
		LoopConfig: &agent.LoopReActConfig{MaxSteps: 3, EnableToolCalls: false},
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)
	return actor, provider
}

func TestSessionActorBackgroundReceiptOutlivesAdmission(t *testing.T) {
	actor, provider := newBackgroundReceiptActor(t)
	admissionCtx, cancelAdmission := context.WithCancel(context.Background())
	defer cancelAdmission()
	runCtx, cancelRun := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelRun()
	resultCh, err := actor.SubmitBackgroundPromptWithReceipt(admissionCtx, runCtx, "wake parent", nil)
	require.NoError(t, err)
	var providerCtx context.Context
	select {
	case providerCtx = <-provider.started:
	case <-runCtx.Done():
		t.Fatal("provider did not start")
	}
	cancelAdmission()
	require.NoError(t, providerCtx.Err(), "the delivery receipt transfers execution ownership")
	close(provider.release)
	select {
	case result := <-resultCh:
		require.NoError(t, result.Err)
		require.NotNil(t, result.Result)
		require.True(t, result.Result.Success)
		require.Equal(t, ParentTurnPhaseFinalized, actor.State().TurnPhase)
	case <-runCtx.Done():
		t.Fatal("accepted background run did not finish")
	}
}

func TestSessionActorBackgroundReceiptRejectsCanceledAdmission(t *testing.T) {
	actor, provider := newBackgroundReceiptActor(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	accepted := make(chan error, 1)
	reply := make(chan SubmitResult, 1)
	// Exercise an already queued command too: send's cancellation check alone
	// cannot protect a delivery that expires while waiting in the actor queue.
	actor.handleSubmitPrompt(SubmitPrompt{
		Ctx: ctx, RunCtx: context.Background(), Prompt: "expired wake", Accepted: accepted, Reply: reply,
	})
	require.ErrorIs(t, <-accepted, context.Canceled)
	require.ErrorIs(t, (<-reply).Err, context.Canceled)
	session, err := actor.sessionStore.Load(context.Background(), actor.id)
	require.NoError(t, err)
	require.Empty(t, session.GetMessages())
	require.Empty(t, provider.started)
	require.False(t, actor.RunInFlight())
}

func TestSessionActorBackgroundReceiptRetainsExecutionCancellation(t *testing.T) {
	for _, cause := range []string{"interrupt", "stop", "execution_deadline"} {
		t.Run(cause, func(t *testing.T) {
			actor, provider := newBackgroundReceiptActor(t)
			limit := 5 * time.Second
			if cause == "execution_deadline" {
				limit = time.Second
			}
			runCtx, cancelRun := context.WithTimeout(context.Background(), limit)
			defer cancelRun()
			resultCh, err := actor.SubmitBackgroundPromptWithReceipt(context.Background(), runCtx, "wait for cancellation", nil)
			require.NoError(t, err)
			var providerCtx context.Context
			select {
			case providerCtx = <-provider.started:
			case <-time.After(3 * time.Second):
				t.Fatal("provider did not start")
			}
			switch cause {
			case "interrupt":
				require.NoError(t, actor.Interrupt(context.Background()))
			case "stop":
				actor.Stop()
			}
			select {
			case <-providerCtx.Done():
			case <-time.After(3 * time.Second):
				t.Fatal("accepted execution ignored its cancellation owner")
			}
			select {
			case result := <-resultCh:
				require.Error(t, result.Err)
				require.Empty(t, actor.State().FinalizedTurnID)
			case <-time.After(3 * time.Second):
				t.Fatal("canceled execution did not return a terminal result")
			}
		})
	}
}
