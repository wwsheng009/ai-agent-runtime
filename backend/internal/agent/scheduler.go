package agent

import (
	"context"
	"errors"
	"fmt"
	pathpkg "path"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentresult"
	runtimeerrors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
	runtimehooks "github.com/wwsheng009/ai-agent-runtime/internal/hooks"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// FilePatch 预留给 writer agent 的 patch 回执。
type FilePatch struct {
	Path               string   `json:"path,omitempty" yaml:"path,omitempty"`
	Diff               string   `json:"diff,omitempty" yaml:"diff,omitempty"`
	Summary            string   `json:"summary,omitempty" yaml:"summary,omitempty"`
	ApplyStatus        string   `json:"apply_status,omitempty" yaml:"apply_status,omitempty"`
	AppliedBy          []string `json:"applied_by,omitempty" yaml:"applied_by,omitempty"`
	ArtifactRefs       []string `json:"artifact_refs,omitempty" yaml:"artifact_refs,omitempty"`
	VerificationStatus string   `json:"verification_status,omitempty" yaml:"verification_status,omitempty"`
	VerifiedBy         []string `json:"verified_by,omitempty" yaml:"verified_by,omitempty"`
}

// SubagentTask 描述一个子代理任务包。
type SubagentTask struct {
	ID string `json:"id,omitempty" yaml:"id,omitempty"`
	// ChildSessionID is the durable child session identity persisted on the
	// batch task row. It is execution metadata, never part of the model-facing
	// task payload. Retries and recovery address the same logical child session
	// after a process restart.
	ChildSessionID string `json:"-" yaml:"-"`
	Role           string `json:"role,omitempty" yaml:"role,omitempty"`
	// TaskType/TaskSubject 是 v4 新增可选字段（plan SA-1/SA-3）：封闭枚举类别
	// 与审计短说明。Role 保留为编排轴 + 路由兼容别名。
	TaskType            string      `json:"task_type,omitempty" yaml:"task_type,omitempty"`
	TaskSubject         string      `json:"task_subject,omitempty" yaml:"task_subject,omitempty"`
	Goal                string      `json:"goal" yaml:"goal"`
	Difficulty          string      `json:"difficulty,omitempty" yaml:"difficulty,omitempty"`
	DifficultyRationale string      `json:"difficulty_rationale,omitempty" yaml:"difficulty_rationale,omitempty"`
	Provider            string      `json:"provider,omitempty" yaml:"provider,omitempty"`
	Model               string      `json:"model,omitempty" yaml:"model,omitempty"`
	ReasoningEffort     string      `json:"reasoning_effort,omitempty" yaml:"reasoning_effort,omitempty"`
	RoutingSource       string      `json:"-" yaml:"-"`
	RouteWarnings       []string    `json:"-" yaml:"-"`
	ToolsWhitelist      []string    `json:"tools_whitelist,omitempty" yaml:"tools_whitelist,omitempty"`
	DependsOn           []string    `json:"depends_on,omitempty" yaml:"depends_on,omitempty"`
	PatchContext        []FilePatch `json:"patches,omitempty" yaml:"patches,omitempty"`
	BudgetTokens        int         `json:"budget_tokens,omitempty" yaml:"budget_tokens,omitempty"`
	TimeoutSec          int         `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	ReadOnly            bool        `json:"read_only,omitempty" yaml:"read_only,omitempty"`
	// ShellDisabled removes the shell surface without making the child
	// read-only. It is set by the model-facing shell=false option and only ever
	// narrows the inherited parent boundary.
	ShellDisabled bool `json:"shell_disabled,omitempty" yaml:"shell_disabled,omitempty"`
	// AgentType optionally references a portable agent definition
	// (.agents/agents/*.md, ~/.aicli/agents/*, builtin) whose defaults
	// (read-only, tools, model/provider/reasoning, maxTurns, completion) fill
	// any field the task left empty. Explicit task fields always win.
	AgentType string `json:"agent_type,omitempty" yaml:"agent_type,omitempty"`
	// MaxTurns caps this child's loop steps (0 = inherit the session config).
	// Sourced from the referenced agent definition when present.
	MaxTurns int `json:"max_turns,omitempty" yaml:"max_turns,omitempty"`
	// ReadOnlySource records an inherited or explicit read-only boundary for
	// diagnostics. It is internal metadata and is not part of the tool payload.
	ReadOnlySource string `json:"-" yaml:"-"`
	// ReadOnlyFilteredTools contains write-like tools removed from the
	// requested whitelist before the child is started. It is internal audit
	// metadata; execution policy remains the final hard boundary.
	ReadOnlyFilteredTools []string `json:"-" yaml:"-"`
	// ShellFilteredTools lists shell-like tools removed from the requested
	// whitelist because the task asked for shell=false. Internal audit metadata;
	// the execution policy remains the hard boundary.
	ShellFilteredTools []string `json:"-" yaml:"-"`
	// CompletionRequirement is none|complete_task for child harness loops.
	// Empty inherits none at the child factory (team workers set complete_task via RunMeta).
	CompletionRequirement string `json:"completion_requirement,omitempty" yaml:"completion_requirement,omitempty"`
	// WritePaths declares the files or directories this task may modify. It is
	// the writer fence's cheap-path input: writers whose declared paths are
	// disjoint may run concurrently, while overlapping or undeclared writers
	// serialize on the process-wide SubagentWriterArbiter. Empty means "no
	// declaration" (whole-workspace claim), never "cannot write".
	WritePaths []string `json:"write_paths,omitempty" yaml:"write_paths,omitempty"`
	// Context selects the child context mode: "" / "fresh" (default, current
	// behavior) or "fork" (inherit a snapshot of the parent's context; P2-1').
	// Fork requests are rejected at capability admission until the fork
	// capability is granted (capabilities.go Negotiate).
	Context string `json:"context,omitempty" yaml:"context,omitempty"`
	// ForkMessages bounds a fork snapshot to the most recent N messages of the
	// parent's completed-turn history（batch 路径对 direct spawn `fork_turns=N`
	// 的等价参数，单位同为「最近 N 条消息」）。0 = 全量快照。仅在
	// Context="fork" 时有效；其他组合在 decode 准入期直接拒绝。
	ForkMessages int `json:"fork_messages,omitempty" yaml:"fork_messages,omitempty"`
	// ReportSchema optionally requests a structured final report from the
	// child (P1-2' submit_report contract). Object-rooted JSON Schema.
	// Rejected at capability admission while OutputSchema is not granted.
	ReportSchema map[string]interface{} `json:"report_schema,omitempty" yaml:"report_schema,omitempty"`
	// ReportSchemaGranted marks a deployment-owned report contract (internal
	// kernels such as iterate_goal): the schema is imposed by the deployment
	// itself, not negotiated as a model request, so capability admission does
	// not refuse it. Never set from the model-facing decode path; the submit
	// contract still validates the delivered report regardless.
	ReportSchemaGranted bool `json:"-" yaml:"-"`
	// HandoffIn optionally carries the previous round's normalized handoff
	// into the child prompt (writer→verifier relay, iterate_goal rounds).
	// Nil means "no handoff"; present values are validated before use.
	HandoffIn *Handoff `json:"handoff_in,omitempty" yaml:"handoff_in,omitempty"`
	// CapabilityRefusals records the admission-time capability negotiation
	// outcome for this task. Populated by prepareTasks; empty means granted.
	// Internal audit metadata; not part of the model-facing payload.
	CapabilityRefusals []CapabilityRefusal `json:"-" yaml:"-"`
}

// SubagentResult 是父代理可见的结构化回执。
type SubagentResult struct {
	ID               string `json:"id,omitempty" yaml:"id,omitempty"`
	Role             string `json:"role,omitempty" yaml:"role,omitempty"`
	SessionID        string `json:"session_id,omitempty" yaml:"session_id,omitempty"`
	ParentSessionID  string `json:"parent_session_id,omitempty" yaml:"parent_session_id,omitempty"`
	ParentToolCallID string `json:"parent_tool_call_id,omitempty" yaml:"parent_tool_call_id,omitempty"`
	ReadOnly         bool   `json:"read_only,omitempty" yaml:"read_only,omitempty"`
	// ReadOnlySource records the effective read-only boundary origin (explicit /
	// agentdef / parent_tool_execution_policy) for the parent spawn report and
	// the child prompt banner, so the parent can see WHY writes were stripped.
	ReadOnlySource string `json:"read_only_source,omitempty" yaml:"read_only_source,omitempty"`
	// ReadOnlyFilteredTools lists write-like tools dropped from the requested
	// whitelist because the child ran read-only. It is surfaced to the parent so
	// a silently narrowed allowlist is visible in the spawn report.
	ReadOnlyFilteredTools []string `json:"read_only_filtered_tools,omitempty" yaml:"read_only_filtered_tools,omitempty"`
	// ShellDisabled reports whether the child had no shell surface.
	ShellDisabled bool `json:"shell_disabled,omitempty" yaml:"shell_disabled,omitempty"`
	// ShellFilteredTools lists shell-like tools dropped because shell=false.
	ShellFilteredTools []string            `json:"shell_filtered_tools,omitempty" yaml:"shell_filtered_tools,omitempty"`
	BudgetTokens       int                 `json:"budget_tokens,omitempty" yaml:"budget_tokens,omitempty"`
	Success            bool                `json:"success" yaml:"success"`
	TurnID             string              `json:"turn_id,omitempty" yaml:"turn_id,omitempty"`
	EpisodeID          string              `json:"episode_id,omitempty" yaml:"episode_id,omitempty"`
	Summary            string              `json:"summary" yaml:"summary"`
	Patches            []FilePatch         `json:"patches,omitempty" yaml:"patches,omitempty"`
	Findings           []string            `json:"findings,omitempty" yaml:"findings,omitempty"`
	Usage              *types.TokenUsage   `json:"usage,omitempty" yaml:"usage,omitempty"`
	Error              string              `json:"error,omitempty" yaml:"error,omitempty"`
	Contract           *agentresult.Result `json:"result_contract,omitempty" yaml:"result_contract,omitempty"`
	// 失败分类与重试证据（方案 §6.1）：供父代理选择重派/拆分/本地完成，
	// 并随 subagent.completed 载荷进入分析库（failure_category 等）。
	FailureCategory string `json:"failure_category,omitempty" yaml:"failure_category,omitempty"`
	ErrorCode       string `json:"error_code,omitempty" yaml:"error_code,omitempty"`
	Retryable       bool   `json:"retryable,omitempty" yaml:"retryable,omitempty"`
	Attempt         int    `json:"attempt,omitempty" yaml:"attempt,omitempty"`
	MaxAttempts     int    `json:"max_attempts,omitempty" yaml:"max_attempts,omitempty"`
	RetryReason     string `json:"retry_reason,omitempty" yaml:"retry_reason,omitempty"`
	RetryAdvice     string `json:"retry_advice,omitempty" yaml:"retry_advice,omitempty"`
	// Route 是父代理可见的一行路由回执（G7）。不参与序列化：它只用于
	// renderSubagentResults 的文本回执，避免改变既有 payload 契约。
	Route subagentRouteReceipt `json:"-" yaml:"-"`
	// HandoffOut 是子级返回的规范化交接报告（P1-2'）。可选：nil 表示该
	// 子级未使用 handoff 通道；非 nil 已通过状态机校验（无效值在结果构建
	// 时降级为 RouteWarnings，不进入本字段）。
	HandoffOut *Handoff `json:"handoff_out,omitempty" yaml:"handoff_out,omitempty"`
	// StructuredReport 是子级经 submit_report 交付的自定义结构化报告
	// （report_schema 契约，P1-2'）。提交时已做契约校验（required /
	// additionalProperties）；这里原样承载 schema 定义的任意字段集。
	StructuredReport map[string]interface{} `json:"structured_report,omitempty" yaml:"structured_report,omitempty"`
	// §6.2（行动文档 P0）：失败 attempt 仍可能产出部分结构化结果（usage、
	// findings/patches/observations）。默认失败分支会静默丢弃，导致分析侧
	// 把"有消耗、有部分产出的失败"聚合为 cost=0、output=0。以下字段用于
	// 把"失败但有部分产出"与"彻底未运行"区分开，供父代理继续消费中间结果。
	// PartialOutput=true 表示失败 result 仍包含可消费的 usage、文本或观察；
	// 不要求 runErr 非 nil，因为 loop.run 的预算/探索限制可能以 result 失败返回。
	PartialOutput bool `json:"partial_output,omitempty" yaml:"partial_output,omitempty"`
	// PartialFindingsCount / PartialPatchCount 是失败 attempt 已收集的观察数量，
	// 与 Success=false 同时出现时说明父代理有可消费的中间证据。
	PartialFindingsCount int `json:"partial_findings_count,omitempty" yaml:"partial_findings_count,omitempty"`
	PartialPatchCount    int `json:"partial_patch_count,omitempty" yaml:"partial_patch_count,omitempty"`
	// UsageByAttempt 按调度 attempt 顺序保留各次 loop 的累计用量；attempt 字段
	// 在 usage_by_attempt 事件投影中显式输出，避免重试链只留下最后一次用量。
	UsageByAttempt []*types.TokenUsage `json:"usage_by_attempt,omitempty" yaml:"usage_by_attempt,omitempty"`
	// §6.1（行动文档 P0）：取消来源分层。childCtx 因 route timeout 触发时记
	// task_timeout；父会话取消记 parent_cancel；其余按 runErr 文本兜底。用于
	// 把"batch deadline / task route timeout / provider 取消"区分开，避免 batch
	// timeout 吞掉 task 的真实取消源。空白表示非取消类失败。
	CancelSource string `json:"cancel_source,omitempty" yaml:"cancel_source,omitempty"`
	// RetrySkipped 解释为何没有发生后续 attempt：deadline 预算不足（最典型）、
	// 非只读任务、非瞬时类别或已达上限。空白表示"本就该只跑一次"，非空时
	// 与 Retryable=true 不能同时误导父代理以为会重派。
	RetrySkipped string `json:"retry_skipped,omitempty" yaml:"retry_skipped,omitempty"`
	// RemainingMS 是终态时任务上下文剩余的 deadline 预算；0 表示没有可观测
	// 的 deadline 或已经耗尽。它与 RetrySkipped 配合使用，避免只看
	// max_attempts 无法判断是否还有机会重试。
	RemainingMS int64 `json:"remaining_ms,omitempty" yaml:"remaining_ms,omitempty"`
	// §6.1-1（行动文档 P0）：attempt 时序与重试预算观测，回答"第二次为什么
	// 没有执行"。AttemptStartedAt 是最后一次 attempt 的起跑时刻；
	// AttemptDeadline/BatchDeadline 是 route timeout 与父 batch 上下文的绝对
	// deadline（nil = 未配置，不可观测）；RetryBudgetMS 是按同一放行公式扣除
	// backoff 后剩余的毫秒预算（0 = 不可观测或已不足）。
	AttemptStartedAt *time.Time `json:"attempt_started_at,omitempty" yaml:"attempt_started_at,omitempty"`
	AttemptDeadline  *time.Time `json:"attempt_deadline,omitempty" yaml:"attempt_deadline,omitempty"`
	BatchDeadline    *time.Time `json:"batch_deadline,omitempty" yaml:"batch_deadline,omitempty"`
	RetryBudgetMS    int64      `json:"retry_budget_ms,omitempty" yaml:"retry_budget_ms,omitempty"`
}

// SubagentSchedulerConfig 控制子代理并发与递归深度。
type SubagentSchedulerConfig struct {
	MaxConcurrent int `json:"maxConcurrent" yaml:"maxConcurrent"`
	MaxDepth      int `json:"maxDepth" yaml:"maxDepth"`
	// ChildSessionExecutor, when set, runs every prepared child through the
	// host's normal Session/SessionActor runtime. Batch orchestration
	// (dependencies, concurrency, retries, result contracts) stays here.
	ChildSessionExecutor SubagentChildSessionExecutor `json:"-" yaml:"-"`
	// WriterArbiter is the process-wide single-writer fence. Writers are
	// already serialized inside one batch, so the real concurrency risk lives
	// across batches: every scheduler a host builds shares the same arbiter and
	// writers can no longer run concurrently by accident. Declared write_paths
	// keep disjoint writers parallel; nil = no arbitration (writers only
	// serialize inside their own batch, the pre-arbiter behavior). A depth-N
	// delegation chain runs inside its ancestor's claim through the context
	// (see withSubagentWriterClaim), so the fence cannot deadlock against
	// itself.
	WriterArbiter *SubagentWriterArbiter `json:"-" yaml:"-"`
	// GlobalLimiter is an optional process-wide admission limiter shared by
	// every SubagentScheduler a host builds. MaxConcurrent bounds one batch;
	// GlobalLimiter bounds the sum of all batches running in the process, which
	// is what removes the historical 4×N overshoot (N background batches each
	// getting their own 4-slot window). nil = no process-wide ceiling, i.e. the
	// per-batch MaxConcurrent remains the only limit.
	//
	// Durable/concurrency semantics: a slot is held only for the duration of
	// one child execution and is released by the goroutine that acquired it
	// (defer, so an error or a cancelled context cannot leak it). A depth-N
	// delegation chain does not acquire a second slot for its subtree — the
	// descendant wave detects the slot already held by its ancestor through the
	// context (see withSubagentGlobalSlot) and runs under it, so a saturated
	// limiter cannot deadlock against itself.
	GlobalLimiter *SubagentConcurrencyLimiter `json:"-" yaml:"-"`
	// MaxQueueDepth is the opt-in backpressure knob for one reader wave: with a
	// positive value a wave carrying more than MaxConcurrent+MaxQueueDepth
	// reader tasks is rejected before any child starts, naming both limits and
	// the agents.maxConcurrentQueueDepth knob. 0 (default) preserves the
	// historical behavior — unbounded waiting, no queue depth limit.
	MaxQueueDepth int `json:"maxQueueDepth,omitempty" yaml:"maxQueueDepth,omitempty"`
	// QueueTimeout is the opt-in bound on how long one task may wait for a
	// per-batch concurrency slot. 0 (default) waits indefinitely, exactly like
	// before this knob existed; a positive value fails the batch with an
	// actionable timeout error instead of queueing forever.
	QueueTimeout time.Duration `json:"queueTimeout,omitempty" yaml:"queueTimeout,omitempty"`
	// DelegationPolicy controls whether an agent created by this scheduler may
	// create another execution node. The empty value is the root/default
	// policy: the current agent may delegate, but its children are restricted
	// unless the caller explicitly sets "enabled".
	DelegationPolicy string `json:"delegationPolicy,omitempty" yaml:"delegationPolicy,omitempty"`
	// MaxConsecutiveFailures opens a circuit after this many consecutive
	// unsuccessful batches. Zero uses the conservative runtime default.
	MaxConsecutiveFailures int                                     `json:"maxConsecutiveFailures" yaml:"maxConsecutiveFailures"`
	Routing                *agentconfig.AICLISubagentRoutingConfig `json:"-" yaml:"-"`
	// MaxAttemptsPerTask 是**只读任务瞬时失败**的任务级有界重试上限
	//（方案 §6.2）。0 使用默认值 2；1 表示关闭自动重试。
	// 写任务永不在任务级自动重试（避免重复副作用），只产出 §6.1 的建议。
	MaxAttemptsPerTask int `json:"maxAttemptsPerTask,omitempty" yaml:"maxAttemptsPerTask,omitempty"`
	// Capabilities 是 spawn 准入的能力位来源（P1-1'）。nil = DefaultCapabilities()：
	// 现状已支持的请求位全开、新能力位（fork/结构化回执）默认关（G4）。
	// 宿主按部署配置开启对应位；未授予的请求在 prepareTasks 即被拒绝。
	Capabilities *SubagentCapabilities `json:"-" yaml:"-"`
	// ForkMaxSnapshotTokens 是单个 fork 快照的 token 上限（P2-1'）。0 用运行时
	// 缺省（MaxForkSnapshotTokens）；超限的快照整体拒绝，绝不静默截断。
	ForkMaxSnapshotTokens int `json:"-" yaml:"-"`
}

// Capabilities 返回生效的 spawn 准入能力位（部署装配；nil 回落内建默认）。
// 模型侧 schema（subagent_spawn_batch 的 context / report_schema 字段）与准入共用
// 本方法，保证"schema 与准入门"同源（P1-1' 三层一致的第三层不再退化为
// 静态默认值）。
func (s *SubagentScheduler) Capabilities() SubagentCapabilities {
	if s == nil || s.config.Capabilities == nil {
		return DefaultCapabilities()
	}
	return *s.config.Capabilities
}

// 子代理任务级重试默认参数（§6.2：指数退避 + jitter，封顶 5s）。
const (
	defaultSubagentMaxAttemptsPerTask = 2
	defaultSubagentRetryBaseDelay     = 200 * time.Millisecond
	defaultSubagentRetryMaxDelay      = 5 * time.Second
)

// SubagentRunOptions 描述一次 parent -> child 协同批次的上下文。
type SubagentRunOptions struct {
	ParentIdentity   llm.SessionContext `json:"-"`
	TraceID          string
	ParentSessionID  string
	ParentTurnID     string
	ParentEpisodeID  string
	ParentToolCallID string
	Depth            int
	// ParentPromptCacheKey 是 spawn 时刻父会话的 prompt-cache key（§6.4：父/子
	// key 对账）。host 在派发时用父 epoch 生成；未知为空串（不猜测），子请求
	// 仅在有值时携带 parent_prompt_cache_key。
	ParentPromptCacheKey string
	// BatchID 是 durable 批次的 id（sync 路径为本次调用的批次 id；无批次上下文时
	// 为空）。仅用于 subagent.route.resolved 的审计载荷，使路由决策可按批次归集；
	// 不影响调度、限流或投递语义。
	BatchID string
	// OnTaskEvent, when set, is invoked serially as child tasks transition
	// between running and finished so a durable coordinator can mirror
	// progress without racing concurrent store writes from wave goroutines.
	// event is "started" | "completed".
	OnTaskEvent  func(taskID, event string)
	onTaskResult func(SubagentTask, SubagentResult)
	// OnTaskBound, when set, is invoked once per task as soon as the child
	// session id exists — i.e. before the child actually runs. It exists so a
	// durable coordinator can write child_session_id back at runtime instead of
	// only at terminal settle, which is what makes a running task resolvable by
	// task_id (subagent_wait / subagent_events) while it is still working.
	OnTaskBound func(taskID, childSessionID string)
	// TaskContext attaches durable task-local cancellation before any admission
	// gate. The release function unregisters the execution, not the durable
	// intent. Canceling this context must never cancel the batch or siblings.
	TaskContext func(context.Context, string) (context.Context, context.CancelFunc)
	// ParentHistory 供 fork 请求（context=fork）取父级已完成轮次快照。
	// 宿主（持有对话历史的层）在构造 SubagentRunOptions 时注入；nil 时 fork
	// 请求在 child build 阶段以可操作错误拒绝——绝不静默降级为 fresh（那会
	// 让"继承上下文"的委派在无人察觉的情况下丢失全部前期结论）。
	ParentHistory []types.Message
}

// notifyTaskEvent calls OnTaskEvent when configured. It is best-effort: the
// scheduler must not fail the run because a metadata mirror failed.
func (o SubagentRunOptions) notifyTaskEvent(taskID, event string) {
	if o.OnTaskEvent != nil {
		o.OnTaskEvent(taskID, event)
	}
}

func (o SubagentRunOptions) notifyStableTaskResult(task SubagentTask, result SubagentResult) {
	if o.onTaskResult != nil && (task.ReadOnly || len(result.Patches) == 0) {
		o.onTaskResult(task, result)
	}
}

// notifyTaskBound calls OnTaskBound when configured. Same best-effort contract
// as notifyTaskEvent: a metadata mirror must never fail the run.
func (o SubagentRunOptions) notifyTaskBound(taskID, childSessionID string) {
	if o.OnTaskBound != nil {
		o.OnTaskBound(taskID, childSessionID)
	}
}

// SubagentScheduler 在 Go 侧调度 fresh child agents。
type SubagentScheduler struct {
	parent                *Agent
	config                SubagentSchedulerConfig
	childSessionExecutor  SubagentChildSessionExecutor
	expertSem             chan struct{}
	delegationAllowed     bool
	nestedDelegationOptIn bool
	failureMu             sync.Mutex
	consecutiveFailures   int
	circuitOpen           bool
}

// NewSubagentScheduler 创建一个最小子代理调度器。
func NewSubagentScheduler(parent *Agent, config SubagentSchedulerConfig) *SubagentScheduler {
	if config.MaxConcurrent <= 0 {
		config.MaxConcurrent = 4
	}
	if config.MaxDepth <= 0 {
		config.MaxDepth = 1
	}
	if config.MaxConsecutiveFailures <= 0 {
		config.MaxConsecutiveFailures = 2
	}
	delegationAllowed, nestedOptIn := resolveDelegationPolicy(config.DelegationPolicy)
	scheduler := &SubagentScheduler{
		parent:                parent,
		config:                config,
		childSessionExecutor:  config.ChildSessionExecutor,
		delegationAllowed:     delegationAllowed,
		nestedDelegationOptIn: nestedOptIn,
	}
	if limit := subagentExpertConcurrencyLimit(config.Routing); limit > 0 {
		scheduler.expertSem = make(chan struct{}, limit)
	}
	return scheduler
}

// SubagentConcurrencyLimiter is the process-wide admission limiter for
// subagent executions (plan P1-4/H12). One limiter is shared by every
// SubagentScheduler a host builds, so N background batches can no longer each
// run their own MaxConcurrent window: the per-batch semaphore bounds one batch,
// this limiter bounds the sum.
//
// Concurrency semantics:
//   - A slot is acquired before a child execution starts and released when it
//     finishes, errors or is cancelled (callers must use defer).
//   - Acquire is context-aware: a cancelled caller fails fast instead of
//     occupying the queue forever.
//   - A nil *SubagentConcurrencyLimiter is valid and means "unlimited"; all
//     methods are nil-safe so an unset GlobalLimiter reproduces the historical
//     behavior exactly.
//   - The limiter is not durable state: it lives for the process, and nothing
//     about it is persisted. Durable lifecycle state stays in the agent
//     registry/batch store.
type SubagentConcurrencyLimiter struct {
	slots chan struct{}
}

// NewSubagentConcurrencyLimiter returns a limiter with the given ceiling, or
// nil (unlimited) when limit <= 0. Hosts size it from agents.maxThreads when
// that is positive; the documented "explicitly unlimited" value (-1) and the
// unset value both map to nil here.
func NewSubagentConcurrencyLimiter(limit int) *SubagentConcurrencyLimiter {
	if limit <= 0 {
		return nil
	}
	return &SubagentConcurrencyLimiter{slots: make(chan struct{}, limit)}
}

// Limit reports the configured ceiling; 0 means unlimited (nil receiver).
func (l *SubagentConcurrencyLimiter) Limit() int {
	if l == nil {
		return 0
	}
	return cap(l.slots)
}

// InFlight reports how many slots are currently held. It is a point-in-time
// read for admission probes (e.g. supervision resume gating, A6): the buffered
// count of the channel is safe to read without a lock and never blocks.
//
// A nil receiver reports 0, which callers must read together with Limit()==0
// ("no ceiling configured"), not as "no capacity left".
func (l *SubagentConcurrencyLimiter) InFlight() int {
	if l == nil {
		return 0
	}
	return len(l.slots)
}

// Acquire blocks until a slot is free or ctx is done. It returns nil when a
// slot was taken (the caller must Release exactly once, normally via defer) and
// ctx.Err() when the caller gave up; no slot is held in the error case.
func (l *SubagentConcurrencyLimiter) Acquire(ctx context.Context) error {
	if l == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case l.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Release returns one slot. It is nil-safe and idempotent-guarded: an
// unbalanced release (no outstanding acquire) is ignored rather than blocking
// the goroutine, which keeps a defer-based release panic-safe.
func (l *SubagentConcurrencyLimiter) Release() {
	if l == nil {
		return
	}
	select {
	case <-l.slots:
	default:
	}
}

// subagentGlobalSlotKey marks a context whose execution already holds a slot in
// the named limiter. It is how a depth-N delegation chain stays inside the slot
// its ancestor acquired instead of deadlocking against a saturated limiter.
type subagentGlobalSlotKey struct{}

func withSubagentGlobalSlot(ctx context.Context, limiter *SubagentConcurrencyLimiter) context.Context {
	if limiter == nil {
		return ctx
	}
	return context.WithValue(ctx, subagentGlobalSlotKey{}, limiter)
}

func subagentGlobalSlotHeld(ctx context.Context, limiter *SubagentConcurrencyLimiter) bool {
	if ctx == nil || limiter == nil {
		return false
	}
	held, _ := ctx.Value(subagentGlobalSlotKey{}).(*SubagentConcurrencyLimiter)
	return held == limiter
}

// acquireGlobalSlot admits one child execution into the process-wide limiter.
// acquired=false means nothing was taken, either because no limiter is
// configured or because this execution already runs inside an ancestor's slot.
func (s *SubagentScheduler) acquireGlobalSlot(ctx context.Context) (bool, error) {
	limiter := s.config.GlobalLimiter
	if limiter == nil || subagentGlobalSlotHeld(ctx, limiter) {
		return false, nil
	}
	if err := limiter.Acquire(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// releaseGlobalSlot returns the slot only when this execution acquired it.
func (s *SubagentScheduler) releaseGlobalSlot(acquired bool) {
	if !acquired {
		return
	}
	s.config.GlobalLimiter.Release()
}

// SubagentWriterArbiter is the process-wide single-writer fence for spawned
// subagents (see SubagentSchedulerConfig.WriterArbiter). Writers are already
// serialized inside one batch; this arbiter closes the real gap: every
// batch/scheduler in one process shares it, so two background batches can no
// longer write the same workspace concurrently by accident.
//
// Declared write paths keep parallelism cheap: a task that declares write_paths
// only waits for writers whose claims overlap, and disjoint claims run
// concurrently. A writer without declared paths is exclusive — it waits for
// every active claim and blocks later writers until it finishes.
//
// Concurrency semantics (mirrors SubagentConcurrencyLimiter):
//   - Acquire is context-aware: a cancelled caller fails fast with an
//     actionable error instead of occupying the queue forever.
//   - A nil *SubagentWriterArbiter is valid and means "no arbitration"; all
//     methods are nil-safe, so an unset arbiter keeps the pre-arbiter behavior
//     (writers only serialize inside their own batch).
//   - Waiting is not FIFO: every release re-checks all waiters, so a later
//     disjoint writer may be admitted first. That is intentional — no claim can
//     be held forever, because every acquire is paired with a deferred release
//     on child completion, error or cancellation.
//   - Claims are process-local in-memory state; nothing is persisted.
type SubagentWriterArbiter struct {
	mu     sync.Mutex
	nextID int
	claims []subagentWriterClaim
	notify chan struct{}
}

type subagentWriterClaim struct {
	id    int
	owner string
	paths []string // normalized, non-empty; nil = exclusive whole-workspace claim
}

// NewSubagentWriterArbiter returns an empty process-wide writer fence. Hosts
// build exactly one per process (mirroring the shared concurrency limiter) and
// hand it to every scheduler they create.
func NewSubagentWriterArbiter() *SubagentWriterArbiter {
	return &SubagentWriterArbiter{notify: make(chan struct{})}
}

// InFlight reports how many writer claims are active right now. It is a
// point-in-time read for diagnostics and admission probes.
func (a *SubagentWriterArbiter) InFlight() int {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.claims)
}

// ActiveOwners returns a snapshot of the active claim owners and their declared
// scopes, for diagnostics and actionable wait errors.
func (a *SubagentWriterArbiter) ActiveOwners() []string {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.claimSummariesLocked()
}

// Acquire waits until the caller's write scope may run and registers the claim.
// The returned release func is idempotent and must always be called (normally
// via defer); owner is a diagnostic label (the task id).
//
// A nil arbiter returns a no-op release. A context that already sits inside
// this arbiter's claim (an ancestor writer's subtree) also returns a no-op
// release, so a depth-N delegation chain stays inside its ancestor's claim
// instead of deadlocking against itself.
func (a *SubagentWriterArbiter) Acquire(ctx context.Context, owner string, paths []string) (func(), error) {
	if a == nil {
		return func() {}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	normalized := NormalizeSubagentWritePaths(paths)
	for {
		a.mu.Lock()
		if a.admitsLocked(normalized) {
			a.nextID++
			claim := subagentWriterClaim{id: a.nextID, owner: strings.TrimSpace(owner), paths: normalized}
			a.claims = append(a.claims, claim)
			a.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() { a.release(claim.id) })
			}, nil
		}
		wait := a.notify
		held := a.claimSummariesLocked()
		a.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, subagentWriterWaitError(owner, normalized, held, ctx.Err())
		}
	}
}

func (a *SubagentWriterArbiter) release(id int) {
	a.mu.Lock()
	index := -1
	for i := range a.claims {
		if a.claims[i].id == id {
			index = i
			break
		}
	}
	if index >= 0 {
		a.claims = append(a.claims[:index], a.claims[index+1:]...)
	}
	a.broadcastLocked()
	a.mu.Unlock()
}

// broadcastLocked wakes every waiter: closing the channel releases all of them
// to re-check admission under the lock, and a fresh channel parks the next
// generation. Callers must hold a.mu.
func (a *SubagentWriterArbiter) broadcastLocked() {
	close(a.notify)
	a.notify = make(chan struct{})
}

func (a *SubagentWriterArbiter) admitsLocked(paths []string) bool {
	for _, claim := range a.claims {
		if subagentWriterScopesConflict(claim.paths, paths) {
			return false
		}
	}
	return true
}

func (a *SubagentWriterArbiter) claimSummariesLocked() []string {
	if len(a.claims) == 0 {
		return nil
	}
	summaries := make([]string, 0, len(a.claims))
	for _, claim := range a.claims {
		owner := claim.owner
		if owner == "" {
			owner = "subagent"
		}
		if len(claim.paths) == 0 {
			summaries = append(summaries, owner+" (whole workspace)")
			continue
		}
		summaries = append(summaries, owner+" ("+strings.Join(claim.paths, ", ")+")")
	}
	return summaries
}

// subagentWriterScopesConflict reports whether two claims overlap. An empty
// (undeclared) scope is exclusive and conflicts with everything; declared
// scopes conflict when any path pair overlaps.
func subagentWriterScopesConflict(left, right []string) bool {
	if len(left) == 0 || len(right) == 0 {
		return true
	}
	for _, a := range left {
		for _, b := range right {
			if subagentWritePathOverlap(a, b) {
				return true
			}
		}
	}
	return false
}

// subagentWritePathOverlap treats files and directories alike: two normalized
// paths overlap when they are equal or one contains the other at a path
// boundary ("frontend/src" vs "frontend/src/app.ts" overlap; "a/bc" vs "a/b"
// do not, because "a/bc" is not inside "a/b").
func subagentWritePathOverlap(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	if left == right {
		return true
	}
	return strings.HasPrefix(left+"/", right+"/") || strings.HasPrefix(right+"/", left+"/")
}

// NormalizeSubagentWritePaths trims, cleans and dedupes declared write paths so
// claims compare consistently regardless of "./", backslashes or duplicates.
// Entries that clean to the workspace root are dropped: an empty declaration
// already means "whole workspace" for the fence, so "." must not silently turn
// a scoped writer into an exclusive one.
func NormalizeSubagentWritePaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	normalized := make([]string, 0, len(paths))
	seen := make(map[string]bool, len(paths))
	for _, raw := range paths {
		cleaned := normalizeSubagentWritePath(raw)
		if cleaned == "" || seen[cleaned] {
			continue
		}
		seen[cleaned] = true
		normalized = append(normalized, cleaned)
	}
	if len(normalized) == 0 {
		return nil
	}
	return normalized
}

func normalizeSubagentWritePath(raw string) string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return ""
	}
	cleaned = strings.ReplaceAll(cleaned, "\\", "/")
	cleaned = strings.TrimPrefix(cleaned, "./")
	cleaned = pathpkg.Clean(cleaned)
	if cleaned == "." || cleaned == "/" || cleaned == ".." {
		return ""
	}
	return cleaned
}

// subagentWriterWaitError is the actionable failure surfaced when a writer's
// fence wait is cancelled (task timeout, batch deadline, session close). The
// reason keeps the "single-writer" prefix so the denial is classified as
// single_writer in subagent.denied payloads.
func subagentWriterWaitError(owner string, paths []string, held []string, cause error) error {
	scope := "whole workspace (no write_paths declared)"
	if len(paths) > 0 {
		scope = "write_paths " + strings.Join(paths, ", ")
	}
	holders := strings.Join(held, "; ")
	if holders == "" {
		holders = "none observed"
	}
	return fmt.Errorf(
		"single-writer fence wait cancelled for subagent %q (%s): %v; active writer claims: %s; next_action=retry_later_or_split_writers — declare disjoint write_paths so independent writers can run concurrently, keep at most one undeclared writer per process, or mark non-mutating tasks read_only=true",
		strings.TrimSpace(owner), scope, cause, holders)
}

// subagentWriterClaimKey marks a context whose execution already sits inside a
// claim of the named writer arbiter (either the claim it acquired itself or its
// ancestor's). It is how a depth-N delegation chain stays inside one claim
// instead of deadlocking against a saturated fence.
type subagentWriterClaimKey struct{}

func withSubagentWriterClaim(ctx context.Context, arbiter *SubagentWriterArbiter) context.Context {
	if arbiter == nil {
		return ctx
	}
	return context.WithValue(ctx, subagentWriterClaimKey{}, arbiter)
}

func subagentWriterClaimHeld(ctx context.Context, arbiter *SubagentWriterArbiter) bool {
	if ctx == nil || arbiter == nil {
		return false
	}
	held, _ := ctx.Value(subagentWriterClaimKey{}).(*SubagentWriterArbiter)
	return held == arbiter
}

// acquireWriterSlot takes the process-wide writer fence for one writer task.
// The fence is acquired before the generic global concurrency slot so a writer
// waiting for another writer never occupies a concurrency slot.
func (s *SubagentScheduler) acquireWriterSlot(ctx context.Context, task SubagentTask) (func(), error) {
	arbiter := s.config.WriterArbiter
	if arbiter == nil || subagentWriterClaimHeld(ctx, arbiter) {
		return func() {}, nil
	}
	return arbiter.Acquire(ctx, task.ID, subagentWritePaths(task))
}

// subagentWriterSerializationWarning tells the caller why a multi-writer batch
// with undeclared writers will serialize, and what restores parallelism.
func subagentWriterSerializationWarning(writers int) string {
	return fmt.Sprintf(
		"batch has %d writer tasks and this task declares no write_paths: undeclared writers serialize on the process-wide single-writer fence; declare disjoint write_paths to run in parallel or mark non-mutating tasks read_only=true",
		writers)
}

const (
	DelegationPolicyEnabled  = "enabled"
	DelegationPolicyDisabled = "disabled"
)

func resolveDelegationPolicy(policy string) (allowed bool, nestedOptIn bool) {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case DelegationPolicyDisabled, "deny", "none":
		return false, false
	case DelegationPolicyEnabled, "allow":
		return true, true
	default:
		// A scheduler explicitly attached to the root agent is useful by
		// default. Child factories use DelegationPolicyDisabled unless the
		// root explicitly opted into nested delegation.
		return true, false
	}
}

// AllowsDelegation reports whether this scheduler can launch children.
func (s *SubagentScheduler) AllowsDelegation() bool {
	return s != nil && s.delegationAllowed
}

// NestedDelegationOptIn reports whether the parent explicitly opted into
// propagating delegation capability to descendants.
func (s *SubagentScheduler) NestedDelegationOptIn() bool {
	return s != nil && s.delegationAllowed && s.nestedDelegationOptIn
}

// subagentExpertConcurrencyLimit 返回 expert 并发闸门的槽位数，0 表示不建闸门。
// 语义（G6）：
//   - 正数：闸门生效，expert 子任务排队等待；
//   - 0：历史遗留的"不限流"写法，仍按不限处理，但配置校验会给出告警，
//     路由审计载荷里的 expert_limit 会显示 unlimited；
//   - -1：显式不限（推荐写法），与 0 的运行时行为一致。
//
// 三种取值都只在路由启用时生效；路由未启用时不存在 expert 档位概念。
func subagentExpertConcurrencyLimit(cfg *agentconfig.AICLISubagentRoutingConfig) int {
	if cfg == nil || cfg.Enabled == nil || !*cfg.Enabled || cfg.MaxExpertConcurrency <= 0 {
		return 0
	}
	return cfg.MaxExpertConcurrency
}

func (s *SubagentScheduler) acquireExpertSlot(ctx context.Context, difficulty string) (func(), error) {
	if s == nil || s.expertSem == nil || !strings.EqualFold(strings.TrimSpace(difficulty), "expert") {
		return nil, nil
	}
	select {
	case s.expertSem <- struct{}{}:
		return func() { <-s.expertSem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// RunChildren 执行一批子代理任务，并只返回结构化摘要。
func (s *SubagentScheduler) RunChildren(ctx context.Context, options SubagentRunOptions, tasks []SubagentTask) (results []SubagentResult, runErr error) {
	if s == nil {
		return nil, fmt.Errorf("subagent scheduler is nil")
	}
	if !s.delegationAllowed {
		err := runtimeerrors.Newf(
			runtimeerrors.ErrAgentNestedDelegation,
			"nested subagent delegation is disabled before child creation: set delegationPolicy=enabled on the root/coordinator or complete the work locally; retrying the same child spawn will not help",
		)
		s.emitSubagentDenied(options, "", "nested_delegation", err.Error(), map[string]interface{}{
			"delegation_policy": DelegationPolicyDisabled,
			"depth":             options.Depth,
		})
		return nil, err
	}
	// 动态扩展 depth：expert 难度任务允许额外 1 层深度
	maxDepth := s.config.MaxDepth
	for _, task := range tasks {
		if strings.EqualFold(strings.TrimSpace(task.Difficulty), "expert") ||
			strings.EqualFold(strings.TrimSpace(task.Difficulty), "hard") {
			maxDepth = s.config.MaxDepth + 1
			break
		}
	}
	if options.Depth > maxDepth {
		err := runtimeerrors.Newf(
			runtimeerrors.ErrAgentSpawnDepthLimit,
			"subagent spawn depth limit reached before child creation: requested_depth=%d effective_max_depth=%d (base=%d, expert+1 extension); next_action=complete_locally_or_use_team_run — continue the work in the current agent instead of retrying the same spawn",
			options.Depth, maxDepth, s.config.MaxDepth,
		)
		s.emitSubagentDenied(options, "", "max_depth", err.Error(), map[string]interface{}{
			"depth":      options.Depth,
			"max_depth":  maxDepth,
			"base_depth": s.config.MaxDepth,
		})
		return nil, err
	}
	if len(tasks) == 0 {
		return nil, nil
	}
	if err := s.checkFailureCircuit(options); err != nil {
		return nil, err
	}

	preparedTasks, err := s.prepareTasks(tasks)
	if err != nil {
		s.emitSubagentDenied(options, "", classifySubagentDeniedPolicy(err.Error()), err.Error(), map[string]interface{}{
			"task_count": len(tasks),
		})
		return nil, err
	}

	readers, writers, err := s.partitionTasks(preparedTasks)
	if err != nil {
		s.emitSubagentDenied(options, "", classifySubagentDeniedPolicy(err.Error()), err.Error(), map[string]interface{}{
			"task_count": len(tasks),
		})
		return nil, err
	}
	defer func() {
		s.recordBatchOutcome(options, results, runErr)
	}()

	results = make([]SubagentResult, len(tasks))
	done := make([]bool, len(tasks))
	completedByID := make(map[string]SubagentResult, len(tasks))
	remaining := len(tasks)

	if len(writers) > 1 {
		// Dispatch-time advisory: undeclared writers in a multi-writer batch
		// serialize on the process-wide fence, so the batch receipt says so up
		// front instead of letting the model discover it as a stall.
		warning := subagentWriterSerializationWarning(len(writers))
		for i := range writers {
			if len(subagentWritePaths(writers[i].task)) == 0 {
				writers[i].task.RouteWarnings = append(writers[i].task.RouteWarnings, warning)
			}
		}
	}

	for remaining > 0 {
		readyReaders, readyWriters, depErr := s.readyTasks(readers, writers, done, completedByID)
		if depErr != nil {
			s.emitSubagentDenied(options, "", "dependency", depErr.Error(), map[string]interface{}{
				"task_count": len(tasks),
			})
			return results, depErr
		}
		if len(readyReaders) == 0 && len(readyWriters) == 0 {
			err := fmt.Errorf("subagent dependency deadlock detected")
			s.emitSubagentDenied(options, "", "dependency", err.Error(), map[string]interface{}{
				"task_count": len(tasks),
			})
			return results, err
		}

		if err := s.runReaderWave(ctx, options, readyReaders, results, done, completedByID); err != nil {
			return results, err
		}
		remaining -= len(readyReaders)

		for _, item := range readyWriters {
			task := s.enrichTaskFromDependencies(item.task, completedByID)
			options.notifyTaskEvent(task.ID, "started")
			result, err := s.runTask(ctx, options, task, s.runWriterTask)
			options.notifyStableTaskResult(task, result)
			options.notifyTaskEvent(task.ID, "completed")
			results[item.index] = result
			done[item.index] = true
			completedByID[task.ID] = result
			remaining--
			if err != nil {
				return results, err
			}
		}
	}

	s.finalizeWriterPatches(options, preparedTasks, results)
	return results, nil
}

// runTask is shared by reader/writer admission paths. A task-local close is a
// result of this task, not a scheduler-wide error that drops sibling results.
func (s *SubagentScheduler) runTask(ctx context.Context, options SubagentRunOptions, task SubagentTask, run func(context.Context, SubagentRunOptions, SubagentTask) (SubagentResult, error)) (SubagentResult, error) {
	if options.TaskContext == nil {
		return run(ctx, options, task)
	}
	taskCtx, release := options.TaskContext(ctx, task.ID)
	defer release()
	var report SubagentResult
	var err error
	if taskCtx.Err() == nil {
		report, err = run(taskCtx, options, task)
	} else {
		// Admission refresh failures carry a store error as their cause. Preserve
		// that error and task identity instead of returning an empty canceled slot.
		err = context.Cause(taskCtx)
		report = subagentAdmissionFailureResult(task, options, err, "retry_later")
		ensureSubagentResultContract(&report, task)
	}
	if errors.Is(context.Cause(taskCtx), subagentTaskCanceledCause) {
		report.ID = task.ID
		report.Role = task.Role
		report.Success = false
		report.Error = context.Cause(taskCtx).Error()
		report.ErrorCode = "task_canceled"
		report.CancelSource = "task_close"
		report.Retryable = false
		contract := ensureSubagentResultContract(&report, task)
		contract.Status = agentresult.StatusCanceled
		found := false
		for index := range contract.Errors {
			if contract.Errors[index].Message == report.Error {
				contract.Errors[index].Code = report.ErrorCode
				contract.Errors[index].Retryable = false
				contract.Errors[index].NextAction = ""
				found = true
			}
		}
		if !found {
			contract.Errors = append(contract.Errors, agentresult.Error{Code: report.ErrorCode, Message: report.Error})
		}
		return report, nil
	}
	return report, err
}

func (s *SubagentScheduler) runChild(ctx context.Context, options SubagentRunOptions, task SubagentTask) (SubagentResult, error) {
	report, err := s.runChildUncontracted(ctx, options, task)
	ensureSubagentResultContract(&report, task)
	return report, err
}

// runWriterTask fences and admits one writer execution: the process-wide writer
// fence first (so a queued writer never occupies a concurrency slot), then the
// shared global limiter, then the child run. The per-batch loop already runs
// writers one at a time; this is what makes writers safe across batches.
func (s *SubagentScheduler) runWriterTask(ctx context.Context, options SubagentRunOptions, task SubagentTask) (SubagentResult, error) {
	releaseWriter, err := s.acquireWriterSlot(ctx, task)
	if err != nil {
		s.emitSubagentDenied(options, task.ID, classifySubagentDeniedPolicy(err.Error()), err.Error(), map[string]interface{}{
			"subagent_id": task.ID,
			"write_paths": subagentWritePaths(task),
		})
		return subagentAdmissionFailureResult(task, options, err, "retry_later_or_split_writers"), err
	}
	defer releaseWriter()

	childCtx := withSubagentWriterClaim(ctx, s.config.WriterArbiter)
	acquired, err := s.acquireGlobalSlot(childCtx)
	if err != nil {
		s.emitSubagentDenied(options, task.ID, "concurrency", err.Error(), map[string]interface{}{
			"subagent_id": task.ID,
		})
		return subagentAdmissionFailureResult(task, options, err, "retry_later"), err
	}
	defer s.releaseGlobalSlot(acquired)
	if acquired {
		childCtx = withSubagentGlobalSlot(childCtx, s.config.GlobalLimiter)
	}
	return s.runChild(childCtx, options, task)
}

// subagentAdmissionFailureResult is the parent-visible receipt for a writer
// that never started because the fence or the shared concurrency limiter
// rejected admission: the same shape as the other pre-child failures, marked
// retryable so the parent retries later instead of treating it as a task bug.
func subagentAdmissionFailureResult(task SubagentTask, options SubagentRunOptions, err error, retryAdvice string) SubagentResult {
	return SubagentResult{
		ID:                    task.ID,
		Role:                  task.Role,
		ParentSessionID:       options.ParentSessionID,
		ParentToolCallID:      options.ParentToolCallID,
		ReadOnly:              task.ReadOnly,
		ReadOnlySource:        subagentReadOnlySource(task),
		ReadOnlyFilteredTools: subagentReadOnlyFilteredTools(task),
		ShellDisabled:         task.ShellDisabled,
		ShellFilteredTools:    subagentShellFilteredTools(task),
		BudgetTokens:          task.BudgetTokens,
		Success:               false,
		Error:                 err.Error(),
		Summary:               err.Error(),
		Retryable:             true,
		RetryAdvice:           retryAdvice,
	}
}

func (s *SubagentScheduler) runChildUncontracted(ctx context.Context, options SubagentRunOptions, task SubagentTask) (report SubagentResult, err error) {
	// G7：每个返回点共享同一条路由回执——先按请求侧提示兜底，解析出
	// RouteDecision 后换成权威值。defer 保证校验/构建/闸门等早退路径也带上
	// 回执，父代理不必回查事件库才知道孩子被路由到哪。
	route := subagentRouteReceiptFromTask(task)
	defer func() { report.Route = route }()
	if s.parent == nil {
		return SubagentResult{}, fmt.Errorf("parent agent is nil")
	}
	if task.Goal == "" {
		s.emitSubagentDenied(options, task.ID, "validation", "subagent goal is required", map[string]interface{}{
			"subagent_id": task.ID,
		})
		return SubagentResult{
			ID:                    task.ID,
			Role:                  task.Role,
			ParentSessionID:       options.ParentSessionID,
			ParentToolCallID:      options.ParentToolCallID,
			ReadOnly:              task.ReadOnly,
			ReadOnlySource:        subagentReadOnlySource(task),
			ReadOnlyFilteredTools: subagentReadOnlyFilteredTools(task),
			ShellDisabled:         task.ShellDisabled,
			ShellFilteredTools:    subagentShellFilteredTools(task),
			BudgetTokens:          task.BudgetTokens,
			Success:               false,
			Error:                 "subagent goal is required",
		}, nil
	}

	factory := ChildAgentFactory{}
	spec, err := factory.Build(ctx, ChildBuildRequest{
		Parent:  s.parent,
		Task:    task,
		Options: options,
		Config:  s.config,
	})
	if err != nil {
		s.emitSubagentDenied(options, task.ID, "routing", err.Error(), map[string]interface{}{
			"subagent_id": task.ID,
		})
		return SubagentResult{
			ID:                    task.ID,
			Role:                  task.Role,
			ParentSessionID:       options.ParentSessionID,
			ParentToolCallID:      options.ParentToolCallID,
			ReadOnly:              task.ReadOnly,
			ReadOnlySource:        subagentReadOnlySource(task),
			ReadOnlyFilteredTools: subagentReadOnlyFilteredTools(task),
			ShellDisabled:         task.ShellDisabled,
			ShellFilteredTools:    subagentShellFilteredTools(task),
			BudgetTokens:          task.BudgetTokens,
			Success:               false,
			Error:                 err.Error(),
			Summary:               err.Error(),
		}, nil
	}
	route = subagentRouteReceiptFromDecision(spec.Decision)
	releaseExpertSlot, err := s.acquireExpertSlot(ctx, spec.Decision.Difficulty)
	if err != nil {
		s.emitSubagentDenied(options, task.ID, "expert_concurrency", err.Error(), map[string]interface{}{
			"subagent_id": task.ID,
			"difficulty":  spec.Decision.Difficulty,
		})
		return SubagentResult{
			ID:                    task.ID,
			Role:                  task.Role,
			ParentSessionID:       options.ParentSessionID,
			ParentToolCallID:      options.ParentToolCallID,
			ReadOnly:              task.ReadOnly,
			ReadOnlySource:        subagentReadOnlySource(task),
			ReadOnlyFilteredTools: subagentReadOnlyFilteredTools(task),
			ShellDisabled:         task.ShellDisabled,
			ShellFilteredTools:    subagentShellFilteredTools(task),
			BudgetTokens:          task.BudgetTokens,
			Success:               false,
			Error:                 err.Error(),
			Summary:               err.Error(),
		}, nil
	}
	if releaseExpertSlot != nil {
		defer releaseExpertSlot()
	}
	childCtx := ctx
	var cancel context.CancelFunc
	// Only an explicit internal task budget bounds the child run. Route-profile
	// Timeout is an operator/provider hint, not a child-session lifetime: a
	// 30m profile default used to kill long audits mid-flight even though the
	// caller never asked for a wall clock. The parent owns the child lifetime.
	taskTimeout := time.Duration(task.TimeoutSec) * time.Second
	if taskTimeout > 0 {
		// 用独立 cause 标记任务自己的 deadline。这样父 batch deadline 先到时，
		// child context 虽然同样会返回 DeadlineExceeded，收尾仍能区分
		// task_timeout 与 batch_deadline。
		childCtx, cancel = context.WithTimeoutCause(ctx, taskTimeout, subagentTaskDeadlineCause)
		defer cancel()
	}
	task = spec.Task
	childConfig := spec.Config
	childAgent := spec.Agent
	// The scheduler closes a prepared agent unless a host session executor
	// claims it. Keeping this guard active across retry attempts avoids leaking
	// the agent when materialization/build fails before an actor takes over,
	// while still leaving a claimed actor-owned agent open for retries and
	// follow-up turns.
	agentClaimed := false
	claimAgent := func() {
		agentClaimed = true
	}
	defer func() {
		if !agentClaimed {
			_ = childAgent.Close()
		}
	}()
	childSessionID := spec.SessionID
	// A task owns one stable logical child turn/episode derived from the durable
	// task id, so restarts and mailbox reports keep the same identity without
	// any new session-actor state.
	childTurnID := childTaskTurnID(task.ID)
	delegation := llm.DelegatedSession(childSessionID, childTurnID, options.ParentSessionID, options.ParentTurnID, options.ParentIdentity)
	childEpisodeID := childTaskEpisodeID(task.ID)
	if childTurnID != "" {
		childCtx = WithTurnID(childCtx, childTurnID)
	}
	if childEpisodeID != "" {
		childCtx = WithEpisodeID(childCtx, childEpisodeID)
	}
	// The child inherits the parent context (and therefore the parent turn's
	// frozen tool surface). Replace it with a child-local snapshot so an
	// explicit tools_whitelist or a read-only/shell-disabled policy is reflected
	// in the tools the child model actually receives. Without this, the child
	// can be shown tools it cannot execute and then fail on the first denied
	// call (for example "tool not allowed for this agent: grep").
	childCtx = WithFreshTurnToolSurfaceSnapshot(childCtx)
	// 任务级开始时刻：subagent.completed 载荷过去不带耗时，分析库
	// usage_subagents.duration_ms 因此恒为 0（批次事件自己记的 elapsed_ms
	// 又完全对不上）。这里取 child 真正开跑的这一刻。
	startedAt := time.Now()
	// Runtime binding (P1-1 / H7): the child session id is known here, before
	// the child loop runs. Publish it now so a durable coordinator can write
	// child_session_id back while the task is still running instead of only at
	// terminal settle.
	options.notifyTaskBound(task.ID, childSessionID)
	if hookMgr := s.parent.GetHookManager(); hookMgr != nil {
		payload := mergeRouteAuditPayload(map[string]interface{}{
			"subagent_id":         task.ID,
			"agent_id":            task.ID,
			"agent_type":          task.Role,
			"hook_event_name":     "SubagentStart",
			"role":                task.Role,
			"goal":                task.Goal,
			"depth":               options.Depth,
			"read_only":           task.ReadOnly,
			"budget_tokens":       task.BudgetTokens,
			"parent_session_id":   options.ParentSessionID,
			"parent_tool_call_id": options.ParentToolCallID,
			"child_session_id":    childSessionID,
			"child_agent_name":    childConfig.Name,
			"trace_id":            options.TraceID,
		}, spec.Decision)
		hookMgr.DispatchAsync(context.Background(), runtimehooks.EventSubagentStart, payload)
	}
	s.parent.emitRuntimeEvent("subagent.started", childSessionID, "", mergeRouteAuditPayload(map[string]interface{}{
		"subagent_id":         task.ID,
		"role":                task.Role,
		"goal":                task.Goal,
		"depth":               options.Depth,
		"read_only":           task.ReadOnly,
		"budget_tokens":       task.BudgetTokens,
		"parent_session_id":   options.ParentSessionID,
		"parent_tool_call_id": options.ParentToolCallID,
		"child_agent_name":    childConfig.Name,
		"trace_id":            options.TraceID,
	}, spec.Decision))

	var loop *ReActLoop
	if s.childSessionExecutor == nil {
		loop = NewReActLoop(childAgent, spec.Runtime, spec.LoopConfig)
	}

	// §6.2：只读任务的瞬时失败做有界重试（写任务永不自动重试）。
	// 熔断语义保持：一次自动重试链条只以最终结果计入批次连续失败数
	//（recordBatchOutcome 看到的仍是每任务一条结果），中间尝试因此不会
	// 额外推高 consecutiveFailures。
	maxAttempts := s.maxAttemptsPerTask()
	attempt := 0
	retryReason := ""
	var (
		result         *Result
		runErr         error
		disposition    SubagentFailureDisposition
		usageByAttempt []*types.TokenUsage
		// lastAttemptStartedAt 是最后一次 attempt 的起跑时刻（§6.1-1）。
		lastAttemptStartedAt time.Time
	)
	// lastResult 跟踪最后一次非空 result（即便最终 runErr!=nil），供失败
	// 分支取回部分产出（§6.2）。
	lastResult := result
	// lastRetrySkipped 记录最后一次"本可重试却跳过"的原因（§6.1）：最终
	// 报告据此把 Retryable=true 与"实际没有 attempt 2"这对矛盾讲清楚。
	lastRetrySkipped := ""
	// cancelSource 是最终取消来源分层（§6.1）：route timeout / parent cancel / 其他。
	cancelSource := ""
	for attempt = 1; attempt <= maxAttempts; attempt++ {
		// 开工路由审计（G1）：每次 attempt 一行、归属父会话、带 attempt 序号。
		// 发射点在 loop.run 之前，保证「跑没跑到终态」都有账。
		s.emitSubagentRouteResolved(options, task, spec, childSessionID, childConfig.Name, attempt, maxAttempts)
		attemptStartedAt := time.Now()
		lastAttemptStartedAt = attemptStartedAt
		// §6.1-4（行动文档 P0）：attempt 成对生命周期的 started 侧（归属父会话）。
		s.emitSubagentAttemptStarted(options, task, childSessionID, childConfig.Name, spec, attempt, maxAttempts,
			captureSubagentAttemptTiming(attemptStartedAt, ctx, childCtx,
				subagentRetryBackoff(attempt, defaultSubagentRetryBaseDelay, defaultSubagentRetryMaxDelay)))
		forkAudit := forkAuditSpecForTask(task, spec.ForkHistory, attempt)
		runOptions := loopRunOptions{
			Delegation: delegation,
			TraceID:    options.TraceID,
			SessionID:  childSessionID,
			// 父链归属（schema v9）：随 llm.request.* 载荷落库，父会话统计
			// 据此把子代理请求归集到 root；root 由采集侧按父链回溯兜底。
			ParentSessionID: options.ParentSessionID,
			SubagentID:      task.ID,
			IncludePrompt:   true,
			Depth:           options.Depth,
			BudgetTokens:    task.BudgetTokens,
			ToolWhitelist:   task.ToolsWhitelist,
			// Fork 快照（P2-1'）：一次性注入父级已完成轮次；fresh 任务为 nil。
			// scheduler 路径不挂 PersistHistory，快照不落子会话持久层。
			History: spec.ForkHistory,
			// 父会话 prompt-cache key（§6.4）：随子请求载荷落库，供父子 key 对账。
			ParentPromptCacheKey: options.ParentPromptCacheKey,
			// §8.2：调度 attempt 序号随子请求落库，request↔attempt 可对账。
			TaskAttempt: attempt,
			// 结构化回执契约（P1-2'）：report_schema 请求时 loop 注入
			// submit_report 工具，接受的回执 JSON 成为结果 Output，下方
			// 的 decode 路径据此回填 HandoffOut。
			ReportSchema: task.ReportSchema,
			// Fork 前缀审计（P2-1' G3）：仅 fork 子级首次尝试启用（重试会
			// 重新注入同一快照，重复审计无增量价值）。
			ForkAudit: forkAudit,
		}
		if s.childSessionExecutor != nil {
			result, runErr = s.childSessionExecutor.RunChildSession(childCtx, SubagentChildSessionRequest{
				ParentSessionID: options.ParentSessionID,
				ChildSessionID:  childSessionID,
				Task:            task,
				RunOptions:      options,
				Agent:           childAgent,
				LoopConfig:      spec.LoopConfig,
				Prompt:          task.Goal,
				Attempt:         attempt,
				ForkHistory:     spec.ForkHistory,
				SessionRunOptions: &SessionRunOptions{
					Delegation:           delegation,
					TraceID:              options.TraceID,
					ParentSessionID:      options.ParentSessionID,
					SubagentID:           task.ID,
					Depth:                options.Depth,
					BudgetTokens:         task.BudgetTokens,
					ToolWhitelist:        task.ToolsWhitelist,
					ReportSchema:         task.ReportSchema,
					ForkAudit:            forkAudit,
					ParentPromptCacheKey: options.ParentPromptCacheKey,
					TaskAttempt:          attempt,
				},
				claimAgent: claimAgent,
			})
		} else {
			result, runErr = loop.run(childCtx, task.Goal, runOptions)
		}
		if result != nil {
			lastResult = result
			if result.Usage != nil {
				usageByAttempt = append(usageByAttempt, result.Usage.Clone())
			} else {
				usageByAttempt = append(usageByAttempt, nil)
			}
		} else {
			usageByAttempt = append(usageByAttempt, nil)
		}
		if runErr == nil {
			break
		}
		disposition = ClassifySubagentFailure(runErr)
		// §6.1（行动文档 P0）：把"为什么没有第二次 attempt"记下来。只读 +
		// 瞬时类别 + 还有预算时 shouldAutoRetry 才会返回 true；其余情况都算
		// 主动跳过，不能只保留 Retryable=true 让父代理以为会重派。
		retrySkipped := ""
		if !shouldAutoRetrySubagentTask(task, disposition, attempt, maxAttempts, childCtx.Err()) {
			retrySkipped = retrySkipReason(task, disposition, attempt, maxAttempts, childCtx.Err())
		}
		if retrySkipped != "" {
			lastRetrySkipped = retrySkipped
		}
		if !shouldAutoRetrySubagentTask(task, disposition, attempt, maxAttempts, childCtx.Err()) {
			break
		}
		retryReason = disposition.Category
		backoff := subagentRetryBackoff(attempt, defaultSubagentRetryBaseDelay, defaultSubagentRetryMaxDelay)
		if !subagentRetryBudgetAvailable(childCtx, backoff) {
			lastRetrySkipped = "retry_skipped_deadline_budget"
			break
		}
		// 中间尝试也留完成事件（attempt 可见），标记 intermediate_attempt：
		// 分析侧按 conflict_count 统计而不把中间失败当最终结果。
		s.emitSubagentAttemptEvent(childSessionID, options, task, childConfig.Name, spec, attempt, maxAttempts, disposition, runErr, result,
			captureSubagentAttemptTiming(attemptStartedAt, ctx, childCtx, backoff))
		if !sleepWithContext(childCtx, backoff) {
			if childCtx.Err() != nil {
				lastRetrySkipped = retrySkipReason(task, disposition, attempt, maxAttempts, childCtx.Err())
				if lastRetrySkipped == "" {
					lastRetrySkipped = "retry_interrupted"
				}
			} else {
				lastRetrySkipped = "retry_interrupted"
			}
			break
		}
	}
	if attempt > maxAttempts {
		attempt = maxAttempts
	}
	// §6.1-1（行动文档 P0）：把最后一次 attempt 的时序与重试预算固化成终态
	// 观测（成功/失败分支共用）。backoff 按同一公式从 attempt 序号推导，与
	// subagentRetryBudgetAvailable 的放行口径一致；无 deadline 时字段保持
	// 不可观测（nil/0），不伪造成"零预算"。
	lastTiming := captureSubagentAttemptTiming(lastAttemptStartedAt, ctx, childCtx,
		subagentRetryBackoff(attempt, defaultSubagentRetryBaseDelay, defaultSubagentRetryMaxDelay))
	if runErr != nil {
		retryAdvice := SubagentRetryAdvice(disposition.Category, task.ReadOnly)
		// §6.1（行动文档 P0）：取消来源分层。childCtx 由 route timeout 取消时，
		// 即使 runErr 文本没写 deadline，也记 task_timeout，避免 batch timeout
		// 把 task 的真实取消源吞掉；父会话取消记 parent_cancel；其余空白。
		cancelSource = subagentCancelSource(ctx, childCtx, runErr)
		attemptUsage := aggregateSubagentAttemptUsage(usageByAttempt)
		// 写任务只给建议，不自动重派（§6.2）。
		report := SubagentResult{
			ID:                    task.ID,
			Role:                  task.Role,
			SessionID:             childSessionID,
			ParentSessionID:       options.ParentSessionID,
			ParentToolCallID:      options.ParentToolCallID,
			ReadOnly:              task.ReadOnly,
			ReadOnlySource:        subagentReadOnlySource(task),
			ReadOnlyFilteredTools: subagentReadOnlyFilteredTools(task),
			ShellDisabled:         task.ShellDisabled,
			ShellFilteredTools:    subagentShellFilteredTools(task),
			BudgetTokens:          task.BudgetTokens,
			Success:               false,
			Error:                 runErr.Error(),
			Summary:               runErr.Error(),
			FailureCategory:       disposition.Category,
			ErrorCode:             disposition.ErrorCode,
			Retryable:             disposition.Retryable,
			Attempt:               attempt,
			MaxAttempts:           maxAttempts,
			RetryReason:           retryReason,
			RetryAdvice:           retryAdvice,
			// §6.1（行动文档 P0）：取消来源与重试跳过原因，使"Retryable=true 但
			// 实际没有 attempt 2"这一组合不再误导父代理/运维。
			CancelSource: cancelSource,
			RetrySkipped: lastRetrySkipped,
			RemainingMS:  subagentRemainingMS(childCtx),
			// §6.1-1（P0）：attempt 时序 + 重试预算观测。
			AttemptStartedAt: lastTiming.StartedAt,
			AttemptDeadline:  lastTiming.Deadline,
			BatchDeadline:    lastTiming.BatchDeadline,
			RetryBudgetMS:    lastTiming.RetryBudgetMS,
		}
		// §6.2（P0）：失败 attempt 仍可能产出部分结构化结果。即使 runErr!=nil，
		// loop.run 往往已经回填了 Usage 与 Observations（provider 拿到响应后在
		// 收尾/工具阶段才失败）。这里从最后一次非空 result 取回，避免把"有消耗、
		// 有部分产出"的失败聚合成 cost=0、output=0，并让父代理继续消费中间证据。
		// 注意：report.Error 已在字面量里设为 runErr.Error()（终态失败原因），
		// 这里不再用 lastResult.Error 覆盖，避免把 deadline 等真实取消源掩掉。
		if lastResult != nil {
			report.Usage = attemptUsage
			report.UsageByAttempt = usageByAttempt
			applySubagentResultOutput(&report, &task, lastResult)
		}
		// §6.1-4（行动文档 P0）：attempt 成对生命周期的 finished 侧（终态 attempt）。
		s.emitSubagentAttemptFinished(options, task, childSessionID, childConfig.Name, spec, attempt, maxAttempts, lastTiming, subagentAttemptOutcome{
			Success:              false,
			Status:               "failed",
			CompletionReason:     subagentCompletionReason(false, disposition),
			FailureCategory:      disposition.Category,
			ErrorCode:            disposition.ErrorCode,
			ErrorText:            runErr.Error(),
			Retryable:            disposition.Retryable,
			RetryReason:          retryReason,
			RetryAdvice:          retryAdvice,
			RetrySkipped:         report.RetrySkipped,
			CancelSource:         report.CancelSource,
			Usage:                report.Usage,
			PartialOutput:        report.PartialOutput,
			PartialFindingsCount: report.PartialFindingsCount,
			PartialPatchCount:    report.PartialPatchCount,
			RemainingMS:          report.RemainingMS,
		})
		s.parent.emitRuntimeEvent("subagent.completed", childSessionID, "", mergeRouteAuditPayload(map[string]interface{}{
			"subagent_id":         task.ID,
			"role":                task.Role,
			"read_only":           task.ReadOnly,
			"success":             false,
			"status":              "failed",
			"completion_reason":   subagentCompletionReason(false, disposition),
			"failure_category":    disposition.Category,
			"error_code":          disposition.ErrorCode,
			"retryable":           disposition.Retryable,
			"attempt":             attempt,
			"max_attempts":        maxAttempts,
			"retry_reason":        retryReason,
			"retry_advice":        retryAdvice,
			"source":              "scheduler",
			"batch_id":            options.BatchID,
			"error":               runErr.Error(),
			"budget_tokens":       task.BudgetTokens,
			"duration_ms":         elapsedMS(startedAt),
			"parent_session_id":   options.ParentSessionID,
			"parent_tool_call_id": options.ParentToolCallID,
			"child_agent_name":    childConfig.Name,
			"trace_id":            options.TraceID,
			// §6.2（P0）：失败仍可携带部分产出，与分析侧口径对齐。
			"partial_output":          report.PartialOutput,
			"partial_findings_count":  report.PartialFindingsCount,
			"partial_patch_count":     report.PartialPatchCount,
			"usage_total_tokens":      usageTotal(report.Usage),
			"usage_prompt_tokens":     usagePrompt(report.Usage),
			"usage_completion_tokens": usageCompletion(report.Usage),
			"usage_cache_read_tokens": usageCacheRead(report.Usage),
			"cancel_source":           report.CancelSource,
			"retry_skipped":           report.RetrySkipped,
			"remaining_ms":            report.RemainingMS,
			"usage_by_attempt":        usageByAttemptPayload(report.UsageByAttempt),
			"attempt_started_at":      rfc3339OrEmptyTime(report.AttemptStartedAt),
			"attempt_deadline":        rfc3339OrEmptyTime(report.AttemptDeadline),
			"batch_deadline":          rfc3339OrEmptyTime(report.BatchDeadline),
			"retry_budget_ms":         report.RetryBudgetMS,
		}, spec.Decision))
		if hookMgr := s.parent.GetHookManager(); hookMgr != nil {
			payload := mergeRouteAuditPayload(map[string]interface{}{
				"agent_id":                task.ID,
				"agent_type":              task.Role,
				"hook_event_name":         "SubagentStop",
				"subagent_id":             task.ID,
				"role":                    task.Role,
				"read_only":               task.ReadOnly,
				"success":                 false,
				"status":                  "failed",
				"completion_reason":       subagentCompletionReason(false, disposition),
				"failure_category":        disposition.Category,
				"error_code":              disposition.ErrorCode,
				"attempt":                 attempt,
				"max_attempts":            maxAttempts,
				"retry_reason":            retryReason,
				"retry_advice":            retryAdvice,
				"error":                   runErr.Error(),
				"budget_tokens":           task.BudgetTokens,
				"parent_session_id":       options.ParentSessionID,
				"parent_tool_call_id":     options.ParentToolCallID,
				"child_session_id":        childSessionID,
				"child_agent_name":        childConfig.Name,
				"trace_id":                options.TraceID,
				"partial_output":          report.PartialOutput,
				"partial_findings_count":  report.PartialFindingsCount,
				"partial_patch_count":     report.PartialPatchCount,
				"usage_total_tokens":      usageTotal(report.Usage),
				"usage_prompt_tokens":     usagePrompt(report.Usage),
				"usage_completion_tokens": usageCompletion(report.Usage),
				"usage_cache_read_tokens": usageCacheRead(report.Usage),
				"cancel_source":           report.CancelSource,
				"retry_skipped":           report.RetrySkipped,
				"remaining_ms":            report.RemainingMS,
				"usage_by_attempt":        usageByAttemptPayload(report.UsageByAttempt),
				"attempt_started_at":      rfc3339OrEmptyTime(report.AttemptStartedAt),
				"attempt_deadline":        rfc3339OrEmptyTime(report.AttemptDeadline),
				"batch_deadline":          rfc3339OrEmptyTime(report.BatchDeadline),
				"retry_budget_ms":         report.RetryBudgetMS,
			}, spec.Decision)
			hookMgr.DispatchAsync(context.Background(), runtimehooks.EventSubagentStop, payload)
		}
		return report, nil
	}

	report = SubagentResult{
		ID:                    task.ID,
		Role:                  task.Role,
		SessionID:             childSessionID,
		ParentSessionID:       options.ParentSessionID,
		ParentToolCallID:      options.ParentToolCallID,
		ReadOnly:              task.ReadOnly,
		ReadOnlySource:        subagentReadOnlySource(task),
		ReadOnlyFilteredTools: subagentReadOnlyFilteredTools(task),
		ShellDisabled:         task.ShellDisabled,
		ShellFilteredTools:    subagentShellFilteredTools(task),
		BudgetTokens:          task.BudgetTokens,
		Success:               result.Success,
		Summary:               result.Output,
		Usage:                 aggregateSubagentAttemptUsage(usageByAttempt),
		UsageByAttempt:        usageByAttempt,
		Contract:              result.Contract.Clone(),
		Attempt:               attempt,
		MaxAttempts:           maxAttempts,
		RetryReason:           retryReason,
		RemainingMS:           subagentRemainingMS(childCtx),
		// §6.1-1（P0）：attempt 时序 + 重试预算观测（成功分支同样保留）。
		AttemptStartedAt: lastTiming.StartedAt,
		AttemptDeadline:  lastTiming.Deadline,
		BatchDeadline:    lastTiming.BatchDeadline,
		RetryBudgetMS:    lastTiming.RetryBudgetMS,
	}
	applySubagentResultOutput(&report, &task, result)
	if result.Error != "" {
		report.Error = result.Error
	}
	applySubagentStructuredOutput(&report, &task, result.Output)
	report.TurnID = firstNonEmptyString(result.TurnID, childTurnID)
	report.EpisodeID = firstNonEmptyString(result.EpisodeID, childEpisodeID)
	// §6.3（部分实施）：预算/上下文耗尽时保留已收集的 Findings/Patches
	//（上面已按只读/写任务分别收集），并把 completion_reason 标注为
	// budget_exceeded / context_overflow，供分析侧把"有部分产出"的失败单列；
	// 不做自动拆分/重派（避免无界递归），只给父代理 split_task 建议。
	completionReason := "completed"
	if result.LimitReached {
		completionReason = "budget_exceeded"
	}
	normalizeTaskReport(&report)
	if !report.Success {
		disposition := ClassifySubagentFailure(errors.New(firstNonEmptyString(report.Error, "subagent run finished unsuccessfully")))
		if disposition.Category == llm.FailureCategoryUnknown && result.LimitReached {
			disposition = SubagentFailureDisposition{Category: llm.FailureCategoryBudgetExceeded, Retryable: false}
		}
		report.FailureCategory = disposition.Category
		report.ErrorCode = disposition.ErrorCode
		report.Retryable = disposition.Retryable
		report.RetryAdvice = SubagentRetryAdvice(disposition.Category, task.ReadOnly)
		completionReason = subagentCompletionReason(false, disposition)
	}
	// §6.1-4（行动文档 P0）：attempt 成对生命周期的 finished 侧（成功/预算耗尽终态）。
	s.emitSubagentAttemptFinished(options, task, childSessionID, childConfig.Name, spec, attempt, maxAttempts, lastTiming, subagentAttemptOutcome{
		Success:              report.Success,
		Status:               statusAliasForCompletionReason(completionReason, report.Success),
		CompletionReason:     completionReason,
		FailureCategory:      report.FailureCategory,
		ErrorCode:            report.ErrorCode,
		ErrorText:            report.Error,
		Retryable:            report.Retryable,
		RetryReason:          retryReason,
		RetryAdvice:          report.RetryAdvice,
		Usage:                report.Usage,
		PartialOutput:        report.PartialOutput,
		PartialFindingsCount: report.PartialFindingsCount,
		PartialPatchCount:    report.PartialPatchCount,
		RemainingMS:          report.RemainingMS,
	})
	s.parent.emitRuntimeEvent("subagent.completed", childSessionID, "", mergeRouteAuditPayload(map[string]interface{}{
		"subagent_id":             task.ID,
		"role":                    task.Role,
		"read_only":               task.ReadOnly,
		"success":                 report.Success,
		"status":                  statusAliasForCompletionReason(completionReason, report.Success),
		"completion_reason":       completionReason,
		"failure_category":        report.FailureCategory,
		"error_code":              report.ErrorCode,
		"retryable":               report.Retryable,
		"retry_advice":            report.RetryAdvice,
		"attempt":                 attempt,
		"max_attempts":            maxAttempts,
		"retry_reason":            retryReason,
		"source":                  "scheduler",
		"batch_id":                options.BatchID,
		"error":                   report.Error,
		"budget_tokens":           task.BudgetTokens,
		"duration_ms":             elapsedMS(startedAt),
		"parent_session_id":       options.ParentSessionID,
		"parent_tool_call_id":     options.ParentToolCallID,
		"child_agent_name":        childConfig.Name,
		"usage_total_tokens":      usageTotal(report.Usage),
		"usage_prompt_tokens":     usagePrompt(report.Usage),
		"usage_completion_tokens": usageCompletion(report.Usage),
		"usage_cache_read_tokens": usageCacheRead(report.Usage),
		"usage_by_attempt":        usageByAttemptPayload(report.UsageByAttempt),
		"remaining_ms":            report.RemainingMS,
		"attempt_started_at":      rfc3339OrEmptyTime(report.AttemptStartedAt),
		"attempt_deadline":        rfc3339OrEmptyTime(report.AttemptDeadline),
		"batch_deadline":          rfc3339OrEmptyTime(report.BatchDeadline),
		"retry_budget_ms":         report.RetryBudgetMS,
		"trace_id":                options.TraceID,
	}, spec.Decision))
	if hookMgr := s.parent.GetHookManager(); hookMgr != nil {
		payload := mergeRouteAuditPayload(map[string]interface{}{
			"agent_id":                task.ID,
			"agent_type":              task.Role,
			"hook_event_name":         "SubagentStop",
			"subagent_id":             task.ID,
			"role":                    task.Role,
			"read_only":               task.ReadOnly,
			"success":                 report.Success,
			"status":                  statusAliasForCompletionReason(completionReason, report.Success),
			"completion_reason":       completionReason,
			"failure_category":        report.FailureCategory,
			"error_code":              report.ErrorCode,
			"attempt":                 attempt,
			"max_attempts":            maxAttempts,
			"retry_reason":            retryReason,
			"retry_advice":            report.RetryAdvice,
			"error":                   report.Error,
			"budget_tokens":           task.BudgetTokens,
			"parent_session_id":       options.ParentSessionID,
			"parent_tool_call_id":     options.ParentToolCallID,
			"child_session_id":        childSessionID,
			"child_agent_name":        childConfig.Name,
			"usage_total_tokens":      usageTotal(report.Usage),
			"usage_prompt_tokens":     usagePrompt(report.Usage),
			"usage_completion_tokens": usageCompletion(report.Usage),
			"usage_cache_read_tokens": usageCacheRead(report.Usage),
			"usage_by_attempt":        usageByAttemptPayload(report.UsageByAttempt),
			"remaining_ms":            report.RemainingMS,
			"attempt_started_at":      rfc3339OrEmptyTime(report.AttemptStartedAt),
			"attempt_deadline":        rfc3339OrEmptyTime(report.AttemptDeadline),
			"batch_deadline":          rfc3339OrEmptyTime(report.BatchDeadline),
			"retry_budget_ms":         report.RetryBudgetMS,
			"trace_id":                options.TraceID,
		}, spec.Decision)
		hookMgr.DispatchAsync(context.Background(), runtimehooks.EventSubagentStop, payload)
	}
	return report, nil
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// applySubagentResultOutput copies every useful part of a child Result into
// the parent-facing receipt. It is deliberately shared by the runErr and
// result.Success=false paths: loop.run can return a non-success Result with a
// nil error for budget, exploration, or tool-limit exits.
func applySubagentResultOutput(report *SubagentResult, task *SubagentTask, result *Result) {
	if report == nil || task == nil || result == nil {
		return
	}
	if output := strings.TrimSpace(result.Output); output != "" {
		report.Summary = result.Output
	}
	report.Contract = result.Contract.Clone()
	if task.ReadOnly {
		report.Findings = collectFindings(result.Observations)
	} else {
		report.Patches = collectPatches(result.Observations)
	}
	if !report.Success {
		report.PartialFindingsCount = len(report.Findings)
		report.PartialPatchCount = len(report.Patches)
		report.PartialOutput = hasSubagentPartialOutput(result)
	}
	applySubagentStructuredOutput(report, task, result.Output)
}

func hasSubagentPartialOutput(result *Result) bool {
	if result == nil {
		return false
	}
	if strings.TrimSpace(result.Output) != "" || len(result.Observations) > 0 {
		return true
	}
	if result.Usage != nil && !result.Usage.IsZero() {
		return true
	}
	if contract := result.Contract; contract != nil {
		return strings.TrimSpace(contract.Summary) != "" ||
			len(contract.Findings) > 0 ||
			len(contract.Changes) > 0 ||
			len(contract.Artifacts) > 0 ||
			len(contract.Evidence) > 0
	}
	return false
}

// applySubagentStructuredOutput preserves report_schema and handoff output on
// both successful and failed child runs. A provider/tool error after submit_report
// must not erase an already accepted structured handoff.
func applySubagentStructuredOutput(report *SubagentResult, task *SubagentTask, output string) {
	if report == nil || task == nil || (task.ReportSchema == nil && task.HandoffIn == nil) {
		return
	}
	candidate := decodeHandoffCandidate(output)
	if task.ReportSchema != nil {
		if candidate.raw == nil {
			task.RouteWarnings = append(task.RouteWarnings,
				"report_contract_missing: the child finished without submitting a structured report via submit_report; its text output is preserved")
			report.Route = subagentRouteReceiptFromTask(*task)
		} else {
			report.StructuredReport = cloneInterfaceMap(candidate.raw)
		}
	}
	if task.HandoffIn != nil && candidate.raw != nil {
		handoff, err := DecodeHandoff(candidate.raw, candidate.status, 0)
		if err != nil {
			warning := "handoff_invalid:" + err.Error()
			task.RouteWarnings = append(task.RouteWarnings, warning)
			report.Route = subagentRouteReceiptFromTask(*task)
		} else {
			report.HandoffOut = &handoff
		}
	}
}

func collectFindings(observations []types.Observation) []string {
	findings := make([]string, 0, len(observations))
	for _, observation := range observations {
		if output, ok := observation.Output.(string); ok && output != "" {
			findings = append(findings, output)
		} else if observation.Error != "" {
			findings = append(findings, observation.Error)
		}
		if len(findings) >= 4 {
			break
		}
	}
	return findings
}

func collectPatches(observations []types.Observation) []FilePatch {
	patches := make([]FilePatch, 0, len(observations))
	for _, observation := range observations {
		if !observation.Success || !isWriteLikeToolName(observation.Tool) {
			continue
		}

		toolMetadata := metricMapValue(observation, "tool_metadata")
		path := firstNonEmptyString(
			stringMapValue(toolMetadata, "file_path"),
			stringMapValue(toolMetadata, "path"),
			pathFromToolInput(observation.Input),
		)
		summary := patchSummary(observation.Tool, toolMetadata, observation.Output)
		diff := firstNonEmptyString(
			stringMapValue(toolMetadata, "diff"),
			stringMapValue(toolMetadata, "patch"),
		)
		if diff == "" {
			if outputText, ok := observation.Output.(string); ok {
				diff = extractUnifiedDiff(outputText)
			}
		}
		if path == "" && diff != "" {
			path = pathFromDiff(diff)
		}
		if summary == "" && diff != "" {
			summary = "captured unified diff from tool output"
		}
		if path == "" && summary == "" && diff == "" {
			continue
		}
		artifactRefs := metricStringSliceValue(observation, "artifact_refs")

		patches = append(patches, FilePatch{
			Path:               path,
			Diff:               diff,
			Summary:            summary,
			ApplyStatus:        derivePatchApplyStatus(observation.Tool, toolMetadata, observation.Output),
			ArtifactRefs:       artifactRefs,
			VerificationStatus: "unverified",
		})
	}
	return patches
}

func (s *SubagentScheduler) finalizeWriterPatches(options SubagentRunOptions, tasks []SubagentTask, results []SubagentResult) {
	if len(tasks) == 0 || len(results) == 0 {
		return
	}

	taskIndex := make(map[string]int, len(tasks))
	writerIDs := make([]string, 0, 1)
	for index, task := range tasks {
		taskIndex[task.ID] = index
		if !task.ReadOnly {
			writerIDs = append(writerIDs, task.ID)
		}
	}
	if len(writerIDs) == 0 {
		return
	}

	verifiersByWriter := make(map[string][]string, len(writerIDs))
	for _, task := range tasks {
		if !task.ReadOnly || len(task.DependsOn) == 0 {
			continue
		}
		for _, dep := range task.DependsOn {
			dep = strings.TrimSpace(dep)
			if dep == "" {
				continue
			}
			if _, ok := taskIndex[dep]; !ok {
				continue
			}
			verifiersByWriter[dep] = append(verifiersByWriter[dep], task.ID)
		}
	}

	for _, writerID := range writerIDs {
		writerIndex, ok := taskIndex[writerID]
		if !ok || writerIndex < 0 || writerIndex >= len(results) {
			continue
		}
		writer := results[writerIndex]
		if len(writer.Patches) == 0 {
			continue
		}

		verifierIDs := verifiersByWriter[writerID]
		if len(verifierIDs) == 0 {
			for i := range writer.Patches {
				ensurePatchAppliedBy(&writer.Patches[i], writerID)
			}
			results[writerIndex] = writer
			s.emitPatchAppliedEvents(options, writerID, writer.Patches)
			continue
		}

		verifiedBy := make([]string, 0, len(verifierIDs))
		allVerified := true
		for _, verifierID := range verifierIDs {
			verifierIndex, exists := taskIndex[verifierID]
			if !exists || verifierIndex < 0 || verifierIndex >= len(results) {
				allVerified = false
				continue
			}
			verifier := results[verifierIndex]
			if verifier.Success && strings.TrimSpace(verifier.Error) == "" {
				verifiedBy = append(verifiedBy, verifierID)
				continue
			}
			allVerified = false
		}

		status := "needs_review"
		if allVerified && len(verifiedBy) > 0 && allPatchesApplied(writer.Patches) {
			status = "verified"
		}
		for i := range writer.Patches {
			ensurePatchAppliedBy(&writer.Patches[i], writerID)
			writer.Patches[i].VerificationStatus = status
			if len(verifiedBy) > 0 {
				writer.Patches[i].VerifiedBy = append([]string(nil), verifiedBy...)
			} else {
				writer.Patches[i].VerifiedBy = nil
			}
		}
		results[writerIndex] = writer
		s.emitPatchAppliedEvents(options, writerID, writer.Patches)
	}
}

func ensurePatchAppliedBy(patch *FilePatch, writerID string) {
	if patch == nil {
		return
	}
	if strings.TrimSpace(patch.ApplyStatus) == "" {
		patch.ApplyStatus = "applied"
	}
	if strings.TrimSpace(writerID) == "" {
		return
	}
	for _, existing := range patch.AppliedBy {
		if existing == writerID {
			return
		}
	}
	patch.AppliedBy = append(patch.AppliedBy, writerID)
}

func allPatchesApplied(patches []FilePatch) bool {
	if len(patches) == 0 {
		return false
	}
	for _, patch := range patches {
		if !patchIsApplied(patch) {
			return false
		}
	}
	return true
}

func patchIsApplied(patch FilePatch) bool {
	status := strings.TrimSpace(patch.ApplyStatus)
	return status == "" || status == "applied"
}

func (s *SubagentScheduler) emitPatchAppliedEvents(options SubagentRunOptions, writerID string, patches []FilePatch) {
	if s == nil || s.parent == nil || len(patches) == 0 {
		return
	}
	for _, patch := range patches {
		payload := map[string]interface{}{
			"trace_id":            options.TraceID,
			"subagent_id":         writerID,
			"parent_session_id":   options.ParentSessionID,
			"parent_tool_call_id": options.ParentToolCallID,
			"path":                patch.Path,
			"summary":             patch.Summary,
			"apply_status":        patch.ApplyStatus,
			"applied_by":          append([]string(nil), patch.AppliedBy...),
			"verification_status": patch.VerificationStatus,
			"verified_by":         append([]string(nil), patch.VerifiedBy...),
			"artifact_refs":       append([]string(nil), patch.ArtifactRefs...),
			"artifact_ref_count":  len(patch.ArtifactRefs),
			"diff_present":        strings.TrimSpace(patch.Diff) != "",
		}
		s.parent.emitRuntimeEvent("patch.applied", options.ParentSessionID, SpawnSubagentsToolName, payload)
	}
}

func buildSubagentSessionID(taskID string) string {
	base := firstNonEmptyString(taskID, "subagent")
	return fmt.Sprintf("subagent_%s_%s", base, strings.ReplaceAll(uuid.NewString(), "-", ""))
}

// buildDurableSubagentSessionID returns the stable session identity of one
// task inside a durable batch. Recovery reuses exactly this session id after a
// process restart. Direct (non-batch) spawns keep their historical
// random identity: they have no durable batch row that could carry the binding.
func buildDurableSubagentSessionID(batchID, taskID string) string {
	batchID = strings.TrimSpace(batchID)
	taskID = strings.TrimSpace(taskID)
	if batchID == "" || taskID == "" {
		return buildSubagentSessionID(taskID)
	}
	return fmt.Sprintf("subagent_%s_%s", taskID, batchID)
}

// childTaskTurnID is the durable logical-turn identity of one batch task. It is
// deterministic so both the live child run and restart recovery address the
// same logical turn.
func childTaskTurnID(taskID string) string {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return ""
	}
	return "turn_child_" + taskID
}

// childTaskEpisodeID is the matching deterministic episode identity.
func childTaskEpisodeID(taskID string) string {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return ""
	}
	return "ep_child_" + taskID
}

// elapsedMS 返回从任务开跑到当前的毫秒数（下限 0）。它给
// subagent.completed 载荷补 duration_ms，使分析库 usage_subagents.duration_ms
// 不再恒为 0。时钟回拨不产生负耗时。
func elapsedMS(startedAt time.Time) int64 {
	ms := time.Since(startedAt).Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}

func (s *SubagentScheduler) runReaderWave(ctx context.Context, options SubagentRunOptions, readers []indexedSubagentTask, results []SubagentResult, done []bool, completedByID map[string]SubagentResult) error {
	if len(readers) == 0 {
		return nil
	}
	// P1-4/H12 背压（可选，默认关闭）：队列深度上限。MaxQueueDepth=0 时不设限，
	// 与历史行为完全一致（无限等待）。
	if err := s.checkQueueDepth(len(readers)); err != nil {
		return err
	}

	sem := make(chan struct{}, s.config.MaxConcurrent)
	errs := make([]error, len(readers))
	waveResults := make([]SubagentResult, len(readers))
	finished := make(chan int, len(readers))

	for i, item := range readers {
		options.notifyTaskEvent(item.task.ID, "started")
		index := i
		task := s.enrichTaskFromDependencies(item.task, completedByID)
		go func(task indexedSubagentTask, prepared SubagentTask) {
			result, err := s.runTask(ctx, options, prepared, func(taskCtx context.Context, options SubagentRunOptions, prepared SubagentTask) (SubagentResult, error) {
				// 每批窗口（MaxConcurrent）：ctx 取消 / 可选队列超时都会快速失败，
				// 不会留下永久阻塞的 goroutine。
				if err := s.acquireBatchSlot(taskCtx, sem); err != nil {
					return subagentAdmissionFailureResult(prepared, options, err, "retry_later"), err
				}
				defer func() { <-sem }()

				// P1-4/H12：进程级上限。GlobalLimiter 为 nil 时行为与历史一致
				//（仅受每批 sem 限制）；acquired=false 表示本次执行已运行在祖先
				// 持有的槽位内（depth-N 递归），不再重复占槽，避免自锁。
				acquired, err := s.acquireGlobalSlot(taskCtx)
				if err != nil {
					return subagentAdmissionFailureResult(prepared, options, err, "retry_later"), err
				}
				defer s.releaseGlobalSlot(acquired)
				childCtx := taskCtx
				if acquired {
					childCtx = withSubagentGlobalSlot(taskCtx, s.config.GlobalLimiter)
				}

				return s.runChild(childCtx, options, prepared)
			})
			waveResults[index] = result
			errs[index] = err
			finished <- index
		}(item, task)
	}

	for range readers {
		index := <-finished
		options.notifyStableTaskResult(readers[index].task, waveResults[index])
	}
	var waveErr error
	for i, item := range readers {
		options.notifyTaskEvent(item.task.ID, "completed")
		results[item.index] = waveResults[i]
		done[item.index] = true
		completedByID[item.task.ID] = waveResults[i]
		if waveErr == nil && errs[i] != nil {
			waveErr = errs[i]
		}
	}
	return waveErr
}

// acquireBatchSlot admits one task into the per-batch concurrency window.
// Without QueueTimeout it waits until a slot frees or the caller is cancelled
// (historical behavior); with QueueTimeout it fails the task with an actionable
// error instead of queueing forever.
func (s *SubagentScheduler) acquireBatchSlot(ctx context.Context, sem chan struct{}) error {
	if s.config.QueueTimeout <= 0 {
		select {
		case sem <- struct{}{}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	timer := time.NewTimer(s.config.QueueTimeout)
	defer timer.Stop()
	select {
	case sem <- struct{}{}:
		return nil
	case <-timer.C:
		return fmt.Errorf(
			"subagent task waited more than %s for a concurrency slot (agents.maxConcurrent=%d, agents.maxConcurrentQueueTimeoutMs=%d); raise agents.maxConcurrent or agents.maxConcurrentQueueTimeoutMs",
			s.config.QueueTimeout, s.config.MaxConcurrent, s.config.QueueTimeout.Milliseconds(),
		)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// checkQueueDepth enforces the opt-in backpressure limit for one reader wave:
// more than MaxConcurrent+MaxQueueDepth tasks are rejected before any child
// starts. MaxQueueDepth=0 disables the check (unbounded waiting, as before).
func (s *SubagentScheduler) checkQueueDepth(readers int) error {
	depth := s.config.MaxQueueDepth
	if depth <= 0 || readers <= s.config.MaxConcurrent+depth {
		return nil
	}
	return fmt.Errorf(
		"subagent batch rejected by agents.maxConcurrentQueueDepth=%d: %d reader tasks exceed agents.maxConcurrent=%d + queue depth %d; raise agents.maxConcurrent/agents.maxConcurrentQueueDepth or set agents.maxConcurrentQueueDepth=0 for unbounded waiting",
		depth, readers, s.config.MaxConcurrent, depth,
	)
}

func (s *SubagentScheduler) readyTasks(readers []indexedSubagentTask, writers []indexedSubagentTask, done []bool, completedByID map[string]SubagentResult) ([]indexedSubagentTask, []indexedSubagentTask, error) {
	readyReaders := make([]indexedSubagentTask, 0, len(readers))
	for _, item := range readers {
		if done[item.index] {
			continue
		}
		satisfied, err := dependenciesSatisfied(item.task, completedByID)
		if err != nil {
			return nil, nil, err
		}
		if satisfied {
			readyReaders = append(readyReaders, item)
		}
	}

	readyWriters := make([]indexedSubagentTask, 0, len(writers))
	for _, item := range writers {
		if done[item.index] {
			continue
		}
		satisfied, err := dependenciesSatisfied(item.task, completedByID)
		if err != nil {
			return nil, nil, err
		}
		if satisfied {
			readyWriters = append(readyWriters, item)
		}
	}
	return readyReaders, readyWriters, nil
}

func dependenciesSatisfied(task SubagentTask, completedByID map[string]SubagentResult) (bool, error) {
	for _, dependency := range task.DependsOn {
		dependency = strings.TrimSpace(dependency)
		if dependency == "" {
			continue
		}
		if dependency == task.ID {
			return false, fmt.Errorf("subagent %q cannot depend on itself", task.ID)
		}
		if _, ok := completedByID[dependency]; !ok {
			return false, nil
		}
	}
	return true, nil
}

func (s *SubagentScheduler) enrichTaskFromDependencies(task SubagentTask, completedByID map[string]SubagentResult) SubagentTask {
	if len(task.DependsOn) == 0 {
		return task
	}

	seen := make(map[string]bool, len(task.PatchContext))
	merged := make([]FilePatch, 0, len(task.PatchContext))
	for _, patch := range task.PatchContext {
		key := patchIdentity(patch)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		merged = append(merged, patch)
	}

	for _, dependency := range task.DependsOn {
		result, ok := completedByID[strings.TrimSpace(dependency)]
		if !ok {
			continue
		}
		for _, patch := range result.Patches {
			key := patchIdentity(patch)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			merged = append(merged, patch)
		}
	}

	task.PatchContext = merged
	return task
}

func metricMapValue(observation types.Observation, key string) map[string]interface{} {
	value, ok := observation.GetMetric(key)
	if !ok {
		return nil
	}
	typed, _ := value.(map[string]interface{})
	return typed
}

func pathFromToolInput(input interface{}) string {
	args, ok := input.(map[string]interface{})
	if !ok {
		return ""
	}
	for _, key := range []string{"file_path", "path", "target", "destination"} {
		if value, ok := args[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func stringMapValue(values map[string]interface{}, key string) string {
	if len(values) == 0 {
		return ""
	}
	if value, ok := values[key].(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

func intMapValue(values map[string]interface{}, key string) (int, bool) {
	if len(values) == 0 {
		return 0, false
	}
	switch typed := values[key].(type) {
	case int:
		return typed, true
	case int32:
		return int(typed), true
	case int64:
		return int(typed), true
	case float32:
		return int(typed), true
	case float64:
		return int(typed), true
	default:
		return 0, false
	}
}

func patchSummary(tool string, metadata map[string]interface{}, output interface{}) string {
	switch {
	case strings.Contains(strings.ToLower(tool), "write"):
		action := firstNonEmptyString(stringMapValue(metadata, "action"), "updated")
		if oldSize, ok := intMapValue(metadata, "old_size"); ok {
			if newSize, ok := intMapValue(metadata, "new_size"); ok {
				return fmt.Sprintf("%s file (%d -> %d bytes)", action, oldSize, newSize)
			}
		}
		return action + " file"
	case strings.Contains(strings.ToLower(tool), "edit"), strings.Contains(strings.ToLower(tool), "patch"):
		if replacements, ok := intMapValue(metadata, "replacements"); ok {
			return fmt.Sprintf("applied %d replacement(s)", replacements)
		}
		if editsApplied, ok := intMapValue(metadata, "edits_applied"); ok {
			return fmt.Sprintf("applied %d edit(s)", editsApplied)
		}
	}

	if outputText, ok := output.(string); ok && strings.TrimSpace(outputText) != "" {
		return summarizePatchText(outputText, 160)
	}
	return ""
}

func summarizePatchText(text string, limit int) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if text == "" || limit <= 0 || len(text) <= limit {
		return text
	}
	if limit <= 3 {
		return text[:limit]
	}
	return text[:limit-3] + "..."
}

func extractUnifiedDiff(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}

	lines := strings.Split(text, "\n")
	start := -1
	for index, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "--- ") {
			start = index
			break
		}
	}
	if start < 0 {
		return ""
	}

	end := len(lines)
	for index := start + 1; index < len(lines); index++ {
		if strings.HasPrefix(strings.TrimSpace(lines[index]), "```") {
			end = index
			break
		}
	}
	diff := strings.TrimSpace(strings.Join(lines[start:end], "\n"))
	if !strings.Contains(diff, "+++ ") {
		return ""
	}
	return diff
}

