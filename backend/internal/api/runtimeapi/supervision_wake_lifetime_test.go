package runtimeapi

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
)

const supervisionWakeLifetimeTimeout = 10 * time.Second

// Keep the actual model call open until the test releases it or its owner
// cancels it. Stream shares the same barrier as the non-streaming path.
type supervisionWakeLifetimeProvider struct {
	*llm.MockProvider
	started     chan context.Context
	release     chan struct{}
	releaseOnce sync.Once
	calls       atomic.Int32
}

func (p *supervisionWakeLifetimeProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	p.calls.Add(1)
	select {
	case p.started <- ctx:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-p.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	// A canceled call must not appear successful if release and Done are both
	// ready when the barrier opens.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &llm.LLMResponse{Content: "supervision wake complete", Model: req.Model}, nil
}

func (p *supervisionWakeLifetimeProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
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

func (p *supervisionWakeLifetimeProvider) unblock() {
	p.releaseOnce.Do(func() { close(p.release) })
}

func waitSupervisionWakeLifetime[T any](t *testing.T, ch <-chan T, description string) T {
	t.Helper()
	timer := time.NewTimer(supervisionWakeLifetimeTimeout)
	defer timer.Stop()
	select {
	case value := <-ch:
		return value
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", description)
	}
	var zero T
	return zero
}

func newSupervisionWakeLifetimeFixture(t *testing.T) (*Handler, *chat.Session, chat.SessionStorage, *chat.SessionActor, *chat.SessionHub, *supervisionWakeLifetimeProvider, *runtimeevents.Bus) {
	t.Helper()
	ctx := context.Background()
	storage := chat.NewInMemoryStorage()
	sessionManager := chat.NewSessionManager(storage, nil)
	session, err := sessionManager.Create(ctx, "supervision-wake-lifetime")
	require.NoError(t, err)

	provider := &supervisionWakeLifetimeProvider{
		MockProvider: llm.NewMockProvider("supervision-test", 0),
		started:      make(chan context.Context, 1),
		release:      make(chan struct{}),
	}
	llmRuntime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "supervision-test",
		DefaultModel:    "test-model",
		MaxRetries:      1,
	})
	require.NoError(t, llmRuntime.RegisterProvider("supervision-test", provider))
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "supervision-wake-lifetime",
		Provider: "supervision-test",
		Model:    "test-model",
		MaxSteps: 3,
	}, nil, llmRuntime)
	loopConfig := &agent.LoopReActConfig{MaxSteps: 3, EnableToolCalls: false}
	runtimeStore := chat.NewInMemoryRuntimeStore(64)
	bus := runtimeevents.NewBus()
	actor, err := chat.NewSessionActor(session.ID, chat.SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   llmRuntime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
		EventBus:     bus,
		LoopConfig:   loopConfig,
	})
	require.NoError(t, err)

	hub := chat.NewSessionHub(func(sessionID string) (*chat.SessionActor, error) {
		require.Equal(t, session.ID, sessionID)
		return actor, nil
	})
	_, err = hub.GetOrCreate(session.ID)
	require.NoError(t, err)

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetSessionManager(sessionManager)
	handler.SetLLMRuntime(llmRuntime)
	handler.runtimeEventBus = bus
	handler.sessionRuntimeStore = runtimeStore
	handler.sessionEventStore = runtimeStore
	handler.sessionHub = hub
	t.Cleanup(func() {
		provider.unblock()
		hub.StopAll()
		sessionManager.Stop()
	})
	return handler, session, storage, actor, hub, provider, bus
}

func supervisionWakeSessionEnd(t *testing.T, bus *runtimeevents.Bus, sessionID string) (<-chan runtimeevents.Event, func()) {
	t.Helper()
	events := make(chan runtimeevents.Event, 1)
	unsubscribe := bus.SubscribeCancelable(chat.EventSessionEnd, func(event runtimeevents.Event) {
		if event.SessionID == sessionID {
			events <- event
		}
	})
	return events, unsubscribe
}

