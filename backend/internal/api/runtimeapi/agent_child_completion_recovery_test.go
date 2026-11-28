package runtimeapi

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

type apiRecoveryRuntimeStateReadFailureStore struct {
	*chat.InMemoryRuntimeStore
	loadErr error
}

func (s *apiRecoveryRuntimeStateReadFailureStore) LoadState(ctx context.Context, sessionID string) (*chat.RuntimeState, error) {
	if s != nil && s.loadErr != nil {
		return nil, s.loadErr
	}
	return s.InMemoryRuntimeStore.LoadState(ctx, sessionID)
}

type apiRecoveryMailboxAppendFailureStore struct {
	inner           *chat.InMemoryRuntimeStore
	parentSessionID string
	failNext        bool
}

func (s *apiRecoveryMailboxAppendFailureStore) AppendEvent(ctx context.Context, event runtimeevents.Event) (int64, error) {
	if s != nil && s.failNext && event.SessionID == s.parentSessionID && event.Type == chat.EventMailboxReceived {
		s.failNext = false
		return 0, errors.New("injected parent mailbox append failure")
	}
	return s.inner.AppendEvent(ctx, event)
}

func (s *apiRecoveryMailboxAppendFailureStore) ListEvents(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]runtimeevents.Event, error) {
	return s.inner.ListEvents(ctx, sessionID, afterSeq, limit)
}

func (s *apiRecoveryMailboxAppendFailureStore) ListEventsBefore(ctx context.Context, sessionID string, beforeSeq int64, limit int) ([]runtimeevents.Event, error) {
	return s.inner.ListEventsBefore(ctx, sessionID, beforeSeq, limit)
}

type apiRecoveryTailReadFailureStore struct {
	inner          *chat.InMemoryRuntimeStore
	failingChildID string
	failReads      bool
}

func (s *apiRecoveryTailReadFailureStore) AppendEvent(ctx context.Context, event runtimeevents.Event) (int64, error) {
	return s.inner.AppendEvent(ctx, event)
}

func (s *apiRecoveryTailReadFailureStore) ListEvents(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]runtimeevents.Event, error) {
	return s.inner.ListEvents(ctx, sessionID, afterSeq, limit)
}

func (s *apiRecoveryTailReadFailureStore) ListEventsBefore(ctx context.Context, sessionID string, beforeSeq int64, limit int) ([]runtimeevents.Event, error) {
	if s != nil && s.failReads && sessionID == s.failingChildID {
		return nil, errors.New("injected child terminal-event read failure")
	}
	return s.inner.ListEventsBefore(ctx, sessionID, beforeSeq, limit)
}

// 2026-09-30 现场（CLI 侧 W6 同源缺口）API 对等回归：完成订阅是进程内存态，
// 宿主重启后必须重建（P0-A）并把丢失的终态补投影一次（P0-B）。本用例钉住：
//   - 有终态、无通知的子会话被补投影（通知落库）且每进程每 root 只做一次；
//   - 无终态的子会话在收敛后重新订阅，下一次 session_end 必须被实时投影。

func seedAPIRecoveryChild(t *testing.T, handler *Handler, sessionManager *chat.SessionManager, runtimeStore *chat.InMemoryRuntimeStore, registryStore agentcontrol.AgentRegistryStore, rootID, childID string, terminalAt *time.Time, rowStatus string) {
	t.Helper()
	ctx := context.Background()
	child := &chat.Session{ID: childID, UserID: "agent", State: chat.StateActive}
	child.SetContext(toolbroker.AgentSessionContextParentSessionID, rootID)
	child.SetContext(toolbroker.AgentSessionContextRootSessionID, rootID)
	child.SetContext(toolbroker.AgentSessionContextPath, "/root/"+childID)
	child.SetContext(toolbroker.AgentSessionContextDepth, 1)
	child.SetContext(toolbroker.AgentSessionContextAgentType, "general")
	require.NoError(t, sessionManager.GetStorage().Save(ctx, child))

	updatedAt := time.Now().UTC()
	if terminalAt != nil {
		updatedAt = *terminalAt
	}
	require.NoError(t, runtimeStore.SaveState(ctx, &chat.RuntimeState{
		SessionID: childID,
		Status:    chat.SessionIdle,
		UpdatedAt: updatedAt,
	}))
	if terminalAt != nil {
		_, err := runtimeStore.AppendEvent(ctx, runtimeevents.Event{
			Type:      chat.EventSessionEnd,
			SessionID: childID,
			TraceID:   "trace-" + childID,
			Timestamp: *terminalAt,
			Payload:   map[string]interface{}{"status": "idle", "success": true},
		})
		require.NoError(t, err)
	}
	_, err := registryStore.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
		AgentID:         childID,
		RootSessionID:   rootID,
		ParentAgentID:   "root:" + rootID,
		ParentSessionID: rootID,
		SessionID:       childID,
		AgentPath:       "/root/" + childID,
		Depth:           1,
		Status:          rowStatus,
	})
	require.NoError(t, err)
}

