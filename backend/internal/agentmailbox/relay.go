package agentmailbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	DefaultRelayBatchSize   = 64
	DefaultRelayBaseBackoff = 250 * time.Millisecond
	DefaultRelayMaxBackoff  = 60 * time.Second
	DefaultRelayMaxAttempts = 8
)

// RelayResult summarizes one bounded outbox pass.
type RelayResult struct {
	Published int `json:"published"`
	Deferred  int `json:"deferred"`
	Attention int `json:"attention"`
}

// Relay publishes pending execution reports into the mailbox. It is safe to run
// concurrently because both outbox and mailbox are idempotent by MessageID.
type Relay struct {
	Outbox      Outbox
	Mailbox     Store
	Now         func() time.Time
	BatchSize   int
	BaseBackoff time.Duration
	MaxBackoff  time.Duration
	MaxAttempts int
}

func (r *Relay) RunOnce(ctx context.Context) (RelayResult, error) {
	result := RelayResult{}
	if r == nil || r.Outbox == nil {
		return result, fmt.Errorf("agentmailbox: relay outbox is not configured")
	}
	if r.Mailbox == nil {
		return result, fmt.Errorf("agentmailbox: relay mailbox is not configured")
	}
	if err := contextErr(ctx); err != nil {
		return result, err
	}
	now := time.Now().UTC()
	if r.Now != nil {
		now = r.Now().UTC()
	}
	limit := r.BatchSize
	if limit <= 0 {
		limit = DefaultRelayBatchSize
	}
	if limit > MaxReadLimit {
		limit = MaxReadLimit
	}
	maxAttempts := r.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = DefaultRelayMaxAttempts
	}
	pending, err := r.Outbox.ListPending(ctx, now, limit)
	if err != nil {
		return result, err
	}
	var errs []error
	for _, item := range pending {
		if err := contextErr(ctx); err != nil {
			errs = append(errs, err)
			break
		}
		msg := item.Message
		externalID := item.ExternalID
		if externalID == "" {
			externalID = msg.MessageID
		}
		if _, _, appendErr := r.Mailbox.Append(ctx, msg); appendErr != nil {
			attempts := item.Attempts + 1
			if attempts >= maxAttempts {
				attention, ok := relayDeliveryFailureAttention(msg, attempts, appendErr, now)
				if ok {
					if _, _, attentionErr := r.Mailbox.Append(ctx, attention); attentionErr == nil {
						// An attention row is an alarm, not proof that the
						// original terminal reached the parent. Keep the
						// original outbox snapshot recoverable and schedule a
						// bounded retry under the same external id.
						next := now.Add(relayBackoff(attempts, r.BaseBackoff, r.MaxBackoff))
						if deferErr := r.Outbox.Defer(ctx, externalID, next, appendErr.Error()); deferErr != nil {
							errs = append(errs, errors.Join(appendErr, deferErr))
						}
						result.Attention++
						result.Deferred++
						continue
					} else {
						appendErr = errors.Join(appendErr, attentionErr)
					}
				}
			}
			next := now.Add(relayBackoff(item.Attempts+1, r.BaseBackoff, r.MaxBackoff))
			if deferErr := r.Outbox.Defer(ctx, externalID, next, appendErr.Error()); deferErr != nil {
				errs = append(errs, errors.Join(appendErr, deferErr))
			} else {
				errs = append(errs, appendErr)
			}
			result.Deferred++
			continue
		}
		if markErr := r.Outbox.MarkPublished(ctx, externalID, now); markErr != nil {
			// The mailbox append already succeeded. The next pass will append the
			// same MessageID, receive a duplicate, and then retry the mark.
			errs = append(errs, markErr)
		}
		result.Published++
	}
	return result, errors.Join(errs...)
}

func relayDeliveryFailureAttention(msg Message, attempts int, cause error, now time.Time) (Message, bool) {
	taskID := strings.TrimSpace(msg.TaskID)
	if taskID == "" {
		taskID = strings.TrimSpace(msg.ChildID)
	}
	if taskID == "" || strings.TrimSpace(msg.ParentSessionID) == "" {
		return Message{}, false
	}
	// Keep one stable attention payload for the original message. The
	// attention id is deliberately idempotent, so later recovery passes must
	// append the same row rather than turning each retry into a conflicting
	// replacement with a different attempt count.
	summary := "child report delivery failed"
	if cause != nil {
		if text := strings.TrimSpace(cause.Error()); text != "" {
			summary += ": " + truncateRelayText(text, 512)
		}
	}
	attention := Message{
		MessageID:           StableMessageID(taskID, msg.ChildID, ExecutionGenerationOf(msg), KindAttention, StatusNeedsAttention, "delivery_failed:"+msg.MessageID),
		ParentSessionID:     strings.TrimSpace(msg.ParentSessionID),
		OriginTurnID:        strings.TrimSpace(msg.OriginTurnID),
		ExecutionGeneration: msg.ExecutionGeneration,
		TaskID:              taskID,
		ChildID:             strings.TrimSpace(msg.ChildID),
		DisplayName:         strings.TrimSpace(msg.DisplayName),
		Kind:                KindAttention,
		Status:              StatusNeedsAttention,
		Summary:             summary,
		ResultRef:           "delivery_failed:" + strings.TrimSpace(msg.MessageID),
		ErrorClass:          "delivery_failed",
		Retryable:           true,
		CreatedAt:           now.UTC(),
	}
	normalized, err := attention.Normalize()
	if err != nil {
		return Message{}, false
	}
	return normalized, true
}

// RequeueDeliveryFailure reopens the original outbox row referenced by a
// delivery_failed attention. It is intentionally explicit: a delivered
// attention may have moved the parent into an escalated phase, so requeueing
// must be initiated by the recovery/repair path rather than by a mailbox read.
func RequeueDeliveryFailure(ctx context.Context, outbox Outbox, attention Message, now time.Time) error {
	if outbox == nil {
		return fmt.Errorf("agentmailbox: relay outbox is not configured")
	}
	ref := strings.TrimSpace(attention.ResultRef)
	const prefix = "delivery_failed:"
	if attention.ErrorClass != "delivery_failed" || !strings.HasPrefix(ref, prefix) {
		return fmt.Errorf("agentmailbox: message is not a delivery_failed attention")
	}
	originalID := strings.TrimSpace(strings.TrimPrefix(ref, prefix))
	if originalID == "" {
		return fmt.Errorf("agentmailbox: delivery_failed attention has no original message id")
	}
	requeueable, ok := outbox.(RequeueableOutbox)
	if !ok || requeueable == nil {
		return fmt.Errorf("agentmailbox: outbox does not support delivery recovery")
	}
	return requeueable.Requeue(ctx, originalID, now)
}

func truncateRelayText(value string, limit int) string {
	runes := []rune(strings.Join(strings.Fields(value), " "))
	if limit <= 0 || len(runes) <= limit {
		return string(runes)
	}
	if limit <= 3 {
		return string(runes[:limit])
	}
	return string(runes[:limit-3]) + "..."
}

func relayBackoff(attempts int, base, max time.Duration) time.Duration {
	if base <= 0 {
		base = DefaultRelayBaseBackoff
	}
	if max <= 0 {
		max = DefaultRelayMaxBackoff
	}
	if attempts < 1 {
		attempts = 1
	}
	if attempts > 8 {
		attempts = 8
	}
	delay := base
	for i := 1; i < attempts; i++ {
		delay *= 2
		if delay >= max {
			return max
		}
	}
	if delay > max {
		return max
	}
	return delay
}
