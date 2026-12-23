package commands

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

type temporarilyFailingDirectTerminalStore struct {
	*agentmailbox.MemoryStore
	failures int
}

func (s *temporarilyFailingDirectTerminalStore) CommitDirectTerminal(ctx context.Context, message agentmailbox.Message) (agentmailbox.Message, bool, error) {
	if s.failures > 0 {
		s.failures--
		return agentmailbox.Message{}, false, errors.New("temporary direct terminal store outage")
	}
	return s.MemoryStore.CommitDirectTerminal(ctx, message)
}

func TestLocalCompletionReplayUsesExistingMailboxMaintenanceAfterLiveFailure(t *testing.T) {
	ctx := context.Background()
	host, child, mailbox := newLocalCompletionRoundsHost(t)
	flaky := &temporarilyFailingDirectTerminalStore{MemoryStore: mailbox, failures: 3}
	host.AgentMailbox = flaky
	key, err := mailbox.RegisterDirectRequiredTask(ctx, agentmailbox.DirectExecutionKey{
		ParentSessionID: localMirrorTestParent, OriginTurnID: "parent-turn", TaskID: child.ID,
	})
	require.NoError(t, err)
	event := localCompletionRoundEvent(child.ID, key, 1)
	_, err = host.EventStore.AppendEvent(ctx, event)
	require.NoError(t, err)
	host.ActorRegistry.subscribeLocalAgentCompletion(localMirrorTestParent, child)
	host.EventBus.Publish(event)
	if _, found, err := mailbox.ReadDirectTerminal(ctx, key); err != nil || found {
		t.Fatalf("live failure unexpectedly committed terminal: found=%t err=%v", found, err)
	}

	runner := agentmailbox.NewRelayRunner(&agentmailbox.Relay{
		Outbox: agentmailbox.NewMemoryOutbox(), Mailbox: flaky,
	})
	runner.Interval = time.Millisecond
	runner.MaintenanceInterval = 5 * time.Millisecond
	runner.OnMaintenance = func(passCtx context.Context) { host.replayLocalChildCompletions(passCtx) }
	require.NoError(t, runner.Start(ctx))
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = runner.Stop(stopCtx)
	})
	require.Eventually(t, func() bool {
		message, found, readErr := mailbox.ReadDirectTerminal(ctx, key)
		return readErr == nil && found && message.Status == agentmailbox.StatusCompleted
	}, time.Second, time.Millisecond, "existing relay maintenance should replay the durable child terminal")
	// The terminal commit precedes the display mirror. Join the existing
	// runner before checking its side effects, rather than racing the callback.
	stopCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	require.NoError(t, runner.Stop(stopCtx))
	require.Equal(t, 1, countCompletionMirrors(t, host.EventStore, localMirrorTestParent))
}

func TestLocalHostRecoveryWakesActorForUnconsumedInitialDispatch(t *testing.T) {
	ctx := context.Background()
	const parentID, childID = "initial-dispatch-parent", "initial-dispatch-child"
	storage := runtimechat.NewInMemoryStorage()
	parent := &runtimechat.Session{ID: parentID, UserID: "initial-dispatch-user", State: runtimechat.StateActive}
	child := &runtimechat.Session{ID: childID, UserID: parent.UserID, State: runtimechat.StateActive}
	child.SetContext(toolbroker.AgentSessionContextRootSessionID, parent.ID)
	child.SetContext(toolbroker.AgentSessionContextParentSessionID, parent.ID)
	require.NoError(t, storage.Save(ctx, parent))
	require.NoError(t, storage.Save(ctx, child))
	runtimeStore := runtimechat.NewInMemoryRuntimeStore(64)
	llmRuntime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "gpt-4", MaxRetries: 1})
	provider := &capturingLocalChatProvider{name: "initial-dispatch-provider"}
	require.NoError(t, llmRuntime.RegisterProvider(provider.Name(), provider))
	require.NoError(t, llmRuntime.RegisterProviderAlias("gpt-4", provider.Name()))
	childAgent := agent.NewAgentWithLLM(&agent.Config{Name: "initial-dispatch-recovery", Model: "gpt-4", MaxSteps: 3}, nil, llmRuntime)
	actor, err := runtimechat.NewSessionActor(child.ID, runtimechat.SessionActorConfig{
		Agent: childAgent, LLMRuntime: llmRuntime, SessionStore: storage,
		StateStore: runtimeStore, EventStore: runtimeStore,
		TriggerTurnDrain: false, // initial dispatch still runs through recipient inbox
	})
	require.NoError(t, err)
	defer actor.Stop()
	registry, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: t.TempDir() + "/initial-dispatch-agents.sqlite",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = registry.Close() })
	_, err = registry.UpsertAgentControlAgent(context.Background(), agentcontrol.AgentRecord{
		AgentID: child.ID, SessionID: child.ID, RootSessionID: parent.ID, ParentSessionID: parent.ID,
		AgentPath: "/root/" + child.ID, Depth: 1, Status: agentcontrol.AgentStatusActive,
	})
	require.NoError(t, err)
	host := &localChatRuntimeHost{
		BaseSession:        &ChatSession{RuntimeSession: parent},
		SessionStore:       storage,
		RuntimeStore:       runtimeStore,
		EventStore:         runtimeStore,
		AgentRegistryStore: registry,
	}
	host.SessionHub = runtimechat.NewSessionHub(func(sessionID string) (*runtimechat.SessionActor, error) {
		require.Equal(t, child.ID, sessionID)
		return actor, nil
	})
	defer host.SessionHub.StopAll()

	mail := toolbroker.BuildSpawnAgentMailboxMessage(parent.ID, child.ID, "recover this initial work", child)
	_, _, err = runtimeStore.AppendAgentControlMailbox(ctx, child.ID, mail)
	require.NoError(t, err)
	require.Equal(t, 1, host.recoverLocalInitialDispatches(ctx))
	require.Eventually(t, func() bool {
		events, listErr := runtimeStore.ListEvents(ctx, child.ID, 0, 100)
		if listErr != nil {
			return false
		}
		count := 0
		for _, event := range events {
			if event.Type == runtimechat.EventTriggerTurnConsumed {
				count++
			}
		}
		return count == 1
	}, 5*time.Second, 20*time.Millisecond)
	session, err := storage.Load(ctx, child.ID)
	require.NoError(t, err)
	foundPrompt := false
	for _, message := range session.History {
		if message.Role == "user" && message.Content == "recover this initial work" {
			foundPrompt = true
		}
	}
	require.True(t, foundPrompt)
	require.Zero(t, host.recoverLocalInitialDispatches(ctx), "a consumed dispatch must not be re-admitted")
}

