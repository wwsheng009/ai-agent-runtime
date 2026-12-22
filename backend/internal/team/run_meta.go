package team

import (
	"strings"
	"time"
)

// TeamRunMeta contains team-specific execution context.
type TeamRunMeta struct {
	TeamID               string   `json:"team_id,omitempty"`
	AgentID              string   `json:"agent_id,omitempty"`
	CurrentTaskID        string   `json:"current_task_id,omitempty"`
	FencingToken         string   `json:"fencing_token,omitempty"`
	Difficulty           string   `json:"difficulty,omitempty"`
	DifficultySource     string   `json:"difficulty_source,omitempty"`
	DifficultyRationale  string   `json:"difficulty_rationale,omitempty"`
	TaskType             string   `json:"task_type,omitempty"`
	TaskSubject          string   `json:"task_subject,omitempty"`
	RouteProvider        string   `json:"route_provider,omitempty"`
	RouteModel           string   `json:"route_model,omitempty"`
	RouteReasoningEffort string   `json:"route_reasoning_effort,omitempty"`
	RouteSource          string   `json:"route_source,omitempty"`
	RouteWarnings        []string `json:"route_warnings,omitempty"`
	RouteFallbackUsed    bool     `json:"fallback_used,omitempty"`
	RouteFallbackReason  string   `json:"fallback_reason,omitempty"`
}

// RunMeta captures the execution context for a session run.
type RunMeta struct {
	// Source 是发起方标识（可选）：runtime-server 驱动器用 "driver:goal" 提交
	// 续跑轮，CLI 远程模式经 currentRunMetaForSession 自带 "cli"——观测与门控
	// 据此区分 turn 来源（goal 驱动器让位、analytics 归因）。
	Source string `json:"source,omitempty"`
	// PermissionMode 是本次 run 的权限模式（可空）。
	PermissionMode string `json:"permission_mode,omitempty"`
	// CompletionRequirement is none|complete_task for worker harness loops.
	// Team task runs default to complete_task when unset at the runner boundary.
	CompletionRequirement string `json:"completion_requirement,omitempty"`
	// BudgetTokens is the per-run token budget. It overrides the durable session
	// loop default for this run only; zero keeps the session/loop default.
	BudgetTokens int `json:"budget_tokens,omitempty"`
	// MaxToolCalls and MaxRunDuration are stricter per-run execution limits
	// derived from the frozen Team Run budget. Zero keeps the session default.
	MaxToolCalls   int           `json:"max_tool_calls,omitempty"`
	MaxRunDuration time.Duration `json:"max_run_duration,omitempty"`
	Deadline       *time.Time    `json:"deadline,omitempty"`
	Team           *TeamRunMeta  `json:"team,omitempty"`
}

// Clone returns a defensive copy of TeamRunMeta.
func (m *TeamRunMeta) Clone() *TeamRunMeta {
	if m == nil {
		return nil
	}
	clone := *m
	clone.RouteWarnings = append([]string(nil), m.RouteWarnings...)
	return &clone
}

// Clone returns a defensive copy of RunMeta.
func (m *RunMeta) Clone() *RunMeta {
	if m == nil {
		return nil
	}
	return &RunMeta{
		Source:                m.Source,
		PermissionMode:        m.PermissionMode,
		CompletionRequirement: m.CompletionRequirement,
		BudgetTokens:          m.BudgetTokens,
		MaxToolCalls:          m.MaxToolCalls,
		MaxRunDuration:        m.MaxRunDuration,
		Deadline:              cloneRunMetaTime(m.Deadline),
		Team:                  m.Team.Clone(),
	}
}

func cloneRunMetaTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	clone := *value
	return &clone
}

// EffectiveCompletionRequirement returns the harness completion mode for a run.
// Only an explicit CompletionRequirement is authoritative. Team worker runs
// must set complete_task at the runner boundary (see TeammateRunner); we do not
// infer complete_task from TeamID/AgentID alone so permission/route team metas
// without an outcome contract stay on none.
func EffectiveCompletionRequirement(runMeta *RunMeta) string {
	if runMeta != nil {
		if value := strings.TrimSpace(runMeta.CompletionRequirement); value != "" {
			return strings.ToLower(value)
		}
	}
	return "none"
}

// WantsStreamingTransport reports whether this run is an internal Team worker
// task or Team final-summary turn. Those runs have no user-visible stream
// toggle, while some configured providers (for example Responses-compatible
// gateways) reject non-streaming requests outright. Hosts enable streaming on
// the session actor for these turns without changing permissions or tools.
func WantsStreamingTransport(runMeta *RunMeta) bool {
	if runMeta == nil {
		return false
	}
	if strings.TrimSpace(runMeta.Source) == FinalSummaryRunSource {
		return true
	}
	if runMeta.Team == nil {
		return false
	}
	return strings.TrimSpace(runMeta.Team.TeamID) != "" &&
		strings.TrimSpace(runMeta.Team.CurrentTaskID) != ""
}

// TaskExecutionRouteFromRunMeta reconstructs the observable route summary for
// the current task run. It is intended for audit/event propagation only; callers
// must not use it to mutate session defaults or execution permissions.
func TaskExecutionRouteFromRunMeta(runMeta *RunMeta) *TaskExecutionRoute {
	if runMeta == nil || runMeta.Team == nil {
		return nil
	}
	meta := runMeta.Team
	route := &TaskExecutionRoute{
		Difficulty:          strings.TrimSpace(meta.Difficulty),
		DifficultySource:    strings.TrimSpace(meta.DifficultySource),
		DifficultyRationale: strings.TrimSpace(meta.DifficultyRationale),
		TaskType:            strings.TrimSpace(meta.TaskType),
		TaskSubject:         strings.TrimSpace(meta.TaskSubject),
		Provider:            strings.TrimSpace(meta.RouteProvider),
		Model:               strings.TrimSpace(meta.RouteModel),
		ReasoningEffort:     strings.TrimSpace(meta.RouteReasoningEffort),
		Source:              strings.TrimSpace(meta.RouteSource),
		Warnings:            append([]string(nil), meta.RouteWarnings...),
		FallbackUsed:        meta.RouteFallbackUsed,
		FallbackReason:      strings.TrimSpace(meta.RouteFallbackReason),
	}
	if route.Difficulty == "" &&
		route.DifficultySource == "" &&
		route.DifficultyRationale == "" &&
		route.TaskType == "" &&
		route.TaskSubject == "" &&
		route.Provider == "" &&
		route.Model == "" &&
		route.ReasoningEffort == "" &&
		route.Source == "" &&
		len(route.Warnings) == 0 &&
		!route.FallbackUsed &&
		route.FallbackReason == "" {
		return nil
	}
	return route
}
