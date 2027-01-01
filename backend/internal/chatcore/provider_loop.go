package chatcore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/output"
	"github.com/wwsheng009/ai-agent-runtime/internal/prompt"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// ProviderTurnRequest describes the normalized provider request for one assistant turn.
type ProviderTurnRequest struct {
	Session   llm.SessionContext     `json:"-"`
	Messages  []types.Message        `json:"messages,omitempty"`
	Tools     []types.ToolDefinition `json:"tools,omitempty"`
	Stream    bool                   `json:"stream,omitempty"`
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
	EventSink func(ChatEvent)        `json:"-"`
}

// ProviderTurnResponse describes the normalized provider response for one assistant turn.
type ProviderTurnResponse struct {
	Message    *types.Message          `json:"message,omitempty"`
	Usage      *types.TokenUsage       `json:"usage,omitempty"`
	CodexInput historyguard.CodexInput `json:"-"`
}

// ProviderTurnExecutor is the minimal provider surface required by the shared replay loop.
type ProviderTurnExecutor interface {
	Complete(ctx context.Context, req ProviderTurnRequest) (*ProviderTurnResponse, error)
}

// ToolExecutor is the minimal tool surface required by the shared replay loop.
type ToolExecutor interface {
	ExecuteTool(ctx context.Context, call types.ToolCall) ToolResult
}

// HistoryCompactor optionally replaces oversized prompt history with a more
// compact continuation-friendly history before the next provider request.
type HistoryCompactor func(ctx context.Context, history []types.Message) ([]types.Message, bool, error)

type compactReasonKey struct{}
type compactInputsKey struct{}

// HistoryInputs exposes the send boundary's ledger to the host compactor.
// The session copy may not yet include a newly appended in-memory prompt.
func HistoryInputs(ctx context.Context) historyguard.InputConsumption {
	inputs, _ := ctx.Value(compactInputsKey{}).(historyguard.InputConsumption)
	return inputs
}

type commitKey struct{}
type CommitHistory func(context.Context) (historyguard.RequestProgress, error)

// StageHistoryCommit defers a host write until after the final token check.
// Direct compactor callers without a loop must validate and commit themselves.
func StageHistoryCommit(ctx context.Context, commit CommitHistory) bool {
	slot, ok := ctx.Value(commitKey{}).(*CommitHistory)
	if ok {
		*slot = commit
	}
	return ok
}

// HistoryCompactionReason reports the trigger selected by the current
// preflight. Do not infer it later from the already-reset request count.
func HistoryCompactionReason(ctx context.Context) string {
	if reason, ok := ctx.Value(compactReasonKey{}).(string); ok {
		return reason
	}
	return "prompt_preflight_recovery"
}

// ToolResult captures the normalized output of one tool invocation.
type ToolResult struct {
	Dispatched bool                   `json:"-"`
	Content    string                 `json:"content,omitempty"`
	Error      string                 `json:"error,omitempty"`
	Metadata   map[string]interface{} `json:"metadata,omitempty"`
}

// ToolLoopRequest describes the prepared inputs required to replay provider tool calls.
type ToolLoopRequest struct {
	Session                              llm.SessionContext        `json:"-"`
	UserContext                          prompt.SessionUserContext `json:"-"`
	Prompt                               string
	SubmittedMessage                     *types.Message // optional identified input, not duplicated in History
	ExplicitImagePaths                   []string
	ImageArtifactDir                     string // session-local directory for persisting image copies
	History                              []types.Message
	ActiveTurnMaxBytes                   int
	ActiveTurnMaxTokens                  int
	CountTokens                          func([]types.Message) int
	PromptBudgetSource                   string
	PromptBudgetDetail                   string
	ResolvedProvider                     string
	ResolvedModel                        string
	ModelCapabilityMaxContextTokens      int
	ModelCapabilityAutoCompactRatio      float64
	ModelCapabilityAutoCompactTokenLimit int
	ModelCapabilityAutoCompactRoundLimit int
	ModelCapabilityAutoCompactRoundMode  string
	SessionPolicy                        agentconfig.SessionPolicy
	AutomaticContinuation                bool
	RequestProgress                      historyguard.RequestProgress
	OnRequestProgress                    func(historyguard.RequestProgress)
	HistoryCompactor                     HistoryCompactor
	Metadata                             map[string]interface{}
	Provider                             ProviderTurnExecutor
	Tools                                []types.ToolDefinition
	ToolExecutor                         ToolExecutor
	EventSink                            func(ChatEvent)
	Stream                               bool
}

