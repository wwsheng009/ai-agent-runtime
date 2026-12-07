package team

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildTeamRunEffectiveSettingsMergesBlueprintProfileAndRunLayers(t *testing.T) {
	provider := "profile-provider"
	modelName := "profile-model"
	blueprint := &TeamBlueprint{
		Policy: json.RawMessage(`{
			"failure_handling":{"max_retries":2},
			"collaboration":{"mailbox_broadcast_allowed":false}
		}`),
		Preferences: json.RawMessage(`{
			"execution":{"max_concurrency":4,"max_writers":2}
		}`),
	}
	profileConfig := json.RawMessage(`{
		"schema_version":1,
		"profile_key":"backend",
		"name":"Backend",
		"model_preference":{"provider":"` + provider + `","model":"` + modelName + `"},
		"review_policy":{"evidence_required":true}
	}`)
	config := json.RawMessage(`{
		"members":[{"id":"backend","name":"Backend","profile":"backend","session_id":"session-1"}],
		"preferences":{"execution":{"max_concurrency":2}}
	}`)

	settings, err := BuildTeamRunEffectiveSettings(TeamRunEffectiveSettingsInput{
		Blueprint: blueprint,
		Config:    config,
		ResolvedProfiles: []TeamBlueprintResolvedProfileReference{{
			MemberKey:  "backend",
			ProfileKey: "backend",
			Version:    3,
			Config:     profileConfig,
		}},
	})
	require.NoError(t, err)
	require.NotNil(t, settings)
	require.NotNil(t, settings.Team.Preferences.Execution)
	require.NotNil(t, settings.Team.Preferences.Execution.MaxConcurrency)
	assert.Equal(t, 2, *settings.Team.Preferences.Execution.MaxConcurrency)
	require.NotNil(t, settings.Team.Policy.FailureHandling)
	require.NotNil(t, settings.Team.Policy.FailureHandling.MaxRetries)
	assert.Equal(t, 2, *settings.Team.Policy.FailureHandling.MaxRetries)
	require.NotNil(t, settings.Team.Policy.Collaboration)
	require.NotNil(t, settings.Team.Policy.Collaboration.MailboxBroadcastAllowed)
	assert.False(t, *settings.Team.Policy.Collaboration.MailboxBroadcastAllowed)

	member := TeamEffectiveSettingsForMember(settings, "backend")
	require.NotNil(t, member)
	assert.Equal(t, int64(3), settings.Members[0].ProfileVersion)
	require.NotNil(t, member.Preferences.Model)
	assert.Equal(t, provider, *member.Preferences.Model.Provider)
	assert.Equal(t, modelName, *member.Preferences.Model.Model)
	require.NotNil(t, member.Policy.Quality)
	require.NotNil(t, member.Policy.Quality.RequireEvidenceForCompletion)
	assert.True(t, *member.Policy.Quality.RequireEvidenceForCompletion)
	assert.NotEmpty(t, EffectiveTeamRunSettingsHash(settings))
	assert.Equal(t, EffectiveTeamRunSettingsHash(settings), EffectiveTeamRunSettingsHash(settings))
}

func TestApplyTeamRunEffectiveSettingsLimitsOnlyTightensLegacyLimits(t *testing.T) {
	maxConcurrency := 3
	maxWriters := 4
	settings := &TeamRunEffectiveSettings{
		SchemaVersion: TeamRunEffectiveSettingsSchemaVersion,
		Team: TeamEffectiveSettings{
			Preferences: TeamPreferences{
				Execution: &TeamExecutionPreferences{
					MaxConcurrency: &maxConcurrency,
					MaxWriters:     &maxWriters,
				},
			},
		},
	}
	teamRecord := &Team{MaxTeammates: 8, MaxWriters: 6}
	ApplyTeamRunEffectiveSettingsLimits(teamRecord, settings)
	assert.Equal(t, 8, teamRecord.MaxTeammates, "roster capacity must not be rewritten by concurrency")
	assert.Equal(t, 3, teamRecord.MaxConcurrency)
	assert.Equal(t, 3, teamRecord.MaxWriters, "writer limit is clamped to max_concurrency")
}

func TestTeamBlueprintFromConfigIgnoresLegacyConfigAndRejectsInvalidBlueprint(t *testing.T) {
	blueprint, canonical, err := TeamBlueprintFromConfig(json.RawMessage(`{"members":[{"id":"legacy"}]}`))
	require.NoError(t, err)
	assert.Nil(t, blueprint)
	assert.Nil(t, canonical)

	_, _, err = TeamBlueprintFromConfig(json.RawMessage(`{
		"schema_version":1,
		"blueprint_key":"invalid",
		"name":"Invalid"
	}`))
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTeamBlueprintInvalid)
}
