package toolbroker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const teamProductToolLimit = 100

type teamTemplateToolResult struct {
	Operation  string                             `json:"operation"`
	Template   *team.TeamTemplate                 `json:"template,omitempty"`
	Revision   *team.TeamTemplateVersion          `json:"revision,omitempty"`
	Validation *team.TeamTemplateValidationReport `json:"validation,omitempty"`
	Templates  []team.TeamTemplate                `json:"templates,omitempty"`
}

func teamProductToolDefinitions(store team.Store) []types.ToolDefinition {
	definitions := make([]types.ToolDefinition, 0, 15)
	if _, ok := store.(team.TeamTemplateRunStore); ok {
		definitions = append(definitions, teamTemplateToolDefinitions(store)...)
	}
	return definitions
}

func teamTemplateToolDefinitions(store team.Store) []types.ToolDefinition {
	definitions := []types.ToolDefinition{
		teamListToolDefinition(ToolTeamTemplateList, "List Team Templates in the trusted owner/workspace scope. Drafts are included here but never appear in available_teams.", nil),
		teamReadToolDefinition(ToolTeamTemplateRead, "Read a Team Template and its current Team Template config in the trusted owner/workspace scope.", "template_id", "Team Template ID."),
		teamWriteToolDefinition(ToolTeamTemplateCreate, "Create a Team Template draft containing a strict Team Template v1 config. Use planning_mode=goal_driven in config for Lead planning without a Workflow. This does not validate, publish, compile a plan, or start a Run.", map[string]interface{}{
			"name":        stringProperty("Human-readable Team Template name."),
			"description": stringProperty("Optional description."),
			"config":      objectProperty("Team Template v1 JSON object."),
		}, "name", "config"),
		teamWriteToolDefinition(ToolTeamTemplateUpdate, "Update a Team Template draft using expected_version compare-and-swap. Published revisions remain immutable. Use planning_mode=goal_driven in config for Lead planning without a Workflow.", map[string]interface{}{
			"template_id":      stringProperty("Team Template ID."),
			"expected_version": integerProperty("Current Team Template version."),
			"name":             stringProperty("Human-readable Team Template name."),
			"description":      stringProperty("Optional description."),
			"config":           objectProperty("Complete Team Template v1 JSON object."),
		}, "template_id", "expected_version", "name", "config"),
		teamTemplateValidateToolDefinition(),
		teamWriteToolDefinition(ToolTeamTemplatePublish, "Publish a validated Team Template as an immutable revision. This does not create a Run or start execution.", map[string]interface{}{
			"template_id":      stringProperty("Team Template ID."),
			"expected_version": integerProperty("Current Team Template version; required for compare-and-swap."),
		}, "template_id", "expected_version"),
		teamReadVersionToolDefinition(),
	}
	blueprints, ok := store.(team.TeamTemplateRevisionStore)
	if !ok || blueprints == nil {
		filtered := definitions[:0]
		for _, definition := range definitions {
			if definition.Name != ToolTeamTemplateValidate &&
				definition.Name != ToolTeamTemplatePublish &&
				definition.Name != ToolTeamTemplateReadVersion {
				filtered = append(filtered, definition)
			}
		}
		return filtered
	}
	return definitions
}

func teamListToolDefinition(name, description string, extra map[string]interface{}) types.ToolDefinition {
	properties := map[string]interface{}{
		"limit": map[string]interface{}{"type": "integer", "minimum": 0, "description": "Optional page size; defaults to 100."},
	}
	for key, value := range extra {
		properties[key] = value
	}
	return types.ToolDefinition{
		Name:        name,
		Description: description,
		Metadata:    teamProductReadMetadata(),
		Parameters:  objectSchema(properties, nil),
	}
}

func teamReadToolDefinition(name, description, idKey, idDescription string) types.ToolDefinition {
	return types.ToolDefinition{
		Name:        name,
		Description: description,
		Metadata:    teamProductReadMetadata(),
		Parameters:  objectSchema(map[string]interface{}{idKey: stringProperty(idDescription)}, []string{idKey}),
	}
}

func teamReadVersionToolDefinition() types.ToolDefinition {
	return types.ToolDefinition{
		Name:        ToolTeamTemplateReadVersion,
		Description: "Read an immutable published Team Template revision by template ID and exact version.",
		Metadata:    teamProductReadMetadata(),
		Parameters: objectSchema(map[string]interface{}{
			"template_id": stringProperty("Team Template ID."),
			"version":     integerProperty("Positive immutable published Template version."),
		}, []string{"template_id", "version"}),
	}
}

func teamTemplateValidateToolDefinition() types.ToolDefinition {
	return types.ToolDefinition{
		Name:        ToolTeamTemplateValidate,
		Description: "Validate a persisted Team Template draft. Embedded RoleSpec, settings, and workflow schema findings are reported; publication performs authoritative validation.",
		Metadata:    teamProductReadMetadata(),
		Parameters: objectSchema(map[string]interface{}{
			"template_id":      stringProperty("Team Template ID."),
			"expected_version": integerProperty("Optional expected Team Template version."),
		}, []string{"template_id"}),
	}
}