// ToolLoopResult returns the final assistant response plus the replayed history.
type ToolLoopResult struct {
	Response *ChatResult
	History  []types.Message
}

type promptPreflightHistory struct {
	PromptHistory    []types.Message
	CanonicalHistory []types.Message
}

// ExecuteToolLoop replays provider tool calls until the provider returns a final assistant message.
func ExecuteToolLoop(ctx context.Context, req ToolLoopRequest) (*ToolLoopResult, error) {
	if req.Provider == nil {
		return nil, fmt.Errorf("provider is required")
	}

	history := cloneMessages(prompt.WithoutSessionUserContext(req.History))
	// Count the prefix for token and turn limits without including it in
	// history compaction or the caller's canonical ToolLoopResult.
	if count := req.CountTokens; count != nil && req.UserContext != (prompt.SessionUserContext{}) {
		req.CountTokens = func(messages []types.Message) int {
			return count(req.UserContext.Inject(messages))
		}
	}
	if req.SubmittedMessage != nil || req.Prompt != "" {
		msg := req.SubmittedMessage.Clone()
		if msg == nil {
			var err error
			msg, err = llm.NewUserPromptMessageWithImages(req.Prompt, req.ExplicitImagePaths)
			if err != nil {
				return nil, fmt.Errorf("resolving image attachments: %w", err)
			}
		}
		if msg != nil {
			types.EnsureMessageIdentity(msg, "")
			if req.ImageArtifactDir != "" {
				if persistErr := llm.PersistLocalInputImages(msg, req.ImageArtifactDir); persistErr != nil {
					emitChatEvent(req.EventSink, ChatEvent{
						Type:    EventWarning,
						Content: fmt.Sprintf("image persistence: %v", persistErr),
					})
				}
			}
			history = append(history, *msg)
			if !req.AutomaticContinuation {
				req.RequestProgress = req.RequestProgress.AdmitInputs(*msg)
			}
		}
		for _, warning := range llm.ValidateLocalInputImagePaths(req.ExplicitImagePaths) {
			emitChatEvent(req.EventSink, ChatEvent{
				Type:    EventWarning,
				Content: warning,
			})
		}
	}

	response := NewChatResult()
	// Report at the request boundary, not just on successful loop exit. A
	// later tool error must not discard earlier successful model requests.
	saveProgress := func(progress historyguard.RequestProgress) {
		req.RequestProgress = progress
		if req.OnRequestProgress != nil {
			req.OnRequestProgress(progress)
		}
	}

	var codexTurn llm.CodexTurnState
	providerCtx := codexTurn.WithContext(ctx)
	for {
		var commit CommitHistory
		preflightCtx := context.WithValue(ctx, compactInputsKey{}, req.RequestProgress.Inputs)
		preflightHistory, preflightErr := enforceToolLoopPromptPreflight(context.WithValue(preflightCtx, commitKey{}, &commit), history, req)
		if preflightErr != nil {
			return nil, preflightErr
		}
		promptHistory := history
		if len(preflightHistory.PromptHistory) > 0 {
			promptHistory = preflightHistory.PromptHistory
		}
		if len(preflightHistory.CanonicalHistory) > 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if err := req.RequestProgress.Inputs.ValidateReplacement(history, preflightHistory.CanonicalHistory); err != nil {
				return nil, err
			}
			history = preflightHistory.CanonicalHistory
			next := req.RequestProgress.Replaced(history)
			if commit != nil {
				progress, err := commit(ctx)
				if err != nil {
					return nil, err
				}
				req.RequestProgress = progress.Merge(next)
			} else {
				saveProgress(next)
			}
			req.Session = req.Session.AtEpoch(req.Session.Epoch + 1)
		}

		sent := req.UserContext.Inject(cloneMessages(promptHistory))
		binding := req.RequestProgress.BindRequest(req.ResolvedProvider, req.ResolvedModel, sent)
		account := llm.BudgetFor(req.RequestProgress, req.ResolvedProvider, req.SessionPolicy, sent)
		turn, err := req.Provider.Complete(historyguard.WithBudgetRequest(providerCtx, account), ProviderTurnRequest{
			Session:   req.Session,
			Messages:  sent,
			Tools:     cloneToolDefinitions(req.Tools),
			Stream:    req.Stream,
			Metadata:  cloneInterfaceMap(req.Metadata),
			EventSink: req.EventSink,
		})
		if err != nil {
			return nil, err
		}
		if turn == nil || turn.Message == nil {
			return nil, fmt.Errorf("provider returned no message")
		}
		assistantMessage := cloneMessage(turn.Message)
		types.EnsureMessageIdentity(assistantMessage, "")
		history = append(history, *assistantMessage)
		binding.Sent.Codex = turn.CodexInput
		saveProgress(req.RequestProgress.CommitRequest(binding))

		if len(assistantMessage.ToolCalls) == 0 {
			response.Output = assistantMessage.Content
			response.Usage = cloneUsage(turn.Usage)
			buildChatResultContract(response)
			return &ToolLoopResult{
				Response: response,
				History:  cloneMessages(history),
			}, nil
		}
		if req.ToolExecutor == nil {
			return nil, fmt.Errorf("tool executor is required when provider requests tools")
		}

		emitChatEvent(req.EventSink, ChatEvent{
			Type:  EventTool,
			Stage: "batch_start",
			Metadata: map[string]interface{}{
				"call_count": len(assistantMessage.ToolCalls),
			},
		})

		successCount := 0
		errorCount := 0
		for _, call := range assistantMessage.ToolCalls {
			emitChatEvent(req.EventSink, ChatEvent{
				Type:       EventTool,
				Stage:      "tool_requested",
				ToolName:   call.Name,
				ToolCallID: call.ID,
				Arguments:  cloneInterfaceMap(call.Args),
				Metadata:   cloneInterfaceMap(toolDefinitionMetadata(req.Tools, call.Name)),
			})

			started := time.Now()
			toolResult := req.ToolExecutor.ExecuteTool(ctx, call)
			elapsed := time.Since(started)
			if toolResult.Metadata == nil {
				toolResult.Metadata = map[string]interface{}{}
			}
			// Compact-inject attempted_args from the call so empty/failed
			// recovery contracts remain model-actionable without tool-name branches.
			if toolResult.Error != "" || looksEmptyToolContent(toolResult.Content) {
				toolresult.EnsureAttemptedArgs(toolResult.Metadata, call.Args)
			}
			toolresult.ApplyDiagnosticMetadata(
				toolResult.Metadata,
				toolresult.Diagnose(call.Name, call.ID, toolResult.Error, toolResult.Metadata),
			)
			execution := ToolExecutionSummary{
				ToolCallID: call.ID,
				ToolName:   call.Name,
				Output:     toolResult.Content,
				Error:      toolResult.Error,
				Metadata:   cloneInterfaceMap(toolResult.Metadata),
				Success:    toolResult.Error == "",
			}
			response.ToolExecutions = append(response.ToolExecutions, execution)
			if execution.Success {
				successCount++
			} else {
				errorCount++
			}

			toolMessage := types.NewToolMessage(call.ID, renderToolMessage(call, toolResult))
			toolMessage.Metadata = types.NewMetadata()
			toolMessage.Metadata["tool_name"] = call.Name
			for key, value := range types.CloneJSONMap(toolResult.Metadata) {
				toolMessage.Metadata[key] = value
			}
			if toolResult.Dispatched {
				historyguard.MarkExecution(toolMessage.Metadata, elapsed, !execution.Success)
			}
			types.EnsureMessageIdentity(toolMessage, "")
			history = append(history, *toolMessage)

			emitChatEvent(req.EventSink, ChatEvent{
				Type:       EventTool,
				Stage:      "tool_result",
				ToolName:   call.Name,
				ToolCallID: call.ID,
				Arguments:  cloneInterfaceMap(call.Args),
				Output:     execution.Output,
				Error:      execution.Error,
				Success:    execution.Success,
				Metadata:   cloneInterfaceMap(toolResult.Metadata),
			})
		}

		emitChatEvent(req.EventSink, ChatEvent{
			Type:  EventTool,
			Stage: "batch_end",
			Metadata: map[string]interface{}{
				"success_count": successCount,
				"error_count":   errorCount,
			},
		})
	}
}

