package chat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// EC-E7 / EC-C5：挂起 turn 的"放弃"执行器（设计 §6.12 / §6.5）。
//
// 用户中断 parked turn 时没有活动 run 可供取消。这里为每个 obligation 持久化取消
// 请求，然后清理已被用户放弃的逻辑 turn。对仍在运行的 batch，取消请求只是 intent：
// owner 必须等任务 unwind 后才能写 durable terminal。OwnerID 为空也不改变这个约束。
// 返回的 CancellationRequestedBatchIDs 只证明请求已接受，不证明 worker 已退出。
//
// 任一取消请求写入失败即中止并保留 parked 记录，绝不静默丢 obligation。与自动
// settle 路径的差别是，abandon 是用户显式放弃父 turn；账本行缺失意味着没有可发
// 命令的实体，记入 MissingBatchIDs 后继续清理，不把缺行当作自动完成的终态证据。

// SuspendedTurnAbandonResult 报告一次放弃的结果：哪些批次收到了持久化取消请求、
// 哪些本就终态、哪些账本行缺失，以及挂起记录是否已清。
type SuspendedTurnAbandonResult struct {
	TurnID                        string   `json:"turn_id,omitempty"`
	CancellationRequestedBatchIDs []string `json:"cancellation_requested_batch_ids,omitempty"`
	CanceledAgentSessionIDs       []string `json:"canceled_agent_session_ids,omitempty"`
	CanceledTeamIDs               []string `json:"canceled_team_ids,omitempty"`
	AlreadyTerminalBatchIDs       []string `json:"already_terminal_batch_ids,omitempty"`
	MissingBatchIDs               []string `json:"missing_batch_ids,omitempty"`
	Cleared                       bool     `json:"cleared,omitempty"`
}

// SuspendedTurnAbandonHooks lets the host cascade the non-batch obligations of
// a parked turn (`agent_session:` / `team:`) when the user abandons it (ESC /
// interrupt). Batch cancels live in the coordinator; child sessions need the
// host's actor-interrupt channel and teams the host's suspend semantics, so
// both are injected instead of guessed. A nil hook with obligations of that
// kind keeps the parked record (visible, retryable) — never silently drops an
// obligation.
type SuspendedTurnAbandonHooks struct {
	CancelAgentSession func(ctx context.Context, sessionID, reason string) error
	CancelTeam         func(ctx context.Context, teamID, reason string) error
}

// interruptedTurnAbandonBudget bounds the synchronous abandon executed from the
// interrupt path. ESC keeps the highest priority: a slow cascade must not wedge
// the interrupt reply; anything that cannot finish in budget stays on the
// durable record and is retried by the next ESC (idempotent).
const interruptedTurnAbandonBudget = 1200 * time.Millisecond

