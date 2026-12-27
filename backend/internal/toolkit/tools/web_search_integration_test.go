package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/searchconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

func searchReply(r *http.Request, status int, data string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Request: r, Body: io.NopCloser(strings.NewReader(data))}, nil
}

func TestWebSearchDeepSeekContract(t *testing.T) {
	tool := newAPITestTool(t, "deepseek", map[string]string{"DEEPSEEK_SEARCH_API_KEY": "test-search-key"}, func(c *runtimecfg.RuntimeConfig) {
		c.WebSearch.DefaultCount = 4
		c.WebSearch.API.DeepSeek.MaxResults = 3
		c.WebSearch.API.DeepSeek.SummaryLimit = 3
	})
	tool.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.String() != "https://api.deepseek.com/v1/tools/search" || r.Header.Get("Authorization") != "Bearer test-search-key" {
			t.Error("wrong endpoint or authorization")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["type"] != "text" || body["need_content"] != false || body["count"] != float64(3) || !strings.HasPrefix(fmt.Sprint(body["query"]), "example site:example.org lang:zh after:") {
			t.Errorf("wrong body %v", body)
		}
		return searchReply(r, 200, `{"type":"text","results":[{"title":"example","snippet":"short","url":"https://example.org/","summary":"长摘要仅供正文","site_name":"Example","date":"2026-10-12","rerank_score":0.8,"authority":3},{"url":"https://example.org/"},{"url":"javascript:invalid"},{"url":"https://other.org/"}]}`)
	})
	result, err := tool.Execute(context.Background(), map[string]any{"query": "example", "allowed_domains": []any{"example.org"}, "language": "zh-CN", "time_range": "week"})
	if err != nil || !result.Success || !strings.Contains(result.Content, "长摘要") || strings.Contains(result.Content, "仅供正文") {
		t.Fatalf("unexpected response: %v %v", result, err)
	}
	sources, _ := result.Metadata["sources"].([]map[string]any)
	if len(sources) != 1 || sources[0]["snippet"] != "short" || sources[0]["authority"] != 3 || sources[0]["rerank_score"] != 0.8 || sources[0]["site_name"] != "Example" {
		t.Fatalf("metadata: %v", sources)
	}
}

func TestWebSearchActiveModelPriority(t *testing.T) {
	yes, no := true, false
	global := nativeSearchProviderConfig(false)
	global.Providers.Items["active"] = agentconfig.Provider{Enabled: true, Protocol: "openai", BaseURL: "https://active.example/v1", APIKey: "model-key", ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
		"on":      {NativeTools: agentconfig.NativeToolCapabilities{WebSearch: &agentconfig.NativeWebSearchCapability{Enabled: &yes, Supported: true}}},
		"off":     {NativeTools: agentconfig.NativeToolCapabilities{WebSearch: &agentconfig.NativeWebSearchCapability{Enabled: &no, Supported: true}}},
		"inherit": {SupportsSearchTool: &yes},
	}}
	tool := newAPITestTool(t, "deepseek,native", map[string]string{"DEEPSEEK_SEARCH_API_KEY": "adapter-key"}, nil)
	tool.providerConfig = func() *agentconfig.Config { return global }
	var calls []string
	var expectedModel string
	fail := false
	tool.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.Host)
		switch r.URL.Host {
		case "active.example":
			if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer model-key" {
				t.Error("wrong model route")
			}
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), `"model":"`+expectedModel+`"`) || !strings.Contains(string(raw), `"type":"web_search"`) {
				t.Error("wrong tool")
			}
			if fail {
				return searchReply(r, 401, `{"error":"model-key"}`)
			}
			return searchReply(r, 200, `{"output":[{"type":"message","content":[{"annotations":[{"type":"url_citation","title":"example","url":"https://example.org/"}]}]}]}`)
		case "api.deepseek.com":
			if r.Header.Get("Authorization") != "Bearer adapter-key" {
				t.Error("wrong adapter key")
			}
			return searchReply(r, 200, `{"type":"text","results":[{"title":"example","url":"https://example.org/"}]}`)
		}
		return nil, fmt.Errorf("unexpected provider")
	})
	for _, tc := range []struct {
		mode, model, hosts string
		fail               bool
	}{
		{"off", "on", "active.example", false},
		{"off", "inherit", "api.deepseek.com", false},
		{"adapters_only", "on", "api.deepseek.com", false},
		{"adapters_only", "inherit", "api.deepseek.com", false},
		{"adapters_only", "off", "api.deepseek.com", false},
		{"off", "on", "active.example", false}, // Unlock restores the opt-in.
		{"prefer", "inherit", "active.example", false},
		{"prefer", "off", "api.deepseek.com", false},
		{"prefer", "unknown", "api.deepseek.com", false},
		{"off", "on", "active.example,api.deepseek.com", true},
	} {
		calls = nil
		expectedModel = tc.model
		tool.snapshot = func() (runtimecfg.WebSearchConfig, error) {
			return runtimecfg.WebSearchConfig{Native: runtimecfg.NativeWebSearchConfig{Mode: tc.mode}}, nil
		}
		fail = tc.fail
		ctx := toolctx.WithSearchRoute(context.Background(), "active", tc.model)
		result, err := tool.Execute(ctx, map[string]any{"query": "example"})
		if err != nil || !result.Success || strings.Join(calls, ",") != tc.hosts || strings.Contains(fmt.Sprint(result), "model-key") {
			t.Fatalf("%s/%s: calls=%v err=%v", tc.mode, tc.model, calls, err)
		}
	}
}

