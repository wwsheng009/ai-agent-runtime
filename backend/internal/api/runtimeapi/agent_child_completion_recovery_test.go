package runtimeapi

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func newAPICompletionFixture(t *testing.T) (*Handler, *chat.Session, *agentmailbox.MemoryStore, *chat.InMemoryRuntimeStore) {
	t.Helper()
	return newAPICompletionFixtureWithStorage(t, chat.NewInMemoryStorage())
}

func newAPICompletionFixtureWithStorage(t testing.TB, storage chat.SessionStorage) (*Handler, *chat.Session, *agentmailbox.MemoryStore, *chat.InMemoryRuntimeStore) {
	t.Helper()
	h := NewHandler(skill.NewRegistry(nil), nil, nil)
	manager := chat.NewSessionManager(storage, nil)
	t.Cleanup(manager.Stop)
	h.SetSessionManager(manager)
	events := chat.NewInMemoryRuntimeStore(2048)
	h.sessionRuntimeStore, h.sessionEventStore = events, events
	mailbox := agentmailbox.NewMemoryStore()
	h.SetAgentMailboxStore(mailbox)
	// Drive recovery explicitly: the independent required-task watchdog also
	// reads child metadata and would race the per-pass storage counters.
	h.stopDirectCloseRecovery()
	t.Cleanup(h.CloseSupervisionRuntime)
	child := chat.NewSession("completion-user")
	child.ID = "completion-child"
	child.SetContext(toolbroker.AgentSessionContextParentSessionID, "completion-parent")
	child.SetContext(toolbroker.AgentSessionContextRootSessionID, "completion-parent")
	child.SetContext(toolbroker.AgentSessionContextPath, "/root/completion-child")
	child.SetContext(toolbroker.AgentSessionContextDepth, 1)
	child.SetContext(toolbroker.AgentSessionContextParentTurnID, "turn-two")
	child.SetContext(toolbroker.AgentSessionContextExecutionGeneration, int64(2))
	require.NoError(t, manager.GetStorage().Save(context.Background(), child))
	return h, child, mailbox, events
}

func bindAPICompletion(t *testing.T, store *agentmailbox.MemoryStore, childID, turn string, generation int64) agentmailbox.DirectExecutionKey {
	t.Helper()
	key, err := store.RegisterDirectRequiredTask(context.Background(), agentmailbox.DirectExecutionKey{
		ParentSessionID: "completion-parent", OriginTurnID: turn,
		TaskID: childID, ExecutionGeneration: generation,
	})
	require.NoError(t, err)
	return key
}

func apiCompletionEvent(childID, turn string, generation int64) runtimeevents.Event {
	return runtimeevents.Event{
		Type: chat.EventSessionEnd, SessionID: childID, TraceID: "terminal-" + turn,
		Timestamp: time.Now().UTC(),
		Payload: map[string]interface{}{
			"final": true, "success": true, "origin_turn_id": turn,
			"execution_generation": generation, "summary": "result " + turn,
		},
	}
}

func apiCompletionRecord(childID string) agentcontrol.AgentRecord {
	return agentcontrol.AgentRecord{
		AgentID: childID, SessionID: childID, ParentSessionID: "completion-parent",
		RootSessionID: "completion-parent", AgentPath: "/root/" + childID,
		Depth: 1, Workflow: agentcontrol.WorkflowSpawnAgent,
	}
}

