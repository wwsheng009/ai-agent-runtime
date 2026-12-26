package team

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSQLitePauseRuntimeOnlyRunGuardsLifecycle(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	id, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	require.NoError(t, store.PauseRuntimeOnlyRun(ctx, id))
	require.ErrorIs(t, store.PauseRuntimeOnlyRun(ctx, id), ErrTeamRunInvalidTransition)
	paused, err := store.GetTeamRun(ctx, "runtime", id)
	require.NoError(t, err)
	require.NotNil(t, paused)
	require.Equal(t, "paused", paused.Status)
	require.Equal(t, "paused", paused.Phase)
	require.Equal(t, int64(2), paused.Version)

	done, err := store.CreateRun(ctx, RunRecord{Status: RunStatusDone})
	require.NoError(t, err)
	require.ErrorIs(t, store.PauseRuntimeOnlyRun(ctx, done), ErrTeamRunInvalidTransition)

	run := newStartedTeamRunForLifecycleTest(t, store)
	require.ErrorIs(t, store.PauseRuntimeOnlyRun(ctx, run.ID), ErrTeamRunInvalidTransition)
	require.ErrorIs(t, store.UpdateRunStatus(ctx, run.ID, RunStatusPaused), ErrTeamRunInvalidTransition)
	current, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
	require.NoError(t, err)
	require.Equal(t, run, current)
}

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
	assert.Equal(t, pauseOp.EventSeq, paused.EventSeq)
	legacy, err := store.GetRun(ctx, run.ID)
	require.NoError(t, err)
	require.NotNil(t, legacy)
	assert.Equal(t, RunStatusPaused, legacy.Status)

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
	assert.Equal(t, resumeOp.EventSeq, resumed.EventSeq)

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
	assert.Equal(t, string(RunStatusCanceled), canceled.Status)
	assert.Equal(t, TeamRunPhaseTerminal, canceled.Phase)
	assert.Equal(t, cancelOp.EventSeq, canceled.EventSeq)
	assert.Equal(t, TeamRunSummaryNotApplicable, canceled.SummaryState)
	legacy, err = store.GetRun(ctx, run.ID)
	require.NoError(t, err)
	require.NotNil(t, legacy)
	assert.Equal(t, RunStatusCanceled, legacy.Status)
	explicit, err := IsExplicitTeamRunCancellation(ctx, store, run.ID)
	require.NoError(t, err)
	require.True(t, explicit)
}

func TestSyncTeamRunTerminalStatePreservesExplicitCancel(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	run := newStartedTeamRunForLifecycleTest(t, store)
	canceled, _, err := store.CancelTeamRun(ctx, TeamRunLifecycleRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
		ExpectedVersion: run.Version, IdempotencyKey: "cancel",
	})
	require.NoError(t, err)
	read := func() *TeamRun {
		t.Helper()
		require.NoError(t, store.SyncTeamRunTerminalState(ctx, run.ID))
		current, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
		require.NoError(t, err)
		require.Equal(t, string(RunStatusCanceled), current.Status)
		assert.Equal(t, TeamRunSummaryNotApplicable, current.SummaryState)
		assert.Equal(t, canceled.TerminalAt, current.TerminalAt)
		return current
	}
	assert.Equal(t, canceled.Version, read().Version)
	for _, kind := range []string{"team.summary.failed", "team.summary"} {
		seq, err := store.AppendTeamEvent(ctx, TeamEvent{
			TeamID: run.ID, Type: kind, Payload: map[string]any{"summary": "late"},
		})
		require.NoError(t, err)
		projected := read()
		assert.Equal(t, seq, projected.EventSeq, "late events still advance the history")
		assert.Equal(t, projected.Version, read().Version)
	}
}

func TestSQLiteTeamRunCancellationRejectsForeignRunEvent(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	run := newStartedTeamRunForLifecycleTest(t, store)
	require.NoError(t, store.UpdateRunStatus(ctx, run.ID, RunStatusCanceled))
	_, err := store.AppendTeamEvent(ctx, TeamEvent{TeamID: run.ID,
		Type: "team.run.canceled", Payload: map[string]any{"run_id": "other-run"}})
	require.NoError(t, err)
	explicit, err := IsExplicitTeamRunCancellation(ctx, store, run.ID)
	require.ErrorContains(t, err, "invalid cancellation event")
	require.False(t, explicit)
	require.ErrorContains(t, store.SyncTeamRunTerminalState(ctx, run.ID), "invalid cancellation event")
	reported := false
	_, err = ReconcileTerminalRunState(ctx, TerminalRunServices{
		Store: store, OnTerminal: func(context.Context, string, TerminalRunResult) { reported = true },
	}, run.ID)
	require.ErrorContains(t, err, "invalid cancellation event")
	assert.False(t, reported)
	summary, err := store.GetLatestTeamSummary(ctx, run.ID)
	require.NoError(t, err)
	assert.Nil(t, summary)
}

func TestSQLiteTeamRunControlCannotOverwriteUnprojectedCompletion(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run := newStartedTeamRunForLifecycleTest(t, store)
	require.NoError(t, store.UpdateRunStatus(ctx, run.ID, RunStatusDone))
	appendLifecycleTeamCompleted(t, store, run.ID, RunStatusDone)
	// The Team has committed its outcome but the product projection is still active.
	req := TeamRunLifecycleRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
		ExpectedVersion: run.Version, IdempotencyKey: "late",
	}
	_, _, err := store.CancelTeamRun(ctx, req)
	require.ErrorIs(t, err, ErrTeamRunInvalidTransition)
	_, _, err = store.PauseTeamRun(ctx, req)
	require.ErrorIs(t, err, ErrTeamRunInvalidTransition)
	require.NoError(t, store.SyncTeamRunTerminalState(ctx, run.ID))
	projected, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
	require.NoError(t, err)
	require.Equal(t, string(RunStatusDone), projected.Status)
	require.Equal(t, run.Version+1, projected.Version)
}