func TestWebSearchAdaptersOnlyNeverFallsBackToNative(t *testing.T) {
	// Even an explicit native entry in the environment cannot override the lock.
	tool := newAPITestTool(t, "deepseek,brave,native", map[string]string{
		"DEEPSEEK_SEARCH_API_KEY": "adapter-key", braveDefaultKeyEnv: "brave-key",
	}, func(cfg *runtimecfg.RuntimeConfig) {
		cfg.WebSearch.Native.Mode = "adapters_only"
	})
	tool.providerConfig = func() *agentconfig.Config {
		t.Error("locked policy consulted model settings")
		return nativeSearchProviderConfig(true)
	}
	var hosts []string
	tool.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		return searchReply(r, 503, `{}`)
	})
	result, err := tool.Execute(context.Background(), map[string]any{"query": "example"})
	if err != nil || result.Success || strings.Join(hosts, ",") != "api.deepseek.com,api.search.brave.com" {
		t.Fatalf("expected only the failing adapters: calls=%v result=%v err=%v", hosts, result, err)
	}
}

func TestWebSearchAdapterCatalog(t *testing.T) {
	for _, a := range searchconfig.Catalog {
		if webSearchProviderRegistry[a.ID] == nil {
			t.Fatalf("unregistered %s", a.ID)
		}
	}
	for name := range webSearchProviderRegistry {
		if _, ok := searchconfig.Lookup(name); !ok && name != "native" {
			t.Fatalf("missing adapter %s", name)
		}
	}
}

func TestRuntimeWebSearchReloadAndErrors(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if filepath.Dir(searchconfig.Path()) != filepath.Join(home, ".aicli") {
		t.Fatal("settings are not isolated")
	}
	t.Setenv(webSearchProvidersEnv, "")
	t.Setenv("DEEPSEEK_SEARCH_API_KEY", "test-key")
	t.Setenv("WEB_SEARCH_MIN_QUALITY", "0.30")
	tool := NewRuntimeWebSearchTool(nil)
	tool.providerConfig = func() *agentconfig.Config { return nil }
	count := 0
	tool.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.deepseek.com" {
			t.Fatal("did not pick up changed settings")
		}
		var req struct{ Count int }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		count = req.Count
		if count == 2 {
			return searchReply(r, 402, `{"error":"test-key"}`)
		}
		return searchReply(r, 200, `{"type":"text","results":[{"title":"translation","url":"https://example.org","rerank_score":2.3}]}`)
	})
	for _, n := range []int{2, 7} {
		body := fmt.Sprintf(`{"providers":["deepseek"],"defaultCount":%d,"requestTimeoutMs":30000,"chainTimeoutMs":60000,"maxResults":10}`, n)
		r := httptest.NewRequest("PUT", "/config/web-search", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		searchconfig.Handler("PUT")(rec, r)
		if rec.Code != 200 {
			t.Fatal(rec.Body.String())
		}
		result, err := tool.Execute(context.Background(), map[string]any{"query": "搜索词"})
		if err != nil || count != n || strings.Contains(fmt.Sprint(result), "test-key") {
			t.Fatalf("count=%d err=%v", count, err)
		}
		if n == 2 && (result.Success || result.Metadata["error_code"] != "API_PAYMENT_REQUIRED") {
			t.Fatal("missing billing diagnosis")
		}
		if n == 7 && (!result.Success || result.Metadata["source"] != "deepseek") {
			t.Fatal("reload failed")
		}
	}
}
