package agentmailboxadapter

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

// PublishAttention uses the actor's original dispatch identity for both
// edges. Only a unique binding can recover an untagged direct event. Batch
// tasks retain their own task identity and do not adopt a direct binding.
func PublishAttention(ctx context.Context, store agentmailbox.Store, parent, task, child, display, turn, event string, payload map[string]any, resolved bool) error {
	if task == child {
		key, err := agentmailbox.ResolveDirectCompletionKey(ctx, store, agentmailbox.DirectExecutionKey{
			ParentSessionID: parent, OriginTurnID: turn, TaskID: task,
		}, payload)
		if err != nil {
			return err
		}
		turn = key.OriginTurnID
		if _, tagged := payload["execution_generation"]; !tagged && key.ExecutionGeneration > 0 {
			// Event payloads can be shared with other subscribers.
			copyPayload := make(map[string]any, len(payload)+1)
			for k, v := range payload {
				copyPayload[k] = v
			}
			copyPayload["execution_generation"] = key.ExecutionGeneration
			payload = copyPayload
		}
	}
	build := AttentionReport
	if resolved {
		build = AttentionResolutionReport
	}
	msg, ok, err := build(parent, task, child, display, turn, event, payload, time.Now().UTC())
	if err != nil || !ok {
		return err
	}
	return agentmailbox.EnqueueOrAppend(ctx, store, msg)
}

func attentionIdentity(turn string, payload map[string]any) (string, int64, error) {
	if raw, ok := payload["origin_turn_id"]; ok {
		eventTurn, _ := raw.(string)
		if strings.TrimSpace(eventTurn) == "" {
			return "", 0, agentmailbox.ErrDirectExecutionMismatch
		}
		turn = eventTurn
	}
	turn = strings.TrimSpace(turn)
	if raw, ok := payload["execution_generation"]; ok {
		gen, err := agentmailbox.EventExecutionGeneration(raw)
		return turn, gen, err
	}
	return turn, 0, nil
}

func attentionVersion(turn string, generation int64, version string) string {
	if generation == 0 {
		return version
	}
	return fmt.Sprintf("%s\x00%s\x00%d", version, turn, generation)
}