func enforceToolLoopPromptPreflight(ctx context.Context, history []types.Message, req ToolLoopRequest) (promptPreflightHistory, error) {
	result := promptPreflightHistory{
		PromptHistory: cloneMessages(history),
	}
	limit := req.ModelCapabilityAutoCompactRoundLimit
	mode := req.ModelCapabilityAutoCompactRoundMode
	account := llm.BudgetFor(req.RequestProgress, req.ResolvedProvider, req.SessionPolicy, req.UserContext.Inject(history))
	ctx = historyguard.WithBudgetRequest(ctx, account)
	hits, err := account.CompactDecision(ctx, req.ResolvedModel, mode, limit)
	if err != nil {
		return result, err
	}
	rotation := len(hits) > 0 && strings.HasPrefix(hits[0], "session_")
	roundLimitReached := req.HistoryCompactor != nil && len(hits) > 0
	if roundLimitReached {
		compactCtx := context.WithValue(ctx, compactReasonKey{}, hits[0])
		if compacted, changed, err := req.HistoryCompactor(compactCtx, history); err == nil && changed && len(compacted) > 0 {
			if req.CountTokens != nil && req.ActiveTurnMaxTokens > 0 {
				if tokens := req.CountTokens(compacted); tokens > req.ActiveTurnMaxTokens {
					return result, newToolLoopPromptPreflightError(req, "prompt_still_exceeds_budget_after_compaction", tokens, false, compacted, compacted)
				}
			}
			return promptPreflightHistory{PromptHistory: cloneMessages(compacted), CanonicalHistory: cloneMessages(compacted)}, nil
		} else if err != nil {
			return result, err
		}
	}
	if rotation {
		return result, fmt.Errorf("%w: %s; no safe handoff", historyguard.ErrBudgetBlocked, hits[0])
	}
	if req.CountTokens == nil || req.ActiveTurnMaxTokens <= 0 {
		if compacted, changed := compactToolLoopActiveTurnReplay(history, req); changed {
			return promptPreflightHistory{
				PromptHistory: cloneMessages(compacted),
			}, nil
		}
		return result, nil
	}

	promptTokensBefore := req.CountTokens(history)
	if promptTokensBefore <= req.ActiveTurnMaxTokens {
		return result, nil
	}

	if req.HistoryCompactor != nil && !roundLimitReached {
		if compacted, changed, err := req.HistoryCompactor(ctx, history); err == nil && changed && len(compacted) > 0 {
			currentTokens := req.CountTokens(compacted)
			if currentTokens <= req.ActiveTurnMaxTokens {
				return promptPreflightHistory{
					PromptHistory:    cloneMessages(compacted),
					CanonicalHistory: cloneMessages(compacted),
				}, nil
			}
			return result, newToolLoopPromptPreflightError(
				req,
				"prompt_still_exceeds_budget_after_compaction",
				currentTokens,
				false,
				compacted,
				compacted,
			)
		} else if ctx.Err() != nil {
			return result, ctx.Err()
		} else if errors.Is(err, context.Canceled) || llm.IsHistoryRejection(err) {
			return result, err
		}
	}

	alreadyCompacted := historyguard.HasActiveTurnCompactionSummary(history)
	currentHistory := history
	currentTokens := promptTokensBefore
	activeTurnCompacted := false
	if compacted, changed := compactToolLoopActiveTurnReplay(history, req); changed {
		currentHistory = compacted
		currentTokens = req.CountTokens(compacted)
		activeTurnCompacted = true
		if currentTokens <= req.ActiveTurnMaxTokens {
			return promptPreflightHistory{
				PromptHistory: cloneMessages(currentHistory),
			}, nil
		}
	} else if alreadyCompacted {
		activeTurnCompacted = true
	}

	if activeTurnCompacted {
		return result, newToolLoopPromptPreflightError(
			req,
			"prompt_still_exceeds_budget_after_compaction",
			currentTokens,
			true,
			currentHistory,
			nil,
		)
	}

	return result, newToolLoopPromptPreflightError(req, "active_turn_not_compactable", promptTokensBefore, false, history, nil)
}

