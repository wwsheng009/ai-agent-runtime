package agentcoord

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

const maxParentMailboxPromptBytes = 32 * 1024

// ParentSnapshot is the only new-path view a parent host should expose to the
// model. It contains mailbox messages, StepGate readiness and TurnGate
// finalization. Legacy obligation and lease fields are intentionally absent.
type ParentSnapshot struct {
	Cursor          int64                  `json:"cursor"`
	RequiredTaskIDs []string               `json:"required_task_ids,omitempty"`
	Unread          []agentmailbox.Message `json:"unread,omitempty"`
	Wait            WaitResult             `json:"wait"`
	Decision        Decision               `json:"decision"`
}

// TaskResolver expands execution-ledger ids (for example a batch id) into the
// stable task ids carried by mailbox messages. It is owned by the host because
// task identity lives in the execution ledger, not in the mailbox.
type TaskResolver func(ctx context.Context, parentSessionID string, ledgerIDs []string) ([]string, error)

// RequiredTaskReader returns the stable task ids recorded for one logical
// parent turn. The host owns this lookup because the execution ledger records
// parent_turn_id; the mailbox never does.
type RequiredTaskReader func(ctx context.Context, parentSessionID, turnID string) ([]string, error)

// ParentCoordinator is the single parent-facing entry point for mailbox
// consumption. It replaces the legacy AgentWaitResult obligation ledger when
// coordinationMode=mailbox.
type ParentCoordinator struct {
	Mailbox     agentmailbox.Store
	Consumed    ConsumedReader
	TaskIDs     TaskResolver
	Required    RequiredTaskReader
	Now         func() time.Time
	MaxMessages int
}

func NewParentCoordinator(mailbox agentmailbox.Store) *ParentCoordinator {
	return &ParentCoordinator{Mailbox: mailbox, MaxMessages: 10000}
}

func (c *ParentCoordinator) Snapshot(ctx context.Context, parentSessionID, turnID string, requiredTaskIDs []string, condition WaitCondition) (ParentSnapshot, error) {
	if c == nil || c.Mailbox == nil {
		return ParentSnapshot{}, ErrMailboxNotConfigured
	}
	requiredTaskIDs, err := c.resolveTaskIDs(ctx, parentSessionID, requiredTaskIDs)
	if err != nil {
		return ParentSnapshot{}, err
	}
	resolvedConditionIDs, err := c.resolveTaskIDs(ctx, parentSessionID, condition.TaskIDs)
	if err != nil {
		return ParentSnapshot{}, err
	}
	condition.TaskIDs = resolvedConditionIDs
	cursor, err := c.Mailbox.Cursor(ctx, parentSessionID, agentmailbox.ConsumerParent)
	if err != nil {
		return ParentSnapshot{}, err
	}
	unread, err := c.Mailbox.ReadAfter(ctx, parentSessionID, agentmailbox.ConsumerParent, cursor, agentmailbox.DefaultReadLimit)
	if err != nil {
		return ParentSnapshot{}, err
	}
	gate := &Gate{Mailbox: c.Mailbox, Now: c.Now, MaxMessages: c.MaxMessages}
	wait, err := gate.ready(ctx, parentSessionID, turnID, condition)
	if err != nil {
		return ParentSnapshot{}, err
	}
	consumedSeq, err := c.consumed(ctx, parentSessionID, turnID)
	if err != nil {
		return ParentSnapshot{}, err
	}
	decision, err := gate.decide(ctx, parentSessionID, turnID, requiredTaskIDs, consumedSeq)
	if err != nil {
		return ParentSnapshot{}, err
	}
	return ParentSnapshot{
		Cursor: cursor, RequiredTaskIDs: requiredTaskIDs,
		Unread: unread, Wait: wait, Decision: decision,
	}, nil
}

func (c *ParentCoordinator) resolveTaskIDs(ctx context.Context, parentSessionID string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if c == nil || c.TaskIDs == nil {
		return ids, nil
	}
	return c.TaskIDs(ctx, parentSessionID, ids)
}

// TurnDecision evaluates finalization for one logical parent turn. It is the
// only turn-level gate the host should call before publishing a finalized
// parent turn.
func (c *ParentCoordinator) TurnDecision(ctx context.Context, parentSessionID, turnID string) (Decision, error) {
	if c == nil || c.Mailbox == nil {
		return Decision{}, ErrMailboxNotConfigured
	}
	required, err := c.requiredTaskIDs(ctx, parentSessionID, turnID)
	if err != nil {
		return Decision{}, err
	}
	if len(required) == 0 {
		return Decision{Finalize: true, Reason: "no_required_tasks"}, nil
	}
	consumedSeq, err := c.consumed(ctx, parentSessionID, turnID)
	if err != nil {
		return Decision{}, err
	}
	gate := &Gate{Mailbox: c.Mailbox, Now: c.Now, MaxMessages: c.MaxMessages}
	return gate.decide(ctx, parentSessionID, turnID, required, consumedSeq)
}

