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

type teamProfileToolResult struct {
	Operation string                    `json:"operation"`
	Profile   *team.TeamProfile         `json:"profile,omitempty"`
	Version   *team.TeamProfileVersion  `json:"version,omitempty"`
	Profiles  []team.TeamProfile        `json:"profiles,omitempty"`
	Builtins  []team.TeamBuiltInProfile `json:"built_in_profiles,omitempty"`
}

type teamWorkflowToolResult struct {
	Operation string                    `json:"operation"`
	Workflow  *team.TeamWorkflow        `json:"workflow,omitempty"`
	Version   *team.TeamWorkflowVersion `json:"version,omitempty"`
	Workflows []team.TeamWorkflow       `json:"workflows,omitempty"`
}

type teamDefinitionToolResult struct {
	Operation   string                              `json:"operation"`
	Definition  *team.TeamDefinition                `json:"definition,omitempty"`
	Revision    *team.TeamDefinitionVersion         `json:"revision,omitempty"`
	Validation  *team.TeamBlueprintValidationReport `json:"validation,omitempty"`
	Definitions []team.TeamDefinition               `json:"definitions,omitempty"`
}

type teamPlanToolResult struct {
	Operation string                 `json:"operation"`
	Plan      *team.TeamPlan         `json:"plan,omitempty"`
	Revision  *team.TeamPlanRevision `json:"revision,omitempty"`
	Plans     []team.TeamPlan        `json:"plans,omitempty"`
}

func teamProductToolDefinitions(store team.Store) []types.ToolDefinition {
	definitions := make([]types.ToolDefinition, 0, 20)
	if _, ok := store.(team.TeamProfileRegistry); ok {
		definitions = append(definitions, teamProfileToolDefinitions()...)
	}
	if _, ok := store.(team.TeamWorkflowRegistry); ok {
		definitions = append(definitions, teamWorkflowToolDefinitions()...)
	}
	if _, ok := store.(team.TeamDefinitionRunStore); ok {
		definitions = append(definitions, teamDefinitionToolDefinitions(store)...)
	}
	if _, ok := store.(team.TeamPlanRegistry); ok {
		definitions = append(definitions, teamPlanToolDefinitions()...)
		_, definitionsOK := store.(team.TeamDefinitionRunStore)
		_, blueprintsOK := store.(team.TeamDefinitionBlueprintStore)
		_, directoryOK := store.(team.TeamDefinitionDirectoryStore)
		if definitionsOK && blueprintsOK && directoryOK {
			definitions = append(definitions, teamPlanCompileToolDefinition())
		}
	}
	return definitions
}

func teamProfileToolDefinitions() []types.ToolDefinition {
	return []types.ToolDefinition{
		teamListToolDefinition(ToolTeamProfileList, "List Team Profiles in the trusted owner/workspace scope, including immutable built-in templates.", map[string]interface{}{
			"status": stringProperty("Optional Profile status filter: draft, published, or archived."),
		}),
		teamReadToolDefinition(ToolTeamProfileRead, "Read a Team Profile and its latest immutable version in the trusted owner/workspace scope.", "profile_id", "Team Profile ID."),
		teamWriteToolDefinition(ToolTeamProfileCreate, "Create a Team Profile draft from a strict Teammate Profile v1 config. Owner/workspace and creator are taken from trusted turn identity.", map[string]interface{}{
			"config": objectProperty("Teammate Profile v1 JSON object."),
		}, "config"),
		teamWriteToolDefinition(ToolTeamProfileUpdate, "Update a Team Profile by appending a revision with the expected latest_version compare-and-swap fence.", map[string]interface{}{
			"profile_id":       stringProperty("Team Profile ID."),
			"expected_version": integerProperty("Current latest Profile version."),
			"config":           objectProperty("Complete Teammate Profile v1 JSON object for the next revision."),
		}, "profile_id", "expected_version", "config"),
		teamWriteToolDefinition(ToolTeamProfilePublish, "Publish an immutable Team Profile version. This does not publish a Team Blueprint or start a Team Run.", map[string]interface{}{
			"profile_id":       stringProperty("Team Profile ID."),
			"expected_version": integerProperty("Current latest Profile version."),
			"version":          integerProperty("Optional exact Profile version to publish; defaults to expected_version."),
		}, "profile_id", "expected_version"),
	}
}

