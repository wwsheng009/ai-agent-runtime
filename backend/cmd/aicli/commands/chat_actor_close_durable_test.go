package commands

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

func newLocalCloseDurableRegistry(t *testing.T, bound bool) *localActorRegistry {
	t.Helper()
	r := newLocalTaskIdentityRegistry(t, bound)
	r.Host.SessionUser = "close-user"
	r.Host.SessionStore = runtimechat.NewInMemoryStorage()
	ids := []string{localTaskIdentityParent}
	if bound {
		ids = append(ids, "child-live-1")
	}
	for _, id := range ids {
		session := &runtimechat.Session{ID: id, UserID: r.Host.SessionUser, State: runtimechat.StateActive}
		session.SetContext(toolbroker.AgentSessionContextRootSessionID, localTaskIdentityParent)
		if id != localTaskIdentityParent {
			session.SetContext(toolbroker.AgentSessionContextParentSessionID, localTaskIdentityParent)
		}
		require.NoError(t, r.Host.SessionStore.Save(context.Background(), session))
	}
	return r
}

// Keep recipient/scheduler execution offline so observations cover only the
// parent tool. Durable requests may be appended, but lifecycle rows must not
// change, even for an idle queued batch that an operator API could settle.
func guardLocalCloseBoundary(t *testing.T, r *localActorRegistry) *runtimechat.InMemoryRuntimeStore {
	t.Helper()
	ctx := context.Background()
	host := r.Host
	events := runtimechat.NewInMemoryRuntimeStore(128)
	host.EventStore = events
	runtimeGuard := &mailboxSignalRuntimeGuard{}
	host.RuntimeStore = runtimeGuard
	sessions := &mailboxSignalSessionGuard{SessionStorage: host.SessionStore}
	host.SessionStore = sessions
	beforeSessions, err := sessions.List(ctx, host.SessionUser)
	require.NoError(t, err)
	var identities *mailboxSignalRegistryGuard
	var beforeRows []agentcontrol.AgentRecord
	if host.AgentRegistryStore != nil {
		identities = &mailboxSignalRegistryGuard{AgentRegistryStore: host.AgentRegistryStore}
		host.AgentRegistryStore = identities
		beforeRows, err = identities.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{IncludeClosed: true})
		require.NoError(t, err)
	}
	batches, err := host.SubagentBatches.ListBatches(ctx, subagentbatch.BatchFilter{})
	require.NoError(t, err)
	beforeTasks := make(map[string][]subagentbatch.SubagentTaskRecord)
	for _, batch := range batches {
		beforeTasks[batch.BatchID], err = host.SubagentBatches.ListTasks(ctx, batch.BatchID)
		require.NoError(t, err)
	}
	host.SessionHub = runtimechat.NewSessionHub(func(id string) (*runtimechat.SessionActor, error) {
		mail, err := events.ListAgentControlMailbox(ctx, id, 0, 128)
		require.NoError(t, err)
		require.NotEmpty(t, mail, "trywake must follow the durable append")
		return nil, errors.New("recipient intentionally offline")
	})
	t.Cleanup(host.SessionHub.StopAll)
	t.Cleanup(func() {
		assert.Zero(t, runtimeGuard.calls.Load(), "parent close must not access recipient runtime")
		assert.Zero(t, sessions.writes)
		for _, before := range beforeSessions {
			after, err := sessions.Load(ctx, before.ID)
			require.NoError(t, err)
			assert.Equal(t, before, after)
		}
		if identities != nil {
			assert.Zero(t, identities.writes)
			after, err := identities.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{IncludeClosed: true})
			require.NoError(t, err)
			assert.Equal(t, beforeRows, after)
		}
		for _, before := range batches {
			after, err := host.SubagentBatches.GetBatch(ctx, before.BatchID)
			require.NoError(t, err)
			expected := before
			if after.CancelRequestedAt != nil {
				// Cancellation intent is the message to the scheduler, not a
				// lifecycle outcome. Only those request fields may change.
				assert.Equal(t, toolbroker.ToolSubagentClose, after.CancelReason)
				expected.CancelRequestedAt, expected.CancelReason = after.CancelRequestedAt, after.CancelReason
				expected.Version, expected.UpdatedAt = after.Version, after.UpdatedAt
			}
			assert.Equal(t, &expected, after, "parent close must not mutate batch lifecycle: %s", before.BatchID)
			tasks, err := host.SubagentBatches.ListTasks(ctx, before.BatchID)
			require.NoError(t, err)
			assert.Equal(t, beforeTasks[before.BatchID], tasks, "only the scheduler may settle task execution")
		}
	})
	return events
}

