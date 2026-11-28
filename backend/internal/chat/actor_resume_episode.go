package chat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// C3-7 / AC-P2-7a：挂起 turn 的"新 episode"语义（设计 §6.15 / §6.12）。
//
// 托管 turn（父派发 durable background obligations 后收尾）在账本终态之前处于
// **挂起态**：turn 没有结束，只是没有正在执行的 run。此时到达的 steer（用户输入 /
// subagent_input / continue / wake resume）不是"新 turn"，而是**同一 turn 的新
// episode**：
//
//   - `turn_id` 复用挂起 turn 的 id（"resume 复用同一 turn"，与 AC-P1-1a 同口径）；
//   - 用户输入就是本 episode 的 prompt ⇒ 天然置顶，无需改写历史（设计 §6.15）；
//   - 不触碰 supervision 账本：episode 的投递不经过账本写路径，因此
//     `progress_seq` / 延长计数 / stall 判定逐字段不变（AC-P2-7c）。
//
// 唯一事实来源是 durable batch 控制面上的 §6.12 挂起记录；RuntimeState 里的
// SuspendedTurnID 只是缓存，每次使用前都回查记录，记录明确消失才停止复用。
// 未接线/非 durable 可以按未挂起处理；durable 读错误必须保留缓存并向提交方
// 暴露，绝不能静默拆出一个新 turn。

// nextTurnIDChecked 为一次新提交选择 turn_id：挂起态复用挂起 turn 的 id（新
// episode），否则新开 turn。durable suspension / runtime-state 的读取错误必须
// 传播给提交方；否则一次短暂的控制面故障就会把同一 parked turn 静默拆成新
// turn，既绕过 obligation 账本又让后续 wake 找不到目标。
func (a *SessionActor) nextTurnIDChecked(ctx context.Context) (string, error) {
	if suspended, err := a.suspendedTurnIDState(ctx); err != nil {
		return "", fmt.Errorf("resolve suspended turn: %w", err)
	} else if suspended != "" {
		return suspended, nil
	}
	if turnID, err := a.reconcileFinalizingTurnState(ctx); err != nil {
		return "", err
	} else if turnID != "" {
		return turnID, nil
	}
	if requested := strings.TrimSpace(agent.TurnIDFromContext(ctx)); requested != "" {
		return requested, nil
	}
	return "turn_" + uuid.NewString(), nil
}

