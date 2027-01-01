package commands

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/formatter"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/functions"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/style"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	runtimeexecutor "github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/foldertrust"
	gatewayagent "github.com/wwsheng009/ai-agent-runtime/internal/gateway/agent"
	runtimegoal "github.com/wwsheng009/ai-agent-runtime/internal/goal"
	"github.com/wwsheng009/ai-agent-runtime/internal/knowledge"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	runtimeprofileinput "github.com/wwsheng009/ai-agent-runtime/internal/profileinput"
	runtimeprompt "github.com/wwsheng009/ai-agent-runtime/internal/prompt"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqlitedriver"
	runtimetools "github.com/wwsheng009/ai-agent-runtime/internal/tools"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const chatSessionMetaLabelWidth = 18

// ChatSession 聊天会话状态
// chatGoalReconcileFingerprint 是 goal 增量扫描的前缀有效性守卫：
// 消息列表整体替换（compact/restore/backtrack）几乎必然改变末条消息的
// 角色/内容长度或列表长度；碰撞时的退化行为是多扫一遍（幂等 Put）。
type chatGoalReconcileFingerprint struct {
	length          int
	lastRole        string
	lastContentSize int
}

type ChatSession struct {
	codexResponses  runtimellm.CodexResponsesTransport
	ProviderName    string
	Provider        config.Provider
	Adapter         adapter.ProtocolAdapter
	Model           string
	ReasoningEffort string
	// TurnBudgetTokens 是 --budget-tokens 指定的单轮 token 预算（PR-4 §6.4）；
	// 0 表示不限制，由 buildLocalChatLoopConfig 注入会话 actor 的 LoopReActConfig。
	TurnBudgetTokens int
	// P2-1：goal 完成度 reconciler 的增量扫描状态（仅 turn goroutine 访问）。
	// 消息列表 append 时前缀扫描结果持续有效；compact/restore/backtrack 等
	// 整体替换由 fingerprint 守卫检出并退化为全量重扫。lastCompleted 携带
	// 已扫前缀的「最后一条 completed goal」，使增量扫描与全量扫描语义严格
	// 等价（last-wins）。
	goalReconcileScanned       int
	goalReconcileFingerprint   chatGoalReconcileFingerprint
	goalReconcileLastCompleted *runtimegoal.SessionGoal
	// goalContinuationAttempt 是当前进程内 goal 自动续跑的进行中尝试序号
	// （0=不在续跑）；状态栏据此显示 attempt N（配置安全阀时 N/M）。主
	// goroutine（自动续跑循环）写入，状态栏刷新 ticker 并发读取，故用 atomic。
	goalContinuationAttempt atomic.Int32
	// goalMaxContinuations 是自动续跑安全阀（0=不限制，对齐 Codex 的
	// continue_if_idle）；来自 runtime.yaml 的 goal.maxConsecutiveContinuations。
	// 见 docs/plan/aicli-goal-continuation-codex-alignment-plan-20261014.md。
	goalMaxContinuations int
	// goalKickPending 表示 resume/恢复态作答后请求的一次性续跑尚未消费；
	// goalKickWatchActive 保证同一时刻只有一个就绪 watcher；
	// goalKickHoldNoted 保证一笔待消费 kick 的被挡原因只写一条 debug 日志；
	// goalContinuationUnavailableWarned 让"update_goal 不可用"提示只出现一次。
	goalKickPending                   atomic.Bool
	goalKickWatchActive               atomic.Bool
	goalKickHoldNoted                 atomic.Bool
	goalContinuationUnavailableWarned atomic.Bool
	// goalContinuationDisarmed 是进程内 rearm 闸（DSH goal 借鉴 G4，见
	// docs/analysis/dsh-goal-domain-vs-aar-goal-20261017.md §2.3/G4）：恢复
	// 含 active goal 的历史会话后置位——用户发任意消息不再触发自动续跑，
	// 直到 /goal resume 或用户在消息中明示继续（收尾清单，见
	// chat_goal_auto_continue.go 的 goalContinueIntentPhrases）重新武装。
	// 进程局部，不落库；disarmed 期间状态栏显示 "Goal idle (/goal resume)"。
	goalContinuationDisarmed atomic.Bool
	// goalContinuationDisarmReason 记录 disarmed 的首次原因（restore /
	// user_interrupt），供审计与 UI 文案；由 goalDisarmMu 保护，仅在
	// armed→disarmed 转换时写入。
	goalDisarmMu                 sync.Mutex
	goalContinuationDisarmReason string
	// goalDriverEnabled 是 Phase 1 goal driver 的会话级开关（默认启用；
	// AICLI_GOAL_DRIVER_DISABLED 可应急关闭，见 docs/plan/
	// aicli-goal-driver-unification-plan-20261018.md）：开启后由
	// chat_goal_driver.go 的 EventSessionEnd 订阅统一评估续跑；关闭时行为零变化。
	goalDriverEnabled bool
	// goalDriverTerminalMu/goalDriverSeenTurns/goalDriverSeenOrder 是 run 终态
	// 评估去重（同一 turn 的既有内联路径与订阅路径只评估一次；容量有界）。
	goalDriverTerminalMu sync.Mutex
	goalDriverSeenTurns  map[string]struct{}
	goalDriverSeenOrder  []string
	// goalDefaultTokenBudget 是新建 goal 的默认 token 预算（0=无预算），来自
	// runtime.yaml 的 goal.defaultTokenBudget；goalAccountingGoalID/…Tokens 是
	// 自动续跑的记账基线（同一 goal 的会话累计 token 增量，见 M3 方案 §5.5）。
	goalDefaultTokenBudget int
	goalAccountingGoalID   string
	goalAccountedTokens    int
	// goalDefaultMaxRounds 是新建 goal 的默认总轮数上限（0=不限制），来自
	// runtime.yaml 的 goal.maxRounds（G2，DSH goal 借鉴）。
	goalDefaultMaxRounds int
	// goalTerminalWrapUpPrompt 是 post-turn reconciler 检测到"本轮模型把
	// goal 置为终态（complete/blocked）"后暂存的收尾轮提示词（G3）；自动续跑
	// 循环在下一轮决策前消费并执行收尾轮，然后自然退出（goal 已终态）。
	// 空串 = 无待执行收尾。进程内标记，不落库。
	goalTerminalWrapUpPrompt atomic.Value
	// goalTerminalWrapUpKey 是最近一次触发收尾轮的终态标识
	// （goal_id|status|updated_at）：reconcile 的增量扫描会在 goal 保持终态
	// 期间反复命中同一条 complete/blocked 记录，必须按终态标识去重——否则
	// goal 完成后每次新的前台轮收尾都会再补一个收尾轮（2026-10-18 真机复现：
	// 每发一条消息模型多输出一段收尾）。同一 goal 经 resume 再次终态时
	// updated_at 前移，允许再次收尾。
	goalTerminalWrapUpKey atomic.Value

	RequestedProvider        string
	EffectiveProvider        string
	RequestedModel           string
	EffectiveModel           string
	RequestedReasoningEffort string
	EffectiveReasoningEffort string
	RequestedPermissionMode  string
	EffectivePermissionMode  string
	RouteWarnings            []string
	FallbackUsed             bool
	FallbackReason           string
	SuppressReasoningOutput  bool
	DisableTools             bool
	DebugMode                bool
	// permissionModeCLIChanged 表示权限模式由命令行显式指定
	// （--yolo / --permission-mode）。恢复或切换持久化会话时，
	// 不得用会话中存储的权限模式覆盖 CLI 显式指定值。
	permissionModeCLIChanged bool
	// AllowedRoots 是 §4.5 的会话级外部目录准入集合（工作区外，`/add-dir` 与
	// 外部目录门批准结果的并集）。随会话元数据持久化，并按 run 下发到 agent
	// options 的 allowed_roots。
	AllowedRoots []string
	// Knowledge 是本会话持有的知识层接入句柄（Phase 1 交付 6）。
	// knowledge.mode=off（默认）时恒为 nil——所有消费点都必须接受 nil，
	// 这条不变量是"off 与无知识层逐字节一致"的落点。
	Knowledge *knowledge.Activation
	// KnowledgeError 记录本会话知识层接入失败的原因（配置 on/shadow 但 store
	// 打不开等；空串 = 未失败）。Knowledge 为 nil 且本字段非空时，状态面必须
	// 如实报告"已配置但不可用"（degraded_reason），不得退化成 mode=off——
	// 配置开了却没生效必须能被状态面解释（Phase 5 E2E 登记②）。
	KnowledgeError string
	// KnowledgeLSPModeOverride 是 ACP `knowledge.lsp.mode` select 的会话级覆盖
	// （ADR-0002 §4.2；空串 = 跟随配置，取值 off|self）。与模型/思考档一致，
	// 从下一个 turn 生效：buildLocalChatAgent 构造运行时配置副本时应用它，
	// 工具面据此决定是否走语义通道。绝不写回全局配置。
	KnowledgeLSPModeOverride string
	// Gateway 是本会话的网关连接控制面（docs/gateway/12-connection-control.md）。
	// nil 表示本会话未接入网关；/gateway 命令据此给出明确提示而不是失败。
	Gateway   *gatewayagent.Controller
	HTTPDebug bool
	Stream    bool
	// FastMode enables Codex service_tier=priority. Only meaningful when protocol is codex.
	FastMode bool
	BaseURL  string
	// promptMessagesMu 串行化 prompt 替换、追加及 turn ID 回填。
	promptMessagesMu sync.RWMutex
	// Messages 是当前模型可见的 prompt 投影，压缩可改写它，持久化转录仍无损。
	Messages []runtimetypes.Message
	// pendingActorTurnID is the requested identity for the foreground actor
	// submission. The actor may replace it with a durable suspended-turn ID;
	// it is used only to keep error-path persistence aligned with that choice.
	pendingActorTurnID string
	// ResumeHistory 是恢复会话后用于展示的 canonical 完整转录
	// （append-only session_messages 全量回放）。它与 Messages 严格分离：
	// 模型上下文始终使用 Messages（可能已被压缩摘要改写），ResumeHistory
	// 只供用户可见的历史回放（/resume、启动恢复等），保留压缩前的原文。
	ResumeHistory []runtimetypes.Message
	// ResumeFullHistory 是 `--full`：恢复历史会话时回放 canonical 完整转录
	// （历史行为）。默认 false 时，若恢复出的热上下文（session.Messages）
	// 带 compact 检查点，则只在 UI 上回放 compact 之后的上下文，不再加载
	// canonical 全量转录，避免大会话首帧回放全部历史。
	ResumeFullHistory bool
	// resumeHistoryCompactView 记录本次恢复是否以「compact 后视图」呈现
	// （默认模式命中 compact 检查点）。仅用于恢复提示文案与调试，不参与
	// 数据面判定；canonical 全量装载会将其复位。
	resumeHistoryCompactView atomic.Bool
	// resumeHistoryMu 保护 ResumeHistory 的并发读写：启动恢复的「首屏窗口化」
	// 会在首帧之后由后台 goroutine 前插更早的页，而主循环与 live 回合仍会
	// 读取/追加同一字段。
	resumeHistoryMu sync.RWMutex
	// resumeHistoryDeferredSessionID/BeforeSeq 记录启动恢复待补齐的较早页游标；
	// BeforeSeq > 0 表示最新页已同步装载、更早的页仍待后台补齐。
	resumeHistoryDeferredSessionID string
	resumeHistoryDeferredBeforeSeq int
	// resumeHistoryDeferredTotal/Loaded 记录待补齐任务的规模与已完成量
	// （canonical 消息条数），供动态栏展示「已加载 N/M」进度。Total<=0 表示
	// 存储未给出总数，此时只展示已加载条数。
	resumeHistoryDeferredTotal  int
	resumeHistoryDeferredLoaded int
	// resumeHistoryBackfillInFlight 报告「较早页后台补齐」任务是否仍在进行。
	// 只要在飞，原生 scrollback 的交付就必须挂起：装载是「最新页先到、较早页
	// 后到」的窗口化过程，append-only 的终端按交付顺序落字，先交付最新页就会
	// 让整段转录读成「新在前、旧在后」，有限 scrollback 下被挤掉的正是最新
	// 消息（用户看到的就是「最新消息没有渲染、输出被截断」）。收尾的授权式
	// 替换清掉本标志后，完整 generation 一次性按 cell 顺序铸出并写入。
	resumeHistoryBackfillInFlight bool
	// resumeHistoryGeneration 在展示历史被整体替换/清空时递增，使在途的
	// 后台补齐任务放弃写入已经失效的旧快照。
	resumeHistoryGeneration uint64
	// resumeHistoryTrimmed 记录「装载交付完成后把展示历史裁剪到保留上限」的次数
	// 与被丢弃的条数，供 §15.3 观测（裁剪不得静默）。
	resumeHistoryTrimCount    uint64
	resumeHistoryTrimmedOff   int
	HTTPClient                *http.Client
	cancelCtx                 context.Context          // 可取消的上下文
	cancelFunc                context.CancelFunc       // 取消函数
	cancelCause               context.CancelCauseFunc  // 与 cancelFunc 同源：记录取消原因（user_interrupt / new_input_cycle）
	composerWakeMu            sync.Mutex               // 保护 composer 读取唤醒取消
	composerWakeCancel        context.CancelFunc       // 当前 composer 读取的唤醒取消
	interrupted               atomic.Bool              // 是否被中断（原子操作，避免竞态）
	exitRequested             atomic.Bool              // 外部窗口动作请求优雅退出（网关「关窗口」）
	escapeStoppingNoticeShown atomic.Bool              // 重复 Esc 的“停止处理中”提示本中断周期内是否已展示（P2-10）
	interruptCleanupMu        sync.Mutex               // 保护当前中断清理完成信号
	interruptCleanupDone      chan struct{}            // 阻止下一轮与上一轮异步清理交错
	interruptCleanupStartedAt time.Time                // 当前在途中断清理的登记时间（判定超期未关闭，见 interruptCleanupStalled）
	escapeConsumerMu          sync.Mutex               // 保护会话级 ESC 消费者注册表（阶段 C）
	escapeConsumer            *chatEscapeConsumerState // 共享 ESC 消费者：按引用计数持有 Arm/goroutine
	inputArbitrationMu        sync.Mutex               // 保护阶段 F 影子仲裁器（§12.3 P0）
	inputArbitration          *chatInputArbitrator     // 统一输入仲裁器：P0 只观测不改变行为
	// 输入仲裁遥测（R4/R5 灰度取样的机读依据）：期望态 vs KeyHandler 实际位的
	// 分叉在任何模式下都累计，DebugMode 关闭时也能从 /debug 读数。
	inputArbitrationTelemetryMu sync.Mutex
	inputArbitrationDivergences int64
	inputArbitrationLastDiverge chatInputArbitrationDivergence
	busyInteractiveScreen       atomic.Int32                         // 忙时副屏交互窗口计数（>0 = 忙时 S 档副屏/prompt 通道内；语义见 chat_busy_screen_exec.go）
	deferredSlashMu             sync.Mutex                           // 保护挂起态暂存的 slash 命令队列
	deferredSlashCommands       []string                             // 挂起态 deferred 档 slash 命令，会话回到 Ready 后由主循环取出执行
	FunctionCatalog             *aicliFunctionCatalog                // 统一管理 builtin tools + skills + schema cache
	FunctionRegistry            *functions.FunctionRegistry          // Function 注册表
	FunctionBuilder             functions.FunctionCallBuilder        // 协议对应的 function/tool builder
	BuiltinSchemas              []map[string]interface{}             // 预构建的非 skill function schemas
	sharedPrefixes              chatPrefixCache                      // shared executor 窗口内按路由隔离的工具投影与出站前缀
	pendingSkillTurn            atomic.Pointer[SendSkillTurnRequest] // /skill 回合一次性 pin：dispatch 登记，回合开始消费即焚
	// SK-3 观测去重：回合内已发布的技能调用（键含 kind）。`/skill` 派发时发布显式
	// 事件，模型随后再点名同一技能函数时不重复发；每回合 sendMessage 入口重置。
	skillInvocationSeenMu           sync.Mutex
	skillInvocationSeen             map[string]struct{}
	Logger                          *ChatLogger                  // 聊天日志记录器
	Formatter                       *formatter.MarkdownFormatter // Markdown 格式化器
	Layout                          *ui.Layout                   // 屏幕布局
	InputBox                        *ui.InputBox                 // 输入框
	TokenCount                      int                          // 当前会话累计的真实 LLM API token 使用量，用于 /status 的 Token usage
	InputTokenCount                 int                          // 当前会话累计 prompt/input tokens，用于状态栏 in 计数
	OutputTokenCount                int                          // 当前会话累计 completion/output tokens，用于状态栏 out 计数
	ContextTokenCount               int                          // 当前活跃上下文的 token 快照，用于 ctx used 与 compact 观察值
	ContextWindowTokenCount         int                          // 当前模型上下文窗口大小
	TurnContextTokenCount           int                          // 当前 turn 内请求上下文 token 诊断累计，仅用于调试
	providerContextTokenCount       int                          // provider usage 返回的当前活跃上下文快照，等待 runtime history 同步后保留
	providerContextWindowTokenCount int                          // provider usage 对应的上下文窗口大小
	MsgCount                        int                          // 消息计数
	StatusMessageCount              int                          // 状态栏展示的当前上下文消息数
	TurnRequestCount                int                          // 当前 turn 内的请求计数
	turnPrimed                      bool                         // 当前用户 turn 已在 sendMessage 入口计数，等待首个 request scope 消费
	SessionManager                  *runtimechat.SessionManager  // 持久化会话管理器
	RuntimeSession                  *runtimechat.Session         // 当前持久化会话
	runtimeSessionUnpersisted       bool                         // 新会话仅在内存中，尚未写入 session store
	SessionUserID                   string                       // 当前会话所属用户
	SessionDir                      string                       // 会话存储目录
	Ephemeral                       bool                         // 会话仅驻留内存，不写入会话文件
	SessionFilter                   ChatSessionListFilter        // 会话列表筛选条件
	// Only an implicit legacy resume needs a host handoff for /new.
	newSharedChat func() error
	// LaunchInvocation 是本进程启动这次会话时用户命令行上的参数快照（脱敏）。
	// 由 HandleChat 在 bootstrap 之后、后台能力面装载之前写一次，之后只读；
	// syncChatRuntimeContext 把它落进会话 metadata（launch_* 键），会话列表与
	// gateway/mesh 的「在新终端里拉起会话」都从这里取重放参数。nil = 本次调用
	// 没有 argv 快照（嵌入调用/测试直入 HandleChat），此时保持已持久化的旧记录。
	LaunchInvocation *launchInvocationRecord
	NoInteractive    bool           // 是否为非交互模式
	JSONOutput       bool           // 是否输出 JSON
	JSONEnvelope     bool           // JSON 输出是否使用 envelope
	KeyHandler       *ui.KeyHandler // 键盘事件处理器（ESC 键中断）
	MCPEnabled       bool           // 是否启用 MCP
	MCPStatus        *MCPStatus     // MCP 状态
	// MCPSessionOverrides 是会话级 MCP 启停覆盖（server 名 → 期望启用状态）。
	// 仅内存、不落盘：只影响本会话工具面（/mcp enable|disable <name> --session）。
	// nil 表示无覆盖（全部跟随全局/进程态）。
	MCPSessionOverrides map[string]bool
	// mcpSessionTemp 持有「全局停用、仅本会话临时启用」的会话私有 MCP 运行时；
	// 临时连接不写入配置文件，会话结束（或 /new）时回收。
	mcpSessionTemp *sessionMCPTempRuntime
	// ACPMCPSession 是 ACP 会话私有的 MCP 运行时（客户端下发来源）。
	// 非 ACP 会话恒为 nil；会话关闭/删除时负责回收其子进程。
	ACPMCPSession *acpSessionMCP
	// ChatLSPLateEnable 承载启动期异步项目扫描的结果：扫描完成后在后台挂载
	// LSP 池，新工具函数在下一次 turn 边界登记（函数目录只允许 turn goroutine
	// 写，见 chat_lsp_bootstrap.go）。
	ChatLSPLateEnable *chatLSPLateEnable
	// ChatToolManager 是会话工具管理器（含 LSP 池）。/lsp 命令据此读取语言
	// 服务器池状态、执行按需诊断与手动重启；--disable-tools 会话恒为 nil。
	ChatToolManager *runtimetools.Manager
	SkillsBinding   *skillsRuntimeBinding // Skills 运行时绑定
	SkillsMode      string                // Skills 暴露模式
	SkillsDebug     bool                  // Skills 调试输出
	// skillsRefreshMu / skillsRefreshTimer 把 skill 目录热加载事件合并成一次
	// 防抖刷新；skillsBindingMu 串行化刷新本身，避免与 /skills 启停命令交错。
	skillsRefreshMu    sync.Mutex
	skillsRefreshTimer *time.Timer
	skillsBindingMu    sync.Mutex
	// NoSkills 是 --no-skills：跳过 skill 自动发现，只保留显式目录。
	NoSkills bool
	// CapabilitiesInitError 记录后台能力面装载（discoverChatCapabilities /
	// attachChatCapabilities）失败的 error。TUI 走异步路径时，能力面初始化失败
	// 不应被静默吞掉——它会直接导致 skills/runtime host/tools 等一整套能力面
	// 缺失，但用户只能看到「total=0」这样的二级现象。把 error 记在这里，
	// /skills 诊断里把它吐出来，至少能让一次 /skills 回答"为什么什么都没挂上"。
	CapabilitiesInitError string
	Config                *config.Config // 载入的 aicli 全局配置，用于偏好持久化与 provider/model 解析
	// configFingerprint 记录 Config 最近一次加载时配置源文件的指纹
	// （path+mtime+size；分层加载开启时覆盖所有层）。turn 入口 / 状态查询据此
	// 发现磁盘配置变化并重载，无需重启进程。
	configFingerprint string
	RetryConfig       RetryConfig     // 重试配置
	RequestTimeout    time.Duration   // 请求超时（0 表示不设置）
	OutputFormat      string          // 输出格式（interactive|text|json）
	InputReader       *bufio.Reader   // 共享 stdin reader，避免交互阶段重复缓冲吞掉后续输入
	InputQueue        *chatInputQueue // interactive line queue fed by stdin pump
	// ScriptedInput 是 --script 提供的按行输入源（chat_scripted_input.go）：
	// 非 nil 时主循环逐行提交并在耗尽后正常退出，替代 stdin/TUI 读入。
	ScriptedInput *chatScriptedInput
	// transcriptFile 是 --transcript-file：无 ANSI 的语义 transcript 落盘路径
	// （chat_runtime_events.go 的 appendTranscriptLine，best-effort）。
	transcriptFile   string
	ProfileReference string // 用户指定或配置解析出的 profile 引用
	// ProfileAutoRoutedFrom 记录该绑定由哪个保留引用路由而来（FR-11：目前仅 "auto"；
	// 空 = 非自动路由）。ProfileReference 始终是已解析的具体 profile，本字段只用于
	// 归因展示（启动摘要 / /profile status），不参与任何解析。
	ProfileAutoRoutedFrom string
	ProfileName           string // 当前 profile 名称
	ProfileAgent          string // 当前 profile agent
	ProfileRoot           string // 当前 profile 根目录
	// WorkspaceAnchor 是会话的**权威工作区锚点**：首次解析出工作区时固化，
	// 之后 profile 热切换/配置覆盖不再改写它（profile 是配置来源，不是工作区）。
	// resolveLocalWorkspacePath 优先返回本字段；启动/恢复路径负责写入
	// （createNewRuntimeConversation / restoreChatStateFromRuntimeSession），
	// 切换路径（applyProfileStateToChatSession）绝不触碰。
	WorkspaceAnchor string
	// AgentSourcePath is the winning agentdef/profile agent config path
	// (or builtin:<name>) that produced the active role binding.
	AgentSourcePath string
	// AgentSource classifies discovery origin: builtin|user|project|profile.
	AgentSource       string
	SystemPromptText  string   // 组合后的系统提示
	RuntimeConfigPath string   // 解析后的 runtime 配置路径
	MCPConfigPath     string   // 解析后的 MCP 配置路径
	ResolvedSkillDirs []string // 解析后的 skills 目录
	// Profile 场景化裁剪声明（Batch 1）：技能选择、MCP 服务器选择与提示词组合模式。
	// 由 profile 解析结果回填，供 bootstrap（skills）与 MCP 启动（服务器选择）消费。
	ProfileSkillSelection runtimeprofileinput.ResolvedSkillSelection
	ProfileMCPSelection   runtimeprofileinput.ResolvedMCPSelection
	ProfilePromptMode     string
	// ProfilePromptSuppressed / ProfilePromptSuppressionReason（D29 / Batch 14）：
	// 项目级 profile 在未信任工作区被扣留 prompts 时的会话标记与统一原因，供三处
	// 警告面（/profile status、启动摘要、Switch Report）显式提示"内容因工作区
	// 未信任而未应用"，禁止静默少一层生效面（假开关）。
	ProfilePromptSuppressed        bool
	ProfilePromptSuppressionReason string
	ProfileContext                 map[string]interface{}             // profile 提供的只读运行时上下文
	ToolPolicy                     *runtimepolicy.ToolExecutionPolicy // profile 解析后的工具策略
	// Profile 配置覆盖（D13，Batch 7）：profile runtime.overrides 的会话级视图。
	// ProfileConfigBase 是未叠加覆盖的基线配置（首次应用时捕获）；
	// ProfileConfigOverlayApplied 是当前生效的叠加视图指针（nil 表示未叠加）。
	// 两者一起保证热切换/解除覆盖时精确还原基线，避免覆盖层层叠加。
	ProfileConfigBase           *config.Config
	ProfileConfigOverlayApplied *config.Config
	// ProfileConfigOverlay 是当前绑定 profile 的 runtime.overrides 视图
	// （未绑定/无覆盖为 nil）。配置热重载会整体替换 session.Config，之后据此
	// 在新基线上重建覆盖，避免自动重载静默丢弃 profile 覆盖。
	ProfileConfigOverlay        *chatProfileConfigOverlay
	ProfileConfigOverlayKeys    []string
	ProfileConfigOverlayOrigins map[string]string
	// BaseToolPolicy is the pre-overlay policy (profile / session base) so
	// project-root reloads can re-apply permissions without double-intersecting.
	BaseToolPolicy *runtimepolicy.ToolExecutionPolicy
	// actorRebuildPending 记录"运行时切换撞上在途 turn"的延迟重建标记：本轮结束时
	// 由回合入口 reconcile 驱逐旧 actor 并重载 provider 配置，使新 profile/模型/
	// provider/reasoning/路由在下一轮生效。契约：宿主切换**永不打断在途 turn**
	// （否则本轮被以 actor_stop 取消，用户只看到 context canceled）。
	// actorRebuildReason 是停因标签，落到 session_end.cancel_reason 便于归因。
	// 进程内字段：actor 本身就是进程内对象，重启后不存在旧 actor。
	actorRebuildPending bool
	actorRebuildReason  string
	PermissionMode      runtimepolicy.Mode // actor/team run permission mode
	// CLIAllowTools / CLIDenyTools from --allow-tool / --deny-tool.
	CLIAllowTools []string
	CLIDenyTools  []string
	// RemoteFlagTarget is the server synthesized from `--remote <spec>`.
	// It is session-scoped, never written to disk, and merges with (rather than
	// replaces) the MCP config chain.
	RemoteFlagTarget *remoteFlagTarget
	// PermissionsOverlay is the merged project file + CLI permission product surface.
	PermissionsOverlay runtimepolicy.PermissionsOverlay
	// FolderTrust is the workspace trust resolution for project-scope plugins/hooks/MCP (R2).
	FolderTrust         foldertrust.Resolution
	ApprovalReuseMode   chatApprovalReuseMode   // local actor/team approval reuse policy
	ActiveTeam          *chatTeamBinding        // ambient team binding across turns
	SelectedAgentTarget string                  // explicit /agents target used by /agents send/followup
	RuntimeEventBridge  *chatRuntimeEventBridge // actor runtime event bridge
	ExecEventBridge     headlessEventBridge     // optional headless exec/ACP event bridge
	ActorFirstReady     bool                    // actor-first executor established for this session
	ChatExecutor        aicliChatExecutor       // 当前会话的统一 turn executor
	LocalRuntimeHost    *localChatRuntimeHost   // actor-first local runtime host
	// actorTurnWaitingForMailbox marks a parent turn parked by the mailbox gate.
	// The foreground teardown must not freeze that parked turn as completed.
	actorTurnWaitingForMailbox atomic.Bool
	// Protected by goalDriverTerminalMu. Reject late tails from earlier turns
	// and earlier mailbox episodes of the same turn.
	mailboxTurnID    string
	mailboxEpisodeID string
	// agentTranscriptFollow 是 /agent follow 的 popup live 订阅状态（G4）。
	// 指针类型：互斥量随指针传递，避免 ChatSession 值拷贝复制锁；订阅只由
	// start/stopChatAgentTranscriptFollow 与 clearChatAgentTranscriptPopup 收口。
	agentTranscriptFollow *chatAgentTranscriptFollowState
	// resumeTeamNotice is the one-shot user notice produced when resume parks a
	// team that a previous process left running (see
	// suspendRestoredAmbientTeamForInteractiveResume). It is rendered by the
	// resume confirmation (/resume document or legacy printResumeSuccess) and
	// never participates in the model context.
	resumeTeamNotice string
	actorWarmupMu    sync.Mutex
	actorWarmup      *chatActorWarmup
	// capabilitiesLoad 是「首帧之后后台装载能力面」的门控句柄（见
	// chat_capabilities_async.go）。装载 goroutine 负责安装它，turn 路径在
	// ensureChatExecutor 处 await；未安装（同步 / runtime-server / 测试路径）
	// 时门控是 no-op，行为与改造前一致。
	capabilitiesMu   sync.Mutex
	capabilitiesLoad *chatCapabilityLoad
	// runtimeCtxMu guards the runtime-context fields that the event bridge
	// reads while the actor/executor restores them from a runtime session:
	// DebugMode, PermissionMode, ApprovalReuseMode, SelectedAgentTarget,
	// RequestedPermissionMode, EffectivePermissionMode and ActiveTeam.
	runtimeCtxMu sync.RWMutex
	// runtimeContextMapMu guards RuntimeSession.Metadata.Context, the shared
	// runtime-context map read by the event-bridge worker while the owner /
	// actor goroutines write it (fatal: concurrent map read and map write, see
	// chat_runtime_context_map.go). All access must go through the helpers in
	// that file; it also guards the RuntimeSession pointer itself, which the
	// owner goroutine swaps mid-turn.
	runtimeContextMapMu sync.RWMutex
	// pendingRequest is display-only and guarded by runtimeContextMapMu.
	// Never persist an in-flight request as a successful one.
	pendingRequest chatPendingRequest
	// commandMu serializes Phase A of chat command dispatch（方案 §3.3 两阶段锁）：
	// 解析 + 会话/配置变更 + 命令结果渲染。Phase B 效应（send/picker/overlay/
	// screen）必须在释放本锁之后应用；忙时 immediate 通道用 TryLock 探测占用，
	// 失败即降级 deferred，capture 永不阻塞在锁上。
	commandMu   sync.Mutex
	Interaction *chatInteractionCoordinator // unified interactive stdout/prompt coordinator
	Surface     *ui.FixedBottomSurface      // optional fixed-bottom terminal surface
	// InteractiveUI 表示本进程由统一交互渲染器（TUI）接管屏幕（chat_setup 在
	// shouldInitializeChatInteractiveUI && !compatMode 且未被 TTY 降级时置位）。
	// 在场 host 源的上报前提（docs/bots/10-presence-signals-design.md §4）：仅
	// TUI 且非脚本化时报 Viewing。
	InteractiveUI bool
	// TerminalSession is the sole physical writer for the unified interactive
	// renderer. Surface remains only as a compatibility state facade while the
	// session is active; it must not emit terminal bytes in that mode.
	TerminalSession            *ui.TerminalSession
	TerminalSessionExecutor    *ui.TerminalSessionExecutor
	TitleNotifier              *chatTitleNotifier      // terminal window/tab title notification sink
	SoundNotifier              *chatSoundNotifier      // lightweight terminal bell notification sink
	runtimeHTTPCapture         *chatRuntimeHTTPCapture // recent runtime HTTP response diagnostics
	localShellArtifactMu       sync.Mutex
	localShellArtifactCounter  int
	lastLocalShellArtifactPath string
	turnRecoveryMu             sync.Mutex
	turnRecovery               *chatTurnRecovery
	// turnToolExecutionMu guards turnToolExecutions, the number of tool calls
	// actually dispatched during the current user turn. Turn-level auto retry
	// replays the whole user message, so it is only allowed while this stays 0.
	turnToolExecutionMu sync.Mutex
	turnToolExecutions  int
	// todoSnapshotMu guards the tool_end-driven latest-todos cache (plan V12):
	// busy-time /todos executes immediately while session.Messages is still the
	// pre-turn hot projection, so this cache is the only source that carries the
	// in-flight turn's newest task list. Session-scoped via todoSnapshotSessionID
	// (switch/resume invalidates by identity mismatch, no explicit reset needed).
	todoSnapshotMu        sync.Mutex
	todoSnapshot          *chatWebTodoSnapshot
	todoSnapshotSessionID string
	// todoSnapshotMiss* caches a bounded negative result for the canonical
	// history fallback. Without it a screen refresh for a session that has never
	// used todos re-reads up to 3×64 canonical messages every time.
	todoSnapshotMissAt             time.Time
	todoSnapshotMissSessionID      string
	todoSnapshotMissCanonicalCount int
	// goalStatusMu guards live goal-status turn timing used by the status line.
	// Codex accrues active-goal elapsed only while an agent turn is running.
	goalStatusMu                  sync.Mutex
	goalStatusActiveTurnStartedAt time.Time
	accountBalanceMu              sync.RWMutex
	accountBalanceProviderName    string
	accountBalanceProvider        config.Provider
	accountBalanceInitialized     bool
	accountBalanceRefresher       *chatAccountBalanceRefresher
	priorityPromptMu              sync.Mutex     // serializes modal prompts that own the priority input channel
	priorityPopupHandle           ui.PopupHandle // active priority prompt popup input handle (fixed-surface mode)
	priorityPopupLines            []string       // popup lines of the active priority prompt (fixed-surface mode)
	// restoredPendingMu guards restoredPending: a pending question/approval that a
	// previous process left in the durable runtime state and that this process had
	// to re-project onto the input face (see chat_restored_pending.go). Only the
	// interactive main goroutine mutates it.
	restoredPendingMu sync.Mutex
	restoredPending   *chatRestoredPendingPrompt
	// restoredPendingChecked records that the durable runtime state was already
	// inspected for a restored pending request in this session epoch; it keeps
	// the main loop from re-reading the session store on every iteration.
	restoredPendingChecked     bool
	queuedInputDrain           atomic.Bool // suppress repeated queued-input notices while draining
	queuedInputEchoed          atomic.Bool // queued input was already echoed in the fixed prompt while busy
	lastInteractiveInputQueued bool        // last chatInteractiveReadLine result came from InputQueue
	ImagePaths                 []string    // explicit local image attachments for current turn
	// imageTokenPaths 记录"由输入框令牌引入"的附件（路径 → 令牌序号）。只有这些
	// 附件受"删令牌即弃图"约束；ACP/Web/resume 等来源的附件不受令牌影响。
	imageTokenPaths map[string]int

	// accountListMu guards the /accounts async refresh state: the in-flight job,
	// the per-provider snapshot cache it publishes, and the optional refresh
	// function used by tests that must not touch the network.
	accountListMu        sync.Mutex
	accountListJob       *chatAccountsRefreshJob
	accountListProviders map[string]config.Provider
	accountListUpdatedAt time.Time
	accountListRefresh   chatAccountBalanceRefreshFunc
}

