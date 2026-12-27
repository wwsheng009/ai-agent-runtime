package contextmgr

import (
	"context"
	"slices"

	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Only source identities are serializable. JSON-restored rows cannot prove
// that their text came from this process's selector, so Resume rebuilds them.
type memoryBlock struct {
	memorystore.ProjectionSources
	session, turn, stage, content string
	store                         *memorystore.Store
	budget, limit                 int
	revision                      int64
	ids                           []string
	legacy                        *memorystore.InjectOptions
}

func (m *Manager) stampMemoryBlock(input BuildInput, budget Budget, msg *types.Message, records []memorystore.Record, summary *memorystore.Summary, core *memorystore.CoreMemory) {
	if msg == nil {
		return
	}
	store, _ := m.ProjectMemory.(*memorystore.Store)
	block := memoryBlock{
		session: input.SessionID, turn: buildTurnID(input), store: store,
		stage: msg.Metadata.GetString(metaContextStage, ""), content: msg.Content,
		budget: budget.ProjectMemoryTokens, limit: budget.MaxProjectMemory,
		ids:      metadataStrings(msg.Metadata, "memory_ids"),
		revision: metadataInt64(msg.Metadata, "memory_revision"),
	}
	for _, r := range records {
		block.Records = append(block.Records, memorystore.ProjectionRecord{
			ID: r.ID, Revision: r.Revision, Freshness: r.Freshness,
		})
	}
	if summary != nil {
		block.SummaryID, block.SummaryRevision = summary.ID, summary.Revision
		block.SummarySources = slices.Clone(summary.RecordIDs)
	}
	if core != nil {
		block.CoreID, block.CoreVersion = core.ID, core.Version
	}
	if msg.Metadata.GetInt("memory_version", 0) != 2 {
		block.legacy = &memorystore.InjectOptions{
			Query: buildMemoryRecallQuery(input), SessionID: block.session, TurnID: block.turn,
			Limit: block.limit, TokenBudget: block.budget,
		}
	}
	msg.Metadata["memory_sources"] = block
	msg.Metadata["memory_revision"] = block.revision
}

// MemoryBlockCurrent is shared by replay, send attempts and answer exposure.
// A changed owner, fitted body, missing version, or inaccessible source revokes
// the block as a unit; editing a sentence in a generated summary is unsafe.
func (m *Manager) MemoryBlockCurrent(ctx context.Context, msg types.Message, session, turn string) bool {
	block, ok := msg.Metadata["memory_sources"].(memoryBlock)
	if !ok || m == nil || !isContextSnapshot(msg) || msg.Role != "assistant" ||
		msg.Content != block.content || msg.HasContentParts() || block.session != session || block.turn != turn ||
		msg.Metadata.GetString(metaContextTurnID, "") != turn || msg.Metadata.GetString(metaContextStage, "") != block.stage ||
		msg.Metadata["memory_revision"] != block.revision || msg.Metadata.GetString("project_core_id", "") != block.CoreID ||
		metadataInt64(msg.Metadata, "project_core_version") != block.CoreVersion ||
		!slices.Equal(metadataStrings(msg.Metadata, "memory_ids"), block.ids) {
		return false
	}
	store, _ := m.ProjectMemory.(*memorystore.Store)
	if m.ProjectMemory == nil || store != block.store {
		return false
	}
	if block.legacy != nil {
		// JSONL notes have no revisions. Compare the live rendering instead.
		notes, err := m.ProjectMemory.SelectForInject(*block.legacy)
		current, _ := buildProjectMemoryMessage(notes, block.budget)
		return err == nil && current != nil && current.Content == block.content
	}
	selector, ok := m.ProjectMemory.(ProjectMemoryV2Store)
	if !ok || !selector.V2InjectionEnabled() || msg.Metadata.GetInt("memory_version", 0) != 2 {
		return false
	}
	validator, ok := selector.(interface {
		ProjectionCurrent(context.Context, memorystore.ProjectionSources) bool
	})
	return ok && validator.ProjectionCurrent(ctx, block.ProjectionSources)
}

// Keep a valid pair exactly where it was. Never move a snapshot across tool
// traffic. Any invalid/mixed group is replaced from the current selector.
func (m *Manager) memoryHistory(ctx context.Context, input BuildInput, budget Budget) ([]types.Message, bool) {
	turn := buildTurnID(input)
	var stable, recall bool
	for _, msg := range input.History {
		if !types.IsProjectMemoryProjection(msg) {
			continue
		}
		block, ok := msg.Metadata["memory_sources"].(memoryBlock)
		if !ok || turn == "" || budget.ProjectMemoryTokens < block.budget || budget.MaxProjectMemory < block.limit ||
			!m.MemoryBlockCurrent(ctx, msg, input.SessionID, turn) ||
			(block.stage == "project_memory" && stable) || (block.stage == "project_memory_recall" && recall) {
			return types.WithoutProjectMemory(input.History), false
		}
		if block.stage == "project_memory" {
			stable = true
		} else {
			recall = true
		}
	}
	if !stable && !recall {
		return input.History, false
	}
	// Admission/compaction must measure the underlying transcript first.
	if input.EnablePromptCompaction && shouldApplyPromptCompactionPressure(input.History, budget, input.CountTokens) {
		return types.WithoutProjectMemory(input.History), false
	}
	return input.History, true
}

// Drop whole optional blocks before trimming ordinary messages. The selector
// budgets record bodies; the final counter includes envelopes and ID labels.
func fitMemoryBlocks(messages []types.Message, budget Budget, count TokenCounter, pressure bool) []types.Message {
	if count == nil && !pressure {
		return messages
	}
	var blocks []types.Message
	for _, msg := range messages {
		if types.IsProjectMemoryProjection(msg) {
			blocks = append(blocks, msg)
		}
	}
	for len(blocks) > 0 {
		if (!pressure || len(messages) <= budget.MaxMessages) &&
			(count == nil || (count(blocks) <= budget.ProjectMemoryTokens && count(messages) <= budget.MaxPromptTokens)) {
			break
		}
		last := len(messages) - 1
		for !types.IsProjectMemoryProjection(messages[last]) {
			last--
		}
		messages = slices.Delete(messages, last, last+1)
		blocks = blocks[:len(blocks)-1]
	}
	return messages
}
