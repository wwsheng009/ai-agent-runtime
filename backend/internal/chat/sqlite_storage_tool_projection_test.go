package chat

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func projectionCalls(ids ...string) types.Message {
	m := types.NewAssistantMessage("")
	for _, id := range ids {
		m.ToolCalls = append(m.ToolCalls, types.ToolCall{ID: id, Type: "function", Name: "grep"})
	}
	return *m
}

func projectionToolHistory() []types.Message {
	rows := []types.Message{
		*types.NewUserMessage("before compact"),
		*types.NewUserMessage("continue"),
		projectionCalls("a", "b"),
		*types.NewToolMessage("a", "same"),
		*types.NewToolMessage("b", "both results must survive"),
		projectionCalls("c"),
		*types.NewToolMessage("c", "same"),
		projectionCalls("d"),
		*types.NewToolMessage("d", "done"),
	}
	for i := range rows {
		rows[i].Metadata.Set(types.MetadataKeyTurnID, "turn_1")
	}
	types.EnsureHistoryMessageIdentities(rows)
	return rows
}

func compactToolProjection(rows []types.Message) []types.Message {
	summary := types.NewUserMessage("summary")
	summary.Metadata.Set(types.MetadataKeyContextStage, "compaction")
	summary.Metadata.Set("replacement_tail_message_id", types.MessageID(rows[1]))
	return append([]types.Message{*summary}, rows[1:]...)
}

func TestCompactProjectionRebuildAnchorsToolIdentity(t *testing.T) {
	for name, checkpoint := range map[string]int{"assistant": 2, "tool": 3} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := newIdentityFastPathStore(t)
			rows := projectionToolHistory()
			session := NewSession("tester")
			session.ReplaceHistory(rows[:checkpoint+1])
			require.NoError(t, store.Save(ctx, session))
			session.ReplaceHistory(compactToolProjection(rows[:checkpoint+1]))
			session.MarkHistoryReplaced()
			require.NoError(t, store.Update(ctx, session))

			// A changed prefix forces the bounded rebuild. Several later
			// calls/results have the same role and text as the checkpoint.
			session.History[0].Metadata.Set("changed", true)
			session.ReplaceHistory(append(session.GetMessages(), rows[checkpoint+1:]...))
			require.NoError(t, store.Update(ctx, session))
			require.Positive(t, store.CanonicalRebuildStats().BoundedRebuilds)
			stored, err := store.loadPromptMessages(ctx, session.ID)
			require.NoError(t, err)
			require.Len(t, stored, len(rows))
			require.Equal(t, "summary", stored[0].Content)
			require.Equal(t, rows[1:], stored[1:])
			require.Equal(t, len(rows), canonicalRowCount(t, store, session.ID))
		})
	}
}

func TestCompactProjectionRestoresSkippedToolBatches(t *testing.T) {
	ctx := context.Background()
	validate := func(rows []types.Message) error {
		return (&adapter.CodexAdapter{}).ValidateRequest(adapter.RequestConfig{
			Messages: llm.RuntimeMessagesToProtocolMessages(rows, "codex"),
		})
	}
	store := newIdentityFastPathStore(t)
	rows := projectionToolHistory()
	session := NewSession("tester")
	session.ReplaceHistory(rows)
	require.NoError(t, store.Save(ctx, session))
	// Legacy rebuild matched the first empty assistant to the last one.
	broken := append(compactToolProjection(rows[:3]), rows[8])
	session.ReplaceHistory(broken)
	session.MarkHistoryReplaced()
	require.NoError(t, store.Update(ctx, session))
	stored, err := store.loadPromptMessages(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, stored, 4)
	require.ErrorContains(t, validate(stored), "tool_output_missing")

	loaded, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	require.NoError(t, validate(loaded.History))
	require.Equal(t, rows[1:], loaded.History[1:])
	require.Equal(t, "summary", loaded.History[0].Content)
	// Loading must be read-only. A subsequent ordinary update must retain
	// the repair instead of reusing the broken stored base.
	stored, err = store.loadPromptMessages(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, stored, 4)
	loaded.AddMessage(*types.NewUserMessage("next"))
	require.NoError(t, store.Update(ctx, loaded))
	stored, err = store.loadPromptMessages(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, stored, len(rows)+1)
	require.Equal(t, rows[1:], stored[1:len(rows)])
	require.Equal(t, "next", stored[len(rows)].Content)
	require.NoError(t, validate(stored))
	require.NoError(t, store.Update(ctx, loaded))
	require.Equal(t, len(rows)+1, canonicalRowCount(t, store, session.ID))
}

func TestCompactProjectionDoesNotGuessMissingToolHistory(t *testing.T) {
	for name, change := range map[string]func([]types.Message){
		"unrelated input":          func(rows []types.Message) { rows[5] = *types.NewUserMessage("different input") },
		"other turn":               func(rows []types.Message) { rows[4].Metadata.Set(types.MetadataKeyTurnID, "other") },
		"missing canonical result": func(rows []types.Message) { rows[4].ToolCallID = "unknown" },
		"no anchor collision":      func(rows []types.Message) { rows[7].Content = "different" },
		"duplicate call ID": func(rows []types.Message) {
			rows[5].ToolCalls[0].ID = "b"
			rows[6].ToolCallID = "b"
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := newIdentityFastPathStore(t)
			rows := projectionToolHistory()
			change(rows)
			session := NewSession("tester")
			session.ReplaceHistory(rows)
			require.NoError(t, store.Save(ctx, session))
			broken := append(compactToolProjection(rows[:3]), rows[8])
			session.ReplaceHistory(broken)
			session.MarkHistoryReplaced()
			require.NoError(t, store.Update(ctx, session))
			loaded, err := store.Load(ctx, session.ID)
			require.NoError(t, err)
			require.Equal(t, session.History, loaded.History)
		})
	}
}

func TestProjectionTailIndexReissuedUser(t *testing.T) {
	original := projectionToolHistory()[1]
	reissued := *original.Clone()
	reissued.Metadata.Set(types.MetadataKeyMessageID, "new")
	require.Equal(t, 0, projectionTailIndex(original, []types.Message{reissued}))
	require.Equal(t, 0, projectionTailIndex(original, []types.Message{original, reissued}))
	reissued.Metadata.Set(types.MetadataKeyTurnID, "another")
	require.Equal(t, -1, projectionTailIndex(original, []types.Message{reissued}))
}