func teamWorkflowToolDefinitions() []types.ToolDefinition {
	return []types.ToolDefinition{
		teamListToolDefinition(ToolTeamWorkflowList, "List Team Workflows in the trusted owner/workspace scope.", map[string]interface{}{
			"status": stringProperty("Optional Workflow status filter: draft, published, or archived."),
		}),
		teamReadToolDefinition(ToolTeamWorkflowRead, "Read a Team Workflow and its latest immutable version in the trusted owner/workspace scope.", "workflow_id", "Team Workflow ID."),
		teamWriteToolDefinition(ToolTeamWorkflowCreate, "Create a Team Workflow draft from a strict Workflow v1 config. Its task templates define the task graph later compiled into a Team Plan.", map[string]interface{}{
			"config": objectProperty("Team Workflow v1 JSON object."),
		}, "config"),
		teamWriteToolDefinition(ToolTeamWorkflowUpdate, "Update a Team Workflow by appending a revision with the expected latest_version compare-and-swap fence.", map[string]interface{}{
			"workflow_id":      stringProperty("Team Workflow ID."),
			"expected_version": integerProperty("Current latest Workflow version."),
			"config":           objectProperty("Complete Team Workflow v1 JSON object for the next revision."),
		}, "workflow_id", "expected_version", "config"),
		teamWriteToolDefinition(ToolTeamWorkflowPublish, "Publish an immutable Team Workflow version. A published Team Blueprint must reference a published Workflow.", map[string]interface{}{
			"workflow_id":      stringProperty("Team Workflow ID."),
			"expected_version": integerProperty("Current latest Workflow version."),
			"version":          integerProperty("Optional exact Workflow version to publish; defaults to expected_version."),
		}, "workflow_id", "expected_version"),
	}
}

func teamDefinitionToolDefinitions(store team.Store) []types.ToolDefinition {
	definitions := []types.ToolDefinition{
		teamListToolDefinition(ToolTeamDefinitionList, "List Team Definitions in the trusted owner/workspace scope. Drafts are included here but never appear in available_teams.", nil),
		teamReadToolDefinition(ToolTeamDefinitionRead, "Read a Team Definition and its current Team Blueprint config in the trusted owner/workspace scope.", "definition_id", "Team Definition ID."),
		teamWriteToolDefinition(ToolTeamDefinitionCreate, "Create a Team Definition draft containing a strict Team Blueprint v1 config. This does not validate, publish, compile a plan, or start a Run.", map[string]interface{}{
			"name":        stringProperty("Human-readable Team Definition name."),
			"description": stringProperty("Optional description."),
			"config":      objectProperty("Team Blueprint v1 JSON object."),
		}, "name", "config"),
		teamWriteToolDefinition(ToolTeamDefinitionUpdate, "Update a Team Definition draft using expected_version compare-and-swap. Published revisions remain immutable.", map[string]interface{}{
			"definition_id":    stringProperty("Team Definition ID."),
			"expected_version": integerProperty("Current Definition version."),
			"name":             stringProperty("Human-readable Team Definition name."),
			"description":      stringProperty("Optional description."),
			"config":           objectProperty("Complete Team Blueprint v1 JSON object."),
		}, "definition_id", "expected_version", "name", "config"),
		teamDefinitionValidateToolDefinition(),
		teamWriteToolDefinition(ToolTeamDefinitionPublish, "Publish a validated Team Blueprint as an immutable revision. This does not create a Run or start execution.", map[string]interface{}{
			"definition_id":    stringProperty("Team Definition ID."),
			"expected_version": integerProperty("Current Definition version; required for compare-and-swap."),
		}, "definition_id", "expected_version"),
		teamReadVersionToolDefinition(),
	}
	blueprints, ok := store.(team.TeamDefinitionBlueprintStore)
	if !ok || blueprints == nil {
		filtered := definitions[:0]
		for _, definition := range definitions {
			if definition.Name != ToolTeamDefinitionValidate &&
				definition.Name != ToolTeamDefinitionPublish &&
				definition.Name != ToolTeamDefinitionReadVersion {
				filtered = append(filtered, definition)
			}
		}
		return filtered
	}
	return definitions
}

func teamPlanToolDefinitions() []types.ToolDefinition {
	return []types.ToolDefinition{
		teamListToolDefinition(ToolTeamPlanList, "List compiled Team Plans in the trusted owner/workspace scope.", map[string]interface{}{
			"status": stringProperty("Optional Team Plan status filter."),
		}),
		teamReadToolDefinition(ToolTeamPlanRead, "Read a Team Plan and its latest immutable task-graph revision in the trusted owner/workspace scope.", "plan_id", "Team Plan ID."),
	}
}

