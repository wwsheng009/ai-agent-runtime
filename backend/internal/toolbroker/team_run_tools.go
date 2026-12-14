package toolbroker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Team Run tools are product-resource tools, not legacy Team aliases.
// The caller's owner/workspace are always read from the trusted turn context.
const teamRunToolLimit = 100

type teamRunToolRun struct {
	ID                string `json:"id"`
	DefinitionID      string `json:"definition_id,omitempty"`
	DefinitionVersion int64  `json:"definition_version,omitempty"`
	PlanID            string `json:"plan_id,omitempty"`
	PlanRevision      int64  `json:"plan_revision,omitempty"`
	BlueprintID       string `json:"blueprint_definition_id,omitempty"`
	BlueprintVersion  int64  `json:"blueprint_version,omitempty"`
	Goal              string `json:"goal"`
	Status            string `json:"status"`
	Phase             string `json:"phase"`
	Version           int64  `json:"version"`
	EventSeq          int64  `json:"event_seq"`
	SummaryState      string `json:"summary_state"`
	LegacyTeamID      string `json:"legacy_team_id,omitempty"`
}

type teamRunCreateToolResult struct {
	Operation string                       `json:"operation"`
	DryRun    bool                         `json:"dry_run"`
	Run       teamRunToolRun               `json:"run"`
	Preflight *team.TeamRunPreflightReport `json:"preflight,omitempty"`
}

type teamRunStartToolResult struct {
	Operation string         `json:"operation"`
	Run       teamRunToolRun `json:"run"`
}

type teamRunStatusToolResult struct {
	Run              teamRunToolRun         `json:"run"`
	Tasks            []team.Task            `json:"tasks"`
	TaskCount        int                    `json:"task_count"`
	TasksTruncated   bool                   `json:"tasks_truncated"`
	Events           []team.TeamEventRecord `json:"events"`
	NextCursor       int64                  `json:"next_cursor"`
	LatestSummary    string                 `json:"latest_summary,omitempty"`
	LatestSummarySeq int64                  `json:"latest_summary_seq,omitempty"`
}

