package team

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type terminalReportRecorder struct {
	mu      sync.Mutex
	teamIDs []string
	results []TerminalRunResult
}

func (r *terminalReportRecorder) record(_ context.Context, teamID string, result TerminalRunResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.teamIDs = append(r.teamIDs, teamID)
	r.results = append(r.results, result)
}

func (r *terminalReportRecorder) snapshot() ([]string, []TerminalRunResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.teamIDs...), append([]TerminalRunResult(nil), r.results...)
}

func TestReconcileTerminalRunStateReportsTerminalOutcome(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{
		Status:        RunStatusActive,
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
	services := TerminalRunServices{Store: store, OnTerminal: recorder.record}

	first, err := ReconcileTerminalRunState(ctx, services, teamID)
	require.NoError(t, err)
	require.NotNil(t, first)
	require.True(t, first.Terminal)

	teamIDs, results := recorder.snapshot()
	require.Len(t, results, 1)
	assert.Equal(t, teamID, teamIDs[0])
	assert.Equal(t, RunStatusDone, results[0].Status)
	assert.Equal(t, first.Summary, results[0].Summary)
	assert.NotEmpty(t, results[0].Summary)

	// Reconciling an already terminal Team must still report: the reporter is
	// the durability path, so a lost first attempt has to be able to catch up.
	second, err := ReconcileTerminalRunState(ctx, services, teamID)
	require.NoError(t, err)
	require.NotNil(t, second)
	_, results = recorder.snapshot()
	require.Len(t, results, 2)
	assert.Equal(t, results[0].Status, results[1].Status)
	assert.Equal(t, results[0].Summary, results[1].Summary)
}

func TestReconcileTerminalRunStateRejectsUndurableEvents(t *testing.T) {
	for _, tc := range []struct {
		failAt   string
		fallback bool
	}{
		{"team.completed", false},
		{"team.summary", false},
		{"team.summary.failed", true},
		{"team.summary", true},
	} {
		t.Run(fmt.Sprintf("%s/fallback=%t", tc.failAt, tc.fallback), func(t *testing.T) {
			ctx := context.Background()
			store := newTestStore(t)
			id, err := store.CreateRun(ctx, RunRecord{Status: RunStatusActive, LeadSessionID: "lead"})
			require.NoError(t, err)
			_, err = store.CreateTask(ctx, Task{TeamID: id, Title: "finish", Status: TaskStatusDone, Summary: "finished"})
			require.NoError(t, err)
			_, err = store.db.Exec(fmt.Sprintf(`
				CREATE TRIGGER reject_terminal_event BEFORE INSERT ON team_run_events
				WHEN NEW.type = '%s'
				BEGIN SELECT RAISE(ABORT, 'terminal write rejected'); END`, tc.failAt))
			require.NoError(t, err)

			client := &staticSessionClient{result: &SessionResult{Success: true, Output: "finished"}}
			if tc.fallback {
				client.err = assert.AnError
				client.result = &SessionResult{Error: "lead failed", TraceID: "failed-lead"}
			}
			recorder := &terminalReportRecorder{}
			services := TerminalRunServices{
				Store: store, Planner: &LeadPlanner{Sessions: client, Store: store},
				Events: NewTeamEventBus(), Mailbox: NewMailboxService(store), OnTerminal: recorder.record,
			}
			var published []string
			services.Events.Subscribe("", func(e TeamEvent) { published = append(published, e.Type) })
			checkEvents := func(want []string) {
				t.Helper()
				events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: id})
				require.NoError(t, err)
				var stored []string
				for _, event := range events {
					stored = append(stored, event.Type)
				}
				assert.Equal(t, want, stored, "durable event order")
				assert.Equal(t, want, published, "only committed events may reach subscribers")
				var wakes int
				require.NoError(t, store.db.QueryRow(`
					SELECT COUNT(*) FROM agent_control_wake_events WHERE team_id = ?
					AND event_kind IN ('team.completed','team.summary.failed','team.summary')`, id).Scan(&wakes))
				assert.Equal(t, len(want), wakes)
			}

			_, err = ReconcileTerminalRunState(ctx, services, id)
			assert.ErrorContains(t, err, "terminal write rejected")
			record, err := store.GetRun(ctx, id)
			require.NoError(t, err)
			if tc.failAt == "team.completed" {
				assert.Equal(t, RunStatusActive, record.Status)
				checkEvents(nil)
			} else {
				assert.Equal(t, RunStatusDone, record.Status)
				checkEvents([]string{"team.completed"})
			}
			_, reports := recorder.snapshot()
			assert.Empty(t, reports)
			mail, err := store.ListMail(ctx, MailFilter{TeamID: id, Kind: "done"})
			require.NoError(t, err)
			assert.Empty(t, mail)

			_, err = store.db.Exec("DROP TRIGGER reject_terminal_event")
			require.NoError(t, err)
			recovered, err := ReconcileTerminalRunState(ctx, services, id)
			require.NoError(t, err)
			require.NotEmpty(t, recovered.Summary)
			assert.Equal(t, tc.fallback, recovered.SummaryUsedFallback)
			_, reports = recorder.snapshot()
			require.Len(t, reports, 1)
			_, err = ReconcileTerminalRunState(ctx, services, id)
			require.NoError(t, err)
			want := []string{"team.completed"}
			if tc.fallback {
				want = append(want, "team.summary.failed")
			}
			checkEvents(append(want, "team.summary"))
			mail, err = store.ListMail(ctx, MailFilter{TeamID: id, Kind: "done"})
			require.NoError(t, err)
			require.Len(t, mail, 1)
		})
	}
}

