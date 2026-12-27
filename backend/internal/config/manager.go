package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	runtimecontext "github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/errors"
	runtimeexecutor "github.com/wwsheng009/ai-agent-runtime/internal/executor"
	runtimehooks "github.com/wwsheng009/ai-agent-runtime/internal/hooks"
	"github.com/wwsheng009/ai-agent-runtime/internal/knowledge"
	runtimelsp "github.com/wwsheng009/ai-agent-runtime/internal/lsp"
	runtimeobserve "github.com/wwsheng009/ai-agent-runtime/internal/runtimeobserve"
	"gopkg.in/yaml.v3"
)

// RuntimeConfig Skills Runtime 配置
type RuntimeConfig struct {
	Version string `yaml:"version,omitempty" json:"version,omitempty"`

	// Skills 引擎配置
	Agent          AgentConfig               `yaml:"agent" json:"agent"`
	Agents         AgentsConfig              `yaml:"agents" json:"agents"`
	Router         RouterConfig              `yaml:"router" json:"router"`
	Embedding      EmbeddingConfig           `yaml:"embedding" json:"embedding"`
	Workspace      WorkspaceConfig           `yaml:"workspace" json:"workspace"`
	Context        ContextConfig             `yaml:"context" json:"context"`
	Catalog        CatalogConfig             `yaml:"catalog" json:"catalog"`
	Sessions       SessionsConfig            `yaml:"sessions" json:"sessions"`
	Team           TeamConfig                `yaml:"team" json:"team"`
	AgentControl   AgentControlConfig        `yaml:"agentControl" json:"agentControl"`
	Trace          TraceConfig               `yaml:"trace" json:"trace"`
	Hooks          []runtimehooks.HookConfig `yaml:"hooks,omitempty" json:"hooks,omitempty"`
	SessionRuntime SessionRuntimeConfig      `yaml:"sessionRuntime" json:"sessionRuntime"`
	UsageAnalytics UsageAnalyticsConfig      `yaml:"usageAnalytics" json:"usageAnalytics"`
	Artifact       ArtifactConfig            `yaml:"artifact" json:"artifact"`
	Checkpoint     CheckpointConfig          `yaml:"checkpoint" json:"checkpoint"`
	Background     BackgroundConfig          `yaml:"background" json:"background"`
	Images         ImagesConfig              `yaml:"images" json:"images"`
	WebSearch      WebSearchConfig           `yaml:"webSearch" json:"webSearch"`
	Schedule       ScheduleConfig            `yaml:"schedule" json:"schedule"`
	Memory         MemoryConfig              `yaml:"memory" json:"memory"`

	// Shell 决定 agent 用哪个 shell 执行命令（Windows 上优先 POSIX shell，
	// 见 docs/plan/windows-posix-shell-detection-and-config-plan-20261104.md）。
	// 缺省（全零）行为不变：Windows 仍是 pwsh → powershell → cmd。
	Shell runtimeexecutor.ShellConfig `yaml:"shell" json:"shell"`

	// UI 交互式 TUI 渲染/驻留配置（C 档，默认全部关闭：不窗口化、不逐出、
	// 不懒加载，行为与引入前逐字节一致）。
	// 设计：docs/plan/aicli-transcript-residency-and-lazy-history-design-20261020.md §15.1
	UI UIConfig `yaml:"ui" json:"ui"`

	// Goal 控制 /goal 自动续跑（对齐 Codex 语义；2026-10-14 方案：
	// docs/plan/aicli-goal-continuation-codex-alignment-plan-20261014.md）。
	Goal GoalConfig `yaml:"goal" json:"goal"`

	// 性能配置
	Performance PerformanceConfig `yaml:"performance" json:"performance"`

	// Sandbox 配置
	Sandbox runtimeexecutor.SandboxConfig `yaml:"sandbox" json:"sandbox"`

	// 热加载配置
	HotReload HotReloadConfig `yaml:"hotReload" json:"hotReload"`

	// Rollout 配置
	Rollout RolloutConfig `yaml:"rollout" json:"rollout"`

	// Observe Runtime Observation Plane 配置（默认关闭；启用后注册
	// /api/runtime/observe/v1 观测路由并订阅 runtime event bus）。
	Observe runtimeobserve.Config `yaml:"observe" json:"observe"`

	// Knowledge 知识层配置（Phase 0 交付 1）。默认 mode=off：知识层代码可以
	// 存在，但完全不参与任何路径（04 §5 排期铁律 ③）。Workspace 由运行时按
	// 当前工作区注入，不出现在配置文件里。
	Knowledge knowledge.Config `yaml:"knowledge" json:"knowledge"`

	// LSP 语言服务器接入（docs/lsp 02/03）。默认 enabled=false：不主动
	// spawn 任何语言服务器；打开后编辑类工具会在返回文本尾部追加同一文件
	// 的当前诊断（追加语义，见 docs/lsp 03 不变量 I1/I2）。
	LSP runtimelsp.Config `yaml:"lsp" json:"lsp"`
}

// AgentConfig Agent 配置
type AgentConfig struct {
	MaxMaxSteps          int `yaml:"maxSteps" json:"maxSteps"`
	MaxToolCalls         int `yaml:"maxToolCalls" json:"maxToolCalls"`
	MaxExplorationSteps  int `yaml:"maxExplorationSteps" json:"maxExplorationSteps"`
	MaxRepeatedToolCalls int `yaml:"maxRepeatedToolCalls" json:"maxRepeatedToolCalls"`
	// MaxRepeatedPollCalls is the consecutive identical polling/control call
	// count that triggers the soft polling-backoff advisory (P1-7). 0 uses the
	// built-in default (3); negative disables the guard.
	MaxRepeatedPollCalls int           `yaml:"maxRepeatedPollCalls,omitempty" json:"maxRepeatedPollCalls,omitempty"`
	DefaultProvider      string        `yaml:"defaultProvider,omitempty" json:"defaultProvider,omitempty"`
	DefaultModel         string        `yaml:"defaultModel" json:"defaultModel"`
	EnableMemory         bool          `yaml:"enableMemory" json:"enableMemory"`
	EnablePlanning       bool          `yaml:"enablePlanning" json:"enablePlanning"`
	EnableRouter         bool          `yaml:"enableRouter" json:"enableRouter"`
	EnableParallelTools  bool          `yaml:"enableParallelTools" json:"enableParallelTools"`
	MaxMemorySize        int           `yaml:"maxMemorySize" json:"maxMemorySize"`
	MaxParallelToolCalls int           `yaml:"maxParallelToolCalls" json:"maxParallelToolCalls"`
	Timeout              time.Duration `yaml:"timeout" json:"timeout"`
	DefaultPlanningMode  string        `yaml:"defaultPlanningMode,omitempty" json:"defaultPlanningMode,omitempty"`
}

// MemoryConfig 是跨会话长期记忆 v2 的配置。它与 Agent.EnableMemory
// （进程内 observation memory）独立；默认 mode=off，不改变既有行为。
type MemoryConfig struct {
	Mode          string                    `yaml:"mode" json:"mode"`
	Scope         string                    `yaml:"scope" json:"scope"`
	StorePath     string                    `yaml:"storePath" json:"storePath"`
	Manual        MemoryManualConfig        `yaml:"manual" json:"manual"`
	Generation    MemoryGenerationConfig    `yaml:"generation" json:"generation"`
	Consolidation MemoryConsolidationConfig `yaml:"consolidation" json:"consolidation"`
	Core          MemoryCoreConfig          `yaml:"core" json:"core"`
	Injection     MemoryInjectionConfig     `yaml:"injection" json:"injection"`
	Feedback      MemoryFeedbackConfig      `yaml:"feedback" json:"feedback"`
	Retention     MemoryRetentionConfig     `yaml:"retention" json:"retention"`
	Freshness     MemoryFreshnessConfig     `yaml:"freshness" json:"freshness"`
	Redaction     MemoryRedactionConfig     `yaml:"redaction" json:"redaction"`
	Tools         MemoryToolsConfig         `yaml:"tools" json:"tools"`
	Maintenance   MemoryMaintenanceConfig   `yaml:"maintenance" json:"maintenance"`
	Dreaming      MemoryDreamingConfig      `yaml:"dreaming" json:"dreaming"`
}

type MemoryMaintenanceConfig struct {
	CaptureExtraction MemoryCaptureExtractionConfig `yaml:"captureExtraction" json:"captureExtraction"`
	JobDeadlineRepair MemoryJobDeadlineRepairConfig `yaml:"jobDeadlineRepair" json:"jobDeadlineRepair"`
}

type MemoryCaptureExtractionConfig struct {
	Enabled   bool          `yaml:"enabled" json:"enabled"`
	BatchSize int           `yaml:"batchSize" json:"batchSize"`
	Interval  time.Duration `yaml:"interval" json:"interval"`
	// JobTimeout bounds one provider-backed extraction job. It must leave
	// enough headroom for the maintenance stage to persist failure/retry state
	// and stop before the stage deadline.
	JobTimeout time.Duration `yaml:"jobTimeout" json:"jobTimeout"`
}

// MemoryJobDeadlineRepairConfig opts into bounded automatic repair of
// historical non-terminal jobs that predate persisted absolute deadlines.
// It is disabled by default; enabling it in runtime config is the explicit opt-in for periodic state changes.
type MemoryJobDeadlineRepairConfig struct {
	Enabled   bool          `yaml:"enabled" json:"enabled"`
	BatchSize int           `yaml:"batchSize" json:"batchSize"`
	Interval  time.Duration `yaml:"interval" json:"interval"`
}

type MemoryManualConfig struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
}

type MemoryGenerationConfig struct {
	Enabled           bool   `yaml:"enabled" json:"enabled"`
	Trigger           string `yaml:"trigger" json:"trigger"`
	MinIdleHours      int    `yaml:"minIdleHours" json:"minIdleHours"`
	MaxSessionsPerRun int    `yaml:"maxSessionsPerRun" json:"maxSessionsPerRun"`
	MaxRolloutAgeDays int    `yaml:"maxRolloutAgeDays" json:"maxRolloutAgeDays"`
	IncludeSubagents  bool   `yaml:"includeSubagents" json:"includeSubagents"`
	// Provider optionally pins extraction and turn-window summarization to a
	// configured LLM provider. Empty preserves LLMRuntime automatic routing.
	Provider             string                 `yaml:"provider" json:"provider"`
	Model                string                 `yaml:"model" json:"model"`
	ReasoningEffort      string                 `yaml:"reasoningEffort" json:"reasoningEffort"`
	MaxRecordsPerSession int                    `yaml:"maxRecordsPerSession" json:"maxRecordsPerSession"`
	TurnDigest           MemoryTurnDigestConfig `yaml:"turnDigest" json:"turnDigest"`
}

// MemoryDreamingConfig controls the bounded automatic Dreaming scheduler.
// Dreaming only creates reviewable patches; it never applies them. The
// scheduler is opt-in and coalesces while a previous Dreaming patch is pending.
type MemoryDreamingConfig struct {
	Enabled         bool          `yaml:"enabled" json:"enabled"`
	Interval        time.Duration `yaml:"interval" json:"interval"`
	Limit           int           `yaml:"limit" json:"limit"`
	MaxTokens       int           `yaml:"maxTokens" json:"maxTokens"`
	Shadow          bool          `yaml:"shadow" json:"shadow"`
	RetentionDays   int           `yaml:"retentionDays" json:"retentionDays"`
	Provider        string        `yaml:"provider" json:"provider"`
	Model           string        `yaml:"model" json:"model"`
	ReasoningEffort string        `yaml:"reasoningEffort" json:"reasoningEffort"`
}

// MemoryTurnDigestConfig controls the runtime turn outbox introduced for
// crash/terminal-close recovery. It only records bounded turn summaries; it
// never performs LLM extraction at turn end.
type MemoryTurnDigestConfig struct {
	Enabled              bool `yaml:"enabled" json:"enabled"`
	StoreText            bool `yaml:"storeText" json:"storeText"`
	MaxUserChars         int  `yaml:"maxUserChars" json:"maxUserChars"`
	MaxAssistantChars    int  `yaml:"maxAssistantChars" json:"maxAssistantChars"`
	RecoveryOnStartup    bool `yaml:"recoveryOnStartup" json:"recoveryOnStartup"`
	RetentionDays        int  `yaml:"retentionDays" json:"retentionDays"`
	MaxPendingPerSession int  `yaml:"maxPendingPerSession" json:"maxPendingPerSession"`
	MaxTurnsPerBatch     int  `yaml:"maxTurnsPerBatch" json:"maxTurnsPerBatch"`
	MaxBytesPerBatch     int  `yaml:"maxBytesPerBatch" json:"maxBytesPerBatch"`
	MaxDigestsPerRun     int  `yaml:"maxDigestsPerRun" json:"maxDigestsPerRun"`
	ExtractEveryNTurns   int  `yaml:"extractEveryNTurns" json:"extractEveryNTurns"`
	IdleExtractMinutes   int  `yaml:"idleExtractMinutes" json:"idleExtractMinutes"`
	WindowTurns          int  `yaml:"windowTurns" json:"windowTurns"`
	WindowRetentionDays  int  `yaml:"windowRetentionDays" json:"windowRetentionDays"`
	WindowSummaryEnabled bool `yaml:"windowSummaryEnabled" json:"windowSummaryEnabled"`
	// Empty inherits generation.reasoningEffort.
	ReasoningEffort string `yaml:"reasoningEffort" json:"reasoningEffort"`
}

type MemoryConsolidationConfig struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
	// Provider optionally pins project-summary generation to a configured LLM
	// provider. Empty inherits the extraction provider/automatic routing.
	Provider           string `yaml:"provider" json:"provider"`
	Model              string `yaml:"model" json:"model"`
	ReasoningEffort    string `yaml:"reasoningEffort" json:"reasoningEffort"`
	MaxRecords         int    `yaml:"maxRecords" json:"maxRecords"`
	MaxUnusedDays      int    `yaml:"maxUnusedDays" json:"maxUnusedDays"`
	SummaryTokenBudget int    `yaml:"summaryTokenBudget" json:"summaryTokenBudget"`
	IntervalHours      int    `yaml:"intervalHours" json:"intervalHours"`
}

// MemoryCoreConfig controls bounded Core candidate rebuilds. Rebuild does not
// activate a candidate; operators still have to review it explicitly. The
// scheduler is opt-in so enabling memory v2 does not create periodic Core
// candidates unless an operator explicitly enables it.
type MemoryCoreConfig struct {
	Rebuild MemoryCoreRebuildConfig `yaml:"rebuild" json:"rebuild"`
}

type MemoryCoreRebuildConfig struct {
	Enabled      bool          `yaml:"enabled" json:"enabled"`
	Interval     time.Duration `yaml:"interval" json:"interval"`
	MaxRecords   int           `yaml:"maxRecords" json:"maxRecords"`
	MaxUsageRows int           `yaml:"maxUsageRows" json:"maxUsageRows"`
	TokenBudget  int           `yaml:"tokenBudget" json:"tokenBudget"`
}

type MemoryInjectionConfig struct {
	Enabled           bool                    `yaml:"enabled" json:"enabled"`
	Mode              string                  `yaml:"mode" json:"mode"`
	MaxItems          int                     `yaml:"maxItems" json:"maxItems"`
	TokenBudget       int                     `yaml:"tokenBudget" json:"tokenBudget"`
	ExtendedPreset    bool                    `yaml:"extendedPreset" json:"extendedPreset"`
	Budgets           MemoryInjectionBudgets  `yaml:"budgets" json:"budgets"`
	PinnedBudgetRatio float64                 `yaml:"pinnedBudgetRatio" json:"pinnedBudgetRatio"`
	StageSplit        bool                    `yaml:"stageSplit" json:"stageSplit"`
	RecallTrace       MemoryRecallTraceConfig `yaml:"recallTrace" json:"recallTrace"`
}

// MemoryInjectionBudgets are fractional hard caps within the total project
// memory injection budget. Any unallocated fraction is assigned to retrieved.
type MemoryInjectionBudgets struct {
	Core      float64 `yaml:"core" json:"core"`
	Task      float64 `yaml:"task" json:"task"`
	Retrieved float64 `yaml:"retrieved" json:"retrieved"`
	Procedure float64 `yaml:"procedure" json:"procedure"`
	Reference float64 `yaml:"reference" json:"reference"`
}