// M4（方案 §3.5 队列状态）：queuedInputDrain / queuedInputEchoed 由 turn 结束的
// 排空路径（chat_team_drain.go）写、由 /queue 快照、状态行与调试文档并发读；
// 两个标志必须原子访问，否则忙时 immediate `/queue`（T9 `-race`）先红。

func (s *ChatSession) queuedInputDrainActive() bool {
	if s == nil {
		return false
	}
	return s.queuedInputDrain.Load()
}

func (s *ChatSession) setQueuedInputDrainActive(active bool) {
	if s == nil {
		return
	}
	s.queuedInputDrain.Store(active)
}

func (s *ChatSession) queuedInputEchoedValue() bool {
	if s == nil {
		return false
	}
	return s.queuedInputEchoed.Load()
}

func (s *ChatSession) setQueuedInputEchoed(value bool) {
	if s == nil {
		return
	}
	s.queuedInputEchoed.Store(value)
}

type chatRuntimeHTTPCapture struct {
	mu                   sync.Mutex
	lastSource           string
	lastProvider         string
	lastProtocol         string
	lastModel            string
	lastResponseStatus   int
	lastError            string
	artifactDir          string
	lastRequestArtifact  string
	lastResponseArtifact string
	artifactCounter      int
	pendingArtifactSeq   int
}

