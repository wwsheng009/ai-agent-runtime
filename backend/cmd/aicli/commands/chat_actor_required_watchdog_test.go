package commands

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
)

const (
	localRequiredWatchParent = "local-watchdog-parent"
	localRequiredWatchTurn   = "local-watchdog-turn"
	localRequiredWatchChild  = "local-watchdog-child"
)

type requiredWatchdogStatusOnlyStore struct {
	inner *runtimechat.InMemoryRuntimeStore
}

func (s requiredWatchdogStatusOnlyStore) LoadState(ctx context.Context, sessionID string) (*runtimechat.RuntimeState, error) {
	return s.inner.LoadState(ctx, sessionID)
}

func (s requiredWatchdogStatusOnlyStore) SaveState(ctx context.Context, state *runtimechat.RuntimeState) error {
	return s.inner.SaveState(ctx, state)
}

func (s requiredWatchdogStatusOnlyStore) DeleteState(ctx context.Context, sessionID string) error {
	return s.inner.DeleteState(ctx, sessionID)
}

func localRequiredWatchStores(t *testing.T) []agentmailbox.Store {
	t.Helper()
	stores := []agentmailbox.Store{agentmailbox.NewMemoryStore()}
	sqlite, err := agentmailbox.OpenSQLiteStore(filepath.Join(t.TempDir(), "local-watchdog.sqlite"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlite.Close() })
	return append(stores, sqlite)
}

func newLocalRequiredWatchdogHost(t *testing.T, store agentmailbox.Store) (*localChatRuntimeHost, *runtimechat.InMemoryRuntimeStore) {
	t.Helper()
	ctx := context.Background()
	storage := runtimechat.NewInMemoryStorage()
	parent := &runtimechat.Session{ID: localRequiredWatchParent, UserID: "watchdog-user", State: runtimechat.StateActive}
	child := &runtimechat.Session{ID: localRequiredWatchChild, UserID: parent.UserID, State: runtimechat.StateActive}
	require.NoError(t, storage.Save(ctx, parent))
	require.NoError(t, storage.Save(ctx, child))
	runtimeStore := runtimechat.NewInMemoryRuntimeStore(64)
	host := &localChatRuntimeHost{
		BaseSession:  &ChatSession{RuntimeSession: parent},
		SessionStore: storage,
		RuntimeStore: runtimeStore,
		EventStore:   runtimeStore,
		LeaseStore:   runtimeStore,
		SessionUser:  parent.UserID,
		AgentMailbox: store,
	}
	return host, runtimeStore
}

func registerLocalRequiredWatch(t *testing.T, store agentmailbox.Store, generation int64) agentmailbox.DirectExecutionKey {
	t.Helper()
	key := agentmailbox.DirectExecutionKey{
		ParentSessionID:     localRequiredWatchParent,
		OriginTurnID:        localRequiredWatchTurn,
		TaskID:              localRequiredWatchChild,
		ExecutionGeneration: generation,
	}
	_, err := store.(agentmailbox.DirectExecutionBindingStore).RegisterDirectRequiredTask(context.Background(), key)
	require.NoError(t, err)
	return key
}

func primeLocalRequiredWatch(t *testing.T, store agentmailbox.Store, key agentmailbox.DirectExecutionKey, attempts int) {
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

func localRequiredWatchAttention(t *testing.T, ctx context.Context, store agentmailbox.Store) agentmailbox.Message {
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
	messages, err := store.ReadAfter(ctx, localRequiredWatchParent, agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	for _, message := range messages {
		if message.Kind == agentmailbox.KindAttention {
			return message
		}
	}
	require.FailNow(t, "required task attention message was not persisted")
	return agentmailbox.Message{}
}

func installLocalRequiredWatchActor(t *testing.T, host *localChatRuntimeHost) {
	t.Helper()
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "gpt-4", MaxRetries: 1})
	childAgent := agent.NewAgentWithLLM(&agent.Config{Name: "local-watchdog-child", Model: "gpt-4", MaxSteps: 1}, nil, runtime)
	actor, err := runtimechat.NewSessionActor(localRequiredWatchChild, runtimechat.SessionActorConfig{
		Agent: childAgent, LLMRuntime: runtime, SessionStore: host.SessionStore,
		StateStore: host.RuntimeStore, EventStore: host.EventStore,
		TriggerTurnDrain: false,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)
	host.SessionHub = runtimechat.NewSessionHub(func(sessionID string) (*runtimechat.SessionActor, error) {
		require.Equal(t, localRequiredWatchChild, sessionID)
		return actor, nil
	})
	t.Cleanup(host.SessionHub.StopAll)
}

func TestLocalRequiredTaskLivenessClassification(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	host, runtimeStore := newLocalRequiredWatchdogHost(t, store)
	task := agentmailbox.RequiredTaskWatchState{TaskID: localRequiredWatchChild}

	liveness, _, err := host.requiredTaskLiveness(ctx, task)
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessIdle, liveness)

	require.NoError(t, runtimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID: localRequiredWatchChild, Status: runtimechat.SessionRunning,
	}))
	liveness, _, err = host.requiredTaskLiveness(ctx, task)
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessNoLease, liveness, "running without a lease must not classify alive")

	_, err = runtimeStore.AcquireLease(ctx, runtimechat.LeaseRequest{
		SessionID: localRequiredWatchChild, OwnerID: "expired-owner", TTL: time.Minute,
		Now: time.Now().UTC().Add(-time.Hour),
	})
	require.NoError(t, err)
	liveness, _, err = host.requiredTaskLiveness(ctx, task)
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessNoLease, liveness)

	_, err = runtimeStore.AcquireLease(ctx, runtimechat.LeaseRequest{
		SessionID: localRequiredWatchChild, OwnerID: "live-owner", TTL: time.Minute,
		Now: time.Now().UTC(),
	})
	require.NoError(t, err)
	liveness, _, err = host.requiredTaskLiveness(ctx, task)
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessAlive, liveness)

	require.NoError(t, runtimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID: localRequiredWatchChild, Status: runtimechat.SessionStopped,
	}))
	liveness, _, err = host.requiredTaskLiveness(ctx, task)
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessIdle, liveness)

	liveness, _, err = host.requiredTaskLiveness(ctx, agentmailbox.RequiredTaskWatchState{TaskID: "missing-watchdog-child"})
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessMissing, liveness)

	child, err := host.SessionStore.Load(ctx, localRequiredWatchChild)
	require.NoError(t, err)
	child.State = runtimechat.StateClosed
	require.NoError(t, host.SessionStore.Save(ctx, child))
	liveness, _, err = host.requiredTaskLiveness(ctx, task)
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessClosed, liveness)
}