const (
	// DefaultMemorySummaryTokenBudget is the generation budget for the stable
	// project summary.
	DefaultMemorySummaryTokenBudget = 800
	// memoryInjectionHeadroomTokens is the slack left beyond the hybrid
	// summary cap for pinned/manual, query recall, and estimator variance.
	memoryInjectionHeadroomTokens = 400
	// DefaultMemoryInjectionTokenBudget is derived from the default summary:
	// hybrid reserves at most 50% for summary, so 2x summary is the hard floor;
	// the extra headroom covers pinned/recall/core without letting the default
	// summary be dropped before injection.
	DefaultMemoryInjectionTokenBudget  = 2*DefaultMemorySummaryTokenBudget + memoryInjectionHeadroomTokens
	ExtendedMemoryInjectionTokenBudget = 5000
	MaxMemoryInjectionTokenBudget      = 12000
)

// EffectiveTokenBudget preserves the v2 standard preset. Extended mode opts
// into a larger floor while still honoring an explicitly larger budget.
func (c MemoryInjectionConfig) EffectiveTokenBudget() int {
	budget := c.TokenBudget
	if budget <= 0 {
		budget = DefaultMemoryInjectionTokenBudget
	}
	if c.ExtendedPreset && budget < ExtendedMemoryInjectionTokenBudget {
		return ExtendedMemoryInjectionTokenBudget
	}
	return budget
}

type MemoryRecallTraceConfig struct {
	Enabled       bool    `yaml:"enabled" json:"enabled"`
	SampleRate    float64 `yaml:"sampleRate" json:"sampleRate"`
	RetentionDays int     `yaml:"retentionDays" json:"retentionDays"`
}

type MemoryFeedbackConfig struct {
	CitationEnabled       bool    `yaml:"citationEnabled" json:"citationEnabled"`
	ExposureSampling      float64 `yaml:"exposureSampling" json:"exposureSampling"`
	ExposureRetentionDays int     `yaml:"exposureRetentionDays" json:"exposureRetentionDays"`
}

// MemoryRetentionConfig controls record lifecycle cleanup. Enabled defaults to
// false so upgrading a dogfood store never starts expiring rows implicitly.
// Once enabled, zero day/count values keep that dimension disabled
// (unlimited) rather than silently deleting data.
type MemoryRetentionConfig struct {
	Enabled       bool                       `yaml:"enabled" json:"enabled"`
	CandidateDays int                        `yaml:"candidateDays" json:"candidateDays"`
	EphemeralDays int                        `yaml:"ephemeralDays" json:"ephemeralDays"`
	DeletedDays   int                        `yaml:"deletedDays" json:"deletedDays"`
	AuditDays     int                        `yaml:"auditDays" json:"auditDays"`
	MaxRecords    int                        `yaml:"maxRecords" json:"maxRecords"`
	Classes       MemoryRetentionClassConfig `yaml:"classes" json:"classes"`
}

// MemoryRetentionClassConfig maps record kinds onto the three lifecycle
// classes used by Consolidation and retention. Kinds omitted from every list
// fall back to standard.
type MemoryRetentionClassConfig struct {
	Permanent []string `yaml:"permanent" json:"permanent"`
	Standard  []string `yaml:"standard" json:"standard"`
	Ephemeral []string `yaml:"ephemeral" json:"ephemeral"`
}

// MemoryFreshnessConfig records the freshness policy consumed by extraction
// and retrieval. StaleBehavior=exclude is the safe default; warn only applies
// to low-risk kinds and keeps fact/reference excluded.
type MemoryFreshnessConfig struct {
	Enabled                 bool           `yaml:"enabled" json:"enabled"`
	StaleBehavior           string         `yaml:"staleBehavior" json:"staleBehavior"`
	DefaultTTLDays          int            `yaml:"defaultTtlDays" json:"defaultTtlDays"`
	RevalidateBatchSize     int            `yaml:"revalidateBatchSize" json:"revalidateBatchSize"`
	RevalidateIntervalHours int            `yaml:"revalidateIntervalHours" json:"revalidateIntervalHours"`
	PerKind                 map[string]int `yaml:"perKind" json:"perKind"`
}

// MemoryRedactionConfig controls secret handling before any v2 write. Both
// fields default to true; disabling redaction is an explicit operator choice.
type MemoryRedactionConfig struct {
	Enabled      bool `yaml:"enabled" json:"enabled"`
	DropOnSecret bool `yaml:"dropOnSecret" json:"dropOnSecret"`
}

type MemoryToolsConfig struct {
	Enabled       bool `yaml:"enabled" json:"enabled"`
	AllowForget   bool `yaml:"allowForget" json:"allowForget"`
	AllowCorrect  bool `yaml:"allowCorrect" json:"allowCorrect"`
	AllowRollback bool `yaml:"allowRollback" json:"allowRollback"`
}

// agents.singleWriterMode values: "enforce" (default) keeps the process-wide
// writer fence on; "off" disables writer arbitration entirely.
const (
	SingleWriterModeEnforce = "enforce"
	SingleWriterModeOff     = "off"
)

// AgentsConfig controls lightweight multi-agent collaboration limits.
type AgentsConfig struct {
	MaxThreads int `yaml:"maxThreads" json:"maxThreads"`
	MaxDepth   int `yaml:"maxDepth" json:"maxDepth"`
	// MaxConcurrent caps how many child agents one subagent batch may execute
	// at the same time (the per-batch ceiling handed to
	// agent.SubagentSchedulerConfig.MaxConcurrent). 0 = unset → the built-in
	// default (4, the historical scheduler default). This is the per-batch
	// knob; the process-wide ceiling is MaxThreads, which the hosts apply as
	// one shared concurrency limiter across every scheduler they build (total
	// concurrent children ≤ maxThreads whenever maxThreads > 0; -1 stays
	// "explicitly unlimited" and leaves only the per-batch ceiling in force).
	MaxConcurrent int `yaml:"maxConcurrent,omitempty" json:"maxConcurrent,omitempty"`
	// SingleWriterMode selects the process-wide writer fence for spawned
	// subagents: "enforce" (default) runs at most one writer at a time across
	// every batch of the process unless the writers declare disjoint
	// write_paths; "off" disables the fence (writers still execute one at a
	// time inside a single batch, but different batches may write
	// concurrently). Empty = unset → the default.
	SingleWriterMode string `yaml:"singleWriterMode,omitempty" json:"singleWriterMode,omitempty"`
	// MaxConcurrentQueueDepth / MaxConcurrentQueueTimeoutMs are the opt-in
	// backpressure knobs for a reader wave (plan P1-4 §2). Both default to 0,
	// which preserves the historical behavior: unbounded waiting for a
	// concurrency slot with no queue timeout (P2-8's fail-fast spawn gate is a
	// separate path and is unaffected). When MaxConcurrentQueueDepth > 0, a
	// wave with more than MaxConcurrent+MaxConcurrentQueueDepth reader tasks is
	// rejected before any child starts. When MaxConcurrentQueueTimeoutMs > 0, a
	// task that waits longer than that for a slot fails the batch with a
	// timeout error instead of waiting forever.
	MaxConcurrentQueueDepth     int `yaml:"maxConcurrentQueueDepth,omitempty" json:"maxConcurrentQueueDepth,omitempty"`
	MaxConcurrentQueueTimeoutMs int `yaml:"maxConcurrentQueueTimeoutMs,omitempty" json:"maxConcurrentQueueTimeoutMs,omitempty"`
	DefaultWaitTimeoutMs        int `yaml:"defaultWaitTimeoutMs,omitempty" json:"defaultWaitTimeoutMs,omitempty"`
	// MinWaitTimeoutMs / MaxWaitTimeoutMs bound every model-issued wait window
	// (subagent_wait, subagent_events, and team_wait): no wait path may block
	// longer than MaxWaitTimeoutMs. Timeouts outside the bounds are clamped or
	// rejected depending on WaitTimeoutMode.
	MinWaitTimeoutMs int `yaml:"minWaitTimeoutMs,omitempty" json:"minWaitTimeoutMs,omitempty"`
	MaxWaitTimeoutMs int `yaml:"maxWaitTimeoutMs,omitempty" json:"maxWaitTimeoutMs,omitempty"`
	// WaitTimeoutMode selects the out-of-range behavior: "clamp" (default)
	// pins the request to the nearest bound, "error" rejects it with an
	// actionable message.
	WaitTimeoutMode string `yaml:"waitTimeoutMode,omitempty" json:"waitTimeoutMode,omitempty"`
	// MaxConsecutiveWaitWithoutProgress bounds how many consecutive active
	// wait segments on one parent turn may observe zero obligation progress
	// (no terminal_delta) before the host stops granting new wait windows and
	// returns next_action=suspend (design §16.2/§16.3). 0 uses the shared
	// default (6); a negative value disables the budget. The enforcement never
	// parks a turn by itself: the parent either does independent work or ends
	// the turn, and I1 converts a premature finalize into a turn suspension.
	MaxConsecutiveWaitWithoutProgress int    `yaml:"maxConsecutiveWaitWithoutProgress,omitempty" json:"maxConsecutiveWaitWithoutProgress,omitempty"`
	DefaultForkTurns                  string `yaml:"defaultForkTurns,omitempty" json:"defaultForkTurns,omitempty"`
	// RegistryReconcileInterval is the P2-9 low-frequency consistency sweep
	// cadence for the durable agent registry. 0 uses the shared default (10m);
	// values below 1m are floored by the reconciler so a typo cannot turn the
	// audit into a hot loop.
	RegistryReconcileInterval time.Duration `yaml:"registryReconcileInterval,omitempty" json:"registryReconcileInterval,omitempty"`
	// RegistryReconcileMode selects what the sweep is allowed to do:
	// "observe" (default) only reports drift, "enforce" closes rows whose
	// session is already missing/terminal and marks stale rows stale.
	RegistryReconcileMode string `yaml:"registryReconcileMode,omitempty" json:"registryReconcileMode,omitempty"`
	// RegistryTerminalRetention bounds how long terminal (closed/stale) registry
	// rows and the wake events they produced are kept. 0 uses the shared default
	// (30d), a negative value keeps them forever (opt-out), a positive value is
	// the window. Only rows that are already terminal are pruned, so retention
	// can never touch a child that still holds quota.
	RegistryTerminalRetention time.Duration `yaml:"registryTerminalRetention,omitempty" json:"registryTerminalRetention,omitempty"`
	// ReclaimIdleMs enables idle-child eviction (plan P2-8 方案 3) when > 0:
	// a spawn that already hit maxThreads may close a child whose execution
	// container has been idle for at least this long and then retries once.
	// 0 (default) keeps eviction conservative: only children whose container is
	// provably missing or terminal are reclaimed.
	ReclaimIdleMs int `yaml:"reclaimIdleMs,omitempty" json:"reclaimIdleMs,omitempty"`
	// AutoCloseCompleted is the P1-C 方案 C convergence policy for terminal
	// subagent batches. "off" (default) keeps every child session recoverable
	// and changes nothing; "completed" converges child sessions whose task
	// succeeded when the batch finished without failures; "batch_terminal"
	// does the same for any terminal batch status. Convergence means: an
	// unresolved lifecycle row recommending close is projected for the parent
	// and the child session is closed through the durable control plane
	// (audit + resolution receipt). Non-succeeded terminal children are never
	// auto-closed — a failed/timed-out child is evidence the parent must judge.
	AutoCloseCompleted string `yaml:"autoCloseCompleted,omitempty" json:"autoCloseCompleted,omitempty"`
	// ForkContextEnabled admits task context=fork on subagent_spawn_batch batches
	// and additional agent-creation paths (P2-1', the DSH-borrowing plan):
	// each fork child starts from a frozen snapshot of the parent session's
	// completed turns and inherits the parent route (no provider/model
	// override). Default false = capability not granted: fork requests are
	// refused at spawn admission with SUBAGENT_CAPABILITY_UNSUPPORTED rather
	// than silently degrading to a fresh context (G4 opt-in).
	ForkContextEnabled bool `yaml:"forkContextEnabled,omitempty" json:"forkContextEnabled,omitempty"`
	// OutputSchemaEnabled admits the structured-receipt channel on
	// subagent_spawn_batch batches (P1-2'): report_schema / handoff_in task fields
	// plus the validate-and-degrade decode path. Default false = the fields
	// are rejected at admission and absent from the model-facing schema.
	OutputSchemaEnabled bool `yaml:"outputSchemaEnabled,omitempty" json:"outputSchemaEnabled,omitempty"`
	// IterateGoalEnabled exposes the iterate_goal tool on root agents (P2-2'):
	// a bounded loop of fresh-context child rounds toward one objective with a
	// structured handoff per round and a no-progress stall gate. Default false
	// (the tool is experimental; G4 opt-in).
	IterateGoalEnabled bool `yaml:"iterateGoalEnabled,omitempty" json:"iterateGoalEnabled,omitempty"`
	// ForkMaxSnapshotTokens bounds one fork snapshot (P2-1', task context=fork)
	// in estimated prompt tokens. 0 uses the runtime default (96000). A fork
	// whose completed-turn snapshot exceeds the bound is refused whole
	// (next_action=use_fresh_context_or_raise_agents.fork_max_snapshot_tokens)
	// — never silently truncated.
	ForkMaxSnapshotTokens int `yaml:"forkMaxSnapshotTokens,omitempty" json:"forkMaxSnapshotTokens,omitempty"`
}

// agents.autoCloseCompleted policy values (P1-C 方案 C).
const (
	AutoClosePolicyOff           = "off"
	AutoClosePolicyCompleted     = "completed"
	AutoClosePolicyBatchTerminal = "batch_terminal"
)

// RouterConfig 路由器配置
type RouterConfig struct {
	MinScore        float64 `yaml:"minScore" json:"minScore"`
	MaxResults      int     `yaml:"maxResults" json:"maxResults"`
	CaseSensitive   bool    `yaml:"caseSensitive" json:"caseSensitive"`
	EnableEmbedding bool    `yaml:"enableEmbedding" json:"enableEmbedding"`
	Threshold       float32 `yaml:"threshold" json:"threshold"`
	TopK            int     `yaml:"topK" json:"topK"`
}

// EmbeddingConfig Embedding 配置
type EmbeddingConfig struct {
	Enabled   bool    `yaml:"enabled" json:"enabled"`
	Provider  string  `yaml:"provider" json:"provider"`
	Model     string  `yaml:"model" json:"model"`
	VectorDim int     `yaml:"vectorDim" json:"vectorDim"`
	BatchSize int     `yaml:"batchSize" json:"batchSize"`
	CacheSize int     `yaml:"cacheSize" json:"cacheSize"`
	Threshold float32 `yaml:"threshold" json:"threshold"`
	TopK      int     `yaml:"topK" json:"topK"`
}

// WorkspaceConfig 工作区配置
type WorkspaceConfig struct {
	Enabled      bool     `yaml:"enabled" json:"enabled"`
	Mode         string   `yaml:"mode" json:"mode"`
	Root         string   `yaml:"root" json:"root"`
	Exclude      []string `yaml:"exclude" json:"exclude"`
	Include      []string `yaml:"include" json:"include"`
	MaxFileSize  int64    `yaml:"maxFileSize" json:"maxFileSize"`
	MaxChunkSize int      `yaml:"maxChunkSize" json:"maxChunkSize"`
	ChunkOverlap int      `yaml:"chunkOverlap" json:"chunkOverlap"`
}

