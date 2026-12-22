package commands

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

const (
	mailboxSignalParent = "mailbox-signal-parent"
	mailboxSignalChild  = "mailbox-signal-child"
)

// The controller may read durable identity metadata, but no child execution
// state or lifecycle writes are necessary to accept a mailbox instruction.
type mailboxSignalRuntimeGuard struct{ calls atomic.Int32 }

func (s *mailboxSignalRuntimeGuard) LoadState(context.Context, string) (*runtimechat.RuntimeState, error) {
	s.calls.Add(1)
	return nil, errors.New("controller must not read child runtime state")
}
func (s *mailboxSignalRuntimeGuard) SaveState(context.Context, *runtimechat.RuntimeState) error {
	s.calls.Add(1)
	return errors.New("controller must not write child runtime state")
}
func (s *mailboxSignalRuntimeGuard) DeleteState(context.Context, string) error {
	s.calls.Add(1)
	return errors.New("controller must not delete child runtime state")
}

type mailboxSignalSessionGuard struct {
	runtimechat.SessionStorage
	writes int
}

func (s *mailboxSignalSessionGuard) LoadMetadata(ctx context.Context, id string) (*runtimechat.Session, error) {
	if reader, ok := s.SessionStorage.(runtimechat.SessionStorageMetadataReader); ok {
		return reader.LoadMetadata(ctx, id)
	}
	return s.SessionStorage.Load(ctx, id)
}
func (s *mailboxSignalSessionGuard) rejectWrite() error {
	s.writes++
	return errors.New("controller must not modify child session storage")
}
func (s *mailboxSignalSessionGuard) Save(context.Context, *runtimechat.Session) error {
	return s.rejectWrite()
}
func (s *mailboxSignalSessionGuard) Update(context.Context, *runtimechat.Session) error {
	return s.rejectWrite()
}
func (s *mailboxSignalSessionGuard) Delete(context.Context, string) error { return s.rejectWrite() }
func (s *mailboxSignalSessionGuard) Close(context.Context, string) error  { return s.rejectWrite() }
func (s *mailboxSignalSessionGuard) AddMessage(context.Context, string, interface{}) error {
	return s.rejectWrite()
}

type mailboxSignalRegistryGuard struct {
	agentcontrol.AgentRegistryStore
	writes int
}

func (s *mailboxSignalRegistryGuard) UpsertAgentControlAgent(context.Context, agentcontrol.AgentRecord) (agentcontrol.AgentRecord, error) {
	s.writes++
	return agentcontrol.AgentRecord{}, errors.New("controller must not project child registry state")
}
func (s *mailboxSignalRegistryGuard) CloseAgentControlAgentSubtree(context.Context, string, string, time.Time) (int64, error) {
	s.writes++
	return 0, errors.New("controller must not close child registry identities")
}
func (s *mailboxSignalRegistryGuard) ReactivateAgentControlAgent(context.Context, string) (agentcontrol.AgentRecord, bool, error) {
	s.writes++
	return agentcontrol.AgentRecord{}, false, errors.New("controller must not revive child registry identities")
}
func (s *mailboxSignalRegistryGuard) MarkAgentControlAgentSubtreeStale(context.Context, string, string, time.Time) (int64, error) {
	s.writes++
	return 0, errors.New("controller must not reconcile child registry state")
}

type mailboxSignalFixture struct {
	registry   *localActorRegistry
	events     *runtimechat.InMemoryRuntimeStore
	sessions   *mailboxSignalSessionGuard
	identities *mailboxSignalRegistryGuard
	runtime    *mailboxSignalRuntimeGuard
	wakes      int
}