func TestSQLiteTeamRunAttemptReplayRequiresOriginalScope(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run := newStartedTeamRunForLifecycleTest(t, store)
	terminal, _, err := store.CancelTeamRun(ctx, TeamRunLifecycleRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
		ExpectedVersion: run.Version, IdempotencyKey: "cancel-before-attempt",
	})
	require.NoError(t, err)
	for _, tc := range []struct {
		kind    string
		attempt func(context.Context, TeamRunAttemptRequest) (*TeamRun, *TeamRunOperation, error)
	}{
		{"retry", store.RetryTeamRun},
		{"replan", store.ReplanTeamRun},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			request := TeamRunAttemptRequest{
				OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
				ExpectedVersion: terminal.Version, IdempotencyKey: "repeat-attempt",
			}
			child, op, err := tc.attempt(ctx, request)
			require.NoError(t, err)
			other := request
			other.WorkspaceID = "other-workspace"
			for _, goal := range []string{"", "changed goal"} {
				other.Goal = goal
				replay, replayOp, err := tc.attempt(ctx, other)
				require.ErrorIs(t, err, ErrTeamRunNotFound)
				require.Nil(t, replay)
				require.Nil(t, replayOp)
			}
			replay, replayOp, err := tc.attempt(ctx, request)
			require.NoError(t, err)
			require.Equal(t, child.ID, replay.ID)
			require.Equal(t, op.ID, replayOp.ID)
			request.Goal = "changed goal"
			_, _, err = tc.attempt(ctx, request)
			require.ErrorIs(t, err, ErrTeamRunOperationIdempotencyConflict)
		})
	}
}

func TestSQLiteTeamRunRetryAndReplanCreateAttemptLineage(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run := newStartedTeamRunForLifecycleTest(t, store)
	require.NoError(t, store.UpdateRunStatus(ctx, run.ID, RunStatusFailed))
	require.NoError(t, store.SyncTeamRunTerminalState(ctx, run.ID))
	failed, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
	require.NoError(t, err)
	require.NotNil(t, failed)
	require.Equal(t, string(RunStatusFailed), failed.Status)

	retry, retryOp, err := store.RetryTeamRun(ctx, TeamRunAttemptRequest{
		OwnerID:         failed.OwnerID,
		WorkspaceID:     failed.WorkspaceID,
		RunID:           failed.ID,
		ExpectedVersion: failed.Version,
		IdempotencyKey:  "retry-failed-run",
		Reason:          "transient_failure",
		RequestedBy:     "attacker-supplied-requester",
	})
	require.NoError(t, err)
	require.NotNil(t, retry)
	require.NotNil(t, retryOp)
	assert.Equal(t, TeamRunStatusDraft, retry.Status)
	assert.Equal(t, failed.ID, retry.RetryOfRunID)
	assert.Equal(t, failed.AttemptNumber+1, retry.AttemptNumber)
	assert.Equal(t, retry.ID, retryOp.ResultRunID)
	assert.Equal(t, failed.SourceSessionID, retry.SourceSessionID)
	assert.Equal(t, failed.RequestedBy, retry.RequestedBy)
	var retryEnvelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(retry.Snapshot, &retryEnvelope))
	assert.Equal(t, failed.SourceSessionID, retryEnvelope.SourceSessionID)
	assert.Equal(t, failed.RequestedBy, retryEnvelope.RequestedBy)

	replan, replanOp, err := store.ReplanTeamRun(ctx, TeamRunAttemptRequest{
		OwnerID:         failed.OwnerID,
		WorkspaceID:     failed.WorkspaceID,
		RunID:           failed.ID,
		ExpectedVersion: failed.Version,
		IdempotencyKey:  "replan-failed-run",
		Reason:          "updated_plan",
		RequestedBy:     "attacker-supplied-requester",
	})
	require.NoError(t, err)
	require.NotNil(t, replan)
	require.NotNil(t, replanOp)
	assert.Equal(t, failed.ID, replan.RetryOfRunID)
	assert.Equal(t, replan.ID, replanOp.ResultRunID)
	assert.Equal(t, failed.SourceSessionID, replan.SourceSessionID)
	assert.Equal(t, failed.RequestedBy, replan.RequestedBy)
	var replanEnvelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(replan.Snapshot, &replanEnvelope))
	assert.Equal(t, failed.SourceSessionID, replanEnvelope.SourceSessionID)
	assert.Equal(t, failed.RequestedBy, replanEnvelope.RequestedBy)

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
	require.Len(t, attempts, 3)
	byID := make(map[string]TeamRunAttempt, len(attempts))
	for _, attempt := range attempts {
		byID[attempt.RunID] = attempt
	}
	require.Contains(t, byID, failed.ID)
	require.Contains(t, byID, retry.ID)
	require.Contains(t, byID, replan.ID)
	assert.Equal(t, 2, byID[retry.ID].AttemptNumber)
	assert.Equal(t, 2, byID[replan.ID].AttemptNumber)
}