func apiCompletionRegistry(t *testing.T) *agentcontrol.SQLiteGlobalAgentRegistryStore {
	t.Helper()
	store, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: filepath.Join(t.TempDir(), "completion-registry.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestAPIChildCompletionTwoTurnsAndLateEvent(t *testing.T) {
	ctx := context.Background()
	h, child, mailbox, events := newAPICompletionFixture(t)
	first := bindAPICompletion(t, mailbox, child.ID, "turn-one", 1)
	second := bindAPICompletion(t, mailbox, child.ID, "turn-two", 2)
	registry := apiCompletionRegistry(t)
	h.agentControlAgentStore = registry // No unrelated lifecycle producer.
	_, err := registry.UpsertAgentControlAgent(ctx, apiCompletionRecord(child.ID))
	require.NoError(t, err)
	descendant := apiCompletionRecord("grandchild")
	descendant.ParentSessionID, descendant.AgentPath, descendant.Depth = child.ID, "/root/"+child.ID+"/grandchild", 2
	_, err = registry.UpsertAgentControlAgent(ctx, descendant)
	require.NoError(t, err)
	controller := h.getAgentSessionController()
	controller.subscribeAgentCompletion("completion-parent", child)
	original := h.childCompletionSubscriptions[child.ID]
	controller.subscribeAgentCompletion("completion-parent", child)
	require.Same(t, original, h.childCompletionSubscriptions[child.ID], "same bus subscription must update without a delivery gap")
	// Snapshot already belongs to turn two. The older event must retain turn one.
	one := apiCompletionEvent(child.ID, first.OriginTurnID, first.ExecutionGeneration)
	delete(one.Payload, "execution_generation") // Fill only from the durable binding.
	h.getRuntimeEventBus().Publish(one)
	require.True(t, h.hasAgentChildCompletionSubscription(child.ID))
	h.getRuntimeEventBus().Publish(apiCompletionEvent(child.ID, second.OriginTurnID, second.ExecutionGeneration))
	h.getRuntimeEventBus().Publish(one) // Late duplicate cannot consume turn two.
	messages, err := mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 2)
	require.Equal(t, first.OriginTurnID, messages[0].OriginTurnID)
	require.Equal(t, first.ExecutionGeneration, messages[0].ExecutionGeneration)
	require.Equal(t, second.OriginTurnID, messages[1].OriginTurnID)
	require.Equal(t, second.ExecutionGeneration, messages[1].ExecutionGeneration)
	mirrors, err := events.ListEvents(ctx, "completion-parent", 0, 10)
	require.NoError(t, err)
	require.Len(t, mirrors, 3, "one display mirror per bus event, not per subscribe call")
	rows, err := registry.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{IncludeClosed: true})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, row := range rows {
		require.False(t, row.Closed(), "terminal must not close reusable child subtree")
	}
}

func TestAPIChildCompletionReplayAllFinalsDespiteNewerState(t *testing.T) {
	ctx := context.Background()
	h, child, mailbox, events := newAPICompletionFixture(t)
	first := bindAPICompletion(t, mailbox, child.ID, "turn-one", 1)
	second := bindAPICompletion(t, mailbox, child.ID, "turn-two", 2)
	bindAPICompletion(t, mailbox, child.ID, "turn-three", 3)
	child.SetContext(toolbroker.AgentSessionContextParentTurnID, "turn-three")
	child.SetContext(toolbroker.AgentSessionContextExecutionGeneration, int64(3))
	require.NoError(t, h.sessionManager.GetStorage().Save(ctx, child))
	for _, key := range []agentmailbox.DirectExecutionKey{first, second} {
		event := apiCompletionEvent(child.ID, key.OriginTurnID, key.ExecutionGeneration)
		event.Timestamp = time.Now().Add(-time.Hour)
		_, err := events.AppendEvent(ctx, event)
		require.NoError(t, err)
	}
	parked := apiCompletionEvent(child.ID, "turn-three", 3)
	parked.Payload["final"] = false // Must continue to earlier real terminals.
	_, err := events.AppendEvent(ctx, parked)
	require.NoError(t, err)
	require.NoError(t, events.SaveState(ctx, &chat.RuntimeState{
		SessionID: child.ID, Status: chat.SessionRunning, UpdatedAt: time.Now().UTC(),
	}))
	controller := h.getAgentSessionController()
	record := apiCompletionRecord(child.ID)
	require.True(t, h.recoverAgentChildCompletion(ctx, controller, events, record))
	require.True(t, h.recoverAgentChildCompletion(ctx, controller, events, record), "replay must be idempotent")
	messages, err := mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 2)
	require.Equal(t, "result turn-one", messages[0].Summary)
	require.Equal(t, first.ExecutionGeneration, messages[0].ExecutionGeneration)
	require.Equal(t, second.ExecutionGeneration, messages[1].ExecutionGeneration)
	require.True(t, h.hasAgentChildCompletionSubscription(child.ID), "terminal replay must retain future subscription")
	h.getRuntimeEventBus().Publish(apiCompletionEvent(child.ID, "turn-three", 3))
	messages, err = mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 3)
}