func pathFromDiff(diff string) string {
	if strings.TrimSpace(diff) == "" {
		return ""
	}

	lines := strings.Split(diff, "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "+++ ") {
			if path := normalizeDiffPath(trimmed[4:]); path != "" {
				return path
			}
		}
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "--- ") {
			if path := normalizeDiffPath(trimmed[4:]); path != "" {
				return path
			}
		}
	}
	return ""
}

func normalizeDiffPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parts := strings.Fields(raw)
	if len(parts) == 0 {
		return ""
	}
	path := strings.TrimSpace(parts[0])
	if path == "/dev/null" {
		return ""
	}
	path = strings.TrimPrefix(path, "a/")
	path = strings.TrimPrefix(path, "b/")
	return strings.TrimSpace(path)
}

func patchIdentity(patch FilePatch) string {
	return firstNonEmptyString(strings.TrimSpace(patch.Path), strings.TrimSpace(patch.Diff), strings.TrimSpace(patch.Summary))
}

func metricStringSliceValue(observation types.Observation, key string) []string {
	value, ok := observation.GetMetric(key)
	if !ok {
		return nil
	}
	switch typed := value.(type) {
	case []string:
		return append([]string(nil), typed...)
	case []interface{}:
		values := make([]string, 0, len(typed))
		for _, item := range typed {
			text, _ := item.(string)
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			values = append(values, text)
		}
		return values
	default:
		return nil
	}
}

