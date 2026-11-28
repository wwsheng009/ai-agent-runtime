package team

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestComposeTeamPromptIsDeterministicAndExplainsSources(t *testing.T) {
	provider := "profile-provider"
	model := "profile-model"
	teamProvider := "team-provider"
	teamModel := "team-model"
	tokenBudget := int64(1200)
	profileBudget := 900
	profile := TeammateProfile{
		SchemaVersion:    TeammateProfileSchemaVersion,
		ProfileKey:       "backend-engineer",
		Name:             "Backend Engineer",
		RolePrompt:       "Implement bounded backend changes and explain evidence.",
		Responsibilities: []string{"API implementation", "tests"},
		Expertise:        []string{"Go", "SQL"},
		WorkingStyle: &TeammateProfileWorkingStyle{
			Approach:  "inspect-before-edit",
			Verbosity: "normal",
			Autonomy:  "bounded",
		},
		DecisionPolicy: []string{"preserve existing contracts"},
		OutputContract: &TeammateProfileOutputContract{
			RequiredSections: []string{"Summary", "Verification"},
			Format:           "markdown",
		},
		ToolPolicy: &TeammateProfileToolPolicy{
			Allowlist:         []string{"shell"},
			InheritTeamPolicy: true,
		},
		SkillPolicy: &TeammateProfileSkillPolicy{
			Mode:      "preferred",
			Preferred: []string{"go-testing"},
			Required:  []string{"repo-inspection"},
		},
		ModelPreference: &TeammateProfileModelPreference{
			Provider:        &provider,
			Model:           &model,
			ReasoningEffort: stringPointer("high"),
		},
		ContextPolicy: &TeammateProfileContextPolicy{
			IncludeTaskContext: true,
			MaxContextBudget:   &profileBudget,
		},
	}
	policy := TeamPolicy{
		Quality: &TeamQualityPolicy{
			RequireEvidenceForCompletion: boolPointer(true),
		},
	}
	preferences := TeamPreferences{
		Model: &TeamModelPreferences{
			Provider: &teamProvider,
			Model:    &teamModel,
		},
		Budget: &TeamBudgetPreferences{
			TokenBudget: &tokenBudget,
		},
	}
	input := TeamPromptCompositionInput{
		Goal:                 "Ship the backend change safely.",
		TeamInstructions:     "Keep the patch bounded and report verification evidence.",
		Policy:               &policy,
		Preferences:          &preferences,
		Profile:              &profile,
		ProfileSource:        "team_profile.version",
		ProfileVersion:       2,
		ProfileVersionPinned: true,
		DefinitionVersion:    3,
		RunVersion:           7,
		Task: TeamPromptTask{
			ID:           "task_backend",
			Title:        "Implement the endpoint",
			Goal:         "Add the endpoint without changing legacy behavior.",
			Constraints:  []string{"preserve owner scope"},
			DependsOn:    []string{"task_schema"},
			Inputs:       []string{"run snapshot"},
			ReadPaths:    []string{"backend/internal/team"},
			WritePaths:   []string{"backend/internal/api"},
			Deliverables: []string{"handler", "tests"},
			Verification: []string{"go test ./internal/team"},
		},
	}

	first, err := ComposeTeamPrompt(input)
	require.NoError(t, err)
	second, err := ComposeTeamPrompt(input)
	require.NoError(t, err)
	require.NotNil(t, first)
	require.NotNil(t, second)
	assert.Equal(t, first, second)
	assert.Equal(t,
		[]string{"team_goal", "team_instructions", "team_policy", "profile_role", "task_spec"},
		promptSectionKeys(first.Manifest.Sections),
	)
	assert.Contains(t, first.EffectivePrompt, "## Team goal\nShip the backend change safely.")
	assert.Contains(t, first.EffectivePrompt, "## Team policy")
	assert.Contains(t, first.EffectivePrompt, "## Teammate role")
	assert.Contains(t, first.EffectivePrompt, "## Task specification")
	assert.NotContains(t, first.EffectivePrompt, "Runtime/System Policy")
	assert.Equal(t, "team_profile.version", first.Manifest.Sections[3].Source)
	assert.Equal(t, int64(2), first.Manifest.Sections[3].SourceVersion)
	assert.Equal(t, int64(3), first.Manifest.Sections[1].SourceVersion)
	assert.Equal(t, int64(7), first.Manifest.Sections[0].SourceVersion)
	assert.Equal(t, int64(7), first.Manifest.Sections[2].SourceVersion)
	assert.Equal(t, int64(7), first.Manifest.Sections[4].SourceVersion)
	for _, section := range first.Manifest.Sections {
		assert.Len(t, section.Hash, 64)
		assert.GreaterOrEqual(t, section.Chars, 0)
		assert.GreaterOrEqual(t, section.EstimatedTokens, 0)
	}
	assert.Equal(t, TeamPromptComposerVersion, first.Manifest.ComposerVersion)
	assert.True(t, first.Manifest.ProfileVersionPinned)
	assert.Equal(t, "profile-provider", first.Manifest.ModelRoute["provider"].Value)
	assert.Equal(t, "profile", first.Manifest.ModelRoute["provider"].Source)
	assert.Equal(t, "profile-model", first.Manifest.ModelRoute["model"].Value)
	assert.Equal(t, "profile", first.Manifest.ModelRoute["model"].Source)
	assert.Equal(t, "high", first.Manifest.ModelRoute["reasoning_effort"].Value)
	assert.Equal(t, "profile_restriction_only", first.Manifest.ToolPolicy.Source)
	assert.Equal(t, []string{"shell"}, first.Manifest.ToolPolicy.Allowlist)
	assert.Equal(t, "profile_preference_not_authority", first.Manifest.SkillPolicy.Source)
	assert.Equal(t, "preferred", first.Manifest.SkillPolicy.Mode)
	assert.Equal(t, []string{"repo-inspection"}, first.Manifest.SkillPolicy.Required)
	assert.LessOrEqual(t, first.Manifest.TotalEstimatedTokens, 900)
}

