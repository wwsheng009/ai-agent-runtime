package agentmailbox

import (
	"context"
	"fmt"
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

// TaskMessageReader returns a single bounded window for the requested tasks.
// Decisions requiring complete history use TaskMessagePager.
type TaskMessageReader interface {
	ReadTaskMessages(ctx context.Context, parentSessionID string, taskIDs []string, limit int) ([]Message, error)
}

// TaskMessagePager walks older matching reports without offset drift. Pages
// are ascending by seq, selected strictly before beforeSeq (zero = newest).
type TaskMessagePager interface {
	ReadTaskMessagesBefore(ctx context.Context, parentSessionID string, taskIDs []string, beforeSeq int64, limit int) ([]Message, error)
}

// VisitTaskMessages scans newest first. Stop when visit returns false.
func VisitTaskMessages(ctx context.Context, reader TaskMessagePager, parent string, tasks []string, visit func(Message) bool) error {
	var before int64
	for {
		page, err := reader.ReadTaskMessagesBefore(ctx, parent, tasks, before, DefaultReadLimit)
		if err != nil {
			return err
		}
		for i := len(page) - 1; i >= 0; i-- {
			if page[i].Seq <= 0 || before > 0 && page[i].Seq >= before {
				return fmt.Errorf("agentmailbox: invalid task page seq=%d before=%d", page[i].Seq, before)
			}
			before = page[i].Seq
			if !visit(page[i]) {
				return nil
			}
		}
		if len(page) < DefaultReadLimit {
			return nil
		}
	}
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
