package ui

import (
	"errors"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/render"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/scene"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/style"
)

// UIControllerState is the actor-owned state published by UIController. AppState
// is embedded rather than copied into a coordinator-local ledger, so geometry
// and lease have one controller-owned representation while Phase 2 progressively
// moves transcript/active/bottom producers onto typed actions.
//
// Effects and LastDraw remain delivery diagnostics, not semantic UI state.
// EffectResult must not be read as a history acknowledgement until Phase 3/4
// connects a tokenized TerminalSession effect queue.
type UIControllerState struct {
	AppState
	Effects  EffectResultState
	LastDraw DrawRequested
	// transcriptLayoutRows 是 syncHistoryEffectsForTranscript 复用的语义行
	// backing array。长会话每轮规划都会重排全量 transcript；复用后避免
	// 每次 make 数 MB 的 []scene.LayoutRow。该字段只在 actor 锁内使用，
	// 发布快照（Clone/CloneForDiagnostics）会清空，防止跨状态共享。
	transcriptLayoutRows []scene.LayoutRow
}

func (s UIControllerState) Clone() UIControllerState {
	s.AppState = s.AppState.Clone()
	s.transcriptLayoutRows = nil
	return s
}

// CloneForDiagnostics returns a detached snapshot that carries every scalar,
// the transcript/active/bottom state, and the history-effect queue scalars, but
// no commit ledger at all — no entries, and therefore no render payload.
//
// It exists because /debug/chat/status runs while holding the same actor mutex
// the renderer needs, and the commit ledger grows with the session — one entry
// per display fragment, measured at 100,000 entries for a 4,000-cell page.
// Detaching it cost ~96 MB and ~180 ms per poll. The diagnostic consumers
// (queue counters, plan inputs, frame parity) read no entry, so the snapshot
// drops the ledger entirely and the counters come from
// UIController.HistoryEffectDiagnostics. Callers that need entries must keep
// using Clone.
func (s UIControllerState) CloneForDiagnostics() UIControllerState {
	s.AppState = s.AppState.cloneForDiagnostics()
	s.transcriptLayoutRows = nil
	return s
}

// GeometryState records only explicit known geometry. A zero dimension means
// the Phase 1 adapter requested a refresh/probe rather than reporting a new
// terminal size, so it does not overwrite the last known dimension.
type GeometryState struct {
	Width      int
	Height     int
	Generation uint64
}

// LeaseState is the logical side of an alternate-screen ownership barrier.
// The physical DEC 1049 transaction still lives in ScreenLease until the
// TerminalSession migration; stale release ids never clear a newer lease.
type LeaseState struct {
	ID     uint64
	Active bool
}

// EffectResultState records action delivery only. It must not be used as a
// history/projection acknowledgement until a tokenized terminal effect queue
// makes Token ownership and partial-write recovery explicit.
type EffectResultState struct {
	Count uint64
	Last  EffectResult
}

