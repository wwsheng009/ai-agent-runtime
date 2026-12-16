package memoryconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
)

func stringPointer(value string) *string { return &value }
func boolPointer(value bool) *bool       { return &value }

func TestApplyPatchNormalizesAndClearsFields(t *testing.T) {
	base := Settings{
		Mode:          ModeShadow,
		Tools:         ToolsSettings{Enabled: true},
		Generation:    Route{Provider: "base", Model: "base-model", ReasoningEffort: "low"},
		Consolidation: Route{Provider: "summary", Model: "summary-model", ReasoningEffort: "medium"},
		Dreaming:      Route{Provider: "dream", Model: "dream-model", ReasoningEffort: "high"},
	}
	updated, err := ApplyPatch(base, Patch{
		Mode:  stringPointer("on"),
		Tools: &ToolsPatch{Enabled: boolPointer(false)},
		Generation: &RoutePatch{
			Provider:        stringPointer("  next-provider  "),
			Model:           stringPointer(" next-model "),
			ReasoningEffort: stringPointer("max"),
		},
		Consolidation: &RoutePatch{Provider: stringPointer(""), Model: stringPointer("")},
	})
	require.NoError(t, err)
	require.Equal(t, ModeOn, updated.Mode)
	require.False(t, updated.Tools.Enabled)
	require.Equal(t, "next-provider", updated.Generation.Provider)
	require.Equal(t, "next-model", updated.Generation.Model)
	require.Equal(t, "max", updated.Generation.ReasoningEffort)
	require.Empty(t, updated.Consolidation.Provider)
	require.Empty(t, updated.Consolidation.Model)
	require.Equal(t, "medium", updated.Consolidation.ReasoningEffort, "omitted fields stay unchanged")
	require.Equal(t, base.Dreaming, updated.Dreaming)

	keptTools, err := ApplyPatch(base, Patch{Mode: stringPointer("on")})
	require.NoError(t, err)
	require.True(t, keptTools.Tools.Enabled, "omitted tools.enabled stays unchanged")

	_, err = ApplyPatch(base, Patch{Generation: &RoutePatch{Provider: stringPointer("bad\nvalue")}})
	require.Error(t, err)
	_, err = ApplyPatch(base, Patch{Generation: &RoutePatch{Model: stringPointer(string(make([]byte, maxProviderFieldRunes+1)))}})
	require.Error(t, err)
	_, err = ApplyPatch(base, Patch{Mode: stringPointer("enabled")})
	require.Error(t, err)
}

func TestWritePatchFilePreservesCommentsAndOtherFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime.yaml")
	initial := `version: v1
# keep this comment
memory:
  mode: on
  generation:
    enabled: true
    trigger: session_end
    provider: old-provider # provider note
    model: old-model
  consolidation:
    enabled: true
  tools:
    enabled: false
    allowForget: true
    allowCorrect: true
    allowRollback: true
  injection:
    enabled: true
`
	require.NoError(t, os.WriteFile(path, []byte(initial), 0o600))
	beforeInfo, err := os.Stat(path)
	require.NoError(t, err)

	changed, err := WritePatchFile(path, Patch{
		Mode:  stringPointer("shadow"),
		Tools: &ToolsPatch{Enabled: boolPointer(true)},
		Generation: &RoutePatch{
			Provider:        stringPointer("mdkj_openai"),
			Model:           stringPointer("gpt-6.1-sol"),
			ReasoningEffort: stringPointer("low"),
		},
		Consolidation: &RoutePatch{Provider: stringPointer("summary-provider")},
		Dreaming:      &RoutePatch{Model: stringPointer("")},
	})
	require.NoError(t, err)
	require.True(t, changed)

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	text := string(raw)
	require.Contains(t, text, "# keep this comment")
	require.Contains(t, text, "# provider note")
	require.Contains(t, text, "mode: shadow")
	require.Contains(t, text, "trigger: session_end")
	require.Contains(t, text, "provider: mdkj_openai")
	require.Contains(t, text, "model: gpt-6.1-sol")
	require.Contains(t, text, "reasoningEffort: low")
	require.Contains(t, text, "provider: summary-provider")
	require.Contains(t, text, "dreaming:")
	require.Contains(t, text, "model: \"\"")
	require.Contains(t, text, "allowForget: true")
	require.Contains(t, text, "allowCorrect: true")
	require.Contains(t, text, "allowRollback: true")
	require.Contains(t, text, "injection:")
	require.Contains(t, text, "enabled: true")
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, beforeInfo.Mode().Perm(), info.Mode().Perm())

	overlay, err := ReadOverlayFile(path)
	require.NoError(t, err)
	require.NotNil(t, overlay.Mode)
	require.Equal(t, ModeShadow, *overlay.Mode)
	require.NotNil(t, overlay.Tools)
	require.NotNil(t, overlay.Tools.Enabled)
	require.True(t, *overlay.Tools.Enabled)
	require.NotNil(t, overlay.Generation)
	require.Equal(t, "mdkj_openai", *overlay.Generation.Provider)
	require.Equal(t, "low", *overlay.Generation.ReasoningEffort)
	require.Equal(t, "summary-provider", *overlay.Consolidation.Provider)
	require.Nil(t, overlay.Consolidation.Model)
	require.NotNil(t, overlay.Dreaming.Model)
	require.Empty(t, *overlay.Dreaming.Model)

	changed, err = WritePatchFile(path, Patch{
		Tools:      &ToolsPatch{Enabled: boolPointer(true)},
		Generation: &RoutePatch{Provider: stringPointer("mdkj_openai")},
	})
	require.NoError(t, err)
	require.False(t, changed, "writing the same value must be a no-op")
}

