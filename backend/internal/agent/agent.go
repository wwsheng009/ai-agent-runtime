package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentresult"
	"github.com/wwsheng009/ai-agent-runtime/internal/artifact"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/errors"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimehooks "github.com/wwsheng009/ai-agent-runtime/internal/hooks"
	"github.com/wwsheng009/ai-agent-runtime/internal/knowledge"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	mcpcatalog "github.com/wwsheng009/ai-agent-runtime/internal/mcp/catalog"
	"github.com/wwsheng009/ai-agent-runtime/internal/memory"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/output"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
	"github.com/wwsheng009/ai-agent-runtime/internal/workspace"
)

// Config Agent 配置
type Config struct {
	Name                 string        `yaml:"name" json:"name"`
	Provider             string        `yaml:"provider,omitempty" json:"provider,omitempty"`
	Model                string        `yaml:"model" json:"model"`
	MaxSteps             int           `yaml:"maxSteps" json:"maxSteps"`
	MaxToolCalls         int           `yaml:"maxToolCalls" json:"maxToolCalls"`
	MaxRunDuration       time.Duration `yaml:"maxRunDuration" json:"maxRunDuration"`
	MaxExplorationSteps  int           `yaml:"maxExplorationSteps" json:"maxExplorationSteps"`
	MaxRepeatedToolCalls int           `yaml:"maxRepeatedToolCalls" json:"maxRepeatedToolCalls"`
	// MaxRepeatedPollCalls bounds consecutive identical polling/control calls
	// (P1-7). 0 uses the built-in default; negative disables the soft advisory.
	MaxRepeatedPollCalls int                    `yaml:"maxRepeatedPollCalls" json:"maxRepeatedPollCalls"`
	DefaultMaxTokens     int                    `yaml:"defaultMaxTokens" json:"defaultMaxTokens"`
	Temperature          float64                `yaml:"temperature" json:"temperature"`
	SystemPrompt         string                 `yaml:"systemPrompt" json:"systemPrompt"`
	EnableMemory         bool                   `yaml:"enableMemory" json:"enableMemory"`
	EnablePlanning       bool                   `yaml:"enablePlanning" json:"enablePlanning"`
	EnableSelfReflect    bool                   `yaml:"enableSelfReflect" json:"enableSelfReflect"`
	MemoryMaxSize        int                    `yaml:"memoryMaxSize" json:"memoryMaxSize"`
	ArtifactStorePath    string                 `yaml:"artifactStorePath" json:"artifactStorePath"`
	Options              map[string]interface{} `yaml:"options" json:"options"`
}

// Agent AI Agent
type Agent struct {
	config                  *Config
	skillRouter             *skill.Router
	skillExec               *skill.Executor
	mcpManager              skill.MCPManager
	llmRuntime              *llm.LLMRuntime
	memory                  *memory.Memory
	planner                 *Planner
	artifacts               *artifact.Store
	contextMgr              *contextmgr.Manager
	outputGate              *output.Gateway
	subagents               *SubagentScheduler
	batchCoordinator        *SubagentBatchCoordinator
	batchLifecycleProjector BatchLifecycleProjector
	// obligationResolvers are inherited by derived loops and child agents. The
	// host wires the same durable readers it gives the parent loop so nested
	// turns can settle child/team/job obligations instead of degrading to a
	// conservative park forever.
	obligationResolvers subagentbatch.ObligationResolvers
	// I9 durability gate (design §6.13): the host-neutral projector for the
	// one-shot degradation warning, plus the per-(session, reason) dedup that
	// keeps a chatty model from flooding the supervision control plane.
	suspensionDegradationProjector SuspensionDegradationProjector
	suspensionDegraded             map[string]bool
	// turnRetryExhaustedEdges dedupes the one-shot turn.results_unconsumed edge
	// per (session, turn, episode). Delivery-accounted stores charge the resume
	// budget before the run end, so every later settle of the same episode also
	// observes the exhausted state; without this claim the edge would repeat on
	// each run boundary.
	turnRetryExhaustedEdges map[string]bool
	// turnSuspensionProjector is called after a durable turn-suspension write.
	// A delegated child can finish before the parent has persisted its
	// suspension; the terminal projection then has no row to wake. Hosts use
	// this hook to reconcile the newly written row through the normal durable
	// wake consumer, closing that ordering window without starting a turn
	// directly from the agent loop.
	turnSuspensionProjector TurnSuspensionProjector
	backgroundBatches       bool
	toolCatalog             *mcpcatalog.Catalog
	eventBus                *runtimeevents.Bus
	skillObserver           skillInvocationObserver
	skillIndexGen           uint64
	promptBuild             *PromptBuilder
	toolPolicy              *ToolExecutionPolicy
	toolHooks               ToolHooks
	permEngine              *PermissionEngine
	toolBroker              *ToolBroker
	hookManager             *HookManager
	checkpointMgr           *CheckpointManager
	checkpointDisabled      bool
	mu                      sync.RWMutex
	running                 bool
	state                   AgentState
}

// AgentState Agent 状态
type AgentState struct {
	CurrentStep int         `json:"currentStep" yaml:"currentStep"`
	Running     bool        `json:"running" yaml:"running"`
	Errors      []string    `json:"errors" yaml:"errors"`
	Context     interface{} `json:"context" yaml:"context"`
}

// Result Agent 执行结果
type Result struct {
	Success      bool   `json:"success"`
	Output       string `json:"output"`
	Steps        int    `json:"steps"`
	ToolCalls    int    `json:"tool_calls,omitempty"`
	LimitReached bool   `json:"limit_reached,omitempty"`
	// EpisodeID identifies the logical episode this run belongs to.
	EpisodeID string `json:"episode_id,omitempty"`
	// TurnParked reports that the logical turn still owns non-terminal required
	// obligations and therefore was not finalized by this run. Callers must not
	// treat it as a finished parent turn.
	TurnParked    bool   `json:"turn_parked,omitempty"`
	StepLimit     int    `json:"step_limit,omitempty"`
	ToolCallLimit int    `json:"tool_call_limit,omitempty"`
	LimitReason   string `json:"limit_reason,omitempty"`
	// Turn-budget observability (PR-4, plan §6.4). Level is ok / soft / hard;
	// TurnBudgetLine is the same single-line progress text hosts/debug surfaces
	// render, so they never re-derive the watermark. 模型侧不再有任何预算注入
	// （2026-09-28 起软着陆收尾提示已取消），因此没有"cue 是否注入"字段。
	TurnBudgetLevel string `json:"turn_budget_level,omitempty"`
	TurnBudgetLine  string `json:"turn_budget,omitempty"`
	// Prompt-cache breaker observability (PR-4, plan §6.4 item 5).
	// PromptCacheBreakerTrips counts how often an identical prompt fingerprint
	// tripped the short-term breaker; UpstreamInvalidResponseEvents is the
	// aggregated total of UPSTREAM_INVALID_RESPONSE retry events (the per-attempt
	// lines are suppressed, so this counter is the only complete tally).
	PromptCacheBreakerTrips       int                    `json:"prompt_cache_breaker_trips,omitempty"`
	UpstreamInvalidResponseEvents int                    `json:"upstream_invalid_response_events,omitempty"`
	Observations                  []types.Observation    `json:"observations"`
	Skill                         string                 `json:"skill,omitempty"`
	TraceID                       string                 `json:"trace_id,omitempty"`
	TurnID                        string                 `json:"turn_id,omitempty"`
	AssistantStreamID             string                 `json:"assistant_stream_id,omitempty"`
	AssistantStreamSequence       uint64                 `json:"assistant_stream_sequence,omitempty"`
	State                         AgentState             `json:"state"`
	Usage                         *types.TokenUsage      `json:"usage,omitempty"`
	Reasoning                     *types.ReasoningBlock  `json:"reasoning,omitempty"`
	Duration                      types.Duration         `json:"duration"`
	Error                         string                 `json:"error,omitempty"`
	Failure                       *llm.FailureDiagnostic `json:"failure,omitempty"`
	ToolErrorCount                int                    `json:"tool_error_count,omitempty"`
	RecoveredToolErrorCount       int                    `json:"recovered_tool_error_count,omitempty"`
	UnrecoveredToolErrorCount     int                    `json:"unrecovered_tool_error_count,omitempty"`
	// SurfaceMismatchCount counts calls to tools that were not in the frozen
	// turn surface. They are recorded but excluded from pendingFailures: the
	// call is a prompt/history artifact, not an execution failure.
	SurfaceMismatchCount int `json:"surface_mismatch_count,omitempty"`
	// CompletionSatisfied is false when completionRequirement=complete_task was
	// not met after recovery attempts (or recovery was disabled).
	CompletionSatisfied *bool `json:"completion_satisfied,omitempty"`
	// CompletionRecoveryTurns is how many recovery turns were injected.
	CompletionRecoveryTurns int                 `json:"completion_recovery_turns,omitempty"`
	Contract                *agentresult.Result `json:"result_contract,omitempty"`
}