func reduceUIControllerState(state UIControllerState, action UIAction, revision uint64) UIControllerState {
	// UIController invokes this reducer while holding exclusive ownership of its
	// state. Cloning here used to duplicate the complete transcript and history
	// ledger for every runtime event, even when the action immediately replaced
	// that snapshot. Public readers still receive a detached copy through State
	// and AppState; reducer-local transitions can safely update this owned value.
	state.AppState.Revision = revision
	switch a := action.(type) {
	case Resize:
		// Applied resize reports are causally ordered by their measured
		// generation. Never let a delayed probe roll Geometry/Layout backwards
		// and make an old history effect look current again.
		if a.Generation != 0 && a.Generation < state.Geometry.Generation {
			break
		}
		geometryChanged := false
		if a.Width > 0 {
			geometryChanged = geometryChanged || state.Geometry.Width != a.Width
			state.Geometry.Width = a.Width
		}
		if a.Height > 0 {
			geometryChanged = geometryChanged || state.Geometry.Height != a.Height
			state.Geometry.Height = a.Height
		}
		generationChanged := false
		if a.Generation > state.Geometry.Generation {
			state.Geometry.Generation = a.Generation
			generationChanged = true
		} else if geometryChanged {
			state.Geometry.Generation++
			generationChanged = true
		}
		if geometryChanged || generationChanged {
			rebasePendingHistoryEffects(&state)
			// Planning is geometry-gated, so a session load (/resume, /load,
			// startup restore) that installs its replacement Scene before the
			// first applied resize reaches the reducer mints no candidate at
			// all: the ledger stays empty and the transcript body blank no
			// matter how often the user resizes, because rebasing pending
			// payloads cannot recreate a plan that was never made. NextToken
			// still reads zero in exactly that case, so re-derive the plan
			// from the installed Scene once. Every resize after the first
			// planned delivery keeps the established rule that a geometry
			// change only rebases existing payloads and never mints a token.
			if state.HistoryEffects.NextToken == 0 {
				syncHistoryEffectsForTranscript(&state)
			}
			refreshTranscriptOverlayPager(&state)
		}
	case LeaseAcquired:
		if a.LeaseID != 0 {
			state.Lease = LeaseState{ID: a.LeaseID, Active: true}
			state.HistoryEffects.Frozen = true
		}
	case LeaseReleased:
		if a.LeaseID != 0 && state.Lease.Active && state.Lease.ID == a.LeaseID {
			state.Lease = LeaseState{}
			state.HistoryEffects.Frozen = false
			if state.TranscriptOverlay.Active && state.TranscriptOverlay.LeaseID == a.LeaseID {
				state.TranscriptOverlay = TranscriptOverlayState{}
			}
			if state.ResumePicker.Active && state.ResumePicker.LeaseID == a.LeaseID {
				state.ResumePicker = ResumePickerState{}
			}
			if state.BacktrackPicker.Active && state.BacktrackPicker.LeaseID == a.LeaseID {
				state.BacktrackPicker = BacktrackPickerState{}
			}
			if state.ModelPicker.Active && state.ModelPicker.LeaseID == a.LeaseID {
				state.ModelPicker = ModelPickerState{}
			}
			if state.RoutingPanel.Active && state.RoutingPanel.LeaseID == a.LeaseID {
				state.RoutingPanel = RoutingPanelState{}
			}
			if state.LoginPicker.Active && state.LoginPicker.LeaseID == a.LeaseID {
				state.LoginPicker = LoginPickerState{}
			}
			if state.ThemePicker.Active && state.ThemePicker.LeaseID == a.LeaseID {
				state.ThemePicker = ThemePickerState{}
			}
			if state.SkillPicker.Active && state.SkillPicker.LeaseID == a.LeaseID {
				state.SkillPicker = SkillPickerState{}
			}
			if state.ExportPicker.Active && state.ExportPicker.LeaseID == a.LeaseID {
				state.ExportPicker = ExportPickerState{}
			}
			if state.MCPPicker.Active && state.MCPPicker.LeaseID == a.LeaseID {
				state.MCPPicker = MCPPickerState{}
			}
			if state.ScreenOverlay.Active && state.ScreenOverlay.LeaseID == a.LeaseID {
				state.ScreenOverlay = ScreenOverlayState{}
			}
		}
	case OpenTranscriptOverlay:
		if a.LeaseID != 0 && state.Lease.Active && state.Lease.ID == a.LeaseID {
			state.TranscriptOverlay.Active = true
			state.TranscriptOverlay.LeaseID = a.LeaseID
			state.TranscriptOverlay.Pager = NewTranscriptPagerState()
			refreshTranscriptOverlayPager(&state)
		}
	case CloseTranscriptOverlay:
		if a.LeaseID != 0 && state.TranscriptOverlay.Active && state.TranscriptOverlay.LeaseID == a.LeaseID {
			state.TranscriptOverlay = TranscriptOverlayState{}
		}
	case OpenScreenOverlay:
		if a.LeaseID != 0 && state.Lease.Active && state.Lease.ID == a.LeaseID {
			state.ScreenOverlay = ScreenOverlayState{Active: true, LeaseID: a.LeaseID, ScreenID: a.ScreenID}
		}
	case CloseScreenOverlay:
		if a.LeaseID != 0 && state.ScreenOverlay.Active && state.ScreenOverlay.LeaseID == a.LeaseID {
			state.ScreenOverlay = ScreenOverlayState{}
		}
	case OpenResumePicker:
		if a.LeaseID != 0 && state.Lease.Active && state.Lease.ID == a.LeaseID {
			state.ResumePicker = ResumePickerState{Active: true, LeaseID: a.LeaseID}
		}
	case CloseResumePicker:
		if a.LeaseID != 0 && state.ResumePicker.Active && state.ResumePicker.LeaseID == a.LeaseID {
			state.ResumePicker = ResumePickerState{}
		}
	case OpenBacktrackPicker:
		if a.LeaseID != 0 && state.Lease.Active && state.Lease.ID == a.LeaseID {
			state.BacktrackPicker = BacktrackPickerState{Active: true, LeaseID: a.LeaseID}
		}
	case CloseBacktrackPicker:
		if a.LeaseID != 0 && state.BacktrackPicker.Active && state.BacktrackPicker.LeaseID == a.LeaseID {
			state.BacktrackPicker = BacktrackPickerState{}
		}
	case OpenModelPicker:
		if a.LeaseID != 0 && state.Lease.Active && state.Lease.ID == a.LeaseID {
			state.ModelPicker = ModelPickerState{Active: true, LeaseID: a.LeaseID}
		}
	case CloseModelPicker:
		if a.LeaseID != 0 && state.ModelPicker.Active && state.ModelPicker.LeaseID == a.LeaseID {
			state.ModelPicker = ModelPickerState{}
		}
	case OpenRoutingPanel:
		if a.LeaseID != 0 && state.Lease.Active && state.Lease.ID == a.LeaseID {
			state.RoutingPanel = RoutingPanelState{Active: true, LeaseID: a.LeaseID}
		}
	case CloseRoutingPanel:
		if a.LeaseID != 0 && state.RoutingPanel.Active && state.RoutingPanel.LeaseID == a.LeaseID {
			state.RoutingPanel = RoutingPanelState{}
		}
	case OpenLoginPicker:
		if a.LeaseID != 0 && state.Lease.Active && state.Lease.ID == a.LeaseID {
			state.LoginPicker = LoginPickerState{Active: true, LeaseID: a.LeaseID}
		}
	case CloseLoginPicker:
		if a.LeaseID != 0 && state.LoginPicker.Active && state.LoginPicker.LeaseID == a.LeaseID {
			state.LoginPicker = LoginPickerState{}
		}
	case OpenThemePicker:
		if a.LeaseID != 0 && state.Lease.Active && state.Lease.ID == a.LeaseID {
			state.ThemePicker = ThemePickerState{Active: true, LeaseID: a.LeaseID}
		}
	case CloseThemePicker:
		if a.LeaseID != 0 && state.ThemePicker.Active && state.ThemePicker.LeaseID == a.LeaseID {
			state.ThemePicker = ThemePickerState{}
		}
	case OpenSkillPicker:
		if a.LeaseID != 0 && state.Lease.Active && state.Lease.ID == a.LeaseID {
			state.SkillPicker = SkillPickerState{Active: true, LeaseID: a.LeaseID}
		}
	case CloseSkillPicker:
		if a.LeaseID != 0 && state.SkillPicker.Active && state.SkillPicker.LeaseID == a.LeaseID {
			state.SkillPicker = SkillPickerState{}
		}
	case OpenMCPPicker:
		if a.LeaseID != 0 && state.Lease.Active && state.Lease.ID == a.LeaseID {
			state.MCPPicker = MCPPickerState{Active: true, LeaseID: a.LeaseID}
		}
	case CloseMCPPicker:
		if a.LeaseID != 0 && state.MCPPicker.Active && state.MCPPicker.LeaseID == a.LeaseID {
			state.MCPPicker = MCPPickerState{}
		}
	case OpenExportPicker:
		if a.LeaseID != 0 && state.Lease.Active && state.Lease.ID == a.LeaseID {
			state.ExportPicker = ExportPickerState{Active: true, LeaseID: a.LeaseID}
		}
	case CloseExportPicker:
		if a.LeaseID != 0 && state.ExportPicker.Active && state.ExportPicker.LeaseID == a.LeaseID {
			state.ExportPicker = ExportPickerState{}
		}
	case TranscriptPagerScroll:
		if state.TranscriptOverlay.Active && transcriptPagerLeaseMatches(state.TranscriptOverlay, a.LeaseID) {
			model, width, rows := transcriptOverlayPagerInputs(state)
			state.TranscriptOverlay.Pager.Scroll(model, width, rows, a.Delta)
		}
	case TranscriptPagerSetFollowBottom:
		if state.TranscriptOverlay.Active && transcriptPagerLeaseMatches(state.TranscriptOverlay, a.LeaseID) {
			model, width, rows := transcriptOverlayPagerInputs(state)
			state.TranscriptOverlay.Pager.SetFollowBottom(model, width, rows, a.Follow)
		}
	case TranscriptPagerSetExpand:
		if state.TranscriptOverlay.Active && transcriptPagerLeaseMatches(state.TranscriptOverlay, a.LeaseID) {
			model, width, rows := transcriptOverlayPagerInputs(state)
			model.ExpandAll = a.Expand
			state.TranscriptOverlay.Pager.ExpandAll = a.Expand
			state.TranscriptOverlay.Pager.Reconcile(model, width, rows)
		}
	case EffectResult:
		state.Effects.Count++
		state.Effects.Last = a
	case BeginHistoryCommit:
		// Begin is only a reducer-side claim attempt; no terminal bytes have
		// crossed the writer yet. A resize/rebase can make its token or generation
		// stale while the action is queued. Ignore that harmless claim miss and let
		// the current schedule wake the presenter; marking ProjectionUnknown here
		// would create an endless recovery/reclaim loop for the same stale token.
		if a.LayoutGeneration == state.Geometry.Generation {
			if err := state.HistoryEffects.markInFlight(a.Token, a.LayoutGeneration); err != nil {
				// A stale claim miss is intentionally ignored — see the comment
				// above for why marking ProjectionUnknown here would loop — but it
				// must stay observable, or a rejected claim is indistinguishable
				// from one that never arrived.
				state.HistoryEffects.recordClaimRefusal(err)
			}
		} else {
			state.HistoryEffects.claimSkipsStaleAction++
		}
	case HistoryCommitAcknowledged:
		// A terminal success is proof for the exact token generation the writer
		// accepted, even when a resize/theme change advanced the reducer's
		// layout generation while the flush was in flight. The bytes are then
		// already in native scrollback; rejecting the proof would demand a
		// replay, which normal interaction must not perform. Tokens that were
		// invalidated or never claimed are still refused by the ledger.
		ackErr := state.HistoryEffects.ack(a.Token, a.Frame, a.LayoutGeneration)
		if errors.Is(ackErr, ErrStaleLayoutGeneration) {
			state.HistoryEffects.ProjectionUnknown = true
		} else if ackErr == nil {
			// Stage 2：交付证明可能伴随 ledger 变化；无条件重跑规划（memo 命中
			// 时是 O(1) 空操作，输入真的变了才重规划）。旧实现只在"截断计划欠账"
			// 时续跑，现已无欠账状态。
			syncHistoryEffectsForTranscript(&state)
		}
		traceHistoryReduction(state, "ack token=%d tokenGen=%d frame=%d err=%v", a.Token, a.LayoutGeneration, a.Frame, ackErr)
	case HistoryCommitsAcknowledged:
		// Batch proof follows the same rule as a single ack: the terminal wrote
		// this exact ordered snapshot, so a superseded reducer generation must
		// not turn delivered rows into an unresolved delivery.
		unresolved, ackErr := state.HistoryEffects.ackBatch(a.Commits, a.Frame, a.LayoutGeneration)
		if unresolved {
			// The covered set resolved per token: only tokens whose bytes can no
			// longer be proven became unresolved. Raise the recovery obligation
			// for exactly those instead of quarantining the whole batch.
			state.HistoryEffects.ProjectionUnknown = true
			state.HistoryEffects.ReconciliationRequired = true
		} else if ackErr == nil && len(a.Commits) > 0 {
			// 同单条 ack：无条件重跑规划（memo 命中即空操作）。
			syncHistoryEffectsForTranscript(&state)
		}
		firstToken, lastToken := uint64(0), uint64(0)
		if len(a.Commits) > 0 {
			firstToken = a.Commits[0].Token
			lastToken = a.Commits[len(a.Commits)-1].Token
		}
		traceHistoryReduction(state, "ackBatch n=%d first=%d last=%d batchGen=%d frame=%d unresolved=%t err=%v",
			len(a.Commits), firstToken, lastToken, a.LayoutGeneration, a.Frame, unresolved, ackErr)
	case HistoryCommitFailed:
		// A resize cannot revoke a partial write. The claim still carries
		// the generation accepted by the writer, which fail checks below.
		if a.LayoutGeneration != state.Geometry.Generation &&
			(a.Token == 0 || state.HistoryEffects.WriteCursor != a.Token) {
			state.HistoryEffects.ProjectionUnknown = true
			break
		}
		failErr := state.HistoryEffects.fail(a.Token, a.LayoutGeneration, a.Err, a.MayHavePartiallyWritten)
		if errors.Is(failErr, ErrStaleLayoutGeneration) {
			state.HistoryEffects.ProjectionUnknown = true
		}
		traceHistoryReduction(state, "fail token=%d tokenGen=%d partial=%t err=%v -> %v",
			a.Token, a.LayoutGeneration, a.MayHavePartiallyWritten, a.Err, failErr)
	case HistoryCommitDeferred:
		// Deferred explicitly means that the terminal transaction did not
		// start, so no bytes are at risk. Return the token to Pending even when
		// a resize/theme change advanced the layout generation while the claim
		// was queued, then rebase its payload onto the current generation so it
		// stays claimable instead of freezing the queue behind a stale token.
		previousSession := state.HistoryEffects.hasPreviousDeliveryPending()
		if err := state.HistoryEffects.deferInFlight(a.Token, a.LayoutGeneration); err == nil {
			if previousSession {
				// The old write never started. Release its source and plan the
				// replacement now, even if the terminal width stayed the same.
				syncHistoryEffectsForTranscript(&state)
			} else if a.LayoutGeneration != state.Geometry.Generation {
				rebasePendingHistoryEffects(&state)
			}
		}
	case HistoryReconciliationSettled:
		// The terminal owner proved a source-backed viewport without replacing
		// scrollback. Quarantine unproven deliveries in place and resume
		// ordered handoff. Settle is the only recovery path: append-only
		// delivery has no destructive transaction for a race to short-circuit.
		if a.LayoutGeneration == state.Geometry.Generation {
			state.HistoryEffects.settleUnresolvedWithoutReplay()
			// Settling clears the unresolved-delivery gate and is not an ack;
			// 重跑规划以保证任何输入变化都被重新对账（memo 命中即空操作）。
			syncHistoryEffectsForTranscript(&state)
		}
	case HistoryProjectionRecovered:
		if !state.Lease.Active && !state.HistoryEffects.Frozen && a.LayoutGeneration == state.Geometry.Generation {
			state.HistoryEffects.markProjectionKnown()
			// Clearing ProjectionUnknown is a non-ack transition; 重跑规划保证
			// 投影恢复后输入变化立即对账（memo 命中即空操作）。
			syncHistoryEffectsForTranscript(&state)
		}
	case HistoryProjectionInvalidated:
		if a.LayoutGeneration == state.Geometry.Generation {
			state.HistoryEffects.ProjectionUnknown = true
		}
	case DrawRequested:
		state.LastDraw = a
	case SetThemeContextAction:
		next := cloneThemeContext(a.Theme)
		if !themeContextEqual(state.Theme, next) {
			state.Theme = next
			state.Geometry.Generation++
			if state.Geometry.Generation == 0 {
				state.Geometry.Generation = 1
			}
			rebasePendingHistoryEffects(&state)
			refreshTranscriptOverlayPager(&state)
		}
	case ReplaceTranscriptAction:
		// 会话切换：替换到**不同** runtime session 的 Scene（resume/load 或
		// /new）时开启新的交付代次。cell 身份跨会话复用，上一代次的 Delivered
		// 记录若不失效，新会话的 cell 会被判成"已交付"而不再落地：viewport 只
		// 渲染未终结内容，用户就会看到 prompt/命令确认完全消失。新代次下同一
		// 来源可重新铸造：append-only，旧行保留，新会话历史追加在其下方。
		if a.NewDeliveryEpoch {
			state.HistoryEffects.openDeliveryEpoch()
		}
		// 记录一次授权式装载重证明（B）：计划跑完一遍后结算"零新增提交而转录
		// 非空"，命令侧据此给出显式提示，而不是只留一行装载确认。
		if a.ArmScrollbackReplay {
			state.HistoryEffects.armedReplayProofPending = true
			state.HistoryEffects.armedReplayNoop = false
		}
		// 窗口化装载的交付挂起是**装载边界状态**：翻转时必须使规划 memo 失效，
		// 否则「释放」那一次会因为 memo 命中而跳过整批铸造（被挂起的装载历史
		// 就永远到不了原生 scrollback）。释放发生在装载收尾的授权式替换上，
		// 它随即从源重证明并按 cell 顺序一次性铸造完整 transcript。
		if state.HistoryEffects.DeferHistoryDelivery != a.DeferHistoryDelivery {
			state.HistoryEffects.DeferHistoryDelivery = a.DeferHistoryDelivery
			state.HistoryEffects.invalidateTranscriptPlanMemo()
		}
		// A session load re-proves the plan from source rather than trusting a
		// memo. Native scrollback is append-only, so records for content that is
		// still part of the same delivery generation remain authoritative and
		// a same-session re-proof must not duplicate rows; only a switch to a
		// different runtime session (a.NewDeliveryEpoch, handled above) opens a
		// new generation in which those rows are re-appended below the old ones.
		// The semantic terminal epoch stays untouched either way. A replacement
		// that invalidates acknowledged history is detected below and resolved
		// by the non-destructive settle transaction — never by clearing
		// scrollback.
		// The re-proof happens before the no-op check below: a replacement
		// snapshot that is already installed must still be replanned.
		if a.ArmScrollbackReplay {
			state.HistoryEffects.invalidateTranscriptPlanMemo()
		}
		// RuntimeEvent currently publishes the authoritative Scene snapshot even
		// when its ChangeSet is empty. Trust the Scene's exact provenance/version
		// fence before cloning cells or replanning native history. SceneID prevents
		// replay/backtrack rebuilds with coincident revisions from being skipped.
		if transcriptSnapshotAlreadyInstalled(state.Transcript, a.Snapshot) {
			// The install is a no-op, but an armed replacement must never be
			// observable with an empty queue: the snapshot may have been
			// installed by an earlier reduction while the geometry was still
			// zero, which records the plan memo against an empty candidate set.
			// Re-prove the plan from source under the memo barrier; a ledger
			// that already holds it is reconciled in place (identity-keyed, no
			// duplicate tokens).
			if a.ArmScrollbackReplay || a.NewDeliveryEpoch {
				state.HistoryEffects.invalidateTranscriptPlanMemo()
				syncHistoryEffectsForTranscript(&state)
			}
			break
		}
		var nextTranscript TranscriptState
		activeOnly := false
		if state.SemanticActiveCellProjection {
			nextTranscript, activeOnly = transcriptReplacementActiveOnlySnapshot(state.Transcript, a.Snapshot, state.Active)
		}
		if !activeOnly {
			nextTranscript = newTranscriptStateFromSnapshot(state.Transcript, a.Snapshot)
			activeOnly = state.SemanticActiveCellProjection &&
				transcriptReplacementOnlyUpdatesActive(state.Transcript, nextTranscript, state.Active)
		}
		invalidatesAcked := false
		if activeOnly {
			invalidatesAcked = activeReplacementInvalidatesAckedHistory(state.Active, nextTranscript)
		} else {
			invalidatesAcked = transcriptReplacementInvalidatesAckedHistory(state.Transcript, nextTranscript, state.HistoryEffects)
		}
		if invalidatesAcked {
			state.HistoryEffects.ProjectionUnknown = true
			state.HistoryEffects.ReconciliationRequired = true
		}
		previousCellCount := len(state.Transcript.Cells)
		state.Transcript = nextTranscript
		if !activeOnly && (a.ArmScrollbackReplay || len(nextTranscript.Cells) < previousCellCount) {
			// A1-3 R5：整体替换（会话装载）后按新 transcript 剪除已被移除 cell 的
			// 压缩来源墓碑；仍保留的 cell 保持阻断（append-only 去重，防装载重放
			// 重复追加）。frontier 只作加速器，不再是跨代际的「已铸造」真相。
			// 门控：armed 装载/较早页插入，或 cell 集合收缩（回溯）；纯追加不扫。
			state.HistoryEffects.pruneCompactedSourcesNotInTranscript(nextTranscript)
		}
		state.Active = reconcileTranscriptActiveCell(state.Active, state.Transcript)
		if state.SemanticActiveCellProjection && state.Active.Phase == ActiveCellMutable {
			state.Active = normalizeActiveStableRange(state.Active, state.Active.Enqueued.End)
		}
		// A2 第二刀：active 不再单独铸提交；active-only 替换与全会话路径统一
		// 走 transcript 规划（memo 命中时为空转）。
		syncHistoryEffectsForTranscript(&state)
		refreshTranscriptOverlayPager(&state)
	case WarmTranscriptLayoutAction:
		// 装载期布局预热块（P16）：只填 cell 行缓存，不碰 ledger。装载已结束
		// 后仍有缺口时，同一入口续跑收尾规划（sync 内的收尾预热门会继续按块
		// 补齐，最后一块完成的那次直接铸出提交）；无缺口时空转。
		if state.HistoryEffects.DeferHistoryDelivery {
			state.HistoryEffects.transcriptLayoutWarmContinue = warmTranscriptLayoutChunk(&state)
		} else if state.HistoryEffects.transcriptLayoutWarmCells > 0 &&
			state.HistoryEffects.transcriptLayoutWarmCells < len(state.Transcript.Cells) {
			syncHistoryEffectsForTranscript(&state)
		}
	case SetActiveCellAction:
		if a.Active.Phase == ActiveCellInactive {
			state.Active = ActiveCellState{}
			refreshTranscriptOverlayPager(&state)
			break
		}
		// Mounting a new cell is a durable boundary, but it must not install a
		// malformed range ledger. Scene-derived all-zero ranges remain valid
		// during migration; populated ranges use the same invariant as updates.
		next := a.Active.Clone()
		if state.SemanticActiveCellProjection {
			next = normalizeActiveStableRange(next, next.Enqueued.End)
		}
		if next.ValidateStreamingRanges() == nil {
			state.Active = next
			syncHistoryEffectsForTranscript(&state)
			refreshTranscriptOverlayPager(&state)
		}
	case UpdateActiveCellAction:
		// Mutable stream updates are the one place where latest-wins coalescing
		// is safe. The reducer still validates the original cell/revision fence
		// and the complete source-range invariant before publishing the snapshot.
		if reduceActiveCellUpdate(&state, a) == nil {
			// Updating the mounted mutable source cannot alter the finalized
			// transcript prefix; A2 第二刀后 active 不再单独铸提交，统一走
			// transcript 规划（memo 命中即空转）。
			syncHistoryEffectsForTranscript(&state)
			refreshTranscriptOverlayPager(&state)
		}
	case ClearActiveCellAction:
		if clearActiveCellMatches(state.Active, a) {
			state.Active = ActiveCellState{}
			refreshTranscriptOverlayPager(&state)
		}
	case FinalizeActiveCellAction:
		if state.Active.CellID == a.ExpectedActiveCellID &&
			state.Active.Revision == a.ExpectedActiveRevision &&
			(!a.ExpectedActiveKindKnown || state.Active.Kind == a.ExpectedActiveKind) &&
			finalizedCellInSnapshot(a.Snapshot, a.ExpectedActiveCellID, a.ExpectedSceneRevision, a.ExpectedActiveKind, a.ExpectedActiveKindKnown) {
			if finalizedActiveCorrectionTouchesAckedPrefix(state.Active, a.Snapshot) {
				state.HistoryEffects.ProjectionUnknown = true
				state.HistoryEffects.ReconciliationRequired = true
			}
			state.Transcript = NewTranscriptState(a.Snapshot)
			if active, ok := ActiveCellFromTranscript(state.Transcript); ok {
				if state.SemanticActiveCellProjection && active.Phase == ActiveCellMutable {
					active = normalizeActiveStableRange(active, active.Enqueued.End)
				}
				state.Active = active
			} else {
				state.Active = ActiveCellState{}
			}
			syncHistoryEffectsForTranscript(&state)
			refreshTranscriptOverlayPager(&state)
		}
	case InputEvent:
		if controllerPromptInputSequenceStale(state.Bottom, a.Sequence) {
			break
		}
		state.Bottom.PromptInput = a.Text
		state.Bottom.PromptCursor = a.Cursor
		state.Bottom.PromptCursorKnown = true
		state.Bottom.PromptRowsOverride = 0
		state.Bottom.PasteActive = a.PasteActive
		state.Bottom.Focus = BottomFocusPrompt
		recordControllerPromptInputSequence(&state.Bottom, a.Sequence)
	case SetActiveBandAction:
		if state.SemanticActiveCellProjection {
			// Unified production frames derive their mutable body exclusively
			// from Active. Keeping a facade payload here would let a delayed
			// legacy frame replace the Scene source after the cutover.
			break
		}
		state.Bottom.ActiveBandStyled = cloneRenderLines(a.Lines)
		if a.RawLines != nil {
			state.Bottom.ActiveBandLines = append([]string(nil), a.RawLines...)
		} else {
			state.Bottom.ActiveBandLines = render.PlainBackend{}.RenderLines(render.LinesDoc(a.Lines...))
		}
	case ClearActiveBandAction:
		state.Bottom.ActiveBandLines = nil
		state.Bottom.ActiveBandStyled = nil
	case SetSemanticActiveCellProjectionAction:
		state.SemanticActiveCellProjection = a.Enabled
		if a.Enabled {
			// A frame must never retain an old facade payload across the
			// renderer authority boundary. Subsequent facade actions are
			// deliberately ignored below while semantic projection is active.
			state.Bottom.ActiveBandLines = nil
			state.Bottom.ActiveBandStyled = nil
			if state.Active.Phase == ActiveCellMutable {
				state.Active = normalizeActiveStableRange(state.Active, state.Active.Enqueued.End)
				syncHistoryEffectsForTranscript(&state)
			}
		}
	case SetStatusModelsAction:
		state.Bottom.StatusModel = normalizeControllerStatusModel(a.Status)
		state.Bottom.DynamicStatusModel = normalizeControllerDynamicStatusModel(a.Dynamic)
	case SetStatusModelAction:
		state.Bottom.StatusModel = normalizeControllerStatusModel(a.Status)
	case SetDynamicStatusModelAction:
		state.Bottom.DynamicStatusModel = normalizeControllerDynamicStatusModel(a.Dynamic)
	case SetSessionIDLineAction:
		state.Bottom.SessionIDLine = strings.TrimRight(SanitizeTerminalText(a.Line), "\r\n")
	case ShowPromptAction:
		// ShowPrompt is a chrome refresh, not an editor-state replacement. The
		// facade action may be admitted through the deferred FIFO after a newer
		// coalesced InputEvent; retaining the draft prevents that refresh from
		// visually painting an empty prompt over text the user just entered.
		state.Bottom.PromptLine = strings.TrimRight(SanitizeTerminalText(a.Line), "\r\n")
		if !state.Bottom.PromptCursorKnown {
			state.Bottom.PromptCursor = 0
			state.Bottom.PromptCursorKnown = true
			state.Bottom.PromptCursorAbsoluteRow = 0
			state.Bottom.PromptCursorRow = 0
			state.Bottom.PromptCursorCol = 0
		}
		if state.Bottom.PromptTotalRows < 1 {
			state.Bottom.PromptTotalRows = 1
		}
		state.Bottom.PromptRowsOverride = 0
		state.Bottom.PromptReservedRows = 1
		state.Bottom.PromptVisible = true
		state.Bottom.Focus = BottomFocusPrompt
	case SetPromptLineAction:
		// Attachment counts are part of the prompt prefix but not part of the
		// editor draft. Refresh the prefix in place so a send cleanup or
		// /attach mutation cannot leave a stale 📎N badge until the next
		// keystroke, while preserving input, visibility and row allocation.
		state.Bottom.PromptLine = strings.TrimRight(SanitizeTerminalText(a.Line), "\r\n")
	case PromptSubmittedAction:
		// A coordinator can observe a newer draft before the submitted
		// snapshot has reached the actor. Sequence zero in that mode means
		// there is no older revision to fence (the newer draft is revision 1);
		// retain it while still allowing this action to wake the presenter.
		if a.PreserveNewerDraft && a.Sequence == 0 {
			break
		}
		cutoff := recordControllerPromptInputFence(&state.Bottom, a.Sequence)
		// Input callbacks update the responsive coordinator cache without c.mu.
		// A next-draft snapshot can therefore reach the actor while submit echo
		// work is still preparing this barrier. Clear only the submitted version;
		// a genuinely newer draft already belongs to the next prompt.
		if a.Sequence == 0 || a.Sequence >= state.Bottom.PromptInputSequence {
			clearControllerPromptInput(&state.Bottom)
			recordControllerPromptInputSequence(&state.Bottom, cutoff)
		}
	case DiscardPromptAction:
		cutoff := recordControllerPromptInputFence(&state.Bottom, a.Sequence)
		if a.Sequence == 0 || a.Sequence >= state.Bottom.PromptInputSequence {
			clearControllerPromptState(&state.Bottom)
			recordControllerPromptInputSequence(&state.Bottom, cutoff)
		}
	case ClearPromptRowsAction:
		clearControllerPromptRows(&state.Bottom)
	case SetPromptStateAction:
		if controllerPromptInputSequenceStale(state.Bottom, a.Sequence) {
			break
		}
		applyControllerPromptState(&state.Bottom, state.Geometry, a.Line, a.Input, a.Rows, a.CursorRow, a.CursorCol)
		recordControllerPromptInputSequence(&state.Bottom, a.Sequence)
	case TrackPromptInputAction:
		if controllerPromptInputSequenceStale(state.Bottom, a.Sequence) {
			break
		}
		applyControllerPromptState(&state.Bottom, state.Geometry, a.Line, a.Input, a.Rows, a.CursorRow, a.CursorCol)
		recordControllerPromptInputSequence(&state.Bottom, a.Sequence)
	case ResetPromptAction:
		line := strings.TrimRight(SanitizeTerminalText(a.Line), "\r\n")
		state.Bottom.PromptLine = line
		cutoff := recordControllerPromptInputFence(&state.Bottom, a.Sequence)
		// A reset invalidates the draft observed by the caller, not a newer
		// editor snapshot that was already admitted through a coalescing slot.
		// This is the same latest-wins rule as PromptSubmittedAction, but reset
		// also owns the fresh prompt chrome.
		if a.Sequence == 0 || a.Sequence >= state.Bottom.PromptInputSequence {
			clearControllerPromptInput(&state.Bottom)
			recordControllerPromptInputSequence(&state.Bottom, cutoff)
		}
		state.Bottom.PromptRowsOverride = 0
		state.Bottom.PromptReservedRows = 1
		state.Bottom.PromptVisible = true
		state.Bottom.Focus = BottomFocusPrompt
	case SetPromptRowsAction:
		rows := a.Rows
		if rows < 1 {
			rows = 1
		}
		state.Bottom.PromptReservedRows = rows
		state.Bottom.PromptRowsOverride = rows
		state.Bottom.PromptVisible = strings.TrimSpace(state.Bottom.PromptLine) != ""
	case SetPromptNoticeAction:
		state.Bottom.PromptNoticeLine = strings.TrimRight(SanitizeTerminalText(a.Line), "\r\n")
	case SetPromptEditorStatusAction:
		state.Bottom.PromptEditorStatusLine = strings.TrimRight(SanitizeTerminalText(a.Line), "\r\n")
	case SetComposerPreviewAction:
		state.Bottom.ComposerLine = strings.TrimRight(SanitizeTerminalText(a.Line), "\r\n")
		state.Bottom.PopupBelowPrompt = false
		state.Bottom.PopupReservedRows = 0
		state.Bottom.PromptNoticeLine = ""
		state.Bottom.PromptEditorStatusLine = ""
		clearControllerPromptState(&state.Bottom)
		if strings.TrimSpace(state.Bottom.ComposerLine) != "" || len(state.Bottom.PopupLines) > 0 {
			state.Bottom.Focus = BottomFocusPopup
		} else {
			state.Bottom.Focus = BottomFocusNone
		}
	case ClearComposerPreviewAction:
		state.Bottom.ComposerLine = ""
		clearControllerPromptState(&state.Bottom)
		if len(state.Bottom.PopupLines) > 0 {
			state.Bottom.Focus = BottomFocusPopup
		} else {
			state.Bottom.Focus = BottomFocusNone
		}
	case ShowPopupAction:
		state.Bottom.applyPopupShow(a, state.Geometry.Height)
	case ClearPopupAction:
		state.Bottom.applyPopupClear(a)
	case UpdatePopupAction:
		state.Bottom.applyPopupUpdate(a)
	}
	return state
}

