package chat

import (
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

// IsFinalChildCompletionEvent distinguishes a real child completion from the
// session_end marker emitted when a parent turn is parked waiting for mailbox.
// New completion events must explicitly carry final=true. Non-final parked
// session_end events and unmarked historical rows are not completion evidence.
func IsFinalChildCompletionEvent(event runtimeevents.Event) bool {
	typ := strings.TrimSpace(event.Type)
	if typ != EventSessionEnd && typ != EventSessionInterrupted {
		return false
	}
	final, ok := event.Payload["final"].(bool)
	return ok && final
}

// ChildCompletionStatus classifies the same terminal event identically on the
// actor bus (SessionStatus) and after JSON replay (string). A requested stop
// wins over success=false, which also occurs on ordinary provider failures.
func ChildCompletionStatus(event runtimeevents.Event) string {
	if strings.TrimSpace(event.Type) == EventSessionInterrupted {
		return string(SessionStopped)
	}
	var status string
	switch value := event.Payload["status"].(type) {
	case SessionStatus:
		status = string(value)
	case string:
		status = value
	}
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "canceled", "cancelled", "stopped", "interrupted":
		return string(SessionStopped)
	}
	if success, ok := event.Payload["success"].(bool); ok && !success {
		return "failed"
	}
	if status = strings.TrimSpace(status); status != "" {
		return status
	}
	return string(SessionIdle)
}

// CopyChildCompletionFields forwards only actor-owned evidence. The host owns
// parent/child identity and the normalized status. Dispatch routing is echoed
// by the receiving actor, not inferred from a later child snapshot. Partial work is
// bounded by the actor and is never a substitute for a final report.
func CopyChildCompletionFields(target, payload map[string]interface{}) {
	if target == nil || len(payload) == 0 {
		return
	}
	for _, key := range []string{
		"success", "error", "duration", "steps", "trace_id", "turn_id",
		"origin_turn_id", "origin_episode_id", "execution_generation",
		"summary", "output_present",
		"partial_summary", "partial_source", "partial_steps",
		"usage_prompt_tokens", "usage_completion_tokens", "usage_total_tokens",
		"usage_cached_tokens", "usage_cache_read_tokens", "usage_cache_creation_tokens",
		"usage_uncached_input_tokens", "usage_input_total_tokens", "usage_cache_read_reported",
		"usage_cache_miss_tokens", "usage_cache_miss_reported", "usage_cache_status",
		"usage_reasoning_tokens",
	} {
		if value, ok := payload[key]; ok {
			target[key] = value
		}
	}
	if seq, ok := payload["seq"]; ok {
		target["source_event_seq"] = seq
	}
}

// ChildCompletionSummary extracts the bounded final assistant output of a
// direct child session for its parent-mailbox terminal report. Without this,
// a successful direct spawn only says "completed" even though the child
// produced an answer. It reuses the same bounded product selection as
// interrupted-run salvage so the report stays within the mailbox budget.
//
// terminalPayload is the source session_end payload. Only successful runs
// that actually reported output may borrow the last assistant message, so a
// forked child that fails before answering cannot surface the parent's forked
// history as its own result.
func ChildCompletionSummary(session *Session, terminalPayload map[string]interface{}) string {
	if success, ok := terminalPayload["success"].(bool); ok && !success {
		return ""
	}
	if present, ok := terminalPayload["output_present"].(bool); ok && !present {
		return ""
	}
	if summary, ok := terminalPayload["summary"].(string); ok && strings.TrimSpace(summary) != "" {
		return clipPartialProduct(summary)
	}
	if !ChildCompletionNeedsHistory(session, terminalPayload) {
		return ""
	}
	return clipPartialProduct(lastAssistantMessage(session))
}

// ChildCompletionHasLegacyOutput identifies successful events that reported
// output without embedding it. This check needs no session read.
func ChildCompletionHasLegacyOutput(terminalPayload map[string]interface{}) bool {
	if summary, _ := terminalPayload["summary"].(string); strings.TrimSpace(summary) != "" {
		return false
	}
	// Missing evidence is not proof that this run produced the transcript's
	// last answer (which may be inherited fork history).
	success, _ := terminalPayload["success"].(bool)
	present, _ := terminalPayload["output_present"].(bool)
	return success && present
}

// ChildCompletionNeedsHistory can be checked on metadata before loading a
// legacy transcript. ChildCompletionSummary checks the actual snapshot again
// because a reusable child may have advanced between reads.
func ChildCompletionNeedsHistory(session *Session, terminalPayload map[string]interface{}) bool {
	if session == nil || !ChildCompletionHasLegacyOutput(terminalPayload) {
		return false
	}
	// A historical event may be replayed while this session already holds a
	// later turn's product. Only the event's own snapshot may supply a legacy
	// transcript fallback; new events carry their product above.
	if turnID, _ := terminalPayload["origin_turn_id"].(string); strings.TrimSpace(turnID) != "" {
		if strings.TrimSpace(turnID) != agentcontrol.ContextString(session, agentcontrol.SessionContextParentTurnID) {
			return false
		}
		if generation := payloadInt64Value(terminalPayload["execution_generation"]); generation > 0 &&
			generation != agentcontrol.ContextInt64(session, agentcontrol.SessionContextExecutionGeneration) {
			return false
		}
	}
	return true
}
