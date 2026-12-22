package toolbroker

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestTeamRunStatusReadOnlyAvailableInsideActiveRun(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-status-active.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	run, err := store.CreateTeamRunDraft(ctx, team.TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		Goal:           "active run status probe",
		Config:         json.RawMessage(`{}`),
		IdempotencyKey: "active-status-draft",
	})
	require.NoError(t, err)
	require.NotNil(t, run)

	activeCtx := team.WithProductIdentity(ctx, team.ProductIdentity{OwnerID: "owner-a", WorkspaceID: "workspace-a"})
	activeCtx = team.WithRunMeta(activeCtx, &team.RunMeta{Team: &team.TeamRunMeta{TeamID: "teamrun_" + run.ID}})

	broker := &Broker{TeamStore: store}

	names := make([]string, 0)
	for _, def := range broker.DefinitionsForContext(activeCtx) {
		names = append(names, def.Name)
	}
	assert.Contains(t, names, ToolTeamRunStatus)
	assert.NotContains(t, names, ToolTeamRunCreate)
	assert.NotContains(t, names, ToolTeamRunStart)

	result, _, err := broker.ExecuteToolCall(activeCtx, "session-1", types.ToolCall{
		ID:   "call-1",
		Name: ToolTeamRunStatus,
		Args: map[string]interface{}{"run_id": run.ID},
	})
	require.NoError(t, err)
	status, ok := result.(teamRunStatusToolResult)
	require.True(t, ok, "result type = %T", result)
	assert.Equal(t, run.ID, status.Run.ID)

	// Control-plane mutations stay blocked inside an active Run.
	_, _, startErr := broker.ExecuteToolCall(activeCtx, "session-1", types.ToolCall{
		ID:   "call-2",
		Name: ToolTeamRunStart,
		Args: map[string]interface{}{"run_id": run.ID, "expected_version": int64(1)},
	})
	require.Error(t, startErr)
	assert.Contains(t, startErr.Error(), "unavailable inside an active Team Run")
}

func TestTeamRunStatusAndWaitReadSameSummaryOutsidePage(t *testing.T) {
	ctx := t.Context()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	draft, err := store.CreateTeamRunDraft(ctx, team.TeamRunCreateRequest{
		OwnerID: "owner", WorkspaceID: "ws", Goal: "verify", IdempotencyKey: "draft",
		Config: json.RawMessage(`{
			"members":[{"id":"worker","session_id":"session-1"}],
			"tasks":[{"id":"work","title":"Work","assignee":"worker"}]
		}`),
	})
	require.NoError(t, err)
	run, err := store.StartTeamRun(ctx, team.TeamRunStartRequest{
		OwnerID: draft.OwnerID, WorkspaceID: draft.WorkspaceID, RunID: draft.ID,
		ExpectedVersion: draft.Version, IdempotencyKey: "start",
	})
	require.NoError(t, err)
	require.NoError(t, store.UpdateTeamStatus(ctx, run.ID, team.TeamStatusCanceled))
	b := &Broker{TeamStore: store}
	identity := team.ProductIdentity{OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID}
	add := func(kind string, payload map[string]any) int64 {
		t.Helper()
		seq, err := store.AppendTeamEvent(ctx, team.TeamEvent{TeamID: run.ID, Type: kind, Payload: payload})
		require.NoError(t, err)
		return seq
	}
	check := func(cursor int64, state, text string, textSeq int64) {
		t.Helper()
		result, meta, err := b.executeTeamRunStatus(ctx, map[string]any{"run_id": run.ID, "after_seq": cursor}, identity, store)
		require.NoError(t, err)
		status := result.(teamRunStatusToolResult)
		assert.Empty(t, status.Events)
		assert.Equal(t, cursor, status.NextCursor)
		assert.Equal(t, state, status.Run.SummaryState)
		assert.Equal(t, state, meta["summary_state"])
		assert.Equal(t, text, status.LatestSummary)
		assert.Equal(t, textSeq, status.LatestSummarySeq)
		wait, err := b.readWaitTeamSnapshot(ctx, run.ID, WaitTeamArgs{AfterSeq: cursor})
		require.NoError(t, err)
		assert.Equal(t, cursor, wait.NextCursor)
		assert.Equal(t, state, wait.SummaryState)
		assert.Equal(t, text, wait.Summary)
		assert.Equal(t, text != "", wait.SummaryReady)
	}
	// The Team was canceled by task outcomes, without a product cancellation.
	seq := add("team.summary", map[string]any{"summary": "  "})
	require.NoError(t, store.SyncTeamRunTerminalState(ctx, run.ID))
	check(seq, team.TeamRunSummaryPending, "", 0)
	seq = add("team.summary.failed", map[string]any{"summary": "diagnostic"})
	check(seq, team.TeamRunSummaryFailed, "", 0)
	seq = add("team.summary", map[string]any{"summary": "fallback", "error_type": "prompt_preflight"})
	check(seq, team.TeamRunSummaryFailed, "fallback", seq)
	seq = add("team.summary", map[string]any{"summary": "verified"})
	high := add("team.summary.generated", map[string]any{"summary": "not a final event"})
	require.NoError(t, store.SyncTeamRunTerminalState(ctx, run.ID))
	check(high, team.TeamRunSummaryReady, "verified", seq)
	current, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
	require.NoError(t, err)
	assert.Equal(t, team.TeamRunSummaryReady, current.SummaryState)
}