func TestAPIChildCompletionSkipsNonFinalLiveAndReplay(t *testing.T) {
	ctx := context.Background()
	h, child, mailbox, events := newAPICompletionFixture(t)
	bindAPICompletion(t, mailbox, child.ID, "turn-two", 2)
	h.getAgentSessionController().subscribeAgentCompletion("completion-parent", child)
	for _, eventType := range []string{chat.EventSessionEnd, chat.EventSessionInterrupted} {
		event := apiCompletionEvent(child.ID, "turn-two", 2)
		event.Type, event.Payload["final"] = eventType, false
		_, err := events.AppendEvent(ctx, event)
		require.NoError(t, err)
		h.getRuntimeEventBus().Publish(event)
	}
	terminals, err := apiChildTerminalEvents(ctx, events, child.ID)
	require.NoError(t, err)
	require.Empty(t, terminals)
	messages, err := mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Empty(t, messages)
	h.getRuntimeEventBus().Publish(apiCompletionEvent(child.ID, "turn-two", 2))
	messages, err = mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
}

func TestAPIChildCompletionBadPartialIdentityDoesNotSuppressLaterReplay(t *testing.T) {
	ctx := context.Background()
	h, child, mailbox, events := newAPICompletionFixture(t)
	bindAPICompletion(t, mailbox, child.ID, "turn-one", 1)
	bindAPICompletion(t, mailbox, child.ID, "turn-two", 2)
	bad := apiCompletionEvent(child.ID, "unbound-turn", 1)
	delete(bad.Payload, "execution_generation")
	h.getAgentSessionController().subscribeAgentCompletion("completion-parent", child)
	h.getRuntimeEventBus().Publish(bad)
	messages, err := mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Empty(t, messages, "partial identity requires an unambiguous durable binding")
	for _, event := range []runtimeevents.Event{bad, apiCompletionEvent(child.ID, "turn-two", 2)} {
		_, err := events.AppendEvent(ctx, event)
		require.NoError(t, err)
	}
	require.False(t, h.recoverAgentChildCompletion(ctx, h.getAgentSessionController(), events, apiCompletionRecord(child.ID)), "bad identity remains retryable")
	messages, err = mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1, "one bad terminal must not suppress later valid events")
	require.Equal(t, "turn-two", messages[0].OriginTurnID)
	require.EqualValues(t, 2, messages[0].ExecutionGeneration)
}

// Expose only EventStore, intentionally hiding the tail capability.
type apiCompletionNoTailStore struct{ chat.EventStore }

func TestAPIChildCompletionStartupWithoutQueryOrTail(t *testing.T) {
	ctx := context.Background()
	h, child, mailbox, events := newAPICompletionFixture(t)
	bindAPICompletion(t, mailbox, child.ID, "turn-two", 2)
	h.sessionEventStore = apiCompletionNoTailStore{EventStore: events}
	registry := apiCompletionRegistry(t)
	_, err := registry.UpsertAgentControlAgent(ctx, apiCompletionRecord(child.ID))
	require.NoError(t, err)
	h.SetAgentControlAgentStore(registry)
	t.Cleanup(h.CloseSupervisionRuntime)
	require.Eventually(t, func() bool {
		return h.hasAgentChildCompletionSubscription(child.ID)
	}, 3*time.Second, 5*time.Millisecond, "host startup must subscribe without any GET/materialize query")
	h.getRuntimeEventBus().Publish(apiCompletionEvent(child.ID, "turn-two", 2))
	messages, err := mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
}

