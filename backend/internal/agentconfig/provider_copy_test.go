package agentconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCopyProviderConfigMergesRawLayersAndPresets(t *testing.T) {
	isolatePresetTestEnv(t)
	previous := GetGlobalConfig()
	t.Cleanup(func() { SetGlobalConfig(previous) })
	t.Setenv(ProviderConfigEnvVar, "on")
	t.Setenv("COPY_PROVIDER_TEST_URL", "https://resolved.example")
	dir := t.TempDir()
	main := filepath.Join(dir, "config.yaml")
	fragment := filepath.Join(dir, ProviderConfigFileName)
	files := map[string]string{
		main: `providers:
  items:
    existing: {enabled: false}
    source: {default_model: model}
`,
		fragment: `providers:
  items:
    source: {enabled: true}
`,
		filepath.Join(SystemPresetDir(), "presets.yaml"): `presets:
  - name: copy-provider-test
    enabled: true
    config:
      providers:
        items:
          reserved: {enabled: false}
          source:
            base_url: ${COPY_PROVIDER_TEST_URL}
            protocol: openai
`,
	}
	for path, data := range files {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	SetGlobalConfig(&Config{
		ConfigMergeMode: MergeModeOn,
		ConfigLayers: []ConfigLayer{
			{Kind: LayerKindUser, Path: main, Present: true},
			{Kind: LayerKindUserProviders, Path: fragment, Present: true, Fragment: true},
		},
	})
	for _, target := range []string{"Reserved", "Existing"} {
		if err := CopyProviderConfig(main, "source", target, false); err != ErrProviderCopyConflict {
			t.Fatalf("expected conflict for %s, got %v", target, err)
		}
	}
	if err := CopyProviderConfig(main, "source", "new", false); err != nil {
		t.Fatal(err)
	}
	for path, before := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if path != fragment {
			if string(raw) != before {
				t.Errorf("unexpected write to %s", path)
			}
			continue
		}
		if strings.Contains(string(raw), "resolved.example") || !strings.Contains(string(raw), "${COPY_PROVIDER_TEST_URL}") {
			t.Error("environment reference not preserved")
		}
		var cfg Config
		if err := unmarshalYAML(raw, &cfg); err != nil {
			t.Fatal(err)
		}
		copy := cfg.Providers.Items["new"]
		if copy.Protocol != "openai" || !copy.Enabled || copy.DefaultModel != "model" {
			t.Error("copy missing configuration from one or more layers")
		}
	}
	GetGlobalConfig().ConfigExplicitPath = main
	if err := CopyProviderConfig(main, "new", "from-fragment", false); err != ErrProviderCopySource {
		t.Fatalf("explicit configuration must not read providers from another layer: %v", err)
	}
	if err := CopyProviderConfig(main, "existing", "from-main", false); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(main)
	if err != nil || !strings.Contains(string(content), "from-main:") {
		t.Fatalf("copy must be written to explicitly selected file: %v", err)
	}
}