func teamPlanCompileToolDefinition() types.ToolDefinition {
	return teamWriteToolDefinition(ToolTeamPlanCompile, "Compile a published Team Blueprint revision and its published Workflow into a new immutable task-graph Plan revision. Compilation does not start a Run.", map[string]interface{}{
		"blueprint_key":     stringProperty("Published Blueprint key from available_teams. Mutually exclusive with definition_id."),
		"definition_id":     stringProperty("Published Team Definition ID. Mutually exclusive with blueprint_key."),
		"blueprint_version": integerProperty("Optional exact published Blueprint version."),
		"goal":              stringProperty("Concrete goal to compile into the Plan."),
		"plan_id":           stringProperty("Optional existing Team Plan ID to append a revision to."),
		"expected_revision": integerProperty("Required with plan_id; current latest Plan revision."),
	}, "goal")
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
		Name:        ToolTeamDefinitionReadVersion,
		Description: "Read an immutable published Team Blueprint revision by Definition ID and exact version.",
		Metadata:    teamProductReadMetadata(),
		Parameters: objectSchema(map[string]interface{}{
			"definition_id": stringProperty("Team Definition ID."),
			"version":       integerProperty("Positive immutable published Blueprint version."),
		}, []string{"definition_id", "version"}),
	}
}

func teamDefinitionValidateToolDefinition() types.ToolDefinition {
	return types.ToolDefinition{
		Name:        ToolTeamDefinitionValidate,
		Description: "Validate a persisted Team Blueprint draft. Profile/Workflow resolution warnings are reported; publication performs authoritative resolution.",
		Metadata:    teamProductReadMetadata(),
		Parameters: objectSchema(map[string]interface{}{
			"definition_id":    stringProperty("Team Definition ID."),
			"expected_version": integerProperty("Optional expected Definition version."),
		}, []string{"definition_id"}),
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
	case ToolTeamProfileList, ToolTeamProfileRead, ToolTeamProfileCreate, ToolTeamProfileUpdate, ToolTeamProfilePublish:
		return b.executeTeamProfileTool(ctx, toolName, args, identity)
	case ToolTeamWorkflowList, ToolTeamWorkflowRead, ToolTeamWorkflowCreate, ToolTeamWorkflowUpdate, ToolTeamWorkflowPublish:
		return b.executeTeamWorkflowTool(ctx, toolName, args, identity)
	case ToolTeamDefinitionList, ToolTeamDefinitionRead, ToolTeamDefinitionCreate, ToolTeamDefinitionUpdate,
		ToolTeamDefinitionValidate, ToolTeamDefinitionPublish, ToolTeamDefinitionReadVersion:
		return b.executeTeamDefinitionTool(ctx, toolName, args, identity)
	case ToolTeamPlanList, ToolTeamPlanRead, ToolTeamPlanCompile:
		return b.executeTeamPlanTool(ctx, sessionID, toolCallID, toolName, args, identity)
	default:
		return nil, nil, fmt.Errorf("unknown Team product tool: %s", strings.TrimSpace(toolName))
	}
}