type ContextConfig struct {
	Profile                 string `yaml:"profile" json:"profile"`
	CompactionMode          string `yaml:"compactionMode" json:"compactionMode"`
	RecallMode              string `yaml:"recallMode" json:"recallMode"`
	ObservationMode         string `yaml:"observationMode" json:"observationMode"`
	WorkspaceMode           string `yaml:"workspaceMode" json:"workspaceMode"`
	MinCompactionMessages   int    `yaml:"minCompactionMessages" json:"minCompactionMessages"`
	MinRecallQueryLength    int    `yaml:"minRecallQueryLength" json:"minRecallQueryLength"`
	LedgerLoadLimit         int    `yaml:"ledgerLoadLimit" json:"ledgerLoadLimit"`
	MaxPromptTokens         int    `yaml:"maxPromptTokens" json:"maxPromptTokens"`
	FallbackMaxPromptTokens int    `yaml:"fallbackMaxPromptTokens" json:"fallbackMaxPromptTokens"`
	MaxMessages             int    `yaml:"maxMessages" json:"maxMessages"`
	KeepRecentMessages      int    `yaml:"keepRecentMessages" json:"keepRecentMessages"`
	MaxRecallResults        int    `yaml:"maxRecallResults" json:"maxRecallResults"`
	MaxObservationItems     int    `yaml:"maxObservationItems" json:"maxObservationItems"`
	// MaxImageAttachmentTokens bounds the estimated prompt cost of a single
	// image the view tool attaches inline. Zero uses the built-in default
	// (contextmgr budget / 4, capped); negative disables the gate.
	MaxImageAttachmentTokens int `yaml:"maxImageAttachmentTokens,omitempty" json:"maxImageAttachmentTokens,omitempty"`
	// AccountingMode selects the context accounting source: "provider_first"
	// (default, empty) anchors pre-send decisions on provider-reported usage
	// with local estimation for the delta; "estimate_only" restores the legacy
	// estimator-only behavior (kill switch, 2026-10-11 incident fix).
	AccountingMode string `yaml:"accountingMode" json:"accountingMode"`
}

type CatalogConfig struct {
	Backend      string `yaml:"backend" json:"backend"`
	SnapshotPath string `yaml:"snapshotPath" json:"snapshotPath"`
}

// UIConfig 承载交互式 TUI 渲染/驻留配置（C 档）。
type UIConfig struct {
	Residency   ResidencyConfig   `yaml:"residency" json:"residency"`
	LayoutCache LayoutCacheConfig `yaml:"layoutCache" json:"layoutCache"`
}

// ResidencyConfig 是 transcript 驻留降级（C 档）的配置项（设计文档 §15.1）。
// 零值语义 = 未配置 → 由 ui 包使用默认值；夹紧统一在 ui 侧，配置层不复制默认值。
type ResidencyConfig struct {
	// Enabled 使用指针以区分「未配置」与「显式 false」：
	// T10-4 起默认值为 true，若用 bool 则显式 `enabled: false` 与省略无法区分，
	// 回退开关会失效（这正是我们在回退演练里修过的一类"静默 no-op"）。
	Enabled *bool `yaml:"enabled" json:"enabled,omitempty"`
	// EvictPrefix 同理：默认 true（超过驻留预算自动逐出已交付前缀）；
	// 显式 false 可退回“只窗口化、不逐出”的保守档。
	EvictPrefix        *bool   `yaml:"evictPrefix" json:"evictPrefix,omitempty"`
	MaxResidentCells   int     `yaml:"maxResidentCells" json:"maxResidentCells"`
	MaxResidentRows    int     `yaml:"maxResidentRows" json:"maxResidentRows"`
	MaxResidentMiB     int     `yaml:"maxResidentMiB" json:"maxResidentMiB"`
	ViewportMarginRows int     `yaml:"viewportMarginRows" json:"viewportMarginRows"`
	HysteresisCells    int     `yaml:"hysteresisCells" json:"hysteresisCells"`
	EvictHighWater     float64 `yaml:"evictHighWater" json:"evictHighWater"`
	PageCells          int     `yaml:"pageCells" json:"pageCells"`
	PageMiB            int     `yaml:"pageMiB" json:"pageMiB"`
	PrefetchPages      int     `yaml:"prefetchPages" json:"prefetchPages"`
	BodyStore          string  `yaml:"bodyStore" json:"bodyStore"`
}

// LayoutCacheConfig 是三类布局缓存的字节预算（MiB）。
// 零值 = 未配置 → 保留现有硬编码预算；收紧动作在 T3/T8 落地。
type LayoutCacheConfig struct {
	CellRowsMiB     int `yaml:"cellRowsMiB" json:"cellRowsMiB"`
	HistoryPlanMiB  int `yaml:"historyPlanMiB" json:"historyPlanMiB"`
	FoldOmissionMiB int `yaml:"foldOmissionMiB" json:"foldOmissionMiB"`
}

// SessionsConfig configures session history persistence.
type SessionsConfig struct {
	Dir                   string        `yaml:"dir" json:"dir"`
	Backend               string        `yaml:"backend" json:"backend"`
	StorePath             string        `yaml:"storePath" json:"storePath"`
	DefaultUserID         string        `yaml:"defaultUserId" json:"defaultUserId"`
	HistoryPageMessages   int           `yaml:"historyPageMessages" json:"historyPageMessages"`
	HistoryPageBytes      int           `yaml:"historyPageBytes" json:"historyPageBytes"`
	MaxInlineMessageBytes int           `yaml:"maxInlineMessageBytes" json:"maxInlineMessageBytes"`
	SQLiteCacheKiB        int           `yaml:"sqliteCacheKiB" json:"sqliteCacheKiB"`
	BusyTimeout           time.Duration `yaml:"busyTimeout" json:"busyTimeout"`
	TTL                   time.Duration `yaml:"ttl" json:"ttl"`
	CleanupInterval       time.Duration `yaml:"cleanupInterval" json:"cleanupInterval"`
	IdleTimeout           time.Duration `yaml:"idleTimeout" json:"idleTimeout"`
	AutoArchive           bool          `yaml:"autoArchive" json:"autoArchive"`
}

// TraceConfig configures runtime trace exports.
type TraceConfig struct {
	TeamIDLimit int `yaml:"teamIdLimit" json:"teamIdLimit"`
}

// TeamConfig configures the team store persistence.
type TeamConfig struct {
	StorePath    string                 `yaml:"storePath" json:"storePath"`
	StoreDSN     string                 `yaml:"storeDSN" json:"storeDSN"`
	Orchestrator TeamOrchestratorConfig `yaml:"orchestrator" json:"orchestrator"`
}

// TeamOrchestratorConfig controls the host-level loop supervisor.
type TeamOrchestratorConfig struct {
	ReconcileInterval time.Duration   `yaml:"reconcileInterval" json:"reconcileInterval"`
	RestartBackoff    []time.Duration `yaml:"restartBackoff" json:"restartBackoff"`
	MaxRestartBackoff time.Duration   `yaml:"maxRestartBackoff" json:"maxRestartBackoff"`
}

// AgentControlConfig configures cross-workflow AgentControl persistence.
type AgentControlConfig struct {
	StorePath        string `yaml:"storePath" json:"storePath"`
	StoreDSN         string `yaml:"storeDSN" json:"storeDSN"`
	MailboxStorePath string `yaml:"mailboxStorePath" json:"mailboxStorePath"`
	MailboxStoreDSN  string `yaml:"mailboxStoreDSN" json:"mailboxStoreDSN"`
	AgentStorePath   string `yaml:"agentStorePath" json:"agentStorePath"`
	AgentStoreDSN    string `yaml:"agentStoreDSN" json:"agentStoreDSN"`
}

// SessionRuntimeConfig configures persistence for session runtime state/events.
type SessionRuntimeConfig struct {
	StorePath          string `yaml:"storePath" json:"storePath"`
	StoreDSN           string `yaml:"storeDSN" json:"storeDSN"`
	DefaultPersistence string `yaml:"defaultPersistence" json:"defaultPersistence"`
	// LeaseStorePath/LeaseStoreDSN 是跨宿主共享的 session lease 存储。
	// 与 StorePath 分离，避免为了共享互斥锁而合并 runtime state/events。
	LeaseStorePath string `yaml:"leaseStorePath" json:"leaseStorePath"`
	LeaseStoreDSN  string `yaml:"leaseStoreDSN" json:"leaseStoreDSN"`
	// EventPersist 是 P1.5 事件持久化批量化的配置。
	// aicli 与 runtime-server 共用 runtimehost.ResolveEventPersistSettings：
	// 默认启用批量落盘 + AsyncDispatch（LLM 回调链零同步磁盘 I/O，P0-1）；
	// disable=true 是显式回滚开关（回退逐条同步路径）。
	// batchingEnabled/asyncDispatch 保留用于兼容旧配置往返，不再是默认值来源。
	EventPersist EventPersistConfig `yaml:"eventPersist" json:"eventPersist"`
	// ReadPool 是 P1.7 读写双池的灰度配置；默认启用（disable=false），
	// 回滚时置 disable=true（读回落写池，行为与拆分前逐字节一致）。
	ReadPool ReadPoolConfig `yaml:"readPool" json:"readPool"`
}

// UsageAnalyticsConfig controls the shared usage_analytics.sqlite store.
type UsageAnalyticsConfig struct {
	Retention UsageAnalyticsRetentionConfig `yaml:"retention" json:"retention"`
}

// UsageAnalyticsRetentionConfig bounds raw request/tool/turn event retention.
// Session metadata is retained so historical sessions remain discoverable; only
// raw diagnostic rows are pruned and the pre-aggregated counters are rebuilt.
type UsageAnalyticsRetentionConfig struct {
	Enabled   bool          `yaml:"enabled" json:"enabled"`
	Days      int           `yaml:"days" json:"days"`
	Interval  time.Duration `yaml:"interval" json:"interval"`
	BatchSize int           `yaml:"batchSize" json:"batchSize"`
}

// ReadPoolConfig 控制 runtime store 的只读连接池（P1.7）。
// 设计基线见 docs/plan/runtime-store-read-write-pool-split-plan-20260918.md §3.5。
type ReadPoolConfig struct {
	// Disable 关闭拆分（回滚开关）；零值=false 表示启用。
	Disable bool `yaml:"disable" json:"disable"`
	// Size 读池连接上限；<=0 取默认 4。仅文件库（WAL）生效。
	Size int `yaml:"size" json:"size"`
	// BusyTimeout 读连接 busy_timeout；<=0 继承 store 的 BusyTimeout。
	BusyTimeout time.Duration `yaml:"busyTimeout" json:"busyTimeout"`
	// OperationTimeout 单次读操作上限；<=0 取默认 3s（小于写侧 10s）。
	OperationTimeout time.Duration `yaml:"operationTimeout" json:"operationTimeout"`
}

// EventPersistConfig 控制「总线 → session_runtime.sqlite」桥接的批量落盘。
// 设计基线见 docs/plan/runtime-store-event-persistence-batching-and-async-plan-20260918.md §3.5。
type EventPersistConfig struct {
	// Deprecated: 批量默认启用；请使用 disable 显式回退。
	BatchingEnabled bool `yaml:"batchingEnabled" json:"batchingEnabled"`
	// Disable 是 P0-1 的显式回滚开关：true 时两个宿主都关闭批量落盘，
	// 回退逐条同步路径。默认 false=启用。
	Disable         bool          `yaml:"disable" json:"disable"`
	BatchSize       int           `yaml:"batchSize" json:"batchSize"`
	FlushInterval   time.Duration `yaml:"flushInterval" json:"flushInterval"`
	QueueLimit      int           `yaml:"queueLimit" json:"queueLimit"`
	QueueBytesLimit int64         `yaml:"queueBytesLimit" json:"queueBytesLimit"`
	ShutdownTimeout time.Duration `yaml:"shutdownTimeout" json:"shutdownTimeout"`
	// FailMode: "" / "block"（默认，溢出同步落盘）| "drop"（显式丢弃并计数）。
	FailMode string `yaml:"failMode" json:"failMode"`
	// Deprecated: AsyncDispatch 默认随批量落盘启用；disable=true 时一并回退。
	AsyncDispatch bool `yaml:"asyncDispatch" json:"asyncDispatch"`
}

// ArtifactConfig configures persistence for artifacts, context ledger, and checkpoints.
type ArtifactConfig struct {
	StorePath string `yaml:"storePath" json:"storePath"`
	StoreDSN  string `yaml:"storeDSN" json:"storeDSN"`
}

// CheckpointConfig controls checkpoint capture behavior.
// Enabled defaults to false so file-mutation blobs are opt-in.
//
// Storage is Codex-inspired by default when capture is enabled:
//   - storeMode=diff keeps before blobs + hashes (and optional capped diffs), not after fulltext
//   - conversationSnapshot=false avoids duplicating session history into artifacts.sqlite
//   - maxCheckpointsPerSession bounds growth via retention GC after each capture
type CheckpointConfig struct {
	Enabled                  bool   `yaml:"enabled" json:"enabled"`
	MaxFileBytes             int64  `yaml:"maxFileBytes" json:"maxFileBytes"`
	StoreMode                string `yaml:"storeMode" json:"storeMode"` // "diff" (default) | "full"
	ConversationSnapshot     bool   `yaml:"conversationSnapshot" json:"conversationSnapshot"`
	MaxDiffBytes             int64  `yaml:"maxDiffBytes" json:"maxDiffBytes"`
	MaxCheckpointsPerSession int    `yaml:"maxCheckpointsPerSession" json:"maxCheckpointsPerSession"`
}

// Schedule execution modes.
const (
	// ScheduleModeDelegate delivers due reminders through the runtime-server HTTP API.
	ScheduleModeDelegate = "delegate"
	// ScheduleModeEmbedded executes due reminders inside the scheduler daemon.
	ScheduleModeEmbedded = "embedded"
	// ScheduleModeAuto tries delegate, then embedded, then a durable mailbox.
	ScheduleModeAuto = "auto"
)

// ScheduleConfig controls the automation-task (Schedule) subsystem.
type ScheduleConfig struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
	// StorePath overrides the schedule.sqlite path (default <data>/schedule/schedule.sqlite).
	StorePath string `yaml:"storePath" json:"storePath"`
	// DeliveryHistoryDays / DeliveryHistoryRecords bound retained delivery history per task.
	DeliveryHistoryDays    int `yaml:"deliveryHistoryDays" json:"deliveryHistoryDays"`
	DeliveryHistoryRecords int `yaml:"deliveryHistoryRecords" json:"deliveryHistoryRecords"`
	// MaxActivePerSession bounds active reminders per session (0 = unlimited).
	MaxActivePerSession int `yaml:"maxActivePerSession" json:"maxActivePerSession"`
	// MaxDeliveryAttempts bounds delivery retries before a task goes inactive.
	MaxDeliveryAttempts int `yaml:"maxDeliveryAttempts" json:"maxDeliveryAttempts"`
	// MisfireGrace 是一次性任务（after/at）的补发宽限窗口（S4b，§4.4）：
	// 0（缺省）= 不限宽限（总是补发，兼容既有行为）；>0 时逾期超过窗口的
	// 一次性任务不再投递，直接转 inactive 并计入 misfireSkippedTotal。
	// 周期任务（every/daily/weekly/cron）不适用：沿用"停机只补最近一次"。
	MisfireGrace time.Duration `yaml:"misfireGrace" json:"misfireGrace"`
	// Execution selects how due reminders are executed.
	Execution ScheduleExecutionConfig `yaml:"execution" json:"execution"`
	// Driver controls who may compete for the schedule leadership lease
	// (v1.1 federation；见 docs/automation-tasks/mesh-scheduler-federation-design.md §7)。
	Driver ScheduleDriverConfig `yaml:"driver" json:"driver"`
}

// ScheduleExecutionConfig selects the reminder execution mode.
type ScheduleExecutionConfig struct {
	// Mode is one of delegate | embedded | auto (default auto).
	Mode string `yaml:"mode" json:"mode"`
	// RuntimeServerURL is the delegate target.
	RuntimeServerURL string `yaml:"runtimeServerURL" json:"runtimeServerURL"`
	// Profile bounds the tool surface for embedded execution.
	Profile string `yaml:"profile" json:"profile"`
	// MaxConcurrentExecutions bounds embedded concurrent runs (default 1).
	MaxConcurrentExecutions int `yaml:"maxConcurrentExecutions" json:"maxConcurrentExecutions"`
	// MaxTurnDuration bounds one embedded run (default 10m).
	MaxTurnDuration time.Duration `yaml:"maxTurnDuration" json:"maxTurnDuration"`
	// FallbackToMailbox writes a durable mailbox message when delegate/embedded fail.
	FallbackToMailbox bool `yaml:"fallbackToMailbox" json:"fallbackToMailbox"`
}

// Schedule driver roles（v1.1 联盟式调度）：schedule.driver.participants 词表。
const (
	// ScheduleRoleDaemon 是独立守护进程 cmd/scheduled。
	ScheduleRoleDaemon = "daemon"
	// ScheduleRoleRuntimeServer 是 runtime-server 常驻宿主。
	ScheduleRoleRuntimeServer = "runtime-server"
	// ScheduleRoleAICLI 是 aicli 交互宿主（默认不参与，需显式加入）。
	ScheduleRoleAICLI = "aicli"
)