func listAPIChildCompletionNotifications(t *testing.T, store *supervision.SQLiteSupervisionStore, rootID, childID string) []supervision.Notification {
	t.Helper()
	notifications, err := store.ListNotifications(context.Background(), supervision.NotificationFilter{
		RootScopeID:     rootID,
		SubjectKind:     supervision.SubjectAgentSession,
		SubjectID:       childID,
		IncludeResolved: true,
	})
	require.NoError(t, err)
	return notifications
}

func TestRecoverAgentChildCompletionsReplaysAndRebinds(t *testing.T) {
	handler, store, _ := newAPIWakeTestHandler(t, "api-child-completion-recovery")
	ctx := context.Background()
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	handler.SetSessionManager(sessionManager)

	runtimeStore := chat.NewInMemoryRuntimeStore(64)
	handler.sessionEventStore = runtimeStore
	handler.sessionRuntimeStore = runtimeStore

	registryStore, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: filepath.Join(t.TempDir(), "agents.sqlite"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = registryStore.Close() })
	handler.SetAgentControlAgentStore(registryStore)

	const rootID = "api-root-recovery"
	const replayedChild = "api-child-replayed"
	const reboundChild = "api-child-rebound"
	terminalAt := time.Now().UTC().Add(-3 * time.Minute)
	seedAPIRecoveryChild(t, handler, sessionManager, runtimeStore, registryStore, rootID, replayedChild, &terminalAt, agentcontrol.AgentStatusClosed)
	seedAPIRecoveryChild(t, handler, sessionManager, runtimeStore, registryStore, rootID, reboundChild, nil, agentcontrol.AgentStatusActive)

	handler.recoverAgentChildCompletions(ctx, registryStore)

	require.NotEmpty(t, listAPIChildCompletionNotifications(t, store, rootID, replayedChild),
		"丢失的终态必须补投影出 supervision 通知")
	require.Empty(t, listAPIChildCompletionNotifications(t, store, rootID, reboundChild),
		"没有终态的子会话不得被凭空补投影")

	// 每进程每 root 一次：重复调用不再重放。
	before := len(listAPIChildCompletionNotifications(t, store, rootID, replayedChild))
	handler.recoverAgentChildCompletions(ctx, registryStore)
	require.Len(t, listAPIChildCompletionNotifications(t, store, rootID, replayedChild), before)

	// P0-A：重建订阅后，子会话的下一次终态必须被实时投影。
	// （隔离断言：父会话 id 必须能从子会话上下文解析——重建路径的第一个前置。）
	childSession, err := sessionManager.GetStorage().Load(ctx, reboundChild)
	require.NoError(t, err)
	require.NotNil(t, childSession)
	require.Equal(t, rootID, apiChildParentSessionID(childSession), "父会话 id 必须能从子会话上下文解析")
	handler.getRuntimeEventBus().Publish(runtimeevents.Event{
		Type:      chat.EventSessionEnd,
		SessionID: reboundChild,
		TraceID:   "trace-" + reboundChild + "-new",
		Timestamp: time.Now().UTC(),
		Payload:   map[string]interface{}{"status": "idle", "success": true},
	})
	rows, err := registryStore.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{AgentID: reboundChild, IncludeClosed: true})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, agentcontrol.AgentStatusClosed, rows[0].Status,
		"处理器第一步（registry close）必须先跑起来：否则说明订阅没有重建")
	require.NotEmpty(t, listAPIChildCompletionNotifications(t, store, rootID, reboundChild),
		"重建订阅后子会话终态必须重新走完整投影")
}