// AbandonSuspendedTurn 放弃本会话的挂起 turn：为账本内全部 obligation 请求级联取消，
// 然后清掉 §6.12 挂起记录与派生缓存。没有挂起记录时是幂等 no-op（记录已被清 /
// 本会话未接线挂起 ⇒ 只清可能残留的派生缓存）。
func (a *SessionActor) AbandonSuspendedTurn(ctx context.Context, turnID, reason string) (*SuspendedTurnAbandonResult, error) {
	if a == nil {
		return nil, fmt.Errorf("session actor is nil")
	}
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "user interrupt"
	}
	result := &SuspendedTurnAbandonResult{TurnID: turnID}
	record, ok, readErr := a.parkedTurnRecordState(ctx, turnID)
	if readErr != nil {
		// A read failure is not evidence that the parked record was cleared.
		// Keep the cache and the durable obligation untouched so the next
		// interrupt/reconcile attempt can retry after the control plane recovers.
		return nil, fmt.Errorf("abandon parked turn %s: read suspension: %w", turnID, readErr)
	}
	if !ok || record == nil {
		// 没有 durable 挂起记录：可能已被清（resume 收尾 / 上一次放弃），也可能
		// 本会话未接线挂起控制面。两种情况都只需收敛派生缓存。
		a.clearSuspendedTurnID(turnID)
		return result, nil
	}
	coordinator := a.agent.GetSubagentBatchCoordinator()
	if coordinator == nil {
		return nil, fmt.Errorf("abandon parked turn %s: subagent batch coordinator is not configured", turnID)
	}
	store := coordinator.Store()
	if store == nil {
		return nil, fmt.Errorf("abandon parked turn %s: subagent batch store is not configured", turnID)
	}
	for _, batchID := range record.ObligationBatchIDs() {
		batch, err := store.GetBatch(ctx, batchID)
		if err != nil {
			return nil, fmt.Errorf("abandon parked turn %s: read obligation %s: %w", turnID, batchID, err)
		}
		if batch == nil {
			result.MissingBatchIDs = append(result.MissingBatchIDs, batchID)
			continue
		}
		if batch.Status.Terminal() {
			result.AlreadyTerminalBatchIDs = append(result.AlreadyTerminalBatchIDs, batchID)
			continue
		}
		if err := coordinator.Cancel(ctx, batchID, reason); err != nil {
			// 保留挂起记录：下一次收尾/中断会重试，绝不在部分取消后清记录。
			return nil, fmt.Errorf("abandon parked turn %s: cancel obligation %s: %w", turnID, batchID, err)
		}
		result.CancellationRequestedBatchIDs = append(result.CancellationRequestedBatchIDs, batchID)
	}
	// U2 收敛兜底：账本 obligation 列表可能缺少本 turn 派发但尚未追加的批次，
	// 所以也按 parent+turn 持久化取消请求。活跃 worker 仍负责 unwind 和终态写入。
	if sessionID := strings.TrimSpace(record.SessionID); sessionID != "" {
		if _, sweepErr := coordinator.CancelOwnedForParent(ctx, sessionID, turnID, reason); sweepErr != nil {
			return nil, fmt.Errorf("abandon parked turn %s: converge owned executions: %w", turnID, sweepErr)
		}
	} else if sessionID := strings.TrimSpace(a.id); sessionID != "" {
		if _, sweepErr := coordinator.CancelOwnedForParent(ctx, sessionID, turnID, reason); sweepErr != nil {
			return nil, fmt.Errorf("abandon parked turn %s: converge owned executions: %w", turnID, sweepErr)
		}
	}
	for _, sessionID := range record.ObligationAgentSessionIDs() {
		if a.abandonHooks.CancelAgentSession == nil {
			return nil, fmt.Errorf("abandon parked turn %s: cancel agent session %s: control hook is not configured", turnID, sessionID)
		}
		if err := a.abandonHooks.CancelAgentSession(ctx, sessionID, reason); err != nil {
			// 保留挂起记录：下一次中断/放弃会重试（幂等），绝不在部分取消后清记录。
			return nil, fmt.Errorf("abandon parked turn %s: cancel agent session %s: %w", turnID, sessionID, err)
		}
		result.CanceledAgentSessionIDs = append(result.CanceledAgentSessionIDs, sessionID)
	}
	for _, teamID := range record.ObligationTeamIDs() {
		if a.abandonHooks.CancelTeam == nil {
			return nil, fmt.Errorf("abandon parked turn %s: cancel team %s: control hook is not configured", turnID, teamID)
		}
		if err := a.abandonHooks.CancelTeam(ctx, teamID, reason); err != nil {
			return nil, fmt.Errorf("abandon parked turn %s: cancel team %s: %w", turnID, teamID, err)
		}
		result.CanceledTeamIDs = append(result.CanceledTeamIDs, teamID)
	}
	cleared, err := subagentbatch.ClearTurnSuspensionIfMatch(ctx, store, record)
	if err != nil {
		return nil, fmt.Errorf("abandon parked turn %s: clear suspension: %w", turnID, err)
	}
	if !cleared {
		return nil, fmt.Errorf("abandon parked turn %s: clear suspension: identity changed before cleanup", turnID)
	}
	result.Cleared = true
	a.clearSuspendedTurnID(turnID)
	return result, nil
}

// abandonSuspendedTurnOnInterrupt resolves which parked turn an interrupt must
// abandon and runs the cascade. Resolution order mirrors `suspendedTurnID`
// (actor_resume_episode.go): in-memory cache first, then a read-only durable
// read-back for a cold cache (actor rebuilt / process restarted), and only then
// the interrupted run's turn id. The durable read-back matters most for the
// EC-E7 shape — a parked turn has no run at all, so `run` is nil there.
// Returns the abandoned turn id (empty when there was nothing to abandon) plus a
// degradation error that must stay visible without failing the interrupt itself.
func (a *SessionActor) abandonSuspendedTurnOnInterrupt(
	ctx context.Context,
	run *sessionRunControl,
	targetTurnID string,
) (string, *SuspendedTurnAbandonResult, error) {
	if a == nil {
		return "", nil, nil
	}
	targetTurnID = strings.TrimSpace(targetTurnID)
	turnID := strings.TrimSpace(a.cachedSuspendedTurnID())
	if turnID == "" {
		var err error
		turnID, err = a.durableSuspendedTurnIDState(ctx)
		if err != nil {
			// Do not fall back to the interrupted run: when the runtime-state
			// read failed there may still be a different parked turn whose
			// identity is unknown to this actor.
			return "", nil, fmt.Errorf("resolve parked turn for interrupt: %w", err)
		}
		turnID = strings.TrimSpace(turnID)
	}
	// A target-specific stop may only abandon the exact parked turn it names.
	// It must never fall back to the interrupted run or to whichever parked
	// record happens to exist for the session.
	if targetTurnID != "" && turnID != targetTurnID {
		return "", nil, nil
	}
	if targetTurnID == "" && turnID == "" && run != nil {
		turnID = strings.TrimSpace(run.turnID)
	}
	if turnID == "" {
		return "", nil, nil
	}
	result, err := a.AbandonSuspendedTurn(ctx, turnID, "user interrupt")
	if err != nil {
		return turnID, nil, err
	}
	if result == nil || !result.Cleared {
		return "", nil, nil
	}
	return result.TurnID, result, nil
}