// Driver degraded policies（mesh 根不可用时）。
const (
	ScheduleDriverDegradedStandby    = "standby"
	ScheduleDriverDegradedStandalone = "standalone"
)

// DefaultScheduleDriverLeaseTTL 是 driver 租约的显式寿命：mesh 默认 90s，
// driver 用 30s 换取更快的接管（M3）。
const DefaultScheduleDriverLeaseTTL = 30 * time.Second

// ScheduleDriverConfig 控制调度领导权的参与与降级（联盟式调度 v1.1）。
type ScheduleDriverConfig struct {
	// Participants 是有资格竞争调度租约的角色，按序即优先级；默认
	// [daemon, runtime-server, aicli]（S6：aicli 兜底在岗，最低优先级）。
	Participants []string `yaml:"participants" json:"participants"`
	// LeaseTTL 是 driver 租约寿命（默认 30s；小于 1s 会被 schedulehost 抬到 1s——
	// mesh 租约以秒为存储粒度）。
	LeaseTTL time.Duration `yaml:"leaseTTL" json:"leaseTTL"`
	// StandbyRetry 是待命轮询间隔（默认 min(LeaseTTL/3, 10s)）。
	StandbyRetry time.Duration `yaml:"standbyRetry" json:"standbyRetry"`
	// Degraded 是 mesh 不可用时的策略：standby（fail-closed；宿主默认）|
	// standalone（单机自跑；daemon 默认）。留空 → 按角色取默认。
	Degraded string `yaml:"degraded" json:"degraded"`
}

// DefaultScheduleDriverConfig returns the shipped driver defaults.
func DefaultScheduleDriverConfig() ScheduleDriverConfig {
	return ScheduleDriverConfig{
		// S6：aicli 兜底在岗——交互宿主以最低优先级参与，daemon/runtime-server
		// 在线时自动让位（DeferToHigherPriority），保证「只要有 aicli 开着就有
		// 调度者」。显式配置 participants 时完全覆盖默认值（想把 aicli 排除在
		// 调度外，显式列出 [daemon, runtime-server]）。
		Participants: []string{ScheduleRoleDaemon, ScheduleRoleRuntimeServer, ScheduleRoleAICLI},
		LeaseTTL:     DefaultScheduleDriverLeaseTTL,
	}
}

// DriverAllows reports whether role may compete for the schedule leadership lease.
func (c ScheduleConfig) DriverAllows(role string) bool {
	role = strings.TrimSpace(role)
	if role == "" {
		return false
	}
	list := c.Driver.Participants
	if len(list) == 0 {
		list = DefaultScheduleDriverConfig().Participants
	}
	for _, candidate := range list {
		if strings.EqualFold(strings.TrimSpace(candidate), role) {
			return true
		}
	}
	return false
}

// DriverPriority returns the 1-based position of role in participants (0 = not allowed)。
func (c ScheduleConfig) DriverPriority(role string) int {
	role = strings.TrimSpace(role)
	list := c.Driver.Participants
	if len(list) == 0 {
		list = DefaultScheduleDriverConfig().Participants
	}
	for index, candidate := range list {
		if strings.EqualFold(strings.TrimSpace(candidate), role) {
			return index + 1
		}
	}
	return 0
}

// DriverDegradedPolicy returns the effective degraded policy for role:
// 显式配置优先；留空时 daemon=standalone（历史行为），其余角色=standby（fail-closed）。
func (c ScheduleConfig) DriverDegradedPolicy(role string) string {
	if value := strings.ToLower(strings.TrimSpace(c.Driver.Degraded)); value != "" {
		return value
	}
	if strings.EqualFold(strings.TrimSpace(role), ScheduleRoleDaemon) {
		return ScheduleDriverDegradedStandalone
	}
	return ScheduleDriverDegradedStandby
}

// DefaultScheduleConfig returns the shipped Schedule defaults.
//
// Schedule is enabled by default so the automation-task UI and tools work on a
// fresh installation. Profiles can turn it off via their profile-level
// runtime.yaml (`schedule.enabled: false`); explicit configuration still wins.
func DefaultScheduleConfig() ScheduleConfig {
	return ScheduleConfig{
		Enabled:                true,
		DeliveryHistoryDays:    30,
		DeliveryHistoryRecords: 200,
		MaxDeliveryAttempts:    5,
		Execution: ScheduleExecutionConfig{
			Mode:                    ScheduleModeAuto,
			MaxConcurrentExecutions: 1,
			MaxTurnDuration:         10 * time.Minute,
			FallbackToMailbox:       true,
		},
		Driver: DefaultScheduleDriverConfig(),
	}
}

// WithDefaults fills unset fields with shipped defaults.
func (c ScheduleConfig) WithDefaults() ScheduleConfig {
	def := DefaultScheduleConfig()
	out := c
	if out.DeliveryHistoryDays <= 0 {
		out.DeliveryHistoryDays = def.DeliveryHistoryDays
	}
	if out.DeliveryHistoryRecords <= 0 {
		out.DeliveryHistoryRecords = def.DeliveryHistoryRecords
	}
	if out.MaxDeliveryAttempts <= 0 {
		out.MaxDeliveryAttempts = def.MaxDeliveryAttempts
	}
	if strings.TrimSpace(out.Execution.Mode) == "" {
		out.Execution.Mode = def.Execution.Mode
	}
	if out.Execution.MaxConcurrentExecutions <= 0 {
		out.Execution.MaxConcurrentExecutions = def.Execution.MaxConcurrentExecutions
	}
	if out.Execution.MaxTurnDuration <= 0 {
		out.Execution.MaxTurnDuration = def.Execution.MaxTurnDuration
	}
	if len(out.Driver.Participants) == 0 {
		out.Driver.Participants = append([]string(nil), def.Driver.Participants...)
	}
	if out.Driver.LeaseTTL <= 0 {
		out.Driver.LeaseTTL = def.Driver.LeaseTTL
	}
	return out
}

// GoalConfig 控制 /goal 自动续跑与停止策略（对齐 Codex main 的确定语义，见
// docs/plan/aicli-goal-continuation-codex-alignment-plan-20261014.md）。
type GoalConfig struct {
	// MaxConsecutiveContinuations 是每条用户消息触发的自动续跑轮数安全阀。
	// 0（缺省）= 不限制：goal 为 active 时持续续跑，直到完成/暂停/中断/连续
	// 错误或空转达到容忍阈值（对齐 Codex 的 continue_if_idle 语义）；正整数 =
	// 上限，到达后给用户可见提示且 goal 保持 active（发送任意消息可继续）。
	// 负值按 0 处理。
	MaxConsecutiveContinuations int `yaml:"maxConsecutiveContinuations" json:"maxConsecutiveContinuations"`
	// DefaultTokenBudget 是新建 goal 的默认 token 预算（0=无预算）；仅在新
	// goal 创建时应用（对齐 Codex max_goal_token_budget 的缺省注入）。耗尽后
	// 目标置 budget_limited，可用 /goal budget <n> 提高预算后 resume。
	DefaultTokenBudget int `yaml:"defaultTokenBudget" json:"defaultTokenBudget"`
	// ServerAutoContinuation 启用 runtime-server 进程内的 goal 自动续跑驱动器
	// （2026-10-15 gap 3）：SessionActor 的每个 turn 终态后检查 active goal 并
	// 提交续跑轮，使纯 web/connector 会话与 CLI 同语义。DefaultRuntimeConfig
	// 缺省开启；部署可显式设为 false 关闭。服务端在 CLI 冷却窗内让位并在窗口
	// 结束后延迟接管，避免双驱动。安全阀沿用 MaxConsecutiveContinuations。
	ServerAutoContinuation bool `yaml:"serverAutoContinuation" json:"serverAutoContinuation"`
	// MaxRounds 是新建 goal 的默认总轮数上限（0=不限制，对齐 DSH goal 的
	// maxGoalRounds 缺省注入语义；DSH goal 借鉴 G2，见
	// docs/analysis/dsh-goal-domain-vs-aar-goal-20261017.md §3.1）。仅在新
	// goal 创建时应用；达到上限由驱动器置 blocked（code=round-limit），
	// /goal resume 解除后从当前轮数继续计数。
	MaxRounds int `yaml:"maxRounds" json:"maxRounds"`
}

// BackgroundConfig controls background task persistence.
type BackgroundConfig struct {
	StorePath         string `yaml:"storePath" json:"storePath"`
	StoreDSN          string `yaml:"storeDSN" json:"storeDSN"`
	LogDir            string `yaml:"logDir" json:"logDir"`
	MaxOutputBytes    int    `yaml:"maxOutputBytes" json:"maxOutputBytes"`
	MaxConcurrentJobs int    `yaml:"maxConcurrentJobs" json:"maxConcurrentJobs"`
	// MaxInteractiveSessions bounds live interactive (write_stdin/PTY) sessions.
	// They do not consume maxConcurrentJobs scheduling slots. Default 64 when
	// unset (non-positive falls back to the background manager default,
	// 2026-10-14).
	MaxInteractiveSessions  int             `yaml:"maxInteractiveSessions" json:"maxInteractiveSessions"`
	DefaultTimeout          time.Duration   `yaml:"defaultTimeout" json:"defaultTimeout"`
	MonitorInterval         time.Duration   `yaml:"monitorInterval" json:"monitorInterval"`
	HeartbeatTimeout        time.Duration   `yaml:"heartbeatTimeout" json:"heartbeatTimeout"`
	LaunchMaxAttempts       int             `yaml:"launchMaxAttempts" json:"launchMaxAttempts"`
	RetryBackoff            time.Duration   `yaml:"retryBackoff" json:"retryBackoff"`
	RecoveryMaxAttempts     int             `yaml:"recoveryMaxAttempts" json:"recoveryMaxAttempts"`
	RecoveryBackoffSchedule []time.Duration `yaml:"recoveryBackoffSchedule" json:"recoveryBackoffSchedule"`
	// InstanceID overrides the per-process runtime instance id used for job
	// ownership and leases. Empty generates a fresh id per process
	// (2026-09-28).
	InstanceID string `yaml:"instanceId" json:"instanceId"`
	// LeaseTTL bounds how long jobs stay owned after their owner stops
	// heartbeating (default 60s).
	LeaseTTL time.Duration `yaml:"leaseTTL" json:"leaseTTL"`
	// HeartbeatInterval is how often the owner refreshes its heartbeat and job
	// leases (default 10s).
	HeartbeatInterval time.Duration `yaml:"heartbeatInterval" json:"heartbeatInterval"`
	// QueueTimeout bounds how long a job may stay pending before it becomes
	// terminal "expired" (default 30m; negative disables expiry).
	QueueTimeout time.Duration `yaml:"queueTimeout" json:"queueTimeout"`
	// OrphanReaperInterval is how often terminal jobs are checked for leftover
	// process-tree members and cleaned up (default 30s; non-positive disables
	// the reaper).
	OrphanReaperInterval time.Duration `yaml:"orphanReaperInterval" json:"orphanReaperInterval"`
	// RecoverPendingOnStart re-queues persisted pending jobs when a runtime
	// instance starts. Default false: startup marks them interrupted instead of
	// resurrecting work whose owning process is gone (2026-09-28).
	RecoverPendingOnStart bool `yaml:"recoverPendingOnStart" json:"recoverPendingOnStart"`
}

// ImagesConfig controls HTTP behavior for runtime-generated images.
type ImagesConfig struct {
	CacheMaxAge time.Duration           `yaml:"cacheMaxAge" json:"cacheMaxAge"`
	Generations ImagesGenerationsConfig `yaml:"generations" json:"generations"`
}

// ImagesGenerationsConfig controls defaults for the image generations tool.
type ImagesGenerationsConfig struct {
	DefaultModel        string        `yaml:"default_model" json:"default_model"`
	DefaultSize         string        `yaml:"default_size" json:"default_size"`
	DefaultQuality      string        `yaml:"default_quality" json:"default_quality"`
	DefaultOutputFormat string        `yaml:"default_output_format" json:"default_output_format"`
	RequestTimeout      time.Duration `yaml:"request_timeout" json:"request_timeout"`
	MaxN                int           `yaml:"max_n" json:"max_n"`
}

// WebSearchConfig controls the web_search tool chain and its native-search
// routing (P2-5b/c). All fields are optional; the tool falls back to env vars
// and built-in defaults when a field is zero, so an absent section keeps the
// historical behavior byte-for-byte.
type WebSearchConfig struct {
	// Providers is the fallback chain order (comma separated). The legacy
	// WEB_SEARCH_PROVIDERS env var still wins when set. Empty = built-in
	// default chain ("bing,duckduckgo,bing_cn").
	Providers    string                `yaml:"providers,omitempty" json:"providers,omitempty"`
	DefaultCount int                   `yaml:"defaultCount,omitempty" json:"defaultCount,omitempty"`
	Native       NativeWebSearchConfig `yaml:"native" json:"native"`
	// ChainTimeoutMs caps the whole fallback chain (P1-2). 0 = built-in
	// default (60000); values above 120000 are clamped. The
	// WEB_SEARCH_CHAIN_TIMEOUT_MS env var still wins when set.
	ChainTimeoutMs int `yaml:"chainTimeoutMs,omitempty" json:"chainTimeoutMs,omitempty"`
	// RequestTimeoutMs caps one HTTP request (P1-2). 0 = built-in default
	// (30000); the WEB_SEARCH_REQUEST_TIMEOUT_MS env var still wins.
	RequestTimeoutMs int `yaml:"requestTimeoutMs,omitempty" json:"requestTimeoutMs,omitempty"`
	// StrictMultiQuery selects the multi-query failure semantics (P2-3). false
	// (default) merges partial successes; true aborts the whole call on the
	// first failed query and cancels its siblings (DSH-style).
	StrictMultiQuery bool `yaml:"strictMultiQuery,omitempty" json:"strictMultiQuery,omitempty"`
	// API configures the optional official API providers (P2-4). A provider
	// joins the chain only when it is listed in Providers and its credential
	// resolves; the default chain stays scrape-only.
	API WebSearchAPIConfig `yaml:"api" json:"api"`
}

// WebSearchAPIConfig holds the per-provider settings of the optional official
// API search backends. Empty sections fall back to each provider's default
// endpoint and credential environment variable.
type WebSearchAPIConfig struct {
	DeepSeek   WebSearchAPIProviderConfig `yaml:"deepseek,omitempty" json:"deepseek,omitempty"`
	Brave      WebSearchAPIProviderConfig `yaml:"brave,omitempty" json:"brave,omitempty"`
	Tavily     WebSearchAPIProviderConfig `yaml:"tavily,omitempty" json:"tavily,omitempty"`
	Exa        WebSearchAPIProviderConfig `yaml:"exa,omitempty" json:"exa,omitempty"`
	Perplexity WebSearchAPIProviderConfig `yaml:"perplexity,omitempty" json:"perplexity,omitempty"`
}

// WebSearchAPIProviderConfig is one API provider's resolved-input settings.
type WebSearchAPIProviderConfig struct {
	APIKeyRef string `yaml:"apiKeyRef,omitempty" json:"apiKeyRef,omitempty"`
	// SummaryLimit limits DeepSeek long summaries in the model's text output.
	SummaryLimit int `yaml:"summaryLimit,omitempty" json:"summaryLimit,omitempty"`
	// APIKey is a literal credential override; prefer APIKeyEnv so no secret
	// enters config files.
	APIKey string `yaml:"apiKey,omitempty" json:"apiKey,omitempty"`
	// APIKeyEnv names the environment variable holding the credential; empty
	// uses the provider default (BRAVE_API_KEY / TAVILY_API_KEY /
	// EXA_API_KEY / PERPLEXITY_API_KEY).
	APIKeyEnv string `yaml:"apiKeyEnv,omitempty" json:"apiKeyEnv,omitempty"`
	// BaseURL overrides the provider default endpoint.
	BaseURL string `yaml:"baseURL,omitempty" json:"baseURL,omitempty"`
	// MaxResults caps this backend's per-request result count (0 = provider
	// default).
	MaxResults int `yaml:"maxResults,omitempty" json:"maxResults,omitempty"`
	// Model pins a chat-style backend's model id (Perplexity; empty =
	// provider default "sonar").
	Model string `yaml:"model,omitempty" json:"model,omitempty"`
}

