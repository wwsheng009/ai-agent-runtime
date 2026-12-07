package runtimeapi

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

func projectAPIWakeTestLifecycle(t *testing.T, handler *Handler, store supervision.Store, scheduler *supervision.WakeScheduler, root, parent, subject string) {
	t.Helper()
	_, err := supervision.ProjectLifecycle(context.Background(), store, scheduler, supervision.LifecycleProjection{
		RootScopeID:           root,
		TargetParentSessionID: parent,
		SubjectKind:           supervision.SubjectAgentRun,
		SubjectID:             subject,
		EventType:             supervision.WakeReasonLifecycleFailed,
		Severity:              supervision.SeverityCritical,
		SupervisionState:      supervision.SupervisionTerminated,
		Reason:                "durable recovery fixture",
	})
	require.NoError(t, err)
}

func newAPIWakeTestHandler(t *testing.T, name string) (*Handler, *supervision.SQLiteSupervisionStore, *supervision.WakeScheduler) {
	t.Helper()
	return newAPIWakeTestHandlerWithConfig(t, name, supervision.WakeSchedulerConfig{})
}

func newAPISupervisionManualAuditFixture(t *testing.T, name string) (*Handler, *supervision.SQLiteSupervisionStore) {
	t.Helper()
	handler, store := newAPISupervisionBudgetTestHandler(t, name)
	_, err := store.CreateExecutionRun(context.Background(), supervision.ExecutionRun{
		RunID:     "child-1",
		Kind:      supervision.RunKindAgentRun,
		Workflow:  supervision.RunWorkflowSpawnAgent,
		SessionID: "child-1",
		AgentID:   "child-1",
		Status:    supervision.RunStatusRunning,
		OwnerID:   "root-session",
		StartedAt: time.Now().UTC(),
	})
	require.NoError(t, err)
	_, err = supervision.ProjectLifecycle(context.Background(), store, handler.getSupervisionWakeScheduler(), supervision.LifecycleProjection{
		RootScopeID:           "root-session",
		TargetParentSessionID: "root-session",
		SubjectKind:           supervision.SubjectAgentRun,
		SubjectID:             "child-1",
		EventType:             "exception",
		Severity:              supervision.SeverityCritical,
		SupervisionState:      supervision.SupervisionBlocked,
	})
	require.NoError(t, err)
	return handler, store
}
func newAPISupervisionBudgetTestHandler(t *testing.T, name string) (*Handler, *supervision.SQLiteSupervisionStore) {
	t.Helper()
	store, err := supervision.NewSQLiteSupervisionStore(&supervision.StoreConfig{
		DSN: "file:" + name + "?mode=memory&cache=shared",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	scheduler := supervision.NewWakeScheduler(store, supervision.WakeSchedulerConfig{
		BudgetMode: supervision.WakeBudgetModeDurable,
	})
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetSupervisionStore(store)
	handler.SetSupervisionWakeScheduler(scheduler)
	t.Cleanup(handler.CloseSupervisionRuntime)
	return handler, store
}

func newAPIWakeTestHandlerWithConfig(t *testing.T, name string, schedulerConfig supervision.WakeSchedulerConfig) (*Handler, *supervision.SQLiteSupervisionStore, *supervision.WakeScheduler) {
	t.Helper()
	store, err := supervision.NewSQLiteSupervisionStore(&supervision.StoreConfig{
		DSN: "file:" + name + "?mode=memory&cache=shared",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	scheduler := supervision.NewWakeScheduler(store, schedulerConfig)

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetSupervisionStore(store)
	handler.SetSupervisionWakeScheduler(scheduler)
	t.Cleanup(handler.CloseSupervisionRuntime)
	return handler, store, scheduler
}
