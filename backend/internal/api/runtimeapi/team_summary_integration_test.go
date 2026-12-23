package runtimeapi

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type summaryCaptureProvider struct {
	teamRouteBridgeProvider
	metas []*team.RunMeta
}

func (p *summaryCaptureProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	meta, _ := team.GetRunMeta(ctx)
	p.metas = append(p.metas, meta)
	p.requests = append(p.requests, req)
	return &llm.LLMResponse{Content: p.content, Model: req.Model}, nil
}

func TestAPITeamSummaryBusyLeadUsesIsolatedActor(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "summary.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	manager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	t.Cleanup(manager.Stop)
	lead, err := manager.Create(ctx, "lead-owner")
	require.NoError(t, err)
	lead.SetContext(sessionmeta.ProviderName, "summary-provider")
	lead.SetContext(sessionmeta.Model, "summary-model")
	lead.SetContext(sessionmeta.ReasoningEffort, "high")
	require.NoError(t, manager.Update(ctx, lead))
	teamID, err := store.CreateRun(ctx, team.RunRecord{LeadSessionID: lead.ID, Status: team.RunStatusDone})
	require.NoError(t, err)

	busy := newSessionAgentBlockingProvider("blocking-provider")
	capture := &summaryCaptureProvider{teamRouteBridgeProvider: teamRouteBridgeProvider{
		name: "summary-provider", content: "Summary from the lead route.",
	}}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: busy.Name(), DefaultModel: "blocking-model"})
	require.NoError(t, runtime.RegisterProvider(busy.Name(), busy))
	require.NoError(t, runtime.RegisterProvider(capture.Name(), capture))
	h := NewHandler(skill.NewRegistry(nil), nil, nil)
	h.SetSessionManager(manager)
	h.SetLLMRuntime(runtime)
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Agent.DefaultProvider, cfg.Agent.DefaultModel = busy.Name(), "blocking-model"
	h.SetRuntimeConfig(cfg, "")
	hub := h.getSessionHub()
	t.Cleanup(hub.StopAll)
	defer busy.releaseCall()
	client := &sessionActorClient{handler: h, hub: hub, store: store}
	planner := &team.LeadPlanner{Store: store, Sessions: client}
	done := make(chan error, 1)
	go func() {
		_, err := client.submitPrompt(ctx, lead.ID, "ordinary lead turn", nil, chat.SubmitPromptOption{
			RouteOverride: &chat.RunRouteOverride{Provider: busy.Name(), Model: "blocking-model"},
		})
		done <- err
	}()
	select {
	case <-busy.entered:
	case err := <-done:
		t.Fatalf("lead returned before entering the blocking provider: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	summary, err := planner.FinalSummaryDetailed(ctx, teamID)
	require.NoError(t, err)
	require.False(t, summary.UsedFallback, "%+v", summary)
	require.Equal(t, capture.content, summary.Summary)
	require.Len(t, capture.requests, 1)
	require.Equal(t, "summary-model", capture.requests[0].Model)
	require.Equal(t, "high", capture.requests[0].ReasoningEffort)
	require.Equal(t, []string{lead.ID}, hub.ActiveSessionIDs(10))
	sessions, err := manager.List(ctx, lead.UserID)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.Equal(t, lead.ID, sessions[0].ID)
	busy.releaseCall()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// The same constraints apply to the original actor when idle, but end at
	// the turn boundary. Neither synthesis may activate a worker tool surface.
	summary, err = planner.FinalSummaryDetailed(ctx, teamID)
	require.NoError(t, err)
	require.False(t, summary.UsedFallback, "%+v", summary)
	require.Len(t, capture.requests, 2)
	for i, req := range capture.requests {
		require.Equal(t, true, req.Metadata[llm.MetadataKeyDisableTools])
		require.Equal(t, "none", req.Metadata["tool_choice"])
		require.NotNil(t, capture.metas[i])
		require.Nil(t, capture.metas[i].Team)
		require.Equal(t, "default", capture.metas[i].PermissionMode)
	}
	_, err = client.SubmitPrompt(ctx, lead.ID, "ordinary follow-up", nil)
	require.NoError(t, err)
	require.Len(t, capture.requests, 3)
	require.NotEqual(t, true, capture.requests[2].Metadata[llm.MetadataKeyDisableTools])
}
