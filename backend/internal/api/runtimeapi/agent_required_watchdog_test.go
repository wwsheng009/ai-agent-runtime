package runtimeapi

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
)

const (
	apiRequiredWatchParent = "api-watchdog-parent"
	apiRequiredWatchTurn   = "api-watchdog-turn"
	apiRequiredWatchChild  = "api-watchdog-child"
)

type apiRequiredWatchStatusOnlyStore struct {
	inner *chat.InMemoryRuntimeStore
}

func (s apiRequiredWatchStatusOnlyStore) LoadState(ctx context.Context, sessionID string) (*chat.RuntimeState, error) {
	return s.inner.LoadState(ctx, sessionID)
}

func (s apiRequiredWatchStatusOnlyStore) SaveState(ctx context.Context, state *chat.RuntimeState) error {
	return s.inner.SaveState(ctx, state)
}

func (s apiRequiredWatchStatusOnlyStore) DeleteState(ctx context.Context, sessionID string) error {
	return s.inner.DeleteState(ctx, sessionID)
}

func apiRequiredWatchStores(t *testing.T) []agentmailbox.Store {
	t.Helper()
	stores := []agentmailbox.Store{agentmailbox.NewMemoryStore()}
	sqlite, err := agentmailbox.OpenSQLiteStore(filepath.Join(t.TempDir(), "api-watchdog.sqlite"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlite.Close() })
	return append(stores, sqlite)
}

func newAPIRequiredWatchdogFixture(t *testing.T, store agentmailbox.Store) (*Handler, *chat.InMemoryRuntimeStore) {
	t.Helper()
	ctx := context.Background()
	h := NewHandler(skill.NewRegistry(nil), nil, nil)
	manager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	t.Cleanup(manager.Stop)
	h.SetSessionManager(manager)
	events := chat.NewInMemoryRuntimeStore(2048)
	h.sessionRuntimeStore, h.sessionEventStore = events, events
	h.sessionLeaseStore = events
	h.agentMailboxMu.Lock()
	h.agentMailbox = store
	h.agentMailboxMu.Unlock()
	parent := chat.NewSession("watchdog-user")
	parent.ID = apiRequiredWatchParent
	parent.State = chat.StateActive
	require.NoError(t, manager.GetStorage().Save(ctx, parent))
	child := chat.NewSession("watchdog-user")
	child.ID = apiRequiredWatchChild
	child.State = chat.StateActive
	require.NoError(t, manager.GetStorage().Save(ctx, child))
	return h, events
}

func registerAPIRequiredWatch(t *testing.T, store agentmailbox.Store, generation int64) agentmailbox.DirectExecutionKey {
	t.Helper()
	key := agentmailbox.DirectExecutionKey{
		ParentSessionID:     apiRequiredWatchParent,
		OriginTurnID:        apiRequiredWatchTurn,
		TaskID:              apiRequiredWatchChild,
		ExecutionGeneration: generation,
	}
	_, err := store.(agentmailbox.DirectExecutionBindingStore).RegisterDirectRequiredTask(context.Background(), key)
	require.NoError(t, err)
	return key
}

func primeAPIRequiredWatch(t *testing.T, store agentmailbox.Store, key agentmailbox.DirectExecutionKey, attempts int) {
	t.Helper()
	now := time.Now().UTC()
	_, err := store.(agentmailbox.RequiredTaskWatchStore).RecordRequiredTaskWatch(context.Background(),
		agentmailbox.RequiredTaskWatchState{
			ParentSessionID:     key.ParentSessionID,
			TurnID:              key.OriginTurnID,
			TaskID:              key.TaskID,
			ExecutionGeneration: key.ExecutionGeneration,
		},
		agentmailbox.RequiredTaskWatchUpdate{
			Liveness:      agentmailbox.RequiredTaskLivenessIdle,
			Attempts:      attempts,
			NextAttemptAt: now.Add(-time.Second),
			Reason:        "stalled",
			ObservedAt:    now.Add(-time.Minute),
		})
	require.NoError(t, err)
}

