package commands

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

// appendLocalChildMailboxReport projects one lightweight child terminal event
// into the same parent mailbox used by batch task reports. The mailbox is the
// only model-visible completion channel; lifecycle notifications stay internal.
func appendLocalChildMailboxReport(
	ctx context.Context,
	store agentmailbox.Store,
	parentSessionID, childSessionID, childType, parentTurnID, status string,
	event runtimeevents.Event,
	payload map[string]interface{},
	resultRef string,
	executionGeneration ...int64,
) error {
	if store == nil {
		return nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	childSessionID = strings.TrimSpace(childSessionID)
	if parentSessionID == "" || childSessionID == "" {
		return fmt.Errorf("child mailbox report requires parent and child session ids")
	}
	kind := agentmailbox.KindTerminal
	mailboxStatus := childMailboxStatus(status)
	terminalVersion := strings.TrimSpace(event.TraceID)
	if terminalVersion == "" && !event.Timestamp.IsZero() {
		terminalVersion = event.Timestamp.UTC().Format(time.RFC3339Nano)
	}
	messageID := agentmailbox.StableMessageID(
		childSessionID,
		childSessionID,
		event.Timestamp.UTC().UnixNano(),
		kind,
		mailboxStatus,
		terminalVersion,
	)
	summary := mailboxString(payload, "summary")
	if summary == "" {
		summary = "Subagent " + childSessionID + " completed with status " + strings.TrimSpace(status)
	}
	summary = agentmailbox.ClipTextBytes(
		agentmailbox.ClipText(summary, agentmailbox.DefaultMaxSummaryRunes),
		agentmailbox.DefaultMaxSummaryBytes,
	)
	displayName := strings.TrimSpace(childType)
	if displayName == "" {
		displayName = childSessionID
	}
	resultBody := agentmailbox.ClipTextBytes(
		agentmailbox.ClipText(mailboxString(payload, "partial_summary"), agentmailbox.DefaultMaxResultBodyRunes),
		agentmailbox.DefaultMaxResultBodyBytes,
	)
	partial := mailboxBool(payload, "partial") || resultBody != ""
	var generation int64
	if len(executionGeneration) > 0 && executionGeneration[0] > 0 {
		generation = executionGeneration[0]
	}
	message := agentmailbox.Message{
		MessageID:           messageID,
		ParentSessionID:     parentSessionID,
		OriginTurnID:        strings.TrimSpace(parentTurnID),
		ExecutionGeneration: generation,
		TaskID:              childSessionID,
		ChildID:             childSessionID,
		DisplayName:         displayName,
		Kind:                kind,
		Status:              mailboxStatus,
		Summary:             summary,
		ResultRef:           strings.TrimSpace(resultRef),
		ResultBody:          resultBody,
		Partial:             partial,
		ErrorClass:          mailboxString(payload, "error_class"),
		Retryable:           mailboxBool(payload, "retryable"),
		CreatedAt:           event.Timestamp.UTC(),
	}
	if message.CreatedAt.IsZero() {
		message.CreatedAt = time.Now().UTC()
	}
	return agentmailbox.CommitDirectTerminal(ctx, store, message)
}

func childMailboxStatus(status string) agentmailbox.Status {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "complete", "idle", "succeeded", "success":
		return agentmailbox.StatusCompleted
	case "canceled", "cancelled", "stopped", "interrupted":
		return agentmailbox.StatusCanceled
	case "timed_out", "timeout":
		return agentmailbox.StatusTimedOut
	default:
		return agentmailbox.StatusFailed
	}
}

func mailboxString(payload map[string]interface{}, key string) string {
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

func mailboxBool(payload map[string]interface{}, key string) bool {
	if payload == nil {
		return false
	}
	value, _ := payload[key].(bool)
	return value
}
