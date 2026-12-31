package runtimeserver

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/api/runtimeapi"
)

func TestLocalConfigDocumentServiceLoadAndSaveRaw(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	initial := []byte("server:\n  host: 127.0.0.1\nproviders:\n  default_provider: test\n")
	require.NoError(t, os.WriteFile(configPath, initial, 0o644))

	service := NewLocalConfigDocumentService(configPath)
	require.NotNil(t, service)

	document, err := service.LoadDocument()
	require.NoError(t, err)
	require.Equal(t, "yaml", document.Format)
	require.NotEmpty(t, document.Sections)
	require.Equal(t, resolveAbsolutePath(configPath), document.Path)

	updated := "server:\n  host: 0.0.0.0\nproviders:\n  default_provider: updated\n"
	document, err = service.SaveDocument(runtimeapi.ConfigDocumentSaveRequest{
		Raw:  &updated,
		Mode: "raw",
	})
	require.NoError(t, err)

	root, ok := document.Parsed.(map[string]interface{})
	require.True(t, ok)
	server, ok := root["server"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "0.0.0.0", server["host"])

	raw, err := os.ReadFile(configPath)
	require.NoError(t, err)
	require.Contains(t, string(raw), "0.0.0.0")

	backupPath := requireSingleBackupFile(t, configPath)
	backupRaw, err := os.ReadFile(backupPath)
	require.NoError(t, err)
	require.Equal(t, string(initial), string(backupRaw))
}

func TestLocalConfigDocumentServiceSaveStructured(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("server:\n  port: 8101\n"), 0o644))

	service := NewLocalConfigDocumentService(configPath)
	require.NotNil(t, service)

	document, err := service.SaveDocument(runtimeapi.ConfigDocumentSaveRequest{
		Mode: "structured",
		Parsed: map[string]interface{}{
			"server": map[string]interface{}{
				"host": "127.0.0.1",
				"port": 8102,
			},
			"providers": map[string]interface{}{
				"default_provider": "codex_fox",
			},
		},
	})
	require.NoError(t, err)
	require.Contains(t, document.Raw, "codex_fox")
	require.Contains(t, document.Raw, "127.0.0.1")
	require.Equal(t, resolveAbsolutePath(configPath), document.Path)
}

func TestCompactSessionDocumentRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	initial := `providers:
  items:
    test:
      protocol: codex
      model_capabilities:
        sample: {auto_compact_mode: custom, auto_compact_prompt: write, auto_compact_resume_prompt: read}
`
	require.NoError(t, os.WriteFile(path, []byte(initial), 0600))
	service := NewLocalConfigDocumentService(path)
	document, err := service.LoadDocument()
	require.NoError(t, err)
	request := runtimeapi.ConfigDocumentSaveRequest{Mode: "structured", Parsed: document.Parsed}
	saved, err := service.SaveDocument(request)
	require.NoError(t, err)
	require.Contains(t, saved.Raw, "compact_session_version: 1")
	require.Contains(t, saved.Raw, "compact_session_strategy: new_session")
	request.Parsed = saved.Parsed
	provider := configDocumentProviderItems(saved.Parsed.(map[string]any))["test"].(map[string]any)
	card := provider["model_capabilities"].(map[string]any)["sample"].(map[string]any)
	delete(card, "compact_session_strategy")
	sparse, err := service.SaveDocument(request)
	require.NoError(t, err)
	require.Contains(t, sparse.Raw, "compact_session_strategy: new_session")
	request.ChangedBy = "workspace_frontend"
	cleared, err := service.SaveDocument(request)
	require.NoError(t, err)
	require.NotContains(t, cleared.Raw, "compact_session_strategy")
	require.Contains(t, cleared.Raw, "compact_session_version: 1")
	require.Equal(t, runtimeConfigPathHotReload, classifyConfigDocumentPath("providers.items.test.model_capabilities.sample.compact_session_strategy"))
}

func TestLocalConfigDocumentServiceCodexRemoteCompaction(test *testing.T) {
	require.Equal(test, runtimeConfigPathHotReload, classifyConfigDocumentPath("providers.items.test.codex.remote_compaction"))
	path := filepath.Join(test.TempDir(), "config.yaml")
	initial := "providers:\n  default_provider: test\n  items:\n    test:\n      protocol: codex\n      enabled: true\n      codex:\n        supports_websockets: false\n"
	require.NoError(test, os.WriteFile(path, []byte(initial), 0o600))
	service := NewLocalConfigDocumentService(path)
	for _, version := range []string{"v2", "v1", ""} {
		document, err := service.LoadDocument()
		require.NoError(test, err)
		root := document.Parsed.(map[string]any)
		providers := root["providers"].(map[string]any)["items"].(map[string]any)
		codex := providers["test"].(map[string]any)["codex"].(map[string]any)
		if version == "" {
			delete(codex, "remote_compaction")
		} else {
			codex["remote_compaction"] = version
		}
		_, err = service.SaveDocument(runtimeapi.ConfigDocumentSaveRequest{
			Mode: "structured", ChangedBy: "workspace_frontend", Parsed: root,
		})
		require.NoError(test, err)
		reopened, err := NewLocalConfigDocumentService(path).LoadDocument()
		require.NoError(test, err)
		require.Equal(test, root, reopened.Parsed)
		cfg, err := decodeConfigDocumentAgentConfig([]byte(reopened.Raw), "yaml")
		require.NoError(test, err)
		active := BuildRuntimeProviderConfigs(cfg)["test"]
		require.NotNil(test, active)
		require.Equal(test, version, active.Codex.RemoteCompaction)
		require.Equal(test, new(false), active.Codex.SupportsWebsockets)
	}
}

