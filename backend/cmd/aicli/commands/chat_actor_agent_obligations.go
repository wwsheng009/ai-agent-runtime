package commands

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// localSuspensionUnavailableReasonInFlight 是「回合结束但仍有在途子会话、且没有
// 任何挂起记录」的 I9 降级原因。它复用既有 EventSubagentSuspensionUnavailable
// 事件（TUI 已渲染 "[subagents] suspension unavailable: <reason>"），让不可挂起
// 也不是静默失败。
const localSuspensionUnavailableReasonInFlight = "child agent sessions still running; durable turn parking unavailable for this turn"

// localAgentObligationSpawnNextAction 是 subagent_spawn 成功登记挂起义务后给模型的
// 可见语义：subagent_wait 会把它当 agent_session 义务行报告，直接收尾也不会丢工作
// （宿主挂起该 turn 并在子代理终态事件上自动续跑）。模型不知道这层语义时，常见
// 误用是重复派发同一份工作或空转轮询。
const localAgentObligationSpawnNextAction = "obligation_registered: this child session is now a durable turn obligation; subagent_wait reports it as an agent_session row (pending until the child reaches a terminal state) — ending the turn is safe: the host parks the turn and auto-resumes it on the child's terminal event. Do not spawn the same work again."

// localAgentSessionObligationResolver judges the durable state of one child
// agent session from the same supervision notification plane that drives the
// auto-wake/resume path: ProjectAgentCompletion writes an
// agent_completed/agent_failed/agent_interrupted lifecycle row per child whose
// SupervisionState is terminated. Reading that row back (including resolved
// rows) keeps settle/restart semantics aligned with the control plane that
// actually decides whether the child is done — the agent registry identity row
// alone stays active until an explicit close/reclaim, so it cannot answer
// "did the child finish".
type localAgentSessionObligationResolver struct {
	store    supervision.Store
	registry agentcontrol.AgentRegistryStore
}

// AgentSessionExecution maps the latest durable lifecycle row (or the registry
// fallback) into the unified execution contract used by the obligation join.
func (r localAgentSessionObligationResolver) AgentSessionExecution(ctx context.Context, sessionID string) (subagentbatch.ExecutionRecord, bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return subagentbatch.ExecutionRecord{}, false, nil
	}
	executionRecord := subagentbatch.ExecutionRecord{
		ExecutionID: sessionID, Kind: subagentbatch.ExecutionKindAgentSession,
		Status: subagentbatch.ExecutionRunning, Disposition: subagentbatch.ResultDispositionPending,
	}
	if r.store != nil {
		rows, err := r.store.ListNotifications(ctx, supervision.NotificationFilter{
			SubjectKind:     supervision.SubjectAgentSession,
			SubjectID:       sessionID,
			IncludeResolved: true,
			EventTypes:      agentSessionCompletionLifecycleEventTypes,
			NewestFirst:     true,
			Limit:           1,
		})
		if err != nil {
			return subagentbatch.ExecutionRecord{}, false, err
		}
		if len(rows) == 0 {
			// Preserve the historical "the notification plane knows this
			// subject" signal even when only a non-completion lifecycle row
			// exists. Without the existence probe an idle/stalled-only child
			// would fall through to the registry and lose that distinction.
			// The subject index makes this second probe cheap.
			existing, err := r.store.ListNotifications(ctx, supervision.NotificationFilter{
				SubjectKind:     supervision.SubjectAgentSession,
				SubjectID:       sessionID,
				IncludeResolved: true,
				NewestFirst:     true,
				Limit:           1,
			})
			if err != nil {
				return subagentbatch.ExecutionRecord{}, false, err
			}
			if len(existing) > 0 {
				return executionRecord, true, nil
			}
		} else {
			latest := rows[0]
			executionRecord.LastProgressAt = latest.CreatedAt
			executionRecord.Version = latest.EventSeq
			executionRecord.ResultRef = latest.DiagnosticRef
			executionRecord.Summary = strings.TrimSpace(latest.Reason)
			// Single mapping: event type -> execution status.
			// Only a terminated supervision row may claim a terminal execution;
			// a running marker keeps the obligation running.
			if latest.SupervisionState == supervision.SupervisionTerminated {
				execution := subagentbatch.ExecutionStatusForAgentSessionEvent(latest.EventType)
				if execution == "" {
					execution = subagentbatch.ExecutionSucceeded
				}
				executionRecord.Status = execution
				executionRecord.ErrorClass = subagentbatch.ObligationErrorClassForExecution(execution, subagentbatch.ExecutionKindAgentSession)
			}
			executionRecord.Disposition = subagentbatch.DispositionForStatus(executionRecord.Status,
				executionRecord.Summary != "" || executionRecord.ResultRef != "")
			return executionRecord, true, nil
		}
	}
	// The lifecycle notification is the primary evidence, but it can be
	// missing after an unclean shutdown or a bridge error. The durable agent
	// registry still knows whether the child was explicitly closed; a closed
	// row is terminal evidence and must settle the turn.
	if r.registry != nil {
		records, err := r.registry.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
			SessionID:     sessionID,
			IncludeClosed: true,
			Limit:         4,
		})
		if err != nil {
			return subagentbatch.ExecutionRecord{}, false, err
		}
		for _, record := range records {
			if !strings.EqualFold(record.Normalize().SessionID, sessionID) {
				continue
			}
			if record.Closed() {
				executionRecord.Status = subagentbatch.ExecutionSucceeded
				executionRecord.Disposition = subagentbatch.ResultDispositionUnavailable
			}
			return executionRecord, true, nil
		}
	}
	return subagentbatch.ExecutionRecord{}, false, nil
}

