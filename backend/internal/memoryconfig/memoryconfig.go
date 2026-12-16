// Package memoryconfig owns the memory mode, tools toggle, and provider/model
// route settings for the automatic memory stages (generation, consolidation
// and dreaming). It reads and writes only those leaf fields in runtime.yaml so
// comments, ordering and unrelated settings stay untouched.
package memoryconfig

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"gopkg.in/yaml.v3"
)

const (
	maxProviderFieldRunes = 256
	maxReasoningRunes     = 64
	yamlReasoningKey      = "reasoningEffort"

	// ModeOff disables durable memory v2; ModeShadow extracts and observes
	// without injecting; ModeOn enables extraction and injection.
	ModeOff    = "off"
	ModeShadow = "shadow"
	ModeOn     = "on"
)

// Route is one memory stage's provider/model/reasoning route.
type Route struct {
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort"`
}

// ToolsSettings holds the agent memory-tool switch exposed by the settings UI.
// Other memory.tools.* permission flags stay owned by the runtime config file
// and are preserved untouched by patches.
type ToolsSettings struct {
	Enabled bool `json:"enabled"`
}

// Settings holds the memory mode, tools switch, and all provider-backed stages.
type Settings struct {
	Mode          string        `json:"mode"`
	Tools         ToolsSettings `json:"tools"`
	Generation    Route         `json:"generation"`
	Consolidation Route         `json:"consolidation"`
	Dreaming      Route         `json:"dreaming"`
}

// RoutePatch uses nil for "leave unchanged" and an explicit empty string for
// "clear this override / use automatic routing or inheritance".
type RoutePatch struct {
	Provider        *string `json:"provider,omitempty"`
	Model           *string `json:"model,omitempty"`
	ReasoningEffort *string `json:"reasoning_effort,omitempty"`
}

// ToolsPatch is a partial update of ToolsSettings.
type ToolsPatch struct {
	Enabled *bool `json:"enabled,omitempty"`
}

// Patch is a partial update of Settings.
type Patch struct {
	Mode          *string     `json:"mode,omitempty"`
	Tools         *ToolsPatch `json:"tools,omitempty"`
	Generation    *RoutePatch `json:"generation,omitempty"`
	Consolidation *RoutePatch `json:"consolidation,omitempty"`
	Dreaming      *RoutePatch `json:"dreaming,omitempty"`
}

// ProviderOption is a configured provider and its selectable models for the
// memory route forms.
type ProviderOption struct {
	Name         string   `json:"name"`
	Enabled      bool     `json:"enabled"`
	DefaultModel string   `json:"default_model,omitempty"`
	Models       []string `json:"models"`
}

// SettingsFromRuntime reads the route settings from a runtime config snapshot.
func SettingsFromRuntime(cfg *runtimecfg.RuntimeConfig) Settings {
	if cfg == nil {
		return Settings{Mode: ModeOff}
	}
	return SettingsFromMemoryConfig(cfg.Memory)
}

// SettingsFromMemoryConfig reads the route settings from memory config.
func SettingsFromMemoryConfig(cfg runtimecfg.MemoryConfig) Settings {
	return Settings{
		Mode:  normalizeModeValue(cfg.Mode),
		Tools: ToolsSettings{Enabled: cfg.Tools.Enabled},
		Generation: Route{
			Provider:        strings.TrimSpace(cfg.Generation.Provider),
			Model:           strings.TrimSpace(cfg.Generation.Model),
			ReasoningEffort: strings.TrimSpace(cfg.Generation.ReasoningEffort),
		},
		Consolidation: Route{
			Provider:        strings.TrimSpace(cfg.Consolidation.Provider),
			Model:           strings.TrimSpace(cfg.Consolidation.Model),
			ReasoningEffort: strings.TrimSpace(cfg.Consolidation.ReasoningEffort),
		},
		Dreaming: Route{
			Provider:        strings.TrimSpace(cfg.Dreaming.Provider),
			Model:           strings.TrimSpace(cfg.Dreaming.Model),
			ReasoningEffort: strings.TrimSpace(cfg.Dreaming.ReasoningEffort),
		},
	}
}

