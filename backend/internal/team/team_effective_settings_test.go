package team

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
)

func TestBuildTeamRunEffectiveSettingsMergesBlueprintRoleAndRunLayers(t *testing.T) {
	provider := "role-provider"
	modelName := "role-model"
	blueprint := &TeamTemplateConfig{
		Policy: json.RawMessage(`{
			"failure_handling":{"max_retries":2},
			"collaboration":{"mailbox_broadcast_allowed":false}
		}`),
		Preferences: json.RawMessage(`{
			"execution":{"max_concurrency":4,"max_writers":2}
		}`),
		Lead: validEmbeddedRole("Lead"),
		Members: []TeamTemplateMember{{
			MemberKey:   "backend",
			DisplayName: "Backend",
			Role: agentdef.RoleSpec{
				SchemaVersion: agentdef.RoleSpecSchemaVersion,
				Name:          "Backend",
				ModelPreference: &agentdef.RoleSpecModelPreference{
					Provider: &provider,
					Model:    &modelName,
				},
				ReviewPolicy: &agentdef.RoleSpecReviewPolicy{EvidenceRequired: true},
			},
			Capacity:           1,
			TaskAssignmentMode: "role-match",
			Enabled:            true,
		}},
	}
	config := json.RawMessage(`{
		"members":[{"id":"backend","name":"Backend","session_id":"session-1"}],
		"preferences":{"execution":{"max_concurrency":2}}
	}`)

	settings, err := BuildTeamRunEffectiveSettings(TeamRunEffectiveSettingsInput{
		Template: blueprint,
		Config:   config,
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
	assert.Equal(t, "Backend", settings.Members[0].RoleName)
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
	teamRecord := &RunRecord{MaxTeammates: 8, MaxWriters: 6}
	ApplyTeamRunEffectiveSettingsLimits(teamRecord, settings)
	assert.Equal(t, 8, teamRecord.MaxTeammates, "roster capacity must not be rewritten by concurrency")
	assert.Equal(t, 3, teamRecord.MaxConcurrency)
	assert.Equal(t, 3, teamRecord.MaxWriters, "writer limit is clamped to max_concurrency")
}

func TestTeamTemplateConfigFromJSONIgnoresLegacyConfigAndRejectsInvalidBlueprint(t *testing.T) {
	blueprint, canonical, err := TeamTemplateConfigFromJSON(json.RawMessage(`{"members":[{"id":"legacy"}]}`))
	require.NoError(t, err)
	assert.Nil(t, blueprint)
	assert.Nil(t, canonical)

	_, _, err = TeamTemplateConfigFromJSON(json.RawMessage(`{
		"schema_version":1,
		"template_key":"invalid",
		"name":"Invalid"
	}`))
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTeamTemplateConfigInvalid)
}
