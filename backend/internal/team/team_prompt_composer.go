package team

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	TeamPromptComposerVersion    = "1"
	defaultTeamPromptTokenBudget = 8192
	maxTeamPromptTokenBudget     = 16384
	promptEstimatedCharsPerToken = 4
)

var ErrTeamPromptCompositionInvalid = errors.New("invalid Team prompt composition")

type TeamPromptTask struct {
	ID                  string   `json:"id"`
	Title               string   `json:"title,omitempty"`
	Goal                string   `json:"goal"`
	Assignee            string   `json:"assignee,omitempty"`
	TaskType            string   `json:"task_type,omitempty"`
	TaskSubject         string   `json:"task_subject,omitempty"`
	Difficulty          string   `json:"difficulty,omitempty"`
	DifficultyRationale string   `json:"difficulty_rationale,omitempty"`
	Constraints         []string `json:"constraints,omitempty"`
	DependsOn           []string `json:"depends_on,omitempty"`
	Inputs              []string `json:"inputs,omitempty"`
	ReadPaths           []string `json:"read_paths,omitempty"`
	WritePaths          []string `json:"write_paths,omitempty"`
	Deliverables        []string `json:"deliverables,omitempty"`
	Verification        []string `json:"verification,omitempty"`
}

type TeamPromptCompositionInput struct {
	Goal                   string
	TeamInstructions       string
	TeamInstructionsSource string
	Policy                 *TeamPolicy
	Preferences            *TeamPreferences
	Profile                *TeammateProfile
	ProfileSource          string
	ProfileVersion         int64
	ProfileVersionPinned   bool
	DefinitionVersion      int64
	RunVersion             int64
	MaxTokenBudget         int
	UnavailableSections    []TeamPromptUnavailableSection
	Task                   TeamPromptTask
}

type TeamPromptSectionManifest struct {
	Key              string `json:"key"`
	Source           string `json:"source"`
	SourceVersion    int64  `json:"source_version,omitempty"`
	Hash             string `json:"hash"`
	Included         bool   `json:"included"`
	Truncated        bool   `json:"truncated"`
	TruncationReason string `json:"truncation_reason,omitempty"`
	Chars            int    `json:"chars"`
	EstimatedTokens  int    `json:"estimated_tokens"`
}

type TeamPromptRouteChoice struct {
	Value  string `json:"value,omitempty"`
	Source string `json:"source"`
}

type TeamPromptToolPolicyExplanation struct {
	Source    string   `json:"source"`
	Allowlist []string `json:"allowlist,omitempty"`
	Denylist  []string `json:"denylist,omitempty"`
}

type TeamPromptSkillPolicyExplanation struct {
	Source    string   `json:"source"`
	Mode      string   `json:"mode,omitempty"`
	Preferred []string `json:"preferred,omitempty"`
	Required  []string `json:"required,omitempty"`
}

type TeamPromptUnavailableSection struct {
	Key    string `json:"key"`
	Source string `json:"source"`
	Reason string `json:"reason"`
}

type TeamPromptManifest struct {
	ComposerVersion      string                           `json:"composer_version"`
	Sections             []TeamPromptSectionManifest      `json:"sections"`
	UnavailableSections  []TeamPromptUnavailableSection   `json:"unavailable_sections,omitempty"`
	TotalEstimatedTokens int                              `json:"total_estimated_tokens"`
	Truncation           []string                         `json:"truncation,omitempty"`
	ModelRoute           map[string]TeamPromptRouteChoice `json:"model_route"`
	ToolPolicy           TeamPromptToolPolicyExplanation  `json:"tool_policy"`
	SkillPolicy          TeamPromptSkillPolicyExplanation `json:"skill_policy"`
	ProfileVersionPinned bool                             `json:"profile_version_pinned"`
	ManifestHash         string                           `json:"manifest_hash,omitempty"`
}

type TeamPromptComposition struct {
	EffectivePrompt string             `json:"effective_prompt"`
	Manifest        TeamPromptManifest `json:"manifest"`
}

