package agentmailbox

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

var (
	ErrOutboxMessageNotFound = errors.New("agentmailbox: outbox message not found")
	ErrOutboxMessageConflict = errors.New("agentmailbox: outbox message id already exists with different content")
)

// PendingMessage is one unpublished mailbox message plus its retry state.
type PendingMessage struct {
	// ExternalID is the execution-ledger outbox key. Empty means the mailbox
	// MessageID is also the outbox key (the memory implementation).
	ExternalID string  `json:"external_id,omitempty"`
	Message    Message `json:"message"`
	Attempts   int     `json:"attempts"`
}

// Outbox is the execution-ledger side of reliable delivery. Implementations
// write pending rows in the same transaction as a child terminal transition.
type Outbox interface {
	ListPending(ctx context.Context, now time.Time, limit int) ([]PendingMessage, error)
	MarkPublished(ctx context.Context, messageID string, now time.Time) error
	Defer(ctx context.Context, messageID string, next time.Time, reason string) error
}

// RequeueableOutbox is the recovery surface for a row that was marked
// published before the caller proved delivery. Requeue restores the original
// immutable snapshot by its existing external id; it never creates a new
// terminal candidate.
type RequeueableOutbox interface {
	Requeue(ctx context.Context, messageID string, now time.Time) error
}

type memoryOutboxRow struct {
	message   Message
	attempts  int
	next      time.Time
	reason    string
	published bool
}

// MemoryOutbox is a concurrency-safe Outbox for tests and hosted assembly.
type MemoryOutbox struct {
	mu   sync.Mutex
	rows map[string]*memoryOutboxRow
}

var _ Outbox = (*MemoryOutbox)(nil)

func NewMemoryOutbox() *MemoryOutbox {
	return &MemoryOutbox{rows: make(map[string]*memoryOutboxRow)}
}

func (o *MemoryOutbox) Add(ctx context.Context, msg Message) (Message, bool, error) {
	if err := contextErr(ctx); err != nil {
		return Message{}, false, err
	}
	normalized, err := msg.Normalize()
	if err != nil {
		return Message{}, false, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if existing, ok := o.rows[normalized.MessageID]; ok {
		if !SameMessagePayload(existing.message, normalized) {
			return Message{}, false, ErrOutboxMessageConflict
		}
		return existing.message, false, nil
	}
	o.rows[normalized.MessageID] = &memoryOutboxRow{message: normalized}
	return normalized, true, nil
}

func (o *MemoryOutbox) ListPending(ctx context.Context, now time.Time, limit int) ([]PendingMessage, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	limit = NormalizeReadLimit(limit)
	if now.IsZero() {
		now = time.Now().UTC()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]PendingMessage, 0)
	for _, row := range o.rows {
		if row.published || row.next.After(now) {
			continue
		}
		out = append(out, PendingMessage{Message: row.message, Attempts: row.attempts})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Message.Seq != out[j].Message.Seq {
			return out[i].Message.Seq < out[j].Message.Seq
		}
		return out[i].Message.MessageID < out[j].Message.MessageID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (o *MemoryOutbox) MarkPublished(ctx context.Context, messageID string, now time.Time) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	row, ok := o.rows[trimSpace(messageID)]
	if !ok {
		return fmt.Errorf("%w: %s", ErrOutboxMessageNotFound, messageID)
	}
	row.published = true
	row.next = time.Time{}
	row.reason = ""
	return nil
}

func (o *MemoryOutbox) Defer(ctx context.Context, messageID string, next time.Time, reason string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	row, ok := o.rows[trimSpace(messageID)]
	if !ok {
		return fmt.Errorf("%w: %s", ErrOutboxMessageNotFound, messageID)
	}
	if row.published {
		return nil
	}
	row.attempts++
	if !next.IsZero() {
		row.next = next.UTC()
	}
	row.reason = trimSpace(reason)
	return nil
}

func (o *MemoryOutbox) Requeue(ctx context.Context, messageID string, now time.Time) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	row, ok := o.rows[trimSpace(messageID)]
	if !ok {
		return fmt.Errorf("%w: %s", ErrOutboxMessageNotFound, messageID)
	}
	row.published = false
	row.attempts = 0
	row.next = now.UTC()
	row.reason = ""
	return nil
}

func (o *MemoryOutbox) Published(ctx context.Context, messageID string) (bool, error) {
	if err := contextErr(ctx); err != nil {
		return false, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	row, ok := o.rows[trimSpace(messageID)]
	if !ok {
		return false, fmt.Errorf("%w: %s", ErrOutboxMessageNotFound, messageID)
	}
	return row.published, nil
}

func (o *MemoryOutbox) Attempts(ctx context.Context, messageID string) (int, error) {
	if err := contextErr(ctx); err != nil {
		return 0, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	row, ok := o.rows[trimSpace(messageID)]
	if !ok {
		return 0, fmt.Errorf("%w: %s", ErrOutboxMessageNotFound, messageID)
	}
	return row.attempts, nil
}
