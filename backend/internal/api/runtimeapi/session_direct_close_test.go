package runtimeapi

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

// apiDirectCloseProvider gives the API test a real execution barrier. A close
// must cancel the child run through SessionActor, rather than merely marking a
// session row closed while the model call is still in flight.
type apiDirectCloseProvider struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	block   bool
	content string
}

func (p *apiDirectCloseProvider) Name() string { return "api-direct-close-test" }

func (p *apiDirectCloseProvider) Call(ctx context.Context, req *runtimellm.LLMRequest) (*runtimellm.LLMResponse, error) {
	p.once.Do(func() { close(p.entered) })
	if p.block {
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	content := p.content
	if content == "" {
		content = "real API child result"
	}
	return &runtimellm.LLMResponse{Content: content, Model: req.Model}, nil
}

func (p *apiDirectCloseProvider) Stream(ctx context.Context, req *runtimellm.LLMRequest) (<-chan runtimellm.StreamChunk, error) {
	chunks := make(chan runtimellm.StreamChunk, 2)
	go func() {
		defer close(chunks)
		response, err := p.Call(ctx, req)
		if err != nil {
			chunks <- runtimellm.StreamChunk{Type: runtimellm.EventTypeError, Error: err.Error()}
			return
		}
		chunks <- runtimellm.StreamChunk{Type: runtimellm.EventTypeText, Content: response.Content}
		chunks <- runtimellm.StreamChunk{Type: runtimellm.EventTypeDone, Done: true}
	}()
	return chunks, nil
}

func (p *apiDirectCloseProvider) CountTokens(text string) int { return len(text) }

func (p *apiDirectCloseProvider) GetCapabilities() *runtimellm.ModelCapabilities {
	return &runtimellm.ModelCapabilities{
		MaxContextTokens:  128000,
		MaxOutputTokens:   4096,
		SupportsTools:     true,
		SupportsStreaming: false,
	}
}

func (p *apiDirectCloseProvider) CheckHealth(context.Context) error { return nil }

func newAPIDirectCloseFixture(t *testing.T, provider runtimellm.Provider) (*Handler, *sessionAgentController, *agentmailbox.SQLiteStore, *chat.InMemoryRuntimeStore, *chat.Session) {
	t.Helper()
	ctx := context.Background()
	storage := chat.NewInMemoryStorage()
	sessionManager := chat.NewSessionManager(storage, nil)
	t.Cleanup(sessionManager.Stop)

	parent, err := sessionManager.Create(ctx, "api-direct-close-user")
	require.NoError(t, err)

	runtimeStore := chat.NewInMemoryRuntimeStore(256)
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetSessionManager(sessionManager)

	llmRuntime := runtimellm.NewLLMRuntime(&runtimellm.RuntimeConfig{
		DefaultProvider: "api-direct-close-test",
		DefaultModel:    "api-direct-close-model",
	})
	require.NoError(t, llmRuntime.RegisterProvider("api-direct-close-test", provider))
	require.NoError(t, llmRuntime.RegisterProviderAlias("api-direct-close-model", "api-direct-close-test"))
	handler.SetLLMRuntime(llmRuntime)
	handler.sessionRuntimeStore = runtimeStore
	handler.sessionEventStore = runtimeStore
	bus := handler.getRuntimeEventBus()

	handler.sessionHub = chat.NewSessionHub(func(sessionID string) (*chat.SessionActor, error) {
		a := agent.NewAgentWithLLM(&agent.Config{
			Name:     "api-direct-close-child",
			Provider: "api-direct-close-test",
			Model:    "api-direct-close-model",
			MaxSteps: 4,
		}, nil, llmRuntime)
		a.SetToolExecutionPolicy(runtimepolicy.NewToolExecutionPolicy([]string{}, false))
		return chat.NewSessionActor(sessionID, chat.SessionActorConfig{
			Agent:        a,
			LLMRuntime:   llmRuntime,
			SessionStore: storage,
			StateStore:   runtimeStore,
			EventStore:   runtimeStore,
			EventBus:     bus,
			DirectClose:  apiDirectCloseHooks(handler),
		})
	})
	t.Cleanup(handler.sessionHub.StopAll)

	mailbox, err := agentmailbox.OpenSQLiteStore(t.TempDir() + "/api-direct-close-mailbox.sqlite")
	require.NoError(t, err)
	t.Cleanup(func() { _ = mailbox.Close() })
	handler.SetAgentMailboxStore(mailbox)

	return handler, handler.getAgentSessionController(), mailbox, runtimeStore, parent
}

func apiDirectCloseSpawnContext(parentID, turnID string) context.Context {
	ctx := toolctx.WithSessionID(context.Background(), parentID)
	return agent.WithTurnID(ctx, turnID)
}

func apiDirectCloseKey(parentID, turnID, childID string) agentmailbox.DirectExecutionKey {
	return agentmailbox.DirectExecutionKey{
		ParentSessionID: parentID,
		OriginTurnID:    turnID,
		TaskID:          childID,
	}
}

func waitAPIDirectTerminal(t *testing.T, mailbox *agentmailbox.SQLiteStore, key agentmailbox.DirectExecutionKey, want agentmailbox.Status) agentmailbox.Message {
	t.Helper()
	var message agentmailbox.Message
	require.Eventually(t, func() bool {
		candidate, found, err := mailbox.ReadDirectTerminal(context.Background(), key)
		if err != nil || !found || candidate.Status != want {
			return false
		}
		message = candidate
		return true
	}, 5*time.Second, 10*time.Millisecond)
	return message
}

func apiDirectTerminalEvent(t *testing.T, store *chat.InMemoryRuntimeStore, childID string) runtimeevents.Event {
	t.Helper()
	var terminal runtimeevents.Event
	require.Eventually(t, func() bool {
		events, err := store.ListEvents(context.Background(), childID, 0, 128)
		if err != nil {
			return false
		}
		for _, event := range events {
			if event.Type == chat.EventSessionEnd && chat.IsFinalChildCompletionEvent(event) {
				terminal = event
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)
	return terminal
}

func TestSessionAgentControllerDirectCloseRunningChildReportsCanceledThroughMailboxOnce(t *testing.T) {
	provider := &apiDirectCloseProvider{entered: make(chan struct{}), release: make(chan struct{}), block: true}
	handler, controller, mailbox, runtimeStore, parent := newAPIDirectCloseFixture(t, provider)
	ctx, cancel := context.WithTimeout(apiDirectCloseSpawnContext(parent.ID, "api-direct-close-turn"), 5*time.Second)
	defer cancel()

	const childID = "api-direct-close-running-child"
	result, err := controller.Spawn(ctx, parent.ID, toolbroker.SpawnAgentArgs{
		ID:        childID,
		Message:   "wait at the barrier",
		AgentType: "worker",
	})
	require.NoError(t, err)
	require.True(t, result.Queued)
	select {
	case <-provider.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("API direct child never reached the controlled executor")
	}

	closeReceipt, err := controller.Close(ctx, childID)
	require.NoError(t, err)
	require.Equal(t, "signal_queued", closeReceipt.Status)
	require.True(t, closeReceipt.Accepted)
	require.Equal(t, []string{childID}, closeReceipt.SignalTargets)
	require.Zero(t, closeReceipt.ClosedCount)
	require.Empty(t, closeReceipt.ClosedSessionIDs)

	key := apiDirectCloseKey(parent.ID, "api-direct-close-turn", childID)
	message := waitAPIDirectTerminal(t, mailbox, key, agentmailbox.StatusCanceled)
	require.Equal(t, agentmailbox.KindTerminal, message.Kind)
	require.Equal(t, agentmailbox.StatusCanceled, message.Status)
	require.Equal(t, childID, message.TaskID)
	require.Equal(t, []string{childID}, func() []string {
		tasks, listErr := mailbox.ListRequiredTasks(context.Background(), key.ParentSessionID, key.OriginTurnID)
		require.NoError(t, listErr)
		return tasks
	}())

	event := apiDirectTerminalEvent(t, runtimeStore, childID)
	require.Equal(t, "agent_session_closed", event.Payload["cancel_reason"])
	require.Equal(t, "agent_session_closed", event.Payload["close_reason"])
	require.Eventually(t, func() bool {
		intent, found, err := mailbox.ReadDirectCloseIntent(context.Background(), key)
		return err == nil && found && intent.Phase == agentmailbox.DirectClosePhaseClosed
	}, 3*time.Second, 10*time.Millisecond, "API recipient close must complete its durable close-intent audit row")

	pending, err := mailbox.ListPendingMessages(context.Background(), time.Now().UTC().Add(time.Second), 32)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, message.MessageID, pending[0].Message.MessageID)
	require.Equal(t, agentmailbox.StatusCanceled, pending[0].Message.Status)

	relay := &agentmailbox.Relay{Outbox: agentmailbox.NewStoreOutbox(mailbox), Mailbox: mailbox}
	_, err = relay.RunOnce(context.Background())
	require.NoError(t, err)
	parentMessages, err := mailbox.ReadAfter(context.Background(), key.ParentSessionID, agentmailbox.ConsumerParent, 0, 32)
	require.NoError(t, err)
	require.Len(t, parentMessages, 1)
	require.Equal(t, message.MessageID, parentMessages[0].MessageID)
	require.Equal(t, agentmailbox.StatusCanceled, parentMessages[0].Status)

	_, err = controller.Close(ctx, childID)
	require.NoError(t, err, "repeated close should be idempotent after the terminal is durable")
	pending, err = mailbox.ListPendingMessages(context.Background(), time.Now().UTC().Add(time.Second), 32)
	require.NoError(t, err)
	require.Empty(t, pending)
	parentMessages, err = mailbox.ReadAfter(context.Background(), key.ParentSessionID, agentmailbox.ConsumerParent, 0, 32)
	require.NoError(t, err)
	require.Len(t, parentMessages, 1, "repeated close must not create another terminal/outbox result")

	_ = handler
}

func TestSessionAgentControllerDirectCloseCompletedChildKeepsRealMailboxResult(t *testing.T) {
	provider := &apiDirectCloseProvider{entered: make(chan struct{}), content: "completed API child output"}
	handler, controller, mailbox, runtimeStore, parent := newAPIDirectCloseFixture(t, provider)
	ctx, cancel := context.WithTimeout(apiDirectCloseSpawnContext(parent.ID, "api-direct-close-turn"), 5*time.Second)
	defer cancel()

	const childID = "api-direct-close-completed-child"
	result, err := controller.Spawn(ctx, parent.ID, toolbroker.SpawnAgentArgs{
		ID:        childID,
		Message:   "finish normally",
		AgentType: "worker",
	})
	require.NoError(t, err)
	require.True(t, result.Queued)
	key := apiDirectCloseKey(parent.ID, "api-direct-close-turn", childID)
	message := waitAPIDirectTerminal(t, mailbox, key, agentmailbox.StatusCompleted)
	require.Equal(t, agentmailbox.StatusCompleted, message.Status)

	closeReceipt, err := controller.Close(ctx, childID)
	require.NoError(t, err)
	require.Equal(t, "signal_queued", closeReceipt.Status)
	require.Equal(t, []string{childID}, closeReceipt.SignalTargets)
	require.Zero(t, closeReceipt.ClosedCount)
	require.Empty(t, closeReceipt.ClosedSessionIDs)
	stored, found, err := mailbox.ReadDirectTerminal(context.Background(), key)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, message.MessageID, stored.MessageID)
	require.Equal(t, agentmailbox.StatusCompleted, stored.Status, "close after completion must not replace the real result with canceled")

	event := apiDirectTerminalEvent(t, runtimeStore, childID)
	require.Equal(t, true, event.Payload["success"])

	pending, err := mailbox.ListPendingMessages(context.Background(), time.Now().UTC().Add(time.Second), 32)
	require.NoError(t, err)
	require.Len(t, pending, 1, "close after completion must retain the one real outbox result")
	require.Equal(t, message.MessageID, pending[0].Message.MessageID)
	require.Equal(t, agentmailbox.StatusCompleted, pending[0].Message.Status)

	_ = handler
}

func TestHandlerApplyTerminalSessionActionKeepsDirectCloseReasonStable(t *testing.T) {
	provider := &apiDirectCloseProvider{entered: make(chan struct{}), release: make(chan struct{}), block: true}
	handler, controller, mailbox, runtimeStore, parent := newAPIDirectCloseFixture(t, provider)
	ctx, cancel := context.WithTimeout(apiDirectCloseSpawnContext(parent.ID, "api-direct-http-close-turn"), 5*time.Second)
	defer cancel()

	const childID = "api-direct-http-close-child"
	result, err := controller.Spawn(ctx, parent.ID, toolbroker.SpawnAgentArgs{
		ID:        childID,
		Message:   "wait for the lifecycle close",
		AgentType: "worker",
	})
	require.NoError(t, err)
	require.True(t, result.Queued)
	select {
	case <-provider.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("API direct child never reached the controlled executor")
	}

	err = handler.applyTerminalSessionAction(ctx, childID, "session_deleted", func(actionCtx context.Context, id string) error {
		return handler.sessionManager.Close(actionCtx, id)
	})
	require.NoError(t, err)

	key := apiDirectCloseKey(parent.ID, "api-direct-http-close-turn", childID)
	message := waitAPIDirectTerminal(t, mailbox, key, agentmailbox.StatusCanceled)
	require.Equal(t, agentmailbox.StatusCanceled, message.Status)
	event := apiDirectTerminalEvent(t, runtimeStore, childID)
	require.Equal(t, "agent_session_closed", event.Payload["cancel_reason"])
	require.Equal(t, "agent_session_closed", event.Payload["close_reason"])

	closed, err := handler.sessionManager.GetSession(ctx, childID)
	require.NoError(t, err)
	require.Equal(t, chat.StateClosed, closed.State)
}
