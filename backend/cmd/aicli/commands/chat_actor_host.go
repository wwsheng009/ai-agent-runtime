package commands

import (
	"context"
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

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	runtimebootstrap "github.com/wwsheng009/ai-agent-runtime/internal/bootstrap"
	cacheanalytics "github.com/wwsheng009/ai-agent-runtime/internal/cacheanalytics"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimehooks "github.com/wwsheng009/ai-agent-runtime/internal/hooks"
	"github.com/wwsheng009/ai-agent-runtime/internal/isolation/worktree"
	"github.com/wwsheng009/ai-agent-runtime/internal/knowledge"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryassembly"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/planmode"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	runtimeprofileinput "github.com/wwsheng009/ai-agent-runtime/internal/profileinput"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	runtimeobserve "github.com/wwsheng009/ai-agent-runtime/internal/runtimeobserve"
	runtimeserver "github.com/wwsheng009/ai-agent-runtime/internal/runtimeserver"
	"github.com/wwsheng009/ai-agent-runtime/internal/schedule"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionruntime"
	runtimeskill "github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentquota"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	toolbrokersessionctx "github.com/wwsheng009/ai-agent-runtime/internal/toolbroker/sessionctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
	runtimetools "github.com/wwsheng009/ai-agent-runtime/internal/tools"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolsurface"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
	"github.com/wwsheng009/ai-agent-runtime/internal/usageanalytics"
	"github.com/wwsheng009/ai-agent-runtime/internal/usageledger"
)

const (
	localChatSessionActorLeaseOwnerKind   = "aicli-actor"
	localSubagentBatchRestartGrace        = 5 * time.Minute
	localSubagentBatchRecoveryPassTimeout = 15 * time.Second
	// runStallTimeoutEnv 显式启用 run 无进展 watchdog（默认关闭）。
	runStallTimeoutEnv = "AICLI_RUN_STALL_TIMEOUT"
	// defaultLocalChatRunStallTimeout 是 run 无进展 watchdog 的默认阈值：
	// 0 = 关闭（默认）。看门狗触发会以 context.Canceled 中止整个 run/turn，
	// 在用户侧表现为"操作错误: context canceled"，属于意外结束会话；自动化
	// 长任务应当自然执行到结束，因此默认不设 run 级超时。
	// 上游挂死由请求级超时负责（provider 的 response_header / stream_read /
	// 单请求 timeout），失败以类型化错误返回并走重试，不会让会话卡在 busy。
	// 需要 run 级兜底时用 AICLI_RUN_STALL_TIMEOUT 显式启用（Go duration，
	// 如 30m；off/0/disable 关闭）。
	defaultLocalChatRunStallTimeout = time.Duration(0)
)

// localChatRunStallTimeoutFromEnv 解析 run 无进展 watchdog 的阈值。
//
// 未设置返回默认值 0 = 关闭：run 级看门狗一旦触发就以 context.Canceled
// 结束整个 turn，长任务/自动化不应被它意外打断，所以只有显式配置才启用。
// AICLI_RUN_STALL_TIMEOUT 接受 Go duration（如 30m、1h）以及
// off/0/disable（关闭）；非法值（例如漏写单位的 "30"）按默认（关闭）处理，
// 避免误开看门狗把长任务打断。
func localChatRunStallTimeoutFromEnv() time.Duration {
	raw := strings.TrimSpace(os.Getenv(runStallTimeoutEnv))
	if raw == "" {
		return defaultLocalChatRunStallTimeout
	}
	switch strings.ToLower(raw) {
	case "off", "0", "false", "no", "disable", "disabled":
		return 0
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return defaultLocalChatRunStallTimeout
	}
	return value
}

// localChatSessionCheckpointIntervalFromEnv 解析长 turn 中途落库间隔的覆盖值。
//
// 未设置（或非法）返回 0，由 chat.DefaultSessionCheckpointInterval 兜底；
// AICLI_SESSION_CHECKPOINT_INTERVAL 接受 Go duration（如 5s、30s），以及
// off/disable/0（显式关闭中途落库 → actor 侧按负值处理，turn 收尾的 post-turn
// sync 仍照常落库，用于排查落库相关问题时回滚）。
func localChatSessionCheckpointIntervalFromEnv() time.Duration {
	raw := strings.TrimSpace(os.Getenv("AICLI_SESSION_CHECKPOINT_INTERVAL"))
	if raw == "" {
		return 0
	}
	switch strings.ToLower(raw) {
	case "off", "0", "false", "no", "disable", "disabled":
		return -1
	}
	value, err := time.ParseDuration(raw)
	if err != nil {
		// 非法值（如漏写单位 "15"）回退默认间隔，而不是静默关闭落库。
		return 0
	}
	if value <= 0 {
		return -1
	}
	return value
}

// runLocalSubagentStartupRecovery runs the bounded startup pass immediately
// and once more after restartGrace. The delayed pass catches rows that were
// still inside the stale-worker grace window when this process started.
func runLocalSubagentStartupRecovery(
	ctx context.Context,
	restartGrace time.Duration,
	passTimeout time.Duration,
	recoverOnce func(context.Context),
) {
	if recoverOnce == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}

	timer := time.NewTimer(restartGrace)
	defer timer.Stop()
	runOnce := func() bool {
		if ctx.Err() != nil {
			return false
		}
		passCtx := ctx
		cancel := func() {}
		if passTimeout > 0 {
			passCtx, cancel = context.WithTimeout(ctx, passTimeout)
		}
		recoverOnce(passCtx)
		cancel()
		return ctx.Err() == nil
	}
	if !runOnce() {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
		runOnce()
	}
}

type localChatRuntimeHost struct {
	Bootstrap          *runtimebootstrap.Manager
	RuntimeConfig      *runtimecfg.RuntimeConfig
	SessionHub         *runtimechat.SessionHub
	RuntimeStore       runtimechat.RuntimeStateStore
	EventStore         runtimechat.EventStore
	LeaseStore         runtimechat.SessionLeaseStore
	ReceiptStore       runtimechat.ToolReceiptStore
	TeamStore          team.Store
	AgentControl       *agentcontrol.RegistryService
	AgentRegistryStore agentcontrol.AgentRegistryStore
	Background         *background.Manager
	Schedule           *schedule.Service
	TeamClaims         *team.PathClaimManager
	Orchestrator       *team.Orchestrator
	ToolSurface        runtimeskill.MCPManager
	EventBus           *runtimeevents.Bus
	SessionStore       runtimechat.SessionStorage
	SessionUser        string
	BaseSession        *ChatSession
	// actorClaimMu / actorClaims 是 P2 的"提交认领"计数（会话级）：一次提交从
	// 延迟重建兑现之后、取 actor 之前开始持有，直到该次 Execute 返回。运行期刷新
	// 遇到认领时改为登记延迟重建（下一轮兑现），绝不把 actor 从提交脚下驱逐
	//（否则提交拿到的 actor 可能在 BeginRun 前被 Stop，形成静默撕裂）。
	// map 惰性创建：大量测试以结构体字面量构造 host，不要求构造器参与。
	actorClaimMu      sync.Mutex
	actorClaims       map[string]int
	TeamLifecycle     teamLifecycleService
	ActorRegistry     *localActorRegistry
	Supervision       *runtimeserver.SupervisionControlPlane
	SubagentBatches   subagentbatch.BatchStore
	AgentMailbox      agentmailbox.Store
	MailboxRelay      *agentmailbox.RelayRunner
	ParentCoordinator *agentcoord.ParentCoordinator
	MemoryRuntime     *memoryruntime.Runtime
	// memoryMaintenanceShared means MemoryRuntime is owned by the process-wide
	// workspace registry; its store/ticker must not be closed by this host.
	memoryMaintenanceShared bool
	memoryTaskBridgeOnce    sync.Once
	supervisionConfig       supervision.Config
	// executionSupervisor / executionSupervisorStop 是 P0-4 的 CLI 本地
	// child-run 看门狗：与 API 侧共用 supervision.ExecutionRunStore，惰性构建，
	// 关闭 host 时随 lifecycleCtx 一起停止。
	executionSupervisorOnce sync.Once
	// executionSupervisorMu 保护 executionSupervisor 指针本身：/debug 需要在
	// 不触发惰性构建（不启动后台巡检）的前提下读取它。
	executionSupervisorMu   sync.Mutex
	executionSupervisor     *supervision.ExecutionSupervisor
	executionSupervisorCtx  context.Context
	executionSupervisorStop context.CancelFunc
	// progressRunMu / progressRunIDs 缓存 session→ExecutionRun 映射（P0-1）：
	// run 级进度回调据此把 loop tick 写回监督账本；TTL 到期后重查，避免长期
	// 缓存陈旧 run。惰性创建（多数测试以结构体字面量构造 host）。
	progressRunMu  sync.Mutex
	progressRunIDs map[string]progressRunCacheEntry
	// waitFeedbackTrackerOnce / waitFeedbackTracker 是等待期兜底反馈的节拍器
	//（delta 即时 + 长静默升级一次，无变化不重复心跳；见
	// chat_actor_wait_feedback.go）。内存态：重启后重新计时即可。
	cleanupFns []func()
	closeOnce  sync.Once
	// subagentLimiterMu / subagentLimiter 缓存进程级子代理并发上限
	//（P1-4/H12）：同一 host 构建的每个 scheduler 共用同一 limiter 实例，
	// 使 agents.maxThreads 成为「全部 batch 合计」的上限，而不是每个 batch
	// 各自一份。首次构建后不再随配置热重载重建（见 subagentGlobalLimiter）。
	subagentLimiterMu sync.Mutex
	subagentLimiter   *agent.SubagentConcurrencyLimiter
	// writerArbiterMu / writerArbiter 缓存进程级单写者栅栏
	//（agents.singleWriterMode，默认 enforce）：同一 host 构建的每个 scheduler
	// 共用同一 arbiter，跨 batch 的 writer 不再并发改同一仓库；配置显式 off
	// 时为 nil。首次构建后不再随配置热重载重建（见 subagentWriterArbiter）。
	writerArbiterMu      sync.Mutex
	writerArbiter        *agent.SubagentWriterArbiter
	subagentMu           sync.Mutex
	subagentCoordinators map[*agent.SubagentBatchCoordinator]struct{}
	subagentOps          int
	subagentIdle         chan struct{}
	closing              bool
	actorTurnGateMu      sync.Mutex
	actorTurnGates       map[string]chan struct{}
	lifecycleCtx         context.Context
	lifecycleCancel      context.CancelFunc
	asyncWG              sync.WaitGroup

	// observeOnce / observeSvc 缓存本地 Runtime Observation Plane 服务：
	// ensureLocalObserveService 惰性构建一次，host.Close() 时释放。
	observeOnce sync.Once
	observeSvc  *runtimeobserve.Service

	// cacheOnce / cacheSvc 缓存本地 LLM 缓存分析服务（cache.analytics.v1）：
	// initializeLocalChatRuntimeHost 在启动期即构建一次（避免丢失挂载前的
	// llm.request.* 事件），host.Close() 时释放；
	// /web/api/cache/* 与 TUI /usage 命令共用同一 Source。
	cacheOnce sync.Once
	cacheSvc  *cacheanalytics.Service

	// usageMu / usageSvc 缓存本地统一用量分析服务
	// （usage_analytics.sqlite，EventBus 实时写入；/web/api/cache/* 优先读它）：
	// 与 runtime server 同处形态，启动期挂载一次，host.Close() 时释放。
	// 用互斥锁而非 sync.Once：构建失败不缓存，后续调用可重试。
	usageMu  sync.Mutex
	usageSvc *usageanalytics.Service

	// ledgerSvc / ledgerDriver / ledgerDSN / ledgerEnabled 是本地用量账本
	//（token_usage_history）记录器：挂载在 EventBus 的 Service，捕获 agent loop
	// 发出的 llm.request.finished 事件，与 runtime-server 的
	// skillsapi.Handler.appendUsageLedger 形成统一的通用账本能力
	//（docs §04:69 / §1064 / 06 §338）。
	ledgerSvc     *usageledger.Service
	ledgerDriver  string
	ledgerDSN     string
	ledgerEnabled bool

	// P0-1c: CLI 宿主与 API 宿主对等的 live-only 子代理进度镜像。
	// 一个 host 一个实例（Once + 值），既服务子会话 tool.progress 订阅，
	// 也作为 BatchProgressSource.Messages 的富化源；镜像自身不落库、
	// 不起 goroutine，随 host 生命周期收敛。
	subagentProgressMirrorOnce  sync.Once
	subagentProgressMirrorValue *supervision.SubagentProgressMirror
	// childEventUnsubsMu / childEventUnsubs 收敛 per-child 的事件订阅句柄：
	// 跨 turn 保留，替换或 host.Close() 时释放（订阅回调本身无 goroutine）。
	childEventUnsubsMu            sync.Mutex
	childEventUnsubs              map[string]func()
	childEventSubscriptionsClosed bool

	// runtimeEventBridgeOnce / runtimeEventBridgeUnsub 缓存本地 A 通道桥
	// （总线 → session_runtime.sqlite）的订阅句柄，host.Close() 时释放。
	// 方案 §0.2 / G2：aicli 本地 chat 走 localChatRuntimeHost，而 A 通道桥
	// 原先只存在于 runtime-server 的 api/skills handler 内，导致 agent loop
	// 发出的 tool.requested/tool.completed 在本地模式从未落库。
	runtimeEventBridgeOnce  sync.Once
	runtimeEventBridgeUnsub func()
	// runtimeEventBuffer 是 P1.5 批量落盘缓冲（仅当
	// sessionRuntime.eventPersist.batchingEnabled=true 且 store 支持批量时非空）。
	runtimeEventBuffer *runtimechat.EventPersistBuffer
}

// acquireActorTurnGate serializes internally-triggered and foreground turns
// for the same local actor. The SessionActor remains the final concurrency
// authority; this context-aware gate prevents an auto-wake from racing the
// foreground bridge's BeginRun/SubmitPrompt boundary.
func (h *localChatRuntimeHost) acquireActorTurnGate(ctx context.Context, sessionID string) (func(), error) {
	if h == nil || strings.TrimSpace(sessionID) == "" {
		return func() {}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sessionID = strings.TrimSpace(sessionID)
	h.actorTurnGateMu.Lock()
	if h.actorTurnGates == nil {
		h.actorTurnGates = make(map[string]chan struct{})
	}
	gate := h.actorTurnGates[sessionID]
	if gate == nil {
		gate = make(chan struct{}, 1)
		gate <- struct{}{}
		h.actorTurnGates[sessionID] = gate
	}
	h.actorTurnGateMu.Unlock()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-gate:
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			gate <- struct{}{}
		})
	}, nil
}

func (h *localChatRuntimeHost) Close() {
	if h == nil {
		return
	}
	h.closeOnce.Do(func() {
		h.subagentMu.Lock()
		h.closing = true
		subagentIdle := h.subagentIdle
		waitForSubagentOps := h.subagentOps > 0
		h.subagentMu.Unlock()
		if h.lifecycleCancel != nil {
			h.lifecycleCancel()
		}
		if h.Bootstrap != nil && h.Bootstrap.LLMRuntime() != nil {
			h.Bootstrap.LLMRuntime().Responses.Close()
		}
		h.waitForWarmup()
		h.asyncWG.Wait()
		if waitForSubagentOps && subagentIdle != nil {
			<-subagentIdle
		}
		// Stop actors before the cleanupFns reverse pass closes the event store
		// and persistence buffer. Otherwise a late actor publish can arrive after
		// the buffer is closed and be dropped. StopAll is idempotent; the hub's
		// own cleanup entry remains as a fallback for partially constructed hosts.
		if h.SessionHub != nil {
			h.SessionHub.StopAll()
		}
		// Actor finalizers publish before StopAll returns. Release their
		// subscriptions before cleanup closes the stores used by callbacks.
		h.releaseAllChildEventSubscriptions()
		for i := len(h.cleanupFns) - 1; i >= 0; i-- {
			if h.cleanupFns[i] != nil {
				h.cleanupFns[i]()
			}
		}
	})
}

// appendLocalChatHostCleanup appends host cleanup callbacks without replacing
// callbacks installed earlier during host construction (notably the memory
// store Close and digest-invalidation unsubscribe functions).
func appendLocalChatHostCleanup(host *localChatRuntimeHost, fns ...func()) {
	if host == nil || len(fns) == 0 {
		return
	}
	host.cleanupFns = append(host.cleanupFns, fns...)
}

func (h *localChatRuntimeHost) registerSubagentCoordinator(coordinator *agent.SubagentBatchCoordinator) bool {
	if h == nil || coordinator == nil {
		return false
	}
	h.subagentMu.Lock()
	if h.closing {
		h.subagentMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = coordinator.Shutdown(ctx, "host already closing")
		return false
	}
	if h.subagentCoordinators == nil {
		h.subagentCoordinators = make(map[*agent.SubagentBatchCoordinator]struct{})
	}
	h.subagentCoordinators[coordinator] = struct{}{}
	h.subagentMu.Unlock()
	return true
}

// beginSubagentOperation serializes coordinator setup/replay with host
// shutdown. Close waits for the returned release before it can close the
// durable batch store, preventing a replay from racing store teardown.
func (h *localChatRuntimeHost) beginSubagentOperation() (func(), bool) {
	if h == nil {
		return func() {}, false
	}
	h.subagentMu.Lock()
	if h.closing {
		h.subagentMu.Unlock()
		return func() {}, false
	}
	if h.subagentOps == 0 {
		h.subagentIdle = make(chan struct{})
	}
	h.subagentOps++
	idle := h.subagentIdle
	h.subagentMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			h.subagentMu.Lock()
			h.subagentOps--
			if h.subagentOps == 0 && idle != nil {
				close(idle)
			}
			h.subagentMu.Unlock()
		})
	}, true
}

func (h *localChatRuntimeHost) shutdownSubagentCoordinators() {
	if h == nil {
		return
	}
	h.subagentMu.Lock()
	coordinators := make([]*agent.SubagentBatchCoordinator, 0, len(h.subagentCoordinators))
	for coordinator := range h.subagentCoordinators {
		coordinators = append(coordinators, coordinator)
	}
	h.subagentMu.Unlock()
	for _, coordinator := range coordinators {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = coordinator.Shutdown(ctx, "host shutdown")
		cancel()
	}
}

// subagentTaskProgressCounts aggregates the M1 task-level progress write-back
// counters over this host's registered batch coordinators. enabled reports
// whether the write-back is explicitly configured (interval > 0), so the debug
// view can distinguish "feature off" from "on but nothing written yet".
// Best-effort read-only projection: it never mutates a coordinator.
func (h *localChatRuntimeHost) subagentTaskProgressCounts() (writes, windowSkipped, conflictsDropped, errors int64, enabled bool) {
	if h == nil {
		return 0, 0, 0, 0, false
	}
	h.subagentMu.Lock()
	coordinators := make([]*agent.SubagentBatchCoordinator, 0, len(h.subagentCoordinators))
	for coordinator := range h.subagentCoordinators {
		if coordinator != nil {
			coordinators = append(coordinators, coordinator)
		}
	}
	h.subagentMu.Unlock()
	for _, coordinator := range coordinators {
		counts := coordinator.TaskProgressWriteCounts()
		writes += counts.Writes
		windowSkipped += counts.WindowSkipped
		conflictsDropped += counts.ConflictsDropped
		errors += counts.Errors
	}
	enabled = h.supervisionConfig.WithDefaults().TaskProgressInterval > 0
	return writes, windowSkipped, conflictsDropped, errors, enabled
}

func localSubagentBatchEmitter(host *localChatRuntimeHost) agent.BatchEmitter {
	return func(eventType string, payload map[string]interface{}) {
		if host == nil || host.EventBus == nil {
			return
		}
		sessionID := ""
		if payload != nil {
			if value, ok := payload["parent_session_id"].(string); ok {
				sessionID = strings.TrimSpace(value)
			}
		}
		host.EventBus.Publish(runtimeevents.Event{Type: eventType, SessionID: sessionID, ToolName: agent.SpawnSubagentsToolName, Payload: payload})
	}
}

// localSubagentCapabilities 把 agents 配置折算成 spawn 准入能力位（P1-1'）。
// 现状已支持的请求位恒开（零行为变化基线）；fork/结构化回执按部署配置灰度。
func localSubagentCapabilities(agentsConfig runtimecfg.AgentsConfig) *agent.SubagentCapabilities {
	caps := agent.DefaultCapabilities()
	caps.ForkContext = agentsConfig.ForkContextEnabled
	caps.OutputSchema = agentsConfig.OutputSchemaEnabled
	return &caps
}

