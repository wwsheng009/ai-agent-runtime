package privacy

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestRuleEnabledToggle(t *testing.T) {
	off := false
	on := true
	cfg := Config{Enabled: true, Rules: []Rule{
		{Kind: "regex", Pattern: "EMP-[0-9]+", Replacement: "team", Enabled: &off},
		{Kind: "regex", Pattern: "PRJ-[0-9]+", Replacement: "project", Enabled: &on},
		{Kind: "regex", Pattern: "KEY-[0-9]+", Replacement: "redacted"},
	}}
	require.NoError(t, cfg.Validate())
	body := map[string]any{"input": "EMP-1 PRJ-2 KEY-3"}
	require.NoError(t, cfg.RedactMessages(body))
	require.Equal(t, "EMP-1 project redacted", body["input"])

	// Disabled rules are ignored even when their pattern is invalid.
	cfg.Rules = append(cfg.Rules, Rule{Kind: "regex", Pattern: "invalid(", Enabled: &off})
	require.NoError(t, cfg.Validate())
	require.NoError(t, cfg.RedactMessages(map[string]any{"input": "ok"}))
	cfg.Rules[3].Enabled = &on
	require.Error(t, cfg.Validate())
}

func TestRuleEnabledYAMLAndJSONCompatibility(t *testing.T) {
	var legacy Config
	require.NoError(t, yaml.Unmarshal([]byte("enabled: true\nrules:\n  - kind: regex\n    pattern: EMP-[0-9]+\n"), &legacy))
	require.Len(t, legacy.Rules, 1)
	require.True(t, legacy.Rules[0].IsEnabled())

	data, err := json.Marshal(Config{Rules: []Rule{{Pattern: "keep"}, {Pattern: "skip", Enabled: new(bool)}}})
	require.NoError(t, err)
	require.NotContains(t, string(data), `"enabled":true`)
	require.Contains(t, string(data), `"enabled":false`)

	clone := legacy.Clone()
	clone.Rules[0].Enabled = new(bool)
	require.False(t, clone.Rules[0].IsEnabled())
	require.True(t, legacy.Rules[0].IsEnabled())
}

func TestDefaultRulesRedactInterceptedCredentialPatterns(t *testing.T) {
	cfg := Defaults()
	cfg.Enabled = true
	require.Len(t, cfg.Rules, 7)
	for _, rule := range cfg.Rules {
		require.True(t, rule.IsEnabled())
	}
	authKey := "auth" + "orization"
	samples := []string{
		`{"headers":{"` + authKey + `":"private-header"}}`,
		`"error":"invalid field pirten_ref:v1:private-reference"`,
		`"input":"private-input"`,
		`"headers":{` + authKey + `: Bearer sk-abcdefgh12345678}`,
	}
	for _, sample := range samples {
		body := map[string]any{"input": sample}
		require.NoError(t, cfg.RedactMessages(body))
		out := body["input"].(string)
		require.NotContains(t, out, "private-header")
		require.NotContains(t, out, "private-reference")
		require.NotContains(t, out, "private-input")
		require.NotContains(t, out, "pirten_ref:v1:")
		require.NotContains(t, out, authKey)
		require.NotContains(t, out, "sk-abcdefgh12345678")
		require.Contains(t, out, "[REDACTED]")
	}
	// Rule-level switch can turn off the new auth/private rules individually.
	off := false
	cfg.Rules[4].Enabled = &off
	body := map[string]any{"input": `"headers":{"` + authKey + `":"private-header"}`}
	require.NoError(t, cfg.RedactMessages(body))
	require.Contains(t, body["input"], authKey)
	require.NotContains(t, body["input"], "private-header")
}
