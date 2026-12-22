package runtimeapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

type apiMailboxSignalStore struct {
	*chat.InMemoryRuntimeStore
	stateReads  atomic.Int64
	stateWrites atomic.Int64
	appendErr   error
	failSession string
}

func (s *apiMailboxSignalStore) LoadState(ctx context.Context, id string) (*chat.RuntimeState, error) {
	s.stateReads.Add(1)
	return s.InMemoryRuntimeStore.LoadState(ctx, id)
}

func (s *apiMailboxSignalStore) SaveState(ctx context.Context, state *chat.RuntimeState) error {
	s.stateWrites.Add(1)
	return s.InMemoryRuntimeStore.SaveState(ctx, state)
}

func (s *apiMailboxSignalStore) AppendAgentControlMailbox(ctx context.Context, id string, mail team.MailMessage) (runtimeevents.Event, int64, error) {
	if s.appendErr != nil && (s.failSession == "" || s.failSession == id) {
		return runtimeevents.Event{}, 0, s.appendErr
	}
	return s.InMemoryRuntimeStore.AppendAgentControlMailbox(ctx, id, mail)
}

type apiMailboxSignalFixture struct {
	handler    *Handler
	controller *sessionAgentController
	storage    *chat.InMemoryStorage
	store      *apiMailboxSignalStore
	ctx        context.Context
	wakes      []string
}

func newAPIMailboxSignalFixture(t *testing.T) *apiMailboxSignalFixture {
	t.Helper()
	f := &apiMailboxSignalFixture{
		storage: chat.NewInMemoryStorage(),
		store:   &apiMailboxSignalStore{InMemoryRuntimeStore: chat.NewInMemoryRuntimeStore(128)},
	}
	manager := chat.NewSessionManager(f.storage, nil)
	t.Cleanup(manager.Stop)
	f.handler = NewHandler(skill.NewRegistry(nil), nil, nil)
	f.handler.SetSessionManager(manager)
	f.handler.sessionRuntimeStore = f.store
	f.handler.sessionEventStore = f.store
	f.handler.sessionHub = chat.NewSessionHub(func(id string) (*chat.SessionActor, error) {
		mail, err := f.store.ListAgentControlMailbox(context.Background(), id, 0, 20)
		require.NoError(t, err)
		require.NotEmpty(t, mail, "mailbox persistence must precede inbox routing")
		f.wakes = append(f.wakes, id)
		return nil, errors.New("recipient inbox temporarily unavailable")
	})
	t.Cleanup(f.handler.sessionHub.StopAll)
	f.controller = &sessionAgentController{handler: f.handler}
	f.ctx = agent.WithEpisodeID(agent.WithTurnID(toolctx.WithSessionID(context.Background(), "signal-parent"), "sender-turn"), "sender-episode")
	f.addSession(t, "signal-parent", "", "/root", "signal-parent")
	f.addSession(t, "signal-child", "signal-parent", "/root/child", "signal-parent")
	return f
}

func (f *apiMailboxSignalFixture) addSession(t *testing.T, id, parent, path, root string) {
	t.Helper()
	session := &chat.Session{ID: id, UserID: "signal-user", State: chat.StateActive}
	session.SetContext(toolbroker.AgentSessionContextRootSessionID, root)
	session.SetContext(toolbroker.AgentSessionContextPath, path)
	if parent != "" {
		session.SetContext(toolbroker.AgentSessionContextParentSessionID, parent)
	}
	require.NoError(t, f.storage.Save(context.Background(), session))
}

type apiMailboxSignalOperation struct {
	name    string
	kind    string
	signal  string
	body    string
	trigger bool
	call    func(context.Context, *sessionAgentController, string) (*toolbroker.AgentStatusResult, error)
}