func finalizedActiveCorrectionTouchesAckedPrefix(active ActiveCellState, snapshot *scene.Snapshot) bool {
	if snapshot == nil || active.CellID == 0 || active.Acked.End == 0 {
		return false
	}
	for _, cell := range snapshot.Cells {
		if cell == nil || cell.ID != active.CellID {
			continue
		}
		end := active.Acked.End
		return end > len(active.Source) || end > len(cell.Source) || active.Source[:end] != cell.Source[:end]
	}
	return false
}

// transcriptReplacementInvalidatesAckedHistory detects semantic insertions,
// removals, reorders, and corrections that move ahead of bytes already
// confirmed in native scrollback. A viewport repaint cannot repair that
// ordering: the terminal owner must purge the old scrollback epoch and replay
// the current Scene. Appending or extending content after the acknowledged
// prefix remains incremental and does not trigger reconciliation.
func transcriptReplacementInvalidatesAckedHistory(previous, next TranscriptState, effects HistoryEffectQueueState) bool {
	if effects.ledger == nil {
		return false
	}
	// 单遍扫描账本，不再按 cell 物化 map[CellID][]HistoryCommit：旧实现把每个
	// Acked commit（含 Lines 切片头）追加进中间 map，resumed 长会话上每次替换
	// 判定都要重新分配整份已交付历史（生产 pprof：12 分钟 4.19GB，占全部分配
	// 19%）。判定只需要每个 commit 的 CellID / SourceRange，就地比较即可；
	// 任一条件不满足即返回 true，因此与遍历顺序无关，语义与逐 cell 分组一致。
	var previousIndex, nextIndex map[scene.CellID]int
	// Prefix comparisons: for every acked cell the original code compared
	// previous.Cells[:oldAt] with next.Cells[:newAt]. When positions are
	// unchanged (oldAt == newAt) every such comparison is a prefix of the same
	// two arrays, so the largest prefix equality implies all smaller ones —
	// one comparison suffices instead of one per acked cell. Any position
	// change makes the two prefix slices differ in length, so it already
	// invalidates the acknowledged history.
	maxPrefix := -1
	seenAcked := false
	for _, entry := range effects.ledger.byToken {
		if entry.State != HistoryCommitDelivered {
			continue
		}
		seenAcked = true
		if previousIndex == nil {
			previousIndex = transcriptCellIndexes(previous)
			nextIndex = transcriptCellIndexes(next)
		}
		cellID := entry.Commit.CellID
		oldAt, oldOK := previousIndex[cellID]
		newAt, newOK := nextIndex[cellID]
		if !oldOK || !newOK {
			return true
		}
		if oldAt != newAt {
			return true
		}
		if oldAt > maxPrefix {
			maxPrefix = oldAt
		}

		oldCell := previous.Cells[oldAt]
		newCell := next.Cells[newAt]
		if oldCell.Kind != newCell.Kind {
			return true
		}
		// Presentation is a rendering projection of the semantic source. The
		// acked prefix bytes are verified below through each commit's
		// SourceRange; dropping the Presentation comparison here, on the
		// mutable path, and in transcriptSemanticPrefixEqual does not hide a
		// genuine correction of acknowledged bytes. A theme change that
		// affects rendering is handled by SetThemeContextAction (rebasePending),
		// not by the transcript replacement path.
		start, end := entry.Commit.SourceRange.Start, entry.Commit.SourceRange.End
		if start < 0 || end < start || end > len(oldCell.Source) || end > len(newCell.Source) ||
			oldCell.Source[start:end] != newCell.Source[start:end] {
			return true
		}
	}
	if !seenAcked {
		return false
	}
	if maxPrefix >= 0 && !transcriptSemanticPrefixEqual(previous.Cells[:maxPrefix], next.Cells[:maxPrefix]) {
		return true
	}
	return false
}