// NativeWebSearchConfig controls native search in web_search. "adapters_only"
// excludes native search even for opted-in models. Otherwise a model can
// override the default: "off", "prefer" when available, or legacy "force"
// (attempt native even when unavailable).
type NativeWebSearchConfig struct {
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
	// Allow lists provider/model glob patterns eligible for native routing
	// (e.g. "deepseek/*"). Empty = no allowlist restriction; eligibility is
	// still gated by the capability bit, credential, and endpoint config.
	Allow []string `yaml:"allow,omitempty" json:"allow,omitempty"`
	// Provider/Model pin the native-search target. Empty provider resolves the
	// current chat default provider (then the providers default); empty model
	// resolves that provider's default model.
	Provider string `yaml:"provider,omitempty" json:"provider,omitempty"`
	Model    string `yaml:"model,omitempty" json:"model,omitempty"`
	// MaxUses caps native web_search tool uses per request (default 5).
	MaxUses int `yaml:"maxUses,omitempty" json:"maxUses,omitempty"`
	// APIKey is a literal credential override; prefer APIKeyEnv or the target
	// provider's configured key so no secret enters config files.
	APIKey string `yaml:"apiKey,omitempty" json:"apiKey,omitempty"`
	// APIKeyEnv names the environment variable holding the credential
	// (default DEEPSEEK_API_KEY); used when neither APIKey nor the provider
	// key resolves.
	APIKeyEnv string `yaml:"apiKeyEnv,omitempty" json:"apiKeyEnv,omitempty"`
	// BaseURL is the Anthropic-compatible Messages base URL ("/messages" is
	// appended). Empty prefers the pinned provider's base URL when that
	// provider speaks the anthropic protocol, then the built-in DeepSeek
	// default.
	BaseURL string `yaml:"baseURL,omitempty" json:"baseURL,omitempty"`
	// APIVersion is the anthropic-version header (default 2023-06-01).
	APIVersion string `yaml:"apiVersion,omitempty" json:"apiVersion,omitempty"`
	// MaxTokens bounds the auxiliary Messages response (default 4096).
	MaxTokens int `yaml:"maxTokens,omitempty" json:"maxTokens,omitempty"`
}

// PerformanceConfig 性能配置
type PerformanceConfig struct {
	MaxConcurrency int           `yaml:"maxConcurrency" json:"maxConcurrency"`
	RequestTimeout time.Duration `yaml:"requestTimeout" json:"requestTimeout"`
	ToolTimeout    time.Duration `yaml:"toolTimeout" json:"toolTimeout"`
	CacheEnabled   bool          `yaml:"cacheEnabled" json:"cacheEnabled"`
	CacheTTL       time.Duration `yaml:"cacheTTL" json:"cacheTTL"`
}

// HotReloadConfig 热加载配置
type HotReloadConfig struct {
	Enabled       bool          `yaml:"enabled" json:"enabled"`
	CheckInterval time.Duration `yaml:"checkInterval" json:"checkInterval"`
	DebounceDelay time.Duration `yaml:"debounceDelay" json:"debounceDelay"`
	WatchPatterns []string      `yaml:"watchPatterns" json:"watchPatterns"`
}

// RolloutConfig 运行时配置灰度发布配置
type RolloutConfig struct {
	Enabled          bool          `yaml:"enabled" json:"enabled"`
	Mode             string        `yaml:"mode" json:"mode"` // canary | progressive
	Percent          int           `yaml:"percent" json:"percent"`
	CandidateVersion string        `yaml:"candidateVersion,omitempty" json:"candidateVersion,omitempty"`
	CandidateFile    string        `yaml:"candidateFile,omitempty" json:"candidateFile,omitempty"`
	StartedAt        time.Time     `yaml:"startedAt,omitempty" json:"startedAt,omitempty"`
	Duration         time.Duration `yaml:"duration,omitempty" json:"duration,omitempty"`
}

// RuntimeManager Runtime 配置管理器
type RuntimeManager struct {
	mu                sync.RWMutex
	config            *RuntimeConfig
	filePath          string
	watchers          []RuntimeWatcher
	history           []RuntimeConfigSnapshot
	candidate         *RuntimeConfig
	candidateFilePath string
}

// RuntimeWatcher Runtime 配置变更监听器
type RuntimeWatcher interface {
	OnRuntimeConfigChange(config *RuntimeConfig) error
}

// NewRuntimeManager 创建 Runtime 配置管理器
func NewRuntimeManager(filePath string) *RuntimeManager {
	config := DefaultRuntimeConfig()

	return &RuntimeManager{
		config:   config,
		filePath: filePath,
	}
}

// DefaultRuntimeConfig 默认 Runtime 配置
func DefaultRuntimeConfig() *RuntimeConfig {
	return &RuntimeConfig{
		Agent: AgentConfig{
			MaxMaxSteps:          0,
			MaxToolCalls:         0,
			MaxExplorationSteps:  0,
			MaxRepeatedToolCalls: 0,
			DefaultProvider:      "",
			DefaultModel:         "claude-3-5-sonnet",
			EnableMemory:         true,
			EnablePlanning:       true,
			EnableRouter:         true,
			EnableParallelTools:  true,
			MaxMemorySize:        1000,
			MaxParallelToolCalls: 4,
			Timeout:              0,
			DefaultPlanningMode:  "",
		},
		Agents: AgentsConfig{
			MaxThreads: 6,
			MaxDepth:   1,
			// P1-4/H12: the per-batch subagent ceiling keeps its historical
			// scheduler default (4) so an absent config changes nothing. The
			// queue knobs stay 0 = backpressure disabled (fail-fast default).
			MaxConcurrent:        4,
			SingleWriterMode:     SingleWriterModeEnforce,
			DefaultWaitTimeoutMs: int((30 * time.Second).Milliseconds()),
			MinWaitTimeoutMs:     int((10 * time.Second).Milliseconds()),
			// Wait-budget hardening (2026-09-26): the built-in active-wait
			// ceiling is 2m, not 1h — a single wait window must not be able to
			// occupy the parent turn for most of an hour. Long waits belong to
			// the suspension path (zero goroutine / zero token).
			MaxWaitTimeoutMs:                  int((2 * time.Minute).Milliseconds()),
			WaitTimeoutMode:                   "clamp",
			MaxConsecutiveWaitWithoutProgress: 6,
			DefaultForkTurns:                  "none",
			// P1-C: the built-in default stays "off" — closing a child session
			// is a user-visible convergence decision, not a silent cleanup.
			AutoCloseCompleted: AutoClosePolicyOff,
			// P2-9: report-only by default; enforce is opt-in once the audit
			// has proven clean on a real deployment.
			RegistryReconcileInterval: 10 * time.Minute,
			RegistryReconcileMode:     "observe",
		},
		Router: RouterConfig{
			MinScore:        0.0,
			MaxResults:      5,
			CaseSensitive:   false,
			EnableEmbedding: true,
			Threshold:       0.5,
			TopK:            5,
		},
		Embedding: EmbeddingConfig{
			Enabled:   true,
			Provider:  "local",
			Model:     "local-hash-v1",
			VectorDim: 768,
			BatchSize: 100,
			CacheSize: 10000,
			Threshold: 0.5,
			TopK:      5,
		},
		Workspace: WorkspaceConfig{
			Root:         ".",
			Exclude:      []string{"node_modules", "vendor", ".git", "dist", "build", "__pycache__"},
			Include:      []string{"*.go", "*.py", "*.js", "*.ts", "*.java", "*.rs", "*.c", "*.cpp"},
			MaxFileSize:  10 * 1024 * 1024, // 10MB
			MaxChunkSize: 5000,
			ChunkOverlap: 200,
		},
		Context: ContextConfig{
			Profile:                 runtimecontext.BudgetProfileBalanced,
			FallbackMaxPromptTokens: runtimecontext.DefaultFallbackMaxPromptTokens,
			// A single inline image may use at most a quarter of the prompt
			// budget; the view tool degrades anything larger to a text note
			// (2026-10-19 incident). Negative disables the gate.
			MaxImageAttachmentTokens: 8000,
		},
		Catalog: CatalogConfig{
			Backend: "memory",
		},
		Sessions: SessionsConfig{Backend: "sqlite"},
		Trace: TraceConfig{
			TeamIDLimit: 0,
		},
		Team: TeamConfig{
			Orchestrator: TeamOrchestratorConfig{
				ReconcileInterval: 5 * time.Second,
				RestartBackoff: []time.Duration{
					time.Second,
					2 * time.Second,
					5 * time.Second,
					10 * time.Second,
					30 * time.Second,
					time.Minute,
				},
				MaxRestartBackoff: 5 * time.Minute,
			},
		},
		Goal:           GoalConfig{ServerAutoContinuation: true},
		AgentControl:   AgentControlConfig{},
		SessionRuntime: SessionRuntimeConfig{},
		UsageAnalytics: UsageAnalyticsConfig{
			Retention: UsageAnalyticsRetentionConfig{
				Enabled:   true,
				Days:      90,
				Interval:  6 * time.Hour,
				BatchSize: 2000,
			},
		},
		Artifact: ArtifactConfig{},
		Checkpoint: CheckpointConfig{
			Enabled:                  false,
			MaxFileBytes:             1 * 1024 * 1024,
			StoreMode:                "diff",
			ConversationSnapshot:     false,
			MaxDiffBytes:             64 * 1024,
			MaxCheckpointsPerSession: 50,
		},
		Background: BackgroundConfig{
			MaxOutputBytes:          1 * 1024 * 1024,
			MaxConcurrentJobs:       4,
			DefaultTimeout:          0,
			MonitorInterval:         250 * time.Millisecond,
			HeartbeatTimeout:        30 * time.Second,
			LaunchMaxAttempts:       3,
			RetryBackoff:            500 * time.Millisecond,
			RecoveryMaxAttempts:     3,
			RecoveryBackoffSchedule: []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 3 * time.Minute, 5 * time.Minute},
			LeaseTTL:                60 * time.Second,
			HeartbeatInterval:       10 * time.Second,
			QueueTimeout:            30 * time.Minute,
			OrphanReaperInterval:    30 * time.Second,
			RecoverPendingOnStart:   false,
		},
		Images: ImagesConfig{
			CacheMaxAge: time.Hour,
			Generations: ImagesGenerationsConfig{
				DefaultModel:        "gpt-image-2",
				DefaultSize:         "1024x1024",
				DefaultQuality:      "medium",
				DefaultOutputFormat: "png",
				RequestTimeout:      5 * time.Minute,
				MaxN:                4,
			},
		},
		WebSearch: WebSearchConfig{
			Native: NativeWebSearchConfig{
				Mode:       "off",
				MaxUses:    5,
				APIKeyEnv:  "DEEPSEEK_API_KEY",
				APIVersion: "2023-06-01",
				MaxTokens:  4096,
			},
			ChainTimeoutMs:   60000,
			RequestTimeoutMs: 30000,
		},
		Performance: PerformanceConfig{
			MaxConcurrency: 10,
			RequestTimeout: 30 * time.Second,
			ToolTimeout:    60 * time.Second,
			CacheEnabled:   true,
			CacheTTL:       5 * time.Minute,
		},
		Sandbox: runtimeexecutor.SandboxConfig{
			Enabled: false,
		},
		HotReload: HotReloadConfig{
			Enabled:       true,
			CheckInterval: 5 * time.Second,
			DebounceDelay: 1 * time.Second,
			WatchPatterns: []string{"*.yaml", "*.yml", "skill.yaml"},
		},
		Rollout: RolloutConfig{
			Enabled: false,
			Mode:    "canary",
			Percent: 0,
		},
		Observe:   runtimeobserve.DefaultConfig(),
		Knowledge: knowledge.DefaultConfig(),
		LSP:       runtimelsp.DefaultConfig(),
		Schedule:  DefaultScheduleConfig(),
		Memory: MemoryConfig{
			Mode:  "off",
			Scope: "project",
			Manual: MemoryManualConfig{
				Enabled: true,
			},
			Generation: MemoryGenerationConfig{
				Enabled:              true,
				Trigger:              "both",
				MinIdleHours:         6,
				MaxSessionsPerRun:    2,
				MaxRolloutAgeDays:    30,
				IncludeSubagents:     false,
				ReasoningEffort:      "low",
				MaxRecordsPerSession: 20,
				TurnDigest: MemoryTurnDigestConfig{
					Enabled:              true,
					StoreText:            true,
					MaxUserChars:         8192,
					MaxAssistantChars:    16384,
					RecoveryOnStartup:    true,
					RetentionDays:        7,
					MaxPendingPerSession: 200,
					MaxTurnsPerBatch:     20,
					MaxBytesPerBatch:     128 * 1024,
					MaxDigestsPerRun:     200,
					ExtractEveryNTurns:   50,
					IdleExtractMinutes:   30,
					WindowTurns:          100,
					WindowRetentionDays:  30,
					WindowSummaryEnabled: true,
				},
			},
			Consolidation: MemoryConsolidationConfig{
				Enabled: true, MaxRecords: 256, MaxUnusedDays: 30,
				SummaryTokenBudget: DefaultMemorySummaryTokenBudget, IntervalHours: 24,
			},
			Core: MemoryCoreConfig{
				Rebuild: MemoryCoreRebuildConfig{
					Enabled: false, Interval: 24 * time.Hour,
					MaxRecords: 32, MaxUsageRows: 200, TokenBudget: 1200,
				},
			},
			Dreaming: MemoryDreamingConfig{
				Enabled: false, Interval: 24 * time.Hour, Limit: 20, MaxTokens: 800,
				RetentionDays: 30,
			},
			Injection: MemoryInjectionConfig{
				Enabled:     true,
				Mode:        "notes",
				MaxItems:    5,
				TokenBudget: DefaultMemoryInjectionTokenBudget,
				Budgets: MemoryInjectionBudgets{
					Core: 0.20, Task: 0.15, Retrieved: 0.40,
					Procedure: 0.15, Reference: 0.10,
				},
				PinnedBudgetRatio: 0.20,
				StageSplit:        true,
				RecallTrace: MemoryRecallTraceConfig{
					Enabled: false, SampleRate: 0.01, RetentionDays: 14,
				},
			},
			Feedback: MemoryFeedbackConfig{
				CitationEnabled:       true,
				ExposureSampling:      1.0,
				ExposureRetentionDays: 30,
			},
			Retention: MemoryRetentionConfig{
				Enabled:       false,
				CandidateDays: 30,
				EphemeralDays: 14,
				DeletedDays:   30,
				AuditDays:     180,
				MaxRecords:    4096,
				Classes: MemoryRetentionClassConfig{
					Permanent: []string{"manual", "pattern", "decision", "correction", "preference"},
					Standard:  []string{"fact", "workflow", "pitfall", "reference", "open_question"},
					Ephemeral: []string{"task_trace", "low_confidence_candidate"},
				},
			},
			Freshness: MemoryFreshnessConfig{
				Enabled:                 true,
				StaleBehavior:           "exclude",
				DefaultTTLDays:          90,
				RevalidateBatchSize:     50,
				RevalidateIntervalHours: 24,
				PerKind: map[string]int{
					"preference": 0, "decision": 0, "correction": 0,
					"workflow": 180, "pitfall": 180,
					"fact": 30, "reference": 30,
					"open_question": 14, "task_trace": 14,
				},
			},
			Redaction: MemoryRedactionConfig{Enabled: true, DropOnSecret: true},
			Tools: MemoryToolsConfig{
				Enabled: false, AllowForget: false, AllowCorrect: false, AllowRollback: false,
			},
			Maintenance: MemoryMaintenanceConfig{
				CaptureExtraction: MemoryCaptureExtractionConfig{
					Enabled: true, BatchSize: 50, Interval: 5 * time.Minute,
					JobTimeout: 90 * time.Second,
				},
				JobDeadlineRepair: MemoryJobDeadlineRepairConfig{
					Enabled: false, BatchSize: 100, Interval: 30 * time.Minute,
				},
			},
		},
	}
}

