package compactruntime

import (
	"context"
	"errors"
	"math"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextreconcile"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const (
	ModeAuto          = agentconfig.CompactModeAuto
	ModeSummary       = agentconfig.CompactModeSummary
	ModeNative        = agentconfig.CompactModeNative
	ModeDeterministic = agentconfig.CompactModeDeterministic
	ModeHandoff       = "handoff" // manual, read-only; never a model preference

	PhasePreTurn = "pre_turn"
	PhaseMidTurn = "mid_turn"

	// defaultAutoCompactRatio is the fallback trigger/budget ratio when a model
	// capability does not pin auto_compact_ratio/auto_compact_token_limit.
	// Lowered 0.9 -> 0.8 (2026-10-14 overflow postmortem): 0.9 only left
	// headroom for ~1.11x provider-vs-local counting divergence, while
	// wire-format escaping measured 1.18-1.25x; 0.8 covers up to 1.25x.
	// Higher-divergence providers still need per-model ratios/limits.
	defaultAutoCompactRatio         = 0.8
	defaultAutoCompactContextWindow = llm.DefaultContextWindowTokens
	defaultKeepRecentMessages       = 8
)

// TokenCounter estimates message token usage for trigger decisions.
type TokenCounter func([]types.Message) int

// Request describes one auto compact evaluation.
type Request struct {
	Session            llm.SessionContext `json:"-"`
	TriggerReason      string
	PromptCacheKey     string
	SessionID          string
	TaskID             string
	Provider           string
	Model              string
	Mode               string
	Force              bool
	History            []types.Message
	KeepRecentMessages int
	// ReplacementTokenLimit optionally fits the summary and recent replay to a
	// concrete message budget, such as prompt budget minus tool schema tokens.
	ReplacementTokenLimit int
	Phase                 string
	CountTokens           TokenCounter
	// ObservedTokens is the full prompt projection, including tool schemas.
	// When absent, CountTokens measures only the messages in History.
	ObservedTokens    int
	HasObservedTokens bool
	// Tools optionally carries the caller's frozen chat tool surface. When set,
	// summary mode keeps that tools prefix and forces tool_choice=none so the
	// summary pass can reuse provider prompt cache without executing tools.
	Tools []types.ToolDefinition
	// InputBudget optionally carries the enforced provider input budget — the
	// same number the prompt preflight gate admits a request against:
	// min(prompt budget, context window − reserved output tokens). When > 0 and
	// lower than the capability-derived trigger, the trigger is lowered to it.
	InputBudget int
	// ToolSchemaTokens reserves the frozen tool surface's share of the input
	// budget only for the message-only fallback.
	ToolSchemaTokens int
}

func (r Request) cacheKey() string {
	if key := strings.TrimSpace(r.PromptCacheKey); key != "" {
		return key
	}
	return strings.TrimSpace(r.SessionID)
}

// Native -> summary fallback rebuilds only the branch description. The
// triggering window belongs to the history owner, never to the transport.
func (r Request) modelSession(implementation string) llm.SessionContext {
	s := r.Session
	if s.ThreadID == "" || s.ThreadID != strings.TrimSpace(r.SessionID) {
		return llm.SessionContext{}
	}
	c := llm.CompactionContext{Trigger: "automatic", Reason: r.TriggerReason, Phase: normalizedPhase(r.Phase), Implementation: implementation}
	switch c.Reason {
	case "manual":
		c.Trigger = "manual"
		s.TurnID, s.ParentTurnID, s.RootTurnID = "", "", ""
	case "":
		c.Reason = "context_limit"
	}
	s.Compaction = c
	return s
}

