package compactruntime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/internal/artifact"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const (
	localSummaryCheckpointReason = "history_window_summary_segment"
	localSegmentStartKey         = "segment_start"
	localSegmentEndKey           = "segment_end"
	// localReplacementTailKey 记录替换历史中最后一条带 message_id 的消息。
	// 恢复时的 compact 后视图据此切出 checkpoint 之后新增的展示消息：热上下文
	// 会为保留最近消息而带回被摘要覆盖的旧消息，仅凭数组顺序无法区分。
	localReplacementTailKey       = "replacement_tail_message_id"
	localSummaryTextKey           = "summary_text"
	localSummaryMemoryRevisionKey = "memory_revision"
	localSummaryHeading           = types.CompactionSummaryHeading
	localRetainedRecentMaxTokens  = 20000
	localCompactMaxRequestBytes   = 1024 * 1024
	localCompactionPrompt         = `Write a brief progress note in the user's language based only on the discussion above. Return just the note. Do not use tools or continue the task.

Use short bullets for the points that apply:
- The user's latest goal, requirements, constraints, and preferences.
- Key decisions, changes made, and evidence for verified results.
- Failed attempts to avoid repeating, current blockers, and open questions.
- Remaining work and the next concrete step.

Keep relevant paths, commands, identifiers, and error text exact. Distinguish completed work from plans. Do not invent details.`
)

type SummaryAdapter struct {
	cacheScope     string
	llmRuntime     *llm.LLMRuntime
	contextManager *contextmgr.Manager
}

type checkpointLister interface {
	ListCheckpoints(ctx context.Context, sessionID string, limit, offset int) ([]artifact.Checkpoint, error)
}