type competingSummaryClient struct {
	store  *SQLiteStore
	teamID string
	kind   string
}

func (c competingSummaryClient) SubmitPrompt(ctx context.Context, _, _ string, _ *RunMeta) (*SessionResult, error) {
	// A separate host commits between the initial read and the local lead's
	// response. The in-process summary lock cannot prevent that write.
	_, err := c.store.AppendTeamEvent(ctx, TeamEvent{
		TeamID: c.teamID, Type: c.kind,
		Payload: map[string]any{
			"summary": "already committed", "summary_source": FinalSummarySourceLead, "trace_id": "winner",
		},
	})
	return &SessionResult{Success: true, Output: "late response", TraceID: "late"}, err
}

func TestReconcileTerminalRunStateAdoptsConcurrentSummary(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	id, err := store.CreateRun(ctx, RunRecord{Status: RunStatusActive, LeadSessionID: "lead"})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{TeamID: id, Title: "finish", Status: TaskStatusDone})
	require.NoError(t, err)
	recorder := &terminalReportRecorder{}
	services := TerminalRunServices{
		Store: store, Planner: &LeadPlanner{Sessions: competingSummaryClient{store, id, "team.summary"}, Store: store},
		Events: NewTeamEventBus(), Mailbox: NewMailboxService(store), OnTerminal: recorder.record,
	}
	var published []string
	services.Events.Subscribe("", func(e TeamEvent) { published = append(published, e.Type) })

	result, err := ReconcileTerminalRunState(ctx, services, id)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "already committed", result.Summary)
	assert.Equal(t, "winner", result.SummaryTraceID)
	_, reports := recorder.snapshot()
	require.Equal(t, []TerminalRunResult{*result}, reports)
	assert.Equal(t, []string{"team.completed"}, published)
	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: id, EventType: "team.summary*"})
	require.NoError(t, err)
	require.Len(t, events, 1)
	mail, err := store.ListMail(ctx, MailFilter{TeamID: id, Kind: "done"})
	require.NoError(t, err)
	assert.Empty(t, mail, "only the host that commits the summary should broadcast it")
}

func TestReconcileTerminalRunStateAdoptsConcurrentFailure(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	id, err := store.CreateRun(ctx, RunRecord{Status: RunStatusDone, LeadSessionID: "lead"})
	require.NoError(t, err)
	recorder := &terminalReportRecorder{}
	services := TerminalRunServices{
		Store: store, Planner: &LeadPlanner{Sessions: competingSummaryClient{store, id, "team.summary.failed"}, Store: store},
		Events: NewTeamEventBus(), Mailbox: NewMailboxService(store), OnTerminal: recorder.record,
	}
	services.Events.Subscribe("", func(event TeamEvent) { t.Errorf("unexpected local publication: %s", event.Type) })
	result, err := ReconcileTerminalRunState(ctx, services, id)
	require.NoError(t, err)
	require.Empty(t, result.Summary)
	assert.Equal(t, "winner", result.SummaryTraceID)
	_, reports := recorder.snapshot()
	assert.Empty(t, reports)
	latest, err := ReadTeamSummary(ctx, store, id, result.Status)
	require.NoError(t, err)
	assert.Equal(t, TeamRunSummaryFailed, latest.State)
	mail, err := store.ListMail(ctx, MailFilter{TeamID: id, Kind: "done"})
	require.NoError(t, err)
	assert.Empty(t, mail)
}