// Result captures a successful history replacement.
type Result struct {
	Mode               string
	Phase              string
	ResolvedProvider   string
	ResolvedModel      string
	TriggerTokenLimit  int
	MaxContextTokens   int
	TokenBefore        int
	TokenAfter         int
	Usage              *types.TokenUsage
	UsageSource        string
	CompactedMessages  int
	CheckpointIDs      []string
	ReplacementHistory []types.Message
	Reconciliation     *contextreconcile.Report
	// MemoryRefresh records the bounded post-compact memory barrier. A
	// degraded result means the replacement history is still valid but the
	// project summary/recall may remain one revision behind.
	MemoryRefresh *contextmgr.MemoryRefreshResult
}

// Status captures skip/failure context for observability.
type Status struct {
	Mode                 string
	Phase                string
	Reason               string
	NativeFallbackReason string
	// HandoffText is a manual response only. Never copy it into events or errors.
	HandoffText       string `json:"-"`
	ResolvedProvider  string
	ResolvedModel     string
	TriggerTokenLimit int
	MaxContextTokens  int
	TokenBefore       int
}

// Adapter performs one concrete compaction mode.
type Adapter interface {
	Compact(ctx context.Context, req Request, threshold threshold, counter TokenCounter) (*Result, string, error)
}

// Runtime routes compaction requests to the configured adapter.
type Runtime struct {
	llmRuntime     *llm.LLMRuntime
	contextManager *contextmgr.Manager
	summary        Adapter
	native         Adapter
}

type threshold struct {
	ResolvedProvider  string
	ResolvedModel     string
	Mode              string
	NativeDisabled    bool
	MaxContextTokens  int
	TriggerTokenLimit int
}

// New creates a compaction runtime with model-summary and native protocol adapters.
func New(llmRuntime *llm.LLMRuntime, contextManager *contextmgr.Manager) *Runtime {
	return &Runtime{
		llmRuntime:     llmRuntime,
		contextManager: contextManager,
		summary: &SummaryAdapter{
			llmRuntime:     llmRuntime,
			contextManager: contextManager,
		},
		native: &NativeAdapter{
			llmRuntime:     llmRuntime,
			contextManager: contextManager,
		},
	}
}