// ApplySettings writes the route settings back into a memory config.
func ApplySettings(cfg *runtimecfg.MemoryConfig, settings Settings) {
	if cfg == nil {
		return
	}
	if mode := strings.TrimSpace(settings.Mode); mode != "" {
		cfg.Mode = mode
	}
	cfg.Tools.Enabled = settings.Tools.Enabled
	cfg.Generation.Provider = settings.Generation.Provider
	cfg.Generation.Model = settings.Generation.Model
	cfg.Generation.ReasoningEffort = settings.Generation.ReasoningEffort
	cfg.Consolidation.Provider = settings.Consolidation.Provider
	cfg.Consolidation.Model = settings.Consolidation.Model
	cfg.Consolidation.ReasoningEffort = settings.Consolidation.ReasoningEffort
	cfg.Dreaming.Provider = settings.Dreaming.Provider
	cfg.Dreaming.Model = settings.Dreaming.Model
	cfg.Dreaming.ReasoningEffort = settings.Dreaming.ReasoningEffort
}

// ApplyOverlay applies fields present in overlay on top of base. Nil pointers
// keep the base value; an explicit empty string clears route values. An empty
// mode is normalized to off.
func ApplyOverlay(base Settings, overlay Patch) Settings {
	out := base
	if overlay.Mode != nil {
		out.Mode = normalizeModeValue(*overlay.Mode)
	}
	if overlay.Tools != nil && overlay.Tools.Enabled != nil {
		out.Tools.Enabled = *overlay.Tools.Enabled
	}
	applyRoutePatch(&out.Generation, overlay.Generation)
	applyRoutePatch(&out.Consolidation, overlay.Consolidation)
	applyRoutePatch(&out.Dreaming, overlay.Dreaming)
	return out
}

// ApplyPatch validates a patch and applies it to base.
func ApplyPatch(base Settings, patch Patch) (Settings, error) {
	normalized, err := NormalizePatch(patch)
	if err != nil {
		return Settings{}, err
	}
	return ApplyOverlay(base, normalized), nil
}

// NormalizePatch trims fields and rejects overly long or control-character
// values. Empty strings stay empty because they mean automatic/inherit.
func NormalizePatch(patch Patch) (Patch, error) {
	out := Patch{}
	if patch.Mode != nil {
		mode, err := normalizeModePatch(*patch.Mode)
		if err != nil {
			return Patch{}, fmt.Errorf("memory.mode: %w", err)
		}
		out.Mode = &mode
	}
	if patch.Tools != nil && patch.Tools.Enabled != nil {
		enabled := *patch.Tools.Enabled
		out.Tools = &ToolsPatch{Enabled: &enabled}
	}
	if patch.Generation != nil {
		route, err := normalizeRoutePatch(*patch.Generation)
		if err != nil {
			return Patch{}, fmt.Errorf("memory.generation: %w", err)
		}
		out.Generation = &route
	}
	if patch.Consolidation != nil {
		route, err := normalizeRoutePatch(*patch.Consolidation)
		if err != nil {
			return Patch{}, fmt.Errorf("memory.consolidation: %w", err)
		}
		out.Consolidation = &route
	}
	if patch.Dreaming != nil {
		route, err := normalizeRoutePatch(*patch.Dreaming)
		if err != nil {
			return Patch{}, fmt.Errorf("memory.dreaming: %w", err)
		}
		out.Dreaming = &route
	}
	return out, nil
}

func normalizeModePatch(value string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(value))
	switch mode {
	case "", ModeOff:
		return ModeOff, nil
	case ModeShadow:
		return ModeShadow, nil
	case ModeOn:
		return ModeOn, nil
	default:
		return "", fmt.Errorf("mode must be off, shadow, or on")
	}
}

func normalizeModeValue(value string) string {
	mode, err := normalizeModePatch(value)
	if err != nil {
		return ModeOff
	}
	return mode
}