// NewAgent 创建 Agent
func NewAgent(cfg *Config, mcpManager skill.MCPManager) *Agent {
	return NewAgentWithLLM(cfg, mcpManager, nil)
}

// NormalizeMaxSteps normalizes non-positive step limits to unlimited mode.
func NormalizeMaxSteps(maxSteps int) int {
	if maxSteps <= 0 {
		return 0
	}
	return maxSteps
}

// NewAgentWithLLM 创建带 LLM Runtime 的 Agent
func NewAgentWithLLM(cfg *Config, mcpManager skill.MCPManager, llmRuntime *llm.LLMRuntime) *Agent {
	// 设置默认配置
	cfg.MaxSteps = NormalizeMaxSteps(cfg.MaxSteps)
	if cfg.DefaultMaxTokens <= 0 {
		cfg.DefaultMaxTokens = 4096
	}
	if cfg.MemoryMaxSize <= 0 {
		cfg.MemoryMaxSize = 100
	}

	registry := skill.NewRegistry(mcpManager)
	router := skill.NewRouter(registry)
	executor := skill.NewExecutor(registry, mcpManager, llmRuntime)
	artifactStore := newArtifactStore(cfg)
	planner := NewPlannerWithLLM(mcpManager, llmRuntime)
	planner.provider = cfg.Provider
	planner.model = cfg.Model
	contextMgr := newDefaultContextManager(cfg, artifactStore)
	outputGate := newDefaultOutputGateway(cfg, artifactStore)
	toolCatalog := newDefaultToolCatalog(mcpManager)

	return &Agent{
		config:             cfg,
		skillRouter:        router,
		skillExec:          executor,
		mcpManager:         mcpManager,
		llmRuntime:         llmRuntime,
		memory:             memory.NewMemory(cfg.MemoryMaxSize),
		planner:            planner,
		artifacts:          artifactStore,
		contextMgr:         contextMgr,
		outputGate:         outputGate,
		subagents:          NewSubagentScheduler(nil, SubagentSchedulerConfig{}),
		backgroundBatches:  true,
		toolCatalog:        toolCatalog,
		eventBus:           runtimeevents.NewBus(),
		promptBuild:        NewPromptBuilder(),
		checkpointDisabled: true,
		running:            false,
		state: AgentState{
			Running: false,
			Errors:  make([]string, 0),
		},
	}
}

// GetConfig 获取配置
func (a *Agent) GetConfig() *Config {
	return a.config
}

// EnableStreaming 在运行中开启 LLM 流式输出（assistant_delta / reasoning_delta
// 增量事件）。ReAct loop 每次 LLM 调用前都会读取 config.Options["stream"]，
// 因此对已构建的 agent 动态开启同样生效。幂等且线程安全。
func (a *Agent) EnableStreaming() {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.config == nil {
		return
	}
	if a.config.Options == nil {
		a.config.Options = make(map[string]interface{})
	}
	if v, ok := a.config.Options["stream"]; ok && boolValue(v) {
		return
	}
	a.config.Options["stream"] = true
}

// DisableStreaming 与 EnableStreaming 对称：运行中关闭 LLM 流式输出，回到
// 一次性非流式响应。幂等且线程安全；Options 尚未创建时说明从未开过流式，
// 无需为关闭动作凭空建 map。
func (a *Agent) DisableStreaming() {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.config == nil || a.config.Options == nil {
		return
	}
	if v, ok := a.config.Options["stream"]; ok && !boolValue(v) {
		return
	}
	a.config.Options["stream"] = false
}

// GetState 获取状态
func (a *Agent) GetState() AgentState {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.state
}

// IsRunning 检查是否运行中
func (a *Agent) IsRunning() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.running
}

// SetRunning 设置运行状态
func (a *Agent) SetRunning(running bool) {
	a.mu.Lock()
	a.running = running
	a.state.Running = running
	a.mu.Unlock()
}

// AddError 添加错误
func (a *Agent) AddError(errStr string) {
	a.mu.Lock()
	a.state.Errors = append(a.state.Errors, errStr)
	a.mu.Unlock()
}

// ClearErrors 清空错误
func (a *Agent) ClearErrors() {
	a.mu.Lock()
	a.state.Errors = make([]string, 0)
	a.mu.Unlock()
}

// GetSkillRouter 获取 Skill Router
func (a *Agent) GetSkillRouter() *skill.Router {
	return a.skillRouter
}

// GetSkillExecutor 获取 Skill Executor
func (a *Agent) GetSkillExecutor() *skill.Executor {
	return a.skillExec
}

// GetMemory 获取 Memory
func (a *Agent) GetMemory() *memory.Memory {
	return a.memory
}

// GetPlanner 获取 Planner
func (a *Agent) GetPlanner() *Planner {
	return a.planner
}

// GetSubagentScheduler 返回子代理调度器。
func (a *Agent) GetSubagentScheduler() *SubagentScheduler {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.subagents == nil {
		a.subagents = NewSubagentScheduler(a, SubagentSchedulerConfig{})
	}
	if a.subagents.parent == nil {
		a.subagents.parent = a
	}
	return a.subagents
}

// SetSubagentScheduler 覆盖默认子代理调度器。
func (a *Agent) SetSubagentScheduler(scheduler *SubagentScheduler) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if scheduler != nil && scheduler.parent == nil {
		scheduler.parent = a
	}
	a.subagents = scheduler
}