func compactToolLoopActiveTurnReplay(history []types.Message, req ToolLoopRequest) ([]types.Message, bool) {
	maxBytes := req.ActiveTurnMaxBytes
	if maxBytes <= 0 {
		maxBytes = historyguard.DefaultActiveTurnReplayMaxBytes
	}
	if req.CountTokens != nil && req.ActiveTurnMaxTokens > 0 {
		return historyguard.CompactActiveTurnReplayWithCounter(
			history,
			maxBytes,
			req.ActiveTurnMaxTokens,
			req.CountTokens,
		)
	}
	return historyguard.CompactActiveTurnReplay(history, maxBytes)
}

func newToolLoopPromptPreflightError(req ToolLoopRequest, code string, promptTokens int, activeTurnCompacted bool, messages []types.Message, replacementHistory []types.Message) error {
	reason := "prompt exceeds budget before send"
	detail := fmt.Sprintf("prompt tokens %d exceed budget %d before the provider request is sent", promptTokens, req.ActiveTurnMaxTokens)
	suggestedAction := "请减少 prompt 尺寸或降低上下文保留。"

	switch code {
	case "active_turn_not_compactable":
		reason = "active-turn replay cannot be compacted further"
		detail = fmt.Sprintf("prompt tokens %d exceed budget %d, and no earlier replay block remains available for compaction", promptTokens, req.ActiveTurnMaxTokens)
		suggestedAction = "请减少更早历史、提高 prompt 预算，或开启新的用户轮次。"
	case "prompt_still_exceeds_budget_after_compaction":
		if activeTurnCompacted {
			reason = "prompt budget still exceeded after active-turn compaction"
			detail = fmt.Sprintf("prompt tokens %d still exceed budget %d after compacting older replay in the current turn", promptTokens, req.ActiveTurnMaxTokens)
		} else {
			reason = "prompt budget still exceeded after history compaction"
			detail = fmt.Sprintf("prompt tokens %d still exceed budget %d after compacting the conversation history before the provider request is sent", promptTokens, req.ActiveTurnMaxTokens)
		}
		suggestedAction = "请继续收缩上下文层、提高预算，或从新的轮次继续。"
	}

	return &agent.PromptPreflightError{
		PromptTokens:                         promptTokens,
		PromptBudget:                         req.ActiveTurnMaxTokens,
		BudgetSource:                         req.PromptBudgetSource,
		BudgetSourceDetail:                   req.PromptBudgetDetail,
		ResolvedProvider:                     req.ResolvedProvider,
		ResolvedModel:                        req.ResolvedModel,
		ModelCapabilityMaxContextTokens:      req.ModelCapabilityMaxContextTokens,
		ModelCapabilityAutoCompactRatio:      req.ModelCapabilityAutoCompactRatio,
		ModelCapabilityAutoCompactTokenLimit: req.ModelCapabilityAutoCompactTokenLimit,
		Code:                                 code,
		Reason:                               reason,
		Detail:                               detail,
		SuggestedAction:                      suggestedAction,
		CanRetryAfterCompaction:              false,
		ActiveTurnCompacted:                  activeTurnCompacted,
		ActiveTurnMessageCount:               activeTurnMessageCount(messages),
		LatestReplayBlockMessageCount:        latestReplayBlockMessageCount(messages),
		ReplacementHistory:                   cloneMessages(replacementHistory),
	}
}

