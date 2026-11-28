package team

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultTeamPolicyAndPreferencesAreIndependent(t *testing.T) {
	policy := DefaultTeamPolicy()
	preferences := DefaultTeamPreferences()

	*policy.Quality.RequireEvidenceForCompletion = false
	policy.Quality.ReviewSeverityLevels[0] = "low"
	*preferences.Execution.MaxConcurrency = 99

	otherPolicy := DefaultTeamPolicy()
	otherPreferences := DefaultTeamPreferences()
	assert.True(t, *otherPolicy.Quality.RequireEvidenceForCompletion)
	assert.Equal(t, []string{"critical", "high", "medium", "low"}, otherPolicy.Quality.ReviewSeverityLevels)
	assert.Equal(t, 4, *otherPreferences.Execution.MaxConcurrency)
}

func TestMergeTeamPoliciesUsesStricterConstraintsAndIsDeterministic(t *testing.T) {
	runtime := TeamPolicy{
		Collaboration: &TeamCollaborationPolicy{
			PeerContact:             "never",
			MailboxBroadcastAllowed: boolPointer(false),
		},
		Quality: &TeamQualityPolicy{
			ReviewRequiredForCodeChanges: boolPointer(true),
		},
		FailureHandling: &TeamFailureHandlingPolicy{
			MaxRetries:          intPointer(5),
			RetryRequiresReason: boolPointer(true),
		},
	}
	team := TeamPolicy{
		Collaboration: &TeamCollaborationPolicy{
			PeerContact:             "proactive",
			MailboxBroadcastAllowed: boolPointer(true),
		},
		Quality: &TeamQualityPolicy{
			ReviewSeverityLevels: []string{"high", "critical"},
		},
		FailureHandling: &TeamFailureHandlingPolicy{
			MaxRetries: intPointer(2),
		},
	}
	profile := TeamPolicy{
		Quality: &TeamQualityPolicy{
			ReviewRequiredForCodeChanges: boolPointer(false),
		},
		FailureHandling: &TeamFailureHandlingPolicy{
			RetryRequiresReason: boolPointer(false),
		},
	}

	got, err := MergeTeamPolicies(runtime, team, profile)
	require.NoError(t, err)
	assert.Equal(t, "never", got.Collaboration.PeerContact)
	assert.False(t, *got.Collaboration.MailboxBroadcastAllowed)
	assert.True(t, *got.Quality.ReviewRequiredForCodeChanges)
	assert.Equal(t, []string{"critical", "high"}, got.Quality.ReviewSeverityLevels)
	assert.Equal(t, 2, *got.FailureHandling.MaxRetries)
	assert.True(t, *got.FailureHandling.RetryRequiresReason)

	again, err := MergeTeamPolicies(runtime, team, profile)
	require.NoError(t, err)
	assert.Equal(t, got, again)
}

func TestMergeTeamPoliciesRejectsUnrankedConflictResolutionStrategies(t *testing.T) {
	_, err := MergeTeamPolicies(
		TeamPolicy{
			ConflictResolution: &TeamConflictResolutionPolicy{
				Strategy: "consensus_after_evidence",
			},
		},
		TeamPolicy{
			ConflictResolution: &TeamConflictResolutionPolicy{
				Strategy: "first_reported_wins",
			},
		},
	)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrTeamPolicyPreferencesInvalid))
	var validationErr *TeamPolicyPreferencesValidationError
	require.ErrorAs(t, err, &validationErr)
	assert.Equal(t, "policy.conflict_resolution.strategy", validationErr.Field)
}

func TestMergeTeamPreferencesOverlaysSpecificLayersWithoutMutatingInputs(t *testing.T) {
	global := TeamPreferences{
		Execution: &TeamExecutionPreferences{
			MaxConcurrency: intPointer(8),
			MaxWriters:     intPointer(4),
		},
		Model: &TeamModelPreferences{
			Provider: stringPointer("global-provider"),
		},
	}
	run := TeamPreferences{
		Execution: &TeamExecutionPreferences{
			MaxWriters: intPointer(2),
		},
		Model: &TeamModelPreferences{
			Model: stringPointer("run-model"),
		},
	}
	beforeGlobal := cloneTeamPreferences(global)
	beforeRun := cloneTeamPreferences(run)

	got, err := MergeTeamPreferences(global, run)
	require.NoError(t, err)
	assert.Equal(t, 8, *got.Execution.MaxConcurrency)
	assert.Equal(t, 2, *got.Execution.MaxWriters)
	assert.Equal(t, "global-provider", *got.Model.Provider)
	assert.Equal(t, "run-model", *got.Model.Model)
	assert.Equal(t, beforeGlobal, global)
	assert.Equal(t, beforeRun, run)

	*got.Execution.MaxConcurrency = 1
	*got.Model.Provider = "changed"
	assert.Equal(t, 8, *global.Execution.MaxConcurrency)
	assert.Equal(t, "global-provider", *global.Model.Provider)
}

