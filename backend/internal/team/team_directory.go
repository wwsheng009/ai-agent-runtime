package team

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

const (
	// DefaultAvailableTeamsLimit bounds the model-visible catalog so a large
	// workspace cannot consume an unbounded amount of prompt context.
	DefaultAvailableTeamsLimit = 10
	// MaxAvailableTeamsLimit keeps the user-facing directory bounded while
	// allowing the Composer to search beyond the model prompt's small catalog.
	MaxAvailableTeamsLimit   = 100
	availableTeamTextLimit   = 512
	availableTeamMemberLimit = 16
)

var (
	ErrTeamDirectoryUnavailable = errors.New("team directory is unavailable")
	ErrTeamDirectoryIdentity    = errors.New("team directory owner and workspace are required")
)

// AvailableTeam is the intentionally small, read-only projection exposed to a
// chat model. It contains enough information to select a published Template,
// but never includes role prompts, tool policy, credentials, or mutable draft
// configuration.
type AvailableTeam struct {
	TemplateID       string                `json:"template_id"`
	TemplateKey      string                `json:"template_key"`
	Version          int64                 `json:"version"`
	Name             string                `json:"name"`
	Capability       string                `json:"capability,omitempty"`
	Members          []AvailableTeamMember `json:"members,omitempty"`
	GoalTemplate     string                `json:"goal_template,omitempty"`
	RequiresApproval bool                  `json:"requires_approval"`
}

type AvailableTeamMember struct {
	MemberKey   string `json:"member_key"`
	DisplayName string `json:"display_name,omitempty"`
	RoleName    string `json:"role_name,omitempty"`
	Lead        bool   `json:"lead,omitempty"`
}