func activeTurnMessageCount(messages []types.Message) int {
	userIndex := toolLoopActiveUserTurnStart(messages)
	if userIndex < 0 || userIndex >= len(messages) {
		return 0
	}
	return len(messages) - userIndex
}

func latestReplayBlockMessageCount(messages []types.Message) int {
	userIndex := toolLoopActiveUserTurnStart(messages)
	if userIndex < 0 || userIndex >= len(messages)-1 {
		return 0
	}
	replayStart := toolLoopLatestReplayBlockStart(messages, userIndex)
	if replayStart <= userIndex || replayStart >= len(messages) {
		return 0
	}
	return len(messages) - replayStart
}

func toolLoopActiveUserTurnStart(messages []types.Message) int {
	for index := len(messages) - 1; index >= 0; index-- {
		if messages[index].Role == "user" {
			return index
		}
	}
	return -1
}

func toolLoopLatestReplayBlockStart(messages []types.Message, userIndex int) int {
	if userIndex < 0 || userIndex >= len(messages)-1 {
		return len(messages)
	}

	index := len(messages) - 1
	for index > userIndex && messages[index].Role == "tool" {
		index--
	}
	if index <= userIndex {
		return userIndex + 1
	}
	if messages[index].Role == "assistant" && len(messages[index].ToolCalls) > 0 {
		return index
	}
	return index
}