type teamPromptSection struct {
	key           string
	title         string
	source        string
	sourceVersion int64
	content       string
	required      bool
	included      bool
	truncated     bool
	reason        string
}

// ComposeTeamPrompt builds only user-visible Team/Profile/Task sections. It
// never accepts or returns Runtime/System prompts, secrets, or permission
// grants. Tool and Skill policies are exposed as explainability metadata only;
// Runtime/session policy remains the authority for actual permissions.
func ComposeTeamPrompt(input TeamPromptCompositionInput) (*TeamPromptComposition, error) {
	input.Goal = strings.TrimSpace(input.Goal)
	input.TeamInstructions = strings.TrimSpace(input.TeamInstructions)
	input.Task.ID = strings.TrimSpace(input.Task.ID)
	input.Task.Title = strings.TrimSpace(input.Task.Title)
	input.Task.Goal = strings.TrimSpace(input.Task.Goal)
	if input.Task.ID == "" {
		return nil, fmt.Errorf("%w: task.id is required", ErrTeamPromptCompositionInvalid)
	}
	if input.Goal == "" {
		return nil, fmt.Errorf("%w: goal is required", ErrTeamPromptCompositionInvalid)
	}
	if input.Task.Goal == "" && input.Task.Title == "" {
		return nil, fmt.Errorf("%w: task.goal or task.title is required", ErrTeamPromptCompositionInvalid)
	}
	if input.Profile != nil {
		rawProfile, err := json.Marshal(input.Profile)
		if err != nil {
			return nil, fmt.Errorf("%w: encode profile: %v", ErrTeamPromptCompositionInvalid, err)
		}
		canonicalProfile, err := NormalizeTeammateProfileJSON(rawProfile)
		if err != nil {
			return nil, fmt.Errorf("%w: profile is invalid: %v", ErrTeamPromptCompositionInvalid, err)
		}
		var normalizedProfile TeammateProfile
		if err := json.Unmarshal(canonicalProfile, &normalizedProfile); err != nil {
			return nil, fmt.Errorf("%w: decode normalized profile: %v", ErrTeamPromptCompositionInvalid, err)
		}
		input.Profile = &normalizedProfile
	}

	budget, err := effectiveTeamPromptBudget(input)
	if err != nil {
		return nil, err
	}
	sections, err := buildTeamPromptSections(input)
	if err != nil {
		return nil, err
	}
	if err := fitTeamPromptSections(sections, budget); err != nil {
		return nil, err
	}

	prompt := renderTeamPrompt(sections)
	manifestSections := make([]TeamPromptSectionManifest, 0, len(sections))
	truncation := make([]string, 0)
	for _, section := range sections {
		chars := utf8.RuneCountInString(section.content)
		manifestSections = append(manifestSections, TeamPromptSectionManifest{
			Key:              section.key,
			Source:           section.source,
			SourceVersion:    section.sourceVersion,
			Hash:             teamPromptHash(section.content),
			Included:         section.included,
			Truncated:        section.truncated,
			TruncationReason: section.reason,
			Chars:            chars,
			EstimatedTokens:  estimateTeamPromptTokens(chars),
		})
		if section.truncated {
			truncation = append(truncation, section.key)
		}
	}

	manifest := TeamPromptManifest{
		ComposerVersion:      TeamPromptComposerVersion,
		Sections:             manifestSections,
		UnavailableSections:  append([]TeamPromptUnavailableSection(nil), input.UnavailableSections...),
		TotalEstimatedTokens: estimateTeamPromptTokens(utf8.RuneCountInString(prompt)),
		Truncation:           truncation,
		ModelRoute:           explainTeamPromptModelRoute(input),
		ToolPolicy:           explainTeamPromptToolPolicy(input.Profile),
		SkillPolicy:          explainTeamPromptSkillPolicy(input.Profile),
		ProfileVersionPinned: input.ProfileVersionPinned,
	}
	manifest.ManifestHash = teamPromptManifestHash(prompt, manifest)
	return &TeamPromptComposition{
		EffectivePrompt: prompt,
		Manifest:        manifest,
	}, nil
}