func TestResolveTeamEffectiveSettingsDoesNotTreatRunOrTaskPreferencesAsPolicy(t *testing.T) {
	settings, err := ResolveTeamEffectiveSettings(TeamSettingsLayers{
		GlobalPolicy: TeamPolicy{
			Quality: &TeamQualityPolicy{
				RequireEvidenceForCompletion: boolPointer(true),
			},
		},
		TeamPolicy: TeamPolicy{
			Quality: &TeamQualityPolicy{
				RequireEvidenceForCompletion: boolPointer(false),
			},
		},
		RunOverrides: TeamPreferences{
			Execution: &TeamExecutionPreferences{
				MaxConcurrency: intPointer(12),
			},
		},
		TaskOverrides: TeamPreferences{
			Execution: &TeamExecutionPreferences{
				MaxConcurrency: intPointer(3),
			},
		},
	})
	require.NoError(t, err)
	assert.True(t, *settings.Policy.Quality.RequireEvidenceForCompletion)
	assert.Equal(t, 3, *settings.Preferences.Execution.MaxConcurrency)
}

func TestExplicitPolicyUsesDefaultsOnlyForUnspecifiedFields(t *testing.T) {
	policy, err := MergeTeamPolicies(TeamPolicy{
		Quality: &TeamQualityPolicy{
			ReviewRequiredForCodeChanges: boolPointer(false),
		},
	})
	require.NoError(t, err)
	assert.False(t, *policy.Quality.ReviewRequiredForCodeChanges)
	assert.True(t, *policy.Quality.RequireEvidenceForCompletion)
	assert.Equal(t, "lead_decides_after_evidence", policy.ConflictResolution.Strategy)
}

func TestNormalizeTeamPolicyAndPreferencesJSON(t *testing.T) {
	policy, err := NormalizeTeamPolicyJSON(json.RawMessage(`{
		"quality": {"review_severity_levels": ["medium", "critical", "medium"]},
		"failure_handling": {"max_retries": 3}
	}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"quality": {"review_severity_levels": ["critical", "medium"]},
		"failure_handling": {"max_retries": 3}
	}`, string(policy))

	preferences, err := NormalizeTeamPreferencesJSON(json.RawMessage(`{
		"execution": {"mode": " sequential ", "max_concurrency": 4, "max_writers": 2},
		"model": {"provider": " provider-a "}
	}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"execution": {"mode": "sequential", "max_concurrency": 4, "max_writers": 2},
		"model": {"provider": "provider-a"}
	}`, string(preferences))
}

func TestNormalizeTeamSettingsRejectsUnknownFieldsAndInvalidRanges(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
	}{
		{
			name: "unknown policy field",
			raw:  `{"quality":{"unexpected":true}}`,
		},
		{
			name: "invalid enum",
			raw:  `{"execution":{"mode":"burst"}}`,
		},
		{
			name: "writers exceed concurrency",
			raw:  `{"execution":{"max_concurrency":2,"max_writers":3}}`,
		},
		{
			name: "invalid budget",
			raw:  `{"budget":{"token_budget":0}}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var err error
			if test.name == "unknown policy field" {
				_, err = NormalizeTeamPolicyJSON(json.RawMessage(test.raw))
			} else {
				_, err = NormalizeTeamPreferencesJSON(json.RawMessage(test.raw))
			}
			require.Error(t, err)
			assert.True(t, errors.Is(err, ErrTeamPolicyPreferencesInvalid))
			var validationErr *TeamPolicyPreferencesValidationError
			require.ErrorAs(t, err, &validationErr)
			assert.NotEmpty(t, validationErr.Field)
		})
	}
}

func TestNormalizeTeamProductConfigJSONPreservesLegacyFieldsAndValidatesSections(t *testing.T) {
	legacy := json.RawMessage(`{"members":[{"id":"member-1"}],"strategy":"manual"}`)
	legacyCanonical, err := NormalizeTeamProductConfigJSON(legacy, 1<<20)
	require.NoError(t, err)
	assert.JSONEq(t, string(legacy), string(legacyCanonical))

	config, err := NormalizeTeamProductConfigJSON(json.RawMessage(`{
		"strategy":"manual",
		"policy":{"quality":{"require_evidence_for_completion":true}},
		"preferences":{"execution":{"max_concurrency":3}}
	}`), 1<<20)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"strategy":"manual",
		"policy":{"quality":{"require_evidence_for_completion":true}},
		"preferences":{"execution":{"max_concurrency":3}}
	}`, string(config))

	_, err = NormalizeTeamProductConfigJSON(json.RawMessage(`{
		"preferences":{"execution":{"max_writers":4,"max_concurrency":2}}
	}`), 1<<20)
	require.ErrorIs(t, err, ErrTeamResourceInvalid)
}

func TestMergeTeamPoliciesDoesNotMutateInputSlicesOrPointers(t *testing.T) {
	severityLevels := []string{" medium ", "critical"}
	maxRetries := 3
	input := TeamPolicy{
		Quality:         &TeamQualityPolicy{ReviewSeverityLevels: severityLevels},
		FailureHandling: &TeamFailureHandlingPolicy{MaxRetries: &maxRetries},
	}
	before := cloneTeamPolicy(input)
	_, err := MergeTeamPolicies(input)
	require.NoError(t, err)
	assert.Equal(t, before, input)
	assert.Equal(t, []string{" medium ", "critical"}, severityLevels)
	assert.Equal(t, 3, maxRetries)
}
