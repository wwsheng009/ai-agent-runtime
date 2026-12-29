package prompt

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestSessionUserContextProjection(t *testing.T) {
	prefix := SessionUserContext{Workspace: "  instructions  ", Environment: "env\n"}
	// Quoting the entire generated message is still a legitimate request.
	quote := *types.NewUserMessage("instructions\n\nenv")
	history := []types.Message{*types.NewSystemMessage("policy"), *types.NewDeveloperMessage("tools"), quote}
	view := prefix.Inject(history)
	require.Len(t, view, 4)
	require.True(t, IsSessionUserContext(view[2]))
	require.True(t, types.IsRequestScopedContextMessage(view[2]))
	require.Equal(t, quote.Content, view[2].Content)
	require.Equal(t, []types.ContentPart{
		{Type: types.ContentPartText, Text: "instructions"},
		{Type: types.ContentPartText, Text: "env"},
	}, view[2].ContentParts)
	require.Equal(t, quote, view[3])
	require.Equal(t, quote, history[2])
	require.Equal(t, view, prefix.Inject(view))
	require.Equal(t, history, WithoutSessionUserContext(view))
	require.Equal(t, []string{"unknown/system", "unknown/developer", "user/user"}, SummarizeInstructionMessages(view).Layers)
	require.Equal(t, "[unknown/system]\npolicy\n\n[unknown/developer]\ntools\n\n[user/user]\ninstructions\n\nenv",
		RenderInstructionMessagesLayout(view))

	// A fallback must not replace a richer snapshot or preserve stray copies.
	moved := append(append([]types.Message{}, history...), view[2], view[2])
	fallback := SessionUserContext{Environment: "live"}
	require.Equal(t, view, fallback.Inject(moved))
	require.Equal(t, history, WithoutSessionUserContext(moved))
}

func TestSessionUserContextOptionalSections(t *testing.T) {
	history := []types.Message{*types.NewUserMessage("hello")}
	require.Equal(t, history, (SessionUserContext{}).Inject(history))
	require.Equal(t, history, (SessionUserContext{Environment: " \n"}).Inject(history))
	for _, prefix := range []SessionUserContext{{Environment: "context"}, {Workspace: "context"}} {
		view := prefix.Inject(history)
		require.Len(t, view, 2)
		require.Len(t, view[0].ContentParts, 1)
		require.Equal(t, "context", view[0].Content)
		require.Equal(t, history[0], view[1])
	}
}

func TestSessionUserContextHistoryBudget(t *testing.T) {
	prefix := SessionUserContext{Environment: "env"}
	count := func(messages []types.Message) int {
		require.Equal(t, []types.Message{*prefix.Message()}, messages)
		return 8
	}
	require.Equal(t, 92, prefix.HistoryBudget(100, count))
	require.Equal(t, 1, prefix.HistoryBudget(8, count))
	require.Zero(t, prefix.HistoryBudget(0, count))
	require.Equal(t, 100, (SessionUserContext{}).HistoryBudget(100, count))
}