func TestAPIChildCompletionStartupDependencyInstallationOrder(t *testing.T) {
	for _, missing := range []string{"mailbox", "session-manager"} {
		t.Run(missing, func(t *testing.T) {
			ctx := context.Background()
			h, child, mailbox, events := newAPICompletionFixture(t)
			bindAPICompletion(t, mailbox, child.ID, "turn-two", 2)
			registry := apiCompletionRegistry(t)
			h.agentControlAgentStore = registry // Only explicit lifecycle passes.
			_, err := registry.UpsertAgentControlAgent(ctx, apiCompletionRecord(child.ID))
			require.NoError(t, err)
			_, err = events.AppendEvent(ctx, apiCompletionEvent(child.ID, "turn-two", 2))
			require.NoError(t, err)
			manager := h.sessionManager
			if missing == "mailbox" {
				h.SetAgentMailboxStore(nil)
			} else {
				h.SetSessionManager(nil)
			}
			h.recoverAgentChildCompletions(ctx, registry)
			require.Empty(t, h.childCompletionReplayChildren, "missing dependency must not consume the replay claim")
			if missing == "mailbox" {
				h.SetAgentMailboxStore(mailbox)
			} else {
				h.SetSessionManager(manager)
			}
			require.True(t, h.hasAgentChildCompletionSubscription(child.ID))
			messages, err := mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
			require.NoError(t, err)
			require.Len(t, messages, 1, "dependency installation must recover without a query or periodic tick")
		})
	}
}

func TestAPIChildCompletionReplayWindowAndScanBound(t *testing.T) {
	ctx := context.Background()
	events := chat.NewInMemoryRuntimeStore(2048)
	old := apiCompletionEvent("child", "expired", 1)
	old.Timestamp = time.Now().Add(-apiChildCompletionReplayWindow - time.Hour)
	_, err := events.AppendEvent(ctx, old)
	require.NoError(t, err)
	recent := apiCompletionEvent("child", "recent", 2)
	_, err = events.AppendEvent(ctx, recent)
	require.NoError(t, err)
	terminals, err := apiChildTerminalEvents(ctx, events, "child")
	require.NoError(t, err)
	require.Len(t, terminals, 2, "age filtering requires execution identity and must not happen in the tail reader")
	for i := 0; i < apiChildCompletionReplayScan; i++ {
		_, err = events.AppendEvent(ctx, runtimeevents.Event{SessionID: "child", Type: "progress"})
		require.NoError(t, err)
	}
	terminals, err = apiChildTerminalEvents(ctx, events, "child")
	require.NoError(t, err)
	require.Empty(t, terminals, "tail replay must not read beyond the configured scan bound")
}