func apiMailboxSignalOperations() []apiMailboxSignalOperation {
	input := func(interrupt bool) func(context.Context, *sessionAgentController, string) (*toolbroker.AgentStatusResult, error) {
		return func(ctx context.Context, c *sessionAgentController, target string) (*toolbroker.AgentStatusResult, error) {
			return c.SendInput(ctx, toolbroker.SendAgentInputArgs{ID: target, Message: "steer child", Interrupt: &interrupt})
		}
	}
	return []apiMailboxSignalOperation{
		{name: "send", kind: toolbroker.AgentMailboxMessageKind, body: "steer child", call: func(ctx context.Context, c *sessionAgentController, target string) (*toolbroker.AgentStatusResult, error) {
			result, err := c.SendMessage(ctx, "signal-parent", toolbroker.AgentMessageArgs{Target: target, Message: "steer child"})
			if err != nil {
				return nil, err
			}
			return result.Status, nil
		}},
		{name: "followup", kind: toolbroker.AgentMailboxFollowupKind, body: "steer child", trigger: true, call: func(ctx context.Context, c *sessionAgentController, target string) (*toolbroker.AgentStatusResult, error) {
			result, err := c.FollowupTask(ctx, "signal-parent", toolbroker.AgentMessageArgs{Target: target, Message: "steer child"})
			if err != nil {
				return nil, err
			}
			return result.Status, nil
		}},
		{name: "input-followup", kind: toolbroker.AgentMailboxFollowupKind, body: "steer child", trigger: true, call: input(false)},
		{name: "input-interrupt", kind: toolbroker.AgentMailboxSignalKind, signal: toolbroker.AgentMailboxSignalInterrupt, body: "steer child", call: input(true)},
		{name: "close", kind: toolbroker.AgentMailboxSignalKind, signal: toolbroker.AgentMailboxSignalClose, call: func(ctx context.Context, c *sessionAgentController, target string) (*toolbroker.AgentStatusResult, error) {
			return c.Close(ctx, target)
		}},
		{name: "resume", kind: toolbroker.AgentMailboxSignalKind, signal: toolbroker.AgentMailboxSignalResume, call: func(ctx context.Context, c *sessionAgentController, target string) (*toolbroker.AgentStatusResult, error) {
			return c.Resume(ctx, target)
		}},
	}
}

