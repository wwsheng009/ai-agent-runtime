package chat

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestCompactionCheckpointWindowFences(t *testing.T) {
	ctx := t.Context()
	store := newTestSQLiteSessionStorage(t, nil)
	s := NewSession("window-fences")
	s.AddMessage(*types.NewUserMessage("original"))
	require.NoError(t, store.Save(ctx, s))
	load := func() *Session {
		fresh, err := store.Load(ctx, s.ID)
		require.NoError(t, err)
		return fresh
	}
	candidate := func(from *Session) *Session {
		summary := types.NewUserMessage("summary")
		summary.Metadata.Set(types.MetadataKeyContextStage, "compaction")
		cp := from.Clone()
		cp.ApplyCompactHistory([]types.Message{*summary, *from.LastMessage()})
		return cp
	}
	// The replacement has two rows. It must not mask an independent append
	// growing the canonical history to the exact same length.
	old := candidate(load())
	require.NoError(t, store.AddMessage(ctx, s.ID, *types.NewAssistantMessage("concurrent")))
	require.ErrorContains(t, store.Update(ctx, old), "stale")
	require.Equal(t, "concurrent", load().LastMessage().Content)
	for i := 1; i <= 3; i++ {
		current := load()
		before := candidate(current)
		current.SetContext(historyguard.RequestProgressKey, current.RequestProgress().Record("A", "one").Record("B", "two"))
		require.NoError(t, store.Update(ctx, current))
		require.ErrorContains(t, store.Update(ctx, before), "stale")
		late := current.DirectReplySnapshot("B", "two", current.GetMessages(), *types.NewAssistantMessage("late"))
		winner, loser := candidate(current), candidate(current)
		require.NoError(t, store.Update(ctx, winner))
		require.ErrorContains(t, store.Update(ctx, loser), "stale")
		require.ErrorContains(t, store.Update(ctx, late), "stale")
		fresh := load()
		require.Equal(t, i, fresh.RequestProgress().WindowID)
		require.Equal(t, i, RequestSession(ctx, fresh).Epoch)
		require.Empty(t, fresh.RequestProgress().Models)
		require.Equal(t, 1, fresh.RequestProgress().RetainedTurns)
		require.Len(t, fresh.History, 2)
		require.Equal(t, 1+i, canonicalRowCount(t, store, s.ID))
		input := types.NewUserMessage("next")
		types.EnsureMessageIdentity(input, "")
		next := fresh.DirectReplySnapshot("B", "two", append(fresh.GetMessages(), *input), *input)
		require.NoError(t, store.Update(ctx, next))
		require.Equal(t, 1, load().RequestProgress().Get("B", "two").UserRequests)
	}
}

func TestCompactionCheckpointNextInputAfterLongToolTurn(t *testing.T) {
	ctx := t.Context()
	store := newTestSQLiteSessionStorage(t, nil)
	s := NewSession("long tool turn")
	s.AddMessage(*types.NewUserMessage("investigate"))
	batch := func(i int, parallel bool) {
		ids := []string{fmt.Sprintf("call-%d", i)}
		if parallel {
			ids = append(ids, ids[0]+"-extra")
		}
		s.AddMessage(projectionCalls(ids...))
		for _, id := range ids {
			s.AddMessage(*types.NewToolMessage(id, "same result"))
		}
	}
	progress := s.RequestProgress()
	for i := 1; i <= 80; i++ {
		batch(i, i%10 == 0)
		progress = progress.Record("test", "model")
	}
	require.Len(t, s.History, 169)
	require.NoError(t, store.Save(ctx, s))
	summary := types.NewUserMessage("progress so far")
	summary.Metadata.Set(types.MetadataKeyContextStage, "compaction")
	summary.Metadata.Set("replacement_tail_message_id", types.MessageID(*s.LastMessage()))
	progress = progress.NextWindow()
	s = s.CompactionSnapshot(agent.CompactionCheckpoint{
		Before: s.GetMessages(), Epoch: 1, Progress: progress,
		History: append([]types.Message{*summary, s.History[0]}, s.History[len(s.History)-11:]...),
	})
	require.NoError(t, store.Update(ctx, s))
	require.Len(t, s.History, 13)

	// A display sync can know the new cache epoch but still have the
	// counters from the checkpoint, before the remaining tool requests.
	display := s.CloneWithoutHistory()
	display.SetContext(historyguard.RequestProgressKey, progress.Record("test", "other"))
	for i := 81; i <= 96; i++ {
		batch(i, i%4 == 0)
		progress = progress.Record("test", "model")
	}
	s.AddMessage(*types.NewAssistantMessage("findings"))
	s.SetContext(historyguard.RequestProgressKey, progress.Record("test", "model"))
	require.NoError(t, store.Update(ctx, s))
	full, err := store.loadCanonicalMessagesReadOnly(ctx, s.ID)
	require.NoError(t, err)
	display.ReplaceHistory(full)
	display.AddMessage(*types.NewUserMessage("continue"))
	require.Len(t, display.History, 207)
	require.NoError(t, store.Update(ctx, display))

	next, err := store.Load(ctx, s.ID)
	require.NoError(t, err)
	require.Len(t, next.History, 51)
	require.Equal(t, s.History, next.History[:50])
	require.Equal(t, "continue", next.LastMessage().Content)
	require.Equal(t, 207, canonicalRowCount(t, store, s.ID))
	require.Equal(t, s.RequestProgress().Record("test", "other"), next.RequestProgress())
}