func normalizeRoutePatch(patch RoutePatch) (RoutePatch, error) {
	out := RoutePatch{}
	if patch.Provider != nil {
		value, cleanErr := cleanField(*patch.Provider, maxProviderFieldRunes)
		if cleanErr != nil {
			return RoutePatch{}, fmt.Errorf("provider: %w", cleanErr)
		}
		out.Provider = &value
	}
	if patch.Model != nil {
		value, cleanErr := cleanField(*patch.Model, maxProviderFieldRunes)
		if cleanErr != nil {
			return RoutePatch{}, fmt.Errorf("model: %w", cleanErr)
		}
		out.Model = &value
	}
	if patch.ReasoningEffort != nil {
		value, cleanErr := cleanField(*patch.ReasoningEffort, maxReasoningRunes)
		if cleanErr != nil {
			return RoutePatch{}, fmt.Errorf("reasoning_effort: %w", cleanErr)
		}
		out.ReasoningEffort = &value
	}
	return out, nil
}

func cleanField(value string, maxRunes int) (string, error) {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) > maxRunes {
		return "", fmt.Errorf("value exceeds %d characters", maxRunes)
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("value contains control characters")
		}
	}
	return value, nil
}

func applyRoutePatch(route *Route, patch *RoutePatch) {
	if route == nil || patch == nil {
		return
	}
	if patch.Provider != nil {
		route.Provider = strings.TrimSpace(*patch.Provider)
	}
	if patch.Model != nil {
		route.Model = strings.TrimSpace(*patch.Model)
	}
	if patch.ReasoningEffort != nil {
		route.ReasoningEffort = strings.TrimSpace(*patch.ReasoningEffort)
	}
}

// FullPatch returns a patch that sets the mode and every route field from
// settings.
func FullPatch(settings Settings) Patch {
	routePatch := func(route Route) *RoutePatch {
		provider, model, effort := route.Provider, route.Model, route.ReasoningEffort
		return &RoutePatch{
			Provider:        &provider,
			Model:           &model,
			ReasoningEffort: &effort,
		}
	}
	mode := normalizeModeValue(settings.Mode)
	toolsEnabled := settings.Tools.Enabled
	return Patch{
		Mode:          &mode,
		Tools:         &ToolsPatch{Enabled: &toolsEnabled},
		Generation:    routePatch(settings.Generation),
		Consolidation: routePatch(settings.Consolidation),
		Dreaming:      routePatch(settings.Dreaming),
	}
}

// ProviderOptions projects configured providers and their model catalogs for
// the memory route selectors.
func ProviderOptions(cfg *agentconfig.Config) []ProviderOption {
	out := make([]ProviderOption, 0)
	if cfg == nil {
		return out
	}
	names := make([]string, 0, len(cfg.Providers.Items))
	for name := range cfg.Providers.Items {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		provider := cfg.Providers.Items[name]
		models := providerModels(provider)
		out = append(out, ProviderOption{
			Name:         strings.TrimSpace(name),
			Enabled:      provider.Enabled,
			DefaultModel: strings.TrimSpace(provider.DefaultModel),
			Models:       models,
		})
	}
	return out
}

func providerModels(provider agentconfig.Provider) []string {
	seen := make(map[string]struct{})
	models := make([]string, 0, len(provider.SupportedModels)+1)
	add := func(model string) {
		model = strings.TrimSpace(model)
		if model == "" {
			return
		}
		if _, exists := seen[model]; exists {
			return
		}
		seen[model] = struct{}{}
		models = append(models, model)
	}
	add(provider.DefaultModel)
	for _, model := range provider.SupportedModels {
		add(model)
	}
	for model := range provider.ModelCapabilities {
		if strings.Contains(model, "*") {
			continue
		}
		add(model)
	}
	sort.Strings(models)
	return models
}