func (b *Broker) executeTeamProfileTool(
	ctx context.Context, toolName string, args map[string]interface{}, identity team.ProductIdentity,
) (interface{}, map[string]interface{}, error) {
	registry, ok := b.TeamStore.(team.TeamProfileRegistry)
	if !ok || registry == nil {
		return nil, nil, fmt.Errorf("Team Profile Registry is unavailable")
	}
	switch normalizeToolName(toolName) {
	case ToolTeamProfileList:
		limit, err := teamProductLimit(toolName, args)
		if err != nil {
			return nil, nil, err
		}
		status := teamStringArg(args, "status")
		profiles, err := registry.ListTeamProfiles(ctx, identity.OwnerID, identity.WorkspaceID, status, limit)
		if err != nil {
			return nil, nil, err
		}
		return teamProfileToolResult{Operation: ToolTeamProfileList, Profiles: profiles, Builtins: team.BuiltInTeamProfiles()}, map[string]interface{}{
			"count": len(profiles), "built_in_count": len(team.BuiltInTeamProfiles()),
		}, nil
	case ToolTeamProfileRead:
		profileID := teamRequiredStringArg(args, "profile_id")
		profile, err := registry.GetTeamProfile(ctx, identity.OwnerID, identity.WorkspaceID, profileID)
		if err != nil {
			return nil, nil, err
		}
		if profile == nil {
			return nil, nil, team.ErrTeamProfileNotFound
		}
		version, err := registry.GetTeamProfileVersion(ctx, identity.OwnerID, identity.WorkspaceID, profile.ID, profile.LatestVersion)
		if err != nil {
			return nil, nil, err
		}
		return teamProfileToolResult{Operation: ToolTeamProfileRead, Profile: profile, Version: version}, map[string]interface{}{
			"profile_id": profile.ID, "version": profile.LatestVersion,
		}, nil
	case ToolTeamProfileCreate:
		config, err := teamProductConfigArg(args)
		if err != nil {
			return nil, nil, err
		}
		profile, err := registry.CreateTeamProfile(ctx, team.TeamProfileCreateRequest{
			OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID, CreatedBy: identity.OwnerID, Config: config,
		})
		if err != nil {
			return nil, nil, err
		}
		version, err := registry.GetTeamProfileVersion(ctx, identity.OwnerID, identity.WorkspaceID, profile.ID, profile.LatestVersion)
		if err != nil {
			return nil, nil, err
		}
		return teamProfileToolResult{Operation: ToolTeamProfileCreate, Profile: profile, Version: version}, map[string]interface{}{
			"profile_id": profile.ID, "profile_key": profile.ProfileKey, "version": profile.LatestVersion,
		}, nil
	case ToolTeamProfileUpdate:
		profileID := teamRequiredStringArg(args, "profile_id")
		expectedVersion, err := teamRequiredVersionArg(toolName, args, "expected_version")
		if err != nil {
			return nil, nil, err
		}
		config, err := teamProductConfigArg(args)
		if err != nil {
			return nil, nil, err
		}
		profile, err := registry.UpdateTeamProfile(ctx, team.TeamProfileUpdateRequest{
			ID: profileID, OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
			ExpectedVersion: expectedVersion, CreatedBy: identity.OwnerID, Config: config,
		})
		if err != nil {
			return nil, nil, err
		}
		version, err := registry.GetTeamProfileVersion(ctx, identity.OwnerID, identity.WorkspaceID, profile.ID, profile.LatestVersion)
		if err != nil {
			return nil, nil, err
		}
		return teamProfileToolResult{Operation: ToolTeamProfileUpdate, Profile: profile, Version: version}, map[string]interface{}{
			"profile_id": profile.ID, "version": profile.LatestVersion,
		}, nil
	case ToolTeamProfilePublish:
		profileID := teamRequiredStringArg(args, "profile_id")
		expectedVersion, err := teamRequiredVersionArg(toolName, args, "expected_version")
		if err != nil {
			return nil, nil, err
		}
		versionNumber, versionSet, err := toolArgInt64(toolName, args, "version")
		if err != nil {
			return nil, nil, err
		}
		if !versionSet {
			versionNumber = expectedVersion
		}
		profile, err := registry.PublishTeamProfile(ctx, team.TeamProfilePublishRequest{
			ID: profileID, OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
			ExpectedVersion: expectedVersion, Version: versionNumber,
		})
		if err != nil {
			return nil, nil, err
		}
		version, err := registry.GetTeamProfileVersion(ctx, identity.OwnerID, identity.WorkspaceID, profile.ID, profile.PublishedVersion)
		if err != nil {
			return nil, nil, err
		}
		return teamProfileToolResult{Operation: ToolTeamProfilePublish, Profile: profile, Version: version}, map[string]interface{}{
			"profile_id": profile.ID, "published_version": profile.PublishedVersion,
		}, nil
	default:
		return nil, nil, fmt.Errorf("unknown Team Profile tool: %s", normalizeToolName(toolName))
	}
}