func teamRunToolDefinitions(store team.Store) []types.ToolDefinition {
	productStore, ok := store.(team.TeamDefinitionRunStore)
	if !ok || productStore == nil {
		return nil
	}
	blueprintStore, blueprintOK := store.(team.TeamDefinitionBlueprintStore)
	directoryStore, directoryOK := store.(team.TeamDefinitionDirectoryStore)
	_, preflightOK := store.(team.TeamRunPreflighter)
	if !blueprintOK || blueprintStore == nil || !directoryOK || directoryStore == nil || !preflightOK {
		return nil
	}
	definitions := []types.ToolDefinition{
		{
			Name: ToolTeamRunCreate,
			Description: "Create an inert Team Run draft from either a published Blueprint or an exact compiled Team Plan revision, then run preflight. " +
				"Use exactly one source: blueprint_key / definition_id (optionally version), or plan_id with plan_revision; goal is required. " +
				"dry_run defaults to true: this creates only a persisted draft and never starts execution. " +
				"dry_run=false is not supported; inspect the findings, then call team_run_start, which always requires a separate explicit user approval.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"blueprint_key": map[string]interface{}{
						"type":        "string",
						"description": "Published Blueprint key from the available_teams directory. Mutually exclusive with definition_id.",
					},
					"definition_id": map[string]interface{}{
						"type":        "string",
						"description": "Published Blueprint Definition ID from available_teams. Mutually exclusive with blueprint_key.",
					},
					"version": map[string]interface{}{
						"type":        "integer",
						"minimum":     1,
						"description": "Optional exact published Blueprint version. Stale or unpublished versions are rejected.",
					},
					"plan_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional compiled Team Plan ID. When used, plan_revision is required and Blueprint selectors must be omitted.",
					},
					"plan_revision": map[string]interface{}{
						"type":        "integer",
						"minimum":     1,
						"description": "Exact immutable Team Plan revision to pin into the Run. Required with plan_id.",
					},
					"goal": map[string]interface{}{
						"type":        "string",
						"description": "The user's goal for this run.",
					},
					"dry_run": map[string]interface{}{
						"type":        "boolean",
						"default":     true,
						"description": "Defaults to true. A true value creates an inert draft and runs preflight only; it never starts execution. False is currently rejected; use team_run_start after reviewing the preflight, which requires user approval.",
					},
				},
				"required": []string{"goal"},
			},
		},
		{
			Name: ToolTeamRunStatus,
			Description: "Read an owner-scoped Team Run status snapshot: bounded task progress, events after_seq, " +
				"and the latest persisted team.summary when available. Continue with the returned next_cursor, not a guessed cursor.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"run_id":    map[string]interface{}{"type": "string", "description": "Team Run ID returned by team_run_create."},
					"after_seq": map[string]interface{}{"type": "integer", "minimum": 0, "description": "Return events strictly after this Team-local sequence."},
				},
				"required": []string{"run_id"},
			},
		},
	}
	if _, ok := store.(team.TeamRunStarter); ok {
		definitions = append(definitions, types.ToolDefinition{
			Name: ToolTeamRunStart,
			Description: "Start a preflighted Team Run. This is a real execution and may consume model/runtime quota. " +
				"Every call requires an explicit one-shot user approval through the runtime approval UI; permission modes, " +
				"remembered grants, hooks, and model-supplied arguments cannot waive that confirmation. Do not retry after denial.",
			Metadata: map[string]interface{}{
				"approval_required":      true,
				"approval_one_shot":      true,
				"team_run_control_plane": true,
			},
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"run_id":           map[string]interface{}{"type": "string", "description": "Draft Team Run ID to start."},
					"expected_version": map[string]interface{}{"type": "integer", "minimum": 1, "description": "The run version returned by team_run_create or team_run_status."},
				},
				"required": []string{"run_id", "expected_version"},
			},
		})
	}
	return definitions
}

func (b *Broker) executeTeamRunTool(
	ctx context.Context,
	sessionID string,
	toolName string,
	args map[string]interface{},
	toolCallID string,
) (interface{}, map[string]interface{}, error) {
	if b == nil || b.TeamStore == nil {
		return nil, nil, fmt.Errorf("team store is not configured")
	}
	identity, ok := team.ProductIdentityFromContext(ctx)
	if !ok {
		return nil, nil, fmt.Errorf("trusted Team product identity is unavailable for this turn")
	}
	if hasActiveTeamRun(ctx) {
		return nil, nil, fmt.Errorf("%s is unavailable inside an active Team Run", normalizeToolName(toolName))
	}
	productStore, ok := b.TeamStore.(team.TeamDefinitionRunStore)
	if !ok || productStore == nil {
		return nil, nil, fmt.Errorf("Team Definition/Run resources are unavailable")
	}

	switch normalizeToolName(toolName) {
	case ToolTeamRunCreate:
		return b.executeTeamRunCreate(ctx, sessionID, toolCallID, args, identity, productStore)
	case ToolTeamRunStart:
		return b.executeTeamRunStart(ctx, sessionID, toolCallID, args, identity, productStore)
	case ToolTeamRunStatus:
		return b.executeTeamRunStatus(ctx, args, identity, productStore)
	default:
		return nil, nil, fmt.Errorf("unknown Team Run tool: %s", strings.TrimSpace(toolName))
	}
}

