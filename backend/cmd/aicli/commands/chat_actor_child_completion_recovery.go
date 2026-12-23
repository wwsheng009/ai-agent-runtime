package commands

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// 2026-09-30 现场（W6=session_20260930105807_4OT9C2lq）：子会话终态 → 父会话
// 完成投影的订阅是**进程内存态**，只在 spawn 时登记（subscribeLocalAgentCompletion
// 的调用点）。宿主重启后，被 resume/恢复续跑的子代理再次结束时，新进程里没有任何
// 监听者：mailbox `subagent.completed`、supervision 通知、wake 全部不产生，主 agent
// 永久 idle，只能等下一次自然 turn 的 preflight digest 或人工 /supervision wake。
// batch（subagent_spawn_batch）有启动重放（localSubagentBatchStartupReplay），轻量子会话
// 没有 —— 本文件补上这两条收敛：
//
//  1. rebindLocalChildCompletionSubscriptions：宿主启动时为本根会话树中的
//     direct child 重建订阅，跨多个执行保留，不靠生命周期状态推断结果。
//  2. replayLocalChildCompletions：按事件携带的执行身份，修复有界尾部中所有
//     缺失的真实 terminal。已有显示镜像不能替代 mailbox 结果。
//
// mailbox 按执行身份仲裁；父侧不因执行完成而关闭 child 或其子树。显示镜像只
// 用于展示去重，不是 required 结算或结果消费的依据。

const (
	// 无执行绑定的 legacy 事件才受时间窗口限制；有明确执行身份的结果不能
	// 仅因时间久而丢弃。扫描数量仍由下面的候选数和尾部深度限制。
	localChildCompletionReplayWindow = 48 * time.Hour
	// localChildCompletionReplayScan 是一次恢复的尾部事件预算，不是任意长度
	// 历史已被完整修复的保证。
	localChildCompletionReplayScan = 400
	// localChildCompletionMirrorScan 是父会话尾部扫描深度，用于判定"该终态
	// 是否已经投影过"（镜像事件带 agent_id + source_event_trace_id）。
	localChildCompletionMirrorScan = 200
	// localChildCompletionCandidateLimit 是 registry candidate 的分页大小。
	localChildCompletionCandidateLimit = 200
	// localSubagentCompletionMirrorEventType 是父侧完成镜像事件的稳定类型名
	// （与 subscribeLocalAgentCompletion 的镜像一致）。
	localSubagentCompletionMirrorEventType = "subagent.completed"
)

// localChildCompletionTailEventStore 是 EventStore 的尾部读取扩展（内置的
// InMemoryRuntimeStore 与 SQLiteRuntimeStore 都已实现，见 chat_agent_transcript.go
// 的同名口径）：恢复读取最近一页事件，而不是会话开头的事件。
type localChildCompletionTailEventStore interface {
	ListEventsBefore(ctx context.Context, sessionID string, beforeSeq int64, limit int) ([]runtimeevents.Event, error)
}

func (h *localChatRuntimeHost) localChildCompletionRootSessionID() string {
	if h == nil || h.BaseSession == nil || h.BaseSession.RuntimeSession == nil {
		return ""
	}
	return strings.TrimSpace(h.BaseSession.RuntimeSession.ID)
}

// localChildParentSessionID 解析子会话的父会话 id（spawn 时写入 context 并随
// SessionStore 持久化；根会话没有该键）。
func localChildParentSessionID(session *runtimechat.Session) string {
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

// localChildRootSessionID 解析子会话所属的根会话 id；缺失时回落到父会话 id
// （与 localAgentRootSessionID 的回落链同源）。
func localChildRootSessionID(session *runtimechat.Session, parentSessionID string) string {
	if session == nil {
		return strings.TrimSpace(parentSessionID)
	}
	if value, ok := session.GetContext(toolbroker.AgentSessionContextRootSessionID); ok {
		if text, ok := value.(string); ok {
			if trimmed := strings.TrimSpace(text); trimmed != "" {
				return trimmed
			}
		}
	}
	return strings.TrimSpace(parentSessionID)
}

// localChildCompletionCandidates 列出本宿主根会话树下的子代理行。包含终态行：
// 重启 sweep 可能已把仍在运行的子行标 stale/closed，行状态不能当作存活判据
// （2026-09-30 现场的 W6 行就是 closed 但在跑）。
func (h *localChatRuntimeHost) localChildCompletionCandidates(ctx context.Context) []agentcontrol.AgentRecord {
	if h == nil || h.AgentRegistryStore == nil {
		return nil
	}
	rootSessionID := h.localChildCompletionRootSessionID()
	if rootSessionID == "" {
		return nil
	}
	var candidates []agentcontrol.AgentRecord
	var afterSeq int64
	for {
		records, err := h.AgentRegistryStore.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
			RootSessionID: rootSessionID,
			IncludeClosed: true,
			AfterSeq:      afterSeq,
			Limit:         localChildCompletionCandidateLimit,
		})
		if err != nil || len(records) == 0 {
			return candidates
		}
		nextSeq := afterSeq
		for _, record := range records {
			record = record.Normalize()
			if record.Seq > nextSeq {
				nextSeq = record.Seq
			}
			if record.SessionID == "" || record.AgentPath == "" {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(record.SessionID), rootSessionID) {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(record.AgentID), "root:"+rootSessionID) {
				continue
			}
			candidates = append(candidates, record)
		}
		if len(records) < localChildCompletionCandidateLimit || nextSeq <= afterSeq {
			return candidates
		}
		afterSeq = nextSeq
	}
}