// Load 从文件加载 Runtime 配置
func (rm *RuntimeManager) Load() error {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	if rm.filePath == "" {
		return nil // 无配置文件，使用默认值
	}

	data, err := os.ReadFile(rm.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // 文件不存在，使用默认配置
		}
		return errors.Wrap(errors.ErrConfigNotFound,
			fmt.Sprintf("failed to read config file: %s", rm.filePath), err)
	}

	config := DefaultRuntimeConfig()
	ext := filepath.Ext(rm.filePath)

	switch ext {
	case ".yaml", ".yml":
		if err := yaml.Unmarshal(data, config); err != nil {
			return errors.Wrap(errors.ErrConfigInvalid, "failed to parse YAML config", err)
		}
	case ".json":
		if err := json.Unmarshal(data, config); err != nil {
			return errors.Wrap(errors.ErrConfigInvalid, "failed to parse JSON config", err)
		}
	default:
		return errors.New(errors.ErrConfigInvalid, fmt.Sprintf("unsupported config format: %s", ext))
	}

	// 验证配置
	if err := ValidateRuntimeConfig(config); err != nil {
		return err
	}
	ensureRuntimeConfigVersion(config)

	rm.config = config
	if err := rm.loadCandidateLocked(); err != nil {
		return err
	}
	rm.recordHistoryLocked(config)
	return nil
}

// LoadDocument 应用一份已经合并好的配置文档（分层启动用）。sourcePath 成为管理器的
// 文件路径；校验、candidate 与 history 行为与 Load 完全一致。
func (rm *RuntimeManager) LoadDocument(raw []byte, sourcePath string) error {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	if sourcePath != "" {
		rm.filePath = sourcePath
	}

	config := DefaultRuntimeConfig()
	if len(raw) > 0 {
		// 分层加载器输出 YAML；YAML 解析器同时接受 JSON。
		if err := yaml.Unmarshal(raw, config); err != nil {
			return errors.Wrap(errors.ErrConfigInvalid, "failed to parse merged runtime config", err)
		}
	}
	if err := ValidateRuntimeConfig(config); err != nil {
		return err
	}
	ensureRuntimeConfigVersion(config)

	rm.config = config
	if err := rm.loadCandidateLocked(); err != nil {
		return err
	}
	rm.recordHistoryLocked(config)
	return nil
}

// Save 保存配置到文件
func (rm *RuntimeManager) Save() error {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	if rm.filePath == "" {
		return errors.New(errors.ErrConfigNotFound, "config file path not set")
	}

	var data []byte
	var err error

	ext := filepath.Ext(rm.filePath)
	switch ext {
	case ".yaml", ".yml":
		data, err = yaml.Marshal(rm.config)
	case ".json":
		data, err = json.MarshalIndent(rm.config, "", "  ")
	default:
		return errors.New(errors.ErrConfigInvalid, fmt.Sprintf("unsupported config format: %s", ext))
	}

	if err != nil {
		return errors.Wrap(errors.ErrConfigInvalid, "failed to marshal config", err)
	}

	// 确保目录存在
	dir := filepath.Dir(rm.filePath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return errors.Wrap(errors.ErrConfigNotFound, "failed to create config directory", err)
	}

	if err := atomicWriteConfigFile(rm.filePath, data, 0644); err != nil {
		return errors.Wrap(errors.ErrConfigInvalid, fmt.Sprintf("failed to write config: %s", rm.filePath), err)
	}

	return nil
}

// atomicWriteConfigFile 原子写配置文件（临时文件 + rename）：
// 多 aicli 实例并发写同一 config.yaml 时避免 read-modify-write 竞态
// 导致的互相覆盖/半文件。
func atomicWriteConfigFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

// Get 获取配置（返回副本）
func (rm *RuntimeManager) Get() *RuntimeConfig {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	configCopy := *rm.config
	return &configCopy
}

// GetFilePath 获取配置文件路径
func (rm *RuntimeManager) GetFilePath() string {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	return rm.filePath
}

// SetFilePath 设置配置文件路径
func (rm *RuntimeManager) SetFilePath(path string) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.filePath = path
}

// Update 更新配置
func (rm *RuntimeManager) Update(config *RuntimeConfig) error {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	// 验证配置
	if err := ValidateRuntimeConfig(config); err != nil {
		return err
	}

	ensureRuntimeConfigVersion(config)
	rm.config = config
	if err := rm.loadCandidateLocked(); err != nil {
		return err
	}
	rm.recordHistoryLocked(config)

	// 通知监听器
	for _, watcher := range rm.watchers {
		if err := watcher.OnRuntimeConfigChange(rm.config); err != nil {
			fmt.Printf("Warning: config watcher failed: %v\n", err)
		}
	}

	return nil
}

// ApplyAgentRuntimeDefaults 把 config.yaml 的默认 provider/model 覆盖进当前
// runtime 配置的 Agent 段（原地修改）。
//
// 背景：actor/回合解析（runtimeapi resolveAgentProvider/resolveAgentModel）读
// Agent.DefaultProvider/DefaultModel，而 DefaultRuntimeConfig 携带内置缺省
// claude-3-5-sonnet——若不在这里覆盖，配置页改的 providers.default_provider
// 永远压不过这个内置值（正是「配了默认 provider 仍报 model_unavailable」的根因）。
// provider 缺省时不改（保持 runtime.yaml 既有语义）；model 跟随 provider 的
// default_model，让「换 provider」端到端生效。
func (rm *RuntimeManager) ApplyAgentRuntimeDefaults(defaultProvider, defaultModel string) {
	if rm == nil {
		return
	}
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if rm.config == nil {
		return
	}
	provider := strings.TrimSpace(defaultProvider)
	if provider != "" {
		rm.config.Agent.DefaultProvider = provider
		if model := strings.TrimSpace(defaultModel); model != "" {
			rm.config.Agent.DefaultModel = model
		}
	}
}

// AddWatcher 添加配置变更监听器
func (rm *RuntimeManager) AddWatcher(watcher RuntimeWatcher) {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	rm.watchers = append(rm.watchers, watcher)
}

// ListHistory 返回版本历史（最新在最后）
func (rm *RuntimeManager) ListHistory() []RuntimeConfigSnapshot {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	result := make([]RuntimeConfigSnapshot, len(rm.history))
	copy(result, rm.history)
	return result
}

// SelectConfigForScope 根据 scopeKey 选择配置（支持 rollout）
func (rm *RuntimeManager) SelectConfigForScope(scopeKey string) *RuntimeConfig {
	config, _ := rm.SelectConfigForScopeWithPath(scopeKey)
	return config
}

// SelectConfigForScopeWithPath 根据 scopeKey 选择配置，并返回该配置对应的文件路径。
func (rm *RuntimeManager) SelectConfigForScopeWithPath(scopeKey string) (*RuntimeConfig, string) {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	active := rm.config
	if active == nil {
		return nil, ""
	}
	if !active.Rollout.Enabled || rm.candidate == nil {
		configCopy := *active
		return &configCopy, rm.filePath
	}
	if !shouldUseCandidate(scopeKey, active.Rollout) {
		configCopy := *active
		return &configCopy, rm.filePath
	}
	configCopy := *rm.candidate
	configFile := rm.candidateFilePath
	if strings.TrimSpace(configFile) == "" {
		configFile = rm.filePath
	}
	return &configCopy, configFile
}

// GetVersion 获取指定版本的配置快照
func (rm *RuntimeManager) GetVersion(version string) (*RuntimeConfigSnapshot, bool) {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	for _, item := range rm.history {
		if item.Version == version {
			return &item, true
		}
	}
	return nil, false
}

// Rollback 将运行时配置回滚到指定版本
func (rm *RuntimeManager) Rollback(version string) error {
	snapshot, ok := rm.GetVersion(version)
	if !ok {
		return errors.New(errors.ErrConfigNotFound, fmt.Sprintf("runtime config version not found: %s", version))
	}
	if snapshot.Config == nil {
		return errors.New(errors.ErrConfigInvalid, "runtime config snapshot is nil")
	}
	return rm.Update(snapshot.Config)
}

// GetAgentConfig 获取 Agent 配置
func (rm *RuntimeManager) GetAgentConfig() AgentConfig {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	return rm.config.Agent
}

// GetRouterConfig 获取路由器配置
func (rm *RuntimeManager) GetRouterConfig() RouterConfig {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	return rm.config.Router
}

// GetEmbeddingConfig 获取 Embedding 配置
func (rm *RuntimeManager) GetEmbeddingConfig() EmbeddingConfig {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	return rm.config.Embedding
}

// GetWorkspaceConfig 获取 Workspace 配置
func (rm *RuntimeManager) GetWorkspaceConfig() WorkspaceConfig {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	return rm.config.Workspace
}

// ValidateRuntimeConfig 验证 Runtime 配置
func ValidateRuntimeConfig(config *RuntimeConfig) error {
	if err := ValidateAgentConfig(&config.Agent); err != nil {
		return err
	}
	if err := ValidateAgentsConfig(&config.Agents); err != nil {
		return err
	}
	if err := ValidateRouterConfig(&config.Router); err != nil {
		return err
	}
	if err := ValidateEmbeddingConfig(&config.Embedding); err != nil {
		return err
	}
	if err := ValidatePerformanceConfig(&config.Performance); err != nil {
		return err
	}
	if err := ValidateContextConfig(&config.Context); err != nil {
		return err
	}
	if err := ValidateWorkspaceConfig(&config.Workspace); err != nil {
		return err
	}
	if err := ValidateCatalogConfig(&config.Catalog); err != nil {
		return err
	}
	if err := ValidateSessionsConfig(&config.Sessions); err != nil {
		return err
	}
	if err := ValidateTeamConfig(&config.Team); err != nil {
		return err
	}
	if err := ValidateAgentControlConfig(&config.AgentControl); err != nil {
		return err
	}
	if err := ValidateSessionRuntimeConfig(&config.SessionRuntime); err != nil {
		return err
	}
	if err := ValidateUsageAnalyticsConfig(&config.UsageAnalytics); err != nil {
		return err
	}
	if err := ValidateArtifactConfig(&config.Artifact); err != nil {
		return err
	}
	if err := ValidateTraceConfig(&config.Trace); err != nil {
		return err
	}
	if err := ValidateCheckpointConfig(&config.Checkpoint); err != nil {
		return err
	}
	if err := ValidateBackgroundConfig(&config.Background); err != nil {
		return err
	}
	if err := ValidateHookConfig(config.Hooks); err != nil {
		return err
	}
	if err := ValidateSandboxConfig(&config.Sandbox); err != nil {
		return err
	}
	if err := ValidateShellRuntimeConfig(&config.Shell); err != nil {
		return err
	}
	if err := ValidateRolloutConfig(&config.Rollout, config.Version); err != nil {
		return err
	}
	if err := ValidateKnowledgeConfig(&config.Knowledge); err != nil {
		return err
	}
	if err := ValidateMemoryConfig(&config.Memory); err != nil {
		return err
	}
	return nil
}

// ValidateMemoryConfig 只校验 v2 长期记忆配置；Agent.EnableMemory 仍由
// ValidateAgentConfig 管理，两者不共享开关。
func ValidateMemoryConfig(config *MemoryConfig) error {
	if config == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(config.Mode)) {
	case "", "off", "shadow", "on":
	default:
		return errors.New(errors.ErrValidationFailed, "memory.mode must be off, shadow, or on")
	}
	switch strings.ToLower(strings.TrimSpace(config.Scope)) {
	case "", "project":
	default:
		return errors.New(errors.ErrValidationFailed, "memory.scope currently supports only project; user scope is not implemented")
	}
	switch strings.ToLower(strings.TrimSpace(config.Injection.Mode)) {
	case "", "summary", "hybrid", "notes":
	default:
		return errors.New(errors.ErrValidationFailed, "memory.injection.mode must be summary, hybrid, or notes")
	}
	switch strings.ToLower(strings.TrimSpace(config.Generation.Trigger)) {
	case "", "idle", "session_end", "both", "manual", "turn_threshold", "task_completion":
	default:
		return errors.New(errors.ErrValidationFailed, "memory.generation.trigger must be idle, session_end, both, manual, turn_threshold, or task_completion")
	}
	capture := config.Maintenance.CaptureExtraction
	if capture.BatchSize < 0 || capture.BatchSize > 1000 {
		return errors.New(errors.ErrValidationFailed, "memory.maintenance.captureExtraction.batchSize must be between 0 and 1000")
	}
	if capture.Interval < 0 {
		return errors.New(errors.ErrValidationFailed, "memory.maintenance.captureExtraction.interval cannot be negative")
	}
	if capture.JobTimeout < 0 || capture.JobTimeout > 10*time.Minute {
		return errors.New(errors.ErrValidationFailed, "memory.maintenance.captureExtraction.jobTimeout must be between 0 and 10m")
	}
	deadlineRepair := config.Maintenance.JobDeadlineRepair
	if deadlineRepair.BatchSize < 0 || deadlineRepair.BatchSize > 500 {
		return errors.New(errors.ErrValidationFailed, "memory.maintenance.jobDeadlineRepair.batchSize must be between 0 and 500")
	}
	if deadlineRepair.Interval < 0 {
		return errors.New(errors.ErrValidationFailed, "memory.maintenance.jobDeadlineRepair.interval cannot be negative")
	}
	if config.Generation.MinIdleHours < 0 || config.Generation.MaxSessionsPerRun < 0 ||
		config.Generation.MaxRolloutAgeDays < 0 || config.Generation.MaxRecordsPerSession < 0 {
		return errors.New(errors.ErrValidationFailed, "memory.generation limits cannot be negative")
	}
	if config.Generation.TurnDigest.MaxUserChars < 0 || config.Generation.TurnDigest.MaxAssistantChars < 0 ||
		config.Generation.TurnDigest.RetentionDays < 0 || config.Generation.TurnDigest.MaxPendingPerSession < 0 ||
		config.Generation.TurnDigest.MaxTurnsPerBatch < 0 || config.Generation.TurnDigest.MaxBytesPerBatch < 0 ||
		config.Generation.TurnDigest.MaxDigestsPerRun < 0 || config.Generation.TurnDigest.ExtractEveryNTurns < 0 ||
		config.Generation.TurnDigest.IdleExtractMinutes < 0 || config.Generation.TurnDigest.WindowTurns < 0 ||
		config.Generation.TurnDigest.WindowRetentionDays < 0 {
		return errors.New(errors.ErrValidationFailed, "memory.generation.turnDigest limits cannot be negative")
	}
	if config.Consolidation.MaxRecords < 0 || config.Consolidation.MaxUnusedDays < 0 ||
		config.Consolidation.SummaryTokenBudget < 0 || config.Consolidation.IntervalHours < 0 {
		return errors.New(errors.ErrValidationFailed, "memory.consolidation limits cannot be negative")
	}
	coreRebuild := config.Core.Rebuild
	if coreRebuild.Interval < 0 ||
		coreRebuild.MaxRecords < 0 || coreRebuild.MaxRecords > 64 ||
		coreRebuild.MaxUsageRows < 0 || coreRebuild.MaxUsageRows > 500 ||
		coreRebuild.TokenBudget < 0 || coreRebuild.TokenBudget > 4000 {
		return errors.New(errors.ErrValidationFailed, "memory.core.rebuild limits exceed safe bounds")
	}
	if config.Injection.MaxItems < 0 {
		return errors.New(errors.ErrValidationFailed, "memory.injection.maxItems cannot be negative")
	}
	if config.Injection.TokenBudget < 0 ||
		config.Injection.TokenBudget > MaxMemoryInjectionTokenBudget {
		return errors.New(errors.ErrValidationFailed, "memory.injection token budget must be between 0 and 12000")
	}
	budgets := config.Injection.Budgets
	budgetRatios := []float64{budgets.Core, budgets.Task, budgets.Retrieved, budgets.Procedure, budgets.Reference}
	budgetRatioSum := 0.0
	for _, ratio := range budgetRatios {
		if ratio < 0 || ratio > 1 {
			return errors.New(errors.ErrValidationFailed, "memory.injection.budgets ratios must be between 0 and 1")
		}
		budgetRatioSum += ratio
	}
	if budgetRatioSum > 1.0000001 {
		return errors.New(errors.ErrValidationFailed, "memory.injection.budgets ratios cannot sum to more than 1")
	}
	if config.Injection.PinnedBudgetRatio < 0 || config.Injection.PinnedBudgetRatio > 1 {
		return errors.New(errors.ErrValidationFailed, "memory.injection.pinnedBudgetRatio must be between 0 and 1")
	}
	if config.Injection.RecallTrace.SampleRate < 0 || config.Injection.RecallTrace.SampleRate > 1 {
		return errors.New(errors.ErrValidationFailed, "memory.injection.recallTrace.sampleRate must be between 0 and 1")
	}
	if config.Injection.RecallTrace.RetentionDays < 0 {
		return errors.New(errors.ErrValidationFailed, "memory.injection.recallTrace.retentionDays cannot be negative")
	}
	if config.Feedback.ExposureSampling < 0 || config.Feedback.ExposureSampling > 1 {
		return errors.New(errors.ErrValidationFailed, "memory.feedback.exposureSampling must be between 0 and 1")
	}
	if config.Feedback.ExposureRetentionDays < 0 {
		return errors.New(errors.ErrValidationFailed, "memory.feedback.exposureRetentionDays cannot be negative")
	}
	if config.Retention.CandidateDays < 0 || config.Retention.EphemeralDays < 0 || config.Retention.DeletedDays < 0 ||
		config.Retention.AuditDays < 0 || config.Retention.MaxRecords < 0 {
		return errors.New(errors.ErrValidationFailed, "memory.retention limits cannot be negative")
	}
	classOwner := make(map[string]string)
	for class, kinds := range map[string][]string{
		"permanent": config.Retention.Classes.Permanent,
		"standard":  config.Retention.Classes.Standard,
		"ephemeral": config.Retention.Classes.Ephemeral,
	} {
		for _, kind := range kinds {
			kind = strings.ToLower(strings.TrimSpace(kind))
			if kind == "" {
				return errors.New(errors.ErrValidationFailed, "memory.retention.classes cannot contain an empty kind")
			}
			if previous, ok := classOwner[kind]; ok && previous != class {
				return errors.New(errors.ErrValidationFailed,
					"memory.retention.classes kind "+kind+" appears in both "+previous+" and "+class)
			}
			classOwner[kind] = class
		}
	}
	switch strings.ToLower(strings.TrimSpace(config.Freshness.StaleBehavior)) {
	case "", "exclude", "warn":
	default:
		return errors.New(errors.ErrValidationFailed, "memory.freshness.staleBehavior must be exclude or warn")
	}
	if config.Freshness.DefaultTTLDays < 0 || config.Freshness.RevalidateBatchSize < 0 ||
		config.Freshness.RevalidateIntervalHours < 0 {
		return errors.New(errors.ErrValidationFailed, "memory.freshness limits cannot be negative")
	}
	for kind, days := range config.Freshness.PerKind {
		if days < 0 {
			return errors.New(errors.ErrValidationFailed, "memory.freshness.perKind."+kind+" cannot be negative")
		}
	}
	return nil
}

