package goal

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/aiclitools"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolsurface"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const (
	GetToolName                = "get_goal"
	UpdateToolName             = "update_goal"
	PersistenceRequiredMessage = "当前会话未启用持久化，无法设置 goal"
)

func Capabilities() []aiclitools.Capability {
	return []aiclitools.Capability{
		{
			Name:        GetToolName,
			Description: "Get the current goal for this chat session, including status and usage fields.",
			Parameters:  EmptyParameters(),
			Metadata:    CapabilityMetadata(),
			Exposure: []aiclitools.ExposurePath{
				aiclitools.ExposureShared,
				aiclitools.ExposureActor,
				aiclitools.ExposureRuntimeServer,
			},
			Execute: executeGetGoalCapability,
		},
		{
			Name:        UpdateToolName,
			Description: "Mark the current goal complete only when the objective has actually been achieved and no required work remains. Do not call this tool unless get_goal confirmed a non-null active goal or the current run was explicitly started with a persistent goal.",
			Parameters:  UpdateParameters(),
			Metadata:    CapabilityMetadata(),
			Exposure: []aiclitools.ExposurePath{
				aiclitools.ExposureShared,
				aiclitools.ExposureActor,
				aiclitools.ExposureRuntimeServer,
			},
			Execute: executeUpdateGoalCapability,
		},
	}
}

func CapabilityRegistry() *aiclitools.Registry {
	return aiclitools.NewRegistry(Capabilities()...)
}

func CapabilityMetadata() map[string]interface{} {
	return map[string]interface{}{
		"source":                          "aicli_goal",
		toolresult.SourceKey:              toolresult.SourceToolkit,
		toolsurface.MetadataSurfaceSource: string(toolsurface.SourceCapability),
		// get_goal can legitimately flip from empty/nil to an active goal under the
		// same zero-arg call; do not soft-cache empty results across the run.
		runtimetypes.ToolMetadataEmptyReplayCacheKey: false,
	}
}

func EmptyParameters() map[string]interface{} {
	return map[string]interface{}{
		"type":                 "object",
		"properties":           map[string]interface{}{},
		"additionalProperties": false,
	}
}

func UpdateParameters() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"status": map[string]interface{}{
				"type":        "string",
				"enum":        []string{string(StatusComplete), string(StatusBlocked)},
				"description": "Required. complete: mark the goal complete after the completion audit passes. blocked: only when the same blocking condition has repeated for at least three consecutive goal turns and no safe next action exists. Pause, resume, and clear are controlled by the user.",
			},
			"summary": map[string]interface{}{
				"type":        "string",
				"description": "Required. For complete: concise evidence-based summary. For blocked: the blocking condition and what is needed to unblock.",
			},
		},
		"required":             []string{"status", "summary"},
		"additionalProperties": false,
	}
}

func executeGetGoalCapability(ctx context.Context, toolSession aiclitools.ToolSessionContext, args map[string]interface{}) (aiclitools.ToolResult, error) {
	runtimeSession := runtimeSessionFromToolContext(toolSession)
	if runtimeSession == nil {
		return aiclitools.ToolResult{Output: marshalIndentedJSON(map[string]interface{}{"goal": nil})}, nil
	}
	goal, ok, err := NewMetadataStore().Get(runtimeSession)
	if err != nil {
		return aiclitools.ToolResult{}, err
	}
	if !ok || goal == nil {
		return aiclitools.ToolResult{Output: marshalIndentedJSON(map[string]interface{}{"goal": nil})}, nil
	}
	return aiclitools.ToolResult{Output: marshalIndentedJSON(map[string]interface{}{
		"goal":             goal,
		"remaining_tokens": RemainingTokens(*goal),
	})}, nil
}