func (a *SummaryAdapter) Compact(ctx context.Context, req Request, threshold threshold, counter TokenCounter) (*Result, string, error) {
	systemMessages, nonSystemMessages := splitMessages(req.History)
	if len(nonSystemMessages) == 0 {
		return nil, "no_non_system_history", nil
	}

	summaryMessage, checkpointIDs, usage, usageSource, err := a.buildSummaryMessage(ctx, req, threshold, systemMessages, nonSystemMessages, counter)
	if err != nil {
		return nil, "summary_generation_failed", err
	}
	if summaryMessage == nil {
		return nil, "summary_generation_empty", nil
	}

	source := summaryMessage.Metadata.GetString("summary_source", "")
	local := source == ModeDeterministic || source == "deterministic_fallback"
	if local && !req.Force {
		// Token-triggered recovery must shrink. Explicit and round-triggered
		// checkpoints may grow, but never beyond the send budget.
		if before := counter(req.History); before > 0 {
			target := before - 1
			if target <= 0 {
				return nil, "replacement_did_not_reduce_context", nil
			}
			if req.ReplacementTokenLimit <= 0 || target < req.ReplacementTokenLimit {
				req.ReplacementTokenLimit = target
			}
		}
	}
	var pinned []types.Message
	for i := len(nonSystemMessages) - 1; !req.PendingInput && i >= 0; i-- {
		if isRealCompactionUserMessage(nonSystemMessages[i]) {
			pinned = []types.Message{*compactUserMessageForPrompt(nonSystemMessages[i])}
			break
		}
	}
	minimum := func() []types.Message {
		if req.Phase == PhaseMidTurn {
			return buildMidTurnReplacementHistory(systemMessages, pinned, nil, nil, *summaryMessage)
		}
		return buildLocalReplacementHistory(systemMessages, pinned, nil, *summaryMessage)
	}
	if local && req.ReplacementTokenLimit > 0 && counter(minimum()) > req.ReplacementTokenLimit {
		summaryMessage.Content = contextmgr.BuildRuleSummary(nonSystemMessages, contextmgr.RuleSummaryOptions{
			Fallback: source == "deterministic_fallback",
			Fits: func(text string) bool {
				summaryMessage.Content = text
				return counter(minimum()) <= req.ReplacementTokenLimit
			},
		})
		if summaryMessage.Content == "" {
			return nil, "replacement_budget_exceeded", nil
		}
	}
	recentTokenLimit := localRecentTokenLimit(req, systemMessages, *summaryMessage, counter)
	retentionHistory := nonSystemMessages
	if local {
		retentionHistory = contextmgr.WithoutSupersededTodoState(nonSystemMessages)
	}
	var replacement []types.Message
	if req.PendingInput && req.KeepRecentMessages == 0 {
		// The protected tail already occupies the entire replay allowance.
		durable := selectCompactionDurableContext(retentionHistory, counter, recentTokenLimit)
		replacement = buildLocalReplacementHistory(systemMessages, nil, durable, *summaryMessage)
	} else if normalizedPhase(req.Phase) == PhaseMidTurn {
		retainedUsers := selectCompactionUserMessages(retentionHistory, counter, recentTokenLimit)
		durableTokenLimit := recentTokenLimit - counter(retainedUsers)
		retainedDurable := selectCompactionDurableContext(retentionHistory, counter, durableTokenLimit)
		replayTokenLimit := durableTokenLimit - counter(retainedDurable)
		retainedReplay := selectCompactionRecentToolReplay(
			retentionHistory,
			req.KeepRecentMessages,
			counter,
			replayTokenLimit,
		)
		replacement = buildMidTurnReplacementHistory(systemMessages, retainedUsers, retainedDurable, retainedReplay, *summaryMessage)
	} else {
		retainedDurable := selectCompactionDurableContext(retentionHistory, counter, recentTokenLimit-counter(pinned))
		recentHistoryTokenLimit := max(1, recentTokenLimit-counter(retainedDurable))
		retainedRecent := selectCompactionRecentMessages(retentionHistory, req.KeepRecentMessages, counter, recentHistoryTokenLimit)
		replacement = buildLocalReplacementHistory(systemMessages, stripDurableContextMessages(retainedRecent), retainedDurable, *summaryMessage)
	}

	if local && req.ReplacementTokenLimit > 0 && counter(replacement) > req.ReplacementTokenLimit {
		// Counters need not be additive. Never split a tool request/result batch.
		replacement = minimum()
		if counter(replacement) > req.ReplacementTokenLimit {
			return nil, "replacement_budget_exceeded", nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, "summary_generation_failed", err
	}
	// Reserve a reference for the projection, but keep the checkpoint and
	// extracted facts invisible until the session owner accepts it.
	var ledger *contextmgr.CompactionLedgerIntent
	if len(checkpointIDs) == 0 && summaryCheckpointStore(a.contextManager) != nil && req.SessionID != "" {
		revision := a.contextManager.ProjectMemoryRevision(ctx)
		scope := a.summaryScope(req, threshold)
		checkpointKey := fmt.Sprintf("%s\x00%s\x00%d", req.OperationID, scope, revision)
		checkpointHash := sha256.Sum256([]byte(checkpointKey))
		id := fmt.Sprintf("chk_%x", checkpointHash[:16])
		if strings.TrimSpace(req.OperationID) == "" {
			id = "chk_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		}
		checkpointIDs = []string{id}
		for i := range replacement {
			if replacement[i].Metadata.GetString(types.MetadataKeyContextStage, "") == "compaction" {
				replacement[i].Metadata["checkpoint_id"] = id
				break
			}
		}
		checkpoint := summaryCheckpoint(req.SessionID, req.TaskID, nonSystemMessages, summaryMessage.Content, source, id, scope, revision)
		ledger = a.contextManager.PrepareCompactionLedger(req.OperationID, req.SessionID, checkpoint.TaskID, nonSystemMessages, checkpoint)
	}
	// 在替换历史（而非构建前的摘要指针）上记录尾部锚点：替换会对摘要做深拷贝，
	// 之后这份 replacement 才是被持久化的新热上下文。
	annotateLocalReplacementTail(replacement)

	compactedMessages := len(req.History) - (len(replacement) - 1)
	if compactedMessages < 0 {
		compactedMessages = 0
	}

	return &Result{
		LedgerIntent:       ledger,
		Mode:               summaryMessage.Metadata.GetString("compact_mode", ModeSummary),
		Phase:              normalizedPhase(req.Phase),
		ResolvedProvider:   threshold.ResolvedProvider,
		ResolvedModel:      threshold.ResolvedModel,
		TriggerTokenLimit:  threshold.TriggerTokenLimit,
		MaxContextTokens:   threshold.MaxContextTokens,
		TokenBefore:        resolveObservedTokenCount(req, counter),
		TokenAfter:         counter(replacement),
		Usage:              usage,
		UsageSource:        usageSource,
		CompactedMessages:  compactedMessages,
		CheckpointIDs:      append([]string(nil), checkpointIDs...),
		ReplacementHistory: replacement,
	}, "", nil
}

func localRecentTokenLimit(req Request, systemMessages []types.Message, summaryMessage types.Message, counter TokenCounter) int {
	limit := localRetainedRecentMaxTokens
	if req.ReplacementTokenLimit <= 0 || counter == nil {
		return limit
	}
	fixed := append(cloneMessages(systemMessages), *summaryMessage.Clone())
	available := req.ReplacementTokenLimit - counter(fixed)
	if available <= 0 {
		return 1
	}
	if available < limit {
		return available
	}
	return limit
}

func (a *SummaryAdapter) buildSummaryMessage(ctx context.Context, req Request, threshold threshold, systemMessages, history []types.Message, counter TokenCounter) (*types.Message, []string, *types.TokenUsage, string, error) {
	if req.Mode == ModeDeterministic {
		return a.buildDeterministicSummaryMessage(ctx, req, history, "")
	}
	if message, checkpointID := a.findReusableSummaryCheckpoint(ctx, req.SessionID, req.Phase, history, a.summaryScope(req, threshold)); message != nil {
		if checkpointID == "" {
			return message, nil, nil, "", nil
		}
		return message, []string{checkpointID}, nil, "", nil
	}
	if a == nil || a.llmRuntime == nil {
		return a.buildDeterministicSummaryMessage(ctx, req, history, "llm runtime is not configured")
	}

	summaryHistory := compactionSummaryHistory(req.Phase, history)
	maxTokens, reasoningEffort := resolveCompactSummaryRequestSettings(a.llmRuntime, req.Provider, req.Model)
	maxTokens = fitLocalCompactSummaryMaxTokens(maxTokens, req, threshold.MaxContextTokens, systemMessages, summaryHistory, counter)
	request := buildLocalCompactionLLMRequest(req, systemMessages, summaryHistory, maxTokens, reasoningEffort)
	if reason := localCompactionRequestBudgetFailure(a.llmRuntime, request, threshold); reason != "" {
		request = buildFittedLocalCompactionLLMRequest(a.llmRuntime, req, threshold, systemMessages, summaryHistory, maxTokens, reasoningEffort, reason)
		if request == nil {
			return a.buildDeterministicSummaryMessage(ctx, req, history, reason)
		}
	}

	response, err := a.streamSummaryResponse(ctx, request)
	if err != nil && maxTokens > 0 && canRetryCompaction(ctx, err) && compactMaxTokensUnsupported(err) {
		// Some OpenAI-compatible models reject max_tokens/max_output_tokens
		// entirely. Retry the one internal summary call without that field
		// instead of turning a usable model into a deterministic-only fallback.
		request = compactRequestWithoutMaxTokens(request)
		response, err = a.streamSummaryResponse(ctx, request)
	}
	if err != nil {
		if !canRetryCompaction(ctx, err) {
			// A deterministic summary would replace history and retain opaque
			// references even though the provider requires a fresh session.
			return nil, nil, nil, "", err
		}
		return a.buildDeterministicSummaryMessage(ctx, req, history, err.Error())
	}

	summaryText := extractCompactSummaryText(response)
	if strings.TrimSpace(summaryText) == "" {
		return a.buildDeterministicSummaryMessage(ctx, req, history, "compact summary response is empty")
	}

	message := buildCompactionMessage(summaryText, "", 0, len(history), req.Phase)
	if message == nil {
		return nil, nil, nil, "", fmt.Errorf("failed to build compaction message")
	}
	message.Metadata["summary_source"] = "provider"
	var usage *types.TokenUsage
	if response != nil && response.Usage != nil {
		usage = response.Usage.Clone()
	}
	usageSource := ""
	if response != nil && response.Metadata != nil {
		usageSource = strings.TrimSpace(fmt.Sprintf("%v", response.Metadata["usage_source"]))
	}
	return message, nil, usage, usageSource, nil
}

func (a *SummaryAdapter) streamSummaryResponse(ctx context.Context, request *llm.LLMRequest) (*llm.LLMResponse, error) {
	if a == nil || a.llmRuntime == nil {
		return nil, fmt.Errorf("llm runtime is not configured")
	}
	if request == nil {
		return nil, fmt.Errorf("compact summary request is nil")
	}

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream, err := a.llmRuntime.Stream(streamCtx, request)
	if err != nil {
		return nil, err
	}

	var text strings.Builder
	var reasoning strings.Builder
	metadata := map[string]interface{}{}
	for chunk := range stream {
		mergeCompactStreamMetadata(metadata, chunk.Metadata)

		switch chunk.Type {
		case llm.EventTypeText:
			text.WriteString(chunk.Content)
		case llm.EventTypeReasoning:
			reasoning.WriteString(chunk.Content)
		case llm.EventTypeToolCall, llm.EventTypeToolStart, llm.EventTypeToolEnd:
			return nil, fmt.Errorf("compact summary stream returned unexpected tool event: %s", chunk.Type)
		case llm.EventTypeError:
			if trimmed := strings.TrimSpace(chunk.Error); trimmed != "" {
				return nil, fmt.Errorf("%s", trimmed)
			}
		}

		if chunk.Done {
			if err := validateCompactStreamDone(chunk.Metadata); err != nil {
				return nil, err
			}
			return compactStreamResponse(request, text.String(), reasoning.String(), metadata), nil
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return compactStreamResponse(request, text.String(), reasoning.String(), metadata), nil
}

func (a *SummaryAdapter) buildDeterministicSummaryMessage(ctx context.Context, req Request, history []types.Message, reason string) (*types.Message, []string, *types.TokenUsage, string, error) {
	summaryText := buildDeterministicCompactSummary(history, reason)
	message := buildCompactionMessage(summaryText, "", 0, len(history), req.Phase)
	if message == nil {
		return nil, nil, nil, "", nil
	}
	source := "deterministic_fallback"
	if req.Mode == ModeDeterministic {
		source = ModeDeterministic
		message.Metadata["compact_mode"] = ModeDeterministic
	}
	message.Metadata["summary_source"] = source
	if strings.TrimSpace(reason) != "" {
		message.Metadata["summary_fallback_reason"] = summarizeCompactLine(reason, 240)
	}
	return message, nil, nil, source, nil
}

// TextHandoff projects dialogue text without protocol metadata or tool rows.
// It never writes checkpoints, refreshes memory or calls the provider.
func TextHandoff(history []types.Message) string {
	return contextmgr.BuildRuleSummary(history, contextmgr.RuleSummaryOptions{Handoff: true})
}

func buildDeterministicCompactSummary(history []types.Message, reason string) string {
	return contextmgr.BuildRuleSummary(history, contextmgr.RuleSummaryOptions{Fallback: strings.TrimSpace(reason) != ""})
}

func extractCompactSummaryText(response *llm.LLMResponse) string {
	if response == nil {
		return ""
	}

	summaryText := strings.TrimSpace(response.Content)
	if summaryText == "" {
		summaryText = strings.TrimSpace(response.Reasoning)
	}
	if summaryText == "" && len(response.Metadata) > 0 {
		if reasoning, ok := response.Metadata["reasoning_content"].(string); ok {
			summaryText = strings.TrimSpace(reasoning)
		}
	}
	return ensureSummaryHeading(summaryText)
}

func buildLocalCompactionLLMRequest(req Request, systemMessages, history []types.Message, maxTokens int, reasoningEffort string) *llm.LLMRequest {
	tools := cloneToolDefinitions(req.Tools)
	metadata := map[string]interface{}{
		llm.MetadataKeyInternalOperation: "compact",
		// Compact already falls back to a deterministic summary. Unbounded
		// provider/runtime retries can hang mid-turn (and unit tests) when the
		// stream fails or returns a non-SSE body.
		llm.MetadataKeyDisableRetries: true,
		"compact_mode":                ModeSummary,
		"compact_phase":               normalizedPhase(req.Phase),
		// Keep the summary request on the same Codex/OpenAI cache route as chat
		// turns. session_id alone is usually enough for adapters, but set
		// prompt_cache_key explicitly so other protocols/debug surfaces see it.
		"session_id":       strings.TrimSpace(req.SessionID),
		"prompt_cache_key": req.cacheKey(),
	}
	if maxTokens <= 0 {
		// No explicit capability budget: leave max_tokens absent and let the
		// provider use its own default. buildProviderAdapterRequest respects
		// this flag instead of synthesizing the chat 8k slot budget.
		metadata[llm.MetadataKeyOmitMaxTokens] = true
	}
	if len(tools) > 0 {
		// Preserve the chat tools prefix for provider prompt-cache hits, but
		// force tool_choice=none so the compact summary never executes tools.
		metadata[llm.MetadataKeyDisableTools] = false
		metadata[llm.MetadataKeyDisableMetaTools] = false
		metadata["tool_choice"] = "none"
		metadata["compact_tools_retained"] = true
		metadata["compact_tool_count"] = len(tools)
	} else {
		metadata[llm.MetadataKeyDisableTools] = true
		metadata[llm.MetadataKeyDisableMetaTools] = true
	}
	return &llm.LLMRequest{
		Session:         req.modelSession(ModeSummary),
		Provider:        strings.TrimSpace(req.Provider),
		Model:           strings.TrimSpace(req.Model),
		Messages:        buildLocalCompactionRequest(systemMessages, history),
		Tools:           tools,
		MaxTokens:       maxTokens,
		Temperature:     0,
		ReasoningEffort: strings.TrimSpace(reasoningEffort),
		Metadata:        metadata,
	}
}

func compactMaxTokensUnsupported(err error) bool {
	return llm.IsUnsupportedRequestParameter(err, "max_tokens") ||
		llm.IsUnsupportedRequestParameter(err, "max_output_tokens")
}

func compactRequestWithoutMaxTokens(request *llm.LLMRequest) *llm.LLMRequest {
	if request == nil {
		return nil
	}
	cloned := *request
	cloned.MaxTokens = 0
	cloned.Metadata = make(map[string]interface{}, len(request.Metadata)+1)
	for key, value := range request.Metadata {
		cloned.Metadata[key] = value
	}
	cloned.Metadata[llm.MetadataKeyOmitMaxTokens] = true
	return &cloned
}

// buildFittedLocalCompactionLLMRequest maps the omitted prefix locally and lets
// the provider reduce that checkpoint together with the largest safe recent
// suffix. It keeps oversized raw history off the wire while preserving one
// provider compaction pass whenever a reduced request can fit.
//
// To keep the provider prompt-cache prefix stable across turns, the fitted
// request keeps the original leading user request verbatim in front of the
// locally-mapped summary whenever the budget allows; only when the anchor
// cannot fit does the request fall back to the summary-first layout.
func buildFittedLocalCompactionLLMRequest(runtime *llm.LLMRuntime, req Request, threshold threshold, systemMessages, history []types.Message, maxTokens int, reasoningEffort, preflightReason string) *llm.LLMRequest {
	starts := safeLocalCompactionStarts(history)
	if len(starts) == 0 {
		return nil
	}

	buildCandidate := func(start int, systems []types.Message, withAnchor bool) *llm.LLMRequest {
		reduced := make([]types.Message, 0, len(history)-start+2)
		if start > 0 {
			if withAnchor {
				if anchor := leadingCompactionAnchorUserMessage(history, start); anchor != nil {
					reduced = append(reduced, *anchor)
				}
			}
			prefix := types.NewUserMessage(buildDeterministicCompactSummary(history[:start], preflightReason))
			prefix.Metadata["context_stage"] = "compaction"
			prefix.Metadata["summary_source"] = "deterministic_prefix_map"
			prefix.Metadata["omitted_message_count"] = start
			reduced = append(reduced, *prefix)
		}
		reduced = append(reduced, cloneMessages(history[start:])...)
		candidate := buildLocalCompactionLLMRequest(req, systems, reduced, maxTokens, reasoningEffort)
		candidate.Metadata["compact_input_reduced"] = true
		candidate.Metadata["compact_omitted_messages"] = start
		candidate.Metadata["compact_retained_messages"] = len(history) - start
		candidate.Metadata["compact_preflight_reason"] = summarizeCompactLine(preflightReason, 240)
		if start > 0 && withAnchor {
			candidate.Metadata["compact_anchor_retained"] = true
		}
		if len(systems) == 0 && len(systemMessages) > 0 {
			candidate.Metadata["compact_system_messages_omitted"] = len(systemMessages)
		}
		return candidate
	}

	findFit := func(systems []types.Message, withAnchor bool) *llm.LLMRequest {
		// The minimal candidate (anchor + deterministic digest, no raw history)
		// must fit even before tool-result trimming; otherwise this layout is
		// unusable.
		if fitCompactionRequestWithToolResultReduction(runtime, buildCandidate(starts[len(starts)-1], systems, withAnchor), threshold) == nil {
			return nil
		}
		low, high := 0, len(starts)-1
		for low < high {
			mid := low + (high-low)/2
			if candidate := fitCompactionRequestWithToolResultReduction(runtime, buildCandidate(starts[mid], systems, withAnchor), threshold); candidate != nil {
				high = mid
			} else {
				low = mid + 1
			}
		}
		return fitCompactionRequestWithToolResultReduction(runtime, buildCandidate(starts[low], systems, withAnchor), threshold)
	}

	// Prefer the anchor-keeping layout (stable prefix), then degrade in order:
	// with system -> without system -> summary-only (legacy) layouts.
	if fitted := findFit(systemMessages, true); fitted != nil {
		return fitted
	}
	if fitted := findFit(nil, true); fitted != nil {
		return fitted
	}
	if fitted := findFit(systemMessages, false); fitted != nil {
		return fitted
	}
	return findFit(nil, false)
}

// leadingCompactionAnchorUserMessage returns a clone of the first plain user
// message inside the truncated prefix history[:start]. It is kept verbatim at
// the head of a fitted compact request so the provider prefix cache still sees
// the same "system + original user request" leading block that ordinary turns
// carry, instead of diverging at the very first (summary) message. Injected
// stage messages (previous compaction summaries / durable context) are skipped.
func leadingCompactionAnchorUserMessage(history []types.Message, start int) *types.Message {
	limit := start
	if limit > len(history) {
		limit = len(history)
	}
	for index := 0; index < limit; index++ {
		message := &history[index]
		if !isRealCompactionUserMessage(*message) {
			continue
		}
		return compactUserMessageForPrompt(*message)
	}
	return nil
}

func safeLocalCompactionStarts(history []types.Message) []int {
	starts := make([]int, 0, len(history)+1)
	for index, message := range history {
		if index == 0 || !strings.EqualFold(strings.TrimSpace(message.Role), "tool") {
			starts = append(starts, index)
		}
	}
	if len(starts) == 0 || starts[len(starts)-1] != len(history) {
		starts = append(starts, len(history))
	}
	return starts
}

func localCompactionRequestBudgetFailure(runtime *llm.LLMRuntime, request *llm.LLMRequest, threshold threshold) string {
	if runtime == nil || request == nil {
		return ""
	}
	encoded, err := json.Marshal(request.Messages)
	if err != nil {
		return fmt.Sprintf("compact request could not be measured safely: %v", err)
	}
	requestBytes := len(encoded)
	toolSchemaTokens := 0
	if len(request.Tools) > 0 {
		if toolsEncoded, toolsErr := json.Marshal(request.Tools); toolsErr == nil {
			requestBytes += len(toolsEncoded)
			toolSchemaTokens = runtime.CountTokens(string(toolsEncoded))
		}
	}
	if requestBytes > localCompactMaxRequestBytes {
		return fmt.Sprintf("compact request skipped because serialized input is %d bytes (limit %d)", requestBytes, localCompactMaxRequestBytes)
	}

	inputTokens := runtime.CountMessagesTokens(request.Messages)
	if serializedTokens := runtime.CountTokens(string(encoded)); serializedTokens > inputTokens {
		inputTokens = serializedTokens
	}
	inputTokens += toolSchemaTokens
	inputBudget := localCompactionInputBudget(runtime, request, threshold)
	if inputBudget > 0 && inputTokens > inputBudget {
		return fmt.Sprintf("compact request skipped because estimated input is %d tokens (budget %d)", inputTokens, inputBudget)
	}
	return ""
}

// localCompactionToolResultReductionTiers are the head/tail byte budgets tried,
// in order, when a fitted compaction request still exceeds the compaction
// model's input budget: trimming oversized tool results first lets the request
// keep covering more raw history instead of folding whole messages into the
// deterministic prefix digest (2026-09-28 recommendations §4.1: 先裁工具输出再摘要).
var localCompactionToolResultReductionTiers = []int{4096, 1024, 256}

// fitCompactionRequestWithToolResultReduction returns the request unchanged when
// it already fits the compaction input budget; otherwise it returns a clone
// whose oversized tool results are trimmed to the first tier that fits, or nil
// when even the smallest tier does not fit.
func fitCompactionRequestWithToolResultReduction(runtime *llm.LLMRuntime, request *llm.LLMRequest, threshold threshold) *llm.LLMRequest {
	if request == nil {
		return nil
	}
	if localCompactionRequestBudgetFailure(runtime, request, threshold) == "" {
		return request
	}
	current := request
	totalReduced := 0
	for _, tier := range localCompactionToolResultReductionTiers {
		next, count := reduceCompactionRequestToolResults(current, tier)
		if count == 0 {
			return nil
		}
		totalReduced += count
		current = next
		if localCompactionRequestBudgetFailure(runtime, current, threshold) == "" {
			metadata := make(map[string]interface{}, len(current.Metadata)+2)
			for key, value := range current.Metadata {
				metadata[key] = value
			}
			metadata["compact_tool_results_reduced"] = totalReduced
			metadata["compact_tool_result_reduction_bytes"] = tier
			current.Metadata = metadata
			return current
		}
	}
	return nil
}

// reduceCompactionRequestToolResults clones the request and trims every tool
// result larger than tier bytes to head+tail. Tool-call pairing is preserved:
// only the content of the tool message changes.
func reduceCompactionRequestToolResults(request *llm.LLMRequest, tier int) (*llm.LLMRequest, int) {
	if request == nil || tier <= 0 || len(request.Messages) == 0 {
		return request, 0
	}
	reduced := *request
	reduced.Messages = cloneMessages(request.Messages)
	count := 0
	for index := range reduced.Messages {
		message := &reduced.Messages[index]
		if !strings.EqualFold(strings.TrimSpace(message.Role), "tool") {
			continue
		}
		trimmed, changed := historyguard.ReduceToolResultContentForPrompt(message.Content, tier)
		if !changed {
			continue
		}
		message.Content = trimmed
		count++
	}
	if count == 0 {
		return request, 0
	}
	return &reduced, count
}

func localCompactionInputBudget(runtime *llm.LLMRuntime, request *llm.LLMRequest, threshold threshold) int {
	maxContextTokens := threshold.MaxContextTokens
	if maxContextTokens <= 0 && runtime != nil && request != nil {
		_, _, capability, ok := llm.ResolveRuntimeModelCapability(runtime, request.Provider, request.Model)
		if ok {
			maxContextTokens = capability.MaxContextTokens
		}
	}
	if maxContextTokens <= 0 || request == nil {
		return 0
	}
	inputBudget := maxContextTokens - request.MaxTokens
	if inputBudget <= 0 {
		return 1
	}
	return inputBudget
}

func compactStreamResponse(request *llm.LLMRequest, content, reasoning string, metadata map[string]interface{}) *llm.LLMResponse {
	response := &llm.LLMResponse{
		Content:   content,
		Reasoning: reasoning,
	}
	if request != nil {
		response.Model = strings.TrimSpace(request.Model)
	}
	if len(metadata) > 0 {
		response.Metadata = metadata
	}
	return response
}

func mergeCompactStreamMetadata(target, source map[string]interface{}) {
	if target == nil || len(source) == 0 {
		return
	}
	for key, value := range source {
		target[key] = value
	}
}

func validateCompactStreamDone(metadata map[string]interface{}) error {
	finishReason := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", metadata["finish_reason"])))
	if llm.IsMaxOutputTokensStop(finishReason) {
		return fmt.Errorf("compact summary stream truncated by output limit: finish_reason=%s", finishReason)
	}
	switch finishReason {
	case "", "stop", "end_turn":
		return nil
	case "tool_calls", "tool_call", "function_call":
		return fmt.Errorf("compact summary stream finished with unexpected tool request: %s", finishReason)
	default:
		return nil
	}
}

func buildLocalCompactionRequest(systemMessages, history []types.Message) []types.Message {
	request := make([]types.Message, 0, len(systemMessages)+len(history)+1)
	request = append(request, cloneMessages(systemMessages)...)
	request = append(request, cloneMessages(history)...)
	request = append(request, *types.NewUserMessage(localCompactionPrompt))
	return request
}

func compactionSummaryHistory(phase string, history []types.Message) []types.Message {
	// 瞬态注入（knowledge / recall / workspace 等逐轮重生成的 stage）不得进入
	// 摘要输入：旧正文被写进摘要后会跨压缩长期驻留，成为 stale 注入向量。
	filtered := make([]types.Message, 0, len(history))
	for _, message := range history {
		if isTransientCompactStage(message.Metadata.GetString("context_stage", "")) {
			continue
		}
		filtered = append(filtered, *message.Clone())
	}
	if normalizedPhase(phase) != PhaseMidTurn {
		return filtered
	}
	midTurn := make([]types.Message, 0, len(filtered))
	for _, message := range filtered {
		stage := strings.TrimSpace(message.Metadata.GetString("context_stage", ""))
		if strings.EqualFold(strings.TrimSpace(message.Role), "user") && stage != "" && !strings.EqualFold(stage, "compaction") {
			continue
		}
		midTurn = append(midTurn, message)
	}
	return midTurn
}

type localRetentionUnit []types.Message

// buildLocalRetentionUnits removes stale compact projections and treats one
// assistant tool request plus all of its results as an indivisible unit.
func buildLocalRetentionUnits(messages []types.Message) []localRetentionUnit {
	units := make([]localRetentionUnit, 0, len(messages))
	for index := 0; index < len(messages); {
		message := messages[index]
		if isCompactionMessage(message) {
			index++
			continue
		}
		if isTransientCompactStage(message.Metadata.GetString("context_stage", "")) {
			// 瞬态注入不得作为 retention 单元跨压缩保留（见 isDurableCompactStage）。
			index++
			continue
		}
		role := strings.ToLower(strings.TrimSpace(message.Role))
		if role == "tool" {
			index++
			continue
		}
		if role != "assistant" || len(message.ToolCalls) == 0 {
			// A pinned user turn carries no tool pairing, so inline image
			// bytes can be degraded here without breaking replay structure.
			if role == "user" {
				if !isRealCompactionUserMessage(message) {
					index++
					continue
				}
				message = *compactUserMessageForPrompt(message)
			}
			units = append(units, localRetentionUnit{message})
			index++
			continue
		}

		expected := make(map[string]bool, len(message.ToolCalls))
		valid := true
		for _, call := range message.ToolCalls {
			id := strings.TrimSpace(call.ID)
			if id == "" || expected[id] {
				valid = false
				continue
			}
			expected[id] = true
		}
		seen := make(map[string]bool, len(expected))
		end := index + 1
		for end < len(messages) && strings.EqualFold(strings.TrimSpace(messages[end].Role), "tool") {
			result := messages[end]
			id := strings.TrimSpace(result.ToolCallID)
			if isCompactionMessage(result) || id == "" || !expected[id] || seen[id] {
				valid = false
			} else {
				seen[id] = true
			}
			end++
		}
		if valid && len(seen) == len(expected) {
			units = append(units, localRetentionUnit(cloneMessages(messages[index:end])))
		}
		index = end
	}
	return units
}

func isCompactionMessage(message types.Message) bool {
	return types.IsCompactionMessage(message)
}

// isTransientCompactStage 报告 stage 是否是“逐轮重生成”的瞬态注入：既不是
// durable 世界状态，也不是压缩投影本身。这类消息不得进入摘要输入、也不得作为
// retention 单元跨压缩保留（knowledge / recall / workspace 等）。
func isTransientCompactStage(stage string) bool {
	normalized := strings.ToLower(strings.TrimSpace(stage))
	if normalized == "" || normalized == "compaction" {
		return false
	}
	return !isDurableCompactStage(normalized)
}

func selectCompactionRecentMessages(messages []types.Message, keepRecent int, counter TokenCounter, maxTokens int) []types.Message {
	units := buildLocalRetentionUnits(messages)
	if len(units) == 0 {
		return nil
	}

	start := len(units)
	for index := len(units) - 1; index >= 0; index-- {
		candidate := flattenLocalRetentionUnits(units[index:])
		if keepRecent > 0 && len(candidate) > keepRecent && start < len(units) {
			break
		}
		if counter != nil && maxTokens > 0 && counter(candidate) > maxTokens {
			break
		}
		start = index
	}

	activeUserUnit := -1
	for index := len(units) - 1; index >= 0; index-- {
		if len(units[index]) == 1 && strings.EqualFold(strings.TrimSpace(units[index][0].Role), "user") {
			activeUserUnit = index
			break
		}
	}
	if activeUserUnit < 0 || activeUserUnit >= start {
		return flattenLocalRetentionUnits(units[start:])
	}

	// The active request is pinned even when it alone exceeds the recent token
	// budget. Drop whole older suffix units until the combined replay fits.
	// Inline image bytes are degraded to a text reference: keeping them would
	// pin an unshrinkable payload across every compaction (2026-10-19
	// incident). The request text and image paths survive.
	pinned := []types.Message{*compactUserMessageForPrompt(units[activeUserUnit][0])}
	for start < len(units) {
		candidate := append(cloneMessages(pinned), flattenLocalRetentionUnits(units[start:])...)
		if localRetentionFits(candidate, keepRecent, counter, maxTokens) {
			return candidate
		}
		start++
	}
	return pinned
}

func localRetentionFits(messages []types.Message, keepRecent int, counter TokenCounter, maxTokens int) bool {
	if keepRecent > 0 && len(messages) > keepRecent {
		return false
	}
	return counter == nil || maxTokens <= 0 || counter(messages) <= maxTokens
}

func flattenLocalRetentionUnits(units []localRetentionUnit) []types.Message {
	count := 0
	for _, unit := range units {
		count += len(unit)
	}
	flattened := make([]types.Message, 0, count)
	for _, unit := range units {
		flattened = append(flattened, cloneMessages(unit)...)
	}
	return flattened
}

func buildLocalReplacementHistory(systemMessages, retainedRecent, retainedDurable []types.Message, summaryMessage types.Message) []types.Message {
	replacement := make([]types.Message, 0, len(systemMessages)+len(retainedRecent)+len(retainedDurable)+1)
	replacement = append(replacement, cloneMessages(systemMessages)...)
	replacement = append(replacement, *summaryMessage.Clone())
	// Place durable world-state after the summary and before retained raw
	// history so the next turn can treat it as an authoritative prefix rather
	// than reconstructing it from compacted prose alone.
	replacement = append(replacement, cloneMessages(retainedDurable)...)
	replacement = append(replacement, cloneMessages(retainedRecent)...)
	return replacement
}

// Like pre-turn compaction, start the dialogue with the checkpoint. The
// request-only session context is injected before it at send time. Retain
// the actual task and complete tool pairs after it, in replay order.
func buildMidTurnReplacementHistory(systemMessages, retainedUsers, retainedDurable, retainedReplay []types.Message, summaryMessage types.Message) []types.Message {
	replacement := make([]types.Message, 0, len(systemMessages)+len(retainedUsers)+len(retainedDurable)+len(retainedReplay)+1)
	replacement = append(replacement, cloneMessages(systemMessages)...)
	replacement = append(replacement, *summaryMessage.Clone())
	replacement = append(replacement, cloneMessages(retainedUsers)...)
	replacement = append(replacement, cloneMessages(retainedDurable)...)
	replacement = append(replacement, cloneMessages(retainedReplay)...)
	return replacement
}

func selectCompactionUserMessages(messages []types.Message, counter TokenCounter, maxTokens int) []types.Message {
	selected := make([]types.Message, 0, 4)
	for index := len(messages) - 1; index >= 0; index-- {
		message := messages[index]
		if !isRealCompactionUserMessage(message) {
			continue
		}
		candidate := append([]types.Message{*compactUserMessageForPrompt(message)}, selected...)
		if counter != nil && maxTokens > 0 && counter(candidate) > maxTokens {
			if len(selected) == 0 {
				return []types.Message{*compactUserMessageForPrompt(message)}
			}
			break
		}
		selected = candidate
	}
	return selected
}

// compactUserMessageForPrompt degrades inline image attachments to a textual
// reference before a user message is pinned across compaction.
//
// A real user request must survive compaction, but its base64 image payload
// must not: one 1200×900 screenshot inflated the prompt by ~139k text tokens
// and made every replacement exceed the budget, so the recovery loop could
// never converge (2026-10-19 incident). Dropping the bytes keeps the request
// text and the file path, and the model can call view again if it still needs
// the image. Messages without images are cloned unchanged.
func compactUserMessageForPrompt(message types.Message) *types.Message {
	cloned := message.Clone()
	if strings.Contains(cloned.Content, "<system-reminder") {
		cloned.Content = contextmgr.SummaryDialogueText(message)
	}
	if len(cloned.ContentParts) == 0 {
		return cloned
	}
	parts := make([]types.ContentPart, 0, len(cloned.ContentParts))
	replaced := 0
	for _, part := range cloned.ContentParts {
		if part.Type != types.ContentPartImage {
			if part.Type == types.ContentPartText && strings.Contains(part.Text, "<system-reminder") {
				part.Text = contextmgr.SummaryDialogueText(types.Message{Content: part.Text})
			}
			parts = append(parts, part)
			continue
		}
		reference := strings.TrimSpace(part.Path)
		if reference == "" {
			reference = "inline image"
		}
		parts = append(parts, types.ContentPart{
			Type: types.ContentPartText,
			Text: fmt.Sprintf("[image attachment omitted during compaction: %s; call view on the path if the pixels are still needed]", reference),
		})
		replaced++
	}
	cloned.ContentParts = parts
	if replaced == 0 {
		return cloned
	}
	if cloned.Metadata == nil {
		cloned.Metadata = types.NewMetadata()
	}
	cloned.Metadata["compaction_image_parts_omitted"] = replaced
	// The image sideband would re-inflate the same message on the next
	// protocol build, so remove it together with the content parts.
	delete(cloned.Metadata, llm.MetadataKeyInputImages)
	return cloned
}

func isRealCompactionUserMessage(message types.Message) bool {
	if !strings.EqualFold(strings.TrimSpace(message.Role), "user") {
		return false
	}
	if strings.TrimSpace(message.Metadata.GetString("context_stage", "")) != "" || isCompactionMessage(message) {
		return false
	}
	return contextmgr.SummaryDialogueText(message) != "" ||
		(strings.TrimSpace(message.Content) == "" && len(message.ImageContentParts()) > 0 &&
			!message.Metadata.GetBool(types.MetadataKeyTransientPrompt, false) &&
			!message.Metadata.GetBool("system_reminder", false) &&
			!message.Metadata.GetBool("ephemeral_instruction", false))
}

// selectCompactionDurableContext keeps the newest authoritative projection for
// each durable stage. Selection is priority-aware under pressure, while output
// order follows the source history so turn semantics remain deterministic.
func selectCompactionDurableContext(messages []types.Message, counter TokenCounter, maxTokens int) []types.Message {
	if maxTokens <= 0 || len(messages) == 0 {
		return nil
	}
	latest := make(map[string]int)
	for index := len(messages) - 1; index >= 0; index-- {
		stage := strings.ToLower(strings.TrimSpace(messages[index].Metadata.GetString("context_stage", "")))
		if !isDurableCompactStage(stage) {
			continue
		}
		if _, exists := latest[stage]; !exists {
			latest[stage] = index
		}
	}
	priorities := []string{"active_goal", "todo_state", "fact_ledger", "team", "observation"}
	selectedIndexes := make(map[int]bool, len(latest))
	selected := make([]types.Message, 0, len(latest))
	for _, stage := range priorities {
		index, exists := latest[stage]
		if !exists {
			continue
		}
		candidate := append(cloneMessages(selected), *messages[index].Clone())
		if counter != nil && counter(candidate) > maxTokens {
			continue
		}
		selected = candidate
		selectedIndexes[index] = true
	}
	if len(selectedIndexes) == 0 {
		return nil
	}
	ordered := make([]types.Message, 0, len(selectedIndexes))
	for index := range messages {
		if selectedIndexes[index] {
			ordered = append(ordered, *compactDurableMessageForPrompt(messages[index]))
		}
	}
	return ordered
}

// compactDurableMessageForPrompt strips inline image bytes from a durable
// world-state projection while keeping its text. Durable stages are normally
// text, but a fact ledger can quote a tool result that mentions an image;
// nothing in that projection needs the base64 payload.
func compactDurableMessageForPrompt(message types.Message) *types.Message {
	cloned := message.Clone()
	if len(cloned.ContentParts) == 0 {
		return cloned
	}
	parts := make([]types.ContentPart, 0, len(cloned.ContentParts))
	replaced := 0
	for _, part := range cloned.ContentParts {
		if part.Type != types.ContentPartImage {
			parts = append(parts, part)
			continue
		}
		reference := strings.TrimSpace(part.Path)
		if reference == "" {
			reference = "inline image"
		}
		parts = append(parts, types.ContentPart{
			Type: types.ContentPartText,
			Text: fmt.Sprintf("[image attachment omitted during compaction: %s]", reference),
		})
		replaced++
	}
	if replaced == 0 {
		return cloned
	}
	cloned.ContentParts = parts
	if cloned.Metadata == nil {
		cloned.Metadata = types.NewMetadata()
	}
	cloned.Metadata["compaction_image_parts_omitted"] = replaced
	delete(cloned.Metadata, llm.MetadataKeyInputImages)
	return cloned
}

func stripDurableContextMessages(messages []types.Message) []types.Message {
	if len(messages) == 0 {
		return nil
	}
	filtered := make([]types.Message, 0, len(messages))
	for _, message := range messages {
		stage := strings.ToLower(strings.TrimSpace(message.Metadata.GetString("context_stage", "")))
		if isDurableCompactStage(stage) {
			continue
		}
		filtered = append(filtered, *message.Clone())
	}
	return filtered
}

func mergeDurableWorldState(phase string, source, replacement []types.Message, counter TokenCounter, maxTokens int) []types.Message {
	durable := selectCompactionDurableContext(source, counter, maxTokens)
	if len(durable) == 0 {
		return cloneMessages(replacement)
	}
	result := stripDurableContextMessages(replacement)
	insertAt := durableWorldStateInsertIndex(phase, result)
	merged := make([]types.Message, 0, len(result)+len(durable))
	merged = append(merged, cloneMessages(result[:insertAt])...)
	merged = append(merged, cloneMessages(durable)...)
	merged = append(merged, cloneMessages(result[insertAt:])...)
	return merged
}

func durableWorldStateInsertIndex(phase string, messages []types.Message) int {
	if len(messages) == 0 {
		return 0
	}
	if normalizedPhase(phase) == PhaseMidTurn {
		lastUser := -1
		for index, message := range messages {
			if isRealCompactionUserMessage(message) {
				lastUser = index
			}
		}
		if lastUser >= 0 {
			return lastUser + 1
		}
		// Keep provider checkpoint last when no real user remains.
		for index := len(messages) - 1; index >= 0; index-- {
			if isCompactionMessage(messages[index]) {
				return index
			}
		}
		return len(messages)
	}
	// Pre-turn: place durable world-state after the summary and before retained
	// raw history, matching the local replacement shape.
	for index, message := range messages {
		if isCompactionMessage(message) {
			return index + 1
		}
	}
	if strings.EqualFold(strings.TrimSpace(messages[0].Role), "system") {
		return 1
	}
	return 0
}

func selectCompactionRecentToolReplay(messages []types.Message, keepRecent int, counter TokenCounter, maxTokens int) []types.Message {
	if maxTokens <= 0 {
		return nil
	}
	units := buildLocalRetentionUnits(messages)
	selected := make([]localRetentionUnit, 0, 2)
	for index := len(units) - 1; index >= 0; index-- {
		unit := units[index]
		if len(unit) < 2 || !strings.EqualFold(strings.TrimSpace(unit[0].Role), "assistant") || len(unit[0].ToolCalls) == 0 {
			continue
		}
		candidateUnits := append([]localRetentionUnit{unit}, selected...)
		candidate := flattenLocalRetentionUnits(candidateUnits)
		if keepRecent > 0 && len(candidate) > keepRecent {
			break
		}
		if counter != nil && counter(candidate) > maxTokens {
			break
		}
		selected = candidateUnits
	}
	return flattenLocalRetentionUnits(selected)
}

func ensureSummaryHeading(summary string) string {
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return ""
	}
	if types.IsLegacyCompactionSummaryText(summary) {
		return summary
	}
	return localSummaryHeading + "\n" + summary
}

func isDurableCompactStage(stage string) bool {
	return contextmgr.IsDurablePromptStage(stage)
}

func summarizeCompactLine(text string, limit int) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))), " ")
	if text == "" || limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	if limit <= 3 {
		return string(runes[:limit])
	}
	return string(runes[:limit-3]) + "..."
}

