package searchconfig

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/config"
)

func isolatedSearchHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("DEEPSEEK_SEARCH_API_KEY", "")
	if filepath.Dir(Path()) != filepath.Join(home, ".aicli") || filepath.Dir(agentconfig.DefaultAuthStorePath()) != filepath.Dir(Path()) {
		t.Fatal("settings and credentials must be isolated")
	}
}

func TestSearchSettingsAcrossClients(t *testing.T) {
	isolatedSearchHome(t)
	call := func(method string, update *Update, status int) View {
		t.Helper()
		raw, _ := json.Marshal(update)
		req := httptest.NewRequest(method, "/config/web-search", strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		write := http.MethodPut
		if method == http.MethodPost {
			write = method
		}
		Handler(write)(rec, req)
		if rec.Code != status || strings.Contains(rec.Body.String(), "test-secret") || strings.Contains(rec.Body.String(), "apiKeyRef") {
			t.Fatalf("unexpected response or credential disclosure: status %d", rec.Code)
		}
		var v View
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := call("GET", nil, 200)
	if strings.Join(v.Providers, ",") != DefaultProviders || v.DefaultCount != 5 || v.NativeMode != "off" {
		t.Fatal("incorrect defaults")
	}
	u := Update{Settings: v.Settings, Options: Options{MaxResults: 6, SummaryLimit: 150}, APIKey: "test-secret"}
	u.Providers = []string{"deepseek", "bing"}
	u.DefaultCount = 4
	u.NativeMode = "invalid"
	call("POST", &u, 400)
	u.NativeMode = "prefer"
	call("POST", &u, 200)
	saved, err := Snapshot(config.WebSearchConfig{})
	if err != nil || saved.Native.Mode != "prefer" || saved.DefaultCount != 4 || saved.API.DeepSeek.SummaryLimit != 150 || saved.API.DeepSeek.APIKeyRef == "" {
		t.Fatal("search settings not persisted", err)
	}
	key, source := Key(saved.API.DeepSeek, "")
	if key != "test-secret" || source != "store" {
		t.Fatal("key not resolved")
	}
	raw, _ := os.ReadFile(Path())
	if strings.Contains(string(raw), "test-secret") {
		t.Fatal("secret written in runtime.yaml")
	}
	u.APIKey = ""
	u.BaseURL = "https://new.example/v1"
	call("PUT", &u, 400)
	u.BaseURL = ""
	call("PUT", &u, 200)
	other := Update{Settings: v.Settings}
	other.NativeMode = "" // Older clients do not send a policy.
	call("PUT", &other, 200)
	current := call("GET", nil, 200)
	if current.Providers[0] != "bing" || current.NativeMode != "prefer" {
		t.Fatal("provider switch should preserve native policy")
	}
	for _, a := range current.Adapters {
		if a.ID == "deepseek" && (!a.Configured || a.SummaryLimit != 150) {
			t.Fatal("options lost during switch")
		}
	}
	for _, mode := range []string{"adapters_only", "force", "off"} {
		other.NativeMode = mode
		if got := call("PUT", &other, 200).NativeMode; got != mode {
			t.Fatalf("saved policy = %q, want %q", got, mode)
		}
		other.NativeMode = ""
		call("POST", &other, 200)
		if got := call("GET", nil, 200).NativeMode; got != mode {
			t.Fatalf("policy after legacy save = %q, want %q", got, mode)
		}
	}
	u.APIKey = "test-secret-two"
	u.BaseURL = "https://new.example/v1"
	call("POST", &u, 200)
	if _, err := agentconfig.LoadProviderAuth(saved.API.DeepSeek.APIKeyRef); err == nil {
		t.Fatal("old managed credential not retired")
	}
	u.BaseURL, u.APIKey, u.ResetKey = "", "", true
	call("PUT", &u, 200)
	final, err := Snapshot(config.WebSearchConfig{})
	if err != nil || final.API.DeepSeek.APIKeyRef != "" || final.API.DeepSeek.BaseURL != "https://api.deepseek.com/v1" {
		t.Fatal("reset failed", err)
	}
}

func TestSearchSettingsValidationAndPreservation(t *testing.T) {
	isolatedSearchHome(t)
	if err := os.MkdirAll(filepath.Dir(Path()), 0700); err != nil {
		t.Fatal(err)
	}
	raw := []byte("# keep comment\nother: unrelated\nwebSearch:\n  native:\n    mode: prefer\n  api:\n    deepseek:\n      apiKeyRef: missing\n")
	if err := os.WriteFile(Path(), raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEEPSEEK_SEARCH_API_KEY", "not-a-fallback")
	c, err := Snapshot(config.WebSearchConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if key, _ := Key(c.API.DeepSeek, "DEEPSEEK_SEARCH_API_KEY"); key != "" {
		t.Fatal("missing credential silently changed accounts")
	}
	u := Update{Settings: describe(c).Settings, Options: Options{MaxResults: 5}}
	for _, ids := range [][]string{nil, {"native"}, {"unknown"}, {"deepseek"}, {"bing", "bing"}} {
		u.Providers = ids
		if _, err := save(Path(), u); err == nil {
			t.Fatalf("should not accept %v", ids)
		}
	}
	u.Providers = []string{"deepseek"}
	u.APIKey = "test-secret"
	for _, base := range []string{"http://invalid.example", "https://name@invalid.example", "https://invalid.example/?key=value"} {
		u.BaseURL = base
		if _, err := save(Path(), u); err == nil {
			t.Fatal("accepted unsafe URL")
		}
	}
	u.BaseURL = ""
	if _, err := save(Path(), u); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(Path())
	for _, s := range []string{"keep comment", "other: unrelated", "mode: prefer"} {
		if !strings.Contains(string(out), s) {
			t.Fatal("lost unrelated settings")
		}
	}
}
