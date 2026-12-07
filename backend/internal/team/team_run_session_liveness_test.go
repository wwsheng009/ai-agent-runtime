package team

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubSessionLiveness struct {
	live map[string]bool
}

func (s stubSessionLiveness) SessionExists(_ context.Context, sessionID string) bool {
	return s.live[sessionID]
}

func newRunWithSessions(t *testing.T, store *SQLiteStore, sessionID, key string) *TeamRun {
	t.Helper()
	ctx := context.Background()
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "liveness check",
		Config: json.RawMessage(`{
			"strategy":"guided",
			"members":[{"id":"planner","role":"planner","session_id":"` + sessionID + `","state":"idle"}],
			"tasks":[{"id":"plan","title":"Plan","goal":"create a plan","assignee":"planner"}]
		}`),
		IdempotencyKey: key,
	})
	require.NoError(t, err)
	require.NotNil(t, run)
	return run
}

// A snapshot bound to a session that no longer exists used to preflight as
// ready and only failed after Start consumed the draft. Preflight must now
// report the dead binding as a blocker.
func TestTeamRunPreflightBlocksMissingSession(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	store.SetTeamRunSessionLiveness(stubSessionLiveness{live: map[string]bool{}})
	run := newRunWithSessions(t, store, "session-deleted", "pf-missing-session")

	report, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		RunID:       run.ID,
	})
	require.NoError(t, err)
	require.NotNil(t, report)
	assert.False(t, report.Ready, "preflight must not report ready for a dead session binding")
	assert.Greater(t, report.BlockerCount, 0)
	var found bool
	for _, finding := range report.Findings {
		if finding.Code == PreflightCodeTeammateSessionMissing && finding.Severity == PreflightSeverityBlocker {
			found = true
		}
	}
	assert.True(t, found, "expected a teammate_session_missing blocker, got %+v", report.Findings)
}

// Start must refuse the same dead binding instead of creating a terminal Run.
func TestTeamRunStartRejectsMissingSession(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	store.SetTeamRunSessionLiveness(stubSessionLiveness{live: map[string]bool{}})
	run := newRunWithSessions(t, store, "session-deleted", "start-missing-session")

	_, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "start-missing-session-1",
		RequestID:       "start-request-missing-session",
	})
	require.Error(t, err)
	var blocked *TeamRunPreflightBlockedError
	require.True(t, errors.As(err, &blocked), "want TeamRunPreflightBlockedError, got %v", err)

	// The draft must remain startable after the binding is fixed.
	reloaded, getErr := store.GetTeamRun(ctx, "owner-a", run.ID)
	require.NoError(t, getErr)
	require.Equal(t, TeamRunStatusDraft, reloaded.Status)
}

// With a live session the Run still preflights ready and starts normally.
func TestTeamRunPreflightAllowsLiveSession(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	store.SetTeamRunSessionLiveness(stubSessionLiveness{live: map[string]bool{"session-live": true}})
	run := newRunWithSessions(t, store, "session-live", "pf-live-session")

	report, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		RunID:       run.ID,
	})
	require.NoError(t, err)
	require.NotNil(t, report)
	assert.True(t, report.Ready, "live session must stay ready, findings=%+v", report.Findings)
	assert.Zero(t, report.BlockerCount)

	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "start-live-session-1",
		RequestID:       "start-request-live",
	})
	require.NoError(t, err)
	require.Equal(t, TeamRunStatusActive, started.Status)
}

// A published Blueprint is a role template, not a set of pre-created runtime
// sessions. Start must materialize the missing worker binding before running
// the same preflight that protects the draft from being consumed on failure.
func TestTeamRunStartMaterializesMissingMemberSession(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	provisionCalls := 0
	store.SetTeamRunSessionProvisioner(TeamRunSessionProvisionerFunc(
		func(_ context.Context, request TeamRunSessionProvisionRequest) (string, error) {
			provisionCalls++
			return "session-" + request.MemberKey, nil
		},
	))
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "materialize a worker",
		Config: json.RawMessage(`{
			"members":[{"id":"worker","role":"reviewer","state":"idle"}],
			"tasks":[{"id":"task-1","title":"Review","goal":"review the change","assignee":"worker"}]
		}`),
		IdempotencyKey: "materialize-worker",
	})
	require.NoError(t, err)

	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "start-materialize-worker",
		RequestID:       "start-materialize-worker-request",
	})
	require.NoError(t, err)
	require.Equal(t, TeamRunStatusActive, started.Status)

	reloaded, err := store.GetTeamRun(ctx, "owner-a", run.ID)
	require.NoError(t, err)
	require.Equal(t, int64(3), reloaded.Version, "binding must advance the draft version before Start")
	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(reloaded.Snapshot, &envelope))
	var config struct {
		Members []struct {
			ID        string `json:"id"`
			SessionID string `json:"session_id"`
		} `json:"members"`
	}
	require.NoError(t, json.Unmarshal(envelope.Config, &config))
	require.Len(t, config.Members, 1)
	assert.Equal(t, "session-worker", config.Members[0].SessionID)

	replayed, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "start-materialize-worker",
		RequestID:       "start-materialize-worker-request",
	})
	require.NoError(t, err)
	require.Equal(t, started.ID, replayed.ID)
	assert.Equal(t, 1, provisionCalls, "replay must reuse the persisted session bindings")
}