func (b *Broker) executeTeamRunCreate(
	ctx context.Context,
	sessionID string,
	toolCallID string,
	args map[string]interface{},
	identity team.ProductIdentity,
	store team.TeamDefinitionRunStore,
) (interface{}, map[string]interface{}, error) {
	key, _ := args["blueprint_key"].(string)
	definitionID, _ := args["definition_id"].(string)
	planID := teamStringArg(args, "plan_id")
	key = strings.TrimSpace(key)
	definitionID = strings.TrimSpace(definitionID)
	if selected, ok := team.TeamReferenceFromContext(ctx); ok {
		// A user-selected @team reference is validated by the HTTP host against
		// the trusted owner/workspace. Model arguments cannot silently switch
		// this turn to another published Blueprint.
		// The create contract accepts exactly one lookup key, so use the stable
		// Definition ID and keep the Blueprint key as a later integrity check.
		definitionID = selected.DefinitionID
		key = ""
	}
	goal, _ := args["goal"].(string)
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return nil, nil, fmt.Errorf("goal is required")
	}
	if dryRun, exists := args["dry_run"].(bool); exists && !dryRun {
		return nil, nil, fmt.Errorf("dry_run=false is not supported; review the draft preflight, then call team_run_start for explicit user approval")
	}
	versionValue, versionSet, err := toolArgInt64(ToolTeamRunCreate, args, "version")
	if err != nil {
		return nil, nil, err
	}
	requestedVersion := int64(0)
	if versionSet {
		requestedVersion = versionValue
	}
	if selected, ok := team.TeamReferenceFromContext(ctx); ok {
		requestedVersion = selected.Version
	}
	if requestedVersion < 0 {
		return nil, nil, fmt.Errorf("version must not be negative")
	}

	preflighter, ok := b.TeamStore.(team.TeamRunPreflighter)
	if !ok || preflighter == nil {
		return nil, nil, fmt.Errorf("Team Run preflight is unavailable")
	}
	planRevisionValue, planRevisionSet, err := toolArgInt64(ToolTeamRunCreate, args, "plan_revision")
	if err != nil {
		return nil, nil, err
	}
	usePlan := planID != ""
	if usePlan {
		if key != "" || definitionID != "" || requestedVersion != 0 {
			selected, selectedOK := team.TeamReferenceFromContext(ctx)
			if !selectedOK {
				return nil, nil, fmt.Errorf("plan_id is mutually exclusive with blueprint_key, definition_id, and version")
			}
			if key != "" || requestedVersion != selected.Version {
				return nil, nil, fmt.Errorf("plan_id must not be combined with model-supplied Blueprint selectors")
			}
		}
		if !planRevisionSet || planRevisionValue <= 0 {
			return nil, nil, fmt.Errorf("positive plan_revision is required with plan_id")
		}
	} else {
		if planRevisionSet {
			return nil, nil, fmt.Errorf("plan_revision requires plan_id")
		}
		if (key == "") == (definitionID == "") {
			return nil, nil, fmt.Errorf("exactly one of blueprint_key or definition_id is required")
		}
	}

	var definition *team.TeamDefinition
	var publishedVersion int64
	if usePlan {
		planRegistry, ok := b.TeamStore.(team.TeamPlanRegistry)
		if !ok || planRegistry == nil {
			return nil, nil, fmt.Errorf("Team Plan Registry is unavailable")
		}
		plan, err := planRegistry.GetTeamPlan(ctx, identity.OwnerID, identity.WorkspaceID, planID)
		if err != nil {
			return nil, nil, err
		}
		if plan == nil || plan.WorkspaceID != identity.WorkspaceID {
			return nil, nil, team.ErrTeamPlanNotFound
		}
		planRevision, err := planRegistry.GetTeamPlanRevision(
			ctx, identity.OwnerID, identity.WorkspaceID, plan.ID, planRevisionValue,
		)
		if err != nil {
			return nil, nil, err
		}
		if planRevision == nil || !planRevision.Compiled {
			return nil, nil, team.ErrTeamPlanRevisionNotFound
		}
		if selected, selectedOK := team.TeamReferenceFromContext(ctx); selectedOK &&
			(planRevision.BlueprintDefinitionID != selected.DefinitionID || planRevision.BlueprintVersion != selected.Version) {
			return nil, nil, fmt.Errorf("compiled Team Plan does not match the host-selected Blueprint")
		}
		publishedVersion = planRevision.BlueprintVersion
		definition, err = store.GetTeamDefinition(ctx, identity.OwnerID, planRevision.BlueprintDefinitionID)
		if err != nil {
			return nil, nil, err
		}
		if definition == nil || definition.WorkspaceID != identity.WorkspaceID {
			return nil, nil, team.ErrTeamDefinitionNotFound
		}
	} else {
		blueprintStore, ok := b.TeamStore.(team.TeamDefinitionBlueprintStore)
		if !ok || blueprintStore == nil {
			return nil, nil, fmt.Errorf("published Team Blueprint resources are unavailable")
		}
		directoryStore, ok := b.TeamStore.(team.TeamDefinitionDirectoryStore)
		if !ok || directoryStore == nil {
			return nil, nil, fmt.Errorf("published Team Blueprint directory is unavailable")
		}
		definition, publishedVersion, err = resolvePublishedTeamDefinition(
			ctx, store, blueprintStore, directoryStore, identity, definitionID, key, requestedVersion,
		)
		if err != nil {
			return nil, nil, err
		}
	}

	idempotencyKey := teamRunToolIdempotencyKey(
		"create",
		strings.Join([]string{sessionID, definition.ID, fmt.Sprint(publishedVersion), planID, fmt.Sprint(planRevisionValue), goal}, "\x00"),
		toolCallID,
	)
	requestID := strings.TrimSpace(toolCallID)
	if requestID == "" {
		requestID = idempotencyKey
	}
	requestDefinitionID := definition.ID
	expectedDefinitionVersion := definition.Version
	if usePlan {
		requestDefinitionID = ""
		expectedDefinitionVersion = 0
	}
	run, err := store.CreateTeamRunDraft(ctx, team.TeamRunCreateRequest{
		OwnerID:                   identity.OwnerID,
		WorkspaceID:               identity.WorkspaceID,
		SourceSessionID:           sessionID,
		RequestedBy:               identity.OwnerID,
		DefinitionID:              requestDefinitionID,
		ExpectedDefinitionVersion: expectedDefinitionVersion,
		PlanID:                    planID,
		PlanRevision:              planRevisionValue,
		Goal:                      goal,
		IdempotencyKey:            idempotencyKey,
		RequestID:                 requestID,
	})
	if err != nil {
		return nil, nil, err
	}
	preflight, err := preflighter.PreflightTeamRun(ctx, team.TeamRunPreflightRequest{
		OwnerID:     identity.OwnerID,
		WorkspaceID: identity.WorkspaceID,
		RunID:       run.ID,
	})
	if err != nil {
		return nil, nil, err
	}
	result := teamRunCreateToolResult{
		Operation: ToolTeamRunCreate,
		DryRun:    true,
		Run:       projectTeamRunForTool(run),
		Preflight: preflight,
	}
	source := fmt.Sprintf("published Blueprint %s@%d", definition.ID, publishedVersion)
	if usePlan {
		source = fmt.Sprintf("compiled Plan %s@%d (Blueprint %s@%d)", planID, planRevisionValue, definition.ID, publishedVersion)
	}
	summary := fmt.Sprintf(
		"Created inert Team Run draft %s from %s; preflight ready=%t with %d blocker(s). Execution was not started. Review findings and use team_run_start for an explicit user approval.",
		run.ID, source, preflight != nil && preflight.Ready, preflightBlockerCount(preflight),
	)
	return result, attachCacheSafeSummary(map[string]interface{}{
		"run_id":            run.ID,
		"version":           run.Version,
		"published_version": publishedVersion,
		"preflight_ready":   preflight != nil && preflight.Ready,
		"blocker_count":     preflightBlockerCount(preflight),
	}, summary), nil
}

