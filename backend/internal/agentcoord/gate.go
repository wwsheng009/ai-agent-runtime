package agentcoord

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

const gatePageSize = 256

// ConsumedReader returns the durable mailbox cursor already committed to the
// parent context/history for one logical turn.
type ConsumedReader func(ctx context.Context, parentSessionID, turnID string) (int64, error)

// Decision is the pure TurnGate result.
type Decision struct {
	WakeSeq        int64    `json:"-"`
	Finalize       bool     `json:"finalize"`
	Reason         string   `json:"reason,omitempty"`
	Pending        []string `json:"pending_task_ids,omitempty"`
	MissingResults []string `json:"missing_result_task_ids,omitempty"`
	Attention      []string `json:"attention_task_ids,omitempty"`
}

// TurnInput is the snapshot used by the pure turn-finalization decision.
type TurnInput struct {
	RequiredTaskIDs    []string               `json:"required_task_ids,omitempty"`
	Terminal           []agentmailbox.Message `json:"terminal,omitempty"`
	Attention          []agentmailbox.Message `json:"attention,omitempty"`
	ConsumedSeq        int64                  `json:"consumed_seq,omitempty"`
	ConsumedMessageIDs []string               `json:"consumed_message_ids,omitempty"`
}

// Ready evaluates one StepGate condition against the mailbox.
func (g *Gate) Ready(ctx context.Context, parentSessionID string, condition WaitCondition) (WaitResult, error) {
	if g == nil || g.Mailbox == nil {
		return WaitResult{}, ErrMailboxNotConfigured
	}
	normalized, err := condition.Normalize()
	if err != nil {
		return WaitResult{}, err
	}
	if len(normalized.TaskIDs) == 0 {
		return WaitResult{Satisfied: true, Reason: "satisfied"}, nil
	}
	messages, err := g.readTaskMessages(ctx, parentSessionID, normalized.TaskIDs)
	if err != nil {
		return WaitResult{}, err
	}
	latest := latestMessagesByTask(messages, normalized.TaskIDs)
	terminalCount := 0
	attention := make([]agentmailbox.Message, 0)
	pending := make([]string, 0)
	for _, taskID := range normalized.TaskIDs {
		msg, ok := latest[taskID]
		if !ok {
			pending = append(pending, taskID)
			continue
		}
		switch msg.Kind {
		case agentmailbox.KindTerminal:
			terminalCount++
		case agentmailbox.KindAttention:
			attention = append(attention, msg)
			pending = append(pending, taskID)
		default:
			pending = append(pending, taskID)
		}
	}
	satisfied := false
	switch normalized.Mode {
	case WaitAny:
		satisfied = terminalCount > 0
	case WaitAll:
		satisfied = terminalCount == len(normalized.TaskIDs)
	case WaitQuorum:
		satisfied = terminalCount >= normalized.Quorum
	}
	now := g.now()
	timedOut := !satisfied && !normalized.Deadline.IsZero() && !now.Before(normalized.Deadline)
	terminal := terminalMessages(latest, normalized.TaskIDs)
	sortMessages(terminal)
	sortMessages(attention)
	reason := "pending"
	switch {
	case satisfied:
		reason = "satisfied"
	case timedOut:
		reason = "timed_out"
	case len(attention) > 0:
		reason = "attention_required"
	}
	return WaitResult{
		Satisfied: satisfied,
		TimedOut:  timedOut,
		Messages:  terminal,
		Attention: attention,
		Pending:   pending,
		Reason:    reason,
	}, nil
}

// Decide evaluates turn finalization for one logical parent turn. The caller
// supplies the current dispatch cohort and the already-consumed mailbox seq.
func (g *Gate) Decide(ctx context.Context, parentSessionID string, requiredTaskIDs []string, consumedSeq int64) (Decision, error) {
	return g.decide(ctx, parentSessionID, "", requiredTaskIDs, consumedSeq)
}

func (g *Gate) decide(ctx context.Context, parentSessionID, turnID string, requiredTaskIDs []string, consumedSeq int64) (Decision, error) {
	if g == nil || g.Mailbox == nil {
		return Decision{}, ErrMailboxNotConfigured
	}
	required := normalizeTaskIDs(requiredTaskIDs)
	messages, err := g.readTaskMessages(ctx, parentSessionID, required)
	if err != nil {
		return Decision{}, err
	}
	if turnID != "" {
		current := messages[:0]
		for _, message := range messages {
			if message.OriginTurnID == "" || message.OriginTurnID == turnID {
				current = append(current, message)
			}
		}
		messages = current
	}
	latest := latestMessagesByTask(messages, required)
	terminal := terminalMessages(latest, required)
	attention := attentionMessages(latest, required)
	return DecideTurn(TurnInput{
		RequiredTaskIDs: required,
		Terminal:        terminal,
		Attention:       attention,
		ConsumedSeq:     consumedSeq,
	}), nil
}