// Interrupt 中断当前操作
func (s *ChatSession) Interrupt() {
	s.interrupt(false)
}

// newComposerReadContext 返回一个可被 Web 输入唤醒的 composer 读取上下文。
// 每次 composer 读取开始时调用；返回的 done 用于在读取结束时清理本地取消。
func (s *ChatSession) newComposerReadContext() (context.Context, func()) {
	if s == nil {
		return context.Background(), func() {}
	}
	s.composerWakeMu.Lock()
	if s.composerWakeCancel != nil {
		s.composerWakeCancel() // 兜底：上一轮未清理的取消
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.composerWakeCancel = cancel
	s.composerWakeMu.Unlock()
	return ctx, func() { cancel() }
}

// wakeComposerRead 唤醒当前阻塞在交互式 composer 读取中的主循环
// （Web 客户端注入输入后调用），使下一轮循环重新检查输入队列。
func (s *ChatSession) wakeComposerRead() {
	if s == nil {
		return
	}
	s.composerWakeMu.Lock()
	defer s.composerWakeMu.Unlock()
	if s.composerWakeCancel != nil {
		s.composerWakeCancel()
		s.composerWakeCancel = nil
	}
}

// InterruptPreservePendingInput 中断当前 Agent 运行，但保留用户在运行期间
// 已排队的后续消息。运行期 Esc 使用该语义；普通 Composer 取消仍使用 Interrupt。
func (s *ChatSession) InterruptPreservePendingInput() {
	s.interrupt(true)
}

func (s *ChatSession) interrupt(preservePendingInput bool) {
	if s == nil {
		return
	}
	s.escapeStoppingNoticeShown.Store(false)
	s.interrupted.Store(true)
	var composerDraft ui.LineEditorSnapshot
	if preservePendingInput && s.Interaction != nil {
		composerDraft = s.Interaction.PromptInputSnapshot()
		composerDraft.PasteActive = false
		s.Interaction.SetAgentStage(chatAgentStageStopping)
	}
	s.startInterruptCleanup()
	if s.cancelCause != nil {
		s.cancelCause(chatTurnCancelCause(chatTurnCancelReasonUserInterrupt))
	} else if s.cancelFunc != nil {
		s.cancelFunc()
	}
	// 中断语义是“取消当前输入/当前轮次”，因此需要同时清掉尚未提交的输入草稿
	// 和已渲染但尚未重绘的 prompt 状态，避免下一轮仍被旧状态挡住。
	if !preservePendingInput {
		_ = discardPendingInteractiveInput(s)
	}
	if s.Interaction != nil {
		s.Interaction.ResetPromptState()
		// Drop transient thinking/streaming/waiting flags immediately so that
		// once Stopping is cleared by cleanup/reset, surface state becomes Ready.
		// Do not clear agentStage here: Stopping remains visible while actor
		// stop / lease release is still in flight.
		s.Interaction.clearActiveRunStateOnInterrupt()
	}
	if preservePendingInput {
		restoreChatPendingInputAfterInterrupt(s, composerDraft)
	}
}

// ResetInterrupt 重置中断状态
func (s *ChatSession) ResetInterrupt() {
	s.waitForInterruptCleanup()
	s.interrupted.Store(false)
	s.escapeStoppingNoticeShown.Store(false)
	if s.Interaction != nil && s.Interaction.AgentStage() == chatAgentStageStopping {
		s.Interaction.ClearAgentStage()
	}
}

func (s *ChatSession) setInterruptCleanup(done chan struct{}) {
	if s == nil || done == nil {
		return
	}
	s.interruptCleanupMu.Lock()
	previous := s.interruptCleanupDone
	if previous == nil {
		s.interruptCleanupDone = done
		s.interruptCleanupStartedAt = time.Now()
		s.interruptCleanupMu.Unlock()
		return
	}
	combined := make(chan struct{})
	s.interruptCleanupDone = combined
	s.interruptCleanupStartedAt = time.Now()
	s.interruptCleanupMu.Unlock()
	go func() {
		<-previous
		<-done
		close(combined)
	}()
}

// reserveInterruptCleanup atomically registers one in-flight cleanup. A second
// Esc while the first cleanup is still running reuses that cleanup instead of
// chaining another forever-blocked signal.
func (s *ChatSession) reserveInterruptCleanup() (chan struct{}, bool) {
	if s == nil {
		return nil, false
	}
	s.interruptCleanupMu.Lock()
	defer s.interruptCleanupMu.Unlock()
	if done := s.interruptCleanupDone; done != nil {
		select {
		case <-done:
			// Completed but not yet detached by a waiter; replace it.
		default:
			return nil, false
		}
	}
	done := make(chan struct{})
	s.interruptCleanupDone = done
	s.interruptCleanupStartedAt = time.Now()
	return done, true
}

// startInterruptCleanup launches async interrupt cleanup exactly once per
// outstanding cleanup, so repeated Esc cannot stack waiting goroutines.
func (s *ChatSession) startInterruptCleanup() bool {
	done, ok := s.reserveInterruptCleanup()
	if !ok {
		return false
	}
	go s.runInterruptCleanup(done)
	return true
}

func (s *ChatSession) runInterruptCleanup(done chan struct{}) {
	defer close(done)
	if s == nil {
		return
	}
	outcome := chatInterruptCleanupOutcome{stopped: true}
	defer func() { s.finishInterruptCleanupUIAfter(outcome) }()
	if s.LocalRuntimeHost == nil {
		// runtime-server 模式：本地没有 actor 可停，把中断转发到远端宿主
		//（type=interrupt）。无在途回合时服务端返回 cancelled=false + reason，
		// 属正常语义；只有转发失败（超时/不可达）才如实标记 stopped=false，
		// 避免 UI 谎报「已停止」。
		exec, ok := s.ChatExecutor.(aicliRuntimeInterruptExecutor)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), chatInterruptCleanupTimeout)
		defer cancel()
		if err := exec.InterruptTurn(ctx, s); err != nil {
			writeSessionDebugInfo(s, "[interrupt] runtime-server interrupt 转发失败: "+err.Error(), false)
			outcome = chatInterruptCleanupOutcome{stopped: false}
		}
		return
	}
	host := s.LocalRuntimeHost
	baseSessionID := currentRuntimeSessionID(s)
	userID := strings.TrimSpace(s.SessionUserID)
	activeTeamID := activeTeamID(s)
	ctx, cancel := context.WithTimeout(context.Background(), chatInterruptCleanupTimeout)
	defer cancel()
	outcome = host.interruptActiveRuns(ctx, baseSessionID, userID, activeTeamID)
}