func (c *ParentCoordinator) requiredTaskIDs(ctx context.Context, parentSessionID, turnID string) ([]string, error) {
	if c == nil || c.Required == nil || turnID == "" {
		return nil, nil
	}
	ids, err := c.Required(ctx, parentSessionID, turnID)
	if err != nil {
		return nil, err
	}
	return normalizeTaskIDs(ids), nil
}

// ReadNew returns the next mailbox page for a parent. Reading does not advance
// any cursor; the caller acks only after the messages enter model context.
func (c *ParentCoordinator) ReadNew(ctx context.Context, parentSessionID string, afterSeq int64, limit int) (WaitResult, error) {
	if c == nil || c.Mailbox == nil {
		return WaitResult{}, ErrMailboxNotConfigured
	}
	messages, err := c.Mailbox.ReadAfter(ctx, parentSessionID, agentmailbox.ConsumerParent, afterSeq, limit)
	if err != nil {
		return WaitResult{}, err
	}
	return MailboxReadResult(messages), nil
}

// WaitNew blocks until at least one mailbox message appears after afterSeq, or
// the context deadline/cancellation ends the window. A timed-out window is not
// a child terminal state; callers must keep the turn open and retry or surface
// attention.
func (c *ParentCoordinator) WaitNew(ctx context.Context, parentSessionID string, afterSeq int64, limit int, poll time.Duration) (WaitResult, error) {
	if poll <= 0 {
		poll = 250 * time.Millisecond
	}
	for {
		result, err := c.ReadNew(ctx, parentSessionID, afterSeq, limit)
		if err != nil {
			return WaitResult{}, err
		}
		if len(result.Messages) > 0 || len(result.Attention) > 0 || len(result.Progress) > 0 {
			return result, nil
		}
		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return WaitResult{TimedOut: true, Reason: "timed_out"}, nil
		case <-timer.C:
		}
	}
}

// MailboxReadResult projects one immutable mailbox page into the data-plane
// contract. It deliberately carries no lease, attempt, epoch or batch fields.
func MailboxReadResult(messages []agentmailbox.Message) WaitResult {
	result := WaitResult{}
	for _, msg := range messages {
		switch msg.Kind {
		case agentmailbox.KindTerminal:
			result.Satisfied = true
			result.Messages = append(result.Messages, msg)
		case agentmailbox.KindAttention:
			result.Attention = append(result.Attention, msg)
		case agentmailbox.KindProgress:
			result.Progress = append(result.Progress, msg)
		}
	}
	sortMessages(result.Messages)
	sortMessages(result.Attention)
	sortMessages(result.Progress)
	switch {
	case len(result.Attention) > 0:
		result.Reason = "attention_required"
	case len(result.Messages) > 0:
		result.Reason = "satisfied"
	case len(result.Progress) > 0:
		result.Reason = "progress"
	default:
		result.Reason = "pending"
	}
	return result
}

func (c *ParentCoordinator) Ack(ctx context.Context, parentSessionID string, seq int64) error {
	if c == nil || c.Mailbox == nil {
		return ErrMailboxNotConfigured
	}
	if seq < 0 {
		return fmt.Errorf("agentcoord: ack seq must be non-negative")
	}
	return c.Mailbox.Ack(ctx, parentSessionID, agentmailbox.ConsumerParent, seq)
}

// Cursor returns the durable parent consumer cursor.
func (c *ParentCoordinator) Cursor(ctx context.Context, parentSessionID string) (int64, error) {
	if c == nil || c.Mailbox == nil {
		return 0, ErrMailboxNotConfigured
	}
	return c.Mailbox.Cursor(ctx, parentSessionID, agentmailbox.ConsumerParent)
}

func (c *ParentCoordinator) consumed(ctx context.Context, parentSessionID, turnID string) (int64, error) {
	if c.Consumed != nil {
		return c.Consumed(ctx, parentSessionID, turnID)
	}
	return c.Mailbox.Cursor(ctx, parentSessionID, agentmailbox.ConsumerParent)
}

// LastUnreadSeq returns the durable cursor to acknowledge after the rendered
// unread window has actually been submitted to the parent model. It is zero
// when the snapshot has no unread message.
func (s ParentSnapshot) LastUnreadSeq() int64 {
	var last int64
	for _, message := range s.Unread {
		if message.Seq > last {
			last = message.Seq
		}
	}
	return last
}

// RenderPrompt renders the model-visible mailbox view. Only immutable child
// reports and attention items are exposed: lease, epoch, attempt, batch ids and
// delivery receipts stay in the control plane.
func (s ParentSnapshot) RenderPrompt() string {
	text, _ := s.RenderWindow()
	return text
}

func (s ParentSnapshot) RenderWindow() (string, int64) {
	return s.renderWindow(nil)
}

