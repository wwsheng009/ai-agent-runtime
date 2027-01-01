package chat

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestRequestProgressSQLiteResumeRollbackAndClear(t *testing.T) {
	store := newTestSQLiteSessionStorage(t, nil)
	ctx := context.Background()
	s := NewSession("user")
	s.ReplaceHistory([]types.Message{*types.NewUserMessage("one prompt")})
	progress := s.RequestProgress().Record("a/b", "c")
	progress = progress.With(progress.Get("a", "b/c").Next(historyguard.RequestFromUser).Next(historyguard.RequestFromAssistant))
	progress.JobOutputs = historyguard.JobOutputProgress{TurnID: "turn", Jobs: map[string]historyguard.JobOutputReceipt{
		"job_1": {Offset: 14, TerminalStatus: "completed", ExitCode: new(7)},
	}}
	s.SetContext(historyguard.RequestProgressKey, progress)
	require.NoError(t, store.Save(ctx, s))
	loaded, err := store.Load(ctx, s.ID)
	require.NoError(t, err)
	require.Equal(t, progress, loaded.RequestProgress())
	require.True(t, loaded.RequestProgress().Get("a", "b/c").HasBreakdown())
	require.False(t, loaded.RequestProgress().Get("a/b", "c").HasBreakdown())
	window := []types.Message{{Role: "user", Metadata: types.Metadata{"context_stage": "compaction"}}}
	rollback := loaded.ApplyCompactHistory(window)
	require.Zero(t, loaded.RequestProgress().Get("a", "b/c").Count)
	require.Empty(t, loaded.RequestProgress().Models)
	rollback()
	require.Equal(t, progress, loaded.RequestProgress())
	loaded.ApplyCompactHistory(window)
	require.NoError(t, store.Update(ctx, loaded))
	resumed, err := store.Load(ctx, s.ID)
	require.NoError(t, err)
	require.Equal(t, progress.JobOutputs, resumed.RequestProgress().JobOutputs)
	require.Equal(t, 1, resumed.RequestProgress().Get("a", "b/c").Generation)
	require.Zero(t, resumed.RequestProgress().Get("a", "b/c").Count)
	item := resumed.RequestProgress().Get("a", "b/c")
	require.True(t, item.HasBreakdown())
	require.Equal(t, 1, item.Next(historyguard.RequestFromAssistant).AssistantRequests)
	require.Zero(t, resumed.RequestProgress().Get("a/b", "c").Count)
	require.Equal(t, resumed.RequestProgress(), resumed.RequestProgress().With(progress.Get("a/b", "c")))
	fork := resumed.CloneWithoutHistory()
	fork.ID = "child"
	require.Empty(t, fork.RequestProgress().Models)
	require.Empty(t, fork.RequestProgress().JobOutputs)
	resumed.ClearHistory()
	require.Empty(t, resumed.RequestProgress().Models)
	require.Empty(t, resumed.RequestProgress().JobOutputs)
	require.Equal(t, 2, resumed.RequestProgress().WindowID)
}

func TestRequestProgressSQLiteBackfillKeepsOwnerRevision(t *testing.T) {
	store := newTestSQLiteSessionStorage(t, nil)
	ctx := t.Context()
	session := NewSession("user")
	session.AddMessage(*types.NewUserMessage("question"))
	base := session.RequestProgress()
	count := base.Get("p", "m").Next(historyguard.RequestFromUser)
	count.Sent = historyguard.SentWindow{Known: true, Users: 1}
	session.SetContext(historyguard.RequestProgressKey, base.With(count))
	require.NoError(t, store.Save(ctx, session))
	owner, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	metadata, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	count.UserRequests = 0
	count.Sent.Codex = historyguard.CodexInput{Items: 1, Users: 1}
	metadata.SetContext(historyguard.RequestProgressKey, base.With(count))
	require.NoError(t, store.Update(ctx, metadata))
	restored, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	got := restored.RequestProgress().Get("p", "m")
	require.Equal(t, 1, got.UserRequests)
	require.Equal(t, count.Sent, got.Sent)
	require.Equal(t, owner.RequestProgress().Revision, restored.RequestProgress().Revision)
	next := owner.DirectReplySnapshot("p", "m", owner.GetMessages(), *types.NewAssistantMessage("answer"))
	require.NoError(t, store.Update(ctx, next))
	require.Equal(t, 2, next.RequestProgress().Get("p", "m").Count)
	require.Zero(t, next.RequestProgress().Get("p", "m").Sent.Codex)
}