// SettingsWithWorkspaceOverlay overlays mode, tools.enabled, and provider
// route keys from <workspace>/.aicli/runtime.yaml on top of base memory
// config. Other memory fields are deliberately left to the host runtime
// configuration.
func SettingsWithWorkspaceOverlay(base runtimecfg.MemoryConfig, workspace string) (runtimecfg.MemoryConfig, error) {
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return base, nil
	}
	overlay, err := ReadOverlayFile(filepath.Join(workspace, ".aicli", "runtime.yaml"))
	if err != nil {
		return base, err
	}
	settings := ApplyOverlay(SettingsFromMemoryConfig(base), overlay)
	ApplySettings(&base, settings)
	return base, nil
}

// WithWorkspaceOverlay returns a copy of base with workspace memory
// mode/tools/route overrides applied.
func WithWorkspaceOverlay(base *runtimecfg.RuntimeConfig, workspace string) (*runtimecfg.RuntimeConfig, error) {
	if base == nil {
		return nil, nil
	}
	memory, err := SettingsWithWorkspaceOverlay(base.Memory, workspace)
	if err != nil {
		return nil, err
	}
	out := *base
	out.Memory = memory
	return &out, nil
}

// ReadOverlayFile returns the mode, tools.enabled, and provider route keys
// explicitly present in one runtime.yaml layer. Missing keys remain nil.
func ReadOverlayFile(path string) (Patch, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return Patch{}, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Patch{}, nil
		}
		return Patch{}, fmt.Errorf("read memory route config: %w", err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return Patch{}, nil
	}
	if strings.EqualFold(filepath.Ext(path), ".json") {
		patch, err := readOverlayJSON(raw)
		if err != nil {
			return Patch{}, err
		}
		return normalizeOverlayMode(patch)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(raw, &document); err != nil {
		return Patch{}, fmt.Errorf("parse memory route config: %w", err)
	}
	root := yamlRootMapping(&document)
	if root == nil {
		return Patch{}, nil
	}
	memory := yamlChildMapping(root, "memory")
	if memory == nil {
		return Patch{}, nil
	}
	patch, err := readOverlayNode(memory)
	if err != nil {
		return Patch{}, err
	}
	return normalizeOverlayMode(patch)
}

func normalizeOverlayMode(patch Patch) (Patch, error) {
	if patch.Mode == nil {
		return patch, nil
	}
	mode, err := normalizeModePatch(*patch.Mode)
	if err != nil {
		return Patch{}, fmt.Errorf("memory.mode: %w", err)
	}
	patch.Mode = &mode
	return patch, nil
}

func readOverlayJSON(raw []byte) (Patch, error) {
	var root map[string]interface{}
	if err := json.Unmarshal(raw, &root); err != nil {
		return Patch{}, fmt.Errorf("parse memory route config: %w", err)
	}
	memory, ok := mapChild(root, "memory")
	if !ok {
		return Patch{}, nil
	}
	patch := Patch{}
	if value, ok := mapString(memory, "mode"); ok {
		patch.Mode = &value
	}
	if tools, ok := mapChild(memory, "tools"); ok {
		if enabled, present, err := mapBool(tools, "enabled"); err != nil {
			return Patch{}, fmt.Errorf("memory.tools.enabled: %w", err)
		} else if present {
			patch.Tools = &ToolsPatch{Enabled: &enabled}
		}
	}
	patch.Generation = readJSONRoute(memory, "generation")
	patch.Consolidation = readJSONRoute(memory, "consolidation")
	patch.Dreaming = readJSONRoute(memory, "dreaming")
	return patch, nil
}

func readJSONRoute(parent map[string]interface{}, key string) *RoutePatch {
	route, ok := mapChild(parent, key)
	if !ok {
		return nil
	}
	patch := &RoutePatch{}
	if value, ok := mapString(route, "provider"); ok {
		patch.Provider = &value
	}
	if value, ok := mapString(route, "model"); ok {
		patch.Model = &value
	}
	if value, ok := mapString(route, yamlReasoningKey); ok {
		patch.ReasoningEffort = &value
	}
	return patch
}

func mapChild(parent map[string]interface{}, key string) (map[string]interface{}, bool) {
	for name, value := range parent {
		if !strings.EqualFold(name, key) {
			continue
		}
		child, ok := value.(map[string]interface{})
		return child, ok
	}
	return nil, false
}