func transcriptCellIndexes(transcript TranscriptState) map[scene.CellID]int {
	indexes := make(map[scene.CellID]int, len(transcript.Cells))
	for index, cell := range transcript.Cells {
		indexes[cell.ID] = index
	}
	return indexes
}

// transcriptSemanticPrefixEqual verifies the semantic identity of the
// finalized prefix before the first mutable cell. It compares source bytes,
// kind, and cell identity only — Presentation is a rendering projection and
// must not invalidate already-acknowledged native scrollback. A theme change
// that affects rendering is handled by SetThemeContextAction (rebasePending),
// not by the transcript replacement path. The acked source-range byte
// comparison in transcriptReplacementInvalidatesAckedHistory is the authority
// for detecting genuine corrections of acknowledged bytes.
func transcriptSemanticPrefixEqual(previous, next []scene.TranscriptCell) bool {
	if len(previous) != len(next) {
		return false
	}
	for index := range previous {
		left, right := previous[index], next[index]
		if left.ID != right.ID || left.Kind != right.Kind || left.Source != right.Source {
			return false
		}
	}
	return true
}

// transcriptReplacementActiveOnlySnapshot uses the Scene COW/version contract
// before materializing a complete TranscriptState. Every non-active cell with
// the same ID/revision belongs to the same immutable Scene object; only the one
// active cell needs to be detached into actor-owned state.
func transcriptReplacementActiveOnlySnapshot(previous TranscriptState, snapshot *scene.Snapshot, active ActiveCellState) (TranscriptState, bool) {
	if snapshot == nil || snapshot.SceneID == 0 || snapshot.SceneID != previous.SceneID ||
		active.CellID == 0 || active.Phase != ActiveCellMutable {
		return TranscriptState{}, false
	}
	activeAt := -1
	var activeCandidate *scene.TranscriptCell
	nextIndex := 0
	for _, candidate := range snapshot.Cells {
		if candidate == nil {
			continue
		}
		if nextIndex >= len(previous.Cells) {
			return TranscriptState{}, false
		}
		current := previous.Cells[nextIndex]
		if candidate.ID == active.CellID {
			if activeAt >= 0 || current.ID != active.CellID || current.Phase != scene.CellMutable ||
				candidate.Phase != scene.CellMutable || !transcriptCellStaticMetadataEqual(current, *candidate) {
				return TranscriptState{}, false
			}
			activeAt = nextIndex
			activeCandidate = candidate
		} else if !transcriptCellVersionEqual(current, *candidate) {
			return TranscriptState{}, false
		}
		nextIndex++
	}
	if activeAt < 0 || nextIndex != len(previous.Cells) {
		return TranscriptState{}, false
	}

	next := previous
	next.SceneID = snapshot.SceneID
	next.Revision = snapshot.Revision
	next.ContentVersion = snapshot.ContentVersion
	next.Cells[activeAt] = cloneTranscriptCell(*activeCandidate)
	return next, true
}

