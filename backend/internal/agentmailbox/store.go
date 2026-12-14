package agentmailbox

import (
	"context"
	"strings"
)

// Store is the durable mailbox port. Implementations must make Append
// idempotent by MessageID and must assign a per-parent-session monotonic Seq.
type Store interface {
	Append(ctx context.Context, msg Message) (Message, bool, error)
	ReadAfter(ctx context.Context, parentSessionID, consumer string, afterSeq int64, limit int) ([]Message, error)
	Ack(ctx context.Context, parentSessionID, consumer string, seq int64) error
	Cursor(ctx context.Context, parentSessionID, consumer string) (int64, error)
	HighWater(ctx context.Context, parentSessionID string) (int64, error)
}

// TaskMessageReader is the optional bounded read port used by the turn gate.
// It returns only messages for the requested task ids, so a long-lived parent
// session cannot fail finalization merely because unrelated history exceeded
// the global read bound.
type TaskMessageReader interface {
	ReadTaskMessages(ctx context.Context, parentSessionID string, taskIDs []string, limit int) ([]Message, error)
}

// NormalizeReadLimit applies the bounded read window used by stores and
// projections.
func NormalizeReadLimit(limit int) int {
	if limit <= 0 {
		return DefaultReadLimit
	}
	if limit > MaxReadLimit {
		return MaxReadLimit
	}
	return limit
}

func normalizeConsumer(consumer string) (string, error) {
	consumer = strings.TrimSpace(consumer)
	if consumer == "" {
		return "", ErrInvalidConsumer
	}
	return consumer, nil
}

func contextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

func trimSpace(value string) string {
	return strings.TrimSpace(value)
}
