package team

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func composerProposalTestBlueprint() TeamTemplateConfig {
	return TeamTemplateConfig{
		SchemaVersion: 1,
		TemplateKey:   "composer-team",
		Name:          "Composer Team",
		Description:   "A reviewable team proposal.",
		GoalTemplate:  "{{user_goal}}",
		Lead:          validEmbeddedRole("Engineering Lead"),
		Members: []TeamTemplateMember{{
			MemberKey:          "backend",
			DisplayName:        "Backend Engineer",
			Role:               validEmbeddedRole("Backend Engineer"),
			Capacity:           1,
			TaskAssignmentMode: "role-match",
			Enabled:            true,
		}},
		PlanningMode: TeamTemplatePlanningModeGoalDriven,
		Limits:       TeamTemplateLimits{MaxTeammates: 2, MaxTasks: 30, MaxReplanCycles: 1},
	}
}

func composerProposalTestProvenance() ComposerProvenance {
	return ComposerProvenance{
		RequestID:       "compose-request-1",
		Adapter:         "llm-tool-free-v1",
		LeadSessionID:   "lead-session-1",
		Provider:        "provider-1",
		Model:           "model-1",
		ReasoningEffort: "medium",
	}
}

func TestParseComposerProposalTextInjectsServerEnvelope(t *testing.T) {
	provenance := composerProposalTestProvenance()
	body := ComposerProposal{
		Template: composerProposalTestBlueprint(),
		RoleSuggestions: []ComposerRoleSuggestion{{
			Role:        "backend",
			MemberKey:   "backend",
			DisplayName: "Backend Engineer",
			Rationale:   "Owns backend implementation.",
		}},
		Risks: []ComposerProposalFinding{{
			Path: "template", Code: "review_scope", Message: "Scope is bounded.", Severity: "info",
		}},
	}
	raw, err := json.Marshal(body)
	require.NoError(t, err)

	canonical, proposal, findings := ParseComposerProposalText("```json\n"+string(raw)+"\n```", provenance)
	require.Empty(t, findings)
	require.NotNil(t, canonical)
	require.Equal(t, ComposerProposalSchemaVersion, proposal.SchemaVersion)
	require.Equal(t, provenance, proposal.Provenance)
	require.Equal(t, ComposerProposalContentHash(proposal), proposal.ContentHash)
	require.Equal(t, proposal.Template.TemplateKey, "composer-team")

	// Server-owned fields override values that happened to be present in the
	// model output.
	spoofed := provenance
	spoofed.RequestID = "model-spoof"
	rawWithSpoofed := map[string]interface{}{
		"schema_version": 99,
		"template":       composerProposalTestBlueprint(),
		"provenance":     spoofed,
		"content_hash":   "0000000000000000000000000000000000000000000000000000000000000000",
	}
	spoofedRaw, err := json.Marshal(rawWithSpoofed)
	require.NoError(t, err)
	canonical, proposal, findings = ParseComposerProposalText(string(spoofedRaw), provenance)
	require.Empty(t, findings)
	require.NotNil(t, canonical)
	require.Equal(t, provenance, proposal.Provenance)
	require.Equal(t, ComposerProposalContentHash(proposal), proposal.ContentHash)
}

func TestParseComposerProposalTextRejectsMalformedOutputs(t *testing.T) {
	provenance := composerProposalTestProvenance()
	for _, tc := range []struct {
		name string
		text string
		code string
	}{
		{name: "empty", text: "   ", code: "empty_response"},
		{name: "prose", text: "Here is the proposal: {not json}", code: "invalid_object"},
		{name: "unclosed fence", text: "```json\n{}", code: "invalid_object"},
		{name: "trailing prose after fence", text: "```json\n{}\n```\nextra", code: "invalid_object"},
		{
			name: "duplicate field",
			text: `{"template":{},"template":{},"schema_version":1}`,
			code: "duplicate_field",
		},
		{
			name: "unknown field",
			text: `{"template":{},"future_field":true}`,
			code: "unknown_field",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			canonical, _, findings := ParseComposerProposalText(tc.text, provenance)
			require.Nil(t, canonical)
			require.NotEmpty(t, findings)
			require.Equal(t, tc.code, findings[0].Code)
		})
	}

	// A well-formed JSON object that violates the Blueprint contract returns
	// normalized structural findings instead of panicking or persisting.
	invalid := ComposerProposal{Template: TeamTemplateConfig{
		SchemaVersion: 1,
		TemplateKey:   "bad",
		Name:          "Bad",
		GoalTemplate:  "{{user_goal}}",
		Lead:          validEmbeddedRole("Lead"),
		Limits:        TeamTemplateLimits{MaxTeammates: 1, MaxTasks: 1},
	}}
	raw, err := json.Marshal(invalid)
	require.NoError(t, err)
	canonical, _, findings := ParseComposerProposalText(string(raw), provenance)
	require.Nil(t, canonical)
	require.NotEmpty(t, findings)
}

func TestComposerProposalTestFixtureIsStructurallyValid(t *testing.T) {
	proposal := ComposerProposal{
		SchemaVersion: ComposerProposalSchemaVersion,
		Template:      composerProposalTestBlueprint(),
		Provenance:    composerProposalTestProvenance(),
	}
	raw, err := json.Marshal(proposal)
	require.NoError(t, err)
	_, normalized, findings := ValidateComposerProposalJSON(raw)
	require.Len(t, findings, 1)
	require.Equal(t, "invalid_content_hash", findings[0].Code)
	normalized.ContentHash = ComposerProposalContentHash(normalized)
	raw, err = json.Marshal(normalized)
	require.NoError(t, err)
	_, verified, findings := ValidateComposerProposalJSON(raw)
	require.Empty(t, findings)
	require.Equal(t, normalized.ContentHash, verified.ContentHash)
}