func TestRecoverAgentChildCompletionFailsClosedOnRuntimeStateReadError(t *testing.T) {
	handler, store, _ := newAPIWakeTestHandler(t, "api-child-completion-runtime-state-error")
	ctx := context.Background()
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	t.Cleanup(sessionManager.Stop)
	handler.SetSessionManager(sessionManager)

	runtimeStore := chat.NewInMemoryRuntimeStore(64)
	terminalAt := time.Now().UTC().Add(-3 * time.Minute)
	const rootID = "api-root-runtime-state-error"
	const childID = "api-child-runtime-state-error"
	registryStore, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: filepath.Join(t.TempDir(), "agents.sqlite"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = registryStore.Close() })
	// Avoid starting the background registry reconciler: this test controls the
	// exact failed-read/retry sequence synchronously.
	handler.agentControlAgentStore = registryStore

	seedAPIRecoveryChild(t, handler, sessionManager, runtimeStore, registryStore, rootID, childID, &terminalAt, agentcontrol.AgentStatusActive)
	failingStore := &apiRecoveryRuntimeStateReadFailureStore{
		InMemoryRuntimeStore: runtimeStore,
		loadErr:              errors.New("runtime state unavailable"),
	}
	handler.sessionEventStore = failingStore
	handler.sessionRuntimeStore = failingStore

	_, terminalFound, terminalErr := apiChildLastTerminalEvent(ctx, runtimeStore, childID)
	require.NoError(t, terminalErr)
	require.True(t, terminalFound)
	_, stateErr := failingStore.LoadState(ctx, childID)
	require.Error(t, stateErr)
	handler.recoverAgentChildCompletions(ctx, registryStore)

	require.Empty(t, listAPIChildCompletionNotifications(t, store, rootID, childID),
		"runtime-state read failure must not project lifecycle completion")
	require.Empty(t, pendingWakesFor(t, store, rootID, rootID),
		"runtime-state read failure must not schedule a wake")
	require.True(t, handler.claimAgentChildCompletionRecovery(childID),
		"runtime-state read failure must release the per-child replay claim")
	handler.releaseAgentChildCompletionRecovery(childID)
	state, err := runtimeStore.LoadState(ctx, childID)
	require.NoError(t, err)
	require.NotNil(t, state)
	parentEvents, err := runtimeStore.ListEvents(ctx, rootID, 0, 100)
	require.NoError(t, err)
	for _, event := range parentEvents {
		require.NotEqual(t, chat.EventMailboxReceived, event.Type,
			"runtime-state read failure must not append a completion mailbox row")
	}
	rows, err := registryStore.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
		AgentID:       childID,
		IncludeClosed: true,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, agentcontrol.AgentStatusActive, rows[0].Status,
		"registry close must wait for the durable completion mailbox")

	// The failed attempt must release its in-process replay claim. Once the
	// durable state read recovers, the same terminal event converges exactly
	// once rather than being permanently suppressed by the first failure.
	failingStore.loadErr = nil
	handler.recoverAgentChildCompletions(ctx, registryStore)
	require.NotEmpty(t, listAPIChildCompletionNotifications(t, store, rootID, childID))
	rows, err = registryStore.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
		AgentID:       childID,
		IncludeClosed: true,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, agentcontrol.AgentStatusClosed, rows[0].Status)
}

