package commands

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

// cliDirectCloseProvider is intentionally cancel-aware: the test observes the
// receiving actor's eventual result, separately from the sender's queue receipt.
type cliDirectCloseProvider struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	block   bool
	content string
}

func (p *cliDirectCloseProvider) Name() string { return "direct-close-test" }

func (p *cliDirectCloseProvider) Call(ctx context.Context, req *runtimellm.LLMRequest) (*runtimellm.LLMResponse, error) {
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
		content = "real child result"
	}
	return &runtimellm.LLMResponse{Content: content, Model: req.Model}, nil
}

func (p *cliDirectCloseProvider) Stream(ctx context.Context, req *runtimellm.LLMRequest) (<-chan runtimellm.StreamChunk, error) {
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

func (p *cliDirectCloseProvider) CountTokens(text string) int { return len(text) }

func (p *cliDirectCloseProvider) GetCapabilities() *runtimellm.ModelCapabilities {
	return &runtimellm.ModelCapabilities{
		MaxContextTokens:  128000,
		MaxOutputTokens:   4096,
		SupportsTools:     true,
		SupportsStreaming: false,
	}
}

func (p *cliDirectCloseProvider) CheckHealth(context.Context) error { return nil }

func newCLIDirectCloseFixture(t *testing.T, provider runtimellm.Provider) (*localActorRegistry, *agentmailbox.SQLiteStore, *runtimechat.InMemoryRuntimeStore) {
	t.Helper()
	ctx := context.Background()
	sessionStore := runtimechat.NewInMemoryStorage()
	parent := runtimechat.NewSession("cli-direct-close-user")
	parent.ID = "cli-direct-close-parent"
	require.NoError(t, sessionStore.Save(ctx, parent))

	runtimeStore := runtimechat.NewInMemoryRuntimeStore(256)
	eventBus := runtimeevents.NewBusWithRetention(256)
	llmRuntime := runtimellm.NewLLMRuntime(&runtimellm.RuntimeConfig{
		DefaultProvider: "direct-close-test",
		DefaultModel:    "direct-close-model",
	})
	require.NoError(t, llmRuntime.RegisterProvider("direct-close-test", provider))
	require.NoError(t, llmRuntime.RegisterProviderAlias("direct-close-model", "direct-close-test"))

	var host *localChatRuntimeHost
	hub := runtimechat.NewSessionHub(func(sessionID string) (*runtimechat.SessionActor, error) {
		a := agent.NewAgentWithLLM(&agent.Config{
			Name:     "cli-direct-close-child",
			Provider: "direct-close-test",
			Model:    "direct-close-model",
			MaxSteps: 4,
		}, nil, llmRuntime)
		a.SetToolExecutionPolicy(runtimepolicy.NewToolExecutionPolicy([]string{}, false))
		return runtimechat.NewSessionActor(sessionID, runtimechat.SessionActorConfig{
			Agent:        a,
			LLMRuntime:   llmRuntime,
			SessionStore: sessionStore,
			StateStore:   runtimeStore,
			EventStore:   runtimeStore,
			EventBus:     eventBus,
			DirectClose:  localDirectCloseHooks(host),
		})
	})
	t.Cleanup(hub.StopAll)

	mailbox, err := agentmailbox.OpenSQLiteStore(t.TempDir() + "/direct-close-mailbox.sqlite")
	require.NoError(t, err)
	t.Cleanup(func() { _ = mailbox.Close() })

	host = &localChatRuntimeHost{
		SessionHub:   hub,
		RuntimeStore: runtimeStore,
		EventStore:   runtimeStore,
		EventBus:     eventBus,
		SessionStore: sessionStore,
		SessionUser:  parent.UserID,
		AgentMailbox: mailbox,
	}
	return newLocalActorRegistry(host), mailbox, runtimeStore
}

func cliDirectCloseContext(turnID string) context.Context {
	ctx := toolctx.WithSessionID(context.Background(), "cli-direct-close-parent")
	return agent.WithTurnID(ctx, turnID)
}

func cliDirectCloseKey(childID string) agentmailbox.DirectExecutionKey {
	return agentmailbox.DirectExecutionKey{
		ParentSessionID: "cli-direct-close-parent",
		OriginTurnID:    "cli-direct-close-turn",
		TaskID:          childID,
	}
}

func waitCLIDirectTerminal(t *testing.T, mailbox *agentmailbox.SQLiteStore, key agentmailbox.DirectExecutionKey, want agentmailbox.Status) agentmailbox.Message {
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

func cliTerminalEvent(t *testing.T, store *runtimechat.InMemoryRuntimeStore, childID string) runtimeevents.Event {
	t.Helper()
	var terminal runtimeevents.Event
	require.Eventually(t, func() bool {
		events, err := store.ListEvents(context.Background(), childID, 0, 128)
		if err != nil {
			return false
		}
		for _, event := range events {
			if event.Type == runtimechat.EventSessionEnd && runtimechat.IsFinalChildCompletionEvent(event) {
				terminal = event
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)
	return terminal
}

func TestLocalActorRegistryDirectCloseRunningChildReportsThroughMailboxOnce(t *testing.T) {
	provider := &cliDirectCloseProvider{entered: make(chan struct{}), release: make(chan struct{}), block: true}
	registry, mailbox, runtimeStore := newCLIDirectCloseFixture(t, provider)
	ctx, cancel := context.WithTimeout(cliDirectCloseContext("cli-direct-close-turn"), 5*time.Second)
	defer cancel()

	const childID = "cli-direct-close-running-child"
	result, err := registry.Spawn(ctx, "cli-direct-close-parent", toolbroker.SpawnAgentArgs{
		ID:        childID,
		Message:   "wait at the barrier",
		AgentType: "worker",
	})
	require.NoError(t, err)
	require.True(t, result.Queued)
	select {
	case <-provider.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("direct child never reached the controlled executor")
	}

	closeReceipt, err := registry.Close(ctx, childID)
	require.NoError(t, err)
	requireMailboxSignalReceipt(t, closeReceipt, toolbroker.AgentMailboxSignalClose)
	require.Equal(t, []string{childID}, closeReceipt.SignalTargets)

	key := cliDirectCloseKey(childID)
	message := waitCLIDirectTerminal(t, mailbox, key, agentmailbox.StatusCanceled)
	require.Equal(t, agentmailbox.KindTerminal, message.Kind)
	require.Equal(t, agentmailbox.StatusCanceled, message.Status)
	require.Equal(t, childID, message.TaskID)
	require.Equal(t, []string{childID}, func() []string {
		tasks, listErr := mailbox.ListRequiredTasks(context.Background(), key.ParentSessionID, key.OriginTurnID)
		require.NoError(t, listErr)
		return tasks
	}())

	event := cliTerminalEvent(t, runtimeStore, childID)
	require.Equal(t, "agent_session_closed", event.Payload["cancel_reason"])
	require.Equal(t, "agent_session_closed", event.Payload["close_reason"])
	require.Eventually(t, func() bool {
		intent, found, err := mailbox.ReadDirectCloseIntent(context.Background(), key)
		return err == nil && found && intent.Phase == agentmailbox.DirectClosePhaseClosed
	}, 3*time.Second, 10*time.Millisecond, "recipient close must complete its durable close-intent audit row")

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

	_, err = registry.Close(ctx, childID)
	require.NoError(t, err, "repeated close only queues another recipient instruction")
	pending, err = mailbox.ListPendingMessages(context.Background(), time.Now().UTC().Add(time.Second), 32)
	require.NoError(t, err)
	require.Empty(t, pending)
	parentMessages, err = mailbox.ReadAfter(context.Background(), key.ParentSessionID, agentmailbox.ConsumerParent, 0, 32)
	require.NoError(t, err)
	require.Len(t, parentMessages, 1, "repeated close must not create another terminal/outbox result")
}

func TestLocalActorRegistryDirectCloseCompletedChildKeepsRealResult(t *testing.T) {
	provider := &cliDirectCloseProvider{entered: make(chan struct{}), block: false, content: "completed child output"}
	registry, mailbox, runtimeStore := newCLIDirectCloseFixture(t, provider)
	ctx, cancel := context.WithTimeout(cliDirectCloseContext("cli-direct-close-turn"), 5*time.Second)
	defer cancel()

	const childID = "cli-direct-close-completed-child"
	result, err := registry.Spawn(ctx, "cli-direct-close-parent", toolbroker.SpawnAgentArgs{
		ID:        childID,
		Message:   "finish normally",
		AgentType: "worker",
	})
	require.NoError(t, err)
	require.True(t, result.Queued)
	key := cliDirectCloseKey(childID)
	message := waitCLIDirectTerminal(t, mailbox, key, agentmailbox.StatusCompleted)
	require.Equal(t, agentmailbox.StatusCompleted, message.Status)

	closeReceipt, err := registry.Close(ctx, childID)
	require.NoError(t, err)
	requireMailboxSignalReceipt(t, closeReceipt, toolbroker.AgentMailboxSignalClose)
	require.Equal(t, []string{childID}, closeReceipt.SignalTargets)
	stored, found, err := mailbox.ReadDirectTerminal(context.Background(), key)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, message.MessageID, stored.MessageID)
	require.Equal(t, agentmailbox.StatusCompleted, stored.Status, "close after completion must not replace the real result with canceled")

	event := cliTerminalEvent(t, runtimeStore, childID)
	require.Equal(t, true, event.Payload["success"])

	pending, err := mailbox.ListPendingMessages(context.Background(), time.Now().UTC().Add(time.Second), 32)
	require.NoError(t, err)
	require.Len(t, pending, 1, "close after completion must retain the one real outbox result")
	require.Equal(t, message.MessageID, pending[0].Message.MessageID)
	require.Equal(t, agentmailbox.StatusCompleted, pending[0].Message.Status)
}
