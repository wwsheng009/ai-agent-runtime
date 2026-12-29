package runtimeserver

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/api/runtimeapi"
)

func TestCodexIdentityConfigRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("providers:\n  default_provider: p\n  items:\n    p:\n      protocol: codex\n      enabled: true\n"), 0600))
	require.Equal(t, runtimeConfigPathHotReload, classifyProviderItemPath("providers.items.p.codex.identity_mode"))
	for _, mode := range []string{"headers", "full", "legacy"} {
		saved, err := agentconfig.UpdateProviderConfig(path, agentconfig.ProviderConfigUpdate{Name: "p", CodexIdentityMode: &mode})
		require.NoError(t, err)
		require.Equal(t, mode, saved.Codex.IdentityMode)
		cfg := &agentconfig.Config{}
		cfg.Providers.Items = map[string]agentconfig.Provider{"p": *saved}
		runtimeProvider := BuildRuntimeProviderConfigs(cfg)["p"]
		require.NotNil(t, runtimeProvider)
		require.Equal(t, "p", runtimeProvider.Name)
		require.Equal(t, mode, runtimeProvider.Codex.IdentityMode)
		service := NewLocalConfigDocumentService(path)
		doc, err := service.LoadDocument()
		require.NoError(t, err)
		root := doc.Parsed.(map[string]any)
		p := root["providers"].(map[string]any)["items"].(map[string]any)["p"].(map[string]any)
		require.Equal(t, mode, p["codex"].(map[string]any)["identity_mode"])
		req := runtimeapi.ConfigDocumentSaveRequest{Mode: "structured", ChangedBy: "workspace_frontend", Parsed: root}
		_, err = service.SaveDocument(req)
		require.NoError(t, err)
		before, err := os.ReadFile(path)
		require.NoError(t, err)
		invalid := "invalid"
		_, err = agentconfig.UpdateProviderConfig(path, agentconfig.ProviderConfigUpdate{Name: "p", CodexIdentityMode: &invalid})
		require.Error(t, err)
		p["codex"] = map[string]any{"identity_mode": invalid}
		_, err = service.SaveDocument(req)
		require.Error(t, err)
		p["codex"] = map[string]any{"identity_mode": "full"}
		p["headers"] = map[string]any{"X-Codex-Turn-Metadata": "static"}
		_, err = service.SaveDocument(req)
		require.ErrorContains(t, err, "x-codex-turn-metadata")
		after, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, before, after)
	}
}
