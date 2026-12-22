package toolbroker

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func closeTestStore(t *testing.T) subagentbatch.BatchStore {
	t.Helper()
	store, err := subagentbatch.NewSQLiteBatchStore(nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedCloseBatch(t *testing.T, store subagentbatch.BatchStore, id, root, parent string, tasks ...subagentbatch.SubagentTaskRecord) {
	t.Helper()
	_, err := store.CreateBatch(context.Background(), &subagentbatch.SubagentBatch{
		BatchID: id, RootScopeID: root, ParentSessionID: parent, Status: subagentbatch.BatchRunning, TaskCount: len(tasks),
	}, tasks)
	require.NoError(t, err)
}

func TestResolveAgentBatchCloseTargetKeepsUnboundIdentityAndScope(t *testing.T) {
	ctx := context.Background()
	store := closeTestStore(t)
	seedCloseBatch(t, store, "batch", "parent", "parent", subagentbatch.SubagentTaskRecord{TaskID: "a", Status: subagentbatch.TaskReady})
	for _, id := range []string{"batch", "a"} {
		target, err := ResolveAgentBatchCloseTarget(ctx, store, "parent", id)
		require.NoError(t, err)
		require.NotNil(t, target)
		require.Equal(t, "batch", target.BatchID)
		require.Empty(t, target.SessionIDs)
		for _, caller := range []string{"foreign", ""} {
			foreign, err := ResolveAgentBatchCloseTarget(ctx, store, caller, id)
			require.NoError(t, err)
			require.Nil(t, foreign)
		}
	}
}

type closeLookupFailureStore struct {
	subagentbatch.BatchStore
	tasksFail bool
}

func (s closeLookupFailureStore) ListBatches(ctx context.Context, filter subagentbatch.BatchFilter) ([]subagentbatch.SubagentBatch, error) {
	if !s.tasksFail {
		return nil, errors.New("batch lookup unavailable")
	}
	return s.BatchStore.ListBatches(ctx, filter)
}

func (s closeLookupFailureStore) ListTasks(context.Context, string) ([]subagentbatch.SubagentTaskRecord, error) {
	return nil, errors.New("task lookup unavailable")
}

func TestResolveAgentBatchCloseTargetPropagatesLookupFailures(t *testing.T) {
	store := closeTestStore(t)
	seedCloseBatch(t, store, "batch", "parent", "parent")
	for _, fail := range []closeLookupFailureStore{{BatchStore: store}, {BatchStore: store, tasksFail: true}} {
		_, err := ResolveAgentBatchCloseTarget(context.Background(), fail, "parent", "batch")
		require.ErrorContains(t, err, "lookup unavailable")
	}
}

func TestExpandAgentBatchCloseSessionsIncludesNestedWorkersNotSiblings(t *testing.T) {
	store := closeTestStore(t)
	seedCloseBatch(t, store, "top", "parent", "parent",
		subagentbatch.SubagentTaskRecord{TaskID: "a", ChildSessionID: "child-a", Status: subagentbatch.TaskRunning},
		subagentbatch.SubagentTaskRecord{TaskID: "b", ChildSessionID: "child-b", Status: subagentbatch.TaskRunning})
	seedCloseBatch(t, store, "nested-a", "parent", "child-a", subagentbatch.SubagentTaskRecord{TaskID: "n", ChildSessionID: "child-n", Status: subagentbatch.TaskParked})
	seedCloseBatch(t, store, "nested-b", "parent", "child-b", subagentbatch.SubagentTaskRecord{TaskID: "other", ChildSessionID: "other-child"})
	ids, targets, err := ExpandAgentBatchCloseSessions(context.Background(), store, nil, "parent", []string{"child-a"}, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"child-a", "child-n"}, ids)
	require.Len(t, targets, 2)
	require.Equal(t, AgentBatchCloseTarget{BatchID: "top", TaskID: "a"}, targets[0])
	require.Equal(t, AgentBatchCloseTarget{BatchID: "nested-a"}, targets[1])
}

type closeCancelerSpy struct{ commands []AgentBatchCloseTarget }

func (s *closeCancelerSpy) RequestCancel(_ context.Context, batch, _ string) error {
	s.commands = append(s.commands, AgentBatchCloseTarget{BatchID: batch})
	return nil
}

func (s *closeCancelerSpy) RequestTaskCancel(_ context.Context, batch, task, _ string) error {
	s.commands = append(s.commands, AgentBatchCloseTarget{BatchID: batch, TaskID: task})
	return nil
}

func (s *closeCancelerSpy) Cancel(context.Context, string, string) error {
	return errors.New("model tool must not invoke owner/admin cancellation")
}

func (s *closeCancelerSpy) CancelTask(context.Context, string, string, string) error {
	return errors.New("model tool must not invoke owner/admin task cancellation")
}

func TestRequestAgentBatchCloseUsesTaskLocalCommand(t *testing.T) {
	spy := &closeCancelerSpy{}
	targets := []AgentBatchCloseTarget{{BatchID: "batch", TaskID: "a"}, {BatchID: "nested"}}
	require.NoError(t, RequestAgentBatchClose(context.Background(), spy, targets))
	require.Equal(t, targets, spy.commands)
}

func TestAgentBatchCloseReceiptUsesWholeBatchAndPreservesTaskOutcome(t *testing.T) {
	ctx := context.Background()
	store := closeTestStore(t)
	seedCloseBatch(t, store, "batch", "parent", "parent",
		subagentbatch.SubagentTaskRecord{TaskID: "done", Status: subagentbatch.TaskSucceeded},
		subagentbatch.SubagentTaskRecord{TaskID: "live", Status: subagentbatch.TaskRunning})
	now := subagentbatch.Now()
	_, err := store.UpdateBatch(ctx, "batch", 1, func(batch *subagentbatch.SubagentBatch) { batch.CancelRequestedAt = &now })
	require.NoError(t, err)
	primary := &AgentBatchCloseTarget{BatchID: "batch"}
	result := &AgentStatusResult{ID: "batch", Status: "stopped"}
	require.NoError(t, ApplyAgentBatchCloseReceipt(ctx, store, []AgentBatchCloseTarget{*primary}, primary, result))
	require.Equal(t, "running", result.Status, "first completed child is not the batch outcome")
	require.Equal(t, "running", result.BatchStatus)
	require.Equal(t, "wait_for_durable_terminal", result.NextAction)
	require.Equal(t, now.Format("2006-01-02T15:04:05.999999999Z07:00"), result.CloseTargets[0].CancelRequestedAt)
	primary.TaskID = "done"
	done := &AgentStatusResult{ID: "done"}
	require.NoError(t, ApplyAgentBatchCloseReceipt(ctx, store, []AgentBatchCloseTarget{*primary}, primary, done))
	require.Equal(t, "stopped", done.Status)
	require.Empty(t, done.NextAction)
}

func TestExpandAgentBatchCloseSessionsClosingRootIncludesUnboundTasks(t *testing.T) {
	store := closeTestStore(t)
	seedCloseBatch(t, store, "root-owned", "parent", "parent", subagentbatch.SubagentTaskRecord{TaskID: "unbound", Status: subagentbatch.TaskReady})
	ids, targets, err := ExpandAgentBatchCloseSessions(context.Background(), store, nil, "parent", []string{"parent"}, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"parent"}, ids)
	require.Equal(t, []AgentBatchCloseTarget{{BatchID: "root-owned"}}, targets)
}