func newMailboxSignalFixture(t *testing.T) *mailboxSignalFixture {
	t.Helper()
	ctx := context.Background()
	storage := runtimechat.NewInMemoryStorage()
	parent := &runtimechat.Session{ID: mailboxSignalParent, UserID: "mailbox-signal-user", State: runtimechat.StateActive}
	child := &runtimechat.Session{ID: mailboxSignalChild, UserID: parent.UserID, State: runtimechat.StateClosed}
	child.SetContext(toolbroker.AgentSessionContextRootSessionID, parent.ID)
	child.SetContext(toolbroker.AgentSessionContextParentSessionID, parent.ID)
	child.SetContext(toolbroker.AgentSessionContextPath, "/root/child")
	child.SetContext(toolbroker.AgentSessionContextParentTurnID, "original-child-turn")
	child.SetContext(toolbroker.AgentSessionContextParentEpisodeID, "original-child-episode")
	require.NoError(t, storage.Save(ctx, parent))
	require.NoError(t, storage.Save(ctx, child))
	identities, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{Path: filepath.Join(t.TempDir(), "identities.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = identities.Close() })
	_, err = identities.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
		AgentID: child.ID, SessionID: child.ID, RootSessionID: parent.ID,
		ParentSessionID: parent.ID, AgentPath: "/root/child", Status: agentcontrol.AgentStatusClosed,
	})
	require.NoError(t, err)
	f := &mailboxSignalFixture{
		events:     runtimechat.NewInMemoryRuntimeStore(128),
		sessions:   &mailboxSignalSessionGuard{SessionStorage: storage},
		identities: &mailboxSignalRegistryGuard{AgentRegistryStore: identities},
		runtime:    &mailboxSignalRuntimeGuard{},
	}
	host := &localChatRuntimeHost{
		BaseSession: &ChatSession{RuntimeSession: parent}, SessionUser: parent.UserID,
		SessionStore: f.sessions, RuntimeStore: f.runtime, EventStore: f.events,
		AgentRegistryStore: f.identities,
	}
	// A routing failure is deliberately independent of durable acceptance. It
	// also prevents the receiver from legitimately consuming signals while this
	// test observes only the model-facing controller's effects.
	host.SessionHub = runtimechat.NewSessionHub(func(id string) (*runtimechat.SessionActor, error) {
		f.wakes++
		messages, err := f.events.ListAgentControlMailbox(ctx, id, 0, 128)
		require.NoError(t, err)
		require.NotEmpty(t, messages, "routing must happen after durable mailbox append")
		return nil, errors.New("recipient runtime is temporarily unavailable")
	})
	t.Cleanup(host.SessionHub.StopAll)
	f.registry = newLocalActorRegistry(host)
	return f
}

func mailboxSignalContext() context.Context {
	ctx := toolctx.WithSessionID(context.Background(), mailboxSignalParent)
	return agent.WithEpisodeID(agent.WithTurnID(ctx, "origin-turn"), "origin-episode")
}

func (f *mailboxSignalFixture) assertNoControllerStateAccess(t *testing.T) {
	t.Helper()
	require.Zero(t, f.runtime.calls.Load())
	require.Zero(t, f.sessions.writes)
	require.Zero(t, f.identities.writes)
	child, err := f.sessions.Load(context.Background(), mailboxSignalChild)
	require.NoError(t, err)
	require.Equal(t, runtimechat.StateClosed, child.State)
	require.Equal(t, "original-child-turn", localSessionContextString(child, toolbroker.AgentSessionContextParentTurnID))
	require.Equal(t, "original-child-episode", localSessionContextString(child, toolbroker.AgentSessionContextParentEpisodeID))
}

func requireMailboxSignalReceipt(t *testing.T, receipt *toolbroker.AgentStatusResult, signal string) {
	t.Helper()
	require.NotNil(t, receipt)
	require.True(t, receipt.Accepted)
	require.True(t, receipt.Queued)
	require.True(t, receipt.Delivered)
	require.False(t, receipt.Triggered, "a receipt must not claim a child turn was started")
	if signal == "" {
		require.Equal(t, "message_queued", receipt.Status)
	} else {
		require.Equal(t, "signal_queued", receipt.Status)
		require.Equal(t, signal, receipt.Signal)
	}
	require.Contains(t, receipt.NextAction, "mailbox")
	require.Empty(t, receipt.SessionState)
	require.Empty(t, receipt.ExecutionStatus)
	require.Empty(t, receipt.CurrentTaskStatus)
	require.Empty(t, receipt.CloseTargets)
	require.Zero(t, receipt.ClosedCount)
	require.Empty(t, receipt.ClosedSessionIDs)
}