// recoverLocalInitialDispatches materializes child actors whose recipient
// inbox still contains an unconsumed explicit dispatch (initial spawn work,
// bound follow-up/input, or an explicit interrupt). The actor itself remains
// responsible for validation, admission, execution and rejection. The name is
// retained for host startup callers and tests.
func (h *localChatRuntimeHost) recoverLocalInitialDispatches(ctx context.Context) int {
	if h == nil || h.SessionHub == nil || h.SessionStore == nil || h.EventStore == nil || h.RuntimeStore == nil {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rootSessionID := h.localChildCompletionRootSessionID()
	if rootSessionID == "" {
		return 0
	}
	woken := 0
	for _, record := range h.localChildCompletionCandidates(ctx) {
		childSessionID := strings.TrimSpace(record.SessionID)
		session, err := h.loadSessionMetadata(ctx, childSessionID)
		if err != nil || session == nil {
			continue
		}
		parentSessionID := localChildParentSessionID(session)
		if parentSessionID == "" || !strings.EqualFold(localChildRootSessionID(session, parentSessionID), rootSessionID) {
			continue
		}
		pending, err := runtimechat.HasPendingExplicitMailboxDispatch(ctx, childSessionID, h.RuntimeStore, h.EventStore)
		if err != nil || !pending {
			continue
		}
		if err := h.SessionHub.WakeMailbox(childSessionID); err != nil {
			logpkg.Warnf("wake child with pending explicit dispatch failed: session=%s err=%v", childSessionID, err)
			continue
		}
		woken++
	}
	return woken
}

// rebindLocalChildCompletionSubscriptions 为属于本宿主根会话树的子会话重建完成
// 订阅（幂等：同 id 的旧句柄会被释放后替换）。返回重建数量，供启动日志/测试断言。
func (h *localChatRuntimeHost) rebindLocalChildCompletionSubscriptions(ctx context.Context) int {
	if h == nil || h.ActorRegistry == nil || h.SessionStore == nil {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rootSessionID := h.localChildCompletionRootSessionID()
	if rootSessionID == "" {
		return 0
	}
	rebound := 0
	for _, record := range h.localChildCompletionCandidates(ctx) {
		// 只读 State + Metadata.Context（parent/root 身份）：元数据投影足够，
		// 避免为每个候选子会话反序列化整段 prompt 历史。
		session, err := h.loadSessionMetadata(ctx, strings.TrimSpace(record.SessionID))
		if err != nil || session == nil {
			continue
		}
		if agentcontrol.IsBatchWorkerSession(session) {
			// Batch workers report through the batch coordinator/outbox.
			continue
		}
		// Session lifecycle state is not terminal evidence. A close/archive
		// can race the durable child terminal projection, so rebuild the
		// subscription and let the event/mailbox reconciliation decide.
		parentSessionID := localChildParentSessionID(session)
		if parentSessionID == "" {
			continue
		}
		if !strings.EqualFold(localChildRootSessionID(session, parentSessionID), rootSessionID) {
			// 只重建属于本宿主根会话树的子代理（CLI 单宿主持有整棵树）。
			continue
		}
		h.ActorRegistry.subscribeLocalAgentCompletion(parentSessionID, session)
		rebound++
	}
	return rebound
}

// replayLocalChildCompletions 把「重启期间丢失的子会话终态」补投影一次。
//
// 只补 durable 邮箱与完成投影，不起父 turn：父模型的输入是邮箱消息，由 relay
// 在父回合的空闲边界投递。返回补投影数量。
func (h *localChatRuntimeHost) replayLocalChildCompletions(ctx context.Context) int {
	if h == nil || h.ActorRegistry == nil || h.SessionStore == nil || h.EventStore == nil {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tail, _ := h.EventStore.(localChildCompletionTailEventStore)
	if tail == nil {
		// 无尾部读取能力时不把会话开头的一页冒充最新结果；仍可独立重建订阅。
		return 0
	}
	rootSessionID := h.localChildCompletionRootSessionID()
	if rootSessionID == "" {
		return 0
	}
	now := time.Now().UTC()
	replayed := 0
	for _, record := range h.localChildCompletionCandidates(ctx) {
		childSessionID := strings.TrimSpace(record.SessionID)
		// 只读 State + Metadata.Context：元数据投影足够。
		session, err := h.loadSessionMetadata(ctx, childSessionID)
		if err != nil || session == nil {
			continue
		}
		if agentcontrol.IsBatchWorkerSession(session) {
			continue
		}
		parentSessionID := localChildParentSessionID(session)
		if parentSessionID == "" {
			continue
		}
		rootScopeID := localChildRootSessionID(session, parentSessionID)
		if !strings.EqualFold(rootScopeID, rootSessionID) {
			continue
		}
		terminals, readErr := localChildTerminalEvents(ctx, tail, childSessionID)
		if readErr != nil {
			continue
		}
		for _, terminal := range terminals {
			key, identityErr := agentmailbox.ResolveDirectCompletionKey(ctx, h.AgentMailbox, agentmailbox.DirectExecutionKey{
				ParentSessionID: parentSessionID, TaskID: childSessionID,
				OriginTurnID:        localSessionContextString(session, toolbroker.AgentSessionContextParentTurnID),
				ExecutionGeneration: agentcontrol.ContextInt64(session, toolbroker.AgentSessionContextExecutionGeneration),
			}, terminal.Payload)
			if identityErr != nil {
				continue
			}
			// Explicit event identity remains valid even after a later run has
			// updated the session. Only unbound legacy history is time-limited.
			if key.OriginTurnID == "" && !terminal.Timestamp.IsZero() && now.Sub(terminal.Timestamp) > localChildCompletionReplayWindow {
				continue
			}
			if results, ok := h.AgentMailbox.(agentmailbox.DirectTerminalStore); ok && key.OriginTurnID != "" {
				if _, found, err := results.ReadDirectTerminal(ctx, key); err != nil || found {
					continue
				}
			}
			if h.ActorRegistry.handleLocalChildTerminal(ctx, parentSessionID, session, terminal, localChildEventMetaFor(session), true) {
				replayed++
			}
		}
	}
	return replayed
}

// localChildTerminalEvents returns every final completion in the bounded tail,
// including earlier executions followed by a new parked/non-final turn.
func localChildTerminalEvents(ctx context.Context, tail localChildCompletionTailEventStore, childSessionID string) ([]runtimeevents.Event, error) {
	events, err := tail.ListEventsBefore(ctx, childSessionID, math.MaxInt64, localChildCompletionReplayScan)
	if err != nil {
		return nil, err
	}
	terminals := make([]runtimeevents.Event, 0)
	for _, event := range events {
		if runtimechat.IsFinalChildCompletionEvent(event) {
			terminals = append(terminals, event)
		}
	}
	return terminals, nil
}

// localChildCompletionAlreadyProjected deduplicates display mirrors only. It
// must never stand in for a durable terminal in the parent's result mailbox.
func (h *localChatRuntimeHost) localChildCompletionAlreadyProjected(ctx context.Context, tail localChildCompletionTailEventStore, parentSessionID, childSessionID string, terminal runtimeevents.Event) (bool, error) {
	events, err := tail.ListEventsBefore(ctx, parentSessionID, math.MaxInt64, localChildCompletionMirrorScan)
	if err != nil {
		return false, err
	}
	for index := len(events) - 1; index >= 0; index-- {
		event := events[index]
		if strings.TrimSpace(event.Type) != localSubagentCompletionMirrorEventType {
			continue
		}
		if !strings.EqualFold(localChildPayloadString(event.Payload, "agent_id"), childSessionID) {
			continue
		}
		if terminal.TraceID != "" && localChildPayloadString(event.Payload, "source_event_trace_id") != strings.TrimSpace(terminal.TraceID) {
			continue
		}
		if !terminal.Timestamp.IsZero() && localChildPayloadString(event.Payload, "source_event_timestamp") != terminal.Timestamp.UTC().Format(time.RFC3339Nano) {
			continue
		}
		if turn := localChildPayloadString(terminal.Payload, "origin_turn_id"); turn != "" &&
			(turn != localChildPayloadString(event.Payload, "origin_turn_id") ||
				fmt.Sprint(terminal.Payload["execution_generation"]) != fmt.Sprint(event.Payload["execution_generation"])) {
			continue
		}
		return true, nil
	}
	return false, nil
}

func localChildPayloadString(payload map[string]interface{}, key string) string {
	if payload == nil {
		return ""
	}
	value, ok := payload[key]
	if !ok || value == nil {
		return ""
	}
	text, _ := value.(string)
	return strings.TrimSpace(text)
}