func mapString(parent map[string]interface{}, key string) (string, bool) {
	for name, value := range parent {
		if !strings.EqualFold(name, key) {
			continue
		}
		switch typed := value.(type) {
		case string:
			return typed, true
		case nil:
			return "", true
		default:
			return fmt.Sprint(typed), true
		}
	}
	return "", false
}

func mapBool(parent map[string]interface{}, key string) (bool, bool, error) {
	for name, value := range parent {
		if !strings.EqualFold(name, key) {
			continue
		}
		typed, ok := value.(bool)
		if !ok {
			return false, true, fmt.Errorf("value must be a boolean")
		}
		return typed, true, nil
	}
	return false, false, nil
}

func readOverlayNode(memory *yaml.Node) (Patch, error) {
	patch := Patch{}
	if node := yamlMappingValue(memory, "mode"); node != nil {
		value := routeScalarValue(node)
		patch.Mode = &value
	}
	if tools := yamlChildMapping(memory, "tools"); tools != nil {
		if node := yamlMappingValue(tools, "enabled"); node != nil {
			enabled, err := yamlBoolValue(node)
			if err != nil {
				return Patch{}, fmt.Errorf("memory.tools.enabled: %w", err)
			}
			patch.Tools = &ToolsPatch{Enabled: &enabled}
		}
	}
	if route := yamlChildMapping(memory, "generation"); route != nil {
		patch.Generation = readRouteNode(route)
	}
	if route := yamlChildMapping(memory, "consolidation"); route != nil {
		patch.Consolidation = readRouteNode(route)
	}
	if route := yamlChildMapping(memory, "dreaming"); route != nil {
		patch.Dreaming = readRouteNode(route)
	}
	return patch, nil
}

func readRouteNode(route *yaml.Node) *RoutePatch {
	patch := &RoutePatch{}
	if node := yamlMappingValue(route, "provider"); node != nil {
		value := routeScalarValue(node)
		patch.Provider = &value
	}
	if node := yamlMappingValue(route, "model"); node != nil {
		value := routeScalarValue(node)
		patch.Model = &value
	}
	if node := yamlMappingValue(route, yamlReasoningKey); node != nil {
		value := routeScalarValue(node)
		patch.ReasoningEffort = &value
	}
	return patch
}

func routeScalarValue(node *yaml.Node) string {
	if node == nil || node.Kind != yaml.ScalarNode || node.Tag == "!!null" {
		return ""
	}
	return strings.TrimSpace(node.Value)
}

func yamlBoolValue(node *yaml.Node) (bool, error) {
	if node == nil || node.Kind != yaml.ScalarNode || node.Tag == "!!null" {
		return false, fmt.Errorf("value must be a boolean")
	}
	var value bool
	if err := node.Decode(&value); err != nil {
		return false, err
	}
	return value, nil
}

// WritePatchFile applies only the fields present in patch to one runtime
// config file. It returns true when a value changed on disk.
func WritePatchFile(path string, patch Patch) (bool, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return false, fmt.Errorf("memory route config path is required")
	}
	normalized, err := NormalizePatch(patch)
	if err != nil {
		return false, err
	}
	if patchEmpty(normalized) {
		return false, nil
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json":
		return writePatchJSON(path, normalized)
	case ".yaml", ".yml", "":
		return writePatchYAML(path, normalized)
	default:
		return false, fmt.Errorf("unsupported memory route config format: %s", filepath.Ext(path))
	}
}

func patchEmpty(patch Patch) bool {
	routeEmpty := func(p *RoutePatch) bool {
		return p == nil || (p.Provider == nil && p.Model == nil && p.ReasoningEffort == nil)
	}
	return patch.Mode == nil &&
		(patch.Tools == nil || patch.Tools.Enabled == nil) &&
		routeEmpty(patch.Generation) && routeEmpty(patch.Consolidation) && routeEmpty(patch.Dreaming)
}

