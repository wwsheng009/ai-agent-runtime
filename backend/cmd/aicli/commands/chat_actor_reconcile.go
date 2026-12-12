package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/isolation/worktree"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// localRegistryReconcileIntervalEnv / localRegistryReconcileModeEnv override the
// plan §P2-9 consistency sweep for the CLI host. The environment wins over
// `agents.registryReconcile*` because an operator debugging one session should
// not have to edit runtime config; both default to the safe settings (10m,
// observe).
const (
	localRegistryReconcileIntervalEnv = "AICLI_REGISTRY_RECONCILE_INTERVAL"
	localRegistryReconcileModeEnv     = "AICLI_REGISTRY_RECONCILE_MODE"
	localRegistryRetentionEnv         = "AICLI_REGISTRY_RETENTION"
)

// startLocalRegistryReconcile builds the periodic audit + convergence loop
// (plan §P2-9 方案 1/3) and binds it to the host lifecycle: the loop starts at
// host construction, runs one immediate pass so drift left by an unclean
// shutdown converges without waiting a full interval, then ticks at the
// configured cadence until Close() cancels lifecycleCtx.
//
// It returns nil when the durable registry store is not configured; local
// spawns then keep working without reconciliation, exactly like the P0-4
// watchdog.
func (h *localChatRuntimeHost) startLocalRegistryReconcile() *agentcontrol.Reconciler {
	if h == nil || h.ActorRegistry == nil {
		return nil
	}
	h.registryReconcilerOnce.Do(func() {
		reconciler := h.buildLocalRegistryReconciler()
		if reconciler == nil {
			return
		}
		h.registryReconciler = reconciler
		if h.lifecycleCtx == nil || h.lifecycleCtx.Err() != nil {
			// The host is closing or was never fully initialized: keep the
			// reconciler usable for on-demand passes, but never start a loop
			// that Close() would no longer wait for.
			return
		}
		ctx, cancel := context.WithCancel(h.lifecycleCtx)
		h.registryReconcilerStop = cancel
		h.asyncWG.Add(1)
		go func() {
			defer h.asyncWG.Done()
			reconciler.RunLoop(ctx)
		}()
	})
	return h.registryReconciler
}