func TestRequestProgressSQLiteRejectsStaleCandidateAndClearReplay(t *testing.T) {
	ctx := t.Context()
	store := newTestSQLiteSessionStorage(t, nil)
	s := NewSession("user")
	s.AddMessage(*types.NewUserMessage("first"))
	s.SetContext(historyguard.RequestProgressKey, s.RequestProgress().Record("a", "m").Record("b", "m"))
	require.NoError(t, store.Save(ctx, s))
	old := s.Clone()
	candidate := s.Clone()
	candidate.ApplyCompactHistory([]types.Message{{Role: "user", Content: "checkpoint", Metadata: types.Metadata{"context_stage": "compaction"}}})
	s.AddMessage(*types.NewAssistantMessage("concurrent append"))
	require.NoError(t, store.Update(ctx, s))
	// The source check precedes the replacement-specific count check.
	require.ErrorContains(t, store.Update(ctx, candidate), "stale session source")
	loaded, err := store.Load(ctx, s.ID)
	require.NoError(t, err)
	require.Len(t, loaded.GetMessages(), 2)
	require.Equal(t, "concurrent append", loaded.LastMessage().Content)
	require.Equal(t, s.RequestProgress(), loaded.RequestProgress())
	require.Zero(t, RequestSession(ctx, loaded).Epoch)

	require.NoError(t, store.ClearMessages(ctx, s.ID))
	require.ErrorContains(t, store.Update(ctx, old), "stale")
	cleared, err := store.Load(ctx, s.ID)
	require.NoError(t, err)
	require.Empty(t, cleared.GetMessages())
	require.Equal(t, 1, cleared.RequestProgress().WindowID)
	require.Equal(t, 1, RequestSession(ctx, cleared).Epoch)
	require.Empty(t, cleared.RequestProgress().Models)
}

func TestRequestProgressSQLiteInputReceipts(t *testing.T) {
	store := newTestSQLiteSessionStorage(t, nil)
	ctx := t.Context()
	s := NewSession("user")
	s.AddMessage(*types.NewUserMessage("old question"))
	s.AddMessage(*types.NewAssistantMessage("old answer"))
	for range 3 {
		s.AddMessage(*types.NewUserMessage("same text"))
	}
	require.NoError(t, store.Save(ctx, s))
	load := func() *Session {
		got, err := store.Load(ctx, s.ID)
		require.NoError(t, err)
		return got
	}
	before := load()
	inputs := s.GetMessages()[2:]
	p := s.RequestProgress().AdmitInputs(inputs...)
	require.Len(t, p.Inputs, 3)
	s.SetContext(historyguard.RequestProgressKey, p)
	require.NoError(t, store.Update(ctx, s))
	// The row count and request revision did not change on admission.
	before.ApplyCompactHistory([]types.Message{*types.NewAssistantMessage("stale")})
	require.ErrorContains(t, store.Update(ctx, before), "stale session source")
	resumed := load()
	require.Equal(t, p, resumed.RequestProgress())
	summary := types.NewUserMessage("summary")
	summary.Metadata.Set(types.MetadataKeyContextStage, "compaction")
	undo := resumed.ApplyCompactHistory([]types.Message{*summary})
	require.ErrorContains(t, store.Update(ctx, resumed), "pending input missing")
	undo()
	require.Equal(t, p, resumed.RequestProgress())

	// A partial send consumes two distinct IDs in a single user request.
	stale := resumed.Clone()
	next := resumed.DirectReplySnapshot("A", "m", inputs[:2], *types.NewAssistantMessage("reply"))
	require.NoError(t, store.Update(ctx, next))
	require.NoError(t, store.Update(ctx, stale))
	resumed = load()
	got := resumed.RequestProgress()
	require.Equal(t, 1, got.Get("A", "m").UserRequests)
	require.False(t, got.Inputs.Pending(inputs[0]))
	require.False(t, got.Inputs.Pending(inputs[1]))
	require.True(t, got.Inputs.Pending(inputs[2]))
	require.True(t, p.Inputs.Pending(inputs[0]), "published snapshot was mutated")

	resumed.ApplyCompactHistory([]types.Message{*summary, inputs[1], inputs[2], *resumed.LastMessage()})
	rearmed := resumed.Clone()
	invalid := rearmed.RequestProgress()
	invalid.Inputs = historyguard.InputConsumption{types.MessageID(inputs[1]): false, types.MessageID(inputs[2]): false}
	rearmed.SetContext(historyguard.RequestProgressKey, invalid)
	require.ErrorContains(t, store.Update(ctx, rearmed), "cannot rearm consumed input")
	require.NoError(t, store.Update(ctx, resumed))
	resumed = load()
	got = resumed.RequestProgress()
	require.Empty(t, got.Models)
	require.Len(t, got.Inputs, 2)
	require.True(t, got.Inputs.Pending(inputs[2]))
	require.Empty(t, resumed.CloneForAgentFork().RequestProgress().Inputs)
	require.NoError(t, store.Update(ctx, resumed.DirectReplySnapshot("B", "m", resumed.GetMessages(), *types.NewAssistantMessage("ok"))))
	resumed = load()
	require.Equal(t, 1, resumed.RequestProgress().Get("B", "m").UserRequests)
	require.NoError(t, store.Update(ctx, resumed.DirectReplySnapshot("A", "m", resumed.GetMessages(), *types.NewAssistantMessage("done"))))
	resumed = load()
	require.Equal(t, 1, resumed.RequestProgress().Get("A", "m").AssistantRequests)
	require.NoError(t, store.ClearMessages(ctx, s.ID))
	require.Empty(t, load().RequestProgress().Inputs)
}

