package runtimeapi

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

func createAPICompletionRun(t *testing.T, store supervision.ExecutionRunStore, id, turn string, attempt int, token int64) {
	t.Helper()
	created, err := store.CreateExecutionRun(context.Background(), supervision.ExecutionRun{
		RunID: id, SessionID: "child", ParentSessionID: "parent", RootSessionID: "parent",
		TurnID: turn, Attempt: attempt, FencingToken: token, Status: supervision.RunStatusRunning,
		StartedAt: time.Now().UTC(), CreatedAt: time.Now().UTC(),
	})
	require.NoError(t, err)
	require.True(t, created)
}

func TestAPIChildCompletionRunLateEventDoesNotSettleNewRun(t *testing.T) {
	ctx := context.Background()
	h, store := newAPISupervisionBudgetTestHandler(t, "api-completion-run-late")
	createAPICompletionRun(t, store, "old-run", "old-turn", 1, 11)
	createAPICompletionRun(t, store, "new-run", "new-turn", 2, 22)
	controller := &sessionAgentController{handler: h}
	require.NoError(t, controller.completeSupervisedRun(ctx, "parent", "child", "idle", chat.EventSessionEnd, map[string]interface{}{
		"execution_run_id": "old-run", "execution_attempt": 1, "execution_fencing_token": 11, "origin_turn_id": "old-turn",
	}))
	// Old terminal replay has no run id: a parent-turn match still targets the
	// old terminal row, never the latest active run.
	require.NoError(t, controller.completeSupervisedRun(ctx, "parent", "child", "idle", chat.EventSessionEnd, map[string]interface{}{
		"origin_turn_id": "old-turn",
	}))
	require.Error(t, controller.completeSupervisedRun(ctx, "parent", "child", "idle", chat.EventSessionEnd), "ambiguous legacy must fail closed")
	old, err := store.GetExecutionRun(ctx, "old-run")
	require.NoError(t, err)
	require.Equal(t, supervision.RunStatusSucceeded, old.Status)
	newRun, err := store.GetExecutionRun(ctx, "new-run")
	require.NoError(t, err)
	require.True(t, newRun.Active())
	outbox, err := store.ListUndeliveredOutbox(ctx, 10)
	require.NoError(t, err)
	require.Len(t, outbox, 1)
	require.Equal(t, "old-run", outbox[0].RunID)
}

func TestAPIChildCompletionRunIdentityValidation(t *testing.T) {
	ctx := context.Background()
	_, store := newAPISupervisionBudgetTestHandler(t, "api-completion-run-validation")
	createAPICompletionRun(t, store, "old-run", "same-turn", 1, 11)
	createAPICompletionRun(t, store, "new-run", "same-turn", 2, 22)
	for _, test := range []struct {
		name    string
		parent  string
		child   string
		payload map[string]interface{}
	}{
		{"wrong-attempt", "parent", "child", map[string]interface{}{"execution_run_id": "old-run", "execution_attempt": 2}},
		{"wrong-token", "parent", "child", map[string]interface{}{"execution_run_id": "old-run", "execution_fencing_token": 22}},
		{"conflicting-tokens", "parent", "child", map[string]interface{}{"execution_run_id": "old-run", "execution_fencing_token": 11, "fencing_token": 22}},
		{"wrong-turn", "parent", "child", map[string]interface{}{"execution_run_id": "old-run", "origin_turn_id": "other-turn"}},
		{"wrong-parent", "other-parent", "child", map[string]interface{}{"execution_run_id": "old-run"}},
		{"wrong-child", "parent", "other-child", map[string]interface{}{"execution_run_id": "old-run"}},
		{"invalid-attempt", "parent", "child", map[string]interface{}{"execution_run_id": "old-run", "execution_attempt": 1.5}},
		{"invalid-token", "parent", "child", map[string]interface{}{"execution_run_id": "old-run", "execution_fencing_token": 0}},
		{"invalid-run-id", "parent", "child", map[string]interface{}{"execution_run_id": ""}},
		{"generation-without-turn", "parent", "child", map[string]interface{}{"execution_generation": 2}},
		{"ambiguous-parent-turn", "parent", "child", map[string]interface{}{"origin_turn_id": "same-turn"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			run, err := resolveAPIChildCompletionRun(ctx, store, test.parent, test.child, test.payload)
			require.Error(t, err)
			require.Nil(t, run)
		})
	}
	// Attempt/fencing hints may disambiguate a parent turn, but never override a
	// conflicting exact run id or container binding.
	run, err := resolveAPIChildCompletionRun(ctx, store, "parent", "child", map[string]interface{}{
		"origin_turn_id": "same-turn", "execution_attempt": 1, "fencing_token": 11,
	})
	require.NoError(t, err)
	require.Equal(t, "old-run", run.RunID)
}

func TestAPIChildCompletionRunLegacyUniqueUntaggedOnly(t *testing.T) {
	ctx := context.Background()
	_, store := newAPISupervisionBudgetTestHandler(t, "api-completion-run-legacy")
	createAPICompletionRun(t, store, "legacy-run", "", 1, 11)
	for _, payload := range []map[string]interface{}{nil, {"origin_turn_id": "old-turn"}} {
		run, err := resolveAPIChildCompletionRun(ctx, store, "parent", "child", payload)
		require.NoError(t, err)
		require.Equal(t, "legacy-run", run.RunID)
	}
	createAPICompletionRun(t, store, "tagged-run", "new-turn", 1, 11)
	run, err := resolveAPIChildCompletionRun(ctx, store, "parent", "child", map[string]interface{}{"origin_turn_id": "new-turn"})
	require.Error(t, err, "an untagged old run makes parent-turn attribution ambiguous")
	require.Nil(t, run)
}
