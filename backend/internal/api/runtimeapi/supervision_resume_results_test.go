package runtimeapi

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

func apiResumePromptFixture() *supervision.ResumeContext {
	return &supervision.ResumeContext{
		TurnID:             "turn-prompt",
		ParentSessionID:    "sess-prompt",
		RootScopeID:        "sess-prompt",
		EpisodeID:          "ep-prompt",
		SettlementIdentity: "sess-prompt|turn-prompt|ep-prompt|1",
		ParkedAt:           time.Now().UTC(),
		TotalCount:         1,
		Terminal:           true,
		Obligations: []supervision.ObligationRef{
			{ID: "batch-prompt", Kind: "batch", Terminal: true, State: supervision.ObligationStateCompleted},
		},
	}
}

// TestAPISupervisionResumePromptRequiresCompleteIdentity pins the receipt gate:
// a resume without the exact park identity or a fully terminal cohort must not
// be reported as results-ready, because that would close the durable
// results-consumed gate on an unverified projection.
func TestAPISupervisionResumePromptRequiresCompleteIdentity(t *testing.T) {
	h := &Handler{}
	ctx := context.Background()

	prompt, ready := h.apiSupervisionResumePrompt(ctx, "sess-prompt", apiResumePromptFixture())
	require.True(t, ready)
	require.NotEmpty(t, prompt)

	t.Run("missing settlement identity", func(t *testing.T) {
		resume := apiResumePromptFixture()
		resume.SettlementIdentity = ""
		_, ready := h.apiSupervisionResumePrompt(ctx, "sess-prompt", resume)
		require.False(t, ready)
	})

	t.Run("wrong parent session", func(t *testing.T) {
		resume := apiResumePromptFixture()
		resume.ParentSessionID = "sess-other"
		_, ready := h.apiSupervisionResumePrompt(ctx, "sess-prompt", resume)
		require.False(t, ready)
	})

	t.Run("non-terminal cohort row", func(t *testing.T) {
		resume := apiResumePromptFixture()
		resume.Obligations[0].Terminal = false
		_, ready := h.apiSupervisionResumePrompt(ctx, "sess-prompt", resume)
		require.False(t, ready)
	})

	t.Run("truncated projection", func(t *testing.T) {
		resume := apiResumePromptFixture()
		resume.Truncated = true
		_, ready := h.apiSupervisionResumePrompt(ctx, "sess-prompt", resume)
		require.False(t, ready)
	})
}