func TestLiveAPIChildCompletionDoesNotCloseRegistryBeforeMailboxDurable(t *testing.T) {
	handler, store, _ := newAPIWakeTestHandler(t, "api-child-completion-mailbox-order")
	ctx := context.Background()
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	t.Cleanup(sessionManager.Stop)
	handler.SetSessionManager(sessionManager)

	runtimeStore := chat.NewInMemoryRuntimeStore(64)
	const rootID = "api-root-mailbox-order"
	const childID = "api-child-mailbox-order"
	registryStore, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: filepath.Join(t.TempDir(), "agents.sqlite"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = registryStore.Close() })
	handler.agentControlAgentStore = registryStore
	failingStore := &apiRecoveryMailboxAppendFailureStore{
		parentSessionID: rootID,
		inner:           runtimeStore,
		failNext:        true,
	}
	handler.sessionEventStore = failingStore
	handler.sessionRuntimeStore = runtimeStore

	seedAPIRecoveryChild(t, handler, sessionManager, runtimeStore, registryStore, rootID, childID, nil, agentcontrol.AgentStatusActive)
	handler.recoverAgentChildCompletions(ctx, registryStore)

	terminalAt := time.Now().UTC().Add(time.Second)
	require.NoError(t, runtimeStore.SaveState(ctx, &chat.RuntimeState{
		SessionID: childID,
		Status:    chat.SessionIdle,
		UpdatedAt: terminalAt,
	}))
	_, err = runtimeStore.AppendEvent(ctx, runtimeevents.Event{
		Type:      chat.EventSessionEnd,
		SessionID: childID,
		TraceID:   "trace-" + childID,
		Timestamp: terminalAt,
		Payload:   map[string]interface{}{"status": "idle", "success": true},
	})
	require.NoError(t, err)
	handler.getRuntimeEventBus().Publish(runtimeevents.Event{
		Type:      chat.EventSessionEnd,
		SessionID: childID,
		TraceID:   "trace-" + childID,
		Timestamp: terminalAt,
		Payload:   map[string]interface{}{"status": "idle", "success": true},
	})

	rows, err := registryStore.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
		AgentID:       childID,
		IncludeClosed: true,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, agentcontrol.AgentStatusActive, rows[0].Status,
		"the realtime handler must not expose a closed lifecycle row before mailbox persistence")
	require.Empty(t, listAPIChildCompletionNotifications(t, store, rootID, childID))
	parentEvents, err := runtimeStore.ListEvents(ctx, rootID, 0, 100)
	require.NoError(t, err)
	for _, event := range parentEvents {
		require.NotEqual(t, chat.EventMailboxReceived, event.Type)
	}

	// The failure released the in-process recovery claim. Replaying the durable
	// child terminal event must append the mailbox first, then close the registry
	// and project the lifecycle/wake state.
	handler.recoverAgentChildCompletions(ctx, registryStore)
	rows, err = registryStore.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
		AgentID:       childID,
		IncludeClosed: true,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, agentcontrol.AgentStatusClosed, rows[0].Status)
	require.NotEmpty(t, listAPIChildCompletionNotifications(t, store, rootID, childID))
	parentEvents, err = runtimeStore.ListEvents(ctx, rootID, 0, 100)
	require.NoError(t, err)
	mailboxCount := 0
	for _, event := range parentEvents {
		if event.Type == chat.EventMailboxReceived {
			mailboxCount++
		}
	}
	require.Equal(t, 1, mailboxCount, "recovery must persist exactly one completion mailbox row")
}

func TestRecoverAgentChildCompletionFailsClosedOnTerminalEventReadError(t *testing.T) {
	handler, store, _ := newAPIWakeTestHandler(t, "api-child-completion-tail-read-error")
	ctx := context.Background()
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	t.Cleanup(sessionManager.Stop)
	handler.SetSessionManager(sessionManager)

	runtimeStore := chat.NewInMemoryRuntimeStore(64)
	terminalAt := time.Now().UTC().Add(-3 * time.Minute)
	const rootID = "api-root-tail-read-error"
	const childID = "api-child-tail-read-error"
	registryStore, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: filepath.Join(t.TempDir(), "agents.sqlite"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = registryStore.Close() })
	handler.agentControlAgentStore = registryStore
	seedAPIRecoveryChild(t, handler, sessionManager, runtimeStore, registryStore, rootID, childID, &terminalAt, agentcontrol.AgentStatusActive)

	failingStore := &apiRecoveryTailReadFailureStore{
		inner:          runtimeStore,
		failingChildID: childID,
		failReads:      true,
	}
	handler.sessionEventStore = failingStore
	handler.sessionRuntimeStore = runtimeStore

	_, _, tailErr := apiChildLastTerminalEvent(ctx, failingStore, childID)
	require.Error(t, tailErr)
	handler.recoverAgentChildCompletions(ctx, registryStore)
	require.Empty(t, listAPIChildCompletionNotifications(t, store, rootID, childID))
	require.Empty(t, pendingWakesFor(t, store, rootID, rootID))
	parentEvents, err := runtimeStore.ListEvents(ctx, rootID, 0, 100)
	require.NoError(t, err)
	for _, event := range parentEvents {
		require.NotEqual(t, chat.EventMailboxReceived, event.Type)
	}
	require.True(t, handler.claimAgentChildCompletionRecovery(childID),
		"terminal-event read failure must release the per-child replay claim")
	handler.releaseAgentChildCompletionRecovery(childID)
	failingStore.failReads = false
	handler.recoverAgentChildCompletions(ctx, registryStore)
	require.NotEmpty(t, listAPIChildCompletionNotifications(t, store, rootID, childID))
	parentEvents, err = runtimeStore.ListEvents(ctx, rootID, 0, 100)
	require.NoError(t, err)
	mailboxCount := 0
	for _, event := range parentEvents {
		if event.Type == chat.EventMailboxReceived {
			mailboxCount++
		}
	}
	require.Equal(t, 1, mailboxCount,
		"the durable terminal event must converge after the tail read recovers")
}
