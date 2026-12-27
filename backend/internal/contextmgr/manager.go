package contextmgr

import (
	"context"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/artifact"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/factledger"
	"github.com/wwsheng009/ai-agent-runtime/internal/knowledge"
	"github.com/wwsheng009/ai-agent-runtime/internal/memory"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
	"github.com/wwsheng009/ai-agent-runtime/internal/workspace"
)

const (
	BudgetProfileCompact  = "compact"
	BudgetProfileBalanced = "balanced"
	BudgetProfileExtended = "extended"

	BudgetProfileHot  = "hot"
	BudgetProfileWarm = "warm"
	BudgetProfileCold = "cold"
)

const DefaultFallbackMaxPromptTokens = 32000

const (
	CompactionModeSummary         = "summary"
	CompactionModeLedgerPreferred = "ledger_preferred"

	RecallModeDisabled = "disabled"
	RecallModeSignals  = "signals"
	RecallModeBroad    = "broad"

	ObservationModeAll      = "all"
	ObservationModeFailures = "failures"

	WorkspaceModeDisabled = "disabled"
	WorkspaceModeSignals  = "signals"
	WorkspaceModeBroad    = "broad"
)

const (
	ledgerCheckpointReason         = "history_window"
	ledgerCheckpointSegmentReason  = "history_window_segment"
	summaryCheckpointSegmentReason = "history_window_summary_segment"

	ledgerCheckpointSegmentStartKey = "segment_start"
	ledgerCheckpointSegmentEndKey   = "segment_end"
	compactionSummaryTextKey        = "summary_text"

	// Turn-scoped dynamic context is frozen once and then treated as raw history so
	// later ReAct requests keep the previous model input as an exact prefix.
	metaContextStage    = "context_stage"
	metaContextSnapshot = "context_snapshot"
	metaContextTurnID   = "context_turn_id"

	contextStageActiveGoal = "active_goal"
)

// TokenCounter 允许 context manager 复用不同 tokenizer。
type TokenCounter func([]types.Message) int

// ArtifactSearcher 约束 recall 所需的最小 artifact 能力。
type ArtifactSearcher interface {
	Search(ctx context.Context, sessionID, query string, limit int) ([]artifact.SearchResult, error)
}

// TeamContextBuilder builds shared team context for prompts.
type TeamContextBuilder interface {
	Build(ctx context.Context, teamID, taskID string, budget int) (*team.ContextDigest, error)
}

// WorkspaceContextBuilder builds workspace recall context.
type WorkspaceContextBuilder interface {
	Build(query string) *workspace.WorkspaceContext
}

// ProjectMemoryStore selects durable project notes for prompt injection.
type ProjectMemoryStore interface {
	SelectForInject(opts memorystore.InjectOptions) ([]memorystore.Note, error)
}

// ProjectMemoryV2Store is the optional richer selector used when memory.mode=on
// and injection is enabled. Keeping it optional preserves legacy fakes and the
// JSONL-only path.
type ProjectMemoryV2Store interface {
	SelectForInjectV2(opts memorystore.InjectOptions) (memorystore.Selection, error)
	V2InjectionEnabled() bool
}

// ProjectMemoryStageSplitStore reports whether stable summary/pinned and
// query-specific recall should remain separate context stages.
type ProjectMemoryStageSplitStore interface {
	MemoryStageSplitEnabled() bool
}

// LedgerStore 约束持久 ledger/checkpoint 所需的最小能力。
type LedgerStore interface {
	InsertMemoryEntry(ctx context.Context, entry artifact.MemoryEntry) (string, error)
	LoadMemoryEntries(ctx context.Context, sessionID string, kinds []string, limit int) ([]artifact.MemoryEntry, error)
	SaveCheckpoint(ctx context.Context, checkpoint artifact.Checkpoint) (string, error)
	LatestCheckpoint(ctx context.Context, sessionID string) (*artifact.Checkpoint, error)
}

type ledgerCheckpointLister interface {
	ListCheckpoints(ctx context.Context, sessionID string, limit, offset int) ([]artifact.Checkpoint, error)
}

type matchedLedgerCheckpoint struct {
	Checkpoint artifact.Checkpoint
	Start      int
	End        int
}

// Budget 描述一次请求允许消耗的上下文预算。
type Budget struct {
	MaxPromptTokens     int
	MaxMessages         int
	KeepRecentMessages  int
	MaxRecallResults    int
	MaxObservationItems int
	MaxProjectMemory    int
	ProjectMemoryTokens int
}

// BuildInput 描述一次上下文装配请求。
type BuildInput struct {
	TraceID string
	// TurnID is the durable chat-actor turn identity. TraceID is the
	// per-provider-call diagnostic trace; memory recall/usage joins must use
	// TurnID when the caller has one. Empty falls back to TraceID for legacy
	// callers and tests.
	TurnID       string
	WorkspaceID  string
	SessionID    string
	GoalID       string
	TaskID       string
	TeamID       string
	Profile      map[string]interface{}
	Goal         string
	History      []types.Message
	Memory       *memory.Memory
	Observations []types.Observation
	CountTokens  TokenCounter
	// ActiveGoalGuidance is optional turn-local goal text. It is injected as a
	// frozen dynamic context message, never rewritten into the durable system
	// prefix / provider instructions field.
	ActiveGoalGuidance string

	PromptBudget             int
	PromptBudgetSource       string
	PromptBudgetSourceDetail string
	EnablePromptCompaction   bool
	// KnowledgeWrite 透传写操作意图给 Planner（W4 阈值：写复用 ≥0.90 且强制
	// 验证读取）；缺省 false。调用方（agent 循环）在写场景置位。
	KnowledgeWrite bool
}

// BuildResult 返回上下文装配结果和元信息。
type BuildResult struct {
	Messages []types.Message
	Metadata map[string]interface{}
}

type Strategy struct {
	Profile         string
	CompactionMode  string
	RecallMode      string
	ObservationMode string
	WorkspaceMode   string
	// KnowledgeMode = off | signals | broad（W5）。默认 off：零调用、零注入，
	// Build 行为与改动前逐字节一致（G4 可逆主承载）。
	KnowledgeMode           string
	MinCompactionMessages   int
	MinRecallQueryLength    int
	MinWorkspaceQueryLength int
	// MinKnowledgeQueryLength <=0 时取 knowledge.DefaultMinKnowledgeQueryLength；
	// >0 时经 PlanInput.MinQueryLength 传给 Planner，并在调用前短路更短查询。
	MinKnowledgeQueryLength int
	// ReuseConfidenceFloor >0 时在注入前额外丢弃低于该置信度的 Reuse 项
	// （Planner 阈值之上的第二道保险；0 = 只信 Planner）。
	//
	// W7 校准（2026-09-30）：A/B 收益实测未执行（无真实 on-mode 样本），保持 0；
	// 触发上调的条件：真实样本复算出现 unsafe_reuse_count > 0，或 G1/G3 不达
	// 而需收紧注入面（回写入口见 reports/phase2_exploration_report.md §校准）。
	ReuseConfidenceFloor float64
	LedgerLoadLimit      int
}

type LayerSpec struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Sources     []string `json:"sources,omitempty"`
	MaxTokens   int      `json:"max_tokens,omitempty"`
	MaxMessages int      `json:"max_messages,omitempty"`
	MaxItems    int      `json:"max_items,omitempty"`
	Mode        string   `json:"mode,omitempty"`
}

type LayerPlan struct {
	Profile        string    `json:"profile"`
	ProfileContext LayerSpec `json:"profile_context"`
	Hot            LayerSpec `json:"hot"`
	Warm           LayerSpec `json:"warm"`
	Cold           LayerSpec `json:"cold"`
	// Knowledge 是 Phase 6 的编译知识层（04 §5 交付 2）：条目按 tier 映射
	// hot（高置信直接复用）/ warm（Verify/Provisional）/ cold（未注入，仅审计）。
	Knowledge LayerSpec `json:"knowledge"`
}

// Manager 实现 P1 级别的 admission/compaction/recall。
type Manager struct {
	Budget        Budget
	Strategy      Strategy
	Artifact      ArtifactSearcher
	Ledger        LedgerStore
	Facts         *factledger.Ledger
	TeamContext   TeamContextBuilder
	Workspace     WorkspaceContextBuilder
	ProjectMemory ProjectMemoryStore
	// MemoryRefresh is the optional post-compact barrier installed by a host.
	// Nil keeps standalone context managers and tests side-effect free.
	MemoryRefresh MemoryRefresher
	Events        runtimeevents.Publisher
	Agent         string
	// Knowledge 是 W4 Planner（建议直接注入 *knowledge.Layer：它会补齐
	// WorkspaceVersion 观测；裸 store Planner 无版本观测时按版本未知 fail
	// closed，全部转 Explore）。nil 或 KnowledgeMode=off 时零调用、零注入。
	Knowledge knowledge.Planner
	// KnowledgeCache 是 Phase 6 切片 3 的 compile 层缓存：非 nil 且 Knowledge
	// 可提供版本观测（*knowledge.Layer）时，编译结果按 (workspace, 计划输入,
	// 策略, 知识版本) 缓存，命中不重编译；nil / 不可观测 / 缓存故障一律直算
	// （Degrade-Not-Fail）。默认 nil：不改变既有行为。
	KnowledgeCache *knowledge.CompileCache
	// KnowledgeRecorder 是 Phase 6 切片 5 的快照记录器：注入成功（且有注入
	// 条目）时把编译结果写入 context_snapshots / context_items（只记注入条目，
	// stale 恒 0）；写入失败 Degrade-Not-Fail（metadata 记 knowledge_snapshot_error，
	// 请求照常）。默认 nil：零写入。
	KnowledgeRecorder *knowledge.ContextRecorder
}

// DefaultBudget 返回保守的默认预算。
func DefaultBudget() Budget {
	return Budget{
		MaxPromptTokens:     12000,
		MaxMessages:         24,
		KeepRecentMessages:  8,
		MaxRecallResults:    3,
		MaxObservationItems: 6,
		MaxProjectMemory:    memorystore.DefaultInjectLimit,
		ProjectMemoryTokens: memorystore.DefaultTokenBudget,
	}
}

func BudgetForProfile(profile string) Budget {
	switch normalizeBudgetProfile(profile) {
	case BudgetProfileCompact:
		return Budget{
			MaxPromptTokens:     8000,
			MaxMessages:         16,
			KeepRecentMessages:  5,
			MaxRecallResults:    2,
			MaxObservationItems: 4,
			MaxProjectMemory:    3,
			ProjectMemoryTokens: 400,
		}
	case BudgetProfileExtended:
		return Budget{
			MaxPromptTokens:     20000,
			MaxMessages:         40,
			KeepRecentMessages:  12,
			MaxRecallResults:    5,
			MaxObservationItems: 8,
			MaxProjectMemory:    8,
			ProjectMemoryTokens: 900,
		}
	default:
		return DefaultBudget()
	}
}

func ResolveBudget(profile string, overrides Budget) Budget {
	budget := BudgetForProfile(profile)
	if overrides.MaxPromptTokens > 0 {
		budget.MaxPromptTokens = overrides.MaxPromptTokens
	}
	if overrides.MaxMessages > 0 {
		budget.MaxMessages = overrides.MaxMessages
	}
	if overrides.KeepRecentMessages > 0 {
		budget.KeepRecentMessages = overrides.KeepRecentMessages
	}
	if overrides.MaxRecallResults > 0 {
		budget.MaxRecallResults = overrides.MaxRecallResults
	}
	if overrides.MaxObservationItems > 0 {
		budget.MaxObservationItems = overrides.MaxObservationItems
	}
	if overrides.MaxProjectMemory > 0 {
		budget.MaxProjectMemory = overrides.MaxProjectMemory
	}
	if overrides.ProjectMemoryTokens > 0 {
		budget.ProjectMemoryTokens = overrides.ProjectMemoryTokens
	}
	return budget
}