// reconcileFinalizingTurnState repairs the only state that may remain after a
// run tail failed closed on a suspension read error. It never infers a resume
// from idle/stopped alone:
//
//   - a durable suspension read error remains retryable;
//   - a positively read suspension restores PARKED with its durable episode;
//   - a positively absent suspension permits FINALIZED only when the current
//     turn already carries an episode identity.
//
// Keeping this recovery at the turn-id admission boundary prevents a later
// prompt from silently minting a fresh turn while the previous logical turn is
// still in FINALIZING.
func (a *SessionActor) reconcileFinalizingTurnState(ctx context.Context) (string, error) {
	if a == nil {
		return "", nil
	}
	state := a.stateWithoutToolSurfaces()
	if state == nil || state.TurnPhase != ParentTurnPhaseFinalizing ||
		strings.TrimSpace(state.CurrentTurnID) == "" {
		return "", nil
	}
	turnID := strings.TrimSpace(state.CurrentTurnID)
	if state.Summary().statusBusy() {
		return "", fmt.Errorf("turn %s is still finalizing", turnID)
	}
	record, ok, err := a.parkedTurnRecordState(ctx, turnID)
	if err != nil {
		return "", fmt.Errorf("retry finalization for turn %s: %w", turnID, err)
	}
	if ok && record != nil {
		episodeID := strings.TrimSpace(record.EpisodeID)
		if episodeID == "" {
			return "", fmt.Errorf("retry finalization for turn %s: suspension has no episode identity", turnID)
		}
		if currentEpisode := strings.TrimSpace(state.CurrentEpisodeID); currentEpisode != "" &&
			currentEpisode != episodeID {
			return "", fmt.Errorf("retry finalization for turn %s: episode mismatch current=%s suspended=%s",
				turnID, currentEpisode, episodeID)
		}
		if err := a.updateStateConvergent(context.Background(), func(runtimeState *RuntimeState) error {
			if strings.TrimSpace(runtimeState.CurrentTurnID) != turnID ||
				runtimeState.TurnPhase != ParentTurnPhaseFinalizing {
				return nil
			}
			runtimeState.Status = SessionIdle
			runtimeState.CurrentTurnID = ""
			runtimeState.CurrentEpisodeID = ""
			runtimeState.SuspendedTurnID = turnID
			runtimeState.SuspendedEpisodeID = episodeID
			runtimeState.TurnPhase = ParentTurnPhaseParked
			runtimeState.CurrentRunMeta = nil
			runtimeState.UpdatedAt = time.Now().UTC()
			return nil
		}); err != nil {
			return "", fmt.Errorf("restore parked turn %s after finalization retry: %w", turnID, err)
		}
		return turnID, nil
	}
	episodeID := strings.TrimSpace(state.CurrentEpisodeID)
	if episodeID == "" {
		return "", fmt.Errorf("retry finalization for turn %s: current episode identity is missing", turnID)
	}
	if err := a.updateStateConvergent(context.Background(), func(runtimeState *RuntimeState) error {
		if strings.TrimSpace(runtimeState.CurrentTurnID) != turnID ||
			runtimeState.TurnPhase != ParentTurnPhaseFinalizing {
			return nil
		}
		runtimeState.Status = SessionIdle
		runtimeState.CurrentTurnID = ""
		runtimeState.CurrentEpisodeID = ""
		runtimeState.SuspendedTurnID = ""
		runtimeState.SuspendedEpisodeID = ""
		runtimeState.TurnPhase = ParentTurnPhaseFinalized
		runtimeState.FinalizedTurnID = turnID
		runtimeState.FinalizedEpisodeID = episodeID
		runtimeState.CurrentRunMeta = nil
		runtimeState.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		return "", fmt.Errorf("finalize turn %s after suspension absence was confirmed: %w", turnID, err)
	}
	return "", nil
}

// nextTurnID is retained as a small compatibility helper for package-local
// callers/tests. Production command handlers use nextTurnIDChecked so an
// unreadable suspension cannot be mistaken for an absent one.
func (a *SessionActor) nextTurnID(ctx context.Context) string {
	turnID, err := a.nextTurnIDChecked(ctx)
	if err == nil && strings.TrimSpace(turnID) != "" {
		return turnID
	}
	if requested := strings.TrimSpace(agent.TurnIDFromContext(ctx)); requested != "" {
		return requested
	}
	return "turn_" + uuid.NewString()
}

// episodeIDForTurn returns the logical episode a new run belongs to. A parked
// turn keeps the episode recorded when it parked; everything else starts a new
// episode. Legacy suspension rows without an episode are upgraded once here so
// later settlement wakes can carry a stable identity, while any wake already
// persisted without one remains stale and non-resumable.
func (a *SessionActor) episodeIDForTurn(ctx context.Context, turnID string) string {
	episodeID, err := a.episodeIDForTurnChecked(ctx, turnID)
	if err == nil && strings.TrimSpace(episodeID) != "" {
		return episodeID
	}
	return "ep_" + uuid.NewString()
}

// episodeIDForTurnChecked is the error-aware counterpart used by command
// admission. A parked turn's episode is part of its durable identity; on a
// suspension read failure it is unsafe to mint a replacement episode.
func (a *SessionActor) episodeIDForTurnChecked(ctx context.Context, turnID string) (string, error) {
	if a == nil {
		return "", nil
	}
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		return "ep_" + uuid.NewString(), nil
	}
	unlock := subagentbatch.LockTurnSuspensionMutation(a.id, turnID)
	defer unlock()
	if state := a.stateWithoutToolSurfaces(); state != nil {
		if strings.TrimSpace(state.CurrentTurnID) == turnID {
			if episodeID := strings.TrimSpace(state.CurrentEpisodeID); episodeID != "" {
				return episodeID, nil
			}
		}
		if strings.TrimSpace(state.SuspendedTurnID) == turnID {
			if episodeID := strings.TrimSpace(state.SuspendedEpisodeID); episodeID != "" {
				return episodeID, nil
			}
		}
	}
	record, ok, err := a.parkedTurnRecordState(ctx, turnID)
	if err != nil {
		return "", err
	}
	if ok && record != nil {
		if episodeID := strings.TrimSpace(record.EpisodeID); episodeID != "" {
			return episodeID, nil
		}
		episodeID := "ep_" + uuid.NewString()
		record.EpisodeID = episodeID
		if err := a.parkParkedTurnRecord(ctx, record); err == nil {
			return episodeID, nil
		} else {
			return "", fmt.Errorf("upgrade parked turn %s episode: %w", turnID, err)
		}
	}
	return "ep_" + uuid.NewString(), nil
}

