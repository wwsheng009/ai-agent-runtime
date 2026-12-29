package privacy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestPrivacyOutboundProtocols(t *testing.T) {
	cfg := Config{Enabled: true, Rules: []Rule{
		{Pattern: "私人.+", Replacement: "team"},
		{Kind: "regex", Pattern: "EMP-[0-9]+"},
		{Kind: "literal", Pattern: "team", Replacement: "$1"},
	}}
	// Include typed slices, raw parts and embedded JSON as used by the adapters.
	for _, tc := range []struct {
		root string
		raw  string
	}{
		{"messages", `[{"role":"user","content":"EMP-23 私人.+"},{"role":"assistant","reasoning_content":"EMP-23","tool_calls":[{"id":"call","function":{"name":"lookup","arguments":"{\"user\":\"EMP-23\"}"}}]},{"role":"tool","content":"EMP-98"}]`},
		{"input", `[{"type":"message","content":[{"type":"input_text","text":"EMP-23 私人.+"}]},{"type":"function_call_output","output":"EMP-98"},{"type":"custom_tool_call","input":"EMP-23"}]`},
		{"messages", `[{"role":"assistant","content":[{"type":"thinking","thinking":"EMP-23 私人.+"},{"type":"tool_use","input":{"name":"EMP-23"}}]},{"role":"user","content":[{"type":"tool_result","content":[{"text":"EMP-98"}]}]}]`},
		{"contents", `[{"parts":[{"text":"EMP-23 私人.+"},{"functionCall":{"name":"lookup","args":{"field":["EMP-23"]}}},{"functionResponse":{"response":{"status":"EMP-98"}}}]}]`},
	} {
		body := map[string]any{tc.root: json.RawMessage(tc.raw), "model": "EMP-23", "tools": "EMP-23"}
		require.NoError(t, cfg.RedactMessages(body))
		data, err := json.Marshal(body[tc.root])
		require.NoError(t, err)
		require.NotContains(t, string(data), "EMP-")
		require.NotContains(t, string(data), "私人")
		require.Contains(t, string(data), "$1")
		require.Equal(t, strings.Count(tc.raw, "EMP-23"), strings.Count(string(data), "[PRIVATE_1]"))
		require.Equal(t, 1, strings.Count(string(data), "[PRIVATE_2]"))
		require.Equal(t, "EMP-23", body["model"])
		require.Equal(t, "EMP-23", body["tools"])
	}
}

func TestPrivacyPreservesHistoryAndProtocolFields(t *testing.T) {
	source := []map[string]any{
		{"role": "user", "content": []any{map[string]any{"text": "user", "image_url": "user", "data": "user"}}},
		{"type": "function_call", "name": "user", "id": "user", "arguments": `{"user":"user","n":9007199254740993}`},
		{"type": "reasoning", "encrypted_content": "user", "summary": []any{map[string]any{"text": "user"}}},
	}
	body := map[string]any{"input": source, "instructions": "user", "system": "user", "systemInstruction": map[string]string{"text": "user"}}
	cfg := Config{Rules: []Rule{{Pattern: "user", Replacement: `A"B`}}}
	before, _ := json.Marshal(body)
	require.NoError(t, cfg.RedactMessages(body))
	after, _ := json.Marshal(body)
	require.Equal(t, before, after)
	cfg.Enabled = true
	require.NoError(t, cfg.RedactMessages(body))
	require.Equal(t, "user", source[0]["content"].([]any)[0].(map[string]any)["text"])
	require.Equal(t, `A"B`, body["instructions"])
	require.Equal(t, `A"B`, body["system"])
	require.Equal(t, `A"B`, body["systemInstruction"].(map[string]any)["text"])
	data, _ := json.Marshal(body["input"])
	require.JSONEq(t, `[{"role":"user","content":[{"text":"A\"B","image_url":"user","data":"user"}]},
        {"type":"function_call","name":"user","id":"user","arguments":"{\"n\":9007199254740993,\"user\":\"A\\\"B\"}"},
        {"type":"reasoning","encrypted_content":"user","summary":[{"text":"A\"B"}]}]`, string(data))
}

func TestPrivacyInvalidRuleFailsClosed(t *testing.T) {
	for _, rule := range []Rule{{}, {Kind: "unknown", Pattern: "secret"}, {Kind: "regex", Pattern: "secret("}, {Kind: "regex", Pattern: ".*"}} {
		cfg := Config{Enabled: true, Rules: []Rule{rule}}
		err := cfg.RedactMessages(map[string]any{"input": "secret"})
		require.Error(t, err)
		require.NotContains(t, err.Error(), "secret")
		require.Error(t, cfg.Validate())
	}
}

func TestPrivacyDefaultsAndInheritance(t *testing.T) {
	globalRules := []Rule{{Kind: "literal", Pattern: "global"}}
	global := Config{Enabled: true, Rules: globalRules}
	local := ProviderConfig{InheritRules: new(false), Rules: []Rule{{Kind: "literal", Pattern: "local"}}}
	require.True(t, local.Effective(&global).Enabled, "global switch is the default for every provider")
	require.Equal(t, local.Rules, local.Effective(&global).Rules)
	defaults := ProviderConfig{}
	require.True(t, defaults.InheritsGlobalRules())
	require.Equal(t, globalRules, defaults.Effective(&global).Rules)
	legacyLocal := ProviderConfig{Rules: []Rule{{Pattern: "legacy"}}}
	require.False(t, legacyLocal.InheritsGlobalRules())
	require.Equal(t, legacyLocal.Rules, legacyLocal.Effective(&global).Rules)
	cfg := defaults.Effective(nil)
	require.False(t, cfg.Enabled)
	require.NoError(t, cfg.Validate())
	require.Equal(t, Defaults().Rules, cfg.Rules)
	cfg.Enabled = true
	for _, text := range []string{
		"Authorization: Bearer token.secret_42-abc==", "authorization: bearer secret",
		"Cookie: skey=@secret; id=ok", "SKEY=secret&keep=ok", `{"skey":"secret"}`,
		"X-API-Key: secret", "api_key=secret", "sk-proj-secret987", "skey-secret987",
	} {
		body := map[string]any{"input": "local " + text}
		require.NoError(t, cfg.RedactMessages(body))
		require.NotContains(t, body["input"], "secret")
		require.Contains(t, body["input"], "local")
	}
	require.False(t, Defaults().Enabled)
	require.Empty(t, (ProviderConfig{InheritRules: new(true)}).Effective(&Config{Enabled: true, Rules: []Rule{}}).Rules)
	var legacyInherit ProviderConfig
	require.NoError(t, yaml.Unmarshal([]byte("inherit_global: true\nenabled: true\n"), &legacyInherit))
	require.True(t, legacyInherit.InheritsGlobalRules())
	var legacyRules ProviderConfig
	require.NoError(t, yaml.Unmarshal([]byte("rules:\n  - pattern: local\n"), &legacyRules))
	require.False(t, legacyRules.InheritsGlobalRules())
	require.Equal(t, legacyRules.Rules, legacyRules.Effective(&global).Rules)
}