func StrategyForProfile(profile string) Strategy {
	switch normalizeBudgetProfile(profile) {
	case BudgetProfileCompact:
		return Strategy{
			Profile:                 BudgetProfileCompact,
			CompactionMode:          CompactionModeSummary,
			RecallMode:              RecallModeDisabled,
			ObservationMode:         ObservationModeFailures,
			WorkspaceMode:           WorkspaceModeBroad,
			KnowledgeMode:           KnowledgeModeOff,
			MinCompactionMessages:   2,
			MinRecallQueryLength:    12,
			MinWorkspaceQueryLength: 4,
			LedgerLoadLimit:         6,
		}
	case BudgetProfileExtended:
		return Strategy{
			Profile:                 BudgetProfileExtended,
			CompactionMode:          CompactionModeLedgerPreferred,
			RecallMode:              RecallModeBroad,
			ObservationMode:         ObservationModeAll,
			WorkspaceMode:           WorkspaceModeBroad,
			KnowledgeMode:           KnowledgeModeOff,
			MinCompactionMessages:   1,
			MinRecallQueryLength:    4,
			MinWorkspaceQueryLength: 4,
			LedgerLoadLimit:         20,
		}
	default:
		return Strategy{
			Profile:                 BudgetProfileBalanced,
			CompactionMode:          CompactionModeLedgerPreferred,
			RecallMode:              RecallModeSignals,
			ObservationMode:         ObservationModeAll,
			WorkspaceMode:           WorkspaceModeBroad,
			KnowledgeMode:           KnowledgeModeOff,
			MinCompactionMessages:   1,
			MinRecallQueryLength:    8,
			MinWorkspaceQueryLength: 4,
			LedgerLoadLimit:         12,
		}
	}
}

func ResolveStrategy(profile string, overrides Strategy) Strategy {
	strategy := StrategyForProfile(profile)
	if overrides.CompactionMode != "" {
		strategy.CompactionMode = overrides.CompactionMode
	}
	if overrides.RecallMode != "" {
		strategy.RecallMode = overrides.RecallMode
	}
	if overrides.ObservationMode != "" {
		strategy.ObservationMode = overrides.ObservationMode
	}
	if overrides.WorkspaceMode != "" {
		strategy.WorkspaceMode = overrides.WorkspaceMode
	}
	if overrides.KnowledgeMode != "" {
		strategy.KnowledgeMode = normalizeKnowledgeMode(overrides.KnowledgeMode)
	}
	if overrides.MinCompactionMessages > 0 {
		strategy.MinCompactionMessages = overrides.MinCompactionMessages
	}
	if overrides.MinRecallQueryLength > 0 {
		strategy.MinRecallQueryLength = overrides.MinRecallQueryLength
	}
	if overrides.MinWorkspaceQueryLength > 0 {
		strategy.MinWorkspaceQueryLength = overrides.MinWorkspaceQueryLength
	}
	if overrides.MinKnowledgeQueryLength > 0 {
		strategy.MinKnowledgeQueryLength = overrides.MinKnowledgeQueryLength
	}
	if overrides.ReuseConfidenceFloor > 0 {
		strategy.ReuseConfidenceFloor = overrides.ReuseConfidenceFloor
	}
	if overrides.LedgerLoadLimit > 0 {
		strategy.LedgerLoadLimit = overrides.LedgerLoadLimit
	}
	return strategy
}

func ResolvedLayerPlan(profile string, budget Budget, strategy Strategy) LayerPlan {
	resolvedBudget := ResolveBudget(profile, budget)
	resolvedStrategy := ResolveStrategy(profile, strategy)
	return LayerPlan{
		Profile: resolvedStrategy.Profile,
		ProfileContext: LayerSpec{
			Name:        "profile",
			Description: "Read-only profile memory and notes resolved from the active agent profile.",
			Sources:     []string{"profile_memory", "profile_notes"},
			MaxItems:    2,
			Mode:        "static_readonly",
		},
		Hot: LayerSpec{
			Name:        "hot",
			Description: "Messages admitted into the next model request.",
			Sources:     []string{"system_prompt", "profile_context", "recent_turns"},
			MaxTokens:   resolvedBudget.MaxPromptTokens,
			MaxMessages: resolvedBudget.KeepRecentMessages,
			Mode:        "recent_first",
		},
		Warm: LayerSpec{
			Name:        "warm",
			Description: "Compressed observations and short-lived execution memory.",
			Sources:     []string{"observations", "memory"},
			MaxItems:    resolvedBudget.MaxObservationItems,
			Mode:        resolvedStrategy.ObservationMode,
		},
		Cold: LayerSpec{
			Name:        "cold",
			Description: "Compacted ledger and recalled artifacts referenced by the hot layer.",
			Sources:     []string{"decision_ledger", "artifact_recall", "project_memory"},
			MaxItems:    resolvedBudget.MaxRecallResults,
			Mode:        resolvedStrategy.CompactionMode + "+" + resolvedStrategy.RecallMode,
		},
		Knowledge: LayerSpec{
			Name: "knowledge",
			Description: "Compiled exploration-memory items (data-block wrapped; source/version/trust/stale accounted). " +
				"Tier mapping: verified high-confidence reuse → hot; verify/provisional → warm; dropped (stale/below-floor/budget/overridden) → cold (audit only).",
			Sources:   []string{"exploration_memory"},
			MaxTokens: DefaultKnowledgeTokens,
			Mode:      normalizeKnowledgeMode(resolvedStrategy.KnowledgeMode),
		},
	}
}

// NewManager 创建 context manager。
func NewManager(budget Budget, artifactSearcher ArtifactSearcher) *Manager {
	if budget.MaxPromptTokens <= 0 || budget.MaxMessages <= 0 || budget.KeepRecentMessages <= 0 {
		budget = DefaultBudget()
	}
	return &Manager{
		Budget:   budget,
		Strategy: StrategyForProfile(BudgetProfileBalanced),
		Artifact: artifactSearcher,
		Ledger:   ledgerStoreFromSearcher(artifactSearcher),
		Facts:    factledger.New(ledgerStoreFromSearcher(artifactSearcher)),
	}
}

func NewManagerWithProfile(profile string, budget Budget, artifactSearcher ArtifactSearcher) *Manager {
	manager := NewManager(budget, artifactSearcher)
	if manager != nil {
		manager.Strategy = ResolveStrategy(profile, Strategy{})
	}
	return manager
}