func (h *localChatRuntimeHost) buildLocalRegistryReconciler() *agentcontrol.Reconciler {
	if h == nil || h.ActorRegistry == nil {
		return nil
	}
	registry := h.ActorRegistry
	store := registry.localAgentRegistryStore()
	if store == nil {
		return nil
	}
	mode, interval := h.localRegistryReconcileTuning()
	return &agentcontrol.Reconciler{
		Store: store,
		List: func(ctx context.Context) ([]agentcontrol.AgentRecord, error) {
			store := registry.localAgentRegistryStore()
			if store == nil {
				return nil, nil
			}
			// Refresh the projection before auditing: the same sweep recycles
			// terminal child rows (plan §P2-9 方案 3), so a time-based call
			// covers spawns whose parent never materialized them again. A pass
			// must never audit a snapshot older than the last spawn.
			// Best effort: a projection refresh failure must not stop drift
			// detection, because the durable rows listed below are the audited
			// snapshot either way.
			_ = registry.materializeLocalAgentRegistry(ctx)
			// Completion delivery is a multi-stage protocol. If a child ended
			// while the mailbox or supervision store was unavailable, the
			// terminal event remains durable but the in-memory subscription has
			// already gone away. Re-run the bounded terminal replay here so a
			// later healthy reconciliation retries the missing stage.
			_ = h.replayLocalChildCompletions(ctx, false)
			return store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{IncludeClosed: true})
		},
		Lookup: registry.localAgentSessionBindingLookup(),
		// P2-9 方案 3：审计之后跑同一套 P2-8 驱逐判定，让终态/空闲子会话在
		// 周期里自动释放配额，而不是等到下一次 spawn 被拒（enforce 模式才
		// 真正关闭；observe 只报 reclaim_candidates）。
		Reclaim: registry.reclaimLocalAgentRegistryQuota,
		// P2-9 retention: prune terminal rows + their wake events once they fall
		// outside the configured window (0 → shared default, negative → keep
		// forever). Only rows that were already terminal can match, so the pass
		// never touches a child that still holds quota.
		//
		// H3 wake governance runs in the same hook: the closed/stale half
		// converges on a shorter window than the identity rows (default 7 days),
		// and the active half drains the per-agent backlog that predates the
		// append-time cap. Observe (the default) only reports the candidates, so
		// wiring this cannot delete anything before an operator opts into enforce.
		Purge: func(ctx context.Context, now time.Time) (agentcontrol.TerminalPurgeOutcome, error) {
			store := registry.localAgentRegistryStore()
			if store == nil {
				return agentcontrol.TerminalPurgeOutcome{}, nil
			}
			outcome, err := agentcontrol.PurgeTerminalAgentRecords(ctx, store, agentcontrol.TerminalPurgePolicy{
				Now:       now,
				Retention: h.localRegistryTerminalRetention(),
			})
			if err != nil {
				return outcome, err
			}
			wakeOutcome, wakeErr := agentcontrol.PruneAgentWakeEvents(ctx, store, agentcontrol.AgentWakePrunePolicy{
				Now:  now,
				Mode: mode,
			})
			outcome.WakePruneMode = wakeOutcome.Mode
			outcome.WakePruneCandidates = wakeOutcome.ClosedCandidates + wakeOutcome.OverflowCandidates
			outcome.WakeEvents += wakeOutcome.ClosedDeleted + wakeOutcome.OverflowDeleted
			if wakeErr != nil {
				return outcome, wakeErr
			}
			if outcome.FirstError == "" {
				outcome.FirstError = wakeOutcome.FirstError
			}
			// Batch-ledger retention rides the same window: the registry purge
			// above bounds terminal identity rows, but the durable batch ledger
			// (and the /agents rows projected from it) had no retention at all,
			// so a long-lived session accumulated terminal subagent rows without
			// bound. Only terminal batches older than the window are deleted.
			if retention := h.localRegistryTerminalRetention(); retention > 0 {
				if pruner, ok := h.SubagentBatches.(subagentbatch.TerminalBatchPruner); ok && pruner != nil {
					if _, pruneErr := pruner.PruneTerminalBatches(ctx, now.Add(-retention), subagentbatch.DefaultTerminalBatchPruneLimit); pruneErr != nil && outcome.FirstError == "" {
						outcome.FirstError = pruneErr.Error()
					}
				}
			}
			return outcome, nil
		},
		// P1-3 (H11/H15): the worktree base dir drifts independently of the
		// registry, so the same pass reconciles the directories against the git
		// registration table and the paths live children still own. Observe
		// mode only reports; enforce reclaims the provable leaks.
		Worktrees: registry.reconcileLocalWorktrees,
		// 第三层自愈：把义务已全终态的孤儿挂起记录（终态 wake 与下一个 run
		// 双缺）在对账节拍里清掉，见 sweepTurnResumes。
		Sweep:    h.sweepTurnResumes,
		Mode:     mode,
		Interval: interval,
	}
}

// reconcileLocalWorktrees runs the worktree half of the reconcile pass
// (isolation/worktree.ReconcileWorktrees, plan P1-3 / findings H11+H15). A
// directory that is neither git-registered nor owned by a live session is the
// crashed-child leak; a git registration whose directory vanished is provable
// drift. Everything else is reported, never reclaimed.
func (r *localActorRegistry) reconcileLocalWorktrees(ctx context.Context, records []agentcontrol.AgentRecord, enforce bool, now time.Time) (agentcontrol.WorktreeReconcileOutcome, error) {
	if r == nil || r.Host == nil {
		return agentcontrol.WorktreeReconcileOutcome{}, nil
	}
	repoRoot := resolveLocalWorkspacePath(r.Host.RuntimeConfig, r.Host.BaseSession)
	if strings.TrimSpace(repoRoot) == "" {
		return agentcontrol.WorktreeReconcileOutcome{}, nil
	}
	mode := worktree.ReconcileModeObserve
	if enforce {
		mode = worktree.ReconcileModeEnforce
	}
	report, err := worktree.ReconcileWorktrees(ctx, worktree.ReconcileOptions{
		RepoRoot:        repoRoot,
		RegisteredPaths: r.liveWorktreePaths(ctx, records),
		Mode:            mode,
		Now:             now,
	})
	if err != nil {
		return agentcontrol.WorktreeReconcileOutcome{}, err
	}
	return agentcontrol.WorktreeReconcileOutcome{
		Supported:     true,
		Dirs:          report.DirsChecked,
		Orphans:       report.OrphanDirs,
		StaleGit:      report.StaleGit,
		StaleRegistry: report.StaleRegistry,
		Unmanaged:     report.Unmanaged,
		ReclaimedDirs: report.ReclaimedDirs,
		ReclaimedGit:  report.ReclaimedGit,
		Failed:        report.Failed,
	}, nil
}