func (s *ChatSession) waitForInterruptCleanup() {
	s.waitForInterruptCleanupWithin(chatInterruptCleanupWaitTimeout)
}

func (s *ChatSession) waitForInterruptCleanupWithin(timeout time.Duration) {
	if s == nil {
		return
	}
	if timeout <= 0 {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		s.interruptCleanupMu.Lock()
		done := s.interruptCleanupDone
		s.interruptCleanupMu.Unlock()
		if done == nil {
			return
		}
		select {
		case <-done:
			s.interruptCleanupMu.Lock()
			if s.interruptCleanupDone == done {
				s.interruptCleanupDone = nil
				s.interruptCleanupStartedAt = time.Time{}
				s.interruptCleanupMu.Unlock()
				return
			}
			s.interruptCleanupMu.Unlock()
		case <-timer.C:
			// Cleanup work already has its own context deadline. This outer hard
			// limit prevents an abnormal cleanup implementation (or a future
			// regression that never closes its signal) from blocking the chat loop
			// forever. Only detach the signal observed by this waiter so a newer
			// concurrently registered cleanup remains available to the next reset.
			s.interruptCleanupMu.Lock()
			if s.interruptCleanupDone == done {
				s.interruptCleanupDone = nil
				s.interruptCleanupStartedAt = time.Time{}
			}
			s.interruptCleanupMu.Unlock()
			return
		}
	}
}

// isInterruptCleanupInFlight reports whether async stop/lease cleanup is still
// outstanding. A closed-but-not-yet-detached signal counts as finished.
func (s *ChatSession) isInterruptCleanupInFlight() bool {
	if s == nil {
		return false
	}
	s.interruptCleanupMu.Lock()
	done := s.interruptCleanupDone
	s.interruptCleanupMu.Unlock()
	if done == nil {
		return false
	}
	select {
	case <-done:
		return false
	default:
		return true
	}
}

// interruptCleanupStalled reports whether the in-flight cleanup signal has
// outlived its own budget (chatInterruptCleanupWaitTimeout) without closing.
// An abnormal cleanup must not swallow later Esc presses forever: the ESC
// consumer detaches such a signal and reserves a fresh cleanup
// (see detachStalledInterruptCleanup).
func (s *ChatSession) interruptCleanupStalled() bool {
	if s == nil {
		return false
	}
	s.interruptCleanupMu.Lock()
	defer s.interruptCleanupMu.Unlock()
	return s.interruptCleanupStalledLocked()
}

func (s *ChatSession) interruptCleanupStalledLocked() bool {
	done := s.interruptCleanupDone
	if done == nil || s.interruptCleanupStartedAt.IsZero() {
		return false
	}
	select {
	case <-done:
		return false
	default:
	}
	return time.Since(s.interruptCleanupStartedAt) > chatInterruptCleanupWaitTimeout
}

// detachStalledInterruptCleanup drops a stalled cleanup signal so the next
// interrupt can reserve a fresh one. The abandoned cleanup goroutine stays
// bounded by chatInterruptCleanupTimeout and only closes its own channel; it
// no longer blocks new interrupt cleanups (reserveInterruptCleanup would
// otherwise refuse forever).
func (s *ChatSession) detachStalledInterruptCleanup() bool {
	if s == nil {
		return false
	}
	s.interruptCleanupMu.Lock()
	defer s.interruptCleanupMu.Unlock()
	if !s.interruptCleanupStalledLocked() {
		return false
	}
	s.interruptCleanupDone = nil
	s.interruptCleanupStartedAt = time.Time{}
	return true
}

// finishInterruptCleanupUI leaves the Stopping composer stage once actor stop
// and lease release have completed, without waiting for the next user input.
// It is the "assume completed" entry for callers that have no outcome.
func (s *ChatSession) finishInterruptCleanupUI() {
	s.finishInterruptCleanupUIAfter(chatInterruptCleanupOutcome{stopped: true})
}

// finishInterruptCleanupUIAfter only clears Stopping when cleanup actually
// completed. A timeout keeps the stage and appends an explicit retry hint so
// the UI never silently claims the run stopped (plan doc P2-6/E4).
func (s *ChatSession) finishInterruptCleanupUIAfter(outcome chatInterruptCleanupOutcome) {
	if s == nil || s.Interaction == nil {
		return
	}
	if !outcome.stopped {
		s.Interaction.RenderLocalSupplement(chatInterruptCleanupIncompleteNotice)
		return
	}
	if s.Interaction.AgentStage() == chatAgentStageStopping {
		s.Interaction.ClearAgentStage()
	}
}

// IsInterrupted 检查是否被中断
// 优先检查原子标志（由信号处理器设置），再检查 cancelCtx 状态作为回退
func (s *ChatSession) IsInterrupted() bool {
	if s == nil {
		return false
	}
	if s.interrupted.Load() {
		return true
	}
	if s.cancelCtx == nil {
		return false
	}
	select {
	case <-s.cancelCtx.Done():
		s.interrupted.Store(true)
		return true
	default:
		return false
	}
}

// ShellCommandConfig Shell 命令执行配置
type ShellCommandConfig struct {
	Timeout          time.Duration // 命令超时时间
	MaxLines         int           // 最大输出行数
	MaxOutputSize    int           // 兼容字段：未显式设置 OutputBytesCap 时作为输出字节上限使用
	OutputBytesCap   int           // shell 输出 capture limit（字节）；0 表示回退到 MaxOutputSize / 默认值
	DisableOutputCap bool          // 关闭 shell 输出 capture limit，尽量保留完整原始输出
}

// 默认 Shell 命令配置
const (
	DefaultShellTimeout       = 30 * time.Second // 默认超时 30 秒
	DefaultShellMaxLines      = 1000             // 默认最多 1000 行输出
	DefaultShellMaxOutputSize = 256 * 1024       // 默认最多 256KB capture 输出
)

// HandleChat 处理 chat 命令
func HandleChat(cmd *cobra.Command, cfg *config.Config) {
	startupTiming := newChatStartupTiming()
	activeChatStartupTiming.Store(startupTiming)
	defer func() {
		activeChatStartupTiming.Store(nil)
	}()
	startupTiming.mark("begin")
	// 启动挂起 watchdog：无进展且不在等交互输入时，超过阈值自动 dump goroutine 栈。
	armChatStartupHangWatchdog()

	opts, err := parseChatCommandOptions(cmd, cfg)
	if err != nil {
		exitCommandError("chat", "json", err, nil)
	}
	startupTiming.mark("parse_options")

	// Resolve folder trust before profile/plugin discovery so project-scope
	// plugins/hooks/MCP are gated consistently for this process.
	// headless 无人值守启动时不弹交互式信任确认。
	ensureProcessFolderTrust(opts.TrustGrant, !opts.NoInteractive && !opts.Headless)

	if restoreLogger := suppressChatConsoleLogger(cfg, opts); restoreLogger != nil {
		defer restoreLogger()
	}

	// Warm PATH/health capability cache off the critical path so the first
	// system-prompt freeze is usually a memory/disk hit instead of a cold probe.
	runtimeprompt.WarmEnvironmentCapabilitiesAsync()

	// Reuse the workspace resolved before profile discovery. --cwd=false
	// disables only the history filter, not workspace preferences.
	opts.workspacePath = opts.SessionFilter.Workspace
	if opts.workspacePath == "" {
		opts.workspacePath = resolveLocalWorkspacePath(loadRuntimeToolConfig(cfg, nil), nil)
	}
	profileState, err := resolveChatStartupProfileState(cfg, opts)
	if err != nil {
		exitCommandError("chat", opts.OutputFormat, err, nil)
	}
	applyProfileDefaultsToChatOptions(opts, profileState)
	startupTiming.mark("profile")

	persistenceState, err := prepareChatPersistence(cfg, opts, profileState)
	if err != nil {
		exitCommandError("chat", opts.OutputFormat, err, nil)
	}
	defer func() {
		if persistenceState.runtimeSessionManager != nil {
			persistenceState.runtimeSessionManager.Stop()
		}
	}()
	startupTiming.mark("persistence")

	// 会话存储是惰性打开的（启动阶段不碰 SQLite），于是 Wasm 模块的编译会被推到
	// 第一个真正使用存储的请求上（live 实测 +1.07s）。在持久化就绪后立刻后台预热，
	// 让这段成本与启动后半程重叠，而不是落在首个 web/TUI 请求上。
	sqlitedriver.WarmAsync()

	if opts.ListSessionsFlag {
		if err := printChatSessionSummaries(persistenceState.runtimeSessionManager, persistenceState.sessionUserID, "", opts.SessionFilter); err != nil {
			exitCommandError("chat", opts.OutputFormat, err, nil)
		}
		return
	}

	clearChatStartupScreen(opts)

	if shouldShowChatStartupBanner(opts) {
		printWelcome()
	}

	// 启动时不再弹出历史会话选择菜单：默认直接进入新会话，用户可在聊天中通过
	// /resume 恢复最近可恢复会话、/sessions [query] 浏览历史、/load <id> 加载指定会话、
	// /new 创建新会话。`--session <id>`、`--resume`、`--list-sessions` 等显式
	// 命令行参数仍然按原有语义生效。

	runtimeState, details, err := prepareChatRuntimeState(cfg, opts, persistenceState.loadedRuntimeSession)
	if err != nil {
		exitCommandError("chat", opts.OutputFormat, err, details)
	}
	startupTiming.mark("runtime_state")

	defer runExitCleanup()
	// The Web/debug server outlives a legacy-to-shared handoff. Publish
	// only the current shell and unpublish it before closing its stores.
	var active atomic.Pointer[ChatSession]
	RegisterChatDebugDisplayProvider(active.Load)
	start := &chatHostStart{cfg: cfg, opts: opts, profile: profileState, store: persistenceState, route: runtimeState}
	if next := start.run(cmd, startupTiming, &active); next != nil {
		// Only possible once: the new host has no resume ID to probe.
		persistenceState.runtimeSessionManager.Stop()
		persistenceState = next.store
		next.run(cmd, startupTiming, &active)
	}
}

type chatHostStart struct {
	cfg     *config.Config
	opts    *chatCommandOptions
	profile *chatProfileState
	store   *chatPersistenceState
	route   *chatRuntimeState
	handoff bool
	queue   *chatInputQueue
	script  *chatScriptedInput
}

