package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

const deepseekProviderName = "deepseek"

type deepseekSearchProvider struct{ tool *WebSearchTool }

func (p deepseekSearchProvider) Name() string { return deepseekProviderName }
func (p deepseekSearchProvider) Available() bool {
	return p.tool.deepseek.available() && strings.HasPrefix(p.tool.deepseek.baseURL, "https://")
}

// Keep operators local to this adapter: the quality gate and subsequent
// providers must see the original question. Dates are calendar-day hints.
func deepseekQuery(req WebSearchRequest, now time.Time) string {
	q := strings.TrimSpace(req.Query)
	if len(req.AllowedDomains) > 0 {
		q += " site:" + strings.Join(req.AllowedDomains, " OR site:")
	}
	for _, domain := range req.BlockedDomains {
		q += " -site:" + domain
	}
	if lang := apiSearchLanguage(req.Language); lang != "" {
		primary, _, _ := strings.Cut(strings.ToLower(strings.ReplaceAll(lang, "_", "-")), "-")
		q += " lang:" + primary
	}
	var since time.Time
	switch req.TimeRange {
	case "day":
		since = now.AddDate(0, 0, -1)
	case "week":
		since = now.AddDate(0, 0, -7)
	case "month":
		since = now.AddDate(0, 0, -30)
	case "year":
		since = now.AddDate(0, 0, -365)
	}
	if !since.IsZero() {
		q += " after:" + since.Format(time.DateOnly)
	}
	return q
}

type deepseekSearchResponse struct {
	Type    string `json:"type"`
	Results []struct {
		Title       string   `json:"title"`
		URL         string   `json:"url"`
		Snippet     string   `json:"snippet"`
		Summary     string   `json:"summary"`
		Date        string   `json:"date"`
		SiteName    string   `json:"site_name"`
		RerankScore *float64 `json:"rerank_score"`
		Authority   *int     `json:"authority"`
	} `json:"results"`
}

func (p deepseekSearchProvider) Search(ctx context.Context, req WebSearchRequest) (WebSearchProviderResult, error) {
	var out WebSearchProviderResult
	if !p.Available() {
		return out, &searchProviderUnavailableError{reason: "DeepSeek Search 缺少密钥或 HTTPS 端点"}
	}
	query := deepseekQuery(req, time.Now())
	if strings.TrimSpace(req.Query) == "" || utf8.RuneCountInString(query) > 10000 {
		return out, errors.New("DeepSeek Search: query must be 1–10000 characters including filters")
	}
	cfg := p.tool.deepseek
	count := max(1, min(50, cfg.effectiveCount(req.Count)))
	body, err := json.Marshal(map[string]any{"query": query, "type": "text", "count": count, "need_content": false})
	if err != nil {
		return out, err
	}
	payload, err := p.tool.fetchWebSearchAPI(ctx, http.MethodPost, strings.TrimRight(cfg.baseURL, "/")+"/tools/search", "DeepSeek Search", map[string]string{
		"Authorization": "Bearer " + cfg.apiKey, "Content-Type": "application/json", "Accept": "application/json",
	}, body)
	if err != nil {
		return out, err
	}
	var response deepseekSearchResponse
	if json.Unmarshal(payload, &response) != nil || response.Type != "text" || response.Results == nil {
		return out, errors.New("DeepSeek Search: invalid text search response")
	}
	out.Source = p.Name()
	seen := make(map[string]bool)
	for _, item := range response.Results {
		link := strings.TrimSpace(item.URL)
		u, err := url.Parse(link)
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || seen[link] {
			continue
		}
		seen[link] = true
		summary := []rune(strings.TrimSpace(item.Summary))
		limit := p.tool.summaryLimit
		result := WebSearchItem{URL: link, Title: strings.TrimSpace(item.Title), Snippet: strings.TrimSpace(item.Snippet),
			PublishedAt: item.Date, SiteName: item.SiteName, RerankScore: item.RerankScore, Authority: item.Authority}
		if result.Snippet == "" {
			result.Snippet = string(summary[:min(len(summary), 200)])
		}
		if limit > 0 {
			result.Summary = string(summary[:min(len(summary), limit)])
		}
		out.Results = append(out.Results, result)
		if len(out.Results) >= count {
			break
		}
	}
	return out, nil
}
