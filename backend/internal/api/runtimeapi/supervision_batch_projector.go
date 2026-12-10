package runtimeapi

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// apiBatchLifecycleProjector 是 API 宿主的 subagent_spawn_batch 终态桥，与 CLI 的
// localSubagentBatchLifecycleProjector 同语义：agent 包不依赖 supervision，由
// 宿主把 host-neutral 的 BatchTerminalLifecycle 翻成 durable 生命周期通知，
// 再给 wake consumer 一个可运行转换点。
//
// 缺口背景（2026-09-16）：API 宿主此前只装 subagent scheduler，不装 lifecycle
// projector，也不 drain wake。后台 batch 终态（失败/超时/孤儿/干净完成）因此只
// 留在 agent 包内部：supervision store 没有行、digest/preflight 没有内容、父
// 会话也收不到唤醒 ⇒ runtime-server 上的父/leader agent 永远等不到"batch 结束"
// 的汇报点（CLI 早已具备）。本桥把该对等能力补到 API 路径。
//
// 投影之后按 agents.autoCloseCompleted 收敛已完成的子会话（P1-C 方案 C，见
// supervision_autoclose.go）：策略默认 off，此时该调用不产生任何写入，宿主行为
// 与仅投影时逐字节一致。
func (h *Handler) apiBatchLifecycleProjector() agent.BatchLifecycleProjector {
	return func(ctx context.Context, terminal agent.BatchTerminalLifecycle) error {
		store := h.getSupervisionStore()
		if store == nil {
			return fmt.Errorf("api supervision control plane is not configured")
		}
		if ctx == nil {
			ctx = context.Background()
		}
		rootScopeID := strings.TrimSpace(terminal.RootScopeID)
		if rootScopeID == "" {
			rootScopeID = strings.TrimSpace(terminal.ParentSessionID)
		}
		parentSessionID := strings.TrimSpace(terminal.ParentSessionID)
		batchID := strings.TrimSpace(terminal.BatchID)
		if rootScopeID == "" || parentSessionID == "" || batchID == "" {
			return fmt.Errorf("subagent batch lifecycle requires root, parent and batch ids")
		}

		severity := supervision.SeverityInfo
		supervisionState := supervision.SupervisionTerminated
		resolution := supervision.ResolutionClosed
		recommended := string(supervision.ActionInspect)
		reason := fmt.Sprintf("subagent batch %s finished with status %s (%d/%d completed)",
			batchID, terminal.Status, terminal.CompletedCount, terminal.TaskCount)
		// The terminal disposition is derived from the one shared execution
		// vocabulary, never from status-string equality at this call site.
		switch subagentbatch.ExecutionStatusFromBatch(terminal.Status) {
		case subagentbatch.ExecutionFailed:
			// 与 CLI 宿主同语义（2026-09-26 真机）：终态失败不是 blocked
			// （blocked = 等外部裁决），用 terminated；critical + unresolved
			// 保证失败仍进入父代理的必读清单。
			severity = supervision.SeverityCritical
			supervisionState = supervision.SupervisionTerminated
			resolution = supervision.ResolutionUnresolved
		case subagentbatch.ExecutionTimedOut:
			severity = supervision.SeverityCritical
			supervisionState = supervision.SupervisionTimedOut
			resolution = supervision.ResolutionUnresolved
			recommended = string(supervision.ActionCancel)
		case subagentbatch.ExecutionOrphaned:
			severity = supervision.SeverityCritical
			supervisionState = supervision.SupervisionOrphaned
			resolution = supervision.ResolutionUnresolved
			recommended = string(supervision.ActionCancel)
		case subagentbatch.ExecutionCanceled:
			severity = supervision.SeverityWarning
		default:
			// P1-C：干净完成的 batch 推荐"收敛"（模型用 subagent_close 关闭已结束
			// 的子会话）。该行本身 resolution=closed，evaluator 对已关闭行只允许
			// inspect（plan §4.1.1），所以这里给的是模型面提示，而不是让模型对
			// 终态行发 control 动作。
			if terminal.FailedCount == 0 && terminal.TimedOutCount == 0 {
				recommended = string(supervision.ActionClose)
			}
		}
		if strings.TrimSpace(terminal.Error) != "" {
			reason += ": " + strings.TrimSpace(terminal.Error)
		}

		notification, err := supervision.ProjectLifecycleWithCriticalDelivery(ctx, store, supervision.LifecycleProjection{
			RootScopeID:           rootScopeID,
			TargetParentSessionID: parentSessionID,
			SubjectKind:           supervision.SubjectAgentRun,
			SubjectID:             batchID,
			SubjectVersion:        terminal.SubjectVersion,
			EventType:             terminal.EventType,
			Severity:              severity,
			SupervisionState:      supervisionState,
			Reason:                reason,
			RecommendedAction:     recommended,
			AllowedActions:        []string{string(supervision.ActionInspect), string(supervision.ActionCancel), string(supervision.ActionClose)},
			ResolutionState:       resolution,
			TurnID:                strings.TrimSpace(terminal.ParentTurnID),
			FinalizationPolicy:    "required",
		}, h.deliverCriticalLifecycle)
		if err != nil {
			return err
		}

		// 子代理终态失败/超时/孤儿的操作者可见性（与 CLI 宿主同口径，
		// docs/gateway/08-notifications.md §3 的失败行）：父会话稍后会被 wake
		// 唤醒处理，但控制台在此之前就应看到 error 徽标与高优先通知。
		if severity == supervision.SeverityCritical {
			h.markGatewaySubagentFailure(parentSessionID)
		}

		// §6.12 成功批次缺边修复（与 CLI localSubagentBatchLifecycleProjector
		// 同口径）：成功/警告终态没有 lifecycle wake，父会话的挂起记录只会在
		// run 边界结清——没有这笔结算 wake，父会话即使空闲也不会再起 run，
		// 永久停在 "Waiting for subagents"。谓词只在全部义务终态时排 wake。
		if !supervision.LifecycleWakeScheduled(notification) {
			_, _ = supervision.NudgeSession(ctx, supervision.TurnResumeHost{
				Batches:       h.getSubagentBatchStore(),
				Resolvers:     h.obligationResolvers(),
				RootScopeID:   rootScopeID,
				PartialReport: h.deliverPartialReport,
				InjectResume:  h.turnResumeInjector(),
				Runnable:      h.turnResumeRunnable(),
			}, parentSessionID)
		}

		// P1-C 方案 C：batch 终态投影之后按策略收敛已完成的子会话（默认 off
		// 时该调用不产生任何投影/动作）。
		h.apiConvergeTerminalBatchChildren(ctx, terminal)

		// This projector can run on a child actor's terminal stack. Persist the
		// lifecycle edge first, then enqueue parent admission outside the
		// publisher; busy/budget deferrals remain durable.
		h.requestSupervisedWakeDrain(rootScopeID, parentSessionID)
		return nil
	}
}