// liveWorktreePaths resolves the worktree paths the live registry still owns.
// The durable agent rows carry identity, not workspace context, so the session
// store is what maps a row back to the path a child is still working in.
func (r *localActorRegistry) liveWorktreePaths(ctx context.Context, records []agentcontrol.AgentRecord) []string {
	if r == nil || r.Host == nil || r.Host.SessionStore == nil {
		return nil
	}
	seen := make(map[string]bool, len(records))
	paths := make([]string, 0, len(records))
	for _, record := range records {
		sessionID := strings.TrimSpace(record.SessionID)
		if sessionID == "" || seen[sessionID] {
			continue
		}
		seen[sessionID] = true
		// 只需要 Metadata.Context 里的一个 worktree 路径：完整 Load 会把整段
		// prompt 投影反序列化进内存。
		//
		// 实测（compact 后的大会话，投影 1.66 MB / 528 行）：这条链占该进程
		// 累计分配的 **98.25%（1,359 MB）**，因为工位回收在对账每个轮次都会
		// 遍历一次 registry 里的全部记录，每次都对同一批会话做全量 Load。
		// LoadMetadata 只读 sessions 单行，语义足够（worktree_path 存在
		// metadata_json 里）。
		var session *runtimechat.Session
		var err error
		if reader, ok := r.Host.SessionStore.(runtimechat.SessionStorageMetadataReader); ok {
			session, err = reader.LoadMetadata(ctx, sessionID)
		} else {
			session, err = r.Host.SessionStore.Load(ctx, sessionID)
		}
		if err != nil || session == nil {
			continue
		}
		if path := strings.TrimSpace(agentcontrol.ContextString(session, toolbroker.AgentSessionContextWorktreePath)); path != "" {
			paths = append(paths, path)
		}
	}
	return paths
}

// localRegistryReconcileTuning resolves the sweep settings with the precedence
// environment > runtime config > built-in default.
func (h *localChatRuntimeHost) localRegistryReconcileTuning() (agentcontrol.ReconcileMode, time.Duration) {
	rawMode := strings.TrimSpace(os.Getenv(localRegistryReconcileModeEnv))
	rawInterval := strings.TrimSpace(os.Getenv(localRegistryReconcileIntervalEnv))
	mode := agentcontrol.ReconcileModeObserve
	interval := time.Duration(0)
	if h != nil && h.ActorRegistry != nil {
		cfg := h.ActorRegistry.localAgentsConfig()
		mode = agentcontrol.ParseReconcileMode(cfg.RegistryReconcileMode)
		interval = cfg.RegistryReconcileInterval
	}
	if rawMode != "" {
		mode = agentcontrol.ParseReconcileMode(rawMode)
	}
	if parsed, err := time.ParseDuration(rawInterval); rawInterval != "" && err == nil {
		interval = parsed
	}
	return mode, agentcontrol.NormalizeReconcileInterval(interval)
}

// localRegistryTerminalRetention resolves registry retention with the same
// precedence as the sweep settings (environment > runtime config > built-in
// default). The normalized value is what the purge policy consumes: 0 disables
// the purge, so an operator can opt out with AICLI_REGISTRY_RETENTION=off.
func (h *localChatRuntimeHost) localRegistryTerminalRetention() time.Duration {
	window := time.Duration(0)
	if h != nil && h.ActorRegistry != nil {
		window = h.ActorRegistry.localAgentsConfig().RegistryTerminalRetention
	}
	if parsed, ok := agentcontrol.ParseTerminalRetention(os.Getenv(localRegistryRetentionEnv)); ok {
		window = parsed
	}
	return agentcontrol.NormalizeTerminalRetention(window)
}

// localRegistryReconcile returns the reconciler without starting the loop. Used
// by the debug surfaces, which must stay read-only.
func (h *localChatRuntimeHost) localRegistryReconcile() *agentcontrol.Reconciler {
	if h == nil {
		return nil
	}
	return h.registryReconciler
}

