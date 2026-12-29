package chatcore

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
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
		require.True(t, snapshots[1].HasBreakdown())
		require.Equal(t, 1, snapshots[2].Count)
		require.Zero(t, snapshots[2].UserRequests)
		require.Equal(t, 1, snapshots[2].AssistantRequests)
		require.Equal(t, 1, snapshots[2].Generation)
		require.Equal(t, "summary", provider.requests[1].Messages[0].Content)
	}
}
