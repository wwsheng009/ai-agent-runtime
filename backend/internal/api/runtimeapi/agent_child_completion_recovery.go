package runtimeapi

import (
	"context"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// Recovery is a host lifecycle operation, never a query side effect. Subscribe
// before reading the durable tail, then replay every final terminal in the
// bounded restart window. Exact mailbox execution keys make replay idempotent;
// the latest child snapshot cannot erase historical execution obligations.

const (
	// apiChildCompletionReplayWindow limits only unbound legacy history.
	apiChildCompletionReplayWindow = 48 * time.Hour
	// apiChildCompletionReplayScan 是子会话尾部事件扫描深度。
	apiChildCompletionReplayScan = 400
	// apiChildCompletionCandidateLimit 限制每页注册表扫描的行数。
	apiChildCompletionCandidateLimit = 200
)

// apiChildCompletionTailEventStore 是 chat.EventStore 的尾部读取扩展
// （SQLiteRuntimeStore / InMemoryRuntimeStore 均已实现，见 session_runtime_handlers.go
// 的同名口径）。
type apiChildCompletionTailEventStore interface {
	ListEventsBefore(ctx context.Context, sessionID string, beforeSeq int64, limit int) ([]runtimeevents.Event, error)
}

// recoverAgentChildCompletions is called by the host-owned registry reconcile
// loop. A failed replay releases its claim for the next lifecycle pass.
func (h *Handler) recoverAgentChildCompletions(ctx context.Context, store agentcontrol.AgentRegistryStore) {
	if h == nil || h.supervisionRuntimeClosed.Load() || store == nil || h.sessionManager == nil || h.sessionManager.GetStorage() == nil {
		return
	}
	// Join shutdown even when a dependency setter, rather than the reconciler,
	// triggers this startup pass.
	h.childCompletionReplayMu.Lock()
	if h.supervisionRuntimeClosed.Load() {
		h.childCompletionReplayMu.Unlock()
		return
	}
	h.childCompletionHandlers.Add(1)
	h.childCompletionReplayMu.Unlock()
	defer h.childCompletionHandlers.Done()
	if ctx == nil {
		ctx = context.Background()
	}
	tail, _ := h.getSessionEventStore().(apiChildCompletionTailEventStore)
	controller := &sessionAgentController{handler: h}
	// Page the registry so roots/children on the first page cannot permanently
	// starve later children. Each tail remains independently bounded.
	var afterSeq int64
	for ctx.Err() == nil && !h.supervisionRuntimeClosed.Load() {
		records, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
			IncludeClosed: true, AfterSeq: afterSeq, Limit: apiChildCompletionCandidateLimit,
		})
		if err != nil {
			return
		}
		nextSeq := afterSeq
		for _, record := range records {
			record = record.Normalize()
			if record.Seq > nextSeq {
				nextSeq = record.Seq
			}
			if record.RootSessionID == "" || record.SessionID == "" || record.AgentPath == "" || record.Depth <= 0 ||
				strings.EqualFold(record.SessionID, record.RootSessionID) {
				continue
			}
			childSessionID := strings.TrimSpace(record.SessionID)
			if !h.claimAgentChildCompletionRecovery(childSessionID) {
				continue
			}
			if !h.recoverAgentChildCompletion(ctx, controller, tail, record) {
				h.releaseAgentChildCompletionRecovery(childSessionID)
			}
		}
		if len(records) < apiChildCompletionCandidateLimit || nextSeq <= afterSeq {
			return
		}
		afterSeq = nextSeq
	}
}

// claimAgentChildCompletionRecovery 领取一个子会话的"每进程一次"重放名额。
func (h *Handler) claimAgentChildCompletionRecovery(childSessionID string) bool {
	childSessionID = strings.TrimSpace(childSessionID)
	if h == nil || childSessionID == "" {
		return false
	}
	h.childCompletionReplayMu.Lock()
	defer h.childCompletionReplayMu.Unlock()
	if h.supervisionRuntimeClosed.Load() {
		return false
	}
	if h.childCompletionReplayChildren == nil {
		h.childCompletionReplayChildren = make(map[string]struct{})
	}
	if _, ok := h.childCompletionReplayChildren[childSessionID]; ok {
		return false
	}
	h.childCompletionReplayChildren[childSessionID] = struct{}{}
	return true
}

// releaseAgentChildCompletionRecovery 归还未完成的领取名额（会话未落盘时）。
func (h *Handler) releaseAgentChildCompletionRecovery(childSessionID string) {
	childSessionID = strings.TrimSpace(childSessionID)
	if h == nil || childSessionID == "" {
		return
	}
	h.childCompletionReplayMu.Lock()
	delete(h.childCompletionReplayChildren, childSessionID)
	h.childCompletionReplayMu.Unlock()
}