func (b *Broker) executeTeamRunStart(
	ctx context.Context,
	sessionID string,
	toolCallID string,
	args map[string]interface{},
	identity team.ProductIdentity,
	store team.TeamDefinitionRunStore,
) (interface{}, map[string]interface{}, error) {
	if !team.ConsumeTeamRunStartApproval(ctx) {
		return nil, nil, fmt.Errorf("explicit user approval is required before starting a Team Run")
	}
	starter, ok := b.TeamStore.(team.TeamRunStarter)
	if !ok || starter == nil {
		return nil, nil, fmt.Errorf("Team Run Start is unavailable for this runtime store")
	}
	runID, _ := args["run_id"].(string)
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, nil, fmt.Errorf("run_id is required")
	}
	expectedVersionValue, expectedVersionSet, err := toolArgInt64(ToolTeamRunStart, args, "expected_version")
	if err != nil {
		return nil, nil, err
	}
	expectedVersion := expectedVersionValue
	if !expectedVersionSet {
		expectedVersion = 0
	}
	if expectedVersion <= 0 {
		return nil, nil, fmt.Errorf("positive expected_version is required")
	}
	current, err := store.GetTeamRun(ctx, identity.OwnerID, runID)
	if err != nil {
		return nil, nil, err
	}
	if current == nil || current.WorkspaceID != identity.WorkspaceID {
		return nil, nil, fmt.Errorf("Team Run not found")
	}
	if current.Version != expectedVersion {
		return nil, nil, fmt.Errorf("expected_version %d does not match current Team Run version %d", expectedVersion, current.Version)
	}
	idempotencyKey := teamRunToolIdempotencyKey("start", runID, toolCallID)
	run, err := starter.StartTeamRun(ctx, team.TeamRunStartRequest{
		OwnerID:         identity.OwnerID,
		WorkspaceID:     identity.WorkspaceID,
		RunID:           runID,
		ExpectedVersion: expectedVersion,
		IdempotencyKey:  idempotencyKey,
		RequestID:       strings.TrimSpace(toolCallID),
	})
	if err != nil {
		return nil, nil, err
	}
	if b.TeamLifecycleChanged != nil {
		b.TeamLifecycleChanged()
	}
	if err := b.registerRequiredTeamRun(ctx, sessionID, run); err != nil {
		// The Run is already durable and running: failing the tool call would
		// invite a retry that starts nothing and hides the real problem. Report
		// the registration failure alongside the successful start instead.
		return teamRunStartToolResult{Operation: ToolTeamRunStart, Run: projectTeamRunForTool(run)}, map[string]interface{}{
			"run_id":                   run.ID,
			"team_id":                  run.LegacyTeamID,
			"required_task_registered": false,
			"required_task_error":      err.Error(),
		}, nil
	}
	result := teamRunStartToolResult{Operation: ToolTeamRunStart, Run: projectTeamRunForTool(run)}
	return result, map[string]interface{}{
		"run_id":    run.ID,
		"team_id":   run.LegacyTeamID,
		"status":    run.Status,
		"phase":     run.Phase,
		"version":   run.Version,
		"event_seq": run.EventSeq,
	}, nil
}

