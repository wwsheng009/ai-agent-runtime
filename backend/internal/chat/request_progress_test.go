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
	s.SetContext(historyguard.RequestProgressKey, progress)
	require.NoError(t, store.Save(ctx, s))
	loaded, err := store.Load(ctx, s.ID)
	require.NoError(t, err)
	require.Equal(t, progress, loaded.RequestProgress())
	require.True(t, loaded.RequestProgress().Get("a", "b/c").HasBreakdown())
	require.False(t, loaded.RequestProgress().Get("a/b", "c").HasBreakdown())
	rollback := loaded.ResetRequestProgress("a", "b/c")
	require.Zero(t, loaded.RequestProgress().Get("a", "b/c").Count)
	require.True(t, loaded.RequestProgress().Get("a", "b/c").HasBreakdown())
	rollback()
	require.Equal(t, progress, loaded.RequestProgress())
	loaded.ResetRequestProgress("a", "b/c")
	require.NoError(t, store.Update(ctx, loaded))
	resumed, err := store.Load(ctx, s.ID)
	require.NoError(t, err)
	require.Equal(t, 1, resumed.RequestProgress().Get("a", "b/c").Generation)
	require.Zero(t, resumed.RequestProgress().Get("a", "b/c").Count)
	require.Equal(t, 1, resumed.RequestProgress().Get("a/b", "c").Count)
	fork := resumed.CloneWithoutHistory()
	fork.ID = "child"
	require.Empty(t, fork.RequestProgress().Models)
	resumed.ClearHistory()
	require.Empty(t, resumed.RequestProgress().Models)
}