// MaybeCompact evaluates the current history and runs the selected auto compact mode when needed.
func (r *Runtime) MaybeCompact(ctx context.Context, req Request) (*Result, Status, error) {
	mode, ok := ParseMode(req.Mode)
	status := Status{Mode: mode, Phase: normalizedPhase(req.Phase)}
	if !ok {
		status.Reason = "unsupported_compact_mode"
		return nil, status, nil
	}
	req.History = types.WithoutProjectMemory(req.History)
	if len(req.History) == 0 {
		status.Reason = "history_empty"
		return nil, status, nil
	}

	counter := req.CountTokens
	if counter == nil && r != nil && r.llmRuntime != nil {
		counter = r.llmRuntime.CountMessagesTokens
	}
	if counter == nil {
		status.Reason = "token_counter_unavailable"
		return nil, status, nil
	}

	limit, ok := resolveAutoCompactThreshold(r.llmRuntime, req.Provider, req.Model, mode)
	if !ok {
		if req.Force && mode == ModeSummary {
			limit = resolveForcedSummaryThreshold(r.llmRuntime, req.Provider, req.Model)
			ok = true
		}
	}
	if !ok {
		status.Reason = "missing_model_capability"
		status.ResolvedProvider, status.ResolvedModel = resolveRuntimeProviderModel(r.llmRuntime, req.Provider, req.Model)
		status.TokenBefore = resolveObservedTokenCount(req, counter)
		return nil, status, nil
	}
	status.Mode = limit.Mode
	status.ResolvedProvider = limit.ResolvedProvider
	status.ResolvedModel = limit.ResolvedModel
	limit.TriggerTokenLimit = req.alignTriggerWithInputBudget(limit.TriggerTokenLimit)
	status.TriggerTokenLimit = limit.TriggerTokenLimit
	status.MaxContextTokens = limit.MaxContextTokens
	status.TokenBefore = resolveObservedTokenCount(req, counter)
	if !req.Force && status.TokenBefore <= limit.TriggerTokenLimit {
		status.Reason = "below_limit"
		return nil, status, nil
	}
	if limit.Mode == ModeNative && limit.NativeDisabled {
		status.Reason = "remote_compact_disabled"
		return nil, status, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, status, err
	}

	if req.KeepRecentMessages <= 0 {
		req.KeepRecentMessages = resolveKeepRecentMessages(r.contextManager)
	}
	if req.KeepRecentMessages <= 0 {
		req.KeepRecentMessages = defaultKeepRecentMessages
	}
	req.Provider = limit.ResolvedProvider
	req.Model = limit.ResolvedModel
	req.Mode = limit.Mode
	req.Phase = status.Phase

	adapter, reason := r.adapterForMode(limit.Mode)
	if adapter == nil {
		status.Reason = reason
		return nil, status, nil
	}

	result, reason, err := adapter.Compact(ctx, req, limit, counter)
	// Resolve the chain once for all callers, including standalone CLI and
	// direct HTTP turns. An explicit /compact native is a strict protocol probe.
	if mode == ModeAuto && status.ShouldFallbackToSummary(ctx, result, err) && r.summary != nil {
		status.NativeFallbackReason = reason
		if reason == "" {
			status.NativeFallbackReason = "remote_compaction_unavailable"
		}
		status.Mode, limit.Mode, req.Mode = ModeSummary, ModeSummary, ModeSummary
		result, reason, err = r.summary.Compact(ctx, req, limit, counter)
	}
	if llm.IsHistoryRejection(err) {
		status.Reason = strings.ToLower(llm.ClassifyFailureCode(err))
		return nil, status, err
	}
	if reason != "" {
		status.Reason = reason
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, status, ctxErr
	}
	if result == nil {
		return nil, status, err
	}
	if result.Mode == "" {
		result.Mode = limit.Mode
	}
	if r.contextManager != nil && limit.Mode != ModeDeterministic {
		phase := normalizedPhase(req.Phase)
		refresh, _ := r.contextManager.RefreshMemoryAfterCompaction(ctx, contextmgr.MemoryRefreshRequest{
			SessionID: req.SessionID,
			Phase:     phase,
			Reason:    "compact_" + phase,
		})
		result.MemoryRefresh = &refresh
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, status, ctxErr
		}
	}
	return result, status, err
}

// ShouldFallbackToSummary distinguishes an unavailable native endpoint from
// an explicit rejection of the history. Only the former permits a rewrite.
func (s Status) ShouldFallbackToSummary(ctx context.Context, result *Result, err error) bool {
	return s.Mode == ModeNative && canRetryCompaction(ctx, err) &&
		(err != nil || result == nil || len(result.ReplacementHistory) == 0)
}

func canRetryCompaction(ctx context.Context, err error) bool {
	return ctx.Err() == nil && !errors.Is(err, context.Canceled) && !llm.IsHistoryRejection(err)
}

// AddFailureFields records the resolved adapter and failure separately from
// the caller's requested_mode and trigger_reason. Never publish HandoffText.
func (s Status) AddFailureFields(payload map[string]any, err error, fallbackReason string) {
	if s.Mode != "" {
		payload["mode"] = s.Mode
	}
	if s.NativeFallbackReason != "" {
		payload["fallback_from_mode"] = ModeNative
		payload["fallback_reason"] = s.NativeFallbackReason
	}
	if s.Reason != "" {
		fallbackReason = s.Reason
	}
	diagnostic := llm.DiagnoseFailure(err)
	payload["reason"] = fallbackReason
	payload["error"] = err.Error()
	payload["error_code"] = diagnostic.ErrorCode
	payload["retryable"] = diagnostic.Retryable
	payload["trigger_token_limit"] = s.TriggerTokenLimit
	payload["max_context_tokens"] = s.MaxContextTokens
}

func resolveObservedTokenCount(req Request, counter TokenCounter) int {
	if req.HasObservedTokens {
		return req.ObservedTokens
	}
	if counter == nil {
		return 0
	}
	return counter(req.History)
}