// SetSubagentBackgroundEnabled toggles the durable background batch feature
// flag. Since P3 / C4-1 the blocking path no longer exists, so disabling it
// makes subagent_spawn_batch fail with a model-visible error instead of silently
// blocking the parent turn.
func (a *Agent) SetSubagentBackgroundEnabled(enabled bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.backgroundBatches = enabled
}

// SubagentBackgroundEnabled reports whether durable background batches are
// enabled for this agent.
func (a *Agent) SubagentBackgroundEnabled() bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.backgroundBatches
}

// GetSubagentBatchCoordinator returns the durable batch coordinator, creating
// it lazily with the agent's scheduler and a default in-memory store when a
// host has not injected one. Note the default store is process-local only and
// does not survive restarts (cross-process amnesia), so hosts that need durable
// supervision should inject a file-backed coordinator via
// SetSubagentBatchCoordinator. A nil result (store construction failure)
// disables background mode; callers must fall back to the synchronous wait path.
//
// I9 (design §6.13): because the lazy default is process-local, it never
// satisfies SuspensionProbe. Callers that would park a turn must gate on
// SupportsSuspension and degrade to the legacy synchronous path instead of
// returning a batch handle whose parked state dies with the process.
func (a *Agent) GetSubagentBatchCoordinator() *SubagentBatchCoordinator {
	a.mu.RLock()
	if a.batchCoordinator != nil {
		c := a.batchCoordinator
		a.mu.RUnlock()
		return c
	}
	scheduler := a.subagents
	a.mu.RUnlock()

	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{})
	if err != nil {
		// Degrade to "background disabled" instead of caching a broken
		// coordinator: useBackgroundSubagents treats nil as "use the synchronous
		// wait path" and would otherwise route requests into a coordinator whose
		// store is nil (StartBackground would always error).
		return nil
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.batchCoordinator == nil {
		cfg := SubagentBatchCoordinatorConfig{
			Scheduler:           scheduler,
			Store:               store,
			LifecycleProjector:  a.batchLifecycleProjector,
			ObligationResolvers: a.obligationResolvers,
		}
		cfg.Emitter = a.batchRuntimeEventEmitter()
		a.batchCoordinator = NewSubagentBatchCoordinator(cfg)
	} else {
		// Another concurrent lazy initializer won the race while this
		// goroutine was constructing its SQLite store. Do not leak the losing
		// in-memory database/connection.
		_ = store.Close()
	}
	return a.batchCoordinator
}

// PeekSubagentBatchCoordinator returns the already-injected coordinator without
// creating the process-local default. Child-agent construction uses it to share
// the parent's durable suspension store without materializing state on hosts
// that never opted into supervised batching.
func (a *Agent) PeekSubagentBatchCoordinator() *SubagentBatchCoordinator {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.batchCoordinator
}

// SetSubagentBatchCoordinator injects a durable batch coordinator (normally a
// file-backed store configured by the host). It also enables background
// batches by default once a real coordinator is present.
func (a *Agent) SetSubagentBatchCoordinator(c *SubagentBatchCoordinator) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.batchCoordinator = c
	a.backgroundBatches = c != nil
	if c != nil {
		c.SetLifecycleProjector(a.batchLifecycleProjector)
		// The host may have wired resolvers before injecting the coordinator;
		// carry them so parked child tasks can decide resumability after restart.
		c.SetObligationResolvers(a.obligationResolvers)
		// A host-injected coordinator (shared durable store) normally arrives
		// without a display-mirror emitter, while the lazy default path always
		// installs the agent's runtime-event emitter. Preserve that emission so
		// injecting a shared store never silently drops batch events.
		if !c.HasEmitter() {
			c.SetEmitter(a.batchRuntimeEventEmitter())
		}
	}
}

// batchRuntimeEventEmitter adapts the agent's runtime-event sink to the batch
// display-mirror signature. Both the lazy coordinator path and host-injected
// coordinators use it, so "who emits what" cannot drift between the two.
func (a *Agent) batchRuntimeEventEmitter() BatchEmitter {
	if a == nil {
		return nil
	}
	return func(eventType string, payload map[string]interface{}) {
		sessionID := ""
		// Event *label*（前端按此分组），不是工具身份：与 scheduler.go /
		// chat_actor_host.go / supervision_batch_recovery.go 的批次事件标签同源，
		// 统一取规范名，不再保留旧拼写。工具身份判断同样见 SpawnSubagentsToolName。
		toolName := SpawnSubagentsToolName
		if payload != nil {
			if v, ok := payload["parent_session_id"].(string); ok {
				sessionID = v
			}
			if v, ok := payload["tool_name"].(string); ok && v != "" {
				toolName = v
			}
		}
		a.emitRuntimeEvent(eventType, sessionID, toolName, payload)
	}
}

// SetBatchLifecycleProjector installs the host adapter used for terminal
// supervision projections for both synchronous and background subagent
// batches. The callback is intentionally host-neutral; failures are handled
// best-effort by the batch execution paths.
func (a *Agent) SetBatchLifecycleProjector(projector BatchLifecycleProjector) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.batchLifecycleProjector = projector
	coordinator := a.batchCoordinator
	a.mu.Unlock()
	if coordinator != nil {
		coordinator.SetLifecycleProjector(projector)
	}
}

func (a *Agent) batchLifecycleProjectorSnapshot() BatchLifecycleProjector {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.batchLifecycleProjector
}

// GetToolCatalog 返回 MCP Tool Catalog。
func (a *Agent) GetToolCatalog() *mcpcatalog.Catalog {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.toolCatalog == nil {
		a.toolCatalog = newDefaultToolCatalog(a.mcpManager)
	} else if a.mcpManager != nil {
		a.toolCatalog.Refresh(a.mcpManager.ListTools())
	}
	return a.toolCatalog
}

// SetToolCatalog 覆盖默认 Tool Catalog。
func (a *Agent) SetToolCatalog(catalog *mcpcatalog.Catalog) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.toolCatalog = catalog
}

// GetEventBus 返回 runtime event bus。
func (a *Agent) GetEventBus() *runtimeevents.Bus {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.eventBus == nil {
		a.eventBus = runtimeevents.NewBus()
	}
	if a.contextMgr != nil {
		a.contextMgr.Events = a.eventBus
		a.contextMgr.Agent = a.config.Name
	}
	return a.eventBus
}

// SetEventBus 覆盖默认 runtime event bus。
func (a *Agent) SetEventBus(bus *runtimeevents.Bus) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.eventBus = bus
	if a.contextMgr != nil {
		a.contextMgr.Events = bus
		a.contextMgr.Agent = a.config.Name
	}
}

func (a *Agent) emitRuntimeEvent(eventType, sessionID, toolName string, payload map[string]interface{}) {
	traceID := ""
	if payload != nil {
		if value, ok := payload["trace_id"].(string); ok {
			traceID = value
		}
	}
	if bus := a.GetEventBus(); bus != nil {
		bus.Publish(runtimeevents.Event{
			Type:      eventType,
			TraceID:   traceID,
			AgentName: a.config.Name,
			SessionID: sessionID,
			ToolName:  toolName,
			Payload:   payload,
		})
	}
}

