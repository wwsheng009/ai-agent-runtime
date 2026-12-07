package team

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSQLiteTeamRunDraftStoresEffectiveSettingsAndProjectsLimits(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		Goal:           "Apply frozen settings",
		IdempotencyKey: "effective-settings-run",
		Config: json.RawMessage(`{
			"strategy":"manual",
			"members":[{"id":"lead","name":"Lead","session_id":"session-lead","state":"idle"}],
			"tasks":[{"id":"task-1","title":"Work","goal":"Do the work","assignee":"lead"}],
			"policy":{"failure_handling":{"max_retries":1},"collaboration":{"mailbox_broadcast_allowed":false}},
			"preferences":{"execution":{"max_concurrency":2,"max_writers":1}}
		}`),
	})
	require.NoError(t, err)
	require.NotNil(t, run)
	assert.Equal(t, TeamRunSnapshotSchemaVersion, run.SnapshotSchema)

	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(run.Snapshot, &envelope))
	require.NotNil(t, envelope.EffectiveSettings)
	require.NotNil(t, envelope.EffectiveSettings.Team.Preferences.Execution)
	require.NotNil(t, envelope.EffectiveSettings.Team.Preferences.Execution.MaxConcurrency)
	assert.Equal(t, 2, *envelope.EffectiveSettings.Team.Preferences.Execution.MaxConcurrency)
	require.NotNil(t, envelope.EffectiveSettings.Team.Policy.FailureHandling)
	require.NotNil(t, envelope.EffectiveSettings.Team.Policy.FailureHandling.MaxRetries)
	assert.Equal(t, 1, *envelope.EffectiveSettings.Team.Policy.FailureHandling.MaxRetries)
	assert.NotEmpty(t, envelope.EffectiveSettingsHash)
	assert.Equal(t, EffectiveTeamRunSettingsHash(envelope.EffectiveSettings), envelope.EffectiveSettingsHash)

	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "start-effective-settings-run",
	})
	require.NoError(t, err)
	require.NotNil(t, started)
	legacy, err := store.GetTeam(ctx, started.LegacyTeamID)
	require.NoError(t, err)
	require.NotNil(t, legacy)
	assert.Equal(t, 0, legacy.MaxTeammates, "max_concurrency must not rewrite roster capacity")
	assert.Equal(t, 2, legacy.MaxConcurrency)
	assert.Equal(t, 1, legacy.MaxWriters)

	settings, err := store.TeamRunEffectiveSettingsForLegacyTeam(ctx, started.LegacyTeamID)
	require.NoError(t, err)
	require.NotNil(t, settings)
	require.NotNil(t, settings.Team.Policy.Collaboration)
	require.NotNil(t, settings.Team.Policy.Collaboration.MailboxBroadcastAllowed)
	assert.False(t, *settings.Team.Policy.Collaboration.MailboxBroadcastAllowed)
}

func TestSQLiteTeamRunSnapshotKeepsSchemaV1Readable(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		Goal:           "Legacy snapshot",
		IdempotencyKey: "legacy-snapshot-run",
		Config: json.RawMessage(`{
			"members":[{"id":"lead","session_id":"session-lead","state":"idle"}],
			"tasks":[{"id":"task-1","title":"Work","goal":"Do the work","assignee":"lead"}]
		}`),
	})
	require.NoError(t, err)
	require.NotNil(t, run)

	var envelope map[string]interface{}
	require.NoError(t, json.Unmarshal(run.Snapshot, &envelope))
	envelope["schema_version"] = 1
	delete(envelope, "effective_settings")
	delete(envelope, "effective_settings_hash")
	v1Snapshot, err := json.Marshal(envelope)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		UPDATE team_runs
		SET snapshot_schema_version = 1, config_snapshot_json = ?, snapshot_checksum = ?
		WHERE owner_id = ? AND id = ?
	`, string(v1Snapshot), digestTeamResource(v1Snapshot), run.OwnerID, run.ID)
	require.NoError(t, err)

	reloaded, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
	require.NoError(t, err)
	require.NotNil(t, reloaded)
	assert.Equal(t, 1, reloaded.SnapshotSchema)
}