func teamPromptManifestHash(effectivePrompt string, manifest TeamPromptManifest) string {
	manifest.ManifestHash = ""
	encoded, err := json.Marshal(struct {
		EffectivePrompt string             `json:"effective_prompt"`
		Manifest        TeamPromptManifest `json:"manifest"`
	}{
		EffectivePrompt: effectivePrompt,
		Manifest:        manifest,
	})
	if err != nil {
		return ""
	}
	return digestTeamResource(encoded)
}

func buildTeamPromptSections(input TeamPromptCompositionInput) ([]*teamPromptSection, error) {
	sections := []*teamPromptSection{
		{
			key:           "team_goal",
			title:         "Team goal",
			source:        "team_run.goal",
			sourceVersion: input.RunVersion,
			content:       input.Goal,
			required:      true,
			included:      true,
		},
	}
	if input.TeamInstructions != "" {
		instructionsSource := strings.TrimSpace(input.TeamInstructionsSource)
		if instructionsSource == "" {
			instructionsSource = "team_definition.config.instructions"
		}
		sections = append(sections, &teamPromptSection{
			key:           "team_instructions",
			title:         "Team instructions",
			source:        instructionsSource,
			sourceVersion: input.DefinitionVersion,
			content:       input.TeamInstructions,
			included:      true,
		})
	}
	if input.Policy != nil {
		policyJSON, err := json.Marshal(input.Policy)
		if err != nil {
			return nil, fmt.Errorf("%w: encode Team policy: %v", ErrTeamPromptCompositionInvalid, err)
		}
		sections = append(sections, &teamPromptSection{
			key:           "team_policy",
			title:         "Team policy",
			source:        "team_run.snapshot.config.policy",
			sourceVersion: input.RunVersion,
			content:       "Follow these Team constraints. They do not grant or expand Runtime/session permissions.\n" + string(policyJSON),
			required:      true,
			included:      true,
		})
	}
	if input.Profile != nil {
		profileText := renderTeamProfileRole(*input.Profile)
		if profileText != "" {
			profileSource := strings.TrimSpace(input.ProfileSource)
			if profileSource == "" {
				profileSource = "team_profile"
			}
			sections = append(sections, &teamPromptSection{
				key:           "profile_role",
				title:         "Teammate role",
				source:        profileSource,
				sourceVersion: input.ProfileVersion,
				content:       profileText,
				included:      true,
			})
		}
	}
	taskText := renderTeamPromptTask(input.Task)
	sections = append(sections, &teamPromptSection{
		key:           "task_spec",
		title:         "Task specification",
		source:        "team_run.snapshot.config.tasks",
		sourceVersion: input.RunVersion,
		content:       taskText,
		required:      true,
		included:      true,
	})
	return sections, nil
}

func renderTeamProfileRole(profile TeammateProfile) string {
	lines := make([]string, 0, 12)
	add := func(label, value string) {
		if value = strings.TrimSpace(value); value != "" {
			lines = append(lines, label+": "+value)
		}
	}
	add("Role", profile.Name)
	add("Role prompt", profile.RolePrompt)
	appendPromptList(&lines, "Responsibilities", profile.Responsibilities)
	appendPromptList(&lines, "Expertise", profile.Expertise)
	if profile.WorkingStyle != nil {
		add("Approach", profile.WorkingStyle.Approach)
		add("Verbosity", profile.WorkingStyle.Verbosity)
		add("Autonomy", profile.WorkingStyle.Autonomy)
	}
	appendPromptList(&lines, "Decision policy", profile.DecisionPolicy)
	if profile.OutputContract != nil {
		add("Output format", profile.OutputContract.Format)
		appendPromptList(&lines, "Required output sections", profile.OutputContract.RequiredSections)
	}
	return strings.Join(lines, "\n")
}

