package chat

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/artifact"
	"github.com/wwsheng009/ai-agent-runtime/internal/checkpoint"
	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextledger"
	runtimeerrors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimeexecution "github.com/wwsheng009/ai-agent-runtime/internal/execution"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	runtimehooks "github.com/wwsheng009/ai-agent-runtime/internal/hooks"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	runtimeoutput "github.com/wwsheng009/ai-agent-runtime/internal/output"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/planmode"
	"github.com/wwsheng009/ai-agent-runtime/internal/planstore"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	runtimeskill "github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/tokenestimate"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolmutation"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const aicliRuntimeContextTokenCountKey = "aicli_context_token_count"

// aicliRuntimeContextCanonicalTokenCountKey is the canonical twin of the
// observed token-count key. Loop observations write both so canonical-first
// readers (sessionmeta.CandidateKeys order) cannot resolve a stale canonical
// value left by an earlier CLI sync (2026-10-12 status-bar "Context 0%" bug).
// It must stay equal to sessionmeta.ContextTokenCount; internal/chat cannot
// import sessionmeta (sessionmeta/patch.go imports internal/chat — cycle).
const aicliRuntimeContextCanonicalTokenCountKey = "context_token_count"

// Structured context-ledger anchor keys. The plain token-count key above is
// kept for backward compatibility (older sessions and the CLI restore path);
// the structured keys carry the prompt identity that makes the anchor
// verifiable across turns.
const (
	// sessionHookStartedContextKey marks that the session-level SessionStart
	// hook has been dispatched once. It is stored in durable session context so
	// a reloaded session does not re-run startup hooks on every turn.
	sessionHookStartedContextKey = "hooks.session_started"
	// ContextPendingSessionStartSource carries an explicit SessionStart source
	// (resume/clear/fork) for the next turn. The actor consumes it once.
	ContextPendingSessionStartSource = "hooks.pending_session_start_source"

	aicliRuntimeContextTokenFingerprintKey     = "aicli_context_token_fingerprint"
	aicliRuntimeContextTokenMessageCountKey    = "aicli_context_token_message_count"
	aicliRuntimeContextTokenMessageEstimateKey = "aicli_context_token_message_estimate"
	aicliRuntimeContextTokenToolFingerprintKey = "aicli_context_token_tool_fingerprint"
	aicliRuntimeContextTokenEpochKey           = "aicli_context_token_epoch"
	aicliRuntimeContextTokenProviderKey        = "aicli_context_token_provider"
	aicliRuntimeContextTokenModelKey           = "aicli_context_token_model"
)

const interruptedRunReplyGrace = 250 * time.Millisecond

// ErrSessionActorStopped is returned when a command targets an actor whose
// command loop has already been stopped.
var ErrSessionActorStopped = errors.New("session actor is stopped")
var ErrSessionActorClosing = errors.New("session actor is closing")

// ErrSessionLeaseLost fences durable writes after the session lease renewal
// stops. The actor may be rebuilt by the hub once the lease store recovers.
var ErrSessionLeaseLost = errors.New("session lease lost")

// ErrSessionBusy is returned when a command that starts a new turn targets an
// actor that still owns an active turn. Callers that intentionally serialize
// follow-up work may wait for readiness and retry; control-plane callers can
// continue returning the error to make concurrent submissions explicit.
var ErrSessionBusy = runtimeerrors.ErrSessionBusy

// ErrLiveUserInputUnavailable is returned when no in-process model run can
// receive the requested live user input.
var ErrLiveUserInputUnavailable = errors.New("no active session run for live user input")

var errSessionRunSuperseded = errors.New("session run was superseded")

// errSessionRunTerminal refuses to resume pending work whose run already ended in
// a terminal cancellation class (execution deadline / external cancel). The
// durable state is left untouched: callers must not restart the run
// (docs/plan/supervision-approval-resume-past-deadline-fix-plan.md, P0-2).
var errSessionRunTerminal = errors.New("session run already terminated")

// Approval resolutions reported on the approval_resolved event and on
// toolbroker.AgentApprovalResult.Resolution (see P0-3/P1-1). toolbroker owns the
// literals so the event contract and the tool contract cannot drift.
const (
	ApprovalResolutionAllowed             = toolbroker.ApprovalResolutionAllowed
	ApprovalResolutionDenied              = toolbroker.ApprovalResolutionDenied
	ApprovalResolutionExpired             = toolbroker.ApprovalResolutionExpired
	ApprovalResolutionRunTerminated       = toolbroker.ApprovalResolutionRunTerminated
	ApprovalResolutionRunTerminalNoResume = toolbroker.ApprovalResolutionRunTerminalNoResume
)

type approvalDetachContextKey struct{}

type approvalDetachState struct {
	detached atomic.Bool
}

// approvalOutcome records how the most recent approval decision was applied so
// hosts can report it without re-deriving the decision (P0-3/P1-1).
type approvalOutcome struct {
	requestID  string
	resolution string
	resumed    bool
}

type sessionRunControlContextKey struct{}

type mailboxContinuationContextKey struct{}

// sessionRunControl is the comparable ownership token for one actor run.
// Mutable cancellation ownership is guarded by SessionActor.mu; wait-group
// bookkeeping is guarded by runWaitMu; the remaining shared flags are atomic
// because the watchdog, command loop, and run tail use them concurrently.
type sessionRunControl struct {
	// sessionID records which actor minted this token. Broker tools forward the
	// caller's run context into another session's actor, so a persist path that
	// receives a foreign token must not judge it against its own active run.
	sessionID  string
	generation uint64
	turnID     string
	episodeID  string
	// Recipient-accepted dispatch identity; protected by SessionActor.mu.
	parentTurnID          string
	dispatchGeneration    int64
	stripMetadataKeys     []string
	reply                 chan SubmitResult
	replyOnce             sync.Once
	runWaitMu             sync.Mutex
	runWaitOnce           sync.Once
	runWaitTracked        bool
	runWaitDetached       bool
	runWaitReleasePending bool
	cancel                context.CancelFunc
	// cancelCause 与 cancel 同源，携带取消来源标记（sessionRunCancelCause）。
	// session_end 的 cancel_cause 与告警日志据此把 execution_context 细化到
	// 具体调用点；旧路径只调用 cancel，cause 退化为 context.Canceled。
	cancelCause            context.CancelCauseFunc
	interrupted            atomic.Bool
	abandoned              atomic.Bool
	finalizing             atomic.Bool
	terminalEventPublished atomic.Bool
	lastActivity           atomic.Int64
	// stopReason 记录本 run 被宿主停止的原因标签（由 cancelActive 在取消前写入）。
	// 取消发生在 actor 命令环 goroutine，payload 由 run goroutine 在 ctx 取消后读取；
	// 用原子指针避免任何数据竞争。空值表示非宿主停 actor 的取消。
	stopReason  atomic.Pointer[string]
	closeReason atomic.Pointer[string]
	finished    chan struct{}
	completed   atomic.Bool
	// partialProduct 是 A5 的中断产物快照：run 自身在每个 durable 历史提交点
	// （OnHistoryCheckpoint）刷新，中断/停摆路径零 I/O 读取。之所以不读会话存储：
	// 运行期只有节流 checkpoint 落库（权威落库在 turn 结束），中断时存储快照可能
	// 还停在用户 prompt（真机实测）。
	partialProduct atomic.Pointer[runPartialProduct]
	// live 是 P2 单写者收敛（session-message-identity-protocol-20261017）的真身
	// 引用：run 接管 session 时挂载，终结时解除。恢复路径经 RunLiveSession 在
	// 真身上操作，禁止 loadSession 副本写回（见 session_run_live.go）。
	live liveSessionRef
}

type sessionRunPanicError struct {
	value any
}

func (e *sessionRunPanicError) Error() string {
	return fmt.Sprintf("session run panicked: %v", e.value)
}

func sessionRunPanicked(err error) bool {
	var panicErr *sessionRunPanicError
	return errors.As(err, &panicErr)
}

func runSessionExecutionSafely(execute func() (*agent.Result, error)) (result *agent.Result, execErr error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			result = nil
			execErr = &sessionRunPanicError{value: recovered}
		}
	}()
	return execute()
}

func runManualCompactSafely(a *SessionActor, ctx context.Context, session *Session) (result *compactruntime.Result, status compactruntime.Status, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			result = nil
			err = &sessionRunPanicError{value: recovered}
		}
	}()
	return a.runCompactWithTriggerReason(ctx, session, compactruntime.ModeAuto, "prompt_preflight_recovery")
}

func executePendingBatchSafely(a *SessionActor, ctx context.Context, session *Session, pending *PendingToolInvocation) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = &sessionRunPanicError{value: recovered}
		}
	}()
	return a.executeRemainingPendingBatch(ctx, session, pending)
}

// runPartialProduct 是一份不可变的有界产物快照（整体替换，读取无需加锁）。
type runPartialProduct struct {
	summary string
	source  string
	steps   int
}

// notePartialProduct 在 run goroutine 上刷新产物快照。优先用回调携带的 messages：
// 工具执行前的通知发生时会话对象还没同步，"已产出但未提交"的 assistant 文本只在
// messages 里。messages 为空时退回会话历史。暂无产物时保留上一份好快照（仍然可救）。
// 只做字符串拷贝，无 I/O。
func (r *sessionRunControl) notePartialProduct(messages []runtimetypes.Message, session *Session) {
	if r == nil {
		return
	}
	summary, source, steps := "", "", 0
	if len(messages) > 0 {
		summary, source, steps = partialProductFromMessages(messages)
	} else if session != nil {
		summary, source, steps = partialRunProduct(nil, session)
	}
	if strings.TrimSpace(summary) == "" {
		return
	}
	r.partialProduct.Store(&runPartialProduct{summary: summary, source: source, steps: steps})
}

// partialProductSnapshot 供中断/停摆线程读取；nil 表示尚无产物快照。
func (r *sessionRunControl) partialProductSnapshot() *runPartialProduct {
	if r == nil {
		return nil
	}
	return r.partialProduct.Load()
}

// SessionActorConfig configures a SessionActor instance.
type SessionActorConfig struct {
	MailboxTurnGate func(context.Context, string) (func(), error)
	MailboxLease    func(context.Context) error
	Agent           *agent.Agent
	LLMRuntime      *llm.LLMRuntime
	SessionStore    SessionStorage
	StateStore      RuntimeStateStore
	EventStore      EventStore
	EventBus        *runtimeevents.Bus
	LoopConfig      *agent.LoopReActConfig
	PrepareRun      func(ctx context.Context, session *Session, resume bool) error
	PersistHook     func(ctx context.Context, session *Session) (*Session, error)
	// EnsureSession is the host-side recovery hook the actor invokes when a
	// session-store Load/Update observes ErrSessionNotFound (the durable row
	// was deleted, expired, or never persisted). The host rebuilds the row
	// from its own in-memory snapshot; returning nil means "row restored,
	// retry". nil disables actor self-heal and keeps the pre-existing error
	// semantics. The actor applies single-flight plus a short negative cache
	// (sessionRecoveryRetryInterval) so a persistently missing row cannot
	// cause a retry storm.
	EnsureSession func(ctx context.Context, sessionID string) error
	// RecoverStale releases transient busy states left by a previous
	// actor instance. Enable it only after acquiring exclusive session ownership.
	RecoverStale bool
	OnStop       func()
	// RunStallTimeout 无进展超时：run 启动后，若超过该时长没有任何进展事件
	// （assistant_delta / assistant.reasoning / tool.progress / tool.requested /
	// tool.completed / 状态更新），判定 run 挂死（如上游挂死），自动强制中止并
	// 写回 stopped 状态，解除 busy 锁。
	// 0 表示禁用；宿主默认禁用（0），因为强制中止会以 context.Canceled 结束
	// 整个 turn，属于"意外结束会话"。
	RunStallTimeout time.Duration
	// OnRunStalled 在 run 因停滞被 watchdog 强制中止后回调（宿主在此释放 lease）。
	OnRunStalled func(turnID string)
	// OnRunFinished 在每次 run 完全结束后回调一次（无论成功、失败还是被
	// 中断）。宿主可在此把 run 级 session lease 释放掉，使 actor 空闲时
	// 不再长期占用 session 锁（配合 PrepareRun 在下一个 run 前重新获取）。
	// 回调在 actor 的命令循环线程执行，不应阻塞或长时间运行。
	OnRunFinished func()
	// OnProgress 是 run 级进度旁路回调（P0-1）：ReAct 循环在 LLM 响应完成、
	// 工具调用开始/结束、每步迭代结束时各触发一次。回调在 run goroutine 上
	// 同步执行，必须快速返回（建议非阻塞投递）；失败不得影响 run 结果。
	OnProgress func(kind string)
	// OnBudgetProgress 是 run 级预算水位旁路回调（建议稿 §4.2 运行中水位）：
	// ReAct 循环在水位变化时触发。契约同 OnProgress——在 run goroutine 上同步
	// 执行、必须快速返回、失败不得影响 run 结果；nil 时循环行为不变。
	OnBudgetProgress func(state agent.TurnBudgetState)
	// CheckpointInterval 控制长 turn 中途增量落库的最小间隔：ReAct 循环每次
	// 提交 durable 历史（assistant 文本 / tool 结果 / 压缩改写）后都会请求一次
	// checkpoint，实际写入按该间隔节流。0 使用 DefaultSessionCheckpointInterval；
	// 负数禁用中途落库（turn 结束的 post-turn sync 仍照常落库）。
	CheckpointInterval time.Duration
	// ApprovalTerminalGuard 是「run 终态后到达的审批决议零恢复」守卫的灰度
	// 开关（docs/plan/supervision-approval-resume-past-deadline-fix-plan.md §8）。
	// nil 与 true 均为启用（默认开）；显式 false 让决策点、恢复入口与终态
	// 收尾回退到引入守卫前的行为。宿主从 supervision.approval_terminal_guard
	// 透传（supervision.Config.ApprovalTerminalGuard）。
	ApprovalTerminalGuard *bool
	// TriggerTurnDrain 开启 P0-3b 的 run 结束 drain：把子会话 mailbox 中
	// trigger_turn=true 且未消费的指令合并成一个 prompt 自动起新 turn。宿主
	// 从 supervision.Config.TriggerTurnDrainEnabled() 透传（v2 语义且
	// trigger_turn_auto 未关闭）。
	TriggerTurnDrain bool
	// TriggerTurnRunMeta 为 drain 提交的新 turn 构造 RunMeta。宿主复用
	// subagent_followup 的 child-session RunMeta 重建口径
	// (toolbroker.SpawnAgentRunMetaFromContext)；nil 表示提交空 RunMeta。
	TriggerTurnRunMeta func(ctx context.Context, session *Session) *team.RunMeta
	// PlanStore overrides the plan artifact archive store (index + review-round
	// snapshots). nil uses the process-wide default ($HOME/.aicli/plans or
	// AICLI_PLANS_DIR).
	PlanStore *planstore.Store
	// TurnDigestSink records a bounded turn digest at the terminal
	// assistant_message boundary. It must never run an LLM or block the turn.
	TurnDigestSink TurnDigestSink
	// DirectClose is the recipient-owned durable close intent hook used before
	// cancelling a required direct child and after its terminal is verified.
	DirectClose *DirectCloseHooks
}

// SessionActor serializes session commands and manages execution state.
type SessionActor struct {
	id           string
	agent        *agent.Agent
	llmRuntime   *llm.LLMRuntime
	loopConfig   *agent.LoopReActConfig
	sessionStore SessionStorage
	stateStore   RuntimeStateStore
	eventStore   EventStore
	eventBus     *runtimeevents.Bus
	// §4.8：审批记忆 store（session 内存 + project durable），由
	// permissionGrantStores 惰性创建并接到权限引擎。
	grantsOnce    sync.Once
	sessionGrants *runtimepolicy.MemoryGrantStore
	projectGrants runtimepolicy.GrantStore
	// externalDirEngine identifies our run-bound admission callback; custom
	// host callbacks remain host-owned. Rebinding happens before tools run.
	externalDirEngine *runtimepolicy.Engine
	// replayedReceipts 记录本次进程内已从回执库回放并消费掉的 tool_call_id：
	// 回执在消费后被删除是既有语义（避免陈旧结果被再次回放），因此终局补回执
	// 时必须跳过这些调用，不能把已消费的回执重新写成"待回放"状态。
	replayedReceiptsMu sync.Mutex
	replayedReceipts   map[string]struct{}
	prepareRun         func(context.Context, *Session, bool) error
	persistHook        func(context.Context, *Session) (*Session, error)
	ensureSession      func(context.Context, string) error
	// sessionHealMu guards ensureSession single-flight and negative caching.
	sessionHealMu           sync.Mutex
	sessionHealBlockedUntil time.Time
	recoverStale            bool
	// terminalGuard 解析自 SessionActorConfig.ApprovalTerminalGuard，默认 true
	// （见该字段注释）。
	terminalGuard bool
	// triggerTurnDrain / 限流状态实现 P0-3b：run 结束后消费 trigger_turn
	// mailbox 指令。triggerTurnMu 保护 lastAutoAt/consecutive 与 dropped 去重。
	triggerTurnDrain   bool
	triggerTurnRunMeta func(ctx context.Context, session *Session) *team.RunMeta
	// planStore archives plan artifacts (index + review-round snapshots); nil
	// falls back to the process-wide default store.
	planStore *planstore.Store
	// planReviewHash deduplicates run-end plan-review announcements per plan
	// revision (see maybeAnnouncePlanReview).
	planReviewHash            atomic.Value
	triggerTurnDrainInFlight  atomic.Bool
	triggerTurnMu             sync.Mutex
	triggerTurnLastAutoAt     time.Time
	triggerTurnConsecutive    int
	triggerTurnLastDroppedAt  time.Time
	triggerTurnLastDroppedKey string
	// runStallTimeout / onRunStalled mirror SessionActorConfig; see there.
	runStallTimeout   time.Duration
	onRunStalled      func(turnID string)
	onRunFinished     func()
	mailboxTurnGate   func(context.Context, string) (func(), error)
	mailboxLease      func(context.Context) error
	mailboxBudget     mailboxWakeBudget
	mailboxWakeMu     sync.Mutex
	mailboxWakeCh     chan struct{}
	instructionWakeCh chan struct{}
	onProgress        func(kind string)
	onBudgetProgress  func(state agent.TurnBudgetState)
	runSequence       atomic.Uint64
	// checkpointInterval / lastCheckpointAt 实现长 turn 中途落库的节流，
	// 语义见 SessionActorConfig.CheckpointInterval。
	checkpointInterval time.Duration
	lastCheckpointAt   atomic.Int64
	turnDigestSink     TurnDigestSink
	directClose        *DirectCloseHooks

	cmdCh chan Command
	stop  chan struct{}
	done  chan struct{}

	startOnce  sync.Once
	stopOnce   sync.Once
	onStop     func()
	onStopOnce sync.Once

	mu        sync.RWMutex
	state     *RuntimeState
	activeRun *sessionRunControl
	// terminalRun retains a released owner's dispatch barrier. activeRun can be
	// nil while its terminal event is still being persisted/projected.
	terminalRun    *sessionRunControl
	leaseLost      atomic.Bool
	closeRequested atomic.Bool
	// pendingStopReason 是下一次"宿主停 actor"（StopAsync/StopContext → cancelActive）
	// 的原因标签，由 SetNextStopReason 登记、cancelActive 消费。事故复盘（本地实测）：
	// 运行时刷新硬停 actor 时 session_end 只能给出裸 "actor_stop + context canceled"，
	// 现场无法定位是谁停的；带上原因后 payload.cancel_reason 可直接指认调用点。
	pendingStopReason string

	runLifecycleMu   sync.Mutex
	statePersistMu   sync.Mutex
	sessionPersistMu sync.Mutex

	waiterMu        sync.Mutex
	approvalWaiters map[string]chan runtimepolicy.ApprovalResponse
	questionWaiters map[string]chan questionWaiterReply
	// lastApprovalOutcome is guarded by waiterMu.
	lastApprovalOutcome approvalOutcome
	// pendingLiveUserInput stores steered messages not yet consumed at a model
	// request boundary. If the current run finishes first, the next run consumes
	// them on its first request instead of losing the user's input.
	// Guarded by mu, including the claim/restore transition at a model boundary.
	pendingLiveUserInput           []string
	pendingLiveUserInputGeneration uint64
	activeRunWG                    sync.WaitGroup
}

// NewSessionActor creates a new session actor.
func NewSessionActor(sessionID string, cfg SessionActorConfig) (*SessionActor, error) {
	sessionID = NormalizeSessionID(sessionID)
	if sessionID == "" {
		return nil, fmt.Errorf("session id is required")
	}
	if cfg.Agent == nil {
		return nil, fmt.Errorf("agent is required")
	}
	bus := cfg.EventBus
	if bus == nil {
		bus = cfg.Agent.GetEventBus()
		if bus == nil {
			bus = runtimeevents.NewBus()
		}
	}
	loopConfig := cfg.LoopConfig
	if loopConfig == nil && cfg.Agent != nil {
		if agentConfig := cfg.Agent.GetConfig(); agentConfig != nil {
			loopConfig = &agent.LoopReActConfig{
				MaxSteps:             agent.NormalizeMaxSteps(agentConfig.MaxSteps),
				MaxToolCalls:         agentConfig.MaxToolCalls,
				MaxRunDuration:       agentConfig.MaxRunDuration,
				MaxExplorationSteps:  agentConfig.MaxExplorationSteps,
				MaxRepeatedToolCalls: agentConfig.MaxRepeatedToolCalls,
				MaxRepeatedPollCalls: agentConfig.MaxRepeatedPollCalls,
				EnableThought:        true,
				EnableToolCalls:      true,
				EnableParallelTools:  true,
				MaxParallelToolCalls: 4,
				Temperature:          agentConfig.Temperature,
			}
		}
	}
	actor := &SessionActor{
		id:                 sessionID,
		agent:              cfg.Agent,
		llmRuntime:         cfg.LLMRuntime,
		loopConfig:         loopConfig,
		sessionStore:       cfg.SessionStore,
		stateStore:         cfg.StateStore,
		eventStore:         cfg.EventStore,
		eventBus:           bus,
		prepareRun:         cfg.PrepareRun,
		persistHook:        cfg.PersistHook,
		ensureSession:      cfg.EnsureSession,
		recoverStale:       cfg.RecoverStale,
		terminalGuard:      cfg.ApprovalTerminalGuard == nil || *cfg.ApprovalTerminalGuard,
		triggerTurnDrain:   cfg.TriggerTurnDrain,
		triggerTurnRunMeta: cfg.TriggerTurnRunMeta,
		planStore:          cfg.PlanStore,
		onStop:             cfg.OnStop,
		runStallTimeout:    cfg.RunStallTimeout,
		onRunStalled:       cfg.OnRunStalled,
		onRunFinished:      cfg.OnRunFinished,
		mailboxTurnGate:    cfg.MailboxTurnGate,
		mailboxLease:       cfg.MailboxLease,
		mailboxWakeCh:      make(chan struct{}, 1),
		onProgress:         cfg.OnProgress,
		onBudgetProgress:   cfg.OnBudgetProgress,
		directClose:        cfg.DirectClose,
		checkpointInterval: resolveSessionCheckpointInterval(cfg.CheckpointInterval),
		turnDigestSink:     cfg.TurnDigestSink,
		cmdCh:              make(chan Command, 32),
		stop:               make(chan struct{}),
		done:               make(chan struct{}),
		approvalWaiters:    make(map[string]chan runtimepolicy.ApprovalResponse),
		questionWaiters:    make(map[string]chan questionWaiterReply),
	}
	if err := actor.loadState(context.Background()); err != nil {
		return nil, err
	}
	actor.configureRuntime()
	if actor.state.WatchingMailbox() {
		actor.Start()
	}
	return actor, nil
}

// Start launches the actor goroutine.
func (a *SessionActor) Start() {
	if a == nil {
		return
	}
	a.ensureMailboxWakeChannel()
	a.startOnce.Do(func() {
		go a.run()
		a.watchWaitingMailbox()
		go a.watchInstructions()
	})
}

// Stop terminates the actor loop and waits for it to exit.
func (a *SessionActor) Stop() {
	_ = a.StopContext(context.Background())
}

// StopAsync begins stopping the actor loop without waiting for it to exit.
// The stop signal is delivered and any in-flight run is cancelled via its run
// context; the actor loop then finishes in the background as soon as the run
// goroutines return.
//
// Use StopAsync instead of Stop/StopContext from code that executes on the
// actor's own run goroutine (e.g. a tool call that closes the current
// session): waiting for a.done there would deadlock, because the actor loop
// only exits after every run goroutine — including the caller — returns.
func (a *SessionActor) StopAsync() {
	if a == nil {
		return
	}
	a.Start()
	a.stopOnce.Do(func() {
		close(a.stop)
		a.cancelActive()
	})
}

