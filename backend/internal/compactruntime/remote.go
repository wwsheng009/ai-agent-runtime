package compactruntime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type NativeAdapter struct {
	llmRuntime *llm.LLMRuntime
	// contextManager is the only route to the durable fact ledger. The provider
	// owns the compaction summary; the declarative residue it drops has to be
	// recorded locally or nothing carries it past this boundary.
	contextManager *contextmgr.Manager
}

func (a *NativeAdapter) Compact(ctx context.Context, req Request, limit threshold, counter TokenCounter) (*Result, string, error) {
	if a == nil || a.llmRuntime == nil {
		return nil, "native_adapter_unavailable", nil
	}

	provider, err := a.llmRuntime.GetProvider(strings.TrimSpace(limit.ResolvedProvider))
	if err != nil || provider == nil {
		return nil, "provider_unavailable", nil
	}

	compactor, ok := provider.(llm.RemoteCompactionProvider)
	if !ok || compactor == nil {
		return nil, "remote_compact_unsupported", nil
	}

	sent := nativeRequestHistory(req)
	response, err := compactor.RemoteCompact(ctx, llm.RemoteCompactRequest{
		Session:            req.modelSession(ModeNative),
		PromptCacheKey:     req.cacheKey(),
		SessionID:          req.upstreamID(),
		TaskID:             strings.TrimSpace(req.TaskID),
		Provider:           strings.TrimSpace(limit.ResolvedProvider),
		Model:              strings.TrimSpace(limit.ResolvedModel),
		History:            sent,
		Tools:              cloneToolDefinitions(req.Tools),
		OmitTools:          req.OmitTools,
		KeepRecentMessages: req.KeepRecentMessages,
		Phase:              normalizedPhase(req.Phase),
		TriggerTokenLimit:  limit.TriggerTokenLimit,
		MaxContextTokens:   limit.MaxContextTokens,
	})
	if err != nil {
		if errors.Is(err, llm.ErrRemoteCompactUnsupported) {
			return nil, "remote_compact_unsupported", nil
		}
		return nil, "remote_compact_failed", fmt.Errorf("native compact failed: %w", err)
	}
	if response == nil || len(response.ReplacementHistory) == 0 {
		return nil, "remote_compact_empty", nil
	}

	// Store both representations on one row. Responses replays the opaque
	// output item instead of Content. A different target sees only Content.
	// The portable form must come from the source, never the encrypted item.
	var checkpoint *types.Message
	for i := range response.ReplacementHistory {
		msg := &response.ReplacementHistory[i]
		if msg.Metadata.GetString("compact_mode", "") != ModeNative || msg.Metadata.GetString(types.MetadataKeyContextStage, "") != "compaction" {
			continue
		}
		if checkpoint != nil {
			return nil, "ambiguous_native_checkpoint", nil
		}
		checkpoint = msg.Clone()
	}
	if checkpoint != nil {
		input := compactionSummaryHistory(req.Phase, req.History)
		for j := range input {
			if input[j].Metadata.GetString("compact_mode", "") == ModeNative && !input[j].Metadata.GetBool("portable_checkpoint", false) {
				return nil, "native_source_not_portable", nil
			}
		}
		summary := buildDeterministicCompactSummary(input, "")
		if strings.TrimSpace(summary) == "" {
			return nil, "portable_checkpoint_empty", nil
		}
		checkpoint.Content = summary
		checkpoint.Metadata["portable_checkpoint"] = true
		checkpoint.Metadata["summary_source"] = ModeDeterministic
		checkpoint.Metadata[localSegmentStartKey] = 0
		checkpoint.Metadata[localSegmentEndKey] = len(req.History)
	} else {
		// Text-only providers must supply a new synopsis, not just return
		// the input. An ambiguous response is not a safe checkpoint.
		checkpoint = remoteTextCheckpoint(req, sent, response.ReplacementHistory)
		if checkpoint == nil {
			return nil, "remote_compact_missing_checkpoint", nil
		}
	}
	// Accept only the checkpoint, never dialogue echoed on either side of it.
	// MaybeCompact appends the protected pending suffix separately.
	var replacement []types.Message
	for _, msg := range req.History {
		if msg.Role == "system" {
			replacement = append(replacement, *msg.Clone())
		}
	}
	replacement = append(replacement, *checkpoint)
	// Remote providers return prose/history projections. Re-pin the latest
	// durable world-state from the source turn so goal/todo/facts are not left
	// only inside compacted text.
	replacement = mergeDurableWorldState(req.Phase, req.History, replacement, counter, remoteDurableTokenBudget(req, replacement, counter))
	if req.ReplacementTokenLimit > 0 && counter(replacement) > req.ReplacementTokenLimit {
		return nil, "replacement_budget_exceeded", nil
	}
	annotateLocalReplacementTail(replacement)
	// Anything the provider removed and did not re-pin is invisible to the next
	// request. Record its declarative residue at this boundary; the ledger only
	// ever reads it back once the transcript has crossed a compaction.
	var ledger *contextmgr.CompactionLedgerIntent
	if a.contextManager != nil {
		dropped := droppedCompactionInput(req.History, replacement)
		ledger = a.contextManager.PrepareCompactionLedger(req.OperationID, req.SessionID, req.TaskID, dropped, nil)
	}
	var usage *types.TokenUsage
	if response.Usage != nil {
		usage = response.Usage.Clone()
	}
	return &Result{
		LedgerIntent:       ledger,
		Mode:               ModeNative,
		Phase:              normalizedPhase(req.Phase),
		ResolvedProvider:   limit.ResolvedProvider,
		ResolvedModel:      limit.ResolvedModel,
		TriggerTokenLimit:  limit.TriggerTokenLimit,
		MaxContextTokens:   limit.MaxContextTokens,
		TokenBefore:        resolveObservedTokenCount(req, counter),
		TokenAfter:         counter(replacement),
		Usage:              usage,
		UsageSource:        strings.TrimSpace(response.UsageSource),
		CompactedMessages:  max(0, len(req.History)-len(replacement)+1),
		CheckpointIDs:      append([]string(nil), response.CheckpointIDs...),
		ReplacementHistory: replacement,
	}, "", nil
}

