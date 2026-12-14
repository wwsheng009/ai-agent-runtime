package toolbroker

import (
	"fmt"
	"strings"
)

// agentResultStatus selects the same conservative result status for terminal
// loading and synthesis. A terminal ledger/task projection cannot retire a
// restarted execution, a live run/session, or an unresolved current status.
func agentResultStatus(agent AgentStatusResult) string {
	if !agent.Exists {
		return "missing"
	}
	if agent.PendingApproval {
		return "waiting_approval"
	}
	if agent.PendingQuestion {
		return "waiting_input"
	}
	if agent.PendingTool || agent.PendingToolCallID != "" || agent.PendingToolName != "" ||
		agent.Queued || agent.CurrentTurnID != "" {
		return "running"
	}
	execution := strings.ToLower(strings.TrimSpace(agent.ExecutionStatus))
	if execution != "" && !isTerminalAgentExecution(execution) {
		switch execution {
		case "pending", "queued", "ready":
			return "pending"
		case "running", "canceling":
			return "running"
		default:
			// ExecutionStatus is canonical, not a legacy task/session alias.
			// Unknown values must not inherit success from an old task.
			return "unknown"
		}
	}
	for _, status := range []string{agent.RunStatus, agent.Status} {
		if status = strings.TrimSpace(status); status != "" && synthesisStatusClass(status) == "pending" {
			return status
		}
	}
	task := strings.TrimSpace(agent.CurrentTaskStatus)
	if strings.EqualFold(task, "ready") && isTerminalAgentExecution(execution) {
		// Team/task projections can lag execution completion. Only canonical
		// terminal evidence may replace ready; other live/unknown task states
		// still fall through as pending.
		return execution
	}
	return firstNonEmptySynthesisValue(task, execution, agent.RunStatus, agent.Status)
}

func isTerminalAgentExecution(status string) bool {
	switch status {
	case "succeeded", "completed", "completed_with_failures", "failed",
		"canceled", "timed_out", "orphaned", "superseded", "rejected", "abandoned":
		return true
	default:
		return false
	}
}

// agentResultError makes an existing abnormal terminal row consumable even
// when the child never produced a body. It never invents a successful result or
// fills in missing, live, unknown, or empty-success rows.
func agentResultError(agent AgentStatusResult, status string) string {
	if !agent.Exists || strings.TrimSpace(agent.Output) != "" || strings.TrimSpace(agent.Error) != "" {
		return agent.Error
	}
	switch synthesisStatusClass(status) {
	case "failed", "canceled", "timed_out":
		return fmt.Sprintf("%s: no result produced", strings.ToLower(strings.TrimSpace(status)))
	default:
		return agent.Error
	}
}