func resolveCompactSummaryRequestSettings(runtime *llm.LLMRuntime, providerName, model string) (int, string) {
	maxTokens := 0
	reasoningEffort := ""
	if runtime == nil {
		return maxTokens, reasoningEffort
	}

	_, _, capability, ok := llm.ResolveRuntimeModelCapability(runtime, providerName, model)
	if !ok {
		return maxTokens, reasoningEffort
	}

	resolvedMaxTokens, resolvedReasoningEffort := llm.CompactSummarySettings(capability)
	maxTokens = resolvedMaxTokens
	if strings.TrimSpace(resolvedReasoningEffort) != "" {
		reasoningEffort = strings.TrimSpace(resolvedReasoningEffort)
	}

	return maxTokens, reasoningEffort
}

func fitLocalCompactSummaryMaxTokens(
	configured int,
	req Request,
	maxContextTokens int,
	systemMessages []types.Message,
	history []types.Message,
	counter TokenCounter,
) int {
	if configured <= 0 {
		// No explicit model budget. Do not invent one; the request builder
		// marks the request to omit max_tokens and lets the provider decide.
		return 0
	}
	// The compact request itself needs room for its input (system + history +
	// the compaction prompt). Never let the summary output budget consume more
	// than half of a known context window; small-context models otherwise send
	// a max_tokens value larger than the entire window and always fall back.
	if maxContextTokens > 0 {
		ceiling := maxContextTokens / 2
		if ceiling < 1 {
			ceiling = 1
		}
		if configured > ceiling {
			configured = ceiling
		}
	}
	if req.ReplacementTokenLimit <= 0 || counter == nil {
		return configured
	}

	reserved := cloneMessages(systemMessages)
	for index := len(history) - 1; index >= 0; index-- {
		if isRealCompactionUserMessage(history[index]) {
			reserved = append(reserved, *compactUserMessageForPrompt(history[index]))
			break
		}
	}
	remaining := req.ReplacementTokenLimit - counter(reserved)
	if remaining <= 0 {
		return 1
	}
	target := remaining / 2
	if target < 64 {
		target = 64
		if remaining < target {
			target = remaining
		}
	}
	if target < configured {
		return target
	}
	return configured
}

