package chat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// P0-3b trigger_turn 消费闭环（docs/plan/
// supervision-parent-child-control-optimization-plan-20260917.md §3.3 改动 2）。
//
// 子会话 run 结束时 drain 自己的 mailbox：把 trigger_turn=true 且尚未消费的
// 指令按投递顺序接纳，经 durable admission receipt 提交新 turn。
// 带派发身份的工作分别执行，不把多个 generation 合成一份终态报告。
// 消费标记写在 session events（agent.trigger_turn.consumed）里，drain 前先读
// 事件恢复高水位，已确认消费的消息不重复触发。admission 与消费标记不是
// 跨存储事务；标记落库前的进程崩溃仍可能重放，不能宣称 exactly-once。
const (
	// EventTriggerTurnConsumed 记录一次 drain 已消费的 trigger_turn 消息；
	// 它同时是幂等账本的持久化标记，父侧 subagent_events 可见。
	EventTriggerTurnConsumed = "agent.trigger_turn.consumed"
	// EventTriggerTurnDropped 记录被限流/环保护拒绝的 drain，指令留在
	// mailbox（不静默丢弃），由父侧 digest 提示。
	EventTriggerTurnDropped = "agent.trigger_turn.dropped"
	// EventMailboxDelivery 是单发指令投递审计事件（P0-3a 改动 4），写在
	// 发起方会话事件流里，供 team_mailbox / /debug 观察。
	EventMailboxDelivery = "mailbox_delivery"

	// TriggerTurnDrainMinInterval 是同一 child 自动触发 turn 的间隔下限
	// （方案建议 30s，§7.1 风险 2/9）。
	TriggerTurnDrainMinInterval = 30 * time.Second
	// TriggerTurnDrainMaxConsecutive 是同一 child 连续自动触发 turn 的上限；
	// 超限降级为 mailbox 留痕 + dropped 事件（防父子互触发成环）。
	TriggerTurnDrainMaxConsecutive = 3

	triggerTurnMailboxScanLimit        = 200
	triggerTurnConsumedEventScanLimit  = 1000
	triggerTurnPromptPerMessageRuneCap = 4000
)

// MailboxMessageRequestsTriggerTurn reports whether a mailbox message carries
// the trigger_turn=true flag written by a busy subagent_followup /
// subagent_input(interrupt=false) delivery.
func MailboxMessageRequestsTriggerTurn(message team.MailMessage) bool {
	if message.Metadata == nil {
		return false
	}
	value, ok := message.Metadata["trigger_turn"]
	if !ok {
		return false
	}
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return strings.EqualFold(strings.TrimSpace(typed), "true")
	default:
		return false
	}
}

func mailboxMessageIsInitialDispatch(message team.MailMessage) bool {
	if message.Metadata == nil {
		return false
	}
	switch value := message.Metadata["initial_dispatch"].(type) {
	case bool:
		return value
	case string:
		return strings.EqualFold(strings.TrimSpace(value), "true")
	default:
		return false
	}
}

// mailboxMessageIsExplicitDispatch reports whether a trigger_turn mailbox row
// belongs to an explicit work dispatch rather than an optional automatic
// follow-up. Initial spawn work carries initial_dispatch; follow-up/input work
// bound to a required task carries both the sender turn identity and the
// durable execution generation assigned by BindAgentMailboxDispatch.
func mailboxMessageIsExplicitDispatch(message team.MailMessage) bool {
	if mailboxMessageIsInitialDispatch(message) {
		return true
	}
	return agentcontrol.MetadataString(message.Metadata, "origin_turn_id") != "" &&
		payloadInt64Value(message.Metadata["execution_generation"]) > 0
}