func (b *Broker) executeTeamWorkflowTool(
	ctx context.Context, toolName string, args map[string]interface{}, identity team.ProductIdentity,
) (interface{}, map[string]interface{}, error) {
	registry, ok := b.TeamStore.(team.TeamWorkflowRegistry)
	if !ok || registry == nil {
		return nil, nil, fmt.Errorf("Team Workflow Registry is unavailable")
	}
	switch normalizeToolName(toolName) {
	case ToolTeamWorkflowList:
		limit, err := teamProductLimit(toolName, args)
		if err != nil {
			return nil, nil, err
		}
		workflows, err := registry.ListTeamWorkflows(
			ctx, identity.OwnerID, identity.WorkspaceID, teamStringArg(args, "status"), limit,
		)
		if err != nil {
			return nil, nil, err
		}
		return teamWorkflowToolResult{Operation: ToolTeamWorkflowList, Workflows: workflows}, map[string]interface{}{
			"count": len(workflows),
		}, nil
	case ToolTeamWorkflowRead:
		workflowID := teamRequiredStringArg(args, "workflow_id")
		workflow, err := registry.GetTeamWorkflow(ctx, identity.OwnerID, identity.WorkspaceID, workflowID)
		if err != nil {
			return nil, nil, err
		}
		if workflow == nil {
			return nil, nil, team.ErrTeamWorkflowNotFound
		}
		version, err := registry.GetTeamWorkflowVersion(ctx, identity.OwnerID, identity.WorkspaceID, workflow.ID, workflow.LatestVersion)
		if err != nil {
			return nil, nil, err
		}
		return teamWorkflowToolResult{Operation: ToolTeamWorkflowRead, Workflow: workflow, Version: version}, map[string]interface{}{
			"workflow_id": workflow.ID, "version": workflow.LatestVersion,
		}, nil
	case ToolTeamWorkflowCreate:
		config, err := teamProductConfigArg(args)
		if err != nil {
			return nil, nil, err
		}
		workflow, err := registry.CreateTeamWorkflow(ctx, team.TeamWorkflowCreateRequest{
			OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID, CreatedBy: identity.OwnerID, Config: config,
		})
		if err != nil {
			return nil, nil, err
		}
		version, err := registry.GetTeamWorkflowVersion(ctx, identity.OwnerID, identity.WorkspaceID, workflow.ID, workflow.LatestVersion)
		if err != nil {
			return nil, nil, err
		}
		return teamWorkflowToolResult{Operation: ToolTeamWorkflowCreate, Workflow: workflow, Version: version}, map[string]interface{}{
			"workflow_id": workflow.ID, "workflow_key": workflow.WorkflowKey, "version": workflow.LatestVersion,
		}, nil
	case ToolTeamWorkflowUpdate:
		workflowID := teamRequiredStringArg(args, "workflow_id")
		expectedVersion, err := teamRequiredVersionArg(toolName, args, "expected_version")
		if err != nil {
			return nil, nil, err
		}
		config, err := teamProductConfigArg(args)
		if err != nil {
			return nil, nil, err
		}
		workflow, err := registry.UpdateTeamWorkflow(ctx, team.TeamWorkflowUpdateRequest{
			ID: workflowID, OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
			ExpectedVersion: expectedVersion, CreatedBy: identity.OwnerID, Config: config,
		})
		if err != nil {
			return nil, nil, err
		}
		version, err := registry.GetTeamWorkflowVersion(ctx, identity.OwnerID, identity.WorkspaceID, workflow.ID, workflow.LatestVersion)
		if err != nil {
			return nil, nil, err
		}
		return teamWorkflowToolResult{Operation: ToolTeamWorkflowUpdate, Workflow: workflow, Version: version}, map[string]interface{}{
			"workflow_id": workflow.ID, "version": workflow.LatestVersion,
		}, nil
	case ToolTeamWorkflowPublish:
		workflowID := teamRequiredStringArg(args, "workflow_id")
		expectedVersion, err := teamRequiredVersionArg(toolName, args, "expected_version")
		if err != nil {
			return nil, nil, err
		}
		versionNumber, versionSet, err := toolArgInt64(toolName, args, "version")
		if err != nil {
			return nil, nil, err
		}
		if !versionSet {
			versionNumber = expectedVersion
		}
		workflow, err := registry.PublishTeamWorkflow(ctx, team.TeamWorkflowPublishRequest{
			ID: workflowID, OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
			ExpectedVersion: expectedVersion, Version: versionNumber,
		})
		if err != nil {
			return nil, nil, err
		}
		version, err := registry.GetTeamWorkflowVersion(ctx, identity.OwnerID, identity.WorkspaceID, workflow.ID, workflow.PublishedVersion)
		if err != nil {
			return nil, nil, err
		}
		return teamWorkflowToolResult{Operation: ToolTeamWorkflowPublish, Workflow: workflow, Version: version}, map[string]interface{}{
			"workflow_id": workflow.ID, "published_version": workflow.PublishedVersion,
		}, nil
	default:
		return nil, nil, fmt.Errorf("unknown Team Workflow tool: %s", normalizeToolName(toolName))
	}
}