func transcriptCellVersionEqual(left, right scene.TranscriptCell) bool {
	return left.Revision == right.Revision && transcriptCellStaticMetadataEqual(left, right)
}

func transcriptCellStaticMetadataEqual(left, right scene.TranscriptCell) bool {
	if left.ID != right.ID || left.Sequence != right.Sequence || left.Kind != right.Kind ||
		left.Phase != right.Phase || left.HistoryCommitBlocked != right.HistoryCommitBlocked ||
		left.Boundary != right.Boundary || left.Provenance != right.Provenance ||
		left.ChainKey != right.ChainKey || left.BoundaryGroupKey != right.BoundaryGroupKey ||
		left.CreatedAt != right.CreatedAt {
		return false
	}
	if left.FinalizedAt == nil || right.FinalizedAt == nil {
		return left.FinalizedAt == nil && right.FinalizedAt == nil
	}
	return left.FinalizedAt.Equal(*right.FinalizedAt)
}

// transcriptReplacementOnlyUpdatesActive recognizes the full Scene snapshots
// emitted after each stream delta. The snapshots are still installed as the
// semantic source of truth, but when every non-active cell is byte-for-byte
// unchanged there is no reason to lay out the finalized transcript again.
func transcriptReplacementOnlyUpdatesActive(previous, next TranscriptState, active ActiveCellState) bool {
	if previous.SceneID != next.SceneID ||
		active.CellID == 0 || active.Phase != ActiveCellMutable || len(previous.Cells) != len(next.Cells) {
		return false
	}
	found := false
	for index := range previous.Cells {
		left, right := previous.Cells[index], next.Cells[index]
		if left.ID != active.CellID && right.ID != active.CellID {
			if !transcriptCellUnchangedForActiveOnly(left, right) {
				return false
			}
			continue
		}
		if found || left.ID != active.CellID || right.ID != active.CellID ||
			left.Phase != scene.CellMutable || right.Phase != scene.CellMutable ||
			left.Sequence != right.Sequence || left.Kind != right.Kind ||
			left.HistoryCommitBlocked != right.HistoryCommitBlocked ||
			left.Boundary != right.Boundary || left.Provenance != right.Provenance ||
			left.ChainKey != right.ChainKey || left.BoundaryGroupKey != right.BoundaryGroupKey {
			return false
		}
		found = true
	}
	return found
}