// GetPromptBuilder 返回子代理 prompt builder。
func (a *Agent) GetPromptBuilder() *PromptBuilder {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.promptBuild == nil {
		a.promptBuild = NewPromptBuilder()
	}
	return a.promptBuild
}

// SetPromptBuilder 覆盖默认 prompt builder。
func (a *Agent) SetPromptBuilder(builder *PromptBuilder) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.promptBuild = builder
}

// GetToolExecutionPolicy 返回工具执行策略。
func (a *Agent) GetToolExecutionPolicy() *ToolExecutionPolicy {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.toolPolicy
}

// SetToolExecutionPolicy 覆盖工具执行策略。
func (a *Agent) SetToolExecutionPolicy(policy *ToolExecutionPolicy) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.toolPolicy = policy
	// Keep the permission engine's policy in sync so the model-visible tool
	// surface (which reads a.toolPolicy) and the execution path (which reads
	// the engine) can never diverge onto stale policies.
	if a.permEngine != nil {
		a.permEngine.Policy = policy
	}
}

// hasSubagentScheduler returns true if the agent has (or has created) a
// SubagentScheduler. Does not trigger lazy creation.
func (a *Agent) hasSubagentScheduler() bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.subagents != nil
}

// shouldExposeSpawnSubagents returns whether subagent_spawn_batch may appear in
// the model-visible tool surface. Scheduler presence, optional call whitelist,
// and execution policy must all agree.
func shouldExposeSpawnSubagents(a *Agent, callWhitelist []string) bool {
	if a == nil || !a.hasSubagentScheduler() {
		return false
	}
	// Presence alone is not capability. Child factories attach a disabled
	// scheduler as an execution-side guard, but that boundary must also remove
	// the tool from the model-visible surface so a child does not waste a turn
	// attempting a spawn that can never succeed.
	a.mu.RLock()
	scheduler := a.subagents
	a.mu.RUnlock()
	if scheduler == nil || !scheduler.AllowsDelegation() {
		return false
	}
	if !whitelistAdmits(callWhitelist, SpawnSubagentsToolName) {
		return false
	}
	if policy := a.GetToolExecutionPolicy(); policy != nil {
		// The essential allowlist bypass was removed 2026-10-16: the
		// model-visible definition follows the same semantics as AllowTool —
		// an explicit allowlist must opt it in (by name or wildcard pattern),
		// while an explicit deny always hides it.
		if policy.BlockDelegation || policy.DeniesTool(SpawnSubagentsToolName) {
			return false
		}
		if policy.AllowlistEnabled && !policy.AllowsTool(SpawnSubagentsToolName) {
			return false
		}
	}
	return true
}

// SpawnSubagentsToolName 是 agent 侧注册的批量委派入口的**规范名**（模型可见）。
// 命名契约（<domain>_<verb>_<object>）由 internal/toolregistry 的
// subagent_spawn_batch 条目钉住；旧拼写 spawn_subagents 仍作为现役别名保持可调用
// （迁移期 ≥2 个版本）。判断"这次调用是不是该入口"请用
// toolregistry.IsSpellingOf(SpawnSubagentsToolName, name)，不要与字符串字面量比较。
const SpawnSubagentsToolName = "subagent_spawn_batch"

// GetPermissionEngine returns the permission engine.
func (a *Agent) GetPermissionEngine() *PermissionEngine {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.permEngine
}

// SetPermissionEngine sets the permission engine.
func (a *Agent) SetPermissionEngine(engine *PermissionEngine) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.permEngine = engine
	if a.permEngine != nil {
		// Establish a single effective policy: adopt a policy the engine already
		// carries, otherwise bind the agent's current policy to the engine.
		if a.permEngine.Policy != nil {
			a.toolPolicy = a.permEngine.Policy
		} else {
			a.permEngine.Policy = a.toolPolicy
		}
		if a.permEngine.Hooks == nil && a.hookManager != nil {
			a.permEngine.Hooks = a.hookManager
		}
	}
}

// GetToolBroker returns the runtime tool broker.
func (a *Agent) GetToolBroker() *ToolBroker {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.toolBroker
}

// GetMCPManager returns the live tool surface bound to this agent. Hosts use it
// at turn boundaries to synchronize any synthesized execution allowlist with
// tools that finished connecting after agent construction.
func (a *Agent) GetMCPManager() skill.MCPManager {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.mcpManager
}

// SetToolBroker sets the runtime tool broker.
func (a *Agent) SetToolBroker(broker *ToolBroker) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.toolBroker = broker
}

// Close releases resources owned directly by the agent instance.
func (a *Agent) Close() error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	store := a.artifacts
	a.artifacts = nil
	a.outputGate = nil
	a.contextMgr = nil
	a.checkpointMgr = nil
	a.mu.Unlock()
	if store != nil {
		return store.Close()
	}
	return nil
}

// GetHookManager returns the hook manager.
func (a *Agent) GetHookManager() *HookManager {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.hookManager
}

// SetHookManager sets the hook manager.
func (a *Agent) SetHookManager(manager *HookManager) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.hookManager = manager
	if manager != nil {
		manager.SetStatusObserver(func(hook runtimehooks.HookConfig, phase string) {
			payload := map[string]interface{}{
				"hook_id":     hook.ID,
				"event":       string(hook.Event),
				"phase":       phase,
				"source":      hook.Source,
				"source_path": hook.SourcePath,
			}
			if strings.TrimSpace(hook.StatusMessage) != "" {
				payload["status_message"] = hook.StatusMessage
			}
			a.emitRuntimeEvent("hooks.status", "", "", payload)
		})
		manager.SetContextSpiller(func(ctx context.Context, text string, limit int) (string, error) {
			threshold := limit
			if threshold <= 0 {
				threshold = 2500
			}
			if len(text)/4 <= threshold {
				return text, nil
			}
			store := a.GetArtifactStore()
			if store == nil {
				return text, nil
			}
			id, err := store.Put(ctx, artifact.Record{
				SessionID: "",
				ToolName:  "hook_additional_context",
				Summary:   "Hook additional context",
				Content:   text,
				Metadata:  map[string]interface{}{"kind": "hook_additional_context"},
			})
			if err != nil || id == "" {
				return text, err
			}
			return fmt.Sprintf("[hook additional context spilled to artifact %s; use artifact_read with id=%s to inspect it]", id, id), nil
		})
		if a.mcpManager != nil {
			manager.SetMCPToolCaller(func(ctx context.Context, server, tool string, input map[string]interface{}) (interface{}, error) {
				return a.mcpManager.CallTool(ctx, server, tool, input)
			})
		}
		manager.SetAsyncObserver(func(result runtimehooks.AsyncResult) {
			payload := map[string]interface{}{
				"hook_id":     result.Hook.ID,
				"event":       string(result.Hook.Event),
				"source":      result.Hook.Source,
				"source_path": result.Hook.SourcePath,
				"async":       true,
			}
			if result.Err != nil {
				payload["error"] = result.Err.Error()
			}
			if strings.TrimSpace(result.Decision.Message) != "" {
				payload["message"] = result.Decision.Message
			}
			if contextText := result.Decision.ExtraContext["additional_context"]; strings.TrimSpace(contextText) != "" {
				payload["additional_context"] = contextText
			}
			a.emitRuntimeEvent("hooks.async_completed", "", "", payload)
		})
	}
	// Explicit manager replacement always mirrors into the permission engine so
	// permission-request hooks and PreToolUse hooks cannot diverge.
	if a.permEngine != nil {
		a.permEngine.Hooks = manager
	}
}

