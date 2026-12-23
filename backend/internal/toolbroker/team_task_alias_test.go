package toolbroker

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func TestLoadScopedTaskResolvesPlanTaskAliasOnlyToCurrentTask(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-task-alias.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	teamID, err := store.CreateRun(ctx, team.RunRecord{})
	require.NoError(t, err)
	currentTaskID, err := store.CreateTask(ctx, team.Task{
		TeamID: teamID,
		Title:  "lead-conclusion",
		Goal:   "Integrate member findings",
		Status: team.TaskStatusRunning,
	})
	require.NoError(t, err)
	otherTaskID, err := store.CreateTask(ctx, team.Task{
		TeamID: teamID,
		Title:  "verifier-risk",
		Goal:   "Check one risk",
		Status: team.TaskStatusRunning,
	})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	workerCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:        teamID,
			AgentID:       "mate-1",
			CurrentTaskID: currentTaskID,
		},
	})

	// A Plan task ID resolves to the current projected task, never another
	// task in the same Team.
	_, _, task, err := broker.loadScopedTask(workerCtx, "", "", "review.lead-conclusion")
	require.NoError(t, err)
	require.NotNil(t, task)
	require.Equal(t, currentTaskID, task.ID)

	// A Plan alias for a different task (whose projected title matches the
	// alias suffix) must not redirect outcome reporting away from the current
	// scoped task.
	_, _, _, err = broker.loadScopedTask(workerCtx, "", "", "review.verifier-risk")
	require.Error(t, err)

	// A real runtime task ID override remains supported.
	_, _, task, err = broker.loadScopedTask(workerCtx, "", "", otherTaskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	require.Equal(t, otherTaskID, task.ID)

	// When no task is scoped, an unresolved explicit ID still fails closed.
	leadCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{TeamID: teamID, AgentID: "lead"},
	})
	_, _, _, err = broker.loadScopedTask(leadCtx, "", "", "review.lead-conclusion")
	require.Error(t, err)
}