func TestWritePatchJSONUsesMemorySection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime.json")
	initial := `{
  "version": "v1",
  "memory": {
    "mode": "off",
    "tools": {"enabled": false, "allowForget": true},
    "generation": {"provider": "old-provider"}
  },
  "other": {"keep": true}
}`
	require.NoError(t, os.WriteFile(path, []byte(initial), 0o600))

	changed, err := WritePatchFile(path, Patch{
		Mode:  stringPointer("on"),
		Tools: &ToolsPatch{Enabled: boolPointer(true)},
		Generation: &RoutePatch{
			Model: stringPointer("next-model"),
		},
	})
	require.NoError(t, err)
	require.True(t, changed)

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var document map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &document))
	require.Equal(t, "v1", document["version"])
	require.Equal(t, map[string]interface{}{"keep": true}, document["other"])
	memory, ok := document["memory"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "on", memory["mode"])
	tools, ok := memory["tools"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, true, tools["enabled"])
	require.Equal(t, true, tools["allowForget"], "other memory.tools flags stay untouched")
	route, ok := memory["generation"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "old-provider", route["provider"])
	require.Equal(t, "next-model", route["model"])
	require.NotContains(t, document, "generation")

	overlay, err := ReadOverlayFile(path)
	require.NoError(t, err)
	require.NotNil(t, overlay.Mode)
	require.Equal(t, ModeOn, *overlay.Mode)
	require.NotNil(t, overlay.Tools)
	require.NotNil(t, overlay.Tools.Enabled)
	require.True(t, *overlay.Tools.Enabled)
	require.NotNil(t, overlay.Generation)
	require.Equal(t, "next-model", *overlay.Generation.Model)
}

func TestReadOverlayFileRejectsInvalidMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime.yaml")
	require.NoError(t, os.WriteFile(path, []byte("memory:\n  mode: enabled\n"), 0o600))
	_, err := ReadOverlayFile(path)
	require.Error(t, err)
	require.Contains(t, err.Error(), "memory.mode")
}

func TestReadOverlayFileRejectsInvalidToolsEnabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime.yaml")
	require.NoError(t, os.WriteFile(path, []byte("memory:\n  tools:\n    enabled: maybe\n"), 0o600))
	_, err := ReadOverlayFile(path)
	require.Error(t, err)
	require.Contains(t, err.Error(), "memory.tools.enabled")
}

func TestWorkspaceOverlayAndProviderOptions(t *testing.T) {
	workspace := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(workspace, ".aicli"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, ".aicli", "runtime.yaml"), []byte(`
memory:
  mode: shadow
  tools:
    enabled: true
  generation:
    provider: project-provider
    model: project-model
    reasoningEffort: high
  consolidation:
    provider: ""
`), 0o644))

	base := runtimecfg.DefaultRuntimeConfig()
	base.Memory.Mode = "off"
	base.Memory.Tools.Enabled = false
	base.Memory.Tools.AllowForget = true
	base.Memory.Generation.Provider = "user-provider"
	base.Memory.Generation.Model = "user-model"
	base.Memory.Consolidation.Provider = "user-summary"
	base.Memory.Dreaming.Model = "user-dream"
	withOverlay, err := WithWorkspaceOverlay(base, workspace)
	require.NoError(t, err)
	require.Equal(t, "shadow", withOverlay.Memory.Mode, "project layer overrides user mode")
	require.True(t, withOverlay.Memory.Tools.Enabled, "project layer overrides user tools.enabled")
	require.True(t, withOverlay.Memory.Tools.AllowForget, "unrelated memory.tools flags stay inherited")
	require.Equal(t, "project-provider", withOverlay.Memory.Generation.Provider)
	require.Equal(t, "project-model", withOverlay.Memory.Generation.Model)
	require.Equal(t, "high", withOverlay.Memory.Generation.ReasoningEffort)
	require.Empty(t, withOverlay.Memory.Consolidation.Provider, "explicit empty project value clears inherited route")
	require.Equal(t, "user-dream", withOverlay.Memory.Dreaming.Model)
	require.Equal(t, "user-provider", base.Memory.Generation.Provider, "base config must not be mutated")
	require.False(t, base.Memory.Tools.Enabled, "base tools.enabled must not be mutated")

	cfg := &agentconfig.Config{Providers: agentconfig.ProvidersConfig{Items: map[string]agentconfig.Provider{
		"zeta": {
			Enabled:         true,
			DefaultModel:    "zeta-default",
			SupportedModels: []string{"zeta-b", "zeta-a", "zeta-default"},
			ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
				"zeta-cap": {},
				"*":        {},
			},
		},
		"alpha": {Enabled: false},
	}}}
	options := ProviderOptions(cfg)
	require.Len(t, options, 2)
	require.Equal(t, "alpha", options[0].Name)
	require.False(t, options[0].Enabled)
	require.Equal(t, "zeta", options[1].Name)
	require.Equal(t, []string{"zeta-a", "zeta-b", "zeta-cap", "zeta-default"}, options[1].Models)
}