func apiRequiredWatchAttention(t *testing.T, ctx context.Context, store agentmailbox.Store) agentmailbox.Message {
	t.Helper()
	if outbox, ok := store.(agentmailbox.MessageOutboxStore); ok {
		pending, err := outbox.ListPendingMessages(ctx, time.Now().UTC().Add(time.Minute), 10)
		require.NoError(t, err)
		for _, row := range pending {
			if row.Message.Kind == agentmailbox.KindAttention {
				return row.Message
			}
		}
	}
	messages, err := store.ReadAfter(ctx, apiRequiredWatchParent, agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	for _, message := range messages {
		if message.Kind == agentmailbox.KindAttention {
			return message
		}
	}
	require.FailNow(t, "required task attention message was not persisted")
	return agentmailbox.Message{}
}

func installAPIRequiredWatchActor(t *testing.T, h *Handler) {
	t.Helper()
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "gpt-4", MaxRetries: 1})
	childAgent := agent.NewAgentWithLLM(&agent.Config{Name: "api-watchdog-child", Model: "gpt-4", MaxSteps: 1}, nil, runtime)
	actor, err := chat.NewSessionActor(apiRequiredWatchChild, chat.SessionActorConfig{
		Agent: childAgent, LLMRuntime: runtime, SessionStore: h.sessionManager.GetStorage(),
		StateStore: h.sessionRuntimeStore, EventStore: h.sessionEventStore,
		TriggerTurnDrain: false,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)
	h.sessionRuntimeMu.Lock()
	h.sessionHub = chat.NewSessionHub(func(sessionID string) (*chat.SessionActor, error) {
		require.Equal(t, apiRequiredWatchChild, sessionID)
		return actor, nil
	})
	h.sessionRuntimeMu.Unlock()
	t.Cleanup(func() {
		if hub := h.getSessionHub(); hub != nil {
			hub.StopAll()
		}
	})
}

func TestAPIRequiredTaskLivenessClassification(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	h, events := newAPIRequiredWatchdogFixture(t, store)
	task := agentmailbox.RequiredTaskWatchState{TaskID: apiRequiredWatchChild}

	liveness, _, err := h.requiredTaskLiveness(ctx, task)
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessIdle, liveness)

	require.NoError(t, events.SaveState(ctx, &chat.RuntimeState{
		SessionID: apiRequiredWatchChild, Status: chat.SessionRunning,
	}))
	liveness, _, err = h.requiredTaskLiveness(ctx, task)
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessNoLease, liveness, "running without a lease must not classify alive")

	_, err = events.AcquireLease(ctx, chat.LeaseRequest{
		SessionID: apiRequiredWatchChild, OwnerID: "expired-owner", TTL: time.Minute,
		Now: time.Now().UTC().Add(-time.Hour),
	})
	require.NoError(t, err)
	liveness, _, err = h.requiredTaskLiveness(ctx, task)
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessNoLease, liveness)

	_, err = events.AcquireLease(ctx, chat.LeaseRequest{
		SessionID: apiRequiredWatchChild, OwnerID: "live-owner", TTL: time.Minute,
		Now: time.Now().UTC(),
	})
	require.NoError(t, err)
	liveness, _, err = h.requiredTaskLiveness(ctx, task)
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessAlive, liveness)

	require.NoError(t, events.SaveState(ctx, &chat.RuntimeState{
		SessionID: apiRequiredWatchChild, Status: chat.SessionStopped,
	}))
	liveness, _, err = h.requiredTaskLiveness(ctx, task)
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessIdle, liveness)

	liveness, _, err = h.requiredTaskLiveness(ctx, agentmailbox.RequiredTaskWatchState{TaskID: "missing-watchdog-child"})
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessMissing, liveness)

	child, err := h.sessionManager.GetStorage().Load(ctx, apiRequiredWatchChild)
	require.NoError(t, err)
	child.State = chat.StateClosed
	require.NoError(t, h.sessionManager.GetStorage().Save(ctx, child))
	liveness, _, err = h.requiredTaskLiveness(ctx, task)
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessClosed, liveness)
}