// resetAgentChildCompletionReplayClaims is used when a host dependency changes.
// The cache prevents repeated tail scans only while the stores it was built
// against remain installed; mailbox writes are idempotent if an in-flight pass
// overlaps a replacement.
func (h *Handler) resetAgentChildCompletionReplayClaims() {
	if h == nil {
		return
	}
	h.childCompletionReplayMu.Lock()
	h.childCompletionReplayChildren = nil
	h.childCompletionReplayMu.Unlock()
}

// recoverAgentChildCompletion 收敛一个子会话：重建完成订阅（P0-A）+ 把丢失或
// 部分投影的终态补齐（P0-B）。返回 false 表示会话尚未落盘或任一必要阶段失败，
// 调用方归还重试名额。终态事件本身是重放依据；通知存在不代表 mailbox/wake 已完成。
func (h *Handler) recoverAgentChildCompletion(ctx context.Context, controller *sessionAgentController, tail apiChildCompletionTailEventStore, record agentcontrol.AgentRecord) bool {
	if h == nil || controller == nil || h.supervisionRuntimeClosed.Load() || h.sessionManager == nil {
		return true
	}
	childSessionID := strings.TrimSpace(record.SessionID)
	if childSessionID == "" {
		return true
	}
	storage := h.sessionManager.GetStorage()
	session, err := loadAgentSessionMetadata(ctx, storage, childSessionID)
	if err != nil || session == nil {
		return false
	}
	// Batch workers are reported by the durable batch coordinator/outbox, but
	// an explicit follow-up/input in their recipient inbox still needs its
	// actor woke after a restart.
	batchWorker := agentcontrol.IsBatchWorkerSession(session)
	parentSessionID := apiChildParentSessionID(session)
	if parentSessionID == "" {
		if batchWorker {
			return h.wakeAgentChildPendingExplicitDispatch(ctx, childSessionID)
		}
		return true
	}
	if !batchWorker {
		if batchStore := h.peekSubagentBatchStore(); batchStore != nil {
			_, _, batch, err := subagentbatch.FindTaskByChildSessionIDInParentSession(ctx, batchStore, parentSessionID, childSessionID)
			if err != nil {
				return false
			}
			batchWorker = batch
		}
	}
	if batchWorker {
		return h.wakeAgentChildPendingExplicitDispatch(ctx, childSessionID)
	}
	if !h.hasAgentChildCompletionSubscription(childSessionID) {
		controller.subscribeAgentCompletion(parentSessionID, session)
	}
	if !h.hasAgentChildCompletionSubscription(childSessionID) || h.AgentMailboxStore() == nil {
		return false
	}
	// A durable explicit dispatch can outlive the process that was supposed to
	// wake its child. Rebuild the terminal subscription first, then materialize
	// the recipient actor only when its own inbox still contains an unconsumed
	// explicit dispatch (initial spawn, bound follow-up/input, or interrupt).
	// The actor remains responsible for admission, rejection and execution.
	if !h.wakeAgentChildPendingExplicitDispatch(ctx, childSessionID) {
		return false
	}
	if tail == nil {
		// Tail support is optional; future turns must still be observed.
		return true
	}
	terminals, err := apiChildTerminalEvents(ctx, tail, childSessionID)
	if err != nil {
		return false
	}
	// Keep even a failed legacy read local to this pass. Duplicate terminals
	// share it, but the next recovery pass gets a fresh attempt.
	loadHistory := sync.OnceValues(func() (*chat.Session, error) {
		if session.HistoryLoaded { // Storage without a metadata-only reader.
			return session, nil
		}
		return storage.Load(ctx, childSessionID)
	})
	converged := true
	for _, terminal := range terminals {
		if ctx.Err() != nil || h.supervisionRuntimeClosed.Load() {
			return false
		}
		if !h.replayAgentChildCompletion(ctx, controller, session, parentSessionID, terminal, loadHistory) {
			converged = false // One bad identity must not suppress later terminals.
		}
	}
	return converged
}

// wakeAgentChildPendingExplicitDispatch materializes a child actor when its
// durable inbox still contains unconsumed explicit work. It returns false when
// the probe or wake failed so the caller releases its recovery claim and
// retries on the next lifecycle pass.
func (h *Handler) wakeAgentChildPendingExplicitDispatch(ctx context.Context, childSessionID string) bool {
	if h == nil || h.supervisionRuntimeClosed.Load() || h.AgentMailboxStore() == nil {
		return false
	}
	pending, err := chat.HasPendingExplicitMailboxDispatch(
		ctx, childSessionID, h.getSessionRuntimeStore(), h.getSessionEventStore(),
	)
	if err != nil {
		return false
	}
	if !pending {
		return true
	}
	hub := h.getSessionHub()
	if hub == nil {
		return false
	}
	return hub.WakeMailbox(childSessionID) == nil
}