func TestLocalActorRegistryMailboxSignalTransportOnly(t *testing.T) {
	for _, operation := range []string{"send", "followup", "input", "input_false", "interrupt", "close", "resume"} {
		t.Run(operation, func(t *testing.T) {
			f := newMailboxSignalFixture(t)
			ctx := mailboxSignalContext()
			parentMailbox := agentmailbox.NewMemoryStore()
			f.registry.Host.AgentMailbox = parentMailbox
			var receipt *toolbroker.AgentStatusResult
			var err error
			signal, kind, body, trigger := "", toolbroker.AgentMailboxFollowupKind, "new instruction", true
			switch operation {
			case "send", "followup":
				args := toolbroker.AgentMessageArgs{ID: "/root/child", Message: body}
				var result *toolbroker.AgentMessageResult
				if operation == "send" {
					kind, trigger = toolbroker.AgentMailboxMessageKind, false
					result, err = f.registry.SendMessage(ctx, "not-the-runtime-caller", args)
				} else {
					result, err = f.registry.FollowupTask(ctx, "not-the-runtime-caller", args)
				}
				require.NoError(t, err)
				require.True(t, result.Delivered)
				require.True(t, result.Queued)
				require.False(t, result.Triggered)
				receipt = result.Status
			case "input", "input_false", "interrupt":
				args := toolbroker.SendAgentInputArgs{ID: "/root/child", Message: body}
				if operation != "input" {
					interrupt := operation == "interrupt"
					args.Interrupt = &interrupt
				}
				if operation == "interrupt" {
					signal, kind, trigger = toolbroker.AgentMailboxSignalInterrupt, toolbroker.AgentMailboxSignalKind, false
				}
				receipt, err = f.registry.SendInput(ctx, args)
			case "close":
				signal, kind, body, trigger = toolbroker.AgentMailboxSignalClose, toolbroker.AgentMailboxSignalKind, "", false
				receipt, err = f.registry.Close(ctx, "/root/child")
			case "resume":
				signal, kind, body, trigger = toolbroker.AgentMailboxSignalResume, toolbroker.AgentMailboxSignalKind, "", false
				receipt, err = f.registry.Resume(ctx, "/root/child")
			}
			require.NoError(t, err)
			requireMailboxSignalReceipt(t, receipt, signal)
			require.Contains(t, receipt.NextAction, "mailbox_wake_pending")
			require.Equal(t, 1, f.wakes)
			if signal != "" {
				require.Equal(t, []string{mailboxSignalChild}, receipt.SignalTargets)
			}
			messages, err := f.events.ListAgentControlMailbox(ctx, mailboxSignalChild, 0, 128)
			require.NoError(t, err)
			require.Len(t, messages, 1)
			mail := messages[0]
			require.Equal(t, mailboxSignalParent, mail.FromAgent)
			require.Equal(t, mailboxSignalChild, mail.ToAgent)
			require.Equal(t, kind, mail.Kind)
			require.Equal(t, body, mail.Body)
			require.Equal(t, trigger, mail.Metadata["trigger_turn"])
			require.Equal(t, "origin-turn", mail.Metadata["origin_turn_id"])
			require.Equal(t, "origin-episode", mail.Metadata["origin_episode_id"])
			if signal != "" {
				require.Equal(t, signal, mail.Metadata["signal"])
			}
			required, err := parentMailbox.ListDirectRequiredExecutions(ctx, mailboxSignalParent, "origin-turn")
			require.NoError(t, err)
			if trigger || signal == toolbroker.AgentMailboxSignalInterrupt {
				require.Equal(t, []agentmailbox.DirectExecutionKey{{
					ParentSessionID: mailboxSignalParent, OriginTurnID: "origin-turn",
					TaskID: mailboxSignalChild, ExecutionGeneration: 1,
				}}, required)
				require.EqualValues(t, 1, mail.Metadata["execution_generation"])
			} else {
				require.Empty(t, required)
				require.NotContains(t, mail.Metadata, "execution_generation")
			}
			f.assertNoControllerStateAccess(t)
		})
	}
}