func TestLocalConfigDocumentServiceCodexWebSocket(t *testing.T) {
	for _, field := range []string{"codex.supports_websockets", "codex.websocket.reuse", "model_capabilities.sample.prefer_websockets"} {
		require.Equal(t, runtimeConfigPathHotReload, classifyConfigDocumentPath("providers.items.test."+field))
	}
	for _, preserveOtherFields := range []bool{false, true} {
		name := "transport_only"
		if preserveOtherFields {
			name = "with_other_capabilities"
		}
		t.Run(name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "config.yaml")
			initial := "server:\n  host: 127.0.0.1\nproviders:\n  default_provider: test\n"
			require.NoError(t, os.WriteFile(configPath, []byte(initial), 0o644))
			service := NewLocalConfigDocumentService(configPath)
			provider := map[string]any{"protocol": "codex", "default_model": "sample", "enabled": true}
			root := map[string]any{
				"server": map[string]any{"host": "127.0.0.1"},
				"providers": map[string]any{
					"default_provider": "test", "items": map[string]any{"test": provider},
				},
			}
			model := map[string]any{}
			caps := map[string]any{}
			if preserveOtherFields {
				model["max_tokens"] = 4096
				caps["other"] = map[string]any{"prefer_websockets": false}
			}
			for _, prefer := range []any{true, false, nil, true} {
				if prefer == nil {
					delete(provider, "codex")
				} else {
					provider["codex"] = map[string]any{
						"supports_websockets": prefer,
						"websocket":           map[string]any{"reuse": true, "incremental": false, "startup": "off", "compression": false},
					}
				}
				model["prefer_websockets"] = prefer
				if prefer == nil {
					delete(model, "prefer_websockets")
				}
				caps["sample"] = model
				if len(model) == 0 {
					delete(caps, "sample")
				}
				provider["model_capabilities"] = caps
				if len(caps) == 0 {
					delete(provider, "model_capabilities")
				}
				req := runtimeapi.ConfigDocumentSaveRequest{
					Mode: "structured", ChangedBy: "workspace_frontend", Parsed: root,
				}
				before, err := os.ReadFile(configPath)
				require.NoError(t, err)
				preview, err := service.PreviewDocument(req)
				require.NoError(t, err)
				require.Equal(t, root, preview.Parsed)
				afterPreview, err := os.ReadFile(configPath)
				require.NoError(t, err)
				require.Equal(t, before, afterPreview, "preview must not persist")
				saved, err := service.SaveDocument(req)
				require.NoError(t, err)
				require.Equal(t, root, saved.Parsed)
				reopened, err := NewLocalConfigDocumentService(configPath).LoadDocument()
				require.NoError(t, err)
				require.Equal(t, root, reopened.Parsed, "preference %v must survive reopening", prefer)
				data, err := os.ReadFile(configPath)
				require.NoError(t, err)
				cfg, err := decodeConfigDocumentAgentConfig(data, "yaml")
				require.NoError(t, err)
				active := BuildRuntimeProviderConfigs(cfg)["test"]
				require.NotNil(t, active)
				if prefer == nil {
					require.Nil(t, active.Codex.SupportsWebsockets)
					require.Nil(t, active.Codex.Websocket.Reuse)
					require.Nil(t, active.ModelCapabilities["sample"].PreferWebsockets)
				} else {
					require.Equal(t, prefer, *active.Codex.SupportsWebsockets)
					require.True(t, *active.Codex.Websocket.Reuse)
					require.False(t, *active.Codex.Websocket.Incremental)
					require.Equal(t, prefer, *active.ModelCapabilities["sample"].PreferWebsockets)
				}
			}
		})
	}
}