// HasPendingExplicitMailboxDispatch is a read-only recipient-inbox probe used
// by host recovery to decide whether a child actor needs to be materialized.
// It covers initial spawn dispatches and bound follow-up/input dispatches. It
// does not acknowledge, consume, or run the message; the SessionActor stays the
// sole admission owner.
func HasPendingExplicitMailboxDispatch(ctx context.Context, sessionID string, stateStore RuntimeStateStore, eventStore EventStore) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sessionID = NormalizeSessionID(sessionID)
	if sessionID == "" {
		return false, nil
	}
	probe := &SessionActor{id: sessionID, stateStore: stateStore, eventStore: eventStore}
	consumedSeq, consumedIDs, err := probe.triggerTurnConsumedLedger(ctx)
	if err != nil {
		return false, err
	}
	after := consumedSeq
	for {
		messages, supported, err := probe.listTriggerTurnMailboxMessages(ctx, after)
		if err != nil || !supported {
			return false, err
		}
		for _, message := range selectTriggerTurnMessages(messages, consumedIDs, consumedSeq) {
			if mailboxMessageIsExplicitDispatch(message) {
				return true, nil
			}
		}
		next := after
		for _, message := range messages {
			if seq := mailboxPresentationSequence(message); seq > next {
				next = seq
			}
		}
		if len(messages) == 0 || next <= after {
			break
		}
		after = next
	}
	// Interrupt instructions are signals, not trigger_turn rows, and keep
	// their own consumed ledger. They are explicit work too: waking the
	// recipient converts the signal into a trigger_turn follow-up carrying the
	// same dispatch identity.
	signalConsumedSeq, _, err := probe.instructionConsumedLedger(ctx, EventAgentSignalConsumed)
	if err != nil {
		return false, err
	}
	after = signalConsumedSeq
	for {
		messages, supported, err := probe.listTriggerTurnMailboxMessages(ctx, after)
		if err != nil || !supported {
			return false, nil
		}
		for _, message := range messages {
			seq := mailboxPresentationSequence(message)
			if seq <= signalConsumedSeq {
				continue
			}
			if mailboxMessageIsExplicitInterrupt(message) {
				return true, nil
			}
		}
		next := after
		for _, message := range messages {
			if seq := mailboxPresentationSequence(message); seq > next {
				next = seq
			}
		}
		if len(messages) == 0 || next <= after {
			return false, nil
		}
		after = next
	}
}

func mailboxMessageIsExplicitInterrupt(message team.MailMessage) bool {
	if mailboxSignal(message) != toolbroker.AgentMailboxSignalInterrupt || strings.TrimSpace(message.Body) == "" {
		return false
	}
	return agentcontrol.MetadataString(message.Metadata, "origin_turn_id") != "" &&
		payloadInt64Value(message.Metadata["execution_generation"]) > 0
}

// HasPendingInitialMailboxDispatch is kept for callers of the earlier,
// narrower probe. Explicit follow-up/input recovery should use
// HasPendingExplicitMailboxDispatch.
func HasPendingInitialMailboxDispatch(ctx context.Context, sessionID string, stateStore RuntimeStateStore, eventStore EventStore) (bool, error) {
	return HasPendingExplicitMailboxDispatch(ctx, sessionID, stateStore, eventStore)
}

func mailboxPresentationSequence(message team.MailMessage) int64 {
	if message.SessionMailboxSeq > 0 {
		return message.SessionMailboxSeq
	}
	return message.Seq
}

// eventsBeforeLister is the bounded recent-events reader implemented by
// SQLiteRuntimeStore. The drain uses it to recover the most recent consumed
// markers without replaying a whole session event log.
type eventsBeforeLister interface {
	ListEventsBefore(ctx context.Context, sessionID string, beforeSeq int64, limit int) ([]runtimeevents.Event, error)
}