func TestLocalActorRegistryMailboxSignalMaterializedBatchWorkerKeepsBatchOwnership(t *testing.T) {
	const batchID, taskID = "mailbox-signal-batch", "bound-task"
	for _, operation := range []string{"followup", "input-followup", "input-interrupt"} {
		for _, target := range []struct{ name, id string }{
			{"task_id", taskID},
			{"child_session_id", mailboxSignalChild},
			{"agent_path", "/root/child"},
		} {
			t.Run(operation+"/"+target.name, func(t *testing.T) {
				f := newMailboxSignalFixture(t)
				ctx := mailboxSignalContext()
				parentMailbox := agentmailbox.NewMemoryStore()
				f.registry.Host.AgentMailbox = parentMailbox
				store := newTestSubagentBatchStore(t)
				f.registry.Host.SubagentBatches = store
				created, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
					BatchID: batchID, RootScopeID: mailboxSignalParent, ParentSessionID: mailboxSignalParent,
					ExecutionMode: subagentbatch.ExecutionModeBackground,
					Status:        subagentbatch.BatchRunning, TaskCount: 1, RunningCount: 1,
				}, []subagentbatch.SubagentTaskRecord{{
					TaskID: taskID, ChildSessionID: mailboxSignalChild, Status: subagentbatch.TaskRunning,
				}})
				require.NoError(t, err)
				require.True(t, created)
				child, err := f.sessions.Load(ctx, mailboxSignalChild)
				require.NoError(t, err)
				child.SetContext(toolbroker.AgentSessionContextBatchID, batchID)
				child.SetContext(toolbroker.AgentSessionContextBatchTaskID, taskID)
				require.NoError(t, f.sessions.SessionStorage.Save(ctx, child))
				beforeSession, err := f.sessions.Load(ctx, mailboxSignalChild)
				require.NoError(t, err)
				beforeBatch, err := store.GetBatch(ctx, batchID)
				require.NoError(t, err)
				beforeTask, err := store.GetTask(ctx, batchID, taskID)
				require.NoError(t, err)

				const prompt = "continue the materialized batch task"
				var receipt *toolbroker.AgentStatusResult
				signal, kind, trigger := "", toolbroker.AgentMailboxFollowupKind, true
				if operation == "followup" {
					result, callErr := f.registry.FollowupTask(ctx, mailboxSignalParent,
						toolbroker.AgentMessageArgs{Target: target.id, Message: prompt})
					require.NoError(t, callErr)
					require.NotNil(t, result)
					require.Equal(t, mailboxSignalChild, result.TargetSessionID)
					receipt = result.Status
				} else {
					interrupt := operation == "input-interrupt"
					if interrupt {
						signal, kind, trigger = toolbroker.AgentMailboxSignalInterrupt, toolbroker.AgentMailboxSignalKind, false
					}
					receipt, err = f.registry.SendInput(ctx, toolbroker.SendAgentInputArgs{
						ID: target.id, Message: prompt, Interrupt: &interrupt,
					})
					require.NoError(t, err)
				}
				requireMailboxSignalReceipt(t, receipt, signal)
				require.Equal(t, mailboxSignalChild, receipt.SessionID)
				require.Contains(t, receipt.NextAction, "mailbox_wake_pending")
				require.Equal(t, 1, f.wakes)
				messages, err := f.events.ListAgentControlMailbox(ctx, mailboxSignalChild, 0, 128)
				require.NoError(t, err)
				require.Len(t, messages, 1)
				mail := messages[0]
				require.Equal(t, mailboxSignalParent, mail.FromAgent)
				require.Equal(t, mailboxSignalChild, mail.ToAgent)
				require.Equal(t, kind, mail.Kind)
				require.Equal(t, prompt, mail.Body)
				require.Equal(t, trigger, mail.Metadata["trigger_turn"])
				require.Equal(t, "origin-turn", mail.Metadata["origin_turn_id"])
				require.Equal(t, "origin-episode", mail.Metadata["origin_episode_id"])
				require.Equal(t, batchID, mail.Metadata["batch_id"])
				if signal != "" {
					require.Equal(t, signal, mail.Metadata["signal"])
					require.Equal(t, []string{mailboxSignalChild}, receipt.SignalTargets)
				}
				require.NotContains(t, mail.Metadata, "execution_generation")
				required, err := parentMailbox.ListRequiredTasks(ctx, mailboxSignalParent, "origin-turn")
				require.NoError(t, err)
				require.Empty(t, required, "the batch ledger already owns the worker's required result")
				executions, err := parentMailbox.ListDirectRequiredExecutions(ctx, mailboxSignalParent, "origin-turn")
				require.NoError(t, err)
				require.Empty(t, executions, "a batch instruction must not allocate a direct generation")
				afterBatch, err := store.GetBatch(ctx, batchID)
				require.NoError(t, err)
				require.Equal(t, beforeBatch, afterBatch)
				afterTask, err := store.GetTask(ctx, batchID, taskID)
				require.NoError(t, err)
				require.Equal(t, beforeTask, afterTask, "only the worker may transition its execution")
				afterSession, err := f.sessions.Load(ctx, mailboxSignalChild)
				require.NoError(t, err)
				require.Equal(t, beforeSession, afterSession)
				f.assertNoControllerStateAccess(t)
			})
		}
	}
}

