package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
)

// Only cite actual search sources/annotations. Model prose must not bypass
// the domain filter or become the snippet of an unrelated result.
func (w *WebSearchTool) searchResponses(ctx context.Context, target nativeSearchTarget, query string, count int) ([]WebSearchItem, error) {
	body, err := json.Marshal(map[string]any{
		"model": target.model, "input": query, "store": false,
		"tools":       []map[string]string{{"type": "web_search"}},
		"tool_choice": "required", "include": []string{"web_search_call.action.sources"},
		"max_output_tokens": w.native.maxTokens,
	})
	if err != nil {
		return nil, err
	}
	raw, err := w.fetchWebSearchAPI(ctx, http.MethodPost, target.endpoint+"/responses", "Responses web search", map[string]string{
		"Authorization": "Bearer " + target.apiKey, "Content-Type": "application/json",
	}, body)
	if err != nil {
		return nil, err
	}
	type link struct{ Type, URL, Title string }
	var response struct {
		Output []struct {
			Type    string
			Action  struct{ Sources []link }
			Content []struct{ Annotations []link }
		}
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, err
	}
	var citations, sources []link
	for _, item := range response.Output {
		switch item.Type {
		case "web_search_call":
			sources = append(sources, item.Action.Sources...)
		case "message":
			for _, part := range item.Content {
				for _, citation := range part.Annotations {
					if citation.Type == "url_citation" {
						citations = append(citations, citation)
					}
				}
			}
		}
	}
	var results []WebSearchItem
	seen := map[string]bool{}
	for _, source := range append(citations, sources...) {
		u, err := url.Parse(source.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || seen[source.URL] {
			continue
		}
		seen[source.URL] = true
		results = append(results, WebSearchItem{Title: source.Title, URL: source.URL})
		if len(results) >= count {
			break
		}
	}
	if len(results) == 0 {
		return nil, errors.New("Responses web search returned no citations")
	}
	return results, nil
}
