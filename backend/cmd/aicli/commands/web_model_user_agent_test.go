package commands

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestHandleChatWebAPIConfigProviders_ModelUserAgent(t *testing.T) {
	path := withWebConfigTestSession(t, webConfigTestYAML)
	save := func(patch map[string]string, status int) {
		t.Helper()
		rec := postConfigJSON(t, HandleChatWebAPIConfigProviders, map[string]any{
			"name": "alpha", "model_capabilities": map[string]any{"gpt-4o": patch},
		})
		if rec.Code != status {
			t.Fatalf("patch %v: status %d, want %d; %s", patch, rec.Code, status, rec.Body.String())
		}
	}
	check := func(mode, version, ua string) {
		t.Helper()
		rec := httptest.NewRecorder()
		HandleChatWebAPIConfig(rec, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
		snap := decodeConfigSnapshot(t, rec.Body.String())
		for _, m := range configProviderByName(t, snap, "alpha").Models {
			if m.Name == "gpt-4o" {
				if !m.ReasoningModel || m.UserAgentMode != mode || m.CodexVersion != version || m.UserAgent != ua {
					t.Fatalf("expected (%q, %q, %q) with reasoning intact, got %+v", mode, version, ua, m)
				}
				return
			}
		}
		t.Fatal("missing gpt-4o in config snapshot")
	}
	save(map[string]string{"user_agent": "legacy/1"}, http.StatusOK)
	check("", "", "legacy/1")
	save(map[string]string{"user_agent_mode": "codex", "codex_version": " 0.180.0 "}, http.StatusOK)
	check("codex", "0.180.0", "")
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), "codex_version:") || strings.Contains(string(raw), "codex_cli_rs/") {
		t.Fatalf("expected only the version on disk, read error: %v", err)
	}
	save(map[string]string{"codex_version": "not-a-version"}, http.StatusBadRequest)
	save(map[string]string{"user_agent_mode": "custom", "user_agent": "bad\r\nHeader: value"}, http.StatusBadRequest)
	save(map[string]string{"user_agent_mode": "other"}, http.StatusBadRequest)
	save(map[string]string{"default_reasoning_effort": "high"}, http.StatusOK)
	check("codex", "0.180.0", "")
	save(map[string]string{"user_agent_mode": "custom", "user_agent": "0.180.0"}, http.StatusOK)
	check("custom", "", "0.180.0")
	save(map[string]string{"user_agent_mode": "inherit"}, http.StatusOK)
	check("inherit", "", "")
	save(map[string]string{"user_agent_mode": ""}, http.StatusOK)
	check("", "", "")
}
