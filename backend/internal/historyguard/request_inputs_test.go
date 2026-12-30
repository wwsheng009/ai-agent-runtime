package historyguard

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestRequestBindingFreezesOnlyAdmittedInputs(t *testing.T) {
	rows := []types.Message{
		*types.NewUserMessage("same"), *types.NewUserMessage("same"),
		{Role: "user", Metadata: types.Metadata{"system_reminder": true}},
		*types.NewUserMessage("same"), *types.NewAssistantMessage("assistant"),
	}
	types.EnsureHistoryMessageIdentities(rows)
	p := RequestProgress{SessionID: "s"}.AdmitInputs(rows[1], rows[2], rows[4])
	require.Len(t, p.Inputs, 1)
	require.Equal(t, RequestFromAssistant, p.BindRequest("p", "m", rows[:1]).Source())
	b := p.BindRequest("p", "m", rows)
	require.Equal(t, RequestFromUser, b.Source())
	p = p.AdmitInputs(rows[3])
	next := p.CommitRequest(b)
	require.True(t, next.Inputs.Pending(rows[3]))
	require.True(t, p.Inputs.Pending(rows[1]))
	require.Equal(t, 1, next.Get("p", "m").UserRequests)
	require.Equal(t, next, next.CommitRequest(b))
	require.Equal(t, next, next.AdmitInputs(rows[1]))
	require.Equal(t, RequestFromAssistant, next.BindRequest("other", "m", rows[:3]).Source())
	window := next.Replaced(rows)
	require.Equal(t, window, window.CommitRequest(b))
	require.Equal(t, window, window.Merge(p))
	require.Equal(t, next, p.Merge(next))
	require.Equal(t, next, next.Merge(p))
}

func TestWindowProjectedUsersAndCompactionWatermark(t *testing.T) {
	history := []types.Message{
		{Role: "user", Content: "summary", Metadata: types.Metadata{"context_stage": "compaction"}},
		*types.NewUserMessage("question"),
	}
	types.EnsureHistoryMessageIdentities(history)
	progress := RequestProgress{SessionID: "s"}.Replaced(history)
	item := progress.Get("p", "m")
	require.Equal(t, 1, progress.RetainedTurns)

	prefix := types.NewUserMessage("rules")
	types.MarkRequestScopedContext(prefix, types.ContextStageSessionUser)
	view := append([]types.Message{*prefix}, history...)
	require.Equal(t, 3, IndexWindow(view).WithSessionUserContext().Users)
	require.False(t, progress.LimitReached(view, item, "turn", 3), "reinjecting context is not a new submission")
	view = append(view, history[1], *types.NewToolMessage("call", "result"))
	require.Equal(t, 3, IndexWindow(view).Users, "replay and tool results must not advance the window")
	require.False(t, progress.LimitReached(view, item, "turn", 3))
	view = append(view, *types.NewAssistantMessage("done"))
	require.True(t, progress.LimitReached(view, item, "turn", 4))
	require.False(t, progress.LimitReached(view, item, "turn", 5))
	require.False(t, progress.LimitReached(view, item, "request", 1))
}

func TestPendingReplacementRequiresOrderedIdenticalInputs(t *testing.T) {
	rows := []types.Message{*types.NewUserMessage("a"), *types.NewUserMessage("a")}
	rows[0].ContentParts = []types.ContentPart{{Type: types.ContentPartImage, ImageURL: "image"}}
	types.EnsureHistoryMessageIdentities(rows)
	c := RequestProgress{}.AdmitInputs(rows...).Inputs
	require.NoError(t, c.ValidateReplacement(rows, rows))
	edited := rows[0].Clone()
	edited.ContentParts[0].ImageURL = "other"
	for _, candidate := range [][]types.Message{
		rows[1:], {rows[0], rows[0], rows[1]}, {rows[1], rows[0]}, {*edited, rows[1]},
	} {
		require.Error(t, c.ValidateReplacement(rows, candidate))
	}
}