// ValidateKnowledgeConfig 校验知识层配置。
//
// 只校验能从配置文件读到的部分：mode 必须可解析、限额不能为负。workspace 由
// 运行时注入（knowledge.Config.Workspace 带 `yaml:"-"`），因此不在这里要求；
// mode != off 却没有 workspace 的错误由 knowledge.Open 在真正启用时报出。
func ValidateKnowledgeConfig(config *knowledge.Config) error {
	if config == nil {
		return nil
	}
	if _, err := knowledge.ParseMode(string(config.Mode)); err != nil {
		return errors.New(errors.ErrValidationFailed, "knowledge mode must be off, shadow, or on")
	}
	if config.MaxFileBytes < 0 || config.MaxDBSizeMB < 0 {
		return errors.New(errors.ErrValidationFailed, "knowledge limits cannot be negative")
	}
	// Phase 3（06 §4 Phase 3）：code_tools 只接受 off|on（默认 off）。
	if _, err := knowledge.ParseCodeTools(config.CodeTools); err != nil {
		return errors.New(errors.ErrValidationFailed, "knowledge code_tools must be off or on")
	}
	// ADR-0004 §4.4：tools.stale_reader 只接受 on|off（缺省 on = 分级生效）。
	if _, err := knowledge.ParseStaleReader(config.Tools.StaleReader); err != nil {
		return errors.New(errors.ErrValidationFailed, "knowledge tools.stale_reader must be off or on")
	}
	// Phase 5 交付 1：watch（fsnotify 第三类变更源）只接受 off|on（默认 off）。
	if _, err := knowledge.ParseWatch(config.Watch); err != nil {
		return errors.New(errors.ErrValidationFailed, "knowledge watch must be off or on")
	}
	return nil
}

func ValidateCatalogConfig(config *CatalogConfig) error {
	if config == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(config.Backend)) {
	case "", "memory", "file", "sqlite":
	default:
		return errors.New(errors.ErrValidationFailed, "catalog backend must be memory, file, or sqlite")
	}
	backend := strings.ToLower(strings.TrimSpace(config.Backend))
	if (backend == "file" || backend == "sqlite") && strings.TrimSpace(config.SnapshotPath) == "" {
		return errors.New(errors.ErrValidationFailed, "catalog snapshotPath is required for file/sqlite backend")
	}
	return nil
}

// ValidateSessionsConfig validates session storage configuration.
func ValidateSessionsConfig(config *SessionsConfig) error {
	if config == nil {
		return nil
	}
	backend := strings.ToLower(strings.TrimSpace(config.Backend))
	if backend != "" && backend != "file" && backend != "sqlite" {
		return errors.New(errors.ErrValidationFailed, "sessions backend must be file or sqlite")
	}
	if config.HistoryPageMessages < 0 || config.HistoryPageBytes < 0 || config.MaxInlineMessageBytes < 0 || config.SQLiteCacheKiB < 0 {
		return errors.New(errors.ErrValidationFailed, "session storage memory and inline byte limits cannot be negative")
	}
	return nil
}

// ValidateTeamConfig validates team persistence configuration.
func ValidateTeamConfig(config *TeamConfig) error {
	if config == nil {
		return nil
	}
	if strings.TrimSpace(config.StorePath) != "" && strings.TrimSpace(config.StoreDSN) != "" {
		return errors.New(errors.ErrValidationFailed, "team storePath and storeDSN cannot both be set")
	}
	if config.Orchestrator.ReconcileInterval < 0 {
		return errors.New(errors.ErrValidationFailed, "team.orchestrator.reconcileInterval cannot be negative")
	}
	for _, delay := range config.Orchestrator.RestartBackoff {
		if delay <= 0 {
			return errors.New(errors.ErrValidationFailed, "team.orchestrator.restartBackoff values must be positive")
		}
	}
	if config.Orchestrator.MaxRestartBackoff < 0 {
		return errors.New(errors.ErrValidationFailed, "team.orchestrator.maxRestartBackoff cannot be negative")
	}
	return nil
}

// ValidateAgentControlConfig validates global AgentControl persistence
// configuration.
func ValidateAgentControlConfig(config *AgentControlConfig) error {
	if config == nil {
		return nil
	}
	if strings.TrimSpace(config.StorePath) != "" && strings.TrimSpace(config.StoreDSN) != "" {
		return errors.New(errors.ErrValidationFailed, "agentControl storePath and storeDSN cannot both be set")
	}
	if strings.TrimSpace(config.MailboxStorePath) != "" && strings.TrimSpace(config.MailboxStoreDSN) != "" {
		return errors.New(errors.ErrValidationFailed, "agentControl mailboxStorePath and mailboxStoreDSN cannot both be set")
	}
	if strings.TrimSpace(config.AgentStorePath) != "" && strings.TrimSpace(config.AgentStoreDSN) != "" {
		return errors.New(errors.ErrValidationFailed, "agentControl agentStorePath and agentStoreDSN cannot both be set")
	}
	return nil
}

// ValidateSessionRuntimeConfig validates session runtime persistence configuration.
func ValidateSessionRuntimeConfig(config *SessionRuntimeConfig) error {
	if config == nil {
		return nil
	}
	if strings.TrimSpace(config.StorePath) != "" && strings.TrimSpace(config.StoreDSN) != "" {
		return errors.New(errors.ErrValidationFailed, "sessionRuntime storePath and storeDSN cannot both be set")
	}
	if strings.TrimSpace(config.LeaseStorePath) != "" && strings.TrimSpace(config.LeaseStoreDSN) != "" {
		return errors.New(errors.ErrValidationFailed, "sessionRuntime leaseStorePath and leaseStoreDSN cannot both be set")
	}
	switch strings.ToLower(strings.TrimSpace(config.DefaultPersistence)) {
	case "", "memory", "file":
	default:
		return errors.New(errors.ErrValidationFailed, "sessionRuntime.defaultPersistence must be one of memory or file")
	}
	return nil
}

// ValidateUsageAnalyticsConfig validates automatic retention bounds.
func ValidateUsageAnalyticsConfig(config *UsageAnalyticsConfig) error {
	if config == nil || !config.Retention.Enabled {
		return nil
	}
	retention := config.Retention
	if retention.Days < 1 || retention.Days > 3650 {
		return errors.New(errors.ErrValidationFailed, "usageAnalytics.retention.days must be between 1 and 3650")
	}
	if retention.Interval < time.Minute {
		return errors.New(errors.ErrValidationFailed, "usageAnalytics.retention.interval must be at least 1m")
	}
	if retention.BatchSize < 100 || retention.BatchSize > 20000 {
		return errors.New(errors.ErrValidationFailed, "usageAnalytics.retention.batchSize must be between 100 and 20000")
	}
	return nil
}

// ValidateArtifactConfig validates artifact persistence configuration.
func ValidateArtifactConfig(config *ArtifactConfig) error {
	if config == nil {
		return nil
	}
	if strings.TrimSpace(config.StorePath) != "" && strings.TrimSpace(config.StoreDSN) != "" {
		return errors.New(errors.ErrValidationFailed, "artifact storePath and storeDSN cannot both be set")
	}
	return nil
}

// ValidateCheckpointConfig validates checkpoint configuration.
func ValidateCheckpointConfig(config *CheckpointConfig) error {
	if config == nil {
		return nil
	}
	if config.MaxFileBytes < 0 {
		return errors.New(errors.ErrValidationFailed, "checkpoint.maxFileBytes cannot be negative")
	}
	if config.MaxDiffBytes < 0 {
		return errors.New(errors.ErrValidationFailed, "checkpoint.maxDiffBytes cannot be negative")
	}
	if config.MaxCheckpointsPerSession < 0 {
		return errors.New(errors.ErrValidationFailed, "checkpoint.maxCheckpointsPerSession cannot be negative")
	}
	mode := strings.ToLower(strings.TrimSpace(config.StoreMode))
	if mode != "" && mode != "diff" && mode != "full" {
		return errors.New(errors.ErrValidationFailed, "checkpoint.storeMode must be \"diff\" or \"full\"")
	}
	return nil
}

// ValidateBackgroundConfig validates background configuration.
func ValidateBackgroundConfig(config *BackgroundConfig) error {
	if config == nil {
		return nil
	}
	if strings.TrimSpace(config.StorePath) != "" && strings.TrimSpace(config.StoreDSN) != "" {
		return errors.New(errors.ErrValidationFailed, "background storePath and storeDSN cannot both be set")
	}
	if config.MaxOutputBytes < 0 {
		return errors.New(errors.ErrValidationFailed, "background.maxOutputBytes cannot be negative")
	}
	if config.MaxConcurrentJobs < 0 {
		return errors.New(errors.ErrValidationFailed, "background.maxConcurrentJobs cannot be negative")
	}
	if config.DefaultTimeout < 0 {
		return errors.New(errors.ErrValidationFailed, "background.defaultTimeout cannot be negative")
	}
	if config.MonitorInterval < 0 || config.HeartbeatTimeout < 0 || config.RetryBackoff < 0 {
		return errors.New(errors.ErrValidationFailed, "background watchdog durations cannot be negative")
	}
	if config.LaunchMaxAttempts < 0 {
		return errors.New(errors.ErrValidationFailed, "background.launchMaxAttempts cannot be negative")
	}
	if config.RecoveryMaxAttempts < -1 {
		return errors.New(errors.ErrValidationFailed, "background.recoveryMaxAttempts must be -1 or greater")
	}
	for _, delay := range config.RecoveryBackoffSchedule {
		if delay <= 0 {
			return errors.New(errors.ErrValidationFailed, "background.recoveryBackoffSchedule entries must be positive")
		}
	}
	return nil
}

// ValidateTraceConfig validates runtime trace configuration.
func ValidateTraceConfig(config *TraceConfig) error {
	if config == nil {
		return nil
	}
	if config.TeamIDLimit < 0 {
		return errors.New(errors.ErrValidationFailed, "trace.teamIdLimit cannot be negative")
	}
	return nil
}

func ValidateWorkspaceConfig(config *WorkspaceConfig) error {
	if config == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(config.Mode)) {
	case "", runtimecontext.WorkspaceModeDisabled, runtimecontext.WorkspaceModeSignals, runtimecontext.WorkspaceModeBroad:
	default:
		return errors.New(errors.ErrValidationFailed, "workspace.mode must be disabled, signals, or broad")
	}
	for _, item := range []struct {
		name  string
		value int
	}{
		{"maxChunkSize", config.MaxChunkSize},
		{"chunkOverlap", config.ChunkOverlap},
	} {
		if item.value < 0 {
			return errors.New(errors.ErrValidationFailed, fmt.Sprintf("workspace.%s cannot be negative", item.name))
		}
	}
	if config.MaxFileSize < 0 {
		return errors.New(errors.ErrValidationFailed, "workspace.maxFileSize cannot be negative")
	}
	return nil
}

func ValidateContextConfig(config *ContextConfig) error {
	if config == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(config.Profile)) {
	case "",
		runtimecontext.BudgetProfileCompact,
		runtimecontext.BudgetProfileBalanced,
		runtimecontext.BudgetProfileExtended,
		runtimecontext.BudgetProfileHot,
		runtimecontext.BudgetProfileWarm,
		runtimecontext.BudgetProfileCold:
	default:
		return errors.New(errors.ErrValidationFailed, "context profile must be compact, balanced, extended, hot, warm, or cold")
	}
	for _, item := range []struct {
		name  string
		value int
	}{
		{"minCompactionMessages", config.MinCompactionMessages},
		{"minRecallQueryLength", config.MinRecallQueryLength},
		{"ledgerLoadLimit", config.LedgerLoadLimit},
		{"maxPromptTokens", config.MaxPromptTokens},
		{"fallbackMaxPromptTokens", config.FallbackMaxPromptTokens},
		{"maxMessages", config.MaxMessages},
		{"keepRecentMessages", config.KeepRecentMessages},
		{"maxRecallResults", config.MaxRecallResults},
		{"maxObservationItems", config.MaxObservationItems},
		// MaxImageAttachmentTokens is intentionally excluded: a negative value
		// disables the image attachment gate (documented opt-out).
	} {
		if item.value < 0 {
			return errors.New(errors.ErrValidationFailed, fmt.Sprintf("%s cannot be negative", item.name))
		}
	}
	for _, item := range []struct {
		name  string
		value string
		allow []string
	}{
		{"compactionMode", strings.TrimSpace(config.CompactionMode), []string{"", runtimecontext.CompactionModeSummary, runtimecontext.CompactionModeLedgerPreferred}},
		{"recallMode", strings.TrimSpace(config.RecallMode), []string{"", runtimecontext.RecallModeDisabled, runtimecontext.RecallModeSignals, runtimecontext.RecallModeBroad}},
		{"observationMode", strings.TrimSpace(config.ObservationMode), []string{"", runtimecontext.ObservationModeAll, runtimecontext.ObservationModeFailures}},
		{"workspaceMode", strings.TrimSpace(config.WorkspaceMode), []string{"", runtimecontext.WorkspaceModeDisabled, runtimecontext.WorkspaceModeSignals, runtimecontext.WorkspaceModeBroad}},
		{"accountingMode", strings.TrimSpace(config.AccountingMode), []string{"", "provider_first", "estimate_only"}},
	} {
		if item.value == "" {
			continue
		}
		valid := false
		for _, allowed := range item.allow {
			if item.value == allowed {
				valid = true
				break
			}
		}
		if !valid {
			return errors.New(errors.ErrValidationFailed, fmt.Sprintf("%s has unsupported value", item.name))
		}
	}
	return nil
}