func (b *Broker) executeTeamDefinitionTool(
	ctx context.Context, toolName string, args map[string]interface{}, identity team.ProductIdentity,
) (interface{}, map[string]interface{}, error) {
	store, ok := b.TeamStore.(team.TeamDefinitionRunStore)
	if !ok || store == nil {
		return nil, nil, fmt.Errorf("Team Definition Registry is unavailable")
	}
	switch normalizeToolName(toolName) {
	case ToolTeamDefinitionList:
		limit, err := teamProductLimit(toolName, args)
		if err != nil {
			return nil, nil, err
		}
		definitions, err := store.ListTeamDefinitions(ctx, identity.OwnerID, identity.WorkspaceID, limit)
		if err != nil {
			return nil, nil, err
		}
		return teamDefinitionToolResult{Operation: ToolTeamDefinitionList, Definitions: definitions}, map[string]interface{}{
			"count": len(definitions),
		}, nil
	case ToolTeamDefinitionRead:
		definitionID := teamRequiredStringArg(args, "definition_id")
		definition, err := store.GetTeamDefinition(ctx, identity.OwnerID, definitionID)
		if err != nil {
			return nil, nil, err
		}
		if definition == nil || definition.WorkspaceID != identity.WorkspaceID {
			return nil, nil, team.ErrTeamDefinitionNotFound
		}
		return teamDefinitionToolResult{Operation: ToolTeamDefinitionRead, Definition: definition}, map[string]interface{}{
			"definition_id": definition.ID, "version": definition.Version, "status": definition.Status,
		}, nil
	case ToolTeamDefinitionCreate:
		name := teamRequiredStringArg(args, "name")
		description, _ := args["description"].(string)
		config, err := teamProductConfigArg(args)
		if err != nil {
			return nil, nil, err
		}
		definition, err := store.CreateTeamDefinition(ctx, team.TeamDefinitionCreateRequest{
			OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
			Name: name, Description: description, Config: config,
		})
		if err != nil {
			return nil, nil, err
		}
		return teamDefinitionToolResult{Operation: ToolTeamDefinitionCreate, Definition: definition}, map[string]interface{}{
			"definition_id": definition.ID, "version": definition.Version, "status": definition.Status,
		}, nil
	case ToolTeamDefinitionUpdate:
		definitionID := teamRequiredStringArg(args, "definition_id")
		expectedVersion, err := teamRequiredVersionArg(toolName, args, "expected_version")
		if err != nil {
			return nil, nil, err
		}
		current, err := store.GetTeamDefinition(ctx, identity.OwnerID, definitionID)
		if err != nil {
			return nil, nil, err
		}
		if current == nil || current.WorkspaceID != identity.WorkspaceID {
			return nil, nil, team.ErrTeamDefinitionNotFound
		}
		config, err := teamProductConfigArg(args)
		if err != nil {
			return nil, nil, err
		}
		definition, err := store.UpdateTeamDefinition(ctx, team.TeamDefinitionUpdateRequest{
			ID: definitionID, OwnerID: identity.OwnerID, ExpectedVersion: expectedVersion,
			Name: teamRequiredStringArg(args, "name"), Description: teamStringArg(args, "description"), Config: config,
		})
		if err != nil {
			return nil, nil, err
		}
		if definition.WorkspaceID != identity.WorkspaceID {
			return nil, nil, team.ErrTeamDefinitionNotFound
		}
		return teamDefinitionToolResult{Operation: ToolTeamDefinitionUpdate, Definition: definition}, map[string]interface{}{
			"definition_id": definition.ID, "version": definition.Version,
		}, nil
	case ToolTeamDefinitionValidate:
		blueprints, ok := b.TeamStore.(team.TeamDefinitionBlueprintStore)
		if !ok || blueprints == nil {
			return nil, nil, fmt.Errorf("Team Blueprint validation is unavailable")
		}
		definitionID := teamRequiredStringArg(args, "definition_id")
		expectedVersion, expectedSet, err := toolArgInt64(toolName, args, "expected_version")
		if err != nil {
			return nil, nil, err
		}
		if !expectedSet {
			expectedVersion = 0
		}
		report, err := blueprints.ValidateTeamDefinition(ctx, team.TeamDefinitionBlueprintRequest{
			OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
			DefinitionID: definitionID, ExpectedVersion: expectedVersion,
		})
		if err != nil {
			return nil, nil, err
		}
		return teamDefinitionToolResult{Operation: ToolTeamDefinitionValidate, Validation: report}, map[string]interface{}{
			"definition_id": report.DefinitionID, "version": report.Version, "valid": report.Valid,
			"finding_count": len(report.Findings),
		}, nil
	case ToolTeamDefinitionPublish:
		blueprints, ok := b.TeamStore.(team.TeamDefinitionBlueprintStore)
		if !ok || blueprints == nil {
			return nil, nil, fmt.Errorf("Team Blueprint publication is unavailable")
		}
		definitionID := teamRequiredStringArg(args, "definition_id")
		expectedVersion, err := teamRequiredVersionArg(toolName, args, "expected_version")
		if err != nil {
			return nil, nil, err
		}
		definition, revision, err := blueprints.PublishTeamDefinition(ctx, team.TeamDefinitionBlueprintRequest{
			OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
			DefinitionID: definitionID, ExpectedVersion: expectedVersion, CreatedBy: identity.OwnerID,
		})
		if err != nil {
			return nil, nil, err
		}
		return teamDefinitionToolResult{Operation: ToolTeamDefinitionPublish, Definition: definition, Revision: revision}, map[string]interface{}{
			"definition_id": definition.ID, "version": revision.Version, "blueprint_key": teamBlueprintKey(revision.Config),
			"status": definition.Status,
		}, nil
	case ToolTeamDefinitionReadVersion:
		blueprints, ok := b.TeamStore.(team.TeamDefinitionBlueprintStore)
		if !ok || blueprints == nil {
			return nil, nil, fmt.Errorf("Team Blueprint version reads are unavailable")
		}
		version, err := teamRequiredVersionArg(toolName, args, "version")
		if err != nil {
			return nil, nil, err
		}
		definitionID := teamRequiredStringArg(args, "definition_id")
		revision, err := blueprints.GetTeamDefinitionVersion(
			ctx, identity.OwnerID, identity.WorkspaceID, definitionID, version,
		)
		if err != nil {
			return nil, nil, err
		}
		return teamDefinitionToolResult{Operation: ToolTeamDefinitionReadVersion, Revision: revision}, map[string]interface{}{
			"definition_id": definitionID, "version": revision.Version,
		}, nil
	default:
		return nil, nil, fmt.Errorf("unknown Team Definition tool: %s", normalizeToolName(toolName))
	}
}

