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
	// ResolvedInteraction is evidence from the same turn and execution that
	// every previously observed child interaction has cleared. A generic
	// progress update, a missing task or a watchdog alarm is not a resolution.
	ResolvedInteraction bool          `json:"-"`
	WakeSeq             int64         `json:"-"`
	Finalize            bool          `json:"finalize"`
	Reason              string        `json:"reason,omitempty"`
	Pending             []string      `json:"pending_task_ids,omitempty"`
	MissingResults      []string      `json:"missing_result_task_ids,omitempty"`
	Attention           []string      `json:"attention_task_ids,omitempty"`
	PendingJobs         []RequiredJob `json:"-"`
	shellNotices        []agentmailbox.Message
	jobReports          []agentmailbox.Message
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
	return g.ready(ctx, parentSessionID, "", condition)
}

// ready is the turn-aware StepGate path used by ParentCoordinator.Snapshot.
// The public Ready method intentionally keeps its legacy, turnless contract
// for generic/batch callers; a direct child condition must not be evaluated
// against a previous origin turn or execution generation.
func (g *Gate) ready(ctx context.Context, parentSessionID, turnID string, condition WaitCondition) (WaitResult, error) {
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
	latest, err := g.latestForTurn(ctx, parentSessionID, turnID, normalized.TaskIDs, nil)
	if err != nil {
		return WaitResult{}, err
	}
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
	return g.decideWithJobs(ctx, parentSessionID, turnID, requiredTaskIDs, consumedSeq, nil)
}

func (g *Gate) decideWithJobs(ctx context.Context, parentSessionID, turnID string, requiredTaskIDs []string, consumedSeq int64, jobs []RequiredJob) (Decision, error) {
	if g == nil || g.Mailbox == nil {
		return Decision{}, ErrMailboxNotConfigured
	}
	required := normalizeTaskIDs(requiredTaskIDs)
	alerts := make(map[string]agentmailbox.Message)
	latest, err := g.latestForTurn(ctx, parentSessionID, turnID, required, alerts)
	if err != nil {
		return Decision{}, err
	}
	var waits jobWaits
	if len(jobs) > 0 {
		required = waits.evaluate(parentSessionID, turnID, required, jobs, latest, consumedSeq, g.now())
	}
	terminal := terminalMessages(latest, required)
	attention := attentionMessages(latest, required)
	decision := DecideTurn(TurnInput{
		RequiredTaskIDs: required,
		Terminal:        terminal,
		Attention:       attention,
		ConsumedSeq:     consumedSeq,
	})
	decision.ResolvedInteraction = len(decision.Attention) == 0 && interactionsCleared(turnID, alerts, latest)
	waits.annotate(&decision, consumedSeq)
	if decision.Finalize {
		for _, job := range jobs {
			if report := latest[job.ID]; report.Kind == agentmailbox.KindTerminal && isJobReport(report) {
				decision.jobReports = append(decision.jobReports, report)
			}
		}
	}
	return decision, nil
}

func interactionsCleared(turn string, alerts, latest map[string]agentmailbox.Message) bool {
	if turn == "" || len(alerts) == 0 {
		return false
	}
	for task, alert := range alerts {
		report := latest[task]
		if (alert.ErrorClass != "approval_required" && alert.ErrorClass != "input_required") ||
			alert.OriginTurnID != turn || report.OriginTurnID != turn ||
			report.ExecutionGeneration != alert.ExecutionGeneration || report.Seq <= alert.Seq {
			return false
		}
		if report.Kind != agentmailbox.KindTerminal &&
			(report.Kind != agentmailbox.KindProgress || alert.ResultRef == "" || report.ResultRef != alert.ResultRef) {
			return false
		}
	}
	return true
}

// latestForTurn snapshots the expected identities once. Reduce each page
// before fetching older history so that a noisy task cannot hide another
// task's terminal or force the gate to retain every result body.
func (g *Gate) latestForTurn(ctx context.Context, parent, turn string, tasks []string, alerts map[string]agentmailbox.Message) (map[string]agentmailbox.Message, error) {
	if len(tasks) == 0 {
		return nil, nil
	}
	turn = strings.TrimSpace(turn)
	expected := make(map[string]int64, len(tasks))
	for _, task := range tasks {
		expected[task] = 0
	}
	if resolver, ok := g.Mailbox.(agentmailbox.DirectExecutionBindingStore); ok && turn != "" {
		keys, err := resolver.ListDirectRequiredExecutions(ctx, parent, turn)
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			if generation, wanted := expected[key.TaskID]; wanted && key.ExecutionGeneration > generation {
				expected[key.TaskID] = key.ExecutionGeneration
			}
		}
	}
	latest := make(map[string]agentmailbox.Message, len(tasks))
	consume := func(msg agentmailbox.Message) bool {
		gen, wanted := expected[msg.TaskID]
		if !wanted || (turn != "" && msg.OriginTurnID != "" && msg.OriginTurnID != turn) {
			return true
		}
		// Bound direct children require both fields, even in generation one.
		if gen > 0 && (msg.OriginTurnID != turn || msg.ExecutionGeneration != gen) {
			return true
		}
		if alerts != nil && msg.Kind == agentmailbox.KindAttention {
			keepLatest(alerts, msg)
		}
		keepLatest(latest, msg)
		return true
	}
	if reader, ok := g.Mailbox.(agentmailbox.TaskMessagePager); ok {
		if err := agentmailbox.VisitTaskMessages(ctx, reader, parent, tasks, consume); err != nil {
			return nil, err
		}
	} else {
		messages, err := g.readAll(ctx, parent)
		if err != nil {
			return nil, err
		}
		for _, msg := range messages {
			consume(msg)
		}
	}
	return latest, nil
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
		if existing, ok := terminalByTask[msg.TaskID]; !ok || newerExecutionMessage(existing, msg) {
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
	for _, taskID := range required {
		msg, ok := terminalByTask[taskID]
		if !ok {
			pending = append(pending, taskID)
			continue
		}
		if msg.Seq > input.ConsumedSeq && !consumedIDs[msg.MessageID] {
			missing = append(missing, taskID)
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
	if len(missing) > 0 && len(attention) == 0 {
		decision.WakeSeq = input.ConsumedSeq + 1
	}
	switch {
	case len(attention) > 0:
		decision.Reason = "attention_required"
	case len(pending) > 0:
		decision.Reason = "pending_children"
	case len(missing) > 0:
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

// Pages are scanned newest first. Within a generation a terminal wins over
// any later non-terminal update, and ties are broken by sequence.
func keepLatest(latest map[string]agentmailbox.Message, msg agentmailbox.Message) {
	old, ok := latest[msg.TaskID]
	if ok {
		gen, previous := agentmailbox.ExecutionGenerationOf(msg), agentmailbox.ExecutionGenerationOf(old)
		if gen < previous {
			return
		}
		if gen == previous {
			terminal, oldTerminal := msg.Kind == agentmailbox.KindTerminal, old.Kind == agentmailbox.KindTerminal
			if oldTerminal && !terminal || terminal == oldTerminal && msg.Seq <= old.Seq {
				return
			}
		}
	}
	latest[msg.TaskID] = msg
}

func newerExecutionMessage(existing, candidate agentmailbox.Message) bool {
	existingGeneration := agentmailbox.ExecutionGenerationOf(existing)
	candidateGeneration := agentmailbox.ExecutionGenerationOf(candidate)
	if candidateGeneration != existingGeneration {
		return candidateGeneration > existingGeneration
	}
	return candidate.Seq > existing.Seq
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