type mailboxSignalFailingEvents struct {
	runtimechat.EventStore
	err error
}

func (s mailboxSignalFailingEvents) AppendEvent(context.Context, runtimeevents.Event) (int64, error) {
	return 0, s.err
}

func TestLocalActorRegistryMailboxSignalDurableFailureNeverRoutesOrFallsBack(t *testing.T) {
	for _, operation := range []string{"send", "input", "interrupt", "close", "resume"} {
		t.Run(operation, func(t *testing.T) {
			f := newMailboxSignalFixture(t)
			writeErr := errors.New("durable mailbox append failed")
			f.registry.Host.EventStore = mailboxSignalFailingEvents{EventStore: f.events, err: writeErr}
			ctx := mailboxSignalContext()
			parentMailbox := agentmailbox.NewMemoryStore()
			f.registry.Host.AgentMailbox = parentMailbox
			var err error
			switch operation {
			case "send":
				result, callErr := f.registry.SendMessage(ctx, mailboxSignalParent, toolbroker.AgentMessageArgs{ID: mailboxSignalChild, Message: "do not lose this"})
				require.Nil(t, result)
				err = callErr
			case "input", "interrupt":
				interrupt := operation == "interrupt"
				result, callErr := f.registry.SendInput(ctx, toolbroker.SendAgentInputArgs{ID: mailboxSignalChild, Message: "do not lose this", Interrupt: &interrupt})
				require.Nil(t, result)
				err = callErr
			case "close":
				result, callErr := f.registry.Close(ctx, mailboxSignalChild)
				require.Nil(t, result)
				err = callErr
			case "resume":
				result, callErr := f.registry.Resume(ctx, mailboxSignalChild)
				require.Nil(t, result)
				err = callErr
			}
			require.ErrorIs(t, err, writeErr)
			require.Zero(t, f.wakes, "failed durability must not create or command a live actor")
			messages, err := f.events.ListAgentControlMailbox(ctx, mailboxSignalChild, 0, 128)
			require.NoError(t, err)
			require.Empty(t, messages)
			required, err := parentMailbox.ListRequiredTasks(ctx, mailboxSignalParent, "origin-turn")
			require.NoError(t, err)
			require.Empty(t, required, "a failed durable append must undo the sender's required dispatch")
			f.assertNoControllerStateAccess(t)
		})
	}
}

func TestLocalActorRegistryMailboxSignalCloseDoesNotStopActor(t *testing.T) {
	f := newMailboxSignalFixture(t)
	var stopped atomic.Bool
	// Intentionally keep the receiver's stores/bus separate. It has no access
	// to this test's durable inbox, so only an illicit controller stop could
	// stop it. Real recipient-side signal consumption is tested in chat.
	hub := runtimechat.NewSessionHub(func(id string) (*runtimechat.SessionActor, error) {
		return runtimechat.NewSessionActor(id, runtimechat.SessionActorConfig{
			Agent:  agent.NewAgent(&agent.Config{Name: "mailbox-signal-receiver"}, nil),
			OnStop: func() { stopped.Store(true) },
		})
	})
	t.Cleanup(hub.StopAll)
	f.registry.Host.SessionHub = hub
	actor, err := hub.GetOrCreate(mailboxSignalChild)
	require.NoError(t, err)
	receipt, err := f.registry.Close(mailboxSignalContext(), mailboxSignalChild)
	require.NoError(t, err)
	requireMailboxSignalReceipt(t, receipt, toolbroker.AgentMailboxSignalClose)
	require.NotContains(t, receipt.NextAction, "mailbox_wake_pending")
	current, found := hub.Get(mailboxSignalChild)
	require.True(t, found)
	require.Same(t, actor, current)
	require.False(t, actor.IsStopped())
	require.False(t, stopped.Load())
	f.assertNoControllerStateAccess(t)
}

