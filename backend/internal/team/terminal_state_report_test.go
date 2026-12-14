package team

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type terminalReportRecorder struct {
	mu      sync.Mutex
	teamIDs []string
	results []TerminalTeamResult
}

func (r *terminalReportRecorder) record(_ context.Context, teamID string, result TerminalTeamResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.teamIDs = append(r.teamIDs, teamID)
	r.results = append(r.results, result)
}

func (r *terminalReportRecorder) snapshot() ([]string, []TerminalTeamResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.teamIDs...), append([]TerminalTeamResult(nil), r.results...)
}

func TestReconcileTerminalTeamStateReportsTerminalOutcome(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateTeam(ctx, Team{
		Status:        TeamStatusActive,
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{
		ID:      "task-1",
		TeamID:  teamID,
		Title:   "done task",
		Status:  TaskStatusDone,
		Summary: "finished",
	})
	require.NoError(t, err)

	recorder := &terminalReportRecorder{}
	services := TerminalTeamServices{Store: store, OnTerminal: recorder.record}

	first, err := ReconcileTerminalTeamState(ctx, services, teamID)
	require.NoError(t, err)
	require.NotNil(t, first)
	require.True(t, first.Terminal)

	teamIDs, results := recorder.snapshot()
	require.Len(t, results, 1)
	assert.Equal(t, teamID, teamIDs[0])
	assert.Equal(t, TeamStatusDone, results[0].Status)
	assert.Equal(t, first.Summary, results[0].Summary)
	assert.NotEmpty(t, results[0].Summary)

	// Reconciling an already terminal Team must still report: the reporter is
	// the durability path, so a lost first attempt has to be able to catch up.
	second, err := ReconcileTerminalTeamState(ctx, services, teamID)
	require.NoError(t, err)
	require.NotNil(t, second)
	_, results = recorder.snapshot()
	require.Len(t, results, 2)
	assert.Equal(t, results[0].Status, results[1].Status)
	assert.Equal(t, results[0].Summary, results[1].Summary)
}

func TestReconcileTerminalTeamStateDoesNotReportActiveTeam(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateTeam(ctx, Team{
		Status:        TeamStatusActive,
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{
		ID:     "task-1",
		TeamID: teamID,
		Title:  "running task",
		Status: TaskStatusRunning,
	})
	require.NoError(t, err)

	recorder := &terminalReportRecorder{}
	result, err := ReconcileTerminalTeamState(ctx, TerminalTeamServices{
		Store:      store,
		OnTerminal: recorder.record,
	}, teamID)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.False(t, result.Terminal)

	_, results := recorder.snapshot()
	assert.Empty(t, results)
}

func TestReadTeamRunTerminalRefWithoutMatchingRun(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateTeam(ctx, Team{
		Status:        TeamStatusDone,
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)

	ref, err := ReadTeamRunTerminalRef(ctx, store, teamID)
	require.NoError(t, err)
	require.NotNil(t, ref)
	// No product Run exists for this legacy Team, so the reference falls back
	// to the Team record's lead session.
	assert.Empty(t, ref.RunID)
	assert.Equal(t, teamID, ref.TeamID)
	assert.Equal(t, "lead-session", ref.SourceSessionID)
	assert.Equal(t, string(TeamStatusDone), ref.Status)
}