func TestSubmitSupervisionWakePromptDeliveryCancellationDoesNotCancelRun(t *testing.T) {
	handler, session, _, actor, _, provider, bus := newSupervisionWakeLifetimeFixture(t)
	sessionEnd, unsubscribe := supervisionWakeSessionEnd(t, bus, session.ID)
	defer unsubscribe()

	deliveryCtx, cancelDelivery := context.WithTimeout(context.Background(), supervisionWakeLifetimeTimeout)
	defer cancelDelivery()
	require.NoError(t, handler.submitSupervisionWakePrompt(deliveryCtx, session.ID, "wake after delivery", nil))
	cancelDelivery()

	providerCtx := waitSupervisionWakeLifetime(t, provider.started, "provider start after delivery cancellation")
	require.NoError(t, providerCtx.Err(), "delivery cancellation must not cancel the accepted run")
	provider.unblock()

	end := waitSupervisionWakeLifetime(t, sessionEnd, "successful session_end")
	require.Equal(t, true, end.Payload["success"])
	require.Equal(t, string(chat.ParentTurnPhaseFinalized), end.Payload["turn_phase"])
	state := actor.State()
	require.Equal(t, chat.ParentTurnPhaseFinalized, state.TurnPhase)
	require.NotEmpty(t, state.FinalizedTurnID)
}

func TestSubmitSupervisionWakePromptInterruptAndHubCloseCancelRun(t *testing.T) {
	for _, cancelSource := range []string{"interrupt", "hub_close"} {
		t.Run(cancelSource, func(t *testing.T) {
			handler, session, _, actor, hub, provider, bus := newSupervisionWakeLifetimeFixture(t)
			sessionEnd, unsubscribe := supervisionWakeSessionEnd(t, bus, session.ID)
			defer unsubscribe()

			admissionCtx, cancelAdmission := context.WithTimeout(context.Background(), supervisionWakeLifetimeTimeout)
			defer cancelAdmission()
			require.NoError(t, handler.submitSupervisionWakePrompt(admissionCtx, session.ID, "wake to cancel", nil))
			providerCtx := waitSupervisionWakeLifetime(t, provider.started, "provider start before cancellation")

			switch cancelSource {
			case "interrupt":
				interruptCtx, cancelInterrupt := context.WithTimeout(context.Background(), supervisionWakeLifetimeTimeout)
				require.NoError(t, actor.Interrupt(interruptCtx))
				cancelInterrupt()
			case "hub_close":
				hub.StopAll()
			}
			waitSupervisionWakeLifetime(t, providerCtx.Done(), "provider cancellation")
			end := waitSupervisionWakeLifetime(t, sessionEnd, "canceled session_end")
			require.NotEqual(t, true, end.Payload["success"])
			require.NotEqual(t, string(chat.ParentTurnPhaseFinalized), end.Payload["turn_phase"])
			require.Empty(t, actor.State().FinalizedTurnID)
		})
	}
}

func TestSubmitSupervisionWakePromptRejectsCanceledAdmission(t *testing.T) {
	handler, session, storage, actor, _, provider, _ := newSupervisionWakeLifetimeFixture(t)
	before, err := storage.Load(context.Background(), session.ID)
	require.NoError(t, err)
	beforeMessages := len(before.GetMessages())

	admissionCtx, cancelAdmission := context.WithCancel(context.Background())
	cancelAdmission()
	var afterAccepted atomic.Int32
	err = handler.submitSupervisionWakePrompt(admissionCtx, session.ID, "expired wake", func() error {
		afterAccepted.Add(1)
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)

	after, err := storage.Load(context.Background(), session.ID)
	require.NoError(t, err)
	require.Len(t, after.GetMessages(), beforeMessages)
	require.Equal(t, int32(0), provider.calls.Load())
	require.Equal(t, int32(0), afterAccepted.Load())
	require.False(t, actor.RunInFlight())
}
