package team

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
)

const TeamRunEffectiveSettingsSchemaVersion = 1

// TeamRunMemberEffectiveSettings is the resolved, inspectable settings for one
// snapshot member. MemberKey is the Team Template/runtime member identity, not a
// runtime session id.
type TeamRunMemberEffectiveSettings struct {
	MemberKey   string                `json:"member_key"`
	DisplayName string                `json:"display_name,omitempty"`
	RoleName    string                `json:"role_name,omitempty"`
	Settings    TeamEffectiveSettings `json:"settings"`
}

// TeamRunEffectiveSettings is persisted in the Run snapshot so preflight,
// prompt composition, and execution do not need to re-resolve mutable
// registries. It is a product-layer projection, not a replacement for Runtime
// or Security Policy.
type TeamRunEffectiveSettings struct {
	SchemaVersion int                              `json:"schema_version"`
	Team          TeamEffectiveSettings            `json:"team"`
	Members       []TeamRunMemberEffectiveSettings `json:"members,omitempty"`
}

type TeamRunEffectiveSettingsInput struct {
	Template *TeamTemplateConfig
	Config   json.RawMessage
}

// BuildTeamRunEffectiveSettings resolves Team and per-member policy/preference
// layers available at Run draft time. Runtime/global policy layers remain
// authoritative outside this product projection; callers must not treat the
// returned settings as a permission grant.
func BuildTeamRunEffectiveSettings(input TeamRunEffectiveSettingsInput) (*TeamRunEffectiveSettings, error) {
	configPolicy, configPreferences, err := teamRunConfigSettings(input.Config)
	if err != nil {
		return nil, err
	}

	var teamPolicy TeamPolicy
	var teamPreferences TeamPreferences
	if input.Template != nil {
		if len(bytes.TrimSpace(input.Template.Policy)) > 0 {
			teamPolicy, err = decodeNormalizedTeamPolicy(input.Template.Policy)
			if err != nil {
				return nil, fmt.Errorf("decode Team Template policy: %w", err)
			}
		}
		if len(bytes.TrimSpace(input.Template.Preferences)) > 0 {
			teamPreferences, err = decodeNormalizedTeamPreferences(input.Template.Preferences)
			if err != nil {
				return nil, fmt.Errorf("decode Team Template preferences: %w", err)
			}
		}
	}

	teamSettings, err := ResolveTeamEffectiveSettings(TeamSettingsLayers{
		TeamPolicy:      teamPolicy,
		TeamPreferences: teamPreferences,
		RunOverrides:    configPreferences,
	})
	if err != nil {
		return nil, err
	}
	// Run config policy is a Team-policy input, never a preference override.
	if !teamPolicyIsZero(configPolicy) {
		merged, mergeErr := MergeTeamPolicies(teamPolicy, configPolicy)
		if mergeErr != nil {
			return nil, mergeErr
		}
		teamSettings.Policy = merged
	}

	config, err := decodeTeamRunStartConfig(input.Config)
	if err != nil {
		return nil, err
	}
	// A draft can freeze a member's settings before it owns a Session.
	// Use the same roster as preflight, not just explicit runtime bindings.
	memberSpecs, _, err := teamRunPreviewMembersForTemplateConfig(config, teamRunSnapshotEnvelope{
		Config: input.Config,
	}, input.Template)
	if err != nil {
		return nil, err
	}
	members := make([]TeamRunMemberEffectiveSettings, 0, len(memberSpecs))
	seen := make(map[string]struct{}, len(memberSpecs))
	for index, spec := range memberSpecs {
		memberKey := strings.TrimSpace(spec.ID)
		if memberKey == "" {
			memberKey = fmt.Sprintf("member-%d", index+1)
		}
		if _, exists := seen[memberKey]; exists {
			continue
		}
		seen[memberKey] = struct{}{}
		member := TeamRunMemberEffectiveSettings{
			MemberKey:   memberKey,
			DisplayName: firstNonEmptyString(strings.TrimSpace(spec.Name), strings.TrimSpace(spec.Role), memberKey),
			Settings:    *teamSettings,
		}
		if role, _, ok := templateMemberRole(input.Template, memberKey); ok {
			normalizedRole, normalizeErr := agentdef.NormalizeRoleSpec(role)
			if normalizeErr != nil {
				return nil, fmt.Errorf("resolve RoleSpec settings for member %q: %w", memberKey, normalizeErr)
			}
			member.RoleName = normalizedRole.Name
			rolePolicy, rolePreferences, roleErr := teamRoleSettingsLayers(normalizedRole)
			if roleErr != nil {
				return nil, fmt.Errorf("resolve RoleSpec settings for member %q: %w", memberKey, roleErr)
			}
			memberSettings, resolveErr := ResolveTeamEffectiveSettings(TeamSettingsLayers{
				TeamPolicy:      teamPolicy,
				RolePolicy:      rolePolicy,
				TeamPreferences: teamPreferences,
				RolePreferences: rolePreferences,
				RunOverrides:    configPreferences,
			})
			if resolveErr != nil {
				return nil, resolveErr
			}
			if !teamPolicyIsZero(configPolicy) {
				merged, mergeErr := MergeTeamPolicies(teamPolicy, rolePolicy, configPolicy)
				if mergeErr != nil {
					return nil, mergeErr
				}
				memberSettings.Policy = merged
			}
			member.Settings = *memberSettings
		}
		members = append(members, member)
	}
	sort.SliceStable(members, func(i, j int) bool { return members[i].MemberKey < members[j].MemberKey })

	return &TeamRunEffectiveSettings{
		SchemaVersion: TeamRunEffectiveSettingsSchemaVersion,
		Team:          *teamSettings,
		Members:       members,
	}, nil
}