func (b *Broker) executeTeamPlanTool(
	ctx context.Context,
	sessionID string,
	toolCallID string,
	toolName string,
	args map[string]interface{},
	identity team.ProductIdentity,
) (interface{}, map[string]interface{}, error) {
	registry, ok := b.TeamStore.(team.TeamPlanRegistry)
	if !ok || registry == nil {
		return nil, nil, fmt.Errorf("Team Plan Registry is unavailable")
	}
	switch normalizeToolName(toolName) {
	case ToolTeamPlanList:
		limit, err := teamProductLimit(toolName, args)
		if err != nil {
			return nil, nil, err
		}
		plans, err := registry.ListTeamPlans(ctx, identity.OwnerID, identity.WorkspaceID, teamStringArg(args, "status"), limit)
		if err != nil {
			return nil, nil, err
		}
		return teamPlanToolResult{Operation: ToolTeamPlanList, Plans: plans}, map[string]interface{}{
			"count": len(plans),
		}, nil
	case ToolTeamPlanRead:
		planID := teamRequiredStringArg(args, "plan_id")
		plan, err := registry.GetTeamPlan(ctx, identity.OwnerID, identity.WorkspaceID, planID)
		if err != nil {
			return nil, nil, err
		}
		if plan == nil {
			return nil, nil, team.ErrTeamPlanNotFound
		}
		result := teamPlanToolResult{Operation: ToolTeamPlanRead, Plan: plan}
		if plan.LatestRevision > 0 {
			result.Revision, err = registry.GetTeamPlanRevision(ctx, identity.OwnerID, identity.WorkspaceID, plan.ID, plan.LatestRevision)
			if err != nil {
				return nil, nil, err
			}
		}
		return result, map[string]interface{}{
			"plan_id": plan.ID, "revision": plan.LatestRevision, "task_count": teamPlanTaskCount(result.Revision),
		}, nil
	case ToolTeamPlanCompile:
		return b.executeTeamPlanCompile(ctx, sessionID, toolCallID, args, identity, registry)
	default:
		return nil, nil, fmt.Errorf("unknown Team Plan tool: %s", normalizeToolName(toolName))
	}
}

