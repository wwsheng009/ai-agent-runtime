package team

import (
	"encoding/json"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/modelrouting"
)

// ResolveTaskModelRoute is shared by both hosts for preview and dispatch. The
// host supplies live policy, catalog, health and parent defaults. Only the Run
// snapshot can supply explicit overrides, never the mutable task or teammate.
func ResolveTaskModelRoute(req TaskRouteRequest, parent modelrouting.ParentDefaults, resolver modelrouting.Resolver) (*TaskRouteResolution, error) {
	disabled := !modelrouting.RoutingEnabled(resolver.Config)
	resolution := &TaskRouteResolution{
		Disabled: disabled,
		Strict:   !disabled && modelrouting.StrictCompatibilityMode(resolver.Config),
	}
	hint := taskRouteHint(req)
	if !disabled {
		override, err := frozenTaskRouteOverride(req.Run)
		if err != nil {
			// Corrupt snapshots are never eligible for a policy fallback.
			return &TaskRouteResolution{Strict: true}, err
		}
		if override != nil {
			hint.Provider = strings.TrimSpace(override.Provider)
			hint.Model = strings.TrimSpace(override.Model)
			hint.ReasoningEffort = strings.TrimSpace(override.ReasoningEffort)
		}
	}
	decision, err := resolver.Resolve(parent, hint)
	if err != nil {
		decision = modelrouting.RouteDecision{
			Difficulty: modelrouting.DefaultDifficulty(resolver.Config), DifficultySource: "default",
			Provider: parent.Provider, Model: parent.Model, ReasoningEffort: parent.ReasoningEffort,
			Source: modelrouting.SourceFallback, Warnings: []string{"route_resolution_failed_fallback_parent"},
			FallbackUsed: true, FallbackReason: "route_resolution_error",
		}
		if difficulty, ok := modelrouting.NormalizeDifficulty(hint.Difficulty); ok && difficulty != "" {
			decision.Difficulty, decision.DifficultySource = difficulty, "explicit"
		}
	}
	attempt := req.Attempt
	if attempt <= 0 {
		attempt = max(1, req.Task.RetryCount+1)
	}
	resolution.Route = normalizeTaskExecutionRoute(&TaskExecutionRoute{
		Difficulty:          strings.TrimSpace(decision.Difficulty),
		DifficultySource:    strings.TrimSpace(decision.DifficultySource),
		DifficultyRationale: strings.TrimSpace(decision.DifficultyRationale),
		TaskType:            strings.TrimSpace(decision.TaskType),
		TaskSubject:         strings.TrimSpace(decision.TaskSubject),
		Provider:            strings.TrimSpace(decision.Provider),
		Model:               strings.TrimSpace(decision.Model),
		ReasoningEffort:     strings.TrimSpace(decision.ReasoningEffort),
		Source:              strings.TrimSpace(decision.Source),
		Warnings:            decision.Warnings,
		FallbackUsed:        decision.FallbackUsed,
		FallbackReason:      strings.TrimSpace(decision.FallbackReason),
	}, req.Task, attempt)
	if err != nil {
		resolution.Route.Error = truncateLine(sanitizeRouteAuditText(err.Error()), 240)
	}
	return resolution, err
}

func taskRouteHint(req TaskRouteRequest) modelrouting.TaskHint {
	task := req.Task
	role := "researcher"
	readOnly := true
	for _, path := range task.WritePaths {
		if strings.TrimSpace(path) != "" {
			role, readOnly = "writer", false
			break
		}
	}
	return modelrouting.TaskHint{
		ID:                  strings.TrimSpace(task.ID),
		Role:                firstNonEmptyString(req.Worker.MemberKey, role),
		Goal:                firstNonEmptyString(task.Goal, task.Title),
		Difficulty:          strings.TrimSpace(task.Difficulty),
		DifficultyRationale: strings.TrimSpace(task.DifficultyRationale),
		TaskType:            strings.TrimSpace(task.TaskType),
		TaskSubject:         strings.TrimSpace(task.TaskSubject),
		ReadOnly:            readOnly,
	}
}

func frozenTaskRouteOverride(record RunRecord) (*teamRunRoutingOverride, error) {
	raw := record.ExecutionPromptSnapshot
	if len(raw) == 0 {
		if _, projected := teamRunProjectionRunID(record.ID); !projected {
			return nil, nil
		}
		return nil, ErrTeamRunSnapshotCorrupt
	}
	if len(raw) > maxTeamRunSnapshotBytes || digestTeamResource(raw) != record.ExecutionPromptChecksum {
		return nil, ErrTeamRunSnapshotCorrupt
	}
	// Store read and prompt composition validate the full Plan. Do not expand
	// its profiles, tasks and dependencies again for each route preview.
	var envelope struct {
		SchemaVersion int `json:"schema_version"`
		Config        *struct {
			RoutingOverride *teamRunRoutingOverride `json:"routing_override"`
		} `json:"config"`
	}
	if json.Unmarshal(raw, &envelope) != nil || !isSupportedTeamRunSnapshotSchema(envelope.SchemaVersion) || envelope.Config == nil {
		return nil, ErrTeamRunSnapshotCorrupt
	}
	return envelope.Config.RoutingOverride, nil
}