func writePatchYAML(path string, patch Patch) (bool, error) {
	unlock := agentconfig.LockConfigFileWrite(path)
	defer unlock()

	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("read memory route config: %w", err)
	}
	var document yaml.Node
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := yaml.Unmarshal(raw, &document); err != nil {
			return false, fmt.Errorf("parse memory route config: %w", err)
		}
	}
	root, err := ensureYAMLRootMapping(&document)
	if err != nil {
		return false, err
	}
	memory, err := ensureYAMLMappingChild(root, "memory")
	if err != nil {
		return false, err
	}
	changed := false
	if patch.Mode != nil {
		if upsertYAMLString(memory, "mode", *patch.Mode) {
			changed = true
		}
	}
	if patch.Tools != nil && patch.Tools.Enabled != nil {
		tools, err := ensureYAMLMappingChild(memory, "tools")
		if err != nil {
			return false, err
		}
		if upsertYAMLBool(tools, "enabled", *patch.Tools.Enabled) {
			changed = true
		}
	}
	for _, stage := range []struct {
		key   string
		patch *RoutePatch
	}{
		{"generation", patch.Generation},
		{"consolidation", patch.Consolidation},
		{"dreaming", patch.Dreaming},
	} {
		if stage.patch == nil {
			continue
		}
		route, err := ensureYAMLMappingChild(memory, stage.key)
		if err != nil {
			return false, err
		}
		for _, field := range []struct {
			key   string
			value *string
		}{
			{"provider", stage.patch.Provider},
			{"model", stage.patch.Model},
			{yamlReasoningKey, stage.patch.ReasoningEffort},
		} {
			if field.value == nil {
				continue
			}
			if upsertYAMLString(route, field.key, *field.value) {
				changed = true
			}
		}
	}
	if !changed {
		return false, nil
	}
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(&document); err != nil {
		_ = encoder.Close()
		return false, fmt.Errorf("encode memory route config: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return false, fmt.Errorf("finalize memory route config: %w", err)
	}
	if err := writeFile(path, output.Bytes()); err != nil {
		return false, err
	}
	return true, nil
}

func writePatchJSON(path string, patch Patch) (bool, error) {
	unlock := agentconfig.LockConfigFileWrite(path)
	defer unlock()

	root := map[string]interface{}{}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, &root); err != nil {
				return false, fmt.Errorf("parse memory route config: %w", err)
			}
		}
	case os.IsNotExist(err):
	default:
		return false, fmt.Errorf("read memory route config: %w", err)
	}
	memory, ok := root["memory"].(map[string]interface{})
	if !ok {
		memory = map[string]interface{}{}
	}
	changed := false
	if patch.Mode != nil {
		if existing, ok := memory["mode"].(string); !ok || existing != *patch.Mode {
			memory["mode"] = *patch.Mode
			changed = true
		}
	}
	if patch.Tools != nil && patch.Tools.Enabled != nil {
		tools, ok := memory["tools"].(map[string]interface{})
		if !ok {
			tools = map[string]interface{}{}
		}
		if existing, ok := tools["enabled"].(bool); !ok || existing != *patch.Tools.Enabled {
			tools["enabled"] = *patch.Tools.Enabled
			changed = true
		}
		if len(tools) > 0 {
			memory["tools"] = tools
		}
	}
	for _, stage := range []struct {
		key   string
		patch *RoutePatch
	}{
		{"generation", patch.Generation},
		{"consolidation", patch.Consolidation},
		{"dreaming", patch.Dreaming},
	} {
		if stage.patch == nil {
			continue
		}
		route, ok := memory[stage.key].(map[string]interface{})
		if !ok {
			route = map[string]interface{}{}
		}
		for _, field := range []struct {
			key   string
			value *string
		}{
			{"provider", stage.patch.Provider},
			{"model", stage.patch.Model},
			{yamlReasoningKey, stage.patch.ReasoningEffort},
		} {
			if field.value == nil {
				continue
			}
			if existing, ok := route[field.key].(string); !ok || existing != *field.value {
				route[field.key] = *field.value
				changed = true
			}
		}
		if len(route) > 0 {
			memory[stage.key] = route
		}
	}
	if !changed {
		return false, nil
	}
	root["memory"] = memory
	output, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return false, fmt.Errorf("encode memory route config: %w", err)
	}
	output = append(output, '\n')
	if err := writeFile(path, output); err != nil {
		return false, err
	}
	return true, nil
}