func TestSessionAgentControllerMailboxSignalAcceptanceOnly(t *testing.T) {
	for _, operation := range apiMailboxSignalOperations() {
		t.Run(operation.name, func(t *testing.T) {
			f := newAPIMailboxSignalFixture(t)
			parentMailbox := agentmailbox.NewMemoryStore()
			f.handler.agentMailbox = parentMailbox
			beforeSession, err := f.storage.Load(f.ctx, "signal-child")
			require.NoError(t, err)
			state := &chat.RuntimeState{
				SessionID: "signal-child", Status: chat.SessionWaitingApproval,
				CurrentTurnID: "child-turn", CurrentEpisodeID: "child-episode",
				PendingApproval: &chat.ApprovalRequest{ID: "child-approval", ExpiresAt: time.Now().Add(-time.Hour)},
				UpdatedAt:       time.Now().UTC(),
			}
			require.NoError(t, f.store.InMemoryRuntimeStore.SaveState(f.ctx, state))

			receipt, err := operation.call(f.ctx, f.controller, "/root/child")
			require.NoError(t, err)
			require.True(t, receipt.Accepted)
			require.True(t, receipt.Delivered)
			require.True(t, receipt.Queued)
			require.False(t, receipt.Triggered)
			require.Contains(t, receipt.NextAction, "subagent_wait")
			require.Contains(t, receipt.NextAction, "mailbox_wake_pending")
			require.Empty(t, receipt.SessionState)
			require.Empty(t, receipt.ExecutionStatus)
			require.Empty(t, receipt.PendingApprovalID)
			require.Zero(t, receipt.ClosedCount)
			require.Empty(t, receipt.ClosedSessionIDs)
			if operation.signal == "" {
				require.Equal(t, "message_queued", receipt.Status)
			} else {
				require.Equal(t, "signal_queued", receipt.Status)
				require.Equal(t, operation.signal, receipt.Signal)
				require.Equal(t, []string{"signal-child"}, receipt.SignalTargets)
			}
			mail, err := f.store.ListAgentControlMailbox(f.ctx, "signal-child", 0, 20)
			require.NoError(t, err)
			require.Len(t, mail, 1)
			require.Equal(t, operation.kind, mail[0].Kind)
			require.Equal(t, operation.body, mail[0].Body)
			require.Equal(t, "signal-parent", mail[0].FromAgent)
			require.Equal(t, "signal-child", mail[0].ToAgent)
			require.Equal(t, operation.trigger, mail[0].Metadata["trigger_turn"])
			require.Equal(t, "sender-turn", mail[0].Metadata["origin_turn_id"])
			require.Equal(t, "sender-episode", mail[0].Metadata["origin_episode_id"])
			if operation.signal != "" {
				require.Equal(t, operation.signal, mail[0].Metadata["signal"])
			}
			required, err := parentMailbox.ListDirectRequiredExecutions(f.ctx, "signal-parent", "sender-turn")
			require.NoError(t, err)
			if operation.trigger || operation.signal == toolbroker.AgentMailboxSignalInterrupt {
				require.Equal(t, []agentmailbox.DirectExecutionKey{{
					ParentSessionID: "signal-parent", OriginTurnID: "sender-turn",
					TaskID: "signal-child", ExecutionGeneration: 1,
				}}, required)
				require.EqualValues(t, 1, mail[0].Metadata["execution_generation"])
			} else {
				require.Empty(t, required)
				require.NotContains(t, mail[0].Metadata, "execution_generation")
			}
			require.Equal(t, []string{"signal-child"}, f.wakes)
			require.Zero(t, f.store.stateReads.Load(), "sender must not inspect child runtime state")
			require.Zero(t, f.store.stateWrites.Load(), "sender must not mutate child runtime state")
			afterState, err := f.store.InMemoryRuntimeStore.LoadState(f.ctx, "signal-child")
			require.NoError(t, err)
			require.Equal(t, state, afterState, "neither expired approval nor parked execution belongs to the sender")
			afterSession, err := f.storage.Load(f.ctx, "signal-child")
			require.NoError(t, err)
			require.Equal(t, beforeSession, afterSession, "sender origin must stay in mail, not child session context")
		})
	}
}