func TestComposeTeamPromptDoesNotMutateInputs(t *testing.T) {
	profile := validPromptProfile()
	policy := TeamPolicy{
		Delivery: &TeamDeliveryPolicy{
			MustReportBlockers: boolPointer(true),
		},
	}
	preferences := TeamPreferences{
		Budget: &TeamBudgetPreferences{
			TokenBudget: int64PointerForPromptTest(300),
		},
	}
	task := TeamPromptTask{
		ID:           "task_immutable",
		Title:        "Keep input stable",
		Goal:         "Do not mutate caller-owned values.",
		Constraints:  []string{"one"},
		Deliverables: []string{"two"},
	}
	beforeProfile := profile
	beforePolicy := policy
	beforePreferences := preferences
	beforeTask := task

	_, err := ComposeTeamPrompt(TeamPromptCompositionInput{
		Goal:             "A stable composition",
		TeamInstructions: "Trim only the local copy.",
		Policy:           &policy,
		Preferences:      &preferences,
		Profile:          &profile,
		Task:             task,
	})
	require.NoError(t, err)
	assert.Equal(t, beforeProfile, profile)
	assert.Equal(t, beforePolicy, policy)
	assert.Equal(t, beforePreferences, preferences)
	assert.Equal(t, beforeTask, task)
}

func TestComposeTeamPromptTruncatesOptionalSectionsWithinBudget(t *testing.T) {
	profile := validPromptProfile()
	profile.RolePrompt = strings.Repeat("role guidance ", 250)
	instructions := strings.Repeat("team guidance ", 250)
	result, err := ComposeTeamPrompt(TeamPromptCompositionInput{
		Goal:             "Keep the required task context.",
		TeamInstructions: instructions,
		Profile:          &profile,
		MaxTokenBudget:   120,
		Task: TeamPromptTask{
			ID:           "task_budget",
			Goal:         "Verify the budget behavior.",
			Deliverables: []string{"evidence"},
		},
	})
	require.NoError(t, err)
	assert.LessOrEqual(t, result.Manifest.TotalEstimatedTokens, 120)
	assert.Contains(t, result.Manifest.Truncation, "profile_role")
	assert.Contains(t, result.Manifest.Truncation, "team_instructions")
	assert.Contains(t, result.EffectivePrompt, "…[truncated]")
	for _, section := range result.Manifest.Sections {
		if section.Key == "profile_role" || section.Key == "team_instructions" {
			assert.True(t, section.Truncated)
			assert.Contains(t, []string{"token_budget", "omitted_to_fit_token_budget"}, section.TruncationReason)
			if section.TruncationReason == "omitted_to_fit_token_budget" {
				assert.False(t, section.Included)
			} else {
				assert.True(t, section.Included)
			}
		}
	}
	assert.Contains(t, result.EffectivePrompt, "## Team goal")
	assert.Contains(t, result.EffectivePrompt, "## Task specification")
}