// localRegistryReconcileSummary renders the cached P2-9 report for `/debug`
// and the agent panel. An unstarted loop reports `reconcile=not_run` instead of
// an empty line so operators can tell "no drift" from "never ran".
func (h *localChatRuntimeHost) localRegistryReconcileSummary() string {
	if reconciler := h.localRegistryReconcile(); reconciler != nil {
		return reconciler.ReconcileSummary()
	}
	return "reconcile=not_run"
}

const localTurnResumeSweepInterval = 5 * time.Minute

// startLocalTurnResumeSweep runs an immediate bounded recovery pass, then keeps
// decision/partial/settlement recovery on a 5-minute cadence. Registry availability
// and its observe/enforce setting are not prerequisites.
func (h *localChatRuntimeHost) startLocalTurnResumeSweep() {
	if h == nil {
		return
	}
	h.subagentMu.Lock()
	defer h.subagentMu.Unlock()
	if h.closing || h.lifecycleCtx == nil || h.lifecycleCtx.Err() != nil || h.SubagentBatches == nil {
		return
	}
	h.turnResumeSweepOnce.Do(func() {
		// Capture startup eligibility before the goroutine can be delayed.
		h.localTurnRecoveryCutoff()
		ctx := h.lifecycleCtx
		h.asyncWG.Add(1)
		go func() {
			defer h.asyncWG.Done()
			pass := func(startup bool, now time.Time) {
				if ctx.Err() != nil {
					return
				}
				passCtx, cancel := context.WithTimeout(ctx, localSubagentBatchRecoveryPassTimeout)
				defer cancel()
				if startup {
					h.recoverExpiredTurnLeases(passCtx)
					h.recoverExhaustedTurnResumes(passCtx)
				}
				if _, err := h.sweepTurnResumes(passCtx, now); err != nil && ctx.Err() == nil {
					writeSessionDebugInfo(h.BaseSession, fmt.Sprintf("[turn-resume] recovery sweep: %v", err), false)
				}
			}
			pass(true, time.Now().UTC())
			ticker := time.NewTicker(localTurnResumeSweepInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case now := <-ticker.C:
					pass(false, now)
				}
			}
		}()
	})
}

// recoverExpiredTurnLeases converges deliveries whose injecting process died
// before MarkTurnRunning. It is called once on startup and before every
// periodic Nudge/Sweep pass.
func (h *localChatRuntimeHost) recoverExpiredTurnLeases(ctx context.Context) {
	if h == nil || h.SubagentBatches == nil {
		return
	}
	service := supervision.TurnResumeService{Host: h.turnResumeHost("")}
	_, _ = service.RecoverExpired(ctx, time.Now().UTC(), 256)
}

// localSubagentBatchSweepStaleAfter is the no-progress window of the periodic
// batch sweep. It is deliberately longer than the startup restart grace: a
// running batch heartbeats every few seconds, so a quarter of an hour without
// one means its worker is gone, while a slow-but-alive worker still keeps its
// batch.
const localSubagentBatchSweepStaleAfter = 15 * time.Minute

// sweepStaleSubagentBatches reclaims background batches that no live worker
// owns any more. It reuses the coordinator's restart recovery: a batch whose
// child turns are still resumable is moved back to parked, everything else is
// converged to a terminal status, which is what finally releases the parent
// turn parked on it.
func (h *localChatRuntimeHost) sweepStaleSubagentBatches(ctx context.Context) (int, error) {
	if h == nil || h.SubagentBatches == nil || !h.SubagentBatches.IsDurable() {
		return 0, nil
	}
	coordinator := agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{
		Store:              h.SubagentBatches,
		Emitter:            localSubagentBatchEmitter(h),
		TerminalSink:       localSubagentBatchTerminalSink(h),
		LifecycleProjector: localSubagentBatchRecoveryLifecycleProjector(h),
	})
	return coordinator.RecoverStaleBatches(ctx, localSubagentBatchSweepStaleAfter, "", 128)
}

// localTurnRecoveryCutoff returns the timestamp this host started at. Only rows
// parked before it are eligible for the exhausted-budget repair, so the repair
// can never become an unbounded wake loop for a segment parked by this process.
func (h *localChatRuntimeHost) localTurnRecoveryCutoff() time.Time {
	if h == nil {
		return time.Time{}
	}
	h.turnRecoveryCutoffOnce.Do(func() {
		h.turnRecoveryCutoff = time.Now().UTC()
	})
	return h.turnRecoveryCutoff
}

