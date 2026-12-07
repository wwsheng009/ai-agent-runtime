package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func promptTestResume(obligations []ObligationRef) *ResumeContext {
	return &ResumeContext{
		TurnID:             "turn-prompt",
		ParentSessionID:    "sess-prompt",
		RootScopeID:        "sess-prompt",
		EpisodeID:          "ep-prompt",
		SettlementIdentity: "turn-prompt:ep-prompt:1",
		ParkedAt:           time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC),
		Epoch:              0,
		TotalCount:         len(obligations),
		Terminal:           true,
		Obligations:        obligations,
	}
}

func TestBuildAgentSessionResumePrompt(t *testing.T) {
	ctx := context.Background()
	batchResume := promptTestResume([]ObligationRef{
		{ID: "batch-1", Kind: "batch", Terminal: true, State: ObligationStateCompleted},
	})
	called := 0
	_, ready := BuildAgentSessionResumePrompt(ctx, "sess-prompt", batchResume, func(context.Context, string, *ResumeContext) ([]AgentSessionResumeResult, bool) {
		called++
		return nil, false
	})
	require.True(t, ready, "a batch-only terminal cohort is already inlined")
	require.Zero(t, called, "the child result reader must not run for a batch-only cohort")

	childResume := promptTestResume([]ObligationRef{
		{ID: "agent_session:c1", Kind: "agent_session", Terminal: true, State: ObligationStateCompleted},
	})
	_, ready = BuildAgentSessionResumePrompt(ctx, "sess-prompt", childResume, func(context.Context, string, *ResumeContext) ([]AgentSessionResumeResult, bool) {
		return nil, false
	})
	require.False(t, ready, "an unmaterialized child cohort must not close the gate")

	childResume = promptTestResume([]ObligationRef{
		{ID: "agent_session:c1", Kind: "agent_session", Terminal: true, State: ObligationStateCompleted},
	})
	prompt, ready := BuildAgentSessionResumePrompt(ctx, "sess-prompt", childResume, func(context.Context, string, *ResumeContext) ([]AgentSessionResumeResult, bool) {
		return []AgentSessionResumeResult{{SessionID: "c1", Status: "completed"}}, true
	})
	require.True(t, ready)
	require.NotEmpty(t, prompt)
	require.Len(t, childResume.AgentSessionResults, 1)
	require.True(t, childResume.HasRenderableAgentSessionResults())

	mixed := promptTestResume([]ObligationRef{
		{ID: "batch-1", Kind: "batch", Terminal: true, State: ObligationStateCompleted},
		{ID: "agent_session:c1", Kind: "agent_session", Terminal: true, State: ObligationStateCompleted},
	})
	_, ready = BuildAgentSessionResumePrompt(ctx, "sess-prompt", mixed, func(context.Context, string, *ResumeContext) ([]AgentSessionResumeResult, bool) {
		return []AgentSessionResumeResult{{SessionID: "c1", Status: "completed"}}, true
	})
	require.True(t, ready, "a mixed batch + child cohort is ready once the child packet is attached")
	require.Len(t, mixed.AgentSessionResults, 1)

	stale := promptTestResume([]ObligationRef{
		{ID: "agent_session:c1", Kind: "agent_session", Terminal: true, State: ObligationStateCompleted},
	})
	stale.SettlementIdentity = ""
	_, ready = BuildAgentSessionResumePrompt(ctx, "sess-prompt", stale, func(context.Context, string, *ResumeContext) ([]AgentSessionResumeResult, bool) {
		return []AgentSessionResumeResult{{SessionID: "c1", Status: "completed"}}, true
	})
	require.False(t, ready, "a resume without the exact park identity must not close the gate")
}