// agentSessionCompletionLifecycleEventTypes limits the latest-row authority to
// the completion/run markers this resolver owns. A later unrelated lifecycle
// row (for example a stale stall advisory) must not keep a completed child
// pending. The same set is pushed into SQL so the store only returns the
// bounded latest row instead of materializing every notification.
var agentSessionCompletionLifecycleEventTypes = []string{
	"agent_running", "agent_completed", "agent_failed", "agent_interrupted",
}

// agentSessionObligationResolver returns the durable child-session reader for
// this host, or nil when the supervision control plane is not wired (in which
// case child-session obligations are never parked: a record that could never be
// settled must not be written).
func (h *localChatRuntimeHost) agentSessionObligationResolver() subagentbatch.AgentSessionExecutionResolver {
	if h == nil || h.Supervision == nil || h.Supervision.Store == nil {
		return nil
	}
	return localAgentSessionObligationResolver{
		store:    h.Supervision.Store,
		registry: h.AgentRegistryStore,
	}
}

// parkLocalAgentChildObligation records that the current parent turn handed
// work to one live subagent_spawn child session and parks the turn on it (§6.12),
// mirroring parkBackgroundTurn for subagent batches. The obligation id is
// prefix-encoded (agent_session:<session_id>) so it shares the existing
// obligation_ids_json representation and needs no schema migration.
//
// Best-effort by contract: a missing durable batch store, a missing
// child-session resolver or a write error simply leaves the turn unparked (the
// child-completion wake still fires on the normal projection path, and the
// turn-end binder projects the degraded signal). It never fails the spawn; the
// bool return reports whether the obligation is durably recorded (used to give
// the model the wait/finalize semantics only when they actually hold).
func (h *localChatRuntimeHost) parkLocalAgentChildObligation(ctx context.Context, parentSessionID, childSessionID string) bool {
	return h.parkLocalAgentChildObligationWithRestart(ctx, parentSessionID, childSessionID, false)
}