func derivePatchApplyStatus(tool string, metadata map[string]interface{}, output interface{}) string {
	if !isWriteLikeToolName(tool) {
		return ""
	}
	if action := strings.TrimSpace(stringMapValue(metadata, "action")); action != "" {
		return "applied"
	}
	if replacements, ok := intMapValue(metadata, "replacements"); ok && replacements >= 0 {
		return "applied"
	}
	if editsApplied, ok := intMapValue(metadata, "edits_applied"); ok && editsApplied >= 0 {
		return "applied"
	}
	if _, ok := output.(string); ok {
		return "applied"
	}
	return "applied"
}

func (s *SubagentScheduler) prepareTasks(tasks []SubagentTask) ([]SubagentTask, error) {
	prepared := make([]SubagentTask, 0, len(tasks))
	parentAgent := (*Agent)(nil)
	if s != nil {
		parentAgent = s.parent
	}
	parentPolicy := (*ToolExecutionPolicy)(nil)
	if parentAgent != nil {
		parentPolicy = parentAgent.GetToolExecutionPolicy()
	}
	knownIDs := make(map[string]bool, len(tasks))

	for index, task := range tasks {
		effective := task
		if effective.ID == "" {
			effective.ID = fmt.Sprintf("subagent_%d", index+1)
		}
		if knownIDs[effective.ID] {
			return nil, fmt.Errorf("duplicate subagent task id %q", effective.ID)
		}
		// Capability admission (P1-1'): optional request fields are negotiated
		// against the deployment's granted capabilities before any child
		// session, batch row, or task row exists. A refusal fails the whole
		// batch here — mirroring the LiveSlotGate contract that rejection must
		// happen before persistence — with per-field reasons the parent can
		// act on (drop the field or extend capabilities).
		negotiation := Negotiate(s.config.Capabilities, effective)
		if !negotiation.OK() {
			effective.CapabilityRefusals = append(
				[]CapabilityRefusal(nil), negotiation.Refusals...)
			return nil, negotiation.Err(effective.ID)
		}
		// A child cannot widen a read-only parent boundary. Narrow the
		// request instead of rejecting the whole batch; the requested
		// write-like tools are removed below and the child remains subject
		// to the execution-side hard deny.
		if parentPolicy != nil && parentPolicy.ReadOnly && !effective.ReadOnly {
			effective.ReadOnly = true
			effective.ReadOnlySource = "parent_tool_execution_policy"
		}
		// Resolve the child tool surface through the shared helper: it
		// normalizes the requested allowlist, rejects requests that could only
		// produce a tool-less child (retired vocabulary / parent intersection)
		// and narrows the task to what the derived child policy grants.
		resolved, childPolicy, err := resolveChildToolSurface(parentAgent, effective)
		if err != nil {
			return nil, err
		}
		effective = resolved
		if effective.ReadOnly {
			if effective.ReadOnlySource == "" {
				effective.ReadOnlySource = SpawnSubagentsToolName + ".read_only"
			}
			effective.ToolsWhitelist, effective.ReadOnlyFilteredTools = filterReadOnlyTools(
				effective.ToolsWhitelist,
			)
		}
		effective = finalizeChildToolSurface(effective, childPolicy, agentToolSurface(parentAgent))
		knownIDs[effective.ID] = true
		prepared = append(prepared, effective)
	}

	for _, task := range prepared {
		for _, dependency := range task.DependsOn {
			dependency = strings.TrimSpace(dependency)
			if dependency == "" {
				continue
			}
			if !knownIDs[dependency] {
				return nil, fmt.Errorf("subagent %q depends on unknown task %q", task.ID, dependency)
			}
		}
	}
	if err := validateHighRiskWriterVerifierTasks(prepared); err != nil {
		return nil, err
	}

	return prepared, nil
}