// recoverExhaustedTurnResumes repairs turns whose bounded automatic-resume
// budget was spent while results could not be acknowledged (see
// supervision.RecoverExhaustedTurns).
func (h *localChatRuntimeHost) recoverExhaustedTurnResumes(ctx context.Context) {
	if h == nil || h.SubagentBatches == nil {
		return
	}
	cutoff := h.localTurnRecoveryCutoff()
	service := supervision.TurnResumeService{Host: h.turnResumeHost("")}
	if recovered, err := service.RecoverExhaustedTurns(ctx, cutoff, 64); err != nil || recovered > 0 {
		writeSessionDebugInfo(h.BaseSession, fmt.Sprintf(
			"[turn-resume] exhausted-budget repair: recovered=%d err=%v", recovered, err), false)
	}
}

// sweepTurnResumes 扫描 durable 账本，恢复异常决策、部分结果与终态结算。
// 独立恢复循环与 P2-9 对账均可调用；版本 CAS / receipt 约束重复投递。它绝不直接清账：
// terminal 子任务、已排 wake、甚至 prompt 被 actor 接受，都不等于父模型已恢复并
// 消费结果。只有父 run-end settlement 或显式 abandon 可以清除 suspension。
func (h *localChatRuntimeHost) sweepTurnResumes(ctx context.Context, _ time.Time) (agentcontrol.TurnSweepOutcome, error) {
	outcome := agentcontrol.TurnSweepOutcome{}
	// 只探测显式装配的控制面：非 durable store 不可能持有挂起记录（Park 要求
	// durable），所以这里不需要再按 IsDurable 过滤（测试夹具用的共享内存库同样
	// 装载 durable 语义的账本）。
	if h == nil || h.SubagentBatches == nil {
		return outcome, nil
	}
	service := supervision.TurnResumeService{Host: h.turnResumeHost("")}
	_, recoverErr := service.RecoverExpired(ctx, time.Now().UTC(), 256)
	if _, stalledErr := service.RecoverStalled(ctx, time.Now().UTC(), 64); stalledErr != nil {
		recoverErr = errors.Join(recoverErr, stalledErr)
	}
	// A batch whose worker died between heartbeats stays `running` with live
	// task rows and no deadline. The startup passes only see rows written
	// before this process started, so without this tick such a batch owns the
	// parked turn forever: every child is "done" in the UI, the obligation join
	// still reads a running batch, and the parent never resumes.
	if _, batchErr := h.sweepStaleSubagentBatches(ctx); batchErr != nil {
		recoverErr = errors.Join(recoverErr, batchErr)
	}
	swept, err := service.Sweep(ctx, 256)
	if recoverErr != nil {
		err = errors.Join(err, recoverErr)
	}
	// Critical attention is independent of parked-turn maintenance: an
	// unrelated recovery/resolver error must not starve notification retries.
	if h.Supervision != nil && h.Supervision.Store != nil {
		_, _ = supervision.SweepCriticalNotifications(ctx, h.Supervision.Store,
			h.turnResumeRunnable(),
			func(callCtx context.Context, notification supervision.Notification) (bool, error) {
				return h.deliverCriticalLifecycle(callCtx, notification, supervision.WakeRequest{})
			}, 32)
	}
	return agentcontrol.TurnSweepOutcome{
		Supported:      swept.Supported,
		Scanned:        swept.Scanned,
		WakesScheduled: swept.WakesScheduled,
		Retained:       swept.Retained,
		Failed:         swept.Failed,
	}, err
}

// reconcileParkedTurnSettlement closes the ordering window between dispatch
// and durable parking. A child/batch can already be terminal when the parent
// finally writes its suspension row; the terminal event could not have
// scheduled a wake because there was no row to target yet. Re-checking the
// durable obligation ledger after the park repairs exactly that case, and the
// normal wake consumer remains the only path that can start the parent.
func (h *localChatRuntimeHost) reconcileParkedTurnSettlement(ctx context.Context, record *subagentbatch.TurnSuspension) error {
	if h == nil || record == nil || h.SubagentBatches == nil || h.Supervision == nil {
		return nil
	}
	service := supervision.TurnResumeService{Host: h.turnResumeHost("")}
	_, err := service.Nudge(ctx, record.SessionID, record.TurnID)
	return err
}