func TestComposeTeamPromptRejectsMissingRequiredInputAndImpossibleBudget(t *testing.T) {
	tests := []struct {
		name  string
		input TeamPromptCompositionInput
		want  string
	}{
		{
			name: "missing task id",
			input: TeamPromptCompositionInput{
				Goal: "goal",
				Task: TeamPromptTask{Goal: "task"},
			},
			want: "task.id is required",
		},
		{
			name: "missing team goal",
			input: TeamPromptCompositionInput{
				Task: TeamPromptTask{ID: "task", Goal: "task"},
			},
			want: "goal is required",
		},
		{
			name: "missing task goal and title",
			input: TeamPromptCompositionInput{
				Goal: "goal",
				Task: TeamPromptTask{ID: "task"},
			},
			want: "task.goal or task.title is required",
		},
		{
			name: "required sections exceed budget",
			input: TeamPromptCompositionInput{
				Goal:           "goal",
				MaxTokenBudget: 1,
				Task:           TeamPromptTask{ID: "task", Goal: "task"},
			},
			want: "token budget is too small to retain required sections",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ComposeTeamPrompt(test.input)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrTeamPromptCompositionInvalid)
			assert.Contains(t, err.Error(), test.want)
		})
	}
}

func TestComposeTeamPromptRejectsInvalidProfileAndBudget(t *testing.T) {
	profile := validPromptProfile()
	profile.SchemaVersion = 2
	_, err := ComposeTeamPrompt(TeamPromptCompositionInput{
		Goal:    "goal",
		Profile: &profile,
		Task:    TeamPromptTask{ID: "task", Goal: "task"},
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTeamPromptCompositionInvalid)
	assert.Contains(t, err.Error(), "profile is invalid")

	_, err = ComposeTeamPrompt(TeamPromptCompositionInput{
		Goal:           "goal",
		Task:           TeamPromptTask{ID: "task", Goal: "task"},
		MaxTokenBudget: maxTeamPromptTokenBudget + 1,
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTeamPromptCompositionInvalid)
	assert.Contains(t, err.Error(), "max token budget cannot exceed")
}

func TestComposeTeamPromptUsesMostRestrictiveBudget(t *testing.T) {
	preferenceBudget := int64(80)
	profileBudget := 100
	profile := validPromptProfile()
	profile.ContextPolicy = &TeammateProfileContextPolicy{MaxContextBudget: &profileBudget}
	result, err := ComposeTeamPrompt(TeamPromptCompositionInput{
		Goal:           "budget precedence",
		Preferences:    &TeamPreferences{Budget: &TeamBudgetPreferences{TokenBudget: &preferenceBudget}},
		Profile:        &profile,
		MaxTokenBudget: 200,
		Task: TeamPromptTask{
			ID:   "task_precedence",
			Goal: "fit within the most restrictive effective budget",
		},
	})
	require.NoError(t, err)
	assert.LessOrEqual(t, result.Manifest.TotalEstimatedTokens, 80)
}

func TestComposeTeamPromptErrorUnwrapsValidationSentinel(t *testing.T) {
	_, err := ComposeTeamPrompt(TeamPromptCompositionInput{
		Goal: "goal",
		Task: TeamPromptTask{ID: "task"},
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrTeamPromptCompositionInvalid))
}

func TestComposeTeamPromptRetainsUnavailableSectionsAndTaskMetadata(t *testing.T) {
	result, err := ComposeTeamPrompt(TeamPromptCompositionInput{
		Goal:             "Ship a safe change.",
		TeamInstructions: "Keep the change bounded.",
		UnavailableSections: []TeamPromptUnavailableSection{
			{
				Key:    "profile_role",
				Source: "team_run.snapshot.config.members[].profile",
				Reason: "teammate_profile_not_frozen_in_run_snapshot",
			},
		},
		Task: TeamPromptTask{
			ID:                  "task-verify",
			Title:               "Verify the change",
			Goal:                "Run the focused verification.",
			TaskType:            "verify",
			TaskSubject:         "prompt preview",
			Difficulty:          "normal",
			DifficultyRationale: "The task is bounded by the immutable snapshot.",
			Verification:        []string{"go test ./internal/team"},
		},
	})
	require.NoError(t, err)
	require.Len(t, result.Manifest.UnavailableSections, 1)
	assert.Equal(t, "profile_role", result.Manifest.UnavailableSections[0].Key)
	assert.Contains(t, result.EffectivePrompt, "Task type: verify")
	assert.Contains(t, result.EffectivePrompt, "Task subject: prompt preview")
	assert.Contains(t, result.EffectivePrompt, "Difficulty rationale: The task is bounded by the immutable snapshot.")
	assert.Contains(t, result.EffectivePrompt, "Verification: go test ./internal/team")
}

func validPromptProfile() TeammateProfile {
	return TeammateProfile{
		SchemaVersion: TeammateProfileSchemaVersion,
		ProfileKey:    "qa-engineer",
		Name:          "QA Engineer",
		RolePrompt:    "Verify the requested behavior.",
	}
}

func promptSectionKeys(sections []TeamPromptSectionManifest) []string {
	keys := make([]string, 0, len(sections))
	for _, section := range sections {
		keys = append(keys, section.Key)
	}
	return keys
}

func int64PointerForPromptTest(value int64) *int64 {
	return &value
}
