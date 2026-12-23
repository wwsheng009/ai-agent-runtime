package bootstrap

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/profileinput"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type bootstrapResourceManager struct{}

func (r *bootstrapResourceManager) SelectResource(retryInfo llm.RetryInfo) (*llm.SelectedResource, error) {
	return &llm.SelectedResource{
		Provider: &llm.ProviderResource{Name: "gateway", Type: "openai", BaseURL: "http://127.0.0.1"},
	}, nil
}

func (r *bootstrapResourceManager) RecordResult(selected *llm.SelectedResource, success bool, err error, statusCode int, latencyMs int64) {
}

type bootstrapMCPManager struct{}

func (m *bootstrapMCPManager) FindTool(toolName string) (skill.ToolInfo, error) {
	return skill.ToolInfo{Name: toolName, Description: toolName, MCPName: "test-mcp", Enabled: true}, nil
}

func (m *bootstrapMCPManager) CallTool(ctx interface{}, mcpName, toolName string, args map[string]interface{}) (interface{}, error) {
	return fmt.Sprintf("%s", toolName), nil
}

func (m *bootstrapMCPManager) ListTools() []skill.ToolInfo {
	return []skill.ToolInfo{{Name: "echo_tool", Description: "echo", MCPName: "test-mcp", Enabled: true}}
}

// bootstrapMissingToolMCPManager 暴露指定工具集：未列出的工具一律
// FindTool 失败，用于模拟当前工具面未注册某工具（如未启用 images provider）。
type bootstrapMissingToolMCPManager struct {
	bootstrapMCPManager
	available map[string]struct{}
}

func newBootstrapMissingToolMCPManager(available ...string) *bootstrapMissingToolMCPManager {
	tools := make(map[string]struct{}, len(available))
	for _, name := range available {
		tools[name] = struct{}{}
	}
	return &bootstrapMissingToolMCPManager{available: tools}
}

func (m *bootstrapMissingToolMCPManager) FindTool(toolName string) (skill.ToolInfo, error) {
	if _, ok := m.available[toolName]; !ok {
		return skill.ToolInfo{}, fmt.Errorf("tool not found: %s", toolName)
	}
	return skill.ToolInfo{Name: toolName, Description: toolName, MCPName: "test-mcp", Enabled: true}, nil
}

type bootstrapTarget struct {
	runtimeSet   bool
	sessionSet   bool
	hotSet       bool
	embeddingSet bool
}

func (t *bootstrapTarget) SetLLMRuntime(runtime *llm.LLMRuntime) { t.runtimeSet = runtime != nil }
func (t *bootstrapTarget) SetSessionManager(manager *chat.SessionManager) {
	t.sessionSet = manager != nil
}
func (t *bootstrapTarget) SetHotReload(hotReload *skill.HotReload) { t.hotSet = hotReload != nil }
func (t *bootstrapTarget) SetEmbeddingRouter(router *skill.SemanticEmbeddingRouter) {
	t.embeddingSet = router != nil
}

func TestManager_NewManager_WiresRuntimeComponents(t *testing.T) {
	mcpManager := &bootstrapMCPManager{}
	skillDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "skill.yaml"), []byte(`name: bootstrap-skill
description: bootstrap test
version: 1.0.0
triggers:
  - type: keyword
    values: ["boot"]
    weight: 1
tools: ["echo_tool"]
`), 0o644))

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Agent.DefaultModel = "gpt-4o"
	cfg.Agent.Timeout = 12 * time.Second
	cfg.HotReload.Enabled = true
	cfg.HotReload.DebounceDelay = 50 * time.Millisecond

	manager, err := NewManager(&Options{
		Config:          cfg,
		SkillDir:        skillDir,
		MCPManager:      mcpManager,
		ResourceManager: &bootstrapResourceManager{},
	})
	require.NoError(t, err)
	require.NoError(t, manager.Validate())
	t.Cleanup(func() { _ = manager.Stop() })

	assert.Equal(t, 1, manager.Registry().Count())
	assert.NotNil(t, manager.HotReload())
	assert.NotNil(t, manager.SessionManager())
	assert.NotNil(t, manager.EmbeddingRouter())
	assert.Equal(t, skillDir, manager.Loader().GetSkillDir())

	provider, err := manager.LLMRuntime().GetProvider("gateway")
	require.NoError(t, err)
	_, ok := provider.(*llm.GatewayClient)
	assert.True(t, ok)

	stats := manager.HotReload().GetStats()
	assert.Equal(t, true, stats["watching"])
	assert.Equal(t, 1, stats["skillCount"])

	target := &bootstrapTarget{}
	manager.ApplyToSkillsHandler(target)
	assert.True(t, target.runtimeSet)
	assert.True(t, target.sessionSet)
	assert.True(t, target.hotSet)
	assert.True(t, target.embeddingSet)

	stopErr := manager.Stop()
	require.NoError(t, stopErr)
	assert.Equal(t, false, manager.HotReload().GetStats()["watching"])
}

