package team

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newStartedTeamRunForLifecycleTest(t *testing.T, store *SQLiteStore) *TeamRun {
	t.Helper()
	ctx := context.Background()
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:         "owner-lifecycle",
		WorkspaceID:     "workspace-lifecycle",
		SourceSessionID: "session-lifecycle",
		RequestedBy:     "requester-lifecycle",
		Goal:            "project the authoritative terminal Team state",
		Config: json.RawMessage(`{
			"members":[
				{"id":"worker","role":"builder","session_id":"session-worker","state":"idle"}
			],
			"tasks":[
				{"id":"task-1","title":"Work","goal":"complete the lifecycle test","assignee":"worker"}
			]
		}`),
		IdempotencyKey: "lifecycle-draft-" + uuid.NewString(),
	})
	require.NoError(t, err)

	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         run.OwnerID,
		WorkspaceID:     run.WorkspaceID,
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "lifecycle-start-" + uuid.NewString(),
		RequestID:       "lifecycle-request-" + uuid.NewString(),
	})
	require.NoError(t, err)
	require.NotNil(t, started)
	require.NotEmpty(t, started.ID)
	return started
}

func appendLifecycleTeamCompleted(t *testing.T, store *SQLiteStore, teamID string, status TeamStatus) int64 {
	t.Helper()
	seq, err := store.AppendTeamEvent(context.Background(), TeamEvent{
		TeamID: teamID,
		Type:   "team.completed",
		Payload: map[string]interface{}{
			"status": string(status),
		},
	})
	require.NoError(t, err)
	return seq
}

func TestSyncTeamRunTerminalStateMapsTerminalStatusesAndReplaysIdempotently(t *testing.T) {
	for _, status := range []TeamStatus{
		TeamStatusDone,
		TeamStatusFailed,
		TeamStatusPartiallyCompleted,
		TeamStatusCanceled,
	} {
		t.Run(string(status), func(t *testing.T) {
			ctx := context.Background()
			store := newTestStore(t)
			run := newStartedTeamRunForLifecycleTest(t, store)

			require.NoError(t, store.UpdateTeamStatus(ctx, run.ID, status))
			eventSeq := appendLifecycleTeamCompleted(t, store, run.ID, status)

			require.NoError(t, store.SyncTeamRunTerminalState(ctx, run.ID))
			projected, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
			require.NoError(t, err)
			require.NotNil(t, projected)
			assert.Equal(t, string(status), projected.Status)
			assert.Equal(t, TeamRunPhaseTerminal, projected.Phase)
			assert.Equal(t, TeamRunSummaryPending, projected.SummaryState)
			assert.Equal(t, eventSeq, projected.EventSeq)
			require.NotNil(t, projected.TerminalAt)
			assert.False(t, projected.TerminalAt.IsZero())

			version := projected.Version
			require.NoError(t, store.SyncTeamRunTerminalState(ctx, run.ID))
			replayed, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
			require.NoError(t, err)
			require.NotNil(t, replayed)
			assert.Equal(t, version, replayed.Version, "replaying the same terminal event must be idempotent")
			assert.Equal(t, projected.EventSeq, replayed.EventSeq)
			assert.Equal(t, projected.TerminalAt, replayed.TerminalAt)
		})
	}
}

func TestSyncTeamRunTerminalStateMapsSummaryReadiness(t *testing.T) {
	tests := []struct {
		name          string
		summaryType   string
		payload       map[string]interface{}
		expectedState string
	}{
		{
			name:          "pending without summary event",
			expectedState: TeamRunSummaryPending,
		},
		{
			name:          "ready summary",
			summaryType:   "team.summary",
			payload:       map[string]interface{}{"summary": "all work completed"},
			expectedState: TeamRunSummaryReady,
		},
		{
			name:          "failed summary event",
			summaryType:   "team.summary.failed",
			payload:       map[string]interface{}{"error_type": "lead_session_error"},
			expectedState: TeamRunSummaryFailed,
		},
		{
			name:          "summary carrying an error",
			summaryType:   "team.summary",
			payload:       map[string]interface{}{"summary": "fallback summary", "error_type": "prompt_preflight"},
			expectedState: TeamRunSummaryFailed,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			store := newTestStore(t)
			run := newStartedTeamRunForLifecycleTest(t, store)
			require.NoError(t, store.UpdateTeamStatus(ctx, run.ID, TeamStatusDone))
			appendLifecycleTeamCompleted(t, store, run.ID, TeamStatusDone)

			if test.summaryType != "" {
				_, err := store.AppendTeamEvent(ctx, TeamEvent{
					TeamID:  run.ID,
					Type:    test.summaryType,
					Payload: test.payload,
				})
				require.NoError(t, err)
			}

			require.NoError(t, store.SyncTeamRunTerminalState(ctx, run.ID))
			projected, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
			require.NoError(t, err)
			require.NotNil(t, projected)
			assert.Equal(t, test.expectedState, projected.SummaryState)
		})
	}
}

