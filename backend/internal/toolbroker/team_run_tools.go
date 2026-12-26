package toolbroker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	ID                  string `json:"id"`
	TemplateID          string `json:"template_id,omitempty"`
	TemplateVersion     int64  `json:"template_version,omitempty"`
	TemplateRevisionID  string `json:"template_revision_id,omitempty"`
	TemplateContentHash string `json:"template_content_hash,omitempty"`
	Goal                string `json:"goal"`
	Status              string `json:"status"`
	Phase               string `json:"phase"`
	Version             int64  `json:"version"`
	EventSeq            int64  `json:"event_seq"`
	SummaryState        string `json:"summary_state"`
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
	productStore, ok := store.(team.Store)
	if !ok || productStore == nil {
		return nil
	}
	blueprintStore, blueprintOK := store.(team.TeamTemplateRevisionStore)
	directoryStore, directoryOK := store.(team.TeamTemplateDirectoryStore)
	_, preflightOK := store.(team.TeamRunPreflighter)
	if !blueprintOK || blueprintStore == nil || !directoryOK || directoryStore == nil || !preflightOK {
		return nil
	}
	definitions := []types.ToolDefinition{
		{
			Name: ToolTeamRunCreate,
			Description: "Create an inert Team Run draft from a published Template, then run preflight. " +
				"Use exactly one lookup key: template_key or template_id (optionally version); goal is required. " +
				"When the published Template references a Workflow, it is deterministically compiled directly into the Run snapshot so the draft carries the executable task graph. " +
				"Optional provider/model/reasoning_effort override every task route and are frozen into the Run snapshot; they require a Workflow-backed Team Template. " +
				"dry_run defaults to true: this creates only a persisted draft and never starts execution. " +
				"dry_run=false is not supported; inspect the findings, then call team_run_start, which always requires a separate explicit user approval.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"template_key": map[string]interface{}{
						"type":        "string",
						"description": "Published Team Template key from the available_teams directory. Mutually exclusive with template_id.",
					},
					"template_id": map[string]interface{}{
						"type":        "string",
						"description": "Published Team Template ID from available_teams. Mutually exclusive with template_key.",
					},
					"version": map[string]interface{}{
						"type":        "integer",
						"minimum":     1,
						"description": "Optional exact published Template version. Stale or unpublished versions are rejected.",
					},
					"goal": map[string]interface{}{
						"type":        "string",
						"description": "The user's goal for this run.",
					},
					"provider": map[string]interface{}{
						"type":        "string",
						"description": "Optional explicit provider override frozen into the Run snapshot for every task route. Requires a Team Template with a Workflow.",
					},
					"model": map[string]interface{}{
						"type":        "string",
						"description": "Optional explicit model override frozen into the Run snapshot for every task route. Requires a Team Template with a Workflow.",
					},
					"reasoning_effort": map[string]interface{}{
						"type":        "string",
						"description": "Optional explicit reasoning effort override frozen into the Run snapshot for every task route. Requires a Team Template with a Workflow.",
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
				"and the latest persisted team.summary when available. Continue with the returned next_cursor, not a guessed cursor. " +
				"Read-only: also available inside an active Team Run.",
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
	if hasActiveTeamRun(ctx) && normalizeToolName(toolName) != ToolTeamRunStatus {
		return nil, nil, fmt.Errorf("%s is unavailable inside an active Team Run", normalizeToolName(toolName))
	}
	productStore, ok := b.TeamStore.(team.Store)
	if !ok || productStore == nil {
		return nil, nil, fmt.Errorf("Team Template/Run resources are unavailable")
	}

	switch normalizeToolName(toolName) {
	case ToolTeamRunCreate:
		return b.executeTeamRunCreate(ctx, sessionID, toolCallID, args, identity, productStore)
	case ToolTeamRunStart:
		return b.executeTeamRunStart(ctx, sessionID, toolCallID, args, identity, productStore)
	case ToolTeamRunStatus:
		return b.executeTeamRunStatus(ctx, args, identity, productStore)
	case ToolTeamRunPlanPropose:
		return b.executeTeamRunPlanPropose(ctx, toolCallID, args)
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
	store team.Store,
) (interface{}, map[string]interface{}, error) {
	key, _ := args["template_key"].(string)
	templateID, _ := args["template_id"].(string)
	key = strings.TrimSpace(key)
	templateID = strings.TrimSpace(templateID)
	if selected, ok := team.TeamReferenceFromContext(ctx); ok {
		// A user-selected @team reference is validated by the HTTP host against
		// the trusted owner/workspace. Model arguments cannot silently switch
		// this turn to another published Template.
		// The create contract accepts exactly one lookup key, so use the stable
		// Team Template ID and keep the template key as a later integrity check.
		templateID = selected.TemplateID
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
	if (key == "") == (templateID == "") {
		return nil, nil, fmt.Errorf("exactly one of template_key or template_id is required")
	}

	blueprintStore, ok := b.TeamStore.(team.TeamTemplateRevisionStore)
	if !ok || blueprintStore == nil {
		return nil, nil, fmt.Errorf("published Team Template resources are unavailable")
	}
	directoryStore, ok := b.TeamStore.(team.TeamTemplateDirectoryStore)
	if !ok || directoryStore == nil {
		return nil, nil, fmt.Errorf("published Team Template directory is unavailable")
	}
	definition, publishedVersion, err := resolvePublishedTeamTemplate(
		ctx, store, blueprintStore, directoryStore, identity, templateID, key, requestedVersion,
	)
	if err != nil {
		return nil, nil, err
	}
	blueprint, _, err := team.TeamTemplateConfigFromJSON(definition.Config)
	if err != nil {
		return nil, nil, fmt.Errorf("decode published Team Template: %w", err)
	}
	workflowBacked := blueprint != nil && blueprint.Workflow != nil

	providerOverride := strings.TrimSpace(teamStringArg(args, "provider"))
	modelOverride := strings.TrimSpace(teamStringArg(args, "model"))
	reasoningOverride := strings.TrimSpace(teamStringArg(args, "reasoning_effort"))
	var runConfig json.RawMessage
	if providerOverride != "" || modelOverride != "" || reasoningOverride != "" {
		if !workflowBacked {
			return nil, nil, fmt.Errorf("provider/model/reasoning_effort override requires a Team Template with a Workflow")
		}
		override := make(map[string]interface{}, 3)
		if providerOverride != "" {
			override["provider"] = providerOverride
		}
		if modelOverride != "" {
			override["model"] = modelOverride
		}
		if reasoningOverride != "" {
			override["reasoning_effort"] = reasoningOverride
		}
		encoded, encodeErr := json.Marshal(map[string]interface{}{"routing_override": override})
		if encodeErr != nil {
			return nil, nil, fmt.Errorf("encode Team Run routing override: %w", encodeErr)
		}
		runConfig = encoded
	}

	idempotencyKey := teamChatToolIdempotencyKey(
		ctx, "create", identity, sessionID, toolCallID,
		definition.ID, fmt.Sprint(publishedVersion), goal,
		providerOverride, modelOverride, reasoningOverride,
	)
	requestID := strings.TrimSpace(toolCallID)
	if requestID == "" {
		requestID = idempotencyKey
	}
	run, err := store.CreateTeamRunDraft(ctx, team.TeamRunCreateRequest{
		OwnerID:                 identity.OwnerID,
		WorkspaceID:             identity.WorkspaceID,
		SourceSessionID:         sessionID,
		RequestedBy:             identity.OwnerID,
		TemplateID:              definition.ID,
		ExpectedTemplateVersion: definition.Version,
		Goal:                    goal,
		Config:                  runConfig,
		IdempotencyKey:          idempotencyKey,
		RequestID:               requestID,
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
	source := fmt.Sprintf("published Template %s@%d", definition.ID, publishedVersion)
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
	store team.Store,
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
	idempotencyKey := teamRunToolIdempotencyKey("start", runID, toolCallID)
	// StartTeamRun checks the durable idempotency key before the optimistic
	// version. Keep that ordering here as well. A client can time out after a
	// successful commit and replay the same tool call with the original draft
	// version. Rejecting it here would turn a safe replay into a false conflict.
	if current.Version != expectedVersion && current.StartIdempotencyKeyHash == "" {
		return nil, nil, fmt.Errorf("expected_version %d does not match current Team Run version %d", expectedVersion, current.Version)
	}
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
			"team_id":                  run.ID,
			"required_task_registered": false,
			"required_task_error":      err.Error(),
		}, nil
	}
	result := teamRunStartToolResult{Operation: ToolTeamRunStart, Run: projectTeamRunForTool(run)}
	return result, map[string]interface{}{
		"run_id":    run.ID,
		"team_id":   run.ID,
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
	store team.Store,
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
	tasks, err := b.TeamStore.ListTasks(ctx, team.TaskFilter{
		TeamID: run.ID,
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
		TeamID: run.ID, AfterSeq: afterSeq, Limit: teamRunToolLimit,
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
	ref := team.TeamRunTerminalRef{RunID: run.ID, TeamID: run.ID}
	status := team.RunStatus(run.Status)
	summary, err := ref.ReadSummary(ctx, b.TeamStore, status)
	if err != nil {
		return nil, nil, err
	}
	// Runtime state can lag the latest durable event. Update only this view,
	// never the persisted Run, its CAS revision or the event page cursor.
	if team.IsTerminalRunStatus(status) || summary.Event != nil {
		result.Run.SummaryState = summary.State
	}
	if summary.Text != "" {
		result.LatestSummary = summary.Text
		result.LatestSummarySeq = summary.Event.Seq
	}
	return result, map[string]interface{}{
		"run_id":            run.ID,
		"status":            run.Status,
		"phase":             run.Phase,
		"event_count":       len(result.Events),
		"next_cursor":       result.NextCursor,
		"summary_state":     result.Run.SummaryState,
		"summary_available": result.LatestSummary != "",
	}, nil
}

func resolvePublishedTeamTemplate(
	ctx context.Context,
	store team.Store,
	blueprints team.TeamTemplateRevisionStore,
	directoryStore team.TeamTemplateDirectoryStore,
	identity team.ProductIdentity,
	templateID string,
	templateKey string,
	requestedVersion int64,
) (*team.TeamTemplate, int64, error) {
	var definition *team.TeamTemplate
	if templateID != "" {
		found, err := store.GetTeamTemplate(ctx, identity.OwnerID, templateID)
		if err != nil {
			return nil, 0, err
		}
		definition = found
	} else {
		definitions, err := directoryStore.ListPublishedTeamTemplates(ctx, identity.OwnerID, identity.WorkspaceID, team.DefaultAvailableTeamsLimit)
		if err != nil {
			return nil, 0, err
		}
		for index := range definitions {
			candidate := &definitions[index]
			if candidate.Status != team.TeamTemplateStatusPublished ||
				candidate.WorkspaceID != identity.WorkspaceID ||
				candidate.PublishedVersion <= 0 {
				continue
			}
			revision, err := blueprints.GetTeamTemplateVersion(
				ctx, identity.OwnerID, identity.WorkspaceID, candidate.ID, candidate.PublishedVersion,
			)
			if err != nil || revision == nil || !revision.Published {
				continue
			}
			blueprint, _, err := team.TeamTemplateConfigFromJSON(revision.Config)
			if err == nil && blueprint != nil && blueprint.TemplateKey == templateKey {
				if definition != nil {
					return nil, 0, fmt.Errorf("template_key %q is ambiguous; use a template_id", templateKey)
				}
				copy := *candidate
				definition = &copy
			}
		}
	}
	if definition == nil || definition.OwnerID != identity.OwnerID ||
		definition.WorkspaceID != identity.WorkspaceID ||
		definition.Status != team.TeamTemplateStatusPublished ||
		definition.PublishedVersion <= 0 ||
		definition.Version != definition.PublishedVersion {
		return nil, 0, fmt.Errorf("published Team Template not found")
	}
	publishedVersion := definition.PublishedVersion
	if requestedVersion > 0 && requestedVersion != publishedVersion {
		return nil, 0, fmt.Errorf("requested Team Template version %d does not match published version %d", requestedVersion, publishedVersion)
	}
	revision, err := blueprints.GetTeamTemplateVersion(
		ctx, identity.OwnerID, identity.WorkspaceID, definition.ID, publishedVersion,
	)
	if err != nil {
		return nil, 0, err
	}
	if revision == nil || !revision.Published || revision.Version != publishedVersion {
		return nil, 0, fmt.Errorf("published Team Template revision is unavailable")
	}
	blueprint, _, err := team.TeamTemplateConfigFromJSON(revision.Config)
	if err != nil {
		return nil, 0, fmt.Errorf("decode published Team Template: %w", err)
	}
	if templateKey != "" && blueprint.TemplateKey != templateKey {
		return nil, 0, fmt.Errorf("template_key %q does not match the published Team Template", templateKey)
	}
	return definition, publishedVersion, nil
}

func projectTeamRunForTool(run *team.TeamRun) teamRunToolRun {
	if run == nil {
		return teamRunToolRun{}
	}
	templateVersion := int64(0)
	if run.TemplateVersion != nil {
		templateVersion = *run.TemplateVersion
	}
	return teamRunToolRun{
		ID:                  run.ID,
		TemplateID:          run.TemplateID,
		TemplateVersion:     templateVersion,
		TemplateRevisionID:  run.TemplateRevisionID,
		TemplateContentHash: run.TemplateContentHash,
		Goal:                run.Goal,
		Status:              run.Status,
		Phase:               run.Phase,
		Version:             run.Version,
		EventSeq:            run.EventSeq,
		SummaryState:        run.SummaryState,
	}
}

// Chat retries may get a new call ID within the same trusted turn. Only Plan
// compilation and draft creation share this retry scope; start stays call-bound.
func teamChatToolIdempotencyKey(
	ctx context.Context, operation string, identity team.ProductIdentity,
	sessionID, toolCallID string, inputs ...string,
) string {
	turnID := toolctx.TurnID(ctx)
	if turnID == "" {
		// Preserve existing keys byte-for-byte for callers without a turn.
		scope := strings.Join(append([]string{sessionID}, inputs...), "\x00")
		return teamRunToolIdempotencyKey(operation, scope, toolCallID)
	}
	// A string array always marshals and keeps boundaries even for free-form goals.
	fields := []string{identity.OwnerID, identity.WorkspaceID, strings.TrimSpace(sessionID)}
	scope, _ := json.Marshal(append(fields, inputs...))
	return teamRunToolIdempotencyKey("turn:"+operation, string(scope), turnID)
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