// drainTriggerTurnMailbox consumes pending trigger_turn mailbox messages for
// this session at most once per run end. It is best-effort: any failure leaves
// the messages unconsumed so the next run end (or resume) retries.
func (a *SessionActor) drainTriggerTurnMailbox() error {
	if a == nil {
		return nil
	}
	if !a.triggerTurnDrainInFlight.CompareAndSwap(false, true) {
		return nil
	}
	admitted := false
	defer func() {
		a.triggerTurnDrainInFlight.Store(false)
		if admitted {
			// A very fast run may finish before this drain releases its slot.
			// One coalesced notification after release prevents a lost wake,
			// without polling an empty/busy inbox.
			a.wakeInstructions()
		}
	}()
	if a.IsStopped() || a.closeRequested.Load() {
		return nil
	}
	// A successor run already owns the session: leave the messages for its run
	// end instead of racing it with a second turn.
	if state, ok := a.StateSummary(); ok && state.Busy() {
		return nil
	}
	ctx := context.Background()
	session, err := a.loadSession(ctx)
	if err != nil {
		return err
	}
	if session.State == StateClosed {
		// Waking an inbox is not permission to revive a closed session. The
		// recipient rejects queued work with its original dispatch identity.
		if err := a.rejectQueuedMailboxDispatches(ctx); err == nil {
			a.StopAsync()
		} else {
			return err
		}
		return nil
	}
	consumedSeq, consumedIDs, err := a.triggerTurnConsumedLedger(ctx)
	if err != nil {
		return err
	}
	var pending []team.MailMessage
	for after := consumedSeq; ; {
		messages, supported, listErr := a.listTriggerTurnMailboxMessages(ctx, after)
		if listErr != nil {
			return listErr
		}
		if !supported {
			return nil
		}
		pending = selectTriggerTurnMessages(messages, consumedIDs, consumedSeq)
		if len(pending) > 0 || len(messages) == 0 {
			break
		}
		next := after
		for _, message := range messages {
			if message.SessionMailboxSeq > next {
				next = message.SessionMailboxSeq
			}
		}
		if next == after {
			break
		}
		after = next
	}
	if len(pending) == 0 {
		return nil
	}
	now := time.Now().UTC()
	a.triggerTurnMu.Lock()
	lastAutoAt := a.triggerTurnLastAutoAt
	consecutive := a.triggerTurnConsecutive
	a.triggerTurnMu.Unlock()
	reason := ""
	switch {
	case consecutive >= TriggerTurnDrainMaxConsecutive:
		reason = "consecutive_limit"
	case !lastAutoAt.IsZero() && now.Sub(lastAutoAt) < TriggerTurnDrainMinInterval:
		reason = "min_interval"
	}
	firstExplicit := mailboxMessageIsExplicitDispatch(pending[0])
	dispatch := pending
	explicitDispatch := firstExplicit
	outOfOrder := false
	switch {
	case firstExplicit:
		dispatch = triggerTurnDispatchGroup(pending)
	case !a.triggerTurnDrain:
		// Automatic follow-ups stay queued while automatic drain is disabled,
		// but they must not hide an explicit dispatch behind them.
		dispatch = nil
		for index, message := range pending {
			if mailboxMessageIsExplicitDispatch(message) {
				dispatch = pending[index : index+1]
				explicitDispatch = true
				outOfOrder = index > 0
				break
			}
		}
		if len(dispatch) == 0 {
			return nil
		}
	default:
		dispatch = triggerTurnDispatchGroup(pending)
		if reason != "" {
			// A throttled automatic prefix must not permanently block an
			// explicit dispatch queued behind it.
			dispatch = nil
			for index, message := range pending {
				if mailboxMessageIsExplicitDispatch(message) {
					dispatch = pending[index : index+1]
					explicitDispatch = true
					outOfOrder = index > 0
					break
				}
			}
			if len(dispatch) == 0 {
				a.publishTriggerTurnDropped(reason, triggerTurnDispatchGroup(pending), consecutive, now)
				return nil
			}
		}
	}
	prompt := buildTriggerTurnPrompt(dispatch)
	if mailboxMessageIsInitialDispatch(dispatch[0]) && len(dispatch) == 1 {
		// Preserve spawn_agent's original prompt. Follow-up messages retain the
		// annotated multi-sender wrapper.
		prompt = strings.TrimSpace(dispatch[0].Body)
	}
	var runMeta *team.RunMeta
	if a.triggerTurnRunMeta != nil {
		runMeta = a.triggerTurnRunMeta(ctx, session)
	} else {
		runMeta = toolbroker.SpawnAgentRunMetaFromContext(session)
	}
	// The inbox belongs to the recipient. The sender's short delivery context
	// cannot own the run, and enqueueing alone is not a consumption receipt.
	if _, err := a.SubmitBackgroundPromptWithReceipt(ctx, context.Background(), prompt, runMeta, SubmitPromptOption{
		TriggerTurnAuto: !explicitDispatch, mailboxInstruction: &dispatch[0],
	}); err != nil {
		a.publishTriggerTurnDropped("submit_failed: "+err.Error(), dispatch, consecutive, now)
		if explicitDispatch {
			return err
		}
		return nil
	}
	a.triggerTurnMu.Lock()
	a.triggerTurnLastAutoAt = now
	a.triggerTurnConsecutive = consecutive + 1
	a.triggerTurnMu.Unlock()
	a.publishTriggerTurnConsumed(dispatch, consecutive+1, len(prompt), outOfOrder)
	admitted = true
	return nil
}

// listTriggerTurnMailboxMessages reads the child's durable mailbox rows in
// delivery order. It deliberately uses the session mailbox seq reader
// (MailboxReaderStore.ListMailbox) instead of ListMailboxAgentControlFirst:
// the latter's AgentControl source filters by its own record id, which is a
// different sequence, while the drain's high-water mark is a session mailbox
// seq. A store without ListMailbox falls back to the control reader with
// afterSeq=0 plus per-message id/seq filtering.
func (a *SessionActor) listTriggerTurnMailboxMessages(ctx context.Context, consumedSeq int64) ([]team.MailMessage, bool, error) {
	if a == nil {
		return nil, false, nil
	}
	for _, store := range []interface{}{a.stateStore, a.eventStore} {
		if store == nil {
			continue
		}
		if reader, ok := store.(MailboxReaderStore); ok && reader != nil {
			messages, err := reader.ListMailbox(ctx, a.id, consumedSeq, triggerTurnMailboxScanLimit)
			return messages, true, err
		}
	}
	if reader, ok := a.stateStore.(AgentControlMailboxReaderStore); ok && reader != nil {
		messages, err := reader.ListAgentControlMailbox(ctx, a.id, 0, triggerTurnMailboxScanLimit)
		return messages, true, err
	}
	return nil, false, nil
}