func TestManager_NewManager_RegistersConfiguredProvidersAndAliases(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"real-model","choices":[{"index":0,"message":{"role":"assistant","content":"hello from bootstrap provider"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`))
	}))
	defer upstream.Close()

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Agent.DefaultModel = "real-model"
	cfg.HotReload.Enabled = false

	manager, err := NewManager(&Options{
		Config: cfg,
		ProviderConfigs: map[string]*llm.ProviderConfig{
			"openai-test": {
				Type:            "openai",
				BaseURL:         upstream.URL,
				DefaultModel:    "real-model",
				SupportedModels: []string{"real-model"},
				Timeout:         2 * time.Second,
			},
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	provider, err := manager.LLMRuntime().GetProvider("real-model")
	require.NoError(t, err)
	require.NotNil(t, provider)

	resp, err := manager.LLMRuntime().Call(context.Background(), &llm.LLMRequest{
		Model: "real-model",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	require.NoError(t, err)
	assert.Equal(t, "hello from bootstrap provider", resp.Content)
}

func TestManager_NewManager_WiresDefaultProvider(t *testing.T) {
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Agent.DefaultProvider = "openai-test"
	cfg.Agent.DefaultModel = "real-model"
	cfg.HotReload.Enabled = false

	manager, err := NewManager(&Options{
		Config: cfg,
		ProviderConfigs: map[string]*llm.ProviderConfig{
			"openai-test": {
				Type:            "openai",
				BaseURL:         "http://127.0.0.1",
				DefaultModel:    "real-model",
				SupportedModels: []string{"real-model"},
				Timeout:         2 * time.Second,
			},
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	assert.Equal(t, "openai-test", manager.LLMRuntime().DefaultProvider())
	assert.Equal(t, "real-model", manager.LLMRuntime().DefaultModel())
}

func TestManager_SetRuntimeDefaultsHotSwapsLiveRuntime(t *testing.T) {
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = false

	manager, err := NewManager(&Options{
		Config: cfg,
		ProviderConfigs: map[string]*llm.ProviderConfig{
			"alpha": {
				Type:            "openai",
				BaseURL:         "http://127.0.0.1",
				DefaultModel:    "alpha-model",
				SupportedModels: []string{"alpha-model"},
				Timeout:         2 * time.Second,
			},
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	// 热重载 providers.default_provider 后，live runtime 的默认值立即变化（无需重启）。
	require.NoError(t, manager.SetDefaultProvider("alpha"))
	require.NoError(t, manager.SetDefaultModel("alpha-model"))
	assert.Equal(t, "alpha", manager.LLMRuntime().DefaultProvider())
	assert.Equal(t, "alpha-model", manager.LLMRuntime().DefaultModel())
}

func TestManager_NewManager_WiresRuntimeRetryConfigFromProviderConfig(t *testing.T) {
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Agent.DefaultProvider = "openai-test"
	cfg.Agent.DefaultModel = "real-model"
	cfg.HotReload.Enabled = false

	manager, err := NewManager(&Options{
		Config: cfg,
		ProviderConfigs: map[string]*llm.ProviderConfig{
			"openai-test": {
				Type:         "openai",
				BaseURL:      "http://127.0.0.1",
				DefaultModel: "real-model",
				MaxRetries:   6,
				RetryTuning: llm.RetryTuning{
					BaseDelay:  150 * time.Millisecond,
					MaxDelay:   2 * time.Second,
					Multiplier: 1.7,
				},
				RetryRules: []llm.RetryRule{
					{
						Name:       "http_5xx_retry",
						Enabled:    true,
						MaxRetries: 4,
						StatusCode: llm.RetryStatusCodeMatcher{Range: "500-504"},
					},
				},
			},
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	maxRetries, tuning, rules := manager.LLMRuntime().RetryConfigSnapshot()
	assert.Equal(t, 6, maxRetries)
	assert.Equal(t, 150*time.Millisecond, tuning.BaseDelay)
	assert.Equal(t, 2*time.Second, tuning.MaxDelay)
	assert.Equal(t, 1.7, tuning.Multiplier)
	require.Len(t, rules, 1)
	assert.Equal(t, "http_5xx_retry", rules[0].Name)
	assert.Equal(t, 4, rules[0].MaxRetries)
	assert.Equal(t, "500-504", rules[0].StatusCode.Range)
}

func TestRuntimeRetryConfigDefaultsToUnlimited(t *testing.T) {
	maxRetries, tuning, rules := runtimeRetryConfigFromProviderConfigs(nil)
	require.Equal(t, -1, maxRetries)
	require.Equal(t, llm.RetryTuning{}, tuning)
	require.Empty(t, rules)

	maxRetries, _, _ = runtimeRetryConfigFromProviderConfigs(map[string]*llm.ProviderConfig{
		"default": {},
	})
	require.Equal(t, -1, maxRetries)
}

func TestManager_ReloadProviderConfigsReplacesRuntimeProviders(t *testing.T) {
	firstUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"model-v1","choices":[{"index":0,"message":{"role":"assistant","content":"hello from v1"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`))
	}))
	defer firstUpstream.Close()

	secondUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"model-v2","choices":[{"index":0,"message":{"role":"assistant","content":"hello from v2"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`))
	}))
	defer secondUpstream.Close()

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Agent.DefaultModel = "model-v1"
	cfg.HotReload.Enabled = false

	manager, err := NewManager(&Options{
		Config: cfg,
		ProviderConfigs: map[string]*llm.ProviderConfig{
			"openai-test": {
				Type:            "openai",
				BaseURL:         firstUpstream.URL,
				DefaultModel:    "model-v1",
				SupportedModels: []string{"model-v1"},
				Timeout:         2 * time.Second,
			},
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	require.NoError(t, manager.ReloadProviderConfigs(map[string]*llm.ProviderConfig{
		"openai-test": {
			Type:            "openai",
			BaseURL:         secondUpstream.URL,
			DefaultModel:    "model-v2",
			SupportedModels: []string{"model-v2"},
			Timeout:         2 * time.Second,
		},
	}))

	resp, err := manager.LLMRuntime().Call(context.Background(), &llm.LLMRequest{
		Model: "model-v2",
		Messages: []types.Message{{
			Role:    "user",
			Content: "hello",
		}},
	})
	require.NoError(t, err)
	assert.Equal(t, "hello from v2", resp.Content)

	_, err = manager.LLMRuntime().GetProvider("model-v1")
	require.Error(t, err)
}

func TestManager_ReloadProviderConfigsUpdatesRuntimeRetryConfig(t *testing.T) {
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Agent.DefaultProvider = "openai-test"
	cfg.Agent.DefaultModel = "model-v1"
	cfg.HotReload.Enabled = false

	manager, err := NewManager(&Options{
		Config: cfg,
		ProviderConfigs: map[string]*llm.ProviderConfig{
			"openai-test": {
				Type:         "openai",
				BaseURL:      "http://127.0.0.1",
				DefaultModel: "model-v1",
				MaxRetries:   1,
			},
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	require.NoError(t, manager.ReloadProviderConfigs(map[string]*llm.ProviderConfig{
		"openai-test": {
			Type:         "openai",
			BaseURL:      "http://127.0.0.1",
			DefaultModel: "model-v2",
			MaxRetries:   5,
			RetryTuning: llm.RetryTuning{
				BaseDelay: 250 * time.Millisecond,
			},
			RetryRules: []llm.RetryRule{
				{
					Name:       "rate_limit_retry",
					Enabled:    true,
					MaxRetries: 8,
					Keyword: llm.RetryKeywordMatcher{
						Values: []string{"rate limit"},
					},
				},
			},
		},
	}))

	maxRetries, tuning, rules := manager.LLMRuntime().RetryConfigSnapshot()
	assert.Equal(t, 5, maxRetries)
	assert.Equal(t, 250*time.Millisecond, tuning.BaseDelay)
	require.Len(t, rules, 1)
	assert.Equal(t, "rate_limit_retry", rules[0].Name)
	assert.Equal(t, 8, rules[0].MaxRetries)
	assert.Equal(t, []string{"rate limit"}, rules[0].Keyword.Values)
}

func TestManager_NewManager_BuildsLocalEmbeddingRouter(t *testing.T) {
	mcpManager := &bootstrapMCPManager{}
	skillDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "skill.yaml"), []byte(`name: embedding-skill
description: search customer orders in sap
version: 1.0.0
triggers:
  - type: embedding
    weight: 1
tools: ["echo_tool"]
`), 0o644))

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = false
	cfg.Router.EnableEmbedding = true
	cfg.Embedding.Enabled = true

	manager, err := NewManager(&Options{
		Config:     cfg,
		SkillDir:   skillDir,
		MCPManager: mcpManager,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	require.NotNil(t, manager.EmbeddingRouter())
	results, err := manager.EmbeddingRouter().Route(context.Background(), "search customer orders in sap")
	require.NoError(t, err)
	require.NotEmpty(t, results)
	assert.Equal(t, "embedding-skill", results[0].Skill.Name)
	assert.Equal(t, "embedding", results[0].MatchedBy)
}

func TestManager_NewManager_LoadsMultipleSkillDirs(t *testing.T) {
	mcpManager := &bootstrapMCPManager{}
	systemDir := t.TempDir()
	extraDir := t.TempDir()

	require.NoError(t, os.WriteFile(filepath.Join(systemDir, "system.yaml"), []byte(`name: system-skill
description: system
version: 1.0.0
triggers:
  - type: keyword
    values: ["system"]
    weight: 1
tools: ["echo_tool"]
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(extraDir, "extra.yaml"), []byte(`name: extra-skill
description: extra
version: 1.0.0
triggers:
  - type: keyword
    values: ["extra"]
    weight: 1
tools: ["echo_tool"]
`), 0o644))

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = false

	manager, err := NewManager(&Options{
		Config:     cfg,
		SkillDir:   systemDir,
		SkillDirs:  []string{extraDir},
		MCPManager: mcpManager,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	assert.Equal(t, 2, manager.Registry().Count())
	assert.Equal(t, []string{systemDir, extraDir}, manager.Loader().GetSkillDirs())
	assert.Equal(t, []string{systemDir, extraDir}, manager.SkillDirs())

	systemSkill, ok := manager.Registry().Get("system-skill")
	require.True(t, ok)
	require.NotNil(t, systemSkill.Source)
	assert.Equal(t, skill.SkillSourceLayerSystem, systemSkill.Source.Layer)
	assert.Equal(t, systemDir, systemSkill.Source.Dir)

	extraSkill, ok := manager.Registry().Get("extra-skill")
	require.True(t, ok)
	require.NotNil(t, extraSkill.Source)
	assert.Equal(t, skill.SkillSourceLayerExternal, extraSkill.Source.Layer)
	assert.Equal(t, extraDir, extraSkill.Source.Dir)
}

func TestManager_NewManager_AutoLoadsCodexSkillMdOnStartup(t *testing.T) {
	mcpManager := &bootstrapMCPManager{}
	skillDir := t.TempDir()
	codexSkillDir := filepath.Join(skillDir, "codex-auto-skill")
	metadataDir := filepath.Join(codexSkillDir, "agents")

	require.NoError(t, os.MkdirAll(metadataDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(codexSkillDir, "SKILL.md"), []byte(`---
name: codex-auto-skill
description: codex auto load test
metadata:
  short-description: auto load summary
---
You are an auto-loaded Codex skill.
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(metadataDir, "openai.yaml"), []byte(`interface:
  display_name: Codex Auto Skill
  default_prompt: Use the Codex auto skill.
`), 0o644))

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = false

	manager, err := NewManager(&Options{
		Config:     cfg,
		SkillDir:   skillDir,
		MCPManager: mcpManager,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	assert.Nil(t, manager.HotReload())
	assert.Equal(t, 1, manager.Registry().Count())

	loadedSkill, ok := manager.Registry().Get("codex-auto-skill")
	require.True(t, ok)
	require.NotNil(t, loadedSkill)
	require.NotNil(t, loadedSkill.Source)
	assert.Equal(t, skill.SkillSourceFormatCodex, loadedSkill.Source.Format)
	assert.Equal(t, filepath.Join(codexSkillDir, "SKILL.md"), loadedSkill.Source.Path)
	assert.Equal(t, filepath.Join(codexSkillDir, "agents", "openai.yaml"), loadedSkill.Source.MetadataPath)
	assert.Equal(t, "You are an auto-loaded Codex skill.", strings.TrimSpace(loadedSkill.SystemPrompt))
	assert.Equal(t, "auto load summary", loadedSkill.ShortDescription)
	assert.Equal(t, "Codex Auto Skill", loadedSkill.Codex.Interface.DisplayName)
}

func TestManager_NewManager_PersistsSessionsWhenSessionsDirConfigured(t *testing.T) {
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = false
	cfg.Sessions.Dir = t.TempDir()

	firstManager, err := NewManager(&Options{
		Config: cfg,
	})
	require.NoError(t, err)

	ctx := context.Background()
	session, err := firstManager.SessionManager().CreateSession(ctx, "persist-user")
	require.NoError(t, err)
	require.NoError(t, firstManager.SessionManager().AddMessage(ctx, session.ID, *types.NewUserMessage("persist me")))
	require.NoError(t, firstManager.Stop())

	secondManager, err := NewManager(&Options{
		Config: cfg,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = secondManager.Stop() })

	restored, err := secondManager.SessionManager().GetSession(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, session.ID, restored.ID)
	require.Len(t, restored.History, 1)
	require.Equal(t, "persist me", restored.History[0].Content)
}

func TestManager_NewManager_PrefersFirstSkillDirOnDuplicateNames(t *testing.T) {
	mcpManager := &bootstrapMCPManager{}
	systemDir := t.TempDir()
	extraDir := t.TempDir()

	require.NoError(t, os.WriteFile(filepath.Join(systemDir, "duplicate.yaml"), []byte(`name: duplicate-skill
description: system duplicate
version: 1.0.0
triggers:
  - type: keyword
    values: ["system"]
    weight: 1
tools: ["echo_tool"]
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(extraDir, "duplicate.yaml"), []byte(`name: duplicate-skill
description: external duplicate
version: 1.0.0
triggers:
  - type: keyword
    values: ["external"]
    weight: 1
tools: ["echo_tool"]
`), 0o644))

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = false

	manager, err := NewManager(&Options{
		Config:     cfg,
		SkillDir:   systemDir,
		SkillDirs:  []string{extraDir},
		MCPManager: mcpManager,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	assert.Equal(t, 1, manager.Registry().Count())
	loadedSkill, ok := manager.Registry().Get("duplicate-skill")
	require.True(t, ok)
	assert.Equal(t, "system duplicate", loadedSkill.Description)
	assert.Equal(t, skill.SkillSourceLayerSystem, loadedSkill.Source.Layer)
}

// SK-6：disabled_skills 走 loader 过滤器权威点时，禁用与解禁都必须立即生效
// （热重载不能出现"假开关"：只挡新注册、不撤销已注册）。
func TestManager_ApplySkillNameFilter_DisableAndRestore(t *testing.T) {
	mcpManager := &bootstrapMCPManager{}
	skillDir := t.TempDir()
	writeSkillYAML := func(fileName, name, description string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(skillDir, fileName), []byte(fmt.Sprintf(`name: %s
description: %s
version: 1.0.0
triggers:
  - type: keyword
    values: ["%s"]
    weight: 1
tools: ["echo_tool"]
`, name, description, name)), 0o644))
	}
	writeSkillYAML("alpha.yaml", "alpha-skill", "alpha")
	writeSkillYAML("beta.yaml", "beta-skill", "beta")

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = false
	manager, err := NewManager(&Options{
		Config:     cfg,
		SkillDir:   skillDir,
		MCPManager: mcpManager,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	require.True(t, registryHas(manager, "alpha-skill"))
	require.True(t, registryHas(manager, "beta-skill"))

	require.NoError(t, manager.ApplySkillNameFilter(
		profileinput.WithDisabledSkills(nil, []string{" ALPHA-SKILL "}),
	))
	assert.False(t, registryHas(manager, "alpha-skill"), "disabled skill must be unregistered")
	assert.True(t, registryHas(manager, "beta-skill"), "other skills must stay registered")

	require.NoError(t, manager.ApplySkillNameFilter(nil))
	assert.True(t, registryHas(manager, "alpha-skill"), "clearing the filter must restore the skill")
}

// 回归（2026-10-14 itsm 实例）：热加载接管的目录（启动后动态出现、经
// WatchRoots 接管）必须参与 ApplySkillNameFilter 的重扫面；修复前按启动
// 快照 m.skillDirs 重扫，每次过滤/热刷新都会把动态目录的技能静默清掉
// （/skills reload 与热事件刷新都表现为"技能不生效"）。
func TestManager_ApplySkillNameFilter_RescansAdoptedHotReloadRoots(t *testing.T) {
	mcpManager := &bootstrapMCPManager{}
	seedDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(seedDir, "seed-skill"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(seedDir, "seed-skill", "SKILL.md"),
		[]byte("---\nname: seed-skill\ndescription: seed\n---\n\nbody\n"), 0o644))

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = true
	manager, err := NewManager(&Options{
		Config:     cfg,
		SkillDir:   seedDir,
		MCPManager: mcpManager,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })
	require.True(t, registryHas(manager, "seed-skill"))

	// 启动后才出现的第二个根，由热加载接管（不进启动快照 m.skillDirs）。
	lateDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(lateDir, "late-skill"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(lateDir, "late-skill", "SKILL.md"),
		[]byte("---\nname: late-skill\ndescription: late\n---\n\nbody\n"), 0o644))
	require.NotNil(t, manager.HotReload())
	manager.HotReload().WatchRoots([]string{lateDir})
	require.Contains(t, manager.HotReload().SkillDirs(), lateDir)

	// 应用（无限制的）过滤器会触发整表重扫：动态接管的根不能被丢掉。
	require.NoError(t, manager.ApplySkillNameFilter(nil))
	assert.True(t, registryHas(manager, "seed-skill"), "启动快照根必须保留")
	assert.True(t, registryHas(manager, "late-skill"), "热加载接管的根不得在重扫时被丢弃")

	// 过滤器语义保持：禁用名单对两个根都生效。
	require.NoError(t, manager.ApplySkillNameFilter(
		profileinput.WithDisabledSkills(nil, []string{"late-skill"}),
	))
	assert.False(t, registryHas(manager, "late-skill"), "disabled skill must be unregistered")
	assert.True(t, registryHas(manager, "seed-skill"), "other skills must stay registered")
}

// 回归（2026-10-14 itsm 实例，删除链路）：动态接管的根被删除后，过滤器重扫
// 必须跳过死路径而不是整体失败——否则删除技能不会从列表消失、刷新链路被
// 一个死目录卡死（live：删除后目录面板 count 停留在旧值）。
func TestManager_ApplySkillNameFilter_SkipsMissingAdoptedRoots(t *testing.T) {
	mcpManager := &bootstrapMCPManager{}
	seedDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(seedDir, "seed-skill"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(seedDir, "seed-skill", "SKILL.md"),
		[]byte("---\nname: seed-skill\ndescription: seed\n---\n\nbody\n"), 0o644))

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = true
	manager, err := NewManager(&Options{
		Config:     cfg,
		SkillDir:   seedDir,
		MCPManager: mcpManager,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	lateDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(lateDir, "late-skill"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(lateDir, "late-skill", "SKILL.md"),
		[]byte("---\nname: late-skill\ndescription: late\n---\n\nbody\n"), 0o644))
	require.NotNil(t, manager.HotReload())
	manager.HotReload().WatchRoots([]string{lateDir})
	require.NoError(t, manager.HotReload().Reload())
	require.True(t, registryHas(manager, "late-skill"))

	// 删除动态目录后再触发过滤重扫：死路径不得让整体失败，
	// 其余根的技能保持注册，被删目录的技能不得复活。
	require.NoError(t, os.RemoveAll(lateDir))
	require.NoError(t, manager.ApplySkillNameFilter(nil),
		"a deleted adopted root must not abort the filter rescan")
	require.True(t, registryHas(manager, "seed-skill"), "seed root must stay registered")
	require.False(t, registryHas(manager, "late-skill"), "skill under the deleted root must be gone")
}

func registryHas(manager *Manager, name string) bool {
	if manager == nil || manager.Registry() == nil {
		return false
	}
	_, ok := manager.Registry().Get(name)
	return ok
}

func TestManager_NewManager_TeamStorePathIsLazyUntilFirstUse(t *testing.T) {
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = false
	path := filepath.Join(t.TempDir(), "team_store.sqlite")
	cfg.Team.StorePath = path

	manager, err := NewManager(&Options{Config: cfg})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	store, ok := manager.TeamStore().(*team.SQLiteStore)
	require.True(t, ok)
	require.False(t, store.Opened())
	_, err = os.Stat(path)
	require.True(t, os.IsNotExist(err), "bootstrap must not create team_store.sqlite early")

	teamID, err := store.CreateRun(context.Background(), team.RunRecord{ID: "bootstrap-lazy"})
	require.NoError(t, err)
	require.Equal(t, "bootstrap-lazy", teamID)
	require.True(t, store.Opened())
	_, err = os.Stat(path)
	require.NoError(t, err)
}

func TestManager_NewManager_DiscoverOnlyRegistersPromptLazyStubs(t *testing.T) {
	mcpManager := &bootstrapMCPManager{}
	skillDir := t.TempDir()

	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "skill.yaml"), []byte(`name: lazy-bootstrap-skill
description: lazy bootstrap test
version: 1.0.0
triggers:
  - type: keyword
    values: ["lazy"]
    weight: 1
tools: ["echo_tool"]
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "prompt.md"), []byte("You are lazily discovered."), 0o644))

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = true
	cfg.Router.EnableEmbedding = true
	cfg.Embedding.Enabled = true

	manager, err := NewManager(&Options{
		Config:       cfg,
		SkillDir:     skillDir,
		DiscoverOnly: true,
		MCPManager:   mcpManager,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	assert.Nil(t, manager.HotReload())
	item, ok := manager.Registry().Get("lazy-bootstrap-skill")
	require.True(t, ok)
	require.NotNil(t, item)
	assert.Equal(t, "", item.SystemPrompt)
	assert.Equal(t, "", item.UserPrompt)
	require.NotNil(t, item.Source)
	assert.Equal(t, filepath.Join(skillDir, "prompt.md"), item.Source.PromptPath)
	require.NotNil(t, manager.EmbeddingRouter())
}

func TestManager_NewManager_CreatesMissingSkillDir(t *testing.T) {
	mcpManager := &bootstrapMCPManager{}
	missingDir := filepath.Join(t.TempDir(), "does-not-exist", "skills")

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = false

	manager, err := NewManager(&Options{
		Config:          cfg,
		SkillDir:        missingDir,
		MCPManager:      mcpManager,
		ResourceManager: &bootstrapResourceManager{},
	})
	require.NoError(t, err)
	require.NoError(t, manager.Validate())
	t.Cleanup(func() { _ = manager.Stop() })

	info, err := os.Stat(missingDir)
	require.NoError(t, err)
	require.True(t, info.IsDir())
	assert.Equal(t, 0, manager.Registry().Count())
	assert.Equal(t, missingDir, manager.SkillDir())
}

func TestManager_NewManager_AbsolutizesRelativeSkillDir(t *testing.T) {
	mcpManager := &bootstrapMCPManager{}
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = false

	// 相对路径会在测试包目录下创建 .agents/skills；仅当测试前不存在时，
	// 测试结束后才清理，避免误删仓库/机器上已有的 .agents 目录。
	relativeDir := filepath.Join(".agents", "skills")
	_, preExistsErr := os.Stat(relativeDir)
	t.Cleanup(func() {
		if os.IsNotExist(preExistsErr) {
			_ = os.RemoveAll(filepath.Join(".agents"))
		}
	})

	manager, err := NewManager(&Options{
		Config:          cfg,
		SkillDir:        "./.agents/skills",
		MCPManager:      mcpManager,
		ResourceManager: &bootstrapResourceManager{},
	})
	require.NoError(t, err)
	require.NoError(t, manager.Validate())
	t.Cleanup(func() { _ = manager.Stop() })

	absDir, err := filepath.Abs("./.agents/skills")
	require.NoError(t, err)
	info, err := os.Stat(absDir)
	require.NoError(t, err)
	require.True(t, info.IsDir())
	assert.Equal(t, absDir, manager.SkillDir())
}

// DiscoverOnly 只代表“只发现、不加载正文”；长期服务通过 EnableHotReload 显式
// 开启目录监听，从而支持运行中动态安装 skill（不重启进程）。
func TestManager_NewManager_DiscoverOnlyCanEnableHotReload(t *testing.T) {
	mcpManager := &bootstrapMCPManager{}
	skillDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "skill.yaml"), []byte(`name: optin-hot
description: optin hot
triggers:
  - type: keyword
    values: ["optin"]
    weight: 1
`), 0o644))

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = true

	manager, err := NewManager(&Options{
		Config:          cfg,
		SkillDir:        skillDir,
		DiscoverOnly:    true,
		EnableHotReload: true,
		MCPManager:      mcpManager,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })

	require.NotNil(t, manager.HotReload())
	watching, _ := manager.HotReload().GetStats()["watching"].(bool)
	assert.True(t, watching, "DiscoverOnly + EnableHotReload must actually watch the skill dirs")
}

// 回归（2026-10-02 chat 启动失败）：DiscoverOnly + EnableHotReload 的启动全量
// 重载扫描到依赖工具未在当前工具面注册的 skill（典型：未启用 images provider
// 时的 imagegen/openai_image_generate）时必须软跳过并登记 unavailable，而不是
// 让 NewManager / chat 能力面初始化整体失败。
func TestManager_NewManager_HotReloadMissingToolSoftFails(t *testing.T) {
	mcpManager := newBootstrapMissingToolMCPManager() // 空工具面
	skillDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "skill.yaml"), []byte(`name: imagegen
description: generate an image
triggers:
  - type: keyword
    values: ["imagegen"]
    weight: 1
tools: ["openai_image_generate"]
`), 0o644))

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = true

	manager, err := NewManager(&Options{
		Config:          cfg,
		SkillDir:        skillDir,
		DiscoverOnly:    true,
		EnableHotReload: true,
		MCPManager:      mcpManager,
	})
	require.NoError(t, err, "missing tool must not abort bootstrap/hot reload")
	t.Cleanup(func() { _ = manager.Stop() })

	if _, ok := manager.Registry().Get("imagegen"); ok {
		t.Fatalf("skill with missing tool must not be registered")
	}
	unavailable, ok := manager.Registry().LookupUnavailable("imagegen")
	if !ok {
		t.Fatalf("skipped skill must be recorded as unavailable for /skills diagnostics")
	}
	assert.Contains(t, unavailable.MissingTools, "openai_image_generate")
}