func (start *chatHostStart) run(cmd *cobra.Command, startupTiming *chatStartupTiming, active *atomic.Pointer[ChatSession]) *chatHostStart {
	cfg, opts, persistenceState := start.cfg, start.opts, start.store
	// 只构建到「可以被首帧渲染」为止：能力面走 prepareChatCapabilitiesAsync
	// 在首帧之后后台装载（见 bootstrapChatSessionShell 的说明）。
	session, cleanupSession, err := bootstrapChatSessionShell(cfg, opts, start.profile, persistenceState, start.route)
	if err != nil {
		exitCommandError("chat", opts.OutputFormat, err, nil)
	}
	var next *chatHostStart
	if persistenceState.legacyProfileStore {
		session.newSharedChat = func() error {
			prepared, err := prepareSharedChatAfterLegacy(session, opts)
			if err == nil {
				next = prepared
			}
			return err
		}
	}
	if start.handoff {
		// Don't start a second stdin pump or replay consumed --script lines.
		session.InputQueue, session.ScriptedInput = start.queue, start.script
	}
	startupTiming.mark("bootstrap")
	// 启动参数快照落进会话（真正写盘发生在下一次 sync，见
	// syncChatRuntimeContext）。必须排在 startCapabilities 之前：能力面装载会起
	// 后台 goroutine，而 LaunchInvocation 是「启动写一次、之后只读」的字段。
	session.LaunchInvocation = newLaunchInvocationRecord(cmd)
	// 能力面（工具 / skills / runtime host / supervision）不再挡在首帧之前：
	// 实测这三段发现型调用占首帧前 ~98% 的时间，而产物只在真正发起 turn 时才被
	// 需要。这里只**安装门控**（首帧后立刻提交也能被 await 捕获），真正启动在
	// presentChatStartupSession 之后；第一个 turn 由 ensureChatExecutor 等待，
	// 因此「工具面一定先于模型请求就绪」这条不变式仍然成立。
	startCapabilities, cleanupCapabilities := prepareChatCapabilitiesAsync(cfg, opts, session, cleanupSession)
	if !start.handoff {
		persistChatStartupPreferences(cfg, opts, persistenceState.loadedRuntimeSession, start.route)
	}
	finalCleanup := sync.OnceFunc(buildChatFinalCleanup(session, cleanupCapabilities))
	registerExitCleanup(finalCleanup)
	// Phase 1 交付 6：workspace 解析之后接入知识层（supplement/05 §2.2）。
	// mode=off（默认）时本调用不碰磁盘、不建锁文件；激活失败只降级不改行为。
	attachChatKnowledge(session)
	// 进程收尾兜底：退出清理先于 finalCleanup 释放全部接入（含未挂到会话上的）。
	registerExitCleanup(releaseAllChatKnowledge)
	defer session.codexResponses.Close()

	// 注册渲染/显示状态 HTTP provider：/debug/chat/status 端点回调此函数
	// 获取当前会话快照，实现 --debug/--pprof 模式下在线连续采样渲染状态。
	// 会话结束时注销（返回 nil），避免端点拿到已销毁的会话。
	active.Store(session)
	registerExitCleanup(func() { active.Store(nil) })

	// Welcome/meta preamble stays TUI-gated, but restored history must still
	// replay so `aicli resume <id>` / `aicli chat --session` match in-chat
	// `/resume` visibility even when interactive TUI is enabled.
	presentChatStartupSession(session, opts, persistenceState.loadedRuntimeSession)
	if start.handoff {
		_ = renderChatCommandResult(session, chatNewSessionResult(session), opts.NoInteractive)
	}
	// 主界面优先：presentChatStartupSession 只在「有历史 / 有恢复句柄」时绘制
	// composer（chat.go:1490 的 hasHistory 分支），全新会话在那里什么都不画，
	// 首帧要等到 runChatLoop 才出现。这里显式补一次 composer 落地，让「先渲染
	// UI」对所有会话形态都成立。PrintPrompt 幂等——composer 已可见时直接返回，
	// 因此与上面历史分支里的重复调用不会二次绘制或移光标。
	presentStartupInteractiveComposer(session)
	startupTiming.mark("first_frame")
	// 首帧已落地：此刻才启动后台能力面装载，并让动态栏接管显示阶段与秒表。
	startCapabilities()
	// 上一进程遗留的 pending 提问/审批：启动首帧之后显式投影到输入面
	// （事件日志重放本身不产生交互副作用，见 chat_restored_pending.go）。
	ensureRestoredPendingInteractivePrompt(session)
	// 首帧（最新页历史已 seed）之后才补齐较早的页：composer 不再被全量翻页
	// 挡在启动关键路径之外，同时保持 canonical 历史的第一帧始终先于任何 live
	// 内容（较早 unit 由 reconcile 锚点插入，不需要重排已经绘制的行）。
	startDeferredResumeHistoryLoad(session)
	startupTiming.mark("ready")
	startupTiming.flush(opts)

	// 开始聊天循环
	runChatLoop(session, opts.NoInteractive, opts.Message)
	// ready 之后仍有关键路径：后台补齐较早页（resume_history_deferred）会触发
	// 全量 seed 与统一帧，而它不在第一次 flush 的视野里。会话结束时再 flush
	// 一次，才能看到「进入恢复」前后完整的耗时分布。
	startupTiming.mark("chat_loop_exit")
	startupTiming.flush(opts)
	if next != nil {
		next.handoff, next.queue, next.script = true, session.InputQueue, session.ScriptedInput
		active.Store(nil)
		finalCleanup()
	}
	return next
}

func loadRuntimeToolConfig(cfg *config.Config, session *ChatSession) *runtimecfg.RuntimeConfig {
	configPath := resolveRuntimeToolConfigPath(cfg, session)
	resolved, _, err := loadCachedRuntimeConfig(configPath)
	if configPath == "" {
		// No runtime.yaml in the .aicli layers (./.aicli/ > ~/.aicli/). The
		// development layouts (backend/configs) are never consulted. A missing
		// optional config is not an error: use the built-in defaults without
		// printing a warning.
		logpkg.Debugf("AICLI runtime tools config not found in ./.aicli or ~/.aicli; using built-in defaults")
		resolved = runtimecfg.DefaultRuntimeConfig()
	} else if err != nil || resolved == nil {
		reason := formatRuntimeConfigLoadFallback(configPath, err)
		// 统一渲染存活时经动态栏投递；未登记交互出口回退 stderr（字节不变，L2 收口）。
		warning := fmt.Sprintf("Warning: 加载 runtime tools 配置失败，已退回默认 sandbox 配置: %s", reason)
		if !NotifyChatDiagnostic(warning) {
			fmt.Fprintf(os.Stderr, "%s\n", warning)
		}
		logpkg.Warnf("AICLI runtime tools config load failed: %s", reason)
		resolved = runtimecfg.DefaultRuntimeConfig()
	} else if session != nil && session.ToolPolicy != nil && session.ToolPolicy.Sandbox != nil {
		runtimeexecutor.OverlaySandboxConfig(&resolved.Sandbox, session.ToolPolicy.Sandbox.Config())
	}
	bindChatSessionStores(resolved, cfg, session, configPath)
	resolved.Workspace.Root = resolveLocalWorkspacePath(resolved, session)
	return resolved
}

// InstallRuntimeShellResolver installs the process-wide shell resolver from the
// layered runtime.yaml. It must be called once from the CLI bootstrap
// (cmd/aicli/main.go), before any tool, job, PTY, detached runner or prompt is
// built — all of those read CurrentShell().
//
// It deliberately does NOT live in a per-session helper such as
// buildLocalChatBackgroundManager: that helper is also called directly by tests
// and when a second session is constructed, so installing there rewrites the
// global shell underneath already-running jobs and leaks the new dialect into
// every later caller in the process. runtime-server has its own bootstrap call.
func InstallRuntimeShellResolver(cfg *config.Config) {
	if cfg == nil {
		return
	}
	runtimeConfig := loadRuntimeToolConfig(cfg, nil)
	if runtimeConfig == nil {
		return
	}
	runtimeexecutor.ConfigureShell(runtimeConfig.Shell)
}

// resolveRuntimeToolConfigPath 解析会话工具面使用的 runtime.yaml 路径：
// 会话/profile 显式路径优先，其次是全局 .aicli 层解析；"" 表示使用内置默认值。
// 与 loadRuntimeToolConfig 共用同一份解析，避免启动期扫描的写入目标与加载来源漂移。
func resolveRuntimeToolConfigPath(cfg *config.Config, session *ChatSession) string {
	configPath := ""
	if session != nil && strings.TrimSpace(session.RuntimeConfigPath) != "" {
		configPath = strings.TrimSpace(session.RuntimeConfigPath)
		// Session/profile paths may still be relative (stored in resumed
		// session metadata or written by an older profile). Anchor them against
		// the CWD/executable search before treating them as missing, so a
		// valid in-tree runtime.yaml is not reported as "未找到配置文件".
		if resolved := resolveExistingPathValue(configPath, false); resolved != "" {
			configPath = resolved
		}
	} else if cfg != nil {
		// runtime.yaml 的 .aicli 层发现（./.aicli → ~/.aicli）与
		// skills_runtime.config_file 无关：该键只是"显式覆盖路径"，不是开关。
		// 此前以非空 config_file 作为发现前置条件，会让删除指针的配置静默
		// 放弃整个运行时层（与 runtime-server 的无条件解析不一致）。
		configPath = resolveGlobalRuntimeConfigPath(cfg)
	}
	return configPath
}

// printWelcome 打印欢迎信息
func printWelcome() {
	ui.PrintWelcome()
}

// chatStartupProviderCreateRowTitle is the leading row of the startup
// provider picker: it routes into the interactive login flow (template-based
// or fully-custom) instead of selecting an existing provider.
const chatStartupProviderCreateRowTitle = "＋ 新建 provider（登录/创建，可使用 preset 模板）"

// chatStartupProviderCreateName is the sentinel returned by the picker when
// the create row is confirmed. It must never collide with a real provider
// name (provider names cannot contain this control prefix).
const chatStartupProviderCreateName = "\x00__create__"

func selectProviderWithReader(cfg *config.Config, reader *bufio.Reader) string {
	// Prefer the /provider-style searchable full-screen picker (fuzzy search,
	// arrow navigation) when the terminal supports it; fall back to the
	// numbered list for pipes/redirects where the alternate-screen UI is
	// unavailable.
	selected, choseCreate := selectProviderStartup(cfg, reader)
	if choseCreate {
		loggedIn, err := runStartupProviderLogin(cfg, reader, "")
		if err != nil {
			if isChatLoginCancelError(err) {
				return ""
			}
			printChatSelectionWarning("provider 登录失败: %s", err.Error())
			return ""
		}
		return loggedIn
	}
	return selected
}

// selectProviderStartup runs the startup picker with the leading create row
// and pending-login routing. It returns (providerName, choseCreate): when
// choseCreate is true the caller must run the login flow; otherwise the
// returned name is an existing provider (or empty on cancel). Pending-login
// rows route into the login flow too (choseCreate=true, but the login flow
// targets that provider).
func selectProviderStartup(cfg *config.Config, reader *bufio.Reader) (string, bool) {
	name, choseCreate := selectProviderStartupFullScreen(cfg)
	if choseCreate {
		return name, true
	}
	if name != "" {
		return name, false
	}
	return selectProviderStartupNumeric(cfg, reader)
}

func selectProviderStartupFullScreen(cfg *config.Config) (string, bool) {
	if cfg == nil {
		return "", false
	}
	terminal := ui.NewTerminal()
	if !ui.CanUseFullScreenList(terminal) {
		return "", false
	}
	items := buildStartupProviderPickerItems(cfg)
	if len(items) == 0 {
		return "", false
	}
	// The full-screen picker blocks on stdin, but reads keys through its own
	// raw-mode loop rather than the tracked reader. Mark the wait so the
	// startup watchdog treats it as "waiting for user input", not a stall.
	beginChatInputWait()
	defer endChatInputWait()
	result, err := ui.RunStartupFullScreenList(context.Background(), terminal, ui.FullScreenListOptions{
		Title:        "选择 Provider",
		Subtitle:     "↑/↓ 选择 · 输入关键词模糊搜索 · Enter 确认 · Esc 取消",
		EmptyMessage: "没有匹配的 provider",
		ConfirmLabel: "使用选中 provider",
		Items:        items,
	})
	if err != nil || result.Cancelled || result.Index < 0 || result.Index >= len(items) {
		return "", false
	}
	selected := strings.TrimSpace(items[result.Index].Title)
	if selected == chatStartupProviderCreateRowTitle {
		return chatStartupProviderCreateName, true
	}
	if provider, ok := cfg.Providers.Items[selected]; ok && providerNeedsLogin(provider) {
		// Pending-login provider: run the login flow for it, then confirm.
		loggedIn, err := runStartupProviderLogin(cfg, nil, selected)
		if err != nil {
			printChatSelectionWarning("provider 登录失败: %s", err.Error())
			return "", false
		}
		return loggedIn, false
	}
	return selected, false
}

// buildStartupProviderPickerItems projects the enabled providers into
// searchable full-screen rows, mirroring the numbered list's descriptions so
// search matches names, protocols, hosts and default models. A leading
// create row always exists (even with zero providers) so the first-startup
// empty state routes into the login flow instead of dead-ending.
func buildStartupProviderPickerItems(cfg *config.Config) []ui.FullScreenListItem {
	createItem := ui.FullScreenListItem{
		Title:      chatStartupProviderCreateRowTitle,
		Detail:     "进入登录/创建流程：preset 模板或完全自定义",
		SearchText: "create new provider 新建 登录 login 模板 template",
	}
	if cfg == nil {
		return []ui.FullScreenListItem{createItem}
	}
	var providers []string
	for name, p := range cfg.Providers.Items {
		if p.Enabled {
			providers = append(providers, name)
		}
	}
	sort.Strings(providers)
	items := make([]ui.FullScreenListItem, 0, len(providers)+1)
	items = append(items, createItem)
	for _, name := range providers {
		summary := ""
		if provider, ok := cfg.Providers.Items[name]; ok {
			summary = describeProviderSelection(provider)
			if hint := providerLoginHintLine(provider); hint != "" {
				if summary != "" {
					summary += " | "
				}
				summary += hint
			}
		}
		searchText := name
		if summary != "" {
			searchText += " " + summary
		}
		items = append(items, ui.FullScreenListItem{
			Title:      name,
			Detail:     summary,
			SearchText: searchText,
		})
	}
	return items
}