func TestSyncTeamRunTerminalStateAdvancesForDelayedSummaryAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run := newStartedTeamRunForLifecycleTest(t, store)
	require.NoError(t, store.UpdateTeamStatus(ctx, run.ID, TeamStatusDone))
	appendLifecycleTeamCompleted(t, store, run.ID, TeamStatusDone)

	_, err := store.AppendTeamEvent(ctx, TeamEvent{
		TeamID:  run.ID,
		Type:    "team.summary.failed",
		Payload: map[string]interface{}{"error_type": "temporary_summary_failure"},
	})
	require.NoError(t, err)
	require.NoError(t, store.SyncTeamRunTerminalState(ctx, run.ID))

	failed, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
	require.NoError(t, err)
	require.NotNil(t, failed)
	require.Equal(t, TeamRunSummaryFailed, failed.SummaryState)
	failedVersion := failed.Version
	terminalAt := failed.TerminalAt

	summarySeq, err := store.AppendTeamEvent(ctx, TeamEvent{
		TeamID: run.ID,
		Type:   "team.summary",
		Payload: map[string]interface{}{
			"summary": "summary became available on retry",
		},
	})
	require.NoError(t, err)
	require.NoError(t, store.SyncTeamRunTerminalState(ctx, run.ID))

	ready, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
	require.NoError(t, err)
	require.NotNil(t, ready)
	assert.Equal(t, TeamRunSummaryReady, ready.SummaryState)
	assert.Equal(t, summarySeq, ready.EventSeq)
	assert.Equal(t, failedVersion+1, ready.Version)
	assert.Equal(t, terminalAt, ready.TerminalAt, "summary projection must preserve the original terminal timestamp")

	require.NoError(t, store.SyncTeamRunTerminalState(ctx, run.ID))
	replayed, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
	require.NoError(t, err)
	require.NotNil(t, replayed)
	assert.Equal(t, ready.Version, replayed.Version)
	assert.Equal(t, ready.SummaryState, replayed.SummaryState)
}

func TestSyncTeamRunTerminalStateIgnoresNonTerminalAndUnrelatedRuns(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	terminalRun := newStartedTeamRunForLifecycleTest(t, store)
	activeRun := newStartedTeamRunForLifecycleTest(t, store)

	before, err := store.GetTeamRun(ctx, activeRun.OwnerID, activeRun.ID)
	require.NoError(t, err)
	require.NotNil(t, before)

	require.NoError(t, store.SyncTeamRunTerminalState(ctx, activeRun.ID))
	unchanged, err := store.GetTeamRun(ctx, activeRun.OwnerID, activeRun.ID)
	require.NoError(t, err)
	require.NotNil(t, unchanged)
	assert.Equal(t, before.Status, unchanged.Status)
	assert.Equal(t, before.Phase, unchanged.Phase)
	assert.Equal(t, before.SummaryState, unchanged.SummaryState)
	assert.Equal(t, before.Version, unchanged.Version)
	assert.Nil(t, unchanged.TerminalAt)

	require.NoError(t, store.UpdateTeamStatus(ctx, terminalRun.ID, TeamStatusDone))
	appendLifecycleTeamCompleted(t, store, terminalRun.ID, TeamStatusDone)
	require.NoError(t, store.SyncTeamRunTerminalState(ctx, terminalRun.ID))

	projectedTerminal, err := store.GetTeamRun(ctx, terminalRun.OwnerID, terminalRun.ID)
	require.NoError(t, err)
	require.NotNil(t, projectedTerminal)
	assert.Equal(t, string(TeamStatusDone), projectedTerminal.Status)
	assert.Equal(t, TeamRunPhaseTerminal, projectedTerminal.Phase)

	other, err := store.GetTeamRun(ctx, activeRun.OwnerID, activeRun.ID)
	require.NoError(t, err)
	require.NotNil(t, other)
	assert.Equal(t, TeamRunStatusActive, other.Status)
	assert.Equal(t, TeamRunPhaseRunning, other.Phase)
	assert.Nil(t, other.TerminalAt)
}