func validateHighRiskWriterVerifierTasks(tasks []SubagentTask) error {
	for _, writer := range tasks {
		if !isHighRiskWriterTask(writer) {
			continue
		}
		verifierFound := false
		for _, task := range tasks {
			if !strings.EqualFold(strings.TrimSpace(task.Role), "verifier") ||
				!task.ReadOnly ||
				!dependsOnAny(task.DependsOn, []string{writer.ID}) {
				continue
			}
			verifierFound = true
			if subagentDifficultyRank(task.Difficulty) < subagentDifficultyRank("hard") {
				return fmt.Errorf("hard or expert writer subagent %q requires a hard-or-higher verifier", writer.ID)
			}
		}
		if !verifierFound {
			return fmt.Errorf("hard or expert writer subagent %q requires a read-only verifier dependency", writer.ID)
		}
	}
	return nil
}

func (s *SubagentScheduler) childPolicy(task SubagentTask) *ToolExecutionPolicy {
	parent := (*Agent)(nil)
	if s != nil {
		parent = s.parent
	}
	return agentChildPolicy(parent, task)
}

// subagentWritePaths resolves the task's write scope for capability scoping and
// the process-wide writer fence: declared write_paths win; the historical
// patch-context paths are the fallback for callers that only describe patches.
func subagentWritePaths(task SubagentTask) []string {
	if len(task.WritePaths) > 0 {
		return NormalizeSubagentWritePaths(task.WritePaths)
	}
	paths := make([]string, 0, len(task.PatchContext))
	for _, patch := range task.PatchContext {
		if path := strings.TrimSpace(patch.Path); path != "" {
			paths = append(paths, path)
		}
	}
	return paths
}