// reconcileParkedTurnSettlement repairs the dispatch-before-park ordering
// window for loop-owned suspensions. A batch/team/job can become terminal
// before the parent writes its TurnSuspension row; its terminal projector then
// has no durable wake target. Once the row exists, re-run the strict durable
// settlement predicate and let the shared wake consumer decide whether the
// parent is runnable.
func (h *Handler) reconcileParkedTurnSettlement(ctx context.Context, record *subagentbatch.TurnSuspension) error {
	if h == nil || record == nil {
		return nil
	}
	service := supervision.TurnResumeService{Host: supervision.TurnResumeHost{
		Batches:       h.getSubagentBatchStore(),
		Resolvers:     h.obligationResolvers(),
		Drain:         h.requestSupervisedWakeDrain,
		PartialReport: h.deliverPartialReport,
		InjectResume:  h.turnResumeInjector(),
		Runnable:      h.turnResumeRunnable(),
		// Converge the RuntimeState cache from the same durable record without
		// blocking the spawn/terminal stack. The worker is stopped before the hub.
		Observe: h.enqueueParkedStateRepair,
	}}
	_, err := service.Nudge(ctx, record.SessionID, record.TurnID)
	return err
}

// drainSupervisedParentWake 是 API 宿主的 wake 投递入口：与控制器
// sessionAgentController.wakeSupervisedParent 共用同一个 consumer 实现，避免
// batch 终态与 approval 事件走两套 admission 语义。
func (h *Handler) drainSupervisedParentWake(ctx context.Context, rootScopeID, parentSessionID string) error {
	return h.drainSupervisedParentWakeForTeam(ctx, rootScopeID, parentSessionID, "")
}

