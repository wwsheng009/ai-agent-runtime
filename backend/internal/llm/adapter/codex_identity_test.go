package adapter

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/buildinfo"
)

func TestCodexIdentityOverridesAndExtensions(t *testing.T) {
	s := SessionContext{ThreadID: "child", RootID: "root", ParentThreadID: "parent", TurnID: "turn", ParentTurnID: "pt", RootTurnID: "rt", Epoch: 2, SubagentKind: "thread_spawn"}
	full := agentconfig.CodexConfig{IdentityMode: "full"}
	templates := map[string]string{"thread-id": "{provider}-{model}-{session_id}", "session-id": "bad\n", "X-Parent": "{parent_session_id}", "X-CLIENT-REQUEST-ID": "{missing}",
		"Originator": "{client}", "X-Codex-Parent-Thread-Id": "{parent_session_id}"}
	unverified := NewCodexIdentity(SessionContext{ThreadID: "child", ParentThreadID: "parent"}, full, templates, agentconfig.HeaderTemplateContext{})
	require.NoError(t, unverified.Validate(nil))
	require.Empty(t, getHeaderValueCaseInsensitive(unverified.buildHeaders(nil), "X-Codex-Parent-Thread-Id"))
	id := NewCodexIdentity(s, full, templates, agentconfig.HeaderTemplateContext{Provider: "p", Model: "m"})
	templates["thread-id"] = "modified"
	ext := map[string]any{"keep": "yes", "thread_id": "forged", "x-codex-turn-state": "bad", "x-codex-installation-id": "bad"}
	cfg := RequestConfig{Identity: id, Metadata: map[string]any{"prompt_cache_key": "scoped", "extra_body": map[string]any{"client_metadata": ext, "metadata": map[string]string{"thread_id": "bad", "key": "ok"}}}}
	a := &CodexAdapter{}
	require.NoError(t, a.ValidateRequest(cfg))
	body := a.BuildRequest(cfg)
	headers := a.BuildHeaders(AdapterConfig{RequestBody: body, Identity: id})
	require.Equal(t, "scoped", headers["Session-Id"])
	require.Equal(t, "p-m-child", getHeaderValueCaseInsensitive(headers, "Thread-Id"))
	require.Equal(t, "p-m-child", headers["X-Client-Request-Id"])
	require.Equal(t, "parent", headers["X-Parent"])
	require.Equal(t, map[string]string{"key": "ok"}, body["metadata"])
	client := body["client_metadata"].(map[string]string)
	require.Equal(t, "forged", ext["thread_id"])
	require.Equal(t, "yes", client["keep"])
	require.Equal(t, "child", client["thread_id"])
	require.Equal(t, "root", client["session_id"])
	require.NotContains(t, client, "x-codex-installation-id")
	require.NotContains(t, client, "x-codex-turn-state")
	require.Equal(t, buildinfo.Originator(), client["originator"])
	require.Equal(t, "collab_spawn", client["x-openai-subagent"])
	require.Equal(t, "parent", client["x-codex-parent-thread-id"])
	require.JSONEq(t, `{"request_kind":"turn","thread_id":"child","session_id":"root","turn_id":"turn","parent_thread_id":"parent","parent_turn_id":"pt","root_turn_id":"rt","window_id":"child:2","window_number":2,"subagent_kind":"thread_spawn"}`, client["x-codex-turn-metadata"])
	for _, k := range []string{"originator", "x-codex-window-id", "x-codex-parent-thread-id", "x-openai-subagent", "x-codex-turn-metadata"} {
		require.Equal(t, client[k], headers[k])
	}
	ext["bad"] = 1
	require.Error(t, a.ValidateRequest(cfg))
	for _, invalid := range []map[string]string{{"x-codex-window-id": "bad"}, {"Thread-Id": "a", "thread-id": "b"}} {
		require.Error(t, NewCodexIdentity(s, full, invalid, agentconfig.HeaderTemplateContext{}).Validate(nil))
	}
	for _, bad := range []string{"", "{unresolved}", "bad\r", strings.Repeat("z", 257)} {
		id = NewCodexIdentity(s, full, map[string]string{"Thread-Id": bad, "X-Client-Request-Id": "override"}, agentconfig.HeaderTemplateContext{})
		h := a.BuildHeaders(AdapterConfig{Identity: id})
		require.Equal(t, "child", h["Thread-Id"])
		require.Equal(t, "override", h["X-Client-Request-Id"])
	}
}

func TestCodexIdentityRootTurnOnWire(t *testing.T) {
	for _, tc := range []struct {
		name    string
		session SessionContext
		want    string
	}{
		{"root", SessionContext{ThreadID: "main", RootID: "main", TurnID: "first"}, "first"},
		{"next_window", SessionContext{ThreadID: "main", RootID: "main", TurnID: "next", Epoch: 1}, "next"},
		{"unverified", SessionContext{ThreadID: "main", TurnID: "first"}, ""},
		{"resumed_child", SessionContext{ThreadID: "child", RootID: "main", ParentThreadID: "main", TurnID: "next"}, ""},
		{"conflict", SessionContext{ThreadID: "main", RootID: "main", TurnID: "next", RootTurnID: "stale"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identity := NewCodexIdentity(tc.session, agentconfig.CodexConfig{IdentityMode: "full"}, nil, agentconfig.HeaderTemplateContext{})
			client := &CodexAdapter{}
			body := client.BuildRequest(RequestConfig{Identity: identity})
			headers := client.BuildHeaders(AdapterConfig{RequestBody: body, Identity: identity})
			metadata := body["client_metadata"].(map[string]string)
			header := getHeaderValueCaseInsensitive(headers, "X-Codex-Turn-Metadata")
			require.Equal(t, metadata["x-codex-turn-metadata"], header)
			require.Equal(t, tc.want, metadata["root_turn_id"])
			if tc.session.RootID == "" {
				require.Empty(t, header)
				return
			}
			var turn struct {
				RootTurnID string `json:"root_turn_id"`
			}
			require.NoError(t, json.Unmarshal([]byte(header), &turn))
			require.Equal(t, tc.want, turn.RootTurnID)
		})
	}
}

func TestCodexIdentityHeaderBudget(t *testing.T) {
	for _, n := range []int{8095, 8096, 8097} {
		h := codexTurnHeader(map[string]any{"x": strings.Repeat("a", n-8)})
		if n > 8096 {
			require.Empty(t, h)
		} else {
			require.Len(t, h, n)
			require.True(t, json.Valid([]byte(h)))
		}
	}
	h := codexTurnHeader(map[string]any{"x": "中文😀\n\u007f"})
	require.JSONEq(t, `{"x":"中文😀\n\u007f"}`, h)
	for _, b := range []byte(h) {
		require.True(t, b >= 32 && b < 127)
	}
}