// selectProviderStartupNumeric is the numbered-list fallback of the startup
// provider picker (pipes / non-ANSI terminals). Row [1] is always the
// create/login entry; the provider rows follow.
func selectProviderStartupNumeric(cfg *config.Config, reader *bufio.Reader) (string, bool) {
	printChatSelectionSection("选择 Provider")

	// 列出可用的 providers
	var providers []string
	for name, p := range cfg.Providers.Items {
		if p.Enabled {
			providers = append(providers, name)
		}
	}
	sort.Strings(providers)

	printChatSelectionMutedSuffix(fmt.Sprintf("  [%d] %s", 1, chatStartupProviderCreateRowTitle))
	for i, p := range providers {
		summary := ""
		if provider, ok := cfg.Providers.Items[p]; ok {
			summary = describeProviderSelection(provider)
			if hint := providerLoginHintLine(provider); hint != "" {
				summary += " | " + hint
			}
		}
		primary := fmt.Sprintf("  [%d] %s", i+2, p)
		var muted []string
		if summary != "" {
			muted = append(muted, "  "+summary)
		}
		if p == cfg.Providers.DefaultProvider {
			muted = append(muted, " (默认)")
		}
		printChatSelectionMutedSuffix(primary, muted...)
	}
	printChatSelectionBlankLine()

	for {
		printChatSelectionPrompt("请输入选项 (或直接回车使用默认): ")
		input, readErr := reader.ReadString('\n')
		input = strings.TrimSpace(input)

		if input == "" {
			// Closed redirected stdin is not another Enter. Without a
			// default, retrying would print the prompt and warning forever.
			if readErr != nil {
				return cfg.Providers.DefaultProvider, false
			}
			if cfg.Providers.DefaultProvider == "" {
				printChatSelectionWarning("当前没有默认 provider；请选择一个选项或输入 provider 名称")
				continue
			}
			return cfg.Providers.DefaultProvider, false
		}

		if num, err := strconv.Atoi(input); err == nil {
			if num == 1 {
				return chatStartupProviderCreateName, true
			}
			if num >= 2 && num <= len(providers)+1 {
				return providers[num-2], false
			}
			printChatSelectionWarning("无效的选择，请重新输入")
			continue
		}

		for _, p := range providers {
			if strings.EqualFold(p, input) {
				return p, false
			}
		}

		printChatSelectionWarning("无效的选择，请重新输入")
	}
}

func describeProviderSelection(provider config.Provider) string {
	parts := make([]string, 0, 4)

	if protocol := strings.TrimSpace(provider.GetProtocol()); protocol != "" {
		parts = append(parts, "protocol="+protocol)
	}

	if host := providerSelectionHost(provider); host != "" {
		parts = append(parts, "host="+host)
	} else if rawURL := providerSelectionURL(provider); rawURL != "" {
		parts = append(parts, "url="+rawURL)
	}

	if model := strings.TrimSpace(provider.DefaultModel); model != "" {
		parts = append(parts, "model="+model)
	}

	return strings.Join(parts, " | ")
}

func providerSelectionHost(provider config.Provider) string {
	if host := extractChatSessionHost(providerSelectionURL(provider)); host != "" {
		return host
	}
	return extractChatSessionHost(strings.TrimSpace(provider.BaseURL))
}

func providerSelectionURL(provider config.Provider) string {
	if forwardURL := strings.TrimSpace(provider.ForwardURL); forwardURL != "" {
		if strings.HasPrefix(forwardURL, "/") {
			baseURL := strings.TrimSuffix(strings.TrimSpace(provider.BaseURL), "/")
			if baseURL != "" {
				return baseURL + forwardURL
			}
		}
		return forwardURL
	}
	return strings.TrimSpace(provider.BaseURL)
}

func selectModelWithReader(provider config.Provider, reader *bufio.Reader) string {
	// Mirror the provider stage: prefer the /model-style searchable full-screen
	// picker (fuzzy search, arrow navigation, default marker) when the terminal
	// supports it; fall back to the numbered list for pipes/redirects where the
	// alternate-screen UI is unavailable.
	if selected, ok := selectModelFullScreen(provider); ok {
		return selected
	}
	return selectModelWithReaderNumeric(provider, reader)
}

// selectModelFullScreen runs the searchable full-screen model picker — the
// same interaction the typed /model command offers — so the startup
// provider→model flow stays consistent. It returns (model, true) after the
// user confirms a row, and (_, false) when the full-screen UI is unavailable,
// no model is selectable, or the user cancels, so the caller can fall back to
// the numbered prompt.
func selectModelFullScreen(provider config.Provider) (string, bool) {
	terminal := ui.NewTerminal()
	if !ui.CanUseFullScreenList(terminal) {
		return "", false
	}
	// The default model is what the session would use without a prompt, so it
	// anchors the list ordering and the "(当前)" marker.
	options := modelPickerModelOptions(provider, provider.DefaultModel)
	if len(options) == 0 {
		return "", false
	}
	// The full-screen picker blocks on stdin, but reads keys through its own
	// raw-mode loop rather than the tracked reader. Mark the wait so the
	// startup watchdog treats it as "waiting for user input", not a stall.
	beginChatInputWait()
	defer endChatInputWait()
	// The startup picker has no ChatSession, so its rows must stay aligned
	// 1:1 with options: result.Index is used directly to index options below.
	items := buildModelPickerModelItems(options, provider.DefaultModel)
	result, err := ui.RunStartupFullScreenList(context.Background(), terminal, ui.FullScreenListOptions{
		Title:        "选择 Model",
		Subtitle:     "↑/↓ 选择 · 输入关键词模糊搜索 · Enter 确认 · Esc 取消",
		EmptyMessage: "没有可用的模型",
		ConfirmLabel: "使用选中模型",
		Items:        items,
	})
	if err != nil || result.Cancelled || result.Index < 0 || result.Index >= len(items) || result.Index >= len(options) {
		return "", false
	}
	// Index back into the normalized option list: the rendered row title
	// carries a "(当前)" suffix and must not leak into the model name.
	return options[result.Index], true
}

func selectModelWithReaderNumeric(provider config.Provider, reader *bufio.Reader) string {
	printChatSelectionSection("选择 Model")

	models := make([]string, 0, len(provider.SupportedModels))
	for _, name := range provider.SupportedModels {
		if model := config.ConcreteModelName(name); model != "" {
			models = append(models, model)
		}
	}
	if len(models) == 0 {
		return ""
	}

	sort.Strings(models)
	for i, m := range models {
		if m == provider.DefaultModel {
			printChatSelectionMutedSuffix(fmt.Sprintf("  [%d] %s ", i+1, m), "(默认)")
		} else {
			printChatSelectionLine("  [%d] %s", i+1, m)
		}
	}
	printChatSelectionBlankLine()

	for {
		printChatSelectionPrompt("请输入选项 (或直接回车使用默认): ")
		input, _ := reader.ReadString('\n')
		input = strings.TrimSpace(input)

		if input == "" {
			return config.ConcreteModelName(provider.DefaultModel)
		}

		if num, err := strconv.Atoi(input); err == nil {
			if num >= 1 && num <= len(models) {
				return models[num-1]
			}
			printChatSelectionWarning("无效的选择，请重新输入")
			continue
		}

		for _, model := range models {
			if strings.EqualFold(model, input) {
				return model
			}
		}

		return config.ConcreteModelName(input)
	}
}

func selectStreamModeWithReader(reader *bufio.Reader) bool {
	printChatSelectionSection("选择输出模式")

	printChatSelectionLine("  [1] 普通 (等待完整响应)")
	printChatSelectionParts(
		chatPart("  [2] ", style.RoleTextPrimary),
		chatBoldPart("流式", style.RoleSuccess),
		chatPart(" (实时输出) ", style.RoleTextPrimary),
		chatPart("(默认)", style.RoleTextMuted),
	)
	printChatSelectionBlankLine()

	for {
		printChatSelectionPrompt("请输入选项 (默认: 流式): ")
		input, _ := reader.ReadString('\n')
		input = strings.TrimSpace(input)

		if input == "" {
			return true
		}

		switch strings.ToLower(input) {
		case "1", "normal", "n", "普通":
			return false
		case "2", "stream", "s", "流式":
			return true
		}

		printChatSelectionWarning("无效的选择，请重新输入")
	}
}

// printSessionInfo 打印会话信息
func printSessionInfo(session *ChatSession) {
	ui.PrintSessionInfo(buildChatSessionInfo(session))
	if descriptor, ok := chatRuntimeExecutorDescriptor(session.ChatExecutor); ok {
		printChatSessionMetaRow("Runtime Core:", fmt.Sprintf("%s contract=v%d", descriptor.Core.Name, descriptor.Core.ContractVersion))
		printChatSessionMetaRow("Runtime Transport:", descriptor.Transport)
	}

	// 显示 MCP 状态
	if session.MCPEnabled && session.MCPStatus != nil {
		printChatSessionMetaRow("MCP:", fmt.Sprintf("已启用 (%d 个工具, %d 个 MCP 服务器)",
			session.MCPStatus.ToolCount, session.MCPStatus.MCPCount))
	}
	if session.ProfileName != "" {
		profileValue := session.ProfileName
		if session.ProfileAgent != "" {
			profileValue += fmt.Sprintf(" (agent=%s)", session.ProfileAgent)
		}
		printChatSessionMetaRow("Profile:", profileValue)
	}
	if line := formatChatAgentSourceLine(session); line != "" {
		printChatSessionMetaRow("Agent Source:", line)
	}
	if reasoningEffort := runtimetypes.NormalizeReasoningEffort(session.ReasoningEffort); reasoningEffort != "" {
		printChatSessionMetaRow("Reasoning Effort:", reasoningEffort)
	}
	if !chatReasoningOutputEnabled(session) {
		printChatSessionMetaRow("Reasoning Output:", "off")
	}
	if session.LocalRuntimeHost != nil {
		ctx := snapshotChatRuntimeContext(session)
		printChatSessionMetaRow("Permission Mode:", string(ctx.PermissionMode))
		printChatSessionMetaRow("Approval Reuse:", formatChatApprovalReuseMode(ctx.ApprovalReuseMode))
	}
	if queuedCount, draining := queuedInteractiveInputState(session); queuedCount > 0 || draining {
		value := fmt.Sprintf("%d pending", queuedCount)
		if draining {
			value += " (draining)"
		}
		printChatSessionMetaRow("Queued Input:", value)
	}
	if session.DisableTools {
		printChatSessionMetaRow("Tools:", "disabled")
	} else if session.ToolPolicy != nil {
		if names := session.ToolPolicy.AllowedToolNames(); len(names) > 0 {
			printChatSessionMetaRow("Tools Allowlist:", strings.Join(names, ", "))
		}
	}
	if session.HTTPDebug {
		printChatSessionMetaRow("HTTP Debug:", "on")
	}
	if session.RetryConfig.DisableRetries {
		printChatSessionMetaRow("Retry Mode:", "fail-fast")
	}
	printChatSessionCompactLineage(session)
	// Codex Fast preference is already shown via ui.SessionInfo when supported.
}

func printChatSessionCompactLineage(session *ChatSession) {
	runtimeSession := chatRuntimeSessionSnapshot(session)
	if runtimeSession == nil {
		return
	}
	generation := runtimeSessionCompactGeneration(runtimeSession)
	if generation <= 0 {
		return
	}
	// Labels stay within chatSessionMetaLabelWidth (18) so /session rows align.
	printChatSessionMetaRow("Compact Gen:", fmt.Sprintf("#%d", generation))
	if rootTitle := strings.TrimSpace(runtimeSessionContextString(runtimeSession, runtimechat.ContextCompactRootTitle)); rootTitle != "" {
		printChatSessionMetaRow("Compact Root:", rootTitle)
	}
	if rootID := strings.TrimSpace(runtimeSessionContextString(runtimeSession, runtimechat.ContextCompactRootSessionID)); rootID != "" {
		printChatSessionMetaRow("Compact Root ID:", rootID)
	}
}

func printChatSessionMetaRow(label, value string) {
	if strings.TrimSpace(label) == "" {
		return
	}
	printChatSessionInfoRow(os.Stdout, label, value, chatSessionMetaLabelWidth)
}

// formatChatAgentSourceLine renders "source · path" for the active agentdef/profile agent.
// Empty when neither source nor path is known (no agent binding).
func formatChatAgentSourceLine(session *ChatSession) string {
	if session == nil {
		return ""
	}
	source := strings.TrimSpace(session.AgentSource)
	path := strings.TrimSpace(session.AgentSourcePath)
	if path != "" && !strings.HasPrefix(path, "builtin:") {
		path = resolveAbsoluteChatPath(path)
	}
	switch {
	case source != "" && path != "":
		return source + " · " + path
	case path != "":
		return path
	case source != "":
		return source
	default:
		return ""
	}
}

func resolvedChatSkillsMode(session *ChatSession, binding *skillsRuntimeBinding) string {
	if mode := binding.ExposureMode(); mode != "" {
		return mode
	}
	if session != nil && strings.TrimSpace(session.SkillsMode) != "" {
		return strings.TrimSpace(session.SkillsMode)
	}
	return "auto"
}

func resolvedChatSkillsTopK(binding *skillsRuntimeBinding) int {
	if topK := binding.ExposureTopK(); topK > 0 {
		return topK
	}
	return 0
}

func resolveAICLIRetryConfig(cfg *config.Config) RetryConfig {
	retryCfg := defaultRetryConfig()
	if cfg == nil || cfg.AICLI == nil || cfg.AICLI.Retry == nil {
		return retryCfg
	}
	if cfg.AICLI.Retry.MaxTotalTime > 0 {
		retryCfg.MaxRetryTime = cfg.AICLI.Retry.MaxTotalTime
	}
	if cfg.AICLI.Retry.FastRetryCount > 0 {
		retryCfg.FastRetryCount = cfg.AICLI.Retry.FastRetryCount
	}
	if cfg.AICLI.Retry.FastRetryInterval > 0 {
		retryCfg.FastRetryInterval = cfg.AICLI.Retry.FastRetryInterval
	}
	if cfg.AICLI.Retry.SlowRetryInterval > 0 {
		retryCfg.SlowRetryInterval = cfg.AICLI.Retry.SlowRetryInterval
	}
	return retryCfg
}

func resolveAICLIRequestTimeout(cfg *config.Config) time.Duration {
	if cfg == nil || cfg.AICLI == nil || cfg.AICLI.Timeout == nil {
		return 0
	}
	if cfg.AICLI.Timeout.RequestTimeout > 0 {
		return cfg.AICLI.Timeout.RequestTimeout
	}
	return 0
}

func resolveChatOutputFormat(noInteractive bool, outputFlag string, jsonAlias bool) (string, error) {
	output := strings.ToLower(strings.TrimSpace(outputFlag))
	if output == "" && jsonAlias {
		output = "json"
	}

	if !noInteractive {
		if output == "" || output == "text" {
			return "interactive", nil
		}
		return "", fmt.Errorf("--output 仅支持 --no-interactive 模式，当前值: %s", output)
	}

	if output == "" {
		return "text", nil
	}
	switch output {
	case "text", "json":
		return output, nil
	default:
		return "", fmt.Errorf("无效的 output: %s（可选值: text|json）", outputFlag)
	}
}