func TestLocalHostRecoveryWakesActorForBacklogBoundFollowup(t *testing.T) {
	ctx := context.Background()
	const parentID, childID = "followup-dispatch-parent", "followup-dispatch-child"
	storage := runtimechat.NewInMemoryStorage()
	parent := &runtimechat.Session{ID: parentID, UserID: "followup-dispatch-user", State: runtimechat.StateActive}
	child := &runtimechat.Session{ID: childID, UserID: parent.UserID, State: runtimechat.StateActive}
	child.SetContext(toolbroker.AgentSessionContextRootSessionID, parent.ID)
	child.SetContext(toolbroker.AgentSessionContextParentSessionID, parent.ID)
	require.NoError(t, storage.Save(ctx, parent))
	require.NoError(t, storage.Save(ctx, child))
	runtimeStore := runtimechat.NewInMemoryRuntimeStore(64)
	llmRuntime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "gpt-4", MaxRetries: 1})
	provider := &capturingLocalChatProvider{name: "followup-dispatch-provider"}
	require.NoError(t, llmRuntime.RegisterProvider(provider.Name(), provider))
	require.NoError(t, llmRuntime.RegisterProviderAlias("gpt-4", provider.Name()))
	childAgent := agent.NewAgentWithLLM(&agent.Config{Name: "followup-dispatch-recovery", Model: "gpt-4", MaxSteps: 3}, nil, llmRuntime)
	actor, err := runtimechat.NewSessionActor(child.ID, runtimechat.SessionActorConfig{
		Agent: childAgent, LLMRuntime: llmRuntime, SessionStore: storage,
		StateStore: runtimeStore, EventStore: runtimeStore,
		TriggerTurnDrain: false,
	})
	require.NoError(t, err)
	defer actor.Stop()
	registry, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: t.TempDir() + "/followup-dispatch-agents.sqlite",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = registry.Close() })
	_, err = registry.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
		AgentID: child.ID, SessionID: child.ID, RootSessionID: parent.ID, ParentSessionID: parent.ID,
		AgentPath: "/root/" + child.ID, Depth: 1, Status: agentcontrol.AgentStatusActive,
	})
	require.NoError(t, err)
	host := &localChatRuntimeHost{
		BaseSession:        &ChatSession{RuntimeSession: parent},
		SessionStore:       storage,
		RuntimeStore:       runtimeStore,
		EventStore:         runtimeStore,
		AgentRegistryStore: registry,
	}
	host.SessionHub = runtimechat.NewSessionHub(func(sessionID string) (*runtimechat.SessionActor, error) {
		require.Equal(t, child.ID, sessionID)
		return actor, nil
	})
	defer host.SessionHub.StopAll()

	mail := toolbroker.BuildAgentMailboxMessage(parent.ID, child.ID, "recover this bound follow-up", true)
	mail.ID = "followup-recovery-1"
	mail.Metadata["origin_turn_id"] = "parent-turn"
	mail.Metadata["execution_generation"] = int64(3)
	_, _, err = runtimeStore.AppendAgentControlMailbox(ctx, child.ID, mail)
	require.NoError(t, err)
	require.Equal(t, 1, host.recoverLocalInitialDispatches(ctx))
	require.Eventually(t, func() bool {
		events, listErr := runtimeStore.ListEvents(ctx, child.ID, 0, 100)
		if listErr != nil {
			return false
		}
		count := 0
		for _, event := range events {
			if event.Type == runtimechat.EventTriggerTurnConsumed {
				count++
			}
		}
		return count == 1
	}, 5*time.Second, 20*time.Millisecond)
	session, err := storage.Load(ctx, child.ID)
	require.NoError(t, err)
	foundPrompt := false
	for _, message := range session.History {
		if message.Role == "user" && strings.Contains(message.Content, "recover this bound follow-up") {
			foundPrompt = true
		}
	}
	require.True(t, foundPrompt)
	require.Zero(t, host.recoverLocalInitialDispatches(ctx), "a consumed follow-up must not be re-admitted")
}

func countCompletionMirrors(t *testing.T, store runtimechat.EventStore, sessionID string) int {
	t.Helper()
	events, err := store.ListEvents(context.Background(), sessionID, 0, 100)
	require.NoError(t, err)
	count := 0
	for _, event := range events {
		if event.Type == "subagent.completed" {
			count++
		}
	}
	return count
}