// transcriptCellUnchangedForActiveOnly is the cheap non-active-cell equality used
// by transcriptReplacementOnlyUpdatesActive and by the incremental snapshot
// detach (newTranscriptStateFromSnapshot). The Scene transaction contract makes
// the per-cell Revision the mutation fence (update/finalize must strictly
// increase it), so equal ID+Revision+static metadata identifies the same
// immutable Scene object. Source is still compared as a content guard for
// hand-built or migrated states that bypass the fence.
//
// Presentation/Document is a rendering projection and is deliberately not
// traversed: reflect.DeepEqual over every cell's document tree cost the UI actor
// seconds per authoritative snapshot on long sessions (live: 8k cells,
// plan-max-ms 75s, "UI actor mailbox stalled" drops of tool.completed), while
// theme/presentation changes rebase through SetThemeContextAction instead of the
// transcript replacement path.
func transcriptCellUnchangedForActiveOnly(left, right scene.TranscriptCell) bool {
	if left.ID != right.ID || left.Revision != right.Revision {
		return false
	}
	if !transcriptCellStaticMetadataEqual(left, right) {
		return false
	}
	return left.Source == right.Source
}

func transcriptSnapshotAlreadyInstalled(current TranscriptState, snapshot *scene.Snapshot) bool {
	return snapshot != nil && snapshot.SceneID != 0 && current.SceneID == snapshot.SceneID &&
		current.Revision == snapshot.Revision && current.ContentVersion == snapshot.ContentVersion
}