func TestCompactionCheckpointDoesNotAppendRewrittenReplayToTranscript(t *testing.T) {
	ctx := t.Context()
	store := newTestSQLiteSessionStorage(t, nil)
	s := NewSession("checkpoint")
	s.AddMessage(*types.NewUserMessage("original attachment"))
	s.AddMessage(*types.NewAssistantMessage("raw evidence"))
	require.NoError(t, store.Save(ctx, s))
	summary := types.NewUserMessage("summary")
	summary.Metadata.Set(types.MetadataKeyContextStage, "compaction")
	// A retained request can be rewritten, e.g. after an inline image
	// becomes a text reference. No projection row matches canonical text.
	replay := *s.History[0].Clone()
	replay.Content = "attachment reference"
	window := []types.Message{*summary, replay}
	cp := s.CompactionSnapshot(agent.CompactionCheckpoint{
		Before: s.GetMessages(), History: window, Epoch: 1,
		Progress: s.RequestProgress().Replaced(window),
	})
	require.NoError(t, store.Update(ctx, cp))
	require.Nil(t, cp.compactionTranscript)
	cp.AddMessage(*types.NewAssistantMessage("new answer"))
	require.NoError(t, store.Update(ctx, cp))
	require.Equal(t, []string{"user:original attachment", "assistant:raw evidence", "assistant:new answer"},
		rawCanonicalContents(t, store, s.ID))
}

func TestApplyCompactHistoryFlushesPendingTurnWithoutAppendingProjection(t *testing.T) {
	ctx := t.Context()
	store := newTestSQLiteSessionStorage(t, nil)
	s := NewSession("pre-turn")
	s.AddMessage(*types.NewUserMessage("task"))
	s.AddMessage(*types.NewAssistantMessage("prior answer"))
	require.NoError(t, store.Save(ctx, s))
	s.AddMessage(*types.NewUserMessage("unflushed request"))
	summary := types.NewUserMessage("summary")
	summary.Metadata.Set(types.MetadataKeyContextStage, "compaction")
	replacement := []types.Message{*summary, s.History[0], *types.NewUserMessage("projected task state")}
	undo := s.ApplyCompactHistory(replacement)
	undo()
	require.Nil(t, s.compactionTranscript)
	require.Equal(t, "unflushed request", s.LastMessage().Content)

	s.ApplyCompactHistory(replacement)
	a := &SessionActor{sessionStore: store, persistHook: func(_ context.Context, session *Session) (*Session, error) {
		return session.CloneForMetadataUpdate(), nil
	}}
	require.NoError(t, a.persistSession(ctx, s))
	require.Equal(t, []string{"user:task", "assistant:prior answer", "user:unflushed request"}, rawCanonicalContents(t, store, s.ID))
	require.False(t, s.HistoryReplaced)
	require.Nil(t, s.compactionTranscript)
	s.AddMessage(*types.NewAssistantMessage("next answer"))
	require.NoError(t, a.persistSession(ctx, s))
	require.Equal(t, []string{"user:task", "assistant:prior answer", "user:unflushed request", "assistant:next answer"}, rawCanonicalContents(t, store, s.ID))
}