// TeamEffectiveSettingsForMember returns the frozen per-member settings when
// the member identity exists in the snapshot.
func TeamEffectiveSettingsForMember(settings *TeamRunEffectiveSettings, memberKey string) *TeamEffectiveSettings {
	if settings == nil {
		return nil
	}
	memberKey = strings.TrimSpace(memberKey)
	for index := range settings.Members {
		if settings.Members[index].MemberKey == memberKey {
			value := settings.Members[index].Settings
			return &value
		}
	}
	return nil
}

func EffectiveTeamRunSettingsHash(settings *TeamRunEffectiveSettings) string {
	if settings == nil {
		return ""
	}
	encoded, err := json.Marshal(settings)
	if err != nil {
		return ""
	}
	return digestTeamResource(encoded)
}

// ApplyTeamRunEffectiveSettingsLimits applies the execution preferences that
// the legacy scheduler already understands. Explicit Team limits remain hard
// upper bounds; preferences can only make them stricter.
func ApplyTeamRunEffectiveSettingsLimits(teamRecord *RunRecord, settings *TeamRunEffectiveSettings) {
	if teamRecord == nil || settings == nil || settings.Team.Preferences.Execution == nil {
		return
	}
	execution := settings.Team.Preferences.Execution
	teamRecord.MaxConcurrency = stricterPositiveLimit(teamRecord.MaxConcurrency, intPointerValue(execution.MaxConcurrency))
	teamRecord.MaxWriters = stricterPositiveLimit(teamRecord.MaxWriters, intPointerValue(execution.MaxWriters))
	concurrencyBound := teamRecord.MaxConcurrency
	if concurrencyBound <= 0 {
		concurrencyBound = teamRecord.MaxTeammates
	}
	if concurrencyBound > 0 && teamRecord.MaxWriters > concurrencyBound {
		// Writer concurrency cannot exceed total teammate concurrency. Clamp
		// instead of rejecting otherwise valid legacy limits.
		teamRecord.MaxWriters = concurrencyBound
	}
}

// TeamTemplateConfigFromJSON detects the canonical Team Template v1 envelope
// inside a Team Template/Run config. Non-Template configs return nil.
func TeamTemplateConfigFromJSON(raw json.RawMessage) (*TeamTemplateConfig, json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, nil, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, nil, nil
	}
	if _, hasKey := object["template_key"]; !hasKey {
		return nil, nil, nil
	}
	canonical, blueprint, findings := ValidateTeamTemplateConfig(raw)
	if len(findings) > 0 {
		return nil, nil, &TeamTemplateValidationError{Findings: findings}
	}
	return &blueprint, canonical, nil
}

func decodeTeamRunStartConfig(raw json.RawMessage) (teamRunStartConfig, error) {
	var config teamRunStartConfig
	if len(bytes.TrimSpace(raw)) == 0 {
		return config, nil
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return teamRunStartConfig{}, err
	}
	return config, nil
}

