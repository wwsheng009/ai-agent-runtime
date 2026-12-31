package agentconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompactSessionMigrationAndClear(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	legacy := `providers:
  items:
    p:
      protocol: codex
      model_capabilities:
        old: {auto_compact_mode: custom, auto_compact_prompt: write, auto_compact_resume_prompt: read}
`
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	load := func() Provider {
		t.Helper()
		cfg, err := InitGlobalConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Providers.Items["p"]
	}
	provider := load()
	provider.MigrateCompactSessions()
	if value, source := ResolveCompactSession(provider.ModelCapabilities, "old"); value != CompactSessionNew || source != "legacy_custom" {
		t.Fatalf("migration: %s %s", value, source)
	}
	if _, err := UpdateProviderConfig(path, ProviderConfigUpdate{Name: "p", Enabled: new(true)}); err != nil {
		t.Fatal(err)
	}
	cards := load().ModelCapabilities
	old := cards["old"]
	if old.CompactSessionMigrated || old.CompactSessionStrategy != CompactSessionNew {
		t.Fatal("migration did not persist")
	}
	old.CompactSessionStrategy = ""
	cards["old"] = old
	cards["only"] = ModelCapabilitySpec{CompactSessionStrategy: "new_session"}
	if _, err := UpdateProviderConfig(path, ProviderConfigUpdate{Name: "p", ModelCapabilities: &cards}); err != nil {
		t.Fatal(err)
	}
	cards = load().ModelCapabilities
	if value, source := ResolveCompactSession(cards, "old"); value != CompactSessionCodex || source != "default" || cards["only"].CompactSessionStrategy != CompactSessionNew {
		t.Fatalf("clear or strategy-only card: %s %s", value, source)
	}
}

func TestCompactSessionValidation(t *testing.T) {
	for _, test := range []struct {
		protocol, mode, strategy, fallback string
		valid                              bool
	}{
		{"codex", "summary", "new_session", "", true},
		{"codex", "native", "codex", "new_session", true},
		{"codex", "native", "", "new_session", false},
		{"codex", "summary", "other", "", false},
		{"openai", "summary", "codex", "", false},
	} {
		cards := map[string]ModelCapabilitySpec{"m": {AutoCompactMode: test.mode, CompactSessionStrategy: test.strategy}, "*": {CompactSessionStrategy: test.fallback}}
		cfg := Config{}
		cfg.Providers.Items = map[string]Provider{"p": {Protocol: test.protocol, ModelCapabilities: cards}}
		err := ValidateConfig(&cfg)
		if (err == nil) != test.valid || err != nil && !strings.Contains(err.Error(), "providers.items.p.model_capabilities.m.compact_session_strategy") {
			t.Errorf("%+v: %v", test, err)
		}
	}
}
