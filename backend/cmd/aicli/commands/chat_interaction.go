package commands

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/boundary"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/cell"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/motion"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/render"
	outputpkg "github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/render/output"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/renderengine"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/scene"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/style"
	runtimechatcore "github.com/wwsheng009/ai-agent-runtime/internal/chatcore"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimegoal "github.com/wwsheng009/ai-agent-runtime/internal/goal"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/planmode"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/siteaccount"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// chatTerminalWriterState is the lock-free snapshot of the unified terminal
// writer binding consumed by control-sequence adapters (terminal title, bell,
// editor mode switches). See terminalWriterSnapshot.
type chatTerminalWriterState struct {
	unified bool
	session *ui.TerminalSession
}

type chatInteractionCoordinator struct {
	session       *ChatSession
	writer        io.Writer
	surfaceWriter bool
	surface       *ui.FixedBottomSurface
	// geometrySync 是 L5-2 Batch A 几何门面（ui.GeometrySyncPort）：SetSurface
	// 就绪时注入，surface==nil 时为 nil（调用方安全降级为无探针路径）。
	// 几何族调用（探针/读宽）一律经此门面，不得直读 surface 几何方法
	// （门禁：TestChatGeometryFamilyDirectReadsFrozen，方案 §2 D2-a ①）。
	geometrySync ui.GeometrySyncPort
	// popupPort 是 L5-2 Batch B popup 门面（ui.PopupPort）：SetSurface 就绪时
	// 注入（unified 直投 Show/Update/ClearPopupAction 到 controller，handle
	// 分配上移到门面边界；legacy/compat 回落 surface 本地实现），surface==nil
	// 时为 nil，调用方经 chatSessionPopupPort 安全降级。
	// popup 族调用（含 HasActivePopup 读）一律经此门面，不得直读 surface
	// （门禁：TestChatPopupFamilyDirectReadsFrozen，方案 §2 D1）。
	// 读取点分布在命令处理器与编辑器回调，不保证持有 c.mu；因此与 uiSurface
	// 同理用原子指针存储（SetSurface/Shutdown 为唯一写点）。
	popupPort atomic.Pointer[ui.PopupPort]
	// prompt-editor 门面（L5-2c）：composer 状态行与编辑器预算一律经此门面，
	// 不得直读 surface（门禁：TestChatPopupFamilyDirectReadsFrozen 邻近族）；
	// 与 popupPort 同生命周期（SetSurface/Shutdown 为唯一写点）。
	promptEditorPort atomic.Pointer[ui.PromptEditorPort]
	// ActiveBand 视口门面（L5-2b，D2-a ②）：流式视口（宽+行）一律经此门面，
	// 不得直读 surface（门禁：TestChatGeometryFamilyDirectReadsFrozen）；
	// 与 popupPort 同生命周期（SetSurface/Shutdown 为唯一写点）。
	activeBandViewportPort atomic.Pointer[ui.ActiveBandViewportPort]
	// uiSurface 是 actor 侧（reduceUIAction）读取 surface 的原子指针：
	// reducer 不得持有 c.mu 获取 surface（生产者可能在持 c.mu 时投递
	// durable action，mailbox 满时避免锁环）；surface 自带锁。
	uiSurface atomic.Pointer[ui.FixedBottomSurface]
	// geometryWatcherStop terminates the unified idle-resize watcher. Windows
	// consoles have no SIGWINCH, and the unified presenter only probes on a
	// flush effect, so an otherwise idle session would never observe a window
	// resize (the layout keeps the old width until the next keypress).
	geometryWatcherStop chan struct{}
	// geometryWatcherDone closes when the watcher goroutine has returned. Stop
	// waits on it so no probe can touch the surface while shutdown tears the
	// terminal ownership down.
	geometryWatcherDone chan struct{}
	geometryWatcherMu   sync.Mutex
	// geometryWatchObservation is the watcher's settle filter state: a size is
	// only published after it has been observed unchanged for
	// geometryWatchSettleTicks. Guarded by geometryWatcherMu.
	geometryWatchObservation geometryObservation
	// geometryWatchProbe is a test seam for the idle geometry watcher. Production
	// leaves it nil and probes through the compatibility surface, which keeps a
	// single raw-probe authority (TerminalDriver.ProbeSize). Accessed under
	// geometryWatcherMu because the watcher goroutine reads it every tick.
	geometryWatchProbe func() (width, height int, ok bool)

	// replayedHistorySessionMu/ID 记录最近一次**授权式**（装载标记）转录发布
	// 的 runtime session 身份：同一个进程内切到不同会话时，发布漏斗据此开启
	// 新的交付代次（见 noteArmedTranscriptSession）。装载收尾会在后台 goroutine
	// 上发布，因此这里用独立互斥锁而不是 c.mu。
	replayedHistorySessionMu sync.Mutex
	replayedHistorySessionID string

	mu            sync.Mutex
	promptVisible bool
	// promptInputMu protects the editor-facing draft independently from c.mu.
	// Runtime rendering can hold c.mu while formatting or writing terminal
	// bytes; a per-key editor callback must never wait for that work merely to
	// retain its latest text/cursor snapshot.
	promptInputMu     sync.RWMutex
	promptInput       string
	promptCursor      int
	promptInputSeq    uint64
	promptPasteActive bool
	promptPastes      *ui.DraftPastes
	promptInputClosed atomic.Bool
	// promptInputDispatch* holds the newest input snapshot that could not be
	// admitted to the bounded actor mailbox immediately. It is a separate
	// ingress retry state, never a second terminal writer.
	promptInputDispatchMu      sync.Mutex
	promptInputDispatchPending *ui.InputEvent
	promptInputDispatchRunning bool
	// promptEditorStatusDispatch* is the non-blocking ingress for the
	// coalescable editor context line. It is separate from the input snapshot
	// because the latter carries cursor/paste semantics while this action is a
	// pure latest-wins presentation hint.
	promptEditorStatusDispatchMu      sync.Mutex
	promptEditorStatusDispatchPending *ui.SetPromptEditorStatusAction
	promptEditorStatusDispatchRunning bool
	promptRenderedOnSurface           bool
	thinkingActive                    bool
	streamingActive                   bool
	streamRendered                    bool
	streamMode                        assistantStreamMode
	finalizingAssistantProjection     bool
	streamRenderedPrefixLen           int
	streamEnqueuedPrefixLen           int
	// streamPresentationDeferred keeps assistant text out of irreversible
	// scrollback after reasoning closes. The first assistant chunk can look
	// plain while a later chunk/final snapshot reveals Markdown; once the
	// plain block chrome has been written there is no safe way to remove it
	// from a non-rewritable writer.
	streamPresentationDeferred bool
	// streamTrailingLF is the assistant-stream open-row cursor (Phase C).
	// true  = cursor already at column 0 (row boundary / never opened a row)
	// false = mid-line content was written without a row terminator
	// Only writeIndentedStreamingDeltaLocked / residual inline paths set false;
	// start, reset, writeRows, and closeOpenRow keep/restore true.
	streamTrailingLF   bool
	streamLines        int
	streamDisplayLines int
	streamBuffer       strings.Builder
	streamRuneDelay    time.Duration
	maxChunkDelay      time.Duration
	promptDelay        time.Duration
	promptSeq          uint64
	promptAdvanceFn    func() bool
	liveStreamFn       func() bool
	waitingActive      bool
	// waitingWatchdogSeq 是"等待态脱离 run"看门狗的代数：闭包校验序号，旧定时器
	// 自然失效（重复置位/清态后无需手动停止）。
	waitingWatchdogSeq uint64
	agentStage         chatAgentStage
	agentStageDetail   string
	inputMode          chatInputMode
	inputModeBase      chatInputMode
	inputLeaseSeq      uint64
	inputLease         *chatInputModeLease

	reasoningActive   bool
	reasoningRendered bool
	// reasoningMarkdownMode is set when live streaming detected that the
	// reasoning content classifies as markdown; the scrollback is then held
	// back and the whole document is rendered once at finalize time.
	reasoningMarkdownMode bool
	// reasoningTrailingLF mirrors streamTrailingLF for the reasoning band only.
	// Kept separate so reasoning/assistant interleave does not share mid-line state.
	reasoningTrailingLF bool
	reasoningMeta       string
	reasoningBuffer     strings.Builder
	shutdown            bool
	// shutdownPublished mirrors shutdown for lock-free presenter probes. The
	// coordinator mutex cannot be used by primaryTerminalGeometry because that
	// probe runs on the actor's effect-delivery path.
	shutdownPublished atomic.Bool

	// —— 统一 block boundary 决策状态（切片 11，INV-GAP-03）——
	// lastBlockMeta 是前一完整块的 boundary 元数据（ID 空 = 尚无完整块）。
	// gap 决策委托 boundary.ResolveGap 规则表，不再从前一次调用的全局
	// 布尔（completeBlockOutput）推断；ActiveBand/status/prompt/popup
	// 与 filtered/empty event 不触碰本状态（INV-GAP-05）。
	lastBlockMeta boundary.CellMeta
	// gapPreWritten 表示 prompt 重绘（writePromptGapLocked）已把"下一完整
	// 块前的语义 gap"提前写出；下一个完整块提交时不再重复写 gap。
	gapPreWritten bool
	// streamCellID 是当前 assistant 流的 boundary 身份：同一流内所有
	// 残差 chunk 共享该 ID（ResolveGap 同 ID → 稠密），与后续独立块不同。
	streamCellID string
	// assistantBoundaryGroupID joins the legacy reasoning and assistant cells
	// that belong to one response without reusing tool ChainKey semantics.
	assistantBoundaryGroupID string
	// supplementBlockSeq / errorBlockSeq 为无 historyCell 的完整块
	// （reasoning supplement divider、error 块）分配稳定 boundary ID。
	supplementBlockSeq uint64
	errorBlockSeq      uint64

	// textParityFn 是渲染层切换的运行时双跑对照探针（切片 9）：每个完整块
	// 在 writeRowsLocked 提交后，把"本块实际写出的行序列（含跨块 gap 空行）"
	// 交给探针。真实运行时由 bridge 注入（对照 Scene 快照 RenderText 的对应
	// 片段，统计 mismatch 供 /debug 审计）；nil 时完全无行为变化（默认）。
	textParityFn func(blockRows []string)

	// blockSourceFn 是 Scene presenter 模式的完整块行源（P3 切换）：非 nil
	// 时，writeRowsLocked 的可见行序列改由该函数返回的行替换——即完整块
	// 文本以 Scene 投影（LayoutTranscript 分组 + 样式 chrome）为权威，旧
	// cell source 仅保留交互状态语义。返回空表示 Scene 侧尚无对应分组，
	// 此时回退旧行（保持可见性，探针会报告 mismatch）。nil（默认）保持
	// 旧路径不变。由 bridge 在 feature flag（AICLI_SCENE_PRESENTER）开启
	// 时注入，关闭时注入 nil。
	blockSourceFn func(blockRows []string) []string

	// Two-region stream state: the controller owns the mutable ActiveBand while
	// stable rendered chunks move through a bounded, animated scrollback queue.
	// Enqueued and emitted source offsets stay distinct so queued content never
	// reappears in the live tail and finalization can drain without replay.
	activeStream *ui.ActiveStreamController
	// activeCellShadowID/Revision fence the migration-only AppState mirror of
	// ActiveStreamController. They are identity sequencing facts, not terminal
	// effect cursors; the legacy coordinator remains the production renderer.
	activeCellShadowID       scene.CellID
	activeCellShadowRevision uint64
	renderEngine             *renderengine.Engine
	framePump                *renderengine.FramePump
	// UI actor（Phase 1，实施指南任务 2/3/5）：业务 producer 只投递 action，
	// reducer 经 legacy adapter 生成相同输出。惰性创建，见 ensureUIActor。
	uiActor     *ui.UIController
	uiActorMu   sync.RWMutex
	uiActorOnce sync.Once
	// unifiedRenderer selects the AppState -> TerminalSession primary path.
	// FixedBottomSurface may remain enabled as a compatibility state facade, but
	// its physical writer is fenced before primaryPresenter is attached.
	// Tests that do not enable this switch retain the legacy writer.
	unifiedRenderer         bool
	terminalWritesAbandoned bool
	primaryPresenter        *ui.TerminalSessionPresenter
	terminalSession         *ui.TerminalSession
	// renderGateway（Phase 6 production factory）:interactive 会话安装的
	// gateway；terminal bytes 经其提交，供 /debug 与收尾 Close。
	renderGateway   *outputpkg.RenderOutputGateway
	renderGatewayID string
	// renderOutputFile（--render-output-file）：非空时在 gateway 装配时挂一个
	// FileSink mirror，把全部 terminal wire 字节镜像落盘（console 渲染不变）。
	renderOutputFile string
	// terminalExecutor remains a diagnostic compatibility alias. New code must
	// use primaryPresenter so effect binding and shutdown stay paired.
	terminalExecutor *ui.TerminalSessionExecutor
	// terminalWriterSnapshot mirrors {unifiedRenderer, terminalSession} for the
	// control-sequence adapters. Those adapters run inside
	// renderengine.WriteTerminalText, which holds the shared terminal write
	// lock; taking c.mu there inverts the paint-path lock order
	// (c.mu -> surface.mu -> terminalWriteMu) and deadlocks the session.
	// Writers refresh the snapshot under c.mu.
	terminalWriterSnapshot atomic.Pointer[chatTerminalWriterState]
	activeFrameDue         time.Time
	activeFrameGeneration  uint64
	stableCommitQueue      []activeStableCommitLine
	stableCommitTimerSeq   uint64
	stableCommitDelay      time.Duration
	stableCommitCatchUp    bool
	// Synthetic surfaces normally drain synchronously. Queue-policy tests set
	// this flag to advance commits explicitly without wall-clock timers.
	stableCommitManual            bool
	stableCommitBelowExit         time.Time
	stableCommitLastExit          time.Time
	dynamicStatusStarted          time.Time
	dynamicStatusCompletedElapsed time.Duration
	dynamicStatusCompleted        bool
	dynamicStatusCompletedAt      time.Time
	dynamicStatusTimerSeq         uint64
	// diagnosticNotice 是后台子系统（mesh peer 断连等）warning 在动态栏上的
	// 单行展示文本：整行临时覆盖活动行、到期自动清除，绝不写入 transcript
	// 历史。历史信息流只承载会话语义，后台告警噪声不得淹没正文。
	diagnosticNotice      string
	diagnosticNoticeUntil time.Time
	diagnosticNoticeSeq   uint64
	// resumeSummaryNotice / resumeSummaryStartedAt 是排队中的恢复「结束」事件：
	// 进度行（加载/恢复/装载）全部退场后才投递到动态栏；耗时从整段恢复的起点
	// （进度状态的 started）算起，而不是从加载结束之后算起。
	resumeSummaryNotice    string
	resumeSummaryStartedAt time.Time
	// resumeProgress 是会话恢复（启动补齐较早页 / 会话内 /resume、/load）在
	// 动态栏上的进度行：单行、临时、结束即清除，绝不进入 transcript。前台
	// 活动存在时让位（见 applyResumeProgressLocked）。
	resumeProgress *chatResumeProgressState
	// startupProgress 是「进入会话之前」的后台能力装载（工具面 / skills /
	// runtime host / supervision 平面）在动态栏上的进度行：单行、临时、结束即
	// 清除，绝不进入 transcript。前台活动存在时让位（见
	// applyStartupProgressLocked）。与 resumeProgress 分开，避免把「启动装载」
	// 误标成「恢复历史」。
	startupProgress *chatStartupProgressState
	// internalRunSeq 记录内部轮次（supervision auto-wake 等不经过
	// sendMessage/StartWaiting 协议的 run）的启动次数；waitingInternalRunSeq
	// 在 StartWaiting 时快照。CompleteWaiting 只有在两者相等时才允许冻结
	// "Worked for" 摘要：否则会把已结束的前台 turn 的完成摘要覆盖到正在运行
	// 的内部轮次上（事故：状态行显示 "Worked for 28m 41s" 后 transcript 仍在
	// 继续输出）。归属判定见 finishWaiting / ResetRunStateKind。
	internalRunSeq        uint64
	waitingInternalRunSeq uint64
	// runStatusSeq fences internal completion against a newer foreground or
	// background run taking ownership of the composer.
	runStatusSeq uint64
	// webStatusLane 把 aicli.chat.dynamic_status 的 EventBus 发布移出 c.mu
	// 临界区（reducer 外发布）：updateSurfaceStatusLocked 只在锁内构建快照并
	// 非阻塞入队（满时丢最旧帧、保序 latest-wins），专用 goroutine 锁外保序
	// 发布。即使未来出现慢/阻塞订阅者，也不会回压到持有 c.mu 的 UI reducer
	// 或会话内部路径（历史事故：一个不消费 SSE 的 web 客户端即可经同步
	// Bus.Publish 把 agent 循环 + UI actor + 停滞看门狗同时钉死）。
	webStatusLaneOnce sync.Once
	webStatusLane     chan webDynamicStatusMessage
	webStatusLaneStop chan struct{}
	// gatewayStatusLane 把网关状态同步移出 c.mu 临界区：活动状态转换（tool /
	// streaming / approval…）在锁内只做共享核心（gatewayagent.SessionStateStore）
	// 的变更检测与非阻塞入队，实际 SESSION_UPDATE 推送由专用 goroutine 完成
	// （容量 1，latest-wins）。与 webStatusLane 同因：慢/阻塞的网关写入不得
	// 回压持有 c.mu 的 UI reducer。
	gatewayStatusLaneOnce sync.Once
	gatewayStatusLane     chan gatewayStatusSyncMessage
	gatewayStatusLaneStop chan struct{}
	// surfaceStatus 缓存最近一次 updateSurfaceStatusLocked 的结构化状态。
	// 动态状态 tick 用它在每秒钟重建状态行：SetRetrying/SetNotice 等入口
	// 写入的状态不落在 agentStage/activity flags 上，若 tick 重新派生会
	// 丢失 retry 状态（计时行每 tick 闪回 idle）。语义判断仍走 kind。
	surfaceStatus         chatSurfaceStatus
	persistentStatusModel style.StatusLineModel
	dynamicStatusModel    *style.StatusLineModel
	statusModelsCached    bool
	activeTools           map[string]chatActiveTool
	activeToolSequence    uint64
	commandCellSequence   uint64
	lastCommandCellID     string

	// assistantTurnTranscript is the source-backed authoritative record for the
	// current assistant turn. It is kept separate from the mutable streamBuffer
	// so final divergence and resize reflow can reason from source ranges
	// instead of terminal history.
	transcript *assistantTurnTranscript
	// Last-turn transcript debug mirrors survive resetStreamLocked so
	// DebugSummary remains useful after finalization.
	streamLastFinalDivergence  assistantFinalDivergence
	streamLastTranscriptBlocks int
	streamLastTranscriptBytes  int

	// softEmitted* tracks the source-backed committed tail that still sits in
	// the surface soft rewrite window. Resize reflow re-formats this range from
	// Markdown/plain source and rewrites only those rows; older scrollback stays
	// irreversible.
	softEmittedSourceStart int
	softEmittedSourceEnd   int
	softEmittedLines       []string
	softEmittedWidth       int
	// softEmittedSegments preserves atomic source-chunk boundaries so the soft
	// window can drop whole older chunks when it hits SoftOutputTailMaxLines
	// without inventing a mid-chunk source start.
	softEmittedSegments []softEmittedSegment
	// softCommitWriting is true while drainActiveStableCommitLocked writes the
	// soft-committed batch. Foreign writeTextLocked paths clear soft ownership
	// so tool/notice output cannot pollute the 1:1 rewrite window.
	softCommitWriting bool
}

type softEmittedSegment struct {
	sourceStart int
	sourceEnd   int
	lines       []string
}

type activeStableCommitLine struct {
	text       string // formatted text ready for writeLineLocked
	source     string // original Markdown source chunk
	sourceEnd  int    // absolute end offset in full source
	enqueuedAt time.Time
	// commitBand is set on the last rendered line of a source chunk so the
	// ActiveBand hide (CommitStablePrefix) happens only after scrollback write.
	// Committing earlier leaves a visible hole while the animated queue drains.
	commitBand bool
}

// blockGap is an explicit cross-block separator decision. Content spacing
// belongs in formatter rows (including "" blank rows); cross-message
// separation is decided by the caller and never inferred from pollution flags
// such as completeBlockOutput.
type blockGap int

const (
	gapNone blockGap = iota
	gapBlank
)

// renderedAssistantChunk is the shared newline-ownership contract for stable
// enqueue, residual finalize, and soft reflow. Lines never carry trailing LFs;
// writeLineLocked alone terminates each row. leading structural newlines from
// Format differentials are resolved in markdownFullPrefixSuffixLocked before
// this chunk is built (Phase B will replace that strip with rows-delta).
type renderedAssistantChunk struct {
	lines []string
}

func (ch renderedAssistantChunk) empty() bool {
	return len(ch.lines) == 0 || (len(ch.lines) == 1 && ch.lines[0] == "")
}

// normalizeWriteLines is the single place that turns a pre-styled block into
// writeLine-ready rows: strip the block terminator, keep internal blank rows,
// drop CR. writeCompleteBlock / supplement / user / error paths use this
// directly; assistant stream paths go through buildRenderedAssistantChunk.
func normalizeWriteLines(rendered string) []string {
	rendered = strings.TrimRight(rendered, "\r\n")
	if rendered == "" {
		return nil
	}
	parts := strings.Split(rendered, "\n")
	lines := make([]string, len(parts))
	for i, part := range parts {
		lines[i] = strings.TrimSuffix(part, "\r")
	}
	return lines
}

// buildRenderedAssistantChunk normalizes a formatter/plain suffix into
// writeLine-ready rows. FormatAssistantRendered runs once here so enqueue,
// residual, and soft reflow cannot drift on indent/sanitize.
func buildRenderedAssistantChunk(rendered string) renderedAssistantChunk {
	if strings.TrimSpace(rendered) == "" {
		// Whitespace-only suffixes (terminators, indentation leftovers) carry no
		// visible assistant content. FormatAssistantRendered would turn them into
		// indent-only rows; keep the chunk empty so the stream contract holds.
		return renderedAssistantChunk{}
	}
	return renderedAssistantChunk{lines: normalizeWriteLines(ui.FormatAssistantRendered(rendered))}
}

type chatActiveTool struct {
	key      string
	detail   string
	display  string
	sequence uint64
}

// chatAgentStage describes the agent-specific phase that is more precise than
// the legacy Ready/Waiting/Thinking/Streaming activity flags.
type chatAgentStage string

// chatInputMode describes what the active prompt will do with the next input.
// It is intentionally independent from the agent stage: configuration and
// other local modals may own input while the agent itself is idle.
type chatInputMode string

// chatInputModeLease gives each modal prompt a distinct input owner. A lease
// may be released out of order without changing the mode owned by a newer one.
type chatInputModeLease struct {
	generation uint64
	mode       chatInputMode
	previous   *chatInputModeLease
	released   bool
}

const (
	chatAgentStageIdle             chatAgentStage = ""
	chatAgentStagePlanning         chatAgentStage = "planning"
	chatAgentStageToolRunning      chatAgentStage = "tool_running"
	chatAgentStageAwaitingApproval chatAgentStage = "awaiting_approval"
	chatAgentStageAwaitingAnswer   chatAgentStage = "awaiting_answer"
	chatAgentStageStopping         chatAgentStage = "stopping"
	chatAgentStageCompleted        chatAgentStage = "completed"
	chatAgentStageFailed           chatAgentStage = "failed"
)

const (
	chatInputModeChat         chatInputMode = ""
	chatInputModeApproval     chatInputMode = "approval_decision"
	chatInputModeAnswer       chatInputMode = "question_answer"
	chatInputModeSelection    chatInputMode = "selection"
	chatInputModeConfirmation chatInputMode = "confirmation"
	chatInputModeSecret       chatInputMode = "secret_input"
	chatInputModePanel        chatInputMode = "panel_navigation"
)

const (
	activeStableCommitTickDelay  = 33 * time.Millisecond
	activeStableCatchUpDepth     = 8
	activeStableCatchUpOldestAge = 120 * time.Millisecond
	activeStableCatchUpExitDepth = 2
	activeStableCatchUpExitAge   = 40 * time.Millisecond
	activeStableCatchUpExitHold  = 250 * time.Millisecond
	activeStableCatchUpReenter   = 250 * time.Millisecond
	activeStableSevereDepth      = 64
	activeStableSevereAge        = 300 * time.Millisecond
)

func normalizeChatInputMode(mode chatInputMode) chatInputMode {
	switch chatInputMode(strings.ToLower(strings.TrimSpace(string(mode)))) {
	case chatInputModeApproval:
		return chatInputModeApproval
	case chatInputModeAnswer:
		return chatInputModeAnswer
	case chatInputModeSelection:
		return chatInputModeSelection
	case chatInputModeConfirmation:
		return chatInputModeConfirmation
	case chatInputModeSecret:
		return chatInputModeSecret
	case chatInputModePanel:
		return chatInputModePanel
	default:
		return chatInputModeChat
	}
}

func normalizeChatAgentStage(stage chatAgentStage) chatAgentStage {
	switch chatAgentStage(strings.ToLower(strings.TrimSpace(string(stage)))) {
	case chatAgentStagePlanning:
		return chatAgentStagePlanning
	case chatAgentStageToolRunning:
		return chatAgentStageToolRunning
	case chatAgentStageAwaitingApproval:
		return chatAgentStageAwaitingApproval
	case chatAgentStageAwaitingAnswer:
		return chatAgentStageAwaitingAnswer
	case chatAgentStageStopping:
		return chatAgentStageStopping
	case chatAgentStageCompleted:
		return chatAgentStageCompleted
	case chatAgentStageFailed:
		return chatAgentStageFailed
	default:
		return chatAgentStageIdle
	}
}

func chatAgentStageIsTerminal(stage chatAgentStage) bool {
	stage = normalizeChatAgentStage(stage)
	return stage == chatAgentStageCompleted || stage == chatAgentStageFailed
}

func chatAgentStageBlocksReady(stage chatAgentStage) bool {
	stage = normalizeChatAgentStage(stage)
	return stage != chatAgentStageIdle && !chatAgentStageIsTerminal(stage)
}

func newChatInteractionCoordinator(session *ChatSession) *chatInteractionCoordinator {
	interactive := session == nil || (!session.NoInteractive && !session.JSONOutput)
	motion.SetGlobal(motion.NewPolicy(motion.Config{Interactive: interactive}))
	width := ui.GetTerminalWidth()
	if width <= 0 {
		width = 80
	}
	engine := renderengine.NewEngine()
	activeStream := ui.NewActiveStreamController(width, ui.ActiveBandRows(ui.GetTerminalHeight()))
	activeStream.SetRenderCache(engine.Cache())
	coord := &chatInteractionCoordinator{
		session:           session,
		writer:            os.Stdout,
		surfaceWriter:     true,
		streamRuneDelay:   6 * time.Millisecond,
		maxChunkDelay:     90 * time.Millisecond,
		promptDelay:       120 * time.Millisecond,
		stableCommitDelay: activeStableCommitTickDelay,
		renderEngine:      engine,
		framePump:         engine.Pump(),
		// Cursor starts at row boundary. Zero-value false would make the first
		// writeRowsLocked/closeOpenRow inject a phantom blank into history
		// replay (RenderAssistant) while live streams set this true on start —
		// the live-vs-replay blank-count skew.
		streamTrailingLF: true,
		activeStream:     activeStream,
		transcript:       &assistantTurnTranscript{},
	}
	if session != nil && session.RuntimeEventBridge != nil {
		// 渲染层双跑文本对照（切片 9）：bridge 已存在（事件循环先于交互启动）
		// 时直接接线；否则由 ensureChatRuntimeEventBridge 在 bridge 创建后注入。
		coord.textParityFn = session.RuntimeEventBridge.checkTextParity
		// Scene presenter 模式（AICLI_SCENE_PRESENTER=1）：完整块可见行以
		// Scene 投影为权威；flag 关闭时 sceneBlockSource 返回 nil，行为不变。
		coord.blockSourceFn = session.RuntimeEventBridge.sceneBlockSource()
	}
	// 交互式会话登记为进程级诊断出口：mesh 等后台 goroutine 的 warning
	// 在动态栏上以单行临时提示显示（不进 transcript 历史）；直接写 stderr
	// 会盖住底部状态栏。非交互 / JSON 模式由 registerChatDiagnosticSink
	// 自行忽略（见 chat_diagnostic.go）。
	registerChatDiagnosticSink(coord)
	return coord
}

// SetTextParityProbe 注入渲染层双跑对照探针（切片 9）：每个完整块提交后
// 回调 blockRows（含跨块 gap 空行）。nil 清除探针。只在启动接线期调用，
// 不与 writeRowsLocked 并发（探针在 c.mu 内触发）。
func (c *chatInteractionCoordinator) SetTextParityProbe(fn func(blockRows []string)) {
	if c == nil {
		return
	}
	c.textParityFn = fn
}

// SetBlockSource 注入 Scene presenter 模式的完整块行源（P3 切换）。非 nil
// 时 writeRowsLocked 的行序列以返回值为准；nil 恢复旧路径。只在启动接线期
// 调用，不与 writeRowsLocked 并发（回调在 c.mu 内触发）。
func (c *chatInteractionCoordinator) SetBlockSource(fn func(blockRows []string) []string) {
	if c == nil {
		return
	}
	c.blockSourceFn = fn
}

// The coordinator keeps the legacy framePump field for compatibility with
// synthetic tests, while production scheduling goes through Engine's intent
// facade. These helpers also make hand-built coordinators degrade safely.
func (c *chatInteractionCoordinator) renderIntentPending(key string) bool {
	if c == nil {
		return false
	}
	if c.renderEngine != nil {
		return c.renderEngine.Pending(key)
	}
	return c.framePump != nil && c.framePump.Pending(key)
}

func (c *chatInteractionCoordinator) scheduleRenderIntent(key, reason string, delay time.Duration, fn func()) {
	if c == nil {
		return
	}
	if c.renderEngine != nil {
		c.renderEngine.Invalidate(key, reason, delay, fn)
		return
	}
	if c.framePump != nil {
		c.framePump.Schedule(key, delay, fn)
	}
}

func (c *chatInteractionCoordinator) cancelRenderIntent(key string) {
	if c == nil {
		return
	}
	if c.renderEngine != nil {
		c.renderEngine.Cancel(key)
		return
	}
	if c.framePump != nil {
		c.framePump.Cancel(key)
	}
}

func (c *chatInteractionCoordinator) SetWriter(writer io.Writer) {
	if c == nil || writer == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writer = writer
	c.surfaceWriter = writer == os.Stdout
}

func (c *chatInteractionCoordinator) SetSurface(surface *ui.FixedBottomSurface) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.shutdown {
		c.mu.Unlock()
		return
	}
	if c.unifiedRenderer && surface != nil {
		// A replacement facade must never revive its legacy terminal writer
		// after the presenter has become the primary physical owner.
		if c.primaryPresenter != nil {
			surface.FencePhysicalWrites()
		} else if surface.PhysicalWritesEnabled() {
			surface.SetPhysicalWritesEnabled(false)
		}
	}
	if surface == nil || !surface.Enabled() {
		c.reconcilePendingStableCommitLocked(c.streamBuffer.String())
	}
	if surface != nil && c.renderEngine != nil {
		surface.SetEngine(c.renderEngine)
	}
	previousSurface := c.surface
	c.surface = surface
	// 几何门面与 surface 生命周期绑定：就绪即注入，卸载/替换即清空
	// （surface==nil 时调用方安全降级为无探针路径，L5-2 Batch A D2-a ①）。
	// popup 门面同生命周期绑定（L5-2 Batch B D1）：unified 直投 controller、
	// legacy 回落 surface；状态查询源随 actor 存活动态判定。
	// prompt-editor 门面（L5-2c）同生命周期绑定：unified 直投状态行 action /
	// 预算走渲染器同源投影，legacy 回落 surface。
	// ActiveBand 视口门面（L5-2b）同生命周期绑定：unified 走渲染链几何投影
	// （geometry.Width + ActiveBandRows），legacy 回落 surface 终端缓存。
	if surface != nil {
		c.geometrySync = surface
		port := ui.NewPopupPort(surface, c.popupBottomPaneState)
		c.popupPort.Store(&port)
		promptPort := ui.NewPromptEditorPort(surface, c.promptEditorState)
		c.promptEditorPort.Store(&promptPort)
		viewportPort := ui.NewActiveBandViewportPort(surface, c.activeBandGeometry)
		c.activeBandViewportPort.Store(&viewportPort)
	} else {
		c.geometrySync = nil
		c.popupPort.Store(nil)
		c.promptEditorPort.Store(nil)
		c.activeBandViewportPort.Store(nil)
	}
	if c.session != nil {
		// The coordinator and session must reference the same physical surface.
		// Command/prompt overlays resolve their surface from ChatSession while
		// transcript writes resolve it from the coordinator; allowing those
		// references to diverge creates a raw stdout writer beside the owned
		// viewport and replays already-rendered rows during modal transitions.
		c.session.Surface = surface
	}
	if previousSurface != nil && previousSurface != surface {
		previousSurface.SetUIActorPoster(nil)
		previousSurface.SetAlternateScreenLeaseTransport(nil)
	}
	if surface != nil {
		// Phase 1 任务 4 生产接线：facade 组（band/status/prompt/popup）
		// 内部只投递 action，由 UI actor 经 Apply 同步应用。
		// Surface facade calls are projected back into the actor. Reducer-owned
		// calls use the causal follow-up lane; calls reached while the coordinator
		// lock is held use the non-blocking deferred FIFO lane so they cannot wait
		// on the actor's bounded mailbox.
		surface.SetUIActorPoster(c.postSurfaceFacadeAction)
		if c.primaryPresenter != nil {
			surface.SetAlternateScreenLeaseTransport(c.primaryPresenter)
		}
	}
	c.uiSurface.Store(surface)
	c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
	if c.activeStream != nil && c.activeStream.Active() && c.surfaceOutputActiveLocked() {
		_ = c.publishActiveStreamFrameLocked(true)
	}
	// Mounting a surface establishes its initial bottom-pane projection. The
	// facade posts that projection to the UI actor, so SetSurface must not
	// return while a prior terminal owner can still apply the initial frame.
	// Besides making the mount boundary deterministic, this closes the window
	// in which a caller could replace a terminal writer while the actor still
	// owns a queued physical legacy paint. This is a one-time mount barrier,
	// not a producer-side synchronization path for streaming or editor input.
	actor := c.currentUIActor()
	c.mu.Unlock()
	if actor != nil {
		actor.WaitIdle()
	}
}

// SetPrimaryPresenter attaches the sole physical terminal presenter after the
// legacy FixedBottomSurface writer has been fenced. It is deliberately a
// coordinator-level operation: accepting a presenter while an enabled legacy
// surface can still write would create a split primary terminal authority.
func (c *chatInteractionCoordinator) SetPrimaryPresenter(presenter *ui.TerminalSessionPresenter) bool {
	if c == nil || presenter == nil {
		return false
	}
	c.mu.Lock()
	if c.shutdown || (c.surface != nil && c.surface.PhysicalWritesEnabled()) {
		c.mu.Unlock()
		return false
	}
	if c.primaryPresenter == presenter {
		c.mu.Unlock()
		return true
	}
	if c.primaryPresenter != nil {
		// A live primary owner cannot be replaced in place. The physical fence is
		// deliberately one-way after cutover, so replacement must use a complete
		// session teardown/rebuild rather than leave any interval with zero or
		// two terminal writers.
		c.mu.Unlock()
		return false
	}
	if !presenter.Attach() {
		c.mu.Unlock()
		return false
	}
	c.primaryPresenter = presenter
	c.unifiedRenderer = true
	c.terminalSession = presenter.Session()
	c.terminalExecutor = presenter.Executor()
	c.refreshTerminalWriterSnapshotLocked()
	// 把 executor 的 recovery-loop 诊断接到 pprof /debug/pprof/executor 端点，
	// 使真实 resume 会话的逐次 recovery flush 状态可观测（观测手段）。
	ui.SetExecutorDiagProvider(c.terminalExecutor.RecoveryDiag)
	if c.session != nil {
		c.session.TerminalSession = c.terminalSession
		c.session.TerminalSessionExecutor = c.terminalExecutor
	}
	surface := c.surface
	c.mu.Unlock()
	if surface != nil {
		c.warnIfAbsoluteRowsUnreliable(surface)
		surface.FencePhysicalWrites()
		surface.SetAlternateScreenLeaseTransport(presenter)
	}
	c.startGeometryWatcher()
	presenter.Request()
	return true
}

// warnIfAbsoluteRowsUnreliable records a one-shot diagnostic when the host
// console addresses CUP against a scrolled or wider screen buffer.
//
// The unified inline projection writes absolute rows; on such a console those
// rows do not map to the visible window, so repaints can land on hidden buffer
// cells (observed as content jumping or appearing twice after a resize). This
// does not change behaviour — the session still starts — but it makes the
// condition visible in the session debug log instead of being misdiagnosed as a
// history-model bug.
func (c *chatInteractionCoordinator) warnIfAbsoluteRowsUnreliable(surface *ui.FixedBottomSurface) {
	if c == nil || surface == nil {
		return
	}
	screen := surface.ScreenGeometry()
	if screen.AbsoluteRowsReliable() {
		return
	}
	writeSessionDebugInfo(c.session, fmt.Sprintf(
		"[render] absolute row addressing is unreliable on this console: window origin row=%d buffer width=%d window width=%d; inline repaint may land on hidden buffer rows (resize the console window to the buffer origin, or set the buffer width equal to the window width)",
		screen.WindowOriginRow, screen.BufferWidth, screen.WindowWidth), false)
}

// geometryWatchInterval is the idle resize poll cadence. It must be well above
// a console size query (a single cheap ioctl) and well below human perception,
// because this is the only resize signal on platforms without SIGWINCH.
const geometryWatchInterval = 120 * time.Millisecond

// geometryWatchSettleTicks is how many consecutive identical observations are
// required before a new size is published. Dragging a window edge produces a
// stream of intermediate widths; publishing each one would advance the layout
// generation repeatedly and force a full repaint (plus a history rebase) per
// intermediate size, which is exactly the churn users see while zooming.
const geometryWatchSettleTicks = 2

// geometryObservation is the settle-filter state for one probe source.
type geometryObservation struct {
	width       int
	height      int
	stableTicks int
}

// startGeometryWatcher begins the unified-mode idle geometry watcher. It is
// idempotent and is only started after the presenter is attached, so legacy
// sessions (and tests without a presenter) keep their existing probe cadence.
//
// The cadence is the only resize signal on Windows (no SIGWINCH) and covers the
// idle-session case where the presenter's flush-driven probe never runs.
//
// The watcher only observes and posts. It never lays out, reflows or writes
// terminal bytes: the Resize barrier reaches the reducer and the presenter
// composition happens on the executor worker as usual.
func (c *chatInteractionCoordinator) startGeometryWatcher() {
	if c == nil {
		return
	}
	c.geometryWatcherMu.Lock()
	if c.geometryWatcherStop != nil {
		c.geometryWatcherMu.Unlock()
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	c.geometryWatcherStop = stop
	c.geometryWatcherDone = done
	c.geometryWatcherMu.Unlock()
	go func() {
		defer close(done)
		c.runGeometryWatcher(stop)
	}()
}

func (c *chatInteractionCoordinator) stopGeometryWatcher() {
	if c == nil {
		return
	}
	c.geometryWatcherMu.Lock()
	stop := c.geometryWatcherStop
	done := c.geometryWatcherDone
	c.geometryWatcherStop = nil
	c.geometryWatcherDone = nil
	c.geometryWatcherMu.Unlock()
	if stop == nil {
		return
	}
	select {
	case <-done:
	default:
		close(stop)
		// Bounded wait: a probe in flight is a single size query. If the
		// goroutine is wedged, shutdown must not hang on it.
		select {
		case <-done:
		case <-time.After(geometryWatcherStopGrace):
		}
	}
}

// geometryWatcherStopGrace bounds how long shutdown waits for an in-flight
// geometry probe to finish.
const geometryWatcherStopGrace = 250 * time.Millisecond

func (c *chatInteractionCoordinator) runGeometryWatcher(stop <-chan struct{}) {
	ticker := time.NewTicker(geometryWatchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			// The ticker is the throttle; force the probe so a resize that lands
			// right after a tick is observed on the next one (the surface-level
			// interval check would otherwise skip roughly every other tick).
			c.pollUnifiedGeometrySettled()
		}
	}
}

// pollUnifiedGeometrySettled applies the watcher's settle filter and then
// delegates to pollUnifiedGeometry.
//
// A live window drag reports a different width on every tick. Publishing each
// intermediate value advances LayoutGeneration and rebases every pending
// history payload, so the renderer repaints (and re-wraps) repeatedly while the
// user is still dragging — the "messy while zooming" experience. Requiring the
// same measurement on consecutive ticks collapses a drag into one publish at
// the size the user actually stopped at.
func (c *chatInteractionCoordinator) pollUnifiedGeometrySettled() {
	if c == nil {
		return
	}
	width, height, ok := c.probeUnifiedGeometry(0)
	if !ok {
		return
	}
	c.geometryWatcherMu.Lock()
	observation := c.geometryWatchObservation
	settled := false
	switch {
	case observation.width == width && observation.height == height:
		observation.stableTicks++
		settled = observation.stableTicks >= geometryWatchSettleTicks
	default:
		observation = geometryObservation{width: width, height: height, stableTicks: 1}
	}
	c.geometryWatchObservation = observation
	c.geometryWatcherMu.Unlock()
	if !settled {
		return
	}
	c.publishUnifiedGeometry(width, height)
}

// pollUnifiedGeometry probes the host terminal and forwards a changed size to
// the actor. This is the resize path for an idle session: there is no stream
// paint and no effect to piggyback the presenter's probe on.
//
// minInterval <= 0 forces the probe. It reports whether a Resize was accepted
// by the actor.
func (c *chatInteractionCoordinator) pollUnifiedGeometry(minInterval time.Duration) bool {
	if c == nil {
		return false
	}
	width, height, ok := c.probeUnifiedGeometry(minInterval)
	if !ok {
		return false
	}
	return c.publishUnifiedGeometry(width, height)
}

// probeUnifiedGeometry performs one geometry observation without publishing it.
func (c *chatInteractionCoordinator) probeUnifiedGeometry(minInterval time.Duration) (width, height int, ok bool) {
	if c == nil {
		return 0, 0, false
	}
	if c.shutdownPublished.Load() {
		return 0, 0, false
	}
	surface := c.uiSurface.Load()
	if surface == nil {
		return 0, 0, false
	}
	c.geometryWatcherMu.Lock()
	probe := c.geometryWatchProbe
	c.geometryWatcherMu.Unlock()
	if probe != nil {
		width, height, ok = probe()
	} else {
		if !surface.IdleGeometryWatchEnabled() {
			return 0, 0, false
		}
		width, height, ok = surface.RefreshTerminalGeometryProbe(minInterval)
	}
	if !ok || width < 1 || height < 1 {
		return 0, 0, false
	}
	return width, height, true
}

// publishUnifiedGeometry forwards a measured size to the actor when it differs
// from the reducer-authoritative geometry.
func (c *chatInteractionCoordinator) publishUnifiedGeometry(width, height int) bool {
	if c == nil || width < 1 || height < 1 {
		return false
	}
	actor := c.currentUIActor()
	if actor == nil {
		return false
	}
	geometry := actor.Geometry()
	if geometry.Width == width && geometry.Height == height {
		return false
	}
	// Applied=true: the surface probe has already refreshed the cached
	// dimensions and the adapter must not probe again (resize feedback loop).
	// TryPost keeps the watcher non-blocking when the bounded mailbox is full;
	// the next tick retries the same measurement.
	if actor.TryPost(ui.Resize{Width: width, Height: height, Applied: true}) {
		c.RequestUnifiedFrame()
		return true
	}
	return false
}

// primaryTerminalGeometry is a read-only geometry bridge for the presenter.
// It deliberately reads only the surface's cached terminal dimensions; layout
// and terminal writes remain exclusively in the actor/presenter path. Without
// an attached surface it fails closed instead of falling back to a raw
// term.GetSize (P1-2b §2.2): a second probe authority behind the actor would
// race the driver probe and break the single-authority geometry contract.
func (c *chatInteractionCoordinator) primaryTerminalGeometry() (width, height int, ok bool) {
	if c == nil {
		return 0, 0, false
	}
	if c.shutdownPublished.Load() {
		return 0, 0, false
	}
	// This probe is called synchronously from UIController's effect delivery
	// path. It must stay independent of c.mu so actor progress can never depend
	// on a producer-side coordinator lock. uiSurface is published atomically when
	// SetSurface changes ownership and cleared during shutdown.
	surface := c.uiSurface.Load()
	if surface != nil {
		if width, height, ok = surface.TerminalGeometry(); ok {
			return width, height, true
		}
	}
	return 0, 0, false
}

func (c *chatInteractionCoordinator) SupportsLiveStream() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shutdown {
		return false
	}
	return c.supportsLiveStreamLocked()
}

func (c *chatInteractionCoordinator) supportsLiveStreamLocked() bool {
	if c == nil || c.shutdown || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return false
	}
	if c.liveStreamFn != nil {
		return c.liveStreamFn()
	}
	if c.writer != os.Stdout {
		return false
	}
	stdoutInfo, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return stdoutInfo.Mode()&os.ModeCharDevice != 0
}

func (c *chatInteractionCoordinator) shouldLiveStreamOutputLocked() bool {
	return c.supportsLiveStreamLocked() && !c.surfaceOutputActiveLocked()
}

func (c *chatInteractionCoordinator) PrintPrompt() {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return
	}
	if !shouldDisplayInteractivePrompt(c.session) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shutdown || !c.isReadyLocked() {
		return
	}
	c.promptSeq++
	c.setPromptPasteActive(false)
	draft := c.promptInputSnapshotState()
	if c.promptVisible || c.thinkingActive || c.streamingActive || c.reasoningActive {
		return
	}
	prompt := formatSessionUserPrompt(c.session)
	if c.writer == os.Stdout && c.surface != nil && c.surface.ShowPrompt(prompt) {
		c.promptVisible = true
		c.promptRenderedOnSurface = true
		c.preparePromptGapLocked(false)
		if draft.text != "" {
			rows := c.currentPromptDisplayRowsLocked()
			cursorRow, cursorCol := c.currentPromptCursorPositionLocked()
			c.surface.SetPromptInputStateVersioned(prompt, draft.text, rows, cursorRow, cursorCol, draft.sequence)
		}
		return
	}
	c.promptRenderedOnSurface = false
	c.preparePromptGapLocked(true)
	// Unified production content is owned by the Scene/AppState pipeline and
	// writeTextLocked fails closed for it, so this legacy write is a no-op there.
	// Marking promptVisible after a no-op paint permanently suppresses every
	// later PrintPrompt attempt (the guard above returns while promptVisible
	// stays true): the composer never appears again for that session. That is
	// how a startup resume can end up with no prompt row at all when the
	// fixed-bottom surface is not attached yet. Leave the flag untouched so the
	// next attempt (or the actor surface path) can still render the prompt.
	if c.unifiedRenderer {
		return
	}
	c.writeTextLocked(prompt)
	if draft.text != "" {
		c.writeTextLocked(draft.text)
	}
	c.promptVisible = true
}

// ShowAnswerPrompt repaints the bottom prompt row as the input row for an
// interactive answer (ask_user_question). The answer is deliberately merged
// into the regular user prompt instead of a dedicated popup input row: the
// text and the cursor are published through PromptInput/PromptCursor
// (InputEvent), so the terminal cursor always follows the end of the typed
// answer instead of being pinned to the first column after a static label.
//
// Unlike PrintPrompt it does not require a Ready session: questions can arrive
// in the middle of a running turn and must be able to take over the bottom
// prompt immediately.
func (c *chatInteractionCoordinator) ShowAnswerPrompt() bool {
	if c == nil || c.session == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shutdown || c.session.NoInteractive || c.session.JSONOutput {
		return false
	}
	if c.writer != os.Stdout || !c.surfaceOutputActiveLocked() {
		return false
	}
	prompt := formatSessionUserPrompt(c.session)
	if !c.surface.ShowPrompt(prompt) {
		return false
	}
	c.promptSeq++
	c.promptVisible = true
	c.promptRenderedOnSurface = true
	c.setPromptPasteActive(false)
	c.preparePromptGapLocked(false)
	return true
}

func formatSessionUserPrompt(session *ChatSession) string {
	attachmentCount := 0
	if session != nil {
		attachmentCount = len(session.ImagePaths)
	}
	return ui.FormatUserPromptWithAttachments(attachmentCount)
}

func promptDisplayText(session *ChatSession) string {
	attachmentCount := 0
	if session != nil {
		attachmentCount = len(session.ImagePaths)
	}
	return ui.UserPromptText(attachmentCount)
}

func (c *chatInteractionCoordinator) updateSurfaceStatusLocked(s chatSurfaceStatus) {
	if c == nil || c.shutdown {
		return
	}
	if s.kind == chatSurfaceStatusAttention && strings.TrimSpace(s.detail) == "" &&
		c.surfaceStatus.kind == chatSurfaceStatusAttention {
		s.detail = c.surfaceStatus.detail
	}
	c.surfaceStatus = s
	if c.session != nil && c.session.TitleNotifier != nil {
		c.session.TitleNotifier.SetBaseState(chatTitleStateForSurface(chatSurfaceTitleState(s)))
	}
	now := time.Now()
	c.updateDynamicStatusClockLocked(s, now)
	c.repaintStatusModelsLocked()
	c.publishGatewaySurfaceStatusLocked(s, now)
	c.enqueueWebDynamicStatusLocked(s, now)
}

// repaintStatusModelsLocked 用缓存的 surfaceStatus 重建两条状态行模型并重绘。
// 状态迁移（updateSurfaceStatusLocked）与诊断提示到期（状态未变、只有动态栏
// 内容过期）共用同一条构建/重绘路径，避免两处渲染规则漂移。
func (c *chatInteractionCoordinator) repaintStatusModelsLocked() {
	if c == nil || c.shutdown {
		return
	}
	now := time.Now()
	width := ui.GetTerminalWidth()
	persistentModel := buildChatPersistentStatusModelForWidth(c.session, width)
	dynamicModel := c.appendStatusHintsLocked(buildChatDynamicStatusModelForWidthInputModeCompletionAndEscAt(
		c.surfaceStatus,
		width,
		c.inputMode,
		c.dynamicStatusElapsedLocked(now),
		c.dynamicStatusCompleted,
		c.dynamicStatusCompletedAt,
		chatEscapeInterruptAvailable(c.session),
	))
	c.persistentStatusModel = cloneChatStatusLineModel(persistentModel)
	c.dynamicStatusModel = cloneChatStatusLineModelPointer(dynamicModel)
	c.statusModelsCached = true
	if c.surface == nil {
		return
	}
	c.surface.SetStatusModels(persistentModel, dynamicModel)
	c.surface.SetPromptNoticeLine(buildChatPromptNoticeLineForWidth(c.session, c.surfaceStatus, width))
	c.surface.SetSessionIDLine(buildChatSessionIDLine(c.session))
	c.scheduleDynamicStatusTickLocked(now)
}

// diagnosticNoticeTTL 是动态栏诊断提示的驻留时长。后台 warning 是瞬时事件、
// 不是会话语义：到期必须自动让位给活动行/空闲态，否则告警会永久占据动态栏。
var diagnosticNoticeTTL = 6 * time.Second

// ShowDiagnosticNotice 把一条后台诊断（mesh peer 降级 warning 等）投递到
// 动态栏：单行、临时、整行覆盖活动行，绝不进入 transcript 历史。返回 false
// 表示当前没有可接收的交互式会话，调用方应回退 stderr。
//
// 可被后台 goroutine 调用：内部只持 c.mu 更新缓存模型并投递 surface action，
// 不产生裸终端字节；连续告警在同一个动态栏上 latest-wins，不会堆叠。
func (c *chatInteractionCoordinator) ShowDiagnosticNotice(line string) bool {
	return c.showTransientStatusNotice(formatChatDiagnosticNoticeLine(line, ui.GetTerminalWidth()), diagnosticNoticeTTL)
}

// ShowResumeSummaryNotice 把会话恢复的「结束」事件（恢复汇总：轮数/条数/耗时、
// 必要时含停放团队提示）投递到动态栏。它与后台诊断共用同一条瞬时通道（整行、
// 临时、绝不进入 transcript 历史），只是驻留更久：这是本轮恢复的结论行，用户
// 需要来得及看到；顺序上必须在进度行（加载/恢复/装载）退场之后显现，由
// queueResumeSummaryNotice 负责排队与时机。
func (c *chatInteractionCoordinator) ShowResumeSummaryNotice(text string) bool {
	return c.showTransientStatusNotice(text, resumeSummaryNoticeTTL)
}

// showTransientStatusNotice 是动态栏瞬时提示的唯一落点：整行覆盖活动行、到期
// 由 refreshDiagnosticNoticeTick 清除并恢复正常活动行。formatted 为空（被宽度
// 压掉或没有可展示内容）时返回 false，调用方应回退到其它通道。
func (c *chatInteractionCoordinator) showTransientStatusNotice(formatted string, ttl time.Duration) bool {
	if c == nil || formatted == "" {
		return false
	}
	if ttl <= 0 {
		ttl = diagnosticNoticeTTL
	}
	c.mu.Lock()
	if c.shutdown || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		c.mu.Unlock()
		return false
	}
	c.diagnosticNotice = formatted
	c.diagnosticNoticeUntil = time.Now().Add(ttl)
	c.repaintStatusModelsLocked()
	c.scheduleDiagnosticNoticeExpiryLocked()
	c.mu.Unlock()
	return true
}

// scheduleDiagnosticNoticeExpiryLocked 为当前诊断提示安排一次到期清除。重复
// 告警只替换同一 render intent（latest-wins），不会堆叠定时器。
func (c *chatInteractionCoordinator) scheduleDiagnosticNoticeExpiryLocked() {
	if c == nil || c.shutdown || c.diagnosticNotice == "" {
		return
	}
	delay := time.Until(c.diagnosticNoticeUntil)
	if delay < 10*time.Millisecond {
		delay = 10 * time.Millisecond
	}
	c.diagnosticNoticeSeq++
	sequence := c.diagnosticNoticeSeq
	c.scheduleRenderIntent(renderengine.FrameKeyDiagnosticNotice, "diagnostic-notice", delay, func() {
		// Phase 1（IR-11）：回调只投递 action，业务在 reducer 内执行。
		c.postScheduledUIAction(ui.Timer{Key: renderengine.FrameKeyDiagnosticNotice, Generation: sequence})
	})
}

// refreshDiagnosticNoticeTick 是到期清除的 reducer 端实现（chat_ui_actor.go
// 的 FrameKeyDiagnosticNotice 分支）。清除后走同一条状态行构建路径恢复正常
// 活动行；sequence 过期或会话关闭时静默跳过。
func (c *chatInteractionCoordinator) refreshDiagnosticNoticeTick(sequence uint64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if sequence != c.diagnosticNoticeSeq || c.shutdown {
		return
	}
	if time.Now().Before(c.diagnosticNoticeUntil) {
		return
	}
	c.diagnosticNotice = ""
	c.diagnosticNoticeUntil = time.Time{}
	c.repaintStatusModelsLocked()
}

// formatChatDiagnosticNoticeLine 把一条后台诊断压成动态栏可用的单行文本：
// 换行/制表符折叠为空格（多行告警会把单行动态栏挤成多行），去掉冗余的
// "Warning:" 前缀，并按终端宽度紧凑截断。返回空串表示没有可展示内容。
func formatChatDiagnosticNoticeLine(line string, width int) string {
	flat := strings.Join(strings.Fields(line), " ")
	if flat == "" {
		return ""
	}
	if trimmed, ok := trimDiagnosticNoticePrefix(flat); ok {
		flat = trimmed
	}
	if flat == "" {
		return ""
	}
	if width <= 0 {
		width = 80
	}
	const prefix = "⚠ "
	budget := width - ui.DisplayWidth(prefix)
	if budget < 8 {
		budget = 8
	}
	return prefix + compactStatusValue(flat, budget)
}

// trimDiagnosticNoticePrefix 去掉告警文本自带的 "Warning:" 前缀：动态栏已经
// 用 ⚠ + warning 角色表达告警语义，前缀只浪费一行宽度。
func trimDiagnosticNoticePrefix(text string) (string, bool) {
	const prefix = "Warning:"
	if len(text) < len(prefix) || !strings.EqualFold(text[:len(prefix)], prefix) {
		return text, false
	}
	return strings.TrimSpace(text[len(prefix):]), true
}

// webDynamicStatusLaneCapacity 是 web 动态状态发布通道容量。状态发布频率低
// （状态开始/切换/结束各一次），少量缓冲足够；满时丢最旧帧保持 FIFO，
// 仍是 latest-wins。
const webDynamicStatusLaneCapacity = 16

// webDynamicStatusMessage 是移出 c.mu 的 web 动态状态发布快照。
// sessionID / eventBus 在入队时（持 c.mu）快照，发布 goroutine 不再触碰
// *ChatSession：回合中的 syncRuntimeSessionFromChatMode 会替换
// session.RuntimeSession，锁外读该指针与写方构成数据竞争（-race 实证）。
type webDynamicStatusMessage struct {
	sessionID string
	eventBus  *runtimeevents.Bus
	payload   map[string]interface{}
	at        time.Time
}

// webDynamicStatusPayloadLocked 在 TUI 动态状态行变化（开始/切换/结束）时构建
// aicli.chat.dynamic_status 发布快照，web 客户端经 SSE 同步显示与 aicli chat
// 一致的活动状态行（如 "◦ Retrying step=1 … attempt=1/10 …"）。
//
// payload 约定（web_schema.go §5.1 映射 + 前端 app.js dynamic_status 处理）：
//   - active:        bool，false 表示回到 idle，前端应清除状态行；
//   - text:          状态行前置文本（不含 "(N • esc to interrupt)" 时钟后缀），
//     completed 终态时为 "Worked for …"；
//   - role:          style.Role 语义（warning/reasoning/tool/progress/success…），
//     前端据此着色；
//   - interruptible: bool，是否显示 "(N • esc to interrupt)"；
//   - started_at:    RFC3339 起始时刻（非零时），前端本地每秒推进时钟；
//   - elapsed_ms:    发布时刻已流逝毫秒（前端首帧对齐）。
//
// 时钟由 updateSurfaceStatusLocked 触发一次、前端本地推进，避免每秒占用
// EventBus；idle（active=false）事件保证状态行及时清除。
//
// 本函数只在 c.mu 临界区内做纯内存构建（无锁外副作用），返回的 payload
// 始终非 nil。
func (c *chatInteractionCoordinator) webDynamicStatusPayloadLocked(s chatSurfaceStatus, now time.Time) map[string]interface{} {
	payload := map[string]interface{}{
		"active": false,
	}
	// 与 TUI 同一规则：完成摘要只属于非运行状态，运行中的内部轮次不能被
	// 上一轮冻结的 "Worked for …" 覆盖（web 状态行与 TUI 保持一致）。
	if c.dynamicStatusCompleted && !s.isRunning() && s.kind != chatSurfaceStatusAttention {
		payload["active"] = true
		payload["text"] = formatChatDynamicStatusCompletion(c.dynamicStatusElapsedLocked(now), c.dynamicStatusCompletedAt)
		payload["role"] = string(style.RoleSuccess)
	} else if action, role, interruptible := chatDynamicStatusAction(s, c.inputMode); action != "" {
		payload["active"] = true
		payload["text"] = "◦ " + action
		payload["role"] = string(role)
		payload["interruptible"] = interruptible
		if !c.dynamicStatusStarted.IsZero() {
			payload["started_at"] = c.dynamicStatusStarted.UTC().Format(time.RFC3339)
		}
		payload["elapsed_ms"] = c.dynamicStatusElapsedLocked(now).Milliseconds()
	}
	return payload
}

// enqueueWebDynamicStatusLocked 在持 c.mu 期间只做快照 + 非阻塞入队，实际
// EventBus 发布由 webDynamicStatusPublisher 在锁外完成。调用方（持锁的
// updateSurfaceStatusLocked 等）绝不因 web 发布而阻塞——即使订阅者（如
// SSE 转发器）遇到停滞的浏览器客户端，回压也只停在锁外发布 goroutine。
func (c *chatInteractionCoordinator) enqueueWebDynamicStatusLocked(s chatSurfaceStatus, now time.Time) {
	if c == nil || c.session == nil || c.session.LocalRuntimeHost == nil || c.session.LocalRuntimeHost.EventBus == nil {
		return
	}
	msg := webDynamicStatusMessage{
		sessionID: chatDebugSessionID(c.session),
		eventBus:  c.session.LocalRuntimeHost.EventBus,
		payload:   c.webDynamicStatusPayloadLocked(s, now),
		at:        now,
	}
	c.webStatusLaneOnce.Do(func() {
		c.webStatusLane = make(chan webDynamicStatusMessage, webDynamicStatusLaneCapacity)
		if c.webStatusLaneStop == nil {
			c.webStatusLaneStop = make(chan struct{})
		}
		go c.webDynamicStatusPublisher()
	})
	select {
	case c.webStatusLane <- msg:
		return
	default:
	}
	// 队列满：丢最旧一帧再补位，保持 FIFO 顺序（latest-wins）。
	select {
	case <-c.webStatusLane:
	default:
	}
	select {
	case c.webStatusLane <- msg:
	default:
		// 与消费者竞争时仍满：放弃本帧（消费者将读到更新的快照）。
	}
}

// webDynamicStatusPublisher 是锁外保序发布消费者：发布顺序 == 入队顺序，
// 不持任何 coordinator 锁；慢/阻塞订阅者只停住该 goroutine。Shutdown 关闭
// webStatusLaneStop 后退出，队列中未发布的帧在进程收尾阶段丢弃即可。
func (c *chatInteractionCoordinator) webDynamicStatusPublisher() {
	for {
		select {
		case msg := <-c.webStatusLane:
			c.publishWebDynamicStatusEvent(msg)
		case <-c.webStatusLaneStop:
			return
		}
	}
}

// publishWebDynamicStatusEvent 把快照发布到会话 EventBus（锁外）。
func (c *chatInteractionCoordinator) publishWebDynamicStatusEvent(msg webDynamicStatusMessage) {
	if msg.eventBus == nil {
		return
	}
	msg.eventBus.Publish(runtimeevents.Event{
		Type:      chatWebDynamicStatusBusEvent,
		SessionID: msg.sessionID,
		Timestamp: msg.at.UTC(),
		Payload:   msg.payload,
	})
}

// gatewayStatusSyncMessage 是移出 c.mu 的网关状态同步快照：入队时（持 c.mu）
// 只快照 session 指针，同步 goroutine 不再读 c.session 字段。
type gatewayStatusSyncMessage struct {
	session *ChatSession
}

// publishGatewaySurfaceStatusLocked 把实时活动状态投影到共享网关状态存储
// （gatewayagent.SessionStateStore，见 chat_gateway_attention.go 的映射）。
// 每秒 tick 也会调用本函数：只有 (state, text) 真正变化时才会触发同步，因此
// 不会把时钟刷成网关流量。state 为空（idle/notice）时不触碰生命周期状态
// （completed/interrupted/error/idle 归 turn finisher 所有）。
func (c *chatInteractionCoordinator) publishGatewaySurfaceStatusLocked(s chatSurfaceStatus, now time.Time) {
	if c == nil || c.session == nil {
		return
	}
	sessionID := chatSessionID(c.session)
	if sessionID == "" {
		return
	}
	// Transitions also refresh the live-output tail (state changes often ride
	// with fresh content; the shared throttle suppresses duplicates).
	c.publishGatewayTailLocked(now)
	state, text := gatewaySurfaceStatusFor(s, c.inputMode)
	if state == "" {
		return
	}
	// 只清 waiting 自己，审批/提问徽标不受影响。
	attentionChanged := clearGatewayWaitingAttention(sessionID)
	if gatewayAttentionStore.SetSurface(sessionID, state, text, c.dynamicStatusStarted, now) || attentionChanged {
		c.enqueueGatewayStatusSyncLocked()
	}
}

// publishGatewayTailLocked samples the in-progress assistant output and pushes
// the display tail through the shared core (512-rune bound, 1s throttle).
// Called from the 1Hz dynamic-status tick and from activity transitions; no
// activity or an unchanged tail means no push.
func (c *chatInteractionCoordinator) publishGatewayTailLocked(now time.Time) {
	if c == nil || c.session == nil {
		return
	}
	sessionID := chatSessionID(c.session)
	if sessionID == "" {
		return
	}
	// Sample the streaming buffer, never activeStream.Active(): the
	// ActiveStreamController belongs to the legacy (non-unified) render path
	// and stays inactive under the unified renderer — the production
	// interactive default — while both paths keep streamBuffer current (the
	// unified path mounts the Scene cell from the RuntimeEvent; the
	// compatibility core loop feeds RenderAssistantDelta). Gating on the
	// controller starved the tail on every unified-render session.
	// An empty buffer samples as "" so a turn-end reset clears the tail
	// through the shared throttle's change detection.
	tail := ""
	if c.streamBuffer.Len() > 0 {
		tail = c.streamBuffer.String()
	}
	// P1-b presence gating: once the gateway advertises watch control, only
	// watched sessions push tails (gateways that never advertise keep the
	// ungated P1-a behavior via TailWanted's default).
	if c.session.Gateway != nil && !c.session.Gateway.TailWanted(sessionID) {
		return
	}
	if !gatewayTailThrottle.Allow(sessionID, tail, now) {
		return
	}
	if gatewayAttentionStore.SetTail(sessionID, tail, now) {
		c.enqueueGatewayStatusSyncLocked()
	}
}

// enqueueGatewayStatusSyncLocked 在持 c.mu 期间只做快照 + 非阻塞入队（容量 1，
// latest-wins），SESSION_UPDATE 推送由 gatewayStatusSyncer 在锁外完成。
func (c *chatInteractionCoordinator) enqueueGatewayStatusSyncLocked() {
	if c == nil || c.shutdown || c.session == nil {
		return
	}
	c.gatewayStatusLaneOnce.Do(func() {
		c.gatewayStatusLane = make(chan gatewayStatusSyncMessage, 1)
		if c.gatewayStatusLaneStop == nil {
			c.gatewayStatusLaneStop = make(chan struct{})
		}
		go c.gatewayStatusSyncer()
	})
	msg := gatewayStatusSyncMessage{session: c.session}
	select {
	case c.gatewayStatusLane <- msg:
	default:
		// 已有在途帧：消费者会读取共享核心的最新状态，丢弃本帧仍是 latest-wins。
	}
}

// gatewayStatusSyncer 是锁外消费者：把共享核心的最新投影推给网关。
// Shutdown 关闭 gatewayStatusLaneStop 后退出。
func (c *chatInteractionCoordinator) gatewayStatusSyncer() {
	for {
		select {
		case msg := <-c.gatewayStatusLane:
			syncChatGatewaySession(msg.session)
		case <-c.gatewayStatusLaneStop:
			return
		}
	}
}

func cloneChatStatusLineModel(model style.StatusLineModel) style.StatusLineModel {
	model.Segments = append([]style.StatusSegment(nil), model.Segments...)
	return model
}

func cloneChatStatusLineModelPointer(model *style.StatusLineModel) *style.StatusLineModel {
	if model == nil {
		return nil
	}
	cloned := cloneChatStatusLineModel(*model)
	return &cloned
}

// RefreshAccountBalanceStatus repaints only the balance projection in the
// cached persistent model. A timer callback must not rebuild the whole footer:
// the remaining ChatSession counters and mode fields belong to the foreground
// interaction lifecycle and are not all guarded for arbitrary background reads.
func (c *chatInteractionCoordinator) RefreshAccountBalanceStatus() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shutdown || c.surface == nil || !c.statusModelsCached {
		return
	}

	model := cloneChatStatusLineModel(c.persistentStatusModel)
	balance := chatSurfaceAccountBalanceStatusSegment(c.session)
	model = refreshChatAccountBalanceStatusModel(model, balance, ui.GetTerminalWidth())
	c.persistentStatusModel = cloneChatStatusLineModel(model)
	c.surface.SetStatusModels(model, cloneChatStatusLineModelPointer(c.dynamicStatusModel))
}

func refreshChatAccountBalanceStatusModel(model style.StatusLineModel, balance chatStatusSegment, width int) style.StatusLineModel {
	segments := make([]style.StatusSegment, 0, len(model.Segments)+1)
	insertAt := -1
	hadBalance := false
	useFullText := false
	for _, segment := range model.Segments {
		if segment.Kind == style.StatusSegBalance {
			if insertAt < 0 {
				insertAt = len(segments)
				hadBalance = true
				useFullText = strings.HasPrefix(strings.TrimSpace(segment.Text), "Balance ")
			}
			continue
		}
		segments = append(segments, segment)
	}
	if balance.full != "" {
		if insertAt < 0 {
			insertAt = chatAccountBalanceStatusInsertIndex(segments)
		}
		text := balance.compact
		if text == "" {
			text = balance.full
		}
		if useFullText {
			text = balance.full
		}
		segment := style.StatusSegment{
			Kind: style.StatusSegBalance,
			Text: text,
			Role: style.RoleSuccess,
		}
		segments = append(segments, style.StatusSegment{})
		copy(segments[insertAt+1:], segments[insertAt:])
		segments[insertAt] = segment
	}
	model.Segments = segments
	for index := range model.Segments {
		model.Segments[index].Priority = index
	}
	if !hadBalance && balance.full != "" && insertAt >= 0 && balance.full != model.Segments[insertAt].Text {
		if width <= 0 {
			width = 80
		}
		candidate := cloneChatStatusLineModel(model)
		candidate.Segments[insertAt].Text = balance.full
		if ui.DisplayWidth(style.StatusLineDocument(candidate, 0).PlainText()) <= width {
			model.Segments[insertAt].Text = balance.full
		}
	}
	return model
}

func chatAccountBalanceStatusInsertIndex(segments []style.StatusSegment) int {
	// B6 索引修订：balance 的 canonical 落点是 routing 段之后（provider →
	// routing → balance）；没有 routing 段时退化为原来的 provider/model 锚点，
	// 保证旧路径（无路由段的模型）行为不变。
	for index, segment := range segments {
		if segment.Kind == style.StatusSegRouting {
			return index + 1
		}
	}
	for index, segment := range segments {
		if segment.Kind == style.StatusSegProvider {
			return index + 1
		}
	}
	for index, segment := range segments {
		if segment.Kind == style.StatusSegModel {
			return index + 1
		}
	}
	return len(segments)
}

// refreshChatGoalStatusModel updates only the persistent goal segment. The
// goal elapsed clock lives on the persistent status row (unlike the transient
// Analyzing/Retrying row), so the 1Hz dynamic-status tick must refresh it
// explicitly or "Pursuing goal (3s · attempt 1)" stays frozen forever.
func refreshChatGoalStatusModel(model style.StatusLineModel, goal chatStatusSegment, width int) style.StatusLineModel {
	index := -1
	for i, segment := range model.Segments {
		if segment.Kind == style.StatusSegGoal {
			index = i
			break
		}
	}
	if index < 0 {
		return model
	}
	if goal.full == "" {
		model.Segments = append(model.Segments[:index], model.Segments[index+1:]...)
		for i := range model.Segments {
			model.Segments[i].Priority = i
		}
		return model
	}
	text := goal.compact
	if text == "" {
		text = goal.full
	}
	if width <= 0 {
		width = 80
	}
	candidate := cloneChatStatusLineModel(model)
	candidate.Segments[index].Text = goal.full
	if ui.DisplayWidth(style.StatusLineDocument(candidate, 0).PlainText()) <= width {
		text = goal.full
	}
	model.Segments[index].Kind = style.StatusSegGoal
	model.Segments[index].Text = text
	model.Segments[index].Role = style.RoleProgress
	return model
}

func chatStatusModelHasKind(model style.StatusLineModel, kind style.StatusSegmentKind) bool {
	for _, segment := range model.Segments {
		if segment.Kind == kind {
			return true
		}
	}
	return false
}

func (c *chatInteractionCoordinator) updateDynamicStatusClockLocked(s chatSurfaceStatus, now time.Time) {
	if !s.isRunning() {
		c.dynamicStatusStarted = time.Time{}
		c.stopDynamicStatusTickLocked()
		return
	}
	if c.dynamicStatusStarted.IsZero() {
		c.dynamicStatusStarted = now
		// Starting a new turn replaces the previous frozen completion summary.
		c.dynamicStatusCompletedElapsed = 0
		c.dynamicStatusCompleted = false
		c.dynamicStatusCompletedAt = time.Time{}
	}
}

func (c *chatInteractionCoordinator) dynamicStatusElapsedLocked(now time.Time) time.Duration {
	if c.dynamicStatusCompleted {
		return c.dynamicStatusCompletedElapsed
	}
	if c.dynamicStatusStarted.IsZero() || now.Before(c.dynamicStatusStarted) {
		return 0
	}
	return now.Sub(c.dynamicStatusStarted)
}

func (c *chatInteractionCoordinator) scheduleDynamicStatusTickLocked(now time.Time) {
	if c == nil || c.shutdown || (c.dynamicStatusStarted.IsZero() && !c.resumeProgressActiveLocked() && !c.startupProgressActiveLocked()) || !c.surfaceOutputActiveLocked() || !c.surface.DynamicStatusTicksEnabled() || c.renderIntentPending(renderengine.FrameKeyDynamicStatus) {
		return
	}
	elapsed := c.dynamicStatusElapsedLocked(now)
	delay := time.Second - elapsed%time.Second
	if c.dynamicStatusStarted.IsZero() {
		// 只有恢复进度/启动装载进度在展示（没有真实 run 时钟）：按整秒推进
		// 进度行秒表。
		delay = time.Second
	}
	if delay < 10*time.Millisecond {
		delay = time.Second
	}
	c.dynamicStatusTimerSeq++
	sequence := c.dynamicStatusTimerSeq
	c.scheduleRenderIntent(renderengine.FrameKeyDynamicStatus, "dynamic-status", delay, func() {
		// Phase 1（IR-11）：回调只投递 action，业务在 reducer 内执行。
		c.postScheduledUIAction(ui.Timer{Key: renderengine.FrameKeyDynamicStatus, Generation: sequence})
	})
}

func (c *chatInteractionCoordinator) refreshDynamicStatusTick(sequence uint64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if sequence != c.dynamicStatusTimerSeq {
		return
	}
	if c.shutdown || (c.dynamicStatusStarted.IsZero() && !c.resumeProgressActiveLocked() && !c.startupProgressActiveLocked()) || !c.surfaceOutputActiveLocked() {
		return
	}
	now := time.Now()
	// 1Hz tick doubles as the live-output tail sampler: the throttle turns
	// "sampled every second" into "pushed at most once per second, only when
	// the tail actually changed".
	c.publishGatewayTailLocked(now)
	// 用最近一次 updateSurfaceStatusLocked 的结构化状态重建，而不是重新派生：
	// SetRetrying/SetNotice 写入的状态不反映在 agentStage/activity flags 上，
	// 重新派生会让 retry 状态行在每秒钟的 tick 中闪回 idle/丢失计时。
	width := ui.GetTerminalWidth()
	model := buildChatDynamicStatusModelForWidthInputModeCompletionAndEscAt(
		c.surfaceStatus,
		width,
		c.inputMode,
		c.dynamicStatusElapsedLocked(now),
		c.dynamicStatusCompleted,
		c.dynamicStatusCompletedAt,
		chatEscapeInterruptAvailable(c.session),
	)
	model = c.appendStatusHintsLocked(model)
	c.dynamicStatusModel = cloneChatStatusLineModelPointer(model)
	persistentModel := c.persistentStatusModel
	persistentChanged := false
	goalSegment := chatSurfaceGoalStatusSegment(c.session)
	if goalSegment.full != "" && !chatStatusModelHasKind(persistentModel, style.StatusSegGoal) {
		// Goal was created after the last persistent projection. This is rare;
		// rebuild the persistent row once so the segment exists for subsequent
		// incremental ticks.
		persistentModel = buildChatPersistentStatusModelForWidth(c.session, width)
		persistentChanged = true
	} else if chatStatusModelHasKind(persistentModel, style.StatusSegGoal) {
		persistentModel = refreshChatGoalStatusModel(persistentModel, goalSegment, width)
		persistentChanged = true
	}
	if persistentChanged {
		c.persistentStatusModel = cloneChatStatusLineModel(persistentModel)
		c.surface.SetStatusModels(persistentModel, model)
	} else {
		c.surface.SetDynamicStatusModel(model)
	}
	c.scheduleDynamicStatusTickLocked(now)
}

// appendEventDegradationHintLocked 在动态状态行尾部追加事件桥降级提示
// （docs/plan/ui-event-bridge-drop-hardening.md §6.2 第 3 条：降级必须对用户
// 可见）。它只读桥发布的原子摘要，不获取桥的互斥量，也不改变状态行业务
// 语义；/debug 的 deferred_queue 区块仍是完整真相。
func (c *chatInteractionCoordinator) appendEventDegradationHintLocked(model *style.StatusLineModel) *style.StatusLineModel {
	if c == nil || model == nil || c.session == nil {
		return model
	}
	bridge := c.session.RuntimeEventBridge
	if bridge == nil {
		return model
	}
	snap, ok := bridge.DegradationSnapshot()
	if !ok {
		return model
	}
	// 只把"真的有事件没按原样送达"算作降级；纯 merged（就地合并）是设计内
	// 行为，不打扰用户。
	degraded := snap.Dropped + snap.Evicted
	if degraded == 0 || model.StateText == "" {
		return model
	}
	model.StateText += fmt.Sprintf(" · ⚠ events degraded: merged=%d dropped=%d", snap.Merged, degraded)
	return model
}

// appendStatusHintsLocked 依次追加状态行的附加提示（事件桥降级、turn 预算水位）。
// 它们都只读桥发布的原子快照，不获取桥的互斥量，也不改变状态行业务语义。
func (c *chatInteractionCoordinator) appendStatusHintsLocked(model *style.StatusLineModel) *style.StatusLineModel {
	// 恢复进度先于其它附加提示：进度行是整行替换，先落地才能让事件降级 /
	// turn 预算等尾部提示追加在同一行上，而不是被替换掉。
	model = c.applyResumeProgressLocked(model)
	// 启动装载进度同样整行替换，且比恢复进度更早发生（首帧之后的工具/skills/
	// runtime host 装载）。放在 resumeProgress 之后：两者不会同时存在（恢复
	// 开始前启动装载必定已完成），真并存时让恢复进度优先展示。
	model = c.applyStartupProgressLocked(model)
	model = c.appendEventDegradationHintLocked(model)
	model = c.appendTurnBudgetHintLocked(model)
	return c.applyDiagnosticNoticeLocked(model)
}

// applyDiagnosticNoticeLocked 让后台诊断（mesh 降级 warning）在有效期内独占
// 动态栏：整行替换为单行告警文本，而不是拼进活动行或写进 transcript 历史。
// 后台告警是瞬时噪声（peer 断连/重连），历史信息流只承载会话语义；到期后
// refreshDiagnosticNoticeTick 用同一条构建路径恢复正常活动行。
func (c *chatInteractionCoordinator) applyDiagnosticNoticeLocked(model *style.StatusLineModel) *style.StatusLineModel {
	if c == nil || strings.TrimSpace(c.diagnosticNotice) == "" {
		return model
	}
	return &style.StatusLineModel{
		State:     style.RunWaiting,
		StateText: c.diagnosticNotice,
		StateRole: style.RoleWarning,
	}
}

// appendTurnBudgetHintLocked 在动态状态行尾部追加 agent 循环的 turn 预算水位
// （docs/plan/ui-event-bridge-drop-hardening.md §6.4 落点 B：软着陆必须对用户
// 可见）。行内容由 agent 侧单一事实源格式化（如
// "turn budget: step 240/300 · 32m/40m · tokens 62%"），这里只负责展示时机：
// 仅在本次 run 有可见状态时追加，且水位随 BeginRun 清空，不会跨轮残留。
func (c *chatInteractionCoordinator) appendTurnBudgetHintLocked(model *style.StatusLineModel) *style.StatusLineModel {
	if c == nil || model == nil || c.session == nil || model.StateText == "" {
		return model
	}
	bridge := c.session.RuntimeEventBridge
	if bridge == nil {
		return model
	}
	snap, ok := bridge.TurnBudgetSnapshot()
	if !ok || strings.TrimSpace(snap.Line) == "" {
		return model
	}
	model.StateText += " · " + snap.Line
	return model
}

func (c *chatInteractionCoordinator) stopDynamicStatusTickLocked() {
	if c == nil {
		return
	}
	c.dynamicStatusTimerSeq++
	c.cancelRenderIntent(renderengine.FrameKeyDynamicStatus)
}

func chatSurfaceTitleState(s chatSurfaceStatus) string {
	switch s.kind {
	case chatSurfaceStatusTool, chatSurfaceStatusPlanning,
		chatSurfaceStatusThinking, chatSurfaceStatusStreaming, chatSurfaceStatusCompacting:
		return "running"
	case chatSurfaceStatusStopping:
		return "stopping"
	case chatSurfaceStatusWaiting, chatSurfaceStatusApproval, chatSurfaceStatusAnswer:
		return "waiting"
	case chatSurfaceStatusAttention:
		// The title vocabulary has no separate attention state. Keep the
		// operator-facing title in waiting rather than falling through to ready.
		return "waiting"
	case chatSurfaceStatusRetrying:
		return "retrying"
	default:
		// Idle / Notice 无活动标题（chatTitleStateForSurface 归为 idle）。
		return "ready"
	}
}

func refreshChatComposerContext(session *ChatSession) {
	if session != nil && session.Interaction != nil {
		session.Interaction.RefreshPromptLine()
		session.Interaction.RefreshStatus("")
	}
}

func buildChatPromptNoticeLineForWidth(session *ChatSession, s chatSurfaceStatus, width int) string {
	if session == nil {
		return ""
	}
	if width <= 0 {
		width = 80
	}

	queuedCount, _ := queuedInteractiveInputState(session)
	lines := make([]string, 0, 3)
	if queuedCount > 0 {
		lines = append(lines, buildQueuedInputContextLine(queuedCount, width))
	}
	if len(session.ImagePaths) > 0 && !s.isRunning() {
		lines = append(lines, buildAttachmentContextLine(session.ImagePaths, width))
	}

	previewLimit := 0
	if queuedCount > 0 && width >= 64 {
		previewLimit = 3 - len(lines)
		if width < 100 && previewLimit > 1 {
			previewLimit = 1
		}
	}
	if previewLimit > 0 {
		for _, preview := range queuedInteractiveInputPreviewLines(session, previewLimit) {
			if len(lines) >= 3 {
				break
			}
			preview = compactPromptNoticeMessagePreviewForWidth(preview, width-4)
			if preview != "" {
				lines = append(lines, "  - "+preview)
			}
		}
	}
	return strings.Join(lines, "\n")
}

// buildChatSessionIDLine renders the upper status row: the working directory,
// the current persistent session ID (when bound) combined with the --pprof /
// --debug flag status. 工作目录从下方段式状态行上移到此处，让该行成为
// 「目录 · 会话 · 调试入口」的固定身份行。
// The surface hides an empty session line entirely (both session unbound and
// flags evaluated as empty).
func buildChatSessionIDLine(session *ChatSession) string {
	parts := make([]string, 0, 3)
	if cwd := resolveChatStatusCurrentDirectory(session); cwd != "" {
		parts = append(parts, cwd)
	}
	if session != nil && session.RuntimeSession != nil {
		if id := strings.TrimSpace(session.RuntimeSession.ID); id != "" {
			parts = append(parts, "会话 "+id)
		}
	}
	parts = append(parts, buildChatFlagStatusLine())
	return strings.Join(parts, "  ")
}

// buildChatFlagStatusLine returns the --pprof / --debug flag status segment.
// Always non-empty (shows on/off for each flag) so the session ID row
// remains visible as a persistent diagnostic indicator.
// When both --pprof and --debug are active, shows the actual /debug/endpoints
// URL instead of the flag status text, since the user can see the flags are
// on from the endpoint being available. Web 客户端地址不再占用状态栏，
// 由 /web open 打开。
func buildChatFlagStatusLine() string {
	pprofURL := chatDebugPprofEndpointURL()
	pprof := "off"
	if pprofURL != "" {
		pprof = "on"
	}
	debug := "off"
	if chatDebugFlagEnabled() {
		debug = "on"
	}
	// 当 --pprof 和 --debug 同时启用时，显示实际的端点地址代替 on/off 状态。
	// endpoints 使用完整 URL（含随机端口）；web 地址不在此显示，由 /web open 打开。
	if pprofURL != "" && chatDebugFlagEnabled() {
		return "endpoints: " + chatDebugPprofEndpointsURL()
	}
	return "--pprof " + pprof + "  --debug " + debug
}

func buildQueuedInputContextLine(count int, width int) string {
	candidates := []string{
		fmt.Sprintf("• 队列 %d：运行结束后发送；Esc 中断时恢复草稿（就绪后 /queue 管理）", count),
		fmt.Sprintf("• 队列 %d：运行后发送；Esc 恢复草稿（就绪后 /queue）", count),
		fmt.Sprintf("• 队列 %d（就绪后 /queue）", count),
	}
	return firstPromptContextCandidateThatFits(candidates, width)
}

func buildAttachmentContextLine(paths []string, width int) string {
	count := len(paths)
	compact := fmt.Sprintf("• 图片附件 %d（/attach）", count)
	managed := fmt.Sprintf("• 待发送图片 %d（/attach 管理）", count)
	prefix := fmt.Sprintf("• 待发送图片 %d：", count)
	suffix := "（/attach remove N）"
	nameBudget := width - ui.DisplayWidth(prefix) - ui.DisplayWidth(suffix)
	detailed := ""
	if nameBudget >= 8 {
		detailed = prefix + compactAttachmentPathSummary(paths, nameBudget) + suffix
	}
	return firstPromptContextCandidateThatFits([]string{detailed, managed, compact}, width)
}

func firstPromptContextCandidateThatFits(candidates []string, width int) string {
	for _, candidate := range candidates {
		if candidate != "" && ui.DisplayWidth(candidate) <= width {
			return candidate
		}
	}
	for i := len(candidates) - 1; i >= 0; i-- {
		if candidates[i] != "" {
			return truncateStatusValue(candidates[i], width)
		}
	}
	return ""
}

func queuedInteractiveInputPreviewLines(session *ChatSession, limit int) []string {
	if session == nil || session.InputQueue == nil {
		return nil
	}
	return session.InputQueue.queuedPreviewLines(limit)
}

func compactPromptNoticeMessagePreviewForWidth(text string, maxWidth int) string {
	text = strings.TrimSpace(normalizeQueuedInputLine(text))
	if text == "" {
		return ""
	}
	text = strings.ReplaceAll(text, "\n", " / ")
	text = strings.Join(strings.Fields(text), " ")
	if maxWidth <= 0 {
		return ""
	}
	return truncateStatusValue(text, maxWidth)
}

func compactAttachmentPathSummary(paths []string, maxWidth int) string {
	if len(paths) == 0 || maxWidth <= 0 {
		return ""
	}
	detailCount := len(paths)
	if detailCount > 3 {
		detailCount = 3
	}
	names := make([]string, 0, detailCount)
	for index, path := range paths[:detailCount] {
		name := filepath.Base(filepath.Clean(strings.TrimSpace(path)))
		if name == "" || name == "." || name == string(filepath.Separator) {
			name = strings.TrimSpace(path)
		}
		if name == "" {
			name = "image"
		}
		names = append(names, fmt.Sprintf("[%d] %s", index+1, name))
	}

	for visible := len(names); visible >= 1; visible-- {
		summary := strings.Join(names[:visible], "、")
		if visible < len(paths) {
			summary += fmt.Sprintf("等%d个", len(paths))
		}
		if ui.DisplayWidth(summary) <= maxWidth {
			return summary
		}
	}
	return truncateStatusValue(names[0], maxWidth)
}

func (c *chatInteractionCoordinator) writeTextLocked(text string) {
	if c == nil || c.writer == nil || text == "" {
		return
	}
	if c.unifiedRenderer {
		// Unified production content is published through Scene/AppState and
		// emitted only by TerminalSessionExecutor. This guard makes every
		// remaining legacy immediate-mode helper fail closed instead of mutating
		// FixedBottomSurface history or writing raw stdout.
		return
	}
	// Soft-committed drain re-establishes ownership after its writes. Any other
	// output (tool results, notices, raw stream fallback) breaks the 1:1 soft
	// window and must drop rewrite tracking immediately.
	if !c.softCommitWriting {
		c.invalidateSoftEmittedOwnershipLocked()
	}
	if c.writeSurfaceOutputTextLocked(text) {
		return
	}
	_, _ = ui.WriteTerminalText(c.writer, text)
}

func (c *chatInteractionCoordinator) writeLineLocked(text string) {
	if c == nil || c.writer == nil {
		return
	}
	// Row terminator is owned here. Callers must pass lines without trailing LF
	// (use normalizeWriteLines / buildRenderedAssistantChunk).
	c.writeTextLocked(text + "\n")
}

// closeOpenRowLocked closes a half-written stream row only. It does not insert
// a cross-block gap; callers that need message separation pass gapBlank to
// writeRowsLocked / writeCompleteBlockLocked.
//
// streamTrailingLF is the single cursor-at-row-start flag for the assistant
// stream path (Phase C). true = cursor already at column 0 after a row
// terminator (or never opened a row). false = mid-line content was written
// without LF. resetStream / stream start keep it true so zero-value false is
// no longer confused with "open mid-line".
func (c *chatInteractionCoordinator) closeOpenRowLocked() {
	if c == nil || c.streamTrailingLF {
		return
	}
	c.writeLineLocked("")
	c.streamTrailingLF = true
}

// ensureStreamTerminatedLocked closes an open stream row and records that the
// row is terminated. Historical call sites often wrote writeLineLocked("")
// without flipping streamTrailingLF, which let the next boundary inject a
// second blank. Prefer closeOpenRowLocked for new code; this name remains as
// the stream-path alias used throughout residual/finalize call sites.
func (c *chatInteractionCoordinator) ensureStreamTerminatedLocked() {
	c.closeOpenRowLocked()
}

// writeRowsLocked is the single complete-block writer: optional explicit gap,
// then atomic multi-row emission. meta is the committed block's boundary
// metadata (INV-GAP-03): the caller resolves gap via gapBeforeBlockLocked(meta)
// and writeRowsLocked advances the boundary state (lastBlockMeta) on commit.
// meta.ID == "" keeps boundary state unchanged (intra-cell continuation, e.g.
// streaming residual chunks still advance via their stream identity instead).
// Soft stable commits intentionally bypass this path (see drainActiveStableCommitLocked)
// so closeOpenRow / gapBlank cannot touch already-rendered scrollback.
func (c *chatInteractionCoordinator) writeRowsLocked(rows []string, gap blockGap, meta boundary.CellMeta) {
	if c == nil || len(rows) == 0 {
		return
	}
	c.closeOpenRowLocked()
	writeRows := rows
	writeGap := gap
	if c.blockSourceFn != nil {
		// Scene presenter 模式：完整块行序列以 Scene 投影为准。Scene 分组
		// 已含跨块 gap 行（归后继 cell；user 前导 gap 由 prompt 重绘输出），
		// 因此本层不再输出 gapBlank，避免空行重复。
		if replaced := c.blockSourceFn(rows); len(replaced) > 0 {
			writeRows = replaced
			writeGap = gapNone
		}
	}
	if writeGap == gapBlank {
		c.writeLineLocked("")
	}
	// One write for the whole block: per-row WriteOutput releases the surface
	// lock between lines and lets ActiveBand/status growth insert permanent
	// holes into already-scrolled content (visible on long "• Edited" diffs).
	c.writeTextLocked(strings.Join(writeRows, "\n") + "\n")
	c.streamTrailingLF = true
	c.markBlockCommittedLocked(meta)
	// 运行时双跑对照探针（切片 9）：本块实际行序列 = 跨块 gap 空行（若有）
	// + 内容行。只读旁路审计，不改变任何输出行为。
	if c.textParityFn != nil {
		blockRows := writeRows
		if writeGap == gapBlank {
			blockRows = make([]string, 0, len(writeRows)+1)
			blockRows = append(blockRows, "")
			blockRows = append(blockRows, writeRows...)
		}
		c.textParityFn(blockRows)
	}
}

// markBlockCommittedLocked advances the boundary state after a complete block
// (or the final chunk of a stream) is committed: the block becomes the new
// "previous" cell for the next ResolveGap decision, and any prompt-pre-written
// gap is consumed (the next block's leading gap, if any, is a fresh decision).
func (c *chatInteractionCoordinator) markBlockCommittedLocked(meta boundary.CellMeta) {
	if c == nil || meta.ID == "" {
		return
	}
	c.lastBlockMeta = meta
	c.gapPreWritten = false
}

// resetBlockBoundaryLocked clears boundary state (run reset / shutdown). The
// next committed block becomes the transcript's first block (no leading gap),
// matching the legacy completeBlockOutput=false reset semantics.
func (c *chatInteractionCoordinator) resetBlockBoundaryLocked() {
	if c == nil {
		return
	}
	c.lastBlockMeta = boundary.CellMeta{}
	c.gapPreWritten = false
	c.streamCellID = ""
	c.assistantBoundaryGroupID = ""
}

// cellBoundaryMeta projects a history cell onto the boundary metadata view
// (INV-GAP-03): stable ID from cell identity, semantic kind from the cell
// kind, ChainKey from the parent cause (same tool chain stays dense).
func cellBoundaryMeta(cell historyCell) boundary.CellMeta {
	kind := boundary.KindSystem
	if cell != nil {
		switch cell.Kind() {
		case historyCellUser:
			kind = boundary.KindUser
		case historyCellAssistant, historyCellSupplement:
			kind = boundary.KindAssistant
		case historyCellTool:
			kind = boundary.KindTool
		case historyCellCommand:
			kind = boundary.KindCommand
		}
	}
	return boundary.CellMeta{
		ID:       cell.ID(),
		Kind:     kind,
		TopLevel: true,
		ChainKey: cell.CauseID(),
	}
}

// streamBoundaryMetaLocked returns the current assistant stream's boundary
// identity, allocating one on first use (same stream → same ID → dense chunks).
func (c *chatInteractionCoordinator) streamBoundaryMetaLocked() boundary.CellMeta {
	if c.streamCellID == "" {
		c.streamCellID = fmt.Sprintf("cell-%d", cellIdentityCounter.Add(1))
	}
	return boundary.CellMeta{
		ID: c.streamCellID, Kind: boundary.KindAssistant, TopLevel: true,
		GroupKey: c.ensureAssistantBoundaryGroupLocked(),
	}
}

func (c *chatInteractionCoordinator) beginAssistantBoundaryGroupLocked() string {
	if c == nil {
		return ""
	}
	c.assistantBoundaryGroupID = newAssistantBoundaryGroupKey()
	return c.assistantBoundaryGroupID
}

// newAssistantBoundaryGroupKey returns a process- and restart-safe identity for
// one exact assistant request. It is boundary metadata only: it must never be
// reused as a tool chain/cause identity.
func newAssistantBoundaryGroupKey() string {
	return "assistant-request-" + uuid.NewString()
}

func (c *chatInteractionCoordinator) ensureAssistantBoundaryGroupLocked() string {
	if c == nil {
		return ""
	}
	if c.assistantBoundaryGroupID == "" {
		return c.beginAssistantBoundaryGroupLocked()
	}
	return c.assistantBoundaryGroupID
}

// nextSupplementMetaLocked / nextErrorMetaLocked allocate stable boundary IDs
// for complete blocks that have no historyCell (reasoning supplement divider,
// error blocks).
func (c *chatInteractionCoordinator) nextSupplementMetaLocked() boundary.CellMeta {
	c.supplementBlockSeq++
	return boundary.CellMeta{
		ID:       fmt.Sprintf("supplement-%d", c.supplementBlockSeq),
		Kind:     boundary.KindAssistant,
		TopLevel: true,
		GroupKey: c.ensureAssistantBoundaryGroupLocked(),
	}
}

func (c *chatInteractionCoordinator) nextErrorMetaLocked() boundary.CellMeta {
	c.errorBlockSeq++
	return boundary.CellMeta{
		ID:       fmt.Sprintf("error-%d", c.errorBlockSeq),
		Kind:     boundary.KindSystem,
		TopLevel: true,
	}
}

// gapBeforeBlockLocked is the single spacing policy for a new complete block
// (INV-GAP-03): it delegates to the boundary.ResolveGap rule table instead of
// inferring from a global "previous call" boolean. A prompt-pre-written gap
// (gapPreWritten) is consumed without writing again; otherwise ResolveGap
// decides 0/1 gap from the previous committed block's metadata and the next
// block's metadata. Running never enters history, so it must not mutate
// cross-cell spacing state before Completed/Failed is committed.
func (c *chatInteractionCoordinator) gapBeforeBlockLocked(next boundary.CellMeta) blockGap {
	if c == nil {
		return gapNone
	}
	if c.gapPreWritten {
		return gapNone
	}
	if boundary.ResolveGap(c.lastBlockMeta, next) == boundary.GapOne {
		return gapBlank
	}
	return gapNone
}

// writePromptGapLocked materializes the pending cross-block gap ahead of a
// prompt repaint (legacy completeBlockOutput consumption made explicit): when
// a complete block precedes the prompt and its gap has not been written yet,
// the blank is emitted now and gapPreWritten is set so the next committed
// block does not duplicate it. With no previous block (or after a reset) no
// gap is written and the state is untouched.
func (c *chatInteractionCoordinator) writePromptGapLocked() {
	if c == nil || c.lastBlockMeta.ID == "" || c.gapPreWritten {
		return
	}
	c.writeLineLocked("")
	c.gapPreWritten = true
}

func (c *chatInteractionCoordinator) preparePromptGapLocked(writeGap bool) {
	if c == nil {
		return
	}
	if writeGap {
		c.writePromptGapLocked()
	}
}

func (c *chatInteractionCoordinator) writeFormatLocked(format string, args ...interface{}) {
	if c == nil || c.writer == nil || format == "" {
		return
	}
	if c.unifiedRenderer {
		return
	}
	if c.surfaceWriter && c.surface != nil {
		c.writeTextLocked(fmt.Sprintf(format, args...))
		return
	}
	_, _ = ui.WriteTerminalFormat(c.writer, format, args...)
}

func (c *chatInteractionCoordinator) writeSurfaceOutputTextLocked(text string) bool {
	if c == nil || c.unifiedRenderer || !c.surfaceWriter || c.surface == nil || text == "" || !c.surfaceOutputActiveLocked() {
		return false
	}
	// Soft-commit drain is the only path that may open/extend the rewrite
	// window. Plain WriteOutput invalidates soft ownership at the surface.
	var handled bool
	if c.softCommitWriting {
		_, _, handled = c.surface.WriteSoftTrackedOutput(c.writer, text)
	} else {
		_, _, handled = c.surface.WriteOutput(c.writer, text)
	}
	return handled
}

func (c *chatInteractionCoordinator) RefreshStatus(state string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// 结构化状态迁移（方案 B）后，状态语义不再由字符串承载。本入口仅保留
	// "重新派生当前状态"的兼容语义：历史非空字符串调用（"retrying ..."、
	// "Agent Panel"、"Paste draft ..."）已分别迁移到 SetRetrying / SetNotice，
	// 这里一律忽略入参并重新从活动标志/agent stage 派生。
	c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
}

// RefreshPromptLine repaints just the prompt prefix (including the pending
// attachment badge) while the composer is visible. Attachment state can change
// outside the editor on send cleanup or /attach commands; status refreshes do
// not update the prompt chrome, so the old badge would otherwise remain until
// the next keystroke.
func (c *chatInteractionCoordinator) RefreshPromptLine() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shutdown || c.session == nil || c.writer != os.Stdout || !c.promptSurfaceActiveLocked() {
		return
	}
	c.surface.SetPromptLine(formatSessionUserPrompt(c.session))
}

// SetRetrying 用结构化重试状态刷新动态状态行（替代旧的
// RefreshStatus("retrying "+detail) 字符串拼接）。detail 是 retry 展示字段
// （step/attempt/reason/...），只作展示数据，不参与语义判断。
func (c *chatInteractionCoordinator) SetRetrying(detail string) {
	c.setSurfaceStatus(chatSurfaceStatus{
		kind:   chatSurfaceStatusRetrying,
		detail: strings.TrimSpace(detail),
	})
}

// SetNotice 把一句非状态机 UI 文案透传到状态行（如 "Paste draft N lines"、
// "Agent Panel"），与 running/重试语义解耦；不启动计时、不可中断。
func (c *chatInteractionCoordinator) SetNotice(text string) {
	c.setSurfaceStatus(chatSurfaceStatus{
		kind:   chatSurfaceStatusNotice,
		detail: strings.TrimSpace(text),
	})
}

// SetCompacting 显示 /compact 的执行态。与 SetNotice 不同，它属于 running
// 状态：动态栏会启动秒表，用户能确认压缩仍在推进；该命令不可 Esc 中断。
func (c *chatInteractionCoordinator) SetCompacting() {
	c.setSurfaceStatus(chatSurfaceStatus{kind: chatSurfaceStatusCompacting})
}

// ClearCompacting 只清理 compact 状态，避免覆盖期间可能出现的其他运行态；
// 清态后按当前 activity flags / agent stage 重新派生 Ready 或既有状态。
func (c *chatInteractionCoordinator) ClearCompacting() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shutdown || c.surfaceStatus.kind != chatSurfaceStatusCompacting {
		return
	}
	c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
}

func (c *chatInteractionCoordinator) setSurfaceStatus(s chatSurfaceStatus) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shutdown {
		return
	}
	c.updateSurfaceStatusLocked(s)
}

// SetAgentStage switches the composer to an agent-specific run phase. Passing
// chatAgentStageIdle restores the state derived from the legacy activity flags.
func (c *chatInteractionCoordinator) SetAgentStage(stage chatAgentStage) {
	c.SetAgentStageDetail(stage, "")
}

// chatAgentStageDetailMaxWidth keeps tool progress richer for ActiveBand.
// The fixed-bottom status line still width-compacts via full/compact segments.
const chatAgentStageDetailMaxWidth = 96

// SetAgentStageDetail also exposes the active operation, such as a tool name,
// while keeping the stage itself available for narrow-terminal fallback.
//
// Tool-running details may include progress ("shell 45% downloading"). The
// wider budget above lets ActiveBand show progress text; status bar fit logic
// still drops to the compact "执行工具" label on narrow terminals.
func (c *chatInteractionCoordinator) SetAgentStageDetail(stage chatAgentStage, detail string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	var activeShadowAction ui.UIAction
	defer func() {
		c.mu.Unlock()
		if activeShadowAction != nil {
			_ = c.postCausalUIAction(activeShadowAction)
		}
	}()
	if c.shutdown {
		return
	}
	c.agentStage = normalizeChatAgentStage(stage)
	c.agentStageDetail = compactStatusValue(strings.TrimSpace(detail), chatAgentStageDetailMaxWidth)
	if c.agentStage == chatAgentStageIdle {
		c.agentStageDetail = ""
	}
	c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
	// Mirror tool-running into the surface ActiveBand (viewport only; no scrollback).
	c.syncAgentStageActiveBandLocked()
	activeShadowAction = c.activeStreamShadowActionLocked()
}

func (c *chatInteractionCoordinator) ClearAgentStage() {
	c.SetAgentStage(chatAgentStageIdle)
}

// SetToolAgentStage projects a runtime tool call into the mutable ActiveBand.
// Calls are keyed by tool_call_id when available so progress from an older
// concurrent tool cannot replace or clear the most recently started tool.
func (c *chatInteractionCoordinator) SetToolAgentStage(callID, detail string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	var activeShadowAction ui.UIAction
	defer func() {
		c.mu.Unlock()
		if activeShadowAction != nil {
			_ = c.postCausalUIAction(activeShadowAction)
		}
	}()
	if c.shutdown {
		return
	}
	c.setToolAgentStageLocked(callID, detail, "")
	activeShadowAction = c.activeStreamShadowActionLocked()
}

// SetToolAgentStageDisplay projects a canonical shared Running row into the
// ActiveBand without retaining it in transcript history.
func (c *chatInteractionCoordinator) SetToolAgentStageDisplay(callID, detail, display string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	var activeShadowAction ui.UIAction
	defer func() {
		c.mu.Unlock()
		if activeShadowAction != nil {
			_ = c.postCausalUIAction(activeShadowAction)
		}
	}()
	if c.shutdown {
		return
	}
	c.setToolAgentStageLocked(callID, detail, display)
	activeShadowAction = c.activeStreamShadowActionLocked()
}

func (c *chatInteractionCoordinator) setToolAgentStageLocked(callID, detail, display string) {
	detail = compactStatusValue(strings.TrimSpace(detail), chatAgentStageDetailMaxWidth)
	key := activeToolStageKey(callID, detail)
	if key == "" {
		return
	}
	if c.activeTools == nil {
		c.activeTools = make(map[string]chatActiveTool)
	}
	tool, exists := c.activeTools[key]
	if !exists {
		c.activeToolSequence++
		tool = chatActiveTool{key: key, sequence: c.activeToolSequence}
	}
	if detail != "" {
		tool.detail = detail
	}
	// Progress updates do not own the canonical requested row. Preserve the
	// command/source/argument display until the matching final event removes it.
	if strings.TrimSpace(display) != "" || !exists {
		tool.display = strings.TrimRight(display, "\r\n")
	}
	c.activeTools[key] = tool
	c.projectActiveToolStageLocked()
}

// FinishToolAgentStage removes only the matching call. A late completion for
// an older tool therefore leaves a newer running tool visible.
func (c *chatInteractionCoordinator) FinishToolAgentStage(callID, toolName string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	var activeShadowAction ui.UIAction
	defer func() {
		c.mu.Unlock()
		if activeShadowAction != nil {
			_ = c.postCausalUIAction(activeShadowAction)
		}
	}()
	if c.shutdown || len(c.activeTools) == 0 {
		return
	}
	c.finishToolAgentStageLocked(callID, toolName)
	activeShadowAction = c.activeStreamShadowActionLocked()
}

// ClearRuntimeToolAgentStages closes coordinator-local tool projection when a
// run terminates without publishing every per-tool terminal event. Scene owns
// the durable tool cells; this method only releases the transient composer and
// ActiveBand bookkeeping so no orphan Running state survives session.end.
func (c *chatInteractionCoordinator) ClearRuntimeToolAgentStages() {
	if c == nil {
		return
	}
	c.mu.Lock()
	var activeShadowAction ui.UIAction
	defer func() {
		c.mu.Unlock()
		if activeShadowAction != nil {
			_ = c.postCausalUIAction(activeShadowAction)
		}
	}()
	if c.shutdown {
		return
	}
	c.activeTools = nil
	c.projectActiveToolStageLocked()
	activeShadowAction = c.activeStreamShadowActionLocked()
}

func (c *chatInteractionCoordinator) finishToolAgentStageLocked(callID, toolName string) {
	key := activeToolStageKey(callID, toolName)
	if key == "" {
		return
	}
	if _, exists := c.activeTools[key]; !exists {
		if strings.TrimSpace(callID) != "" {
			return
		}
		// Legacy finish events may omit tool_call_id even when start included
		// it. In that degraded case remove the newest matching name only.
		name, _ := splitToolStageDetail(toolName)
		var match chatActiveTool
		for _, tool := range c.activeTools {
			toolName, _ := splitToolStageDetail(tool.detail)
			if toolName == name && tool.sequence > match.sequence {
				match = tool
			}
		}
		if match.key == "" {
			return
		}
		key = match.key
	}
	delete(c.activeTools, key)
	c.projectActiveToolStageLocked()
}

func activeToolStageKey(callID, detail string) string {
	if callID = strings.TrimSpace(callID); callID != "" {
		return "call:" + callID
	}
	name, _ := splitToolStageDetail(detail)
	if name == "" {
		return ""
	}
	return "name:" + name
}

func (c *chatInteractionCoordinator) projectActiveToolStageLocked() {
	selected := c.newestActiveToolLocked()
	if selected.sequence == 0 {
		c.agentStage = chatAgentStagePlanning
		c.agentStageDetail = ""
	} else {
		c.agentStage = chatAgentStageToolRunning
		c.agentStageDetail = selected.detail
	}
	c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
	c.syncAgentStageActiveBandLocked()
}

func (c *chatInteractionCoordinator) newestActiveToolLocked() chatActiveTool {
	var selected chatActiveTool
	for _, tool := range c.activeTools {
		if tool.sequence > selected.sequence {
			selected = tool
		}
	}
	return selected
}

func (c *chatInteractionCoordinator) AgentStage() chatAgentStage {
	if c == nil {
		return chatAgentStageIdle
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.agentStage
}

func (c *chatInteractionCoordinator) AgentStageDetail() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.agentStageDetail
}

// SetInputMode forcefully replaces the composer input contract. Any outstanding
// modal leases are detached so their later cleanup cannot overwrite this mode.
func (c *chatInteractionCoordinator) SetInputMode(mode chatInputMode) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shutdown {
		return
	}
	c.inputModeBase = normalizeChatInputMode(mode)
	c.inputLease = nil
	c.inputMode = c.inputModeBase
	c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
}

func (c *chatInteractionCoordinator) acquireInputMode(mode chatInputMode) func() {
	if c == nil {
		return func() {}
	}
	mode = normalizeChatInputMode(mode)
	c.mu.Lock()
	if c.shutdown {
		c.mu.Unlock()
		return func() {}
	}
	c.inputLeaseSeq++
	lease := &chatInputModeLease{
		generation: c.inputLeaseSeq,
		mode:       mode,
		previous:   c.inputLease,
	}
	c.inputLease = lease
	c.inputMode = mode
	c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
	c.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			c.releaseInputMode(lease)
		})
	}
}

func (c *chatInteractionCoordinator) releaseInputMode(lease *chatInputModeLease) {
	if c == nil || lease == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	lease.released = true
	if c.inputLease != lease {
		return
	}
	for c.inputLease != nil && c.inputLease.released {
		c.inputLease = c.inputLease.previous
	}
	if c.inputLease != nil {
		c.inputMode = c.inputLease.mode
	} else {
		c.inputMode = c.inputModeBase
	}
	if !c.shutdown {
		c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
	}
}

func (c *chatInteractionCoordinator) InputMode() chatInputMode {
	if c == nil {
		return chatInputModeChat
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inputMode
}

func pushChatComposerInputMode(session *ChatSession, mode chatInputMode) func() {
	if session == nil || session.Interaction == nil {
		return func() {}
	}
	return session.Interaction.acquireInputMode(mode)
}

func (c *chatInteractionCoordinator) StartWaiting() {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shutdown {
		return
	}
	c.setPromptPasteActive(false)
	draft := c.promptInputSnapshotState()
	if c.writer == os.Stdout && c.surface != nil {
		if c.promptVisible && c.promptRenderedOnSurface {
			// Unified AppState already owns the prompt draft. Refresh only its
			// chrome there; a versioned ResetPromptAction is a destructive
			// lifecycle fence and would reject the same-sequence projection
			// emitted immediately below. Keep the legacy physical reset for the
			// compatibility surface, whose synchronous adapter owns its cache.
			refreshAccepted := false
			if c.unifiedRenderer {
				refreshAccepted = c.surface.ShowPrompt(formatSessionUserPrompt(c.session))
			} else {
				refreshAccepted = c.surface.ResetPrompt(formatSessionUserPrompt(c.session), 1)
			}
			if refreshAccepted {
				c.promptRenderedOnSurface = true
			}
		} else if c.surface.ShowPrompt(formatSessionUserPrompt(c.session)) {
			c.promptVisible = true
			c.promptRenderedOnSurface = true
		}
	} else if c.promptVisible {
		c.clearVisiblePromptLocked()
		c.promptVisible = false
		c.promptRenderedOnSurface = false
	}
	if c.promptVisible && c.promptRenderedOnSurface && draft.text != "" && c.writer == os.Stdout && c.surface != nil {
		rows := c.currentPromptDisplayRowsLocked()
		cursorRow, cursorCol := c.currentPromptCursorPositionLocked()
		c.surface.SetPromptInputStateVersioned(formatSessionUserPrompt(c.session), draft.text, rows, cursorRow, cursorCol, draft.sequence)
	}
	wasWaiting := c.waitingActive
	c.runStatusSeq++
	c.waitingActive = true
	if !wasWaiting {
		// P1-2：等待态若在预算内仍未与任何 run 挂钩（actor 协议下 run epoch 恒为
		// 0），由看门狗清态 + 可见提示，而不是让"幽灵 Analyzing"永久停留。
		c.armWaitingWithoutRunWatchdogLocked()
	}
	// 快照内部轮次计数：若本 turn 的 deferred CompleteWaiting 到达之前已有
	// supervision auto-wake 接管 actor，完成摘要必须让位给内部轮次的实时
	// 状态（见 finishWaiting）。
	c.waitingInternalRunSeq = c.internalRunSeq
	// Codex turn_lifecycle.start: begin live goal-time accrual for this turn.
	// Keep the same start across auto-continuations inside sendMessage.
	markChatGoalStatusActiveTurnStarted(c.session)
	if chatAgentStageIsTerminal(c.agentStage) {
		c.agentStage = chatAgentStageIdle
		c.agentStageDetail = ""
	}
	c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
}

func (c *chatInteractionCoordinator) ClearWaiting() {
	c.finishWaiting(false)
}

// CompleteWaiting freezes the elapsed time for the completed turn and keeps a
// compact summary above the ready prompt (for example, "Worked for 1m 21s").
// The next StartWaiting call replaces that summary with live activity.
func (c *chatInteractionCoordinator) CompleteWaiting() {
	c.finishWaiting(true)
}

// FinishInternalRun is the background counterpart of CompleteWaiting. The
// bridge supplies durable finalization evidence and the elapsed time captured
// at run end (also valid for a late session_end). A newer run invalidates seq.
func (c *chatInteractionCoordinator) FinishInternalRun(seq uint64, elapsed time.Duration, stage chatAgentStage, finalized bool) {
	c.finishInternalRunAt(seq, elapsed, stage, finalized, time.Now())
}

func (c *chatInteractionCoordinator) finishInternalRunAt(seq uint64, elapsed time.Duration, stage chatAgentStage, finalized bool, finishedAt time.Time) {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return
	}
	c.mu.Lock()
	if c.shutdown || seq == 0 || seq != c.runStatusSeq {
		c.mu.Unlock()
		return
	}
	// Any foreground waiter belongs to the episode superseded by this internal
	// run. Disarm it so its deferred CompleteWaiting cannot clear this summary.
	c.waitingActive = false
	c.agentStage = normalizeChatAgentStage(stage)
	c.agentStageDetail = ""
	c.dynamicStatusCompleted = finalized && stage == chatAgentStageIdle
	c.dynamicStatusCompletedElapsed = 0
	c.dynamicStatusCompletedAt = time.Time{}
	if c.dynamicStatusCompleted {
		c.dynamicStatusCompletedElapsed = elapsed
		c.dynamicStatusCompletedAt = finishedAt
	}
	session := c.session
	invalidateChatStatusGitBranchCache(session)
	c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
	c.mu.Unlock()
	refreshChatTitleMetadata(session)
}

func (c *chatInteractionCoordinator) finishWaiting(completed bool) {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return
	}
	c.mu.Lock()
	if c.shutdown {
		c.mu.Unlock()
		return
	}
	session := c.session
	// Settle the live goal clock on every teardown, even when an interrupt has
	// already dropped waitingActive. Interrupt cleanup can race the actor's
	// failure restore; settling here runs after that restore and prevents the
	// stale goal snapshot from overwriting the accumulated TimeUsedSeconds.
	goalElapsed := accountChatGoalElapsedInMemory(
		session,
		takeChatGoalStatusActiveTurnStartedAt(session),
		time.Now(),
	)
	if !c.waitingActive {
		if goalElapsed != nil {
			c.repaintStatusModelsLocked()
		}
		c.mu.Unlock()
		persistChatGoalElapsed(session, goalElapsed)
		return
	}
	if completed && c.internalRunSeq != c.waitingInternalRunSeq {
		// 本 turn 的 CompleteWaiting 是 deferred 调用（sendMessage 在 executor
		// 返回后才执行），而 actor turn gate 在 executor 返回时即释放：等待
		// gate 的 supervision auto-wake 可以在这里之前启动内部轮次，并把
		// agentStage 置为 Planning。此时冻结完成摘要会让状态行在整个内部
		// 轮次期间显示 "Worked for …"（事故），因此降级为 ClearWaiting：
		// 内部轮次的运行状态保持权威，不做任何完成冻结。
		completed = false
	}
	if completed {
		now := time.Now()
		elapsed := c.dynamicStatusElapsedLocked(now)
		c.dynamicStatusCompletedElapsed = elapsed
		c.dynamicStatusCompleted = true
		c.dynamicStatusCompletedAt = now
	} else {
		c.dynamicStatusCompletedElapsed = 0
		c.dynamicStatusCompleted = false
		c.dynamicStatusCompletedAt = time.Time{}
	}
	c.waitingActive = false
	// Codex refreshes git-branch after turn complete so title/status pick up
	// branch switches that happened during the turn. Invalidate before the
	// status rebuild so both surfaces see a fresh probe.
	invalidateChatStatusGitBranchCache(session)
	surface := c.currentSurfaceStateLocked()
	c.updateSurfaceStatusLocked(surface)
	c.mu.Unlock()
	persistChatGoalElapsed(session, goalElapsed)
	refreshChatTitleMetadata(session)
}

// WaitingArmed 报告当前 coordinator 是否持有等待态（界面上的 "Analyzing"）。
// 只读诊断接口：/debug/chat/status 的提交-运行撕裂检测使用
// （docs/plan/aicli-chat-submit-run-epoch-wedge-hardening.md P0-3）。
func (c *chatInteractionCoordinator) WaitingArmed() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.waitingActive
}

// WaitingArmedSince 报告等待态及其起始时钟（沿用 Running 状态的
// dynamicStatusStarted；未置位时返回零值）。诊断用：配合 RunEpoch==0 可算出
// "脱离 run 的等待"已持续多久（docs/plan/aicli-chat-submit-run-epoch-wedge-hardening.md
// P1-2）。
func (c *chatInteractionCoordinator) WaitingArmedSince() (bool, time.Time) {
	if c == nil {
		return false, time.Time{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.waitingActive {
		return false, time.Time{}
	}
	return true, c.dynamicStatusStarted
}

// chatWaitingWithoutRunWatchdogBudget 是"等待态脱离 run"看门狗的预算；0 关闭。
// 正常提交在 BeginRun 之后才置位等待态，不会命中；只有状态撕裂（等待态没有对应
// 的 run epoch）才会触发（docs/plan/aicli-chat-submit-run-epoch-wedge-hardening.md P1-2）。
var chatWaitingWithoutRunWatchdogBudget = 60 * time.Second

// chatWaitingDetachedFromRun 判定等待态是否与 run 脱钩：只对进程内 actor 协议
// （等待态由 BeginRun 之后置位）且事件桥存在、尚未开启任何 run epoch 的会话成立，
// 避免误伤 legacy/shared 路径（它们的等待态本就不依赖 run epoch）。
func chatWaitingDetachedFromRun(session *ChatSession) bool {
	if session == nil || !chatExecutorArmsWaitingAfterBeginRun(session.ChatExecutor) {
		return false
	}
	bridge := session.RuntimeEventBridge
	if bridge == nil {
		return false
	}
	// P1-1：用显式 RunState 取代 "epoch 0" 双关——只有"从未开启任何 run"（idle）
	// 才可能是幽灵等待态；closed 表示上一个 run 已结束，其残留由 turn 收尾负责。
	return bridge.RunState() == chatRunStateIdle && !bridge.RunActive()
}

// armWaitingWithoutRunWatchdogLocked 为本次等待态安排一次性看门狗：新序号使旧
// 定时器失效，因此无需保存/停止计时器。
func (c *chatInteractionCoordinator) armWaitingWithoutRunWatchdogLocked() {
	if c == nil || c.shutdown || chatWaitingWithoutRunWatchdogBudget <= 0 {
		return
	}
	c.waitingWatchdogSeq++
	seq := c.waitingWatchdogSeq
	time.AfterFunc(chatWaitingWithoutRunWatchdogBudget, func() {
		c.onWaitingWithoutRunWatchdog(seq)
	})
}

// onWaitingWithoutRunWatchdog 是撕裂自愈：等待态持续超过预算且无 run 背书时，
// 清态 + 打点 + 动态栏提示，让用户重发而不是对着假忙等待。
func (c *chatInteractionCoordinator) onWaitingWithoutRunWatchdog(seq uint64) {
	if c == nil || c.session == nil {
		return
	}
	c.mu.Lock()
	stale := c.waitingWatchdogSeq != seq || c.shutdown || !c.waitingActive
	c.mu.Unlock()
	if stale || !chatWaitingDetachedFromRun(c.session) {
		return
	}
	session := c.session
	c.ClearWaiting()
	writeSessionDebugInfo(session, fmt.Sprintf(
		"[watchdog] waiting state cleared after %s: no open run epoch (chat-submit-run-epoch wedge guard)",
		chatWaitingWithoutRunWatchdogBudget), false)
	c.showTransientStatusNotice(fmt.Sprintf(
		"等待状态超时已清理（%s 内未开启运行），请重试本次输入",
		chatWaitingWithoutRunWatchdogBudget), 10*time.Second)
}

func (c *chatInteractionCoordinator) IsReady() bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.isReadyLocked()
}

func (c *chatInteractionCoordinator) isReadyLocked() bool {
	return c != nil && !c.shutdown && interactiveSessionActorReady(c.session) &&
		!c.waitingActive && !c.thinkingActive && !c.streamingActive &&
		!c.reasoningActive && !chatAgentStageBlocksReady(c.agentStage)
}

// chatSurfaceStatusKind 是 surface 状态机的语义家族。状态以结构化 kind 表达，
// detail 只承载展示文本（工具名 / retry 详情 / 面板文案），不参与语义判断。
// 这取代了旧的"自由字符串 + 各消费方前缀/精确匹配"状态协议：新增家族或子状态
// 只需在此声明，语义函数基于 kind 分发，不再要求多处解析函数同步维护相同的
// 前缀/精确词规则。
type chatSurfaceStatusKind int

const (
	chatSurfaceStatusIdle       chatSurfaceStatusKind = iota // Ready / 终态（Codex 对齐）
	chatSurfaceStatusWaiting                                 // 等待（legacy activity flag）
	chatSurfaceStatusThinking                                // 思考（thinking / reasoning）
	chatSurfaceStatusStreaming                               // 流式输出
	chatSurfaceStatusPlanning                                // 规划阶段
	chatSurfaceStatusCompacting                              // 手动 /compact 压缩中
	chatSurfaceStatusStopping                                // 中断清理
	chatSurfaceStatusTool                                    // 执行工具，detail=工具名/进度
	chatSurfaceStatusRetrying                                // 正在重试，detail=retry parts
	chatSurfaceStatusApproval                                // 等待审批（agent stage）
	chatSurfaceStatusAnswer                                  // 等待回答（agent stage）
	chatSurfaceStatusNotice                                  // 透传 UI 文案（detail=全文），非状态机语义
	chatSurfaceStatusAttention                               // 需要人工决定的完整性问题，不是活动 run
)

// chatSurfaceStatus 是 surface 状态的结构化描述。kind 决定语义（是否 running、
// 是否可中断、标题/角色/文案），detail 仅为展示数据。
type chatSurfaceStatus struct {
	kind   chatSurfaceStatusKind
	detail string
}

func (s chatSurfaceStatus) isRunning() bool {
	switch s.kind {
	case chatSurfaceStatusWaiting, chatSurfaceStatusThinking, chatSurfaceStatusStreaming,
		chatSurfaceStatusPlanning, chatSurfaceStatusCompacting, chatSurfaceStatusStopping,
		chatSurfaceStatusTool, chatSurfaceStatusRetrying,
		chatSurfaceStatusApproval, chatSurfaceStatusAnswer:
		return true
	default:
		return false
	}
}

// String 生成与旧 currentSurfaceStateLocked 一致的规范展示文本，供测试断言与
// 面向外部的输出（标题/日志）使用；语义判断一律走 kind，不要解析该文本。
func (s chatSurfaceStatus) String() string {
	switch s.kind {
	case chatSurfaceStatusTool:
		if detail := strings.TrimSpace(s.detail); detail != "" {
			return "Tool " + detail
		}
		return "Tool running"
	case chatSurfaceStatusStreaming:
		return "Streaming"
	case chatSurfaceStatusThinking:
		return "Thinking"
	case chatSurfaceStatusWaiting:
		return "Waiting"
	case chatSurfaceStatusPlanning:
		return "Planning"
	case chatSurfaceStatusCompacting:
		return "Compacting context"
	case chatSurfaceStatusStopping:
		return "Stopping"
	case chatSurfaceStatusApproval:
		return "Awaiting approval"
	case chatSurfaceStatusAnswer:
		return "Awaiting answer"
	case chatSurfaceStatusRetrying:
		if detail := strings.TrimSpace(s.detail); detail != "" {
			return "retrying " + detail
		}
		return "Retrying"
	case chatSurfaceStatusNotice:
		if detail := strings.TrimSpace(s.detail); detail != "" {
			return detail
		}
		return "Ready"
	case chatSurfaceStatusAttention:
		return "Needs attention"
	default:
		return "Ready"
	}
}

// currentSurfaceStateLocked 派生当前状态：agent stage 优先（结构化），否则回退
// 到 legacy activity flags。终态（Completed/Failed）按 Codex 对齐汇出 Ready。
func (c *chatInteractionCoordinator) currentSurfaceStateLocked() chatSurfaceStatus {
	switch normalizeChatAgentStage(c.agentStage) {
	case chatAgentStagePlanning:
		return chatSurfaceStatus{kind: chatSurfaceStatusPlanning}
	case chatAgentStageToolRunning:
		return chatSurfaceStatus{kind: chatSurfaceStatusTool, detail: c.agentStageDetail}
	case chatAgentStageAwaitingApproval:
		// detail 携带待审批工具名：TUI 渲染不受影响（审批行有自己的固定
		// 文案），但网关投影据此拼出「Waiting for approval: <tool>」。
		return chatSurfaceStatus{kind: chatSurfaceStatusApproval, detail: c.agentStageDetail}
	case chatAgentStageAwaitingAnswer:
		return chatSurfaceStatus{kind: chatSurfaceStatusAnswer, detail: c.agentStageDetail}
	case chatAgentStageStopping:
		return chatSurfaceStatus{kind: chatSurfaceStatusStopping}
	}
	if c.streamingActive {
		return chatSurfaceStatus{kind: chatSurfaceStatusStreaming}
	}
	if c.thinkingActive || c.reasoningActive {
		return chatSurfaceStatus{kind: chatSurfaceStatusThinking}
	}
	if c.waitingActive {
		return chatSurfaceStatus{kind: chatSurfaceStatusWaiting}
	}
	// A supervision auto-wake is started outside sendMessage, so it does not
	// toggle the legacy activity flags above. Never project that real actor run
	// as Ready merely because the foreground coordinator is locally idle.
	if !interactiveSessionActorReady(c.session) {
		return chatSurfaceStatus{kind: chatSurfaceStatusWaiting}
	}
	return chatSurfaceStatus{kind: chatSurfaceStatusIdle}
}

const chatSurfaceStatusSeparator = " · "

type chatStatusSegment struct {
	full        string
	compact     string
	mutedPrefix string
	kind        style.StatusSegmentKind
	role        style.Role
}

type fittedChatStatusSegment struct {
	chatStatusSegment
	text string
}

func buildChatSurfaceStatusModelForWidthAndInputMode(session *ChatSession, s chatSurfaceStatus, width int, inputMode chatInputMode) style.StatusLineModel {
	s, width = normalizeChatSurfaceStatusInput(s, width)
	fitted := fitChatSurfaceStatusSegments(buildChatSurfaceStatusSegments(session, s, inputMode), width)
	if len(fitted) == 0 {
		return style.StatusLineModel{State: style.RunReady}
	}

	model := style.StatusLineModel{HideState: true, Separator: chatSurfaceStatusSeparator}
	start := 0
	if fitted[0].kind == style.StatusSegState {
		model.HideState = false
		model.State = chatStatusRunState(fitted[0].role)
		model.StateText = fitted[0].text
		model.StateRole = fitted[0].role
		start = 1
	}
	for i := start; i < len(fitted); i++ {
		segment := fitted[i]
		role := segment.role
		if role == "" {
			role = style.RoleTextMuted
		}
		model.Segments = append(model.Segments, style.StatusSegment{
			Kind:        segment.kind,
			Text:        segment.text,
			MutedPrefix: segment.mutedPrefix,
			Priority:    i,
			Role:        role,
		})
	}
	return model
}

func buildChatPersistentStatusModelForWidth(session *ChatSession, width int) style.StatusLineModel {
	return buildChatSurfaceStatusModelForWidthAndInputMode(session, chatSurfaceStatus{kind: chatSurfaceStatusIdle}, width, chatInputModeChat)
}

func buildChatDynamicStatusModelForWidthAndInputMode(s chatSurfaceStatus, width int, inputMode chatInputMode, elapsed time.Duration) *style.StatusLineModel {
	return buildChatDynamicStatusModelForWidthInputModeAndCompletion(s, width, inputMode, elapsed, false)
}

// buildChatDynamicStatusModelForWidthInputModeAndCompletion keeps the legacy
// pure-render contract (ESC is advertised). Production call sites use
// buildChatDynamicStatusModelForWidthInputModeCompletionAndEsc so the suffix
// reflects whether an ESC consumer is actually armed.
func buildChatDynamicStatusModelForWidthInputModeAndCompletion(s chatSurfaceStatus, width int, inputMode chatInputMode, elapsed time.Duration, completed bool) *style.StatusLineModel {
	return buildChatDynamicStatusModelForWidthInputModeCompletionAndEscAt(s, width, inputMode, elapsed, completed, time.Time{}, true)
}

func buildChatDynamicStatusModelForWidthInputModeCompletionAndEsc(s chatSurfaceStatus, width int, inputMode chatInputMode, elapsed time.Duration, completed bool, escAvailable bool) *style.StatusLineModel {
	return buildChatDynamicStatusModelForWidthInputModeCompletionAndEscAt(s, width, inputMode, elapsed, completed, time.Time{}, escAvailable)
}

func buildChatDynamicStatusModelForWidthInputModeCompletionAndEscAt(s chatSurfaceStatus, width int, inputMode chatInputMode, elapsed time.Duration, completed bool, completedAt time.Time, escAvailable bool) *style.StatusLineModel {
	s, width = normalizeChatSurfaceStatusInput(s, width)
	// 完成摘要只属于已结束（非运行）的状态：supervision auto-wake 可以在前台
	// turn 的 deferred CompleteWaiting 之前接管状态行，此时 surface state 已经
	// 是运行态，绝不能让上一轮的 "Worked for …" 覆盖正在进行的 run（事故：
	// 状态栏显示 "Worked for 28m 41s" 后 transcript 仍在继续输出）。
	// 需要人工关注时不覆盖成 "Worked for …"。
	if completed && !s.isRunning() && s.kind != chatSurfaceStatusAttention {
		text := formatChatDynamicStatusCompletion(elapsed, completedAt)
		if ui.DisplayWidth(text) > width {
			text = compactStatusValue(text, width)
		}
		return &style.StatusLineModel{
			State:     style.RunReady,
			StateText: text,
			StateRole: style.RoleSuccess,
		}
	}
	action, role, interruptible := chatDynamicStatusAction(s, inputMode)
	if action == "" {
		return nil
	}
	suffix := ""
	if interruptible {
		hint := "esc to interrupt"
		if !escAvailable {
			// No armed ESC consumer (non-interactive/PTY host, or a turn not
			// driven by the local sendMessage frame): advertise the interrupt
			// paths that actually exist instead of a dead key. /stop is the
			// typed equivalent of Esc (2026-10-18 audit R3).
			hint = "ctrl+c or /stop"
		}
		suffix = fmt.Sprintf(" (%s • %s)", formatChatDynamicStatusElapsed(elapsed), hint)
	} else if s.kind == chatSurfaceStatusCompacting {
		// 不可中断，但仍需要秒表证明压缩仍在推进。
		suffix = fmt.Sprintf(" (%s)", formatChatDynamicStatusElapsed(elapsed))
	}
	if budget := width - ui.DisplayWidth("◦ "+suffix); budget >= 4 {
		action = compactStatusValue(action, budget)
	}
	text := "◦ " + action + suffix
	model := &style.StatusLineModel{
		State:     chatStatusRunState(role),
		StateText: text,
		StateRole: role,
	}
	return model
}

func formatChatDynamicStatusCompletion(elapsed time.Duration, completedAt time.Time) string {
	text := "Worked for " + formatChatDynamicStatusElapsed(elapsed)
	if !completedAt.IsZero() {
		text += " • " + completedAt.Local().Format("15:04")
	}
	return text
}

func chatDynamicStatusAction(s chatSurfaceStatus, inputMode chatInputMode) (string, style.Role, bool) {
	switch normalizeChatInputMode(inputMode) {
	case chatInputModeApproval:
		return "Waiting for approval", style.RoleApproval, true
	case chatInputModeAnswer:
		return "Waiting for answer", style.RoleWarning, true
	case chatInputModeSelection:
		return "Selecting an option", style.RoleInfo, false
	case chatInputModeConfirmation:
		return "Waiting for confirmation", style.RoleWarning, false
	case chatInputModeSecret:
		return "Waiting for credentials", style.RoleWarning, false
	case chatInputModePanel:
		return "Navigating panel", style.RoleInfo, false
	}

	switch s.kind {
	case chatSurfaceStatusTool:
		detail := compactStatusValue(s.detail, chatAgentStageDetailMaxWidth)
		if detail == "" {
			detail = "tool"
		}
		return "Running " + detail, style.RoleTool, true
	case chatSurfaceStatusRetrying:
		// llm.retry 的动态状态详情：状态行显示 "◦ Retrying step=1 attempt=2/3 ..."。
		if strings.TrimSpace(s.detail) == "" {
			return "Retrying", style.RoleWarning, true
		}
		detail := compactStatusValue(s.detail, chatAgentStageDetailMaxWidth)
		return "Retrying " + detail, style.RoleWarning, true
	case chatSurfaceStatusWaiting, chatSurfaceStatusThinking, chatSurfaceStatusPlanning:
		return "Analyzing", style.RoleReasoning, true
	case chatSurfaceStatusCompacting:
		// /compact 是同步命令，不支持 Esc 中断；只显示运行态与秒表。
		return "Compacting context…", style.RoleProgress, false
	case chatSurfaceStatusAttention:
		// 完整性/结算问题需要人工决定；不得复用活动 run 或 "Worked for" 文案。
		if detail := compactStatusValue(oneLineStatusDetail(s.detail), chatAgentStageDetailMaxWidth); detail != "" {
			return "Needs attention · " + detail, style.RoleError, false
		}
		return "Needs attention", style.RoleError, false
	case chatSurfaceStatusStreaming:
		return "Generating response", style.RoleProgress, true
	case chatSurfaceStatusApproval:
		return "Waiting for approval", style.RoleApproval, true
	case chatSurfaceStatusAnswer:
		return "Waiting for answer", style.RoleWarning, true
	case chatSurfaceStatusStopping:
		// Stopping is the cleanup phase after an interrupt: another Esc has no
		// further interrupt target, so the status line must not advertise it.
		return "Stopping", style.RoleWarning, false
	default:
		// Idle / Notice 不产生动态活动行。
		return "", "", false
	}
}

func formatChatDynamicStatusElapsed(elapsed time.Duration) string {
	seconds := int64(elapsed / time.Second)
	if seconds < 0 {
		seconds = 0
	}
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	minutes := seconds / 60
	remainingSeconds := seconds % 60
	if minutes < 60 {
		return fmt.Sprintf("%dm %ds", minutes, remainingSeconds)
	}
	hours := minutes / 60
	remainingMinutes := minutes % 60
	return fmt.Sprintf("%dh %dm %ds", hours, remainingMinutes, remainingSeconds)
}

func normalizeChatSurfaceStatusInput(s chatSurfaceStatus, width int) (chatSurfaceStatus, int) {
	if width <= 0 {
		width = 80
	}
	return s, width
}

func chatStatusRunState(role style.Role) style.RunState {
	switch role {
	case style.RoleReasoning:
		return style.RunThinking
	case style.RoleTool, style.RoleProgress:
		return style.RunStreaming
	case style.RoleApproval, style.RoleWarning:
		return style.RunWaiting
	case style.RoleError:
		return style.RunError
	default:
		return style.RunRunning
	}
}

func buildChatSurfaceStatusSegments(session *ChatSession, s chatSurfaceStatus, inputMode chatInputMode) []chatStatusSegment {
	segments := make([]chatStatusSegment, 0, 12)

	// Keep this projection capable of describing a complete status model for
	// non-surface consumers. The fixed-bottom production path requests a Ready
	// projection and renders live state in its dedicated composer-adjacent row.
	if modal := chatSurfaceModalStatusSegment(s, inputMode); modal.full != "" {
		segments = append(segments, presentChatStatusSegment(modal, style.StatusSegState, chatSurfaceModalStatusRole(s, inputMode)))
	}
	queuedCount, _ := queuedInteractiveInputState(session)
	if queuedCount > 0 {
		segments = append(segments, presentChatStatusSegment(chatStatusSegment{
			full:    fmt.Sprintf("队列 %d", queuedCount),
			compact: fmt.Sprintf("队%d", queuedCount),
		}, style.StatusSegMode, style.RoleWarning))
	}
	// Plan mode is an interactive composer mode rather than a transient agent
	// stage. Keep its compact ON/OFF state near the front so it remains visible
	// in the fixed-bottom status bar even when optional diagnostics are dropped.
	if planSeg := chatSurfacePlanModeStatusSegment(session); planSeg.full != "" {
		// §4.6：该段是 Web「常驻模式标识」的 CLI/TUI 对应物，危险档（bypass_permissions）
		// 自带告警角色，其余沿用强调色。
		role := style.RoleAccent
		if planSeg.role != "" {
			role = planSeg.role
		}
		segments = append(segments, presentChatStatusSegment(planSeg, style.StatusSegMode, role))
	}
	// Codex-style goal indicator: keep near the front so residual active goals
	// remain visible even when width drops optional diagnostics.
	if goalSeg := chatSurfaceGoalStatusSegment(session); goalSeg.full != "" {
		segments = append(segments, presentChatStatusSegment(goalSeg, style.StatusSegGoal, style.RoleProgress))
	}

	// Reference diagnostics: model · provider · routing · balance · context · turns · stream · [project] · branch · window · in · out · Fast
	if model := chatSurfaceModelStatusSegment(session); model.full != "" {
		segments = append(segments, presentChatStatusSegment(model, style.StatusSegModel, style.RoleAccent))
	}
	if providerSeg := chatSurfaceProviderStatusSegment(session); providerSeg.full != "" {
		segments = append(segments, presentChatStatusSegment(providerSeg, style.StatusSegProvider, style.RoleTextSecondary))
	}
	// 路由段（方案 §6.2/B6）：插在 provider 之后、balance 之前，与
	// chatAccountBalanceStatusInsertIndex 的「provider → routing → balance」
	// 顺序一致；关闭态显示 route:off，不隐藏（用户要能看出路由被关掉）。
	if routingSeg := chatSurfaceRoutingStatusSegment(session); routingSeg.full != "" {
		segments = append(segments, presentChatStatusSegment(routingSeg, style.StatusSegRouting, style.RoleAccent))
	}
	if balanceSeg := chatSurfaceAccountBalanceStatusSegment(session); balanceSeg.full != "" {
		segments = append(segments, presentChatStatusSegment(balanceSeg, style.StatusSegBalance, style.RoleSuccess))
	}
	if contextSeg := chatSurfaceContextUsedStatusSegment(session); contextSeg.full != "" {
		segments = append(segments, presentChatStatusSegment(contextSeg, style.StatusSegUsage, style.RoleProgress))
	}
	if turns := chatSurfaceCompactTurnsStatusSegment(session); turns.full != "" {
		segments = append(segments, presentChatStatusSegment(turns, style.StatusSegUsage, style.RoleProgress))
	}
	// 工作目录已上移到会话 ID 行（buildChatSessionIDLine）；原位置改为常驻
	// stream 状态：非流式请求没有增量回调，first_token_ms / assistant_delta
	// 会整体缺失且无任何提示（工作区偏好 stream:false 曾让整个工作区静默
	// 降级，见 511 条无首字采样的事故复盘），这个开关必须一眼可见。
	if streamSeg := chatSurfaceStreamStatusSegment(session); streamSeg.full != "" {
		role := style.RoleInfo
		if streamSeg.role != "" {
			role = streamSeg.role
		}
		segments = append(segments, presentChatStatusSegment(streamSeg, style.StatusSegMode, role))
	}
	// Project is only useful when it adds identity beyond the directory label.
	// The full cwd lives on the session ID row now; at the repo root,
	// basename(cwd) == project and the two rows would otherwise render the same
	// name twice (e.g. "E:\...\ai-agent-runtime" over "[ai-agent-runtime]").
	cwdSeg := chatSurfaceDirectoryStatusSegment(session)
	if projectSeg := chatSurfaceProjectStatusSegment(session); projectSeg.full != "" &&
		!chatStatusProjectRedundantWithDirectory(cwdSeg, projectSeg) {
		segments = append(segments, presentChatStatusSegment(projectSeg, style.StatusSegPath, style.RoleTextMuted))
	}
	if branchSeg := chatSurfaceGitBranchStatusSegment(session); branchSeg.full != "" {
		segments = append(segments, presentChatStatusSegment(branchSeg, style.StatusSegMeta, style.RoleInfo))
	}
	if windowSeg := chatSurfaceWindowStatusSegment(session); windowSeg.full != "" {
		segments = append(segments, presentChatStatusSegment(windowSeg, style.StatusSegUsage, style.RoleTextMuted))
	}
	if inSeg := chatSurfaceInputTokensStatusSegment(session); inSeg.full != "" {
		segments = append(segments, presentChatStatusSegment(inSeg, style.StatusSegUsage, style.RoleTextMuted))
	}
	if outSeg := chatSurfaceOutputTokensStatusSegment(session); outSeg.full != "" {
		segments = append(segments, presentChatStatusSegment(outSeg, style.StatusSegUsage, style.RoleTextMuted))
	}
	if fastSeg := chatSurfaceFastStatusSegment(session); fastSeg.full != "" {
		segments = append(segments, presentChatStatusSegment(fastSeg, style.StatusSegMode, style.RoleAccent))
	}
	return segments
}

func chatSurfaceAccountBalanceStatusSegment(session *ChatSession) chatStatusSegment {
	account, siteType, confidence := currentChatAccountBalance(session)
	if account == nil {
		return chatStatusSegment{}
	}
	view := accountViewFromProviderSnapshot(account, siteType, confidence)
	if view.BalanceValue == nil {
		if formatProviderAccountBalanceLine(account, siteType, confidence) == "" {
			return chatStatusSegment{}
		}
		return chatStatusSegment{full: "Balance synced", compact: "Bal synced"}
	}
	unit := strings.TrimSpace(view.DisplayUnit)
	if unit == "" {
		unit = strings.TrimSpace(view.Currency)
	}
	value := siteaccount.FormatBalanceAmount(*view.BalanceValue)
	if unit != "" {
		value += " " + unit
	}
	return chatStatusSegment{
		full:    "Balance " + value,
		compact: "Bal " + value,
	}
}

func presentChatStatusSegment(segment chatStatusSegment, kind style.StatusSegmentKind, role style.Role) chatStatusSegment {
	segment.kind = kind
	segment.role = role
	return segment
}

func fitChatSurfaceStatusSegments(segments []chatStatusSegment, width int) []fittedChatStatusSegment {
	if len(segments) == 0 {
		return nil
	}
	parts := make([]string, len(segments))
	for i, segment := range segments {
		parts[i] = segment.compact
		if parts[i] == "" {
			parts[i] = segment.full
		}
		// At normal terminal widths prefer the request breakdown to trailing
		// diagnostics. Keep just the total when even this prefix won't fit.
		if segment.mutedPrefix != "" && width >= 80 {
			parts[i] = segment.full
			if ui.DisplayWidth(strings.Join(parts[:i+1], chatSurfaceStatusSeparator)) > width {
				parts[i] = segment.compact
			}
		}
	}
	// Prefer full forms from the front when width allows.
	for i, segment := range segments {
		if segment.full == "" || segment.full == parts[i] || segment.mutedPrefix != "" {
			continue
		}
		candidate := append([]string(nil), parts...)
		candidate[i] = segment.full
		if ui.DisplayWidth(strings.Join(candidate, chatSurfaceStatusSeparator)) <= width {
			parts = candidate
		}
	}
	// Drop trailing optional segments until the line fits.
	for len(parts) > 1 && ui.DisplayWidth(strings.Join(parts, chatSurfaceStatusSeparator)) > width {
		parts = parts[:len(parts)-1]
	}
	// If still too wide, fall back to compact forms from the front.
	if ui.DisplayWidth(strings.Join(parts, chatSurfaceStatusSeparator)) > width {
		compactParts := make([]string, 0, len(parts))
		for i := range parts {
			value := segments[i].compact
			if value == "" {
				value = segments[i].full
			}
			compactParts = append(compactParts, value)
		}
		parts = compactParts
		for len(parts) > 1 && ui.DisplayWidth(strings.Join(parts, chatSurfaceStatusSeparator)) > width {
			parts = parts[:len(parts)-1]
		}
	}
	fitted := make([]fittedChatStatusSegment, 0, len(parts))
	for i, value := range parts {
		fitted = append(fitted, fittedChatStatusSegment{
			chatStatusSegment: segments[i],
			text:              value,
		})
	}
	return fitted
}

func chatPlanModeActive(session *ChatSession) bool {
	if session == nil {
		return false
	}
	return chatSessionPermissionMode(session) == runtimepolicy.ModePlan || planmode.IsActive(loadChatPlanMode(session))
}

// chatSurfacePlanStatusPathMaxWidth 是页脚计划路径的显示上限：与 provider(16)/branch(18)
// 同一套「短段固宽 + 省略号」惯例，宽一点是因为路径本身是识别信息。
const chatSurfacePlanStatusPathMaxWidth = 40

// chatSurfacePlanModeStatusSegment 是 Web「常驻模式标识」（§4.6）的 CLI/TUI 对应物：
// 段位保持在页脚最前部、窄宽度下也不被裁掉，因此它承担「当前权限模式常驻可见」的职责。
// 口径与 Web 横幅（session-mode-banner-shared.ts）逐条对齐：
//
//   - tone：plan → 强调色，bypass_permissions → 告警色（角色由调用方尊重），其余中性；
//   - plan active 的三要素：状态词 + 计划路径 + 读法（/plan review 查看正文）。状态优先级：
//     模型已请求裁决 > 计划正文可用（可评审）> 计划尚未写就；
//   - 计划路径取会话已有的 display path（state.PlanPath，与 Web 的 plan_path 同源），不在这里
//     拼绝对路径；active 且未记录路径时按默认 plan 文件名展示，与 /plan status 和 runtimeapi
//     的 plan 快照（plan_mode_handlers.go:396-399）同口径；
//   - 上屏形态遵循页脚既有 compact/full 规则：compact 保「状态 + 路径 + /plan」（命令枢纽，
//     窄宽度下不退化成只有状态），full 才展开成「/plan review 查看正文」；路径超长按
//     compactStatusValue 截断（与 provider/branch 段同一套省略号惯例）；
//   - 未知枚举不写死文案，回落后端原文，避免枚举漂移时页脚空白。
//
// 纯展示：这里不承载任何裁决动作（裁决仍走 composer 卡片 / `/plan` 命令）。
func chatSurfacePlanModeStatusSegment(session *ChatSession) chatStatusSegment {
	if session == nil {
		return chatStatusSegment{}
	}
	state := loadChatPlanMode(session)
	if chatPlanModeActive(session) {
		planPath := strings.TrimSpace(state.PlanPath)
		if planPath == "" {
			planPath = planmode.DefaultPlanPath
		}
		planPath = compactStatusValue(planPath, chatSurfacePlanStatusPathMaxWidth)
		const (
			readHintCompact = "/plan"
			readHintFull    = "/plan review 查看正文"
		)
		switch {
		case state.PendingExitRequest:
			return chatStatusSegment{
				full:    "Plan ON · 待裁决 · " + planPath + " · " + readHintFull,
				compact: "Plan·待裁决 · " + planPath + " · " + readHintCompact,
			}
		case planReviewReadyHint(session, state) != "":
			return chatStatusSegment{
				full:    "Plan ON · 已就绪 · " + planPath + " · " + readHintFull,
				compact: "Plan·就绪 · " + planPath + " · " + readHintCompact,
			}
		default:
			return chatStatusSegment{
				full:    "Plan ON · " + planPath + " · " + readHintFull,
				compact: "Plan ON · " + planPath + " · " + readHintCompact,
			}
		}
	}
	switch chatSessionPermissionMode(session) {
	case runtimepolicy.ModeBypassPermissions:
		// Web 用 danger tone 突出「已跳权」；页脚同样常驻。只读边界
		// 即使 bypass 也不会被放宽，因此把审批状态与有效能力同时显示。
		if chatSessionEffectiveReadOnly(session) {
			return chatStatusSegment{
				full:    chatReadOnlyApprovalBypassedLabel,
				compact: chatReadOnlyApprovalBypassedLabel,
				role:    style.RoleWarning,
			}
		}
		return chatStatusSegment{full: "Full Access", compact: "Full Access", role: style.RoleWarning}
	case runtimepolicy.ModeAcceptEdits:
		return chatStatusSegment{full: "Accept edits", compact: "Accept edits"}
	case runtimepolicy.ModePlan, runtimepolicy.ModeDefault, "":
		// 已知的两种非 active 态保持既有文本（Plan ON/OFF 是页脚既有词表）；空值等同
		// default——许多会话（以及测试夹具）从不显式设置该字段，不能因此把段位吞掉。
		return chatStatusSegment{full: "Plan OFF", compact: "Plan OFF"}
	default:
		value := formatChatStatusModeValue(string(chatSessionPermissionMode(session)))
		if value == "" {
			return chatStatusSegment{full: "Plan OFF", compact: "Plan OFF"}
		}
		return chatStatusSegment{full: value, compact: value}
	}
}

// chatSurfaceGoalStatusSegment mirrors Codex footer GoalStatusIndicator labels.
// Complete goals stay visible briefly so users see the achieved state; missing
// or unreadable goals are omitted.
func chatSurfaceGoalStatusSegment(session *ChatSession) chatStatusSegment {
	goal, ok, err := currentSessionGoal(session)
	if err != nil || !ok || goal == nil {
		return chatStatusSegment{}
	}
	usage := chatSurfaceGoalUsage(goal, chatGoalStatusActiveTurnStartedAt(session), time.Now())
	switch goal.Status {
	case runtimegoal.StatusActive:
		// G4 rearm 闸可见性（2026-10-18 修复）：恢复态默认 disarmed，自动续跑
		// 不会发生。若仍显示 "Pursuing goal"，用户会以为目标在推进而实际静止
		// （现场事故报告的核心症状），因此 disarmed 时给出明确的 idle 指示。
		if session != nil && session.goalContinuationDisarmed.Load() {
			return chatStatusSegment{full: "Goal idle (/goal resume)", compact: "Idle"}
		}
		if attempt := goalContinuationAttemptLabel(session); attempt != "" {
			// 自动续跑进行中：把进度带进状态栏（此前只有 debug 日志可见）。
			if usage != "" {
				return chatStatusSegment{
					full:    fmt.Sprintf("Pursuing goal (%s%s)", usage, attempt),
					compact: "Goal",
				}
			}
			return chatStatusSegment{full: "Pursuing goal" + attempt, compact: "Goal"}
		}
		if usage != "" {
			return chatStatusSegment{
				full:    fmt.Sprintf("Pursuing goal (%s)", usage),
				compact: "Goal",
			}
		}
		return chatStatusSegment{full: "Pursuing goal", compact: "Goal"}
	case runtimegoal.StatusPaused:
		return chatStatusSegment{
			full:    "Goal paused (/goal resume)",
			compact: "Paused",
		}
	case runtimegoal.StatusBlocked:
		return chatStatusSegment{
			full:    "Goal blocked (/goal resume)",
			compact: "Blocked",
		}
	case runtimegoal.StatusBudgetLimited:
		if usage != "" {
			return chatStatusSegment{
				full:    fmt.Sprintf("Goal unmet (%s)", usage),
				compact: "Unmet",
			}
		}
		return chatStatusSegment{full: "Goal abandoned", compact: "Unmet"}
	case runtimegoal.StatusComplete:
		if usage != "" {
			return chatStatusSegment{
				full:    fmt.Sprintf("Goal achieved (%s)", usage),
				compact: "Done",
			}
		}
		return chatStatusSegment{full: "Goal achieved", compact: "Done"}
	default:
		return chatStatusSegment{}
	}
}

// goalContinuationAttemptLabel 渲染自动续跑进行中的 " · attempt N"（配置
// 安全阀时为 N/M）后缀；不在续跑时返回空串（计数由 maybeAutoContinueActiveGoal
// 维护）。
func goalContinuationAttemptLabel(session *ChatSession) string {
	if session == nil {
		return ""
	}
	attempt := int(session.goalContinuationAttempt.Load())
	if attempt <= 0 {
		return ""
	}
	if limit := goalAutoContinuationLimit(session); limit > 0 {
		return fmt.Sprintf(" · attempt %d/%d", attempt, limit)
	}
	return fmt.Sprintf(" · attempt %d", attempt)
}

// chatSurfaceGoalUsage mirrors Codex active_goal_usage / completed_goal_usage.
// Active goals without a token budget always report elapsed time, and while a
// turn is running that elapsed time includes live seconds since
// max(goal.UpdatedAt, active_turn_started_at).
func chatSurfaceGoalUsage(goal *runtimegoal.SessionGoal, activeTurnStartedAt, now time.Time) string {
	if goal == nil {
		return ""
	}
	if goal.TokenBudget > 0 {
		if goal.Status == runtimegoal.StatusComplete {
			return fmt.Sprintf("%s tokens", formatChatSurfaceTokenCount(goal.TokensUsed))
		}
		if goal.Status == runtimegoal.StatusBudgetLimited {
			return fmt.Sprintf("%s / %s tokens", formatChatSurfaceTokenCount(goal.TokensUsed), formatChatSurfaceTokenCount(goal.TokenBudget))
		}
		return fmt.Sprintf("%s / %s", formatChatSurfaceTokenCount(goal.TokensUsed), formatChatSurfaceTokenCount(goal.TokenBudget))
	}
	seconds := chatSurfaceGoalElapsedSeconds(goal, activeTurnStartedAt, now)
	switch goal.Status {
	case runtimegoal.StatusActive, runtimegoal.StatusComplete:
		return formatChatSurfaceGoalElapsed(seconds)
	default:
		if seconds > 0 {
			return formatChatSurfaceGoalElapsed(seconds)
		}
		return ""
	}
}

func chatSurfaceGoalElapsedSeconds(goal *runtimegoal.SessionGoal, activeTurnStartedAt, now time.Time) int64 {
	if goal == nil {
		return 0
	}
	seconds := goal.TimeUsedSeconds
	if seconds < 0 {
		seconds = 0
	}
	if activeTurnStartedAt.IsZero() {
		return seconds
	}
	if now.IsZero() {
		now = time.Now()
	}
	switch goal.Status {
	case runtimegoal.StatusActive:
		// Codex GoalStatusState.indicator:
		// baseline = max(observed_at, active_turn_started_at)
		// For aicli, goal.UpdatedAt is the last persisted usage observation.
		baseline := activeTurnStartedAt
		if !goal.UpdatedAt.IsZero() && goal.UpdatedAt.After(baseline) {
			baseline = goal.UpdatedAt
		}
		if now.After(baseline) {
			seconds += int64(now.Sub(baseline) / time.Second)
		}
	case runtimegoal.StatusComplete:
		// Completion freezes the current turn at CompletedAt. Without this
		// segment the completed indicator falls back to TimeUsedSeconds, which
		// is only flushed at turn teardown, and briefly renders "0s".
		end := now
		switch {
		case goal.CompletedAt != nil:
			end = *goal.CompletedAt
		case !goal.UpdatedAt.IsZero():
			end = goal.UpdatedAt
		}
		baseline := activeTurnStartedAt
		if goal.CreatedAt.After(baseline) {
			baseline = goal.CreatedAt
		}
		if end.After(baseline) {
			seconds += int64(end.Sub(baseline) / time.Second)
		}
	}
	return seconds
}

func formatChatSurfaceTokenCount(n int) string {
	if n < 0 {
		n = 0
	}
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// formatChatSurfaceGoalElapsed mirrors Codex format_goal_elapsed_seconds.
func formatChatSurfaceGoalElapsed(seconds int64) string {
	if seconds < 0 {
		seconds = 0
	}
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	minutes := seconds / 60
	if minutes < 60 {
		return fmt.Sprintf("%dm", minutes)
	}
	hours := minutes / 60
	remainingMinutes := minutes % 60
	if hours >= 24 {
		days := hours / 24
		remainingHours := hours % 24
		return fmt.Sprintf("%dd %dh %dm", days, remainingHours, remainingMinutes)
	}
	if remainingMinutes == 0 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh %dm", hours, remainingMinutes)
}

// markChatGoalStatusActiveTurnStarted records the turn start used for live
// active-goal elapsed accrual. Subsequent marks in the same turn are no-ops so
// goal auto-continuation keeps a continuous wall-clock baseline.
func markChatGoalStatusActiveTurnStarted(session *ChatSession) {
	if session == nil {
		return
	}
	session.goalStatusMu.Lock()
	if session.goalStatusActiveTurnStartedAt.IsZero() {
		session.goalStatusActiveTurnStartedAt = time.Now()
	}
	session.goalStatusMu.Unlock()
}

func takeChatGoalStatusActiveTurnStartedAt(session *ChatSession) time.Time {
	if session == nil {
		return time.Time{}
	}
	session.goalStatusMu.Lock()
	startedAt := session.goalStatusActiveTurnStartedAt
	session.goalStatusActiveTurnStartedAt = time.Time{}
	session.goalStatusMu.Unlock()
	return startedAt
}

func clearChatGoalStatusActiveTurnStarted(session *ChatSession) {
	_ = takeChatGoalStatusActiveTurnStartedAt(session)
}

func chatGoalStatusActiveTurnStartedAt(session *ChatSession) time.Time {
	if session == nil {
		return time.Time{}
	}
	session.goalStatusMu.Lock()
	defer session.goalStatusMu.Unlock()
	return session.goalStatusActiveTurnStartedAt
}

func chatSurfaceModalStatusSegment(s chatSurfaceStatus, inputMode chatInputMode) chatStatusSegment {
	switch normalizeChatInputMode(inputMode) {
	case chatInputModeApproval:
		return chatStatusSegment{full: "等待审批", compact: "审批"}
	case chatInputModeAnswer:
		return chatStatusSegment{full: "等待回答", compact: "回答"}
	case chatInputModeSelection:
		return chatStatusSegment{full: "选择选项", compact: "选择"}
	case chatInputModeConfirmation:
		return chatStatusSegment{full: "确认操作", compact: "确认"}
	case chatInputModeSecret:
		return chatStatusSegment{full: "输入密钥", compact: "密钥"}
	case chatInputModePanel:
		return chatStatusSegment{full: "面板导航", compact: "导航"}
	}

	switch s.kind {
	case chatSurfaceStatusTool:
		detail := strings.TrimSpace(s.detail)
		if detail != "" {
			return chatStatusSegment{
				full:    "执行工具 " + detail,
				compact: "执行工具",
			}
		}
		return chatStatusSegment{full: "执行工具", compact: "执行工具"}
	case chatSurfaceStatusIdle:
		// Codex-aligned idle surface: terminal outcomes do not keep a sticky label.
		return chatStatusSegment{}
	case chatSurfaceStatusWaiting:
		return chatStatusSegment{full: "等待", compact: "等待"}
	case chatSurfaceStatusThinking:
		return chatStatusSegment{full: "思考", compact: "思考"}
	case chatSurfaceStatusStreaming:
		return chatStatusSegment{full: "输出中", compact: "输出中"}
	case chatSurfaceStatusPlanning:
		return chatStatusSegment{full: "规划中", compact: "规划中"}
	case chatSurfaceStatusCompacting:
		return chatStatusSegment{full: "压缩上下文中", compact: "压缩"}
	case chatSurfaceStatusApproval:
		return chatStatusSegment{full: "等待审批", compact: "审批"}
	case chatSurfaceStatusAnswer:
		return chatStatusSegment{full: "等待回答", compact: "回答"}
	case chatSurfaceStatusStopping:
		return chatStatusSegment{full: "停止中", compact: "停止"}
	case chatSurfaceStatusRetrying:
		return chatStatusSegment{full: "重试中", compact: "重试"}
	default:
		display := chatSurfaceStateDisplay(s)
		if display == "" || display == "就绪" {
			return chatStatusSegment{}
		}
		return chatStatusSegment{full: display, compact: compactChatSurfaceState(s)}
	}
}

func chatSurfaceModalStatusRole(s chatSurfaceStatus, inputMode chatInputMode) style.Role {
	switch normalizeChatInputMode(inputMode) {
	case chatInputModeApproval:
		return style.RoleApproval
	case chatInputModeAnswer, chatInputModeSelection, chatInputModeConfirmation,
		chatInputModeSecret, chatInputModePanel:
		return style.RoleWarning
	}
	switch s.kind {
	case chatSurfaceStatusThinking:
		return style.RoleReasoning
	case chatSurfaceStatusTool, chatSurfaceStatusStreaming, chatSurfaceStatusPlanning,
		chatSurfaceStatusCompacting:
		return style.RoleTool
	case chatSurfaceStatusWaiting, chatSurfaceStatusApproval, chatSurfaceStatusAnswer,
		chatSurfaceStatusStopping, chatSurfaceStatusRetrying:
		return style.RoleWarning
	default:
		return style.RoleInfo
	}
}

func chatSurfaceModelStatusSegment(session *ChatSession) chatStatusSegment {
	if session == nil {
		return chatStatusSegment{}
	}
	model := strings.TrimSpace(firstNonEmptyChatValue(session.EffectiveModel, session.Model))
	if model == "" {
		return chatStatusSegment{}
	}
	effort := strings.TrimSpace(firstNonEmptyChatValue(
		session.EffectiveReasoningEffort,
		session.ReasoningEffort,
		session.RequestedReasoningEffort,
	))
	if effort != "" {
		effort = strings.ToLower(effort)
		full := model + " " + effort
		compactModel := compactStatusValue(model, 16)
		return chatStatusSegment{
			full:    full,
			compact: compactModel + " " + effort,
		}
	}
	return chatStatusSegment{
		full:    model,
		compact: compactStatusValue(model, 16),
	}
}

func chatSurfaceProviderStatusSegment(session *ChatSession) chatStatusSegment {
	if session == nil {
		return chatStatusSegment{}
	}
	provider := strings.TrimSpace(firstNonEmptyChatValue(
		session.EffectiveProvider,
		session.ProviderName,
	))
	if provider == "" {
		provider = strings.TrimSpace(session.Provider.GetProtocol())
	}
	if provider == "" {
		return chatStatusSegment{}
	}
	return chatStatusSegment{
		full:    provider,
		compact: compactStatusValue(provider, 16),
	}
}

func chatSurfaceContextUsedStatusSegment(session *ChatSession) chatStatusSegment {
	if session == nil {
		return chatStatusSegment{}
	}
	budget := resolveSharedChatPromptBudget(session)
	hasWindow := budget.ActiveTurnMaxTokens > 0 ||
		budget.ModelCapabilityMaxContextTokens > 0 ||
		budget.ProviderContextLimit > 0 ||
		session.ContextWindowTokenCount > 0 ||
		session.ContextTokenCount > 0 ||
		len(session.Messages) > 0
	if !hasWindow {
		return chatStatusSegment{}
	}
	totalWindow := resolveChatStatusContextWindowTokens(session)
	if totalWindow <= 0 {
		totalWindow = budget.ActiveTurnMaxTokens
	}
	if totalWindow <= 0 {
		return chatStatusSegment{}
	}
	usedTokens := resolveChatStatusContextUsedTokens(session)
	percent := chatStatusContextUsedPercent(usedTokens, totalWindow)
	return chatStatusSegment{
		full:    fmt.Sprintf("Context %d%% used", percent),
		compact: fmt.Sprintf("Ctx %d%%", percent),
	}
}

func chatSurfaceCompactTurnsStatusSegment(session *ChatSession) chatStatusSegment {
	budget := resolveSharedChatPromptBudget(session)
	limit := budget.ModelCapabilityAutoCompactRoundLimit
	if limit <= 0 {
		return chatStatusSegment{}
	}
	requests, hasPrefix := chatDisplayProgressInputs(session, budget.ResolvedProvider, budget.ResolvedModel)
	session.promptMessagesMu.Lock()
	if session.promptWindow.Rows != len(session.Messages) {
		session.promptWindow = historyguard.IndexWindow(session.Messages)
	}
	window := session.promptWindow
	if session.actorWindow != nil {
		// Actor snapshots already include the outgoing user-role prefix.
		window = *session.actorWindow
	} else if hasPrefix {
		window = window.WithSessionUserContext()
	}
	p := historyguard.SelectProgress(window, requests, budget.ModelCapabilityAutoCompactRoundMode, limit)
	session.promptMessagesMu.Unlock()
	total := fmt.Sprintf("%d/%d %s", p.Total, p.Limit, p.Unit)
	if !p.SplitKnown {
		return chatStatusSegment{full: total}
	}
	prefix := fmt.Sprintf("[%d+%d] ", p.Left, p.Right)
	return chatStatusSegment{full: prefix + total, compact: total, mutedPrefix: prefix}
}

func chatSurfaceDirectoryStatusSegment(session *ChatSession) chatStatusSegment {
	cwd := resolveChatStatusCurrentDirectory(session)
	if cwd == "" {
		return chatStatusSegment{}
	}
	return chatStatusSegment{
		full:    cwd,
		compact: compactChatStatusDirectory(cwd),
	}
}

// chatStatusProjectRedundantWithDirectory reports whether the project segment
// would visually duplicate the directory segment. Keep the directory segment
// (it can expand to a full path when width allows) and drop the project name.
func chatStatusProjectRedundantWithDirectory(cwdSeg, projectSeg chatStatusSegment) bool {
	project := strings.TrimSpace(projectSeg.full)
	if project == "" {
		return true
	}
	projectCompact := strings.TrimSpace(projectSeg.compact)
	if cwdCompact := strings.TrimSpace(cwdSeg.compact); cwdCompact != "" {
		if strings.EqualFold(cwdCompact, project) ||
			(projectCompact != "" && strings.EqualFold(cwdCompact, projectCompact)) {
			return true
		}
	}
	cwdFull := strings.TrimSpace(cwdSeg.full)
	if cwdFull == "" {
		return false
	}
	base := filepath.Base(filepath.Clean(cwdFull))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return false
	}
	if strings.EqualFold(base, project) {
		return true
	}
	if projectCompact != "" && strings.EqualFold(base, projectCompact) {
		return true
	}
	return false
}

func chatSurfaceProjectStatusSegment(session *ChatSession) chatStatusSegment {
	name := resolveChatStatusProjectName(session)
	if name == "" {
		return chatStatusSegment{}
	}
	return chatStatusSegment{
		full:    name,
		compact: compactStatusValue(name, 16),
	}
}

func chatSurfaceGitBranchStatusSegment(session *ChatSession) chatStatusSegment {
	branch := resolveChatStatusGitBranch(session)
	if branch == "" {
		return chatStatusSegment{}
	}
	return chatStatusSegment{
		full:    branch,
		compact: compactStatusValue(branch, 18),
	}
}

func chatSurfaceWindowStatusSegment(session *ChatSession) chatStatusSegment {
	windowTokens := resolveChatStatusContextWindowTokens(session)
	if windowTokens <= 0 {
		budget := resolveSharedChatPromptBudget(session)
		windowTokens = budget.ModelCapabilityMaxContextTokens
		if windowTokens <= 0 {
			windowTokens = budget.ProviderContextLimit
		}
		if windowTokens <= 0 {
			windowTokens = budget.ActiveTurnMaxTokens
		}
	}
	if windowTokens <= 0 {
		return chatStatusSegment{}
	}
	label := strings.ToUpper(compactStatusCount(windowTokens)) + " window"
	return chatStatusSegment{full: label, compact: label}
}

func chatSurfaceInputTokensStatusSegment(session *ChatSession) chatStatusSegment {
	inputTokens := resolveChatStatusInputTokens(session)
	if inputTokens <= 0 {
		return chatStatusSegment{}
	}
	label := strings.ToUpper(compactStatusCount(inputTokens)) + " in"
	return chatStatusSegment{full: label, compact: label}
}

func chatSurfaceOutputTokensStatusSegment(session *ChatSession) chatStatusSegment {
	outputTokens := resolveChatStatusOutputTokens(session)
	if outputTokens <= 0 {
		return chatStatusSegment{}
	}
	label := strings.ToUpper(compactStatusCount(outputTokens)) + " out"
	return chatStatusSegment{full: label, compact: label}
}

func chatSurfaceFastStatusSegment(session *ChatSession) chatStatusSegment {
	// Fast is a Codex service-tier control (service_tier=priority), not stream mode.
	if !chatSessionSupportsFastMode(session) {
		return chatStatusSegment{}
	}
	if session.FastMode {
		return chatStatusSegment{full: "Fast on", compact: "Fast on"}
	}
	return chatStatusSegment{full: "Fast off", compact: "Fast off"}
}

// chatSurfaceStreamStatusSegment 是常驻的流式开关状态段（Fast 段同款口径）。
// 非流式请求没有增量回调，首字延迟等观测数据会静默缺失，开关状态必须可见；
// 关闭态用告警角色提醒。/stream 切换后 RefreshStatus 会重建本段。
func chatSurfaceStreamStatusSegment(session *ChatSession) chatStatusSegment {
	if session == nil {
		return chatStatusSegment{}
	}
	if session.Stream {
		return chatStatusSegment{full: "stream on", compact: "stream on", role: style.RoleInfo}
	}
	return chatStatusSegment{full: "stream off", compact: "stream off", role: style.RoleWarning}
}

func resolveChatStatusProjectName(session *ChatSession) string {
	if session != nil {
		if name := strings.TrimSpace(session.ProfileName); name != "" {
			return name
		}
	}
	cwd := resolveChatStatusCurrentDirectory(session)
	if cwd == "" {
		return ""
	}
	if root := findGitRoot(cwd); root != "" {
		base := filepath.Base(root)
		if base != "" && base != "." && base != string(filepath.Separator) {
			return base
		}
	}
	base := filepath.Base(filepath.Clean(cwd))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return ""
	}
	return base
}

func resolveChatStatusInputTokens(session *ChatSession) int {
	if session == nil {
		return 0
	}
	if session.InputTokenCount > 0 {
		return session.InputTokenCount
	}
	usage := chatStatusTokenUsageSnapshotForSession(session)
	return usage.Input
}

func resolveChatStatusOutputTokens(session *ChatSession) int {
	if session == nil {
		return 0
	}
	if session.OutputTokenCount > 0 {
		return session.OutputTokenCount
	}
	usage := chatStatusTokenUsageSnapshotForSession(session)
	return usage.Output
}

type chatStatusGitCacheEntry struct {
	branch    string
	checkedAt time.Time
}

var (
	chatStatusGitCacheMu sync.Mutex
	chatStatusGitCache   = map[string]chatStatusGitCacheEntry{}
	// chatStatusGitBranchLookup is overridable in tests to avoid real git calls.
	chatStatusGitBranchLookup = lookupChatStatusGitBranch
)

const chatStatusGitCacheTTL = 5 * time.Second
const chatStatusGitLookupTimeout = 250 * time.Millisecond

func resetChatStatusGitBranchCacheForTest() {
	chatStatusGitCacheMu.Lock()
	chatStatusGitCache = map[string]chatStatusGitCacheEntry{}
	chatStatusGitCacheMu.Unlock()
}

// invalidateChatStatusGitBranchCache drops the cached branch for session cwd so
// the next resolve re-probes git. Codex refreshes branch after turn complete.
func invalidateChatStatusGitBranchCache(session *ChatSession) {
	cwd := resolveChatStatusCurrentDirectory(session)
	if cwd == "" {
		return
	}
	clean := filepath.Clean(cwd)
	chatStatusGitCacheMu.Lock()
	delete(chatStatusGitCache, clean)
	chatStatusGitCacheMu.Unlock()
}

func resolveChatStatusGitBranch(session *ChatSession) string {
	cwd := resolveChatStatusCurrentDirectory(session)
	if cwd == "" {
		return ""
	}
	clean := filepath.Clean(cwd)

	chatStatusGitCacheMu.Lock()
	if entry, ok := chatStatusGitCache[clean]; ok && time.Since(entry.checkedAt) < chatStatusGitCacheTTL {
		branch := entry.branch
		chatStatusGitCacheMu.Unlock()
		return branch
	}
	chatStatusGitCacheMu.Unlock()

	branch := chatStatusGitBranchLookup(clean)
	chatStatusGitCacheMu.Lock()
	chatStatusGitCache[clean] = chatStatusGitCacheEntry{
		branch:    branch,
		checkedAt: time.Now(),
	}
	chatStatusGitCacheMu.Unlock()
	return branch
}

func lookupChatStatusGitBranch(cwd string) string {
	if strings.TrimSpace(cwd) == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), chatStatusGitLookupTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "git", "-C", cwd, "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	output, err := cmd.Output()
	if err != nil {
		return ""
	}
	branch := strings.TrimSpace(string(output))
	if branch == "" || branch == "HEAD" {
		return ""
	}
	return branch
}

func compactChatSurfaceState(s chatSurfaceStatus) string {
	switch s.kind {
	case chatSurfaceStatusTool:
		return "执行工具"
	case chatSurfaceStatusIdle:
		return "就绪"
	case chatSurfaceStatusWaiting:
		return "等待"
	case chatSurfaceStatusThinking:
		return "思考"
	case chatSurfaceStatusStreaming:
		return "输出中"
	case chatSurfaceStatusPlanning:
		return "规划中"
	case chatSurfaceStatusCompacting:
		return "压缩中"
	case chatSurfaceStatusApproval:
		return "等待审批"
	case chatSurfaceStatusAnswer:
		return "等待回答"
	case chatSurfaceStatusStopping:
		return "停止中"
	case chatSurfaceStatusRetrying:
		return "重试中"
	case chatSurfaceStatusAttention:
		return "需要关注"
	default:
		return compactStatusValue(s.detail, 10)
	}
}

func chatSurfaceStateDisplay(s chatSurfaceStatus) string {
	if s.kind == chatSurfaceStatusTool {
		if detail := strings.TrimSpace(s.detail); detail != "" {
			return "执行工具 " + detail
		}
		return "执行工具"
	}
	return compactChatSurfaceState(s)
}

func chatInputModeForSurfaceState(s chatSurfaceStatus) chatInputMode {
	switch s.kind {
	case chatSurfaceStatusApproval:
		return chatInputModeApproval
	case chatSurfaceStatusAnswer:
		return chatInputModeAnswer
	default:
		return chatInputModeChat
	}
}

func chatSurfaceStateIsRunning(s chatSurfaceStatus) bool {
	return s.isRunning()
}

func compactChatStatusDirectory(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	clean := filepath.Clean(cwd)
	base := filepath.Base(clean)
	if base == "." || base == string(filepath.Separator) || base == "" {
		return compactStatusValue(clean, 20)
	}
	return compactStatusValue(base, 20)
}

func resolveChatStatusCurrentDirectory(session *ChatSession) string {
	// 会话工作目录走权威锚点（方案 2）：WorkspaceAnchor 由启动/恢复路径固化，
	// profile 热切换不改写。此前这里回退到 ProfileRoot——profile 切换后 /status
	// 的 Directory 会漂到 ~/.aicli/profiles/<name>，是"切换后工作目录被改"的
	// 展示面之一。ProfileRoot 是配置来源目录，不再充当工作目录。
	if session != nil {
		if anchor := strings.TrimSpace(session.WorkspaceAnchor); anchor != "" {
			return anchor
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return ""
}

func resolveChatStatusUsedTokens(session *ChatSession) int {
	if session == nil {
		return 0
	}
	if session.ContextTokenCount > 0 {
		return session.ContextTokenCount
	}
	return resolveChatContextSnapshotTokens(session, nil)
}

func applyChatStatusMessageCount(session *ChatSession, count int, forceRefresh bool) {
	if session == nil || count <= 0 {
		return
	}
	changed := session.StatusMessageCount != count
	session.StatusMessageCount = count
	if (changed || forceRefresh) && session.Interaction != nil {
		session.Interaction.RefreshStatus("")
	}
}

func compactStatusValue(value string, maxWidth int) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if maxWidth > 0 && ui.DisplayWidth(value) > maxWidth {
		return truncateStatusValue(value, maxWidth)
	}
	return value
}

func compactStatusCount(value int) string {
	switch {
	case value < 1000:
		return fmt.Sprintf("%d", value)
	case value < 10_000:
		return trimStatusFloat(fmt.Sprintf("%.1f", float64(value)/1000)) + "k"
	case value < 1_000_000:
		return fmt.Sprintf("%dk", value/1000)
	case value < 10_000_000:
		return trimStatusFloat(fmt.Sprintf("%.1f", float64(value)/1_000_000)) + "m"
	default:
		return fmt.Sprintf("%dm", value/1_000_000)
	}
}

func trimStatusFloat(value string) string {
	value = strings.TrimSpace(value)
	value = strings.TrimRight(value, "0")
	value = strings.TrimRight(value, ".")
	if value == "" {
		return "0"
	}
	return value
}

func truncateStatusValue(line string, width int) string {
	if width <= 0 {
		width = 80
	}
	if ui.DisplayWidth(line) <= width {
		return line
	}
	if width <= 3 {
		return ""
	}
	var builder strings.Builder
	current := 0
	limit := width - 3
	for _, r := range line {
		w := ui.DisplayWidth(string(r))
		if w <= 0 {
			continue
		}
		if current+w > limit {
			break
		}
		builder.WriteRune(r)
		current += w
	}
	builder.WriteString("...")
	return builder.String()
}

func (c *chatInteractionCoordinator) StartThinking() {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.beginMessageLocked() {
		return
	}
	c.thinkingActive = true
	if chatAgentStageIsTerminal(c.agentStage) {
		c.agentStage = chatAgentStageIdle
		c.agentStageDetail = ""
	}
	c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
}

func (c *chatInteractionCoordinator) ClearThinking() {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.thinkingActive {
		return
	}
	c.clearThinkingLocked()
	c.thinkingActive = false
	c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
}

func (c *chatInteractionCoordinator) RenderAssistant(response string) {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.beginMessageLocked() {
		return
	}
	response = sanitizeInteractiveAsyncTeamLaunchResponse(response)
	cell := c.finalAssistantCellLocked(response)
	meta := cellBoundaryMeta(cell)
	meta.GroupKey = c.ensureAssistantBoundaryGroupLocked()
	c.commitHistoryCellLocked(cell, c.gapBeforeBlockLocked(meta), meta)
	c.assistantBoundaryGroupID = ""
}

// RenderLocalAssistant commits a final response produced outside the runtime
// event bridge (for example a legacy non-stream executor). Runtime assistant
// events continue to use RenderAssistant through the projection-only callback;
// calling both paths for one response would duplicate the Scene cell.
func (c *chatInteractionCoordinator) RenderLocalAssistant(response string) {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput || strings.TrimSpace(response) == "" {
		return
	}
	c.mu.Lock()
	if !c.beginMessageLocked() {
		c.mu.Unlock()
		return
	}
	bridge := c.session.RuntimeEventBridge
	response = sanitizeInteractiveAsyncTeamLaunchResponse(response)
	groupKey := c.ensureAssistantBoundaryGroupLocked()
	if bridge != nil {
		bridge.submitAssistantWithBoundaryGroup(response, groupKey)
	}
	cell := c.finalAssistantCellLocked(response)
	meta := cellBoundaryMeta(cell)
	meta.GroupKey = groupKey
	c.commitHistoryCellLocked(cell, c.gapBeforeBlockLocked(meta), meta)
	c.assistantBoundaryGroupID = ""
	c.mu.Unlock()
	c.postTranscriptSnapshotFromBridge(bridge)
}

func (c *chatInteractionCoordinator) RenderReasoningDelta(block *runtimetypes.ReasoningBlock) {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput || block == nil {
		return
	}
	display := block.RawDisplayText()
	if display == "" {
		return
	}
	c.mu.Lock()
	var activeShadowAction ui.UIAction
	defer func() {
		c.mu.Unlock()
		if activeShadowAction != nil {
			if !c.postCausalUIAction(activeShadowAction) {
				writeSessionDebugInfo(c.session, "[band] RenderReasoningDelta shadow action dropped", false)
			}
		}
	}()
	if !c.reasoningActive {
		if !c.beginMessageLocked() {
			return
		}
		c.reasoningActive = true
		// A reasoning block starts a fresh exact-request group unless assistant
		// deltas for that request already opened one out of order.
		if !c.streamingActive {
			c.beginAssistantBoundaryGroupLocked()
		} else {
			c.ensureAssistantBoundaryGroupLocked()
		}
		c.reasoningRendered = false
		c.reasoningMarkdownMode = false
		// Dividers below end with writeLineLocked, so the cursor is at a row
		// boundary. Keep reasoningTrailingLF true until a mid-line delta flips it.
		c.reasoningTrailingLF = true
		c.reasoningBuffer.Reset()
		if meta := chatReasoningMetaLine(block); meta != "" {
			c.reasoningMeta = meta
		} else {
			c.reasoningMeta = ""
		}
		if !c.unifiedRenderer && c.shouldLiveStreamOutputLocked() {
			c.writeLineLocked(ui.FormatAssistantSupplementBlock(chatToolDivider("reasoning")))
			if c.reasoningMeta != "" {
				c.writeLineLocked(ui.FormatAssistantSupplementBlock(c.reasoningMeta))
			}
		}
		c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
	}
	delta := display
	if !c.unifiedRenderer {
		delta = normalizeAssistantStreamDelta(c.reasoningBuffer.String(), display)
	}
	if delta == "" {
		return
	}
	fullContent := c.reasoningBuffer.String() + delta
	if c.unifiedRenderer {
		// The runtime event has already advanced the canonical Scene reasoning
		// item. Keep only lifecycle state and publish that Scene snapshot; the
		// coordinator must not retain a second copy of provider body bytes or
		// derive a divider, Markdown mode, or terminal output from them.
		activeShadowAction = c.unifiedSceneActiveCellActionLocked()
		if activeShadowAction == nil {
			// Same mount gap as RenderAssistantDelta: when invoked outside the
			// UI actor reducer (compatibility core loop), the reducer-side
			// ReplaceTranscript mount never runs, so mount here.
			activeShadowAction = c.unifiedSceneMountActionLocked()
		}
		return
	}
	if c.shouldLiveStreamOutputLocked() {
		// Markdown reasoning can only be rendered from a complete document;
		// incremental deltas would leave spans/fences open. Once the content
		// classifies as markdown, hold the scrollback and render the whole
		// document once at finalize time (mirrors the assistant stream policy).
		if !c.reasoningRendered && !c.reasoningMarkdownMode && c.classifyAssistantStreamModeLocked(fullContent) == assistantStreamModeMarkdown {
			c.reasoningMarkdownMode = true
		} else if !c.reasoningMarkdownMode {
			c.writeIndentedStreamingDeltaLocked(delta, "", ui.AssistantContentIndent()+"  ", &c.reasoningRendered, &c.reasoningTrailingLF)
		}
	}
	c.reasoningBuffer.WriteString(delta)
	activeShadowAction = c.activeSourceShadowActionLocked(ui.ActiveStreamSourceSnapshot{
		Active:    true,
		Kind:      cell.ActiveReasoning,
		Source:    c.reasoningBuffer.String(),
		StableEnd: c.reasoningBuffer.Len(),
	})
}

func (c *chatInteractionCoordinator) RenderAssistantDelta(delta string) {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput || delta == "" {
		return
	}
	c.mu.Lock()
	var activeShadowAction ui.UIAction
	defer func() {
		c.mu.Unlock()
		if activeShadowAction != nil {
			// The coordinator mutex must not be held while entering the bounded
			// UI mailbox. RenderAssistantDelta is normally called from the
			// runtime-event reducer, so preserve that action's happens-before
			// relation through the causal follow-up queue. Outside a reducer the
			// helper falls back to the normal durable mailbox post.
			// This is a shadow AppState update only; legacy ActiveBand painting
			// above remains unchanged.
			if !c.postCausalUIAction(activeShadowAction) {
				writeSessionDebugInfo(c.session, "[band] RenderAssistantDelta shadow action dropped", false)
			}
		}
	}()
	if !c.streamingActive {
		if !c.reasoningActive {
			if !c.beginMessageLocked() {
				return
			}
		}
		c.streamingActive = true
		c.ensureAssistantBoundaryGroupLocked()
		c.updateSurfaceStatusLocked(chatSurfaceStatus{kind: chatSurfaceStatusStreaming})
		c.streamRendered = false
		c.streamMode = assistantStreamModeUnknown
		c.streamRenderedPrefixLen = 0
		c.streamEnqueuedPrefixLen = 0
		// Cursor starts at row boundary. First delta (if any) may open a mid-line row
		// and flip streamTrailingLF=false via writeIndentedStreamingDeltaLocked.
		c.streamTrailingLF = true
		c.streamLines = 0
		c.streamBuffer.Reset()
		if !c.unifiedRenderer && c.activeStream != nil {
			c.activeStream.BeginAssistant("assistant")
		}
		c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
	}
	delta = normalizeAssistantStreamDelta(c.streamBuffer.String(), delta)
	if delta == "" {
		return
	}
	previousContent := c.streamBuffer.String()
	previousMode := c.streamMode
	c.streamBuffer.WriteString(delta)
	c.streamLines += strings.Count(delta, "\n")
	if c.unifiedRenderer {
		// The runtime event has already advanced the mutable Scene cell before
		// it reaches this callback. Do not create an ActiveStreamController
		// projection or legacy ActiveBand frame: the Scene snapshot and the
		// fenced AppState update below are the only visual source.
		activeShadowAction = c.unifiedSceneActiveCellActionLocked()
		if activeShadowAction == nil {
			// The Scene carries a mutable active cell that AppState has not
			// mounted yet. The reducer-side mount (applyRuntimeEventActionWithContext)
			// only runs when the RuntimeEvent is delivered through the UI actor
			// mailbox; RenderAssistantDelta is also invoked from the
			// compatibility core loop, where that sibling never executes.
			// Falling back here keeps the unified band populated on every path.
			activeShadowAction = c.unifiedSceneMountActionLocked()
		}
		return
	}
	if c.streamMode != assistantStreamModeMarkdown {
		nextMode := c.classifyAssistantStreamModeLocked(c.streamBuffer.String())
		if nextMode == assistantStreamModeMarkdown {
			if previousMode != assistantStreamModeMarkdown && c.streamRendered && c.streamRenderedPrefixLen == 0 {
				c.streamRenderedPrefixLen = len(previousContent)
				c.streamEnqueuedPrefixLen = c.streamRenderedPrefixLen
			}
			c.streamMode = assistantStreamModeMarkdown
			if previousMode != assistantStreamModeMarkdown {
				c.rebuildPendingStableCommitLocked(true)
			}
		} else if c.streamMode == assistantStreamModeUnknown && nextMode == assistantStreamModeText {
			c.streamMode = assistantStreamModeText
		}
	}

	// Phase 5 active cell: track stable markdown / coalesced frames without
	// writing extra scrollback. Transcript still follows the paths below.
	// newlyStable is the controller's stable plain cut (full delta for text mode).
	newlyStable := c.paintActiveStreamLocked(delta, c.streamMode == assistantStreamModeMarkdown)
	activeShadowAction = c.activeStreamShadowActionLocked()

	if c.shouldLiveStreamOutputLocked() && !c.reasoningActive && !c.streamPresentationDeferred {
		if c.streamMode == assistantStreamModeMarkdown {
			// Keep markdown holdback until finalize so formatted blocks land once.
			// Surface path already mirrors progress via ActiveBand above.
			return
		}
		// No-surface plain-text live stream: emit already-stable text only.
		// Text mode treats each delta as stable; empty means nothing new to write.
		if newlyStable == "" && c.streamRendered {
			return
		}
		if !c.streamRendered {
			// First activation writes the full classified buffer so far.
			// 纯空白缓冲没有可见内容：直接跳过，避免在 "end reasoning" 分隔线
			// 之后写出孤立一行的 "• " 幽灵行（等真实文本到达时再走首激活）。
			if strings.TrimSpace(c.streamBuffer.String()) == "" {
				return
			}
			c.writeIndentedStreamingDeltaLocked(c.streamBuffer.String(), "", "", &c.streamRendered, &c.streamTrailingLF)
			return
		}
		c.writeIndentedStreamingDeltaLocked(newlyStable, "", "", &c.streamRendered, &c.streamTrailingLF)
	}
}

func normalizeAssistantStreamDelta(existing, incoming string) string {
	if existing == "" || incoming == "" {
		return incoming
	}
	if strings.HasPrefix(incoming, existing) {
		return incoming[len(existing):]
	}
	if strings.HasSuffix(existing, incoming) {
		// 与已累积缓冲区尾部逐字相同：同一块的重复投递，不产生新内容。
		return ""
	}
	return incoming
}

func (c *chatInteractionCoordinator) classifyAssistantStreamModeLocked(content string) assistantStreamMode {
	if c == nil {
		return assistantStreamModeUnknown
	}
	if strings.TrimSpace(content) == "" {
		return assistantStreamModeUnknown
	}
	if c.session != nil && c.session.Formatter != nil && c.session.Formatter.IsMarkdown(content) {
		return assistantStreamModeMarkdown
	}
	if looksLikeStreamingMarkdown(content) || looksLikeStreamingMarkdownLead(content) {
		return assistantStreamModeMarkdown
	}
	if !shouldStartTextStreaming(content) {
		return assistantStreamModeUnknown
	}
	return assistantStreamModeText
}

func resolveStreamCompletionSuffix(existing, final string) string {
	if final == "" {
		return ""
	}
	if existing == "" {
		return final
	}
	if strings.HasPrefix(final, existing) {
		return final[len(existing):]
	}
	return ""
}

func (c *chatInteractionCoordinator) EstimateStreamFlushTimeout(content string) time.Duration {
	if c == nil {
		return 500 * time.Millisecond
	}
	// P2-8（docs/plan/aicli-stream-pipeline-performance-audit-and-optimization-plan-20261011.md §4）：
	// 原实现对全文做 []rune 转换只为估算排水时长，而调用方已把结果钳制到
	// [8s, 10s]——精确 rune 数只在很窄的窗口内有意义。按字节估算（CJK 最坏
	// 3 字节/rune）零分配，避免长输出上的 O(n) 拷贝。
	estimatedRunes := len(content) / 3
	if estimatedRunes <= 0 {
		return 500 * time.Millisecond
	}
	delay := c.streamRuneDelay
	if delay <= 0 {
		delay = 500 * time.Microsecond
	}
	estimate := time.Duration(estimatedRunes)*delay + 500*time.Millisecond
	if estimate < 500*time.Millisecond {
		return 500 * time.Millisecond
	}
	if estimate > 10*time.Second {
		return 10 * time.Second
	}
	return estimate
}

func (c *chatInteractionCoordinator) CompleteAssistantResponse(response string) bool {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return false
	}
	c.mu.Lock()
	var activeShadowAction ui.UIAction
	defer func() {
		c.mu.Unlock()
		if activeShadowAction != nil {
			_ = c.postCausalUIAction(activeShadowAction)
		}
	}()
	if !c.streamingActive {
		return false
	}
	if c.unifiedRenderer {
		// assistant.message has already committed the final Scene cell before
		// this callback. Finalize through the actor fence only; legacy stable
		// queues, ActiveStreamController, and ActiveBand must not replay the
		// body into a second visual owner.
		activeShadowAction = c.finalizeActiveCellShadowActionLocked()
		c.resetStreamLocked()
		return true
	}
	finalContent := response
	if strings.TrimSpace(finalContent) == "" {
		finalContent = c.streamBuffer.String()
	}
	if strings.TrimSpace(finalContent) == "" {
		finalContent = c.finalizeActiveAssistantLocked("", c.streamMode == assistantStreamModeMarkdown)
	}
	if strings.TrimSpace(finalContent) == "" {
		activeShadowAction = c.finalizeActiveCellShadowActionLocked()
		c.resetStreamLocked()
		return true
	}
	finalContent = sanitizeInteractiveAsyncTeamLaunchResponse(finalContent)
	if c.streamMode != assistantStreamModeMarkdown && c.classifyAssistantStreamModeLocked(finalContent) == assistantStreamModeMarkdown {
		if c.streamRendered && c.streamRenderedPrefixLen == 0 {
			c.streamRenderedPrefixLen = len(c.streamBuffer.String())
			c.streamEnqueuedPrefixLen = c.streamRenderedPrefixLen
		}
		c.streamMode = assistantStreamModeMarkdown
		c.rebuildPendingStableCommitLocked(true)
	}
	c.reconcilePendingStableCommitLocked(finalContent)
	if consolidated := c.finalizeActiveAssistantLocked(finalContent, c.streamMode == assistantStreamModeMarkdown); consolidated != "" {
		finalContent = consolidated
	}
	activeShadowAction = c.finalizeActiveCellShadowActionLocked()
	if c.streamMode == assistantStreamModeMarkdown ||
		c.streamRenderedPrefixLen > 0 ||
		c.streamPresentationDeferred {
		c.renderFormattedAssistantStreamLocked(finalContent)
		c.resetStreamLocked()
		return true
	}
	if c.shouldLiveStreamOutputLocked() {
		suffix := resolveStreamCompletionSuffix(c.streamBuffer.String(), finalContent)
		if suffix != "" {
			c.writeIndentedStreamingDeltaLocked(suffix, "", "", &c.streamRendered, &c.streamTrailingLF)
			c.streamBuffer.WriteString(suffix)
		}
		if c.streamRendered {
			c.ensureStreamTerminatedLocked()
		}
		c.resetStreamLocked()
		return true
	}
	// Completion without prior streaming still uses the finalized cell policy.
	// This keeps direct completion, RenderAssistant and markdown stream
	// finalization on one DisplayLines projection.
	c.writeFinalAssistantCellLocked(finalContent)
	c.resetStreamLocked()
	return true
}

func (c *chatInteractionCoordinator) CompleteReasoningResponse(block *runtimetypes.ReasoningBlock) bool {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return false
	}
	c.mu.Lock()
	var activeShadowAction ui.UIAction
	defer func() {
		c.mu.Unlock()
		if activeShadowAction != nil {
			_ = c.postCausalUIAction(activeShadowAction)
		}
	}()
	if !c.reasoningActive {
		return false
	}
	if c.unifiedRenderer {
		// assistant.message has already replaced/finalized the Scene reasoning
		// item. The actor fence closes the active projection; resetting local
		// compatibility state must not write the body or divider again.
		activeShadowAction = c.finalizeActiveCellShadowActionLocked()
		c.resetReasoningLocked()
		return true
	}
	finalText := c.reasoningBuffer.String()
	if block != nil {
		if display := block.RawDisplayText(); display != "" {
			finalText = display
		}
	}
	if c.shouldLiveStreamOutputLocked() {
		if c.reasoningMarkdownMode {
			// The scrollback was held back because the content is markdown;
			// render the complete document now, then close the block.
			rendered := chatReasoningRenderContent(finalText, c.session.Formatter, ui.AssistantContentIndent()+"  ")
			if rendered != "" {
				c.writeLineLocked(rendered)
				c.reasoningRendered = true
				c.reasoningTrailingLF = true
			}
		} else {
			suffix := resolveStreamCompletionSuffix(c.reasoningBuffer.String(), finalText)
			if suffix != "" {
				c.writeIndentedStreamingDeltaLocked(suffix, "", ui.AssistantContentIndent()+"  ", &c.reasoningRendered, &c.reasoningTrailingLF)
				c.reasoningBuffer.WriteString(suffix)
			}
		}
		c.finalizeReasoningLocked()
		activeShadowAction = c.activeSourceShadowActionLocked(ui.ActiveStreamSourceSnapshot{})
		return true
	}
	renderBlock := block
	if renderBlock == nil {
		renderBlock = &runtimetypes.ReasoningBlock{
			Summary:        finalText,
			Visibility:     runtimetypes.ReasoningVisibilitySummary,
			Streamable:     true,
			ReplayRequired: false,
		}
	}
	if c.reasoningRendered {
		// Reasoning was already streamed as raw increments while live output
		// was active. If live-stream capability flips off mid-block (surface
		// mounts, writer changes), do NOT re-render the whole document here —
		// that duplicates the streamed text as a second formatted block.
		// Instead append only the not-yet-streamed tail, then close the block.
		suffix := resolveStreamCompletionSuffix(c.reasoningBuffer.String(), finalText)
		if suffix != "" {
			c.writeIndentedStreamingDeltaLocked(suffix, "", ui.AssistantContentIndent()+"  ", &c.reasoningRendered, &c.reasoningTrailingLF)
			c.reasoningBuffer.WriteString(suffix)
		}
		c.finalizeReasoningLocked()
		return true
	}
	rendered := chatReasoningRenderText(renderBlock, c.session.Formatter)
	if rendered != "" {
		// Reasoning supplement is its own block after the assistant body.
		meta := c.nextSupplementMetaLocked()
		c.writeCompleteBlockLocked(ui.FormatAssistantSupplementBlock(rendered), c.gapBeforeBlockLocked(meta), meta)
	}
	c.resetReasoningLocked()
	activeShadowAction = c.activeSourceShadowActionLocked(ui.ActiveStreamSourceSnapshot{})
	return true
}

func (c *chatInteractionCoordinator) FinalizeAssistantDelta() {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return
	}
	c.mu.Lock()
	var activeShadowAction ui.UIAction
	defer func() {
		c.mu.Unlock()
		if activeShadowAction != nil {
			_ = c.postCausalUIAction(activeShadowAction)
		}
	}()
	if !c.streamingActive {
		return
	}
	if c.unifiedRenderer {
		// Session-end and tool-boundary flushes use the same Scene finalization
		// boundary as an assistant.message. A missing/late final snapshot is
		// fail-closed rather than falling back to legacy terminal output.
		activeShadowAction = c.finalizeActiveCellShadowActionLocked()
		c.resetStreamLocked()
		return
	}
	content := c.streamBuffer.String()
	c.reconcilePendingStableCommitLocked(content)
	if consolidated := c.finalizeActiveAssistantLocked(content, c.streamMode == assistantStreamModeMarkdown); consolidated != "" {
		content = consolidated
	}
	activeShadowAction = c.finalizeActiveCellShadowActionLocked()
	if c.streamRenderedPrefixLen > 0 && strings.TrimSpace(content) != "" {
		content = sanitizeInteractiveAsyncTeamLaunchResponse(content)
		c.renderFormattedAssistantStreamLocked(content)
		c.resetStreamLocked()
		return
	}
	if c.streamPresentationDeferred && strings.TrimSpace(content) != "" {
		// No bytes from the provisional plain presentation were committed.
		// Render the complete final source so the formatter, rather than the
		// first delta, decides whether the assistant block gets plain chrome.
		content = sanitizeInteractiveAsyncTeamLaunchResponse(content)
		c.renderFormattedAssistantStreamLocked(content)
		c.resetStreamLocked()
		return
	}
	if c.shouldLiveStreamOutputLocked() {
		if c.streamMode == assistantStreamModeMarkdown {
			content = sanitizeInteractiveAsyncTeamLaunchResponse(content)
			c.renderFormattedAssistantStreamLocked(content)
			c.resetStreamLocked()
			return
		}
		if c.streamRendered {
			c.ensureStreamTerminatedLocked()
			c.markBlockCommittedLocked(c.streamBoundaryMetaLocked())
		}
		c.resetStreamLocked()
		return
	}
	if strings.TrimSpace(content) != "" {
		content = sanitizeInteractiveAsyncTeamLaunchResponse(content)
		c.writeFinalAssistantCellLocked(content)
		c.resetStreamLocked()
		return
	}
	c.resetStreamLocked()
}

func (c *chatInteractionCoordinator) FinalizeReasoningDelta() {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return
	}
	c.mu.Lock()
	var activeShadowAction ui.UIAction
	defer func() {
		c.mu.Unlock()
		if activeShadowAction != nil {
			_ = c.postCausalUIAction(activeShadowAction)
		}
	}()
	if !c.reasoningActive {
		return
	}
	if c.unifiedRenderer {
		// The encoder has already finalized the semantic item. Mirror the
		// assistant path: emit only the active-cell fence and discard local
		// compatibility state, with no legacy terminal replay.
		activeShadowAction = c.finalizeActiveCellShadowActionLocked()
		c.resetReasoningLocked()
		return
	}
	if c.shouldLiveStreamOutputLocked() {
		if c.reasoningMarkdownMode {
			// The scrollback was held back because the content is markdown;
			// render the complete document now, then close the block.
			rendered := chatReasoningRenderContent(c.reasoningBuffer.String(), c.session.Formatter, ui.AssistantContentIndent()+"  ")
			if rendered != "" {
				c.writeLineLocked(rendered)
				c.reasoningRendered = true
				c.reasoningTrailingLF = true
			}
		}
		c.finalizeReasoningLocked()
		activeShadowAction = c.activeSourceShadowActionLocked(ui.ActiveStreamSourceSnapshot{})
		return
	}
	if c.reasoningRendered {
		// Already streamed raw increments (live output flipped off mid-block):
		// close the block without re-rendering the whole document.
		c.finalizeReasoningLocked()
		activeShadowAction = c.activeSourceShadowActionLocked(ui.ActiveStreamSourceSnapshot{})
		return
	}
	renderBlock := &runtimetypes.ReasoningBlock{
		Summary:    c.reasoningBuffer.String(),
		Visibility: runtimetypes.ReasoningVisibilitySummary,
		Streamable: true,
	}
	rendered := chatReasoningRenderText(renderBlock, c.session.Formatter)
	if rendered != "" {
		meta := c.nextSupplementMetaLocked()
		c.writeCompleteBlockLocked(ui.FormatAssistantSupplementBlock(rendered), c.gapBeforeBlockLocked(meta), meta)
	}
	c.resetReasoningLocked()
	activeShadowAction = c.activeSourceShadowActionLocked(ui.ActiveStreamSourceSnapshot{})
}

func (c *chatInteractionCoordinator) RenderAsyncLine(line string) {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput || strings.TrimSpace(line) == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.beginMessageLocked() {
		return
	}
	// Each async/supplement event is an independent retained cell. It receives
	// one block-level separator; multiline content inside the cell stays dense.
	suppCell := newSupplementLineCell(line)
	c.commitHistoryCellLocked(suppCell, c.gapBeforeBlockLocked(cellBoundaryMeta(suppCell)), cellBoundaryMeta(suppCell))
}

// RenderLocalSupplement 提交一个没有 runtime event 对应物的本地补充。
// RenderAsyncLine 保留给已经由 chatRuntimeEventBridge.Encode 映射过的事件
// 和 legacy 兼容调用；两者不能混用，否则同一 timeline event 会产生重复
// Scene cell。该方法只在 coordinator 解锁后发布 Scene snapshot。
func (c *chatInteractionCoordinator) RenderLocalSupplement(line string) {
	c.renderLocalSupplement(line, true)
}

// RenderEphemeralSupplement 与 RenderLocalSupplement 的画面语义完全一致
// （同一个 Scene cell、同一套分隔与快照发布），但不把这条补充写进会话事件
// 日志：恢复摘要 / 退出提示 / 系统(MCP)状态这类瞬时通知只属于当前运行，
// 下一次 resume 不得重放它们（否则历次通知会逐代累积）。
func (c *chatInteractionCoordinator) RenderEphemeralSupplement(line string) {
	c.renderLocalSupplement(line, false)
}

func (c *chatInteractionCoordinator) renderLocalSupplement(line string, persist bool) {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput || strings.TrimSpace(line) == "" {
		return
	}
	c.mu.Lock()
	if !c.beginMessageLocked() {
		c.mu.Unlock()
		return
	}
	bridge := c.session.RuntimeEventBridge
	if bridge != nil {
		if persist {
			bridge.submitSupplement(line)
		} else {
			bridge.submitEphemeralSupplement(line)
		}
	}
	suppCell := newSupplementLineCell(line)
	c.commitHistoryCellLocked(suppCell, c.gapBeforeBlockLocked(cellBoundaryMeta(suppCell)), cellBoundaryMeta(suppCell))
	c.mu.Unlock()
	c.postTranscriptSnapshotFromBridge(bridge)
}

// RenderPriorityPromptTranscript completes the Scene item created by a
// runtime approval/question request while preserving the existing legacy
// retained block. A missing target is deliberately not guessed: the caller
// falls back to RenderLocalSupplement for non-runtime confirmations.
func (c *chatInteractionCoordinator) RenderPriorityPromptTranscript(line string, target chatRuntimePriorityTranscriptTarget) {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput || strings.TrimSpace(line) == "" {
		return
	}
	c.mu.Lock()
	if !c.beginMessageLocked() {
		c.mu.Unlock()
		return
	}
	bridge := c.session.RuntimeEventBridge
	if bridge != nil && target.valid() {
		bridge.submitPriorityTranscript(target.eventType, target.requestKey, line)
	}
	suppCell := newSupplementLineCell(line)
	c.commitHistoryCellLocked(suppCell, c.gapBeforeBlockLocked(cellBoundaryMeta(suppCell)), cellBoundaryMeta(suppCell))
	c.mu.Unlock()
	c.postTranscriptSnapshotFromBridge(bridge)
}

// RenderToolChainEvent routes tool_requested / tool_result through toolChainCell
// (P5.6). Running is viewport-only; Completed/Failed is the one final history
// cell for that tool. Non-tool stages fall back to the supplement path.
// Returns false when the event produces no visible rows (batch_start/end, empty).
func (c *chatInteractionCoordinator) RenderToolChainEvent(event runtimechatcore.ChatEvent) bool {
	return c.renderToolChainEvent(event, true)
}

// RenderReplayedToolChainEvent is the projection-only history path. Persisted
// tool results are already represented by the replayed event log/canonical
// history; injecting them into the live encoder here would create a second
// Scene chain on every Ctrl+T/startup replay.
func (c *chatInteractionCoordinator) RenderReplayedToolChainEvent(event runtimechatcore.ChatEvent) bool {
	return c.renderToolChainEvent(event, false)
}

func (c *chatInteractionCoordinator) renderToolChainEvent(event runtimechatcore.ChatEvent, inject bool) bool {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return false
	}
	bridge := c.session.RuntimeEventBridge
	switch strings.TrimSpace(event.Stage) {
	case "tool_requested":
		// Running stays in viewport (ActiveBand via SetToolAgentStage /
		// activeStream). Do NOT commit to history — only commit on final
		// tool_result so scrollback never contains a Running row.
		// S5: 运行态也走结构化块，Scene 运行 head 与 ActiveBand 文本同源。
		block, ok := compactToolRequestedBlockForEvent(event)
		if !ok {
			return false
		}
		rendered := block.render()
		if strings.TrimSpace(rendered) == "" {
			return false
		}
		// Flush any preceding assistant/reasoning block before the ActiveBand
		// takes over, but do not mutate history spacing: Running is not a
		// committed cell.
		c.mu.Lock()
		if !c.beginMessageLocked() {
			c.mu.Unlock()
			return false
		}
		if inject && bridge != nil {
			// Commit the semantic chain before the complete legacy block is
			// emitted. This keeps the existing Scene text-parity probe from
			// observing a direct tool result one cell behind.
			bridge.submitToolRequestedBlock(event.ToolCallID, event.ToolName, event.Arguments, block)
		}
		c.setToolAgentStageLocked(event.ToolCallID, event.ToolName, rendered)
		c.mu.Unlock()
		if inject && bridge != nil {
			c.postTranscriptSnapshotFromBridge(bridge)
		}
		return true
	case "tool_result":
		// S4: 完成块只装配一次 —— 可见性判定、legacy cell 与结构化注入
		// 共用同一份 head/content 结果。
		block, ok := compactToolCompletedBlockForEvent(event)
		if !ok {
			return false
		}
		rendered := block.render()
		if strings.TrimSpace(rendered) == "" {
			return false
		}
		cell := newToolChainCellFromRenderedEvent(event, rendered)
		c.mu.Lock()
		if !c.beginMessageLocked() {
			c.mu.Unlock()
			return false
		}
		if inject && bridge != nil {
			// See tool_requested above: Scene must lead the legacy completed
			// write so the shadow text probe consumes the same final chain.
			bridge.submitToolResultBlock(
				event.ToolCallID,
				event.ToolName,
				event.Output,
				event.Error,
				event.Success,
				block.head,
				block.content,
				block.ownStructure,
			)
		}
		c.finishToolAgentStageLocked(event.ToolCallID, event.ToolName)
		c.commitHistoryCellLocked(cell, c.gapBeforeBlockLocked(cellBoundaryMeta(cell)), cellBoundaryMeta(cell))
		c.mu.Unlock()
		if inject && bridge != nil {
			c.postTranscriptSnapshotFromBridge(bridge)
		}
		return true
	default:
		// batch_start / batch_end / unknown: keep prior empty-string contract.
		rendered := renderSharedChatToolEvent(event)
		if strings.TrimSpace(rendered) == "" {
			return false
		}
		c.RenderAsyncLine(rendered)
		return true
	}
}

// RenderAsyncDocument writes a typed timeline/info document without routing it
// through the legacy supplement keyword parser. Runtime event bridges should
// prefer this entry whenever the event already owns its semantic kind/status.
func (c *chatInteractionCoordinator) RenderAsyncDocument(doc render.Document) {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return
	}
	if strings.TrimSpace(ui.RenderDocumentPlain(doc)) == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.beginMessageLocked() {
		return
	}
	// Typed timeline/tool/info document routed through the cell model
	// (P4.2/P5.6). Cross-event spacing is applied at this cell boundary.
	docCell := newAsyncDocumentCell(doc)
	c.commitHistoryCellLocked(docCell, c.gapBeforeBlockLocked(cellBoundaryMeta(docCell)), cellBoundaryMeta(docCell))
}

// RenderCommandDocument commits one structured command result as one retained
// cell, preceded by any accepted user messages in the same snapshot.
// It deliberately has no raw-output fallback: after structured dispatch
// matches a command, the interaction coordinator remains the only terminal
// writer for the owned lifecycle.
func (c *chatInteractionCoordinator) RenderCommandDocument(doc render.Document, steeredInputs ...string) bool {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return false
	}
	if strings.TrimSpace(ui.RenderDocumentPlain(doc)) == "" {
		return false
	}
	// Command dispatch can run before a provider/runtime executor has created
	// its bridge. Create the semantic owner here rather than committing only to
	// the compatibility history buffer, otherwise an early unified command
	// would be missing from the AppState snapshot that TerminalSession paints.
	bridge := ensureChatRuntimeEventBridge(c.session)
	doc = c.annotateCommandDocumentOverflow(doc)
	c.mu.Lock()
	if !c.beginMessageLocked() {
		c.mu.Unlock()
		return false
	}
	// These are distinct submissions, not retries of the current prompt.
	// Share the normal user cells without clearing the busy composer's next
	// draft or issuing a new-turn PromptSubmittedAction.
	var submitted []string
	for _, input := range steeredInputs {
		if c.commitUserEchoLocked(input, bridge) {
			submitted = append(submitted, input)
		}
	}
	// 切片 11：命令结果提交前把纯文本投影注入 Scene 数据面（与用户输入
	// 同一模式），使"完整块序列 == Scene cell 序列"对命令块也成立。
	// 切片 12（P4）：/debug、/model 等交互命令输出经 pending 交互标记走
	// Tail 锚定插入（KindUserInteraction），普通命令仍为 KindCommand。
	// 注入只发生在块真正提交后（beginMessageLocked 已通过），nil bridge
	// 时零行为（旁路）。
	if c.session != nil && c.session.RuntimeEventBridge != nil {
		c.session.RuntimeEventBridge.submitCommandResult(ui.RenderDocumentPlain(doc), doc)
	}
	c.commandCellSequence++
	c.lastCommandCellID = fmt.Sprintf("command:%d", c.commandCellSequence)
	cmdCell := newCommandResultCell(c.lastCommandCellID, c.commandCellSequence, doc)
	c.commitHistoryCellLocked(cmdCell, c.gapBeforeBlockLocked(cellBoundaryMeta(cmdCell)), cellBoundaryMeta(cmdCell))
	c.mu.Unlock()
	// submitCommandResult uses the same Scene mapper as runtime events. Keep
	// the AppState mirror outside c.mu so bounded mailbox backpressure cannot
	// form a coordinator/actor lock wait.
	c.postTranscriptSnapshotFromBridge(bridge)
	for _, input := range submitted {
		bridge.publishUserSubmitted(input)
	}
	return true
}

// annotateCommandDocumentOverflow appends a hint block when the command
// document exceeds the surface's visible output region. The hint sits at the
// document tail, which stays on screen after the older rows are handed off to
// native scrollback, so users learn the full output is available by scrolling
// instead of assuming it was dropped by the viewport renderer.
func (c *chatInteractionCoordinator) annotateCommandDocumentOverflow(doc render.Document) render.Document {
	if !chatSessionSurfaceUsable(c.session) {
		return doc
	}
	rows := doc.LineCount()
	visible := c.session.Surface.VisibleOutputRows()
	if rows <= visible {
		return doc
	}
	hint := fmt.Sprintf("输出共 %d 行，超出屏幕可见区；完整内容已滚入终端滚动缓冲区，请向上滚动查看", rows)
	doc.Blocks = append(doc.Blocks, render.Block{
		Lines: []render.Line{{Spans: []render.Span{{Text: hint}}}},
	})
	return doc
}

// finalAssistantCellLocked is the sole display policy constructor for a
// finalized assistant source. The overflow notice belongs to the retained
// cell's derived rows rather than any live or replay output path, so every
// entry point emits the same projection at a given geometry.
func (c *chatInteractionCoordinator) finalAssistantCellLocked(content string) assistantStreamCell {
	markdown := c != nil && c.session != nil && c.session.Formatter != nil && c.session.Formatter.IsMarkdown(content)
	var cell assistantStreamCell
	if markdown {
		formatFn := func(source string, width int) string {
			formatter := c.session.Formatter
			previousWidth := formatter.Width
			if width > 0 {
				formatter.Width = width
			}
			formatted := formatter.Format(source)
			formatter.Width = previousWidth
			return formatted
		}
		cell = newAssistantStreamCellWithFormatter(content, true, formatFn)
	} else {
		cell = newAssistantStreamCell(content, false)
	}
	if c == nil || !chatSessionSurfaceUsable(c.session) || c.finalizingAssistantProjection {
		return cell
	}
	rows := c.assistantBodyDisplayRowsLocked(content, cell)
	visible := c.session.Surface.VisibleOutputRows()
	if rows <= visible {
		return cell
	}
	return cell.withTrailingDisplayLine(fmt.Sprintf("回复共 %d 行，超出屏幕可见区；完整内容已滚入终端滚动缓冲区，请向上滚动查看", rows))
}

// assistantBodyDisplayRowsLocked counts the body under the established
// overflow-policy contract. Markdown documents retain their formatter block
// rows (including structural blank rows); plain output uses source rows. The
// count is intentionally shared by all final paths, while DisplayLines remains
// the sole source of the actual terminal rows.
func (c *chatInteractionCoordinator) assistantBodyDisplayRowsLocked(content string, cell assistantStreamCell) int {
	if c != nil && c.session != nil && c.session.Formatter != nil && cell.markdown {
		return c.session.Formatter.FormatDocument(content).LineCount()
	}
	if content == "" {
		return 0
	}
	return strings.Count(content, "\n") + 1
}

// writeFinalAssistantCellLocked keeps legacy stream finalization on the same
// retained-source projection as RenderAssistant. It remains an adapter until
// Phase 5 moves the complete transaction into AppState/Scene.
func (c *chatInteractionCoordinator) writeFinalAssistantCellLocked(content string) {
	if c == nil || content == "" {
		return
	}
	cell := c.finalAssistantCellLocked(content)
	width := c.currentStreamEmitWidthLocked()
	if !c.surfaceOutputActiveLocked() {
		// Buffered/plain writers historically delegate width to the formatter
		// itself. Supplying the terminal fallback width here would introduce
		// physical wrapping into snapshot-style deltas that have no owned
		// viewport, changing their text identity before any presenter exists.
		width = 0
	}
	c.writeRowsLocked(cell.DisplayLines(width), gapNone, c.streamBoundaryMetaLocked())
}

func (c *chatInteractionCoordinator) finalAssistantOverflowHintLocked(content string) string {
	cell := c.finalAssistantCellLocked(content)
	if cell.trailingDisplayLine != "" {
		return cell.trailingDisplayLine
	}
	// finalizingAssistantProjection 期间 finalAssistantCellLocked 会短路跳过
	// 溢出提示，但 finalize 残差路径必须先于实际渲染计算出 hint，否则 live
	// 与 one-shot RenderAssistant 对同一 source 的投影不对称。这里用同一
	// 判定规则独立重算，保证两条入口的 hint 一致。
	if c == nil || !chatSessionSurfaceUsable(c.session) {
		return ""
	}
	rows := c.assistantBodyDisplayRowsLocked(content, cell)
	visible := c.session.Surface.VisibleOutputRows()
	if rows <= visible {
		return ""
	}
	return fmt.Sprintf("回复共 %d 行，超出屏幕可见区；完整内容已滚入终端滚动缓冲区，请向上滚动查看", rows)
}

// resetTranscriptForNewSession clears the uiActor semantic transcript so a
// freshly created session (/new) does not inherit the previous conversation's
// cells. It posts an empty Scene snapshot through the durable
// ReplaceTranscript path; the follow-up command document then renders as the
// first cell of the new conversation.
//
// It also opens a new history delivery epoch: Scene rebuilds reset cell IDs and
// revisions, but the delivery ledger is keyed by that identity. Without the new
// epoch, the fresh session's first cells collide with the previous session's
// delivered records and are treated as duplicates — the presenter omits
// finalized transcript rows from the viewport, so the /new confirmation and the
// first user prompt would never reach the terminal.
func (c *chatInteractionCoordinator) resetTranscriptForNewSession() {
	actor := c.currentUIActor()
	if actor == nil {
		return
	}
	actor.Post(ui.ReplaceTranscriptAction{
		Snapshot:         &scene.Snapshot{},
		NewDeliveryEpoch: true,
	})
}

func (c *chatInteractionCoordinator) RenderSubmittedUserInput(input string) {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput || strings.TrimSpace(input) == "" {
		return
	}
	// 首条 prompt 是最容易撞上「事件日志重放尚未消费」的入口：能力面异步
	// 就绪前 bridge 已创建但 start() 没有订阅/重放。必须在拿 coordinator 锁
	// 之前完成 bridge 装配（含一次空日志重放），否则 start() 里的 replace
	// snapshot 投递可能回压 UI actor，而 reducer 又需要 c.mu，形成锁等待。
	bridge := ensureChatRuntimeEventBridge(c.session)
	c.mu.Lock()
	submittedDraft := c.promptInputSnapshotState()
	submittedSequence := promptSubmittedSequence(submittedDraft, input)
	if bridge == nil {
		// ensure 失败（会话不可用）时保留原有旁路语义：没有 bridge 就没有
		// Scene 注入，但 legacy history cell 仍然提交。
		bridge = c.session.RuntimeEventBridge
	}
	submitted := c.renderUserEchoLocked(input, true, bridge)
	// The line editor normally emits an empty OnChange snapshot before
	// returning the submitted text, but programmatic/test submit paths do not
	// always do so. Clear a cache that still represents the submitted draft;
	// never clear a genuinely newer next draft that raced the submit.
	normalizedInput := strings.ReplaceAll(input, "\r\n", "\n")
	normalizedInput = strings.ReplaceAll(normalizedInput, "\r", "\n")
	clearedSubmittedDraft, cacheSequence := c.clearPromptInputIfMatches(normalizedInput)
	if clearedSubmittedDraft {
		c.clearPromptInputDispatchThrough(cacheSequence)
	}
	c.mu.Unlock()
	// commitUserInput mutates Scene while the legacy coordinator lock is held.
	// Publish the complete immutable Scene only after unlocking: Post may apply
	// backpressure, and the actor reducer is allowed to take c.mu.
	c.postTranscriptSnapshotFromBridge(bridge)
	if submitted {
		bridge.publishUserSubmitted(input)
	}
	// Unified 模式下 legacy surface.ShowPrompt 已被物理 fence，AppState 的
	// composer 状态只能经 action 更新。提交后立即恢复空提示符：否则渲染帧
	// 仍显示已提交的输入（看起来像"prompt 没发出去"），直到 LLM 响应刷新
	// 才一起出现。ShowPromptAction 只刷新 prompt chrome；显式清空及陈旧
	// snapshot 栅栏由 PromptSubmittedAction 负责。
	if c.UnifiedRendererEnabled() {
		_ = c.postUIAction(ui.ShowPromptAction{Line: formatSessionUserPrompt(c.session)})
		// PromptSubmittedAction 是无条件重绘栅栏（见 ui.PromptSubmittedAction）：
		// 保证用户消息块 + 空 composer 立即出帧，不依赖 history commit ledger
		// 的 pending/recovery 状态，也不等 LLM 首个 chunk。
		// The reducer decides whether the fence may clear the current draft;
		// posting it is still required even when a newer draft won the race,
		// because it is also the unconditional repaint wake-up.
		_ = c.postUIAction(ui.PromptSubmittedAction{
			Sequence:           submittedSequence,
			PreserveNewerDraft: !clearedSubmittedDraft,
		})
	}
}

// RenderReplayedUserInput echoes a user message from already-final history.
// Unlike the live submit path it never restores the composer, so replaying
// history cannot grow the bottom reserve and cannot bill surface scroll
// compensation into the replayed transcript. Replay intent is explicit at the
// call site instead of a coordinator-wide mode flag (P2: pure replay path).
func (c *chatInteractionCoordinator) RenderReplayedUserInput(input string) {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput || strings.TrimSpace(input) == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.renderUserEchoLocked(input, false, nil)
}

// renderUserEchoLocked returns whether to notify Web after posting the Scene.
// Only live submissions check for a retry and restore the composer. Replay
// must not grow the bottom reserve between messages.
func (c *chatInteractionCoordinator) renderUserEchoLocked(input string, live bool, bridge *chatRuntimeEventBridge) bool {
	// User echo must free the composer first. Leaving a surface prompt reserved
	// after the prior turn absorbs its trailing blank into the bottom pane, so
	// the next WriteOutput lands on the last history row and overwrites it
	// (no newline / visual overlap with history).
	wasWaiting := c.waitingActive
	if c.promptVisible {
		c.clearVisiblePromptLocked()
		c.promptVisible = false
		c.promptRenderedOnSurface = false
	}
	if !c.beginMessageLocked() {
		return false
	}
	// 切片 10：用户块提交前把输入注入 Scene 数据面（与事件流同一渲染
	// 模型），使"完整块序列 == Scene cell 序列"对用户块也成立。注入
	// 只发生在块真正提交后（beginMessageLocked 已通过），nil bridge
	// 时零行为（旁路）。
	//
	// 重发同一 prompt（上一轮尚未落任何 assistant/tool 结果）是同一个待完成
	// 回合的重试：canonical 侧 appendChatTurnUserMessage / SessionActor 会按
	// "末条 user 内容相同"去重，只保留一条 user 消息。此时再提交第二个 user
	// cell 会让 Scene 与 canonical 分叉；该多余 cell 在下次 resume 重放时
	// 就是用户看到的第一条 prompt 重复。这里与 canonical 使用同一判据，
	// legacy/unified 两条可见路径都不再追加。
	pendingRetry := live && chatTurnUserPromptIsPendingRetry(c.session, input)
	submitted := !pendingRetry && c.commitUserEchoLocked(input, bridge)
	// StartWaiting may have already armed the turn; restore an empty composer so
	// queued input can continue above the status line. Replay passes
	// live=false: growing the bottom reserve between replayed
	// messages would let the surface bill scroll compensation into the transcript.
	if live && wasWaiting && !c.promptVisible && c.writer == os.Stdout && c.surface != nil {
		if c.surface.ShowPrompt(formatSessionUserPrompt(c.session)) {
			c.promptVisible = true
			c.promptRenderedOnSurface = true
		}
	}
	return submitted
}

// commitUserEchoLocked retains the same source for Scene and legacy reflow.
// History replay passes a nil bridge: it already owns the Scene cells.
func (c *chatInteractionCoordinator) commitUserEchoLocked(input string, bridge *chatRuntimeEventBridge) bool {
	submitted := bridge.commitUserInput(input)
	userCell := newUserMessageCell(input)
	c.commitHistoryCellLocked(userCell, gapNone, cellBoundaryMeta(userCell))
	return submitted
}

func (c *chatInteractionCoordinator) RenderError(err error) {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput || err == nil {
		return
	}
	c.mu.Lock()
	if !c.beginMessageLocked() {
		c.mu.Unlock()
		return
	}
	bridge := c.session.RuntimeEventBridge
	// 切片 11：错误块提交前把错误文本注入 Scene 数据面（KindSystem 终态
	// 块，会话/诊断语义；assistant 流内错误走事件路径，不经此处）。
	if c.session != nil && c.session.RuntimeEventBridge != nil {
		c.session.RuntimeEventBridge.submitError(fmt.Sprintf("操作错误: %v", err))
	}
	errMeta := c.nextErrorMetaLocked()
	c.writeCompleteBlockLocked(
		ui.FormatErrorMessage(fmt.Sprintf("操作错误: %v", err)),
		c.gapBeforeBlockLocked(errMeta),
		errMeta,
	)
	c.mu.Unlock()
	c.postTranscriptSnapshotFromBridge(bridge)
}

// ClearPrompt releases the prompt rows that are currently painted so direct
// output can own the cursor. The composer draft (text + cursor) is kept on
// purpose: turn boundaries, streaming output and async notices all clear the
// prompt, and none of them should discard what the user already typed. Callers
// that really want to drop the draft use DiscardPrompt or ResetPromptState.
func (c *chatInteractionCoordinator) ClearPrompt() {
	c.clearPrompt(false)
}

// DiscardPrompt clears the painted prompt rows and drops the composer draft.
// It is reserved for aborted reads and legacy inline prompts that take over the
// current line, where keeping the draft would resurrect text the user can no
// longer see next to the new prompt.
func (c *chatInteractionCoordinator) DiscardPrompt() {
	c.clearPrompt(true)
}

func (c *chatInteractionCoordinator) clearPrompt(dropDraft bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shutdown {
		return
	}
	if c.promptVisible {
		c.clearVisiblePromptLocked()
	}
	c.promptSeq++
	c.promptVisible = false
	if dropDraft {
		inputCutoff := c.clearPromptInputState(true)
		c.clearPromptInputDispatchThrough(inputCutoff)
		// ClearPromptRows deliberately preserves the actor's editor draft so
		// ordinary output transitions can repaint it. DiscardPrompt needs a
		// second, ordered semantic action to clear that draft in AppState too.
		if c.unifiedRenderer {
			_ = c.postUIAction(ui.DiscardPromptAction{Sequence: inputCutoff})
		}
	}
	c.promptRenderedOnSurface = false
	c.setPromptPasteActive(false)
}

func (c *chatInteractionCoordinator) ResetPromptState() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shutdown {
		return
	}
	surfaceActive := c.promptSurfaceActiveLocked()
	rows := 1
	if surfaceActive {
		rows = c.currentPromptDisplayRowsLocked()
	}
	c.promptSeq++
	inputCutoff := c.clearPromptInputState(true)
	c.clearPromptInputDispatchThrough(inputCutoff)
	if surfaceActive {
		if c.surface.ResetPromptVersioned(formatSessionUserPrompt(c.session), rows, inputCutoff) {
			c.promptVisible = true
			c.promptRenderedOnSurface = true
			return
		}
	}
	// ResetPromptState also invalidates semantic AppState when the prompt is
	// currently hidden (for example after ClearPrompt released its rows). There
	// is no surface transition to carry the action in that case, but delayed
	// editor projections must still observe the reset cutoff.
	if c.unifiedRenderer {
		_ = c.postUIAction(ui.ResetPromptAction{
			Line:     formatSessionUserPrompt(c.session),
			Rows:     rows,
			Sequence: inputCutoff,
		})
	}
	c.promptVisible = false
	c.promptRenderedOnSurface = false
}

func (c *chatInteractionCoordinator) SetPromptInput(input string) {
	c.SetPromptInputSnapshot(ui.LineEditorSnapshot{Text: input, Cursor: len([]rune(input))})
}

func (c *chatInteractionCoordinator) PromptInputSnapshot() ui.LineEditorSnapshot {
	if c == nil {
		return ui.LineEditorSnapshot{}
	}
	draft := c.promptInputSnapshotState()
	return ui.LineEditorSnapshot{
		Text:        draft.text,
		Cursor:      draft.cursor,
		Prompt:      formatSessionUserPrompt(c.session),
		PasteActive: draft.pasteActive,
		Pastes:      draft.pastes,
	}
}

func (c *chatInteractionCoordinator) RenderPromptInputSnapshot(snapshot ui.LineEditorSnapshot) {
	if c == nil {
		return
	}
	// Keep the editor-facing semantic draft current synchronously. The actor
	// action below owns the ordered surface/AppState projection, but the line
	// editor must not wait for that projection before accepting the next rune.
	sequence := c.recordPromptInputSnapshot(snapshot)
	if c.postPromptInputAction(ui.InputEvent{
		Text:        snapshot.Text,
		Cursor:      snapshot.Cursor,
		PasteActive: snapshot.PasteActive,
		Render:      true,
		Sequence:    sequence,
	}) {
		// This is called from the line editor's per-key callback. Do not wait
		// for unrelated runtime work already executing in the actor: doing so
		// freezes keyboard input while the mailbox drains.
		return
	}
	c.renderPromptInputSnapshotNow(snapshot)
}

// renderPromptInputSnapshotNow is the reducer-side prompt projection path.
// The public entry above must be used by input producers so the snapshot and
// physical prompt update share the UI action order.
func (c *chatInteractionCoordinator) renderPromptInputSnapshotNow(snapshot ui.LineEditorSnapshot) {
	c.applyPromptInputSnapshotNow(snapshot, 0, true)
}

func (c *chatInteractionCoordinator) SetPromptInputSnapshot(snapshot ui.LineEditorSnapshot) {
	if c == nil {
		return
	}
	// The coordinator-side draft is a responsive input cache, not a terminal
	// projection. Publish it before enqueueing so PromptInputSnapshot callers
	// never observe an empty/old draft while the actor is busy.
	sequence := c.recordPromptInputSnapshot(snapshot)
	if c.postPromptInputAction(ui.InputEvent{
		Text:        snapshot.Text,
		Cursor:      snapshot.Cursor,
		PasteActive: snapshot.PasteActive,
		Sequence:    sequence,
	}) {
		// Keep the editor responsive under actor backpressure. The editor owns
		// its immediate cursor/text state; the actor asynchronously publishes
		// the retained prompt snapshot for the surface and AppState.
		return
	}
	c.setPromptInputSnapshotNow(snapshot)
}

// setPromptInputSnapshotNow is the reducer-side semantic snapshot update.
// TrackPromptInputState intentionally does not write terminal bytes; a later
// RenderPromptInputSnapshot action owns the physical prompt projection.
func (c *chatInteractionCoordinator) setPromptInputSnapshotNow(snapshot ui.LineEditorSnapshot) {
	c.applyPromptInputSnapshotNow(snapshot, 0, false)
}

func (c *chatInteractionCoordinator) applyPromptInputSnapshotNow(snapshot ui.LineEditorSnapshot, sequence uint64, render bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shutdown {
		return
	}
	input := strings.ReplaceAll(snapshot.Text, "\r\n", "\n")
	input = strings.ReplaceAll(input, "\r", "\n")
	c.promptInputMu.Lock()
	if sequence != 0 && sequence < c.promptInputSeq {
		c.promptInputMu.Unlock()
		return
	}
	// A projection of the same revision carries only visible text. It must
	// not erase the editor's local, unexpanded paste data.
	if sequence == 0 || sequence != c.promptInputSeq || input != c.promptInput {
		c.promptPastes = snapshot.Pastes
	}
	c.promptInput = input
	c.promptCursor = clampPromptCursor(snapshot.Cursor, input)
	c.promptPasteActive = snapshot.PasteActive
	if sequence > c.promptInputSeq {
		c.promptInputSeq = sequence
	}
	c.promptInputMu.Unlock()
	if c.promptVisible && c.promptRenderedOnSurface && c.writer == os.Stdout && c.surface != nil {
		rows := c.currentPromptDisplayRowsLocked()
		cursorRow, cursorCol := c.currentPromptCursorPositionLocked()
		if render {
			c.surface.SetPromptInputStateVersioned(formatSessionUserPrompt(c.session), input, rows, cursorRow, cursorCol, sequence)
		} else {
			c.surface.TrackPromptInputStateVersioned(formatSessionUserPrompt(c.session), input, rows, cursorRow, cursorCol, sequence)
		}
	}
}

// recordPromptInputSnapshot updates only the coordinator's editor-facing
// semantic draft. It deliberately performs no terminal I/O; the actor's
// InputEvent reducer remains the ordered physical projection path.
func (c *chatInteractionCoordinator) recordPromptInputSnapshot(snapshot ui.LineEditorSnapshot) uint64 {
	if c == nil {
		return 0
	}
	input := strings.ReplaceAll(snapshot.Text, "\r\n", "\n")
	input = strings.ReplaceAll(input, "\r", "\n")
	if c.promptInputClosed.Load() {
		return 0
	}
	c.promptInputMu.Lock()
	defer c.promptInputMu.Unlock()
	if c.promptInputClosed.Load() {
		return 0
	}
	c.promptInputSeq++
	c.promptInput = input
	c.promptCursor = clampPromptCursor(snapshot.Cursor, input)
	c.promptPasteActive = snapshot.PasteActive
	c.promptPastes = snapshot.Pastes
	return c.promptInputSeq
}

// clearPromptInputState clears the editor-facing draft and, when invalidate is
// true, prevents an already queued snapshot from resurrecting it. It never
// takes c.mu, so reset/shutdown can invalidate the editor cache without
// extending a terminal/render critical section.
func (c *chatInteractionCoordinator) clearPromptInputState(invalidate bool) uint64 {
	if c == nil {
		return 0
	}
	c.promptInputMu.Lock()
	defer c.promptInputMu.Unlock()
	if invalidate {
		c.promptInputSeq++
	}
	c.promptInput = ""
	c.promptCursor = 0
	c.promptPasteActive = false
	c.promptPastes = nil
	return c.promptInputSeq
}

// clearPromptInputIfMatches atomically clears the submitted editor snapshot
// only when no different draft has raced the submit. The prompt cache is
// intentionally independent from c.mu, so a compare-then-clear split would
// otherwise erase a keystroke arriving while terminal/history work is locked.
func (c *chatInteractionCoordinator) clearPromptInputIfMatches(input string) (bool, uint64) {
	if c == nil {
		return false, 0
	}
	c.promptInputMu.Lock()
	defer c.promptInputMu.Unlock()
	if c.promptInput != "" && c.promptInput != input {
		return false, c.promptInputSeq
	}
	// Advance the local revision even when the editor already emitted its
	// empty snapshot. A submitted InputEvent may still be queued in the actor;
	// leaving the revision unchanged would let that stale action repopulate the
	// coordinator cache after this compare-and-clear.
	c.promptInputSeq++
	c.promptInput = ""
	c.promptCursor = 0
	c.promptPasteActive = false
	c.promptPastes = nil
	return true, c.promptInputSeq
}

type chatPromptInputState struct {
	text        string
	cursor      int
	pasteActive bool
	pastes      *ui.DraftPastes
	sequence    uint64
}

func promptSubmittedSequence(draft chatPromptInputState, submittedInput string) uint64 {
	sequence := draft.sequence
	normalizedSubmittedInput := strings.ReplaceAll(submittedInput, "\r\n", "\n")
	normalizedSubmittedInput = strings.ReplaceAll(normalizedSubmittedInput, "\r", "\n")
	if draft.text != "" && draft.text != normalizedSubmittedInput && sequence > 0 {
		// The responsive editor cache has already advanced to a different,
		// non-empty next draft. Its immediately preceding revision is a safe
		// upper bound for the submitted input; never label the next draft itself
		// as consumed by this submit barrier.
		sequence--
	}
	return sequence
}

func (c *chatInteractionCoordinator) promptInputSnapshotState() chatPromptInputState {
	if c == nil {
		return chatPromptInputState{}
	}
	c.promptInputMu.RLock()
	defer c.promptInputMu.RUnlock()
	return chatPromptInputState{
		text:        c.promptInput,
		cursor:      c.promptCursor,
		pasteActive: c.promptPasteActive,
		pastes:      c.promptPastes,
		sequence:    c.promptInputSeq,
	}
}

func (c *chatInteractionCoordinator) setPromptPasteActive(active bool) {
	if c == nil {
		return
	}
	c.promptInputMu.Lock()
	c.promptPasteActive = active
	c.promptInputMu.Unlock()
}

func (c *chatInteractionCoordinator) IsPromptPasteActive() bool {
	if c == nil {
		return false
	}
	return c.promptInputSnapshotState().pasteActive
}

func (c *chatInteractionCoordinator) RestorePromptCursor(rowOffset, col int) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.restorePromptCursorLocked(rowOffset, col)
}

func (c *chatInteractionCoordinator) PromptCursorPrefix(rowOffset, col int) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unifiedRenderer && c.primaryPresenter != nil {
		// InputEvent is already queued by the composer hook. The presenter will
		// render its cursor in the next frame; exposing a legacy prefix here
		// would let a fallback editor path submit unsynchronized bytes.
		return ""
	}
	if !c.promptSurfaceActiveLocked() {
		return ""
	}
	prefix, ok := c.surface.PromptCursorPrefix(rowOffset, col)
	if !ok {
		return ""
	}
	return prefix
}

func (c *chatInteractionCoordinator) WritePromptEditorText(writer io.Writer, rowOffset, col int, text string) bool {
	if c == nil || writer == nil || text == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unifiedRenderer && c.primaryPresenter != nil {
		// Claim the editor write without touching the terminal. Returning false
		// would make InputBox fall back to a raw writer beside TerminalSession.
		return true
	}
	if !c.promptSurfaceActiveLocked() {
		return false
	}
	return c.surface.WritePromptEditorText(writer, rowOffset, col, text)
}

// refreshTerminalWriterSnapshotLocked republishes the unified writer binding
// for lock-free readers. Callers must hold c.mu and invoke it after changing
// unifiedRenderer or terminalSession.
func (c *chatInteractionCoordinator) refreshTerminalWriterSnapshotLocked() {
	if c == nil {
		return
	}
	c.terminalWriterSnapshot.Store(&chatTerminalWriterState{
		unified: c.unifiedRenderer,
		session: c.terminalSession,
	})
}

// terminalWriterSnapshotLoad returns the lock-free snapshot of the unified
// writer binding. It never takes c.mu: the control-sequence write path runs
// under the shared terminal write lock (renderengine.WriteTerminalText), where
// acquiring c.mu would invert the paint-path lock order
// (c.mu -> surface.mu -> terminalWriteMu) and deadlock the session.
func (c *chatInteractionCoordinator) terminalWriterSnapshotLoad() (bool, *ui.TerminalSession) {
	if c == nil {
		return false, nil
	}
	snapshot := c.terminalWriterSnapshot.Load()
	if snapshot == nil {
		return false, nil
	}
	return snapshot.unified, snapshot.session
}

// WritePromptEditorControl routes editor-owned terminal mode sequences
// (bracketed paste / focus change / cursor visibility) through the unified
// terminal session when it is the primary writer. It returns false when no
// unified session exists, so the editor keeps its raw legacy fallback; when it
// returns true the bytes were serialized with frame transactions by
// TerminalSession.WritePromptEditorControl.
func (c *chatInteractionCoordinator) WritePromptEditorControl(sequence string) bool {
	if c == nil || sequence == "" {
		return false
	}
	unified, session := c.terminalWriterSnapshotLoad()
	if !unified || session == nil {
		return false
	}
	return session.WritePromptEditorControl(sequence) == nil
}

// ClaimSecretPromptOutput reports whether the unified presenter owns the prompt
// row, in which case the secret prompt reader must not emit raw stdout bytes
// (its label is pre-rendered through showRuntimeComposerPrompt and the trailing
// newline is covered by the presenter's row repaint). It never writes anything;
// returning false keeps the raw fallback for non-unified callers.
func (c *chatInteractionCoordinator) ClaimSecretPromptOutput() bool {
	if c == nil {
		return false
	}
	unified, session := c.terminalWriterSnapshotLoad()
	return unified && session != nil
}

// WriteTerminalTitle routes one OSC terminal-title sequence through the
// unified terminal session when it is the primary writer. It returns false
// when no unified session exists so the caller keeps its raw legacy fallback.
func (c *chatInteractionCoordinator) WriteTerminalTitle(sequence string) bool {
	if c == nil || sequence == "" {
		return false
	}
	unified, session := c.terminalWriterSnapshotLoad()
	if !unified || session == nil {
		return false
	}
	return session.WriteTerminalTitle(sequence) == nil
}

// WriteTerminalBell routes the terminal bell through the unified terminal
// session when it is the primary writer; false = raw legacy fallback.
func (c *chatInteractionCoordinator) WriteTerminalBell(sequence string) bool {
	if c == nil || sequence == "" {
		return false
	}
	unified, session := c.terminalWriterSnapshotLoad()
	if !unified || session == nil {
		return false
	}
	return session.WriteTerminalBell(sequence) == nil
}

// UnifiedRendererActive reports whether the unified renderer owns the physical
// writer. Control-sequence adapters use this to fail closed on submit failure
// instead of falling back to a raw os.Std* write that would interleave with the
// session writer (gap G2/A1-3).
func (c *chatInteractionCoordinator) UnifiedRendererActive() bool {
	if c == nil {
		return false
	}
	unified, _ := c.terminalWriterSnapshotLoad()
	return unified
}

func (c *chatInteractionCoordinator) DebugSummary() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	draft := c.promptInputSnapshotState()
	parts := []string{
		fmt.Sprintf("prompt_visible=%t", c.promptVisible),
		fmt.Sprintf("prompt_paste_active=%t", draft.pasteActive),
		fmt.Sprintf("thinking_active=%t", c.thinkingActive),
		fmt.Sprintf("streaming_active=%t", c.streamingActive),
		fmt.Sprintf("reasoning_active=%t", c.reasoningActive),
		fmt.Sprintf("gap_prewritten=%t", c.gapPreWritten),
		fmt.Sprintf("shutdown=%t", c.shutdown),
		fmt.Sprintf("stream_stable_queued=%d", len(c.stableCommitQueue)),
		fmt.Sprintf("stream_prefix_enqueued=%d", c.streamEnqueuedPrefixLen),
		fmt.Sprintf("stream_prefix_emitted=%d", c.streamRenderedPrefixLen),
	}
	if c.streamingActive && c.transcript != nil {
		parts = append(parts, c.transcript.debugParts()...)
	} else {
		parts = append(parts,
			fmt.Sprintf("stream_transcript_blocks=%d", c.streamLastTranscriptBlocks),
			fmt.Sprintf("stream_transcript_bytes=%d", c.streamLastTranscriptBytes),
			fmt.Sprintf("stream_final_divergence=%s", divergenceToken(c.streamLastFinalDivergence)),
		)
	}
	return strings.Join(parts, " ")
}

// chatRunKind 区分驱动 composer 状态机的 run 归属：前台 run（用户发送、
// goal 继续）由 sendMessage 的 StartWaiting/CompleteWaiting 协议驱动并发布
// "Worked for" 完成摘要；内部 run（supervision auto-wake）直接经
// ActorRegistry 提交，由 bridge 的 BeginRun/EndRun 生命周期驱动；只有 actor
// 确认逻辑 turn 成功 finalized 才发布完成摘要，parked/canceled 不能冒充完成。
type chatRunKind int

const (
	chatRunKindForeground chatRunKind = iota
	chatRunKindInternal
)

func (c *chatInteractionCoordinator) ResetRunState() {
	c.ResetRunStateKind(chatRunKindForeground)
}

// ResetRunStateKind 重置 composer 的 run 级状态。内部轮次额外做两件事：
// 推进 internalRunSeq（使前台迟到/已过期的 CompleteWaiting 无法再冻结完成
// 摘要）并丢弃上一轮冻结的完成摘要——内部轮次开始即拥有状态行，绝不能让它
// 继承 "Worked for …"。
func (c *chatInteractionCoordinator) ResetRunStateKind(kind chatRunKind) uint64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shutdown {
		return 0
	}
	c.runStatusSeq++
	if kind == chatRunKindInternal {
		c.internalRunSeq++
		c.dynamicStatusCompletedElapsed = 0
		c.dynamicStatusCompleted = false
		c.dynamicStatusCompletedAt = time.Time{}
	}
	c.resetBlockBoundaryLocked()
	c.agentStage = chatAgentStageIdle
	c.agentStageDetail = ""
	c.activeTools = nil
	c.activeToolSequence = 0
	if c.activeStream != nil && c.activeStream.IsToolActive() {
		c.stopActiveStreamFrameLocked()
		c.activeStream.Cancel()
		c.clearActiveBandLocked()
	}
	c.inputModeBase = chatInputModeChat
	c.inputLease = nil
	c.inputMode = chatInputModeChat
	c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
	return c.runStatusSeq
}

// Shutdown 停止所有后续 prompt 重绘和状态栏更新，供最终退出使用。
func (c *chatInteractionCoordinator) Shutdown() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.shutdown {
		c.mu.Unlock()
		return
	}
	c.shutdownPublished.Store(true)
	c.shutdown = true
	c.stopGeometryWatcher()
	// 先摘掉诊断出口：收尾阶段终端所有权正在释放，后续诊断回退 stderr。
	unregisterChatDiagnosticSink(c)
	// primaryTerminalGeometry is intentionally lock-free because it runs from
	// the actor's effect path. Publish shutdown before draining the actor so a
	// concurrent probe cannot acquire a stale compatibility surface.
	c.uiSurface.Store(nil)
	c.promptInputClosed.Store(true)
	c.promptSeq++
	c.clearPromptInputDispatchThrough(c.clearPromptInputState(true))
	c.promptEditorStatusDispatchMu.Lock()
	c.promptEditorStatusDispatchPending = nil
	c.promptEditorStatusDispatchMu.Unlock()
	c.promptVisible = false
	c.promptRenderedOnSurface = false
	c.waitingActive = false
	c.agentStage = chatAgentStageIdle
	c.agentStageDetail = ""
	c.activeTools = nil
	c.inputModeBase = chatInputModeChat
	c.inputLease = nil
	c.inputMode = chatInputModeChat
	c.thinkingActive = false
	c.streamingActive = false
	c.reasoningActive = false
	c.resetBlockBoundaryLocked()
	c.stopActiveStreamFrameLocked()
	c.stopActiveStableCommitLocked()
	c.stopDynamicStatusTickLocked()
	c.mu.Unlock()
	// 停止锁外 web 动态状态发布通道（懒创建，可能从未启动/已由 shutdown
	// 标志保证只关闭一次）。队列中未发布帧在收尾阶段丢弃。
	if c.webStatusLaneStop != nil {
		close(c.webStatusLaneStop)
	}
	if c.gatewayStatusLaneStop != nil {
		close(c.gatewayStatusLaneStop)
	}
	// Stop the presenter before closing the actor. closeUIActor first detaches
	// the effect consumer, then drains its worker, so no callback can emit after
	// the primary terminal authority has been released. It must run outside
	// c.mu because an in-flight reducer may still need that mutex to return.
	c.closeUIActor()
	c.mu.Lock()
	if c.renderEngine != nil {
		c.renderEngine.Shutdown()
	} else if c.framePump != nil {
		c.framePump.Shutdown()
	}
	c.dynamicStatusStarted = time.Time{}
	c.dynamicStatusCompletedElapsed = 0
	c.dynamicStatusCompleted = false
	c.dynamicStatusCompletedAt = time.Time{}
	if c.activeStream != nil {
		c.activeStream.Cancel()
	}
	c.surface = nil
	c.geometrySync = nil
	c.popupPort.Store(nil)
	c.promptEditorPort.Store(nil)
	c.activeBandViewportPort.Store(nil)
	c.terminalSession = nil
	c.terminalExecutor = nil
	c.refreshTerminalWriterSnapshotLocked()
	gw := c.renderGateway
	c.renderGateway = nil
	c.mu.Unlock()
	if gw != nil {
		// Phase 6 收口：关闭 gateway（primary PhysicalSink bounded close）。
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = gw.Close(ctx)
	}
}

func (c *chatInteractionCoordinator) beginMessageLocked() bool {
	if c == nil || c.shutdown {
		return false
	}
	c.promptSeq++
	if c.thinkingActive {
		c.clearThinkingLocked()
		c.thinkingActive = false
	}
	if c.reasoningActive {
		c.flushReasoningLocked()
		c.resetReasoningLocked()
	}
	if c.streamingActive {
		c.flushStreamLocked()
		c.resetStreamLocked()
	}
	if c.unifiedRenderer {
		// Scene/AppState owns the transcript transition once TerminalSession is
		// primary. Do not enter FixedBottomSurface's legacy output lifecycle:
		// even a physically fenced BeginOutput would retain a second reserve
		// bookkeeping owner beside the semantic transaction.
		return true
	}
	if c.promptSurfaceActiveLocked() {
		return true
	}
	if c.promptVisible {
		c.clearVisiblePromptLocked()
		c.promptVisible = false
	}
	if c.surface != nil {
		c.surface.BeginOutput()
	}
	return true
}

func (c *chatInteractionCoordinator) promptSurfaceActiveLocked() bool {
	return c != nil && c.promptVisible && c.promptRenderedOnSurface && c.surfaceOutputActiveLocked()
}

func (c *chatInteractionCoordinator) surfaceOutputActiveLocked() bool {
	return c != nil && c.surface != nil && c.surface.Enabled()
}

func (c *chatInteractionCoordinator) restorePromptCursorLocked(rowOffset, col int) {
	if !c.promptSurfaceActiveLocked() {
		return
	}
	c.surface.MoveToPromptCursor(rowOffset, col)
}

func (c *chatInteractionCoordinator) restoreCurrentPromptCursorLocked() {
	if !c.promptSurfaceActiveLocked() {
		return
	}
	row, col := c.currentPromptCursorPositionLocked()
	c.surface.MoveToPromptCursor(row, col)
}

func (c *chatInteractionCoordinator) setCurrentPromptCursorLocked() {
	if !c.promptSurfaceActiveLocked() {
		return
	}
	row, col := c.currentPromptCursorPositionLocked()
	c.surface.SetPromptCursor(row, col)
}

func (c *chatInteractionCoordinator) currentPromptCursorPositionLocked() (int, int) {
	termWidth := ui.GetTerminalWidth()
	if termWidth <= 0 {
		termWidth = 80
	}
	draft := c.promptInputSnapshotState()
	return interactivePromptCursorPosition(promptDisplayText(c.session), draft.text, draft.cursor, termWidth)
}

func (c *chatInteractionCoordinator) clearThinkingLocked() {
}

// clearActiveRunStateOnInterrupt clears every transient activity flag under one
// coordinator lock. The Stopping agent stage is intentionally preserved until
// actor/lease cleanup completes; once that stage is cleared, the derived
// surface state can therefore transition directly to Ready.
func (c *chatInteractionCoordinator) clearActiveRunStateOnInterrupt() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.shutdown {
		c.mu.Unlock()
		return
	}
	c.thinkingActive = false
	if c.reasoningActive {
		c.flushReasoningLocked()
		c.resetReasoningLocked()
	}
	if c.streamingActive {
		c.flushStreamLocked()
		c.resetStreamLocked()
	}
	c.waitingActive = false
	c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
	c.mu.Unlock()
}

// flushStreamLocked outputs any buffered streaming content before the stream
// is interrupted by another message (e.g. thinking, async line, new response).
// This prevents text from being silently swallowed when a ReAct loop's
// intermediate assistant deltas are never finalized via FinalizeAssistantDelta.
func (c *chatInteractionCoordinator) flushStreamLocked() {
	if c != nil && c.unifiedRenderer {
		// The semantic Scene cell remains the recoverable source until its
		// runtime finalization arrives. Never flush it through the legacy
		// stream writer merely because another coordinator transition begins.
		return
	}
	c.reconcilePendingStableCommitLocked(c.streamBuffer.String())
	if c.shouldLiveStreamOutputLocked() {
		if c.streamMode == assistantStreamModeMarkdown {
			content := c.streamBuffer.String()
			if strings.TrimSpace(content) == "" {
				c.ensureStreamTerminatedLocked()
				return
			}
			content = sanitizeInteractiveAsyncTeamLaunchResponse(content)
			c.renderFormattedAssistantStreamLocked(content)
			return
		}
		c.renderBufferedAssistantStreamLocked()
		if c.streamRendered {
			c.ensureStreamTerminatedLocked()
		}
		return
	}
	content := c.streamBuffer.String()
	if strings.TrimSpace(content) == "" {
		c.ensureStreamTerminatedLocked()
		return
	}
	content = sanitizeInteractiveAsyncTeamLaunchResponse(content)
	if c.streamRenderedPrefixLen > 0 {
		c.renderFormattedAssistantStreamLocked(content)
		return
	}
	c.writeFinalAssistantCellLocked(content)
}

func (c *chatInteractionCoordinator) flushReasoningLocked() {
	if !c.reasoningActive {
		return
	}
	if c.shouldLiveStreamOutputLocked() {
		if c.reasoningMarkdownMode {
			// The scrollback was held back because the content is markdown;
			// render the complete document now, then close the block.
			rendered := chatReasoningRenderContent(c.reasoningBuffer.String(), c.session.Formatter, ui.AssistantContentIndent()+"  ")
			if rendered != "" {
				c.writeLineLocked(rendered)
				c.reasoningRendered = true
				c.reasoningTrailingLF = true
			}
		}
		c.finalizeReasoningLocked()
		return
	}
	if c.reasoningRendered {
		// Already streamed raw increments (live output flipped off mid-block):
		// close the block without re-rendering the whole document.
		c.finalizeReasoningLocked()
		return
	}
	renderBlock := &runtimetypes.ReasoningBlock{
		Summary:    c.reasoningBuffer.String(),
		Visibility: runtimetypes.ReasoningVisibilitySummary,
		Streamable: true,
	}
	rendered := chatReasoningRenderText(renderBlock, c.session.Formatter)
	if rendered != "" {
		c.writeLineLocked(ui.FormatAssistantSupplementBlock(rendered))
	}
}

func (c *chatInteractionCoordinator) clearVisiblePromptLocked() {
	if c == nil {
		return
	}
	promptText := promptDisplayText(c.session)
	draft := c.promptInputSnapshotState()
	promptLine := promptText + draft.text
	if c.shouldAdvanceAfterPromptLocked() {
		c.writeTextLocked("\r\n")
		c.promptRenderedOnSurface = false
		return
	}
	termWidth := ui.GetTerminalWidth()
	if termWidth <= 0 {
		termWidth = 80
	}
	rows := interactivePromptDisplayRows(promptLine, termWidth)
	if c.writer == os.Stdout && c.surface != nil && c.surface.ClearPromptRows(rows) {
		c.promptRenderedOnSurface = false
		return
	}
	// 先从当前编辑光标所在行回到输入起始行，再逐行清理
	// prompt/input 曾占用的区域。
	var builder strings.Builder
	if cursorRow := interactivePromptCursorRow(promptText, draft.text, draft.cursor, termWidth); cursorRow > 0 {
		fmt.Fprintf(&builder, "\x1b[%dA", cursorRow)
	}
	builder.WriteString(clearPromptDisplayRowsSequence(rows))
	c.writeTextLocked(builder.String())
	c.promptRenderedOnSurface = false
}

func (c *chatInteractionCoordinator) currentPromptDisplayRowsLocked() int {
	if c == nil {
		return 1
	}
	termWidth := ui.GetTerminalWidth()
	if termWidth <= 0 {
		termWidth = 80
	}
	draft := c.promptInputSnapshotState()
	return interactivePromptDisplayRows(promptDisplayText(c.session)+draft.text, termWidth)
}

func clearPromptDisplayRowsSequence(rows int) string {
	if rows < 1 {
		rows = 1
	}
	var builder strings.Builder
	builder.WriteString("\r")
	for i := 0; i < rows; i++ {
		builder.WriteString("\x1b[K")
		if i < rows-1 {
			builder.WriteString("\x1b[1B\r")
		}
	}
	if rows > 1 {
		fmt.Fprintf(&builder, "\x1b[%dA\r", rows-1)
	}
	return builder.String()
}

func interactivePromptDisplayRows(text string, termWidth int) int {
	if termWidth <= 0 {
		termWidth = 80
	}
	row, col := 0, 0
	for _, r := range text {
		switch r {
		case '\r', '\n':
			row++
			col = 0
			continue
		}
		width := ui.DisplayWidth(string(r))
		if width <= 0 {
			continue
		}
		row, col = advanceInteractivePromptPosition(row, col, width, termWidth)
	}
	return row + 1
}

func interactivePromptCursorRow(promptText, input string, cursor int, termWidth int) int {
	row, _ := interactivePromptCursorPosition(promptText, input, cursor, termWidth)
	return row
}

func interactivePromptCursorPosition(promptText, input string, cursor int, termWidth int) (int, int) {
	if termWidth <= 0 {
		termWidth = 80
	}
	if cursor < 0 {
		cursor = 0
	}
	runes := []rune(input)
	if cursor > len(runes) {
		cursor = len(runes)
	}
	row, col := 0, 0
	for _, r := range promptText + string(runes[:cursor]) {
		switch r {
		case '\r', '\n':
			row++
			col = 0
			continue
		}
		width := ui.DisplayWidth(string(r))
		if width <= 0 {
			continue
		}
		row, col = advanceInteractivePromptPosition(row, col, width, termWidth)
	}
	return row, col
}

func advanceInteractivePromptPosition(row, col, runeWidth, termWidth int) (int, int) {
	if runeWidth <= 0 {
		return row, col
	}
	if termWidth <= 0 {
		termWidth = 80
	}
	if col > 0 && col+runeWidth > termWidth {
		row++
		col = 0
	}
	col += runeWidth
	if col >= termWidth {
		row += col / termWidth
		col %= termWidth
	}
	return row, col
}

func clampPromptCursor(cursor int, input string) int {
	if cursor < 0 {
		return 0
	}
	runeCount := len([]rune(input))
	if cursor > runeCount {
		return runeCount
	}
	return cursor
}

func (c *chatInteractionCoordinator) finalizeReasoningLocked() {
	if !c.reasoningActive {
		return
	}
	// If an assistant stream was accumulated while reasoning was open, its
	// first chunks may still look like plain prose even though a later chunk
	// (or the authoritative final snapshot) reveals Markdown. Do not commit
	// that provisional plain presentation to irreversible scrollback: the
	// already-emitted plain layout cannot be replaced on a non-rewritable writer
	// after the stream upgrades to Markdown.
	if c.streamingActive &&
		!c.streamRendered &&
		c.streamMode != assistantStreamModeMarkdown &&
		c.session != nil &&
		c.session.Formatter != nil {
		c.streamPresentationDeferred = true
	}
	// Close an open reasoning mid-line the same way closeOpenRowLocked does for
	// the assistant stream — never invent a cross-block gap here.
	if c.reasoningRendered && !c.reasoningTrailingLF {
		c.writeLineLocked("")
		c.reasoningTrailingLF = true
	}
	c.writeLineLocked(ui.FormatAssistantSupplementBlock(chatToolDivider("end reasoning")))
	c.markBlockCommittedLocked(c.nextSupplementMetaLocked())
	c.resetReasoningLocked()
	c.renderBufferedAssistantStreamLocked()
}

func (c *chatInteractionCoordinator) renderBufferedAssistantStreamLocked() {
	if !c.shouldLiveStreamOutputLocked() || !c.streamingActive || c.streamRendered {
		return
	}
	if c.streamPresentationDeferred {
		// The complete assistant snapshot will choose the final plain/Markdown
		// presentation. Rendering this provisional buffer now would make a later
		// Markdown upgrade retain the wrong plain layout permanently.
		return
	}
	content := c.streamBuffer.String()
	if strings.TrimSpace(content) == "" {
		// 纯空白缓冲（reasoning-only turn 的占位 delta）没有可见内容：
		// 不写出 "• " 幽灵行，等待后续真实文本或干净地结束。
		return
	}
	if c.streamMode == assistantStreamModeMarkdown {
		return
	}
	c.writeIndentedStreamingDeltaLocked(content, "", "", &c.streamRendered, &c.streamTrailingLF)
	// 流式增量已提供块间视觉分隔（增量行本身或随后的终止空行）：下一个
	// 完整块（如打断插入的 tool_result）不再重复写 gap——旧
	// completeBlockOutput=false 打断补偿语义的显式化。正常 finalize 的
	// markBlockCommittedLocked 会清除本标记，恢复规则表决策。
	c.gapPreWritten = true
}

func (c *chatInteractionCoordinator) renderFormattedAssistantStreamLocked(content string) {
	if c == nil {
		return
	}
	// Finalization crosses from transient projection to permanent history. The
	// release must be ordered before the history write and fence queued stale
	// band paints, otherwise a delayed actor action can restore the old band
	// against the completed cell's geometry.
	if c.surface != nil {
		c.surface.ReleaseActiveBandForFinalizedOutput()
	}
	if c.streamRendered && c.streamRenderedPrefixLen > 0 {
		c.finalizingAssistantProjection = true
		defer func() { c.finalizingAssistantProjection = false }()
		c.writeResidualFormattedAssistantStreamLocked(content)
		return
	}

	// First full paint of the assistant body. Reuse the finalized retained cell
	// so the source, markdown formatter, width reflow, and overflow tail match
	// one-shot RenderAssistant exactly.
	c.writeFinalAssistantCellLocked(content)
}

// writeResidualFormattedAssistantStreamLocked paints the still-unemitted tail
// after stable commits. Markdown residuals must use the same full-prefix
// Format differential as mid-stream stable chunks: Format(suffix-only) drops
// inter-block spacers (layout never pads before the first block), and Trim of
// both sides previously erased the blank that history replay keeps.
func (c *chatInteractionCoordinator) writeResidualFormattedAssistantStreamLocked(content string) {
	if c == nil {
		return
	}
	hint := c.finalAssistantOverflowHintLocked(content)
	emitted := c.streamRenderedPrefixLen
	if emitted <= 0 {
		formatted := content
		if c.session != nil && c.session.Formatter != nil {
			formatted = c.session.Formatter.Format(content)
		}
		if hint != "" {
			if formatted != "" && !strings.HasSuffix(formatted, "\n") {
				formatted += "\n"
			}
			formatted += hint
		}
		c.writeCompleteBlockLocked(ui.FormatAssistantRendered(formatted), gapNone, c.streamBoundaryMetaLocked())
		return
	}

	suffix := c.unrenderedAssistantStreamSuffixLocked(content)
	if strings.TrimSpace(suffix) == "" {
		c.ensureStreamTerminatedLocked()
		if hint != "" {
			c.writeLineLocked(ui.FormatAssistantRendered(hint))
		}
		c.markBlockCommittedLocked(c.streamBoundaryMetaLocked())
		return
	}

	// Absolute prefix Format reads streamBuffer. Final snapshots (and
	// CompleteAssistantResponse replacements) may differ from the delta buffer,
	// so align the buffer with the authoritative body before diffing.
	if c.streamBuffer.String() != content {
		c.streamBuffer.Reset()
		c.streamBuffer.WriteString(content)
	}
	c.ensureAssistantTranscriptLocked()
	if c.transcript != nil {
		c.transcript.Source = content
	}

	useMarkdownDiff := c.streamMode == assistantStreamModeMarkdown
	if !useMarkdownDiff && c.session != nil && c.session.Formatter != nil {
		useMarkdownDiff = c.session.Formatter.IsMarkdown(content)
	}

	var chunk renderedAssistantChunk
	if useMarkdownDiff && c.session != nil && c.session.Formatter != nil {
		// Same row-delta contract as mid-stream stable commits. No leading-\\n
		// strip: blank ownership lives in "" rows from Format spacing.
		chunk = renderedAssistantChunk{lines: c.markdownRowsDeltaLocked(emitted, len(content), suffix)}
	} else {
		inlineContinuation := !c.streamTrailingLF && !strings.HasPrefix(suffix, "\n") && !strings.Contains(suffix, "\n")
		if inlineContinuation {
			// Close the open row with the residual text as a single line.
			c.writeLineLocked(stripAssistantContinuationIndent(ui.FormatAssistantRendered(suffix)))
			if hint != "" {
				c.writeLineLocked(ui.FormatAssistantRendered(hint))
			}
			c.streamTrailingLF = true
			c.streamRendered = true
			c.streamRenderedPrefixLen = len(content)
			c.markBlockCommittedLocked(c.streamBoundaryMetaLocked())
			return
		}
		c.ensureStreamTerminatedLocked()
		chunk = buildRenderedAssistantChunk(suffix)
	}

	if chunk.empty() {
		c.ensureStreamTerminatedLocked()
		if hint != "" {
			c.writeLineLocked(ui.FormatAssistantRendered(hint))
		}
		c.streamRenderedPrefixLen = len(content)
		c.markBlockCommittedLocked(c.streamBoundaryMetaLocked())
		return
	}
	if hint != "" {
		// The hint must land after every residual row so it stays in the
		// visible region after older rows are handed off to scrollback.
		chunk.lines = append(chunk.lines, hint)
	}
	// Live plain/markdown may leave an open mid-row ("This is "). writeRowsLocked
	// always closeOpenRow first, which would force "This is \nbold\n". Continue the
	// open row with the first residual row, then emit any remaining rows atomically.
	if !c.streamTrailingLF {
		first := stripAssistantContinuationIndent(chunk.lines[0])
		rest := chunk.lines[1:]
		c.writeTextLocked(first)
		c.writeTextLocked("\n")
		c.streamTrailingLF = true
		if len(rest) > 0 {
			c.writeRowsLocked(rest, gapNone, c.streamBoundaryMetaLocked())
		}
	} else {
		// Multi-line residuals (tables, lists, code fences): one atomic WriteOutput
		// so layout/scroll cannot interleave between rows the way history's
		// one-shot RenderAssistant never does.
		c.writeRowsLocked(chunk.lines, gapNone, c.streamBoundaryMetaLocked())
	}
	c.streamTrailingLF = true
	c.streamRendered = true
	c.streamRenderedPrefixLen = len(content)
}

// stripAssistantContinuationIndent removes the single block indent that
// FormatAssistantRendered prepends to a row when that row continues the
// still-open first line ("This is " + inline markdown/plain residual). The
// marker/indent chrome belongs to line starts only; an inline suffix must not
// create a mid-line gap ("This is   bold") on the shared terminal row.
func stripAssistantContinuationIndent(row string) string {
	if row == "" {
		return row
	}
	return strings.TrimPrefix(row, ui.AssistantContentIndent())
}

func (c *chatInteractionCoordinator) unrenderedAssistantStreamSuffixLocked(content string) string {
	if c == nil {
		return content
	}
	source := ""
	if c.transcript != nil {
		source = c.transcript.Source
	}
	if source == "" {
		source = c.streamBuffer.String()
	}
	// residualAfterEmittedPrefix knows whether emitted source was already
	// written to terminal and whether final diverged.
	residual, diverged := residualAfterEmittedPrefix(
		source,
		c.streamRenderedPrefixLen,
		content,
	)
	if diverged {
		// Final snapshot diverged from already-emitted terminal history.
		// Do not replay full corrected body (would duplicate stale scrollback).
		// Residual is empty; caller should not paint assistant body.
		return ""
	}
	return residual
}

func (c *chatInteractionCoordinator) reconcilePendingStableCommitLocked(finalContent string) {
	if c == nil {
		return
	}
	c.ensureAssistantTranscriptLocked()
	buffered := c.streamBuffer.String()
	c.transcript.syncFromCoordinator(
		buffered,
		c.streamRenderedPrefixLen,
		c.streamEnqueuedPrefixLen,
		c.streamMode == assistantStreamModeMarkdown,
	)
	c.transcript.noteFinalSnapshot(finalContent)
	kind := classifyAssistantFinalDivergence(
		buffered,
		c.streamRenderedPrefixLen,
		c.streamEnqueuedPrefixLen,
		finalContent,
	)
	c.transcript.applyFinalDivergence(kind)
	switch kind {
	case assistantFinalAppend:
		if len(c.stableCommitQueue) > 0 {
			c.drainActiveStableCommitLocked(true)
		}
	case assistantFinalQueueCorrect, assistantFinalEmittedDiverged, assistantFinalReplace:
		// Queued-but-unemitted content is still mutable. Drop it and let
		// residual rendering rebuild from the last emitted source prefix.
		// Emitted divergence cannot rewrite terminal history; residual helpers
		// suppress full replay of the corrected body.
		c.discardPendingStableCommitLocked()
	}
}

// finalizeActiveAssistantLocked consolidates the mutable viewport source at
// the same lifecycle boundary as the transcript commit. A non-empty final
// snapshot is authoritative and first replaces the delta-built source.
func (c *chatInteractionCoordinator) ensureAssistantTranscriptLocked() {
	if c == nil {
		return
	}
	if c.transcript == nil {
		c.transcript = &assistantTurnTranscript{}
	}
	if c.transcript.Source == "" {
		c.transcript.Source = c.streamBuffer.String()
	}
}

func (c *chatInteractionCoordinator) finalizeActiveAssistantLocked(finalSnapshot string, asMarkdown bool) string {
	if c == nil || c.activeStream == nil {
		return ""
	}
	c.stopActiveStreamFrameLocked()
	c.stopActiveStableCommitLocked()
	if !c.activeStream.Active() {
		c.clearActiveBandLocked()
		return ""
	}
	if c.activeStream.IsToolActive() {
		c.activeStream.Cancel()
		c.clearActiveBandLocked()
		return ""
	}
	if finalSnapshot != "" {
		c.activeStream.SetAssistantSnapshot(finalSnapshot, asMarkdown)
	}
	content, _ := c.activeStream.Finalize()
	// Keep ActiveBand mounted until the residual/full scrollback paint in the
	// same lock section. Clearing here opened a visible hole between the live
	// viewport drop and the first residual writeLine.
	return content
}

func (c *chatInteractionCoordinator) resetStreamLocked() {
	if c != nil && c.unifiedRenderer {
		c.resetUnifiedStreamLocked()
		return
	}
	c.stopActiveStreamFrameLocked()
	c.stopActiveStableCommitLocked()
	c.streamingActive = false
	c.streamRendered = false
	c.streamMode = assistantStreamModeUnknown
	c.streamRenderedPrefixLen = 0
	c.streamEnqueuedPrefixLen = 0
	c.streamPresentationDeferred = false
	c.stableCommitQueue = nil
	c.stableCommitCatchUp = false
	c.stableCommitBelowExit = time.Time{}
	c.stableCommitLastExit = time.Time{}
	c.streamCellID = ""
	c.assistantBoundaryGroupID = ""
	c.activeCellShadowID = 0
	c.activeCellShadowRevision = 0
	// Drop both coordinator source ownership and the surface rewrite window.
	// Leaving surface soft valid after the turn ends would allow a later
	// foreign/resize path to treat irreversible history as reflowable.
	c.invalidateSoftEmittedOwnershipLocked()
	// After a finished stream the terminal is already on a new row. Keep
	// streamTrailingLF true so closeOpenRowLocked never injects a phantom
	// blank into already-rendered history.
	c.streamTrailingLF = true
	c.streamLines = 0
	c.streamDisplayLines = 0
	c.streamBuffer.Reset()
	if c.activeStream != nil {
		// Production completion releases collector holdback before resetting the
		// viewport. Normal completion consumes this content earlier; interruption
		// paths still finalize rather than silently discarding the active source.
		if c.activeStream.Active() && !c.activeStream.IsToolActive() {
			_, _ = c.activeStream.Finalize()
		} else {
			c.activeStream.Cancel()
		}
	}
	c.clearActiveBandLocked()
	if !c.thinkingActive && !c.reasoningActive {
		c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
	}
	// Snapshot last-turn transcript debug, then clear live turn state.
	if c.transcript != nil {
		c.streamLastFinalDivergence = c.transcript.LastDivergence
		c.streamLastTranscriptBlocks = len(c.transcript.Blocks)
		c.streamLastTranscriptBytes = c.transcript.RetainedSourceBytes
		c.transcript.reset()
	}
}

// resetUnifiedStreamLocked clears compatibility bookkeeping after a semantic
// active-cell finalization. It intentionally does not touch FixedBottomSurface
// or ActiveBand state: the unified UI controller owns the current frame and a
// legacy clear/repaint would reintroduce a second screen owner.
func (c *chatInteractionCoordinator) resetUnifiedStreamLocked() {
	if c == nil {
		return
	}
	c.stopActiveStreamFrameLocked()
	c.stopActiveStableCommitLocked()
	c.streamingActive = false
	c.streamRendered = false
	c.streamMode = assistantStreamModeUnknown
	c.streamRenderedPrefixLen = 0
	c.streamEnqueuedPrefixLen = 0
	c.streamPresentationDeferred = false
	c.stableCommitQueue = nil
	c.stableCommitCatchUp = false
	c.stableCommitBelowExit = time.Time{}
	c.stableCommitLastExit = time.Time{}
	c.streamCellID = ""
	c.assistantBoundaryGroupID = ""
	c.activeCellShadowID = 0
	c.activeCellShadowRevision = 0
	c.clearSoftEmittedTailLocked()
	c.streamTrailingLF = true
	c.streamLines = 0
	c.streamDisplayLines = 0
	c.streamBuffer.Reset()
	if c.activeStream != nil {
		c.activeStream.Cancel()
	}
	if !c.thinkingActive && !c.reasoningActive {
		c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
	}
	if c.transcript != nil {
		c.streamLastFinalDivergence = c.transcript.LastDivergence
		c.streamLastTranscriptBlocks = len(c.transcript.Blocks)
		c.streamLastTranscriptBytes = c.transcript.RetainedSourceBytes
		c.transcript.reset()
	}
}

// paintActiveStreamLocked updates the Phase 5 active cell model and coalesces
// a viewport paint. It never writes to the transcript writer. When the fixed
// bottom surface is enabled, the painted frame is mirrored into ActiveBand.
// Returns newly-stable plain text from the controller (empty when nothing new
// is safe to append for an optional no-surface live path).
func (c *chatInteractionCoordinator) paintActiveStreamLocked(delta string, asMarkdown bool) (newlyStable string) {
	if c == nil || c.activeStream == nil {
		return ""
	}
	if !c.activeStream.Active() || c.activeStream.IsToolActive() {
		// Assistant content always owns the band over a stale tool cell.
		c.activeStream.BeginAssistant("assistant")
	}
	c.syncActiveStreamViewportLocked()
	if delta != "" {
		newlyStable = c.activeStream.PushAssistantDelta(delta, asMarkdown)
	} else if asMarkdown {
		// Recompute stable cut from full buffer on mode upgrades.
		newlyStable = c.activeStream.SetAssistantSnapshot(c.streamBuffer.String(), true)
	}
	committed := c.commitActiveStableScrollbackLocked(asMarkdown)
	_ = c.publishActiveStreamFrameLocked(committed)
	return newlyStable
}

func (c *chatInteractionCoordinator) commitActiveStableScrollbackLocked(asMarkdown bool) bool {
	if c == nil || c.activeStream == nil || c.reasoningActive ||
		c.streamPresentationDeferred || !c.surfaceOutputActiveLocked() {
		return false
	}
	stable := c.activeStream.StableContent()
	if c.streamEnqueuedPrefixLen < c.streamRenderedPrefixLen {
		c.streamEnqueuedPrefixLen = c.streamRenderedPrefixLen
	}
	if len(stable) <= c.streamEnqueuedPrefixLen {
		return false
	}
	width, rows := c.activeBandViewport().ViewportSize()
	cut := plainStableScrollbackCut(stable, c.streamEnqueuedPrefixLen, width, rows)
	if asMarkdown {
		// Never split a Markdown paragraph. Move completed blocks as soon as a
		// following block exists, while retaining the newest stable block in the
		// live viewport even when the source currently ends on a blank line.
		cut = markdownStableScrollbackCut(stable, c.streamEnqueuedPrefixLen, len(stable))
	}
	if cut <= c.streamEnqueuedPrefixLen || cut > len(stable) {
		return false
	}
	chunk := stable[c.streamEnqueuedPrefixLen:cut]
	c.enqueueActiveStableCommitLocked(chunk, cut, asMarkdown)
	c.streamEnqueuedPrefixLen = cut
	// Defer CommitStablePrefix until drain writes the chunk to scrollback.
	// Hiding the band first creates a mid-stream hole while the animated
	// stable-commit queue (and catch-up hysteresis) still holds the lines.
	c.drainActiveStableCommitCatchUpLocked()
	c.scheduleActiveStableCommitLocked()
	return true
}

func (c *chatInteractionCoordinator) enqueueActiveStableCommitLocked(chunk string, sourceEnd int, asMarkdown bool) {
	if c == nil || chunk == "" || sourceEnd <= c.streamRenderedPrefixLen {
		return
	}
	sourceStart := sourceEnd - len(chunk)
	if sourceStart < 0 {
		sourceStart = 0
	}
	var visual renderedAssistantChunk
	if asMarkdown {
		// Row delta of full-prefix Format (same as history replay). Per-chunk
		// Format drops inter-block blank lines that one-shot Format keeps;
		// string-level leading-\\n strip is intentionally not used.
		visual = renderedAssistantChunk{lines: c.markdownRowsDeltaLocked(sourceStart, sourceEnd, chunk)}
	} else {
		visual = buildRenderedAssistantChunk(chunk)
	}
	if visual.empty() {
		// Empty visual delta (Format(prev) == Format(full) for this cut).
		// Advance emitted source ownership so we do not re-enqueue the same
		// range, but do NOT CommitStablePrefix here: hiding the band before any
		// scrollback write opens a mid-stream hole while the controller still
		// paints those source bytes in the live viewport. Band release happens
		// on the next real drain commitBand or on finalize/clearActiveBand.
		c.streamRendered = true
		c.streamRenderedPrefixLen = sourceEnd
		c.ensureAssistantTranscriptLocked()
		c.transcript.syncFromCoordinator(
			c.streamBuffer.String(),
			c.streamRenderedPrefixLen,
			c.streamEnqueuedPrefixLen,
			asMarkdown,
		)
		return
	}
	now := time.Now()
	last := len(visual.lines) - 1
	for index, line := range visual.lines {
		end := 0
		commitBand := false
		if index == last {
			end = sourceEnd
			commitBand = true
		}
		c.stableCommitQueue = append(c.stableCommitQueue, activeStableCommitLine{
			text:       line,
			source:     chunk,
			sourceEnd:  end,
			enqueuedAt: now,
			commitBand: commitBand,
		})
	}
	// Keep transcript enqueued cursor aligned with the stable queue, but do not
	// record Blocks yet: discard paths may still drop this chunk before any
	// irreversible scrollback write.
	c.ensureAssistantTranscriptLocked()
	c.transcript.syncFromCoordinator(
		c.streamBuffer.String(),
		c.streamRenderedPrefixLen,
		sourceEnd,
		asMarkdown,
	)
}

// markdownStableCommitSuffixLocked returns the row-delta for a stable commit
// cut. Prefer markdownRowsDeltaLocked directly; this joins rows for any
// remaining string-shaped call sites.
func (c *chatInteractionCoordinator) markdownStableCommitSuffixLocked(sourceStart, sourceEnd int, chunk string) string {
	rows := c.markdownRowsDeltaLocked(sourceStart, sourceEnd, chunk)
	if len(rows) == 0 {
		return ""
	}
	return strings.Join(rows, "\n")
}

// markdownRowsDeltaLocked is the shared live/history spacing contract in row
// space: rows(Format(source[:end])) minus rows(Format(source[:start])).
// Working in rows after normalizeWriteLines collapses the old
// "strip one leading \\n when priorWriteEndedWithLF" rule — the first delta
// row is either content or a single "" blank from ApplyBlockSpacing, never a
// double-spaced join caused by string-level TrimRight + strip.
func (c *chatInteractionCoordinator) markdownRowsDeltaLocked(sourceStart, sourceEnd int, chunk string) []string {
	if c == nil || c.session == nil || c.session.Formatter == nil {
		return normalizeWriteLines(ui.FormatAssistantRendered(chunk))
	}
	buffered := c.streamBuffer.String()
	if sourceEnd > len(buffered) {
		sourceEnd = len(buffered)
	}
	if sourceStart < 0 {
		sourceStart = 0
	}
	if sourceStart > sourceEnd {
		sourceStart = sourceEnd
	}
	fullRendered := strings.TrimRight(c.session.Formatter.Format(buffered[:sourceEnd]), "\r\n")
	fullRows := normalizeWriteLines(ui.FormatAssistantRendered(fullRendered))
	if sourceStart <= 0 {
		return fullRows
	}
	prevRendered := strings.TrimRight(c.session.Formatter.Format(buffered[:sourceStart]), "\r\n")
	if prevRendered == "" {
		return fullRows
	}
	if !strings.HasPrefix(fullRendered, prevRendered) {
		// Formatter is not prefix-stable for this cut; fall back to chunk Format
		// so we never drop or duplicate visible content.
		return normalizeWriteLines(ui.FormatAssistantRendered(strings.TrimRight(c.session.Formatter.Format(chunk), "\r\n")))
	}
	prevRows := normalizeWriteLines(ui.FormatAssistantRendered(prevRendered))
	if len(prevRows) > len(fullRows) {
		return fullRows
	}
	for i := range prevRows {
		if fullRows[i] != prevRows[i] {
			// Style/indent broke row prefixing; fall back to the string suffix
			// without any leading-\\n strip (rows own the boundary).
			suffix := fullRendered[len(prevRendered):]
			return normalizeWriteLines(ui.FormatAssistantRendered(suffix))
		}
	}
	return fullRows[len(prevRows):]
}

// markdownFullPrefixSuffixLocked joins markdownRowsDeltaLocked for legacy
// callers/tests. priorWriteEndedWithLF is ignored: row delta replaces strip.
func (c *chatInteractionCoordinator) markdownFullPrefixSuffixLocked(sourceStart, sourceEnd int, chunk string, priorWriteEndedWithLF bool) string {
	_ = priorWriteEndedWithLF
	rows := c.markdownRowsDeltaLocked(sourceStart, sourceEnd, chunk)
	if len(rows) == 0 {
		return ""
	}
	return strings.Join(rows, "\n")
}

func (c *chatInteractionCoordinator) drainActiveStableCommitLocked(all bool) bool {
	if c == nil || len(c.stableCommitQueue) == 0 {
		return false
	}
	count := 1
	if all {
		count = len(c.stableCommitQueue)
	} else {
		// A formatted source chunk is atomic: source ownership cannot advance
		// halfway through its rendered lines without risking omissions or replay
		// if finalization lands between two animation ticks.
		for count < len(c.stableCommitQueue) && c.stableCommitQueue[count-1].sourceEnd == 0 {
			count++
		}
	}
	batch := c.stableCommitQueue[:count]
	prevEmitted := c.streamRenderedPrefixLen
	emittedLines := make([]string, 0, count)
	var emittedSourceEnd int
	var commitSourceEnd int
	for _, line := range batch {
		emittedLines = append(emittedLines, line.text)
		if line.sourceEnd > emittedSourceEnd {
			emittedSourceEnd = line.sourceEnd
		}
		// Collect the farthest band commit; applied only after the atomic
		// scrollback write so ActiveBand never hides mid-batch.
		if line.commitBand && line.sourceEnd > commitSourceEnd {
			commitSourceEnd = line.sourceEnd
		}
	}
	// One WriteOutput for the whole batch. Per-line writeLineLocked used to
	// release the surface lock between rows so ActiveBand/status growth could
	// scroll permanent holes into already-committed scrollback — the same class
	// of live-only blank that residual writeRowsLocked already closed.
	// Do not route through writeRowsLocked: stable rows are already complete
	// (no closeOpenRow / gapBlank), matching the historical writeLine loop.
	c.softCommitWriting = true
	if len(emittedLines) > 0 {
		c.writeTextLocked(strings.Join(emittedLines, "\n") + "\n")
	}
	c.softCommitWriting = false
	if emittedSourceEnd > c.streamRenderedPrefixLen {
		c.streamRenderedPrefixLen = emittedSourceEnd
	}
	bandCommitted := false
	if commitSourceEnd > 0 && c.activeStream != nil {
		c.activeStream.CommitStablePrefix(commitSourceEnd)
		bandCommitted = true
	}
	c.stableCommitQueue = c.stableCommitQueue[count:]
	c.streamRendered = true
	c.streamTrailingLF = true
	c.markBlockCommittedLocked(c.streamBoundaryMetaLocked())
	// Only irreversible scrollback writes become transcript Blocks. Pending
	// queue entries that are later discarded never appear here.
	if emittedSourceEnd > prevEmitted {
		emitWidth := c.currentStreamEmitWidthLocked()
		c.ensureAssistantTranscriptLocked()
		c.transcript.recordEmittedBlock(
			prevEmitted,
			emittedSourceEnd,
			emitWidth,
			c.streamMode == assistantStreamModeMarkdown,
			emittedLines,
		)
		c.transcript.syncFromCoordinator(
			c.streamBuffer.String(),
			c.streamRenderedPrefixLen,
			c.streamEnqueuedPrefixLen,
			c.streamMode == assistantStreamModeMarkdown,
		)
		// Note soft ownership per atomic source chunk so the soft window can
		// drop whole older chunks when it hits the surface cap.
		softStart := prevEmitted
		softLines := make([]string, 0, len(emittedLines))
		for _, line := range batch {
			softLines = append(softLines, line.text)
			if line.sourceEnd > 0 {
				c.noteSoftEmittedTailLocked(softStart, line.sourceEnd, emitWidth, softLines)
				softStart = line.sourceEnd
				softLines = nil
			}
		}
	}
	if bandCommitted {
		// Timer-driven drains are outside paintActiveStreamLocked; force a band
		// repaint so committed lines leave the live viewport immediately.
		c.refreshActiveBandAfterStableCommitLocked()
	}
	return true
}

func (c *chatInteractionCoordinator) refreshActiveBandAfterStableCommitLocked() {
	if c == nil || c.activeStream == nil || !c.surfaceOutputActiveLocked() {
		return
	}
	// Timer-driven drains sit outside paintActiveStreamLocked; force a band
	// repaint so committed lines leave the live viewport immediately and keep
	// the animation scheduler armed.
	_ = c.publishActiveStreamFrameLocked(true)
}

func (c *chatInteractionCoordinator) drainActiveStableCommitCatchUpLocked() bool {
	if c == nil || len(c.stableCommitQueue) == 0 {
		return false
	}
	now := time.Now()
	if !c.activeStableCommitCatchUpLocked(now) {
		return false
	}
	drained := c.drainActiveStableCommitLocked(true)
	if drained && len(c.stableCommitQueue) == 0 && c.stableCommitBelowExit.IsZero() {
		c.stableCommitBelowExit = now
	}
	return drained
}

func (c *chatInteractionCoordinator) activeStableCommitCatchUpLocked(now time.Time) bool {
	if c == nil || len(c.stableCommitQueue) == 0 {
		return false
	}
	depth := len(c.stableCommitQueue)
	oldestAge := now.Sub(c.stableCommitQueue[0].enqueuedAt)
	if oldestAge < 0 {
		oldestAge = 0
	}
	if !c.stableCommitCatchUp {
		pressure := depth >= activeStableCatchUpDepth || oldestAge >= activeStableCatchUpOldestAge
		if !pressure {
			return false
		}
		severe := depth >= activeStableSevereDepth || oldestAge >= activeStableSevereAge
		if !severe && !c.stableCommitLastExit.IsZero() && now.Sub(c.stableCommitLastExit) < activeStableCatchUpReenter {
			return false
		}
		c.stableCommitCatchUp = true
		c.stableCommitBelowExit = time.Time{}
		c.stableCommitLastExit = time.Time{}
		return true
	}

	belowExit := depth <= activeStableCatchUpExitDepth && oldestAge <= activeStableCatchUpExitAge
	if !belowExit {
		c.stableCommitBelowExit = time.Time{}
		return true
	}
	if c.stableCommitBelowExit.IsZero() {
		c.stableCommitBelowExit = now
		return true
	}
	if now.Sub(c.stableCommitBelowExit) < activeStableCatchUpExitHold {
		return true
	}
	c.stableCommitCatchUp = false
	c.stableCommitBelowExit = time.Time{}
	c.stableCommitLastExit = now
	return false
}

func (c *chatInteractionCoordinator) scheduleActiveStableCommitLocked() {
	if c == nil || c.shutdown || len(c.stableCommitQueue) == 0 || c.renderIntentPending(renderengine.FrameKeyStableCommit) {
		return
	}
	if c.surface != nil && !c.surface.DynamicStatusTicksEnabled() && !c.stableCommitManual {
		c.drainActiveStableCommitLocked(false)
		return
	}
	delay := c.stableCommitDelay
	if delay <= 0 {
		delay = activeStableCommitTickDelay
	}
	c.stableCommitTimerSeq++
	sequence := c.stableCommitTimerSeq
	c.scheduleRenderIntent(renderengine.FrameKeyStableCommit, "stable-commit", delay, func() {
		// Phase 1（IR-11）：回调只投递 action，业务在 reducer 内执行。
		c.postScheduledUIAction(ui.Timer{Key: renderengine.FrameKeyStableCommit, Generation: sequence})
	})
}

func (c *chatInteractionCoordinator) runActiveStableCommitTick(sequence uint64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if sequence != c.stableCommitTimerSeq {
		return
	}
	if c.shutdown || len(c.stableCommitQueue) == 0 {
		return
	}
	if !c.drainActiveStableCommitCatchUpLocked() {
		c.drainActiveStableCommitLocked(false)
	}
	c.scheduleActiveStableCommitLocked()
}

func (c *chatInteractionCoordinator) stopActiveStableCommitLocked() {
	if c == nil {
		return
	}
	c.stableCommitTimerSeq++
	c.cancelRenderIntent(renderengine.FrameKeyStableCommit)
}

func (c *chatInteractionCoordinator) discardPendingStableCommitLocked() {
	if c == nil {
		return
	}
	c.stopActiveStableCommitLocked()
	c.stableCommitQueue = nil
	c.streamEnqueuedPrefixLen = c.streamRenderedPrefixLen
	if c.transcript != nil {
		c.transcript.dropPendingBeyondEmitted()
		c.transcript.syncFromCoordinator(
			c.streamBuffer.String(),
			c.streamRenderedPrefixLen,
			c.streamEnqueuedPrefixLen,
			c.streamMode == assistantStreamModeMarkdown,
		)
	}
}

func (c *chatInteractionCoordinator) rebuildPendingStableCommitLocked(asMarkdown bool) {
	if c == nil || len(c.stableCommitQueue) == 0 || c.streamEnqueuedPrefixLen <= c.streamRenderedPrefixLen {
		return
	}
	buffered := c.streamBuffer.String()
	end := c.streamEnqueuedPrefixLen
	if end > len(buffered) {
		end = len(buffered)
	}
	start := c.streamRenderedPrefixLen
	if start < 0 || start >= end {
		c.discardPendingStableCommitLocked()
		return
	}
	c.stopActiveStableCommitLocked()
	c.stableCommitQueue = nil
	c.syncFormatterWidthLocked()
	c.enqueueActiveStableCommitLocked(buffered[start:end], end, asMarkdown)
	c.streamEnqueuedPrefixLen = end
	c.drainActiveStableCommitCatchUpLocked()
	c.scheduleActiveStableCommitLocked()
}

func (c *chatInteractionCoordinator) currentStreamEmitWidthLocked() int {
	if width, _ := c.activeBandViewport().ViewportSize(); width > 0 {
		return width
	}
	if width := ui.GetTerminalWidth(); width > 0 {
		return width
	}
	return 80
}

func (c *chatInteractionCoordinator) syncFormatterWidthLocked() {
	if c == nil || c.session == nil || c.session.Formatter == nil {
		return
	}
	c.session.Formatter.Width = c.currentStreamEmitWidthLocked()
}

func (c *chatInteractionCoordinator) noteSoftEmittedTailLocked(sourceStart, sourceEnd, width int, lines []string) {
	if c == nil || sourceEnd <= sourceStart || len(lines) == 0 {
		return
	}
	if width <= 0 {
		width = c.currentStreamEmitWidthLocked()
	}
	seg := softEmittedSegment{
		sourceStart: sourceStart,
		sourceEnd:   sourceEnd,
		lines:       append([]string(nil), lines...),
	}
	// Contiguous extension keeps one rewrite window for the live turn tail,
	// while still recording atomic chunk boundaries for later window trim.
	if c.softEmittedSourceEnd == sourceStart && len(c.softEmittedSegments) > 0 {
		c.softEmittedSegments = append(c.softEmittedSegments, seg)
	} else if c.softEmittedSourceEnd == sourceStart && len(c.softEmittedLines) > 0 && len(c.softEmittedSegments) == 0 {
		// Legacy single-range state (tests): promote existing lines then append.
		c.softEmittedSegments = []softEmittedSegment{{
			sourceStart: c.softEmittedSourceStart,
			sourceEnd:   c.softEmittedSourceEnd,
			lines:       append([]string(nil), c.softEmittedLines...),
		}, seg}
	} else {
		c.softEmittedSegments = []softEmittedSegment{seg}
	}
	c.softEmittedWidth = width
	c.rebuildSoftEmittedFromSegmentsLocked()
	c.trimSoftEmittedToWindowLocked()
	c.syncSoftEmittedTailToSurfaceLocked()
}

func (c *chatInteractionCoordinator) clearSoftEmittedTailLocked() {
	if c == nil {
		return
	}
	c.softEmittedSourceStart = 0
	c.softEmittedSourceEnd = 0
	c.softEmittedLines = nil
	c.softEmittedWidth = 0
	c.softEmittedSegments = nil
}

func (c *chatInteractionCoordinator) invalidateSoftEmittedOwnershipLocked() {
	if c == nil {
		return
	}
	c.clearSoftEmittedTailLocked()
	if c.surface != nil {
		c.surface.InvalidateSoftOutputTail()
	}
}

func (c *chatInteractionCoordinator) rebuildSoftEmittedFromSegmentsLocked() {
	if c == nil {
		return
	}
	if len(c.softEmittedSegments) == 0 {
		c.softEmittedSourceStart = 0
		c.softEmittedSourceEnd = 0
		c.softEmittedLines = nil
		return
	}
	total := 0
	for _, seg := range c.softEmittedSegments {
		total += len(seg.lines)
	}
	lines := make([]string, 0, total)
	for _, seg := range c.softEmittedSegments {
		lines = append(lines, seg.lines...)
	}
	c.softEmittedLines = lines
	c.softEmittedSourceStart = c.softEmittedSegments[0].sourceStart
	c.softEmittedSourceEnd = c.softEmittedSegments[len(c.softEmittedSegments)-1].sourceEnd
}

func softEmittedSegmentLineCount(segments []softEmittedSegment) int {
	total := 0
	for _, seg := range segments {
		total += len(seg.lines)
	}
	return total
}

// trimSoftEmittedToWindowLocked drops whole older source chunks until the soft
// line count fits SoftOutputTailMaxLines. A single atomic chunk larger than the
// window cannot be partially reflowed, so ownership is cleared in that case.
func (c *chatInteractionCoordinator) trimSoftEmittedToWindowLocked() {
	if c == nil {
		return
	}
	maxLines := ui.SoftOutputTailMaxLines
	if maxLines <= 0 {
		return
	}
	for len(c.softEmittedSegments) > 1 && softEmittedSegmentLineCount(c.softEmittedSegments) > maxLines {
		c.softEmittedSegments = c.softEmittedSegments[1:]
	}
	c.rebuildSoftEmittedFromSegmentsLocked()
	if len(c.softEmittedLines) > maxLines {
		// One atomic chunk overflowed the rewrite window. Keep irreversible
		// scrollback bytes, but do not claim a source-backed soft suffix.
		c.clearSoftEmittedTailLocked()
	}
}

// syncSoftEmittedTailToSurfaceLocked re-bases surface soft tracking onto the
// coordinator's still-owned suffix so line counts match after a window trim.
func (c *chatInteractionCoordinator) syncSoftEmittedTailToSurfaceLocked() {
	if c == nil || !c.surfaceWriter || c.surface == nil || !c.surfaceOutputActiveLocked() {
		return
	}
	if len(c.softEmittedLines) == 0 {
		c.surface.InvalidateSoftOutputTail()
		return
	}
	c.surface.AdoptSoftOutputTail(c.softEmittedLines)
}

// reflowSoftEmittedTailLocked re-formats the source-backed soft committed tail
// at the current terminal width and rewrites only those surface rows (Phase D).
// It never:
//   - replays irreversible history above the soft window
//   - routes through writeRowsLocked / gapBlank / completeBlockOutput
//   - invents cross-message separators while rewriting owned soft rows
//
// Failed ownership checks invalidate rather than patching foreign scrollback.
func (c *chatInteractionCoordinator) reflowSoftEmittedTailLocked() {
	if c == nil || c.softEmittedSourceEnd <= c.softEmittedSourceStart || len(c.softEmittedLines) == 0 {
		return
	}
	width := c.currentStreamEmitWidthLocked()
	if width == c.softEmittedWidth {
		return
	}
	newLines := c.renderSoftEmittedLinesLocked(c.softEmittedSourceStart, c.softEmittedSourceEnd, width)
	if len(newLines) == 0 {
		return
	}
	// Same rendered lines: only record the new width so later refreshes no-op.
	if stringSlicesEqual(c.softEmittedLines, newLines) {
		c.softEmittedWidth = width
		return
	}

	// Live surface rewrite requires a 1:1 soft window still parked at the output
	// bottom. Buffer-only / non-TTY tests keep source bookkeeping without claiming
	// terminal rows were rewritten.
	canRewriteSurface := c.surfaceWriter &&
		c.writer != nil &&
		c.surface != nil &&
		c.surfaceOutputActiveLocked() &&
		c.surface.SoftOutputTailValid() &&
		c.surface.SoftOutputTailLineCount() == len(c.softEmittedLines)
	if canRewriteSurface {
		if !c.surface.RewriteSoftOutputTail(c.writer, newLines) {
			// Rewrite failed (scrolled away / missing window): drop both sides
			// so ownership cannot drift between coordinator and surface.
			c.invalidateSoftEmittedOwnershipLocked()
			return
		}
	} else if c.surfaceWriter && c.surface != nil && c.surfaceOutputActiveLocked() {
		// Soft window is missing or polluted by foreign output.
		c.invalidateSoftEmittedOwnershipLocked()
		return
	}

	c.softEmittedLines = newLines
	c.softEmittedWidth = width
	// Reflow collapses segment boundaries into one range at the new width.
	if c.softEmittedSourceEnd > c.softEmittedSourceStart {
		c.softEmittedSegments = []softEmittedSegment{{
			sourceStart: c.softEmittedSourceStart,
			sourceEnd:   c.softEmittedSourceEnd,
			lines:       append([]string(nil), newLines...),
		}}
	}
	c.ensureAssistantTranscriptLocked()
	if c.transcript != nil {
		c.transcript.LastEmitWidth = width
	}
}

// renderSoftEmittedLinesLocked rebuilds soft-window rows from source only.
// Content spacing comes from assistantStreamCell.DisplayLines ("" rows from
// Format spacing). No gapBlank and no completeBlockOutput are consulted — soft
// reflow must not insert message separators into already-painted history.
//
// P5.5: soft reflow uses the same retained-source cell model as finalized
// assistant turns, so resize reflow and commit share one DisplayLines path.
func (c *chatInteractionCoordinator) renderSoftEmittedLinesLocked(sourceStart, sourceEnd, width int) []string {
	if c == nil || sourceEnd <= sourceStart {
		return nil
	}
	buffered := c.streamBuffer.String()
	if sourceEnd > len(buffered) {
		sourceEnd = len(buffered)
	}
	if sourceStart < 0 {
		sourceStart = 0
	}
	if sourceStart >= sourceEnd {
		return nil
	}
	chunk := buffered[sourceStart:sourceEnd]
	asMarkdown := c.streamMode == assistantStreamModeMarkdown
	if asMarkdown && c.session != nil && c.session.Formatter != nil {
		formatFn := func(source string, w int) string {
			prev := c.session.Formatter.Width
			if w > 0 {
				c.session.Formatter.Width = w
			}
			out := c.session.Formatter.Format(source)
			c.session.Formatter.Width = prev
			return out
		}
		return newAssistantStreamCellWithFormatter(chunk, true, formatFn).DisplayLines(width)
	}
	// Plain path: same cell model as finalized assistant turns.
	return newAssistantStreamCell(chunk, false).DisplayLines(width)
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func markdownStableScrollbackCut(stable string, committed, maxCut int) int {
	if committed < 0 || committed >= len(stable) || maxCut <= committed {
		return committed
	}
	if maxCut > len(stable) {
		maxCut = len(stable)
	}
	rest := stable[committed:maxCut]
	search := rest
	if maxCut == len(stable) {
		search = strings.TrimSuffix(strings.TrimSuffix(rest, "\n"), "\r")
	}
	cut := -1
	if index := strings.LastIndex(search, "\n\n"); index >= 0 {
		cut = index + 2
	}
	if index := strings.LastIndex(search, "\r\n\r\n"); index >= 0 && index+4 > cut {
		cut = index + 4
	}
	if structuralCut := markdownStructuralScrollbackCut(search); structuralCut > cut {
		cut = structuralCut
	}
	if cut <= 0 {
		return committed
	}
	return committed + cut
}

// markdownStructuralScrollbackCut finds boundaries that remain stable without
// a blank line. In particular, the start of a later list item proves the
// previous item is complete, and a following line proves an ATX heading or
// fenced block can be emitted. The newest block is deliberately retained.
func markdownStructuralScrollbackCut(source string) int {
	cut := 0
	openFenceMarker := byte(0)
	openFenceLength := 0
	baseListIndent := -1
	for offset := 0; offset < len(source); {
		lineEnd := strings.IndexByte(source[offset:], '\n')
		if lineEnd < 0 {
			lineEnd = len(source)
		} else {
			lineEnd += offset
		}
		next := lineEnd
		if lineEnd < len(source) {
			next++
		}
		line := strings.TrimSuffix(source[offset:lineEnd], "\r")
		trimmed := strings.TrimSpace(line)

		marker, markerLength, markerRest, fence := markdownSourceFenceRun(line)
		if openFenceMarker != 0 {
			if fence && marker == openFenceMarker && markerLength >= openFenceLength && strings.TrimSpace(markerRest) == "" {
				openFenceMarker = 0
				openFenceLength = 0
				if next < len(source) {
					cut = next
				}
			}
		} else if fence && (marker != '`' || !strings.Contains(markerRest, "`")) {
			openFenceMarker = marker
			openFenceLength = markerLength
		} else {
			if indent, listItem := markdownListItemIndent(line); listItem {
				if baseListIndent < 0 {
					baseListIndent = indent
					if offset > 0 {
						cut = offset
					}
				} else if indent <= baseListIndent {
					cut = offset
					baseListIndent = indent
				}
			}
			if line == trimmed && markdownATXHeading(trimmed) && next < len(source) {
				cut = next
			}
		}

		if next <= offset {
			break
		}
		offset = next
	}
	return cut
}

func markdownSourceFenceRun(line string) (marker byte, runLength int, rest string, ok bool) {
	// Nested/list-indented fences remain attached to their parent item. This
	// helper finds only top-level boundaries; the collector's fence scanner
	// still handles the complete Markdown indentation rules for holdback.
	if line == "" || line[0] == ' ' || line[0] == '\t' {
		return 0, 0, "", false
	}
	marker = line[0]
	if marker != '`' && marker != '~' {
		return 0, 0, "", false
	}
	end := 0
	for end < len(line) && line[end] == marker {
		end++
	}
	if end < 3 {
		return 0, 0, "", false
	}
	return marker, end, line[end:], true
}

func markdownATXHeading(line string) bool {
	if line == "" || line[0] != '#' {
		return false
	}
	index := 0
	for index < len(line) && line[index] == '#' {
		index++
	}
	return index <= 6 && (index == len(line) || line[index] == ' ' || line[index] == '\t')
}

func markdownListItemIndent(line string) (int, bool) {
	indent := 0
	for indent < len(line) && (line[indent] == ' ' || line[indent] == '\t') {
		indent++
	}
	line = line[indent:]
	if len(line) >= 2 && (line[0] == '-' || line[0] == '+' || line[0] == '*') && (line[1] == ' ' || line[1] == '\t') {
		return indent, true
	}
	index := 0
	for index < len(line) && index < 9 && line[index] >= '0' && line[index] <= '9' {
		index++
	}
	return indent, index > 0 && index+1 < len(line) && (line[index] == '.' || line[index] == ')') && (line[index+1] == ' ' || line[index+1] == '\t')
}

func plainStableScrollbackCut(stable string, committed, width, viewportRows int) int {
	if committed < 0 || committed >= len(stable) {
		return committed
	}
	if width <= 0 {
		width = 80
	}
	bodyRows := viewportRows - 1
	if bodyRows < 1 {
		bodyRows = 1
	}
	rest := stable[committed:]
	type completedLine struct {
		end  int
		rows int
	}
	completed := make([]completedLine, 0, strings.Count(rest, "\n"))
	totalRows := 0
	cursor := 0
	for cursor < len(rest) {
		newline := strings.IndexByte(rest[cursor:], '\n')
		if newline < 0 {
			totalRows += activeSourceDisplayRows(strings.TrimSuffix(rest[cursor:], "\r"), width)
			break
		}
		end := cursor + newline + 1
		lineRows := activeSourceDisplayRows(strings.TrimSuffix(rest[cursor:end-1], "\r"), width)
		completed = append(completed, completedLine{end: end, rows: lineRows})
		totalRows += lineRows
		cursor = end
	}
	cut := 0
	for _, line := range completed {
		if totalRows <= bodyRows {
			break
		}
		cut = line.end
		totalRows -= line.rows
	}
	return committed + cut
}

func activeSourceDisplayRows(line string, width int) int {
	rows := (render.Width(line) + width - 1) / width
	if rows < 1 {
		return 1
	}
	return rows
}

// scheduleActiveStreamFrameLocked arms the single coordinator-owned wakeup
// used for both coalesced content and activity animation. FrameGate stays
// clock-agnostic; this owner supplies the delayed poll that prevents the last
// delta in a burst from being stranded inside the FPS window.
func (c *chatInteractionCoordinator) scheduleActiveStreamFrameLocked() {
	if c == nil || c.shutdown || c.unifiedRenderer || c.activeStream == nil || !c.surfaceOutputActiveLocked() {
		return
	}
	now := time.Now()
	delay, needed := c.activeStream.NextFrameDelay(now)
	if !needed {
		return
	}
	if delay < time.Millisecond {
		delay = time.Millisecond
	}
	due := now.Add(delay)
	if c.renderIntentPending(renderengine.FrameKeyActiveFrame) && !due.Before(c.activeFrameDue) {
		return
	}
	c.activeFrameGeneration++
	generation := c.activeFrameGeneration
	c.activeFrameDue = due
	c.scheduleRenderIntent(renderengine.FrameKeyActiveFrame, "active-frame", delay, func() {
		// A frame deadline is only an intent. The pump posts the coalescable
		// DrawRequested action; the reducer is the only place that reads active
		// stream state and paints the retained ActiveBand.
		c.postScheduledUIAction(ui.DrawRequested{
			Key:        renderengine.FrameKeyActiveFrame,
			Reason:     "active-frame",
			Dirty:      renderengine.DirtyBand,
			Generation: generation,
		})
	})
}

func (c *chatInteractionCoordinator) paintScheduledActiveStreamFrame(generation uint64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if generation != c.activeFrameGeneration {
		return
	}
	c.activeFrameDue = time.Time{}
	if c.shutdown || c.unifiedRenderer || c.activeStream == nil || !c.activeStream.Active() || !c.surfaceOutputActiveLocked() {
		return
	}
	_ = c.publishActiveStreamFrameLocked(false)
}

func (c *chatInteractionCoordinator) stopActiveStreamFrameLocked() {
	if c == nil {
		return
	}
	c.activeFrameGeneration++
	c.cancelRenderIntent(renderengine.FrameKeyActiveFrame)
	c.activeFrameDue = time.Time{}
}

// syncAgentStageActiveBandLocked mirrors agent tool-running into ActiveBand.
// Assistant/reasoning streams keep ownership of the band while active.
func (c *chatInteractionCoordinator) syncAgentStageActiveBandLocked() {
	if c == nil || !c.surfaceOutputActiveLocked() || c.activeStream == nil {
		return
	}
	if c.streamingActive || c.reasoningActive {
		return
	}
	switch c.agentStage {
	case chatAgentStageToolRunning:
		selected := c.newestActiveToolLocked()
		name, progress := splitToolStageDetail(c.agentStageDetail)
		if name == "" {
			name = "tool"
		}
		sameTool := c.activeStream.IsToolActive() && c.activeStream.ToolName() == name
		if selected.display != "" {
			sameDisplay := sameTool && c.activeStream.ToolDisplay() == selected.display
			if sameDisplay && c.surface != nil && len(c.surface.ActiveBandLines()) > 0 {
				return
			}
			c.activeStream.BeginToolDisplay(name, nil, selected.display)
			_ = c.publishActiveStreamFrameLocked(true)
			return
		}
		// Avoid thrashing identical tool paints on high-frequency progress.
		if sameTool &&
			c.activeStream.ToolProgress() == progress {
			if c.surface != nil && len(c.surface.ActiveBandLines()) > 0 {
				return
			}
		}
		c.activeStream.SetToolProgress(name, progress)
		force := !sameTool || c.surface == nil || len(c.surface.ActiveBandLines()) == 0
		_ = c.publishActiveStreamFrameLocked(force)
	default:
		if c.activeStream.IsToolActive() {
			c.stopActiveStreamFrameLocked()
			c.activeStream.Cancel()
			c.clearActiveBandLocked()
		}
	}
}

// splitToolStageDetail separates a composer stage label into tool name and
// optional progress text. Runtime progress details are built as
// "<toolName> <message|percent|partial>" by chatToolProgressStageDetail.
func splitToolStageDetail(detail string) (name, progress string) {
	detail = strings.TrimSpace(detail)
	if detail == "" {
		return "", ""
	}
	parts := strings.SplitN(detail, " ", 2)
	name = strings.TrimSpace(parts[0])
	if len(parts) == 2 {
		progress = strings.TrimSpace(parts[1])
	}
	return name, progress
}

// syncActiveStreamViewportLocked keeps the active frame buffer sized to the
// adaptive band budget so terminal resizes are picked up on the next frame.
// The surface reports cached dimensions, so this stays syscall-free while a
// stream is running.
//
// Production resize path (publishActiveStreamFrameLocked) now triggers
// geometry probe + soft reflow; this helper still syncs buffer size for
// direct RefreshActiveStreamViewport calls.
func (c *chatInteractionCoordinator) syncActiveStreamViewportLocked() {
	if c == nil || c.activeStream == nil {
		return
	}
	var width, rows int
	if viewport := c.activeBandViewport(); viewport.Unified() || c.surfaceOutputActiveLocked() {
		width, rows = viewport.ViewportSize()
	} else {
		width, rows = ui.GetTerminalWidth(), ui.ActiveBandRows(ui.GetTerminalHeight())
	}
	c.activeStream.SetViewport(width, rows)
}

// publishActiveStreamFrameLocked is the single ActiveBand paint entry after the
// active stream model has been updated. force bypasses frame-scheduler equality
// so commit/resize/tool-start always re-sync the band; changed frames always
// re-sync. The animation scheduler is re-armed whenever a surface is active.
//
// Production terminal resizes are picked up here: each frame probes geometry
// and, when width/height changed (or soft width drifted), runs the same soft
// reflow + stable-queue rebuild path as RefreshActiveStreamViewport.
func (c *chatInteractionCoordinator) publishActiveStreamFrameLocked(force bool) (changed bool) {
	if c == nil || c.activeStream == nil {
		return false
	}
	refreshed, geometryPending := c.maybeRefreshStreamGeometryLocked()
	if refreshed {
		force = true
	}
	if geometryPending {
		// The measured size has been posted but the reducer has not applied it
		// yet, so AppState.Geometry still holds the pre-resize width. Painting
		// the band now would store lines wrapped at the old width, which the
		// post-resize reflow then wraps a second time (duplicated/interleaved
		// content while zooming). Keep the stream model advancing but let the
		// deferred reflow own the next band sync.
		return false
	}
	c.syncActiveStreamViewportLocked()
	frame, changed := c.activeStream.PaintLines(time.Now(), force)
	if c.surfaceOutputActiveLocked() && (force || changed) {
		c.syncActiveBandLinesLocked(frame)
	}
	if c.surfaceOutputActiveLocked() {
		c.scheduleActiveStreamFrameLocked()
	}
	return changed
}

// maybeRefreshStreamGeometryLocked probes terminal size on the live stream
// paint path and triggers source-backed soft reflow when geometry drifted.
// Returns true when a full viewport refresh ran (caller should force paint).
//
// Geometry probes are throttled to DefaultGeometryProbeMinInterval so a 30 FPS
// paint loop does not re-run GetSize every frame. Soft-width drift (layout
// already updated elsewhere, e.g. EnableForTest / write-path RefreshSize) still
// forces an immediate reflow without waiting for the probe interval.
// The bool results are (refreshed, geometryPending):
//   - refreshed: a soft reflow ran, callers must force a paint;
//   - geometryPending: a measured resize was posted but the reducer has not
//     applied it yet, so callers must not wrap retained source at the stale
//     AppState width.
func (c *chatInteractionCoordinator) maybeRefreshStreamGeometryLocked() (bool, bool) {
	if c == nil || c.activeStream == nil || !c.activeStream.Active() {
		return false, false
	}
	width := c.currentStreamEmitWidthLocked()
	softNeedsReflow := c.softEmittedSourceEnd > c.softEmittedSourceStart &&
		len(c.softEmittedLines) > 0 &&
		c.softEmittedWidth > 0 &&
		c.softEmittedWidth != width

	sizeChanged := false
	geometryProbed := false
	if c.surfaceOutputActiveLocked() {
		// 几何探针经注入门面（L5-2 Batch A D2-a ①）；surface 内部语义不变
		// （RefreshSize + applyLayoutWithSizeLocked + 100ms 节流）。门面未注入
		// 时安全降级为无探针（等价于旧 surface==nil 分支）。
		if port := c.geometrySync; port != nil {
			if softNeedsReflow {
				// Soft ownership already disagrees with the cached layout width —
				// reflow now; also force an unthrottled probe so layout stays coherent.
				sizeChanged, geometryProbed = port.RequestGeometrySync(0)
			} else {
				sizeChanged, geometryProbed = port.RequestGeometrySync(ui.DefaultGeometryProbeMinInterval)
			}
		}
		// Forward this measurement to the actor in both modes. The value comes
		// from the single surface probe (no second authority), and AppState must
		// learn the new width before the next frame is composed. Previously the
		// unified path waited for a presenter FlushEffect, so a resize detected
		// mid-stream reflowed the retained tail at the old width and then again
		// at the new one (visible duplicated/interleaved content).
		if geometryProbed {
			if c.unifiedRendererEnabledLocked() {
				// This runs under c.mu on a producer goroutine, so the post must
				// be non-blocking: a full actor mailbox must never park a
				// producer that the reducer may need to acquire c.mu from.
				c.tryReportMeasuredSurfaceGeometryLocked()
			} else {
				c.reportMeasuredSurfaceGeometryLocked()
			}
			if c.unifiedRendererEnabledLocked() && sizeChanged {
				// The Resize barrier will reflow the retained source under the
				// new geometry. Reflowing now would use the stale AppState
				// width, so leave this frame to the barrier effect.
				return false, true
			}
		}
		// Recompute after a probe may have applied a new scroll-region width.
		width = c.currentStreamEmitWidthLocked()
		softNeedsReflow = c.softEmittedSourceEnd > c.softEmittedSourceStart &&
			len(c.softEmittedLines) > 0 &&
			c.softEmittedWidth > 0 &&
			c.softEmittedWidth != width
	}
	if !sizeChanged && !softNeedsReflow {
		return false, false
	}
	c.refreshActiveStreamViewportLocked()
	return true, false
}

func (c *chatInteractionCoordinator) syncActiveBandLinesLocked(frame []render.Line) {
	if !c.surfaceOutputActiveLocked() {
		return
	}
	if strings.TrimSpace((render.PlainBackend{}).Render(render.LinesDoc(frame...))) == "" {
		c.surface.ClearActiveBand()
		return
	}
	c.surface.SetActiveBandStyled(frame)
}

func (c *chatInteractionCoordinator) clearActiveBandLocked() {
	if c == nil || c.surface == nil {
		return
	}
	c.surface.ClearActiveBand()
}

// RefreshActiveStreamViewport requests a geometry barrier after resize/theme
// changes. The reducer owns the terminal probe, source-backed reflow and
// repaint as one ordered legacy-adapter action; callers retain the historical
// synchronous completion contract by waiting for that action to settle.
func (c *chatInteractionCoordinator) RefreshActiveStreamViewport() {
	if c == nil {
		return
	}
	c.mu.Lock()
	unified := c.unifiedRenderer
	c.mu.Unlock()
	if unified {
		_ = c.postUIAction(ui.SetThemeContextAction{Theme: ui.CurrentThemeContext()})
	}
	// A zero-value Resize is a pure ordering barrier: it carries no dimensions
	// (the reducer only accepts positive width/height) and exists to serialize
	// the probe/reflow against stream paints. In unified mode the measured size
	// is published by the presenter's own probe on the following frame
	// request, which keeps AppState.Geometry the single authority.
	if c.postUIAction(ui.Resize{}) {
		if !c.waitUIActorIdleBounded("RefreshActiveStreamViewport") {
			return
		}
		c.RequestUnifiedFrame()
		return
	}
	c.refreshActiveStreamViewportNow()
	c.RequestUnifiedFrame()
}

// refreshActiveStreamViewportNow is the reducer-side implementation of
// RefreshActiveStreamViewport. It must not be called by a normal producer.
// Source-backed reflow order:
//  1. probe terminal geometry (production resize entry also runs this via paint)
//  2. rewrite the soft committed tail still at the output bottom
//  3. rebuild the still-pending stable queue from source offsets
//  4. resize ActiveBand and re-cut newly stable content for the new geometry
func (c *chatInteractionCoordinator) refreshActiveStreamViewportNow() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.surfaceOutputActiveLocked() {
		// 显式刷新走几何门面（L5-2 Batch A D2-a ①）；minInterval=0 强制探针。
		if port := c.geometrySync; port != nil {
			_, _ = port.RequestGeometrySync(0)
		}
		// Unified: the probe refreshes the cache for the presenter's next
		// geometry publication; only legacy reports the measurement directly.
		if !c.unifiedRendererEnabledLocked() {
			c.reportMeasuredSurfaceGeometryLocked()
		}
	}
	if c.activeStream == nil || !c.activeStream.Active() {
		return
	}
	c.refreshActiveStreamViewportLocked()
	// Bypass maybeRefreshStreamGeometryLocked re-entry: geometry was just
	// synced and soft reflow already ran above.
	c.syncActiveStreamViewportLocked()
	frame, changed := c.activeStream.PaintLines(time.Now(), true)
	if c.surfaceOutputActiveLocked() {
		c.syncActiveBandLinesLocked(frame)
		c.scheduleActiveStreamFrameLocked()
	}
	// Resize can leave the model frame equal while the physical band still needs
	// a repaint for the new geometry.
	if c.surfaceOutputActiveLocked() && !changed {
		c.surface.RefreshActiveBand()
	}
}

// reportMeasuredSurfaceGeometryLocked sends the result of a completed legacy
// surface probe back through the actor as a barrier. It never asks the surface
// to probe, and therefore cannot make AppState/Layout depend on a surface read.
// Callers already hold c.mu; PostFollowup avoids blocking the reducer on its
// own bounded external mailbox.
func (c *chatInteractionCoordinator) reportMeasuredSurfaceGeometryLocked() {
	if c == nil || c.surface == nil {
		return
	}
	width, height, ok := c.surface.MeasuredGeometry()
	if !ok {
		return
	}
	_ = c.postCausalUIAction(ui.Resize{Width: width, Height: height, Applied: true})
}

// tryReportMeasuredSurfaceGeometryLocked is the non-blocking variant for
// producer-side call sites that already hold c.mu. A full mailbox must not park
// such a producer; the next paint/probe retries the same measurement.
func (c *chatInteractionCoordinator) tryReportMeasuredSurfaceGeometryLocked() {
	if c == nil || c.surface == nil {
		return
	}
	width, height, ok := c.surface.MeasuredGeometry()
	if !ok {
		return
	}
	actor := c.ensureUIActor()
	if actor == nil {
		return
	}
	// Dedup against reducer-authoritative geometry: an unchanged size must not
	// advance the layout generation, or every queued history effect would be
	// invalidated for nothing.
	if geometry := actor.Geometry(); geometry.Width == width && geometry.Height == height {
		return
	}
	_ = actor.TryPost(ui.Resize{Width: width, Height: height, Applied: true})
}

// ActiveBandWidth 是几何门面的读侧入口（L5-2 Batch A D2-a ①）：surface 未
// 挂载 / 门面未注入时返回 0，调用方回落到全局终端探针（与迁移前直读
// session.Surface 的降级路径一致）。
func (c *chatInteractionCoordinator) ActiveBandWidth() int {
	if c == nil || c.geometrySync == nil {
		return 0
	}
	return c.geometrySync.ActiveBandWidth()
}

// refreshActiveStreamViewportLocked runs soft reflow + stable queue rebuild +
// ActiveBand resize under the coordinator lock. Callers must already hold c.mu
// and must have refreshed surface geometry when a live surface is attached.
func (c *chatInteractionCoordinator) refreshActiveStreamViewportLocked() {
	if c == nil || c.activeStream == nil || !c.activeStream.Active() {
		return
	}
	asMarkdown := c.streamMode == assistantStreamModeMarkdown
	c.syncFormatterWidthLocked()
	c.reflowSoftEmittedTailLocked()
	c.rebuildPendingStableCommitLocked(asMarkdown)
	width, rows := c.currentStreamEmitWidthLocked(), ui.ActiveBandRows(ui.GetTerminalHeight())
	if viewport := c.activeBandViewport(); viewport.Unified() || c.surfaceOutputActiveLocked() {
		if w, r := viewport.ViewportSize(); w > 0 {
			width = w
			if r > 0 {
				rows = r
			}
		}
	}
	c.activeStream.Resize(width, rows)
	_ = c.commitActiveStableScrollbackLocked(asMarkdown)
}

func (c *chatInteractionCoordinator) resetReasoningLocked() {
	c.reasoningActive = false
	c.reasoningRendered = false
	c.reasoningMarkdownMode = false
	// After finalize the terminal is already on a new row (end-reasoning line).
	// Keep true so a later reopen never confuses zero-value false with mid-line.
	c.reasoningTrailingLF = true
	c.reasoningMeta = ""
	c.reasoningBuffer.Reset()
	if !c.thinkingActive && !c.streamingActive {
		c.updateSurfaceStatusLocked(c.currentSurfaceStateLocked())
	}
}

func (c *chatInteractionCoordinator) writeCompleteBlockLocked(rendered string, gap blockGap, meta boundary.CellMeta) {
	if strings.TrimSpace(rendered) == "" {
		return
	}
	// Pre-styled blocks (assistant/user/error/supplement) may contain internal
	// newlines. Normalize into writeLine-ready rows first so CR/terminators are
	// stripped the same way as the stream path. Cross-block separation is an
	// explicit caller decision (gap); completeBlockOutput must never invent a
	// blank into already-rendered history.
	lines := normalizeWriteLines(rendered)
	if len(lines) == 0 {
		return
	}
	c.writeRowsLocked(lines, gap, meta)
}

// commitHistoryCellLocked writes a history cell's rendered rows as one atomic
// complete block with the given leading gap. It is the cell-model commit seam
// (P4.1): callers build a typed historyCell (retained source) instead of
// pre-joining a string, so later sub-steps can reuse the same source for resize
// reflow. The rows are already normalizeWriteLines-ready, so this matches the
// legacy writeCompleteBlockLocked pipeline (normalize -> writeRowsLocked).
func (c *chatInteractionCoordinator) commitHistoryCellLocked(cell historyCell, gap blockGap, meta boundary.CellMeta) {
	if c == nil || cell == nil {
		return
	}
	if c.unifiedRenderer {
		// The canonical Scene cell has already been submitted by the caller or
		// its runtime event. Do not mirror it into historyWindow: the reducer's
		// HistoryEffectQueue owns the only history handoff for this session.
		c.markBlockCommittedLocked(meta)
		return
	}
	// plumb real width for owned viewport (P5.5 resize reflow): pre-wrapped
	// cell lines are consumed by the backend, so no immediate-mode padding.
	width := c.currentStreamEmitWidthLocked()
	c.writeRowsLocked(cell.DisplayLines(width), gap, meta)
}

func (c *chatInteractionCoordinator) shouldAdvanceAfterPromptLocked() bool {
	if c == nil {
		return false
	}
	if c.promptAdvanceFn != nil {
		return c.promptAdvanceFn()
	}
	if c.writer != os.Stdout {
		return true
	}
	stdinInfo, err := os.Stdin.Stat()
	if err == nil && stdinInfo.Mode()&os.ModeCharDevice == 0 {
		return true
	}
	stdoutInfo, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return stdoutInfo.Mode()&os.ModeCharDevice == 0
}

// writeIndentedStreamingDeltaLocked writes a streaming delta with per-line
// prefixes. The very first visible line uses firstLine (assistant event blocks
// carry the "• " stream marker there); every following line uses indent
// (the marker's display-width gutter). Pass firstLine == "" to indent every
// line uniformly (reasoning blocks keep their legacy look).
func (c *chatInteractionCoordinator) writeIndentedStreamingDeltaLocked(delta, firstLine, indent string, rendered *bool, trailingLF *bool) {
	if delta == "" {
		return
	}
	delta = ui.SanitizeTerminalText(delta)
	atLineStart := !*rendered || *trailingLF
	var builder strings.Builder
	builder.Grow(len(delta) + len(indent)*2)
	for _, r := range []rune(delta) {
		if atLineStart && r != '\n' {
			if !*rendered && firstLine != "" {
				builder.WriteString(firstLine)
			} else {
				builder.WriteString(indent)
			}
			atLineStart = false
			*rendered = true
		}
		builder.WriteRune(r)
		if r == '\n' {
			atLineStart = true
		}
	}
	*trailingLF = atLineStart
	if !*rendered && delta != "" {
		*rendered = true
	}
	// 增量写出即"流式块在视觉上已存在"：打断后紧接的独立块（tool_result
	// 等经 beginMessageLocked 插入）由增量行提供分隔，不再重复写 gap
	// （旧 completeBlockOutput=false 的等价显式化；INV-GAP-03 打断补偿）。
	c.gapPreWritten = true
	c.writeStreamingDeltaLocked(builder.String())
}

func (c *chatInteractionCoordinator) writeStreamingDeltaLocked(delta string) {
	if delta == "" {
		return
	}
	if c.writeSurfaceOutputTextLocked(delta) {
		return
	}
	if c.writer != os.Stdout || c.streamRuneDelay <= 0 {
		c.writeTextLocked(delta)
		return
	}
	runes := []rune(delta)
	if len(runes) <= 1 {
		c.writeTextLocked(delta)
		return
	}
	delay := c.streamRuneDelay
	if c.maxChunkDelay > 0 {
		maxPerRune := c.maxChunkDelay / time.Duration(len(runes))
		if maxPerRune > 0 && maxPerRune < delay {
			delay = maxPerRune
		}
	}
	if delay <= 0 {
		c.writeTextLocked(delta)
		return
	}
	for _, r := range runes {
		c.writeTextLocked(string(r))
		time.Sleep(delay)
	}
}

type assistantStreamMode int

const (
	assistantStreamModeUnknown assistantStreamMode = iota
	assistantStreamModeText
	assistantStreamModeMarkdown
)

func looksLikeStreamingMarkdown(content string) bool {
	if strings.TrimSpace(content) == "" {
		return false
	}
	if strings.Contains(content, "```") || strings.Contains(content, "**") || strings.Count(content, "`") >= 2 {
		return true
	}
	for _, line := range strings.Split(content, "\n") {
		if isStreamingMarkdownLine(strings.TrimLeft(line, " \t")) {
			return true
		}
	}
	return false
}

func looksLikeStreamingMarkdownLead(content string) bool {
	if strings.TrimSpace(content) == "" {
		return false
	}
	for _, line := range strings.Split(content, "\n") {
		if isStreamingMarkdownLeadLine(strings.TrimLeft(line, " \t")) {
			return true
		}
	}
	return false
}

func isStreamingMarkdownLine(trimmed string) bool {
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "# ") || strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "### ") {
		return true
	}
	if strings.HasPrefix(trimmed, "> ") || strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
		return true
	}
	if isStreamingOrderedListLine(trimmed) {
		return true
	}
	return strings.HasPrefix(trimmed, "|") && strings.HasSuffix(strings.TrimSpace(trimmed), "|")
}

func isStreamingMarkdownLeadLine(trimmed string) bool {
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ">") {
		return true
	}
	if strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "*") || strings.HasPrefix(trimmed, "`") || strings.HasPrefix(trimmed, "|") {
		return true
	}
	return isStreamingOrderedListLeadLine(trimmed)
}

func isStreamingOrderedListLine(trimmed string) bool {
	dot := orderedListDotIndex(trimmed)
	return dot > 0 && dot+1 < len(trimmed) && (trimmed[dot+1] == ' ' || trimmed[dot+1] == '\t')
}

func isStreamingOrderedListLeadLine(trimmed string) bool {
	dot := orderedListDotIndex(trimmed)
	if dot <= 0 {
		return false
	}
	return dot+1 == len(trimmed) || trimmed[dot+1] == ' ' || trimmed[dot+1] == '\t'
}

func orderedListDotIndex(trimmed string) int {
	i := 0
	for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' {
		i++
	}
	if i == 0 || i >= len(trimmed) || trimmed[i] != '.' {
		return -1
	}
	return i
}

func shouldStartTextStreaming(content string) bool {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return false
	}
	if strings.ContainsAny(trimmed, ".!?。！？") {
		return true
	}
	return len([]rune(trimmed)) >= 32
}

func (c *chatInteractionCoordinator) SchedulePromptRedraw() {
	if c == nil || c.session == nil || c.session.NoInteractive || c.session.JSONOutput {
		return
	}
	c.mu.Lock()
	if c.shutdown {
		c.mu.Unlock()
		return
	}
	c.promptSeq++
	seq := c.promptSeq
	delay := c.promptDelay
	c.mu.Unlock()

	// Phase 1（IR-11）：回调只投递 action，绘制移入 reducer
	// （paintScheduledPromptFrame，chat_ui_actor.go）。
	c.scheduleRenderIntent(renderengine.FrameKeyPrompt, "prompt", delay, func() {
		c.postScheduledUIAction(ui.Timer{Key: renderengine.FrameKeyPrompt, Generation: seq})
	})
}