func TestExpandAgentBatchCloseSessionsFindsDescendantBindingWithoutClosingAncestors(t *testing.T) {
	store := closeTestStore(t)
	seedCloseBatch(t, store, "top", "parent", "parent", subagentbatch.SubagentTaskRecord{TaskID: "a", ChildSessionID: "child-a"})
	seedCloseBatch(t, store, "nested", "child-a", "child-a",
		subagentbatch.SubagentTaskRecord{TaskID: "n", ChildSessionID: "child-n"},
		subagentbatch.SubagentTaskRecord{TaskID: "sibling", ChildSessionID: "child-sibling"})
	seedCloseBatch(t, store, "owned-by-n", "child-n", "child-n", subagentbatch.SubagentTaskRecord{TaskID: "unbound", Status: subagentbatch.TaskReady})
	seedCloseBatch(t, store, "foreign", "other-root", "child-n", subagentbatch.SubagentTaskRecord{TaskID: "other", ChildSessionID: "foreign-child"})
	ids, targets, err := ExpandAgentBatchCloseSessions(context.Background(), store, nil, "parent", []string{"child-n"}, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"child-n"}, ids)
	require.ElementsMatch(t, []AgentBatchCloseTarget{{BatchID: "nested", TaskID: "n"}, {BatchID: "owned-by-n"}}, targets)
}

func closeTestRegistry(t *testing.T, records ...agentcontrol.AgentRecord) agentcontrol.AgentRegistryStore {
	t.Helper()
	store, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: filepath.Join(t.TempDir(), "agents.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	for _, record := range records {
		_, err := store.UpsertAgentControlAgent(context.Background(), record)
		require.NoError(t, err)
	}
	return store
}

