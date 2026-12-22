package runtimeapi

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

// F6（API 宿主对等能力）：close 目标解析必须把 subagent_spawn_batch 批次 id 展开为
// 该批次全部子会话，未知 id 不被当作批次。
func TestSessionAgentControllerResolveCloseTargetsFromBatch(t *testing.T) {
	handler, _ := newAPISupervisionBudgetTestHandler(t, "api-close-batch-targets")
	store := newAPISupervisionBatchStore(t)
	handler.SetSubagentBatchStore(store)
	runningAPIBatch(t, store, "batch_api_close", "sess_close_parent")
	controller := &sessionAgentController{handler: handler}

	ctx := toolctx.WithSessionID(context.Background(), "sess_close_parent")
	targetSessionID, closeIDs, ok, err := controller.resolveCloseTargetsFromBatch(ctx, "batch_api_close")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "child_session_1", targetSessionID)
	require.Equal(t, []string{"child_session_1"}, closeIDs)

	_, _, ok, err = controller.resolveCloseTargetsFromBatch(ctx, "batch_missing")
	require.NoError(t, err)
	require.False(t, ok)
}

// A successful close means a durable request was accepted, not that a worker
// already stopped. This also covers tasks with no child container to close.
func TestSessionAgentControllerCloseDurableTargetsReportsIntent(t *testing.T) {
	for _, kind := range []string{"task", "batch", "child"} {
		t.Run(kind, func(t *testing.T) {
			controller, batchID := newAPITaskIdentityFixture(t, kind == "child")
			ctx := toolctx.WithSessionID(context.Background(), apiTaskIdentityParent)
			target := "t1"
			if kind == "batch" {
				target = batchID
			} else if kind == "child" {
				target = "child-live-1"
			}
			receipt, err := controller.Close(ctx, target)
			require.NoError(t, err)
			require.True(t, receipt.Accepted)
			require.True(t, receipt.Queued)
			require.False(t, receipt.Exists, "acceptance must not claim a runtime observation")
			require.Equal(t, "signal_queued", receipt.Status)
			require.Contains(t, receipt.NextAction, "scheduler cancellation request accepted")
			require.Contains(t, receipt.NextAction, "subagent_wait")
			require.Empty(t, receipt.CloseTargets)
			require.Empty(t, receipt.SignalTargets, "allocated identity is not a materialized mailbox recipient")
			require.Empty(t, receipt.ExecutionStatus)
			require.Empty(t, receipt.BatchStatus)
			require.Zero(t, receipt.ClosedCount)
			store := controller.handler.peekSubagentBatchStore()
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

func TestSessionAgentControllerCloseRejectsForeignAndMissingCaller(t *testing.T) {
	controller, batchID := newAPITaskIdentityFixture(t, true)
	for _, caller := range []string{"foreign-parent", ""} {
		ctx := toolctx.WithSessionID(context.Background(), caller)
		for _, target := range []string{batchID, "t1", "child-live-1"} {
			_, err := controller.Close(ctx, target)
			require.Error(t, err)
		}
	}
	store := controller.handler.peekSubagentBatchStore()
	batch, err := store.GetBatch(context.Background(), batchID)
	require.NoError(t, err)
	require.Nil(t, batch.CancelRequestedAt)
	requests, err := store.(subagentbatch.TaskCancellationStore).ListTaskCancellationRequests(context.Background(), batchID)
	require.NoError(t, err)
	require.Empty(t, requests)
}

func TestSessionAgentControllerCloseQueuedBatchWithoutChild(t *testing.T) {
	controller, _ := newAPITaskIdentityFixture(t, false)
	ctx := toolctx.WithSessionID(context.Background(), apiTaskIdentityParent)
	_, err := controller.handler.peekSubagentBatchStore().CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID: "queued-close", ParentSessionID: apiTaskIdentityParent, TaskCount: 1,
		Status: subagentbatch.BatchQueued,
	}, []subagentbatch.SubagentTaskRecord{{TaskID: "queued", Status: subagentbatch.TaskReady}})
	require.NoError(t, err)
	receipt, err := controller.Close(ctx, "queued-close")
	require.NoError(t, err)
	require.True(t, receipt.Accepted)
	require.True(t, receipt.Queued)
	require.False(t, receipt.Exists)
	require.Empty(t, receipt.ExecutionStatus)
	require.Empty(t, receipt.BatchStatus)
	require.Equal(t, "signal_queued", receipt.Status)
	require.Zero(t, receipt.ClosedCount)
	require.Contains(t, receipt.NextAction, "subagent_wait")
	batch, err := controller.handler.peekSubagentBatchStore().GetBatch(ctx, "queued-close")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.BatchQueued, batch.Status)
	require.NotNil(t, batch.CancelRequestedAt)
	require.Empty(t, batch.OwnerID)
	require.Empty(t, batch.FencingToken)
	require.Nil(t, batch.FinishedAt)
	task, err := controller.handler.peekSubagentBatchStore().GetTask(ctx, "queued-close", "queued")
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TaskReady, task.Status)
	require.Empty(t, task.ResultSummary, "scheduler must produce the eventual terminal")
}

