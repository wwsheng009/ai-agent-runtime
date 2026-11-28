package team

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeTeammateProfileJSONCanonicalizesV1Profile(t *testing.T) {
	raw := json.RawMessage(`{
		"schema_version": 1,
		"profile_key": " backend-engineer ",
		"name": " Backend Engineer ",
		"description": " Implements backend services ",
		"role_prompt": " You implement bounded backend changes. ",
		"responsibilities": ["API implementation", "testing"],
		"expertise": ["Go", "SQL"],
	"working_style": {"approach": "inspect-before-edit"},
		"decision_policy": [" Follow existing architecture "],
		"output_contract": {"required_sections": ["Summary"], "format": "markdown"},
		"review_policy": {"self_review_required": true, "evidence_required": true},
		"tool_policy": {"allowlist": ["shell"], "inherit_team_policy": true},
		"skill_policy": {"mode": "auto"},
		"context_policy": {"include_task_context": true, "max_context_budget": 5000}
	}`)

	normalized, err := NormalizeTeammateProfileJSON(raw)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"schema_version": 1,
		"profile_key": "backend-engineer",
		"name": "Backend Engineer",
		"description": "Implements backend services",
		"role_prompt": "You implement bounded backend changes.",
		"responsibilities": ["API implementation", "testing"],
		"expertise": ["Go", "SQL"],
		"working_style": {"approach": "inspect-before-edit"},
		"decision_policy": ["Follow existing architecture"],
		"output_contract": {"required_sections": ["Summary"], "format": "markdown"},
		"review_policy": {"self_review_required": true, "evidence_required": true},
		"tool_policy": {"allowlist": ["shell"], "inherit_team_policy": true},
		"skill_policy": {"mode": "auto"},
		"context_policy": {"include_task_context": true, "max_context_budget": 5000}
	}`, string(normalized))
}

func TestNormalizeTeammateProfileJSONRejectsUnknownFieldsAndTrailingJSON(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{
			name: "unknown field",
			raw:  `{"schema_version":1,"profile_key":"qa","name":"QA","unexpected":true}`,
		},
		{
			name: "trailing json",
			raw:  `{"schema_version":1,"profile_key":"qa","name":"QA"} {}`,
		},
		{
			name: "non object",
			raw:  `[]`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := NormalizeTeammateProfileJSON(json.RawMessage(test.raw))
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrTeammateProfileInvalid)
		})
	}
}

func TestTeammateProfileExampleUsesTheV1Contract(t *testing.T) {
	path := filepath.Join("..", "..", "..", "docs", "architecture", "examples", "team-profile-backend-engineer-v1.json")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)

	normalized, err := NormalizeTeammateProfileJSON(raw)
	require.NoError(t, err)
	assert.JSONEq(t, string(raw), string(normalized))
}

func TestValidateTeammateProfileReportsFieldAndRejectsUnsafeConfiguration(t *testing.T) {
	profile := TeammateProfile{
		SchemaVersion: TeammateProfileSchemaVersion,
		ProfileKey:    "qa-engineer",
		Name:          "QA Engineer",
		ToolPolicy: &TeammateProfileToolPolicy{
			Allowlist: []string{"shell"},
			Denylist:  []string{"SHELL"},
		},
	}
	err := ValidateTeammateProfile(profile)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTeammateProfileInvalid)
	var fieldErr *TeammateProfileValidationError
	require.True(t, errors.As(err, &fieldErr))
	assert.Equal(t, "tool_policy", fieldErr.Field)
}

func TestValidateTeammateProfileRequiresPublishedSchemaFields(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*TeammateProfile)
		field  string
	}{
		{
			name:   "schema version",
			mutate: func(profile *TeammateProfile) { profile.SchemaVersion = 2 },
			field:  "schema_version",
		},
		{
			name:   "profile key",
			mutate: func(profile *TeammateProfile) { profile.ProfileKey = "Backend Engineer" },
			field:  "profile_key",
		},
		{
			name:   "name",
			mutate: func(profile *TeammateProfile) { profile.Name = "" },
			field:  "name",
		},
		{
			name: "skill mode",
			mutate: func(profile *TeammateProfile) {
				profile.SkillPolicy = &TeammateProfileSkillPolicy{Mode: "custom-script"}
			},
			field: "skill_policy.mode",
		},
		{
			name: "context budget",
			mutate: func(profile *TeammateProfile) {
				budget := 0
				profile.ContextPolicy = &TeammateProfileContextPolicy{MaxContextBudget: &budget}
			},
			field: "context_policy.max_context_budget",
		},
		{
			name: "duplicate expertise",
			mutate: func(profile *TeammateProfile) {
				profile.Expertise = []string{"Go", " go "}
			},
			field: "expertise",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			profile := TeammateProfile{
				SchemaVersion: TeammateProfileSchemaVersion,
				ProfileKey:    "backend-engineer",
				Name:          "Backend Engineer",
			}
			test.mutate(&profile)
			err := ValidateTeammateProfile(profile)
			require.Error(t, err)
			var fieldErr *TeammateProfileValidationError
			require.ErrorAs(t, err, &fieldErr)
			assert.Equal(t, test.field, fieldErr.Field)
		})
	}
}
