package toolbroker

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const activeTeamRunRequirementText = "Requires an active Team Run. If no Run exists yet, call team_run_create and then team_run_start first, and only use this tool after the Run starts."

// RequiresActiveTeamRun reports whether a broker tool depends on an existing
// active team run rather than creating one.
func RequiresActiveTeamRun(name string) bool {
	switch normalizeToolName(name) {
	case ToolTeamSend, ToolTeamMailbox, ToolTeamTaskSpec, ToolTeamTaskContext, ToolTeamTaskReport, ToolTeamTaskBlock:
		return true
	default:
		return false
	}
}

// RequiresNoActiveTeamRun reports whether a tool creates or manages a product
// Team Run and therefore must not be callable from a teammate's active run.
// team_run_status is read-only and stays available so the parent/lead can
// inspect the active Run without being limited to team_wait.
func RequiresNoActiveTeamRun(name string) bool {
	switch normalizeToolName(name) {
	case ToolTeamRunCreate, ToolTeamRunStart:
		return true
	case ToolTeamRunPlanPropose:
		return true
	case ToolTeamTemplateList, ToolTeamTemplateRead, ToolTeamTemplateCreate, ToolTeamTemplateUpdate,
		ToolTeamTemplateValidate, ToolTeamTemplatePublish, ToolTeamTemplateReadVersion:
		return true
	default:
		return false
	}
}

func describeRequiresActiveTeamRun(base string) string {
	base = strings.TrimSpace(base)
	if base == "" {
		return activeTeamRunRequirementText
	}
	if strings.HasSuffix(base, ".") {
		return base + " " + activeTeamRunRequirementText
	}
	return base + ". " + activeTeamRunRequirementText
}

func metadataRequiresActiveTeamRun(existing map[string]interface{}) map[string]interface{} {
	merged := make(map[string]interface{}, len(existing)+2)
	for key, value := range existing {
		merged[key] = value
	}
	merged["availability"] = "requires_active_team_run"
	merged["defer_loading"] = true
	return merged
}

// DefinitionsForContext returns broker tools visible for the current request
// context. Team-only tools stay hidden until an active team run is bound into
// ctx; ordinary subagent_spawn children never receive Team outcome tools.
func (b *Broker) DefinitionsForContext(ctx context.Context) []types.ToolDefinition {
	defs := b.Definitions()
	if len(defs) == 0 {
		return defs
	}
	active := hasActiveTeamRun(ctx)
	activeTask := hasActiveTeamTask(ctx)
	filtered := make([]types.ToolDefinition, 0, len(defs))
	for _, def := range defs {
		if (RequiresActiveTeamRun(def.Name) && !active) ||
			(RequiresNoActiveTeamRun(def.Name) && active) {
			continue
		}
		// A task-scoped teammate executes one projected task; it must not
		// inspect or wait on the whole Run. The product status tools also
		// require trusted owner/workspace identity that worker sessions do
		// not carry, so exposing them only burns steps on guaranteed errors.
		// Parent/lead sessions (no CurrentTaskID) keep these tools.
		if activeTask && (normalizeToolName(def.Name) == ToolTeamRunStatus || normalizeToolName(def.Name) == ToolTeamWait) {
			continue
		}
		filtered = append(filtered, def)
	}
	return filtered
}

func hasActiveTeamRun(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	runMeta, ok := team.GetRunMeta(ctx)
	if !ok || runMeta == nil || runMeta.Team == nil {
		return false
	}
	return strings.TrimSpace(runMeta.Team.TeamID) != ""
}

func hasActiveTeamTask(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	runMeta, ok := team.GetRunMeta(ctx)
	if !ok || runMeta == nil || runMeta.Team == nil {
		return false
	}
	return strings.TrimSpace(runMeta.Team.CurrentTaskID) != ""
}