// subagentReadOnlyFilteredTools returns a copy of the write-like tools removed
// from a read-only child's requested whitelist so the parent report can show
// which requested capabilities the child never received.
func subagentReadOnlyFilteredTools(task SubagentTask) []string {
	if len(task.ReadOnlyFilteredTools) == 0 {
		return nil
	}
	return append([]string(nil), task.ReadOnlyFilteredTools...)
}

// subagentShellFilteredTools returns a copy of the shell-like tools removed by
// shell=false so the parent report can show exactly what the request dropped.
func subagentShellFilteredTools(task SubagentTask) []string {
	if len(task.ShellFilteredTools) == 0 {
		return nil
	}
	return append([]string(nil), task.ShellFilteredTools...)
}

// subagentReadOnlySource resolves the effective read-only boundary origin for
// the parent spawn report. decodeSubagentTasks stamps the explicit source on
// the task; this helper mirrors the child factory's fallback so scheduler and
// factory never disagree about which boundary is in force.
func subagentReadOnlySource(task SubagentTask) string {
	if source := strings.TrimSpace(task.ReadOnlySource); source != "" {
		return source
	}
	if task.ReadOnly {
		return SpawnSubagentsToolName + ".read_only"
	}
	return ""
}

type indexedSubagentTask struct {
	index int
	task  SubagentTask
}