// GetOutputGateway 获取工具输出治理网关。
func (a *Agent) GetOutputGateway() *output.Gateway {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.outputGate == nil {
		if a.artifacts == nil {
			a.artifacts = newArtifactStore(a.config)
		}
		a.outputGate = newDefaultOutputGateway(a.config, a.artifacts)
	}

	return a.outputGate
}

// SetOutputGateway 覆盖默认的工具输出治理网关。
func (a *Agent) SetOutputGateway(gateway *output.Gateway) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.outputGate = gateway
}

// GetArtifactStore 返回窗口外 artifact store。
func (a *Agent) GetArtifactStore() *artifact.Store {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.artifacts == nil {
		a.artifacts = newArtifactStore(a.config)
	}

	return a.artifacts
}

// GetContextManager 返回上下文治理器。
func (a *Agent) GetContextManager() *contextmgr.Manager {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.contextMgr == nil {
		if a.artifacts == nil {
			a.artifacts = newArtifactStore(a.config)
		}
		a.contextMgr = newDefaultContextManager(a.config, a.artifacts)
	}
	if a.contextMgr != nil {
		a.contextMgr.Events = a.eventBus
		a.contextMgr.Agent = a.config.Name
	}

	return a.contextMgr
}

// SetContextManager 覆盖默认 context manager。
func (a *Agent) SetContextManager(manager *contextmgr.Manager) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.contextMgr = manager
}

// LoadSkills 加载 Skills
func (a *Agent) LoadSkills(dir string) error {
	loader := skill.NewLoader(a.mcpManager)
	skills, err := loader.Load(dir)
	if err != nil {
		return errors.New(errors.ErrSkillLoadFailed,
			fmt.Sprintf("failed to load skills from directory: %s", dir))
	}

	// 注册所有 Skills
	registry := a.skillRouter.Registry()
	var errs []error
	for _, s := range skills {
		if err := registry.Register(s); err != nil {
			errs = append(errs, err)
		}
	}
	a.noteSkillRegistryMutation()

	if len(errs) > 0 {
		return fmt.Errorf("failed to register %d skills: %v", len(errs), errs)
	}

	return nil
}

// RegisterSkill 注册单个 Skill
func (a *Agent) RegisterSkill(s *skill.Skill) error {
	if err := a.skillRouter.Registry().Register(s); err != nil {
		return err
	}
	a.noteSkillRegistryMutation()
	return nil
}

// UnregisterSkill 注销 Skill
func (a *Agent) UnregisterSkill(name string) {
	a.skillRouter.Registry().Unregister(name)
	a.noteSkillRegistryMutation()
}

// GetSkill 获取 Skill
func (a *Agent) GetSkill(name string) (*skill.Skill, bool) {
	return a.skillRouter.Registry().Get(name)
}

// ListSkills 列出所有 Skills
func (a *Agent) ListSkills() []*skill.Skill {
	registry := a.skillRouter.Registry()
	if registry == nil {
		return nil
	}
	summaries := registry.ListSummaries()
	skills := make([]*skill.Skill, 0, len(summaries))
	for _, summary := range summaries {
		if summary == nil {
			continue
		}
		skills = append(skills, summary.ToSkillStub())
	}
	return skills
}

func (a *Agent) buildRequest(prompt string, history []types.Message, includePromptInHistory bool, contextValues map[string]interface{}, reasoningEffort string, thinking *types.ThinkingConfig) *types.Request {
	req := types.NewRequest(prompt)
	if len(history) > 0 {
		req.History = append(req.History, history...)
	}
	req.ReasoningEffort = types.ResolveReasoningEffort(reasoningEffort, contextValues, a.requestOptionsMetadata())
	req.Thinking = types.CloneThinkingConfig(thinking)
	for key, value := range contextValues {
		req.Context[key] = value
	}
	if req.ReasoningEffort != "" {
		req.Metadata.Set("reasoning_effort", req.ReasoningEffort)
		req.Metadata.Set("reasoning", map[string]interface{}{
			"effort": req.ReasoningEffort,
		})
	}
	populatePromptCacheMetadata(req.Metadata, contextValues)
	req.History = mergeConfiguredSystemPrompt(req.History, a.config.SystemPrompt)
	if includePromptInHistory {
		req.AddToHistory(*types.NewUserMessage(prompt))
	}
	return req
}

func (a *Agent) requestOptionsMetadata() map[string]interface{} {
	if a == nil || a.config == nil || len(a.config.Options) == 0 {
		return nil
	}
	return a.config.Options
}

func populatePromptCacheMetadata(metadata types.Metadata, contextValues map[string]interface{}) {
	if metadata == nil || len(contextValues) == 0 {
		return
	}

	for _, key := range []string{
		"prompt_cache_key",
		"session_id",
		"conversation_id",
	} {
		if value, ok := contextValues[key]; ok {
			if text := strings.TrimSpace(fmt.Sprint(value)); text != "" && text != "<nil>" {
				metadata.Set(key, text)
			}
		}
	}
}

func (a *Agent) runWithPreparedRoutes(ctx context.Context, req *types.Request, routes []*skill.RouteResult) (*Result, error) {
	if len(routes) == 0 {
		return a.RunDefaultMode(ctx, req)
	}

	best := routes[0]
	if best.Skill == nil {
		return a.RunDefaultMode(ctx, req)
	}

	return a.executeSkillMode(ctx, req, best.Skill)
}

// Run 执行 Agent（主要入口）
func (a *Agent) Run(ctx context.Context, prompt string) (*Result, error) {
	a.SetRunning(true)
	defer a.SetRunning(false)

	a.ClearErrors()
	a.state.CurrentStep = 0

	req := a.buildRequest(prompt, nil, true, nil, "", nil)

	routes := a.skillRouter.RouteDirect(ctx, prompt)
	return a.runWithPreparedRoutes(ctx, req, routes)
}

// RunWithHistory 带历史记录执行
func (a *Agent) RunWithHistory(ctx context.Context, prompt string, history []types.Message) (*Result, error) {
	a.SetRunning(true)
	defer a.SetRunning(false)

	a.ClearErrors()
	a.state.CurrentStep = 0

	req := a.buildRequest(prompt, history, false, nil, "", nil)

	routes := a.skillRouter.RouteDirect(ctx, prompt)
	return a.runWithPreparedRoutes(ctx, req, routes)
}

// RunWithHistoryAndContext 带历史与上下文执行
func (a *Agent) RunWithHistoryAndContext(ctx context.Context, prompt string, history []types.Message, contextValues map[string]interface{}) (*Result, error) {
	a.SetRunning(true)
	defer a.SetRunning(false)

	a.ClearErrors()
	a.state.CurrentStep = 0

	req := a.buildRequest(prompt, history, false, contextValues, "", nil)

	routes := a.skillRouter.RouteDirect(ctx, prompt)
	return a.runWithPreparedRoutes(ctx, req, routes)
}