// localSubagentParentHistory 是 fork 快照的父会话读取面（P2-1'）：按
// parentSessionID 装载会话并返回其消息；协调器只在批次确有 context=fork
// 任务时调用。读取失败返回 nil——fork 子级会以可操作错误失败，不会静默
// 降级为 fresh。
func localSubagentParentHistory(host *localChatRuntimeHost) func(ctx context.Context, parentSessionID string) []runtimetypes.Message {
	return func(ctx context.Context, parentSessionID string) []runtimetypes.Message {
		if host == nil || host.SessionStore == nil {
			return nil
		}
		parentSessionID = strings.TrimSpace(parentSessionID)
		if parentSessionID == "" {
			return nil
		}
		parent, err := host.SessionStore.Load(ctx, parentSessionID)
		if err != nil || parent == nil {
			return nil
		}
		return parent.GetMessages()
	}
}

// localSubagentBatchLifecycleProjector is retained only as the terminal
// convergence hook for successful child sessions. Parent-facing batch results
// are already written to the child_report_outbox in the terminal transaction and
// published by the mailbox relay; this adapter must never create a supervision
// notification.
func localSubagentBatchLifecycleProjector(host *localChatRuntimeHost) agent.BatchLifecycleProjector {
	return func(ctx context.Context, terminal agent.BatchTerminalLifecycle) error {
		if host == nil {
			return nil
		}
		if ctx == nil {
			ctx = context.Background()
		}
		localConvergeTerminalBatchChildren(ctx, host, terminal)
		return nil
	}
}

// localSubagentBatchStartupReplay is the single startup replay entry point.
// It only runs the optional host-side child convergence hook and terminal
// bookkeeping; task reports are already durable in child_report_outbox and are
// published by the mailbox relay. It never creates a parent turn or a
// supervision notification.
func localSubagentBatchStartupReplay(ctx context.Context, host *localChatRuntimeHost, store subagentbatch.BatchStore, parentSessionID string, limit int) {
	if host == nil || store == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		parentSessionID = host.baseRuntimeSessionID()
	}
	if parentSessionID == "" {
		return
	}
	replayer := agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{
		Store: store,
		// Replay is recovery bookkeeping, not a new live terminal transition.
		// Keep Emitter nil so historical batches cannot be re-rendered as if
		// they just completed in the current session.
		LifecycleProjector: localSubagentBatchLifecycleProjector(host),
	})
	_, _ = replayer.ReplayTerminalDeliveries(ctx, parentSessionID, limit)
}

// localAutoCloseCompletedPolicy 解析 agents.autoCloseCompleted（P1-C 方案 C）。
// 未装配 runtime config 或字段未设置时回落 "off"，即与现状完全一致；未知取值
// 一律按 off 处理（配置校验已拒绝它们，这里再兜一层，避免把拼写错误解释成
// 「自动关闭所有子会话」）。
func localAutoCloseCompletedPolicy(host *localChatRuntimeHost) string {
	if host == nil || host.RuntimeConfig == nil {
		return runtimecfg.AutoClosePolicyOff
	}
	switch policy := strings.ToLower(strings.TrimSpace(
		runtimecfg.NormalizeAgentsConfig(host.RuntimeConfig.Agents).AutoCloseCompleted)); policy {
	case runtimecfg.AutoClosePolicyCompleted, runtimecfg.AutoClosePolicyBatchTerminal:
		return policy
	default:
		return runtimecfg.AutoClosePolicyOff
	}
}

// localConvergeTerminalBatchChildren releases the spawn-thread quota for
// successful batch children when agents.autoCloseCompleted is enabled. It is a
// host maintenance action only: no notification, attention row, or parent-turn
// input is created.
func localConvergeTerminalBatchChildren(ctx context.Context, host *localChatRuntimeHost, terminal agent.BatchTerminalLifecycle) {
	policy := localAutoCloseCompletedPolicy(host)
	if policy == runtimecfg.AutoClosePolicyOff {
		return
	}
	if host == nil || host.ActorRegistry == nil || host.SubagentBatches == nil {
		return
	}
	// "completed" only converges clean batches; failed/timed-out children stay
	// visible through their mailbox reports and are never auto-closed here.
	if policy == runtimecfg.AutoClosePolicyCompleted && terminal.Status != subagentbatch.BatchCompleted {
		return
	}
	batchID := strings.TrimSpace(terminal.BatchID)
	if batchID == "" {
		return
	}
	tasks, err := host.SubagentBatches.ListTasks(ctx, batchID)
	if err != nil {
		return
	}
	for _, task := range tasks {
		childSessionID := strings.TrimSpace(task.ChildSessionID)
		if childSessionID == "" || task.Status != subagentbatch.TaskSucceeded {
			continue
		}
		// Close is idempotent: a terminal child may already have been closed by
		// its completion path. Errors are best-effort and never block siblings.
		_, _ = host.ActorRegistry.Close(ctx, childSessionID)
	}
}

// wireLocalSupervisionExecutor installs the concrete runtime executor after
// the actor registry (which owns the session hub close adapter) is ready. It
// is a no-op when the durable control plane is not configured.
func (h *localChatRuntimeHost) wireLocalSupervisionExecutor() {
	if h == nil || h.Supervision == nil || h.Supervision.Actions == nil {
		return
	}
	executor := runtimeserver.SupervisionRuntimeExecutor{
		Store:               h.Supervision.Store,
		TeamStore:           h.TeamStore,
		AgentRegistry:       h.AgentRegistryStore,
		AgentRegistryWriter: h.AgentRegistryStore,
		CloseAgent: func(ctx context.Context, sessionID string) error {
			if h == nil || h.ActorRegistry == nil {
				return fmt.Errorf("actor registry is not ready")
			}
			_, err := h.ActorRegistry.Close(ctx, sessionID)
			return err
		},
	}
	h.Supervision.SetActionExecutor(executor)
	// P0-A/P0-B（2026-09-30 现场）：子会话完成订阅是进程内存态，宿主重启后
	// 必须重建；并把重启期间丢失的子会话终态补投影一次。与 batch 的启动重放
	// 同款语义：终态消息只补 durable 邮箱，不产生父 turn。
	h.rebindLocalChildCompletionSubscriptions(context.Background())
	h.replayLocalChildCompletions(context.Background())
}

// chatHostSessionInteractive reports whether the local host base session is
// attached to an interactive foreground prompt (the resume/chat TTY path).
func chatHostSessionInteractive(session *ChatSession) bool {
	return session != nil && !session.NoInteractive && !session.JSONOutput
}

// bindRuntimeEventPersistence 安装本地 A 通道桥（总线 → 会话事件库）。
//
// runtimeEventPersistSettings 读取宿主的批量落盘配置（P0-1 起默认启用：
// 批量 + AsyncDispatch + delta 类溢出 drop，保证 LLM 回调链零同步磁盘 I/O；
// disable=true 显式回退逐条同步路径）。
func (h *localChatRuntimeHost) runtimeEventPersistSettings() runtimechat.EventPersistSettings {
	if h == nil || h.RuntimeConfig == nil {
		return runtimechat.EventPersistSettings{}
	}
	return runtimehost.ResolveEventPersistSettings(h.RuntimeConfig.SessionRuntime.EventPersist)
}

// bindRuntimeEventPersistence 安装本地 A 通道桥（总线 → 会话事件库）。
//
// 方案 §0.2 / G2：runtime-server 的 A 通道桥在 api/skills
// handler.attachRuntimeEventBridge 内，而 aicli 本地 chat 使用
// localChatRuntimeHost，历史上只有若干特例镜像（子代理完成、team 生命周期、
// 输入事件、agent 回收），agent loop 发布的 tool.requested/tool.completed 等
// 事件因此从未写入本地 session_runtime.sqlite。
//
// 落盘判定复用 internal/events 的声明式注册表（单一真源），别名映射复用
// events.SessionStoreTypeAlias；不得在此另建白名单或第二份 switch。
// 生产者已直接落库的事件（payload 携带 seq，如 SessionActor.publish、
// 子代理完成镜像、team 生命周期）在这里跳过，避免重复 append。
func (h *localChatRuntimeHost) bindRuntimeEventPersistence() {
	if h == nil || h.EventBus == nil || h.EventStore == nil {
		return
	}
	h.runtimeEventBridgeOnce.Do(func() {
		var lastPersistWarnAt atomic.Int64
		settings := h.runtimeEventPersistSettings()
		if settings.AsyncDispatch && !settings.Enabled {
			logpkg.Warnf("runtime event persist async dispatch requires batching; ignoring (P2.11 前置条件未满足)")
		}
		if settings.Enabled {
			if batchStore, ok := h.EventStore.(runtimechat.EventPersistBatchStore); ok {
				buffer := runtimechat.NewEventPersistBuffer(batchStore, settings.BufferConfig())
				h.runtimeEventBuffer = buffer
				// cleanupFns 逆序执行：先退订（停止新事件入队），再关闭缓冲（flush 尾部）。
				h.cleanupFns = append(h.cleanupFns, func() {
					ctx, cancel := context.WithTimeout(context.Background(), settings.ShutdownTimeoutOrDefault())
					defer cancel()
					if err := buffer.Close(ctx); err != nil {
						logpkg.Warnf("runtime event persist buffer close: %v", err)
					}
				})
			} else {
				logpkg.Warnf("runtime event persist batching enabled but store does not support AppendEvents; keeping synchronous path")
			}
		}
		handler := func(event runtimeevents.Event) {
			// 落盘准入、生产者去重与 store 类型别名统一由 runtimehost 提供，
			// 与 runtime-server 的 A 通道桥共用同一条判定。
			mapped, persist := runtimehost.PrepareSessionStoreEvent(event)
			if !persist {
				return
			}
			if h.runtimeEventBuffer != nil {
				// P1.5：只入队（非阻塞），落盘、重试、关闭 flush 由缓冲 worker 负责。
				h.runtimeEventBuffer.Enqueue(mapped)
				return
			}
			if _, err := h.EventStore.AppendEvent(context.Background(), mapped); err != nil {
				// 历史上这里吞掉了持久化错误，池饱和时整条发布链会静默卡住。
				// 现在 store 侧有操作超时，超时会以错误返回；限频告警让故障可见
				// 又不会在事件洪峰时刷爆日志。
				now := time.Now().UnixNano()
				if last := lastPersistWarnAt.Load(); now-last > int64(5*time.Second) && lastPersistWarnAt.CompareAndSwap(last, now) {
					logpkg.Warnf("runtime event persistence failed (type=%s session=%s): %v", mapped.Type, mapped.SessionID, err)
				}
			}
		}
		h.runtimeEventBridgeUnsub = h.EventBus.SubscribeCancelable("", handler)
		if h.runtimeEventBridgeUnsub != nil {
			h.cleanupFns = append(h.cleanupFns, h.runtimeEventBridgeUnsub)
		}
	})
}

func (h *localChatRuntimeHost) waitForWarmup() {
	if h == nil || h.BaseSession == nil || h.BaseSession.RuntimeSession == nil {
		return
	}
	warmup := currentChatActorWarmup(h.BaseSession, h.BaseSession.RuntimeSession.ID)
	if warmup == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, _ = warmup.wait(ctx)
	cancel()
	setChatActorWarmup(h.BaseSession, nil)
}