// alignTriggerWithInputBudget compares like quantities at the provider gate:
//
//	messages + tool schemas <= min(prompt budget, context window − reserved output)
//
// A projected prompt already includes tools. Only a message count needs a
// smaller ceiling. If tools alone exhaust the gate, leave the ceiling intact
// for preflight to report tool_schema_exceeds_budget.
func (req Request) alignTriggerWithInputBudget(trigger int) int {
	if req.InputBudget > 0 && (trigger <= 0 || req.InputBudget < trigger) {
		trigger = req.InputBudget
	}
	if !req.HasObservedTokens && req.ToolSchemaTokens > 0 && req.ToolSchemaTokens < trigger {
		trigger -= req.ToolSchemaTokens
	}
	return trigger
}

func resolveAutoCompactThreshold(runtime *llm.LLMRuntime, providerName, model, requestedMode string) (threshold, bool) {
	resolvedProvider, resolvedModel, capability, ok := llm.ResolveRuntimeModelCapability(runtime, providerName, model)
	if !ok {
		resolvedProvider, resolvedModel = resolveRuntimeProviderModel(runtime, providerName, model)
		if contextWindow := resolveProviderContextWindow(runtime, resolvedProvider); contextWindow > 0 {
			return autoCompactThresholdForWindow(resolvedProvider, resolvedModel, requestedMode, contextWindow), true
		}
		return defaultAutoCompactThreshold(resolvedProvider, resolvedModel, requestedMode), true
	}

	limit := threshold{
		ResolvedProvider: resolvedProvider,
		ResolvedModel:    resolvedModel,
		Mode:             resolveAutoCompactMode(requestedMode, capability.AutoCompactMode, capability.SupportsRemoteCompact),
		NativeDisabled:   capability.SupportsRemoteCompact != nil && !*capability.SupportsRemoteCompact,
		MaxContextTokens: capability.MaxContextTokens,
	}
	if limit.MaxContextTokens <= 0 {
		limit.MaxContextTokens = resolveProviderContextWindow(runtime, resolvedProvider)
	}
	if capability.AutoCompactTokenLimit > 0 {
		limit.TriggerTokenLimit = capability.AutoCompactTokenLimit
	}
	if limit.TriggerTokenLimit <= 0 && capability.MaxContextTokens > 0 {
		ratio := capability.AutoCompactRatio
		if ratio <= 0 || ratio >= 1 {
			ratio = defaultAutoCompactRatio
		}
		limit.TriggerTokenLimit = int(math.Floor(float64(capability.MaxContextTokens) * ratio))
	}
	if capability.MaxContextTokens > 0 && limit.TriggerTokenLimit > capability.MaxContextTokens {
		limit.TriggerTokenLimit = capability.MaxContextTokens
	}
	if limit.TriggerTokenLimit <= 0 {
		fallback := autoCompactThresholdForWindow(resolvedProvider, resolvedModel, requestedMode, limit.MaxContextTokens)
		limit.MaxContextTokens, limit.TriggerTokenLimit = fallback.MaxContextTokens, fallback.TriggerTokenLimit
	}
	return limit, true
}

func defaultAutoCompactThreshold(providerName, model, requestedMode string) threshold {
	return autoCompactThresholdForWindow(providerName, model, requestedMode, defaultAutoCompactContextWindow)
}

func autoCompactThresholdForWindow(providerName, model, requestedMode string, contextWindow int) threshold {
	if contextWindow <= 0 {
		contextWindow = defaultAutoCompactContextWindow
	}
	return threshold{
		ResolvedProvider:  strings.TrimSpace(providerName),
		ResolvedModel:     strings.TrimSpace(model),
		Mode:              resolveAutoCompactMode(requestedMode, "", nil),
		MaxContextTokens:  contextWindow,
		TriggerTokenLimit: int(math.Floor(float64(contextWindow) * defaultAutoCompactRatio)),
	}
}

