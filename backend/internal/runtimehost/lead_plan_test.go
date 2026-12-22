package runtimehost

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func newLeadPlanTestAdapter(t *testing.T, provider llm.Provider) *LLMLeadPlanSession {
	t.Helper()
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: provider.Name(), DefaultModel: "lead-plan-model", MaxRetries: 0,
	})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	return NewLLMLeadPlanSession(runtime)
}

func leadPlanTestRequest() team.LeadPlanSessionRequest {
	return team.LeadPlanSessionRequest{
		Adapter:   team.LeadPlanAdapterLLM,
		RequestID: "lead-plan-request-1",
		Prompt:    "Plan the supplied goal.",
		Provider:  "composer-test-provider",
		Model:     "lead-plan-model",
		Boundary: team.LeadPlanSessionBoundary{
			PermissionMode: team.LeadPlanSessionPermissionModeNone,
		},
		Provenance: team.LeadPlanProvenance{
			RequestID:            "lead-plan-request-1",
			Adapter:              team.LeadPlanAdapterLLM,
			Provider:             "composer-test-provider",
			Model:                "lead-plan-model",
			BaseRunVersion:       2,
			BaseSnapshotChecksum: "snapshot-checksum-2",
		},
	}
}

func TestLLMLeadPlanSessionIsToolFreeAndReturnsProvenance(t *testing.T) {
	provider := &composerStubProvider{response: &llm.LLMResponse{
		Content: `{"schema_version":1,"plan_config":{"tasks":[]}}`,
	}}
	adapter := newLeadPlanTestAdapter(t, provider)
	request := leadPlanTestRequest()
	response, err := adapter.Generate(context.Background(), request)
	require.NoError(t, err)
	require.NotNil(t, response)
	require.Equal(t, request.Provenance, response.Provenance)
	require.Contains(t, response.Text, "plan_config")

	requests := provider.capturedRequests()
	require.Len(t, requests, 1)
	require.Empty(t, requests[0].Tools)
	require.True(t, requests[0].Stream)
	require.Equal(t, leadPlanMaxOutputTokens, requests[0].MaxTokens)
	require.Len(t, requests[0].Messages, 2)
	require.Equal(t, request.Prompt, requests[0].Messages[1].Content)
	require.Contains(t, requests[0].Messages[0].Content, "do not attempt to call tools")
}

func TestLLMLeadPlanSessionRejectsExecutionCapabilitiesBeforeCallingProvider(t *testing.T) {
	provider := &composerStubProvider{response: &llm.LLMResponse{Content: "{}"}}
	adapter := newLeadPlanTestAdapter(t, provider)
	request := leadPlanTestRequest()
	request.Boundary.ToolsEnabled = true
	request.Boundary.CanStartRun = true
	response, err := adapter.Generate(context.Background(), request)
	require.Nil(t, response)
	require.ErrorIs(t, err, team.ErrLeadPlanSessionContractInvalid)
	require.Empty(t, provider.capturedRequests())
}