func initializeLocalChatRuntimeHost(cfg *config.Config, session *ChatSession, toolManager *runtimetools.Manager) (*localChatRuntimeHost, error) {
	if session == nil {
		return nil, fmt.Errorf("chat session is nil")
	}
	if session.SessionManager == nil || session.RuntimeSession == nil {
		return nil, fmt.Errorf("chat session persistence is not initialized")
	}
	sessionStore := session.SessionManager.GetStorage()
	if sessionStore == nil {
		return nil, fmt.Errorf("chat session storage is not configured")
	}

	runtimeConfig, err := loadLocalChatRuntimeConfig(cfg, session)
	if err != nil {
		return nil, err
	}

	var runtimeMCP runtimeskill.MCPManager
	if toolManager != nil {
		runtimeMCP = runtimetools.NewAgentAdapter(toolManager)
	}
	runtimeMCP = wrapGoalToolSurface(session, runtimeMCP)
	// skill 函数不在工具管理器目录里（它们由函数目录管理/暴露），但模型工具
	// 调用的预检走 ToolSurface.FindTool：这里补一层按需解析与执行转发，避免
	// /skill 回合里 skill__* 被判 TOOL_NOT_FOUND。
	runtimeMCP = wrapSkillToolSurface(session, runtimeMCP)

	bootstrapManager, err := runtimebootstrap.NewManager(&runtimebootstrap.Options{
		Config:       runtimeConfig,
		SkillDirs:    resolveChatSkillDirs(cfg, session, nil),
		DiscoverOnly: true,
		// 交互式 chat 宿主是长期进程：开启目录监听，`aicli skill add` / 手工
		// 复制到 .agents/skills 等动态安装无需重启即可反映到函数面。
		EnableHotReload: true,
		// 启动时不存在的标准安装位（如新工作区的 .agents/skills）也纳入候选
		// 监听，保证“第一次安装”同样热加载。
		WatchSkillDirs: resolveChatSkillWatchDirs(cfg, session),
		// SK-6：profile 选择与 skills_runtime.disabled_skills 取交集，禁用优先。
		SkillFilter: runtimeprofileinput.WithDisabledSkills(
			runtimeprofileinput.BuildSkillFilter(session.ProfileSkillSelection),
			disabledSkillNames(cfg),
		),
		MCPManager:      runtimeMCP,
		ProviderConfigs: buildSkillsProviderConfigs(cfg),
	})
	if err != nil {
		return nil, err
	}
	markChatStartup("host_bootstrap_manager")
	// 非标准 skill 文件（缺 frontmatter 等）只告警：在能力面发现阶段就把
	// 收集到的跳过告警投递动态状态栏，而不是让整次能力面初始化失败。
	reportSkillLoadWarnings(bootstrapManager)
	if err := ensureLocalRuntimeProvider(bootstrapManager.LLMRuntime(), session); err != nil {
		_ = bootstrapManager.Stop()
		return nil, err
	}

	runtimeStore, eventStore := buildLocalChatRuntimeStores(session, runtimeConfig)
	markChatStartup("host_runtime_stores")
	receiptStore, _ := runtimeStore.(runtimechat.ToolReceiptStore)
	batchStorePath := resolveLocalChatSubagentBatchStorePath(session, runtimeConfig)
	batchStore, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: batchStorePath,
	})
	if err != nil {
		_ = bootstrapManager.Stop()
		closeLocalRuntimeStores(runtimeStore, eventStore)
		return nil, fmt.Errorf("initialize subagent batch store: %w", err)
	}
	markChatStartup("host_batch_store")
	mailboxStore, err := agentmailbox.OpenSQLiteStore(resolveLocalChatAgentMailboxStorePath(session, runtimeConfig))
	if err != nil {
		_ = bootstrapManager.Stop()
		closeLocalRuntimeStores(runtimeStore, eventStore)
		_ = batchStore.Close()
		return nil, fmt.Errorf("initialize agent mailbox store: %w", err)
	}
	childReportOutbox, ok := batchStore.(subagentbatch.ChildReportOutboxStore)
	if !ok {
		_ = bootstrapManager.Stop()
		closeLocalRuntimeStores(runtimeStore, eventStore)
		_ = batchStore.Close()
		_ = mailboxStore.Close()
		return nil, fmt.Errorf("subagent batch store does not implement child report outbox")
	}
	relayOutboxes := []agentmailbox.Outbox{
		agentmailboxadapter.NewChildReportOutboxBridge(childReportOutbox),
	}
	if genericOutbox := agentmailbox.NewStoreOutbox(mailboxStore); genericOutbox != nil {
		relayOutboxes = append(relayOutboxes, genericOutbox)
	}
	mailboxRelay := agentmailbox.NewRelayRunner(&agentmailbox.Relay{
		Outbox:  agentmailbox.NewCombinedOutbox(relayOutboxes...),
		Mailbox: mailboxStore,
	})
	parentCoordinator := agentcoord.NewParentCoordinator(mailboxStore)
	parentCoordinator.TaskIDs = localMailboxTaskResolver(batchStore)
	agentControlRegistry := buildLocalChatAgentControlRegistryService(runtimeConfig)
	// background 事件回调需要 host 上的 supervision 控制面，而 host 在 manager
	// 之后装配：用 relay 延迟绑定，避免为了回调改 background 包的构造顺序。
	backgroundEvents := &localBackgroundJobEventRelay{}
	var backgroundManager *background.Manager
	if toolManager != nil {
		backgroundManager = buildLocalChatBackgroundManager(
			runtimeConfig,
			backgroundEvents.handle,
		)
	}
	parentCoordinator.Required = localMailboxRequiredTasks(mailboxStore, batchStore, backgroundManager)
	// shell 默认 job-first：注入唯一的 background manager。
	if toolManager != nil && backgroundManager != nil {
		toolManager.SetShellJobRuntime(runtimetools.NewShellJobRuntime(backgroundManager))
	}
	var globalMailboxStore agentcontrol.GlobalMailboxRegistryStore
	var globalAgentStore agentcontrol.AgentRegistryStore
	if agentControlRegistry != nil {
		globalMailboxStore = agentControlRegistry.MailboxStore
		globalAgentStore = agentControlRegistry.AgentStore
	}
	supervisionConfig := cfg.Supervision.WithDefaults()
	supervisionPlane, err := runtimeserver.BuildSupervisionControlPlane(
		resolveLocalChatSupervisionDataDir(session, runtimeConfig),
		supervisionConfig,
		runtimeserver.SupervisionRuntimeHooks{
			AgentRegistry: globalAgentStore,
			TeamStore:     bootstrapManager.TeamStore(),
			// Durable batch 控制面是运行期 descendants/obligation/progress 的
			// 结果读取的数据源：不传它，subagent_inspect_task 只能看到 mailbox
			// terminal report，无法读取 batch task capsule。
			SubagentBatchStore: batchStore,
			// 结果读取只使用 mailbox v2 的终态报告。轻量 child 与 batch
			// task 都由同一父邮箱承载，不再读取 AgentControl completion 行。
			ResultMailbox: mailboxStore,
		},
	)
	if err != nil {
		_ = bootstrapManager.Stop()
		closeLocalRuntimeStores(runtimeStore, eventStore)
		_ = batchStore.Close()
		if agentControlRegistry != nil {
			_ = agentControlRegistry.Close()
		}
		if backgroundManager != nil {
			backgroundManager.Close()
		}
		return nil, fmt.Errorf("initialize supervision control plane: %w", err)
	}
	markChatStartup("host_supervision_plane")
	configureLocalChatMailboxWriteThrough(globalMailboxStore, runtimeStore, bootstrapManager.TeamStore())
	eventBus := runtimeevents.NewBusWithRetention(2048)
	leaseStore, closeLeaseStore := buildLocalChatLeaseStore(session, runtimeConfig)
	if leaseStore == nil {
		leaseStore, _ = runtimeStore.(runtimechat.SessionLeaseStore)
	}
	host := &localChatRuntimeHost{
		Bootstrap:          bootstrapManager,
		RuntimeConfig:      runtimeConfig,
		RuntimeStore:       runtimeStore,
		EventStore:         eventStore,
		LeaseStore:         leaseStore,
		ReceiptStore:       receiptStore,
		TeamStore:          bootstrapManager.TeamStore(),
		AgentControl:       agentControlRegistry,
		AgentRegistryStore: globalAgentStore,
		Background:         backgroundManager,
		Schedule:           newLocalScheduleService(runtimeConfig, eventBus),
		ToolSurface:        runtimeMCP,
		EventBus:           eventBus,
		SessionStore:       sessionStore,
		SessionUser:        session.SessionUserID,
		BaseSession:        session,
		Supervision:        supervisionPlane,
		SubagentBatches:    batchStore,
		AgentMailbox:       mailboxStore,
		MailboxRelay:       mailboxRelay,
		ParentCoordinator:  parentCoordinator,
		supervisionConfig:  supervisionConfig,
		ledgerDriver:       strings.TrimSpace(cfg.Database.Driver),
		ledgerDSN:          strings.TrimSpace(cfg.Database.DSN),
		ledgerEnabled:      cfg.SkillsRuntime != nil && cfg.SkillsRuntime.UsageLedgerEnabled,
	}
	attachLocalTeamRunSessionProvisioner(host.TeamStore, session.SessionManager)
	teamRouteResolver := host.installTeamRunRouteResolver()
	if err := host.initializeMemoryRuntime(session); err != nil {
		logpkg.Warnf("initialize chat memory runtime failed: %v", err)
	}
	host.lifecycleCtx, host.lifecycleCancel = context.WithCancel(context.Background())
	host.asyncWG.Add(1)
	go func() {
		defer host.asyncWG.Done()
		result, err := agentmailbox.ReconcilePendingDirectCloseIntents(host.lifecycleCtx, mailboxStore, agentmailbox.DirectCloseReconcileOptions{})
		if err != nil {
			logpkg.Warnf("reconcile direct close intents failed: %v", err)
		} else if result.Scanned > 0 {
			logpkg.Infof("reconciled direct close intents: scanned=%d completed=%d attention=%d", result.Scanned, result.Completed, result.Attention)
		}
	}()
	if backgroundManager != nil {
		host.asyncWG.Add(1)
		go func() {
			defer host.asyncWG.Done()
			host.replayLocalRequiredBackgroundReports(host.lifecycleCtx, backgroundManager)
		}()
	}
	if host.TeamStore != nil {
		host.asyncWG.Add(1)
		go func() {
			defer host.asyncWG.Done()
			host.replayLocalTerminalTeamReports(host.lifecycleCtx)
		}()
	}
	stopMemorySweep := host.startMemoryIdleSweep()
	// Codex-compatible session-scoped SessionEnd: turn-level SessionEnd keeps
	// scope=turn; this hook fires once when the session is closed.
	session.SessionManager.SetSessionCloseHook(func(ctx context.Context, closed *runtimechat.Session) {
		if closed == nil {
			return
		}
		host.triggerMemorySessionEnd(closed.ID)
		closedRoot := strings.TrimSpace(runtimehost.ExtractSessionContext(closed).WorkspacePath)
		merged := mergeActivePluginHooksForRoot(runtimeConfig.Hooks, closedRoot, sessionProjectScopeAllowed(session))
		if len(merged) == 0 {
			return
		}
		runtimehooks.NewManager(merged).DispatchAsync(ctx, runtimehooks.EventSessionEnd, map[string]interface{}{
			"session_id":      closed.ID,
			"hook_event_name": "SessionEnd",
			"reason":          "other",
			"scope":           "session",
		})
	})
	// 绑定完成后 manager 的终态事件就能投影到 supervision inbox 并唤醒所属会话。
	backgroundEvents.bind(host)
	// Recover only rows whose heartbeat is older than the restart grace period.
	// Run a second pass after that grace expires: rows written immediately before
	// the previous process died are intentionally too fresh for the first pass,
	// but must not remain queued/running forever when no actor is materialized.
	// The recovery coordinator is deliberately not registered because it owns no
	// worker; lifecycleCtx still cancels the delayed pass before store teardown.
	host.asyncWG.Add(1)
	go func(batchStore subagentbatch.BatchStore, lifecycleCtx context.Context) {
		defer host.asyncWG.Done()
		runLocalSubagentStartupRecovery(
			lifecycleCtx,
			localSubagentBatchRestartGrace,
			localSubagentBatchRecoveryPassTimeout,
			func(recoveryCtx context.Context) {
				parentSessionID := host.baseRuntimeSessionID()
				if parentSessionID == "" {
					return
				}
				coordinator := agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{
					Store:              batchStore,
					Emitter:            localSubagentBatchEmitter(host),
					LifecycleProjector: localSubagentBatchLifecycleProjector(host),
				})
				_, _ = coordinator.RecoverStaleBatches(recoveryCtx, localSubagentBatchRestartGrace, parentSessionID, 512)
				if result, err := agentmailbox.ReconcilePendingDirectCloseIntents(recoveryCtx, mailboxStore, agentmailbox.DirectCloseReconcileOptions{}); err != nil {
					logpkg.Warnf("reconcile direct close intents after restart grace failed: %v", err)
				} else if result.Scanned > 0 {
					logpkg.Infof("reconciled direct close intents after restart grace: scanned=%d completed=%d attention=%d", result.Scanned, result.Completed, result.Attention)
				}
				// 终态重放统一走 localSubagentBatchStartupReplay：两条启动重放路径
				// 必须共用同一道 interactive 闸门，否则其中一条会重新变成
				// "启动期 drain wake → 隐藏 auto-wake turn" 的入口。
				localSubagentBatchStartupReplay(recoveryCtx, host, batchStore, parentSessionID, 512)
				// C4-3：run 账本的"恢复 or orphaned"决策与 batch 恢复同批执行。
				// 宽限期内仍有心跳的 run 保留（可恢复：归属者还在，或等 resume）；
				// 宽限期外无心跳的 run 判 orphaned + 提升 fencing token + 投影
				// critical 告警，晚到写入被 CAS 拒绝（AC-P3-3b）。
				if reconciler := host.newLocalExecutionSupervisor(); reconciler != nil {
					_, _ = reconciler.ReconcileRestart(recoveryCtx, supervision.RestartReconcilePolicy{
						RootSessionID: parentSessionID,
						StaleAfter:    localSubagentBatchRestartGrace,
					})
				}
			},
		)
	}(batchStore, host.lifecycleCtx)
	host.TeamLifecycle = newLocalTeamLifecycleService(host)

	workspaceRoot := resolveLocalWorkspacePath(runtimeConfig, session)
	// Re-apply project permissions against the resolved workspace root (cwd bootstrap may differ).
	applyChatPermissionsOverlay(session, workspaceRoot)
	claims := team.NewPathClaimManager(host.TeamStore, workspaceRoot)
	host.TeamClaims = claims
	host.Orchestrator = team.NewOrchestrator(host.TeamStore, claims, nil)
	host.Orchestrator.ExpertConcurrencyLimit = localChatTeamExpertConcurrencyLimit(session)
	host.Orchestrator.TerminalReporter = host.reportTerminalTeamMailbox
	if globalMailboxStore != nil {
		host.Orchestrator.MailboxWake = globalMailboxStore
	}
	host.ActorRegistry = newLocalActorRegistry(host)
	host.wireLocalSupervisionExecutor()
	batchCancellationRecovery := agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{Store: batchStore})
	mailboxRelay.OnPass = func(ctx context.Context) {
		passCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		settled, err := batchCancellationRecovery.ReconcileIdleCancellations(passCtx, "", 512)
		if err != nil {
			logpkg.Warnf("reconcile idle subagent batch cancellations failed: %v", err)
		} else if settled > 0 {
			logpkg.Infof("settled idle subagent batch cancellations: batches=%d", settled)
		}
		watchCtx, watchCancel := context.WithTimeout(ctx, 5*time.Second)
		requiredResult, watchErr := host.reconcileLocalRequiredTasks(watchCtx)
		watchCancel()
		if watchErr != nil {
			logpkg.Warnf("reconcile required tasks failed: %v", watchErr)
		} else if requiredResult.Scanned > 0 {
			logpkg.Infof("reconciled required tasks: scanned=%d alive=%d observed=%d woken=%d attention=%d settled=%d",
				requiredResult.Scanned, requiredResult.Alive, requiredResult.Observed,
				requiredResult.Woken, requiredResult.Attention, requiredResult.Settled)
		}
		if result, err := agentmailbox.ReconcilePendingDirectCloseIntents(ctx, mailboxStore, agentmailbox.DirectCloseReconcileOptions{}); err != nil {
			logpkg.Warnf("reconcile direct close intents failed: %v", err)
		} else if result.Scanned > 0 {
			logpkg.Infof("reconciled direct close intents: scanned=%d completed=%d attention=%d",
				result.Scanned, result.Completed, result.Attention)
		}
	}
	mailboxRelay.OnMaintenance = func(ctx context.Context) {
		if woke := host.recoverLocalInitialDispatches(ctx); woke > 0 {
			logpkg.Infof("woke child actors with pending initial mailbox dispatches: count=%d", woke)
		}
		if host.ActorRegistry != nil {
			host.replayLocalChildCompletions(ctx)
		}
		if result, err := agentmailbox.ReconcilePendingDirectCloseIntents(ctx, mailboxStore, agentmailbox.DirectCloseReconcileOptions{}); err != nil {
			logpkg.Warnf("periodic direct close reconciliation failed: %v", err)
		} else if result.Scanned > 0 {
			logpkg.Infof("periodic direct close reconciliation: scanned=%d completed=%d attention=%d", result.Scanned, result.Completed, result.Attention)
		}
	}
	appendLocalChatHostCleanup(host, func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = mailboxRelay.Stop(stopCtx)
		_ = mailboxStore.Close()
	})
	// Phase 1 goal driver（docs/plan/aicli-goal-driver-unification-plan-20261018.md）：
	// 订阅 run 终态事件统一评估续跑；AICLI_GOAL_DRIVER_DISABLED 设置时 no-op（零行为变化）。
	host.wireLocalGoalDriver()
	if host.Orchestrator != nil {
		mailbox := team.NewMailboxService(host.TeamStore)
		host.Orchestrator.Mailbox = mailbox
		host.Orchestrator.Dispatcher = host.ActorRegistry
		host.Orchestrator.Runner = &team.WorkerRunner{
			Sessions:      host.ActorRegistry,
			AgentControl:  host.ActorRegistry,
			Mailbox:       mailbox,
			Context:       team.NewContextBuilder(host.TeamStore),
			RouteResolver: teamRouteResolver,
			RouteAudit:    newLocalTeamTaskRouteAuditSink(host),
		}
		host.Orchestrator.LeadPlanner = &team.LeadPlanner{
			Sessions:    host.ActorRegistry,
			Store:       host.TeamStore,
			Mailbox:     mailbox,
			AutoPersist: true,
		}
		host.Orchestrator.LeaseManager = team.NewLeaseManager(host.TeamStore, claims)
		host.Orchestrator.LeaseManager.Mailbox = mailbox
	}
	host.bindTeamLifecycleEvents()
	host.syncTeamLifecycleLoops()
	host.SessionHub = runtimechat.NewBoundedSessionHub(func(sessionID string) (*runtimechat.SessionActor, error) {
		return host.buildSessionActor(sessionID, session, sessionStore, runtimeConfig, workspaceRoot)
	})
	// Start mailbox relay only after actor materialization is ready: its first
	// maintenance pass recovers durable, unconsumed spawn dispatches in addition
	// to ordinary terminal and close-intent replay.
	if err := mailboxRelay.Start(host.lifecycleCtx); err != nil {
		host.Close()
		return nil, fmt.Errorf("start agent mailbox relay: %w", err)
	}
	appendLocalChatHostCleanup(host,
		func() {
			_ = bootstrapManager.Stop()
		},
		func() {
			if backgroundManager != nil {
				backgroundManager.Close()
			}
		},
		func() {
			closeLocalRuntimeStores(runtimeStore, eventStore)
		},
		func() {
			closeLeaseStore()
		},
		func() {
			stopMemorySweep()
		},
		func() {
			if batchStore != nil {
				_ = batchStore.Close()
			}
		},
		func() {
			// Schedule is enabled by default, so the host owns an open SQLite
			// store. Close it with the host: otherwise Windows keeps the file
			// locked after session teardown (and temp-dir cleanup fails).
			if host.Schedule != nil {
				if scheduleStore := host.Schedule.Store(); scheduleStore != nil {
					_ = scheduleStore.Close()
				}
			}
		},
		func() {
			if host.Orchestrator != nil && globalMailboxStore != nil {
				host.Orchestrator.MailboxWake = nil
			}
			configureLocalChatMailboxWriteThrough(nil, runtimeStore, bootstrapManager.TeamStore())
			if agentControlRegistry != nil {
				_ = agentControlRegistry.Close()
			}
		},
		func() {
			if host.SessionHub != nil {
				host.SessionHub.StopAll()
			}
		},
		func() {
			host.stopTeamLifecycleLoops()
		},
		func() {
			if supervisionPlane != nil {
				_ = supervisionPlane.Close()
			}
		},
		func() {
			host.shutdownSubagentCoordinators()
		},
	)

	// A 通道桥：先把总线 → 会话事件库的落盘管道接上（方案 §0.2），
	// 再接采集器；两者都只按订阅生效，顺序不影响各自语义。
	host.bindRuntimeEventPersistence()
	// 缓存分析 collector：本地 runtime host 初始化完成即挂载（对齐
	// runtime-server 路由注册即挂载，§3.2）。EventBus 订阅不具备回溯能力：
	// 若延迟到首次 /web/api/cache/* 查询才构建 service，会丢失此前的
	// llm.request.* 事件，表现为"打开缓存页只有 live 记录、没有历史请求"。
	// EventBus 缺失时内部静默降级为纯内存懒构建（v1 行为）。
	ensureLocalCacheService(host)
	// 统一用量分析：同一 EventBus 实时写入本地 usage_analytics.sqlite，
	// /web/api/usage/* 与 /web/api/cache/* 读同一数据库（DB 单一数据源）。
	ensureLocalUsageService(host)

	return host, nil
}

// chatActorRebuildReason* 是宿主驱逐/延迟重建 actor 的原因标签。标签随
// SessionActor.SetNextStopReason 落到 session_end.cancel_reason 并写进会话日志，
// 用于把"回合被宿主停掉"从裸 context canceled 细化到具体调用点（A6 归因）。
const (
	chatActorRebuildReasonModelSelection     = "runtime_refresh:model"
	chatActorRebuildReasonProviderSelection  = "runtime_refresh:provider"
	chatActorRebuildReasonReasoningSelection = "runtime_refresh:reasoning"
	chatActorRebuildReasonRoutingWrite       = "runtime_refresh:routing"
	chatActorRebuildReasonWorkspaceWrite     = "runtime_refresh:workspace"
	chatActorRebuildReasonSessionRestore     = "runtime_refresh:session_restore"
	chatActorRebuildReasonProfileSwitch      = "profile_switch"
	// chatActorEvictTimeout 是驱逐空闲 actor 的等待上限（与 server 侧同量级）。
	chatActorEvictTimeout = 5 * time.Second
	// chatActorRebuildDeferredNote：运行时刷新撞上在途 turn 时向调用方如实说明
	// "自下一轮生效"（A6；与 server 平面 sessionRoutingDeferredActorWarning 同义），
	// 否则调用方会把"已登记延迟重建"误读成"本轮已刷新"。
	chatActorRebuildDeferredNote = "检测到在途 turn：旧 actor 保留到本轮结束，刷新自下一轮入口生效"
)

// refreshLocalRuntimeAfterModelSelection 是模型选择族（/model、模型选择器、
// provider/reasoning 切换）的刷新入口：默认按"选择已变化"处理。
func refreshLocalRuntimeAfterModelSelection(session *ChatSession) error {
	return refreshLocalRuntimeAfterSelection(session, true, chatActorRebuildReasonModelSelection)
}

// refreshLocalRuntimeAfterSelection 是运行时选择变化后的统一失效入口（A6 根因修复）。
//
// 契约：宿主侧运行时切换**永不打断在途 turn**。
//   - actor 有在途 run → 整包刷新（provider 配置重载 + actor 驱逐 + 预热）登记为
//     延迟重建，由回合入口 reconcilePendingChatActorRebuild 在 actor 空闲后一次性
//     兑现，下一轮生效；本轮继续用旧 agent 跑完（与"从下一个 turn 生效"的文档一致）；
//   - actor 空闲且选择确实变化 → 立即执行整包刷新；
//   - actor 空闲且同值重选（selectionChanged=false）→ 只重载 provider 配置，不驱逐
//     actor：重选同一模型/推理档不该重建 agent。
//
// 为什么必须这样（根因）：旧实现无条件 StopContext → cancelActive 以 actor_stop
// 取消在途 run，用户只看到 context canceled，且 go 侧没有任何发起者记录。
func refreshLocalRuntimeAfterSelection(session *ChatSession, selectionChanged bool, reason string) error {
	if session == nil {
		return nil
	}
	hub := chatSessionRuntimeHub(session)
	sessionID := currentRuntimeSessionID(session)
	if hub != nil && sessionID != "" && chatActorSubmitClaimed(session) {
		markPendingChatActorRebuild(session, reason)
		logpkg.Warnf("runtime refresh deferred: session=%s reason=%s turn=submit_in_flight (never evict the actor from under a submit)",
			sessionID, reason)
		return nil
	}
	if hub != nil && sessionID != "" {
		if actor, ok := hub.Get(sessionID); ok && actor != nil {
			if actor.RunInFlight() {
				markPendingChatActorRebuild(session, reason)
				logpkg.Warnf("runtime refresh deferred: session=%s reason=%s turn=in_flight (never interrupt an in-flight turn)",
					sessionID, reason)
				return nil
			}
			if !selectionChanged {
				logpkg.Infof("runtime refresh: session=%s reason=%s selection=unchanged actor=kept", sessionID, reason)
				return refreshLocalRuntimeProviderConfigs(session)
			}
		}
	}
	return applyLocalRuntimeSelectionRefresh(session, reason, true)
}

// beginActorSubmitClaim 声明"本会话有一次提交正在进行"，返回幂等的释放函数。
// 计数语义支持叠加（例如 sendMessage 与内部续跑路径各持一份）。
func (h *localChatRuntimeHost) beginActorSubmitClaim(sessionID string) func() {
	if h == nil || strings.TrimSpace(sessionID) == "" {
		return func() {}
	}
	h.actorClaimMu.Lock()
	if h.actorClaims == nil {
		h.actorClaims = make(map[string]int)
	}
	h.actorClaims[sessionID]++
	h.actorClaimMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			h.actorClaimMu.Lock()
			if remaining := h.actorClaims[sessionID]; remaining > 1 {
				h.actorClaims[sessionID] = remaining - 1
			} else {
				delete(h.actorClaims, sessionID)
			}
			h.actorClaimMu.Unlock()
		})
	}
}

// actorSubmitClaimed 报告该会话当前是否有在途提交认领。
func (h *localChatRuntimeHost) actorSubmitClaimed(sessionID string) bool {
	if h == nil || sessionID == "" {
		return false
	}
	h.actorClaimMu.Lock()
	defer h.actorClaimMu.Unlock()
	return h.actorClaims[sessionID] > 0
}

// beginChatActorSubmitClaim / chatActorSubmitClaimed 是 session 级包装：
// host 或 runtime session 缺失时退化为"无认领"（不影响任何既有路径）。
func beginChatActorSubmitClaim(session *ChatSession) func() {
	if session == nil || session.LocalRuntimeHost == nil || session.RuntimeSession == nil {
		return func() {}
	}
	return session.LocalRuntimeHost.beginActorSubmitClaim(session.RuntimeSession.ID)
}

func chatActorSubmitClaimed(session *ChatSession) bool {
	if session == nil || session.LocalRuntimeHost == nil || session.RuntimeSession == nil {
		return false
	}
	return session.LocalRuntimeHost.actorSubmitClaimed(session.RuntimeSession.ID)
}

// applyLocalRuntimeSelectionRefresh 立即执行整包运行时刷新：驱逐旧 actor（带停因）、
// 重载 provider 配置、确保会话 provider 已注册、预热新 actor。
// 调用方必须已确认没有在途 turn（否则会打断它）。
// warmup=false 供回合入口的延迟兑现使用：调用方紧接着就会 GetOrCreate，
// 不需要额外预热一个 actor。
func applyLocalRuntimeSelectionRefresh(session *ChatSession, reason string, warmup bool) error {
	if session == nil {
		return nil
	}
	setChatActorWarmup(session, nil)
	stopChatSessionActor(session, reason)
	if err := refreshLocalRuntimeProviderConfigs(session); err != nil {
		return err
	}
	if warmup {
		startChatActorWarmup(session)
	}
	return nil
}