// triggerTurnConsumedLedger returns the mailbox high-water mark and message ids
// already consumed by earlier drains. Both are recovered from the durable
// consumed events, so a restarted actor does not re-trigger an old instruction.
func (a *SessionActor) triggerTurnConsumedLedger(ctx context.Context) (int64, map[string]struct{}, error) {
	return a.instructionConsumedLedger(ctx, EventTriggerTurnConsumed)
}

// Recover the latest durable watermark, paging past long event histories.
// Recent-page readers stop at the latest marker; other stores replay pages.
func (a *SessionActor) instructionConsumedLedger(ctx context.Context, eventType string) (int64, map[string]struct{}, error) {
	ids := map[string]struct{}{}
	if a == nil || a.eventStore == nil {
		return 0, ids, nil
	}
	reader, reverse := a.eventStore.(eventsBeforeLister)
	cursor := int64(0)
	if reverse {
		cursor = int64(^uint64(0) >> 1)
	}
	highWater := int64(0)
	for {
		var events []runtimeevents.Event
		var err error
		if reverse {
			events, err = reader.ListEventsBefore(ctx, a.id, cursor, triggerTurnConsumedEventScanLimit)
		} else {
			events, err = a.eventStore.ListEvents(ctx, a.id, cursor, triggerTurnConsumedEventScanLimit)
		}
		if err != nil {
			return 0, nil, err
		}
		next := cursor
		for _, event := range events {
			seq := payloadInt64Value(event.Payload["seq"])
			if (reverse && seq > 0 && seq < next) || (!reverse && seq > next) {
				next = seq
			}
			rejectedTrigger, _ := event.Payload["trigger_turn_rejected"].(bool)
			if event.Type != eventType &&
				!(eventType == EventTriggerTurnConsumed && event.Type == EventSessionEnd && rejectedTrigger) {
				continue
			}
			if seq := payloadInt64Value(event.Payload["mailbox_seq"]); seq > highWater {
				highWater = seq
			}
			for _, id := range payloadStringList(event.Payload["message_ids"]) {
				ids[id] = struct{}{}
			}
		}
		if (reverse && highWater > 0) || len(events) == 0 || next == cursor {
			return highWater, ids, nil
		}
		cursor = next
	}
}

func triggerTurnDispatchGroup(messages []team.MailMessage) []team.MailMessage {
	for index, message := range messages {
		if mailboxMessageIsInitialDispatch(message) || agentcontrol.MetadataString(message.Metadata, "origin_turn_id") != "" ||
			payloadInt64Value(message.Metadata["execution_generation"]) > 0 {
			if index == 0 {
				return messages[:1]
			}
			return messages[:index]
		}
	}
	return messages
}

// selectTriggerTurnMessages keeps trigger_turn rows that are not already
// consumed and preserves mailbox delivery order.
func selectTriggerTurnMessages(messages []team.MailMessage, consumed map[string]struct{}, consumedSeq int64) []team.MailMessage {
	pending := make([]team.MailMessage, 0, len(messages))
	for _, message := range messages {
		if !MailboxMessageRequestsTriggerTurn(message) {
			continue
		}
		if id := strings.TrimSpace(message.ID); id != "" {
			if _, ok := consumed[id]; ok {
				continue
			}
		}
		if seq := message.SessionMailboxSeq; seq > 0 && consumedSeq > 0 && seq <= consumedSeq {
			continue
		}
		if strings.TrimSpace(message.Body) == "" {
			continue
		}
		pending = append(pending, message)
	}
	return pending
}

// buildTriggerTurnPrompt merges pending trigger messages into one prompt,
// annotating each source so the child can tell multiple senders apart.
func buildTriggerTurnPrompt(messages []team.MailMessage) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "[trigger_turn] %d instruction(s) were delivered while this session was busy. Consume them in delivery order.\n", len(messages))
	for index, message := range messages {
		fmt.Fprintf(&builder, "\n--- instruction %d/%d ---\n", index+1, len(messages))
		from := strings.TrimSpace(message.FromAgent)
		if from == "" {
			from = "unknown"
		}
		fmt.Fprintf(&builder, "from: %s\n", from)
		if id := strings.TrimSpace(message.ID); id != "" {
			fmt.Fprintf(&builder, "message_id: %s\n", id)
		}
		if kind := strings.TrimSpace(message.Kind); kind != "" {
			fmt.Fprintf(&builder, "kind: %s\n", kind)
		}
		body := strings.TrimSpace(message.Body)
		if runes := []rune(body); len(runes) > triggerTurnPromptPerMessageRuneCap {
			body = string(runes[:triggerTurnPromptPerMessageRuneCap]) + "…[truncated]"
		}
		builder.WriteString(body)
		builder.WriteString("\n")
	}
	return builder.String()
}