func TestAPIChildCompletionReplayAppliesAgeOnlyToUnboundLegacy(t *testing.T) {
	for _, tc := range []struct {
		name  string
		bound bool
		old   bool
		want  int
	}{
		{name: "old_bound_execution", bound: true, old: true, want: 1},
		{name: "old_unbound_legacy", old: true},
		{name: "recent_unbound_legacy", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h, child, mailbox, events := newAPICompletionFixture(t)
			event := apiCompletionEvent(child.ID, "turn-one", 1)
			if tc.old {
				event.Timestamp = time.Now().Add(-apiChildCompletionReplayWindow - time.Hour)
			}
			delete(event.Payload, "execution_generation")
			if tc.bound {
				bindAPICompletion(t, mailbox, child.ID, "turn-one", 1)
				bindAPICompletion(t, mailbox, child.ID, "turn-two", 2)
			} else {
				delete(event.Payload, "origin_turn_id")
				child.SetContext(toolbroker.AgentSessionContextParentTurnID, "")
				child.SetContext(toolbroker.AgentSessionContextExecutionGeneration, int64(0))
				require.NoError(t, h.sessionManager.GetStorage().Save(ctx, child))
			}
			_, err := events.AppendEvent(ctx, event)
			require.NoError(t, err)
			require.True(t, h.recoverAgentChildCompletion(ctx, h.getAgentSessionController(), events, apiCompletionRecord(child.ID)))
			messages, err := mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
			require.NoError(t, err)
			require.Len(t, messages, tc.want)
			if tc.bound {
				require.Equal(t, "turn-one", messages[0].OriginTurnID)
				require.EqualValues(t, 1, messages[0].ExecutionGeneration)
			}
		})
	}
}

func TestAPIChildCompletionRecoveryPagesPastUnrelatedRoots(t *testing.T) {
	ctx := context.Background()
	h, child, mailbox, events := newAPICompletionFixture(t)
	bindAPICompletion(t, mailbox, child.ID, "turn-two", 2)
	registry := apiCompletionRegistry(t)
	for i := 0; i < apiChildCompletionCandidateLimit; i++ {
		id := fmt.Sprintf("unrelated-root-%d", i)
		_, err := registry.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
			AgentID: id, RootSessionID: id, SessionID: id, AgentPath: "/root",
		})
		require.NoError(t, err)
	}
	_, err := registry.UpsertAgentControlAgent(ctx, apiCompletionRecord(child.ID))
	require.NoError(t, err)
	_, err = events.AppendEvent(ctx, apiCompletionEvent(child.ID, "turn-two", 2))
	require.NoError(t, err)
	h.recoverAgentChildCompletions(ctx, registry)
	require.True(t, h.hasAgentChildCompletionSubscription(child.ID))
	messages, err := mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1, "first registry page must not starve later children")
}

func TestAPIChildCompletionBatchContextStaysOwnedByOutbox(t *testing.T) {
	ctx := context.Background()
	h, child, mailbox, events := newAPICompletionFixture(t)
	child.SetContext(agentcontrol.SessionContextBatchID, "owned-batch")
	require.NoError(t, h.sessionManager.GetStorage().Save(ctx, child))
	bindAPICompletion(t, mailbox, child.ID, "turn-two", 2)
	h.getAgentSessionController().subscribeAgentCompletion("completion-parent", child)
	event := apiCompletionEvent(child.ID, "turn-two", 2)
	_, err := events.AppendEvent(ctx, event)
	require.NoError(t, err)
	require.True(t, h.recoverAgentChildCompletion(ctx, h.getAgentSessionController(), events, apiCompletionRecord(child.ID)))
	h.getRuntimeEventBus().Publish(event)
	require.False(t, h.hasAgentChildCompletionSubscription(child.ID))
	messages, err := mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Empty(t, messages)
}