func renderTeamPromptTask(task TeamPromptTask) string {
	lines := make([]string, 0, 8)
	add := func(label, value string) {
		if value = strings.TrimSpace(value); value != "" {
			lines = append(lines, label+": "+value)
		}
	}
	add("Task ID", task.ID)
	add("Title", task.Title)
	add("Goal", task.Goal)
	add("Task type", task.TaskType)
	add("Task subject", task.TaskSubject)
	add("Difficulty", task.Difficulty)
	add("Difficulty rationale", task.DifficultyRationale)
	appendPromptList(&lines, "Constraints", task.Constraints)
	appendPromptList(&lines, "Depends on", task.DependsOn)
	appendPromptList(&lines, "Inputs", task.Inputs)
	appendPromptList(&lines, "Read paths", task.ReadPaths)
	appendPromptList(&lines, "Write paths", task.WritePaths)
	appendPromptList(&lines, "Deliverables", task.Deliverables)
	appendPromptList(&lines, "Verification", task.Verification)
	return strings.Join(lines, "\n")
}

func appendPromptList(lines *[]string, label string, values []string) {
	clean := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			clean = append(clean, value)
		}
	}
	if len(clean) > 0 {
		*lines = append(*lines, label+": "+strings.Join(clean, ", "))
	}
}

func effectiveTeamPromptBudget(input TeamPromptCompositionInput) (int, error) {
	hardLimit := int64(maxTeamPromptTokenBudget)
	if input.MaxTokenBudget > 0 {
		hardLimit = int64(input.MaxTokenBudget)
	}
	if hardLimit > maxTeamPromptTokenBudget {
		return 0, fmt.Errorf("%w: max token budget cannot exceed %d", ErrTeamPromptCompositionInvalid, maxTeamPromptTokenBudget)
	}
	budget := int64(defaultTeamPromptTokenBudget)
	if input.Preferences != nil &&
		input.Preferences.Budget != nil &&
		input.Preferences.Budget.TokenBudget != nil {
		preferenceBudget := *input.Preferences.Budget.TokenBudget
		if preferenceBudget < 1 {
			return 0, fmt.Errorf("%w: preferences.budget.token_budget must be positive", ErrTeamPromptCompositionInvalid)
		}
		budget = preferenceBudget
	}
	if budget > hardLimit {
		budget = hardLimit
	}
	if input.Profile != nil &&
		input.Profile.ContextPolicy != nil &&
		input.Profile.ContextPolicy.MaxContextBudget != nil &&
		int64(*input.Profile.ContextPolicy.MaxContextBudget) < budget {
		budget = int64(*input.Profile.ContextPolicy.MaxContextBudget)
	}
	if budget < 1 || budget > maxTeamPromptTokenBudget {
		return 0, fmt.Errorf("%w: token budget must be between 1 and %d", ErrTeamPromptCompositionInvalid, maxTeamPromptTokenBudget)
	}
	return int(budget), nil
}

func fitTeamPromptSections(sections []*teamPromptSection, tokenBudget int) error {
	maxChars := tokenBudget * promptEstimatedCharsPerToken
	if utf8.RuneCountInString(renderTeamPrompt(sections)) <= maxChars {
		return nil
	}

	// Optional role prose and team instructions are reduced first. The goal,
	// policy and current task specification stay intact; silently truncating a
	// constraint or deliverable would make Preview misleading.
	for _, key := range []string{"profile_role", "team_instructions"} {
		section := findTeamPromptSection(sections, key)
		if section == nil || !section.included {
			continue
		}
		for utf8.RuneCountInString(renderTeamPrompt(sections)) > maxChars {
			before := utf8.RuneCountInString(renderTeamPrompt(sections))
			excess := utf8.RuneCountInString(renderTeamPrompt(sections)) - maxChars
			current := utf8.RuneCountInString(section.content)
			if current == 0 {
				if section.required {
					break
				}
				section.included = false
				section.truncated = true
				section.reason = "omitted_to_fit_token_budget"
				break
			}
			marker := " …[truncated]"
			markerLength := utf8.RuneCountInString(marker)
			if current <= markerLength {
				if section.required {
					break
				}
				section.content = ""
				section.included = false
				section.truncated = true
				section.reason = "omitted_to_fit_token_budget"
				break
			}
			target := current - excess - markerLength
			if target < 0 {
				target = 0
			}
			section.content = truncateTeamPromptRunes(section.content, target) + marker
			section.truncated = true
			section.reason = "token_budget"
			if utf8.RuneCountInString(renderTeamPrompt(sections)) >= before {
				break
			}
		}
	}
	if utf8.RuneCountInString(renderTeamPrompt(sections)) > maxChars {
		return fmt.Errorf("%w: token budget is too small to retain required sections", ErrTeamPromptCompositionInvalid)
	}
	return nil
}