func (h *Handler) drainSupervisedParentWakeForTeam(ctx context.Context, rootScopeID, parentSessionID, parentTeamID string) error {
	if h == nil {
		return nil
	}
	consumer := h.supervisionResumeDispatcher()
	if consumer == nil {
		return nil
	}
	return consumer.MaybeWakeParent(ctx, parentSessionID, parentTeamID, rootScopeID)
}

// supervisionResumeDispatcher 是 API 宿主唯一的 wake consumer 构造点（batch 终态桥
// 与 sessionAgentController 都委托到它）。runnable 门（actor 存在且不忙）与投递
// 路径（SubmitPromptAsync 入队，不阻塞整个父 turn）必须两处一致，否则 batch
// 终态可能绕过父会话 admission 直接起 turn。
//
// consumer 按 scheduler 指针缓存并复用（同 CLI 的 host.supervisionWake）：投递
// 实现只有一份，宿主/测试可以覆盖 handler.supervisionWake 来断言投递次数；
// scheduler 被替换时（Wakes 指针变了）自动重建，避免旧 consumer 继续用旧限流。
func (h *Handler) supervisionResumeDispatcher() *supervision.ResumeDispatcher {
	if h == nil {
		return nil
	}
	h.supervisionWakeMu.Lock()
	defer h.supervisionWakeMu.Unlock()
	if h.supervisionWake != nil {
		return h.supervisionWake
	}
	h.supervisionWake = &supervision.ResumeDispatcher{
		NudgeParent: func(ctx context.Context, parentSessionID, rootScopeID string) (bool, error) {
			batches := h.getSubagentBatchStore()
			if batches == nil {
				return false, nil
			}
			return supervision.NudgeParentParked(ctx, supervision.TurnResumeHost{
				Batches:       batches,
				Resolvers:     h.obligationResolvers(),
				RootScopeID:   rootScopeID,
				PartialReport: h.deliverPartialReport,
				InjectResume:  h.turnResumeInjector(),
				Runnable:      h.turnResumeRunnable(),
			}, parentSessionID)
		},
		// A6：与 CLI 宿主同口径——resume 先过同一套门控（MaxConcurrent /
		// MaxDepth）。瞬时容量（槽位占满）⇒ 排队 + 位次，不丢 wake；静态策略
		//（深度越界）不可恢复，禁止排队，改为放行 + digest 的 resume_gate 行
		// 显式告知本回合不得再派发。
		// A late suspension can be durable after the run exposed finalized/idle
		// state; the durable snapshot is the authority. AdoptSuspension still
		// refuses while the durable status is genuinely busy.
		// A late suspension can be durable after the run exposed finalized/idle
		// state; the durable snapshot is the authority. AdoptSuspension still
		// refuses while the durable status is genuinely busy.
		Runnable: func(ctx context.Context, _, parentSessionID, _ string) bool {
			actor := h.apiSessionActor(parentSessionID)
			if actor != nil {
				if state, ok := actor.StateSummary(); ok && state.AcceptsResume() {
					return true
				}
			}
			snapshot, err := h.apiParentTurnSnapshot(ctx, parentSessionID)
			if err != nil || snapshot == nil {
				return false
			}
			return snapshot.Phase == supervision.ParentTurnParked
		},
		Deliver: func(ctx context.Context, parentSessionID, _ string, _ *supervision.Digest, _ []string) error {
			return h.submitSupervisionWakePrompt(ctx, parentSessionID, supervision.AutoWakePrompt, nil)
		},
		// C2-1（改动 #4）/ G2：wake 升级为 resume——投递的不再是"去看摘要"的固定
		// 提示，而是同一 turn 的 resume 上下文（turn_id + rollup + I1 终局判据 +
		// 可用动作清单，见 ResumePrompt）。resume 为 nil（投影未接线）时
		// AutoWakePromptFor 逐字节回落 AutoWakePrompt，接线本身不改变旧行为。
		DeliverResume: func(ctx context.Context, parentSessionID, _ string, _ *supervision.Digest, _ []string, resume *supervision.ResumeContext) error {
			prompt, resultsReady := h.apiSupervisionResumePrompt(ctx, parentSessionID, resume)
			receipt := supervision.CaptureResumeResultsReceipt(parentSessionID, resume, resultsReady)
			return h.submitSupervisionWakePrompt(ctx, parentSessionID, prompt, func() error {
				if receipt == nil {
					return nil
				}
				// The durable prompt receipt proves that the terminal batch
				// summaries/artifacts crossed the actor boundary. It does not
				// mean the parent turn has finalized.
				sessionID, turnID, episodeID, settlementID := receipt.Identity()
				_, err := h.markTurnResultsConsumed(
					ctx, sessionID, turnID, episodeID, settlementID,
				)
				return err
			})
		},
		// G3：挂起 → 恢复的对外闭环。投递成功后把 §6.8 的 turn.resumed 发到宿主
		// 事件总线（A+D 契约：落盘 + 回合末尾巴帧），UI/审计据此结束"托管中"表达；
		// 投递失败不发（wake 仍在 durable 队列里，播报会与事实相反）。
	}
	return h.supervisionWake
}

