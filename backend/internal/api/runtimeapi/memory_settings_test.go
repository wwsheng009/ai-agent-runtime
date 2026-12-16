package runtimeapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
)

func TestMemorySettingsWorkspaceRoutes(t *testing.T) {
	workspace := t.TempDir()
	handler, router := newMemoryTestRouter(t, workspace)
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Workspace.Root = workspace
	cfg.Memory.Mode = "on"
	cfg.Memory.Generation.Provider = "base-provider"
	cfg.Memory.Generation.Model = "base-model"
	cfg.Memory.Generation.ReasoningEffort = "low"
	cfg.Memory.Dreaming.Model = "base-dream"
	cfg.Memory.Tools.Enabled = false
	cfg.Memory.Tools.AllowForget = true
	handler.SetRuntimeConfig(cfg, "")
	provider := &testLLMProvider{name: "alt", capabilities: map[string]agentconfig.ModelCapabilitySpec{"alt-2": {}}}
	llmRuntime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "alt-default", MaxRetries: 0})
	require.NoError(t, llmRuntime.RegisterProvider("alt", provider))
	require.NoError(t, llmRuntime.RegisterProviderAliases("alt", "alt-default", "alt-2"))
	handler.SetLLMRuntime(llmRuntime)

	query := url.Values{"workspace_path": []string{workspace}, "scope": []string{"workspace"}}
	getReq := httptest.NewRequest(http.MethodGet, "/api/runtime/config/memory?"+query.Encode(), nil)
	getReq.Header.Set("X-Skills-Admin-Token", "memory-admin")
	getRec := httptest.NewRecorder()
	router.ServeHTTP(getRec, getReq)
	require.Equal(t, http.StatusOK, getRec.Code, getRec.Body.String())
	var response memorySettingsResponse
	require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &response))
	require.Equal(t, "workspace", response.Scope)
	require.Equal(t, "base-provider", response.Settings.Generation.Provider)
	require.Equal(t, "base-model", response.Settings.Generation.Model)
	require.Equal(t, "base-dream", response.Settings.Dreaming.Model)
	require.False(t, response.Settings.Tools.Enabled)
	require.Equal(t, filepath.Join(workspace, ".aicli", "runtime.yaml"), response.ConfigPath)
	require.NotEmpty(t, response.Providers)
	require.Contains(t, response.ReasoningEfforts, "low")

	body := []byte(`{
		"tools":{"enabled":true},
		"generation":{"provider":"alt","model":"alt-2","reasoning_effort":"high"},
		"consolidation":{"provider":"alt","model":"","reasoning_effort":"medium"},
		"dreaming":{"model":""},
		"workspace_path":` + quoteJSON(workspace) + `,
		"scope":"workspace"
	}`)
	putReq := httptest.NewRequest(http.MethodPut, "/api/runtime/config/memory", bytes.NewReader(body))
	putReq.Header.Set("Content-Type", "application/json")
	putReq.Header.Set("X-Skills-Admin-Token", "memory-admin")
	putRec := httptest.NewRecorder()
	router.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusOK, putRec.Code, putRec.Body.String())
	var saved memorySettingsResponse
	require.NoError(t, json.Unmarshal(putRec.Body.Bytes(), &saved))
	require.True(t, saved.Updated)
	require.True(t, saved.Changed)
	require.True(t, saved.Settings.Tools.Enabled)
	require.Equal(t, "alt", saved.Settings.Generation.Provider)
	require.Equal(t, "alt-2", saved.Settings.Generation.Model)
	require.Equal(t, "high", saved.Settings.Generation.ReasoningEffort)
	require.Equal(t, "alt", saved.Settings.Consolidation.Provider)
	require.Empty(t, saved.Settings.Consolidation.Model)
	require.Empty(t, saved.Settings.Dreaming.Model)
	require.Equal(t, "base-model", response.Settings.Generation.Model)

	raw, err := os.ReadFile(filepath.Join(workspace, ".aicli", "runtime.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(raw), "provider: alt")
	require.Contains(t, string(raw), "reasoningEffort: high")
	require.Contains(t, string(raw), "model: alt-2")

	// Effective config used for workspace-scoped runtimes reflects the saved
	// workspace route while the process config stays unchanged.
	effective := handler.effectiveRuntimeConfigForWorkspace(workspace)
	require.Equal(t, "alt", effective.Memory.Generation.Provider)
	require.Equal(t, "alt-2", effective.Memory.Generation.Model)
	require.Equal(t, "high", effective.Memory.Generation.ReasoningEffort)
	require.True(t, effective.Memory.Tools.Enabled)
	require.True(t, effective.Memory.Tools.AllowForget, "unrelated memory.tools flags stay untouched")
	require.Equal(t, "base-provider", handler.runtimeConfig.Memory.Generation.Provider)
	require.False(t, handler.runtimeConfig.Memory.Tools.Enabled)

	// Invalid scope/body fields are rejected without writing.
	badReq := httptest.NewRequest(http.MethodPut, "/api/runtime/config/memory",
		bytes.NewReader([]byte(`{"generation":{"provider":"bad\nvalue"},"scope":"workspace","workspace_path":`+quoteJSON(workspace)+`}`)))
	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, badReq)
	require.Equal(t, http.StatusBadRequest, badRec.Code)
}

func quoteJSON(value string) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}