func TestRequestProgressSQLiteRejectsEditedPendingBatch(t *testing.T) {
	ctx := t.Context()
	store := newTestSQLiteSessionStorage(t, nil)
	s := NewSession("user")
	s.AddMessage(*types.NewAssistantMessage("earlier"))
	image := types.NewUserMessage("same")
	image.Metadata[types.MetadataKeyInputImages] = []map[string]any{{"path": "original.png"}}
	s.AddMessage(*image)
	s.AddMessage(*types.NewUserMessage("same"))
	s.SetContext(historyguard.RequestProgressKey, s.RequestProgress().AdmitInputs(s.GetMessages()[1:]...))
	summary := types.NewUserMessage("summary")
	summary.Metadata.Set(types.MetadataKeyContextStage, "compaction")
	candidate := func() *Session {
		next := s.Clone()
		next.ApplyCompactHistory(append([]types.Message{*summary}, next.GetMessages()[1:]...))
		return next
	}

	// A post-preflight edit must not slip through the first Save either.
	edited := candidate()
	edited.History[1].Content = "changed"
	require.ErrorContains(t, store.Save(ctx, edited), "pending input changed")
	require.NoError(t, store.Save(ctx, s))
	swapped := candidate()
	swapped.History[1], swapped.History[2] = swapped.History[2], swapped.History[1]
	require.ErrorContains(t, store.Update(ctx, swapped), "pending input changed")
	dropped := candidate()
	delete(dropped.History[1].Metadata, types.MetadataKeyInputImages)
	require.ErrorContains(t, store.Update(ctx, dropped), "pending input changed")
	loaded, err := store.Load(ctx, s.ID)
	require.NoError(t, err)
	require.Equal(t, s.RequestProgress(), loaded.RequestProgress())
	require.Equal(t, "earlier", loaded.History[0].Content)
	unchanged := candidate()
	unchanged.History[1].Metadata[types.MetadataKeyInputImages] = []any{map[string]any{"path": "original.png"}}
	require.NoError(t, store.Update(ctx, unchanged))
}

func TestRequestProgressDurableHistoryFence(t *testing.T) {
	ctx := t.Context()
	store := newTestSQLiteSessionStorage(t, nil)
	s := NewSession("user")
	s.AddMessage(*types.NewUserMessage("before clear"))
	require.NoError(t, store.Save(ctx, s))
	stale := s.Clone()
	candidate := s.Clone()
	candidate.AddMessage(*types.NewAssistantMessage("uncommitted"))
	candidate.ApplyCompactHistory([]types.Message{*types.NewSystemMessage("summary")})
	require.NoError(t, store.AddMessage(ctx, s.ID, *types.NewUserMessage("concurrent")))
	require.ErrorContains(t, store.Update(ctx, candidate), "stale")
	require.Equal(t, []string{"user:before clear", "user:concurrent"}, rawCanonicalContents(t, store, s.ID))

	require.NoError(t, store.ClearMessages(ctx, s.ID))
	require.NoError(t, store.AddMessage(ctx, s.ID, *types.NewUserMessage("after clear")))
	stale.AddMessage(*types.NewAssistantMessage("late reply"))
	require.ErrorContains(t, store.Save(ctx, stale), "stale")
	require.Equal(t, []string{"user:after clear"}, rawCanonicalContents(t, store, s.ID))
}

func TestRequestProgressFailedPromptIsNotARewind(t *testing.T) {
	ctx := t.Context()
	store := newTestSQLiteSessionStorage(t, nil)
	s := NewSession("user")
	s.AddMessage(*types.NewUserMessage("question"))
	s.AddMessage(*types.NewAssistantMessage("answer"))
	s.AddMessage(*types.NewUserMessage("failed"))
	s.AddMessage(*types.NewUserMessage("failed"))
	batch := s.GetMessages()[2:]
	ids := []string{types.MessageID(batch[0]), types.MessageID(batch[1])}
	p := s.RequestProgress().Record("a", "m").Record("a", "m")
	s.SetContext(historyguard.RequestProgressKey, p.AdmitInputs(batch...))
	require.NoError(t, store.Save(ctx, s))
	late := s.Clone()
	a := &SessionActor{id: s.ID, sessionStore: store}
	require.NoError(t, a.rollbackLastUserPrompt(ctx, s, ids[:1]))
	require.Len(t, s.GetMessages(), 4)
	require.NoError(t, a.rollbackLastUserPrompt(ctx, s, ids))
	got, err := store.Load(ctx, s.ID)
	require.NoError(t, err)
	require.Equal(t, p, got.RequestProgress())
	require.Equal(t, 1, RequestSession(ctx, got).Epoch)
	require.Equal(t, "answer", got.LastMessage().Content)
	require.ErrorContains(t, store.Update(ctx, late), "stale")
	require.Equal(t, []string{"user:question", "assistant:answer"}, rawCanonicalContents(t, store, s.ID))
	require.NoError(t, a.applyConversationPrefix(ctx, 1))
	got, err = store.Load(ctx, s.ID)
	require.NoError(t, err)
	require.Equal(t, 2, RequestSession(ctx, got).Epoch)
	require.Equal(t, 1, got.RequestProgress().WindowID)
	require.Empty(t, got.RequestProgress().Models)
}
