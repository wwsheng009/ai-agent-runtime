package compactruntime

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolcore/mutatecore"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func (a *SummaryAdapter) generateHandoff(ctx context.Context, req Request, limit threshold, systems, history []types.Message, prompt, filename string) (*llm.LLMResponse, error) {
	session := req.activeSession()
	session.Compaction = llm.CompactionContext{}
	threadID, cacheKey := req.upstreamID(), req.cacheKey()
	messages := append(cloneMessages(systems), compactionSummaryHistory(req.Phase, history)...)
	messages = append(messages, *types.NewUserMessage(prompt))
	description := "Write the complete handoff document in a single call, using the path requested by the user."
	if filename != "" {
		description += " Use " + filename + " as the filename in the requested directory, or the workspace root if no directory is specified."
	}
	maxTokens, effort := resolveCompactSummaryRequestSettings(a.llmRuntime, req.Provider, req.Model)
	request := &llm.LLMRequest{
		Provider: req.Provider, Model: req.Model, Session: session, Messages: messages, Stream: true,
		Tools:           []types.ToolDefinition{{Name: "write", Description: description, Parameters: mutatecore.WriteParameters()}},
		ReasoningEffort: effort, MaxTokens: fitLocalCompactSummaryMaxTokens(maxTokens, req, limit.MaxContextTokens, systems, nil),
		Metadata: map[string]any{
			llm.MetadataKeyInternalOperation: llm.HandoffOperation,
			llm.MetadataKeyDisableMetaTools:  true,
			llm.MetadataKeyDisableRetries:    true,
			llm.MetadataKeyParallelToolCalls: false,
			"tool_choice":                    "required",
			llm.MetadataKeyOmitMaxTokens:     maxTokens <= 0,
			"session_id":                     threadID, "prompt_cache_key": cacheKey,
		},
	}
	request = fitCompactionRequestWithToolResultReduction(a.llmRuntime, request, limit)
	if request == nil {
		return nil, fmt.Errorf("handoff input exceeds model budget; lower the automatic threshold to leave room for the handoff")
	}
	response, err := a.llmRuntime.Call(ctx, request)
	if err != nil && maxTokens > 0 && canRetryCompaction(ctx, err) && compactMaxTokensUnsupported(err) {
		return a.llmRuntime.Call(ctx, compactRequestWithoutMaxTokens(request))
	}
	return response, err
}

func prepareHandoffWrite(ctx context.Context, req Request, response *llm.LLMResponse, filename string) (func() error, error) {
	if response == nil || len(response.ToolCalls) != 1 {
		return nil, fmt.Errorf("handoff requires exactly one write tool call")
	}
	finish, _ := response.Metadata["finish_reason"].(string)
	for _, reason := range []string{response.FinishReason, finish} {
		switch strings.ToLower(strings.TrimSpace(reason)) {
		case "", "stop", "completed", "end_turn", "tool_call", "tool_calls", "function_call", "tool_use":
		default:
			return nil, fmt.Errorf("incomplete handoff write: finish_reason=%s", reason)
		}
	}
	call := response.ToolCalls[0]
	path, _ := call.Args["file_path"].(string)
	content, _ := call.Args["content"].(string)
	if call.Name != "write" || strings.TrimSpace(call.ID) == "" || strings.TrimSpace(path) == "" || strings.TrimSpace(content) == "" {
		return nil, fmt.Errorf("handoff requires a write call with a file_path and nonempty content")
	}
	for key := range call.Args {
		if key != "file_path" && key != "content" && key != "expected_sha256" {
			return nil, fmt.Errorf("unexpected handoff write argument: %s", key)
		}
	}
	if filename != "" {
		if filepath.Base(strings.TrimSpace(path)) != filename {
			return nil, fmt.Errorf("handoff write must use the generated filename %s", filename)
		}
		call.Args = maps.Clone(call.Args)
		call.Args["expected_sha256"] = mutatecore.RevisionAbsent
	}
	return func() error {
		receipt, err := req.HandoffWrite(mutatecore.WithHandoffWrite(ctx), req.SessionID, call, req.History)
		if err != nil {
			return fmt.Errorf("handoff write: %w", err)
		}
		if receipt["new_sha256"] != mutatecore.Revision(true, content) {
			return fmt.Errorf("missing or mismatched handoff write receipt")
		}
		return nil
	}, nil
}

func (a *SummaryAdapter) customHandoff(ctx context.Context, req Request, limit threshold, counter TokenCounter, systems, history []types.Message) (*Result, string, error) {
	if strings.TrimSpace(limit.HandoffPrompt) == "" || strings.TrimSpace(limit.ResumePrompt) == "" {
		return nil, "handoff_prompts_missing", fmt.Errorf("custom handoff requires auto_compact_prompt and auto_compact_resume_prompt")
	}
	if len(history) == 1 && types.IsCompactionMessage(history[0]) {
		return nil, "no_consumed_prefix", nil
	}
	if req.HandoffWrite == nil {
		return nil, "handoff_tool_missing", fmt.Errorf("custom handoff requires the write tool")
	}
	prompt, next := limit.HandoffPrompt, limit.ResumePrompt
	var filename string
	if strings.Contains(prompt, agentconfig.HandoffFilePlaceholder) || strings.Contains(next, agentconfig.HandoffFilePlaceholder) {
		filename = "HANDOFF-" + uuid.NewString() + ".md"
		prompt = strings.ReplaceAll(prompt, agentconfig.HandoffFilePlaceholder, filename)
		next = strings.ReplaceAll(next, agentconfig.HandoffFilePlaceholder, filename)
	}
	resume := buildCompactionMessage(next, "", 0, len(history), req.Phase)
	resume.Content = next
	resume.Metadata["compact_mode"] = req.Mode
	if limit.SessionStrategy == "" {
		resume.Metadata[llm.HandoffThreadKey] = uuid.NewString()
		resume.Metadata[llm.HandoffSourceKey] = req.SessionID
		resume.Metadata[llm.HandoffEpochKey] = strconv.Itoa(req.Session.Epoch + 1)
	}
	replacement := append(systems, *resume)
	if req.ReplacementTokenLimit > 0 && counter(replacement) > req.ReplacementTokenLimit {
		return nil, "replacement_budget_exceeded", nil
	}
	response, err := a.generateHandoff(ctx, req, limit, systems, history, prompt, filename)
	if err != nil {
		return nil, "handoff_generation_failed", err
	}
	save, err := prepareHandoffWrite(ctx, req, response, filename)
	if err != nil {
		return nil, "handoff_tool_invalid", err
	}
	if filename != "" {
		resume.Metadata["handoff_file"] = response.ToolCalls[0].Args["file_path"]
	}
	return &Result{
		saveHandoff: save,
		// This user checkpoint is a new instruction, not summary text.
		// Capture the resolved message, never the write request or its body.
		userEcho: []string{resume.Content},
		Mode:     req.Mode, Phase: req.Phase,
		ResolvedProvider: req.Provider, ResolvedModel: req.Model,
		TriggerTokenLimit: limit.TriggerTokenLimit, MaxContextTokens: limit.MaxContextTokens,
		TokenBefore: resolveObservedTokenCount(req, counter), TokenAfter: counter(replacement),
		CompactedMessages: len(history), ReplacementHistory: replacement,
	}, "", nil
}