func TestSessionAgentControllerMailboxSignalMaterializedBatchWorkerKeepsBatchOwnership(t *testing.T) {
	const batchID, taskID = "batch_signal", "signal-task"
	for _, operation := range apiMailboxSignalOperations() {
		if !operation.trigger && operation.signal != toolbroker.AgentMailboxSignalInterrupt {
			continue
		}
		for _, target := range []struct{ name, id string }{
			{"task_id", taskID},
			{"child_session_id", "signal-child"},
			{"agent_path", "/root/child"},
		} {
			t.Run(operation.name+"/"+target.name, func(t *testing.T) {
				f := newAPIMailboxSignalFixture(t)
				parentMailbox := agentmailbox.NewMemoryStore()
				// Inject only the ledger, without starting recovery or a scheduler.
				f.handler.agentMailbox = parentMailbox
				store := newAPISupervisionBatchStore(t)
				f.handler.SetSubagentBatchStore(store)
				created, err := store.CreateBatch(f.ctx, &subagentbatch.SubagentBatch{
					BatchID: batchID, RootScopeID: "signal-parent", ParentSessionID: "signal-parent",
					ExecutionMode: subagentbatch.ExecutionModeBackground,
					Status:        subagentbatch.BatchRunning, TaskCount: 1, RunningCount: 1,
				}, []subagentbatch.SubagentTaskRecord{{
					TaskID: taskID, ChildSessionID: "signal-child", Status: subagentbatch.TaskRunning,
				}})
				require.NoError(t, err)
				require.True(t, created)
				child, err := f.storage.Load(f.ctx, "signal-child")
				require.NoError(t, err)
				child.SetContext(toolbroker.AgentSessionContextBatchID, batchID)
				child.SetContext(toolbroker.AgentSessionContextBatchTaskID, taskID)
				child.SetContext(toolbroker.AgentSessionContextParentTurnID, "original-child-turn")
				child.SetContext(toolbroker.AgentSessionContextParentEpisodeID, "original-child-episode")
				require.NoError(t, f.storage.Save(f.ctx, child))
				beforeSession, err := f.storage.Load(f.ctx, child.ID)
				require.NoError(t, err)
				beforeBatch, err := store.GetBatch(f.ctx, batchID)
				require.NoError(t, err)
				beforeTask, err := store.GetTask(f.ctx, batchID, taskID)
				require.NoError(t, err)
				state := &chat.RuntimeState{
					SessionID: child.ID, Status: chat.SessionRunning,
					CurrentTurnID: "child-turn", CurrentEpisodeID: "child-episode",
					UpdatedAt: time.Now().UTC(),
				}
				require.NoError(t, f.store.InMemoryRuntimeStore.SaveState(f.ctx, state))
				guard := &apiInspectionSessionGuard{SessionStorage: f.storage}
				manager := chat.NewSessionManager(guard, nil)
				t.Cleanup(manager.Stop)
				f.handler.SetSessionManager(manager)

				receipt, err := operation.call(f.ctx, f.controller, target.id)
				require.NoError(t, err)
				require.NotNil(t, receipt)
				require.True(t, receipt.Accepted)
				require.True(t, receipt.Delivered)
				require.True(t, receipt.Queued)
				require.False(t, receipt.Triggered)
				require.Equal(t, child.ID, receipt.SessionID)
				require.Contains(t, receipt.NextAction, "subagent_wait")
				require.Contains(t, receipt.NextAction, "mailbox_wake_pending")
				require.Empty(t, receipt.SessionState)
				require.Empty(t, receipt.ExecutionStatus)
				if operation.signal == "" {
					require.Equal(t, "message_queued", receipt.Status)
				} else {
					require.Equal(t, "signal_queued", receipt.Status)
					require.Equal(t, operation.signal, receipt.Signal)
					require.Equal(t, []string{child.ID}, receipt.SignalTargets)
				}
				messages, err := f.store.ListAgentControlMailbox(f.ctx, child.ID, 0, 20)
				require.NoError(t, err)
				require.Len(t, messages, 1)
				mail := messages[0]
				require.Equal(t, "signal-parent", mail.FromAgent)
				require.Equal(t, child.ID, mail.ToAgent)
				require.Equal(t, operation.kind, mail.Kind)
				require.Equal(t, operation.body, mail.Body)
				require.Equal(t, operation.trigger, mail.Metadata["trigger_turn"])
				require.Equal(t, "sender-turn", mail.Metadata["origin_turn_id"])
				require.Equal(t, "sender-episode", mail.Metadata["origin_episode_id"])
				require.Equal(t, batchID, mail.Metadata["batch_id"])
				if operation.signal != "" {
					require.Equal(t, operation.signal, mail.Metadata["signal"])
				}
				require.NotContains(t, mail.Metadata, "execution_generation")
				required, err := parentMailbox.ListRequiredTasks(f.ctx, "signal-parent", "sender-turn")
				require.NoError(t, err)
				require.Empty(t, required, "the batch ledger already owns the worker's required result")
				executions, err := parentMailbox.ListDirectRequiredExecutions(f.ctx, "signal-parent", "sender-turn")
				require.NoError(t, err)
				require.Empty(t, executions, "a batch instruction must not allocate a direct generation")
				require.Equal(t, []string{child.ID}, f.wakes)
				require.Zero(t, guard.writes)
				require.Zero(t, f.store.stateReads.Load(), "sender must not inspect child runtime state")
				require.Zero(t, f.store.stateWrites.Load(), "sender must not mutate child runtime state")
				afterState, err := f.store.InMemoryRuntimeStore.LoadState(f.ctx, child.ID)
				require.NoError(t, err)
				require.Equal(t, state, afterState)
				afterSession, err := f.storage.Load(f.ctx, child.ID)
				require.NoError(t, err)
				require.Equal(t, beforeSession, afterSession)
				afterBatch, err := store.GetBatch(f.ctx, batchID)
				require.NoError(t, err)
				require.Equal(t, beforeBatch, afterBatch)
				afterTask, err := store.GetTask(f.ctx, batchID, taskID)
				require.NoError(t, err)
				require.Equal(t, beforeTask, afterTask, "only the worker may transition its execution")
			})
		}
	}
}