func buildCompactionMessage(summaryText, checkpointID string, segmentStart, segmentEnd int, phase string) *types.Message {
	summaryText = strings.TrimSpace(summaryText)
	if summaryText == "" {
		return nil
	}
	message := types.NewUserMessage(summaryText)
	message.Metadata["context_stage"] = "compaction"
	message.Metadata["compact_mode"] = ModeSummary
	message.Metadata["summary_version"] = contextmgr.SummaryVersion
	message.Metadata["compact_phase"] = normalizedPhase(phase)
	message.Metadata[localSegmentStartKey] = segmentStart
	message.Metadata[localSegmentEndKey] = segmentEnd
	if strings.TrimSpace(checkpointID) != "" {
		message.Metadata["checkpoint_id"] = strings.TrimSpace(checkpointID)
	}
	return message
}

// annotateLocalReplacementTail 在替换历史的摘要消息上记录尾部锚点：compact 覆盖
// 段的最后一条消息 id（包括摘要后保留的用户消息、状态及工具回放）。
// 恢复路径在 checkpoint 之后找到该 id 时，其后继消息即 compact
// 后视图；找不到（锚点被热投影裁剪）时消费者退回 segment_end 计数近似。
func annotateLocalReplacementTail(replacement []types.Message) {
	tailID := ""
	for index := len(replacement) - 1; index >= 0; index-- {
		if id := strings.TrimSpace(replacement[index].Metadata.GetString("message_id", "")); id != "" {
			tailID = id
			break
		}
	}
	if tailID == "" {
		return
	}
	for index := range replacement {
		if replacement[index].Metadata.GetString(types.MetadataKeyContextStage, "") == "compaction" {
			replacement[index].Metadata[localReplacementTailKey] = tailID
			return
		}
	}
}

