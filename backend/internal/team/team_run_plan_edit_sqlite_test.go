package team

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSQLiteTeamRunPlanEditCASIdempotencyAndStartFreeze(t *testing.T) {
	ctx := context.Background()
	store, plan, revision := newTeamPlanRunTestFixture(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		PlanID:         plan.ID,
		PlanRevision:   revision.Revision,
		Goal:           "Ship the feature",
		Config:         teamRunPlanRuntimeConfig(),
		IdempotencyKey: "plan-edit-run",
	})
	require.NoError(t, err)

	bound, err := store.BindTeamRunPlan(ctx, TeamRunPlanBindRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		Source:          TeamRunPlanEditSourceBoundRevision,
		PlanID:          plan.ID,
		PlanRevision:    revision.Revision,
		IdempotencyKey:  "bind-plan-edit",
		CreatedBy:       "owner-a",
	})
	require.NoError(t, err)
	require.NotNil(t, bound)
	require.NotNil(t, bound.PlanEdit)
	assert.Equal(t, int64(1), bound.PlanEdit.Revision)
	assert.Equal(t, revision.ContentHash, bound.PlanEdit.PlanContentHash)
	assert.Greater(t, bound.Run.Version, run.Version)
	assert.Equal(t, int64(1), bound.Run.PlanEditRevision)

	replayed, err := store.BindTeamRunPlan(ctx, TeamRunPlanBindRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		Source:          TeamRunPlanEditSourceBoundRevision,
		PlanID:          plan.ID,
		PlanRevision:    revision.Revision,
		IdempotencyKey:  "bind-plan-edit",
		CreatedBy:       "owner-a",
	})
	require.NoError(t, err)
	require.NotNil(t, replayed)
	assert.Equal(t, bound.PlanEdit.ID, replayed.PlanEdit.ID)
	assert.Equal(t, bound.Run.Version, replayed.Run.Version)

	_, err = store.BindTeamRunPlan(ctx, TeamRunPlanBindRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: bound.Run.Version,
		Source:          TeamRunPlanEditSourceBoundRevision,
		PlanID:          plan.ID,
		PlanRevision:    revision.Revision,
		IdempotencyKey:  "bind-plan-edit",
		CreatedBy:       "owner-a",
	})
	require.ErrorIs(t, err, ErrTeamRunPlanIdempotencyConflict)

	_, err = store.UpdateTeamRunPlan(ctx, TeamRunPlanUpdateRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: 999,
		PlanConfig:      revision.Config,
		CreatedBy:       "owner-a",
	})
	require.ErrorIs(t, err, ErrTeamRunVersionConflict)

	var editedPlan map[string]interface{}
	require.NoError(t, json.Unmarshal(revision.Config, &editedPlan))
	tasks, ok := editedPlan["tasks"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, tasks)
	firstTask, ok := tasks[0].(map[string]interface{})
	require.True(t, ok)
	firstTask["goal"] = "Edited run-scoped plan goal"
	editedPlanConfig, err := json.Marshal(editedPlan)
	require.NoError(t, err)

	updated, err := store.UpdateTeamRunPlan(ctx, TeamRunPlanUpdateRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: bound.Run.Version,
		PlanConfig:      editedPlanConfig,
		CreatedBy:       "owner-a",
	})
	require.NoError(t, err)
	require.NotNil(t, updated)
	assert.Equal(t, int64(2), updated.PlanEdit.Revision)
	assert.Empty(t, updated.Run.PlanID, "manual plan edits are Run-scoped overrides")
	assert.Equal(t, plan.ID, updated.PlanEdit.PlanID, "the edit audit keeps the original Plan binding")
	assert.Greater(t, updated.Run.Version, bound.Run.Version)

	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: updated.Run.Version,
		IdempotencyKey:  "start-plan-edit-run",
	})
	require.NoError(t, err)
	require.NotNil(t, started)
	assert.NotEmpty(t, started.ExecutionSnapshotID)
	assert.Equal(t, digestTeamResource(started.Snapshot), started.SnapshotChecksum)
	assert.Equal(t, started.SnapshotChecksum, started.ExecutionSnapshotChecksum)

	executionSnapshot, err := store.GetTeamRunExecutionSnapshot(ctx, "owner-a", "workspace-a", run.ID)
	require.NoError(t, err)
	require.NotNil(t, executionSnapshot)
	assert.Equal(t, started.ExecutionSnapshotID, executionSnapshot.SnapshotID)
	assert.Equal(t, started.SnapshotChecksum, executionSnapshot.Checksum)

	_, err = store.UpdateTeamRunPlan(ctx, TeamRunPlanUpdateRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: started.Version,
		PlanConfig:      revision.Config,
		CreatedBy:       "owner-a",
	})
	require.ErrorIs(t, err, ErrTeamRunNotEditable)
}

func TestSQLiteTeamRunPlanEditRejectsUnknownRuntimeMember(t *testing.T) {
	ctx := context.Background()
	store, plan, revision := newTeamPlanRunTestFixture(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		PlanID:         plan.ID,
		PlanRevision:   revision.Revision,
		Goal:           "Ship the feature",
		Config:         json.RawMessage(`{"members":[{"id":"lead","session_id":"session-lead","state":"idle"}]}`),
		IdempotencyKey: "plan-edit-missing-member",
	})
	require.NoError(t, err)

	_, err = store.BindTeamRunPlan(ctx, TeamRunPlanBindRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		Source:          TeamRunPlanEditSourceBoundRevision,
		PlanID:          plan.ID,
		PlanRevision:    revision.Revision,
		IdempotencyKey:  "bind-plan-missing-member",
		CreatedBy:       "owner-a",
	})
	require.Error(t, err)
	var validationErr *TeamRunPlanValidationError
	require.True(t, errors.As(err, &validationErr))
	require.NotEmpty(t, validationErr.Findings)
	assert.Contains(t, validationErr.Findings[0].Code, "runtime_member_missing")
}