func TestAPIChildRecoveryWakesActorForUnconsumedInitialDispatch(t *testing.T) {
	ctx := context.Background()
	h, child, mailbox, events := newAPICompletionFixture(t)
	_, err := mailbox.RegisterDirectRequiredTask(ctx, agentmailbox.DirectExecutionKey{
		ParentSessionID: "completion-parent", OriginTurnID: "turn-two",
		TaskID: child.ID, ExecutionGeneration: 2,
	})
	require.NoError(t, err)
	registry := apiCompletionRegistry(t)
	_, err = registry.UpsertAgentControlAgent(ctx, apiCompletionRecord(child.ID))
	require.NoError(t, err)
	h.agentControlAgentStore = registry

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "gpt-4", MaxRetries: 1})
	childAgent := agent.NewAgentWithLLM(&agent.Config{Name: "api-initial-dispatch-recovery", Model: "gpt-4", MaxSteps: 1}, nil, runtime)
	actor, err := chat.NewSessionActor(child.ID, chat.SessionActorConfig{
		Agent: childAgent, LLMRuntime: runtime, SessionStore: h.sessionManager.GetStorage(),
		StateStore: events, EventStore: events, EventBus: h.getRuntimeEventBus(),
		TriggerTurnDrain: false,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)
	h.sessionHub = chat.NewSessionHub(func(sessionID string) (*chat.SessionActor, error) {
		require.Equal(t, child.ID, sessionID)
		return actor, nil
	})
	t.Cleanup(func() {
		if h.sessionHub != nil {
			h.sessionHub.StopAll()
		}
	})

	mail := toolbroker.BuildSpawnAgentMailboxMessage("completion-parent", child.ID, "recover API initial dispatch", child)
	_, _, err = events.AppendAgentControlMailbox(ctx, child.ID, mail)
	require.NoError(t, err)
	require.True(t, h.recoverAgentChildCompletion(ctx, h.getAgentSessionController(), events, apiCompletionRecord(child.ID)))
	require.Eventually(t, func() bool {
		rows, listErr := events.ListEvents(ctx, child.ID, 0, 100)
		if listErr != nil {
			return false
		}
		for _, row := range rows {
			if row.Type == chat.EventTriggerTurnConsumed {
				return true
			}
		}
		return false
	}, 5*time.Second, 20*time.Millisecond)
}

func TestAPIChildRecoveryWakesActorForBacklogBoundFollowup(t *testing.T) {
	ctx := context.Background()
	h, child, _, events := newAPICompletionFixture(t)
	registry := apiCompletionRegistry(t)
	_, err := registry.UpsertAgentControlAgent(ctx, apiCompletionRecord(child.ID))
	require.NoError(t, err)
	h.agentControlAgentStore = registry

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "gpt-4", MaxRetries: 1})
	childAgent := agent.NewAgentWithLLM(&agent.Config{Name: "api-followup-dispatch-recovery", Model: "gpt-4", MaxSteps: 1}, nil, runtime)
	actor, err := chat.NewSessionActor(child.ID, chat.SessionActorConfig{
		Agent: childAgent, LLMRuntime: runtime, SessionStore: h.sessionManager.GetStorage(),
		StateStore: events, EventStore: events, EventBus: h.getRuntimeEventBus(),
		TriggerTurnDrain: false,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)
	h.sessionHub = chat.NewSessionHub(func(sessionID string) (*chat.SessionActor, error) {
		require.Equal(t, child.ID, sessionID)
		return actor, nil
	})
	t.Cleanup(func() {
		if h.sessionHub != nil {
			h.sessionHub.StopAll()
		}
	})
	mail := toolbroker.BuildAgentMailboxMessage("completion-parent", child.ID, "recover API bound follow-up", true)
	mail.ID = "api-followup-recovery-1"
	mail.Metadata["origin_turn_id"] = "turn-two"
	mail.Metadata["execution_generation"] = int64(2)
	_, _, err = events.AppendAgentControlMailbox(ctx, child.ID, mail)
	require.NoError(t, err)
	require.True(t, h.recoverAgentChildCompletion(ctx, h.getAgentSessionController(), events, apiCompletionRecord(child.ID)))
	require.Eventually(t, func() bool {
		rows, listErr := events.ListEvents(ctx, child.ID, 0, 100)
		if listErr != nil {
			return false
		}
		for _, row := range rows {
			if row.Type == chat.EventTriggerTurnConsumed {
				return true
			}
		}
		return false
	}, 5*time.Second, 20*time.Millisecond)
	require.Eventually(t, func() bool {
		pending, probeErr := chat.HasPendingExplicitMailboxDispatch(ctx, child.ID, events, events)
		return probeErr == nil && !pending
	}, 5*time.Second, 20*time.Millisecond)
}