func (s *SubagentScheduler) partitionTasks(tasks []SubagentTask) ([]indexedSubagentTask, []indexedSubagentTask, error) {
	readers := make([]indexedSubagentTask, 0, len(tasks))
	writers := make([]indexedSubagentTask, 0, 1)

	for index, task := range tasks {
		if task.ReadOnly {
			if containsWriteLikeTool(task.ToolsWhitelist) {
				return nil, nil, fmt.Errorf("read-only subagent %q requested write-like tools", task.ID)
			}
			readers = append(readers, indexedSubagentTask{index: index, task: task})
			continue
		}
		// A non-read-only task is only a writer when its tool surface can
		// actually mutate state. If the whitelist has been narrowed to
		// read-only-only tools (or is empty/unrestricted after prepareTasks),
		// the task cannot write and is treated as a reader. This lets callers
		// run multiple read-only-only subagents concurrently with
		// read_only=false. Writers run one at a time inside the batch and are
		// additionally fenced process-wide by the writer arbiter (cross-batch),
		// so a multi-writer batch is admitted and serialized instead of
		// rejected. A declared write_paths list also classifies the task as a
		// writer: it is how a shell-capable task that modifies files opts into
		// the fence instead of staying an unclassified reader.
		if len(task.ToolsWhitelist) == 0 || containsWriteLikeTool(task.ToolsWhitelist) || len(task.WritePaths) > 0 {
			writers = append(writers, indexedSubagentTask{index: index, task: task})
		} else {
			readers = append(readers, indexedSubagentTask{index: index, task: task})
		}
	}

	return readers, writers, nil
}