func (b *Broker) executeTeamPlanCompile(
	ctx context.Context,
	sessionID string,
	toolCallID string,
	args map[string]interface{},
	identity team.ProductIdentity,
	registry team.TeamPlanRegistry,
) (interface{}, map[string]interface{}, error) {
	definitionID := teamStringArg(args, "definition_id")
	blueprintKey := teamStringArg(args, "blueprint_key")
	versionValue, versionSet, err := toolArgInt64(ToolTeamPlanCompile, args, "blueprint_version")
	if err != nil {
		return nil, nil, err
	}
	requestedVersion := int64(0)
	if versionSet {
		requestedVersion = versionValue
	}
	if selected, ok := team.TeamReferenceFromContext(ctx); ok {
		definitionID = selected.DefinitionID
		blueprintKey = ""
		requestedVersion = selected.Version
	}
	if (definitionID == "") == (blueprintKey == "") {
		return nil, nil, fmt.Errorf("exactly one of blueprint_key or definition_id is required")
	}
	if requestedVersion < 0 {
		return nil, nil, fmt.Errorf("blueprint_version must not be negative")
	}
	if versionSet && requestedVersion <= 0 {
		return nil, nil, fmt.Errorf("blueprint_version must be positive when provided")
	}
	goal := teamRequiredStringArg(args, "goal")
	definitions, ok := b.TeamStore.(team.TeamDefinitionRunStore)
	if !ok || definitions == nil {
		return nil, nil, fmt.Errorf("Team Definition Registry is unavailable")
	}
	blueprints, ok := b.TeamStore.(team.TeamDefinitionBlueprintStore)
	if !ok || blueprints == nil {
		return nil, nil, fmt.Errorf("Team Blueprint versions are unavailable")
	}
	directory, ok := b.TeamStore.(team.TeamDefinitionDirectoryStore)
	if !ok || directory == nil {
		return nil, nil, fmt.Errorf("published Team Blueprint directory is unavailable")
	}
	definition, publishedVersion, err := resolvePublishedTeamDefinition(
		ctx, definitions, blueprints, directory, identity, definitionID, blueprintKey, requestedVersion,
	)
	if err != nil {
		return nil, nil, err
	}
	planID := teamStringArg(args, "plan_id")
	expectedRevision, revisionSet, err := toolArgInt64(ToolTeamPlanCompile, args, "expected_revision")
	if err != nil {
		return nil, nil, err
	}
	if planID == "" && revisionSet {
		return nil, nil, fmt.Errorf("expected_revision requires plan_id")
	}
	if planID != "" && (!revisionSet || expectedRevision <= 0) {
		return nil, nil, fmt.Errorf("positive expected_revision is required with plan_id")
	}
	idempotencyKey := teamRunToolIdempotencyKey(
		"plan_compile",
		strings.Join([]string{sessionID, definition.ID, fmt.Sprint(publishedVersion), planID, fmt.Sprint(expectedRevision), goal}, "\x00"),
		toolCallID,
	)
	plan, revision, err := registry.CompileTeamPlan(ctx, team.TeamPlanCompileRequest{
		OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
		BlueprintID: definition.ID, BlueprintVersion: publishedVersion,
		PlanID: planID, ExpectedRevision: expectedRevision, Goal: goal,
		IdempotencyKey: idempotencyKey, CreatedBy: identity.OwnerID,
	})
	if err != nil {
		return nil, nil, err
	}
	result := teamPlanToolResult{Operation: ToolTeamPlanCompile, Plan: plan, Revision: revision}
	return result, map[string]interface{}{
		"plan_id": plan.ID, "revision": revision.Revision, "definition_id": definition.ID,
		"blueprint_version": publishedVersion, "task_count": teamPlanTaskCount(revision),
	}, nil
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

func teamBlueprintKey(raw json.RawMessage) string {
	var blueprint team.TeamBlueprint
	if err := json.Unmarshal(raw, &blueprint); err != nil {
		return ""
	}
	return blueprint.BlueprintKey
}

func teamPlanTaskCount(revision *team.TeamPlanRevision) int {
	if revision == nil {
		return 0
	}
	var config team.TeamPlanConfig
	if err := json.Unmarshal(revision.Config, &config); err != nil {
		return 0
	}
	return len(config.Tasks)
}