func TestExpandAgentBatchCloseSessionsRegistryGraphKeepsSearchOwnersAndForeignRoots(t *testing.T) {
	ctx := context.Background()
	registry := closeTestRegistry(t,
		agentcontrol.AgentRecord{AgentID: "parent", SessionID: "parent", RootSessionID: "parent", AgentPath: "/root"},
		agentcontrol.AgentRecord{AgentID: "plain", SessionID: "plain", RootSessionID: "parent", ParentSessionID: "parent", AgentPath: "/root/plain"},
		agentcontrol.AgentRecord{AgentID: "child", SessionID: "child", RootSessionID: "parent", ParentSessionID: "plain", AgentPath: "/root/plain/child"},
		// Legacy identities can omit ParentSessionID; even a closed container
		// can own durable work that still needs a cancellation command.
		agentcontrol.AgentRecord{AgentID: "legacy", SessionID: "legacy", RootSessionID: "parent", AgentPath: "/root/plain/child/legacy", Status: agentcontrol.AgentStatusClosed},
		agentcontrol.AgentRecord{AgentID: "sibling", SessionID: "sibling", RootSessionID: "parent", ParentSessionID: "plain", AgentPath: "/root/plain/child-2"},
		agentcontrol.AgentRecord{AgentID: "foreign", SessionID: "foreign", RootSessionID: "other-root", ParentSessionID: "child", AgentPath: "/root/plain/child/foreign"},
	)
	store := closeTestStore(t)
	seedCloseBatch(t, store, "nested", "plain", "plain",
		subagentbatch.SubagentTaskRecord{TaskID: "a", ChildSessionID: "child"},
		subagentbatch.SubagentTaskRecord{TaskID: "b", ChildSessionID: "sibling"})
	seedCloseBatch(t, store, "legacy-owned", "legacy", "legacy", subagentbatch.SubagentTaskRecord{TaskID: "unbound", Status: subagentbatch.TaskReady})
	seedCloseBatch(t, store, "foreign-owned", "other-root", "foreign", subagentbatch.SubagentTaskRecord{TaskID: "other"})
	seedCloseBatch(t, store, "foreign-scope", "other-root", "legacy", subagentbatch.SubagentTaskRecord{TaskID: "other"})

	ids, targets, err := ExpandAgentBatchCloseSessions(ctx, store, registry, "parent", []string{"child"}, nil)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"child", "legacy"}, ids)
	require.ElementsMatch(t, []AgentBatchCloseTarget{{BatchID: "nested", TaskID: "a"}, {BatchID: "legacy-owned"}}, targets)
}

func TestCloseScopedAgentSessionIdentitiesUsesResolvedSessionsAndKeepsScope(t *testing.T) {
	ctx := context.Background()
	registry := closeTestRegistry(t,
		agentcontrol.AgentRecord{AgentID: "parent", SessionID: "parent", RootSessionID: "parent", AgentPath: "/root"},
		agentcontrol.AgentRecord{AgentID: "child-agent", SessionID: "child", RootSessionID: "parent", ParentSessionID: "parent", AgentPath: "/root/child"},
		agentcontrol.AgentRecord{AgentID: "nested", SessionID: "nested", RootSessionID: "parent", ParentSessionID: "child", AgentPath: "/root/child/nested"},
		agentcontrol.AgentRecord{AgentID: "sibling", SessionID: "sibling", RootSessionID: "parent", ParentSessionID: "parent", AgentPath: "/root/child-2"},
		agentcontrol.AgentRecord{AgentID: "foreign", SessionID: "foreign", RootSessionID: "other-root", AgentPath: "/root/child"},
	)
	for i := 0; i < 2; i++ {
		require.NoError(t, CloseScopedAgentSessionIdentities(ctx, registry, "parent", []string{"child", "nested", "unknown", "foreign"}))
	}
	records, err := registry.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{IncludeClosed: true})
	require.NoError(t, err)
	require.Len(t, records, 5)
	for _, record := range records {
		require.Equal(t, record.SessionID == "child" || record.SessionID == "nested", record.Closed(), record.SessionID)
	}
}

type closeRegistryFailureStore struct {
	agentcontrol.AgentRegistryStore
	listErr  error
	closeErr error
}

func (s closeRegistryFailureStore) ListAgentControlAgents(ctx context.Context, filter agentcontrol.AgentFilter) ([]agentcontrol.AgentRecord, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.AgentRegistryStore.ListAgentControlAgents(ctx, filter)
}

func (s closeRegistryFailureStore) CloseAgentControlAgentSubtree(context.Context, string, string, time.Time) (int64, error) {
	return 0, s.closeErr
}

func TestCloseAgentHelpersPropagateRegistryFailures(t *testing.T) {
	ctx := context.Background()
	registry := closeTestRegistry(t, agentcontrol.AgentRecord{
		AgentID: "child", SessionID: "child", RootSessionID: "parent", AgentPath: "/root/child",
	})
	unavailable := errors.New("registry unavailable")
	listFailure := closeRegistryFailureStore{AgentRegistryStore: registry, listErr: unavailable}
	require.ErrorIs(t, CloseScopedAgentSessionIdentities(ctx, listFailure, "parent", []string{"child"}), unavailable)
	_, _, err := ExpandAgentBatchCloseSessions(ctx, closeTestStore(t), listFailure, "parent", []string{"child"}, nil)
	require.ErrorIs(t, err, unavailable)

	closeFailure := closeRegistryFailureStore{AgentRegistryStore: registry, closeErr: unavailable}
	require.ErrorIs(t, CloseScopedAgentSessionIdentities(ctx, closeFailure, "parent", []string{"child"}), unavailable)
	records, err := registry.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{RootSessionID: "parent", IncludeClosed: true})
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.False(t, records[0].Closed())
}