func localCloseRequestContext(caller string) context.Context {
	return agent.WithTurnID(toolctx.WithSessionID(context.Background(), caller), "close-request-turn")
}

func requireLocalCloseSignals(t *testing.T, events *runtimechat.InMemoryRuntimeStore, caller string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		messages, err := events.ListAgentControlMailbox(context.Background(), id, 0, 128)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		mail := messages[0]
		require.NotEmpty(t, mail.ID)
		require.Equal(t, caller, mail.FromAgent)
		require.Equal(t, id, mail.ToAgent)
		require.Equal(t, caller, mail.Metadata["from_session_id"])
		require.Equal(t, id, mail.Metadata["target_session_id"])
		require.Equal(t, "close-request-turn", mail.Metadata["origin_turn_id"])
		require.Equal(t, toolbroker.AgentMailboxSignalKind, mail.Kind)
		require.Equal(t, toolbroker.AgentMailboxSignalClose, mail.Metadata["signal"])
		require.Equal(t, false, mail.Metadata["trigger_turn"])
		require.Empty(t, mail.Body)
	}
}

func TestLocalActorRegistryCloseDurableTargetsReportsIntent(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		bound      bool
	}{
		{"unbound_task", "task", false}, {"unbound_batch", "batch", false},
		{"bound_task", "task", true}, {"bound_batch", "batch", true}, {"child", "child", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry := newLocalCloseDurableRegistry(t, tc.bound)
			events := guardLocalCloseBoundary(t, registry)
			ctx := localCloseRequestContext(localTaskIdentityParent)
			store := registry.Host.SubagentBatches
			batches, err := store.ListBatches(ctx, subagentbatch.BatchFilter{ParentSessionID: localTaskIdentityParent})
			require.NoError(t, err)
			require.Len(t, batches, 1)
			batchID := batches[0].BatchID
			target := "t1"
			if tc.kind == "batch" {
				target = batchID
			} else if tc.kind == "child" {
				target = "child-live-1"
			}
			receipt, err := registry.Close(ctx, target)
			require.NoError(t, err)
			requireMailboxSignalReceipt(t, receipt, toolbroker.AgentMailboxSignalClose)
			require.False(t, receipt.Exists, "acceptance is not a runtime existence/status observation")
			require.Equal(t, target, receipt.ID)
			require.Equal(t, batchID, receipt.BatchID)
			require.Empty(t, receipt.BatchStatus)
			if tc.bound {
				require.Equal(t, "child-live-1", receipt.SessionID)
				require.Equal(t, []string{"child-live-1"}, receipt.SignalTargets)
				require.Contains(t, receipt.NextAction, "mailbox_wake_pending")
				requireLocalCloseSignals(t, events, localTaskIdentityParent, "child-live-1")
			} else {
				require.Empty(t, receipt.SessionID, "an unbound task/batch is not a child session")
				require.Empty(t, receipt.SignalTargets)
				require.Empty(t, registry.Host.SessionHub.ActiveSessionIDs(10))
			}
			if tc.kind == "batch" {
				require.Empty(t, receipt.CurrentTaskID)
			} else {
				require.Equal(t, "t1", receipt.CurrentTaskID)
				requests, err := store.(subagentbatch.TaskCancellationStore).ListTaskCancellationRequests(ctx, batchID)
				require.NoError(t, err)
				require.Len(t, requests, 1)
				require.Equal(t, batchID, requests[0].BatchID)
				require.Equal(t, "t1", requests[0].TaskID)
				require.Equal(t, toolbroker.ToolSubagentClose, requests[0].Reason)
			}
			mail, err := events.ListAgentControlMailbox(ctx, localTaskIdentityParent, 0, 10)
			require.NoError(t, err)
			require.Empty(t, mail, "close must not address the caller as a child")
		})
	}
}