func (h *Handler) replayAgentChildCompletion(ctx context.Context, controller *sessionAgentController, session *chat.Session, parentSessionID string, terminal runtimeevents.Event, loadHistory func() (*chat.Session, error)) bool {
	childSessionID := strings.TrimSpace(session.ID)
	key, err := agentmailbox.ResolveDirectCompletionKey(ctx, h.AgentMailboxStore(), agentmailbox.DirectExecutionKey{
		ParentSessionID: parentSessionID, TaskID: childSessionID,
		OriginTurnID:        runtimeSessionContextString(session, toolbroker.AgentSessionContextParentTurnID),
		ExecutionGeneration: agentcontrol.ContextInt64(session, toolbroker.AgentSessionContextExecutionGeneration),
	}, terminal.Payload)
	if err != nil {
		return false
	}
	// A bound execution remains attributable after a later run or a long
	// restart. Only unbound legacy history uses the age limit; every replay is
	// still bounded by the durable tail scan.
	if key.OriginTurnID == "" && !terminal.Timestamp.IsZero() && time.Since(terminal.Timestamp) > apiChildCompletionReplayWindow {
		return true
	}
	status := agentCompletionStatus(terminal)
	eventType := strings.TrimSpace(terminal.Type)
	if eventType == "" {
		eventType = chat.EventSessionEnd
	}
	// 通知 + run 终态收敛 + wake 排程/投递（projectAgentCompletion 内部完成）。
	payload := map[string]interface{}{
		"agent_id":              childSessionID,
		"session_id":            childSessionID,
		"parent_session_id":     parentSessionID,
		"path":                  apiAgentSessionPath(session),
		"source_event_type":     eventType,
		"source_event_trace_id": strings.TrimSpace(terminal.TraceID),
		"status":                status,
		"source":                "agent_controller",
	}
	if !terminal.Timestamp.IsZero() {
		payload["source_event_timestamp"] = terminal.Timestamp.UTC().Format(time.RFC3339Nano)
	}
	chat.CopyChildCompletionFields(payload, terminal.Payload)
	if chat.ChildCompletionNeedsHistory(session, terminal.Payload) {
		full, err := loadHistory()
		if err != nil || full == nil {
			return false // Don't commit a placeholder before the answer is available.
		}
		if summary := chat.ChildCompletionSummary(full, terminal.Payload); summary != "" {
			payload["summary"] = summary
		}
	}
	childType := ""
	if value, ok := session.GetContext(toolbroker.AgentSessionContextAgentType); ok {
		if text, ok := value.(string); ok {
			childType = strings.TrimSpace(text)
		}
	}
	// Completion must be durable before projection is allowed to wake the
	// parent. The new mailbox is the only parent-facing result boundary.
	if strings.TrimSpace(payloadStringValue(payload, "batch_id")) == "" {
		if err := agentmailboxadapter.DirectChildReport(
			ctx,
			h.AgentMailboxStore(),
			parentSessionID,
			childSessionID,
			childType,
			runtimeSessionContextString(session, toolbroker.AgentSessionContextParentTurnID),
			status,
			terminal,
			payload,
			"",
			agentcontrol.ContextInt64(session, toolbroker.AgentSessionContextExecutionGeneration),
		); err != nil {
			return false
		}
	}
	return controller.completeSupervisedRun(ctx, parentSessionID, childSessionID, status, eventType, terminal.Payload) == nil
}

// The tail port returns events in durable sequence order. Continue past
// final=false and replay all final terminals, not merely the last snapshot.
func apiChildTerminalEvents(ctx context.Context, tail apiChildCompletionTailEventStore, childSessionID string) ([]runtimeevents.Event, error) {
	events, err := tail.ListEventsBefore(ctx, childSessionID, math.MaxInt64, apiChildCompletionReplayScan)
	if err != nil {
		return nil, err
	}
	terminals := make([]runtimeevents.Event, 0)
	for _, event := range events {
		switch strings.TrimSpace(event.Type) {
		case chat.EventSessionEnd, chat.EventSessionInterrupted:
			if !chat.IsFinalChildCompletionEvent(event) {
				continue
			}
			terminals = append(terminals, event)
		}
	}
	return terminals, nil
}

// apiChildParentSessionID 解析子会话的父会话 id（spawn 时写入 context 并随
// session storage 持久化；根会话没有该键）。
func apiChildParentSessionID(session *chat.Session) string {
	if session == nil {
		return ""
	}
	if value, ok := session.GetContext(toolbroker.AgentSessionContextParentSessionID); ok {
		if text, ok := value.(string); ok {
			return strings.TrimSpace(text)
		}
	}
	return ""
}