// executeSkillMode 执行 Skill 模式
func (a *Agent) executeSkillMode(ctx context.Context, req *types.Request, s *skill.Skill) (*Result, error) {
	skillResult, err := a.skillExec.Execute(ctx, s, req)
	if err != nil {
		return &Result{
			Success:  false,
			Error:    err.Error(),
			Skill:    s.Name,
			Duration: req.Duration,
		}, err
	}

	// 记录到记忆
	if a.config.EnableMemory {
		for _, obs := range skillResult.Observations {
			a.memory.Add(obs)
		}
	}

	// 添加助手消息到历史
	if skillResult.Success {
		assistantMsg := types.NewAssistantMessage(skillResult.Output)
		req.AddToHistory(*assistantMsg)
	}

	return &Result{
		Success:      skillResult.Success,
		Output:       skillResult.Output,
		Observations: skillResult.Observations,
		Skill:        skillResult.SkillName,
		Usage:        skillResult.Usage,
		Duration:     req.Duration,
	}, nil
}

// runDefaultMode 默认执行模式（无 Skill 匹配时）
func (a *Agent) RunDefaultMode(ctx context.Context, req *types.Request) (*Result, error) {
	// 简化实现：返回提示信息
	return &Result{
		Success:  false,
		Output:   "No matching skill found for the request",
		Duration: req.Duration,
	}, nil
}

// Reset 重置 Agent 状态
func (a *Agent) Reset() {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.running = false
	a.state = AgentState{
		Running: false,
		Errors:  make([]string, 0),
	}

	if a.memory != nil {
		a.memory.Clear()
	}
}

// Validate 验证 Agent 配置
func (a *Agent) Validate() error {
	if a.config.Name == "" {
		return errors.New(errors.ErrValidationFailed, "agent name is required")
	}

	if a.config.Model == "" {
		return errors.New(errors.ErrValidationFailed, "model is required")
	}

	return nil
}

// RunReAct 使用 ReAct 循环运行 Agent
func (a *Agent) RunReAct(ctx context.Context, llmRuntime *llm.LLMRuntime, prompt string) (*Result, error) {
	// 创建 ReAct 循环配置
	loopConfig := &LoopReActConfig{
		MaxSteps:             a.config.MaxSteps,
		MaxToolCalls:         a.config.MaxToolCalls,
		MaxRunDuration:       a.config.MaxRunDuration,
		MaxExplorationSteps:  a.config.MaxExplorationSteps,
		MaxRepeatedToolCalls: a.config.MaxRepeatedToolCalls,
		MaxRepeatedPollCalls: a.config.MaxRepeatedPollCalls,
		EnableThought:        true,
		EnableToolCalls:      true,
		EnableParallelTools:  true,
		MaxParallelToolCalls: 4,
		Temperature:          a.config.Temperature,
	}

	// 创建 ReAct 循环
	reactLoop := NewReActLoop(a, llmRuntime, loopConfig)

	// 运行循环
	return reactLoop.Run(ctx, prompt)
}

// RunReActWithConfig 使用自定义配置运行 ReAct Agent
func (a *Agent) RunReActWithConfig(ctx context.Context, llmRuntime *llm.LLMRuntime, prompt string, loopConfig *LoopReActConfig) (*Result, error) {
	if loopConfig == nil {
		loopConfig = &LoopReActConfig{
			MaxSteps:             a.config.MaxSteps,
			MaxToolCalls:         a.config.MaxToolCalls,
			MaxRunDuration:       a.config.MaxRunDuration,
			MaxExplorationSteps:  a.config.MaxExplorationSteps,
			MaxRepeatedToolCalls: a.config.MaxRepeatedToolCalls,
			MaxRepeatedPollCalls: a.config.MaxRepeatedPollCalls,
			EnableThought:        true,
			EnableToolCalls:      true,
			EnableParallelTools:  true,
			MaxParallelToolCalls: 4,
			Temperature:          a.config.Temperature,
		}
	}

	reactLoop := NewReActLoop(a, llmRuntime, loopConfig)
	return reactLoop.Run(ctx, prompt)
}

// RunReActWithSession 使用现有 session 历史运行 ReAct，并将过程回写到 session。
func (a *Agent) RunReActWithSession(ctx context.Context, llmRuntime *llm.LLMRuntime, prompt string, session HistorySession, loopConfig *LoopReActConfig) (*Result, error) {
	if loopConfig == nil {
		loopConfig = &LoopReActConfig{
			MaxSteps:             a.config.MaxSteps,
			MaxToolCalls:         a.config.MaxToolCalls,
			MaxRunDuration:       a.config.MaxRunDuration,
			MaxExplorationSteps:  a.config.MaxExplorationSteps,
			MaxRepeatedToolCalls: a.config.MaxRepeatedToolCalls,
			MaxRepeatedPollCalls: a.config.MaxRepeatedPollCalls,
			EnableThought:        true,
			EnableToolCalls:      true,
			EnableParallelTools:  true,
			MaxParallelToolCalls: 4,
			Temperature:          a.config.Temperature,
		}
	}

	reactLoop := NewReActLoop(a, llmRuntime, loopConfig)
	return reactLoop.RunWithSession(ctx, prompt, session)
}

func newArtifactStore(cfg *Config) *artifact.Store {
	storeCfg := &artifact.StoreConfig{}
	if cfg != nil {
		if cfg.ArtifactStorePath != "" {
			storeCfg.Path = cfg.ArtifactStorePath
		}
		if cfg.Options != nil {
			if path, ok := cfg.Options["artifact_store_path"].(string); ok && path != "" {
				storeCfg.Path = path
			}
			if dsn, ok := cfg.Options["artifact_store_dsn"].(string); ok && dsn != "" {
				storeCfg.DSN = dsn
			}
		}
	}

	store, err := artifact.NewStore(storeCfg)
	if err != nil {
		return nil
	}

	return store
}

func newDefaultOutputGateway(cfg *Config, store *artifact.Store) *output.Gateway {
	return output.NewGateway(store)
}

