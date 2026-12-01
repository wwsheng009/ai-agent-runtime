package team

import (
	"context"
	"strings"
	"time"
)

const (
	TeamRunBudgetReasonTokens    = "token_budget"
	TeamRunBudgetReasonToolCalls = "tool_call_budget"
	TeamRunBudgetReasonWallTime  = "wall_time"
	TeamRunBudgetExhaustedEvent  = "run.budget.exhausted"
)

// TeamRunBudgetLimits is frozen from the Run snapshot effective settings.
// Zero means unlimited.
type TeamRunBudgetLimits struct {
	TokenBudget     int64 `json:"token_budget"`
	ToolCallBudget  int64 `json:"tool_call_budget"`
	WallTimeSeconds int64 `json:"wall_time_seconds"`
}

func (limits TeamRunBudgetLimits) Configured() bool {
	return limits.TokenBudget > 0 || limits.ToolCallBudget > 0 || limits.WallTimeSeconds > 0
}

type TeamRunBudgetUsage struct {
	Tokens    int64 `json:"tokens"`
	ToolCalls int64 `json:"tool_calls"`
	ElapsedMS int64 `json:"elapsed_ms"`
}

type TeamRunBudgetRemaining struct {
	Tokens     *int64 `json:"tokens,omitempty"`
	ToolCalls  *int64 `json:"tool_calls,omitempty"`
	WallTimeMS *int64 `json:"wall_time_ms,omitempty"`
}

type TeamRunBudgetStatus struct {
	RunID           string                 `json:"run_id"`
	LegacyTeamID    string                 `json:"legacy_team_id,omitempty"`
	Active          bool                   `json:"active"`
	Configured      bool                   `json:"configured"`
	Limits          TeamRunBudgetLimits    `json:"limits"`
	Used            TeamRunBudgetUsage     `json:"used"`
	Remaining       TeamRunBudgetRemaining `json:"remaining"`
	Exhausted       bool                   `json:"exhausted"`
	ExhaustedReason string                 `json:"exhausted_reason,omitempty"`
	ExhaustedAt     *time.Time             `json:"exhausted_at,omitempty"`
	StartedAt       *time.Time             `json:"started_at,omitempty"`
	TerminalAt      *time.Time             `json:"terminal_at,omitempty"`
	UpdatedAt       time.Time              `json:"updated_at"`
}

type TeamRunTaskUsageRecord struct {
	TaskID    string
	AgentID   string
	Attempt   int
	Tokens    int64
	ToolCalls int64
	ElapsedMS int64
}

// TeamTaskBudget is the stricter per-dispatch budget window passed to the
// teammate run. Zero means that dimension remains unlimited.
type TeamTaskBudget struct {
	Tokens    int
	ToolCalls int
	WallTime  time.Duration
	Deadline  time.Time
}

func (status *TeamRunBudgetStatus) TaskBudget() TeamTaskBudget {
	if status == nil || !status.Configured || status.Exhausted {
		return TeamTaskBudget{}
	}
	budget := TeamTaskBudget{}
	if status.Remaining.Tokens != nil && *status.Remaining.Tokens > 0 {
		budget.Tokens = clampBudgetInt(*status.Remaining.Tokens)
	}
	if status.Remaining.ToolCalls != nil && *status.Remaining.ToolCalls > 0 {
		budget.ToolCalls = clampBudgetInt(*status.Remaining.ToolCalls)
	}
	if status.Remaining.WallTimeMS != nil && *status.Remaining.WallTimeMS > 0 {
		budget.WallTime = time.Duration(*status.Remaining.WallTimeMS) * time.Millisecond
		if status.StartedAt != nil && status.Limits.WallTimeSeconds > 0 {
			budget.Deadline = status.StartedAt.Add(time.Duration(status.Limits.WallTimeSeconds) * time.Second)
		}
	}
	return budget
}

type TeamRunBudgetReader interface {
	GetTeamRunBudget(ctx context.Context, ownerID, workspaceID, runID string) (*TeamRunBudgetStatus, error)
	GetTeamRunBudgetByTeamID(ctx context.Context, legacyTeamID string) (*TeamRunBudgetStatus, error)
}

type TeamRunBudgetStore interface {
	TeamRunBudgetReader
	RecordTeamRunTaskUsage(ctx context.Context, legacyTeamID string, usage TeamRunTaskUsageRecord) (*TeamRunBudgetStatus, error)
	MarkTeamRunBudgetExhausted(ctx context.Context, legacyTeamID, reason string) (bool, error)
	FailUnstartedTasksForBudget(ctx context.Context, legacyTeamID, reason string) ([]Task, error)
}

func TeamRunBudgetLimitsFromSettings(settings *TeamRunEffectiveSettings) TeamRunBudgetLimits {
	if settings == nil || settings.Team.Preferences.Budget == nil {
		return TeamRunBudgetLimits{}
	}
	budget := settings.Team.Preferences.Budget
	limits := TeamRunBudgetLimits{}
	if budget.TokenBudget != nil && *budget.TokenBudget > 0 {
		limits.TokenBudget = *budget.TokenBudget
	}
	if budget.ToolCallBudget != nil && *budget.ToolCallBudget > 0 {
		limits.ToolCallBudget = *budget.ToolCallBudget
	}
	if budget.WallTimeSeconds != nil && *budget.WallTimeSeconds > 0 {
		limits.WallTimeSeconds = *budget.WallTimeSeconds
	}
	return limits
}

func teamRunBudgetExhaustedReason(limits TeamRunBudgetLimits, used TeamRunBudgetUsage) string {
	switch {
	case limits.TokenBudget > 0 && used.Tokens >= limits.TokenBudget:
		return TeamRunBudgetReasonTokens
	case limits.ToolCallBudget > 0 && used.ToolCalls >= limits.ToolCallBudget:
		return TeamRunBudgetReasonToolCalls
	case limits.WallTimeSeconds > 0 && used.ElapsedMS >= limits.WallTimeSeconds*1000:
		return TeamRunBudgetReasonWallTime
	default:
		return ""
	}
}

func teamRunBudgetRemaining(limits TeamRunBudgetLimits, used TeamRunBudgetUsage) TeamRunBudgetRemaining {
	remaining := TeamRunBudgetRemaining{}
	if limits.TokenBudget > 0 {
		value := limits.TokenBudget - used.Tokens
		if value < 0 {
			value = 0
		}
		remaining.Tokens = &value
	}
	if limits.ToolCallBudget > 0 {
		value := limits.ToolCallBudget - used.ToolCalls
		if value < 0 {
			value = 0
		}
		remaining.ToolCalls = &value
	}
	if limits.WallTimeSeconds > 0 {
		value := limits.WallTimeSeconds*1000 - used.ElapsedMS
		if value < 0 {
			value = 0
		}
		remaining.WallTimeMS = &value
	}
	return remaining
}

func normalizeTeamRunTaskUsage(usage TeamRunTaskUsageRecord) TeamRunTaskUsageRecord {
	usage.TaskID = strings.TrimSpace(usage.TaskID)
	usage.AgentID = strings.TrimSpace(usage.AgentID)
	if usage.Attempt <= 0 {
		usage.Attempt = 1
	}
	if usage.Tokens < 0 {
		usage.Tokens = 0
	}
	if usage.ToolCalls < 0 {
		usage.ToolCalls = 0
	}
	if usage.ElapsedMS < 0 {
		usage.ElapsedMS = 0
	}
	return usage
}

func clampBudgetInt(value int64) int {
	const maxInt = int64(^uint(0) >> 1)
	if value > maxInt {
		return int(maxInt)
	}
	return int(value)
}