func teamWriteToolDefinition(name, description string, properties map[string]interface{}, required ...string) types.ToolDefinition {
	return types.ToolDefinition{
		Name:        name,
		Description: description,
		Metadata: map[string]interface{}{
			"team_product_control_plane": true,
		},
		Parameters: objectSchema(properties, required),
	}
}

func teamProductReadMetadata() map[string]interface{} {
	return map[string]interface{}{"team_product_control_plane": true}
}

func objectSchema(properties map[string]interface{}, required []string) map[string]interface{} {
	schema := map[string]interface{}{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func stringProperty(description string) map[string]interface{} {
	return map[string]interface{}{"type": "string", "description": description}
}

func integerProperty(description string) map[string]interface{} {
	return map[string]interface{}{"type": "integer", "minimum": 1, "description": description}
}

func objectProperty(description string) map[string]interface{} {
	return map[string]interface{}{
		"type":                 "object",
		"additionalProperties": true,
		"description":          description,
	}
}

func (b *Broker) executeTeamProductTool(
	ctx context.Context,
	sessionID string,
	toolName string,
	args map[string]interface{},
	toolCallID string,
) (interface{}, map[string]interface{}, error) {
	if b == nil || b.TeamStore == nil {
		return nil, nil, fmt.Errorf("Team product store is not configured")
	}
	identity, ok := team.ProductIdentityFromContext(ctx)
	if !ok {
		return nil, nil, fmt.Errorf("trusted Team product identity is unavailable for this turn")
	}
	if hasActiveTeamRun(ctx) {
		return nil, nil, fmt.Errorf("%s is unavailable inside an active Team Run", normalizeToolName(toolName))
	}

	switch normalizeToolName(toolName) {
	case ToolTeamTemplateList, ToolTeamTemplateRead, ToolTeamTemplateCreate, ToolTeamTemplateUpdate,
		ToolTeamTemplateValidate, ToolTeamTemplatePublish, ToolTeamTemplateReadVersion:
		return b.executeTeamTemplateTool(ctx, toolName, args, identity)
	default:
		return nil, nil, fmt.Errorf("unknown Team product tool: %s", strings.TrimSpace(toolName))
	}
}

func (b *Broker) executeTeamTemplateTool(
	ctx context.Context, toolName string, args map[string]interface{}, identity team.ProductIdentity,
) (interface{}, map[string]interface{}, error) {
	store, ok := b.TeamStore.(team.TeamTemplateRunStore)
	if !ok || store == nil {
		return nil, nil, fmt.Errorf("Team Template Registry is unavailable")
	}
	switch normalizeToolName(toolName) {
	case ToolTeamTemplateList:
		limit, err := teamProductLimit(toolName, args)
		if err != nil {
			return nil, nil, err
		}
		definitions, err := store.ListTeamTemplates(ctx, identity.OwnerID, identity.WorkspaceID, limit)
		if err != nil {
			return nil, nil, err
		}
		return teamTemplateToolResult{Operation: ToolTeamTemplateList, Templates: definitions}, map[string]interface{}{
			"count": len(definitions),
		}, nil
	case ToolTeamTemplateRead:
		templateID := teamRequiredStringArg(args, "template_id")
		definition, err := store.GetTeamTemplate(ctx, identity.OwnerID, templateID)
		if err != nil {
			return nil, nil, err
		}
		if definition == nil || definition.WorkspaceID != identity.WorkspaceID {
			return nil, nil, team.ErrTeamTemplateNotFound
		}
		return teamTemplateToolResult{Operation: ToolTeamTemplateRead, Template: definition}, map[string]interface{}{
			"template_id": definition.ID, "version": definition.Version, "status": definition.Status,
		}, nil
	case ToolTeamTemplateCreate:
		name := teamRequiredStringArg(args, "name")
		description, _ := args["description"].(string)
		config, err := teamProductConfigArg(args)
		if err != nil {
			return nil, nil, err
		}
		definition, err := store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
			OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
			Name: name, Description: description, Config: config,
		})
		if err != nil {
			return nil, nil, err
		}
		return teamTemplateToolResult{Operation: ToolTeamTemplateCreate, Template: definition}, map[string]interface{}{
			"template_id": definition.ID, "version": definition.Version, "status": definition.Status,
		}, nil
	case ToolTeamTemplateUpdate:
		templateID := teamRequiredStringArg(args, "template_id")
		expectedVersion, err := teamRequiredVersionArg(toolName, args, "expected_version")
		if err != nil {
			return nil, nil, err
		}
		current, err := store.GetTeamTemplate(ctx, identity.OwnerID, templateID)
		if err != nil {
			return nil, nil, err
		}
		if current == nil || current.WorkspaceID != identity.WorkspaceID {
			return nil, nil, team.ErrTeamTemplateNotFound
		}
		config, err := teamProductConfigArg(args)
		if err != nil {
			return nil, nil, err
		}
		definition, err := store.UpdateTeamTemplate(ctx, team.TeamTemplateUpdateRequest{
			ID: templateID, OwnerID: identity.OwnerID, ExpectedVersion: expectedVersion,
			Name: teamRequiredStringArg(args, "name"), Description: teamStringArg(args, "description"), Config: config,
		})
		if err != nil {
			return nil, nil, err
		}
		if definition.WorkspaceID != identity.WorkspaceID {
			return nil, nil, team.ErrTeamTemplateNotFound
		}
		return teamTemplateToolResult{Operation: ToolTeamTemplateUpdate, Template: definition}, map[string]interface{}{
			"template_id": definition.ID, "version": definition.Version,
		}, nil
	case ToolTeamTemplateValidate:
		blueprints, ok := b.TeamStore.(team.TeamTemplateRevisionStore)
		if !ok || blueprints == nil {
			return nil, nil, fmt.Errorf("Team Template validation is unavailable")
		}
		templateID := teamRequiredStringArg(args, "template_id")
		expectedVersion, expectedSet, err := toolArgInt64(toolName, args, "expected_version")
		if err != nil {
			return nil, nil, err
		}
		if !expectedSet {
			expectedVersion = 0
		}
		report, err := blueprints.ValidateTeamTemplate(ctx, team.TeamTemplateRevisionRequest{
			OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
			TemplateID: templateID, ExpectedVersion: expectedVersion,
		})
		if err != nil {
			return nil, nil, err
		}
		return teamTemplateToolResult{Operation: ToolTeamTemplateValidate, Validation: report}, map[string]interface{}{
			"template_id": report.TemplateID, "version": report.Version, "valid": report.Valid,
			"finding_count": len(report.Findings),
		}, nil
	case ToolTeamTemplatePublish:
		blueprints, ok := b.TeamStore.(team.TeamTemplateRevisionStore)
		if !ok || blueprints == nil {
			return nil, nil, fmt.Errorf("Team Template publication is unavailable")
		}
		templateID := teamRequiredStringArg(args, "template_id")
		expectedVersion, err := teamRequiredVersionArg(toolName, args, "expected_version")
		if err != nil {
			return nil, nil, err
		}
		definition, revision, err := blueprints.PublishTeamTemplate(ctx, team.TeamTemplateRevisionRequest{
			OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
			TemplateID: templateID, ExpectedVersion: expectedVersion, CreatedBy: identity.OwnerID,
		})
		if err != nil {
			return nil, nil, err
		}
		return teamTemplateToolResult{Operation: ToolTeamTemplatePublish, Template: definition, Revision: revision}, map[string]interface{}{
			"template_id": definition.ID, "version": revision.Version, "template_key": teamTemplateKey(revision.Config),
			"status": definition.Status,
		}, nil
	case ToolTeamTemplateReadVersion:
		blueprints, ok := b.TeamStore.(team.TeamTemplateRevisionStore)
		if !ok || blueprints == nil {
			return nil, nil, fmt.Errorf("Team Template version reads are unavailable")
		}
		version, err := teamRequiredVersionArg(toolName, args, "version")
		if err != nil {
			return nil, nil, err
		}
		templateID := teamRequiredStringArg(args, "template_id")
		revision, err := blueprints.GetTeamTemplateVersion(
			ctx, identity.OwnerID, identity.WorkspaceID, templateID, version,
		)
		if err != nil {
			return nil, nil, err
		}
		return teamTemplateToolResult{Operation: ToolTeamTemplateReadVersion, Revision: revision}, map[string]interface{}{
			"template_id": templateID, "version": revision.Version,
		}, nil
	default:
		return nil, nil, fmt.Errorf("unknown Team Template tool: %s", normalizeToolName(toolName))
	}
}