func activeReplacementInvalidatesAckedHistory(active ActiveCellState, next TranscriptState) bool {
	if active.CellID == 0 || active.Acked.End == 0 {
		return false
	}
	for _, cell := range next.Cells {
		if cell.ID != active.CellID {
			continue
		}
		end := active.Acked.End
		return end > len(active.Source) || end > len(cell.Source) ||
			active.Source[:end] != cell.Source[:end]
	}
	return true
}

// reconcileTranscriptActiveCell merges a semantic Scene snapshot with the
// migration-only streaming ledger already published by the actor. Scene owns
// cell identity/source/revision, while Stable/Enqueued/Acked are physical
// handoff progress and are therefore absent from ReplaceTranscriptAction.
// Append-only Scene updates must carry the physical ranges forward. Scene cell
// revisions and reducer-side active revisions are separate version domains, so
// comparing those counters cannot prove that Stable/Enqueued/Acked are stale.
// Dropping the ranges here makes the next structured overflow handoff start at
// source offset zero and append the already-delivered reasoning/Markdown prefix
// to native history again.
//
// An accepted non-prefix correction still replaces the active state with zero
// ranges; the caller has already marked an acknowledged correction for
// reconciliation. A lower reducer revision remains a stale shadow snapshot and
// keeps the existing active state, as before.
func reconcileTranscriptActiveCell(current ActiveCellState, transcript TranscriptState) ActiveCellState {
	next, ok := ActiveCellFromTranscript(transcript)
	if !ok {
		return ActiveCellState{}
	}
	if current.CellID == 0 || current.Phase == ActiveCellInactive || current.CellID != next.CellID {
		return next
	}
	if current.Kind == next.Kind && strings.HasPrefix(next.Source, current.Source) {
		merged := next.Clone()
		merged.Stable = current.Stable
		merged.Enqueued = current.Enqueued
		merged.Acked = current.Acked
		if next.Source == current.Source {
			if merged.Revision < current.Revision {
				merged.Revision = current.Revision
			}
		} else if merged.Revision <= current.Revision {
			// Preserve the reducer's strict source-update fence even when the
			// independent Scene revision happens to lag or equal it.
			merged.Revision = current.Revision + 1
		}
		return merged
	}
	if current.Revision > next.Revision {
		return current.Clone()
	}
	return next
}

func finalizedCellInSnapshot(snapshot *scene.Snapshot, id scene.CellID, expectedSceneRevision uint64, expectedKind scene.CellKind, expectedKindKnown bool) bool {
	if snapshot == nil || id == 0 {
		return false
	}
	for _, cell := range snapshot.Cells {
		if cell == nil || cell.ID != id ||
			(expectedSceneRevision != 0 && cell.Revision != expectedSceneRevision) ||
			(expectedKindKnown && cell.Kind != expectedKind) {
			continue
		}
		switch cell.Phase {
		case scene.CellCommitted, scene.CellPartiallyHandedOff, scene.CellHandedOff:
			return true
		}
	}
	return false
}