// refreshLocalRuntimeProviderConfigs 只做配置级刷新（不动 actor 生命周期）：
// provider 配置重载 + 会话 provider 注册。凭据/窗口以磁盘配置为准。
func refreshLocalRuntimeProviderConfigs(session *ChatSession) error {
	if session == nil || session.LocalRuntimeHost == nil || session.LocalRuntimeHost.Bootstrap == nil {
		return nil
	}
	var errs []string
	if session.Config != nil {
		if err := session.LocalRuntimeHost.Bootstrap.ReloadProviderConfigs(buildSkillsProviderConfigs(session.Config)); err != nil {
			errs = append(errs, fmt.Sprintf("reload providers: %v", err))
		}
	}
	if err := ensureLocalRuntimeProvider(session.LocalRuntimeHost.Bootstrap.LLMRuntime(), session); err != nil {
		errs = append(errs, fmt.Sprintf("ensure session provider: %v", err))
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// stopChatSessionActor 立即驱逐当前会话 actor（有界等待），并把停因先写到 actor 上，
// 使被取消的 run 在 session_end.cancel_reason 里可归因。
// 契约：调用方必须先确认没有在途 run（在途场景请走 markPendingChatActorRebuild）。
func stopChatSessionActor(session *ChatSession, reason string) bool {
	hub := chatSessionRuntimeHub(session)
	if hub == nil {
		return false
	}
	sessionID := currentRuntimeSessionID(session)
	if sessionID == "" {
		return false
	}
	if actor, ok := hub.Get(sessionID); ok && actor != nil {
		actor.SetNextStopReason(reason)
	}
	stopCtx, stopCancel := context.WithTimeout(context.Background(), chatActorEvictTimeout)
	defer stopCancel()
	if err := hub.StopContext(stopCtx, sessionID); err != nil {
		logpkg.Warnf("actor stop failed: session=%s reason=%s err=%v", sessionID, reason, err)
		return false
	}
	logpkg.Warnf("actor stopped: session=%s reason=%s", sessionID, reason)
	return true
}

func (h *localChatRuntimeHost) buildSessionActor(sessionID string, session *ChatSession, sessionStore runtimechat.SessionStorage, runtimeConfig *runtimecfg.RuntimeConfig, workspaceRoot string) (*runtimechat.SessionActor, error) {
	baseSessionID := ""
	if session != nil && session.RuntimeSession != nil {
		baseSessionID = strings.TrimSpace(session.RuntimeSession.ID)
	}
	isBaseSessionByID := baseSessionID != "" && strings.EqualFold(strings.TrimSpace(sessionID), baseSessionID)
	// Session ownership gate: a CLI process may only materialize actors for its
	// own base session and that session's child tree. Acquiring the lease of a
	// session launched by another independent aicli instance made that terminal
	// permanently blocked ("already owned by aicli-actor:..."), so reject the
	// takeover before any lease is written. Runs before both the unified
	// executor path and the legacy path so the two cannot drift.
	if err := h.checkSessionActorOwnership(context.Background(), sessionStore, sessionID, baseSessionID, isBaseSessionByID); err != nil {
		return nil, err
	}
	// A1/A2-a entry invariant: an actor must never be built for a base session
	// whose durable row does not exist yet. Flush deferred-storage shells and
	// verify the row is loadable (with one host-side restore attempt) so
	// durable-dependent tools such as enter_plan_mode cannot erupt mid-turn.
	if isBaseSessionByID && session != nil {
		if err := ensureSessionDurableBeforeActor(session); err != nil {
			return nil, err
		}
		if err := ensureSessionRowLoadable(context.Background(), sessionStore, sessionID, session); err != nil {
			return nil, err
		}
	}
	// E3.4b：灰度开关——启用时走统一执行核（runtimehost.BuildSessionActor + aicliRuntimeDeps）。
	// 默认关闭（走下方旧装配路径，行为不变）；见 aicli-executor-reuse-design.md §11 G6。
	if aicliExecutorReuseEnabled() {
		return runtimehost.BuildSessionActor(sessionID, h.aicliRuntimeDeps(session, sessionStore, runtimeConfig, workspaceRoot, sessionID))
	}
	// E3.4a-1：runtime session → SessionContext 派生抽成命名函数（行为零变化）。
	sessionCtx, workspaceRoot := deriveLocalSessionContext(sessionStore, sessionID, isBaseSessionByID, workspaceRoot)
	if err := runtimehost.ValidateBoundWorkspaceForResume(sessionCtx); err != nil {
		return nil, err
	}
	isBaseSession := runtimehost.IsBaseSession(sessionID, baseSessionID, sessionCtx)
	requestedProvider, requestedModel, requestedReasoning := localSessionRouteContext(sessionCtx, isBaseSession)
	apiAgent := buildLocalChatAgent(session, h, runtimeConfig, workspaceRoot, sessionCtx.ChildAgentType, requestedModel, requestedProvider, requestedReasoning)
	applyLocalSessionContextRoots(apiAgent, sessionCtx)
	runtimehost.ApplySessionPermissionMode(apiAgent, sessionCtx.PermissionMode)
	if !isBaseSession {
		clearLocalChildAdmissionSnapshot(apiAgent)
	}
	if !isBaseSession && sessionCtx.ChildRoleSnapshot != nil {
		toolkitBasePath := ""
		switch {
		case runtimeConfig != nil:
			toolkitBasePath = runtimeConfig.Workspace.Root
		case h != nil && h.RuntimeConfig != nil:
			toolkitBasePath = h.RuntimeConfig.Workspace.Root
		}
		applyLocalRoleSnapshot(apiAgent, sessionCtx, workspaceRoot, toolkitBasePath)
	} else if !isBaseSession && strings.TrimSpace(sessionCtx.ChildAgentType) != "" {
		toolkitBasePath := ""
		switch {
		case runtimeConfig != nil:
			toolkitBasePath = runtimeConfig.Workspace.Root
		case h != nil && h.RuntimeConfig != nil:
			toolkitBasePath = h.RuntimeConfig.Workspace.Root
		}
		applyLocalChildAgentdefToolPolicy(apiAgent, sessionCtx.ChildAgentType, session, workspaceRoot, toolkitBasePath)
	}
	applyLocalChildReadOnlyPolicy(apiAgent, sessionCtx.ChildReadOnly)
	applyLocalChildShellPolicy(apiAgent, sessionCtx.ChildShellDisabled)
	applyLocalChildDepthPolicy(apiAgent, sessionCtx.ChildDepth, localAgentDepthCeiling(runtimeConfig, h))
	leaseStore := h.LeaseStore
	if leaseStore == nil {
		leaseStore, _ = h.RuntimeStore.(runtimechat.SessionLeaseStore)
	}
	leaseHandle, leaseErr := acquireLocalChatSessionLease(context.Background(), leaseStore, sessionID)
	if leaseErr != nil {
		return nil, leaseErr
	}
	loopConfig := buildLocalChatLoopConfig(runtimeConfig, session, requestedReasoning)
	// §6.1 宿主接线：主 Agent 路由只接主会话。子会话走 aicli.subagents.routing
	// （scheduler 侧），主 Agent 的开关不得改变子 Agent 行为（§6.3 配置隔离）。
	applyLocalChatMainAgentRouting(loopConfig, session, isBaseSession)
	// Phase 1 交付 4：知识层 shadow 拦截（grep/view → exploration_attribution）。
	// 知识层 off / 账本未启用时 hook 为 nil，行为与无知识层一致（ADR-0003 §4.4）。
	// W6：来源门禁（只读子代理 / 只读会话零写入）与任务作用域随观察透传。
	observationSubagent := !isBaseSession || strings.TrimSpace(sessionCtx.ChildAgentType) != "" || sessionCtx.ChildDepth > 0 || sessionCtx.ChildReadOnly
	applyLocalChatToolObservation(loopConfig, session, h,
		knowledge.ObservationSourceFor(observationSubagent, sessionCtx.ChildReadOnly), localChatObservationTaskID(session))
	applyLocalChatCompletionRequirement(loopConfig, session, sessionCtx.ChildAgentType, sessionCtx.ChildCompletionRequirement, workspaceRoot)
	turnDigestSink := localTurnDigestSink(h)
	actor, err := runtimechat.NewSessionActor(sessionID, runtimechat.SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   h.Bootstrap.LLMRuntime(),
		SessionStore: sessionStore,
		StateStore:   h.RuntimeStore,
		EventStore:   h.EventStore,
		EventBus:     h.EventBus,
		LoopConfig:   loopConfig,
		// P0-1：run 级进度 tick → 监督面 ExecutionRun 的 last_progress_at；
		// 无监督 run（非 spawn 子会话 / 监督未启用）时回调为 nil，行为不变。
		OnProgress: h.progressRecorderForSession(sessionID),
		// §4.2 运行中水位：水位变化时把实时读数写进同一账本；无监督面时 nil。
		OnBudgetProgress: h.budgetRecorderForSession(sessionID),
		// 灰度开关（默认开）：run 终态后到达的审批决议零恢复；显式
		// supervision.approval_terminal_guard=false 可回退旧行为。
		ApprovalTerminalGuard: h.supervisionConfig.ApprovalTerminalGuard,
		// P0-3a/M5 + P0-3b/M6：v2 指令语义显式开启且未关闭 trigger_turn_auto
		// 时，run 结束后消费子会话 mailbox 的 trigger_turn 指令并自动起一次
		// 新 turn。RunMeta 复用 subagent_followup 的 child-session 重建口径。
		TriggerTurnDrain: h.supervisionConfig.TriggerTurnDrainEnabled(),
		TriggerTurnRunMeta: func(_ context.Context, session *runtimechat.Session) *team.RunMeta {
			return toolbroker.SpawnAgentRunMetaFromContext(session)
		},
		TurnDigestSink:  turnDigestSink,
		DirectClose:     localDirectCloseHooks(h),
		PrepareRun:      localChatPrepareRunHook(apiAgent, session, workspaceRoot, isBaseSession, h.ToolSurface),
		MailboxTurnGate: h.acquireActorTurnGate,
		MailboxLease: func(ctx context.Context) error {
			if leaseHandle == nil {
				return nil
			}
			select {
			case <-leaseHandle.Done():
				return runtimechat.ErrSessionLeaseLost
			default:
				return nil
			}
		},
		PersistHook: localGoalPersistHook(sessionStore),
		// Phase 2 自愈钩子：仅基础会话启用，子会话不得以子 ID 复活基础会话行。
		EnsureSession: localChatActorEnsureSession(session, isBaseSession),
		RecoverStale:  true,
		// 长 turn 中途增量落库：ReAct 循环每次提交 durable 历史后按该间隔把
		// 已提交内容写回权威会话存储，避免长 turn 期间会话行长时间停在起始
		// 状态（默认 15s，见 chat.DefaultSessionCheckpointInterval；可用
		// AICLI_SESSION_CHECKPOINT_INTERVAL 覆盖或关闭）。
		CheckpointInterval: localChatSessionCheckpointIntervalFromEnv(),
		// run 无进展 watchdog 默认关闭（0）：长任务/自动化自然执行到结束，
		// 上游挂死由请求级超时 + 重试负责（失败以类型化错误返回，不会把会话
		// 卡在 busy）。需要 run 级兜底时用 AICLI_RUN_STALL_TIMEOUT 显式启用；
		// 启用后触发会以 context.Canceled 中止 run 并释放 lease 让会话可恢复。
		RunStallTimeout: localChatRunStallTimeoutFromEnv(),
		OnRunStalled: func(turnID string) {
			if leaseHandle != nil {
				_ = leaseHandle.Release(context.Background())
			}
		},
		OnStop: func() {
			if leaseHandle != nil {
				_ = leaseHandle.Release(context.Background())
			}
		},
	})
	if err != nil {
		if leaseHandle != nil {
			_ = leaseHandle.Release(context.Background())
		}
		return nil, err
	}
	return actor, nil
}

// localChatActorEnsureSession wires the actor self-heal hook for the base
// session only. Child-session actors share the CLI's ChatSession pointer but
// must not resurrect the base session row under a child ID.
func localChatActorEnsureSession(session *ChatSession, isBaseSession bool) func(context.Context, string) error {
	if !isBaseSession || session == nil {
		return nil
	}
	return func(ctx context.Context, sessionID string) error {
		return restoreChatRuntimeSessionRow(ctx, session, sessionID)
	}
}

// applyLocalChildAgentdefToolPolicy overlays agentdef allow/deny/read-only onto
// a child actor when subagent_spawn agent_type resolves to a portable definition.
// toolkitBasePath is the base path the builtin tools were registered with
// (SetBasePath(config.Workspace.Root)); it becomes the child policy's fallback
// anchor for relative path checks - never the child's own binding workspace,
// which the executor only honors through toolctx.WorkspaceRoot.
func applyLocalChildAgentdefToolPolicy(apiAgent *agent.Agent, agentType string, session *ChatSession, workspaceRoot string, toolkitBasePath string) {
	if apiAgent == nil {
		return
	}
	agentType = strings.TrimSpace(agentType)
	if !agentdef.IsPortableAgentName(agentType) {
		return
	}
	profileRoot := ""
	if session != nil {
		profileRoot = strings.TrimSpace(session.ProfileRoot)
	}
	def, err := agentdef.Resolve(agentType, agentdefDiscoverOptions(
		strings.TrimSpace(workspaceRoot),
		profileRoot,
		nil,
	))
	if err != nil || def == nil {
		return
	}
	binding, err := agentdef.BuildBinding(def)
	if err != nil || binding == nil {
		return
	}
	warnings, sandboxErr := runtimehost.ApplyChildAgentdefToolPolicy(apiAgent, binding, agentType, workspaceRoot, toolkitBasePath)
	runtimehost.ApplyChildAgentdefSkillPolicy(apiAgent, binding)
	if sandboxErr != nil {
		logpkg.Warnf("child agentdef sandbox materialize failed for %s: %v", agentType, sandboxErr)
	}
	for _, warning := range warnings {
		logpkg.Warnf("child agentdef sandbox: %s", warning)
	}
}

// Children share the base ChatSession for provider/profile construction, not
// directory grants. The owning SessionActor restores its own durable roots at
// run start. Drop all option aliases, including when the child has no role.
func clearLocalChildAdmissionSnapshot(apiAgent *agent.Agent) {
	if apiAgent == nil || apiAgent.GetConfig() == nil {
		return
	}
	for _, key := range []string{"allowed_roots", "additional_directories", "additionalDirectories"} {
		delete(apiAgent.GetConfig().Options, key)
	}
}

func applyLocalChildReadOnlyPolicy(apiAgent *agent.Agent, readOnly bool) {
	runtimehost.ApplyChildReadOnlyPolicy(apiAgent, readOnly)
}

// applyLocalChildShellPolicy applies the explicit shell=false flag persisted by
// subagent_spawn. A false flag keeps the inherited behavior.
func applyLocalChildShellPolicy(apiAgent *agent.Agent, shellDisabled bool) {
	runtimehost.ApplyChildShellPolicy(apiAgent, shellDisabled)
}

// localAgentDepthCeiling resolves the effective child-depth ceiling for a child
// actor. 与 API 宿主同口径（runtimecfg.NormalizeAgentsConfig）：0 是「未设置」而不是
// 「无上限」，否则只设了某个无关 agents 字段的配置块会静默抬掉默认深度上限。
func localAgentDepthCeiling(runtimeConfig *runtimecfg.RuntimeConfig, h *localChatRuntimeHost) int {
	switch {
	case runtimeConfig != nil:
		return runtimehost.AgentDepthCeiling(runtimeConfig)
	case h != nil && h.RuntimeConfig != nil:
		return runtimehost.AgentDepthCeiling(h.RuntimeConfig)
	default:
		return runtimehost.AgentDepthCeiling(nil)
	}
}

func applyLocalChildDepthPolicy(apiAgent *agent.Agent, depth, maxDepth int) {
	runtimehost.ApplyChildDepthPolicy(apiAgent, depth, maxDepth)
}

func acquireLocalChatSessionLease(ctx context.Context, store runtimechat.SessionLeaseStore, sessionID string) (*runtimechat.SessionLeaseHandle, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, nil
	}
	leaseStore := store
	if leaseStore == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	req := runtimechat.LeaseRequest{
		SessionID: sessionID,
		OwnerID:   localChatSessionLeaseOwnerID(localChatSessionActorLeaseOwnerKind, sessionID),
		OwnerKind: localChatSessionActorLeaseOwnerKind,
		PID:       os.Getpid(),
		Hostname:  localChatHostname(),
	}
	handle, err := runtimechat.AcquireSessionLease(ctx, leaseStore, req)
	if err == nil {
		return handle, nil
	}
	var conflict *runtimechat.LeaseConflictError
	if !errors.As(err, &conflict) || !localChatSessionLeaseOwnerStopped(conflict.Lease) {
		return nil, err
	}
	// Release is owner-conditional, so a concurrent live takeover cannot be
	// deleted between the conflict read and this stale-owner cleanup.
	if releaseErr := leaseStore.ReleaseLease(ctx, sessionID, conflict.Lease.OwnerID); releaseErr != nil {
		return nil, fmt.Errorf("release stale local session lease: %w", releaseErr)
	}
	return runtimechat.AcquireSessionLease(ctx, leaseStore, req)
}

func localChatSessionLeaseOwnerStopped(lease *runtimechat.SessionLease) bool {
	if lease == nil || lease.PID <= 0 || !strings.EqualFold(strings.TrimSpace(lease.OwnerKind), localChatSessionActorLeaseOwnerKind) {
		return false
	}
	leaseHost := strings.TrimSpace(lease.Hostname)
	localHost := localChatHostname()
	if leaseHost == "" || localHost == "" || !strings.EqualFold(leaseHost, localHost) {
		return false
	}
	running, known := localChatProcessRunning(lease.PID)
	return known && !running
}

func localChatSessionLeaseOwnerID(ownerKind, scope string) string {
	parts := []string{sanitizeLocalChatLeaseOwnerPart(ownerKind)}
	if hostname := localChatHostname(); hostname != "" {
		parts = append(parts, sanitizeLocalChatLeaseOwnerPart(hostname))
	}
	parts = append(parts, strconv.Itoa(os.Getpid()))
	if scope = strings.TrimSpace(scope); scope != "" {
		parts = append(parts, sanitizeLocalChatLeaseOwnerPart(scope))
	}
	return strings.Join(parts, ":")
}

func localChatHostname() string {
	hostname, err := os.Hostname()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(hostname)
}

func sanitizeLocalChatLeaseOwnerPart(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "unknown"
	}
	value = strings.ReplaceAll(value, ":", "_")
	value = strings.ReplaceAll(value, " ", "_")
	return value
}

// subagentGlobalLimiter returns the ONE process-wide subagent concurrency
// limiter shared by every scheduler this host builds (P1-4/H12).
//
// Precedence (documented, and mirrored by the API host):
//   - agents.maxThreads > 0 → the limiter is sized maxThreads, so the total
//     number of children running at once across all batches never exceeds it;
//     agents.maxConcurrent (per batch) still applies on top, so a single batch
//     cannot consume more than its own share of that budget.
//   - agents.maxThreads ≤ 0, including the documented -1 "explicitly
//     unlimited" → nil, i.e. no process-wide ceiling and only the per-batch
//     agents.maxConcurrent remains in force (today's behavior for those
//     configurations).
//
// The limiter is created on first use and kept for the life of the host: a
// later config reload must not strand goroutines waiting on a retired limiter
// or transiently double the budget with two live limiters.
func (h *localChatRuntimeHost) subagentGlobalLimiter(maxThreads int) *agent.SubagentConcurrencyLimiter {
	if maxThreads <= 0 {
		return nil
	}
	if h == nil {
		return agent.NewSubagentConcurrencyLimiter(maxThreads)
	}
	h.subagentLimiterMu.Lock()
	defer h.subagentLimiterMu.Unlock()
	if h.subagentLimiter == nil {
		h.subagentLimiter = agent.NewSubagentConcurrencyLimiter(maxThreads)
	}
	return h.subagentLimiter
}

// subagentWriterArbiter returns the ONE process-wide writer fence shared by
// every scheduler this host builds (agents.singleWriterMode, default
// "enforce"). Mirrors subagentGlobalLimiter: it is created on first use and
// kept for the life of the host, so a config reload cannot strand waiters on a
// retired arbiter; an explicit "off" keeps returning nil (no arbitration).
func (h *localChatRuntimeHost) subagentWriterArbiter(enforce bool) *agent.SubagentWriterArbiter {
	if !enforce {
		return nil
	}
	if h == nil {
		return agent.NewSubagentWriterArbiter()
	}
	h.writerArbiterMu.Lock()
	defer h.writerArbiterMu.Unlock()
	if h.writerArbiter == nil {
		h.writerArbiter = agent.NewSubagentWriterArbiter()
	}
	return h.writerArbiter
}

// runtimeConfigWithKnowledgeLSPOverride 把会话级 knowledge.lsp.mode 覆盖应用到
// 运行时配置的**副本**上（ADR-0002 §4.2）：绝不改共享配置对象——同一进程里的
// 其它会话与子代理仍看原值。override 为空/非法/与配置同值时原样返回（避免无谓
// 复制，语义适配器缓存 key 也只按生效值区分）。
func runtimeConfigWithKnowledgeLSPOverride(cfg *runtimecfg.RuntimeConfig, session *ChatSession) *runtimecfg.RuntimeConfig {
	if cfg == nil || session == nil {
		return cfg
	}
	override := strings.ToLower(strings.TrimSpace(session.KnowledgeLSPModeOverride))
	switch override {
	case string(knowledge.LSPModeOff), string(knowledge.LSPModeSelf):
	default:
		return cfg
	}
	if override == strings.ToLower(strings.TrimSpace(cfg.Knowledge.LSP.Mode)) {
		return cfg
	}
	clone := *cfg
	clone.Knowledge.LSP.Mode = override
	return &clone
}