// markTurnResultsConsumed closes the durable synthesis gate for the API host.
// Durable receipts must carry the exact episode/settlement identity captured by
// the accepted resume. A missing identity is never upgraded from the current
// parked row, because that would let an old receipt consume a newer episode.
//
// A stale receipt keeps the gate closed and publishes turn.results_receipt_missed.
// An episode-only fallback is unsafe: the episode can gain newer obligations.
func (h *Handler) markTurnResultsConsumed(
	ctx context.Context,
	parentSessionID, turnID, episodeID, settlementIdentity string,
) (bool, error) {
	if h == nil {
		return false, nil
	}
	store := h.getSubagentBatchStore()
	if store == nil || !store.IsDurable() {
		return false, nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	turnID = strings.TrimSpace(turnID)
	episodeID = strings.TrimSpace(episodeID)
	settlementIdentity = strings.TrimSpace(settlementIdentity)
	if parentSessionID == "" || turnID == "" || episodeID == "" || settlementIdentity == "" {
		return false, fmt.Errorf("cannot mark turn results consumed without session, turn, episode and settlement identity")
	}
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}
	markCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	matched, err := subagentbatch.MarkTurnResultsConsumedForSettlementIdentity(
		markCtx,
		store,
		parentSessionID,
		turnID,
		episodeID,
		settlementIdentity,
	)
	if err != nil {
		return false, fmt.Errorf("mark turn results consumed (%s/%s): %w", parentSessionID, turnID, err)
	}
	if matched {
		return true, nil
	}
	h.reportTurnResultsReceiptMiss(markCtx, store, parentSessionID, turnID, episodeID, settlementIdentity)
	return false, nil
}

