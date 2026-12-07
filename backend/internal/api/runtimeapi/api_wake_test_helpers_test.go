package runtimeapi

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// newAPIWakeTestHandler wires a supervision store into a handler. The third
// return value is retained only so older fixtures can keep a three-value
// assignment; it carries no scheduler anymore.
func newAPIWakeTestHandler(t *testing.T, name string) (*Handler, *supervision.SQLiteSupervisionStore, any) {
	t.Helper()
	handler, store := newAPISupervisionBudgetTestHandler(t, name)
	return handler, store, nil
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
	_, err = supervision.ProjectLifecycle(context.Background(), store, supervision.LifecycleProjection{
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
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetSupervisionStore(store)
	t.Cleanup(handler.CloseSupervisionRuntime)
	return handler, store
}