func buildLocalChatAgent(session *ChatSession, host *localChatRuntimeHost, runtimeConfig *runtimecfg.RuntimeConfig, workspaceRoot string, childAgentType string, requestedModel string, requestedRoute ...string) *agent.Agent {
	// ADR-0002 §4.2：会话级 knowledge.lsp.mode 覆盖在这里落地（构造副本，
	// 绝不改共享配置），工具注册读到的就是本会话的生效值。
	runtimeConfig = runtimeConfigWithKnowledgeLSPOverride(runtimeConfig, session)
	requestedProvider := ""
	requestedReasoningEffort := ""
	if len(requestedRoute) > 0 {
		requestedProvider = strings.TrimSpace(requestedRoute[0])
	}
	if len(requestedRoute) > 1 {
		requestedReasoningEffort = strings.TrimSpace(requestedRoute[1])
	}
	agentConfig := runtimehost.BuildAgentConfig(runtimehost.AgentConfigSpec{
		Name:          firstNonEmptyChatValue(strings.TrimSpace(childAgentType), "aicli-chat"),
		Provider:      resolveLocalChatAgentProvider(session, host),
		Model:         resolveLocalChatAgentModel(session, host),
		SystemPrompt:  composeLocalChatSystemPrompt(session, nil, workspaceRoot),
		RuntimeConfig: runtimeConfig,
	})
	if session != nil {
		// Use the Claude Code-style capped request default, not the provider
		// hard ceiling (max_tokens_limit). The ceiling still clamps via the
		// LLM adapter request builder.
		protocol := session.Provider.GetProtocol()
		model := resolveLocalChatAgentModel(session, host)
		providerLimit := session.Provider.GetMaxTokensLimit()
		capability, hasCapability := config.ModelCapabilitySpec{}, false
		if model != "" && len(session.Provider.ModelCapabilities) > 0 {
			if cap, ok := session.Provider.ModelCapabilities[model]; ok {
				capability, hasCapability = cap, true
			} else if cap, ok := session.Provider.ModelCapabilities["*"]; ok {
				capability, hasCapability = cap, true
			}
		}
		resolved := runtimellm.ResolveRequestMaxTokens(protocol, model, 0, capability, hasCapability, providerLimit)
		if resolved.Default > 0 {
			agentConfig.DefaultMaxTokens = resolved.Default
			if !resolved.EnvOverride && providerLimit <= 0 {
				agentConfig.InferredMaxTokens = resolved.Default
			}
		}
	}
	if requestedProvider != "" {
		agentConfig.Provider = requestedProvider
	}
	if strings.TrimSpace(requestedModel) != "" {
		agentConfig.Model = strings.TrimSpace(requestedModel)
	}
	workspaceMode := resolveLocalChatWorkspaceMode(runtimeConfig)
	workspaceContextEnabled := workspaceMode != "" && !strings.EqualFold(workspaceMode, contextmgr.WorkspaceModeDisabled)
	allowedRoots := chatAllowedRoots(session)
	stream := session != nil && session.Stream
	var profileContext map[string]interface{}
	sessionReasoningEffort := ""
	if session != nil {
		profileContext = session.ProfileContext
		sessionReasoningEffort = session.ReasoningEffort
	}
	reasoningEffort := firstNonEmptyChatValue(requestedReasoningEffort, sessionReasoningEffort)
	runtimehost.ApplyAgentRequestOptions(agentConfig, stream, reasoningEffort)
	// tool_base_path is always set when a workspace root is known so preflight /
	// relative path resolution match toolkit SetBasePath even when workspace
	// context scanning remains disabled by default.
	if workspaceRoot != "" || len(allowedRoots) > 0 || len(profileContext) > 0 {
		if agentConfig.Options == nil {
			agentConfig.Options = make(map[string]interface{})
		}
		if workspaceRoot != "" && workspaceContextEnabled {
			agentConfig.Options["workspace_path"] = workspaceRoot
			agentConfig.Options["context_workspace_mode"] = workspaceMode
			agentConfig.Options["context_min_workspace_query_length"] = 4
		}
		if len(profileContext) > 0 {
			agentConfig.Options["profile_context"] = cloneSkillContextMap(profileContext)
		}
	}
	runtimehost.ApplyToolBasePathOption(agentConfig, workspaceRoot)
	runtimehost.ApplySessionRootOptions(agentConfig, allowedRoots, chatReadOnlyRoots(session))
	var knowledgeActivation *knowledge.Activation
	if session != nil {
		knowledgeActivation = session.Knowledge
	}
	applyLocalChatContextOptions(agentConfig, runtimeConfig, knowledgeActivation)
	runtimehost.ApplyDisableToolsOption(agentConfig, session != nil && session.DisableTools)
	if guidance := strings.TrimSpace(renderActiveGoalGuidance(session)); guidance != "" {
		if agentConfig.Options == nil {
			agentConfig.Options = make(map[string]interface{})
		}
		agentConfig.Options["active_goal_guidance"] = guidance
	}
	if session != nil && session.RetryConfig.DisableRetries {
		if agentConfig.Options == nil {
			agentConfig.Options = make(map[string]interface{})
		}
		agentConfig.Options[runtimellm.MetadataKeyDisableRetries] = true
	}

	apiAgent := agent.NewAgentWithLLM(agentConfig, host.ToolSurface, host.Bootstrap.LLMRuntime())
	if host != nil {
		apiAgent.SetParentCoordinator(host.ParentCoordinator)
	}
	// The automatic-memory runtime owns the v2 store created from runtime.yaml.
	// Bind that same store to the agent context manager so the read path does
	// not fall back to a separate default/off store and silently skip recall.
	if host.MemoryRuntime != nil && host.MemoryRuntime.Store != nil {
		if ctxMgr := apiAgent.GetContextManager(); ctxMgr != nil {
			ctxMgr.ProjectMemory = host.MemoryRuntime.Store
			// A compact is a bounded memory-refresh boundary: extract the
			// current session's durable receipts, then force consolidation with
			// a content watermark so the next build sees the new revision.
			ctxMgr.MemoryRefresh = memoryassembly.CompactMemoryRefresher{
				Runtime: host.MemoryRuntime,
			}
		}
	}
	apiAgent.SetBatchLifecycleProjector(localSubagentBatchLifecycleProjector(host))
	// P1-4/H12：并发上限透传（过去只透传 Routing，导致每个 background batch
	// 各自拿到默认 4 路窗口 → 实际并发 4×N）。每批上限 = agents.maxConcurrent
	//（默认 4，与调度器内建默认一致）；进程级上限 = agents.maxThreads（>0 时
	// 生效，全部 batch 共用同一 limiter）；背压默认关闭。
	agentsConfig := runtimecfg.DefaultAgentsConfig()
	if runtimeConfig != nil {
		agentsConfig = runtimecfg.NormalizeAgentsConfig(runtimeConfig.Agents)
	}
	var childSessionExecutor agent.SubagentChildSessionExecutor
	if host.ActorRegistry != nil {
		childSessionExecutor = host.ActorRegistry
	}
	scheduler := agent.NewSubagentScheduler(apiAgent, agent.SubagentSchedulerConfig{
		Routing:              localChatSubagentRoutingConfig(session),
		MaxConcurrent:        agentsConfig.MaxConcurrent,
		ChildSessionExecutor: childSessionExecutor,
		WriterArbiter:        host.subagentWriterArbiter(agentsConfig.SingleWriterEnforced()),
		GlobalLimiter:        host.subagentGlobalLimiter(agentsConfig.MaxThreads),
		MaxQueueDepth:        agentsConfig.MaxConcurrentQueueDepth,
		QueueTimeout:         time.Duration(agentsConfig.MaxConcurrentQueueTimeoutMs) * time.Millisecond,
		// 能力位（P1-1'）：现状已支持的请求位默认开；新能力位由 agents
		// 配置显式灰度（G4），未授予的请求在 spawn 准入即拒绝。
		Capabilities:          localSubagentCapabilities(agentsConfig),
		ForkMaxSnapshotTokens: agentsConfig.ForkMaxSnapshotTokens,
	})
	apiAgent.SetSubagentScheduler(scheduler)
	// iterate_goal（P2-2'）默认关，宿主显式开启才会进入工具面。
	apiAgent.SetIterateGoalEnabled(agentsConfig.IterateGoalEnabled)
	var batchCoordinator *agent.SubagentBatchCoordinator
	if host.SubagentBatches != nil {
		coordinator := agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{
			Store:              host.SubagentBatches,
			Scheduler:          scheduler,
			Emitter:            localSubagentBatchEmitter(host),
			LifecycleProjector: localSubagentBatchLifecycleProjector(host),
			// P0-1a/M1: task-level progress write-back is an explicit opt-in
			// (supervision.task_progress_interval, default 0 = no writes).
			TaskProgressInterval: host.supervisionConfig.WithDefaults().TaskProgressInterval,
			// Fork 快照数据源（P2-1'）：只有批次中确有 context=fork 任务时才会
			// 真正读取父会话；普通批次零额外成本。
			ParentHistoryFor: localSubagentParentHistory(host),
			// Live-slot ceiling (agents.maxThreads) across subagent_spawn and
			// subagent_spawn_batch: the batch path previously had only a concurrency
			// window, so it could accumulate unbounded idle children. The gate
			// counts registry children + non-terminal batch tasks.
			LiveSlotGate: subagentquota.NewWithOccupancyRefresher(
				host.AgentRegistryStore,
				host.SubagentBatches,
				agentsConfig.MaxThreads,
				runtimecfg.DefaultRuntimeConfig().Agents.MaxThreads,
				func(ctx context.Context, rootSessionID string) error {
					if host == nil || host.ActorRegistry == nil {
						return nil
					}
					return host.ActorRegistry.syncLocalExecutionOccupancyForRoot(ctx, host.AgentRegistryStore, rootSessionID)
				},
			),
		})
		if release, active := host.beginSubagentOperation(); active {
			if host.registerSubagentCoordinator(coordinator) {
				batchCoordinator = coordinator
				apiAgent.SetSubagentBatchCoordinator(coordinator)
				parentSessionID := ""
				if session != nil && session.RuntimeSession != nil && strings.TrimSpace(session.RuntimeSession.ID) != "" {
					if parentSessionID == "" {
						parentSessionID = strings.TrimSpace(session.RuntimeSession.ID)
					}
				}
				replayCtx, replayCancel := context.WithTimeout(context.Background(), 10*time.Second)
				// 终态重放只收敛 batch/child 状态；task report 由 outbox relay
				// 幂等发布，不在启动路径创建父 turn。
				localSubagentBatchStartupReplay(replayCtx, host, host.SubagentBatches, parentSessionID, 512)
				replayCancel()
			}
			release()
		}
	}
	checkpointConfig := runtimecfg.DefaultRuntimeConfig().Checkpoint
	if runtimeConfig != nil {
		checkpointConfig = runtimeConfig.Checkpoint
	}
	apiAgent.ApplyCheckpointConfig(
		checkpointConfig.Enabled,
		checkpointConfig.MaxFileBytes,
		agent.CheckpointStorageOptions{
			StoreMode:                checkpointConfig.StoreMode,
			ConversationSnapshot:     checkpointConfig.ConversationSnapshot,
			MaxDiffBytes:             checkpointConfig.MaxDiffBytes,
			MaxCheckpointsPerSession: checkpointConfig.MaxCheckpointsPerSession,
		},
	)
	runtimehost.ApplyAgentServices(apiAgent, runtimehost.AgentServiceSpec{
		BatchCoordinator: batchCoordinator,
		SkillRegistry:    host.Bootstrap.Registry(),
		EmbeddingRouter:  host.Bootstrap.EmbeddingRouter(),
		EventBus:         host.EventBus,
		TeamStore:        host.TeamStore,
	})
	if host.TeamStore != nil {
		broker := apiAgent.GetToolBroker()
		if broker == nil {
			broker = &toolbroker.Broker{}
			apiAgent.SetToolBroker(broker)
		}
		if broker.SessionContextStore == nil {
			broker.SessionContextStore = toolbrokersessionctx.New(host.SessionStore)
		}
		broker.AgentSessions = host.ActorRegistry
		broker.ExecutionSupervisor = host.getLocalExecutionSupervisor()
		broker.TeamStore = host.TeamStore
		broker.TeamTerminalReporter = host.reportTerminalTeamMailbox
		broker.TeamClaims = host.TeamClaims
		broker.TeamDispatcher = host.ActorRegistry
		broker.TeamPlanProposer = &localTeamPlanProposer{host: host}
		broker.TeamLifecycleChanged = host.syncTeamLifecycleLoops
		// A Team Run started from this turn is a required task of that turn:
		// the parent may not finalize until the Team's terminal mailbox report
		// has been consumed.
		broker.RequiredTaskRegistrar = func(ctx context.Context, parentSessionID, turnID, taskID string) error {
			if host.AgentMailbox == nil {
				return nil
			}
			registrar, ok := host.AgentMailbox.(agentmailbox.RequiredTaskStore)
			if !ok || registrar == nil {
				return nil
			}
			return registrar.RegisterRequiredTask(ctx, parentSessionID, turnID, taskID)
		}
		if host.Orchestrator != nil {
			broker.TeamPlanner = host.Orchestrator.LeadPlanner
			broker.TeamEvents = host.Orchestrator.Events
		}
	}
	if apiAgent.GetToolBroker() == nil && host.ActorRegistry != nil {
		apiAgent.SetToolBroker(&toolbroker.Broker{
			AgentSessions:       host.ActorRegistry,
			SessionContextStore: toolbrokersessionctx.New(host.SessionStore),
			ExecutionSupervisor: host.getLocalExecutionSupervisor(),
		})
	} else if broker := apiAgent.GetToolBroker(); broker != nil && broker.AgentSessions == nil && host.ActorRegistry != nil {
		broker.AgentSessions = host.ActorRegistry
		broker.ExecutionSupervisor = host.getLocalExecutionSupervisor()
	}
	if broker := apiAgent.GetToolBroker(); broker != nil && broker.SessionContextStore == nil {
		broker.SessionContextStore = toolbrokersessionctx.New(host.SessionStore)
	}
	if broker := apiAgent.GetToolBroker(); broker != nil && broker.Supervision == nil {
		broker.Supervision = newLocalAgentResultReader(host)
	}
	// team_wait resolves its window inside the broker, so the broker must read
	// the same live policy the local subagent_wait/subagent_events paths use
	// (P2-11 目标：任何路径的等待时长都落在 [minWaitTimeoutMs, maxWaitTimeoutMs]).
	if broker := apiAgent.GetToolBroker(); broker != nil && host.ActorRegistry != nil {
		broker.WaitTimeoutPolicy = host.ActorRegistry.localWaitTimeoutPolicy
	}
	if host.Background != nil {
		broker := apiAgent.GetToolBroker()
		if broker == nil {
			broker = &toolbroker.Broker{}
			apiAgent.SetToolBroker(broker)
		}
		if broker.SessionContextStore == nil && host.SessionStore != nil {
			broker.SessionContextStore = toolbrokersessionctx.New(host.SessionStore)
		}
		broker.Background = host.Background
	}
	if host.Schedule != nil {
		broker := apiAgent.GetToolBroker()
		if broker == nil {
			broker = &toolbroker.Broker{}
			apiAgent.SetToolBroker(broker)
		}
		broker.Schedule = host.Schedule
	}
	if toolPolicy := buildLocalChatToolPolicy(session, host.ToolSurface, apiAgent.GetToolBroker(), agentsConfig.IterateGoalEnabled); toolPolicy != nil {
		// Mirror the toolkit base path (SetBasePath(config.Workspace.Root)) for the
		// static policy: when the run context carries no workspace root, relative
		// path arguments still have to be validated against the file the executor
		// will touch instead of the server process working directory.
		runtimeWorkspaceRoot := ""
		if runtimeConfig != nil {
			runtimeWorkspaceRoot = runtimeConfig.Workspace.Root
		}
		toolPolicy.SetPathAnchorRoot(runtimeWorkspaceRoot)
		apiAgent.SetToolExecutionPolicy(toolPolicy)
	}
	// Product permission overlay rules on the actor permission engine.
	applyChatPermissionsOverlayToAgent(apiAgent, session)
	var baseHooks []runtimehooks.HookConfig
	if runtimeConfig != nil {
		baseHooks = runtimeConfig.Hooks
	}
	if mergedHooks := mergeActivePluginHooksForRoot(baseHooks, workspaceRoot, sessionProjectScopeAllowed(session)); len(mergedHooks) > 0 {
		apiAgent.SetHookManager(runtimehooks.NewManager(mergedHooks))
	}

	return apiAgent
}

func localChatPrepareRunHook(apiAgent *agent.Agent, session *ChatSession, workspaceRoot string, isBaseSession bool, surface runtimeskill.MCPManager) func(context.Context, *runtimechat.Session, bool) error {
	if apiAgent == nil || session == nil || !isBaseSession {
		return nil
	}
	return func(ctx context.Context, runtimeSession *runtimechat.Session, resume bool) error {
		// turn 边界：合成 allowlist 是 agent 构建期的工具面快照，MCP 服务器
		// （客户端下发 / 本地配置链）总在会话引导之后才握手完成，迟到的工具
		// 会被 AllowToolInfo 拒绝，从而既进不了模型工具面、也无法触发冻结面
		// 重建。在副本上同步再发布，避免与 /memory status 并发读写同一张表。
		policy := apiAgent.GetToolExecutionPolicy().Clone()
		if added := syncLocalChatToolPolicyAllowlist(session, surface, apiAgent.GetToolBroker(), policy); len(added) > 0 {
			apiAgent.SetToolExecutionPolicy(policy)
			logpkg.Infof("AICLI tool policy allowlist synced with live tool surface: +%d (%s)",
				len(added), strings.Join(added, ", "))
		}
		ensureChatSystemPromptMessage(session)
		if cfg := apiAgent.GetConfig(); cfg != nil {
			// Provider prompt caching requires the outbound instruction head
			// (messages[0]) to stay byte-identical for the whole session.
			// Compose it once and freeze it on the session: re-deriving it here
			// on every run would silently rewrite the cached prefix whenever a
			// later run resolves the workspace root (or any other compose input)
			// differently from session start. Session-scoped changes belong in
			// turn-context form (e.g. active_goal_guidance below), never in the
			// frozen instruction head.
			cfg.SystemPrompt = composeLocalChatSystemPrompt(session, runtimeSession, workspaceRoot)
			if cfg.Options == nil {
				cfg.Options = make(map[string]interface{})
			}
			// Children inherit only the surface-independent head. Guidance
			// sections describe the parent's tool surface and must be rendered
			// again by the child from its own resolved policy.
			cfg.Options[agent.ChildPromptHeadOption] = buildLocalChatSystemPromptHead(session, workspaceRoot)
			if guidance := strings.TrimSpace(renderActiveGoalGuidance(session)); guidance != "" {
				cfg.Options["active_goal_guidance"] = guidance
			} else {
				delete(cfg.Options, "active_goal_guidance")
			}
			// §4.5：每轮同步会话准入的外部目录，/add-dir 无需重建 actor 即生效。
			if roots := chatAllowedRoots(session); len(roots) > 0 {
				cfg.Options["allowed_roots"] = roots
			} else {
				delete(cfg.Options, "allowed_roots")
			}
			// F5：只读外部根与 allowed_roots 同口径每轮同步，worktree 子代理
			// 读主仓库不再逐次审批（写路径仍受门控）。
			if roots := chatReadOnlyRoots(session); len(roots) > 0 {
				cfg.Options["read_only_roots"] = roots
			} else {
				delete(cfg.Options, "read_only_roots")
			}
		}
		// Plan mode may recreate/mutate the engine; re-apply product overlay after it.
		applyChatPlanModeToAgent(apiAgent, session, runtimeSession)
		applyChatPermissionsOverlayToAgent(apiAgent, session)
		// External-directory admission memory is installed by SessionActor
		// after PrepareRun, for both base and child sessions. Do not capture
		// the CLI base session in an engine callback shared with child setup.
		return nil
	}
}

// frozenChatSystemPromptContext returns the durable session context map used to
// anchor the frozen outbound system prompt, initializing it when missing.
//
// A non-nil runtimeSession is owned by the caller (the actor's own session), so
// it can be used directly. The ChatSession fallback would hand back the shared
// CLI copy's map, which must only be touched under ChatSession.runtimeContextMapMu
// — callers use loadFrozenChatSystemPrompt/storeFrozenChatSystemPrompt, which
// take the lock for that path (see chat_runtime_context_map.go).
func frozenChatSystemPromptContext(runtimeSession *runtimechat.Session, session *ChatSession) map[string]interface{} {
	if runtimeSession != nil {
		if runtimeSession.Metadata.Context == nil {
			runtimeSession.Metadata.Context = make(map[string]interface{})
		}
		return runtimeSession.Metadata.Context
	}
	return nil
}

// loadFrozenChatSystemPrompt returns the session-frozen outbound system prompt
// anchored by the first prepare run, or "" when the session has not anchored
// one yet.
func loadFrozenChatSystemPrompt(runtimeSession *runtimechat.Session, session *ChatSession) string {
	if runtimeSession != nil {
		ctx := frozenChatSystemPromptContext(runtimeSession, session)
		if !sessionmeta.SystemPromptContractCurrent(ctx) {
			sessionmeta.Delete(ctx, sessionmeta.SystemPromptFrozen)
			sessionmeta.Delete(ctx, sessionmeta.SystemPromptContractVersion)
			return ""
		}
		return strings.TrimSpace(sessionmeta.String(ctx, sessionmeta.SystemPromptFrozen))
	}
	if !strings.EqualFold(
		strings.TrimSpace(chatRuntimeContextString(session, sessionmeta.SystemPromptContractVersion)),
		sessionmeta.CurrentSystemPromptContractVersion,
	) {
		withRuntimeContextWrite(session, func(ctx map[string]interface{}) {
			sessionmeta.Delete(ctx, sessionmeta.SystemPromptFrozen)
			sessionmeta.Delete(ctx, sessionmeta.SystemPromptContractVersion)
		})
		return ""
	}
	return chatRuntimeContextString(session, sessionmeta.SystemPromptFrozen)
}