func TestLocalActorRegistryCloseRejectsForeignCaller(t *testing.T) {
	registry := newLocalCloseDurableRegistry(t, true)
	events := guardLocalCloseBoundary(t, registry)
	ctx := context.Background()
	store := registry.Host.SubagentBatches
	batches, err := store.ListBatches(ctx, subagentbatch.BatchFilter{ParentSessionID: localTaskIdentityParent})
	require.NoError(t, err)
	require.Len(t, batches, 1)
	batchID := batches[0].BatchID
	registry.Host.BaseSession.RuntimeSession.ID = "foreign-parent"
	for _, target := range []string{batchID, "t1", "child-live-1"} {
		receipt, err := registry.Close(ctx, target)
		require.Error(t, err)
		require.Nil(t, receipt)
	}
	requests, err := store.(subagentbatch.TaskCancellationStore).ListTaskCancellationRequests(ctx, batchID)
	require.NoError(t, err)
	require.Empty(t, requests)
	for _, id := range []string{localTaskIdentityParent, "foreign-parent", "child-live-1"} {
		mail, err := events.ListAgentControlMailbox(ctx, id, 0, 10)
		require.NoError(t, err)
		require.Empty(t, mail)
	}
}

func TestLocalActorRegistryCloseQueuedBatchWithoutChild(t *testing.T) {
	registry := newLocalCloseDurableRegistry(t, false)
	ctx := localCloseRequestContext(localTaskIdentityParent)
	_, err := registry.Host.SubagentBatches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID: "queued-close", ParentSessionID: localTaskIdentityParent, TaskCount: 1,
		Status: subagentbatch.BatchQueued,
	}, []subagentbatch.SubagentTaskRecord{{TaskID: "queued", Status: subagentbatch.TaskReady}})
	require.NoError(t, err)
	events := guardLocalCloseBoundary(t, registry)
	receipt, err := registry.Close(ctx, "queued-close")
	require.NoError(t, err)
	requireMailboxSignalReceipt(t, receipt, toolbroker.AgentMailboxSignalClose)
	require.Equal(t, "queued-close", receipt.ID)
	require.Equal(t, "queued-close", receipt.BatchID)
	require.Empty(t, receipt.BatchStatus)
	require.Empty(t, receipt.CurrentTaskID)
	require.Empty(t, receipt.SessionID)
	require.Empty(t, receipt.SignalTargets)
	require.Empty(t, registry.Host.SessionHub.ActiveSessionIDs(10), "an unbound scheduler request must not invent a child actor")
	for _, id := range []string{localTaskIdentityParent, "queued-close", "queued"} {
		mail, err := events.ListAgentControlMailbox(ctx, id, 0, 10)
		require.NoError(t, err)
		require.Empty(t, mail)
	}
}