// reportTurnResultsReceiptMiss publishes the diagnostic edge for a receipt
// whose settlement identity no longer matches the parked row. Without it the
// miss looks identical to a successful receipt: the gate stays shut and the
// parent is re-parked at its next run end until the retry budget is spent.
func (h *Handler) reportTurnResultsReceiptMiss(
	ctx context.Context,
	store subagentbatch.BatchStore,
	parentSessionID, turnID, episodeID, expectedSettlementID string,
) {
	if h == nil {
		return
	}
	currentSettlementID := ""
	if store != nil {
		if record, ok, err := store.GetTurnSuspension(ctx, parentSessionID, turnID); err == nil && ok && record != nil {
			currentSettlementID = record.SettlementIdentity()
		}
	}
	logpkg.Warnf("turn results receipt missed its settlement identity; gate retained: session=%s turn=%s episode=%s expected=%s current=%q",
		parentSessionID, turnID, episodeID, expectedSettlementID, currentSettlementID)
	bus := h.getRuntimeEventBus()
	if bus == nil {
		return
	}
	bus.Publish(runtimeevents.Event{
		Type:      runtimeevents.EventTurnResultsReceiptMissed,
		SessionID: parentSessionID,
		Payload: map[string]interface{}{
			"turn_id":                turnID,
			"episode_id":             episodeID,
			"expected_settlement_id": expectedSettlementID,
			"current_settlement_id":  currentSettlementID,
			"fallback_matched":       false,
		},
	})
}

// submitSupervisionWakePrompt 是 API 宿主 wake/resume 的唯一提交通道：Deliver 与
// DeliverResume 共用它，避免两条投递路径的 actor 解析 / RunMeta 漂移。成功返回
// 表示 prompt 已持久化并被 actor 接管，而非父 turn 已完成。
func (h *Handler) submitSupervisionWakePrompt(ctx context.Context, parentSessionID, prompt string, afterAccepted func() error) error {
	if h != nil && h.supervisionWakeSubmit != nil {
		accepted, err := h.supervisionWakeSubmit(ctx, parentSessionID, prompt)
		if err != nil {
			return err
		}
		if !accepted {
			return fmt.Errorf("supervision wake submit did not return a durable acceptance receipt")
		}
		if afterAccepted != nil {
			if err := afterAccepted(); err != nil {
				return supervision.NewAcceptedDeliveryError(err, true)
			}
		}
		return nil
	}
	actor := h.apiSessionActor(parentSessionID)
	if actor == nil {
		return fmt.Errorf("parent actor not found")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// A projection/HTTP delivery attempt may end immediately after admission.
	// The actor then owns execution, bounded independently and still canceled by
	// Interrupt/Stop (including hub shutdown), not by the delivery's cleanup.
	runCtx, cancelRun := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Minute)
	resultCh, err := actor.SubmitBackgroundPromptWithReceipt(ctx, runCtx, prompt, h.apiSessionRunMeta(ctx, parentSessionID))
	if err != nil {
		cancelRun()
		return err
	}
	go func() {
		defer cancelRun()
		select {
		case <-resultCh:
		case <-runCtx.Done():
		}
	}()
	if afterAccepted != nil {
		if err := afterAccepted(); err != nil {
			return supervision.NewAcceptedDeliveryError(err, true)
		}
	}
	return nil
}

// apiSessionActor 解析/按需创建会话 actor（沿用 hub.Get 命中优先的口径：已存在
// 的 actor 必须原样复用，不能被 GetOrCreate 重建）。
func (h *Handler) apiSessionActor(sessionID string) *chat.SessionActor {
	if h == nil {
		return nil
	}
	hub := h.getSessionHub()
	if hub == nil {
		return nil
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	if actor, ok := hub.Get(sessionID); ok && actor != nil {
		return actor
	}
	actor, err := hub.GetOrCreate(sessionID)
	if err != nil {
		return nil
	}
	return actor
}

// apiSessionRunMeta 与 sessionAgentController.apiAgentRunMeta 同源：wake turn 的
// RunMeta 必须由真会话重建（SpawnAgentRunMetaFromContext 会把普通 spawn 子会话的
// completion_requirement 归一为 none）。
func (h *Handler) apiSessionRunMeta(ctx context.Context, sessionID string) *team.RunMeta {
	if h == nil || h.sessionManager == nil {
		return nil
	}
	session, err := h.sessionManager.Get(ctx, strings.TrimSpace(sessionID))
	if err != nil || session == nil {
		return nil
	}
	return toolbroker.SpawnAgentRunMetaFromContext(session)
}