// Build 组装可发送给模型的受控上下文。
func (m *Manager) Build(ctx context.Context, input BuildInput) BuildResult {
	if m == nil {
		return BuildResult{Messages: cloneMessages(types.WithoutProjectMemory(input.History))}
	}

	budget := m.Budget
	if budget.MaxPromptTokens <= 0 || budget.MaxMessages <= 0 || budget.KeepRecentMessages <= 0 {
		budget = DefaultBudget()
	}
	baseMaxPromptTokens := budget.MaxPromptTokens
	if input.PromptBudget > 0 {
		budget.MaxPromptTokens = input.PromptBudget
	}
	promptBudgetSource := strings.TrimSpace(input.PromptBudgetSource)
	if promptBudgetSource == "" {
		promptBudgetSource = "context_manager_budget"
	}

	// Previously sent conversation history is immutable until an explicit
	// compaction replaces it. Goal ownership is useful for recall/fact selection,
	// but filtering goal-tagged messages here deletes or edits an already-sent
	// provider prefix when the active goal changes. Keep the full history and add
	// any new goal guidance as a frozen append-only context snapshot instead.
	// Only project-memory projections have revocable sources. Exclude stale
	// ones before pressure, checkpoint hashing and history partitioning.
	history, memoryReused := m.memoryHistory(ctx, input, budget)
	scopedHistory := cloneMessages(history)
	goalScopeStats := goalScopeFilterStats{}
	systemMessages, nonSystemMessages := splitMessages(scopedHistory)
	knowledgeMode := normalizeKnowledgeMode(m.Strategy.KnowledgeMode)
	strategyMetadata := map[string]interface{}{
		"compaction_mode":            m.Strategy.CompactionMode,
		"prompt_compaction_enabled":  input.EnablePromptCompaction,
		"recall_mode":                m.Strategy.RecallMode,
		"observation_mode":           m.Strategy.ObservationMode,
		"workspace_mode":             m.Strategy.WorkspaceMode,
		"min_compaction_messages":    m.Strategy.MinCompactionMessages,
		"min_recall_query_length":    m.Strategy.MinRecallQueryLength,
		"min_workspace_query_length": m.Strategy.MinWorkspaceQueryLength,
		"ledger_load_limit":          m.Strategy.LedgerLoadLimit,
	}
	if knowledgeMode != KnowledgeModeOff {
		// off 下不新增任何 key，保持 Build 结果与改动前逐字节一致（G4）。
		strategyMetadata["knowledge_mode"] = knowledgeMode
		strategyMetadata["min_knowledge_query_length"] = m.Strategy.MinKnowledgeQueryLength
		strategyMetadata["reuse_confidence_floor"] = m.Strategy.ReuseConfidenceFloor
	}
	result := BuildResult{
		Metadata: map[string]interface{}{
			"budget_max_prompt_tokens":        budget.MaxPromptTokens,
			"budget_max_prompt_tokens_source": promptBudgetSource,
			"budget_max_messages":             budget.MaxMessages,
			"goal_scoped_messages_filtered":   goalScopeStats.MessagesFiltered,
			"goal_scoped_tool_calls_filtered": goalScopeStats.ToolCallsFiltered,
			"context_profile":                 m.Strategy.Profile,
			"context_strategy":                strategyMetadata,
			"context_layers":                  ResolvedLayerPlan(m.Strategy.Profile, budget, m.Strategy),
		},
	}
	if baseMaxPromptTokens > 0 && baseMaxPromptTokens != budget.MaxPromptTokens {
		result.Metadata["budget_profile_max_prompt_tokens"] = baseMaxPromptTokens
	}
	if detail := strings.TrimSpace(input.PromptBudgetSourceDetail); detail != "" {
		result.Metadata["budget_max_prompt_tokens_source_detail"] = detail
	}
	if goalScopeStats.MessagesFiltered > 0 || goalScopeStats.ToolCallsFiltered > 0 {
		m.emitEvent("context.goal_scope.filtered", input.TraceID, input.SessionID, map[string]interface{}{
			"goal_id":             strings.TrimSpace(input.GoalID),
			"messages_filtered":   goalScopeStats.MessagesFiltered,
			"tool_calls_filtered": goalScopeStats.ToolCallsFiltered,
		})
	}

	recent := cloneMessages(nonSystemMessages)
	var older []types.Message
	compactionPressure := input.EnablePromptCompaction && shouldApplyPromptCompactionPressure(scopedHistory, budget, input.CountTokens)
	if compactionPressure {
		// Metadata adoption is itself a history mutation, so it is allowed only
		// inside the explicit compaction epoch. Ordinary builds preserve even the
		// metadata of every prior message byte-for-byte.
		freezeConversationContextMessages(scopedHistory)
		freezeActiveTurnContextMessages(scopedHistory, buildTurnID(input))
		systemMessages, nonSystemMessages = splitMessages(scopedHistory)
		recent = cloneMessages(nonSystemMessages)
		// Only drop older hot history when the prompt is under real pressure.
		// Enabling compaction must not silently keepRecent=N on every step while
		// the estimated token budget still has headroom.
		recent = keepRecent(nonSystemMessages, budget.KeepRecentMessages)
		older = dropRecent(nonSystemMessages, budget.KeepRecentMessages)
		result.Metadata["hot_keep_recent_applied"] = true
	} else if input.EnablePromptCompaction {
		result.Metadata["hot_keep_recent_applied"] = false
	}
	activeTurnHasReplay := activeUserTurnHasReplay(recent)
	hadFrozenTurnContext := activeTurnHasContextSnapshot(recent)
	// Never regenerate a context_stage that is already present in the active turn:
	// re-appending it after assistant/tool traffic would relocate the item and break
	// the provider prompt-cache prefix. Missing stages may still be appended at the
	// end (append-only). Volatile projections (observations/workspace)
	// are additionally suppressed once the active turn already has assistant/tool
	// replay. Authoritative fact_ledger follows the same freeze rule during ordinary
	// replay, but after a mid-turn compaction checkpoint appears in the active turn
	// it may rehydrate append-only so compacted prose never outranks structured
	// world state.
	presentStages := activeTurnContextStages(recent)
	stagePresent := func(stage string) bool {
		return presentStages[strings.TrimSpace(stage)]
	}
	markStage := func(stage string) {
		if stage = strings.TrimSpace(stage); stage != "" {
			presentStages[stage] = true
		}
	}
	// The ledger is the residue of a compaction, not a second transcript. Until
	// some history has actually been replaced, every fact it could state is still
	// readable verbatim in the tool results above, so building it duplicated
	// context the model already had and charged for it on every single request.
	compactionBoundaryReached := compactionPressure || transcriptHasCompactionBoundary(scopedHistory)
	factLedgerActiveTurnSuppressed := stagePresent("fact_ledger") || (activeTurnHasReplay && !stagePresent("compaction"))
	factLedgerSuppressed := !compactionBoundaryReached || factLedgerActiveTurnSuppressed

	layerMetrics := map[string]interface{}{
		"hot": map[string]interface{}{
			"system_messages":  len(systemMessages),
			"recent_messages":  len(recent),
			"trimmed_messages": len(older),
			"max_messages":     budget.KeepRecentMessages,
			"max_tokens":       budget.MaxPromptTokens,
		},
		"warm": map[string]interface{}{
			"mode":                       m.Strategy.ObservationMode,
			"selected_items":             0,
			"injected":                   false,
			"max_items":                  budget.MaxObservationItems,
			"suppressed_for_active_turn": false,
		},
		"cold": map[string]interface{}{
			"compaction_mode":  m.Strategy.CompactionMode,
			"compact_enabled":  input.EnablePromptCompaction,
			"recall_mode":      m.Strategy.RecallMode,
			"older_messages":   len(older),
			"compacted":        false,
			"ledger_injected":  false,
			"recall_injected":  false,
			"recall_count":     0,
			"max_recall_items": budget.MaxRecallResults,
		},
		"project_memory": map[string]interface{}{
			"injected":                   false,
			"count":                      0,
			"max_items":                  budget.MaxProjectMemory,
			"token_budget":               budget.ProjectMemoryTokens,
			"suppressed_for_active_turn": false,
		},
		"workspace": map[string]interface{}{
			"injected":                   false,
			"file_count":                 0,
			"symbol_count":               0,
			"chunk_count":                0,
			"suppressed_for_active_turn": false,
		},
		"team": map[string]interface{}{
			"injected": false,
			"team_id":  input.TeamID,
			"task_id":  input.TaskID,
		},
		"profile": map[string]interface{}{
			"injected":       false,
			"resource_count": 0,
		},
		"facts": map[string]interface{}{
			"injected":                   false,
			"count":                      0,
			"goal_id":                    input.GoalID,
			"suppressed_for_active_turn": factLedgerActiveTurnSuppressed,
			"suppressed_pre_compaction":  !compactionBoundaryReached,
			"compaction_boundary":        compactionBoundaryReached,
		},
	}
	if knowledgeMode != KnowledgeModeOff {
		layerMetrics["knowledge"] = map[string]interface{}{
			"mode":                       knowledgeMode,
			"injected":                   false,
			"count":                      0,
			"reuse_count":                0,
			"explore_count":              0,
			"verify_count":               0,
			"provisional_count":          0,
			"stale_filtered":             0,
			"floor_filtered":             0,
			"degraded":                   false,
			"suppressed_for_active_turn": false,
		}
	}
	if hadFrozenTurnContext {
		result.Metadata["turn_context_snapshot_reused"] = true
	}
	result.Metadata["context_layer_metrics"] = layerMetrics

	managed := make([]types.Message, 0, len(scopedHistory)+3)
	if compactionPressure {
		managed = append(managed, cloneMessages(systemMessages)...)
	} else {
		// This is the central non-compaction invariant: preserve every historical
		// message in place and only grow the request by appending below.
		managed = append(managed, cloneMessages(scopedHistory)...)
	}

	profileMessage, profileMeta := buildProfileMessage(input.Profile)
	if profileMessage != nil {
		result.Metadata["profile_context_injected"] = true
		for key, value := range profileMeta {
			result.Metadata[key] = value
		}
		if metrics, ok := layerMetrics["profile"].(map[string]interface{}); ok {
			metrics["injected"] = true
			if count, ok := profileMeta["profile_resource_count"].(int); ok {
				metrics["resource_count"] = count
			}
			if value, ok := profileMeta["profile_name"].(string); ok {
				metrics["name"] = value
			}
			if value, ok := profileMeta["profile_agent"].(string); ok {
				metrics["agent"] = value
			}
		}
		m.emitEvent("context.profile.injected", input.TraceID, input.SessionID, profileMeta)
	}

	// Snapshot authoritative facts before compaction. Compaction may persist
	// structured facts as a side effect; the prompt must still reflect the
	// pre-compact projection, matching historical semantics. The snapshot is
	// only appended after raw history so the conversation prefix stays stable
	// for provider prompt caching (no forward inserts before turns).
	var (
		factMessage  *types.Message
		factCount    int
		factEvidence []string
	)
	if factLedgerSuppressed {
		factsMetrics := layerMetrics["facts"].(map[string]interface{})
		if factLedgerActiveTurnSuppressed {
			factsMetrics["suppressed_for_active_turn"] = true
		}
		if !compactionBoundaryReached {
			factsMetrics["suppressed_pre_compaction"] = true
		}
	} else {
		factMessage, factCount, factEvidence = m.buildFactLedgerMessage(ctx, input)
	}

	if len(older) >= maxInt(1, m.Strategy.MinCompactionMessages) {
		m.emitEvent("context.compact.started", input.TraceID, input.SessionID, map[string]interface{}{
			"task_id":                   input.TaskID,
			"source_messages":           len(older),
			"keep_recent":               budget.KeepRecentMessages,
			"history_messages":          len(scopedHistory),
			"unscoped_history_messages": len(input.History),
			"compaction_mode":           m.Strategy.CompactionMode,
		})
		if m.Strategy.CompactionMode == CompactionModeLedgerPreferred {
			if ledgerMessages, checkpointIDs := m.buildLedgerMessages(ctx, input.WorkspaceID, input.SessionID, input.GoalID, input.TaskID, older, input.Profile); len(ledgerMessages) > 0 {
				for _, ledgerMessage := range ledgerMessages {
					managed = append(managed, ledgerMessage)
				}
				result.Metadata["compacted_messages"] = len(older)
				result.Metadata["ledger_injected"] = true
				layerMetrics["cold"].(map[string]interface{})["compacted"] = true
				layerMetrics["cold"].(map[string]interface{})["ledger_injected"] = true
				if len(checkpointIDs) > 0 {
					result.Metadata["checkpoint_id"] = checkpointIDs[len(checkpointIDs)-1]
					if len(checkpointIDs) > 1 {
						result.Metadata["checkpoint_ids"] = append([]string(nil), checkpointIDs...)
					}
				}
				m.emitEvent("context.compact.completed", input.TraceID, input.SessionID, map[string]interface{}{
					"task_id":         input.TaskID,
					"source_messages": len(older),
					"ledger":          true,
					"checkpoint_id":   result.Metadata["checkpoint_id"],
					"checkpoint_ids":  result.Metadata["checkpoint_ids"],
					"compaction_mode": m.Strategy.CompactionMode,
				})
			} else {
				compactedMessages, checkpointIDs := m.buildCompactionSummaryMessages(ctx, input.SessionID, input.TaskID, older)
				if len(compactedMessages) > 0 {
					for _, compacted := range compactedMessages {
						managed = append(managed, compacted)
					}
					result.Metadata["compacted_messages"] = len(older)
					layerMetrics["cold"].(map[string]interface{})["compacted"] = true
					if len(checkpointIDs) > 0 {
						result.Metadata["checkpoint_id"] = checkpointIDs[len(checkpointIDs)-1]
						if len(checkpointIDs) > 1 {
							result.Metadata["checkpoint_ids"] = append([]string(nil), checkpointIDs...)
						}
					}
					m.emitEvent("context.compact.completed", input.TraceID, input.SessionID, map[string]interface{}{
						"task_id":         input.TaskID,
						"source_messages": len(older),
						"ledger":          false,
						"checkpoint_id":   result.Metadata["checkpoint_id"],
						"checkpoint_ids":  result.Metadata["checkpoint_ids"],
						"compaction_mode": m.Strategy.CompactionMode,
					})
				}
			}
		} else if compactedMessages, checkpointIDs := m.buildCompactionSummaryMessages(ctx, input.SessionID, input.TaskID, older); len(compactedMessages) > 0 {
			for _, compacted := range compactedMessages {
				managed = append(managed, compacted)
			}
			result.Metadata["compacted_messages"] = len(older)
			layerMetrics["cold"].(map[string]interface{})["compacted"] = true
			if len(checkpointIDs) > 0 {
				result.Metadata["checkpoint_id"] = checkpointIDs[len(checkpointIDs)-1]
				if len(checkpointIDs) > 1 {
					result.Metadata["checkpoint_ids"] = append([]string(nil), checkpointIDs...)
				}
			}
			m.emitEvent("context.compact.completed", input.TraceID, input.SessionID, map[string]interface{}{
				"task_id":         input.TaskID,
				"source_messages": len(older),
				"ledger":          false,
				"checkpoint_id":   result.Metadata["checkpoint_id"],
				"checkpoint_ids":  result.Metadata["checkpoint_ids"],
				"compaction_mode": m.Strategy.CompactionMode,
			})
		}
	}

	// A prompt compaction is an explicit refresh boundary. Refresh before the
	// project-memory stage below so this same build can use the new active
	// summary; failures are recorded and never resurrect the old projection.
	if _, compacted := result.Metadata["compacted_messages"]; compacted {
		refresh, refreshErr := m.RefreshMemoryAfterCompaction(ctx, MemoryRefreshRequest{
			SessionID: input.SessionID,
			Phase:     "build",
			Reason:    "compact_build",
		})
		result.Metadata["memory_refresh"] = refresh
		if refreshErr != nil {
			result.Metadata["memory_refresh_error"] = "memory_refresh_failed"
		}
	}

	// Append-only raw history after the stable session prefix. Within a session this
	// slice must only grow by appending (or be replaced by cold compaction summaries
	// for older turns), never receive forward inserts.
	if compactionPressure {
		managed = append(managed, cloneMessages(recent)...)
	}

	// Mutable context layers are always appended after raw history so they cannot
	// reorder or split the conversation prefix used for provider prompt caching.
	// On the first model call of a logical turn they are stamped as a frozen
	// snapshot and later reused in place via prompt history.
	turnID := buildTurnID(input)
	appendDynamic := func(message types.Message) {
		stampContextSnapshot(&message, turnID)
		managed = append(managed, message)
		markStage(message.Metadata.GetString(metaContextStage, ""))
	}
	if factMessage != nil {
		appendDynamic(*factMessage)
		result.Metadata["fact_ledger_injected"] = true
		result.Metadata["fact_count"] = factCount
		result.Metadata["fact_evidence_refs"] = factEvidence
		if metrics, ok := layerMetrics["facts"].(map[string]interface{}); ok {
			metrics["injected"] = true
			metrics["count"] = factCount
			metrics["evidence_count"] = len(factEvidence)
		}
		m.emitEvent("context.fact_ledger.injected", input.TraceID, input.SessionID, map[string]interface{}{
			"goal_id": input.GoalID, "fact_count": factCount, "evidence_refs": factEvidence,
		})
	}

	selectedObservations := selectObservationsForMode(input.Memory, input.Observations, m.Strategy.ObservationMode)
	layerMetrics["warm"].(map[string]interface{})["selected_items"] = len(selectedObservations)
	if stagePresent("warm_memory") || stagePresent("observation") || activeTurnHasReplay {
		layerMetrics["warm"].(map[string]interface{})["suppressed_for_active_turn"] = true
	} else if observationMessage := buildObservationMessage(selectedObservations, budget.MaxObservationItems); observationMessage != nil {
		appendDynamic(*observationMessage)
		result.Metadata["observation_injected"] = true
		layerMetrics["warm"].(map[string]interface{})["injected"] = true
	}

	if stagePresent("recall") {
		layerMetrics["cold"].(map[string]interface{})["suppressed_for_active_turn"] = true
	} else if recalled, recallCount, recallRefs := m.buildRecallMessage(ctx, input.SessionID, input.Goal, budget.MaxRecallResults); recalled != nil {
		appendDynamic(*recalled)
		result.Metadata["recall_injected"] = true
		result.Metadata["recall_count"] = recallCount
		layerMetrics["cold"].(map[string]interface{})["recall_injected"] = true
		layerMetrics["cold"].(map[string]interface{})["recall_count"] = recallCount
		payload := map[string]interface{}{
			"task_id": input.TaskID,
			"query":   input.Goal,
			"count":   recallCount,
		}
		if len(recallRefs) > 0 {
			payload["source_refs"] = recallRefs
		}
		m.emitEvent("recall.performed", input.TraceID, input.SessionID, payload)
	}

	var projectMemoryRecall *types.Message
	memoryMetrics := layerMetrics["project_memory"].(map[string]interface{})
	memoryMetrics["removed_blocks"] = len(input.History) - len(history)
	if memoryReused {
		memoryMetrics["suppressed_for_active_turn"] = true
		memoryMetrics["snapshot_reused"] = true
	} else if m.ProjectMemory == nil {
		memoryMetrics["skip_reason"] = "not_configured"
	} else {
		memoryBudget := budget
		if input.CountTokens != nil && memoryBudget.ProjectMemoryTokens > 0 {
			available := max(0, budget.MaxPromptTokens-input.CountTokens(managed))
			memoryBudget.ProjectMemoryTokens = min(memoryBudget.ProjectMemoryTokens, available)
		}
		if metrics, ok := layerMetrics["project_memory"].(map[string]interface{}); ok {
			metrics["available_tokens"] = memoryBudget.ProjectMemoryTokens
			if memoryBudget.ProjectMemoryTokens <= 0 {
				metrics["skip_reason"] = "no_token_budget"
			}
		}
		plan := m.planProjectMemory(ctx, input, memoryBudget)
		memoryMetrics["selected_ids"] = plan.IDs
		if plan.Stable == nil && plan.Recall == nil && memoryBudget.ProjectMemoryTokens > 0 {
			memoryMetrics["skip_reason"] = "no_eligible_match"
		}
		if plan.Err != nil {
			memoryMetrics["skip_reason"] = "selection_failed"
			result.Metadata["project_memory_error"] = plan.Err.Error()
			m.emitEvent("context.project_memory.failed", input.TraceID, input.SessionID, map[string]interface{}{
				"task_id": input.TaskID,
				"query":   input.Goal,
				"error":   plan.Err.Error(),
			})
		}
		if plan.Stable != nil {
			appendDynamic(*plan.Stable)
			result.Metadata["project_memory_injected"] = true
			result.Metadata["project_memory_count"] = plan.Stable.Metadata.GetInt("project_memory_count", 0)
			if plan.V2 {
				result.Metadata["memory_version"] = 2
				result.Metadata["memory_block_kind"] = string(memorystore.BlockStable)
				if revision := metadataInt64(plan.Stable.Metadata, "memory_revision"); revision > 0 {
					result.Metadata["memory_revision"] = revision
				}
			}
			if ids := metadataStrings(plan.Stable.Metadata, "memory_ids"); len(ids) > 0 {
				result.Metadata["project_memory_ids"] = append([]string(nil), ids...)
			}
			if coreID := plan.Stable.Metadata.GetString("project_core_id", ""); coreID != "" {
				result.Metadata["project_core_injected"] = true
				result.Metadata["project_core_id"] = coreID
				result.Metadata["project_core_version"] = metadataInt64(plan.Stable.Metadata, "project_core_version")
				if metrics, ok := layerMetrics["project_memory"].(map[string]interface{}); ok {
					metrics["core_injected"] = true
				}
			}
			if metrics, ok := layerMetrics["project_memory"].(map[string]interface{}); ok {
				metrics["injected"] = true
				metrics["count"] = plan.Stable.Metadata.GetInt("project_memory_count", 0)
				metrics["memory_version"] = plan.V2
			}
			injectedPayload := map[string]interface{}{
				"task_id": input.TaskID,
				"query":   input.Goal,
				"count":   plan.Stable.Metadata.GetInt("project_memory_count", 0),
				"ids":     metadataStrings(plan.Stable.Metadata, "memory_ids"),
				"version": 2,
			}
			if coreID := plan.Stable.Metadata.GetString("project_core_id", ""); coreID != "" {
				injectedPayload["core_id"] = coreID
			}
			m.emitEvent("context.project_memory.injected", input.TraceID, input.SessionID, injectedPayload)
		}
		projectMemoryRecall = plan.Recall
	}
	if profileMessage != nil && !stagePresent("profile") {
		// Profile data can change at runtime. Freeze it behind the current user
		// anchor instead of rebuilding it before history, which would mutate the
		// already-sent request prefix.
		appendDynamic(*profileMessage)
	} else if profileMessage != nil {
		result.Metadata["profile_context_suppressed_for_snapshot"] = true
	}

	if stagePresent("workspace") || activeTurnHasReplay {
		layerMetrics["workspace"].(map[string]interface{})["suppressed_for_active_turn"] = true
	} else if m.Workspace != nil && m.shouldBuildWorkspace(input.Goal) {
		wsCtx := m.Workspace.Build(input.Goal)
		if wsMsg, wsSummary := buildWorkspaceMessage(wsCtx); wsMsg != nil {
			fileCount := 0
			symbolCount := 0
			chunkCount := 0
			if wsCtx != nil {
				fileCount = len(wsCtx.Files)
				symbolCount = len(wsCtx.Symbols)
				chunkCount = len(wsCtx.Chunks)
			}
			appendDynamic(*wsMsg)
			result.Metadata["workspace_context_injected"] = true
			if wsSummary != "" {
				result.Metadata["workspace_summary"] = wsSummary
			}
			layerMetrics["workspace"].(map[string]interface{})["injected"] = true
			layerMetrics["workspace"].(map[string]interface{})["file_count"] = fileCount
			layerMetrics["workspace"].(map[string]interface{})["symbol_count"] = symbolCount
			layerMetrics["workspace"].(map[string]interface{})["chunk_count"] = chunkCount
			m.emitEvent("context.workspace.injected", input.TraceID, input.SessionID, map[string]interface{}{
				"task_id":      input.TaskID,
				"query":        input.Goal,
				"file_count":   fileCount,
				"symbol_count": symbolCount,
				"chunk_count":  chunkCount,
			})
		}
	}

	if knowledgeMode != KnowledgeModeOff {
		// W5：知识层注入（只注入 Reuse；off 已在上面短路，零调用零注入）。
		// 与其它易变层一致：活动回合已有回放或已冻结过本 stage 时不再重注入。
		if stagePresent(knowledgeStage) || activeTurnHasReplay {
			applyKnowledgeMetadata(result.Metadata, nil, knowledgeInjectionStats{
				Mode:   knowledgeMode,
				Reason: knowledgeReasonSuppressed,
			})
			if metrics, ok := layerMetrics["knowledge"].(map[string]interface{}); ok {
				metrics["suppressed_for_active_turn"] = true
			}
			result.Metadata["knowledge_suppressed_for_active_turn"] = true
		} else {
			knowledgeMessage, knowledgeStats := m.buildKnowledgeMessage(ctx, input)
			metrics, _ := layerMetrics["knowledge"].(map[string]interface{})
			applyKnowledgeMetadata(result.Metadata, metrics, knowledgeStats)
			if knowledgeMessage != nil {
				appendDynamic(*knowledgeMessage)
				m.emitEvent("context.knowledge.injected", input.TraceID, input.SessionID, map[string]interface{}{
					"task_id":             input.TaskID,
					"mode":                knowledgeStats.Mode,
					"count":               knowledgeStats.InjectedCount,
					"reuse_count":         knowledgeStats.ReuseCount,
					"explore_count":       knowledgeStats.ExploreCount,
					"verify_count":        len(knowledgeStats.VerifyTargets),
					"stale_item_injected": 0,
					"reason":              knowledgeStats.Reason,
				})
			}
			if len(knowledgeStats.VerifyTargets) > 0 {
				// 安排验证读取：调用方用既有 grep/view 完成一次低成本确认。
				m.emitEvent("context.knowledge.verify_requested", input.TraceID, input.SessionID, map[string]interface{}{
					"task_id": input.TaskID,
					"targets": knowledgeStats.VerifyTargets,
				})
			}
			if knowledgeStats.Degraded {
				m.emitEvent("context.knowledge.degraded", input.TraceID, input.SessionID, map[string]interface{}{
					"task_id": input.TaskID,
					"reason":  knowledgeStats.Reason,
					"error":   knowledgeStats.Error,
				})
			}
		}
	}

	if stagePresent("team") {
		layerMetrics["team"].(map[string]interface{})["suppressed_for_active_turn"] = true
	} else if m.TeamContext != nil && (strings.TrimSpace(input.TeamID) != "" || strings.TrimSpace(input.TaskID) != "") {
		teamBudget := maxInt(3, budget.MaxObservationItems)
		ctxSummary, err := m.TeamContext.Build(ctx, strings.TrimSpace(input.TeamID), strings.TrimSpace(input.TaskID), teamBudget)
		if err != nil {
			result.Metadata["team_context_error"] = err.Error()
			m.emitEvent("context.team.failed", input.TraceID, input.SessionID, map[string]interface{}{
				"task_id": input.TaskID,
				"team_id": input.TeamID,
				"error":   err.Error(),
				"budget":  teamBudget,
			})
		} else if ctxSummary != nil && strings.TrimSpace(ctxSummary.Summary) != "" {
			message := types.NewAssistantMessage(strings.TrimSpace(ctxSummary.Summary))
			message.Metadata["context_stage"] = "team"
			if strings.TrimSpace(ctxSummary.TeamID) != "" {
				message.Metadata["team_id"] = ctxSummary.TeamID
			}
			if strings.TrimSpace(ctxSummary.TaskID) != "" {
				message.Metadata["task_id"] = ctxSummary.TaskID
			}
			appendDynamic(*message)
			result.Metadata["team_context_injected"] = true
			layerMetrics["team"].(map[string]interface{})["injected"] = true
			layerMetrics["team"].(map[string]interface{})["team_id"] = ctxSummary.TeamID
			layerMetrics["team"].(map[string]interface{})["task_id"] = ctxSummary.TaskID
			layerMetrics["team"].(map[string]interface{})["task_count"] = ctxSummary.TaskCount
			layerMetrics["team"].(map[string]interface{})["mail_count"] = ctxSummary.MailCount
			layerMetrics["team"].(map[string]interface{})["mate_count"] = ctxSummary.MateCount
			m.emitEvent("context.team.injected", input.TraceID, input.SessionID, map[string]interface{}{
				"task_id":    ctxSummary.TaskID,
				"team_id":    ctxSummary.TeamID,
				"task_count": ctxSummary.TaskCount,
				"mail_count": ctxSummary.MailCount,
				"mate_count": ctxSummary.MateCount,
				"budget":     teamBudget,
			})
		}
	}

	if !stagePresent(contextStageActiveGoal) {
		if guidance := strings.TrimSpace(input.ActiveGoalGuidance); guidance != "" {
			goalMessage := types.NewDeveloperMessage(guidance)
			if goalMessage.Metadata == nil {
				goalMessage.Metadata = types.NewMetadata()
			}
			goalMessage.Metadata[metaContextStage] = contextStageActiveGoal
			appendDynamic(*goalMessage)
			result.Metadata["active_goal_injected"] = true
		}
	} else if strings.TrimSpace(input.ActiveGoalGuidance) != "" {
		result.Metadata["active_goal_suppressed_for_snapshot"] = true
	}

	if projectMemoryRecall != nil {
		appendDynamic(*projectMemoryRecall)
		result.Metadata["project_memory_recall_injected"] = true
		result.Metadata["memory_block_kind"] = string(memorystore.BlockRecall)
		if ids := metadataStrings(projectMemoryRecall.Metadata, "memory_ids"); len(ids) > 0 {
			result.Metadata["memory_ids"] = append([]string(nil), ids...)
		}
		if metrics, ok := layerMetrics["project_memory"].(map[string]interface{}); ok {
			metrics["recall_injected"] = true
			metrics["recall_count"] = len(metadataStrings(projectMemoryRecall.Metadata, "memory_ids"))
		}
		m.emitEvent("context.project_memory_recall.injected", input.TraceID, input.SessionID, map[string]interface{}{
			"task_id": input.TaskID,
			"query":   input.Goal,
			"count":   len(metadataStrings(projectMemoryRecall.Metadata, "memory_ids")),
			"ids":     metadataStrings(projectMemoryRecall.Metadata, "memory_ids"),
		})
	}

	beforeMemoryFit := len(managed)
	managed = fitMemoryBlocks(managed, budget, input.CountTokens, compactionPressure)
	if len(managed) < beforeMemoryFit {
		memoryMetrics["skip_reason"] = "rendered_budget"
		memoryMetrics["dropped_blocks"] = beforeMemoryFit - len(managed)
	}
	// Final message/token trims are self-limiting (MaxMessages / MaxPromptTokens).
	// Only the keepRecent hot-window drop is budget-gated above.
	if compactionPressure {
		managed = trimMessageCount(managed, budget.MaxMessages)
		managed = trimByTokenBudget(managed, budget, input.CountTokens, result.Metadata)
	} else if input.CountTokens != nil {
		result.Metadata["estimated_tokens"] = input.CountTokens(managed)
		result.Metadata["final_message_count"] = len(managed)
	}
	layerMetrics["hot"].(map[string]interface{})["final_messages"] = len(managed)
	result.Messages = managed

	return result
}

