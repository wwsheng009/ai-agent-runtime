// Package searchconfig owns the search adapter catalogue and user-level
// settings shared by the CLI, runtime server and both settings clients.
package searchconfig

import (
	"os"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/config"
)

const DefaultProviders = "bing,duckduckgo,bing_cn"

type Adapter struct {
	ID         string                                                              `json:"id"`
	Name       string                                                              `json:"name"`
	DefaultURL string                                                              `json:"defaultURL,omitempty"`
	KeyEnv     string                                                              `json:"keyEnv,omitempty"`
	Spec       func(*config.WebSearchAPIConfig) *config.WebSearchAPIProviderConfig `json:"-"`
}

type api = config.WebSearchAPIConfig
type spec = config.WebSearchAPIProviderConfig

var Catalog = []Adapter{
	{ID: "bing", Name: "Bing"},
	{ID: "duckduckgo", Name: "DuckDuckGo"},
	{ID: "bing_cn", Name: "Bing CN"},
	{"deepseek", "DeepSeek Search", "https://api.deepseek.com/v1", "DEEPSEEK_SEARCH_API_KEY", func(c *api) *spec { return &c.DeepSeek }},
	{"brave", "Brave Search", "https://api.search.brave.com", "BRAVE_API_KEY", func(c *api) *spec { return &c.Brave }},
	{"tavily", "Tavily", "https://api.tavily.com", "TAVILY_API_KEY", func(c *api) *spec { return &c.Tavily }},
	{"exa", "Exa", "https://api.exa.ai", "EXA_API_KEY", func(c *api) *spec { return &c.Exa }},
	{"perplexity", "Perplexity", "https://api.perplexity.ai", "PERPLEXITY_API_KEY", func(c *api) *spec { return &c.Perplexity }},
}

func Lookup(id string) (Adapter, bool) {
	for _, a := range Catalog {
		if a.ID == id {
			return a, true
		}
	}
	return Adapter{}, false
}

// A configured ref is exclusive. Never switch accounts on a missing ref,
// or treat a model's OAuth token as a search API key.
func Key(s spec, defaultEnv string) (string, string) {
	if ref := strings.TrimSpace(s.APIKeyRef); ref != "" {
		key, _ := agentconfig.LoadProviderAuthSecret(ref, agentconfig.AuthKeyTypeAPIKey)
		return strings.TrimSpace(key), "store"
	}
	if key := strings.TrimSpace(s.APIKey); key != "" {
		return key, "inline"
	}
	env := strings.TrimSpace(s.APIKeyEnv)
	if env == "" {
		env = defaultEnv
	}
	return strings.TrimSpace(os.Getenv(env)), "env"
}

func DefaultCount(c config.WebSearchConfig) int {
	if c.DefaultCount < 1 {
		return 5
	}
	return min(c.DefaultCount, 10)
}