// registerRequiredTeamRun records the started Run as a required task of the
// parent turn. TurnGate then refuses to finalize the turn until the Team's
// terminal mailbox report has been consumed, so a started Team can never be
// silently forgotten.
func (b *Broker) registerRequiredTeamRun(ctx context.Context, sessionID string, run *team.TeamRun) error {
	if b == nil || b.RequiredTaskRegistrar == nil || run == nil {
		return nil
	}
	taskID := agentmailboxadapter.TeamTaskID(run.ID)
	if taskID == "" {
		return nil
	}
	parentSessionID := strings.TrimSpace(toolctx.SessionID(ctx))
	if parentSessionID == "" {
		parentSessionID = strings.TrimSpace(sessionID)
	}
	turnID := strings.TrimSpace(toolctx.TurnID(ctx))
	if parentSessionID == "" || turnID == "" {
		return nil
	}
	return b.RequiredTaskRegistrar(ctx, parentSessionID, turnID, taskID)
}

func (b *Broker) executeTeamRunStatus(
	ctx context.Context,
	args map[string]interface{},
	identity team.ProductIdentity,
	store team.TeamDefinitionRunStore,
) (interface{}, map[string]interface{}, error) {
	runID, _ := args["run_id"].(string)
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, nil, fmt.Errorf("run_id is required")
	}
	afterSeqValue, afterSeqSet, err := toolArgInt64(ToolTeamRunStatus, args, "after_seq")
	if err != nil {
		return nil, nil, err
	}
	afterSeq := int64(0)
	if afterSeqSet {
		afterSeq = afterSeqValue
	}
	if afterSeq < 0 {
		return nil, nil, fmt.Errorf("after_seq must not be negative")
	}
	run, err := store.GetTeamRun(ctx, identity.OwnerID, runID)
	if err != nil {
		return nil, nil, err
	}
	if run == nil || run.WorkspaceID != identity.WorkspaceID {
		return nil, nil, fmt.Errorf("Team Run not found")
	}

	result := teamRunStatusToolResult{
		Run:        projectTeamRunForTool(run),
		Tasks:      []team.Task{},
		Events:     []team.TeamEventRecord{},
		NextCursor: afterSeq,
	}
	if strings.TrimSpace(run.LegacyTeamID) != "" {
		tasks, err := b.TeamStore.ListTasks(ctx, team.TaskFilter{
			TeamID: run.LegacyTeamID,
			Limit:  teamRunToolLimit + 1,
		})
		if err != nil {
			return nil, nil, err
		}
		result.TaskCount = len(tasks)
		if len(tasks) > teamRunToolLimit {
			result.TasksTruncated = true
			tasks = tasks[:teamRunToolLimit]
			result.TaskCount = teamRunToolLimit + 1
		}
		result.Tasks = tasks

		events, err := b.TeamStore.ListTeamEvents(ctx, team.TeamEventFilter{
			TeamID: run.LegacyTeamID, AfterSeq: afterSeq, Limit: teamRunToolLimit,
		})
		if err != nil {
			return nil, nil, err
		}
		result.Events = events
		for _, event := range events {
			if event.Seq > result.NextCursor {
				result.NextCursor = event.Seq
			}
		}
		if summaryReader, ok := b.TeamStore.(team.LatestTeamSummaryReader); ok && summaryReader != nil {
			latest, err := summaryReader.GetLatestTeamSummary(ctx, run.LegacyTeamID)
			if err != nil {
				return nil, nil, err
			}
			if latest != nil {
				result.LatestSummary, _ = latest.Payload["summary"].(string)
				result.LatestSummary = strings.TrimSpace(result.LatestSummary)
				if result.LatestSummary != "" {
					result.LatestSummarySeq = latest.Seq
				}
			}
		}
	}
	return result, map[string]interface{}{
		"run_id":            run.ID,
		"status":            run.Status,
		"phase":             run.Phase,
		"event_count":       len(result.Events),
		"next_cursor":       result.NextCursor,
		"summary_state":     run.SummaryState,
		"summary_available": result.LatestSummary != "",
	}, nil
}