func TestLocalConfigDocumentServiceSaveStructuredMergesSparseParsedPayload(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	initial := `
server:
  host: 127.0.0.1
providers:
  default_provider: openai
  items:
    openai:
      base_url: https://api.openai.com
`
	require.NoError(t, os.WriteFile(configPath, []byte(initial), 0o644))

	service := NewLocalConfigDocumentService(configPath)
	require.NotNil(t, service)

	document, err := service.SaveDocument(runtimeapi.ConfigDocumentSaveRequest{
		Mode: "structured",
		Parsed: map[string]interface{}{
			"providers": map[string]interface{}{
				"proxy": map[string]interface{}{
					"enabled":  true,
					"http":     "http://127.0.0.1:10810",
					"https":    "http://127.0.0.1:10810",
					"no_proxy": "localhost,127.0.0.1",
				},
			},
		},
	})
	require.NoError(t, err)
	require.Contains(t, document.Raw, "127.0.0.1")
	require.Contains(t, document.Raw, "default_provider: openai")
	require.Contains(t, document.Raw, "items:")
	require.Contains(t, document.Raw, "base_url: https://api.openai.com")
	require.Contains(t, document.Raw, "http://127.0.0.1:10810")
	require.Condition(t, func() bool {
		for _, warning := range document.Warnings {
			if strings.Contains(warning, "structured 保存只包含局部节点") {
				return true
			}
		}
		return false
	})

	raw, err := os.ReadFile(configPath)
	require.NoError(t, err)
	require.Contains(t, string(raw), "default_provider: openai")
	require.Contains(t, string(raw), "base_url: https://api.openai.com")
	require.Contains(t, string(raw), "http://127.0.0.1:10810")
}

func TestLocalConfigDocumentServicePreviewDoesNotPersist(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	initial := "server:\n  host: 127.0.0.1\n"
	require.NoError(t, os.WriteFile(configPath, []byte(initial), 0o644))

	service := NewLocalConfigDocumentService(configPath)
	require.NotNil(t, service)

	preview, err := service.PreviewDocument(runtimeapi.ConfigDocumentSaveRequest{
		Raw:  ptrToString("server:\n  host: 0.0.0.0\n"),
		Mode: "raw",
	})
	require.NoError(t, err)
	require.Contains(t, preview.Raw, "0.0.0.0")

	raw, err := os.ReadFile(configPath)
	require.NoError(t, err)
	require.Equal(t, initial, string(raw))
	matches, err := filepath.Glob(configPath + ".*.bak")
	require.NoError(t, err)
	require.Empty(t, matches)
}

func TestLocalConfigDocumentServiceRejectsInvalidTeamRouting(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	initial := "aicli:\n  teams:\n    routing:\n      enabled: false\n"
	require.NoError(t, os.WriteFile(configPath, []byte(initial), 0o644))
	service := NewLocalConfigDocumentService(configPath)
	require.NotNil(t, service)

	invalid := "aicli:\n  teams:\n    routing:\n      enabled: true\n      default_difficulty: impossible\n"
	_, err := service.PreviewDocument(runtimeapi.ConfigDocumentSaveRequest{
		Raw:  &invalid,
		Mode: "raw",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "aicli.teams.routing.default_difficulty")

	raw, readErr := os.ReadFile(configPath)
	require.NoError(t, readErr)
	require.Equal(t, initial, string(raw))
}

func TestLocalConfigDocumentServiceIgnoresSnapshotFile(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("server:\n  host: base.local\n"), 0o644))

	snapshotPath := filepath.Join(filepath.Dir(configPath), "config.runtime.snapshot.yaml")
	require.NoError(t, os.WriteFile(snapshotPath, []byte("server:\n  host: snapshot.local\n"), 0o644))

	service := NewLocalConfigDocumentService(configPath)
	require.NotNil(t, service)

	document, err := service.LoadDocument()
	require.NoError(t, err)
	require.Equal(t, resolveAbsolutePath(configPath), document.Path)
	require.Contains(t, document.Raw, "base.local")
	require.NotContains(t, document.Raw, "snapshot.local")
}

func ptrToString(value string) *string {
	return &value
}

func requireSingleBackupFile(t *testing.T, configPath string) string {
	t.Helper()
	matches, err := filepath.Glob(configPath + ".*.bak")
	require.NoError(t, err)
	require.NotEmpty(t, matches)
	sort.Strings(matches)
	return matches[len(matches)-1]
}

func TestLoadEffectiveConfigDocumentExpandsEnvVars(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	initial := []byte("circuit_breaker:\n  failure_threshold: ${CB_FAILURE_THRESHOLD:-3}\n  failure_rate: ${CB_FAILURE_RATE:-0.5}\n")
	require.NoError(t, os.WriteFile(configPath, initial, 0o644))

	document, err := loadEffectiveConfigDocument(configPath, "", "yaml")
	require.NoError(t, err)

	// Raw should retain the original template syntax
	require.Contains(t, string(document.Raw), "${CB_FAILURE_THRESHOLD:-3}")
	require.Contains(t, string(document.Raw), "${CB_FAILURE_RATE:-0.5}")

	// Parsed should have expanded values
	root, ok := document.Parsed.(map[string]interface{})
	require.True(t, ok)
	circuitBreaker, ok := root["circuit_breaker"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, int(3), circuitBreaker["failure_threshold"])
	require.Equal(t, float64(0.5), circuitBreaker["failure_rate"])
}