func TestReconcileTerminalRunStateUsesOnlyLatestSummaryState(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	id, err := store.CreateRun(ctx, RunRecord{Status: RunStatusDone, LeadSessionID: "lead"})
	require.NoError(t, err)
	add := func(kind, text string) int64 {
		t.Helper()
		seq, err := store.AppendTeamEvent(ctx, TeamEvent{TeamID: id, Type: kind,
			Payload: map[string]any{"summary": text}})
		require.NoError(t, err)
		return seq
	}
	recorder := &terminalReportRecorder{}
	services := TerminalRunServices{Store: store, OnTerminal: recorder.record}
	add("team.summary", "obsolete")
	failed := add("team.summary.failed", "diagnostic only")
	result, err := ReconcileTerminalRunState(ctx, services, id)
	require.NoError(t, err)
	assert.Empty(t, result.Summary)
	_, reports := recorder.snapshot()
	assert.Empty(t, reports, "a failed attempt is not a final report")
	seq, err := store.LastTeamEventSeq(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, failed, seq, "observation must not retry a failed summary")

	// A newer empty summary is pending. Never reuse an older non-empty one.
	blank := add("team.summary", "  ")
	result, err = ReconcileTerminalRunState(ctx, services, id)
	require.NoError(t, err)
	require.True(t, result.SummaryUsedFallback)
	assert.NotContains(t, result.Summary, "obsolete")
	summary, err := ReadTeamSummary(ctx, store, id, result.Status)
	require.NoError(t, err)
	require.NotNil(t, summary.Event)
	assert.Greater(t, summary.Event.Seq, blank)
	assert.Equal(t, result.Summary, summary.Text)
}

func TestReconcileTerminalRunStateUntypedLeadFailureKeepsFallbackFailed(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	id, err := store.CreateRun(ctx, RunRecord{Status: RunStatusDone, LeadSessionID: "lead"})
	require.NoError(t, err)
	services := TerminalRunServices{
		Store: store, Planner: &LeadPlanner{Store: store, Sessions: &staticSessionClient{err: assert.AnError}},
	}
	result, err := ReconcileTerminalRunState(ctx, services, id)
	require.NoError(t, err)
	require.True(t, result.SummaryUsedFallback)
	summary, err := ReadTeamSummary(ctx, store, id, result.Status)
	require.NoError(t, err)
	require.NotEmpty(t, summary.Text)
	assert.Equal(t, TeamRunSummaryFailed, summary.State)
	assert.Equal(t, FinalSummaryFallbackLeadSessionError, result.SummaryErrorType)
}

func TestReconcileTerminalRunStateDoesNotReportActiveTeam(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{
		Status:        RunStatusActive,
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
	result, err := ReconcileTerminalRunState(ctx, TerminalRunServices{
		Store:      store,
		OnTerminal: recorder.record,
	}, teamID)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.False(t, result.Terminal)

	_, results := recorder.snapshot()
	assert.Empty(t, results)
}

func TestReadTeamRunTerminalRefUsesRunAndReturnsNilWhenMissing(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{
		Status:        RunStatusDone,
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)

	ref, err := ReadTeamRunTerminalRef(ctx, store, teamID)
	require.NoError(t, err)
	require.NotNil(t, ref)
	assert.Equal(t, teamID, ref.RunID)
	assert.Equal(t, teamID, ref.TeamID)
	assert.Equal(t, string(RunStatusDone), ref.Status)

	missing, err := ReadTeamRunTerminalRef(ctx, store, "missing-run")
	require.NoError(t, err)
	assert.Nil(t, missing)
}