// parkParkedTurnRecord writes a suspension record through the same durable
// store the dispatch path uses. It is a small adapter so actor-side episode
// migration does not duplicate coordinator lookup logic.
func (a *SessionActor) parkParkedTurnRecord(ctx context.Context, record *subagentbatch.TurnSuspension) error {
	if a == nil || a.agent == nil || record == nil {
		return nil
	}
	coordinator := a.agent.GetSubagentBatchCoordinator()
	if coordinator == nil {
		return nil
	}
	store := coordinator.Store()
	if store == nil || !store.IsDurable() {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	applied, err := subagentbatch.ParkTurnSuspensionVersioned(ctx, store, record)
	if err != nil {
		return err
	}
	if !applied {
		return fmt.Errorf("parked turn %s/%s changed before write", record.SessionID, record.TurnID)
	}
	return nil
}

// suspendedTurnIDState 返回本会话当前可续跑的挂起 turn_id。返回的 turn_id
// 在 readErr != nil 时仍是缓存中的候选身份，供调用方保留，不得当成已经验证的
// durable record。
func (a *SessionActor) suspendedTurnIDState(ctx context.Context) (turnID string, readErr error) {
	if a == nil {
		return "", nil
	}
	candidate := strings.TrimSpace(a.cachedSuspendedTurnID())
	if candidate == "" {
		// 冷启动（actor 重建 / 本进程首次提交，内存缓存尚为空）：durable 状态里
		// 可能留着上一次 run 收尾写下的挂起 turn。只读回查一次；命中后补进内存
		// 缓存，本回合的收尾与持久化就仍带着这个 turn_id（重启续跑，AC-P1-1a）。
		var err error
		candidate, err = a.durableSuspendedTurnIDState(ctx)
		if err != nil {
			return "", err
		}
		candidate = strings.TrimSpace(candidate)
		if candidate != "" {
			a.adoptSuspendedTurnID(ctx, candidate)
		}
	}
	if candidate == "" {
		return "", nil
	}
	_, ok, err := a.parkedTurnRecordState(ctx, candidate)
	if err != nil {
		// Preserve the cached identity. Clearing it would make a transient
		// control-plane outage look like an explicit resume/clear.
		return candidate, err
	}
	if !ok {
		// 记录已被清（resume 收尾 / 放弃）：停止复用并清掉缓存，避免 turn_id 被
		// 永久粘住（EC-E1"turn 永不结束"的防线之一）。
		a.clearSuspendedTurnID(candidate)
		return "", nil
	}
	return candidate, nil
}

// suspendedTurnID is retained for read-only package-local callers. Command
// admission uses suspendedTurnIDState through nextTurnIDChecked.
func (a *SessionActor) suspendedTurnID(ctx context.Context) string {
	turnID, _ := a.suspendedTurnIDState(ctx)
	return turnID
}

// cachedSuspendedTurnID 读内存缓存里的挂起 turn_id（克隆，不持锁返回）。
func (a *SessionActor) cachedSuspendedTurnID() string {
	state := a.stateWithoutToolSurfaces()
	if state == nil {
		return ""
	}
	return state.SuspendedTurnID
}

// durableSuspendedTurnIDState 只读地回查一次持久化状态里的挂起缓存：不安装
// 状态、不落盘，并保留读取错误。
func (a *SessionActor) durableSuspendedTurnIDState(ctx context.Context) (string, error) {
	if a == nil || a.stateStore == nil {
		return "", nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	state, err := a.stateStore.LoadState(ctx, a.id)
	if err != nil {
		return "", err
	}
	if state == nil {
		return "", nil
	}
	return state.SuspendedTurnID, nil
}

// durableSuspendedTurnID is retained for the interrupt fallback and old
// package-local callers. New recovery code must use the error-aware helper.
func (a *SessionActor) durableSuspendedTurnID(ctx context.Context) string {
	turnID, _ := a.durableSuspendedTurnIDState(ctx)
	return turnID
}

// adoptSuspendedTurnID 把 durable 里读到的挂起 turn 补进内存缓存（仅当缓存仍为空，
// 收敛写：并发路径已经写入的值不会被覆盖）。
func (a *SessionActor) adoptSuspendedTurnID(ctx context.Context, turnID string) {
	turnID = strings.TrimSpace(turnID)
	if a == nil || turnID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = a.updateStateConvergent(ctx, func(state *RuntimeState) error {
		if strings.TrimSpace(state.SuspendedTurnID) != "" {
			return nil
		}
		state.SuspendedTurnID = turnID
		state.UpdatedAt = time.Now().UTC()
		return nil
	})
}

// turnSuspended 回查 durable batch 控制面：该 turn 是否仍有 §6.12 挂起记录。
// 仅供兼容性只读调用；需要区分读错误的路径使用 parkedTurnRecordState。
func (a *SessionActor) turnSuspended(ctx context.Context, turnID string) bool {
	return a.parkedTurnRecord(ctx, turnID) != nil
}

// parkedTurnRecord 读取本会话在 durable batch 控制面上的 §6.12 挂起记录。
// 这是兼容性只读包装；读错误由 parkedTurnRecordState 保留给安全路径。
func (a *SessionActor) parkedTurnRecord(ctx context.Context, turnID string) *subagentbatch.TurnSuspension {
	record, _, _ := a.parkedTurnRecordState(ctx, turnID)
	return record
}

// parkedTurnRecordState is the error-aware read used by the finalization gate.
// A read failure must not be interpreted as "no suspension": that would let a
// logical turn finalize while a required obligation may still be running.
func (a *SessionActor) parkedTurnRecordState(ctx context.Context, turnID string) (*subagentbatch.TurnSuspension, bool, error) {
	turnID = strings.TrimSpace(turnID)
	if a == nil || a.agent == nil || turnID == "" {
		return nil, false, nil
	}
	coordinator := a.agent.GetSubagentBatchCoordinator()
	if coordinator == nil {
		return nil, false, nil
	}
	store := coordinator.Store()
	if store == nil || !store.IsDurable() {
		return nil, false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	record, ok, err := store.GetTurnSuspension(ctx, a.id, turnID)
	if err != nil {
		return nil, false, err
	}
	if !ok || record == nil {
		return nil, false, nil
	}
	return record, true, nil
}

// syncSuspendedTurnStateChecked returns the parked turn and its episode. A
// legacy record without an episode is upgraded from the run that just parked
// it, so a newly written settlement wake can carry the same identity.
//
// The error is intentionally part of the result: a read failure is neither an
// absent suspension nor a terminal obligation. Callers at a finalization
// boundary must retain the logical turn in FINALIZING and retry instead of
// synthesizing a parked identity or finalizing on an unknown ledger.
func (a *SessionActor) syncSuspendedTurnStateChecked(ctx context.Context, turnID, fallbackEpisode string) (string, string, error) {
	turnID = strings.TrimSpace(turnID)
	unlock := subagentbatch.LockTurnSuspensionMutation(a.id, turnID)
	defer unlock()
	record, ok, err := a.parkedTurnRecordState(ctx, turnID)
	if err != nil {
		return "", "", err
	}
	if !ok || record == nil {
		return "", "", nil
	}
	episodeID := strings.TrimSpace(record.EpisodeID)
	if episodeID == "" {
		episodeID = strings.TrimSpace(fallbackEpisode)
		if episodeID == "" {
			return "", "", fmt.Errorf("suspension %s has no episode identity", turnID)
		}
		record.EpisodeID = episodeID
		if err := a.parkParkedTurnRecord(ctx, record); err != nil {
			return "", "", fmt.Errorf("upgrade suspension %s episode: %w", turnID, err)
		}
	}
	if strings.TrimSpace(record.TurnID) == "" {
		return strings.TrimSpace(turnID), episodeID, nil
	}
	return strings.TrimSpace(record.TurnID), episodeID, nil
}

// syncSuspendedTurnState is retained for package-local compatibility. The
// finalization gate uses syncSuspendedTurnStateChecked so a durable read error
// cannot be mistaken for a real parked record.
func (a *SessionActor) syncSuspendedTurnState(ctx context.Context, turnID, fallbackEpisode string) (string, string) {
	suspendedTurnID, episodeID, err := a.syncSuspendedTurnStateChecked(ctx, turnID, fallbackEpisode)
	if err != nil {
		// Preserve the old conservative projection for legacy callers: an
		// unreadable ledger keeps the logical turn open. New safety-critical
		// callers must inspect the error-aware helper instead of using these
		// fallback identities as durable evidence.
		return strings.TrimSpace(turnID), strings.TrimSpace(fallbackEpisode)
	}
	return suspendedTurnID, episodeID
}

// clearSuspendedTurnID 清掉派生缓存（仅当缓存值仍等于已知失效值时写状态）。
func (a *SessionActor) clearSuspendedTurnID(stale string) {
	if a == nil {
		return
	}
	stale = strings.TrimSpace(stale)
	if stale == "" {
		return
	}
	_ = a.updateStateConvergent(context.Background(), func(state *RuntimeState) error {
		if strings.TrimSpace(state.SuspendedTurnID) != stale {
			return nil
		}
		state.SuspendedTurnID = ""
		state.UpdatedAt = time.Now().UTC()
		return nil
	})
}