// storeFrozenChatSystemPrompt anchors the composed outbound system prompt for
// the life of the session so later prepare runs reuse the identical head and
// never invalidate the provider prompt cache mid-session.
func storeFrozenChatSystemPrompt(runtimeSession *runtimechat.Session, session *ChatSession, composed string) {
	if runtimeSession != nil {
		ctx := frozenChatSystemPromptContext(runtimeSession, session)
		sessionmeta.Set(ctx, sessionmeta.SystemPromptFrozen, strings.TrimSpace(composed))
		sessionmeta.Set(ctx, sessionmeta.SystemPromptContractVersion, sessionmeta.CurrentSystemPromptContractVersion)
		return
	}
	withRuntimeContextWrite(session, func(ctx map[string]interface{}) {
		sessionmeta.Set(ctx, sessionmeta.SystemPromptFrozen, strings.TrimSpace(composed))
		sessionmeta.Set(ctx, sessionmeta.SystemPromptContractVersion, sessionmeta.CurrentSystemPromptContractVersion)
	})
}

// applyChatPlanModeToAgent configures the permission engine for active plan mode.
func applyChatPlanModeToAgent(apiAgent *agent.Agent, session *ChatSession, runtimeSession *runtimechat.Session) {
	if apiAgent == nil {
		return
	}
	engine := apiAgent.GetPermissionEngine()
	if engine == nil {
		engine = agent.NewPermissionEngine()
		apiAgent.SetPermissionEngine(engine)
	}
	runtimepolicy.EnsurePlanWriteAllowPaths(engine)

	state := planmode.State{Status: planmode.StatusInactive}
	if runtimeSession != nil {
		state = planmode.Load(runtimeSession)
	} else if session != nil {
		state = loadChatPlanMode(session)
	}
	if planmode.IsActive(state) {
		planmode.ApplyToEngine(engine, state)
		return
	}

	// Reconcile the live engine on every run, including the transition out of
	// plan mode.  Previously this function only forced ModePlan on entry and
	// left the engine untouched on exit, so the durable/session state could say
	// default or accept_edits while the next model turn was still evaluated as
	// plan.
	modeText := planmode.EffectivePermissionMode(state)
	if state.Status == planmode.StatusExited {
		modeText = planmode.ResumeModeAfterExit(state)
	}
	if session != nil {
		if permissionMode := chatSessionPermissionMode(session); strings.TrimSpace(string(permissionMode)) != "" {
			modeText = string(permissionMode)
		}
	}
	mode, err := parseChatPermissionMode(modeText, false)
	if err != nil {
		mode = runtimepolicy.ModeDefault
	}
	engine.Mode = mode
}

func resolveLocalChatWorkspaceMode(runtimeConfig *runtimecfg.RuntimeConfig) string {
	if runtimeConfig == nil {
		return ""
	}
	if mode := strings.TrimSpace(runtimeConfig.Context.WorkspaceMode); mode != "" {
		return strings.ToLower(mode)
	}
	if mode := strings.TrimSpace(runtimeConfig.Workspace.Mode); mode != "" {
		return strings.ToLower(mode)
	}
	if runtimeConfig.Workspace.Enabled {
		return contextmgr.WorkspaceModeSignals
	}
	return ""
}

// composeLocalChatSystemPrompt returns the outbound instruction head for the
// session.
//
// Provider prompt caching requires messages[0] to stay byte-identical for the
// whole session, so the composed head is anchored on first compose and reused
// afterwards. The anchor lives here rather than at the call sites because the
// head has more than one caller (agent construction and the per-run prepare
// hook); freezing only the prepare hook left agent construction free to emit a
// differently-composed head, which is exactly how a later workspace-root
// resolution rewrote the cached prefix mid-session.
//
// runtimeSession, when non-nil, is the durable session handed to the prepare
// hook; it is preferred over session.RuntimeSession for anchoring so the
// prepared head and the anchored head never diverge.
func composeLocalChatSystemPrompt(session *ChatSession, runtimeSession *runtimechat.Session, workspaceRoot string) string {
	if frozen := loadFrozenChatSystemPrompt(runtimeSession, session); frozen != "" {
		return frozen
	}
	composed := buildLocalChatSystemPrompt(session, workspaceRoot)
	storeFrozenChatSystemPrompt(runtimeSession, session, composed)
	return composed
}

// buildLocalChatSystemPrompt performs one unfrozen composition pass. Callers
// must go through composeLocalChatSystemPrompt so the session keeps a single
// stable instruction head.
func buildLocalChatSystemPrompt(session *ChatSession, workspaceRoot string) string {
	// The workspace-identity paragraph must be anchored on the session's
	// authoritative, once-frozen WorkspaceAnchor (resolved at session identity
	// creation / restore), NOT on the workspaceRoot argument passed per call.
	// The argument can flip from "" to a non-empty path across turns (e.g. a
	// late-resolved runtime workspace root), and injecting it only then would
	// append a brand-new paragraph to the cached system prefix mid-session and
	// force a prompt-cache epoch break (observed: parent epoch reset 3 -> 1 at
	// the turn where "Current workspace root" first appeared). Using the frozen
	// anchor keeps the outbound head byte-identical for the whole session and
	// honors the no-difference provider-switching contract: provider-agnostic
	// content stays shared and only the wire format differs.
	workspaceAnchor := strings.TrimSpace(workspaceRoot)
	if workspaceAnchor == "" && session != nil {
		workspaceAnchor = strings.TrimSpace(session.WorkspaceAnchor)
	}
	if workspaceAnchor == "" {
		if cwd, err := os.Getwd(); err == nil {
			workspaceAnchor = strings.TrimSpace(cwd)
		}
	}
	promptCWD := workspaceAnchor
	base := strings.TrimSpace(composeChatSystemPromptWithGuidanceForCWD(session, promptCWD))

	lines := []string{}
	if base != "" {
		lines = append(lines, base)
	}
	if workspaceAnchor != "" {
		lines = append(lines,
			fmt.Sprintf("Current workspace root: %s", workspaceAnchor),
			"Interpret \"当前目录\", \".\", and relative paths as relative to the current workspace root unless the user explicitly says otherwise.",
			"If the user asks to inspect or search the current workspace, do that directly instead of asking which current directory they mean.",
			"When planning file or directory work, only use paths that you directly confirmed from tool output in the current workspace. Do not invent sibling directories or extrapolate missing paths from naming patterns.",
			"Team collaboration tools such as team_task_spec, team_task_context, team_send, team_mailbox, and team_task_report require an active Team Run. Ordinary subagent_spawn children only support completion_requirement=none; use team_run_create + team_run_start or a Team assignment when a structured complete_task outcome is required.",
			"When calling team tools, leave teammate session_id unset unless you truly need a fixed explicit session. Never use session_id=\"current\" for teammates.",
			"For simple single-command checks such as `git status`, inspect them directly in the parent session; do not spawn a child agent unless the user explicitly asks for subagents or the task benefits from parallel delegation.",
			"When the user explicitly requests a trusted bounded child agent task that must run local tools, pass subagent_spawn permission_mode=\"bypass_permissions\" only if the task is safe and scoped; otherwise keep the default approval behavior and expect the child may wait for approval.",
			"If a subagent_spawn child reaches waiting_approval, inspect pending_approval_id or the approval_requested event and call subagent_approve with allow=true or allow=false; do not repeatedly wait, poll, rerun the same tool in the parent, or start a fallback agent for that approval.",
			"team_run_create only creates an inert draft and returns preflight findings; it does not start work. team_run_start requires explicit user approval and starts the Run from that draft.",
			"After team_run_start returns, inspect the receipt status and use team_wait with the returned team_id to observe persisted state/events; continue with its next_cursor, and distinguish Team terminal state from summary readiness. Do not claim work is underway unless persisted Runtime state/events confirm it.",
			"Do not use subagent_wait or subagent_events for Team Run teammates; those tools are only for subagent_spawn children.",
		)
	}
	return strings.Join(lines, "\n\n")
}

// buildLocalChatSystemPromptHead returns the subset a child may inherit:
// profile + environment + workspace identity. Team/subagent collaboration
// lines and every guidance section are intentionally excluded because they
// describe the parent's surface.
func buildLocalChatSystemPromptHead(session *ChatSession, workspaceRoot string) string {
	// Same anchoring contract as buildLocalChatSystemPrompt: derive the
	// workspace-identity paragraph from the frozen session WorkspaceAnchor (or
	// cwd fallback) rather than the per-call workspaceRoot argument, so a
	// late-resolved root never rewrites the child head mid-session.
	workspaceAnchor := strings.TrimSpace(workspaceRoot)
	if workspaceAnchor == "" && session != nil {
		workspaceAnchor = strings.TrimSpace(session.WorkspaceAnchor)
	}
	if workspaceAnchor == "" {
		if cwd, err := os.Getwd(); err == nil {
			workspaceAnchor = strings.TrimSpace(cwd)
		}
	}
	promptCWD := workspaceAnchor
	base := strings.TrimSpace(composeChatSystemPromptHeadForCWD(session, promptCWD))

	lines := []string{}
	if base != "" {
		lines = append(lines, base)
	}
	if workspaceAnchor != "" {
		lines = append(lines,
			fmt.Sprintf("Current workspace root: %s", workspaceAnchor),
			"Interpret \"当前目录\", \".\", and relative paths as relative to the current workspace root unless the user explicitly says otherwise.",
			"If the user asks to inspect or search the current workspace, do that directly instead of asking which current directory they mean.",
			"When planning file or directory work, only use paths that you directly confirmed from tool output in the current workspace. Do not invent sibling directories or extrapolate missing paths from naming patterns.",
		)
	}
	return strings.Join(lines, "\n\n")
}

func buildLocalChatToolPolicy(session *ChatSession, toolSurface runtimeskill.MCPManager, broker *toolbroker.Broker, iterateGoalEnabled bool) *runtimepolicy.ToolExecutionPolicy {
	if session == nil {
		return nil
	}
	policy := session.ToolPolicy.Clone()
	if policy == nil {
		switch {
		case session.DisableTools:
			policy = runtimepolicy.NewToolExecutionPolicy([]string{}, false)
		case toolSurface != nil || broker != nil:
			var allowedTools []string
			if toolSurface != nil {
				allowedTools = runtimeToolNames(toolSurface.ListTools())
			}
			// skill 函数不进常驻工具面（ListTools），但必须进入合成 allowlist：
			// 它们由函数目录按 exposure/pin 决定是否暴露，授权面只需覆盖执行。
			allowedTools = append(allowedTools, sessionSkillFunctionNames(session)...)
			allowedTools = append(allowedTools, brokerToolNames(broker.Definitions())...)
			// The scheduler contributes a runtime-owned tool outside the MCP and
			// broker catalogs, so include it in the synthesized default policy.
			// Explicit profile/permissions allowlists are intentionally not widened.
			allowedTools = append(allowedTools, agent.SpawnSubagentsToolName)
			// iterate_goal（P2-2'）同为调度器贡献的运行时工具，但只在部署
			// 显式开启时才补入：未开启时它根本不进模型工具面，无需扩宽执行
			// 授权面（最小授权原则，与上面 subagent_spawn_batch 的恒开语义区分）。
			if iterateGoalEnabled {
				allowedTools = append(allowedTools, agent.IterateGoalToolName)
			}
			if allowedTools == nil {
				allowedTools = []string{}
			}
			policy = runtimepolicy.NewToolExecutionPolicy(allowedTools, false)
			// When policy was synthesized from tool surface (no profile policy),
			// still apply product allow/deny hard gates from the overlay.
			policy = runtimepolicy.ApplyPermissionsOverlayToPolicy(policy, session.PermissionsOverlay)
		}
	}
	if session.DisableTools {
		if policy == nil {
			policy = runtimepolicy.NewToolExecutionPolicy([]string{}, false)
		}
		policy.AllowlistEnabled = true
		policy.AllowedTools = map[string]bool{}
	}
	// 结果契约依赖闭包（见 internal/toolsurface/dependency.go）：
	// `--allow-tool shell` 会让模型拿到 promoted job 引用，但 shell 从不"调用"
	// job_output——不补入的话工具面就是断链的。补入结果走 ContractualTools
	// 授权路径，deny 恒优先、空 allowlist 不重启、子代理继承三条不变量自动成立。
	if summary := applyLocalToolSurfaceDependencies(policy); summary.HasChanges() {
		// 只在实际偏离用户 allowlist 时输出一行，避免正常会话被噪声淹没。
		logpkg.Infof("tool surface dependency resolved: %s", summary.String())
	}
	return policy
}

// applyLocalToolSurfaceDependencies 在本地策略上闭合结果契约依赖。
//
// 只在 allowlist 生效时才有意义：AllowlistEnabled 为 false 表示"全部允许"，
// job_output 本来就可调用，无需补入（补入反而会让契约集合虚胖）。
//
// 失败策略与 remote 不同，这是有意的：
//   - remote 是"构建一个工具面"，失败就拒绝构建（见 remotetools/registry.go）；
//   - local 这里是"修饰一个已存在的会话策略"，函数没有 error 通道，而整面
//     清空对用户过于粗暴。因此改为**逐个撤掉断链的生产者**并留下明确日志：
//     宁可暂时没有 shell，也不给模型一个"能起 job 但读不到结果"的工具。
//
// 撤生产者后必须重新解析：撤掉 shell 可能连带让 job_output 失去来源，也可能
// 让另一个生产者（job_start）暴露同样的缺口，所以循环到稳定为止。
func applyLocalToolSurfaceDependencies(policy *runtimepolicy.ToolExecutionPolicy) localToolSurfaceSummary {
	var summary localToolSurfaceSummary
	if policy == nil || !policy.AllowlistEnabled {
		return summary
	}
	const maxPasses = 4
	for pass := 0; pass < maxPasses; pass++ {
		// Base 必须包含已在面上的契约工具，否则每轮都会把已授予的 companion
		// 当成"新补入"，摘要重复且闭包不幂等。契约工具确实在生效面上，把它
		// 们算进 Base 与真实工具面一致。
		base := exactAllowlistNames(policy.AllowedTools)
		base = append(base, exactAllowlistNames(policy.ContractualTools)...)
		resolution := toolsurface.ResolveDependencies(toolsurface.SurfaceResolutionInput{
			Base:     base,
			Denied:   exactAllowlistNames(policy.DeniedTools),
			ReadOnly: policy.ReadOnly,
		})
		if len(resolution.BrokenProducers) == 0 {
			grants := make([]string, 0, len(resolution.AutoExposed))
			for _, name := range resolution.AutoExposed {
				// 已经被 allowlist（含通配）放行的不必再进契约集合。
				if policy.AllowsTool(name) {
					continue
				}
				grants = append(grants, name)
			}
			if len(grants) > 0 {
				policy.GrantConditionalContractualTools(grants...)
				summary.Granted = append(summary.Granted, grants...)
			}
			for _, warning := range resolution.Warnings {
				summary.Warnings = append(summary.Warnings, warning)
				logpkg.Warnf("tool surface dependency: %s", warning)
			}
			return summary
		}
		for _, producer := range resolution.BrokenProducers {
			summary.Withdrawn = append(summary.Withdrawn, producer)
			for _, err := range resolution.Errors {
				summary.Errors = append(summary.Errors, err.Error())
			}
			removeAllowedTool(policy, producer)
		}
	}
	return summary
}

// localToolSurfaceSummary 是一次本地依赖闭合的可观测结果。
//
// 之所以要把它返回出去而不是只打日志：这三类变化都会让"用户的 allowlist"与
// "实际生效工具面"不一致，属于必须可解释的差异。
//   - Granted：因依赖被补入的只读 companion（例如 job_output）；
//   - Withdrawn：因必需依赖无法满足而被撤下的生产者（例如 deny 了 job_output 的 shell）；
//   - Warnings/Errors：recommended 缺失与失败原因。
type localToolSurfaceSummary struct {
	Granted   []string
	Withdrawn []string
	Warnings  []string
	Errors    []string
}

// HasChanges 报告工具面是否偏离了用户的原始 allowlist。
func (s localToolSurfaceSummary) HasChanges() bool {
	return len(s.Granted) > 0 || len(s.Withdrawn) > 0
}

// String 生成一行可读摘要，供启动日志与诊断使用。
func (s localToolSurfaceSummary) String() string {
	parts := make([]string, 0, 2)
	if len(s.Granted) > 0 {
		sort.Strings(s.Granted)
		parts = append(parts, "auto-exposed "+strings.Join(s.Granted, ", "))
	}
	if len(s.Withdrawn) > 0 {
		sort.Strings(s.Withdrawn)
		parts = append(parts, "withdrawn "+strings.Join(s.Withdrawn, ", "))
	}
	return strings.Join(parts, "; ")
}

// exactAllowlistNames 返回名单里的精确名字（丢掉通配模式）。
//
// 通配项无法枚举成具体工具，交给 policy.AllowsTool / DeniesTool 在授权判定时
// 处理；依赖闭包只对确定性名字做推断。
func exactAllowlistNames(set map[string]bool) []string {
	if len(set) == 0 {
		return nil
	}
	names := make([]string, 0, len(set))
	for name, ok := range set {
		if !ok || name == "" {
			continue
		}
		if strings.ContainsAny(name, "*?") {
			continue
		}
		names = append(names, name)
	}
	return names
}

// removeAllowedTool 从 allowlist 中撤掉某工具及其别名拼写。
func removeAllowedTool(policy *runtimepolicy.ToolExecutionPolicy, name string) {
	if policy == nil || policy.AllowedTools == nil {
		return
	}
	canonical := toolregistry.Canonical(name)
	for key := range policy.AllowedTools {
		if key == name || (canonical != "" && toolregistry.Canonical(key) == canonical) {
			delete(policy.AllowedTools, key)
		}
	}
}

// applyLocalChatToolObservation 接线知识层工具观察链（TUI 与 ACP 共用，
// ACP 见 agent_stdio.attachSessionKnowledge）：
//   - Phase 1 shadow 拦截（ADR-0003）：grep/view 的实际输出喂给 ShadowObserver，
//     旁路写入 exploration_attribution（与 token_usage_history 同一账本 DB）；
//   - Phase 2 W2 探索记忆采集：同一份观察交给 ExplorationRecorder 写入
//     exploration_*（异步、有界、失败不冒泡）。
//
// W6：source 是宿主判定的观察来源（主会话 / 可写子代理 / 只读子代理 /
// 只读会话），taskID 是任务作用域（可空）。只读来源的观察不写 exploration
// memory；shadow 归因面不受门禁影响（观测/度量，不是探索记忆）。
//
// 知识层 off / 账本未启用 / reader 角色时对应组件为 nil——hook 保持 nil 或
// 内部 no-op，agent loop 与无知识层逐字节一致。
func applyLocalChatToolObservation(config *agent.LoopReActConfig, session *ChatSession, host *localChatRuntimeHost, source knowledge.ObservationSource, taskID string) {
	if config == nil || session == nil || host == nil {
		return
	}
	observer := knowledge.ShadowObserverFor(session.Knowledge, ledgerAttributionSink(host.ledgerSvc))
	recorder := session.Knowledge.Recorder()
	if observer == nil && recorder == nil {
		return
	}
	config.OnToolObserved = func(ctx context.Context, sessionID string, call runtimetypes.ToolCall, output string, toolErr string) {
		observed := knowledge.ObservedCall{
			SessionID: sessionID,
			TaskID:    taskID,
			Tool:      call.Name,
			Args:      call.Args,
			Output:    output,
			Err:       toolErr,
			Source:    source,
		}
		if observer != nil {
			if _, err := observer.Observe(ctx, observed); err != nil {
				logpkg.Debugf("knowledge: shadow observe %s failed: %v", call.Name, err)
			}
		}
		// nil-safe：recorder 为 nil（off / reader）时零写入。
		recorder.Record(ctx, observed)
	}
}

// localChatObservationTaskID 解析观察的任务作用域（W6）：只认会话里已存在的
// 团队任务锚点（active_team_task_id），不编造任务语义；无锚点时回退 session
// 级工作集（task_id 为空，W1 的 DTO 允许该回退）。
func localChatObservationTaskID(session *ChatSession) string {
	return chatRuntimeContextString(session, chatRuntimeContextActiveTaskID)
}

// ledgerAttributionSink 把本地账本服务折叠成 exploration_attribution 落库口；
// 账本未启用（服务为 nil）时返回 nil，观察器随之整体 no-op。
func ledgerAttributionSink(svc *usageledger.Service) knowledge.AttributionSink {
	if svc == nil {
		return nil
	}
	store := svc.Store()
	if store == nil {
		return nil
	}
	return store
}