func TestLocalActorRegistryMailboxSignalCloseScopedDescendantsOnly(t *testing.T) {
	f := newMailboxSignalFixture(t)
	ctx := mailboxSignalContext()
	for _, node := range []struct{ id, parent, path string }{
		{"grandchild", mailboxSignalChild, "/root/child/grandchild"},
		{"sibling", mailboxSignalParent, "/root/sibling"},
	} {
		session := &runtimechat.Session{ID: node.id, UserID: "mailbox-signal-user", State: runtimechat.StateActive}
		session.SetContext(toolbroker.AgentSessionContextRootSessionID, mailboxSignalParent)
		session.SetContext(toolbroker.AgentSessionContextParentSessionID, node.parent)
		session.SetContext(toolbroker.AgentSessionContextPath, node.path)
		require.NoError(t, f.sessions.SessionStorage.Save(ctx, session))
		_, err := f.identities.AgentRegistryStore.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
			AgentID: node.id, SessionID: node.id, RootSessionID: mailboxSignalParent,
			ParentSessionID: node.parent, AgentPath: node.path,
		})
		require.NoError(t, err)
	}
	// An identity-only container is not a real session address.
	_, err := f.identities.AgentRegistryStore.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
		AgentID: "identity-only-container", RootSessionID: mailboxSignalParent,
		ParentSessionID: mailboxSignalChild, AgentPath: "/root/child/container",
	})
	require.NoError(t, err)
	_, err = f.identities.AgentRegistryStore.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
		AgentID: "allocated-container", SessionID: "not-materialized-child",
		RootSessionID: mailboxSignalParent, ParentSessionID: mailboxSignalChild,
		AgentPath: "/root/child/allocated",
	})
	require.NoError(t, err)
	receipt, err := f.registry.Close(ctx, "/root/child")
	require.NoError(t, err)
	requireMailboxSignalReceipt(t, receipt, toolbroker.AgentMailboxSignalClose)
	require.ElementsMatch(t, []string{mailboxSignalChild, "grandchild"}, receipt.SignalTargets)
	require.Equal(t, 2, f.wakes)
	for _, id := range []string{mailboxSignalChild, "grandchild"} {
		messages, err := f.events.ListAgentControlMailbox(ctx, id, 0, 128)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		require.Equal(t, toolbroker.AgentMailboxSignalClose, messages[0].Metadata["signal"])
	}
	for _, id := range []string{mailboxSignalParent, "sibling", "identity-only-container", "not-materialized-child"} {
		messages, err := f.events.ListAgentControlMailbox(ctx, id, 0, 128)
		require.NoError(t, err)
		require.Empty(t, messages)
	}
	f.assertNoControllerStateAccess(t)
}

func TestLocalActorRegistryMailboxSignalMetadataIdentityWithoutRegistry(t *testing.T) {
	f := newMailboxSignalFixture(t)
	f.registry.Host.AgentRegistryStore = nil
	result, err := f.registry.FollowupTask(mailboxSignalContext(), mailboxSignalParent,
		toolbroker.AgentMessageArgs{ID: "/root/child", Message: "metadata identity only"})
	require.NoError(t, err)
	requireMailboxSignalReceipt(t, result.Status, "")
	require.Equal(t, mailboxSignalChild, result.TargetSessionID)
	require.Equal(t, 1, f.wakes)
	f.assertNoControllerStateAccess(t)
}

