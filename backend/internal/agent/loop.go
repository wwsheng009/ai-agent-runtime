package agent

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"hash"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	runtimecheckpoint "github.com/wwsheng009/ai-agent-runtime/internal/checkpoint"
	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextledger"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/errors"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	runtimehooks "github.com/wwsheng009/ai-agent-runtime/internal/hooks"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	llmadapter "github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelrouting"
	"github.com/wwsheng009/ai-agent-runtime/internal/observability"
	"github.com/wwsheng009/ai-agent-runtime/internal/output"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	runtimeprompt "github.com/wwsheng009/ai-agent-runtime/internal/prompt"
	"github.com/wwsheng009/ai-agent-runtime/internal/providerhealth"
	runtimeskill "github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/tokenestimate"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolexec"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolschema"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolsurface"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const emptyTerminalAssistantResponseError = "upstream model returned an empty reply: no text and no tool calls"

// repeatedSemanticToolCallNoticeThreshold aliases the productized warning threshold
// so existing tests and call sites keep a stable local name.
const repeatedSemanticToolCallNoticeThreshold = DoomLoopWarningThreshold

// explorationStallNoticeThreshold is the consecutive read-only step count that
// emits the one-shot tool_loop.exploration_stall_observed observation event.
// The model-facing stall advisory was removed (2026-10-24): consecutive reads
// are legitimate exploration and must not re-inject a reminder every step.
const explorationStallNoticeThreshold = 12

// defaultPromptPreflightAutoCompactRatio is the fallback ratio for prompt
// preflight budgets when a model capability does not pin auto_compact_ratio.
// Keep in sync with compactruntime.defaultAutoCompactRatio (0.9 -> 0.8 on
// 2026-10-14).
const defaultPromptPreflightAutoCompactRatio = 0.8

var errReActRunTimeout = stderrors.New("ReAct run duration limit reached")

// LoopReActConfig ReAct 循环配置
type LoopReActConfig struct {
	MaxSteps       int           `yaml:"maxSteps"`
	MaxToolCalls   int           `yaml:"maxToolCalls"`
	MaxRunDuration time.Duration `yaml:"maxRunDuration"`
	// TurnBudgetTokens 是单轮 token 预算的配置缺省值（PR-4 §6.4）。主 chat 路径
	// 由 --budget-tokens → ChatSession → buildLocalChatLoopConfig 注入；
	// loopRunOptions.BudgetTokens 显式值优先（子代理/团队按任务预算），0 表示不限。
	TurnBudgetTokens     int `yaml:"turnBudgetTokens"`
	MaxExplorationSteps  int `yaml:"maxExplorationSteps"`
	MaxRepeatedToolCalls int `yaml:"maxRepeatedToolCalls"`
	// MaxRepeatedPollCalls is the consecutive identical polling/control call
	// count that triggers the soft polling-backoff advisory (P1-7). Zero uses
	// PollingBackoffNoticeThreshold; negative disables the guard.
	MaxRepeatedPollCalls int                   `yaml:"maxRepeatedPollCalls"`
	EnableThought        bool                  `yaml:"enableThought"`
	EnableToolCalls      bool                  `yaml:"enableToolCalls"`
	EnableParallelTools  bool                  `yaml:"enableParallelTools"`
	MaxParallelToolCalls int                   `yaml:"maxParallelToolCalls"`
	Verbose              bool                  `yaml:"verbose"`
	Temperature          float64               `yaml:"temperature"`
	Provider             string                `yaml:"provider"`
	Model                string                `yaml:"model"`
	ReasoningEffort      string                `yaml:"reasoningEffort"`
	Thinking             *types.ThinkingConfig `yaml:"thinking"`
	// MainAgentRouting 是主 Agent 的动态 route 配置（方案 §6.1）。nil 或
	// enabled=false 时零行为变化：不解析 route、不注册难度上报工具、不改写
	// provider/model/reasoning_effort。
	MainAgentRouting *agentconfig.AICLIMainAgentRoutingConfig `yaml:"-"`
	StopOnSuccess    bool                                     `yaml:"stopOnSuccess"`
	MaxIterations    int                                      `yaml:"maxIterations"`
	// CompletionRequirement is none|complete_task (worker harness constraint).
	CompletionRequirement string `yaml:"completionRequirement"`
	// MaxCompletionRecoveryTurns limits recovery turns when complete_task is missing.
	// Zero with complete_task defaults to 1; negative disables recovery (finish unsatisfied).
	MaxCompletionRecoveryTurns int `yaml:"maxCompletionRecoveryTurns"`
	// StreamSink receives the same incremental model chunks observed by the
	// ReAct loop.  It is intentionally a direct callback rather than another
	// context reporter: the loop owns the reporter context and must not hide a
	// caller-provided reporter behind a nested context value.
	//
	// The callback is optional and is never invoked for nil/empty chunks.
	StreamSink func(llm.StreamChunk) `yaml:"-"`
	// LiveUserInputSource atomically takes user messages queued by an interactive
	// host. The loop consumes them immediately before a model request and persists
	// them in session history. Restore is called if that checkpoint fails.
	LiveUserInputSource LiveUserInputSource `yaml:"-"`
	// OnHistoryCheckpoint 在本轮每次提交 durable 历史后调用一次：assistant
	// 文本、tool 结果、预算/压缩改写等所有历史变更点都会经过它。宿主用它把
	// 长 turn 的历史增量中途落库，避免 turn 结束前权威会话长时间缺失。
	//
	// 工具执行前还会先通知一次（此时 tool 结果尚未产生）：assistant 文本可能
	// 长时间处于「已产出但未提交」状态，宿主的中断/停摆路径需要据此救出产物。
	// 该通知不改变落库语义——是否写库仍由宿主按自己的节流决定，实现必须幂等。
	//
	// 契约：尽力而为。回调只读 messages（不得修改、不得长期持有）；其耗时
	// 计入 step 尾部，实现必须自带节流；失败不得冒泡为 turn 失败，由实现方
	// 自行记录/上报。
	OnHistoryCheckpoint func(ctx context.Context, messages []types.Message) `yaml:"-"`
	// OnProgress 上报一次 run 级进度 tick（方案 §5.4 / P0-1）：LLM 响应完成、
	// 工具调用开始/结束、每步迭代结束各触发一次。宿主据此推进监督面
	// ExecutionRun 的 last_progress_at，避免长任务被误判为停滞。
	//
	// 契约：尽力而为、快速返回（建议非阻塞投递）；失败不得冒泡为 turn 失败。
	OnProgress func(ctx context.Context, kind string) `yaml:"-"`
	// OnBudgetProgress 上报一次运行中的 turn 预算水位（建议稿 §4.2 运行中水位）：
	// 首报必发，其后仅在判决等级变化或整数百分比变化时各触发一次。宿主据此把
	// "tokens 84%" 这类实时读数写进监督账本，父会话在 run 结束前就能看到。
	//
	// 契约同 OnProgress：尽力而为、快速返回；失败不得冒泡为 turn 失败。
	// nil = 完全 no-op（未接线宿主行为不变）。
	OnBudgetProgress func(ctx context.Context, state TurnBudgetState) `yaml:"-"`
	// OnToolObserved 在工具执行完成后回调一次，供只读观察（Phase 1 shadow 拦截
	// grep/view）：参数是工具返回的原始文本（未经 history 截断；ADR-0003 的
	// baseline_n 口径是「被拦截调用实际返回的条目数」）与错误文本。
	//
	// 契约：尽力而为、快速返回（建议非阻塞投递）；不得修改 result；失败不得
	// 冒泡为 turn 失败。nil = 完全 no-op（mode=off / 未接入知识层的路径）。
	OnToolObserved func(ctx context.Context, sessionID string, call types.ToolCall, output string, toolErr string) `yaml:"-"`
	// AgentSessionObligations resolves child agent sessions parked as
	// `agent_session:` obligations (lightweight subagent_spawn children). nil keeps
	// the batch-only §6.12 settle predicate; hosts that park child sessions must
	// wire their durable registry reader so the parked turn can clear once every
	// listed child reached a terminal control-plane state. A record carrying
	// agent-session obligations never settles while this is nil (conservative:
	// never clear on a guess).
	AgentSessionObligations subagentbatch.AgentSessionExecutionResolver `yaml:"-"`
	// TeamObligations resolves team runs parked as `team:` obligations
	// (team_run_start). nil keeps the batch+child-only settle
	// predicate; hosts that park team runs must wire their durable team-store
	// reader so the parked turn can clear once every listed team reached a
	// terminal control-plane state. A record carrying team obligations never
	// settles while this is nil (conservative: never clear on a guess).
	TeamObligations subagentbatch.TeamExecutionResolver `yaml:"-"`
	// BackgroundJobObligations resolves jobs parked as `job:` obligations
	// (job_start with finalization_policy=required). A required job is only
	// parked when the host can prove both the job store and the suspension store
	// survive a restart; otherwise the dispatch is projected as an I9
	// degradation and the parent keeps the legacy detached semantics.
	BackgroundJobObligations subagentbatch.BackgroundJobExecutionResolver `yaml:"-"`
	// ObserveContextUsage receives one provider-reported context observation
	// per LLM call (never the run-level cumulative usage). Hosts persist it so
	// the next turn/run can project prompt size from a real anchor instead of
	// the local estimator alone. nil = in-process ledger only.
	ObserveContextUsage func(observation contextledger.Observation) `yaml:"-"`
	// LoadContextUsage returns the host-persisted anchor for this session.
	// nil = no cross-run anchor (estimation-only behavior).
	LoadContextUsage func() (contextledger.Observation, bool) `yaml:"-"`
	// ContextAccountingMode selects the context accounting source:
	// "" / "provider_first" (default) uses the provider-observed anchor with
	// local estimation for the delta; "estimate_only" restores the legacy
	// estimator-only behavior (kill switch).
	ContextAccountingMode string `yaml:"contextAccountingMode"`
}

// ReActLoop ReAct 循环（Reasoning + Acting）
type ReActLoop struct {
	agent             *Agent
	llmRuntime        *llm.LLMRuntime
	config            *LoopReActConfig
	contextLedger     *contextledger.Ledger
	contextLedgerOnce sync.Once
	turnID            string
	episodeID         string
	// memoryReadMu guards memoryReadIDs, the run-scoped set of ids returned by
	// successful memory_read calls. These ids join the per-answer citation
	// allowlist even when the record was not injected into the prompt.
	memoryReadMu  sync.Mutex
	memoryReadIDs map[string]struct{}
	// memoryContextMu guards the memory ids that were injected at any step of
	// this run. The final answer step may not rebuild the project-memory stage
	// (active-turn replay suppression), so exposure/citation must use the
	// run-scoped union rather than only the last step's context metadata.
	memoryContextMu              sync.Mutex
	memoryContextIDs             map[string]struct{}
	memoryCoreContextIDs         map[string]struct{}
	toolExecMemory               *toolexec.Memory
	parallelToolCallsUnsupported atomic.Bool
	reasoningEffortUnsupported   atomic.Bool
	thinkingUnsupported          atomic.Bool
	temperatureUnsupported       atomic.Bool
	// lastToolSurfaceProjection 记录本 turn 最近一次 computeAvailableTools 是否
	// 命中了 simple-goal 投影（含命中原因），随请求 metadata 暴露为
	// `tool_surface_projected`（账本：docs/architecture/unified-tool-surface-registry.md
	// §10.2/§12.4——投影此前完全不可见，造成 web 会话 25 工具的观测错觉）。
	lastToolSurfaceProjection atomic.Value // store string（"" = 未投影）
	// mainAgentRoute 是本 run 的动态 route 状态（§5.2）。生命周期严格等于一次
	// run()：入口重置、defer 写回基线，任何退出路径都不允许把 route 泄漏到
	// 下一个 turn（MG3）。
	mainAgentRoute mainAgentRouteState
	// malformedToolCallRecoveries 记录同一工具名「连续」被「参数非法」降级重发的
	// 次数：工具一旦成功执行（说明模型已能按 schema 产出合法参数）即清零，防止
	// 跨步骤的历史累计误触护栏；连续非法达到上限才放弃，避免模型反复生成非法参数
	// 导致死循环烧 token（参照 Reasonix repeat_failure_guard）。
	malformedToolCallRecoveries map[string]int
	// reasoningOnlyRecoveries 记录本 run 内「只输出思维链、正文为空且没有工具调用」
	// 的反馈回注次数；下一次成功产出实质输出（正文或工具调用）即清零，与
	// malformedToolCallRecoveries 的「连续」语义一致。连续退化达到上限才放弃，
	// 避免把 prompt 改写重试变成新的死循环。
	reasoningOnlyRecoveries int
	// degenerateRecoveryBudget 是本 run 内 provider 层重采样与 agent 层反馈回注
	// 共享的退化恢复配额（P0-3 item 3）。两层的门控此前各自计数，同一次退化事件
	// 会被相乘放大（单路径 9～18 次尝试）；共享后整 run 的退化重放总数只有单一
	// 上限，且 provider 层通过 ctx 看到同一份实例。
	degenerateRecoveryBudget *llm.DegenerateRecoveryBudget
	// readOnlyDenyStreak 记录本 run 内「连续」被只读策略拒绝的次数；一旦某个
	// 工具执行成功（说明模型已理解边界）即清零，防止跨阶段的累计误触熔断。
	// M6 在 Escalate 阈值（3）时向父会话邮箱发 subagent.requires_write 事件，
	// 在 HardStop 阈值（5）时终止 do-loop（参照 exploration_stall 护栏），
	// 把「模型反复尝试写操作烧 token」变成一次明确的终止。
	readOnlyDenyStreak         int
	readOnlyDenyEscalationSent bool
	// surfaceMismatchStreak counts consecutive calls to tools absent from the
	// frozen turn surface. The calls do not enter pendingFailures, so this is
	// the guard that stops an unbounded retry loop. Any successful tool call
	// resets it.
	surfaceMismatchStreak         int
	surfaceMismatchEscalationSent bool
	surfaceMismatchCount          int
	// runLineage 是本 run 的父链归属（子代理运行由调度器注入）：随
	// llm.request.* 载荷落库，供父会话统计按 root 归集。生命周期等于一次 run()。
	runLineage runLineage
	// reportSchema / reportSubmitted 是结构化回执契约（P1-2'）的 run 作用域
	// 状态：reportSchema 非 nil 时 think() 注入 submit_report 工具，act() 在
	// whitelist/权限门之前处理其调用；接受的回执由 run() 收尾写回 Output。
	// 生命周期严格等于一次 run()：入口重置，重试（同 loop 多次 run）不得
	// 继承上一 attempt 的回执。
	reportSchema    map[string]interface{}
	reportSubmitted map[string]interface{}
	// forkAudit / forkAuditDone 是 fork 子级首请求前缀审计（P2-1' G3）的
	// run 作用域状态：首个组装请求上检查一次继承快照是否仍在最终前缀中，
	// 结果盖进请求 metadata。生命周期等于一次 run()。
	forkAudit     *ForkAuditSpec
	forkAuditDone bool
	// runContextMode 是本次 run 的子代理上下文模式（fresh/fork；主 Agent 为空，
	// §6.5）。随 llm.request.started 载荷与请求 metadata 落库，供 context
	// receipt 与 cache lineage 对账。
	runContextMode string
	// runParentPromptCacheKey 是本次 run 携带的父会话 prompt-cache key（§6.4）。
	runParentPromptCacheKey string
	// runCacheLineageMode 是本次 run 的 cache lineage 标签（§8.4 窄读法）：
	// resume = 续接持久化会话；空 = 未观测（fresh/fork 由 context_mode 承载）。
	runCacheLineageMode string
	// runTaskAttempt 是本次 run 的调度 attempt 序号（§8.2 对账列）。
	runTaskAttempt int
	// currentPromptCacheEpoch 暴露运行中的本地 epoch（run 内推进实时可见），
	// 供 spawn 派发生成 parent_prompt_cache_key；run 外为 nil。
	currentPromptCacheEpoch func() int
	// stopHookContinued marks that this run already continued because a Stop
	// hook blocked finishing. Codex exposes this as stop_hook_active so a hook
	// can avoid blocking forever.
	stopHookContinued bool
	// stopHookContinues counts how many times this run continued because of a
	// Stop hook block. Capped by maxStopHookContinues so a hook that always
	// blocks cannot spin until an unlimited step budget runs out.
	stopHookContinues int
	// pendingHookContexts accumulates PreToolUse additionalContext for the next
	// model request. It is run-scoped and cleared after injection.
	pendingHookContexts []string
}

// maxStopHookContinues bounds how many extra steps a Stop hook may force in one
// run. The limit exists because "hook asks the agent to keep going" is an easy
// accidental infinite loop: any hook whose condition never becomes true keeps
// returning block, and an unlimited maxSteps never stops it.
const maxStopHookContinues = 5

// runLineage 描述本次运行的父链归属；全空 = 顶层运行（不注入载荷）。
type runLineage struct {
	ParentSessionID string
	RootSessionID   string
	SubagentID      string
}

type toolExecutionResult struct {
	Call     types.ToolCall
	Output   interface{}
	Error    string
	Envelope *output.Envelope
}

type pendingToolFailure struct {
	toolName string
	message  string
}

type richToolCaller interface {
	CallToolWithMeta(ctx interface{}, mcpName, toolName string, args map[string]interface{}) (interface{}, map[string]interface{}, error)
}

type toolSourceResolver interface {
	ResolveToolSource(toolName string) string
}

type loopRunOptions struct {
	TraceID   string
	SessionID string
	// ParentSessionID / RootSessionID / SubagentID 是子代理运行的父链归属
	// （schema v9）：非空时随 llm.request.* 载荷落库。RootSessionID 为空且
	// 有父会话时，采集侧按父链回溯兜底（不在此猜测）。
	ParentSessionID         string
	RootSessionID           string
	SubagentID              string
	History                 []types.Message
	IncludePrompt           bool
	Depth                   int
	BudgetTokens            int
	ToolWhitelist           []string
	PromptCacheEpoch        int
	PersistHistory          func([]types.Message) error
	PersistPromptCacheEpoch func(int) error
	// ReportSchema 非 nil 时启用结构化回执契约（P1-2'）：think() 注入
	// submit_report 工具（参数即 schema），子级以其交付结构化回执；
	// 接受的回执成为 run 的最终 Output。
	ReportSchema map[string]interface{}
	// ForkAudit 非 nil 时在首个组装请求上审计继承快照的前缀保持性
	// （P2-1' G3）；由调度器仅为 fork 子级首尝试设置。
	ForkAudit *ForkAuditSpec
	// ParentPromptCacheKey 是父会话 spawn 时刻的 prompt-cache key（§6.4 父/子
	// key 对账）；空串不携带。
	ParentPromptCacheKey string
	// CacheLineageMode 是本次运行的 cache lineage 标签（§8.4 窄读法）：
	// CacheLineageModeResume = 续接持久化会话；空 = 未观测（fresh/fork 的
	// spawn 语义由 context_mode 承载，两字段互补，不重复表达）。
	CacheLineageMode string
	// TaskAttempt 是调度 attempt 序号（§8.2：request↔attempt 对账）；0 = 主
	// Agent 或单次运行（不携带）。
	TaskAttempt int
}

// HistorySession 描述 ReActLoop 运行时需要的最小 session 能力。
type HistorySession interface {
	SessionID() string
	GetMessages() []types.Message
	LastMessage() *types.Message
	ReplaceHistory([]types.Message)
}

type historySessionContextReader interface {
	GetContext(key string) (interface{}, bool)
}

type historySessionContextWriter interface {
	SetContext(key string, value interface{})
}

// PromptCacheEpochSessionContextKey stores the durable prompt-cache generation
// for a session. Hosts that rewrite session history outside ReActLoop (for
// example an explicit session compact command) must advance this value before
// persisting the replacement history.
const PromptCacheEpochSessionContextKey = "aicli.prompt_cache_epoch"

// CacheLineageModeSessionContextKey 是会话级 cache lineage 标记（§8.4 窄读法，
// 2026-10-28 拍板）：宿主在「从持久化历史续接会话」时写入
// CacheLineageModeResume，RunWithSession/ContinueWithSession 读取后随请求
// metadata 与 llm.request.* 载荷落库。纯分析标签：不改变缓存键/epoch/任何行为
// （key 连续性由 session id + 持久化 epoch 既有机制保证）。
const CacheLineageModeSessionContextKey = "aicli.cache_lineage_mode"

// CacheLineageModeResume 是 cache_lineage_mode 当前唯一取值：本次运行续接的是
// 持久化会话（chat/exec resume、subagent_resume 等历史续接路径）。
const CacheLineageModeResume = "resume"

// noteProgress 上报一次进度 tick（方案 §5.4 / P0-1）。契约：尽力而为、
// 快速返回；回调失败不得冒泡为 turn 失败。
func (loop *ReActLoop) noteProgress(ctx context.Context, kind string) {
	if loop == nil || loop.config == nil || loop.config.OnProgress == nil {
		return
	}
	loop.config.OnProgress(ctx, kind)
}

// noteBudgetProgress 上报一次运行中预算水位（建议稿 §4.2）。契约同 noteProgress：
// 尽力而为、快速返回；回调失败不得冒泡为 turn 失败。
func (loop *ReActLoop) noteBudgetProgress(ctx context.Context, state TurnBudgetState) {
	if loop == nil || loop.config == nil || loop.config.OnBudgetProgress == nil {
		return
	}
	loop.config.OnBudgetProgress(ctx, state)
}

// syncKnowledgeExternalChanges 在 turn 边界运行一次知识层的外部变更校正
// （Phase 5 变更源 2：git 状态/HEAD + 已索引文件 stat）。契约：尽力而为、
// 快速返回、不得影响 turn——未挂载知识层时是 no-op，节流与失败降级都在
// Layer 内（SyncExternalChanges）。
func (loop *ReActLoop) syncKnowledgeExternalChanges(ctx context.Context) {
	if loop == nil {
		return
	}
	layer := knowledgeLayerForAgent(loop.agent)
	if layer == nil {
		return
	}
	_, _ = layer.SyncExternalChanges(ctx)
}

// observeToolResult 上报一次工具执行结果（Phase 1 shadow 拦截 grep/view）。
// 契约同 LoopReActConfig.OnToolObserved：尽力而为、不得影响工具结果。
func (loop *ReActLoop) observeToolResult(ctx context.Context, sessionID string, tc types.ToolCall, result toolExecutionResult) {
	if loop == nil || loop.config == nil || loop.config.OnToolObserved == nil {
		return
	}
	loop.config.OnToolObserved(ctx, sessionID, tc, output.RenderFullToolResultContent(result.Output, result.Error), result.Error)
}

// NewReActLoop 创建 ReAct 循环
func NewReActLoop(agent *Agent, llmRuntime *llm.LLMRuntime, config *LoopReActConfig) *ReActLoop {
	if config == nil {
		config = DefaultLoopReActConfig()
	}
	// §5.2：值拷贝 + 嵌套深拷贝后再改字段。动态 route 会改写 provider/model/
	// reasoning_effort，若直接改宿主传入的对象，route 既会跨 turn 泄漏，也会污染
	// 宿主持有的同一份配置（子 Agent 复用父配置时尤其危险）。
	cfg := *config
	cfg.Thinking = types.CloneThinkingConfig(config.Thinking)
	cfg.MainAgentRouting = cloneMainAgentRoutingConfig(config.MainAgentRouting)
	config = &cfg
	config.MaxSteps = NormalizeMaxSteps(config.MaxSteps)
	config.CompletionRequirement = NormalizeCompletionRequirement(config.CompletionRequirement)
	if agent != nil {
		// Hosts wire the durable readers on the agent once; every loop derived
		// from it (including child-agent loops) inherits the missing fields.
		// Explicit LoopReActConfig values still win.
		resolvers := agent.GetObligationResolvers()
		if config.AgentSessionObligations == nil {
			config.AgentSessionObligations = resolvers.AgentSessions
		}
		if config.TeamObligations == nil {
			config.TeamObligations = resolvers.Teams
		}
		if config.BackgroundJobObligations == nil {
			config.BackgroundJobObligations = resolvers.BackgroundJobs
		}
	}
	if config.MaxParallelToolCalls <= 0 {
		config.MaxParallelToolCalls = 1
	}
	if parallelToolsDisabledByEnv() {
		config.EnableParallelTools = false
	}
	if agent != nil && agent.llmRuntime == nil && llmRuntime != nil {
		agent.llmRuntime = llmRuntime
	}

	// Context accounting source: provider-observed anchor + estimated delta by
	// default; "estimate_only" is the explicit kill switch that restores the
	// pre-2026-10-11 estimator-only behavior.
	accountingMode := strings.TrimSpace(config.ContextAccountingMode)
	if accountingMode == "" && agent != nil && agent.config != nil {
		accountingMode = strings.TrimSpace(optionString(agent.config.Options, "context_accounting_mode"))
	}
	config.ContextAccountingMode = accountingMode

	loop := &ReActLoop{
		agent:          agent,
		llmRuntime:     llmRuntime,
		config:         config,
		toolExecMemory: toolexec.NewMemory(toolexec.DefaultTerminalFailureThreshold),
	}
	if !strings.EqualFold(accountingMode, "estimate_only") {
		loop.contextLedger = contextledger.New(promptMessageFingerprint)
	}
	return loop
}

// DefaultLoopReActConfig 返回 NewReActLoop(nil) 使用的默认循环配置。宿主若要在
// 默认配置上附加旁路回调（例如长 turn 中途落库），必须显式取用它：传 nil 时
// 默认配置生成在构造器内部，宿主无法再注入任何回调。
func DefaultLoopReActConfig() *LoopReActConfig {
	return &LoopReActConfig{
		MaxSteps:             0,
		EnableThought:        true,
		EnableToolCalls:      true,
		EnableParallelTools:  true,
		MaxParallelToolCalls: 4,
		Verbose:              false,
		Temperature:          0.7,
		StopOnSuccess:        true,
		MaxIterations:        10,
	}
}

func (loop *ReActLoop) applyRememberedProviderRequestDowngrades(req *llm.LLMRequest) {
	if loop == nil || req == nil {
		return
	}
	if loop.reasoningEffortUnsupported.Load() {
		req.ReasoningEffort = ""
	}
	if loop.thinkingUnsupported.Load() {
		// Anthropic adapters may rebuild thinking from ReasoningEffort; clear both
		// so a remembered thinking rejection cannot reintroduce adaptive thinking.
		req.Thinking = nil
		req.ReasoningEffort = ""
	}
	if loop.temperatureUnsupported.Load() {
		req.Temperature = 0
	}
}

func (loop *ReActLoop) downgradeUnsupportedProviderRequest(req *llm.LLMRequest, err error) string {
	if loop == nil || req == nil || err == nil {
		return ""
	}
	if req.Metadata[llm.MetadataKeyParallelToolCalls] == true && llm.IsUnsupportedRequestParameter(err, llm.MetadataKeyParallelToolCalls) {
		loop.parallelToolCallsUnsupported.Store(true)
		delete(req.Metadata, llm.MetadataKeyParallelToolCalls)
		delete(req.Metadata, "max_parallel_tool_calls")
		return llm.MetadataKeyParallelToolCalls
	}
	if strings.TrimSpace(req.ReasoningEffort) != "" &&
		(llm.IsUnsupportedRequestParameter(err, "reasoning_effort") || llm.IsUnsupportedRequestParameter(err, "reasoning")) {
		loop.reasoningEffortUnsupported.Store(true)
		req.ReasoningEffort = ""
		return "reasoning_effort"
	}
	// Explicit Thinking and ReasoningEffort-derived adaptive thinking both surface
	// as "thinking.*" validation errors (e.g. thinking.adaptive.effort).
	if llm.IsUnsupportedRequestParameter(err, "thinking") {
		hadThinking := req.Thinking != nil
		hadEffort := strings.TrimSpace(req.ReasoningEffort) != ""
		if !hadThinking && !hadEffort {
			return ""
		}
		if hadThinking {
			loop.thinkingUnsupported.Store(true)
			req.Thinking = nil
		}
		if hadEffort {
			// Derived adaptive thinking is rebuilt from ReasoningEffort on Anthropic.
			loop.reasoningEffortUnsupported.Store(true)
			loop.thinkingUnsupported.Store(true)
			req.ReasoningEffort = ""
		}
		return "thinking"
	}
	if req.Temperature != 0 && llm.IsUnsupportedRequestParameter(err, "temperature") {
		loop.temperatureUnsupported.Store(true)
		req.Temperature = 0
		return "temperature"
	}
	return ""
}

func (loop *ReActLoop) requestProvider() string {
	if loop != nil && loop.config != nil {
		if provider := strings.TrimSpace(loop.config.Provider); provider != "" {
			return provider
		}
	}
	if loop != nil && loop.agent != nil && loop.agent.config != nil {
		return strings.TrimSpace(loop.agent.config.Provider)
	}
	return ""
}

func (loop *ReActLoop) requestModel() string {
	if loop != nil && loop.config != nil {
		if model := strings.TrimSpace(loop.config.Model); model != "" {
			return model
		}
	}
	if loop != nil && loop.agent != nil && loop.agent.config != nil {
		return strings.TrimSpace(loop.agent.config.Model)
	}
	return ""
}

// Run 执行 ReAct 循环
func (loop *ReActLoop) Run(ctx context.Context, prompt string) (*Result, error) {
	return loop.run(ctx, prompt, loopRunOptions{
		TraceID:       "trace_" + uuid.NewString(),
		IncludePrompt: true,
	})
}

// RunWithSession 使用 session 的历史作为热上下文，并在每轮后回写。
func (loop *ReActLoop) RunWithSession(ctx context.Context, prompt string, session HistorySession) (*Result, error) {
	if session == nil {
		return nil, errors.New(errors.ErrValidationFailed, "session is nil")
	}

	includePrompt := true
	if last := session.LastMessage(); last != nil && last.Role == "user" && last.Content == prompt {
		includePrompt = false
	}

	ctx = toolctx.WithGoalID(ctx, sessionGoalID(session))
	return loop.run(ctx, prompt, loopRunOptions{
		TraceID:          "trace_" + uuid.NewString(),
		SessionID:        session.SessionID(),
		History:          session.GetMessages(),
		IncludePrompt:    includePrompt,
		PromptCacheEpoch: sessionPromptCacheEpoch(session),
		CacheLineageMode: sessionCacheLineageMode(session),
		PersistHistory: func(messages []types.Message) error {
			durable := stripSystemMessages(messages)
			session.ReplaceHistory(durable)
			loop.notifyHistoryCheckpoint(ctx, durable)
			return nil
		},
		PersistPromptCacheEpoch: func(epoch int) error {
			setSessionPromptCacheEpoch(session, epoch)
			return nil
		},
	})
}

// ContinueWithSession resumes execution from the existing session history without appending a new user prompt.
func (loop *ReActLoop) ContinueWithSession(ctx context.Context, session HistorySession) (*Result, error) {
	if session == nil {
		return nil, errors.New(errors.ErrValidationFailed, "session is nil")
	}

	ctx = toolctx.WithGoalID(ctx, sessionGoalID(session))
	return loop.run(ctx, "", loopRunOptions{
		TraceID:          "trace_" + uuid.NewString(),
		SessionID:        session.SessionID(),
		History:          session.GetMessages(),
		IncludePrompt:    false,
		PromptCacheEpoch: sessionPromptCacheEpoch(session),
		CacheLineageMode: sessionCacheLineageMode(session),
		PersistHistory: func(messages []types.Message) error {
			durable := stripSystemMessages(messages)
			session.ReplaceHistory(durable)
			loop.notifyHistoryCheckpoint(ctx, durable)
			return nil
		},
		PersistPromptCacheEpoch: func(epoch int) error {
			setSessionPromptCacheEpoch(session, epoch)
			return nil
		},
	})
}

// notifyHistoryCheckpoint 把「durable 历史已提交」通知宿主，用于长 turn 的
// 中途增量落库（见 LoopReActConfig.OnHistoryCheckpoint）。回调刻意不返回错误：
// 中途落库失败不能改变 turn 结果，失败由实现方自行记录。
func (loop *ReActLoop) notifyHistoryCheckpoint(ctx context.Context, messages []types.Message) {
	if loop == nil || loop.config == nil || loop.config.OnHistoryCheckpoint == nil {
		return
	}
	loop.config.OnHistoryCheckpoint(ctx, messages)
}

func (loop *ReActLoop) injectLiveUserInput(
	ctx context.Context,
	identity *BuilderIdentity,
	builder *MessageBuilder,
	promptBuilder *MessageBuilder,
	persist func([]types.Message) error,
) error {
	if loop == nil || loop.config == nil || loop.config.LiveUserInputSource == nil ||
		builder == nil || promptBuilder == nil {
		return nil
	}
	batch := loop.config.LiveUserInputSource()
	inputs := normalizeLiveUserInputs(batch.Inputs)
	if len(inputs) == 0 {
		return nil
	}
	for _, input := range inputs {
		message := types.NewUserMessage(input)
		if message == nil {
			continue
		}
		identity.GrantMessage(message)
		builder.Add(*message)
		promptBuilder.Add(*message)
	}
	if err := persistBuilderHistory(builder, persist); err != nil {
		if batch.Restore != nil {
			batch.Restore()
		}
		return err
	}
	loop.notifyHistoryCheckpoint(ctx, builder.Messages())
	return nil
}

func sessionGoalID(session HistorySession) string {
	reader, ok := session.(historySessionContextReader)
	if !ok {
		return ""
	}
	raw, ok := reader.GetContext("aicli.goal")
	if !ok || raw == nil {
		return ""
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return ""
	}
	var owner struct {
		GoalID string `json:"goal_id"`
	}
	if err := json.Unmarshal(data, &owner); err != nil {
		return ""
	}
	return strings.TrimSpace(owner.GoalID)
}

func sessionPromptCacheEpoch(session HistorySession) int {
	reader, ok := session.(historySessionContextReader)
	if !ok {
		return 0
	}
	raw, ok := reader.GetContext(PromptCacheEpochSessionContextKey)
	if !ok {
		return 0
	}
	epoch := intValue(raw)
	if epoch < 0 {
		return 0
	}
	return epoch
}

func setSessionPromptCacheEpoch(session HistorySession, epoch int) {
	writer, ok := session.(historySessionContextWriter)
	if !ok {
		return
	}
	if epoch < 0 {
		epoch = 0
	}
	writer.SetContext(PromptCacheEpochSessionContextKey, epoch)
}

// sessionCacheLineageMode 读取宿主写入的 cache lineage 标记（§8.4 窄读法）。
// 仅接受已知取值（resume）；缺失、类型不符或未知值一律返回空串（未观测），
// 不猜测、不把任意字符串当标签外传。
func sessionCacheLineageMode(session HistorySession) string {
	reader, ok := session.(historySessionContextReader)
	if !ok {
		return ""
	}
	raw, ok := reader.GetContext(CacheLineageModeSessionContextKey)
	if !ok {
		return ""
	}
	value, _ := raw.(string)
	if strings.TrimSpace(value) != CacheLineageModeResume {
		return ""
	}
	return CacheLineageModeResume
}

func (loop *ReActLoop) run(ctx context.Context, prompt string, options loopRunOptions) (result *Result, runErr error) {
	defer func() {
		if result != nil {
			result.SurfaceMismatchCount = loop.surfaceMismatchCount
		}
		ensureAgentResultContract(result, prompt)
	}()
	if loop.agent == nil {
		return nil, errors.New(errors.ErrValidationFailed, "agent is nil")
	}

	if loop.llmRuntime == nil {
		return nil, errors.New(errors.ErrValidationFailed, "LLM runtime is nil")
	}
	loop.turnID = TurnIDFromContext(ctx)
	loop.episodeID = EpisodeIDFromContext(ctx)
	loop.resetMemoryReadIDs()
	loop.resetContextMemoryIDs()
	// 结构化回执契约（P1-2'）：run-scoped 状态入口重置——同一 loop 的重试
	// attempt 不得继承上一 attempt 已接受的回执。
	loop.reportSchema = options.ReportSchema
	loop.reportSubmitted = nil
	loop.stopHookContinued = false
	loop.stopHookContinues = 0
	loop.pendingHookContexts = nil
	// Fork 前缀审计（P2-1'）：同样按 run 重置，重试不自带上一 attempt 的结果。
	loop.forkAudit = options.ForkAudit
	loop.forkAuditDone = false
	loop.runContextMode = resolveRunContextMode(options)
	loop.runParentPromptCacheKey = strings.TrimSpace(options.ParentPromptCacheKey)
	loop.runCacheLineageMode = strings.TrimSpace(options.CacheLineageMode)
	loop.runTaskAttempt = options.TaskAttempt
	// §6.12 收尾（EC-E1"turn 永不结束"防线）：turn_id 在此固定；session_id 必须取
	// 下面解析后的值（与派发方 parkBackgroundTurn 写账本的键同源），因此 settle 的
	// defer 注册在 sessionID 解析之后。记录由派发方（本 loop）维护，chat actor 只读。
	settleTurnID := strings.TrimSpace(loop.turnID)

	loop.agent.SetRunning(true)
	loop.agent.ClearErrors()
	loop.agent.state.CurrentStep = 0

	startTime := types.NewDuration()
	totalToolCalls := 0
	var observations []types.Observation
	hadToolFailure := false
	failureMessages := make([]string, 0, 4)
	pendingFailures := make([]pendingToolFailure, 0, 2)
	toolErrorCount := 0
	recoveredToolErrorCount := 0
	currentCtx := ensureTurnToolSurfaceSnapshot(ctx)
	if loop.config.MaxRunDuration > 0 {
		var runCancel context.CancelFunc
		currentCtx, runCancel = agentWithTimeoutCause(currentCtx, loop.config.MaxRunDuration, errReActRunTimeout)
		defer runCancel()
	}

	// Phase 5 变更源 2（外部变更校正）：turn 边界跑一次 git 状态/HEAD + 已索引
	// 文件 stat 校正，让本 turn 的 Plan/复用判定建立在校正后的版本上
	// （shell/exec 写盘、外部写盘、git checkout 都靠它兜底）。Layer 内部节流
	// （最小间隔）且失败不阻断；未挂载知识层 / reader / off 是 no-op。
	loop.syncKnowledgeExternalChanges(currentCtx)

	// PR-4 §6.4 第 5 条：run 级 prompt cache 熔断器。经 ctx 下发而不落 loop
	// 结构体，think() 的"请求前退避"与重试事件聚合读同一实例，串行/并发 run
	// 之间不会互相污染计数。
	promptBreaker := NewPromptCacheBreaker(PromptCacheBreakerSpec{})
	currentCtx = WithPromptCacheBreaker(currentCtx, promptBreaker)

	// PR-4 §6.4（主 chat 接线）：调用方未显式给出 loopRunOptions.BudgetTokens 时，
	// 回落到 LoopReActConfig.TurnBudgetTokens（--budget-tokens 的配置缺省）。显式值
	// 优先，保证子代理/团队任务的按任务预算不被宿主配置覆盖。
	if options.BudgetTokens <= 0 && loop.config != nil && loop.config.TurnBudgetTokens > 0 {
		options.BudgetTokens = loop.config.TurnBudgetTokens
	}

	// PR-4 §6.4: 单轮预算单一事实源。用量口径与各执行路径一致——已完成步数取循环
	// 计数、耗时取 startTime、token 取 remainingBudget 的已花部分（含压缩旁路），
	// 因此软着陆提示与实际停止条件不会出现双口径。
	turnBudgetSpec := TurnBudgetSpec{
		MaxSteps:     loop.config.MaxSteps,
		MaxWallClock: loop.config.MaxRunDuration,
		MaxTokens:    options.BudgetTokens,
	}
	turnBudgetUsage := TurnBudgetUsage{}
	turnBudgetState := TurnBudgetState{Level: TurnBudgetLevelOK}
	// turnBudgetWarned 门控 80% 水位的**观测告警**事件一次性发射。2026-09-28 起
	// 不再有任何模型侧注入：对 LLM 而言 token 理论无限，模型不感知 token 边界。
	turnBudgetWarned := false
	// §4.2 水位上报的抑制状态：上一次上报的判决等级 + 整数百分比。
	lastBudgetLevel := ""
	lastBudgetPercent := -1
	// turnEventSessionID 承载 turn 生命周期事件的会话标识。它必须在 defer 注册
	// 之前声明：defer 里的 finished 事件在每个退出路径上都要能找到会话 id，
	// 而真正的 sessionID 要到下面（result 分配之后）才解析/生成。
	turnEventSessionID := strings.TrimSpace(options.SessionID)

	defer func() {
		startTime.StopTimer()
		loop.agent.SetRunning(false)
		// UPSTREAM_INVALID_RESPONSE 聚合上报（PR-4 §6.4 第 5 条）：逐条 llm.retry
		// 已在源头被抑制，这里把计数一次性外发（现场 6 次 → 1 条首次 + 1 条汇总）。
		// 放在 result 判空之前：nil result 的退出路径同样不应该吞掉已发生的事实。
		loop.emitAggregatedRetryReport(turnEventSessionID, strings.TrimSpace(options.TraceID), loop.agent.state.CurrentStep, promptBreaker)
		if result == nil {
			return
		}
		if result.Steps <= 0 {
			result.Steps = loop.agent.state.CurrentStep
		}
		if result.Duration.GetDuration() <= 0 {
			result.Duration = *startTime
		}
		if runErr != nil && strings.TrimSpace(result.Error) == "" {
			result.Error = runErr.Error()
		}
		if stderrors.Is(agentContextCause(currentCtx), errReActRunTimeout) {
			result.LimitReached = true
			result.LimitReason = "run_timeout"
		} else if (stderrors.Is(runErr, context.Canceled) || stderrors.Is(runErr, context.DeadlineExceeded)) && result.LimitReason == "" {
			result.LimitReason = "canceled"
		}
		if len(result.Observations) == 0 && len(observations) > 0 {
			result.Observations = observations
		}
		result.ToolErrorCount = toolErrorCount
		result.ToolCalls = totalToolCalls
		result.RecoveredToolErrorCount = recoveredToolErrorCount
		result.UnrecoveredToolErrorCount = len(pendingFailures)
		// 结构化回执契约（P1-2'）：一旦回执被接受即为终态交付物——覆盖文本
		// Output，让宿主/scheduler 的 decode 路径拿到结构化 JSON（DSH 的
		// terminal protection 语义：已接受的回执不再被后续输出改写）。
		if len(loop.reportSubmitted) > 0 {
			if encoded, marshalErr := json.Marshal(loop.reportSubmitted); marshalErr == nil {
				result.Output = string(encoded)
			}
		}
		if runErr != nil && strings.TrimSpace(result.Output) == "" &&
			(stderrors.Is(runErr, context.Canceled) || stderrors.Is(runErr, context.DeadlineExceeded)) {
			result.Output = fmt.Sprintf("当前运行已停止；已保留 %d 条工具观察，可从现有会话继续。", len(result.Observations))
		}
		result.State = loop.agent.GetState()
		// Final budget verdict for every exit path (success, step limit, token
		// limit, timeout, cancel), so hosts never have to recompute the watermark.
		turnBudgetUsage.Elapsed = startTime.GetDuration()
		// result.Steps is the authoritative completed-step count on every exit
		// path; the in-loop value is only "steps finished before the current one".
		if result.Steps > 0 {
			turnBudgetUsage.CompletedSteps = result.Steps
		}
		if !turnBudgetSpec.Empty() {
			turnBudgetState = EvaluateTurnBudget(turnBudgetSpec, turnBudgetUsage)
			result.TurnBudgetLevel = turnBudgetState.Level
			result.TurnBudgetLine = turnBudgetState.Line
		}
		// Prompt cache 熔断的终局计数与聚合计数（同一次 run 的同一份状态，
		// 宿主读 Result 即可，无需从事件流里二次累加）。
		result.PromptCacheBreakerTrips = promptBreaker.Trips()
		result.UpstreamInvalidResponseEvents = promptBreaker.AggregatedTotal()
		// PR-4 落点 C：turn 生命周期收尾事件。observe 侧的白名单与
		// Runtime.RunningTurns 计数早已就绪，但此前没有 emitter，宿主与
		// /debug 永远看不到 agent.turn.*。这里用与 result 同一份终局水位，
		// 保证事件行与 Result.TurnBudgetLine 不会出现双口径。
		loop.emitRuntimeEvent("agent.turn.finished", turnEventSessionID, "", map[string]interface{}{
			"trace_id":     result.TraceID,
			"step":         result.Steps,
			"elapsed_ms":   turnBudgetUsage.Elapsed.Milliseconds(),
			"budget_level": turnBudgetState.Level,
			"budget_ratio": turnBudgetState.Ratio,
		})
	}()

	result = &Result{
		State:  loop.agent.GetState(),
		TurnID: TurnIDFromContext(ctx),
	}
	totalUsage := &types.TokenUsage{}

	// 构建初始对话历史. Plan-mode instructions are derived from the current
	// Previously persisted history is immutable until explicit compaction. Runtime
	// mode changes are represented by appended reminders, never by deleting an old
	// plan-mode item from the provider prefix.
	// 回合级 system 注入（如 /skill 的 ProgramGuide）：只进入本次 run 的请求
	// 历史，跟随 ctx 生命周期，不被写入会话持久历史。
	turnMessages := turnSystemMessagesFromContext(ctx)
	// §5.4 / §7.3：主 Agent 路由启用时追加一次性引导片段。它与 /skill 的
	// ProgramGuide 同属「回合级 system 注入」通道：只进入本次 run 的请求历史，
	// 落盘前被剥掉（Durable=false），因此不改写任何已发送消息（INV-1）；文本只
	// 依赖冻结后的 loop 配置，turn 内逐字节稳定（INV-2）。
	if routingMessage := mainAgentRoutingSystemMessage(loop.mainAgentRouteConfig()); routingMessage != nil {
		turnMessages = append(turnMessages, *routingMessage)
	}
	// P1 §4.5/§4.12：session-scope 抽象指令（如常驻 catalog）从持久历史与回合
	// 消息中提取，重定位到 leading 稳定 system 前缀之后；turn-scope 片段保持
	// 尾部原有顺序。无 session 指令时与旧装配逐字节等价。
	history := composeInitialHistory(options.History, turnMessages, loop.agent.config.SystemPrompt)
	if options.IncludePrompt {
		history = append(history, *types.NewUserMessage(prompt))
	}
	// Hook additionalContext is model-visible but prompt-only: append it to the
	// request view. The reminder channel is stripped before durable persist, so
	// it never rewrites session history.
	if hookContexts := HookAdditionalContextFromContext(currentCtx); len(hookContexts) > 0 {
		if reminder := NewSystemReminderMessage(SystemReminder{
			Kind:    ReminderKindRuntimeAdvisory,
			Body:    strings.Join(hookContexts, "\n\n"),
			Durable: false,
			Extra: types.Metadata{
				"hook_additional_context": true,
			},
		}); reminder != nil {
			history = append(history, *reminder)
		}
	}
	// P1 INV-1（session-message-identity-protocol-20261017）：run 起点构造身份源，
	// 本 run 新建的 assistant/tool 消息在 builder 创建处铸 id（空 turnID 时
	// identity 仍铸 message_id，只是不盖 turn）。
	identity := NewBuilderIdentity(loop.turnID)
	builder := NewMessageBuilderWithIdentity(history, identity)
	// Keep a compact prompt view separate from the full durable audit history.
	// Once preflight compacts a long active turn, later model calls build on that
	// view instead of reprocessing the same raw replay on every step.
	promptBuilder := NewMessageBuilder(history)
	// Bound each inline image attachment to a fraction of the turn prompt
	// budget. Without this, one large screenshot can exceed the send gate on
	// its own and no compaction can bring the prompt back under budget
	// (2026-10-19 incident).
	if limit := loop.imageAttachmentTokenLimit(); limit > 0 {
		builder.WithImageAttachmentTokenLimit(limit)
		promptBuilder.WithImageAttachmentTokenLimit(limit)
	}

	sessionID := options.SessionID
	if sessionID == "" {
		sessionID = "react_" + uuid.NewString()
	}
	// 父链归属随本 run 生命周期（子代理运行由调度器注入；顶层运行为空）。
	// 每次 run 都显式重置，避免复用的 loop 实例把上一次运行的归属泄漏到本次。
	loop.runLineage = runLineage{
		ParentSessionID: strings.TrimSpace(options.ParentSessionID),
		RootSessionID:   strings.TrimSpace(options.RootSessionID),
		SubagentID:      strings.TrimSpace(options.SubagentID),
	}
	// Bind the artifact dereference scope for this run: an agent may read
	// artifacts produced by itself or by its direct parent (fork snapshots keep
	// parent tool messages), never by an unrelated session. The tool falls back
	// to its own session when no scope is bound, so this can only narrow reads.
	currentCtx = toolctx.WithArtifactReadScopeForSessions(currentCtx, sessionID, loop.runLineage.ParentSessionID)
	// §6.12 收尾（EC-E1"turn 永不结束"防线）：本回合的 obligation 批次全部终态时，
	// 挂起记录必须被清掉，turn 才算真正结束；否则 nextTurnID 会永久复用挂起的 turn_id。
	// session_id 取解析后的值，与 parkBackgroundTurn 写账本的键完全一致。
	defer func() {
		loop.settleParkedTurnOnRunEnd(ctx, sessionID, settleTurnID)
		if result != nil {
			result.EpisodeID = strings.TrimSpace(loop.episodeID)
			result.TurnParked = loop.turnStillParked(ctx, sessionID, settleTurnID)
		}
	}()
	traceID := options.TraceID
	if traceID == "" {
		traceID = "trace_" + uuid.NewString()
	}
	result.TraceID = traceID
	turnEventSessionID = sessionID
	// SK-3：主循环观测的 turn 级去重（键 scope:path:name），同一技能跨工具调用只发一次事件。
	implicitInvocationSeen := make(map[string]struct{})
	// PR-4 落点 C：与上面的 finished 配对。started 只带"这轮的上限是多少"，
	// 终局水位在 finished 里回填；step 0 表示尚未完成任何一步。
	loop.emitRuntimeEvent("agent.turn.started", turnEventSessionID, "", map[string]interface{}{
		"trace_id":     traceID,
		"step":         0,
		"max_steps":    NormalizeMaxSteps(loop.config.MaxSteps),
		"budget_level": turnBudgetState.Level,
	})
	// §5.2/§5.10：在第一个 step 之前冻结 turn 基线（含健康门禁闩锁），并用 defer
	// 保证取消、预算硬停、panic 等任何退出路径都写回基线，不把 route 泄漏出去。
	loop.beginTurnRoute(turnEventSessionID, traceID)
	defer loop.endTurnRoute(turnEventSessionID, traceID)
	if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
		return nil, err
	}
	remainingBudget := options.BudgetTokens
	// A prompt-cache key is stable while the prompt history only grows by
	// appending.  Any explicit history replacement (active-turn or semantic
	// compaction) starts a new cache epoch so the provider never associates a
	// rewritten prefix with the previous generation.
	promptCacheEpoch := options.PromptCacheEpoch
	if promptCacheEpoch < 0 {
		promptCacheEpoch = 0
	}
	// §6.4：spawn 派发需要父会话"当前世代"的 key；闭包捕获运行中的本地 epoch，
	// run 内推进（压缩/前缀重写）实时可见；run 结束清空避免跨 run 读到陈旧值。
	loop.currentPromptCacheEpoch = func() int { return promptCacheEpoch }
	defer func() { loop.currentPromptCacheEpoch = nil }()
	// The durable prompt-cache generation must never regress. Run-local advances
	// (pre-turn / mid-turn compaction, prefix-rewrite epoch breaks) are persisted
	// through the same session context the run resumed from; without this they
	// were visible only in request metadata, so the next run restarted at the
	// stale value and reused a "session#prompt-cache-epoch-N" key for *different*
	// prefix bytes (observed: a turn at generation 3 followed by a turn issuing
	// #prompt-cache-epoch-1 again with a rewritten prefix). Best-effort: a failed
	// write only costs a future cache miss, so it is recorded on the agent
	// instead of aborting the run.
	persistPromptCacheEpoch := func(epoch int) {
		if options.PersistPromptCacheEpoch == nil || epoch <= 0 {
			return
		}
		if persistErr := options.PersistPromptCacheEpoch(epoch); persistErr != nil && loop.agent != nil {
			loop.agent.AddError(fmt.Sprintf("persist prompt cache epoch %d failed: %v", epoch, persistErr))
		}
	}
	sessionCompactionRecoveryStep := 0
	sessionCompactionRecoveryInputs := make(map[string]struct{})
	lastToolPromptFingerprint := ""
	repeatedToolPromptFingerprint := 0
	// Doom-loop tracker: soft advisories always-on; hard stop via MaxRepeatedToolCalls.
	doomLoop := NewDoomLoopTracker(loop.config.MaxRepeatedToolCalls)
	// Polling guard: doom-loop exempt wait/read loops still get a soft backoff
	// advisory once the same polling batch repeats (P1-7).
	pollingBackoff := NewPollingBackoffTracker(loop.config.MaxRepeatedPollCalls)
	// lastDispositionFingerprint tracks the last non-success disposition
	// (partial/empty/failed, including STALE_CONTEXT) so identical full-batch
	// replays get a stronger advisory instead of blind unchanged retries.
	lastDispositionFingerprint := ""
	lastDispositionOutcome := ""
	lastDispositionErrorCode := ""
	consecutiveExplorationSteps := 0
	// meta-only 上报的连续免计 step 额度（§5.4 R2）：run 内累计，遇到真实工具批次
	// 归零。额度用尽后上报恢复消耗 step，保证循环收敛（见 mainAgentMetaOnlyStepCredit）。
	metaOnlyFreeSteps := 0
	// 只读拒绝熔断按 run 独立计数：每次 run 开始时清零，避免上个 run 的历史
	// 拒绝数泄漏进新的 do-loop（M6）。并发工具调用导致的并排拒绝仍计入同一
	// streak，只有真正理解边界（某工具执行成功）才会重置。
	loop.readOnlyDenyStreak = 0
	loop.readOnlyDenyEscalationSent = false
	loop.surfaceMismatchStreak = 0
	loop.surfaceMismatchEscalationSent = false
	loop.surfaceMismatchCount = 0
	completionRequirement := NormalizeCompletionRequirement(loop.config.CompletionRequirement)
	maxCompletionRecoveryTurns := normalizeCompletionRecoveryTurns(loop.config.MaxCompletionRecoveryTurns, completionRequirement)
	completionRecoveryUsed := 0
	completionSatisfied := true
	if RequiresCompleteTask(completionRequirement) {
		completionSatisfied = false
	}

	// R3: when permission engine is in plan mode, inject a one-shot plan reminder
	// into the current prompt view. Durable plan state recreates it on resume.
	if rem := loop.planModeSystemReminder(builder.Messages()); rem != nil {
		builder.Add(*rem)
		promptBuilder.Add(*rem)
		if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
			return nil, err
		}
		loop.emitRuntimeEvent(EventSystemReminderInjected, sessionID, "", SystemReminderEventPayload(traceID, 0, SystemReminder{
			Kind:    ReminderKindOf(*rem),
			Body:    stripSystemReminderEnvelope(rem.Content),
			Durable: false,
		}))
	}

	// ReAct 循环：Think - Act - Observe
	for step := 1; !stepExceedsLimit(loop.config.MaxSteps, step); step++ {
		loop.agent.state.CurrentStep = step
		// §5.7：step 边界的 route 记账与成本护栏。route 变更只来自难度上报，这里
		// 不重新解析 route（健康维度在 turn 入口已闩锁，§5.10 规则 1）。
		loop.onStepBoundary(turnEventSessionID, traceID, step)
		turnBudgetUsage.CompletedSteps = step - 1
		turnBudgetUsage.TokensSpent = TokensSpentFromBudget(options.BudgetTokens, remainingBudget)
		if !startTime.Start.IsZero() {
			turnBudgetUsage.Elapsed = time.Since(startTime.Start)
		}
		turnBudgetState = EvaluateTurnBudget(turnBudgetSpec, turnBudgetUsage)
		// §4.2 运行中水位：变化才上报（首报必发；等级或整数百分比变化必发），
		// 避免每个 step 都打一次账本写。nil 回调完全 no-op。
		if !turnBudgetSpec.Empty() {
			percent := int(turnBudgetState.Ratio*100 + 0.5)
			if lastBudgetLevel == "" || turnBudgetState.Level != lastBudgetLevel || percent != lastBudgetPercent {
				lastBudgetLevel = turnBudgetState.Level
				lastBudgetPercent = percent
				loop.noteBudgetProgress(currentCtx, turnBudgetState)
			}
		}
		if turnBudgetState.Level == TurnBudgetLevelSoft && !turnBudgetWarned {
			// §4.2 运行中预算告警（**只作观测**）：跨过 80% 水位发一条独立契约
			// 事件，父会话/监督面/TUI 状态行可订阅"接近预算"。**不向模型注入任何
			// 收尾提示**——对 LLM 而言 token 理论无限，模型侧不感知也不反应 token
			// 边界；真正的硬边界仍由运行时执行（见下方 exhausted 分支）。
			// 一次性由 turnBudgetWarned 门控。
			turnBudgetWarned = true
			loop.emitRuntimeEvent(EventTurnBudgetWarning, sessionID, "",
				TurnBudgetEventPayload(traceID, step, turnBudgetSpec, turnBudgetUsage, turnBudgetState))
		}
		if options.BudgetTokens > 0 && remainingBudget <= 0 {
			// §4.2：token 硬边界此前事件面静默（只有终局 result 的 LimitReached），
			// 补一条 exhausted 事件，让停止时刻即可归因到预算。
			loop.emitRuntimeEvent(EventTurnBudgetExhausted, sessionID, "",
				TurnBudgetEventPayload(traceID, step, turnBudgetSpec, turnBudgetUsage, turnBudgetState))
			result.Success = false
			result.LimitReached = true
			result.LimitReason = "turn_budget"
			result.Output = TurnBudgetHardStopMessage(turnBudgetState)
			result.Error = result.Output
			result.Usage = totalUsage.Clone()
			result.Observations = observations
			result.Steps = step - 1
			result.Duration = *startTime
			builder.AppendAssistantAction(result.Output, nil, nil, nil)
			if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
				return nil, err
			}
			loop.dispatchStopFailureHook(currentCtx, sessionID, traceID, result.Steps, result, "turn_budget")
			return result, nil
		}
		if err := currentCtx.Err(); err != nil {
			result.Success = false
			result.Error = err.Error()
			result.LimitReached = stderrors.Is(agentContextCause(currentCtx), errReActRunTimeout)
			if result.LimitReached {
				result.LimitReason = "run_timeout"
			} else {
				result.LimitReason = "canceled"
			}
			result.Steps = step - 1
			result.Observations = observations
			result.Duration = *startTime
			result.Usage = totalUsage.Clone()
			return result, err
		}

		if loop.config.Verbose {
			fmt.Printf("[Step %d] Starting ReAct iteration\n", step)
		}
		if step == 1 {
			compactedHistory, compactUsage, compacted, compactErr := loop.tryActiveTurnSemanticCompaction(
				currentCtx,
				sessionID,
				traceID,
				step,
				promptBuilder.Messages(),
				0,
				"",
				nil,
				promptCacheEpoch,
				compactruntime.PhasePreTurn,
				"active_turn_start_context_limit",
			)
			if compactErr != nil {
				if ctxErr := currentCtx.Err(); ctxErr != nil {
					return result, ctxErr
				}
			} else if compacted {
				promptBuilder = NewMessageBuilder(compactedHistory)
				promptCacheEpoch++
				persistPromptCacheEpoch(promptCacheEpoch)
				totalUsage.Add(compactUsage)
				result.Usage = totalUsage.Clone()
				if options.BudgetTokens > 0 && compactUsage != nil {
					remainingBudget -= compactUsage.TotalTokens
				}
			}
		}

		// Interactive hosts may move already queued user input into the active
		// run. Consume it after the pre-turn compaction (so compaction cannot
		// discard it) and before the next model request. Each item remains a
		// distinct user message, which preserves FIFO boundaries and makes the
		// steering visible in the durable transcript.
		if err := loop.injectLiveUserInput(currentCtx, identity, builder, promptBuilder, options.PersistHistory); err != nil {
			return nil, err
		}

		// Codex PreToolUse additionalContext is model-visible context for the
		// next request. It is prompt-only and consumed once.
		if len(loop.pendingHookContexts) > 0 {
			if reminder := NewSystemReminderMessage(SystemReminder{
				Kind:    ReminderKindRuntimeAdvisory,
				Body:    strings.Join(loop.pendingHookContexts, "\n\n"),
				Durable: false,
				Extra: types.Metadata{
					"hook_additional_context": true,
				},
			}); reminder != nil {
				promptBuilder.Add(*reminder)
			}
			loop.pendingHookContexts = nil
		}

		// 1. Think: LLM 推理决定下一步行动
		thought, action, usage, err := loop.think(currentCtx, traceID, sessionID, step, prompt, promptBuilder.Messages(), observations, options.ToolWhitelist, remainingBudget, promptCacheEpoch)
		if nextEpoch, ok := promptCacheEpochFromAction(action); ok && nextEpoch > promptCacheEpoch {
			promptCacheEpoch = nextEpoch
			persistPromptCacheEpoch(promptCacheEpoch)
		}
		if err != nil {
			// P0-3 item 4：失败步骤里被重放/丢弃尝试的 provider 上报用量同样计入
			// 本 run 的用量与预算；此前这些 token 完全丢失，预算与用量台账都低估
			// 了真实消耗。
			if usage != nil {
				totalUsage.Add(usage)
				result.Usage = totalUsage.Clone()
				if options.BudgetTokens > 0 {
					remainingBudget -= usage.TotalTokens
				}
			}
			// 模型工具参数非法（invalid_tool_arguments）：不终止 turn，降级为
			// 工具执行反馈回注（附 schema），让模型按 schema 重新输出参数。
			if loop.tryRecoverMalformedToolCall(currentCtx, traceID, sessionID, step, prompt, builder, promptBuilder, options, err) {
				continue
			}
			// 模型只输出思维链（reasoning-only）：正文为空、工具调用为 0，用户看不到
			// 任何实质输出。provider 内层对 stop 型已不再做同 prompt 重采样，这里用
			// 反馈回注改写 prompt 后再请求（与 malformed 恢复同构、有界）。
			if loop.tryRecoverReasoningOnlyReply(traceID, sessionID, step, builder, promptBuilder, options, err) {
				continue
			}
			recoveryHistory := builder.Messages()
			recoveryMetadata := map[string]interface{}(nil)
			recoveryKind := ""
			if preflightErr, ok := AsPromptPreflightError(err); ok {
				if replacement := preflightErr.CloneReplacementHistory(); len(replacement) > 0 {
					recoveryHistory = replacement
				}
				recoveryMetadata = preflightErr.Metadata()
				recoveryKind = "prompt preflight"
			} else if llm.IsContextWindowError(err) {
				recoveryMetadata = map[string]interface{}{
					"reason":         "provider_context_window_recovery",
					"provider_error": err.Error(),
				}
				if inputTokens, windowTokens, ok := llm.ParseContextWindowExceeded(err); ok {
					recoveryMetadata["provider_reported_input_tokens"] = inputTokens
					recoveryMetadata["provider_reported_context_limit"] = windowTokens
				}
				recoveryKind = "provider context window"
			}
			recoveryFingerprint := promptMessageFingerprint(recoveryHistory)
			if sessionCompactionRecoveryStep != step {
				sessionCompactionRecoveryStep = step
				for key := range sessionCompactionRecoveryInputs {
					delete(sessionCompactionRecoveryInputs, key)
				}
			}
			if recoveryKind != "" && markSessionCompactionRecoveryInput(sessionCompactionRecoveryInputs, recoveryFingerprint) {
				recoveredHistory, recovered, recoveryErr := loop.trySessionCompactionRecovery(currentCtx, sessionID, traceID, step, recoveryHistory, recoveryMetadata, promptCacheEpoch)
				if recoveryErr != nil {
					loop.agent.AddError(fmt.Sprintf("session compaction recovery failed after %s error: %v", recoveryKind, recoveryErr))
				} else if recovered && compactionRecoveryMadeProgress(loop.llmRuntime, recoveryHistory, recoveredHistory) {
					nextPromptCacheEpoch := promptCacheEpoch + 1
					// Persist the new generation before the rewritten history.
					// If history persistence subsequently fails, an unnecessary
					// cache miss is safe; persisting rewritten history under the
					// old generation is not.
					if options.PersistPromptCacheEpoch != nil {
						if persistErr := options.PersistPromptCacheEpoch(nextPromptCacheEpoch); persistErr != nil {
							loop.agent.AddError(fmt.Sprintf("persist prompt cache epoch after %s error failed: %v", recoveryKind, persistErr))
							result.Error = err.Error()
							setLLMFailureDiagnostic(result, err)
							result.Usage = totalUsage.Clone()
							result.State = loop.agent.GetState()
							return result, fmt.Errorf("%w: persisted prompt cache epoch failed: %v", err, persistErr)
						}
					}
					if options.PersistHistory != nil {
						if persistErr := options.PersistHistory(recoveredHistory); persistErr != nil {
							loop.agent.AddError(fmt.Sprintf("persist compacted history after %s error failed: %v", recoveryKind, persistErr))
							result.Error = err.Error()
							setLLMFailureDiagnostic(result, err)
							result.Usage = totalUsage.Clone()
							result.State = loop.agent.GetState()
							return result, fmt.Errorf("%w: persisted compacted history failed: %v", err, persistErr)
						}
					}
					builder = NewMessageBuilder(recoveredHistory)
					promptBuilder = NewMessageBuilder(recoveredHistory)
					// Session compaction replaces already-sent history just like the
					// active-turn/preflight compaction paths above.  Do not reuse the
					// old provider cache generation for the rewritten prefix.
					promptCacheEpoch = nextPromptCacheEpoch
					step--
					continue
				}
			}
			loop.agent.AddError(fmt.Sprintf("think failed: %v", err))
			result.Error = err.Error()
			setLLMFailureDiagnostic(result, err)
			result.Usage = totalUsage.Clone()
			result.State = loop.agent.GetState()
			return result, err
		}
		// 成功产出实质输出（正文或工具调用）即清零连续退化计数：与 malformed
		// 恢复的收敛规则一致，避免跨步骤的历史累计提前耗尽恢复预算。
		loop.reasoningOnlyRecoveries = 0
		totalUsage.Add(usage)
		loop.noteProgress(currentCtx, "llm_response")
		result.Usage = totalUsage.Clone()
		if len(action.promptHistory) > 0 {
			promptBuilder = NewMessageBuilder(action.promptHistory)
			// Frozen turn-context snapshots are part of the prompt view. Mirror any
			// newly frozen items into durable history so the next user turn keeps
			// them as an immutable prefix instead of dropping them.
			if appendMissingContextSnapshots(builder, action.promptHistory) {
				if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
					return nil, err
				}
			}
		}
		if options.BudgetTokens > 0 && usage != nil {
			remainingBudget -= usage.TotalTokens
		}

		if loop.config.Verbose {
			fmt.Printf("[Step %d] Thought: %s\n", step, thought)
		}

		// 检查是否已经完成（没有工具调用）
		if len(action.ToolCalls) == 0 {
			if loop.config.Verbose {
				fmt.Printf("[Step %d] No tool calls, finishing\n", step)
			}
			if strings.TrimSpace(action.Content) == "" && !reasoningBlockHasPayload(action.Reasoning) {
				err := fmt.Errorf(emptyTerminalAssistantResponseError)
				loop.agent.AddError(err.Error())
				result.Success = false
				result.Error = err.Error()
				setLLMFailureDiagnostic(result, err)
				result.Steps = step
				result.Observations = observations
				result.Duration = *startTime
				result.Usage = totalUsage.Clone()
				result.State = loop.agent.GetState()
				applyCompletionResultFields(result, completionRequirement, completionSatisfied, completionRecoveryUsed)
				return result, err
			}

			// Worker harness: require team_task_report / team_task_block.
			if RequiresCompleteTask(completionRequirement) {
				if HasSuccessfulTaskOutcomeObservation(observations) {
					completionSatisfied = true
				} else if completionRecoveryUsed < maxCompletionRecoveryTurns && hasRemainingStepBudget(loop.config.MaxSteps, step) {
					completionRecoveryUsed++
					builder.AppendAssistantAction(action.Content, nil, action.Reasoning, action.MessageMetadata)
					promptBuilder.AppendAssistantAction(action.Content, nil, action.Reasoning, action.MessageMetadata)
					reminderMsg := newCompletionRequirementReminderMessage(completionRequirement, completionRecoveryUsed, maxCompletionRecoveryTurns)
					if reminderMsg != nil {
						builder.Add(*reminderMsg)
						promptBuilder.Add(*reminderMsg)
						loop.emitRuntimeEvent(EventSystemReminderInjected, sessionID, "", SystemReminderEventPayload(traceID, step, SystemReminder{
							Kind:    ReminderKindCompletionRequirement,
							Body:    stripSystemReminderEnvelope(reminderMsg.Content),
							Durable: true,
						}))
					}
					if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
						return nil, err
					}
					loop.emitRuntimeEvent("completion.requirement_recovery", sessionID, "", map[string]interface{}{
						"trace_id":               traceID,
						"step":                   step,
						"completion_requirement": completionRequirement,
						"recovery_attempt":       completionRecoveryUsed,
						"max_recovery_turns":     maxCompletionRecoveryTurns,
					})
					if loop.config.Verbose {
						fmt.Printf("[Step %d] Completion requirement recovery %d/%d\n", step, completionRecoveryUsed, maxCompletionRecoveryTurns)
					}
					continue
				} else {
					completionSatisfied = false
				}
			} else {
				completionSatisfied = true
			}

			builder.AppendAssistantAction(action.Content, nil, action.Reasoning, action.MessageMetadata)
			if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
				return nil, err
			}

			result.Success = len(pendingFailures) == 0
			result.Output = action.Content
			result.Reasoning = action.Reasoning
			result.AssistantStreamID = action.assistantStreamID
			result.AssistantStreamSequence = action.assistantStreamSequence
			result.Steps = step
			result.Observations = observations
			result.Duration = *startTime
			result.Usage = totalUsage.Clone()
			if len(pendingFailures) > 0 {
				result.Error = joinFailureMessages(pendingToolFailureMessages(pendingFailures))
			}
			if RequiresCompleteTask(completionRequirement) && !completionSatisfied {
				msg := missingCompletionRequirementMessage(completionRequirement)
				if result.Error == "" {
					result.Error = msg
				} else {
					result.Error = joinFailureMessages([]string{result.Error, msg})
				}
				// Incomplete structured outcome is not a hard failure of the whole run
				// unless there were unrecovered tool errors; mark success false so team
				// runners can fall through to structured/text recovery paths.
				result.Success = false
			}
			applyCompletionResultFields(result, completionRequirement, completionSatisfied, completionRecoveryUsed)

			// Stop gate: hooks may block finishing and force another step when
			// step budget remains (e.g. tests not green yet).
			if result.Success {
				if continueRun, stopMsg, stopNow := loop.dispatchStopHook(currentCtx, sessionID, traceID, step, result, "no_tool_calls"); stopNow {
					if strings.TrimSpace(stopMsg) != "" {
						result.Output = stopMsg
						result.Error = stopMsg
					}
					result.Success = false
					if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
						return nil, err
					}
					return result, nil
				} else if continueRun {
					// Durable history already has the assistant text (above);
					// mirror it into the prompt view and inject a recovery cue.
					promptBuilder.AppendAssistantAction(action.Content, nil, action.Reasoning, action.MessageMetadata)
					reminderMsg := newStopHookReminderMessage(stopMsg)
					if reminderMsg != nil {
						builder.Add(*reminderMsg)
						promptBuilder.Add(*reminderMsg)
						loop.emitRuntimeEvent(EventSystemReminderInjected, sessionID, "", SystemReminderEventPayload(traceID, step, SystemReminder{
							Kind:    ReminderKindStopHook,
							Body:    stripSystemReminderEnvelope(reminderMsg.Content),
							Durable: true,
						}))
					}
					if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
						return nil, err
					}
					loop.emitRuntimeEvent("hooks.stop_blocked", sessionID, "", map[string]interface{}{
						"trace_id": traceID,
						"step":     step,
						"message":  stopMsg,
					})
					// Reset terminal fields; we continue the loop.
					result.Success = false
					result.Output = ""
					result.Error = ""
					result.Reasoning = nil
					continue
				}
			} else {
				loop.dispatchStopFailureHook(currentCtx, sessionID, traceID, step, result, "terminal_without_success")
			}

			// 记录到记忆
			if loop.agent.config.EnableMemory && len(observations) > 0 {
				for _, obs := range observations {
					loop.agent.memory.Add(obs)
				}
			}

			return result, nil
		}
		// §5.4 R2：难度上报不计入工具预算——预算是「真实动作」的配额，把零副作用的
		// 自我描述算进去会让模型倾向不报（上报有代价）。
		if loop.config.MaxToolCalls > 0 && totalToolCalls+budgetedToolCallCount(action.ToolCalls) > loop.config.MaxToolCalls {
			result.Success = false
			result.LimitReached = true
			result.LimitReason = "tool_calls"
			result.ToolCallLimit = loop.config.MaxToolCalls
			result.Output = toolCallLimitReachedMessage(loop.config.MaxToolCalls)
			result.Error = result.Output
			result.Steps = step
			result.Observations = observations
			result.Duration = *startTime
			result.Usage = totalUsage.Clone()
			builder.AppendAssistantAction(result.Output, nil, nil, nil)
			if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
				return nil, err
			}
			loop.dispatchStopFailureHook(currentCtx, sessionID, traceID, step, result, "tool_call_limit")
			return result, nil
		}
		repeatedSemanticAdvisory := ""
		doomObs := doomLoop.ObserveSemanticToolBatch(action.ToolCalls)
		if doomObs.EmitWarning {
			warningPayload := DoomLoopWarningPayload(traceID, step, doomObs)
			// Dual-emit: legacy subscribers + product doom-loop surface.
			loop.emitRuntimeEvent(EventRepeatedSemanticCallObserved, sessionID, "", warningPayload)
			loop.emitRuntimeEvent(EventDoomLoopWarning, sessionID, "", warningPayload)
			observability.RecordDoomLoop("warning")
		}
		if doomObs.RepeatCount >= 2 {
			repeatedSemanticAdvisory = doomObs.Advisory
		}
		// Prefer a stronger, outcome-aware advisory when the model is about to
		// re-issue the same batch that previously returned partial/empty evidence.
		// Parallel partial batches are guided here; they are not a separate doom class.
		if doomObs.Fingerprint != "" && doomObs.Fingerprint == lastDispositionFingerprint && strings.TrimSpace(lastDispositionOutcome) != "" {
			if dispositionAdvisory := dispositionReplayAdvisory(lastDispositionOutcome, doomObs.RepeatCount, lastDispositionErrorCode); dispositionAdvisory != "" {
				// Count advisory emissions for efficiency dashboards
				// (empty/partial/failed with structured codes such as STALE_CONTEXT).
				observability.RecordToolDispositionReplay(lastDispositionOutcome, doomObs.RepeatCount)
				repeatedSemanticAdvisory = joinRuntimeAdvisories(repeatedSemanticAdvisory, dispositionAdvisory)
			}
		}
		// 连续只读步只在阈值处发一次观测事件（遥测/复盘）。产品决策（2026-10-24）：
		// 不再向模型注入 stall 软提醒——连续读取是合法探索，逐步重复的提醒只会
		// 污染上下文并骚扰模型；真正的收敛护栏仍是下面按配置启用的 MaxExplorationSteps。
		consecutiveExplorationSteps = nextExplorationStallCount(consecutiveExplorationSteps, action.ToolCalls)
		if consecutiveExplorationSteps == explorationStallNoticeThreshold {
			loop.emitRuntimeEvent("tool_loop.exploration_stall_observed", sessionID, "", map[string]interface{}{
				"trace_id":                   traceID,
				"step":                       step,
				"consecutive_readonly_steps": consecutiveExplorationSteps,
				"tool_call_count":            len(action.ToolCalls),
			})
		}
		if loop.config.MaxExplorationSteps > 0 && consecutiveExplorationSteps >= loop.config.MaxExplorationSteps {
			result.Success = false
			result.LimitReached = true
			result.LimitReason = "exploration_stall"
			result.Output = explorationLimitReachedMessage(loop.config.MaxExplorationSteps)
			result.Error = result.Output
			result.Steps = step
			result.Observations = observations
			result.Duration = *startTime
			result.Usage = totalUsage.Clone()
			builder.AppendAssistantAction(result.Output, nil, nil, nil)
			if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
				return nil, err
			}
			return result, nil
		}
		// M6 hard-stop：连续只读拒绝达到 HardStop 阈值时终止，终态消息明确
		// 「goal 需要写权限、当前只读子代理无法获得」，与 exploration_stall 一样
		// 把无意义的反复试错变成一次可诊断的终止，而不是无限空转。
		if loop.readOnlyDenyStreak >= ReadOnlyDenyHardStopThreshold {
			result.Success = false
			result.LimitReached = true
			result.LimitReason = "read_only_denial"
			result.Output = readOnlyDenialLimitReachedMessage(loop.readOnlyDenyStreak, ReadOnlyDenyHardStopThreshold)
			result.Error = result.Output
			result.Steps = step
			result.Observations = observations
			result.Duration = *startTime
			result.Usage = totalUsage.Clone()
			builder.AppendAssistantAction(result.Output, nil, nil, nil)
			if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
				return nil, err
			}
			return result, nil
		}
		// Surface-mismatch hard stop: repeated calls to tools the model cannot
		// see would otherwise spin forever now that they are non-fatal.
		if loop.surfaceMismatchStreak >= SurfaceMismatchHardStopThreshold {
			result.Success = false
			result.LimitReached = true
			result.LimitReason = "surface_mismatch"
			result.Output = surfaceMismatchLimitReachedMessage(loop.surfaceMismatchStreak, SurfaceMismatchHardStopThreshold)
			result.Error = result.Output
			result.Steps = step
			result.Observations = observations
			result.Duration = *startTime
			result.Usage = totalUsage.Clone()
			builder.AppendAssistantAction(result.Output, nil, nil, nil)
			if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
				return nil, err
			}
			return result, nil
		}
		if doomObs.ShouldStop {
			termPayload := DoomLoopTerminationPayload(traceID, step, doomObs)
			loop.emitRuntimeEvent(EventDoomLoopTerminated, sessionID, "", termPayload)
			observability.RecordDoomLoop("terminated")
			result.Success = false
			result.LimitReached = true
			result.LimitReason = doomObs.LimitReason
			result.Output = repeatedToolLimitReachedMessage(doomObs.StopLimit)
			result.Error = result.Output
			result.Steps = step
			result.Observations = observations
			result.Duration = *startTime
			result.Usage = totalUsage.Clone()
			builder.AppendAssistantAction(result.Output, nil, nil, nil)
			if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
				return nil, err
			}
			return result, nil
		}
		totalToolCalls += budgetedToolCallCount(action.ToolCalls)
		if fingerprint := actionPromptFingerprint(action); fingerprint != "" {
			if fingerprint == lastToolPromptFingerprint {
				repeatedToolPromptFingerprint++
			} else {
				lastToolPromptFingerprint = fingerprint
				repeatedToolPromptFingerprint = 1
			}
			if repeatedToolPromptFingerprint == 2 {
				loop.emitRuntimeEvent("tool_loop.repeated_prompt_observed", sessionID, "", map[string]interface{}{
					"trace_id":           traceID,
					"step":               step,
					"prompt_fingerprint": fingerprint,
					"repeat_count":       repeatedToolPromptFingerprint,
					"tool_call_count":    len(action.ToolCalls),
				})
			}
		} else {
			lastToolPromptFingerprint = ""
			repeatedToolPromptFingerprint = 0
		}

		// 2. Act: 执行工具调用
		normalizedCalls := builder.AppendAssistantAction(action.Content, action.ToolCalls, action.Reasoning, action.MessageMetadata)
		promptBuilder.AppendAssistantAction(action.Content, normalizedCalls, action.Reasoning, action.MessageMetadata)
		// A5：工具执行前先通知一次"durable 历史已变化"。工具可能长时间运行，
		// 期间被中断/停摆时，宿主的中断路径必须能救出刚产出的 assistant 文本；
		// 这里只做通知（不触发额外的落库语义，落库仍由宿主按自己的节流决定）。
		loop.notifyHistoryCheckpoint(currentCtx, builder.Messages())
		loop.noteProgress(currentCtx, "tool_call_start")
		historySnapshot := builder.Messages()
		toolResults, err := loop.act(currentCtx, traceID, sessionID, step, options.Depth, historySnapshot, normalizedCalls, options.ToolWhitelist)
		if err != nil {
			pollingBackoff.reset()
			loop.agent.AddError(fmt.Sprintf("act failed: %v", err))
			hadToolFailure = true
			failureMessages = append(failureMessages, err.Error())
			pendingFailures = append(pendingFailures, pendingToolFailure{message: err.Error()})
			toolErrorCount++

			// 记录失败观察
			obs := types.NewObservation(fmt.Sprintf("step_%d", step), "execution")
			obs.MarkFailure(err.Error())
			observations = append(observations, *obs)

			result.Error = err.Error()
			result.Observations = observations
			result.Usage = totalUsage.Clone()
			result.State = loop.agent.GetState()

			// 单次失败不立即返回，让 LLM 决定下一步
			if hasRemainingStepBudget(loop.config.MaxSteps, step) {
				result.Success = false
				continue
			}

			return result, err
		}
		if err := loop.observeChildWaitResults(currentCtx, traceID, sessionID, toolResults); err != nil {
			// The result packet is still available to the parent, but a failed
			// durable receipt must remain visible and must not open the settlement
			// gate. Run-end settlement will keep the parked turn for recovery.
			loop.agent.AddError("child results consumption receipt failed: " + err.Error())
		}
		// Observe completed results, not requested windows: the host may clamp a
		// timeout or return ready immediately. Use this same observation for the
		// runtime event and the advisory passed to toolResultsToPayloads below.
		if currentCtx.Err() != nil {
			pollingBackoff.reset()
		} else if pollObs := pollingBackoff.ObserveToolResults(toolResults); pollObs.Advisory != "" {
			repeatedSemanticAdvisory = joinRuntimeAdvisories(repeatedSemanticAdvisory, pollObs.Advisory)
			if pollObs.EmitNotice {
				loop.emitRuntimeEvent(EventPollingBackoffObserved, sessionID, "", map[string]interface{}{
					"trace_id":             traceID,
					"step":                 step,
					"tools":                pollObs.Tools,
					"repeat_count":         pollObs.RepeatCount,
					"notice_threshold":     pollingBackoff.Threshold(),
					"fingerprint":          pollObs.Fingerprint,
					"cumulative_wait_ms":   pollObs.CumulativeWait.Milliseconds(),
					"wait_budget_ms":       PollingWaitBudgetNoticeThreshold.Milliseconds(),
					"wait_budget_exceeded": pollObs.WaitBudgetExceeded,
					"wait_measurement":     "tool_result.waited_ms",
					"scope":                "current_run_polling_streak",
					"advisory":             pollObs.Advisory,
				})
			}
		}
		recordToolResultMetrics(toolResults)
		loop.noteProgress(currentCtx, "tool_call_end")
		for _, toolResult := range toolResults {
			if strings.TrimSpace(toolResult.Error) == "" {
				continue
			}
			hadToolFailure = true
			failureMessages = append(failureMessages, toolResult.Error)
			toolErrorCount++
			// Calls to tools that were never advertised are a prompt/history
			// artifact, not an execution failure: they must not flip the whole
			// run to failed. The streak guard still bounds retries.
			if isUnadvertisedToolDenial(currentCtx, toolResult) {
				continue
			}
			pendingFailures = append(pendingFailures, pendingToolFailure{
				toolName: normalizeRecoveryToolName(toolResult.Call.Name),
				message:  toolResult.Error,
			})
		}
		for _, toolResult := range toolResults {
			if strings.TrimSpace(toolResult.Error) != "" {
				continue
			}
			var recovered int
			pendingFailures, recovered = recoverMatchingToolFailures(pendingFailures, toolResult.Call.Name)
			recoveredToolErrorCount += recovered
		}
		// Recovered failures deliberately do NOT touch the durable fact ledger:
		// tool outcomes are process artifacts and are no longer recorded there,
		// so the transcript plus the compaction summary is the only place they
		// need to be corrected.

		// SK-3：主循环工具面观测（含文档模式技能）——命中隐式调用时发布 skills.invoked。
		loop.observeImplicitSkillInvocations(traceID, sessionID, step, normalizedCalls, toolResults, implicitInvocationSeen)

		// 3. Observe: 记录执行结果
		currentCtx = promoteTeamRunContext(currentCtx, toolResults)
		loop.parkTeamObligationsFromResults(currentCtx, sessionID, toolResults)
		loop.parkBackgroundJobObligationsFromResults(currentCtx, sessionID, toolResults)
		// Observations feed the transient warm-memory projection only. They are
		// not persisted as facts: the ledger keeps the declarative residue a
		// compaction drops, and the compaction boundary writes it.
		observations = loop.observe(currentCtx, toolResults, observations, step)

		// 4. 更新对话历史
		// Prompt path keeps pure advisories; durable builder strips them so
		// session history / resume do not accumulate doom-loop noise (R3 residual).
		toolPayloads := toolResultsToPayloads(toolResults, repeatedSemanticAdvisory)
		// Codex-compatible PostToolUse: the tool already ran, so a block or
		// additionalContext is feedback for the next model step. Apply it only
		// to the prompt view; durable tool results stay free of hook noise.
		postToolStopMessage := ""
		for i := range toolResults {
			decision := loop.agent.dispatchPostToolUseHook(currentCtx, sessionID, toolResults[i])
			if i >= len(toolPayloads) {
				break
			}
			feedback := strings.TrimSpace(decision.Message)
			if decision.Action == runtimehooks.DecisionBlock && feedback == "" {
				feedback = "post_tool_use hook blocked the next step"
			}
			if decision.Action == runtimehooks.DecisionStop && feedback != "" {
				postToolStopMessage = feedback
			}
			contextText := strings.TrimSpace(decision.ExtraContext["additional_context"])
			combined := strings.TrimSpace(strings.Join([]string{feedback, contextText}, "\n\n"))
			if combined == "" {
				continue
			}
			wrapped := FormatSystemReminder(ReminderKindRuntimeAdvisory, combined)
			if wrapped == "" {
				continue
			}
			toolPayloads[i].Content = strings.TrimSpace(toolPayloads[i].Content) + "\n\n" + wrapped
			toolPayloads[i].Metadata["hook_post_tool_use"] = true
			toolPayloads[i].Metadata[MetaSystemReminder] = true
			toolPayloads[i].Metadata[MetaSystemReminderKind] = ReminderKindRuntimeAdvisory
			toolPayloads[i].Metadata[MetaEphemeralInstruction] = true
			toolPayloads[i].Metadata[MetaSystemReminderDurable] = false
		}
		// A pointer to artifact_read is only actionable when the reader is in the
		// current surface. When it is absent, degrade the notice instead of
		// handing the model a dead pointer.
		if toolSurfaceKnown(currentCtx) && !toolAdvertisedInTurn(currentCtx, toolNameArtifactRead) {
			for i := range toolPayloads {
				if i >= len(toolResults) {
					break
				}
				envelope := toolResults[i].Envelope
				toolPayloads[i].Content = output.DegradeArtifactPointerForModel(toolPayloads[i].Content, envelope)
				// toolResultsToPayloads copied metadata before this pass; mirror
				// the unreadable marker explicitly so the model/host see it.
				if envelope != nil && envelope.Metadata["artifact_unreadable"] == true {
					toolPayloads[i].Metadata["artifact_unreadable"] = true
				}
			}
		}
		if fingerprint := semanticToolCallFingerprint(normalizedCalls); fingerprint != "" {
			outcome := dominantToolResultDisposition(toolResults)
			switch outcome {
			case toolresult.OutcomePartial, toolresult.OutcomeEmpty, toolresult.OutcomeFailed:
				lastDispositionFingerprint = fingerprint
				lastDispositionOutcome = outcome
				lastDispositionErrorCode = dominantToolResultErrorCode(toolResults)
			default:
				// Success clears disposition memory so unrelated later calls
				// do not inherit a stale failed/partial advisory.
				lastDispositionFingerprint = ""
				lastDispositionOutcome = ""
				lastDispositionErrorCode = ""
			}
		}
		builder.AppendToolResults(normalizedCalls, DurableToolResultPayloads(toolPayloads))
		promptBuilder.AppendToolResults(normalizedCalls, toolPayloads)
		if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
			return nil, err
		}
		if postToolStopMessage != "" {
			result.Success = false
			result.Output = postToolStopMessage
			result.Error = postToolStopMessage
			result.Steps = step
			result.Observations = observations
			result.Usage = totalUsage.Clone()
			return result, nil
		}

		compactedHistory, compactUsage, compacted, compactErr := loop.tryActiveTurnSemanticCompaction(
			currentCtx,
			sessionID,
			traceID,
			step,
			promptBuilder.Messages(),
			action.toolSchemaTokens,
			action.toolFingerprint,
			usage,
			promptCacheEpoch,
			compactruntime.PhaseMidTurn,
			"context_limit",
		)
		if compactErr != nil {
			if ctxErr := currentCtx.Err(); ctxErr != nil {
				return result, ctxErr
			}
		} else if compacted {
			promptBuilder = NewMessageBuilder(compactedHistory)
			promptCacheEpoch++
			persistPromptCacheEpoch(promptCacheEpoch)
			totalUsage.Add(compactUsage)
			result.Usage = totalUsage.Clone()
			if options.BudgetTokens > 0 && compactUsage != nil {
				remainingBudget -= compactUsage.TotalTokens
			}
		}

		// §5.4 R2/R4：meta-only 响应不消耗 step。上报是「无代价的自我描述」——若它
		// 吃掉 step 预算，模型的最优策略就是不报。这里把 step 计数回退一格（与上面
		// 上下文压缩恢复的 step-- 同一手法），并用连续额度封顶：额度用尽后上报恢复
		// 消耗 step，run() 必然终止。
		if metaOnlyToolBatch(normalizedCalls) {
			if metaOnlyFreeSteps < mainAgentMetaOnlyStepCredit {
				metaOnlyFreeSteps++
				step--
			}
		} else {
			metaOnlyFreeSteps = 0
		}

		if loop.config.Verbose {
			fmt.Printf("[Step %d] Completed %d tool calls\n", step, len(toolResults))
		}
		loop.noteProgress(currentCtx, "iteration_end")
	}

	result.Success = false
	result.LimitReached = true
	// PR-4 §6.4 observability: the step-limit exit previously reported no reason
	// (only the stop-failure hook carried "step_limit"), so /debug consumers could
	// not distinguish it from an unclassified stop.
	result.LimitReason = "step_limit"
	result.StepLimit = NormalizeMaxSteps(loop.config.MaxSteps)
	result.Output = stepLimitReachedMessage(result.StepLimit)
	result.Steps = result.StepLimit
	result.Observations = observations
	result.Duration = *startTime
	result.Usage = totalUsage.Clone()
	if RequiresCompleteTask(completionRequirement) {
		completionSatisfied = HasSuccessfulTaskOutcomeObservation(observations)
		if !completionSatisfied {
			msg := missingCompletionRequirementMessage(completionRequirement)
			if result.Error == "" {
				result.Error = msg
			} else {
				result.Error = joinFailureMessages([]string{result.Error, msg})
			}
		}
	}
	applyCompletionResultFields(result, completionRequirement, completionSatisfied, completionRecoveryUsed)
	builder.AppendAssistantAction(result.Output, nil, nil, nil)
	if err := persistBuilderHistory(builder, options.PersistHistory); err != nil {
		return nil, err
	}
	if hadToolFailure && len(failureMessages) > 0 {
		result.Error = joinFailureMessages(append(failureMessages, result.Output))
	} else if strings.TrimSpace(result.Error) == "" {
		result.Error = result.Output
	} else {
		result.Error = joinFailureMessages([]string{result.Error, result.Output})
	}
	result.State = loop.agent.GetState()
	loop.dispatchStopFailureHook(currentCtx, sessionID, traceID, result.Steps, result, "step_limit")

	return result, nil
}

func reasoningBlockHasPayload(block *types.ReasoningBlock) bool {
	if block == nil {
		return false
	}
	// Provider whitespace is semantic reasoning content and must not be
	// collapsed with TrimSpace. Opaque continuation state/metadata also makes
	// the model response non-empty even when it has no displayable summary.
	return block.RawDisplayText() != "" ||
		strings.TrimSpace(block.OpaqueState) != "" ||
		len(block.Metadata) > 0
}

// maxMalformedToolCallRecoveries 控制同一工具名「参数非法」降级重发的最大次数。
// 超过后放弃降级、走原有错误路径，防止模型反复生成非法参数导致死循环烧 token
// （参照 DeepSeek-Reasonix 的 repeat_failure_guard）。
const maxMalformedToolCallRecoveries = 2

// recoveryBudget 懒初始化本 run 的共享退化恢复配额（P0-3 item 3）。provider 层
// 与 agent 层通过 ctx 读取同一份实例，任一层消耗后另一层立即看到剩余额度。
func (loop *ReActLoop) recoveryBudget() *llm.DegenerateRecoveryBudget {
	if loop == nil {
		return nil
	}
	if loop.degenerateRecoveryBudget == nil {
		loop.degenerateRecoveryBudget = llm.NewDegenerateRecoveryBudget(llm.DefaultDegenerateRecoveryBudget)
	}
	return loop.degenerateRecoveryBudget
}

// tryRecoverMalformedToolCall 处理模型工具参数非法（invalid_tool_arguments）：
// 把「参数非法 + 工具 schema」作为工具执行反馈回注下一轮（re-prompt），
// 让模型按 schema 重新输出参数，而不是终止整个 turn。
// 返回 true 表示已降级注入并应继续循环。
func (loop *ReActLoop) tryRecoverMalformedToolCall(ctx context.Context, traceID, sessionID string, step int, goal string, builder, promptBuilder *MessageBuilder, options loopRunOptions, err error) bool {
	var malformed *llmadapter.MalformedToolCallError
	if !stderrors.As(err, &malformed) || len(malformed.ToolCalls) == 0 {
		return false
	}

	// 护栏：任一工具名连续降级重发已达上限则放弃，避免死循环。
	if loop.malformedToolCallRecoveries == nil {
		loop.malformedToolCallRecoveries = make(map[string]int)
	}
	for _, call := range malformed.ToolCalls {
		if loop.malformedToolCallRecoveries[call.Name] >= maxMalformedToolCallRecoveries {
			// 与 recovered 事件同构的全量快照（排序保证确定性；
			// 注意此处是自增前的历史累计，recovered 是自增后的当批列表）。
			names := make([]string, 0, len(loop.malformedToolCallRecoveries))
			for name := range loop.malformedToolCallRecoveries {
				names = append(names, name)
			}
			sort.Strings(names)
			recoveries := make(map[string]int, len(names))
			for _, name := range names {
				recoveries[name] = loop.malformedToolCallRecoveries[name]
			}
			loop.emitRuntimeEvent("tool.malformed_arguments.guardrail_hit", sessionID, call.Name, map[string]interface{}{
				"trace_id":       traceID,
				"step":           step,
				"tool_names":     names,
				"tool_calls":     len(malformed.ToolCalls),
				"recoveries":     recoveries,
				"max_recoveries": maxMalformedToolCallRecoveries,
			})
			return false
		}
	}

	// P0-3 item 3：provider 层同预算重采样与这里的反馈回注共享同一份 per-run
	// 退化恢复配额，避免两层计数相乘把同一退化样本放大成十几次 HTTP 尝试。
	if budget := loop.recoveryBudget(); budget != nil && !budget.Allow() {
		loop.emitRuntimeEvent("tool.malformed_arguments.guardrail_hit", sessionID, "", map[string]interface{}{
			"trace_id":             traceID,
			"step":                 step,
			"tool_calls":           len(malformed.ToolCalls),
			"reason":               "shared_recovery_budget_exhausted",
			"recovery_budget_used": budget.Used(),
			"recovery_budget_max":  budget.Max(),
			"max_recoveries":       maxMalformedToolCallRecoveries,
		})
		return false
	}

	// 解析当前工具 surface，为每个非法调用找 schema。
	availableTools, _, _, toolErr := loop.resolveAvailableTools(ctx, goal, options.ToolWhitelist)
	if toolErr != nil {
		return false
	}
	schemaByTool := make(map[string]string, len(availableTools))
	for _, td := range availableTools {
		if len(td.Parameters) == 0 {
			continue
		}
		raw, marshalErr := json.Marshal(td.Parameters)
		if marshalErr == nil {
			schemaByTool[td.Name] = string(raw)
		}
	}

	// 构造 assistant 工具调用（参数原文是非法 JSON，无法解析为 Args，置空）+ 失败反馈。
	toolCalls := make([]types.ToolCall, 0, len(malformed.ToolCalls))
	feedbacks := make([]string, 0, len(malformed.ToolCalls))
	reasons := make([]string, 0, len(malformed.ToolCalls))
	evidences := make([]map[string]interface{}, 0, len(malformed.ToolCalls))
	for _, call := range malformed.ToolCalls {
		// call identity 必须稳定且互不冲突：失败调用的 Args 一律是空对象，沿用
		// 「名称+参数」派生的确定性 id 会把同一回合里反复降级的同名调用折叠成同一个
		// id（历史 tool_call/tool_result、durable 回执与 transcript 行互相覆盖）。
		// 这里把 step 与模型给出的调用身份并入种子。
		toolCalls = append(toolCalls, types.ToolCall{
			ID:   malformedToolCallID(call.Index, step, call.ID, call.Name, loop.turnID),
			Name: call.Name,
			Args: map[string]interface{}{},
		})
		schemaText := "(no schema available)"
		if text, ok := schemaByTool[call.Name]; ok && text != "" {
			schemaText = text
		}
		evidences = append(evidences, malformedToolCallEvidence(call, malformed.FinishReason, malformed.Truncated))
		if malformed.Truncated {
			// 预算截断不是 JSON 语法问题：让模型拆分 payload 重发，而不是
			// 原样重发（同预算必然再次截断）。
			feedbacks = append(feedbacks, fmt.Sprintf(
				"Tool call %q was NOT executed because its arguments were cut off by the output budget (%s). %s Re-emit the call with a smaller payload — split large writes into several calls — exactly per this schema:\n%s",
				call.Name,
				malformedCallEvidenceLine(call, malformed.FinishReason, true),
				malformedArgumentPreview(call),
				schemaText))
			reasons = append(reasons, "tool call arguments were cut off by the output budget")
			continue
		}
		feedbacks = append(feedbacks, fmt.Sprintf(
			"Tool call %q was NOT executed because its arguments were not valid JSON (%s). %s Re-emit the call exactly per this schema:\n%s",
			call.Name,
			malformedCallEvidenceLine(call, malformed.FinishReason, false),
			malformedArgumentPreview(call),
			schemaText))
		reasons = append(reasons, "tool call arguments were not valid JSON")
	}

	normalized := builder.AppendAssistantAction("", toolCalls, nil, nil)
	promptBuilder.AppendAssistantAction("", toolCalls, nil, nil)
	payloads := make([]ToolResultPayload, 0, len(normalized))
	for i, call := range normalized {
		content := "Tool call was not executed: its arguments were not valid JSON."
		if i < len(feedbacks) {
			content = feedbacks[i]
		}
		reason := "tool call arguments were not valid JSON"
		if i < len(reasons) {
			reason = reasons[i]
		}
		payloads = append(payloads, ToolResultPayload{
			ToolCallID: call.ID,
			Content:    content,
			// tool_error 是工具结果失败的标准元数据位（上下文压缩与回执对账
			// 同源读取）：缺省时回执会把「未执行」判成 ok=true 记入账本。
			Metadata: types.Metadata{"tool_error": reason},
		})
	}
	builder.AppendToolResults(normalized, DurableToolResultPayloads(payloads))
	promptBuilder.AppendToolResults(normalized, payloads)
	if persistErr := persistBuilderHistory(builder, options.PersistHistory); persistErr != nil {
		return false
	}

	// 未执行的调用同样要投影成 live 工具事件：渲染层只按事件建工具行
	// （tool.requested 建 cell、tool.completed 落终态）。缺少这对事件时这条调用在
	// 实时 transcript 里没有 cell，回合末的 durable 回执对账只能命中「cell 缺失」
	// 的崩溃恢复分支，把工具行补在正文与 agent.turn.finished 之后。
	for i, call := range normalized {
		reason := "tool call arguments were not valid JSON"
		if i < len(reasons) {
			reason = reasons[i]
		}
		var evidence map[string]interface{}
		if i < len(evidences) {
			evidence = evidences[i]
		}
		loop.emitMalformedToolCallOutcome(sessionID, call, step, traceID, reason, payloads[i].Content, evidence)
	}

	for _, call := range malformed.ToolCalls {
		loop.malformedToolCallRecoveries[call.Name]++
	}
	names := make([]string, 0, len(malformed.ToolCalls))
	for _, call := range malformed.ToolCalls {
		names = append(names, call.Name)
	}
	recoveries := make(map[string]int, len(names))
	for _, name := range names {
		recoveries[name] = loop.malformedToolCallRecoveries[name]
	}
	loop.emitRuntimeEvent("tool.malformed_arguments.recovered", sessionID, strings.Join(names, ","), map[string]interface{}{
		"trace_id":       traceID,
		"step":           step,
		"tool_names":     names,
		"tool_calls":     len(malformed.ToolCalls),
		"recoveries":     recoveries,
		"max_recoveries": maxMalformedToolCallRecoveries,
		// P0-2：把「什么形态、是否截断、finish_reason」和重试计数分开落库，
		// 离线可按 parse_class 聚合而无需原始参数文本。
		"evidence":      evidences,
		"truncated":     malformed.Truncated,
		"finish_reason": malformed.FinishReason,
	})
	return true
}

// malformedToolCallEvidence 把一次非法调用的解析证据投影成运行时事件字段。
// 只含分类/偏移/长度/哈希等元数据，不含原始参数文本（P0-2 安全约束）。
func malformedToolCallEvidence(call llmadapter.MalformedToolCall, finishReason string, truncated bool) map[string]interface{} {
	evidence := map[string]interface{}{
		"tool":          call.Name,
		"parse_class":   call.ParseClass,
		"arg_bytes":     call.ArgumentBytes,
		"arg_sha256":    call.ArgumentSHA256,
		"arg_fragments": call.ArgumentFragments,
		"finish_reason": finishReason,
		"truncated":     truncated,
		"not_executed":  true,
		"tool_call_id":  call.ID,
	}
	if call.ParseOffset > 0 {
		evidence["parse_offset"] = call.ParseOffset
	}
	if evidence["parse_class"] == "" {
		evidence["parse_class"] = "other"
	}
	return evidence
}

// malformedToolCallID 为「参数非法、未执行」的降级调用分配稳定且在会话内唯一的
// call id。
//
// 种子并入 turnID、step 与模型给出的调用身份（providerID）：
//   - 同一回合里反复降级时 Args 都是空对象，若只按 index+name+args 派生，两次不同
//     的失败会折叠成同一个 call identity；
//   - step 在每个 turn 都从 1 重新计数，provider 给出的 id 也可能是固定的
//     "call-bad"；只并入 step 会让「上一 turn 的同类失败」和「本 turn 的失败」碰撞
//     （P1-2）。turnID 由派发方在 run 开始时固定并持久化，因此同一回合的重放/恢复
//     仍得到同一 id，跨 turn 不再碰撞。
func malformedToolCallID(index, step int, providerID, name, turnID string) string {
	seed := fmt.Sprintf("%s#step=%d#provider_id=%s#turn=%s",
		strings.TrimSpace(name), step, strings.TrimSpace(providerID), strings.TrimSpace(turnID))
	return types.DeterministicToolCallIDFromJSON("toolcall_", index, seed, json.RawMessage(`{}`))
}

// maxMalformedFeedbackArgumentBytes 是失败反馈中原始参数的最大展示字节数（P1-2）。
// 全文回贴坏参数会把上下文和 token 预算一起拖大，也强化模型的错误续写；有界展示
// 「头部 + 尾部 + 出错偏移窗口」，既保留定位信息又把反馈控制在 2KiB 级别。
const maxMalformedFeedbackArgumentBytes = 2048

// malformedCallEvidenceLine 渲染反馈里的紧凑证据行（分类/字节数/偏移/哈希/finish）。
func malformedCallEvidenceLine(call llmadapter.MalformedToolCall, finishReason string, truncated bool) string {
	class := strings.TrimSpace(call.ParseClass)
	if class == "" {
		class = "other"
	}
	parts := []string{
		"parse_class=" + class,
		fmt.Sprintf("arg_bytes=%d", call.ArgumentBytes),
	}
	if call.ParseOffset > 0 {
		parts = append(parts, fmt.Sprintf("offset=%d", call.ParseOffset))
	}
	if hash := strings.TrimSpace(call.ArgumentSHA256); hash != "" {
		parts = append(parts, "arg_sha256="+hash)
	}
	if reason := strings.TrimSpace(finishReason); reason != "" {
		parts = append(parts, "finish_reason="+reason)
	}
	if truncated {
		parts = append(parts, "truncated=true")
	}
	return strings.Join(parts, ", ")
}

// malformedArgumentPreview 渲染有界的坏参数展示（头部 + 尾部 + 出错偏移窗口）。
func malformedArgumentPreview(call llmadapter.MalformedToolCall) string {
	arguments := call.Arguments
	total := len(arguments)
	if total == 0 {
		return "arguments: (empty)"
	}
	if total <= maxMalformedFeedbackArgumentBytes {
		return fmt.Sprintf("arguments (%d bytes): %s", total, arguments)
	}
	half := maxMalformedFeedbackArgumentBytes / 2
	head := utf8SafePrefix(arguments, half)
	tail := utf8SafeSuffix(arguments, half)
	preview := fmt.Sprintf(
		"arguments (%d bytes total; first %d + last %d bytes): %s\n... (%d bytes omitted) ...\n%s",
		total, len(head), len(tail), head, total-len(head)-len(tail), tail)
	if window := malformedArgumentOffsetWindow(arguments, call.ParseOffset); window != "" {
		preview += "\n" + window
	}
	return preview
}

// malformedArgumentOffsetWindow 给出 parse_offset 附近的局部窗口（≤256 字节）。
func malformedArgumentOffsetWindow(arguments string, offset int64) string {
	if offset <= 0 || offset > int64(len(arguments)) {
		return ""
	}
	position := int(offset) - 1
	const window = 256
	start := position - window/2
	if start < 0 {
		start = 0
	}
	end := start + window
	if end > len(arguments) {
		end = len(arguments)
		start = end - window
		if start < 0 {
			start = 0
		}
	}
	return fmt.Sprintf("near byte %d: %s", offset, utf8SafeSlice(arguments, start, end))
}

func utf8SafePrefix(text string, size int) string {
	if len(text) <= size {
		return text
	}
	for size > 0 && !utf8.RuneStart(text[size]) {
		size--
	}
	return text[:size]
}

func utf8SafeSuffix(text string, size int) string {
	if len(text) <= size {
		return text
	}
	start := len(text) - size
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	return text[start:]
}

func utf8SafeSlice(text string, start, end int) string {
	if start < 0 {
		start = 0
	}
	if end > len(text) {
		end = len(text)
	}
	for start < end && !utf8.RuneStart(text[start]) {
		start++
	}
	for end > start && end < len(text) && !utf8.RuneStart(text[end]) {
		end--
	}
	if start >= end {
		return ""
	}
	return text[start:end]
}

// emitMalformedToolCallOutcome 把一次「参数非法、未执行」的降级调用投影成与正常工具
// 调用同形的 live 事件（tool.requested + tool.completed，error 非空即失败态）。
//
// 这些调用不会进入执行器，因此没有执行器发出的工具生命周期事件；若只把
// assistant tool_call + tool_result 写进历史，渲染层（只按事件建工具行）在实时
// transcript 里就看不到这条调用。回合末 durable 回执对账（tool_receipt_recorded）
// 只能命中「cell 缺失」的崩溃恢复重建分支，把工具行补在正文与 agent.turn.finished
// 之后。补齐事件后，实时渲染在发生的 step 就内联出这一行，回执到达时命中的是既有
// 终态 cell（幂等跳过），尾部不再多出一行。
func (loop *ReActLoop) emitMalformedToolCallOutcome(sessionID string, call types.ToolCall, step int, traceID, reason, content string, argumentEvidence map[string]interface{}) {
	if loop == nil || loop.agent == nil {
		return
	}
	requestedExtra := map[string]interface{}{
		"malformed_arguments": true,
		"not_executed":        true,
	}
	completedExtra := map[string]interface{}{
		"awaiting_model":      false,
		"malformed_arguments": true,
		"not_executed":        true,
	}
	if len(argumentEvidence) > 0 {
		requestedExtra["argument_evidence"] = argumentEvidence
		completedExtra["argument_evidence"] = argumentEvidence
	}
	loop.emitRuntimeEvent("tool.requested", sessionID, call.Name, toolRequestedEventPayload(call, step, traceID, requestedExtra))
	loop.emitRuntimeEvent("tool.completed", sessionID, call.Name, toolCompletedEventPayload(
		toolExecutionResult{Call: call, Output: content, Error: reason},
		step, traceID, completedExtra,
	))
}

// maxReasoningOnlyRecoveries 控制「只输出思维链」的反馈回注次数上限。与
// maxMalformedToolCallRecoveries 同构：连续退化达到上限即放弃、交回原有错误
// 路径，避免把"改写 prompt 重试"变成新的死循环烧 token。
const maxReasoningOnlyRecoveries = 2

// tryRecoverReasoningOnlyReply 处理 reasoning-only 退化：模型返回了非空思维链，
// 但正文为空、工具调用为 0，用户看不到任何实质输出。
//
// 这类失败不能靠"同 prompt 重采样"恢复——线上事故里 provider 内层连续重采样只会
// 复现同一个退化样本，最终以 degenerate 熔断直接报错。真正的杠杆是改变 prompt，
// 因此这里按 finish_reason 分流注入一条反馈消息后重新请求：
//   - stop 型：模型自认为已经答完，明确告知"思维链没有展示给用户"，要求直接给出
//     最终答复或完整的工具调用；
//   - length 型：输出预算被思维链吃满（provider 内层仍会扩容 8k→16k→32k→64k），
//     要求直接给结论、不要复述推理过程。
//
// 返回 true 表示已注入反馈并应继续循环。与 malformed 恢复保持一致：两侧 builder
// 同步注入、持久化历史、发运行时事件，且计数在成功产出实质输出后清零。
func (loop *ReActLoop) tryRecoverReasoningOnlyReply(traceID, sessionID string, step int, builder, promptBuilder *MessageBuilder, options loopRunOptions, err error) bool {
	if loop == nil || builder == nil || promptBuilder == nil {
		return false
	}
	if !llm.IsReasoningOnlyReplyError(err) {
		return false
	}
	finishReason := llm.ReasoningOnlyReplyFinishReason(err)
	// P0-3 item 3：与 provider 层共享同一份 per-run 退化恢复配额。
	if budget := loop.recoveryBudget(); budget != nil && !budget.Allow() {
		loop.emitRuntimeEvent("llm.reasoning_only.guardrail_hit", sessionID, "", map[string]interface{}{
			"trace_id":             traceID,
			"step":                 step,
			"finish_reason":        finishReason,
			"reason":               "shared_recovery_budget_exhausted",
			"recovery_budget_used": budget.Used(),
			"recovery_budget_max":  budget.Max(),
			"max_recoveries":       maxReasoningOnlyRecoveries,
		})
		return false
	}
	if loop.reasoningOnlyRecoveries >= maxReasoningOnlyRecoveries {
		loop.emitRuntimeEvent("llm.reasoning_only.guardrail_hit", sessionID, "", map[string]interface{}{
			"trace_id":       traceID,
			"step":           step,
			"finish_reason":  finishReason,
			"recoveries":     loop.reasoningOnlyRecoveries,
			"max_recoveries": maxReasoningOnlyRecoveries,
		})
		return false
	}

	loop.reasoningOnlyRecoveries++
	message := reasoningOnlyRecoveryMessage(finishReason)
	builder.Add(*types.NewUserMessage(message))
	promptBuilder.Add(*types.NewUserMessage(message))
	if persistErr := persistBuilderHistory(builder, options.PersistHistory); persistErr != nil {
		return false
	}
	loop.emitRuntimeEvent("llm.reasoning_only.recovered", sessionID, "", map[string]interface{}{
		"trace_id":       traceID,
		"step":           step,
		"finish_reason":  finishReason,
		"recoveries":     loop.reasoningOnlyRecoveries,
		"max_recoveries": maxReasoningOnlyRecoveries,
	})
	return true
}

// reasoningOnlyRecoveryMessage 生成 reasoning-only 的反馈回注文本：同时说明
// "思维链没有展示给用户"与"请给出正文或完整工具调用"，避免模型再次只输出思维链。
func reasoningOnlyRecoveryMessage(finishReason string) string {
	if llm.IsMaxOutputTokensStop(finishReason) {
		return "上一轮只输出了思维链：输出预算被思维链耗尽，正文为空且没有工具调用，用户看不到任何内容（思维链不会展示给用户）。请直接给出最终答复，不要复述推理过程；如果需要调用工具，请给出完整、参数合法的工具调用。"
	}
	return "上一轮只输出了思维链就结束了：正文为空且没有工具调用，用户看不到任何内容（思维链不会展示给用户）。请现在直接给出最终答复；如果需要调用工具，请给出完整、参数合法的工具调用。"
}

// resetMalformedToolCallRecoveriesOnSuccess 把「参数非法」降级计数收敛为连续
// 失败语义：一次成功的工具执行证明模型已能按 schema 产出合法参数，此前的降级
// 次数不应再计入护栏，否则跨步骤的偶发合法输出会被历史累计提前耗尽恢复预算。
// 只有真正执行成功（无拒绝、无执行错误）的调用才会清零。
func (loop *ReActLoop) resetMalformedToolCallRecoveriesOnSuccess(toolCalls []types.ToolCall, results []toolExecutionResult) {
	if loop == nil || len(loop.malformedToolCallRecoveries) == 0 {
		return
	}
	for i := range toolCalls {
		// Call.Name 为空说明该槽位未被本次批次写入（零值），不能当作成功。
		if i >= len(results) || results[i].Call.Name == "" || results[i].Error != "" {
			continue
		}
		name := strings.TrimSpace(toolCalls[i].Name)
		if name == "" {
			continue
		}
		delete(loop.malformedToolCallRecoveries, name)
	}
}

// resetReadOnlyDenyStreakOnSuccess 收敛只读拒绝熔断为连续失败语义：一次真正
// 执行成功（无拒绝、无执行错误）证明模型已理解边界，此前的连续拒绝不再计入
// M6 熔断；否则只读子代理在 long 目标里先成功过 1 次就会被历史拒绝数提前
// 硬停。与 malformedToolCallRecoveries 的收敛规则保持一致。
func (loop *ReActLoop) resetReadOnlyDenyStreakOnSuccess(toolCalls []types.ToolCall, results []toolExecutionResult) {
	if loop == nil || loop.readOnlyDenyStreak == 0 {
		return
	}
	for i := range toolCalls {
		if i >= len(results) || results[i].Call.Name == "" || results[i].Error != "" {
			continue
		}
		loop.readOnlyDenyStreak = 0
		return
	}
}

// resetSurfaceMismatchStreakOnSuccess is the surface-mismatch counterpart of
// resetReadOnlyDenyStreakOnSuccess: any successful tool call proves the model
// has found a usable tool, so the consecutive-mismatch streak starts over.
func (loop *ReActLoop) resetSurfaceMismatchStreakOnSuccess(toolCalls []types.ToolCall, results []toolExecutionResult) {
	if loop == nil || loop.surfaceMismatchStreak == 0 {
		return
	}
	for i := range toolCalls {
		if i >= len(results) || results[i].Call.Name == "" || results[i].Error != "" {
			continue
		}
		loop.surfaceMismatchStreak = 0
		return
	}
}

// emitRuntimeEvent stamps every event emitted by this ReAct run with the
// durable actor turn identity. Trace IDs identify individual model/tool work;
// they are not sufficient to reject delayed events after the next turn starts.
func (loop *ReActLoop) emitRuntimeEvent(eventType, sessionID, toolName string, payload map[string]interface{}) {
	if loop == nil || loop.agent == nil {
		return
	}
	if payload == nil {
		payload = make(map[string]interface{})
	}
	if turnID := strings.TrimSpace(loop.turnID); turnID != "" {
		payload["turn_id"] = turnID
	}
	loop.agent.emitRuntimeEvent(eventType, sessionID, toolName, payload)
}

func stepExceedsLimit(maxSteps int, step int) bool {
	maxSteps = NormalizeMaxSteps(maxSteps)
	return maxSteps > 0 && step > maxSteps
}

func hasRemainingStepBudget(maxSteps int, step int) bool {
	maxSteps = NormalizeMaxSteps(maxSteps)
	return maxSteps == 0 || step < maxSteps
}

func stepLimitReachedMessage(maxSteps int) string {
	maxSteps = NormalizeMaxSteps(maxSteps)
	if maxSteps <= 0 {
		return "当前运行未配置步数上限。"
	}
	return fmt.Sprintf("已达到 maxSteps=%d 的执行上限，当前轮次已停止。未配置、0 或负数表示不限制。", maxSteps)
}

func toolCallLimitReachedMessage(maxCalls int) string {
	if maxCalls <= 0 {
		return "当前运行未配置工具调用上限。"
	}
	return fmt.Sprintf("已达到 maxToolCalls=%d 的工具调用上限，当前运行已停止并保留已有结果。", maxCalls)
}

func explorationLimitReachedMessage(maxSteps int) string {
	return fmt.Sprintf("连续只读探索达到 %d 轮且没有形成新的行动信号，当前运行已停止并保留已有证据。", maxSteps)
}

func repeatedToolLimitReachedMessage(maxCalls int) string {
	return fmt.Sprintf("同一语义工具调用连续重复达到 %d 次，当前运行已停止以避免无效循环。", maxCalls)
}

// think 思考阶段：让 LLM 决定下一步行动
func (loop *ReActLoop) think(ctx context.Context, traceID, sessionID string, step int, goal string, history []types.Message, observations []types.Observation, toolWhitelist []string, remainingBudget, promptCacheEpoch int) (thought string, action *AgentAction, usage *types.TokenUsage, err error) {
	action = &AgentAction{}
	managedHistory := history
	promptPrefixRewritten := false
	contextMemoryIDs := []string{}
	contextCoreIDs := []string{}
	var projectMemoryStore *memorystore.Store
	countTokens := func(messages []types.Message) int {
		if loop == nil || loop.llmRuntime == nil {
			return 0
		}
		return loop.llmRuntime.CountMessagesTokens(messages)
	}
	manager := loop.agent.GetContextManager()
	if manager != nil {
		if store, ok := manager.ProjectMemory.(*memorystore.Store); ok {
			projectMemoryStore = store
		}
		taskID := sessionID
		teamID := ""
		var profileContext map[string]interface{}
		if loop.agent != nil && loop.agent.config != nil && loop.agent.config.Options != nil {
			if value := optionString(loop.agent.config.Options, "task_id"); value != "" {
				taskID = value
			}
			teamID = optionString(loop.agent.config.Options, "team_id")
			profileContext = optionMap(loop.agent.config.Options, "profile_context")
		}
		contextBudget := resolveContextBuildPromptBudget(loop.llmRuntime, loop.agent, loop.config)
		built := manager.Build(ctx, contextmgr.BuildInput{
			TraceID:                  traceID,
			TurnID:                   TurnIDFromContext(ctx),
			WorkspaceID:              optionString(loop.agent.config.Options, "workspace_id"),
			SessionID:                sessionID,
			GoalID:                   toolctx.GoalID(ctx),
			TaskID:                   taskID,
			TeamID:                   teamID,
			Profile:                  profileContext,
			Goal:                     goal,
			History:                  history,
			Memory:                   loop.agent.GetMemory(),
			Observations:             observations,
			CountTokens:              countTokens,
			ActiveGoalGuidance:       optionString(loop.agent.config.Options, "active_goal_guidance"),
			PromptBudget:             contextBudget.PromptBudget,
			PromptBudgetSource:       contextBudget.BudgetSource,
			PromptBudgetSourceDetail: contextBudget.BudgetSourceDetail,
			// Allow Build-time keepRecent/trim/summary only under prompt pressure.
			// contextmgr.Build budget-gates hot keepRecent so long history is
			// preserved while estimated tokens remain under the prompt budget.
			// Preflight / session auto-compact remain the primary overflow paths.
			EnablePromptCompaction: true,
			// W6：写场景的复用按 ≥0.90 + 强制验证读取（只读策略恒为读语义）。
			KnowledgeWrite: loop.knowledgeWriteIntent(goal),
		})
		managedHistory = built.Messages
		contextMemoryIDs = memoryIDsFromContextMetadata(built.Metadata)
		contextCoreIDs = coreIDsFromContextMetadata(built.Metadata)
		loop.recordContextMemoryIDs(contextMemoryIDs, contextCoreIDs)
		promptPrefixRewritten = promptHistoryPrefixChanged(history, managedHistory)
		action.Metadata = map[string]interface{}{
			"context": built.Metadata,
		}
	}
	var availableTools []types.ToolDefinition
	var surfaceFilteredTools []string
	if loop.config.EnableToolCalls {
		// Freeze the tool surface once for the active turn. Re-compacting on later
		// steps would rewrite the tools prefix mid-session and break provider
		// prompt caching / tool-call continuity. Use the fixed turn prompt budget
		// (not step remainingBudget / first-step message size) so the frozen
		// surface remains budget-safe as active-turn history grows.
		var toolsFrozen bool
		availableTools, toolsFrozen, surfaceFilteredTools, err = loop.resolveAvailableTools(ctx, goal, toolWhitelist)
		if err != nil {
			return "", nil, nil, err
		}
		if !toolsFrozen {
			toolTokensBefore := estimateToolDefinitionTokens(loop.llmRuntime, availableTools)
			availableTools = loop.freezeToolSurfaceForTurn(availableTools)
			toolTokensAfter := estimateToolDefinitionTokens(loop.llmRuntime, availableTools)
			if snapshot, ok := TurnToolSurfaceSnapshotFromContext(ctx); ok && snapshot != nil {
				if saveErr := snapshot.SaveTurnToolSurface(ctx, availableTools); saveErr != nil {
					return "", nil, nil, saveErr
				}
			}
			toolFingerprint := ToolDefinitionsFingerprint(availableTools)
			if toolTokensAfter > 0 && toolTokensAfter < toolTokensBefore {
				loop.emitRuntimeEvent("context.tool_schema.compacted", sessionID, "", map[string]interface{}{
					"trace_id":                 traceID,
					"step":                     step,
					"tool_count":               len(availableTools),
					"tool_schema_before":       toolTokensBefore,
					"tool_schema_after":        toolTokensAfter,
					"tool_surface_fingerprint": toolFingerprint,
					"reason":                   "turn_freeze",
				})
			} else if toolFingerprint != "" {
				loop.emitRuntimeEvent("context.tool_schema.frozen", sessionID, "", map[string]interface{}{
					"trace_id":                 traceID,
					"step":                     step,
					"tool_count":               len(availableTools),
					"tool_schema_tokens":       toolTokensAfter,
					"tool_surface_fingerprint": toolFingerprint,
					"reason":                   "turn_freeze",
				})
			}
		}
		// 回合级工具 pin（如 /skill 注入的 skill 函数与声明的程序）在稳定工具面
		// 冻结/落盘之后叠加：既不写回会话级快照，又能进入本回合的请求与 preflight。
		availableTools = overlayTurnPinnedTools(availableTools, turnPinnedToolsFromContext(ctx))
		// §5.4：难度上报工具在稳定工具面冻结之后叠加。它是 meta 工具，必须与真实
		// 工具并存（R3），因此不参与白名单裁剪；schema 由排序后的档位生成，turn 内
		// 逐字节稳定（INV-2）。
		if def, ok := loop.mainAgentRoutingToolDefinition(); ok {
			availableTools = append(availableTools, def)
		}
		// 结构化回执契约（P1-2'）：report_schema 请求时叠加 submit_report 工具。
		// 与难度上报同层——冻结后追加、不参与白名单裁剪（loop 合成工具），
		// schema 来自本 run 的契约，run 内逐字节稳定。
		if loop.reportSchema != nil {
			availableTools = append(availableTools, submitReportToolDefinition(loop.reportSchema))
		}
	}
	var preflightMetadata map[string]interface{}
	managedHistory, preflightMetadata, err = loop.enforcePromptPreflightWithTools(traceID, sessionID, step, managedHistory, availableTools, remainingBudget, promptCacheEpoch)
	if err != nil {
		if boolValue(preflightMetadata["prompt_cache_epoch_break"]) {
			if action.Metadata == nil {
				action.Metadata = map[string]interface{}{}
			}
			action.Metadata["prompt_cache_epoch"] = promptCacheEpoch + 1
		}
		// Preserve the action metadata on prompt-preflight failures so the outer
		// loop can carry the cache epoch across its recovery/compaction retry.
		return "", action, nil, err
	}
	if boolValue(preflightMetadata["prompt_cache_epoch_break"]) || promptHistoryPrefixChanged(history, managedHistory) {
		promptPrefixRewritten = true
	}
	action.promptHistory = reusablePromptHistory(history, managedHistory)
	action.toolSchemaTokens = estimateToolDefinitionTokens(loop.llmRuntime, availableTools)
	// The fingerprint of the exact tool surface sent with this request (frozen
	// surface + turn-pinned/routing overlays). The mid-turn context projection
	// reuses it so the anchor identity compares like with like; the raw frozen
	// snapshot does not contain the overlays.
	action.toolFingerprint = ToolDefinitionsFingerprint(availableTools)
	requestCacheEpoch := promptCacheEpoch
	if promptPrefixRewritten {
		requestCacheEpoch++
	}
	requestCacheKey := promptCacheKeyForEpoch(sessionID, requestCacheEpoch)
	if action.Metadata == nil {
		action.Metadata = map[string]interface{}{}
	}
	action.Metadata["prompt_cache_epoch"] = requestCacheEpoch
	action.Metadata["prompt_cache_key"] = requestCacheKey

	requestProvider := loop.requestProvider()
	requestModel := loop.requestModel()
	logicalTurnID := traceID
	llmRequestID := "llm_req_" + uuid.NewString()
	turnID := TurnIDFromContext(ctx)

	// 构建请求
	req := &llm.LLMRequest{
		Provider:        requestProvider,
		Model:           requestModel,
		Messages:        managedHistory,
		Tools:           availableTools,
		MaxTokens:       resolveLoopMaxTokens(loop.agent.config.DefaultMaxTokens, remainingBudget),
		Temperature:     loop.config.Temperature,
		ReasoningEffort: loop.config.ReasoningEffort,
		Thinking:        types.CloneThinkingConfig(loop.config.Thinking),
		Metadata: map[string]interface{}{
			"trace_id":        traceID,
			"logical_turn_id": logicalTurnID,
			"llm_request_id":  llmRequestID,
			"session_id":      sessionID,
		},
	}
	if len(surfaceFilteredTools) > 0 {
		// Names the execution policy removed from the catalog. The provider only
		// receives the filtered surface, so this preserves the auditable record of
		// what was withheld (and feeds effective_tool_surface.blocked below).
		req.Metadata["surface_filtered_tools"] = append([]string(nil), surfaceFilteredTools...)
	}
	// 账本（§12.4）：simple-goal 投影命中时把投影事实随请求 metadata 暴露——
	// llm.request.started / http 捕获自动携带，观测面可解释"这次请求为什么只有
	// 两三个工具"。与 surface_filtered_tools 同一套审计口径。
	if projected, ok := loop.lastToolSurfaceProjection.Load().(string); ok && projected != "" {
		req.Metadata["tool_surface_projected"] = projected
	}
	// 来源账本汇总（§15.4 修订）：按目录名册给每个工具打 surface_source，落
	// 请求级 metadata（不写进定义，避免推高 token 估算——见 computeAvailableTools
	// 尾注）。与 toolsurface.Build 同一分类实现点。
	// 同时序列化一份 flat 串（k=v 空格分隔）——http debug 的 metadata 克隆对嵌套
	// map 的类型保真在最外层日志读取处不稳，string 与已验证的 projected 同型。
	if sources := toolsurface.SummarizeSources(availableTools, loop.toolSurfaceLedger()); len(sources) > 0 {
		req.Metadata["tool_surface_sources"] = sources
		flat := make([]string, 0, len(sources))
		for name, label := range sources {
			flat = append(flat, name+"="+label)
		}
		sort.Strings(flat)
		req.Metadata["tool_surface_sources_flat"] = strings.Join(flat, " ")
	}
	if loop.agent != nil && loop.agent.config != nil {
		if route := optionMap(loop.agent.config.Options, "route"); len(route) > 0 {
			req.Metadata["route"] = cloneInterfaceMap(route)
		}
		if loop.disableToolsRequested() {
			// Execution can be disabled without changing the frozen definitions
			// that form the provider prompt-cache prefix.
			req.Metadata[llm.MetadataKeyDisableTools] = true
			req.Metadata["tool_choice"] = "none"
		}
		if boolValue(optionValue(loop.agent.config.Options, llm.MetadataKeyDisableRetries)) {
			req.Metadata[llm.MetadataKeyDisableRetries] = true
		}
	}
	addRemainingBudgetMetadata(req.Metadata, remainingBudget)
	loop.applyRememberedProviderRequestDowngrades(req)
	if loop.config.EnableParallelTools && loop.config.MaxParallelToolCalls > 1 && len(availableTools) > 1 && !loop.parallelToolCallsUnsupported.Load() {
		req.Metadata[llm.MetadataKeyParallelToolCalls] = true
		req.Metadata["max_parallel_tool_calls"] = loop.config.MaxParallelToolCalls
	}
	if len(preflightMetadata) > 0 {
		req.Metadata["context_preflight"] = cloneInterfaceMap(preflightMetadata)
	}
	if sessionID != "" {
		req.Metadata["prompt_cache_key"] = requestCacheKey
		req.Metadata["prompt_cache_epoch"] = requestCacheEpoch
	}
	promptLayoutSummary := ""
	promptLayoutLength := 0
	totalMessageChars := 0
	instructionTokens := 0
	totalMessageTokens := 0
	var promptLayoutLayers []string
	var promptLayoutSources []string
	if layout := runtimeprompt.RenderInstructionMessagesLayout(managedHistory); layout != "" {
		req.Metadata["prompt_layout"] = layout
	}
	var tokenCountFunc func(string) int
	if provider, pErr := loop.llmRuntime.GetProvider(req.Provider); pErr == nil && provider != nil {
		tokenCountFunc = provider.CountTokens
	}
	layoutInfo := summarizePromptLayoutForEvent(managedHistory, tokenCountFunc)
	if layoutInfo.Summary != "" {
		promptLayoutSummary = layoutInfo.Summary
		promptLayoutLength = layoutInfo.InstructionChars
		totalMessageChars = layoutInfo.TotalChars
		instructionTokens = layoutInfo.InstructionTokens
		totalMessageTokens = layoutInfo.TotalTokens
		promptLayoutLayers = append([]string(nil), layoutInfo.Layers...)
		promptLayoutSources = append([]string(nil), layoutInfo.Sources...)
	}
	if outputDir := generatedImageOutputDirForAgentSession(loop.agent, sessionID); outputDir != "" {
		req.Metadata[llm.MetadataKeyGeneratedImageOutputDir] = outputDir
	}
	if loop.agent != nil && loop.agent.config != nil && boolValue(optionValue(loop.agent.config.Options, "stream")) {
		req.Stream = true
	}
	if !req.Stream && loop.llmRuntime != nil {
		_, _, capability, ok := llm.ResolveRuntimeModelCapability(loop.llmRuntime, req.Provider, req.Model)
		if ok && capability.NativeTools.ImageGeneration {
			hasText := false
			hasImage := false
			for _, modality := range capability.InputModalities {
				switch strings.ToLower(strings.TrimSpace(modality)) {
				case "text":
					hasText = true
				case "image":
					hasImage = true
				}
			}
			// Codex 图片生成只在流式响应里稳定暴露 image_generation_call。
			if hasText && hasImage {
				req.Stream = true
			}
		}
	}
	// Every model response owns a stream identity, including non-streaming
	// calls. This lets the terminal bridge correlate the authoritative final
	// snapshot with the exact response that produced it.
	streamID := "stream_" + uuid.NewString()
	req.Metadata["stream_id"] = streamID
	callCtx := ctx
	streamedReasoning := false
	var streamedReasoningText strings.Builder
	var assistantSequence atomic.Uint64
	var reasoningSequence atomic.Uint64
	// 首字时间（TTFT）采集：每次尝试（含降级/预算升级重试）重置起点，首个
	// 流式增量（文本/思考/图片进度）到达时记一次。非流式请求观测不到首字，
	// 保持缺省（前端显示"未采集"，而不是把总耗时冒充首字）。
	var attemptStartedNano atomic.Int64
	var firstTokenNano atomic.Int64
	markFirstToken := func() {
		if attemptStartedNano.Load() == 0 {
			return
		}
		firstTokenNano.CompareAndSwap(0, time.Now().UnixNano())
	}
	firstTokenMs := func() int64 {
		started, first := attemptStartedNano.Load(), firstTokenNano.Load()
		if started == 0 || first == 0 || first < started {
			return 0
		}
		return (first - started) / int64(time.Millisecond)
	}
	reportSink := func(chunk llm.StreamChunk, sequence uint64) {
		if loop.config == nil || loop.config.StreamSink == nil {
			return
		}
		// Carry the same identity used by the durable runtime event into the
		// request SSE path.  The workspace can therefore atomically claim a
		// delta whichever channel observes it first.
		chunk.StreamID = streamID
		chunk.Sequence = sequence
		chunk.TurnID = turnID
		chunk.Step = step
		loop.config.StreamSink(chunk)
	}
	if req.Stream {
		callCtx = llm.WithStreamReporter(ctx, func(chunk llm.StreamChunk) {
			switch chunk.Type {
			case llm.EventTypeText:
				if chunk.Content == "" {
					return
				}
				markFirstToken()
				sequence := assistantSequence.Add(1)
				payload := map[string]interface{}{
					"trace_id":        traceID,
					"logical_turn_id": logicalTurnID,
					"llm_request_id":  llmRequestID,
					"stream_id":       streamID,
					"sequence":        sequence,
					"mode":            "append",
					"step":            step,
					"content":         chunk.Content,
					"delta":           chunk.Content,
					"text":            chunk.Content,
				}
				if turnID != "" {
					payload["turn_id"] = turnID
				}
				loop.emitRuntimeEvent("assistant_delta", sessionID, "", payload)
				reportSink(chunk, sequence)
			case llm.EventTypeReasoning:
				if chunk.Content == "" {
					return
				}
				markFirstToken()
				streamedReasoning = true
				streamedReasoningText.WriteString(chunk.Content)
				sequence := reasoningSequence.Add(1)
				reasoning := &types.ReasoningBlock{
					Provider:   req.Provider,
					Summary:    chunk.Content,
					Format:     "stream_delta",
					Streamable: true,
					Visibility: types.ReasoningVisibilitySummary,
				}
				payload := map[string]interface{}{
					"trace_id":        traceID,
					"logical_turn_id": logicalTurnID,
					"llm_request_id":  llmRequestID,
					"stream_id":       streamID,
					"sequence":        sequence,
					"mode":            "append",
					"step":            step,
					"text":            chunk.Content,
					"content":         chunk.Content,
					"delta":           chunk.Content,
					"reasoning":       reasoning.ToMap(),
				}
				if turnID != "" {
					payload["turn_id"] = turnID
				}
				loop.emitRuntimeEvent("assistant.reasoning", sessionID, "", payload)
				reportSink(chunk, sequence)
			case llm.EventTypeImage:
				if len(chunk.Metadata) == 0 {
					return
				}
				markFirstToken()
				sequence := assistantSequence.Add(1)
				imagePayload := map[string]interface{}{
					"trace_id":  traceID,
					"stream_id": streamID,
					"sequence":  sequence,
					"step":      step,
					"image":     chunk.Metadata,
				}
				if turnID != "" {
					imagePayload["turn_id"] = turnID
				}
				loop.emitRuntimeEvent("assistant.image_progress", sessionID, "", imagePayload)
				reportSink(chunk, sequence)
			case llm.EventTypeToolCall, llm.EventTypeToolStart, llm.EventTypeToolEnd:
				// 工具调用也是模型的首个输出：纯 tool-call 轮次（首个输出就是
				// 函数调用参数，没有文本/思考/图片增量）若不在此打点，整轮首字
				// 时间都观测不到，前端只能显示"未采集"。
				markFirstToken()
			}
		})
	}
	// PR-4 §6.4 第 5 条：run 级熔断器（run() 经 ctx 注入）。上报器与下面的
	// 请求前退避共用同一实例，因此"计数"和"抑制"看到的是同一份连续失败历史。
	cacheBreaker := promptCacheBreakerFromContext(ctx)
	callCtx = llm.WithRetryEventReporter(callCtx, loop.runtimeRetryEventReporter(traceID, sessionID, turnID, step, req, cacheBreaker))
	// P0-3：本 run 的退化恢复配额与「被丢弃尝试」用量账本挂到 ctx 上，provider /
	// gateway 重试循环读取同一份实例；失败尝试的 provider 上报用量在这里累积，
	// 由本函数与 run() 计入步骤用量、run 用量与预算。
	discardedUsage := llm.NewAttemptUsageTracker()
	callCtx = llm.WithAttemptUsageTracker(callCtx, discardedUsage)
	callCtx = llm.WithDegenerateRecoveryBudget(callCtx, loop.recoveryBudget())

	// 调用 LLM
	requestPayload := map[string]interface{}{
		"trace_id":           traceID,
		"logical_turn_id":    logicalTurnID,
		"llm_request_id":     llmRequestID,
		"step":               step,
		"model":              req.Model,
		"provider":           req.Provider,
		"message_count":      len(req.Messages),
		"tool_count":         len(req.Tools),
		"prompt_cache_epoch": requestCacheEpoch,
		"prompt_cache_key":   requestCacheKey,
	}
	// reasoning effort 观测：requested 是 loop 配置值，reasoning_effort 是
	// 实际构造进 LLMRequest 的值（remembered downgrade 后可能为空）。两者随
	// started 载荷进入 cacheanalytics / usageanalytics，缓存页据实际值展示；
	// 分开记录可区分"未配置"与"配置了但未发送"。
	if requested := strings.TrimSpace(loop.config.ReasoningEffort); requested != "" {
		requestPayload["requested_reasoning_effort"] = requested
	}
	if effective := strings.TrimSpace(req.ReasoningEffort); effective != "" {
		requestPayload["reasoning_effort"] = effective
	}
	// 父链归属（子代理运行由调度器经 loopRunOptions 注入）：随 llm.request.*
	// 载荷落库，父会话统计据此把子代理请求归集到 root 会话。
	if lineage := loop.runLineage; lineage.ParentSessionID != "" {
		requestPayload["parent_session_id"] = lineage.ParentSessionID
		if lineage.RootSessionID != "" {
			requestPayload["root_session_id"] = lineage.RootSessionID
		}
		if lineage.SubagentID != "" {
			requestPayload["subagent_id"] = lineage.SubagentID
		}
	}
	// §6.5：子代理运行的上下文模式显式化（fresh/fork；主 Agent 不携带该键）。
	if mode := loop.runContextMode; mode != "" {
		req.Metadata[contextModeKey] = mode
		requestPayload[contextModeKey] = mode
	}
	// §8.4（窄读法）：续接持久化会话的运行携带 cache_lineage_mode=resume；
	// fresh/fork 的 spawn 语义仍由 context_mode 承载（两字段互补）。
	if mode := loop.runCacheLineageMode; mode != "" {
		req.Metadata[cacheLineageModeKey] = mode
		requestPayload[cacheLineageModeKey] = mode
	}
	// §6.4：父会话 prompt-cache key（有值时携带），供父/子 key 对账。
	if key := loop.runParentPromptCacheKey; key != "" {
		req.Metadata["parent_prompt_cache_key"] = key
		requestPayload["parent_prompt_cache_key"] = key
	}
	// §8.2：调度 attempt 序号（>0 时携带），llm.request.* 载荷据此按 attempt 对账。
	if loop.runTaskAttempt > 0 {
		req.Metadata["task_attempt"] = loop.runTaskAttempt
		requestPayload["task_attempt"] = loop.runTaskAttempt
	}
	addRemainingBudgetMetadata(requestPayload, remainingBudget)
	if streamID := strings.TrimSpace(stringValue(req.Metadata["stream_id"])); streamID != "" {
		requestPayload["stream_id"] = streamID
	}
	if parallel, _ := req.Metadata[llm.MetadataKeyParallelToolCalls].(bool); parallel {
		requestPayload[llm.MetadataKeyParallelToolCalls] = true
		requestPayload["max_parallel_tool_calls"] = loop.config.MaxParallelToolCalls
	}
	if len(preflightMetadata) > 0 {
		requestPayload["context_preflight"] = cloneInterfaceMap(preflightMetadata)
	}
	if totalMessageTokens > 0 {
		requestPayload["context_prompt_tokens"] = totalMessageTokens
	}
	if budgetValue, ok := preflightMetadata["prompt_budget"]; ok {
		if value := intValue(budgetValue); value > 0 {
			requestPayload["prompt_budget"] = value
		}
	}
	if sourceValue, ok := preflightMetadata["budget_source"]; ok {
		if value := strings.TrimSpace(stringValue(sourceValue)); value != "" {
			requestPayload["budget_source"] = value
		}
	}
	if sourceDetailValue, ok := preflightMetadata["budget_source_detail"]; ok {
		if value := strings.TrimSpace(stringValue(sourceDetailValue)); value != "" {
			requestPayload["budget_source_detail"] = value
		}
	}
	if candidates, ok := preflightMetadata["budget_candidates"].(map[string]interface{}); ok && len(candidates) > 0 {
		requestPayload["budget_candidates"] = cloneInterfaceMap(candidates)
	}
	if windowValue, ok := preflightMetadata["model_capability_max_context_tokens"]; ok {
		if value := intValue(windowValue); value > 0 {
			requestPayload["context_window_tokens"] = value
		}
	} else if windowValue, ok := preflightMetadata["provider_context_limit"]; ok {
		if value := intValue(windowValue); value > 0 {
			requestPayload["context_window_tokens"] = value
		}
	}
	copyContextProjectionFields(requestPayload, preflightMetadata)
	if promptLayoutSummary != "" {
		requestPayload["prompt_layout_summary"] = promptLayoutSummary
	}
	if promptLayoutLength > 0 {
		requestPayload["prompt_layout_length"] = promptLayoutLength
	}
	if totalMessageChars > 0 {
		requestPayload["total_message_chars"] = totalMessageChars
	}
	if instructionTokens > 0 {
		requestPayload["instruction_tokens"] = instructionTokens
	}
	if totalMessageTokens > 0 {
		requestPayload["total_tokens"] = totalMessageTokens
	}
	if len(promptLayoutLayers) > 0 {
		requestPayload["prompt_layers"] = promptLayoutLayers
	}
	if len(promptLayoutSources) > 0 {
		requestPayload["prompt_sources"] = promptLayoutSources
	}
	if surface := summarizeToolSurface(req.Tools); len(surface) > 0 {
		req.Metadata["executor_path"] = "actor"
		requestPayload["executor_path"] = "actor"
		if fingerprint := ToolDefinitionsFingerprint(req.Tools); fingerprint != "" {
			surface["fingerprint"] = fingerprint
			req.Metadata["tool_surface_fingerprint"] = fingerprint
			requestPayload["tool_surface_fingerprint"] = fingerprint
		}
		req.Metadata["tool_surface"] = surface
		requestPayload["tool_surface"] = surface
	}
	if effectiveSurface := loop.summarizeEffectiveToolSurface(req.Tools, metadataStringSlice(req.Metadata, "surface_filtered_tools")); len(effectiveSurface) > 0 {
		req.Metadata["effective_tool_surface"] = cloneInterfaceMap(effectiveSurface)
		requestPayload["effective_tool_surface"] = effectiveSurface
	}
	if availability := summarizeToolAvailability(req.Tools); len(availability) > 0 {
		req.Metadata["tool_availability"] = cloneInterfaceMap(availability)
		requestPayload["tool_availability"] = availability
	}
	if fingerprint := promptMessageFingerprint(req.Messages); fingerprint != "" {
		req.Metadata["prompt_fingerprint"] = fingerprint
		requestPayload["prompt_fingerprint"] = fingerprint
		if action.Metadata == nil {
			action.Metadata = map[string]interface{}{}
		}
		action.Metadata["prompt_fingerprint"] = fingerprint
	}
	// Fork 前缀审计（P2-1' G3）：fork 子级的首个组装请求上记录一次
	// 「继承快照是否仍在最终前缀中」；字段随 llm.request.started 载荷进入
	// cache analytics（cache_requests.record_json）与事件回放，供共享率
	// 聚合（fork 前缀保持率 / 提供方缓存读取命中占比）。
	if loop.forkAudit != nil && !loop.forkAuditDone {
		loop.forkAuditDone = true
		stats := evaluateForkPrefixPreservation(
			loop.forkAudit.Snapshot, managedHistory, forkSnapshotRuntimeTokens(loop.llmRuntime))
		for key, value := range stats.metadata() {
			req.Metadata[key] = value
			requestPayload[key] = value
		}
	}
	// 同一 prompt_fingerprint 连续失败触发熔断后，窗口内第一次重发要先退避
	// （指数、有上限）。只对同指纹生效、每窗口至多一次，因此不会与 llm 包的
	// 有界重试叠成双倍等待；退避可被 ctx 取消，不做伪等待。
	if fingerprint := promptFingerprintFromRequest(req); fingerprint != "" {
		if delay, ok := cacheBreaker.PendingBackoff(fingerprint, time.Now()); ok {
			loop.emitRuntimeEvent("llm.prompt_cache.backoff_applied", sessionID, "", map[string]interface{}{
				"trace_id":           traceID,
				"logical_turn_id":    logicalTurnID,
				"llm_request_id":     llmRequestID,
				"step":               step,
				"prompt_fingerprint": fingerprint,
				"backoff_ms":         delay.Milliseconds(),
			})
			if waitErr := waitPromptCacheBackoff(callCtx, delay); waitErr != nil {
				return "", nil, nil, waitErr
			}
		}
	}
	loop.emitRuntimeEvent("llm.request.started", sessionID, "", requestPayload)
	// 每次真正发起调用前重置首字计时起点：降级/预算升级重试是新的尝试，
	// 上一轮的增量不应计入本轮 TTFT。
	beginAttempt := func() {
		attemptStartedNano.Store(time.Now().UnixNano())
		firstTokenNano.Store(0)
	}
	callModel := func() (*llm.LLMResponse, error) {
		beginAttempt()
		return loop.llmRuntime.Call(callCtx, req)
	}
	response, err := callModel()
	for err != nil {
		parameter := loop.downgradeUnsupportedProviderRequest(req, err)
		if parameter == "" {
			break
		}
		eventType := "llm.request_parameter.downgraded"
		if parameter == llm.MetadataKeyParallelToolCalls {
			eventType = "llm.parallel_tool_calls.downgraded"
		}
		loop.emitRuntimeEvent(eventType, sessionID, "", map[string]interface{}{
			"trace_id": traceID, "logical_turn_id": logicalTurnID, "llm_request_id": llmRequestID,
			"step": step, "provider": req.Provider, "model": req.Model,
			"parameter": parameter, "error": err.Error(),
		})
		response, err = callModel()
	}
	// 参数被输出预算截断（invalid_tool_arguments + finish_reason=length）或整条
	// 响应因工具调用未闭合被丢弃（truncated_tool_call）都走不到下面那条成功路径：
	// 响应没有返回，finish_reason 只存在于错误对象里。同预算重采样必然再次截断，
	// 所以这里复用同一套一次性 escalate，把 8k 槽位预留抬到 64k 后重试；只有这次
	// 仍然截断才会回到 re-prompt / 错误路径。
	if err != nil && shouldEscalateTruncatedToolCallBudget(req, err) {
		escalated := llm.EscalatedRequestMaxTokens(req.MaxTokens, 0)
		if escalated > req.MaxTokens {
			previous := req.MaxTokens
			req.MaxTokens = escalated
			if req.Metadata == nil {
				req.Metadata = map[string]interface{}{}
			}
			req.Metadata["max_output_tokens_escalated"] = true
			req.Metadata["max_output_tokens_previous"] = previous
			truncatedFinishReason := ""
			var malformed *llmadapter.MalformedToolCallError
			if stderrors.As(err, &malformed) {
				truncatedFinishReason = malformed.FinishReason
			}
			loop.emitRuntimeEvent("llm.max_output_tokens.escalated", sessionID, "", map[string]interface{}{
				"trace_id":        traceID,
				"logical_turn_id": logicalTurnID,
				"llm_request_id":  llmRequestID,
				"step":            step,
				"provider":        req.Provider,
				"model":           req.Model,
				"from_max_tokens": previous,
				"to_max_tokens":   escalated,
				"finish_reason":   truncatedFinishReason,
				"reason":          "truncated_tool_call",
			})
			response, err = callModel()
		}
	}
	// Claude Code-style one-shot escalate: capped 8k default hit max_tokens → retry at 64k.
	if err == nil && response != nil && shouldEscalateMaxOutputTokens(req, response) {
		escalated := llm.EscalatedRequestMaxTokens(req.MaxTokens, 0)
		if escalated > req.MaxTokens {
			previous := req.MaxTokens
			req.MaxTokens = escalated
			if req.Metadata == nil {
				req.Metadata = map[string]interface{}{}
			}
			req.Metadata["max_output_tokens_escalated"] = true
			req.Metadata["max_output_tokens_previous"] = previous
			loop.emitRuntimeEvent("llm.max_output_tokens.escalated", sessionID, "", map[string]interface{}{
				"trace_id":        traceID,
				"logical_turn_id": logicalTurnID,
				"llm_request_id":  llmRequestID,
				"step":            step,
				"provider":        req.Provider,
				"model":           req.Model,
				"from_max_tokens": previous,
				"to_max_tokens":   escalated,
				"finish_reason":   responseFinishReason(response),
			})
			response, err = callModel()
		}
	}
	if err != nil {
		failureDiagnostic := llm.DiagnoseFailure(err)
		// provider 级动态健康：与上面的指纹熔断并列，但归因粒度不同——它记的是
		// 「这个后端现在还能不能用」，供子 Agent 路由在构造时读取。只有 provider
		// 归因的失败才计入（工具报错、预算超限、上下文溢出是我们自己的问题），
		// 否则会在自身 bug 上熔断健康后端，反而在最需要路由时把候选摘光。
		// 边沿触发：只在电路真正打开的那一次对外通告。
		if observed := providerhealth.Default().Observe(req.Provider, req.Model, failureDiagnostic.ErrorCode, time.Now()); observed.Opened {
			loop.emitRuntimeEvent(events.EventLLMProviderHealthOpened, sessionID, "", map[string]interface{}{
				"trace_id":             traceID,
				"logical_turn_id":      logicalTurnID,
				"llm_request_id":       llmRequestID,
				"step":                 step,
				"provider":             req.Provider,
				"model":                req.Model,
				"error_code":           failureDiagnostic.ErrorCode,
				"consecutive_failures": observed.Health.ConsecutiveFailures,
				"failure_rate":         observed.Health.FailureRate,
				"samples":              observed.Health.Samples,
			})
		}
		// 同指纹连续失败计数：跨过阈值的那一次对外通告一次熔断（边沿触发），
		// 之后由 PendingBackoff 在请求前退避，而不是每步都重复通告。
		if decision := cacheBreaker.ObserveFailure(promptFingerprintFromRequest(req), failureDiagnostic.ErrorCode, time.Now()); decision.Tripped {
			loop.emitRuntimeEvent(events.EventLLMPromptCacheBreakerTripped, sessionID, "", map[string]interface{}{
				"trace_id":             traceID,
				"logical_turn_id":      logicalTurnID,
				"llm_request_id":       llmRequestID,
				"step":                 step,
				"prompt_fingerprint":   decision.Fingerprint,
				"consecutive_failures": decision.Consecutive,
				"error_code":           decision.ErrorCode,
				"trips":                decision.Trips,
				"backoff_ms":           decision.Backoff.Milliseconds(),
			})
		}
		finishedPayload := map[string]interface{}{
			"trace_id":        traceID,
			"logical_turn_id": logicalTurnID,
			"llm_request_id":  llmRequestID,
			"step":            step,
			"model":           req.Model,
			"provider":        req.Provider,
			"success":         false,
			"error":           err.Error(),
			"error_code":      failureDiagnostic.ErrorCode,
			"retryable":       failureDiagnostic.Retryable,
			"next_action":     failureDiagnostic.NextAction,
		}
		if streamID := strings.TrimSpace(stringValue(req.Metadata["stream_id"])); streamID != "" {
			finishedPayload["stream_id"] = streamID
		}
		// 失败前若已收到过增量，首字时间同样是有效事实（例如首字后中断/超时）。
		if ms := firstTokenMs(); ms > 0 {
			finishedPayload["first_token_ms"] = ms
		}
		if totalMessageTokens > 0 {
			finishedPayload["context_prompt_tokens"] = totalMessageTokens
		}
		if budgetValue, ok := preflightMetadata["prompt_budget"]; ok {
			if value := intValue(budgetValue); value > 0 {
				finishedPayload["prompt_budget"] = value
			}
		}
		if sourceValue, ok := preflightMetadata["budget_source"]; ok {
			if value := strings.TrimSpace(stringValue(sourceValue)); value != "" {
				finishedPayload["budget_source"] = value
			}
		}
		if sourceDetailValue, ok := preflightMetadata["budget_source_detail"]; ok {
			if value := strings.TrimSpace(stringValue(sourceDetailValue)); value != "" {
				finishedPayload["budget_source_detail"] = value
			}
		}
		if candidates, ok := preflightMetadata["budget_candidates"].(map[string]interface{}); ok && len(candidates) > 0 {
			finishedPayload["budget_candidates"] = cloneInterfaceMap(candidates)
		}
		if windowValue, ok := preflightMetadata["model_capability_max_context_tokens"]; ok {
			if value := intValue(windowValue); value > 0 {
				finishedPayload["context_window_tokens"] = value
			}
		} else if windowValue, ok := preflightMetadata["provider_context_limit"]; ok {
			if value := intValue(windowValue); value > 0 {
				finishedPayload["context_window_tokens"] = value
			}
		}
		discarded := discardedUsage.Usage()
		if discarded != nil {
			// 失败请求没有最终 usage：把被重放/丢弃尝试的 provider 上报用量作为
			// 该请求的真实成本写入 event payload，用量台账不再把烧掉的 token 记成 0。
			if discarded.PromptTokens > 0 {
				finishedPayload["usage_prompt_tokens"] = discarded.PromptTokens
			}
			if discarded.CompletionTokens > 0 {
				finishedPayload["usage_completion_tokens"] = discarded.CompletionTokens
			}
			if discarded.TotalTokens > 0 {
				finishedPayload["usage_total_tokens"] = discarded.TotalTokens
			}
			if discarded.ReasoningTokens > 0 {
				finishedPayload["usage_reasoning_tokens"] = discarded.ReasoningTokens
			}
			if discarded.UncachedInputTokens > 0 {
				finishedPayload["usage_uncached_input_tokens"] = discarded.UncachedInputTokens
			}
			if discarded.InputTotalTokens > 0 {
				finishedPayload["usage_input_total_tokens"] = discarded.InputTotalTokens
			}
			finishedPayload["usage_discarded_attempts"] = discardedUsage.Attempts()
			finishedPayload["usage_scope"] = "discarded_attempts"
			finishedPayload["usage_source"] = "provider_reported"
		}
		// P0-2 证据列：把「是否观测到上游终结信号」与「参数错误的结构化分类」写进
		// finished payload，离线无需 HTTP 工件即可区分传输中断与模型退化：
		// 无终结信号 + 参数非法 = 流被截断；有终结信号 + 参数非法 = 模型退化。
		finishedPayload["terminal_seen"] = false
		var malformedErr *llmadapter.MalformedToolCallError
		switch {
		case stderrors.As(err, &malformedErr):
			finishReason := strings.TrimSpace(malformedErr.FinishReason)
			finishedPayload["terminal_seen"] = finishReason != ""
			if finishReason != "" {
				finishedPayload["terminal_finish_reason"] = finishReason
			}
			// 参数错误分类挂在每个非法调用上（parse_class），取首个非空分类：
			// 同一响应里的多个非法调用通常同退化形态，首个即可满足离线聚合。
			for _, call := range malformedErr.ToolCalls {
				if class := strings.TrimSpace(call.ParseClass); class != "" {
					finishedPayload["arg_error_class"] = class
					break
				}
			}
		case llm.IsReasoningOnlyReplyError(err):
			// reasoning-only 是「完整响应但内容退化」：终结信号一定观测到了。
			finishedPayload["terminal_seen"] = true
			if finishReason := strings.TrimSpace(llm.ReasoningOnlyReplyFinishReason(err)); finishReason != "" {
				finishedPayload["terminal_finish_reason"] = finishReason
			}
		}
		loop.emitRuntimeEvent("llm.request.finished", sessionID, "", finishedPayload)
		return "", nil, discarded, err
	}
	// 成功即恢复：该指纹的连续失败计数清零，历史抖动不会累积成熔断。
	if response != nil && strings.TrimSpace(response.Content) != "" {
		readMemoryIDs := loop.memoryReadIDsSnapshot()
		injectedMemoryIDs := loop.contextMemoryIDsSnapshot()
		injectedCoreIDs := loop.contextCoreIDsSnapshot()
		citationAllowedIDs := append(append([]string(nil), injectedMemoryIDs...), readMemoryIDs...)
		citationAllowedIDs = append(citationAllowedIDs, injectedCoreIDs...)
		if len(response.ToolCalls) == 0 && projectMemoryStore != nil && projectMemoryStore.V2InjectionEnabled() &&
			(len(injectedMemoryIDs) > 0 || len(readMemoryIDs) > 0 || len(injectedCoreIDs) > 0) &&
			answerExposureEnabled(loop.agent.config.Options) {
			exposure, exposureErr := projectMemoryStore.RecordAnswerExposure(ctx, memorystore.AnswerExposureInput{
				Answer: response.Content, SessionID: sessionID,
				TurnID: firstNonEmptyTrimmed(TurnIDFromContext(ctx), traceID), MessageID: llmRequestID,
				InjectedIDs:       injectedMemoryIDs,
				CoreInjectedIDs:   injectedCoreIDs,
				ReadIDs:           readMemoryIDs,
				ReadUsageRecorded: true,
			})
			if exposureErr == nil {
				response.Content = exposure.CleanText
			} else {
				// Exposure is best-effort and must never block the answer.
				response.Content = memorystore.ParseMemoryCitations(response.Content, citationAllowedIDs).CleanText
			}
		} else {
			response.Content = memorystore.ParseMemoryCitations(response.Content, citationAllowedIDs).CleanText
		}
	}
	cacheBreaker.ObserveSuccess(promptFingerprintFromRequest(req))
	// 同一时刻恢复 provider 健康。成功只在半开探测期才真正闭合电路（见
	// providerhealth 的状态机），所以这里无条件上报是安全的：故障期的零星成功
	// 不会把已经打开的电路又放回去。
	providerhealth.Default().ObserveSuccess(req.Provider, req.Model, time.Now())
	finishedPayload := map[string]interface{}{
		"trace_id":        traceID,
		"logical_turn_id": logicalTurnID,
		"llm_request_id":  llmRequestID,
		"step":            step,
		"model":           req.Model,
		"provider":        req.Provider,
		"success":         true,
		"tool_call_count": len(response.ToolCalls),
		// 成功响应必然观测到终结信号（finish_reason / 完成事件），与失败路径
		// 的 terminal_seen 组成同一列证据（P0-2）。
		"terminal_seen": true,
	}
	if streamID := strings.TrimSpace(stringValue(req.Metadata["stream_id"])); streamID != "" {
		finishedPayload["stream_id"] = streamID
	}
	// 首字时间：仅流式请求可观测；非流式请求缺省不写，前端据此显示"未采集"。
	if ms := firstTokenMs(); ms > 0 {
		finishedPayload["first_token_ms"] = ms
	}
	if totalMessageTokens > 0 {
		finishedPayload["context_prompt_tokens"] = totalMessageTokens
	}
	if budgetValue, ok := preflightMetadata["prompt_budget"]; ok {
		if value := intValue(budgetValue); value > 0 {
			finishedPayload["prompt_budget"] = value
		}
	}
	if sourceValue, ok := preflightMetadata["budget_source"]; ok {
		if value := strings.TrimSpace(stringValue(sourceValue)); value != "" {
			finishedPayload["budget_source"] = value
		}
	}
	if sourceDetailValue, ok := preflightMetadata["budget_source_detail"]; ok {
		if value := strings.TrimSpace(stringValue(sourceDetailValue)); value != "" {
			finishedPayload["budget_source_detail"] = value
		}
	}
	if candidates, ok := preflightMetadata["budget_candidates"].(map[string]interface{}); ok && len(candidates) > 0 {
		finishedPayload["budget_candidates"] = cloneInterfaceMap(candidates)
	}
	if windowValue, ok := preflightMetadata["model_capability_max_context_tokens"]; ok {
		if value := intValue(windowValue); value > 0 {
			finishedPayload["context_window_tokens"] = value
		}
	} else if windowValue, ok := preflightMetadata["provider_context_limit"]; ok {
		if value := intValue(windowValue); value > 0 {
			finishedPayload["context_window_tokens"] = value
		}
	}
	copyContextProjectionFields(finishedPayload, preflightMetadata)
	usageSource := ""
	if response != nil && response.Metadata != nil {
		usageSource = strings.TrimSpace(stringValue(response.Metadata["usage_source"]))
	}
	if response != nil && response.Usage != nil {
		finishedPayload["usage_prompt_tokens"] = response.Usage.PromptTokens
		finishedPayload["usage_completion_tokens"] = response.Usage.CompletionTokens
		finishedPayload["usage_total_tokens"] = response.Usage.TotalTokens
		if response.Usage.CachedTokens > 0 {
			finishedPayload["usage_cached_tokens"] = response.Usage.CachedTokens
		}
		cacheReadTokens := response.Usage.CacheReadTokens
		if cacheReadTokens == 0 {
			cacheReadTokens = response.Usage.CachedTokens
		}
		if cacheReadTokens > 0 {
			finishedPayload["usage_cache_read_tokens"] = cacheReadTokens
		}
		if response.Usage.CacheCreationTokens > 0 {
			finishedPayload["usage_cache_creation_tokens"] = response.Usage.CacheCreationTokens
		}
		if response.Usage.UncachedInputTokens > 0 {
			finishedPayload["usage_uncached_input_tokens"] = response.Usage.UncachedInputTokens
		}
		if response.Usage.CacheMissTokens > 0 {
			finishedPayload["usage_cache_miss_tokens"] = response.Usage.CacheMissTokens
		}
		if response.Usage.CacheMissReported {
			finishedPayload["usage_cache_miss_reported"] = true
		}
		if response.Usage.InputTotalTokens > 0 {
			finishedPayload["usage_input_total_tokens"] = response.Usage.InputTotalTokens
		}
		cacheReadReported := response.Usage.CacheReadReported || response.Usage.CachedTokens > 0
		finishedPayload["usage_cache_read_reported"] = cacheReadReported
		// 命中率分母是完整输入总量：Anthropic 不含式口径下 prompt 只是新增输入，
		// 用 prompt 作分母会得到 >100% 的命中率（如 34432/155 = 22214%）。
		if inputTotal := response.Usage.InputTotal(); cacheReadReported && inputTotal > 0 {
			ratio := float64(cacheReadTokens) / float64(inputTotal)
			finishedPayload["usage_cache_hit_ratio"] = ratio
		}
		switch {
		case response.Usage.CachedTokens > 0:
			finishedPayload["usage_cache_status"] = "hit"
		case cacheReadReported && response.Usage.CacheMissReported && response.Usage.CacheMissTokens > 0:
			// provider 显式计数的未命中：与缺省零值（reported_zero）分层（§6.4）。
			finishedPayload["usage_cache_status"] = "confirmed_miss"
		case cacheReadReported:
			finishedPayload["usage_cache_status"] = "reported_zero"
		case usageSource == "local_estimate":
			finishedPayload["usage_cache_status"] = "not_available_for_local_estimate"
		default:
			finishedPayload["usage_cache_status"] = "not_reported_by_provider"
		}
		if response.Usage.ReasoningTokens > 0 {
			finishedPayload["usage_reasoning_tokens"] = response.Usage.ReasoningTokens
		}
	}
	if usageSource != "" {
		finishedPayload["usage_source"] = usageSource
	}
	if discarded := discardedUsage.Usage(); discarded != nil {
		// 本次调用内被重放/丢弃的尝试成本单独成列：缓存命中率仍以最终成功那次
		// 的 usage_* 为口径，而 run 用量/预算在下方按真实总消耗合并。
		finishedPayload["usage_discarded_attempts"] = discardedUsage.Attempts()
		if discarded.PromptTokens > 0 {
			finishedPayload["usage_discarded_prompt_tokens"] = discarded.PromptTokens
		}
		if discarded.CompletionTokens > 0 {
			finishedPayload["usage_discarded_completion_tokens"] = discarded.CompletionTokens
		}
		if discarded.TotalTokens > 0 {
			finishedPayload["usage_discarded_total_tokens"] = discarded.TotalTokens
		}
		if discarded.ReasoningTokens > 0 {
			finishedPayload["usage_discarded_reasoning_tokens"] = discarded.ReasoningTokens
		}
	}
	if response != nil {
		// 每次模型响应的权威全文快照（含以 tool_calls 结束的中间步骤）。
		// 中间步骤没有 run 级 assistant.message，流式 delta 一旦丢失/乱序，
		// 渲染侧就会永久截断；编码器在 llm.request.finished 边界用
		// assistant_snapshot 整段收敛（见 ui/render/encoding 的 assistantSnapshotKey）。
		if snapshot := strings.TrimSpace(response.Content); snapshot != "" {
			finishedPayload["assistant_snapshot"] = response.Content
		}
	}
	// reasoning 是允许在桥接层按 coalesce 预算丢弃的唯一流（assistant 文本
	// 不允许丢弃），仅靠增量拼装无法复原：没有这个请求边界的权威全文，一次
	// 长思考会在界面上完全没有可见过程内容。累积值与 delta 路径逐字节一致，
	// 正常无丢弃时文本不变，只作为完整性兜底（见 encoding.reasoningSnapshotKey）。
	if snapshot := strings.TrimSpace(streamedReasoningText.String()); snapshot != "" {
		finishedPayload["reasoning_snapshot"] = streamedReasoningText.String()
	}
	loop.emitRuntimeEvent("llm.request.finished", sessionID, "", finishedPayload)

	// 解析响应
	action.Content = response.Content
	action.ToolCalls = response.ToolCalls
	action.Reasoning = response.ReasoningBlock
	action.assistantStreamID = streamID
	action.assistantStreamSequence = assistantSequence.Load()
	if len(response.Metadata) > 0 {
		action.MessageMetadata = types.NewMetadata()
		for key, value := range response.Metadata {
			action.MessageMetadata[key] = value
		}
	}
	if action.Reasoning == nil && response.Reasoning != "" {
		action.Reasoning = &types.ReasoningBlock{
			Provider:   req.Provider,
			Summary:    response.Reasoning,
			Visibility: types.ReasoningVisibilitySummary,
		}
	}
	if action.Reasoning != nil {
		if strings.TrimSpace(action.Reasoning.Provider) == "" {
			action.Reasoning.Provider = req.Provider
		}
		if !streamedReasoning {
			payload := map[string]interface{}{
				"trace_id":        traceID,
				"logical_turn_id": logicalTurnID,
				"llm_request_id":  llmRequestID,
				"stream_id":       streamID,
				"mode":            "replace",
				"step":            step,
				"reasoning":       action.Reasoning.ToMap(),
			}
			if turnID != "" {
				payload["turn_id"] = turnID
			}
			loop.emitRuntimeEvent("assistant.reasoning", sessionID, "", payload)
		}
	}
	thought = "Based on the context, I'll " + action.Content

	if len(response.ToolCalls) > 0 {
		thought += fmt.Sprintf(" and use %d tool(s).", len(response.ToolCalls))
	} else {
		thought += " to provide the final answer."
	}

	usage = response.Usage.Clone()
	if usage != nil {
		usage.UsageSource = usageSource
	}
	// Anchor the context ledger on the usage of the request that was actually
	// sent (before discarded-attempt usage is merged into the step total).
	loop.observeContextUsage(req, response.Usage, usageSource, requestCacheEpoch)
	loop.emitContextUsageOverBudget(sessionID, step, preflightMetadata, usageSource, response.Usage)
	if discarded := discardedUsage.Usage(); discarded != nil {
		// P0-3 item 4：被重放/丢弃尝试的 token 计入本步骤真实消耗（run 用量与预算
		// 按真实成本扣减）；payload 侧保留 usage_discarded_* 明细供离线区分。
		if usage == nil {
			usage = discarded
			usage.UsageSource = usageSource
		} else {
			usage.Add(discarded)
		}
	}
	return thought, action, usage, nil
}

func memoryIDsFromContextMetadata(metadata map[string]interface{}) []string {
	if len(metadata) == 0 {
		return nil
	}
	ids := make([]string, 0, 8)
	seen := map[string]struct{}{}
	for _, key := range []string{"project_memory_ids", "memory_ids"} {
		switch values := metadata[key].(type) {
		case []string:
			for _, id := range values {
				id = strings.TrimSpace(id)
				if id == "" {
					continue
				}
				if _, ok := seen[id]; ok {
					continue
				}
				seen[id] = struct{}{}
				ids = append(ids, id)
			}
		case []interface{}:
			for _, value := range values {
				id, _ := value.(string)
				id = strings.TrimSpace(id)
				if id == "" {
					continue
				}
				if _, ok := seen[id]; ok {
					continue
				}
				seen[id] = struct{}{}
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func coreIDsFromContextMetadata(metadata map[string]interface{}) []string {
	if len(metadata) == 0 {
		return nil
	}
	id := strings.TrimSpace(stringValue(metadata["project_core_id"]))
	if id == "" {
		return nil
	}
	return []string{id}
}

func (loop *ReActLoop) resetMemoryReadIDs() {
	if loop == nil {
		return
	}
	loop.memoryReadMu.Lock()
	loop.memoryReadIDs = nil
	loop.memoryReadMu.Unlock()
}

// recordMemoryReadIDs collects successful memory_read targets for the current
// run. The read tool has already written UsageRead, so the answer path uses
// these ids only as a citation allowlist (ReadUsageRecorded=true), not as a
// second read event.
func (loop *ReActLoop) recordMemoryReadIDs(results []toolExecutionResult) {
	if loop == nil {
		return
	}
	for _, result := range results {
		if !strings.EqualFold(strings.TrimSpace(result.Call.Name), "memory_read") ||
			strings.TrimSpace(result.Error) != "" {
			continue
		}
		id, _ := result.Call.Args["id"].(string)
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		loop.memoryReadMu.Lock()
		if loop.memoryReadIDs == nil {
			loop.memoryReadIDs = make(map[string]struct{})
		}
		loop.memoryReadIDs[id] = struct{}{}
		loop.memoryReadMu.Unlock()
	}
}

func (loop *ReActLoop) memoryReadIDsSnapshot() []string {
	if loop == nil {
		return nil
	}
	loop.memoryReadMu.Lock()
	defer loop.memoryReadMu.Unlock()
	if len(loop.memoryReadIDs) == 0 {
		return nil
	}
	ids := make([]string, 0, len(loop.memoryReadIDs))
	for id := range loop.memoryReadIDs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (loop *ReActLoop) resetContextMemoryIDs() {
	if loop == nil {
		return
	}
	loop.memoryContextMu.Lock()
	loop.memoryContextIDs = nil
	loop.memoryCoreContextIDs = nil
	loop.memoryContextMu.Unlock()
}

// recordContextMemoryIDs stores the projection from any step of the run.
// Later steps can suppress the stable project-memory stage, so using only the
// final step's context metadata would lose the ids that were actually shown.
func (loop *ReActLoop) recordContextMemoryIDs(memoryIDs, coreIDs []string) {
	if loop == nil {
		return
	}
	loop.memoryContextMu.Lock()
	defer loop.memoryContextMu.Unlock()
	if len(memoryIDs) > 0 {
		if loop.memoryContextIDs == nil {
			loop.memoryContextIDs = make(map[string]struct{})
		}
		for _, id := range memoryIDs {
			if id = strings.TrimSpace(id); id != "" {
				loop.memoryContextIDs[id] = struct{}{}
			}
		}
	}
	if len(coreIDs) > 0 {
		if loop.memoryCoreContextIDs == nil {
			loop.memoryCoreContextIDs = make(map[string]struct{})
		}
		for _, id := range coreIDs {
			if id = strings.TrimSpace(id); id != "" {
				loop.memoryCoreContextIDs[id] = struct{}{}
			}
		}
	}
}

func (loop *ReActLoop) contextMemoryIDsSnapshot() []string {
	if loop == nil {
		return nil
	}
	loop.memoryContextMu.Lock()
	defer loop.memoryContextMu.Unlock()
	return sortedStringSet(loop.memoryContextIDs)
}

func (loop *ReActLoop) contextCoreIDsSnapshot() []string {
	if loop == nil {
		return nil
	}
	loop.memoryContextMu.Lock()
	defer loop.memoryContextMu.Unlock()
	return sortedStringSet(loop.memoryCoreContextIDs)
}

func sortedStringSet(values map[string]struct{}) []string {
	if len(values) == 0 {
		return nil
	}
	ids := make([]string, 0, len(values))
	for id := range values {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func answerExposureEnabled(options map[string]interface{}) bool {
	if options == nil {
		return true
	}
	if value, ok := options["memory_citation_enabled"]; ok && !boolValue(value) {
		return false
	}
	if _, ok := options["memory_exposure_sampling"]; ok {
		ratio, _ := contextOptionFloat(options, "memory_exposure_sampling")
		if ratio <= 0 {
			return false
		}
		if ratio < 1 && rand.Float64() >= ratio {
			return false
		}
	}
	return true
}

// act 行动阶段：执行工具调用
func (loop *ReActLoop) act(ctx context.Context, traceID, sessionID string, step int, depth int, historySnapshot []types.Message, toolCalls []types.ToolCall, toolWhitelist []string) ([]toolExecutionResult, error) {
	for index := range toolCalls {
		toolCalls[index] = loop.bindFreeformToolCall(ctx, toolCalls[index])
	}
	results := make([]toolExecutionResult, len(toolCalls))
	planCtx := toolCallContext(ctx, toolCalls, "", nil, loop.agent, sessionID, depth)
	if plan := loop.buildParallelToolBatchPlan(planCtx, toolCalls, toolWhitelist); plan != nil {
		parallelResults := loop.runParallelToolBatch(ctx, traceID, sessionID, step, depth, toolCalls, plan)
		loop.resetMalformedToolCallRecoveriesOnSuccess(toolCalls, parallelResults)
		for i := range parallelResults {
			loop.observeToolResult(ctx, sessionID, parallelResults[i].Call, parallelResults[i])
		}
		loop.recordMemoryReadIDs(parallelResults)
		return parallelResults, nil
	}
	gateway := loop.agent.GetOutputGateway()
	searchToolVisible := searchToolVisibleInTurn(ctx)
	var pendingCheckpoints map[string]*runtimecheckpoint.PendingCheckpoint
	checkpointMgr := loop.agent.GetCheckpointManager()
	historyCount := len(historySnapshot)

	for i, tc := range toolCalls {
		if loop.config.Verbose {
			fmt.Printf("  Executing tool: %s with args: %v\n", tc.Name, tc.Args)
		}

		result := toolExecutionResult{Call: tc}
		metadata := map[string]interface{}{
			"step":     step,
			"trace_id": traceID,
		}
		if source := resolveToolSourceForRequest(loop.agent, tc.Name); source != "" {
			metadata[toolresult.SourceKey] = source
		}
		callCtx := promoteTeamRunContext(toolCallContext(ctx, toolCalls, tc.ID, results[:i], loop.agent, sessionID, depth), results[:i])
		callCtx = loop.agent.withToolProgressReporter(callCtx, sessionID, traceID, tc)
		loop.emitRuntimeEvent("tool.requested", sessionID, tc.Name, toolRequestedEventPayload(tc, step, traceID, toolRequestedEventSourcePayload(loop.agent, tc.Name)))
		if err := loop.agent.runPreToolUseHooks(ctx, sessionID, tc); err != nil {
			result.Error = err.Error()
			loop.emitToolDenied(sessionID, tc, step, traceID, "hook", result.Error, nil)
			result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
			results[i] = result
			loop.agent.runPostToolUseHooks(ctx, sessionID, result)
			continue
		}

		if hookManager := loop.agent.GetHookManager(); hookManager != nil {
			hookPayload := loop.agent.hookBasePayload(ctx, sessionID, traceID, tc.Name, tc.ID, tc.Args)
			hookPayload["tool_call"] = tc.ID
			hookPayload["args"] = tc.Args
			hookPayload["hook_event_name"] = "PreToolUse"
			decision, hookErr := hookManager.Dispatch(ctx, runtimehooks.EventPreToolUse, hookPayload)
			if hookErr != nil {
				result.Error = hookErr.Error()
				loop.emitToolDenied(sessionID, tc, step, traceID, "hook", result.Error, nil)
				result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
				results[i] = result
				loop.agent.runPostToolUseHooks(ctx, sessionID, result)
				continue
			}
			if decision.Action == runtimehooks.DecisionBlock {
				result.Error = strings.TrimSpace(decision.Message)
				if result.Error == "" {
					result.Error = "hook blocked tool"
				}
				loop.emitToolDenied(sessionID, tc, step, traceID, "hook", result.Error, nil)
				result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
				results[i] = result
				loop.agent.runPostToolUseHooks(ctx, sessionID, result)
				continue
			}
			if decision.Action == runtimehooks.DecisionModify && len(decision.PatchedPayload) > 0 {
				patched, patchErr := runtimepolicy.ApplyPatchedArgs(tc.Args, decision.PatchedPayload)
				if patchErr != nil {
					result.Error = patchErr.Error()
					loop.emitToolDenied(sessionID, tc, step, traceID, "hook", result.Error, nil)
					result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
					results[i] = result
					loop.agent.runPostToolUseHooks(ctx, sessionID, result)
					continue
				}
				tc.Args = patched
				result.Call.Args = patched
			}
			if contextText := strings.TrimSpace(decision.ExtraContext["additional_context"]); contextText != "" {
				loop.pendingHookContexts = append(loop.pendingHookContexts, contextText)
			}
			mergeHookMetadata(metadata, decision.Message, decision.ExtraContext)
		}

		visibleSearchCall := searchToolVisible && strings.EqualFold(strings.TrimSpace(tc.Name), toolSearchName)
		// 结构化回执契约（P1-2'）：submit_report 是 loop 合成工具（非注册表
		// 工具），必须在白名单/权限门之前处理——它不执行任何外部操作，只是
		// 把模型交付的结构化回执经契约校验后捕获进 run 状态。校验失败按普通
		// 工具错误返回，让模型在下一步修正重交。
		if tc.Name == SubmitReportToolName {
			output, submitErr := loop.handleSubmitReport(tc.Args)
			if submitErr != nil {
				result.Error = submitErr.Error()
			} else {
				result.Output = output
			}
			envelope, gatewayErr := gateway.Process(ctx, newRawToolResult(sessionID, tc, step, result.Output, result.Error, metadata))
			if gatewayErr != nil && envelope != nil {
				envelope.Metadata["gateway_error"] = gatewayErr.Error()
			}
			result.Envelope = envelope
			loop.emitRuntimeEvent("tool.completed", sessionID, tc.Name, toolCompletedEventPayload(result, step, traceID, nil))
			results[i] = result
			loop.agent.runPostToolUseHooks(ctx, sessionID, result)
			continue
		}
		if !whitelistAdmits(toolWhitelist, tc.Name) && !visibleSearchCall {
			result.Error = fmt.Sprintf("tool not allowed for this agent: %s", tc.Name)
			deniedExtra := map[string]interface{}{"surface_mismatch": toolSurfaceKnown(ctx) && !toolAdvertisedInTurn(ctx, tc.Name) && nonFatalSurfaceMismatchName(tc.Name)}
			loop.emitToolDenied(sessionID, tc, step, traceID, "tool_whitelist", result.Error, deniedExtra)
			result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, deniedExtra)
			results[i] = result
			loop.agent.runPostToolUseHooks(ctx, sessionID, result)
			continue
		}
		engine := loop.agent.GetPermissionEngine()
		if engine == nil {
			if policy := loop.agent.GetToolExecutionPolicy(); policy != nil {
				if err := policy.AllowTool(tc.Name); err != nil {
					result.Error = err.Error()
					loop.emitToolDenied(sessionID, tc, step, traceID, classifyDeniedPolicy(result.Error), result.Error, nil)
					result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
					results[i] = result
					loop.agent.runPostToolUseHooks(ctx, sessionID, result)
					continue
				}
			}
		}

		if broker := loop.agent.GetToolBroker(); broker != nil && broker.IsBrokerTool(tc.Name) {
			if engine != nil {
				decision, evalErr := engine.Evaluate(callCtx, runtimepolicy.EvalRequest{
					SessionID:  sessionID,
					TraceID:    traceID,
					ToolCallID: tc.ID,
					ToolName:   tc.Name,
					Args:       tc.Args,
					Mode:       permissionModeFromContext(ctx),
				})
				if evalErr != nil {
					result.Error = evalErr.Error()
					loop.emitToolDenied(sessionID, tc, step, traceID, "permission_engine", result.Error, nil)
					result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
					results[i] = result
					loop.agent.runPostToolUseHooks(ctx, sessionID, result)
					continue
				}
				mergeHookMetadata(metadata, decision.HookMessage, decision.HookContext)
				if decision.Type == runtimepolicy.DecisionDeny {
					result.Error = decision.Reason
					loop.emitToolDenied(sessionID, tc, step, traceID, "permission_engine", result.Error, nil)
					result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
					results[i] = result
					loop.agent.runPostToolUseHooks(ctx, sessionID, result)
					continue
				}
				if len(decision.PatchedArgs) > 0 {
					patched, patchErr := runtimepolicy.ApplyPatchedArgs(tc.Args, decision.PatchedArgs)
					if patchErr != nil {
						result.Error = patchErr.Error()
						loop.emitToolDenied(sessionID, tc, step, traceID, "permission_engine", result.Error, nil)
						result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
						results[i] = result
						loop.agent.runPostToolUseHooks(ctx, sessionID, result)
						continue
					}
					tc.Args = patched
					result.Call.Args = patched
				}
				if decision.Type == runtimepolicy.DecisionAllow &&
					decision.Stage == runtimepolicy.StageAsk &&
					toolregistry.Canonical(tc.Name) == toolbroker.ToolTeamRunStart {
					// The marker is ephemeral and is installed only after the
					// permission engine reports an interactive approval. The
					// broker itself never gets to manufacture this evidence.
					callCtx = team.WithTeamRunStartApproval(callCtx)
				}
			}

			preflightInfo := loop.lookupToolInfoForPreflight(callCtx, tc.Name, nil)
			decision := loop.prepareToolExecution(callCtx, metadata, tc.Name, tc.ID, tc.Args, preflightInfo)
			if !decision.Allow {
				if decision.SoftEmpty {
					applySoftEmptyPreflightResult(&result, metadata, decision)
					loop.finishToolExecutionOutcome(metadata, tc.Name, decision.Digest, "")
					result = loop.finalizeSoftEmptyToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
					results[i] = result
					loop.agent.runPostToolUseHooks(ctx, sessionID, result)
					continue
				}
				result.Error = decision.Error
				loop.emitToolDenied(sessionID, tc, step, traceID, "tool_preflight", result.Error, metadata)
				loop.finishToolExecutionOutcome(metadata, tc.Name, decision.Digest, result.Error)
				result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
				results[i] = result
				loop.agent.runPostToolUseHooks(ctx, sessionID, result)
				continue
			}

			var (
				rawOutput interface{}
				rawMeta   map[string]interface{}
				callErr   error
			)
			rawOutput, rawMeta, callErr = broker.ExecuteToolCall(callCtx, sessionID, tc)
			recordToolExecutionOutcome(&result, metadata, rawOutput, rawMeta, callErr)
			loop.finishToolExecutionOutcome(metadata, tc.Name, decision.Digest, result.Error)

			envelope, gatewayErr := gateway.Process(ctx, newRawToolResult(sessionID, tc, step, result.Output, result.Error, metadata))
			if gatewayErr != nil && envelope != nil {
				envelope.Metadata["gateway_error"] = gatewayErr.Error()
			}
			result.Envelope = envelope
			loop.emitRuntimeEvent("tool.completed", sessionID, tc.Name, toolCompletedEventPayload(result, step, traceID, map[string]interface{}{
				"awaiting_model": i == len(toolCalls)-1 && hasRemainingStepBudget(loop.config.MaxSteps, step),
			}))
			loop.emitToolReduced(sessionID, tc, step, traceID, result, nil)
			results[i] = result
			loop.agent.runPostToolUseHooks(ctx, sessionID, result)
			continue
		}

		if strings.EqualFold(strings.TrimSpace(tc.Name), toolSearchName) {
			if engine != nil {
				decision, evalErr := engine.Evaluate(callCtx, runtimepolicy.EvalRequest{
					SessionID:  sessionID,
					TraceID:    traceID,
					ToolCallID: tc.ID,
					ToolName:   tc.Name,
					Args:       tc.Args,
					Mode:       permissionModeFromContext(ctx),
				})
				if evalErr != nil {
					result.Error = evalErr.Error()
					loop.emitToolDenied(sessionID, tc, step, traceID, "permission_engine", result.Error, nil)
					result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
					results[i] = result
					loop.agent.runPostToolUseHooks(ctx, sessionID, result)
					continue
				}
				mergeHookMetadata(metadata, decision.HookMessage, decision.HookContext)
				if decision.Type == runtimepolicy.DecisionDeny {
					result.Error = decision.Reason
					loop.emitToolDenied(sessionID, tc, step, traceID, "permission_engine", result.Error, nil)
					result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
					results[i] = result
					loop.agent.runPostToolUseHooks(ctx, sessionID, result)
					continue
				}
				if len(decision.PatchedArgs) > 0 {
					patched, patchErr := runtimepolicy.ApplyPatchedArgs(tc.Args, decision.PatchedArgs)
					if patchErr != nil {
						result.Error = patchErr.Error()
						loop.emitToolDenied(sessionID, tc, step, traceID, "permission_engine", result.Error, nil)
						result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
						results[i] = result
						loop.agent.runPostToolUseHooks(ctx, sessionID, result)
						continue
					}
					tc.Args = patched
					result.Call.Args = patched
				}
			}

			catalog := loop.fullCatalogForSearch(callCtx, toolWhitelist)
			output, searchMeta, searchErr := executeSearchTool(tc.Args, catalog)
			if len(searchMeta) > 0 {
				for key, value := range searchMeta {
					metadata[key] = value
				}
			}
			if searchErr != nil {
				result.Error = searchErr.Error()
				if strings.TrimSpace(output) != "" {
					result.Output = output
				}
			} else {
				result.Output = output
			}
			envelope, gatewayErr := gateway.Process(ctx, newRawToolResult(sessionID, tc, step, result.Output, result.Error, metadata))
			if gatewayErr != nil && envelope != nil {
				envelope.Metadata["gateway_error"] = gatewayErr.Error()
			}
			result.Envelope = envelope
			loop.emitRuntimeEvent("tool.completed", sessionID, tc.Name, toolCompletedEventPayload(result, step, traceID, map[string]interface{}{
				"awaiting_model": i == len(toolCalls)-1 && hasRemainingStepBudget(loop.config.MaxSteps, step),
			}))
			loop.emitToolReduced(sessionID, tc, step, traceID, result, nil)
			results[i] = result
			loop.agent.runPostToolUseHooks(ctx, sessionID, result)
			continue
		}

		if tc.Name == predictTaskDifficultyToolName {
			// §5.4：难度上报是 meta 工具——不消耗 step、不进权限引擎、与真实工具
			// 并存（R1/R3）；返回给模型的只有占位行，不披露 provider/model（INV-3）。
			output, routeErr := loop.reportPredictedDifficulty(sessionID, traceID, step, tc.Args)
			if routeErr != nil {
				result.Error = routeErr.Error()
			} else {
				result.Output = output
			}
			envelope, gatewayErr := gateway.Process(ctx, newRawToolResult(sessionID, tc, step, result.Output, result.Error, metadata))
			if gatewayErr != nil && envelope != nil {
				envelope.Metadata["gateway_error"] = gatewayErr.Error()
			}
			result.Envelope = envelope
			loop.emitRuntimeEvent("tool.completed", sessionID, tc.Name, toolCompletedEventPayload(result, step, traceID, map[string]interface{}{
				"awaiting_model": i == len(toolCalls)-1 && hasRemainingStepBudget(loop.config.MaxSteps, step),
			}))
			results[i] = result
			loop.agent.runPostToolUseHooks(ctx, sessionID, result)
			continue
		}

		if tc.Name == IterateGoalToolName {
			// P2-2'：有界全新上下文迭代。前台语义（阻塞父轮直到终态返回，
			// 对齐 DSH Ralph 的 foreground 设计）；任务包部署固定，模型只供
			// objective 与可选 max_rounds。
			output := loop.executeIterateGoal(ctx, sessionID, traceID, tc)
			if output.err != "" {
				result.Error = output.err
			} else {
				result.Output = output.text
			}
			envelope, gatewayErr := gateway.Process(ctx, newRawToolResult(sessionID, tc, step, result.Output, result.Error, metadata))
			if gatewayErr != nil && envelope != nil {
				envelope.Metadata["gateway_error"] = gatewayErr.Error()
			}
			result.Envelope = envelope
			loop.emitRuntimeEvent("tool.completed", sessionID, tc.Name, toolCompletedEventPayload(result, step, traceID, nil))
			results[i] = result
			loop.agent.runPostToolUseHooks(ctx, sessionID, result)
			continue
		}

		if toolregistry.IsSpellingOf(SpawnSubagentsToolName, tc.Name) {
			if engine != nil {
				decision, evalErr := engine.Evaluate(callCtx, runtimepolicy.EvalRequest{
					SessionID:  sessionID,
					TraceID:    traceID,
					ToolCallID: tc.ID,
					ToolName:   tc.Name,
					Args:       tc.Args,
					Mode:       permissionModeFromContext(ctx),
				})
				if evalErr != nil {
					result.Error = evalErr.Error()
					loop.emitToolDenied(sessionID, tc, step, traceID, "permission_engine", result.Error, nil)
					result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
					results[i] = result
					loop.agent.runPostToolUseHooks(ctx, sessionID, result)
					continue
				}
				mergeHookMetadata(metadata, decision.HookMessage, decision.HookContext)
				if decision.Type == runtimepolicy.DecisionDeny {
					result.Error = decision.Reason
					loop.emitToolDenied(sessionID, tc, step, traceID, "permission_engine", result.Error, nil)
					result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
					results[i] = result
					loop.agent.runPostToolUseHooks(ctx, sessionID, result)
					continue
				}
				if len(decision.PatchedArgs) > 0 {
					patched, patchErr := runtimepolicy.ApplyPatchedArgs(tc.Args, decision.PatchedArgs)
					if patchErr != nil {
						result.Error = patchErr.Error()
						loop.emitToolDenied(sessionID, tc, step, traceID, "permission_engine", result.Error, nil)
						result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
						results[i] = result
						loop.agent.runPostToolUseHooks(ctx, sessionID, result)
						continue
					}
					tc.Args = patched
					result.Call.Args = patched
				}
			}

			subtasks, decodeErr := decodeSubagentTasks(tc.Args)
			if decodeErr != nil {
				result.Error = decodeErr.Error()
				loop.emitToolDenied(sessionID, tc, step, traceID, "subagent_decode", result.Error, nil)
			} else {
				scheduler := loop.agent.GetSubagentScheduler()
				if scheduler == nil {
					result.Error = "subagent scheduler is not configured"
					loop.emitToolDenied(sessionID, tc, step, traceID, "subagent_scheduler", result.Error, nil)
				} else if !loop.dispatchSubagentsAsync() {
					// P3 / C4-1：内联阻塞分支已删除 —— 无法异步派发的宿主必须显式
					// 失败（模型可见错误），不得静默退回阻塞父 turn 的旧路径。
					result.Error = "subagent_spawn_batch requires asynchronous background dispatch, but this host has background subagent batches disabled or no batch coordinator"
					loop.emitToolDenied(sessionID, tc, step, traceID, "subagent_batch", result.Error, nil)
				} else {
					// P3 / C4-1：内联阻塞分支已删除，subagent_spawn_batch 只有异步语义。
					// I9 降级（§6.13）下仍异步派发（不再退回阻塞），但投影恰好一条
					// 降级告警（不刷屏）；旧 execution_mode 取值保持可读并带
					// deprecation 提示（AC-P3-1b）。
					if reason := loop.backgroundDegradationReason(); reason != "" {
						loop.agent.reportSuspensionDegraded(ctx, sessionID, reason)
					}
					deprecationNotice := subagentbatch.LegacyExecutionModeNotice(stringValue(tc.Args["execution_mode"]))
					batch, bgErr := loop.startBackgroundSubagentBatch(ctx, subtasks, sessionID, tc, step, traceID, depth)
					if bgErr != nil {
						result.Error = bgErr.Error()
						loop.emitToolDenied(sessionID, tc, step, traceID, "subagent_batch", result.Error, nil)
					} else {
						handlePayload := map[string]interface{}{
							"ok":             true,
							"execution_mode": "background",
							"batch_id":       batch.BatchID,
							"status":         string(batch.Status),
							"task_count":     batch.TaskCount,
							"parent_action":  "continue_parent_turn; lifecycle_updates_will_be_delivered_by_supervision",
						}
						// G4/H7 真机 E2E 补：回执必须给出**可寻址的身份**。此前只有
						// batch_id，父代理拿它去 subagent_wait 只会得到 agent=missing；
						// 这里带上每个任务行的 task_id（+ 已早绑定的 child_session_id），
						// 让 `subagent_wait(task_id)` / `subagent_events(task_id)` 从回执
						// 就能直达子会话。
						if coordinator := loop.agent.GetSubagentBatchCoordinator(); coordinator != nil {
							if store := coordinator.Store(); store != nil {
								if tasks, listErr := store.ListTasks(ctx, batch.BatchID); listErr == nil && len(tasks) > 0 {
									rows := make([]map[string]interface{}, 0, len(tasks))
									taskByID := make(map[string]SubagentTask, len(subtasks))
									for _, subtask := range subtasks {
										taskByID[strings.TrimSpace(subtask.ID)] = subtask
									}
									var routeWarnings []string
									for _, task := range tasks {
										row := map[string]interface{}{
											"task_id": strings.TrimSpace(task.TaskID),
											"status":  string(task.Status),
										}
										if childSessionID := strings.TrimSpace(task.ChildSessionID); childSessionID != "" {
											row["child_session_id"] = childSessionID
										}
										if subtask, ok := taskByID[strings.TrimSpace(task.TaskID)]; ok {
											if len(subtask.RouteWarnings) > 0 {
												row["route_warnings"] = append([]string(nil), subtask.RouteWarnings...)
												routeWarnings = append(routeWarnings, subtask.RouteWarnings...)
											}
											if value := strings.TrimSpace(subtask.Provider); value != "" {
												row["provider"] = value
											}
											if value := strings.TrimSpace(subtask.Model); value != "" {
												row["model"] = value
											}
											if value := strings.TrimSpace(subtask.ReasoningEffort); value != "" {
												row["reasoning_effort"] = value
											}
											if value := strings.TrimSpace(subtask.RoutingSource); value != "" {
												row["route_source"] = value
											}
										}
										rows = append(rows, row)
									}
									handlePayload["tasks"] = rows
									if len(routeWarnings) > 0 {
										handlePayload["route_warnings"] = append([]string(nil), routeWarnings...)
									}
								}
							}
						}
						if deprecationNotice != "" {
							handlePayload["execution_mode_deprecated"] = deprecationNotice
						}
						handleOutput, marshalErr := json.Marshal(handlePayload)
						if marshalErr != nil {
							result.Error = marshalErr.Error()
							loop.emitToolDenied(sessionID, tc, step, traceID, "subagent_batch", result.Error, nil)
						} else {
							result.Output = string(handleOutput)
							metadata["execution_mode"] = "background"
							metadata["batch_id"] = batch.BatchID
							// C4-1：把批次句柄以 subagent_batch_id 指标暴露给宿主摘要，
							// 让异步派发 turn 仍能报告"已派发批次/任务数"。
							metadata["subagent_batch_id"] = batch.BatchID
							metadata["subagent_count"] = len(subtasks)
							if deprecationNotice != "" {
								metadata["execution_mode_deprecated"] = deprecationNotice
							}
							loop.emitRuntimeEvent("subagent.batch.created", sessionID, tc.Name, map[string]interface{}{
								"tool_call_id":      tc.ID,
								"step":              step,
								"trace_id":          traceID,
								"batch_id":          batch.BatchID,
								"execution_mode":    "background",
								"task_count":        batch.TaskCount,
								"parent_session_id": sessionID,
							})
						}
					}
				}
			}

			envelope, gatewayErr := gateway.Process(ctx, newRawToolResult(sessionID, tc, step, result.Output, result.Error, metadata))
			if gatewayErr != nil && envelope != nil {
				envelope.Metadata["gateway_error"] = gatewayErr.Error()
			}
			if envelope != nil && len(envelope.ArtifactIDs) > 0 {
				envelope.Metadata["subagent_reports_artifact_id"] = envelope.ArtifactIDs[0]
			}
			result.Envelope = envelope
			loop.emitRuntimeEvent("tool.completed", sessionID, tc.Name, toolCompletedEventPayload(result, step, traceID, map[string]interface{}{
				"awaiting_model": false,
				"subagent":       true,
			}))
			loop.emitToolReduced(sessionID, tc, step, traceID, result, map[string]interface{}{
				"subagent_count": metadata["subagent_count"],
			})
			results[i] = result
			loop.agent.runPostToolUseHooks(ctx, sessionID, result)
			continue
		}

		if loop.agent.mcpManager == nil {
			result.Error = "mcp manager is nil"
			loop.emitToolDenied(sessionID, tc, step, traceID, "runtime", result.Error, nil)
			result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
			results[i] = result
			loop.agent.runPostToolUseHooks(ctx, sessionID, result)
			continue
		}

		// 查找工具
		toolInfo, err := loop.agent.mcpManager.FindTool(tc.Name)
		if err != nil {
			result.Error = fmt.Sprintf("tool not found: %s", tc.Name)
			loop.emitToolDenied(sessionID, tc, step, traceID, "tool_lookup", result.Error, nil)
			result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, nil)
			results[i] = result
			loop.agent.runPostToolUseHooks(ctx, sessionID, result)
			continue
		}
		metadata["mcp_name"] = toolInfo.MCPName
		metadata["trust_level"] = toolInfo.MCPTrustLevel
		metadata["execution_mode"] = toolInfo.ExecutionMode
		if engine != nil {
			decision, evalErr := engine.Evaluate(callCtx, runtimepolicy.EvalRequest{
				SessionID:  sessionID,
				TraceID:    traceID,
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				ToolInfo:   &toolInfo,
				Args:       tc.Args,
				Mode:       permissionModeFromContext(ctx),
			})
			if evalErr != nil {
				result.Error = evalErr.Error()
				loop.emitToolDenied(sessionID, tc, step, traceID, "permission_engine", result.Error, metadata)
				result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, map[string]interface{}{
					"mcp_name":       toolInfo.MCPName,
					"execution_mode": toolInfo.ExecutionMode,
				})
				results[i] = result
				loop.agent.runPostToolUseHooks(ctx, sessionID, result)
				continue
			}
			mergeHookMetadata(metadata, decision.HookMessage, decision.HookContext)
			if decision.Type == runtimepolicy.DecisionDeny {
				result.Error = decision.Reason
				loop.emitToolDenied(sessionID, tc, step, traceID, "permission_engine", result.Error, metadata)
				result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, map[string]interface{}{
					"mcp_name":       toolInfo.MCPName,
					"execution_mode": toolInfo.ExecutionMode,
				})
				results[i] = result
				loop.agent.runPostToolUseHooks(ctx, sessionID, result)
				continue
			}
			if len(decision.PatchedArgs) > 0 {
				patched, patchErr := runtimepolicy.ApplyPatchedArgs(tc.Args, decision.PatchedArgs)
				if patchErr != nil {
					result.Error = patchErr.Error()
					loop.emitToolDenied(sessionID, tc, step, traceID, "permission_engine", result.Error, metadata)
					result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, map[string]interface{}{
						"mcp_name":       toolInfo.MCPName,
						"execution_mode": toolInfo.ExecutionMode,
					})
					results[i] = result
					loop.agent.runPostToolUseHooks(ctx, sessionID, result)
					continue
				}
				tc.Args = patched
				result.Call.Args = patched
			}
		} else if policy := loop.agent.GetToolExecutionPolicy(); policy != nil {
			// Validate against the session-bound tool context so relative paths
			// are checked where the tool will actually read/write them.
			if err := policy.AllowToolCallWithContext(callCtx, toolInfo, tc.Args); err != nil {
				result.Error = err.Error()
				loop.emitToolDenied(sessionID, tc, step, traceID, classifyDeniedPolicy(result.Error), result.Error, metadata)
				result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, map[string]interface{}{
					"mcp_name":       toolInfo.MCPName,
					"execution_mode": toolInfo.ExecutionMode,
				})
				results[i] = result
				loop.agent.runPostToolUseHooks(ctx, sessionID, result)
				continue
			}
		}

		preflightInfo := loop.lookupToolInfoForPreflight(callCtx, tc.Name, &toolInfo)
		decision := loop.prepareToolExecution(callCtx, metadata, tc.Name, tc.ID, tc.Args, preflightInfo)
		if !decision.Allow {
			if decision.SoftEmpty {
				applySoftEmptyPreflightResult(&result, metadata, decision)
				loop.finishToolExecutionOutcome(metadata, tc.Name, decision.Digest, "")
				result = loop.finalizeSoftEmptyToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, map[string]interface{}{
					"mcp_name":       toolInfo.MCPName,
					"execution_mode": toolInfo.ExecutionMode,
				})
				results[i] = result
				loop.agent.runPostToolUseHooks(ctx, sessionID, result)
				continue
			}
			result.Error = decision.Error
			loop.emitToolDenied(sessionID, tc, step, traceID, "tool_preflight", result.Error, metadata)
			loop.finishToolExecutionOutcome(metadata, tc.Name, decision.Digest, result.Error)
			result = loop.finalizeDeniedToolResult(ctx, gateway, sessionID, tc, step, traceID, result, metadata, map[string]interface{}{
				"mcp_name":       toolInfo.MCPName,
				"execution_mode": toolInfo.ExecutionMode,
			})
			results[i] = result
			loop.agent.runPostToolUseHooks(ctx, sessionID, result)
			continue
		}

		// 调用工具
		if checkpointMgr != nil && (runtimepolicy.IsWriteLikeToolName(tc.Name) || runtimepolicy.IsShellLikeToolName(tc.Name) || runtimepolicy.HasMutationHints(tc.Args)) {
			pending, _ := checkpointMgr.BeforeMutation(ctx, sessionID, tc.Name, tc.ID, tc.Args)
			if pending != nil {
				pending.MessageCount = historyCount
				if checkpointMgr.ConversationSnapshot {
					pending.Conversation = cloneMessages(historySnapshot)
				}
				if pendingCheckpoints == nil {
					pendingCheckpoints = make(map[string]*runtimecheckpoint.PendingCheckpoint, 1)
				}
				pendingCheckpoints[tc.ID] = pending
			}
		}
		var (
			rawOutput interface{}
			rawMeta   map[string]interface{}
		)
		if caller, ok := loop.agent.mcpManager.(richToolCaller); ok {
			rawOutput, rawMeta, err = caller.CallToolWithMeta(callCtx, toolInfo.MCPName, tc.Name, tc.Args)
		} else {
			rawOutput, err = loop.agent.mcpManager.CallTool(callCtx, toolInfo.MCPName, tc.Name, tc.Args)
		}
		recordToolExecutionOutcome(&result, metadata, rawOutput, rawMeta, err)
		loop.finishToolExecutionOutcome(metadata, tc.Name, decision.Digest, result.Error)

		envelope, gatewayErr := gateway.Process(ctx, newRawToolResult(sessionID, tc, step, result.Output, result.Error, metadata))
		if gatewayErr != nil && envelope != nil {
			envelope.Metadata["gateway_error"] = gatewayErr.Error()
		}
		result.Envelope = envelope
		loop.emitRuntimeEvent("tool.completed", sessionID, tc.Name, toolCompletedEventPayload(result, step, traceID, map[string]interface{}{
			"awaiting_model": i == len(toolCalls)-1 && hasRemainingStepBudget(loop.config.MaxSteps, step),
		}))
		if pendingCheckpoints != nil {
			if pending := pendingCheckpoints[tc.ID]; pending != nil {
				meta := map[string]interface{}{}
				for key, value := range metadata {
					meta[key] = value
				}
				if result.Envelope != nil && len(result.Envelope.Metadata) > 0 {
					for key, value := range result.Envelope.Metadata {
						meta[key] = value
					}
				}
				checkpointID, checkpointErr := checkpointMgr.AfterMutation(ctx, pending, meta, result.Error)
				if checkpointID != "" {
					if hookMgr := loop.agent.GetHookManager(); hookMgr != nil {
						payload := map[string]interface{}{
							"session_id":    sessionID,
							"tool_name":     tc.Name,
							"tool_call_id":  tc.ID,
							"checkpoint_id": checkpointID,
							"trace_id":      traceID,
						}
						if checkpointErr != nil {
							payload["error"] = checkpointErr.Error()
						}
						hookMgr.DispatchAsync(ctx, runtimehooks.EventCheckpointCreated, payload)
					}
				}
				delete(pendingCheckpoints, tc.ID)
			}
		}
		loop.emitToolReduced(sessionID, tc, step, traceID, result, map[string]interface{}{
			"mcp_name":       toolInfo.MCPName,
			"execution_mode": toolInfo.ExecutionMode,
		})
		loop.observeToolResult(ctx, sessionID, tc, result)
		results[i] = result
		loop.agent.runPostToolUseHooks(ctx, sessionID, result)
	}

	loop.resetMalformedToolCallRecoveriesOnSuccess(toolCalls, results)
	loop.resetReadOnlyDenyStreakOnSuccess(toolCalls, results)
	loop.resetSurfaceMismatchStreakOnSuccess(toolCalls, results)
	loop.recordMemoryReadIDs(results)
	return results, nil
}

// observeChildWaitResults records delivery of settled child results without
// changing the parent's execution mode. A child finishing does not imply that
// the parent has finished review, integration, verification or further work.
func (loop *ReActLoop) observeChildWaitResults(ctx context.Context, traceID, sessionID string, results []toolExecutionResult) error {
	if loop == nil {
		return nil
	}
	for _, result := range results {
		if result.Error != "" || !toolregistry.IsSpellingOf(toolbroker.ToolSubagentWait, result.Call.Name) {
			continue
		}
		wait, ok := synthesisWaitResult(result.Output)
		if !ok || wait == nil {
			continue
		}
		// Normalize legacy finalization_required results too: they are data,
		// never authority to deny tools or terminate the parent.
		wait = toolbroker.AttachSynthesisPacket(wait)
		if !wait.ChildrenSettled {
			continue
		}
		packet := wait.Synthesis
		if packet == nil {
			continue
		}
		consumption, markErr := loop.markTurnResultsConsumed(ctx, sessionID)
		payload := map[string]interface{}{
			"trace_id":                   traceID,
			"batch_id":                   packet.BatchID,
			"task_count":                 packet.TaskCount,
			"completion_order":           append([]string(nil), packet.CompletionOrder...),
			"next_action":                toolbroker.ContinueParentWorkNextAction,
			"results_consumed":           consumption == turnResultsConsumptionMarked,
			"results_consumption_status": string(consumption),
		}
		if markErr != nil {
			payload["results_consumption_error"] = markErr.Error()
			loop.emitRuntimeEvent("tool_loop.child_results_consumption_failed", sessionID, result.Call.Name, payload)
		}
		loop.emitRuntimeEvent("tool_loop.child_results_received", sessionID, result.Call.Name, payload)
		return markErr
	}
	// A settlement packet is not the only way child results reach the parent
	// context: a poll (subagent_events), a single result read, or a task
	// inspection expose exactly the same output. Before this branch only the
	// wait packet wrote the durable receipt, so a parent that read its child
	// with subagent_events and then ended its turn looked like it never saw the
	// results and was reparked until the retry budget ran out.
	for _, result := range results {
		if result.Error != "" || !isChildResultReadTool(result.Call.Name) {
			continue
		}
		consumption, markErr := loop.markTurnResultsConsumedIfSettled(ctx, sessionID)
		payload := map[string]interface{}{
			"trace_id":                   traceID,
			"next_action":                toolbroker.ContinueParentWorkNextAction,
			"results_consumed":           consumption == turnResultsConsumptionMarked,
			"results_consumption_status": string(consumption),
			"consumption_source":         "child_result_read",
		}
		if markErr != nil {
			payload["results_consumption_error"] = markErr.Error()
			loop.emitRuntimeEvent("tool_loop.child_results_consumption_failed", sessionID, result.Call.Name, payload)
		}
		loop.emitRuntimeEvent("tool_loop.child_results_received", sessionID, result.Call.Name, payload)
		return markErr
	}
	return nil
}

// isChildResultReadTool reports whether a successful call returned child agent
// output to the parent. Status/list style tools stay out: their payload is
// control-plane state, not the result the synthesis gate protects.
func isChildResultReadTool(name string) bool {
	switch {
	case toolregistry.IsSpellingOf(toolbroker.ToolSubagentEvents, name):
		return true
	case toolregistry.IsSpellingOf(toolbroker.ToolReadAgentResult, name):
		return true
	case toolregistry.IsSpellingOf(toolbroker.ToolSubagentInspectTask, name):
		return true
	}
	return false
}

type turnResultsConsumptionStatus string

const (
	turnResultsConsumptionNotApplicable turnResultsConsumptionStatus = "not_applicable"
	turnResultsConsumptionMarked        turnResultsConsumptionStatus = "marked"
	turnResultsConsumptionStale         turnResultsConsumptionStatus = "stale"
	turnResultsConsumptionUnavailable   turnResultsConsumptionStatus = "unavailable"
	turnResultsConsumptionFailed        turnResultsConsumptionStatus = "failed"
	// turnResultsConsumptionPending means the parent read child output while the
	// parked turn still owns a non-terminal obligation. That is progress, not a
	// settlement: the gate stays closed until the strict join is terminal.
	turnResultsConsumptionPending turnResultsConsumptionStatus = "pending"
)

// markTurnResultsConsumedIfSettled records the receipt for a child-result read
// only when every obligation of the parked turn is terminal. Reading a running
// child's events must not let the parent close the settlement before the final
// output exists.
func (loop *ReActLoop) markTurnResultsConsumedIfSettled(ctx context.Context, sessionID string) (turnResultsConsumptionStatus, error) {
	if loop == nil || loop.agent == nil {
		return turnResultsConsumptionNotApplicable, nil
	}
	coordinator := loop.agent.GetSubagentBatchCoordinator()
	if coordinator == nil {
		return turnResultsConsumptionNotApplicable, nil
	}
	store := coordinator.Store()
	if store == nil || !store.IsDurable() {
		return turnResultsConsumptionNotApplicable, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID := strings.TrimSpace(loop.turnID)
	if turnID == "" {
		turnID = strings.TrimSpace(TurnIDFromContext(ctx))
	}
	if sessionID == "" || turnID == "" {
		return turnResultsConsumptionUnavailable, fmt.Errorf("cannot mark turn results consumed without session and turn identity")
	}
	record, found, err := store.GetTurnSuspension(ctx, sessionID, turnID)
	if err != nil {
		return turnResultsConsumptionFailed, fmt.Errorf("read parked turn before checking child result reads (%s/%s): %w", sessionID, turnID, err)
	}
	if !found || record == nil {
		return turnResultsConsumptionNotApplicable, nil
	}
	if record.ResultsConsumed {
		return turnResultsConsumptionMarked, nil
	}
	settled, err := subagentbatch.TurnObligationsSettledWithResolvers(ctx, store, record, loop.obligationResolvers())
	if err != nil {
		return turnResultsConsumptionFailed, fmt.Errorf("join turn obligations for child result read (%s/%s): %w", sessionID, turnID, err)
	}
	if !settled {
		return turnResultsConsumptionPending, nil
	}
	return loop.markTurnResultsConsumed(ctx, sessionID)
}

// markTurnResultsConsumed records that child results reached the parent's
// context. It does not mean the parent's work is done. A later run-end
// settlement checks this durable flag before clearing the parked record.
// Durable stores must support the marker and both identities must be known;
// absence/failure is never reported as a successful receipt.
func (loop *ReActLoop) markTurnResultsConsumed(ctx context.Context, sessionID string) (turnResultsConsumptionStatus, error) {
	if loop == nil || loop.agent == nil {
		return turnResultsConsumptionNotApplicable, nil
	}
	coordinator := loop.agent.GetSubagentBatchCoordinator()
	if coordinator == nil {
		return turnResultsConsumptionNotApplicable, nil
	}
	store := coordinator.Store()
	if store == nil || !store.IsDurable() {
		return turnResultsConsumptionNotApplicable, nil
	}
	marker, ok := store.(subagentbatch.TurnResultsConsumptionCASStore)
	if !ok || marker == nil {
		return turnResultsConsumptionUnavailable, fmt.Errorf("durable batch store does not support identity-fenced turn result consumption receipts")
	}
	turnID := strings.TrimSpace(loop.turnID)
	if turnID == "" {
		turnID = strings.TrimSpace(TurnIDFromContext(ctx))
	}
	episodeID := strings.TrimSpace(loop.episodeID)
	if episodeID == "" {
		episodeID = strings.TrimSpace(EpisodeIDFromContext(ctx))
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || turnID == "" || episodeID == "" {
		return turnResultsConsumptionUnavailable, fmt.Errorf("cannot mark turn results consumed without session, turn and episode identity")
	}
	baseCtx := ctx
	if baseCtx == nil || baseCtx.Err() != nil {
		baseCtx = context.Background()
	}
	markCtx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
	defer cancel()
	record, ok, err := store.GetTurnSuspension(markCtx, sessionID, turnID)
	if err != nil {
		return turnResultsConsumptionFailed, fmt.Errorf("read parked turn before marking results consumed (%s/%s): %w", sessionID, turnID, err)
	}
	if !ok || record == nil || strings.TrimSpace(record.EpisodeID) != episodeID || record.ParkedAt.IsZero() {
		// A completion packet from a superseded/cleared park must not mutate a
		// newer suspension that happens to reuse the same turn id.
		return turnResultsConsumptionStale, nil
	}
	if record.ResultsConsumed {
		// Duplicate delivery for the same exact snapshot is idempotent. Keep
		// checking identity before this branch so a stale receipt cannot be
		// mistaken for confirmation of a replacement suspension.
		return turnResultsConsumptionMarked, nil
	}
	matched, err := marker.MarkTurnResultsConsumedIfMatch(
		markCtx, sessionID, turnID, episodeID, record.ParkedAt, record.Epoch,
	)
	if err != nil {
		return turnResultsConsumptionFailed, fmt.Errorf("mark turn results consumed (%s/%s): %w", sessionID, turnID, err)
	}
	if !matched {
		return turnResultsConsumptionStale, nil
	}
	return turnResultsConsumptionMarked, nil
}

func synthesisWaitResult(output interface{}) (*toolbroker.AgentWaitResult, bool) {
	switch value := output.(type) {
	case *toolbroker.AgentWaitResult:
		return value, value != nil
	case toolbroker.AgentWaitResult:
		return &value, true
	}
	var encoded []byte
	switch value := output.(type) {
	case string:
		if strings.TrimSpace(value) == "" {
			return nil, false
		}
		encoded = []byte(value)
	default:
		data, err := json.Marshal(value)
		if err != nil {
			return nil, false
		}
		encoded = data
	}
	var wait toolbroker.AgentWaitResult
	if err := json.Unmarshal(encoded, &wait); err != nil {
		return nil, false
	}
	return &wait, true
}

// finalizeDeniedToolResult runs gateway reduction for a denied/failed-before-exec
// tool call and emits tool.completed so chat-log / offline analyzers see the same
// disposition contract as successful executions (ok/outcome/next_action/...).
// tool.denied remains the policy-specific signal; tool.completed is the durable
// result record used by LogToolResult.
func (loop *ReActLoop) finalizeDeniedToolResult(ctx context.Context, gateway *output.Gateway, sessionID string, tc types.ToolCall, step int, traceID string, result toolExecutionResult, metadata map[string]interface{}, reducedExtra map[string]interface{}) toolExecutionResult {
	if loop == nil {
		return result
	}
	metadata = loop.enrichDeniedToolMetadata(metadata, result.Error)
	// M3：只读拒绝的模型可见文本升级为「原因+规则+修复」，让 LLM 明白是哪个边界
	// 规则被触犯、下一步该怎么解决，而不是面对一段底层策略字符串继续盲试。非只读
	// 拒绝仍原样透传（向后兼容，不改变其他策略语义）。
	content := renderDenialGuidance(tc.Name, result.Error)
	if loop.readOnlyDenyStreak >= ReadOnlyDenyEscalateThreshold && classifyDeniedPolicy(result.Error) == "read_only" {
		content += "\n" + readOnlyDenyEscalationAdvisory(loop.readOnlyDenyStreak)
	}
	if surfaceMismatch, _ := reducedExtra["surface_mismatch"].(bool); surfaceMismatch && loop.surfaceMismatchStreak >= SurfaceMismatchEscalateThreshold {
		content += "\n" + surfaceMismatchEscalationAdvisory(loop.surfaceMismatchStreak)
	}
	envelope, gatewayErr := gateway.Process(ctx, newRawToolResult(sessionID, tc, step, result.Output, content, metadata))
	if gatewayErr != nil && envelope != nil {
		envelope.Metadata["gateway_error"] = gatewayErr.Error()
	}
	result.Envelope = envelope
	if loop.agent != nil {
		loop.emitRuntimeEvent("tool.completed", sessionID, tc.Name, toolCompletedEventPayload(result, step, traceID, map[string]interface{}{
			"awaiting_model": false,
			"denied":         true,
		}))
	}
	loop.emitToolReduced(sessionID, tc, step, traceID, result, reducedExtra)
	return result
}

// finalizeSoftEmptyToolResult reduces an empty-replay short-circuit as a successful
// empty disposition (not a hard deny). Skips tool.denied; still emits tool.completed.
func (loop *ReActLoop) finalizeSoftEmptyToolResult(ctx context.Context, gateway *output.Gateway, sessionID string, tc types.ToolCall, step int, traceID string, result toolExecutionResult, metadata map[string]interface{}, reducedExtra map[string]interface{}) toolExecutionResult {
	if loop == nil {
		return result
	}
	envelope, gatewayErr := gateway.Process(ctx, newRawToolResult(sessionID, tc, step, result.Output, result.Error, metadata))
	if gatewayErr != nil && envelope != nil {
		envelope.Metadata["gateway_error"] = gatewayErr.Error()
	}
	result.Envelope = envelope
	if loop.agent != nil {
		loop.emitRuntimeEvent("tool.completed", sessionID, tc.Name, toolCompletedEventPayload(result, step, traceID, map[string]interface{}{
			"awaiting_model": false,
			"empty_replay":   true,
		}))
	}
	if reducedExtra == nil {
		reducedExtra = map[string]interface{}{}
	}
	reducedExtra["empty_replay"] = true
	loop.emitToolReduced(sessionID, tc, step, traceID, result, reducedExtra)
	return result
}

func (loop *ReActLoop) emitToolDenied(sessionID string, tc types.ToolCall, step int, traceID, policy, reason string, extra map[string]interface{}) {
	if loop == nil || loop.agent == nil {
		return
	}
	policyStage := policy
	errorCode := errors.ErrAgentPermission
	readOnlyDenied := policy == "read_only" || strings.Contains(strings.ToLower(reason), "read-only policy")
	if readOnlyDenied {
		errorCode = errors.ErrAgentReadOnly
		policy = "read_only"
	}
	payload := map[string]interface{}{
		"tool_call_id": tc.ID,
		"step":         step,
		"policy":       policy,
		"reason":       reason,
		"trace_id":     traceID,
		"error_code":   string(errorCode),
	}
	diagnostic := toolresult.Diagnose(tc.Name, tc.ID, reason, map[string]interface{}{
		"error_code": string(errorCode),
	})
	payload["ok"] = diagnostic.OK
	payload["retryable"] = diagnostic.Retryable
	payload["next_action"] = diagnostic.NextAction
	if readOnlyDenied {
		payload["policy_source"] = loop.readOnlyPolicySource()
		payload["overridable"] = false
		if policyStage != "" && policyStage != policy {
			payload["policy_stage"] = policyStage
		}
	}
	// Denies are always failed dispositions for offline efficiency scoring.
	payload[toolresult.MetadataOutcomeKey] = toolresult.OutcomeFailed
	for key, value := range extra {
		if key == "" {
			continue
		}
		payload[key] = value
	}
	if readOnlyDenied {
		// M6：连续只读拒绝计数。达到 Escalate 阈值时向事件总线发 subagent.requires_write
		// （父会话据此选择重派 read_only=false 或接受只读报告），把无限试错变成一次
		// 明确的上浮决策。循环内工具执行是串行的，普通 int 无数据竞争。
		loop.readOnlyDenyStreak++
		if !loop.readOnlyDenyEscalationSent && loop.readOnlyDenyStreak == ReadOnlyDenyEscalateThreshold {
			loop.readOnlyDenyEscalationSent = true
			loop.emitRuntimeEvent("subagent.requires_write", sessionID, tc.Name, map[string]interface{}{
				"trace_id":        traceID,
				"step":            step,
				"tool":            tc.Name,
				"deny_streak":     loop.readOnlyDenyStreak,
				"policy_source":   loop.readOnlyPolicySource(),
				"advisory":        readOnlyDenyEscalationAdvisory(loop.readOnlyDenyStreak),
				"escalate_after":  ReadOnlyDenyEscalateThreshold,
				"hard_stop_after": ReadOnlyDenyHardStopThreshold,
			})
		}
		// Tool/preflight metadata is untrusted diagnostic context. Reassert the
		// hard-boundary fields after merging it so a generic permission stamp
		// cannot make read_only appear approval-overridable.
		payload["policy"] = "read_only"
		payload["error_code"] = string(errors.ErrAgentReadOnly)
		payload["retryable"] = false
		payload["next_action"] = diagnostic.NextAction
		payload["policy_source"] = loop.readOnlyPolicySource()
		payload["overridable"] = false
	}
	if surfaceMismatch, _ := extra["surface_mismatch"].(bool); surfaceMismatch {
		loop.surfaceMismatchStreak++
		loop.surfaceMismatchCount++
		payload["surface_mismatch"] = true
		payload["surface_mismatch_streak"] = loop.surfaceMismatchStreak
		payload["retryable"] = false
		if !loop.surfaceMismatchEscalationSent && loop.surfaceMismatchStreak == SurfaceMismatchEscalateThreshold {
			loop.surfaceMismatchEscalationSent = true
			loop.emitRuntimeEvent("tool.surface_mismatch", sessionID, tc.Name, map[string]interface{}{
				"trace_id":        traceID,
				"step":            step,
				"tool":            tc.Name,
				"streak":          loop.surfaceMismatchStreak,
				"advisory":        surfaceMismatchEscalationAdvisory(loop.surfaceMismatchStreak),
				"escalate_after":  SurfaceMismatchEscalateThreshold,
				"hard_stop_after": SurfaceMismatchHardStopThreshold,
			})
		}
	}
	loop.emitRuntimeEvent("tool.denied", sessionID, tc.Name, payload)
}

func (loop *ReActLoop) enrichDeniedToolMetadata(metadata map[string]interface{}, reason string) map[string]interface{} {
	if classifyDeniedPolicy(reason) != "read_only" {
		return metadata
	}
	enriched := cloneInterfaceMap(metadata)
	if enriched == nil {
		enriched = make(map[string]interface{})
	}
	diagnostic := toolresult.Diagnose("", "", reason, map[string]interface{}{
		toolresult.MetadataErrorCodeKey: string(errors.ErrAgentReadOnly),
	})
	enriched[toolresult.MetadataErrorCodeKey] = string(errors.ErrAgentReadOnly)
	enriched[toolresult.MetadataRetryableKey] = false
	enriched[toolresult.MetadataNextActionKey] = diagnostic.NextAction
	enriched[toolresult.MetadataPolicyKey] = "read_only"
	enriched[toolresult.MetadataPolicySource] = loop.readOnlyPolicySource()
	enriched[toolresult.MetadataOverridable] = false
	enriched[toolresult.MetadataOutcomeKey] = toolresult.OutcomeFailed
	return enriched
}

func (loop *ReActLoop) readOnlyPolicySource() string {
	if loop != nil && loop.agent != nil {
		if config := loop.agent.GetConfig(); config != nil && config.Options != nil {
			if source := strings.TrimSpace(fmt.Sprint(config.Options["read_only_source"])); source != "" && source != "<nil>" {
				return source
			}
		}
	}
	return "tool_execution_policy"
}

func (loop *ReActLoop) emitToolReduced(sessionID string, tc types.ToolCall, step int, traceID string, result toolExecutionResult, extra map[string]interface{}) {
	if loop == nil || loop.agent == nil {
		return
	}
	payload := map[string]interface{}{
		"tool_call_id": tc.ID,
		"step":         step,
		"error":        result.Error,
		"ok":           strings.TrimSpace(result.Error) == "",
		"trace_id":     traceID,
	}
	if result.Envelope != nil {
		for _, key := range []string{
			"error_code",
			"retryable",
			"next_action",
			toolresult.MetadataPolicyKey,
			toolresult.MetadataPolicySource,
			toolresult.MetadataOverridable,
			"ok",
			toolresult.MetadataOutcomeKey,
			toolresult.MetadataEmptyResultKey,
			toolresult.MetadataPartialFailureKey,
		} {
			if value, ok := result.Envelope.Metadata[key]; ok {
				payload[key] = value
			}
		}
		if reducer, ok := result.Envelope.Metadata["reducer"]; ok {
			payload["reducer"] = reducer
		}
		if count := len(result.Envelope.ArtifactIDs); count > 0 {
			payload["artifact_ref_count"] = count
		}
	}
	for key, value := range extra {
		if key == "" {
			continue
		}
		payload[key] = value
	}
	loop.emitRuntimeEvent("tool.reduced", sessionID, tc.Name, payload)
}

// emitAggregatedRetryReport 把本次 run 聚合的 UPSTREAM_INVALID_RESPONSE 计数
// 一次性上报（PR-4 §6.4 第 5 条）。返回是否真的上报：没有聚合内容时保持静默，
// 宿主因此不会看到空的 warn 行。提取成方法是为了让"run 退出即汇总"这条契约
// 能被直接回归——defer 里的内联调用点无法单独构造。
func (loop *ReActLoop) emitAggregatedRetryReport(sessionID, traceID string, step int, breaker *PromptCacheBreaker) bool {
	aggregate, ok := breaker.FlushAggregated()
	if !ok {
		return false
	}
	payload := map[string]interface{}{
		"trace_id":                 strings.TrimSpace(traceID),
		"step":                     step,
		"severity":                 "warn",
		"error_code":               aggregate.ErrorCode,
		"count":                    aggregate.Count,
		"prompt_fingerprint_count": len(aggregate.Fingerprints),
	}
	if len(aggregate.Fingerprints) > 0 {
		payload["prompt_fingerprints"] = aggregate.Fingerprints
	}
	loop.emitRuntimeEvent("llm.retry.aggregated", sessionID, "", payload)
	return true
}

func (loop *ReActLoop) runtimeRetryEventReporter(traceID, sessionID, turnID string, step int, req *llm.LLMRequest, breaker *PromptCacheBreaker) llm.RetryEventReporter {
	if loop == nil || loop.agent == nil {
		return nil
	}
	requestProvider := ""
	requestModel := ""
	if req != nil {
		requestProvider = strings.TrimSpace(req.Provider)
		requestModel = strings.TrimSpace(req.Model)
	}
	return func(event llm.RetryEvent) {
		// Every retry is a new rendering attempt. The previous attempt may have
		// emitted a partial assistant/reasoning stream under the same request and
		// stream identity; tell renderers to discard that partial stream before
		// the next attempt starts. Emit this control event before the status-line
		// aggregation gate: the first retry may still be shown, while identical
		// UPSTREAM_INVALID_RESPONSE retries are intentionally suppressed from the
		// status line but must still reset the transcript.
		loop.emitAssistantStreamResetEvent(traceID, sessionID, turnID, step, req, event)
		// PR-4 §6.4 第 5 条：UPSTREAM_INVALID_RESPONSE 不逐条外发。首次保留一条
		// （状态行仍能显示"正在重试"），其后同类只在熔断器里计数，run 结束由
		// llm.retry.aggregated 一次性上报（现场 6 次刷屏 → 1 条首次 + 1 条汇总）。
		if suppress, _ := breaker.AggregateRetryError(promptFingerprintFromRequest(req), event.ErrorCode); suppress {
			return
		}
		payload := map[string]interface{}{
			"trace_id": traceID,
			"step":     step,
			"source":   strings.TrimSpace(event.Source),
		}
		if provider := firstNonEmptyTrimmed(event.Provider, requestProvider); provider != "" {
			payload["provider"] = provider
		}
		if protocol := strings.TrimSpace(event.Protocol); protocol != "" {
			payload["protocol"] = protocol
		}
		if model := firstNonEmptyTrimmed(event.Model, requestModel); model != "" {
			payload["model"] = model
		}
		if event.Attempt > 0 {
			payload["attempt"] = event.Attempt
		}
		if event.MaxAttempts > 0 {
			payload["max_attempts"] = event.MaxAttempts
		}
		if reason := strings.TrimSpace(event.RetryReason); reason != "" {
			payload["retry_reason"] = reason
		}
		if event.RetryDelayMS > 0 {
			payload["retry_delay_ms"] = event.RetryDelayMS
		}
		if errText := strings.TrimSpace(event.Error); errText != "" {
			payload["error"] = errText
		}
		if errorCode := strings.TrimSpace(event.ErrorCode); errorCode != "" {
			payload["error_code"] = errorCode
		}
		// 指纹让"同一条 prompt 反复失败"在事件流里可归因；聚合上报用的是同一个键。
		if fingerprint := promptFingerprintFromRequest(req); fingerprint != "" {
			payload["prompt_fingerprint"] = fingerprint
		}
		// Partial-output replay: the failed streaming attempt already emitted
		// user-visible content; the retry regenerates the full response.
		if event.PartialOutput {
			payload["partial_output"] = true
		}
		for key, value := range map[string]string{
			"logical_turn_id":     event.LogicalTurnID,
			"llm_request_id":      event.LLMRequestID,
			"retry_attempt_id":    event.RetryAttemptID,
			"provider_request_id": event.ProviderRequestID,
			"stream_id":           event.StreamID,
		} {
			if value = strings.TrimSpace(value); value != "" {
				payload[key] = value
			}
		}
		loop.emitRuntimeEvent("llm.retry", sessionID, "", payload)
	}
}

// emitAssistantStreamResetEvent publishes the protocol-level retry boundary
// consumed by transcript encoders. Retry events are synchronous with respect to
// the provider loop: this event is published before prepareRetry waits and
// before the next attempt can emit any delta, so consumers can safely drop the
// previous attempt's non-terminal cells.
func (loop *ReActLoop) emitAssistantStreamResetEvent(traceID, sessionID, turnID string, step int, req *llm.LLMRequest, event llm.RetryEvent) {
	if loop == nil || loop.agent == nil {
		return
	}
	payload := map[string]interface{}{
		"trace_id":            traceID,
		"turn_id":             strings.TrimSpace(turnID),
		"step":                step,
		"source":              strings.TrimSpace(event.Source),
		"logical_turn_id":     strings.TrimSpace(event.LogicalTurnID),
		"llm_request_id":      strings.TrimSpace(event.LLMRequestID),
		"retry_attempt_id":    strings.TrimSpace(event.RetryAttemptID),
		"provider_request_id": strings.TrimSpace(event.ProviderRequestID),
		"stream_id":           strings.TrimSpace(event.StreamID),
		"retry_reason":        strings.TrimSpace(event.RetryReason),
		"error_code":          strings.TrimSpace(event.ErrorCode),
		"partial_output":      event.PartialOutput,
	}
	if event.Attempt > 0 {
		payload["attempt"] = event.Attempt
	}
	if event.MaxAttempts > 0 {
		payload["max_attempts"] = event.MaxAttempts
	}
	if req != nil {
		if provider := firstNonEmptyTrimmed(event.Provider, req.Provider); provider != "" {
			payload["provider"] = provider
		}
		if model := firstNonEmptyTrimmed(event.Model, req.Model); model != "" {
			payload["model"] = model
		}
	}
	for key, value := range payload {
		if text, ok := value.(string); ok && text == "" {
			delete(payload, key)
		}
	}
	loop.emitRuntimeEvent(events.EventAssistantStreamReset, sessionID, "", payload)
	if loop.config != nil && loop.config.StreamSink != nil {
		streamID := strings.TrimSpace(event.StreamID)
		if streamID == "" {
			streamID = strings.TrimSpace(event.LLMRequestID)
		}
		loop.config.StreamSink(llm.StreamChunk{
			Type:     llm.EventTypeReset,
			StreamID: streamID,
			TurnID:   strings.TrimSpace(turnID),
			Step:     step,
			Metadata: map[string]interface{}{
				"reason":       "retry_reset",
				"retry_reason": strings.TrimSpace(event.RetryReason),
				"attempt":      event.Attempt,
				"max_attempts": event.MaxAttempts,
			},
		})
	}
}

func toolRequestedEventSourcePayload(agent *Agent, toolName string) map[string]interface{} {
	source := resolveToolSourceForRequest(agent, toolName)
	if source == "" {
		return nil
	}
	return map[string]interface{}{
		toolresult.SourceKey: source,
	}
}

func firstNonEmptyTrimmed(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func resolveToolSourceForRequest(agent *Agent, toolName string) string {
	toolName = strings.TrimSpace(toolName)
	if toolName == "" {
		return ""
	}
	if toolName == "list_mcp_resources" {
		return toolresult.SourceMeta
	}
	if agent != nil {
		if broker := agent.GetToolBroker(); broker != nil && broker.IsBrokerTool(toolName) {
			return toolresult.SourceBroker
		}
		if resolver, ok := agent.mcpManager.(toolSourceResolver); ok {
			if source := toolresult.NormalizeSource(resolver.ResolveToolSource(toolName)); source != "" {
				return source
			}
		}
		if agent.mcpManager != nil {
			if info, err := agent.mcpManager.FindTool(toolName); err == nil {
				if strings.TrimSpace(info.MCPName) != "" {
					return toolresult.SourceMCP
				}
				return toolresult.SourceToolkit
			}
		}
	}
	return ""
}

func classifyDeniedPolicy(reason string) string {
	lower := strings.ToLower(strings.TrimSpace(reason))
	switch {
	case strings.Contains(lower, "sandbox"):
		return "sandbox"
	case strings.Contains(lower, "read-only"):
		return "read_only"
	case strings.Contains(lower, "untrusted"):
		return "trust_level"
	case strings.Contains(lower, "remote mcp"):
		return "execution_mode"
	case strings.Contains(lower, "not allowed"):
		return "allowlist"
	default:
		return "tool_policy"
	}
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func setLLMFailureDiagnostic(result *Result, err error) {
	if result == nil || err == nil {
		return
	}
	diagnostic := llm.DiagnoseFailure(err)
	result.Failure = &diagnostic
}

// observe 观察阶段：记录执行结果
func (loop *ReActLoop) observe(ctx context.Context, toolResults []toolExecutionResult, observations []types.Observation, step int) []types.Observation {

	for i, result := range toolResults {
		toolName := result.Call.Name
		if toolName == "" {
			toolName = fmt.Sprintf("tool_%d", i)
		}

		obs := types.NewObservation(fmt.Sprintf("step_%d_tool_%d", step, i), toolName)
		obs.WithInput(result.Call.Args)

		if result.Envelope != nil {
			for _, key := range []string{
				"ok",
				"error_code",
				"retryable",
				"next_action",
				toolresult.MetadataOutcomeKey,
				toolresult.MetadataEmptyResultKey,
				toolresult.MetadataPartialFailureKey,
			} {
				if value, ok := result.Envelope.Metadata[key]; ok {
					obs.WithMetric(key, value)
				}
			}
			obs.WithOutput(result.Envelope.Render())
			if reducer, ok := result.Envelope.Metadata["reducer"]; ok {
				obs.WithMetric("reducer", reducer)
			}
			if rawBytes, ok := result.Envelope.Metadata["raw_bytes"]; ok {
				obs.WithMetric("raw_bytes", rawBytes)
			}
			if len(result.Envelope.ArtifactIDs) > 0 {
				obs.WithMetric("artifact_refs", result.Envelope.ArtifactIDs)
			}
			if subagentCount, ok := result.Envelope.Metadata["subagent_count"]; ok {
				obs.WithMetric("subagent_count", subagentCount)
			}
			if subagentBatchID, ok := result.Envelope.Metadata["subagent_batch_id"]; ok {
				obs.WithMetric("subagent_batch_id", subagentBatchID)
			}
			if subagentReports, ok := result.Envelope.Metadata["subagent_reports"]; ok {
				obs.WithMetric("subagent_reports", subagentReports)
			}
			if toolMetadata, ok := result.Envelope.Metadata["tool_metadata"]; ok {
				obs.WithMetric("tool_metadata", toolMetadata)
			}
		}

		if result.Error != "" {
			obs.MarkFailure(result.Error)
		} else {
			obs.MarkSuccess()
		}

		observations = append(observations, *obs)
	}

	return observations
}

// getAvailableTools 获取可用工具列表
func (loop *ReActLoop) getAvailableTools(ctx context.Context, goal string, toolWhitelist []string) ([]types.ToolDefinition, error) {
	tools, _, _, err := loop.resolveAvailableTools(ctx, goal, toolWhitelist)
	return tools, err
}

func (loop *ReActLoop) resolveAvailableTools(ctx context.Context, goal string, toolWhitelist []string) ([]types.ToolDefinition, bool, []string, error) {
	if snapshot, ok := TurnToolSurfaceSnapshotFromContext(ctx); ok && snapshot != nil {
		tools, cached, err := snapshot.LoadTurnToolSurface(ctx)
		if err != nil {
			return nil, false, nil, err
		}
		if cached {
			stable, refreshable := sessionStableToolSurfaceState(snapshot)
			if stable && refreshable && len(toolWhitelist) == 0 && loop.shouldRefreshStableToolSurface(tools) {
				expanded, _, expandErr := loop.computeAvailableTools(ctx, goal, toolWhitelist, false)
				if expandErr != nil {
					return nil, false, nil, expandErr
				}
				if toolSurfaceAddsCapabilities(tools, expanded) {
					return expanded, false, nil, nil
				}
			}
			return cloneToolDefinitions(tools), true, nil, nil
		}

		stable, _ := sessionStableToolSurfaceState(snapshot)
		tools, filtered, err := loop.computeAvailableTools(ctx, goal, toolWhitelist, !stable)
		return tools, false, filtered, err
	}
	tools, filtered, err := loop.computeAvailableTools(ctx, goal, toolWhitelist, true)
	return tools, false, filtered, err
}

func (loop *ReActLoop) computeAvailableTools(ctx context.Context, goal string, toolWhitelist []string, allowSimpleGoalProjection bool) ([]types.ToolDefinition, []string, error) {
	tools := make([]types.ToolDefinition, 0, 8)
	seen := make(map[string]bool)

	if loop.agent.mcpManager != nil {
		for _, mt := range loop.agent.mcpManager.ListTools() {
			if !whitelistAdmits(toolWhitelist, mt.Name) {
				continue
			}
			if seen[mt.Name] {
				continue
			}
			seen[mt.Name] = true
			definition := types.ToolDefinition{
				Name:        mt.Name,
				Description: mt.Description,
				Parameters:  normalizeToolParameters(mt.InputSchema),
				Metadata:    cloneInterfaceMap(mt.Metadata),
			}
			if source := resolveToolSourceForRequest(loop.agent, mt.Name); source != "" {
				if definition.Metadata == nil {
					definition.Metadata = map[string]interface{}{}
				}
				definition.Metadata[toolresult.SourceKey] = source
			}
			if strings.TrimSpace(mt.MCPName) != "" {
				if definition.Metadata == nil {
					definition.Metadata = map[string]interface{}{}
				}
				definition.Metadata["mcp_name"] = mt.MCPName
			}
			tools = append(tools, definition)
		}
	}

	if scheduler := loop.agent.GetSubagentScheduler(); scheduler != nil {
		if shouldExposeSpawnSubagents(loop.agent, toolWhitelist) {
			definition := spawnSubagentsToolDefinition(loop.agent.SupportsSuspension(), loop.agent.AgentDefinitionsSummary(), loop.agent.spawnSchemaCapabilities())
			if !seen[definition.Name] {
				seen[definition.Name] = true
				tools = append(tools, definition)
			}
		}
		// iterate_goal（P2-2'）：G4 默认关 + 显式灰度。懒初始化的 scheduler
		// 恒非 nil，不能当启用信号；只有宿主 SetIterateGoalEnabled(true) 后
		// 工具面才暴露，避免预算敏感场景（长会话压缩轨迹）被额外 schema 推高。
		if loop.agent.iterateGoalToolEnabled() && whitelistAdmits(toolWhitelist, IterateGoalToolName) {
			definition := IterateGoalToolDefinition()
			if !seen[definition.Name] {
				seen[definition.Name] = true
				tools = append(tools, definition)
			}
		}
	}

	if broker := loop.agent.GetToolBroker(); broker != nil {
		for _, def := range broker.DefinitionsForContext(ctx) {
			if !whitelistAdmits(toolWhitelist, def.Name) {
				continue
			}
			if seen[def.Name] {
				continue
			}
			seen[def.Name] = true
			tools = append(tools, def)
		}
	}

	// The model-visible surface must match the execution policy. Blocked tools
	// (read-only write/background tools, denied names, delegation-blocked spawn
	// tools) are dropped before the request is built: a model that sees a tool
	// in its schema will call it, then fail at execution, burning turns on a
	// boundary it cannot cross.
	// disable_tools 是例外：它只关闭执行与工具选择（metadata + tool_choice=none），
	// 请求目录必须保持冻结，否则空 allowlist 会把 prompt cache 前缀清空。执行侧
	// 仍由同一份策略拦截，不受这里影响。
	var surfaceFilteredTools []string
	if loop.disableToolsRequested() {
		surfaceFilteredTools = nil
	} else {
		tools, surfaceFilteredTools = filterPolicyBlockedToolDefinitions(tools, loop.agent.GetToolExecutionPolicy())
	}
	if policy := loop.agent.GetToolExecutionPolicy(); policy != nil && policy.ReadOnly {
		// M4：只读子代理的 shell 工具 description 动态追加 READ-ONLY MODE 预告，
		// 让模型第一轮就知道 shell 边界（哪些命令允许、写操作出路在哪），而不是
		// 逐个命令试错被硬拒后才在 tool.denied 里看到规则。
		tools = enrichReadOnlyToolDescriptions(tools, policy)
	}

	listCtx := listToolsContextForAgent(ctx, loop.agent, len(tools))
	tools = filterToolDefinitionsByShouldList(tools, listCtx)
	tools = optimizeModelToolSurface(tools)
	// Goal-specific projection is safe only for turn-local snapshots such as a
	// one-shot exec. Session-stable chat snapshots use the task-independent core
	// surface so the first short prompt cannot remove tools needed in later turns.
	// No automatic directory-size projection: every authorized tool (including
	// enabled MCP tools) is listed directly. Tool volume is controlled explicitly
	// via per-tool enable/disable configuration instead of a hidden threshold.
	if allowSimpleGoalProjection && len(toolWhitelist) == 0 {
		projected := projectSimpleGoalToolSurface(goal, tools)
		// 账本仅在投影**实际收缩**目录时置位：词表命中但目录里没有对应工具
		// （projectSimpleGoalToolSurface 原样返回）不算投影，避免误标。
		if len(projected) < len(tools) {
			tools = projected
			loop.lastToolSurfaceProjection.Store("simple_goal")
		} else {
			loop.lastToolSurfaceProjection.Store("")
		}
	} else {
		// 显式禁用投影（actor 稳定面路径）同样清账本：loop 复用跨 turn，
		// 残留的上一次标记会让请求 metadata 误报。
		loop.lastToolSurfaceProjection.Store("")
	}
	// 来源账本（docs/architecture/unified-tool-surface-registry.md §15.4 修订）：
	// 账本**不写入每定义 metadata**——那会增大 json.Marshal 体积，被
	// estimateToolDefinitionTokens 计入，把贴边预算的压缩/preflight 时序推偏
	// （2026-10-14 compaction recovery 测试实测 flaky）。改为请求级汇总：
	// think() 装配处按目录名册写 req.Metadata["tool_surface_sources"]，
	// 定义保持原样（T1/T3 语义不变，账本随请求 metadata 可审计）。
	tools = loop.compactToolSurfaceToBudget(tools)
	sortToolDefinitionsByName(tools)
	return tools, surfaceFilteredTools, nil
}

// toolSurfaceLedger 组装来源账本分类输入：broker 编排面 + goal capability 直配名单
// （当前 goal 经 aicli_goal MCP 包装到达，CapabilityTools 留空 → 按包装层归类；
// 名单入口保留给未来非包装面）。
func (loop *ReActLoop) toolSurfaceLedger() toolsurface.Ledger {
	return toolsurface.Ledger{Broker: loop.agent.GetToolBroker()}
}

func projectSimpleGoalToolSurface(goal string, tools []types.ToolDefinition) []types.ToolDefinition {
	allowed := simpleGoalToolNames(goal)
	if len(allowed) == 0 || len(tools) == 0 {
		return tools
	}
	projected := make([]types.ToolDefinition, 0, len(allowed))
	for _, definition := range tools {
		if allowed[strings.ToLower(strings.TrimSpace(definition.Name))] {
			projected = append(projected, definition)
		}
	}
	if len(projected) == 0 {
		return tools
	}
	return projected
}

func isSimpleGoalProjectedToolSurface(tools []types.ToolDefinition) bool {
	if len(tools) == 0 || len(tools) > 2 {
		return false
	}
	names := make([]string, 0, len(tools))
	seen := make(map[string]bool, len(tools))
	for _, definition := range tools {
		name := strings.ToLower(strings.TrimSpace(definition.Name))
		if name == "" || seen[name] {
			return false
		}
		seen[name] = true
		names = append(names, name)
	}
	sort.Strings(names)
	switch strings.Join(names, ",") {
	case "glob,list_dir", "glob,grep", "glob", "list_dir", "view", "grep":
		return true
	}
	// 单一 shell 面：接受注册表里 shell 家族的任一现役拼写（shell/bash/execute_shell_command），
	// 拼写表由别名表推导，新增别名不必改这里。
	return len(names) == 1 && toolregistry.IsSpellingOf("shell", names[0])
}

// shouldRefreshStableToolSurface 判断会话级冻结工具面是否需要在 turn 边界重建：
//   - 历史遗留的 goal-projection 面需要一次性扩展；
//   - MCP 目录在会话生命周期内变化（异步建连完成 / 热重载 / 服务或工具启停）后，
//     冻结面里缺失当前已授权的 MCP 工具（例如 list_pages）。
//
// 仅追加能力方向（新增工具）会触发重建；工具被移除/禁用由 MCP 生命周期事件
// 显式清除会话冻结面（A 路径），避免重连期间目录短暂为空导致反复重建。
func (loop *ReActLoop) shouldRefreshStableToolSurface(cached []types.ToolDefinition) bool {
	if isSimpleGoalProjectedToolSurface(cached) {
		return true
	}
	return loop.liveMCPToolSurfaceAddsCapabilities(cached)
}

// liveMCPToolSurfaceAddsCapabilities 检查当前 MCP 注册表（ListTools 实时读取）
// 是否包含冻结面缺失且通过执行策略的工具。
func (loop *ReActLoop) liveMCPToolSurfaceAddsCapabilities(cached []types.ToolDefinition) bool {
	if loop == nil || loop.agent == nil || loop.agent.mcpManager == nil {
		return false
	}
	known := make(map[string]bool, len(cached))
	for _, definition := range cached {
		if name := strings.ToLower(strings.TrimSpace(definition.Name)); name != "" {
			known[name] = true
		}
	}
	policy := loop.agent.GetToolExecutionPolicy()
	for _, info := range loop.agent.mcpManager.ListTools() {
		name := strings.ToLower(strings.TrimSpace(info.Name))
		if name == "" || known[name] {
			continue
		}
		if policy != nil && policy.AllowToolInfo(info) != nil {
			continue
		}
		return true
	}
	return false
}

func toolSurfaceAddsCapabilities(current []types.ToolDefinition, candidate []types.ToolDefinition) bool {
	currentNames := make(map[string]bool, len(current))
	for _, definition := range current {
		if name := strings.ToLower(strings.TrimSpace(definition.Name)); name != "" {
			currentNames[name] = true
		}
	}
	for _, definition := range candidate {
		name := strings.ToLower(strings.TrimSpace(definition.Name))
		if name != "" && !currentNames[name] {
			return true
		}
	}
	return false
}

// toolNameSet 把名字列表折成集合，供按注册表展开的工具家族做包含判断，
// 避免在判断点再手写一份拼写清单。
func toolNameSet(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

func simpleGoalToolNames(goal string) map[string]bool {
	normalized := strings.ToLower(strings.TrimSpace(goal))
	if normalized == "" || len([]rune(normalized)) > 120 || strings.ContainsAny(normalized, "\n;&|") {
		return nil
	}
	fields := strings.Fields(normalized)
	if len(fields) == 0 || len(fields) > 8 {
		return nil
	}
	first := fields[0]
	switch {
	case first == "ls" || first == "dir" || strings.HasPrefix(normalized, "list files") ||
		strings.HasPrefix(normalized, "list directory") || strings.HasPrefix(normalized, "列出文件") ||
		strings.HasPrefix(normalized, "列出目录"):
		return map[string]bool{"list_dir": true, "glob": true}
	case strings.HasPrefix(normalized, "read file") || strings.HasPrefix(normalized, "view file") ||
		strings.HasPrefix(normalized, "show file") || strings.HasPrefix(normalized, "读取文件") ||
		strings.HasPrefix(normalized, "查看文件"):
		return map[string]bool{"view": true}
	case simpleGoalIsContentSearch(normalized):
		return map[string]bool{"grep": true}
	case simpleGoalIsFileNameSearch(normalized):
		return map[string]bool{"glob": true}
	case normalized == "pwd" || normalized == "date" || normalized == "whoami" || normalized == "git status":
		// shell 家族的现役拼写（含别名）由注册表展开，避免手写清单漂移。
		return toolNameSet(toolregistry.CallableNames("shell"))
	default:
		return nil
	}
}

func simpleGoalIsContentSearch(normalized string) bool {
	for _, prefix := range []string{
		"grep ", "search content", "search text", "search code", "search symbol",
		"search references", "search usages", "find text", "find symbol",
		"find references", "find usages", "搜索内容", "搜索文本", "搜索代码",
		"搜索符号", "搜索引用", "查找内容", "查找文本", "查找代码",
		"查找符号", "查找引用", "查找包含",
	} {
		if strings.HasPrefix(normalized, prefix) {
			return true
		}
	}
	genericSearchPrefix := (strings.HasPrefix(normalized, "search ") || strings.HasPrefix(normalized, "搜索")) &&
		!strings.HasPrefix(normalized, "search file") && !strings.HasPrefix(normalized, "搜索文件")
	if genericSearchPrefix && !simpleGoalHasFileNameCue(normalized) {
		return true
	}

	ambiguousFilePrefix := strings.HasPrefix(normalized, "find file") ||
		strings.HasPrefix(normalized, "search file") ||
		strings.HasPrefix(normalized, "搜索文件") ||
		strings.HasPrefix(normalized, "查找文件")
	if !ambiguousFilePrefix || simpleGoalHasFileNameCue(normalized) {
		return false
	}
	for _, cue := range []string{
		" containing ", " contains ", " content ", " text ", " for ",
		"中包含", "里的", "中的", "内容", "文本", "引用", "符号",
	} {
		if strings.Contains(normalized, cue) {
			return true
		}
	}
	return false
}

func simpleGoalIsFileNameSearch(normalized string) bool {
	if strings.HasPrefix(normalized, "find file") ||
		strings.HasPrefix(normalized, "search file") ||
		strings.HasPrefix(normalized, "搜索文件") ||
		strings.HasPrefix(normalized, "查找文件") {
		return true
	}
	return (strings.HasPrefix(normalized, "search ") || strings.HasPrefix(normalized, "搜索")) &&
		simpleGoalHasFileNameCue(normalized)
}

func simpleGoalHasFileNameCue(normalized string) bool {
	for _, cue := range []string{
		" named ", " matching ", " extension ", " path ", "*.",
		"文件名", "名为", "匹配", "后缀", "扩展名", "路径",
	} {
		if strings.Contains(normalized, cue) {
			return true
		}
	}
	return false
}

// grepToolSurfaceRank ranks content-search tool spellings for model surface
// compaction. Higher rank wins; zero means not a content-search surface alias.
// Only the canonical `grep` name is registered today (`rg` is a shell command,
// not a toolkit alias), but the ranking stays derived from the tool registry
// alias table so any future content-search alias is folded automatically.
func grepToolSurfaceRank(name string) int {
	return toolregistry.SurfaceRank("grep", name)
}

// readToolSurfaceRank ranks file-reading tool aliases for model surface
// compaction. Higher rank wins; zero means not a read surface alias.
// The registered `read` alias stays executable through the tool registry, but
// the model-facing wire advertises only the canonical `view` name so the model
// does not face two identical schemas. The ranking itself is derived from the
// tool registry alias table (canonical highest, aliases in declared order).
func readToolSurfaceRank(name string) int {
	return toolregistry.SurfaceRank("view", name)
}

func optimizeModelToolSurface(tools []types.ToolDefinition) []types.ToolDefinition {
	if len(tools) == 0 {
		return nil
	}
	// Prefer shell > bash > execute_shell_command so models see one primary
	// shell surface with Codex-like content-success semantics.
	preferredShellName := ""
	preferredShellRank := 0
	preferredSearchName := ""
	preferredSearchRank := 0
	preferredReadName := ""
	preferredReadRank := 0
	for _, definition := range tools {
		name := strings.ToLower(strings.TrimSpace(definition.Name))
		if rank := shellToolSurfaceRank(name); rank > preferredShellRank {
			preferredShellRank = rank
			preferredShellName = name
		}
		if rank := grepToolSurfaceRank(name); rank > preferredSearchRank {
			preferredSearchRank = rank
			preferredSearchName = name
		}
		if rank := readToolSurfaceRank(name); rank > preferredReadRank {
			preferredReadRank = rank
			preferredReadName = name
		}
	}

	optimized := make([]types.ToolDefinition, 0, len(tools))
	for _, definition := range tools {
		name := strings.ToLower(strings.TrimSpace(definition.Name))
		if preferredShellName != "" && shellToolSurfaceRank(name) > 0 && name != preferredShellName {
			continue
		}
		if preferredSearchName != "" && grepToolSurfaceRank(name) > 0 && name != preferredSearchName {
			continue
		}
		if preferredReadName != "" && readToolSurfaceRank(name) > 0 && name != preferredReadName {
			continue
		}
		item := types.ToolDefinition{
			Name:        definition.Name,
			Description: definition.Description,
			Parameters:  cloneInterfaceMap(definition.Parameters),
			Metadata:    cloneInterfaceMap(definition.Metadata),
		}
		if grepToolSurfaceRank(name) > 0 {
			item.Description = "搜索文件内容。优先用 patterns + paths 在一次调用中批量搜索相关目标；高级 ripgrep 选项放入 rg_args。结果统一为 path:line[:column]: text。"
			item.Parameters = compactGrepParametersForModel(item.Parameters)
		}
		switch name {
		case "aicli_exec":
			item.Description = "以确定性 argv 启动本机 aicli exec 子进程并返回合并输出。prompt 走 stdin；未显式传 config 时子 aicli 按自身默认配置查找。默认 --disable-tools。"
			item.Parameters = compactAICLIExecParametersForModel(item.Parameters)
		case "shell":
			item.Description = "用检测到的用户 shell 执行一条命令；命令启动即登记为后台 job，前台只等待结果，等待超时返回 promoted job 而不杀进程。非零退出码是内容结果（含 Exit code/Output），不是工具崩溃；仅未启动/超时/取消/权限拒绝是硬失败。按当前检测到的 shell 使用语法；PowerShell 用 Select-Object 代替 head，PowerShell/cmd 不支持 bash heredoc。"
			item.Parameters = compactShellParametersForModel(item.Parameters)
		case "view":
			item.Description = "查看一个或多个文件。用 files 批量读取独立文件或区间；单文件用 file_path。输出含稳定行号与截断元数据；已知符号名可传 symbol。"
			item.Parameters = compactViewParametersForModel(item.Parameters)
		case "todos":
			item.Description = "创建和管理结构化任务列表跟踪多步任务。状态：pending/in_progress/completed；同一时间最多一个 in_progress。若列表较长请拆分为多次调用，每次只聚焦一组相关任务。"
		}
		optimized = append(optimized, item)
	}
	return optimized
}

// disableToolsRequested 报告当前 agent 是否用 metadata 关闭了工具执行。
// 该开关只影响执行与工具选择，不参与请求工具面的裁剪。
func (loop *ReActLoop) disableToolsRequested() bool {
	if loop == nil || loop.agent == nil || loop.agent.config == nil {
		return false
	}
	return boolValue(optionValue(loop.agent.config.Options, llm.MetadataKeyDisableTools))
}

// filterPolicyBlockedToolDefinitions drops definitions the execution policy
// would deny so the provider request advertises exactly the executable surface.
// The check is name-based (AllowTool), matching summarizeEffectiveToolSurface,
// so the reported surface and the shipped surface are derived from one source.
// The removed names are returned so callers can keep reporting them as blocked.
func filterPolicyBlockedToolDefinitions(tools []types.ToolDefinition, policy *ToolExecutionPolicy) ([]types.ToolDefinition, []string) {
	if len(tools) == 0 || policy == nil {
		return tools, nil
	}
	filtered := make([]types.ToolDefinition, 0, len(tools))
	blocked := make([]string, 0, 4)
	for _, def := range tools {
		name := strings.TrimSpace(def.Name)
		if name == "" {
			continue
		}
		if !policy.AllowsDefinition(name) {
			blocked = append(blocked, name)
			continue
		}
		filtered = append(filtered, def)
	}
	return filtered, blocked
}

// shellToolSurfaceRank ranks shell tool aliases for model surface compaction.
// Higher rank wins; zero means not a shell surface alias. The ranking itself is
// derived from the tool registry alias table (canonical highest, aliases in
// declared order), so adding a shell alias needs no edit here.
func shellToolSurfaceRank(name string) int {
	return toolregistry.SurfaceRank("shell", name)
}

func compactGrepParametersForModel(parameters map[string]interface{}) map[string]interface{} {
	properties, _ := parameters["properties"].(map[string]interface{})
	if len(properties) == 0 {
		return parameters
	}
	// Keep the model surface compact even though Codex sends these options as
	// non-strict and optional. Smaller schemas reduce prompt cost and also avoid
	// low-quality compatible providers volunteering placeholder options such as
	// max_depth=0, which intentionally means root-only. Advanced and alias
	// options remain available through rg_args.
	modelNames := []string{
		"pattern", "patterns", "path", "paths", "glob",
		"literal", "ignore_case", "case_sensitive", "word",
		"context", "files_with_matches", "count",
		"hidden", "no_ignore", "rg_args",
	}
	compactProperties := make(map[string]interface{}, len(modelNames))
	for _, name := range modelNames {
		if schema, ok := properties[name]; ok {
			compactProperties[name] = schema
		}
	}
	compacted := map[string]interface{}{
		"type":                 "object",
		"properties":           compactProperties,
		"additionalProperties": false,
	}
	if required, ok := parameters["required"]; ok {
		compacted["required"] = required
	}
	return compacted
}

// compactAICLIExecParametersForModel narrows aicli_exec's 28-property schema to
// the surface the model actually needs: prompt + cwd + a minimal exec-knob set.
// Advanced flags (config/provider/model/profile/skills/logs/debug/http) remain
// accepted by the executor but are no longer advertised, mirroring the grep
// whitelist pattern.
func compactAICLIExecParametersForModel(parameters map[string]interface{}) map[string]interface{} {
	properties, _ := parameters["properties"].(map[string]interface{})
	if len(properties) == 0 {
		return parameters
	}
	modelNames := []string{
		"prompt", "cwd", "timeout_ms", "timeout",
		"disable_tools", "permission_mode", "yolo", "allow_nested",
		"session_dir", "log_dir", "output_bytes_cap",
	}
	return compactToolPropertiesForModel(parameters, properties, modelNames)
}

// compactShellParametersForModel keeps the command surfaces and the knobs that
// change how results are returned; process-level plumbing (detach, output caps,
// mutated-path auditing) stays accepted but unadvertised.
func compactShellParametersForModel(parameters map[string]interface{}) map[string]interface{} {
	properties, _ := parameters["properties"].(map[string]interface{})
	if len(properties) == 0 {
		return parameters
	}
	modelNames := []string{
		"command", "commands", "workdir", "timeout_ms", "timeout_sec",
		"parallel", "max_parallel", "stop_on_error",
	}
	return compactToolPropertiesForModel(parameters, properties, modelNames)
}

// compactViewParametersForModel drops the compact scan-mode knob only; the
// file/symbol/offset/limit core stays fully advertised.
func compactViewParametersForModel(parameters map[string]interface{}) map[string]interface{} {
	properties, _ := parameters["properties"].(map[string]interface{})
	if len(properties) == 0 {
		return parameters
	}
	modelNames := []string{"file_path", "files", "symbol", "offset", "limit"}
	return compactToolPropertiesForModel(parameters, properties, modelNames)
}

// compactToolPropertiesForModel rebuilds a parameters object that advertises
// only the listed property names. Nested item schemas are preserved verbatim
// so array properties keep their child definitions.
func compactToolPropertiesForModel(parameters, properties map[string]interface{}, modelNames []string) map[string]interface{} {
	compactedProperties := make(map[string]interface{}, len(modelNames))
	for _, propertyName := range modelNames {
		if child, ok := properties[propertyName]; ok {
			compactedProperties[propertyName] = child
		}
	}
	compacted := map[string]interface{}{
		"type":                 "object",
		"properties":           compactedProperties,
		"additionalProperties": false,
	}
	if required, ok := parameters["required"]; ok {
		compacted["required"] = required
	}
	return compacted
}

func (loop *ReActLoop) compactToolSurfaceToBudget(tools []types.ToolDefinition) []types.ToolDefinition {
	if loop == nil || loop.llmRuntime == nil || len(tools) == 0 {
		return tools
	}
	budget := resolveContextBuildPromptBudget(loop.llmRuntime, loop.agent, loop.config)
	if budget.PromptBudget <= 0 {
		return tools
	}
	before := estimateToolDefinitionTokens(loop.llmRuntime, tools)
	if before <= 0 {
		return tools
	}
	// Provider limits may be handled once, before the session's first cache
	// generation is frozen. Reserve most of the fixed prompt budget for messages
	// so later active-turn growth never requires rewriting frozen tool schemas.
	toolBudget := budget.PromptBudget / 4
	if toolBudget < 1 || before <= toolBudget {
		return tools
	}
	compacted := compactToolDefinitionAnnotations(tools)
	if after := estimateToolDefinitionTokens(loop.llmRuntime, compacted); after > 0 && after < before {
		return compacted
	}
	return tools
}

// freezeToolSurfaceForTurn owns an immutable copy of the already-selected
// session tool surface. Prompt pressure is handled by compacting messages;
// rewriting tool descriptions or JSON Schema would invalidate provider caches.
func (loop *ReActLoop) freezeToolSurfaceForTurn(tools []types.ToolDefinition) []types.ToolDefinition {
	return cloneToolDefinitions(tools)
}

func (loop *ReActLoop) compactToolSurfaceForPrompt(messages []types.Message, tools []types.ToolDefinition, remainingBudget int) []types.ToolDefinition {
	if loop == nil || loop.llmRuntime == nil || len(tools) == 0 {
		return tools
	}
	budget := resolvePromptPreflightBudget(loop.llmRuntime, loop.agent, loop.config, remainingBudget)
	if budget.PromptBudget <= 0 {
		return tools
	}
	before := estimateToolDefinitionTokens(loop.llmRuntime, tools)
	messageTokens := estimatePromptMessageTokens(loop.llmRuntime, messages)
	if before+messageTokens < budget.PromptBudget {
		return tools
	}
	compacted := compactToolDefinitionAnnotations(tools)
	if after := estimateToolDefinitionTokens(loop.llmRuntime, compacted); after > 0 && after < before {
		return compacted
	}
	return tools
}

func compactToolDefinitionAnnotations(tools []types.ToolDefinition) []types.ToolDefinition {
	compacted := cloneToolDefinitions(tools)
	for index := range compacted {
		compacted[index].Description = truncateToolDescription(compacted[index].Description, 160)
		compacted[index].Parameters = stripToolSchemaAnnotations(compacted[index].Parameters)
	}
	return compacted
}

func stripToolSchemaAnnotations(schema map[string]interface{}) map[string]interface{} {
	if len(schema) == 0 {
		return schema
	}
	cleaned, _ := stripToolSchemaValue(schema).(map[string]interface{})
	return cleaned
}

func stripToolSchemaValue(value interface{}) interface{} {
	switch typed := value.(type) {
	case map[string]interface{}:
		cleaned := make(map[string]interface{}, len(typed))
		for key, item := range typed {
			switch strings.ToLower(strings.TrimSpace(key)) {
			case "description", "title", "examples", "example", "$comment", "deprecated", "default":
				continue
			default:
				cleaned[key] = stripToolSchemaValue(item)
			}
		}
		return cleaned
	case []interface{}:
		cleaned := make([]interface{}, len(typed))
		for index, item := range typed {
			cleaned[index] = stripToolSchemaValue(item)
		}
		return cleaned
	case []string:
		if len(typed) == 0 {
			// 空数组必须保持为 []：nil slice 会被 JSON 序列化成 null，
			// 而 required=null 会被上游（OpenAI 兼容中转）判为非法函数参数，
			// 直接以 "invalid function call parameters" 拒绝整个请求。
			return []string{}
		}
		return append([]string(nil), typed...)
	default:
		return typed
	}
}

func truncateToolDescription(description string, limit int) string {
	trimmed := strings.TrimSpace(description)
	if limit <= 0 || trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	if len(runes) <= limit {
		return trimmed
	}
	return strings.TrimSpace(string(runes[:limit])) + "..."
}

func sortToolDefinitionsByName(tools []types.ToolDefinition) {
	sort.SliceStable(tools, func(i, j int) bool {
		left := strings.TrimSpace(tools[i].Name)
		right := strings.TrimSpace(tools[j].Name)
		if left == right {
			return tools[i].Description < tools[j].Description
		}
		return left < right
	})
}

func promoteTeamRunContext(ctx context.Context, results []toolExecutionResult) context.Context {
	promoted := ctx
	for _, result := range results {
		promoted = promoteTeamRunContextFromResult(promoted, result)
	}
	return promoted
}

// promoteTeamRunContextFromResult binds the ambient team context after a
// team_run_start call, so follow-up team_wait / team_send calls address the
// Run's internal projection without the model copying internal Team ids.
func promoteTeamRunContextFromResult(ctx context.Context, result toolExecutionResult) context.Context {
	if strings.TrimSpace(result.Error) != "" ||
		!strings.EqualFold(strings.TrimSpace(result.Call.Name), toolbroker.ToolTeamRunStart) {
		return ctx
	}
	teamID := teamRunContextTeamID(result)
	if teamID == "" {
		return ctx
	}

	meta, ok := team.GetRunMeta(ctx)
	if ok && meta != nil {
		meta = meta.Clone()
	} else {
		meta = &team.RunMeta{}
	}
	if meta.Team == nil {
		meta.Team = &team.TeamRunMeta{}
	}
	meta.Team.TeamID = teamID
	if strings.TrimSpace(meta.Team.AgentID) == "" {
		meta.Team.AgentID = "lead"
	}
	return team.WithRunMeta(ctx, meta)
}

func teamRunContextTeamID(result toolExecutionResult) string {
	if result.Envelope != nil {
		if rawMeta, ok := result.Envelope.Metadata["tool_metadata"].(map[string]interface{}); ok {
			if teamID := strings.TrimSpace(stringValue(rawMeta["team_id"])); teamID != "" {
				return teamID
			}
		}
	}
	return strings.TrimSpace(stringValue(result.Call.Args["team_id"]))
}

func normalizeToolParameters(schema map[string]interface{}) map[string]interface{} {
	normalized, _, err := toolschema.Canonicalize(schema)
	if err == nil {
		return normalized
	}
	return cloneInterfaceMap(schema)
}

// AgentAction Agent 行动
type AgentAction struct {
	Content                 string                 `json:"content" yaml:"content"`
	ToolCalls               []types.ToolCall       `json:"toolCalls,omitempty" yaml:"toolCalls,omitempty"`
	Thought                 string                 `json:"thought,omitempty" yaml:"thought,omitempty"`
	Reasoning               *types.ReasoningBlock  `json:"reasoning,omitempty" yaml:"reasoning,omitempty"`
	Metadata                map[string]interface{} `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	MessageMetadata         types.Metadata         `json:"messageMetadata,omitempty" yaml:"messageMetadata,omitempty"`
	promptHistory           []types.Message
	toolSchemaTokens        int
	toolFingerprint         string
	assistantStreamID       string
	assistantStreamSequence uint64
}

// Stop 停止循环
func (loop *ReActLoop) Stop() {
	if loop.agent != nil {
		loop.agent.SetRunning(false)
	}
}

// IsRunning 检查是否正在运行
func (loop *ReActLoop) IsRunning() bool {
	if loop.agent == nil {
		return false
	}
	return loop.agent.IsRunning()
}

func toolResultsToPayloads(results []toolExecutionResult, advisory string) []ToolResultPayload {
	payloads := make([]ToolResultPayload, 0, len(results))
	for _, result := range results {
		payload := ToolResultPayload{
			ToolCallID: result.Call.ID,
			Metadata:   types.NewMetadata(),
		}
		payload.Content = output.RenderToolResultContentForModel(result.Output, result.Error, result.Envelope)
		if result.Envelope != nil {
			for key, value := range result.Envelope.Metadata {
				payload.Metadata[key] = value
			}
			if len(result.Envelope.ArtifactIDs) > 0 {
				payload.Metadata["artifact_refs"] = append([]string(nil), result.Envelope.ArtifactIDs...)
			}
		}
		if result.Error != "" {
			payload.Metadata["tool_error"] = result.Error
		}
		payloads = append(payloads, payload)
	}
	if len(payloads) > 0 && strings.TrimSpace(advisory) != "" {
		last := len(payloads) - 1
		// R3: wrap tool-result advisories in the unified system-reminder envelope.
		// Pure advisories are prompt-only: durable history strips them on persist.
		kind := inferAdvisoryReminderKind(advisory)
		wrapped := FormatSystemReminder(kind, strings.TrimSpace(advisory))
		if wrapped == "" {
			wrapped = strings.TrimSpace(advisory)
		}
		payloads[last].Content = strings.TrimSpace(payloads[last].Content) + "\n\n" + wrapped
		payloads[last].Metadata["semantic_repeat_advisory"] = true
		payloads[last].Metadata[MetaSystemReminder] = true
		payloads[last].Metadata[MetaSystemReminderKind] = kind
		payloads[last].Metadata[MetaEphemeralInstruction] = true
		payloads[last].Metadata[MetaSystemReminderDurable] = false
	}
	return payloads
}

// inferAdvisoryReminderKind classifies joined runtime advisories for metadata/events.
func inferAdvisoryReminderKind(advisory string) string {
	text := strings.ToLower(strings.TrimSpace(advisory))
	switch {
	case strings.Contains(text, "semantic tool request") || strings.Contains(text, "same semantic tool"):
		return ReminderKindDoomLoop
	case strings.Contains(text, "outcome=partial") ||
		strings.Contains(text, "outcome=failed") ||
		strings.Contains(text, "stale_context") ||
		strings.Contains(text, "empty successful result") ||
		strings.Contains(text, "empty result"):
		return ReminderKindDispositionReplay
	case strings.Contains(text, "only inspected") || strings.Contains(text, "exploration"):
		// 历史会话仍可能带 2026-10-24 之前的 stall 软提醒文本；新 run 不再产生。
		return ReminderKindExplorationStall
	case strings.Contains(text, "polling/control request"):
		return ReminderKindPollingBackoff
	default:
		return ReminderKindRuntimeAdvisory
	}
}

func repeatedSemanticToolCallAdvisory(repeatCount int) string {
	if repeatCount < 2 {
		return ""
	}
	// 注意：这条 advisory 逐轮进入 prompt（token 预算敏感，见 prompt budget
	// compaction 测试），iterate_goal 联动提示不放这里——只放在跨过
	// DoomLoopWarningThreshold 的产品级 warning payload（一次性、低频）。
	return fmt.Sprintf(
		"Runtime advisory: the same semantic tool request has run %d consecutive times. Execution was not blocked. If the evidence is unchanged, reuse it and change the query, batch related inputs, or proceed to the next task step instead of repeating the call.",
		repeatCount,
	)
}

// dispositionReplayAdvisory strengthens guidance when the model re-issues a tool
// batch that previously returned partial/empty/failed evidence. Generic: no
// tool-name special cases; relies on outcome + structured error_code only.
func dispositionReplayAdvisory(outcome string, repeatCount int, errorCode ...string) string {
	outcome = toolresult.NormalizeOutcome(outcome)
	code := ""
	if len(errorCode) > 0 {
		code = strings.ToUpper(strings.TrimSpace(errorCode[0]))
	}
	switch outcome {
	case toolresult.OutcomePartial:
		if repeatCount <= 1 {
			return "Runtime advisory: the previous identical tool batch returned outcome=partial. Reuse successful item outputs and re-run only the failed items with corrected inputs. Do not re-run the entire batch unchanged."
		}
		return fmt.Sprintf(
			"Runtime advisory: identical tool batch replayed %d times after outcome=partial. Stop full-batch unchanged retries; reuse successes and fix only failed items, or change inputs.",
			repeatCount,
		)
	case toolresult.OutcomeEmpty:
		if repeatCount <= 1 {
			return "Runtime advisory: the previous identical tool call returned a successful empty result. Treat that as valid evidence; broaden/change inputs or proceed instead of retrying unchanged."
		}
		return fmt.Sprintf(
			"Runtime advisory: identical tool call replayed %d times after an empty successful result. Do not retry unchanged; broaden the query or move to the next task step.",
			repeatCount,
		)
	case toolresult.OutcomeFailed:
		if code == string(errors.ErrToolStaleContext) {
			if repeatCount <= 1 {
				return "Runtime advisory: the previous identical tool call failed with STALE_CONTEXT (outcome=failed). Copy exact lines from current_snippet / closest current content (or re-view with suggested_view_offset), rebuild args from that text, and do not retry the same stale old_string/@@ hunk unchanged."
			}
			return fmt.Sprintf(
				"Runtime advisory: identical tool call replayed %d times after STALE_CONTEXT (outcome=failed). Stop unchanged edit/patch retries; use current_snippet or re-view first and rebuild a smaller confirmed hunk, or switch strategy.",
				repeatCount,
			)
		}
		if code == string(errors.ErrToolPathNotFound) {
			if repeatCount <= 1 {
				return "Runtime advisory: the previous identical tool call failed with TOOL_PATH_NOT_FOUND (outcome=failed). Use path_candidates / Nearby candidates from the previous result (or ls/glob the parent directory), correct the path, and do not retry the same missing path unchanged."
			}
			return fmt.Sprintf(
				"Runtime advisory: identical tool call replayed %d times after TOOL_PATH_NOT_FOUND (outcome=failed). Stop unchanged path retries; pick a candidate from path_candidates or discover the path with ls/glob first.",
				repeatCount,
			)
		}
		if repeatCount <= 1 {
			return "Runtime advisory: the previous identical tool call returned outcome=failed. Inspect next_action/error_code, correct the cause, and only retry with changed inputs. Do not replay the same args unchanged."
		}
		return fmt.Sprintf(
			"Runtime advisory: identical tool call replayed %d times after outcome=failed. Stop unchanged retries; fix inputs using the previous error/next_action or proceed with a different approach.",
			repeatCount,
		)
	default:
		return ""
	}
}

// dominantToolResultDisposition picks the most actionable non-success outcome
// from a tool batch (partial > failed > empty > success). A hard failure must
// not be hidden by an unrelated successful empty search in the same batch.
func dominantToolResultDisposition(results []toolExecutionResult) string {
	hasPartial := false
	hasEmpty := false
	hasFailed := false
	for _, result := range results {
		outcome := ""
		if result.Envelope != nil {
			outcome = toolresult.NormalizeOutcome(strings.TrimSpace(fmt.Sprint(result.Envelope.Metadata[toolresult.MetadataOutcomeKey])))
			if outcome == "" && result.Envelope.Metadata != nil {
				if empty, ok := result.Envelope.Metadata[toolresult.MetadataEmptyResultKey].(bool); ok && empty {
					outcome = toolresult.OutcomeEmpty
				}
			}
		}
		if outcome == "" {
			if strings.TrimSpace(result.Error) != "" {
				outcome = toolresult.OutcomeFailed
			} else {
				outcome = toolresult.OutcomeSuccess
			}
		}
		switch outcome {
		case toolresult.OutcomePartial:
			hasPartial = true
		case toolresult.OutcomeEmpty:
			hasEmpty = true
		case toolresult.OutcomeFailed:
			hasFailed = true
		}
	}
	switch {
	case hasPartial:
		return toolresult.OutcomePartial
	case hasFailed:
		return toolresult.OutcomeFailed
	case hasEmpty:
		return toolresult.OutcomeEmpty
	default:
		return toolresult.OutcomeSuccess
	}
}

// dominantToolResultErrorCode returns a structured error_code for advisory
// strengthening (prefer STALE_CONTEXT / path / shell compat over generic codes).
func dominantToolResultErrorCode(results []toolExecutionResult) string {
	prefer := map[string]int{
		string(errors.ErrToolStaleContext):     100,
		string(errors.ErrToolPathNotFound):     90,
		string(errors.ErrToolShellCompat):      80,
		string(errors.ErrToolInvalidArgs):      70,
		string(errors.ErrToolTimeout):          60,
		string(errors.ErrAgentSpawnDepthLimit): 50,
		string(errors.ErrToolExecution):        10,
	}
	best := ""
	bestScore := -1
	for _, result := range results {
		code := toolResultErrorCode(result)
		if code == "" {
			continue
		}
		score, ok := prefer[code]
		if !ok {
			score = 1
		}
		if score > bestScore {
			best = code
			bestScore = score
		}
	}
	return best
}

func toolResultErrorCode(result toolExecutionResult) string {
	if result.Envelope == nil || len(result.Envelope.Metadata) == 0 {
		return ""
	}
	meta := result.Envelope.Metadata
	if code, ok := meta["error_code"].(string); ok {
		code = strings.TrimSpace(code)
		if code != "" {
			return strings.ToUpper(code)
		}
	}
	if nested, ok := meta["tool_metadata"].(map[string]interface{}); ok {
		if code, ok := nested["error_code"].(string); ok {
			code = strings.TrimSpace(code)
			if code != "" {
				return strings.ToUpper(code)
			}
		}
	}
	return ""
}

func recordToolResultMetrics(results []toolExecutionResult) {
	for _, result := range results {
		var metadata map[string]interface{}
		if result.Envelope != nil {
			metadata = result.Envelope.Metadata
		}
		diagnostic := toolresult.Diagnose(result.Call.Name, result.Call.ID, result.Error, metadata)
		outcome := toolresult.NormalizeOutcome(diagnostic.Outcome)
		if outcome == "" {
			if strings.TrimSpace(result.Error) != "" {
				outcome = toolresult.OutcomeFailed
			} else {
				outcome = toolresult.OutcomeSuccess
			}
		}
		observability.RecordToolOutcome(outcome, diagnostic.ErrorCode)
		if strings.TrimSpace(result.Error) == "" {
			continue
		}
		observability.RecordToolFailure(
			result.Call.Name,
			diagnostic.ErrorCode,
			toolFailureClass(metadata, diagnostic.ErrorCode),
			diagnostic.Retryable,
		)
	}
}

func toolFailureClass(metadata map[string]interface{}, errorCode string) string {
	if class := strings.TrimSpace(stringValue(metadata["failure_class"])); class != "" {
		return class
	}
	if nested, ok := metadata["tool_metadata"].(map[string]interface{}); ok {
		if class := strings.TrimSpace(stringValue(nested["failure_class"])); class != "" {
			return class
		}
	}
	switch strings.ToUpper(strings.TrimSpace(errorCode)) {
	case string(errors.ErrToolStaleContext):
		return "stale_context"
	case string(errors.ErrToolInvalidArgs):
		return "invalid_args"
	case string(errors.ErrToolPathNotFound):
		return "path_not_found"
	case string(errors.ErrToolTimeout), string(errors.ErrNetworkTimeout):
		return "timeout"
	case string(errors.ErrAgentRunCanceled):
		return "canceled"
	case string(errors.ErrAgentPermission), string(errors.ErrAgentReadOnly):
		return "permission"
	default:
		return "unknown"
	}
}

func nextExplorationStallCount(current int, calls []types.ToolCall) int {
	if len(calls) == 0 {
		return 0
	}
	for _, call := range calls {
		if !isExplorationOnlyToolCall(call) {
			return 0
		}
	}
	return current + 1
}

func isExplorationOnlyToolCall(call types.ToolCall) bool {
	switch strings.ToLower(strings.TrimSpace(call.Name)) {
	case "view", "grep", "glob", "list_dir", "fetch", "web_search", "sourcegraph", "list_mcp_resources":
		return true
	}
	if toolregistry.IsSpellingOf("list_dir", call.Name) {
		return true
	}
	// shell 家族按注册表的现役拼写识别（shell / bash / execute_shell_command）：
	// 不猜未登记的第三方同名工具（MCP 也暴露 run_tests 之类的名字时不误判），
	// 同时自动接受注册表后续新增的 shell 别名。
	if toolregistry.IsSpellingOf("shell", call.Name) {
		return !toolCallDeclaresMutatedPaths(call.Args)
	}
	return false
}

func toolCallDeclaresMutatedPaths(args map[string]interface{}) bool {
	if len(args) == 0 {
		return false
	}
	switch values := args["mutated_paths"].(type) {
	case []string:
		for _, value := range values {
			if strings.TrimSpace(value) != "" {
				return true
			}
		}
	case []interface{}:
		for _, value := range values {
			if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
				return true
			}
		}
	}
	return false
}

func joinRuntimeAdvisories(values ...string) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, "\n\n")
}

func toolCallContext(ctx context.Context, toolCalls []types.ToolCall, currentToolCallID string, completed []toolExecutionResult, agent *Agent, sessionID string, depth int) context.Context {
	if batch, ok := ToolBatchContextFromContext(ctx); ok && len(batch.ToolCalls) > 0 {
		ctx = WithToolBatchContext(ctx, batch.ToolCalls, currentToolCallID, batch.CompletedToolMessages)
	} else {
		ctx = WithToolBatchContext(ctx, toolCalls, currentToolCallID, toolMessagesFromResults(completed))
	}
	if strings.TrimSpace(sessionID) != "" {
		ctx = toolctx.WithSessionID(ctx, sessionID)
	}
	// Join keys for side-channel facts emitted during tool execution (LSP
	// requests): the call id and the owning turn. Absent ids stay unbound.
	if callID := strings.TrimSpace(currentToolCallID); callID != "" {
		ctx = toolctx.WithToolCallID(ctx, callID)
	}
	if turnID := strings.TrimSpace(TurnIDFromContext(ctx)); turnID != "" {
		ctx = toolctx.WithTurnID(ctx, turnID)
	}
	if episodeID := strings.TrimSpace(EpisodeIDFromContext(ctx)); episodeID != "" {
		ctx = toolctx.WithEpisodeID(ctx, episodeID)
	}
	ctx = toolctx.WithAgentDepth(ctx, depth)
	// Anchor tool execution to the session-bound workspace so shell commands
	// and relative path resolution run inside the bound project directory
	// instead of the server process working directory.
	if workspaceRoot := toolWorkspaceRootForAgent(agent); strings.TrimSpace(workspaceRoot) != "" {
		ctx = toolctx.WithWorkspaceRoot(ctx, workspaceRoot)
	}
	// Workspace/session shell selection travels with the tool call so concurrent
	// sessions in different project directories never mutate the global resolver.
	if shellRuntime := shellRuntimeForAgent(agent); shellRuntime != nil {
		ctx = toolctx.WithShellRuntime(ctx, shellRuntime)
	}
	if shellJobRuntime := shellJobRuntimeForAgent(agent); shellJobRuntime != nil {
		ctx = toolctx.WithShellJobRuntime(ctx, shellJobRuntime)
	}
	if allowedRoots := toolAllowedRootsForAgent(agent); len(allowedRoots) > 0 {
		ctx = toolctx.WithAllowedRoots(ctx, allowedRoots)
	}
	if readOnlyRoots := toolReadOnlyRootsForAgent(agent); len(readOnlyRoots) > 0 {
		ctx = toolctx.WithReadOnlyRoots(ctx, readOnlyRoots)
	}
	// Phase 5 变更源 1（edit hook）：把会话知识层的变更接收方交给编辑类工具，
	// 落盘成功后同步标记（非阻塞入队）。未挂载知识层时不注入（off 基线零副作用）。
	if notifier := knowledgeChangeNotifierForAgent(agent); notifier != nil {
		ctx = toolctx.WithFileChangeNotifier(ctx, notifier.MarkChanged)
	}
	if outputDir := generatedImageOutputDirForAgentSession(agent, sessionID); strings.TrimSpace(outputDir) != "" {
		ctx = toolctx.WithGeneratedImageOutputDir(ctx, outputDir)
	}
	// Bind the agent's artifact store so artifact_read can dereference
	// `Full raw output artifact_id: art_…` pointers produced by the output gateway.
	if agent != nil {
		if store := agent.GetArtifactStore(); store != nil {
			ctx = toolctx.WithArtifactStore(ctx, store)
		}
	}
	return ctx
}

func toolMessagesFromResults(results []toolExecutionResult) []types.Message {
	if len(results) == 0 {
		return nil
	}
	messages := make([]types.Message, 0, len(results))
	for _, result := range results {
		if message := toolExecutionResultMessage(result); message != nil {
			messages = append(messages, *message)
		}
	}
	return messages
}

func toolExecutionResultMessage(result toolExecutionResult) *types.Message {
	if strings.TrimSpace(result.Call.ID) == "" {
		return nil
	}
	message := types.NewToolMessage(result.Call.ID, "")
	message.Content = output.RenderToolResultContentForModel(result.Output, result.Error, result.Envelope)
	if result.Envelope != nil {
		if len(result.Envelope.Metadata) > 0 {
			message.Metadata = types.NewMetadata()
			for key, value := range result.Envelope.Metadata {
				message.Metadata[key] = value
			}
		}
		if len(result.Envelope.ArtifactIDs) > 0 {
			if message.Metadata == nil {
				message.Metadata = types.NewMetadata()
			}
			message.Metadata["artifact_refs"] = append([]string(nil), result.Envelope.ArtifactIDs...)
		}
	}
	if strings.TrimSpace(message.Content) == "" {
		return nil
	}
	if message.Metadata == nil {
		message.Metadata = types.NewMetadata()
	}
	if strings.TrimSpace(result.Error) != "" {
		message.Metadata["tool_error"] = result.Error
	}
	return message
}

func persistBuilderHistory(builder *MessageBuilder, persist func([]types.Message) error) error {
	if builder == nil || persist == nil {
		return nil
	}
	// Defense in depth: strip any non-durable pure advisories that may have
	// landed on the durable builder (standalone Durable=false reminders).
	return persist(DurableMessagesForPersist(builder.Messages()))
}

func mergeConfiguredSystemPrompt(history []types.Message, systemPrompt string) []types.Message {
	desired := strings.TrimSpace(systemPrompt)
	if desired == "" {
		return cloneMessageHistory(history)
	}
	if len(history) == 0 {
		return []types.Message{*types.NewSystemMessage(desired)}
	}

	// A persisted chat history may intentionally omit request-only system
	// instructions. In that case prepend the configured prompt on every request
	// so continuation/resume paths keep the same provider prefix. If the history
	// already owns a leading system message, preserve it verbatim: changing the
	// configured prompt must not silently rewrite an existing cache generation.
	if history[0].Role == "system" {
		return cloneMessageHistory(history)
	}
	merged := make([]types.Message, 0, len(history)+1)
	merged = append(merged, *types.NewSystemMessage(desired))
	merged = append(merged, cloneMessageHistory(history)...)
	return merged
}

// composeInitialHistory 为一次 run 装配请求历史（plan §4.5/§4.12）：
//
//   - 从持久历史与回合消息中提取 scope=session 的抽象指令消息（Clone），
//     其余消息按原相对顺序组成 base；
//   - base 先合并配置 system prompt；
//   - 提取出的 session 指令插入 base 的 leading 连续 system 前缀之后
//     （无 leading system 时插入 index 0），保证常驻片段位于稳定前缀，
//     不随回合尾部漂移；
//   - turn-scope 片段留在 base 尾部，routing/prompt 的追加顺序不变。
//
// 输入切片与其中的消息不会被原地修改。未提取到 session 指令时返回值与旧
// "append turn messages → mergeConfiguredSystemPrompt" 装配逐字节等价。
func composeInitialHistory(history []types.Message, turnMessages []types.Message, systemPrompt string) []types.Message {
	sessionInstructions := make([]types.Message, 0, 2)
	base := make([]types.Message, 0, len(history)+len(turnMessages))
	appendBase := func(messages []types.Message) {
		for _, message := range messages {
			if types.InstructionScopeOf(message) == types.InstructionScopeSession {
				sessionInstructions = append(sessionInstructions, *message.Clone())
				continue
			}
			base = append(base, *message.Clone())
		}
	}
	appendBase(history)
	appendBase(turnMessages)
	base = mergeConfiguredSystemPrompt(base, systemPrompt)
	if len(sessionInstructions) == 0 {
		return base
	}
	insertAt := 0
	for insertAt < len(base) && base[insertAt].Role == "system" {
		insertAt++
	}
	composed := make([]types.Message, 0, len(base)+len(sessionInstructions))
	composed = append(composed, base[:insertAt]...)
	composed = append(composed, sessionInstructions...)
	composed = append(composed, base[insertAt:]...)
	return composed
}

func hasSystemPrompt(history []types.Message, systemPrompt string) bool {
	for _, msg := range history {
		if msg.Role == "system" && msg.Content == systemPrompt {
			return true
		}
	}
	return false
}

func cloneMessageHistory(history []types.Message) []types.Message {
	cloned := make([]types.Message, len(history))
	for index := range history {
		cloned[index] = *history[index].Clone()
	}
	return cloned
}

func reusablePromptHistory(source, managed []types.Message) []types.Message {
	if len(managed) == 0 {
		return nil
	}

	persistedContext := make(map[string]int)
	for _, message := range source {
		stage := strings.TrimSpace(message.Metadata.GetString("context_stage", ""))
		if stage == "" {
			continue
		}
		persistedContext[promptContextMessageKey(message, stage)]++
	}

	reusable := make([]types.Message, 0, len(managed))
	for _, message := range managed {
		stage := strings.TrimSpace(message.Metadata.GetString("context_stage", ""))
		if stage != "" {
			if message.Metadata.GetBool("context_snapshot", false) {
				reusable = append(reusable, *message.Clone())
				continue
			}
			key := promptContextMessageKey(message, stage)
			if persistedContext[key] <= 0 {
				continue
			}
			persistedContext[key]--
		}
		reusable = append(reusable, *message.Clone())
	}
	return reusable
}

// promptHistoryPrefixChanged reports whether managed rewrote any message that
// was already present in source. Context-manager projections and advisories are
// allowed to append after the durable history; only a wire-level prefix change
// needs a new provider prompt-cache generation.
func promptHistoryPrefixChanged(source, managed []types.Message) bool {
	if len(source) == 0 {
		return false
	}
	if len(managed) < len(source) {
		return true
	}
	prefix := managed[:len(source)]
	return promptMessageFingerprint(source) != promptMessageFingerprint(prefix)
}

// promptCacheKeyForEpoch keeps the common append-only path compatible with the
// caller's session key, while making every rewritten prompt history an explicit
// cache generation. Empty sessions retain the empty key so providers can apply
// their own default cache policy.
func promptCacheKeyForEpoch(sessionID string, epoch int) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || epoch <= 0 {
		return sessionID
	}
	return fmt.Sprintf("%s#prompt-cache-epoch-%d", sessionID, epoch)
}

func promptCacheEpochFromAction(action *AgentAction) (int, bool) {
	if action == nil || len(action.Metadata) == 0 {
		return 0, false
	}
	epoch, ok := action.Metadata["prompt_cache_epoch"]
	if !ok {
		return 0, false
	}
	value := intValue(epoch)
	if value < 0 {
		return 0, false
	}
	return value, true
}

func appendMissingContextSnapshots(builder *MessageBuilder, managed []types.Message) bool {
	if builder == nil || len(managed) == 0 {
		return false
	}
	existing := make(map[string][]int)
	for index, message := range builder.history {
		stage := strings.TrimSpace(message.Metadata.GetString("context_stage", ""))
		if stage == "" {
			continue
		}
		key := promptContextMessageKey(message, stage)
		existing[key] = append(existing[key], index)
	}

	changed := false
	for _, message := range managed {
		if !message.Metadata.GetBool("context_snapshot", false) {
			continue
		}
		stage := strings.TrimSpace(message.Metadata.GetString("context_stage", ""))
		key := promptContextMessageKey(message, stage)
		if indices := existing[key]; len(indices) > 0 {
			existing[key] = indices[1:]
			// A content-equivalent historical item already exists. Never mutate it
			// merely to add snapshot metadata: non-compaction history is immutable,
			// and Build now preserves managed items in place on every later request.
			continue
		}
		builder.Add(message)
		changed = true
	}
	return changed
}

func promptContextMessageKey(message types.Message, stage string) string {
	return strings.Join([]string{message.Role, stage, message.ToolCallID, message.Content}, "\x00")
}

func stripSystemMessages(history []types.Message) []types.Message {
	filtered := make([]types.Message, 0, len(history))
	for _, message := range history {
		if message.Role == "system" {
			continue
		}
		filtered = append(filtered, *message.Clone())
	}
	return filtered
}

// whitelistAdmits reports whether an explicit tool allowlist admits name.
//
// The nil/empty distinction is part of the public contract: nil means "no
// allowlist" (admit everything), while a non-nil empty slice means "no tools"
// (admit nothing). Non-empty lists use the registry's normalized wildcard
// semantics, so "*", "prefix_*", aliases, case, and hyphen variants all behave
// the same here as they do in ToolExecutionPolicy.AllowTool.
func whitelistAdmits(values []string, name string) bool {
	if values == nil {
		return true
	}
	return toolregistry.MatchesAnyPattern(values, name)
}

func cloneInterfaceMap(input map[string]interface{}) map[string]interface{} {
	if len(input) == 0 {
		return nil
	}
	cloned := make(map[string]interface{}, len(input))
	for key, value := range input {
		cloned[key] = value
	}
	return cloned
}

func cloneMessages(input []types.Message) []types.Message {
	if len(input) == 0 {
		return nil
	}
	cloned := make([]types.Message, len(input))
	for i := range input {
		cloned[i] = *input[i].Clone()
	}
	return cloned
}

func actionPromptFingerprint(action *AgentAction) string {
	if action == nil || len(action.Metadata) == 0 {
		return ""
	}
	return strings.TrimSpace(stringValue(action.Metadata["prompt_fingerprint"]))
}

// promptFingerprintScratchPool 复用「字符串 → 字节」的临时缓冲。
//
// 指纹计算在 provider 请求热路径上（每次请求 4~6 次），字段数量级是
// 「消息数 × 每消息字段数」。若每个字段都做一次 []byte(s) 转换，短字符串
// （role / id / name / path）会贡献大量小对象。池化后这部分归零。
var promptFingerprintScratchPool = sync.Pool{
	New: func() interface{} {
		buf := make([]byte, 0, 4096)
		return &buf
	},
}

// promptFingerprintScratchLimit 是走池化拷贝的最大字段长度；超过它的通常是
// 消息正文或工具输出，单次转换不可避免，直接写。
const promptFingerprintScratchLimit = 64 << 10

// promptFingerprintHasher 以「长度前缀 + 原始字节」把字段流式写入 sha256。
//
// 为什么需要长度前缀：不同字段拼接时必须有边界，否则 {role:"ab",content:"c"}
// 与 {role:"a",content:"bc"} 会产生相同字节流。长度前缀比 JSON 的引号/转义
// 更严格，也更便宜。
type promptFingerprintHasher struct {
	hasher hash.Hash
	length [8]byte
}

func newPromptFingerprintHasher() *promptFingerprintHasher {
	return &promptFingerprintHasher{hasher: sha256.New()}
}

// len8 写入一个 8 字节小端长度（同时承担类型/数量标记的作用）。
func (h *promptFingerprintHasher) len8(value int) {
	binary.LittleEndian.PutUint64(h.length[:], uint64(value))
	_, _ = h.hasher.Write(h.length[:])
}

// str 写入「长度 + 原始字节」。
func (h *promptFingerprintHasher) str(value string) {
	h.len8(len(value))
	if value == "" {
		return
	}
	if len(value) <= promptFingerprintScratchLimit {
		bufp := promptFingerprintScratchPool.Get().(*[]byte)
		buf := (*bufp)[:0]
		if cap(buf) < len(value) {
			buf = make([]byte, 0, len(value))
		}
		buf = append(buf, value...)
		_, _ = h.hasher.Write(buf)
		*bufp = buf[:0]
		promptFingerprintScratchPool.Put(bufp)
		return
	}
	// 超大字段（例如 MB 级工具输出）：单次转换不可避免，直接写，
	// 不再经过 JSON 转义（旧实现的 AppendQuote 正是分配大头）。
	_, _ = h.hasher.Write([]byte(value))
}

// value 写入一个任意 JSON 值的确定性表示。
//
// 只覆盖 encoding/json 反序列化后实际会出现的类型；未知类型退回 JSON，
// 保证确定性（不会被静默忽略）。
func (h *promptFingerprintHasher) value(value interface{}) {
	switch typed := value.(type) {
	case nil:
		h.str("\x00nil")
	case bool:
		if typed {
			h.str("\x00true")
		} else {
			h.str("\x00false")
		}
	case string:
		h.str("\x00string")
		h.str(typed)
	case float64:
		h.str("\x00float64")
		var bits [8]byte
		binary.LittleEndian.PutUint64(bits[:], math.Float64bits(typed))
		_, _ = h.hasher.Write(bits[:])
	case float32:
		h.str("\x00float32")
		var bits [8]byte
		binary.LittleEndian.PutUint64(bits[:], math.Float64bits(float64(typed)))
		_, _ = h.hasher.Write(bits[:])
	case int:
		h.str("\x00int")
		h.len8(typed)
	case int64:
		h.str("\x00int64")
		h.len8(int(typed))
	case json.Number:
		h.str("\x00json_number")
		h.str(string(typed))
	case []interface{}:
		h.str("\x00array")
		h.len8(len(typed))
		for _, item := range typed {
			h.value(item)
		}
	case map[string]interface{}:
		h.str("\x00object")
		// 键必须排序：Go map 迭代顺序随机，不排序会让同一内容产生不同指纹。
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		h.len8(len(keys))
		for _, key := range keys {
			h.str(key)
			h.value(typed[key])
		}
	default:
		h.str("\x00json")
		encoded, err := json.Marshal(typed)
		if err != nil {
			h.str("\x00unencodable")
			return
		}
		h.str(string(encoded))
	}
}

// promptMessageFingerprint 计算提示历史的稳定内容指纹。
//
// 性能契约（2026-10-22 修复）：旧实现把整份 messages 复制成
// []fingerprintMessage 再 json.Marshal，最后对编码结果取 sha256。生产实测
// （session_20261018183040_rPueGv9v，6.7h）该函数单项分配 35.2 GB，是全部
// 分配中最大的单一来源；其中 jsonwire.AppendQuote（转义）贡献 44 GB 的
// slices.Grow 大头。根因是它每次请求被调用 4~6 次（组装 / 观测 / 两次
// 「前后是否变化」比较），每次都复制 + 转义整段历史。
//
// 新实现把字段直接流式写入 sha256：零中间切片、零 JSON 转义、零 map 序列化。
//
// 语义契约不变：相同消息序列 → 相同指纹，不同 → 不同指纹。指纹值是不透明的
// 内容哈希，只用于进程内相等比较（重复工具轮检测、压缩前后对比）以及写入
// usage analytics 记录，不做跨版本匹配，因此算法变更不影响正确性。
func promptMessageFingerprint(messages []types.Message) string {
	if len(messages) == 0 {
		return ""
	}
	h := newPromptFingerprintHasher()
	h.len8(len(messages))
	for index := range messages {
		message := &messages[index]
		h.str(message.Role)
		h.str(message.Content)
		h.str(message.ToolCallID)
		h.len8(len(message.ContentParts))
		for _, part := range message.ContentParts {
			h.str(string(part.Type))
			h.str(part.Text)
			h.str(part.ImageURL)
			h.str(part.MimeType)
			h.str(part.Path)
			h.str(part.Source)
			h.len8(part.Width)
			h.len8(part.Height)
		}
		h.len8(len(message.ToolCalls))
		for _, call := range message.ToolCalls {
			h.str(call.ID)
			h.str(call.Type)
			h.str(call.Name)
			h.str(call.RawInput)
			h.value(call.Args)
		}
	}
	return fmt.Sprintf("%x", h.hasher.Sum(nil))
}

func markSessionCompactionRecoveryInput(seen map[string]struct{}, fingerprint string) bool {
	if seen == nil || strings.TrimSpace(fingerprint) == "" {
		return false
	}
	if _, exists := seen[fingerprint]; exists {
		return false
	}
	seen[fingerprint] = struct{}{}
	return true
}

func compactionRecoveryMadeProgress(runtime *llm.LLMRuntime, before, after []types.Message) bool {
	if len(after) == 0 || promptMessageFingerprint(before) == promptMessageFingerprint(after) {
		return false
	}
	if len(after) < len(before) {
		return true
	}
	if runtime == nil {
		return false
	}
	beforeTokens := estimatePromptMessageTokens(runtime, before)
	afterTokens := estimatePromptMessageTokens(runtime, after)
	return beforeTokens > 0 && afterTokens > 0 && afterTokens < beforeTokens
}

func cloneToolDefinitions(input []types.ToolDefinition) []types.ToolDefinition {
	if len(input) == 0 {
		return nil
	}
	cloned := make([]types.ToolDefinition, len(input))
	for index, tool := range input {
		cloned[index] = types.ToolDefinition{
			Name:        tool.Name,
			Description: tool.Description,
			Parameters:  cloneInterfaceMap(tool.Parameters),
			Metadata:    cloneInterfaceMap(tool.Metadata),
		}
	}
	return cloned
}

func estimateToolDefinitionTokens(runtime *llm.LLMRuntime, tools []types.ToolDefinition) int {
	if runtime == nil || len(tools) == 0 {
		return 0
	}
	encoded, err := json.Marshal(tools)
	if err != nil {
		return 0
	}
	return runtime.CountTokens(string(encoded))
}

func estimatePromptMessageTokens(runtime *llm.LLMRuntime, messages []types.Message) int {
	if runtime == nil || len(messages) == 0 {
		return 0
	}
	return runtime.CountMessagesTokens(messages)
}

// ensureContextLedger lazily loads the host-persisted anchor once per loop
// instance. Returns nil when accounting is disabled (estimate_only).
func (loop *ReActLoop) ensureContextLedger() *contextledger.Ledger {
	if loop == nil || loop.contextLedger == nil {
		return nil
	}
	loop.contextLedgerOnce.Do(func() {
		if loop.config == nil || loop.config.LoadContextUsage == nil {
			return
		}
		if observation, ok := loop.config.LoadContextUsage(); ok {
			loop.contextLedger.Observe(observation)
		}
	})
	return loop.contextLedger
}

// observeContextUsage records one provider-reported request usage as the new
// context anchor. It must be called with the usage of the request that was
// actually sent (never the run-level cumulative usage) and only when the
// provider reported it.
func (loop *ReActLoop) observeContextUsage(req *llm.LLMRequest, responseUsage *types.TokenUsage, usageSource string, epoch int) {
	if loop == nil || req == nil || responseUsage == nil {
		return
	}
	ledger := loop.ensureContextLedger()
	if ledger == nil {
		return
	}
	if strings.TrimSpace(usageSource) != contextledger.SourceProviderReported {
		return
	}
	if strings.TrimSpace(stringValue(req.Metadata[llm.MetadataKeyInternalOperation])) == "compact" {
		// Internal compaction requests must not poison the business anchor.
		return
	}
	promptTokens := responseUsage.InputTotal()
	if promptTokens <= 0 {
		return
	}
	observation := contextledger.Observation{
		PromptTokens:    promptTokens,
		MessageEstimate: estimatePromptMessageTokens(loop.llmRuntime, req.Messages),
		Fingerprint:     promptMessageFingerprint(req.Messages),
		MessageCount:    len(req.Messages),
		ToolFingerprint: ToolDefinitionsFingerprint(req.Tools),
		Epoch:           epoch,
		Provider:        req.Provider,
		Model:           req.Model,
		Source:          contextledger.SourceProviderReported,
	}
	if !ledger.Observe(observation) {
		return
	}
	if loop.config != nil && loop.config.ObserveContextUsage != nil {
		loop.config.ObserveContextUsage(observation)
	}
}

// clearContextLedger drops the in-process anchor after a history rewrite
// (compaction/recovery). The next provider response re-anchors.
func (loop *ReActLoop) clearContextLedger() {
	if loop == nil || loop.contextLedger == nil {
		return
	}
	loop.contextLedger.Clear()
}

// projectPromptTokens returns the token size every pre-send decision must use:
// provider anchor + estimated delta, floored by the local full estimate. Falls
// back to the raw estimate when no anchor exists or accounting is disabled.
func (loop *ReActLoop) projectPromptTokens(messages []types.Message, messageEstimate, toolTokens int, toolFingerprint string, epoch int) (int, contextledger.Projection) {
	messageEstimate = maxIntValue(0, messageEstimate)
	toolTokens = maxIntValue(0, toolTokens)
	estimate := messageEstimate + toolTokens
	ledger := loop.ensureContextLedger()
	if ledger == nil {
		return estimate, contextledger.Projection{
			Tokens:         estimate,
			EstimateTokens: estimate,
			Source:         contextledger.ProjectionEstimated,
			InvalidReason:  "accounting_disabled",
		}
	}
	projection := ledger.Project(contextledger.ProjectInput{
		Messages:        messages,
		MessageEstimate: messageEstimate,
		ToolTokens:      toolTokens,
		ToolFingerprint: toolFingerprint,
		Epoch:           epoch,
		Provider:        loop.requestProvider(),
		Model:           loop.requestModel(),
	})
	return projection.Tokens, projection
}

// addContextProjectionMetadata exposes the E/A/P decision inputs on runtime
// events so any skip/trigger can be explained offline.
func addContextProjectionMetadata(payload map[string]interface{}, projection contextledger.Projection) {
	if payload == nil {
		return
	}
	payload["context_projection_tokens"] = projection.Tokens
	payload["context_projection_source"] = projection.Source
	if projection.EstimateTokens > 0 {
		payload["context_estimate_tokens"] = projection.EstimateTokens
	}
	if projection.Source == contextledger.ProjectionAnchored {
		payload["context_anchor_tokens"] = projection.AnchorTokens
		payload["context_delta_tokens"] = projection.DeltaTokens
	} else if projection.InvalidReason != "" {
		payload["context_projection_invalid_reason"] = projection.InvalidReason
	}
	if projection.Source == contextledger.ProjectionEstimated && projection.Calibration > 1 {
		// The estimated fallback was scaled by the observation's wire-bias
		// ratio (see contextledger); expose it so the gate decision stays
		// explainable offline.
		payload["context_estimate_calibration"] = projection.Calibration
	}
}

// copyContextProjectionFields lifts the E/A/P decision inputs from a metadata
// map (preflightMetadata) onto an event payload so the debug log line and
// offline analysis see them without unpacking nested context_preflight.
func copyContextProjectionFields(target, source map[string]interface{}) {
	if target == nil || source == nil {
		return
	}
	for _, key := range []string{
		"context_projection_tokens",
		"context_projection_source",
		"context_estimate_tokens",
		"context_anchor_tokens",
		"context_delta_tokens",
		"context_projection_invalid_reason",
		"context_estimate_calibration",
	} {
		if value, ok := source[key]; ok && value != nil {
			target[key] = value
		}
	}
}

// emitContextUsageOverBudget reports a provider-counted input that exceeds the
// budget the send gate admitted it against. With provider-first accounting this
// should be rare (the projection compacts first); a firing event means the
// anchor was missing or stale on an oversized request and is the direct
// monitoring signal for the 2026-10-11 failure class.
func (loop *ReActLoop) emitContextUsageOverBudget(sessionID string, step int, preflightMetadata map[string]interface{}, usageSource string, usage *types.TokenUsage) {
	if loop == nil || usage == nil || len(preflightMetadata) == 0 {
		return
	}
	if strings.TrimSpace(usageSource) != contextledger.SourceProviderReported {
		return
	}
	inputTokens := usage.InputTotal()
	if inputTokens <= 0 {
		return
	}
	budget := firstPositiveBudgetMetadataInt(preflightMetadata["effective_input_budget"], preflightMetadata["prompt_budget"])
	if budget <= 0 || inputTokens <= budget {
		return
	}
	payload := map[string]interface{}{
		"step":                           step,
		"provider_reported_input_tokens": inputTokens,
		"input_budget":                   budget,
	}
	copyContextProjectionFields(payload, preflightMetadata)
	if toolTokens := intValue(preflightMetadata["tool_schema_tokens"]); toolTokens > 0 {
		payload["tool_schema_tokens"] = toolTokens
	}
	loop.emitRuntimeEvent("context.usage_over_budget", sessionID, "", payload)
}

func estimatePromptTokenBreakdown(runtime *llm.LLMRuntime, messages []types.Message) (historyTokens, toolResultTokens int) {
	if runtime == nil || len(messages) == 0 {
		return 0, 0
	}
	history := make([]types.Message, 0, len(messages))
	toolResults := make([]types.Message, 0, len(messages))
	for _, message := range messages {
		if strings.EqualFold(strings.TrimSpace(message.Role), "tool") {
			toolResults = append(toolResults, message)
			continue
		}
		history = append(history, message)
	}
	return estimatePromptMessageTokens(runtime, history), estimatePromptMessageTokens(runtime, toolResults)
}

// addImageContentPartMetadata exposes image attachment pressure on preflight
// events. A single inline image is often the dominant, unshrinkable part of an
// oversized prompt; without these fields the failure is indistinguishable from
// ordinary text growth (2026-10-19 incident).
func addImageContentPartMetadata(payload map[string]interface{}, messages []types.Message) {
	if payload == nil || len(messages) == 0 {
		return
	}
	count := 0
	encodedBytes := 0
	estimatedTokens := 0
	for index := range messages {
		for _, part := range messages[index].ContentParts {
			if part.Type != types.ContentPartImage {
				continue
			}
			count++
			encodedBytes += len(part.ImageURL)
			estimatedTokens += tokenestimate.EstimateImagePart(part)
		}
	}
	if count == 0 {
		return
	}
	payload["image_content_part_count"] = count
	payload["image_content_part_bytes"] = encodedBytes
	payload["image_content_part_tokens"] = estimatedTokens
}

// A zero run budget means "not configured", not "exhausted". Omitting the
// numeric field prevents logs and downstream UIs from reporting a false zero.
func addRemainingBudgetMetadata(metadata map[string]interface{}, remainingBudget int) {
	if metadata == nil {
		return
	}
	if remainingBudget > 0 {
		metadata["remaining_budget"] = remainingBudget
		metadata["token_budget_configured"] = true
		return
	}
	delete(metadata, "remaining_budget")
	metadata["token_budget_configured"] = false
}

func mergeHookMetadata(metadata map[string]interface{}, message string, context map[string]string) {
	if len(metadata) == 0 {
		return
	}
	message = strings.TrimSpace(message)
	if message != "" {
		if existing, ok := metadata["hook_message"].(string); ok && strings.TrimSpace(existing) != "" {
			metadata["hook_message"] = strings.TrimSpace(existing) + "\n" + message
		} else {
			metadata["hook_message"] = message
		}
	}
	if len(context) == 0 {
		return
	}
	target, ok := metadata["hook_context"].(map[string]interface{})
	if !ok || target == nil {
		target = make(map[string]interface{}, len(context))
		metadata["hook_context"] = target
	}
	for key, value := range context {
		target[key] = value
	}
}

type promptPreflightBudget struct {
	PromptBudget                         int
	EffectiveInputBudget                 int
	BudgetSource                         string
	BudgetSourceDetail                   string
	BudgetCandidates                     map[string]interface{}
	ResolvedProvider                     string
	ResolvedModel                        string
	ProviderContextLimit                 int
	ProviderOutputLimit                  int
	ModelCapabilityMaxContextTokens      int
	ModelCapabilityAutoCompactRatio      float64
	ModelCapabilityAutoCompactTokenLimit int
	ReservedOutputTokens                 int
}

func (budget promptPreflightBudget) enforcedInputBudget() int {
	if budget.EffectiveInputBudget > 0 && (budget.PromptBudget <= 0 || budget.EffectiveInputBudget < budget.PromptBudget) {
		return budget.EffectiveInputBudget
	}
	return budget.PromptBudget
}

func (budget promptPreflightBudget) Metadata() map[string]interface{} {
	metadata := map[string]interface{}{}
	if budget.PromptBudget > 0 {
		metadata["prompt_budget"] = budget.PromptBudget
	}
	if budget.BudgetSource != "" {
		metadata["budget_source"] = budget.BudgetSource
	}
	if budget.BudgetSourceDetail != "" {
		metadata["budget_source_detail"] = budget.BudgetSourceDetail
	}
	if len(budget.BudgetCandidates) > 0 {
		metadata["budget_candidates"] = cloneInterfaceMap(budget.BudgetCandidates)
	}
	if budget.ResolvedProvider != "" {
		metadata["resolved_provider"] = budget.ResolvedProvider
	}
	if budget.ResolvedModel != "" {
		metadata["resolved_model"] = budget.ResolvedModel
	}
	if budget.ProviderContextLimit > 0 {
		metadata["provider_context_limit"] = budget.ProviderContextLimit
	}
	if budget.ProviderOutputLimit > 0 {
		metadata["provider_output_limit"] = budget.ProviderOutputLimit
	}
	if budget.ModelCapabilityMaxContextTokens > 0 {
		metadata["model_capability_max_context_tokens"] = budget.ModelCapabilityMaxContextTokens
	}
	if budget.ModelCapabilityAutoCompactRatio > 0 {
		metadata["model_capability_auto_compact_ratio"] = budget.ModelCapabilityAutoCompactRatio
	}
	if budget.ModelCapabilityAutoCompactTokenLimit > 0 {
		metadata["model_capability_auto_compact_token_limit"] = budget.ModelCapabilityAutoCompactTokenLimit
	}
	if budget.ReservedOutputTokens > 0 {
		metadata["reserved_output_tokens"] = budget.ReservedOutputTokens
	}
	if budget.EffectiveInputBudget > 0 {
		metadata["effective_input_budget"] = budget.EffectiveInputBudget
	} else if budget.PromptBudget > 0 {
		metadata["effective_input_budget"] = budget.PromptBudget
	}
	if len(metadata) == 0 {
		return nil
	}
	return metadata
}

func (budget *promptPreflightBudget) addCandidate(source string, value int, detail string) {
	if budget == nil || value <= 0 {
		return
	}
	if budget.BudgetCandidates == nil {
		budget.BudgetCandidates = make(map[string]interface{})
	}
	budget.BudgetCandidates[source] = value
	if budget.PromptBudget <= 0 || value < budget.PromptBudget {
		budget.PromptBudget = value
		budget.BudgetSource = source
		budget.BudgetSourceDetail = detail
	}
}

type promptPreflightFailure struct {
	Code                          string
	Reason                        string
	Detail                        string
	SuggestedAction               string
	CanRetryAfterCompaction       bool
	ActiveTurnMessageCount        int
	LatestReplayBlockMessageCount int
}

func (failure promptPreflightFailure) Metadata() map[string]interface{} {
	metadata := map[string]interface{}{
		"failure_reason_code": failure.Code,
		"failure_reason":      failure.Reason,
	}
	if failure.Detail != "" {
		metadata["failure_reason_detail"] = failure.Detail
	}
	if failure.SuggestedAction != "" {
		metadata["suggested_action"] = failure.SuggestedAction
	}
	metadata["can_retry_after_compaction"] = failure.CanRetryAfterCompaction
	if failure.ActiveTurnMessageCount > 0 {
		metadata["active_turn_message_count"] = failure.ActiveTurnMessageCount
	}
	if failure.LatestReplayBlockMessageCount > 0 {
		metadata["latest_replay_block_message_count"] = failure.LatestReplayBlockMessageCount
	}
	return metadata
}

func newPromptPreflightError(
	budget promptPreflightBudget,
	failure promptPreflightFailure,
	promptTokens int,
	activeTurnCompacted bool,
	replacementHistory []types.Message,
) *PromptPreflightError {
	return &PromptPreflightError{
		PromptTokens:                         promptTokens,
		PromptBudget:                         budget.PromptBudget,
		EffectiveInputBudget:                 budget.EffectiveInputBudget,
		ReservedOutputTokens:                 budget.ReservedOutputTokens,
		BudgetSource:                         budget.BudgetSource,
		BudgetSourceDetail:                   budget.BudgetSourceDetail,
		ResolvedProvider:                     budget.ResolvedProvider,
		ResolvedModel:                        budget.ResolvedModel,
		ProviderContextLimit:                 budget.ProviderContextLimit,
		ProviderOutputLimit:                  budget.ProviderOutputLimit,
		ModelCapabilityMaxContextTokens:      budget.ModelCapabilityMaxContextTokens,
		ModelCapabilityAutoCompactRatio:      budget.ModelCapabilityAutoCompactRatio,
		ModelCapabilityAutoCompactTokenLimit: budget.ModelCapabilityAutoCompactTokenLimit,
		Code:                                 failure.Code,
		Reason:                               failure.Reason,
		Detail:                               failure.Detail,
		SuggestedAction:                      failure.SuggestedAction,
		CanRetryAfterCompaction:              failure.CanRetryAfterCompaction,
		ActiveTurnCompacted:                  activeTurnCompacted,
		ActiveTurnMessageCount:               failure.ActiveTurnMessageCount,
		LatestReplayBlockMessageCount:        failure.LatestReplayBlockMessageCount,
		ReplacementHistory:                   cloneMessageHistory(replacementHistory),
	}
}

func (loop *ReActLoop) enforcePromptPreflight(traceID, sessionID string, step int, messages []types.Message, remainingBudget int) ([]types.Message, map[string]interface{}, error) {
	return loop.enforcePromptPreflightWithTools(traceID, sessionID, step, messages, nil, remainingBudget, 0)
}

// imageAttachmentTokenLimit bounds one inline image attachment to a quarter of
// the prompt budget the send gate will enforce. It mirrors the context-manager
// option (context_max_image_attachment_tokens) and falls back to a quarter of
// context_max_prompt_tokens. Non-positive means "no gate".
func (loop *ReActLoop) imageAttachmentTokenLimit() int {
	if loop == nil || loop.agent == nil || loop.agent.config == nil {
		return 0
	}
	if value, ok := contextOptionInt(loop.agent.config.Options, "context_max_image_attachment_tokens"); ok {
		return value
	}
	if value, ok := contextOptionInt(loop.agent.config.Options, "context_max_prompt_tokens"); ok && value > 0 {
		return value / 4
	}
	return 0
}

func (loop *ReActLoop) enforcePromptPreflightWithTools(traceID, sessionID string, step int, messages []types.Message, tools []types.ToolDefinition, remainingBudget int, promptCacheEpoch int) ([]types.Message, map[string]interface{}, error) {
	if len(messages) == 0 || loop == nil || loop.llmRuntime == nil {
		return messages, nil, nil
	}

	budget := resolvePromptPreflightBudget(loop.llmRuntime, loop.agent, loop.config, remainingBudget)
	if budget.PromptBudget <= 0 {
		return messages, nil, nil
	}

	countPromptMessages := func(input []types.Message) int {
		return estimatePromptMessageTokens(loop.llmRuntime, input)
	}
	messageTokensBefore := countPromptMessages(messages)
	historyTokensBefore, toolResultTokensBefore := estimatePromptTokenBreakdown(loop.llmRuntime, messages)
	toolSchemaTokens := estimateToolDefinitionTokens(loop.llmRuntime, tools)
	estimateTokensBefore := messageTokensBefore + toolSchemaTokens
	// The send gate must compare the anchored projection (provider-observed
	// anchor + estimated delta), not the raw full-history estimate: the local
	// estimator measures parsed message content while the provider counts the
	// serialized wire payload. The 2026-10-11 incident gate estimate was
	// 223,594 vs the provider's 262,948 (~1.18x, JSON escaping/structure
	// overhead), so a request passed a 235,929 budget and still overflowed the
	// 262,144 window.
	promptTokensBefore, projection := loop.projectPromptTokens(messages, messageTokensBefore, toolSchemaTokens, ToolDefinitionsFingerprint(tools), promptCacheEpoch)
	preflightMetadata := budget.Metadata()
	if preflightMetadata == nil {
		preflightMetadata = map[string]interface{}{}
	}
	preflightMetadata["prompt_tokens_before"] = promptTokensBefore
	preflightMetadata["message_tokens_before"] = messageTokensBefore
	preflightMetadata["history_tokens"] = historyTokensBefore
	preflightMetadata["tool_result_tokens"] = toolResultTokensBefore
	preflightMetadata["tool_schema_tokens"] = toolSchemaTokens
	preflightMetadata["tool_count"] = len(tools)
	preflightMetadata["estimated_input_tokens"] = estimateTokensBefore
	addImageContentPartMetadata(preflightMetadata, messages)
	addContextProjectionMetadata(preflightMetadata, projection)
	inputBudget := budget.enforcedInputBudget()
	preflightMetadata["compaction_required"] = promptTokensBefore > inputBudget
	if promptTokensBefore > inputBudget {
		preflightMetadata["compaction_reason"] = "estimated_input_exceeds_effective_budget"
	}
	if promptTokensBefore <= 0 || promptTokensBefore <= inputBudget {
		return messages, preflightMetadata, nil
	}

	startedPayload := budget.Metadata()
	if startedPayload == nil {
		startedPayload = map[string]interface{}{}
	}
	startedPayload["trace_id"] = traceID
	startedPayload["step"] = step
	startedPayload["prompt_tokens"] = promptTokensBefore
	startedPayload["message_tokens"] = messageTokensBefore
	startedPayload["tool_schema_tokens"] = toolSchemaTokens
	startedPayload["tool_count"] = len(tools)
	startedPayload["message_count"] = len(messages)
	addImageContentPartMetadata(startedPayload, messages)
	addContextProjectionMetadata(startedPayload, projection)
	addRemainingBudgetMetadata(startedPayload, remainingBudget)
	startedPayload["active_turn_replay"] = true
	loop.emitRuntimeEvent("context.preflight.started", sessionID, "", startedPayload)

	messageBudget := inputBudget - toolSchemaTokens
	if messageBudget <= 0 {
		preflightMetadata["active_turn_compacted"] = false
		failure := buildPromptPreflightFailure(
			"tool_schema_exceeds_budget",
			messages,
			promptTokensBefore,
			inputBudget,
		)
		failureErr := newPromptPreflightError(budget, failure, promptTokensBefore, false, nil)
		failedPayload := cloneInterfaceMap(startedPayload)
		failedPayload["active_turn_compacted"] = false
		addImageContentPartMetadata(failedPayload, messages)
		for key, value := range failureErr.Metadata() {
			failedPayload[key] = value
			preflightMetadata[key] = value
		}
		loop.emitRuntimeEvent("context.preflight.failed", sessionID, "", failedPayload)
		return nil, preflightMetadata, failureErr
	}
	compactedMessages, compacted := historyguard.CompactActiveTurnReplayWithCounter(
		messages,
		historyguard.DefaultActiveTurnReplayMaxBytes,
		messageBudget,
		countPromptMessages,
	)
	preflightMetadata["message_count_before"] = len(messages)

	if compacted {
		messageTokensAfter := countPromptMessages(compactedMessages)
		promptTokensAfter := messageTokensAfter + toolSchemaTokens
		preflightMetadata["active_turn_compacted"] = true
		preflightMetadata["active_turn_prompt_only"] = true
		// Active-turn replay compaction rewrites already-sent history. Treat it as
		// an intentional prompt-cache epoch break, not a silent prefix mutation.
		preflightMetadata["prompt_cache_epoch_break"] = true
		preflightMetadata["prompt_cache_epoch_reason"] = "active_turn_replay_compaction"
		preflightMetadata["prompt_tokens_after"] = promptTokensAfter
		preflightMetadata["message_tokens_after"] = messageTokensAfter
		preflightMetadata["message_count_after"] = len(compactedMessages)
		preflightMetadata["estimated_input_tokens"] = promptTokensAfter
		addImageContentPartMetadata(preflightMetadata, compactedMessages)
		preflightMetadata["compaction_required"] = promptTokensAfter > inputBudget
		if promptTokensAfter <= inputBudget {
			preflightMetadata["compaction_reason"] = "active_turn_replay_compacted"
		}

		compactedPayload := budget.Metadata()
		if compactedPayload == nil {
			compactedPayload = map[string]interface{}{}
		}
		compactedPayload["trace_id"] = traceID
		compactedPayload["step"] = step
		compactedPayload["prompt_tokens_before"] = promptTokensBefore
		compactedPayload["prompt_tokens_after"] = promptTokensAfter
		compactedPayload["message_tokens_before"] = messageTokensBefore
		compactedPayload["message_tokens_after"] = messageTokensAfter
		compactedPayload["tool_schema_tokens"] = toolSchemaTokens
		compactedPayload["tool_count"] = len(tools)
		compactedPayload["message_count_before"] = len(messages)
		compactedPayload["message_count_after"] = len(compactedMessages)
		addImageContentPartMetadata(compactedPayload, compactedMessages)
		addRemainingBudgetMetadata(compactedPayload, remainingBudget)
		compactedPayload["prompt_only"] = true
		compactedPayload["prompt_cache_epoch_break"] = true
		compactedPayload["prompt_cache_epoch_reason"] = "active_turn_replay_compaction"
		loop.emitRuntimeEvent("context.preflight.compacted", sessionID, "", compactedPayload)
		if promptTokensAfter <= inputBudget {
			return compactedMessages, preflightMetadata, nil
		}

		failure := buildPromptPreflightFailure(
			"prompt_still_exceeds_budget_after_compaction",
			compactedMessages,
			promptTokensAfter,
			inputBudget,
		)
		failureErr := newPromptPreflightError(budget, failure, promptTokensAfter, true, nil)
		failedPayload := budget.Metadata()
		if failedPayload == nil {
			failedPayload = map[string]interface{}{}
		}
		failedPayload["trace_id"] = traceID
		failedPayload["step"] = step
		failedPayload["prompt_tokens"] = promptTokensAfter
		failedPayload["message_tokens"] = messageTokensAfter
		failedPayload["tool_schema_tokens"] = toolSchemaTokens
		failedPayload["tool_count"] = len(tools)
		failedPayload["message_count"] = len(compactedMessages)
		addImageContentPartMetadata(failedPayload, compactedMessages)
		addRemainingBudgetMetadata(failedPayload, remainingBudget)
		failedPayload["active_turn_compacted"] = true
		failedPayload["prompt_tokens_before"] = promptTokensBefore
		failedPayload["message_count_before"] = len(messages)
		for key, value := range failureErr.Metadata() {
			failedPayload[key] = value
			preflightMetadata[key] = value
		}
		loop.emitRuntimeEvent("context.preflight.failed", sessionID, "", failedPayload)
		return nil, preflightMetadata, failureErr
	}

	preflightMetadata["active_turn_compacted"] = false
	failure := buildPromptPreflightFailure(
		"active_turn_not_compactable",
		messages,
		promptTokensBefore,
		inputBudget,
	)
	failureErr := newPromptPreflightError(budget, failure, promptTokensBefore, false, nil)
	failedPayload := budget.Metadata()
	if failedPayload == nil {
		failedPayload = map[string]interface{}{}
	}
	failedPayload["trace_id"] = traceID
	failedPayload["step"] = step
	failedPayload["prompt_tokens"] = promptTokensBefore
	failedPayload["message_tokens"] = messageTokensBefore
	failedPayload["tool_schema_tokens"] = toolSchemaTokens
	failedPayload["tool_count"] = len(tools)
	failedPayload["message_count"] = len(messages)
	addImageContentPartMetadata(failedPayload, messages)
	addRemainingBudgetMetadata(failedPayload, remainingBudget)
	failedPayload["active_turn_compacted"] = false
	for key, value := range failureErr.Metadata() {
		failedPayload[key] = value
		preflightMetadata[key] = value
	}
	loop.emitRuntimeEvent("context.preflight.failed", sessionID, "", failedPayload)
	return nil, preflightMetadata, failureErr
}

func (loop *ReActLoop) trySessionCompactionRecovery(ctx context.Context, sessionID, traceID string, step int, history []types.Message, budgetMetadata map[string]interface{}, promptCacheEpoch int) ([]types.Message, bool, error) {
	if loop == nil || loop.agent == nil || loop.llmRuntime == nil || len(history) == 0 {
		return nil, false, nil
	}

	runtime := compactruntime.New(loop.llmRuntime, loop.agent.GetContextManager())
	provider := ""
	model := ""
	provider = loop.requestProvider()
	model = loop.requestModel()

	recoveryTools := frozenTurnToolSurface(ctx)
	messageTokens := loop.llmRuntime.CountMessagesTokens(history)
	projectedTokens, projection := loop.projectPromptTokens(history, messageTokens, estimateToolDefinitionTokens(loop.llmRuntime, recoveryTools), ToolDefinitionsFingerprint(recoveryTools), promptCacheEpoch)
	startedPayload := map[string]interface{}{
		"session_id":    sessionID,
		"trace_id":      traceID,
		"step":          step,
		"phase":         compactruntime.PhasePreTurn,
		"mode":          compactruntime.ModeLocal,
		"reason":        "prompt_preflight_recovery",
		"provider":      provider,
		"model":         model,
		"message_count": len(history),
		"token_before":  projectedTokens,
	}
	addContextProjectionMetadata(startedPayload, projection)
	for key, value := range budgetMetadata {
		if value == nil {
			continue
		}
		startedPayload[key] = value
	}
	if window := firstPositiveBudgetMetadataInt(
		budgetMetadata["context_window_tokens"],
		budgetMetadata["max_context_tokens"],
		budgetMetadata["model_capability_max_context_tokens"],
		budgetMetadata["provider_context_limit"],
	); window > 0 {
		startedPayload["context_window_tokens"] = window
	}
	loop.emitRuntimeEvent("session_compact_started", sessionID, "", startedPayload)

	if allow, blockMsg := loop.agent.dispatchPreCompactHook(ctx, startedPayload); !allow {
		skippedPayload := cloneInterfaceMap(startedPayload)
		skippedPayload["reason"] = "pre_compact_hook_blocked"
		if strings.TrimSpace(blockMsg) != "" {
			skippedPayload["hook_message"] = strings.TrimSpace(blockMsg)
		}
		loop.emitRuntimeEvent("session_compact_skipped", sessionID, "", skippedPayload)
		return nil, false, nil
	}

	result, status, err := runtime.MaybeCompact(ctx, compactruntime.Request{
		SessionID:             sessionID,
		TaskID:                sessionID,
		Provider:              provider,
		Model:                 model,
		Mode:                  compactruntime.ModeLocal,
		Force:                 true,
		History:               cloneMessageHistory(history),
		ReplacementTokenLimit: compactRecoveryMessageTokenLimit(budgetMetadata),
		Phase:                 compactruntime.PhasePreTurn,
		CountTokens: func(messages []types.Message) int {
			return estimatePromptMessageTokens(loop.llmRuntime, messages)
		},
		Tools: frozenTurnToolSurface(ctx),
	})
	if err != nil {
		failedPayload := cloneInterfaceMap(startedPayload)
		failedPayload["reason"] = firstNonEmptyTrimmed(status.Reason, "session_compaction_failed")
		failedPayload["error"] = err.Error()
		failedPayload["trigger_token_limit"] = status.TriggerTokenLimit
		failedPayload["max_context_tokens"] = status.MaxContextTokens
		loop.emitRuntimeEvent("session_compact_failed", sessionID, "", failedPayload)
		return nil, false, err
	}
	if result == nil || len(result.ReplacementHistory) == 0 {
		skippedPayload := cloneInterfaceMap(startedPayload)
		skippedPayload["reason"] = firstNonEmptyTrimmed(status.Reason, "no_replacement_history")
		skippedPayload["trigger_token_limit"] = status.TriggerTokenLimit
		skippedPayload["max_context_tokens"] = status.MaxContextTokens
		loop.emitRuntimeEvent("session_compact_skipped", sessionID, "", skippedPayload)
		return nil, false, nil
	}

	completedPayload := cloneInterfaceMap(startedPayload)
	completedPayload["mode"] = firstNonEmptyTrimmed(result.Mode, status.Mode)
	completedPayload["reason"] = firstNonEmptyTrimmed(status.Reason, "recovered")
	completedPayload["token_after"] = result.TokenAfter
	completedPayload["compacted_messages"] = result.CompactedMessages
	completedPayload["message_count_after"] = len(result.ReplacementHistory)
	// Compaction rewrites only the request projection; canonical memory sources
	// are untouched.
	completedPayload["canonical_transcript_changed"] = false
	completedPayload["trigger_token_limit"] = result.TriggerTokenLimit
	completedPayload["max_context_tokens"] = result.MaxContextTokens
	if result.Usage != nil {
		completedPayload["usage_prompt_tokens"] = result.Usage.PromptTokens
		completedPayload["usage_completion_tokens"] = result.Usage.CompletionTokens
		completedPayload["usage_total_tokens"] = result.Usage.TotalTokens
		if result.Usage.CachedTokens > 0 {
			completedPayload["usage_cached_tokens"] = result.Usage.CachedTokens
		}
		cacheReadTokens := result.Usage.CacheReadTokens
		if cacheReadTokens == 0 {
			cacheReadTokens = result.Usage.CachedTokens
		}
		if cacheReadTokens > 0 {
			completedPayload["usage_cache_read_tokens"] = cacheReadTokens
		}
		if result.Usage.CacheCreationTokens > 0 {
			completedPayload["usage_cache_creation_tokens"] = result.Usage.CacheCreationTokens
		}
		if result.Usage.UncachedInputTokens > 0 {
			completedPayload["usage_uncached_input_tokens"] = result.Usage.UncachedInputTokens
		}
		if result.Usage.CacheMissTokens > 0 {
			completedPayload["usage_cache_miss_tokens"] = result.Usage.CacheMissTokens
		}
		if result.Usage.CacheMissReported {
			completedPayload["usage_cache_miss_reported"] = true
		}
		if result.Usage.InputTotalTokens > 0 {
			completedPayload["usage_input_total_tokens"] = result.Usage.InputTotalTokens
		}
		completedPayload["usage_cache_read_reported"] = result.Usage.CacheReadReported || result.Usage.CachedTokens > 0
		if result.Usage.ReasoningTokens > 0 {
			completedPayload["usage_reasoning_tokens"] = result.Usage.ReasoningTokens
		}
	}
	if result.UsageSource != "" {
		completedPayload["usage_source"] = result.UsageSource
	}
	if len(result.CheckpointIDs) > 0 {
		completedPayload["checkpoint_ids"] = append([]string(nil), result.CheckpointIDs...)
		completedPayload["checkpoint_id"] = result.CheckpointIDs[len(result.CheckpointIDs)-1]
	}
	if result.MemoryRefresh != nil {
		completedPayload["memory_refresh"] = result.MemoryRefresh
		completedPayload["memory_refresh_degraded"] = result.MemoryRefresh.Degraded
	}
	loop.emitRuntimeEvent("session_compact_completed", sessionID, "", completedPayload)
	loop.agent.dispatchPostCompactHook(ctx, completedPayload)
	loop.clearContextLedger()

	return cloneMessageHistory(result.ReplacementHistory), true, nil
}

func (loop *ReActLoop) tryActiveTurnSemanticCompaction(ctx context.Context, sessionID, traceID string, step int, history []types.Message, toolSchemaTokens int, toolFingerprint string, observedUsage *types.TokenUsage, promptCacheEpoch int, phase, reason string) ([]types.Message, *types.TokenUsage, bool, error) {
	if loop == nil || loop.agent == nil || loop.llmRuntime == nil || len(history) == 0 {
		return nil, nil, false, nil
	}

	budget := resolveContextBuildPromptBudget(loop.llmRuntime, loop.agent, loop.config)
	if budget.PromptBudget <= 0 {
		return nil, nil, false, nil
	}
	// Gate on the enforced input budget (window − reserved output), not the raw
	// prompt budget: the send gate measures messages + tool schemas against it,
	// and compacting against a looser number leaves the request rejected before
	// it is sent (2026-09-28 incident).
	inputBudget := budget.enforcedInputBudget()
	if inputBudget <= 0 {
		inputBudget = budget.PromptBudget
	}
	messageTokens := estimatePromptMessageTokens(loop.llmRuntime, history)
	// Trigger on the anchored projection (provider anchor + estimated delta).
	// The observed usage parameter is only an eligibility input; the raw
	// estimate is not allowed to gate the trigger (2026-10-11 incident).
	promptTokens, projection := loop.projectPromptTokens(history, messageTokens, toolSchemaTokens, toolFingerprint, promptCacheEpoch)
	if promptTokens <= inputBudget || !activeTurnSemanticCompactionEligible(budget, observedUsage) {
		return nil, nil, false, nil
	}

	replacementTokenLimit := inputBudget - maxIntValue(0, toolSchemaTokens)
	if replacementTokenLimit <= 0 {
		replacementTokenLimit = 1
	}
	provider := loop.requestProvider()
	model := loop.requestModel()
	phase = firstNonEmptyTrimmed(phase, compactruntime.PhaseMidTurn)
	reason = firstNonEmptyTrimmed(reason, "context_limit")
	eventPrefix := "context.mid_turn_compact"
	if phase == compactruntime.PhasePreTurn {
		eventPrefix = "context.pre_turn_compact"
	}
	startedPayload := budget.Metadata()
	if startedPayload == nil {
		startedPayload = map[string]interface{}{}
	}
	startedPayload["session_id"] = sessionID
	startedPayload["trace_id"] = traceID
	startedPayload["step"] = step
	startedPayload["phase"] = phase
	startedPayload["mode"] = compactruntime.ModeAuto
	startedPayload["reason"] = reason
	startedPayload["provider"] = provider
	startedPayload["model"] = model
	startedPayload["message_count"] = len(history)
	startedPayload["message_tokens"] = messageTokens
	startedPayload["tool_schema_tokens"] = toolSchemaTokens
	startedPayload["prompt_tokens"] = promptTokens
	addContextProjectionMetadata(startedPayload, projection)
	startedPayload["replacement_token_limit"] = replacementTokenLimit
	startedPayload["prompt_only"] = true
	startedPayload["durable_history_replaced"] = false
	loop.emitRuntimeEvent(eventPrefix+".started", sessionID, "", startedPayload)

	if allow, blockMsg := loop.agent.dispatchPreCompactHook(ctx, startedPayload); !allow {
		skippedPayload := cloneInterfaceMap(startedPayload)
		skippedPayload["reason"] = "pre_compact_hook_blocked"
		if strings.TrimSpace(blockMsg) != "" {
			skippedPayload["hook_message"] = strings.TrimSpace(blockMsg)
		}
		loop.emitRuntimeEvent(eventPrefix+".skipped", sessionID, "", skippedPayload)
		return nil, nil, false, nil
	}

	taskID := sessionID
	if loop.agent.config != nil {
		taskID = firstNonEmptyTrimmed(optionString(loop.agent.config.Options, "task_id"), taskID)
	}
	runtime := compactruntime.New(loop.llmRuntime, loop.agent.GetContextManager())
	compactRequest := compactruntime.Request{
		SessionID:             sessionID,
		TaskID:                taskID,
		Provider:              provider,
		Model:                 model,
		Mode:                  compactruntime.ModeAuto,
		Force:                 true,
		History:               cloneMessageHistory(history),
		ReplacementTokenLimit: replacementTokenLimit,
		Phase:                 phase,
		CountTokens: func(messages []types.Message) int {
			return estimatePromptMessageTokens(loop.llmRuntime, messages)
		},
		ObservedTokens:    promptTokens,
		HasObservedTokens: true,
		InputBudget:       budget.enforcedInputBudget(),
		ToolSchemaTokens:  maxIntValue(0, toolSchemaTokens),
		Tools:             frozenTurnToolSurface(ctx),
	}
	result, status, err := runtime.MaybeCompact(ctx, compactRequest)
	if status.Mode == compactruntime.ModeRemote && (err != nil || result == nil || len(result.ReplacementHistory) == 0) && ctx.Err() == nil {
		fallbackPayload := cloneInterfaceMap(startedPayload)
		fallbackPayload["from_mode"] = compactruntime.ModeRemote
		fallbackPayload["to_mode"] = compactruntime.ModeLocal
		fallbackPayload["reason"] = firstNonEmptyTrimmed(status.Reason, "remote_compaction_unavailable")
		if err != nil {
			fallbackPayload["error"] = err.Error()
		}
		loop.emitRuntimeEvent(eventPrefix+".fallback", sessionID, "", fallbackPayload)
		compactRequest.Mode = compactruntime.ModeLocal
		result, status, err = runtime.MaybeCompact(ctx, compactRequest)
	}
	if err != nil {
		failedPayload := cloneInterfaceMap(startedPayload)
		failedPayload["reason"] = firstNonEmptyTrimmed(status.Reason, "semantic_compaction_failed")
		failedPayload["error"] = err.Error()
		loop.emitRuntimeEvent(eventPrefix+".failed", sessionID, "", failedPayload)
		return nil, nil, false, err
	}
	if result == nil || len(result.ReplacementHistory) == 0 || !compactionRecoveryMadeProgress(loop.llmRuntime, history, result.ReplacementHistory) {
		skippedPayload := cloneInterfaceMap(startedPayload)
		skippedPayload["reason"] = firstNonEmptyTrimmed(status.Reason, "replacement_did_not_reduce_context")
		loop.emitRuntimeEvent(eventPrefix+".skipped", sessionID, "", skippedPayload)
		return nil, nil, false, nil
	}

	completedPayload := cloneInterfaceMap(startedPayload)
	completedPayload["mode"] = firstNonEmptyTrimmed(result.Mode, status.Mode)
	completedPayload["token_after"] = result.TokenAfter
	completedPayload["message_count_after"] = len(result.ReplacementHistory)
	completedPayload["compacted_messages"] = result.CompactedMessages
	completedPayload["usage_source"] = result.UsageSource
	summarySource := midTurnCompactionSummarySource(result)
	completedPayload["summary_source"] = summarySource
	completedPayload["semantic_checkpoint"] = summarySource != "deterministic_fallback"
	if summarySource == "deterministic_fallback" {
		completedPayload["reason"] = "deterministic_checkpoint_fallback_installed"
	} else {
		completedPayload["reason"] = "semantic_checkpoint_installed"
	}
	if len(result.CheckpointIDs) > 0 {
		completedPayload["checkpoint_ids"] = append([]string(nil), result.CheckpointIDs...)
		completedPayload["checkpoint_id"] = result.CheckpointIDs[len(result.CheckpointIDs)-1]
	}
	if result.Usage != nil {
		completedPayload["usage_prompt_tokens"] = result.Usage.PromptTokens
		completedPayload["usage_completion_tokens"] = result.Usage.CompletionTokens
		completedPayload["usage_total_tokens"] = result.Usage.TotalTokens
		if result.Usage.UncachedInputTokens > 0 {
			completedPayload["usage_uncached_input_tokens"] = result.Usage.UncachedInputTokens
		}
		if result.Usage.InputTotalTokens > 0 {
			completedPayload["usage_input_total_tokens"] = result.Usage.InputTotalTokens
		}
	}
	if result.MemoryRefresh != nil {
		completedPayload["memory_refresh"] = result.MemoryRefresh
		completedPayload["memory_refresh_degraded"] = result.MemoryRefresh.Degraded
	}
	loop.emitRuntimeEvent(eventPrefix+".completed", sessionID, "", completedPayload)
	loop.agent.dispatchPostCompactHook(ctx, completedPayload)
	// The replacement history rewrote the prompt prefix; the old anchor no
	// longer describes the next request. The next provider response re-anchors.
	loop.clearContextLedger()
	return cloneMessageHistory(result.ReplacementHistory), result.Usage, true, nil
}

func activeTurnSemanticCompactionEligible(budget promptPreflightBudget, observedUsage *types.TokenUsage) bool {
	if budget.ModelCapabilityAutoCompactTokenLimit > 0 || budget.ModelCapabilityMaxContextTokens > 0 {
		return true
	}
	return observedUsage != nil && observedUsage.PromptTokens > 0 && budget.ProviderContextLimit > 0
}

func midTurnCompactionSummarySource(result *compactruntime.Result) string {
	if result == nil {
		return "unknown"
	}
	if strings.EqualFold(strings.TrimSpace(result.Mode), compactruntime.ModeRemote) {
		return "remote"
	}
	for index := len(result.ReplacementHistory) - 1; index >= 0; index-- {
		message := result.ReplacementHistory[index]
		if strings.EqualFold(strings.TrimSpace(message.Metadata.GetString("context_stage", "")), "compaction") {
			return firstNonEmptyTrimmed(message.Metadata.GetString("summary_source", ""), "provider")
		}
	}
	return "provider"
}

func maxIntValue(left, right int) int {
	if left > right {
		return left
	}
	return right
}

func compactRecoveryMessageTokenLimit(metadata map[string]interface{}) int {
	// Fit the replacement to the budget the prompt preflight gate actually
	// enforces: the effective input budget (window − reserved output) when
	// known, falling back to the prompt budget, minus the frozen tool surface's
	// share. Using the raw prompt budget left the replacement above the gate
	// (2026-09-28 incident: 108800 − 17873 = 90927 > 96000 − 17873 = 78127),
	// so a "successful" recovery could still be rejected before the next send.
	limit := firstPositiveBudgetMetadataInt(metadata["effective_input_budget"])
	if limit <= 0 {
		limit = firstPositiveBudgetMetadataInt(metadata["prompt_budget"])
	}
	if limit <= 0 {
		return 0
	}
	if toolTokens := intValue(metadata["tool_schema_tokens"]); toolTokens > 0 {
		limit -= toolTokens
	}
	if limit <= 0 {
		return 1
	}
	return limit
}

func firstPositiveBudgetMetadataInt(values ...interface{}) int {
	for _, value := range values {
		if number := intValue(value); number > 0 {
			return number
		}
	}
	return 0
}

func buildPromptPreflightFailure(code string, messages []types.Message, promptTokens, promptBudget int) promptPreflightFailure {
	failure := promptPreflightFailure{
		Code:                          strings.TrimSpace(code),
		ActiveTurnMessageCount:        activeTurnMessageCount(messages),
		LatestReplayBlockMessageCount: latestReplayBlockMessageCount(messages),
	}

	switch failure.Code {
	case "tool_schema_exceeds_budget":
		failure.Reason = "tool definitions exceed the prompt budget"
		failure.Detail = fmt.Sprintf("messages plus tool definitions require %d tokens, exceeding prompt budget %d before the provider request is sent", promptTokens, promptBudget)
		failure.SuggestedAction = "请缩小工具白名单、精简工具 Schema，或提高 prompt 预算。"
	case "active_turn_not_compactable":
		failure.Reason = "active-turn replay cannot be compacted further"
		failure.Detail = fmt.Sprintf("prompt tokens %d exceed budget %d, and no earlier replay block remains available for compaction", promptTokens, promptBudget)
		failure.SuggestedAction = "请减少更早历史、提高 prompt 预算，或开启新的用户轮次。"
	case "prompt_still_exceeds_budget_after_compaction":
		failure.Reason = "prompt budget still exceeded after active-turn compaction"
		failure.Detail = fmt.Sprintf("prompt tokens %d still exceed budget %d after compacting older replay in the current turn", promptTokens, promptBudget)
		failure.SuggestedAction = "请继续收缩上下文层、提高预算，或从新的轮次继续。"
	default:
		failure.Reason = "prompt exceeds budget before send"
		failure.Detail = fmt.Sprintf("prompt tokens %d exceed budget %d before the provider request is sent", promptTokens, promptBudget)
		failure.SuggestedAction = "请减少 prompt 尺寸或降低上下文保留。"
	}

	return failure
}

func resolveContextBuildPromptBudget(runtime *llm.LLMRuntime, agent *Agent, loopConfig *LoopReActConfig) promptPreflightBudget {
	return resolvePromptPreflightBudget(runtime, agent, loopConfig, 0)
}

// CompactTriggerBudget exposes the prompt preflight gate's input budget and the
// frozen tool surface's token estimate so session compaction can trigger on the
// same quantity the gate admits:
//
//	trigger = min(prompt budget, window − reserved output) − tool schema tokens
//
// Without the alignment the capability-derived trigger (window × ratio,
// messages only) sits above the gate and a history can read "below_limit" while
// the next provider request is rejected before it is sent (2026-09-28
// incident: trigger 108800, gate 96000, prompt 116025 with 128 messages).
// A non-positive budget means "not resolvable"; callers keep the capability
// trigger.
func CompactTriggerBudget(runtime *llm.LLMRuntime, agent *Agent, tools []types.ToolDefinition) (int, int) {
	budget := resolvePromptPreflightBudget(runtime, agent, nil, 0)
	return budget.enforcedInputBudget(), estimateToolDefinitionTokens(runtime, tools)
}

func resolvePromptPreflightBudget(runtime *llm.LLMRuntime, agent *Agent, loopConfig *LoopReActConfig, remainingBudget int) promptPreflightBudget {
	budget := promptPreflightBudget{}
	if agent != nil && agent.config != nil {
		budget.ReservedOutputTokens = resolveLoopMaxTokens(agent.config.DefaultMaxTokens, remainingBudget)
	}

	managerBudget := 0
	hasManagerBudget := false
	explicitContextBudget, hasExplicitContextBudget := promptPreflightContextBudgetOverride(agent)
	if agent != nil {
		if manager := agent.GetContextManager(); manager != nil && manager.Budget.MaxPromptTokens > 0 {
			managerBudget = manager.Budget.MaxPromptTokens
			hasManagerBudget = true
		}
	}
	if hasExplicitContextBudget {
		budget.addCandidate(
			"context_max_prompt_tokens",
			explicitContextBudget,
			"runtime context maxPromptTokens",
		)
	}

	hasResolvedPromptLimit := budget.PromptBudget > 0
	if hasExplicitContextBudget {
		hasResolvedPromptLimit = true
	}

	addFallbackPromptBudget := func() {
		source, value, detail := resolvePromptFallbackBudget(agent, managerBudget, hasManagerBudget)
		if value <= 0 {
			return
		}
		budget.addCandidate(source, value, detail)
	}

	resolvedProvider, resolvedModel := resolvePromptPreflightProviderModel(runtime, agent, loopConfig)
	budget.ResolvedProvider = resolvedProvider
	budget.ResolvedModel = resolvedModel

	if provider := resolvePromptPreflightProvider(runtime, resolvedProvider, resolvedModel); provider != nil {
		if caps := provider.GetCapabilities(); caps != nil {
			budget.ProviderContextLimit = caps.MaxContextTokens
			budget.ProviderOutputLimit = caps.MaxOutputTokens
		}
	}

	if runtime != nil {
		resolvedCapabilityProvider, resolvedCapabilityModel, capability, ok := llm.ResolveRuntimeModelCapability(runtime, resolvedProvider, resolvedModel)
		capabilityAddedPromptLimit := false
		if ok {
			if resolvedCapabilityProvider != "" {
				budget.ResolvedProvider = resolvedCapabilityProvider
			}
			if resolvedCapabilityModel != "" {
				budget.ResolvedModel = resolvedCapabilityModel
			}
			budget.ModelCapabilityMaxContextTokens = capability.MaxContextTokens
			budget.ModelCapabilityAutoCompactTokenLimit = capability.AutoCompactTokenLimit
			if capability.AutoCompactTokenLimit > 0 {
				value := capability.AutoCompactTokenLimit
				if capability.MaxContextTokens > 0 && value > capability.MaxContextTokens {
					value = capability.MaxContextTokens
				}
				budget.addCandidate(
					"model_capability_auto_compact_token_limit",
					value,
					"provider/model capability auto_compact_token_limit",
				)
				hasResolvedPromptLimit = true
				capabilityAddedPromptLimit = true
			} else if capability.MaxContextTokens > 0 {
				ratio := capability.AutoCompactRatio
				if ratio <= 0 || ratio >= 1 {
					ratio = defaultPromptPreflightAutoCompactRatio
				}
				budget.ModelCapabilityAutoCompactRatio = ratio
				value := int(math.Floor(float64(capability.MaxContextTokens) * ratio))
				if value <= 0 || value > capability.MaxContextTokens {
					value = capability.MaxContextTokens
				}
				budget.addCandidate(
					"model_capability_context_ratio",
					value,
					fmt.Sprintf("floor(model capability max_context_tokens * %.2f)", ratio),
				)
				hasResolvedPromptLimit = true
				capabilityAddedPromptLimit = true
			}
		}
		if (!ok || !capabilityAddedPromptLimit) && budget.ProviderContextLimit > 0 {
			value := int(math.Floor(float64(budget.ProviderContextLimit) * defaultPromptPreflightAutoCompactRatio))
			if value <= 0 || value > budget.ProviderContextLimit {
				value = budget.ProviderContextLimit
			}
			budget.addCandidate(
				"provider_context_limit_default_ratio",
				value,
				fmt.Sprintf("floor(provider max_context_tokens * %.2f)", defaultPromptPreflightAutoCompactRatio),
			)
			hasResolvedPromptLimit = true
		}
	}
	contextWindow := budget.ModelCapabilityMaxContextTokens
	if contextWindow <= 0 {
		contextWindow = budget.ProviderContextLimit
	}
	budget.EffectiveInputBudget = budget.PromptBudget
	if contextWindow > 0 && budget.ReservedOutputTokens > 0 {
		remainingInput := contextWindow - budget.ReservedOutputTokens
		if remainingInput > 0 && (budget.EffectiveInputBudget <= 0 || remainingInput < budget.EffectiveInputBudget) {
			budget.EffectiveInputBudget = remainingInput
		}
	}

	if !hasResolvedPromptLimit {
		addFallbackPromptBudget()
	}

	if remainingBudget > 0 {
		budget.addCandidate(
			"remaining_budget",
			remainingBudget,
			"remaining token budget for current run",
		)
	}
	if budget.EffectiveInputBudget <= 0 || (budget.PromptBudget > 0 && budget.PromptBudget < budget.EffectiveInputBudget) {
		budget.EffectiveInputBudget = budget.PromptBudget
	}

	return budget
}

func resolvePromptFallbackBudget(agent *Agent, managerBudget int, hasManagerBudget bool) (string, int, string) {
	if agent != nil && agent.config != nil {
		if value, ok := contextOptionInt(agent.config.Options, "context_fallback_max_prompt_tokens"); ok {
			return "context_fallback_max_prompt_tokens", value, "runtime context fallbackMaxPromptTokens"
		}
	}
	if hasManagerBudget && managerBudget > contextmgr.DefaultFallbackMaxPromptTokens {
		return "context_max_prompt_tokens", managerBudget, "context manager budget max_prompt_tokens fallback"
	}
	return "default_context_fallback_max_prompt_tokens", contextmgr.DefaultFallbackMaxPromptTokens, "contextmgr.DefaultFallbackMaxPromptTokens"
}

func promptPreflightContextBudgetOverride(agent *Agent) (int, bool) {
	if agent == nil || agent.config == nil || len(agent.config.Options) == 0 {
		return 0, false
	}
	return contextOptionInt(agent.config.Options, "context_max_prompt_tokens")
}

func resolvePromptPreflightProviderModel(runtime *llm.LLMRuntime, agent *Agent, loopConfig *LoopReActConfig) (string, string) {
	providerName := ""
	model := ""
	if loopConfig != nil {
		providerName = strings.TrimSpace(loopConfig.Provider)
		model = strings.TrimSpace(loopConfig.Model)
	}
	if agent != nil && agent.config != nil {
		if providerName == "" {
			providerName = strings.TrimSpace(agent.config.Provider)
		}
		if model == "" {
			model = strings.TrimSpace(agent.config.Model)
		}
	}
	if runtime != nil {
		if resolved := runtime.ResolveProviderName(providerName); resolved != "" {
			providerName = resolved
		}
		if providerName == "" {
			providerName = runtime.ResolveProviderName(model)
		}
		if providerName == "" {
			providerName = strings.TrimSpace(runtime.DefaultProvider())
		}
		if model == "" {
			model = strings.TrimSpace(runtime.DefaultModel())
		}
	}
	return strings.TrimSpace(providerName), strings.TrimSpace(model)
}

func resolvePromptPreflightProvider(runtime *llm.LLMRuntime, providerName, model string) llm.Provider {
	if runtime == nil {
		return nil
	}
	if providerName != "" {
		if provider, err := runtime.GetProvider(providerName); err == nil && provider != nil {
			return provider
		}
	}
	if model != "" {
		if provider, err := runtime.GetProvider(model); err == nil && provider != nil {
			return provider
		}
	}
	return nil
}

func latestActiveTurnUserIndex(messages []types.Message) int {
	for index := len(messages) - 1; index >= 0; index-- {
		if messages[index].Role == "user" {
			return index
		}
	}
	return -1
}

func activeTurnMessageCount(messages []types.Message) int {
	userIndex := latestActiveTurnUserIndex(messages)
	if userIndex < 0 || userIndex >= len(messages)-1 {
		return 0
	}
	return len(messages) - userIndex - 1
}

func latestReplayBlockMessageCount(messages []types.Message) int {
	userIndex := latestActiveTurnUserIndex(messages)
	if userIndex < 0 || userIndex >= len(messages)-1 {
		return 0
	}
	start := latestActiveTurnReplayBlockStart(messages, userIndex)
	if start < userIndex+1 || start > len(messages) {
		return 0
	}
	return len(messages) - start
}

func latestActiveTurnReplayBlockStart(messages []types.Message, userIndex int) int {
	if userIndex < 0 || userIndex >= len(messages)-1 {
		return len(messages)
	}

	index := len(messages) - 1
	for index > userIndex && messages[index].Role == "tool" {
		index--
	}
	if index <= userIndex {
		return userIndex + 1
	}
	if messages[index].Role == "assistant" && len(messages[index].ToolCalls) > 0 {
		return index
	}
	return index
}

func resolveLoopMaxTokens(defaultMaxTokens int, remainingBudget int) int {
	maxTokens := defaultMaxTokens
	if remainingBudget > 0 && (maxTokens <= 0 || remainingBudget < maxTokens) {
		maxTokens = remainingBudget
	}
	return maxTokens
}

func responseFinishReason(response *llm.LLMResponse) string {
	if response == nil {
		return ""
	}
	if reason := strings.TrimSpace(response.FinishReason); reason != "" {
		return reason
	}
	if len(response.Metadata) == 0 {
		return ""
	}
	if reason, ok := response.Metadata["finish_reason"].(string); ok {
		return strings.TrimSpace(reason)
	}
	return ""
}

// shouldEscalateMaxOutputTokens reports whether a successful response was
// truncated by the request max_tokens budget and is eligible for a one-shot
// escalate retry (Claude Code max_output_tokens_escalate).
func shouldEscalateMaxOutputTokens(req *llm.LLMRequest, response *llm.LLMResponse) bool {
	if req == nil || response == nil {
		return false
	}
	if req.Metadata != nil {
		if escalated, _ := req.Metadata["max_output_tokens_escalated"].(bool); escalated {
			return false
		}
	}
	// Only escalate the capped slot-reservation default, not explicit large budgets.
	if req.MaxTokens <= 0 || req.MaxTokens > llm.CappedDefaultMaxTokens {
		return false
	}
	if !llm.IsMaxOutputTokensStop(responseFinishReason(response)) {
		return false
	}
	return llm.EscalatedRequestMaxTokens(req.MaxTokens, 0) > req.MaxTokens
}

// shouldEscalateTruncatedToolCallBudget reports whether a tool-call truncation
// reported through the error channel was caused by the output budget
// (finish_reason=length) rather than a degenerate JSON literal. Replaying the
// same capped budget would truncate again, so the request is eligible for the
// same one-shot 8k→64k escalation as shouldEscalateMaxOutputTokens; the only
// difference is where the signal lives (in the error object, because the
// truncated response never reached the caller). Two error shapes carry it: the
// adapter's MalformedToolCallError with Truncated set (arguments cut mid-JSON)
// and the aggregate validator's truncated_tool_call reason (response discarded
// while a tool call was still open). Degenerate JSON literals stay on the
// sampling-retry + re-prompt path and must not widen the budget.
func shouldEscalateTruncatedToolCallBudget(req *llm.LLMRequest, err error) bool {
	if req == nil || err == nil {
		return false
	}
	var malformed *llmadapter.MalformedToolCallError
	truncated := stderrors.As(err, &malformed) && malformed.Truncated
	if !truncated && !llm.IsTruncatedToolCallError(err) {
		return false
	}
	if req.Metadata != nil {
		if escalated, _ := req.Metadata["max_output_tokens_escalated"].(bool); escalated {
			return false
		}
	}
	// Only escalate the capped slot-reservation default, not explicit large budgets.
	if req.MaxTokens <= 0 || req.MaxTokens > llm.CappedDefaultMaxTokens {
		return false
	}
	return llm.EscalatedRequestMaxTokens(req.MaxTokens, 0) > req.MaxTokens
}

func generatedImageOutputDirForAgentSession(agent *Agent, sessionID string) string {
	sessionID = sanitizeGeneratedImageSessionID(sessionID)
	if sessionID == "" {
		return ""
	}
	if artifactStorePath := resolveAgentArtifactStorePath(agent); artifactStorePath != "" {
		return filepath.Join(filepath.Dir(artifactStorePath), "generated-images", sessionID)
	}
	return filepath.Join(os.TempDir(), "ai-agent-runtime", "generated-images", sessionID)
}

func resolveAgentArtifactStorePath(agent *Agent) string {
	if agent == nil || agent.config == nil {
		return ""
	}
	if path := strings.TrimSpace(agent.config.ArtifactStorePath); path != "" {
		return path
	}
	if len(agent.config.Options) == 0 {
		return ""
	}
	if path, ok := agent.config.Options["artifact_store_path"].(string); ok {
		return strings.TrimSpace(path)
	}
	return ""
}

func sanitizeGeneratedImageSessionID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	var builder strings.Builder
	for _, ch := range value {
		switch {
		case ch >= 'a' && ch <= 'z':
			builder.WriteRune(ch)
		case ch >= 'A' && ch <= 'Z':
			builder.WriteRune(ch)
		case ch >= '0' && ch <= '9':
			builder.WriteRune(ch)
		case ch == '-' || ch == '_':
			builder.WriteRune(ch)
		default:
			builder.WriteByte('_')
		}
	}
	return strings.Trim(builder.String(), "_")
}

func decodeSubagentTasks(args map[string]interface{}) ([]SubagentTask, error) {
	if err := validateDecodedSubagentTopLevelArgs(args); err != nil {
		return nil, err
	}
	rawTasks, ok := args["agents"]
	if !ok {
		return nil, fmt.Errorf("subagent_spawn_batch missing agents")
	}

	items, ok := rawTasks.([]interface{})
	if !ok {
		return nil, fmt.Errorf("subagent_spawn_batch agents must be an array")
	}

	tasks := make([]SubagentTask, 0, len(items))
	for index, rawItem := range items {
		item, ok := rawItem.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("subagent_spawn_batch agent %d is invalid", index)
		}
		if err := validateDecodedSubagentFieldTypes(index, item); err != nil {
			return nil, err
		}
		if err := rejectRemovedSubagentFields(index, item); err != nil {
			return nil, err
		}
		shellDisabled := false
		if rawShell, present := item["shell"]; present && rawShell != nil {
			if enabled, ok := rawShell.(bool); ok && !enabled {
				shellDisabled = true
			}
		}
		reasoningEffort := stringValue(item["reasoning_effort"])
		thinkingEffort := stringValue(item["thinking_effort"])
		routeWarnings := []string(nil)
		if strings.TrimSpace(reasoningEffort) == "" && strings.TrimSpace(thinkingEffort) != "" {
			reasoningEffort = thinkingEffort
			routeWarnings = append(routeWarnings, "thinking_effort_alias_used")
		}
		completionRequirement := stringValue(item["completion_requirement"])
		if completionRequirement == "" {
			completionRequirement = stringValue(item["completionRequirement"])
		}
		difficulty, err := normalizeDecodedSubagentDifficulty(index, stringValue(item["difficulty"]))
		if err != nil {
			return nil, err
		}
		completionRequirement, err = normalizeDecodedSubagentCompletionRequirement(index, completionRequirement)
		if err != nil {
			return nil, err
		}
		budgetTokens, budgetWarning := sanitizeDecodedSubagentOptionRange("budget_tokens", item["budget_tokens"])
		if budgetWarning != "" {
			routeWarnings = append(routeWarnings, budgetWarning)
		}
		maxTurns, maxTurnsWarning := sanitizeDecodedSubagentOptionRange("max_turns", item["max_turns"])
		if maxTurnsWarning != "" {
			routeWarnings = append(routeWarnings, maxTurnsWarning)
		}
		task := SubagentTask{
			ID:                    stringValue(item["id"]),
			Role:                  stringValue(item["role"]),
			AgentType:             stringValue(item["agent_type"]),
			TaskType:              stringValue(item["task_type"]),
			TaskSubject:           stringValue(item["task_subject"]),
			Goal:                  stringValue(item["goal"]),
			Difficulty:            difficulty,
			DifficultyRationale:   stringValue(item["difficulty_rationale"]),
			Provider:              stringValue(item["provider"]),
			Model:                 stringValue(item["model"]),
			ReasoningEffort:       reasoningEffort,
			RouteWarnings:         routeWarnings,
			BudgetTokens:          budgetTokens,
			MaxTurns:              maxTurns,
			ReadOnly:              boolValue(item["read_only"]),
			ShellDisabled:         shellDisabled,
			CompletionRequirement: completionRequirement,
		}
		task.ToolsWhitelist = stringSliceValue(item["tools_whitelist"])
		task.DependsOn = stringSliceValue(item["depends_on"])
		task.PatchContext = filePatchSliceValue(item["patches"])
		task.WritePaths = stringSliceValue(item["write_paths"])
		// Capability-request fields (P1-1'): decoded here, negotiated at
		// admission (prepareTasks → Negotiate). Unknown values fail here so a
		// typo cannot silently degrade to fresh context.
		task.Context = strings.ToLower(strings.TrimSpace(stringValue(item["context"])))
		if task.Context != "" && task.Context != SubagentContextFresh && task.Context != SubagentContextFork {
			return nil, fmt.Errorf("subagent_spawn_batch agent %d has invalid context %q (expected \"fresh\" or \"fork\")", index, task.Context)
		}
		// fork_messages（§8.3）：batch 路径对 direct spawn fork_turns=N 的等价窗口
		// 参数。数值卫生沿用既有 per-task 数值旋钮口径（非正/非数值降级为 0 =
		// 全量并留 warning）；但「有窗口却没有 fork」是语义矛盾，直接拒绝而不是
		// 静默丢弃——否则调用方以为窗口生效，实际拿到的是 fresh。
		if raw, ok := item["fork_messages"]; ok && raw != nil {
			forkMessages, forkWarning := sanitizeDecodedSubagentOptionRange("fork_messages", raw)
			if forkWarning != "" {
				routeWarnings = append(routeWarnings, forkWarning)
				// task 字面量在本块之前已构造，warning 必须回写才能随任务传递。
				task.RouteWarnings = routeWarnings
			}
			if forkMessages > 0 {
				if task.Context != SubagentContextFork {
					return nil, fmt.Errorf(
						"subagent_spawn_batch agent %d sets fork_messages=%d without context=\"fork\"; next_action=set_context_to_fork_or_drop_fork_messages",
						index, forkMessages,
					)
				}
				task.ForkMessages = forkMessages
			}
		}
		if raw, ok := item["report_schema"]; ok && raw != nil {
			schema, ok := raw.(map[string]interface{})
			if !ok {
				return nil, fmt.Errorf("subagent_spawn_batch agent %d report_schema must be an object", index)
			}
			task.ReportSchema = schema
		}
		if raw, ok := item["handoff_in"]; ok && raw != nil {
			handoffRaw, ok := raw.(map[string]interface{})
			if !ok {
				return nil, fmt.Errorf("subagent_spawn_batch agent %d handoff_in must be an object", index)
			}
			encoded, marshalErr := json.Marshal(handoffRaw)
			if marshalErr != nil {
				return nil, fmt.Errorf("subagent_spawn_batch agent %d handoff_in is not serializable: %w", index, marshalErr)
			}
			var handoff Handoff
			if err := json.Unmarshal(encoded, &handoff); err != nil {
				return nil, fmt.Errorf("subagent_spawn_batch agent %d handoff_in is malformed: %w", index, err)
			}
			// Admission-time shape check: the wire contract requires all five
			// keys and a valid status machine. Refuse here with a decode-style
			// error rather than passing garbage into the child prompt.
			if err := ValidateHandoff(handoff, 0); err != nil {
				return nil, fmt.Errorf("subagent_spawn_batch agent %d handoff_in invalid: %w", index, err)
			}
			task.HandoffIn = &handoff
		}
		if task.ID == "" {
			task.ID = fmt.Sprintf("subagent_%d", index+1)
		}
		if task.Goal == "" {
			return nil, fmt.Errorf("subagent_spawn_batch agent %d missing goal", index)
		}
		if task.ReadOnly && task.ReadOnlySource == "" {
			task.ReadOnlySource = SpawnSubagentsToolName + ".read_only"
		}
		// M5：goal 明显需要写操作却声明 read_only 时，在 spawn 结果里即时追加
		// route_warning，让父模型在决策点就能纠正（去掉 read_only 或改用纯分析
		// 目标），而不是等子代理反复被拒后才在 tool.denied 里发现不匹配。
		if task.ReadOnly && goalHasWriteIntent(task.Goal) {
			task.RouteWarnings = append(task.RouteWarnings, writeIntentRouteWarning())
		}
		tasks = append(tasks, task)
	}

	if err := validateDecodedSubagentDependencies(tasks); err != nil {
		return nil, err
	}

	return tasks, nil
}

// normalizeDecodedSubagentDifficulty canonicalizes the routing hint a model sent
// for one spawned subagent. subagent_spawn already fails closed on an unknown
// difficulty; subagent_spawn_batch forwarded the raw text, and an unrecognized value
// silently degraded to the default rank in subagentDifficultyRank.
func normalizeDecodedSubagentDifficulty(index int, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	difficulty, ok := modelrouting.NormalizeDifficulty(raw)
	if !ok {
		return "", fmt.Errorf(
			"subagent_spawn_batch agent %d has invalid difficulty %q (accepted: easy|normal|hard|expert, plus common synonyms such as low|medium|high)",
			index, raw)
	}
	return difficulty, nil
}

// normalizeDecodedSubagentCompletionRequirement canonicalizes the per-task outcome
// contract. NormalizeCompletionRequirement silently folds an unknown value into
// "none" (child_factory.go), so a typo such as "must_complete" used to disable the
// requirement instead of being reported; agentdef/validate.go rejects the same
// mistake for agent definitions.
func normalizeDecodedSubagentCompletionRequirement(index int, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	switch strings.ToLower(trimmed) {
	case CompletionRequirementNone:
		return CompletionRequirementNone, nil
	case CompletionRequirementCompleteTask, "complete-task", "completetask":
		return CompletionRequirementCompleteTask, nil
	default:
		return "", fmt.Errorf(
			"subagent_spawn_batch agent %d has invalid completion_requirement %q (want none|complete_task)",
			index, trimmed)
	}
}

const (
	subagentFieldString = "JSON string"
	subagentFieldNumber = "JSON number"
	subagentFieldBool   = "JSON boolean"
	subagentFieldArray  = "JSON array"
)

// decodedSubagentTopLevelArgTypes lists the JSON kinds the subagent_spawn_batch
// top-level options must use. execution_mode used to fall back to a silent
// default on a wrong kind or a typo such as "backgroud", which turned an
// explicit request into an unintended dispatch mode with no diagnostic;
// batch_idempotency_key was dropped the same silent way.
//
// wait_timeout_sec is intentionally absent: it was a batch wall-clock deadline,
// not a wait window, and a short value killed children before their first model
// call. The model-facing schema no longer advertises it;
// rejectRemovedSubagentTopLevelFields fails closed for legacy callers.
var decodedSubagentTopLevelArgTypes = []struct {
	key  string
	want string
}{
	{"execution_mode", subagentFieldString},
	{"batch_idempotency_key", subagentFieldString},
}

// rejectRemovedSubagentTopLevelFields fails closed for a legacy top-level
// option that no longer has a safe meaning. Silently ignoring wait_timeout_sec
// would let an old caller believe its batch is still bounded; treating it as a
// deadline is exactly the bug that killed short-lived child runs.
func rejectRemovedSubagentTopLevelFields(args map[string]interface{}) error {
	if _, present := args["wait_timeout_sec"]; present {
		return fmt.Errorf(
			"subagent_spawn_batch field %q is no longer accepted: it was a batch wall-clock deadline, not a wait window, and a short value killed child tasks before they could run. Background dispatch already returns immediately; omit it, use subagent_wait(timeout_ms=...) to wait, and subagent_close/subagent_cancel to converge",
			"wait_timeout_sec")
	}
	return nil
}

func validateDecodedSubagentTopLevelArgs(args map[string]interface{}) error {
	if err := rejectRemovedSubagentTopLevelFields(args); err != nil {
		return err
	}
	for _, field := range decodedSubagentTopLevelArgTypes {
		value, present := args[field.key]
		if !present || value == nil {
			continue
		}
		if !subagentFieldMatchesType(value, field.want) {
			return fmt.Errorf(
				"subagent_spawn_batch field %q must be a %s, got %T (%v); omit it to use the runtime default",
				field.key, field.want, value, value)
		}
	}
	if raw, present := args["execution_mode"]; present && raw != nil {
		mode, ok := raw.(string)
		if !ok {
			return fmt.Errorf(
				"subagent_spawn_batch field %q must be a JSON string, got %T (%v); omit it — dispatch is always asynchronous",
				"execution_mode", raw, raw)
		}
		if trimmed := strings.TrimSpace(mode); trimmed != "" {
			if _, err := subagentbatch.ParseExecutionMode(trimmed); err != nil {
				return fmt.Errorf(
					"subagent_spawn_batch execution_mode %q is not supported (want background; the deprecated wait|sync stay accepted); omit it — dispatch is always asynchronous",
					trimmed)
			}
		}
	}
	return nil
}

// decodedSubagentFieldTypes lists the JSON kind subagent_spawn_batch expects for every
// key this decoder reads. stringValue/boolValue/intValue/stringSliceValue ignore a
// mismatched kind and yield the zero value, so a mistyped field used to vanish
// silently. That mattered most for depends_on: a string instead of an array (or a
// non-string element) dropped a dependency entirely, so a "verifier" could start
// before the writer it was meant to check.
var decodedSubagentFieldTypes = []struct {
	key  string
	want string
}{
	{"id", subagentFieldString},
	{"role", subagentFieldString},
	{"agent_type", subagentFieldString},
	{"task_type", subagentFieldString},
	{"task_subject", subagentFieldString},
	{"goal", subagentFieldString},
	{"difficulty", subagentFieldString},
	{"difficulty_rationale", subagentFieldString},
	{"provider", subagentFieldString},
	{"model", subagentFieldString},
	{"reasoning_effort", subagentFieldString},
	{"thinking_effort", subagentFieldString},
	{"completion_requirement", subagentFieldString},
	{"completionRequirement", subagentFieldString},
	{"budget_tokens", subagentFieldNumber},
	{"max_turns", subagentFieldNumber},
	{"fork_messages", subagentFieldNumber},
	{"read_only", subagentFieldBool},
	{"shell", subagentFieldBool},
	{"tools_whitelist", subagentFieldArray},
	{"depends_on", subagentFieldArray},
	{"patches", subagentFieldArray},
	{"write_paths", subagentFieldArray},
}

// rejectRemovedSubagentFields turns fields that used to be accepted into an
// actionable error instead of silently dropping them. The per-task wall-clock
// timeout was removed because child sessions are long-lived and their lifetime
// is owned by the parent (subagent_close / subagent_cancel); accepting the key
// silently would make the caller believe a limit was applied.
func rejectRemovedSubagentFields(index int, item map[string]interface{}) error {
	for _, key := range []string{"timeout", "timeout_sec"} {
		if _, present := item[key]; !present {
			continue
		}
		return fmt.Errorf(
			"subagent_spawn_batch agent %d field %q is no longer accepted: child sessions have no model-set wall-clock limit; the parent controls lifetime with subagent_close/subagent_cancel (use progress_timeout_sec for stall detection), so omit %s",
			index, key, key,
		)
	}
	return nil
}

func validateDecodedSubagentFieldTypes(index int, item map[string]interface{}) error {
	for _, field := range decodedSubagentFieldTypes {
		value, present := item[field.key]
		if !present || value == nil {
			continue
		}
		if !subagentFieldMatchesType(value, field.want) {
			return fmt.Errorf(
				"subagent_spawn_batch agent %d field %q must be a %s, got %T (%v); omit it to use the runtime default",
				index, field.key, field.want, value, value)
		}
		switch field.key {
		case "tools_whitelist", "depends_on", "write_paths":
			if err := validateDecodedSubagentStringItems(index, field.key, value); err != nil {
				return err
			}
		case "patches":
			for position, patch := range value.([]interface{}) {
				if _, ok := patch.(map[string]interface{}); !ok {
					return fmt.Errorf(
						"subagent_spawn_batch agent %d field \"patches\" item %d must be an object, got %T (%v)",
						index, position, patch, patch)
				}
			}
		}
	}
	return nil
}

func validateDecodedSubagentStringItems(index int, key string, value interface{}) error {
	items, ok := value.([]interface{})
	if !ok {
		return nil
	}
	for position, item := range items {
		text, ok := item.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return fmt.Errorf(
				"subagent_spawn_batch agent %d field %q item %d must be a non-empty string, got %T (%v)",
				index, key, position, item, item)
		}
	}
	return nil
}

func subagentFieldMatchesType(value interface{}, want string) bool {
	switch want {
	case subagentFieldString:
		_, ok := value.(string)
		return ok
	case subagentFieldNumber:
		switch value.(type) {
		case int, int8, int16, int32, int64,
			uint, uint8, uint16, uint32, uint64,
			float32, float64, json.Number:
			return true
		default:
			return false
		}
	case subagentFieldBool:
		_, ok := value.(bool)
		return ok
	case subagentFieldArray:
		_, ok := value.([]interface{})
		return ok
	default:
		return true
	}
}

// subagentNumericOptionMax bounds the two numeric subagent_spawn_batch options. Both
// are consumed as ints (tokens, seconds) and both feed time.Duration/int
// arithmetic, so anything above the int32 range is nonsense that only creates
// overflow paths.
const subagentNumericOptionMax = math.MaxInt32

// sanitizeDecodedSubagentOptionRange converts a decoded numeric option into the
// value the runtime consumes, and reports what it had to change.
//
// The routing plan (docs/plan/task-difficulty-model-routing-plan.md §32.2) keeps
// `budget_tokens`/`timeout` non-fatal on purpose: an unusable value falls back to
// the configured default or is clipped to the allowed range. That policy is fine
// as long as the fallback is visible, because the raw int conversion was not:
//
//   - 1200.5 silently became 1200, and an out-of-range float (1e30) turned into an
//     undefined int; the downstream time.Duration(seconds)*time.Second then
//     overflows int64 into a negative deadline, so "an enormous timeout" behaved
//     like "expire immediately".
//   - 0 and negative values are read downstream as "not set" (modelrouting
//     resolver.go applies only task.BudgetTokens > 0 and
//     internal/agent/child_factory.go only task.TimeoutSec > 0), so the requested
//     value silently turned into the routed or host default instead.
//
// Returning a warning keeps the documented fallback while telling the caller what
// its value actually became; the caller sees it through task.RouteWarnings.
func sanitizeDecodedSubagentOptionRange(key string, value interface{}) (int, string) {
	if value == nil {
		return 0, ""
	}
	number, ok := subagentOptionFloat(value)
	if !ok || math.IsNaN(number) {
		return 0, key + "_ignored_non_numeric"
	}
	truncated := math.Trunc(number)
	if truncated > float64(subagentNumericOptionMax) {
		return subagentNumericOptionMax, key + "_clamped_to_range"
	}
	if truncated < 1 {
		return 0, key + "_ignored_non_positive"
	}
	if truncated != number {
		return int(truncated), key + "_truncated_to_integer"
	}
	return int(truncated), ""
}

func subagentOptionFloat(value interface{}) (float64, bool) {
	switch typed := value.(type) {
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint8:
		return float64(typed), true
	case uint16:
		return float64(typed), true
	case uint32:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	case float32:
		return float64(typed), true
	case float64:
		return typed, true
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

// validateDecodedSubagentDependencies applies the planner's dependency contract
// (subagent_plan.go validates planned tasks the same way) to tasks the model
// supplied directly. The scheduler treats "dependency id does not exist" exactly
// like "dependency has not completed yet" (scheduler.go dependenciesSatisfied),
// so one typo in depends_on used to leave the child permanently unready instead
// of failing the batch with a message the caller can act on.
func validateDecodedSubagentDependencies(tasks []SubagentTask) error {
	byID := make(map[string]SubagentTask, len(tasks))
	ids := make([]string, 0, len(tasks))
	for index, task := range tasks {
		id := strings.TrimSpace(task.ID)
		if id == "" {
			return fmt.Errorf("subagent_spawn_batch agent %d is missing id", index)
		}
		if _, exists := byID[id]; exists {
			return fmt.Errorf("subagent_spawn_batch agent id %q is duplicated; depends_on cannot address it unambiguously", id)
		}
		byID[id] = task
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, task := range tasks {
		for _, raw := range task.DependsOn {
			dependency := strings.TrimSpace(raw)
			if dependency == "" {
				continue
			}
			if dependency == strings.TrimSpace(task.ID) {
				return fmt.Errorf("subagent_spawn_batch agent %q cannot depend on itself", task.ID)
			}
			if _, ok := byID[dependency]; !ok {
				return fmt.Errorf("subagent_spawn_batch agent %q depends on unknown agent %q (known ids: %s)",
					task.ID, dependency, strings.Join(ids, ", "))
			}
		}
	}
	if hasSubagentDependencyCycle(byID) {
		return fmt.Errorf("subagent_spawn_batch dependency graph has cyclic dependencies")
	}
	return nil
}

// dispatchSubagentsAsync reports whether subagent_spawn_batch can dispatch through the
// batch coordinator. P3 / C4-1 deleted the inline blocking fallback, so a host
// that cannot run background batches fails loudly (a model-visible error) instead
// of silently blocking the parent turn.
func (loop *ReActLoop) dispatchSubagentsAsync() bool {
	if loop == nil || loop.agent == nil {
		return false
	}
	if !loop.agent.SubagentBackgroundEnabled() {
		return false
	}
	return loop.agent.GetSubagentBatchCoordinator() != nil
}

// backgroundDegradationReason returns the I9 reason when this host can dispatch
// asynchronously but cannot park the turn durably (design §6.13). Empty means
// there is nothing to report: the feature flag disabled the dispatch on purpose
// (that is a hard dispatch error, not a degradation) or the durability probe
// passed. Reporting is deliberately separated from the predicate so a probe never
// has side effects.
func (loop *ReActLoop) backgroundDegradationReason() string {
	if loop == nil || loop.agent == nil {
		return ""
	}
	if !loop.agent.SubagentBackgroundEnabled() {
		return ""
	}
	reason, durable := loop.agent.SuspensionProbe()
	if durable {
		return ""
	}
	return reason
}

// parkBackgroundTurn persists the §6.12 parked-turn record for a durable
// background dispatch. Only the durable path reaches here (useBackgroundSubagents
// already gated on the probe); a write failure must not roll back the batch that
// is already running, but it does break the suspension promise, so it is
// projected as a degradation instead of being swallowed.
func (loop *ReActLoop) parkBackgroundTurn(ctx context.Context, batch *subagentbatch.SubagentBatch, sessionID string) {
	if loop == nil || loop.agent == nil || batch == nil {
		return
	}
	coordinator := loop.agent.GetSubagentBatchCoordinator()
	if coordinator == nil {
		return
	}
	store := coordinator.Store()
	if store == nil || !store.IsDurable() {
		return
	}
	obligations := []string{batch.BatchID}
	record := &subagentbatch.TurnSuspension{
		TurnID:        strings.TrimSpace(loop.turnID),
		EpisodeID:     strings.TrimSpace(loop.episodeID),
		SessionID:     sessionID,
		RootScopeID:   sessionID,
		ObligationIDs: obligations,
		ParkedAt:      time.Now().UTC(),
	}
	if record.TurnID == "" {
		// A turn without an id cannot be resumed by anyone; do not write a
		// record that the resume path could never match.
		return
	}
	record, freshEpoch, err := loop.persistParkedTurn(ctx, store, sessionID, batch.BatchID, record)
	if err != nil {
		loop.agent.reportSuspensionDegraded(ctx, sessionID, "parked-state write failed: "+err.Error())
		return
	}
	if record == nil {
		return
	}
	// The worker is intentionally started before this turn-owned suspension is
	// written. It can therefore finish in the gap above and project its
	// terminal lifecycle before a wake target exists. Reconcile only after the
	// durable row is visible; the host callback uses the normal wake scheduler
	// and runnable consumer, never a hidden direct parent turn.
	_ = loop.agent.projectTurnSuspension(ctx, record)
	// 发射严格晚于 durable 写入成功：降级宿主与写失败路径都不会出现"已挂起"的假
	// 信号（AC-C0-1d：两条降级路径均不出现 turn.suspended）。
	// §6.8 / 审计 G3：turn.suspended 是纪元边沿；同纪元追加/幂等重挂不再播报。
	if !freshEpoch {
		return
	}
	loop.emitRuntimeEvent(events.EventTurnSuspended, sessionID, "", map[string]interface{}{
		"batch_id":         batch.BatchID,
		"obligation_count": len(record.ObligationIDs),
		"parked_at":        record.ParkedAt.Format(time.RFC3339Nano),
	})
}

// joinParkedTurnRecord folds a candidate park record into the turn's durable
// record for the same (session, turn).
//
// Same park episode — the existing record still owes at least one running
// obligation — MERGES the candidate's obligations and resume-queue entries into
// the existing epoch (ParkedAt kept). ObligationIDs is the authoritative batch
// list of the settle verdict (TurnSuspension.ObligationBatchIDs reads it
// first), so the previous overwrite behavior let a later dispatch hide an
// earlier still-running batch from the settlement check (premature resume) and
// then lose that batch's terminal edge entirely (2026-10-13 field session: two
// batches dispatched in one turn).
//
// Previous episode already terminal starts a FRESH epoch with a fresh ParkedAt.
// Unconsumed child-result obligations still carry forward: terminal does not
// mean delivered. Once consumed, only the new obligations are needed. Reusing
// the old epoch would derive the already-delivered settlement notify key and
// suppress the next wake as an event replay.
//
// The returned bool reports whether the write starts a fresh park epoch: the
// callers use it for the turn.suspended edge, so every episode announces its own
// suspension (and a run-end agent.turn.finished always has a matching edge)
// while same-episode merges and crash retries stay silent. An error means the
// existing row was not safely classifiable; callers must not write either
// candidate or the returned existing pointer.
func (loop *ReActLoop) joinParkedTurnRecord(ctx context.Context, store subagentbatch.BatchStore, existing, candidate *subagentbatch.TurnSuspension) (*subagentbatch.TurnSuspension, bool, error) {
	if candidate == nil {
		return existing, false, nil
	}
	if existing == nil {
		return candidate, true, nil
	}
	// The candidate's version is the expected version of the row being
	// replaced. Keep it aligned with the record read under the mutation lock so
	// the durable write can use optimistic concurrency.
	candidate.Version = existing.Version
	// The root scope is the wake-targeting identity: keep the durable one when
	// the existing record carries it, whichever branch wins below.
	if root := strings.TrimSpace(existing.RootScopeID); root != "" {
		candidate.RootScopeID = root
	}
	if episodeID := strings.TrimSpace(existing.EpisodeID); episodeID != "" {
		candidate.EpisodeID = episodeID
	}
	freshEpoch, err := loop.parkedTurnObligationsSettled(ctx, store, existing)
	if err != nil {
		return existing, false, err
	}
	if freshEpoch && (!existing.HasChildResults() || existing.ResultsConsumed) {
		candidate.Epoch = 0
		candidate.Attempt = 0
		return candidate, true, nil
	}
	previousObligationCount := len(mergeParkedTurnIDs(nil, existing.ObligationIDs))
	candidate.ObligationIDs = mergeParkedTurnIDs(existing.ObligationIDs, candidate.ObligationIDs)
	candidate.ObligationPolicies = mergeParkedTurnPolicies(existing.ObligationPolicies, candidate.ObligationPolicies)
	candidate.Epoch = existing.Epoch
	candidate.Attempt = existing.Attempt
	if len(candidate.ObligationIDs) > previousObligationCount {
		// New work in the same park episode starts a new settlement segment:
		// reset the consumption retry budget and advance the wake identity so
		// the previous delivered settlement cannot suppress this one.
		candidate.Epoch++
		candidate.Attempt = 0
	}
	if !freshEpoch && !existing.ParkedAt.IsZero() {
		candidate.ParkedAt = existing.ParkedAt
	}
	return candidate, freshEpoch, nil
}

// persistParkedTurn performs the read-merge-CAS loop for one loop-owned park.
// It holds the process mutation lock for the whole sequence and retries a
// cross-process version conflict by re-reading the latest row. skipObligationID
// keeps idempotent re-parks from starting a new settlement epoch when the same
// batch/team/job is already represented.
func (loop *ReActLoop) persistParkedTurn(
	ctx context.Context,
	store subagentbatch.BatchStore,
	sessionID string,
	skipObligationID string,
	base *subagentbatch.TurnSuspension,
) (*subagentbatch.TurnSuspension, bool, error) {
	if loop == nil || store == nil || base == nil {
		return nil, false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID := strings.TrimSpace(base.TurnID)
	if sessionID == "" || turnID == "" {
		return nil, false, nil
	}
	skipObligationID = strings.TrimSpace(skipObligationID)
	unlock := subagentbatch.LockTurnSuspensionMutation(sessionID, turnID)
	defer unlock()

	const attempts = 3
	for attempt := 0; attempt < attempts; attempt++ {
		if ctx == nil {
			ctx = context.Background()
		}
		existing, _, err := store.GetTurnSuspension(ctx, sessionID, turnID)
		if err != nil {
			return nil, false, err
		}
		if skipObligationID != "" && turnSuspensionHasID(existing, skipObligationID) {
			return existing, false, nil
		}
		candidate := base.Clone()
		candidate.Version = 0
		record, freshEpoch, joinErr := loop.joinParkedTurnRecord(ctx, store, existing, candidate)
		if joinErr != nil {
			return nil, false, joinErr
		}
		applied, err := subagentbatch.ParkTurnSuspensionVersioned(ctx, store, record)
		if err != nil {
			return nil, false, err
		}
		if applied {
			return record, freshEpoch, nil
		}
	}
	return nil, false, fmt.Errorf("parked-state write conflict for %s/%s after %d attempts", sessionID, turnID, attempts)
}

func turnSuspensionHasID(record *subagentbatch.TurnSuspension, obligationID string) bool {
	if record == nil {
		return false
	}
	obligationID = strings.TrimSpace(obligationID)
	for _, existing := range record.ObligationIDs {
		if strings.TrimSpace(existing) == obligationID {
			return true
		}
	}
	return false
}

// mergeParkedTurnPolicies keeps the first non-required declaration for an
// obligation. A required obligation is implicit, so it never overwrites an
// explicit detached/explicit-followup policy on a merge.
func mergeParkedTurnPolicies(existing, added map[string]subagentbatch.FinalizationPolicy) map[string]subagentbatch.FinalizationPolicy {
	if len(existing) == 0 && len(added) == 0 {
		return nil
	}
	merged := make(map[string]subagentbatch.FinalizationPolicy, len(existing)+len(added))
	for id, policy := range existing {
		merged[id] = subagentbatch.NormalizeFinalizationPolicy(policy)
	}
	for id, policy := range added {
		normalized := subagentbatch.NormalizeFinalizationPolicy(policy)
		if normalized == subagentbatch.FinalizationPolicyRequired {
			continue
		}
		if _, ok := merged[id]; !ok {
			merged[id] = normalized
		}
	}
	if len(merged) == 0 {
		return nil
	}
	return merged
}

// parkedTurnObligationsSettled reports whether the existing record's obligations
// all reached a terminal state, using the same strict verdict as the settlement
// wake. An unreadable ledger is returned to the caller rather than treated as
// settled: starting a fresh epoch on an unknown record can overwrite the only
// durable wake identity and lose obligations/results.
func (loop *ReActLoop) parkedTurnObligationsSettled(ctx context.Context, store subagentbatch.BatchStore, record *subagentbatch.TurnSuspension) (bool, error) {
	if record == nil {
		return true, nil
	}
	settled, err := subagentbatch.TurnObligationsAllTerminalWithResolvers(ctx, store, record, loop.obligationResolvers())
	if err != nil {
		return false, err
	}
	return settled, nil
}

// obligationResolvers is the single projection of the host-provided durable
// readers for non-batch obligation kinds. All loop settle/resume checks share
// it so a newly parked kind cannot be silently omitted from one predicate.
func (loop *ReActLoop) obligationResolvers() subagentbatch.ObligationResolvers {
	if loop == nil || loop.config == nil {
		return subagentbatch.ObligationResolvers{}
	}
	return subagentbatch.ObligationResolvers{
		AgentSessions:  loop.config.AgentSessionObligations,
		Teams:          loop.config.TeamObligations,
		BackgroundJobs: loop.config.BackgroundJobObligations,
	}
}

// mergeParkedTurnIDs appends the ids that are not already present, keeping the
// existing order: the resume queue is an ordered FIFO and the settle verdict
// walks it in order.
func mergeParkedTurnIDs(existing, added []string) []string {
	if len(added) == 0 {
		return append([]string(nil), existing...)
	}
	merged := append([]string(nil), existing...)
	seen := make(map[string]bool, len(existing)+len(added))
	for _, id := range existing {
		seen[strings.TrimSpace(id)] = true
	}
	for _, id := range added {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		merged = append(merged, trimmed)
	}
	return merged
}

// parkTeamObligation records a Team Run started by team_run_start as a
// `team:` obligation on the current turn (§6.12), mirroring parkBackgroundTurn
// for subagent batches. The team dispatcher (broker) starts the run as part of
// the spawn tool call, so the loop — which owns the turn identity and the
// durable batch store — is the component that can park deterministically before
// the run ends. Appending to an existing record keeps batch/child/team
// obligations in one suspension row; a write failure is projected as a
// degradation instead of failing the spawn.
func (loop *ReActLoop) parkTeamObligation(ctx context.Context, sessionID, teamID string) {
	if loop == nil || loop.agent == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	teamID = strings.TrimSpace(teamID)
	if sessionID == "" || teamID == "" {
		return
	}
	coordinator := loop.agent.GetSubagentBatchCoordinator()
	if coordinator == nil {
		return
	}
	store := coordinator.Store()
	if store == nil || !store.IsDurable() {
		return
	}
	turnID := strings.TrimSpace(loop.turnID)
	if turnID == "" {
		// A turn without an id cannot be resumed by anyone; do not write a
		// record that the resume path could never match.
		return
	}
	obligationID := subagentbatch.TeamObligationID(teamID)
	record := &subagentbatch.TurnSuspension{
		TurnID:        turnID,
		EpisodeID:     strings.TrimSpace(loop.episodeID),
		SessionID:     sessionID,
		RootScopeID:   sessionID,
		ObligationIDs: []string{obligationID},
		ParkedAt:      time.Now().UTC(),
	}
	record, freshEpoch, err := loop.persistParkedTurn(ctx, store, sessionID, obligationID, record)
	if err != nil {
		loop.agent.reportSuspensionDegraded(ctx, sessionID, "team parked-state write failed: "+err.Error())
		return
	}
	if record == nil {
		return
	}
	_ = loop.agent.projectTurnSuspension(ctx, record)
	// §6.8 / G3 edge semantics: announce every FRESH park epoch (no record, or
	// the previous episode already settled) so each wait has its own
	// turn.suspended edge; same-episode appends stay silent. A read failure
	// stays silent: better to miss one edge signal than to risk a duplicate.
	if !freshEpoch {
		return
	}
	loop.emitRuntimeEvent(events.EventTurnSuspended, sessionID, "", map[string]interface{}{
		"team_id":          teamID,
		"obligation_count": len(record.ObligationIDs),
		"parked_at":        record.ParkedAt.Format(time.RFC3339Nano),
	})
}

// parkTeamObligationsFromResults parks one team: obligation for every
// successful team_run_start call in this step. Failures never park: there is
// no dispatched work to join.
func (loop *ReActLoop) parkTeamObligationsFromResults(ctx context.Context, sessionID string, results []toolExecutionResult) {
	for _, result := range results {
		if strings.TrimSpace(result.Error) != "" ||
			!strings.EqualFold(strings.TrimSpace(result.Call.Name), toolbroker.ToolTeamRunStart) {
			continue
		}
		teamID := teamRunContextTeamID(result)
		if teamID == "" {
			continue
		}
		loop.parkTeamObligation(ctx, sessionID, teamID)
	}
}

// parkBackgroundJobObligationsFromResults records a job: obligation for every
// successful job_start that explicitly declared finalization_policy=required
// and has not reached a terminal state yet. Detached/explicit-followup jobs and
// already-terminal jobs never park: the current turn does not owe them a resume.
func (loop *ReActLoop) parkBackgroundJobObligationsFromResults(ctx context.Context, sessionID string, results []toolExecutionResult) {
	for _, result := range results {
		if strings.TrimSpace(result.Error) != "" ||
			!strings.EqualFold(strings.TrimSpace(result.Call.Name), toolbroker.ToolJobStart) {
			continue
		}
		jobID, policy, status := backgroundJobResultIdentity(result)
		if jobID == "" || policy != background.JobPolicyRequired {
			continue
		}
		if status != "" && background.IsTerminalStatus(background.JobStatus(status)) {
			// The job finished before the tool result returned; there is no
			// pending work for the current turn to park on.
			continue
		}
		loop.parkBackgroundJobObligation(ctx, sessionID, jobID)
	}
}

// backgroundJobResultIdentity reads the canonical job id, policy and current
// status from the broker's structured metadata. The model-visible job id may be
// a handle alias, so the obligation id must use the canonical metadata value.
func backgroundJobResultIdentity(result toolExecutionResult) (string, background.JobFinalizationPolicy, string) {
	if result.Envelope == nil || len(result.Envelope.Metadata) == 0 {
		return "", "", ""
	}
	read := func(key string) string {
		if value, ok := result.Envelope.Metadata[key].(string); ok {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				return trimmed
			}
		}
		if nested, ok := result.Envelope.Metadata["tool_metadata"].(map[string]interface{}); ok {
			if value, ok := nested[key].(string); ok {
				return strings.TrimSpace(value)
			}
		}
		return ""
	}
	jobID := read("job_id")
	status := read("status")
	policy, ok := background.ParseJobFinalizationPolicy(read("finalization_policy"))
	if !ok {
		// A host that predates the field only produces detached jobs.
		policy = background.JobPolicyDetached
	}
	return jobID, policy, status
}

// parkBackgroundJobObligation persists the §6.12 parked-turn record for a
// required background job. It deliberately requires all three durability
// capabilities: the batch/suspension store, the job store, and a resolver wired
// into this loop. When any is missing the dispatch is projected as an I9
// degradation instead of writing a suspension nobody can settle.
func (loop *ReActLoop) parkBackgroundJobObligation(ctx context.Context, sessionID, jobID string) {
	if loop == nil || loop.agent == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	jobID = strings.TrimSpace(jobID)
	if sessionID == "" || jobID == "" {
		return
	}
	if !loop.agent.SupportsSuspension() {
		reason, _ := loop.agent.SuspensionProbe()
		loop.agent.reportSuspensionDegraded(ctx, sessionID, "required background job "+jobID+" cannot park: "+reason)
		return
	}
	var resolver subagentbatch.BackgroundJobExecutionResolver
	if loop.config != nil {
		resolver = loop.config.BackgroundJobObligations
	}
	if resolver == nil {
		loop.agent.reportSuspensionDegraded(ctx, sessionID, "required background job resolver is not configured")
		return
	}
	if probe, ok := resolver.(interface{ JobStoreDurable() bool }); ok && !probe.JobStoreDurable() {
		loop.agent.reportSuspensionDegraded(ctx, sessionID, "required background job store is not durable")
		return
	}
	coordinator := loop.agent.GetSubagentBatchCoordinator()
	if coordinator == nil {
		return
	}
	store := coordinator.Store()
	if store == nil || !store.IsDurable() {
		return
	}
	turnID := strings.TrimSpace(loop.turnID)
	if turnID == "" {
		return
	}
	obligationID := subagentbatch.BackgroundJobObligationID(jobID)
	record := &subagentbatch.TurnSuspension{
		TurnID:        turnID,
		EpisodeID:     strings.TrimSpace(loop.episodeID),
		SessionID:     sessionID,
		RootScopeID:   sessionID,
		ObligationIDs: []string{obligationID},
		ParkedAt:      time.Now().UTC(),
	}
	record, freshEpoch, err := loop.persistParkedTurn(ctx, store, sessionID, obligationID, record)
	if err != nil {
		loop.agent.reportSuspensionDegraded(ctx, sessionID, "background job parked-state write failed: "+err.Error())
		return
	}
	if record == nil {
		return
	}
	_ = loop.agent.projectTurnSuspension(ctx, record)
	if !freshEpoch {
		return
	}
	loop.emitRuntimeEvent(events.EventTurnSuspended, sessionID, "", map[string]interface{}{
		"job_id":           jobID,
		"obligation_count": len(record.ObligationIDs),
		"parked_at":        record.ParkedAt.Format(time.RFC3339Nano),
	})
}

// settleParkedTurnOnRunEnd is the completion half of the §6.12 parked-turn
// lifecycle: once every obligation of the parked turn reached a terminal state,
// TurnResumeService.Complete writes done (keeping the row for audit) or advances
// and reparts an unconsumed result segment. Ownership stays with the dispatcher
// (the chat actor never completes the record), so the check runs at the run
// boundary, where this loop still knows both the session and the turn id.
//
// 结清范围是本会话的**全部**挂起记录：当前 turn 的记录先结清（常见路径），
// 随后扫掉义务已全终态的历史孤儿记录。孤儿记录来自「最后一次唤醒丢失、成功
// 批次又不产生下一个 run」这类断链——只认当前 turn 的话，它们会永久滞留，
// 账户一直渲染 "Waiting for subagents"（真机 2026-10-10：7 个批次全部成功，
// 记录停滞 6 小时）。
//
// A failure here must never fail the run: this is a bookkeeping transition, so a
// read error or an unsettled record simply keeps the record for the next turn
// boundary, and only a failed transition is projected as an I9 degradation.
func (loop *ReActLoop) settleParkedTurnOnRunEnd(ctx context.Context, sessionID, turnID string) {
	if loop == nil || loop.agent == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return
	}
	coordinator := loop.agent.GetSubagentBatchCoordinator()
	if coordinator == nil {
		return
	}
	store := coordinator.Store()
	if store == nil || !store.IsDurable() {
		return
	}
	// The run ctx is canceled on this path all the time (ESC / deadline / step
	// limit), so fall back to a detached context: the settle check must still
	// observe the durable control plane. The timeout bounds the store round trip.
	baseCtx := ctx
	if baseCtx == nil || baseCtx.Err() != nil {
		baseCtx = context.Background()
	}
	settleCtx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
	defer cancel()
	records, err := store.ListTurnSuspensions(settleCtx, sessionID)
	if err != nil || len(records) == 0 {
		return
	}
	resolvers := loop.obligationResolvers()
	// 当前 turn 的记录排在最前：保留「结清当前 turn」的既有事件顺序，随后再
	// 处理历史孤儿记录。
	ordered := make([]*subagentbatch.TurnSuspension, 0, len(records))
	for _, record := range records {
		if record != nil && record.TurnID == turnID {
			ordered = append(ordered, record)
		}
	}
	for _, record := range records {
		if record != nil && record.TurnID != turnID {
			ordered = append(ordered, record)
		}
	}
	for _, record := range ordered {
		settled, err := subagentbatch.TurnObligationsSettledWithResolvers(settleCtx, store, record, resolvers)
		if err != nil || !settled {
			continue
		}
		service := supervision.TurnResumeService{Host: supervision.TurnResumeHost{
			Batches:   store,
			Resolvers: resolvers,
		}}
		completion, settleErr := service.Complete(settleCtx, record.SessionID, record.TurnID, record.Epoch)
		if settleErr != nil {
			loop.agent.reportSuspensionDegraded(settleCtx, sessionID, "parked-state settle failed: "+settleErr.Error())
			continue
		}
		switch completion.Status {
		case subagentbatch.TurnStatusDone:
			loop.emitParkedTurnSettled(sessionID, record)
		case subagentbatch.TurnStatusParked:
			// An unconsumed result-bearing segment spends one bounded retry and
			// leaves the row parked for another resume. A stale snapshot or the
			// retry ceiling stays silent; only a spent retry is projected.
			//
			// Delivery-accounted stores spend the budget at injection time, so a
			// run end reports RetryExhausted instead of RetryBumped. Both are the
			// same visible edge: "this parked turn still holds unread results".
			if completion.RetryBumped || completion.RetryExhausted {
				loop.projectParkedTurnRetryBump(settleCtx, sessionID, record)
			}
		default:
			loop.agent.reportSuspensionDegraded(settleCtx, sessionID,
				"parked-state settle returned unknown status: "+string(completion.Status))
		}
	}
}

func (loop *ReActLoop) projectParkedTurnRetryBump(
	ctx context.Context,
	sessionID string,
	record *subagentbatch.TurnSuspension,
) {
	if loop == nil || loop.agent == nil || record == nil {
		return
	}
	coordinator := loop.agent.GetSubagentBatchCoordinator()
	if coordinator == nil {
		return
	}
	store := coordinator.Store()
	if store == nil {
		return
	}
	refreshed, ok, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
	if err != nil || !ok || refreshed == nil {
		return
	}
	if refreshed.ResultsRetryExhausted() && loop.agent.claimTurnRetryExhaustedEdge(refreshed.SessionID, refreshed.TurnID, refreshed.EpisodeID) {
		logpkg.Warnf("parked turn results remain unconsumed after %d automatic resumes: session=%s turn=%s episode=%s obligations=%d",
			refreshed.Attempt, refreshed.SessionID, refreshed.TurnID, refreshed.EpisodeID, len(refreshed.ObligationIDs))
		// The durable snapshot carries the same fields, but this edge tells a
		// live UI immediately. It is emitted only on the transition to the
		// ceiling; later settlements return RetryExhausted and stay silent.
		loop.emitRuntimeEvent(events.EventTurnResultsUnconsumed, sessionID, "", map[string]interface{}{
			"session_id":        sessionID,
			"turn_id":           refreshed.TurnID,
			"episode_id":        refreshed.EpisodeID,
			"settlement_id":     refreshed.SettlementIdentity(),
			"obligation_count":  len(refreshed.ObligationIDs),
			"results_consumed":  false,
			"attempt":           refreshed.Attempt,
			"attempt_limit":     subagentbatch.MaxUnconsumedSettlementRetries,
			"attempt_exhausted": true,
		})
	}
	_ = loop.agent.projectTurnSuspension(ctx, refreshed)
}

func (loop *ReActLoop) emitParkedTurnSettled(sessionID string, record *subagentbatch.TurnSuspension) {
	if loop == nil || record == nil {
		return
	}
	// §6.8 / G3 闭合半边：义务全部终态 ⇒ 挂起态在**同一 run 内**闭合（没有、也不
	// 会有 resume episode）。结清若静默清记录，则只有 turn.suspended 会到达消费者，
	// 而前端契约是"只有 turn.resumed 清除挂起态"，挂起横幅会永久卡住（2026-09-26
	// 真机 E2E：后台批次在父 turn 结束前就完成 ⇒ 永不出现 resume episode）。
	// 因此补发一次非 wake 的闭合事件：trigger=settled，身份字段与 wake 版一致。
	loop.emitRuntimeEvent(events.EventTurnResumed, sessionID, "", map[string]interface{}{
		"turn_id":                 record.TurnID,
		"episode_id":              record.EpisodeID,
		"session_id":              sessionID,
		"trigger":                 events.TurnResumedTriggerSettled,
		"resume_reason":           "obligations_settled",
		"child_results_available": turnSuspensionHasChildResults(record),
		"results_consumed":        record.ResultsConsumed,
		"phase":                   "settled",
		"settled":                 true,
		"obligation_count":        len(record.ObligationIDs),
	})
}

func turnSuspensionHasChildResults(record *subagentbatch.TurnSuspension) bool {
	return record.HasChildResults()
}

// turnStillParked reports whether the current logical turn still owns a
// durable suspension after the run-end settlement pass. It is the single
// loop-level finalization fact: TurnParked=true means this run must not be
// reported as a completed parent turn.
func (loop *ReActLoop) turnStillParked(ctx context.Context, sessionID, turnID string) bool {
	if loop == nil || loop.agent == nil {
		return false
	}
	coordinator := loop.agent.GetSubagentBatchCoordinator()
	if coordinator == nil {
		return false
	}
	store := coordinator.Store()
	if store == nil || !store.IsDurable() {
		return false
	}
	record, ok, err := store.GetTurnSuspension(ctx, strings.TrimSpace(sessionID), strings.TrimSpace(turnID))
	if err != nil {
		// Unreadable state must not be announced as finalized. The caller sees
		// TurnParked=true and keeps the logical turn open.
		return true
	}
	if !ok || record == nil {
		return false
	}
	return record.Status != subagentbatch.TurnStatusDone
}

// startBackgroundSubagentBatch persists a background batch and launches its
// detached worker, returning the durable handle. Lifecycle events are
// delivered asynchronously by the coordinator.
func (loop *ReActLoop) startBackgroundSubagentBatch(ctx context.Context, subtasks []SubagentTask, sessionID string, tc types.ToolCall, step int, traceID string, depth int) (*subagentbatch.SubagentBatch, error) {
	coordinator := loop.agent.GetSubagentBatchCoordinator()
	if coordinator == nil {
		return nil, fmt.Errorf("subagent batch coordinator is not configured")
	}
	// Background batches have no model-set wall-clock deadline. The
	// coordinator's operator-configured DefaultDeadline still applies when set;
	// otherwise the parent owns convergence via subagent_close/subagent_cancel.
	batch, err := coordinator.StartBackground(ctx, BatchStartOptions{
		TraceID:          traceID,
		ParentSessionID:  sessionID,
		ParentTurnID:     strings.TrimSpace(loop.turnID),
		ParentEpisodeID:  strings.TrimSpace(loop.episodeID),
		ParentToolCallID: tc.ID,
		RootScopeID:      sessionID,
		Depth:            depth + 1,
		// §6.4：派发时刻的父会话 prompt-cache key（run 内 epoch 闭包实时取值）。
		ParentPromptCacheKey: subagentParentPromptCacheKey(sessionID, loop.currentPromptCacheEpoch),
		// P3 / C4-1：派发只有异步语义，落账一律 background。旧调用方传的
		// wait/sync 不再进入账本：supervision 的 batch 查询按 background 过滤
		// （batch_progress.go / 协调器），记旧值会让这些批次对巡检不可见。
		ExecutionMode:  subagentbatch.ExecutionModeBackground,
		IdempotencyKey: stringValue(tc.Args["batch_idempotency_key"]),
	}, subtasks)
	if err != nil {
		return nil, err
	}
	// §6.12 挂起态：可异步派发已由 dispatchSubagentsAsync 通过；落盘 turn_id /
	// obligation_ids / parked_at / epoch，让重启后的 resume 路径有据可依。
	// 非 durable 宿主由 backgroundDegradationReason 投影告警，parkBackgroundTurn
	// 自身也要求 store.IsDurable()。
	loop.parkBackgroundTurn(ctx, batch, sessionID)
	return batch, nil
}

func renderSubagentResults(results []SubagentResult) string {
	if len(results) == 0 {
		return "No subagent results were produced."
	}

	lines := []string{"Subagent reports:"}
	for _, result := range results {
		status := "failed"
		if result.Success {
			status = "succeeded"
		}
		line := fmt.Sprintf("- %s (%s): %s", firstNonEmptySubagentValue(result.ID, "subagent"), status, result.Summary)
		lines = append(lines, line)
		for _, finding := range result.Findings {
			lines = append(lines, "  finding: "+finding)
		}
		for _, patch := range result.Patches {
			patchLine := "  patch"
			if patch.Path != "" {
				patchLine += ": " + patch.Path
			}
			if patch.Summary != "" {
				patchLine += " - " + patch.Summary
			}
			if patch.ApplyStatus != "" {
				patchLine += " [apply=" + patch.ApplyStatus + "]"
			}
			if len(patch.AppliedBy) > 0 {
				patchLine += " by " + strings.Join(patch.AppliedBy, ", ")
			}
			if patch.VerificationStatus != "" {
				patchLine += " [verify=" + patch.VerificationStatus + "]"
			}
			if len(patch.VerifiedBy) > 0 {
				patchLine += " via " + strings.Join(patch.VerifiedBy, ", ")
			}
			lines = append(lines, patchLine)
		}
		if result.Error != "" {
			lines = append(lines, "  error: "+result.Error)
		}
		// §6.1：失败的子代理结果必须携带机器可读的恢复建议，父代理据此
		// 选择重派（换输入）/拆分任务/本地完成，而不是盲目重试或直接放弃。
		if retryAdvice := strings.TrimSpace(result.RetryAdvice); retryAdvice != "" {
			lines = append(lines, "  retry_advice="+retryAdvice)
		}
		if category := strings.TrimSpace(result.FailureCategory); category != "" && !result.Success {
			lines = append(lines, "  failure_category="+category)
		}
		if !result.Success && result.Attempt > 1 {
			lines = append(lines, fmt.Sprintf("  attempts: %d/%d", result.Attempt, result.MaxAttempts))
		}
		if len(result.ReadOnlyFilteredTools) > 0 {
			lines = append(lines, "  read-only: the child was denied these requested write-like tools: "+
				strings.Join(result.ReadOnlyFilteredTools, ", ")+"; do not delegate writes to it.")
		}
		if result.ShellDisabled {
			lines = append(lines, "  shell=false: the child has no shell surface.")
		}
		if len(result.ShellFilteredTools) > 0 {
			lines = append(lines, "  shell=false removed these requested shell tools: "+
				strings.Join(result.ShellFilteredTools, ", ")+".")
		}
		// M1：边界来源上浮到父代理 spawn 报告，父模型能区分 explicit / agentdef /
		// parent_tool_execution_policy，并明确「重派 read_only=false」的出路。
		if source := strings.TrimSpace(result.ReadOnlySource); source != "" && result.ReadOnly {
			lines = append(lines, "  read-only boundary source: "+source+"; re-spawn with read_only=false only if the goal requires writes.")
		}
	}
	// G7：路由回执行（≤8 行 / ≤1 KB）。只在批次确实携带路由信息时追加，
	// 未启用路由的批次输出保持与历史一致。
	lines = append(lines, renderSubagentRouteReceipts(results)...)
	return strings.Join(lines, "\n")
}

func joinFailureMessages(messages []string) string {
	if len(messages) == 0 {
		return ""
	}
	ordered := make([]string, 0, len(messages))
	seen := make(map[string]bool, len(messages))
	for _, message := range messages {
		message = strings.TrimSpace(message)
		if message == "" || seen[message] {
			continue
		}
		seen[message] = true
		ordered = append(ordered, message)
	}
	return strings.Join(ordered, "; ")
}

func pendingToolFailureMessages(failures []pendingToolFailure) []string {
	messages := make([]string, 0, len(failures))
	for _, failure := range failures {
		messages = append(messages, failure.message)
	}
	return messages
}

func recoverMatchingToolFailures(failures []pendingToolFailure, successfulToolName string) ([]pendingToolFailure, int) {
	if len(failures) == 0 {
		return failures, 0
	}
	successfulToolName = normalizeRecoveryToolName(successfulToolName)
	remaining := failures[:0]
	recovered := 0
	for _, failure := range failures {
		if failure.toolName == "" || failure.toolName == successfulToolName {
			recovered++
			continue
		}
		remaining = append(remaining, failure)
	}
	return remaining, recovered
}

func normalizeRecoveryToolName(toolName string) string {
	toolName = strings.ToLower(strings.TrimSpace(toolName))
	return strings.ReplaceAll(toolName, "-", "_")
}

func optionString(options map[string]interface{}, key string) string {
	if len(options) == 0 {
		return ""
	}
	raw, ok := options[key]
	if !ok {
		return ""
	}
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value)
	case fmt.Stringer:
		return strings.TrimSpace(value.String())
	default:
		return ""
	}
}

// optionStringList reads a string-list option. Accepted shapes: []string,
// []interface{} of strings, or a comma/space separated string (so config files
// and CLI flags can share the key). Empty entries are dropped.
func optionStringList(options map[string]interface{}, keys ...string) []string {
	if len(options) == 0 || len(keys) == 0 {
		return nil
	}
	var raw interface{}
	for _, key := range keys {
		if value, ok := options[key]; ok {
			raw = value
			break
		}
	}
	var values []string
	switch typed := raw.(type) {
	case nil:
		return nil
	case []string:
		values = append(values, typed...)
	case []interface{}:
		for _, item := range typed {
			if text, ok := item.(string); ok {
				values = append(values, text)
			}
		}
	case string:
		values = append(values, strings.FieldsFunc(typed, func(r rune) bool {
			return r == ',' || r == ';' || unicode.IsSpace(r)
		})...)
	default:
		return nil
	}
	cleaned := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		cleaned = append(cleaned, trimmed)
	}
	if len(cleaned) == 0 {
		return nil
	}
	return cleaned
}

func optionMap(options map[string]interface{}, key string) map[string]interface{} {
	if len(options) == 0 {
		return nil
	}
	raw, ok := options[key]
	if !ok {
		return nil
	}
	value, ok := raw.(map[string]interface{})
	if !ok || len(value) == 0 {
		return nil
	}
	cloned := make(map[string]interface{}, len(value))
	for childKey, childValue := range value {
		cloned[childKey] = cloneOptionValue(childValue)
	}
	return cloned
}

func optionValue(options map[string]interface{}, key string) interface{} {
	if len(options) == 0 {
		return nil
	}
	value, ok := options[key]
	if !ok {
		return nil
	}
	return value
}

func permissionModeFromContext(ctx context.Context) runtimepolicy.Mode {
	// A live source attached by the control plane wins over the RunMeta
	// snapshot: the snapshot is frozen at submit time, while the source is
	// consulted per evaluation so an in-flight session mode switch (ACP
	// session/set_config_option on "mode") applies to the running turn.
	if source, ok := team.PermissionModeSourceFromContext(ctx); ok {
		if mode := strings.TrimSpace(source()); mode != "" {
			return runtimepolicy.Mode(mode)
		}
	}
	meta, ok := team.GetRunMeta(ctx)
	if !ok || meta == nil {
		return ""
	}
	return runtimepolicy.Mode(strings.TrimSpace(meta.PermissionMode))
}

func cloneOptionValue(value interface{}) interface{} {
	switch typed := value.(type) {
	case map[string]interface{}:
		cloned := make(map[string]interface{}, len(typed))
		for key, item := range typed {
			cloned[key] = cloneOptionValue(item)
		}
		return cloned
	case []interface{}:
		cloned := make([]interface{}, len(typed))
		for index, item := range typed {
			cloned[index] = cloneOptionValue(item)
		}
		return cloned
	case []string:
		cloned := make([]string, len(typed))
		copy(cloned, typed)
		return cloned
	default:
		return typed
	}
}

// spawnSubagentsToolDefinition builds the model-visible subagent_spawn_batch
// definition. suspensionAvailable is the I9 durability probe (SupportsSuspension,
// design §6.13): when the batch control plane cannot survive a restart the
// description must say so, because a parked turn then cannot be resumed after a
// crash. The dispatch itself stays asynchronous — P3 / C4-1 deleted the inline
// blocking path, so nothing falls back to a synchronous wait any more.
func spawnSubagentsToolDefinition(suspensionAvailable bool, agentCatalog string, caps SubagentCapabilities) types.ToolDefinition {
	description := "Spawn isolated subagents for parallel subtasks. Use only when tasks are independent or when hard/expert work benefits from isolated research, writing, or verification. Include difficulty, difficulty_rationale and task_type for every child task when known. Leave provider/model empty unless explicitly requested; runtime routing maps difficulty to local provider/model configuration. Dispatch is asynchronous: the call returns a batch handle immediately and lifecycle updates arrive later through supervision resume. Use read_only for the write boundary; read_only does not remove shell. Set shell=false only when the child must have no shell at all. Child lifetime is parent-controlled: there is no per-task or per-batch model-set timeout field; use subagent_close/subagent_cancel to converge and subagent_wait(timeout_ms=...) to wait. " + runtimepolicy.SubagentWriterPolicyDescription
	if catalog := strings.TrimSpace(agentCatalog); catalog != "" {
		description += "\n\nAvailable agent definitions (pass the name as agent_type to inherit its defaults):\n" + catalog
	}
	if !suspensionAvailable {
		description += " This session does not support supervised suspension (当前会话不支持托管挂起): the batch control plane does not survive a restart, so a parked turn cannot be resumed after a crash. The dispatch still returns a batch handle and the host projects one degradation warning."
	}
	definition := types.ToolDefinition{
		Name:        SpawnSubagentsToolName,
		Description: description,
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"batch_idempotency_key": map[string]interface{}{
					"type":        "string",
					"description": "Optional dedupe key scoped to the parent session: repeating the same key returns the existing background batch instead of creating a duplicate.",
				},
				"agents": map[string]interface{}{
					"type": "array",
					"items": map[string]interface{}{
						"type": "object",
						"properties": map[string]interface{}{
							"id":   map[string]interface{}{"type": "string"},
							"role": map[string]interface{}{"type": "string", "description": "Deprecated routing alias (kept one release); prefer task_type."},
							"agent_type": map[string]interface{}{
								"type":        "string",
								"description": "Optional portable agent definition (builtin/user/project) whose defaults fill omitted fields: read_only, tools_whitelist, model/provider/reasoning_effort, max_turns, completion_requirement. Explicit task fields win. Use only names from the available-agent list.",
							},
							"goal":                 map[string]interface{}{"type": "string"},
							"difficulty":           map[string]interface{}{"type": "string", "enum": []string{"easy", "normal", "hard", "expert"}, "description": "Estimated task difficulty. Local runtime treats this as a routing hint."},
							"difficulty_rationale": map[string]interface{}{"type": "string", "description": "Short reason for the difficulty rating."},
							"task_type": map[string]interface{}{
								"type":        "string",
								"enum":        modelrouting.TaskTypes(),
								"description": "Optional closed-enum task category for routing and audit.",
							},
							"task_subject": map[string]interface{}{
								"type":        "string",
								"description": "Optional audit-only one-line task summary.",
							},
							"provider":         map[string]interface{}{"type": "string", "description": "Optional provider hint. The local runtime may ignore it unless explicitly allowed."},
							"reasoning_effort": map[string]interface{}{"type": "string", "enum": []string{"low", "medium", "high", "max"}, "description": "Optional reasoning effort hint. The local runtime validates it against local policy and reports unsupported values in route_warnings."},
							"thinking_effort":  map[string]interface{}{"type": "string", "description": "Deprecated alias for reasoning_effort."},
							"completion_requirement": map[string]interface{}{
								"type":        "string",
								"enum":        []string{"none", "complete_task"},
								"description": "none (default) or complete_task for child harness loops; empty inherits none.",
							},
							"tools_whitelist": map[string]interface{}{
								"type":        "array",
								"items":       map[string]interface{}{"type": "string"},
								"description": "Optional child tool allowlist. Tasks that must run commands (builds/tests/git/package managers) need shell present; omitting it hides the shell tool from the child. Set the sibling shell option to false to remove shell entirely. In read-only tasks, write-like entries are automatically filtered instead of rejecting the whole child batch.",
							},
							"depends_on": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
							"write_paths": map[string]interface{}{
								"type":        "array",
								"items":       map[string]interface{}{"type": "string"},
								"description": "Optional files or directories this task may modify. Declared paths make the process-wide writer fence cheap: writers whose write_paths are disjoint run concurrently, while overlapping or undeclared writers serialize. Declaring write_paths also classifies the task as a writer (fenced and serialized), so use it for shell-capable tasks that modify files. Paths are cleaned and compared textually; keep them relative to the project root and consistent with the other tasks. Omit for read-only tasks.",
							},
							"patches": map[string]interface{}{
								"type": "array",
								"items": map[string]interface{}{
									"type": "object",
									"properties": map[string]interface{}{
										"path":    map[string]interface{}{"type": "string"},
										"summary": map[string]interface{}{"type": "string"},
										"diff":    map[string]interface{}{"type": "string"},
									},
								},
							},
							"model": map[string]interface{}{"type": "string"},
							"budget_tokens": map[string]interface{}{
								"type":        "integer",
								"minimum":     1,
								"maximum":     subagentNumericOptionMax,
								"description": "Optional per-task token cap. It is not a way to request an unlimited run: 0 or a negative value is ignored (the routed or host default applies) and the effective value is reported back in route_warnings, so omit the field instead of sending 0. Values above the maximum are clipped and reported the same way.",
							},
							"max_turns": map[string]interface{}{
								"type":        "integer",
								"minimum":     1,
								"maximum":     subagentNumericOptionMax,
								"description": "Optional per-task loop-step cap. 0 or a negative value is ignored and reported in route_warnings; omit to inherit the agent_type definition or session default.",
							},
							"read_only": map[string]interface{}{
								"type":        "boolean",
								"description": runtimepolicy.ReadOnlyChildOptionDescription,
							},
							"shell": map[string]interface{}{
								"type":        "boolean",
								"description": "Set false to remove shell-like tools from this child and deny them at execution. Omit or set true to inherit: read_only children can run only read-only commands; writable children get the parent's shell surface. The parent controls child lifetime; there is no per-task timeout field.",
							},
						},
						"required": []string{"goal"},
					},
				},
			},
			"required": []string{"agents"},
		},
	}
	// 能力协商的第三层（G7 三层一致）：未授予的能力位不进 schema——
	// 模型看得见却调不通的工具字段会浪费轮次，也让预算敏感场景
	// （长会话压缩轨迹）被恒定 schema 增量推高。授予后字段原样出现。
	properties := definition.Parameters["properties"].(map[string]interface{})
	agentsItems := properties["agents"].(map[string]interface{})["items"].(map[string]interface{})["properties"].(map[string]interface{})
	if caps.ForkContext {
		agentsItems["context"] = map[string]interface{}{
			"type":        "string",
			"enum":        []string{"fresh", "fork"},
			"description": "fresh (default) starts the child with no conversation history; the task must be self-contained. fork seeds the child with a one-time snapshot of this conversation's completed turns (it does not see the current in-flight turn). Fork children always inherit this route — provider/model overrides are rejected.",
		}
		agentsItems["fork_messages"] = map[string]interface{}{
			"type":        "integer",
			"minimum":     1,
			"description": "Optional: with context=\"fork\", seed the child with only the most recent N messages of the completed-turn snapshot (same N semantics as the session-level fork_turns=N knob). The window is applied before the snapshot token ceiling, so a reduced window can succeed where a full fork is refused. Omit for the full snapshot.",
		}
	}
	// handoff_in 与 OutputSchema 同进退：handoff 是结构化通道的一部分，
	// 未授予结构化能力的部署同样不暴露该字段（schema 零增量）。
	if caps.OutputSchema {
		agentsItems["report_schema"] = map[string]interface{}{
			"type":        "object",
			"description": "Optional object-rooted JSON Schema for the child's final structured report.",
		}
		agentsItems["handoff_in"] = map[string]interface{}{
			"type":        "object",
			"description": "Optional normalized handoff carried into the child prompt (writer→verifier relay). Shape: {status: continue|complete|blocked, summary, evidence[], next_steps[], blocker}. continue needs next_steps and an empty blocker; complete needs evidence with no next_steps; blocked needs a concrete blocker.",
		}
	}
	return definition
}

func summarizeToolAvailability(tools []types.ToolDefinition) map[string]interface{} {
	if len(tools) == 0 {
		return nil
	}
	requiresActiveTeamRun := make([]string, 0, 4)
	deferredTools := make([]string, 0, 4)
	for _, tool := range tools {
		name := strings.TrimSpace(tool.Name)
		if name == "" || len(tool.Metadata) == 0 {
			continue
		}
		if availability, _ := tool.Metadata["availability"].(string); strings.EqualFold(strings.TrimSpace(availability), "requires_active_team_run") {
			requiresActiveTeamRun = append(requiresActiveTeamRun, name)
		}
		if deferred, _ := tool.Metadata["defer_loading"].(bool); deferred {
			deferredTools = append(deferredTools, name)
		}
	}
	if len(requiresActiveTeamRun) == 0 && len(deferredTools) == 0 {
		return nil
	}
	summary := make(map[string]interface{}, 2)
	if len(requiresActiveTeamRun) > 0 {
		summary["requires_active_team_run"] = requiresActiveTeamRun
	}
	if len(deferredTools) > 0 {
		summary["deferred_tools"] = deferredTools
	}
	return summary
}

func summarizeToolSurface(tools []types.ToolDefinition) map[string]interface{} {
	return runtimeskill.BuildToolSurfaceSummary(tools)
}

func (loop *ReActLoop) summarizeEffectiveToolSurface(tools []types.ToolDefinition, filteredTools []string) map[string]interface{} {
	if loop == nil || loop.agent == nil || (len(tools) == 0 && len(filteredTools) == 0) {
		return nil
	}
	policy := loop.agent.GetToolExecutionPolicy()
	if policy == nil {
		return nil
	}
	allowed := make([]string, 0, len(tools))
	// The provider surface no longer contains policy-denied tools, so the blocked
	// list is rebuilt from the names the surface filter removed plus any residual
	// denials found in the shipped list.
	blocked := make([]string, 0, len(tools)+len(filteredTools))
	seenBlocked := make(map[string]bool, len(filteredTools))
	for _, rawName := range filteredTools {
		name := strings.TrimSpace(rawName)
		if name == "" || seenBlocked[name] {
			continue
		}
		seenBlocked[name] = true
		blocked = append(blocked, name)
	}
	for _, tool := range tools {
		name := strings.TrimSpace(tool.Name)
		if name == "" {
			continue
		}
		if policy.AllowsDefinition(name) {
			allowed = append(allowed, name)
		} else if !seenBlocked[name] {
			seenBlocked[name] = true
			blocked = append(blocked, name)
		}
	}
	summary := map[string]interface{}{
		"catalog_count":  len(tools) + len(blocked),
		"count":          len(allowed),
		"names":          allowed,
		"read_only":      policy.ReadOnly,
		"shell_disabled": policy.ShellDisabled,
	}
	if len(blocked) > 0 {
		summary["blocked"] = blocked
	}
	if policy.ReadOnly {
		summary["policy_source"] = loop.readOnlyPolicySource()
		summary["overridable"] = false
	}
	return summary
}

// metadataStringSlice extracts a string list from request metadata.
func metadataStringSlice(metadata map[string]interface{}, key string) []string {
	if metadata == nil {
		return nil
	}
	switch typed := metadata[key].(type) {
	case []string:
		return typed
	case []interface{}:
		values := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok && text != "" {
				values = append(values, text)
			}
		}
		return values
	default:
		return nil
	}
}

func stringValue(value interface{}) string {
	text, _ := value.(string)
	return text
}

func intValue(value interface{}) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int32:
		return int(typed)
	case int64:
		return int(typed)
	case float32:
		return int(typed)
	case float64:
		return int(typed)
	default:
		return 0
	}
}

func boolValue(value interface{}) bool {
	flag, _ := value.(bool)
	return flag
}

func stringSliceValue(value interface{}) []string {
	items, ok := value.([]interface{})
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok && text != "" {
			out = append(out, text)
		}
	}
	return out
}

func filePatchSliceValue(value interface{}) []FilePatch {
	items, ok := value.([]interface{})
	if !ok {
		return nil
	}
	patches := make([]FilePatch, 0, len(items))
	for _, item := range items {
		patchMap, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		patch := FilePatch{
			Path:               stringValue(patchMap["path"]),
			Summary:            stringValue(patchMap["summary"]),
			Diff:               stringValue(patchMap["diff"]),
			ApplyStatus:        stringValue(patchMap["apply_status"]),
			AppliedBy:          stringSliceValue(patchMap["applied_by"]),
			ArtifactRefs:       stringSliceValue(patchMap["artifact_refs"]),
			VerificationStatus: stringValue(patchMap["verification_status"]),
			VerifiedBy:         stringSliceValue(patchMap["verified_by"]),
		}
		if patch.Path == "" && patch.Summary == "" && patch.Diff == "" {
			continue
		}
		patches = append(patches, patch)
	}
	return patches
}

func firstNonEmptySubagentValue(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