// ValidateAgentConfig 验证 Agent 配置
func ValidateAgentConfig(config *AgentConfig) error {
	if config.DefaultModel == "" {
		return errors.New(errors.ErrValidationFailed, "defaultModel cannot be empty")
	}
	if config.MaxMemorySize < 0 {
		return errors.New(errors.ErrValidationFailed, "maxMemorySize cannot be negative")
	}
	if config.Timeout < 0 {
		return errors.New(errors.ErrValidationFailed, "timeout cannot be negative")
	}
	if config.DefaultPlanningMode != "" {
		mode := strings.ToLower(strings.TrimSpace(config.DefaultPlanningMode))
		switch mode {
		case "planner_preferred", "route_preferred", "agent_only", "llm_only":
		default:
			return errors.New(errors.ErrValidationFailed, "defaultPlanningMode must be planner_preferred, route_preferred, agent_only, or llm_only")
		}
	}
	if config.MaxParallelToolCalls < 0 {
		return errors.New(errors.ErrValidationFailed, "maxParallelToolCalls cannot be negative")
	}
	if config.MaxToolCalls < 0 || config.MaxExplorationSteps < 0 || config.MaxRepeatedToolCalls < 0 {
		return errors.New(errors.ErrValidationFailed, "agent execution limits cannot be negative")
	}
	return nil
}

// ValidateAgentsConfig validates lightweight multi-agent limits.
func ValidateAgentsConfig(config *AgentsConfig) error {
	if config == nil {
		return nil
	}
	// P2-8 语义收敛：0 = 未设置（回退默认 6），-1 = 显式不限，正数 = 配额。
	if config.MaxThreads < 0 && config.MaxThreads != -1 {
		return errors.New(errors.ErrValidationFailed, "agents.maxThreads must be -1 (unlimited), 0 (default), or a positive integer")
	}
	if config.ReclaimIdleMs < 0 {
		return errors.New(errors.ErrValidationFailed, "agents.reclaimIdleMs cannot be negative")
	}
	if config.MaxDepth < 0 {
		return errors.New(errors.ErrValidationFailed, "agents.maxDepth cannot be negative")
	}
	// P1-4/H12: 0 = 未设置（回退默认 4），正数 = 每个 batch 的并发上限。
	if config.MaxConcurrent < 0 {
		return errors.New(errors.ErrValidationFailed, "agents.maxConcurrent must be 0 (default) or a positive integer")
	}
	switch strings.ToLower(strings.TrimSpace(config.SingleWriterMode)) {
	case "", SingleWriterModeEnforce, SingleWriterModeOff:
	default:
		return errors.New(errors.ErrValidationFailed, "agents.singleWriterMode must be enforce or off")
	}
	// 背压是可选项：0 = 关闭（保持「无限等待、无队列超时」的既有行为）。
	if config.MaxConcurrentQueueDepth < 0 {
		return errors.New(errors.ErrValidationFailed, "agents.maxConcurrentQueueDepth cannot be negative")
	}
	if config.MaxConcurrentQueueTimeoutMs < 0 {
		return errors.New(errors.ErrValidationFailed, "agents.maxConcurrentQueueTimeoutMs cannot be negative")
	}
	if config.DefaultWaitTimeoutMs < 0 {
		return errors.New(errors.ErrValidationFailed, "agents.defaultWaitTimeoutMs cannot be negative")
	}
	if config.MinWaitTimeoutMs < 0 {
		return errors.New(errors.ErrValidationFailed, "agents.minWaitTimeoutMs cannot be negative")
	}
	if config.MaxWaitTimeoutMs < 0 {
		return errors.New(errors.ErrValidationFailed, "agents.maxWaitTimeoutMs cannot be negative")
	}
	switch strings.ToLower(strings.TrimSpace(config.AutoCloseCompleted)) {
	case "", AutoClosePolicyOff, AutoClosePolicyCompleted, AutoClosePolicyBatchTerminal:
	default:
		return errors.New(errors.ErrValidationFailed, "agents.autoCloseCompleted must be off, completed or batch_terminal")
	}
	if config.MinWaitTimeoutMs > 0 && config.MaxWaitTimeoutMs > 0 && config.MinWaitTimeoutMs > config.MaxWaitTimeoutMs {
		return errors.New(errors.ErrValidationFailed, "agents.minWaitTimeoutMs cannot exceed agents.maxWaitTimeoutMs")
	}
	switch strings.ToLower(strings.TrimSpace(config.WaitTimeoutMode)) {
	case "", "clamp", "error":
	default:
		return errors.New(errors.ErrValidationFailed, "agents.waitTimeoutMode must be clamp or error")
	}
	forkTurns := strings.ToLower(strings.TrimSpace(config.DefaultForkTurns))
	if forkTurns == "" || forkTurns == "none" || forkTurns == "all" {
		return nil
	}
	if value, err := strconv.Atoi(forkTurns); err != nil || value <= 0 {
		return errors.New(errors.ErrValidationFailed, "agents.defaultForkTurns must be none, all, or a positive integer")
	}
	return nil
}

// ValidateRouterConfig 验证路由器配置
func ValidateRouterConfig(config *RouterConfig) error {
	if config.MinScore < 0 || config.MinScore > 1 {
		return errors.New(errors.ErrValidationFailed, "minScore must be between 0 and 1")
	}
	if config.MaxResults < 1 {
		return errors.New(errors.ErrValidationFailed, "maxResults must be at least 1")
	}
	if config.Threshold < 0 || config.Threshold > 1 {
		return errors.New(errors.ErrValidationFailed, "threshold must be between 0 and 1")
	}
	if config.TopK < 1 {
		return errors.New(errors.ErrValidationFailed, "topK must be at least 1")
	}
	return nil
}

// ValidateEmbeddingConfig 验证 Embedding 配置
func ValidateEmbeddingConfig(config *EmbeddingConfig) error {
	if config.Enabled {
		if config.Provider == "" {
			return errors.New(errors.ErrValidationFailed, "provider cannot be empty when enabled")
		}
		if config.Model == "" {
			return errors.New(errors.ErrValidationFailed, "model cannot be empty when enabled")
		}
		if config.VectorDim <= 0 {
			return errors.New(errors.ErrValidationFailed, "vectorDim must be positive")
		}
		if config.BatchSize < 1 {
			return errors.New(errors.ErrValidationFailed, "batchSize must be at least 1")
		}
	}
	return nil
}

// ValidatePerformanceConfig 验证性能配置
func ValidatePerformanceConfig(config *PerformanceConfig) error {
	if config.MaxConcurrency < 1 {
		return errors.New(errors.ErrValidationFailed, "maxConcurrency must be at least 1")
	}
	if config.RequestTimeout <= 0 {
		return errors.New(errors.ErrValidationFailed, "requestTimeout must be positive")
	}
	if config.ToolTimeout <= 0 {
		return errors.New(errors.ErrValidationFailed, "toolTimeout must be positive")
	}
	return nil
}

// ValidateSandboxConfig validates local sandbox policy configuration.
func ValidateSandboxConfig(config *runtimeexecutor.SandboxConfig) error {
	if config == nil {
		return nil
	}
	if config.MaxExecutionTime < 0 {
		return errors.New(errors.ErrValidationFailed, "sandbox.maxExecutionTime cannot be negative")
	}
	if _, err := runtimeexecutor.NormalizeOSSandboxMode(config.OSSandbox); err != nil {
		return errors.New(errors.ErrValidationFailed, err.Error())
	}
	for _, path := range append(append([]string{}, config.AllowedPaths...), append(config.DeniedPaths, config.ReadOnlyPaths...)...) {
		if strings.TrimSpace(path) == "" {
			return errors.New(errors.ErrValidationFailed, "sandbox paths cannot contain empty entries")
		}
	}
	for _, command := range append(append([]string{}, config.AllowedCommands...), config.DeniedCommands...) {
		if strings.TrimSpace(command) == "" {
			return errors.New(errors.ErrValidationFailed, "sandbox commands cannot contain empty entries")
		}
	}
	for _, key := range config.EnvWhitelist {
		if strings.TrimSpace(key) == "" {
			return errors.New(errors.ErrValidationFailed, "sandbox envWhitelist cannot contain empty entries")
		}
	}
	for _, host := range append(append([]string{}, config.AllowedHosts...), config.DeniedHosts...) {
		if strings.TrimSpace(host) == "" {
			return errors.New(errors.ErrValidationFailed, "sandbox hosts cannot contain empty entries")
		}
	}
	return nil
}

// ValidateShellRuntimeConfig validates the `shell:` block. The structural rules
// live in executor.ValidateShellConfig so the CLI, the settings API and the TUI
// all reject the same values with the same message.
func ValidateShellRuntimeConfig(config *runtimeexecutor.ShellConfig) error {
	if config == nil {
		return nil
	}
	if err := runtimeexecutor.ValidateShellConfig(config); err != nil {
		return errors.New(errors.ErrValidationFailed, err.Error())
	}
	return nil
}

// ValidateRolloutConfig 验证 Rollout 配置
func ValidateRolloutConfig(config *RolloutConfig, activeVersion string) error {
	if config == nil {
		return nil
	}
	if !config.Enabled {
		return nil
	}
	if config.Mode == "" {
		config.Mode = "canary"
	}
	switch config.Mode {
	case "canary", "progressive":
	default:
		return errors.New(errors.ErrValidationFailed, "rollout.mode must be canary or progressive")
	}
	if config.Percent <= 0 || config.Percent > 100 {
		return errors.New(errors.ErrValidationFailed, "rollout.percent must be between 1 and 100")
	}
	if config.CandidateVersion == "" {
		return errors.New(errors.ErrValidationFailed, "rollout.candidateVersion is required when rollout is enabled")
	}
	if strings.TrimSpace(config.CandidateFile) == "" {
		return errors.New(errors.ErrValidationFailed, "rollout.candidateFile is required when rollout is enabled")
	}
	if activeVersion == "" {
		return errors.New(errors.ErrValidationFailed, "runtime version is required when rollout is enabled")
	}
	if config.CandidateVersion == activeVersion {
		return errors.New(errors.ErrValidationFailed, "rollout.candidateVersion must differ from active version")
	}
	return nil
}

// ValidateHookConfig validates runtime hook configuration.
func ValidateHookConfig(hooks []runtimehooks.HookConfig) error {
	for index := range hooks {
		hook := &hooks[index]
		if strings.TrimSpace(hook.ID) == "" {
			return errors.New(errors.ErrValidationFailed, "hook id cannot be empty")
		}
		event, ok := runtimehooks.ParseEventName(string(hook.Event))
		if strings.TrimSpace(string(hook.Event)) == "" || !ok {
			return errors.New(errors.ErrValidationFailed, fmt.Sprintf("hook %s event is required", hook.ID))
		}
		hook.Event = event
		execType := strings.ToLower(strings.TrimSpace(hook.Exec.Type))
		if execType == "" {
			return errors.New(errors.ErrValidationFailed, fmt.Sprintf("hook %s exec.type is required", hook.ID))
		}
		switch execType {
		case "shell":
			if len(hook.Exec.Cmd) == 0 && strings.TrimSpace(hook.Exec.Command) == "" {
				return errors.New(errors.ErrValidationFailed, fmt.Sprintf("hook %s exec.cmd is required for shell hooks", hook.ID))
			}
		case "http":
			if strings.TrimSpace(hook.Exec.URL) == "" {
				return errors.New(errors.ErrValidationFailed, fmt.Sprintf("hook %s exec.url is required for http hooks", hook.ID))
			}
		default:
			return errors.New(errors.ErrValidationFailed, fmt.Sprintf("hook %s exec.type must be shell or http", hook.ID))
		}
		if hook.OnError != "" {
			switch strings.ToLower(strings.TrimSpace(hook.OnError)) {
			case "fail_open", "fail_closed":
			default:
				return errors.New(errors.ErrValidationFailed, fmt.Sprintf("hook %s on_error must be fail_open or fail_closed", hook.ID))
			}
		}
	}
	return nil
}

// RuntimeConfigSnapshot 版本快照
type RuntimeConfigSnapshot struct {
	Version   string         `json:"version"`
	AppliedAt time.Time      `json:"applied_at"`
	Config    *RuntimeConfig `json:"config"`
}

func ensureRuntimeConfigVersion(config *RuntimeConfig) {
	if config == nil {
		return
	}
	if strings.TrimSpace(config.Version) == "" {
		config.Version = time.Now().UTC().Format("20060102-150405")
	}
}

func (rm *RuntimeManager) recordHistoryLocked(config *RuntimeConfig) {
	if config == nil {
		return
	}
	cloned, err := cloneRuntimeConfig(config)
	if err != nil {
		return
	}
	rm.history = append(rm.history, RuntimeConfigSnapshot{
		Version:   cloned.Version,
		AppliedAt: time.Now().UTC(),
		Config:    cloned,
	})
}

func cloneRuntimeConfig(config *RuntimeConfig) (*RuntimeConfig, error) {
	if config == nil {
		return nil, nil
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	var cloned RuntimeConfig
	if err := json.Unmarshal(raw, &cloned); err != nil {
		return nil, err
	}
	return &cloned, nil
}

func (rm *RuntimeManager) loadCandidateLocked() error {
	rm.candidate = nil
	rm.candidateFilePath = ""
	if rm.config == nil || !rm.config.Rollout.Enabled {
		return nil
	}
	candidateFile := strings.TrimSpace(rm.config.Rollout.CandidateFile)
	if candidateFile == "" {
		return nil
	}
	candidatePath := resolveRuntimeConfigReference(rm.filePath, candidateFile)
	candidate, err := loadRuntimeConfigFromFile(candidatePath)
	if err != nil {
		return errors.Wrap(errors.ErrConfigInvalid, fmt.Sprintf("failed to load candidate config: %s", candidatePath), err)
	}
	if candidate == nil {
		return nil
	}
	ensureRuntimeConfigVersion(candidate)
	if rm.config.Rollout.CandidateVersion != "" && candidate.Version != rm.config.Rollout.CandidateVersion {
		return errors.New(errors.ErrValidationFailed, fmt.Sprintf("candidate version mismatch: expected %s, got %s", rm.config.Rollout.CandidateVersion, candidate.Version))
	}
	rm.candidate = candidate
	rm.candidateFilePath = candidatePath
	return nil
}

func resolveRuntimeConfigReference(baseFile, path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if filepath.IsAbs(path) || strings.TrimSpace(baseFile) == "" {
		return path
	}
	baseDir := filepath.Dir(strings.TrimSpace(baseFile))
	if baseDir == "" || baseDir == "." {
		return path
	}
	return filepath.Join(baseDir, path)
}

func loadRuntimeConfigFromFile(path string) (*RuntimeConfig, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	config := DefaultRuntimeConfig()
	ext := filepath.Ext(path)
	switch ext {
	case ".yaml", ".yml":
		if err := yaml.Unmarshal(data, config); err != nil {
			return nil, err
		}
	case ".json":
		if err := json.Unmarshal(data, config); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported config format: %s", ext)
	}
	if err := ValidateRuntimeConfig(config); err != nil {
		return nil, err
	}
	return config, nil
}

func shouldUseCandidate(scopeKey string, rollout RolloutConfig) bool {
	if scopeKey == "" {
		return false
	}
	percent := rolloutPercent(rollout)
	if percent <= 0 {
		return false
	}
	value := hashScope(scopeKey) % 100
	return value < percent
}

func rolloutPercent(rollout RolloutConfig) int {
	if !rollout.Enabled {
		return 0
	}
	if rollout.Mode != "progressive" {
		return rollout.Percent
	}
	if rollout.StartedAt.IsZero() || rollout.Duration <= 0 {
		return rollout.Percent
	}
	elapsed := time.Since(rollout.StartedAt)
	if elapsed <= 0 {
		return 0
	}
	if elapsed >= rollout.Duration {
		return rollout.Percent
	}
	ratio := float64(elapsed) / float64(rollout.Duration)
	current := int(float64(rollout.Percent) * ratio)
	if current < 0 {
		return 0
	}
	if current > rollout.Percent {
		return rollout.Percent
	}
	return current
}

func hashScope(scopeKey string) int {
	h := uint32(2166136261)
	for i := 0; i < len(scopeKey); i++ {
		h ^= uint32(scopeKey[i])
		h *= 16777619
	}
	return int(h)
}