func resolvePublishedTeamDefinition(
	ctx context.Context,
	store team.TeamDefinitionRunStore,
	blueprints team.TeamDefinitionBlueprintStore,
	directoryStore team.TeamDefinitionDirectoryStore,
	identity team.ProductIdentity,
	definitionID string,
	blueprintKey string,
	requestedVersion int64,
) (*team.TeamDefinition, int64, error) {
	var definition *team.TeamDefinition
	if definitionID != "" {
		found, err := store.GetTeamDefinition(ctx, identity.OwnerID, definitionID)
		if err != nil {
			return nil, 0, err
		}
		definition = found
	} else {
		definitions, err := directoryStore.ListPublishedTeamDefinitions(ctx, identity.OwnerID, identity.WorkspaceID, team.DefaultAvailableTeamsLimit)
		if err != nil {
			return nil, 0, err
		}
		for index := range definitions {
			candidate := &definitions[index]
			if candidate.Status != team.TeamDefinitionStatusPublished ||
				candidate.WorkspaceID != identity.WorkspaceID ||
				candidate.PublishedVersion <= 0 {
				continue
			}
			revision, err := blueprints.GetTeamDefinitionVersion(
				ctx, identity.OwnerID, identity.WorkspaceID, candidate.ID, candidate.PublishedVersion,
			)
			if err != nil || revision == nil || !revision.Published {
				continue
			}
			blueprint, _, err := team.TeamBlueprintFromConfig(revision.Config)
			if err == nil && blueprint != nil && blueprint.BlueprintKey == blueprintKey {
				if definition != nil {
					return nil, 0, fmt.Errorf("blueprint_key %q is ambiguous; use a definition_id", blueprintKey)
				}
				copy := *candidate
				definition = &copy
			}
		}
	}
	if definition == nil || definition.OwnerID != identity.OwnerID ||
		definition.WorkspaceID != identity.WorkspaceID ||
		definition.Status != team.TeamDefinitionStatusPublished ||
		definition.PublishedVersion <= 0 ||
		definition.Version != definition.PublishedVersion {
		return nil, 0, fmt.Errorf("published Team Blueprint not found")
	}
	publishedVersion := definition.PublishedVersion
	if requestedVersion > 0 && requestedVersion != publishedVersion {
		return nil, 0, fmt.Errorf("requested Blueprint version %d does not match published version %d", requestedVersion, publishedVersion)
	}
	revision, err := blueprints.GetTeamDefinitionVersion(
		ctx, identity.OwnerID, identity.WorkspaceID, definition.ID, publishedVersion,
	)
	if err != nil {
		return nil, 0, err
	}
	if revision == nil || !revision.Published || revision.Version != publishedVersion {
		return nil, 0, fmt.Errorf("published Team Blueprint revision is unavailable")
	}
	blueprint, _, err := team.TeamBlueprintFromConfig(revision.Config)
	if err != nil {
		return nil, 0, fmt.Errorf("decode published Team Blueprint: %w", err)
	}
	if blueprintKey != "" && blueprint.BlueprintKey != blueprintKey {
		return nil, 0, fmt.Errorf("blueprint_key %q does not match the published Definition", blueprintKey)
	}
	return definition, publishedVersion, nil
}