func TestSessionAgentControllerMailboxSignalPersistenceFailureHasNoActorFallback(t *testing.T) {
	for _, operation := range apiMailboxSignalOperations() {
		t.Run(operation.name, func(t *testing.T) {
			f := newAPIMailboxSignalFixture(t)
			parentMailbox := agentmailbox.NewMemoryStore()
			f.handler.agentMailbox = parentMailbox
			f.store.appendErr = errors.New("durable inbox write failed")
			receipt, err := operation.call(f.ctx, f.controller, "signal-child")
			require.ErrorIs(t, err, f.store.appendErr)
			require.Nil(t, receipt)
			require.Empty(t, f.wakes, "failed persistence must not route to a live actor")
			require.Zero(t, f.store.stateReads.Load())
			require.Zero(t, f.store.stateWrites.Load())
			mail, err := f.store.ListAgentControlMailbox(f.ctx, "signal-child", 0, 20)
			require.NoError(t, err)
			require.Empty(t, mail)
			required, err := parentMailbox.ListRequiredTasks(f.ctx, "signal-parent", "sender-turn")
			require.NoError(t, err)
			require.Empty(t, required, "failed persistence must undo the sender's required dispatch")
		})
	}
}

func TestSessionAgentControllerMailboxSignalScopesAddressesWithoutLifecycleFilters(t *testing.T) {
	for _, operation := range apiMailboxSignalOperations() {
		t.Run(operation.name, func(t *testing.T) {
			f := newAPIMailboxSignalFixture(t)
			f.addSession(t, "foreign-child", "foreign-parent", "/root/foreign", "foreign-parent")
			for _, target := range []string{"foreign-child", "/root/foreign", "missing-child"} {
				receipt, err := operation.call(f.ctx, f.controller, target)
				require.Error(t, err, target)
				require.Nil(t, receipt)
			}
			require.Empty(t, f.wakes)
			require.Zero(t, f.store.stateReads.Load())
		})
	}
}

func TestSessionAgentControllerMailboxSignalResumeDoesNotReviveClosedRegistry(t *testing.T) {
	f := newAPIMailboxSignalFixture(t)
	registry, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{Path: filepath.Join(t.TempDir(), "agents.sqlite")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = registry.Close() })
	// Inject only the address book. A host reconciliation loop is deliberately
	// absent so all observable effects in this test belong to the controller.
	f.handler.agentControlAgentStore = registry
	closedAt := time.Now().UTC().Add(-time.Hour)
	record, err := registry.UpsertAgentControlAgent(f.ctx, agentcontrol.AgentRecord{
		AgentID: "closed-alias", SessionID: "signal-child", RootSessionID: "signal-parent",
		AgentPath: "/root/closed-child", Status: agentcontrol.AgentStatusClosed, ClosedAt: &closedAt,
	})
	require.NoError(t, err)
	child, err := f.storage.Load(f.ctx, "signal-child")
	require.NoError(t, err)
	child.State = chat.StateClosed
	require.NoError(t, f.storage.Save(f.ctx, child))

	receipt, err := f.controller.Resume(f.ctx, "closed-alias")
	require.NoError(t, err)
	require.Equal(t, "signal_queued", receipt.Status)
	require.Equal(t, []string{"signal-child"}, receipt.SignalTargets)
	records, err := registry.ListAgentControlAgents(f.ctx, agentcontrol.AgentFilter{RootSessionID: "signal-parent", IncludeClosed: true})
	require.NoError(t, err)
	require.Equal(t, []agentcontrol.AgentRecord{record}, records)
	child, err = f.storage.Load(f.ctx, "signal-child")
	require.NoError(t, err)
	require.Equal(t, chat.StateClosed, child.State)
	require.Zero(t, f.store.stateReads.Load())
	require.Zero(t, f.store.stateWrites.Load())
}