func executeUpdateGoalCapability(ctx context.Context, toolSession aiclitools.ToolSessionContext, args map[string]interface{}) (aiclitools.ToolResult, error) {
	if err := requireToolPersistence(toolSession); err != nil {
		return aiclitools.ToolResult{}, err
	}
	status := strings.TrimSpace(stringArg(args, "status"))
	if status != string(StatusComplete) && status != string(StatusBlocked) {
		return aiclitools.ToolResult{}, fmt.Errorf("update_goal status must be complete or blocked; pause, resume, and clear are controlled by the user")
	}
	summary := strings.TrimSpace(stringArg(args, "summary"))
	if summary == "" {
		return aiclitools.ToolResult{}, fmt.Errorf("update_goal requires a summary (completion evidence or blocking reason)")
	}

	runtimeSession := runtimeSessionFromToolContext(toolSession)
	store := NewMetadataStore()
	goal, ok, err := store.Get(runtimeSession)
	if err != nil {
		return aiclitools.ToolResult{}, err
	}
	if !ok || goal == nil {
		// Goal tools are exposed for every persistent session so the model can
		// use one stable tool surface. A session without a goal is therefore a
		// valid no-op, not a failed turn: callers must not turn this optional
		// housekeeping attempt into a failed session outcome.
		return aiclitools.ToolResult{
			Output: marshalIndentedJSON(map[string]interface{}{
				"updated": false,
				"goal":    nil,
				"reason":  "goal_missing",
				"message": "当前会话没有可更新的 goal；不要声称 goal 已更新。",
			}),
			Metadata: map[string]interface{}{
				"no_op":  true,
				"reason": "goal_missing",
			},
		}, nil
	}
	if status == string(StatusBlocked) {
		// 对齐 Codex：状态变更只允许从 active 发起；blocked 只记录“确实卡死”
		// 的判定（≥3 连同一阻塞由提示词约束，模型须自律遵守）。
		if goal.Status != StatusActive {
			return aiclitools.ToolResult{}, fmt.Errorf("update_goal can only mark an active goal blocked; current status is %s", goal.Status)
		}
		if err := ValidateStatusTransition(goal.Status, StatusBlocked); err != nil {
			return aiclitools.ToolResult{}, err
		}
		goal.Status = StatusBlocked
		goal.UpdatedAt = time.Now()
		goal.BlockedReason = summary
		updated, err := store.PutPersistent(ctx, toolSession.SessionStorage(), toolSession.SessionID(), *goal, MutationModel)
		if err != nil {
			return aiclitools.ToolResult{}, err
		}
		refreshToolSession(ctx, toolSession, updated)
		return aiclitools.ToolResult{Output: marshalIndentedJSON(map[string]interface{}{
			"goal":             goal,
			"remaining_tokens": RemainingTokens(*goal),
			"message":          "goal marked blocked; /goal resume 可解除并继续。",
		})}, nil
	}
	if goal.Status == StatusPaused {
		return aiclitools.ToolResult{}, fmt.Errorf("update_goal cannot complete a paused goal; resume the goal before model completion")
	}
	if goal.Status == StatusBlocked {
		return aiclitools.ToolResult{}, fmt.Errorf("update_goal cannot complete a blocked goal; resume the goal before model completion")
	}
	if err := ValidateStatusTransition(goal.Status, StatusComplete); err != nil {
		return aiclitools.ToolResult{}, err
	}
	now := time.Now()
	goal.Status = StatusComplete
	goal.UpdatedAt = now
	goal.CompletedAt = &now
	goal.CompletedBy = "model"
	goal.CompletionSummary = summary

	updated, err := store.PutPersistent(ctx, toolSession.SessionStorage(), toolSession.SessionID(), *goal, MutationModel)
	if err != nil {
		return aiclitools.ToolResult{}, err
	}
	refreshToolSession(ctx, toolSession, updated)
	return aiclitools.ToolResult{Output: marshalIndentedJSON(map[string]interface{}{
		"goal":                     goal,
		"remaining_tokens":         RemainingTokens(*goal),
		"completion_budget_report": CompletionBudgetReport(*goal),
	})}, nil
}

func runtimeSessionFromToolContext(toolSession aiclitools.ToolSessionContext) *runtimechat.Session {
	if toolSession == nil {
		return nil
	}
	return toolSession.RuntimeSession()
}

func requireToolPersistence(toolSession aiclitools.ToolSessionContext) error {
	if toolSession == nil || toolSession.RuntimeSession() == nil || toolSession.SessionStorage() == nil {
		return fmt.Errorf(PersistenceRequiredMessage)
	}
	return nil
}

func refreshToolSession(ctx context.Context, toolSession aiclitools.ToolSessionContext, updated *runtimechat.Session) {
	if toolSession == nil || updated == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = toolSession.RefreshRuntimeSession(ctx, updated)
}

func stringArg(args map[string]interface{}, key string) string {
	if len(args) == 0 {
		return ""
	}
	value, _ := args[key].(string)
	return value
}

func RemainingTokens(goal SessionGoal) interface{} {
	if goal.TokenBudget <= 0 {
		return nil
	}
	remaining := goal.TokenBudget - goal.TokensUsed
	if remaining < 0 {
		remaining = 0
	}
	return remaining
}

func CompletionBudgetReport(goal SessionGoal) string {
	parts := make([]string, 0, 2)
	if goal.TokenBudget > 0 {
		parts = append(parts, fmt.Sprintf("tokens used: %d of %d", goal.TokensUsed, goal.TokenBudget))
	}
	if goal.TimeUsedSeconds > 0 {
		parts = append(parts, fmt.Sprintf("time used: %d seconds", goal.TimeUsedSeconds))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Goal achieved. Report final budget usage to the user: " + strings.Join(parts, "; ") + "."
}

func ValidateStatusTransition(from Status, to Status) error {
	if from == to {
		return nil
	}
	switch from {
	case StatusActive:
		if to == StatusPaused || to == StatusComplete || to == StatusBlocked || to == StatusBudgetLimited {
			return nil
		}
	case StatusPaused:
		if to == StatusActive || to == StatusComplete {
			return nil
		}
	case StatusBlocked:
		if to == StatusActive || to == StatusComplete {
			return nil
		}
	case StatusBudgetLimited:
		if to == StatusActive || to == StatusComplete {
			return nil
		}
	case StatusComplete:
		return fmt.Errorf("goal 已完成；请使用 /goal clear 清除，或 /goal <objective> 设置新目标")
	}
	return fmt.Errorf("不支持的 goal 状态转换: %s -> %s", from, to)
}

func marshalIndentedJSON(value interface{}) string {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Sprintf(`{"error":%q}`, err.Error())
	}
	return string(data)
}