func TestSessionAgentControllerCloseMixedDescendantKeepsAncestorsAndSiblings(t *testing.T) {
	for _, target := range []string{"/root/plain/child-n", "child-n", "nested-task"} {
		t.Run(target, func(t *testing.T) {
			f := newAPIMailboxSignalFixture(t)
			controller := f.controller
			ctx := context.Background()
			controller.handler.SetSubagentBatchStore(newAPISupervisionBatchStore(t))
			identities, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{Path: filepath.Join(t.TempDir(), "agents.db")})
			require.NoError(t, err)
			t.Cleanup(func() { _ = identities.Close() })
			// Keep lifecycle reconciliation offline: this test observes only
			// the tool's transport, not a concurrently running recipient.
			controller.handler.agentControlAgentStore = identities
			for _, node := range []struct{ id, parent, path string }{
				{apiTaskIdentityParent, "", "/root"},
				{"observer", apiTaskIdentityParent, "/root/observer"},
				{"plain", apiTaskIdentityParent, "/root/plain"},
				{"child-n", "plain", "/root/plain/child-n"},
				{"middle", "child-n", "/root/plain/child-n/middle"},
				{"sibling", "plain", "/root/plain/sibling"},
			} {
				f.addSession(t, node.id, node.parent, node.path, apiTaskIdentityParent)
				_, err := identities.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
					AgentID: node.id, RootSessionID: apiTaskIdentityParent, SessionID: node.id,
					ParentSessionID: node.parent, AgentPath: node.path,
				})
				require.NoError(t, err)
			}
			store := controller.handler.peekSubagentBatchStore()
			seed := func(id, scope, owner string, tasks ...subagentbatch.SubagentTaskRecord) {
				_, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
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
			beforeSessions, err := f.storage.List(ctx, "signal-user")
			require.NoError(t, err)
			beforeRecords, err := identities.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{IncludeClosed: true})
			require.NoError(t, err)
			beforeTasks := make(map[string][]subagentbatch.SubagentTaskRecord)
			for _, id := range []string{"nested", "deep", "foreign"} {
				beforeTasks[id], err = store.ListTasks(ctx, id)
				require.NoError(t, err)
			}
			caller := "observer"
			if target == "nested-task" {
				caller = "plain"
			}
			receipt, err := controller.Close(toolctx.WithSessionID(ctx, caller), target)
			require.NoError(t, err)
			require.True(t, receipt.Accepted)
			require.Equal(t, "signal_queued", receipt.Status)
			require.ElementsMatch(t, []string{"child-n", "middle"}, receipt.SignalTargets)
			require.Empty(t, receipt.ClosedSessionIDs)
			require.Zero(t, receipt.ClosedCount)
			require.Empty(t, receipt.ExecutionStatus)
			require.Empty(t, receipt.CloseTargets)
			require.Contains(t, receipt.NextAction, "subagent_wait")
			for _, id := range receipt.SignalTargets {
				mail, err := f.store.ListAgentControlMailbox(ctx, id, 0, 10)
				require.NoError(t, err)
				require.Len(t, mail, 1)
				require.Equal(t, caller, mail[0].FromAgent)
				require.Equal(t, toolbroker.AgentMailboxSignalClose, mail[0].Metadata["signal"])
			}
			requests, err := store.(subagentbatch.TaskCancellationStore).ListTaskCancellationRequests(ctx, "nested")
			require.NoError(t, err)
			require.Len(t, requests, 1)
			require.Equal(t, "nested-task", requests[0].TaskID)
			for _, id := range []string{"nested", "foreign"} {
				batch, err := store.GetBatch(ctx, id)
				require.NoError(t, err)
				require.Nil(t, batch.CancelRequestedAt)
			}
			deep, err := store.GetBatch(ctx, "deep")
			require.NoError(t, err)
			require.NotNil(t, deep.CancelRequestedAt)
			for _, before := range beforeSessions {
				session, err := f.storage.Load(ctx, before.ID)
				require.NoError(t, err)
				require.Equal(t, before, session, before.ID)
			}
			for id, before := range beforeTasks {
				tasks, err := store.ListTasks(ctx, id)
				require.NoError(t, err)
				require.Equal(t, before, tasks, "only the scheduler may settle execution")
			}
			records, err := identities.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{IncludeClosed: true})
			require.NoError(t, err)
			require.Equal(t, beforeRecords, records)
			require.Zero(t, f.store.stateReads.Load())
			require.Zero(t, f.store.stateWrites.Load())
		})
	}
}
