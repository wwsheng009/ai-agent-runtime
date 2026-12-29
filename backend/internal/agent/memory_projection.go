package agent

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func guardMemoryRequest(ctx context.Context, a *Agent, messages []types.Message, session, turn string) (context.Context, *llm.ProjectMemoryAttempt) {
	return llm.WithProjectMemoryAttempt(ctx, messages, func() bool {
		manager := a.GetContextManager()
		for _, msg := range messages {
			if types.IsProjectMemoryProjection(msg) && !manager.MemoryBlockCurrent(ctx, msg, session, turn) {
				return false
			}
		}
		return true
	})
}

// Only commit evidence from a successful request's last encoded attempt.
// Keep identical continuations O(1) in the number of steps.
func (loop *ReActLoop) rememberSentBlocks(messages []types.Message, serialized []bool) []string {
	var ids []string
	for _, msg := range messages {
		if !types.IsProjectMemoryProjection(msg) || len(serialized) == 0 {
			continue
		}
		sent := serialized[0]
		serialized = serialized[1:]
		if !sent || msg.Metadata.GetInt("memory_version", 0) != 2 {
			continue
		}
		if loop.sentMemoryBlocks == nil {
			loop.sentMemoryBlocks = make(map[string]types.Message)
		}
		loop.sentMemoryBlocks[msg.Content] = msg
		ids = append(ids, memoryIDsFromContextMetadata(msg.Metadata)...)
		ids = append(ids, coreIDsFromContextMetadata(msg.Metadata)...)
	}
	return ids
}

func (loop *ReActLoop) currentSentIDs(ctx context.Context, session, turn string) ([]string, []string) {
	records, cores := map[string]struct{}{}, map[string]struct{}{}
	manager := loop.agent.GetContextManager()
	for key, msg := range loop.sentMemoryBlocks {
		if !manager.MemoryBlockCurrent(ctx, msg, session, turn) {
			delete(loop.sentMemoryBlocks, key)
			continue
		}
		for _, id := range memoryIDsFromContextMetadata(msg.Metadata) {
			records[id] = struct{}{}
		}
		for _, id := range coreIDsFromContextMetadata(msg.Metadata) {
			cores[id] = struct{}{}
		}
	}
	return sortedStringSet(records), sortedStringSet(cores)
}

// Evidence is per request for selection and transmission, per turn for
// successful reads and citation eligibility. Never expose memory text here.
func (loop *ReActLoop) finishMemoryRequest(ctx context.Context, session, turn, requestID string, metrics map[string]any, messages []types.Message, attempt *llm.ProjectMemoryAttempt, response *llm.LLMResponse, whitelist []string) map[string]any {
	sent := loop.rememberSentBlocks(messages, attempt.Serialized())
	read := loop.memoryReadIDsSnapshot()
	evidence := map[string]any{
		"turn_id": turn, "selected_ids": metrics["selected_ids"], "snapshot_reused": boolValue(metrics["snapshot_reused"]),
		"sent_ids": sent, "read_ids": read, "serialized_observed": attempt.Serialized() != nil,
	}
	switch {
	case attempt.Revoked():
		evidence["skip_reason"] = "source_invalidated"
	case attempt != nil && attempt.Serialized() == nil:
		evidence["skip_reason"] = "serialization_unobserved"
	case metrics["skip_reason"] != nil:
		evidence["skip_reason"] = metrics["skip_reason"]
	case attempt != nil && len(sent) == 0:
		evidence["skip_reason"] = "no_serialized_ids"
	}
	if response == nil || strings.TrimSpace(response.Content) == "" {
		return evidence
	}
	answer := response.Content
	// Strip the hidden envelope even if exposure is disabled or the DB failed.
	response.Content = memorystore.ParseMemoryCitations(answer, nil).CleanText
	manager := loop.agent.GetContextManager()
	if len(response.ToolCalls) != 0 || manager == nil || !answerExposureEnabled(loop.agent.config.Options) {
		return evidence
	}
	store, _ := manager.ProjectMemory.(*memorystore.Store)
	if !store.V2InjectionEnabled() {
		return evidence
	}
	injected, core := loop.currentSentIDs(ctx, session, turn)
	if len(read) > 0 {
		live, _ := loop.agent.RevalidateToolSurface([]types.ToolDefinition{{Name: "memory_read"}}, whitelist)
		if len(live) == 0 || loop.disableToolsRequested() {
			read = nil
		} else {
			read = store.CurrentReadIDs(ctx, read)
		}
	}
	if len(injected)+len(core)+len(read) == 0 {
		return evidence
	}
	result, err := store.RecordAnswerExposure(ctx, memorystore.AnswerExposureInput{
		Answer: answer, SessionID: session, TurnID: turn, MessageID: requestID,
		InjectedIDs: injected, CoreInjectedIDs: core, ReadIDs: read, ReadUsageRecorded: true,
	})
	if err != nil {
		evidence["exposure_error"] = true
	} else {
		evidence["cited_ids"] = result.Cited
		// Distinguish absent feedback from parse and allowlist failures
		// without publishing model-supplied ids or answer content.
		switch {
		case result.ParseErr != "":
			evidence["citation_status"] = "malformed"
		case len(result.Cited) > 0:
			evidence["citation_status"] = "cited"
		case result.HasBlock:
			evidence["citation_status"] = "no_valid_entry"
		default:
			evidence["citation_status"] = "omitted"
		}
		evidence["invalid_citation_count"] = len(result.Invalid)
	}
	return evidence
}
