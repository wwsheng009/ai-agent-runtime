package commands

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/formatter"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/cell"
	uidiff "github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/diff"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/render"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/render/encoding"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/scene"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/style"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/approvalexplain"
	"github.com/wwsheng009/ai-agent-runtime/internal/cacheanalytics"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimeobserve"
	"github.com/wwsheng009/ai-agent-runtime/internal/shellrisk"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolprotocol"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type chatRuntimeEventBridge struct {
	session *ChatSession
	// sceneTrimPolicy 是 T6 scene 层窗口化策略（默认 nil = 不裁剪，行为与引入前一致）。
	sceneTrimPolicy   *bridgeSceneTrimPolicy
	primarySessionMu  sync.RWMutex
	primarySessionID  string
	compactEchoWindow int // guarded by primarySessionMu, scoped to primarySessionID
	startOnce         sync.Once
	// shutdownOnce / stopCh / eventBusUnsubscribe 构成 bridge 的显式生命周期
	// 终点。此前 worker goroutine（for range eventQueue）与 EventBus 全量订阅
	// 只进不出：生产代码从不 close eventQueue、Subscribe
	// 的句柄被丢弃，会话被替换/丢弃（/new、/resume、ACP session/close、
	// headless 一次性会话）后，旧 bridge 的 goroutine 仍活着，且共享总线上
	// 的每一条事件（含最热的流式 delta）都会永远扇出给它 —— goroutine 泄漏
	// 叠加每事件的无谓扇出。stopCh 用 close 广播、select 退出 run，避免
	// send-on-closed panic；退订句柄由 start 记录、Shutdown 消费。
	shutdownOnce sync.Once
	stopCh       chan struct{}
	// workerDone 在 run() 返回时关闭：测试（以及未来需要有界 join 的调用方）
	// 用它确定性等待 worker goroutine 退出，而不是数 NumGoroutine。
	workerDone chan struct{}
	// eventBusMu 保护 eventBusUnsubscribe 的注册/消费窗口，防止 start 与
	// Shutdown 并发时退订句柄丢失（start 完成 Subscribe 之前 Shutdown 读到
	// nil 会漏退订）。
	eventBusMu          sync.Mutex
	eventBusUnsubscribe runtimeevents.Unsubscribe
	// replayOnce 只保护会话加载的事件日志重放。它与 startOnce（EventBus 订阅 /
	// 事件队列 worker）分开：重放不依赖 runtime host，而能力面在首帧之后才异步
	// 挂载。绑在 host 守卫后面会让重放推迟到首个 turn（见 start 的说明）。
	replayOnce          sync.Once
	processorOnce       sync.Once
	eventQueue          chan chatRuntimeQueuedEvent
	eventQueueMu        sync.Mutex
	eventQueueCond      *sync.Cond
	eventQueueBytes     int64
	eventQueueByteLimit int64
	// uiActionPostTimeout is the effective bounded wait for UI actor mailbox
	// admission. Zero falls back to uiActionPostBudget; tests may shorten it
	// to exercise the stall path without sleeping for the full budget.
	uiActionPostTimeout time.Duration
	// P1-10：迟到/被拒事件的 debug 落盘限频状态。payload json.Marshal +
	// 同步 debug 文件写在事件洪峰（turn 边界错乱/子代理风暴/邮箱停滞）下
	// 会放大停滞；限频为每秒至多一条，被限流条目计入 suppressed_total。
	lateDebugLastWriteNano   atomic.Int64
	lateDebugSuppressedTotal atomic.Uint64
	// streamMu guards the single ordered backlog shared by every event family:
	// streaming deltas, coalescible latest-wins events and ordered/critical
	// events all retain FIFO order here, and nothing may bypass a non-empty
	// backlog into eventQueue. A slow UI consumer therefore degrades to
	// bounded, in-order backlog growth instead of blocking the LLM stream
	// callback or reordering the live display (回放正确不能替代实时正确).
	streamMu            sync.Mutex
	backlog             []*chatRuntimeQueuedEvent
	backlogBytes        int64
	backlogIndex        map[string]*chatRuntimeQueuedEvent // coalescible latest-wins 槽位
	streamWorkerRunning bool
	// streamWriteInFlight is true while run() is handling a mergeable stream
	// event (its write has started and not returned). Publishers must keep
	// coalescing into the ordered backlog during this window, and the backlog
	// worker must not promote a stream head out of it: the backlog is the only
	// merge surface, so promoting during an in-flight write would split one
	// stall into several small redraws. Unlike queue-byte accounting this flag
	// is exact for harnesses that consume the queue manually.
	streamWriteInFlight         bool
	backlogMerged               uint64
	backlogEvicted              uint64
	backlogDropped              uint64
	backlogDroppedByClass       map[chatEventClass]uint64
	backlogDroppedByType        map[string]uint64
	backlogEvictedByType        map[string]uint64
	backlogPeakPending          int
	backlogPeakBytes            int64
	backlogCriticalRetained     uint64
	backlogCriticalPeak         uint64
	streamRetainedEvents        uint64
	streamRetainedBytes         uint64
	streamDroppedEvents         uint64
	streamDroppedBytes          uint64
	streamRetainedByType        map[string]uint64
	streamDroppedByType         map[string]uint64
	streamOverflowLogMu         sync.Mutex
	streamOverflowLogCount      uint64
	streamOverflowLogSuppressed uint64
	runMu                       sync.Mutex
	logMu                       sync.Mutex
	renderMu                    sync.Mutex
	progressMu                  sync.Mutex
	runErr                      error
	// lateDropMu / lateDropStats 记录被围栏或归属守卫拒绝的 UI 动作（诊断用：
	// 围栏此前只写 debug 日志，"等待态没有 run"的撕裂不可观测）。
	lateDropMu sync.Mutex
	// lateDropStats 是事件桥单点 drop 遥测（§4 行 14 合并）：累计计数 +
	// 已上报水位（Reported*，EndRun 只上报增量，避免同一批拒绝被每轮重复累加）。
	lateDropStats   chatRuntimeLateDropStats
	rendered        map[string]struct{}
	historySeedSeen map[string]struct{}
	// historySeedClaimedItems / historySeedItemByIdentity / historySeedFrontItemID
	// 是「按页增量装载」（resume 历史逐页读取 → 逐页绘制）的账本，与
	// historySeedSeen 一样由 renderMu 保护：
	//   - claimed：已经被某次 seed 认领的 Scene item，跨页匹配时不得再匹配，
	//     否则同内容的另一条真实消息会被误判为「已表达」而丢弃；
	//   - itemByIdentity：unit identity → item 身份，重复命中（幂等重放）时
	//     仍能把插入游标推进到该单元格；
	//   - front：canonical 区域最早的 item，更早的页插到它之前。
	historySeedClaimedItems   map[string]struct{}
	historySeedItemByIdentity map[string]string
	historySeedFrontItemID    string
	approvalGrants            map[string]time.Time
	permissionHintShown       bool
	// headlessQuestionErr keeps the last transport error of the headless
	// question hook so the fail-closed message can explain why the panel did
	// not answer (guarded by renderMu).
	headlessQuestionErr             string
	priorityTranscriptTarget        chatRuntimePriorityTranscriptTarget
	renderedAssistantDelta          bool
	renderedAssistantDeltaFinalized bool
	renderedAssistantDeltaContent   strings.Builder
	renderedAssistantDeltaDigest    [sha256.Size]byte
	renderedAssistantDeltaLength    int
	renderedAssistantFinal          bool
	renderedAssistantFinalDigest    [sha256.Size]byte
	renderedAssistantFinalLength    int
	reasoningRenderStates           map[string]*chatReasoningRenderState
	reasoningRequestAliases         map[string]string
	reasoningLatestByScope          map[string]string
	activeReasoningRequestKey       string
	runStarted                      bool
	runActive                       bool
	runEpoch                        uint64
	// Internal run completion state is protected by renderMu. Its composer
	// sequence fences EndRun and late terminal events against a newer run.
	// 不经过前台 CompleteWaiting；只有其 session_end 明确标记 turn_phase=
	// finalized 且成功时，EndRun 才能发布 "Worked for"。
	runKind                    chatRunKind
	internalRunFinalizedTurnID string
	internalRunStatusSeq       uint64
	internalRunStartedAt       time.Time
	internalRunElapsed         time.Duration
	logicalTurnClockID         string
	logicalTurnStartedAt       time.Time
	// runState 是 run 生命周期的显式投影（见 chatRunState）：runEpoch==0 既表示
	// "本会话尚未开启任何 run"，又被围栏当作"无效"哨兵，late-drop 归因必须区分
	// 二者。用原子存储，使 recordLateRuntimeDrop 等热路径无需取 renderMu
	//（该函数存在重入风险，见其注释）。
	runState     atomic.Int32
	activeTurnID string
	// lastClosedTurnID 记录最近一次 EndRun 关闭的轮身份（activeTurnID，
	// 空则回退 executorTurnID）。运行时的终稿/收尾事件可能在 executor
	// 返回、EndRun 结算之后才发布（2026-10-04 现场：EndRun 18:57:03
	// 结算完成，final assistant_message + session_end 在 18:57:05-06
	// 才入桥，被 ownership 守卫整批丢弃，页面看不到终稿）。非空时只对
	// 本轮的终态事件（终稿/会话收尾）放行；BeginRun、收养新轮或收尾边
	// 被消费后清空。
	lastClosedTurnID string
	// adoptedTurnID marks a primary turn that this bridge auto-adopted from
	// the event stream (session_start opens / session_end closes) because the
	// submitting side (sidecar/background auto-recovery wake turns) never
	// called BeginRun. Empty means no adopted run is open.
	adoptedTurnID               string
	adoptedRunEpoch             uint64 // runEpoch captured at adopt time
	executorTurnID              string
	activeAssistantStreamID     string
	assistantStreams            map[string]*chatAssistantStreamState
	retiredAssistantStreams     map[string]struct{}
	retiredTurnIDs              map[string]struct{}
	retiredTurnOrder            []string
	acceptedAssistantFinalTurns map[string]struct{}
	finalAssistantTurns         map[string]struct{}
	nextRunPrompt               string
	activeRunPrompt             string
	requestLogState             map[string]*chatRuntimeRequestLogState
	traceLatestRequestKey       map[string]string
	latestRequestKey            string
	loggedToolCalls             map[string]struct{}
	loggedToolResults           map[string]struct{}
	toolCallStartedAt           map[string]time.Time
	toolExecutionCalls          []aicliToolExecutionCallSummary
	toolSummaryLogged           bool
	enqueuedEvents              uint64
	processedEvents             uint64
	// classifyMode selects the event-classification behaviour
	// (AICLI_EVENT_BRIDGE_CLASSIFY=off|observe|enforce); see
	// chatEventBridgeClassifyModeFromEnv.
	classifyMode chatEventClassifyMode
	// criticalAtShutdown / eventBridgeDegraded are guarded by progressMu:
	// they summarize a run that ended while critical events were still
	// retained in the ordered backlog (never silently lost).
	criticalAtShutdown  uint64
	eventBridgeDegraded bool
	// resumeTurnID 由 renderMu 保护：提问回答发生在已终结的 run 之后时，
	// 记录「运行时即将继续」的那个挂起轮 id，供
	// maybeAdoptResumedPrimaryTurn 在续跑事件到达时复活该轮的渲染上下文
	// （见 expectResumedTurnAfterAnswer）。空值表示当前没有待恢复轮。
	resumeTurnID string
	// degradation 是给 TUI 状态行读取的无锁降级摘要（§6.2 第 3 条">降级对用户
	// 可见"）：写者持 deferredMu 发布，读者（动态状态行）只做 atomic.Load，
	// 绝不触碰桥的互斥量，因此不会引入新的阻塞点或锁序反转。
	degradation            atomic.Pointer[chatEventBridgeDegradation]
	degradationPublishedAt atomic.Int64
	// turnBudget 是给 TUI 状态行读取的无锁 turn 预算水位快照
	// （docs/plan/ui-event-bridge-drop-hardening.md §6.4 落点 B）：agent 循环在
	// 跨过 80% 水位时发出 agent.turn.budget_warning（携带 turn_budget_line），
	// 桥只把它镜像成"本 run 可见进度"，不参与任何业务判决，也不回写模型。
	// BeginRunKind 清空上一轮的值，保证状态行不会把上一轮的水位带进新一轮。
	turnBudget  atomic.Pointer[chatEventBridgeTurnBudget]
	askApproval func(*runtimechat.ApprovalRequest, []string) (chatApprovalAnswer, error)
	askQuestion func(prompt string, suggestions []string, required bool) (string, error)
	// askQuestionHeadless answers ask_user_question prompts in --no-interactive
	// runs (ACP clients, exec answer injection). When it is nil, or when it
	// reports that no panel is available, the run keeps the historical
	// fail-closed behavior instead of silently inventing an answer.
	askQuestionHeadless func(prompt string, suggestions []string, required bool) (string, error)
	approveTool         func(ctx context.Context, sessionID, requestID string, allow bool, feedback, rememberScope string) error
	// explainApproval 是 [6]「解释这次调用」的可选钩子：runtime-server 宿主注入
	// 只读解释端点调用；nil = 本地模式（只有规则解释 + 降级说明，不发网络请求）。
	explainApproval approvalExplainHook
	answerQuestion  func(ctx context.Context, sessionID, questionID, answer string) error
	// preferInteractiveApprovals keeps NoInteractive headless hosts (ACP stdio)
	// from auto-denying tools so askApproval can RPC to an external client.
	preferInteractiveApprovals bool
	writeLine                  func(string)
	writeDocument              func(render.Document) bool
	writeDelta                 func(string)
	finalizeDelta              func()
	completeDelta              func(string) bool
	writeReasoningDelta        func(*runtimetypes.ReasoningBlock)
	finalizeReasoning          func()
	completeReasoning          func(*runtimetypes.ReasoningBlock) bool
	renderResponse             func(string)
	writePrompt                func()
	renderEncoder              *encoding.EventEncoder // 统一渲染编码器（双跑模式数据面）
	renderScene                *scene.TuiScene        // 统一渲染 Scene（P3：ChangeSet 消费端）
	renderMapper               *scene.ChangeSetMapper // 绑定 renderScene 的映射器（有状态，复用）
	sceneMu                    sync.RWMutex           // 保护 renderScene/renderMapper 与 scene 统计
	sceneApplyFailures         uint64                 // ChangeSet 映射/提交失败次数（诊断）
	sceneLastError             string                 // 最近一次映射失败原因（诊断）
	scenePresenterMode         bool                   // AICLI_SCENE_PRESENTER=1：完整块可见行以 Scene 投影为权威（P3 切换）
	interactionAnchorMu        sync.Mutex
	interactionAnchor          *encoding.Tail // 最近一次用户交互触发时刻的模型尾部锚点（§5.5）
	interactionAnchorAt        time.Time
	interactionAnchorSource    string
	interactionAnchorCount     uint64
	// pendingInteraction 是"本次交互命令尚未消费"的标记：recordInteractionAnchor
	// 设置，RenderCommandDocument 提交点经 submitCommandResult 消费（转
	// 交互锚定注入）；无 cell 输出的 legacy 路径在命令返回前显式清除，
	// 防止残留污染下一条普通命令（见 chat_debug_archive.go / chat_model_command.go）。
	pendingInteractionSource string
	pendingInteractionTail   *encoding.Tail
	eventLogMu               sync.Mutex
	eventLogPathOverride     string // 测试注入：覆盖日志文件路径
	eventLogCount            uint64 // 已写入事件数
	eventLogReplayed         uint64 // 启动时重放事件数
	eventLogFailures         uint64 // 写入/重放失败次数
	// eventLogCompactViewSkipped 记录本次装载是否因 compact 后视图跳过了
	// 事件日志全量重放（replaySessionLoadLogOnce 的 P0 快路径）。仅供
	// /debug 归因展示；不影响 Failures / Replayed 的语义。
	eventLogCompactViewSkipped bool
	// L1.1 恢复重放便宜路径的观测计数（设计/不变量见 chat_eventlog_trim.go）：
	// 跳过 ≠ 失败，eventLogFailures 语义不变，这几项只用于归因与 A/B 对照。
	eventLogTrimmed       uint64 // Tier A 白名单：跳过解析的行数（Encode 仍逐条调用）
	eventLogCheapProgress uint64 // tool.progress 走便宜解析的行数
	eventLogCheapStarted  uint64 // llm.request.started 走便宜解析的行数（L1.2）
	eventLogCheapFallback uint64 // 便宜解析在 apply 期回落全量解码的次数
	eventLogDirEnsured    bool   // 会话 events/ 目录已确保存在（惰性 MkdirAll）
	// P3（实测热点，docs/plan/aicli-stream-pipeline-performance-audit-and-
	// optimization-plan-20261011.md §9.8）：runtime-events.jsonl 的写入移出
	// 调用方 goroutine——delta 流时代每事件 open→append→close（外加每事件
	// os.Stat 的路径解析）占流式 CPU ~15% 且在 reducer 临界区内。进程级
	// 单一 journal writer（按路径切换文件，空闲自动关句柄）+ 有界队列 +
	// 周期 flush；崩溃丢失窗口 ≤ flush 周期。
	eventLogResolvedPath string
	eventLogDropped      uint64 // 队列满时的丢弃计数（journal 为重放缓存，可丢）
	// eventLogSinkOverride 是测试注入缝：非 nil 时同步/异步两条落盘路径都把
	// 行交给它（不再进入进程级 journal）。并行测试共享 journal 写者，文件级
	// 断言会被其它测试干扰；P4 合并契约用本缝在进程内截获行流断言。
	eventLogSinkOverride func(line []byte)
	// transcriptFile / transcriptSinkOverride 是 --transcript-file 的语义
	// transcript：非空路径时把可读条目（用户输入/回复/命令输出/错误/工具行）
	// best-effort 写入该文件；测试经 sink 缝在进程内截获（不共享 journal）。
	transcriptFile         string
	transcriptSinkOverride func(text string)
	// P4（2026-10-14 实测：reasoning 逐增量事件占 runtime-events.jsonl 体积
	// ~86%，2937 条/2.1MB，单条 payload 里五组重复 ID 约占六成）：journal 落盘
	// 侧的 delta 合并缓冲。按流身份（type+stream_id）累积 append 文本，达到
	// chatEventLogDeltaMergeBytes 后把多条增量合成一行（文本拼接、保留末条
	// envelope/sequence，additive `merged_chunks`）；未达阈值的流在 flush 时
	// 按原始行逐条落盘，小流行为与逐条落盘逐字节一致（live 渲染路径不受影响，
	// 只作用于 journal 重放缓存）。
	eventLogDeltaMu         sync.Mutex
	eventLogDeltaPending    map[string]*chatEventLogPendingDelta
	eventLogDeltaMergedRows uint64

	// 渲染层双跑文本对照（切片 9）：coordinator 每个完整块提交后调用
	// checkTextParity，把旧路径实际写出的行序列与 Scene 快照 RenderText
	// 的对应片段逐行对照。只读旁路审计（不改变任何输出行为），统计供
	// /debug 审计段展示。
	textParityMu      sync.Mutex
	textParityBlocks  uint64 // 已对照的完整块数
	textParityMatched uint64 // 与 Scene 一致的块数
	textParityMissed  uint64 // 不一致/无法对照的块数
	textParityLastErr string // 最近一次不一致详情
	textParityCell    int    // 已对照的 Scene cell 数（每完整块对应一个 cell）
	// 错位自愈状态：游标停在原 cell 时，后续每个块都会与同一 cell 重复对照，
	// 既不推进也不产生新信息（生产会话中表现为"永久错位 + 每块一次整快照
	// 分组"）。连续同一 cell mismatch 达 chatTextParityStuckTolerance 后按
	// chatTextParityResyncLookahead 窗口前向重对齐或跳过，保证游标前进。
	textParityStuckCell  int    // 最近连续 mismatch 的 cell 索引
	textParityStuckCount uint64 // 该 cell 上连续 mismatch 的块数
	textParityResyncs    uint64 // 窗口内前向重对齐成功的次数
	textParitySkips      uint64 // 窗口内无匹配、跳过 cell 保前进的次数
}

type chatRuntimeQueuedEvent struct {
	event runtimeevents.Event
	size  int64
	epoch uint64
	// queuedAt is set when an event first enters the ordered backlog. It is
	// retained across coalescing so diagnostics can report the oldest pending
	// age without consulting the event payload.
	queuedAt time.Time
	// key is the latest-wins identity of a coalescible event (empty for
	// events that must keep their own slot). Set when the event is deferred
	// into the ordered backlog; it is what makes in-place merging possible.
	key string
	// stampAtAdmission marks non-streaming entries whose epoch must be stamped
	// when the entry actually reaches the bounded queue: backlog delivery may
	// legitimately cross a run boundary (terminal/control events)。流式 delta
	// 保持 ingress 时刻的 epoch——旧 run 的残留 delta 必须在消费端被拒绝，
	// 不能被延迟投递"漂白"进新 run。
	stampAtAdmission bool
	// streamAcc 是 P0-3 的合并累积器（docs/plan/aicli-stream-pipeline-
	// performance-audit-and-optimization-plan-20261011.md）：相邻同流 delta
	// 折叠时只把新增量 append 进字节缓冲，槽位 payload 的文本键保持首块旧值；
	// 成功投递时才把累积文本物化进**投递副本的独立 payload map**（见
	// tryDeliverBacklogHeadLocked）。原实现每次合并把已累积全串 + 新增量
	// 重新拼接一个新 string（不可变），总长 L 的槽位需 O(k×L) 拷贝，且全部
	// 发生在持有 streamMu 的 LLM 回调 goroutine 上。nil=槽位从未合并过，
	// payload 即权威文本。
	streamAcc *chatStreamAccumulator
}

// chatStreamAccumulator 累积一个 backlog 槽位的流文本。fold 的分支语义与
// mergeStreamEvents 逐条对应——后者已重构为本结构的纯函数包装（测试直接
// 构造调用），两处不得独立演进。
type chatStreamAccumulator struct {
	key  string
	text []byte
}

func newChatStreamAccumulator(event runtimeevents.Event) *chatStreamAccumulator {
	return &chatStreamAccumulator{
		key:  chatStreamMergePayloadKey(event.Type),
		text: []byte(streamEventText(event)),
	}
}

// chatStreamMergePayloadKey 返回该流家族合并文本落 payload 的键：assistant
// 正文合并写 "delta"，reasoning 合并写 "text"（与 mergeStreamEvents 原行为
// 一致，即使槽位文本最初来自 summary/嵌套 reasoning 块也物化到 "text"）。
func chatStreamMergePayloadKey(eventType string) string {
	if assistantStreamAliasType(eventType) == runtimechat.EventAssistantReasoning {
		return "text"
	}
	return "delta"
}

func (acc *chatStreamAccumulator) append(text string) {
	if text == "" {
		return
	}
	acc.text = append(acc.text, text...)
}

func (acc *chatStreamAccumulator) replace(text string) {
	acc.text = append(acc.text[:0], text...)
}

func (acc *chatStreamAccumulator) view() string {
	return string(acc.text)
}

// foldStreamEvent 把 incoming 折叠进槽位累积器。前置条件：槽位与 incoming
// 同流家族（appendBacklogSlotLocked 的 identity/contiguous 判据保证）且
// incoming 携带非空文本、槽位累积器已初始化。
func (q *chatRuntimeQueuedEvent) foldStreamEvent(incoming runtimeevents.Event) {
	acc := q.streamAcc
	if acc == nil {
		return
	}
	incomingText := streamEventText(incoming)
	switch assistantStreamAliasType(q.event.Type) {
	case runtimechat.EventAssistantReasoning:
		aSeq, aHasSeq := assistantEventSequence(q.event)
		bSeq, bHasSeq := assistantEventSequence(incoming)
		if aHasSeq && bHasSeq && aSeq == bSeq {
			// Sequence identity, not text equality, defines a duplicate.
			return
		}
		aDelta := encoding.ReasoningOperationForEvent(q.event) == encoding.ReasoningOperationAppend
		bDelta := encoding.ReasoningOperationForEvent(incoming) == encoding.ReasoningOperationAppend
		switch {
		case bDelta:
			acc.append(incomingText)
			if aDelta {
				q.event.Payload[encoding.ReasoningStreamDeltaKey] = true
			} else {
				// A snapshot followed by a delta is still an authoritative
				// replacement containing the snapshot plus its later suffix.
				delete(q.event.Payload, encoding.ReasoningStreamDeltaKey)
			}
		default:
			// The latest snapshot is authoritative. Do not infer replay or
			// overlap from its textual contents.
			acc.replace(incomingText)
			delete(q.event.Payload, encoding.ReasoningStreamDeltaKey)
		}
		delete(q.event.Payload, "reasoning")
		delete(q.event.Payload, "summary")
	case runtimechat.EventAssistantDelta:
		aSeq, aHasSeq := assistantEventSequence(q.event)
		bSeq, bHasSeq := assistantEventSequence(incoming)
		if aHasSeq && bHasSeq && aSeq == bSeq {
			// Sequence identity, not repeated prose, defines retransmission.
			return
		}
		mode := strings.ToLower(strings.TrimSpace(payloadStringValue(incoming.Payload["mode"])))
		if mode == "" {
			mode = strings.ToLower(strings.TrimSpace(payloadStringValue(incoming.Payload["operation"])))
		}
		switch mode {
		case "append", "delta":
			// Explicit append chunks are transport bytes. Equal or prefix-like
			// prose is still legal repeated content and must not be collapsed.
			acc.append(incomingText)
		case "replace", "snapshot":
			acc.replace(incomingText)
		default:
			// Compatibility only for legacy providers that carry no operation.
			acc.replace(mergeStreamText(acc.view(), incomingText))
		}
	}
}

// mergeStreamEventIntoSlot 把 incoming 折叠进槽位：返回 false 表示命中
// mergeStreamEvents 的「槽位无文本 ⇒ 整事件替换为 incoming」分支，调用方
// 必须用 incoming 整体替换槽位事件（sequence/coalesced_from 等簿记随其后）。
func (q *chatRuntimeQueuedEvent) mergeStreamEventIntoSlot(incoming runtimeevents.Event) bool {
	if streamEventText(incoming) == "" {
		return true // 镜像 mergeStreamEvents：b 无文本 ⇒ 保持 a 不变
	}
	if q.streamAcc == nil {
		if streamEventText(q.event) == "" {
			return false
		}
		q.streamAcc = newChatStreamAccumulator(q.event)
	}
	q.foldStreamEvent(incoming)
	return true
}

// streamMaterializedPayload 返回合并槽位的投递 payload：复制槽位 payload 并
// 把累积文本替换进合并键。只在成功投递前调用一次（每槽位交付恰好一次），
// 失败的投递尝试零成本；消费者拿到的是私有 map，与 backlog 槽位无别名。
func (q *chatRuntimeQueuedEvent) streamMaterializedPayload() map[string]interface{} {
	out := make(map[string]interface{}, len(q.event.Payload)+1)
	for key, value := range q.event.Payload {
		out[key] = value
	}
	out[q.streamAcc.key] = q.streamAcc.view()
	return out
}

// streamSlotText 读取槽位当前权威流文本（缓冲感知）：诊断与测试共用，
// 直接读 payload 在缓冲未物化时会拿到合并前的旧值。
func streamSlotText(q *chatRuntimeQueuedEvent) string {
	if q == nil {
		return ""
	}
	if q.streamAcc != nil {
		return q.streamAcc.view()
	}
	return streamEventText(q.event)
}

type chatAssistantStreamState struct {
	turnID       string
	streamID     string
	nextSequence uint64
	pending      map[uint64]runtimeevents.Event
	pendingBytes int64
	tainted      bool
}

type chatReasoningRenderState struct {
	renderedDelta bool
	renderedFinal bool
	lastSequence  uint64
}

type chatRuntimeRequestLogState struct {
	Scope                   aicliLogScope
	StartedAt               time.Time
	FinishedAt              time.Time
	RequestLogged           bool
	ResponseLogged          bool
	AwaitingAssistantResult bool
	PendingResponseContent  map[string]interface{}
}

type chatApprovalAnswer struct {
	Allowed bool
	Reuse   bool
	// Feedback is the free-text rejection reason (§4.8). Only meaningful when
	// Allowed is false: both the inline `5 <reason>` form and the two-step
	// `5` + reason prompt land here; a bare/empty reason stays an ordinary
	// denial with no feedback.
	Feedback string
	// RememberScope asks the engine to remember this allow (§4.8), e.g. the ACP
	// `allow-always` option maps to "session". Hosts do not re-implement the
	// eligibility rules: the request carries ApprovalRequest.RememberPattern,
	// which the server leaves empty for dangerous tools, hard asks, sensitive
	// writes and external-dir admissions, and the engine re-checks
	// IsDangerousTool before storing anything.
	RememberScope string
}

// chatRuntimePriorityTranscriptTarget carries the identity of the control
// event currently blocked on synchronous stdin. It is deliberately scoped to
// the bridge worker exception: it lets the retained prompt transcript finalize
// the already-encoded Scene item instead of appending a second cell.
type chatRuntimePriorityTranscriptTarget struct {
	eventType  string
	requestKey string
}

func (t chatRuntimePriorityTranscriptTarget) valid() bool {
	return strings.TrimSpace(t.eventType) != "" && strings.TrimSpace(t.requestKey) != ""
}

const chatApprovalGrantTTL = 10 * time.Minute
const chatRuntimeEventSettleWindow = 80 * time.Millisecond
const chatRuntimeEventQueueByteLimit int64 = 4 << 20
const chatRuntimeEventQueueNormalCapacity = 512
const chatRuntimeEventQueueCriticalReserve = 64
const chatRuntimeEndRunDrainTimeout = 8 * time.Second
const chatRuntimeInterruptedEndRunDrainTimeout = 250 * time.Millisecond
const chatAssistantStreamPendingLimit = 128

// uiActionPostBudget bounds how long the bridge waits for a bounded UI actor
// mailbox slot. A stalled reducer must never wedge the run forever; after the
// budget the event is dropped (and logged) and the chain continues.
const uiActionPostBudget = 5 * time.Second
const chatAssistantStreamPendingByteLimit int64 = 1 << 20

// chatStreamCoalesce* bound the coalesced stream backlog while the UI is
// behind. Count and byte caps keep a permanently stalled reducer from
// accumulating unbounded text, and the per-event cap keeps one merged delta
// from monopolizing the bounded queue.
const chatStreamCoalescePendingLimit = 128
const chatStreamCoalescePendingByteLimit int64 = 1 << 20
const chatStreamCoalesceEventByteLimit int64 = 1 << 20
const chatStreamOverflowLogInterval = 64

// streamCoalescedFromKey records the first sequence folded into a coalesced
// stream event. The visible "sequence" field keeps the last sequence so the
// merged delta is the authoritative interval; downstream ordering must use
// this field to advance past the whole interval instead of waiting for the
// folded intermediate sequences that will never arrive separately.
const streamCoalescedFromKey = encoding.StreamCoalescedFromKey

// chatStreamFlushBudget bounds how long a non-streaming event waits for the
// coalesced stream backlog before the remainder is dropped for liveness.
const chatStreamFlushBudget = 100 * time.Millisecond

// chatRuntimeNonStreamEnqueueBudget bounds how long a non-streaming runtime
// event may stall its publisher (provider stream callback, tool loop, agent
// act) waiting for room in the bounded event queue. That caller path is
// latency-critical: waiting uiActionPostBudget (5s) per event while the UI
// actor was behind on a large transcript stretched a child-agent LLM call to
// ~112s and made a live turn look stuck for tens of minutes. Events that miss
// this budget are handed to the ordered deferred queue (deferRuntimeEvent)
// instead of blocking the publisher.
const chatRuntimeNonStreamEnqueueBudget = 200 * time.Millisecond

// chatRuntimeDeferred* bound the ordered deferred backlog. A deferred event is
// delivered as soon as the consumer catches up; past the caps the event is
// dropped (and logged) so a permanently stalled UI cannot grow memory without
// bound.
const chatRuntimeDeferredEventLimit = 512
const chatRuntimeDeferredEventByteLimit int64 = 2 << 20
const chatRuntimeDeferredRetryInterval = 5 * time.Millisecond

// chatRuntimeDeferredDrainBudget bounds how long EndRun waits for the deferred
// backlog to reach the bounded queue before the ordinary drain barrier runs.
const chatRuntimeDeferredDrainBudget = 1500 * time.Millisecond
const chatRetiredTurnLimit = 64

// ---------------------------------------------------------------------------
// 事件分级（docs/plan/ui-event-bridge-drop-hardening.md §6.1）
//
// 非流式事件过去只有两个极端：子代理终态走专用重试通道（不丢），其余全部
// 挤在同一条 200ms 预算 + 512 条 FIFO 里，溢出即丢弃。长轮 + 并发子代理下，
// 可合并的高频事件（tool.progress / dynamic_status / usage …）会以每秒数十条
// 的速率吃光队列容量，把工具边界与终稿挤掉——而终稿（assistant_message）在
// 入队前就已丢弃了它取代的合并增量（§4.1），一旦被丢就是整段内容消失。
//
// 分级把"入队路径"与"溢出裁决"从事件类型推导出来：
//   - critical      → 保留位 + 重试通道，永不进入溢出队列；
//   - coalescible   → 入队前 latest-wins 合并且可被驱逐（腾挪给更高优先级）；
//   - ordered       → 保持 FIFO，仅在极端溢出时计数丢弃；
//   - stream        → 既有流式合并路径（不变）。
// ---------------------------------------------------------------------------

type chatEventClass int

const (
	eventClassStream      chatEventClass = iota // 已有流式合并路径（不变）
	eventClassCritical                          // 不丢：保留位 + 重试通道
	eventClassOrdered                           // 有序：FIFO，极端溢出时计数丢弃
	eventClassCoalescible                       // 可合并：入队前 latest-wins
)

func (c chatEventClass) String() string {
	switch c {
	case eventClassStream:
		return "stream"
	case eventClassCritical:
		return "critical"
	case eventClassCoalescible:
		return "coalescible"
	default:
		return "ordered"
	}
}

// chatEventClassifyMode selects the classification behaviour of the bridge.
// AICLI_EVENT_BRIDGE_CLASSIFY=off|observe|enforce (大小写不敏感)：
//   - off:     完全回到分级之前的行为（回滚开关）；
//   - observe: 只分类计数，不改投递行为（PR-0 观测档）；
//   - enforce: critical 路由 + 入队前合并 + coalescible 腾挪（默认，PR-1）。
type chatEventClassifyMode int

const (
	chatEventClassifyOff chatEventClassifyMode = iota
	chatEventClassifyObserve
	chatEventClassifyEnforce
)

func (m chatEventClassifyMode) String() string {
	switch m {
	case chatEventClassifyOff:
		return "off"
	case chatEventClassifyObserve:
		return "observe"
	default:
		return "enforce"
	}
}

func chatEventBridgeClassifyModeFromEnv() chatEventClassifyMode {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AICLI_EVENT_BRIDGE_CLASSIFY"))) {
	case "off", "0", "false", "no", "disable", "disabled":
		return chatEventClassifyOff
	case "observe", "count", "dry-run", "dryrun":
		return chatEventClassifyObserve
	default:
		// enforce 是 PR-1 的目标状态（§6.1.6）；异常值也按目标状态处理，
		// 避免拼写错误静默关闭加固。回滚请显式设置 off。
		return chatEventClassifyEnforce
	}
}

// classifyChatRuntimeEvent maps an event type onto its delivery class
// (§6.1.1). The mapping is intentionally conservative: an event that is not
// known to be latest-wins stays ordered, and anything whose loss would break
// the control plane or drop content that already superseded its stream deltas
// is critical.
func classifyChatRuntimeEvent(eventType string) chatEventClass {
	typ := strings.ToLower(strings.TrimSpace(eventType))
	if isMergeableStreamEvent(typ) {
		return eventClassStream
	}
	if isCriticalSubagentLifecycleEvent(typ) {
		return eventClassCritical
	}
	switch typ {
	case runtimechat.EventAssistantMessage, // assistant_message
		runtimechat.EventSessionEnd,
		runtimechat.EventSessionInterrupted,
		// The wait edge explains why a finished request isn't a finished turn.
		// Preserve it under the same backlog pressure as the terminal edges.
		"parent.turn.waiting", "parent.turn.finalized", "parent.turn.attention_required", "parent.turn.canceled",
		"run_end", "run.end",
		runtimeevents.EventAssistantStreamReset,
		// llm.request.finished 携带 assistant_snapshot（每次模型响应的权威
		// 全文）：丢弃它等于丢弃已超越流式 delta 的内容，必须走 critical 通道。
		runtimechat.EventLLMRequestFinished, // llm_request_finished
		"llm.request.finished",
		runtimechat.EventToolFinished,
		// "tool.completed" 是总线上的真实别名（exec_event_bridge.go、
		// agent_stdio_bridge.go、events/bus.go 都在用它），漏了它会让工具边界
		// 退回有序队列并被溢出丢弃。
		"tool.completed",
		"tool_failed",
		runtimechat.EventApprovalRequested,
		runtimechat.EventApprovalResolved,
		runtimechat.EventQuestionAsked,
		runtimechat.EventQuestionAnswered,
		runtimechat.EventSessionCompactFailed:
		return eventClassCritical
	case runtimeobserve.EventUsageUpdated, // usage.updated
		chatWebDynamicStatusBusEvent, // aicli.chat.dynamic_status
		"dynamic_status",
		"tool.progress",
		cacheanalytics.EventCacheRequestFinished, // cache_request_finished
		runtimechat.EventContextReconciled:       // context_reconciled
		return eventClassCoalescible
	default:
		// 其余（reasoning、tool_started、compact_*、job_*、mailbox_received、
		// checkpoint_created 等）保持有序语义；checkpoint_created 归 ordered
		// 而非 coalescible：其时间线标记不应被同 turn 的后续值吞并。
		return eventClassOrdered
	}
}

// chatEventCoalesceKey returns the latest-wins identity of a coalescible
// event, or "" when the event has no stable identity and must stay ordered
// (§6.1.2: 宁可不合并，也不吞事件).
func chatEventCoalesceKey(event runtimeevents.Event) string {
	typ := strings.ToLower(strings.TrimSpace(event.Type))
	sessionID := strings.TrimSpace(event.SessionID)
	turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
	switch typ {
	case runtimeobserve.EventUsageUpdated:
		if sessionID == "" {
			return ""
		}
		return chatEventCoalesceKeyFor("usage", sessionID, turnID)
	case chatWebDynamicStatusBusEvent, "dynamic_status":
		if sessionID == "" {
			return ""
		}
		return chatEventCoalesceKeyFor("dynamic", sessionID)
	case "tool.progress":
		toolCallID := strings.TrimSpace(payloadStringValue(event.Payload["tool_call_id"]))
		if toolCallID == "" {
			return ""
		}
		return chatEventCoalesceKeyFor("toolprog", sessionID, toolCallID)
	case cacheanalytics.EventCacheRequestFinished:
		requestID := strings.TrimSpace(payloadStringValue(event.Payload["llm_request_id"]))
		if requestID == "" {
			requestID = strings.TrimSpace(payloadStringValue(event.Payload["request_id"]))
		}
		if requestID == "" {
			return ""
		}
		return chatEventCoalesceKeyFor("cachefin", requestID)
	case runtimechat.EventContextReconciled:
		if sessionID == "" {
			return ""
		}
		return chatEventCoalesceKeyFor("ctxrecon", sessionID, turnID)
	default:
		return ""
	}
}

func chatEventCoalesceKeyFor(prefix string, parts ...string) string {
	var builder strings.Builder
	builder.WriteString(prefix)
	for _, part := range parts {
		builder.WriteByte('|')
		builder.WriteString(part)
	}
	return builder.String()
}

func ensureChatRuntimeEventBridge(session *ChatSession) *chatRuntimeEventBridge {
	if session == nil {
		return nil
	}
	if session.RuntimeEventBridge == nil {
		session.RuntimeEventBridge = newChatRuntimeEventBridge(session)
	}
	// 渲染层双跑文本对照（切片 9）：bridge 就绪后把探针注入 coordinator 的
	// 完整块提交点（writeRowsLocked）。coordinator 尚未创建时由构造器接线。
	if session.Interaction != nil {
		session.Interaction.SetTextParityProbe(session.RuntimeEventBridge.checkTextParity)
		session.Interaction.SetBlockSource(session.RuntimeEventBridge.sceneBlockSource())
	}
	session.RuntimeEventBridge.start()
	return session.RuntimeEventBridge
}

// scenePresenterModeFromEnv 解析 Scene presenter 迁移开关
// （AICLI_SCENE_PRESENTER=1/true/on/yes，大小写不敏感）。默认关闭：
// 关闭时可见输出完全保持旧路径（双跑 + 对照探针）；开启时完整块可见行
// 以 Scene 投影为权威（P3 切换的可回退 feature flag）。
func scenePresenterModeFromEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AICLI_SCENE_PRESENTER"))) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

func newChatRuntimeEventBridge(session *ChatSession) *chatRuntimeEventBridge {
	renderScene := scene.New()
	// 先声明再赋值：闭包（askApproval 等）需要引用 bridge 上的可选钩子，
	// 而 ShortVarDecl 的 RHS 里 bridge 尚不在作用域内。
	var bridge *chatRuntimeEventBridge
	bridge = &chatRuntimeEventBridge{
		session:             session,
		transcriptFile:      chatSessionTranscriptFile(session),
		primarySessionID:    currentRuntimeSessionID(session),
		stopCh:              make(chan struct{}),
		workerDone:          make(chan struct{}),
		eventQueue:          make(chan chatRuntimeQueuedEvent, chatRuntimeEventQueueNormalCapacity+chatRuntimeEventQueueCriticalReserve),
		eventQueueByteLimit: chatRuntimeEventQueueByteLimit,
		uiActionPostTimeout: uiActionPostBudget,
		// 默认安装本地模式（无 runtime-server）的 [6] 模型解释钩子；不可用时
		// 为 nil，保持规则解释 + 一行降级说明。runtime-server 执行器在自己的
		// run 内覆盖并在 defer 恢复该字段（见 chat_runtime_server.go）。
		explainApproval:    newLocalApprovalExplainHook(session),
		rendered:           make(map[string]struct{}),
		historySeedSeen:    make(map[string]struct{}),
		renderEncoder:      encoding.NewEventEncoder(),
		renderScene:        renderScene,
		renderMapper:       scene.NewChangeSetMapper(renderScene),
		scenePresenterMode: scenePresenterModeFromEnv(),
		classifyMode:       chatEventBridgeClassifyModeFromEnv(),
		backlogIndex:       make(map[string]*chatRuntimeQueuedEvent),
		writeLine: func(line string) {
			if strings.TrimSpace(line) == "" {
				return
			}
			if session != nil && session.Interaction != nil {
				session.Interaction.RenderAsyncLine(line)
				return
			}
			if unifiedInteractiveOutputMustFailClosed(session) {
				return
			}
			fmt.Println(ui.FormatAssistantSupplementBlock(line))
		},
		writeDocument: func(doc render.Document) bool {
			if session == nil {
				return false
			}
			if session.Interaction == nil {
				return unifiedInteractiveOutputMustFailClosed(session)
			}
			session.Interaction.RenderAsyncDocument(doc)
			return true
		},
		writeDelta: func(delta string) {
			if delta == "" {
				return
			}
			if session != nil && session.Interaction != nil {
				session.Interaction.RenderAssistantDelta(delta)
				return
			}
			if unifiedInteractiveOutputMustFailClosed(session) {
				return
			}
			fmt.Print(delta)
		},
		finalizeDelta: func() {
			if session != nil && session.Interaction != nil {
				session.Interaction.FinalizeAssistantDelta()
				return
			}
			if unifiedInteractiveOutputMustFailClosed(session) {
				return
			}
			fmt.Println()
		},
		completeDelta: func(content string) bool {
			if session != nil && session.Interaction != nil {
				return session.Interaction.CompleteAssistantResponse(content)
			}
			if unifiedInteractiveOutputMustFailClosed(session) {
				return true
			}
			return false
		},
		writeReasoningDelta: func(block *runtimetypes.ReasoningBlock) {
			if block == nil {
				return
			}
			if session != nil && session.Interaction != nil {
				session.Interaction.RenderReasoningDelta(block)
				return
			}
			if unifiedInteractiveOutputMustFailClosed(session) {
				return
			}
			var markdownFormatter *formatter.MarkdownFormatter
			if session != nil {
				markdownFormatter = session.Formatter
			}
			rendered := chatReasoningRenderText(block, markdownFormatter)
			if rendered == "" {
				return
			}
			fmt.Println(ui.FormatAssistantSupplementBlock(rendered))
		},
		finalizeReasoning: func() {
			if session != nil && session.Interaction != nil {
				session.Interaction.FinalizeReasoningDelta()
			}
		},
		completeReasoning: func(block *runtimetypes.ReasoningBlock) bool {
			if session != nil && session.Interaction != nil {
				return session.Interaction.CompleteReasoningResponse(block)
			}
			if unifiedInteractiveOutputMustFailClosed(session) {
				return true
			}
			return false
		},
		renderResponse: func(response string) {
			if strings.TrimSpace(response) == "" {
				return
			}
			if session == nil {
				fmt.Println(response)
				return
			}
			if session.JSONOutput || session.NoInteractive {
				if session.Interaction != nil {
					newAICLITranscriptRenderer(session).RenderAssistant(response)
					return
				}
				renderChatResponse(session, response)
				return
			}
			newAICLITranscriptRenderer(session).RenderAssistant(response)
		},
		writePrompt: func() {
			if session == nil || session.NoInteractive || session.JSONOutput {
				return
			}
			if session.Interaction != nil {
				session.Interaction.PrintPrompt()
				return
			}
			if unifiedInteractiveOutputMustFailClosed(session) {
				return
			}
			fmt.Print(ui.FormatUserPromptWithAttachments(len(session.ImagePaths)))
		},
		askApproval: func(approval *runtimechat.ApprovalRequest, contextLines []string) (chatApprovalAnswer, error) {
			if unifiedInteractiveOutputMustFailClosed(session) {
				return chatApprovalAnswer{}, fmt.Errorf("unified terminal session is unavailable")
			}
			restoreStage := pushChatComposerAgentStage(session, chatAgentStageAwaitingApproval, approvalStageDetail(approval))
			defer restoreStage()
			lines := make([]string, 0, 10)
			suspension, notice := suspendPendingInteractiveInputForPriorityPrompt(session, "审批提示")
			if suspension != nil {
				defer suspension.Restore()
			}
			if notice != "" {
				lines = append(lines, notice)
			}
			reuseScope := approvalReusePromptScope(session, approval)
			approvalLines := approvalPriorityPromptLines(approval, contextLines)
			if reuseScope != "" && len(approvalLines) > 0 {
				approvalLines[len(approvalLines)-1] = approvalPromptOptionsLine(reuseScope)
			}
			lines = append(lines, approvalLines...)
			promptLine := approvalDecisionPromptWithReuse(reuseScope)
			detailsShown := false
			explainShown := false
			for {
				text, transientPrompt, err := readChatRuntimeApprovalAnswer(session, lines, promptLine)
				if err != nil {
					return chatApprovalAnswer{}, err
				}
				text = strings.TrimSpace(normalizeQueuedInputLine(text))
				decision, feedback := parseApprovalPromptDecisionInput(text, reuseScope != "")
				if decision == approvalPromptShowDetails {
					if !detailsShown {
						lines = append(lines, approvalFullParameterLines(approval)...)
						detailsShown = true
					}
					continue
				}
				if decision == approvalPromptExplain {
					// 同一审批只调一次模型：重复按 [6] 只重绘既有解释行。
					if !explainShown {
						explainShown = true
						lines = append(lines, approvalExplainBlockLines(approval, bridge.explainApproval)...)
					}
					continue
				}
				if decision == approvalPromptInvalid {
					lines = upsertPriorityPromptValidationLine(lines, "[审批] 无效选项",
						"[审批] 无效选项，请输入 "+approvalValidOptionsText(reuseScope != "")+"。")
					continue
				}
				if decision == approvalPromptDenyWithReason && feedback == "" {
					// 裸 `5`：读第二行自由文本。读取复用与决策相同的
					// prompt/queue 机制（合并输入通道或专用输入行）。
					reason, reasonLines, err := readApprovalDenyReason(lines, func(reasonLines []string, reasonPrompt string) (string, bool, error) {
						return readChatRuntimeApprovalAnswer(session, reasonLines, reasonPrompt)
					})
					if err != nil {
						return chatApprovalAnswer{}, err
					}
					lines = reasonLines
					if transientPrompt {
						// 转录需同时保留第一行 `5` 与第二行理由：沿用
						// “一张最终卡片”的既有回显口径。
						composed := append(append([]string(nil), lines...), promptLine+text)
						renderChatRuntimePriorityPromptTranscript(session, composed, approvalDenyReasonPrompt(), reason)
					}
					return chatApprovalAnswer{Allowed: false, Feedback: reason}, nil
				}
				if decision == approvalPromptDenyWithReason && approvalDenyReasonTooLong(feedback) {
					lines = upsertPriorityPromptValidationLine(lines, approvalDenyReasonTooLongPrefix, approvalDenyReasonTooLongLine())
					continue
				}
				if transientPrompt {
					renderChatRuntimePriorityPromptTranscript(session, lines, promptLine, text)
				}
				return chatApprovalAnswer{
					Allowed:  decision == approvalPromptAllowOnce || decision == approvalPromptAllowReuse,
					Reuse:    decision == approvalPromptAllowReuse,
					Feedback: feedback,
				}, nil
			}
		},
		askQuestion: func(prompt string, suggestions []string, required bool) (string, error) {
			if unifiedInteractiveOutputMustFailClosed(session) {
				return "", fmt.Errorf("unified terminal session is unavailable")
			}
			restoreStage := pushChatComposerAgentStage(session, chatAgentStageAwaitingAnswer, oneLineStatusDetail(prompt))
			defer restoreStage()
			normalizedSuggestions := normalizedQuestionSuggestions(suggestions)
			lines := make([]string, 0, len(normalizedSuggestions)+3)
			suspension, notice := suspendPendingInteractiveInputForPriorityPrompt(session, "问题提示")
			if suspension != nil {
				defer suspension.Restore()
			}
			if notice != "" {
				lines = append(lines, notice)
			}
			lines = append(lines, questionPriorityPromptLines(prompt, normalizedSuggestions)...)
			promptLine := questionAnswerPrompt(required, len(normalizedSuggestions) > 0)
			for {
				text, transientPrompt, err := readChatRuntimeQuestionAnswer(session, lines, promptLine)
				if err != nil {
					return "", err
				}
				answer := mapQuestionSuggestionAnswer(normalizeQueuedInputLine(text), normalizedSuggestions)
				if required && answer == "" {
					lines = upsertPriorityPromptValidationLine(lines, "[提问] 此问题为必答项", "[提问] 此问题为必答项，请输入回答。")
					continue
				}
				if transientPrompt {
					renderChatRuntimePriorityPromptTranscript(session, lines, promptLine, answer)
				}
				return answer, nil
			}
		},
	}
	bridge.renderEncoder.EnableReasoningOrderingBarrier(true)
	bridge.eventQueueCond = sync.NewCond(&bridge.eventQueueMu)
	return bridge
}

// pushChatComposerAgentStage 把优先提示（审批/提问）投影为会话 stage，可选
// detail 一并进入 surface 状态明细：网关侧据此把「待审批/待回答」从裸徽标
// 变成"待审批：shell_exec"（docs/gateway/08-notifications.md §3），远程控制台
// 的会话卡片不必打开面板就能判断要处理什么。空 detail 保持原有行为。
func pushChatComposerAgentStage(session *ChatSession, stage chatAgentStage, detail ...string) func() {
	if session == nil || session.Interaction == nil {
		return func() {}
	}
	inputMode := chatInputModeChat
	switch normalizeChatAgentStage(stage) {
	case chatAgentStageAwaitingApproval:
		inputMode = chatInputModeApproval
	case chatAgentStageAwaitingAnswer:
		inputMode = chatInputModeAnswer
	}
	restoreInputMode := pushChatComposerInputMode(session, inputMode)
	interaction := session.Interaction
	previousStage := interaction.AgentStage()
	previousDetail := interaction.AgentStageDetail()
	if len(detail) > 0 && strings.TrimSpace(detail[0]) != "" {
		interaction.SetAgentStageDetail(stage, detail[0])
	} else {
		interaction.SetAgentStage(stage)
	}
	return func() {
		if interaction.AgentStage() == stage {
			interaction.SetAgentStageDetail(previousStage, previousDetail)
		}
		restoreInputMode()
	}
}

// approvalStageDetail 提取审批提示的一行身份（工具名）作为 stage 明细。
func approvalStageDetail(approval *runtimechat.ApprovalRequest) string {
	if approval == nil {
		return ""
	}
	return strings.TrimSpace(approval.ToolName)
}

// oneLineStatusDetail 把多行提示（问题正文）压成单行：StatusText 的契约是
// 单行镜像，换行会让网关侧渲染与匹配行为不确定。
func oneLineStatusDetail(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func (b *chatRuntimeEventBridge) start() {
	if b == nil || b.session == nil {
		return
	}
	// Event-log replay does not depend on the runtime host. Consume replayOnce
	// before the host gate so a fresh session finishes its (empty) load replay
	// before the first live prompt is appended by submitUserInput. The previous
	// order deferred replay to the first turn: by then the current prompt was
	// already the only log record, and replay reset the Scene identities and
	// minted it again into native scrollback (user-visible duplicate first
	// prompt, while AppState/web snapshots still showed one).
	b.replaySessionLoadLogOnce()
	if b.session.LocalRuntimeHost == nil || b.session.LocalRuntimeHost.EventBus == nil {
		return
	}
	b.startOnce.Do(func() {
		// retry 只覆盖上一次 replay 被「run 进行中 / 日志路径未知」跳过的情形；
		// 正常启动与首个 prompt 之前的调用已经消费 replayOnce，因此这里通常
		// 已是 no-op。绝不能把当前 turn 的 live user cell 再按日志铸造一次。
		b.replaySessionLoadLogOnce()
		b.startProcessor()
		// 记录退订句柄：Shutdown 需要它把 bridge 从共享 EventBus 上摘下来，
		// 否则废弃 bridge 的 Handle 会在每次 Publish 时被无谓调用（泄漏放大器）。
		unsubscribe := b.session.LocalRuntimeHost.EventBus.SubscribeLocalDisplay(b.primaryRuntimeSessionID, b.Handle)
		b.eventBusMu.Lock()
		b.eventBusUnsubscribe = unsubscribe
		b.eventBusMu.Unlock()
		// Shutdown 可能已并发执行（首帧能力面挂载晚于会话丢弃）。若已在停机
		// 流程中，立即退订并让 worker 退出，保持"Shutdown 后无订阅"的最终一致。
		select {
		case <-b.stopCh:
			b.eventBusMu.Lock()
			b.eventBusUnsubscribe = nil
			b.eventBusMu.Unlock()
			unsubscribe()
			b.stopProcessor()
		default:
		}
	})
}

// replaySessionLoadLogOnce 在**会话装载呈现**路径上执行一次事件日志重放：
// 装载（/resume、/load、启动恢复）是唯一允许全量重放历史的入口，重放重建
// canonical Scene，并在发布 replacement snapshot 的同一个 action 内请求一次性
// 的 scrollback 替换授权。正常交互（resize/流式增量/主题切换/写入恢复）没有该
// 授权，只能走非破坏性的视口恢复，绝不重放历史。
//
// 为什么必须由装载路径显式调用、而不是只留在 start() 的 host 守卫后面：
// 能力面（runtime host / EventBus）在首帧之后才异步挂载
// （chat.go 的 prepareChatCapabilitiesAsync），resume 装载时 host 仍为 nil，
// start() 的守卫会让重放推迟到首个 turn 的 ensure——那时 canonical 历史已按
// seed 身份交付，重放的 resetCanonicalHistoryProjectionLocked 会换一整套 cell
// 身份，ledger 的 append-only 去重失效，整段历史被再次铸造并写入原生 scrollback
// （2026-10-09 真机：发送第一条消息后历史消息再次 replay）。重放本身只读事件
// 日志，不依赖 host，因此可以在装载路径（canonical seed 之前）安全执行；事件
// 总线订阅仍留在 start() 等 host 就绪。
//
// 事件日志路径未知（Logger 未就绪）或模型 run 进行中时不消费 replayOnce：
// 前者等下一次装载/start 在路径可用后重放（不把"未知路径"当成"空会话"发布空
// Scene），后者等 run 结束后的装载路径重放（绝不在流式渲染中重置 Scene）。
// 重放失败不阻塞启动：计入 failures 供 /debug 审计，进程静默降级为无重放。
//
// P0（compact 后视图快路径）：装载命中 compact 后视图时跳过全量重放。旧序是
// 「全量重放重建 Scene → replaceResumeCompactHistoryProjection 整体替换为
// compact 之后的切片」，重放的读文件/逐行解析/逐事件 Encode 成本全部被替换
// 丢弃；大会话（数万行日志、数千条 canonical 消息）上这是启动关键路径最贵的
// 一段。跳过后展示内容仍由 compact 视图（热上下文切片）提供，canonical 转录
// 与 --full 恢复不受影响；Once 被消费，首个 turn 的 start() 不会再全量重放
// （2026-10-09 真机回归仍被挡住）。与空日志路径相同，跳过时显式 reset +
// 发布空 Scene 装载替换：/resume 切换会话时清掉上一会话的投影，随后的
// compact 视图替换 / seed 从干净状态开始。
func (b *chatRuntimeEventBridge) replaySessionLoadLogOnce() {
	if b == nil || b.session == nil || b.eventLogFilePath() == "" {
		return
	}
	b.renderMu.Lock()
	runActive := b.runActive
	b.renderMu.Unlock()
	if runActive {
		return
	}
	if b.session.resumeHistoryCompactViewActive() {
		b.replayOnce.Do(func() {
			b.renderMu.Lock()
			b.resetCanonicalHistoryProjectionLocked()
			b.renderMu.Unlock()
			b.eventLogMu.Lock()
			b.eventLogCompactViewSkipped = true
			b.eventLogMu.Unlock()
			markChatStartup("eventlog_skip_compact_view")
			b.publishReplayedScene(true)
		})
		return
	}
	b.replayOnce.Do(func() {
		_, _ = b.replaySessionLoadEventLog()
	})
}

func (b *chatRuntimeEventBridge) startProcessor() {
	if b == nil {
		return
	}
	b.processorOnce.Do(func() {
		go b.run()
	})
}

// stopProcessor 尝试唤醒已启动的事件 worker。它只关闭 stopCh：worker 通过
// select 感知后自行返回（never close eventQueue，避免 send-on-closed panic）。
// startProcessor 尚未运行时为 no-op。
func (b *chatRuntimeEventBridge) stopProcessor() {
	if b == nil {
		return
	}
	select {
	case <-b.stopCh:
	default:
		close(b.stopCh)
	}
}

// waitWorkerExit 有界等待事件 worker goroutine 退出（workerDone）。worker 从
// 未启动或 bridge 由测试以 struct 字面量构造（无 workerDone）时立即返回。
func (b *chatRuntimeEventBridge) waitWorkerExit(timeout time.Duration) bool {
	if b == nil || b.workerDone == nil {
		return true
	}
	if timeout <= 0 {
		select {
		case <-b.workerDone:
			return true
		default:
			return false
		}
	}
	select {
	case <-b.workerDone:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (b *chatRuntimeEventBridge) BeginRun() {
	b.BeginRunKind(chatRunKindForeground)
}

// BeginRunKind starts a run epoch whose composer-state ownership is kind.
// Internal runs (supervision auto-wake) must not inherit the foreground
// turn's frozen "Worked for" completion summary: they take over the same
// actor and status line without going through the foreground
// StartWaiting/CompleteWaiting protocol.
func (b *chatRuntimeEventBridge) BeginRunKind(kind chatRunKind) {
	if b == nil {
		return
	}
	b.runMu.Lock()
	b.runErr = nil
	b.runMu.Unlock()
	// Clear the previous run's degraded marker; it is recomputed by EndRun if
	// critical events are still in flight when this run ends (§6.1.5).
	b.progressMu.Lock()
	b.eventBridgeDegraded = false
	b.progressMu.Unlock()
	// The turn budget watermark is per-run state as well: drop the previous
	// turn's soft-landing line so the status row cannot show a stale
	// "wrapping up" hint before this run reaches its own watermark (§6.4).
	b.turnBudget.Store(nil)
	// Drop any coalesced streaming events left over from the previous run
	// epoch; their text was never enqueued and must not bleed into the new
	// run. Non-streaming entries stay queued: terminal/control events may
	// legitimately cross a run boundary and are epoch-stamped at admission.
	// Taken BEFORE renderMu (streamMu → renderMu, the same order the ingress
	// path uses): clearing inside the renderMu section would deadlock.
	b.streamMu.Lock()
	kept := b.backlog[:0]
	removed := int64(0)
	for _, slot := range b.backlog {
		if slot != nil && isMergeableStreamEvent(slot.event.Type) {
			removed += slot.size
			continue
		}
		kept = append(kept, slot)
	}
	b.backlog = kept
	if removed > 0 {
		b.backlogBytes -= removed
		if b.backlogBytes < 0 {
			b.backlogBytes = 0
		}
	}
	b.streamMu.Unlock()
	b.renderMu.Lock()
	b.rendered = make(map[string]struct{})
	b.pruneApprovalGrantsLocked(time.Now().UTC())
	b.renderedAssistantDelta = false
	b.renderedAssistantDeltaFinalized = false
	b.renderedAssistantDeltaContent.Reset()
	b.renderedAssistantDeltaDigest = [sha256.Size]byte{}
	b.renderedAssistantDeltaLength = 0
	b.renderedAssistantFinal = false
	b.renderedAssistantFinalDigest = [sha256.Size]byte{}
	b.renderedAssistantFinalLength = 0
	b.reasoningRenderStates = make(map[string]*chatReasoningRenderState)
	b.reasoningRequestAliases = make(map[string]string)
	b.reasoningLatestByScope = make(map[string]string)
	b.activeReasoningRequestKey = ""
	b.runStarted = true
	b.runActive = true
	b.runEpoch++
	runEpoch := b.runEpoch
	b.runKind = kind
	b.internalRunFinalizedTurnID = ""
	b.internalRunStatusSeq = 0
	b.internalRunStartedAt = time.Now()
	b.internalRunElapsed = 0
	b.setRunState(chatRunStateRunning)
	b.activeTurnID = ""
	b.lastClosedTurnID = ""
	b.executorTurnID = ""
	b.activeAssistantStreamID = ""
	b.assistantStreams = make(map[string]*chatAssistantStreamState)
	b.retiredAssistantStreams = make(map[string]struct{})
	if b.retiredTurnIDs == nil {
		b.retiredTurnIDs = make(map[string]struct{})
	}
	b.acceptedAssistantFinalTurns = make(map[string]struct{})
	b.finalAssistantTurns = make(map[string]struct{})
	// 新 run epoch 是"上一轮所有权已结束"的确定性边界：上一轮若因中断
	// drain 超时、终态事件丢失或迟到的 tool.started 留下未终态的工具
	// 单元格，这里统一按 Canceled 收敛。否则它们会以 "• Running ..." 永久
	// 驻留 transcript 并钉住 ActiveBand（线上
	// session_20260918172548_iHgz994o 在取消后残留 "• Running grep"）。
	sweptToolCells := 0
	if b.renderEncoder != nil {
		if changes := b.renderEncoder.FinalizeOpenToolCells(encoding.StatusCanceled); changes != nil && len(changes.Changes) > 0 {
			sweptToolCells = len(changes.Changes)
			b.applyChangeSet(changes)
		}
	}
	b.renderMu.Unlock()
	if sweptToolCells > 0 && b.session != nil {
		writeSessionDebugInfo(
			b.session,
			fmt.Sprintf("[runtime-event] BeginRun closed %d orphaned tool cell(s) from the previous run as canceled", sweptToolCells),
			false,
		)
		if b.session.Interaction != nil && b.session.Interaction.UnifiedRendererEnabled() {
			b.session.Interaction.postTranscriptSnapshotFromBridge(b)
		}
	}
	b.logMu.Lock()
	b.activeRunPrompt = b.nextRunPrompt
	b.nextRunPrompt = ""
	b.requestLogState = make(map[string]*chatRuntimeRequestLogState)
	b.traceLatestRequestKey = make(map[string]string)
	b.latestRequestKey = ""
	b.loggedToolCalls = make(map[string]struct{})
	b.loggedToolResults = make(map[string]struct{})
	b.toolCallStartedAt = make(map[string]time.Time)
	b.toolExecutionCalls = nil
	b.toolSummaryLogged = false
	b.logMu.Unlock()
	if b.session != nil && b.session.Interaction != nil {
		seq := b.session.Interaction.ResetRunStateKind(kind)
		b.renderMu.Lock()
		if b.runEpoch == runEpoch {
			b.internalRunStatusSeq = seq
		}
		b.renderMu.Unlock()
		b.session.Interaction.SetAgentStage(chatAgentStagePlanning)
	}
	if b.session != nil && b.session.TitleNotifier != nil {
		b.session.TitleNotifier.ClearTools()
	}
}

// chatRuntimeEventDrainSnapshot 描述一次 drain 结算失败时仍在途的工作量。
// 它的用途是把两种完全不同的「没结算完」分开：
//   - 事件真的还没交付（还有未处理入队、critical 在途、deferred 积压）；
//   - 事件已经全部交付，只是渲染侧（UI actor / 视口）还在追赶。
//
// 只有前者才配得上「本轮失败」。
type chatRuntimeEventDrainSnapshot struct {
	Enqueued        uint64
	Processed       uint64
	CriticalPending uint64
	DeferredBacklog int
}

func (b *chatRuntimeEventBridge) drainSnapshot() chatRuntimeEventDrainSnapshot {
	snapshot := chatRuntimeEventDrainSnapshot{}
	if b == nil {
		return snapshot
	}
	b.progressMu.Lock()
	snapshot.Enqueued = b.enqueuedEvents
	snapshot.Processed = b.processedEvents
	b.progressMu.Unlock()
	b.streamMu.Lock()
	snapshot.CriticalPending = b.backlogCriticalRetained
	b.streamMu.Unlock()
	snapshot.DeferredBacklog = b.deferredBacklogSize()
	return snapshot
}

// undeliveredData 报告本次 drain 超时是否意味着有事件尚未交付。
func (s chatRuntimeEventDrainSnapshot) undeliveredData() bool {
	return s.Enqueued > s.Processed || s.CriticalPending > 0 || s.DeferredBacklog > 0
}

func (s chatRuntimeEventDrainSnapshot) describe() string {
	return fmt.Sprintf("enqueued=%d processed=%d critical_pending=%d deferred_backlog=%d",
		s.Enqueued, s.Processed, s.CriticalPending, s.DeferredBacklog)
}

func (b *chatRuntimeEventBridge) EndRun() {
	if b == nil {
		return
	}
	b.renderMu.Lock()
	endingEpoch := b.runEpoch
	adoptedTurnID := strings.TrimSpace(b.adoptedTurnID)
	adoptedRunEpoch := b.adoptedRunEpoch
	b.renderMu.Unlock()
	// A mailbox resume is a new event-adopted episode. Its session_start may
	// arrive while the previous foreground executor is still in its deferred
	// EndRun path. That EndRun belongs to the superseded foreground run and
	// must not close the adopted epoch; otherwise every resume stream event is
	// rejected as "event turn does not match active run" (live:
	// session_20261214204908_pu7Un5Dk, 2026-12-14 20:50).
	if adoptedTurnID != "" && adoptedRunEpoch == endingEpoch {
		if b.session != nil {
			writeSessionDebugInfo(
				b.session,
				fmt.Sprintf("[runtime-event] EndRun skipped for superseded foreground run turn_id=%q epoch=%d", adoptedTurnID, endingEpoch),
				false,
			)
		}
		return
	}
	b.flushBacklogBounded(chatStreamFlushBudget)
	// Events that overflowed the bounded queue are delivered by the backlog
	// worker. Give it a bounded window to reach the queue before the drain
	// barrier runs; otherwise the turn's terminal events would land after the
	// barrier and could be dropped as stale while the UI is behind.
	if !b.waitDeferredDrain(b.deferredDrainTimeout()) && b.session != nil {
		writeSessionDebugInfo(
			b.session,
			"[runtime-event] ordered backlog did not drain before run end; remaining events will be delivered asynchronously",
			false,
		)
	}
	if !b.WaitForCurrentEvents(b.endRunDrainTimeout()) {
		snapshot := b.drainSnapshot()
		// 只有「确实还有事件没交付」才判本轮失败。渲染侧滞后（UI actor 仍在追赶）
		// 曾经也被判失败：真实会话 session_20260924161011_sSHP4F7o 在
		// 2026-09-24 16:11 / 16:32 / 16:40 每一轮都因此 session_end success=false，
		// 连带把随后到达的提问回答落在「已失败的本轮」上（回答被接受、续跑事件
		// 却被 turn-ownership 守卫丢弃），页面表现为「回答没有提交到服务器」。
		if snapshot.undeliveredData() {
			b.markEndRunDrainTimeout()
			// The settle predicate above already waits for criticalPending to reach
			// zero; if it timed out, account for the in-flight critical events
			// instead of leaving the degradation invisible (§6.1.5).
			b.recordCriticalShutdownIfPending()
		}
		verdict := "no undelivered events; finalizing run as success"
		if snapshot.undeliveredData() {
			verdict = "finalizing run as failed"
		}
		writeSessionDebugInfo(
			b.session,
			fmt.Sprintf("[runtime-event] EndRun drain timeout %s (%s)", snapshot.describe(), verdict),
			false,
		)
	}
	// Stop the run-active log window before finalization so the run-end
	// render/log work is not double-counted. The render epoch itself stays
	// open for ambient background events (for example async team orchestration)
	// until the next BeginRun advances it.
	b.renderMu.Lock()
	if b.runEpoch != endingEpoch {
		b.renderMu.Unlock()
		return
	}
	turnID := b.activeTurnID
	if turnID == "" {
		turnID = b.executorTurnID
	}
	runKind := b.runKind
	internalRunFinalizedTurnID := b.internalRunFinalizedTurnID
	internalRunStatusSeq := b.internalRunStatusSeq
	if !b.internalRunStartedAt.IsZero() && b.runActive {
		b.internalRunElapsed = time.Since(b.internalRunStartedAt)
	}
	internalRunElapsed := b.internalRunElapsed
	if b.activeTurnID != "" {
		b.retireTurnLocked(b.activeTurnID)
	}
	b.runActive = false
	if turnID != "" {
		// Keep the just-closed turn as the closing-tail reference: the runtime
		// may publish this turn's final assistant_message / session_end after
		// the executor returned and this barrier already closed the run
		// (2026-10-04 live session_20260930210352_V5o7MDYL: EndRun settled at
		// 18:57:03, the terminal batch arrived 18:57:05-06 and was dropped as
		// "event turn does not match active run").
		b.lastClosedTurnID = turnID
	}
	b.markRunClosed()
	b.renderMu.Unlock()
	b.finalizeOpenUnifiedStreamsAtRunEnd()
	b.logRunEndFallback()
	if b.session != nil && b.session.TitleNotifier != nil {
		b.session.TitleNotifier.ClearTools()
	}
	if b.session != nil && b.session.Interaction != nil {
		// Codex-aligned: natural turn completion returns the composer to idle/Ready.
		// Keep Stopping only while interrupt cleanup (actor stop / lease release)
		// is still in flight. Once cleanup finishes, return to Ready even if the
		// interrupted flag remains set until the next ResetInterrupt().
		stage := chatAgentStageIdle
		if b.session.IsInterrupted() && b.session.isInterruptCleanupInFlight() {
			stage = chatAgentStageStopping
		} else if b.RunError() != nil {
			stage = chatAgentStageFailed
		}
		if runKind == chatRunKindInternal {
			// A consumed receipt or a successful episode is not enough: only
			// the actor's durable logical-turn finalization edge may publish the
			// completion summary. Parked, canceled and failed episodes stay
			// without "Worked for".
			finalized := turnID != "" && internalRunFinalizedTurnID == turnID
			b.session.Interaction.FinishInternalRun(internalRunStatusSeq, internalRunElapsed, stage, finalized)
		} else {
			b.session.Interaction.SetAgentStage(stage)
		}
	}
	flushChatSessionLog(b.session)
	b.writePromptIfIdle()
	// P1-1b：把本轮新增的 late action 拒绝计数上报到 EventBus（→ usageanalytics
	// "fence" 来源）。无增量 / 无宿主总线时静默跳过。
	b.publishRenderFenceDrops(turnID)
}

func (b *chatRuntimeEventBridge) markEndRunDrainTimeout() {
	if b == nil {
		return
	}
	err := fmt.Errorf("runtime event EndRun drain timeout: critical lifecycle delivery may still be pending")
	b.setRunError(err)
	if b.session != nil {
		writeSessionDebugInfo(b.session, "[runtime-event] EndRun drain timeout; finalizing run as failed while critical lifecycle delivery remains recoverable", false)
	}
}

// finalizeOpenUnifiedStreamsAtRunEnd is the fail-closed terminal boundary for
// runtimes that return through cancellation/error handling without publishing
// a final assistant.message, llm.request.finished, or session.end event. The
// encoder mutates the existing semantic item in place and the coordinator only
// receives semantic actions; no legacy surface/raw-terminal fallback exists.
func (b *chatRuntimeEventBridge) finalizeOpenUnifiedStreamsAtRunEnd() {
	if b == nil || b.renderEncoder == nil {
		return
	}
	status := encoding.StatusCompleted
	eventType := runtimechat.EventSessionEnd
	payload := map[string]interface{}{"success": true, "source": "bridge_end_run"}
	if b.session != nil && b.session.IsInterrupted() {
		status = encoding.StatusCanceled
		eventType = runtimechat.EventSessionInterrupted
		payload["success"] = false
		payload["error"] = "run interrupted"
	} else if runErr := b.RunError(); runErr != nil {
		status = encoding.StatusFailed
		payload["success"] = false
		payload["error"] = runErr.Error()
	}

	b.renderMu.Lock()
	changes := b.renderEncoder.FinalizeOpenStreams(status)
	changed := changes != nil && len(changes.Changes) > 0
	if changed {
		b.applyChangeSet(changes)
		b.appendEventLog(runtimeevents.Event{
			Type:      eventType,
			Timestamp: time.Now().UTC(),
			Payload:   payload,
		})
	}
	b.renderMu.Unlock()
	if !changed || b.session == nil || b.session.Interaction == nil || !b.session.Interaction.UnifiedRendererEnabled() {
		return
	}
	// The Scene is committed before this callback. It can therefore emit the
	// fenced FinalizeActiveCellAction, reset coordinator-local compatibility
	// bookkeeping, and never write the partial body a second time.
	b.session.Interaction.FinalizeReasoningDelta()
	b.session.Interaction.FinalizeAssistantDelta()
	b.session.Interaction.postTranscriptSnapshotFromBridge(b)
}

func (b *chatRuntimeEventBridge) retireTurnLocked(turnID string) {
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		return
	}
	if b.retiredTurnIDs == nil {
		b.retiredTurnIDs = make(map[string]struct{})
	}
	if _, exists := b.retiredTurnIDs[turnID]; exists {
		return
	}
	b.retiredTurnIDs[turnID] = struct{}{}
	b.retiredTurnOrder = append(b.retiredTurnOrder, turnID)
	if len(b.retiredTurnOrder) <= chatRetiredTurnLimit {
		return
	}
	oldest := b.retiredTurnOrder[0]
	b.retiredTurnOrder = append([]string(nil), b.retiredTurnOrder[1:]...)
	delete(b.retiredTurnIDs, oldest)
}

func (b *chatRuntimeEventBridge) endRunDrainTimeout() time.Duration {
	if b != nil && b.session != nil && b.session.IsInterrupted() {
		return chatRuntimeInterruptedEndRunDrainTimeout
	}
	return chatRuntimeEndRunDrainTimeout
}

func chatRuntimeEventDrainTimeout(session *ChatSession, normal time.Duration) time.Duration {
	if session != nil && session.IsInterrupted() {
		return chatRuntimeInterruptedEndRunDrainTimeout
	}
	if normal <= 0 {
		return chatRuntimeEndRunDrainTimeout
	}
	return normal
}

func (b *chatRuntimeEventBridge) logRunEndFallback() {
	if b == nil || b.session == nil || b.session.Logger == nil {
		return
	}
	sessionID := b.primaryRuntimeSessionID()
	payload := map[string]interface{}{"success": true, "source": "bridge_end_run"}
	if runErr := b.RunError(); runErr != nil {
		payload["success"] = false
		payload["error"] = runErr.Error()
	} else if b.session.IsInterrupted() {
		payload["success"] = false
		payload["error"] = "run interrupted"
	}
	b.logSessionEnd(runtimeevents.Event{
		Type:      runtimechat.EventSessionEnd,
		SessionID: sessionID,
		Timestamp: time.Now().UTC(),
		Payload:   payload,
	})
}

func (b *chatRuntimeEventBridge) PrepareRunPrompt(prompt string) {
	if b == nil {
		return
	}
	b.logMu.Lock()
	defer b.logMu.Unlock()
	b.nextRunPrompt = prompt
}

func (b *chatRuntimeEventBridge) RunError() error {
	if b == nil {
		return nil
	}
	b.runMu.Lock()
	defer b.runMu.Unlock()
	return b.runErr
}

func (b *chatRuntimeEventBridge) Handle(event runtimeevents.Event) {
	if b == nil {
		return
	}
	if b.session != nil && b.isPrimarySessionEvent(event) {
		b.session.observeMailboxPhase(event)
	}
	if event.Type == runtimechat.EventToolFinished {
		b.rememberTodoSnapshotFromEvent(event)
	}
	b.maybeAdoptPrimaryRunTurn(event)
	// 已被 EndRun 终结、随后又被提问回答继续的挂起轮：它的事件带的是已
	// retire 的 turn id，若不在这里复活 run 上下文，整段续跑
	// （tool.completed、LLM 续写、assistant_message）都会被
	// turn-ownership 守卫丢弃 —— 模型其实继续跑了，页面却毫无反应，用户
	// 只能读成「回答没有提交到服务器」。见 expectResumedTurnAfterAnswer。
	b.maybeAdoptResumedPrimaryTurn(event)
	size := runtimeevents.ApproximateEventBytes(event)
	if size < 1 {
		size = 1
	}
	if isMergeableStreamEvent(event.Type) {
		// Streaming deltas must never block the LLM callback chain. While the
		// bounded queue is full they are coalesced into the ordered backlog and
		// delivered head-first the moment a slot frees; a UI stall therefore
		// degrades to fewer, larger redraws instead of a dead turn.
		b.enqueueStreamEvent(event, size)
		return
	}
	// Every non-streaming event shares the single ordered backlog with the
	// streaming family. A terminal assistant_message still supersedes its own
	// turn/stream's coalesced text first (reasoning of the same stream stays
	// queued ahead of the terminal; other streams are untouched), but nothing
	// may bypass a non-empty backlog: later tool/llm events are retained
	// behind earlier reasoning instead of overtaking it. Critical events keep
	// their never-drop guarantee by being admitted beyond the soft caps.
	if isAssistantStreamTerminalEvent(event) {
		b.dropPendingStreamsForTerminal(event)
	}
	budget := chatRuntimeNonStreamEnqueueBudget
	if b.eventIsCritical(event.Type) {
		budget = 0
	}
	if !b.enqueueNonStreamEvent(event, size, budget) {
		b.deferRuntimeEvent(event, size)
	}
}

// rememberTodoSnapshotFromEvent caches the newest todos snapshot at the event
// ingress (before queueing/coalescing can delay or drop it): busy-time /todos
// executes immediately, so the UI path is not guaranteed to have consumed this
// event yet. Only primary-session events are kept — a subagent transcript must
// never leak into the parent session's task panel.
func (b *chatRuntimeEventBridge) rememberTodoSnapshotFromEvent(event runtimeevents.Event) {
	if b == nil || b.session == nil {
		return
	}
	primarySessionID := b.primaryRuntimeSessionID()
	if sessionID := strings.TrimSpace(event.SessionID); sessionID != "" && primarySessionID != "" && sessionID != primarySessionID {
		return
	}
	snapshot := chatWebTodoSnapshotFromToolPayload(event.Payload)
	if snapshot == nil {
		return
	}
	b.session.rememberChatTodoSnapshot(primarySessionID, snapshot)
}

// isCriticalSubagentLifecycleEvent identifies control-plane outcomes that
// must remain observable after their initiating turn has retired. Started and
// progress events intentionally remain ordinary; terminal state is the
// authoritative recovery record.
func isCriticalSubagentLifecycleEvent(eventType string) bool {
	switch strings.ToLower(strings.TrimSpace(eventType)) {
	case "subagent.completed", "subagent.denied",
		"subagent.batch.completed", "subagent.batch.failed",
		"subagent.batch.canceled", "subagent.batch.cancelled",
		"subagent.batch.timed_out", "subagent.batch.orphaned",
		"subagent.batch.circuit_open":
		return true
	default:
		return false
	}
}

// eventIsCritical reports whether an event must use the critical reserve and
// the asynchronous retry channel. In `off`/`observe` mode this is exactly the
// legacy subagent lifecycle set, so the previous delivery behaviour is
// untouched; `enforce` widens it to the classified critical set (§6.1.1).
func (b *chatRuntimeEventBridge) eventIsCritical(eventType string) bool {
	if b != nil && b.classifyMode == chatEventClassifyEnforce {
		return classifyChatRuntimeEvent(eventType) == eventClassCritical
	}
	return isCriticalSubagentLifecycleEvent(eventType)
}

// chatRuntimeDeferredDropLogInterval collapses the per-drop debug lines emitted
// while the deferred backlog is full into one line per interval. The first drop
// is always logged so the degraded state is never silent.
const chatRuntimeDeferredDropLogInterval = 64

func shouldLogDeferredDrop(dropped uint64) bool {
	return dropped == 1 || dropped%chatRuntimeDeferredDropLogInterval == 0
}

// deferRuntimeEvent appends an event to the single ordered backlog. It is the
// only retention path: streaming deltas, coalescible latest-wins events and
// ordered/critical events all queue here, and no family may bypass a non-empty
// backlog into the bounded queue. The publisher returns immediately and
// runBacklogWorker delivers the head FIFO as soon as the consumer frees
// capacity; a permanently stalled UI degrades to bounded, attributed drops for
// non-critical families instead of unbounded memory.
//
// critical events are never dropped: they are admitted beyond the soft caps
// (control-plane event rate keeps this bounded in practice) and EndRun's drain
// barrier accounts for them at shutdown. 之前的实现允许 critical/stream 两个
// 家族互相越队（"critical retry overtakes" / "stream overtakes deferred"），
// 实时渲染因此出现顺序错乱——回放正确、实时错乱。单一车道让跨家族顺序由
// 构造保证。
//
// Dropping runs on the publisher's goroutine, so the per-drop debug write is
// throttled (one line per chatRuntimeDeferredDropLogInterval drops; the first
// drop is always logged). Every drop is still forwarded to the exec event
// bridge.
func (b *chatRuntimeEventBridge) deferRuntimeEvent(event runtimeevents.Event, size int64) bool {
	if b == nil {
		return false
	}
	if size < 1 {
		size = 1
	}
	q := &chatRuntimeQueuedEvent{
		event:            event,
		size:             size,
		queuedAt:         time.Now(),
		stampAtAdmission: true,
	}
	b.streamMu.Lock()
	ok := b.appendBacklogSlotLocked(q, b.backlogClass(event))
	b.streamMu.Unlock()
	if ok {
		b.ensureBacklogWorker()
	}
	return ok
}

// backlogClass resolves the delivery class under the active classification
// mode. In off/observe modes classification-based merging/eviction stays off
// (the env switch remains the rollback for those policies), but the single
// ordered backlog itself stays in force in every mode: ordering is not a
// policy.
func (b *chatRuntimeEventBridge) backlogClass(event runtimeevents.Event) chatEventClass {
	if isMergeableStreamEvent(event.Type) {
		return eventClassStream
	}
	if b != nil && b.classifyMode != chatEventClassifyOff {
		// observe 模式“只计数不改变策略”：合并/驱逐被禁用，但丢弃仍按类归因。
		return classifyChatRuntimeEvent(event.Type)
	}
	if b != nil && b.eventIsCritical(event.Type) {
		return eventClassCritical
	}
	return eventClassOrdered
}

// appendBacklogSlotLocked admits one event into the ordered backlog under
// streamMu. It merges only in order-preserving ways: streaming deltas fold
// into the tail slot of the same stream (or a contiguous sequence), and a
// coalescible event replaces its own existing slot in place. Everything else
// appends; budget arbitration never reorders survivors.
func (b *chatRuntimeEventBridge) appendBacklogSlotLocked(q *chatRuntimeQueuedEvent, class chatEventClass) bool {
	if q == nil {
		return false
	}
	if q.size < 1 {
		q.size = 1
	}
	if class == eventClassStream {
		if n := len(b.backlog); n > 0 {
			last := b.backlog[n-1]
			if last != nil && isMergeableStreamEvent(last.event.Type) &&
				(streamMergeIdentityEqual(last.event, q.event) || contiguousStreamEvent(last.event, q.event)) {
				return b.mergeStreamSlotLocked(last, q)
			}
		}
		return b.pushBacklogSlotLocked(q, class)
	}
	if class == eventClassCoalescible && b.classifyMode == chatEventClassifyEnforce {
		if key := chatEventCoalesceKey(q.event); key != "" {
			q.key = key
			if slot := b.backlogIndex[key]; slot != nil {
				b.mergeLatestWinsSlotLocked(slot, q)
				return true
			}
		}
	}
	return b.pushBacklogSlotLocked(q, class)
}

// pushBacklogSlotLocked appends a new slot, applying the bounded-backlog
// policy: evict the oldest coalescible slot when the soft caps are hit, then
// drop (with attribution) non-critical overflow; critical events are admitted
// beyond the caps and counted as retained-critical until delivered.
func (b *chatRuntimeEventBridge) pushBacklogSlotLocked(q *chatRuntimeQueuedEvent, class chatEventClass) bool {
	if class == eventClassStream {
		// 流家族沿用既有软预算：assistant 文本增量超限保留（中间步骤没有
		// run 级终稿可复原），其它流家族超限丢弃并计数。
		if len(b.backlog) >= chatStreamCoalescePendingLimit ||
			b.backlogBytes+q.size > chatStreamCoalescePendingByteLimit {
			if !assistantStreamDeltaMustNotDrop(q.event) {
				b.recordStreamDropLocked(q.event, q.size)
				b.logStreamOverflow(q.event, "coalesced stream pending budget exceeded; delta dropped")
				return false
			}
			b.recordStreamRetentionLocked(q.event, q.size)
			b.logStreamOverflow(q.event, "coalesced stream pending budget exceeded; assistant delta retained")
		}
	}
	critical := class == eventClassCritical
	if b.backlogFullLocked(q.size) && b.classifyMode == chatEventClassifyEnforce {
		if evicted := b.evictOldestCoalescibleLocked(); evicted != nil {
			b.backlogEvicted++
			b.recordEvictedTypeLocked(evicted.event.Type)
			b.publishEventDegradationLocked(true)
		}
	}
	if b.backlogFullLocked(q.size) && !critical {
		if !assistantStreamDeltaMustNotDrop(q.event) {
			b.backlogDropped++
			if b.classifyMode != chatEventClassifyOff {
				b.recordBacklogDropLocked(class, q.event.Type)
			}
			b.publishEventDegradationLocked(true)
			dropped := b.backlogDropped
			if shouldLogDeferredDrop(dropped) {
				b.logLateRuntimeEvent(q.event, fmt.Sprintf("ordered backlog full; event dropped (dropped_total=%d class=%s type=%s)", dropped, class, q.event.Type))
			} else {
				b.forwardLateRuntimeEvent(q.event)
			}
			return false
		}
	}
	b.backlog = append(b.backlog, q)
	b.backlogBytes += q.size
	if q.key != "" {
		if b.backlogIndex == nil {
			b.backlogIndex = make(map[string]*chatRuntimeQueuedEvent)
		}
		b.backlogIndex[q.key] = q
	}
	if critical {
		b.backlogCriticalRetained++
		if b.backlogCriticalRetained > b.backlogCriticalPeak {
			b.backlogCriticalPeak = b.backlogCriticalRetained
		}
	}
	b.recordBacklogPeaksLocked()
	return true
}

// mergeStreamSlotLocked folds an adjacent same-stream delta into the tail slot
// and preserves the contiguous-interval bookkeeping (visible sequence = tail,
// coalesced_from = interval start). Assistant text is retained past the soft
// byte budget; other stream families degrade by dropping (and counting) the
// overflow, mirroring the pre-existing stream policy.
func (b *chatRuntimeEventBridge) mergeStreamSlotLocked(last *chatRuntimeQueuedEvent, q *chatRuntimeQueuedEvent) bool {
	if last.size+q.size > chatStreamCoalesceEventByteLimit ||
		b.backlogBytes+q.size > chatStreamCoalescePendingByteLimit {
		if !assistantStreamDeltaMustNotDrop(q.event) {
			b.recordStreamDropLocked(q.event, q.size)
			b.logStreamOverflow(q.event, "coalesced stream payload exceeded byte limit; delta dropped")
			return false
		}
		b.recordStreamRetentionLocked(q.event, q.size)
		b.logStreamOverflow(q.event, "coalesced stream payload exceeded byte limit; assistant delta retained")
	}
	from, hasFrom := streamCoalescedFrom(last.event)
	if !hasFrom {
		if seq, ok := assistantEventSequence(last.event); ok && seq > 0 {
			from, hasFrom = seq, true
		}
	}
	// P0-3：缓冲累积合并（语义与 mergeStreamEvents 一致）；仅当命中
	// 「槽位无文本 ⇒ 整事件替换」分支时才整体替换槽位事件。
	if !last.mergeStreamEventIntoSlot(q.event) {
		last.event = q.event
		last.streamAcc = nil
	}
	if seq, ok := assistantEventSequence(q.event); ok {
		last.event.Payload["sequence"] = seq
	}
	if hasFrom {
		last.event.Payload[streamCoalescedFromKey] = from
	}
	last.size += q.size
	if last.size < 1 {
		last.size = 1
	}
	b.backlogBytes += q.size
	b.recordBacklogPeaksLocked()
	return true
}

// mergeLatestWinsSlotLocked keeps one slot per coalescible key: the slot keeps
// its queue position (order untouched) and carries the newest value. Delivery
// reads the slot under streamMu only, so an in-place update is always safe and
// the superseded snapshot value is intentionally replaced.
func (b *chatRuntimeEventBridge) mergeLatestWinsSlotLocked(slot *chatRuntimeQueuedEvent, q *chatRuntimeQueuedEvent) {
	b.backlogBytes += q.size - slot.size
	slot.event = q.event
	slot.size = q.size
	if b.backlogBytes < 0 {
		b.backlogBytes = 0
	}
	b.backlogMerged++
	b.recordBacklogPeaksLocked()
	b.publishEventDegradationLocked(false)
}

// backlogFullLocked reports whether admitting size more bytes would exceed
// either ordered-backlog cap. Callers must hold streamMu.
func (b *chatRuntimeEventBridge) backlogFullLocked(size int64) bool {
	return len(b.backlog) >= chatRuntimeDeferredEventLimit ||
		b.backlogBytes+size > chatRuntimeDeferredEventByteLimit
}

// evictOldestCoalescibleLocked removes the oldest coalescible slot (scanning
// from the head, i.e. oldest first) so a newer event can be admitted. Ordered
// events are never evicted: they keep FIFO relative order and are only dropped
// — with accounting — when nothing coalescible can make room.
func (b *chatRuntimeEventBridge) evictOldestCoalescibleLocked() *chatRuntimeQueuedEvent {
	for index, slot := range b.backlog {
		if slot == nil {
			continue
		}
		if classifyChatRuntimeEvent(slot.event.Type) != eventClassCoalescible {
			continue
		}
		// 在途槽位同样可以被驱逐：消费者停摆时队首往往正是唯一的 coalescible
		// 槽位，若跳过它，腾挪将永不生效，ordered 事件只能被丢弃。worker 用
		// "队首仍是自己"的判据放弃后续弹出，该槽位的 pending 最新值随之降级——
		// 这正是 §6.1.4 允许的 "coalescible 丢弃优先于 ordered"。
		b.backlog = append(b.backlog[:index], b.backlog[index+1:]...)
		b.backlogBytes -= slot.size
		if b.backlogBytes < 0 {
			b.backlogBytes = 0
		}
		if slot.key != "" && b.backlogIndex[slot.key] == slot {
			delete(b.backlogIndex, slot.key)
		}
		return slot
	}
	return nil
}

func (b *chatRuntimeEventBridge) recordBacklogPeaksLocked() {
	if len(b.backlog) > b.backlogPeakPending {
		b.backlogPeakPending = len(b.backlog)
	}
	if b.backlogBytes > b.backlogPeakBytes {
		b.backlogPeakBytes = b.backlogBytes
	}
}

// chatRuntimeDroppedByTypeLimit bounds the per-type attribution maps so a
// pathological stream of distinct event types cannot grow them without bound.
const chatRuntimeDroppedByTypeLimit = 16

func (b *chatRuntimeEventBridge) recordBacklogDropLocked(class chatEventClass, eventType string) {
	if b.backlogDroppedByClass == nil {
		b.backlogDroppedByClass = make(map[chatEventClass]uint64)
	}
	b.backlogDroppedByClass[class]++
	b.backlogDroppedByType = recordChatEventTypeCount(b.backlogDroppedByType, eventType)
}

func (b *chatRuntimeEventBridge) recordEvictedTypeLocked(eventType string) {
	b.backlogEvictedByType = recordChatEventTypeCount(b.backlogEvictedByType, eventType)
}

// recordChatEventTypeCount bumps the (bounded) per-type counter, folding new
// types into "other" once the map is full.
func recordChatEventTypeCount(counts map[string]uint64, eventType string) map[string]uint64 {
	typ := strings.ToLower(strings.TrimSpace(eventType))
	if typ == "" {
		typ = "unknown"
	}
	if counts == nil {
		counts = make(map[string]uint64)
	}
	if _, ok := counts[typ]; !ok && len(counts) >= chatRuntimeDroppedByTypeLimit {
		typ = "other"
	}
	counts[typ]++
	return counts
}

// ensureBacklogWorker starts the single delivery worker when the backlog is
// non-empty and no worker is running. Started by every retention path so the
// consumer never has to wait for the next ingress call to make progress.
func (b *chatRuntimeEventBridge) ensureBacklogWorker() {
	if b == nil {
		return
	}
	b.streamMu.Lock()
	start := len(b.backlog) > 0 && !b.streamWorkerRunning
	if start {
		b.streamWorkerRunning = true
	}
	b.streamMu.Unlock()
	if start {
		go b.runBacklogWorker()
	}
}

// runBacklogWorker delivers the ordered backlog head-first as the consumer
// frees capacity; it exits when the backlog is empty. It is the only retry
// loop, so stream/non-stream families cannot reorder against each other.
func (b *chatRuntimeEventBridge) runBacklogWorker() {
	for {
		b.streamMu.Lock()
		empty := len(b.backlog) == 0
		delivered := false
		if !empty {
			delivered = b.tryDeliverBacklogHeadLocked()
		}
		if empty {
			b.streamWorkerRunning = false
		}
		b.streamMu.Unlock()
		if empty {
			return
		}
		if !delivered {
			time.Sleep(chatRuntimeDeferredRetryInterval)
		}
	}
}

// tryDeliverBacklogHead attempts one atomic delivery of the backlog head.
func (b *chatRuntimeEventBridge) tryDeliverBacklogHead() bool {
	if b == nil {
		return false
	}
	b.streamMu.Lock()
	defer b.streamMu.Unlock()
	return b.tryDeliverBacklogHeadLocked()
}

// tryDeliverBacklogHeadLocked implements the single non-blocking delivery
// attempt. Delivery and queue mutation share streamMu, so publishers may merge
// or replace the head while it waits without lost or duplicated text: there is
// no separate "in flight" window. Stream slots keep their ingress epoch
// (stale-run deltas are rejected at consume time); non-stream slots are stamped
// with the current epoch at admission, so terminal/control events may cross a
// run boundary. Caller holds streamMu.
func (b *chatRuntimeEventBridge) tryDeliverBacklogHeadLocked() bool {
	if len(b.backlog) == 0 {
		return false
	}
	head := b.backlog[0]
	if head == nil {
		b.backlog = b.backlog[1:]
		return true
	}
	// P0-3：合并槽位投递独立 payload 副本（累积文本物化进副本），失败尝试
	// 零拷贝；普通未合并槽位保持原事件别名语义不变。
	deliveredEvent := head.event
	if head.streamAcc != nil {
		deliveredEvent.Payload = head.streamMaterializedPayload()
	}
	ok := false
	if head.stampAtAdmission {
		b.renderMu.Lock()
		epoch := b.runEpoch
		b.renderMu.Unlock()
		q := chatRuntimeQueuedEvent{
			event:            deliveredEvent,
			size:             head.size,
			epoch:            epoch,
			queuedAt:         head.queuedAt,
			stampAtAdmission: true,
		}
		ok = b.trySendQueuedToBoundedQueue(&q)
	} else {
		// Stream slots must stay in the backlog — the only merge surface —
		// while a stream write is in flight. Promoting the head into the
		// bounded queue during an in-flight write moves the merge window out
		// of the backlog: a delta arriving after the promotion finds an empty
		// backlog and cannot fold into the pending text, so one stall splits
		// into several small redraws (TestChatRuntimeEvents_
		// CoalescesStreamingDeltasWhileQueueBacksUp flaked on exactly this).
		// The worker retries; run() pumps the backlog as soon as the current
		// write returns and clears the flag.
		if b.streamWriteInFlight {
			return false
		}
		q := chatRuntimeQueuedEvent{
			event:    deliveredEvent,
			size:     head.size,
			epoch:    head.epoch,
			queuedAt: head.queuedAt,
		}
		ok = b.trySendStreamEvent(&q)
	}
	if !ok {
		return false
	}
	b.popBacklogHeadLocked(head)
	return true
}

// popBacklogHeadLocked removes a delivered head slot and releases its index
// and critical-retention accounting. Caller holds streamMu.
func (b *chatRuntimeEventBridge) popBacklogHeadLocked(head *chatRuntimeQueuedEvent) {
	b.backlog = b.backlog[1:]
	b.backlogBytes -= head.size
	if b.backlogBytes < 0 {
		b.backlogBytes = 0
	}
	if head.key != "" && b.backlogIndex[head.key] == head {
		// The slot left the queue: drop its merge index so a later event with
		// the same key starts a fresh slot instead of merging into a detached
		// one.
		delete(b.backlogIndex, head.key)
	}
	if b.eventIsCritical(head.event.Type) && b.backlogCriticalRetained > 0 {
		b.backlogCriticalRetained--
	}
}

// trySendQueuedToBoundedQueue admits one non-stream slot to the bounded queue
// under the existing reserve/byte-accounting rules (critical events bypass the
// normal capacity reserve). Single attempt: callers retry.
func (b *chatRuntimeEventBridge) trySendQueuedToBoundedQueue(q *chatRuntimeQueuedEvent) bool {
	if q == nil || q.size < 1 {
		return false
	}
	critical := b.eventIsCritical(q.event.Type)
	if !b.tryReserveEventQueueBytes(q.size, critical) {
		return false
	}
	select {
	case b.eventQueue <- *q:
		b.progressMu.Lock()
		b.enqueuedEvents++
		b.progressMu.Unlock()
		return true
	default:
		b.releaseEventQueueBytes(q.size)
		return false
	}
}

// flushBacklogBounded delivers backlog entries head-first for at most budget.
// Entries that cannot be admitted within the budget stay in the backlog (never
// dropped here): terminal/final snapshots own content convergence, not the
// drain path.
func (b *chatRuntimeEventBridge) flushBacklogBounded(budget time.Duration) {
	if b == nil || budget <= 0 {
		return
	}
	deadline := time.Now().Add(budget)
	for {
		b.streamMu.Lock()
		empty := len(b.backlog) == 0
		var next runtimeevents.Event
		if !empty && b.backlog[0] != nil {
			next = b.backlog[0].event
		}
		b.streamMu.Unlock()
		if empty {
			return
		}
		if b.tryDeliverBacklogHead() {
			continue
		}
		if time.Now().After(deadline) {
			b.logLateRuntimeEvent(next, fmt.Sprintf("ordered backlog flush budget exceeded; remaining entries retained (pending=%d)", b.deferredBacklogSize()))
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// waitDeferredDrain waits (bounded) until the ordered backlog has been handed
// to the bounded queue. EndRun calls it before the ordinary drain barrier so
// end-of-run events that overflowed the queue are not lost.
func (b *chatRuntimeEventBridge) waitDeferredDrain(timeout time.Duration) bool {
	if b == nil || timeout <= 0 {
		return true
	}
	deadline := time.Now().Add(timeout)
	for {
		b.streamMu.Lock()
		pending := len(b.backlog)
		b.streamMu.Unlock()
		if pending == 0 {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
}

// deferredBacklogSize reports how many events are still waiting in the single
// ordered backlog. They were accepted by the bridge but have not reached the
// bounded render queue, so the enqueued/processed counters cannot account for
// them.
func (b *chatRuntimeEventBridge) deferredBacklogSize() int {
	if b == nil {
		return 0
	}
	b.streamMu.Lock()
	defer b.streamMu.Unlock()
	return len(b.backlog)
}

// deferredQueueStats reports the ordered backlog for diagnostics: pending/bytes
// are the current backlog, dropped counts non-critical events discarded after a
// stalled consumer exceeded the backlog caps (/debug).
func (b *chatRuntimeEventBridge) deferredQueueStats() (pending int, queuedBytes int64, dropped uint64) {
	if b == nil {
		return 0, 0, 0
	}
	b.streamMu.Lock()
	defer b.streamMu.Unlock()
	return len(b.backlog), b.backlogBytes, b.backlogDropped
}

// chatDeferredQueueClassStats is the classification-aware view of the event
// bridge exposed to /debug/chat/status (§6.1.6). Maps use plain string keys so
// the JSON encoder and the text renderer can both consume them directly.
type chatDeferredQueueClassStats struct {
	Mode                string
	Merged              uint64
	Evicted             uint64
	DroppedByClass      map[string]uint64
	DroppedByType       map[string]uint64
	EvictedByType       map[string]uint64
	PeakPending         int
	PeakBytes           int64
	CriticalPending     uint64
	CriticalPeakPending uint64
	CriticalAtShutdown  uint64
	Degraded            bool
}

// chatStreamQueueStats is the stream-specific pressure view. Retained and
// dropped counters are intentionally separate: assistant text is retained
// beyond the soft budget when no authoritative terminal snapshot exists,
// whereas reasoning/other stream families may be dropped for liveness.
type chatStreamQueueStats struct {
	Pending                int
	Bytes                  int64
	OldestPendingAge       time.Duration
	RetainedEvents         uint64
	RetainedBytes          uint64
	DroppedEvents          uint64
	DroppedBytes           uint64
	RetainedByType         map[string]uint64
	DroppedByType          map[string]uint64
	OverflowLogsSuppressed uint64
}

// chatEventBridgeDegradation 是给 TUI 状态行读取的无锁降级摘要
// （docs/plan/ui-event-bridge-drop-hardening.md §6.2 第 3 条）。它只回答
// "本 run 内是否发生过合并/驱逐/丢弃"，不替代 /debug 的完整真相。
type chatEventBridgeDegradation struct {
	Merged  uint64
	Evicted uint64
	Dropped uint64
}

// eventDegradationPublishInterval 限制热点路径（合并）的摘要发布频率，
// 避免每个事件都分配一次快照；丢弃/驱逐路径强制立即发布。
const eventDegradationPublishInterval = time.Second

// publishEventDegradationLocked 在持有 streamMu 时刷新无锁降级摘要。
// force=true 用于丢弃/驱逐这种必须立刻可见的降级。
func (b *chatRuntimeEventBridge) publishEventDegradationLocked(force bool) {
	if b == nil {
		return
	}
	if b.backlogDropped == 0 && b.backlogEvicted == 0 && b.backlogMerged == 0 {
		return
	}
	if !force {
		now := time.Now().UnixNano()
		last := b.degradationPublishedAt.Load()
		if last != 0 && now-last < int64(eventDegradationPublishInterval) {
			return
		}
	}
	b.degradationPublishedAt.Store(time.Now().UnixNano())
	b.degradation.Store(&chatEventBridgeDegradation{
		Merged:  b.backlogMerged,
		Evicted: b.backlogEvicted,
		Dropped: b.backlogDropped,
	})
}

// DegradationSnapshot 返回当前 run 的降级摘要（无锁，可任意 goroutine 调用）。
// 从未发生合并/驱逐/丢弃时返回 false。
func (b *chatRuntimeEventBridge) DegradationSnapshot() (chatEventBridgeDegradation, bool) {
	if b == nil {
		return chatEventBridgeDegradation{}, false
	}
	snap := b.degradation.Load()
	if snap == nil {
		return chatEventBridgeDegradation{}, false
	}
	return *snap, true
}

// chatRuntimeTurnBudgetWarningEvent 是 agent 侧 agent.turn.budget_warning 的类型
// 字面量（internal/agent.EventTurnBudgetWarning）。桥按事件类型字符串分派（与其它
// runtimechat.* 常量一致），不导入 agent 包，避免 CLI 与 agent 内部实现耦合。
// 2026-09-28 起 80% 水位不再向模型注入收尾提醒（token 对模型不设边界），TUI
// 状态行改为镜像这条**观测**事件。
const chatRuntimeTurnBudgetWarningEvent = "agent.turn.budget_warning"

// chatEventBridgeTurnBudget 是给 TUI 状态行读取的 turn 预算水位
// （§6.4 落点 B）。它只承载展示字段：进度行、水位等级与占比。
type chatEventBridgeTurnBudget struct {
	Line  string
	Level string
	Ratio float64
}

// TurnBudgetSnapshot 返回本 run 最近一次预算水位告警（无锁，可任意 goroutine
// 调用）。本 run 从未跨过 80% 水位时返回 false。
func (b *chatRuntimeEventBridge) TurnBudgetSnapshot() (chatEventBridgeTurnBudget, bool) {
	if b == nil {
		return chatEventBridgeTurnBudget{}, false
	}
	snap := b.turnBudget.Load()
	if snap == nil {
		return chatEventBridgeTurnBudget{}, false
	}
	return *snap, true
}

// observeTurnBudgetWarning 把 agent 循环的 80% 预算水位告警镜像成状态行可读的
// 预算水位（§6.4 落点 B：TUI 可见进度；2026-09-28 起源事件从
// system_reminder.injected 改为 agent.turn.budget_warning——水位只作观测，不再
// 有模型侧注入）。只认该事件类型且带非空进度行的载荷。
//
// 归属判定与其它状态镜像（applyLLMRequestStatus/applySessionCompactStatus）同源：
// 调用点已过 shouldSuppressMismatchedPrimaryTurnEvent，这里再要求主会话身份，
// 避免把子代理的预算水位画到父会话状态行上。
func (b *chatRuntimeEventBridge) observeTurnBudgetWarning(event runtimeevents.Event) {
	if b == nil || event.Type != chatRuntimeTurnBudgetWarningEvent {
		return
	}
	if !b.isPrimarySessionEvent(event) {
		return
	}
	line := strings.TrimSpace(payloadStringValue(event.Payload["turn_budget_line"]))
	if line == "" {
		return
	}
	ratio, _ := payloadFloatValue(event.Payload, "turn_budget_ratio")
	b.turnBudget.Store(&chatEventBridgeTurnBudget{
		Line:  line,
		Level: payloadStringValue(event.Payload["turn_budget_level"]),
		Ratio: ratio,
	})
}

// deferredQueueClassStats reports the classification counters. The legacy
// deferredQueueStats accessor stays unchanged so existing callers and the
// published /debug field names keep working (new fields only).
func (b *chatRuntimeEventBridge) deferredQueueClassStats() chatDeferredQueueClassStats {
	stats := chatDeferredQueueClassStats{}
	if b == nil {
		return stats
	}
	stats.Mode = b.classifyMode.String()
	b.streamMu.Lock()
	stats.Merged = b.backlogMerged
	stats.Evicted = b.backlogEvicted
	stats.PeakPending = b.backlogPeakPending
	stats.PeakBytes = b.backlogPeakBytes
	stats.DroppedByClass = formatChatEventClassCounts(b.backlogDroppedByClass)
	stats.DroppedByType = cloneChatEventTypeCounts(b.backlogDroppedByType)
	stats.EvictedByType = cloneChatEventTypeCounts(b.backlogEvictedByType)
	stats.CriticalPending = b.backlogCriticalRetained
	stats.CriticalPeakPending = b.backlogCriticalPeak
	b.streamMu.Unlock()
	b.progressMu.Lock()
	stats.CriticalAtShutdown = b.criticalAtShutdown
	stats.Degraded = b.eventBridgeDegraded
	b.progressMu.Unlock()
	return stats
}

// streamQueueStats returns a detached snapshot of stream pressure. The
// per-type maps are bounded by recordChatEventTypeCount and therefore cannot
// become an unbounded label/cardinality source.
func (b *chatRuntimeEventBridge) streamQueueStats() chatStreamQueueStats {
	stats := chatStreamQueueStats{}
	if b == nil {
		return stats
	}
	b.streamMu.Lock()
	stats.Pending = len(b.backlog)
	stats.Bytes = b.backlogBytes
	if stats.Pending > 0 {
		oldest := b.backlog[0].queuedAt
		if oldest.IsZero() {
			oldest = b.backlog[0].event.Timestamp
		}
		if !oldest.IsZero() {
			stats.OldestPendingAge = time.Since(oldest)
			if stats.OldestPendingAge < 0 {
				stats.OldestPendingAge = 0
			}
		}
	}
	stats.RetainedEvents = b.streamRetainedEvents
	stats.RetainedBytes = b.streamRetainedBytes
	stats.DroppedEvents = b.streamDroppedEvents
	stats.DroppedBytes = b.streamDroppedBytes
	stats.RetainedByType = cloneChatEventTypeCounts(b.streamRetainedByType)
	stats.DroppedByType = cloneChatEventTypeCounts(b.streamDroppedByType)
	b.streamMu.Unlock()
	b.streamOverflowLogMu.Lock()
	stats.OverflowLogsSuppressed = b.streamOverflowLogSuppressed
	b.streamOverflowLogMu.Unlock()
	return stats
}

func formatChatEventClassCounts(counts map[chatEventClass]uint64) map[string]uint64 {
	if len(counts) == 0 {
		return nil
	}
	formatted := make(map[string]uint64, len(counts))
	for class, count := range counts {
		formatted[class.String()] = count
	}
	return formatted
}

// formatChatEventCountMap renders a counter map deterministically
// ("coalescible=12 ordered=3") for the plain-text /debug output; an empty map
// yields "" so callers can skip the whole line.
func formatChatEventCountMap(counts map[string]uint64) string {
	if len(counts) == 0 {
		return ""
	}
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", key, counts[key]))
	}
	return strings.Join(parts, " ")
}

func cloneChatEventTypeCounts(counts map[string]uint64) map[string]uint64 {
	if len(counts) == 0 {
		return nil
	}
	cloned := make(map[string]uint64, len(counts))
	for typ, count := range counts {
		cloned[typ] = count
	}
	return cloned
}

// recordCriticalShutdownIfPending marks a run that ended while critical events
// were still retained in the ordered backlog. It never blocks (the bounded
// drain barrier already ran); the alternative to counting here is a silent
// loss (§6.1.5 EndRun). Returns true when something was recorded.
func (b *chatRuntimeEventBridge) recordCriticalShutdownIfPending() bool {
	if b == nil || b.classifyMode != chatEventClassifyEnforce {
		return false
	}
	b.streamMu.Lock()
	pending := b.backlogCriticalRetained
	b.streamMu.Unlock()
	if pending > 0 {
		b.progressMu.Lock()
		b.criticalAtShutdown += pending
		b.eventBridgeDegraded = true
		b.progressMu.Unlock()
		if b.session != nil {
			writeSessionDebugInfo(
				b.session,
				fmt.Sprintf("[runtime-event] EndRun left %d critical event(s) retained in the ordered backlog; recorded as critical_at_shutdown (degraded)", pending),
				false,
			)
		}
	}
	return pending > 0
}

// deferredDrainTimeout bounds the EndRun wait for the deferred backlog. The
// interrupted path keeps its much shorter budget so an aborted turn cannot
// stall on deferred delivery.
func (b *chatRuntimeEventBridge) deferredDrainTimeout() time.Duration {
	budget := chatRuntimeDeferredDrainBudget
	if timeout := b.endRunDrainTimeout(); timeout > 0 && timeout < budget {
		return timeout
	}
	return budget
}

// isMergeableStreamEvent reports whether the event carries monotonic streaming
// text that can be coalesced without loss: later deltas only extend (or, for
// snapshot-style providers, replace) earlier ones.
//
// assistantStreamAliasType 先把总线别名归一化：本地 ReAct loop 实际发出的是
// "assistant.reasoning"/"assistant.delta"（见 internal/agent/loop.go:1711 与
// encoder 的别名分支），而 streamEventText/mergeStreamEvents 按常量分支。
// 不归一化时别名事件即使进了流式路径也会取不到文本，合并时整条丢失。
func assistantStreamAliasType(eventType string) string {
	switch strings.ToLower(strings.TrimSpace(eventType)) {
	case "assistant.reasoning":
		return runtimechat.EventAssistantReasoning
	case "assistant.delta":
		return runtimechat.EventAssistantDelta
	default:
		return strings.ToLower(strings.TrimSpace(eventType))
	}
}

func isMergeableStreamEvent(eventType string) bool {
	switch assistantStreamAliasType(eventType) {
	case runtimechat.EventAssistantReasoning, runtimechat.EventAssistantDelta:
		// 点分隔别名同样按流式合并：漏掉别名会把高频流式事件降级为
		// ordered，在 deferred 队列压力下被整体丢弃（实测单会话
		// assistant.reasoning 丢弃 3.9 万条）。
		return true
	default:
		return false
	}
}

// isAssistantTextStreamEvent reports whether a stream event carries the
// assistant's visible answer text. Only this family is superseded by the
// terminal assistant_message snapshot: reasoning deltas belong to a separate
// content block, so the snapshot must not purge them.
func isAssistantTextStreamEvent(eventType string) bool {
	return assistantStreamAliasType(eventType) == runtimechat.EventAssistantDelta
}

// isReasoningStreamEvent reports whether a stream event carries a reasoning
// block. Reasoning renders as its own cell, so it is never purged by the
// assistant terminal snapshot (see dropPendingStreamsForTerminal).
func isReasoningStreamEvent(eventType string) bool {
	return assistantStreamAliasType(eventType) == runtimechat.EventAssistantReasoning
}

// isAssistantStreamTerminalEvent reports whether the event is the authoritative
// snapshot that supersedes any coalesced streaming deltas for its turn.
func isAssistantStreamTerminalEvent(event runtimeevents.Event) bool {
	return event.Type == runtimechat.EventAssistantMessage
}

// streamMergeIdentityEqual 判断两条流事件是否同一流身份（type/trace/turn/
// stream/sequence 全等）：命中即视为重传，折叠时保持槽位原文本。与旧
// streamMergeKey 字符串键等价，但不在每次 delta 入队时构造两段拼接串。
func streamMergeIdentityEqual(a, b runtimeevents.Event) bool {
	if a.Type != b.Type || a.TraceID != b.TraceID {
		return false
	}
	aTurn, aStream := assistantEventIdentity(a)
	bTurn, bStream := assistantEventIdentity(b)
	if aTurn != bTurn || aStream != bStream {
		return false
	}
	aSeq, aHas := assistantEventSequence(a)
	bSeq, bHas := assistantEventSequence(b)
	if aHas != bHas {
		return false
	}
	return !aHas || aSeq == bSeq
}

// enqueueStreamEvent admits one streaming delta without ever blocking the
// caller (the LLM stream callback). It goes straight to the bounded queue only
// when the ordered backlog is empty and no worker is delivering; otherwise it
// folds into the backlog tail (same stream or contiguous sequence) or appends
// a new slot. Once anything is retained, nothing may bypass it, so a slow
// consumer degrades to larger merged redraws instead of reordering the live
// display.
func (b *chatRuntimeEventBridge) enqueueStreamEvent(event runtimeevents.Event, size int64) {
	if b == nil {
		return
	}
	if size < 1 {
		size = 1
	}
	b.streamMu.Lock()
	// The epoch is captured NOW (streamMu → renderMu, consistent with the
	// rest of the bridge) and stamped on the queued event: a delta that
	// arrives after EndRun belongs to the old run and must be rejected by the
	// consume-time epoch check, never "whitened" into the new run by a later
	// delivery.
	b.renderMu.Lock()
	epoch := b.runEpoch
	b.renderMu.Unlock()
	q := &chatRuntimeQueuedEvent{event: event, size: size, epoch: epoch, queuedAt: time.Now()}
	if len(b.backlog) > 0 || b.streamWorkerRunning || b.streamWriteInFlight || b.streamQueueBusy() {
		// 消费者仍然落后（队列里还有未处理事件，或正在处理上一条）：此时
		// 逐条直投会让一次卡顿裂成多次小重绘，必须合并进单一有序车道。
		b.appendBacklogSlotLocked(q, eventClassStream)
		b.streamMu.Unlock()
		b.ensureBacklogWorker()
		return
	}
	if b.trySendStreamEvent(q) {
		b.streamMu.Unlock()
		return
	}
	b.appendBacklogSlotLocked(q, eventClassStream)
	b.streamMu.Unlock()
	b.ensureBacklogWorker()
}

// streamQueueBusy reports whether the bounded queue or the in-flight consumer
// still holds unprocessed work, i.e. whether the UI is behind. While behind,
// streaming deltas coalesce in the ordered backlog instead of being admitted
// one by one, so a slow consumer degrades to fewer, larger redraws.
func (b *chatRuntimeEventBridge) streamQueueBusy() bool {
	b.eventQueueMu.Lock()
	busy := len(b.eventQueue) > 0 || b.eventQueueBytes > 0
	b.eventQueueMu.Unlock()
	return busy
}

// contiguousStreamEvent reports whether incoming directly extends the pending
// entry's same stream: same type/trace/turn/stream and exactly the next
// sequence number. The two events keep distinct merge keys (sequence is part
// of the key), but coalescing them preserves order and text while using one
// bounded queue slot.
func contiguousStreamEvent(last, incoming runtimeevents.Event) bool {
	if last.Type != incoming.Type || last.TraceID != incoming.TraceID {
		return false
	}
	if !isMergeableStreamEvent(last.Type) || !isMergeableStreamEvent(incoming.Type) {
		return false
	}
	lastTurn, lastStream := assistantEventIdentity(last)
	incomingTurn, incomingStream := assistantEventIdentity(incoming)
	if lastTurn != incomingTurn || lastStream != incomingStream {
		return false
	}
	lastSeq, lastOK := assistantEventSequence(last)
	incomingSeq, incomingOK := assistantEventSequence(incoming)
	if !lastOK || !incomingOK || lastSeq == 0 || incomingSeq == 0 {
		return false
	}
	return incomingSeq > lastSeq && incomingSeq == lastSeq+1
}

func (b *chatRuntimeEventBridge) recordStreamRetentionLocked(event runtimeevents.Event, size int64) {
	if b == nil {
		return
	}
	if size < 0 {
		size = 0
	}
	b.streamRetainedEvents++
	b.streamRetainedBytes += uint64(size)
	b.streamRetainedByType = recordChatEventTypeCount(b.streamRetainedByType, event.Type)
}

func (b *chatRuntimeEventBridge) recordStreamDropLocked(event runtimeevents.Event, size int64) {
	if b == nil {
		return
	}
	if size < 0 {
		size = 0
	}
	b.streamDroppedEvents++
	b.streamDroppedBytes += uint64(size)
	b.streamDroppedByType = recordChatEventTypeCount(b.streamDroppedByType, event.Type)
}

// logStreamOverflow forwards every event to the structured late-event path,
// but rate-limits the human/debug line. A stream storm must not turn the
// diagnostic sink into another unbounded producer.
func (b *chatRuntimeEventBridge) logStreamOverflow(event runtimeevents.Event, reason string) {
	if b == nil {
		return
	}
	b.forwardLateRuntimeEvent(event)
	b.streamOverflowLogMu.Lock()
	b.streamOverflowLogCount++
	count := b.streamOverflowLogCount
	shouldLog := count == 1 || count%chatStreamOverflowLogInterval == 0
	if !shouldLog {
		b.streamOverflowLogSuppressed++
		b.streamOverflowLogMu.Unlock()
		return
	}
	suppressed := b.streamOverflowLogSuppressed
	b.streamOverflowLogSuppressed = 0
	b.streamOverflowLogMu.Unlock()
	if suppressed > 0 {
		reason = fmt.Sprintf("%s (suppressed_logs=%d)", reason, suppressed)
	}
	b.writeLateRuntimeDebug(event, reason)
}

// assistantStreamDeltaMustNotDrop reports whether an over-budget stream event
// is an assistant text delta. Assistant text is the one family whose loss is
// unrecoverable for intermediate tool-calling responses (no run-level
// assistant.message), so budget overflow degrades to a larger backlog instead
// of a dropped delta. Other stream families keep the historical drop policy.
func assistantStreamDeltaMustNotDrop(event runtimeevents.Event) bool {
	return isAssistantTextStreamEvent(event.Type)
}

// dropPendingStreamsForTerminal drops coalesced assistant *text* deltas
// superseded by an assistant_message. The terminal snapshot carries the full
// answer, so a stalled UI must not wait behind deltas that would only be
// thrown away. Reasoning deltas of the same turn/stream are a separate content
// block and are NOT superseded: the single ordered backlog already keeps them
// ahead of the terminal (which is appended after this purge), so no forced
// flush is needed. Pending deltas of *other* turns/streams keep their previous
// semantics: they stay queued for their own terminal.
func (b *chatRuntimeEventBridge) dropPendingStreamsForTerminal(event runtimeevents.Event) {
	b.streamMu.Lock()
	defer b.streamMu.Unlock()
	turnID, streamID := assistantEventIdentity(event)
	unidentified := turnID == "" && streamID == ""
	kept := b.backlog[:0]
	dropped := int64(0)
	for _, slot := range b.backlog {
		if slot == nil {
			continue
		}
		// 在途文本 delta 同样被取代：worker 以“队首仍是自己”的判据放弃后续
		// 结算，已发出的 partial 仍按流内顺序出现在终态之前，不会乱序。
		pTurnID, pStreamID := assistantEventIdentity(slot.event)
		sameStream := unidentified || (pTurnID == turnID && (streamID == "" || pStreamID == streamID))
		if sameStream && isAssistantTextStreamEvent(slot.event.Type) {
			b.logLateRuntimeEvent(slot.event, "assistant terminal superseded stale coalesced stream")
			dropped += slot.size
			continue
		}
		kept = append(kept, slot)
	}
	b.backlog = kept
	if dropped > 0 {
		b.backlogBytes -= dropped
		if b.backlogBytes < 0 {
			b.backlogBytes = 0
		}
	}
}

// enqueueNonStreamEvent tries to admit a non-streaming event directly to the
// bounded queue with a bounded wait. It refuses (returns false) whenever the
// ordered backlog is non-empty or the delivery worker is in flight: the caller
// must retain the event behind the backlog (deferRuntimeEvent) so no family can
// overtake earlier retained events. Streaming events are already non-blocking;
// this last-resort backpressure keeps rare terminal/control events reliable
// without allowing a stalled UI to wedge the LLM callback forever.
func (b *chatRuntimeEventBridge) enqueueNonStreamEvent(event runtimeevents.Event, size int64, wait time.Duration) bool {
	if b == nil {
		return false
	}
	if size < 1 {
		size = 1
	}
	critical := b.eventIsCritical(event.Type)
	deadline := time.Now().Add(wait)
	for {
		// The backlog check and the direct send share streamMu so an event can
		// never be admitted directly while an earlier event is being retained.
		b.streamMu.Lock()
		if len(b.backlog) > 0 || b.streamWorkerRunning {
			b.streamMu.Unlock()
			return false
		}
		admitted := false
		if b.tryReserveEventQueueBytes(size, critical) {
			b.renderMu.Lock()
			epoch := b.runEpoch
			b.renderMu.Unlock()
			select {
			case b.eventQueue <- chatRuntimeQueuedEvent{event: event, size: size, epoch: epoch}:
				b.progressMu.Lock()
				b.enqueuedEvents++
				b.progressMu.Unlock()
				admitted = true
			default:
				b.releaseEventQueueBytes(size)
			}
		}
		b.streamMu.Unlock()
		if admitted {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
}

// tryReserveEventQueueBytes is the non-blocking form of
// reserveEventQueueBytes. Returns true when the byte budget admits the event.
func (b *chatRuntimeEventBridge) tryReserveEventQueueBytes(size int64, critical bool) bool {
	b.eventQueueMu.Lock()
	defer b.eventQueueMu.Unlock()
	if size < 1 {
		size = 1
	}
	if !critical && len(b.eventQueue) >= b.normalEventQueueCapacity() {
		return false
	}
	if !critical && b.eventQueueByteLimit > 0 && b.eventQueueBytes > 0 && size > b.eventQueueByteLimit-b.eventQueueBytes {
		return false
	}
	b.eventQueueBytes += size
	return true
}

func (b *chatRuntimeEventBridge) normalEventQueueCapacity() int {
	capacity := cap(b.eventQueue)
	if capacity > chatRuntimeEventQueueCriticalReserve {
		return capacity - chatRuntimeEventQueueCriticalReserve
	}
	return capacity
}

// trySendStreamEvent attempts a non-blocking enqueue. Returns true when the
// event was accepted by the queue. The epoch on q was stamped at enqueue
// time and is preserved (see enqueueStreamEvent).
func (b *chatRuntimeEventBridge) trySendStreamEvent(q *chatRuntimeQueuedEvent) bool {
	if len(b.eventQueue) >= b.normalEventQueueCapacity() {
		return false
	}
	// Account the retained bytes BEFORE the send. The consumer may dequeue and
	// start handling the event the instant it is sent (handleQueuedEvent
	// releases the bytes only after the write returns), so a concurrent delta
	// must already observe a lagging consumer and coalesce into the ordered
	// backlog. Accounting after the send leaves a window where
	// streamQueueBusy() reads zero while a write is in flight, and the next
	// delta bypasses coalescing into a second direct send — one stall then
	// degrades into several small redraws (TestChatRuntimeEvents_
	// CoalescesStreamingDeltasWhileQueueBacksUp flaked on exactly this).
	b.accountEventQueueBytes(q.size)
	select {
	case b.eventQueue <- *q:
		b.progressMu.Lock()
		b.enqueuedEvents++
		b.progressMu.Unlock()
		return true
	default:
		b.releaseEventQueueBytes(q.size)
		return false
	}
}

// accountEventQueueBytes tracks retained bytes without blocking on the byte
// budget (see trySendStreamEvent).
func (b *chatRuntimeEventBridge) accountEventQueueBytes(size int64) {
	b.eventQueueMu.Lock()
	b.eventQueueBytes += size
	b.eventQueueMu.Unlock()
}

// mergeStreamEvents combines two events of the same stream into one event.
// Reasoning uses its explicit protocol mode rather than inspecting prose:
// stream deltas append byte-for-byte, while an authoritative snapshot replaces
// earlier content. The merged delta marker survives removal of the nested
// ReasoningBlock so every downstream consumer keeps append semantics.
// mergeStreamEvents 把两条同流事件按家族语义合并为一条，是
// chatStreamAccumulator 折叠路径的纯函数包装：槽位路径（mergeStreamSlotLocked）
// 与本函数共享同一套分支实现，禁止独立演进。折叠语义：
//   - b 无文本 ⇒ 保持 a；a 无文本 ⇒ 整体替换为 b；
//   - sequence 相同视为重传，保持 a；
//   - 正文按 mode（append/replace/legacy 前缀重叠）合并进 "delta"；
//   - reasoning 按 operation（append/snapshot）合并进 "text"。
func mergeStreamEvents(a, b runtimeevents.Event) runtimeevents.Event {
	if streamEventText(b) == "" {
		return a
	}
	if streamEventText(a) == "" {
		return b
	}
	slot := chatRuntimeQueuedEvent{event: a}
	slot.streamAcc = newChatStreamAccumulator(a)
	slot.foldStreamEvent(b)
	if a.Payload != nil {
		a.Payload[slot.streamAcc.key] = slot.streamAcc.view()
	}
	return slot.event
}

// streamEventText extracts the streaming text carried by a coalescible event.
// Unlike payloadStringValue it does NOT trim: leading whitespace is part of
// the delta payload and must survive coalescing byte-for-byte.
func streamEventText(event runtimeevents.Event) string {
	switch assistantStreamAliasType(event.Type) {
	case runtimechat.EventAssistantReasoning:
		if s, ok := event.Payload["text"].(string); ok {
			return s
		}
		if s, ok := event.Payload["summary"].(string); ok {
			return s
		}
		if block := runtimetypes.ReasoningBlockFromMap(event.Payload["reasoning"]); block != nil {
			// 运行时环发出的 assistant.reasoning 只带嵌套 reasoning 块
			// （loop.go emitRuntimeEvent），没有顶层 text/summary；不识别
			// 嵌套块会让合并路径把后续 reasoning 增量整条丢弃。
			return block.RawDisplayText()
		}
	case runtimechat.EventAssistantDelta:
		if s, ok := event.Payload["delta"].(string); ok {
			return s
		}
		if s, ok := event.Payload["content"].(string); ok {
			return s
		}
	}
	return ""
}

// mergeStreamText extends existing with incoming under the same monotonic
// rules as the encoder's per-chunk append: identical/superset incoming wins,
// otherwise the incoming delta is appended.
func mergeStreamText(existing, incoming string) string {
	if incoming == "" || incoming == existing {
		return existing
	}
	if existing == "" {
		return incoming
	}
	if strings.HasPrefix(incoming, existing) {
		return incoming
	}
	return existing + incoming
}

func (b *chatRuntimeEventBridge) run() {
	// workerDone 只在 run() 退出时关闭；stopCh 尚未关闭（异常路径）也要保证
	// 等待者被唤醒。
	defer func() {
		if b.workerDone != nil {
			close(b.workerDone)
		}
	}()
	for {
		// Shutdown 用 close(stopCh) 广播退出；事件为空且已停机时 worker 直接
		// 返回，goroutine 不再驻留。排队中的事件在退出前不再处理：bridge 已被
		// 判定为废弃，渲染面（UI actor / Scene）归属新会话，迟到的渲染只会
		// 撕裂新会话的投影。
		select {
		case <-b.stopCh:
			return
		default:
		}
		select {
		case queued, ok := <-b.eventQueue:
			if !ok {
				// eventQueue 被显式 close（生产 Shutdown 路径不 close，只有测试
				// harness 手动驱动 run() 时才用）：等价于 for-range 的退出语义。
				return
			}
			streamWrite := isMergeableStreamEvent(queued.event.Type)
			if streamWrite {
				b.streamMu.Lock()
				b.streamWriteInFlight = true
				b.streamMu.Unlock()
			}
			b.handleQueuedEvent(queued)
			if streamWrite {
				b.streamMu.Lock()
				b.streamWriteInFlight = false
				b.streamMu.Unlock()
			}
			b.progressMu.Lock()
			b.processedEvents++
			b.progressMu.Unlock()
			queued.event = runtimeevents.Event{}
			b.releaseEventQueueBytes(queued.size)
			// The queue just freed a slot: drive the ordered backlog so a stall
			// ends as soon as the consumer catches up, without waiting for the
			// next Handle call.
			b.pumpBacklog()
		case <-b.stopCh:
			b.streamMu.Lock()
			empty := len(b.backlog) == 0
			b.streamMu.Unlock()
			if empty {
				return
			}
			// 停机前给 backlog 一个最后的非阻塞投递窗口：head 能进队就继续由
			// 本循环消化（下轮 select 再检查 stopCh），进不了（队列满）则整段
			// 丢弃退出。
			if !b.tryDeliverBacklogHead() {
				return
			}
		}
	}
}

// Shutdown 终止 bridge 的事件流水线并解除 EventBus 订阅。幂等：重复调用与
// start/Shutdown 竞态（包括 host 尚未挂载、start 尚未完成的场景）都是安全的。
//
// 背景（2026-10 审计）：此前 bridge 没有任何关闭路径 —— worker goroutine
// for-range eventQueue 永不退出（生产代码从不 close 队列），EventBus 全量
// 订阅的句柄被丢弃、永不退订。会话替换/丢弃（/new、/resume、/load、ACP
// session/close、headless 一次性会话）后，旧 bridge 的 goroutine 驻留进程，
// 共享总线上的每条事件（含最热的流式 delta）仍会扇出给全部废弃 bridge 并在
// 其 backlog 中堆积 —— goroutine 泄漏叠加每事件 O(废弃 bridge 数) 的无谓扇出。
func (b *chatRuntimeEventBridge) Shutdown() {
	if b == nil {
		return
	}
	b.shutdownOnce.Do(func() {
		b.stopProcessor()
		// 摘除 EventBus 订阅。start 与 Shutdown 并发时（能力面晚挂载），句柄
		// 可能为 nil；start 内部的 stopCh 检查兜底完成同一次退订。
		b.eventBusMu.Lock()
		unsubscribe := b.eventBusUnsubscribe
		b.eventBusUnsubscribe = nil
		b.eventBusMu.Unlock()
		if unsubscribe != nil {
			unsubscribe()
		}
	})
}

// pumpBacklog opportunistically delivers the ordered backlog head and makes
// sure the worker keeps draining; called after each consumed event.
func (b *chatRuntimeEventBridge) pumpBacklog() {
	if b == nil {
		return
	}
	b.tryDeliverBacklogHead()
	b.ensureBacklogWorker()
}

func (b *chatRuntimeEventBridge) handleQueuedEvent(queued chatRuntimeQueuedEvent) {
	if b == nil {
		return
	}
	b.renderMu.Lock()
	currentEpoch := b.runEpoch
	b.renderMu.Unlock()
	if queued.epoch != currentEpoch && !b.uiActorPostMustNotDrop(queued.event.Type) {
		// session_start is the authoritative ownership handoff. It can be
		// emitted just before BeginRun stamps the new epoch, so dropping it at
		// the queue fence leaves a stale activeTurnID permanently installed and
		// causes every later event of the new turn to be rejected. Handle this
		// lifecycle edge directly; handleEvent will transfer ownership before
		// rendering any subsequent turn data.
		if queued.event.Type == runtimechat.EventSessionStart && b.isPrimarySessionEvent(queued.event) {
			b.handleEvent(queued.event)
			return
		}
		b.logLateRuntimeEvent(queued.event, "stale local run epoch")
		return
	}
	// 结构化日志（append-only 观测面）在 worker 线程执行，绝不进入 UI actor
	// 的 reducer：actor 是 mailbox 的唯一消费者，一旦在 bridge 日志锁（logMu）
	// 上阻塞，整个渲染投影停摆且关键事件陷入无限重试（2026-10-15 真机：
	// session_20261015162537_MMZm63Qi — actor 阻塞在 ensureRequestLogState 的
	// logMu.Lock 达 15 分钟，pending=256、屏幕冻结在 8 个单元格）。
	// 事后取证：当时的锁持有者并不存在 —— tool 事件日志对 nil map 写入触发
	// panic（adopted run 没有 BeginRun，map 从未创建），UIController.apply
	// recover 后跳过了手工 Unlock，logMu 泄漏为永久锁定。该 panic 已修复
	// （惰性建 map + defer 解锁，见 markToolCallLogged）；把日志整体移出
	// reducer 是第二道防线：日志路径上的任何新阻塞都不该再冻住 UI actor。
	// worker 顺序消费保证日志顺序不变；被 actor 拒绝/降级的事件同样已记账。
	b.handleStructuredLogEvent(queued.event)
	// Keep the bridge queue as the bounded runtime ingress, but let the UI actor
	// serialize ordinary runtime-driven UI mutations with timer and surface
	// actions. Approval/question events still have to execute on this worker
	// because their legacy prompt adapters synchronously own stdin. Before that
	// exception runs, drain every earlier actor action posted by this queue. A
	// mutex alone does not preserve mailbox order: without this barrier a later
	// approval can enter the encoder/Scene while an earlier assistant/tool event
	// is still waiting in the actor mailbox.
	if runtimeEventRequiresLegacyInteraction(queued.event) {
		if coordinator := b.sessionInteraction(); coordinator != nil {
			if !coordinator.waitUIActorIdleBounded("runtime legacy interaction barrier") {
				b.logLateRuntimeEvent(queued.event, "legacy interaction barrier timeout; event dropped")
				return
			}
		}
		b.handleEvent(queued.event)
		return
	}
	if accepted, legacyOK := b.postRuntimeEventToUIActorWithEpoch(queued.event, queued.epoch); accepted {
		return
	} else if b.uiActorPostMustNotDrop(queued.event.Type) {
		// If the UI actor is already closed/replaced, retain a critical event
		// (subagent control-plane terminal or a tool/LLM terminal boundary) in
		// the legacy/Scene path instead of silently losing it. The critical
		// actor admission path never times out merely due to a full mailbox, so
		// this fallback cannot overtake queued actor predecessors.
		b.handleEvent(queued.event)
		return
	} else if legacyOK && b.isRunEpochCurrent(queued.epoch) {
		// Only fall back to the legacy surface while the captured epoch is
		// still current. After EndRun seals the epoch, a rejected post must
		// be dropped, never rendered through a second path. A mailbox stall
		// (legacyOK=false) is likewise dropped: rendering it through the
		// legacy surface would race the queued predecessor events.
		b.handleEvent(queued.event)
	}
}

func runtimeEventRequiresLegacyInteraction(event runtimeevents.Event) bool {
	switch event.Type {
	case runtimechat.EventApprovalRequested, runtimechat.EventQuestionAsked:
		return true
	default:
		return false
	}
}

// externalInputCaptureOwnsInput 报告当前会话的输入面是否已由外部入口
// （微 Web / 远程面板的输入捕获）接管。
//
// 接管期间控制台没有读者：askQuestion/askApproval 会一直等 stdin。它们跑在
// 事件处理 worker 上（交互事件为了保住 mailbox 顺序必须同步执行，见
// handleQueuedEvent），于是整条事件流水线被钉死 —— 真实会话
// session_20260924161011_sSHP4F7o（2026-09-24 17:05）实测 processed 恒为 20、
// enqueued 涨到 42：提问（seq=1273/1297，恰好是第 20/21 条）之后的事件，
// 含同一轮的 session_end 与回答后的续跑，永远送不出去 —— EndRun 结算超时，
// 每一轮都被判失败，用户在 Web 里回答后也看不到续跑。
//
// 接管时提问/审批只走 Web 回流：pending_question/pending_approval 由 actor
// 状态投影到屏幕与 SSE，回答经 /web/api/input 回到协调器，不需要控制台提示。
//
// 判定只认 web 捕获标志（chat_input_queue.webCaptureActive）。TUI 每个前台
// 回合都会启动 busy queued-input capture（chat_send.go ->
// startBusyQueuedInputCapture），它同样让控制台主循环不再直接读 stdin，但
// 控制台仍有读者：提问/审批面板必须照常弹出，答案经合并回答路径由该 capture
// 绘制到 prompt 行回流（readChatRuntimeMergedAnswer）。2026-09-25 回归实测：
// 两者共用同一标志时，TUI 里 ask_user_question 只在状态栏显示
// "Running ask_user_question"，面板永不出现，工具挂到用户 ESC 取消；goroutine
// dump 证实当时 startBusyQueuedInputCapture 正在运行。
func (b *chatRuntimeEventBridge) externalInputCaptureOwnsInput() bool {
	if b == nil || b.session == nil || b.session.InputQueue == nil {
		return false
	}
	return b.session.InputQueue.webInputCaptureOwnsInput()
}

func (b *chatRuntimeEventBridge) postRuntimeEventToUIActor(event runtimeevents.Event) bool {
	if b == nil {
		return false
	}
	b.renderMu.Lock()
	epoch := b.runEpoch
	b.renderMu.Unlock()
	accepted, _ := b.postRuntimeEventToUIActorWithEpoch(event, epoch)
	return accepted
}

// uiActorPostMustNotDrop reports whether losing this event on the final hop to
// the UI actor mailbox silently corrupts authoritative state. Classification
// (§6.1.1) already promotes these events to eventClassCritical ("不丢：保留位 +
// 重试通道"); the actor hop must honour the same contract instead of dropping
// tool/LLM terminal boundaries after the bounded wait.
//
// Dropping a single tool.completed leaves its Scene tool-chain cell mutable
// forever: canonicalHistoryCommitFrontier treats the first mutable cell as a
// barrier, so no later cell can be committed and the whole committed display
// freezes (live: session_20260927073805_QbWBceF5, 2026-09-30 — the dropped
// "tool.completed" at 09:50:10 pinned cell 12603 and froze scrollback for hours).
// The bounded mailbox wait is therefore re-armed for these events, mirroring the
// subagent-lifecycle path that must stay observable across run retirement.
//
// In off/observe mode the pre-classification behaviour is preserved (the env
// switch remains a full rollback).
func (b *chatRuntimeEventBridge) uiActorPostMustNotDrop(eventType string) bool {
	return b != nil && b.eventIsCritical(eventType)
}

// postRuntimeEventToUIActorWithEpoch enqueues the event on the UI actor
// mailbox. Returns (accepted, legacyOK): accepted=true means the event was
// handed to the actor; legacyOK=true means the caller may fall back to the
// legacy render surface when the actor path is unavailable (nil session), and
// legacyOK=false means the event must be DROPPED (shutdown, stale epoch, or a
// mailbox stall) — rendering it through the legacy surface then would race
// the events already queued in the mailbox.
func (b *chatRuntimeEventBridge) postRuntimeEventToUIActorWithEpoch(event runtimeevents.Event, epoch uint64) (bool, bool) {
	if b == nil || b.session == nil || b.session.Interaction == nil {
		return false, true
	}
	coordinator := b.session.Interaction
	action := ui.RuntimeEvent{
		Kind: chatUIRuntimeEventActionKind,
		Payload: chatRuntimeEventUIAction{
			bridge: b,
			event:  event,
			epoch:  epoch,
		},
	}
	// Bounded retry with the non-blocking TryPost ingress. The bridge worker
	// may wait for a briefly full mailbox so a coalesced streaming tail is not
	// lost right before llm.finished, while the LLM callback stays decoupled:
	// while this worker waits, Handle coalesces new deltas into pendingStreams
	// instead of blocking. A permanently stalled reducer (pathological
	// markdown, terminal output, …) still drops the event after the budget and
	// the run moves on. Approval/question events never reach this loop (they
	// run through the legacy interaction barrier instead), so interactive
	// prompts are unaffected.
	timeout := b.uiActionPostTimeout
	if timeout <= 0 {
		timeout = uiActionPostBudget
	}
	waitDeadline := time.Now().Add(timeout)
	// PostWait 成本指标（docs/plan/ui-event-bridge-drop-hardening.md §6.2 第 2 条）：
	// 桥用 TryPost + 轮询而非阻塞 Post，因此由这里测量"等待 mailbox 容量"的
	// 真实时长并回填给 UI actor 的诊断计数（成功、超时丢弃都计入，因为两者
	// 消耗的都是同一段生产者等待）。首投即成功不产生样本。
	var waitStart time.Time
	defer func() {
		if waitStart.IsZero() {
			return
		}
		if actor := coordinator.currentUIActor(); actor != nil {
			actor.ObservePostWaitNanos(time.Since(waitStart))
		}
	}()
	mustNotDrop := b.uiActorPostMustNotDrop(event.Type)
	for {
		if outcome, _ := coordinator.tryPostUIActionTracked(action); outcome != ui.PostDropped {
			return true, true
		}
		if waitStart.IsZero() {
			waitStart = time.Now()
		}
		if coordinator.uiActionRejectedAfterShutdown() {
			return false, false
		}
		actor := coordinator.currentUIActor()
		if actor == nil || actor.IsClosed() {
			return false, false
		}
		// A bounded mailbox is normal backpressure, but waiting for it must
		// never outlive the run that owns this event. EndRun seals the epoch
		// after its drain timeout, which releases this loop for events whose
		// loss is recoverable. Events classified critical (tool/LLM terminal
		// boundaries, subagent lifecycle) must not be lost even across run
		// retirement: dropping one corrupts the Scene/committed display instead
		// of degrading a redraw, so they keep the bounded-wait retry (below)
		// and the legacy fallback in handleQueuedEvent.
		if !mustNotDrop && !b.isRunEpochCurrent(epoch) {
			return false, false
		}
		if time.Now().After(waitDeadline) {
			if mustNotDrop {
				b.logLateRuntimeEvent(event, fmt.Sprintf(
					"UI actor mailbox stalled; critical event remains pending (type=%s)", event.Type))
				waitDeadline = time.Now().Add(timeout)
				continue
			}
			reason := "UI actor mailbox stalled; event dropped"
			if isMergeableStreamEvent(event.Type) {
				reason = "UI actor mailbox full; streaming event dropped after bounded wait"
				b.streamMu.Lock()
				b.recordStreamDropLocked(event, runtimeevents.ApproximateEventBytes(event))
				b.streamMu.Unlock()
				b.logStreamOverflow(event, reason)
				return false, false
			}
			b.logLateRuntimeEvent(event, reason)
			return false, false
		}
		// The mailbox releases capacity as Run applies accepted actions. Wait
		// event-driven for the newest accepted ticket instead of polling: when
		// the applied watermark covers it, the mailbox holds no accepted
		// action, so the retry above must be admitted (or merged).
		// WaitActionApplied self-removes on timeout and is bounded by the
		// remaining budget, so the loop can never outlive its deadline.
		if remaining := time.Until(waitDeadline); remaining > 0 {
			if ticket := actor.LastAcceptedTicket(); ticket != 0 {
				actor.WaitActionApplied(ticket, remaining)
			} else {
				// Defensive: a full bounded mailbox always owns an accepted
				// ticket, but never turn the fallback into a tight spin.
				time.Sleep(time.Millisecond)
			}
		}
	}
}

// encodeRenderModelEvent 把事件送入统一渲染编码器（双跑模式数据面）。
// renderMu 与 submitUserInput 串行化编码器访问：事件循环 goroutine 与
// coordinator 渲染 goroutine 会并发调用编码器（编码器非线程安全）。
func (b *chatRuntimeEventBridge) encodeRenderModelEvent(event runtimeevents.Event) {
	if b == nil || b.renderEncoder == nil {
		return
	}
	// 子会话（subagent_spawn）内容绝不进入父会话的 Scene/事件日志数据面：
	// 编码器按事件类型兜底 append，会把子代理的正文/思考/工具行写进父会话
	// 的 canonical Scene 与 replay 日志（见 isForeignSessionContentEvent）。
	if b.isForeignSessionContentEvent(event) {
		return
	}
	resynced := func() bool {
		b.renderMu.Lock()
		defer b.renderMu.Unlock()
		// 本地诊断/镜像事件（input.queue.*、aicli.chat.dynamic_status）只进
		// 事件日志（TUI timeline / SSE debug / web 状态栏转发），不进入统一
		// 渲染数据面：encoder 对未映射事件按 KindSystem 兜底 append，会在
		// web 消息信息流里产生 "queued input drained"、"aicli.chat.dynamic_status"
		// 一类系统消息噪声，干扰正确的用户/助手消息。
		changed := false
		if !isChatRenderDataPlaneSuppressedEvent(event.Type) {
			changed = b.applyChangeSet(b.renderEncoder.Encode(event))
		}
		b.appendEventLog(event)
		return changed
	}()
	if resynced {
		// The failed ChangeSet removed/rewrote cells in the encoder model while
		// Scene rolled back. Publish the rebuilt snapshot immediately so the UI
		// actor drops the stale active cell even if the next delta is delayed.
		b.sessionInteractionSnapshotNonBlocking()
	}
}

// submitUserInput 把用户输入消息注入统一渲染数据面（切片 10）：用户输入
// 没有 runtime 事件类型（事件流无 user 事件，见 encoder.SubmitUserInput），
// 由 coordinator 渲染层在用户块提交前直连调用；编码为 KindUser 终态块，
// 走 applyChangeSet 同一提交路径，并落事件日志（replay 幂等恢复）。
// renderMu 与事件循环串行化（编码器非线程安全）。
func (b *chatRuntimeEventBridge) submitUserInput(text string) {
	if b.commitUserInput(text) {
		b.publishUserSubmitted(text)
	}
}

// The coordinator can commit a batch before notifying Web subscribers.
// Otherwise a synchronous refresh can observe only part of a steer command.
func (b *chatRuntimeEventBridge) commitUserInput(text string) bool {
	if b == nil || b.renderEncoder == nil || strings.TrimSpace(text) == "" {
		return false
	}
	b.renderMu.Lock()
	b.applyChangeSet(b.renderEncoder.SubmitUserInput(text))
	b.appendUserInputLog(text)
	b.renderMu.Unlock()
	return true
}

func (b *chatRuntimeEventBridge) publishUserSubmitted(text string) {
	// 用户 cell 已提交（非空输入必然新增 KindUser 块）：发布刷新提示。
	// 必须在 renderMu 释放后发布 —— bus.Publish 同步派发到桥自订阅
	// Handle（内部重取 renderMu），持锁发布会死锁。SSE 侧经映射把该
	// 事件转成 screen_refresh，web 客户端立即重拉 /web/api/screen 确认
	// pending 气泡；无 EventBus/EventStore 的测试桥与纯本地场景下
	// publishLocalChatDiagnosticEvent 自动 no-op。
	publishLocalChatDiagnosticEvent(b.session, chatWebUserSubmittedBusEvent, map[string]interface{}{
		"text": text,
	})
}

// trailingUserCellRetryState reports whether the last rendered conversational
// Scene cell is the same user prompt. The canonical-pending-retry dedupe in
// chatTurnUserPromptIsPendingRetry must not suppress a new turn merely because
// session.Messages still ends with an identical user message: the render plane
// is the source of truth for what the user has already seen. An assistant,
// tool-chain, command, or different user cell after that prompt proves a later
// turn happened, so the same text is a fresh prompt rather than a retry.
//
// System/error/reasoning/supplement cells are deliberately transparent: they
// can be produced by the failed turn itself (for example RenderError after a
// send failure). Skipping them preserves the original dedupe for a genuine
// retry while still detecting a completed assistant/tool turn.
//
// known=false means the Scene has no rendered cell to compare (fresh bridge or
// a legacy path that never injected the user cell); callers must retain the
// canonical fallback in that case.
func (b *chatRuntimeEventBridge) trailingUserCellRetryState(content string) (retry, known bool) {
	if b == nil {
		return false, false
	}
	snapshot := b.sceneSnapshot()
	if snapshot == nil {
		return false, false
	}
	for index := len(snapshot.Cells) - 1; index >= 0; index-- {
		cell := snapshot.Cells[index]
		if cell == nil || cell.IsUserEcho() || strings.TrimSpace(cell.Source) == "" {
			continue
		}
		switch cell.Kind {
		case scene.KindUser:
			normalize := func(text string) string {
				text = strings.ReplaceAll(text, "\r\n", "\n")
				return strings.ReplaceAll(text, "\r", "\n")
			}
			return normalize(cell.Source) == normalize(content), true
		case scene.KindAssistant, scene.KindToolChain, scene.KindCommand:
			return false, true
		default:
			// System/error/reasoning/supplement/diagnostic: transparent for turn
			// identity; keep looking for the last user/conversational cell.
			continue
		}
	}
	return false, false
}

// submitAssistant 把没有 runtime assistant 终态事件的 direct response 接入
// Scene 数据面。runtime event path 已经 Encode 的回复不得调用该入口。
func (b *chatRuntimeEventBridge) submitAssistant(text string) {
	b.submitAssistantWithBoundaryGroup(text, newAssistantBoundaryGroupKey())
}

// submitAssistantWithBoundaryGroup keeps the direct-response Scene item and
// the legacy presentation cell on the same exact-request boundary identity.
// The identity is persisted for replay and is deliberately independent of
// CauseID/ChainKey tool ownership.
func (b *chatRuntimeEventBridge) submitAssistantWithBoundaryGroup(text, boundaryGroupKey string) {
	if b == nil || b.renderEncoder == nil || strings.TrimSpace(text) == "" {
		return
	}
	if boundaryGroupKey == "" {
		boundaryGroupKey = newAssistantBoundaryGroupKey()
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	b.applyChangeSet(b.renderEncoder.SubmitAssistantWithBoundaryGroup(text, boundaryGroupKey))
	b.appendAssistantLog(text, boundaryGroupKey)
}

// submitCommand 把本地命令执行结果注入统一渲染数据面（设计文档 §1.3 行
// 9/10）：命令执行没有 runtime 事件类型，由 coordinator 渲染层在命令结果
// cell 提交点直连调用；编码为 KindCommand 终态块，走 applyChangeSet 同一
// 提交路径，并落事件日志（replay 幂等恢复）。
func (b *chatRuntimeEventBridge) submitCommand(text string) {
	b.submitCommandDocument(text, render.Document{})
}

// submitCommandDocument preserves the structured command IR across the
// encoder/Scene boundary. The plain head remains the compatibility projection
// used by parity probes and old event-log readers.
func (b *chatRuntimeEventBridge) submitCommandDocument(text string, document render.Document) {
	if b == nil || b.renderEncoder == nil || strings.TrimSpace(text) == "" {
		return
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	b.applyChangeSet(b.renderEncoder.SubmitCommandDocument(text, document))
	b.appendCommandLogDocument(text, document)
}

// submitError 把操作错误注入统一渲染数据面（设计文档 §1.3 行 11）：本地
// 命令/工具错误没有 runtime 事件类型，由 coordinator 渲染层在错误块提交
// 点直连调用；编码为 KindSystem 终态块（会话/诊断语义），走 applyChangeSet
// 同一提交路径，并落事件日志（replay 幂等恢复）。
func (b *chatRuntimeEventBridge) submitError(text string) {
	if b == nil || b.renderEncoder == nil || strings.TrimSpace(text) == "" {
		return
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	b.applyChangeSet(b.renderEncoder.SubmitError(text))
	b.appendErrorLog(text)
}

// submitSupplement 把没有 runtime 事件对应物的本地补充接入统一 Scene
// 数据面。runtime event bridge 已经先 Encode 的事件不得走此入口，否则会
// 在 Scene 中产生第二个 semantic cell。
func (b *chatRuntimeEventBridge) submitSupplement(text string) {
	b.submitSupplementWithPersistence(text, true)
}

// submitEphemeralSupplement 与 submitSupplement 的画面语义完全一致，但不把
// 这条补充写进会话事件日志：它只属于当前这次运行的屏幕。恢复摘要 / 退出提示 /
// 系统(MCP)状态这类瞬时通知必须走这里——一旦落日志，每次 resume 都会重放
// 历次运行累积的通知（实测同一会话日志里 18 份"已恢复历史会话"、16 份
// "正在退出"、12 份"[Manager] MCP 已启动"），恢复出来的历史被旧通知淹没，
// 且通知里的计数是旧代际（例如"（0轮/713条消息）"），看起来就像内容缺失。
func (b *chatRuntimeEventBridge) submitEphemeralSupplement(text string) {
	b.submitSupplementWithPersistence(text, false)
}

func (b *chatRuntimeEventBridge) submitSupplementWithPersistence(text string, persist bool) {
	if b == nil || b.renderEncoder == nil || strings.TrimSpace(text) == "" {
		return
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	b.applyChangeSet(b.renderEncoder.SubmitSupplement(text))
	if persist {
		b.appendSupplementLog(text)
	}
}

func (b *chatRuntimeEventBridge) sessionInteractionSnapshot() {
	if b != nil && b.session != nil && b.session.Interaction != nil {
		b.session.Interaction.postTranscriptSnapshotFromBridge(b)
	}
}

// sessionInteractionSnapshotNonBlocking 是 sessionInteractionSnapshot 的非阻塞版本，
// 专供后台逐页历史补齐：actor 忙时宁可放弃这一次中间态发布，也不让后台线程停等。
// 返回值报告这次发布是否真的进了邮箱（false = 已放弃，内容仍在 Scene 里）。
func (b *chatRuntimeEventBridge) sessionInteractionSnapshotNonBlocking() bool {
	if b == nil || b.session == nil || b.session.Interaction == nil {
		return false
	}
	return b.session.Interaction.tryPostTranscriptSnapshotFromBridge(b)
}

// sessionInteractionReplacementSnapshot publishes the current Scene as a
// canonical-history replacement and requests the one-shot scrollback-replay
// authorization in the same action. Session load (/resume, /load, startup
// restore), canonical history seed and /backtrack use it; regular Scene updates
// keep using sessionInteractionSnapshot, which never authorizes a replay.
func (b *chatRuntimeEventBridge) sessionInteractionReplacementSnapshot() {
	if b != nil && b.session != nil && b.session.Interaction != nil {
		b.session.Interaction.postReplacementTranscriptSnapshotFromBridge(b)
	}
}

// sessionInteractionLoadReplacementSnapshot is the session-load flavor of
// sessionInteractionReplacementSnapshot: identical armed replacement semantics,
// plus the coordinator bookkeeping that reports a zero-row re-proof explicitly
// when the loaded history was already printed to this terminal (see
// postLoadReplacementTranscriptSnapshotFromBridge). /backtrack keeps the plain
// entry point so the notice stays load-specific.
func (b *chatRuntimeEventBridge) sessionInteractionLoadReplacementSnapshot() {
	if b != nil && b.session != nil && b.session.Interaction != nil {
		b.session.Interaction.postLoadReplacementTranscriptSnapshotFromBridge(b)
	}
}

// submitPriorityTranscript finalizes the mutable Scene item created by the
// matching approval/question runtime event. It returns false for a missing or
// already-finalized target; callers must then use a generic local supplement
// only when no runtime target exists.
func (b *chatRuntimeEventBridge) submitPriorityTranscript(eventType, requestKey, text string) bool {
	if b == nil || b.renderEncoder == nil || strings.TrimSpace(text) == "" {
		return false
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	cs := b.renderEncoder.SubmitPriorityPromptTranscript(eventType, requestKey, text)
	if cs == nil || len(cs.Changes) == 0 {
		return false
	}
	b.applyChangeSet(cs)
	b.appendPriorityTranscriptLog(eventType, requestKey, text)
	return true
}

func (b *chatRuntimeEventBridge) currentPriorityTranscriptTarget() chatRuntimePriorityTranscriptTarget {
	if b == nil {
		return chatRuntimePriorityTranscriptTarget{}
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	return b.priorityTranscriptTarget
}

func (b *chatRuntimeEventBridge) setPriorityTranscriptTarget(event runtimeevents.Event) chatRuntimePriorityTranscriptTarget {
	if b == nil {
		return chatRuntimePriorityTranscriptTarget{}
	}
	target := chatRuntimePriorityTranscriptTarget{
		eventType:  event.Type,
		requestKey: encoding.PriorityPromptRequestKey(event),
	}
	b.renderMu.Lock()
	b.priorityTranscriptTarget = target
	b.renderMu.Unlock()
	return target
}

func (b *chatRuntimeEventBridge) clearPriorityTranscriptTarget(target chatRuntimePriorityTranscriptTarget) {
	if b == nil {
		return
	}
	b.renderMu.Lock()
	if b.priorityTranscriptTarget == target {
		b.priorityTranscriptTarget = chatRuntimePriorityTranscriptTarget{}
	}
	b.renderMu.Unlock()
}

// submitToolRequestedBlock 是 submitToolRequested 的结构化形态：运行态 head
// 与上下文续行随 tool.requested 事件一起落账，Scene 运行 head 与 ActiveBand
// 文本取自同一装配（见 compactToolRequestedBlock）；老日志没有这两个字段时
// 仍由 payload 细节推导，语义不变。
func (b *chatRuntimeEventBridge) submitToolRequestedBlock(toolCallID, toolName string, args map[string]interface{}, block compactToolRequestedBlock) {
	if b == nil || b.renderEncoder == nil || strings.TrimSpace(toolCallID) == "" || strings.TrimSpace(toolName) == "" {
		return
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	payload := cloneRuntimeEventLogPayload(args)
	payload["tool_call_id"] = strings.TrimSpace(toolCallID)
	payload["tool_name"] = strings.TrimSpace(toolName)
	if strings.TrimSpace(block.head) != "" {
		payload["display_running_head"] = block.head
	}
	if len(block.lines) > 0 {
		payload["display_running_lines"] = append([]string(nil), block.lines...)
	}
	event := runtimeevents.Event{Type: "tool.requested", ToolName: toolName, Payload: payload}
	b.applyChangeSet(b.renderEncoder.SubmitToolCallRunning(toolCallID, toolName, args, block.head, block.lines))
	b.appendEventLog(event)
}

// submitToolResultBlock 是 submitToolResultDisplay 的结构化形态：direct tool
// 的 compact 块以 head + 标记前内容行注入并落事件日志，回放时由编码器用同一
// 共享 formatter 重建完整文本（不再把渲染结果冻结进日志）。ownStructure
// 非空（diff / markdown 渲染块）时保持整块字符串语义；老日志里只有整块
// display_head 的事件仍按不透明块解码（见 encoder.applyToolFinished）。
func (b *chatRuntimeEventBridge) submitToolResultBlock(toolCallID, toolName, output, toolErr string, success bool, head string, content []string, ownStructure string) {
	if b == nil || b.renderEncoder == nil || strings.TrimSpace(toolCallID) == "" {
		return
	}
	if strings.TrimSpace(head) == "" && strings.TrimSpace(ownStructure) == "" {
		return
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	payload := map[string]interface{}{
		"tool_call_id": strings.TrimSpace(toolCallID),
		"tool_name":    strings.TrimSpace(toolName),
		"success":      success,
	}
	if strings.TrimSpace(ownStructure) != "" {
		payload["display_head"] = ownStructure
	} else {
		payload["display_head"] = head
		if len(content) > 0 {
			payload["display_lines"] = append([]string(nil), content...)
		}
	}
	if strings.TrimSpace(output) != "" {
		payload["output"] = output
	}
	if strings.TrimSpace(toolErr) != "" {
		payload["error"] = toolErr
	}
	typeName := "tool.completed"
	if !success {
		typeName = "tool.failed"
	}
	event := runtimeevents.Event{Type: typeName, ToolName: toolName, Payload: payload}
	b.applyChangeSet(b.renderEncoder.SubmitToolResultBlock(toolCallID, head, content, ownStructure))
	b.appendEventLog(event)
}

// submitUserInteraction 把 /debug、/model 等用户交互输出注入统一渲染数据面
// （设计文档 §1.3 行 12 / §5.5）：以触发时刻捕获的模型尾部锚点（anchor）
// 为界插入渲染序列，不进入编码器因果链（不分配 CauseID）。编码为
// KindUserInteraction 终态块，走 applyChangeSet 同一提交路径，并落事件
// 日志（replay 幂等恢复；anchor 为值类型副本，重放时按全序重建等价位置）。
func (b *chatRuntimeEventBridge) submitUserInteraction(text string, anchor *encoding.Tail) {
	b.submitUserInteractionDocument(text, render.Document{}, anchor)
}

func (b *chatRuntimeEventBridge) submitUserInteractionDocument(text string, document render.Document, anchor *encoding.Tail) {
	if b == nil || b.renderEncoder == nil || strings.TrimSpace(text) == "" {
		return
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	b.applyChangeSet(b.renderEncoder.SubmitUserInteractionDocument(text, document, anchor))
	b.appendInteractionLogDocument(text, document, anchor)
}

// submitCommandResult 是 RenderCommandDocument 提交点的统一注入入口：
// 有 pending 交互标记（/debug、/model 等，经 recordInteractionAnchor 登记）
// 时按交互锚定语义注入；否则按普通命令结果注入（submitCommand）。
// 锚点为 nil（模型为空时触发）时由编码器退化为 append。
func (b *chatRuntimeEventBridge) submitCommandResult(text string, documents ...render.Document) {
	if b == nil || strings.TrimSpace(text) == "" {
		return
	}
	document := render.Document{}
	if len(documents) > 0 {
		document = documents[0].Clone()
	}
	if source, tail := b.consumePendingInteraction(); source != "" {
		b.submitUserInteractionDocument(text, document, tail)
		return
	}
	b.submitCommandDocument(text, document)
}

// applyChangeSet 把编码器产出的 ChangeSet 映射为 SceneTransaction 并提交
// （路线图 P3：渲染层只消费 ChangeSet）。映射器有状态（chainHeads），
// 必须按事件顺序在单 goroutine 内串行调用。失败时计数并记录最后错误，
// 然后从编码器模型重建 Scene；返回值报告是否发生了重建，调用方可在释放
// renderMu 后发布一次非阻塞快照。Scene 由 sceneMu 保护，/debug 等诊断读
// 可并发取快照。
func (b *chatRuntimeEventBridge) applyChangeSet(cs *encoding.ChangeSet) bool {
	if b == nil || cs == nil {
		return false
	}
	b.sceneMu.Lock()
	defer b.sceneMu.Unlock()
	if b.renderScene == nil || b.renderMapper == nil {
		b.renderScene = scene.New()
		b.renderMapper = scene.NewChangeSetMapper(b.renderScene)
	}
	resynced := false
	if _, _, err := b.renderMapper.Apply(cs); err != nil {
		b.sceneApplyFailures++
		b.sceneLastError = err.Error()
		// The encoder mutates RenderModel before emitting the ChangeSet. A
		// rejected ChangeSet (currently: a retry reset removing a cell that the
		// Scene already committed) therefore leaves Scene behind the model and,
		// worse, can leave the stale mutable cell ahead of every later cell.
		// MutableCell() returns the first mutable cell, so that stale cell pins
		// the AppState active cell forever and the TUI stops repainting.
		//
		// Rebuild from the authoritative render model instead of keeping the
		// partial divergence. The caller publishes the rebuilt snapshot through
		// the normal ReplaceTranscriptAction path after releasing renderMu.
		if resyncErr := b.rebuildSceneFromRenderModelLocked(); resyncErr != nil {
			b.sceneLastError = fmt.Sprintf("%s; scene resync failed: %v", err, resyncErr)
		} else {
			b.sceneLastError = fmt.Sprintf("%s; scene resynced from render model", err)
			resynced = true
		}
	}
	// T6：scene 层窗口化（默认关闭 → 空操作；开启且写穿成功才裁剪）。
	b.applySceneTrimPolicyLocked()
	return resynced
}

// rebuildSceneFromRenderModelLocked reconstructs Scene from the encoder's
// current RenderModel. Callers must hold b.renderMu (the model is not
// concurrent-safe) and b.sceneMu (the Scene/mapper pointers are guarded).
//
// A ChangeSet is atomic, but the encoder and Scene are two separate state
// machines. If a later mutation fails, the encoder has already applied the
// whole event while Scene rolls back. Replaying every model item as an append
// into a fresh Scene is the only recovery that restores the single-active-cell
// invariant and drops retry artifacts that the encoder already removed.
func (b *chatRuntimeEventBridge) rebuildSceneFromRenderModelLocked() error {
	if b == nil || b.renderEncoder == nil {
		return fmt.Errorf("render encoder unavailable")
	}
	model := b.renderEncoder.Snapshot()
	if model == nil {
		return fmt.Errorf("render model unavailable")
	}
	// Tool outputs are separate RenderModel items but one Scene cell. The live
	// mapper merges an output into its chain head while the head is still
	// mutable and finalizes the head after the batch. Replaying the final model
	// verbatim would append the already-terminal tool_call first and then try
	// to update a committed cell for its tool_output. Collapse each chain into
	// one append with the same source concatenation the live path uses.
	toolCallIDs := make(map[string]struct{})
	outputsByCall := make(map[string][]*encoding.Item)
	for _, it := range model.Items {
		if it == nil {
			continue
		}
		switch it.Kind {
		case encoding.KindToolCall:
			toolCallIDs[it.ID] = struct{}{}
		case encoding.KindToolOutput:
			if it.CauseID != "" {
				outputsByCall[it.CauseID] = append(outputsByCall[it.CauseID], it)
			}
		}
	}
	cs := &encoding.ChangeSet{}
	for _, it := range model.Items {
		if it == nil {
			continue
		}
		if it.Kind == encoding.KindToolOutput {
			if _, merged := toolCallIDs[it.CauseID]; merged {
				continue
			}
		}
		if it.Kind == encoding.KindToolCall {
			clone := *it
			for _, output := range outputsByCall[it.ID] {
				if output == nil {
					continue
				}
				if output.Head != "" {
					if clone.Head != "" {
						clone.Head += "\n"
					}
					clone.Head += output.Head
				}
				if output.Presentation.Kind != encoding.PresentationPlain {
					clone.Presentation = output.Presentation
				}
			}
			cs.Changes = append(cs.Changes, encoding.ItemChange{
				Op:   encoding.OpAppend,
				Item: &clone,
			})
			continue
		}
		cs.Changes = append(cs.Changes, encoding.ItemChange{
			Op:   encoding.OpAppend,
			Item: it,
		})
	}
	fresh := scene.New()
	mapper := scene.NewChangeSetMapper(fresh)
	if _, _, err := mapper.Apply(cs); err != nil {
		return err
	}
	b.renderScene = fresh
	b.renderMapper = mapper
	return nil
}

// eventLogFilePath 返回事件日志文件路径（测试可注入覆盖）。
func (b *chatRuntimeEventBridge) eventLogFilePath() string {
	if b == nil {
		return ""
	}
	if b.eventLogPathOverride != "" {
		return b.eventLogPathOverride
	}
	if b.session == nil {
		return ""
	}
	return chatRuntimeEventLogPath(b.session.Logger)
}

func chatRuntimeEventLogPath(logger *ChatLogger) string {
	if logger == nil {
		return ""
	}
	dir := logger.RuntimeEventsDir()
	if dir == "" {
		return ""
	}
	newPath := filepath.Join(dir, "runtime-events.jsonl")
	if _, err := os.Stat(newPath); err == nil {
		return newPath
	}
	// 兼容旧布局（扁平 <session-id>.events/ 与更早的嵌套 <sessionID>/），防止事件链断连。
	for _, legacy := range logger.LegacyRuntimeEventsLogPaths() {
		if legacy == "" {
			continue
		}
		if _, err := os.Stat(legacy); err == nil {
			return legacy
		}
	}
	return newPath
}

// appendEventLog 把事件 JSON 追加到事件日志（best-effort：失败只计数，不阻塞事件循环）。
// 日志为 append-only，同一会话重启后由 replayEventLog 幂等重建模型。
//
// P3 分类：可重建的正文流式 delta（IsPersistStreamDeltaEventType，单 turn
// 千级事件）走异步 journal writer——实测同步 open/close/Stat 占流式 CPU
// ~15% 且在 reducer 临界区内；其余低频事件与所有注入记录走同步路径
// （appendEventLogLine），保留写后立即可见语义。
func (b *chatRuntimeEventBridge) appendEventLog(event runtimeevents.Event) {
	if b == nil {
		return
	}
	if runtimeevents.IsPersistStreamDeltaEventType(event.Type) {
		if chatStreamDeltaAppendMode(event) && b.bufferStreamDeltaLog(event) {
			// P4：append 增量先入合并缓冲（达到阈值时才物化一行）。
			return
		}
		// 快照（mode=replace）/无文本增量：先按原序落盘已缓冲增量，再写本行。
		b.flushStreamDeltaLog()
		line, err := json.Marshal(runtimeevents.CompactDurableEventPayload(event))
		if err != nil {
			b.eventLogMu.Lock()
			b.eventLogFailures++
			b.eventLogMu.Unlock()
			return
		}
		b.appendEventLogLineAsync(line)
		return
	}
	b.flushStreamDeltaLog()
	b.appendEventTranscript(event)
	line, err := json.Marshal(runtimeevents.CompactDurableEventPayload(event))
	if err != nil {
		b.eventLogMu.Lock()
		b.eventLogFailures++
		b.eventLogMu.Unlock()
		return
	}
	b.appendEventLogLine(line)
}

// chatEventLogDeltaMergeBytes 是 journal 落盘合并阈值（单流 append 文本累计
// 字节数）。实测 reasoning 平均 chunk ≈7B、单事件 payload ≈369B（其中五组
// 重复 ID ≈220B），逐条落盘时固定开销把体积放大数十倍；256B 合并把行数降
// 约一个数量级以上，同时保留完整可回放文本（拼接无损）。
const chatEventLogDeltaMergeBytes = 256

// chatEventLogDeltaMergeFloor 是 flush 时仍合并的最小缓冲文本量：达到阈值
// 的流早已物化；收尾 flush 的尾段（<256B）只要 >1 条且 ≥32B 也合成一行，
// 避免尾段退化为接近阈值的多条落盘。更小的流（含 1~3 条极短增量）保持
// 逐条原样落盘，小流行为与旧实现逐字节一致。
const chatEventLogDeltaMergeFloor = 32

// chatEventLogPendingDelta 是一条流上尚未物化的 append 增量：text 为待拼接
// 文本，raw 为逐条原样行（未达阈值 flush 时按原序落盘），last 保存末条
// envelope 供合成行复用。
type chatEventLogPendingDelta struct {
	key        string
	payloadKey string
	chunks     int
	text       strings.Builder
	raw        [][]byte
	last       runtimeevents.Event
}

// chatStreamDeltaAppendMode 报告流式增量是否是 append 语义（mode 缺省视为
// append；mode=replace 的终态快照必须逐行保留，参与全序但不进合并缓冲）。
func chatStreamDeltaAppendMode(event runtimeevents.Event) bool {
	mode := ""
	if value, ok := event.Payload["mode"].(string); ok {
		mode = strings.ToLower(strings.TrimSpace(value))
	}
	return mode == "" || mode == "append"
}

// chatStreamDeltaLogKey 构造同流身份：同类型 + 同 stream_id（缺省回退
// llm_request_id）；无身份的事件不参与合并（维持逐条落盘）。
func chatStreamDeltaLogKey(event runtimeevents.Event) string {
	streamID := strings.TrimSpace(payloadStringValue(event.Payload["stream_id"]))
	if streamID == "" {
		streamID = strings.TrimSpace(payloadStringValue(event.Payload["llm_request_id"]))
	}
	if streamID == "" {
		return ""
	}
	return assistantStreamAliasType(event.Type) + "\x00" + streamID
}

// chatEventLogMergedDeltaLine 把缓冲合成一行：复用末条 envelope/sequence，
// 既有的 text/content/delta 别名统一写拼接文本（读侧任取一键都无损），并
// 附加 merged_chunks 计数（additive，旧读侧忽略未知字段）。
func chatEventLogMergedDeltaLine(p *chatEventLogPendingDelta) []byte {
	if p == nil || p.chunks <= 1 || p.text.Len() == 0 {
		return nil
	}
	text := p.text.String()
	event := p.last
	payload := make(map[string]interface{}, len(event.Payload)+2)
	for key, value := range event.Payload {
		payload[key] = value
	}
	// P1-4：合并行只保留规范文本键（read 侧首选），不再把拼接文本写三遍。
	for _, key := range []string{"text", "content", "delta"} {
		delete(payload, key)
	}
	payload[p.payloadKey] = text
	payload["merged_chunks"] = p.chunks
	event.Payload = payload
	line, err := json.Marshal(event)
	if err != nil {
		return nil
	}
	return line
}

// bufferStreamDeltaLog 把一条 append 增量放入合并缓冲；达到阈值时物化一行
// 并返回 true（已入 journal 队列）。无文本/无流身份/编码失败返回 false，
// 由调用方走原有逐条路径（失败计数语义不变）。
func (b *chatRuntimeEventBridge) bufferStreamDeltaLog(event runtimeevents.Event) bool {
	text := streamEventText(event)
	if text == "" {
		return false
	}
	key := chatStreamDeltaLogKey(event)
	if key == "" {
		return false
	}
	line, err := json.Marshal(runtimeevents.CompactDurableEventPayload(event))
	if err != nil {
		return false
	}
	b.eventLogDeltaMu.Lock()
	if b.eventLogDeltaPending == nil {
		b.eventLogDeltaPending = make(map[string]*chatEventLogPendingDelta, 2)
	}
	pending := b.eventLogDeltaPending[key]
	if pending == nil {
		pending = &chatEventLogPendingDelta{key: key, payloadKey: chatStreamMergePayloadKey(event.Type)}
		b.eventLogDeltaPending[key] = pending
	}
	pending.chunks++
	pending.text.WriteString(text)
	pending.raw = append(pending.raw, line)
	pending.last = event
	var merged []byte
	if pending.text.Len() >= chatEventLogDeltaMergeBytes {
		merged = chatEventLogMergedDeltaLine(pending)
		delete(b.eventLogDeltaPending, key)
		if merged != nil {
			b.eventLogDeltaMergedRows += uint64(pending.chunks - 1)
		}
	}
	b.eventLogDeltaMu.Unlock()
	if merged != nil {
		b.appendEventLogLineAsync(merged)
	}
	return true
}

// flushStreamDeltaLog 把未达阈值的缓冲按原始行逐条落盘（小流与逐条落盘
// 逐字节一致），并清空缓冲。非 delta 事件、注入记录与快照写入前调用，
// 保证 journal 内全序。
func (b *chatRuntimeEventBridge) flushStreamDeltaLog() {
	if b == nil {
		return
	}
	b.eventLogDeltaMu.Lock()
	pending := b.eventLogDeltaPending
	b.eventLogDeltaPending = nil
	b.eventLogDeltaMu.Unlock()
	if len(pending) == 0 {
		return
	}
	for _, item := range pending {
		if item.chunks > 1 && item.text.Len() >= chatEventLogDeltaMergeFloor {
			if merged := chatEventLogMergedDeltaLine(item); merged != nil {
				b.noteMergedDeltaRows(item.chunks - 1)
				b.appendEventLogLineAsync(merged)
				continue
			}
		}
		for _, line := range item.raw {
			b.appendEventLogLineAsync(line)
		}
	}
}

// noteMergedDeltaRows 记录被合并掉的增量条数（观测用）。
func (b *chatRuntimeEventBridge) noteMergedDeltaRows(n int) {
	if b == nil || n <= 0 {
		return
	}
	b.eventLogDeltaMu.Lock()
	b.eventLogDeltaMergedRows += uint64(n)
	b.eventLogDeltaMu.Unlock()
}

// eventLogDeltaMergeStats 返回合并观测值（已合并掉的增量条数、当前缓冲流数）。
func (b *chatRuntimeEventBridge) eventLogDeltaMergeStats() (merged uint64, pending int) {
	if b == nil {
		return 0, 0
	}
	b.eventLogDeltaMu.Lock()
	defer b.eventLogDeltaMu.Unlock()
	return b.eventLogDeltaMergedRows, len(b.eventLogDeltaPending)
}

// chatSessionTranscriptFile 读取会话的 --transcript-file 目标（可空）。
func chatSessionTranscriptFile(session *ChatSession) string {
	if session == nil {
		return ""
	}
	return strings.TrimSpace(session.transcriptFile)
}

// appendTranscriptLine 把一条语义条目写入 transcript（best-effort）：
//   - 测试注入缝优先（并行测试不共享进程级 journal）；
//   - 否则复用进程级 journal writer 写目标文件（与事件日志同一队列与生命周期，
//     仅路径不同；队列满时丢弃——transcript 是断言辅助工件，权威数据在会话库）。
func (b *chatRuntimeEventBridge) appendTranscriptLine(text string) {
	if b == nil || strings.TrimSpace(b.transcriptFile) == "" {
		return
	}
	text = strings.TrimRight(text, "\n")
	if strings.TrimSpace(text) == "" {
		return
	}
	if b.transcriptSinkOverride != nil {
		b.transcriptSinkOverride(text)
		return
	}
	chatEventLogAppendExternalLine(b.transcriptFile, []byte(text+"\n"))
}

// appendInjectionTranscript 把注入记录投影为语义 transcript 行。历史重置
// （backtrack 边界）只影响重放模型，不作为可读条目输出。
func (b *chatRuntimeEventBridge) appendInjectionTranscript(rec eventLogInjection) {
	switch {
	case strings.TrimSpace(rec.UserInput) != "":
		for _, line := range strings.Split(strings.TrimRight(rec.UserInput, "\n"), "\n") {
			b.appendTranscriptLine("> " + line)
		}
	case strings.TrimSpace(rec.Assistant) != "":
		b.appendTranscriptLine(rec.Assistant)
	case strings.TrimSpace(rec.Command) != "":
		b.appendTranscriptLine(rec.Command)
	case strings.TrimSpace(rec.Error) != "":
		b.appendTranscriptLine(rec.Error)
	case strings.TrimSpace(rec.Supplement) != "":
		b.appendTranscriptLine(rec.Supplement)
	case strings.TrimSpace(rec.PriorityTranscript) != "":
		b.appendTranscriptLine(rec.PriorityTranscript)
	case strings.TrimSpace(rec.Interaction) != "":
		b.appendTranscriptLine(rec.Interaction)
	}
}

// appendEventTranscript 把主链事件里"人可读的语义条目"投影为 transcript 行：
// 终态回复与工具起止。delta/推理/上下文类事件不入 transcript（噪音或可重建）。
func (b *chatRuntimeEventBridge) appendEventTranscript(event runtimeevents.Event) {
	if assistantStreamAliasType(event.Type) == runtimechat.EventAssistantMessage {
		if text := payloadStringValue(event.Payload["content"]); strings.TrimSpace(text) != "" {
			b.appendTranscriptLine(text)
		}
	}
	switch strings.ToLower(strings.TrimSpace(event.Type)) {
	case "tool.requested", "tool_started":
		name := strings.TrimSpace(event.ToolName)
		if name == "" {
			name = payloadStringValue(event.Payload["tool_name"])
		}
		line := "[tool] " + name + " requested"
		if preview := payloadStringValue(event.Payload["arg_preview"]); preview != "" {
			line += ": " + preview
		}
		b.appendTranscriptLine(line)
	case "tool.completed", "tool_completed":
		name := strings.TrimSpace(event.ToolName)
		if name == "" {
			name = payloadStringValue(event.Payload["tool_name"])
		}
		status := payloadStringValue(event.Payload["outcome"])
		if status == "" {
			if ok, _ := event.Payload["ok"].(bool); ok {
				status = "ok"
			} else {
				status = "error"
			}
		}
		b.appendTranscriptLine("[tool] " + name + " -> " + status)
	}
}

// eventLogInjection 是事件日志中"直连注入记录"的落盘格式。注入内容没有
// runtime 事件类型（用户输入 / direct assistant / 命令结果 / 操作错误 / 本地补充 / 用户交互输出），以
// 独立记录行与事件行区分：runtimeevents.Event 的 Type 恒非空，Type 为空
// 的行即注入记录（见 submitUserInput / submitCommand / submitError /
// submitUserInteraction）；具体类别由非空字段判别。旧日志的用户输入行
// （{"user_input": "..."}）仍可解析（字段兼容）。
type eventLogInjection struct {
	// HistoryReset is a durable projection boundary for destructive mutations
	// such as backtrack. Earlier append-only event rows remain in the file for
	// audit, but replay must discard their derived model/Scene before seeding
	// the supplied canonical history.
	HistoryReset           bool                   `json:"history_reset,omitempty"`
	History                []runtimetypes.Message `json:"history,omitempty"`
	HistoryResetHeader     string                 `json:"history_reset_header,omitempty"`
	UserInput              string                 `json:"user_input,omitempty"`
	Assistant              string                 `json:"assistant,omitempty"`
	AssistantBoundaryGroup string                 `json:"assistant_boundary_group,omitempty"`
	Command                string                 `json:"command,omitempty"`
	Error                  string                 `json:"error,omitempty"`
	Supplement             string                 `json:"supplement,omitempty"`
	PriorityKind           string                 `json:"priority_kind,omitempty"`
	PriorityKey            string                 `json:"priority_key,omitempty"`
	PriorityTranscript     string                 `json:"priority_transcript,omitempty"`
	Interaction            string                 `json:"interaction,omitempty"`        // /debug、/model 等交互输出
	InteractionAnchor      *encoding.Tail         `json:"interaction_anchor,omitempty"` // 触发时刻模型尾部锚点
	// Document is the terminal-neutral render IR for command/interaction
	// injections. It is optional for backward compatibility with old JSONL
	// records that only persisted the plain text projection.
	Document *render.Document `json:"document,omitempty"`
}

// appendHistoryResetLog persists a canonical transcript boundary. Caller must
// hold renderMu so a later command/result injection is ordered after the
// replacement marker in both the live Scene and the event log.
func (b *chatRuntimeEventBridge) appendHistoryResetLog(messages []runtimetypes.Message, header string) {
	if b == nil {
		return
	}
	history := make([]runtimetypes.Message, 0, len(messages))
	for _, message := range messages {
		history = append(history, *message.Clone())
	}
	b.appendInjectionLog(eventLogInjection{
		HistoryReset:       true,
		History:            history,
		HistoryResetHeader: header,
	})
}

// appendInjectionLog 把一条注入记录追加到事件日志（与事件行同一全序，
// 保证 replay 重建顺序与实时路径一致）。
func (b *chatRuntimeEventBridge) appendInjectionLog(rec eventLogInjection) {
	if b == nil {
		return
	}
	b.appendInjectionTranscript(rec)
	line, err := json.Marshal(rec)
	if err != nil {
		b.eventLogMu.Lock()
		b.eventLogFailures++
		b.eventLogMu.Unlock()
		return
	}
	b.appendEventLogLine(line)
}

// appendUserInputLog 追加用户输入注入记录。
func (b *chatRuntimeEventBridge) appendUserInputLog(text string) {
	b.appendInjectionLog(eventLogInjection{UserInput: text})
}

// appendAssistantLog 追加 direct assistant 终态注入记录及其边界身份。
func (b *chatRuntimeEventBridge) appendAssistantLog(text, boundaryGroupKey string) {
	b.appendInjectionLog(eventLogInjection{
		Assistant: text, AssistantBoundaryGroup: boundaryGroupKey,
	})
}

// appendCommandLog 追加命令结果注入记录。
func (b *chatRuntimeEventBridge) appendCommandLog(text string) {
	b.appendCommandLogDocument(text, render.Document{})
}

func (b *chatRuntimeEventBridge) appendCommandLogDocument(text string, document render.Document) {
	rec := eventLogInjection{Command: text}
	if len(document.Blocks) > 0 {
		doc := document.Clone()
		rec.Document = &doc
	}
	b.appendInjectionLog(rec)
}

// appendErrorLog 追加操作错误注入记录。
func (b *chatRuntimeEventBridge) appendErrorLog(text string) {
	b.appendInjectionLog(eventLogInjection{Error: text})
}

// appendSupplementLog 追加本地补充注入记录。
func (b *chatRuntimeEventBridge) appendSupplementLog(text string) {
	b.appendInjectionLog(eventLogInjection{Supplement: text})
}

// chatTransientSupplementNotice 判定一条补充记录是否是"瞬时通知"。瞬时通知
// 现在由 submitEphemeralSupplement 保证不落日志；但旧日志里已经写着它们
// （每个历史运行各一份），重放必须显式丢弃，否则每次 resume 都会把历次通知
// 重新塞回历史。判别按通知前缀而不是整串相等：通知文本里带代际计数
// （"（0轮/713条消息）"），整串匹配会漏掉旧代际。
func chatTransientSupplementNotice(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	for _, prefix := range []string{
		"已恢复历史会话",
		"正在退出",
		"已中断 - ",
		"[Manager] MCP",
	} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

// appendPriorityTranscriptLog records completion of the already-encoded
// approval/question item. Replay uses the request identity to update that
// item rather than append a duplicate transcript cell.
func (b *chatRuntimeEventBridge) appendPriorityTranscriptLog(eventType, requestKey, text string) {
	b.appendInjectionLog(eventLogInjection{
		PriorityKind:       eventType,
		PriorityKey:        requestKey,
		PriorityTranscript: text,
	})
}

// appendInteractionLog 追加用户交互输出注入记录（含触发时刻锚点；重放时
// 按全序重建等价插入位置）。
func (b *chatRuntimeEventBridge) appendInteractionLog(text string, anchor *encoding.Tail) {
	b.appendInteractionLogDocument(text, render.Document{}, anchor)
}

func (b *chatRuntimeEventBridge) appendInteractionLogDocument(text string, document render.Document, anchor *encoding.Tail) {
	rec := eventLogInjection{Interaction: text, InteractionAnchor: anchor}
	if len(document.Blocks) > 0 {
		doc := document.Clone()
		rec.Document = &doc
	}
	b.appendInjectionLog(rec)
}

// appendEventLogLine 写入单行日志记录（同步路径，P3 分类后保留给注入记录
// 与低频事件）：每行一次 open→append→close + 路径解析。调用方依赖写后
// 立即可见（测试直读、注入记录的崩溃持久性），且频率低（相对 delta 流），
// 同步成本可忽略。若同一文件存在尚未落盘的异步 delta 行，先 flush 再写，
// 保证 journal 内的全序（重放按行序重建渲染模型）。
func (b *chatRuntimeEventBridge) appendEventLogLine(line []byte) {
	if b == nil {
		return
	}
	// P4：同步行（注入记录/低频事件）必须先于自身落盘已缓冲的 delta 文本，
	// 保证 journal 全序（重放按行序重建渲染模型）。
	b.flushStreamDeltaLog()
	if b.eventLogSinkOverride != nil {
		b.eventLogSinkOverride(append([]byte(nil), line...))
		b.eventLogMu.Lock()
		b.eventLogCount++
		b.eventLogMu.Unlock()
		return
	}
	chatEventLogFlush()
	path := b.eventLogFilePath()
	if path == "" {
		return
	}
	b.eventLogMu.Lock()
	defer b.eventLogMu.Unlock()
	// O_CREATE 只创建文件、不会创建会话 events/ 目录：目录缺失时
	// 每次 append 都以 ENOENT 失败并被静默计入 eventLogFailures，导致
	// runtime-events.jsonl 整会话缺失、/resume 无法重放重建渲染模型。
	// 旧会话（启动早于 ensureSessionArtifactLayout 修复）也依赖这里的惰性创建。
	if !b.eventLogDirEnsured {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			b.eventLogFailures++
			return
		}
		b.eventLogDirEnsured = true
	}
	// 每次 open→append→close：不持有长生命周期句柄，避免文件占用
	// （同步路径仅承载低频事件，open/close 开销可忽略）。
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		b.eventLogFailures++
		return
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		b.eventLogFailures++
		return
	}
	b.eventLogCount++
}

// appendEventLogLineAsync 把 delta 类高频事件行投递给进程级 journal writer
// （P3 异步路径）：调用方只做一次有界入队 + 一次缓存的路径解析，不再逐行
// open→append→close + os.Stat。队列满时丢弃并计数——journal 是渲染模型
// 重放缓存，权威会话数据在 SQLite store，绝不阻塞调用方（与 P0-1 同一
// 原则）。同一文件上的同步写入方（appendEventLogLine）写前会 flush 本队列，
// 保证 journal 全序。
func (b *chatRuntimeEventBridge) appendEventLogLineAsync(line []byte) {
	if b == nil {
		return
	}
	if b.eventLogSinkOverride != nil {
		b.eventLogSinkOverride(append([]byte(nil), line...))
		b.eventLogMu.Lock()
		b.eventLogCount++
		b.eventLogMu.Unlock()
		return
	}
	if b.eventLogResolvedPath == "" {
		path := b.eventLogFilePath()
		if path == "" {
			return
		}
		b.eventLogResolvedPath = path
	}
	if !chatEventLogStartWriter() {
		return
	}
	select {
	case chatEventLogJournal.queue <- eventLogWriteItem{path: b.eventLogResolvedPath, line: string(line)}:
		b.eventLogMu.Lock()
		b.eventLogCount++
		b.eventLogMu.Unlock()
	default:
		b.eventLogMu.Lock()
		b.eventLogDropped++
		b.eventLogMu.Unlock()
	}
}

// chatEventLogAppendExternalLine 把任意行投递到进程级 journal writer（按
// 路径切换文件，见 P3）：transcript 复用同一有界队列与空闲关句柄策略；队列
// 满时 best-effort 丢弃。调用方自行保证末尾换行。
func chatEventLogAppendExternalLine(path string, line []byte) {
	if strings.TrimSpace(path) == "" || len(line) == 0 {
		return
	}
	if !chatEventLogStartWriter() {
		return
	}
	select {
	case chatEventLogJournal.queue <- eventLogWriteItem{path: path, line: string(line)}:
	default:
	}
}

const (
	eventLogQueueCapacity    = 1024
	eventLogFlushInterval    = 25 * time.Millisecond
	eventLogFlushBufferBytes = 32 << 10
	// 空闲自动关句柄：流式期间写入连续，句柄保持打开；turn 间/测试收尾
	// 的静默期后关闭，TempDir 清理与外部工具不再受句柄占用。
	eventLogIdleCloseAfter = 200 * time.Millisecond
)

type eventLogWriteItem struct {
	path string
	line string
}

// chatEventLogJournal 是进程级单一 journal writer（P3）：runtime-events.jsonl
// 的唯一物理写者，按写入项的路径切换文件（多 bridge / 会话共存）。
var chatEventLogJournal = struct {
	once     sync.Once
	queue    chan eventLogWriteItem
	flushReq chan chan error
	failures atomic.Uint64
}{}

// chatEventLogFlushMu serializes flush barriers. Without it, a second flush
// request can hit the capacity-1 flushReq while the first is still pending and
// return immediately; a synchronous writer may then append the next control row
// before the queued deltas are written, breaking replay order.
var chatEventLogFlushMu sync.Mutex

func chatEventLogStartWriter() bool {
	chatEventLogJournal.once.Do(func() {
		chatEventLogJournal.queue = make(chan eventLogWriteItem, eventLogQueueCapacity)
		chatEventLogJournal.flushReq = make(chan chan error, 1)
		go chatEventLogRunWriter()
	})
	return chatEventLogJournal.queue != nil
}

// chatEventLogFlush 是全局读屏障：排空队列并 flush 缓冲后返回。重放与
// 测试读文件前必须调用（跨 bridge 实例的写入方也一并覆盖）。
func chatEventLogFlush() {
	if chatEventLogJournal.flushReq == nil {
		return
	}
	chatEventLogFlushMu.Lock()
	defer chatEventLogFlushMu.Unlock()
	ack := make(chan error, 1)
	select {
	case chatEventLogJournal.flushReq <- ack:
		select {
		case <-ack:
		case <-time.After(2 * time.Second):
		}
	case <-time.After(2 * time.Second):
	}
}

// chatEventLogRunWriter 持有长生命周期句柄 + bufio 批量写 + 25ms 周期
// flush；空闲超过 eventLogIdleCloseAfter 关闭句柄。O_CREATE 只创建文件、
// 不会创建会话 events/ 目录：目录缺失时按路径惰性 MkdirAll（旧会话依赖，
// 见历史注释）。Go 在 Windows 以共享读/写打开文件，本进程重放与外部读取
// 不受长句柄影响。
func chatEventLogRunWriter() {
	ticker := time.NewTicker(eventLogFlushInterval)
	defer ticker.Stop()
	var (
		currentPath string
		f           *os.File
		buf         *bufio.Writer
		bufLen      int
		dirEnsured  = map[string]bool{}
		lastWrite   time.Time
	)
	noteFailure := func() {
		chatEventLogJournal.failures.Add(1)
	}
	ensureDir := func(path string) bool {
		if dirEnsured[path] {
			return true
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			noteFailure()
			return false
		}
		dirEnsured[path] = true
		return true
	}
	closeFile := func() {
		if buf != nil && bufLen > 0 {
			if err := buf.Flush(); err != nil {
				noteFailure()
			}
			bufLen = 0
		}
		if f != nil {
			_ = f.Close()
			f = nil
			buf = nil
		}
	}
	writeLine := func(item eventLogWriteItem) {
		if currentPath != item.path || f == nil {
			closeFile()
			currentPath = item.path
		}
		if f == nil {
			if !ensureDir(currentPath) {
				return
			}
			fh, err := os.OpenFile(currentPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
			if err != nil {
				noteFailure()
				return
			}
			f = fh
			buf = bufio.NewWriterSize(f, eventLogFlushBufferBytes)
		}
		n, err := buf.WriteString(item.line)
		bufLen += n
		if err == nil {
			err = buf.WriteByte('\n')
			bufLen++
		}
		if err != nil || n != len(item.line) {
			noteFailure()
			return
		}
		lastWrite = time.Now()
	}
	flush := func() {
		if buf != nil && bufLen > 0 {
			if err := buf.Flush(); err != nil {
				noteFailure()
			}
			bufLen = 0
		}
	}
	for {
		select {
		case item := <-chatEventLogJournal.queue:
			writeLine(item)
		drain:
			for drained := 0; drained < eventLogQueueCapacity; drained++ {
				select {
				case more := <-chatEventLogJournal.queue:
					writeLine(more)
				default:
					break drain
				}
			}
			if bufLen >= eventLogFlushBufferBytes {
				flush()
			}
		case <-ticker.C:
			flush()
			if f != nil && time.Since(lastWrite) > eventLogIdleCloseAfter {
				closeFile()
			}
		case ack := <-chatEventLogJournal.flushReq:
			// Drain already-enqueued rows before acknowledging. A flush request
			// is a read barrier for replay; writing the buffer without first
			// consuming the queue lets a later synchronous control row land
			// before earlier delta rows.
		drainFlush:
			for drained := 0; drained < eventLogQueueCapacity; drained++ {
				select {
				case item := <-chatEventLogJournal.queue:
					writeLine(item)
				default:
					break drainFlush
				}
			}
			flush()
			ack <- nil
		}
	}
}

// replayEventLog 从事件日志重放全部记录（事件 + 用户输入，保持全序），
// 幂等重建渲染模型与 Scene 数据面（重放前模型必须为空，即新 bridge；
// Scene 同样从空重建，保证恢复后的 Scene 与实时路径等价）。返回重放
// 记录数；日志不存在时静默返回 0。
//
// 该入口不携带 scrollback 重放授权，供诊断与单测使用；会话加载必须走
// replaySessionLoadEventLog。
func (b *chatRuntimeEventBridge) replayEventLog() (uint64, error) {
	return b.replayEventLogWithLoadAuthorization(false)
}

// replaySessionLoadEventLog 是会话加载（/resume、--session、启动恢复）的重放入口。
// 重放重建的 Scene 就是本次加载的 canonical 投影，因此最后一次 replacement
// snapshot 与一次性 scrollback 重放授权作为同一个 action 发布；日志缺失或为空时
// 同样发布一个 replacement snapshot（空 Scene），使“加载空会话”依旧显式清空
// 上一个会话的投影，而不是把授权留给旧 Scene。
func (b *chatRuntimeEventBridge) replaySessionLoadEventLog() (uint64, error) {
	return b.replayEventLogWithLoadAuthorization(true)
}

func (b *chatRuntimeEventBridge) replayEventLogWithLoadAuthorization(sessionLoad bool) (uint64, error) {
	// P3：journal 已异步化——重放读文件前先落盘在途行（全局读屏障，
	// 覆盖跨 bridge 实例的写入方）。
	chatEventLogFlush()
	if b == nil || b.renderEncoder == nil {
		return 0, nil
	}
	path := b.eventLogFilePath()
	if path == "" {
		b.publishReplayedScene(sessionLoad)
		return 0, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			b.publishReplayedScene(sessionLoad)
			return 0, nil
		}
		b.eventLogMu.Lock()
		b.eventLogFailures++
		b.eventLogMu.Unlock()
		return 0, err
	}
	// 重放是启动关键路径上最贵的一段：大会话的事件日志可达几十 MB，读取 /
	// 逐行解析 / 逐事件 Encode 三段必须分开计量，否则 ready 前后的卡顿只能
	// 看到一个合计数，无法判断是 IO、JSON 还是渲染模型。
	markChatStartup("eventlog_read")
	type entry struct {
		historyReset           bool
		history                []runtimetypes.Message
		historyResetHeader     string
		event                  runtimeevents.Event
		userInput              string             // 非空表示用户输入注入记录（无 runtime 事件类型）
		assistant              string             // 非空表示 direct assistant 终态注入记录
		assistantBoundaryGroup string             // 可选；旧日志为空时保持独立块语义
		command                string             // 非空表示命令结果注入记录
		err                    string             // 非空表示操作错误注入记录
		supplement             string             // 非空表示本地补充注入记录
		priorityKind           string             // approval_requested/question_asked
		priorityKey            string             // request_id/question_id-derived key
		priorityTranscript     string             // retained prompt + answer
		interaction            string             // 非空表示用户交互输出注入记录
		interactionAnchor      *encoding.Tail     // 交互输出触发时刻锚点
		document               render.Document    // 可选结构化 command/interaction IR
		trim                   *eventLogTrimEntry // L1.1 便宜路径（非 nil 时以上字段均为零值）
	}
	var entries []entry
	// L1.1：逐行手工切分 + 三类便宜路径（设计/不变量见 chat_eventlog_trim.go）。
	// 相对 bufio.Scanner：(a) 行切片直接指向 raw，省掉 Text()+[]byte() 两次拷贝；
	// (b) 摆脱 64KB token 上限（真实会话最长行 65,516B，距上限仅 20B，再长一点
	// 就会整段报 token too long 而中止恢复）；(c) 已知 opNone 类型（Tier A）与
	// tool.progress 不再全量解码。AICLI_RESUME_REPLAY_TRIM=0 时逐字节回到旧路径。
	trimEnabled := !eventLogTrimDisabled()
	var trimmedLines, cheapProgress, cheapStarted uint64
	lineIndex := 0
	for start := 0; start < len(raw); {
		lineIndex++
		var line []byte
		line, start = eventLogNextLine(raw, start)
		if len(line) == 0 {
			continue
		}
		if trimEnabled {
			if evType := eventLogTypePrefix(line); evType != "" {
				if _, skip := eventLogTrimAlwaysSkip[evType]; skip {
					entries = append(entries, entry{trim: &eventLogTrimEntry{kind: evType}})
					trimmedLines++
					continue
				}
				if evType == eventLogProgressFastType {
					if fast, ok := decodeEventLogProgressFast(line); ok {
						entries = append(entries, entry{trim: &eventLogTrimEntry{
							rawLine:   line,
							lineIndex: lineIndex,
							callID:    fast.CallID,
							detail:    fast.progressText(),
						}})
						cheapProgress++
						continue
					}
					// 便宜解码失败（含损坏 JSON）→ 回落全量解析，报错语义不变。
				}
				if evType == eventLogStartedFastType {
					if fast, ok := decodeEventLogStartedFast(line); ok {
						entries = append(entries, entry{trim: &eventLogTrimEntry{
							rawLine:   line,
							lineIndex: lineIndex,
							started:   &fast,
						}})
						cheapStarted++
						continue
					}
					// 同上：解码失败一律回落全量解析（错误语义与行号不变）。
				}
			}
		}
		var ev runtimeevents.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			b.eventLogMu.Lock()
			b.eventLogFailures++
			b.eventLogMu.Unlock()
			return uint64(lineIndex - 1), fmt.Errorf("event log line %d: %w", lineIndex, err)
		}
		if ev.Type == "" {
			// 注入记录行（runtimeevents.Event 的 Type 恒非空）：按非空
			// 字段判别类别（用户输入 / 命令结果 / 操作错误 / 交互输出）。
			var inj eventLogInjection
			if err := json.Unmarshal(line, &inj); err != nil {
				b.eventLogMu.Lock()
				b.eventLogFailures++
				b.eventLogMu.Unlock()
				return uint64(lineIndex - 1), fmt.Errorf("event log line %d: invalid injection record", lineIndex)
			}
			switch {
			case inj.HistoryReset:
				entries = append(entries, entry{
					historyReset:       true,
					history:            inj.History,
					historyResetHeader: inj.HistoryResetHeader,
				})
			case inj.UserInput != "":
				entries = append(entries, entry{userInput: inj.UserInput})
			case inj.Assistant != "":
				entries = append(entries, entry{
					assistant: inj.Assistant, assistantBoundaryGroup: inj.AssistantBoundaryGroup,
				})
			case inj.Command != "":
				// 命令回执默认写入事件日志（保留审计），但 resume 不回放：
				// 只读命令（/export 等）的回执是本次运行的画面，每次 resume 都重放
				// 会累积历史、污染可恢复会话。--debug 模式开启时才回放，用于
				// 调试命令渲染与 Scene 重建。
				if b.session == nil || !chatSessionDebugMode(b.session) {
					continue
				}
				en := entry{command: inj.Command}
				if inj.Document != nil {
					en.document = inj.Document.Clone()
				}
				entries = append(entries, en)
			case inj.Error != "":
				entries = append(entries, entry{err: inj.Error})
			case inj.Supplement != "":
				// 瞬时通知（恢复摘要 / 退出提示 / 系统状态）不参与重放：
				// 新日志里它们根本不会写入（submitEphemeralSupplement），
				// 旧日志里已写入的在这里丢弃，避免历次通知重新进场。
				if chatTransientSupplementNotice(inj.Supplement) {
					continue
				}
				entries = append(entries, entry{supplement: inj.Supplement})
			case inj.PriorityKind != "" && inj.PriorityKey != "" && inj.PriorityTranscript != "":
				entries = append(entries, entry{
					priorityKind: inj.PriorityKind, priorityKey: inj.PriorityKey,
					priorityTranscript: inj.PriorityTranscript,
				})
			case inj.Interaction != "":
				en := entry{interaction: inj.Interaction, interactionAnchor: inj.InteractionAnchor}
				if inj.Document != nil {
					en.document = inj.Document.Clone()
				}
				entries = append(entries, en)
			default:
				b.eventLogMu.Lock()
				b.eventLogFailures++
				b.eventLogMu.Unlock()
				return uint64(lineIndex - 1), fmt.Errorf("event log line %d: empty injection record", lineIndex)
			}
			continue
		}
		entries = append(entries, entry{event: ev})
	}
	markChatStartup("eventlog_parse")
	// 重建 Scene 数据面：与实时路径走同一入口（Encode → ChangeSet →
	// ChangeSetMapper.Apply）。Replay 内部即逐事件 Encode，但丢弃
	// ChangeSet，因此这里显式循环以同步驱动 Scene；语义等价。
	// 注入记录同样经 SubmitUserInput / SubmitCommand / SubmitError →
	// applyChangeSet 恢复，顺序与实时路径一致（同一日志全序）。
	b.renderMu.Lock()
	b.resetCanonicalHistoryProjectionLocked()
	var replayErr error
	replayErrLine := 0
applyEntries:
	for _, en := range entries {
		switch {
		case en.historyReset:
			b.resetCanonicalHistoryProjectionLocked()
			b.seedPersistedHistoryLocked(buildPersistedHistorySeedUnits(en.history), en.historyResetHeader)
		case en.userInput != "":
			b.applyChangeSet(b.renderEncoder.SubmitUserInput(en.userInput))
		case en.assistant != "":
			b.applyChangeSet(b.renderEncoder.SubmitAssistantWithBoundaryGroup(
				en.assistant, en.assistantBoundaryGroup,
			))
		case en.command != "":
			b.applyChangeSet(b.renderEncoder.SubmitCommandDocument(en.command, en.document))
		case en.err != "":
			b.applyChangeSet(b.renderEncoder.SubmitError(en.err))
		case en.supplement != "":
			b.applyChangeSet(b.renderEncoder.SubmitSupplement(en.supplement))
		case en.priorityKind != "" && en.priorityKey != "" && en.priorityTranscript != "":
			b.applyChangeSet(b.renderEncoder.SubmitPriorityPromptTranscript(
				en.priorityKind, en.priorityKey, en.priorityTranscript,
			))
		case en.interaction != "":
			// 交互输出：按全序重建到该行时模型状态与实时注入时刻等价，
			// 锚点 ItemID 必然存在（实时时 Tail 指向模型尾部项）；锚点
			// nil（空模型触发）退化为 append，与实时路径一致。
			b.applyChangeSet(b.renderEncoder.SubmitUserInteractionDocument(en.interaction, en.document, en.interactionAnchor))
		case en.trim != nil && en.trim.kind != "":
			// Tier A（已知 opNone 类型）：payload 与其余字段均不参与判定，
			// 只回放类型名。仍逐条 Encode，保持 clock / EncodeCount / Tail
			// 与实时路径一致（opNone 不产生任何变更）。
			if !isChatRenderDataPlaneSuppressedEvent(en.trim.kind) {
				b.applyChangeSet(b.renderEncoder.Encode(runtimeevents.Event{Type: en.trim.kind}))
			}
		case en.trim != nil && en.trim.started != nil:
			// llm.request.started 便宜解析（L1.2）：读取面按构造就是 identity
			// 6 键 + envelope TraceID，apply 分支没有第二路径，因此没有守卫
			// （设计见 chat_eventlog_trim.go 的 eventLogStartedEvent）。
			// 抑制判定与全量路径同源，保持两条路径逐字一致。
			if !isChatRenderDataPlaneSuppressedEvent(eventLogStartedFastType) {
				b.applyChangeSet(b.renderEncoder.Encode(eventLogStartedEvent(*en.trim.started)))
			}
		case en.trim != nil:
			// tool.progress 便宜解析：仅当编码器确认会走 upsert 分支时才用
			// 最小事件（该分支读取面 = tool_call_id + toolProgressText）；
			// 否则回落全量解码，与实时路径逐字等价。
			if b.renderEncoder.ToolProgressAttachable(en.trim.callID) {
				b.applyChangeSet(b.renderEncoder.Encode(
					eventLogProgressEvent(en.trim.callID, en.trim.detail),
				))
				break
			}
			b.eventLogMu.Lock()
			b.eventLogCheapFallback++
			b.eventLogMu.Unlock()
			var ev runtimeevents.Event
			if err := json.Unmarshal(en.trim.rawLine, &ev); err != nil {
				// 解析期已用便宜解码验证过 JSON 合法；此处失败属"全量解码对
				// 同一行更严格"的极端情况（如字段类型不符），按旧语义计入
				// 失败并中止重放。
				b.eventLogMu.Lock()
				b.eventLogFailures++
				b.eventLogMu.Unlock()
				replayErr = fmt.Errorf("event log line %d: %w", en.trim.lineIndex, err)
				replayErrLine = en.trim.lineIndex
				break applyEntries
			}
			if !isChatRenderDataPlaneSuppressedEvent(ev.Type) {
				b.applyChangeSet(b.renderEncoder.Encode(ev))
			}
		default:
			// 与实时路径 Handle 同源抑制：input.queue.* / dynamic_status /
			// user_submitted 等镜像事件实时时已挡在渲染数据面外（只进日志
			// 与 SSE），重放同样跳过，保证重放与实时语义等价（否则会导致
			// "aicli.chat.dynamic_status" 一类 KindSystem 噪声单元格）。
			if !isChatRenderDataPlaneSuppressedEvent(en.event.Type) {
				b.applyChangeSet(b.renderEncoder.Encode(en.event))
			}
		}
	}
	b.renderMu.Unlock()
	if replayErr != nil {
		return uint64(replayErrLine - 1), replayErr
	}
	markChatStartup("eventlog_apply")
	b.eventLogMu.Lock()
	b.eventLogReplayed = uint64(len(entries))
	b.eventLogTrimmed = trimmedLines
	b.eventLogCheapProgress = cheapProgress
	b.eventLogCheapStarted = cheapStarted
	b.eventLogMu.Unlock()
	// Replay rebuilds the same semantic Scene used by live runtime events. Once
	// the reconstruction is complete, publish one immutable snapshot through
	// the UI actor so AppState does not retain a pre-replay transcript. This is
	// a data-plane bridge only: the legacy replay presenter remains unchanged
	// until the later Compose/TerminalSession migration.
	b.publishReplayedScene(sessionLoad)
	return uint64(len(entries)), nil
}

// publishReplayedScene posts the replayed Scene as one immutable snapshot. The
// session-load variant carries the load re-proof marker inside that same
// action, so the reducer installs the loaded Scene and re-proves its plan from
// source in one transition.
func (b *chatRuntimeEventBridge) publishReplayedScene(sessionLoad bool) {
	if b == nil || b.session == nil || b.session.Interaction == nil {
		return
	}
	if sessionLoad {
		b.session.Interaction.postReplacementTranscriptSnapshotFromBridge(b)
		return
	}
	b.session.Interaction.postTranscriptSnapshotFromBridge(b)
}

// eventLogStats 返回事件日志状态（/debug 诊断用）。
func (b *chatRuntimeEventBridge) eventLogStats() (path string, count, replayed, failures uint64) {
	if b == nil {
		return "", 0, 0, 0
	}
	b.eventLogMu.Lock()
	defer b.eventLogMu.Unlock()
	return b.eventLogFilePath(), b.eventLogCount, b.eventLogReplayed, b.eventLogFailures + chatEventLogJournal.failures.Load()
}

// eventLogTrimStats 返回恢复重放便宜路径的计数（/debug 归因用，L1.1/L1.2）。
// 与 eventLogStats 分开返回，避免改动后者的四值签名（已有调用点与测试）。
func (b *chatRuntimeEventBridge) eventLogTrimStats() (trimmed, cheapProgress, cheapStarted, cheapFallback uint64) {
	if b == nil {
		return 0, 0, 0, 0
	}
	b.eventLogMu.Lock()
	defer b.eventLogMu.Unlock()
	return b.eventLogTrimmed, b.eventLogCheapProgress, b.eventLogCheapStarted, b.eventLogCheapFallback
}

// eventLogSkippedCompactView 报告本次装载是否走了 compact 后视图的跳过快路径
// （/debug 归因用）。
func (b *chatRuntimeEventBridge) eventLogSkippedCompactView() bool {
	if b == nil {
		return false
	}
	b.eventLogMu.Lock()
	defer b.eventLogMu.Unlock()
	return b.eventLogCompactViewSkipped
}

// renderModelSnapshot 返回编码器当前渲染模型快照（/debug 诊断用）。
func (b *chatRuntimeEventBridge) renderModelSnapshot() *encoding.RenderModel {
	if b == nil || b.renderEncoder == nil {
		return nil
	}
	return b.renderEncoder.Snapshot()
}

// renderEncoderStats 返回编码器运行统计（/debug 诊断用）。
func (b *chatRuntimeEventBridge) renderEncoderStats() encoding.Stats {
	if b == nil || b.renderEncoder == nil {
		return encoding.Stats{}
	}
	return b.renderEncoder.Stats()
}

// sceneSnapshot 返回 Scene 不可变快照（/debug 诊断与 presenter 消费前置）。
// 与 renderModelSnapshot 互补：模型是数据面权威，Scene 是渲染面权威；
// 双跑模式下二者应逐项一致（身份/顺序/终态）。
func (b *chatRuntimeEventBridge) sceneSnapshot() *scene.Snapshot {
	if b == nil {
		return nil
	}
	// Snapshot populates the Scene's cached pointer on a new revision. Web
	// refreshes and UI actor posts can request that revision concurrently.
	b.sceneMu.Lock()
	defer b.sceneMu.Unlock()
	if b.renderScene == nil {
		return nil
	}
	return b.renderScene.Snapshot()
}

// activeMutableCell 以 O(1) 快路径返回当前可变 cell（P1-1）：delta 热路径
// 不再为投影一个 cell 重建 O(cells) 的 Snapshot。只需要活跃 cell 的调用方
// 必须用本方法而不是 sceneSnapshot；需要整快照（挂载/替换/诊断）时仍走
// sceneSnapshot。
func (b *chatRuntimeEventBridge) activeMutableCell() *scene.TranscriptCell {
	if b == nil {
		return nil
	}
	b.sceneMu.RLock()
	defer b.sceneMu.RUnlock()
	if b.renderScene == nil {
		return nil
	}
	cell, _ := b.renderScene.MutableCell()
	return cell
}

// sceneStats 返回 Scene 映射统计（/debug 诊断用）。
func (b *chatRuntimeEventBridge) sceneStats() (cells, revision, failures uint64, lastErr string) {
	if b == nil {
		return 0, 0, 0, ""
	}
	b.sceneMu.RLock()
	defer b.sceneMu.RUnlock()
	if b.renderScene == nil {
		return 0, 0, b.sceneApplyFailures, b.sceneLastError
	}
	return uint64(b.renderScene.Len()), b.renderScene.Revision(), b.sceneApplyFailures, b.sceneLastError
}

// checkTextParity 是渲染层双跑文本对照探针（切片 9）的 bridge 侧实现：
// coordinator 每提交一个完整块（writeRowsLocked）即回调本方法，传入旧路径
// 实际写出的行序列（含跨块 gap 空行）。本方法按 cell 逐块对照（切片 10）：
// LayoutTranscript 的 gap 行归属后继 cell，每个完整块对应一个已完成 cell：
//
//   - 已对照 cell 数越界（Scene 落后或旧路径超前）→ mismatch；
//   - 行数不等或逐行不相等 → mismatch；
//   - 全部相等 → 推进到下一 cell，matched++。
//   - 行内容与当前 cell 不一致 → 在前向窗口内重对齐（详见
//     realignTextParityAfterMismatch）；窗口内无匹配且同一 cell 连续 mismatch
//     达到 chatTextParityStuckTolerance → 跳过该 cell，保证对照游标最终前进。
//
// user cell 的 legacy 行先剥离样式前缀 "> "（RenderText 只投影语义内容，
// 样式属于 presenter 层，见 scene.RenderText 约束）；错误块以 KindSystem
// 呈现，legacy 行剥离错误图标前缀（theme.ErrorIcon + 空格，message.go
// MessageError chrome），与 user 前缀同理；assistant/tool 等块无样式前缀，
// 原样对照。
//
// 只读旁路审计：不改变任何输出行为；统计经 textParityStats 供 /debug 展示。
// 对照假设：除 reasoning 外，同会话事件序列下，旧路径完整块序列与 Scene
// cell 序列一一对应（切片 7/8/10 已固化该等价，含用户输入注入）。Reasoning
// 现在由 Scene 独占语义正文，divider 与 terminal chrome 由 presentation
// 派生，不再对应一个 legacy writeRowsLocked 完整块，因此在对照游标中跳过；
// 它由 reasoning 专用的 source/projection/physical-terminal 测试覆盖。
// chatTextParityStuckTolerance / chatTextParityResyncLookahead 定义错位自愈
// 边界：每次 mismatch 都在有界窗口内尝试前向重对齐（避免把探针变成全量扫描）；
// 重对齐失败且同一 cell 连续 mismatch 达到容忍度（容忍一次瞬时滞后，如 Scene
// 镜像事件尚未被消费完）才强制跳过一个 cell，保证对照游标最终前进。
const (
	chatTextParityStuckTolerance  = 2
	chatTextParityResyncLookahead = 4
)

func (b *chatRuntimeEventBridge) checkTextParity(blockRows []string) {
	if b == nil || len(blockRows) == 0 {
		return
	}
	b.textParityMu.Lock()
	defer b.textParityMu.Unlock()
	b.textParityBlocks++
	snap := b.sceneSnapshot()
	if snap == nil || len(snap.Cells) == 0 {
		b.recordTextParityMiss("block %d: scene snapshot empty", b.textParityBlocks)
		return
	}
	groups := sceneBlockGroups(snap)
	skippedReasoningGapRows := b.skipTextParityReasoningGaps(groups)
	if b.textParityCell >= len(groups) {
		b.recordTextParityMiss("block %d: scene cells=%d consumed=%d block=%d (overflow)",
			b.textParityBlocks, len(groups), b.textParityCell, len(blockRows))
		return
	}
	ok, detail := parityCompleteBlockCompare(groups[b.textParityCell], blockRows, skippedReasoningGapRows)
	if ok {
		b.textParityCell++
		b.textParityMatched++
		b.textParityStuckCount = 0
		return
	}
	b.recordTextParityMiss("block %d: %s", b.textParityBlocks, detail)
	if b.realignTextParityAfterMismatch(groups, blockRows) {
		return
	}
	if b.noteTextParityMismatch() {
		b.skipStuckTextParityCell(len(groups))
	}
}

// skipTextParityReasoningGaps 跳过 Scene 独占的 reasoning 分组（其正文不再
// 经过 legacy writeRowsLocked 完整块），返回这些分组在 legacy 侧前置的 gap
// 空行数（gap 行归属后继 cell，见 sceneBlockGroups）。
func (b *chatRuntimeEventBridge) skipTextParityReasoningGaps(groups []sceneBlockGroup) int {
	skipped := 0
	for b.textParityCell < len(groups) && groups[b.textParityCell].kind == scene.KindReasoning {
		skipped += groups[b.textParityCell].leadingGapRows
		b.textParityCell++
	}
	return skipped
}

// recordTextParityMiss 记录一次不一致，并把详情写入 /debug 审计段；详情与
// 上一次相同时不重复覆盖（同一错位不反复刷新调试面，也不改变任何输出行为）。
func (b *chatRuntimeEventBridge) recordTextParityMiss(format string, args ...any) {
	b.textParityMissed++
	if msg := fmt.Sprintf(format, args...); msg != b.textParityLastErr {
		b.textParityLastErr = msg
	}
}

// noteTextParityMismatch 累计同一 cell 上连续 mismatch 的块数；达到
// chatTextParityStuckTolerance 即返回 true，由调用方强制跳过一个 cell。
func (b *chatRuntimeEventBridge) noteTextParityMismatch() bool {
	if b.textParityStuckCell == b.textParityCell {
		b.textParityStuckCount++
	} else {
		b.textParityStuckCell = b.textParityCell
		b.textParityStuckCount = 1
	}
	return b.textParityStuckCount >= chatTextParityStuckTolerance
}

// parityCompleteBlockCompare 比较一个 Scene 分组与本次 legacy 完整块行序列
// （口径与 checkTextParity 注释一致）：reasoning 跳过后遗留的前导 gap 行按
// legacy 口径补在分组行前；user 块剥离 "> " 前缀并忽略块前导 gap 行（prompt
// 重绘单独输出），system 块剥离 ErrorIcon 前缀。不一致时返回可读详情
// （行数/行号与两侧文本），供 /debug 审计段定位。
func parityCompleteBlockCompare(g sceneBlockGroup, blockRows []string, leadingGapRows int) (bool, string) {
	wantLines := g.lines
	if leadingGapRows > 0 {
		withGap := make([]string, 0, leadingGapRows+len(wantLines))
		withGap = append(withGap, make([]string, leadingGapRows)...)
		wantLines = append(withGap, wantLines...)
	}
	if g.kind == scene.KindUser {
		// 旧路径 user 块的前导 gap 由 prompt 重绘（writePromptGapLocked）
		// 输出，不在块行内；数据面把该 gap 归属后继 user cell。对照时
		// 忽略前导 gap 行（gap 行本身不属于 writeRowsLocked 对照范围）。
		for len(wantLines) > 0 && wantLines[0] == "" {
			wantLines = wantLines[1:]
		}
	}
	if len(wantLines) != len(blockRows) {
		return false, fmt.Sprintf("cell rows=%d block=%d (row count mismatch)", len(wantLines), len(blockRows))
	}
	for i, r := range blockRows {
		if g.kind == scene.KindUser {
			r = strings.TrimPrefix(r, "> ")
		}
		if g.kind == scene.KindSystem {
			r = strings.TrimPrefix(r, ui.GetTheme(ui.ThemeAuto).ErrorIcon+"  ")
		}
		if wantLines[i] != r {
			return false, fmt.Sprintf("row %d: legacy=%q scene=%q", i, r, wantLines[i])
		}
	}
	return true, ""
}

// realignTextParityAfterMismatch 在前向窗口内寻找与本次块行一致的 Scene 分组
// （Scene 多出 legacy 无对应块的 cell，或两侧提交顺序错位造成的偏移）：找到则
// 对齐到该分组之后（textParityResyncs++）并返回 true。
//
// 窗口内没有一致分组时返回 false 且不推进游标：典型场景是 Scene 镜像事件尚未
// 被消费完（瞬时滞后），此时该块的内容确实还不在 Scene 中，跳过分组会造成真
// 正的对齐丢失；这类情况交由 noteTextParityMismatch 的容忍度逻辑兜底。
func (b *chatRuntimeEventBridge) realignTextParityAfterMismatch(groups []sceneBlockGroup, blockRows []string) bool {
	if b.textParityCell >= len(groups) {
		return false
	}
	limit := b.textParityCell + 1 + chatTextParityResyncLookahead
	if limit > len(groups) {
		limit = len(groups)
	}
	gapRows := 0
	for idx := b.textParityCell + 1; idx < limit; idx++ {
		if groups[idx].kind == scene.KindReasoning {
			gapRows += groups[idx].leadingGapRows
			continue
		}
		if ok, _ := parityCompleteBlockCompare(groups[idx], blockRows, gapRows); ok {
			b.textParityCell = idx + 1
			b.textParityResyncs++
			b.textParityStuckCount = 0
			return true
		}
	}
	return false
}

// skipStuckTextParityCell 在同一 cell 上连续 mismatch 超过容忍度时强制前进
// 一个 cell（textParitySkips++）：占位 cell（Scene 有 legacy 无对应完整块）
// 或真实内容缺口不会永久拖住对照游标——旧行为下游标停留会让后续每个完整块
// 都与同一 cell 重复对照，直到会话结束（每块追加一次 missed 并重建整快照
// 分组）。
func (b *chatRuntimeEventBridge) skipStuckTextParityCell(groupCount int) {
	if b.textParityCell >= groupCount {
		return
	}
	b.textParityCell++
	b.textParitySkips++
	b.textParityStuckCount = 0
}

// sceneBlockGroup 是 Scene 投影按 cell 分组后的一个完整块行序列
// （LayoutTranscript gap 行归属后继 cell，§7.4）。
type sceneBlockGroup struct {
	kind           scene.CellKind
	lines          []string
	leadingGapRows int
}

// sceneBlockGroups 按 cell 分组 LayoutTranscript 行：gap 行归属后继 cell。
// 供 checkTextParity（双跑对照探针）与 sceneBlockSource（Scene presenter
// 模式的完整块行源）共用同一分组语义，保证两态下"Scene 侧块行"定义一致。
func sceneBlockGroups(snap *scene.Snapshot) []sceneBlockGroup {
	if snap == nil {
		return nil
	}
	rows := scene.LayoutTranscript(snap.Cells, snap.Revision)
	var groups []sceneBlockGroup
	groupByID := make(map[scene.CellID]int)
	// 一次建 kind 索引：旧实现按行线性扫描 snap.Cells，长历史（15K 行级）下
	// 为 O(cells²)；而本函数被对照探针与 Scene presenter 源在每个完整块提交
	// 时各调用一次，属提交热路径。
	kindByID := make(map[scene.CellID]scene.CellKind, len(snap.Cells))
	for _, c := range snap.Cells {
		if c != nil {
			kindByID[c.ID] = c.Kind
		}
	}
	cellKindOf := func(id scene.CellID) scene.CellKind {
		if kind, ok := kindByID[id]; ok {
			return kind
		}
		return scene.KindSystem
	}
	for _, row := range rows {
		idx, ok := groupByID[row.CellID]
		if !ok {
			idx = len(groups)
			groupByID[row.CellID] = idx
			groups = append(groups, sceneBlockGroup{kind: cellKindOf(row.CellID)})
		}
		if row.Gap > 0 {
			groups[idx].leadingGapRows++
		}
		groups[idx].lines = append(groups[idx].lines, row.Text)
	}
	return groups
}

// sceneBlockSource 返回 Scene presenter 模式的完整块行源（P3 切换的
// feature flag 出口）：flag（AICLI_SCENE_PRESENTER）关闭时返回 nil
// （coordinator 保持旧路径，行为完全不变）；开启时返回按块顺序消费
// Scene 投影的闭包——writeRowsLocked 的每个完整块可见行 = Scene 对应
// cell 组的 LayoutTranscript 行（含跨块 gap 空行，user 前导 gap 由
// prompt 重绘输出故剥离）+ 样式 chrome（user "> "、system ErrorIcon）。
// 消费前做内容对应校验：入参块行（剥 chrome 与前导 gap 空行）必须与
// 某个未消费分组的行（剥前导 gap 空行）完全一致才消费该分组——完整块
// 语义（整 cell 提交）。流式残差/部分提交（内容仅为分组前缀或后缀）与
// 不相关块一律不消费、不推进，回退旧行；这样部分块不会被整组内容
// 顶替，后续完整块仍能按内容找到自己的分组。闭包返回空表示 Scene 侧
// 尚无对应分组（快照缺失/无匹配/分组耗尽），调用方回退旧行并靠探针
// 报告 mismatch。
func (b *chatRuntimeEventBridge) sceneBlockSource() func(blockRows []string) []string {
	if b == nil || !b.scenePresenterMode {
		return nil
	}
	var mu sync.Mutex
	nextGroup := 0
	normalizeBlockRows := func(rows []string) []string {
		if len(rows) == 0 {
			return nil
		}
		out := make([]string, 0, len(rows))
		for i, r := range rows {
			if i == 0 && r == "" {
				// 跨块 gap 空行：Scene 分组与旧路径块行都可能带，对照时忽略。
				continue
			}
			r = strings.TrimPrefix(r, "> ")
			r = strings.TrimPrefix(r, ui.GetTheme(ui.ThemeAuto).ErrorIcon+"  ")
			out = append(out, r)
		}
		return out
	}
	rowsEqual := func(a, b []string) bool {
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
	return func(blockRows []string) []string {
		mu.Lock()
		defer mu.Unlock()
		snap := b.sceneSnapshot()
		groups := sceneBlockGroups(snap)
		want := normalizeBlockRows(blockRows)
		// 内容对应：从 nextGroup 起找第一个行内容与本次块完全一致的分组。
		// 找不到（残差/部分提交/快照滞后）→ 不消费不推进，回退旧行。
		idx := -1
		for i := nextGroup; i < len(groups); i++ {
			if rowsEqual(want, normalizeBlockRows(groups[i].lines)) {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil
		}
		// 与 checkTextParity 对称：被跳过的 reasoning 分组的前导 gap 行在本
		// 块输出前置（legacy 路径把这些空行作为本块的前导 gapBlank 写出，
		// 如 user → reasoning → assistant 时 assistant 块前的空行）。
		leadBlanks := 0
		for i := nextGroup; i < idx; i++ {
			if groups[i].kind == scene.KindReasoning {
				leadBlanks += groups[i].leadingGapRows
			}
		}
		g := groups[idx]
		nextGroup = idx + 1
		out := make([]string, 0, leadBlanks+len(g.lines))
		for j := 0; j < leadBlanks; j++ {
			out = append(out, "")
		}
		for i, line := range g.lines {
			if i == 0 && g.kind == scene.KindUser && line == "" {
				// 与 checkTextParity 对称：旧路径 user 块的前导 gap 由
				// prompt 重绘（writePromptGapLocked）输出，不在块行内。
				continue
			}
			switch g.kind {
			case scene.KindUser:
				out = append(out, "> "+line)
			case scene.KindSystem:
				if line == "" {
					// gap/空白行不加 chrome：旧路径中跨块 gap 由
					// writeRowsLocked 的 gapBlank 输出为空行，探针
					// （checkTextParity）对照时 gap 行同样不参与 chrome。
					out = append(out, line)
				} else {
					out = append(out, ui.GetTheme(ui.ThemeAuto).ErrorIcon+"  "+line)
				}
			default:
				out = append(out, line)
			}
		}
		return out
	}
}

// textParityStats 返回渲染层文本对照统计（/debug 审计段展示用）。
func (b *chatRuntimeEventBridge) textParityStats() (blocks, matched, missed uint64, lastErr string) {
	if b == nil {
		return 0, 0, 0, ""
	}
	b.textParityMu.Lock()
	defer b.textParityMu.Unlock()
	return b.textParityBlocks, b.textParityMatched, b.textParityMissed, b.textParityLastErr
}

// textParityAlignmentStats 返回错位自愈统计（/debug 审计段展示用）：
// resyncs 为窗口内前向重对齐成功次数，skips 为窗口内无匹配、跳过 cell 的
// 次数。两者持续增长说明 legacy/Scene 块序列存在系统性错位，需要排查投影
// 覆盖缺口（而非探针本身）。
func (b *chatRuntimeEventBridge) textParityAlignmentStats() (resyncs, skips uint64) {
	if b == nil {
		return 0, 0
	}
	b.textParityMu.Lock()
	defer b.textParityMu.Unlock()
	return b.textParityResyncs, b.textParitySkips
}

// renderModelTail 返回编码器当前尾部锚点（ItemID/Seq）。
// /debug、/model 等用户交互输出以触发时刻的该锚点为界参与渲染总序
// （不进入编码器因果链，见统一编码器方案 §5.5）。
func (b *chatRuntimeEventBridge) renderModelTail() *encoding.Tail {
	if b == nil || b.renderEncoder == nil {
		return nil
	}
	return b.renderEncoder.Tail()
}

// recordInteractionAnchor 捕获触发时刻的模型尾部锚点（/debug、/model 等用户交互输出用）。
// 交互输出不进入编码器因果链，以该锚点为界参与渲染总序（见统一编码器方案 §5.5）。
// Tail 为值类型副本，模型后续增长不会影响已记录锚点。同时登记 pending
// 交互标记（供 RenderCommandDocument 提交点按锚定语义注入，见
// submitCommandResult / consumePendingInteraction）。
func (b *chatRuntimeEventBridge) recordInteractionAnchor(source string) *encoding.Tail {
	if b == nil {
		return nil
	}
	tail := b.renderModelTail()
	b.interactionAnchorMu.Lock()
	defer b.interactionAnchorMu.Unlock()
	if tail != nil {
		b.interactionAnchor = tail
		b.interactionAnchorAt = time.Now()
		b.interactionAnchorSource = source
		b.interactionAnchorCount++
	}
	b.pendingInteractionSource = source
	b.pendingInteractionTail = tail
	return tail
}

// consumePendingInteraction 读取并清除 pending 交互标记（RenderCommandDocument
// 提交点用：有 pending 说明本次命令是 /debug、/model 等交互输出，应按锚点
// 插入而非普通命令追加）。返回 (source, tail)；无 pending 时 source 为空。
func (b *chatRuntimeEventBridge) consumePendingInteraction() (string, *encoding.Tail) {
	if b == nil {
		return "", nil
	}
	b.interactionAnchorMu.Lock()
	defer b.interactionAnchorMu.Unlock()
	source := b.pendingInteractionSource
	tail := b.pendingInteractionTail
	b.pendingInteractionSource = ""
	b.pendingInteractionTail = nil
	return source, tail
}

// clearPendingInteraction 清除 pending 交互标记（legacy 无 cell 输出路径
// 用；防止锚点残留污染后续普通命令注入）。
func (b *chatRuntimeEventBridge) clearPendingInteraction() {
	if b == nil {
		return
	}
	b.interactionAnchorMu.Lock()
	defer b.interactionAnchorMu.Unlock()
	b.pendingInteractionSource = ""
	b.pendingInteractionTail = nil
}

// lastInteractionAnchor 返回最近一次用户交互锚点（/debug 诊断展示用）。
func (b *chatRuntimeEventBridge) lastInteractionAnchor() (tail *encoding.Tail, at time.Time, source string, count uint64) {
	if b == nil {
		return nil, time.Time{}, "", 0
	}
	b.interactionAnchorMu.Lock()
	defer b.interactionAnchorMu.Unlock()
	return b.interactionAnchor, b.interactionAnchorAt, b.interactionAnchorSource, b.interactionAnchorCount
}

// forwardLateRuntimeEvent hands an event that never entered the render queue to
// the exec event bridge so control-plane consumers keep observing it even when
// the debug line for it is throttled or skipped.
func (b *chatRuntimeEventBridge) forwardLateRuntimeEvent(event runtimeevents.Event) {
	if b == nil || b.session == nil || b.session.ExecEventBridge == nil {
		return
	}
	if b.isForeignSessionContentEvent(event) {
		return
	}
	b.session.ExecEventBridge.HandleRuntimeEvent(event)
}

// chatRuntimeLateReasonClosedRunEpoch 是 UI 动作因 run epoch 未开启/已关闭而被
// 围栏拒绝的原因标签；chat_ui_actor.go 与统计共用同一常量，避免字符串漂移。
const chatRuntimeLateReasonClosedRunEpoch = "runtime event action targets closed run epoch"

// chatRuntimeLateDropStats 是被拒 late runtime action 的只读诊断快照。
type chatRuntimeLateDropStats struct {
	Total       uint64
	ClosedEpoch uint64
	// IdleNoRun / ClosedAfterRun / ActiveMismatch 把 ClosedEpoch 按显式 run 状态
	// 细分（P1-1）：idle=本会话尚未开启任何 run（epoch 0 哨兵误报），
	// closed=上一个 run 已结束的迟到事件，activeMismatch=有活动 run 但 epoch
	// 不匹配（跨 run 混入）。修复前三者都被记为同一个 "closed run epoch"。
	IdleNoRun      uint64
	ClosedAfterRun uint64
	ActiveMismatch uint64
	LastType       string
	LastReason     string
	LastAt         time.Time
	// Reported* 是已上报到 EventBus（→ usageanalytics "fence" 来源）的计数水位；
	// 与累计计数同址（单点计数器），不再另持一份并行镜像。
	ReportedIdleNoRun      uint64
	ReportedClosedAfterRun uint64
	ReportedActiveMismatch uint64
}

func (b *chatRuntimeEventBridge) logLateRuntimeEvent(event runtimeevents.Event, reason string) {
	if b == nil || b.session == nil {
		return
	}
	b.recordLateRuntimeDrop(event, reason)
	b.forwardLateRuntimeEvent(event)
	b.writeLateRuntimeDebug(event, reason)
}

// recordLateRuntimeDrop 累计被拒动作。刻意不读取当前 epoch：本函数会被
// coalesced stream / deferred 队列等调用点复用，读取 epoch 需要 renderMu，
// 存在重入风险；当前 epoch 由 RunEpoch() / writeLateRuntimeDebug 单独给出。
func (b *chatRuntimeEventBridge) recordLateRuntimeDrop(event runtimeevents.Event, reason string) {
	if b == nil {
		return
	}
	b.lateDropMu.Lock()
	b.lateDropStats.Total++
	if reason == chatRuntimeLateReasonClosedRunEpoch {
		b.lateDropStats.ClosedEpoch++
		switch b.RunState() {
		case chatRunStateClosed:
			b.lateDropStats.ClosedAfterRun++
		case chatRunStateRunning:
			b.lateDropStats.ActiveMismatch++
		default:
			b.lateDropStats.IdleNoRun++
		}
	}
	b.lateDropStats.LastType = event.Type
	b.lateDropStats.LastReason = reason
	b.lateDropStats.LastAt = time.Now()
	b.lateDropMu.Unlock()
}

// chatRunState 是事件桥 run 生命周期的显式状态，取代 "epoch 0" 的双关语义：
// epoch 0 既表示"本会话尚未开启任何 run"，又被围栏当作"无效/已关闭"哨兵。
type chatRunState string

const (
	chatRunStateIdle    chatRunState = "idle"
	chatRunStateRunning chatRunState = "running"
	chatRunStateClosed  chatRunState = "closed"
)

func chatRunStateFromInt(v int32) chatRunState {
	switch v {
	case 1:
		return chatRunStateRunning
	case 2:
		return chatRunStateClosed
	default:
		return chatRunStateIdle
	}
}

// setRunState 写入显式 run 状态（原子，调用方可持 renderMu）。
func (b *chatRuntimeEventBridge) setRunState(state chatRunState) {
	if b == nil {
		return
	}
	switch state {
	case chatRunStateRunning:
		b.runState.Store(1)
	case chatRunStateClosed:
		b.runState.Store(2)
	default:
		b.runState.Store(0)
	}
}

// markRunClosed 只在确有 run 进行时把状态推进到 closed：EndRun 可能被防御性
// 调用（从未 BeginRun 的路径），那不应把 idle 误标成 closed。
func (b *chatRuntimeEventBridge) markRunClosed() {
	if b == nil {
		return
	}
	if b.RunState() == chatRunStateRunning {
		b.setRunState(chatRunStateClosed)
	}
}

// RunState 报告当前 run 生命周期状态（idle/running/closed）；零值即 idle。
// 与 RunEpoch 的区别：epoch 只在 run 开始时自增（0 无法区分"没跑过"与
// "跑完又回到零"），显式状态是诊断与归因的唯一事实来源。
func (b *chatRuntimeEventBridge) RunState() chatRunState {
	if b == nil {
		return chatRunStateIdle
	}
	return chatRunStateFromInt(b.runState.Load())
}

// RunEpoch 报告事件桥当前 run epoch（0 = 本会话尚未开启任何 run；是否已跑完
// 请用 RunState）。
func (b *chatRuntimeEventBridge) RunEpoch() uint64 { return b.currentRunEpoch() }

// RunActive 报告事件桥当前是否有活动 run。
func (b *chatRuntimeEventBridge) RunActive() bool { return b.isRunActive() }

// LateRuntimeDropStats 返回被围栏/归属守卫拒绝的 late action 诊断计数
// （总数、其中 closed-epoch 数、最后一条的类型/原因/时间）。
func (b *chatRuntimeEventBridge) LateRuntimeDropStats() (total, closedEpoch uint64, lastType, lastReason string, lastAt time.Time) {
	if b == nil {
		return 0, 0, "", "", time.Time{}
	}
	b.lateDropMu.Lock()
	defer b.lateDropMu.Unlock()
	s := b.lateDropStats
	return s.Total, s.ClosedEpoch, s.LastType, s.LastReason, s.LastAt
}

// LateRuntimeDropBreakdown 返回 "closed run epoch" 类拒绝按显式 run 状态的细分。
func (b *chatRuntimeEventBridge) LateRuntimeDropBreakdown() (idleNoRun, closedAfterRun, activeMismatch uint64) {
	if b == nil {
		return 0, 0, 0
	}
	b.lateDropMu.Lock()
	defer b.lateDropMu.Unlock()
	s := b.lateDropStats
	return s.IdleNoRun, s.ClosedAfterRun, s.ActiveMismatch
}

// publishRenderFenceDrops 把自上次上报以来新增的 late action 拒绝计数发给
// EventBus（usageanalytics 落进 usage_render_fence_drops，/analytics/errors 以
// source="fence" 呈现）。同步发布：只在确有增量时发生（每轮至多一次），与
// 其它会话级事件（chat_turn_events / chat_input_events）的发布语义一致。
func (b *chatRuntimeEventBridge) publishRenderFenceDrops(turnID string) {
	if b == nil || b.session == nil {
		return
	}
	host := b.session.LocalRuntimeHost
	if host == nil {
		return
	}
	b.lateDropMu.Lock()
	stats := b.lateDropStats
	idle := stats.IdleNoRun - stats.ReportedIdleNoRun
	closed := stats.ClosedAfterRun - stats.ReportedClosedAfterRun
	activeMismatch := stats.ActiveMismatch - stats.ReportedActiveMismatch
	if idle == 0 && closed == 0 && activeMismatch == 0 {
		b.lateDropMu.Unlock()
		return
	}
	b.lateDropStats.ReportedIdleNoRun = stats.IdleNoRun
	b.lateDropStats.ReportedClosedAfterRun = stats.ClosedAfterRun
	b.lateDropStats.ReportedActiveMismatch = stats.ActiveMismatch
	reason := stats.LastReason
	b.lateDropMu.Unlock()

	sessionID := currentRuntimeSessionID(b.session)
	if sessionID != "" && host.EventBus != nil {
		host.EventBus.Publish(runtimeevents.Event{
			Type:      runtimeevents.EventRenderFenceDropped,
			SessionID: sessionID,
			Payload: map[string]interface{}{
				"idle":            int(idle),
				"closed":          int(closed),
				"active_mismatch": int(activeMismatch),
				"last_reason":     reason,
				"turn_id":         strings.TrimSpace(turnID),
			},
		})
	}
}

// chatLateDebugWriteInterval 限频 P1-10：迟到/被拒事件 debug 落盘每秒至多一条。
const chatLateDebugWriteInterval = time.Second

// writeLateRuntimeDebugThrottled 是 payload marshal + 同步 debug 写的限频闸门：
// 每秒放行至多一条，被限流条目只累计计数（suppressed_total 随放行条目可见）。
// 调用方必须把 marshal 移到本闸门之后，避免被拒事件仍付出序列化成本。
func (b *chatRuntimeEventBridge) writeLateRuntimeDebugThrottled(event runtimeevents.Event, message string) {
	if b == nil || b.session == nil {
		return
	}
	now := time.Now().UnixNano()
	for {
		last := b.lateDebugLastWriteNano.Load()
		if last != 0 && now-last < int64(chatLateDebugWriteInterval) {
			b.lateDebugSuppressedTotal.Add(1)
			return
		}
		if b.lateDebugLastWriteNano.CompareAndSwap(last, now) {
			break
		}
	}
	payload, _ := json.Marshal(event.Payload)
	writeSessionDebugInfo(
		b.session,
		fmt.Sprintf("%s suppressed_total=%d payload=%s", message, b.lateDebugSuppressedTotal.Load(), payload),
		false,
	)
}

func (b *chatRuntimeEventBridge) writeLateRuntimeDebug(event runtimeevents.Event, reason string) {
	if b == nil || b.session == nil {
		return
	}
	b.writeLateRuntimeDebugThrottled(event, fmt.Sprintf("[runtime-event] render suppressed reason=%q type=%q session_id=%q trace_id=%q current_run_epoch=%d run_active=%t",
		reason, event.Type, event.SessionID, event.TraceID, b.currentRunEpoch(), b.isRunActive()))
}

// currentRunEpoch reports the bridge's current run epoch (0 when no run has
// begun on this session yet). Diagnostic aid: a suppressed event storm while
// current_run_epoch stays 0 means the emitting turn bypassed BeginRun.
func (b *chatRuntimeEventBridge) currentRunEpoch() uint64 {
	if b == nil {
		return 0
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	return b.runEpoch
}

func (b *chatRuntimeEventBridge) reserveEventQueueBytes(size int64) {
	b.eventQueueMu.Lock()
	defer b.eventQueueMu.Unlock()
	for b.eventQueueByteLimit > 0 && b.eventQueueBytes > 0 && size > b.eventQueueByteLimit-b.eventQueueBytes {
		b.eventQueueCond.Wait()
	}
	b.eventQueueBytes += size
}

func (b *chatRuntimeEventBridge) releaseEventQueueBytes(size int64) {
	b.eventQueueMu.Lock()
	b.eventQueueBytes -= size
	if b.eventQueueBytes < 0 {
		b.eventQueueBytes = 0
	}
	b.eventQueueCond.Broadcast()
	b.eventQueueMu.Unlock()
}

func (b *chatRuntimeEventBridge) WaitForCurrentEvents(timeout time.Duration) bool {
	if b == nil || timeout <= 0 {
		return true
	}
	deadline := time.Now().Add(timeout)
	stableSince := time.Time{}
	lastSeenEnqueued := uint64(0)
	for {
		// Keep draining the ordered backlog while the queue frees slots so the
		// drain window reflects the full ingress, not just already-queued work.
		b.pumpBacklog()
		b.progressMu.Lock()
		enqueued := b.enqueuedEvents
		processed := b.processedEvents
		b.progressMu.Unlock()
		b.streamMu.Lock()
		criticalPending := b.backlogCriticalRetained
		b.streamMu.Unlock()
		// Deferred events are accepted by the bridge but not yet in the bounded
		// queue, so the counters above cannot see them. Reporting "settled"
		// while a backlog is pending would let callers read (and return) a
		// half-delivered timeline.
		deferredPending := b.deferredBacklogSize()
		now := time.Now()
		if processed >= enqueued && criticalPending == 0 && deferredPending == 0 {
			if stableSince.IsZero() || enqueued != lastSeenEnqueued {
				stableSince = now
				lastSeenEnqueued = enqueued
			}
			if now.Sub(stableSince) >= chatRuntimeEventSettleWindow {
				if coordinator := b.sessionInteraction(); coordinator != nil {
					if !coordinator.waitUIActorIdleTimeout(time.Until(deadline)) {
						return false
					}
				}
				return true
			}
		} else {
			stableSince = time.Time{}
			lastSeenEnqueued = enqueued
		}
		if now.After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (b *chatRuntimeEventBridge) sessionInteraction() *chatInteractionCoordinator {
	if b == nil || b.session == nil {
		return nil
	}
	return b.session.Interaction
}

// isRunEpochCurrent is the actor-side epoch fence. A queued RuntimeEvent is
// only applied while its captured run epoch matches the current one. Events
// from a previous run are rejected as soon as the next BeginRun advances the
// epoch; events after EndRun remain renderable so ambient background work such
// as async team orchestration can finish its timeline.
func (b *chatRuntimeEventBridge) isRunEpochCurrent(epoch uint64) bool {
	if b == nil {
		return false
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	return epoch != 0 && epoch == b.runEpoch
}

func (b *chatRuntimeEventBridge) handleStructuredLogEvent(event runtimeevents.Event) {
	if b == nil || b.session == nil || b.session.Logger == nil {
		return
	}
	if !b.isRunActive() || !b.isPrimarySessionEvent(event) {
		return
	}
	switch event.Type {
	case runtimechat.EventLLMRequestStarted, "llm.request.started":
		b.logLLMRequestStarted(event)
	case runtimechat.EventLLMRequestFinished, "llm.request.finished":
		b.logLLMRequestFinished(event)
	case runtimechat.EventToolStarted, "tool.requested":
		b.logToolRequested(event)
	case runtimechat.EventToolFinished, "tool.completed":
		b.logToolCompleted(event)
	case runtimechat.EventAssistantMessage:
		b.logAssistantMessage(event)
	case runtimechat.EventSessionEnd:
		b.logSessionEnd(event)
	}
}

func (b *chatRuntimeEventBridge) logLLMRequestStarted(event runtimeevents.Event) {
	state, _, prompt := b.ensureRequestLogState(event, true)
	if state == nil || state.RequestLogged {
		return
	}
	state.StartedAt = runtimeEventTimestamp(event)
	state.RequestLogged = true
	b.session.Logger.LogRequest(state.Scope, buildRuntimeEventLogContent(event, prompt))
	if debugInfo := formatRuntimeLLMRequestDebugInfo(event); debugInfo != "" {
		writeSessionDebugInfo(b.session, debugInfo, false)
	}
}

func (b *chatRuntimeEventBridge) logLLMRequestFinished(event runtimeevents.Event) {
	state, _, _ := b.ensureRequestLogState(event, false)
	if state == nil {
		state, _, _ = b.ensureRequestLogState(event, true)
	}
	if state == nil {
		return
	}
	state.FinishedAt = runtimeEventTimestamp(event)
	if state.ResponseLogged {
		return
	}
	content := buildRuntimeEventLogContent(event, "")
	success := payloadBoolValue(event.Payload, "success")
	toolCallCount := intPayloadValue(event.Payload, "tool_call_count")
	durationMs := runtimeEventDurationMs(state.StartedAt, state.FinishedAt)
	if !success {
		err := runtimeEventError(event.Payload)
		b.session.Logger.LogResponse(state.Scope, content, nil, b.session.Stream, err, durationMs)
		state.ResponseLogged = true
		state.AwaitingAssistantResult = false
		state.PendingResponseContent = nil
		if debugInfo := formatRuntimeLLMRequestDebugInfo(event); debugInfo != "" {
			writeSessionDebugInfo(b.session, debugInfo, false)
		}
		return
	}
	if toolCallCount > 0 {
		b.session.Logger.LogResponse(state.Scope, content, nil, b.session.Stream, nil, durationMs)
		state.ResponseLogged = true
		state.AwaitingAssistantResult = false
		state.PendingResponseContent = nil
		if debugInfo := formatRuntimeLLMRequestDebugInfo(event); debugInfo != "" {
			writeSessionDebugInfo(b.session, debugInfo, false)
		}
		return
	}
	state.PendingResponseContent = content
	state.AwaitingAssistantResult = true
	if debugInfo := formatRuntimeLLMRequestDebugInfo(event); debugInfo != "" {
		writeSessionDebugInfo(b.session, debugInfo, false)
	}
}

func (b *chatRuntimeEventBridge) logToolRequested(event runtimeevents.Event) {
	scope, ok := b.scopeForEvent(event)
	if !ok {
		return
	}
	toolCallID := strings.TrimSpace(payloadStringValue(event.Payload["tool_call_id"]))
	if toolCallID == "" {
		return
	}
	if !b.markToolCallLogged(toolCallID) {
		return
	}
	b.session.Logger.LogToolCall(scope, toolCallID, runtimeEventToolName(event), cloneRuntimeEventLogPayload(event.Payload))
}

func (b *chatRuntimeEventBridge) logToolCompleted(event runtimeevents.Event) {
	scope, ok := b.scopeForEvent(event)
	if !ok {
		return
	}
	toolCallID := strings.TrimSpace(payloadStringValue(event.Payload["tool_call_id"]))
	if toolCallID == "" {
		return
	}
	resultPayload := cloneRuntimeEventLogPayload(event.Payload)
	err := runtimeEventError(event.Payload)
	callSummary := runtimeToolExecutionSummaryCall(event)
	if callSummary.RawOutputArtifactPath != "" {
		recordLocalShellArtifactPath(b.session, callSummary.RawOutputArtifactPath)
	}
	if !b.markToolResultLogged(toolCallID, callSummary) {
		return
	}
	b.session.Logger.LogToolResult(scope, toolCallID, runtimeEventToolName(event), resultPayload, err)
}

// markToolCallLogged 在 logMu 下登记一次工具调用；返回 false 表示重复登记。
//
// 2026-10-15 真机回归（session_20261015162537_MMZm63Qi，qq-bot1 绑定会话）：
// sidecar/IM 提交的轮没有 CLI BeginRun，runActive 由 adoptPrimaryRunTurnLocked
// 打开，而日志用的 map 只在 BeginRun 里创建 —— 首次 tool 事件在 nil map 上写入
// 触发 panic "assignment to entry in nil map"；panic 被 UIController.apply 恢复
// 后，原先手写的 b.logMu.Unlock() 被跳过，logMu 永久泄漏为已锁定：actor 随后在
// ensureRequestLogState 的 logMu.Lock 上永久阻塞（现场 goroutine 74 卡死 23 分钟、
// mailbox 积满 256），IM 输入的渲染投影与回合结算全部停摆。这里必须惰性建 map
// （沿用 ensureRequestLogState 的守卫），并用 defer 解锁保证任何 panic 都不泄漏锁。
func (b *chatRuntimeEventBridge) markToolCallLogged(toolCallID string) bool {
	b.logMu.Lock()
	defer b.logMu.Unlock()
	if b.loggedToolCalls == nil {
		b.loggedToolCalls = make(map[string]struct{})
	}
	if _, exists := b.loggedToolCalls[toolCallID]; exists {
		return false
	}
	b.loggedToolCalls[toolCallID] = struct{}{}
	return true
}

// markToolResultLogged 与 markToolCallLogged 同构；登记成功时在同一临界区内追加
// 一条执行摘要（供 logSessionEnd 汇总）。返回 false 表示重复登记。
func (b *chatRuntimeEventBridge) markToolResultLogged(toolCallID string, summary aicliToolExecutionCallSummary) bool {
	b.logMu.Lock()
	defer b.logMu.Unlock()
	if b.loggedToolResults == nil {
		b.loggedToolResults = make(map[string]struct{})
	}
	if _, exists := b.loggedToolResults[toolCallID]; exists {
		return false
	}
	b.loggedToolResults[toolCallID] = struct{}{}
	b.toolExecutionCalls = append(b.toolExecutionCalls, summary)
	return true
}

func (b *chatRuntimeEventBridge) logAssistantMessage(event runtimeevents.Event) {
	state, _ := b.latestRequestLogState(event)
	if state == nil || state.ResponseLogged {
		return
	}
	content := cloneRuntimeEventLogPayload(event.Payload)
	if len(state.PendingResponseContent) > 0 {
		content = mergeRuntimeEventLogContent(state.PendingResponseContent, content)
	}
	b.session.Logger.LogResponse(state.Scope, content, nil, b.session.Stream, nil, runtimeEventDurationMs(state.StartedAt, state.FinishedAt))
	state.ResponseLogged = true
	state.AwaitingAssistantResult = false
	state.PendingResponseContent = nil
}

func (b *chatRuntimeEventBridge) logSessionEnd(event runtimeevents.Event) {
	pendingStates := b.pendingAssistantRequestStates(event)
	if len(pendingStates) > 0 {
		runErr := error(nil)
		if !payloadBoolValue(event.Payload, "success") {
			runErr = runtimeEventError(event.Payload)
		}
		for _, state := range pendingStates {
			if state == nil || state.ResponseLogged {
				continue
			}
			content := cloneRuntimeEventLogPayload(event.Payload)
			if len(state.PendingResponseContent) > 0 {
				content = mergeRuntimeEventLogContent(state.PendingResponseContent, content)
			}
			b.session.Logger.LogResponse(state.Scope, content, nil, b.session.Stream, runErr, runtimeEventDurationMs(state.StartedAt, state.FinishedAt))
			state.ResponseLogged = true
			state.AwaitingAssistantResult = false
			state.PendingResponseContent = nil
		}
	}
	scope := b.toolExecutionSummaryScope(event)
	if scope.TurnID == "" && scope.RequestID == "" {
		return
	}
	b.logMu.Lock()
	if b.toolSummaryLogged || len(b.toolExecutionCalls) == 0 {
		b.logMu.Unlock()
		return
	}
	calls := append([]aicliToolExecutionCallSummary(nil), b.toolExecutionCalls...)
	b.toolSummaryLogged = true
	b.logMu.Unlock()
	successCount := 0
	errorCount := 0
	for _, call := range calls {
		if call.Success {
			successCount++
		} else {
			errorCount++
		}
	}
	b.session.Logger.LogToolExecutionSummary(scope, buildToolExecutionSummary(calls, successCount, errorCount))
}

func (b *chatRuntimeEventBridge) ensureRequestLogState(event runtimeevents.Event, allowCreate bool) (*chatRuntimeRequestLogState, string, string) {
	if b == nil {
		return nil, "", ""
	}
	key := runtimeEventRequestKey(event)
	traceID := runtimeEventTraceID(event)
	b.logMu.Lock()
	defer b.logMu.Unlock()
	if key == "" && traceID != "" {
		key = b.traceLatestRequestKey[traceID]
	}
	if key == "" {
		key = b.latestRequestKey
	}
	state := b.requestLogState[key]
	if state != nil || !allowCreate {
		return state, key, ""
	}
	if b.requestLogState == nil {
		b.requestLogState = make(map[string]*chatRuntimeRequestLogState)
	}
	prompt := b.activeRunPrompt
	state = &chatRuntimeRequestLogState{
		Scope: newRuntimeEventLogScope(b.session, prompt),
	}
	b.requestLogState[key] = state
	b.latestRequestKey = key
	if traceID != "" {
		if b.traceLatestRequestKey == nil {
			b.traceLatestRequestKey = make(map[string]string)
		}
		b.traceLatestRequestKey[traceID] = key
	}
	b.activeRunPrompt = ""
	return state, key, prompt
}

func (b *chatRuntimeEventBridge) latestRequestLogState(event runtimeevents.Event) (*chatRuntimeRequestLogState, string) {
	state, key, _ := b.ensureRequestLogState(event, false)
	if state != nil {
		return state, key
	}
	return b.latestRequestStateForTrace(runtimeEventTraceID(event))
}

func (b *chatRuntimeEventBridge) latestRequestStateForTrace(traceID string) (*chatRuntimeRequestLogState, string) {
	if b == nil {
		return nil, ""
	}
	b.logMu.Lock()
	defer b.logMu.Unlock()
	key := ""
	if traceID != "" && b.traceLatestRequestKey != nil {
		key = b.traceLatestRequestKey[traceID]
	}
	if key == "" {
		key = b.latestRequestKey
	}
	if key == "" {
		return nil, ""
	}
	return b.requestLogState[key], key
}

func (b *chatRuntimeEventBridge) scopeForEvent(event runtimeevents.Event) (aicliLogScope, bool) {
	state, _ := b.latestRequestLogState(event)
	if state == nil {
		return aicliLogScope{}, false
	}
	return state.Scope, true
}

func (b *chatRuntimeEventBridge) pendingAssistantRequestStates(event runtimeevents.Event) []*chatRuntimeRequestLogState {
	if b == nil {
		return nil
	}
	traceID := runtimeEventTraceID(event)
	b.logMu.Lock()
	defer b.logMu.Unlock()
	states := make([]*chatRuntimeRequestLogState, 0, 1)
	if traceID != "" && b.traceLatestRequestKey != nil {
		if key := b.traceLatestRequestKey[traceID]; key != "" {
			if state := b.requestLogState[key]; state != nil && state.AwaitingAssistantResult && !state.ResponseLogged {
				states = append(states, state)
				return states
			}
		}
	}
	for _, state := range b.requestLogState {
		if state != nil && state.AwaitingAssistantResult && !state.ResponseLogged {
			states = append(states, state)
		}
	}
	return states
}

func (b *chatRuntimeEventBridge) toolExecutionSummaryScope(event runtimeevents.Event) aicliLogScope {
	if scope, ok := b.scopeForEvent(event); ok {
		return scope
	}
	return aicliLogScope{}
}

func (b *chatRuntimeEventBridge) isRunActive() bool {
	if b == nil {
		return false
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	return b.runActive
}

func newRuntimeEventLogScope(session *ChatSession, prompt string) aicliLogScope {
	if session == nil {
		return aicliLogScope{}
	}
	return nextLogScope(session, prompt)
}

func buildRuntimeEventLogContent(event runtimeevents.Event, prompt string) map[string]interface{} {
	content := cloneRuntimeEventLogPayload(event.Payload)
	content["source"] = "actor_runtime_event"
	content["event_type"] = strings.TrimSpace(event.Type)
	if traceID := runtimeEventTraceID(event); traceID != "" {
		content["trace_id"] = traceID
	}
	if toolName := runtimeEventToolName(event); toolName != "" {
		content["tool_name"] = toolName
	}
	if strings.TrimSpace(prompt) != "" {
		content["user_message"] = prompt
	}
	return content
}

func cloneRuntimeEventLogPayload(payload map[string]interface{}) map[string]interface{} {
	if len(payload) == 0 {
		return map[string]interface{}{}
	}
	cloned := make(map[string]interface{}, len(payload))
	for key, value := range payload {
		cloned[key] = value
	}
	return cloned
}

func mergeRuntimeEventLogContent(base map[string]interface{}, extra map[string]interface{}) map[string]interface{} {
	if len(base) == 0 && len(extra) == 0 {
		return map[string]interface{}{}
	}
	merged := cloneRuntimeEventLogPayload(base)
	for key, value := range extra {
		merged[key] = value
	}
	return merged
}

func runtimeEventTraceID(event runtimeevents.Event) string {
	return firstNonEmptyChatValue(strings.TrimSpace(event.TraceID), payloadStringValue(event.Payload["trace_id"]))
}

func runtimeEventRequestKey(event runtimeevents.Event) string {
	traceID := runtimeEventTraceID(event)
	stepLabel := payloadStringValue(event.Payload["step"])
	if traceID == "" && stepLabel == "" {
		return ""
	}
	if stepLabel == "" {
		stepLabel = "step"
	}
	return traceID + ":" + stepLabel
}

func runtimeEventTimestamp(event runtimeevents.Event) time.Time {
	if !event.Timestamp.IsZero() {
		return event.Timestamp
	}
	return time.Now().UTC()
}

func runtimeEventExplicitTimestamp(event runtimeevents.Event) time.Time {
	return event.Timestamp
}

func runtimeEventDurationMs(start time.Time, end time.Time) int64 {
	if start.IsZero() {
		return 0
	}
	if end.IsZero() {
		end = time.Now().UTC()
	}
	if end.Before(start) {
		return 0
	}
	return end.Sub(start).Milliseconds()
}

func runtimeEventError(payload map[string]interface{}) error {
	errText := strings.TrimSpace(payloadStringValue(payload["error"]))
	if errText == "" {
		return nil
	}
	return fmt.Errorf("%s", errText)
}

func runtimeEventToolName(event runtimeevents.Event) string {
	return firstNonEmptyChatValue(strings.TrimSpace(event.ToolName), payloadStringValue(event.Payload["tool_name"]))
}

// runtimeEventHasToolCallIdentity gates mutable tool projections. A tool name
// alone is not a safe owner because concurrent calls may share it; incomplete
// legacy events remain visible through the system/timeline fallback instead.
func runtimeEventHasToolCallIdentity(event runtimeevents.Event) bool {
	return strings.TrimSpace(payloadStringValue(event.Payload["tool_call_id"])) != ""
}

func runtimeToolTimelinePayload(event runtimeevents.Event) map[string]interface{} {
	toolName := runtimeEventToolName(event)
	payload := cloneRuntimeEventLogPayload(event.Payload)
	if strings.TrimSpace(toolName) != "" && strings.TrimSpace(payloadStringValue(payload["tool_name"])) == "" {
		payload["tool_name"] = toolName
	}
	return payload
}

func runtimeToolExecutionSummaryCall(event runtimeevents.Event) aicliToolExecutionCallSummary {
	toolCallID := strings.TrimSpace(payloadStringValue(event.Payload["tool_call_id"]))
	function := runtimeEventToolName(event)
	success := runtimeEventError(event.Payload) == nil
	summaryText := strings.Join(chatToolSummaryLines(event.Payload), "\n")
	summary := aicliToolExecutionCallSummary{
		ToolCallID:    toolCallID,
		Function:      function,
		Success:       success,
		Error:         payloadStringValue(event.Payload["error"]),
		ToolSource:    strings.TrimSpace(payloadStringValue(event.Payload[toolresult.SourceKey])),
		OutputKind:    strings.TrimSpace(payloadStringValue(event.Payload[toolresult.MetadataKey])),
		ResultPreview: summaryText,
		ResultBytes:   len(summaryText),
	}
	applyToolExecutionOutputCaptureMetadata(&summary, event.Payload)
	applyToolExecutionShellMetadata(&summary, event.Payload)
	return summary
}

// isRuntimeToolTerminalEventType 判断事件是否属于工具调用终态（完成/失败/
// 取消），这些事件会携带调用时长并触发调用后渲染。
func isRuntimeToolTerminalEventType(eventType string) bool {
	switch eventType {
	case runtimechat.EventToolFinished, "tool.completed", "tool.failed", "tool.cancelled", "tool.canceled":
		return true
	}
	return false
}

// enrichRuntimeToolDuration 在 Scene 数据面编码之前为工具终态事件注入
// duration_ms（从 toolCallStartedAt 记录的调用起始时刻与事件时间戳之差）。
// enrichTimelineEvent 也在计算该值，但发生在 encodeRenderModelEvent 之后，
// 只服务 timeline 渲染；本方法复用同一 startedAt 账本，使 encoder 的
// toolCallCompletedTitle 也能恢复 "in 5ms" 时长后缀。消费后删除 startedAt，
// 与 enrichTimelineEvent 的消费语义保持一致（避免 map 残留）。
func (b *chatRuntimeEventBridge) enrichRuntimeToolDuration(event runtimeevents.Event) runtimeevents.Event {
	if b == nil {
		return event
	}
	switch event.Type {
	case runtimechat.EventToolFinished, "tool.completed", "tool.failed", "tool.cancelled", "tool.canceled":
	default:
		return event
	}
	payload := cloneRuntimeEventLogPayload(runtimeToolTimelinePayload(event))
	if intPayloadValue(payload, "duration_ms") > 0 {
		return event
	}
	toolCallKey := runtimeToolCallTimelineKey(event, payload)
	timestamp := runtimeEventExplicitTimestamp(event)
	if toolCallKey == "" || timestamp.IsZero() {
		return event
	}
	var startedAt time.Time
	b.renderMu.Lock()
	if b.toolCallStartedAt != nil {
		startedAt = b.toolCallStartedAt[toolCallKey]
		delete(b.toolCallStartedAt, toolCallKey)
	}
	b.renderMu.Unlock()
	if startedAt.IsZero() {
		return event
	}
	if durationMs := runtimeEventDurationMs(startedAt, timestamp); durationMs > 0 {
		enriched := cloneRuntimeEventLogPayload(event.Payload)
		enriched["duration_ms"] = durationMs
		event.Payload = enriched
	}
	return event
}

func runtimeToolCallTimelineKey(event runtimeevents.Event, payload map[string]interface{}) string {
	toolCallID := strings.TrimSpace(payloadStringValue(payload["tool_call_id"]))
	if toolCallID == "" {
		return ""
	}
	sessionID := firstNonEmptyChatValue(strings.TrimSpace(event.SessionID), payloadStringValue(payload["session_id"]))
	traceID := firstNonEmptyChatValue(strings.TrimSpace(event.TraceID), payloadStringValue(payload["trace_id"]))
	return strings.Join([]string{sessionID, traceID, toolCallID}, "\x00")
}

func (b *chatRuntimeEventBridge) enrichTimelineEvent(event runtimeevents.Event) runtimeevents.Event {
	if b == nil {
		return event
	}
	switch event.Type {
	case runtimechat.EventToolStarted, "tool.requested",
		runtimechat.EventToolFinished, "tool.completed", "tool.failed", "tool.cancelled", "tool.canceled":
	default:
		return event
	}
	payload := cloneRuntimeEventLogPayload(runtimeToolTimelinePayload(event))
	if payload == nil {
		payload = make(map[string]interface{})
	}
	toolCallKey := runtimeToolCallTimelineKey(event, payload)
	timestamp := runtimeEventExplicitTimestamp(event)
	switch event.Type {
	case runtimechat.EventToolStarted, "tool.requested":
		if toolCallKey != "" && !timestamp.IsZero() {
			b.renderMu.Lock()
			if b.toolCallStartedAt == nil {
				b.toolCallStartedAt = make(map[string]time.Time)
			}
			b.toolCallStartedAt[toolCallKey] = timestamp
			b.renderMu.Unlock()
		}
	case runtimechat.EventToolFinished, "tool.completed", "tool.failed", "tool.cancelled", "tool.canceled":
		if toolCallKey != "" && intPayloadValue(payload, "duration_ms") <= 0 && !timestamp.IsZero() {
			var startedAt time.Time
			b.renderMu.Lock()
			if b.toolCallStartedAt != nil {
				startedAt = b.toolCallStartedAt[toolCallKey]
				delete(b.toolCallStartedAt, toolCallKey)
			}
			b.renderMu.Unlock()
			if !startedAt.IsZero() {
				if durationMs := runtimeEventDurationMs(startedAt, timestamp); durationMs > 0 {
					payload["duration_ms"] = durationMs
				}
			}
		}
	}
	event.Payload = payload
	return event
}

func (b *chatRuntimeEventBridge) handleEvent(event runtimeevents.Event) {
	if b == nil || b.session == nil {
		return
	}
	userEcho := event.LocalUserEcho
	event.LocalUserEcho = nil
	b.observePrimaryRunTurn(event)
	// An auto-adopted run (sidecar-initiated turn that never went through a
	// CLI BeginRun) closes itself on its own session_end once the event has
	// been fully handled.
	if b.shouldEndAdoptedRun(event) {
		defer b.endAdoptedRun(event)
	}
	// A run that EndRun already closed can still receive its own terminal tail
	// (final assistant_message / session_end published after the executor
	// returned); close the tail window once the closing edge has been handled.
	if b.shouldEndClosingTail(event) {
		defer b.clearClosingTail(event)
	}
	// 结构化日志已由 worker 线程在消费入队时执行（handleQueuedEvent）：
	// UI actor 的 reducer 不得触碰 bridge 日志锁（见 handleQueuedEvent 注释）。
	b.updateComposerAgentStageForAmbientPrimaryRunEvent(event)
	switch event.Type {
	case "parent.turn.finalized", "parent.turn.canceled", "parent.turn.attention_required", runtimechat.EventSessionInterrupted:
		if notifier := b.session.TitleNotifier; notifier != nil && b.isPrimarySessionEvent(event) {
			turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
			if turnID != "" || event.Type == runtimechat.EventSessionInterrupted {
				notifier.setMailboxWaiting(turnID, false)
			}
		}
	}
	// Context accounting is session-scoped observability, not viewport
	// mutation: apply provider usage / compaction accounting before the
	// turn-ownership gate so a mismatched active turn cannot suppress it
	// (2026-10-11 incident: suppressed llm.request.* events left the status
	// bar on the local estimate while the provider counted 261K/262K).
	b.applyLLMRequestStatus(event)
	compactWindow := b.applySessionCompactStatus(event)
	// 网关 attention 的决议收口同理必须在 turn 归属闸门之前：resolved/answered
	// 载荷不带 turn_id（approvalResolvedEventPayload），闸门会把 active-run 期间
	// 的它们整批丢弃（豁免名单只有 requested/asked）——徽标就永远清不掉，直到
	// 回合结束才被 EndTurn 收走。交互路径自己也会清（幂等）；Web/远程决议路径
	// 只有这里清理（docs/gateway/08-notifications.md §3：决议 → attention 清空）。
	if event.Type == runtimechat.EventApprovalResolved {
		clearGatewayAttentionIfSet(b.session, event.SessionID, gatewayAttentionApproval)
	} else if event.Type == runtimechat.EventQuestionAnswered {
		clearGatewayAttentionIfSet(b.session, event.SessionID, gatewayAttentionQuestion)
	}
	if b.shouldSuppressMismatchedPrimaryTurnEvent(event) {
		if isChatRenderDataPlaneSuppressedEvent(event.Type) {
			// Mirror/diagnostic events (aicli.chat.dynamic_status, input.queue.*,
			// aicli.chat.user_submitted) never reach the render data plane: their
			// consumers are the SSE mirror and the TUI timeline. The ownership
			// guard exists to protect the viewport/transcript from foreign-turn
			// mutation, so an identity-less status tick being suppressed here is
			// the expected steady state. Logging each tick flooded the session
			// log (one payload marshal + debug write per status update) without
			// adding any signal.
			return
		}
		// P1-10：限频闸门在 marshal 之前——被拒事件洪峰不得放大为
		// 序列化 + 同步文件写风暴。
		b.writeLateRuntimeDebugThrottled(event, fmt.Sprintf("[runtime-event] render suppressed reason=%q type=%q session_id=%q trace_id=%q",
			"event turn does not match active run", event.Type, event.SessionID, event.TraceID))
		return
	}
	if b.session.ExecEventBridge != nil && !b.isForeignSessionContentEvent(event) {
		b.session.ExecEventBridge.HandleRuntimeEvent(event)
	}
	b.observeTurnBudgetWarning(event)
	if b.shouldSuppressLatePrimaryRunEvent(event) {
		return
	}
	// Observe only accepted events. This defer runs before closing-tail cleanup
	// and may complete an internal run whose EndRun beat the terminal event.
	defer b.observeInternalRunFinalization(event)
	// 编码必须在 ownership/suppression 校验之后：数据面只接收旧 UI 真正
	// 会渲染的事件，保证 Scene 与可见输出一致、事件日志重放等价。
	// 工具调用时长（duration_ms）由 enrichTimelineEvent 在编码之后才计算
	// （服务 timeline 渲染），导致 Scene 数据面拿不到调用后标题的
	// "in 5ms" 时长细节；这里在编码前为 tool 终态事件先行注入，对齐旧
	// compactToolCompletionTitle 的完整调用后渲染。
	if isRuntimeToolTerminalEventType(event.Type) {
		event = b.enrichRuntimeToolDuration(event)
	}
	b.encodeRenderModelEvent(event)
	b.updateComposerAgentStageForRuntimeEvent(event)
	if isTeamLifecycleRuntimeEvent(event.Type) && strings.TrimSpace(event.SessionID) != "" && !b.shouldAcceptTeamLifecycleRuntimeEvent(event) {
		return
	}
	b.updateChatTitleForRuntimeEvent(event)
	if b.handleAssistantReasoning(event) {
		return
	}
	if event.Type == runtimechat.EventAssistantReasoning || event.Type == "assistant.reasoning" {
		return
	}
	if b.handleAssistantDelta(event) {
		return
	}
	if b.handlePrimaryAssistantMessage(event) {
		b.writePromptIfIdle()
		return
	}
	flushedReasoning := b.shouldFlushReasoningOnSessionEnd(event)
	flushedAssistant := b.shouldFinalizeAssistantDeltaOnTerminalEvent(event)
	if (flushedReasoning || flushedAssistant) && !isPromptPreflightSessionEndEvent(event) {
		return
	}
	if b.shouldSuppressTimelineDuringAssistantStream(event) {
		return
	}
	// 子会话（subagent_spawn）的 tool.* / assistant.* 流绝不能渲染进父会话
	// timeline：renderChatRuntimeTimelineEvent 会把 tool.requested 渲染成
	// "• Running …"、tool.completed 渲染成 "[tool] …"，而本桥以
	// Subscribe("", …) 订阅全总线（子代理与父代理共用 EventBus，见
	// isForeignSessionContentEvent 的注释），此前只有编码数据面
	// （encodeRenderModelEvent）与 headless 桥做了身份过滤，交互式 timeline
	// 仍会把子代理工具行串进父回合。控制面投影（team/task 生命周期、mailbox、
	// subagent 终态、子会话 session_end）由 isForeignSessionContentEvent 放行，
	// 父侧标题与工具行清理依赖这些事件在此前已处理完毕。
	//
	// 例外：approval/question 交互即使来自子会话也必须放行到下方的交互处理，
	// 否则子代理等待用户输入会永久阻塞（父 console 是唯一输入面，见
	// TestChatRuntimeEvents_SerializesConcurrentApprovalsAndQuestions）。其
	// 渲染仍受隔离约束：下方在渲染前把 rendered 置空，子会话的 prompt 正文
	// 不会进入父 transcript；子会话交互的审计视图走 /agent <id> 独立视图。
	foreignContent := b.isForeignSessionContentEvent(event)
	if foreignContent && !runtimeEventRequiresLegacyInteraction(event) {
		return
	}
	suppressApprovalTimeline := false
	if event.Type == runtimechat.EventApprovalRequested {
		suppressApprovalTimeline = b.shouldSuppressApprovalTimeline(event)
	}
	renderedSomething := false
	rendered := chatRuntimeTimelineEvent{}
	timelineEvent := b.enrichTimelineEvent(event)
	if !suppressApprovalTimeline {
		rendered = renderChatRuntimeTimelineEvent(timelineEvent)
		if rendered.Line == "" {
			rendered = b.renderAsyncTeamSummaryFallback(event)
		}
	}
	// llm.retry：重试信息渲染在动态数据状态区域（composer 上方状态行），
	// 不进入 timeline/transcript（重试是过程状态，非持久历史）。格式复用
	// 旧 renderLLMRetryTimelineEvent 的重试详情（step/attempt/reason 等），
	// 由结构化 SetRetrying 呈现（detail 仅为展示数据，不参与语义判断）。
	if event.Type == "llm.retry" {
		// Retry is live process state, only meaningful while the run is active.
		// A late retry event (for example published without a turn_id by an
		// async LLM retry callback after the run settled) must not re-arm the
		// status line: it would wipe the frozen "Worked for ..." completion
		// summary and flip the state icon back to running.
		if parts := chatLLMRetryParts(event); len(parts) > 0 &&
			!b.isForeignSessionContentEvent(event) &&
			shouldRenderInteractiveOutput(b.session) && b.session.Interaction != nil {
			b.session.Interaction.SetRetrying(strings.Join(parts, " "))
		}
		rendered = chatRuntimeTimelineEvent{}
	}
	if rendered.DebugOnly && !isSessionDebugModeEnabled(b.session) {
		rendered = chatRuntimeTimelineEvent{}
	}
	if isRuntimeToolRequestedEventType(event.Type) &&
		b.isPrimarySessionEvent(event) &&
		runtimeEventHasToolCallIdentity(event) &&
		rendered.Line != "" &&
		shouldRenderInteractiveOutput(b.session) &&
		b.session.Interaction != nil {
		b.session.Interaction.SetToolAgentStageDisplay(
			payloadStringValue(event.Payload["tool_call_id"]),
			runtimeEventToolName(event),
			rendered.Line,
		)
		// Running belongs exclusively to ActiveBand. The matching final event
		// remains the single durable history cell.
		rendered = chatRuntimeTimelineEvent{}
		renderedSomething = true
	}
	if event.Type == "tool.progress" &&
		b.isPrimarySessionEvent(event) &&
		runtimeEventHasToolCallIdentity(event) &&
		shouldRenderInteractiveOutput(b.session) &&
		b.session.Interaction != nil {
		// A progress event with stable call identity is already represented by
		// the mutable Scene tool cell and the ActiveBand stage. Emitting its
		// compact timeline line would create a second visible rendering path and
		// make progress look like durable history. Identity-less progress keeps
		// the system fallback above so incomplete events remain observable.
		rendered = chatRuntimeTimelineEvent{}
		renderedSomething = true
	}
	// 子会话的 approval/question 已在上面放行到交互处理，但子会话内容绝不
	// 渲染进父 timeline/transcript：交互提示本身由 askQuestion/审批 UI 呈现
	// （那是输入面，不是历史），审计回放走 /agent <id> 独立视图。
	if foreignContent {
		rendered = chatRuntimeTimelineEvent{}
	}
	if rendered.Line != "" && shouldRenderInteractiveOutput(b.session) && b.shouldRenderTimelineEvent(rendered) {
		b.emitTimelineEvent(rendered)
		renderedSomething = true
	}
	// Only an accepted turn may project the committed window. The reducer
	// mirrors the resulting Scene after this event, before the next tool.
	if compactWindow > 0 && len(userEcho) > 0 && !payloadBoolValue(event.Payload, "manual") {
		b.renderCompactUserEcho(event.SessionID, compactWindow, userEcho)
	}
	if response := b.asyncTeamAssistantResponse(event); response != "" && shouldRenderInteractiveOutput(b.session) {
		b.renderResponse(response)
		renderedSomething = true
	}
	if renderedSomething {
		b.writePromptIfIdle()
	}

	if event.Type != runtimechat.EventApprovalRequested && event.Type != runtimechat.EventQuestionAsked {
		return
	}
	switch event.Type {
	case runtimechat.EventApprovalRequested:
		requestID, _ := event.Payload["request_id"].(string)
		approval := b.approvalRequestForEvent(event)
		approvalContextLines := approvalRequestContextLines(event.Payload)
		// gateway：等待用户审批是一个持久的注意力状态（docs/gateway/
		// 08-notifications.md §3）。自动批准路径不进入等待，状态随后被清除。
		// setGatewayAttention 只改内存投影，必须同步推送 SESSION_UPDATE。
		setGatewayAttention(event.SessionID, gatewayAttentionApproval)
		syncChatGatewaySession(b.session)
		if grantKey := b.autoApprovalGrantKey(event.SessionID, approval); grantKey != "" && b.hasApprovalGrant(grantKey) {
			if err := b.resolveApproval(context.Background(), event.SessionID, requestID, true, "", ""); err != nil {
				b.setRunError(err)
			}
			setGatewayAttention(event.SessionID, "")
			syncChatGatewaySession(b.session)
			return
		}
		if b.session.NoInteractive && !b.preferInteractiveApprovals {
			b.setRunError(b.nonInteractiveApprovalError(approval))
			_ = b.resolveApproval(context.Background(), event.SessionID, requestID, false, "", "")
			setGatewayAttention(event.SessionID, "")
			syncChatGatewaySession(b.session)
			return
		}
		reason, _ := event.Payload["reason"].(string)
		b.maybeRenderPermissionModeHint(reason)
		if hint := b.approvalPromptHint(event.SessionID, approval); hint != "" {
			b.renderLocalApprovalSupplement(hint)
		}
		if b.externalInputCaptureOwnsInput() {
			// 外部输入捕获接管输入面：控制台没有读者，askApproval 会死等 stdin
			// 并把事件处理 worker 钉死（见 externalInputCaptureOwnsInput 注释）。
			// 审批已由 actor 状态投影到 Web 的 pending_approval，决议经
			// /web/api/input 回流，这里不阻塞、也不代替 Web 决策。
			//
			// 保留一条诊断行：这条静默 return 是 2026-10-13 卡死现场
			// (session_20261013175416_O9Ughlac) 唯一缺失的证据——审批已发布、
			// 面板却永不渲染，只有日志能区分"面板被跳过"与"事件被丢弃"。
			b.writeLateRuntimeDebugThrottled(event, fmt.Sprintf("[runtime-event] interactive prompt deferred to web input capture type=%q session_id=%q request_id=%q",
				event.Type, event.SessionID, requestID))
			// 交互路径的「Waiting for approval: <工具>」由 stage 明细产出；这条
			// 路径没有 stage 投影，直接补写同一份文案并同步一帧（attention 与
			// 明细同帧到达），让控制台卡片在 Web 接管的等待期间也显示具体工具。
			if projectGatewayPendingDetail(event.SessionID, gatewayAttentionApproval, approvalStageDetail(approval)) {
				syncChatGatewaySession(b.session)
			}
			return
		}
		defer b.session.InputQueue.watchPriorityRequest(event.Type, requestID)()
		if !b.approvalStillPending(event.SessionID, requestID) {
			// 双入口一致性：审批已被其它入口（如 web client）处理，无需在 console 询问。
			return
		}
		priorityTarget := b.setPriorityTranscriptTarget(event)
		answer, askErr := func() (chatApprovalAnswer, error) {
			endAction := beginChatTitleAction(b.session, "Approval Required")
			defer endAction()
			for {
				answer, err := b.askApproval(approval, approvalContextLines)
				if err == nil || !errors.Is(err, errChatInteractivePromptResolvedElsewhere) {
					return answer, err
				}
				// 哨兵：其它入口已解决某个审批。若当前审批仍 pending（陈旧信号），
				// 重试读取；否则静默跳过，不再询问。
				if !b.approvalStillPending(event.SessionID, requestID) {
					return chatApprovalAnswer{}, errChatInteractivePromptResolvedElsewhere
				}
			}
		}()
		b.clearPriorityTranscriptTarget(priorityTarget)
		if askErr != nil {
			if errors.Is(askErr, errChatInteractivePromptResolvedElsewhere) {
				// 已由其它入口解决：不渲染决议、不重复 resolve、不视为运行错误。
				return
			}
			b.setRunError(askErr)
			_ = b.resolveApproval(context.Background(), event.SessionID, requestID, false, "", "")
			return
		}
		b.renderApprovalDecision(approval, answer.Allowed)
		setGatewayAttention(event.SessionID, "")
		syncChatGatewaySession(b.session)
		if answer.Allowed && answer.Reuse {
			b.rememberApprovalGrant(b.autoApprovalGrantKey(event.SessionID, approval))
		}
		if err := b.resolveApproval(context.Background(), event.SessionID, requestID, answer.Allowed, answer.Feedback, answer.RememberScope); err != nil {
			b.setRunError(err)
		}
	case runtimechat.EventQuestionAsked:
		questionID, _ := event.Payload["question_id"].(string)
		prompt, _ := event.Payload["prompt"].(string)
		required, _ := event.Payload["required"].(bool)
		suggestions := interfaceSliceToStrings(event.Payload["suggestions"])
		// gateway：等待用户回答同样是持久注意力状态；headless/接管路径立即恢复。
		setGatewayAttention(event.SessionID, gatewayAttentionQuestion)
		syncChatGatewaySession(b.session)
		if b.session.NoInteractive {
			// Headless hosts with a question panel (ACP session/request_question)
			// answer the prompt through the client instead of failing the turn.
			answer, panelAnswered := b.answerQuestionHeadless(prompt, suggestions, required)
			// 2026-10-17 真机：空串不是回答。面板对必答问题返回空回答（例如
			// 被关闭）也不算作答；必答问题失败关闭，绝不伪造空答案放行。
			emptyByPanel := panelAnswered && required && strings.TrimSpace(answer) == ""
			if panelAnswered && !emptyByPanel {
				_ = b.resolveQuestion(context.Background(), event.SessionID, questionID, answer)
				setGatewayAttention(event.SessionID, "")
				syncChatGatewaySession(b.session)
				return
			}
			// 必答问题不得以空答案伪造通过 —— 空串表示“无人回答”（非交互
			// 模式没有回答入口，或客户端面板被关闭后返回空回答）。失败关闭：
			// 让挂起的工具调用以错误结束（turn 以错误收尾），而不是把
			// {"answer":""} 交给模型续跑；非必答问题保留旧的空答案（跳过）语义。
			if required {
				cause := b.nonInteractiveQuestionError(prompt)
				if emptyByPanel {
					cause = fmt.Errorf("必答问题未作答：客户端回答面板返回空回答 question=%s prompt=%s",
						questionID, truncateChatRuntimeText(prompt, 160))
				}
				b.setRunError(cause)
				b.failQuestionRun(event.SessionID, questionID, cause)
			} else if err := b.resolveQuestion(context.Background(), event.SessionID, questionID, ""); err != nil {
				b.setRunError(err)
			}
			setGatewayAttention(event.SessionID, "")
			syncChatGatewaySession(b.session)
			return
		}
		if b.externalInputCaptureOwnsInput() {
			// 外部输入捕获接管输入面：控制台没有读者，askQuestion 会死等 stdin
			// 并把事件处理 worker 钉死（见 externalInputCaptureOwnsInput 注释）。
			// 提问已由 actor 状态投影到 Web 的 pending_question，回答经
			// /web/api/input 回流，这里不阻塞、也不代替 Web 作答。
			// 与审批路径同口径：补写「Waiting for answer: <问题首行>」明细。
			if projectGatewayPendingDetail(event.SessionID, gatewayAttentionQuestion, prompt) {
				syncChatGatewaySession(b.session)
			}
			return
		}
		defer b.session.InputQueue.watchPriorityRequest(event.Type, questionID)()
		if !b.questionStillPending(event.SessionID, questionID) {
			// 双入口一致性：问题已被其它入口（如 web client）回答，无需在 console 询问。
			return
		}
		priorityTarget := b.setPriorityTranscriptTarget(event)
		answer, askErr := func() (string, error) {
			endAction := beginChatTitleAction(b.session, "Input Required")
			defer endAction()
			for {
				answer, err := b.askQuestion(prompt, suggestions, required)
				if err == nil || !errors.Is(err, errChatInteractivePromptResolvedElsewhere) {
					return answer, err
				}
				// 哨兵：其它入口已回答某个问题。若当前问题仍 pending（陈旧信号），
				// 重试读取；否则静默跳过。
				if !b.questionStillPending(event.SessionID, questionID) {
					return "", errChatInteractivePromptResolvedElsewhere
				}
			}
		}()
		b.clearPriorityTranscriptTarget(priorityTarget)
		if askErr != nil {
			if errors.Is(askErr, errChatInteractivePromptResolvedElsewhere) {
				// 已由其它入口回答：不再 resolve（避免重复/覆盖回答）。
				return
			}
			// 2026-10-17 真机：必答问题在控制台读取器快速失败时，旧实现用空串
			// resolve 冒充回答（question_asked 后 75ms 即 question_answered，
			// 用户从未作答，agent 却带着 answer="" 继续）。空串不是回答：
			// 保持挂起，等待真实入口（Web pending_question / IM `/answer`）。
			if required {
				writeSessionDebugInfo(b.session, fmt.Sprintf(
					"[question] console ask failed; required question %s stays pending: %v", questionID, askErr), false)
				b.renderLocalApprovalSupplement(fmt.Sprintf(
					"[question] 控制台提问失败，问题 %s 保持挂起：可在此重新作答，或从 Web / IM 回复 `/answer %s <文本>`",
					questionID, questionID))
				return
			}
			b.setRunError(askErr)
			if err := b.resolveQuestion(context.Background(), event.SessionID, questionID, ""); err != nil {
				b.setRunError(err)
			}
			return
		}
		if err := b.resolveQuestion(context.Background(), event.SessionID, questionID, answer); err != nil {
			b.setRunError(err)
		}
	}
}

func (b *chatRuntimeEventBridge) observePrimaryRunTurn(event runtimeevents.Event) {
	if b == nil || event.Type != runtimechat.EventSessionStart || !b.isPrimarySessionEvent(event) {
		return
	}
	turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
	if turnID == "" {
		return
	}
	// 所有权移交的调试行必须在锁外写（writeSessionDebugInfo 会做 IO，桥内其他
	// 路径同样只在锁外写）：注册顺序保证先 Unlock 再写。
	var ownershipNotice string
	b.renderMu.Lock()
	defer func() {
		if ownershipNotice != "" {
			writeSessionDebugInfo(b.session, ownershipNotice, false)
		}
	}()
	defer b.renderMu.Unlock()
	if !b.runActive {
		// run 不在跑：保持 ambient 语义（由 updateComposerAgentStageForAmbientPrimaryRunEvent
		// 只投状态、不接管转录）。真正需要接管的轮走 Handle → maybeAdoptPrimaryRunTurn
		// 的收养路径（含 wake/resume 复用挂起 turn_id、EndRun 遗留陈旧收养的情形）。
		return
	}
	if b.activeTurnID == "" {
		b.unretireTurnLocked(turnID)
		b.activeTurnID = turnID
		return
	}
	if b.activeTurnID == turnID {
		// 活动 run 的轮不可能同时是退役轮（EndRun 会先清 runActive）：撤销陈旧退役。
		b.unretireTurnLocked(turnID)
		return
	}
	// 2026-09-30 现场（session_20260929175325_cxHK8mPD，宿主重启后永久静默）：
	// 陈旧 run 上下文会霸占 activeTurnID —— 宿主重启 / auto-continuation 之后，
	// 上一轮（或一次从未闭合的 run）的 turn id 留在桥上，新轮的 session_start、
	// assistant_message、session_end 全被 ownership 守卫丢弃（debug.log 满屏
	// render suppressed reason="event turn does not match active run"）。因为新轮的
	// session_end 同样被丢，陈旧上下文永不闭合：模型明明在跑并产出回答，页面却
	// 从此全程无反应，用户只能读成「回答没有提交到服务器」。
	// session_start 是 actor 侧的权威「新一轮开始」信号（同一会话同一时刻只有
	// 一轮在跑），因此把所有权移交给新轮、旧轮退役；残余的旧轮事件本就该被挡下。
	previous := b.activeTurnID
	b.retireTurnLocked(previous)
	b.unretireTurnLocked(turnID)
	b.activeTurnID = turnID
	if b.adoptedTurnID == previous {
		// 旧的所有者是被收养的 run（sidecar/wake 启动）：收养关系随所有权一起
		// 移交给新轮，保证 adopted run 仍由该轮的 session_end 关闭。
		b.adoptedTurnID = turnID
		b.adoptedRunEpoch = b.runEpoch
	}
	ownershipNotice = fmt.Sprintf("[runtime-event] primary turn ownership transferred reason=%q previous_turn_id=%q turn_id=%q run_active=%t run_epoch=%d",
		"new session_start supersedes stale active run", previous, turnID, b.runActive, b.runEpoch)
}

// adoptPrimaryRunTurnLocked 为一个主会话轮打开（收养）run 上下文：撤销陈旧退役、
// 作废陈旧收养记录，然后以该轮开启新 run epoch。调用方必须已持有 renderMu。
//
// 与 BeginRun 的区别：这是「事件流自身驱动」的收养路径，用于 sidecar / wake /
// auto-continuation 提交的轮（没有 CLI BeginRun），run 由该轮的 session_end 关闭。
func (b *chatRuntimeEventBridge) adoptPrimaryRunTurnLocked(turnID string, kind chatRunKind) uint64 {
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		return 0
	}
	b.unretireTurnLocked(turnID)
	b.adoptedTurnID = ""
	b.adoptedRunEpoch = 0
	b.lastClosedTurnID = ""
	b.runStarted = true
	b.runActive = true
	b.runEpoch++
	// Event-adopted runs do not own the explicit wake submitter's completion
	// token. Never inherit a prior internal run's finalization evidence.
	b.runKind = kind
	b.internalRunFinalizedTurnID = ""
	b.internalRunStatusSeq = 0
	b.setRunState(chatRunStateRunning)
	b.activeTurnID = turnID
	b.adoptedTurnID = turnID
	b.adoptedRunEpoch = b.runEpoch
	return b.runEpoch
}

func (b *chatRuntimeEventBridge) initializeAdoptedRunInteraction(kind chatRunKind, epoch uint64) {
	if b == nil || kind != chatRunKindInternal || b.session == nil || b.session.Interaction == nil {
		return
	}
	seq := b.session.Interaction.ResetRunStateKind(kind)
	b.renderMu.Lock()
	if b.runEpoch == epoch && b.runKind == kind && b.runActive {
		b.internalRunStatusSeq = seq
	}
	b.renderMu.Unlock()
	b.session.Interaction.SetAgentStage(chatAgentStagePlanning)
}

// unretireTurnLocked 撤销一个轮的退役标记。wake/resume 恢复 episode 复用挂起轮的
// turn_id，而 retiredTurnIDs 分支在 shouldSuppressMismatchedPrimaryTurnEvent 里先于
// activeTurnID 比对执行：不撤销就会把整段恢复输出（LLM 续写、工具行、
// assistant_message、session_end）全部丢弃（2026-09-30 现场同源）。
func (b *chatRuntimeEventBridge) unretireTurnLocked(turnID string) {
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		return
	}
	if _, retired := b.retiredTurnIDs[turnID]; !retired {
		return
	}
	delete(b.retiredTurnIDs, turnID)
	for i, id := range b.retiredTurnOrder {
		if id == turnID {
			b.retiredTurnOrder = append(b.retiredTurnOrder[:i:i], b.retiredTurnOrder[i+1:]...)
			break
		}
	}
}

// maybeAdoptPrimaryRunTurn establishes a run-epoch context for a primary
// turn that the submitting side (runtime-server sidecar / background
// auto-recovery, e.g. supervision wake or post-interrupt auto-continuation)
// started without a CLI BeginRun. Without adoption, runActive stays false
// and shouldSuppressMismatchedPrimaryTurnEvent rejects every event of the
// turn (silent UI during the whole auto-recovered execution). The bridge
// treats the event stream itself as the lifecycle source: session_start
// opens the adopted run, session_end closes it.
//
// Idempotent: while a submitter-owned run is active (executor or wake
// BeginRun), or when an adopted run is already open, this is a no-op.
func (b *chatRuntimeEventBridge) maybeAdoptPrimaryRunTurn(event runtimeevents.Event) {
	if b == nil || event.Type != runtimechat.EventSessionStart || !b.isPrimarySessionEvent(event) {
		return
	}
	turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
	if turnID == "" {
		return
	}
	mailboxResume := payloadBoolValue(event.Payload, "mailbox_resume")
	b.renderMu.Lock()
	if !mailboxResume || b.logicalTurnClockID != turnID {
		b.logicalTurnClockID = turnID
		b.logicalTurnStartedAt = event.Timestamp
		if b.logicalTurnStartedAt.IsZero() {
			b.logicalTurnStartedAt = time.Now()
		}
	}
	if b.runActive {
		// The parked foreground executor may not have called its deferred
		// EndRun yet. session_start(mailbox_resume) is the authoritative new
		// episode edge, so reopen the run context now instead of waiting for
		// an EndRun that would otherwise kill the entire resumed stream.
		if !mailboxResume || (b.runKind == chatRunKindInternal && b.activeTurnID == turnID) {
			b.renderMu.Unlock()
			return
		}
		if active := strings.TrimSpace(b.activeTurnID); active != "" {
			b.retireTurnLocked(active)
		}
	}
	// run 不在跑 ⇒ 任何遗留的收养记录/退役标记都属于上一个 episode（EndRun 只退役
	// turn、不清 adoptedTurnID；wake/resume 又复用同一 turn_id）：统一按新 episode
	// 重开 run，否则该会话将永久静默（2026-09-30 现场同一条规则）。
	kind := chatRunKindForeground
	if mailboxResume {
		kind = chatRunKindInternal
	}
	epoch := b.adoptPrimaryRunTurnLocked(turnID, kind)
	b.internalRunStartedAt = b.logicalTurnStartedAt
	b.internalRunElapsed = 0
	b.renderMu.Unlock()
	b.initializeAdoptedRunInteraction(kind, epoch)
}

// expectResumedTurnAfterAnswer 标记「提问回答即将继续的那个轮」。
//
// 背景（真实会话 session_20260924161011_sSHP4F7o，2026-09-24 16:34:32）：
// 提问弹出后该轮会被事件 drain 超时终结（EndRun 把 turn 记入
// retiredTurnIDs 并清掉 runActive）。此后运行时仍会继续被挂起的工具调用：
// 日志里 tool.completed / question_answered / llm.request.started /
// assistant_message / session_end 全部带着同一个已退役 turn id，被
// shouldSuppressMismatchedPrimaryTurnEvent 整段丢弃 —— 模型真的续跑了，
// 页面与终端却毫无反应，用户的结论只能是「回答没有提交到服务器」。
//
// 这里只记录待恢复轮；真正的复活发生在该轮第一条事件到达时
// （maybeAdoptResumedPrimaryTurn），因此与 EndRun 的先后顺序无关。
func (b *chatRuntimeEventBridge) expectResumedTurnAfterAnswer(questionID string) {
	if b == nil {
		return
	}
	b.renderMu.Lock()
	turnID := strings.TrimSpace(b.activeTurnID)
	if turnID == "" && len(b.retiredTurnOrder) > 0 {
		turnID = strings.TrimSpace(b.retiredTurnOrder[len(b.retiredTurnOrder)-1])
	}
	b.resumeTurnID = turnID
	b.renderMu.Unlock()
	if turnID == "" {
		return
	}
	writeSessionDebugInfo(
		b.session,
		fmt.Sprintf("[runtime-event] question answer resumes turn question_id=%q turn_id=%q run_active=%t",
			questionID, turnID, b.isRunActive()),
		false,
	)
}

// maybeAdoptResumedPrimaryTurn 为 expectResumedTurnAfterAnswer 标记的轮重新
// 打开 run epoch：与 maybeAdoptPrimaryRunTurn 的 adopted-run 机制一致，run 由
// 事件流自身驱动（这里以该轮的首条事件开，以该轮的 session_end 关）。
//
// 幂等：run 仍活着（前台 executor 尚未 EndRun）、已有 adopted run，或事件不
// 属于被标记的轮时均为 no-op。
func (b *chatRuntimeEventBridge) maybeAdoptResumedPrimaryTurn(event runtimeevents.Event) {
	if b == nil || !b.isPrimarySessionEvent(event) {
		return
	}
	turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
	if turnID == "" {
		return
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	if b.runActive || b.adoptedTurnID != "" || b.resumeTurnID == "" || turnID != b.resumeTurnID {
		return
	}
	// 该轮先前已被 EndRun 退役，复活它必须同时撤销退役标记，否则
	// shouldSuppressMismatchedPrimaryTurnEvent 的 retiredTurnIDs 分支仍会丢弃。
	delete(b.retiredTurnIDs, turnID)
	for i, id := range b.retiredTurnOrder {
		if id == turnID {
			b.retiredTurnOrder = append(b.retiredTurnOrder[:i:i], b.retiredTurnOrder[i+1:]...)
			break
		}
	}
	b.adoptPrimaryRunTurnLocked(turnID, chatRunKindForeground)
	b.resumeTurnID = ""
}

func (b *chatRuntimeEventBridge) observeInternalRunFinalization(event runtimeevents.Event) {
	if b == nil ||
		event.Type != runtimechat.EventSessionEnd ||
		!b.isPrimarySessionEvent(event) ||
		!payloadBoolValue(event.Payload, "success") ||
		!strings.EqualFold(strings.TrimSpace(payloadStringValue(event.Payload["turn_phase"])), "finalized") {
		return
	}
	turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
	if turnID == "" {
		return
	}
	b.renderMu.Lock()
	if b.runKind != chatRunKindInternal {
		b.renderMu.Unlock()
		return
	}
	if b.runActive {
		if b.activeTurnID != turnID {
			b.renderMu.Unlock()
			return
		}
	} else if b.lastClosedTurnID != turnID {
		// EndRun may have closed the epoch while a terminal event was still in
		// the ordered queue. Accept only the matching closing tail.
		b.renderMu.Unlock()
		return
	}
	b.internalRunFinalizedTurnID = turnID
	closed := !b.runActive
	seq, elapsed := b.internalRunStatusSeq, b.internalRunElapsed
	b.renderMu.Unlock()
	if closed && b.RunError() == nil && !b.session.IsInterrupted() && b.session.Interaction != nil {
		b.session.Interaction.FinishInternalRun(seq, elapsed, chatAgentStageIdle, true)
	}
}

// shouldEndAdoptedRun reports whether event is the session_end of the
// currently auto-adopted primary run.
func (b *chatRuntimeEventBridge) shouldEndAdoptedRun(event runtimeevents.Event) bool {
	if b == nil || event.Type != runtimechat.EventSessionEnd || !b.isPrimarySessionEvent(event) {
		return false
	}
	// A parked run also publishes session_end with turn_phase=waiting. It must
	// not close a resume episode that shares the same logical turn id (the
	// foreground EndRun and the parked terminal event can arrive in either
	// order around the resume session_start). Explicit non-terminal phases (or
	// final=false) never close an adopted run; phase-less legacy events remain
	// compatible.
	phase := strings.ToLower(strings.TrimSpace(payloadStringValue(event.Payload["turn_phase"])))
	if phase != "" && phase != "finalized" && phase != "canceled" {
		return false
	}
	if _, hasFinal := event.Payload["final"]; hasFinal && !payloadBoolValue(event.Payload, "final") {
		return false
	}
	turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
	if turnID == "" {
		return false
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	return b.adoptedTurnID != "" && turnID == b.adoptedTurnID
}

// endAdoptedRun closes the auto-adopted run after its session_end event has
// been fully handled. If a CLI submission (executor/wake BeginRun) advanced
// the epoch in the meantime, only the adopted marker is cleared and the
// active run keeps its submitter-owned lifecycle.
func (b *chatRuntimeEventBridge) endAdoptedRun(event runtimeevents.Event) {
	b.renderMu.Lock()
	if b.adoptedTurnID == "" {
		b.renderMu.Unlock()
		return
	}
	turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
	if turnID != b.adoptedTurnID {
		b.renderMu.Unlock()
		return
	}
	runKind := b.runKind
	statusSeq := b.internalRunStatusSeq
	finalizedTurnID := b.internalRunFinalizedTurnID
	startedAt := b.internalRunStartedAt
	elapsed := b.internalRunElapsed
	closed := false
	if b.runEpoch == b.adoptedRunEpoch && b.activeTurnID == turnID {
		b.activeTurnID = ""
		b.retireTurnLocked(turnID)
		b.runActive = false
		b.markRunClosed()
		closed = true
	}
	b.adoptedTurnID = ""
	b.adoptedRunEpoch = 0
	b.renderMu.Unlock()
	if !closed || b.session == nil || b.session.Interaction == nil {
		return
	}
	// 收养轮（connector/sidecar 直接 SubmitPrompt，没有 CLI 的 BeginRun /
	// CompleteWaiting）关闭后必须显式把 UI 置回 idle：否则 Planning 阶段与
	// 运行时钟（dynamicStatusStarted）残留，状态行变成永不推进的
	// "幽灵 Analyzing"（2026-10-15 真机：IM 回合已 agent.turn.finished，
	// 状态栏仍显示 Analyzing (1m 45s • ctrl+c to stop)）。与 ambient 路径
	// （updateComposerAgentStageForAmbientPrimaryRunEvent）同款收口。
	// 必须在 renderMu 之外调用 coordinator：SetAgentStage 取 c.mu，而
	// coordinator 侧存在持 c.mu 回调桥的路径，持 renderMu 调回会倒挂锁序。
	if runKind == chatRunKindInternal {
		finishedAt := event.Timestamp
		if finishedAt.IsZero() {
			finishedAt = time.Now()
		}
		if finalizedTurnID == turnID && !startedAt.IsZero() && !finishedAt.Before(startedAt) {
			elapsed = finishedAt.Sub(startedAt)
		}
		finalized := payloadBoolValue(event.Payload, "success") &&
			strings.EqualFold(strings.TrimSpace(payloadStringValue(event.Payload["turn_phase"])), "finalized") &&
			finalizedTurnID == turnID
		if b.RunError() == nil && !b.session.IsInterrupted() {
			b.session.Interaction.finishInternalRunAt(statusSeq, elapsed, chatAgentStageIdle, finalized, finishedAt)
		}
		return
	}
	b.session.Interaction.ClearRuntimeToolAgentStages()
	if interactiveSessionActorReady(b.session) {
		b.session.Interaction.SetAgentStage(chatAgentStageIdle)
	}
}

func (b *chatRuntimeEventBridge) shouldSuppressMismatchedPrimaryTurnEvent(event runtimeevents.Event) bool {
	if b == nil || !b.isPrimarySessionEvent(event) {
		return false
	}
	// Team/task/mailbox events have their own durable team/task/message
	// identities and may legitimately arrive after the initiating chat turn.
	if isTeamLifecycleRuntimeEvent(event.Type) || event.Type == runtimechat.EventMailboxReceived || isCriticalSubagentLifecycleEvent(event.Type) {
		return false
	}
	// 配额驱逐（agent.reclaimed）是会话级产品事件，身份是
	// (root_session_id, 已关闭的 agent_paths) 而不是某一轮对话：周期对账 sweep 与
	// spawn 闸门都在后台 goroutine 里发布它，payload 里没有 turn_id（真实运行日志
	// trace_id="" / 无 turn_id 字段）。若按"无身份的事件不能证明归属"处理，运行期
	// 发布的驱逐事件会被整批丢掉——2026-09-13 real-test 日志里 6/6 条都是
	// reason="event turn does not match active run"，人读中文行（renderChatRuntimeTimeline
	// Event 的 agent.reclaimed 分支）因此从未真正渲染过。
	if event.Type == agentcontrol.EventAgentReclaimed {
		return false
	}
	// LSP 观测事件与会话绑定、与轮次无关（池在工具执行期发布，载荷无 turn_id）：
	// 若按"无身份不能证明归属"整批丢弃，运行期基线（§4.3）永远为空——与
	// agent.reclaimed 同一失败模式（见上一条注释的真实日志证据）。它们已在
	// isChatRenderDataPlaneSuppressedEvent 中声明为「只进事件日志」，因此不会
	// 污染 Scene/消息流。
	if isLSPObservationBusEvent(event.Type) {
		return false
	}
	// Blocking interactive events (approval, question) must reach the user
	// because the actor is synchronously waiting for a decision. The
	// turn-ownership guard below is a data-plane optimisation for non-blocking
	// rendering; dropping these events would leave the run stuck until timeout
	// while only out-of-band consumers (e.g. the micro web client) can answer.
	// Composer stage updates have already happened above, so without this
	// exemption the console would show "Running ask_user_question ..." but
	// never surface the question prompt itself.
	if event.Type == runtimechat.EventApprovalRequested || event.Type == runtimechat.EventQuestionAsked {
		return false
	}
	turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	// Once the actor has identified the current run, an identityless primary
	// event cannot prove ownership. Keep it in runtime logs, but never let it
	// mutate that run's viewport or transcript. Outside an identified run,
	// retain compatibility with legacy status events and persisted fixtures.
	if turnID == "" {
		return b.runActive && b.activeTurnID != ""
	}
	if !b.runActive {
		// 刚关闭 run 的收尾尾巴（终稿/session_end）仍须放行，否则模型的
		// 最后一段输出永远进不了渲染管线（2026-10-04 现场）。
		return !b.isClosingTailEventLocked(event.Type, turnID)
	}
	if _, retired := b.retiredTurnIDs[turnID]; retired {
		return true
	}
	return b.activeTurnID == "" || b.activeTurnID != turnID
}

func (b *chatRuntimeEventBridge) updateComposerAgentStageForRuntimeEvent(event runtimeevents.Event) {
	if b == nil || b.session == nil || b.session.Interaction == nil || !b.isRunActive() || !b.isPrimarySessionEvent(event) {
		return
	}
	switch event.Type {
	case runtimechat.EventLLMRequestStarted, "llm.request.started":
		b.session.Interaction.SetAgentStage(chatAgentStagePlanning)
	case runtimechat.EventToolStarted, "tool.requested":
		if !runtimeEventHasToolCallIdentity(event) {
			return
		}
		b.session.Interaction.SetToolAgentStage(
			payloadStringValue(event.Payload["tool_call_id"]),
			runtimeEventToolName(event),
		)
	case "tool.progress":
		if !runtimeEventHasToolCallIdentity(event) {
			return
		}
		// Light stage detail only — progress is high-frequency and must not
		// hard-block the composer the way late tool start/finish does.
		if detail := chatToolProgressStageDetail(event); detail != "" {
			b.session.Interaction.SetToolAgentStage(payloadStringValue(event.Payload["tool_call_id"]), detail)
		}
	case runtimechat.EventToolFinished, "tool.completed", "tool.failed", "tool.cancelled", "tool.canceled":
		if !runtimeEventHasToolCallIdentity(event) {
			return
		}
		b.session.Interaction.FinishToolAgentStage(
			payloadStringValue(event.Payload["tool_call_id"]),
			runtimeEventToolName(event),
		)
	case runtimechat.EventSessionEnd, runtimechat.EventSessionInterrupted:
		b.session.Interaction.ClearRuntimeToolAgentStages()
	}
}

func (b *chatRuntimeEventBridge) updateComposerAgentStageForAmbientPrimaryRunEvent(event runtimeevents.Event) {
	if b == nil || b.session == nil || b.session.Interaction == nil ||
		b.isRunActive() || !b.isPrimarySessionEvent(event) {
		return
	}
	// Supervision auto-wake turns run directly through ActorRegistry rather
	// than the foreground executor, so they have no BeginRun/EndRun pair. This
	// status-only projection intentionally runs before the turn-ownership
	// renderer fence: ambient turn events remain suppressed from the foreground
	// transcript but must still prevent an already-painted Ready state.
	switch event.Type {
	case runtimechat.EventSessionStart:
		b.session.Interaction.SetAgentStage(chatAgentStagePlanning)
	case runtimechat.EventSessionEnd, runtimechat.EventSessionInterrupted:
		b.session.Interaction.ClearRuntimeToolAgentStages()
		if interactiveSessionActorReady(b.session) {
			b.session.Interaction.SetAgentStage(chatAgentStageIdle)
		}
	}
}

func (b *chatRuntimeEventBridge) updateChatTitleForRuntimeEvent(event runtimeevents.Event) {
	if b == nil || b.session == nil || b.session.TitleNotifier == nil {
		return
	}
	switch event.Type {
	case runtimechat.EventSessionStart:
		if b.isPrimarySessionEvent(event) {
			b.session.TitleNotifier.setMailboxWaiting("", false)
		}
	case "parent.turn.waiting":
		turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
		if turnID != "" && b.isPrimarySessionEvent(event) {
			b.session.TitleNotifier.setMailboxWaiting(turnID, true)
		}
	case runtimechat.EventToolStarted, "tool.requested":
		if !runtimeEventHasToolCallIdentity(event) {
			return
		}
		key := runtimeToolCallTimelineKey(event, runtimeToolTimelinePayload(event))
		b.session.TitleNotifier.SetToolRunning(key, true)
	case runtimechat.EventToolFinished, "tool.completed", "tool.failed", "tool.cancelled", "tool.canceled":
		if !runtimeEventHasToolCallIdentity(event) {
			return
		}
		key := runtimeToolCallTimelineKey(event, runtimeToolTimelinePayload(event))
		b.session.TitleNotifier.SetToolRunning(key, false)
	case runtimechat.EventSessionEnd:
		sessionID := firstNonEmptyChatValue(strings.TrimSpace(event.SessionID), payloadStringValue(event.Payload["session_id"]))
		primary := b.isPrimarySessionEvent(event)
		if primary {
			turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
			phase := runtimechat.ParentTurnPhase(payloadStringValue(event.Payload["turn_phase"]))
			if turnID != "" && phase != "" {
				b.session.TitleNotifier.setMailboxWaiting(turnID, phase == runtimechat.ParentTurnPhaseWaiting)
			}
		}
		if sessionID == "" || primary {
			b.session.TitleNotifier.ClearTools()
		} else {
			b.session.TitleNotifier.ClearToolsForSession(sessionID)
		}
	}
}

func (b *chatRuntimeEventBridge) shouldSuppressLatePrimaryRunEvent(event runtimeevents.Event) bool {
	if b == nil || b.session == nil || !b.runStarted || b.isRunActive() || !b.isPrimarySessionEvent(event) {
		return false
	}
	switch event.Type {
	case runtimechat.EventLLMRequestStarted, "llm.request.started":
		return true
	case runtimechat.EventLLMRequestFinished, "llm.request.finished":
		return true
	case "llm.retry":
		// Retry is foreground process state, not durable history. An
		// identity-less transport callback can arrive after EndRun; allowing it
		// through would restart the activity clock and replace the completed
		// status with a retry that no longer owns a live run.
		return true
	case runtimeevents.EventAssistantStreamReset:
		// A late reset belongs to a retry that can no longer own the closed run;
		// drop it rather than wiping a rendered final/failed cell.
		return true
	case runtimechat.EventAssistantReasoning, "assistant.reasoning":
		return true
	case runtimechat.EventAssistantDelta:
		return true
	case runtimechat.EventAssistantMessage:
		// The final message of the run that EndRun just closed is not late
		// noise: it may be published by the runtime right after the executor
		// returned. Accept it so the answer still finalizes; foreign-turn
		// finals stay dropped.
		return !b.isClosingTailEvent(event)
	case runtimechat.EventApprovalRequested:
		return true
	case runtimechat.EventQuestionAsked:
		return true
	case runtimechat.EventToolStarted, "tool.requested":
		return true
	case runtimechat.EventToolFinished, "tool.completed":
		return true
	case "tool.progress":
		// Live-only mid-tool updates: drop after the primary run settles so the
		// timeline is not spammed by late progress from finishing tools.
		return true
	default:
		return false
	}
}

// closingTailEventType 限定 EndRun 之后仍允许渲染的终态事件集合：只放行
// 会话收尾本身（终稿、session_end/interrupted）。工具行、推理与增量等
// 中途事件依然被挡下，避免陈旧输出污染已关闭的视口。
func closingTailEventType(eventType string) bool {
	switch eventType {
	case runtimechat.EventAssistantMessage, runtimechat.EventSessionEnd, runtimechat.EventSessionInterrupted,
		// A final or parked logical turn can arrive after EndRun, before
		// session_end. Only the wait event carries the blocking job details.
		"parent.turn.finalized", "parent.turn.waiting":
		return true
	default:
		return false
	}
}

// isClosingTailEventLocked 报告事件是否属于「刚被 EndRun 关闭的 run 的收尾
// 尾巴」。调用方必须已持有 renderMu：判据是 run 已关闭且没有新 run 接管、
// 事件身份等于 lastClosedTurnID、事件类型属于终态收尾集合。
func (b *chatRuntimeEventBridge) isClosingTailEventLocked(eventType, turnID string) bool {
	if b == nil || b.runActive || b.lastClosedTurnID == "" {
		return false
	}
	return closingTailEventType(eventType) && strings.TrimSpace(turnID) == b.lastClosedTurnID
}

// isClosingTailEvent 是加锁版本，供不持有 renderMu 的守卫使用。
func (b *chatRuntimeEventBridge) isClosingTailEvent(event runtimeevents.Event) bool {
	if b == nil || event.Payload == nil {
		return false
	}
	turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	return b.isClosingTailEventLocked(event.Type, turnID)
}

// shouldEndClosingTail 报告事件是否是收尾窗口的闭合边（session_end /
// session_interrupted）：处理完该事件后窗口关闭，同轮再来的事件重新被守卫
// 丢弃，避免收尾事件被重复消费。
func (b *chatRuntimeEventBridge) shouldEndClosingTail(event runtimeevents.Event) bool {
	if b == nil || !closingTailEventType(event.Type) {
		return false
	}
	switch event.Type {
	case runtimechat.EventSessionEnd, runtimechat.EventSessionInterrupted:
	default:
		return false
	}
	return b.isClosingTailEvent(event)
}

// clearClosingTail 在收尾边被完整处理之后关闭窗口（handleEvent defer 调用）。
func (b *chatRuntimeEventBridge) clearClosingTail(event runtimeevents.Event) {
	if b == nil || event.Payload == nil {
		return
	}
	turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	if b.lastClosedTurnID == turnID {
		b.lastClosedTurnID = ""
	}
}

func (b *chatRuntimeEventBridge) applyLLMRequestStatus(event runtimeevents.Event) {
	// Provider usage accounting is session-scoped ("last confirmed context"),
	// not run-scoped: a late or mismatched-turn usage report must still land so
	// the context display and any downstream consumer track real prompt sizes
	// (2026-10-11 incident). Turn ownership still guards all render paths.
	if b == nil || b.session == nil || !b.isPrimarySessionEvent(event) {
		return
	}
	if _, versioned := event.Payload["window_id"]; versioned {
		progress := chatRequestProgress(b.session)
		window := firstPositivePayloadInt(event.Payload, "window_id")
		if window < progress.WindowID || (window == progress.WindowID &&
			firstPositivePayloadInt(event.Payload, "window_revision") < progress.Revision) {
			return // a late usage report cannot restore a pre-compact anchor
		}
	}
	switch event.Type {
	case "context.window.updated":
		applyChatRequestProgress(b.session, event)
	case runtimechat.EventLLMRequestStarted, "llm.request.started":
		applyChatRequestProgress(b.session, event)
		if messageCount := firstPositivePayloadInt(event.Payload, "message_count"); messageCount > 0 {
			applyChatStatusMessageCount(b.session, messageCount, true)
		}
		promptTokens := firstPositivePayloadInt(event.Payload, "context_prompt_tokens", "total_tokens")
		windowTokens := firstPositivePayloadInt(event.Payload, "context_window_tokens", "max_context_tokens", "model_capability_max_context_tokens", "provider_context_limit")
		applyChatTurnContextTokens(b.session, promptTokens, windowTokens, true)
	case runtimechat.EventLLMRequestFinished, "llm.request.finished":
		applyChatRequestProgress(b.session, event)
		windowTokens := firstPositivePayloadInt(event.Payload, "context_window_tokens", "max_context_tokens", "model_capability_max_context_tokens", "provider_context_limit")
		applyChatTurnContextTokens(b.session, 0, windowTokens, true)
		cacheReadTokens := firstPositivePayloadInt(event.Payload, "usage_cache_read_tokens", "usage_cached_tokens", "cached_tokens", "cache_read_input_tokens")
		cacheCreationTokens := firstPositivePayloadInt(event.Payload, "usage_cache_creation_tokens", "cache_creation_input_tokens")
		usage := &runtimetypes.TokenUsage{
			PromptTokens:        firstPositivePayloadInt(event.Payload, "usage_prompt_tokens", "prompt_tokens", "input_tokens"),
			CompletionTokens:    firstPositivePayloadInt(event.Payload, "usage_completion_tokens", "completion_tokens", "output_tokens"),
			TotalTokens:         firstPositivePayloadInt(event.Payload, "usage_total_tokens"),
			CachedTokens:        cacheReadTokens,
			CacheReadTokens:     cacheReadTokens,
			CacheCreationTokens: cacheCreationTokens,
			CacheReadReported:   payloadBoolValue(event.Payload, "usage_cache_read_reported") || cacheReadTokens > 0,
			ReasoningTokens:     firstPositivePayloadInt(event.Payload, "usage_reasoning_tokens", "reasoning_tokens", "thinking_tokens"),
			InputTotalTokens:    firstPositivePayloadInt(event.Payload, "usage_input_total_tokens"),
			UncachedInputTokens: firstPositivePayloadInt(event.Payload, "usage_uncached_input_tokens"),
		}
		if applied := applyChatContextTokensFromUsage(b.session, usage, windowTokens, true); applied <= 0 {
			if estimateTokens := firstPositivePayloadInt(event.Payload, "context_prompt_tokens", "total_tokens"); estimateTokens > 0 {
				applyChatContextTokens(b.session, estimateTokens, windowTokens, true)
			}
		}
		// 2026-10-12 现场复现（长回合状态栏冻结）：CLI 侧 runtime session 副本的
		// 锚点只在 resume/compact 时刷新，tier-1 读到冻结旧值并遮蔽上面按事件写入
		// 的 ContextTokenCount；把本次 provider 确认的输入总量（与 loop 锚点同口径）
		// 写回 CLI 副本双键，请求结束后状态栏即可即时更新，无需 resume。
		if isChatProviderReportedUsageSource(payloadStringValue(event.Payload["usage_source"])) {
			if inputTotal := usage.InputTotal(); inputTotal > 0 {
				updateChatRuntimeSessionContextAnchor(b.session, inputTotal)
			}
		}
	default:
		return
	}
}

// renderCompactUserEcho projects an already committed batch. Like other
// ephemeral UI content it never enters the submission journal or transcript.
// Only synchronous shared chat without a durable session can lack a window ID.
func (b *chatRuntimeEventBridge) renderCompactUserEcho(sessionID string, window int, messages []string) {
	if b == nil || b.renderEncoder == nil || len(messages) == 0 || !shouldRenderInteractiveOutput(b.session) {
		return
	}
	// Restoring the actor snapshot can already have advanced past this event.
	if window < chatRequestProgress(b.session).WindowID {
		return
	}
	b.renderMu.Lock()
	b.primarySessionMu.Lock()
	if b.primarySessionID != sessionID || (window > 0 && window <= b.compactEchoWindow) {
		b.primarySessionMu.Unlock()
		b.renderMu.Unlock()
		return
	}
	b.compactEchoWindow = max(b.compactEchoWindow, window)
	b.primarySessionMu.Unlock()

	for _, text := range messages {
		b.applyChangeSet(b.renderEncoder.EchoUser(text))
	}
	b.renderMu.Unlock()

	// The unified presenter owns the Scene. Legacy terminals need the same
	// user blocks, but no draft clearing, retry suppression or Web submission.
	if c := b.session.Interaction; c == nil || !c.UnifiedRendererEnabled() {
		renderer := newAICLIReplayTranscriptRenderer(b.session)
		for _, text := range messages {
			renderer.RenderUser(text)
		}
	}
}

// Return the accepted window for display; accounting itself is session scoped
// and must remain independent of turn ownership.
func (b *chatRuntimeEventBridge) applySessionCompactStatus(event runtimeevents.Event) int {
	if b == nil || b.session == nil || !b.isPrimarySessionEvent(event) {
		return 0
	}
	switch event.Type {
	case "context.mid_turn_compact.completed", "context.pre_turn_compact.completed", runtimechat.EventSessionCompactCompleted:
		if payloadBoolValue(event.Payload, "prompt_only") {
			return 0
		}
		window := firstPositivePayloadInt(event.Payload, "window_id")
		if _, ok := event.Payload["window_id"]; ok {
			current := chatRequestProgress(b.session)
			if window < current.WindowID {
				return 0
			}
			if window == current.WindowID && current.Revision > 0 {
				// Progress can arrive before the UI sees this commit. Keep the
				// newer usage anchor but let the turn and echo gates decide display.
				return window
			}
		}
		contextTokens := firstPositivePayloadInt(event.Payload, "token_after", "context_prompt_tokens", "prompt_tokens_after")
		windowTokens := firstPositivePayloadInt(event.Payload, "max_context_tokens", "context_window_tokens")
		b.session.TurnContextTokenCount = 0
		// Auto-compact updates title lineage on the runtime session; pull the
		// new title into the terminal notifier without waiting for the next turn.
		// The sync clones the entire runtime context map (including the
		// pre-compaction provider anchor) from the store, so token_after and the
		// anchor invalidation must land AFTER it: otherwise
		// restoreChatContextTokenUsage restores the stale anchor value.
		if event.Type == runtimechat.EventSessionCompactCompleted {
			// The actor owns the write. Never echo a stale UI snapshot into
			// storage while its next business request is already in flight.
			if err := restoreRuntimeSessionIntoCLI(b.session); err != nil {
				logpkg.Debugf("failed to sync session after compact completed: %v", err)
			}
			refreshChatTitleMetadata(b.session)
		}
		applyChatRequestProgress(b.session, event)
		clearChatRuntimeSessionContextAnchor(b.session)
		if contextTokens > 0 {
			applyChatContextTokensReset(b.session, contextTokens, windowTokens, true)
		} else if b.session.Interaction != nil {
			b.session.Interaction.RefreshStatus("")
		}
		return window
	case runtimechat.EventSessionCompactStarted, runtimechat.EventSessionCompactSkipped, runtimechat.EventSessionCompactFailed:
		windowTokens := firstPositivePayloadInt(event.Payload, "max_context_tokens", "context_window_tokens")
		if windowTokens > 0 && b.session.ContextWindowTokenCount != windowTokens {
			b.session.ContextWindowTokenCount = windowTokens
			if b.session.Interaction != nil {
				b.session.Interaction.RefreshStatus("")
			}
		}
	}
	return 0
}

func (b *chatRuntimeEventBridge) approvalRequestForEvent(event runtimeevents.Event) *runtimechat.ApprovalRequest {
	if b == nil {
		return nil
	}
	approval := b.pendingApprovalForSession(event.SessionID)
	if approval != nil {
		return approval
	}
	toolName, _ := event.Payload["tool_name"].(string)
	reason, _ := event.Payload["reason"].(string)
	return &runtimechat.ApprovalRequest{
		ToolName: strings.TrimSpace(toolName),
		Reason:   strings.TrimSpace(reason),
	}
}

func approvalRequestContextLines(payload map[string]interface{}) []string {
	if payload == nil {
		return nil
	}
	lines := make([]string, 0, 2)
	scopeParts := make([]string, 0, 4)
	if teamID := truncateChatRuntimeText(payloadStringValue(payload["team_id"]), 80); teamID != "" {
		scopeParts = append(scopeParts, "team="+teamID)
	}
	if taskID := truncateChatRuntimeText(payloadStringValue(payload["task_id"]), 80); taskID != "" {
		scopeParts = append(scopeParts, "task="+taskID)
	}
	if teammateID := truncateChatRuntimeText(payloadStringValue(payload["teammate_id"]), 80); teammateID != "" {
		scopeParts = append(scopeParts, "teammate="+teammateID)
	} else if agentID := truncateChatRuntimeText(payloadStringValue(payload["agent_id"]), 80); agentID != "" {
		scopeParts = append(scopeParts, "agent="+agentID)
	}
	if permissionMode := truncateChatRuntimeText(payloadStringValue(payload["permission_mode"]), 80); permissionMode != "" {
		scopeParts = append(scopeParts, "permission_mode="+permissionMode)
	}
	if len(scopeParts) > 0 {
		lines = append(lines, strings.Join(scopeParts, " "))
	}

	routeParts := make([]string, 0, 6)
	if provider := truncateChatRuntimeText(payloadStringValue(payload["route_provider"]), 80); provider != "" {
		routeParts = append(routeParts, "provider="+provider)
	}
	if model := truncateChatRuntimeText(payloadStringValue(payload["route_model"]), 80); model != "" {
		routeParts = append(routeParts, "model="+model)
	}
	if effort := truncateChatRuntimeText(payloadStringValue(payload["route_reasoning_effort"]), 80); effort != "" {
		routeParts = append(routeParts, "reasoning="+effort)
	}
	if source := truncateChatRuntimeText(payloadStringValue(payload["route_source"]), 80); source != "" {
		routeParts = append(routeParts, "route_source="+source)
	}
	if payloadBoolValue(payload, "fallback_used") {
		routeParts = append(routeParts, "fallback=true")
	}
	if fallbackReason := truncateChatRuntimeText(payloadStringValue(payload["fallback_reason"]), 80); fallbackReason != "" {
		routeParts = append(routeParts, "fallback_reason="+fallbackReason)
	}
	if warnings := stringSliceValueAny(payload["route_warnings"]); len(warnings) > 0 {
		routeParts = append(routeParts, "warnings="+strings.Join(warnings, ","))
	}
	if len(routeParts) > 0 {
		lines = append(lines, strings.Join(routeParts, " "))
	}
	return lines
}

type approvalPromptDecision uint8

const (
	approvalPromptInvalid approvalPromptDecision = iota
	approvalPromptAllowOnce
	approvalPromptAllowReuse
	approvalPromptDeny
	approvalPromptShowDetails
	approvalPromptDenyWithReason
	approvalPromptExplain
)

func approvalDecisionPrompt() string {
	return "[审批] 请选择 [1] 仅本次允许  [2] 拒绝  [3] 查看完整参数  [5] 拒绝并说明原因（兼容 y/n）  [6] 解释这次调用： "
}

func approvalDecisionPromptWithReuse(scope string) string {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return approvalDecisionPrompt()
	}
	return fmt.Sprintf("[审批] 请选择 [1] 仅本次允许  [2] 拒绝  [3] 查看完整参数  [4] 允许并在%s复用同类只读审批 10 分钟  [5] 拒绝并说明原因  [6] 解释这次调用： ", scope)
}

// approvalPromptOptionsLine 构建卡片内的操作摘要行。base 与带复用的形态
// 保持同一列序，避免恢复态与 live 路径出现两种选项表。
func approvalPromptOptionsLine(reuseScope string) string {
	scope := strings.TrimSpace(reuseScope)
	if scope == "" {
		return "[审批] 操作：[1] 仅本次允许  [2] 拒绝  [3] 查看完整参数  [5] 拒绝并说明原因  [6] 解释这次调用"
	}
	return fmt.Sprintf("[审批] 操作：[1] 仅本次允许  [2] 拒绝  [3] 查看完整参数  [4] 允许并在%s复用同类只读审批 10 分钟  [5] 拒绝并说明原因  [6] 解释这次调用", scope)
}

// approvalValidOptionsText 是无效选项校验行的单一来源（live / 恢复态 /
// 直接函数调用三条路径共用）。
func approvalValidOptionsText(reuseAvailable bool) string {
	if reuseAvailable {
		return "1、2、3、4、5、6，或 y/n"
	}
	return "1、2、3、5、6，或 y/n"
}

// chatApprovalFeedbackMaxRunes mirrors runtimeapi.approvalFeedbackMaxRunes
// (internal/api/runtimeapi/session_approval_validation.go): the runtime API
// rejects longer feedback with 400. The CLI must not silently truncate the
// user's words and must not build a request the server would refuse, so an
// over-long reason is re-prompted (shorten, or Enter for a plain denial)
// instead of being cut or forwarded.
const chatApprovalFeedbackMaxRunes = 2000

const approvalDenyReasonTooLongPrefix = "[审批] 拒绝原因过长"

func approvalDenyReasonPrompt() string {
	return "[审批] 请输入拒绝原因（直接 Enter 表示普通拒绝）： "
}

func approvalDenyReasonTooLongLine() string {
	return fmt.Sprintf("%s（超过 %d 字符），请缩短后重试，或直接 Enter 按普通拒绝处理。",
		approvalDenyReasonTooLongPrefix, chatApprovalFeedbackMaxRunes)
}

func approvalDenyReasonTooLong(reason string) bool {
	return len([]rune(strings.TrimSpace(reason))) > chatApprovalFeedbackMaxRunes
}

// approvalDenyReasonReader 读取一行理由；实现必须复用与决策读取相同的
// prompt/queue 机制（合并输入通道或专用输入行）。
type approvalDenyReasonReader func(lines []string, prompt string) (string, bool, error)

// readApprovalDenyReason 读取裸 `5` 之后第二行的自由文本理由。空行 =
// 普通拒绝（反馈为空）；超长不截断（见 chatApprovalFeedbackMaxRunes），
// 重绘提示要求缩短或直接 Enter。
func readApprovalDenyReason(lines []string, read approvalDenyReasonReader) (string, []string, error) {
	reasonLines := append([]string(nil), lines...)
	promptLine := approvalDenyReasonPrompt()
	for {
		text, _, err := read(reasonLines, promptLine)
		if err != nil {
			return "", reasonLines, err
		}
		reason := strings.TrimSpace(normalizeQueuedInputLine(text))
		if approvalDenyReasonTooLong(reason) {
			reasonLines = upsertPriorityPromptValidationLine(reasonLines, approvalDenyReasonTooLongPrefix, approvalDenyReasonTooLongLine())
			continue
		}
		return reason, reasonLines, nil
	}
}

func parseApprovalPromptDecision(input string) approvalPromptDecision {
	decision, _ := parseApprovalPromptDecisionInput(input, false)
	return decision
}

func parseApprovalPromptDecisionWithReuse(input string, reuseAvailable bool) approvalPromptDecision {
	decision, _ := parseApprovalPromptDecisionInput(input, reuseAvailable)
	return decision
}

// parseApprovalPromptDecisionInput 是带反馈的解析器：除决策外还返回
// `5 <理由>` 的内联理由。裸 `5` 返回 approvalPromptDenyWithReason + 空
// 理由，调用方需读第二行（见 readApprovalDenyReason）。
func parseApprovalPromptDecisionInput(input string, reuseAvailable bool) (approvalPromptDecision, string) {
	trimmed := strings.TrimSpace(input)
	switch strings.ToLower(trimmed) {
	case "1", "y", "yes", "允许", "同意":
		return approvalPromptAllowOnce, ""
	case "4":
		if reuseAvailable {
			return approvalPromptAllowReuse, ""
		}
		return approvalPromptInvalid, ""
	case "", "2", "n", "no", "拒绝", "deny":
		return approvalPromptDeny, ""
	case "3":
		return approvalPromptShowDetails, ""
	case "6", "explain", "解释":
		return approvalPromptExplain, ""
	case "5":
		return approvalPromptDenyWithReason, ""
	}
	if reason, ok := cutApprovalDenyWithReasonPrefix(trimmed); ok {
		return approvalPromptDenyWithReason, strings.TrimSpace(reason)
	}
	return approvalPromptInvalid, ""
}

// cutApprovalDenyWithReasonPrefix 接受 `5 <理由>`、`5:<理由>`、`5：<理由>`。
// 分隔符必须存在：`55` 之类保持 invalid，避免被误吞成拒绝理由。
func cutApprovalDenyWithReasonPrefix(input string) (string, bool) {
	if !strings.HasPrefix(input, "5") || len(input) < 2 {
		return "", false
	}
	rest := []rune(input[1:])
	if !unicode.IsSpace(rest[0]) && rest[0] != ':' && rest[0] != '：' {
		return "", false
	}
	return string(rest[1:]), true
}

func approvalReusePromptScope(session *ChatSession, approval *runtimechat.ApprovalRequest) string {
	if session == nil || approval == nil || approvalGrantFamily(strings.TrimSpace(approval.ToolName), approval.ArgsJSON) == "" {
		return ""
	}
	ctx := snapshotChatRuntimeContext(session)
	switch ctx.ApprovalReuseMode {
	case chatApprovalReuseSessionReadOnlyShell:
		return "当前会话内"
	case chatApprovalReuseTeamReadOnlyShell:
		if ctx.ActiveTeam != nil && strings.TrimSpace(ctx.ActiveTeam.TeamID) != "" {
			return "当前团队内"
		}
	}
	return ""
}

func upsertPriorityPromptValidationLine(lines []string, prefix, line string) []string {
	prefix = strings.TrimSpace(prefix)
	filtered := make([]string, 0, len(lines)+1)
	for _, existing := range lines {
		if prefix != "" && strings.HasPrefix(strings.TrimSpace(existing), prefix) {
			continue
		}
		filtered = append(filtered, existing)
	}
	return append(filtered, line)
}

func approvalPriorityPromptLines(approval *runtimechat.ApprovalRequest, contextLines []string) []string {
	lines := []string{"[审批] Agent 请求执行需要授权的操作"}
	toolName := "未知工具"
	if approval != nil {
		if value := strings.TrimSpace(approval.ToolName); value != "" {
			toolName = value
		}
	}
	lines = append(lines, "[审批] 工具："+toolName)
	lines = append(lines, approvalExplanationLines(approval)...)

	if approval != nil {
		if reason := strings.TrimSpace(approval.Reason); reason != "" {
			lines = append(lines, "[审批] 原因："+humanApprovalReason(reason))
		} else {
			lines = append(lines, "[审批] 原因：工具策略要求确认")
		}
		if risk := strings.TrimSpace(approval.RiskLevel); risk != "" {
			lines = append(lines, "[审批] 风险等级："+humanApprovalRiskLevel(risk))
		}
	}
	for _, line := range contextLines {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, "[审批] 上下文："+line)
		}
	}

	previewLines := approvalRequestPreviewLines(approval)
	if len(previewLines) == 0 {
		lines = append(lines, "[审批] 参数摘要：（无参数）")
	} else {
		for _, line := range previewLines {
			lines = append(lines, localizeApprovalPreviewLine(line))
		}
	}
	lines = append(lines, approvalPromptOptionsLine(""))
	return lines
}

func humanApprovalReason(reason string) string {
	trimmed := strings.TrimSpace(reason)
	if strings.HasPrefix(strings.ToLower(trimmed), "shell_breaker") {
		return "检测到根/主目录（含其下路径）的递归删除：bypass 等模式也必须人工确认，plan/dont-ask 直接拒绝（" + trimmed + "）"
	}
	switch strings.ToLower(trimmed) {
	case "permission_mode_requires_approval":
		return "当前权限模式要求在执行前获得确认（permission_mode_requires_approval）"
	case "external_dir:admit":
		return "该调用需要访问工作区外的目录/文件；批准后该目录加入本次会话（/add-dir 可预先准入），同目录后续不再重复询问（external_dir:admit）"
	case "plan_mode:model_auto_enter":
		return "模型请求进入计划模式：进入后会限制为只读探索、仅可写计划文件，需要你确认（plan_mode:model_auto_enter）"
	case "plan_mode:model_auto_exit_approve":
		return "模型请求批准计划并开始实现：允许=退出计划模式并恢复执行；拒绝=留在计划模式，你的意见会随拒绝回给模型（plan_mode:model_auto_exit_approve）"
	case "plan_mode:model_auto_exit_quit":
		return "模型请求关闭计划模式且不执行计划：允许=退出计划模式；拒绝=留在计划模式（plan_mode:model_auto_exit_quit）"
	case "manual approval":
		return "当前工具策略要求人工审批"
	case "approval_required":
		return "当前操作需要审批"
	default:
		return trimmed
	}
}

func humanApprovalRiskLevel(risk string) string {
	switch strings.ToLower(strings.TrimSpace(risk)) {
	case "low":
		return "低（low）"
	case "medium":
		return "中（medium）"
	case "high":
		return "高（high）"
	case "critical":
		return "严重（critical）"
	default:
		return strings.TrimSpace(risk)
	}
}

func localizeApprovalPreviewLine(line string) string {
	line = strings.TrimSpace(line)
	labels := []struct {
		prefix string
		label  string
	}{
		{"command=", "命令"},
		{"risky_command=", "触发命令"},
		{"workdir=", "工作目录"},
		{"cwd=", "工作目录"},
		{"url=", "网址"},
		{"path=", "路径"},
		{"query=", "查询"},
		{"prompt=", "提示"},
		{"args=", "参数摘要"},
		{"decision=", "裁决"},
		{"plan_path=", "计划文件"},
		{"notes=", "说明"},
	}
	for _, item := range labels {
		if strings.HasPrefix(line, item.prefix) {
			return "[审批] " + item.label + "：" + strings.TrimSpace(strings.TrimPrefix(line, item.prefix))
		}
	}
	return "[审批] 参数摘要：" + line
}

func approvalFullParameterLines(approval *runtimechat.ApprovalRequest) []string {
	const maxVisibleParameterLines = 12
	const maxVisibleParameterLineRunes = 240

	lines := []string{"[审批] 完整参数："}
	if approval == nil || len(approval.ArgsJSON) == 0 {
		return append(lines, "[审批]   （无参数）", "[审批] 查看完毕，请继续选择。")
	}

	formatted := strings.TrimSpace(string(approval.ArgsJSON))
	var payload interface{}
	if json.Unmarshal(approval.ArgsJSON, &payload) == nil {
		if indented, err := json.MarshalIndent(payload, "", "  "); err == nil {
			formatted = string(indented)
		}
	}
	formatted = strings.ReplaceAll(formatted, "\r\n", "\n")
	parameterLines := strings.Split(formatted, "\n")
	visibleCount := len(parameterLines)
	if visibleCount > maxVisibleParameterLines {
		visibleCount = maxVisibleParameterLines
	}
	for _, line := range parameterLines[:visibleCount] {
		lines = append(lines, "[审批]   "+truncateChatRuntimeText(line, maxVisibleParameterLineRunes))
	}
	if omitted := len(parameterLines) - visibleCount; omitted > 0 {
		lines = append(lines, fmt.Sprintf("[审批]   已省略 %d 行；可从日志或调试输出查看完整参数。", omitted))
	}
	return append(lines, "[审批] 查看完毕，请继续选择。")
}

func normalizedQuestionSuggestions(suggestions []string) []string {
	normalized := make([]string, 0, len(suggestions))
	for _, suggestion := range suggestions {
		if suggestion = strings.TrimSpace(suggestion); suggestion != "" {
			normalized = append(normalized, suggestion)
		}
	}
	return normalized
}

func questionPriorityPromptLines(prompt string, suggestions []string) []string {
	lines := []string{"[提问] Agent 需要你的补充信息", "[提问] 问题：" + strings.TrimSpace(prompt)}
	for index, suggestion := range normalizedQuestionSuggestions(suggestions) {
		lines = append(lines, fmt.Sprintf("[提问] %d. %s", index+1, suggestion))
	}
	return lines
}

func questionAnswerPrompt(required bool, hasSuggestions bool) string {
	choiceHint := ""
	if hasSuggestions {
		choiceHint = "，可输入建议编号"
	}
	if required {
		return "[提问] 请输入回答" + choiceHint + "（必答）： "
	}
	return "[提问] 请输入回答" + choiceHint + "（可选，直接 Enter 跳过）： "
}

func mapQuestionSuggestionAnswer(input string, suggestions []string) string {
	answer := strings.TrimSpace(input)
	if answer == "" {
		return ""
	}
	normalized := normalizedQuestionSuggestions(suggestions)
	choice, err := strconv.Atoi(answer)
	if err == nil && choice >= 1 && choice <= len(normalized) {
		return normalized[choice-1]
	}
	return answer
}

// showChatRuntimePriorityPromptBody renders the priority prompt body without a
// dedicated input row. The answer input is merged into the bottom prompt, see
// chatMergedPromptComposer.
func showChatRuntimePriorityPromptBody(session *ChatSession, lines []string) (func(), bool) {
	return newChatPromptOverlay(session).showPriorityPromptBody(lines)
}

// readChatRuntimeMergedAnswer reads one interactive answer (ask_user_question or
// approval decision) through the bottom prompt row: the popup keeps only its body
// (question text, suggestions, decision hint), so it can neither cover nor
// replace the user's input row, and the typed answer is painted by the regular
// prompt state so the cursor follows the text.
//
// While the agent runs, the busy queued-input capture owns stdin for the whole
// turn; the answer is then routed through the queue (which the capture feeds)
// and the capture paints it into the prompt row because the reader asked for
// the merged answer row. Outside a running turn the reader reads stdin itself.
//
// ok=false reports that the merged channel is unavailable (non fixed-surface
// terminal, or the popup body could not be painted) and the caller must fall
// back to the dedicated popup input row.
func readChatRuntimeMergedAnswer(session *ChatSession, lines []string, promptLine string) (string, bool, error) {
	if !chatMergedAnswerPromptRenderable(session) {
		return "", false, nil
	}
	body := append(append([]string(nil), lines...), answerPromptBodyLines(promptLine)...)
	cleanup, ok := showChatRuntimePriorityPromptBody(session, body)
	if !ok {
		return "", false, nil
	}
	defer cleanup()
	if session.InputQueue != nil && session.InputQueue.hasExternalInputCaptureActive() {
		session.InputQueue.setPriorityAnswerMerged(true)
		defer session.InputQueue.setPriorityAnswerMerged(false)
		// The capture owns the prompt row and the editor prompt, so the answer
		// row uses the regular user prompt.
		text, err := chatInteractiveReadPriorityLineWithPrompt(session, context.Background(), formatSessionUserPrompt(session))
		return text, true, err
	}
	text, merged, err := newChatMergedPromptComposer(session).ReadLine()
	if merged {
		return text, true, err
	}
	return "", false, nil
}

// answerPromptBodyLines turns the answer hint (previously the label of the
// dedicated input row) into popup body lines. Once the answer input is merged
// into the bottom prompt, the hint must stay visible next to the question.
func answerPromptBodyLines(promptLine string) []string {
	promptLine = strings.ReplaceAll(promptLine, "\r\n", "\n")
	promptLine = strings.ReplaceAll(promptLine, "\r", "\n")
	promptLine = strings.TrimRight(promptLine, "\n")
	if strings.TrimSpace(promptLine) == "" {
		return nil
	}
	raw := strings.Split(promptLine, "\n")
	body := make([]string, 0, len(raw))
	for _, line := range raw {
		line = strings.TrimRight(line, " \t")
		if strings.TrimSpace(line) == "" {
			continue
		}
		body = append(body, line)
	}
	return body
}

// readChatRuntimeQuestionAnswer reads the answer to an ask_user_question
// prompt. transient=true reports that the question/answer pair is not part of
// the transcript yet and the caller must echo it.
//
// On a fixed surface the answer input is merged into the user's bottom prompt:
// the question body (question text, suggestions and the answer hint) is still
// rendered as a popup, but no dedicated answer input row is created. The typed
// answer and its cursor travel through the regular prompt state, so the cursor
// stays at the end of the answer instead of the first column after the label.
// Terminals without the merged channel keep the dedicated popup input row.
func readChatRuntimeQuestionAnswer(session *ChatSession, lines []string, promptLine string) (string, bool, error) {
	if text, merged, err := readChatRuntimeMergedAnswer(session, lines, promptLine); merged {
		return text, true, err
	}
	// The merged input was unavailable: the popup body is already released,
	// fall back to the dedicated input row.
	readPrompt, cleanupPrompt, transientPrompt := showChatRuntimePriorityPrompt(session, lines, promptLine)
	defer cleanupPrompt()
	text, err := chatInteractiveReadPriorityLineWithPrompt(session, context.Background(), readPrompt)
	return text, transientPrompt, err
}

// readChatRuntimeApprovalAnswer reads one approval decision. It mirrors the
// merged answer path of ask_user_question: the approval panel is rendered as a
// body-only popup and the decision is typed into the regular bottom prompt, so
// the panel can never replace or cover the user's input row. The decision hint
// that used to be the popup input label moves into the popup body.
//
// transient=true reports that the panel/answer pair is not part of the
// transcript yet and the caller must echo it.
//
// Terminals without the merged channel keep the dedicated popup input row.
func readChatRuntimeApprovalAnswer(session *ChatSession, lines []string, promptLine string) (string, bool, error) {
	if text, merged, err := readChatRuntimeMergedAnswer(session, lines, promptLine); merged {
		return text, true, err
	}
	// The merged input was unavailable: the popup body is already released,
	// fall back to the dedicated input row.
	readPrompt, cleanupPrompt, transientPrompt := showChatRuntimePriorityPrompt(session, lines, promptLine)
	defer cleanupPrompt()
	text, err := chatInteractiveReadPriorityLineWithPrompt(session, context.Background(), readPrompt)
	return text, transientPrompt, err
}

func showChatRuntimePriorityPrompt(session *ChatSession, lines []string, prompt string) (string, func(), bool) {
	return newChatPromptOverlay(session).showPriorityPrompt(lines, prompt)
}

func renderChatRuntimePriorityPromptTranscript(session *ChatSession, lines []string, prompt string, answer string) {
	if session == nil || session.Interaction == nil {
		return
	}
	transcriptLines := make([]string, 0, len(lines)+1)
	for _, line := range lines {
		line = strings.TrimSpace(strings.TrimRight(strings.ReplaceAll(line, "\r\n", "\n"), "\n"))
		if line != "" {
			transcriptLines = append(transcriptLines, line)
		}
	}
	prompt = strings.TrimRight(strings.ReplaceAll(prompt, "\r\n", "\n"), "\n")
	if strings.TrimSpace(prompt) != "" {
		if answer = strings.TrimSpace(answer); answer != "" {
			prompt += answer
		}
		transcriptLines = append(transcriptLines, prompt)
	}
	if len(transcriptLines) == 0 {
		return
	}
	transcript := strings.Join(transcriptLines, "\n")
	if bridge := session.RuntimeEventBridge; bridge != nil {
		if target := bridge.currentPriorityTranscriptTarget(); target.valid() {
			session.Interaction.RenderPriorityPromptTranscript(transcript, target)
			return
		}
	}
	// Slash-command confirmations also reuse this display helper but do not
	// have a runtime approval/question event. They are genuine direct output
	// and therefore require their own typed supplement injection.
	session.Interaction.RenderLocalSupplement(transcript)
}

func (b *chatRuntimeEventBridge) shouldSuppressApprovalTimeline(event runtimeevents.Event) bool {
	if b == nil || event.Type != runtimechat.EventApprovalRequested {
		return false
	}
	approval := b.approvalRequestForEvent(event)
	if approval == nil {
		return false
	}
	if b.session != nil && !b.session.NoInteractive {
		return true
	}
	grantKey := b.autoApprovalGrantKey(event.SessionID, approval)
	return grantKey != "" && b.hasApprovalGrant(grantKey)
}

func (b *chatRuntimeEventBridge) shouldSuppressTimelineDuringAssistantStream(event runtimeevents.Event) bool {
	if b == nil || !b.HasRenderedAssistantDelta() || b.HasRenderedAssistantFinal() {
		return false
	}
	switch event.Type {
	case runtimechat.EventLLMRequestFinished, "llm.request.finished":
		return true
	default:
		return false
	}
}

// isForeignSessionTerminalEvent reports whether a session terminal event is
// confirmed to belong to another session than the bridge's primary one.
//
// 子会话的 session_end / session_interrupted 会被 isForeignSessionContentEvent
// 放行（父侧 TitleNotifier 需要按会话清理工具行），但它绝不能关闭父回合正在
// 进行的思考块/流式正文单元格——否则任一子代理结束都会把父会话的输出截断成
// 多段（串流）。任一侧身份缺失时保持旧行为，避免误伤身份不明的事件。
func (b *chatRuntimeEventBridge) isForeignSessionTerminalEvent(event runtimeevents.Event) bool {
	if b == nil {
		return false
	}
	primarySessionID := b.primaryRuntimeSessionID()
	if primarySessionID == "" {
		return false
	}
	sessionID := firstNonEmptyChatValue(strings.TrimSpace(event.SessionID), payloadStringValue(event.Payload["session_id"]))
	if sessionID == "" {
		return false
	}
	return sessionID != primarySessionID
}

func (b *chatRuntimeEventBridge) shouldFlushReasoningOnSessionEnd(event runtimeevents.Event) bool {
	if b == nil || b.session == nil || event.Type != runtimechat.EventSessionEnd {
		return false
	}
	if b.isForeignSessionTerminalEvent(event) {
		return false
	}
	key := b.activeReasoningRenderKey()
	if !b.hasRenderedReasoningDeltaFor(key) || b.hasRenderedReasoningFinalFor(key) {
		return false
	}
	if b.finalizeReasoning != nil {
		b.finalizeReasoning()
	}
	b.markReasoningFinal(key)
	return true
}

// shouldFinalizeAssistantDeltaOnTerminalEvent closes coordinator-local stream
// bookkeeping only after the encoder has committed the same Scene cell.
// A successful llm.request.finished is merely a transport boundary: production
// publishes the authoritative assistant.message afterward. Resetting the
// coordinator there makes that final unable to emit its fenced
// FinalizeActiveCellAction, leaving the last coalesced delta tail outside native
// history. Failed requests and session termination do close the Scene cell and
// may therefore finalize the coordinator immediately.
func (b *chatRuntimeEventBridge) shouldFinalizeAssistantDeltaOnTerminalEvent(event runtimeevents.Event) bool {
	if b == nil || b.session == nil {
		return false
	}
	if b.isForeignSessionTerminalEvent(event) {
		return false
	}
	switch event.Type {
	case runtimechat.EventLLMRequestFinished, "llm.request.finished":
		if _, reported := event.Payload["success"]; reported && !payloadBoolValue(event.Payload, "success") {
			break
		}
		if strings.TrimSpace(payloadStringValue(event.Payload["error"])) == "" {
			return false
		}
	case runtimechat.EventSessionEnd, runtimechat.EventSessionInterrupted:
	default:
		return false
	}
	if !b.HasRenderedAssistantDelta() || b.HasRenderedAssistantFinal() || b.hasFinalizedAssistantDelta() {
		return false
	}
	if b.finalizeDelta != nil {
		b.finalizeDelta()
	}
	b.markAssistantDeltaFinalized()
	return true
}

func (b *chatRuntimeEventBridge) handleAssistantReasoning(event runtimeevents.Event) bool {
	if b == nil || b.session == nil {
		return false
	}
	if os.Getenv("AICLI_REASONING_PROBE") != "" {
		// Temporary diagnostic probe: record every reasoning event reaching the
		// UI bridge so a reproduction run yields the exact event sequence
		// (sequence/mode/stream) that produced a duplicated or glued display.
		seq, _ := event.Payload["sequence"]
		mode, _ := event.Payload["mode"].(string)
		text := streamEventText(event)
		if text != "" {
			logpkg.Debugf("[reasoning-probe] turn=%s stream=%s seq=%v mode=%q len=%d text=%q",
				event.TraceID, event.Payload["stream_id"], seq, mode, len(text), text)
		}
	}
	if event.Type != runtimechat.EventAssistantReasoning && event.Type != "assistant.reasoning" {
		return false
	}
	if !shouldRenderInteractiveOutput(b.session) || !b.isPrimarySessionEvent(event) {
		return false
	}
	if !chatReasoningOutputEnabled(b.session) {
		return true
	}
	key := b.beginReasoningRenderRequest(event)
	block := reasoningBlockFromRuntimeEvent(event)
	if block == nil {
		return false
	}
	display := block.RawDisplayText()
	if b.hasRenderedReasoningFinalFor(key) {
		return true
	}
	operation := encoding.ReasoningOperationForEvent(event)
	if !b.isActiveReasoningRequest(key) {
		// The unified Scene has already consumed this identity-scoped event.
		// Compatibility callbacks are backed by one live terminal band, so an
		// event for an older request must never overwrite the newer active band.
		if operation == encoding.ReasoningOperationReplace {
			b.markReasoningFinal(key)
		}
		return true
	}
	unified := b.session.Interaction != nil && b.session.Interaction.UnifiedRendererEnabled()
	if operation == encoding.ReasoningOperationReplace &&
		b.hasRenderedReasoningDeltaFor(key) && b.completeReasoning != nil {
		if b.completeReasoning(block) {
			b.markReasoningFinal(key)
			return true
		}
		// completeReasoning 失败（reasoning 已提前 reset/flush）：增量已渲染，
		// 不得重放完整内容当新 delta 或再走 timeline，避免双份输出。
		if b.hasRenderedReasoningDeltaFor(key) {
			return true
		}
	}
	if operation == encoding.ReasoningOperationAppend && display != "" && b.writeReasoningDelta != nil &&
		b.session.Interaction != nil && (unified || b.session.Interaction.SupportsLiveStream()) {
		if !b.acceptReasoningAppendSequence(key, event) {
			return true
		}
		b.markReasoningDelta(key)
		b.writeReasoningDelta(block)
		return true
	}
	if unified {
		// encodeRenderModelEvent already applied this event to the Scene. In
		// unified mode that Scene is the sole content/chrome owner; claiming the
		// event here prevents the legacy timeline/coordinator path from emitting
		// a second divider and body. A replace event is the terminal reasoning
		// snapshot even when there was no preceding live delta.
		if operation == encoding.ReasoningOperationReplace {
			b.markReasoningFinal(key)
		}
		return true
	}
	rendered := chatReasoningTimelineEvent(strings.TrimSpace(event.TraceID), payloadStringValue(event.Payload["step"]), block)
	if rendered.Line == "" {
		return false
	}
	if b.shouldRenderTimelineEvent(rendered) {
		b.emitTimelineEvent(rendered)
	}
	b.markReasoningFinal(key)
	return true
}

// reasoningBlockFromRuntimeEvent normalizes the two stream shapes accepted by
// the bridge. Production agent events carry a typed nested ReasoningBlock,
// while queue backpressure coalescing replaces several such blocks with one
// top-level text payload. The coalesced form is still a delta, not a terminal
// snapshot; treating it as an unrecognized event lets the Scene advance while
// coordinator lifecycle bookkeeping stays stale and can later replay the final
// reasoning snapshot through a second presentation path.
func reasoningBlockFromRuntimeEvent(event runtimeevents.Event) *runtimetypes.ReasoningBlock {
	if block := runtimetypes.ReasoningBlockFromMap(event.Payload["reasoning"]); block != nil {
		return block
	}
	text := streamEventText(event)
	if text == "" {
		return nil
	}
	block := &runtimetypes.ReasoningBlock{
		Summary:    text,
		Visibility: runtimetypes.ReasoningVisibilitySummary,
	}
	if encoding.ReasoningOperationForEvent(event) == encoding.ReasoningOperationAppend {
		block.Format = "stream_delta"
		block.Streamable = true
	}
	return block
}

func (b *chatRuntimeEventBridge) handleAssistantDelta(event runtimeevents.Event) bool {
	if b == nil || b.session == nil || event.Type != runtimechat.EventAssistantDelta {
		return false
	}
	ordered, handled := b.orderAssistantDelta(event)
	if handled && len(ordered) == 0 {
		return true
	}
	if !handled {
		ordered = []runtimeevents.Event{event}
	}
	for _, orderedEvent := range ordered {
		b.renderAssistantDelta(orderedEvent)
	}
	return true
}

func (b *chatRuntimeEventBridge) renderAssistantDelta(event runtimeevents.Event) {
	if b.HasRenderedAssistantFinal() {
		return
	}
	if !shouldRenderInteractiveOutput(b.session) || !b.isPrimarySessionEvent(event) {
		return
	}
	delta, _ := event.Payload["delta"].(string)
	if delta == "" {
		delta, _ = event.Payload["content"].(string)
	}
	if delta == "" {
		return
	}
	reasoningKey := b.beginReasoningRenderRequest(event)
	if b.session.Interaction != nil && b.session.Interaction.UnifiedRendererEnabled() &&
		b.isActiveReasoningRequest(reasoningKey) &&
		b.hasRenderedReasoningDeltaFor(reasoningKey) && !b.hasRenderedReasoningFinalFor(reasoningKey) {
		// applyAssistantDelta finalized the canonical Scene reasoning item
		// before appending the assistant item. Close only the coordinator's
		// compatibility state at the same boundary; the unified implementation
		// emits an actor fence and cannot replay reasoning bytes.
		if b.finalizeReasoning != nil {
			b.finalizeReasoning()
		}
		b.markReasoningFinal(reasoningKey)
	}
	b.markAssistantDeltaRendered(delta)
	if b.writeDelta != nil {
		b.writeDelta(delta)
	}
}

// orderAssistantDelta enforces append-stream ordering before bytes reach the
// terminal. Events without the new identity fields retain the legacy path so
// older providers and persisted test fixtures remain compatible.
func (b *chatRuntimeEventBridge) orderAssistantDelta(event runtimeevents.Event) ([]runtimeevents.Event, bool) {
	turnID, streamID := assistantEventIdentity(event)
	sequence, hasSequence := assistantEventSequence(event)
	if turnID == "" || streamID == "" || !hasSequence || sequence == 0 {
		return nil, false
	}

	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	if b.assistantStreams == nil {
		b.assistantStreams = make(map[string]*chatAssistantStreamState)
	}
	if b.retiredAssistantStreams == nil {
		b.retiredAssistantStreams = make(map[string]struct{})
	}
	if b.retiredTurnIDs == nil {
		b.retiredTurnIDs = make(map[string]struct{})
	}
	if !b.acceptAssistantTurnLocked(turnID) {
		return nil, true
	}
	if _, retired := b.retiredAssistantStreams[streamID]; retired {
		return nil, true
	}
	if b.activeAssistantStreamID != "" && b.activeAssistantStreamID != streamID {
		b.retiredAssistantStreams[b.activeAssistantStreamID] = struct{}{}
		delete(b.assistantStreams, b.activeAssistantStreamID)
	}
	b.activeAssistantStreamID = streamID
	state := b.assistantStreams[streamID]
	if state == nil {
		state = &chatAssistantStreamState{
			turnID:       turnID,
			streamID:     streamID,
			nextSequence: 1,
			pending:      make(map[uint64]runtimeevents.Event),
		}
		b.assistantStreams[streamID] = state
	}
	if state.turnID != turnID || state.tainted || sequence < state.nextSequence {
		return nil, true
	}
	from, coalesced := streamCoalescedFrom(event)
	if coalesced && from < state.nextSequence {
		return nil, true
	}
	if sequence > state.nextSequence {
		if !(coalesced && from == state.nextSequence) {
			cacheKey := sequence
			if coalesced {
				cacheKey = from
			}
			if _, exists := state.pending[cacheKey]; exists {
				return nil, true
			}
			size := runtimeevents.ApproximateEventBytes(event)
			if len(state.pending) >= chatAssistantStreamPendingLimit || size > chatAssistantStreamPendingByteLimit-state.pendingBytes {
				state.pending = make(map[uint64]runtimeevents.Event)
				state.pendingBytes = 0
				state.tainted = true
				return nil, true
			}
			state.pending[cacheKey] = event
			state.pendingBytes += size
			return nil, true
		}
	}

	ordered := make([]runtimeevents.Event, 0, 1)
	ordered = append(ordered, event)
	if coalesced && from == state.nextSequence && sequence >= from {
		state.nextSequence = sequence + 1
	} else {
		state.nextSequence++
	}
	for {
		pending, ok := state.pending[state.nextSequence]
		if !ok {
			break
		}
		delete(state.pending, state.nextSequence)
		state.pendingBytes -= runtimeevents.ApproximateEventBytes(pending)
		if state.pendingBytes < 0 {
			state.pendingBytes = 0
		}
		ordered = append(ordered, pending)
		if pendingFrom, pendingCoalesced := streamCoalescedFrom(pending); pendingCoalesced && pendingFrom == state.nextSequence {
			if pendingSeq, pendingOK := assistantEventSequence(pending); pendingOK {
				state.nextSequence = pendingSeq + 1
				continue
			}
		}
		state.nextSequence++
	}
	return ordered, true
}

func assistantEventIdentity(event runtimeevents.Event) (turnID, streamID string) {
	if event.Payload == nil {
		return "", ""
	}
	return strings.TrimSpace(payloadStringValue(event.Payload["turn_id"])), strings.TrimSpace(payloadStringValue(event.Payload["stream_id"]))
}

func assistantEventSequence(event runtimeevents.Event) (uint64, bool) {
	if event.Payload == nil {
		return 0, false
	}
	return assistantPayloadSequence(event.Payload["sequence"])
}

func assistantPayloadSequence(value interface{}) (uint64, bool) {
	switch value := value.(type) {
	case uint64:
		return value, true
	case uint:
		return uint64(value), true
	case int:
		if value < 0 {
			return 0, true
		}
		return uint64(value), true
	case int64:
		if value < 0 {
			return 0, true
		}
		return uint64(value), true
	case float64:
		if value < 0 {
			return 0, true
		}
		return uint64(value), true
	case json.Number:
		parsed, err := strconv.ParseUint(string(value), 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

// streamCoalescedFrom returns the first sequence folded into a coalesced
// stream event. The event's visible sequence is the interval end.
func streamCoalescedFrom(event runtimeevents.Event) (uint64, bool) {
	if event.Payload == nil {
		return 0, false
	}
	from, ok := assistantPayloadSequence(event.Payload[streamCoalescedFromKey])
	return from, ok && from > 0
}

func (b *chatRuntimeEventBridge) acceptAssistantTurnLocked(turnID string) bool {
	if turnID == "" {
		return true
	}
	if _, retired := b.retiredTurnIDs[turnID]; retired {
		// EndRun 退役的本轮仍允许收尾终稿通过（见 lastClosedTurnID）；
		// 新 run 活跃后 runActive=true 会使该豁免自动失效。
		return b.isClosingTailEventLocked(runtimechat.EventAssistantMessage, turnID)
	}
	return b.activeTurnID != "" && b.activeTurnID == turnID
}

func (b *chatRuntimeEventBridge) finalizeAssistantDelta(event runtimeevents.Event) bool {
	if b == nil || b.session == nil || event.Type != runtimechat.EventAssistantMessage {
		return false
	}
	if !b.isPrimarySessionEvent(event) || !b.HasRenderedAssistantDelta() {
		return false
	}
	if b.finalizeDelta != nil {
		b.finalizeDelta()
	}
	b.markAssistantDeltaFinalized()
	content, _ := event.Payload["content"].(string)
	if b.hasRenderedAssistantContent(content) {
		b.markAssistantFinalRendered(content)
	}
	return true
}

func (b *chatRuntimeEventBridge) handlePrimaryAssistantMessage(event runtimeevents.Event) bool {
	if b == nil || b.session == nil || event.Type != runtimechat.EventAssistantMessage {
		return false
	}
	if !shouldRenderInteractiveOutput(b.session) || !b.isPrimarySessionEvent(event) {
		return false
	}
	if b.HasRenderedAssistantFinal() {
		return b.handleAsyncTeamAssistantMessage(event)
	}
	if !b.acceptAssistantFinal(event) {
		return true
	}
	if block := runtimetypes.ReasoningBlockFromMap(event.Payload["reasoning"]); block != nil {
		b.renderReasoningFromAssistantMessage(event, block)
	}
	renderedSummary := false
	if rendered := b.renderAsyncTeamSummaryFallback(event); rendered.Line != "" && b.shouldRenderTimelineEvent(rendered) {
		b.emitTimelineEvent(rendered)
		renderedSummary = true
	}
	if b.HasRenderedAssistantDelta() {
		content, _ := event.Payload["content"].(string)
		if strings.TrimSpace(content) != "" && b.completeDelta != nil && b.completeDelta(content) {
			b.markAssistantFinalRendered(content)
			b.commitAssistantFinal(event)
			return true
		}
		if strings.TrimSpace(content) != "" && b.hasFinalizedAssistantDelta() {
			content = sanitizeInteractiveAsyncTeamLaunchResponse(content)
			// 防重：finalize 已把 delta 内容渲染（文本直播已写屏 / markdown
			// 收尾已整块提交）时，迟到的终态消息不应整段重渲染——同一正文
			// 只 commit 最终 ownership（exactly-once），不重复显示。
			if b.renderResponse != nil && !b.hasRenderedAssistantContent(content) {
				b.renderResponse(content)
			}
			b.markAssistantFinalRendered(content)
			b.commitAssistantFinal(event)
			return true
		}
		rendered := b.finalizeAssistantDelta(event)
		if rendered && b.HasRenderedAssistantFinal() {
			b.commitAssistantFinal(event)
		}
		return rendered || renderedSummary
	}
	content, _ := event.Payload["content"].(string)
	if strings.TrimSpace(content) == "" {
		return renderedSummary
	}
	content = sanitizeInteractiveAsyncTeamLaunchResponse(content)
	if b.renderResponse != nil {
		b.renderResponse(content)
	}
	b.markAssistantFinalRendered(content)
	b.commitAssistantFinal(event)
	return true
}

// acceptAssistantFinal makes turn identity, not response text, the authority
// for exactly-once final commit. The final snapshot supersedes any buffered
// out-of-order deltas for its stream.
func (b *chatRuntimeEventBridge) acceptAssistantFinal(event runtimeevents.Event) bool {
	turnID, streamID := assistantEventIdentity(event)
	if turnID == "" {
		return true
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	if b.retiredTurnIDs == nil {
		b.retiredTurnIDs = make(map[string]struct{})
	}
	if b.acceptedAssistantFinalTurns == nil {
		b.acceptedAssistantFinalTurns = make(map[string]struct{})
	}
	if b.assistantStreams == nil {
		b.assistantStreams = make(map[string]*chatAssistantStreamState)
	}
	if !b.acceptAssistantTurnLocked(turnID) {
		return false
	}
	if _, accepted := b.acceptedAssistantFinalTurns[turnID]; accepted {
		return false
	}
	if streamID != "" {
		if b.retiredAssistantStreams == nil {
			b.retiredAssistantStreams = make(map[string]struct{})
		}
		if _, retired := b.retiredAssistantStreams[streamID]; retired {
			return false
		}
		if b.activeAssistantStreamID != "" && b.activeAssistantStreamID != streamID {
			b.retiredAssistantStreams[b.activeAssistantStreamID] = struct{}{}
			delete(b.assistantStreams, b.activeAssistantStreamID)
		}
		b.activeAssistantStreamID = streamID
		b.retiredAssistantStreams[streamID] = struct{}{}
		if state := b.assistantStreams[streamID]; state != nil {
			state.pending = make(map[uint64]runtimeevents.Event)
			state.pendingBytes = 0
			delete(b.assistantStreams, streamID)
		}
	}
	b.acceptedAssistantFinalTurns[turnID] = struct{}{}
	return true
}

// commitAssistantFinal records durable final ownership only after the terminal
// renderer has successfully committed the authoritative snapshot. Acceptance
// alone must not suppress the executor fallback.
func (b *chatRuntimeEventBridge) commitAssistantFinal(event runtimeevents.Event) {
	if b == nil {
		return
	}
	turnID, _ := assistantEventIdentity(event)
	if turnID == "" {
		return
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	if b.finalAssistantTurns == nil {
		b.finalAssistantTurns = make(map[string]struct{})
	}
	b.finalAssistantTurns[turnID] = struct{}{}
}

func (b *chatRuntimeEventBridge) handleAsyncTeamAssistantMessage(event runtimeevents.Event) bool {
	if b == nil || b.session == nil || event.Type != runtimechat.EventAssistantMessage {
		return false
	}
	if !shouldRenderInteractiveOutput(b.session) || !b.isPrimarySessionEvent(event) {
		return false
	}
	renderedSomething := false
	if rendered := b.renderAsyncTeamSummaryFallback(event); rendered.Line != "" && b.shouldRenderTimelineEvent(rendered) {
		b.emitTimelineEvent(rendered)
		renderedSomething = true
	}
	if response := b.asyncTeamAssistantResponse(event); response != "" {
		if b.renderResponse != nil {
			b.renderResponse(response)
		}
		renderedSomething = true
	}
	return renderedSomething
}

func (b *chatRuntimeEventBridge) renderReasoningFromAssistantMessage(event runtimeevents.Event, block *runtimetypes.ReasoningBlock) {
	if b == nil || block == nil {
		return
	}
	key := b.beginReasoningRenderRequest(event)
	if b.hasRenderedReasoningFinalFor(key) {
		return
	}
	if !chatReasoningOutputEnabled(b.session) {
		return
	}
	if !b.isActiveReasoningRequest(key) {
		// Scene correction is identity-aware and already applied. The legacy
		// coordinator exposes only one active band, so a late final for an older
		// request is acknowledged without touching the current request's band.
		b.markReasoningFinal(key)
		return
	}
	if b.session != nil && b.session.Interaction != nil && b.session.Interaction.UnifiedRendererEnabled() {
		// assistant.message was encoded before this compatibility callback. Its
		// embedded authoritative reasoning snapshot has already replaced and
		// finalized the existing Scene item in place. Only close coordinator
		// bookkeeping for a live stream; never replay body/chrome through the
		// timeline owner.
		if b.hasRenderedReasoningDeltaFor(key) && b.completeReasoning != nil {
			_ = b.completeReasoning(block)
		}
		b.markReasoningFinal(key)
		return
	}
	if b.hasRenderedReasoningDeltaFor(key) && !b.hasRenderedReasoningFinalFor(key) && b.completeReasoning != nil {
		if b.completeReasoning(block) {
			b.markReasoningFinal(key)
			return
		}
		// completeReasoning 失败（如 reasoning 已提前 reset/flush）：该内容
		// 已经以流式增量或 flush 完整渲染过，不得再走 timeline 完整渲染
		// 造成同一 reasoning 双份输出。
		if b.hasRenderedReasoningDeltaFor(key) {
			return
		}
	}
	rendered := chatReasoningTimelineEvent(strings.TrimSpace(event.TraceID), "", block)
	if rendered.Line == "" {
		return
	}
	if b.shouldRenderTimelineEvent(rendered) {
		b.emitTimelineEvent(rendered)
	}
	b.markReasoningFinal(key)
}

func (b *chatRuntimeEventBridge) shouldRenderTimelineEvent(rendered chatRuntimeTimelineEvent) bool {
	if b == nil || strings.TrimSpace(rendered.Line) == "" {
		return false
	}
	key := strings.TrimSpace(rendered.DedupKey)
	if key == "" {
		return true
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	if b.rendered == nil {
		b.rendered = make(map[string]struct{})
	}
	if _, exists := b.rendered[key]; exists {
		return false
	}
	b.rendered[key] = struct{}{}
	return true
}

func (b *chatRuntimeEventBridge) renderAsyncTeamSummaryFallback(event runtimeevents.Event) chatRuntimeTimelineEvent {
	if b == nil || b.session == nil || event.Type != runtimechat.EventAssistantMessage {
		return chatRuntimeTimelineEvent{}
	}
	if !b.matchesPrimarySessionID(event.SessionID) {
		return chatRuntimeTimelineEvent{}
	}
	ctx := snapshotChatRuntimeContext(b.session)
	if ctx.ActiveTeam == nil || strings.TrimSpace(ctx.ActiveTeam.TeamID) == "" {
		return chatRuntimeTimelineEvent{}
	}
	teamID := strings.TrimSpace(ctx.ActiveTeam.TeamID)
	if !b.hasRenderedTimelineKey("team.completed:"+teamID+":done") &&
		!b.hasRenderedTimelineKey("team.completed:"+teamID+":failed") &&
		!b.hasRenderedTimelineKey("team.completed:"+teamID+":partially_completed") &&
		!b.hasRenderedTimelineKey("team.completed:"+teamID+":canceled") &&
		!b.isTerminalTeam(teamID) {
		return chatRuntimeTimelineEvent{}
	}
	b.ensureTerminalTeamCompletedRendered(teamID)
	content := truncateChatRuntimeText(payloadStringValue(event.Payload["content"]), 200)
	if content == "" {
		return chatRuntimeTimelineEvent{}
	}
	return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
		Kind:   cell.TimelineTeam,
		Status: cell.StatusSuccess,
		Tag:    "[team summary]",
		Title:  teamID + " " + content,
	}, "team.summary:"+teamID)
}

func (b *chatRuntimeEventBridge) hasRenderedTimelineKey(key string) bool {
	if b == nil || strings.TrimSpace(key) == "" {
		return false
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	if b.rendered == nil {
		return false
	}
	_, exists := b.rendered[strings.TrimSpace(key)]
	return exists
}

func (b *chatRuntimeEventBridge) pendingApprovalForSession(sessionID string) *runtimechat.ApprovalRequest {
	if b == nil || b.session == nil || b.session.LocalRuntimeHost == nil || b.session.LocalRuntimeHost.SessionHub == nil {
		return nil
	}
	actor, err := b.session.LocalRuntimeHost.SessionHub.GetOrCreate(strings.TrimSpace(sessionID))
	if err != nil || actor == nil {
		return nil
	}
	return actor.PendingApproval()
}

func (b *chatRuntimeEventBridge) autoApprovalGrantKey(sessionID string, approval *runtimechat.ApprovalRequest) string {
	if approval == nil {
		return ""
	}
	if toolregistry.Canonical(approval.ToolName) == toolbroker.ToolTeamRunStart {
		// A real Team Run start is always one-shot; never admit it to the
		// command/session remembered-approval reuse mechanism.
		return ""
	}
	family := approvalGrantFamily(strings.TrimSpace(approval.ToolName), approval.ArgsJSON)
	if family == "" {
		return ""
	}
	scope := b.autoApprovalScope(sessionID)
	if scope == "" {
		return ""
	}
	return scope + "|" + family
}

func (b *chatRuntimeEventBridge) autoApprovalScope(sessionID string) string {
	if b == nil || b.session == nil {
		return ""
	}
	ctx := snapshotChatRuntimeContext(b.session)
	switch ctx.ApprovalReuseMode {
	case chatApprovalReuseSessionReadOnlyShell:
		if sid := strings.TrimSpace(sessionID); sid != "" {
			return "session:" + sid
		}
		return ""
	case chatApprovalReuseTeamReadOnlyShell:
		if ctx.ActiveTeam != nil {
			if teamID := strings.TrimSpace(ctx.ActiveTeam.TeamID); teamID != "" {
				return "team:" + teamID
			}
		}
		return ""
	default:
		return ""
	}
}

func (b *chatRuntimeEventBridge) hasApprovalGrant(key string) bool {
	if b == nil || strings.TrimSpace(key) == "" {
		return false
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	if b.approvalGrants == nil {
		return false
	}
	key = strings.TrimSpace(key)
	expiresAt, exists := b.approvalGrants[key]
	if !exists {
		return false
	}
	if !expiresAt.IsZero() && time.Now().UTC().After(expiresAt) {
		delete(b.approvalGrants, key)
		return false
	}
	return true
}

func (b *chatRuntimeEventBridge) rememberApprovalGrant(key string) {
	if b == nil || strings.TrimSpace(key) == "" {
		return
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	if b.approvalGrants == nil {
		b.approvalGrants = make(map[string]time.Time)
	}
	b.approvalGrants[strings.TrimSpace(key)] = time.Now().UTC().Add(chatApprovalGrantTTL)
}

func (b *chatRuntimeEventBridge) approvalGrantStatusLines(now time.Time) []string {
	if b == nil {
		return nil
	}
	now = now.UTC()
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	b.pruneApprovalGrantsLocked(now)
	if len(b.approvalGrants) == 0 {
		return nil
	}
	keys := make([]string, 0, len(b.approvalGrants))
	for key := range b.approvalGrants {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		expiresAt := b.approvalGrants[key]
		scope, family, _ := strings.Cut(key, "|")
		remaining := expiresAt.Sub(now)
		if remaining < 0 {
			remaining = 0
		}
		remaining = remaining.Round(time.Second)
		lines = append(lines, fmt.Sprintf(
			"  scope=%s family=%s expires_in=%s",
			approvalGrantScopeLabel(scope),
			firstNonEmptyChatValue(strings.TrimSpace(family), "unknown"),
			remaining,
		))
	}
	return lines
}

func (b *chatRuntimeEventBridge) clearApprovalGrants() int {
	if b == nil {
		return 0
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	count := len(b.approvalGrants)
	b.approvalGrants = nil
	return count
}

func (b *chatRuntimeEventBridge) nonInteractiveApprovalError(approval *runtimechat.ApprovalRequest) error {
	mode := chatRuntimePermissionModeLabel(b.session)
	toolName := "unknown"
	reason := ""
	if approval != nil {
		if name := strings.TrimSpace(approval.ToolName); name != "" {
			toolName = name
		}
		reason = strings.TrimSpace(approval.Reason)
	}

	parts := []string{
		fmt.Sprintf("非交互模式（--no-interactive）无法审批工具调用 tool=%s", toolName),
		fmt.Sprintf("permission-mode=%s", mode),
	}
	if reason != "" {
		parts = append(parts, fmt.Sprintf("reason=%s", truncateChatRuntimeText(reason, 160)))
	}
	parts = append(parts, "建议：纯文本问答使用 `aicli exec --disable-tools \"...\"`；信任当前工作区工具执行时使用 `aicli exec --yolo \"...\"`；需要人工确认时使用 `aicli chat`")
	return fmt.Errorf("%s", strings.Join(parts, "；"))
}

func (b *chatRuntimeEventBridge) nonInteractiveQuestionError(prompt string) error {
	parts := []string{
		"非交互模式（--no-interactive）无法回答运行时提问",
	}
	if prompt = strings.TrimSpace(prompt); prompt != "" {
		parts = append(parts, fmt.Sprintf("prompt=%s", truncateChatRuntimeText(prompt, 160)))
	}
	if b != nil {
		b.renderMu.Lock()
		reason := b.headlessQuestionErr
		b.renderMu.Unlock()
		if reason != "" {
			parts = append(parts, fmt.Sprintf("panel_error=%s", truncateChatRuntimeText(reason, 160)))
		}
	}
	parts = append(parts, "建议：把必要信息直接写进 exec 输入；纯文本问答使用 `aicli exec --disable-tools \"...\"`；需要交互追问时使用 `aicli chat`")
	return fmt.Errorf("%s", strings.Join(parts, "；"))
}

// answerQuestionHeadless routes an ask_user_question prompt through the
// headless question hook (ACP session/request_question). ok=false means the
// host has no usable panel, so the caller keeps the fail-closed behavior.
func (b *chatRuntimeEventBridge) answerQuestionHeadless(prompt string, suggestions []string, required bool) (string, bool) {
	if b == nil || b.askQuestionHeadless == nil {
		return "", false
	}
	answer, err := b.askQuestionHeadless(prompt, suggestions, required)
	if err != nil {
		b.renderMu.Lock()
		b.headlessQuestionErr = err.Error()
		b.renderMu.Unlock()
		return "", false
	}
	b.renderMu.Lock()
	b.headlessQuestionErr = ""
	b.renderMu.Unlock()
	return answer, true
}

func chatRuntimePermissionModeLabel(session *ChatSession) string {
	ctx := snapshotChatRuntimeContext(session)
	mode := strings.TrimSpace(string(ctx.PermissionMode))
	if mode == "" {
		return string(runtimepolicy.ModeDefault)
	}
	return mode
}

func (b *chatRuntimeEventBridge) maybeRenderPermissionModeHint(reason string) {
	if b == nil || b.session == nil || b.writeLine == nil {
		return
	}
	if strings.TrimSpace(reason) != "permission_mode_requires_approval" {
		return
	}
	ctx := snapshotChatRuntimeContext(b.session)
	b.renderMu.Lock()
	if b.permissionHintShown {
		b.renderMu.Unlock()
		return
	}
	b.permissionHintShown = true
	b.renderMu.Unlock()

	mode := strings.TrimSpace(string(ctx.PermissionMode))
	if mode == "" {
		mode = string(runtimepolicy.ModeDefault)
	}
	b.renderLocalApprovalSupplement(fmt.Sprintf(
		"[tip] 当前 permission-mode=%s。若你信任当前会话，可用 --yolo（等价于 --permission-mode bypass_permissions）关闭审批；--approval-reuse=%s 可减少重复只读审批（shell/网络搜索等）。",
		mode,
		formatChatApprovalReuseMode(ctx.ApprovalReuseMode),
	))
}

func (b *chatRuntimeEventBridge) approvalPromptHint(sessionID string, approval *runtimechat.ApprovalRequest) string {
	if b == nil || b.session == nil || approval == nil {
		return ""
	}
	ctx := snapshotChatRuntimeContext(b.session)
	if ctx.ApprovalReuseMode == chatApprovalReuseOff {
		return ""
	}
	scope := b.autoApprovalScope(sessionID)
	if scope == "" {
		if ctx.ApprovalReuseMode == chatApprovalReuseTeamReadOnlyShell {
			return "[tip] 当前没有 active team，team_readonly_shell 不会缓存这次审批。"
		}
		return ""
	}
	family := approvalGrantFamily(strings.TrimSpace(approval.ToolName), approval.ArgsJSON)
	switch family {
	case "readonly_shell":
		return fmt.Sprintf("[tip] 本次命令属于 readonly_shell；%s 里还没有该家族的审批缓存，所以这次仍需审批。", approvalGrantScopeLabel(scope))
	case "approved_shell":
		return fmt.Sprintf("[tip] 本次命令属于 approved_shell；首次仍需审批，后续同一%s内的同家族命令可自动复用。", approvalGrantScopeLabel(scope))
	case "readonly_network":
		return fmt.Sprintf("[tip] 本次命令属于 readonly_network；%s 里还没有该家族的审批缓存，所以这次仍需审批。", approvalGrantScopeLabel(scope))
	}

	if details := approvalGrantExclusionReason(strings.TrimSpace(approval.ToolName), approval.ArgsJSON); details != "" {
		return "[tip] " + details
	}
	return ""
}

func approvalGrantScopeLabel(scope string) string {
	scope = strings.TrimSpace(scope)
	switch {
	case strings.HasPrefix(scope, "session:"):
		return "当前会话"
	case strings.HasPrefix(scope, "team:"):
		return "当前 team"
	default:
		return "当前作用域"
	}
}

func approvalGrantExclusionReason(toolName string, argsJSON json.RawMessage) string {
	normalized := strings.ToLower(strings.TrimSpace(toolName))
	if normalized == "" {
		return ""
	}
	if runtimepolicy.IsWriteLikeToolName(normalized) {
		return "本次工具属于写操作，不参与 approval-reuse。"
	}
	if !runtimepolicy.IsShellLikeToolName(normalized) || len(argsJSON) == 0 {
		return ""
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(argsJSON, &payload); err != nil {
		return ""
	}
	if mutated := extractApprovalStringSlice(payload["mutated_paths"]); len(mutated) > 0 {
		return "本次命令声明了 mutated_paths，按写操作处理，不参与 approval-reuse。"
	}
	command := payloadStringValue(payload["command"])
	if command != "" && isDangerousShellCommand(command) {
		return "本次 shell 命令包含写入或外部副作用风险，不参与 approval-reuse。"
	}
	return ""
}

func (b *chatRuntimeEventBridge) pruneApprovalGrantsLocked(now time.Time) {
	if b == nil || b.approvalGrants == nil {
		return
	}
	for key, expiresAt := range b.approvalGrants {
		if !expiresAt.IsZero() && now.After(expiresAt) {
			delete(b.approvalGrants, key)
		}
	}
}

func normalizeRenderedAssistantContent(content string) string {
	content = sanitizeInteractiveAsyncTeamLaunchResponse(content)
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")
	return strings.TrimSpace(content)
}

func (b *chatRuntimeEventBridge) markAssistantDeltaRendered(delta string) {
	if b == nil {
		return
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	b.renderedAssistantDelta = true
	b.renderedAssistantDeltaFinalized = false
	b.renderedAssistantDeltaContent.WriteString(delta)
}

func (b *chatRuntimeEventBridge) markAssistantDeltaFinalized() {
	if b == nil {
		return
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	b.renderedAssistantDeltaFinalized = true
	normalized := normalizeRenderedAssistantContent(b.renderedAssistantDeltaContent.String())
	b.renderedAssistantDeltaDigest, b.renderedAssistantDeltaLength = digestRenderedAssistantContent(normalized)
	b.renderedAssistantDeltaContent = strings.Builder{}
}

func (b *chatRuntimeEventBridge) hasFinalizedAssistantDelta() bool {
	if b == nil {
		return false
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	return b.renderedAssistantDeltaFinalized
}

func (b *chatRuntimeEventBridge) markAssistantFinalRendered(content string) {
	if b == nil {
		return
	}
	normalized := normalizeRenderedAssistantContent(content)
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	b.renderedAssistantFinal = true
	if normalized != "" {
		b.renderedAssistantFinalDigest, b.renderedAssistantFinalLength = digestRenderedAssistantContent(normalized)
		b.renderedAssistantDeltaContent = strings.Builder{}
	}
}

func (b *chatRuntimeEventBridge) hasRenderedAssistantContent(content string) bool {
	if b == nil {
		return false
	}
	normalized := normalizeRenderedAssistantContent(content)
	if normalized == "" {
		return false
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	digest, length := digestRenderedAssistantContent(normalized)
	if b.renderedAssistantFinalLength == length && b.renderedAssistantFinalDigest == digest {
		return true
	}
	if b.renderedAssistantDeltaFinalized && b.renderedAssistantDeltaLength == length && b.renderedAssistantDeltaDigest == digest {
		return true
	}
	return false
}

func digestRenderedAssistantContent(content string) ([sha256.Size]byte, int) {
	if content == "" {
		return [sha256.Size]byte{}, 0
	}
	return sha256.Sum256([]byte(content)), len(content)
}

func (b *chatRuntimeEventBridge) HasRenderedAssistantDelta() bool {
	if b == nil {
		return false
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	return b.renderedAssistantDelta
}

func (b *chatRuntimeEventBridge) HasRenderedAssistantFinal() bool {
	if b == nil {
		return false
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	return b.renderedAssistantFinal
}

func (b *chatRuntimeEventBridge) MarkAssistantFinalRendered() {
	b.markAssistantFinalRendered("")
}

func (b *chatRuntimeEventBridge) MarkAssistantFinalResponseRendered(content string) {
	if b == nil {
		return
	}
	b.renderMu.Lock()
	if turnID := strings.TrimSpace(b.executorTurnID); turnID != "" {
		if b.finalAssistantTurns == nil {
			b.finalAssistantTurns = make(map[string]struct{})
		}
		b.finalAssistantTurns[turnID] = struct{}{}
	}
	b.renderMu.Unlock()
	b.markAssistantFinalRendered(content)
}

func (b *chatRuntimeEventBridge) HasRenderedAssistantFinalResponse(content string) bool {
	if b.HasCommittedExecutorTurnFinal() {
		return true
	}
	return b.hasRenderedAssistantContent(content)
}

// BindExecutorTurn associates the string returned by the actor executor with
// the same durable turn ID carried by assistant_message.
func (b *chatRuntimeEventBridge) BindExecutorTurn(turnID string) {
	if b == nil {
		return
	}
	turnID = strings.TrimSpace(turnID)
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	b.executorTurnID = turnID
	if turnID == "" || b.activeTurnID != "" || !b.runActive {
		return
	}
	if _, retired := b.retiredTurnIDs[turnID]; !retired {
		b.activeTurnID = turnID
	}
}

func (b *chatRuntimeEventBridge) HasCommittedExecutorTurnFinal() bool {
	if b == nil {
		return false
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	turnID := strings.TrimSpace(b.executorTurnID)
	if turnID == "" {
		return false
	}
	_, committed := b.finalAssistantTurns[turnID]
	return committed
}

// reasoningRenderRequestIdentity joins the event shapes emitted for one model
// response. Streaming reasoning can be step-scoped while assistant.message can
// omit step and retain only stream/request or logical-turn identity.
type reasoningRenderRequestIdentity struct {
	scopes    []string
	step      string
	streamID  string
	requestID string
}

func reasoningRenderIdentityFromEvent(event runtimeevents.Event) reasoningRenderRequestIdentity {
	id := reasoningRenderRequestIdentity{}
	if event.Payload == nil {
		return id
	}
	id.step = strings.TrimSpace(payloadStringValue(event.Payload["step"]))
	id.streamID = strings.TrimSpace(payloadStringValue(event.Payload["stream_id"]))
	id.requestID = strings.TrimSpace(payloadStringValue(event.Payload["llm_request_id"]))
	for _, raw := range []string{
		payloadStringValue(event.Payload["turn_id"]),
		payloadStringValue(event.Payload["logical_turn_id"]),
		payloadStringValue(event.Payload["trace_id"]),
		event.TraceID,
	} {
		value := strings.TrimSpace(raw)
		if value == "" {
			continue
		}
		seen := false
		for _, existing := range id.scopes {
			if existing == value {
				seen = true
				break
			}
		}
		if !seen {
			id.scopes = append(id.scopes, value)
		}
	}
	return id
}

func (id reasoningRenderRequestIdentity) strongAliases() []string {
	aliases := make([]string, 0, 2)
	if id.streamID != "" {
		aliases = append(aliases, "stream:"+id.streamID)
	}
	if id.requestID != "" {
		aliases = append(aliases, "request:"+id.requestID)
	}
	return aliases
}

func (id reasoningRenderRequestIdentity) stepAliases() []string {
	if id.step == "" {
		return nil
	}
	aliases := make([]string, 0, len(id.scopes))
	for _, scope := range id.scopes {
		aliases = append(aliases, "step:"+scope+"/"+id.step)
	}
	return aliases
}

// beginReasoningRenderRequest returns the canonical compatibility-render key
// for this exact response. State is retained per request rather than reset when
// another request appears, so a late event for A cannot reopen or overwrite the
// live state for B.
func (b *chatRuntimeEventBridge) beginReasoningRenderRequest(event runtimeevents.Event) string {
	if b == nil {
		return ""
	}
	id := reasoningRenderIdentityFromEvent(event)
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	if b.reasoningRenderStates == nil {
		b.reasoningRenderStates = make(map[string]*chatReasoningRenderState)
	}
	if b.reasoningRequestAliases == nil {
		b.reasoningRequestAliases = make(map[string]string)
	}
	if b.reasoningLatestByScope == nil {
		b.reasoningLatestByScope = make(map[string]string)
	}

	lookup := func(aliases []string) string {
		for _, alias := range aliases {
			if key := b.reasoningRequestAliases[alias]; key != "" {
				return key
			}
		}
		return ""
	}
	strongAliases := id.strongAliases()
	stepAliases := id.stepAliases()
	strongKey := lookup(strongAliases)
	stepKey := lookup(stepAliases)
	hasStrongConflict := func(key string) bool {
		if key == "" {
			return false
		}
		for alias, mapped := range b.reasoningRequestAliases {
			if mapped != key {
				continue
			}
			switch {
			case id.streamID != "" && strings.HasPrefix(alias, "stream:") && alias != "stream:"+id.streamID:
				return true
			case id.requestID != "" && strings.HasPrefix(alias, "request:") && alias != "request:"+id.requestID:
				return true
			}
		}
		return false
	}

	key := strongKey
	if key == "" && stepKey != "" {
		// A fresh transport identity for an already-final step is a retry/new
		// response, not a continuation of the terminal compatibility stream.
		if len(strongAliases) > 0 {
			if prior := b.reasoningRenderStates[stepKey]; hasStrongConflict(stepKey) ||
				(prior != nil && prior.renderedFinal) {
				key = strongAliases[0]
			} else {
				key = stepKey
			}
		} else {
			key = stepKey
		}
	}
	if key == "" && id.step == "" {
		for _, scope := range id.scopes {
			if latest := b.reasoningLatestByScope[scope]; latest != "" {
				key = latest
				break
			}
		}
	}
	if key == "" {
		switch {
		case len(stepAliases) > 0:
			key = stepAliases[0]
		case len(strongAliases) > 0:
			key = strongAliases[0]
		case len(id.scopes) > 0:
			key = "scope:" + id.scopes[0]
		default:
			key = "\x00anonymous-reasoning-request"
		}
	}

	state, existed := b.reasoningRenderStates[key]
	if !existed {
		state = &chatReasoningRenderState{}
		b.reasoningRenderStates[key] = state
	}
	for _, alias := range strongAliases {
		if current := b.reasoningRequestAliases[alias]; current == "" || current == key {
			b.reasoningRequestAliases[alias] = key
		}
	}
	for _, alias := range stepAliases {
		current := b.reasoningRequestAliases[alias]
		if current == "" || current == key ||
			(!existed && (hasStrongConflict(current) ||
				(b.reasoningRenderStates[current] != nil && b.reasoningRenderStates[current].renderedFinal))) {
			b.reasoningRequestAliases[alias] = key
		}
	}

	// A newly discovered request becomes live. Merely receiving a late event
	// for an already-known non-active request must not steal the coordinator
	// stream from the newer active request.
	if b.activeReasoningRequestKey == "" || !existed {
		b.activeReasoningRequestKey = key
	}
	if b.activeReasoningRequestKey == key {
		for _, scope := range id.scopes {
			b.reasoningLatestByScope[scope] = key
		}
	}
	return key
}

func (b *chatRuntimeEventBridge) reasoningRenderState(key string) (delta, final, active bool) {
	if b == nil || key == "" {
		return false, false, false
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	state := b.reasoningRenderStates[key]
	if state == nil {
		return false, false, b.activeReasoningRequestKey == key
	}
	return state.renderedDelta, state.renderedFinal, b.activeReasoningRequestKey == key
}

func (b *chatRuntimeEventBridge) markReasoningDelta(key string) {
	if b == nil || key == "" {
		return
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	if b.reasoningRenderStates == nil {
		b.reasoningRenderStates = make(map[string]*chatReasoningRenderState)
	}
	state := b.reasoningRenderStates[key]
	if state == nil {
		state = &chatReasoningRenderState{}
		b.reasoningRenderStates[key] = state
	}
	state.renderedDelta = true
}

// acceptReasoningAppendSequence is the compatibility-render retransmission and
// ordering fence. The authoritative encoder independently owns canonical
// content; this guard prevents the one live terminal band from printing the
// same request/stream/sequence twice or rendering an out-of-order gap. A final
// snapshot later reconciles any dropped gap in place.
func (b *chatRuntimeEventBridge) acceptReasoningAppendSequence(key string, event runtimeevents.Event) bool {
	if b == nil || key == "" {
		return false
	}
	sequence, hasSequence := assistantEventSequence(event)
	if !hasSequence || sequence == 0 {
		return true // legacy events have no transport identity to fence
	}
	first := sequence
	if coalescedFrom, ok := streamCoalescedFrom(event); ok && coalescedFrom > 0 {
		first = coalescedFrom
	}
	if first > sequence {
		return false
	}

	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	if b.reasoningRenderStates == nil {
		b.reasoningRenderStates = make(map[string]*chatReasoningRenderState)
	}
	state := b.reasoningRenderStates[key]
	if state == nil {
		state = &chatReasoningRenderState{}
		b.reasoningRenderStates[key] = state
	}
	if state.lastSequence == 0 {
		if first != 1 {
			return false
		}
	} else if first != state.lastSequence+1 {
		return false
	}
	state.lastSequence = sequence
	return true
}

func (b *chatRuntimeEventBridge) markReasoningFinal(key string) {
	if b == nil || key == "" {
		return
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	if b.reasoningRenderStates == nil {
		b.reasoningRenderStates = make(map[string]*chatReasoningRenderState)
	}
	state := b.reasoningRenderStates[key]
	if state == nil {
		state = &chatReasoningRenderState{}
		b.reasoningRenderStates[key] = state
	}
	state.renderedFinal = true
}

func (b *chatRuntimeEventBridge) activeReasoningRenderKey() string {
	if b == nil {
		return ""
	}
	b.renderMu.Lock()
	defer b.renderMu.Unlock()
	return b.activeReasoningRequestKey
}

func (b *chatRuntimeEventBridge) hasRenderedReasoningDeltaFor(key string) bool {
	delta, _, _ := b.reasoningRenderState(key)
	return delta
}

func (b *chatRuntimeEventBridge) hasRenderedReasoningFinalFor(key string) bool {
	_, final, _ := b.reasoningRenderState(key)
	return final
}

func (b *chatRuntimeEventBridge) isActiveReasoningRequest(key string) bool {
	_, _, active := b.reasoningRenderState(key)
	return active
}

func (b *chatRuntimeEventBridge) hasRenderedReasoningDelta() bool {
	return b.hasRenderedReasoningDeltaFor(b.activeReasoningRenderKey())
}

func (b *chatRuntimeEventBridge) hasRenderedReasoningFinal() bool {
	return b.hasRenderedReasoningFinalFor(b.activeReasoningRenderKey())
}

func (b *chatRuntimeEventBridge) isPrimarySessionEvent(event runtimeevents.Event) bool {
	if b == nil {
		return false
	}
	return b.matchesPrimarySessionID(event.SessionID)
}

// isForeignSessionContentEvent 判定事件是否是"别的会话（子代理/子会话）的内容"，
// 这些内容绝不能出现在父会话的输出面（ACP agent_message_chunk /
// agent_thought_chunk、exec JSONL、Scene/事件日志/replay）上。
//
// 背景：子代理与父代理共用同一条 EventBus（internal/agent/child_factory.go
// 的 childAgent.SetEventBus(parent.GetEventBus())），而本桥以
// Subscribe("", b.Handle) 订阅全总线，因此父会话桥会收到每个子会话的
// assistant.delta / assistant.reasoning / tool.* 流。多数渲染入口已经用
// isPrimarySessionEvent 自我守卫，但 headless（ACP/exec）桥与 Scene/事件日志
// 数据面没有，导致子代理正文/思考被当作父回合输出（串流）。
//
// 例外：跨会话的控制面投影必须继续放行——team/task 生命周期、mailbox 投递、
// subagent 终态（含 subagent.progress 镜像，其 SessionID 已归父会话）以及
// 子会话 session_end（父侧 TitleNotifier 需要按会话清理工具行）。
func (b *chatRuntimeEventBridge) isForeignSessionContentEvent(event runtimeevents.Event) bool {
	if b == nil {
		return false
	}
	if isCriticalSubagentLifecycleEvent(event.Type) && payloadBoolValue(event.Payload, "replayed") {
		// Recovery replay is bookkeeping, not a new terminal transition. It may
		// be current-tree or foreign-tree; neither should be re-rendered.
		return true
	}
	sessionID := strings.TrimSpace(event.SessionID)
	// 桥尚未绑定主会话身份时（纯 Scene/编码器单测、启动早期）没有可比对的
	// 归属，保持旧行为放行，避免把无法判定的事件当成外部会话内容丢弃。
	if sessionID == "" || b.primaryRuntimeSessionID() == "" || b.matchesPrimarySessionID(sessionID) {
		return false
	}
	if isTeamLifecycleRuntimeEvent(event.Type) ||
		event.Type == runtimechat.EventMailboxReceived {
		return false
	}
	if isCriticalSubagentLifecycleEvent(event.Type) {
		// Batch/completion control-plane events may legitimately originate from
		// a child session, but they must still belong to this parent tree. A
		// global replay (or a buggy emitter) from another session carries that
		// other parent_session_id; keep it out of this session's timeline and
		// runtime-events journal.
		parentSessionID := strings.TrimSpace(payloadStringValue(event.Payload["parent_session_id"]))
		if parentSessionID != "" && !b.matchesPrimarySessionID(parentSessionID) {
			return true
		}
		return false
	}
	switch strings.ToLower(strings.TrimSpace(event.Type)) {
	case "subagent.progress", "agent.reclaimed",
		runtimechat.EventSessionEnd, runtimechat.EventSessionInterrupted:
		return false
	}
	return true
}

// setPrimarySessionID updates the event bridge's immutable routing identity
// when the mutable ChatSession runtime projection is replaced. Runtime events
// are processed asynchronously, so they must never read RuntimeSession
// directly while a command is restoring or switching the session.
func (b *chatRuntimeEventBridge) setPrimarySessionID(sessionID string) {
	if b == nil {
		return
	}
	b.primarySessionMu.Lock()
	previous := b.primarySessionID
	b.primarySessionID = strings.TrimSpace(sessionID)
	if previous != b.primarySessionID {
		b.compactEchoWindow = 0
	}
	if previous != b.primarySessionID && b.session != nil && b.session.TitleNotifier != nil {
		b.session.TitleNotifier.setMailboxWaiting("", false)
	}
	b.primarySessionMu.Unlock()
}

func (b *chatRuntimeEventBridge) matchesPrimarySessionID(sessionID string) bool {
	if b == nil {
		return false
	}
	b.primarySessionMu.RLock()
	primarySessionID := b.primarySessionID
	b.primarySessionMu.RUnlock()
	return primarySessionID != "" && strings.TrimSpace(sessionID) == primarySessionID
}

func (b *chatRuntimeEventBridge) primaryRuntimeSessionID() string {
	if b == nil {
		return ""
	}
	b.primarySessionMu.RLock()
	primarySessionID := b.primarySessionID
	b.primarySessionMu.RUnlock()
	return primarySessionID
}

func isTeamLifecycleRuntimeEvent(eventType string) bool {
	eventType = strings.TrimSpace(eventType)
	return strings.HasPrefix(eventType, "team.") || strings.HasPrefix(eventType, "task.")
}

func isTaskRouteResolvedRuntimeEvent(eventType string) bool {
	return strings.EqualFold(strings.TrimSpace(eventType), team.TaskRouteResolvedEvent)
}

func (b *chatRuntimeEventBridge) shouldAcceptTeamLifecycleRuntimeEvent(event runtimeevents.Event) bool {
	if b == nil {
		return false
	}
	if b.isPrimarySessionEvent(event) {
		return true
	}
	if !isTaskRouteResolvedRuntimeEvent(event.Type) {
		return false
	}
	if b.session == nil {
		return false
	}
	ctx := snapshotChatRuntimeContext(b.session)
	if ctx.ActiveTeam == nil {
		return false
	}
	activeTeamID := strings.TrimSpace(ctx.ActiveTeam.TeamID)
	eventTeamID := strings.TrimSpace(payloadStringValue(event.Payload["team_id"]))
	return activeTeamID != "" && eventTeamID == activeTeamID
}

func (b *chatRuntimeEventBridge) isTerminalTeam(teamID string) bool {
	if b == nil || b.session == nil || b.session.LocalRuntimeHost == nil || b.session.LocalRuntimeHost.TeamStore == nil {
		return false
	}
	record, err := b.session.LocalRuntimeHost.TeamStore.GetRun(context.Background(), strings.TrimSpace(teamID))
	if err != nil || record == nil {
		return false
	}
	return team.IsTerminalRunStatus(record.Status)
}

// ensureTerminalTeamCompletedRendered closes a transport reordering gap: an
// assistant summary can arrive before the team.completed lifecycle callback is
// rendered. When the durable team is already terminal, emit the completed row
// first so the user-visible order (completed -> summary) is stable.
func (b *chatRuntimeEventBridge) ensureTerminalTeamCompletedRendered(teamID string) {
	if b == nil || b.session == nil || b.session.LocalRuntimeHost == nil || b.session.LocalRuntimeHost.TeamStore == nil {
		return
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return
	}
	record, err := b.session.LocalRuntimeHost.TeamStore.GetRun(context.Background(), teamID)
	if err != nil || record == nil || !team.IsTerminalRunStatus(record.Status) {
		return
	}
	status := strings.TrimSpace(string(record.Status))
	if status == "" {
		status = "done"
	}
	rendered := renderChatRuntimeTimelineEvent(runtimeevents.Event{
		Type: "team.completed",
		Payload: map[string]interface{}{
			"team_id": teamID,
			"status":  status,
		},
	})
	if b.shouldRenderTimelineEvent(rendered) {
		b.emitTimelineEvent(rendered)
	}
}

func (b *chatRuntimeEventBridge) asyncTeamAssistantResponse(event runtimeevents.Event) string {
	if b == nil || b.session == nil || event.Type != runtimechat.EventAssistantMessage {
		return ""
	}
	if !b.matchesPrimarySessionID(event.SessionID) {
		return ""
	}
	ctx := snapshotChatRuntimeContext(b.session)
	if ctx.ActiveTeam == nil || strings.TrimSpace(ctx.ActiveTeam.TeamID) == "" {
		return ""
	}
	teamID := strings.TrimSpace(ctx.ActiveTeam.TeamID)
	if !b.hasRenderedTimelineKey("team.completed:"+teamID+":done") &&
		!b.hasRenderedTimelineKey("team.completed:"+teamID+":failed") &&
		!b.hasRenderedTimelineKey("team.completed:"+teamID+":partially_completed") &&
		!b.hasRenderedTimelineKey("team.completed:"+teamID+":canceled") &&
		!b.isTerminalTeam(teamID) {
		return ""
	}
	b.ensureTerminalTeamCompletedRendered(teamID)
	content := strings.TrimSpace(payloadStringValue(event.Payload["content"]))
	if content == "" {
		return ""
	}
	key := "team.async_response:" + teamID
	if b.hasRenderedTimelineKey(key) {
		return ""
	}
	b.renderMu.Lock()
	if b.rendered == nil {
		b.rendered = make(map[string]struct{})
	}
	b.rendered[key] = struct{}{}
	b.renderMu.Unlock()
	b.markAssistantFinalRendered(content)
	return content
}

func (b *chatRuntimeEventBridge) writePromptIfIdle() {
	if b == nil || b.writePrompt == nil || b.session == nil {
		return
	}
	b.renderMu.Lock()
	runActive := b.runActive
	b.renderMu.Unlock()
	if runActive {
		return
	}
	if !shouldDisplayInteractivePrompt(b.session) {
		return
	}
	if sessionID := b.primaryRuntimeSessionID(); sessionID != "" && b.session.LocalRuntimeHost != nil && b.session.LocalRuntimeHost.RuntimeStore != nil {
		state, err := b.session.LocalRuntimeHost.RuntimeStore.LoadState(context.Background(), sessionID)
		if err == nil && state != nil && state.Status != runtimechat.SessionIdle {
			return
		}
	}
	if b.session.Interaction != nil {
		b.session.Interaction.SchedulePromptRedraw()
		return
	}
	b.writePrompt()
}

func (b *chatRuntimeEventBridge) lookupActor(sessionID string) (*runtimechat.SessionActor, error) {
	if b == nil || b.session == nil || b.session.LocalRuntimeHost == nil || b.session.LocalRuntimeHost.SessionHub == nil {
		return nil, fmt.Errorf("session hub not configured")
	}
	return b.session.LocalRuntimeHost.SessionHub.GetOrCreate(strings.TrimSpace(sessionID))
}

// approvalStillPending 报告指定审批是否仍在 actor 中等待处理。当无法确认时
// （actor 不可用等）返回 true，保持原有询问行为，避免误跳过导致死锁。
func (b *chatRuntimeEventBridge) approvalStillPending(sessionID, requestID string) bool {
	if strings.TrimSpace(requestID) == "" {
		return true
	}
	actor, err := b.lookupActor(sessionID)
	if err != nil || actor == nil {
		return true
	}
	state := actor.StateForInspection()
	if state == nil {
		// 状态快照不可用：无法确认，保持询问行为，避免误跳过导致死锁。
		return true
	}
	// 只有 actor 里仍挂着同一个审批才算 pending。PendingApproval==nil 表示
	// 已被其它入口（如 web client）解决；挂着别的审批表示本事件已陈旧——
	// 两者都必须返回 false，否则哨兵重试循环会在答案已经送达后重新挂起
	// 读取（TUI 永久堵塞，2026-10-12 现场）。
	return state.PendingApproval != nil && state.PendingApproval.ID == requestID
}

// questionStillPending 报告指定问题是否仍在 actor 中等待回答。当无法确认时
// 返回 true，保持原有询问行为。
func (b *chatRuntimeEventBridge) questionStillPending(sessionID, questionID string) bool {
	if strings.TrimSpace(questionID) == "" {
		return true
	}
	actor, err := b.lookupActor(sessionID)
	if err != nil || actor == nil {
		return true
	}
	state := actor.StateForInspection()
	if state == nil {
		// 状态快照不可用：无法确认，保持询问行为，避免误跳过导致死锁。
		return true
	}
	// 与 approvalStillPending 同口径：PendingQuestion==nil（已被其它入口回答）
	// 或挂着别的提问（事件陈旧）都必须返回 false。
	return state.PendingQuestion != nil && state.PendingQuestion.ID == questionID
}

// resolveApproval routes an approval decision (plus the optional §4.8
// free-text rejection reason and remember scope) to the server hook when one is
// installed, and otherwise to the local session actor through
// ApproveToolWithDecision so neither field is lost on the local path.
//
// The scope is forwarded verbatim (lower-cased); eligibility is not
// re-implemented here: the actor/engine coerce unknown scopes to once and
// refuse to remember dangerous tools, so a host cannot widen permissions by
// asking for a bigger scope than the ask allows.
func (b *chatRuntimeEventBridge) resolveApproval(ctx context.Context, sessionID, requestID string, allow bool, feedback, rememberScope string) error {
	if b == nil {
		return nil
	}
	feedback = strings.TrimSpace(feedback)
	rememberScope = strings.ToLower(strings.TrimSpace(rememberScope))
	if b.approveTool != nil {
		return b.approveTool(ctx, sessionID, requestID, allow, feedback, rememberScope)
	}
	// A recovered local actor may replay an approved tool after the original
	// chat turn's request context is gone. Rebind only the CLI's fixed local
	// product principal; runtime-server approvals derive identity from the
	// authenticated approval request in their host adapter.
	if b.session != nil && b.session.LocalRuntimeHost != nil {
		ctx = team.WithProductIdentity(ctx, team.ProductIdentity{
			OwnerID:     localChatTeamOwnerID,
			WorkspaceID: localChatTeamWorkspaceID,
		})
	}
	actor, err := b.lookupActor(sessionID)
	if err != nil {
		return err
	}
	approvalCtx := ctx
	if allow {
		pending := actor.PendingApproval()
		if pending != nil &&
			strings.TrimSpace(pending.ID) == strings.TrimSpace(requestID) &&
			toolregistry.Canonical(pending.ToolName) == toolbroker.ToolTeamRunStart {
			// The local CLI is the durable approval actor for this fixed
			// single-user host. Bind the marker to this exact pending request;
			// the broker consumes it atomically for one execution only.
			approvalCtx = team.WithTeamRunStartApproval(approvalCtx)
		}
	}
	return actor.ApproveToolWithDecision(approvalCtx, requestID, runtimechat.ApproveToolDecision{
		Allow:         allow,
		Feedback:      feedback,
		RememberScope: rememberScope,
	})
}

func (b *chatRuntimeEventBridge) renderApprovalDecision(approval *runtimechat.ApprovalRequest, allowed bool) {
	if b == nil || approval == nil {
		return
	}
	status := "denied"
	if allowed {
		status = "approved"
	}
	toolName := strings.TrimSpace(approval.ToolName)
	if toolName == "" {
		toolName = "tool"
	}
	b.renderLocalApprovalSupplement(fmt.Sprintf("[approval] %s: %s", status, toolName))
}

// renderLocalApprovalSupplement is for visible local consequences of a
// runtime approval that have no distinct runtime event source: permission
// guidance, reuse hints, and the locally chosen decision. It must not use
// RenderAsyncLine because the request event has already been encoded.
func (b *chatRuntimeEventBridge) renderLocalApprovalSupplement(line string) {
	if b == nil || strings.TrimSpace(line) == "" {
		return
	}
	if b.session != nil && b.session.Interaction != nil && !b.session.NoInteractive && !b.session.JSONOutput {
		b.session.Interaction.RenderLocalSupplement(line)
		return
	}
	if b.writeLine != nil {
		b.writeLine(line)
	}
}

func (b *chatRuntimeEventBridge) resolveQuestion(ctx context.Context, sessionID, questionID, answer string) error {
	if b == nil {
		return nil
	}
	if b.answerQuestion != nil {
		return b.answerQuestion(ctx, sessionID, questionID, answer)
	}
	actor, err := b.lookupActor(sessionID)
	if err != nil {
		return err
	}
	return actor.AnswerQuestion(ctx, questionID, answer)
}

// failQuestionRun 是必答问题“无人回答”时的失败关闭动作：让挂起的
// ask_user_question 以 cause 失败结束（工具调用失败，而不是回答），run 继续
// 以错误收尾，而不是把伪造的空答案交给模型（2026-10-17 真机：question_asked
// 后 75ms 即被空串 resolve，用户从未作答）。actor 不在本机（无 SessionHub）
// 时尽力而为：至少 run error 已记录原因。
func (b *chatRuntimeEventBridge) failQuestionRun(sessionID, questionID string, cause error) {
	if b == nil {
		return
	}
	actor, err := b.lookupActor(sessionID)
	if err != nil || actor == nil {
		if err != nil {
			b.setRunError(err)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := actor.FailQuestion(ctx, questionID, cause); err != nil {
		b.setRunError(err)
	}
}

func (b *chatRuntimeEventBridge) setRunError(err error) {
	if b == nil || err == nil {
		return
	}
	b.runMu.Lock()
	defer b.runMu.Unlock()
	if b.runErr == nil {
		b.runErr = err
	}
}

type chatRuntimeTimelineEvent struct {
	Line      string
	DedupKey  string
	DebugOnly bool
	Timeline  *cell.TimelineEvent
	Document  *render.Document
}

func typedChatRuntimeTimelineEvent(event cell.TimelineEvent, dedupKey string) chatRuntimeTimelineEvent {
	doc := event.Document()
	return chatRuntimeTimelineEvent{
		Line:     event.FormatPlain(),
		DedupKey: dedupKey,
		Timeline: &event,
		Document: &doc,
	}
}

func documentedChatRuntimeTimelineEvent(doc render.Document, dedupKey string) chatRuntimeTimelineEvent {
	return chatRuntimeTimelineEvent{
		Line:     render.PlainBackend{}.Render(doc),
		DedupKey: dedupKey,
		Document: &doc,
	}
}

func chatToolCompletedTimelineEvent(line string, dedupKeys ...string) chatRuntimeTimelineEvent {
	line = strings.TrimRight(strings.ReplaceAll(line, "\r\n", "\n"), "\n")
	if strings.TrimSpace(line) == "" {
		return chatRuntimeTimelineEvent{}
	}
	dedupKey := ""
	if len(dedupKeys) > 0 {
		dedupKey = strings.TrimSpace(dedupKeys[0])
	}
	// Edited and read-only Diff supplements have a dedicated structured renderer.
	// Keep this compatibility envelope until the tool result carries FileDiff.
	if len(uidiff.ParseSupplementBlocks(line)) > 0 {
		return chatRuntimeTimelineEvent{Line: line, DedupKey: dedupKey}
	}
	lines := strings.Split(line, "\n")
	title := strings.TrimPrefix(lines[0], "• ")
	if title == lines[0] {
		return chatRuntimeTimelineEvent{Line: line, DedupKey: dedupKey}
	}
	status := cell.StatusSuccess
	if strings.HasPrefix(title, "Failed ") {
		status = cell.StatusError
	}
	return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
		Kind:               cell.TimelineTool,
		Status:             status,
		Marker:             "• ",
		SuppressKindPrefix: true,
		Title:              title,
		Details:            lines[1:],
	}, dedupKey)
}

func isRuntimeToolRequestedEventType(eventType string) bool {
	return eventType == "tool.requested" || eventType == runtimechat.EventToolStarted
}

func (b *chatRuntimeEventBridge) emitTimelineEvent(rendered chatRuntimeTimelineEvent) {
	if b == nil || strings.TrimSpace(rendered.Line) == "" {
		return
	}
	if rendered.Document != nil && b.writeDocument != nil && b.writeDocument(*rendered.Document) {
		return
	}
	if b.writeLine != nil {
		b.writeLine(rendered.Line)
	}
}

func renderChatRuntimeTimelineEvent(event runtimeevents.Event) chatRuntimeTimelineEvent {
	teamID := payloadStringValue(event.Payload["team_id"])
	switch event.Type {
	case runtimechat.EventLLMRequestStarted, "llm.request.started":
		return chatRuntimeTimelineEvent{}
	case runtimechat.EventLLMRequestFinished, "llm.request.finished":
		return renderLLMRequestFinishedTimelineEvent(event)
	case "llm.retry":
		return renderLLMRetryTimelineEvent(event)
	case runtimechat.EventAssistantReasoning, "assistant.reasoning":
		if rendered := renderChatReasoningTimelineEvent(event); rendered.Line != "" {
			return rendered
		}
		return chatRuntimeTimelineEvent{}
	case runtimechat.EventSessionCompactStarted, runtimechat.EventSessionCompactCompleted, runtimechat.EventSessionCompactSkipped, runtimechat.EventSessionCompactFailed:
		if rendered := renderSessionCompactTimelineEvent(event); rendered.Line != "" {
			return rendered
		}
		return chatRuntimeTimelineEvent{}
	case runtimechat.EventSessionEnd:
		if rendered := renderPromptPreflightSessionEndTimelineEvent(event); rendered.Line != "" {
			return rendered
		}
		return chatRuntimeTimelineEvent{}
	case "planning.started":
		return chatRuntimeTimelineEvent{}
	case "planning.completed":
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind: cell.TimelinePlanning, Status: cell.StatusSuccess, Title: "completed",
		}, "")
	case "subagent.batch.started":
		return chatRuntimeTimelineEvent{}
	case "subagent.batch.completed":
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind: cell.TimelineTeam, Status: cell.StatusSuccess, Tag: "[subagents]", Title: "completed",
		}, "")
	case "subagent.batch.failed", "subagent.batch.canceled", "subagent.batch.cancelled", "subagent.batch.timed_out", "subagent.batch.orphaned", "subagent.batch.circuit_open":
		status := strings.TrimPrefix(event.Type, "subagent.batch.")
		details := []string{}
		if reason := strings.TrimSpace(payloadStringValue(event.Payload["error"])); reason != "" {
			details = append(details, reason)
		}
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind: cell.TimelineTeam, Status: cell.StatusError, Tag: "[subagents]", Title: status, Details: details,
		}, firstNonEmptyChatValue(payloadStringValue(event.Payload["batch_id"]), event.Type))
	case "subagent.started":
		return chatRuntimeTimelineEvent{}
	case "subagent.completed":
		return typedChatRuntimeTimelineEvent(renderSubagentCompletedTimelineEvent(event), "")
	case "subagent.denied":
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind:   cell.TimelineTeam,
			Status: cell.StatusDenied,
			Tag:    "[subagent]",
			Title:  fmt.Sprintf("denied %s", payloadStringValue(event.Payload["reason"])),
		}, "")
	case agentcontrol.EventAgentReclaimed:
		// P2-8 方案 4 的人读面：配额驱逐在时间线上留一行中文说明，操作者不必自己
		// 翻译 `session_terminal` 之类的契约值；机器可读计数仍在 payload 的
		// summary/reclaimed 字段与 durable registry 行里（`/debug` 可查）。
		title := agentcontrol.HumanReclaimSummaryForPayload(event.Payload)
		if title == "" {
			return chatRuntimeTimelineEvent{}
		}
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind:   cell.TimelineTeam,
			Status: cell.StatusInfo,
			Tag:    "[subagents]",
			Title:  title,
		}, "")
	case "tool.requested", runtimechat.EventToolStarted:
		payload := runtimeToolTimelinePayload(event)
		display := compactToolDisplayTextWithSource(
			firstNonEmptyChatValue(strings.TrimSpace(event.ToolName), payloadStringValue(payload["tool_name"])),
			"",
			payloadStringValue(payload["command_text"]),
			payloadStringValue(payload["arg_preview"]),
			payloadStringValue(payload[toolresult.SourceKey]),
		)
		if display == "" {
			return chatRuntimeTimelineEvent{}
		}
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind:               cell.TimelineTool,
			Status:             cell.StatusRunning,
			Marker:             "• ",
			SuppressKindPrefix: true,
			Title:              "Running " + display,
			Details:            compactToolContextLines(payload),
		}, "")
	case "tool.completed", "tool.failed", "tool.cancelled", "tool.canceled", runtimechat.EventToolFinished:
		payload := runtimeToolTimelinePayload(event)
		if (event.Type == "tool.failed" || event.Type == "tool.cancelled" || event.Type == "tool.canceled") &&
			strings.TrimSpace(payloadStringValue(payload["error"])) == "" {
			payload["error"] = firstNonEmptyChatValue(payloadStringValue(payload["reason"]), event.Type)
		}
		line := renderCompactToolCompletedWithPayload(firstNonEmptyChatValue(strings.TrimSpace(event.ToolName), payloadStringValue(payload["tool_name"])), "", payloadStringValue(payload["command_text"]), payloadStringValue(payload["arg_preview"]), payloadStringValue(payload[toolresult.SourceKey]), chatToolSummaryLines(payload), payload)
		rendered := []string{line}
		if waitingLine := chatToolPostCommandHint(payload); waitingLine != "" {
			rendered = append(rendered, waitingLine)
		}
		line = strings.Join(rendered, "\n")
		dedupKey := runtimeToolCallTimelineKey(event, payload)
		if dedupKey != "" {
			dedupKey = "tool-final:" + dedupKey
		}
		return chatToolCompletedTimelineEvent(line, dedupKey)
	case "tool.denied":
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind:    cell.TimelineTool,
			Status:  cell.StatusDenied,
			Title:   payloadStringValue(event.Payload["reason"]),
			Details: compactToolContextLines(event.Payload),
		}, "")
	case "tool.progress":
		return renderToolProgressTimelineEvent(event)
	case runtimechat.EventApprovalRequested:
		return renderApprovalRequestedTimelineEvent(event)
	case runtimechat.EventQuestionAsked:
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind: cell.TimelineQuestion, Status: cell.StatusPending, Title: payloadStringValue(event.Payload["prompt"]),
		}, "")
	case runtimechat.EventMailboxReceived:
		messageID := firstNonEmptyChatValue(payloadStringValue(event.Payload["message_id"]), "?")
		fromAgent := firstNonEmptyChatValue(payloadStringValue(event.Payload["from_agent"]), "?")
		toAgent := firstNonEmptyChatValue(payloadStringValue(event.Payload["to_agent"]), "*")
		kind := firstNonEmptyChatValue(payloadStringValue(event.Payload["kind"]), "info")
		body := truncateChatRuntimeText(payloadStringValue(event.Payload["body"]), 160)
		taskID := payloadStringValue(event.Payload["task_id"])
		if body == "" && taskID == "" && fromAgent == "?" && toAgent == "*" && kind == "info" {
			return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
				Kind: cell.TimelineNotice, Status: cell.StatusInfo, Tag: "[mailbox]",
				Title: fmt.Sprintf("%s %s", firstNonEmptyChatValue(teamID, "?"), messageID),
			}, "mailbox:"+messageID)
		}
		title := fmt.Sprintf("%s -> %s", fromAgent, toAgent)
		if taskID != "" {
			title += " " + taskID
		}
		if body != "" {
			title += " " + body
		}
		status := cell.StatusInfo
		if strings.EqualFold(kind, "error") || strings.EqualFold(kind, "failed") {
			status = cell.StatusError
		}
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind: cell.TimelineNotice, Status: status, Tag: "[" + kind + "]", Title: title,
		}, "mailbox:"+messageID)
	case team.TaskRouteResolvedEvent:
		return renderTaskRouteResolvedTimelineEvent(event, teamID)
	case "task.started", "task.completed", "task.failed", "task.blocked", "team.task.completed", "team.task.failed", "team.task.blocked":
		action := chatRuntimeTaskAction(event.Type)
		if action == "started" {
			return chatRuntimeTimelineEvent{}
		}
		taskID := firstNonEmptyChatValue(payloadStringValue(event.Payload["task_id"]), "?")
		assignee := payloadStringValue(event.Payload["assignee"])
		summary := truncateChatRuntimeText(payloadStringValue(event.Payload["summary"]), 160)
		title := fmt.Sprintf("%s %s", action, taskID)
		if assignee != "" {
			title += fmt.Sprintf(" @%s", assignee)
		}
		if summary != "" {
			title += " " + summary
		}
		details := make([]string, 0, 8)
		if action == "failed" && strings.EqualFold(strings.TrimSpace(payloadStringValue(event.Payload["error_type"])), "prompt_preflight") {
			title += " [prompt preflight]"
			if reason := promptPreflightReasonSummary(event.Payload); reason != "" {
				details = append(details, "  原因: "+reason)
			}
			if model := promptPreflightModelSummary(event.Payload); model != "" {
				details = append(details, "  模型: "+model)
			}
			if budget := promptPreflightBudgetSourceSummary(event.Payload); budget != "" {
				details = append(details, "  预算: "+budget)
			}
			if recovery := promptPreflightRecoverySummary(event.Payload); recovery != "" {
				details = append(details, "  恢复: "+recovery)
			}
			if extras := runtimeContextSummaryLines(event.Payload, false); len(extras) > 0 {
				details = append(details, extras...)
			}
		} else if action == "blocked" && strings.EqualFold(strings.TrimSpace(payloadStringValue(event.Payload["replan_error_type"])), "prompt_preflight") {
			replanPayload := extractPrefixedRuntimePayload(event.Payload, "replan")
			if reason := promptPreflightReasonSummary(replanPayload); reason != "" {
				details = append(details, "  replan: [prompt preflight] "+reason)
			}
			if model := promptPreflightModelSummary(replanPayload); model != "" {
				details = append(details, "  replan 模型: "+model)
			}
			if budget := promptPreflightBudgetSourceSummary(replanPayload); budget != "" {
				details = append(details, "  replan 预算: "+budget)
			}
			if recovery := promptPreflightRecoverySummary(replanPayload); recovery != "" {
				details = append(details, "  replan 恢复: "+recovery)
			}
			if extras := runtimeContextSummaryLines(replanPayload, false); len(extras) > 0 {
				details = append(details, extras...)
			}
		} else if action == "blocked" {
			if replanError := strings.TrimSpace(payloadStringValue(event.Payload["replan_error"])); replanError != "" {
				details = append(details, "  replan: "+truncateChatRuntimeText(replanError, 220))
			}
		}
		eventStatus := cell.StatusSuccess
		if action == "failed" {
			eventStatus = cell.StatusError
		} else if action == "blocked" {
			eventStatus = cell.StatusDenied
		}
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind: cell.TimelineTask, Status: eventStatus, Title: title, Details: details,
		}, fmt.Sprintf("%s:%s:%s", strings.TrimSpace(event.Type), teamID, taskID))
	case "team.completed":
		status := firstNonEmptyChatValue(payloadStringValue(event.Payload["status"]), "done")
		eventStatus := cell.StatusSuccess
		if status == "failed" || status == "canceled" {
			eventStatus = cell.StatusError
		}
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind:   cell.TimelineTeam,
			Status: eventStatus,
			Title:  fmt.Sprintf("completed %s status=%s", firstNonEmptyChatValue(teamID, "?"), status),
		}, fmt.Sprintf("team.completed:%s:%s", teamID, status))
	case "team.interrupted":
		status := firstNonEmptyChatValue(payloadStringValue(event.Payload["status"]), "paused")
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind:   cell.TimelineTeam,
			Status: cell.StatusInfo,
			Title:  fmt.Sprintf("interrupted %s status=%s", firstNonEmptyChatValue(teamID, "?"), status),
		}, fmt.Sprintf("team.interrupted:%s:%s", teamID, status))
	case "team.plan.failed", "team.plan.replan_failed", "team.summary.failed":
		action := strings.TrimSpace(event.Type)
		tag := "[team]"
		title := "failed"
		switch action {
		case "team.plan.failed":
			tag = "[team plan]"
			title = fmt.Sprintf("failed %s", firstNonEmptyChatValue(teamID, "?"))
		case "team.plan.replan_failed":
			tag = "[team replan]"
			title = fmt.Sprintf("failed %s", firstNonEmptyChatValue(teamID, "?"))
			if taskID := strings.TrimSpace(payloadStringValue(event.Payload["task_id"])); taskID != "" {
				title += " " + taskID
			}
		case "team.summary.failed":
			tag = "[team summary]"
			title = fmt.Sprintf("failed %s", firstNonEmptyChatValue(teamID, "?"))
		}
		details := make([]string, 0, 8)
		if action == "team.summary.failed" {
			// Summary failures can be emitted by the local durable Team
			// reconciler, where there is no HTTP request context. Keep the
			// correlation field visible without inventing a request id; when
			// the backend supplied one (for example through session error
			// metadata), render that value verbatim.
			requestID := strings.TrimSpace(payloadStringValue(event.Payload["request_id"]))
			if requestID == "" {
				requestID = "unavailable"
			}
			details = append(details, "  request_id: "+requestID)
		}
		if strings.EqualFold(strings.TrimSpace(payloadStringValue(event.Payload["error_type"])), "prompt_preflight") {
			title += " [prompt preflight]"
			if reason := promptPreflightReasonSummary(event.Payload); reason != "" {
				details = append(details, "  原因: "+reason)
			}
			if model := promptPreflightModelSummary(event.Payload); model != "" {
				details = append(details, "  模型: "+model)
			}
			if budget := promptPreflightBudgetSourceSummary(event.Payload); budget != "" {
				details = append(details, "  预算: "+budget)
			}
			if recovery := promptPreflightRecoverySummary(event.Payload); recovery != "" {
				details = append(details, "  恢复: "+recovery)
			}
			if extras := runtimeContextSummaryLines(event.Payload, false); len(extras) > 0 {
				details = append(details, extras...)
			}
		} else if summary := truncateChatRuntimeText(payloadStringValue(event.Payload["error"]), 160); summary != "" {
			details = append(details, "  错误: "+summary)
		}
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind: cell.TimelineTeam, Status: cell.StatusError, Tag: tag, Title: title, Details: details,
		}, fmt.Sprintf("%s:%s:%s", action, teamID, payloadStringValue(event.Payload["task_id"])))
	case "team.summary", "team.summary.generated":
		return renderTeamSummaryTimelineEvent(event, teamID)
	case chatEventInputQueueDetected:
		count := intPayloadValue(event.Payload, "queued_input_count")
		source := firstNonEmptyChatValue(payloadStringValue(event.Payload["source"]), "stdin")
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind: cell.TimelineInput, Status: cell.StatusInfo,
			Title: fmt.Sprintf("queued %d line(s) from %s", count, source),
		}, fmt.Sprintf("input.queue.detected:%s:%d", strings.TrimSpace(event.SessionID), count))
	case chatEventInputQueueDrained:
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind: cell.TimelineInput, Status: cell.StatusSuccess, Title: "queued input drained",
		}, fmt.Sprintf("input.queue.drained:%s", strings.TrimSpace(event.SessionID)))
	case chatEventInputQueueDiscarded:
		count := intPayloadValue(event.Payload, "discarded_count")
		promptKind := payloadStringValue(event.Payload["prompt_kind"])
		title := fmt.Sprintf("discarded %d queued line(s)", count)
		if promptKind != "" {
			title += " before " + promptKind
		}
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind: cell.TimelineInput, Status: cell.StatusInfo,
			Title: title,
		}, fmt.Sprintf("input.queue.discarded:%s:%s:%d", strings.TrimSpace(event.SessionID), promptKind, count))
	default:
		return chatRuntimeTimelineEvent{}
	}
}

func llmRequestDedupKey(event runtimeevents.Event, eventType string) string {
	traceID := firstNonEmptyChatValue(strings.TrimSpace(event.TraceID), payloadStringValue(event.Payload["trace_id"]))
	stepLabel := payloadStringValue(event.Payload["step"])
	if stepLabel == "" {
		return fmt.Sprintf("%s:%s", strings.TrimSpace(eventType), traceID)
	}
	return fmt.Sprintf("%s:%s:%s", strings.TrimSpace(eventType), traceID, stepLabel)
}

func renderLLMRetryTimelineEvent(event runtimeevents.Event) chatRuntimeTimelineEvent {
	parts := chatLLMRetryParts(event)
	if len(parts) == 0 {
		return chatRuntimeTimelineEvent{}
	}
	payload := event.Payload
	traceID := firstNonEmptyChatValue(strings.TrimSpace(event.TraceID), payloadStringValue(payload["trace_id"]))
	stepLabel := payloadStringValue(payload["step"])
	if stepLabel == "" {
		if step := intPayloadValue(payload, "step"); step > 0 {
			stepLabel = fmt.Sprintf("%d", step)
		}
	}
	attempt := intPayloadValue(payload, "attempt")
	reason := strings.TrimSpace(payloadStringValue(payload["retry_reason"]))
	source := strings.TrimSpace(payloadStringValue(payload["source"]))
	return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
		Kind:   cell.TimelineProgress,
		Status: cell.StatusPending,
		Tag:    "[retry]",
		Title:  strings.Join(parts, " "),
	}, fmt.Sprintf("llm.retry:%s:%s:%d:%s:%s", traceID, stepLabel, attempt, reason, source))
}

// chatLLMRetryParts 提取 llm.retry 事件的重试详情片段（step/provider/
// model/attempt/reason/delay/source/error）。timeline 标题与动态状态行的
// 重试信息共用同一构造，保证两处格式一致。
func chatLLMRetryParts(event runtimeevents.Event) []string {
	payload := event.Payload
	if payload == nil {
		return nil
	}
	stepLabel := payloadStringValue(payload["step"])
	if stepLabel == "" {
		if step := intPayloadValue(payload, "step"); step > 0 {
			stepLabel = fmt.Sprintf("%d", step)
		}
	}
	attempt := intPayloadValue(payload, "attempt")
	maxAttempts := intPayloadValue(payload, "max_attempts")
	reason := strings.TrimSpace(payloadStringValue(payload["retry_reason"]))
	delay := intPayloadValue(payload, "retry_delay_ms")
	source := strings.TrimSpace(payloadStringValue(payload["source"]))
	targetParts := make([]string, 0, 3)
	if provider := strings.TrimSpace(payloadStringValue(payload["provider"])); provider != "" {
		targetParts = append(targetParts, provider)
	}
	if protocol := strings.TrimSpace(payloadStringValue(payload["protocol"])); protocol != "" {
		targetParts = append(targetParts, protocol)
	}
	if model := strings.TrimSpace(payloadStringValue(payload["model"])); model != "" {
		targetParts = append(targetParts, model)
	}

	parts := make([]string, 0, 6)
	if stepLabel != "" {
		parts = append(parts, "step="+stepLabel)
	}
	if len(targetParts) > 0 {
		parts = append(parts, strings.Join(targetParts, " / "))
	}
	switch {
	case attempt > 0 && maxAttempts > 0:
		parts = append(parts, fmt.Sprintf("attempt=%d/%d", attempt, maxAttempts))
	case attempt > 0:
		parts = append(parts, fmt.Sprintf("attempt=%d", attempt))
	}
	if reason != "" {
		parts = append(parts, "reason="+reason)
	}
	if delay > 0 {
		parts = append(parts, fmt.Sprintf("delay=%dms", delay))
	}
	if source != "" {
		parts = append(parts, "source="+source)
	}
	// Partial-output replay: the failed streaming attempt already emitted
	// user-visible content; the retry regenerates the full response and the
	// duplicated partial output is accepted by design.
	if payloadBoolValue(payload, "partial_output") {
		parts = append(parts, "partial_output=true")
	}
	if errText := truncateChatRuntimeText(payloadStringValue(payload["error"]), 120); errText != "" {
		parts = append(parts, "error="+errText)
	}
	return parts
}

func renderLLMRequestFinishedTimelineEvent(event runtimeevents.Event) chatRuntimeTimelineEvent {
	payload := event.Payload
	if payload == nil {
		return chatRuntimeTimelineEvent{}
	}
	if !payloadBoolValue(payload, "success") {
		title := "model error"
		attributes := make([]string, 0, 2)
		if code := strings.TrimSpace(payloadStringValue(payload["error_code"])); code != "" {
			attributes = append(attributes, code)
		}
		if _, ok := payload["retryable"]; ok {
			attributes = append(attributes, fmt.Sprintf("retryable=%t", payloadBoolValue(payload, "retryable")))
		}
		if len(attributes) > 0 {
			title += " [" + strings.Join(attributes, ", ") + "]"
		}
		if errText := truncateChatRuntimeText(payloadStringValue(payload["error"]), 240); errText != "" {
			title += " " + errText
		}
		details := make([]string, 0, 1)
		if nextAction := truncateChatRuntimeText(payloadStringValue(payload["next_action"]), 240); nextAction != "" {
			details = append(details, "[action] "+nextAction)
		}
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind: cell.TimelineThinking, Status: cell.StatusError, Title: title, Details: details,
		}, llmRequestDedupKey(event, "llm.request.finished"))
	}
	title := "request finished"
	if target := strings.TrimSpace(chatLLMRequestTargetSummary(payload)); target != "" {
		title += " " + target
	}
	details := runtimeContextSummaryLines(payload, true)
	if len(details) == 0 {
		return chatRuntimeTimelineEvent{}
	}
	rendered := typedChatRuntimeTimelineEvent(cell.TimelineEvent{
		Kind: cell.TimelineThinking, Status: cell.StatusSuccess, Title: title, Details: details,
	}, llmRequestDedupKey(event, "llm.request.finished"))
	rendered.DebugOnly = true
	return rendered
}

func runtimeContextSummaryLines(payload map[string]interface{}, includeUsage bool) []string {
	if payload == nil {
		return nil
	}
	lines := make([]string, 0, 8)

	contextParts := make([]string, 0, 4)
	if current := firstPositivePayloadInt(payload, "context_prompt_tokens", "prompt_tokens_after", "token_after", "prompt_tokens", "token_before", "prompt_tokens_before"); current > 0 {
		contextParts = append(contextParts, fmt.Sprintf("prompt=%d", current))
	}
	if budget := firstPositivePayloadInt(payload, "prompt_budget", "trigger_token_limit"); budget > 0 {
		contextParts = append(contextParts, fmt.Sprintf("budget=%d", budget))
	}
	if window := firstPositivePayloadInt(payload, "context_window_tokens", "max_context_tokens"); window > 0 {
		contextParts = append(contextParts, fmt.Sprintf("window=%d", window))
	}
	if len(contextParts) > 0 {
		lines = append(lines, formatRuntimePanelLine("context", strings.Join(contextParts, " ")))
	}

	if includeUsage {
		usageParts := make([]string, 0, 4)
		if prompt := firstPositivePayloadInt(payload, "usage_prompt_tokens"); prompt > 0 {
			usageParts = append(usageParts, fmt.Sprintf("in=%d", prompt))
		}
		if completion := firstPositivePayloadInt(payload, "usage_completion_tokens"); completion > 0 {
			usageParts = append(usageParts, fmt.Sprintf("out=%d", completion))
		}
		if total := firstPositivePayloadInt(payload, "usage_total_tokens"); total > 0 {
			usageParts = append(usageParts, fmt.Sprintf("total=%d", total))
		}
		if cached := firstPositivePayloadInt(payload, "usage_cache_read_tokens", "usage_cached_tokens"); cached > 0 {
			usageParts = append(usageParts, fmt.Sprintf("cached=%d", cached))
		}
		if created := firstPositivePayloadInt(payload, "usage_cache_creation_tokens"); created > 0 {
			usageParts = append(usageParts, fmt.Sprintf("cache_write=%d", created))
		}
		if ratio, ok := payloadFloatValue(payload, "usage_cache_hit_ratio"); ok {
			usageParts = append(usageParts, fmt.Sprintf("cache_hit=%.1f%%", ratio*100))
		} else if prompt := firstPositivePayloadInt(payload, "usage_prompt_tokens"); prompt > 0 {
			if cached := firstPositivePayloadInt(payload, "usage_cache_read_tokens", "usage_cached_tokens"); cached > 0 {
				usageParts = append(usageParts, fmt.Sprintf("cache_hit=%.1f%%", float64(cached)/float64(prompt)*100))
			}
		}
		if status := strings.TrimSpace(payloadStringValue(payload["usage_cache_status"])); status != "" && status != "hit" {
			usageParts = append(usageParts, "cache_status="+status)
		}
		if reasoning := firstPositivePayloadInt(payload, "usage_reasoning_tokens"); reasoning > 0 {
			usageParts = append(usageParts, fmt.Sprintf("reasoning=%d", reasoning))
		}
		if source := strings.TrimSpace(payloadStringValue(payload["usage_source"])); source != "" {
			usageParts = append(usageParts, "source="+source)
		}
		if len(usageParts) > 0 {
			lines = append(lines, formatRuntimePanelLine("usage", strings.Join(usageParts, " ")))
		}
	}
	if budgetLines := budgetSummaryLines(payload); len(budgetLines) > 0 {
		lines = append(lines, budgetLines...)
	}

	return lines
}

func formatRuntimePanelLine(label string, value string) string {
	label = strings.TrimSpace(label)
	value = strings.TrimSpace(value)
	if label == "" {
		return "  " + value
	}
	return fmt.Sprintf("  %-7s: %s", label, value)
}

func formatRuntimePanelSubLine(label string, value string) string {
	label = strings.TrimSpace(label)
	value = strings.TrimSpace(value)
	if label == "" {
		return "           " + value
	}
	return fmt.Sprintf("           %-10s: %s", label, value)
}

func formatRuntimePanelBullet(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return "             - " + value
}

func formatRuntimePanelWrappedLines(prefix, text string, limit int) []string {
	text = strings.TrimSpace(strings.Join(strings.Fields(text), " "))
	if text == "" {
		return nil
	}
	if limit <= 0 || len([]rune(text)) <= limit {
		return []string{prefix + text}
	}

	indent := strings.Repeat(" ", len(prefix))
	words := strings.Fields(text)
	lines := make([]string, 0, len(words))
	current := ""
	firstLine := true
	appendCurrent := func() {
		if current == "" {
			return
		}
		if firstLine {
			lines = append(lines, prefix+current)
			firstLine = false
		} else {
			lines = append(lines, indent+current)
		}
		current = ""
	}
	flush := func() {
		appendCurrent()
	}
	for _, word := range words {
		wordRunes := []rune(word)
		if len(wordRunes) > limit {
			flush()
			for len(wordRunes) > limit {
				chunk := string(wordRunes[:limit])
				if firstLine {
					lines = append(lines, prefix+chunk)
					firstLine = false
				} else {
					lines = append(lines, indent+chunk)
				}
				wordRunes = wordRunes[limit:]
			}
			if len(wordRunes) > 0 {
				current = string(wordRunes)
			}
			continue
		}
		candidate := word
		if current != "" {
			candidate = current + " " + word
		}
		if len([]rune(candidate)) <= limit {
			current = candidate
			continue
		}
		flush()
		current = word
	}
	flush()
	if len(lines) == 0 {
		return nil
	}
	return lines
}

func budgetSummaryLines(payload map[string]interface{}) []string {
	if payload == nil {
		return nil
	}
	lines := make([]string, 0, 6)
	sourceKey := strings.TrimSpace(payloadStringValue(payload["budget_source"]))
	detail := strings.TrimSpace(payloadStringValue(payload["budget_source_detail"]))
	if source := budgetSourceSummary(sourceKey, detail); source != "" {
		lines = append(lines, formatRuntimePanelLine("budget", "source="+source))
	}
	if sourceKey != "" && detail != "" {
		lines = append(lines, budgetDetailLines(detail)...)
	}
	if candidateLines := budgetCandidateLines(payload); len(candidateLines) > 0 {
		lines = append(lines, candidateLines...)
	}
	return lines
}

func budgetDetailLines(detail string) []string {
	lines := formatRuntimePanelWrappedLines("           detail    : ", detail, 96)
	if len(lines) == 0 {
		return nil
	}
	return lines
}

func budgetCandidateLines(payload map[string]interface{}) []string {
	if payload == nil {
		return nil
	}
	raw, ok := payload["budget_candidates"].(map[string]interface{})
	if !ok || len(raw) == 0 {
		return nil
	}
	selectedSource := strings.TrimSpace(payloadStringValue(payload["budget_source"]))
	keys := make([]string, 0, len(raw))
	for key := range raw {
		key = strings.TrimSpace(key)
		if key != "" {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys)+1)
	lines = append(lines, formatRuntimePanelSubLine("candidates", fmt.Sprintf("%d option(s)", len(keys))))
	for _, key := range keys {
		value := raw[key]
		if line := budgetCandidateLine(key, value, selectedSource); line != "" {
			lines = append(lines, formatRuntimePanelWrappedLines("             - ", line, 88)...)
		}
	}
	return lines
}

func budgetCandidateLine(key string, value interface{}, selectedSource string) string {
	label := budgetCandidateLabel(key)
	selectedSuffix := ""
	if selectedSource != "" && strings.TrimSpace(key) == selectedSource {
		selectedSuffix = "（选中）"
	}
	switch num := value.(type) {
	case int:
		if num > 0 {
			return fmt.Sprintf("%s=%d%s", label, num, selectedSuffix)
		}
	case int64:
		if num > 0 {
			return fmt.Sprintf("%s=%d%s", label, num, selectedSuffix)
		}
	case float64:
		if num > 0 {
			return fmt.Sprintf("%s=%d%s", label, int(num), selectedSuffix)
		}
	}
	if text := strings.TrimSpace(payloadStringValue(value)); text != "" {
		return fmt.Sprintf("%s=%s%s", label, truncateChatRuntimeText(text, 60), selectedSuffix)
	}
	return fmt.Sprintf("%s=%v%s", label, value, selectedSuffix)
}

func budgetCandidateLabel(key string) string {
	switch strings.TrimSpace(key) {
	case "default_context_max_prompt_tokens":
		return "默认 prompt 预算"
	case "default_context_fallback_max_prompt_tokens":
		return "默认 context fallback prompt 预算"
	case "context_max_prompt_tokens":
		return "context manager prompt 预算"
	case "context_fallback_max_prompt_tokens":
		return "context fallback prompt 预算"
	case "model_capability_auto_compact_token_limit":
		return "模型能力 auto-compact token limit"
	case "model_capability_context_ratio":
		return "模型能力 auto-compact ratio"
	case "provider_context_limit_default_ratio":
		return "provider context limit 默认比例"
	case "default_context_window_default_ratio":
		return "默认 context window 比例"
	case "remaining_budget":
		return "当前轮剩余预算"
	default:
		return key
	}
}

func budgetSourceSummary(source, detail string) string {
	switch strings.TrimSpace(source) {
	case "default_context_max_prompt_tokens":
		return "默认 context prompt 预算"
	case "default_context_fallback_max_prompt_tokens":
		return "默认 runtime context fallbackMaxPromptTokens"
	case "context_max_prompt_tokens":
		return "context manager 的 max_prompt_tokens"
	case "context_fallback_max_prompt_tokens":
		return "runtime context fallbackMaxPromptTokens"
	case "remaining_budget":
		return "本轮剩余 prompt 预算"
	case "model_capability_auto_compact_token_limit":
		return "模型能力 auto-compact token limit"
	case "model_capability_auto_compact_ratio":
		return "模型能力 auto-compact ratio"
	case "model_capability_max_context_tokens":
		return "模型能力 max_context_tokens"
	case "provider_context_limit":
		return "provider context limit"
	case "default_context_window_default_ratio":
		return "默认 context window 的自动压缩比例"
	case "":
		return truncateChatRuntimeText(detail, 120)
	default:
		return source
	}
}

func chatLLMRequestTargetSummary(payload map[string]interface{}) string {
	if payload == nil {
		return ""
	}
	provider := strings.TrimSpace(payloadStringValue(payload["provider"]))
	model := strings.TrimSpace(payloadStringValue(payload["model"]))
	switch {
	case provider != "" && model != "":
		return provider + "/" + model
	case provider != "":
		return provider
	default:
		return model
	}
}

func renderSessionCompactTimelineEvent(event runtimeevents.Event) chatRuntimeTimelineEvent {
	payload := event.Payload
	if payload == nil {
		return chatRuntimeTimelineEvent{}
	}
	mode := firstNonEmptyChatValue(payloadStringValue(payload["mode"]), compactruntime.ModeSummary)
	phase := firstNonEmptyChatValue(payloadStringValue(payload["phase"]), compactruntime.PhasePreTurn)
	traceID := firstNonEmptyChatValue(strings.TrimSpace(event.TraceID), payloadStringValue(payload["trace_id"]))
	sessionID := firstNonEmptyChatValue(strings.TrimSpace(event.SessionID), payloadStringValue(payload["session_id"]))
	dedupKeyBase := fmt.Sprintf("%s:%s:%s:%s", strings.TrimSpace(event.Type), sessionID, traceID, phase)

	switch event.Type {
	case runtimechat.EventSessionCompactStarted:
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind:    cell.TimelinePlanning,
			Status:  cell.StatusRunning,
			Tag:     "[context]",
			Title:   fmt.Sprintf("session compact started mode=%s phase=%s %s", mode, phase, sessionCompactBudgetSummary(payload)),
			Details: runtimeContextSummaryLines(payload, false),
		}, dedupKeyBase)
	case runtimechat.EventSessionCompactCompleted:
		title := fmt.Sprintf(
			"session compact completed mode=%s phase=%s token %d -> %d compacted_messages=%d history_messages=%d",
			mode,
			phase,
			intPayloadValue(payload, "token_before"),
			intPayloadValue(payload, "token_after"),
			intPayloadValue(payload, "compacted_messages"),
			intPayloadValue(payload, "message_count_after"),
		)
		if checkpointID := truncateChatRuntimeText(payloadStringValue(payload["checkpoint_id"]), 80); checkpointID != "" {
			title += " checkpoint_id=" + checkpointID
		}
		if generation := intPayloadValue(payload, "compact_generation"); generation > 0 {
			title += fmt.Sprintf(" generation=%d", generation)
		}
		if rootTitle := truncateChatRuntimeText(payloadStringValue(payload["compact_root_title"]), 80); rootTitle != "" {
			title += " root_title=" + rootTitle
		}
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind: cell.TimelinePlanning, Status: cell.StatusSuccess, Tag: "[context]",
			Title: title, Details: runtimeContextSummaryLines(payload, true),
		}, dedupKeyBase)
	case runtimechat.EventSessionCompactSkipped:
		rendered := typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind: cell.TimelinePlanning, Status: cell.StatusInfo, Tag: "[context]",
			Title: fmt.Sprintf("session compact skipped mode=%s phase=%s reason=%s", mode, phase, sessionCompactReasonSummary(payload)),
		}, dedupKeyBase+":reason="+sessionCompactReasonSummary(payload))
		rendered.DebugOnly = true
		return rendered
	case runtimechat.EventSessionCompactFailed:
		title := fmt.Sprintf("session compact failed mode=%s phase=%s reason=%s", mode, phase, sessionCompactReasonSummary(payload))
		if errText := truncateChatRuntimeText(payloadStringValue(payload["error"]), 160); errText != "" {
			title += " error=" + errText
		}
		return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
			Kind: cell.TimelinePlanning, Status: cell.StatusError, Tag: "[context]", Title: title,
		}, dedupKeyBase+":failed")
	default:
		return chatRuntimeTimelineEvent{}
	}
}

func sessionCompactBudgetSummary(payload map[string]interface{}) string {
	if payload == nil {
		return ""
	}
	tokenBefore := intPayloadValue(payload, "token_before")
	triggerLimit := firstPositivePayloadInt(payload, "trigger_token_limit", "prompt_budget")
	maxContext := firstPositivePayloadInt(payload, "max_context_tokens", "context_window_tokens", "model_capability_max_context_tokens", "provider_context_limit")
	model := sessionCompactModelSummary(payload)
	parts := make([]string, 0, 4)
	if tokenBefore > 0 {
		parts = append(parts, fmt.Sprintf("token_before=%d", tokenBefore))
	}
	if triggerLimit > 0 {
		parts = append(parts, fmt.Sprintf("trigger_token_limit=%d", triggerLimit))
	}
	if maxContext > 0 {
		parts = append(parts, fmt.Sprintf("max_context_tokens=%d", maxContext))
	}
	if model != "" {
		parts = append(parts, "target="+model)
	}
	return strings.Join(parts, " ")
}

func sessionCompactReasonSummary(payload map[string]interface{}) string {
	reason := strings.TrimSpace(payloadStringValue(payload["reason"]))
	switch reason {
	case "":
		return "unknown"
	case "below_limit":
		return "below_limit"
	case "missing_model_capability":
		return "missing_model_capability"
	case "history_empty":
		return "history_empty"
	case "pending_tool":
		return "pending_tool"
	case "pending_approval":
		return "pending_approval"
	case "pending_question":
		return "pending_question"
	case "resume_run":
		return "resume_run"
	default:
		return reason
	}
}

func sessionCompactModelSummary(payload map[string]interface{}) string {
	provider := strings.TrimSpace(payloadStringValue(payload["provider"]))
	model := strings.TrimSpace(payloadStringValue(payload["model"]))
	switch {
	case provider != "" && model != "":
		return provider + "/" + model
	case provider != "":
		return provider
	default:
		return model
	}
}

func isPromptPreflightSessionEndEvent(event runtimeevents.Event) bool {
	if strings.TrimSpace(event.Type) != runtimechat.EventSessionEnd {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(payloadStringValue(event.Payload["error_type"])), "prompt_preflight")
}

func renderPromptPreflightSessionEndTimelineEvent(event runtimeevents.Event) chatRuntimeTimelineEvent {
	if !isPromptPreflightSessionEndEvent(event) {
		return chatRuntimeTimelineEvent{}
	}
	payload := event.Payload
	promptTokens := intPayloadValue(payload, "prompt_tokens")
	promptBudget := intPayloadValue(payload, "prompt_budget")

	title := "本地拦截：请求在发送给模型前因上下文预算超限而终止"
	if promptTokens > 0 && promptBudget > 0 {
		title = fmt.Sprintf("本地拦截：prompt %d > budget %d", promptTokens, promptBudget)
	} else if promptTokens > 0 {
		title = fmt.Sprintf("本地拦截：prompt=%d", promptTokens)
	}

	details := make([]string, 0, 8)
	if reason := promptPreflightReasonSummary(payload); reason != "" {
		details = append(details, "  原因: "+reason)
	}
	if suggestion := truncateChatRuntimeText(payloadStringValue(payload["suggested_action"]), 160); suggestion != "" {
		details = append(details, "  建议: "+suggestion)
	}
	if model := promptPreflightModelSummary(payload); model != "" {
		details = append(details, "  模型: "+model)
	}
	if budget := promptPreflightBudgetSourceSummary(payload); budget != "" {
		details = append(details, "  预算: "+budget)
	}
	if activeTurn := promptPreflightActiveTurnSummary(payload); activeTurn != "" {
		details = append(details, "  active-turn: "+activeTurn)
	}
	if recovery := promptPreflightRecoverySummary(payload); recovery != "" {
		details = append(details, "  恢复: "+recovery)
	}
	if extras := runtimeContextSummaryLines(payload, false); len(extras) > 0 {
		details = append(details, extras...)
	}

	traceID := firstNonEmptyChatValue(strings.TrimSpace(event.TraceID), payloadStringValue(payload["trace_id"]))
	failureCode := firstNonEmptyChatValue(payloadStringValue(payload["failure_reason_code"]), "prompt_preflight")
	return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
		Kind: cell.TimelineNotice, Status: cell.StatusError, Tag: "[prompt preflight]", Title: title, Details: details,
	}, fmt.Sprintf("session_end.prompt_preflight:%s:%s:%s", strings.TrimSpace(event.SessionID), traceID, failureCode))
}

func promptPreflightReasonSummary(payload map[string]interface{}) string {
	switch strings.TrimSpace(payloadStringValue(payload["failure_reason_code"])) {
	case "active_turn_not_compactable":
		return "当前轮次里的 active-turn replay 已无法继续压缩"
	case "prompt_still_exceeds_budget_after_compaction":
		return "active-turn 已压缩，但 prompt 仍然超出预算"
	}
	if reason := truncateChatRuntimeText(payloadStringValue(payload["failure_reason"]), 160); reason != "" {
		return reason
	}
	return truncateChatRuntimeText(payloadStringValue(payload["failure_reason_detail"]), 160)
}

func promptPreflightModelSummary(payload map[string]interface{}) string {
	provider := strings.TrimSpace(payloadStringValue(payload["resolved_provider"]))
	model := strings.TrimSpace(payloadStringValue(payload["resolved_model"]))
	switch {
	case provider != "" && model != "":
		return provider + " / " + model
	case model != "":
		return model
	default:
		return provider
	}
}

func promptPreflightBudgetSourceSummary(payload map[string]interface{}) string {
	return budgetSourceSummary(
		payloadStringValue(payload["budget_source"]),
		payloadStringValue(payload["budget_source_detail"]),
	)
}

func promptPreflightActiveTurnSummary(payload map[string]interface{}) string {
	if payload == nil {
		return ""
	}
	messageCount := intPayloadValue(payload, "active_turn_message_count")
	replayBlockCount := intPayloadValue(payload, "latest_replay_block_message_count")
	compacted := payloadBoolValue(payload, "active_turn_compacted")
	if messageCount <= 0 && replayBlockCount <= 0 && !compacted {
		return ""
	}
	parts := make([]string, 0, 3)
	if messageCount > 0 {
		parts = append(parts, fmt.Sprintf("messages=%d", messageCount))
	}
	if replayBlockCount > 0 {
		parts = append(parts, fmt.Sprintf("latest_replay_block=%d", replayBlockCount))
	}
	if compacted {
		parts = append(parts, "compacted=true")
	} else if messageCount > 0 || replayBlockCount > 0 {
		parts = append(parts, "compacted=false")
	}
	return strings.Join(parts, ", ")
}

func promptPreflightRecoverySummary(payload map[string]interface{}) string {
	if payload == nil {
		return ""
	}
	available := payloadBoolValue(payload, "replacement_history_available")
	applied := payloadBoolValue(payload, "replacement_history_applied")
	messageCount := intPayloadValue(payload, "replacement_history_message_count")
	if !available && !applied && messageCount <= 0 {
		return ""
	}
	parts := make([]string, 0, 2)
	switch {
	case applied:
		parts = append(parts, "已自动保存压缩后的上下文，可直接继续下一轮")
	case available:
		parts = append(parts, "已生成压缩后的恢复上下文")
	}
	if messageCount > 0 {
		parts = append(parts, fmt.Sprintf("history_messages=%d", messageCount))
	}
	return strings.Join(parts, " | ")
}

func teamSummaryFallbackReasonSummary(reason string) string {
	switch strings.TrimSpace(reason) {
	case "sessions_not_configured":
		return "lead summary 会话不可用，改用任务列表回退总结"
	case "team_not_available":
		return "未能加载 team 记录，改用任务列表回退总结"
	case "lead_session_missing":
		return "lead session 缺失，改用任务列表回退总结"
	case "lead_session_error":
		return "lead summary 执行失败，改用任务列表回退总结"
	case "lead_output_empty":
		return "lead 未返回总结内容，改用任务列表回退总结"
	default:
		return truncateChatRuntimeText(strings.TrimSpace(reason), 160)
	}
}

func renderTeamSummaryTimelineEvent(event runtimeevents.Event, teamID string) chatRuntimeTimelineEvent {
	summary := truncateChatRuntimeText(payloadStringValue(event.Payload["summary"]), 200)
	title := firstNonEmptyChatValue(teamID, "?")
	details := make([]string, 0, 8)
	fallback := strings.EqualFold(strings.TrimSpace(payloadStringValue(event.Payload["summary_source"])), "fallback")
	status := cell.StatusSuccess
	if fallback {
		title += " [fallback]"
		status = cell.StatusInfo
		if strings.EqualFold(strings.TrimSpace(payloadStringValue(event.Payload["error_type"])), "prompt_preflight") {
			title += " [prompt preflight]"
			status = cell.StatusError
		}
	}
	if summary != "" {
		title += " " + summary
	}
	if fallback {
		if strings.EqualFold(strings.TrimSpace(payloadStringValue(event.Payload["error_type"])), "prompt_preflight") {
			if reason := promptPreflightReasonSummary(event.Payload); reason != "" {
				details = append(details, "  原因: "+reason)
			}
			if model := promptPreflightModelSummary(event.Payload); model != "" {
				details = append(details, "  模型: "+model)
			}
			if budget := promptPreflightBudgetSourceSummary(event.Payload); budget != "" {
				details = append(details, "  预算: "+budget)
			}
			if recovery := promptPreflightRecoverySummary(event.Payload); recovery != "" {
				details = append(details, "  恢复: "+recovery)
			}
			if extras := runtimeContextSummaryLines(event.Payload, false); len(extras) > 0 {
				details = append(details, extras...)
			}
		} else if reason := teamSummaryFallbackReasonSummary(payloadStringValue(event.Payload["fallback_reason"])); reason != "" {
			details = append(details, "  fallback: "+reason)
		}
	}
	return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
		Kind: cell.TimelineTeam, Status: status, Tag: "[team summary]", Title: title, Details: details,
	}, fmt.Sprintf("team.summary:%s", teamID))
}

func extractPrefixedRuntimePayload(payload map[string]interface{}, prefix string) map[string]interface{} {
	if len(payload) == 0 {
		return nil
	}
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return nil
	}
	normalizedPrefix := prefix + "_"
	out := map[string]interface{}{}
	for key, value := range payload {
		key = strings.TrimSpace(key)
		if !strings.HasPrefix(key, normalizedPrefix) {
			continue
		}
		trimmed := strings.TrimPrefix(key, normalizedPrefix)
		if trimmed == "" {
			continue
		}
		out[trimmed] = value
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func chatRuntimeTaskAction(eventType string) string {
	switch strings.TrimSpace(eventType) {
	case "task.started":
		return "started"
	case "task.completed", "team.task.completed":
		return "completed"
	case "task.failed", "team.task.failed":
		return "failed"
	case "task.blocked", "team.task.blocked":
		return "blocked"
	default:
		return strings.TrimSpace(eventType)
	}
}

func truncateChatRuntimeText(text string, limit int) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if limit <= 0 || len([]rune(text)) <= limit {
		return text
	}
	runes := []rune(text)
	return strings.TrimSpace(string(runes[:limit])) + "..."
}

func intPayloadValue(payload map[string]interface{}, key string) int {
	if payload == nil {
		return 0
	}
	switch value := payload[key].(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	default:
		return 0
	}
}

func firstPositivePayloadInt(payload map[string]interface{}, keys ...string) int {
	if payload == nil {
		return 0
	}
	for _, key := range keys {
		if value := intPayloadValue(payload, key); value > 0 {
			return value
		}
	}
	return 0
}

func payloadFloatValue(payload map[string]interface{}, key string) (float64, bool) {
	if payload == nil {
		return 0, false
	}
	switch value := payload[key].(type) {
	case float64:
		return value, true
	case float32:
		return float64(value), true
	case int:
		return float64(value), true
	case int64:
		return float64(value), true
	case json.Number:
		parsed, err := value.Float64()
		return parsed, err == nil
	default:
		return 0, false
	}
}

func sanitizeInteractiveAsyncTeamLaunchResponse(content string) string {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return content
	}
	if !containsAnyChatMarker(trimmed,
		"后台开始工作",
		"后台开始执行",
		"我会在他们完成后",
		"完成后为你汇总",
		"完成后自动总结",
	) {
		return content
	}
	if !containsAnyChatMarker(trimmed,
		"如果你愿意",
		"你要我继续哪一种",
		"下一步可以继续",
	) {
		return content
	}

	lines := strings.Split(trimmed, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		current := strings.TrimSpace(line)
		if current == "" && len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) == "" {
			continue
		}
		if containsAnyChatMarker(current,
			"如果你愿意",
			"你要我继续哪一种",
			"下一步可以继续",
		) {
			break
		}
		if len(kept) > 0 && isChatOptionLine(current) {
			break
		}
		kept = append(kept, line)
	}

	sanitized := strings.TrimSpace(strings.Join(kept, "\n"))
	if sanitized == "" {
		sanitized = trimmed
	}
	if !containsAnyChatMarker(sanitized, "自动总结", "自动给你总结", "完成后为你汇总", "完成后自动给你总结") {
		sanitized += "\n\n我会继续跟踪团队进展，并在完成后自动给你总结结果。"
	}
	return sanitized
}

func containsAnyChatMarker(text string, markers ...string) bool {
	for _, marker := range markers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func isChatOptionLine(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	for _, prefix := range []string{"1.", "1..", "2.", "2..", "3.", "3..", "•"} {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

// approvalGrantFamily returns a family key for approval reuse. Tools in the
// same family share a single approval grant, so that once a user approves one
// call, subsequent calls of the same family are auto-approved within the
// configured scope (session or team).
//
// The family is derived from the tool's capabilities rather than a hardcoded
// name list, so that new tools are automatically covered as long as the
// capability resolver can classify them.
//
// Current families:
//   - "readonly_shell":   shell-like tools (shell, bash, execute_shell_command, …)
//     whose command is clearly read-only (whitelist match).
//   - "approved_shell":   shell-like tools whose command is not in the
//     read-only whitelist but also not in the dangerous
//     blacklist. The first call still requires manual
//     approval, but subsequent calls are auto-approved.
//   - "readonly_network": read-only tools that require network access
//     (web_search, sourcegraph, fetch, …).
func approvalGrantFamily(toolName string, argsJSON json.RawMessage) string {
	normalized := strings.ToLower(strings.TrimSpace(toolName))
	if normalized == "" {
		return ""
	}

	// Shell-like tools need special handling: we must inspect the actual
	// command to determine the risk level.
	if runtimepolicy.IsShellLikeToolName(normalized) {
		if isReadOnlyShellApprovalArgs(argsJSON) {
			return "readonly_shell"
		}
		if isApprovedShellApprovalArgs(argsJSON) {
			return "approved_shell"
		}
		return "" // dangerous shell command → no reuse
	}

	// Write-like tools never qualify for automatic approval reuse.
	if runtimepolicy.IsWriteLikeToolName(normalized) {
		return ""
	}

	// For all other tools, derive the family from capabilities.
	caps := runtimepolicy.DefaultCapabilityResolver{}.Resolve(
		runtimepolicy.EvalRequest{ToolName: normalized},
	)
	hasNetwork := false
	for _, cap := range caps {
		switch cap {
		case runtimepolicy.CapWriteFS, runtimepolicy.CapExecShell,
			runtimepolicy.CapExternalSideEffect, runtimepolicy.CapBackgroundTask:
			// Capabilities that imply mutation or side effects disqualify
			// the tool from automatic approval reuse.
			return ""
		case runtimepolicy.CapNetwork:
			hasNetwork = true
		}
	}

	if hasNetwork {
		return "readonly_network"
	}

	// Pure read-only tools without network access (e.g. view, grep, glob)
	// don't require approval in default mode, so no family is needed.
	return ""
}

func isReadOnlyShellApprovalArgs(argsJSON json.RawMessage) bool {
	if len(argsJSON) == 0 {
		return false
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(argsJSON, &payload); err != nil {
		return false
	}
	if mutated := extractApprovalStringSlice(payload["mutated_paths"]); len(mutated) > 0 {
		return false
	}
	command := payloadStringValue(payload["command"])
	if command == "" {
		return false
	}
	return isReadOnlyShellCommand(command)
}

// isApprovedShellApprovalArgs returns true for shell commands that are not
// clearly dangerous (not in the blacklist) but also not in the read-only
// whitelist. Such commands still require manual approval the first time, but
// once approved the grant is cached so subsequent calls are auto-approved.
func isApprovedShellApprovalArgs(argsJSON json.RawMessage) bool {
	if len(argsJSON) == 0 {
		return false
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(argsJSON, &payload); err != nil {
		return false
	}
	if mutated := extractApprovalStringSlice(payload["mutated_paths"]); len(mutated) > 0 {
		return false
	}
	command := payloadStringValue(payload["command"])
	if command == "" {
		return false
	}
	return !isDangerousShellCommand(command)
}

func extractApprovalStringSlice(value interface{}) []string {
	items, ok := value.([]interface{})
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		text := strings.TrimSpace(fmt.Sprintf("%v", item))
		if text != "" {
			out = append(out, text)
		}
	}
	return out
}

func isReadOnlyShellCommand(command string) bool {
	command = strings.TrimSpace(command)
	if command == "" {
		return false
	}
	if isDangerousShellCommand(command) {
		return false
	}

	lower := strings.ToLower(command)
	// Split on &&, ||, and ; to check each segment independently.
	// Each segment (after splitting on | for pipes) must be a read-only command.
	segments := splitShellChainSegments(lower)
	for _, segment := range segments {
		if !isReadOnlyShellSegment(segment) {
			return false
		}
	}
	return true
}

// isDangerousShellCommand returns true for commands that are clearly
// destructive or write-like. These commands are never eligible for
// automatic approval reuse.
func isDangerousShellCommand(command string) bool {
	command = strings.TrimSpace(command)
	if command == "" {
		return true
	}
	lower := strings.ToLower(command)

	// Block clearly dangerous write operations, regardless of &&/||/; structure.
	for _, marker := range []string{">>", "out-file", "set-content", "add-content", "copy-item", "move-item", "remove-item", "new-item", "rename-item", "invoke-webrequest", "curl ", "wget ", " start-process", "taskkill", " sed -i", " perl -pi", "git apply", "git commit", "git push"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	// Redirect operators are always write-like.
	for _, marker := range []string{">", "<"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	// Broad destructive keywords — dangerous regardless of chaining.
	// Match both in the middle (e.g. "&& rm …") and at the start (e.g. "rm …").
	for _, marker := range []string{"rm ", "del ", "move ", "copy ", "mkdir ", "rmdir "} {
		if strings.HasPrefix(lower, marker) || strings.Contains(lower, " "+marker) {
			return true
		}
	}
	return false
}

// splitShellChainSegments splits a command string on chain operators &&, ||, and ;.
// It handles the case where these appear inside quoted strings incorrectly by doing
// a simple split — this is acceptable because the read-only whitelist is conservative.
func splitShellChainSegments(command string) []string {
	var segments []string
	current := ""
	i := 0
	for i < len(command) {
		if i+1 < len(command) && command[i] == '&' && command[i+1] == '&' {
			if trimmed := strings.TrimSpace(current); trimmed != "" {
				segments = append(segments, trimmed)
			}
			current = ""
			i += 2
			continue
		}
		if i+1 < len(command) && command[i] == '|' && command[i+1] == '|' {
			if trimmed := strings.TrimSpace(current); trimmed != "" {
				segments = append(segments, trimmed)
			}
			current = ""
			i += 2
			continue
		}
		if command[i] == ';' {
			if trimmed := strings.TrimSpace(current); trimmed != "" {
				segments = append(segments, trimmed)
			}
			current = ""
			i++
			continue
		}
		current += string(command[i])
		i++
	}
	if trimmed := strings.TrimSpace(current); trimmed != "" {
		segments = append(segments, trimmed)
	}
	return segments
}

// isReadOnlyShellSegment checks whether a single chain segment (no &&, ||, ;)
// is read-only. A segment may still contain pipes (|), each pipe stage is checked.
func isReadOnlyShellSegment(segment string) bool {
	pipeStages := strings.Split(segment, "|")
	for _, stage := range pipeStages {
		stage = strings.TrimSpace(stage)
		if stage == "" {
			return false
		}
		fields := strings.Fields(stage)
		if len(fields) == 0 {
			return false
		}
		cmd := normalizeApprovalCommandName(fields[0])
		switch cmd {
		case "ls", "dir", "pwd", "cat", "type", "find", "findstr", "grep", "rg", "tree", "stat", "head", "tail", "wc",
			"get-childitem", "gci", "get-content", "gc", "select-string", "sls", "where-object", "sort-object", "measure-object",
			"format-table", "ft", "format-list", "fl", "resolve-path", "test-path", "cd", "chdir", "pushd", "popd", "echo", "printf",
			// Common always-read-only commands
			"which", "where", "command", "env", "printenv", "whoami", "hostname", "uname":
			continue
		case "git":
			if len(fields) < 2 {
				return false
			}
			switch strings.TrimSpace(fields[1]) {
			case "status", "diff", "log", "show", "branch", "stash", "remote", "config", "tag", "blame", "describe", "rev-parse", "ls-files", "ls-tree":
				continue
			default:
				return false
			}
		default:
			return false
		}
	}
	return true
}

func normalizeApprovalCommandName(command string) string {
	command = strings.TrimSpace(strings.Trim(command, `"'`))
	command = strings.TrimSuffix(command, ".exe")
	return strings.ToLower(command)
}

func approvalRequestPreviewLines(approval *runtimechat.ApprovalRequest) []string {
	if approval == nil || len(approval.ArgsJSON) == 0 {
		return nil
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(approval.ArgsJSON, &payload); err != nil {
		args := truncateChatRuntimeText(strings.TrimSpace(string(approval.ArgsJSON)), 200)
		if args == "" {
			return nil
		}
		return []string{"args=" + args}
	}
	lines := make([]string, 0, 4)
	if command := truncateChatRuntimeText(payloadStringValue(payload["command"]), 200); command != "" {
		lines = append(lines, "command="+command)
	}
	lines = append(lines, approvalBatchCommandPreviewLines(approval, payload)...)
	if workdir := truncateChatRuntimeText(payloadStringValue(payload["workdir"]), 120); workdir != "" {
		lines = append(lines, "workdir="+workdir)
	}
	if cwd := truncateChatRuntimeText(payloadStringValue(payload["cwd"]), 120); cwd != "" {
		lines = append(lines, "cwd="+cwd)
	}
	if len(lines) > 0 {
		return lines
	}
	for _, key := range []string{"url", "path", "query", "prompt"} {
		if value := truncateChatRuntimeText(payloadStringValue(payload[key]), 160); value != "" {
			lines = append(lines, key+"="+value)
			return lines
		}
	}
	// Plan-mode control calls carry decision/plan_path/notes instead of the
	// shell/file keys above; render those fields as readable lines instead of a
	// raw JSON dump. Gate on plan_path so unrelated tools that happen to carry a
	// `decision`/`notes` arg keep the generic preview.
	if planPath := truncateChatRuntimeText(payloadStringValue(payload["plan_path"]), 160); planPath != "" {
		planLines := make([]string, 0, 3)
		if decision := truncateChatRuntimeText(payloadStringValue(payload["decision"]), 40); decision != "" {
			planLines = append(planLines, "decision="+decision)
		}
		planLines = append(planLines, "plan_path="+planPath)
		if notes := truncateChatRuntimeText(payloadStringValue(payload["notes"]), 160); notes != "" {
			planLines = append(planLines, "notes="+notes)
		}
		return planLines
	}
	args := truncateChatRuntimeText(strings.TrimSpace(string(approval.ArgsJSON)), 200)
	if args != "" {
		lines = append(lines, "args="+args)
	}
	return lines
}

// approvalPreviewCommandLimit 是审批卡片最多逐条列出的批量命令数：其余命令
// 交给 [3]「查看完整参数」，避免长批处理把卡片挤爆。
const approvalPreviewCommandLimit = 6

// approvalBatchCommandPreviewLines 渲染 shell 批量形态（commands[]）：断路器
// 触发时把命中的命令段置顶为「触发命令」，随后逐条列出各命令。旧实现直接截断
// 原始 JSON，用户只能看到批处理里的第一条命令，这正是「gofmt 触发
// root_home_removal」这类误读的根源。
func approvalBatchCommandPreviewLines(approval *runtimechat.ApprovalRequest, payload map[string]interface{}) []string {
	commands := approvalexplain.ShellCommands(payload["commands"])
	if len(commands) == 0 {
		return nil
	}
	risky := ""
	if approval != nil && strings.HasPrefix(strings.ToLower(strings.TrimSpace(approval.Reason)), "shell_breaker") {
		if finding, ok := shellrisk.AssessCommands(commands).First(); ok {
			risky = strings.TrimSpace(finding.Segment)
		}
	}
	lines := make([]string, 0, len(commands)+2)
	if risky != "" {
		lines = append(lines, "risky_command="+truncateChatRuntimeText(risky, 200))
	}
	listed, skipped, skipDone := 0, 0, false
	for _, command := range commands {
		if !skipDone && risky != "" && strings.Contains(command, risky) {
			skipDone = true
			skipped++
			continue
		}
		if listed >= approvalPreviewCommandLimit {
			break
		}
		lines = append(lines, "command="+truncateChatRuntimeText(command, 200))
		listed++
	}
	if remaining := len(commands) - listed - skipped; remaining > 0 {
		lines = append(lines, "notes=其余 "+strconv.Itoa(remaining)+" 条命令请用 [3] 查看")
	}
	return lines
}

func interfaceSliceToStrings(value interface{}) []string {
	switch typed := value.(type) {
	case []string:
		return append([]string(nil), typed...)
	case []interface{}:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				out = append(out, strings.TrimSpace(text))
			}
		}
		return out
	default:
		return nil
	}
}

func chatToolArgPreview(payload map[string]interface{}) string {
	if payload == nil {
		return ""
	}
	return truncateChatRuntimeText(payloadStringValue(payload["arg_preview"]), 72)
}

func compactToolContextLines(payload map[string]interface{}) []string {
	if payload == nil {
		return nil
	}
	extras := make([]string, 0, 5)
	if filePath := compactToolDisplaySegment(payloadStringValue(payload["display_file_path"])); filePath != "" {
		extras = append(extras, "  file_path: "+filePath)
	}
	if workdir := truncateChatRuntimeText(payloadStringValue(payload["workdir"]), 160); workdir != "" {
		extras = append(extras, "  workdir: "+workdir)
	} else if cwd := truncateChatRuntimeText(payloadStringValue(payload["cwd"]), 160); cwd != "" {
		extras = append(extras, "  cwd: "+cwd)
	}
	if shell := truncateChatRuntimeText(chatToolShellDisplay(payload), 180); shell != "" {
		extras = append(extras, "  shell: "+shell)
	}
	if code := strings.TrimSpace(payloadStringValue(payload["error_code"])); code != "" {
		diagnostic := code
		if _, ok := payload["retryable"]; ok {
			diagnostic += fmt.Sprintf(" (retryable=%t)", payloadBoolValue(payload, "retryable"))
		}
		extras = append(extras, "  diagnostic: "+diagnostic)
	}
	if action := truncateChatRuntimeText(payloadStringValue(payload["next_action"]), 220); action != "" {
		extras = append(extras, "  action: "+action)
	}
	if len(extras) == 0 {
		return nil
	}
	return extras
}

func chatToolShellDisplay(payload map[string]interface{}) string {
	if payload == nil {
		return ""
	}
	if display := strings.TrimSpace(payloadStringValue(payload["shell_display"])); display != "" {
		return display
	}
	shellType := strings.TrimSpace(payloadStringValue(payload["shell_type"]))
	shellPath := strings.TrimSpace(payloadStringValue(payload["shell_path"]))
	switch {
	case shellType != "" && shellPath != "":
		return shellType + " (" + shellPath + ")"
	case shellType != "":
		return shellType
	case shellPath != "":
		return shellPath
	default:
		return ""
	}
}

func chatToolDivider(label string) string {
	label = strings.TrimSpace(label)
	if label == "" {
		return strings.Repeat("─", 72)
	}
	content := " " + label + " "
	width := 72
	runeCount := len([]rune(content))
	if runeCount >= width {
		return content
	}
	left := (width - runeCount) / 2
	right := width - runeCount - left
	return strings.Repeat("─", left) + content + strings.Repeat("─", right)
}

func chatToolSummaryLines(payload map[string]interface{}) []string {
	if payload == nil {
		return nil
	}
	errText := payloadStringValue(payload["error"])
	maxLines := chatToolSummaryLineLimit(payload)
	if maxLines <= 0 {
		maxLines = 3
	}

	lines := interfaceSliceToStrings(payload["summary_lines"])
	if len(lines) == 0 {
		summary := payloadStringValue(payload["summary"])
		if summary != "" {
			lines = strings.Split(strings.ReplaceAll(summary, "\r\n", "\n"), "\n")
		}
	}

	maxChars := chatToolSummaryTextLimit(payload)
	out := make([]string, 0, maxLines)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		out = append(out, truncateChatRuntimeText(trimmed, maxChars))
		if len(out) == maxLines {
			return out
		}
	}
	if len(out) > 0 {
		if errText != "" && isGenericChatToolFailureSummary(out) {
			return []string{truncateChatRuntimeText("failed: "+errText, maxChars)}
		}
		return out
	}

	if errText != "" {
		return []string{truncateChatRuntimeText("failed: "+errText, maxChars)}
	}
	return nil
}

func chatToolSummaryLineLimit(payload map[string]interface{}) int {
	if strings.EqualFold(strings.TrimSpace(payloadStringValue(payload["tool_name"])), "todos") {
		return 32
	}
	switch toolresult.NormalizeSource(payloadStringValue(payload[toolresult.SourceKey])) {
	case toolresult.SourceMeta, toolresult.SourceMCP, toolresult.SourceBroker:
		return 2
	default:
		return 3
	}
}

func chatToolSummaryTextLimit(payload map[string]interface{}) int {
	if strings.EqualFold(strings.TrimSpace(payloadStringValue(payload["tool_name"])), "todos") {
		return 240
	}
	return 120
}

func chatLLMRequestToolAvailabilityHint(payload map[string]interface{}) string {
	if payload == nil {
		return ""
	}
	raw, ok := payload["tool_availability"].(map[string]interface{})
	if !ok || len(raw) == 0 {
		return ""
	}
	names := interfaceSliceToStrings(raw["requires_active_team_run"])
	if len(names) == 0 {
		return ""
	}
	preview := names
	extraCount := 0
	if len(preview) > 4 {
		extraCount = len(preview) - 4
		preview = preview[:4]
	}
	line := fmt.Sprintf("[tools] %d team-run tool(s) require team_run_create + team_run_start first", len(names))
	if len(preview) > 0 {
		line += ": " + strings.Join(preview, ", ")
		if extraCount > 0 {
			line += fmt.Sprintf(", +%d more", extraCount)
		}
	}
	return truncateChatRuntimeText(line, 200)
}

func formatRuntimeLLMRequestDebugInfo(event runtimeevents.Event) string {
	switch event.Type {
	case runtimechat.EventLLMRequestStarted, "llm.request.started":
		return formatRuntimeLLMRequestStartedDebugInfo(event)
	case runtimechat.EventLLMRequestFinished, "llm.request.finished":
		return formatRuntimeLLMRequestFinishedDebugInfo(event)
	default:
		return ""
	}
}

func formatRuntimeLLMRequestStartedDebugInfo(event runtimeevents.Event) string {
	if len(event.Payload) == 0 {
		return ""
	}
	parts := make([]string, 0, 8)
	if traceID := strings.TrimSpace(firstNonEmptyChatValue(event.TraceID, payloadStringValue(event.Payload["trace_id"]))); traceID != "" {
		parts = append(parts, "trace_id="+traceID)
	}
	if step := strings.TrimSpace(payloadStringValue(event.Payload["step"])); step != "" {
		parts = append(parts, "step="+step)
	}
	if summary := firstNonEmptyChatValue(
		strings.TrimSpace(payloadStringValue(event.Payload["prompt_layout_summary"])),
		strings.TrimSpace(payloadStringValue(event.Payload["prompt_layout"])),
	); summary != "" {
		parts = append(parts, "prompt_layout_summary="+truncateChatRuntimeText(summary, 200))
	}
	if instructionTokens := intPayloadValue(event.Payload, "instruction_tokens"); instructionTokens > 0 {
		parts = append(parts, fmt.Sprintf("prompt_layout_instruction_tokens=%d", instructionTokens))
	}
	if totalTokens := intPayloadValue(event.Payload, "total_tokens"); totalTokens > 0 {
		parts = append(parts, fmt.Sprintf("prompt_layout_total_tokens=%d", totalTokens))
	}
	if layoutLength := intPayloadValue(event.Payload, "prompt_layout_length"); layoutLength > 0 {
		parts = append(parts, fmt.Sprintf("prompt_layout_length=%d", layoutLength))
	}
	if totalChars := intPayloadValue(event.Payload, "total_message_chars"); totalChars > 0 {
		parts = append(parts, fmt.Sprintf("total_message_chars=%d", totalChars))
	}
	if budget := intPayloadValue(event.Payload, "prompt_budget"); budget > 0 {
		parts = append(parts, fmt.Sprintf("prompt_budget=%d", budget))
	}
	if window := intPayloadValue(event.Payload, "context_window_tokens"); window > 0 {
		parts = append(parts, fmt.Sprintf("context_window_tokens=%d", window))
	}
	if source := strings.TrimSpace(payloadStringValue(event.Payload["budget_source"])); source != "" {
		parts = append(parts, "budget_source="+truncateChatRuntimeText(source, 80))
	}
	if fingerprint := strings.TrimSpace(payloadStringValue(event.Payload["tool_surface_fingerprint"])); fingerprint != "" {
		parts = append(parts, "tool_surface_fingerprint="+truncateChatRuntimeText(fingerprint, 80))
	}
	parts = appendContextProjectionDebugFields(parts, event.Payload)
	if len(parts) == 0 {
		return ""
	}
	return "[llm-debug] request_started " + strings.Join(parts, " ")
}

// appendContextProjectionDebugFields mirrors the context ledger's E/A/P
// decision inputs into the [llm-debug] lines so any send-gate decision is
// explainable from the session log alone (2026-10-11 incident fix).
func appendContextProjectionDebugFields(parts []string, payload map[string]interface{}) []string {
	if len(payload) == 0 {
		return parts
	}
	if tokens := intPayloadValue(payload, "context_projection_tokens"); tokens > 0 {
		parts = append(parts, fmt.Sprintf("context_projection_tokens=%d", tokens))
	}
	if source := strings.TrimSpace(payloadStringValue(payload["context_projection_source"])); source != "" {
		parts = append(parts, "context_projection_source="+truncateChatRuntimeText(source, 40))
	}
	if anchor := intPayloadValue(payload, "context_anchor_tokens"); anchor > 0 {
		parts = append(parts, fmt.Sprintf("context_anchor_tokens=%d", anchor))
	}
	if estimate := intPayloadValue(payload, "context_estimate_tokens"); estimate > 0 {
		parts = append(parts, fmt.Sprintf("context_estimate_tokens=%d", estimate))
	}
	if invalid := strings.TrimSpace(payloadStringValue(payload["context_projection_invalid_reason"])); invalid != "" {
		parts = append(parts, "context_projection_invalid_reason="+truncateChatRuntimeText(invalid, 40))
	}
	return parts
}

func formatRuntimeLLMRequestFinishedDebugInfo(event runtimeevents.Event) string {
	if len(event.Payload) == 0 {
		return ""
	}
	parts := make([]string, 0, 8)
	if traceID := strings.TrimSpace(firstNonEmptyChatValue(event.TraceID, payloadStringValue(event.Payload["trace_id"]))); traceID != "" {
		parts = append(parts, "trace_id="+traceID)
	}
	if step := strings.TrimSpace(payloadStringValue(event.Payload["step"])); step != "" {
		parts = append(parts, "step="+step)
	}
	if _, ok := event.Payload["success"]; ok {
		parts = append(parts, fmt.Sprintf("success=%t", payloadBoolValue(event.Payload, "success")))
	}
	if promptTokens := intPayloadValue(event.Payload, "usage_prompt_tokens"); promptTokens > 0 {
		parts = append(parts, fmt.Sprintf("usage_prompt_tokens=%d", promptTokens))
	}
	if completionTokens := intPayloadValue(event.Payload, "usage_completion_tokens"); completionTokens > 0 {
		parts = append(parts, fmt.Sprintf("usage_completion_tokens=%d", completionTokens))
	}
	if totalTokens := intPayloadValue(event.Payload, "usage_total_tokens"); totalTokens > 0 {
		parts = append(parts, fmt.Sprintf("usage_total_tokens=%d", totalTokens))
	}
	if cachedTokens := intPayloadValue(event.Payload, "usage_cached_tokens"); cachedTokens > 0 {
		parts = append(parts, fmt.Sprintf("usage_cached_tokens=%d", cachedTokens))
	}
	if cacheReadTokens := intPayloadValue(event.Payload, "usage_cache_read_tokens"); cacheReadTokens > 0 {
		parts = append(parts, fmt.Sprintf("usage_cache_read_tokens=%d", cacheReadTokens))
	}
	if cacheCreationTokens := intPayloadValue(event.Payload, "usage_cache_creation_tokens"); cacheCreationTokens > 0 {
		parts = append(parts, fmt.Sprintf("usage_cache_creation_tokens=%d", cacheCreationTokens))
	}
	if _, ok := event.Payload["usage_cache_read_reported"]; ok {
		parts = append(parts, fmt.Sprintf("usage_cache_read_reported=%t", payloadBoolValue(event.Payload, "usage_cache_read_reported")))
	}
	if ratio, ok := payloadFloatValue(event.Payload, "usage_cache_hit_ratio"); ok {
		parts = append(parts, fmt.Sprintf("usage_cache_hit_ratio=%.4f", ratio))
	} else if cachedTokens := firstPositivePayloadInt(event.Payload, "usage_cache_read_tokens", "usage_cached_tokens"); cachedTokens > 0 {
		// 分母是完整输入总量；旧载荷无该字段时退化为 prompt（包含式口径等价）。
		inputTotal := intPayloadValue(event.Payload, "usage_input_total_tokens")
		if inputTotal <= 0 {
			inputTotal = intPayloadValue(event.Payload, "usage_prompt_tokens")
		}
		if inputTotal > 0 {
			parts = append(parts, fmt.Sprintf("usage_cache_hit_ratio=%.4f", float64(cachedTokens)/float64(inputTotal)))
		}
	}
	if status := strings.TrimSpace(payloadStringValue(event.Payload["usage_cache_status"])); status != "" {
		parts = append(parts, "usage_cache_status="+truncateChatRuntimeText(status, 80))
	}
	if reasoningTokens := intPayloadValue(event.Payload, "usage_reasoning_tokens"); reasoningTokens > 0 {
		parts = append(parts, fmt.Sprintf("usage_reasoning_tokens=%d", reasoningTokens))
	}
	if source := strings.TrimSpace(payloadStringValue(event.Payload["usage_source"])); source != "" {
		parts = append(parts, "usage_source="+truncateChatRuntimeText(source, 80))
	}
	if errText := strings.TrimSpace(payloadStringValue(event.Payload["error"])); errText != "" {
		parts = append(parts, "error="+strconv.Quote(truncateChatRuntimeText(errText, 240)))
	}
	parts = appendContextProjectionDebugFields(parts, event.Payload)
	if len(parts) == 0 {
		return ""
	}
	return "[llm-debug] request_finished " + strings.Join(parts, " ")
}

// renderToolProgressTimelineEvent formats live tool.progress notifications.
// Progress is high-frequency and live-only; keep the line compact.
func renderToolProgressTimelineEvent(event runtimeevents.Event) chatRuntimeTimelineEvent {
	toolName := firstNonEmptyChatValue(runtimeEventToolName(event), "tool")
	message := truncateChatRuntimeText(payloadStringValue(event.Payload["message"]), 120)
	partialRaw := payloadStringValue(event.Payload["partial"])
	partial := truncateChatRuntimeText(partialRaw, 80)
	percent, hasPercent := payloadFloatValue(event.Payload, "percent")
	isStream := payloadBoolValue(event.Payload, "stream")
	if isStream && payloadBoolValue(event.Payload, toolprotocol.MetadataOutputMirrored) {
		// The local output mirror already rendered these bytes. Keep the event for
		// ACP/SSE consumers and stage updates, but avoid a duplicate chat line.
		return chatRuntimeTimelineEvent{}
	}
	channel := payloadStringValue(event.Payload["stream_channel"])
	phase := payloadStringValue(event.Payload["phase"])
	chunkIndex, hasChunk := payloadFloatValue(event.Payload, "stream_chunk_index")

	label := "Progress"
	if isStream {
		label = "Stream"
	} else if phase == "start" {
		label = "Start"
	} else if phase == "finish" {
		label = "Finish"
	}
	parts := []string{label, toolName}
	if isStream && channel != "" && channel != "combined" {
		parts = append(parts, channel)
	}
	if hasPercent && percent > 0 {
		if percent == float64(int(percent)) {
			parts = append(parts, fmt.Sprintf("%d%%", int(percent)))
		} else {
			parts = append(parts, fmt.Sprintf("%.1f%%", percent))
		}
	}
	if message != "" && !isStream {
		parts = append(parts, message)
	} else if message != "" && isStream && partial == "" {
		parts = append(parts, message)
	}
	if partial != "" {
		// Stream chunks are the primary content; keep them readable.
		if isStream {
			parts = append(parts, strings.TrimRight(partial, "\r\n"))
		} else {
			parts = append(parts, "("+partial+")")
		}
	}
	if len(parts) == 2 && message == "" && partial == "" && !(hasPercent && percent > 0) {
		// Bare tool name with no details is noise; skip.
		return chatRuntimeTimelineEvent{}
	}
	callID := payloadStringValue(event.Payload["tool_call_id"])
	dedup := firstNonEmptyChatValue(callID, toolName) + ":" + message + ":" + partial
	if isStream {
		// Prefer chunk index so successive stream lines are not over-deduped.
		if hasChunk {
			dedup = firstNonEmptyChatValue(callID, toolName) + ":stream:" + fmt.Sprintf("%.0f", chunkIndex)
		} else {
			dedup = firstNonEmptyChatValue(callID, toolName) + ":stream:" + partial
		}
	} else if hasPercent && percent > 0 {
		dedup += fmt.Sprintf(":%.0f", percent)
	} else if phase != "" {
		dedup += ":" + phase
	}
	status := cell.StatusRunning
	if phase == "finish" {
		status = cell.StatusSuccess
	}
	return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
		Kind:               cell.TimelineProgress,
		Status:             status,
		Marker:             "• ",
		SuppressKindPrefix: true,
		Title:              strings.Join(parts, " "),
	}, "tool.progress:"+dedup)
}

// chatToolProgressStageDetail builds a short composer stage label from progress.
func chatToolProgressStageDetail(event runtimeevents.Event) string {
	toolName := runtimeEventToolName(event)
	if toolName == "" {
		return ""
	}
	if payloadBoolValue(event.Payload, "stream") {
		partial := truncateChatRuntimeText(payloadStringValue(event.Payload["partial"]), 40)
		if partial != "" {
			return toolName + " " + strings.TrimRight(partial, "\r\n")
		}
		if channel := payloadStringValue(event.Payload["stream_channel"]); channel != "" {
			return toolName + " stream:" + channel
		}
		return toolName + " stream"
	}
	message := truncateChatRuntimeText(payloadStringValue(event.Payload["message"]), 48)
	percent, hasPercent := payloadFloatValue(event.Payload, "percent")
	if hasPercent && percent > 0 {
		if message != "" {
			return fmt.Sprintf("%s %d%% %s", toolName, int(percent), message)
		}
		return fmt.Sprintf("%s %d%%", toolName, int(percent))
	}
	if message != "" {
		return toolName + " " + message
	}
	if phase := payloadStringValue(event.Payload["phase"]); phase != "" {
		return toolName + " " + phase
	}
	return toolName
}

func renderSubagentCompletedTimelineEvent(event runtimeevents.Event) cell.TimelineEvent {
	payload := event.Payload
	agentID := firstNonEmptyChatValue(payloadStringValue(payload["agent_id"]), payloadStringValue(payload["role"]), strings.TrimSpace(event.SessionID))
	parts := []string{fmt.Sprintf("completed %s", agentID)}
	if difficulty := strings.TrimSpace(payloadStringValue(payload["difficulty"])); difficulty != "" {
		parts = append(parts, "difficulty="+difficulty)
	}
	if provider := strings.TrimSpace(payloadStringValue(payload["route_provider"])); provider != "" {
		parts = append(parts, "provider="+provider)
	}
	if model := strings.TrimSpace(payloadStringValue(payload["route_model"])); model != "" {
		parts = append(parts, "model="+model)
	}
	if effort := strings.TrimSpace(payloadStringValue(payload["route_reasoning_effort"])); effort != "" {
		parts = append(parts, "reasoning="+effort)
	}
	if permissionMode := strings.TrimSpace(payloadStringValue(payload["permission_mode"])); permissionMode != "" {
		parts = append(parts, "permission_mode="+permissionMode)
	}
	if source := strings.TrimSpace(payloadStringValue(payload["route_source"])); source != "" {
		parts = append(parts, "route_source="+source)
	}
	if totalTokens := intPayloadValue(payload, "usage_total_tokens"); totalTokens > 0 {
		parts = append(parts, fmt.Sprintf("usage_total_tokens=%d", totalTokens))
	}
	if warnings := stringSliceValueAny(payload["route_warnings"]); len(warnings) > 0 {
		parts = append(parts, "warnings="+strings.Join(warnings, ","))
	}
	return cell.TimelineEvent{
		Kind: cell.TimelineTask, Status: cell.StatusSuccess, Tag: "[subagent]", Title: strings.Join(parts, " "),
	}
}

func renderTaskRouteResolvedTimelineEvent(event runtimeevents.Event, teamID string) chatRuntimeTimelineEvent {
	payload := event.Payload
	taskID := firstNonEmptyChatValue(payloadStringValue(payload["task_id"]), "?")
	assignee := firstNonEmptyChatValue(payloadStringValue(payload["assignee"]), payloadStringValue(payload["agent_id"]))
	parts := []string{fmt.Sprintf("resolved %s", taskID)}
	if assignee != "" {
		parts = append(parts, "@"+assignee)
	}
	if difficulty := strings.TrimSpace(payloadStringValue(payload["difficulty"])); difficulty != "" {
		parts = append(parts, "difficulty="+difficulty)
	}
	if provider := strings.TrimSpace(payloadStringValue(payload["route_provider"])); provider != "" {
		parts = append(parts, "provider="+provider)
	}
	if model := strings.TrimSpace(payloadStringValue(payload["route_model"])); model != "" {
		parts = append(parts, "model="+model)
	}
	if effort := strings.TrimSpace(payloadStringValue(payload["route_reasoning_effort"])); effort != "" {
		parts = append(parts, "reasoning="+effort)
	}
	if source := strings.TrimSpace(payloadStringValue(payload["route_source"])); source != "" {
		parts = append(parts, "route_source="+source)
	}
	attempt := intPayloadValue(payload, "route_attempt")
	if attempt > 0 {
		parts = append(parts, fmt.Sprintf("attempt=%d", attempt))
	}
	if payloadBoolValue(payload, "disabled") {
		parts = append(parts, "disabled=true")
	}
	if payloadBoolValue(payload, "strict") {
		parts = append(parts, "strict=true")
	}
	if payloadBoolValue(payload, "fallback_used") || payloadBoolValue(payload, "fallback") {
		parts = append(parts, "fallback=true")
	}
	if reason := strings.TrimSpace(payloadStringValue(payload["fallback_reason"])); reason != "" {
		parts = append(parts, "fallback_reason="+truncateChatRuntimeText(reason, 80))
	}
	if warnings := stringSliceValueAny(payload["route_warnings"]); len(warnings) > 0 {
		parts = append(parts, "warnings="+strings.Join(warnings, ","))
	}
	eventStatus := cell.StatusSuccess
	if routeError := strings.TrimSpace(payloadStringValue(payload["route_error"])); routeError != "" {
		parts = append(parts, "error="+truncateChatRuntimeText(routeError, 120))
		eventStatus = cell.StatusError
	}
	return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
		Kind: cell.TimelineTask, Status: eventStatus, Tag: "[task route]", Title: strings.Join(parts, " "),
	}, fmt.Sprintf("%s:%s:%s:%d", team.TaskRouteResolvedEvent, teamID, taskID, attempt))
}

func renderApprovalRequestedTimelineEvent(event runtimeevents.Event) chatRuntimeTimelineEvent {
	payload := event.Payload
	toolName := firstNonEmptyChatValue(payloadStringValue(payload["tool_name"]), "tool")
	details := make([]string, 0, 4)
	for _, line := range approvalRequestContextLines(payload) {
		if line = strings.TrimSpace(line); line != "" {
			details = append(details, "  "+line)
		}
	}
	return typedChatRuntimeTimelineEvent(cell.TimelineEvent{
		Kind:    cell.TimelineApproval,
		Status:  cell.StatusPending,
		Title:   toolName,
		Details: details,
	}, "")
}

func chatToolPostCommandHint(payload map[string]interface{}) string {
	return ""
}

func prefixExecutionBullet(line string) string {
	line = strings.TrimRight(line, "\n")
	if strings.TrimSpace(line) == "" {
		return ""
	}
	if strings.HasPrefix(strings.TrimSpace(line), "• ") {
		return line
	}
	return "• " + line
}

func renderChatReasoningTimelineEvent(event runtimeevents.Event) chatRuntimeTimelineEvent {
	block := runtimetypes.ReasoningBlockFromMap(event.Payload["reasoning"])
	if block == nil {
		return chatRuntimeTimelineEvent{}
	}
	stepLabel := payloadStringValue(event.Payload["step"])
	if stepLabel == "" {
		if stepValue, ok := event.Payload["step"].(int); ok && stepValue > 0 {
			stepLabel = fmt.Sprintf("%d", stepValue)
		}
	}
	return chatReasoningTimelineEvent(strings.TrimSpace(event.TraceID), stepLabel, block)
}

func chatReasoningTimelineEvent(traceID, stepLabel string, block *runtimetypes.ReasoningBlock) chatRuntimeTimelineEvent {
	if block == nil {
		return chatRuntimeTimelineEvent{}
	}
	lines := chatReasoningLines(block)
	if len(lines) == 0 {
		return chatRuntimeTimelineEvent{}
	}
	stepLabel = strings.TrimSpace(stepLabel)
	keyParts := []string{"assistant.reasoning", strings.TrimSpace(traceID), stepLabel, strings.TrimSpace(block.DisplayText())}
	return documentedChatRuntimeTimelineEvent(chatReasoningTimelineDocument(lines), strings.Join(keyParts, ":"))
}

func chatReasoningTimelineDocument(lines []string) render.Document {
	rendered := make([]render.Line, 0, len(lines))
	for index, line := range lines {
		if index == 0 || index == len(lines)-1 {
			rendered = append(rendered, render.Line{Spans: []render.Span{{
				Text: line, Style: render.Style{Role: string(style.RoleReasoning)},
			}}})
			continue
		}
		if strings.HasPrefix(line, "[reasoning]") {
			rendered = append(rendered, render.Line{Spans: []render.Span{
				{Text: "[reasoning]", Style: render.Style{Role: string(style.RoleReasoning), Bold: true}},
				{Text: strings.TrimPrefix(line, "[reasoning]"), Style: render.Style{Role: string(style.RoleTextMuted)}},
			}})
			continue
		}
		rendered = append(rendered, render.Line{Spans: []render.Span{{
			Text: line, Style: render.Style{Role: string(style.RoleTextSecondary)},
		}}})
	}
	return render.LinesDoc(rendered...)
}

func chatReasoningLines(block *runtimetypes.ReasoningBlock) []string {
	rendered := chatReasoningRenderText(block, nil)
	if rendered == "" {
		return nil
	}
	return strings.Split(rendered, "\n")
}

// chatReasoningRenderText renders a complete reasoning supplement block
// (divider + meta + content + end divider). When the block's visible text
// looks like markdown, it is parsed and styled via the provided formatter
// instead of being emitted as trimmed plain-text lines.
func chatReasoningRenderText(block *runtimetypes.ReasoningBlock, formatter *formatter.MarkdownFormatter) string {
	if block == nil || !chatReasoningHasVisibleContent(block) {
		return ""
	}
	lines := []string{chatToolDivider("reasoning")}
	if meta := chatReasoningMetaLine(block); meta != "" {
		lines = append(lines, meta)
	}
	if content := chatReasoningRenderContent(block.DisplayText(), formatter, "  "); content != "" {
		lines = append(lines, content)
	} else if strings.TrimSpace(block.OpaqueState) != "" {
		lines = append(lines, "  provider 返回了不可显示的 reasoning state，已保留续接信息。")
	}
	if len(lines) == 1 {
		return ""
	}
	lines = append(lines, chatToolDivider("end reasoning"))
	return strings.Join(lines, "\n")
}

// chatReasoningRenderContent renders the reasoning block's visible text.
// When the content looks like markdown it is parsed and styled with the
// provided formatter; otherwise it falls back to the legacy trimmed
// plain-text lines. Every non-empty output line receives the caller-chosen
// indent so the markdown document keeps the same visual alignment as the
// plain-text path. Markdown rendering needs the whole document (fenced code
// blocks, multi-line spans), so the ANSI output is not re-split, trimmed or
// truncated per line.
func chatReasoningRenderContent(display string, formatter *formatter.MarkdownFormatter, indent string) string {
	// Normalize CR line endings (CRLF and bare CR) to LF before any display
	// work: band rows, terminal copies and markdown parsing all expect plain
	// newlines. Otherwise the reasoning source leaks carriage returns into the
	// copied output and blocks equality-based delta reconciliation.
	display = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(display, "\r\n", "\n"), "\r", "\n"))
	if display == "" {
		return ""
	}
	if formatter != nil && formatter.IsMarkdown(display) {
		rendered := strings.TrimRight(formatter.Format(display), "\n")
		if rendered == "" {
			return ""
		}
		lines := strings.Split(rendered, "\n")
		var builder strings.Builder
		for i, line := range lines {
			if i > 0 {
				builder.WriteString("\n")
			}
			if line != "" {
				builder.WriteString(indent)
				builder.WriteString(line)
			}
		}
		return builder.String()
	}
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(display, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lines = append(lines, indent+truncateChatRuntimeText(trimmed, 160))
	}
	return strings.Join(lines, "\n")
}

func chatReasoningHasVisibleContent(block *runtimetypes.ReasoningBlock) bool {
	if block == nil {
		return false
	}
	if strings.TrimSpace(block.DisplayText()) != "" {
		return true
	}
	if strings.TrimSpace(block.OpaqueState) != "" {
		return true
	}
	return false
}

func isReasoningStreamDeltaBlock(block *runtimetypes.ReasoningBlock) bool {
	if block == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(block.Format), "stream_delta")
}

func chatReasoningMetaLine(block *runtimetypes.ReasoningBlock) string {
	if block == nil {
		return ""
	}
	parts := make([]string, 0, 2)
	if block.ReplayRequired {
		parts = append(parts, "replay=required")
	}
	if strings.TrimSpace(block.DisplayText()) == "" && strings.TrimSpace(block.OpaqueState) != "" {
		parts = append(parts, "visibility=opaque")
	}
	if len(parts) == 0 {
		return ""
	}
	return "[reasoning] " + strings.Join(parts, " ")
}

func isGenericChatToolFailureSummary(lines []string) bool {
	if len(lines) == 0 {
		return false
	}
	normalized := strings.ToLower(strings.Join(lines, " "))
	normalized = strings.Join(strings.Fields(normalized), " ")
	if normalized == "tool returned no output." {
		return true
	}
	return strings.Contains(normalized, "failed before producing output.")
}

func payloadBoolValue(payload map[string]interface{}, key string) bool {
	if payload == nil {
		return false
	}
	value, ok := payload[key]
	if !ok {
		return false
	}
	boolean, _ := value.(bool)
	return boolean
}