// AttentionReport builds the model-visible attention item for a child blocked
// on approval or input. It is intentionally not a terminal status.
func AttentionReport(
	parentSessionID, taskID, childID, displayName, parentTurnID, eventType string,
	payload map[string]interface{},
	now time.Time,
) (agentmailbox.Message, bool, error) {
	parentSessionID = strings.TrimSpace(parentSessionID)
	taskID = strings.TrimSpace(taskID)
	childID = strings.TrimSpace(childID)
	eventType = strings.TrimSpace(eventType)
	if parentSessionID == "" || taskID == "" || childID == "" || eventType == "" {
		return agentmailbox.Message{}, false, fmt.Errorf("agentmailboxadapter: attention report identity is incomplete")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	requestID := firstNonEmptyAttention(
		attentionString(payload, "request_id"),
		attentionString(payload, "question_id"),
		attentionString(payload, "id"),
	)
	summary := ""
	errorClass := ""
	if strings.Contains(strings.ToLower(eventType), "question") {
		summary = firstNonEmptyAttention(
			attentionString(payload, "prompt"),
			attentionString(payload, "question"),
			"Child requires user input",
		)
		errorClass = "input_required"
	} else {
		toolName := attentionString(payload, "tool_name")
		reason := firstNonEmptyAttention(
			attentionString(payload, "reason"),
			attentionString(payload, "message"),
			attentionString(payload, "prompt"),
		)
		summary = strings.TrimSpace(strings.Join([]string{toolName, reason}, " "))
		if summary == "" {
			summary = "Child requires tool approval"
		}
		errorClass = "approval_required"
	}
	summary = clipMailboxSummary(oneLine(summary))
	turn, generation, err := attentionIdentity(parentTurnID, payload)
	if err != nil {
		return agentmailbox.Message{}, false, err
	}
	resultVersion := attentionVersion(turn, generation, eventType+":"+requestID)
	executionVersion := now.UnixNano()
	if requestID != "" {
		executionVersion = 0
	}
	messageID := agentmailbox.StableMessageID(
		taskID,
		childID,
		executionVersion,
		agentmailbox.KindAttention,
		agentmailbox.StatusNeedsAttention,
		resultVersion,
	)
	displayName = firstNonEmptyAttention(displayName, childID)
	resultRef := ""
	if requestID != "" {
		resultRef = "attention:" + requestID
	}
	message := agentmailbox.Message{
		MessageID:           messageID,
		ParentSessionID:     parentSessionID,
		OriginTurnID:        turn,
		ExecutionGeneration: generation,
		TaskID:              taskID,
		ChildID:             childID,
		DisplayName:         strings.TrimSpace(displayName),
		Kind:                agentmailbox.KindAttention,
		Status:              agentmailbox.StatusNeedsAttention,
		Summary:             summary,
		ResultRef:           resultRef,
		ErrorClass:          errorClass,
		CreatedAt:           now,
	}
	normalized, err := message.Normalize()
	if err != nil {
		return agentmailbox.Message{}, false, err
	}
	return normalized, true, nil
}

// AttentionResolutionReport records that an attention item was resolved while
// the child keeps running. Mailbox v2 has no separate "resolved attention"
// kind, so this is a progress message: it supersedes the earlier attention row
// for the same task without pretending the task reached a terminal state.
func AttentionResolutionReport(
	parentSessionID, taskID, childID, displayName, parentTurnID, eventType string,
	payload map[string]interface{},
	now time.Time,
) (agentmailbox.Message, bool, error) {
	parentSessionID = strings.TrimSpace(parentSessionID)
	taskID = strings.TrimSpace(taskID)
	childID = strings.TrimSpace(childID)
	eventType = strings.TrimSpace(eventType)
	if parentSessionID == "" || taskID == "" || childID == "" || eventType == "" {
		return agentmailbox.Message{}, false, fmt.Errorf("agentmailboxadapter: attention resolution identity is incomplete")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	requestID := firstNonEmptyAttention(
		attentionString(payload, "request_id"),
		attentionString(payload, "question_id"),
		attentionString(payload, "id"),
	)
	summary := "Child attention resolved; task is still running"
	if strings.Contains(strings.ToLower(eventType), "question") {
		summary = "Child question answered; task is still running"
	}
	if text := firstNonEmptyAttention(
		attentionString(payload, "answer"),
		attentionString(payload, "reason"),
	); text != "" {
		summary += ": " + oneLine(text)
	}
	summary = clipMailboxSummary(summary)
	turn, generation, err := attentionIdentity(parentTurnID, payload)
	if err != nil {
		return agentmailbox.Message{}, false, err
	}
	executionVersion := now.UnixNano()
	if requestID != "" {
		executionVersion = 0
	}
	messageID := agentmailbox.StableMessageID(
		taskID,
		childID,
		executionVersion,
		agentmailbox.KindProgress,
		agentmailbox.StatusRunning,
		attentionVersion(turn, generation, eventType+":"+requestID),
	)
	message := agentmailbox.Message{
		MessageID:           messageID,
		ParentSessionID:     parentSessionID,
		OriginTurnID:        turn,
		ExecutionGeneration: generation,
		TaskID:              taskID,
		ChildID:             childID,
		DisplayName:         firstNonEmptyAttention(displayName, childID),
		Kind:                agentmailbox.KindProgress,
		Status:              agentmailbox.StatusRunning,
		Summary:             summary,
		CreatedAt:           now,
	}
	if requestID != "" {
		message.ResultRef = "attention:" + requestID
	}
	normalized, err := message.Normalize()
	if err != nil {
		return agentmailbox.Message{}, false, err
	}
	return normalized, true, nil
}

func attentionString(payload map[string]interface{}, key string) string {
	if payload == nil {
		return ""
	}
	switch value := payload[key].(type) {
	case string:
		return strings.TrimSpace(value)
	case fmt.Stringer:
		return strings.TrimSpace(value.String())
	default:
		return ""
	}
}

func firstNonEmptyAttention(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}
