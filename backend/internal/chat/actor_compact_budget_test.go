package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// TestCompactReplacementTokenLimitFitsSendGate pins the pre-turn/mid-turn
// replacement ceiling added for the 2026-09-28 incident: the replacement must
// fit the enforced gate budget minus the frozen tool surface's share, and an
// unresolvable budget (0, or the schema alone exhausting the gate) must leave
// the adapter's own ceiling in place instead of forcing a degenerate 1-token
// replacement.
func TestCompactReplacementTokenLimitFitsSendGate(t *testing.T) {
	require.Equal(t, 78127, compactReplacementTokenLimit(96000, 17873))
	require.Equal(t, 0, compactReplacementTokenLimit(17873, 17873))
	require.Equal(t, 0, compactReplacementTokenLimit(0, 0))
}

func TestSessionActorCodexPreTurnCompactDenialStopsRun(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, `{"error":{"code":"invalid_request_error","message":"本站不支持上下文压缩，请直接新开一个会话继续"}}`, http.StatusBadRequest)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store := NewInMemoryStorage()
	session := NewSession("compact-denied")
	for i := 0; i < 5; i++ {
		session.AddMessage(*types.NewUserMessage("Question"))
		session.AddMessage(*types.NewAssistantMessage("Answer"))
	}
	require.NoError(t, store.Save(ctx, session))
	provider, err := llm.NewProvider(&llm.ProviderConfig{
		Name: "test", Type: "codex", BaseURL: server.URL, DefaultModel: "m",
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			"m": {MaxContextTokens: 128000, AutoCompactRoundLimit: 3},
		},
	})
	require.NoError(t, err)
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "test", DefaultModel: "m", MaxRetries: 3})
	require.NoError(t, rt.RegisterProvider("test", provider))
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:      agent.NewAgentWithLLM(&agent.Config{Name: "test", Provider: "test", Model: "m"}, nil, rt),
		LLMRuntime: rt, SessionStore: store, StateStore: NewInMemoryRuntimeStore(32),
		LoopConfig: &agent.LoopReActConfig{MaxSteps: 2},
	})
	require.NoError(t, err)
	defer actor.Stop()
	results, err := actor.SubmitBackgroundPromptWithReceipt(ctx, ctx, "continue", nil)
	require.NoError(t, err)
	select {
	case run := <-results:
		require.True(t, llm.IsHistoryRejection(run.Err), "error: %v", run.Err)
		require.NotNil(t, run.Result)
		require.NotNil(t, run.Result.Failure)
		require.Equal(t, "UPSTREAM_COMPACTION_DENIED", run.Result.Failure.ErrorCode)
		require.Zero(t, run.Result.Steps)
		require.EqualValues(t, 1, calls.Load())
		require.Equal(t, ParentTurnPhaseFinalized, actor.State().TurnPhase)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
