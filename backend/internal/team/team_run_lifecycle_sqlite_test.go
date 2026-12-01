package team

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSQLiteTeamRunPauseResumeCancelIdempotency(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run := newStartedTeamRunForLifecycleTest(t, store)

	paused, pauseOp, err := store.PauseTeamRun(ctx, TeamRunLifecycleRequest{
		OwnerID:         run.OwnerID,
		WorkspaceID:     run.WorkspaceID,
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "pause-run",
		Reason:          "maintenance",
	})
	require.NoError(t, err)
	require.NotNil(t, paused)
	require.NotNil(t, pauseOp)
	assert.Equal(t, "paused", paused.Status)
	assert.Equal(t, "paused", paused.Phase)
	assert.Equal(t, TeamRunOperationStatusCompleted, pauseOp.Status)
	legacy, err := store.GetTeam(ctx, run.LegacyTeamID)
	require.NoError(t, err)
	require.NotNil(t, legacy)
	assert.Equal(t, TeamStatusPaused, legacy.Status)

	replayed, replayedOp, err := store.PauseTeamRun(ctx, TeamRunLifecycleRequest{
		OwnerID:         run.OwnerID,
		WorkspaceID:     run.WorkspaceID,
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "pause-run",
		Reason:          "maintenance",
	})
	require.NoError(t, err)
	assert.Equal(t, pauseOp.ID, replayedOp.ID)
	assert.Equal(t, paused.Version, replayed.Version)

	resumed, resumeOp, err := store.ResumeTeamRun(ctx, TeamRunLifecycleRequest{
		OwnerID:         run.OwnerID,
		WorkspaceID:     run.WorkspaceID,
		RunID:           run.ID,
		ExpectedVersion: paused.Version,
		IdempotencyKey:  "resume-run",
	})
	require.NoError(t, err)
	require.NotNil(t, resumed)
	require.NotNil(t, resumeOp)
	assert.Equal(t, TeamRunStatusActive, resumed.Status)
	assert.Equal(t, TeamRunPhaseRunning, resumed.Phase)

	canceled, cancelOp, err := store.CancelTeamRun(ctx, TeamRunLifecycleRequest{
		OwnerID:         run.OwnerID,
		WorkspaceID:     run.WorkspaceID,
		RunID:           run.ID,
		ExpectedVersion: resumed.Version,
		IdempotencyKey:  "cancel-run",
		Reason:          "user_cancel",
		Summary:         "canceled by test",
	})
	require.NoError(t, err)
	require.NotNil(t, canceled)
	require.NotNil(t, cancelOp)
	assert.Equal(t, string(TeamStatusCanceled), canceled.Status)
	assert.Equal(t, TeamRunPhaseTerminal, canceled.Phase)
	legacy, err = store.GetTeam(ctx, run.LegacyTeamID)
	require.NoError(t, err)
	require.NotNil(t, legacy)
	assert.Equal(t, TeamStatusCanceled, legacy.Status)
}

func TestSQLiteTeamRunRetryAndReplanCreateAttemptLineage(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run := newStartedTeamRunForLifecycleTest(t, store)
	require.NoError(t, store.UpdateTeamStatus(ctx, run.LegacyTeamID, TeamStatusFailed))
	require.NoError(t, store.ProjectTeamRunTerminalState(ctx, run.LegacyTeamID))
	failed, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
	require.NoError(t, err)
	require.NotNil(t, failed)
	require.Equal(t, string(TeamStatusFailed), failed.Status)

	retry, retryOp, err := store.RetryTeamRun(ctx, TeamRunAttemptRequest{
		OwnerID:         failed.OwnerID,
		WorkspaceID:     failed.WorkspaceID,
		RunID:           failed.ID,
		ExpectedVersion: failed.Version,
		IdempotencyKey:  "retry-failed-run",
		Reason:          "transient_failure",
	})
	require.NoError(t, err)
	require.NotNil(t, retry)
	require.NotNil(t, retryOp)
	assert.Equal(t, TeamRunStatusDraft, retry.Status)
	assert.Equal(t, failed.ID, retry.RetryOfRunID)
	assert.Equal(t, failed.AttemptNumber+1, retry.AttemptNumber)
	assert.Equal(t, retry.ID, retryOp.ResultRunID)

	replay, replayOp, err := store.RetryTeamRun(ctx, TeamRunAttemptRequest{
		OwnerID:         failed.OwnerID,
		WorkspaceID:     failed.WorkspaceID,
		RunID:           failed.ID,
		ExpectedVersion: failed.Version,
		IdempotencyKey:  "retry-failed-run",
		Reason:          "transient_failure",
	})
	require.NoError(t, err)
	assert.Equal(t, retry.ID, replay.ID)
	assert.Equal(t, retryOp.ID, replayOp.ID)

	paused, _, err := store.PauseTeamRun(ctx, TeamRunLifecycleRequest{
		OwnerID:         retry.OwnerID,
		WorkspaceID:     retry.WorkspaceID,
		RunID:           retry.ID,
		ExpectedVersion: retry.Version,
		IdempotencyKey:  "pause-draft-for-replan",
	})
	require.Error(t, err, "a draft Run cannot be paused")
	require.Nil(t, paused)

	attempts, err := store.ListTeamRunAttempts(ctx, failed.OwnerID, failed.WorkspaceID, retry.ID)
	require.NoError(t, err)
	require.Len(t, attempts, 2)
	assert.Equal(t, failed.ID, attempts[0].RunID)
	assert.Equal(t, retry.ID, attempts[1].RunID)
	assert.Equal(t, 2, attempts[1].AttemptNumber)
}