func newDefaultContextManager(cfg *Config, store *artifact.Store) *contextmgr.Manager {
	profile := ""
	overrides := contextmgr.Budget{}
	strategy := contextmgr.Strategy{}
	if cfg != nil && cfg.Options != nil {
		if value, ok := cfg.Options["context_profile"].(string); ok {
			profile = value
		}
		if value, ok := cfg.Options["context_compaction_mode"].(string); ok && value != "" {
			strategy.CompactionMode = value
		}
		if value, ok := cfg.Options["context_recall_mode"].(string); ok && value != "" {
			strategy.RecallMode = value
		}
		if value, ok := cfg.Options["context_observation_mode"].(string); ok && value != "" {
			strategy.ObservationMode = value
		}
		if value, ok := cfg.Options["context_workspace_mode"].(string); ok && value != "" {
			strategy.WorkspaceMode = value
		}
		// W7 激活切片：知识层注入旋钮（KnowledgeMode = off|signals|broad）。
		// 空值不覆盖 profile 默认（off）；未知值由 ResolveStrategy 归一化 fail
		// closed 到 off。
		if value, ok := cfg.Options["context_knowledge_mode"].(string); ok && value != "" {
			strategy.KnowledgeMode = value
		}
		if value, ok := contextOptionInt(cfg.Options, "context_min_knowledge_query_length"); ok {
			strategy.MinKnowledgeQueryLength = value
		}
		if value, ok := contextOptionFloat(cfg.Options, "context_reuse_confidence_floor"); ok {
			strategy.ReuseConfidenceFloor = value
		}
		if value, ok := contextOptionInt(cfg.Options, "context_min_compaction_messages"); ok {
			strategy.MinCompactionMessages = value
		}
		if value, ok := contextOptionInt(cfg.Options, "context_min_recall_query_length"); ok {
			strategy.MinRecallQueryLength = value
		}
		if value, ok := contextOptionInt(cfg.Options, "context_min_workspace_query_length"); ok {
			strategy.MinWorkspaceQueryLength = value
		}
		if value, ok := contextOptionInt(cfg.Options, "context_ledger_load_limit"); ok {
			strategy.LedgerLoadLimit = value
		}
		if value, ok := contextOptionInt(cfg.Options, "context_max_prompt_tokens"); ok {
			overrides.MaxPromptTokens = value
		}
		if value, ok := contextOptionInt(cfg.Options, "context_max_messages"); ok {
			overrides.MaxMessages = value
		}
		if value, ok := contextOptionInt(cfg.Options, "context_keep_recent_messages"); ok {
			overrides.KeepRecentMessages = value
		}
		if value, ok := contextOptionInt(cfg.Options, "context_max_recall_results"); ok {
			overrides.MaxRecallResults = value
		}
		if value, ok := contextOptionInt(cfg.Options, "context_max_observation_items"); ok {
			overrides.MaxObservationItems = value
		}
		if value, ok := contextOptionInt(cfg.Options, "context_max_project_memory"); ok {
			overrides.MaxProjectMemory = value
		}
		if value, ok := contextOptionInt(cfg.Options, "context_project_memory_tokens"); ok {
			overrides.ProjectMemoryTokens = value
		}
	}
	budget := contextmgr.ResolveBudget(profile, overrides)
	manager := contextmgr.NewManagerWithProfile(profile, budget, store)
	if manager != nil {
		manager.Strategy = contextmgr.ResolveStrategy(profile, strategy)
		attachWorkspaceContext(manager, cfg)
		attachProjectMemory(manager, cfg)
		attachKnowledgePlanner(manager, cfg)
	}
	return manager
}

// attachKnowledgePlanner 注入 W7 激活切片的知识层句柄：装配方在 workspace
// 激活后把句柄放进 `context_knowledge_layer`（建议传 `*knowledge.Layer`——
// 它补齐 WorkspaceVersion 观测；裸 store Planner 会因版本未知 fail-closed
// 全转 Explore）。
//
// nil / 类型不符时一律不注入：`Manager.Knowledge` 保持 nil，配合 off 档的
// 短路（零调用、零注入）保证"默认 off 行为与改动前逐字节一致"。
func attachKnowledgePlanner(manager *contextmgr.Manager, cfg *Config) {
	if manager == nil || cfg == nil || len(cfg.Options) == 0 {
		return
	}
	planner, _ := cfg.Options["context_knowledge_layer"].(knowledge.Planner)
	if planner == nil {
		return
	}
	manager.Knowledge = planner
	// Phase 6 切片 3：Layer 的 store 满足 CompileCacheStore 时启用 compile 层
	// 缓存（键含知识版本/编译器版本；reader 角色只读会被降级直算）。
	if layer, ok := planner.(*knowledge.Layer); ok {
		if cacheStore, ok := layer.Store().(knowledge.CompileCacheStore); ok {
			manager.KnowledgeCache = knowledge.NewCompileCache(cacheStore)
		}
		// Phase 6 切片 5：快照落库（context_snapshots / context_items）；
		// reader 角色首次写入即静默停用（ContextRecorder 内部处理）。
		if snapshotStore, ok := layer.Store().(knowledge.ContextSnapshotStore); ok {
			manager.KnowledgeRecorder = knowledge.NewContextRecorder(snapshotStore)
		}
	}
}

func attachWorkspaceContext(manager *contextmgr.Manager, cfg *Config) {
	if manager == nil || cfg == nil || cfg.Options == nil {
		return
	}
	path, wsCfg := workspaceOptions(cfg.Options)
	if path == "" {
		return
	}
	manager.Workspace = newLazyWorkspaceContextBuilder(path, wsCfg)
}

func attachProjectMemory(manager *contextmgr.Manager, cfg *Config) {
	if manager == nil {
		return
	}
	options := map[string]interface{}{}
	if cfg != nil && cfg.Options != nil {
		options = cfg.Options
	}
	if raw, ok := options["context_project_memory"]; ok {
		switch v := raw.(type) {
		case bool:
			if !v {
				return
			}
		case string:
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "0", "false", "off", "disabled", "no":
				return
			}
		}
	}

	projectRoot := ""
	if path, _ := workspaceOptions(options); path != "" {
		projectRoot = path
	}
	if root := strings.TrimSpace(optionString(options, "project_memory_root")); root != "" {
		// Explicit root overrides workspace-derived path.
		store, err := memorystore.New(memoryConfigFromOptions(options, memorystore.Config{Root: root}))
		if err != nil {
			return
		}
		manager.ProjectMemory = store
		return
	}
	if root := strings.TrimSpace(optionString(options, "project_root")); root != "" {
		projectRoot = root
	}
	profileMemoryDir := strings.TrimSpace(optionString(options, "profile_memory_dir"))
	if projectRoot == "" && profileMemoryDir == "" {
		// Soft-fail: no usable root; leave ProjectMemory unset.
		return
	}
	store, err := memorystore.New(memoryConfigFromOptions(options, memorystore.Config{
		ProjectRoot:      projectRoot,
		ProfileMemoryDir: profileMemoryDir,
	}))
	if err != nil {
		return
	}
	manager.ProjectMemory = store
}