func TestLocalActorRegistryCloseMixedDescendantKeepsAncestorsAndSiblings(t *testing.T) {
	for _, target := range []string{"/root/plain/child-n", "child-n", "nested-task"} {
		t.Run(target, func(t *testing.T) {
			registry := newLocalTaskIdentityRegistry(t, false)
			ctx := context.Background()
			host := registry.Host
			host.SessionUser = "close-user"
			host.SessionStore = runtimechat.NewInMemoryStorage()
			identities, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{Path: filepath.Join(t.TempDir(), "agents.db")})
			require.NoError(t, err)
			t.Cleanup(func() { _ = identities.Close() })
			host.AgentRegistryStore = identities
			for _, node := range []struct{ id, parent, path string }{
				{localTaskIdentityParent, "", "/root"},
				{"observer", localTaskIdentityParent, "/root/observer"},
				{"plain", localTaskIdentityParent, "/root/plain"},
				{"child-n", "plain", "/root/plain/child-n"},
				{"middle", "child-n", "/root/plain/child-n/middle"},
				{"sibling", "plain", "/root/plain/sibling"},
			} {
				session := &runtimechat.Session{ID: node.id, UserID: "close-user", State: runtimechat.StateActive}
				session.SetContext(toolbroker.AgentSessionContextRootSessionID, localTaskIdentityParent)
				session.SetContext(toolbroker.AgentSessionContextParentSessionID, node.parent)
				session.SetContext(toolbroker.AgentSessionContextPath, node.path)
				require.NoError(t, host.SessionStore.Save(ctx, session))
				_, err := identities.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
					AgentID: node.id, RootSessionID: localTaskIdentityParent, SessionID: node.id,
					ParentSessionID: node.parent, AgentPath: node.path,
				})
				require.NoError(t, err)
			}
			seed := func(id, scope, owner string, tasks ...subagentbatch.SubagentTaskRecord) {
				_, err := host.SubagentBatches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
					BatchID: id, RootScopeID: scope, ParentSessionID: owner,
					Status: subagentbatch.BatchRunning, TaskCount: len(tasks),
				}, tasks)
				require.NoError(t, err)
			}
			seed("nested", "plain", "plain",
				subagentbatch.SubagentTaskRecord{TaskID: "nested-task", ChildSessionID: "child-n", Status: subagentbatch.TaskRunning},
				subagentbatch.SubagentTaskRecord{TaskID: "sibling-task", ChildSessionID: "sibling", Status: subagentbatch.TaskRunning})
			seed("deep", "middle", "middle", subagentbatch.SubagentTaskRecord{TaskID: "unbound", Status: subagentbatch.TaskRunning})
			seed("foreign", "other-root", "middle", subagentbatch.SubagentTaskRecord{TaskID: "foreign-task", ChildSessionID: "foreign-child"})
			caller := "observer"
			if target == "nested-task" {
				caller = "plain"
			}
			events := guardLocalCloseBoundary(t, registry)
			receipt, err := registry.Close(localCloseRequestContext(caller), target)
			require.NoError(t, err)
			requireMailboxSignalReceipt(t, receipt, toolbroker.AgentMailboxSignalClose)
			require.Equal(t, "child-n", receipt.SessionID)
			require.ElementsMatch(t, []string{"child-n", "middle"}, receipt.SignalTargets)
			requireLocalCloseSignals(t, events, caller, "child-n", "middle")
			requests, err := host.SubagentBatches.(subagentbatch.TaskCancellationStore).ListTaskCancellationRequests(ctx, "nested")
			require.NoError(t, err)
			require.Len(t, requests, 1)
			require.Equal(t, "nested", requests[0].BatchID)
			require.Equal(t, "nested-task", requests[0].TaskID)
			require.Equal(t, toolbroker.ToolSubagentClose, requests[0].Reason)
			foreignRequests, err := host.SubagentBatches.(subagentbatch.TaskCancellationStore).ListTaskCancellationRequests(ctx, "foreign")
			require.NoError(t, err)
			require.Empty(t, foreignRequests)
			for _, id := range []string{localTaskIdentityParent, "plain", "observer", "sibling", "foreign-child", "unbound"} {
				mail, err := events.ListAgentControlMailbox(ctx, id, 0, 128)
				require.NoError(t, err)
				require.Empty(t, mail, "close must address only materialized descendants: %s", id)
			}
		})
	}
}
