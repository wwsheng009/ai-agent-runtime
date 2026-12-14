package agent

import (
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func newTurnGateReminderMessage(decision agentcoord.Decision) *types.Message {
	parts := []string{
		"The parent turn gate is not satisfied.",
		"Required child results have not been consumed into the model-visible mailbox history.",
		"Call subagent_wait to consume the terminal mailbox reports, then integrate or verify their content before finalizing.",
	}
	if len(decision.Pending) > 0 {
		parts = append(parts, "pending_task_ids="+strings.Join(decision.Pending, ","))
	}
	if len(decision.MissingResults) > 0 {
		parts = append(parts, "unconsumed_result_task_ids="+strings.Join(decision.MissingResults, ","))
	}
	if len(decision.Attention) > 0 {
		parts = append(parts, "attention_task_ids="+strings.Join(decision.Attention, ","))
	}
	if reason := strings.TrimSpace(decision.Reason); reason != "" {
		parts = append(parts, "reason="+reason)
	}
	parts = append(parts, "Do not claim the parent task is complete while the gate is closed.")
	return NewSystemReminderMessage(SystemReminder{
		Kind:    ReminderKindTurnGate,
		Body:    strings.Join(parts, " "),
		Durable: true,
	})
}