func TestSessionAgentControllerMailboxSignalCloseSubtreeOnlyQueuesResolvedAddresses(t *testing.T) {
	f := newAPIMailboxSignalFixture(t)
	f.addSession(t, "signal-grandchild", "signal-child", "/root/child/grandchild", "signal-parent")
	f.addSession(t, "signal-sibling", "signal-parent", "/root/childish", "signal-parent")
	receipt, err := f.controller.Close(f.ctx, "/root/child")
	require.NoError(t, err)
	require.Equal(t, []string{"signal-child", "signal-grandchild"}, receipt.SignalTargets)
	require.Equal(t, receipt.SignalTargets, f.wakes)
	require.Zero(t, receipt.ClosedCount)
	require.Empty(t, receipt.ClosedSessionIDs)
	for _, id := range []string{"signal-parent", "signal-child", "signal-grandchild", "signal-sibling"} {
		session, err := f.storage.Load(f.ctx, id)
		require.NoError(t, err)
		require.Equal(t, chat.StateActive, session.State, id)
	}
	mail, err := f.store.ListAgentControlMailbox(f.ctx, "signal-sibling", 0, 20)
	require.NoError(t, err)
	require.Empty(t, mail)
	require.Zero(t, f.store.stateReads.Load())
	require.Zero(t, f.store.stateWrites.Load())
}

func TestSessionAgentControllerMailboxSignalClosePartialAcceptanceIsExplicit(t *testing.T) {
	f := newAPIMailboxSignalFixture(t)
	f.addSession(t, "signal-grandchild", "signal-child", "/root/child/grandchild", "signal-parent")
	f.store.appendErr = errors.New("second recipient persistence failed")
	f.store.failSession = "signal-grandchild"
	receipt, err := f.controller.Close(f.ctx, "/root/child")
	require.NoError(t, err, "previous durable acceptance cannot be undone")
	require.True(t, receipt.Accepted)
	require.Equal(t, []string{"signal-child"}, receipt.SignalTargets)
	require.Contains(t, receipt.Error, "signal-grandchild")
	require.Contains(t, receipt.NextAction, "mailbox_delivery_pending")
	require.Zero(t, receipt.ClosedCount)
	require.Equal(t, []string{"signal-child"}, f.wakes)
}

