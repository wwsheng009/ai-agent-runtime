package toolbroker

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

const parentMailboxEventType = "child_report"

// readParentMailboxEvents is the only no-target subagent_events path. It reads
// agentmailbox v2 immutable reports through the same wait port as subagent_wait.
// It never inspects the legacy AgentControl mailbox and never advances a
// mailbox cursor: report consumption belongs to subagent_wait.
func (b *Broker) readParentMailboxEvents(ctx context.Context, parentSessionID string, request ReadAgentEventsArgs) (interface{}, map[string]interface{}, error) {
	if b == nil || b.AgentSessions == nil {
		return nil, nil, fmt.Errorf("agent session controller is not configured")
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return nil, nil, fmt.Errorf("parent session id is required")
	}
	waitArgs := WaitAgentArgs{
		SessionID:   parentSessionID,
		AfterSeq:    request.AfterSeq,
		MailboxOnly: true,
	}
	if request.WaitMs > 0 {
		waitArgs.TimeoutMs = request.WaitMs
	} else {
		waitArgs.Peek = true
	}
	wait, err := b.AgentSessions.Wait(ctx, waitArgs)
	if err != nil {
		return nil, nil, err
	}
	if wait == nil || wait.Mailbox == nil {
		result := &AgentEventsResult{
			SessionID:  parentSessionID,
			TimedOut:   wait != nil && wait.TimedOut,
			NextAction: "mailbox_events_unavailable: use subagent_wait to consume parent mailbox reports",
		}
		return result, withVolatileEmptyReplayMetadata(map[string]interface{}{
			"count":        0,
			"mailbox_only": true,
		}), nil
	}
	events := parentMailboxEventItems(*wait.Mailbox)
	limit := request.Limit
	if limit <= 0 {
		limit = 20
	}
	if len(events) > limit {
		events = events[:limit]
	}
	result := &AgentEventsResult{
		SessionID:   parentSessionID,
		Events:      events,
		Count:       len(events),
		LatestSeq:   wait.LatestSeq,
		TimedOut:    wait.TimedOut,
		UnreadCount: wait.PendingCount,
		NextAction:  "read_only_mailbox_preview: use subagent_wait to deliver and acknowledge these reports; subagent_events does not advance the parent mailbox cursor",
	}
	return result, withVolatileEmptyReplayMetadata(map[string]interface{}{
		"count":         result.Count,
		"latest_seq":    result.LatestSeq,
		"mailbox_only":  true,
		"read_only":     true,
		"next_action":   result.NextAction,
		"pending_count": wait.PendingCount,
	}), nil
}

func parentMailboxEventItems(wait agentcoord.WaitResult) []AgentEventItem {
	all := make([]agentmailbox.Message, 0, len(wait.Messages)+len(wait.Attention)+len(wait.Progress))
	all = append(all, wait.Messages...)
	all = append(all, wait.Attention...)
	all = append(all, wait.Progress...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })
	events := make([]AgentEventItem, 0, len(all))
	for _, message := range all {
		payload := map[string]interface{}{
			"message_id":   message.MessageID,
			"task_id":      message.TaskID,
			"child_id":     message.ChildID,
			"display_name": message.DisplayName,
			"kind":         string(message.Kind),
			"status":       string(message.Status),
			"summary":      message.Summary,
			"result_ref":   message.ResultRef,
			"result_body":  message.ResultBody,
			"partial":      message.Partial,
			"error_class":  message.ErrorClass,
			"retryable":    message.Retryable,
			"mailbox_seq":  message.Seq,
		}
		events = append(events, AgentEventItem{
			Seq:       message.Seq,
			Type:      parentMailboxEventType,
			SessionID: firstNonEmptyToolValue(message.ChildID, message.TaskID),
			Timestamp: message.CreatedAt,
			Payload:   payload,
		})
	}
	return events
}