func shouldDisplayFinalResponse(session *ChatSession, response string) bool {
	if session == nil {
		return false
	}
	if session.Stream && !shouldDisplayActorStreamFallback(session) {
		return false
	}
	return strings.TrimSpace(response) != ""
}

func shouldDisplayActorStreamFallback(session *ChatSession) bool {
	if session == nil || !session.Stream {
		return false
	}
	descriptor, ok := chatRuntimeExecutorDescriptor(session.ChatExecutor)
	return ok && descriptor.unifiedActorRuntime()
}

func wasInteractiveActorResponseAlreadyRendered(session *ChatSession, response string) bool {
	if session == nil || session.NoInteractive || session.JSONOutput || session.RuntimeEventBridge == nil {
		return false
	}
	return chatExecutorUsesRuntimeEvents(session.ChatExecutor) && session.RuntimeEventBridge.HasRenderedAssistantFinalResponse(response)
}

func finalizeInteractiveActorStreamIfNeeded(session *ChatSession, response string) bool {
	if session == nil || session.NoInteractive || session.JSONOutput || !session.Stream || session.RuntimeEventBridge == nil {
		return false
	}
	if !chatExecutorUsesRuntimeEvents(session.ChatExecutor) {
		return false
	}
	if !session.RuntimeEventBridge.HasRenderedAssistantDelta() {
		return false
	}
	completed := false
	if session.Interaction != nil {
		completed = session.Interaction.CompleteAssistantResponse(response)
	} else {
		completed = true
	}
	if completed {
		session.RuntimeEventBridge.MarkAssistantFinalResponseRendered(response)
	}
	return completed
}

func chatExecutorUsesRuntimeEvents(executor aicliChatExecutor) bool {
	descriptor, ok := chatRuntimeExecutorDescriptor(executor)
	return ok && descriptor.unifiedActorRuntime()
}

func chatRuntimeExecutorDescriptor(executor aicliChatExecutor) (aicliRuntimeExecutorDescriptor, bool) {
	if executor == nil {
		return aicliRuntimeExecutorDescriptor{}, false
	}
	return executor.RuntimeDescriptor(), true
}

func shouldPrintChatSessionPreamble(session *ChatSession) bool {
	return session != nil && !session.NoInteractive && !session.JSONOutput
}

// presentChatStartupSession renders startup session context after bootstrap.
//
// Welcome banner and full session meta remain TUI-gated via
// shouldShowChatSessionStartupPreamble. Restored conversation history is
// independent of that gate so CLI resume (`aicli resume`, `aicli chat
// --session`, `--resume`) still shows the transcript the user is continuing.
func presentChatStartupSession(session *ChatSession, opts *chatCommandOptions, loadedRuntimeSession *runtimechat.Session) {
	if session == nil || opts == nil {
		return
	}

	showPreamble := shouldShowChatSessionStartupPreamble(opts)
	if showPreamble {
		presentChatSession(session)
	}
	if !shouldPrintChatSessionPreamble(session) {
		return
	}
	hasHistory := hasVisibleChatHistory(session)

	// Legacy/plain interactive path already printed full meta via presentChatSession;
	// only append the transcript when visible history exists.
	if showPreamble {
		if !hasHistory {
			return
		}
		// ClearPrompt may leave pendingScrollDown layout debt. Do not raw-print
		// a blank here (bypasses surface); printVisibleChatHistory settles debt
		// then owns all content-plane spacing via RenderSupplement / gaps.
		beginDirectInteractiveOutput(session)
		// 主界面优先：composer 先于历史回放落地，用户立即可输入。
		presentStartupInteractiveComposer(session)
		// 会话加载：即使 Scene 已由事件日志重放重建（本次 seed 无新增 unit），
		// 也必须授权一次原生 scrollback 替换，否则历史只停留在视口尾部。
		printVisibleSessionLoadHistory(session, "已加载历史会话")
		// 历史投递走 ReplaceTranscriptAction（整帧替换 Scene），会重置底部面板
		// 状态；回放结束后重新钉住 composer，保证输入行不被历史帧挤掉。
		presentStartupInteractiveComposer(session)
		return
	}

	// A restored runtime handle is metadata, not the source-of-truth gate for
	// transcript visibility. Canonical Messages/ResumeHistory can already be
	// present when a runtime host is unavailable or its startup handle was not
	// retained. In that case, the main primary viewport must still receive the
	// finalized history; otherwise it degenerates into a reasoning-only screen.
	if loadedRuntimeSession != nil {
		// TUI path: skip welcome/meta preamble, but still surface resume status +
		// history so CLI resume matches in-chat `/resume` visibility.
		beginDirectInteractiveOutput(session)
		// 主界面优先：composer 先于 resume 历史/状态投递落地。
		presentStartupInteractiveComposer(session)
		// 同步装载/回放历史可能持续数百毫秒到数秒：先在动态栏展示恢复进度，
		// 待 chat.go 的 startDeferredResumeHistoryLoad 接手（有较早页时更新
		// 计数、没有时立即清除），用户不会在恢复期间看到无反馈的空白。
		showChatResumeProgress(session, chatResumeProgressPhaseRestore, 0, 0)
		printResumeSuccess(session)
		// printResumeSuccess 内部会 seed 历史（同一次 ReplaceTranscript 投递），
		// 因此这里同样需要重新钉住 composer。
		presentStartupInteractiveComposer(session)
		return
	}
	if hasHistory {
		beginDirectInteractiveOutput(session)
		// 主界面优先：composer 先于历史回放落地。
		presentStartupInteractiveComposer(session)
		printVisibleSessionLoadHistory(session, "已加载历史会话")
		// 历史替换帧之后重新钉住 composer（同上）。
		presentStartupInteractiveComposer(session)
	}
}

type chatResponsePayload struct {
	Response                   string   `json:"response"`
	Provider                   string   `json:"provider,omitempty"`
	Protocol                   string   `json:"protocol,omitempty"`
	Model                      string   `json:"model,omitempty"`
	Stream                     bool     `json:"stream"`
	RuntimeCore                string   `json:"runtime_core,omitempty"`
	RuntimeContractVersion     int      `json:"runtime_contract_version,omitempty"`
	RuntimeTransport           string   `json:"runtime_transport,omitempty"`
	SessionID                  string   `json:"session_id,omitempty"`
	SessionPath                string   `json:"session_path,omitempty"`
	SessionStore               string   `json:"session_store,omitempty"`
	SessionState               string   `json:"session_state,omitempty"`
	QueuedInputCount           int      `json:"queued_input_count,omitempty"`
	QueuedInputDraining        bool     `json:"queued_input_draining,omitempty"`
	ReasoningEffort            string   `json:"reasoning_effort,omitempty"`
	RequestedProvider          string   `json:"requested_provider,omitempty"`
	EffectiveProvider          string   `json:"effective_provider,omitempty"`
	RequestedModel             string   `json:"requested_model,omitempty"`
	EffectiveModel             string   `json:"effective_model,omitempty"`
	RequestedReasoningEffort   string   `json:"requested_reasoning_effort,omitempty"`
	EffectiveReasoningEffort   string   `json:"effective_reasoning_effort,omitempty"`
	RequestedPermissionMode    string   `json:"requested_permission_mode,omitempty"`
	EffectivePermissionMode    string   `json:"effective_permission_mode,omitempty"`
	RouteWarnings              []string `json:"route_warnings,omitempty"`
	FallbackUsed               bool     `json:"fallback_used,omitempty"`
	FallbackReason             string   `json:"fallback_reason,omitempty"`
	TotalTokens                int      `json:"total_tokens,omitempty"`
	ResponseTimeMs             int64    `json:"average_response_time_ms,omitempty"`
	LogPath                    string   `json:"log_path,omitempty"`
	DebugLogPath               string   `json:"debug_log_path,omitempty"`
	HTTPArtifactDir            string   `json:"http_artifact_dir,omitempty"`
	LastHTTPRequestPath        string   `json:"last_http_request_path,omitempty"`
	LastHTTPResponsePath       string   `json:"last_http_response_path,omitempty"`
	LocalShellArtifactDir      string   `json:"local_shell_artifact_dir,omitempty"`
	LastLocalShellArtifactPath string   `json:"last_local_shell_artifact_path,omitempty"`
}

func buildChatResponsePayload(session *ChatSession, response string) chatResponsePayload {
	payload := chatResponsePayload{
		Response: response,
	}
	if session == nil {
		return payload
	}
	payload.Provider = session.ProviderName
	payload.Protocol = session.Provider.GetProtocol()
	payload.Model = session.Model
	payload.Stream = session.Stream
	if descriptor, ok := chatRuntimeExecutorDescriptor(session.ChatExecutor); ok {
		payload.RuntimeCore = descriptor.Core.Name
		payload.RuntimeContractVersion = descriptor.Core.ContractVersion
		payload.RuntimeTransport = descriptor.Transport
	}
	payload.ReasoningEffort = runtimetypes.NormalizeReasoningEffort(session.ReasoningEffort)
	payload.RequestedProvider = strings.TrimSpace(firstNonEmptyChatValue(session.RequestedProvider, session.ProviderName))
	payload.EffectiveProvider = strings.TrimSpace(firstNonEmptyChatValue(session.EffectiveProvider, session.ProviderName))
	payload.RequestedModel = strings.TrimSpace(firstNonEmptyChatValue(session.RequestedModel, session.Model))
	payload.EffectiveModel = strings.TrimSpace(firstNonEmptyChatValue(session.EffectiveModel, session.Model))
	payload.RequestedReasoningEffort = runtimetypes.NormalizeReasoningEffort(firstNonEmptyChatValue(session.RequestedReasoningEffort, session.ReasoningEffort))
	payload.EffectiveReasoningEffort = runtimetypes.NormalizeReasoningEffort(firstNonEmptyChatValue(session.EffectiveReasoningEffort, session.ReasoningEffort))
	ctx := snapshotChatRuntimeContext(session)
	payload.RequestedPermissionMode = strings.TrimSpace(firstNonEmptyChatValue(ctx.RequestedPermissionMode, string(ctx.PermissionMode)))
	payload.EffectivePermissionMode = strings.TrimSpace(firstNonEmptyChatValue(ctx.EffectivePermissionMode, string(ctx.PermissionMode)))
	payload.RouteWarnings = append([]string(nil), session.RouteWarnings...)
	payload.FallbackUsed = session.FallbackUsed
	payload.FallbackReason = strings.TrimSpace(session.FallbackReason)
	if session.RuntimeSession != nil {
		payload.SessionID = session.RuntimeSession.ID
		payload.SessionPath = currentRuntimeSessionPath(session)
		payload.SessionStore = currentRuntimeSessionStoreSummary(session)
		payload.SessionState = string(session.RuntimeSession.State)
	}
	payload.QueuedInputCount, payload.QueuedInputDraining = queuedInteractiveInputState(session)
	if session.Logger != nil {
		if summary := session.Logger.CurrentSummary(); summary != nil {
			payload.TotalTokens = summary.TotalTokens
			payload.ResponseTimeMs = summary.AverageResponseTimeMs
		}
		payload.LogPath = currentChatLogFile(session)
		payload.DebugLogPath = currentDebugLogFile(session)
	}
	payload.HTTPArtifactDir = currentRuntimeHTTPArtifactDir(session)
	payload.LocalShellArtifactDir = currentLocalShellArtifactDir(session)
	if session.runtimeHTTPCapture != nil {
		snapshot := session.runtimeHTTPCapture.Snapshot()
		payload.LastHTTPRequestPath = resolveAbsoluteChatPath(snapshot.RequestArtifactPath)
		payload.LastHTTPResponsePath = resolveAbsoluteChatPath(snapshot.ResponseArtifactPath)
	}
	payload.LastLocalShellArtifactPath = currentLastLocalShellArtifactPath(session)
	return payload
}

func renderChatResponse(session *ChatSession, response string) {
	if session == nil {
		return
	}
	if session.JSONOutput {
		payload := buildChatResponsePayload(session, response)
		printCommandJSONOutput("chat", session.JSONEnvelope, payload)
		return
	}
	if session.NoInteractive {
		fmt.Println(response)
		return
	}
	if session.Interaction != nil {
		// This fallback has no runtime assistant event to encode. Keep it out
		// of RenderAssistant, which is also the projection callback for events
		// that have already entered Scene through chatRuntimeEventBridge.
		session.Interaction.RenderLocalAssistant(response)
		return
	}
	newAICLITranscriptRenderer(session).RenderAssistant(response)
}