func resolveProviderContextWindow(runtime *llm.LLMRuntime, providerName string) int {
	if runtime == nil || strings.TrimSpace(providerName) == "" {
		return 0
	}
	provider, err := runtime.GetProvider(providerName)
	if err != nil || provider == nil {
		return 0
	}
	capabilities := provider.GetCapabilities()
	if capabilities == nil || capabilities.MaxContextTokens <= 0 {
		return 0
	}
	return capabilities.MaxContextTokens
}

func resolveForcedSummaryThreshold(runtime *llm.LLMRuntime, providerName, model string) threshold {
	resolvedProvider, resolvedModel := resolveRuntimeProviderModel(runtime, providerName, model)
	return threshold{
		ResolvedProvider: strings.TrimSpace(resolvedProvider),
		ResolvedModel:    strings.TrimSpace(resolvedModel),
		Mode:             ModeSummary,
	}
}

func resolveRuntimeProviderModel(runtime *llm.LLMRuntime, providerName, model string) (string, string) {
	resolvedProvider := strings.TrimSpace(providerName)
	if runtime != nil {
		if resolved := runtime.ResolveProviderName(resolvedProvider); resolved != "" {
			resolvedProvider = resolved
		}
		if resolvedProvider == "" {
			resolvedProvider = runtime.ResolveProviderName(model)
		}
		if resolvedProvider == "" {
			resolvedProvider = strings.TrimSpace(runtime.DefaultProvider())
		}
	}

	resolvedModel := strings.TrimSpace(model)
	if resolvedModel == "" && runtime != nil {
		resolvedModel = strings.TrimSpace(runtime.DefaultModel())
	}

	return strings.TrimSpace(resolvedProvider), strings.TrimSpace(resolvedModel)
}

func (r *Runtime) adapterForMode(mode string) (Adapter, string) {
	if r == nil {
		return nil, "compact_runtime_unavailable"
	}
	switch mode {
	case ModeSummary, ModeDeterministic:
		if r.summary == nil {
			return nil, "summary_adapter_unavailable"
		}
		return r.summary, ""
	case ModeNative:
		if r.native == nil {
			return nil, "native_adapter_unavailable"
		}
		return r.native, ""
	default:
		return nil, "unsupported_compact_mode"
	}
}

func resolveAutoCompactMode(requestedMode, capabilityMode string, supportsNative *bool) string {
	if mode, ok := ParseMode(requestedMode); !ok || mode != ModeAuto {
		return mode // explicit native is checked against NativeDisabled before dispatch
	}
	mode, ok := ParseMode(capabilityMode)
	if !ok || (mode != ModeAuto && mode != ModeNative) {
		return mode
	}
	// Preserve legacy native-only cards, but an explicit opt-out always wins.
	if (supportsNative == nil && mode == ModeNative) || (supportsNative != nil && *supportsNative) {
		return ModeNative
	}
	return ModeSummary
}

// ParseCommandMode additionally admits read-only handoff previews.
func ParseCommandMode(raw string) (string, bool) {
	if strings.EqualFold(strings.TrimSpace(raw), ModeHandoff) {
		return ModeHandoff, true
	}
	return ParseMode(raw)
}

// ParseMode validates a compaction strategy. Only an omitted
// mode implies auto; unknown values must not silently select another adapter.
func ParseMode(raw string) (string, bool) {
	mode, ok := agentconfig.NormalizeAutoCompactMode(raw)
	if ok && mode == "" {
		return ModeAuto, true
	}
	return mode, ok
}

func normalizedPhase(phase string) string {
	phase = strings.TrimSpace(phase)
	if phase == "" {
		return PhasePreTurn
	}
	return phase
}

func resolveKeepRecentMessages(manager *contextmgr.Manager) int {
	if manager == nil {
		return 0
	}
	if manager.Budget.KeepRecentMessages > 0 {
		return manager.Budget.KeepRecentMessages
	}
	return 0
}