func normalizeBudgetProfile(profile string) string {
	switch strings.ToLower(strings.TrimSpace(profile)) {
	case "", BudgetProfileBalanced:
		return BudgetProfileBalanced
	case BudgetProfileCompact, BudgetProfileHot:
		return BudgetProfileCompact
	case BudgetProfileExtended, BudgetProfileCold:
		return BudgetProfileExtended
	case BudgetProfileWarm:
		return BudgetProfileBalanced
	default:
		return strings.ToLower(strings.TrimSpace(profile))
	}
}

func (m *Manager) buildRecallMessage(ctx context.Context, sessionID, goal string, limit int) (*types.Message, int, []string) {
	if m.Artifact == nil || strings.TrimSpace(goal) == "" || !m.shouldRecallGoal(goal) {
		return nil, 0, nil
	}
	if limit <= 0 {
		limit = 3
	}

	hits, err := m.searchRecallHits(ctx, sessionID, goal, limit)
	if err != nil || len(hits) == 0 {
		return nil, 0, nil
	}

	lines := make([]string, 0, len(hits)+1)
	lines = append(lines, "Relevant recalled artifacts:")
	recallArtifacts := make([]map[string]interface{}, 0, len(hits))
	aggregatedRefs := make([]string, 0)
	for _, hit := range hits {
		line := fmt.Sprintf("- artifact=%s tool=%s %s", hit.ID, hit.ToolName, strings.TrimSpace(hit.Preview))
		if hint := summarizeEntrySources(hit.SourceRefs); hint != "" {
			line += " [" + hint + "]"
		}
		lines = append(lines, line)
		recallArtifacts = append(recallArtifacts, map[string]interface{}{
			"id":           hit.ID,
			"tool_name":    hit.ToolName,
			"tool_call_id": hit.ToolCallID,
			"summary":      hit.Summary,
			"preview":      hit.Preview,
			"source_refs":  append([]string(nil), hit.SourceRefs...),
			"metadata":     cloneMetadataMap(hit.Metadata),
		})
		aggregatedRefs = mergeSourceRefs(aggregatedRefs, hit.SourceRefs)
	}

	message := types.NewAssistantMessage(strings.Join(lines, "\n"))
	message.Metadata["context_stage"] = "recall"
	if len(aggregatedRefs) > 0 {
		message.Metadata["source_refs"] = aggregatedRefs
	}
	if len(recallArtifacts) > 0 {
		message.Metadata["recall_artifacts"] = recallArtifacts
	}
	return message, len(hits), aggregatedRefs
}