func memoryConfigFromOptions(options map[string]interface{}, base memorystore.Config) memorystore.Config {
	base.Mode = optionString(options, "memory_mode")
	base.StorePath = optionString(options, "memory_store_path")
	base.InjectionMode = optionString(options, "memory_injection_mode")
	base.StaleBehavior = optionString(options, "memory_stale_behavior")
	if enabled, ok := options["memory_redaction_enabled"].(bool); ok {
		base.DisableSecretFilter = !enabled
	}
	if ratio, ok := contextOptionFloat(options, "memory_pinned_budget_ratio"); ok {
		base.PinnedBudgetRatio = ratio
	}
	categoryBudgets := &base.CategoryBudgets
	for _, key := range []string{
		"memory_injection_budget_core",
		"memory_injection_budget_task",
		"memory_injection_budget_retrieved",
		"memory_injection_budget_procedure",
		"memory_injection_budget_reference",
	} {
		if _, ok := options[key]; ok {
			base.CategoryBudgetsEnabled = true
			break
		}
	}
	if ratio, ok := contextOptionFloatValue(options, "memory_injection_budget_core"); ok {
		categoryBudgets.Core = ratio
	}
	if ratio, ok := contextOptionFloatValue(options, "memory_injection_budget_task"); ok {
		categoryBudgets.Task = ratio
	}
	if ratio, ok := contextOptionFloatValue(options, "memory_injection_budget_retrieved"); ok {
		categoryBudgets.Retrieved = ratio
	}
	if ratio, ok := contextOptionFloatValue(options, "memory_injection_budget_procedure"); ok {
		categoryBudgets.Procedure = ratio
	}
	if ratio, ok := contextOptionFloatValue(options, "memory_injection_budget_reference"); ok {
		categoryBudgets.Reference = ratio
	}
	if stageSplit, ok := options["memory_stage_split"].(bool); ok {
		base.DisableStageSplit = !stageSplit
	}
	if raw, ok := options["memory_injection_enabled"]; ok {
		switch value := raw.(type) {
		case bool:
			base.DisableInjection = !value
		case string:
			switch strings.ToLower(strings.TrimSpace(value)) {
			case "0", "false", "off", "disabled", "no":
				base.DisableInjection = true
			}
		}
	}
	if raw, ok := options["memory_manual_enabled"]; ok {
		switch value := raw.(type) {
		case bool:
			base.DisableManual = !value
		case string:
			switch strings.ToLower(strings.TrimSpace(value)) {
			case "0", "false", "off", "disabled", "no":
				base.DisableManual = true
			}
		}
	}
	if raw, ok := options["memory_recall_trace_enabled"]; ok {
		switch value := raw.(type) {
		case bool:
			base.RecallTraceEnabled = value
		case string:
			switch strings.ToLower(strings.TrimSpace(value)) {
			case "1", "true", "on", "enabled", "yes":
				base.RecallTraceEnabled = true
			}
		}
	}
	if rate, ok := contextOptionFloat(options, "memory_recall_trace_sample_rate"); ok {
		base.RecallTraceSampleRate = rate
	}
	return base
}

type lazyWorkspaceContextBuilder struct {
	path    string
	config  *workspace.WorkspaceConfig
	once    sync.Once
	builder *workspace.ContextBuilder
}

func newLazyWorkspaceContextBuilder(path string, config *workspace.WorkspaceConfig) *lazyWorkspaceContextBuilder {
	return &lazyWorkspaceContextBuilder{
		path:   strings.TrimSpace(path),
		config: cloneWorkspaceConfig(config),
	}
}

func (b *lazyWorkspaceContextBuilder) Build(query string) *workspace.WorkspaceContext {
	ctx := emptyWorkspaceContext(query)
	if b == nil || b.path == "" {
		return ctx
	}

	b.once.Do(func() {
		scanner := workspace.NewScanner(b.config)
		scan, err := scanner.Scan(b.path)
		if err != nil {
			return
		}
		b.builder = workspace.NewContextBuilder(scan, nil)
	})
	if b.builder == nil {
		return ctx
	}
	return b.builder.Build(query)
}

func emptyWorkspaceContext(query string) *workspace.WorkspaceContext {
	return &workspace.WorkspaceContext{
		Query:      query,
		References: make(map[string][]workspace.Reference),
	}
}

func cloneWorkspaceConfig(config *workspace.WorkspaceConfig) *workspace.WorkspaceConfig {
	if config == nil {
		return nil
	}
	return &workspace.WorkspaceConfig{
		MaxFileSize:     config.MaxFileSize,
		MaxChunkSize:    config.MaxChunkSize,
		ChunkOverlap:    config.ChunkOverlap,
		IncludePatterns: append([]string(nil), config.IncludePatterns...),
		ExcludePatterns: append([]string(nil), config.ExcludePatterns...),
	}
}

func contextOptionInt(options map[string]interface{}, key string) (int, bool) {
	if len(options) == 0 {
		return 0, false
	}
	switch value := options[key].(type) {
	case int:
		return value, value > 0
	case int32:
		return int(value), value > 0
	case int64:
		return int(value), value > 0
	case float64:
		return int(value), value > 0
	default:
		return 0, false
	}
}

// contextOptionFloat 读取 >0 的浮点 option（如 context_reuse_confidence_floor）；
// 0 / 缺失 / 非法值返回 false（= 不覆盖默认）。
func contextOptionFloat(options map[string]interface{}, key string) (float64, bool) {
	if len(options) == 0 {
		return 0, false
	}
	switch value := options[key].(type) {
	case float64:
		return value, value > 0
	case float32:
		return float64(value), value > 0
	case int:
		return float64(value), value > 0
	case int32:
		return float64(value), value > 0
	case int64:
		return float64(value), value > 0
	default:
		return 0, false
	}
}

// contextOptionFloatValue accepts zero because category budget 0 is an explicit
// way to reserve no budget for a category.
func contextOptionFloatValue(options map[string]interface{}, key string) (float64, bool) {
	if len(options) == 0 {
		return 0, false
	}
	switch value := options[key].(type) {
	case float64:
		return value, true
	case float32:
		return float64(value), true
	case int:
		return float64(value), true
	case int32:
		return float64(value), true
	case int64:
		return float64(value), true
	default:
		return 0, false
	}
}

func workspaceOptions(options map[string]interface{}) (string, *workspace.WorkspaceConfig) {
	if len(options) == 0 {
		return "", nil
	}
	rawPath, _ := options["workspace_path"].(string)
	path := strings.TrimSpace(rawPath)
	if path == "" {
		return "", nil
	}
	cfg := workspace.DefaultWorkspaceConfig()
	if value, ok := optionInt64(options, "workspace_max_file_size"); ok && value > 0 {
		cfg.MaxFileSize = value
	}
	if value, ok := contextOptionInt(options, "workspace_max_chunk_size"); ok && value > 0 {
		cfg.MaxChunkSize = value
	}
	if value, ok := contextOptionInt(options, "workspace_chunk_overlap"); ok && value >= 0 {
		cfg.ChunkOverlap = value
	}
	if includes := optionStringSlice(options, "workspace_include"); len(includes) > 0 {
		cfg.IncludePatterns = includes
	}
	if excludes := optionStringSlice(options, "workspace_exclude"); len(excludes) > 0 {
		cfg.ExcludePatterns = excludes
	}
	return path, cfg
}

func optionInt64(options map[string]interface{}, key string) (int64, bool) {
	if len(options) == 0 {
		return 0, false
	}
	switch value := options[key].(type) {
	case int64:
		return value, value > 0
	case int:
		return int64(value), value > 0
	case int32:
		return int64(value), value > 0
	case float64:
		return int64(value), value > 0
	default:
		return 0, false
	}
}

func optionStringSlice(options map[string]interface{}, key string) []string {
	if len(options) == 0 {
		return nil
	}
	raw, ok := options[key]
	if !ok || raw == nil {
		return nil
	}
	switch typed := raw.(type) {
	case []string:
		return append([]string(nil), typed...)
	case []interface{}:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			text, ok := item.(string)
			if !ok {
				continue
			}
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			out = append(out, text)
		}
		return out
	default:
		return nil
	}
}

func newDefaultToolCatalog(mcpManager skill.MCPManager) *mcpcatalog.Catalog {
	return mcpcatalog.New()
}
