package agentmailbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// MessageOutboxStore is the durable, generic delivery outbox used by hosts for
// terminal/attention messages that are not produced by the batch task outbox.
type MessageOutboxStore interface {
	EnqueueMessage(ctx context.Context, msg Message) error
	ListPendingMessages(ctx context.Context, now time.Time, limit int) ([]PendingMessage, error)
	MarkMessagePublished(ctx context.Context, messageID string, now time.Time) error
	DeferMessage(ctx context.Context, messageID string, next time.Time, reason string) error
}

// StoreOutbox adapts the mailbox's own generic outbox to the Relay Outbox port.
type StoreOutbox struct {
	Store MessageOutboxStore
}

var _ Outbox = (*StoreOutbox)(nil)

func NewStoreOutbox(store Store) *StoreOutbox {
	outbox, ok := store.(MessageOutboxStore)
	if !ok || outbox == nil {
		return nil
	}
	return &StoreOutbox{Store: outbox}
}

func (o *StoreOutbox) ListPending(ctx context.Context, now time.Time, limit int) ([]PendingMessage, error) {
	if o == nil || o.Store == nil {
		return nil, fmt.Errorf("agentmailbox: generic outbox is not configured")
	}
	return o.Store.ListPendingMessages(ctx, now, limit)
}

func (o *StoreOutbox) MarkPublished(ctx context.Context, messageID string, now time.Time) error {
	if o == nil || o.Store == nil {
		return fmt.Errorf("agentmailbox: generic outbox is not configured")
	}
	return o.Store.MarkMessagePublished(ctx, messageID, now)
}

func (o *StoreOutbox) Defer(ctx context.Context, messageID string, next time.Time, reason string) error {
	if o == nil || o.Store == nil {
		return fmt.Errorf("agentmailbox: generic outbox is not configured")
	}
	return o.Store.DeferMessage(ctx, messageID, next, reason)
}

// EnqueueOrAppend writes a message through the durable generic outbox when the
// host store supports it. In-memory/test stores keep the direct append
// behavior so narrow fakes do not need to implement the maintenance surface.
func EnqueueOrAppend(ctx context.Context, store Store, msg Message) error {
	if store == nil {
		return nil
	}
	if outbox, ok := store.(MessageOutboxStore); ok && outbox != nil {
		return outbox.EnqueueMessage(ctx, msg)
	}
	_, _, err := store.Append(ctx, msg)
	return err
}

type CombinedOutbox struct {
	outboxes []Outbox
}

var _ Outbox = (*CombinedOutbox)(nil)

func NewCombinedOutbox(outboxes ...Outbox) Outbox {
	filtered := make([]Outbox, 0, len(outboxes))
	for _, outbox := range outboxes {
		if outbox != nil {
			filtered = append(filtered, outbox)
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	return &CombinedOutbox{outboxes: filtered}
}

func (o *CombinedOutbox) ListPending(ctx context.Context, now time.Time, limit int) ([]PendingMessage, error) {
	if o == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = DefaultRelayBatchSize
	}
	seen := make(map[string]PendingMessage)
	for _, outbox := range o.outboxes {
		pending, err := outbox.ListPending(ctx, now, limit)
		if err != nil {
			return nil, err
		}
		for _, item := range pending {
			key := strings.TrimSpace(item.ExternalID)
			if key == "" {
				key = strings.TrimSpace(item.Message.MessageID)
			}
			if key == "" {
				continue
			}
			if _, exists := seen[key]; !exists {
				seen[key] = item
			}
		}
	}
	out := make([]PendingMessage, 0, len(seen))
	for _, item := range seen {
		out = append(out, item)
	}
	sort.SliceStable(out, func(i, j int) bool {
		left := out[i].Message.CreatedAt
		right := out[j].Message.CreatedAt
		if !left.Equal(right) {
			return left.Before(right)
		}
		return out[i].ExternalID < out[j].ExternalID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (o *CombinedOutbox) MarkPublished(ctx context.Context, externalID string, now time.Time) error {
	if o == nil {
		return nil
	}
	var errs []error
	for _, outbox := range o.outboxes {
		if err := outbox.MarkPublished(ctx, externalID, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (o *CombinedOutbox) Defer(ctx context.Context, externalID string, next time.Time, reason string) error {
	if o == nil {
		return nil
	}
	var errs []error
	for _, outbox := range o.outboxes {
		if err := outbox.Defer(ctx, externalID, next, reason); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *SQLiteStore) EnqueueMessage(ctx context.Context, msg Message) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	normalized, err := msg.Normalize()
	if err != nil {
		return err
	}
	payload, err := json.Marshal(normalized)
	if err != nil {
		return fmt.Errorf("agentmailbox: marshal generic outbox message: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `
INSERT INTO agent_mailbox_outbox
	(message_id, parent_session_id, payload_json, created_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(message_id) DO NOTHING`,
		normalized.MessageID, normalized.ParentSessionID, string(payload), formatMailboxTime(normalized.CreatedAt)); err != nil {
		return fmt.Errorf("agentmailbox: enqueue generic outbox message: %w", err)
	}
	return nil
}

func (s *SQLiteStore) ListPendingMessages(ctx context.Context, now time.Time, limit int) ([]PendingMessage, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if limit <= 0 {
		limit = DefaultRelayBatchSize
	}
	if limit > MaxReadLimit {
		limit = MaxReadLimit
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT message_id, payload_json, attempts
FROM agent_mailbox_outbox
WHERE published_at IS NULL
  AND (next_attempt_at IS NULL OR julianday(next_attempt_at) <= julianday(?))
ORDER BY created_at ASC, message_id ASC
LIMIT ?`, formatMailboxTime(now), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PendingMessage, 0, limit)
	for rows.Next() {
		var messageID, payload string
		var attempts int
		if err := rows.Scan(&messageID, &payload, &attempts); err != nil {
			return nil, err
		}
		var message Message
		if err := json.Unmarshal([]byte(payload), &message); err != nil {
			return nil, fmt.Errorf("agentmailbox: decode generic outbox message %s: %w", messageID, err)
		}
		message.Seq = 0
		out = append(out, PendingMessage{ExternalID: messageID, Message: message, Attempts: attempts})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *SQLiteStore) MarkMessagePublished(ctx context.Context, messageID string, now time.Time) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return fmt.Errorf("agentmailbox: generic outbox message id is required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE agent_mailbox_outbox SET published_at = ?
WHERE message_id = ? AND published_at IS NULL`, formatMailboxTime(now), messageID)
	return err
}

func (s *SQLiteStore) DeferMessage(ctx context.Context, messageID string, next time.Time, reason string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("agentmailbox: sqlite store is not initialized")
	}
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return fmt.Errorf("agentmailbox: generic outbox message id is required")
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE agent_mailbox_outbox SET
	attempts = attempts + 1,
	next_attempt_at = ?,
	last_error = ?
WHERE message_id = ? AND published_at IS NULL`,
		formatMailboxTime(next), strings.TrimSpace(reason), messageID)
	return err
}

var (
	_ MessageOutboxStore = (*SQLiteStore)(nil)
)
