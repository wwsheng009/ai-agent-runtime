package team

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

func openTeamRunPolicyStore(t *testing.T, path string) *SQLiteStore {
	t.Helper()
	store, err := NewSQLiteStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.ensure())
	return store
}

func requireStoredTaskPolicies(t *testing.T, store *SQLiteStore, teamID string, want map[string]bool) {
	t.Helper()
	ctx := context.Background()
	for id, bestEffort := range want {
		task, err := store.GetTask(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, task, "missing Team task %s", id)
		require.Equal(t, bestEffort, task.BestEffort, "Team task %s", task.Title)
	}

	records, err := store.ListAgentControlTaskRecords(ctx, agentcontrol.TaskFilter{TeamID: teamID})
	require.NoError(t, err)
	got := make(map[string]bool, len(records))
	for _, record := range records {
		got[record.ID] = record.BestEffort
	}
	require.Equal(t, want, got, "AgentControl task policies")
}

func TestSQLiteStoreBestEffortMigrationV42ToV43(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "team.db")
	store := openTeamRunPolicyStore(t, path)
	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	id, err := store.CreateTask(ctx, Task{TeamID: teamID, Title: "legacy"})
	require.NoError(t, err)

	// init owns the migration list. Undo only v43 on a populated store rather
	// than duplicating the v42 schema or running a copy of the migration SQL.
	_, err = store.db.ExecContext(ctx, `
		ALTER TABLE agent_control_task_records DROP COLUMN best_effort;
		DELETE FROM schema_migrations WHERE version = 43;
	`)
	require.NoError(t, err)
	require.False(t, sqliteColumnExists(t, store.db, "agent_control_task_records", "best_effort"))
	const policyVersion = `SELECT MAX(version) FROM schema_migrations WHERE version <= 43`
	var version int
	require.NoError(t, store.db.QueryRowContext(ctx, policyVersion).Scan(&version))
	require.Equal(t, 42, version)
	require.NoError(t, store.Close())

	reopened := openTeamRunPolicyStore(t, path)
	require.NoError(t, reopened.db.QueryRowContext(ctx, policyVersion).Scan(&version))
	require.Equal(t, 43, version)
	requireStoredTaskPolicies(t, reopened, teamID, map[string]bool{id: false})
}

func TestTeamRunBestEffortPolicyFrozenAcrossReopen(t *testing.T) {
	ctx := context.Background()
	var workflow TeamWorkflowConfig
	require.NoError(t, json.Unmarshal(validTeamWorkflowConfig(), &workflow))
	workflow.Phases[1].TaskTemplates[0].Required = false // build
	raw, err := json.Marshal(workflow)
	require.NoError(t, err)
	f := newConfiguredGateRunFixture(t, raw, teamRunPlanRuntimeConfig())

	// The Plan fixture is in-memory. Snapshot its committed Start projection
	// without reconstructing any task rows through the ordinary create path.
	path := filepath.Join(t.TempDir(), "team.db")
	_, err = f.store.db.ExecContext(ctx, `VACUUM INTO ?`, path)
	require.NoError(t, err)
	require.NoError(t, f.store.Close())
	store := openTeamRunPolicyStore(t, path)
	want := map[string]bool{f.scope.ID: false, f.build.ID: true, f.review.ID: false}
	requireStoredTaskPolicies(t, store, f.teamID, want)

	id, err := store.CreateTask(ctx, Task{TeamID: f.teamID, Title: "ordinary", BestEffort: true})
	require.NoError(t, err)
	want[id] = false
	for _, task := range []Task{f.scope, f.build} {
		task.BestEffort = !want[task.ID]
		task.Summary = "edited"
		require.NoError(t, store.UpdateTask(ctx, task))
		updated, err := store.GetTask(ctx, task.ID)
		require.NoError(t, err)
		require.NotNil(t, updated)
		require.Equal(t, task.Summary, updated.Summary)
	}
	require.NoError(t, store.Close())
	requireStoredTaskPolicies(t, openTeamRunPolicyStore(t, path), f.teamID, want)
}