func (s ParentSnapshot) renderWindow(delivered func(agentmailbox.Message) bool) (string, int64) {
	var b strings.Builder
	var rendered int64
	if len(s.Unread) > 0 {
		for _, message := range s.Unread {
			if b.Len() >= maxParentMailboxPromptBytes {
				b.WriteString("[mailbox prompt truncated; call subagent_wait for the remaining reports]\n")
				return strings.TrimSpace(b.String()), rendered
			}
			rendered = message.Seq
			if delivered != nil && delivered(message) {
				continue
			}
			if b.Len() == 0 {
				b.WriteString("[Child mailbox]\n")
			}
			b.WriteString("- task=")
			b.WriteString(strings.TrimSpace(message.TaskID))
			if child := strings.TrimSpace(message.ChildID); child != "" {
				b.WriteString(" child=")
				b.WriteString(child)
			}
			b.WriteString(" kind=")
			b.WriteString(string(message.Kind))
			b.WriteString(" status=")
			b.WriteString(string(message.Status))
			if summary := truncateMailboxText(message.Summary, 600); summary != "" {
				b.WriteString(" summary=")
				b.WriteString(summary)
			}
			if ref := strings.TrimSpace(message.ResultRef); ref != "" {
				b.WriteString(" result_ref=")
				b.WriteString(ref)
			}
			body, clipped := mailboxResultPreview(message)
			if body != "" {
				b.WriteString("\n  result: ")
				b.WriteString(body)
			}
			if message.Partial || clipped {
				b.WriteString(" partial=true")
				if message.ResultRef == "background_job:"+message.TaskID {
					b.WriteString(" (page with job_output job_id=")
					b.WriteString(message.TaskID)
					b.WriteString(" offset=0; follow next_offset)")
				}
			}
			if message.ErrorClass != "" {
				b.WriteString(" error_class=")
				b.WriteString(message.ErrorClass)
			}
			b.WriteString("\n")
		}
	}
	if len(s.Wait.Pending) > 0 {
		if b.Len() >= maxParentMailboxPromptBytes {
			b.WriteString("[mailbox prompt truncated; call subagent_wait for the remaining reports]\n")
			return strings.TrimSpace(b.String()), rendered
		}
		b.WriteString("[Wait]\npending_task_ids=")
		b.WriteString(strings.Join(s.Wait.Pending, ","))
		if s.Wait.TimedOut {
			b.WriteString(" timed_out=true")
		}
		b.WriteString("\n")
	}
	if len(s.Wait.Attention) > 0 || len(s.Decision.Attention) > 0 {
		if b.Len() >= maxParentMailboxPromptBytes {
			b.WriteString("[mailbox prompt truncated; call subagent_wait for the remaining reports]\n")
			return strings.TrimSpace(b.String()), rendered
		}
		b.WriteString("[Attention]\n")
		for _, message := range s.Wait.Attention {
			b.WriteString("- task=")
			b.WriteString(strings.TrimSpace(message.TaskID))
			if summary := truncateMailboxText(message.Summary, 600); summary != "" {
				b.WriteString(" summary=")
				b.WriteString(summary)
			}
			b.WriteString("\n")
		}
		for _, taskID := range s.Decision.Attention {
			b.WriteString("- task=")
			b.WriteString(strings.TrimSpace(taskID))
			b.WriteString("\n")
		}
	}
	return strings.TrimSpace(b.String()), rendered
}

func (c *ParentCoordinator) UnreadPrompt(ctx context.Context, sessionID string) (string, int64, error) {
	cursor, err := c.Cursor(ctx, sessionID)
	if err != nil {
		return "", 0, err
	}
	return c.UnreadPromptAfter(ctx, sessionID, cursor)
}

// UnreadPromptAfter renders unread mailbox messages strictly after afterSeq.
// Hosts use a pending delivery cursor here so a mailbox page already returned
// by subagent_wait is not injected a second time before its deferred ack is
// committed.
func (c *ParentCoordinator) UnreadPromptAfter(ctx context.Context, sessionID string, afterSeq int64) (string, int64, error) {
	return c.UnreadPromptForDelivery(ctx, sessionID, afterSeq, nil)
}

func (c *ParentCoordinator) UnreadPromptForDelivery(ctx context.Context, sessionID string, afterSeq int64, delivered func(agentmailbox.Message) bool) (string, int64, error) {
	if c == nil || c.Mailbox == nil {
		return "", 0, ErrMailboxNotConfigured
	}
	if afterSeq < 0 {
		return "", 0, fmt.Errorf("agentcoord: unread cursor must be non-negative")
	}
	messages, err := c.Mailbox.ReadAfter(ctx, sessionID, agentmailbox.ConsumerParent, afterSeq, agentmailbox.DefaultReadLimit)
	if err != nil {
		return "", 0, err
	}
	text, seq := (ParentSnapshot{Unread: messages}).renderWindow(delivered)
	return text, seq, nil
}

func mailboxResultPreview(message agentmailbox.Message) (string, bool) {
	const limit = 2000
	if message.ResultRef != "background_job:"+message.TaskID {
		return truncateMailboxText(message.ResultBody, limit), false
	}
	// Keep the terminal verdict even when the durable tail itself exceeds
	// the prompt window. A shorter preview doesn't mutate the stored report.
	text := strings.Join(strings.Fields(message.ResultBody), " ")
	runes := []rune(text)
	if len(runes) > limit {
		return "…" + string(runes[len(runes)-limit+1:]), true
	}
	return text, false
}

func truncateMailboxText(value string, limit int) string {
	value = strings.Join(strings.Fields(value), " ")
	if limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "…"
}