func findTeamPromptSection(sections []*teamPromptSection, key string) *teamPromptSection {
	for _, section := range sections {
		if section.key == key {
			return section
		}
	}
	return nil
}

func truncateTeamPromptRunes(value string, count int) string {
	if count <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= count {
		return value
	}
	return string(runes[:count])
}

func renderTeamPrompt(sections []*teamPromptSection) string {
	var output strings.Builder
	first := true
	for _, section := range sections {
		if !section.included {
			continue
		}
		if !first {
			output.WriteString("\n\n")
		}
		first = false
		output.WriteString("## ")
		output.WriteString(section.title)
		output.WriteString("\n")
		output.WriteString(section.content)
	}
	return output.String()
}

func estimateTeamPromptTokens(chars int) int {
	if chars <= 0 {
		return 0
	}
	return (chars + promptEstimatedCharsPerToken - 1) / promptEstimatedCharsPerToken
}

func teamPromptHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func explainTeamPromptModelRoute(input TeamPromptCompositionInput) map[string]TeamPromptRouteChoice {
	profileProvider, profileModel, profileEffort := "", "", ""
	if input.Profile != nil && input.Profile.ModelPreference != nil {
		profileProvider = profileString(input.Profile.ModelPreference.Provider)
		profileModel = profileString(input.Profile.ModelPreference.Model)
		profileEffort = profileString(input.Profile.ModelPreference.ReasoningEffort)
	}
	teamProvider, teamModel, teamEffort := "", "", ""
	if input.Preferences != nil && input.Preferences.Model != nil {
		teamProvider = profileString(input.Preferences.Model.Provider)
		teamModel = profileString(input.Preferences.Model.Model)
		teamEffort = profileString(input.Preferences.Model.ReasoningEffort)
	}
	return map[string]TeamPromptRouteChoice{
		"provider":         resolveTeamPromptRoute(profileProvider, teamProvider),
		"model":            resolveTeamPromptRoute(profileModel, teamModel),
		"reasoning_effort": resolveTeamPromptRoute(profileEffort, teamEffort),
	}
}

func resolveTeamPromptRoute(profileValue, teamValue string) TeamPromptRouteChoice {
	if profileValue != "" {
		return TeamPromptRouteChoice{Value: profileValue, Source: "profile"}
	}
	if teamValue != "" {
		return TeamPromptRouteChoice{Value: teamValue, Source: "team"}
	}
	return TeamPromptRouteChoice{Source: "runtime_inherited_not_resolved"}
}

func profileString(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

func explainTeamPromptToolPolicy(profile *TeammateProfile) TeamPromptToolPolicyExplanation {
	explanation := TeamPromptToolPolicyExplanation{Source: "runtime_and_team_policy"}
	if profile == nil || profile.ToolPolicy == nil {
		return explanation
	}
	explanation.Source = "profile_restriction_only"
	explanation.Allowlist = append([]string(nil), profile.ToolPolicy.Allowlist...)
	explanation.Denylist = append([]string(nil), profile.ToolPolicy.Denylist...)
	return explanation
}

func explainTeamPromptSkillPolicy(profile *TeammateProfile) TeamPromptSkillPolicyExplanation {
	explanation := TeamPromptSkillPolicyExplanation{Source: "runtime_skill_resolution"}
	if profile == nil || profile.SkillPolicy == nil {
		return explanation
	}
	explanation.Source = "profile_preference_not_authority"
	explanation.Mode = profile.SkillPolicy.Mode
	explanation.Preferred = append([]string(nil), profile.SkillPolicy.Preferred...)
	explanation.Required = append([]string(nil), profile.SkillPolicy.Required...)
	return explanation
}