func containsWriteLikeTool(tools []string) bool {
	for _, tool := range tools {
		if isWriteLikeToolName(tool) {
			return true
		}
	}
	return false
}

// filterReadOnlyTools narrows a requested child allowlist without widening it.
// A read-only task may still use every explicitly requested non-mutating tool,
// while write-like names are omitted before the child is built. The returned
// empty-but-non-nil slice intentionally means "no requested tools", not an
// unrestricted child.
func filterReadOnlyTools(tools []string) ([]string, []string) {
	if tools == nil {
		return nil, nil
	}
	filtered := make([]string, 0, len(tools))
	removed := make([]string, 0)
	seen := make(map[string]bool, len(tools))
	for _, tool := range tools {
		tool = strings.TrimSpace(tool)
		if tool == "" {
			continue
		}
		if isWriteLikeToolName(tool) {
			if !seen[tool] {
				removed = append(removed, tool)
				seen[tool] = true
			}
			continue
		}
		if seen[tool] {
			continue
		}
		seen[tool] = true
		filtered = append(filtered, tool)
	}
	if len(filtered) == 0 {
		filtered = []string{}
	}
	return filtered, removed
}

func (s *SubagentScheduler) emitSubagentDenied(options SubagentRunOptions, taskID, policy, reason string, payload map[string]interface{}) {
	if s == nil || s.parent == nil {
		return
	}
	if payload == nil {
		payload = map[string]interface{}{}
	}
	if taskID != "" {
		payload["subagent_id"] = taskID
	}
	if policy != "" {
		payload["policy"] = policy
	}
	if options.ParentSessionID != "" {
		payload["parent_session_id"] = options.ParentSessionID
	}
	if options.ParentToolCallID != "" {
		payload["parent_tool_call_id"] = options.ParentToolCallID
	}
	payload["reason"] = reason
	payload["trace_id"] = options.TraceID
	s.parent.emitRuntimeEvent("subagent.denied", "", "", payload)
}