// parkLocalAgentChildObligationWithRestart is the triggered-followup variant:
// reusing an existing child obligation is new work in the same park episode,
// so the settlement epoch must advance even though the obligation id is stable.
func (h *localChatRuntimeHost) parkLocalAgentChildObligationWithRestart(ctx context.Context, parentSessionID, childSessionID string, restart bool) bool {
	if h == nil {
		return false
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	childSessionID = strings.TrimSpace(childSessionID)
	if parentSessionID == "" || childSessionID == "" {
		return false
	}
	if h.SubagentBatches == nil || !h.SubagentBatches.IsDurable() {
		return false
	}
	if h.agentSessionObligationResolver() == nil {
		// Without a durable judge the record could never settle; do not write
		// an unparkable suspension (I9 conservative direction).
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	turnID := strings.TrimSpace(agent.TurnIDFromContext(ctx))
	if turnID == "" {
		turnID = h.localTurnIDForSession(ctx, parentSessionID)
	}
	if turnID == "" {
		return false
	}
	obligationID := subagentbatch.AgentSessionObligationID(childSessionID)
	record, firstPark, _, err := subagentbatch.AppendTurnSuspensionObligation(
		ctx,
		h.SubagentBatches,
		parentSessionID,
		turnID,
		strings.TrimSpace(agent.EpisodeIDFromContext(ctx)),
		parentSessionID,
		obligationID,
		restart,
	)
	if err != nil || record == nil {
		return false
	}
	// Spawn/followup starts the child before this host-side park is persisted.
	// If the child completed in that interval, its terminal projection had no
	// suspension to target. Reconcile only after the durable write.
	_ = h.reconcileParkedTurnSettlement(ctx, record)
	if firstPark {
		h.announceLocalTurnSuspended(record)
	}
	return true
}

// markLocalAgentChildRunning writes a non-terminal lifecycle marker before a
// triggered follow-up starts a new run on a reused child session. The
// obligation resolver reads the latest lifecycle row, so without this marker
// the previous run's terminal row could settle the parent too early.
func (h *localChatRuntimeHost) markLocalAgentChildRunning(ctx context.Context, parentSessionID, childSessionID string) {
	if h == nil || h.Supervision == nil || h.Supervision.Store == nil {
		return
	}
	identity := supervision.AgentCompletionIdentity{
		ParentTurnID:    strings.TrimSpace(agent.TurnIDFromContext(ctx)),
		ParentEpisodeID: strings.TrimSpace(agent.EpisodeIDFromContext(ctx)),
		TerminalEventID: fmt.Sprintf("trigger:%d", time.Now().UTC().UnixNano()),
	}
	_, _ = supervision.ProjectAgentSessionRunning(
		ctx,
		h.Supervision.Store,
		strings.TrimSpace(parentSessionID),
		strings.TrimSpace(parentSessionID),
		strings.TrimSpace(childSessionID),
		identity,
	)
}

// localTurnIDForSession reads the durable turn identity of a session that is
// currently running (CurrentTurnID) or parked (SuspendedTurnID).
func (h *localChatRuntimeHost) localTurnIDForSession(ctx context.Context, sessionID string) string {
	if h == nil || h.RuntimeStore == nil {
		return ""
	}
	// 只读 CurrentTurnID / SuspendedTurnID：标量投影足够。
	state, err := h.loadRuntimeStatus(ctx, sessionID)
	if err != nil || state == nil {
		return ""
	}
	if turnID := strings.TrimSpace(state.CurrentTurnID); turnID != "" {
		return turnID
	}
	return strings.TrimSpace(state.SuspendedTurnID)
}

// markLocalTurnResultsConsumed closes the durable synthesis gate once the
// parent has a result-bearing resume prompt or a subagent_wait packet in its
// current context. Durable receipts must carry the exact settlement identity
// captured when the result was delivered. A stale receipt is reported but never
// downgraded to an episode-only write: that episode can own newer obligations.
func (h *localChatRuntimeHost) markLocalTurnResultsConsumed(
	ctx context.Context,
	sessionID, turnID, episodeID, settlementIdentity string,
) (bool, error) {
	if h == nil || h.SubagentBatches == nil {
		return false, nil
	}
	if !h.SubagentBatches.IsDurable() {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	episodeID = strings.TrimSpace(episodeID)
	settlementIdentity = strings.TrimSpace(settlementIdentity)
	if sessionID == "" || turnID == "" || episodeID == "" || settlementIdentity == "" {
		return false, fmt.Errorf("cannot mark turn results consumed without session, turn, episode and settlement identity")
	}
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}
	markCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	matched, err := subagentbatch.MarkTurnResultsConsumedForSettlementIdentity(
		markCtx,
		h.SubagentBatches,
		sessionID,
		turnID,
		episodeID,
		settlementIdentity,
	)
	if err != nil {
		return false, fmt.Errorf("mark turn results consumed (%s/%s): %w", sessionID, turnID, err)
	}
	if matched {
		return true, nil
	}
	h.reportLocalTurnResultsReceiptMiss(
		markCtx, sessionID, turnID, episodeID, settlementIdentity,
	)
	return false, nil
}

// reportLocalTurnResultsReceiptMiss makes a settlement-identity receipt miss
// observable exactly once per (session, turn, episode). Before this edge, a
// miss was indistinguishable from success: the gate stayed closed, the parent
// looked delivered, and the next run end re-parked the turn until the retry
// budget ran out with no trace of why.
func (h *localChatRuntimeHost) reportLocalTurnResultsReceiptMiss(
	ctx context.Context,
	sessionID, turnID, episodeID, expectedSettlementID string,
) {
	if h == nil {
		return
	}
	if !h.claimParkedTurnEdge("receipt_missed|"+episodeID, sessionID, turnID) {
		return
	}
	currentSettlementID := ""
	if h.SubagentBatches != nil {
		if record, ok, err := h.SubagentBatches.GetTurnSuspension(ctx, sessionID, turnID); err == nil && ok && record != nil {
			currentSettlementID = record.SettlementIdentity()
		}
	}
	logpkg.Warnf("turn results receipt missed its settlement identity; gate retained: session=%s turn=%s episode=%s expected=%s current=%q",
		sessionID, turnID, episodeID, expectedSettlementID, currentSettlementID)
	if h.EventBus == nil {
		return
	}
	h.EventBus.Publish(runtimeevents.Event{
		Type:      runtimeevents.EventTurnResultsReceiptMissed,
		SessionID: sessionID,
		Payload: map[string]interface{}{
			"turn_id":                turnID,
			"episode_id":             episodeID,
			"expected_settlement_id": expectedSettlementID,
			"current_settlement_id":  currentSettlementID,
			"fallback_matched":       false,
		},
	})
}

// announceLocalTurnSuspended publishes one §6.8 turn.suspended edge for a
// host-side park. The payload mirrors loop.parkBackgroundTurn's keys plus
// agent_session_ids; turn_id is part of the dedup identity so consecutive
// suspensions of different turns cannot collapse into one UI line.
func (h *localChatRuntimeHost) announceLocalTurnSuspended(record *subagentbatch.TurnSuspension) {
	if h == nil || h.EventBus == nil || record == nil {
		return
	}
	if !h.claimParkedTurnEdge("suspended", record.SessionID, record.TurnID) {
		return
	}
	payload := map[string]interface{}{
		"turn_id":          record.TurnID,
		"session_id":       record.SessionID,
		"obligation_count": len(record.ObligationIDs),
		"parked_at":        record.ParkedAt.UTC().Format(time.RFC3339Nano),
	}
	if sessionIDs := record.ObligationAgentSessionIDs(); len(sessionIDs) > 0 {
		payload["agent_session_ids"] = sessionIDs
	}
	h.EventBus.Publish(runtimeevents.Event{
		Type:      runtimeevents.EventTurnSuspended,
		SessionID: record.SessionID,
		Payload:   payload,
	})
}

// claimParkedTurnEdge dedupes host-side park/in-flight announcements per
// (kind, session, turn). Returns true exactly once per key.
func (h *localChatRuntimeHost) claimParkedTurnEdge(kind, sessionID, turnID string) bool {
	if h == nil {
		return false
	}
	key := strings.TrimSpace(kind) + "|" + strings.TrimSpace(sessionID) + "|" + strings.TrimSpace(turnID)
	h.parkedTurnEdgeMu.Lock()
	defer h.parkedTurnEdgeMu.Unlock()
	if h.parkedTurnEdges == nil {
		h.parkedTurnEdges = make(map[string]bool)
	}
	if h.parkedTurnEdges[key] {
		return false
	}
	h.parkedTurnEdges[key] = true
	return true
}

// inFlightLocalChildSessions lists live subagent_spawn children of one root
// session: active identity rows (the registry filter already excludes closed
// rows) whose child session has no terminal lifecycle projection yet. The
// resolver check keeps finished-but-unclosed children out of the list.
func (h *localChatRuntimeHost) inFlightLocalChildSessions(ctx context.Context, sessionID string) []string {
	if h == nil || h.AgentRegistryStore == nil {
		return nil
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	records, err := h.AgentRegistryStore.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{RootSessionID: sessionID})
	if err != nil {
		return nil
	}
	resolver := h.agentSessionObligationResolver()
	seen := make(map[string]struct{}, len(records))
	children := make([]string, 0, len(records))
	for _, record := range records {
		childSessionID := strings.TrimSpace(record.SessionID)
		if childSessionID == "" || childSessionID == sessionID {
			continue
		}
		// subagent_spawn 显式指定 agent_type 时，记录里存的是定义名（general/
		// explore/plan…），只有未指定才回落为 "child"——按 "child" 白名单过滤会
		// 漏掉最常见的带定义子代理（真机 2026-09-30：I9 兜底 0 事件）。改用树
		// 结构判据：depth<=0 排除 root 自身，root/team teammate 不是本会话的
		// 轻量子代理。
		if record.Depth <= 0 {
			continue
		}
		// team 判定同样不能只看 AgentType：team 行写进去的是 mate.Profile，
		// 只有无 profile 才回落成 "team_teammate"（与上面 subagent_spawn 同源的
		// 重载问题）。改用 agentcontrol.IsTeamTeammate() 的结构判据。
		if record.IsRootAgent() || record.IsTeamTeammate() {
			continue
		}
		if root := strings.TrimSpace(record.RootSessionID); root != "" && !strings.EqualFold(root, sessionID) {
			continue
		}
		if _, exists := seen[childSessionID]; exists {
			continue
		}
		if resolver != nil {
			if execution, found, err := resolver.AgentSessionExecution(ctx, childSessionID); err == nil && found && subagentbatch.ExecutionTerminal(execution.Status) {
				continue
			}
		}
		seen[childSessionID] = struct{}{}
		children = append(children, childSessionID)
	}
	return children
}

// signalLocalInFlightChildSessions projects the I9 degraded signal when a
// parent turn ends with live child sessions but no parked-turn record (parking
// unavailable / disabled / raced). Without it the session would show a plain
// "Worked for …" completion while work is still owed. Published only once per
// (session, turn).
func (h *localChatRuntimeHost) signalLocalInFlightChildSessions(ctx context.Context, sessionID, turnID string) {
	if h == nil || h.EventBus == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	turnID = strings.TrimSpace(turnID)
	if h.SubagentBatches != nil && turnID != "" {
		if record, ok, err := h.SubagentBatches.GetTurnSuspension(ctx, sessionID, turnID); err == nil && ok && record != nil {
			// The managed path already expressed the waiting state; no degraded
			// signal is needed.
			return
		}
	}
	children := h.inFlightLocalChildSessions(ctx, sessionID)
	if len(children) == 0 {
		return
	}
	if !h.claimParkedTurnEdge("inflight", sessionID, turnID) {
		return
	}
	h.EventBus.Publish(runtimeevents.Event{
		Type:      runtimeevents.EventSubagentSuspensionUnavailable,
		SessionID: sessionID,
		Payload: map[string]interface{}{
			"parent_session_id": sessionID,
			"root_scope_id":     sessionID,
			"turn_id":           turnID,
			"reason":            localSuspensionUnavailableReasonInFlight,
			"severity":          "warning",
			"child_count":       len(children),
			"child_session_ids": children,
		},
	})
}

// bindLocalInFlightChildSignal subscribes the root session's turn-end event:
// a turn that ends with live child sessions and no parked record must not look
// like a plain completion. This is independent of supervision.turn_end_check
// (that switch only controls whether pending wakes are drained at turn end, not
// whether waiting work is observable).
func (h *localChatRuntimeHost) bindLocalInFlightChildSignal() {
	if h == nil || h.EventBus == nil || h.BaseSession == nil || h.BaseSession.RuntimeSession == nil {
		return
	}
	rootSessionID := strings.TrimSpace(h.BaseSession.RuntimeSession.ID)
	if rootSessionID == "" {
		return
	}
	h.EventBus.SubscribeCancelable(runtimechat.EventSessionEnd, func(event runtimeevents.Event) {
		if event.Type != runtimechat.EventSessionEnd {
			return
		}
		if !strings.EqualFold(strings.TrimSpace(event.SessionID), rootSessionID) {
			return
		}
		turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		h.signalLocalInFlightChildSessions(ctx, rootSessionID, turnID)
	})
}