// A history hash alone misses the system prefix, retention rules and route.
// Fail closed across runtime instances: provider account/privacy changes do
// not have a stable cross-process identity in the checkpoint store.
func (a *SummaryAdapter) summaryScope(req Request, limit threshold) string {
	if a.cacheScope == "" || summaryCheckpointStore(a.contextManager) == nil {
		return ""
	}
	data, err := json.Marshal([]any{a.cacheScope, req.cacheKey(), req.Phase, req.KeepRecentMessages,
		req.InputBudget, req.ReplacementTokenLimit, req.ToolSchemaTokens, limit, req.History, req.Tools})
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (a *SummaryAdapter) findReusableSummaryCheckpoint(ctx context.Context, sessionID, phase string, history []types.Message, scope string) (*types.Message, string) {
	store := summaryCheckpointStore(a.contextManager)
	if scope == "" || store == nil || strings.TrimSpace(sessionID) == "" || len(history) == 0 {
		return nil, ""
	}

	checkpoints := listSummaryCheckpoints(ctx, store, sessionID)
	if len(checkpoints) == 0 {
		return nil, ""
	}
	expectedHash := contextmgr.SummaryHistoryHash(history)
	if expectedHash == "" {
		return nil, ""
	}
	currentMemoryRevision := a.contextManager.ProjectMemoryRevision(ctx)
	if currentMemoryRevision < 0 {
		return nil, ""
	}
	for _, checkpoint := range checkpoints {
		if strings.TrimSpace(checkpoint.Reason) != localSummaryCheckpointReason || checkpoint.Metadata["request_scope"] != scope {
			continue
		}
		start, end, ok := checkpointRange(checkpoint)
		if !ok || start != 0 || end != len(history) {
			continue
		}
		// A local fallback isn't a successful model summary. Retry the model
		// when available instead of misreporting a local checkpoint as provider.
		if checkpoint.HistoryHash != expectedHash || checkpoint.Metadata["summary_version"] != contextmgr.SummaryVersion ||
			checkpoint.Metadata["summary_scope"] != "runtime" || checkpoint.Metadata["summary_source"] != "provider" {
			continue
		}
		storedRevision, ok := intValue(checkpoint.Metadata, localSummaryMemoryRevisionKey)
		if !ok || int64(storedRevision) != currentMemoryRevision {
			continue
		}
		summaryText := strings.TrimSpace(summaryTextFromCheckpoint(checkpoint))
		if summaryText == "" {
			continue
		}
		message := buildCompactionMessage(summaryText, checkpoint.ID, start, end, phase)
		message.Metadata["summary_source"] = "provider"
		return message, strings.TrimSpace(checkpoint.ID)
	}
	return nil, ""
}

func summaryCheckpoint(sessionID, taskID string, history []types.Message, summaryText, source, id, scope string, revision int64) *artifact.Checkpoint {
	checkpoint := artifact.Checkpoint{
		ID:           id,
		SessionID:    strings.TrimSpace(sessionID),
		TaskID:       firstNonEmpty(strings.TrimSpace(taskID), strings.TrimSpace(sessionID)),
		Reason:       localSummaryCheckpointReason,
		HistoryHash:  contextmgr.SummaryHistoryHash(history),
		MessageCount: len(history),
		Metadata: map[string]interface{}{
			"source_messages":    len(history),
			localSummaryTextKey:  summaryText,
			"summary_source":     source,
			"summary_version":    contextmgr.SummaryVersion,
			"summary_scope":      "runtime",
			"request_scope":      scope,
			localSegmentStartKey: 0,
			localSegmentEndKey:   len(history),
		},
	}
	// Explicit zero is a known empty state; an unstamped legacy checkpoint
	// cannot establish that its input excluded managed project memory.
	checkpoint.Metadata[localSummaryMemoryRevisionKey] = revision
	return &checkpoint
}

func summaryCheckpointStore(manager *contextmgr.Manager) contextmgr.LedgerStore {
	if manager == nil || manager.Ledger == nil {
		return nil
	}
	return manager.Ledger
}

func listSummaryCheckpoints(ctx context.Context, store contextmgr.LedgerStore, sessionID string) []artifact.Checkpoint {
	if store == nil || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	if lister, ok := store.(checkpointLister); ok {
		if checkpoints, err := lister.ListCheckpoints(ctx, sessionID, 64, 0); err == nil {
			return checkpoints
		}
	}
	if checkpoint, err := store.LatestCheckpoint(ctx, sessionID); err == nil && checkpoint != nil {
		return []artifact.Checkpoint{*checkpoint}
	}
	return nil
}

func summaryTextFromCheckpoint(checkpoint artifact.Checkpoint) string {
	if len(checkpoint.Metadata) == 0 {
		return ""
	}
	value, ok := checkpoint.Metadata[localSummaryTextKey]
	if !ok || value == nil {
		return ""
	}
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

func checkpointRange(checkpoint artifact.Checkpoint) (int, int, bool) {
	if checkpoint.MessageCount <= 0 {
		return 0, 0, false
	}
	start, hasStart := intValue(checkpoint.Metadata, localSegmentStartKey)
	end, hasEnd := intValue(checkpoint.Metadata, localSegmentEndKey)
	if !hasStart {
		start = 0
	}
	if !hasEnd {
		end = start + checkpoint.MessageCount
	}
	if end-start != checkpoint.MessageCount || start < 0 || end <= start {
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

func splitMessages(history []types.Message) ([]types.Message, []types.Message) {
	systemMessages := make([]types.Message, 0, 1)
	nonSystemMessages := make([]types.Message, 0, len(history))
	for _, message := range history {
		if message.Role == "system" {
			systemMessages = append(systemMessages, *message.Clone())
			continue
		}
		nonSystemMessages = append(nonSystemMessages, *message.Clone())
	}
	return systemMessages, nonSystemMessages
}

func cloneMessages(messages []types.Message) []types.Message {
	cloned := make([]types.Message, len(messages))
	for index := range messages {
		cloned[index] = *messages[index].Clone()
	}
	return cloned
}

func cloneToolDefinitions(tools []types.ToolDefinition) []types.ToolDefinition {
	if len(tools) == 0 {
		return nil
	}
	cloned := make([]types.ToolDefinition, len(tools))
	for index, tool := range tools {
		cloned[index] = tool
		if len(tool.Parameters) > 0 {
			encoded, err := json.Marshal(tool.Parameters)
			if err == nil {
				var parameters map[string]interface{}
				if json.Unmarshal(encoded, &parameters) == nil {
					cloned[index].Parameters = parameters
				}
			}
		}
		if len(tool.Metadata) > 0 {
			metadata := make(map[string]interface{}, len(tool.Metadata))
			for key, value := range tool.Metadata {
				metadata[key] = value
			}
			cloned[index].Metadata = metadata
		}
	}
	return cloned
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
