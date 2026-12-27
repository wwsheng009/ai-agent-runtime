package tools

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/searchconfig"
)

// ---------------------------------------------------------------------------
// Official API providers (P2-4).
//
// Each API backend is one webSearchProviderRegistry entry (P2-1) with a
// credential-gated Available() check. Requests go through the shared
// fetchWebSearchAPI helper: sandbox check, redirect rejection, bounded read,
// and status→webSearchStatusError wrapping (Retry-After included). The default
// scrape chain is untouched: an API provider participates only when listed in
// the chain order and its credential resolves.
// ---------------------------------------------------------------------------

// webSearchAPIProviderConfig is one API provider's resolved settings.
type webSearchAPIProviderConfig struct {
	name       string
	apiKey     string
	baseURL    string
	maxResults int
	// model pins a chat-style backend's model id (P2-4 second batch:
	// Perplexity); empty for rank-only backends.
	model string
}

// available is a cheap local check (credential + endpoint), never network I/O.
func (c webSearchAPIProviderConfig) available() bool {
	if strings.TrimSpace(c.apiKey) == "" {
		return false
	}
	parsed, err := url.Parse(c.baseURL)
	return err == nil && parsed.Hostname() != "" && parsed.User == nil &&
		!strings.ContainsAny(c.baseURL, "?#") && (parsed.Scheme == "http" || parsed.Scheme == "https")
}

// effectiveCount applies the backend's per-request cap.
func (c webSearchAPIProviderConfig) effectiveCount(count int) int {
	if c.maxResults > 0 && count > c.maxResults {
		return c.maxResults
	}
	return count
}

// webSearchAPIConfigFromRuntime reads the API section nil-safely.
func webSearchAPIConfigFromRuntime(cfg *runtimecfg.RuntimeConfig) runtimecfg.WebSearchAPIConfig {
	if cfg == nil {
		return runtimecfg.WebSearchAPIConfig{}
	}
	return cfg.WebSearch.API
}

// Resolve defaults and credentials from the same catalog used by both UIs.
func resolveWebSearchAPIProviderConfig(name string, settings *runtimecfg.WebSearchAPIConfig) webSearchAPIProviderConfig {
	adapter, ok := searchconfig.Lookup(name)
	if !ok || adapter.Spec == nil {
		return webSearchAPIProviderConfig{name: name}
	}
	spec := *adapter.Spec(settings)
	apiKey, _ := searchconfig.Key(spec, adapter.KeyEnv)
	baseURL := strings.TrimSpace(spec.BaseURL)
	if baseURL == "" {
		baseURL = adapter.DefaultURL
	}
	maxResults := spec.MaxResults
	if maxResults <= 0 {
		maxResults = 10
	}
	return webSearchAPIProviderConfig{name: name, apiKey: apiKey, baseURL: baseURL, maxResults: maxResults}
}

// resolveWebSearchAPIModel resolves a chat-style provider's model id: literal
// spec.Model > provider default (Perplexity: "sonar").
func resolveWebSearchAPIModel(spec runtimecfg.WebSearchAPIProviderConfig, fallback string) string {
	if model := strings.TrimSpace(spec.Model); model != "" {
		return model
	}
	return fallback
}

// fetchWebSearchAPI performs one API-provider request through the tool's
// client: sandbox check, redirect rejection, bounded read, and non-200 →
// webSearchStatusError (label appears in the diagnostic message).
func (w *WebSearchTool) fetchWebSearchAPI(ctx context.Context, method, endpoint, label string, headers map[string]string, body []byte) ([]byte, error) {
	if err := w.checkURL(endpoint); err != nil {
		return nil, err
	}

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, err
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	client := *w.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	recordWebSearchFinalHost(ctx, resp)

	return readSearchResponse(resp, label)
}

func readSearchResponse(resp *http.Response, label string) ([]byte, error) {
	// Never put upstream error bodies (which may echo credentials) into
	// tool output, provider_errors, histories or replay events.
	if resp.StatusCode != http.StatusOK {
		return nil, webSearchHTTPStatusError(resp.StatusCode, resp.Header,
			fmt.Sprintf("%s 错误 (状态码 %d)", label, resp.StatusCode))
	}
	const maxBytes = 4 << 20
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(payload) > maxBytes {
		return nil, fmt.Errorf("%s 响应超过 4 MiB", label)
	}
	return payload, nil
}

// apiSearchLanguage normalizes the tool's language option for API providers:
// empty and "auto" omit the parameter (auto's CJK detection is a Bing-locale
// concern; API backends receive an explicit hint only).
func apiSearchLanguage(language string) string {
	trimmed := strings.TrimSpace(language)
	if trimmed == "" || strings.EqualFold(trimmed, "auto") {
		return ""
	}
	return trimmed
}