func projectTeamRunForTool(run *team.TeamRun) teamRunToolRun {
	if run == nil {
		return teamRunToolRun{}
	}
	definitionVersion := int64(0)
	if run.DefinitionVersion != nil {
		definitionVersion = *run.DefinitionVersion
	}
	return teamRunToolRun{
		ID:                run.ID,
		DefinitionID:      run.DefinitionID,
		DefinitionVersion: definitionVersion,
		PlanID:            run.PlanID,
		PlanRevision:      run.PlanRevision,
		BlueprintID:       run.BlueprintDefinitionID,
		BlueprintVersion:  run.BlueprintVersion,
		Goal:              run.Goal,
		Status:            run.Status,
		Phase:             run.Phase,
		Version:           run.Version,
		EventSeq:          run.EventSeq,
		SummaryState:      run.SummaryState,
		LegacyTeamID:      run.LegacyTeamID,
	}
}

func teamRunToolIdempotencyKey(operation, scope, toolCallID string) string {
	toolCallID = strings.TrimSpace(toolCallID)
	if toolCallID == "" {
		toolCallID = "no-tool-call-id"
	}
	digest := sha256.Sum256([]byte(strings.Join([]string{
		"team-run-tool-v1", strings.TrimSpace(operation), strings.TrimSpace(scope), strings.TrimSpace(toolCallID),
	}, "\x00")))
	return "broker-team-run-" + hex.EncodeToString(digest[:])
}

func preflightBlockerCount(report *team.TeamRunPreflightReport) int {
	if report == nil {
		return 0
	}
	if report.BlockerCount > 0 {
		return report.BlockerCount
	}
	return len(report.Blockers)
}
