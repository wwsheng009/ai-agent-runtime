package agentmailboxadapter

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

// DirectChildReport commits one direct child execution to the parent mailbox.
// CLI and API hosts supply the same actor-owned identity and payload; report
// formatting, bounds and direct-terminal arbitration live here exactly once.
func DirectChildReport(
	ctx context.Context,
	store agentmailbox.Store,
	parentSessionID, childSessionID, displayName, parentTurnID, status string,
	event runtimeevents.Event,
	payload map[string]interface{},
	resultRef string,
	executionGeneration int64,
) error {
	if store == nil {
		return nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	childSessionID = strings.TrimSpace(childSessionID)
	if parentSessionID == "" || childSessionID == "" {
		return fmt.Errorf("agentmailboxadapter: parent and child session ids are required")
	}
	key, err := agentmailbox.ResolveDirectCompletionKey(ctx, store, agentmailbox.DirectExecutionKey{
		ParentSessionID:     parentSessionID,
		OriginTurnID:        strings.TrimSpace(parentTurnID),
		TaskID:              childSessionID,
		ExecutionGeneration: executionGeneration,
	}, event.Payload)
	if err != nil {
		return err
	}

	mailboxStatus, err := directChildMailboxStatus(status)
	if err != nil {
		return err
	}
	summary := directChildPayloadString(payload, "summary")
	if summary == "" {
		summary = "Subagent " + childSessionID + " completed with status " + strings.TrimSpace(status)
	}
	resultBody := directChildPayloadString(payload, "partial_summary")
	message := agentmailbox.Message{
		MessageID:           agentmailbox.StableMessageID(childSessionID, childSessionID, event.Timestamp.UTC().UnixNano(), agentmailbox.KindTerminal, mailboxStatus, directChildTerminalVersion(event)),
		ParentSessionID:     parentSessionID,
		OriginTurnID:        key.OriginTurnID,
		ExecutionGeneration: key.ExecutionGeneration,
		TaskID:              childSessionID,
		ChildID:             childSessionID,
		DisplayName:         strings.TrimSpace(displayName),
		Kind:                agentmailbox.KindTerminal,
		Status:              mailboxStatus,
		Summary:             directChildClip(summary, agentmailbox.DefaultMaxSummaryRunes, agentmailbox.DefaultMaxSummaryBytes),
		ResultRef:           strings.TrimSpace(resultRef),
		ResultBody:          directChildClip(resultBody, agentmailbox.DefaultMaxResultBodyRunes, agentmailbox.DefaultMaxResultBodyBytes),
		Partial:             directChildPayloadBool(payload, "partial") || resultBody != "",
		ErrorClass:          directChildPayloadString(payload, "error_class"),
		Retryable:           directChildPayloadBool(payload, "retryable"),
		CreatedAt:           event.Timestamp.UTC(),
	}
	if message.DisplayName == "" {
		message.DisplayName = childSessionID
	}
	if message.CreatedAt.IsZero() {
		message.CreatedAt = time.Now().UTC()
	}
	return agentmailbox.CommitDirectTerminal(ctx, store, message)
}

func directChildMailboxStatus(status string) (agentmailbox.Status, error) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "complete", "idle", "succeeded", "success":
		return agentmailbox.StatusCompleted, nil
	case "canceled", "cancelled", "stopped", "interrupted":
		return agentmailbox.StatusCanceled, nil
	case "timed_out", "timeout":
		return agentmailbox.StatusTimedOut, nil
	case "failed", "error", "failure", "failed_with_result":
		return agentmailbox.StatusFailed, nil
	default:
		return "", fmt.Errorf("agentmailboxadapter: unsupported direct child terminal status %q", status)
	}
}

func directChildTerminalVersion(event runtimeevents.Event) string {
	if traceID := strings.TrimSpace(event.TraceID); traceID != "" {
		return traceID
	}
	if !event.Timestamp.IsZero() {
		return event.Timestamp.UTC().Format(time.RFC3339Nano)
	}
	return ""
}

func directChildPayloadString(payload map[string]interface{}, key string) string {
	if payload == nil {
		return ""
	}
	switch value := payload[key].(type) {
	case string:
		return strings.TrimSpace(value)
	case []byte:
		return strings.TrimSpace(string(value))
	case fmt.Stringer:
		return strings.TrimSpace(value.String())
	default:
		return ""
	}
}

func directChildPayloadBool(payload map[string]interface{}, key string) bool {
	if payload == nil {
		return false
	}
	value, _ := payload[key].(bool)
	return value
}

func directChildClip(value string, runeLimit, byteLimit int) string {
	return agentmailbox.ClipTextBytes(agentmailbox.ClipText(value, runeLimit), byteLimit)
}