// StopContext terminates the actor loop, waiting at most until ctx expires.
// The actor keeps stopping in the background after a timeout so leases and
// stop hooks are still released once the in-flight command returns.
func (a *SessionActor) StopContext(ctx context.Context) error {
	if a == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.StopAsync()
	select {
	case <-a.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// IsStopped reports whether the actor has begun stopping or its command loop
// has already exited.
func (a *SessionActor) IsStopped() bool {
	if a == nil {
		return true
	}
	select {
	case <-a.stop:
		return true
	default:
	}
	select {
	case <-a.done:
		return true
	default:
		return false
	}
}

// MarkLeaseLost fences durable writes and cancels the active run. The lease
// handle watcher calls this when renewal stops without an explicit Release.
func (a *SessionActor) MarkLeaseLost(err error) {
	if a == nil {
		return
	}
	a.leaseLost.Store(true)
	a.mu.Lock()
	run := a.activeRun
	var cancel context.CancelFunc
	var cancelCause context.CancelCauseFunc
	if run != nil {
		cancel = run.cancel
		cancelCause = run.cancelCause
		run.cancel = nil
		run.cancelCause = nil
	}
	a.mu.Unlock()
	if run == nil {
		return
	}
	reason := "lease_lost"
	if err != nil && strings.TrimSpace(err.Error()) != "" {
		reason += ": " + strings.TrimSpace(err.Error())
	}
	run.setStopReason(reason)
	cancelSessionRunCause(cancelCause, cancel, runCancelCauseLeaseLost)
}

// ClearLeaseLost is called after a fresh lease is acquired for the next run.
func (a *SessionActor) ClearLeaseLost() {
	if a != nil {
		a.leaseLost.Store(false)
	}
}

// LeaseLost reports whether durable writes are currently fenced by a lost
// session lease.
func (a *SessionActor) LeaseLost() bool {
	return a != nil && a.leaseLost.Load()
}

func (a *SessionActor) runStopHook() {
	if a == nil {
		return
	}
	a.onStopOnce.Do(func() {
		if a.llmRuntime != nil {
			a.llmRuntime.Responses.CloseThread(a.id)
		}
		if a.agent != nil {
			_ = a.agent.Close()
		}
		if a.onStop != nil {
			a.onStop()
		}
	})
}

// UsesAgent reports whether the actor currently owns the exact agent pointer.
// Host executors use it to avoid closing a freshly prepared agent when an
// existing actor for the same session already owns the original instance (or,
// conversely, to release a duplicate prepared agent).
func (a *SessionActor) UsesAgent(agentRef *agent.Agent) bool {
	return a != nil && a.agent != nil && a.agent == agentRef
}

// SubmitPromptOption configures a SubmitPrompt call.
type SubmitPromptOption struct {
	ImagePaths       []string
	ImageArtifactDir string
	RouteOverride    *RunRouteOverride
	// TurnSystemMessages 是本回合一次性 system 注入（如 /skill 的 ProgramGuide），
	// 只进入本次 run 的请求历史，不写入会话持久历史。
	TurnSystemMessages []runtimetypes.Message
	// ReplaceHistory is an atomic request-history replacement. It is used by the
	// Web multi-message replay contract: the request history is authoritative
	// and the prompt is appended as the new user turn under the same lease.
	ReplaceHistory []runtimetypes.Message
	PromptPrefix   []runtimetypes.Message
	// TurnPinnedTools 是本回合一次性工具叠加通道（skill tools-pin 已废除，
	// /skill 不再填充；通道保留给未来经评审的回合级注入需求），
	// 在稳定工具面冻结之后附加，不写回会话级稳定工具面。
	TurnPinnedTools []runtimetypes.ToolDefinition
	// TriggerTurnAuto marks a prompt submitted by the trigger_turn drain, so
	// the loop guard can tell automatic turns from explicit ones (P0-3b).
	TriggerTurnAuto    bool
	mailboxInstruction *team.MailMessage
	// TurnIDSelected receives the actor-authoritative turn identity after
	// suspension lookup and before the prompt is loaded or persisted.
	TurnIDSelected func(string)
	// RetryInputID replays only the last failed CLI submission in a fresh episode.
	RetryInputID string
}

// turnInjection carries one-shot per-turn injections for a single prompt run.
// It must never be persisted or reused by a later turn.
type turnInjection struct {
	systemMessages []runtimetypes.Message
	pinnedTools    []runtimetypes.ToolDefinition
}

// SubmitPrompt submits a prompt and waits for the result.
func (a *SessionActor) SubmitPrompt(ctx context.Context, prompt string, runMeta *team.RunMeta, opts ...SubmitPromptOption) (*agent.Result, error) {
	if a == nil {
		return nil, fmt.Errorf("session actor is nil")
	}
	a.Start()
	reply := make(chan SubmitResult, 1)
	var opt SubmitPromptOption
	if len(opts) > 0 {
		opt = opts[0]
	}
	cmd := SubmitPrompt{
		Ctx:                ctx,
		Prompt:             prompt,
		ImagePaths:         opt.ImagePaths,
		ImageArtifactDir:   opt.ImageArtifactDir,
		RunMeta:            runMeta.Clone(),
		RouteOverride:      opt.RouteOverride.Clone(),
		TurnSystemMessages: cloneRuntimeMessages(opt.TurnSystemMessages),
		ReplaceHistory:     cloneRuntimeMessages(opt.ReplaceHistory),
		PromptPrefix:       cloneRuntimeMessages(opt.PromptPrefix),
		TurnPinnedTools:    cloneRuntimeToolDefinitions(opt.TurnPinnedTools),
		TriggerTurnAuto:    opt.TriggerTurnAuto,
		TurnIDSelected:     opt.TurnIDSelected,
		RetryInputID:       opt.RetryInputID,
		Reply:              reply,
	}
	if err := a.send(ctx, cmd); err != nil {
		return nil, err
	}
	select {
	case res := <-reply:
		return res.Result, res.Err
	case <-a.done:
		return nil, ErrSessionActorStopped
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Continue resumes execution without appending a new visible user prompt.
func (a *SessionActor) Continue(ctx context.Context, runMeta *team.RunMeta, opts ...ContinueOption) (*agent.Result, error) {
	if a == nil {
		return nil, fmt.Errorf("session actor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	continuation := mergeContinueOptions(opts)
	a.Start()
	reply := make(chan SubmitResult, 1)
	cmd := ContinueSession{
		Ctx:                  ctx,
		ContinuationPrompt:   continuation.ContinuationPrompt,
		ContinuationMetadata: cloneRuntimeInterfaceMap(continuation.ContinuationMetadata),
		StripMetadataKeys:    append([]string(nil), continuation.StripMetadataKeys...),
		RunMeta:              runMeta.Clone(),
		Reply:                reply,
	}
	if err := a.send(ctx, cmd); err != nil {
		return nil, err
	}
	select {
	case res := <-reply:
		return res.Result, res.Err
	case <-a.done:
		return nil, ErrSessionActorStopped
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ContinueAsync submits a hidden continuation and returns once the command is
// accepted. The run's result is intentionally not awaited; callers observe
// session_end like any other background turn. The buffered reply prevents the
// actor goroutine from blocking on a caller that has already moved on.
func (a *SessionActor) ContinueAsync(ctx context.Context, runMeta *team.RunMeta, opts ...ContinueOption) error {
	if a == nil {
		return fmt.Errorf("session actor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	continuation := mergeContinueOptions(opts)
	a.Start()
	reply := make(chan SubmitResult, 1)
	if continuation.mailbox != nil {
		reply = continuation.mailbox.reply
	}
	cmd := ContinueSession{
		mailbox:              continuation.mailbox,
		Ctx:                  ctx,
		ContinuationPrompt:   continuation.ContinuationPrompt,
		ContinuationMetadata: cloneRuntimeInterfaceMap(continuation.ContinuationMetadata),
		StripMetadataKeys:    append([]string(nil), continuation.StripMetadataKeys...),
		RunMeta:              runMeta.Clone(),
		Reply:                reply,
	}
	return a.send(ctx, cmd)
}

// ContinueAsyncWithReceipt submits a hidden continuation and waits only for the
// actor's durable admission result. The returned channel carries the eventual
// model-run result, but a nil method error means only that the continuation
// crossed the actor admission boundary; it is not a terminal result.
//
// This is intentionally separate from ContinueAsync. Supervisor/wake callers
// must distinguish "command queued" from "parent accepted the run", while
// ordinary fire-and-forget callers should retain the old non-blocking API.
func (a *SessionActor) ContinueAsyncWithReceipt(ctx context.Context, runMeta *team.RunMeta, opts ...ContinueOption) (<-chan SubmitResult, error) {
	if a == nil {
		return nil, fmt.Errorf("session actor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	continuation := mergeContinueOptions(opts)
	a.Start()
	reply := make(chan SubmitResult, 1)
	accepted := make(chan error, 1)
	cmd := ContinueSession{
		mailbox:              continuation.mailbox,
		Ctx:                  ctx,
		RunCtx:               context.WithoutCancel(ctx),
		ContinuationPrompt:   continuation.ContinuationPrompt,
		ContinuationMetadata: cloneRuntimeInterfaceMap(continuation.ContinuationMetadata),
		StripMetadataKeys:    append([]string(nil), continuation.StripMetadataKeys...),
		RunMeta:              runMeta.Clone(),
		Reply:                reply,
		Accepted:             accepted,
	}
	if err := a.send(ctx, cmd); err != nil {
		return nil, err
	}
	select {
	case err := <-accepted:
		if err != nil {
			return nil, err
		}
		return reply, nil
	case <-a.done:
		select {
		case err := <-accepted:
			if err != nil {
				return nil, err
			}
			return reply, nil
		default:
			return nil, ErrSessionActorStopped
		}
	case <-ctx.Done():
		// The command may already have crossed the actor boundary. Do not
		// manufacture a failed delivery receipt from caller cancellation; the
		// actor's explicit acceptance channel is authoritative.
		select {
		case err := <-accepted:
			if err != nil {
				return nil, err
			}
			return reply, nil
		default:
			return nil, ctx.Err()
		}
	}
}

// SubmitPromptAsync submits a prompt without waiting for the final result.
func (a *SessionActor) SubmitPromptAsync(ctx context.Context, prompt string, runMeta *team.RunMeta, opts ...SubmitPromptOption) error {
	return a.submitPromptAsync(ctx, ctx, nil, prompt, runMeta, opts...)
}

// SubmitPromptAsyncWithReceipt submits a prompt and waits until it is present in
// the persisted session history and the actor has claimed the run state. The
// returned channel reports the eventual model-run result; a nil method error is
// only a durable prompt-delivery receipt, never a turn-finalization signal.
func (a *SessionActor) SubmitPromptAsyncWithReceipt(ctx context.Context, prompt string, runMeta *team.RunMeta, opts ...SubmitPromptOption) (<-chan SubmitResult, error) {
	return a.SubmitBackgroundPromptWithReceipt(ctx, ctx, prompt, runMeta, opts...)
}

// SubmitBackgroundPromptWithReceipt separates a short delivery attempt from the
// execution it hands to the actor. Admission still uses ctx, including durable
// history/state writes. After acceptance only runCtx, actor Interrupt/Stop and
// the run's own limits can cancel execution. The host owns runCtx's cleanup
// until the returned result channel completes, even on post-acceptance errors.
func (a *SessionActor) SubmitBackgroundPromptWithReceipt(ctx, runCtx context.Context, prompt string, runMeta *team.RunMeta, opts ...SubmitPromptOption) (<-chan SubmitResult, error) {
	if a == nil {
		return nil, fmt.Errorf("session actor is nil")
	}
	if a.sessionStore == nil {
		return nil, fmt.Errorf("chat: durable prompt receipt requires a session store")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.Start()
	reply := make(chan SubmitResult, 1)
	accepted := make(chan error, 1)
	var opt SubmitPromptOption
	if len(opts) > 0 {
		opt = opts[0]
	}
	cmd := SubmitPrompt{
		Ctx:                ctx,
		RunCtx:             runCtx,
		Prompt:             prompt,
		ImagePaths:         opt.ImagePaths,
		ImageArtifactDir:   opt.ImageArtifactDir,
		RunMeta:            runMeta.Clone(),
		RouteOverride:      opt.RouteOverride.Clone(),
		TurnSystemMessages: cloneRuntimeMessages(opt.TurnSystemMessages),
		ReplaceHistory:     cloneRuntimeMessages(opt.ReplaceHistory),
		PromptPrefix:       cloneRuntimeMessages(opt.PromptPrefix),
		TurnPinnedTools:    cloneRuntimeToolDefinitions(opt.TurnPinnedTools),
		TriggerTurnAuto:    opt.TriggerTurnAuto,
		mailboxInstruction: opt.mailboxInstruction,
		Accepted:           accepted,
		Reply:              reply,
	}
	if err := a.send(ctx, cmd); err != nil {
		return nil, err
	}
	// Once the command is queued, wait for the actor's explicit acknowledgement
	// rather than returning on ctx cancellation: the prompt may already have
	// crossed the persistence boundary and a caller retry could duplicate it.
	select {
	case err := <-accepted:
		if err != nil {
			return nil, err
		}
		return reply, nil
	case <-a.done:
		select {
		case err := <-accepted:
			if err != nil {
				return nil, err
			}
			return reply, nil
		default:
			return nil, ErrSessionActorStopped
		}
	}
}

func (a *SessionActor) submitPromptAsync(submitCtx, runCtx context.Context, release func(), prompt string, runMeta *team.RunMeta, opts ...SubmitPromptOption) error {
	if release == nil {
		release = func() {}
	}
	if a == nil {
		release()
		return fmt.Errorf("session actor is nil")
	}
	a.Start()
	reply := make(chan SubmitResult, 1)
	var opt SubmitPromptOption
	if len(opts) > 0 {
		opt = opts[0]
	}
	cmd := SubmitPrompt{
		Ctx:                runCtx,
		Prompt:             prompt,
		ImagePaths:         opt.ImagePaths,
		ImageArtifactDir:   opt.ImageArtifactDir,
		RunMeta:            runMeta.Clone(),
		RouteOverride:      opt.RouteOverride.Clone(),
		TurnSystemMessages: cloneRuntimeMessages(opt.TurnSystemMessages),
		TurnPinnedTools:    cloneRuntimeToolDefinitions(opt.TurnPinnedTools),
		TriggerTurnAuto:    opt.TriggerTurnAuto,
		Reply:              reply,
	}
	if err := a.send(submitCtx, cmd); err != nil {
		release()
		return err
	}
	go func() {
		defer release()
		select {
		case <-reply:
		case <-a.done:
		}
	}()
	return nil
}

// ApproveTool resolves a pending approval request.
func (a *SessionActor) ApproveTool(ctx context.Context, requestID string, allow bool) error {
	return a.ApproveToolWithArgs(ctx, requestID, allow, nil)
}

// ApproveToolWithArgs resolves a pending approval request with optional patched args.
func (a *SessionActor) ApproveToolWithArgs(ctx context.Context, requestID string, allow bool, patchedArgs json.RawMessage) error {
	return a.ApproveToolWithDecision(ctx, requestID, ApproveToolDecision{Allow: allow, PatchedArgs: patchedArgs})
}

// ApproveToolDecision is the §4.8-capable form of an approval resolution:
// patched args plus the remember scope / feedback carried by host UIs. An
// unknown remember scope is coerced to once (never durable) rather than
// rejected, so a fuzzy host cannot widen a grant by typo.
type ApproveToolDecision struct {
	Allow           bool
	PatchedArgs     json.RawMessage
	RememberScope   string
	RememberPattern string
	Feedback        string
}

// NormalizedRememberScope returns one of once|session|project; unknown values
// collapse to once.
func (d ApproveToolDecision) NormalizedRememberScope() string {
	switch strings.ToLower(strings.TrimSpace(d.RememberScope)) {
	case runtimepolicy.RememberScopeSession:
		return runtimepolicy.RememberScopeSession
	case runtimepolicy.RememberScopeProject:
		return runtimepolicy.RememberScopeProject
	default:
		return runtimepolicy.RememberScopeOnce
	}
}

// ApproveToolWithDecision resolves a pending approval request with the full
// decision payload (§4.8).
func (a *SessionActor) ApproveToolWithDecision(ctx context.Context, requestID string, decision ApproveToolDecision) error {
	if a == nil {
		return fmt.Errorf("session actor is nil")
	}
	a.Start()
	reply := make(chan error, 1)
	cmd := ApproveTool{
		Ctx:       ctx,
		RequestID: requestID,
		Allow:     decision.Allow,
		PatchedArgs: func() json.RawMessage {
			if len(decision.PatchedArgs) == 0 {
				return nil
			}
			return append(json.RawMessage(nil), decision.PatchedArgs...)
		}(),
		RememberScope:   strings.TrimSpace(decision.RememberScope),
		RememberPattern: strings.TrimSpace(decision.RememberPattern),
		Feedback:        strings.TrimSpace(decision.Feedback),
		Reply:           reply,
	}
	if err := a.send(ctx, cmd); err != nil {
		return err
	}
	select {
	case err := <-reply:
		return err
	case <-a.done:
		return ErrSessionActorStopped
	case <-ctx.Done():
		return ctx.Err()
	}
}

// AnswerQuestion resolves a pending question request.
func (a *SessionActor) AnswerQuestion(ctx context.Context, questionID, answer string) error {
	if a == nil {
		return fmt.Errorf("session actor is nil")
	}
	a.Start()
	reply := make(chan error, 1)
	cmd := AnswerQuestion{
		Ctx:        ctx,
		QuestionID: questionID,
		Answer:     answer,
		Reply:      reply,
	}
	if err := a.send(ctx, cmd); err != nil {
		return err
	}
	select {
	case err := <-reply:
		return err
	case <-a.done:
		return ErrSessionActorStopped
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RetirePendingInteraction closes a parked approval/tool/question without
// resuming the run. It is the host close/cancel escape hatch: the durable
// parent notification is resolved and the decision outcome is recorded.
func (a *SessionActor) RetirePendingInteraction(ctx context.Context, reason string) (bool, error) {
	if a == nil {
		return false, fmt.Errorf("session actor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.Start()
	reply := make(chan retirePendingInteractionResult, 1)
	cmd := RetirePendingInteraction{Ctx: ctx, Reason: reason, Reply: reply}
	if err := a.send(ctx, cmd); err != nil {
		return false, err
	}
	select {
	case result := <-reply:
		return result.canceledTurn, result.err
	case <-a.done:
		return false, ErrSessionActorStopped
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// FailQuestion fails a parked ask_user_question with cause instead of
// fabricating an answer. It is the fail-closed escape hatch for hosts that
// cannot produce a real answer (non-interactive runs without a question
// panel, dismissed client panels): the tool call ends with an error so the
// model never receives an invented empty answer.
func (a *SessionActor) FailQuestion(ctx context.Context, questionID string, cause error) error {
	if a == nil {
		return fmt.Errorf("session actor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.Start()
	reply := make(chan error, 1)
	cmd := FailQuestion{
		Ctx:        ctx,
		QuestionID: questionID,
		Cause:      cause,
		Reply:      reply,
	}
	if err := a.send(ctx, cmd); err != nil {
		return err
	}
	select {
	case err := <-reply:
		return err
	case <-a.done:
		return ErrSessionActorStopped
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Interrupt cancels an active execution.
func (a *SessionActor) Interrupt(ctx context.Context) error {
	_, err := a.InterruptTurnWithOutcome(ctx, "")
	return err
}

// InterruptWithOutcome cancels an active execution and reports whether a
// durable parked turn was abandoned instead (or as well). A parked turn has no
// run, so the public stop path must not equate "no active run" with "nothing
// happened".
func (a *SessionActor) InterruptWithOutcome(ctx context.Context) (InterruptOutcome, error) {
	return a.InterruptTurnWithOutcome(ctx, "")
}

// InterruptTurnWithOutcome is the target-aware form of InterruptWithOutcome.
// A non-empty turnID is checked inside the actor command loop against both the
// active run and the durable parked turn. The actor performs no cancellation or
// abandon when the target matches neither.
func (a *SessionActor) InterruptTurnWithOutcome(ctx context.Context, turnID string) (InterruptOutcome, error) {
	if a == nil {
		return InterruptOutcome{}, fmt.Errorf("session actor is nil")
	}
	a.Start()
	reply := make(chan InterruptOutcome, 1)
	cmd := Interrupt{Ctx: ctx, TurnID: strings.TrimSpace(turnID), Reply: reply}
	if err := a.send(ctx, cmd); err != nil {
		return InterruptOutcome{}, err
	}
	select {
	case outcome := <-reply:
		return outcome, nil
	case <-a.done:
		return InterruptOutcome{}, ErrSessionActorStopped
	case <-ctx.Done():
		return InterruptOutcome{}, ctx.Err()
	}
}

// RewindTo requests a rewind to a checkpoint.
func (a *SessionActor) RewindTo(ctx context.Context, checkpointID, mode string) error {
	_, err := a.Rewind(ctx, checkpointID, mode)
	return err
}

// Rewind requests a rewind to a checkpoint and returns the restore result.
func (a *SessionActor) Rewind(ctx context.Context, checkpointID, mode string) (*checkpoint.RestoreResult, error) {
	if a == nil {
		return nil, fmt.Errorf("session actor is nil")
	}
	a.Start()
	reply := make(chan RewindResult, 1)
	cmd := RewindTo{Ctx: ctx, CheckpointID: checkpointID, Mode: mode, Reply: reply}
	if err := a.send(ctx, cmd); err != nil {
		return nil, err
	}
	select {
	case res := <-reply:
		return res.Result, res.Err
	case <-a.done:
		return nil, ErrSessionActorStopped
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Compact triggers a manual session compaction and returns the compaction result.
func (a *SessionActor) Compact(ctx context.Context, mode string) (*compactruntime.Result, compactruntime.Status, error) {
	if a == nil {
		return nil, compactruntime.Status{}, fmt.Errorf("session actor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.Start()
	reply := make(chan CompactResult, 1)
	cmd := CompactSession{
		Ctx:   ctx,
		Mode:  mode,
		Reply: reply,
	}
	if err := a.send(ctx, cmd); err != nil {
		return nil, compactruntime.Status{}, err
	}
	select {
	case res := <-reply:
		return res.Result, res.Status, res.Err
	case <-a.done:
		return nil, compactruntime.Status{}, ErrSessionActorStopped
	case <-ctx.Done():
		return nil, compactruntime.Status{}, ctx.Err()
	}
}

// PreviewCheckpoint returns a checkpoint restore preview without applying it.
func (a *SessionActor) PreviewCheckpoint(ctx context.Context, checkpointID, mode string) (*checkpoint.RestoreResult, error) {
	if a == nil {
		return nil, fmt.Errorf("session actor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	checkpointID = strings.TrimSpace(checkpointID)
	if checkpointID == "" {
		return nil, fmt.Errorf("checkpoint id is required")
	}
	checkpointMgr := a.agent.GetCheckpointRestoreManager()
	if checkpointMgr == nil {
		return nil, fmt.Errorf("checkpoint manager is not configured")
	}
	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = string(checkpoint.RestoreCode)
	}
	return checkpointMgr.Restore(ctx, checkpoint.RestoreRequest{
		SessionID:    a.id,
		CheckpointID: checkpointID,
		Mode:         checkpoint.RestoreMode(mode),
		PreviewOnly:  true,
	})
}

// ListCheckpoints returns checkpoints associated with this session.
func (a *SessionActor) ListCheckpoints(ctx context.Context, limit, offset int) ([]artifact.Checkpoint, error) {
	if a == nil {
		return nil, fmt.Errorf("session actor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	store := a.agent.GetArtifactStore()
	if store == nil {
		return nil, fmt.Errorf("artifact store is not configured")
	}
	return store.ListCheckpoints(ctx, a.id, limit, offset)
}

// GetCheckpointFiles returns file metadata for a checkpoint.
func (a *SessionActor) GetCheckpointFiles(ctx context.Context, checkpointID string) ([]artifact.CheckpointFile, error) {
	if a == nil {
		return nil, fmt.Errorf("session actor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	checkpointID = strings.TrimSpace(checkpointID)
	if checkpointID == "" {
		return nil, fmt.Errorf("checkpoint id is required")
	}
	store := a.agent.GetArtifactStore()
	if store == nil {
		return nil, fmt.Errorf("artifact store is not configured")
	}
	checkpoint, err := store.GetCheckpoint(ctx, checkpointID)
	if err != nil {
		return nil, err
	}
	if checkpoint == nil {
		return nil, fmt.Errorf("checkpoint not found: %s", checkpointID)
	}
	if strings.TrimSpace(checkpoint.SessionID) != "" && strings.TrimSpace(checkpoint.SessionID) != strings.TrimSpace(a.id) {
		return nil, fmt.Errorf("checkpoint does not belong to session")
	}
	return store.GetCheckpointFiles(ctx, checkpointID)
}

// EnableStreaming 在运行中开启此会话的流式输出，使 LLM 增量事件
// （assistant_delta / reasoning_delta）实时推送到 EventBus。幂等。
func (a *SessionActor) EnableStreaming() {
	if a == nil {
		return
	}
	if a.agent != nil {
		a.agent.EnableStreaming()
	}
}

// DisableStreaming 与 EnableStreaming 对称：运行中关闭此会话的流式输出，
// 后续 LLM 调用回到一次性非流式响应。幂等。
func (a *SessionActor) DisableStreaming() {
	if a == nil {
		return
	}
	if a.agent != nil {
		a.agent.DisableStreaming()
	}
}

// DeliverMailboxMessage notifies the actor of a mailbox message.
func (a *SessionActor) DeliverMailboxMessage(ctx context.Context, message team.MailMessage) error {
	if a == nil {
		return fmt.Errorf("session actor is nil")
	}
	a.Start()
	reply := make(chan error, 1)
	cmd := DeliverMailboxMessage{Ctx: ctx, Message: message, Reply: reply}
	if err := a.send(ctx, cmd); err != nil {
		return err
	}
	select {
	case err := <-reply:
		return err
	case <-a.done:
		return ErrSessionActorStopped
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SubscribeEvents wires a channel to the actor's event bus.
func (a *SessionActor) SubscribeEvents(ctx context.Context, eventType string, ch chan runtimeevents.Event) error {
	if a == nil {
		return fmt.Errorf("session actor is nil")
	}
	a.Start()
	reply := make(chan error, 1)
	cmd := SubscribeEvents{Ctx: ctx, EventType: eventType, Ch: ch, Reply: reply}
	if err := a.send(ctx, cmd); err != nil {
		return err
	}
	select {
	case err := <-reply:
		return err
	case <-a.done:
		return ErrSessionActorStopped
	case <-ctx.Done():
		return ctx.Err()
	}
}

// State returns the current runtime state snapshot.
func (a *SessionActor) State() *RuntimeState {
	return a.cloneState(true, true)
}

// StateForInspection returns a defensive state snapshot without large tool
// surfaces or replayed tool-result bytes.
func (a *SessionActor) StateForInspection() *RuntimeState {
	return a.cloneState(false, false)
}

// AgentName returns the name of the agent backing this actor. It is used by
// host adapters that need to preserve their public response metadata when a
// request is executed through the durable actor core.
func (a *SessionActor) AgentName() string {
	if a == nil {
		return ""
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.agent == nil {
		return ""
	}
	return strings.TrimSpace(a.agent.GetConfig().Name)
}

// ToolExecutionPolicy exposes the actor's effective tool policy for host-side
// preflight. Callers must treat it as read-only. The policy is the same object
// the running agent enforces, so spawn/catalog checks inherit the main agent's
// actual boundaries instead of reconstructing a separate policy.
func (a *SessionActor) ToolExecutionPolicy() *runtimepolicy.ToolExecutionPolicy {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.agent == nil {
		return nil
	}
	return a.agent.GetToolExecutionPolicy()
}

// StableToolSurfaceForInspection returns a defensive copy of the session's
// frozen tool surface without cloning the rest of the runtime state. It returns
// nil when no turn has frozen a surface yet.
func (a *SessionActor) StableToolSurfaceForInspection() []runtimetypes.ToolDefinition {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.state == nil || !a.state.StableToolSurfaceSet || len(a.state.StableToolSurface) == 0 {
		return nil
	}
	return cloneRuntimeToolDefinitions(a.state.StableToolSurface)
}

// MemoryToolStatus reports only this live actor's observations, never a
// restored tool prefix masquerading as an actual serialized request.
func (a *SessionActor) MemoryToolStatus() agent.MemoryToolStatus {
	a.mu.RLock()
	apiAgent := a.agent
	a.mu.RUnlock()
	return apiAgent.MemoryToolStatus(a.id)
}

// ToolCatalogForInspection returns the pre-freeze candidate catalog for the
// actor's next request. It is the read-only observation counterpart to the
// frozen StableToolSurface and includes every source the request assembly
// collects (MCP + scheduler + broker + builtin).
func (a *SessionActor) ToolCatalogForInspection(ctx context.Context) []runtimetypes.ToolDefinition {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	apiAgent := a.agent
	a.mu.RUnlock()
	if apiAgent == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return apiAgent.CollectToolCatalogDefinitions(ctx)
}

func (a *SessionActor) stateWithoutToolSurfaces() *RuntimeState {
	return a.cloneState(false, true)
}

func (a *SessionActor) cloneState(includeToolSurfaces, includeToolResult bool) *RuntimeState {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.state == nil {
		return nil
	}
	return a.state.clone(includeToolSurfaces, includeToolResult)
}

// StateSummary returns the small status projection without cloning tool schemas,
// pending receipt bytes, or other large recovery payloads.
func (a *SessionActor) StateSummary() (RuntimeStateSummary, bool) {
	if a == nil {
		return RuntimeStateSummary{}, false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.state == nil {
		return RuntimeStateSummary{}, false
	}
	return a.state.Summary(), true
}

// PendingApproval returns only the approval payload required by approval UIs.
func (a *SessionActor) PendingApproval() *ApprovalRequest {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.state == nil || a.state.PendingApproval == nil {
		return nil
	}
	approval := *a.state.PendingApproval
	approval.ArgsJSON = append(json.RawMessage(nil), approval.ArgsJSON...)
	return &approval
}

// RunInFlight reports whether an in-process run currently owns this actor. A
// busy state backed by such a run converges on its own (bounded by the run
// stall watchdog); a busy state without one is the leftover of a process that
// died mid-turn and will never finish, so callers waiting for readiness must
// not treat both cases the same way.
func (a *SessionActor) RunInFlight() bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	run := a.activeRun
	if run == nil {
		return false
	}
	return !run.abandoned.Load() && !run.interrupted.Load()
}

// QueueLiveUserInput hands user messages to the currently executing run. It is
// deliberately a non-blocking side channel: the actor command loop may be busy
// waiting on the provider, while the TUI command must still be able to append
// input. Messages are retained if the run finishes before its next request.
func (a *SessionActor) QueueLiveUserInput(inputs []string) (int, error) {
	if a == nil {
		return 0, ErrLiveUserInputUnavailable
	}
	normalized := normalizeLiveUserInputStrings(inputs)
	if len(normalized) == 0 {
		return 0, nil
	}
	a.mu.Lock()
	run := a.activeRun
	if run == nil || run.abandoned.Load() || run.interrupted.Load() || run.finalizing.Load() {
		a.mu.Unlock()
		return 0, ErrLiveUserInputUnavailable
	}
	a.pendingLiveUserInput = append(a.pendingLiveUserInput, normalized...)
	a.mu.Unlock()
	return len(normalized), nil
}

// LiveUserInputCount reports messages waiting either on the active run or for
// a following run to reach its next model request.
func (a *SessionActor) LiveUserInputCount() int {
	if a == nil {
		return 0
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return len(a.pendingLiveUserInput)
}

// ClearLiveUserInput discards messages accepted by QueueLiveUserInput but not
// yet persisted by the ReAct loop. It intentionally does not alter session
// history after the loop has committed those messages.
func (a *SessionActor) ClearLiveUserInput() int {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	cleared := len(a.pendingLiveUserInput)
	a.pendingLiveUserInput = nil
	a.pendingLiveUserInputGeneration++
	return cleared
}

func normalizeLiveUserInputStrings(inputs []string) []string {
	if len(inputs) == 0 {
		return nil
	}
	normalized := make([]string, 0, len(inputs))
	for _, input := range inputs {
		if input = strings.TrimSpace(input); input != "" {
			normalized = append(normalized, input)
		}
	}
	return normalized
}

func (a *SessionActor) liveUserInputBatch(run *sessionRunControl) agent.LiveUserInputBatch {
	if a == nil || run == nil {
		return agent.LiveUserInputBatch{}
	}
	a.mu.Lock()
	owned := a.activeRun == run && !run.abandoned.Load() && !run.interrupted.Load() && !run.finalizing.Load()
	if !owned {
		a.mu.Unlock()
		return agent.LiveUserInputBatch{}
	}
	inputs := append([]string(nil), a.pendingLiveUserInput...)
	a.pendingLiveUserInput = nil
	generation := a.pendingLiveUserInputGeneration
	a.mu.Unlock()
	if len(inputs) == 0 {
		return agent.LiveUserInputBatch{}
	}
	return agent.LiveUserInputBatch{
		Inputs: inputs,
		Restore: func() {
			a.mu.Lock()
			if a.pendingLiveUserInputGeneration == generation {
				a.pendingLiveUserInput = append(inputs, a.pendingLiveUserInput...)
			}
			a.mu.Unlock()
		},
	}
}

func (a *SessionActor) run() {
	defer func() {
		// Keep the actor's terminal signal reliable even if a stop hook (or an
		// unexpected panic in the command loop) misbehaves. Callers use done as
		// the fallback for in-flight submissions, so it must always close.
		defer close(a.done)
		_ = recover()
		a.runStopHook()
	}()
	for {
		select {
		case cmd := <-a.cmdCh:
			a.handleSafely(cmd)
		case <-a.stop:
			a.cancelActive()
			a.activeRunWG.Wait()
			return
		}
	}
}

// handleSafely isolates the command loop from a malformed command handler. A
// panic must not strand SubmitPrompt's acceptance or result channels: both are
// caller-owned, buffered channels and are deliberately completed rather than
// closed (the latter could race a run goroutine that still owns the writer).
func (a *SessionActor) handleSafely(cmd Command) {
	defer func() {
		if recovered := recover(); recovered != nil {
			a.completeCommandAfterFailure(cmd, fmt.Errorf("session actor command panic: %v", recovered))
		}
	}()
	a.handle(cmd)
}

func (a *SessionActor) completeCommandAfterFailure(cmd Command, err error) {
	if err == nil {
		err = ErrSessionActorStopped
	}
	switch payload := cmd.(type) {
	case SubmitPrompt:
		payload.acknowledgeAccepted(err)
		if payload.Reply != nil {
			select {
			case payload.Reply <- SubmitResult{Err: err}:
			default:
			}
		}
	case ContinueSession:
		if payload.Reply != nil {
			select {
			case payload.Reply <- SubmitResult{Err: err}:
			default:
			}
		}
	}
}

func (a *SessionActor) handle(cmd Command) {
	switch payload := cmd.(type) {
	case SubmitPrompt:
		a.handleSubmitPrompt(payload)
	case ContinueSession:
		a.handleContinueSession(payload)
	case ApproveTool:
		a.handleApproveTool(payload)
	case RetirePendingInteraction:
		a.handleRetirePendingInteraction(payload)
	case AnswerQuestion:
		a.handleAnswerQuestion(payload)
	case FailQuestion:
		a.handleFailQuestion(payload)
	case Interrupt:
		a.handleInterrupt(payload)
	case RewindTo:
		a.handleRewindTo(payload)
	case BacktrackTo:
		a.handleBacktrackTo(payload)
	case CompactSession:
		a.handleCompactSession(payload)
	case DeliverMailboxMessage:
		a.handleDeliverMailboxMessage(payload)
	case SubscribeEvents:
		a.handleSubscribeEvents(payload)
	}
}

func (a *SessionActor) handleSubmitPrompt(cmd SubmitPrompt) {
	reply := cmd.Reply
	if reply == nil {
		return
	}
	acceptanceErr := error(nil)
	defer func() {
		cmd.acknowledgeAccepted(acceptanceErr)
	}()
	ctx := cmd.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		acceptanceErr = err
		reply <- SubmitResult{Err: err}
		return
	}
	if a.closeRequested.Load() {
		acceptanceErr = ErrSessionActorClosing
		reply <- SubmitResult{Err: acceptanceErr}
		return
	}
	prompt := strings.TrimSpace(cmd.Prompt)
	if prompt == "" {
		acceptanceErr = fmt.Errorf("prompt is empty")
		reply <- SubmitResult{Err: acceptanceErr}
		return
	}
	if err := a.ensureReady(); err != nil {
		acceptanceErr = err
		reply <- SubmitResult{Err: err}
		return
	}
	a.noteRunTriggerOrigin(cmd.TriggerTurnAuto)
	// Ordinary submissions (including manual resends) start new logical turns.
	turnID, err := a.nextTurnIDChecked(ctx)
	if err != nil {
		acceptanceErr = err
		reply <- SubmitResult{Err: err}
		return
	}
	prior, _ := a.StateSummary()
	retry := cmd.RetryInputID != ""
	if retry {
		// Never run the CLI pre-write callback on a replay. A delayed retry
		// cannot claim a newer turn, even if its text is identical.
		turnID = agent.TurnIDFromContext(ctx)
		if turnID == "" || prior.FinalizedTurnID != turnID || prior.CurrentTurnID != "" ||
			!llm.IsTurnRetry(ctx) || len(cmd.PromptPrefix) != 0 || len(cmd.ReplaceHistory) != 0 {
			acceptanceErr = fmt.Errorf("chat: automatic retry no longer owns the last turn")
			reply <- SubmitResult{Err: acceptanceErr}
			return
		}
	} else if cmd.TurnIDSelected != nil {
		if requested := agent.TurnIDFromContext(ctx); requested != "" && !prior.IsCurrentOrFinalizedTurn(requested) {
			turnID = requested
		}
		cmd.TurnIDSelected(turnID)
	}
	episodeID, err := a.episodeIDForTurnChecked(ctx, turnID)
	if err != nil {
		acceptanceErr = err
		reply <- SubmitResult{Err: err}
		return
	}
	run := a.claimSessionRun(turnID, nil, reply)
	if run == nil {
		acceptanceErr = ErrSessionActorClosing
		reply <- SubmitResult{Err: acceptanceErr}
		return
	}
	run.episodeID = episodeID
	runCtx := withSessionRunControl(ctx, run)
	session, err := a.loadSession(runCtx)
	if err != nil {
		a.releaseSessionRun(run)
		acceptanceErr = err
		run.complete(SubmitResult{Err: err})
		return
	}
	if session.State == StateClosed {
		a.releaseSessionRun(run)
		acceptanceErr = ErrSessionActorClosing
		run.complete(SubmitResult{Err: acceptanceErr})
		return
	}
	delegation := takeMailboxDelegation(session, turnID, cmd.mailboxInstruction)
	acceptMailboxDispatch(session, cmd.mailboxInstruction)
	historyReplaced := false
	if len(cmd.ReplaceHistory) > 0 {
		session.ReplaceHistory(cmd.ReplaceHistory)
		session.advanceWindow(cmd.ReplaceHistory)
		historyReplaced = true
	}
	// Plan-review feedback recorded while plan mode is active is user input for
	// this turn: deliver it through the request-only system channel and clear
	// the durable copy so it is never injected twice.
	if reviewMsg := a.consumePlanReviewNotes(runCtx, session); reviewMsg != nil {
		cmd.TurnSystemMessages = append(cmd.TurnSystemMessages, *reviewMsg)
	}
	preparedPrompt := llm.NewUserPromptMessage(prompt)
	if len(cmd.ImagePaths) > 0 {
		msg, err := llm.NewUserPromptMessageWithImages(prompt, cmd.ImagePaths)
		if err != nil {
			a.releaseSessionRun(run)
			acceptanceErr = fmt.Errorf("resolving image attachments: %w", err)
			run.complete(SubmitResult{Err: acceptanceErr})
			return
		}
		preparedPrompt = msg
	}
	if cmd.ImageArtifactDir != "" && preparedPrompt != nil {
		if persistErr := llm.PersistLocalInputImages(preparedPrompt, cmd.ImageArtifactDir); persistErr != nil {
			// Non-fatal: log but don't block the prompt
			a.eventBus.Publish(runtimeevents.Event{
				Type:    "image_persist_error",
				Payload: map[string]interface{}{"error": persistErr.Error()},
			})
		}
	}
	inputStart := len(session.History)
	for _, input := range cmd.PromptPrefix {
		StampMessageTurnID(&input, turnID)
		session.AddMessage(input)
	}
	// An unanswered user row can already belong to a finalized turn. Re-keying
	// it would change the projection but not its append-only canonical row.
	last := session.LastMessage()
	appendPrompt := len(cmd.PromptPrefix) > 0 || shouldAppendUserPromptMessage(last, preparedPrompt)
	if retry {
		_, admitted := session.RequestProgress().Inputs[cmd.RetryInputID]
		if !admitted || appendPrompt || last == nil || runtimetypes.MessageID(*last) != cmd.RetryInputID || runtimetypes.TurnID(*last) != turnID {
			a.releaseSessionRun(run)
			acceptanceErr = fmt.Errorf("chat: automatic retry input is no longer current")
			run.complete(SubmitResult{Err: acceptanceErr})
			return
		}
	}
	resend := !retry && !appendPrompt && last != nil && prior.IsCurrentOrFinalizedTurn(runtimetypes.TurnID(*last))
	promptIdentityRepaired := false
	if !retry && cmd.TurnIDSelected != nil && !appendPrompt && !resend {
		promptIdentityRepaired = repairTrailingUserPromptTurnID(session, preparedPrompt, turnID)
	}
	if appendPrompt || resend {
		// 回合身份对齐（2026-10-14）：user 消息落库前盖上本回合 turn_id，
		// 让 durable 历史与 runtime 事件流共用同一身份空间（后续 assistant/tool
		// 行经 EnsureMessageIdentity 继承它）。此前落库自造 turn_<uuid>，
		// 与事件流的 id 空间分裂，前端按 turn 匹配实时占位与历史投影必然落空。
		StampMessageTurnID(preparedPrompt, turnID)
		session.AddMessage(*preparedPrompt)
	} else if !retry && last != nil {
		inputStart-- // CLI pre-write
	}
	// Admission owns the identity, including a CLI pre-write. Persist it
	// before pre-turn compaction or a process restart can separate the two.
	admitted := false
	var appendedIDs []string
	if inputs := session.History[inputStart:]; len(inputs) > 0 {
		progress := session.RequestProgress()
		next := progress.AdmitInputs(inputs...)
		if appendPrompt {
			for _, input := range inputs {
				appendedIDs = append(appendedIDs, runtimetypes.MessageID(input))
			}
		}
		admitted = len(next.Inputs) != len(progress.Inputs)
		if admitted {
			session.SetContext(historyguard.RequestProgressKey, next)
		}
	}
	if admitted || appendPrompt || resend || historyReplaced || promptIdentityRepaired || cmd.mailboxInstruction != nil {
		if err := a.persistSession(runCtx, session); err != nil {
			a.releaseSessionRun(run)
			acceptanceErr = err
			run.complete(SubmitResult{Err: err})
			return
		}
	}

	var replacedTurn map[string]interface{}
	if err := a.updateState(ctx, func(state *RuntimeState) error {
		if state.CurrentTurnID != "" && state.CurrentTurnID != turnID && state.TurnPhase.BlocksAutoContinuation() {
			replacedTurn = map[string]interface{}{
				"turn_id": state.CurrentTurnID, "reason": "superseded_by_new_prompt",
				"replacement_turn_id": turnID, "phase": string(ParentTurnPhaseCanceled),
			}
			annotateLogicalTurnPayload(replacedTurn, state.CurrentEpisodeID, ParentTurnPhaseCanceled)
		}
		state.Status = SessionRunning
		if retry {
			// This turn can now park for tools/mailbox before finalizing again.
			state.FinalizedTurnID, state.FinalizedEpisodeID = "", ""
		}
		state.CurrentTurnID = turnID
		state.CurrentEpisodeID = episodeID
		state.TurnPhase = ParentTurnPhaseRunning
		state.CurrentRunMeta = cmd.RunMeta.Clone()
		resetFrozenTurnTools(state)
		// A new run invalidates the previous run's terminal marker (P0-1).
		state.LastRunTerminalReason = ""
		state.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		a.releaseSessionRun(run)
		acceptanceErr = err
		run.complete(SubmitResult{Err: err})
		return
	}
	if replacedTurn != nil {
		a.publish(runtimeevents.Event{Type: "parent.turn.canceled", SessionID: a.id, Payload: replacedTurn})
	}
	var injection *turnInjection
	if len(cmd.TurnSystemMessages) > 0 || len(cmd.TurnPinnedTools) > 0 {
		injection = &turnInjection{
			systemMessages: cmd.TurnSystemMessages,
			pinnedTools:    cmd.TurnPinnedTools,
		}
	}
	// History and runtime state have now accepted the prompt. A background
	// delivery context can be disposed as soon as its receipt is returned;
	// execution belongs to the host/actor from this point onward.
	if cmd.RunCtx != nil {
		runCtx = withSessionRunControl(cmd.RunCtx, run)
	}
	// Only this admitted dispatch proves the parent turn. A later ordinary
	// message must not borrow a previous agent_parent_turn_id from storage.
	if delegation.ThreadID != "" && agent.SessionRunOptionsFromContext(runCtx) == nil {
		runCtx = agent.WithSessionRunOptions(runCtx, &agent.SessionRunOptions{Delegation: delegation})
	}
	// Arm only; no request is made until the submit hooks and first main
	// model call succeed. A continuation never enters this path.
	runCtx = a.withSessionTitle(runCtx, session, cmd, turnID, prompt)
	// Keep a resend just like a CLI pre-write: even a step-one failure needs
	// its own canonical row for the terminal capture receipt.
	a.startSessionRun(runCtx, session, prompt, false, turnID, cmd.RunMeta, cmd.RouteOverride, injection, reply, appendedIDs, run)
}

func (a *SessionActor) handleContinueSession(cmd ContinueSession) {
	reply := cmd.Reply
	if reply == nil {
		return
	}
	acceptanceErr := error(nil)
	defer func() {
		if cmd.Accepted == nil {
			return
		}
		select {
		case cmd.Accepted <- acceptanceErr:
		default:
		}
	}()
	ctx := cmd.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if a.closeRequested.Load() {
		acceptanceErr = ErrSessionActorClosing
		reply <- SubmitResult{Err: acceptanceErr}
		return
	}
	if err := a.ensureReady(); err != nil {
		acceptanceErr = err
		reply <- SubmitResult{Err: err}
		return
	}
	var turnID string
	if wake := cmd.mailbox; wake != nil {
		if !a.admitMailboxWake(ctx, wake) {
			acceptanceErr = errSessionRunSuperseded
			return
		}
		turnID = wake.turnID
	} else {
		var err error
		turnID, err = a.nextTurnIDChecked(ctx)
		if err != nil {
			acceptanceErr = err
			reply <- SubmitResult{Err: err}
			return
		}
	}
	a.noteRunTriggerOrigin(false)
	episodeID, err := a.episodeIDForTurnChecked(ctx, turnID)
	if err != nil {
		acceptanceErr = err
		reply <- SubmitResult{Err: err}
		return
	}
	run := a.claimSessionRun(turnID, cmd.StripMetadataKeys, reply)
	if run == nil {
		acceptanceErr = ErrSessionActorClosing
		reply <- SubmitResult{Err: acceptanceErr}
		return
	}
	run.episodeID = episodeID
	runCtx := cmd.RunCtx
	if runCtx == nil {
		runCtx = ctx
	}
	runCtx = withSessionRunControl(runCtx, run)
	if cmd.mailbox != nil {
		runCtx = withMailboxContinuation(runCtx)
	}
	session, err := a.loadSession(runCtx)
	if err != nil {
		a.releaseSessionRun(run)
		acceptanceErr = err
		run.complete(SubmitResult{Err: err})
		return
	}
	appendTransientContinuationPrompt(session, cmd.ContinuationPrompt, cmd.ContinuationMetadata)
	if err := a.updateState(ctx, func(state *RuntimeState) error {
		if cmd.mailbox != nil && !cmd.mailbox.matches(state) {
			return errSessionRunSuperseded
		}
		state.Status = SessionRunning
		state.CurrentTurnID = turnID
		state.CurrentEpisodeID = episodeID
		state.TurnPhase = ParentTurnPhaseRunning
		state.CurrentRunMeta = cmd.RunMeta.Clone()
		if cmd.mailbox == nil {
			resetFrozenTurnTools(state)
		}
		// A new run invalidates the previous run's terminal marker (P0-1).
		state.LastRunTerminalReason = ""
		state.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		a.releaseSessionRun(run)
		acceptanceErr = err
		run.complete(SubmitResult{Err: err})
		return
	}
	if cmd.mailbox != nil {
		a.mailboxBudget.record(cmd.mailbox)
	}
	a.startSessionRun(runCtx, session, "", true, turnID, cmd.RunMeta, runRouteOverrideFromRunMeta(cmd.RunMeta), nil, reply, nil, run)
}

func (a *SessionActor) handleApproveTool(cmd ApproveTool) {
	if cmd.Reply == nil {
		return
	}
	ctx := cmd.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	// The approval arrives through the broker carrying the *calling* session's
	// run token. It must not be judged against this session's active run, or
	// every external approval would fail as "session run was superseded".
	ctx = a.detachForeignSessionRunControl(ctx)
	state := a.stateWithoutToolSurfaces()
	if state == nil {
		cmd.Reply <- rejectAttentionDecision("approval request not found")
		return
	}
	// 幂等：审批已被其它入口（如 web client）处理过，不再报错。
	if state.PendingApproval == nil {
		// P0-3: after a restart the retirement is visible only through durable
		// state. A terminal-run marker with no pending approval means the
		// decision died with its run, so report it as recorded-but-not-applied
		// instead of implying it was honoured.
		if reason := strings.TrimSpace(state.LastRunTerminalReason); a.terminalGuard && reason != "" && !a.hasApprovalWaiter(cmd.RequestID) {
			if recorded, _ := a.ApprovalOutcome(cmd.RequestID); recorded == "" {
				a.recordApprovalOutcome(cmd.RequestID, ApprovalResolutionRunTerminalNoResume, false)
			}
		}
		cmd.Reply <- nil
		return
	}
	if state.PendingApproval.ID != cmd.RequestID {
		cmd.Reply <- rejectAttentionDecision("approval request not found")
		return
	}
	// P0-1: the run already ended in a terminal cancellation class, so this
	// decision must not restart it. Report the outcome, retire the stale pending
	// approval durably, and never resume.
	if reason, terminal := a.pendingApprovalRunTerminal(state, cmd.RequestID); terminal {
		a.resolveApproval(cmd.RequestID, runtimepolicy.ApprovalResponse{
			Allowed: false,
			Reason:  ApprovalResolutionRunTerminalNoResume,
		})
		if err := a.updateState(ctx, func(runtimeState *RuntimeState) error {
			if runtimeState.PendingApproval != nil && runtimeState.PendingApproval.ID == cmd.RequestID {
				runtimeState.PendingApproval = nil
				runtimeState.PendingTool = nil
			}
			if strings.TrimSpace(runtimeState.CurrentTurnID) == "" {
				runtimeState.Status = SessionStopped
			}
			runtimeState.UpdatedAt = time.Now().UTC()
			return nil
		}); err != nil {
			cmd.Reply <- err
			return
		}
		payload := approvalResolvedEventPayload(state, cmd.RequestID, cmd.Allow)
		payload["resolution"] = ApprovalResolutionRunTerminalNoResume
		payload["resumed"] = false
		payload["run_terminal_reason"] = reason
		a.publish(runtimeevents.Event{Type: EventApprovalResolved, SessionID: a.id, Payload: payload})
		a.recordApprovalOutcome(cmd.RequestID, ApprovalResolutionRunTerminalNoResume, false)
		cmd.Reply <- nil
		return
	}
	if approvalRequestExpired(state.PendingApproval, time.Now().UTC()) {
		expiryErr := approvalExpiredError(state.PendingApproval)
		response := runtimepolicy.ApprovalResponse{Allowed: false, Reason: expiryErr.Error()}
		if a.resolveApproval(cmd.RequestID, response) {
			if err := a.updateState(ctx, func(runtimeState *RuntimeState) error {
				if runtimeState.PendingApproval == nil || runtimeState.PendingApproval.ID != cmd.RequestID {
					return rejectAttentionDecision("approval request not found")
				}
				runtimeState.PendingApproval = nil
				runtimeState.PendingTool = nil
				runtimeState.Status = approvalResumeStatus(runtimeState)
				runtimeState.UpdatedAt = time.Now().UTC()
				return nil
			}); err != nil {
				cmd.Reply <- err
				return
			}
		} else if err := a.resumePendingToolWithResult(ctx, state, nil, expiryErr.Error(), approvalErrorMetadata(expiryErr)); err != nil {
			cmd.Reply <- err
			return
		}
		payload := approvalResolvedEventPayload(state, cmd.RequestID, false)
		payload["resolution"] = ApprovalResolutionExpired
		payload["resumed"] = false
		payload["error_code"] = string(runtimeerrors.ErrApprovalExpired)
		a.publish(runtimeevents.Event{Type: EventApprovalResolved, SessionID: a.id, Payload: payload})
		a.recordApprovalOutcome(cmd.RequestID, ApprovalResolutionExpired, false)
		cmd.Reply <- expiryErr
		return
	}
	resumed := false
	if a.resolveApproval(cmd.RequestID, runtimepolicy.ApprovalResponse{
		Allowed:         cmd.Allow,
		PatchedArgs:     cmd.PatchedArgs,
		Remember:        cmd.Allow && strings.TrimSpace(cmd.RememberScope) != "",
		RememberScope:   strings.TrimSpace(cmd.RememberScope),
		RememberPattern: strings.TrimSpace(cmd.RememberPattern),
		Feedback:        strings.TrimSpace(cmd.Feedback),
	}) {
		// A blocked run picked the decision up in place: nothing is restarted.
		if err := a.updateState(ctx, func(state *RuntimeState) error {
			if state.PendingApproval == nil || state.PendingApproval.ID != cmd.RequestID {
				return rejectAttentionDecision("approval request not found")
			}
			state.PendingApproval = nil
			state.PendingTool = nil
			state.Status = SessionRunning
			state.UpdatedAt = time.Now().UTC()
			return nil
		}); err != nil {
			cmd.Reply <- err
			return
		}
	} else if !cmd.Allow {
		denyReason := strings.TrimSpace(cmd.Feedback)
		if denyReason == "" {
			denyReason = "approval_denied"
		} else {
			denyReason = "approval_denied; user feedback: " + denyReason
		}
		if err := a.resumePendingToolWithResult(ctx, state, nil, denyReason); err != nil {
			cmd.Reply <- err
			return
		}
		resumed = true
	} else {
		if err := a.resumeApprovedPendingTool(ctx, state, cmd.PatchedArgs); err != nil {
			cmd.Reply <- err
			return
		}
		resumed = true
	}
	resolution := ApprovalResolutionDenied
	if cmd.Allow {
		resolution = ApprovalResolutionAllowed
	}
	payload := approvalResolvedEventPayload(state, cmd.RequestID, cmd.Allow)
	payload["resolution"] = resolution
	payload["resumed"] = resumed
	if feedback := strings.TrimSpace(cmd.Feedback); feedback != "" {
		payload["feedback"] = feedback
	}
	if scope := strings.TrimSpace(cmd.RememberScope); cmd.Allow && scope != "" && scope != runtimepolicy.RememberScopeOnce {
		payload["remember_scope"] = scope
	}
	a.recordApprovalOutcome(cmd.RequestID, resolution, resumed)
	a.publish(runtimeevents.Event{
		Type:      EventApprovalResolved,
		SessionID: a.id,
		Payload:   payload,
	})
	cmd.Reply <- nil
}

func (a *SessionActor) handleRetirePendingInteraction(cmd RetirePendingInteraction) {
	if cmd.Reply == nil {
		return
	}
	ctx := cmd.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	a.runLifecycleMu.Lock()
	defer a.runLifecycleMu.Unlock()
	state := a.stateWithoutToolSurfaces()
	if state == nil {
		cmd.Reply <- retirePendingInteractionResult{}
		return
	}
	if (state.TurnPhase == ParentTurnPhaseRunning || state.TurnPhase == ParentTurnPhaseFinalizing) && !state.HasPendingInteraction() {
		cmd.Reply <- retirePendingInteractionResult{err: ErrSessionBusy}
		return
	}
	a.mu.RLock()
	run := a.activeRun
	if run == nil {
		run = a.terminalRun
	}
	unfinished := run != nil && !run.completed.Load()
	a.mu.RUnlock()
	if unfinished {
		// Retiring an interaction must never erase the active run's identity or
		// phase. The close owner separately requests cancellation and lets that
		// run persist its own terminal result.
		cmd.Reply <- retirePendingInteractionResult{err: ErrSessionBusy}
		return
	}
	canceledTurn := false
	var session *Session
	if state.CurrentTurnID != "" && (state.WatchingMailbox() || state.HasPendingInteraction()) {
		var err error
		session, err = a.loadSession(ctx)
		if err != nil {
			cmd.Reply <- retirePendingInteractionResult{err: err}
			return
		}
		// Commit the recipient's terminal evidence before discarding the
		// recoverable parked state. A failed append must leave the instruction
		// retryable, not strand the parent with a cleared state and no report.
		payload := map[string]interface{}{
			"turn_id": state.CurrentTurnID, "status": SessionStopped,
			"success": false, "cancel_source": runCancelSourceUserInterrupt,
			"cancel_reason": strings.TrimSpace(cmd.Reason),
		}
		appendChildDispatchPayload(payload, session)
		annotateLogicalTurnPayload(payload, state.CurrentEpisodeID, ParentTurnPhaseCanceled)
		if err := a.publishInboxEvent(ctx, runtimeevents.Event{Type: EventSessionEnd, Payload: payload}); err != nil {
			cmd.Reply <- retirePendingInteractionResult{err: err}
			return
		}
	}
	if err := a.updateState(ctx, func(runtimeState *RuntimeState) error {
		canceledTurn = runtimeState.CurrentTurnID != "" &&
			(runtimeState.WatchingMailbox() || runtimeState.HasPendingInteraction())
		if canceledTurn {
			runtimeState.TurnPhase = ParentTurnPhaseCanceled
			runtimeState.CurrentEpisodeID = ""
			runtimeState.LastRunTerminalReason = strings.TrimSpace(cmd.Reason)
		}
		stopRecoveredRuntimeState(runtimeState)
		return nil
	}); err != nil {
		cmd.Reply <- retirePendingInteractionResult{err: err}
		return
	}
	a.publishInterruptedPendingResolution(state)
	cmd.Reply <- retirePendingInteractionResult{canceledTurn: canceledTurn}
}

func (a *SessionActor) handleAnswerQuestion(cmd AnswerQuestion) {
	if cmd.Reply == nil {
		return
	}
	ctx := cmd.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	// Same foreign-token rule as handleApproveTool: answering a child's question
	// from another session's run must not be refused as a superseded run.
	ctx = a.detachForeignSessionRunControl(ctx)
	state := a.StateForInspection()
	if state == nil {
		cmd.Reply <- rejectAttentionDecision("question request not found")
		return
	}
	// 幂等：问题已被其它入口（如 web client）回答过，不再报错。
	if state.PendingQuestion == nil {
		cmd.Reply <- nil
		return
	}
	if state.PendingQuestion.ID != cmd.QuestionID {
		cmd.Reply <- rejectAttentionDecision("question request not found")
		return
	}
	// 必答问题不接受空答案：空串表示"无人回答"，不是一次回答
	// （2026-10-17 真机：question_asked 后 75ms 即被空串 resolve，
	// 用户从未作答，agent 却收到 answer="" 并继续）。保持挂起，
	// 等待真实输入或其它入口（Web / IM `/answer` / 控制台恢复路径）。
	if state.PendingQuestion.Required && strings.TrimSpace(cmd.Answer) == "" {
		cmd.Reply <- rejectAttentionDecision(fmt.Sprintf("required question %s rejects an empty answer", cmd.QuestionID))
		return
	}
	if a.resolveQuestion(cmd.QuestionID, cmd.Answer) {
		if err := a.updateState(ctx, func(state *RuntimeState) error {
			if state.PendingQuestion == nil || state.PendingQuestion.ID != cmd.QuestionID {
				return rejectAttentionDecision("question request not found")
			}
			state.PendingQuestion = nil
			state.PendingTool = nil
			state.Status = SessionRunning
			state.UpdatedAt = time.Now().UTC()
			return nil
		}); err != nil {
			cmd.Reply <- err
			return
		}
	} else {
		result := toolbroker.AskUserQuestionResult{
			QuestionID: cmd.QuestionID,
			Answer:     cmd.Answer,
		}
		if err := a.resumePendingToolWithResult(ctx, state, result, ""); err != nil {
			cmd.Reply <- err
			return
		}
	}
	payload := map[string]interface{}{
		"question_id": cmd.QuestionID,
		"answer":      cmd.Answer,
	}
	if turnID := strings.TrimSpace(state.CurrentTurnID); turnID != "" {
		payload["turn_id"] = turnID
	}
	a.publish(runtimeevents.Event{Type: EventQuestionAnswered, SessionID: a.id, Payload: payload})
	cmd.Reply <- nil
}

func (a *SessionActor) handleFailQuestion(cmd FailQuestion) {
	if cmd.Reply == nil {
		return
	}
	ctx := cmd.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	cause := cmd.Cause
	if cause == nil {
		cause = fmt.Errorf("question %s ended without an answer", cmd.QuestionID)
	}
	if !a.failQuestion(cmd.QuestionID, cause) {
		// 幂等：问题已被其它入口回答或清除。
		cmd.Reply <- nil
		return
	}
	if err := a.updateState(ctx, func(state *RuntimeState) error {
		if state.PendingQuestion == nil || state.PendingQuestion.ID != cmd.QuestionID {
			return nil
		}
		state.PendingQuestion = nil
		state.PendingTool = nil
		state.Status = SessionRunning
		state.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		cmd.Reply <- err
		return
	}
	cmd.Reply <- nil
}

func (a *SessionActor) handleInterrupt(cmd Interrupt) {
	if cmd.Reply == nil {
		return
	}
	ctx := cmd.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	targetTurnID := strings.TrimSpace(cmd.TurnID)
	if targetTurnID != "" {
		activeTurnID := strings.TrimSpace(a.activeRunTurnID())
		if activeTurnID != "" && activeTurnID != targetTurnID {
			cmd.Reply <- InterruptOutcome{
				TurnMismatch:   true,
				ObservedTurnID: activeTurnID,
			}
			return
		}
	}
	// Capture the parked decision before the state is cleared below. The run
	// cancellation unblocks the waiter, but it does not resolve the durable
	// parent notification; this snapshot is the only remaining record of which
	// request was interrupted.
	interruptedState := a.stateWithoutToolSurfaces()
	run := a.interruptActiveSessionRunForTurn(targetTurnID)
	_ = a.updateStateConvergent(context.Background(), func(state *RuntimeState) error {
		if state.WatchingMailbox() {
			state.TurnPhase = ParentTurnPhaseCanceled
		}
		state.Status = SessionStopped
		state.CurrentTurnID = ""
		state.CurrentRunMeta = nil
		resetFrozenTurnTools(state)
		state.PendingTool = nil
		state.PendingApproval = nil
		state.PendingQuestion = nil
		state.UpdatedAt = time.Now().UTC()
		return nil
	})
	payload := map[string]interface{}{
		"reason": "interrupt",
		"final":  true,
	}
	outcome := InterruptOutcome{ActiveRunCancelled: run != nil}
	if run != nil && strings.TrimSpace(run.turnID) != "" {
		payload["turn_id"] = run.turnID
	} else if interruptedState != nil && strings.TrimSpace(interruptedState.CurrentTurnID) != "" {
		// A parked logical turn has no live run, but still owns its identity.
		payload["turn_id"] = interruptedState.CurrentTurnID
	}
	// A4：中断型终态同样尽力带出已产出的部分产物（fail-open、有硬性时间上限，
	// 见 enrichSessionInterruptedPayload）；存储不可用时行为与原先完全一致。
	a.enrichSessionInterruptedPayload(payload, run)
	// Codex-compatible Interrupt hook: observational/system-message only. It
	// runs after cancellation is requested and must never delay or reverse it.
	if a.agent != nil && a.agent.GetHookManager() != nil {
		hookMgr := a.agent.GetHookManager()
		hookMgr.DispatchAsync(context.Background(), runtimehooks.EventInterrupt, map[string]interface{}{
			"session_id": a.id,
			"turn_id":    sessionRunTurnID(run),
			"reason":     "interrupt",
		})
	}
	a.publish(runtimeevents.Event{
		Type:      EventSessionInterrupted,
		SessionID: a.id,
		TraceID:   sessionRunTurnID(run),
		Payload:   payload,
	})
	a.publishInterruptedPendingResolution(interruptedState)
	if run != nil {
		// Give a cancel-aware execution tail a short opportunity to return its
		// structured Result/telemetry. A provider that ignores cancellation still
		// cannot strand the public caller indefinitely.
		a.retireInterruptedSessionRunAfter(run, interruptedRunReplyGrace)
	}
	cmd.Reply <- outcome
}

// publishInterruptedPendingResolution closes the durable approval/question
// notification when the user interrupts a parked run. Clearing RuntimeState
// alone leaves the parent inbox unresolved and lets a later decision look
// successful against a request that no longer exists.
func (a *SessionActor) publishInterruptedPendingResolution(state *RuntimeState) {
	if a == nil || state == nil {
		return
	}
	if state.PendingApproval != nil {
		requestID := strings.TrimSpace(state.PendingApproval.ID)
		if requestID != "" {
			payload := approvalResolvedEventPayload(state, requestID, false)
			payload["resolution"] = ApprovalResolutionRunTerminated
			payload["resumed"] = false
			payload["run_terminal_reason"] = "user_interrupt"
			a.publish(runtimeevents.Event{Type: EventApprovalResolved, SessionID: a.id, Payload: payload})
			a.recordApprovalOutcome(requestID, ApprovalResolutionRunTerminated, false)
		}
	}
	if state.PendingQuestion != nil {
		questionID := strings.TrimSpace(state.PendingQuestion.ID)
		if questionID != "" {
			a.publish(runtimeevents.Event{
				Type:      EventQuestionAnswered,
				SessionID: a.id,
				Payload: map[string]interface{}{
					"question_id": questionID,
					"answer":      "",
					"resolution":  "interrupted",
				},
			})
		}
	}
}

// touchRunActivity marks run as making progress when it still owns the actor
// and the event is not explicitly stamped for another turn.
func (a *SessionActor) touchRunActivity(run *sessionRunControl, event runtimeevents.Event) {
	if run == nil || !a.sessionRunOwned(run) || !sessionRunEventMatches(run, event, a.id) {
		return
	}
	run.lastActivity.Store(time.Now().UnixNano())
}

// startRunStallWatchdog launches the stall watchdog for a run and returns a
// stop function (never nil) that unsubscribes progress events and halts it.
// A stall is judged as zero progress events for RunStallTimeout; when hit the
// run is force-aborted, the busy state released and OnRunStalled invoked.
// RunStallTimeout <= 0 disables the watchdog, which is the default: automation
// must be able to run to completion, so an unexpected context.Canceled from
// this watchdog only happens when a caller explicitly opts in.
func (a *SessionActor) startRunStallWatchdog(runCtx context.Context, run *sessionRunControl) func() {
	if a == nil || run == nil || a.runStallTimeout <= 0 {
		return func() {}
	}
	run.lastActivity.Store(time.Now().UnixNano())
	var unsubs []runtimeevents.Unsubscribe
	// Loop 的 assistant_delta/assistant.reasoning 与工具事件 emit 到 agent 的
	// bus；actor 自身的结构化事件走 a.eventBus。两处都订阅，任一进展都算。
	seen := map[*runtimeevents.Bus]bool{}
	if a.eventBus != nil {
		seen[a.eventBus] = true
	}
	if a.agent != nil {
		if agentBus := a.agent.GetEventBus(); agentBus != nil {
			seen[agentBus] = true
		}
	}
	for bus := range seen {
		for _, t := range []string{
			"assistant_delta",
			"assistant.reasoning",
			"tool.requested",
			// tool.progress（toolprotocol.EventTypeProgress）同样是进展信号：
			// 长任务可能长时间只上报进度而没有 tool.completed，不能因此被
			// 误判为挂死。
			"tool.progress",
			"tool.completed",
		} {
			u := bus.SubscribeCancelable(t, func(event runtimeevents.Event) {
				a.touchRunActivity(run, event)
			})
			unsubs = append(unsubs, u)
		}
	}
	interval := a.runStallTimeout / 6
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	done := make(chan struct{})
	stopOnce := sync.Once{}
	cleanup := func() {
		stopOnce.Do(func() {
			select {
			case <-done:
			default:
				close(done)
			}
			for _, u := range unsubs {
				if u != nil {
					u()
				}
			}
		})
	}
	go func() {
		// 无论因何退出（run 结束 / 主动停止 / 触发中止），都清理订阅，
		// 避免 run goroutine 卡死永不返回时总线订阅泄漏。
		defer cleanup()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-done:
				return
			case <-ticker.C:
				last := time.Unix(0, run.lastActivity.Load())
				if time.Since(last) >= a.runStallTimeout {
					a.abortStalledRun(run)
					return
				}
			}
		}
	}()
	return cleanup
}

// abortStalledRun force-terminates a run the stall watchdog judged hung and
// releases the busy state so the session is usable again without a restart.
// It mirrors the interrupt path: mark interrupted, cancel the run context,
// write back stopped, publish the event and notify the host (lease release).
func (a *SessionActor) abortStalledRun(run *sessionRunControl) {
	if !a.abandonSessionRun(run, runCancelCauseStallTimeout) {
		return
	}
	_ = a.updateStateConvergent(context.Background(), func(state *RuntimeState) error {
		if state.CurrentTurnID != run.turnID {
			return nil
		}
		state.Status = SessionStopped
		state.CurrentTurnID = ""
		state.CurrentRunMeta = nil
		resetFrozenTurnTools(state)
		state.PendingTool = nil
		state.PendingApproval = nil
		state.PendingQuestion = nil
		state.UpdatedAt = time.Now().UTC()
		return nil
	})
	// Complete before event persistence/callbacks: those integrations must not
	// keep the public submit caller blocked after runtime state is released.
	run.complete(SubmitResult{Err: context.Canceled})
	// The abandoned provider may never return. The local runtime state is now
	// non-busy (durable persistence was attempted), so its goroutine must not
	// keep Stop/StopContext waiting forever.
	a.releaseDetachedSessionRunWait(run)
	// Lease release must not sit behind an unbounded event-store append.
	if a.onRunStalled != nil {
		a.onRunStalled(run.turnID)
	}
	stalledPayload := map[string]interface{}{
		"reason":     "stall_timeout",
		"turn_id":    run.turnID,
		"timeout_ns": a.runStallTimeout,
		"final":      true,
	}
	// A4：停摆强杀同样是"真实取消"，同样尽力带出部分产物（fail-open）。
	a.enrichSessionInterruptedPayload(stalledPayload, run)
	a.publish(runtimeevents.Event{
		Type:      EventSessionInterrupted,
		SessionID: a.id,
		TraceID:   run.turnID,
		Payload:   stalledPayload,
	})
}

func (a *SessionActor) handleRewindTo(cmd RewindTo) {
	if cmd.Reply == nil {
		return
	}
	ctx := cmd.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	_ = a.updateStateConvergent(ctx, func(state *RuntimeState) error {
		state.Status = SessionRewinding
		state.CurrentCheckpointID = cmd.CheckpointID
		state.UpdatedAt = time.Now().UTC()
		return nil
	})
	a.publish(runtimeevents.Event{
		Type:      EventRewindStarted,
		SessionID: a.id,
		Payload: map[string]interface{}{
			"checkpoint_id": cmd.CheckpointID,
			"mode":          cmd.Mode,
		},
	})

	checkpointMgr := a.agent.GetCheckpointRestoreManager()
	if checkpointMgr == nil {
		cmd.Reply <- RewindResult{Err: fmt.Errorf("checkpoint manager is not configured")}
		return
	}

	mode := strings.ToLower(strings.TrimSpace(cmd.Mode))
	var (
		result *checkpoint.RestoreResult
		err    error
	)
	restoreMode := checkpoint.RestoreMode(mode)
	if mode == "" {
		restoreMode = checkpoint.RestoreCode
	}
	switch restoreMode {
	case checkpoint.RestoreCode, checkpoint.RestoreConversation, checkpoint.RestoreBoth:
		result, err = checkpointMgr.Restore(ctx, checkpoint.RestoreRequest{
			SessionID:    a.id,
			CheckpointID: cmd.CheckpointID,
			Mode:         restoreMode,
		})
		if err == nil && result != nil && result.ConversationChanged {
			err = a.applyConversationRestore(ctx, result)
		}
	default:
		err = fmt.Errorf("unsupported rewind mode: %s", cmd.Mode)
	}
	status := SessionIdle
	if err != nil {
		status = SessionStopped
	}
	_ = a.updateStateConvergent(ctx, func(state *RuntimeState) error {
		state.Status = status
		state.UpdatedAt = time.Now().UTC()
		return nil
	})
	payload := map[string]interface{}{
		"checkpoint_id": cmd.CheckpointID,
		"mode":          cmd.Mode,
		"error":         errorString(err),
	}
	if result != nil {
		payload["applied_paths"] = result.AppliedPaths
		payload["errors"] = result.Errors
		payload["conversation_changed"] = result.ConversationChanged
		payload["conversation_head"] = result.ConversationHead
		payload["conversation_exact"] = result.ConversationExact
	}
	a.publish(runtimeevents.Event{
		Type:      EventRewindFinished,
		SessionID: a.id,
		Payload:   payload,
	})
	if hookMgr := a.agent.GetHookManager(); hookMgr != nil {
		hookPayload := map[string]interface{}{
			"session_id":    a.id,
			"checkpoint_id": cmd.CheckpointID,
			"mode":          cmd.Mode,
			"error":         errorString(err),
		}
		if result != nil {
			hookPayload["applied_paths"] = result.AppliedPaths
			hookPayload["errors"] = result.Errors
			hookPayload["conversation_changed"] = result.ConversationChanged
			hookPayload["conversation_head"] = result.ConversationHead
			hookPayload["conversation_exact"] = result.ConversationExact
		}
		hookMgr.DispatchAsync(ctx, runtimehooks.EventRewindCompleted, hookPayload)
	}
	cmd.Reply <- RewindResult{Result: result, Err: err}
}

func (a *SessionActor) handleCompactSession(cmd CompactSession) {
	if cmd.Reply == nil {
		return
	}
	ctx := cmd.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if err := a.ensureReady(); err != nil {
		cmd.Reply <- CompactResult{
			Status: compactruntime.Status{
				Mode:   strings.TrimSpace(cmd.Mode),
				Phase:  compactruntime.PhasePreTurn,
				Reason: "session_busy",
			},
			Err: err,
		}
		return
	}

	session, err := a.loadSession(ctx)
	if err != nil {
		cmd.Reply <- CompactResult{
			Status: compactruntime.Status{
				Mode:   strings.TrimSpace(cmd.Mode),
				Phase:  compactruntime.PhasePreTurn,
				Reason: "load_session_failed",
			},
			Err: err,
		}
		return
	}

	// A handoff is a read-only manual response, never a checkpoint or an
	// automatic recovery. Keep it out of the compact event stream.
	if strings.EqualFold(strings.TrimSpace(cmd.Mode), compactruntime.ModeHandoff) {
		status := compactruntime.Status{Mode: compactruntime.ModeHandoff, Phase: compactruntime.PhasePreTurn}
		status.HandoffText = compactruntime.TextHandoff(session.GetMessages())
		if status.HandoffText == "" {
			status.Reason = "no_readable_history"
		}
		cmd.Reply <- CompactResult{Status: status}
		return
	}
	result, status, err := a.runManualCompact(ctx, session, strings.TrimSpace(cmd.Mode))
	if llm.IsHistoryRejection(err) && ctx.Err() == nil {
		status.HandoffText = compactruntime.TextHandoff(session.GetMessages())
		if status.HandoffText != "" {
			// Report a skipped rewrite with the original rejection reason.
			// Automatic callers still receive the terminal error.
			err = nil
		}
	}
	cmd.Reply <- CompactResult{Result: result, Status: status, Err: err}
}

func (a *SessionActor) applyConversationRestore(ctx context.Context, restore *checkpoint.RestoreResult) error {
	if restore == nil {
		return fmt.Errorf("restore result is nil")
	}
	if restore.ConversationExact {
		return a.applyConversationSnapshot(ctx, restore.ConversationMessages)
	}
	return a.applyConversationPrefix(ctx, restore.ConversationHead)
}

func (a *SessionActor) applyConversationSnapshot(ctx context.Context, messages []runtimetypes.Message) error {
	if a == nil {
		return fmt.Errorf("session actor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	session, err := a.loadSession(ctx)
	if err != nil {
		return err
	}
	session.ReplaceHistory(messages)
	if len(messages) > 0 {
		session.advanceWindow(messages)
	}
	session.MarkHistoryTruncated()
	session.SetHeadOffset(0)
	if err := a.persistSession(ctx, session); err != nil {
		return err
	}
	_ = a.updateStateConvergent(ctx, func(state *RuntimeState) error {
		state.HeadOffset = 0
		state.UpdatedAt = time.Now().UTC()
		return nil
	})
	return nil
}

func (a *SessionActor) applyConversationPrefix(ctx context.Context, targetCount int) error {
	if a == nil {
		return fmt.Errorf("session actor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	session, err := a.loadSession(ctx)
	if err != nil {
		return err
	}
	if targetCount < 0 {
		targetCount = 0
	}
	if targetCount > len(session.History) {
		targetCount = len(session.History)
	}
	cloned := make([]runtimetypes.Message, targetCount)
	for i := 0; i < targetCount; i++ {
		cloned[i] = *session.History[i].Clone()
	}
	session.ReplaceHistory(cloned)
	if len(cloned) > 0 {
		session.advanceWindow(cloned)
	}
	session.MarkHistoryTruncated()
	session.SetHeadOffset(0)
	if err := a.persistSession(ctx, session); err != nil {
		return err
	}
	_ = a.updateStateConvergent(ctx, func(state *RuntimeState) error {
		state.HeadOffset = 0
		state.UpdatedAt = time.Now().UTC()
		return nil
	})
	return nil
}

func (a *SessionActor) handleDeliverMailboxMessage(cmd DeliverMailboxMessage) {
	if cmd.Reply == nil {
		return
	}
	a.publish(NewMailboxReceivedEvent(a.id, cmd.Message))
	a.notifyMailboxWake(cmd.Message)
	cmd.Reply <- nil
}

func (a *SessionActor) handleSubscribeEvents(cmd SubscribeEvents) {
	if cmd.Reply == nil {
		return
	}
	if a.eventBus == nil {
		cmd.Reply <- fmt.Errorf("event bus is not configured")
		return
	}
	if cmd.Ch == nil {
		cmd.Reply <- fmt.Errorf("event channel is required")
		return
	}
	handler := func(event runtimeevents.Event) {
		select {
		case cmd.Ch <- event:
		default:
		}
	}
	unsubscribe := a.eventBus.SubscribeCancelable(cmd.EventType, handler)
	if cmd.Ctx != nil {
		go func() {
			select {
			case <-cmd.Ctx.Done():
			case <-a.done:
			}
			unsubscribe()
		}()
	}
	cmd.Reply <- nil
}

func (a *SessionActor) send(ctx context.Context, cmd Command) error {
	if a == nil {
		return fmt.Errorf("session actor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if a.IsStopped() {
		return ErrSessionActorStopped
	}
	select {
	case a.cmdCh <- cmd:
		return nil
	case <-a.stop:
		return ErrSessionActorStopped
	case <-a.done:
		return ErrSessionActorStopped
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *SessionActor) ensureReady() error {
	state, ok := a.StateSummary()
	if !ok {
		return nil
	}
	switch state.Status {
	case SessionRunning, SessionWaitingApproval, SessionWaitingInput, SessionRewinding:
		return fmt.Errorf("%w (%s)", ErrSessionBusy, state.Status)
	default:
		return nil
	}
}

func (a *SessionActor) runLoop(ctx context.Context, prompt string, session *Session, routeOverride *RunRouteOverride) (*agent.Result, error) {
	if a.agent == nil {
		return nil, fmt.Errorf("agent is not configured")
	}
	restoreOverrides := a.applyRunOverrides(routeOverride)
	defer restoreOverrides()
	if routeOverride == nil || !routeOverride.DisableSkillRoute {
		if result, matched, err := a.tryRouteSkill(ctx, prompt, session); matched || err != nil {
			return result, err
		}
	}
	if a.llmRuntime == nil {
		return nil, fmt.Errorf("llm runtime is not configured")
	}
	runMeta, _ := team.GetRunMeta(ctx)
	loopConfig := a.historyCheckpointLoopConfig(routeOverride, runMeta, session)
	a.bindLiveUserInputSource(ctx, loopConfig)
	loop := agent.NewReActLoop(a.agent, a.llmRuntime, loopConfig)
	return loop.RunWithSessionOptions(ctx, prompt, session, agent.SessionRunOptionsFromContext(ctx))
}

func (a *SessionActor) continueLoop(ctx context.Context, session *Session, routeOverride *RunRouteOverride) (*agent.Result, error) {
	if a.agent == nil {
		return nil, fmt.Errorf("agent is not configured")
	}
	restoreOverrides := a.applyRunOverrides(routeOverride)
	defer restoreOverrides()
	if a.llmRuntime == nil {
		return nil, fmt.Errorf("llm runtime is not configured")
	}
	runMeta, _ := team.GetRunMeta(ctx)
	loopConfig := a.historyCheckpointLoopConfig(routeOverride, runMeta, session)
	a.bindLiveUserInputSource(ctx, loopConfig)
	loop := agent.NewReActLoop(a.agent, a.llmRuntime, loopConfig)
	return loop.ContinueWithSessionOptions(ctx, session, agent.SessionRunOptionsFromContext(ctx))
}

// applyRunOverrides applies request-scoped context and tool execution fields
// that are not part of the persisted session config. It returns a restore
// function that must run before the actor accepts its next turn.
func (a *SessionActor) applyRunOverrides(override *RunRouteOverride) func() {
	if a == nil || a.agent == nil || override == nil {
		return func() {}
	}
	cfg := a.agent.GetConfig()
	if cfg == nil {
		return func() {}
	}
	if cfg.Options == nil {
		cfg.Options = make(map[string]interface{})
	}
	keys := []string{"team_id", "task_id", llm.MetadataKeyDisableTools}
	type savedValue struct {
		value   interface{}
		present bool
	}
	saved := make(map[string]savedValue, len(keys))
	for _, key := range keys {
		value, present := cfg.Options[key]
		saved[key] = savedValue{value: value, present: present}
	}
	if value := strings.TrimSpace(override.TeamID); value != "" {
		cfg.Options["team_id"] = value
	}
	if value := strings.TrimSpace(override.TaskID); value != "" {
		cfg.Options["task_id"] = value
	}
	var previousPolicy *agent.ToolExecutionPolicy
	if override.DisableTools {
		previousPolicy = a.agent.GetToolExecutionPolicy()
		cfg.Options[llm.MetadataKeyDisableTools] = true
		a.agent.SetToolExecutionPolicy(agent.NewToolExecutionPolicy([]string{}, false))
	}
	return func() {
		for key, item := range saved {
			if item.present {
				cfg.Options[key] = item.value
			} else {
				delete(cfg.Options, key)
			}
		}
		if override.DisableTools {
			a.agent.SetToolExecutionPolicy(previousPolicy)
		}
	}
}

func (a *SessionActor) bindLiveUserInputSource(ctx context.Context, cfg *agent.LoopReActConfig) {
	if a == nil || cfg == nil {
		return
	}
	run, ok := sessionRunControlFromContext(ctx)
	if !ok || run == nil {
		return
	}
	cfg.LiveUserInputSource = func() agent.LiveUserInputBatch {
		return a.liveUserInputBatch(run)
	}
}

func cloneLoopConfigWithRouteOverride(base *agent.LoopReActConfig, routeOverride *RunRouteOverride) *agent.LoopReActConfig {
	if base == nil && routeOverride == nil {
		return nil
	}
	cfg := agent.LoopReActConfig{
		MaxSteps:             0,
		EnableThought:        true,
		EnableToolCalls:      true,
		EnableParallelTools:  true,
		MaxParallelToolCalls: 4,
		Temperature:          0.7,
		StopOnSuccess:        true,
		MaxIterations:        10,
	}
	if base != nil {
		cfg = *base
		cfg.Thinking = runtimetypes.CloneThinkingConfig(base.Thinking)
	}
	if routeOverride != nil {
		if value := strings.TrimSpace(routeOverride.Provider); value != "" {
			cfg.Provider = value
		}
		if value := strings.TrimSpace(routeOverride.Model); value != "" {
			cfg.Model = value
		}
		if value := strings.TrimSpace(routeOverride.ReasoningEffort); value != "" {
			cfg.ReasoningEffort = value
		}
		if routeOverride.MaxSteps > 0 {
			cfg.MaxSteps = routeOverride.MaxSteps
		}
		if routeOverride.Thinking != nil {
			cfg.Thinking = runtimetypes.CloneThinkingConfig(routeOverride.Thinking)
		}
	}
	return &cfg
}

func cloneLoopConfigForRun(base *agent.LoopReActConfig, routeOverride *RunRouteOverride, runMeta *team.RunMeta) *agent.LoopReActConfig {
	cfg := cloneLoopConfigWithRouteOverride(base, routeOverride)
	if cfg == nil {
		if runMeta == nil {
			return nil
		}
		cfg = &agent.LoopReActConfig{
			MaxSteps:             0,
			EnableThought:        true,
			EnableToolCalls:      true,
			EnableParallelTools:  true,
			MaxParallelToolCalls: 4,
			Temperature:          0.7,
			StopOnSuccess:        true,
			MaxIterations:        10,
		}
	}
	if runMeta != nil && runMeta.BudgetTokens > 0 {
		if hasBoundTeamTask(runMeta) {
			cfg.TurnBudgetTokens = stricterRunLimit(cfg.TurnBudgetTokens, runMeta.BudgetTokens)
		} else {
			cfg.TurnBudgetTokens = runMeta.BudgetTokens
		}
	}
	if runMeta != nil && runMeta.MaxToolCalls > 0 {
		cfg.MaxToolCalls = stricterRunLimit(cfg.MaxToolCalls, runMeta.MaxToolCalls)
	}
	if runMeta != nil && runMeta.MaxRunDuration > 0 {
		cfg.MaxRunDuration = stricterRunDuration(cfg.MaxRunDuration, runMeta.MaxRunDuration)
	}
	if runMeta != nil && runMeta.Deadline != nil && !runMeta.Deadline.IsZero() {
		remaining := time.Until(*runMeta.Deadline)
		if remaining <= 0 {
			remaining = time.Millisecond
		}
		cfg.MaxRunDuration = stricterRunDuration(cfg.MaxRunDuration, remaining)
	}
	// complete_task is a Team task terminal protocol, not a reusable session
	// default. A profile, persisted session, or lightweight subagent_spawn RunMeta
	// may still contain the legacy value, but enforcing it without both TeamID
	// and CurrentTaskID would require tools that are intentionally hidden outside
	// an active Team task. Start from none, then accept an explicit per-run Team
	// assignment injected by WorkerRunner.
	cfg.CompletionRequirement = agent.CompletionRequirementNone
	if runMeta != nil && strings.TrimSpace(runMeta.CompletionRequirement) != "" {
		requirement := agent.NormalizeCompletionRequirement(team.EffectiveCompletionRequirement(runMeta))
		if requirement != agent.CompletionRequirementCompleteTask || hasBoundTeamTask(runMeta) {
			cfg.CompletionRequirement = requirement
		}
	}
	return cfg
}

func stricterRunLimit(current, limit int) int {
	if limit <= 0 {
		return current
	}
	if current <= 0 || limit < current {
		return limit
	}
	return current
}

func stricterRunDuration(current, limit time.Duration) time.Duration {
	if limit <= 0 {
		return current
	}
	if current <= 0 || limit < current {
		return limit
	}
	return current
}

func hasBoundTeamTask(runMeta *team.RunMeta) bool {
	return runMeta != nil &&
		runMeta.Team != nil &&
		strings.TrimSpace(runMeta.Team.TeamID) != "" &&
		strings.TrimSpace(runMeta.Team.CurrentTaskID) != ""
}

func runRouteOverrideFromRunMeta(runMeta *team.RunMeta) *RunRouteOverride {
	route := team.TaskExecutionRouteFromRunMeta(runMeta)
	if route == nil {
		return nil
	}
	override := &RunRouteOverride{
		Provider:        strings.TrimSpace(route.Provider),
		Model:           strings.TrimSpace(route.Model),
		ReasoningEffort: strings.TrimSpace(route.ReasoningEffort),
	}
	if override.Provider == "" && override.Model == "" && override.ReasoningEffort == "" {
		return nil
	}
	return override
}

func (a *SessionActor) tryRouteSkill(ctx context.Context, prompt string, session *Session) (*agent.Result, bool, error) {
	if a == nil || a.agent == nil {
		return nil, false, nil
	}
	if runMeta, ok := team.GetRunMeta(ctx); ok && runMeta != nil && runMeta.Team != nil && strings.TrimSpace(runMeta.Team.TeamID) != "" {
		return nil, false, nil
	}
	router := a.agent.GetSkillRouter()
	executor := a.agent.GetSkillExecutor()
	if router == nil || executor == nil {
		return nil, false, nil
	}
	routes := router.RouteDirect(ctx, prompt)
	if len(routes) == 0 || routes[0] == nil || routes[0].Skill == nil {
		return nil, false, nil
	}
	// SK-3：执行前刷新隐式调用判定索引，保证与当前技能面一致。
	executor.RefreshImplicitInvocationIndex()
	req := runtimetypes.NewRequest(prompt)
	req.History = routeHistoryForSkillPrompt(session, prompt)
	req.Metadata.Set("permissions", []string{"*"})
	skillResult, err := executor.Execute(llm.WithBusinessSession(ctx, RequestSession(ctx, session)), routes[0].Skill, req)
	if err != nil {
		return &agent.Result{
			Success:  false,
			Output:   "",
			Skill:    routes[0].Skill.Name,
			Duration: req.Duration,
			Error:    err.Error(),
		}, true, err
	}
	if skillResult == nil {
		return &agent.Result{
			Success:  false,
			Output:   "",
			Skill:    routes[0].Skill.Name,
			Duration: req.Duration,
			Error:    "skill execution returned nil result",
		}, true, fmt.Errorf("skill execution returned nil result")
	}
	a.publishSkillInvocations(skillResult.ImplicitInvocations)
	if skillResult.Success {
		session.AddMessage(*runtimetypes.NewAssistantMessage(skillResult.Output))
	}
	req.MarkCompleted()
	return &agent.Result{
		Success:      skillResult.Success,
		Output:       skillResult.Output,
		Observations: skillResult.Observations,
		Skill:        routes[0].Skill.Name,
		Usage:        skillResult.Usage,
		Duration:     req.Duration,
		Error:        skillResult.Error,
	}, true, nil
}

// publishSkillInvocations 把技能回合命中的隐式调用发布为 skills.invoked（SK-3）。
// 与 skills API 口径一致：事件本身是总线级（Event.SessionID 留空，避免被 A 通道
// 记为未落盘丢弃），会话归属只写进载荷 session_id。
func (a *SessionActor) publishSkillInvocations(invocations []runtimeskill.ImplicitInvocation) {
	if a == nil || a.eventBus == nil || len(invocations) == 0 {
		return
	}
	for _, inv := range runtimeskill.DedupeInvocations(invocations) {
		payload := runtimeskill.SkillInvokedEventPayload(inv)
		if a.id != "" {
			payload["session_id"] = a.id
		}
		a.eventBus.Publish(runtimeevents.Event{
			Type:      runtimeskill.SkillInvokedEventType,
			AgentName: "chat-actor",
			Payload:   payload,
		})
	}
}

func routeHistoryForSkillPrompt(session *Session, prompt string) []runtimetypes.Message {
	if session == nil {
		return nil
	}
	history := session.GetMessages()
	if len(history) == 0 {
		return nil
	}
	last := history[len(history)-1]
	if last.Role == "user" && last.Content == prompt {
		history = history[:len(history)-1]
	}
	cloned := make([]runtimetypes.Message, len(history))
	for i := range history {
		cloned[i] = *history[i].Clone()
	}
	return cloned
}

func shouldAppendUserPromptMessage(last *runtimetypes.Message, prepared *runtimetypes.Message) bool {
	if prepared == nil {
		return false
	}
	if last == nil {
		return true
	}
	if last.Role != "user" || last.Content != prepared.Content {
		return true
	}
	if llm.MessageHasLocalInputImages(prepared) && !llm.MessageHasLocalInputImages(last) {
		return true
	}
	return false
}

// repairTrailingUserPromptTurnID repairs the CLI's eager user-row write after
// actor admission has selected the authoritative turn. The caller must first
// exclude rows owned by an admitted turn.
func repairTrailingUserPromptTurnID(session *Session, prepared *runtimetypes.Message, turnID string) bool {
	if session == nil || prepared == nil || strings.TrimSpace(turnID) == "" {
		return false
	}
	last := session.LastMessage()
	if last == nil || last.Role != "user" || last.Content != prepared.Content ||
		llm.MessageHasLocalInputImages(last) != llm.MessageHasLocalInputImages(prepared) {
		return false
	}
	existing := strings.TrimSpace(runtimetypes.TurnID(*last))
	if existing == strings.TrimSpace(turnID) {
		return false
	}
	history := session.visibleHistory()
	if len(history) == 0 {
		return false
	}
	index := len(history) - 1
	updated := history[index].Clone()
	if updated.Metadata == nil {
		updated.Metadata = runtimetypes.NewMetadata()
	}
	// This repair intentionally replaces a provisional CLI ID. StampMessageTurnID
	// only fills missing identities, which is not sufficient for this recovery.
	updated.Metadata.Set(runtimetypes.MetadataKeyTurnID, strings.TrimSpace(turnID))
	session.History[index] = *updated
	return true
}

func shouldRollbackFailedPrompt(execErr error, result *agent.Result, resume bool, appendedPrompt bool) bool {
	if execErr == nil || resume || !appendedPrompt {
		return false
	}
	if result == nil {
		return true
	}
	return strings.TrimSpace(result.Output) == "" && len(result.Observations) == 0
}

func (a *SessionActor) rollbackLastUserPrompt(ctx context.Context, session *Session, ids []string) error {
	if a == nil || session == nil || len(ids) == 0 {
		return nil
	}
	history := session.GetMessages()
	start := len(history) - len(ids)
	if start < 0 {
		return nil
	}
	p := session.RequestProgress()
	// Only withdraw this exact, still-unconsumed submission. A later
	// same-text input must not be mistaken for the failed one.
	for i, msg := range history[start:] {
		if runtimetypes.MessageID(msg) != ids[i] || !p.Inputs.Pending(msg) {
			return nil
		}
	}
	next := session.CloneForMetadataUpdate()
	replaceSessionHistoryAndAdvancePromptCacheEpoch(next, history[:start])
	p.Inputs = maps.Clone(p.Inputs)
	for _, id := range ids {
		delete(p.Inputs, id)
	}
	next.SetContext(historyguard.RequestProgressKey, p)
	next.MarkHistoryTruncatedAt(history[start], false, len(history)+256)
	next.withdrawPrompt = true
	if err := a.persistSession(ctx, next); err != nil {
		return err
	}
	*session = *next
	return nil
}

func countRuntimeChatContextTokens(llmRuntime *llm.LLMRuntime, messages []runtimetypes.Message) int {
	if len(messages) == 0 {
		return 0
	}
	if llmRuntime != nil {
		if count := llmRuntime.CountMessagesTokens(messages); count > 0 {
			return count
		}
	}
	// No runtime available: use the calibrated fallback estimator instead of
	// byte-length/4 (which under-counts CJK and over-counts nothing else).
	return tokenestimate.EstimateMessages(messages, tokenestimate.ProfileGeneric)
}

func runtimeSessionObservedTokenUsage(session *Session) int {
	value, _ := runtimeSessionObservedContextTokenUsage(session)
	return value
}

func runtimeSessionObservedContextTokenUsage(session *Session) (int, bool) {
	if session == nil {
		return 0, false
	}
	value, ok := session.GetContext(aicliRuntimeContextTokenCountKey)
	if !ok {
		return 0, false
	}
	return runtimeContextIntValue(value), true
}

func setRuntimeSessionObservedTokenUsage(session *Session, value int) {
	if session == nil {
		return
	}
	if session.Metadata.Context == nil {
		session.Metadata.Context = make(map[string]interface{})
	}
	if value > 0 {
		session.Metadata.Context[aicliRuntimeContextCanonicalTokenCountKey] = value
		session.Metadata.Context[aicliRuntimeContextTokenCountKey] = value
		return
	}
	delete(session.Metadata.Context, aicliRuntimeContextCanonicalTokenCountKey)
	delete(session.Metadata.Context, aicliRuntimeContextTokenCountKey)
}

// storeRuntimeSessionContextObservation persists one provider-observed anchor
// (with its prompt identity) into the runtime session. Called once per LLM
// call from the loop; the plain token-count key stays for compatibility.
func storeRuntimeSessionContextObservation(session *Session, observation contextledger.Observation) {
	if session == nil {
		return
	}
	setRuntimeSessionObservedTokenUsage(session, observation.PromptTokens)
	if session.Metadata.Context == nil {
		session.Metadata.Context = make(map[string]interface{})
	}
	ctx := session.Metadata.Context
	ctx[aicliRuntimeContextTokenFingerprintKey] = observation.Fingerprint
	ctx[aicliRuntimeContextTokenMessageCountKey] = observation.MessageCount
	ctx[aicliRuntimeContextTokenMessageEstimateKey] = observation.MessageEstimate
	ctx[aicliRuntimeContextTokenToolFingerprintKey] = observation.ToolFingerprint
	ctx[aicliRuntimeContextTokenEpochKey] = observation.Epoch
	ctx[aicliRuntimeContextTokenProviderKey] = observation.Provider
	ctx[aicliRuntimeContextTokenModelKey] = observation.Model
}

// loadRuntimeSessionContextObservation reads a structurally verifiable anchor.
// Legacy anchors that only carry a token count return false; callers fall back
// to the legacy max(anchor, estimate) behavior for those.
func loadRuntimeSessionContextObservation(session *Session) (contextledger.Observation, bool) {
	if session == nil || session.Metadata.Context == nil {
		return contextledger.Observation{}, false
	}
	ctx := session.Metadata.Context
	observation := contextledger.Observation{
		PromptTokens:    contextIntValue(ctx, aicliRuntimeContextTokenCountKey),
		MessageEstimate: contextIntValue(ctx, aicliRuntimeContextTokenMessageEstimateKey),
		Fingerprint:     contextStringValue(ctx, aicliRuntimeContextTokenFingerprintKey),
		MessageCount:    contextIntValue(ctx, aicliRuntimeContextTokenMessageCountKey),
		ToolFingerprint: contextStringValue(ctx, aicliRuntimeContextTokenToolFingerprintKey),
		Epoch:           contextIntValue(ctx, aicliRuntimeContextTokenEpochKey),
		Provider:        contextStringValue(ctx, aicliRuntimeContextTokenProviderKey),
		Model:           contextStringValue(ctx, aicliRuntimeContextTokenModelKey),
		Source:          contextledger.SourceProviderReported,
	}
	if !observation.Valid() {
		return contextledger.Observation{}, false
	}
	return observation, true
}

// RuntimeContextAnchorFingerprintKey marks a structured, loop-written context
// anchor in the runtime session context (see
// storeRuntimeSessionContextObservation).
const RuntimeContextAnchorFingerprintKey = aicliRuntimeContextTokenFingerprintKey

// HasRuntimeSessionContextAnchor reports whether the runtime session carries a
// structured context anchor written per LLM call by the ReAct loop. Hosts that
// sync a display-oriented context size back into the session (the CLI session
// snapshot) must not clobber the anchor: it is prompt-identity verified while
// the display value may be a provider total or a local estimate.
func HasRuntimeSessionContextAnchor(session *Session) bool {
	if session == nil || session.Metadata.Context == nil {
		return false
	}
	_, ok := session.Metadata.Context[aicliRuntimeContextTokenFingerprintKey]
	return ok
}

// runtimeSessionActiveContextTokens returns the pre-turn context measurement.
// It uses the same anchored projection as the ReAct loop: provider anchor +
// estimated delta, floored by the local full estimate. Legacy token-count-only
// anchors keep the historical max(anchor + pending, estimate) behavior.
func runtimeSessionActiveContextTokens(runtime *llm.LLMRuntime, session *Session, history []runtimetypes.Message, toolSchemaTokens int, toolFingerprint, provider, model string) (int, bool) {
	messageEstimate := countRuntimeChatContextTokens(runtime, history)
	if toolSchemaTokens < 0 {
		toolSchemaTokens = 0
	}
	estimate := messageEstimate + toolSchemaTokens

	observation, ok := loadRuntimeSessionContextObservation(session)
	if !ok {
		if observed, hasObserved := runtimeSessionObservedContextTokenUsage(session); hasObserved && observed > 0 {
			observed += countRuntimeChatPendingTokensAfterLastModelGenerated(runtime, history)
			if estimate > observed {
				observed = estimate
			}
			return observed, true
		}
		return estimate, false
	}

	epoch := contextIntValue(session.Metadata.Context, agent.PromptCacheEpochSessionContextKey)
	projection := contextledger.Project(observation, true, agent.PromptMessageFingerprint, contextledger.ProjectInput{
		Messages:        history,
		MessageEstimate: messageEstimate,
		ToolTokens:      toolSchemaTokens,
		ToolFingerprint: toolFingerprint,
		Epoch:           epoch,
		Provider:        provider,
		Model:           model,
	})
	return projection.Tokens, true
}

func countRuntimeChatPendingTokensAfterLastModelGenerated(runtime *llm.LLMRuntime, history []runtimetypes.Message) int {
	lastAssistant := -1
	for index := len(history) - 1; index >= 0; index-- {
		if history[index].Role == "assistant" {
			lastAssistant = index
			break
		}
	}
	if lastAssistant < 0 || lastAssistant >= len(history)-1 {
		return 0
	}
	pending := make([]runtimetypes.Message, 0, len(history)-lastAssistant-1)
	for _, message := range history[lastAssistant+1:] {
		if strings.EqualFold(message.Metadata.GetString("context_stage", ""), "compaction") {
			continue
		}
		pending = append(pending, message)
	}
	return countRuntimeChatContextTokens(runtime, pending)
}

func runtimeContextIntValue(value interface{}) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int8:
		return int(typed)
	case int16:
		return int(typed)
	case int32:
		return int(typed)
	case int64:
		return int(typed)
	case uint:
		return int(typed)
	case uint8:
		return int(typed)
	case uint16:
		return int(typed)
	case uint32:
		return int(typed)
	case uint64:
		return int(typed)
	case float32:
		return int(typed)
	case float64:
		return int(typed)
	case json.Number:
		if parsed, err := typed.Int64(); err == nil {
			return int(parsed)
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(typed)); err == nil {
			return parsed
		}
	default:
		return 0
	}
	return 0
}

// Pre-turn compaction is best effort unless the provider explicitly rejected
// this history. Return that error to the normal run finalizer, not a second call.
func (a *SessionActor) maybeAutoCompactSession(ctx context.Context, session *Session, turnID string, runMeta *team.RunMeta, resume bool) error {
	if a == nil || session == nil || a.llmRuntime == nil || a.agent == nil {
		return nil
	}

	payload := map[string]interface{}{
		"session_id":     a.id,
		"turn_id":        turnID,
		"phase":          compactruntime.PhasePreTurn,
		"mode":           compactruntime.ModeAuto,
		"requested_mode": compactruntime.ModeAuto,
	}
	if resume {
		payload["reason"] = "resume_run"
		a.publish(runtimeevents.Event{
			Type:      EventSessionCompactSkipped,
			SessionID: a.id,
			TraceID:   turnID,
			Payload:   payload,
		})
		return nil
	}

	state, _ := a.StateSummary()
	switch {
	case state.PendingTool:
		payload["reason"] = "pending_tool"
	case state.PendingApproval:
		payload["reason"] = "pending_approval"
	case state.PendingQuestion:
		payload["reason"] = "pending_question"
	}
	if payload["reason"] != nil {
		a.publish(runtimeevents.Event{
			Type:      EventSessionCompactSkipped,
			SessionID: a.id,
			TraceID:   turnID,
			Payload:   payload,
		})
		return nil
	}

	history := session.GetMessages()
	manager := a.agent.GetContextManager()
	keepRecent := 0
	cfg := a.agent.GetConfig()
	if manager != nil {
		keepRecent = manager.Budget.KeepRecentMessages
	}

	taskID := a.id
	if runMeta != nil && runMeta.Team != nil && strings.TrimSpace(runMeta.Team.CurrentTaskID) != "" {
		taskID = strings.TrimSpace(runMeta.Team.CurrentTaskID)
	}

	if allow, blockMsg := a.dispatchPreCompactHook(ctx, payload); !allow {
		payload["reason"] = "pre_compact_hook_blocked"
		if strings.TrimSpace(blockMsg) != "" {
			payload["hook_message"] = strings.TrimSpace(blockMsg)
		}
		a.publish(runtimeevents.Event{
			Type:      EventSessionCompactSkipped,
			SessionID: a.id,
			TraceID:   turnID,
			Payload:   payload,
		})
		return nil
	}

	// The compaction trigger must measure the same quantity as the prompt
	// preflight gate (messages + tool schemas against window − reserved output);
	// otherwise a history reads "below_limit" and the next provider request is
	// still rejected before it is sent (2026-09-28 incident).
	compactProvider := firstNonEmpty(chatActorConfigValue(cfg, "provider"), a.llmRuntime.DefaultProvider())
	compactModel := firstNonEmpty(chatActorConfigValue(cfg, "model"), a.llmRuntime.DefaultModel())
	runtime := compactruntime.New(a.llmRuntime, manager)
	compactRequest := compactruntime.Request{
		HandoffWrite:       a.agent.HandoffWrite,
		SummaryContext:     agent.CompactSummaryContext(ctx, cfg.UserContext),
		Session:            RequestSession(ctx, session),
		SessionID:          a.id,
		TaskID:             taskID,
		Provider:           compactProvider,
		Model:              compactModel,
		History:            history,
		Inputs:             session.RequestProgress().Inputs,
		PendingInput:       true,
		KeepRecentMessages: keepRecent,
		Phase:              compactruntime.PhasePreTurn,
		Tools:              a.compactToolSurface(ctx, turnID),
	}
	projected := a.applyCompactProjection(session, &compactRequest, payload)
	// Prefer the durable pre-turn checkpoint. The loop also checks before
	// each model call for resumed runs and continuations within one turn.
	if provider, model, spec, ok := llm.ResolveRuntimeModelCapability(a.llmRuntime, compactProvider, compactModel); ok {
		account := llm.BudgetFor(session.RequestProgress(), provider, spec.SessionPolicy, projected)
		ctx = historyguard.WithBudgetRequest(ctx, account)
		hits, err := account.CompactDecision(ctx, model, spec.AutoCompactRoundMode, spec.AutoCompactRoundLimit)
		if err != nil {
			return err
		}
		if len(hits) > 0 {
			compactRequest.Force = true
			compactRequest.TriggerReason = hits[0]
			payload["trigger_reasons"] = hits
			payload["trigger_reason"] = "round_limit"
			if strings.HasPrefix(hits[0], "session_") {
				payload["trigger_reason"] = hits[0]
			}
			payload["auto_compact_round_mode"] = firstNonEmpty(spec.AutoCompactRoundMode, "turn")
			payload["auto_compact_round_limit"] = spec.AutoCompactRoundLimit
		}
	}
	result, status, err := runtime.MaybeCompact(ctx, compactRequest)
	if status.CompactSessionStrategy != "" {
		payload[llm.CompactStrategyKey] = status.CompactSessionStrategy
	}
	if status.NativeFallbackReason != "" {
		payload["fallback_from_mode"] = compactruntime.ModeNative
		payload["fallback_reason"] = status.NativeFallbackReason
	}
	payload["reason"] = status.Reason
	payload["mode"] = status.Mode
	payload["token_before"] = status.TokenBefore
	payload["trigger_token_limit"] = status.TriggerTokenLimit
	payload["max_context_tokens"] = status.MaxContextTokens
	payload["provider"] = status.ResolvedProvider
	payload["model"] = status.ResolvedModel

	if status.TriggerTokenLimit > 0 && (compactRequest.Force || status.TokenBefore > status.TriggerTokenLimit) {
		if payload["trigger_reason"] == nil {
			payload["trigger_reason"] = "context_limit"
		}
		a.publish(runtimeevents.Event{
			Type:      EventSessionCompactStarted,
			SessionID: a.id,
			TraceID:   turnID,
			Payload:   cloneEventPayload(payload),
		})
	}

	if err != nil {
		status.AddFailureFields(payload, err, "session_compaction_failed")
		a.publish(runtimeevents.Event{
			Type:      EventSessionCompactFailed,
			SessionID: a.id,
			TraceID:   turnID,
			Payload:   payload,
		})
		if strings.HasPrefix(compactRequest.TriggerReason, "session_") {
			return fmt.Errorf("%w: handoff failed: %w", historyguard.ErrBudgetBlocked, err)
		}
		if llm.IsHistoryRejection(err) || llm.IsBudgetBlocked(err) {
			return err
		}
		return nil
	}
	if result == nil {
		a.publish(runtimeevents.Event{
			Type:      EventSessionCompactSkipped,
			SessionID: a.id,
			TraceID:   turnID,
			Payload:   payload,
		})
		if strings.HasPrefix(compactRequest.TriggerReason, "session_") {
			return fmt.Errorf("%w: handoff skipped: %s", historyguard.ErrBudgetBlocked, status.Reason)
		}
		return nil
	}

	a.reconcileCompactResult(ctx, session, result)
	// Capture root title before history rewrite for diagnostic lineage;
	// ReplaceHistory keeps the sticky derived/manual title unchanged.
	rootTitleHint := session.CompactRootTitleCandidate()
	titleSnapshot := snapshotSessionTitleState(session)
	// The replacement must land in the durable prompt projection verbatim:
	// without the flag the store may treat it as a stale window and rebuild
	// the projection from the append-only canonical transcript, resurrecting
	// pre-compaction messages on the next Load (2026-10-13 incident).
	undoHistory := session.ApplyCompactResult(result.ReplacementHistory, result)
	// Explicit session compaction rewrites an already-cacheable prefix outside
	// ReActLoop. Advance the same durable generation that RunWithSession reads
	// before the replacement history can be persisted.
	// Compact rewrites history in place; record parent/root lineage + generation
	// as diagnostics without changing the user-visible title.
	session.ApplyCompactTitleLineage(session.ID, rootTitleHint)
	if persistErr := a.persistSession(ctx, session); persistErr != nil {
		undoHistory()
		restoreSessionTitleState(session, titleSnapshot)
		payload["error"] = persistErr.Error()
		a.publish(runtimeevents.Event{
			Type:      EventSessionCompactFailed,
			SessionID: a.id,
			TraceID:   turnID,
			Payload:   payload,
		})
		if strings.HasPrefix(compactRequest.TriggerReason, "session_") || llm.IsBudgetBlocked(persistErr) {
			return fmt.Errorf("%w: handoff checkpoint: %w", historyguard.ErrBudgetBlocked, persistErr)
		}
		return nil
	}

	userEcho := result.PublishCommitted()
	session.RequestProgress().AddEventSnapshot(payload, status.ResolvedProvider, status.ResolvedModel)
	historyguard.IndexWindow(a.agent.GetConfig().UserContext.Inject(session.visibleHistory())).AddEventSnapshot(payload)
	payload["token_after"] = result.TokenAfter
	payload["compacted_messages"] = result.CompactedMessages
	payload["message_count_after"] = len(result.ReplacementHistory)
	// Compaction replaces the prompt projection; the canonical transcript is
	// append-only and is not truncated by this path. Memory extraction still
	// reads canonical rows, so this event must not invalidate canonical-derived
	// memory.
	payload["canonical_transcript_changed"] = false
	payload["session_generation"] = session.SessionGeneration
	if gen := contextIntValue(session.Metadata.Context, ContextCompactGeneration); gen > 0 {
		payload["compact_generation"] = gen
	}
	if rootTitle := contextStringValue(session.Metadata.Context, ContextCompactRootTitle); rootTitle != "" {
		payload["compact_root_title"] = rootTitle
	}
	if len(result.CheckpointIDs) > 0 {
		payload["checkpoint_ids"] = append([]string(nil), result.CheckpointIDs...)
		payload["checkpoint_id"] = result.CheckpointIDs[len(result.CheckpointIDs)-1]
	}
	a.publish(runtimeevents.Event{
		Type:          EventSessionCompactCompleted,
		SessionID:     a.id,
		TraceID:       turnID,
		Payload:       payload,
		LocalUserEcho: userEcho,
	})
	// Codex emits SessionStart(source=compact) after compaction. The runtime
	// has no separate session-start entry point here, so mark the next turn.
	session.SetContext(ContextPendingSessionStartSource, "compact")
	session.SetContext(sessionHookStartedContextKey, nil)
	if err := a.persistSession(ctx, session); err != nil {
		logpkg.Warnf("persist compact session-start marker failed: session=%s error=%v", a.id, err)
	}
	a.dispatchPostCompactHook(ctx, payload)
	a.publishCompactReconciliation(turnID, result)
	return nil
}

// Match the loop's anchor and send budget without putting the frozen user
// context in the history that gets summarized or committed.
func (a *SessionActor) applyCompactProjection(session *Session, req *compactruntime.Request, payload map[string]any) []runtimetypes.Message {
	req.OmitTools = a.agent.OmitToolSurface()
	if req.OmitTools {
		req.Tools = nil
	}
	req.CountTokens = a.llmRuntime.CountMessagesTokens
	req.InputBudget, req.ToolSchemaTokens = agent.CompactTriggerBudget(a.llmRuntime, a.agent, req.Tools)
	prefix := a.agent.GetConfig().UserContext
	limit := compactReplacementTokenLimit(req.InputBudget, req.ToolSchemaTokens)
	req.ReplacementTokenLimit = prefix.HistoryBudget(limit, req.CountTokens)
	projected := prefix.Inject(req.History)
	req.ObservedTokens, req.HasObservedTokens = runtimeSessionActiveContextTokens(
		a.llmRuntime, session, projected, req.ToolSchemaTokens,
		agent.ToolDefinitionsFingerprint(req.Tools), req.Provider, req.Model,
	)
	// Even without a provider anchor the full estimate includes the prefix
	// and tools. Falling back to CountTokens(req.History) would lose the former.
	if len(projected) != len(req.History) {
		req.HasObservedTokens = true
	}
	payload["effective_input_budget"] = req.InputBudget
	payload["tool_schema_tokens"] = req.ToolSchemaTokens
	payload["replacement_token_limit"] = req.ReplacementTokenLimit
	payload["token_before_includes_tools"] = req.HasObservedTokens && req.ToolSchemaTokens > 0
	return projected
}

// compactReplacementTokenLimit fits a compaction replacement to the provider
// send gate: the enforced input budget minus the frozen tool surface's share.
// 0 means "not resolvable" and leaves the adapter's own replacement ceiling in
// place. Without it a pre-turn replacement could still exceed the gate the
// following request is measured against.
func compactReplacementTokenLimit(inputBudget, toolSchemaTokens int) int {
	if inputBudget > toolSchemaTokens {
		return inputBudget - toolSchemaTokens
	}
	return 0
}

func (a *SessionActor) compactToolSurface(ctx context.Context, turnID string) []runtimetypes.ToolDefinition {
	if a == nil || strings.TrimSpace(turnID) == "" {
		return nil
	}
	snapshot := a.turnToolSurfaceSnapshot(turnID)
	if snapshot == nil {
		return nil
	}
	tools, cached, err := snapshot.LoadTurnToolSurface(ctx)
	if err != nil || !cached || len(tools) == 0 {
		return nil
	}
	// The raw snapshot can predate a Profile switch or memory revocation.
	current, _ := a.agent.RevalidateToolSurface(tools, nil)
	return current
}

func (a *SessionActor) runManualCompact(
	ctx context.Context,
	session *Session,
	requestedMode string,
) (*compactruntime.Result, compactruntime.Status, error) {
	return a.runCompactWithTriggerReason(ctx, session, requestedMode, "manual")
}

func (a *SessionActor) runCompactWithTriggerReason(
	ctx context.Context,
	session *Session,
	requestedMode string,
	triggerReason string,
) (*compactruntime.Result, compactruntime.Status, error) {
	status := compactruntime.Status{
		Mode:  strings.TrimSpace(requestedMode),
		Phase: compactruntime.PhasePreTurn,
	}
	if a == nil || session == nil {
		status.Reason = "session_unavailable"
		return nil, status, fmt.Errorf("session actor is not ready")
	}
	if a.llmRuntime == nil || a.agent == nil {
		status.Reason = "runtime_unavailable"
		return nil, status, fmt.Errorf("llm runtime is not configured")
	}

	triggerReason = firstNonEmpty(triggerReason, "manual")
	payload := map[string]interface{}{
		"session_id": a.id,
		"phase":      compactruntime.PhasePreTurn,
		"mode":       strings.TrimSpace(requestedMode),
		"manual":     triggerReason == "manual",
		"forced":     true,
	}
	if payload["mode"] == "" {
		payload["mode"] = compactruntime.ModeAuto
	}
	payload["requested_mode"] = payload["mode"]
	payload["trigger_reason"] = triggerReason

	state, _ := a.StateSummary()
	switch {
	case state.PendingTool:
		status.Reason = "pending_tool"
	case state.PendingApproval:
		status.Reason = "pending_approval"
	case state.PendingQuestion:
		status.Reason = "pending_question"
	}
	if status.Reason != "" {
		payload["reason"] = status.Reason
		a.publish(runtimeevents.Event{
			Type:      EventSessionCompactSkipped,
			SessionID: a.id,
			TraceID:   "compact_" + uuid.NewString(),
			Payload:   payload,
		})
		return nil, status, nil
	}

	traceID := "compact_" + uuid.NewString()
	if allow, blockMsg := a.dispatchPreCompactHook(ctx, payload); !allow {
		status.Reason = "pre_compact_hook_blocked"
		payload["reason"] = status.Reason
		if strings.TrimSpace(blockMsg) != "" {
			payload["hook_message"] = strings.TrimSpace(blockMsg)
		}
		a.publish(runtimeevents.Event{
			Type:      EventSessionCompactSkipped,
			SessionID: a.id,
			TraceID:   traceID,
			Payload:   payload,
		})
		return nil, status, nil
	}

	manager := a.agent.GetContextManager()
	RecoverCompactLedger(ctx, a.sessionStore, session, manager)
	keepRecent := 0
	cfg := a.agent.GetConfig()
	if manager != nil {
		keepRecent = manager.Budget.KeepRecentMessages
	}

	taskID := a.id
	runtime := compactruntime.New(a.llmRuntime, manager)
	requestedMode = strings.TrimSpace(requestedMode)
	compactRequest := compactruntime.Request{
		HandoffWrite:       a.agent.HandoffWrite,
		SummaryContext:     agent.CompactSummaryContext(ctx, cfg.UserContext),
		Session:            RequestSession(ctx, session),
		TriggerReason:      triggerReason,
		SessionID:          a.id,
		TaskID:             taskID,
		Provider:           firstNonEmpty(chatActorConfigValue(cfg, "provider"), a.llmRuntime.DefaultProvider()),
		Model:              firstNonEmpty(chatActorConfigValue(cfg, "model"), a.llmRuntime.DefaultModel()),
		Mode:               requestedMode,
		Force:              true,
		History:            session.GetMessages(),
		Inputs:             session.RequestProgress().Inputs,
		KeepRecentMessages: keepRecent,
		Phase:              compactruntime.PhasePreTurn,
		Tools:              a.compactToolSurface(ctx, traceID),
	}
	a.applyCompactProjection(session, &compactRequest, payload)
	ctx = WithBudgetOwner(ctx, a.sessionStore, a.id)
	if provider, _, spec, ok := llm.ResolveRuntimeModelCapability(a.llmRuntime, compactRequest.Provider, compactRequest.Model); ok {
		ctx = historyguard.WithBudgetRequest(ctx, llm.BudgetFor(session.RequestProgress(), provider, spec.SessionPolicy, compactRequest.History))
	}
	result, status, err := runtime.MaybeCompact(ctx, compactRequest)
	if status.CompactSessionStrategy != "" {
		payload[llm.CompactStrategyKey] = status.CompactSessionStrategy
	}
	if status.NativeFallbackReason != "" {
		payload["fallback_from_mode"] = compactruntime.ModeNative
		payload["fallback_reason"] = status.NativeFallbackReason
	}
	payload["reason"] = status.Reason
	payload["mode"] = status.Mode
	payload["token_before"] = status.TokenBefore
	payload["trigger_token_limit"] = status.TriggerTokenLimit
	payload["max_context_tokens"] = status.MaxContextTokens
	payload["provider"] = status.ResolvedProvider
	payload["model"] = status.ResolvedModel

	a.publish(runtimeevents.Event{
		Type:      EventSessionCompactStarted,
		SessionID: a.id,
		TraceID:   traceID,
		Payload:   cloneEventPayload(payload),
	})

	if err != nil {
		status.AddFailureFields(payload, err, "session_compaction_failed")
		a.publish(runtimeevents.Event{
			Type:      EventSessionCompactFailed,
			SessionID: a.id,
			TraceID:   traceID,
			Payload:   payload,
		})
		return nil, status, err
	}
	if result == nil {
		a.publish(runtimeevents.Event{
			Type:      EventSessionCompactSkipped,
			SessionID: a.id,
			TraceID:   traceID,
			Payload:   payload,
		})
		return nil, status, nil
	}

	a.reconcileCompactResult(ctx, session, result)
	// Capture root title before history rewrite for diagnostic lineage;
	// ReplaceHistory keeps the sticky derived/manual title unchanged.
	rootTitleHint := session.CompactRootTitleCandidate()
	titleSnapshot := snapshotSessionTitleState(session)
	// See the auto-compaction path above: persist the replacement verbatim.
	undoHistory := session.ApplyCompactResult(result.ReplacementHistory, result)
	// Keep explicit actor-side compaction on the same durable cache-generation
	// lane as automatic ReAct session recovery.
	// Compact rewrites history in place; record parent/root lineage + generation
	// as diagnostics without changing the user-visible title.
	session.ApplyCompactTitleLineage(session.ID, rootTitleHint)
	if persistErr := a.persistSession(ctx, session); persistErr != nil {
		undoHistory()
		restoreSessionTitleState(session, titleSnapshot)
		payload["error"] = persistErr.Error()
		a.publish(runtimeevents.Event{
			Type:      EventSessionCompactFailed,
			SessionID: a.id,
			TraceID:   traceID,
			Payload:   payload,
		})
		return nil, status, persistErr
	}

	userEcho := result.PublishCommitted()
	if triggerReason == "manual" {
		userEcho = nil
	} else if turnID := agent.TurnIDFromContext(ctx); turnID != "" {
		// Preflight recovery belongs to the running turn, not the compact trace.
		payload["turn_id"] = turnID
	}
	session.RequestProgress().AddEventSnapshot(payload, status.ResolvedProvider, status.ResolvedModel)
	historyguard.IndexWindow(a.agent.GetConfig().UserContext.Inject(session.visibleHistory())).AddEventSnapshot(payload)
	payload["token_after"] = result.TokenAfter
	payload["compacted_messages"] = result.CompactedMessages
	payload["message_count_after"] = len(result.ReplacementHistory)
	payload["canonical_transcript_changed"] = false
	payload["session_generation"] = session.SessionGeneration
	if gen := contextIntValue(session.Metadata.Context, ContextCompactGeneration); gen > 0 {
		payload["compact_generation"] = gen
	}
	if rootTitle := contextStringValue(session.Metadata.Context, ContextCompactRootTitle); rootTitle != "" {
		payload["compact_root_title"] = rootTitle
	}
	if len(result.CheckpointIDs) > 0 {
		payload["checkpoint_ids"] = append([]string(nil), result.CheckpointIDs...)
		payload["checkpoint_id"] = result.CheckpointIDs[len(result.CheckpointIDs)-1]
	}
	a.publish(runtimeevents.Event{
		Type:          EventSessionCompactCompleted,
		SessionID:     a.id,
		TraceID:       traceID,
		Payload:       payload,
		LocalUserEcho: userEcho,
	})
	session.SetContext(ContextPendingSessionStartSource, "compact")
	session.SetContext(sessionHookStartedContextKey, nil)
	if err := a.persistSession(ctx, session); err != nil {
		logpkg.Warnf("persist compact session-start marker failed: session=%s error=%v", a.id, err)
	}
	a.dispatchPostCompactHook(ctx, payload)
	a.publishCompactReconciliation(traceID, result)
	return result, status, nil
}

// dispatchPreCompactHook returns false when compaction should be skipped.
func (a *SessionActor) dispatchPreCompactHook(ctx context.Context, payload map[string]interface{}) (allow bool, message string) {
	if a == nil || a.agent == nil {
		return true, ""
	}
	hookMgr := a.agent.GetHookManager()
	if hookMgr == nil {
		return true, ""
	}
	decision, err := hookMgr.Dispatch(ctx, runtimehooks.EventPreCompact, payload)
	if err != nil {
		return true, ""
	}
	if runtimehooks.IsBlockingAction(decision.Action) {
		msg := strings.TrimSpace(decision.Message)
		if msg == "" {
			msg = "pre_compact hook blocked compaction"
		}
		return false, msg
	}
	return true, strings.TrimSpace(decision.Message)
}

// dispatchPostCompactHook notifies hooks after a successful compaction.
func (a *SessionActor) dispatchPostCompactHook(ctx context.Context, payload map[string]interface{}) {
	if a == nil || a.agent == nil {
		return
	}
	hookMgr := a.agent.GetHookManager()
	if hookMgr == nil {
		return
	}
	hookMgr.DispatchAsync(ctx, runtimehooks.EventPostCompact, payload)
}

func cloneEventPayload(input map[string]interface{}) map[string]interface{} {
	if len(input) == 0 {
		return map[string]interface{}{}
	}
	cloned := make(map[string]interface{}, len(input))
	for key, value := range input {
		cloned[key] = value
	}
	return cloned
}

func mergeContinueOptions(opts []ContinueOption) ContinueOption {
	var merged ContinueOption
	for _, opt := range opts {
		if opt.mailbox != nil {
			merged.mailbox = opt.mailbox
		}
		if strings.TrimSpace(opt.ContinuationPrompt) != "" {
			merged.ContinuationPrompt = opt.ContinuationPrompt
		}
		if len(opt.ContinuationMetadata) > 0 {
			if merged.ContinuationMetadata == nil {
				merged.ContinuationMetadata = make(map[string]interface{})
			}
			for key, value := range opt.ContinuationMetadata {
				if strings.TrimSpace(key) != "" {
					merged.ContinuationMetadata[key] = value
				}
			}
		}
		for _, key := range opt.StripMetadataKeys {
			if strings.TrimSpace(key) != "" {
				merged.StripMetadataKeys = append(merged.StripMetadataKeys, strings.TrimSpace(key))
			}
		}
	}
	return merged
}

func appendTransientContinuationPrompt(session *Session, prompt string, metadata map[string]interface{}) {
	if session == nil || strings.TrimSpace(prompt) == "" {
		return
	}
	message := runtimetypes.NewUserMessage(prompt)
	for key, value := range metadata {
		key = strings.TrimSpace(key)
		if key != "" {
			message.Metadata.Set(key, value)
		}
	}
	// Mark the prompt as request-scoped. Auto-continuation / audit prompts are
	// replayed to the model, not typed by the user: without the marker the
	// durable write path stores them as fresh user turns, which is exactly the
	// duplicated user message the workspace then renders.
	message.Metadata.Set(runtimetypes.MetadataKeyTransientPrompt, true)
	session.AddMessage(*message)
}

func stripMessagesWithMetadataKeys(session *Session, keys []string) {
	if session == nil || len(keys) == 0 {
		return
	}
	history := session.GetMessages()
	if len(history) == 0 {
		return
	}
	stripped := make([]runtimetypes.Message, 0, len(history))
	changed := false
	for _, message := range history {
		if messageHasAnyMetadataKey(message, keys) {
			changed = true
			continue
		}
		stripped = append(stripped, message)
	}
	if changed {
		replaceSessionHistoryAndAdvancePromptCacheEpoch(session, stripped)
	}
}

// replaceSessionHistoryAndAdvancePromptCacheEpoch is the actor-side boundary
// for intentional history rewrites. Append-only AddMessage paths retain their
// current generation; restore, rollback, compaction, and transient-message
// removal move to a new one before the replacement can be persisted.
func replaceSessionHistoryAndAdvancePromptCacheEpoch(session *Session, messages []runtimetypes.Message) {
	if session == nil {
		return
	}
	previous := contextIntValue(session.Metadata.Context, agent.PromptCacheEpochSessionContextKey)
	session.ReplaceHistory(messages)
	session.SetContext(agent.PromptCacheEpochSessionContextKey, previous+1)
}

func messageHasAnyMetadataKey(message runtimetypes.Message, keys []string) bool {
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if _, ok := message.Metadata.Get(key); ok {
			return true
		}
	}
	return false
}

func normalizedMetadataKeys(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(keys))
	normalized := make([]string, 0, len(keys))
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		normalized = append(normalized, key)
	}
	return normalized
}

func (a *SessionActor) startSessionRun(ctx context.Context, session *Session, prompt string, resume bool, turnID string, runMeta *team.RunMeta, routeOverride *RunRouteOverride, injection *turnInjection, reply chan SubmitResult, appendedIDs []string, run *sessionRunControl) {
	// Terminal synthesis must not execute instructions embedded in task
	// reports. Restrict both the original lead and the independent retry,
	// including a resumed turn, without changing the lead's next request.
	if runMeta != nil && runMeta.Source == team.FinalSummaryRunSource {
		routeOverride = routeOverride.Clone()
		if routeOverride == nil {
			routeOverride = &RunRouteOverride{}
		}
		routeOverride.DisableTools = true
		routeOverride.DisableSkillRoute = true
	}
	// Startup runs on the actor command loop until the asynchronous execution
	// goroutine is created. In particular, pre-turn compaction and the
	// SessionStart event can call provider/event integrations directly. A panic
	// here must use the same conservative cleanup as a panic in the run
	// goroutine; otherwise handleSafely would only report an error while leaving
	// the claimed run and running state stranded.
	runStarted := false
	runWaitTracked := false
	defer func() {
		if recovered := recover(); recovered != nil {
			// trackSessionRunWait happens before the goroutine is launched. If
			// startup panics in the small window after tracking but before the
			// go statement, there is no goroutine defer to balance the wait
			// group. Release it here before the common panic cleanup.
			if !runStarted && runWaitTracked {
				a.releaseSessionRunWait(run)
			}
			a.finishSessionRunAfterPanic(session, turnID, run, recovered)
		}
		if !runStarted {
			a.wakeInstructions()
		}
	}()
	if a == nil || session == nil {
		if a != nil {
			a.releaseSessionRun(run)
		}
		if run != nil {
			run.complete(SubmitResult{Err: fmt.Errorf("session is nil")})
		} else if reply != nil {
			reply <- SubmitResult{Err: fmt.Errorf("session is nil")}
		}
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(turnID) == "" {
		turnID = "turn_" + uuid.NewString()
	}
	if run == nil || run.turnID != turnID {
		run = a.claimSessionRun(turnID, nil, reply)
	}
	ctx = withSessionRunControl(ctx, run)
	if strings.TrimSpace(run.episodeID) == "" {
		episodeID, err := a.episodeIDForTurnChecked(ctx, turnID)
		if err != nil {
			// startSessionRun is also used by approval/batch recovery paths
			// that have already moved the runtime state to RUNNING.  A durable
			// suspension read failure must not mint a replacement episode, but
			// it must not leave a RUNNING state behind after releasing the run
			// either.  Keep the logical identity in FINALIZING so a later
			// admission can retry the same turn once the control plane recovers.
			startupErr := fmt.Errorf("resolve episode for turn %s: %w", turnID, err)
			if a.sessionRunOwned(run) {
				_ = a.updateStateConvergent(context.Background(), func(state *RuntimeState) error {
					if strings.TrimSpace(state.CurrentTurnID) != strings.TrimSpace(turnID) {
						return nil
					}
					state.Status = SessionStopped
					state.CurrentTurnID = strings.TrimSpace(turnID)
					state.CurrentEpisodeID = strings.TrimSpace(run.episodeID)
					state.TurnPhase = ParentTurnPhaseFinalizing
					state.CurrentRunMeta = nil
					state.UpdatedAt = time.Now().UTC()
					return nil
				})
			}
			a.releaseSessionRun(run)
			run.complete(SubmitResult{Err: startupErr})
			return
		}
		run.episodeID = episodeID
	}
	if state := a.stateWithoutToolSurfaces(); state != nil &&
		strings.TrimSpace(state.CurrentTurnID) == strings.TrimSpace(turnID) &&
		strings.TrimSpace(state.CurrentEpisodeID) == "" {
		// Approval/recovery paths may enter startSessionRun without the normal
		// submit-state write. Stamp the episode before tools run so background
		// jobs and obligations capture the same identity as the turn.
		_ = a.updateStateConvergent(ctx, func(state *RuntimeState) error {
			if strings.TrimSpace(state.CurrentTurnID) != strings.TrimSpace(turnID) ||
				strings.TrimSpace(state.CurrentEpisodeID) != "" {
				return nil
			}
			state.CurrentEpisodeID = run.episodeID
			if state.TurnPhase == "" {
				state.TurnPhase = ParentTurnPhaseRunning
			}
			state.UpdatedAt = time.Now().UTC()
			return nil
		})
	}
	// P2 单写者收敛：run 接管 session 即挂真身引用，恢复路径经 RunLiveSession
	// 在真身上操作（禁止 loadSession 副本写回）。
	run.attachLiveSession(session)
	a.mu.Lock()
	run.parentTurnID = agentcontrol.ContextString(session, agentcontrol.SessionContextParentTurnID)
	run.dispatchGeneration = agentcontrol.ContextInt64(session, agentcontrol.SessionContextExecutionGeneration)
	a.mu.Unlock()
	runCtx, cancelCause := context.WithCancelCause(ctx)
	cancel := func() { cancelCause(context.Canceled) }
	approvalDetach := &approvalDetachState{}
	runCtx = context.WithValue(runCtx, approvalDetachContextKey{}, approvalDetach)
	runCtx = team.WithRunMeta(runCtx, runMeta)
	runCtx = a.withParentToolIdentity(runCtx, turnID, run.episodeID)
	runCtx = agent.WithTurnToolSurfaceSnapshot(runCtx, a.turnToolSurfaceSnapshot(turnID))
	if injection != nil {
		runCtx = agent.WithTurnSystemMessages(runCtx, injection.systemMessages)
		runCtx = agent.WithTurnPinnedTools(runCtx, injection.pinnedTools)
	}
	if !a.installSessionRunCancel(run, cancel, cancelCause) {
		cancel()
		a.publishRunStartupFailure(session, run, context.Canceled)
		a.releaseSessionRun(run)
		run.complete(SubmitResult{Err: context.Canceled})
		return
	}
	abortStartup := func() {
		cancel()
		a.clearSessionRunCancel(run)
		if a.sessionRunOwned(run) {
			_ = a.updateStateConvergent(context.Background(), func(state *RuntimeState) error {
				if state.CurrentTurnID != turnID {
					return nil
				}
				state.Status = SessionStopped
				state.CurrentTurnID = ""
				state.CurrentEpisodeID = ""
				state.TurnPhase = ParentTurnPhaseCanceled
				state.CurrentRunMeta = nil
				resetFrozenTurnTools(state)
				state.PendingTool = nil
				state.PendingApproval = nil
				state.PendingQuestion = nil
				state.UpdatedAt = time.Now().UTC()
				return nil
			})
		}
		a.publishRunStartupFailure(session, run, context.Canceled)
		a.releaseSessionRun(run)
		run.complete(SubmitResult{Err: context.Canceled})
	}
	if a.prepareRun != nil {
		if err := a.prepareRun(runCtx, session, resume); err != nil {
			cancel()
			a.clearSessionRunCancel(run)
			_ = a.updateStateConvergent(context.Background(), func(state *RuntimeState) error {
				if state.CurrentTurnID != turnID {
					return nil
				}
				state.Status = SessionIdle
				state.CurrentTurnID = ""
				state.CurrentEpisodeID = ""
				state.TurnPhase = ParentTurnPhaseCanceled
				state.CurrentRunMeta = nil
				resetFrozenTurnTools(state)
				state.UpdatedAt = time.Now().UTC()
				return nil
			})
			a.publishRunStartupFailure(session, run, err)
			a.releaseSessionRun(run)
			run.complete(SubmitResult{Err: err})
			return
		}
	}
	RecoverCompactLedger(runCtx, a.sessionStore, session, a.agent.GetContextManager())
	// Re-apply plan mode after prepareRun so durable plan_mode context and
	// session permission mode stay enforced for this turn.
	a.applyDurablePlanModeToRun(runCtx, session)
	a.prepareExternalDirectoryAdmission(runCtx, session)
	if runCtx.Err() != nil || !a.sessionRunOwnsRunningState(run) {
		abortStartup()
		return
	}

	if hookMgr := a.agent.GetHookManager(); hookMgr != nil {
		// SessionStart is a session-level event in Codex, not a per-turn event.
		// Trigger it once per session (first turn) so hooks do not re-inject
		// context or re-run setup on every user message. A future explicit
		// resume/clear/fork entry point can set the source directly.
		sessionStartSource := "startup"
		shouldDispatchSessionStart := false
		if session != nil {
			if raw, ok := session.GetContext(ContextPendingSessionStartSource); ok && raw != nil {
				if text := strings.TrimSpace(fmt.Sprint(raw)); text != "" {
					sessionStartSource = text
					shouldDispatchSessionStart = true
					session.SetContext(ContextPendingSessionStartSource, nil)
				}
			}
			if _, seen := session.GetContext(sessionHookStartedContextKey); !seen {
				shouldDispatchSessionStart = true
			}
		}
		hookPayload := map[string]interface{}{
			"session_id":      a.id,
			"turn_id":         turnID,
			"resume":          resume,
			"source":          sessionStartSource,
			"hook_event_name": "SessionStart",
		}
		if cfg := a.agent.GetConfig(); cfg != nil {
			hookPayload["model"] = cfg.Model
		}
		if mode := a.currentPermissionMode(session, runCtx); mode != "" {
			hookPayload["permission_mode"] = mode
		}
		if !resume {
			hookPayload["prompt"] = prompt
			hookPayload["hook_event_name"] = "UserPromptSubmit"
			allowed, message, nextCtx := a.agent.DispatchUserPromptSubmit(runCtx, hookPayload)
			if !allowed {
				// The hook owns the terminal result: no provider call, no tool
				// execution. Release the run and surface the reason as the turn
				// error so callers/hosts can render it consistently.
				cancel()
				a.clearSessionRunCancel(run)
				_ = a.updateStateConvergent(context.Background(), func(state *RuntimeState) error {
					if state.CurrentTurnID != turnID {
						return nil
					}
					state.Status = SessionIdle
					state.CurrentTurnID = ""
					state.CurrentRunMeta = nil
					resetFrozenTurnTools(state)
					state.UpdatedAt = time.Now().UTC()
					return nil
				})
				a.releaseSessionRun(run)
				if run.terminalEventPublished.CompareAndSwap(false, true) {
					a.publish(runtimeevents.Event{
						Type:      EventSessionEnd,
						SessionID: a.id,
						TraceID:   turnID,
						Payload: map[string]interface{}{
							"turn_id":           turnID,
							"final":             true,
							"success":           false,
							"error":             "user_prompt_submit hook blocked the turn: " + message,
							"hook":              "user_prompt_submit",
							runSourcePayloadKey: runMetaSource(runMeta),
						},
					})
				}
				run.complete(SubmitResult{Err: fmt.Errorf("user_prompt_submit hook blocked the turn: %s", message)})
				return
			}
			runCtx = nextCtx
		}
		if shouldDispatchSessionStart {
			hookPayload["hook_event_name"] = "SessionStart"
			allowed, message, nextCtx := a.agent.DispatchSessionStart(runCtx, hookPayload)
			if !allowed {
				cancel()
				a.clearSessionRunCancel(run)
				_ = a.updateStateConvergent(context.Background(), func(state *RuntimeState) error {
					if state.CurrentTurnID != turnID {
						return nil
					}
					state.Status = SessionIdle
					state.CurrentTurnID = ""
					state.CurrentRunMeta = nil
					resetFrozenTurnTools(state)
					state.UpdatedAt = time.Now().UTC()
					return nil
				})
				a.releaseSessionRun(run)
				if run.terminalEventPublished.CompareAndSwap(false, true) {
					a.publish(runtimeevents.Event{
						Type:      EventSessionEnd,
						SessionID: a.id,
						TraceID:   turnID,
						Payload: map[string]interface{}{
							"turn_id":           turnID,
							"final":             true,
							"success":           false,
							"error":             "session_start hook stopped the session: " + message,
							"hook":              "session_start",
							runSourcePayloadKey: runMetaSource(runMeta),
						},
					})
				}
				run.complete(SubmitResult{Err: fmt.Errorf("session_start hook stopped the session: %s", message)})
				return
			}
			if session != nil {
				session.SetContext(sessionHookStartedContextKey, true)
				// The marker must survive a reload; SetContext only mutates the
				// in-memory session.
				if err := a.persistSession(runCtx, session); err != nil {
					logpkg.Warnf("persist session-start hook marker failed: session=%s error=%v", a.id, err)
				}
			}
			runCtx = nextCtx
		}
	}
	continuation := continuationKind(prompt, resume)
	startPayload := map[string]interface{}{
		"turn_id":      turnID,
		"episode_id":   strings.TrimSpace(run.episodeID),
		"resume":       resume,
		"continuation": continuation,
	}
	if !resume {
		startPayload["prompt_length"] = len(prompt)
	}
	if isMailboxContinuation(ctx) {
		startPayload["mailbox_resume"] = true
	}
	a.publish(runtimeevents.Event{
		Type:      EventSessionStart,
		SessionID: a.id,
		TraceID:   turnID,
		Payload:   startPayload,
	})

	runCtx = WithBudgetOwner(runCtx, a.sessionStore, a.id)
	historyErr := a.maybeAutoCompactSession(runCtx, session, turnID, runMeta, resume)
	a.runLifecycleMu.Lock()
	if runCtx.Err() != nil || !a.sessionRunOwnsRunningState(run) {
		a.runLifecycleMu.Unlock()
		abortStartup()
		return
	}

	runStartedAt := time.Now()
	a.trackSessionRunWait(run)
	runWaitTracked = true
	stopStallWatchdog := a.startRunStallWatchdog(runCtx, run)
	go func() {
		defer a.releaseSessionRunWait(run)
		defer stopStallWatchdog()
		defer func() {
			if recovered := recover(); recovered != nil {
				a.finishSessionRunAfterPanic(session, turnID, run, recovered)
			}
		}()
		var (
			result  *agent.Result
			execErr error
		)
		if historyErr != nil {
			execErr = historyErr
		} else if resume {
			result, execErr = runSessionExecutionSafely(func() (*agent.Result, error) {
				return a.continueLoop(runCtx, session, routeOverride)
			})
		} else {
			result, execErr = runSessionExecutionSafely(func() (*agent.Result, error) {
				return a.runLoop(runCtx, prompt, session, routeOverride)
			})
			// Only the loop knows the boundary of an unsent job recovery.
			// A second, unprotected compaction here could discard the entire
			// tool batch and restart the turn with just its summary.
			if _, ok := agent.AsPromptPreflightError(execErr); ok && !errors.Is(execErr, agentcoord.ErrRequiredJobOutputUnread) {
				compactResult, _, compactErr := runManualCompactSafely(a, runCtx, session)
				if compactErr == nil && compactResult != nil {
					result, execErr = runSessionExecutionSafely(func() (*agent.Result, error) {
						return a.runLoop(runCtx, prompt, session, routeOverride)
					})
				} else if sessionRunPanicked(compactErr) || llm.IsHistoryRejection(compactErr) {
					execErr = compactErr
				}
			}
		}
		if execErr != nil && sessionRunPanicked(execErr) {
			logpkg.Warnf("session run panic recovered: session=%s turn=%s error=%v", a.id, turnID, execErr)
			stopStallWatchdog()
			a.finishSessionRunAfterPanic(session, turnID, run, execErr)
			return
		}
		// A rejected pre-turn or recovery compaction can bypass the model
		// loop's diagnostic or supersede its original budget error.
		if llm.IsHistoryRejection(execErr) {
			if result == nil {
				result = &agent.Result{}
			}
			diagnostic := llm.DiagnoseFailure(execErr)
			result.Error, result.Failure = execErr.Error(), &diagnostic
		}
		if result != nil {
			// The actor owns the durable turn identity. Stamp it here as the
			// authoritative fallback even if a custom loop did not propagate
			// agent.WithTurnID through its Result.
			result.TurnID = turnID
		}
		// Once the loop returns, a non-interrupted run may expose idle/stopped
		// state before terminal event/reply dispatch. A successor may replace its
		// actor slot, but must not turn that already-completed result into a
		// synthetic cancellation.
		a.runLifecycleMu.Lock()
		run.finalizing.Store(true)
		a.runLifecycleMu.Unlock()
		// The execution loop has returned. Stop supervision before durable tail
		// cleanup so a slow store write cannot be misclassified as an LLM stall.
		stopStallWatchdog()
		// Clean completion/parking disposes this run, not the independent child
		// executions it submitted. Explicit cancellation/deadlines keep their
		// original cause (WithCancelCause is first-wins).
		if execErr == nil && ctx.Err() == nil && !run.interrupted.Load() {
			cancelCause(errSessionRunFinished)
		} else {
			cancel()
		}
		a.clearSessionRunCancel(run)
		approvalDetached := approvalDetach.detached.Load()
		interrupted := run.interrupted.Load()
		cancelSource := sessionRunCancelSource(ctx, execErr, interrupted, result)
		cancelDetail := sessionRunCancelDetail(runCtx, ctx, cancelSource)
		// P0-4: a deadline/cancel-class run must not leave a resumable approval
		// behind. Once the execution deadline fired, a late decision must never
		// restart the run, so the approval is terminated with the run instead of
		// being detached across it. A clean completion or an explicit user
		// interrupt keeps the existing cross-run approval semantics. 灰度关闭
		// （§8）时本段不生效：审批照旧 detach，保持引入守卫前的跨 run 语义。
		closeRequested := run.closeReason.Load() != nil
		terminalApproval := approvalDetached && ((a.terminalGuard && sessionRunTerminalCancelSource(cancelSource)) || closeRequested)
		var terminalApprovalEvent map[string]interface{}
		status := SessionIdle
		if ctx.Err() != nil || interrupted || errors.Is(execErr, context.Canceled) || errors.Is(execErr, context.DeadlineExceeded) {
			status = SessionStopped
		}
		// A watchdog-abandoned or superseded run may still return after a newer
		// turn starts. Only the current ownership token may mutate or persist
		// session state.
		publishTerminal := false
		var captureReceipt *TurnCaptureReceipt
		var historyFailure string
		unreadJobOutput := errors.Is(execErr, agentcoord.ErrRequiredJobOutputUnread)
		logicalTurnPhase := ParentTurnPhaseFinalizing
		logicalEpisodeID := strings.TrimSpace(run.episodeID)
		if a.sessionRunOwned(run) {
			finalizeCtx := withSessionRunControl(context.Background(), run)
			if !approvalDetached && shouldRollbackFailedPrompt(execErr, result, resume, len(appendedIDs) > 0) {
				if rollbackErr := a.rollbackLastUserPrompt(finalizeCtx, session, appendedIDs); rollbackErr != nil &&
					!errors.Is(rollbackErr, errSessionRunSuperseded) && execErr == nil {
					execErr = rollbackErr
				}
			}
			if !approvalDetached && a.sessionRunOwned(run) && len(run.stripMetadataKeys) > 0 {
				stripMessagesWithMetadataKeys(session, run.stripMetadataKeys)
			}
			if !approvalDetached && a.sessionRunOwned(run) {
				// Context anchors are written per LLM call by the loop
				// (cfg.ObserveContextUsage). Do NOT anchor on result.Usage:
				// it is the run-level cumulative usage across all steps and
				// would poison the anchor (2026-10-11 incident review).
				// Persist history before exposing an idle/stopped runtime state.
				// Once the state is non-busy, a successor is allowed to load and
				// append to this durable snapshot.
				_, canCapture := a.sessionStore.(SessionStorageTurnCaptureCommitter)
				if !approvalDetached && !unreadJobOutput && (result == nil || !result.WaitingForMailbox) &&
					a.turnDigestSink != nil && canCapture && sessionContainsTurn(session, turnID) {
					usageJSON := "{}"
					if result != nil && result.Usage != nil {
						if encoded, marshalErr := json.Marshal(result.Usage); marshalErr == nil {
							usageJSON = string(encoded)
						}
					}
					captureReceipt = &TurnCaptureReceipt{
						SessionID:     a.id,
						TurnID:        turnID,
						MessageSeqEnd: int64(session.CanonicalMessageCount),
						TraceID:       resultTraceID(result, turnID),
						Outcome:       terminalTurnOutcome(interrupted, status, execErr, result),
						Steps:         resultSteps(result),
						UsageJSON:     usageJSON,
					}
					finalizeCtx = withTurnCaptureReceipt(finalizeCtx, captureReceipt)
				}
				persistErr := a.persistSession(finalizeCtx, session)
				if persistErr != nil && !errors.Is(persistErr, errSessionRunSuperseded) {
					execErr = errors.Join(execErr, persistErr)
					historyFailure = historyFailureReason(persistErr)
					captureReceipt = nil
					status = SessionStopped
				}
				if persistErr == nil && a.sessionRunOwned(run) {
					a.reconcileToolReceipts(finalizeCtx, session, turnID)
				}
			}
			// Latch terminal ownership while the runtime state is still busy.
			// Once idle/stopped is exposed a successor may claim the actor before
			// this goroutine reaches event dispatch, but the completed turn must
			// still publish its assistant_message/session_end pair.
			publishTerminal = a.sessionRunOwned(run) && !a.LeaseLost()
			terminalApproval = terminalApproval && publishTerminal
			turnPhase := ParentTurnPhaseCanceled
			finalizedTurnID := ""
			finalizedEpisodeID := ""
			runEpisodeID := strings.TrimSpace(run.episodeID)
			waiting, childAttention := false, false
			var waitDecision agentcoord.Decision
			if publishTerminal {
				if !approvalDetached || terminalApproval {
					// Persist FINALIZING before the tail check so a slow/retrying
					// gate is observable and concurrent re-finalizers can see that
					// the turn is already in its closing phase.
					_ = a.markTurnFinalizing(finalizeCtx, turnID)
				}
				if errors.Is(execErr, errMailboxTranscriptCommit) && status == SessionIdle {
					historyFailure = historyFailureReason(execErr)
				} else if unreadJobOutput && status == SessionIdle {
					// A mailbox recheck sees the ACK, not the missing output. There
					// is no new notification to wait for, so retain the turn for attention.
					historyFailure = "required_job_output_unread"
					status = SessionStopped
				} else if a.agent != nil && (!approvalDetached || terminalApproval) &&
					!interrupted && status == SessionIdle {
					decision, gateErr := a.agent.ParentTurnDecision(finalizeCtx, a.id, turnID)
					switch {
					case gateErr != nil:
						historyFailure = "parent_turn_gate_unavailable"
						logpkg.Warnf("parent turn gate unavailable: session=%s turn=%s error=%v", a.id, turnID, gateErr)
					case !decision.Finalize && execErr == nil && result != nil && (result.WaitingForMailbox || result.Success):
						waiting = true
						waitDecision = decision
						childAttention = len(decision.Attention) != 0
						result.WaitingForMailbox = true
						result.Output = ""
					case !decision.Finalize:
						historyFailure = "required_child_results_pending"
					}
				}
				switch {
				case historyFailure != "" || childAttention:
					turnPhase = ParentTurnPhaseAttention
				case status == SessionStopped:
					turnPhase = ParentTurnPhaseCanceled
				case waiting:
					turnPhase = ParentTurnPhaseWaiting
				default:
					turnPhase = ParentTurnPhaseFinalized
					finalizedTurnID = turnID
					finalizedEpisodeID = runEpisodeID
				}
				if !approvalDetached || terminalApproval {
					logicalTurnPhase = turnPhase
					logicalEpisodeID = runEpisodeID
				}
			}
			previousState := a.stateWithoutToolSurfaces()
			announcePhase := false
			if publishTerminal && (!approvalDetached || terminalApproval) {
				approvalSnapshot := a.stateWithoutToolSurfaces()
				applied := false
				// A terminal phase is evidence of a durable write. Never replay
				// this mutation under a.mu on SaveState failure: it checks run
				// ownership and must not manufacture an in-memory finalization.
				stateErr := a.updateState(finalizeCtx, func(state *RuntimeState) error {
					// Interrupt clears the current turn before the run returns,
					// but leaves the same episode and run owner for telemetry.
					interruptedHere := interrupted && state.Status == SessionStopped && state.CurrentTurnID == ""
					if !a.sessionRunOwned(run) || state.SessionID != a.id || (state.CurrentTurnID != turnID && !interruptedHere) || state.CurrentEpisodeID != runEpisodeID {
						return errSessionRunSuperseded
					}
					switch state.TurnPhase {
					case ParentTurnPhaseFinalized, ParentTurnPhaseCanceled, ParentTurnPhaseAttention:
						// A concurrent finalizer already converged this turn to a
						// terminal phase; do not overwrite its identity.
						return errSessionRunSuperseded
					}
					applied = true
					if waiting {
						state.Status = SessionIdle
						state.TurnPhase = turnPhase
					} else if historyFailure != "" {
						state.Status = SessionStopped
						state.CurrentTurnID = turnID
						state.TurnPhase = ParentTurnPhaseAttention
					} else {
						state.Status = status
						state.CurrentTurnID = ""
						state.CurrentEpisodeID = ""
						state.TurnPhase = turnPhase
					}
					if finalizedTurnID != "" {
						state.FinalizedTurnID = finalizedTurnID
						state.FinalizedEpisodeID = finalizedEpisodeID
					}
					if !waiting {
						state.CurrentRunMeta = nil
						resetFrozenTurnTools(state)
					}
					state.PendingTool = nil
					state.PendingQuestion = nil
					if terminalApproval {
						// The approval died with the run: no later decision may
						// revive it (P0-1/P0-4).
						state.PendingApproval = nil
					}
					switch {
					case childAttention:
						state.LastRunTerminalReason = childAttentionReason
					case historyFailure != "":
						state.LastRunTerminalReason = historyFailure
					case !a.terminalGuard:
						// 灰度关闭（§8）：不写终态标记，并清掉可能残留的旧值。
						state.LastRunTerminalReason = ""
					case sessionRunTerminalCancelSource(cancelSource):
						// Durable terminal marker for the host preflight and the
						// decision-point guard (P0-1/P0-3).
						state.LastRunTerminalReason = strings.TrimSpace(cancelSource)
					case !approvalDetached:
						state.LastRunTerminalReason = ""
					}
					state.UpdatedAt = time.Now().UTC()
					return nil
				})
				if errors.Is(stateErr, errSessionRunSuperseded) || a.LeaseLost() {
					publishTerminal = false
					applied = false
				} else if stateErr != nil {
					execErr = errors.Join(execErr, stateErr)
					logicalTurnPhase = ParentTurnPhaseFinalizing
					status = SessionStopped
					a.retainFailedFinalization(run, historyFailure)
					applied = false
				}
				if applied {
					announcePhase = previousState == nil ||
						previousState.TurnPhase != turnPhase ||
						previousState.FinalizedTurnID != finalizedTurnID
					if turnPhase == ParentTurnPhaseFinalized && previousState != nil &&
						previousState.FinalizedTurnID != finalizedTurnID {
						// A new explicit user turn may finalize while the previous
						// turn already had the same phase; the turn id still makes
						// this a distinct finalization edge.
						announcePhase = true
					}
				}
				if applied && terminalApproval {
					terminalApprovalEvent = terminalApprovalResolvedEventPayload(approvalSnapshot, cancelSource)
					if approvalSnapshot != nil && approvalSnapshot.PendingApproval != nil {
						// The approval was retired here, before the decision
						// arrived. Record how it ended so hosts still report
						// the late decision as resolved-but-not-resumed
						// instead of falling back to an empty outcome (P0-3).
						a.recordApprovalOutcome(approvalSnapshot.PendingApproval.ID, ApprovalResolutionRunTerminated, false)
					}
				}
			}
			if publishTerminal && announcePhase && turnPhase != ParentTurnPhaseFinalizing {
				payload := map[string]interface{}{
					"turn_id":    turnID,
					"episode_id": runEpisodeID,
					"phase":      string(turnPhase),
				}
				annotateLogicalTurnPayload(payload, runEpisodeID, turnPhase)
				eventType := "parent.turn.finalized"
				if turnPhase == ParentTurnPhaseWaiting {
					eventType = "parent.turn.waiting"
					annotateMailboxWait(payload, waitDecision, time.Now())
				} else if turnPhase == ParentTurnPhaseAttention {
					eventType = "parent.turn.attention_required"
					payload["reason"] = historyFailure
					if historyFailure == "" {
						payload["reason"] = childAttentionReason
					}
				} else if turnPhase == ParentTurnPhaseCanceled {
					eventType = "parent.turn.canceled"
				}
				a.publish(runtimeevents.Event{Type: eventType, SessionID: a.id, Payload: payload})
			}
		}

		duration := durationMillis(result)
		if duration <= 0 {
			duration = time.Since(runStartedAt).Milliseconds()
		}
		success := execErr == nil && result != nil && result.Success
		payload := map[string]interface{}{
			"turn_id":      turnID,
			"final":        true,
			"resume":       resume,
			"continuation": continuation,
			"success":      success,
			"steps":        resultSteps(result),
			"error":        firstNonEmptyError(execErr, result),
			"duration":     duration,
			"status":       status,
		}
		appendChildDispatchPayload(payload, session)
		if cancelSource != "" {
			payload["cancel_source"] = cancelSource
		}
		if cancelDetail != "" {
			payload["cancel_cause"] = cancelDetail
			if closeReason := run.closeReason.Load(); closeReason != nil && strings.TrimSpace(*closeReason) != "" {
				payload["cancel_reason"] = strings.TrimSpace(*closeReason)
				payload["close_reason"] = strings.TrimSpace(*closeReason)
			}
			// A6：宿主停 actor 时带上原因标签（如 runtime_refresh:model），
			// 让"是谁停了这一轮"在终态事件与日志里可归因，而不是只剩 context canceled。
			hostedStopReason := run.hostedStopReason()
			if hostedStopReason != "" && run.closeReason.Load() == nil {
				payload["cancel_reason"] = hostedStopReason
			}
			logpkg.Warnf("session run canceled: session=%s turn=%s source=%s cause=%s reason=%s interrupted=%t exec_err=%v",
				a.id, turnID, cancelSource, cancelDetail, hostedStopReason, interrupted, execErr)
		}
		appendRunSourcePayload(payload, runMeta)
		appendStructuredRunErrorPayload(payload, execErr)
		// A4：非成功终态（取消/中断/失败）也带上已产出的部分产物，避免
		// "取消 = 零产出"。字段有界，取源见 actor_partial_product.go。
		// 取消路径上 agent 可能带着部分结果把 success 记为 true，因此只要带取消
		// 来源（用户中断/父取消/停止）也要落部分产物——这正是 A4 的主场景。
		if !success || cancelSource != "" {
			if partial, partialSource, partialSteps := partialRunProduct(result, session); partial != "" {
				payload["partial_summary"] = partial
				payload["partial_source"] = partialSource
				payload["partial_steps"] = partialSteps
			}
		}
		if result != nil {
			payload["output_present"] = strings.TrimSpace(result.Output) != ""
			if success && cancelSource == "" {
				// Bind the bounded product to this terminal before releasing the
				// run owner. Replay must not borrow a later turn's transcript.
				payload["summary"] = clipPartialProduct(result.Output)
			}
			payload["trace_id"] = result.TraceID
			appendSessionActorUsagePayload(payload, result.Usage)
			appendSessionActorToolErrorPayload(payload, result)
			if result.LimitReached {
				payload["limit_reached"] = true
				if result.LimitReason != "" {
					payload["limit_reason"] = result.LimitReason
				}
				if result.StepLimit > 0 {
					payload["step_limit"] = result.StepLimit
				}
				if result.ToolCallLimit > 0 {
					payload["tool_call_limit"] = result.ToolCallLimit
				}
			}
		}
		// No run-owned mutation occurs after this point. Release ownership before
		// dispatching terminal hooks/events so a successor cannot invalidate one
		// half of the assistant_message/session_end terminal pair.
		a.releaseSessionRun(run)
		if publishTerminal {
			if hookMgr := a.agent.GetHookManager(); hookMgr != nil {
				hookPayload := map[string]interface{}{
					"session_id":      a.id,
					"turn_id":         turnID,
					"episode_id":      logicalEpisodeID,
					"resume":          resume,
					"continuation":    continuation,
					"success":         execErr == nil && result != nil && result.Success,
					"error":           firstNonEmptyError(execErr, result),
					"hook_event_name": "SessionEnd",
					"reason":          "other",
					"scope":           "turn",
				}
				appendStructuredRunErrorPayload(hookPayload, execErr)
				if result != nil {
					hookPayload["trace_id"] = result.TraceID
					if strings.TrimSpace(result.Output) != "" {
						hookPayload["last_assistant_message"] = result.Output
					}
					appendSessionActorUsagePayload(hookPayload, result.Usage)
					appendSessionActorToolErrorPayload(hookPayload, result)
				}
				hookMgr.DispatchAsync(ctx, runtimehooks.EventSessionEnd, hookPayload)
			}
		}
		// assistant.message is the authoritative terminal event for the whole
		// model response, not merely a non-empty text block. Publish it even
		// when content is empty so a reasoning-only/whitespace response can
		// reconcile its final reasoning snapshot and retire the stream identity.
		if publishTerminal && result != nil {
			if a.turnDigestSink != nil && captureReceipt != nil && strings.TrimSpace(captureReceipt.ID) != "" {
				userMessageID, assistantMessageID := turnDigestMessageIDs(session, turnID)
				digest := TurnDigest{
					SessionID:          a.id,
					TurnID:             turnID,
					TraceID:            resultTraceID(result, turnID),
					Prompt:             prompt,
					AssistantOutput:    result.Output,
					Outcome:            captureReceipt.Outcome,
					Steps:              resultSteps(result),
					Usage:              result.Usage,
					UserMessageID:      userMessageID,
					AssistantMessageID: assistantMessageID,
					MessageSeqEnd:      int64(session.CanonicalMessageCount),
					AssistantStreamID:  result.AssistantStreamID,
					CaptureReceiptID:   captureReceipt.ID,
				}
				// The canonical receipt is already durable in the terminal
				// session transaction. Cross-store materialization is an
				// at-least-once background handoff and must not delay terminal
				// event delivery or turn completion.
				go a.recordTurnDigest(digest)
			}
			messagePayload := map[string]interface{}{
				"turn_id":      turnID,
				"continuation": continuation,
				"content":      result.Output,
				"mode":         "snapshot",
			}
			annotateLogicalTurnPayload(messagePayload, logicalEpisodeID, logicalTurnPhase)
			if streamID := strings.TrimSpace(result.AssistantStreamID); streamID != "" {
				messagePayload["stream_id"] = streamID
				messagePayload["sequence"] = result.AssistantStreamSequence + 1
			}
			if result.LimitReached {
				messagePayload["limit_reached"] = true
				if result.StepLimit > 0 {
					messagePayload["step_limit"] = result.StepLimit
				}
			}
			if result.Reasoning != nil {
				if encoded := result.Reasoning.ToMap(); len(encoded) > 0 {
					messagePayload["reasoning"] = encoded
				}
			}
			a.publish(runtimeevents.Event{
				Type:      EventAssistantMessage,
				SessionID: a.id,
				TraceID:   resultTraceID(result, turnID),
				Payload:   messagePayload,
			})
		}
		// Publish assistant_message before session_end so interactive clients can
		// complete any buffered streaming output before session teardown.
		if publishTerminal {
			annotateLogicalTurnPayload(payload, logicalEpisodeID, logicalTurnPhase)
			if run.terminalEventPublished.CompareAndSwap(false, true) {
				a.publish(runtimeevents.Event{
					Type:      EventSessionEnd,
					SessionID: a.id,
					TraceID:   resultTraceID(result, turnID),
					Payload:   payload,
				})
			}
		}
		// Harness backstop (report §4.5): a clean run that stopped while plan
		// mode stayed active announces the unreviewed revision, so the user has
		// a review entry point even when the model never asked for a verdict.
		if publishTerminal && status == SessionIdle && execErr == nil {
			a.maybeAnnouncePlanReview(withSessionRunControl(context.Background(), run), session)
		}
		// P0-4: a deadline/cancel-class run retires its detached approval here, so
		// the supervision projector closes the blocked row instead of treating the
		// later decision as a resumable edge.
		if publishTerminal && terminalApprovalEvent != nil {
			a.publish(runtimeevents.Event{
				Type:      EventApprovalResolved,
				SessionID: a.id,
				Payload:   terminalApprovalEvent,
			})
		}
		if !run.abandoned.Load() {
			run.complete(SubmitResult{Result: result, Err: execErr})
		}
		// P0-3b: the run released the session; consume trigger_turn mailbox
		// instructions that arrived while it was busy. Detached from this run so
		// a slow store read cannot delay the terminal reply; the drain itself is
		// idempotent and reverts to the mailbox on failure.
		if publishTerminal && logicalTurnPhase.BlocksAutoContinuation() {
			a.watchWaitingMailbox()
		}
		if publishTerminal {
			// The inbox consumer serializes signals and subsequent admissions.
			// A run tail must not race an interrupt signal's own cleanup. Explicit
			// durable spawn dispatches also need this wake even when automatic
			// follow-up draining is disabled.
			a.wakeInstructions()
		}
	}()
	runStarted = true
	a.runLifecycleMu.Unlock()
}

func (a *SessionActor) finishSessionRunAfterPanic(session *Session, turnID string, run *sessionRunControl, recovered any) {
	if run == nil {
		return
	}
	sessionID := ""
	if a != nil {
		sessionID = a.id
	}
	panicErr := &sessionRunPanicError{value: recovered}
	if recoveredErr, ok := recovered.(error); ok {
		var existing *sessionRunPanicError
		if errors.As(recoveredErr, &existing) {
			panicErr = existing
		}
	}
	defer func() {
		if cleanupPanic := recover(); cleanupPanic != nil {
			logpkg.Warnf("session run panic cleanup panicked: session=%s turn=%s panic=%v cleanup_panic=%v",
				sessionID, turnID, panicErr, cleanupPanic)
		}
		safely := func(operation string, fn func()) {
			defer func() {
				if cleanupPanic := recover(); cleanupPanic != nil {
					logpkg.Warnf("session run panic cleanup operation panicked: session=%s turn=%s operation=%s panic=%v",
						sessionID, turnID, operation, cleanupPanic)
				}
			}()
			fn()
		}
		safely("release", func() { a.releaseSessionRun(run) })
		safely("complete", func() { run.complete(SubmitResult{Err: panicErr}) })
	}()
	logpkg.Warnf("session run tail panic recovered: session=%s turn=%s error=%v", sessionID, turnID, panicErr)

	// This is deliberately a non-finalizing fallback. It releases only the
	// in-process run and marks an active episode canceled; it never clears a
	// suspension, changes its identity, or records a finalized turn.
	if a.sessionRunOwned(run) {
		if err := a.updateStateConvergent(context.Background(), func(state *RuntimeState) error {
			if strings.TrimSpace(state.CurrentTurnID) != strings.TrimSpace(turnID) {
				return nil
			}
			state.Status = SessionStopped
			state.CurrentTurnID = ""
			state.CurrentEpisodeID = ""
			if state.TurnPhase == ParentTurnPhaseRunning || state.TurnPhase == ParentTurnPhaseFinalizing || state.TurnPhase == "" {
				state.TurnPhase = ParentTurnPhaseCanceled
			}
			state.CurrentRunMeta = nil
			resetFrozenTurnTools(state)
			state.UpdatedAt = time.Now().UTC()
			return nil
		}); err != nil {
			logpkg.Warnf("session run panic state cleanup failed: session=%s turn=%s error=%v", sessionID, turnID, err)
		}
	}

	if run.terminalEventPublished.CompareAndSwap(false, true) {
		a.publish(runtimeevents.Event{
			Type:      EventSessionEnd,
			SessionID: a.id,
			TraceID:   strings.TrimSpace(turnID),
			Payload: map[string]interface{}{
				"turn_id": turnID,
				"final":   true,
				"success": false,
				"error":   panicErr.Error(),
				"status":  SessionStopped,
				"panic":   true,
			},
		})
	}
	_ = session // The panic fallback intentionally avoids persisting a potentially partial session snapshot.
}

// sessionNotFoundError builds a typed SESSION_NOT_FOUND error for a missing
// session record. The broker's error classifier falls back to message string
// matching ("not found" → TOOL_PATH_NOT_FOUND) for untyped errors, which used
// to mislabel a missing/expired session as a path failure; returning the code
// directly keeps classification tied to the error type, not its wording.
func sessionNotFoundError(sessionID string) *runtimeerrors.RuntimeError {
	sessionID = strings.TrimSpace(sessionID)
	return runtimeerrors.Newf(runtimeerrors.ErrSessionNotFound, "session not found: %s", sessionID).
		WithContext("session_id", sessionID)
}

// sessionRecoveryRetryInterval bounds how often the actor asks the host to
// rebuild a missing session row after a failed attempt (negative cache).
const sessionRecoveryRetryInterval = 5 * time.Second

// tryEnsureSession asks the host to rebuild the missing session row and
// reports whether it succeeded. Failed attempts are negatively cached for
// sessionRecoveryRetryInterval so a persistently unavailable row cannot cause
// a retry storm across tools/turns in the same run.
func (a *SessionActor) tryEnsureSession(ctx context.Context) bool {
	if a == nil || a.ensureSession == nil {
		return false
	}
	a.sessionHealMu.Lock()
	defer a.sessionHealMu.Unlock()
	if now := time.Now(); !a.sessionHealBlockedUntil.IsZero() && now.Before(a.sessionHealBlockedUntil) {
		return false
	}
	if err := a.ensureSession(ctx, a.id); err != nil {
		a.sessionHealBlockedUntil = time.Now().Add(sessionRecoveryRetryInterval)
		return false
	}
	a.sessionHealBlockedUntil = time.Time{}
	return true
}

// publishSessionRecovered emits the audit event for a self-healed session row.
func (a *SessionActor) publishSessionRecovered(trigger string) {
	if a == nil || a.eventBus == nil {
		return
	}
	a.eventBus.Publish(runtimeevents.Event{
		Type:      "session_recovered_from_missing_row",
		SessionID: a.id,
		Payload:   map[string]interface{}{"trigger": trigger},
	})
}

// wrapSessionStoreError promotes the storage-level ErrSessionNotFound sentinel
// to the typed runtime error while leaving every other storage failure intact.
func wrapSessionStoreError(err error, sessionID string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrSessionNotFound) {
		return sessionNotFoundError(sessionID)
	}
	return err
}

func (a *SessionActor) loadSession(ctx context.Context) (*Session, error) {
	if a.sessionStore == nil {
		return nil, fmt.Errorf("session store is not configured")
	}
	session, err := a.sessionStore.Load(ctx, a.id)
	if err != nil && errors.Is(err, ErrSessionNotFound) {
		// The durable row is missing (deleted/expired/never persisted). Give
		// the host one chance to rebuild it from its in-memory snapshot before
		// surfacing the typed error to the tool layer.
		if a.tryEnsureSession(ctx) {
			session, err = a.sessionStore.Load(ctx, a.id)
			if err == nil && session != nil {
				a.publishSessionRecovered("load")
			}
		}
	}
	if err != nil {
		return nil, wrapSessionStoreError(err, a.id)
	}
	if session == nil {
		return nil, sessionNotFoundError(a.id)
	}
	// Lazily mint stable message_id/turn_id for pre-Phase-6 sessions so
	// backtrack message_id selectors and history consumers stay durable.
	if session.EnsureMessageIdentities() {
		if persistErr := a.persistSession(ctx, session); persistErr != nil && a.eventBus != nil {
			// Non-fatal: ids still exist in-memory for this request.
			a.eventBus.Publish(runtimeevents.Event{
				Type:      "session.message_identity_persist_error",
				SessionID: a.id,
				Payload:   map[string]interface{}{"error": persistErr.Error()},
			})
		}
	}
	return session, nil
}

func (a *SessionActor) persistSession(ctx context.Context, session *Session) error {
	return a.persistSessionWithExternalDirs(ctx, session, nil)
}

func (a *SessionActor) persistSessionWithExternalDirs(ctx context.Context, session *Session, admitted []string) error {
	return a.persistPreparedSession(ctx, session, admitted, nil)
}

func (a *SessionActor) persistPreparedSession(ctx context.Context, session *Session, admitted []string, receiptHistory []runtimetypes.Message) (persistErr error) {
	if session == nil {
		return nil
	}
	if a.LeaseLost() {
		return ErrSessionLeaseLost
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.sessionPersistMu.Lock()
	defer a.sessionPersistMu.Unlock()

	run, hasRun := sessionRunControlFromContext(ctx)
	if hasRun && !a.sessionRunOwned(run) {
		return errSessionRunSuperseded
	}
	if a.sessionStore == nil {
		if _, ok := turnCaptureReceiptFromContext(ctx); ok {
			return fmt.Errorf("chat: terminal capture requires a durable session store")
		}
		mergeExternalDirectoryAdmission(session, nil, admitted)
		return nil
	}
	liveSession := session
	targetID := session.ID
	keys := a.activeSessionRunMetadataKeys()
	if hasRun {
		keys = run.stripMetadataKeys
	}
	// Transient prompts are request-scoped by contract, so strip them
	// unconditionally instead of relying on the caller passing
	// StripMetadataKeys. A continuation prompt that reaches the store becomes a
	// user turn the workspace shows next to the real one.
	keys = normalizedMetadataKeys(append(append([]string{}, keys...), runtimetypes.MetadataKeyTransientPrompt))
	if session.compactionTranscript != nil {
		// The unflushed tail is subject to the same request-only filters as
		// an ordinary checkpoint, independent of what the summary retained.
		before := &Session{History: session.compactionTranscript}
		stripMessagesWithMetadataKeys(before, keys)
		before.PruneRequestScopedHistory()
		session.compactionTranscript = before.History
	}
	if len(keys) > 0 {
		stripMessagesWithMetadataKeys(session, keys)
	}
	// Rebuilt transcripts carry request-only context layers (fact ledger,
	// recall, correction, ...) with fresh identities. Collapse the surplus
	// copies before they are appended as new canonical rows.
	session.PruneRequestScopedHistory()
	if a.persistHook != nil {
		prepared, err := a.persistHook(ctx, session)
		if err != nil {
			return err
		}
		if prepared != nil {
			session = prepared
		}
	}
	if receiptHistory != nil {
		if session.ID != targetID {
			return fmt.Errorf("chat: transcript target changed before commit")
		}
		verify, err := PrepareTranscriptCommit(ctx, a.sessionStore, session, receiptHistory)
		if err != nil {
			return err
		}
		// Cover both Update and the missing-session Save recovery paths.
		// The actor's persistence lock still fences the read-back.
		defer func() {
			if persistErr == nil {
				persistErr = verify(ctx)
			}
		}()
	}
	// Admission is transactional even though other checkpoint metadata may be
	// merged in-place. A failed Update/Save must not leave a grant on the live
	// snapshot for a later checkpoint to accidentally persist. Preserve missing
	// versus explicit nil/empty, and publish a hook-provided clone's roots back
	// to the live session only after the store accepted it.
	previousRoots, hadRoots := session.GetContext(AllowedRootsContextKey)
	defer func() {
		if persistErr != nil {
			if hadRoots {
				session.Metadata.Context[AllowedRootsContextKey] = previousRoots
			} else {
				delete(session.Metadata.Context, AllowedRootsContextKey)
			}
			return
		}
		if session != liveSession {
			// An ordinary checkpoint can append canonical rows on the hook's
			// clone. The shorter builder window cannot tell the next compaction
			// how many rows this actor has already committed.
			liveSession.AdoptHistoryCommit(session)
			if liveSession.HistoryReplaced {
				liveSession.ClearHistoryReplaced()
			}
			if roots, ok := session.GetContext(AllowedRootsContextKey); ok {
				liveSession.SetContext(AllowedRootsContextKey, normalizeSessionAllowedRoots(roots))
			}
		}
	}()
	// Broker tools persist opaque job/session aliases directly into the parent
	// session while this actor still owns an older in-memory session snapshot.
	// Reload only the broker-owned context immediately before the actor's
	// full-row update. A metadata-only read is sufficient for all keys merged
	// below; loading the prompt projection was the largest checkpoint-side
	// allocator in production pprof.
	latest, err := a.loadSessionMetadataForMerge(ctx, session.ID)
	if err != nil && errors.Is(err, ErrSessionNotFound) {
		if a.tryEnsureSession(ctx) {
			latest, err = a.loadSessionMetadataForMerge(ctx, session.ID)
		}
	}
	if err != nil {
		if errors.Is(err, ErrSessionNotFound) && a.ensureSession != nil {
			// The row vanished mid-turn: recreate it from the actor's full
			// in-memory snapshot instead of failing the turn's persist.
			mergeExternalDirectoryAdmission(session, nil, admitted)
			if saveErr := a.persistSessionSnapshot(ctx, session, true); saveErr != nil {
				return wrapSessionStoreError(saveErr, session.ID)
			}
			a.publishSessionRecovered("persist_reload")
			return nil
		}
		return wrapSessionStoreError(err, session.ID)
	}
	mergeExternalDirectoryAdmission(session, latest, admitted)
	if latest != nil {
		if aliases, ok := latest.GetContext(toolbroker.SessionHandleAliasesContextKey); ok {
			copiedAliases, err := cloneSessionContextValue(aliases)
			if err != nil {
				return fmt.Errorf("clone broker handle aliases: %w", err)
			}
			session.SetContext(toolbroker.SessionHandleAliasesContextKey, copiedAliases)
		}
		// Plan-mode mutations run on a store-loaded session (enter_plan_mode /
		// exit_plan_mode tool calls) while this actor still holds the run-scoped
		// snapshot. Prefer the store copy only when it carries a newer lifecycle
		// transition: the enter upgrades the stale snapshot, while a completed
		// exit is not resurrected back to active by the end-of-turn write
		// (observed live 2026-09-18: exit returned status=exited, the next row
		// write restored status=active).
		if storedPlan, ok := latest.GetContext(planmode.ContextKey); ok {
			if _, hasOutgoing := session.GetContext(planmode.ContextKey); !hasOutgoing ||
				planModeStateRevision(planmode.Load(latest)).After(planModeStateRevision(planmode.Load(session))) {
				copiedPlan, err := cloneSessionContextValue(storedPlan)
				if err != nil {
					return fmt.Errorf("clone plan mode state: %w", err)
				}
				session.SetContext(planmode.ContextKey, copiedPlan)
			}
		}
		// 会话级 MCP 覆盖（停用/临时启用名单）由 runtime-server 管理接口直接
		// 写入 store 副本，actor 快照从不修改它们；回合末整行写入前按 store
		// 最新值合并，否则覆盖会被旧快照抹掉（2026-10-04 实测）。
		for _, key := range []string{SessionMCPDisabledContextKey, SessionMCPEnabledContextKey} {
			if value, ok := latest.GetContext(key); ok {
				copied, err := cloneSessionContextValue(value)
				if err != nil {
					return fmt.Errorf("clone session MCP override %s: %w", key, err)
				}
				session.SetContext(key, copied)
			}
		}
	}
	if hasRun && !a.sessionRunOwned(run) {
		return errSessionRunSuperseded
	}
	if err := a.persistSessionSnapshot(ctx, session, false); err != nil {
		if errors.Is(err, ErrSessionNotFound) && a.ensureSession != nil {
			// Lost a race with an external delete between reload and update:
			// fall back to create semantics with the current snapshot.
			if saveErr := a.persistSessionSnapshot(ctx, session, true); saveErr != nil {
				return wrapSessionStoreError(saveErr, session.ID)
			}
			a.publishSessionRecovered("persist_update")
			return nil
		}
		return wrapSessionStoreError(err, session.ID)
	}
	return nil
}

func (a *SessionActor) persistSessionSnapshot(ctx context.Context, session *Session, create bool) error {
	receipt, capturesTurn := turnCaptureReceiptFromContext(ctx)
	if !capturesTurn {
		if create {
			return a.sessionStore.Save(ctx, session)
		}
		return a.sessionStore.Update(ctx, session)
	}
	committer, ok := a.sessionStore.(SessionStorageTurnCaptureCommitter)
	if !ok {
		return fmt.Errorf("chat: session store does not support atomic turn capture receipts")
	}
	var committed TurnCaptureReceipt
	var err error
	if create {
		committed, err = committer.SaveWithTurnCapture(ctx, session, *receipt)
	} else {
		committed, err = committer.UpdateWithTurnCapture(ctx, session, *receipt)
	}
	if err == nil {
		*receipt = committed
	}
	return err
}

// planModeStateRevision reports the newest lifecycle timestamp recorded in a
// durable plan-mode state. Persist-time merging compares revisions to decide
// whether the stored copy is newer than the outgoing in-memory snapshot; the
// writer always stores UTC RFC3339Nano timestamps.
func planModeStateRevision(state planmode.State) time.Time {
	var newest time.Time
	for _, raw := range []string{state.ExitedAt, state.EnteredAt} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		parsed, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			continue
		}
		if parsed.After(newest) {
			newest = parsed
		}
	}
	return newest
}

// loadSessionMetadataForMerge reads only the durable session row used for
// context-key reconciliation. Stores without SessionStorageMetadataReader keep
// the historical full Load fallback.
func (a *SessionActor) loadSessionMetadataForMerge(ctx context.Context, sessionID string) (*Session, error) {
	if a.sessionStore == nil {
		return nil, fmt.Errorf("session store is not configured")
	}
	if reader, ok := a.sessionStore.(SessionStorageMetadataReader); ok {
		return reader.LoadMetadata(ctx, sessionID)
	}
	return a.sessionStore.Load(ctx, sessionID)
}

// checkpointSessionHistory 是 ReAct 循环 OnHistoryCheckpoint 的落点：把长 turn
// 中已提交的 durable 历史增量写回会话存储。
//
// 与 persistSession 的区别只有时机与失败语义：这里是 turn 中途的尽力而为写入，
// 按 checkpointInterval 节流（窗口内直接跳过；窗口策略与 runtime HTTP
// agent-chat 共用 reserveCheckpointWindow），失败只上报事件、绝不冒泡成 turn
// 失败；turn 结束的 post-turn sync 仍是最终一致性的保证。
func (a *SessionActor) checkpointSessionHistory(ctx context.Context, session *Session) {
	if a == nil || session == nil || a.sessionStore == nil {
		return
	}
	undo, ok := reserveCheckpointWindow(&a.lastCheckpointAt, a.checkpointInterval)
	if !ok {
		return
	}
	if err := a.persistSession(ctx, session); err != nil {
		// 失败回退时间戳：让下一个提交点立刻重试，而不是再等一个节流窗口。
		if undo != nil {
			undo()
		}
		a.publishSessionCheckpointFailure(ctx, err)
	}
}

// publishSessionCheckpointFailure 上报中途落库失败。中断/取消属于正常收尾路径
// （turn 结束会统一落库），不为它们制造噪声事件。
func (a *SessionActor) publishSessionCheckpointFailure(ctx context.Context, err error) {
	if a == nil || err == nil || a.eventBus == nil {
		return
	}
	if errors.Is(err, errSessionRunSuperseded) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return
	}
	payload := map[string]interface{}{"error": err.Error(), "stage": "mid_turn_checkpoint"}
	if run, ok := sessionRunControlFromContext(ctx); ok && run != nil {
		payload["turn_id"] = run.turnID
	}
	a.eventBus.Publish(runtimeevents.Event{
		Type:      "session.checkpoint_persist_error",
		SessionID: a.id,
		Payload:   payload,
	})
}

// historyCheckpointLoopConfig 返回本轮 ReAct 配置，并在长 turn 中途落库启用时
// 挂载 checkpoint 回调。
func (a *SessionActor) historyCheckpointLoopConfig(routeOverride *RunRouteOverride, runMeta *team.RunMeta, session *Session) *agent.LoopReActConfig {
	if a == nil {
		return agent.DefaultLoopReActConfig()
	}
	cfg := cloneLoopConfigForRun(a.loopConfig, routeOverride, runMeta)
	if cfg == nil {
		cfg = agent.DefaultLoopReActConfig()
	}
	if a.onProgress != nil {
		cfg.OnProgress = func(_ context.Context, kind string) {
			a.onProgress(kind)
		}
	}
	if a.onBudgetProgress != nil {
		cfg.OnBudgetProgress = func(_ context.Context, state agent.TurnBudgetState) {
			a.onBudgetProgress(state)
		}
	}
	if session == nil {
		return cfg
	}
	cfg.PassiveMailbox = true
	if a.sessionStore != nil {
		cfg.CommitCompaction = func(ctx context.Context, checkpoint agent.CompactionCheckpoint) error {
			snapshot := session.CompactionSnapshot(checkpoint)
			if err := a.persistSession(ctx, snapshot); err != nil {
				return err
			}
			session.AdoptHistoryCommit(snapshot)
			session.HeadOffset = 0
			return nil
		}
	}
	// The only durable transcript proof: persistSession returns an error when
	// the session store write fails. This is separate from the best-effort
	// checkpoint observer below and is used solely to attest child-result
	// consumption receipts.
	cfg.CommitDurableTranscript = func(commitCtx context.Context, messages []runtimetypes.Message) error {
		if a.sessionStore == nil || len(messages) == 0 {
			return fmt.Errorf("%w: no session store or transcript to commit", errMailboxTranscriptCommit)
		}
		snapshot := session.CloneWithoutHistory()
		snapshot.ReplaceHistory(messages)
		if err := a.persistPreparedSession(commitCtx, snapshot, nil, messages); err != nil {
			// Update can commit canonical rows and still fail the independent
			// transcript proof (or fail after the transaction). The live session
			// must then be restored from the durable projection; keeping the
			// uncommitted builder window here lets the final session persist
			// append a stale prompt/reminder tail after the failed ack.
			if a.sessionStore != nil {
				reloadCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				if loaded, loadErr := a.sessionStore.Load(reloadCtx, session.ID); loadErr == nil && loaded != nil {
					session.ReplaceHistory(loaded.GetMessages())
					session.AdoptHistoryCommit(loaded)
				}
				cancel()
			}
			return fmt.Errorf("%w: %w", errMailboxTranscriptCommit, err)
		}
		session.ReplaceHistory(snapshot.GetMessages())
		session.AdoptHistoryCommit(snapshot)
		return nil
	}
	// Context ledger wiring (2026-10-11 incident): the loop reports one
	// provider-observed anchor per LLM call; persist it on the runtime session
	// so mid-turn and next-turn decisions project from real usage instead of
	// the local estimator alone.
	cfg.ObserveContextUsage = func(observation contextledger.Observation) {
		storeRuntimeSessionContextObservation(session, observation)
	}
	cfg.LoadContextUsage = func() (contextledger.Observation, bool) {
		return loadRuntimeSessionContextObservation(session)
	}
	// A5：该回调与落库节流解耦——即使中途落库被禁用（interval<0），也要在每个
	// durable 历史提交点维护运行中的产物快照，供中断/停摆路径零 I/O 读取；
	// 快照更新只有字符串拷贝，不产生任何 I/O。
	cfg.OnHistoryCheckpoint = func(ctx context.Context, messages []runtimetypes.Message) {
		if run, ok := sessionRunControlFromContext(ctx); ok && run != nil {
			run.notePartialProduct(messages, session)
		}
		if a.checkpointInterval > 0 {
			a.checkpointSessionHistory(ctx, session)
		}
	}
	return cfg
}

func cloneSessionContextValue(value interface{}) (interface{}, error) {
	payload, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var copied interface{}
	if err := json.Unmarshal(payload, &copied); err != nil {
		return nil, err
	}
	return copied, nil
}

func (a *SessionActor) loadState(ctx context.Context) error {
	if a.stateStore == nil {
		if a.state == nil {
			a.state = &RuntimeState{
				SessionID: a.id,
				Status:    SessionIdle,
				UpdatedAt: time.Now().UTC(),
			}
		}
		return nil
	}
	state, err := a.stateStore.LoadState(ctx, a.id)
	if err != nil {
		return err
	}
	if state == nil {
		state = &RuntimeState{
			SessionID: a.id,
			Status:    SessionIdle,
			UpdatedAt: time.Now().UTC(),
		}
		_ = a.stateStore.SaveState(ctx, state)
	}
	if a.recoverStale && reconcileRecoveredRuntimeState(state) {
		if err := a.stateStore.SaveState(ctx, state); err != nil {
			return err
		}
	}
	a.state = state
	return nil
}

// LoadRuntimeStateForInspection is a passive read of the owner's persisted
// evidence. Inspection must not reconcile a stale lease, retire an interaction,
// or write a replacement status. Recovery belongs to the receiving runtime.
func LoadRuntimeStateForInspection(ctx context.Context, stateStore RuntimeStateStore, sessionID string) (*RuntimeState, error) {
	if stateStore == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return stateStore.LoadState(ctx, strings.TrimSpace(sessionID))
}

// A newly constructed actor cannot still own an in-process run from a previous
// actor instance. Preserve durable approval/question waits, but release
// transient states that would otherwise leave a restored session permanently
// busy after the previous process exited unexpectedly.
func reconcileRecoveredRuntimeState(state *RuntimeState) bool {
	if state == nil {
		return false
	}

	switch state.Status {
	case SessionRunning:
		switch {
		case state.PendingApproval != nil:
			state.Status = SessionWaitingApproval
			state.UpdatedAt = time.Now().UTC()
			return true
		case state.PendingQuestion != nil:
			state.Status = SessionWaitingInput
			state.UpdatedAt = time.Now().UTC()
			return true
		default:
			stopRecoveredRuntimeState(state)
			return true
		}
	case SessionWaitingApproval:
		if state.PendingApproval == nil {
			stopRecoveredRuntimeState(state)
			return true
		}
	case SessionWaitingInput:
		if state.PendingQuestion == nil {
			stopRecoveredRuntimeState(state)
			return true
		}
	case SessionRewinding:
		stopRecoveredRuntimeState(state)
		return true
	}
	return false
}

func stopRecoveredRuntimeState(state *RuntimeState) {
	state.Status = SessionStopped
	state.CurrentTurnID = ""
	state.CurrentRunMeta = nil
	resetFrozenTurnTools(state)
	state.PendingTool = nil
	state.PendingApproval = nil
	state.PendingQuestion = nil
	state.UpdatedAt = time.Now().UTC()
}

// Cancel sources that describe a run which ended on its own execution deadline or
// through an external cancel. A pending approval left behind by such a run is not
// resumable: the deadline already fired, so deciding it later must never restart
// the run (P0-4). "user_interrupt" is deliberately excluded — that path keeps its
// existing cross-run approval semantics.
const (
	runCancelSourceUserInterrupt    = "user_interrupt"
	runCancelSourceRunTimeout       = "run_timeout"
	runCancelSourceDeadline         = "deadline"
	runCancelSourceExecutionContext = "execution_context"
	runCancelSourceParentDeadline   = "parent_deadline"
	runCancelSourceParentContext    = "parent_context"
)

// sessionRunTerminalCancelSource reports whether a cancel source describes a run
// that must not be revived by a late approval decision.
func sessionRunTerminalCancelSource(source string) bool {
	switch strings.TrimSpace(source) {
	case runCancelSourceRunTimeout, runCancelSourceDeadline, runCancelSourceExecutionContext,
		runCancelSourceParentDeadline, runCancelSourceParentContext:
		return true
	default:
		return false
	}
}

func sessionRunCancelSource(ctx context.Context, execErr error, interrupted bool, result *agent.Result) string {
	if interrupted {
		return runCancelSourceUserInterrupt
	}
	if result != nil && result.LimitReason == "run_timeout" {
		return runCancelSourceRunTimeout
	}
	if errors.Is(execErr, context.DeadlineExceeded) {
		return runCancelSourceDeadline
	}
	if errors.Is(execErr, context.Canceled) {
		return runCancelSourceExecutionContext
	}
	if ctx != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return runCancelSourceParentDeadline
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return runCancelSourceParentContext
		}
	}
	return ""
}

// sessionRunCancelCause 是 run 内部取消的带标记 cause，让 session_end 的
// cancel_cause 与告警日志把兜底的 execution_context 细化到具体调用点。
type sessionRunCancelCause string

func (c sessionRunCancelCause) Error() string { return string(c) }

const (
	runCancelCauseSuperseded        = "superseded_by_new_run"
	runCancelCauseStallTimeout      = "stall_timeout"
	runCancelCauseInterruptGrace    = "interrupt_grace"
	runCancelCauseActorStop         = "actor_stop"
	runCancelCauseRelease           = "run_released"
	runCancelCauseLeaseLost         = "lease_lost"
	runCancelCauseAgentSessionClose = "agent_session_closed"
)

// cancelSessionRunCause 用带 cause 的取消函数中止 run；两个函数都缺失时静默返回。
// 旧路径若只调用普通 cancel，cause 退化为 context.Canceled（等价于父上下文取消）。
func cancelSessionRunCause(cancelCause context.CancelCauseFunc, cancel context.CancelFunc, source string) {
	if cancelCause != nil {
		cancelCause(sessionRunCancelCause(source))
		return
	}
	if cancel != nil {
		cancel()
	}
}

// sessionRunCancelDetail 细化取消来源：
//   - 内部取消（superseded_by_new_run / stall_timeout / interrupt_grace /
//     actor_stop / explicit_cancel / run_released）→ 直接返回该 source；
//   - 父上下文取消（CLI/web 的 turn ctx 被 cancel）→ parent_context(<caller source>)，
//     caller source 取 runtimeexecution.CancelSource(ctx)（CLI turn ctx 标记为
//     user_interrupt）；
//   - 非取消类（成功、deadline/timeout 已有专门分类）→ 返回空串，不写入 payload。
func sessionRunCancelDetail(runCtx, submitCtx context.Context, cancelSource string) string {
	if cancelSource != runCancelSourceExecutionContext && cancelSource != runCancelSourceUserInterrupt {
		return ""
	}
	if runCtx != nil {
		if cause := context.Cause(runCtx); cause != nil {
			var typed sessionRunCancelCause
			if errors.As(cause, &typed) && typed != "" {
				return string(typed)
			}
			if !errors.Is(cause, context.Canceled) {
				return "parent_context(" + cause.Error() + ")"
			}
		}
	}
	if submitCtx != nil {
		// CancelSource 未显式标记时返回默认值 parent_context；只有调用方显式
		// 标记过（如 CLI turn ctx 的 user_interrupt）才值得写进括号里。
		if source := strings.TrimSpace(runtimeexecution.CancelSource(submitCtx)); source != "" && source != runCancelSourceParentContext {
			return "parent_context(" + source + ")"
		}
	}
	return "parent_context"
}

func (a *SessionActor) updateState(ctx context.Context, mutate func(*RuntimeState) error) error {
	if a == nil {
		return nil
	}
	if a.LeaseLost() {
		return ErrSessionLeaseLost
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.statePersistMu.Lock()
	defer a.statePersistMu.Unlock()

	a.mu.RLock()
	var next *RuntimeState
	if a.state != nil {
		next = a.state.Clone()
	}
	a.mu.RUnlock()
	if next == nil {
		next = &RuntimeState{SessionID: a.id, Status: SessionIdle}
	}
	if mutate != nil {
		if err := mutate(next); err != nil {
			return err
		}
	}
	if next.UpdatedAt.IsZero() {
		next.UpdatedAt = time.Now().UTC()
	}

	if a.stateStore != nil {
		snapshot := next.Clone()
		var saveErr error
		for attempt := 1; attempt <= 3; attempt++ {
			saveErr = a.stateStore.SaveState(ctx, snapshot)
			if saveErr != nil && attempt < 3 {
				time.Sleep(time.Duration(attempt) * 25 * time.Millisecond)
			}
			if saveErr == nil {
				break
			}
		}
		if saveErr != nil {
			return saveErr
		}
	}

	// Install only after durable persistence succeeds. This keeps a failed
	// SaveState from exposing a phantom running turn or clearing recoverable
	// approval/tool state in memory.
	a.mu.Lock()
	a.state = next
	run := a.activeRun
	a.mu.Unlock()
	if run != nil {
		a.touchRunActivity(run, runtimeevents.Event{
			SessionID: a.id,
			Payload:   map[string]interface{}{"turn_id": run.turnID},
		})
	}
	return nil
}

// updateStateConvergent is for terminal/best-effort transitions whose local
// state must advance even when durable state persistence is unavailable. Its
// mutator must be idempotent and must not have side effects: on SaveState
// failure it is applied a second time to the current in-memory state.
func (a *SessionActor) updateStateConvergent(ctx context.Context, mutate func(*RuntimeState) error) error {
	if a == nil {
		return nil
	}
	if a.LeaseLost() {
		return ErrSessionLeaseLost
	}
	err := a.updateState(ctx, mutate)
	if err == nil || a == nil || mutate == nil {
		return err
	}

	a.statePersistMu.Lock()
	defer a.statePersistMu.Unlock()
	a.mu.Lock()
	if a.state == nil {
		a.state = &RuntimeState{SessionID: a.id, Status: SessionIdle}
	}
	fallbackErr := mutate(a.state)
	if a.state.UpdatedAt.IsZero() {
		a.state.UpdatedAt = time.Now().UTC()
	}
	a.mu.Unlock()
	if fallbackErr != nil {
		return errors.Join(err, fallbackErr)
	}
	return err
}

// UpdateStateForTest mutates runtime state for unit/integration tests.
// Prefer this over reflecting into private fields.
func (a *SessionActor) UpdateStateForTest(ctx context.Context, mutate func(*RuntimeState) error) error {
	return a.updateState(ctx, mutate)
}

func (a *SessionActor) recordPendingToolCall(ctx context.Context, pending *PendingToolInvocation) error {
	if a == nil || pending == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// P2 单写者收敛：run 中优先在真身上操作（loop 并发写历史不受副本写回覆盖）；
	// run 外回退 loadSession 语义。
	session := a.RunLiveSession(ctx)
	if session == nil {
		var err error
		session, err = a.loadSession(ctx)
		if err != nil {
			return err
		}
	}
	batchCtx, _ := agent.ToolBatchContextFromContext(ctx)
	ensurePendingToolBatchInSession(session, pending, batchCtx.CompletedToolMessages)
	return a.persistSession(ctx, session)
}

func (a *SessionActor) resumePendingToolWithResult(ctx context.Context, state *RuntimeState, content interface{}, toolErr string, metadata ...map[string]interface{}) error {
	if a == nil {
		return fmt.Errorf("session actor is nil")
	}
	if state == nil || state.PendingTool == nil {
		return fmt.Errorf("pending tool not found")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// P2 单写者收敛：run 中优先在真身上操作；recordPendingToolCall 在真身上
	// 落了 assistant(tool_calls) 后真身已包含它，无需重新 loadSession。
	session := a.RunLiveSession(ctx)
	freshLoad := false
	if session == nil {
		var err error
		session, err = a.loadSession(ctx)
		if err != nil {
			return err
		}
		freshLoad = true
	}
	if !sessionHasToolCall(session, state.PendingTool.ToolCallID) {
		if err := a.recordPendingToolCall(ctx, state.PendingTool); err != nil {
			return err
		}
		if freshLoad {
			// run 外路径：record 刚写回 store，重新加载。
			loaded, loadErr := a.loadSession(ctx)
			if loadErr != nil {
				return loadErr
			}
			session = loaded
		}
	}
	if sessionHasToolResult(session, state.PendingTool.ToolCallID) {
		return a.resumeFromPersistedToolResult(ctx, state, session)
	}
	toolMessage, err := a.buildPendingToolResultMessage(ctx, state.PendingTool, content, toolErr, metadata...)
	if err != nil {
		return err
	}
	// A denied or expired approval returned a synthetic result, not a tool
	// execution. Never infer this from the rendered (possibly localized) text.
	if state.PendingApproval != nil && state.PendingTool.ExecutionState == "" {
		toolMessage.Metadata = historyguard.MarkNotExecuted(toolMessage.Metadata)
	}
	session.AddMessage(*toolMessage)
	if err := a.persistSession(ctx, session); err != nil {
		return err
	}
	return a.resumePendingBatchAfterCurrentResult(ctx, state, state.PendingTool, session, false)
}

func (a *SessionActor) resumeFromPersistedToolResult(ctx context.Context, state *RuntimeState, session *Session) error {
	if a == nil {
		return fmt.Errorf("session actor is nil")
	}
	if state == nil || state.PendingTool == nil {
		return fmt.Errorf("pending tool not found")
	}
	if session == nil {
		return fmt.Errorf("session is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return a.resumePendingBatchAfterCurrentResult(ctx, state, state.PendingTool, session, true)
}

func (a *SessionActor) appendPendingToolReceiptToSession(ctx context.Context, pending *PendingToolInvocation, session *Session) (*Session, error) {
	if a == nil {
		return nil, fmt.Errorf("session actor is nil")
	}
	if pending == nil {
		return nil, fmt.Errorf("pending tool not found")
	}
	if session == nil {
		return nil, fmt.Errorf("session is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if sessionHasToolResult(session, pending.ToolCallID) {
		return session, nil
	}
	message, ok := decodePendingToolResultMessage(pending.ResultMessageJSON)
	if !ok || message == nil {
		return nil, fmt.Errorf("pending tool result receipt not found")
	}
	session.AddMessage(*message)
	if err := a.persistSession(ctx, session); err != nil {
		return nil, err
	}
	return session, nil
}

func (a *SessionActor) resumeApprovedPendingTool(ctx context.Context, state *RuntimeState, patchedArgs json.RawMessage) error {
	if a == nil {
		return fmt.Errorf("session actor is nil")
	}
	if state == nil || state.PendingTool == nil {
		return fmt.Errorf("pending tool not found")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// P2 单写者收敛：run 中优先在真身上操作（同 resumePendingToolWithResult）。
	session := a.RunLiveSession(ctx)
	freshLoad := false
	if session == nil {
		var err error
		session, err = a.loadSession(ctx)
		if err != nil {
			return err
		}
		freshLoad = true
	}
	pending := *state.PendingTool
	if len(patchedArgs) > 0 {
		applyPendingToolPatchedArgs(&pending, patchedArgs)
	}
	if !sessionHasToolCall(session, pending.ToolCallID) {
		if err := a.recordPendingToolCall(ctx, &pending); err != nil {
			return err
		}
		if freshLoad {
			// run 外路径：record 刚写回 store，重新加载。
			loaded, loadErr := a.loadSession(ctx)
			if loadErr != nil {
				return loadErr
			}
			session = loaded
		}
	}
	if sessionHasToolResult(session, pending.ToolCallID) {
		return a.resumeFromPersistedToolResult(ctx, state, session)
	}
	if receipt, message, ok, err := a.loadStoredToolReceipt(ctx, a.id, pending.ToolCallID); err != nil {
		return err
	} else if ok && message != nil {
		a.markReplayedToolReceipt(pending.ToolCallID)
		session.AddMessage(*message)
		if err := a.persistSession(ctx, session); err != nil {
			return err
		}
		a.publishToolReceiptEvent(EventToolReceiptReplayed, strings.TrimSpace(state.CurrentTurnID), "receipt_store", *receipt)
		return a.resumeFromPersistedToolResult(ctx, state, session)
	}
	if strings.TrimSpace(pending.ExecutionState) == PendingToolExecutionCompleted {
		appended, appendErr := a.appendPendingToolReceiptToSession(ctx, &pending, session)
		if appendErr != nil {
			return appendErr
		}
		session = appended
		a.markReplayedToolReceipt(pending.ToolCallID)
		a.publishToolReceiptEvent(EventToolReceiptReplayed, strings.TrimSpace(state.CurrentTurnID), "runtime_state", toolExecutionReceiptFromPending(a.id, &pending))
		return a.resumeFromPersistedToolResult(ctx, state, session)
	}
	if strings.TrimSpace(pending.ExecutionState) == PendingToolExecutionStarted {
		toolMessage, err := a.buildPendingToolResultMessage(ctx, &pending, nil, "approved tool execution may have completed before interruption; verify side effects before retrying")
		if err != nil {
			return err
		}
		session.AddMessage(*toolMessage)
		if err := a.persistSession(ctx, session); err != nil {
			return err
		}
		return a.resumeFromPersistedToolResult(ctx, state, session)
	}
	if err := a.updateState(ctx, func(runtimeState *RuntimeState) error {
		if runtimeState.PendingTool == nil || runtimeState.PendingTool.ToolCallID != state.PendingTool.ToolCallID {
			return fmt.Errorf("pending tool changed while resuming")
		}
		if len(patchedArgs) > 0 {
			applyPendingToolPatchedArgs(runtimeState.PendingTool, patchedArgs)
		}
		runtimeState.PendingTool.ExecutionState = PendingToolExecutionStarted
		runtimeState.PendingTool.ExecutionStartedAt = time.Now().UTC()
		runtimeState.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		return err
	}
	runMeta := state.CurrentRunMeta.Clone()
	runCtx := team.WithRunMeta(ctx, runMeta)
	runCtx = a.withParentToolIdentity(runCtx, state.CurrentTurnID, state.CurrentEpisodeID)
	a.rememberResumedExternalDirectoryAdmission(runCtx, session, state.PendingApproval, &pending, len(patchedArgs) > 0)
	runCtx = agent.WithToolWhitelist(runCtx, pending.ToolWhitelist)
	if pending.LocalMutation {
		runCtx = toolmutation.BindLocal(runCtx, pending.ToolName)
	}
	message, err := a.agent.ExecuteApprovedToolCall(runCtx, a.id, runtimetypes.ToolCall{
		ID:       pending.ToolCallID,
		Type:     pending.ToolType,
		Name:     pending.ToolName,
		Args:     decodePendingToolArgs(pending.ArgsJSON),
		RawInput: pending.RawInput,
	}, session.GetMessages())
	if err != nil {
		return err
	}
	receipt, err := encodePendingToolResultMessage(message)
	if err != nil {
		return err
	}
	storedReceipt := newToolExecutionReceipt(a.id, pending.ToolCallID, pending.ToolName, receipt, time.Now().UTC())
	if len(pending.ArgsJSON) > 0 {
		storedReceipt.ArgsJSON = append(json.RawMessage(nil), pending.ArgsJSON...)
	}
	if err := a.saveStoredToolReceipt(ctx, storedReceipt); err != nil {
		return err
	}
	a.publishToolReceiptEvent(EventToolReceiptRecorded, strings.TrimSpace(state.CurrentTurnID), "receipt_store", storedReceipt)
	if err := a.updateState(ctx, func(runtimeState *RuntimeState) error {
		if runtimeState.PendingTool == nil || runtimeState.PendingTool.ToolCallID != state.PendingTool.ToolCallID {
			return fmt.Errorf("pending tool changed while storing receipt")
		}
		runtimeState.PendingTool.ResultMessageJSON = receipt
		runtimeState.PendingTool.ExecutionState = PendingToolExecutionCompleted
		runtimeState.PendingTool.ExecutionCompletedAt = time.Now().UTC()
		runtimeState.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		return err
	}
	session.AddMessage(*message)
	if err := a.persistSession(ctx, session); err != nil {
		return err
	}
	return a.resumePendingBatchAfterCurrentResult(ctx, state, &pending, session, true)
}

func (a *SessionActor) buildPendingToolResultMessage(ctx context.Context, pending *PendingToolInvocation, content interface{}, toolErr string, metadata ...map[string]interface{}) (*runtimetypes.Message, error) {
	if a == nil || pending == nil {
		return nil, fmt.Errorf("pending tool is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	gateway := a.agent.GetOutputGateway()
	var toolMetadata map[string]interface{}
	if len(metadata) > 0 && len(metadata[0]) > 0 {
		toolMetadata = make(map[string]interface{}, len(metadata[0]))
		for key, value := range metadata[0] {
			toolMetadata[key] = value
		}
	}
	envelope, gatewayErr := gateway.Process(ctx, runtimeoutput.RawToolResult{
		SessionID:  a.id,
		ToolName:   pending.ToolName,
		ToolCallID: pending.ToolCallID,
		Content:    content,
		Error:      toolErr,
		Metadata:   toolMetadata,
		Args:       decodePendingToolArgs(pending.ArgsJSON),
	})
	message := runtimetypes.NewToolMessage(pending.ToolCallID, "")
	message.Content = runtimeoutput.RenderToolResultContentForModel(content, toolErr, envelope)
	if envelope != nil {
		if len(envelope.Metadata) > 0 {
			message.Metadata = runtimetypes.NewMetadata()
			for key, value := range envelope.Metadata {
				message.Metadata[key] = value
			}
		}
	}
	if gatewayErr != nil && message.Metadata != nil {
		message.Metadata["gateway_error"] = gatewayErr.Error()
	}
	return message, nil
}

func (a *SessionActor) resumePendingBatchAfterCurrentResult(ctx context.Context, state *RuntimeState, pending *PendingToolInvocation, session *Session, deleteStoredReceipt bool) error {
	if a == nil {
		return fmt.Errorf("session actor is nil")
	}
	if state == nil || pending == nil {
		return fmt.Errorf("pending tool not found")
	}
	if session == nil {
		return fmt.Errorf("session is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	turnID := strings.TrimSpace(state.CurrentTurnID)
	// P0-2: never restart a run that already ended in a terminal cancellation
	// class. The durable reason field is the signal; a superseded/foreign run
	// token is refused by run ownership instead. 灰度关闭（§8）时该断言不生效，
	// 恢复入口回到引入守卫前的行为。
	if reason := strings.TrimSpace(state.LastRunTerminalReason); a.terminalGuard && reason != "" {
		return fmt.Errorf("%w: %s", errSessionRunTerminal, reason)
	}
	if turnID == "" {
		// 审批/问答恢复也是一次 resume：挂起态（§6.12）下必须落回同一 turn，
		// 其余情况由 nextTurnID 新开 turn（与 submit/continue 同一口径，AC-P2-7a）。
		selectedTurnID, err := a.nextTurnIDChecked(ctx)
		if err != nil {
			return err
		}
		turnID = selectedTurnID
	}
	run := a.claimSessionRun(turnID, nil, nil)
	runCtx := withSessionRunControl(ctx, run)
	ensurePendingToolBatchInSession(session, pending, nil)
	if err := a.persistSession(runCtx, session); err != nil {
		a.releaseSessionRun(run)
		return err
	}
	recoveryPending := clonePendingToolInvocation(pending, false)
	runMeta := state.CurrentRunMeta.Clone()
	if err := a.updateState(ctx, func(runtimeState *RuntimeState) error {
		if runtimeState.PendingTool == nil || runtimeState.PendingTool.ToolCallID != state.PendingTool.ToolCallID {
			return fmt.Errorf("pending tool changed while resuming")
		}
		runtimeState.PendingTool = nil
		runtimeState.PendingApproval = nil
		runtimeState.PendingQuestion = nil
		runtimeState.Status = SessionRunning
		runtimeState.CurrentTurnID = turnID
		runtimeState.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		a.releaseSessionRun(run)
		return err
	}
	if deleteStoredReceipt {
		a.deleteStoredToolReceipt(context.Background(), a.id, pending.ToolCallID)
	}
	runCtx = a.withParentToolIdentity(runCtx, turnID, state.CurrentEpisodeID)
	a.startPendingBatchRecoveryRun(runCtx, session, recoveryPending, turnID, runMeta, run)
	return nil
}

func (a *SessionActor) withParentToolIdentity(ctx context.Context, turnID, episodeID string) context.Context {
	ctx = agent.WithTurnID(ctx, turnID)
	ctx = agent.WithEpisodeID(ctx, episodeID)
	if coordinator := a.agent.ParentCoordinator(); coordinator != nil && coordinator.Mailbox != nil && coordinator.Required != nil {
		ctx = toolctx.WithJobMailbox(ctx, a.id, turnID, episodeID)
	}
	return ctx
}

func (a *SessionActor) startPendingBatchRecoveryRun(ctx context.Context, session *Session, pending *PendingToolInvocation, turnID string, runMeta *team.RunMeta, run *sessionRunControl) {
	if a == nil || session == nil || pending == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancelCause := context.WithCancelCause(ctx)
	cancel := func() { cancelCause(context.Canceled) }
	runCtx = team.WithRunMeta(runCtx, runMeta)
	runCtx = agent.WithTurnToolSurfaceSnapshot(runCtx, a.turnToolSurfaceSnapshot(turnID))
	if !a.installSessionRunCancel(run, cancel, cancelCause) {
		cancel()
		a.releaseSessionRun(run)
		return
	}
	// The remaining batch executes before the normal model-loop run startup.
	// Rebind admission memory to this recovered run rather than a canceled
	// approval waiter's closure.
	a.prepareExternalDirectoryAdmission(runCtx, session)
	a.activeRunWG.Add(1)
	go func() {
		defer a.activeRunWG.Done()
		defer func() {
			if recovered := recover(); recovered != nil {
				a.finishSessionRunAfterPanic(session, turnID, run, recovered)
			}
		}()
		if err := executePendingBatchSafely(a, runCtx, session, pending); err != nil {
			cancel()
			a.clearSessionRunCancel(run)
			if sessionRunPanicked(err) {
				a.finishSessionRunAfterPanic(session, turnID, run, err)
				return
			}
			a.finishPendingBatchRecovery(session, turnID, err, run)
			return
		}
		cancel()
		a.clearSessionRunCancel(run)
		if !a.sessionRunOwnsRunningState(run) {
			a.finishPendingBatchRecovery(session, turnID, context.Canceled, run)
			return
		}
		a.startSessionRun(withSessionRunControl(context.Background(), run), session, "", true, turnID, runMeta, runRouteOverrideFromRunMeta(runMeta), nil, nil, nil, run)
	}()
}

func (a *SessionActor) executeRemainingPendingBatch(ctx context.Context, session *Session, pending *PendingToolInvocation) error {
	if a == nil || a.agent == nil {
		return fmt.Errorf("agent is not configured")
	}
	if session == nil || pending == nil {
		return fmt.Errorf("pending batch is not available")
	}
	batch := pendingRuntimeToolCalls(session, pending)
	if len(batch) == 0 {
		return nil
	}
	currentIndex := 0
	for index, call := range batch {
		if strings.TrimSpace(call.ID) == strings.TrimSpace(pending.ToolCallID) {
			currentIndex = index
			break
		}
	}
	for index := currentIndex + 1; index < len(batch); index++ {
		call := batch[index]
		if strings.TrimSpace(call.ID) == "" || sessionHasToolResult(session, call.ID) {
			continue
		}
		message, err := a.agent.ExecuteToolCall(agent.WithToolWhitelist(ctx, pending.ToolWhitelist), a.id, call, session.GetMessages(), batch)
		if err != nil {
			return err
		}
		session.AddMessage(*message)
		if err := a.persistSession(ctx, session); err != nil {
			return err
		}
	}
	return nil
}

func (a *SessionActor) finishPendingBatchRecovery(session *Session, turnID string, execErr error, run *sessionRunControl) {
	if a == nil {
		return
	}
	if !a.sessionRunOwned(run) {
		return
	}
	run.finalizing.Store(true)
	status := SessionIdle
	if run.interrupted.Load() || errors.Is(execErr, context.Canceled) || errors.Is(execErr, context.DeadlineExceeded) ||
		(execErr != nil && (strings.Contains(execErr.Error(), "context canceled") || strings.Contains(execErr.Error(), "deadline exceeded"))) {
		status = SessionStopped
	}
	finalizeCtx := withSessionRunControl(context.Background(), run)
	if session != nil {
		if persistErr := a.persistSession(finalizeCtx, session); persistErr != nil &&
			!errors.Is(persistErr, errSessionRunSuperseded) && execErr == nil {
			execErr = persistErr
		}
	}
	if a.sessionRunOwned(run) {
		_ = a.updateStateConvergent(context.Background(), func(state *RuntimeState) error {
			if state.CurrentTurnID != strings.TrimSpace(turnID) {
				return nil
			}
			state.Status = status
			state.CurrentTurnID = ""
			state.CurrentRunMeta = nil
			resetFrozenTurnTools(state)
			state.PendingTool = nil
			state.PendingApproval = nil
			state.PendingQuestion = nil
			state.UpdatedAt = time.Now().UTC()
			return nil
		})
		if run.terminalEventPublished.CompareAndSwap(false, true) {
			a.publish(runtimeevents.Event{
				Type:      EventSessionEnd,
				SessionID: a.id,
				TraceID:   strings.TrimSpace(turnID),
				// A4：resume 型终态同样带出已产出的部分产物（取源与主路径一致，
				// 见 actor_partial_product.go 的 pendingBatchRecoveryPayload）。
				Payload: pendingBatchRecoveryPayload(turnID, execErr, status, session),
			})
		}
	}
	a.releaseSessionRun(run)
}

func withSessionRunControl(ctx context.Context, run *sessionRunControl) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if run == nil {
		return ctx
	}
	return context.WithValue(ctx, sessionRunControlContextKey{}, run)
}

func withMailboxContinuation(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, mailboxContinuationContextKey{}, true)
}

func isMailboxContinuation(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	value, _ := ctx.Value(mailboxContinuationContextKey{}).(bool)
	return value
}

func sessionRunControlFromContext(ctx context.Context) (*sessionRunControl, bool) {
	if ctx == nil {
		return nil, false
	}
	run, ok := ctx.Value(sessionRunControlContextKey{}).(*sessionRunControl)
	return run, ok && run != nil
}

// foreignSessionRunControl reports whether ctx carries a run-ownership token
// minted by a different session actor. Tokens without a recorded owner (legacy
// or hand-built) are treated as local so the superseded-run guard stays intact.
func foreignSessionRunControl(ctx context.Context, sessionID string) (*sessionRunControl, bool) {
	run, ok := sessionRunControlFromContext(ctx)
	if !ok {
		return nil, false
	}
	owner := strings.TrimSpace(run.sessionID)
	if owner == "" || owner == strings.TrimSpace(sessionID) {
		return nil, false
	}
	return run, true
}

// detachForeignSessionRunControl drops a run token that belongs to another
// session actor. Control-plane callers (subagent_approve, answer
// question, …) reach this actor through the broker with the caller's run
// context, and judgeOwnership would otherwise reject every write with
// errSessionRunSuperseded. This actor's own token — including a stale
// generation — is kept so a genuinely superseded local run is still refused.
func (a *SessionActor) detachForeignSessionRunControl(ctx context.Context) context.Context {
	if a == nil || ctx == nil {
		return ctx
	}
	if _, foreign := foreignSessionRunControl(ctx, a.id); !foreign {
		return ctx
	}
	return sessionRunControlDetachedContext{Context: ctx}
}

// sessionRunControlDetachedContext hides the run-ownership token carried by the
// wrapped context while leaving cancellation, deadlines and every other value
// untouched. context.WithoutValue is newer than the toolchain floor of this
// repository (Go 1.21 for the Win7 target), so the detach uses a shadowing
// wrapper instead of the upstream helper.
type sessionRunControlDetachedContext struct {
	context.Context
}

func (c sessionRunControlDetachedContext) Value(key any) any {
	if _, ok := key.(sessionRunControlContextKey); ok {
		return nil
	}
	return c.Context.Value(key)
}

func sessionRunTurnID(run *sessionRunControl) string {
	if run == nil {
		return ""
	}
	return strings.TrimSpace(run.turnID)
}

func (run *sessionRunControl) complete(result SubmitResult) {
	if run == nil {
		return
	}
	run.replyOnce.Do(func() {
		run.completed.Store(true)
		if run.reply != nil {
			run.reply <- result
		}
		if run.finished != nil {
			close(run.finished)
		}
	})
}

// CancelActiveRunForClose arbitrates a close cancellation against the owner's
// transition to finalizing. The owner retains turn/episode identity and writes
// its ordinary final result. A nil done channel means there is no live run.
func (a *SessionActor) CancelActiveRunForClose(reason string) (<-chan struct{}, bool) {
	if a == nil {
		return nil, false
	}
	a.runLifecycleMu.Lock()
	defer a.runLifecycleMu.Unlock()
	a.closeRequested.Store(true)
	a.mu.Lock()
	run := a.activeRun
	if run == nil && a.terminalRun != nil && !a.terminalRun.completed.Load() {
		run = a.terminalRun
	}
	if run == nil || run.abandoned.Load() {
		a.mu.Unlock()
		return nil, false
	}
	done := run.finished
	if run.finalizing.Load() {
		a.mu.Unlock()
		return done, false
	}
	run.interrupted.Store(true)
	reason = strings.TrimSpace(reason)
	if reason != "" {
		r := reason
		run.closeReason.Store(&r)
	}
	cancel, cancelCause := run.cancel, run.cancelCause
	run.cancel, run.cancelCause = nil, nil
	a.mu.Unlock()
	cancelSessionRunCause(cancelCause, cancel, runCancelCauseAgentSessionClose)
	return done, true
}

// OwnsRunContext reports whether ctx carries this actor's live execution token.
// Hosts use it to avoid waiting on the current run from one of its own tools.
func (a *SessionActor) OwnsRunContext(ctx context.Context) bool {
	if a == nil {
		return false
	}
	run, ok := sessionRunControlFromContext(ctx)
	return ok && strings.TrimSpace(run.sessionID) == strings.TrimSpace(a.id) && !run.abandoned.Load()
}

func WaitForSessionRun(ctx context.Context, done <-chan struct{}) error {
	if done == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *SessionActor) retireInterruptedSessionRunAfter(run *sessionRunControl, delay time.Duration) {
	if a == nil || run == nil {
		return
	}
	retire := func() {
		if run.finalizing.Load() {
			return
		}
		if a.abandonSessionRun(run, runCancelCauseInterruptGrace) {
			a.releaseDetachedSessionRunWait(run)
			run.complete(SubmitResult{Err: context.Canceled})
			return
		}
		// The execution loop may have entered finalization while abandonment
		// was acquiring lifecycle ownership. Preserve its structured result.
		if !run.finalizing.Load() {
			run.complete(SubmitResult{Err: context.Canceled})
		}
	}
	if delay <= 0 {
		retire()
		return
	}
	time.AfterFunc(delay, retire)
}

func (a *SessionActor) releaseSessionRunWait(run *sessionRunControl) {
	a.releaseSessionRunWaitMode(run, false)
}

func (a *SessionActor) detachSessionRunWait(run *sessionRunControl) {
	if run == nil {
		return
	}
	run.runWaitMu.Lock()
	run.runWaitDetached = true
	run.runWaitMu.Unlock()
}

func (a *SessionActor) releaseDetachedSessionRunWait(run *sessionRunControl) {
	a.releaseSessionRunWaitMode(run, true)
}

func (a *SessionActor) trackSessionRunWait(run *sessionRunControl) {
	if a == nil || run == nil {
		return
	}
	run.runWaitMu.Lock()
	defer run.runWaitMu.Unlock()
	if run.runWaitTracked {
		return
	}
	a.activeRunWG.Add(1)
	run.runWaitTracked = true
	if run.runWaitReleasePending {
		run.runWaitOnce.Do(func() {
			a.activeRunWG.Done()
		})
	}
}

func (a *SessionActor) releaseSessionRunWaitMode(run *sessionRunControl, allowDetached bool) {
	if a == nil || run == nil {
		return
	}
	run.runWaitMu.Lock()
	defer run.runWaitMu.Unlock()
	if run.runWaitDetached && !allowDetached {
		return
	}
	if !run.runWaitTracked {
		// A forced supersession can win the race with asynchronous run startup.
		// Remember the release so tracking performs a balanced Add/Done pair.
		run.runWaitReleasePending = true
		return
	}
	run.runWaitOnce.Do(func() {
		a.activeRunWG.Done()
	})
}

func sessionRunEventMatches(run *sessionRunControl, event runtimeevents.Event, sessionID string) bool {
	if run == nil {
		return false
	}
	sessionMatched := false
	if eventSessionID := strings.TrimSpace(event.SessionID); eventSessionID != "" {
		if eventSessionID != strings.TrimSpace(sessionID) {
			return false
		}
		sessionMatched = true
	}
	if event.Payload != nil {
		if eventTurnID, ok := event.Payload["turn_id"].(string); ok && strings.TrimSpace(eventTurnID) != "" {
			return strings.TrimSpace(eventTurnID) == run.turnID
		}
	}
	if traceID := strings.TrimSpace(event.TraceID); strings.HasPrefix(traceID, "turn_") {
		return traceID == run.turnID
	}
	// Anonymous events on a shared agent bus are not proof of progress for this
	// session; require at least a positive session match when no turn is present.
	return sessionMatched
}

func (a *SessionActor) claimSessionRun(turnID string, stripMetadataKeys []string, reply chan SubmitResult) *sessionRunControl {
	if a == nil {
		return nil
	}
	a.runLifecycleMu.Lock()
	defer a.runLifecycleMu.Unlock()
	if a.closeRequested.Load() {
		return nil
	}

	run := &sessionRunControl{
		sessionID:         a.id,
		generation:        a.runSequence.Add(1),
		turnID:            strings.TrimSpace(turnID),
		stripMetadataKeys: normalizedMetadataKeys(append(append([]string{}, stripMetadataKeys...), runtimetypes.MetadataKeyTransientPrompt)),
		reply:             reply,
		finished:          make(chan struct{}),
	}
	run.lastActivity.Store(time.Now().UnixNano())

	var (
		previous              *sessionRunControl
		superseded            *sessionRunControl
		supersededCancel      context.CancelFunc
		supersededCancelCause context.CancelCauseFunc
	)
	a.mu.Lock()
	if previous = a.activeRun; previous != nil {
		// A completed run can briefly remain installed after it exposes
		// idle/stopped state. Replacing that finalizing token is safe, but
		// canceling it would incorrectly discard its successful public result.
		if !previous.finalizing.Load() {
			superseded = previous
			a.detachSessionRunWait(previous)
			previous.interrupted.Store(true)
			previous.abandoned.Store(true)
			supersededCancel = previous.cancel
			supersededCancelCause = previous.cancelCause
			previous.cancel = nil
			previous.cancelCause = nil
		}
	}
	a.mu.Unlock()
	if supersededCancel != nil || supersededCancelCause != nil {
		cancelSessionRunCause(supersededCancelCause, supersededCancel, runCancelCauseSuperseded)
	}
	if superseded != nil {
		superseded.complete(SubmitResult{Err: context.Canceled})
	}

	// Do not install the successor until any predecessor write that passed its
	// ownership check has drained. Cancellation/completion happen first so an
	// uncooperative provider or cancel-aware store cannot strand the old caller.
	a.sessionPersistMu.Lock()
	a.mu.Lock()
	a.activeRun = run
	a.mu.Unlock()
	a.sessionPersistMu.Unlock()
	if superseded != nil {
		a.releaseDetachedSessionRunWait(superseded)
	}
	return run
}

func (a *SessionActor) installSessionRunCancel(run *sessionRunControl, cancel context.CancelFunc, cancelCause context.CancelCauseFunc) bool {
	if a == nil || run == nil || cancel == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.activeRun != run || run.abandoned.Load() || run.interrupted.Load() {
		return false
	}
	run.cancel = cancel
	run.cancelCause = cancelCause
	return true
}

func (a *SessionActor) clearSessionRunCancel(run *sessionRunControl) {
	if a == nil || run == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.activeRun == run {
		run.cancel = nil
		run.cancelCause = nil
	}
}

func (a *SessionActor) sessionRunOwned(run *sessionRunControl) bool {
	if a == nil || run == nil || run.abandoned.Load() {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.activeRun == run && a.activeRun.generation == run.generation
}

func (a *SessionActor) sessionRunOwnsRunningState(run *sessionRunControl) bool {
	if a == nil || run == nil || run.abandoned.Load() || run.interrupted.Load() {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.activeRun == run &&
		a.activeRun.generation == run.generation &&
		a.state != nil &&
		a.state.Status == SessionRunning &&
		a.state.CurrentTurnID == run.turnID
}

func (a *SessionActor) activeSessionRunMetadataKeys() []string {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.activeRun == nil || a.activeRun.abandoned.Load() || a.activeRun.interrupted.Load() {
		return nil
	}
	return append([]string(nil), a.activeRun.stripMetadataKeys...)
}

func (a *SessionActor) releaseSessionRun(run *sessionRunControl) {
	if a == nil || run == nil {
		return
	}
	// P2 单写者收敛：run 终结即解除真身引用，恢复路径此后回退 loadSession 语义。
	run.detachLiveSession()
	var (
		cancel      context.CancelFunc
		cancelCause context.CancelCauseFunc
	)
	finished := false
	a.mu.Lock()
	if a.activeRun == run {
		cancel = run.cancel
		cancelCause = run.cancelCause
		run.cancel = nil
		run.cancelCause = nil
		a.activeRun = nil
		a.terminalRun = run
		finished = true
	}
	a.mu.Unlock()
	if cancel != nil || cancelCause != nil {
		cancelSessionRunCause(cancelCause, cancel, runCancelCauseRelease)
	}
	// The run that owned the actor slot has fully ended (or was superseded by
	// a newer run, in which case the newer run owns the slot and will trigger
	// this callback when it ends). Notify the host so a run-scoped session
	// lease can be released while the actor stays idle.
	if finished && a.onRunFinished != nil {
		a.onRunFinished()
	}
}

func (a *SessionActor) abandonSessionRun(run *sessionRunControl, source string) bool {
	if a == nil || run == nil {
		return false
	}
	a.runLifecycleMu.Lock()
	defer a.runLifecycleMu.Unlock()

	var (
		cancel      context.CancelFunc
		cancelCause context.CancelCauseFunc
	)
	a.mu.Lock()
	if a.activeRun != run || run.abandoned.Load() || run.finalizing.Load() {
		a.mu.Unlock()
		return false
	}
	a.detachSessionRunWait(run)
	run.interrupted.Store(true)
	run.abandoned.Store(true)
	cancel = run.cancel
	cancelCause = run.cancelCause
	run.cancel = nil
	run.cancelCause = nil
	a.activeRun = nil
	a.mu.Unlock()
	if cancel != nil || cancelCause != nil {
		cancelSessionRunCause(cancelCause, cancel, source)
	}

	// A persist that passed its ownership check before abandonment may still be
	// writing a full session row. Drain it before OnRunStalled can release the
	// lease or a local successor can load the session, fencing stale history.
	a.sessionPersistMu.Lock()
	a.sessionPersistMu.Unlock()
	return true
}

func (a *SessionActor) interruptActiveSessionRun() *sessionRunControl {
	return a.interruptActiveSessionRunForTurn("")
}

// interruptActiveSessionRunForTurn cancels the active run only when its turn
// identity matches target. An empty target keeps the historical "cancel
// whatever is active" behavior used by untargeted stop/ESC paths.
func (a *SessionActor) interruptActiveSessionRunForTurn(target string) *sessionRunControl {
	if a == nil {
		return nil
	}
	target = strings.TrimSpace(target)
	a.mu.Lock()
	run := a.activeRun
	if run != nil && target != "" && strings.TrimSpace(run.turnID) != target {
		run = nil
	}
	var (
		cancel      context.CancelFunc
		cancelCause context.CancelCauseFunc
	)
	if run != nil {
		run.interrupted.Store(true)
		cancel = run.cancel
		cancelCause = run.cancelCause
		run.cancel = nil
		run.cancelCause = nil
	}
	a.mu.Unlock()
	if cancel != nil || cancelCause != nil {
		cancelSessionRunCause(cancelCause, cancel, runCancelSourceUserInterrupt)
	}
	// P0-1：中断是一次 run 级状态迁移（§5.4）；仅在实际中断了活动 run 时上报。
	if run != nil {
		a.noteProgress("interrupt")
	}
	return run
}

func (a *SessionActor) activeRunTurnID() string {
	if a == nil {
		return ""
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return sessionRunTurnID(a.activeRun)
}

// MarkUserInterrupt 以「用户中断」语义同步取消当前活动 run：标记 run.interrupted
// 并以 user_interrupt cause 取消 run ctx，返回被中断的 run（无活动 run 时为 nil）。
//
// 宿主在硬停 actor（StopAsync/StopContext）之前调用它：命令环繁忙时
// Interrupt 命令可能来不及处理，若只依赖命令路径，随后的硬停会把本回合记成
// execution_context（用户看到 "context canceled"）。先打标可保证
// session_end 的 cancel_source/cancel_cause 仍是 user_interrupt。
func (a *SessionActor) MarkUserInterrupt() *sessionRunControl {
	if a == nil {
		return nil
	}
	return a.interruptActiveSessionRun()
}

func (a *SessionActor) cancelActive() {
	if a == nil {
		return
	}
	a.mu.Lock()
	var (
		cancel      context.CancelFunc
		cancelCause context.CancelCauseFunc
		run         *sessionRunControl
	)
	if a.activeRun != nil {
		run = a.activeRun
		cancel = run.cancel
		cancelCause = run.cancelCause
		run.cancel = nil
		run.cancelCause = nil
	}
	reason := a.pendingStopReason
	a.pendingStopReason = ""
	a.mu.Unlock()
	if run != nil && reason != "" {
		run.setStopReason(reason)
	}
	if cancel != nil || cancelCause != nil {
		cancelSessionRunCause(cancelCause, cancel, runCancelCauseActorStop)
	}
}

// SetNextStopReason 登记下一次宿主停 actor 的原因标签，供 session_end 归因。
// 只影响随后由 StopAsync/StopContext 触发的取消；被 cancelActive 消费后即清空，
// 因此不会污染后续与本次停止无关的取消（用户中断/父上下文取消/顶替）。
func (a *SessionActor) SetNextStopReason(reason string) {
	if a == nil {
		return
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return
	}
	a.mu.Lock()
	a.pendingStopReason = reason
	a.mu.Unlock()
}

// setStopReason 记录本 run 被宿主停止的原因标签（原子写，读侧见 stopReason）。
func (r *sessionRunControl) setStopReason(reason string) {
	if r == nil {
		return
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return
	}
	r.stopReason.Store(&reason)
}

// hostedStopReason 返回本 run 被宿主停止的原因标签；非宿主停 actor 的取消返回空串。
func (r *sessionRunControl) hostedStopReason() string {
	if r == nil {
		return ""
	}
	if value := r.stopReason.Load(); value != nil {
		return strings.TrimSpace(*value)
	}
	return ""
}

// RequestApproval implements runtimepolicy.ApprovalHandler for interactive approvals.
func (a *SessionActor) RequestApproval(ctx context.Context, req runtimepolicy.ApprovalRequest) (runtimepolicy.ApprovalResponse, error) {
	if a == nil {
		return runtimepolicy.ApprovalResponse{}, fmt.Errorf("session actor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(req.ID) == "" {
		req.ID = "approval_" + uuid.NewString()
	}
	if strings.TrimSpace(req.SessionID) == "" {
		req.SessionID = a.id
	}
	if approvalRequestExpired(&req, time.Now().UTC()) {
		return runtimepolicy.ApprovalResponse{}, approvalExpiredError(&req)
	}
	pendingTool, err := newPendingToolInvocation(ctx, req.ToolCallID, req.ToolName, req.ArgsJSON)
	if err != nil {
		return runtimepolicy.ApprovalResponse{}, err
	}
	if err := a.recordPendingToolCall(ctx, pendingTool); err != nil {
		return runtimepolicy.ApprovalResponse{}, err
	}
	pending := &ApprovalRequest{
		ID:           req.ID,
		SessionID:    req.SessionID,
		ToolCallID:   req.ToolCallID,
		ToolName:     req.ToolName,
		ArgsJSON:     req.ArgsJSON,
		Reason:       req.Reason,
		RiskLevel:    req.RiskLevel,
		ExpiresAt:    req.ExpiresAt,
		ExternalDirs: append([]string(nil), req.ExternalDirs...),
	}
	if err := a.updateState(ctx, func(state *RuntimeState) error {
		state.PendingTool = pendingTool
		state.PendingApproval = pending
		state.Status = SessionWaitingApproval
		state.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		return runtimepolicy.ApprovalResponse{}, err
	}
	waiter := a.registerApprovalWaiter(req.ID)
	state := a.StateForInspection()
	a.publish(runtimeevents.Event{
		Type:      EventApprovalRequested,
		SessionID: a.id,
		Payload:   approvalRequestedEventPayload(state, pending, req),
	})
	var expiryTimer *time.Timer
	var expiry <-chan time.Time
	if !pending.ExpiresAt.IsZero() {
		expiryTimer = time.NewTimer(time.Until(pending.ExpiresAt))
		expiry = expiryTimer.C
		defer expiryTimer.Stop()
	}
	select {
	case resp := <-waiter:
		return resp, nil
	case <-expiry:
		a.unregisterApprovalWaiter(req.ID)
		expiryErr := approvalExpiredError(pending)
		_ = a.updateStateConvergent(context.Background(), func(state *RuntimeState) error {
			if state.PendingApproval != nil && state.PendingApproval.ID == req.ID {
				state.PendingApproval = nil
				state.PendingTool = nil
				state.Status = approvalResumeStatus(state)
				state.UpdatedAt = time.Now().UTC()
			}
			return nil
		})
		payload := approvalResolvedEventPayload(state, req.ID, false)
		payload["resolution"] = "expired"
		payload["error_code"] = string(runtimeerrors.ErrApprovalExpired)
		a.publish(runtimeevents.Event{Type: EventApprovalResolved, SessionID: a.id, Payload: payload})
		// The waiter was retired by the expiry timer, not by a user decision.
		// Record it so a later approve/deny for this request is reported as
		// expired/not-applied instead of the zero-value "allowed" outcome.
		a.recordApprovalOutcome(req.ID, ApprovalResolutionExpired, false)
		return runtimepolicy.ApprovalResponse{}, expiryErr
	case <-ctx.Done():
		if detach, ok := ctx.Value(approvalDetachContextKey{}).(*approvalDetachState); ok && detach != nil {
			detach.detached.Store(true)
		}
		a.unregisterApprovalWaiter(req.ID)
		_ = a.updateStateConvergent(context.Background(), func(state *RuntimeState) error {
			if state.PendingApproval != nil && state.PendingApproval.ID == req.ID {
				state.Status = SessionWaitingApproval
				state.UpdatedAt = time.Now().UTC()
			}
			return nil
		})
		return runtimepolicy.ApprovalResponse{}, ctx.Err()
	}
}

func approvalRequestedEventPayload(state *RuntimeState, pending *ApprovalRequest, req runtimepolicy.ApprovalRequest) map[string]interface{} {
	payload := map[string]interface{}{
		"request_id": req.ID,
		"tool_name":  req.ToolName,
		"reason":     req.Reason,
		"risk_level": req.RiskLevel,
	}
	// §4.8：审批 UI 可据此展示「记住」将覆盖的模式（危险/一次性审批为空）。
	if pattern := strings.TrimSpace(req.RememberPattern); pattern != "" {
		payload["remember_pattern"] = pattern
	}
	if pending != nil && strings.TrimSpace(pending.ToolCallID) != "" {
		payload["tool_call_id"] = strings.TrimSpace(pending.ToolCallID)
	}
	if pending != nil && !pending.ExpiresAt.IsZero() {
		payload["expires_at"] = pending.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	appendApprovalRunMetaPayload(payload, state)
	return payload
}

func approvalRequestExpired(req *ApprovalRequest, now time.Time) bool {
	return req != nil && !req.ExpiresAt.IsZero() && !now.Before(req.ExpiresAt)
}

func approvalResumeStatus(state *RuntimeState) SessionStatus {
	if state != nil && strings.TrimSpace(state.CurrentTurnID) != "" {
		return SessionRunning
	}
	return SessionIdle
}

func approvalExpiredError(req *ApprovalRequest) *runtimeerrors.RuntimeError {
	metadata := map[string]interface{}{}
	if req != nil {
		metadata["approval_id"] = strings.TrimSpace(req.ID)
		metadata["tool_call_id"] = strings.TrimSpace(req.ToolCallID)
		metadata["tool_name"] = strings.TrimSpace(req.ToolName)
		if !req.ExpiresAt.IsZero() {
			metadata["expired_at"] = req.ExpiresAt.UTC().Format(time.RFC3339Nano)
		}
	}
	return runtimeerrors.WrapWithContext(runtimeerrors.ErrApprovalExpired, "tool approval request expired", nil, metadata)
}

func approvalErrorMetadata(err *runtimeerrors.RuntimeError) map[string]interface{} {
	if err == nil {
		return nil
	}
	metadata := err.GetContext()
	metadata["error_code"] = string(err.Code)
	metadata["error_message"] = err.Message
	return metadata
}

func approvalResolvedEventPayload(state *RuntimeState, requestID string, allowed bool) map[string]interface{} {
	payload := map[string]interface{}{
		"request_id": strings.TrimSpace(requestID),
		"allowed":    allowed,
	}
	if state != nil && state.PendingApproval != nil {
		if toolName := strings.TrimSpace(state.PendingApproval.ToolName); toolName != "" {
			payload["tool_name"] = toolName
		}
		if toolCallID := strings.TrimSpace(state.PendingApproval.ToolCallID); toolCallID != "" {
			payload["tool_call_id"] = toolCallID
		}
	}
	appendApprovalRunMetaPayload(payload, state)
	return payload
}

// terminalApprovalResolvedEventPayload describes an approval that was retired
// with its run instead of being decided: the run already ended under its
// execution deadline / an external cancel, so no resume happened (P0-4).
func terminalApprovalResolvedEventPayload(state *RuntimeState, cancelSource string) map[string]interface{} {
	if state == nil || state.PendingApproval == nil {
		return nil
	}
	requestID := strings.TrimSpace(state.PendingApproval.ID)
	if requestID == "" {
		return nil
	}
	payload := approvalResolvedEventPayload(state, requestID, false)
	payload["resolution"] = ApprovalResolutionRunTerminated
	payload["resumed"] = false
	if reason := strings.TrimSpace(cancelSource); reason != "" {
		payload["run_terminal_reason"] = reason
	}
	return payload
}

func appendApprovalRunMetaPayload(payload map[string]interface{}, state *RuntimeState) {
	if payload == nil {
		return
	}
	if state == nil {
		return
	}
	if turnID := strings.TrimSpace(state.CurrentTurnID); turnID != "" {
		payload["turn_id"] = turnID
	}
	if state.CurrentRunMeta == nil {
		return
	}
	if permissionMode := strings.TrimSpace(state.CurrentRunMeta.PermissionMode); permissionMode != "" {
		payload["permission_mode"] = permissionMode
	}
	if state.CurrentRunMeta.Team == nil {
		return
	}
	teamMeta := state.CurrentRunMeta.Team
	if teamID := strings.TrimSpace(teamMeta.TeamID); teamID != "" {
		payload["team_id"] = teamID
	}
	if agentID := strings.TrimSpace(teamMeta.AgentID); agentID != "" {
		payload["agent_id"] = agentID
		payload["teammate_id"] = agentID
	}
	if taskID := strings.TrimSpace(teamMeta.CurrentTaskID); taskID != "" {
		payload["task_id"] = taskID
	}
	if difficulty := strings.TrimSpace(teamMeta.Difficulty); difficulty != "" {
		payload["difficulty"] = difficulty
	}
	if source := strings.TrimSpace(teamMeta.DifficultySource); source != "" {
		payload["difficulty_source"] = source
	}
	if rationale := strings.TrimSpace(teamMeta.DifficultyRationale); rationale != "" {
		payload["difficulty_rationale"] = rationale
	}
	if provider := strings.TrimSpace(teamMeta.RouteProvider); provider != "" {
		payload["route_provider"] = provider
	}
	if model := strings.TrimSpace(teamMeta.RouteModel); model != "" {
		payload["route_model"] = model
	}
	if effort := strings.TrimSpace(teamMeta.RouteReasoningEffort); effort != "" {
		payload["route_reasoning_effort"] = effort
	}
	if source := strings.TrimSpace(teamMeta.RouteSource); source != "" {
		payload["route_source"] = source
	}
	if len(teamMeta.RouteWarnings) > 0 {
		payload["route_warnings"] = append([]string(nil), teamMeta.RouteWarnings...)
	}
	if teamMeta.RouteFallbackUsed {
		payload["fallback_used"] = true
	}
	if fallbackReason := strings.TrimSpace(teamMeta.RouteFallbackReason); fallbackReason != "" {
		payload["fallback_reason"] = fallbackReason
	}
}

// AskUserQuestion implements toolbroker.UserInputHandler.
func (a *SessionActor) AskUserQuestion(ctx context.Context, req toolbroker.UserQuestionRequest) (string, error) {
	if a == nil {
		return "", fmt.Errorf("session actor is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(req.ID) == "" {
		req.ID = "question_" + uuid.NewString()
	}
	if strings.TrimSpace(req.SessionID) == "" {
		req.SessionID = a.id
	}
	pendingTool, err := newPendingToolInvocation(ctx, req.ToolCallID, toolbroker.ToolAskUserQuestion, askUserQuestionArgsJSON(req))
	if err != nil {
		return "", err
	}
	if err := a.recordPendingToolCall(ctx, pendingTool); err != nil {
		return "", err
	}
	pending := &UserQuestionRequest{
		ID:          req.ID,
		SessionID:   req.SessionID,
		Prompt:      req.Prompt,
		Suggestions: append([]string(nil), req.Suggestions...),
		Required:    req.Required,
		CreatedAt:   time.Now().UTC(),
		ExpiresAt:   req.ExpiresAt,
	}
	if err := a.updateState(ctx, func(state *RuntimeState) error {
		state.PendingTool = pendingTool
		state.PendingQuestion = pending
		state.Status = SessionWaitingInput
		state.UpdatedAt = time.Now().UTC()
		return nil
	}); err != nil {
		return "", err
	}
	waiter := a.registerQuestionWaiter(req.ID)
	turnID := agent.TurnIDFromContext(ctx)
	if turnID == "" {
		if state := a.StateForInspection(); state != nil {
			turnID = strings.TrimSpace(state.CurrentTurnID)
		}
	}
	payload := map[string]interface{}{
		"question_id": req.ID,
		"prompt":      req.Prompt,
		"required":    req.Required,
		"suggestions": req.Suggestions,
	}
	if turnID != "" {
		payload["turn_id"] = turnID
	}
	a.publish(runtimeevents.Event{
		Type:      EventQuestionAsked,
		SessionID: a.id,
		Payload:   payload,
	})
	select {
	case reply := <-waiter:
		return reply.Answer, reply.Err
	case <-ctx.Done():
		a.unregisterQuestionWaiter(req.ID)
		if run, ok := sessionRunControlFromContext(ctx); ok && run.sessionID == a.id {
			// The run still owns turn/episode identity and pending-state cleanup.
			// Erasing it here would suppress its final mailbox report.
			return "", ctx.Err()
		}
		_ = a.updateStateConvergent(context.Background(), func(state *RuntimeState) error {
			if state.PendingQuestion != nil && state.PendingQuestion.ID == req.ID {
				state.PendingQuestion = nil
				state.PendingTool = nil
				state.Status = SessionIdle
				state.CurrentTurnID = ""
				state.CurrentRunMeta = nil
				resetFrozenTurnTools(state)
				state.UpdatedAt = time.Now().UTC()
			}
			return nil
		})
		return "", ctx.Err()
	}
}

// noteProgress 上报一次 actor 级进度 tick（P0-1，§5.4 状态迁移：审批/输入
// 等待进入与解除、中断）。nil-safe：未接线时完全 no-op；契约同
// SessionActorConfig.OnProgress——必须快速返回、不得影响 run 结果。
func (a *SessionActor) noteProgress(kind string) {
	if a == nil || a.onProgress == nil {
		return
	}
	a.onProgress(kind)
}

func (a *SessionActor) registerApprovalWaiter(requestID string) chan runtimepolicy.ApprovalResponse {
	a.waiterMu.Lock()
	ch := make(chan runtimepolicy.ApprovalResponse, 1)
	a.approvalWaiters[requestID] = ch
	a.waiterMu.Unlock()
	// 进入审批等待 = 一次状态迁移；run 被阻塞但执行面仍在。
	a.noteProgress("approval_requested")
	return ch
}

func (a *SessionActor) unregisterApprovalWaiter(requestID string) {
	a.waiterMu.Lock()
	defer a.waiterMu.Unlock()
	delete(a.approvalWaiters, requestID)
}

func (a *SessionActor) resolveApproval(requestID string, resp runtimepolicy.ApprovalResponse) bool {
	a.waiterMu.Lock()
	ch := a.approvalWaiters[requestID]
	delete(a.approvalWaiters, requestID)
	a.waiterMu.Unlock()
	if ch == nil {
		return false
	}
	// 解除审批等待 = 状态迁移（决定已送达阻塞中的 run）。
	a.noteProgress("approval_resolved")
	select {
	case ch <- resp:
	default:
	}
	return true
}

// hasApprovalWaiter reports whether this actor still has a run blocked on the
// approval, i.e. the decision can be applied in place instead of resuming.
func (a *SessionActor) hasApprovalWaiter(requestID string) bool {
	if a == nil {
		return false
	}
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return false
	}
	a.waiterMu.Lock()
	defer a.waiterMu.Unlock()
	_, ok := a.approvalWaiters[requestID]
	return ok
}

// recordApprovalOutcome stores how the decision for requestID was applied.
func (a *SessionActor) recordApprovalOutcome(requestID, resolution string, resumed bool) {
	if a == nil {
		return
	}
	a.waiterMu.Lock()
	defer a.waiterMu.Unlock()
	a.lastApprovalOutcome = approvalOutcome{
		requestID:  strings.TrimSpace(requestID),
		resolution: strings.TrimSpace(resolution),
		resumed:    resumed,
	}
}

// ApprovalOutcome reports how the most recent decision for requestID was applied
// (P0-3): resolution is one of the ApprovalResolution* constants and resumed
// reports whether a recovery run was started to apply it. It returns ("", false)
// when another entry resolved the request or the decision predates this actor
// instance, so hosts can fall back to echoing the request.
func (a *SessionActor) ApprovalOutcome(requestID string) (string, bool) {
	if a == nil {
		return "", false
	}
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return "", false
	}
	a.waiterMu.Lock()
	defer a.waiterMu.Unlock()
	if strings.TrimSpace(a.lastApprovalOutcome.requestID) != requestID {
		return "", false
	}
	return a.lastApprovalOutcome.resolution, a.lastApprovalOutcome.resumed
}

// pendingApprovalRunTerminal reports whether the pending approval belongs to a
// run that already ended in a terminal cancellation class (P0-1). The verdict
// comes from the durable reason field — never from "no active run" — and a live
// approval waiter vetoes it: that waiter proves a run is still blocked on this
// decision, so the normal resume path stays intact. The gray-release switch
// (SessionActorConfig.ApprovalTerminalGuard, plan §8) turns the whole guard
// off, restoring the pre-fix resume path.
func (a *SessionActor) pendingApprovalRunTerminal(state *RuntimeState, requestID string) (string, bool) {
	if a == nil || state == nil {
		return "", false
	}
	if !a.terminalGuard {
		// 灰度关闭（§8）：回退到引入守卫前的行为，迟到决议仍走旧恢复路径。
		return "", false
	}
	reason := strings.TrimSpace(state.LastRunTerminalReason)
	if reason == "" {
		return "", false
	}
	if a.hasApprovalWaiter(requestID) {
		return "", false
	}
	return reason, true
}

// questionWaiterReply 承载一次问题解除等待的两种结果：真实回答，或一个必须
// 让挂起的 ask_user_question 以错误结束的失败原因。空答案永远不是回答
// （2026-10-17 真机：无人作答被空串放行），没有回答入口的宿主用 Err 失败
// 关闭，而不是伪造 answer。
type questionWaiterReply struct {
	Answer string
	Err    error
}

func (a *SessionActor) registerQuestionWaiter(questionID string) chan questionWaiterReply {
	a.waiterMu.Lock()
	ch := make(chan questionWaiterReply, 1)
	a.questionWaiters[questionID] = ch
	a.waiterMu.Unlock()
	// 进入输入等待 = 一次状态迁移。
	a.noteProgress("input_requested")
	return ch
}

func (a *SessionActor) unregisterQuestionWaiter(questionID string) {
	a.waiterMu.Lock()
	defer a.waiterMu.Unlock()
	delete(a.questionWaiters, questionID)
}

func (a *SessionActor) resolveQuestion(questionID, answer string) bool {
	a.waiterMu.Lock()
	ch := a.questionWaiters[questionID]
	delete(a.questionWaiters, questionID)
	a.waiterMu.Unlock()
	if ch == nil {
		return false
	}
	// 解除输入等待 = 状态迁移（回答已送达阻塞中的 run）。
	a.noteProgress("input_resolved")
	select {
	case ch <- questionWaiterReply{Answer: answer}:
	default:
	}
	return true
}

// failQuestion 让挂起的问题以 cause 失败返回：工具调用以错误结束，而不是
// 把伪造的空答案交给模型。
func (a *SessionActor) failQuestion(questionID string, cause error) bool {
	if cause == nil {
		cause = fmt.Errorf("question %s ended without an answer", questionID)
	}
	a.waiterMu.Lock()
	ch := a.questionWaiters[questionID]
	delete(a.questionWaiters, questionID)
	a.waiterMu.Unlock()
	if ch == nil {
		return false
	}
	// 解除输入等待 = 状态迁移（失败关闭也已送达阻塞中的 run）。
	a.noteProgress("input_resolved")
	select {
	case ch <- questionWaiterReply{Err: cause}:
	default:
	}
	return true
}

func newPendingToolInvocation(ctx context.Context, toolCallID, toolName string, argsJSON json.RawMessage) (*PendingToolInvocation, error) {
	toolName = strings.TrimSpace(toolName)
	if toolName == "" {
		return nil, fmt.Errorf("tool name is required")
	}
	toolCallID = strings.TrimSpace(toolCallID)
	if toolCallID == "" {
		toolCallID = pendingToolCallIDFromContext(ctx, toolName, argsJSON)
	}
	pending := &PendingToolInvocation{
		ToolWhitelist: agent.ToolWhitelistFromContext(ctx),
		LocalMutation: toolmutation.BoundLocal(ctx, toolName),
		ToolCallID:    toolCallID,
		ToolName:      toolName,
		CreatedAt:     time.Now().UTC(),
	}
	if len(argsJSON) > 0 {
		pending.ArgsJSON = append(json.RawMessage(nil), argsJSON...)
	}
	pending.BatchToolCalls = pendingToolCallsFromContext(ctx, pending.ToolCallID, pending.ToolName, pending.ArgsJSON)
	for _, call := range pending.BatchToolCalls {
		if call.ToolCallID == pending.ToolCallID {
			pending.ToolType = call.ToolType
			pending.RawInput = call.RawInput
			break
		}
	}
	return pending, nil
}

func pendingToolCallIDFromContext(ctx context.Context, toolName string, argsJSON json.RawMessage) string {
	batchCtx, ok := agent.ToolBatchContextFromContext(ctx)
	if !ok || len(batchCtx.ToolCalls) == 0 {
		return runtimetypes.DeterministicToolCallIDFromJSON("toolcall_pending_", 0, toolName, argsJSON)
	}

	if current := strings.TrimSpace(batchCtx.CurrentToolCallID); current != "" {
		return current
	}

	batch := normalizedPendingToolCalls(batchCtx.ToolCalls)
	currentIndex := len(batchCtx.CompletedToolMessages)
	if currentIndex >= 0 && currentIndex < len(batch) && strings.TrimSpace(batch[currentIndex].ToolCallID) != "" {
		return batch[currentIndex].ToolCallID
	}

	canonicalArgs := canonicalPendingToolArgsJSON(argsJSON)
	normalizedToolName := strings.TrimSpace(toolName)
	for _, call := range batch {
		if strings.TrimSpace(call.ToolName) != normalizedToolName {
			continue
		}
		if canonicalPendingToolArgsJSON(call.ArgsJSON) == canonicalArgs {
			return call.ToolCallID
		}
	}

	return runtimetypes.DeterministicToolCallIDFromJSON("toolcall_", 0, toolName, argsJSON)
}

func pendingToolCallsFromContext(ctx context.Context, toolCallID, toolName string, argsJSON json.RawMessage) []PendingToolCall {
	batchCtx, ok := agent.ToolBatchContextFromContext(ctx)
	if !ok || len(batchCtx.ToolCalls) == 0 {
		return []PendingToolCall{{
			ToolCallID: strings.TrimSpace(toolCallID),
			ToolName:   strings.TrimSpace(toolName),
			ArgsJSON:   append(json.RawMessage(nil), argsJSON...),
		}}
	}
	calls := normalizedPendingToolCalls(batchCtx.ToolCalls)
	if len(calls) == 0 {
		calls = append(calls, PendingToolCall{
			ToolCallID: strings.TrimSpace(toolCallID),
			ToolName:   strings.TrimSpace(toolName),
			ArgsJSON:   append(json.RawMessage(nil), argsJSON...),
		})
		return calls
	}

	current := PendingToolCall{
		ToolCallID: strings.TrimSpace(toolCallID),
		ToolName:   strings.TrimSpace(toolName),
		ArgsJSON:   append(json.RawMessage(nil), argsJSON...),
	}
	currentIndex := len(batchCtx.CompletedToolMessages)
	if currentIndex >= 0 && currentIndex < len(batchCtx.ToolCalls) {
		current.ToolType = batchCtx.ToolCalls[currentIndex].Type
		current.RawInput = batchCtx.ToolCalls[currentIndex].RawInput
	}
	if current.ToolCallID == "" {
		return calls
	}
	for _, call := range calls {
		if call.ToolCallID == current.ToolCallID {
			return calls
		}
	}

	if currentIndex >= 0 && currentIndex < len(calls) {
		calls[currentIndex] = current
		return calls
	}
	return append(calls, current)
}

func normalizedPendingToolCalls(toolCalls []runtimetypes.ToolCall) []PendingToolCall {
	if len(toolCalls) == 0 {
		return nil
	}

	calls := make([]PendingToolCall, 0, len(toolCalls))
	for index, call := range toolCalls {
		payload, err := json.Marshal(call.Args)
		if err != nil || string(payload) == "null" {
			payload = nil
		}
		callID := strings.TrimSpace(call.ID)
		if callID == "" {
			callID = runtimetypes.DeterministicToolCallIDFromJSON("toolcall_", index, call.Name, payload)
		}
		calls = append(calls, PendingToolCall{
			ToolCallID: callID,
			ToolType:   call.Type,
			ToolName:   strings.TrimSpace(call.Name),
			ArgsJSON:   append(json.RawMessage(nil), payload...),
			RawInput:   call.RawInput,
		})
	}
	return calls
}

func canonicalPendingToolArgsJSON(argsJSON json.RawMessage) string {
	trimmed := strings.TrimSpace(string(argsJSON))
	if trimmed == "" || strings.EqualFold(trimmed, "null") {
		return "{}"
	}
	var decoded interface{}
	if err := json.Unmarshal(argsJSON, &decoded); err != nil {
		return trimmed
	}
	canonical, err := json.Marshal(decoded)
	if err != nil || len(canonical) == 0 || string(canonical) == "null" {
		return "{}"
	}
	return string(canonical)
}

func ensurePendingToolBatchInSession(session *Session, pending *PendingToolInvocation, completed []runtimetypes.Message) {
	if session == nil || pending == nil {
		return
	}
	batch := pendingRuntimeToolCalls(session, pending)
	if len(batch) == 0 {
		return
	}
	index := assistantMessageIndexForToolCall(session, pending.ToolCallID)
	if index >= 0 {
		session.History[index].ToolCalls = batch
	} else {
		assistant := runtimetypes.NewAssistantMessage("")
		assistant.ToolCalls = batch
		session.AddMessage(*assistant)
	}
	for _, message := range completed {
		if message.Role != "tool" || strings.TrimSpace(message.ToolCallID) == "" || sessionHasToolResult(session, message.ToolCallID) {
			continue
		}
		session.AddMessage(*message.Clone())
	}
}

func pendingRuntimeToolCalls(session *Session, pending *PendingToolInvocation) []runtimetypes.ToolCall {
	if pending == nil {
		return nil
	}
	if len(pending.BatchToolCalls) == 0 {
		if batch := sessionToolCallsForPending(session, pending.ToolCallID); len(batch) > 0 {
			return batch
		}
		return []runtimetypes.ToolCall{{
			ID:       pending.ToolCallID,
			Type:     pending.ToolType,
			Name:     pending.ToolName,
			Args:     decodePendingToolArgs(pending.ArgsJSON),
			RawInput: pending.RawInput,
		}}
	}
	calls := make([]runtimetypes.ToolCall, 0, len(pending.BatchToolCalls))
	for _, call := range pending.BatchToolCalls {
		callID := strings.TrimSpace(call.ToolCallID)
		if callID == "" {
			continue
		}
		calls = append(calls, runtimetypes.ToolCall{
			ID:       callID,
			Type:     call.ToolType,
			Name:     strings.TrimSpace(call.ToolName),
			Args:     decodePendingToolArgs(call.ArgsJSON),
			RawInput: call.RawInput,
		})
	}
	return calls
}

func sessionToolCallsForPending(session *Session, toolCallID string) []runtimetypes.ToolCall {
	if session == nil || strings.TrimSpace(toolCallID) == "" {
		return nil
	}
	index := assistantMessageIndexForToolCall(session, toolCallID)
	if index < 0 || index >= len(session.History) {
		return nil
	}
	message := session.History[index]
	if len(message.ToolCalls) == 0 {
		return nil
	}
	calls := make([]runtimetypes.ToolCall, len(message.ToolCalls))
	for i := range message.ToolCalls {
		calls[i] = runtimetypes.ToolCall{
			ID:       message.ToolCalls[i].ID,
			Type:     message.ToolCalls[i].Type,
			Name:     message.ToolCalls[i].Name,
			RawInput: message.ToolCalls[i].RawInput,
		}
		if len(message.ToolCalls[i].Args) > 0 {
			calls[i].Args = make(map[string]interface{}, len(message.ToolCalls[i].Args))
			for key, value := range message.ToolCalls[i].Args {
				calls[i].Args[key] = value
			}
		}
	}
	return calls
}

func assistantMessageIndexForToolCall(session *Session, toolCallID string) int {
	if session == nil || strings.TrimSpace(toolCallID) == "" {
		return -1
	}
	for index := len(session.History) - 1; index >= 0; index-- {
		message := session.History[index]
		if message.Role != "assistant" || len(message.ToolCalls) == 0 {
			continue
		}
		if toolCall, ok := message.GetToolCall(toolCallID); ok && toolCall != nil {
			return index
		}
	}
	return -1
}

func askUserQuestionArgsJSON(req toolbroker.UserQuestionRequest) json.RawMessage {
	payload, err := json.Marshal(toolbroker.AskUserQuestionArgs{
		Prompt:      req.Prompt,
		Suggestions: append([]string(nil), req.Suggestions...),
		Required:    req.Required,
	})
	if err != nil {
		return nil
	}
	return payload
}

func decodePendingToolArgs(argsJSON json.RawMessage) map[string]interface{} {
	if len(argsJSON) == 0 {
		return map[string]interface{}{}
	}
	decoded := map[string]interface{}{}
	if err := json.Unmarshal(argsJSON, &decoded); err != nil {
		return map[string]interface{}{}
	}
	return decoded
}

func applyPendingToolPatchedArgs(pending *PendingToolInvocation, argsJSON json.RawMessage) {
	if pending == nil || len(argsJSON) == 0 {
		return
	}
	pending.ArgsJSON = append(json.RawMessage(nil), argsJSON...)
	if strings.EqualFold(strings.TrimSpace(pending.ToolType), "custom_tool_call") {
		pending.RawInput = pendingFreeformInput(argsJSON, pending.RawInput)
	}
	for index := range pending.BatchToolCalls {
		call := &pending.BatchToolCalls[index]
		if strings.TrimSpace(call.ToolCallID) != strings.TrimSpace(pending.ToolCallID) {
			continue
		}
		call.ArgsJSON = append(json.RawMessage(nil), argsJSON...)
		call.ToolType = pending.ToolType
		call.RawInput = pending.RawInput
		break
	}
}

func pendingFreeformInput(argsJSON json.RawMessage, fallback string) string {
	args := decodePendingToolArgs(argsJSON)
	if raw, ok := args["_raw"].(string); ok {
		return raw
	}
	value := ""
	for key, raw := range args {
		if strings.HasPrefix(strings.TrimSpace(key), "_") {
			continue
		}
		text, ok := raw.(string)
		if !ok || value != "" {
			return fallback
		}
		value = text
	}
	if value == "" {
		return fallback
	}
	return value
}

func encodePendingToolResultMessage(message *runtimetypes.Message) (json.RawMessage, error) {
	if message == nil {
		return nil, fmt.Errorf("message is nil")
	}
	payload, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	return payload, nil
}

func decodePendingToolResultMessage(payload json.RawMessage) (*runtimetypes.Message, bool) {
	if len(payload) == 0 {
		return nil, false
	}
	var message runtimetypes.Message
	if err := json.Unmarshal(payload, &message); err != nil {
		return nil, false
	}
	return &message, true
}

// extractToolOutput decodes the persisted tool result message and returns its
// content text, bounded to a summary length so the trajectory event store is
// not bloated by large tool outputs. Returns "" when there is no decodable
// content.
func extractToolOutput(messageJSON json.RawMessage) string {
	if len(messageJSON) == 0 {
		return ""
	}
	message, ok := decodePendingToolResultMessage(messageJSON)
	if !ok || message == nil {
		return ""
	}
	const maxOutput = 4096
	if len(message.Content) > maxOutput {
		return message.Content[:maxOutput]
	}
	return message.Content
}

func (a *SessionActor) toolReceiptStore() ToolReceiptStore {
	if a == nil || a.stateStore == nil {
		return nil
	}
	store, _ := a.stateStore.(ToolReceiptStore)
	return store
}

func (a *SessionActor) saveStoredToolReceipt(ctx context.Context, receipt ToolExecutionReceipt) error {
	store := a.toolReceiptStore()
	if store == nil {
		return nil
	}
	return store.SaveToolReceipt(ctx, receipt)
}

func (a *SessionActor) loadStoredToolReceipt(ctx context.Context, sessionID, toolCallID string) (*ToolExecutionReceipt, *runtimetypes.Message, bool, error) {
	store := a.toolReceiptStore()
	if store == nil {
		return nil, nil, false, nil
	}
	receipt, err := store.GetToolReceipt(ctx, sessionID, toolCallID)
	if err != nil || receipt == nil {
		return nil, nil, false, err
	}
	message, ok := decodePendingToolResultMessage(receipt.MessageJSON)
	if !ok {
		return nil, nil, false, fmt.Errorf("failed to decode stored tool receipt for %s", toolCallID)
	}
	return receipt, message, true, nil
}

func (a *SessionActor) deleteStoredToolReceipt(ctx context.Context, sessionID, toolCallID string) {
	store := a.toolReceiptStore()
	if store == nil {
		return
	}
	_ = store.DeleteToolReceipt(ctx, sessionID, toolCallID)
}

func newToolExecutionReceipt(sessionID, toolCallID, toolName string, messageJSON json.RawMessage, createdAt time.Time) ToolExecutionReceipt {
	receipt := ToolExecutionReceipt{
		SessionID:  strings.TrimSpace(sessionID),
		ToolCallID: strings.TrimSpace(toolCallID),
		ToolName:   strings.TrimSpace(toolName),
		CreatedAt:  createdAt.UTC(),
	}
	if receipt.CreatedAt.IsZero() {
		receipt.CreatedAt = time.Now().UTC()
	}
	if len(messageJSON) > 0 {
		receipt.MessageJSON = append(json.RawMessage(nil), messageJSON...)
	}
	return receipt
}

func toolExecutionReceiptFromPending(sessionID string, pending *PendingToolInvocation) ToolExecutionReceipt {
	if pending == nil {
		return ToolExecutionReceipt{SessionID: strings.TrimSpace(sessionID)}
	}
	createdAt := pending.ExecutionCompletedAt
	if createdAt.IsZero() {
		createdAt = pending.CreatedAt
	}
	receipt := newToolExecutionReceipt(sessionID, pending.ToolCallID, pending.ToolName, pending.ResultMessageJSON, createdAt)
	if len(pending.ArgsJSON) > 0 {
		receipt.ArgsJSON = append(json.RawMessage(nil), pending.ArgsJSON...)
	}
	return receipt
}

func (a *SessionActor) publishToolReceiptEvent(eventType, turnID, source string, receipt ToolExecutionReceipt) {
	if a == nil {
		return
	}
	turnID = strings.TrimSpace(turnID)
	messageHash := sha256.Sum256(receipt.MessageJSON)
	payload := map[string]interface{}{
		"tool_call_id": receipt.ToolCallID,
		"source":       strings.TrimSpace(source),
		"receipt": map[string]interface{}{
			"session_id":     receipt.SessionID,
			"tool_call_id":   receipt.ToolCallID,
			"message_bytes":  len(receipt.MessageJSON),
			"message_sha256": fmt.Sprintf("%x", messageHash),
			"created_at":     receipt.CreatedAt,
		},
	}
	// Receipt callers supply the owning logical turn, not a provider trace ID.
	// Make that identity explicit so the strict TUI turn fence can admit a
	// current-turn receipt and still reject a retired-turn receipt. Keep the
	// legacy Event.TraceID alias below for older observers; new consumers must
	// read payload.turn_id and must not infer ownership from TraceID.
	if turnID != "" {
		payload["turn_id"] = turnID
		payload["receipt"].(map[string]interface{})["turn_id"] = turnID
	}
	if strings.TrimSpace(receipt.ToolName) != "" {
		payload["tool_name"] = receipt.ToolName
		payload["receipt"].(map[string]interface{})["tool_name"] = receipt.ToolName
	}
	// 方案 §0.3：失败工具的回执必须携带 ok=false 与失败分类，否则审计侧
	// 只能靠解析 message_json 才能区分成功/失败。
	if receipt.OK != nil {
		payload["ok"] = *receipt.OK
		payload["receipt"].(map[string]interface{})["ok"] = *receipt.OK
	}
	if strings.TrimSpace(receipt.FailureCategory) != "" {
		payload["failure_category"] = strings.TrimSpace(receipt.FailureCategory)
		payload["receipt"].(map[string]interface{})["failure_category"] = strings.TrimSpace(receipt.FailureCategory)
	}
	// Enrich the payload with call arguments and a bounded result output so the
	// trajectory can reconstruct full tool info after recovery (P0). Args are
	// the raw JSON-encoded parameter object; output is the decoded result text
	// truncated to a summary length.
	if len(receipt.ArgsJSON) > 0 {
		payload["args"] = string(receipt.ArgsJSON)
	}
	if output := extractToolOutput(receipt.MessageJSON); output != "" {
		if eventType == EventToolReceiptRecorded && len(output) > maxInlineToolReceiptOutputBytes {
			// The receipt row is the authoritative copy. Keep only a bounded
			// preview in the event and let ListEvents/ListEventsBefore hydrate
			// the full output from session_tool_receipts.
			payload["output_ref"] = toolReceiptOutputRef
			payload["output_bytes"] = len(output)
			payload["output_preview"] = truncateUTF8Middle(output, maxInlineToolReceiptOutputBytes)
		} else {
			payload["output"] = output
		}
	}
	a.publish(runtimeevents.Event{
		Type:      eventType,
		SessionID: a.id,
		TraceID:   turnID,
		ToolName:  receipt.ToolName,
		Payload:   payload,
	})
}

func sessionHasToolCall(session *Session, toolCallID string) bool {
	if session == nil || strings.TrimSpace(toolCallID) == "" {
		return false
	}
	for _, message := range session.History {
		if toolCall, ok := message.GetToolCall(toolCallID); ok && toolCall != nil {
			return true
		}
	}
	return false
}

func sessionHasToolResult(session *Session, toolCallID string) bool {
	if session == nil || strings.TrimSpace(toolCallID) == "" {
		return false
	}
	for _, message := range session.History {
		if message.Role == "tool" && strings.TrimSpace(message.ToolCallID) == strings.TrimSpace(toolCallID) {
			return true
		}
	}
	return false
}

func (a *SessionActor) configureRuntime() {
	if a == nil || a.agent == nil {
		return
	}

	engine := a.agent.GetPermissionEngine()
	if engine == nil {
		engine = agent.NewPermissionEngine()
		engine.AskHandler = a
		if hookMgr := a.agent.GetHookManager(); hookMgr != nil {
			engine.Hooks = hookMgr
		}
		a.agent.SetPermissionEngine(engine)
	} else if engine.AskHandler == nil {
		engine.AskHandler = a
	}
	runtimepolicy.EnsurePlanWriteAllowPaths(engine)
	a.applyPlanModeToEngine(engine)
	// §4.8：审批记忆——session 作用域写内存 store，project 作用域写工作区
	// 的 durable grants.json；引擎 grants 阶段同时查询两者。
	sessionGrants, projectGrants := a.permissionGrantStores()
	attachPermissionGrantStores(engine, sessionGrants, projectGrants)

	broker := a.agent.GetToolBroker()
	if broker == nil {
		a.agent.SetToolBroker(&toolbroker.Broker{UserInput: a, PlanMode: a, PlanReview: a})
	} else {
		if broker.UserInput == nil {
			broker.UserInput = a
		}
		if broker.PlanMode == nil {
			broker.PlanMode = a
		}
		if broker.PlanReview == nil {
			broker.PlanReview = a
		}
	}
}

// applyPlanModeToEngine loads durable plan_mode context and forces plan write
// allow paths when the session is actively in plan mode.
func (a *SessionActor) applyPlanModeToEngine(engine *runtimepolicy.Engine) {
	if a == nil || engine == nil {
		return
	}
	var state planmode.State
	if a.sessionStore != nil {
		if session, err := a.sessionStore.Load(context.Background(), a.id); err == nil && session != nil {
			state = planmode.Load(session)
		}
	}
	a.applyPlanModeStateToEngine(engine, state)
}

// applyPlanModeStateToEngine applies an already-loaded plan state to the engine.
func (a *SessionActor) applyPlanModeStateToEngine(engine *runtimepolicy.Engine, state planmode.State) {
	if engine == nil {
		return
	}
	// Keep the tool-execution policy's plan exemption in lockstep with durable
	// plan state: a narrow --allow-tool list must still be able to write the
	// plan file while plan mode is active (report §4.7), and must stop being
	// exempt the moment plan mode ends.
	a.syncPlanWriteExemption(state)
	if !planmode.IsActive(state) {
		if engine.Mode == runtimepolicy.ModePlan {
			// Bare permission_mode=plan (no durable plan_mode state) still gets default allow paths.
			runtimepolicy.EnsurePlanWriteAllowPaths(engine)
		}
		return
	}
	planmode.ApplyToEngine(engine, state)
}

// syncPlanWriteExemption mirrors the durable plan write allowlist onto the
// agent's tool-execution policy. Nil policies (agent has none, or it is
// unrestricted) are left alone: an absent policy already allows the tools.
func (a *SessionActor) syncPlanWriteExemption(state planmode.State) {
	if a == nil || a.agent == nil {
		return
	}
	policy := a.agent.GetToolExecutionPolicy()
	if policy == nil {
		return
	}
	active := planmode.IsActive(state)
	policy.SetPlanWriteExemption(active, state.WriteAllowPaths, state.WriteAllowPathsResolved)
}

// applyDurablePlanModeToRun re-applies durable plan state after prepareRun and
// pins the run meta of the current turn to plan while that state is active.
//
// The agent loop evaluates tools with EvalRequest.Mode taken from run meta
// (permissionModeFromContext), and policy.Engine.Evaluate lets that per-run mode
// win over engine.Mode. A stale run meta - typically the pre-plan
// bypass_permissions snapshotted by the host before this turn - would otherwise
// silently disable plan-mode write gating for the whole turn even though the
// engine itself is in plan mode. Pinning the in-context run meta keeps the two
// sources of truth aligned.
func (a *SessionActor) applyDurablePlanModeToRun(ctx context.Context, session *Session) {
	if a == nil || session == nil {
		return
	}
	state := planmode.Load(session)
	if engine := a.agent.GetPermissionEngine(); engine != nil {
		a.applyPlanModeStateToEngine(engine, state)
	}
	if planmode.IsActive(state) {
		a.syncLivePermissionMode(ctx, string(runtimepolicy.ModePlan))
	}
}

func (a *SessionActor) notifySessionTitleUpdated() {
	// Publish invalidation rather than a possibly stale title. A manual
	// rename may have committed between the conditional write and here.
	a.publish(runtimeevents.Event{Type: EventSessionTitleUpdated, SessionID: a.id})
}

func (a *SessionActor) publish(event runtimeevents.Event) {
	if a == nil {
		return
	}
	if a.LeaseLost() {
		return
	}
	if event.SessionID == "" {
		event.SessionID = a.id
	}
	a.mu.RLock()
	run := a.activeRun
	eventTurnID, _ := event.Payload["turn_id"].(string)
	dispatchRun := run
	if eventTurnID != "" && (dispatchRun == nil || dispatchRun.turnID != eventTurnID) {
		dispatchRun = a.terminalRun
		if dispatchRun != nil && dispatchRun.turnID != eventTurnID {
			dispatchRun = nil
		}
	}
	if dispatchRun != nil && (dispatchRun.parentTurnID != "" || dispatchRun.dispatchGeneration > 0) {
		if event.Payload == nil {
			event.Payload = map[string]interface{}{}
		}
		if _, exists := event.Payload["origin_turn_id"]; !exists && dispatchRun.parentTurnID != "" {
			event.Payload["origin_turn_id"] = dispatchRun.parentTurnID
		}
		if _, exists := event.Payload["execution_generation"]; !exists && dispatchRun.dispatchGeneration > 0 {
			event.Payload["execution_generation"] = dispatchRun.dispatchGeneration
		}
	}
	a.mu.RUnlock()
	userEcho := event.LocalUserEcho
	event.LocalUserEcho = nil
	a.touchRunActivity(run, event)
	if event.AgentName == "" && a.agent != nil && a.agent.GetConfig() != nil {
		event.AgentName = a.agent.GetConfig().Name
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	if a.eventStore != nil {
		seq, err := a.eventStore.AppendEvent(context.Background(), event)
		if err == nil {
			if event.Payload == nil {
				event.Payload = map[string]interface{}{}
			}
			event.Payload["seq"] = seq
		}
	}
	if a.eventBus != nil {
		event.LocalUserEcho = userEcho
		a.eventBus.Publish(event)
	}
}

func resultTraceID(result *agent.Result, fallback string) string {
	if result != nil && strings.TrimSpace(result.TraceID) != "" {
		return result.TraceID
	}
	return fallback
}

func resultSteps(result *agent.Result) int {
	if result == nil {
		return 0
	}
	return result.Steps
}

func durationMillis(result *agent.Result) int64 {
	if result == nil {
		return 0
	}
	return result.Duration.GetDuration().Milliseconds()
}

const runSourcePayloadKey = "run_source"

func runMetaSource(runMeta *team.RunMeta) string {
	if runMeta == nil {
		return ""
	}
	return strings.TrimSpace(runMeta.Source)
}

func appendRunSourcePayload(payload map[string]interface{}, runMeta *team.RunMeta) {
	if payload == nil {
		return
	}
	if source := runMetaSource(runMeta); source != "" {
		payload[runSourcePayloadKey] = source
	}
}

func appendSessionActorUsagePayload(payload map[string]interface{}, usage *runtimetypes.TokenUsage) {
	if payload == nil || usage == nil || usage.IsZero() {
		return
	}
	if usage.PromptTokens > 0 {
		payload["usage_prompt_tokens"] = usage.PromptTokens
	}
	if usage.CompletionTokens > 0 {
		payload["usage_completion_tokens"] = usage.CompletionTokens
	}
	if usage.TotalTokens > 0 {
		payload["usage_total_tokens"] = usage.TotalTokens
	}
	if usage.CachedTokens > 0 {
		payload["usage_cached_tokens"] = usage.CachedTokens
	}
	cacheReadTokens := usage.CacheReadTokens
	if cacheReadTokens == 0 {
		cacheReadTokens = usage.CachedTokens
	}
	if cacheReadTokens > 0 {
		payload["usage_cache_read_tokens"] = cacheReadTokens
	}
	if usage.CacheCreationTokens > 0 {
		payload["usage_cache_creation_tokens"] = usage.CacheCreationTokens
	}
	if usage.UncachedInputTokens > 0 {
		payload["usage_uncached_input_tokens"] = usage.UncachedInputTokens
	}
	if usage.InputTotalTokens > 0 {
		payload["usage_input_total_tokens"] = usage.InputTotalTokens
	}
	payload["usage_cache_read_reported"] = usage.CacheReadReported || usage.CachedTokens > 0
	if usage.ReasoningTokens > 0 {
		payload["usage_reasoning_tokens"] = usage.ReasoningTokens
	}
	if source := strings.TrimSpace(usage.UsageSource); source != "" {
		payload["usage_source"] = source
	}
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func firstNonEmptyError(err error, result *agent.Result) string {
	if value := errorString(err); strings.TrimSpace(value) != "" {
		return value
	}
	if result == nil {
		return ""
	}
	return strings.TrimSpace(result.Error)
}

func appendSessionActorToolErrorPayload(payload map[string]interface{}, result *agent.Result) {
	if payload == nil || result == nil {
		return
	}
	if result.ToolErrorCount > 0 {
		payload["tool_error_count"] = result.ToolErrorCount
	}
	if result.RecoveredToolErrorCount > 0 {
		payload["recovered_tool_error_count"] = result.RecoveredToolErrorCount
	}
	if result.UnrecoveredToolErrorCount > 0 {
		payload["unrecovered_tool_error_count"] = result.UnrecoveredToolErrorCount
	}
}

func appendStructuredRunErrorPayload(payload map[string]interface{}, err error) {
	if len(payload) == 0 || err == nil {
		return
	}
	preflightErr, ok := agent.AsPromptPreflightError(err)
	if !ok || preflightErr == nil {
		return
	}
	payload["error_type"] = "prompt_preflight"
	for key, value := range preflightErr.Metadata() {
		payload[key] = value
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			return value
		}
	}
	return ""
}

func chatActorConfigValue(cfg *agent.Config, field string) string {
	if cfg == nil {
		return ""
	}
	switch field {
	case "provider":
		return strings.TrimSpace(cfg.Provider)
	case "model":
		return strings.TrimSpace(cfg.Model)
	default:
		return ""
	}
}

func sessionContainsTurn(session *Session, turnID string) bool {
	if session == nil || strings.TrimSpace(turnID) == "" {
		return false
	}
	for _, message := range session.History {
		if strings.TrimSpace(runtimetypes.TurnID(message)) == strings.TrimSpace(turnID) {
			return true
		}
	}
	return false
}

func terminalTurnOutcome(interrupted bool, status SessionStatus, execErr error, result *agent.Result) string {
	switch {
	case interrupted || status == SessionStopped:
		return "interrupted"
	case execErr != nil || result == nil || !result.Success:
		return "error"
	case strings.TrimSpace(result.Output) == "":
		return "empty"
	default:
		return "success"
	}
}
