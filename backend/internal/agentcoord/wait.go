package agentcoord

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

// WaitMode selects how a StepGate is satisfied.
type WaitMode string

const (
	WaitAny    WaitMode = "any"
	WaitAll    WaitMode = "all"
	WaitQuorum WaitMode = "quorum"
)

// WaitScope separates current-step readiness from turn finalization.
type WaitScope string

const (
	WaitStep WaitScope = "step"
	WaitTurn WaitScope = "turn"
)

var (
	ErrInvalidWaitCondition = errors.New("agentcoord: invalid wait condition")
	ErrHistoryTooLarge      = errors.New("agentcoord: mailbox history exceeds gate bound")
	ErrMailboxNotConfigured = errors.New("agentcoord: mailbox reader is not configured")
)

// WaitCondition describes the inputs required before one step can run.
type WaitCondition struct {
	TaskIDs  []string  `json:"task_ids,omitempty"`
	Mode     WaitMode  `json:"mode"`
	Quorum   int       `json:"quorum,omitempty"`
	Deadline time.Time `json:"deadline,omitempty"`
	Scope    WaitScope `json:"scope,omitempty"`
}

// Normalize trims and validates one condition. Empty task sets are allowed and
// mean the step has no delegated dependencies.
func (c WaitCondition) Normalize() (WaitCondition, error) {
	c.Mode = WaitMode(strings.ToLower(strings.TrimSpace(string(c.Mode))))
	c.Scope = WaitScope(strings.ToLower(strings.TrimSpace(string(c.Scope))))
	if c.Mode == "" {
		c.Mode = WaitAny
	}
	if c.Scope == "" {
		c.Scope = WaitStep
	}
	c.TaskIDs = normalizeTaskIDs(c.TaskIDs)
	if !c.Deadline.IsZero() {
		c.Deadline = c.Deadline.UTC()
	}
	switch c.Mode {
	case WaitAny, WaitAll:
		c.Quorum = 0
	case WaitQuorum:
		if c.Quorum <= 0 || c.Quorum > len(c.TaskIDs) {
			return WaitCondition{}, fmt.Errorf("%w: quorum=%d tasks=%d", ErrInvalidWaitCondition, c.Quorum, len(c.TaskIDs))
		}
	default:
		return WaitCondition{}, fmt.Errorf("%w: mode=%q", ErrInvalidWaitCondition, c.Mode)
	}
	switch c.Scope {
	case WaitStep, WaitTurn:
	default:
		return WaitCondition{}, fmt.Errorf("%w: scope=%q", ErrInvalidWaitCondition, c.Scope)
	}
	return c, nil
}

// WaitResult is the data-plane answer consumed by the parent host. Internal
// lease and recovery fields are intentionally absent.
type WaitResult struct {
	Satisfied bool                   `json:"satisfied"`
	TimedOut  bool                   `json:"timed_out,omitempty"`
	Messages  []agentmailbox.Message `json:"messages,omitempty"`
	Attention []agentmailbox.Message `json:"attention,omitempty"`
	// Progress carries low-frequency running reports. It does not satisfy the
	// gate and is never a terminal/consumption proof.
	Progress []agentmailbox.Message `json:"progress,omitempty"`
	Pending  []string               `json:"pending_task_ids,omitempty"`
	Reason   string                 `json:"reason,omitempty"`
}

// MessageReader is the narrow mailbox read port used by gates.
type MessageReader interface {
	ReadAfter(ctx context.Context, parentSessionID, consumer string, afterSeq int64, limit int) ([]agentmailbox.Message, error)
}

// StepGate reports whether the current step's delegated inputs are ready.
type StepGate interface {
	Ready(ctx context.Context, parentSessionID string, condition WaitCondition) (WaitResult, error)
}

// TurnGate reports whether the logical parent turn may finalize.
type TurnGate interface {
	Decide(ctx context.Context, parentSessionID string, requiredTaskIDs []string, consumedSeq int64) (Decision, error)
}

// Gate implements StepGate and TurnGate over the mailbox.
type Gate struct {
	Mailbox     MessageReader
	Now         func() time.Time
	MaxMessages int
}

var (
	_ StepGate = (*Gate)(nil)
	_ TurnGate = (*Gate)(nil)
)

// NewGate creates a gate with the default clock and mailbox bound.
func NewGate(mailbox MessageReader) *Gate {
	return &Gate{Mailbox: mailbox, Now: time.Now, MaxMessages: 10000}
}

func (g *Gate) now() time.Time {
	if g != nil && g.Now != nil {
		return g.Now().UTC()
	}
	return time.Now().UTC()
}

func (g *Gate) maxMessages() int {
	if g != nil && g.MaxMessages > 0 {
		return g.MaxMessages
	}
	return 10000
}

func normalizeTaskIDs(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}