func buildLocalChatLoopConfig(runtimeConfig *runtimecfg.RuntimeConfig, session *ChatSession, requestedReasoningEffort ...string) *agent.LoopReActConfig {
	requested := ""
	if len(requestedReasoningEffort) > 0 {
		requested = requestedReasoningEffort[0]
	}
	fallback := ""
	budget := 0
	// PR-4 §6.4（主 chat 接线）：--budget-tokens → ChatSession.TurnBudgetTokens →
	// LoopReActConfig.TurnBudgetTokens；调用方显式的 loopRunOptions.BudgetTokens
	// 仍优先（子代理/团队按任务预算），此值只作为缺省。
	if session != nil {
		fallback = session.ReasoningEffort
		budget = session.TurnBudgetTokens
	}
	return runtimehost.BuildLoopReActConfig(runtimehost.LoopConfigSpec{
		RuntimeConfig:            runtimeConfig,
		RequestedReasoningEffort: requested,
		FallbackReasoningEffort:  fallback,
		TurnBudgetTokens:         budget,
	})
}

// applyLocalChatCompletionRequirement sets LoopReActConfig.CompletionRequirement from,
// in order: explicit child session context, ProfileAgent agentdef, agent_type agentdef.
// Empty remains none; RunMeta still overrides at cloneLoopConfigForRun time.
func applyLocalChatCompletionRequirement(config *agent.LoopReActConfig, session *ChatSession, agentType, explicitRequirement, workspaceRoot string) {
	if config == nil {
		return
	}
	requirement := strings.TrimSpace(explicitRequirement)
	if requirement == "" && session != nil {
		if profileAgent := strings.TrimSpace(session.ProfileAgent); profileAgent != "" {
			requirement = resolveLocalAgentdefCompletionRequirement(profileAgent, session.ProfileRoot, workspaceRoot)
		}
	}
	if requirement == "" {
		if agentType = strings.TrimSpace(agentType); agentType != "" {
			profileRoot := ""
			if session != nil {
				profileRoot = session.ProfileRoot
			}
			requirement = resolveLocalAgentdefCompletionRequirement(agentType, profileRoot, workspaceRoot)
		}
	}
	config.CompletionRequirement = agent.NormalizeCompletionRequirement(requirement)
}

func resolveLocalAgentdefCompletionRequirement(agentName, profileRoot, projectRoot string) string {
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		return ""
	}
	def, err := agentdef.Resolve(agentName, agentdefDiscoverOptions(
		strings.TrimSpace(projectRoot),
		strings.TrimSpace(profileRoot),
		nil,
	))
	if err != nil || def == nil {
		return ""
	}
	return string(def.CompletionRequirement)
}

func localChatSubagentRoutingConfig(session *ChatSession) *config.AICLISubagentRoutingConfig {
	if session == nil || session.Config == nil || session.Config.AICLI == nil {
		return nil
	}
	override := chatSessionRoutingOverride(session)
	// 无配置节且无会话覆盖时保持历史快路径（不读工作区偏好）。
	if session.Config.AICLI.Subagents == nil && !(override != nil && override.HasSubAgentFields()) {
		return nil
	}
	// §4.2：读取链固定为 session > workspace > config（经统一解析器）。
	// 零覆盖时解析器返回配置层同一指针，行为与历史完全一致。
	res := config.ResolveSubagentRouting(session.Config, override, chatRoutingWorkspacePreferences(session), nil)
	return res.EffectiveSub
}

// localChatWorkspaceRoutingPreferences 读取当前工作区偏好文件的 routing 子树
// （方案 §3.3）。会话层覆盖（§3.4）在 P1/P2 接入 TUI 写入路径后进入解析器；
// 在此之前工作区层与配置层已按 §4.1 阶梯生效。
func localChatWorkspaceRoutingPreferences() *config.AICLIWorkspaceRoutingPreferences {
	prefs, err := config.LoadWorkspaceRoutingPreferences()
	if err != nil || prefs == nil || !prefs.HasRoutingFields() {
		return nil
	}
	return prefs
}

// resolveLocalChatMainAgentRouting 走统一解析器（§4.1/§4.2）：配置 → 工作区
// → 会话 → 请求逐字段合并；零覆盖时返回配置层同一指针（M8/REG 前提）。
func resolveLocalChatMainAgentRouting(session *ChatSession) *config.AICLIMainAgentRoutingConfig {
	if session == nil || session.Config == nil {
		return nil
	}
	res := config.ResolveMainAgentRouting(session.Config, chatSessionRoutingOverride(session), chatRoutingWorkspacePreferences(session), nil)
	if res.Effective == nil || !res.Effective.Enabled {
		return nil
	}
	return res.Effective
}

// localChatMainAgentRoutingConfig 返回主 Agent 动态路由配置
// （aicli.main_agent.routing）。与子 Agent 路由是两个独立配置节：任一方的开关都
// 不改变另一方（§6.3 配置隔离）。enabled=false 视为未配置，宿主不接线。
func localChatMainAgentRoutingConfig(session *ChatSession) *config.AICLIMainAgentRoutingConfig {
	if session == nil || session.Config == nil {
		return nil
	}
	routing := config.EffectiveMainAgentRoutingConfig(session.Config)
	if routing == nil || !routing.Enabled {
		return nil
	}
	return routing
}

// applyLocalChatMainAgentRouting 把主 Agent 路由接到**主会话**的 loop 配置上
// （§6.1 宿主接线）。子会话不接：子 Agent 走 aicli.subagents.routing（scheduler
// 侧），主 Agent 的开关不得改变子 Agent 行为（§6.3 配置隔离）。
func applyLocalChatMainAgentRouting(loopConfig *agent.LoopReActConfig, session *ChatSession, isBaseSession bool) {
	if loopConfig == nil || !isBaseSession {
		return
	}
	loopConfig.MainAgentRouting = resolveLocalChatMainAgentRouting(session)
}

func localChatTeamRoutingConfig(session *ChatSession) *config.AICLISubagentRoutingConfig {
	if session == nil {
		return nil
	}
	return config.EffectiveTeamRoutingConfig(session.Config)
}

func applyLocalChatContextOptions(agentConfig *agent.Config, runtimeConfig *runtimecfg.RuntimeConfig, activation *knowledge.Activation) {
	runtimehost.ApplyContextOptions(agentConfig, runtimeConfig, activation)
}

func applyLocalChatMemoryOptions(agentConfig *agent.Config, runtimeConfig *runtimecfg.RuntimeConfig) {
	if agentConfig == nil || runtimeConfig == nil {
		return
	}
	mode := strings.ToLower(strings.TrimSpace(runtimeConfig.Memory.Mode))
	if mode == "" || mode == "off" {
		return
	}
	if agentConfig.Options == nil {
		agentConfig.Options = make(map[string]interface{})
	}
	runtimehost.ApplyMemoryOptions(agentConfig.Options, runtimeConfig.Memory)
}

// chatReadOnlyRoots returns the session's read-only exempt external roots (F5):
// a worktree-isolated child names its main repo so reading it (view/grep/glob)
// skips the external_dir:admit approval; writes under the repo still go
// through the gate (the policy checks CapWriteFS before exempting).
func chatReadOnlyRoots(session *ChatSession) []string {
	runtimeSession := chatRuntimeSessionSnapshot(session)
	if runtimeSession == nil {
		return nil
	}
	if agentcontrol.ContextString(runtimeSession, toolbroker.AgentSessionContextIsolation) != worktree.ModeWorktree {
		return nil
	}
	repoRoot := strings.TrimSpace(agentcontrol.ContextString(runtimeSession, toolbroker.AgentSessionContextWorktreeRepoRoot))
	if repoRoot == "" {
		return nil
	}
	return []string{repoRoot}
}

func loadLocalChatRuntimeConfig(cfg *config.Config, session *ChatSession) (*runtimecfg.RuntimeConfig, error) {
	configPath := resolveChatRuntimeConfigPath(cfg, session)
	if strings.TrimSpace(configPath) == "" {
		config := runtimecfg.DefaultRuntimeConfig()
		applyLocalChatRuntimePersistenceDefaults(config, session, "")
		return config, nil
	}
	config, loadedPath, err := loadCachedRuntimeConfig(configPath)
	if err != nil || config == nil {
		reason := formatRuntimeConfigLoadFallback(configPath, err)
		fmt.Fprintf(os.Stderr, "Warning: 加载 actor runtime 配置失败，已退回默认配置: %s\n", reason)
		config := runtimecfg.DefaultRuntimeConfig()
		applyLocalChatRuntimePersistenceDefaults(config, session, configPath)
		return config, nil
	}
	if session != nil && session.Model != "" {
		config.Agent.DefaultModel = session.Model
	}
	if strings.TrimSpace(loadedPath) == "" {
		loadedPath = configPath
	}
	applyLocalChatRuntimePersistenceDefaults(config, session, loadedPath)
	return config, nil
}

func applyLocalChatRuntimePersistenceDefaults(config *runtimecfg.RuntimeConfig, session *ChatSession, configPath string) {
	if config == nil || session == nil {
		return
	}
	if session.Ephemeral {
		config.Sessions.Dir = ""
		config.SessionRuntime.StorePath = ""
		config.SessionRuntime.StoreDSN = ""
		config.SessionRuntime.DefaultPersistence = sessionruntime.PersistenceMemory
		config.Team.StorePath = ""
		config.Team.StoreDSN = ""
		config.AgentControl.StorePath = ""
		config.AgentControl.StoreDSN = ""
		config.AgentControl.MailboxStorePath = ""
		config.AgentControl.MailboxStoreDSN = ""
		config.AgentControl.AgentStorePath = ""
		config.AgentControl.AgentStoreDSN = ""
		config.Artifact.StorePath = ""
		config.Artifact.StoreDSN = ""
		config.Background.StorePath = ""
		config.Background.StoreDSN = ""
		config.Background.LogDir = ""
		return
	}
	sessionruntime.ApplyDefaults(config, sessionruntime.ResolveOptions{
		Config:     config,
		ConfigFile: configPath,
		SessionDir: session.SessionDir,
		Mode:       sessionruntime.ModeCLILocal,
	})
}

func ensureLocalRuntimeProvider(runtime *runtimellm.LLMRuntime, session *ChatSession) error {
	if runtime == nil || session == nil {
		return nil
	}
	providerName := strings.TrimSpace(session.ProviderName)
	if providerName == "" {
		return nil
	}
	retryTuning := runtimellm.RetryTuningFromAgentConfig(session.Config)
	retryRules := runtimellm.RetryRulesFromAgentConfig(session.Config)
	maxRetries := runtimellm.ProviderMaxRetriesFromAgentConfig(session.Config)
	if _, err := runtime.GetProvider(providerName); err != nil {
		provider, buildErr := runtimellm.NewProvider(&runtimellm.ProviderConfig{
			SessionTitle:          session.Provider.SessionTitle,
			Privacy:               session.Provider.Privacy.Effective(session.Provider.GlobalPrivacy),
			Name:                  runtimellm.CodexRouteName(session.Provider.GetType(), providerName),
			Type:                  session.Provider.GetType(),
			APIKey:                session.Provider.GetAPIKey(),
			BaseURL:               session.Provider.BaseURL,
			APIPath:               session.Provider.APIPath,
			CompatibilityProfile:  session.Provider.Compatibility.Profile,
			Codex:                 session.Provider.Codex,
			CodexHeaderTemplates:  rawChatProviderHeaders(session),
			HeaderContext:         headerTemplateContext(session),
			Timeout:               session.Provider.Timeout,
			MaxRetries:            maxRetries,
			MaxTransportRetries:   runtimellm.ProviderMaxTransportRetriesFromAgentConfig(session.Config),
			RetryTuning:           retryTuning,
			RetryRules:            retryRules,
			DefaultModel:          session.Provider.DefaultModel,
			SupportedModels:       append([]string(nil), session.Provider.SupportedModels...),
			ModelMappings:         cloneStringMap(session.Provider.ModelMappings),
			ModelCapabilities:     cloneProviderModelCapabilities(session.Provider.ModelCapabilities),
			Headers:               effectiveChatProviderHeaders(session),
			HeaderMappings:        cloneStringMap(session.Provider.HeaderMappings),
			ResponseMarkerRules:   cloneResponseMarkerRules(session.Provider.ResponseMarkerRules),
			Proxy:                 session.Provider.Proxy.Clone(),
			RequestsPerMinute:     session.Provider.RequestsPerMinute,
			StreamReadTimeout:     runtimellm.ProviderStreamReadTimeoutFromAgentConfig(session.Config),
			ResponseHeaderTimeout: runtimellm.ProviderResponseHeaderTimeoutFromAgentConfig(session.Config),
		})
		if buildErr != nil {
			return buildErr
		}
		if registerErr := runtime.RegisterProvider(providerName, provider); registerErr != nil {
			return registerErr
		}
	}
	aliases := []string{session.Model, session.Provider.DefaultModel}
	aliases = append(aliases, session.Provider.SupportedModels...)
	for _, alias := range aliases {
		alias = strings.TrimSpace(alias)
		if alias == "" {
			continue
		}
		_ = runtime.RegisterProviderAlias(alias, providerName)
	}
	return nil
}

func buildLocalChatRuntimeStores(session *ChatSession, runtimeConfig *runtimecfg.RuntimeConfig) (runtimechat.RuntimeStateStore, runtimechat.EventStore) {
	storePath := resolveLocalChatRuntimeStorePath(session, runtimeConfig)
	if storePath != "" {
		var readPool runtimecfg.ReadPoolConfig
		if runtimeConfig != nil {
			readPool = runtimeConfig.SessionRuntime.ReadPool
		}
		store, err := runtimechat.NewSQLiteRuntimeStore(&runtimechat.RuntimeStoreConfig{
			Path:                 storePath,
			DisableReadPool:      readPool.Disable,
			ReadPoolSize:         readPool.Size,
			ReadPoolBusyTimeout:  readPool.BusyTimeout,
			ReadOperationTimeout: readPool.OperationTimeout,
		})
		if err == nil {
			return store, store
		}
		fmt.Fprintf(os.Stderr, "Warning: 初始化 actor runtime store 失败，已退回内存模式: %v\n", err)
	}
	memoryStore := runtimechat.NewInMemoryRuntimeStore(2048)
	return memoryStore, memoryStore
}

// buildLocalChatBackgroundManager 构造后台任务管理器。onEvent 可为 nil（无
// supervision 控制面的宿主）；非 nil 时调用方通常传延迟绑定的 relay。
func buildLocalChatBackgroundManager(runtimeConfig *runtimecfg.RuntimeConfig, onEvent func(background.JobEvent)) *background.Manager {
	if runtimeConfig == nil {
		return nil
	}
	// 进程级 shell resolver 由 CLI 启动入口安装（commands.InstallRuntimeShellResolver）。
	// 这里不能重复安装：本函数会被单测直接调用，在会话路径上改写全局状态会让
	// 同一进程里后续所有调用方看到不一致的 shell 方言。
	cfg := runtimeConfig.Background
	return background.NewManager(background.Config{
		MaxOutputBytes:          cfg.MaxOutputBytes,
		DefaultTimeout:          cfg.DefaultTimeout,
		MonitorInterval:         cfg.MonitorInterval,
		HeartbeatTimeout:        cfg.HeartbeatTimeout,
		LaunchMaxAttempts:       cfg.LaunchMaxAttempts,
		RetryBackoff:            cfg.RetryBackoff,
		RecoveryMaxAttempts:     cfg.RecoveryMaxAttempts,
		RecoveryBackoffSchedule: append([]time.Duration(nil), cfg.RecoveryBackoffSchedule...),
		StorePath:               strings.TrimSpace(cfg.StorePath),
		StoreDSN:                strings.TrimSpace(cfg.StoreDSN),
		LogDir:                  strings.TrimSpace(cfg.LogDir),
		MaxConcurrentJobs:       cfg.MaxConcurrentJobs,
		MaxInteractiveSessions:  cfg.MaxInteractiveSessions,
		InstanceID:              strings.TrimSpace(cfg.InstanceID),
		LeaseTTL:                cfg.LeaseTTL,
		HeartbeatInterval:       cfg.HeartbeatInterval,
		QueueTimeout:            cfg.QueueTimeout,
		OrphanReaperInterval:    cfg.OrphanReaperInterval,
		RecoverPendingOnStart:   cfg.RecoverPendingOnStart,
		EventHandler:            onEvent,
	})
}

func buildLocalChatAgentControlRegistryService(runtimeConfig *runtimecfg.RuntimeConfig) *agentcontrol.RegistryService {
	if runtimeConfig == nil {
		return nil
	}
	cfg := agentcontrol.RegistryServiceConfig{
		StorePath:        strings.TrimSpace(runtimeConfig.AgentControl.StorePath),
		StoreDSN:         strings.TrimSpace(runtimeConfig.AgentControl.StoreDSN),
		MailboxStorePath: strings.TrimSpace(runtimeConfig.AgentControl.MailboxStorePath),
		MailboxStoreDSN:  strings.TrimSpace(runtimeConfig.AgentControl.MailboxStoreDSN),
		AgentStorePath:   strings.TrimSpace(runtimeConfig.AgentControl.AgentStorePath),
		AgentStoreDSN:    strings.TrimSpace(runtimeConfig.AgentControl.AgentStoreDSN),
	}
	if cfg.Empty() {
		return nil
	}
	service, err := agentcontrol.NewRegistryService(context.Background(), cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: 初始化 AgentControl registry service 失败，已跳过 global registry write-through: %v\n", err)
		return nil
	}
	return service
}

func buildLocalChatGlobalMailboxStore(runtimeConfig *runtimecfg.RuntimeConfig) agentcontrol.GlobalMailboxRegistryStore {
	if runtimeConfig == nil {
		return nil
	}
	path := firstNonEmptyChatValue(runtimeConfig.AgentControl.MailboxStorePath, runtimeConfig.AgentControl.StorePath)
	dsn := firstNonEmptyChatValue(runtimeConfig.AgentControl.MailboxStoreDSN, runtimeConfig.AgentControl.StoreDSN)
	if path == "" && dsn == "" {
		return nil
	}
	store, err := agentcontrol.NewSQLiteGlobalMailboxRegistryStore(&agentcontrol.GlobalMailboxStoreConfig{
		Path: path,
		DSN:  dsn,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: 初始化 AgentControl global mailbox store 失败，已跳过 global write-through: %v\n", err)
		return nil
	}
	return store
}

func buildLocalChatGlobalAgentStore(runtimeConfig *runtimecfg.RuntimeConfig) agentcontrol.AgentRegistryStore {
	if runtimeConfig == nil {
		return nil
	}
	path := firstNonEmptyChatValue(runtimeConfig.AgentControl.AgentStorePath, runtimeConfig.AgentControl.StorePath)
	dsn := firstNonEmptyChatValue(runtimeConfig.AgentControl.AgentStoreDSN, runtimeConfig.AgentControl.StoreDSN)
	if path == "" && dsn == "" {
		return nil
	}
	store, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: path,
		DSN:  dsn,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: 初始化 AgentControl global agent registry store 失败，已跳过 agent registry write-through: %v\n", err)
		return nil
	}
	return store
}

func configureLocalChatMailboxWriteThrough(writer agentcontrol.GlobalMailboxWriter, stores ...interface{}) {
	for _, store := range stores {
		if setter, ok := store.(interface {
			SetGlobalMailboxWriter(agentcontrol.GlobalMailboxWriter)
		}); ok && setter != nil {
			setter.SetGlobalMailboxWriter(writer)
		}
	}
	if writer != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = agentcontrol.ReconcileMailboxProjections(ctx, agentcontrol.MailboxRecordFilter{}, stores...)
		}()
	}
}

func closeLocalRuntimeStores(store runtimechat.RuntimeStateStore, eventStore runtimechat.EventStore) {
	seen := map[interface{}]struct{}{}
	closeStore := func(value interface{}) {
		if value == nil {
			return
		}
		if _, ok := seen[value]; ok {
			return
		}
		seen[value] = struct{}{}
		if closer, ok := value.(interface{ Close() error }); ok {
			_ = closer.Close()
		}
	}
	closeStore(store)
	closeStore(eventStore)
}

func resolveLocalChatRuntimeStorePath(session *ChatSession, runtimeConfig *runtimecfg.RuntimeConfig) string {
	if session != nil && session.Ephemeral {
		return ""
	}
	if runtimeConfig != nil && strings.TrimSpace(runtimeConfig.SessionRuntime.StorePath) != "" {
		return strings.TrimSpace(runtimeConfig.SessionRuntime.StorePath)
	}
	if session == nil || strings.TrimSpace(session.SessionDir) == "" {
		return ""
	}
	paths := sessionruntime.ResolvePaths(sessionruntime.ResolveOptions{
		Config:     runtimeConfig,
		SessionDir: session.SessionDir,
		Mode:       sessionruntime.ModeCLILocal,
	})
	return paths.SessionRuntimeStorePath
}