func (m *Manager) shouldRecallGoal(goal string) bool {
	if len(strings.TrimSpace(goal)) < maxInt(1, m.Strategy.MinRecallQueryLength) {
		return false
	}
	switch m.Strategy.RecallMode {
	case RecallModeDisabled:
		return false
	case RecallModeBroad:
		return strings.TrimSpace(goal) != ""
	default:
		return shouldRecall(goal)
	}
}

func (m *Manager) buildCompactionSummaryMessages(ctx context.Context, sessionID, taskID string, older []types.Message) ([]types.Message, []string) {
	if m == nil || m.Ledger == nil || len(older) == 0 {
		if compacted := compactMessages(older); compacted != nil {
			return []types.Message{*compacted}, nil
		}
		return nil, nil
	}

	matched, covered := m.matchSummaryCheckpoints(ctx, sessionID, older)
	messages := make([]types.Message, 0, len(matched)+1)
	checkpointIDs := make([]string, 0, len(matched)+1)
	for index, match := range matched {
		if message := compactionPromptMessage(summaryTextFromCheckpoint(match.Checkpoint), match.Checkpoint.ID, match.Start, match.End, index > 0); message != nil {
			messages = append(messages, *message)
			if strings.TrimSpace(match.Checkpoint.ID) != "" {
				checkpointIDs = append(checkpointIDs, strings.TrimSpace(match.Checkpoint.ID))
			}
		}
	}

	if covered < len(older) {
		if checkpoint, summaryText := m.saveSummaryCheckpointSegment(ctx, sessionID, taskID, older[covered:], covered); strings.TrimSpace(summaryText) != "" {
			if message := compactionPromptMessage(summaryText, checkpoint.ID, covered, covered+len(older[covered:]), len(messages) > 0); message != nil {
				messages = append(messages, *message)
				if strings.TrimSpace(checkpoint.ID) != "" {
					checkpointIDs = append(checkpointIDs, strings.TrimSpace(checkpoint.ID))
				}
			}
		}
	}

	if len(messages) > 0 {
		return messages, checkpointIDs
	}

	if compacted := compactMessages(older); compacted != nil {
		return []types.Message{*compacted}, checkpointIDs
	}
	return nil, checkpointIDs
}

func (m *Manager) buildLedgerMessages(ctx context.Context, workspaceID, sessionID, goalID, taskID string, older []types.Message, profile map[string]interface{}) ([]types.Message, []string) {
	if m == nil || m.Ledger == nil || len(older) == 0 {
		return nil, nil
	}

	matched, covered := m.matchLedgerCheckpoints(ctx, sessionID, older)
	messages := make([]types.Message, 0, len(matched)+1)
	checkpointIDs := make([]string, 0, len(matched)+1)
	for index, match := range matched {
		if message := ledgerPromptMessage(match.Checkpoint.Ledger, match.Checkpoint.ID, match.Start, match.End, index > 0); message != nil {
			messages = append(messages, *message)
			if strings.TrimSpace(match.Checkpoint.ID) != "" {
				checkpointIDs = append(checkpointIDs, strings.TrimSpace(match.Checkpoint.ID))
			}
		}
	}

	if covered < len(older) {
		if checkpoint, entries := m.saveLedgerCheckpointSegment(ctx, workspaceID, sessionID, goalID, taskID, older[covered:], covered, profile); len(entries) > 0 {
			if message := ledgerPromptMessage(entries, checkpoint.ID, covered, covered+len(older[covered:]), len(messages) > 0); message != nil {
				messages = append(messages, *message)
				if strings.TrimSpace(checkpoint.ID) != "" {
					checkpointIDs = append(checkpointIDs, strings.TrimSpace(checkpoint.ID))
				}
			}
		}
	}

	if len(messages) > 0 {
		return messages, checkpointIDs
	}

	loaded, err := m.Ledger.LoadMemoryEntries(ctx, sessionID, []string{"decision", "plan", "open_question", "failure", "fact"}, maxInt(1, m.Strategy.LedgerLoadLimit))
	if err != nil || len(loaded) == 0 {
		return nil, checkpointIDs
	}
	if message := ledgerPromptMessage(loaded, "", 0, len(older), false); message != nil {
		return []types.Message{*message}, checkpointIDs
	}
	return nil, checkpointIDs
}

func (m *Manager) matchLedgerCheckpoints(ctx context.Context, sessionID string, older []types.Message) ([]matchedLedgerCheckpoint, int) {
	checkpoints := m.listLedgerCheckpoints(ctx, sessionID)
	if len(checkpoints) == 0 || len(older) == 0 {
		return nil, 0
	}

	matched := make([]matchedLedgerCheckpoint, 0, 4)
	covered := 0
	for covered < len(older) {
		bestIndex := -1
		bestLength := 0
		for index, checkpoint := range checkpoints {
			start, end, ok := ledgerCheckpointRange(checkpoint)
			if !ok || start != covered || end > len(older) {
				continue
			}
			segmentLength := end - start
			if segmentLength <= 0 {
				continue
			}
			if checkpoint.HistoryHash != hashHistory(older[start:end]) {
				continue
			}
			if segmentLength > bestLength {
				bestIndex = index
				bestLength = segmentLength
			}
		}
		if bestIndex < 0 {
			break
		}

		checkpoint := checkpoints[bestIndex]
		start, end, _ := ledgerCheckpointRange(checkpoint)
		matched = append(matched, matchedLedgerCheckpoint{
			Checkpoint: checkpoint,
			Start:      start,
			End:        end,
		})
		covered = end
	}

	return matched, covered
}

func (m *Manager) matchSummaryCheckpoints(ctx context.Context, sessionID string, older []types.Message) ([]matchedLedgerCheckpoint, int) {
	checkpoints := m.listLedgerCheckpoints(ctx, sessionID)
	if len(checkpoints) == 0 || len(older) == 0 {
		return nil, 0
	}

	matched := make([]matchedLedgerCheckpoint, 0, 4)
	covered := 0
	for covered < len(older) {
		bestIndex := -1
		bestLength := 0
		for index, checkpoint := range checkpoints {
			if strings.TrimSpace(checkpoint.Reason) != summaryCheckpointSegmentReason ||
				checkpoint.Metadata["summary_version"] != SummaryVersion || checkpoint.Metadata["summary_scope"] != "window" ||
				checkpoint.Metadata["summary_source"] != "deterministic" {
				continue
			}
			start, end, ok := ledgerCheckpointRange(checkpoint)
			if !ok || start != covered || end > len(older) {
				continue
			}
			segmentLength := end - start
			if segmentLength <= 0 {
				continue
			}
			if checkpoint.HistoryHash == "" || checkpoint.HistoryHash != SummaryHistoryHash(older[start:end]) {
				continue
			}
			if strings.TrimSpace(summaryTextFromCheckpoint(checkpoint)) == "" {
				continue
			}
			if segmentLength > bestLength {
				bestIndex = index
				bestLength = segmentLength
			}
		}
		if bestIndex < 0 {
			break
		}

		checkpoint := checkpoints[bestIndex]
		start, end, _ := ledgerCheckpointRange(checkpoint)
		matched = append(matched, matchedLedgerCheckpoint{
			Checkpoint: checkpoint,
			Start:      start,
			End:        end,
		})
		covered = end
	}

	return matched, covered
}

func (m *Manager) listLedgerCheckpoints(ctx context.Context, sessionID string) []artifact.Checkpoint {
	if m == nil || m.Ledger == nil || strings.TrimSpace(sessionID) == "" {
		return nil
	}

	if lister, ok := m.Ledger.(ledgerCheckpointLister); ok {
		checkpoints, err := lister.ListCheckpoints(ctx, sessionID, 128, 0)
		if err == nil && len(checkpoints) > 0 {
			return checkpoints
		}
	}

	checkpoint, err := m.Ledger.LatestCheckpoint(ctx, sessionID)
	if err != nil || checkpoint == nil {
		return nil
	}
	return []artifact.Checkpoint{*checkpoint}
}

func (m *Manager) saveSummaryCheckpointSegment(ctx context.Context, sessionID, taskID string, segment []types.Message, segmentStart int) (artifact.Checkpoint, string) {
	if m == nil || m.Ledger == nil || len(segment) == 0 {
		return artifact.Checkpoint{}, ""
	}

	summaryText := compactMessageText(segment, false)
	if strings.TrimSpace(summaryText) == "" {
		return artifact.Checkpoint{}, ""
	}

	normalizedTaskID := firstNonEmpty(taskID, sessionID)
	checkpoint := artifact.Checkpoint{
		SessionID:    sessionID,
		TaskID:       normalizedTaskID,
		Reason:       summaryCheckpointSegmentReason,
		HistoryHash:  SummaryHistoryHash(segment),
		MessageCount: len(segment),
		Metadata: map[string]interface{}{
			"source_messages":               len(segment),
			compactionSummaryTextKey:        summaryText,
			"summary_version":               SummaryVersion,
			"summary_source":                "deterministic",
			"summary_scope":                 "window",
			ledgerCheckpointSegmentStartKey: segmentStart,
			ledgerCheckpointSegmentEndKey:   segmentStart + len(segment),
		},
	}
	checkpointID, err := m.Ledger.SaveCheckpoint(ctx, checkpoint)
	if err == nil {
		checkpoint.ID = checkpointID
	}
	return checkpoint, summaryText
}

