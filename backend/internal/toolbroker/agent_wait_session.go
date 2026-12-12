package toolbroker

import (
	"context"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// LoadTerminalAgentSessionResult fences a result-bearing read with the same
// durable lifecycle authority used by the obligation join. Idle alone is NOT
// success; only an unchanged, versioned completion may correct idle's generic
// "pending" projection. Live runtime/run/interaction evidence still wins.
func LoadTerminalAgentSessionResult(
	ctx context.Context,
	sessionID string,
	resolver subagentbatch.AgentSessionExecutionResolver,
	runs supervision.ExecutionRunStore,
	load func(context.Context, string) (*AgentStatusResult, error),
	completions ...AgentSessionCompletionLoader,
) (*AgentStatusResult, error) {
	if load == nil {
		return nil, fmt.Errorf("terminal wait: session result reader unavailable")
	}
	var before subagentbatch.ExecutionRecord
	var found bool
	var err error
	if resolver != nil {
		before, found, err = resolver.AgentSessionExecution(ctx, sessionID)
		if err != nil {
			return nil, err
		}
	}
	result, err := load(ctx, sessionID)
	if err != nil || result == nil {
		return result, err
	}
	if result.SessionID != sessionID {
		return nil, fmt.Errorf("terminal wait: session result identity mismatch")
	}
	if !found {
		result.ExecutionStatus = "unknown"
		return result, nil
	}
	if strings.TrimSpace(result.Output) == "" && strings.TrimSpace(result.Error) == "" &&
		before.Version > 0 && subagentbatch.ExecutionTerminal(before.Status) && len(completions) > 0 && completions[0] != nil {
		body, readErr := completions[0](ctx, before)
		if readErr != nil {
			return nil, readErr
		}
		if body != "" {
			result.Output = body
			// Reading the completion record can prove an explicit empty
			// outcome, never that the delegated task produced useful work.
			result.ResultDisposition = string(subagentbatch.ResultDispositionUnavailable)
		}
	}
	var latestRun *supervision.ExecutionRun
	if runs != nil {
		rows, readErr := runs.ListExecutionRunsBySession(ctx, sessionID, 1)
		if readErr != nil {
			return nil, readErr
		}
		if len(rows) > 0 {
			latestRun = &rows[0]
			result.RunID, result.RunStatus = latestRun.RunID, latestRun.Status
		}
	}
	after, exists, err := resolver.AgentSessionExecution(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if !exists || before.ExecutionID != after.ExecutionID || before.Kind != after.Kind || before.Status != after.Status ||
		before.Version != after.Version || before.ResultRef != after.ResultRef || !before.LastProgressAt.Equal(after.LastProgressAt) {
		result.ExecutionStatus = string(subagentbatch.ExecutionRunning)
		return result, nil
	}
	if latestRun != nil && (after.LastProgressAt.IsZero() || latestRun.StartedAt.After(after.LastProgressAt)) {
		result.ExecutionStatus = string(subagentbatch.ExecutionRunning)
		return result, nil
	}
	if !subagentbatch.ExecutionTerminal(after.Status) {
		// A newer running marker may precede the runtime snapshot update.
		result.ExecutionStatus = string(subagentbatch.ExecutionRunning)
		return result, nil
	}
	if after.ExecutionID != sessionID || after.Version <= 0 || after.Kind != subagentbatch.ExecutionKindAgentSession {
		result.ExecutionStatus = "unknown"
		return result, nil
	}
	if !result.Exists ||
		result.PendingApproval || result.PendingQuestion || result.PendingTool || result.Queued || result.CurrentTurnID != "" ||
		result.PendingToolCallID != "" || result.PendingToolName != "" ||
		!strings.EqualFold(strings.TrimSpace(result.Status), "idle") ||
		(result.RunStatus != "" && synthesisStatusClass(result.RunStatus) == "pending") {
		return result, nil
	}
	execution := strings.TrimSpace(result.ExecutionStatus)
	if execution != "" && execution != string(subagentbatch.ExecutionPending) &&
		!subagentbatch.ExecutionTerminal(subagentbatch.ExecutionStatus(execution)) {
		return result, nil
	}
	// Do not retire a genuinely live/unknown task. "ready" is a stale identity
	// projection, not evidence of a new execution, once completion is fenced.
	task := strings.TrimSpace(result.CurrentTaskStatus)
	if task != "" && !strings.EqualFold(task, "ready") && synthesisStatusClass(task) == "pending" {
		return result, nil
	}
	result.ExecutionStatus = string(after.Status)
	return result, nil
}