func writeFile(path string, data []byte) error {
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode()
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create memory route config directory: %w", err)
		}
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		return fmt.Errorf("write memory route config: %w", err)
	}
	return nil
}

func yamlRootMapping(document *yaml.Node) *yaml.Node {
	if document == nil || len(document.Content) == 0 {
		return nil
	}
	root := document.Content[0]
	if root == nil || root.Kind != yaml.MappingNode {
		return nil
	}
	return root
}

func ensureYAMLRootMapping(document *yaml.Node) (*yaml.Node, error) {
	if document == nil {
		return nil, fmt.Errorf("yaml document is required")
	}
	if document.Kind == 0 {
		document.Kind = yaml.DocumentNode
	}
	if len(document.Content) == 0 {
		root := &yaml.Node{Kind: yaml.MappingNode}
		document.Content = []*yaml.Node{root}
		return root, nil
	}
	root := document.Content[0]
	if root == nil || root.Kind == 0 {
		root = &yaml.Node{Kind: yaml.MappingNode}
		document.Content[0] = root
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("memory route config root must be a mapping")
	}
	return root, nil
}

func yamlMappingValue(mapping *yaml.Node, key string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if strings.EqualFold(mapping.Content[i].Value, key) {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func yamlChildMapping(parent *yaml.Node, key string) *yaml.Node {
	child := yamlMappingValue(parent, key)
	if child == nil || child.Kind != yaml.MappingNode {
		return nil
	}
	return child
}

func ensureYAMLMappingChild(parent *yaml.Node, key string) (*yaml.Node, error) {
	for i := 0; i+1 < len(parent.Content); i += 2 {
		if !strings.EqualFold(parent.Content[i].Value, key) {
			continue
		}
		child := parent.Content[i+1]
		if child != nil && child.Kind == yaml.MappingNode {
			return child, nil
		}
		if child == nil || (child.Kind == yaml.ScalarNode && (child.Tag == "!!null" || child.Value == "")) {
			mapping := &yaml.Node{Kind: yaml.MappingNode}
			parent.Content[i+1] = mapping
			return mapping, nil
		}
		return nil, fmt.Errorf("memory route config key %q must be a mapping", key)
	}
	mapping := &yaml.Node{Kind: yaml.MappingNode}
	parent.Content = append(parent.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		mapping,
	)
	return mapping, nil
}

func upsertYAMLString(mapping *yaml.Node, key, value string) bool {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if !strings.EqualFold(mapping.Content[i].Value, key) {
			continue
		}
		existing := mapping.Content[i+1]
		if existing != nil && existing.Kind == yaml.ScalarNode && existing.Tag != "!!null" &&
			existing.Value == value {
			return false
		}
		node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
		if existing != nil {
			node.HeadComment = existing.HeadComment
			node.LineComment = existing.LineComment
			node.FootComment = existing.FootComment
		}
		mapping.Content[i+1] = node
		return true
	}
	mapping.Content = append(mapping.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value},
	)
	return true
}

func upsertYAMLBool(mapping *yaml.Node, key string, value bool) bool {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if !strings.EqualFold(mapping.Content[i].Value, key) {
			continue
		}
		existing := mapping.Content[i+1]
		if existing != nil && existing.Kind == yaml.ScalarNode && existing.Tag == "!!bool" {
			if current, err := yamlBoolValue(existing); err == nil && current == value {
				return false
			}
		}
		node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(value)}
		if existing != nil {
			node.HeadComment = existing.HeadComment
			node.LineComment = existing.LineComment
			node.FootComment = existing.FootComment
		}
		mapping.Content[i+1] = node
		return true
	}
	mapping.Content = append(mapping.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(value)},
	)
	return true
}