// publishTriggerTurnConsumed writes the durable idempotency marker and the
// collaboration event the parent can read via subagent_events. When an
// explicit dispatch is consumed ahead of an unconsumed automatic prefix, the
// high-water mark cannot advance past that prefix: only message_ids records
// the out-of-order consumption so the earlier rows remain retryable.
func (a *SessionActor) publishTriggerTurnConsumed(messages []team.MailMessage, consecutive, promptChars int, outOfOrder bool) {
	ids, highWater := triggerTurnMessageIdentity(messages)
	if outOfOrder {
		highWater = 0
	}
	payload := map[string]interface{}{
		"message_ids":  ids,
		"mailbox_seq":  highWater,
		"count":        len(messages),
		"prompt_chars": promptChars,
		"consecutive":  consecutive,
		"source":       "trigger_turn_drain",
	}
	if outOfOrder {
		payload["out_of_order"] = true
	}
	a.publish(runtimeevents.Event{
		Type:      EventTriggerTurnConsumed,
		SessionID: a.id,
		Payload:   payload,
	})
}

// publishTriggerTurnDropped records a rate-limited / loop-guarded drain. The
// messages stay in the mailbox (nothing is silently dropped) and the event is
// throttled so repeated run ends cannot flood the parent event stream.
func (a *SessionActor) publishTriggerTurnDropped(reason string, messages []team.MailMessage, consecutive int, now time.Time) {
	ids, highWater := triggerTurnMessageIdentity(messages)
	key := reason + "|" + strings.Join(ids, ",")
	a.triggerTurnMu.Lock()
	if key == a.triggerTurnLastDroppedKey && !a.triggerTurnLastDroppedAt.IsZero() &&
		now.Sub(a.triggerTurnLastDroppedAt) < TriggerTurnDrainMinInterval {
		a.triggerTurnMu.Unlock()
		return
	}
	a.triggerTurnLastDroppedKey = key
	a.triggerTurnLastDroppedAt = now
	a.triggerTurnMu.Unlock()
	a.publish(runtimeevents.Event{
		Type:      EventTriggerTurnDropped,
		SessionID: a.id,
		Payload: map[string]interface{}{
			"reason":      reason,
			"message_ids": ids,
			"mailbox_seq": highWater,
			"count":       len(messages),
			"consecutive": consecutive,
			"source":      "trigger_turn_drain",
		},
	})
}

func triggerTurnMessageIdentity(messages []team.MailMessage) ([]string, int64) {
	ids := make([]string, 0, len(messages))
	highWater := int64(0)
	for _, message := range messages {
		if id := strings.TrimSpace(message.ID); id != "" {
			ids = append(ids, id)
		}
		if seq := message.SessionMailboxSeq; seq > highWater {
			highWater = seq
		} else if seq := message.Seq; seq > highWater {
			highWater = seq
		}
	}
	return ids, highWater
}

// noteRunTriggerOrigin resets the auto-trigger loop guard for runs that were not
// started by the drain. The drain's own runs carry autoTrigger=true and keep
// the consecutive counter so the ≤3 limit counts real consecutive auto turns.
func (a *SessionActor) noteRunTriggerOrigin(autoTrigger bool) {
	if a == nil || !a.triggerTurnDrain || autoTrigger {
		return
	}
	a.triggerTurnMu.Lock()
	a.triggerTurnConsecutive = 0
	a.triggerTurnLastAutoAt = time.Time{}
	a.triggerTurnMu.Unlock()
}

func payloadInt64Value(value interface{}) int64 {
	switch typed := value.(type) {
	case int64:
		return typed
	case int:
		return int64(typed)
	case int32:
		return int64(typed)
	case float64:
		return int64(typed)
	case float32:
		return int64(typed)
	default:
		return 0
	}
}

func payloadStringList(value interface{}) []string {
	switch typed := value.(type) {
	case []string:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			out = append(out, strings.TrimSpace(item))
		}
		return out
	case []interface{}:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			out = append(out, strings.TrimSpace(fmt.Sprint(item)))
		}
		return out
	default:
		return nil
	}
}