// runChatLoop 运行聊天循环
func runChatLoop(session *ChatSession, noInteractive bool, initialMessage string) {
	if !noInteractive {
		// AICLI_CHAT_INPUT_LINE_MODE=1：强制按行队列（ConPTY E2E helper 缝）。
		// 伪控制台下 IsInteractiveTerminal() 为真会选中逐键编辑器，而
		// win32-input-mode（?9001）下按键经 conhost 编码，注入原始字符的逐键
		// 路径无法成行——helper 需要确定性的按行语义（2026-10-11）。生产环境
		// 不设置该变量，行为不变。
		forcedLineMode := os.Getenv("AICLI_CHAT_INPUT_LINE_MODE") == "1"
		switch {
		case forcedLineMode:
			ensureChatInputQueue(session)
			if chatDebugFlagEnabled() {
				aicliDiagln("[aicli-diag] input path: line-mode queue (forced by AICLI_CHAT_INPUT_LINE_MODE=1)")
			}
		case shouldUseInteractiveLineEditor(session):
			// 交互 TTY 场景使用逐键 line editor，不再走按行队列。
			session.InputQueue = nil
			if chatDebugFlagEnabled() {
				aicliDiagln("[aicli-diag] input path: interactive line editor (TUI composer)")
			}
		case chatPipeLineEditorPreferredFn():
			// 管道/PTY 场景（MobaXterm、cygwin/mintty、winpty、SSH 等）：
			// legacy 控制台编辑器不可用，且 stdin/stdout 是管道或字符设备。
			// 不启动 queue/pump，由 chatInteractiveReadLine 回退分支独占 stdin
			// 打开逐键编辑器，避免 pump 后台读取与其竞争同一句柄。
			session.InputQueue = nil
			if chatDebugFlagEnabled() {
				aicliDiagln("[aicli-diag] input path: pipe/PTY interactive line editor (direct reader)")
			}
		default:
			ensureChatInputQueue(session)
			if chatDebugFlagEnabled() {
				aicliDiagln("[aicli-diag] input path: line-mode queue (pump/legacy editor)")
			}
		}
	}

	// 设置信号处理（平台特定：Unix 支持 Ctrl+C Ctrl+Break ESC; Windows 仅 Ctrl+C）
	sigChan := make(chan os.Signal, 1)
	var shouldExit atomic.Bool
	stopSignalHandler := setupSignalHandler(session, sigChan, &shouldExit)
	defer stopSignalHandler()

	// 聊天循环
	for {
		// 检查二次终止信号
		if shouldExit.Load() || session.exitRequested.Load() {
			printDirectInteractiveOutput(session, "\n")
			break
		}

		// 重置中断状态（新的输入开始）
		session.ResetInterrupt()
		// 创建新的可取消上下文用于本次操作
		if session.cancelCause != nil {
			session.cancelCause(chatTurnCancelCause(chatTurnCancelReasonNewInputCycle))
		} else if session.cancelFunc != nil {
			session.cancelFunc()
		}
		session.cancelCtx, session.cancelFunc, session.cancelCause = newChatCancelContext()
		if shouldExit.Load() || session.exitRequested.Load() {
			printDirectInteractiveOutput(session, "\n")
			break
		}

		// 能力面自动挂载：后台发现已完成而挂载尚未执行时，在本轮开头（主 goroutine）
		// 立即挂载，见 chat_capabilities_async.go。`$` 技能列表从此不必等首个 turn
		// 或手动执行 /skills 才有候选。
		tryAttachChatCapabilities(session)

		// 恢复态作答：上一进程遗留的 pending 提问/审批在作答前每轮保持可见
		// （历史重放/切换会话会重置底部面板，弹层需要重新铺一次）。
		if !noInteractive {
			ensureRestoredPendingInteractivePrompt(session)
		}

		// goal 续跑 kick：/goal resume 或恢复态提问/审批作答后请求的一次性
		// 续跑在本轮循环开头消费；actor 未就绪时保留 flag，由就绪 watcher
		// 唤醒后再次尝试（见 chat_goal_auto_continue.go）。
		if !noInteractive {
			maybeConsumeDeferredGoalKick(session)
		}

		var input string
		var err error

		// CLI 启动消息在 TUI 初始化和历史恢复完成后优先提交一次。
		// 交互模式提交完成后继续下一轮输入；非交互模式在本轮结束后退出。
		// --script 行源在启动消息之后逐行接管输入：每条在上一轮结束后提交，
		// 耗尽后走正常退出路径（终端还原/会话落盘，chat_scripted_input.go）。
		if initialMessage != "" {
			input = initialMessage
			// 使用后清空，避免循环发送
			initialMessage = ""
		} else if scripted := session.ScriptedInput; scripted != nil && scripted.exhausted() {
			writeEphemeralDirectInteractiveOutput(session, "脚本输入已处理完，正在退出...\n")
			flushEphemeralDirectInteractiveOutput(session)
			break
		} else if scripted := session.ScriptedInput; scripted != nil {
			input = scripted.next()
		} else {
			if !noInteractive {
				showPrompt, notice, err := prepareInteractiveRead(session)
				if err != nil {
					if session.IsInterrupted() {
						continue
					}
					if session != nil && session.Interaction != nil {
						session.Interaction.RenderError(err)
					} else if !unifiedInteractiveOutputMustFailClosed(session) {
						ui.PrintError("操作错误: %v", err)
					}
					continue
				}
				if shouldExit.Load() {
					printDirectInteractiveOutput(session, "\n")
					break
				}
				if notice != "" {
					if session.Interaction != nil {
						session.Interaction.RenderLocalSupplement(notice)
					} else if !unifiedInteractiveOutputMustFailClosed(session) {
						fmt.Println(notice)
					}
				}
				if shouldExit.Load() {
					printDirectInteractiveOutput(session, "\n")
					break
				}
				if showPrompt {
					if session.Interaction != nil {
						session.Interaction.PrintPrompt()
					} else if !unifiedInteractiveOutputMustFailClosed(session) {
						fmt.Print(ui.FormatUserPromptWithAttachments(len(session.ImagePaths)))
					}
				}
				if shouldExit.Load() {
					printDirectInteractiveOutput(session, "\n")
					break
				}
			}

			input, err = chatInteractiveReadLine(session, session.cancelCtx)
			finishChatInteractiveReadPromptState(session, err)
			if session.exitRequested.Load() {
				writeEphemeralDirectInteractiveOutput(session, "正在退出...\n")
				flushEphemeralDirectInteractiveOutput(session)
				break
			}
			if err != nil {
				if errors.Is(err, ui.ErrInteractiveInputTranscriptRequested) {
					openChatTranscriptPager(session)
					continue
				}
				if errors.Is(err, ui.ErrInteractiveInputExitRequested) {
					// 瞬时通知：退出提示属于当前运行的画面，不写会话事件日志，
					// 否则历次运行的「正在退出...」会在下一次 resume 时被重放
					//（/exit 与 Ctrl+C 必须走同一条瞬时入口，见 chat_exit.go）。
					writeEphemeralDirectInteractiveOutput(session, "正在退出...\n")
					// 瞬时通知不落日志，退出前必须有界推完，否则这一行不会被补画。
					flushEphemeralDirectInteractiveOutput(session)
					break
				}
				// Bare Esc on empty composer: open user-turn backtrack picker (Codex-style).
				if errors.Is(err, ui.ErrInteractiveInputBacktrackRequested) {
					handleInteractiveBacktrackSelect(session)
					continue
				}
				// Ctrl+D (EOF)：交互行编辑器场景静默忽略；队列/普通 reader 场景在输入结束后退出循环，避免空转。
				if errors.Is(err, io.EOF) {
					if !shouldUseInteractiveLineEditor(session) {
						// Web 输入唤醒（/web/api/input 排队后取消读取上下文）会把
						// context.Canceled 归一化为 io.EOF；若输入队列中已有 Web
						// 输入待消费，不能当作 stdin 关闭退出，应继续下一轮优先
						// 消费队列（chatInteractiveReadLine 顶部会先读队列）。
						if chatInputQueueHasQueuedLines(session) {
							continue
						}
						// 网格拉起的脱离节点 stdin 是空设备：EOF 只是"没有终端
						// 输入"，不是"输入结束"。只要输入队列还在（Web 侧仍可
						// 投递），就继续等待而不是退出进程（见
						// chatDetachedNodeStdinExhausted）。
						if chatDetachedNodeStdinExhausted() && session != nil && session.InputQueue != nil {
							continue
						}
						printDirectInteractiveOutput(session, "\n")
						break
					}
					continue
				}
				// 读取失败通常是因为用户按了 Ctrl+C
				// 这种情况下应该跳过本次循环，重新开始
				if session.IsInterrupted() {
					continue
				}
				// 其他错误才真正退出
				if session != nil && session.NoInteractive {
					exitCommandError("chat", session.OutputFormat, fmt.Errorf("读取输入失败"), nil)
				}
				printDirectInteractiveOutput(session, "\n"+ui.FormatErrorMessage("读取输入失败")+"\n")
				break
			}
			input = strings.TrimSpace(normalizeQueuedInputLine(input))
		}

		// turn 边界：登记后台项目扫描完成后迟到的 LSP 工具（挂池发生在扫描
		// goroutine，登记只能发生在会话 turn goroutine 上，见 chat_lsp_bootstrap.go）。
		prepareLateLSPToolSurface(session)
		// 同一 turn 边界：应用会话级 MCP 覆盖（临时连接的迟到工具登记 +
		// 被本会话停用 server 的函数撤销；见 chat_mcp_session_scope.go）。
		refreshSessionScopedMCP(session)

		// 处理 Shell 命令（! 前缀）
		if strings.HasPrefix(input, "!") {
			// 在执行前检查中断状态
			if session.IsInterrupted() {
				continue
			}
			if unifiedDirectInteractiveOutput(session) {
				// 统一渲染 TTY 拥有 /shell：命令以捕获模式执行并提交为一个
				// Scene 命令 cell，输出经 post-commit 发送效应作为独立 turn
				// 分享给 AI（与 /shell 斜杠命令同一入口）。
				dispatchChatCommand(session, "/shell "+strings.TrimPrefix(input, "!"), noInteractive)
				continue
			}

			result, err := executeShellCommandDetailed(session, input)
			if err != nil {
				// 检查是否是用户中断
				if session.IsInterrupted() {
					continue
				}
				// 宿主/运行时停止的轮次不是操作失败：停止说明已由 session_end
				// 与停止摘要给出，这里不再重复渲染 "操作错误: context canceled"。
				if isChatTurnStopError(err) {
					continue
				}
				if session != nil && session.NoInteractive {
					exitCommandError("chat", session.OutputFormat, fmt.Errorf("操作错误: %w", err), nil)
				}
				if session != nil && session.Interaction != nil {
					session.Interaction.RenderError(err)
				} else if !unifiedInteractiveOutputMustFailClosed(session) {
					ui.PrintError("操作错误: %v", err)
				}
				continue
			}

			// 将命令输出作为消息发送给 AI
			aiInput := buildShellCommandAIInput(result)
			response, err := sendMessage(session, aiInput)
			if err != nil {
				if !session.IsInterrupted() && isChatTurnStopError(err) {
					continue
				}
				if session != nil && session.NoInteractive {
					exitCommandError("chat", session.OutputFormat, fmt.Errorf("操作错误: %w", err), nil)
				}
				if session != nil && session.Interaction != nil {
					session.Interaction.RenderError(err)
				} else if !unifiedInteractiveOutputMustFailClosed(session) {
					ui.PrintError("操作错误: %v", err)
				}
				continue
			}
			finishSuccessfulChatSend(session, response, noInteractive)
			continue
		}

		// 处理命令
		if strings.HasPrefix(input, "/") {
			if !chatInputCommandAllowed(session, input) {
				// 非 Ready（典型：托管挂起 "Waiting for subagents"，§6.12）时
				// 主循环重新成为读侧；忙时 capture 通道随前台 run 结束已停止，
				// 必须在此把 I/S 档命令接回忙时宿主，否则 /agents、/todos、
				// /help 等设计上允许忙时打开副屏的命令会被整体拒绝（功能隔断）。
				if dispatchBusySlashCommandFromMainLoop(session, input) {
					continue
				}
				// D 档（queue/prompt/未登记）：与运行中 capture 通道一致地「暂存
				// 入队」，会话回到 Ready 后执行，而不是直接丢弃并报「暂不接受
				// slash 命令」（过严：很多命令只是需要延后）。
				if deferBusySlashCommandFromMainLoop(session, input) {
					continue
				}
				if session != nil && session.Interaction != nil {
					session.Interaction.RenderLocalSupplement("[input] 当前状态不是 Ready，暂不接受 slash 命令；可等待 Ready 后重试，或连续按两次 Ctrl+C 中断/退出。")
				}
				continue
			}
			beforeAttachments := 0
			if session != nil {
				beforeAttachments = len(session.ImagePaths)
			}
			if dispatchChatCommand(session, input, noInteractive) {
				break
			}
			// /attach <path> 这类命令在编辑器之外执行：新增附件后把 [Image #N]
			// 令牌写回下一次输入框草稿，保持"删令牌即弃图"的同一套语义。
			appendChatImageTokenForNewAttachments(session, beforeAttachments)
			if noInteractive {
				break
			}
			continue
		}

		// 恢复态作答：这一行是上一进程遗留提问/审批的回答，必须路由给 actor 的
		// 续跑链路，而不是作为新 prompt 提交（否则会撞上 waitForAICLIActorReady
		// 的 30s 挂起态超时）。空行与 live 语义一致：审批=拒绝、可选提问=空回答。
		if !noInteractive && handleRestoredPendingAnswerLine(session, input) {
			continue
		}

		if input == "" && !noInteractive {
			continue
		}

		// 在发送消息前检查中断状态（用户可能在等待输入的过程中按了 Ctrl+C）
		if session.IsInterrupted() {
			continue
		}

		renderSubmittedUserInputEcho(session, input)

		// 发送消息
		response, err := sendMessage(session, input)
		if err != nil {
			interrupted := session.IsInterrupted()
			rememberChatTurnRecovery(session, input, interrupted)
			// 检查是否是用户中断
			if interrupted {
				// 用户中断，直接继续到下一次循环（不打印错误）
				renderChatTurnRecoveryHintForError(session, err)
				continue
			}
			if isChatTurnStopError(err) {
				// 运行时/宿主停止或顶替了本轮（actor_stop、run released、会话切换）：
				// session_end(status=stopped) 已经给出用户可见说明，这里只保留
				// 恢复建议，避免把一次正常停止显示成 "操作错误: context canceled"。
				renderChatTurnRecoveryHintForError(session, err)
				continue
			}
			// 其他错误，打印错误信息
			if session != nil && session.NoInteractive {
				exitCommandError("chat", session.OutputFormat, fmt.Errorf("操作错误: %w", err), nil)
			}
			if session != nil && session.Interaction != nil {
				session.Interaction.RenderError(err)
			} else if !unifiedInteractiveOutputMustFailClosed(session) {
				ui.PrintError("操作错误: %v", err)
			}
			renderChatTurnRecoveryHintForError(session, err)
			continue
		}

		finishSuccessfulChatSend(session, response, noInteractive)

		// 非交互模式下，发送一条消息后退出
		if noInteractive {
			break
		}
	}
}