func TestLocalActorRegistryMailboxSignalBoundTaskIdentityAndUnboundSchedulerClose(t *testing.T) {
	f := newMailboxSignalFixture(t)
	ctx := mailboxSignalContext()
	store := newTestSubagentBatchStore(t)
	f.registry.Host.SubagentBatches = store
	_, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID: "mailbox-signal-batch", RootScopeID: mailboxSignalParent,
		ParentSessionID: mailboxSignalParent, Status: subagentbatch.BatchRunning, TaskCount: 3,
	}, []subagentbatch.SubagentTaskRecord{
		{TaskID: "bound-task", ChildSessionID: mailboxSignalChild, Status: subagentbatch.TaskRunning},
		{TaskID: "unbound-task", Status: subagentbatch.TaskRunning},
		{TaskID: "allocated-task", ChildSessionID: "not-materialized-child", Status: subagentbatch.TaskRunning},
	})
	require.NoError(t, err)
	receipt, err := f.registry.Resume(ctx, "bound-task")
	require.NoError(t, err)
	requireMailboxSignalReceipt(t, receipt, toolbroker.AgentMailboxSignalResume)
	require.Equal(t, mailboxSignalChild, receipt.SessionID)
	for _, target := range []string{"mailbox-signal-batch", "unbound-task", "allocated-task", "not-materialized-child"} {
		_, err := f.registry.Resume(ctx, target)
		require.Error(t, err, "a batch or an unbound task is not a session mailbox")
	}
	for _, target := range []string{"unbound-task", "allocated-task"} {
		receipt, err = f.registry.Close(ctx, target)
		require.NoError(t, err)
		requireMailboxSignalReceipt(t, receipt, toolbroker.AgentMailboxSignalClose)
		require.Empty(t, receipt.SignalTargets)
		require.Empty(t, receipt.SessionID)
		require.Equal(t, "mailbox-signal-batch", receipt.BatchID)
		require.Equal(t, target, receipt.CurrentTaskID)
		task, err := store.GetTask(ctx, "mailbox-signal-batch", target)
		require.NoError(t, err)
		require.Equal(t, subagentbatch.TaskRunning, task.Status, "the scheduler owner, not the parent, settles execution")
	}
	require.Equal(t, 1, f.wakes, "unbound scheduler cancellation must not fabricate an actor")
	requests, err := store.(subagentbatch.TaskCancellationStore).ListTaskCancellationRequests(ctx, "mailbox-signal-batch")
	require.NoError(t, err)
	require.Len(t, requests, 2)
	require.ElementsMatch(t, []string{"unbound-task", "allocated-task"}, []string{requests[0].TaskID, requests[1].TaskID})
	messages, err := f.events.ListAgentControlMailbox(ctx, "not-materialized-child", 0, 128)
	require.NoError(t, err)
	require.Empty(t, messages)
	f.assertNoControllerStateAccess(t)
}

func TestLocalActorRegistryMailboxSignalScopeRejectsForeignAndUnknownTargets(t *testing.T) {
	f := newMailboxSignalFixture(t)
	foreign := &runtimechat.Session{ID: "foreign-child", UserID: "mailbox-signal-user"}
	foreign.SetContext(toolbroker.AgentSessionContextRootSessionID, "foreign-root")
	foreign.SetContext(toolbroker.AgentSessionContextParentSessionID, "foreign-root")
	foreign.SetContext(toolbroker.AgentSessionContextPath, "/foreign/child")
	require.NoError(t, f.sessions.SessionStorage.Save(context.Background(), foreign))
	for _, target := range []string{"foreign-child", "/foreign/child", "nonexistent-child"} {
		_, err := f.registry.Resume(mailboxSignalContext(), target)
		require.Error(t, err)
		_, err = f.registry.Close(mailboxSignalContext(), target)
		require.Error(t, err)
	}
	require.Zero(t, f.wakes)
	f.assertNoControllerStateAccess(t)
}

var _ runtimechat.RuntimeStateStore = (*mailboxSignalRuntimeGuard)(nil)
var _ runtimechat.SessionStorage = (*mailboxSignalSessionGuard)(nil)
var _ agentcontrol.AgentRegistryStore = (*mailboxSignalRegistryGuard)(nil)