func (s *SubagentScheduler) checkFailureCircuit(options SubagentRunOptions) error {
	if s == nil {
		return nil
	}
	s.failureMu.Lock()
	open := s.circuitOpen
	consecutive := s.consecutiveFailures
	threshold := s.config.MaxConsecutiveFailures
	s.failureMu.Unlock()
	if !open {
		return nil
	}
	err := runtimeerrors.Newf(
		runtimeerrors.ErrAgentSubagentCircuitOpen,
		"subagent batch circuit is open after %d consecutive unsuccessful batches (threshold=%d); inspect or reset the coordinator instead of retrying the same spawn",
		consecutive, threshold,
	)
	s.emitSubagentDenied(options, "", "circuit_open", err.Error(), map[string]interface{}{
		"consecutive_failures": consecutive,
		"failure_threshold":    threshold,
	})
	return err
}

func (s *SubagentScheduler) recordBatchOutcome(options SubagentRunOptions, results []SubagentResult, runErr error) {
	if s == nil {
		return
	}
	success := runErr == nil && len(results) > 0
	if success {
		for _, result := range results {
			if !result.Success || strings.TrimSpace(result.Error) != "" {
				success = false
				break
			}
		}
	}

	s.failureMu.Lock()
	if success {
		s.consecutiveFailures = 0
		s.failureMu.Unlock()
		return
	}
	s.consecutiveFailures++
	consecutive := s.consecutiveFailures
	threshold := s.config.MaxConsecutiveFailures
	openedNow := !s.circuitOpen && consecutive >= threshold
	if openedNow {
		s.circuitOpen = true
	}
	s.failureMu.Unlock()
	if !openedNow || s.parent == nil {
		return
	}
	s.parent.emitRuntimeEvent("subagent.batch.circuit_open", options.ParentSessionID, SpawnSubagentsToolName, map[string]interface{}{
		"trace_id":             options.TraceID,
		"parent_session_id":    options.ParentSessionID,
		"parent_tool_call_id":  options.ParentToolCallID,
		"consecutive_failures": consecutive,
		"failure_threshold":    threshold,
		"error":                errorString(runErr),
	})
}

func classifySubagentDeniedPolicy(reason string) string {
	lower := strings.ToLower(reason)
	switch {
	case strings.Contains(lower, "single-writer"):
		return "single_writer"
	case strings.Contains(lower, "read-only parent policy"):
		return "read_only"
	case strings.Contains(lower, "write-like tools"):
		return "read_only"
	case strings.Contains(lower, "no longer serves"):
		return "tool_vocabulary"
	default:
		return "subagent_scheduler"
	}
}

func usageTotal(usage *types.TokenUsage) int {
	if usage == nil {
		return 0
	}
	return usage.TotalTokens
}

func usagePrompt(usage *types.TokenUsage) int {
	if usage == nil {
		return 0
	}
	return usage.PromptTokens
}

func usageCompletion(usage *types.TokenUsage) int {
	if usage == nil {
		return 0
	}
	return usage.CompletionTokens
}

func usageCacheRead(usage *types.TokenUsage) int {
	if usage == nil {
		return 0
	}
	return usage.CacheReadTokens
}

// aggregateSubagentAttemptUsage returns the task-level cost across all
// provider attempts. A retry is a new provider request, so replacing the
// previous usage with the last result under-reports cost whenever attempt 1
// consumed tokens before attempt 2 succeeded or failed.
func aggregateSubagentAttemptUsage(attempts []*types.TokenUsage) *types.TokenUsage {
	var total *types.TokenUsage
	for _, attempt := range attempts {
		if attempt == nil {
			continue
		}
		if total == nil {
			total = &types.TokenUsage{}
		}
		total.Add(attempt)
	}
	return total
}

func usageByAttemptPayload(attempts []*types.TokenUsage) []map[string]interface{} {
	if len(attempts) == 0 {
		return nil
	}
	payload := make([]map[string]interface{}, 0, len(attempts))
	for index, usage := range attempts {
		entry := map[string]interface{}{"attempt": index + 1}
		if usage != nil {
			entry["prompt_tokens"] = usage.PromptTokens
			entry["completion_tokens"] = usage.CompletionTokens
			entry["total_tokens"] = usage.TotalTokens
			entry["cache_read_tokens"] = usage.CacheReadTokens
			entry["cache_creation_tokens"] = usage.CacheCreationTokens
			entry["reasoning_tokens"] = usage.ReasoningTokens
		}
		payload = append(payload, entry)
	}
	return payload
}

// retrySkipReason 解释某次 attempt 失败后"没有发生后续 attempt"的原因（§6.1）。
// 不把"本来就只该跑一次"算作跳过（空白），只在确实具备重试资格却因约束没重跑时
// 给出可读原因：非只读任务 / 非瞬时类别 / 已到上限 / route 超时预算耗尽。
func retrySkipReason(task SubagentTask, disposition SubagentFailureDisposition, attempt, maxAttempts int, ctxErr error) string {
	if attempt >= maxAttempts {
		return "max_attempts_reached"
	}
	if !task.ReadOnly {
		return "write_task_no_auto_retry"
	}
	if !disposition.Retryable {
		return "non_transient_failure"
	}
	if errors.Is(ctxErr, context.DeadlineExceeded) {
		return "retry_skipped_deadline_budget"
	}
	if errors.Is(ctxErr, context.Canceled) {
		return "retry_skipped_parent_cancel"
	}
	return ""
}

// subagentCancelSource 把最终取消来源分层：task timeout、batch deadline、
// parent cancel 与 provider 自身的 timeout/cancel。优先使用 context cause；
// 错误文本只作为 provider 没有保留原始 cause 时的最后兜底。
func subagentCancelSource(parentCtx, childCtx context.Context, runErr error) string {
	if childCtx != nil && errors.Is(context.Cause(childCtx), subagentTaskDeadlineCause) {
		return "task_timeout"
	}
	if parentCtx != nil && parentCtx.Err() != nil {
		if errors.Is(context.Cause(parentCtx), context.DeadlineExceeded) ||
			errors.Is(parentCtx.Err(), context.DeadlineExceeded) {
			return "batch_deadline"
		}
		return "parent_cancel"
	}
	if childCtx != nil {
		switch {
		case errors.Is(context.Cause(childCtx), context.DeadlineExceeded):
			return "batch_deadline"
		case errors.Is(context.Cause(childCtx), context.Canceled):
			return "parent_cancel"
		}
	}
	if runErr != nil {
		text := strings.ToLower(runErr.Error())
		if strings.Contains(text, "context deadline exceeded") || strings.Contains(text, "deadline") {
			return "provider_timeout"
		}
		if strings.Contains(text, "context canceled") || strings.Contains(text, "operation was canceled") {
			return "provider_cancel"
		}
		// The HTTP transport header timeout aliases DeadlineExceeded, unlike
		// the provider's own header guard. Both are transient header failures,
		// not cancellation of a live task. Real context deadlines above and
		// explicit provider deadline errors still retain their attribution.
		if strings.Contains(text, "timeout awaiting response headers") {
			return ""
		}
		if errors.Is(runErr, context.DeadlineExceeded) {
			return "provider_timeout"
		}
		if errors.Is(runErr, context.Canceled) {
			return "provider_cancel"
		}
	}
	return ""
}
