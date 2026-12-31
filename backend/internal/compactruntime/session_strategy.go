package compactruntime

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func resolveSessionStrategy(runtime *llm.LLMRuntime, requested string, limit *threshold, status *Status) error {
	strategy, valid := agentconfig.NormalizeCompactSessionStrategy(limit.SessionStrategy)
	if !valid {
		return fmt.Errorf("unknown compact_session_strategy: %q", limit.SessionStrategy)
	}
	if runtime != nil {
		provider, _ := runtime.GetProvider(limit.ResolvedProvider)
		if provider != nil && provider.Name() == "codex" && strategy == "" {
			strategy = agentconfig.CompactSessionCodex
		} else if local, ok := provider.(*llm.ProviderWrapper); ok && local.Name() != "codex" {
			limit.SessionStrategy = ""
			return nil
		}
	}
	limit.SessionStrategy, status.CompactSessionStrategy = strategy, strategy
	if strategy != agentconfig.CompactSessionNew {
		return nil
	}
	configured, _ := ParseMode(limit.ConfiguredMode)
	if requested == ModeNative || requested == ModeAuto && configured == ModeNative {
		return fmt.Errorf("compact_session_strategy: new_session requires portable compression, incompatible with %s", limit.Mode)
	}
	if limit.Mode == ModeNative {
		limit.Mode, status.Mode = ModeSummary, ModeSummary
		status.NativeFallbackReason = "new_session_requires_portable_summary"
	}
	return nil
}

func stageCompactSession(req Request, limit threshold, result *Result, counter TokenCounter) error {
	active := req.activeSession()
	thread, cacheKey := req.upstreamID(), req.cacheKey()
	start := req.Session.Epoch - active.Epoch
	newThread := limit.SessionStrategy == agentconfig.CompactSessionNew
	if newThread {
		thread = uuid.NewString()
		cacheKey, start = thread, req.Session.Epoch+1
	}
	result.CompactSessionStrategy = limit.SessionStrategy
	var replacement []types.Message
	checkpoint := -1
	for _, row := range result.ReplacementHistory {
		if row.Metadata.GetString(types.MetadataKeyContextStage, "") == "compaction" {
			if checkpoint >= 0 {
				return fmt.Errorf("multiple compact session checkpoints")
			}
			checkpoint = len(replacement)
			row = *row.Clone()
			row.Metadata[llm.CompactStrategyKey] = limit.SessionStrategy
			row.Metadata[llm.HandoffSourceKey] = req.SessionID
			row.Metadata[llm.CompactCacheKey] = cacheKey
			if thread != req.SessionID {
				row.Metadata[llm.HandoffThreadKey] = thread
				row.Metadata[llm.HandoffEpochKey] = strconv.Itoa(start)
			}
		} else if newThread && !llm.IsStableSessionPolicy(row) {
			continue
		}
		replacement = append(replacement, row)
	}
	if checkpoint < 0 {
		return fmt.Errorf("missing compact session checkpoint")
	}
	if !newThread {
		replacement = restoreUserIntent(req, limit, replacement, checkpoint, counter)
	}
	annotateLocalReplacementTail(replacement)
	result.ReplacementHistory = replacement
	result.CompactedMessages = max(0, len(req.History)-len(replacement)+1)
	return nil
}

func restoreUserIntent(req Request, limit threshold, replacement []types.Message, checkpoint int, counter TokenCounter) []types.Message {
	ceiling := req.ReplacementTokenLimit
	if ceiling <= 0 {
		ceiling = limit.MaxContextTokens
	}
	if !req.Force {
		ceiling = min(ceiling, resolveObservedTokenCount(req, counter)-1)
	}
	budget := min(localRetainedRecentMaxTokens, ceiling-counter(replacement))
	if budget <= 0 {
		return replacement
	}
	var retained []types.Message
	for index := len(req.History) - 1; index >= 0 && budget > 0; index-- {
		row := req.History[index]
		if !isRealCompactionUserMessage(row) || row.Metadata.GetBool(types.MetadataKeyTransientPrompt, false) {
			continue
		}
		intent := compactUserMessageForPrompt(row)
		cost := max(1, counter([]types.Message{*intent}))
		if cost <= budget {
			retained = append(retained, *intent)
			budget -= cost
		}
	}
	if len(retained) == 0 {
		return replacement
	}
	slices.Reverse(retained)
	candidate := slices.Insert(slices.Clone(replacement), checkpoint, retained...)
	if counter(candidate) > ceiling {
		return replacement
	}
	return candidate
}
