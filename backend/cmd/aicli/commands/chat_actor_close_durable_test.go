package commands

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

func TestLocalActorRegistryCloseDurableTargetsReportsIntent(t *testing.T) {
	for _, kind := range []string{"task", "batch", "child"} {
		t.Run(kind, func(t *testing.T) {
			registry := newLocalTaskIdentityRegistry(t, kind == "child")
			ctx := context.Background()
			store := registry.Host.SubagentBatches
			batches, err := store.ListBatches(ctx, subagentbatch.BatchFilter{ParentSessionID: localTaskIdentityParent})
			require.NoError(t, err)
			require.Len(t, batches, 1)
			batchID := batches[0].BatchID
			target := "t1"
			if kind == "batch" {
				target = batchID
			} else if kind == "child" {
				target = "child-live-1"
			}
			receipt, err := registry.Close(ctx, target)
			require.NoError(t, err)
			require.True(t, receipt.Exists)
			require.Equal(t, "running", receipt.Status)
			require.Equal(t, "wait_for_durable_terminal", receipt.NextAction)
			require.NotEmpty(t, receipt.CloseTargets)
			require.NotEmpty(t, receipt.CloseTargets[0].CancelRequestedAt)
			batch, err := store.GetBatch(ctx, batchID)
			require.NoError(t, err)
			require.Equal(t, subagentbatch.BatchRunning, batch.Status)
			require.Nil(t, batch.FinishedAt)
			if kind == "batch" {
				require.NotNil(t, batch.CancelRequestedAt)
			} else {
				require.Nil(t, batch.CancelRequestedAt)
				requests, err := store.(subagentbatch.TaskCancellationStore).ListTaskCancellationRequests(ctx, batchID)
				require.NoError(t, err)
				require.Len(t, requests, 1)
				require.Equal(t, "t1", requests[0].TaskID)
			}
		})
	}
}

func TestLocalActorRegistryCloseRejectsForeignCaller(t *testing.T) {
	registry := newLocalTaskIdentityRegistry(t, true)
	ctx := context.Background()
	store := registry.Host.SubagentBatches
	batches, err := store.ListBatches(ctx, subagentbatch.BatchFilter{ParentSessionID: localTaskIdentityParent})
	require.NoError(t, err)
	batchID := batches[0].BatchID
	registry.Host.BaseSession.RuntimeSession.ID = "foreign-parent"
	for _, target := range []string{batchID, "t1", "child-live-1"} {
		_, err := registry.Close(ctx, target)
		require.Error(t, err)
	}
	batch, err := store.GetBatch(ctx, batchID)
	require.NoError(t, err)
	require.Nil(t, batch.CancelRequestedAt)
	requests, err := store.(subagentbatch.TaskCancellationStore).ListTaskCancellationRequests(ctx, batchID)
	require.NoError(t, err)
	require.Empty(t, requests)
}

func TestLocalActorRegistryCloseQueuedBatchWithoutChild(t *testing.T) {
	registry := newLocalTaskIdentityRegistry(t, false)
	ctx := context.Background()
	_, err := registry.Host.SubagentBatches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID: "queued-close", ParentSessionID: localTaskIdentityParent, TaskCount: 1,
		Status: subagentbatch.BatchQueued,
	}, []subagentbatch.SubagentTaskRecord{{TaskID: "queued", Status: subagentbatch.TaskReady}})
	require.NoError(t, err)
	receipt, err := registry.Close(ctx, "queued-close")
	require.NoError(t, err)
	require.True(t, receipt.Exists)
	require.Equal(t, "canceled", receipt.ExecutionStatus)
	require.Equal(t, "canceled", receipt.BatchStatus)
	require.Equal(t, "stopped", receipt.Status)
	require.Zero(t, receipt.ClosedCount, "a batch id is not a session to close")
	require.Empty(t, receipt.NextAction)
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
			receipt, err := registry.Close(toolctx.WithSessionID(ctx, caller), target)
			require.NoError(t, err)
			require.ElementsMatch(t, []string{"child-n", "middle"}, receipt.ClosedSessionIDs)
			require.Equal(t, "running", receipt.ExecutionStatus)
			require.Equal(t, "wait_for_durable_terminal", receipt.NextAction)
			require.Len(t, receipt.CloseTargets, 2)
			requests, err := host.SubagentBatches.(subagentbatch.TaskCancellationStore).ListTaskCancellationRequests(ctx, "nested")
			require.NoError(t, err)
			require.Len(t, requests, 1)
			require.Equal(t, "nested-task", requests[0].TaskID)
			for _, id := range []string{"nested", "foreign"} {
				batch, err := host.SubagentBatches.GetBatch(ctx, id)
				require.NoError(t, err)
				require.Nil(t, batch.CancelRequestedAt)
			}
			deep, err := host.SubagentBatches.GetBatch(ctx, "deep")
			require.NoError(t, err)
			require.NotNil(t, deep.CancelRequestedAt)
			for _, id := range []string{localTaskIdentityParent, "plain", "observer", "sibling"} {
				session, err := host.SessionStore.Load(ctx, id)
				require.NoError(t, err)
				require.Equal(t, runtimechat.StateActive, session.State, id)
			}
			closed, err := identities.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{RootSessionID: localTaskIdentityParent, IncludeClosed: true})
			require.NoError(t, err)
			for _, record := range closed {
				require.Equal(t, record.SessionID == "child-n" || record.SessionID == "middle", record.Closed(), record.SessionID)
			}
		})
	}
}