func emitChatEvent(sink func(ChatEvent), event ChatEvent) {
	if sink != nil {
		sink(event)
	}
}

func toolDefinitionMetadata(defs []types.ToolDefinition, toolName string) map[string]interface{} {
	for _, def := range defs {
		if def.Name == toolName {
			return def.Metadata
		}
	}
	return nil
}

func renderToolMessage(call types.ToolCall, result ToolResult) string {
	var envelope *output.Envelope
	if len(result.Metadata) > 0 || call.Name != "" || call.ID != "" {
		envelope = &output.Envelope{
			ToolName:   call.Name,
			ToolCallID: call.ID,
			Metadata:   cloneInterfaceMap(result.Metadata),
		}
	}
	return output.RenderToolResultContentForModel(result.Content, result.Error, envelope)
}

func looksEmptyToolContent(content interface{}) bool {
	switch typed := content.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(typed) == ""
	case []byte:
		return strings.TrimSpace(string(typed)) == ""
	default:
		return false
	}
}

func cloneMessage(message *types.Message) *types.Message {
	return message.Clone()
}

func cloneMessages(input []types.Message) []types.Message {
	if len(input) == 0 {
		return nil
	}

	cloned := make([]types.Message, len(input))
	for index := range input {
		cloned[index] = *cloneMessage(&input[index])
	}

	return cloned
}

func cloneToolDefinitions(input []types.ToolDefinition) []types.ToolDefinition {
	if len(input) == 0 {
		return nil
	}

	cloned := make([]types.ToolDefinition, len(input))
	for index, tool := range input {
		cloned[index] = types.ToolDefinition{
			Name:        tool.Name,
			Description: tool.Description,
			Parameters:  cloneToolParameterMap(tool.Parameters),
			Metadata:    cloneInterfaceMap(tool.Metadata),
		}
	}

	return cloned
}

func cloneToolParameterMap(input map[string]interface{}) map[string]interface{} {
	cloned := types.CloneJSONMap(input)
	normalizeToolParameterValue(cloned)
	return cloned
}

func normalizeToolParameterObjectSchema(schema map[string]interface{}) {
	if schema == nil {
		return
	}
	if schemaType, _ := schema["type"].(string); schemaType != "object" {
		return
	}
	if properties, exists := schema["properties"]; exists {
		if _, ok := properties.(map[string]interface{}); !ok {
			schema["properties"] = map[string]interface{}{}
		}
	}
}

func normalizeToolParameterValue(value any) {
	switch typed := value.(type) {
	case map[string]interface{}:
		normalizeToolParameterObjectSchema(typed)
		for _, item := range typed {
			normalizeToolParameterValue(item)
		}
	case []interface{}:
		for _, item := range typed {
			normalizeToolParameterValue(item)
		}
	case []map[string]any:
		for _, item := range typed {
			normalizeToolParameterValue(item)
		}
	}
}

func cloneInterfaceMap(input map[string]interface{}) map[string]interface{} {
	return types.CloneJSONMap(input)
}

func cloneUsage(input *types.TokenUsage) *types.TokenUsage {
	if input == nil {
		return nil
	}
	cloned := *input
	return &cloned
}