func teamProductConfigArg(args map[string]interface{}) (json.RawMessage, error) {
	value, ok := args["config"]
	if !ok || value == nil {
		return nil, fmt.Errorf("config is required and must be a JSON object")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode config: %w", err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &object); err != nil || object == nil {
		return nil, fmt.Errorf("config must be a JSON object")
	}
	return json.RawMessage(encoded), nil
}

func teamRequiredStringArg(args map[string]interface{}, key string) string {
	value, _ := args[key].(string)
	return strings.TrimSpace(value)
}

func teamStringArg(args map[string]interface{}, key string) string {
	return teamRequiredStringArg(args, key)
}

func teamRequiredVersionArg(toolName string, args map[string]interface{}, key string) (int64, error) {
	value, set, err := toolArgInt64(toolName, args, key)
	if err != nil {
		return 0, err
	}
	if !set || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return value, nil
}

func teamProductLimit(toolName string, args map[string]interface{}) (int, error) {
	value, set, err := toolArgInt64(toolName, args, "limit")
	if err != nil {
		return 0, err
	}
	if !set {
		return teamProductToolLimit, nil
	}
	if value < 0 {
		return 0, fmt.Errorf("limit must not be negative")
	}
	if value == 0 {
		return teamProductToolLimit, nil
	}
	if value > 500 {
		value = 500
	}
	return int(value), nil
}

func teamTemplateKey(raw json.RawMessage) string {
	var blueprint team.TeamTemplateConfig
	if err := json.Unmarshal(raw, &blueprint); err != nil {
		return ""
	}
	return blueprint.TemplateKey
}