func TestLocalRequiredTaskLivenessRequiresLeaseStore(t *testing.T) {
	ctx := context.Background()
	host, runtimeStore := newLocalRequiredWatchdogHost(t, agentmailbox.NewMemoryStore())
	require.NoError(t, runtimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID: localRequiredWatchChild, Status: runtimechat.SessionRunning,
	}))
	host.RuntimeStore = requiredWatchdogStatusOnlyStore{inner: runtimeStore}
	host.LeaseStore = nil

	liveness, _, err := host.requiredTaskLiveness(ctx, agentmailbox.RequiredTaskWatchState{TaskID: localRequiredWatchChild})
	require.NoError(t, err)
	require.Equal(t, agentmailbox.RequiredTaskLivenessNoLease, liveness,
		"progress status without any lease store must not classify alive")
}

func TestLocalRequiredTaskReconcileWakesThenEscalatesAttention(t *testing.T) {
	ctx := context.Background()
	for _, store := range localRequiredWatchStores(t) {
		t.Run(fmt.Sprintf("%T", store), func(t *testing.T) {
			host, _ := newLocalRequiredWatchdogHost(t, store)
			installLocalRequiredWatchActor(t, host)
			key := registerLocalRequiredWatch(t, store, 2)
			primeLocalRequiredWatch(t, store, key, 2)

			result, err := host.reconcileLocalRequiredTasks(ctx)
			require.NoError(t, err)
			require.Equal(t, 1, result.Scanned)
			require.Equal(t, 1, result.Attention)
			require.Zero(t, result.Woken)
			_, exists := host.SessionHub.Get(localRequiredWatchChild)
			require.True(t, exists, "stalled wake should materialize the child actor")

			message := localRequiredWatchAttention(t, ctx, store)
			require.Equal(t, agentmailbox.KindAttention, message.Kind)
			require.Equal(t, agentmailbox.StatusNeedsAttention, message.Status)
			require.Equal(t, key.TaskID, message.TaskID)
			require.Equal(t, key.TaskID, message.ChildID)
			require.Equal(t, key.OriginTurnID, message.OriginTurnID)
			require.Equal(t, key.ExecutionGeneration, message.ExecutionGeneration)
			require.Equal(t, "required_task_stalled", message.ErrorClass)
			require.Equal(t, "required_task_watchdog:"+key.TaskID, message.ResultRef)

			repeated, err := host.reconcileLocalRequiredTasks(ctx)
			require.NoError(t, err)
			require.Zero(t, repeated.Scanned, "attention phase must not be rescanned")
		})
	}
}

func TestLocalRequiredTaskReconcileSettlesExistingTerminal(t *testing.T) {
	ctx := context.Background()
	for _, store := range localRequiredWatchStores(t) {
		t.Run(fmt.Sprintf("%T", store), func(t *testing.T) {
			host, _ := newLocalRequiredWatchdogHost(t, store)
			installLocalRequiredWatchActor(t, host)
			key := registerLocalRequiredWatch(t, store, 1)
			primeLocalRequiredWatch(t, store, key, 2)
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

			result, err := host.reconcileLocalRequiredTasks(ctx)
			require.NoError(t, err)
			require.Equal(t, 1, result.Scanned)
			require.Equal(t, 1, result.Settled)
			require.Zero(t, result.Attention)
			_, exists := host.SessionHub.Get(localRequiredWatchChild)
			require.False(t, exists, "settled task must not wake the child")

			repeated, err := host.reconcileLocalRequiredTasks(ctx)
			require.NoError(t, err)
			require.Zero(t, repeated.Scanned)
		})
	}
}