func TestAPIRequiredTaskLivenessRequiresLeaseStore(t *testing.T) {
	ctx := context.Background()
	h, events := newAPIRequiredWatchdogFixture(t, agentmailbox.NewMemoryStore())
	require.NoError(t, events.SaveState(ctx, &chat.RuntimeState{
		SessionID: apiRequiredWatchChild, Status: chat.SessionRunning,
	}))
	h.sessionRuntimeMu.Lock()
	h.sessionRuntimeStore = apiRequiredWatchStatusOnlyStore{inner: events}
	h.sessionLeaseStore = nil
	h.sessionRuntimeMu.Unlock()

	liveness, _, err := h.requiredTaskLiveness(ctx, agentmailbox.RequiredTaskWatchState{TaskID: apiRequiredWatchChild})
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessNoLease, liveness,
		"progress status without any lease store must not classify alive")
}

func TestAPIRequiredTaskReconcileWakesThenEscalatesAttention(t *testing.T) {
	ctx := context.Background()
	for _, store := range apiRequiredWatchStores(t) {
		t.Run(fmt.Sprintf("%T", store), func(t *testing.T) {
			h, _ := newAPIRequiredWatchdogFixture(t, store)
			installAPIRequiredWatchActor(t, h)
			key := registerAPIRequiredWatch(t, store, 2)
			primeAPIRequiredWatch(t, store, key, 2)

			result, err := h.reconcilePendingRequiredTasks(ctx)
			require.NoError(t, err)
			require.Equal(t, 1, result.Scanned)
			require.Equal(t, 1, result.Attention)
			require.Zero(t, result.Woken)
			_, exists := h.getSessionHub().Get(apiRequiredWatchChild)
			require.True(t, exists, "stalled wake should materialize the child actor")

			message := apiRequiredWatchAttention(t, ctx, store)
			require.Equal(t, agentmailbox.KindAttention, message.Kind)
			require.Equal(t, agentmailbox.StatusNeedsAttention, message.Status)
			require.Equal(t, key.TaskID, message.TaskID)
			require.Equal(t, key.TaskID, message.ChildID)
			require.Equal(t, key.OriginTurnID, message.OriginTurnID)
			require.Equal(t, key.ExecutionGeneration, message.ExecutionGeneration)
			require.Equal(t, "required_task_stalled", message.ErrorClass)
			require.Equal(t, "required_task_watchdog:"+key.TaskID, message.ResultRef)

			repeated, err := h.reconcilePendingRequiredTasks(ctx)
			require.NoError(t, err)
			require.Zero(t, repeated.Scanned, "attention phase must not be rescanned")
		})
	}
}

func TestAPIRequiredTaskReconcileSettlesExistingTerminal(t *testing.T) {
	ctx := context.Background()
	for _, store := range apiRequiredWatchStores(t) {
		t.Run(fmt.Sprintf("%T", store), func(t *testing.T) {
			h, _ := newAPIRequiredWatchdogFixture(t, store)
			installAPIRequiredWatchActor(t, h)
			key := registerAPIRequiredWatch(t, store, 1)
			primeAPIRequiredWatch(t, store, key, 2)
			terminal, err := (agentmailbox.Message{
				MessageID:           agentmailbox.StableMessageID(key.TaskID, key.ParentSessionID, key.ExecutionGeneration, agentmailbox.KindTerminal, agentmailbox.StatusCompleted, "unit"),
				ParentSessionID:     key.ParentSessionID,
				OriginTurnID:        key.OriginTurnID,
				ExecutionGeneration: key.ExecutionGeneration,
				TaskID:              key.TaskID,
				ChildID:             key.TaskID,
				Kind:                agentmailbox.KindTerminal,
				Status:              agentmailbox.StatusCompleted,
				Summary:             "done",
			}).Normalize()
			require.NoError(t, err)
			_, _, err = store.Append(ctx, terminal)
			require.NoError(t, err)

			result, err := h.reconcilePendingRequiredTasks(ctx)
			require.NoError(t, err)
			require.Equal(t, 1, result.Scanned)
			require.Equal(t, 1, result.Settled)
			require.Zero(t, result.Attention)
			_, exists := h.getSessionHub().Get(apiRequiredWatchChild)
			require.False(t, exists, "settled task must not wake the child")

			repeated, err := h.reconcilePendingRequiredTasks(ctx)
			require.NoError(t, err)
			require.Zero(t, repeated.Scanned)
		})
	}
}
