package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// A Team Run may legitimately assign work to the lead role. The snapshot
// stores the lead session in lead_session_id rather than a members entry, so
// projection must still expose a stable lead teammate for that assignee.
func TestTeamRunPreflightAndStartAcceptLeadAssignedTasks(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "coordinate and execute a bounded review",
		Config: json.RawMessage(`{
			"lead_session_id": "lead-session",
			"members": [
				{"id": "worker", "role": "worker", "session_id": "worker-session", "state": "idle"}
			],
			"tasks": [
				{"id": "plan", "title": "Plan", "goal": "plan the work", "assignee": "lead"},
				{"id": "work", "title": "Work", "goal": "do the work", "assignee": "worker"}
			],
			"dependencies": [{"task": "work", "depends_on": "plan"}]
		}`),
		IdempotencyKey: "lead-assigned-run",
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), run.Version)

	report, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		RunID:       run.ID,
	})
	require.NoError(t, err)
	require.True(t, report.Ready, "blockers: %+v", report.Blockers)
	require.Empty(t, report.Blockers)

	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "start-lead-assigned-run",
		RequestID:       "start-lead-assigned-request",
	})
	require.NoError(t, err)
	require.NotNil(t, started)
	require.Equal(t, TeamRunStatusActive, started.Status)
	require.Equal(t, TeamRunPhaseRunning, started.Phase)

	teammates, err := store.ListTeammates(ctx, started.LegacyTeamID)
	require.NoError(t, err)
	require.Len(t, teammates, 2, "lead must be projected alongside the worker")

	leadFound := false
	for _, teammate := range teammates {
		if teammate.ID == "lead" || teammate.Name == "Lead" {
			leadFound = true
			require.Equal(t, "lead", teammate.Profile)
		}
	}
	require.True(t, leadFound, "projected teammates: %+v", teammates)

	tasks, err := store.ListTasks(ctx, TaskFilter{TeamID: started.LegacyTeamID})
	require.NoError(t, err)
	require.Len(t, tasks, 2)
}

func TestCreateTeamRunDraftUsesSourceSessionAsLeadSession(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		SourceSessionID: "session-chat",
		Goal:            "review from chat",
		Config: json.RawMessage(`{
			"members": [
				{"id": "worker", "role": "worker", "session_id": "worker-session", "state": "idle"}
			],
			"tasks": [
				{"id": "work", "title": "Work", "goal": "do the work", "assignee": "worker"}
			]
		}`),
		IdempotencyKey: "source-session-lead",
	})
	require.NoError(t, err)

	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(run.Snapshot, &envelope))
	var runtimeConfig map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(envelope.Config, &runtimeConfig))
	require.Equal(t, `"session-chat"`, string(runtimeConfig["lead_session_id"]))

	slots, err := teamRunSessionSlots(run.Snapshot)
	require.NoError(t, err)
	for _, slot := range slots {
		require.NotEqual(t, "lead_session_id", slot.Path,
			"the source chat session is already the lead and must not be provisioned twice")
	}
}

type cleanupRecordingProvisioner struct {
	mu       sync.Mutex
	created  int
	failAt   int
	released []string
}

func (p *cleanupRecordingProvisioner) ProvisionTeamRunSession(
	ctx context.Context,
	request TeamRunSessionProvisionRequest,
) (string, error) {
	result, err := p.ProvisionTeamRunSessionWithResult(ctx, request)
	return result.SessionID, err
}

func (p *cleanupRecordingProvisioner) ProvisionTeamRunSessionWithResult(
	_ context.Context,
	_ TeamRunSessionProvisionRequest,
) (TeamRunSessionProvisionResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.created++
	if p.failAt > 0 && p.created >= p.failAt {
		return TeamRunSessionProvisionResult{}, errors.New("provision failed")
	}
	return TeamRunSessionProvisionResult{
		SessionID: fmt.Sprintf("session-%d", p.created),
		Created:   true,
	}, nil
}

func (p *cleanupRecordingProvisioner) ReleaseTeamRunSession(_ context.Context, sessionID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.released = append(p.released, sessionID)
	return nil
}

func TestStartTeamRunCleansCreatedSessionsWhenProvisioningFails(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	provisioner := &cleanupRecordingProvisioner{failAt: 2}
	store.SetTeamRunSessionProvisioner(provisioner)

	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "cleanup partial provisioning",
		Config: json.RawMessage(`{
			"members": [
				{"id": "one", "role": "one"},
				{"id": "two", "role": "two"}
			],
			"tasks": [
				{"id": "work", "title": "Work", "goal": "work", "assignee": "one"}
			]
		}`),
		IdempotencyKey: "cleanup-partial-provisioning",
	})
	require.NoError(t, err)

	_, err = store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "cleanup-partial-start",
		RequestID:       "cleanup-partial-request",
	})
	require.Error(t, err)
	require.Equal(t, []string{"session-1"}, provisioner.released)
}

type casConflictProvisioner struct {
	store    *SQLiteStore
	runID    string
	released []string
}

func (p *casConflictProvisioner) ProvisionTeamRunSession(
	ctx context.Context,
	request TeamRunSessionProvisionRequest,
) (string, error) {
	result, err := p.ProvisionTeamRunSessionWithResult(ctx, request)
	return result.SessionID, err
}

func (p *casConflictProvisioner) ProvisionTeamRunSessionWithResult(
	ctx context.Context,
	_ TeamRunSessionProvisionRequest,
) (TeamRunSessionProvisionResult, error) {
	current, err := p.store.GetTeamRun(ctx, "owner-a", p.runID)
	if err != nil {
		return TeamRunSessionProvisionResult{}, err
	}
	_, err = p.store.BindTeamRunSessions(ctx, TeamRunSessionBindingRequest{
		OwnerID:          "owner-a",
		WorkspaceID:      "workspace-a",
		RunID:            p.runID,
		ExpectedVersion:  current.Version,
		SnapshotChecksum: current.SnapshotChecksum,
		Bindings: []TeamRunSessionBinding{{
			SlotPath:  "members[0]",
			SessionID: "winning-session",
			MemberKey: "one",
		}},
	})
	if err != nil {
		return TeamRunSessionProvisionResult{}, err
	}
	return TeamRunSessionProvisionResult{SessionID: "losing-session", Created: true}, nil
}

func (p *casConflictProvisioner) ReleaseTeamRunSession(_ context.Context, sessionID string) error {
	p.released = append(p.released, sessionID)
	return nil
}

func TestStartTeamRunCleansCreatedSessionsWhenBindingCASLoses(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "cleanup CAS loser",
		Config: json.RawMessage(`{
			"members": [{"id": "one", "role": "one"}],
			"tasks": [{"id": "work", "title": "Work", "goal": "work", "assignee": "one"}]
		}`),
		IdempotencyKey: "cleanup-cas-loser",
	})
	require.NoError(t, err)
	provisioner := &casConflictProvisioner{store: store, runID: run.ID}
	store.SetTeamRunSessionProvisioner(provisioner)

	_, err = store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "cleanup-cas-start",
		RequestID:       "cleanup-cas-request",
	})
	require.Error(t, err)
	require.Equal(t, []string{"losing-session"}, provisioner.released)
}