func resolveLocalChatLeaseStorePath(session *ChatSession, runtimeConfig *runtimecfg.RuntimeConfig) string {
	if session != nil && session.Ephemeral {
		return ""
	}
	if runtimeConfig != nil && strings.TrimSpace(runtimeConfig.SessionRuntime.LeaseStorePath) != "" {
		return strings.TrimSpace(runtimeConfig.SessionRuntime.LeaseStorePath)
	}
	if session == nil || strings.TrimSpace(session.SessionDir) == "" {
		return ""
	}
	paths := sessionruntime.ResolvePaths(sessionruntime.ResolveOptions{
		Config:     runtimeConfig,
		SessionDir: session.SessionDir,
		Mode:       sessionruntime.ModeCLILocal,
	})
	return paths.SessionLeaseStorePath
}

func buildLocalChatLeaseStore(session *ChatSession, runtimeConfig *runtimecfg.RuntimeConfig) (runtimechat.SessionLeaseStore, func()) {
	path := resolveLocalChatLeaseStorePath(session, runtimeConfig)
	dsn := ""
	if runtimeConfig != nil {
		dsn = strings.TrimSpace(runtimeConfig.SessionRuntime.LeaseStoreDSN)
	}
	if path == "" && dsn == "" {
		return nil, func() {}
	}
	store, err := runtimechat.NewSQLiteRuntimeStore(&runtimechat.RuntimeStoreConfig{
		Path:            path,
		DSN:             dsn,
		DisableReadPool: true,
	})
	if err != nil {
		logpkg.Warnf("初始化 session lease store 失败，已回退 runtime store: %v", err)
		return nil, func() {}
	}
	return store, func() { _ = store.Close() }
}

func resolveLocalChatSubagentBatchStorePath(session *ChatSession, runtimeConfig *runtimecfg.RuntimeConfig) string {
	if session != nil && session.Ephemeral {
		return ""
	}
	// 单库：subagent batch 记录本来就带 parent_session_id（BatchFilter 按它
	// 过滤），不需要再用文件名区分会话。按会话分文件是错的：
	//
	//   - 路径在 host 装配时按"当时的 runtime session"定死，进程内 /resume
	//     切到别的会话后不会重绑，新批次于是写进旧会话的文件；
	//   - 父 turn 的挂起义务判读走的是同一个 store，看到的是"批次不存在"
	//     （严格判据永远不放行，父 agent 无限等待）；
	//   - 回收扫描（启动期两遍 + 5 分钟节拍）同样扫不到写错文件的 running
	//     僵尸批次，它永远不会被收敛成终态。
	//
	// 和 session_history.sqlite / session_leases.sqlite 一样用固定路径，写入
	// 侧与会话身份无关，语义由 parent_session_id 承载。
	if session != nil && strings.TrimSpace(session.SessionDir) != "" {
		return filepath.Join(session.SessionDir, "runtime", "subagent_batches", "default.sqlite")
	}
	if runtimeConfig != nil && strings.TrimSpace(runtimeConfig.SessionRuntime.StorePath) != "" {
		return filepath.Join(filepath.Dir(strings.TrimSpace(runtimeConfig.SessionRuntime.StorePath)), "subagent_batches", "default.sqlite")
	}
	return ""
}

// resolveLocalChatAgentMailboxStorePath keeps the mailbox in the same durable
// runtime root as the batch ledger. The mailbox is not session-scoped by file:
// parent_session_id is the scope.
func resolveLocalChatAgentMailboxStorePath(session *ChatSession, runtimeConfig *runtimecfg.RuntimeConfig) string {
	if session != nil && session.Ephemeral {
		return ":memory:"
	}
	if session != nil && strings.TrimSpace(session.SessionDir) != "" {
		return filepath.Join(session.SessionDir, "runtime", "agent_mailbox", "default.sqlite")
	}
	if runtimeConfig != nil && strings.TrimSpace(runtimeConfig.SessionRuntime.StorePath) != "" {
		return filepath.Join(filepath.Dir(strings.TrimSpace(runtimeConfig.SessionRuntime.StorePath)), "agent_mailbox", "default.sqlite")
	}
	return ""
}

// localMailboxTaskResolver expands durable batch ids into the task ids carried
// by mailbox messages. Unknown/non-batch obligation ids stay unchanged so team
// and background-job records are not silently dropped from the gate.
func localMailboxTaskResolver(store subagentbatch.BatchStore) agentcoord.TaskResolver {
	return func(ctx context.Context, _ string, obligationIDs []string) ([]string, error) {
		if store == nil || len(obligationIDs) == 0 {
			return append([]string(nil), obligationIDs...), nil
		}
		out := make([]string, 0, len(obligationIDs))
		seen := make(map[string]bool, len(obligationIDs))
		for _, id := range obligationIDs {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			tasks, err := store.ListTasks(ctx, id)
			if err != nil || len(tasks) == 0 {
				if !seen[id] {
					seen[id] = true
					out = append(out, id)
				}
				continue
			}
			for _, task := range tasks {
				taskID := strings.TrimSpace(task.TaskID)
				if taskID == "" || seen[taskID] {
					continue
				}
				seen[taskID] = true
				out = append(out, taskID)
			}
		}
		return out, nil
	}
}

// localMailboxRequiredTasks reads the durable task ids recorded for one parent
// turn. Batch tasks and required background jobs are both represented by their
// mailbox TaskID, so one TurnGate evaluates the complete required set.
func localMailboxRequiredTasks(mailbox agentmailbox.Store, store subagentbatch.BatchStore, jobs *background.Manager) agentcoord.RequiredTaskReader {
	return func(ctx context.Context, parentSessionID, turnID string) ([]string, error) {
		batchIDs, err := subagentbatch.ListRequiredTaskIDsForTurn(ctx, store, parentSessionID, turnID)
		if err != nil {
			return nil, err
		}
		jobIDs, err := agentmailboxadapter.RequiredJobIDs(ctx, jobs, parentSessionID, turnID)
		if err != nil {
			return nil, err
		}
		var childIDs []string
		if required, ok := mailbox.(agentmailbox.RequiredTaskStore); ok && required != nil {
			childIDs, err = required.ListRequiredTasks(ctx, parentSessionID, turnID)
			if err != nil {
				return nil, err
			}
		}
		return localMergeRequiredTaskIDs(batchIDs, jobIDs, childIDs), nil
	}
}

func localMergeRequiredTaskIDs(groups ...[]string) []string {
	out := make([]string, 0)
	seen := make(map[string]bool)
	for _, group := range groups {
		for _, id := range group {
			id = strings.TrimSpace(id)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// resolveLocalChatSupervisionDataDir returns a per-session durable directory
// for the P2 control plane. Keeping it beside the actor/team stores gives
// restart recovery the same lifecycle as a local chat runtime.
func resolveLocalChatSupervisionDataDir(session *ChatSession, runtimeConfig *runtimecfg.RuntimeConfig) string {
	if session != nil && !session.Ephemeral && strings.TrimSpace(session.SessionDir) != "" {
		return filepath.Join(session.SessionDir, "runtime", "supervision")
	}
	if runtimeConfig != nil && strings.TrimSpace(runtimeConfig.SessionRuntime.StorePath) != "" {
		return filepath.Join(filepath.Dir(strings.TrimSpace(runtimeConfig.SessionRuntime.StorePath)), "supervision")
	}
	return filepath.Join(os.TempDir(), "ai-agent-runtime", "supervision")
}

func resolveLocalChatTeamStorePath(session *ChatSession) string {
	if session == nil || strings.TrimSpace(session.SessionDir) == "" {
		return ""
	}
	return filepath.Join(session.SessionDir, "runtime", "team_store.sqlite")
}

func resolveLocalChatAgentControlStorePath(session *ChatSession) string {
	if session == nil || strings.TrimSpace(session.SessionDir) == "" {
		return ""
	}
	return filepath.Join(session.SessionDir, "runtime", "agent_control.sqlite")
}

func resolveLocalChatGlobalMailboxStorePath(session *ChatSession) string {
	if session == nil || strings.TrimSpace(session.SessionDir) == "" {
		return ""
	}
	return filepath.Join(session.SessionDir, "runtime", "agent_control_mailbox.sqlite")
}

func resolveLocalChatGlobalAgentStorePath(session *ChatSession) string {
	if session == nil || strings.TrimSpace(session.SessionDir) == "" {
		return ""
	}
	return filepath.Join(session.SessionDir, "runtime", "agent_control_agents.sqlite")
}

// resolveLocalWorkspacePath 返回会话的**工作区根**（不是 profile 根）。
//
// 解析顺序（2026-10-15 修复「/profile use 切换后工作目录漂移」）：
//  1. session.WorkspaceAnchor：会话权威锚点，启动/恢复路径固化后切换绝不改写；
//  2. runtime.yaml 的 workspace.root：绝对路径直接用；相对路径相对**当前
//     进程 cwd** 解析（此前相对 profile 根解析，profile 切换后整个工具面/
//     sync 的 workspace 会跟着漂到 ~/.aicli/profiles/<name>，等于静默换了
//     工作目录）；
//  3. cwd 的 git 根（无显式 root 时）；4. cwd。
//
// ProfileRoot 只代表配置来源（profile.yaml 所在目录），**不参与**工作区推导：
// profile 是配置，工作区是用户在哪个项目里跑，两者不能混用同一个 fallback。
func resolveLocalWorkspacePath(runtimeConfig *runtimecfg.RuntimeConfig, session *ChatSession) string {
	if session != nil {
		if anchor := strings.TrimSpace(session.WorkspaceAnchor); anchor != "" {
			return anchor
		}
	}
	if runtimeConfig != nil && strings.TrimSpace(runtimeConfig.Workspace.Root) != "" {
		root := strings.TrimSpace(runtimeConfig.Workspace.Root)
		if filepath.IsAbs(root) {
			return root
		}
		if cwd, err := os.Getwd(); err == nil {
			return filepath.Clean(filepath.Join(cwd, root))
		}
		return root
	}
	if cwd, err := os.Getwd(); err == nil {
		if gitRoot := findGitRoot(cwd); gitRoot != "" {
			return gitRoot
		}
		return cwd
	}
	return ""
}

// freezeChatWorkspaceAnchor 固化会话的权威工作区锚点。只在会话身份建立/恢复时调用
// （createNewRuntimeConversation / restoreChatStateFromRuntimeSession）：
//   - 恢复路径优先采用持久化的 sessionmeta.WorkspacePath（workspace 绑定是会话
//     身份的一部分，N9：不随 cwd 漂移）；
//   - 新会话解析一次当前工作区并固化。
//
// 之后 profile 热切换（applyProfileStateToChatSession）与配置覆盖都不得改写它——
// 这是「/profile use 后工作目录漂移」修复（方案 2）的权威锚点。
func freezeChatWorkspaceAnchor(session *ChatSession, runtimeConfig *runtimecfg.RuntimeConfig, persistedWorkspace string) string {
	if session == nil {
		return ""
	}
	if persisted := strings.TrimSpace(persistedWorkspace); persisted != "" {
		session.WorkspaceAnchor = normalizeChatSessionWorkspace(persisted)
		return session.WorkspaceAnchor
	}
	resolved := strings.TrimSpace(resolveLocalWorkspacePath(runtimeConfig, session))
	if resolved != "" {
		session.WorkspaceAnchor = resolved
	}
	return resolved
}

// findGitRoot walks upward from start looking for a .git directory or file
// (worktrees use a file). Returns the first ancestor containing .git, or "".
func findGitRoot(start string) string {
	dir := filepath.Clean(start)
	for {
		gitPath := filepath.Join(dir, ".git")
		if _, err := os.Stat(gitPath); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func resolveLocalChatAgentProvider(session *ChatSession, host *localChatRuntimeHost) string {
	if session != nil && strings.TrimSpace(session.ProviderName) != "" {
		return strings.TrimSpace(session.ProviderName)
	}
	if host != nil && host.Bootstrap != nil && host.Bootstrap.Config() != nil && strings.TrimSpace(host.Bootstrap.Config().Agent.DefaultProvider) != "" {
		return strings.TrimSpace(host.Bootstrap.Config().Agent.DefaultProvider)
	}
	if host != nil && host.Bootstrap != nil && host.Bootstrap.LLMRuntime() != nil {
		return strings.TrimSpace(host.Bootstrap.LLMRuntime().DefaultProvider())
	}
	return ""
}

func resolveLocalChatAgentModel(session *ChatSession, host *localChatRuntimeHost) string {
	if session != nil && strings.TrimSpace(session.Model) != "" {
		return strings.TrimSpace(session.Model)
	}
	if host != nil && host.Bootstrap != nil && host.Bootstrap.Config() != nil && strings.TrimSpace(host.Bootstrap.Config().Agent.DefaultModel) != "" {
		return strings.TrimSpace(host.Bootstrap.Config().Agent.DefaultModel)
	}
	if host != nil && host.Bootstrap != nil && host.Bootstrap.LLMRuntime() != nil {
		return strings.TrimSpace(host.Bootstrap.LLMRuntime().DefaultModel())
	}
	return ""
}

func runtimeToolNames(tools []runtimeskill.ToolInfo) []string {
	if len(tools) == 0 {
		return nil
	}
	names := make([]string, 0, len(tools))
	seen := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		name := strings.TrimSpace(tool.Name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	return names
}

func brokerToolNames(definitions []runtimetypes.ToolDefinition) []string {
	if len(definitions) == 0 {
		return nil
	}
	names := make([]string, 0, len(definitions))
	seen := make(map[string]struct{}, len(definitions))
	for _, def := range definitions {
		name := strings.TrimSpace(def.Name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	return names
}

func (h *localChatRuntimeHost) syncTeamLifecycleLoops() {
	if lifecycle := h.teamLifecycleService(); lifecycle != nil {
		lifecycle.SyncLoops()
	}
}

func (h *localChatRuntimeHost) bindTeamLifecycleEvents() {
	if h == nil || h.Orchestrator == nil {
		return
	}
	events := h.Orchestrator.Events
	if events == nil {
		events = team.NewTeamEventBus()
		h.Orchestrator.Events = events
	}
	events.Subscribe("", h.publishTeamLifecycleEvent)
	if h.BaseSession != nil {
		h.bindMemoryTaskCompletionEvents(h.BaseSession.SessionManager)
	}
}

func (h *localChatRuntimeHost) publishTeamLifecycleEvent(event team.TeamEvent) {
	if team.IsTeamRunTerminalLifecycleEvent(event.Type) {
		h.syncTeamRunTerminalState(event.TeamID)
	}
	h.dispatchTeamLifecycleEvent(event, true)
}

func (h *localChatRuntimeHost) dispatchTeamLifecycleEvent(event team.TeamEvent, persist bool) {
	if h == nil || strings.TrimSpace(event.Type) == "" {
		return
	}
	payload := make(map[string]interface{}, len(event.Payload)+1)
	for key, value := range event.Payload {
		payload[key] = value
	}
	if strings.TrimSpace(event.TeamID) != "" {
		payload["team_id"] = strings.TrimSpace(event.TeamID)
	}
	baseSessionID := h.baseRuntimeSessionID()
	sessionID := h.teamLifecycleEventSessionID(context.Background(), strings.TrimSpace(event.TeamID), baseSessionID)
	runtimeEvent := runtimeevents.Event{
		Type:      strings.TrimSpace(event.Type),
		AgentName: "team-orchestrator",
		SessionID: sessionID,
		Payload:   payload,
		Timestamp: event.Timestamp,
	}
	if persist && h.EventStore != nil {
		if seq, err := h.EventStore.AppendEvent(context.Background(), runtimeEvent); err == nil {
			if runtimeEvent.Payload == nil {
				runtimeEvent.Payload = map[string]interface{}{}
			}
			runtimeEvent.Payload["seq"] = seq
		}
	}
	if persist {
		h.deliverTeamLifecycleMailbox(context.Background(), sessionID, event)
		h.deliverTeamTaskLifecycleMailbox(context.Background(), event)
	}
	isBaseLifecycleSession := h.isLifecycleEventForBaseSession(sessionID)
	if isBaseLifecycleSession {
		if lifecycle := h.teamLifecycleService(); lifecycle != nil {
			lifecycle.Apply(runtimeEvent)
		}
	}
	if isBaseLifecycleSession || strings.EqualFold(strings.TrimSpace(event.Type), team.TaskRouteResolvedEvent) {
		if h.EventBus != nil {
			h.EventBus.Publish(runtimeEvent)
		}
	}
	if h.BaseSession != nil && isBaseLifecycleSession {
		warnIfChatSessionSyncFails(h.BaseSession, "team lifecycle sync", syncAmbientTeamLifecycleState(h.BaseSession))
	}
}

func (h *localChatRuntimeHost) deliverTeamLifecycleMailbox(ctx context.Context, sessionID string, event team.TeamEvent) {
	if h == nil || h.EventStore == nil {
		return
	}
	switch strings.TrimSpace(event.Type) {
	case "team.completed", "team.summary":
	default:
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	_ = runtimechat.DeliverMailboxEventFirst(ctx, h.EventStore, nil, nil, sessionID, team.BuildTeamLifecycleMailboxMessage(event))
}

func (h *localChatRuntimeHost) deliverTeamTaskLifecycleMailbox(ctx context.Context, event team.TeamEvent) {
	if h == nil || h.EventStore == nil || h.TeamStore == nil {
		return
	}
	switch strings.TrimSpace(event.Type) {
	case "task.completed", "task.failed", "task.cancelled":
	default:
		return
	}
	assignee := payloadStringValue(event.Payload["assignee"])
	if assignee == "" {
		return
	}
	mate, err := h.TeamStore.GetRunWorker(ctx, assignee)
	if err != nil || mate == nil || strings.TrimSpace(mate.SessionID) == "" {
		return
	}
	_ = runtimechat.DeliverMailboxEventFirst(ctx, h.EventStore, nil, nil, strings.TrimSpace(mate.SessionID), team.BuildTaskLifecycleMailboxMessage(event))
}

func (h *localChatRuntimeHost) baseRuntimeSessionID() string {
	if h == nil || h.BaseSession == nil || h.BaseSession.RuntimeSession == nil {
		return ""
	}
	return strings.TrimSpace(h.BaseSession.RuntimeSession.ID)
}

func (h *localChatRuntimeHost) teamLifecycleEventSessionID(ctx context.Context, teamID string, fallback string) string {
	teamID = strings.TrimSpace(teamID)
	if h != nil && h.TeamStore != nil && teamID != "" {
		if record, err := h.TeamStore.GetRun(ctx, teamID); err == nil && record != nil {
			if leadSessionID := strings.TrimSpace(record.LeadSessionID); leadSessionID != "" {
				return leadSessionID
			}
		}
	}
	return strings.TrimSpace(fallback)
}

func (h *localChatRuntimeHost) isLifecycleEventForBaseSession(sessionID string) bool {
	baseSessionID := h.baseRuntimeSessionID()
	sessionID = strings.TrimSpace(sessionID)
	return baseSessionID == "" || sessionID == "" || strings.EqualFold(sessionID, baseSessionID)
}

func (h *localChatRuntimeHost) teamLifecycleService() teamLifecycleService {
	if h == nil {
		return nil
	}
	if h.TeamLifecycle != nil {
		return h.TeamLifecycle
	}
	h.TeamLifecycle = newLocalTeamLifecycleService(h)
	return h.TeamLifecycle
}

func (h *localChatRuntimeHost) mirrorTeamSummaryToBaseSession(teamID, summary string) {
	if h == nil || h.BaseSession == nil || h.BaseSession.SessionManager == nil || h.BaseSession.RuntimeSession == nil {
		return
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return
	}

	sessionID := strings.TrimSpace(h.BaseSession.RuntimeSession.ID)
	if sessionID == "" {
		return
	}
	ctx := context.Background()
	runtimeSession, err := h.BaseSession.SessionManager.Get(ctx, sessionID)
	if err != nil || runtimeSession == nil {
		return
	}
	for _, message := range runtimeSession.History {
		if strings.TrimSpace(message.Role) != "assistant" {
			continue
		}
		if strings.TrimSpace(message.Content) == summary {
			return
		}
	}

	message := runtimetypes.NewAssistantMessage(summary)
	if strings.TrimSpace(teamID) != "" {
		if message.Metadata == nil {
			message.Metadata = runtimetypes.NewMetadata()
		}
		message.Metadata["team_id"] = strings.TrimSpace(teamID)
	}
	if err := h.BaseSession.SessionManager.AddMessage(ctx, sessionID, *message); err != nil {
		return
	}
	updated, err := h.BaseSession.SessionManager.Get(ctx, sessionID)
	if err != nil || updated == nil {
		return
	}
	_ = restoreChatStateFromRuntimeSession(h.BaseSession, updated)
	inferAmbientTeamBinding(h.BaseSession, updated)
}

func (h *localChatRuntimeHost) replayStoredTerminalTeamLifecycleEvents(teamID string) {
	if lifecycle := h.teamLifecycleService(); lifecycle != nil {
		lifecycle.PublishStoredTerminalEvents(teamID)
	}
}

func (h *localChatRuntimeHost) stopTeamLifecycleLoops() {
	if lifecycle := h.teamLifecycleService(); lifecycle != nil {
		lifecycle.StopLoops()
	}
}
