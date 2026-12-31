package chatcore

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/prompt"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestRequestProgressToolLoop(t *testing.T) {
	for _, fail := range []bool{false, true} {
		provider := &fakeProviderTurnExecutor{responses: []*ProviderTurnResponse{
			{Message: &types.Message{Role: "assistant", ToolCalls: []types.ToolCall{
				{ID: "a", Name: "read"}, {ID: "b", Name: "read"},
			}}},
			{Message: types.NewAssistantMessage("done")},
		}}
		var snapshots []historyguard.RequestCount
		errCompact := errors.New("compact failed")
		_, err := ExecuteToolLoop(context.Background(), ToolLoopRequest{
			Provider: provider, ResolvedProvider: "p", ResolvedModel: "m",
			Prompt:                              "read both",
			ToolExecutor:                        &fakeToolExecutor{results: map[string]ToolResult{"read": {Content: "ok"}}},
			ModelCapabilityAutoCompactRoundMode: "request", ModelCapabilityAutoCompactRoundLimit: 1,
			OnRequestProgress: func(p historyguard.RequestProgress) {
				snapshots = append(snapshots, p.Get("p", "m"))
			},
			HistoryCompactor: func(_ context.Context, history []types.Message) ([]types.Message, bool, error) {
				require.Len(t, history, 4)
				if fail {
					return nil, false, errCompact
				}
				return []types.Message{*types.NewUserMessage("summary")}, true, nil
			},
		})
		if fail {
			require.ErrorIs(t, err, errCompact)
			require.Len(t, snapshots, 1)
			require.Equal(t, 1, snapshots[0].Count)
			continue
		}
		require.NoError(t, err)
		require.Len(t, snapshots, 3)
		require.Equal(t, 1, snapshots[0].Count)
		require.Equal(t, 1, snapshots[0].UserRequests)
		require.Zero(t, snapshots[1].Count)
		require.Zero(t, snapshots[1].UserRequests)
		require.Zero(t, snapshots[1].AssistantRequests)
		require.Equal(t, 1, snapshots[2].Count)
		require.Zero(t, snapshots[2].UserRequests)
		require.Equal(t, 1, snapshots[2].AssistantRequests)
		require.True(t, snapshots[2].HasBreakdown())
		require.Equal(t, 1, snapshots[2].Generation)
		require.Equal(t, "summary", provider.requests[1].Messages[0].Content)
	}
}

func TestRequestProgressTurnLimitAtParallelToolBoundary(t *testing.T) {
	history := []types.Message{*types.NewUserMessage("one"), *types.NewUserMessage("two")}
	for range 76 {
		history = append(history, *types.NewAssistantMessage("progress"))
	}
	provider := &fakeProviderTurnExecutor{responses: []*ProviderTurnResponse{
		{Message: &types.Message{Role: "assistant", ToolCalls: []types.ToolCall{
			{ID: "left", Name: "read"}, {ID: "right", Name: "read"},
		}}},
		{Message: types.NewAssistantMessage("done")},
	}}
	tools := &fakeToolExecutor{results: map[string]ToolResult{"read": {Content: "ok"}}}
	var progress historyguard.RequestProgress
	commits := 0
	prefix := prompt.SessionUserContext{Workspace: "rules", Environment: "env"}
	out, err := ExecuteToolLoop(t.Context(), ToolLoopRequest{
		History: history, Prompt: "three", Provider: provider, ToolExecutor: tools,
		UserContext: prefix, ResolvedProvider: "p", ResolvedModel: "m", ModelCapabilityAutoCompactRoundLimit: 81,
		OnRequestProgress: func(p historyguard.RequestProgress) { progress = p },
		HistoryCompactor: func(ctx context.Context, h []types.Message) ([]types.Message, bool, error) {
			require.Equal(t, "user_turn_limit", HistoryCompactionReason(ctx))
			require.Len(t, provider.requests, 1)
			require.Len(t, tools.calls, 2)
			require.Len(t, h, 82)
			require.Equal(t, "left", h[80].ToolCallID)
			require.Equal(t, "right", h[81].ToolCallID)
			w := historyguard.IndexWindow(h)
			require.Equal(t, 3, w.Users)
			require.Equal(t, 77, w.Assistants)
			next := append([]types.Message{{Role: "user", Content: "summary", Metadata: types.Metadata{"context_stage": "compaction"}}}, h[79:]...)
			require.True(t, StageHistoryCommit(ctx, func(context.Context) (historyguard.RequestProgress, error) {
				commits++
				return progress.Replaced(next), nil
			}))
			return next, true, nil
		},
	})
	require.NoError(t, err)
	require.Equal(t, 1, commits)
	require.Len(t, provider.requests, 2)
	require.Equal(t, 1, progress.WindowID)
	require.Equal(t, 1, progress.RetainedTurns)
	item := progress.Get("p", "m")
	require.Equal(t, 1, item.AssistantRequests)
	require.Zero(t, item.UserRequests)
	// Last send: prefix + summary + the assistant's parallel tool request.
	// The final reply exists in the transcript but has not yet been sent.
	w := historyguard.IndexWindow(prefix.Inject(out.History))
	require.Equal(t, 2, w.Users)
	require.Equal(t, 2, w.Assistants)
	require.Equal(t, historyguard.SentWindow{Users: 2, Assistants: 1, ModelOutputs: 1, Known: true}, item.Sent)
	require.Equal(t, 3, historyguard.SelectProgress(item, "turn", 81).Total)
}