// LoadAvailableTeamDirectory loads only published Team Templates in the exact
// owner/workspace scope supplied by the trusted caller. Invalid or stale
// published revisions are skipped instead of making the chat request fail;
// the store/list error itself is returned so callers can observe a degraded
// directory while still serving the user turn.
func LoadAvailableTeamDirectory(
	ctx context.Context,
	definitions TeamTemplateDirectoryStore,
	blueprints TeamTemplateRevisionStore,
	ownerID string,
	workspaceID string,
	limit int,
) ([]AvailableTeam, error) {
	ownerID = strings.TrimSpace(ownerID)
	workspaceID = strings.TrimSpace(workspaceID)
	if ownerID == "" || workspaceID == "" {
		return nil, ErrTeamDirectoryIdentity
	}
	if definitions == nil || blueprints == nil {
		return nil, ErrTeamDirectoryUnavailable
	}
	if limit <= 0 {
		limit = DefaultAvailableTeamsLimit
	}
	if limit > MaxAvailableTeamsLimit {
		limit = MaxAvailableTeamsLimit
	}

	records, err := definitions.ListPublishedTeamTemplates(ctx, ownerID, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	available := make([]AvailableTeam, 0, minInt(limit, len(records)))
	for _, definition := range records {
		if len(available) >= limit ||
			definition.Status != TeamTemplateStatusPublished ||
			definition.PublishedVersion <= 0 ||
			strings.TrimSpace(definition.OwnerID) != ownerID ||
			strings.TrimSpace(definition.WorkspaceID) != workspaceID ||
			strings.TrimSpace(definition.ID) == "" {
			continue
		}
		revision, err := blueprints.GetTeamTemplateVersion(
			ctx,
			ownerID,
			workspaceID,
			definition.ID,
			definition.PublishedVersion,
		)
		if err != nil || revision == nil || !revision.Published || revision.Version != definition.PublishedVersion {
			continue
		}
		blueprint, _, err := TeamTemplateConfigFromJSON(revision.Config)
		if err != nil || blueprint == nil {
			continue
		}
		item := availableTeamFromDefinition(definition, revision.Version, blueprint)
		if strings.TrimSpace(item.TemplateKey) == "" || strings.TrimSpace(item.Name) == "" {
			continue
		}
		available = append(available, item)
	}
	return available, nil
}

func availableTeamFromDefinition(definition TeamTemplate, version int64, blueprint *TeamTemplateConfig) AvailableTeam {
	item := AvailableTeam{
		TemplateID:   strings.TrimSpace(definition.ID),
		TemplateKey:  strings.TrimSpace(blueprint.TemplateKey),
		Version:      version,
		Name:         firstNonEmptyTeamDirectoryText(definition.Name, blueprint.Name),
		Capability:   compactTeamDirectoryText(firstNonEmptyTeamDirectoryText(definition.Description, blueprint.Description, blueprint.GoalTemplate)),
		GoalTemplate: compactTeamDirectoryText(blueprint.GoalTemplate),
		// Team Run start is an explicit confirmation boundary. S1 does not
		// expose a per-Definition approval override, so the safe directory
		// projection always advertises that boundary.
		RequiresApproval: true,
		Members:          make([]AvailableTeamMember, 0, len(blueprint.Members)+1),
	}
	item.Members = append(item.Members, AvailableTeamMember{
		MemberKey:   "lead",
		DisplayName: compactTeamDirectoryText(blueprint.Lead.Name),
		RoleName:    compactTeamDirectoryText(blueprint.Lead.Name),
		Lead:        true,
	})
	for _, member := range blueprint.Members {
		if !member.Enabled {
			continue
		}
		if len(item.Members) >= availableTeamMemberLimit {
			break
		}
		item.Members = append(item.Members, AvailableTeamMember{
			MemberKey:   strings.TrimSpace(member.MemberKey),
			DisplayName: compactTeamDirectoryText(member.DisplayName),
			RoleName:    compactTeamDirectoryText(member.Role.Name),
		})
	}
	return item
}

// RenderAvailableTeamsPrompt renders a request-scoped, machine-readable
// directory. The JSON envelope makes persisted names/descriptions data rather
// than prompt syntax, while the XML-like marker gives the model a stable
// section name to look up.
func RenderAvailableTeamsPrompt(teams []AvailableTeam) string {
	if len(teams) > DefaultAvailableTeamsLimit {
		teams = teams[:DefaultAvailableTeamsLimit]
	}
	projected := make([]AvailableTeam, len(teams))
	for index, item := range teams {
		projected[index] = compactAvailableTeam(item)
	}
	payload, err := json.MarshalIndent(struct {
		Teams []AvailableTeam `json:"teams"`
	}{Teams: projected}, "", "  ")
	if err != nil {
		return ""
	}
	lines := []string{
		"Available teams directory (read-only; do not start a run from this directory):",
		"<available_teams>",
		string(payload),
		"</available_teams>",
		"Each entry identifies a published Template. For team_run_create, pass exactly one lookup key from the entry (template_id or template_key, never both) together with version. A run start requires explicit user approval.",
	}
	if len(projected) == 0 {
		lines = append(lines, "No published teams are available in this workspace.")
	}
	return strings.Join(lines, "\n")
}

func compactAvailableTeam(item AvailableTeam) AvailableTeam {
	item.TemplateID = compactTeamDirectoryText(item.TemplateID)
	item.TemplateKey = compactTeamDirectoryText(item.TemplateKey)
	item.Name = compactTeamDirectoryText(item.Name)
	item.Capability = compactTeamDirectoryText(item.Capability)
	item.GoalTemplate = compactTeamDirectoryText(item.GoalTemplate)
	if len(item.Members) > availableTeamMemberLimit {
		item.Members = item.Members[:availableTeamMemberLimit]
	}
	members := make([]AvailableTeamMember, len(item.Members))
	for index, member := range item.Members {
		members[index] = AvailableTeamMember{
			MemberKey:   compactTeamDirectoryText(member.MemberKey),
			DisplayName: compactTeamDirectoryText(member.DisplayName),
			RoleName:    compactTeamDirectoryText(member.RoleName),
			Lead:        member.Lead,
		}
	}
	item.Members = members
	return item
}

func compactTeamDirectoryText(value string) string {
	value = strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
	if value == "" {
		return ""
	}
	if utf8.RuneCountInString(value) <= availableTeamTextLimit {
		return value
	}
	runes := []rune(value)
	return string(runes[:availableTeamTextLimit]) + "…"
}

func firstNonEmptyTeamDirectoryText(values ...string) string {
	for _, value := range values {
		if text := strings.TrimSpace(value); text != "" {
			return text
		}
	}
	return ""
}

func minInt(left, right int) int {
	if left < right {
		return left
	}
	return right
}