func (m *Manager) saveLedgerCheckpointSegment(ctx context.Context, workspaceID, sessionID, goalID, taskID string, segment []types.Message, segmentStart int, profile map[string]interface{}) (artifact.Checkpoint, []artifact.MemoryEntry) {
	if m == nil || m.Ledger == nil || len(segment) == 0 {
		return artifact.Checkpoint{}, nil
	}

	normalizedTaskID := firstNonEmpty(taskID, sessionID)
	entries := deriveMemoryEntries(sessionID, normalizedTaskID, ledgerCheckpointReason, segment, buildProfileSourceRefs(profile))
	if len(entries) == 0 {
		return artifact.Checkpoint{}, nil
	}
	for _, entry := range entries {
		_, _ = m.Ledger.InsertMemoryEntry(ctx, entry)
	}
	m.persistStructuredFacts(ctx, workspaceID, sessionID, goalID, entries)

	sourceRefs := mergeSourceRefsFromEntries(entries)
	checkpoint := artifact.Checkpoint{
		SessionID:    sessionID,
		TaskID:       normalizedTaskID,
		Reason:       ledgerCheckpointSegmentReason,
		HistoryHash:  hashHistory(segment),
		MessageCount: len(segment),
		Ledger:       entries,
		Metadata: map[string]interface{}{
			"source_messages":               len(segment),
			"source_refs":                   sourceRefs,
			"profile_source_refs":           extractProfileSourceRefs(sourceRefs),
			"profile_resource_kinds":        profileSourceKindCounts(sourceRefs),
			ledgerCheckpointSegmentStartKey: segmentStart,
			ledgerCheckpointSegmentEndKey:   segmentStart + len(segment),
		},
	}
	checkpointID, err := m.Ledger.SaveCheckpoint(ctx, checkpoint)
	if err == nil {
		checkpoint.ID = checkpointID
	}
	return checkpoint, entries
}

func ledgerCheckpointRange(checkpoint artifact.Checkpoint) (int, int, bool) {
	length := checkpoint.MessageCount
	if length <= 0 {
		return 0, 0, false
	}

	start, hasStart := intValue(checkpoint.Metadata, ledgerCheckpointSegmentStartKey)
	end, hasEnd := intValue(checkpoint.Metadata, ledgerCheckpointSegmentEndKey)
	if !hasStart {
		switch strings.TrimSpace(checkpoint.Reason) {
		case ledgerCheckpointReason, "":
			start = 0
		default:
			return 0, 0, false
		}
	}
	if !hasEnd {
		end = start + length
	}
	if end-start != length || start < 0 || end <= start {
		return 0, 0, false
	}
	return start, end, true
}