func TestCompactionCheckpointFullSyncDoesNotReplayOmittedToolBatches(t *testing.T) {
	for _, retained := range []bool{true, false} {
		name := "summary only"
		if retained {
			name = "task retained but tools omitted"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			store := newTestSQLiteSessionStorage(t, nil)
			session := NewSession("checkpoint")
			rows := projectionToolHistory()
			session.ReplaceHistory(rows)
			require.NoError(t, store.Save(ctx, session))
			summary := types.NewUserMessage("checkpoint")
			summary.Metadata.Set(types.MetadataKeyContextStage, "compaction")
			window := []types.Message{*summary}
			if retained {
				summary.Metadata.Set("replacement_tail_message_id", types.MessageID(rows[1]))
				window = append(window, rows[1])
			}
			snapshot := session.CompactionSnapshot(agent.CompactionCheckpoint{
				Before: session.GetMessages(), History: window, Epoch: 1,
				Progress: session.RequestProgress().Replaced(window),
			})
			require.NoError(t, store.Update(ctx, snapshot))

			// A sync can carry the display transcript plus new input. The
			// retained task predates every tool batch covered by the summary.
			session.AddMessage(*types.NewUserMessage("next task"))
			require.NoError(t, store.Update(ctx, session))
			loaded, err := store.Load(ctx, session.ID)
			require.NoError(t, err)
			require.Equal(t, len(window)+1, len(loaded.History))
			require.Equal(t, "checkpoint", loaded.History[0].Content)
			require.Equal(t, "next task", loaded.LastMessage().Content)
			require.Equal(t, len(rows)+1, canonicalRowCount(t, store, session.ID))
			require.Equal(t, 1, contextIntValue(loaded.Metadata.Context, agent.PromptCacheEpochSessionContextKey))
			require.Equal(t, 1, loaded.RequestProgress().Get("provider", "model").Generation)
			boundary, ok := DecodeCompactBoundaryValue(loaded.Metadata.Context[ContextCompactBoundary])
			require.True(t, ok)
			require.Equal(t, types.MessageID(loaded.History[0]), boundary.MessageID)
		})
	}
}

// TestUpdateWithCompactionReplacementKeepsReplacementProjection 复现 2026-10-13
// 事故：压缩替换（摘要 + 保留尾巴）被存储层当作"过期窗口"，从 append-only 的
// canonical 转录重建投影，把压缩前的消息带回投影，下一次 Load/恢复就会重新
// 发送全量历史（实际 1.1M tokens > 模型 1M 窗口 → 上游 400）。
// MarkHistoryReplaced 必须让替换被无条件写入投影，且是一次性标志。
func TestUpdateWithCompactionReplacementKeepsReplacementProjection(t *testing.T) {
	ctx := context.Background()
	store := newTestSQLiteSessionStorage(t, nil)

	session := NewSession("compaction-user")
	session.ReplaceHistory([]types.Message{
		*types.NewUserMessage("u1"),
		*types.NewAssistantMessage("a1"),
	})
	require.NoError(t, store.Save(ctx, session))

	// canonical 最新消息变成 u2：此后 "a1" 仍存在于 canonical，但不再是最后
	// 一条 —— 旧的启发式（incomingHistoryReachesNewest）因此会把替换判成
	// 过期窗口并从 canonical 全量重建。
	appended, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	appended.AddMessage(*types.NewUserMessage("u2"))
	require.NoError(t, store.Update(ctx, appended))

	// 负例（既有语义）：不带标记的短历史仍按"过期窗口"回退 canonical 全量。
	stale, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	stale.ReplaceHistory([]types.Message{*types.NewAssistantMessage("a1")})
	require.NoError(t, store.Update(ctx, stale))
	staleLoaded, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, staleLoaded.History, 3, "stale window must still rebuild from canonical")
	require.Equal(t, "u2", staleLoaded.History[len(staleLoaded.History)-1].Content)

	// 正例：压缩替换 + 标记 → 投影必须等于替换本身，不含压缩前的 u1/u2。
	replacement := []types.Message{
		*types.NewUserMessage("Compacted context from earlier turns: summary"),
		*types.NewAssistantMessage("a1"),
	}
	loaded, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	loaded.ReplaceHistory(replacement)
	loaded.MarkHistoryReplaced()
	require.NoError(t, store.Update(ctx, loaded))
	require.False(t, loaded.HistoryReplaced, "replacement flag must be one-shot")

	got, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, got.History, 2, "compaction replacement must not be canonical-rebuilt")
	require.Equal(t, "Compacted context from earlier turns: summary", got.History[0].Content)
	require.Equal(t, "a1", got.History[1].Content)
}