func TestSessionAgentControllerMailboxSignalUnmaterializedBatchUsesSchedulerRequest(t *testing.T) {
	for _, targetKind := range []string{"batch", "task", "allocated-child"} {
		t.Run(targetKind, func(t *testing.T) {
			f := newAPIMailboxSignalFixture(t)
			store := newAPISupervisionBatchStore(t)
			f.handler.SetSubagentBatchStore(store)
			now := time.Now().UTC()
			task := subagentbatch.SubagentTaskRecord{
				TaskID: "signal-task", BatchID: "batch_signal", Status: subagentbatch.TaskRunning,
				OrderIndex: 1, UpdatedAt: now, Version: 1,
			}
			if targetKind == "allocated-child" {
				task.ChildSessionID = "not-materialized"
			}
			created, err := store.CreateBatch(f.ctx, &subagentbatch.SubagentBatch{
				BatchID: "batch_signal", RootScopeID: "signal-parent", ParentSessionID: "signal-parent",
				Status: subagentbatch.BatchRunning, TaskCount: 1, RunningCount: 1,
				ExecutionMode: subagentbatch.ExecutionModeBackground,
				CreatedAt:     now, UpdatedAt: now, HeartbeatAt: now, Version: 1,
			}, []subagentbatch.SubagentTaskRecord{task})
			require.NoError(t, err)
			require.True(t, created)
			target := "signal-task"
			if targetKind == "batch" {
				target = "batch_signal"
			} else if targetKind == "allocated-child" {
				target = "not-materialized"
			}
			receipt, err := f.controller.Close(f.ctx, target)
			require.NoError(t, err)
			require.True(t, receipt.Accepted)
			require.Equal(t, "signal_queued", receipt.Status)
			require.Equal(t, "batch_signal", receipt.BatchID)
			require.Empty(t, receipt.SignalTargets)
			require.Empty(t, receipt.ClosedSessionIDs)
			require.Zero(t, receipt.ClosedCount)
			require.Empty(t, receipt.ExecutionStatus)
			require.Empty(t, receipt.BatchStatus)
			require.Contains(t, receipt.NextAction, "scheduler cancellation request accepted")
			require.Contains(t, receipt.NextAction, "subagent_wait")
			require.Empty(t, f.wakes)
			_, err = f.storage.Load(f.ctx, "not-materialized")
			require.ErrorIs(t, err, chat.ErrSessionNotFound)
			batch, err := store.GetBatch(f.ctx, "batch_signal")
			require.NoError(t, err)
			require.Equal(t, subagentbatch.BatchRunning, batch.Status)
			require.Nil(t, batch.FinishedAt)
			if targetKind == "batch" {
				require.NotNil(t, batch.CancelRequestedAt)
			} else {
				requests, err := store.(subagentbatch.TaskCancellationStore).ListTaskCancellationRequests(f.ctx, "batch_signal")
				require.NoError(t, err)
				require.Len(t, requests, 1)
				require.Equal(t, "signal-task", requests[0].TaskID)
			}
			require.Zero(t, f.store.stateReads.Load())
			require.Zero(t, f.store.stateWrites.Load())
		})
	}
}

func TestSessionAgentControllerMailboxSignalHTTPReturnsAcceptanceWithoutCleanup(t *testing.T) {
	for _, action := range []string{"input", "close", "resume"} {
		t.Run(action, func(t *testing.T) {
			f := newAPIMailboxSignalFixture(t)
			request := httptest.NewRequest(http.MethodPost, "/sessions/signal-parent/agents/signal-child/"+action, strings.NewReader(`{"message":"http followup"}`))
			request = mux.SetURLVars(request, map[string]string{"id": "signal-parent", "agent_id": "signal-child"})
			recorder := httptest.NewRecorder()
			switch action {
			case "input":
				f.handler.SendSessionAgentInput(recorder, request)
			case "close":
				f.handler.CloseSessionAgent(recorder, request)
			case "resume":
				f.handler.ResumeSessionAgent(recorder, request)
			}
			require.Equal(t, http.StatusAccepted, recorder.Code, recorder.Body.String())
			var response struct {
				Agent toolbroker.AgentStatusResult `json:"agent"`
			}
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
			require.True(t, response.Agent.Accepted)
			require.Contains(t, response.Agent.NextAction, "mailbox_wake_pending")
			require.Zero(t, response.Agent.ClosedCount)
			require.Empty(t, response.Agent.ClosedSessionIDs)
			session, err := f.storage.Load(f.ctx, "signal-child")
			require.NoError(t, err)
			require.Equal(t, chat.StateActive, session.State)
			require.Zero(t, f.store.stateReads.Load())
			require.Zero(t, f.store.stateWrites.Load())
		})
	}
}

func TestSessionAgentControllerMailboxSignalHTTPPreservesStampedCaller(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/sessions/route-selected-parent/agents/child/resume", nil)
	request = mux.SetURLVars(request, map[string]string{"id": "route-selected-parent"})
	request = request.WithContext(toolctx.WithSessionID(request.Context(), "trusted-caller"))
	ctx, err := sessionAgentMailboxContext(request)
	require.NoError(t, err)
	require.Equal(t, "trusted-caller", toolctx.SessionID(ctx))
}