func intValue(metadata map[string]interface{}, key string) (int, bool) {
	if len(metadata) == 0 {
		return 0, false
	}
	value, ok := metadata[key]
	if !ok || value == nil {
		return 0, false
	}
	switch typed := value.(type) {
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

func ledgerPromptMessage(entries []artifact.MemoryEntry, checkpointID string, segmentStart, segmentEnd int, continued bool) *types.Message {
	if len(entries) == 0 {
		return nil
	}

	lines := []string{"Decision ledger:"}
	if continued {
		lines[0] = "Decision ledger (continued):"
	}
	sourceRefs := make([]string, 0)
	for _, entry := range entries {
		summary := summarizeLine(fmt.Sprintf("%v", entry.Content["summary"]), 220)
		if summary == "" {
			continue
		}
		line := fmt.Sprintf("- %s: %s", entry.Kind, summary)
		if hint := summarizeEntrySources(entry.SourceRefs); hint != "" {
			line += " [" + hint + "]"
		}
		lines = append(lines, line)
		sourceRefs = mergeSourceRefs(sourceRefs, entry.SourceRefs)
	}
	if len(lines) <= 1 {
		return nil
	}

	message := types.NewAssistantMessage(strings.Join(lines, "\n"))
	message.Metadata["context_stage"] = "ledger"
	if strings.TrimSpace(checkpointID) != "" {
		message.Metadata["checkpoint_id"] = strings.TrimSpace(checkpointID)
	}
	message.Metadata[ledgerCheckpointSegmentStartKey] = segmentStart
	message.Metadata[ledgerCheckpointSegmentEndKey] = segmentEnd
	if len(sourceRefs) > 0 {
		message.Metadata["source_refs"] = sourceRefs
	}
	return message
}

func summaryTextFromCheckpoint(checkpoint artifact.Checkpoint) string {
	if len(checkpoint.Metadata) == 0 {
		return ""
	}
	value, ok := checkpoint.Metadata[compactionSummaryTextKey]
	if !ok || value == nil {
		return ""
	}
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

func compactionPromptMessage(summaryText, checkpointID string, segmentStart, segmentEnd int, continued bool) *types.Message {
	summaryText = strings.TrimSpace(summaryText)
	if summaryText == "" {
		return nil
	}
	if continued {
		summaryText = strings.Replace(summaryText, compactionHeading(false), compactionHeading(true), 1)
	}
	message := types.NewAssistantMessage(summaryText)
	message.Metadata["context_stage"] = "compaction"
	message.Metadata["summary_source"] = "deterministic"
	message.Metadata["summary_version"] = SummaryVersion
	if strings.TrimSpace(checkpointID) != "" {
		message.Metadata["checkpoint_id"] = strings.TrimSpace(checkpointID)
	}
	message.Metadata[ledgerCheckpointSegmentStartKey] = segmentStart
	message.Metadata[ledgerCheckpointSegmentEndKey] = segmentEnd
	return message
}

func (m *Manager) searchRecallHits(ctx context.Context, sessionID, goal string, limit int) ([]artifact.SearchResult, error) {
	hits, err := m.Artifact.Search(ctx, sessionID, goal, limit)
	if err == nil && len(hits) > 0 {
		return hits, nil
	}

	queries := deriveRecallQueries(goal)
	seen := make(map[string]bool)
	merged := make([]artifact.SearchResult, 0, limit)
	for _, query := range queries {
		results, searchErr := m.Artifact.Search(ctx, sessionID, query, limit)
		if searchErr != nil {
			continue
		}
		for _, result := range results {
			if seen[result.ID] {
				continue
			}
			seen[result.ID] = true
			merged = append(merged, result)
			if len(merged) >= limit {
				return merged, nil
			}
		}
	}

	if len(merged) > 0 {
		return merged, nil
	}
	return merged, err
}

type goalScopeFilterStats struct {
	MessagesFiltered  int
	ToolCallsFiltered int
}

// filterMessagesByGoalScope removes explicitly foreign goal state before any
// compaction can turn it into durable prompt context. Tool calls and their
// results are filtered by call ID so the provider never receives an orphaned
// half of a replay block.
func filterMessagesByGoalScope(history []types.Message, activeGoalID string) ([]types.Message, goalScopeFilterStats) {
	activeGoalID = strings.TrimSpace(activeGoalID)
	dropMessage := make([]bool, len(history))
	toolResultMessages := make(map[string][]int)

	for index, message := range history {
		dropMessage[index] = messageHasForeignGoal(message, activeGoalID)
		if callID := strings.TrimSpace(message.ToolCallID); callID != "" {
			toolResultMessages[callID] = append(toolResultMessages[callID], index)
		}
	}

	filteredCalls := make(map[string]bool)
	for index, message := range history {
		if !dropMessage[index] {
			continue
		}
		for _, call := range message.ToolCalls {
			if callID := strings.TrimSpace(call.ID); callID != "" {
				filteredCalls[callID] = true
			}
		}
		if callID := strings.TrimSpace(message.ToolCallID); callID != "" {
			filteredCalls[callID] = true
		}
	}
	for callID := range filteredCalls {
		for _, index := range toolResultMessages[callID] {
			dropMessage[index] = true
		}
	}

	filtered := make([]types.Message, 0, len(history))
	stats := goalScopeFilterStats{}
	for index, message := range history {
		if dropMessage[index] {
			stats.MessagesFiltered++
			stats.ToolCallsFiltered += len(message.ToolCalls)
			continue
		}

		cloned := message.Clone()
		if len(cloned.ToolCalls) > 0 {
			keptCalls := make([]types.ToolCall, 0, len(cloned.ToolCalls))
			for _, call := range cloned.ToolCalls {
				if filteredCalls[strings.TrimSpace(call.ID)] {
					stats.ToolCallsFiltered++
					continue
				}
				keptCalls = append(keptCalls, call)
			}
			cloned.ToolCalls = keptCalls
			if len(keptCalls) == 0 && strings.TrimSpace(cloned.Content) == "" && len(cloned.ContentParts) == 0 {
				stats.MessagesFiltered++
				continue
			}
		}
		filtered = append(filtered, *cloned)
	}

	return filtered, stats
}

func messageHasForeignGoal(message types.Message, activeGoalID string) bool {
	messageGoalID := strings.TrimSpace(message.Metadata.GetString("goal_id", ""))
	return messageGoalID != "" && messageGoalID != activeGoalID
}

func splitMessages(history []types.Message) ([]types.Message, []types.Message) {
	systemMessages := make([]types.Message, 0, 1)
	nonSystemMessages := make([]types.Message, 0, len(history))
	inLeadingSystemPrefix := true
	for _, message := range history {
		if inLeadingSystemPrefix && strings.EqualFold(strings.TrimSpace(message.Role), "system") {
			systemMessages = append(systemMessages, *message.Clone())
			continue
		}
		inLeadingSystemPrefix = false
		nonSystemMessages = append(nonSystemMessages, *message.Clone())
	}
	return systemMessages, nonSystemMessages
}

// shouldApplyPromptCompactionPressure reports whether Build should drop older
// hot history / trim managed messages. With a token counter, keepRecent only
// runs when estimated tokens exceed MaxPromptTokens. Without a counter, an
// explicit EnablePromptCompaction caller is treated as opting into the
// message-window compact path (unit tests and specialized callers).
func shouldApplyPromptCompactionPressure(messages []types.Message, budget Budget, counter TokenCounter) bool {
	if counter == nil {
		return true
	}
	if budget.MaxPromptTokens <= 0 {
		return false
	}
	return counter(messages) > budget.MaxPromptTokens
}

func keepRecent(messages []types.Message, count int) []types.Message {
	if count <= 0 || len(messages) <= count {
		return cloneMessages(messages)
	}
	start := recentWindowStart(messages, count)
	return cloneMessages(messages[start:])
}

func dropRecent(messages []types.Message, count int) []types.Message {
	if count <= 0 || len(messages) <= count {
		return nil
	}
	start := recentWindowStart(messages, count)
	if start <= 0 {
		return nil
	}
	return cloneMessages(messages[:start])
}

func recentWindowStart(messages []types.Message, count int) int {
	if count <= 0 || len(messages) <= count {
		return 0
	}
	start := len(messages) - count
	if start <= 0 || start >= len(messages) {
		return 0
	}
	start = adjustRecentWindowForToolBlock(messages, start)
	if turnStart := activeUserTurnStart(messages); turnStart >= 0 && turnStart < start {
		return turnStart
	}
	return start
}

func adjustRecentWindowForToolBlock(messages []types.Message, start int) int {
	if start <= 0 || start >= len(messages) {
		return 0
	}
	if messages[start].Role != "tool" {
		return start
	}

	blockStart := start
	for blockStart > 0 && messages[blockStart-1].Role == "tool" {
		blockStart--
	}
	if blockStart > 0 {
		previous := messages[blockStart-1]
		if previous.Role == "assistant" && len(previous.ToolCalls) > 0 {
			return blockStart - 1
		}
	}
	return blockStart
}

func activeUserTurnStart(messages []types.Message) int {
	for index := len(messages) - 1; index >= 0; index-- {
		if !strings.EqualFold(strings.TrimSpace(messages[index].Role), "user") {
			continue
		}
		// Compaction checkpoints and other context-stage user wrappers are not
		// real user turns. Treating them as turn starts hides durable context
		// rehydrated earlier in the same logical turn (especially after mid-turn
		// compact, where the semantic checkpoint is a trailing synthetic user).
		stage := strings.ToLower(strings.TrimSpace(messages[index].Metadata.GetString(metaContextStage, "")))
		if stage != "" {
			continue
		}
		return index
	}
	return -1
}

func activeUserTurnHasReplay(messages []types.Message) bool {
	start := activeUserTurnStart(messages)
	if start < 0 || start >= len(messages)-1 {
		return false
	}

	for _, message := range messages[start+1:] {
		if message.Metadata.GetString("context_stage", "") != "" {
			continue
		}
		switch message.Role {
		case "assistant", "tool":
			return true
		}
	}
	return false
}

func activeTurnContextStages(messages []types.Message) map[string]bool {
	stages := make(map[string]bool)
	start := activeUserTurnStart(messages)
	if start < 0 || start >= len(messages)-1 {
		return stages
	}
	for _, message := range messages[start+1:] {
		stage := strings.TrimSpace(message.Metadata.GetString(metaContextStage, ""))
		if stage == "" {
			continue
		}
		stages[stage] = true
	}
	return stages
}

func activeTurnHasContextSnapshot(messages []types.Message) bool {
	start := activeUserTurnStart(messages)
	if start < 0 || start >= len(messages)-1 {
		return false
	}
	for _, message := range messages[start+1:] {
		if isContextSnapshot(message) {
			return true
		}
	}
	return false
}

func freezeActiveTurnContextMessages(messages []types.Message, turnID string) {
	start := activeUserTurnStart(messages)
	if start < 0 || start >= len(messages)-1 {
		return
	}
	for index := start + 1; index < len(messages); index++ {
		stage := strings.ToLower(strings.TrimSpace(messages[index].Metadata.GetString(metaContextStage, "")))
		if stage == "" || stage == "compaction" || stage == "ledger" || stage == "profile" || stage == "correction" {
			continue
		}
		stampContextSnapshot(&messages[index], turnID)
	}
}

func freezeConversationContextMessages(messages []types.Message) {
	seenUser := false
	for index := range messages {
		stage := strings.ToLower(strings.TrimSpace(messages[index].Metadata.GetString(metaContextStage, "")))
		if strings.EqualFold(strings.TrimSpace(messages[index].Role), "user") && stage == "" {
			seenUser = true
			continue
		}
		if !seenUser || stage == "" || isStableManagedContextStage(stage) {
			continue
		}
		stampContextSnapshot(&messages[index], "")
	}
}

func isStableManagedContextStage(stage string) bool {
	switch strings.ToLower(strings.TrimSpace(stage)) {
	case "ledger", "correction", "profile", "compaction":
		return true
	default:
		return false
	}
}

func stampContextSnapshot(message *types.Message, turnID string) {
	if message == nil {
		return
	}
	if message.Metadata == nil {
		message.Metadata = types.NewMetadata()
	}
	message.Metadata[metaContextSnapshot] = true
	if turnID = strings.TrimSpace(turnID); turnID != "" {
		message.Metadata[metaContextTurnID] = turnID
	}
}

func isContextSnapshot(message types.Message) bool {
	return message.Metadata.GetBool(metaContextSnapshot, false)
}

func cloneMessages(messages []types.Message) []types.Message {
	cloned := make([]types.Message, len(messages))
	for index := range messages {
		cloned[index] = *messages[index].Clone()
	}
	return cloned
}

func trimMessageCount(messages []types.Message, maxMessages int) []types.Message {
	if maxMessages <= 0 || len(messages) <= maxMessages {
		return messages
	}

	systemMessages, stableMessages, dynamicMessages, rawMessages := splitManagedMessages(messages)
	keep := maxMessages - len(systemMessages) - len(stableMessages)
	if keep <= 0 {
		trimmed := append([]types.Message{}, systemMessages...)
		trimmed = append(trimmed, stableMessages...)
		if len(trimmed) > maxMessages {
			return trimmed[:maxMessages]
		}
		return trimmed
	}

	flex := len(dynamicMessages) + len(rawMessages)
	if flex > keep {
		rawMessages, dynamicMessages = trimFlexibleMessageCount(rawMessages, dynamicMessages, keep)
	}

	trimmed := make([]types.Message, 0, len(systemMessages)+len(stableMessages)+len(rawMessages)+len(dynamicMessages))
	trimmed = append(trimmed, systemMessages...)
	trimmed = append(trimmed, stableMessages...)
	trimmed = append(trimmed, rawMessages...)
	trimmed = append(trimmed, dynamicMessages...)
	return trimmed
}

func trimFlexibleMessageCount(rawMessages, dynamicMessages []types.Message, keep int) ([]types.Message, []types.Message) {
	unpinnedRaw, pinnedRaw := splitPinnedRawMessages(rawMessages)
	if keep <= 0 {
		return pinnedRaw, nil
	}

	if len(pinnedRaw) >= keep {
		return pinnedRaw, nil
	}
	keep -= len(pinnedRaw)

	if len(dynamicMessages) > keep {
		dynamicMessages = dynamicMessages[len(dynamicMessages)-keep:]
		keep = 0
	} else {
		keep -= len(dynamicMessages)
	}
	if keep < len(unpinnedRaw) {
		unpinnedRaw = trimRawMessagesFromFrontByCount(unpinnedRaw, keep)
	}
	if len(pinnedRaw) > 0 && len(unpinnedRaw) == 1 && unpinnedRaw[0].Role == "user" {
		// A completed historical turn reduced to only its user prompt no longer
		// carries useful replay context. Prefer the pinned current turn.
		unpinnedRaw = nil
	}
	if len(pinnedRaw) > 0 {
		unpinnedRaw = append(unpinnedRaw, pinnedRaw...)
	}
	return unpinnedRaw, dynamicMessages
}

func splitPinnedRawMessages(rawMessages []types.Message) ([]types.Message, []types.Message) {
	if len(rawMessages) == 0 {
		return nil, nil
	}
	start := activeUserTurnStart(rawMessages)
	if start < 0 {
		return rawMessages, nil
	}
	return rawMessages[:start], rawMessages[start:]
}

func trimRawMessagesFromFrontByCount(messages []types.Message, keep int) []types.Message {
	if keep <= 0 || len(messages) == 0 {
		return nil
	}
	trimmed := messages
	for len(trimmed) > keep {
		next := dropLeadingRawTrimUnit(trimmed)
		if len(next) >= len(trimmed) {
			break
		}
		trimmed = next
	}
	return trimmed
}

func dropLeadingRawTrimUnit(messages []types.Message) []types.Message {
	if len(messages) == 0 {
		return messages
	}

	// Prefer dropping a whole completed user turn. This keeps the next retained
	// raw message provider-valid instead of exposing an assistant tool_use block
	// at the start of the request.
	for index := 1; index < len(messages); index++ {
		if messages[index].Role == "user" {
			return messages[index:]
		}
	}

	if messages[0].Role != "user" {
		// Repair already malformed history by advancing to the next user boundary.
		for index := 1; index < len(messages); index++ {
			if messages[index].Role == "user" {
				return messages[index:]
			}
		}
		return nil
	}

	// A single long user turn may exceed MaxMessages by itself. Preserve its
	// original user prompt and frozen turn-context snapshot as one immutable
	// anchor, then remove the oldest assistant/tool replay unit. Treating the
	// snapshot as replay would detach or delete goal/recall/todo context under
	// pressure and would make the next request rewrite an earlier cache prefix.
	anchorEnd := 1
	for anchorEnd < len(messages) && isContextSnapshot(messages[anchorEnd]) {
		anchorEnd++
	}
	if anchorEnd >= len(messages) {
		return messages
	}
	end := anchorEnd + 1
	switch messages[anchorEnd].Role {
	case "assistant":
		for end < len(messages) && messages[end].Role == "tool" {
			end++
		}
	case "tool":
		for end < len(messages) && messages[end].Role == "tool" {
			end++
		}
	}
	trimmed := make([]types.Message, 0, anchorEnd+len(messages)-end)
	trimmed = append(trimmed, messages[:anchorEnd]...)
	trimmed = append(trimmed, messages[end:]...)
	return trimmed
}

func assembleManagedMessages(systemMessages, stableMessages, rawMessages, dynamicMessages []types.Message) []types.Message {
	trimmed := make([]types.Message, 0, len(systemMessages)+len(stableMessages)+len(rawMessages)+len(dynamicMessages))
	trimmed = append(trimmed, systemMessages...)
	trimmed = append(trimmed, stableMessages...)
	trimmed = append(trimmed, rawMessages...)
	trimmed = append(trimmed, dynamicMessages...)
	return trimmed
}

func trimByTokenBudget(messages []types.Message, budget Budget, counter TokenCounter, metadata map[string]interface{}) []types.Message {
	if counter == nil || budget.MaxPromptTokens <= 0 {
		return messages
	}

	trimmed := cloneMessages(messages)
	for len(trimmed) > 1 && counter(trimmed) > budget.MaxPromptTokens {
		systemMessages, stableMessages, dynamicMessages, rawMessages := splitManagedMessages(trimmed)
		unpinnedRaw, pinnedRaw := splitPinnedRawMessages(rawMessages)

		if len(dynamicMessages) > 0 {
			dynamicMessages = dynamicMessages[:len(dynamicMessages)-1]
			trimmed = assembleManagedMessages(systemMessages, stableMessages, append(unpinnedRaw, pinnedRaw...), dynamicMessages)
			continue
		}

		if len(unpinnedRaw) > 0 {
			next := dropLeadingRawTrimUnit(unpinnedRaw)
			if len(next) >= len(unpinnedRaw) {
				if len(pinnedRaw) == 0 {
					break
				}
				unpinnedRaw = nil
				trimmed = assembleManagedMessages(systemMessages, stableMessages, pinnedRaw, dynamicMessages)
				continue
			}
			unpinnedRaw = next
			trimmed = assembleManagedMessages(systemMessages, stableMessages, append(unpinnedRaw, pinnedRaw...), dynamicMessages)
			continue
		}

		if len(stableMessages) > 0 {
			stableMessages = stableMessages[:len(stableMessages)-1]
			trimmed = assembleManagedMessages(systemMessages, stableMessages, pinnedRaw, dynamicMessages)
			continue
		}

		if len(pinnedRaw) == 0 {
			break
		}
		break
	}

	if metadata != nil {
		metadata["estimated_tokens"] = counter(trimmed)
		metadata["final_message_count"] = len(trimmed)
	}

	return trimmed
}

func shouldRecall(goal string) bool {
	lower := strings.ToLower(goal)
	for _, needle := range []string{
		"stack trace",
		"trace",
		"error",
		"log",
		"failure",
		"evidence",
		"commit",
		"test",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func (m *Manager) shouldBuildWorkspace(goal string) bool {
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return false
	}

	minLength := maxInt(1, m.Strategy.MinWorkspaceQueryLength)
	if len(goal) < minLength {
		return false
	}

	switch strings.ToLower(strings.TrimSpace(m.Strategy.WorkspaceMode)) {
	case WorkspaceModeDisabled:
		return false
	case "", WorkspaceModeBroad:
		return true
	default:
		return hasWorkspaceSignals(goal)
	}
}

func hasWorkspaceSignals(goal string) bool {
	lower := strings.ToLower(strings.TrimSpace(goal))
	if lower == "" {
		return false
	}

	for _, needle := range []string{
		"/", "\\", "./", "../", ".\\", "..\\",
		".go", ".ts", ".tsx", ".js", ".jsx", ".json", ".yaml", ".yml", ".md", ".py", ".rs", ".java", ".cs",
		"workspace", "repo", "repository", "project", "codebase", "source", "directory", "folder",
		"path", "file", "files", "module", "package", "function", "method", "class", "symbol",
		"test", "tests", "error", "stack trace", "trace", "bug", "docs", "documentation", "readme", "config",
		"当前目录", "目录", "路径", "文件", "代码", "函数", "方法", "类", "模块", "包",
		"符号", "测试", "报错", "错误", "堆栈", "仓库", "工程", "项目", "文档", "配置",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}

	return shouldRecall(goal)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func deriveRecallQueries(goal string) []string {
	fields := strings.FieldsFunc(strings.ToLower(goal), func(r rune) bool {
		return r == ' ' || r == ',' || r == '.' || r == ':' || r == ';' || r == '/' || r == '\\' || r == '-' || r == '_' || r == '\n' || r == '\t'
	})

	queries := make([]string, 0, len(fields))
	seen := make(map[string]bool)
	for _, field := range fields {
		field = strings.TrimSpace(field)
		if len(field) < 4 {
			continue
		}
		if seen[field] {
			continue
		}
		seen[field] = true
		queries = append(queries, field)
	}
	return queries
}

func splitManagedMessages(messages []types.Message) ([]types.Message, []types.Message, []types.Message, []types.Message) {
	systemMessages := make([]types.Message, 0, 1)
	stableMessages := make([]types.Message, 0, 2)
	dynamicMessages := make([]types.Message, 0, 6)
	rawMessages := make([]types.Message, 0, len(messages))
	seenUser := false
	for _, message := range messages {
		if stage := message.Metadata.GetString(metaContextStage, ""); stage != "" {
			// Frozen turn snapshots are immutable conversation history. Keeping them
			// in the raw bucket preserves their original position between the user
			// message and later assistant/tool replay.
			if isContextSnapshot(message) || (seenUser && !isStableManagedContextStage(stage)) {
				frozen := *message.Clone()
				stampContextSnapshot(&frozen, "")
				rawMessages = append(rawMessages, frozen)
				continue
			}
			switch stage {
			// Session-stable cold layers may sit after system and before raw history.
			// Mutable/request-local layers stay in the dynamic tail so trim/assemble
			// never reorders them in front of conversation turns.
			case "ledger", "correction", "profile", "compaction":
				stableMessages = append(stableMessages, *message.Clone())
			case "fact_ledger", "workspace", "team", "recall", "warm_memory", "observation", "todo_state", "project_memory", "project_memory_recall":
				dynamicMessages = append(dynamicMessages, *message.Clone())
			default:
				dynamicMessages = append(dynamicMessages, *message.Clone())
			}
			continue
		}
		if message.Role == "system" {
			systemMessages = append(systemMessages, *message.Clone())
			continue
		}
		if strings.EqualFold(strings.TrimSpace(message.Role), "user") {
			seenUser = true
		}
		rawMessages = append(rawMessages, *message.Clone())
	}
	return systemMessages, stableMessages, dynamicMessages, rawMessages
}

func ledgerStoreFromSearcher(searcher ArtifactSearcher) LedgerStore {
	if searcher == nil {
		return nil
	}
	store, ok := searcher.(LedgerStore)
	if !ok {
		return nil
	}
	return store
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// buildTurnID prefers the durable turn identity over the provider-call trace.
// TraceID remains the fallback for older callers that do not carry TurnID.
func buildTurnID(input BuildInput) string {
	return firstNonEmpty(strings.TrimSpace(input.TurnID), strings.TrimSpace(input.TraceID))
}

func (m *Manager) emitEvent(eventType, traceID, sessionID string, payload map[string]interface{}) {
	if m == nil || m.Events == nil {
		return
	}
	m.Events.Publish(runtimeevents.Event{
		Type:      eventType,
		TraceID:   traceID,
		AgentName: m.Agent,
		SessionID: sessionID,
		Payload:   payload,
	})
}

func buildProjectMemoryMessage(notes []memorystore.Note, tokenBudget int) (*types.Message, []string) {
	if len(notes) == 0 {
		return nil, nil
	}
	content := strings.TrimSpace(memorystore.FormatNotes(notes, tokenBudget))
	if content == "" {
		return nil, nil
	}
	ids := make([]string, 0, len(notes))
	for _, note := range notes {
		if id := strings.TrimSpace(note.ID); id != "" {
			ids = append(ids, id)
		}
	}
	message := types.NewAssistantMessage(content)
	if message.Metadata == nil {
		message.Metadata = types.Metadata{}
	}
	message.Metadata["context_stage"] = "project_memory"
	message.Metadata["project_memory_count"] = len(notes)
	if len(ids) > 0 {
		message.Metadata["project_memory_ids"] = append([]string(nil), ids...)
	}
	return message, ids
}

func buildWorkspaceMessage(ctx *workspace.WorkspaceContext) (*types.Message, string) {
	if ctx == nil {
		return nil, ""
	}
	lines := make([]string, 0, 8)
	lines = append(lines, "Workspace recall:")
	summary := summarizeLine(ctx.Summary, 240)
	if summary != "" {
		lines = append(lines, "Summary: "+summary)
	}
	if len(ctx.Files) > 0 {
		lines = append(lines, "Top files: "+strings.Join(limitStrings(ctx.Files, 5), ", "))
	}
	if len(ctx.Symbols) > 0 {
		lines = append(lines, "Top symbols: "+strings.Join(limitSymbolNames(ctx.Symbols, 8), ", "))
	}
	if len(ctx.Chunks) > 0 {
		lines = append(lines, "Relevant snippets:")
		for i, chunk := range ctx.Chunks {
			if i >= 3 {
				break
			}
			excerpt := summarizeLine(chunk.Content, 360)
			if excerpt == "" {
				continue
			}
			location := chunk.FilePath
			if chunk.StartLine > 0 && chunk.EndLine >= chunk.StartLine {
				location = fmt.Sprintf("%s:%d-%d", location, chunk.StartLine, chunk.EndLine)
			}
			lines = append(lines, "- "+location+"\n"+excerpt)
		}
	}
	if len(lines) <= 1 {
		return nil, ""
	}
	message := types.NewAssistantMessage(strings.Join(lines, "\n"))
	message.Metadata["context_stage"] = "workspace"
	return message, summary
}

func buildProfileMessage(profile map[string]interface{}) (*types.Message, map[string]interface{}) {
	if len(profile) == 0 {
		return nil, nil
	}

	metadata := map[string]interface{}{}
	lines := []string{"Profile context:"}
	if value := profileString(profile, "name"); value != "" {
		lines = append(lines, "Profile: "+value)
		metadata["profile_name"] = value
	}
	if value := profileString(profile, "agent"); value != "" {
		lines = append(lines, "Agent: "+value)
		metadata["profile_agent"] = value
	}
	if value := profileString(profile, "reference"); value != "" {
		metadata["profile_reference"] = value
	}
	if value := profileString(profile, "root"); value != "" {
		metadata["profile_root"] = value
	}

	resourceCount := 0
	if resources, ok := profile["resources"].(map[string]interface{}); ok {
		if memory := summarizeProfileResource(resources, "memory", 360); memory != "" {
			lines = append(lines, "Memory snapshot: "+memory)
			resourceCount++
		}
		if notes := summarizeProfileResource(resources, "notes", 360); notes != "" {
			lines = append(lines, "Notes: "+notes)
			resourceCount++
		}
	}
	if resourceCount == 0 {
		if value := profileString(profile, "memory_path"); value != "" {
			lines = append(lines, "Memory file: "+value)
			resourceCount++
		}
		if value := profileString(profile, "notes_path"); value != "" {
			lines = append(lines, "Notes file: "+value)
			resourceCount++
		}
	}
	if len(lines) <= 1 {
		return nil, nil
	}

	metadata["profile_resource_count"] = resourceCount
	sourceRefs := buildProfileSourceRefs(profile)
	if len(sourceRefs) > 0 {
		metadata["profile_source_refs"] = sourceRefs
		metadata["source_refs"] = sourceRefs
	}
	message := types.NewAssistantMessage(strings.Join(lines, "\n"))
	message.Metadata["context_stage"] = "profile"
	for key, value := range metadata {
		message.Metadata[key] = value
	}
	if len(sourceRefs) > 0 {
		message.Metadata["source_refs"] = sourceRefs
	}
	return message, metadata
}

func buildProfileSourceRefs(profile map[string]interface{}) []string {
	if len(profile) == 0 {
		return nil
	}

	refs := make([]string, 0, 2)
	identity := firstNonEmpty(
		profileString(profile, "root"),
		profileString(profile, "reference"),
		profileString(profile, "name"),
	)

	if value := profileString(profile, "memory_path"); value != "" {
		refs = append(refs, "profile-resource:memory:"+value)
	} else if identity != "" && profileHasResource(profile, "memory") {
		refs = append(refs, "profile-resource:memory:"+identity)
	}
	if value := profileString(profile, "notes_path"); value != "" {
		refs = append(refs, "profile-resource:notes:"+value)
	} else if identity != "" && profileHasResource(profile, "notes") {
		refs = append(refs, "profile-resource:notes:"+identity)
	}
	return mergeSourceRefs(refs)
}

func mergeSourceRefsFromEntries(entries []artifact.MemoryEntry) []string {
	if len(entries) == 0 {
		return nil
	}
	refs := make([]string, 0)
	for _, entry := range entries {
		refs = mergeSourceRefs(refs, entry.SourceRefs)
	}
	return refs
}

func extractProfileSourceRefs(refs []string) []string {
	filtered := make([]string, 0, len(refs))
	for _, ref := range refs {
		switch {
		case strings.HasPrefix(ref, "profile-resource:memory:"),
			strings.HasPrefix(ref, "profile-resource:notes:"):
			filtered = append(filtered, ref)
		}
	}
	return mergeSourceRefs(filtered)
}

func profileSourceKindCounts(refs []string) map[string]int {
	if len(refs) == 0 {
		return nil
	}
	counts := make(map[string]int)
	for _, ref := range refs {
		switch {
		case strings.HasPrefix(ref, "profile-resource:memory:"):
			counts["memory"]++
		case strings.HasPrefix(ref, "profile-resource:notes:"):
			counts["notes"]++
		}
	}
	if len(counts) == 0 {
		return nil
	}
	return counts
}

func profileHasResource(profile map[string]interface{}, key string) bool {
	resources, ok := profile["resources"].(map[string]interface{})
	if !ok || len(resources) == 0 {
		return false
	}
	item, ok := resources[key].(map[string]interface{})
	return ok && len(item) > 0
}

func summarizeEntrySources(refs []string) string {
	if len(refs) == 0 {
		return ""
	}
	labels := make([]string, 0, 2)
	for _, ref := range refs {
		switch {
		case strings.HasPrefix(ref, "profile-resource:memory:"):
			labels = append(labels, "source=profile_memory")
		case strings.HasPrefix(ref, "profile-resource:notes:"):
			labels = append(labels, "source=profile_notes")
		}
	}
	labels = mergeSourceRefs(labels)
	return strings.Join(labels, ", ")
}

func cloneMetadataMap(input map[string]interface{}) map[string]interface{} {
	if len(input) == 0 {
		return nil
	}
	cloned := make(map[string]interface{}, len(input))
	for key, value := range input {
		cloned[key] = cloneMetadataValue(value)
	}
	return cloned
}

func cloneMetadataValue(value interface{}) interface{} {
	switch typed := value.(type) {
	case map[string]interface{}:
		return cloneMetadataMap(typed)
	case []interface{}:
		cloned := make([]interface{}, len(typed))
		for index, item := range typed {
			cloned[index] = cloneMetadataValue(item)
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

func summarizeProfileResource(resources map[string]interface{}, key string, limit int) string {
	item, ok := resources[key].(map[string]interface{})
	if !ok || len(item) == 0 {
		return ""
	}
	if value := profileString(item, "content"); value != "" {
		return summarizeLine(value, limit)
	}
	if value := profileString(item, "path"); value != "" {
		return value
	}
	return ""
}

func profileString(values map[string]interface{}, key string) string {
	if len(values) == 0 {
		return ""
	}
	raw, ok := values[key]
	if !ok {
		return ""
	}
	value, ok := raw.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(value)
}

func limitStrings(values []string, limit int) []string {
	if limit <= 0 || len(values) <= limit {
		return values
	}
	return values[:limit]
}

func limitSymbolNames(values []workspace.SymbolInfo, limit int) []string {
	if limit <= 0 || len(values) == 0 {
		return nil
	}
	if len(values) > limit {
		values = values[:limit]
	}
	names := make([]string, 0, len(values))
	for _, symbol := range values {
		if strings.TrimSpace(symbol.Name) == "" {
			continue
		}
		names = append(names, strings.TrimSpace(symbol.Name))
	}
	return names
}