// DecideTurn is the pure finalization rule. A terminal message that arrived
// after the parent's consumed cursor is still unconsumed, even when the task id
// was seen before.
func DecideTurn(input TurnInput) Decision {
	required := normalizeTaskIDs(input.RequiredTaskIDs)
	requiredSet := make(map[string]bool, len(required))
	for _, taskID := range required {
		requiredSet[taskID] = true
	}
	terminalByTask := make(map[string]agentmailbox.Message, len(input.Terminal))
	for _, msg := range input.Terminal {
		if msg.Kind != agentmailbox.KindTerminal || !requiredSet[msg.TaskID] {
			continue
		}
		if existing, ok := terminalByTask[msg.TaskID]; !ok || msg.Seq > existing.Seq {
			terminalByTask[msg.TaskID] = msg
		}
	}
	consumedIDs := make(map[string]bool, len(input.ConsumedMessageIDs))
	for _, id := range input.ConsumedMessageIDs {
		if id = trimTaskID(id); id != "" {
			consumedIDs[id] = true
		}
	}
	pending := make([]string, 0)
	missing := make([]string, 0)
	var wakeSeq int64
	for _, taskID := range required {
		msg, ok := terminalByTask[taskID]
		if !ok {
			pending = append(pending, taskID)
			continue
		}
		if msg.Seq > input.ConsumedSeq && !consumedIDs[msg.MessageID] {
			missing = append(missing, taskID)
			wakeSeq = max(wakeSeq, msg.Seq)
		}
	}
	attention := make([]string, 0)
	for _, msg := range input.Attention {
		if msg.Kind != agentmailbox.KindAttention || !requiredSet[msg.TaskID] {
			continue
		}
		if _, terminal := terminalByTask[msg.TaskID]; terminal {
			continue
		}
		attention = append(attention, msg.TaskID)
	}
	attention = normalizeTaskIDs(attention)
	decision := Decision{Pending: pending, MissingResults: missing, Attention: attention}
	switch {
	case len(attention) > 0:
		decision.Reason = "attention_required"
	case len(pending) > 0:
		decision.WakeSeq = wakeSeq
		decision.Reason = "pending_children"
	case len(missing) > 0:
		decision.WakeSeq = wakeSeq
		decision.Reason = "unconsumed_results"
	default:
		decision.Finalize = true
		decision.Reason = "finalized"
	}
	return decision
}

func (g *Gate) readAll(ctx context.Context, parentSessionID string) ([]agentmailbox.Message, error) {
	parentSessionID = trimTaskID(parentSessionID)
	if parentSessionID == "" {
		return nil, nil
	}
	maxMessages := g.maxMessages()
	out := make([]agentmailbox.Message, 0)
	var afterSeq int64
	for {
		page, err := g.Mailbox.ReadAfter(ctx, parentSessionID, agentmailbox.ConsumerGate, afterSeq, gatePageSize)
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}
		for _, msg := range page {
			if msg.Seq <= afterSeq {
				return nil, fmt.Errorf("%w: seq=%d after=%d", ErrHistoryTooLarge, msg.Seq, afterSeq)
			}
		}
		out = append(out, page...)
		if len(out) > maxMessages {
			return nil, fmt.Errorf("%w: read=%d max=%d", ErrHistoryTooLarge, len(out), maxMessages)
		}
		afterSeq = page[len(page)-1].Seq
		if len(page) < gatePageSize {
			break
		}
	}
	return out, nil
}

// readTaskMessages prefers the task-scoped store port. The turn gate only needs
// the latest message for the required task ids, so scanning every unrelated
// row in a long-lived parent session is both unnecessary and a failure mode:
// unrelated history could exceed MaxMessages and block finalization forever.
func (g *Gate) readTaskMessages(ctx context.Context, parentSessionID string, taskIDs []string) ([]agentmailbox.Message, error) {
	taskIDs = normalizeTaskIDs(taskIDs)
	if len(taskIDs) == 0 {
		return nil, nil
	}
	if reader, ok := g.Mailbox.(agentmailbox.TaskMessageReader); ok && reader != nil {
		messages, err := reader.ReadTaskMessages(ctx, parentSessionID, taskIDs, g.maxMessages())
		if err != nil {
			return nil, err
		}
		if len(messages) > g.maxMessages() {
			return nil, fmt.Errorf("%w: read=%d max=%d", ErrHistoryTooLarge, len(messages), g.maxMessages())
		}
		return messages, nil
	}
	return g.readAll(ctx, parentSessionID)
}

func latestMessagesByTask(messages []agentmailbox.Message, taskIDs []string) map[string]agentmailbox.Message {
	wanted := make(map[string]bool, len(taskIDs))
	for _, taskID := range taskIDs {
		wanted[taskID] = true
	}
	latest := make(map[string]agentmailbox.Message, len(taskIDs))
	for _, msg := range messages {
		if !wanted[msg.TaskID] {
			continue
		}
		existing, ok := latest[msg.TaskID]
		if !ok {
			latest[msg.TaskID] = msg
			continue
		}
		if existing.Kind == agentmailbox.KindTerminal && msg.Kind != agentmailbox.KindTerminal {
			continue
		}
		if msg.Kind == agentmailbox.KindTerminal || msg.Seq > existing.Seq {
			latest[msg.TaskID] = msg
		}
	}
	return latest
}

func terminalMessages(latest map[string]agentmailbox.Message, taskIDs []string) []agentmailbox.Message {
	out := make([]agentmailbox.Message, 0, len(taskIDs))
	for _, taskID := range taskIDs {
		if msg, ok := latest[taskID]; ok && msg.Kind == agentmailbox.KindTerminal {
			out = append(out, msg)
		}
	}
	return out
}

func attentionMessages(latest map[string]agentmailbox.Message, taskIDs []string) []agentmailbox.Message {
	out := make([]agentmailbox.Message, 0, len(taskIDs))
	for _, taskID := range taskIDs {
		if msg, ok := latest[taskID]; ok && msg.Kind == agentmailbox.KindAttention {
			out = append(out, msg)
		}
	}
	return out
}

func sortMessages(messages []agentmailbox.Message) {
	sort.Slice(messages, func(i, j int) bool { return messages[i].Seq < messages[j].Seq })
}

func trimTaskID(value string) string {
	return strings.TrimSpace(value)
}