func nativeRequestHistory(req Request) []types.Message {
	if len(req.SummaryContext) == 0 {
		return cloneMessages(req.History)
	}
	history := compactionSummaryHistory(req.Phase, req.History)
	history = slices.DeleteFunc(history, func(row types.Message) bool {
		return types.InstructionScopeOf(row) == types.InstructionScopeTurn || row.Metadata.GetBool(types.MetadataKeyTransientPrompt, false)
	})
	end := 0
	for end < len(history) && (history[end].Role == "system" || history[end].Role == "developer") {
		end++
	}
	prefix := summaryRequestPrefix(history[:end], cloneMessages(req.SummaryContext))
	return append(prefix, history[end:]...)
}

func remoteTextCheckpoint(req Request, sent, replacement []types.Message) *types.Message {
	source := make(map[string]bool, len(sent))
	for _, msg := range sent {
		source[strings.TrimSpace(msg.Content)] = true
		if len(msg.ContentParts) > 0 {
			var parts []string
			for _, part := range msg.ContentParts {
				if text := strings.TrimSpace(part.Text); text != "" {
					parts = append(parts, text)
				}
			}
			source[strings.Join(parts, "\n")] = true
		}
	}
	var summary *types.Message
	for _, msg := range replacement {
		text := strings.TrimSpace(msg.Content)
		if text == "" || source[text] || (msg.Role != "assistant" && msg.Role != "user") || len(msg.ToolCalls) > 0 {
			continue
		}
		if summary != nil {
			return nil
		}
		summary = buildCompactionMessage(ensureSummaryHeading(text), "", 0, len(req.History), req.Phase)
		summary.Metadata["summary_source"] = "provider"
	}
	return summary
}

// droppedCompactionInput returns the input messages with no surviving identity
// in the replacement. System and tool rows are excluded downstream by the ledger;
// here the diff only answers "can the model still read this turn".
func droppedCompactionInput(input, replacement []types.Message) []types.Message {
	kept := make(map[string]struct{}, len(replacement))
	for _, message := range replacement {
		kept[types.MessageSubstanceKey(message)] = struct{}{}
	}
	dropped := make([]types.Message, 0, len(input))
	for _, message := range input {
		if _, alive := kept[types.MessageSubstanceKey(message)]; alive {
			continue
		}
		dropped = append(dropped, message)
	}
	return dropped
}

func remoteDurableTokenBudget(req Request, replacement []types.Message, counter TokenCounter) int {
	if counter == nil {
		return 4000
	}
	if req.ReplacementTokenLimit > 0 {
		remaining := req.ReplacementTokenLimit - counter(replacement)
		if remaining <= 0 {
			return 1
		}
		return remaining
	}
	// Keep remote durable rehydrate bounded even when the caller did not set an
	// explicit replacement ceiling.
	return 4000
}