func clearActiveCellMatches(active ActiveCellState, action ClearActiveCellAction) bool {
	if action.ExpectedCellID != 0 && active.CellID != action.ExpectedCellID {
		return false
	}
	return !action.ExpectedKindKnown || active.Kind == action.ExpectedKind
}

func cloneControllerStatusModel(model *style.StatusLineModel) *style.StatusLineModel {
	if model == nil {
		return nil
	}
	clone := *model
	clone.Segments = append([]style.StatusSegment(nil), model.Segments...)
	return &clone
}

func normalizeControllerStatusModel(model style.StatusLineModel) *style.StatusLineModel {
	model = sanitizeStatusLineModel(model)
	if style.StatusLineBlank(model) {
		model = style.StatusLineModel{State: style.RunReady}
	}
	return cloneControllerStatusModel(&model)
}

func normalizeControllerDynamicStatusModel(model *style.StatusLineModel) *style.StatusLineModel {
	if model == nil {
		return nil
	}
	value := sanitizeStatusLineModel(*model)
	if style.StatusLineBlank(value) {
		return nil
	}
	return cloneControllerStatusModel(&value)
}

func applyControllerPromptState(bottom *BottomPaneState, geometry GeometryState, line string, input string, rows int, cursorRow int, cursorCol int) {
	if bottom == nil {
		return
	}
	line, input, rows, cursorRow, cursorCol = normalizeFixedPromptInputState(line, input, rows, cursorRow, cursorCol)
	previousInput := bottom.PromptInput
	preserveLogicalCursor := bottom.PromptCursorKnown && previousInput == input && bottom.PromptCursor >= 0 && bottom.PromptCursor <= len([]rune(input))
	bottom.PromptLine = line
	bottom.PromptInput = input
	bottom.PromptReservedRows = rows
	bottom.PromptTotalRows = rows
	bottom.PromptRowsOverride = 0
	bottom.PromptViewportStart = 0
	bottom.PromptCursorAbsoluteRow = cursorRow
	bottom.PromptCursorRow = cursorRow
	bottom.PromptCursorCol = cursorCol
	if preserveLogicalCursor {
		// InputEvent already supplied the authoritative rune offset for this
		// unchanged source. Do not reverse-map a visual cursor against a stale
		// pre-probe width; Layout will remeasure it at the current generation.
	} else if geometry.Width > 0 {
		if cursor, ok := interactiveInputCursorAtVisualRow([]rune(input), terminalVisibleWidth(line), geometry.Width, cursorRow, cursorCol); ok {
			bottom.PromptCursor = cursor
			bottom.PromptCursorKnown = true
		} else {
			bottom.PromptCursorKnown = false
		}
	} else {
		// The facade action carries visual coordinates but no rune offset. Until
		// a measured geometry exists they remain display-state only; guessing
		// with an 80-column fallback would poison future resize reflow.
		bottom.PromptCursorKnown = false
	}
	bottom.PromptVisible = true
	bottom.Focus = BottomFocusPrompt
}

func controllerPromptInputSequenceStale(bottom BottomPaneState, sequence uint64) bool {
	if sequence == 0 {
		// Unversioned facade actions retain their legacy FIFO semantics. Unified
		// prompt producers carry the coordinator-assigned sequence.
		return false
	}
	if sequence <= bottom.PromptInputClearedThrough {
		return true
	}
	return sequence < bottom.PromptInputSequence
}

func recordControllerPromptInputSequence(bottom *BottomPaneState, sequence uint64) {
	if bottom != nil && sequence > bottom.PromptInputSequence {
		bottom.PromptInputSequence = sequence
	}
}

// recordControllerPromptInputFence advances the invalidation barrier. A
// zero-valued lifecycle action has no explicit cutoff, so fence the newest
// version already observed by the reducer rather than allowing a delayed
// versioned projection to resurrect it.
func recordControllerPromptInputFence(bottom *BottomPaneState, sequence uint64) uint64 {
	if bottom == nil {
		return sequence
	}
	if sequence == 0 {
		sequence = bottom.PromptInputSequence
	}
	if sequence > bottom.PromptInputClearedThrough {
		bottom.PromptInputClearedThrough = sequence
	}
	return sequence
}

func clearControllerPromptInput(bottom *BottomPaneState) {
	if bottom == nil {
		return
	}
	bottom.PromptInput = ""
	bottom.PromptCursor = 0
	bottom.PromptCursorKnown = true
	bottom.PromptCursorAbsoluteRow = 0
	bottom.PromptCursorRow = 0
	bottom.PromptCursorCol = 0
	bottom.PromptTotalRows = 1
	bottom.PromptViewportStart = 0
	bottom.PromptRowsOverride = 0
	bottom.PasteActive = false
}

func clearControllerPromptState(bottom *BottomPaneState) {
	if bottom == nil {
		return
	}
	bottom.PromptLine = ""
	clearControllerPromptInput(bottom)
	bottom.PromptCursorKnown = false
	bottom.PromptTotalRows = 0
	bottom.PromptVisible = false
	bottom.PromptReservedRows = 0
}

// clearControllerPromptRows releases the visible prompt footprint while
// retaining the editor draft. ClearPrompt is a physical-row transition; the
// coordinator deliberately keeps typed text so a later ShowPrompt can repaint
// it after streaming output or an async notice.
func clearControllerPromptRows(bottom *BottomPaneState) {
	if bottom == nil {
		return
	}
	bottom.PromptLine = ""
	bottom.PromptCursorAbsoluteRow = 0
	bottom.PromptCursorRow = 0
	bottom.PromptCursorCol = 0
	bottom.PromptTotalRows = 0
	bottom.PromptViewportStart = 0
	bottom.PromptRowsOverride = 0
	bottom.PromptVisible = false
	bottom.PromptReservedRows = 0
}

func refreshTranscriptOverlayPager(state *UIControllerState) {
	if state == nil || !state.TranscriptOverlay.Active {
		return
	}
	model, width, rows := transcriptOverlayPagerInputs(*state)
	state.TranscriptOverlay.Pager.Reconcile(model, width, rows)
}

func transcriptOverlayPagerInputs(state UIControllerState) (TranscriptPagerModel, int, int) {
	width := state.Geometry.Width
	if width < 1 {
		width = 80
	}
	height := state.Geometry.Height
	if height < 1 {
		height = minFullScreenListHeight
	}
	model := NewTranscriptPagerModel(TranscriptPagerSnapshot{
		Transcript: state.Transcript,
		Active:     state.Active,
	})
	model.ExpandAll = state.TranscriptOverlay.Pager.ExpandAll
	return model, width, transcriptPagerViewportRows(height)
}

// transcriptPagerLeaseMatches accepts a zero lease only for migration tests
// and compatibility callers. The live alternate-screen pager always supplies
// its lease id, so stale input cannot mutate a newer overlay.
func transcriptPagerLeaseMatches(overlay TranscriptOverlayState, leaseID uint64) bool {
	return leaseID == 0 || overlay.LeaseID == leaseID
}