func teamRunConfigSettings(raw json.RawMessage) (TeamPolicy, TeamPreferences, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return TeamPolicy{}, TeamPreferences{}, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return TeamPolicy{}, TeamPreferences{}, fmt.Errorf("config must be a JSON object")
	}
	var policy TeamPolicy
	var preferences TeamPreferences
	if section, ok := object["policy"]; ok && len(bytes.TrimSpace(section)) > 0 && !bytes.Equal(bytes.TrimSpace(section), []byte("null")) {
		normalized, err := NormalizeTeamPolicyJSON(section)
		if err != nil {
			return TeamPolicy{}, TeamPreferences{}, err
		}
		policy, err = decodeNormalizedTeamPolicy(normalized)
		if err != nil {
			return TeamPolicy{}, TeamPreferences{}, err
		}
	}
	if section, ok := object["preferences"]; ok && len(bytes.TrimSpace(section)) > 0 && !bytes.Equal(bytes.TrimSpace(section), []byte("null")) {
		normalized, err := NormalizeTeamPreferencesJSON(section)
		if err != nil {
			return TeamPolicy{}, TeamPreferences{}, err
		}
		preferences, err = decodeNormalizedTeamPreferences(normalized)
		if err != nil {
			return TeamPolicy{}, TeamPreferences{}, err
		}
	}
	return policy, preferences, nil
}

func decodeNormalizedTeamPolicy(raw json.RawMessage) (TeamPolicy, error) {
	var policy TeamPolicy
	if len(bytes.TrimSpace(raw)) == 0 {
		return policy, nil
	}
	if err := json.Unmarshal(raw, &policy); err != nil {
		return TeamPolicy{}, err
	}
	return policy, nil
}

func decodeNormalizedTeamPreferences(raw json.RawMessage) (TeamPreferences, error) {
	var preferences TeamPreferences
	if len(bytes.TrimSpace(raw)) == 0 {
		return preferences, nil
	}
	if err := json.Unmarshal(raw, &preferences); err != nil {
		return TeamPreferences{}, err
	}
	return preferences, nil
}

func teamRoleSettingsLayers(raw agentdef.RoleSpec) (TeamPolicy, TeamPreferences, error) {
	role, err := agentdef.NormalizeRoleSpec(raw)
	if err != nil {
		return TeamPolicy{}, TeamPreferences{}, err
	}
	var policy TeamPolicy
	if role.ReviewPolicy != nil && role.ReviewPolicy.EvidenceRequired {
		policy.Quality = &TeamQualityPolicy{RequireEvidenceForCompletion: boolPointer(true)}
	}
	var preferences TeamPreferences
	if role.ModelPreference != nil {
		preferences.Model = &TeamModelPreferences{
			Provider:        cloneString(role.ModelPreference.Provider),
			Model:           cloneString(role.ModelPreference.Model),
			ReasoningEffort: cloneString(role.ModelPreference.ReasoningEffort),
		}
	}
	if role.OutputContract != nil {
		preferences.Output = &TeamOutputPreferences{}
		if format := strings.TrimSpace(role.OutputContract.Format); format != "" {
			switch format {
			case "structured_markdown", "markdown", "json", "text":
				preferences.Output.FinalFormat = stringPointer(format)
			}
		}
	}
	normalizedPolicy, err := normalizeTeamPolicy(policy)
	if err != nil {
		return TeamPolicy{}, TeamPreferences{}, err
	}
	normalizedPreferences, err := normalizeTeamPreferences(preferences)
	if err != nil {
		return TeamPolicy{}, TeamPreferences{}, err
	}
	return normalizedPolicy, normalizedPreferences, nil
}

func teamPolicyIsZero(policy TeamPolicy) bool {
	return policy.Collaboration == nil &&
		policy.Quality == nil &&
		policy.ConflictResolution == nil &&
		policy.FailureHandling == nil &&
		policy.Delivery == nil
}

func stricterPositiveLimit(explicit, preferred int) int {
	if explicit <= 0 {
		return preferred
	}
	if preferred <= 0 {
		return explicit
	}
	if preferred < explicit {
		return preferred
	}
	return explicit
}

func intPointerValue(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}
