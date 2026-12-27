package searchconfig

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/config"
	"gopkg.in/yaml.v3"
)

// Only the user layer may bind credentials, destinations and paid providers.
func Path() string {
	layers := agentconfig.GlobalRuntimeConfigLayerStack()
	if len(layers) == 0 || !filepath.IsAbs(layers[0].Path) {
		return ""
	}
	return layers[0].Path
}

const (
	NativeModeOff          = "off" // Default only: models can still opt in.
	NativeModePrefer       = "prefer"
	NativeModeAdaptersOnly = "adapters_only" // No model or provider-chain override.
	NativeModeForce        = "force"         // Legacy forced native attempt.
)

// NormalizeNativeMode keeps the settings view and runtime routing in sync.
func NormalizeNativeMode(value string) string {
	mode := strings.ToLower(strings.TrimSpace(value))
	switch mode {
	case NativeModePrefer, NativeModeAdaptersOnly, NativeModeForce:
		return mode
	default:
		return NativeModeOff
	}
}

type Settings struct {
	Providers        []string `json:"providers"`
	NativeMode       string   `json:"nativeMode,omitempty"`
	DefaultCount     int      `json:"defaultCount"`
	RequestTimeoutMs int      `json:"requestTimeoutMs"`
	ChainTimeoutMs   int      `json:"chainTimeoutMs"`
	Strict           bool     `json:"strictMultiQuery"`
}

type Options struct {
	BaseURL      string `json:"baseURL,omitempty"`
	MaxResults   int    `json:"maxResults,omitempty"`
	Model        string `json:"model,omitempty"`
	SummaryLimit int    `json:"summaryLimit,omitempty"`
}

type AdapterView struct {
	Adapter
	Options
	Configured bool   `json:"configured"`
	Credential string `json:"credential,omitempty"`
}

type View struct {
	Settings
	Adapters            []AdapterView `json:"adapters"`
	EnvironmentOverride bool          `json:"environmentOverride"`
}

// A save edits only the primary adapter. Other adapters retain their own
// endpoint, secret and settings. The input DTO is never used as a response.
type Update struct {
	Settings
	Options
	APIKey   string `json:"apiKey,omitempty"`
	ResetKey bool   `json:"resetKey,omitempty"`
}

func positive(n, fallback int) int {
	if n > 0 {
		return n
	}
	return fallback
}

func effectiveURL(s spec, a Adapter) string {
	if v := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/"); v != "" {
		return v
	}
	return a.DefaultURL
}

func validURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		!strings.ContainsAny(value, "?#") && !strings.Contains(value, "${")
}

func describe(c config.WebSearchConfig) View {
	v := View{Settings: Settings{
		NativeMode:       NormalizeNativeMode(c.Native.Mode),
		DefaultCount:     DefaultCount(c),
		RequestTimeoutMs: min(120000, positive(c.RequestTimeoutMs, 30000)),
		ChainTimeoutMs:   min(120000, positive(c.ChainTimeoutMs, 60000)),
		Strict:           c.StrictMultiQuery,
	}}
	for _, key := range []string{"WEB_SEARCH_PROVIDERS", "WEB_SEARCH_CHAIN_TIMEOUT_MS", "WEB_SEARCH_REQUEST_TIMEOUT_MS"} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			v.EnvironmentOverride = true
		}
	}
	seen := map[string]bool{}
	for _, id := range strings.Split(strings.ToLower(c.Providers), ",") {
		id = strings.TrimSpace(id)
		if _, ok := Lookup(id); ok && !seen[id] {
			v.Providers = append(v.Providers, id)
			seen[id] = true
		}
	}
	if len(v.Providers) == 0 {
		v.Providers = strings.Split(DefaultProviders, ",")
	}
	for _, a := range Catalog {
		item := AdapterView{Adapter: a, Configured: true}
		if a.Spec != nil {
			s := *a.Spec(&c.API)
			key, source := Key(s, a.KeyEnv)
			item.Configured, item.Credential = key != "", source
			item.BaseURL = effectiveURL(s, a)
			if !validURL(item.BaseURL) {
				item.BaseURL = ""
				item.Configured = false
			}
			item.MaxResults = min(10, positive(s.MaxResults, 10))
			if a.ID == "deepseek" {
				item.SummaryLimit = s.SummaryLimit
				if item.SummaryLimit == 0 {
					item.SummaryLimit = 500
				}
			}
			if a.ID == "perplexity" {
				item.Model = s.Model
				if item.Model == "" {
					item.Model = "sonar"
				}
			}
		}
		v.Adapters = append(v.Adapters, item)
	}
	return v
}

func read(path string) (*yaml.Node, *config.WebSearchConfig, error) {
	if path == "" {
		return nil, nil, errors.New("user configuration directory unavailable")
	}
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, nil, errors.New("cannot read runtime.yaml")
	}
	var doc yaml.Node
	var setting struct {
		Search *config.WebSearchConfig `yaml:"webSearch"`
	}
	if yaml.Unmarshal(raw, &doc) != nil || doc.Decode(&setting) != nil {
		return nil, nil, errors.New("invalid runtime.yaml")
	}
	if len(doc.Content) == 0 {
		doc.Kind = yaml.DocumentNode
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode}}
	}
	if doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, errors.New("runtime.yaml must contain a mapping")
	}
	return &doc, setting.Search, nil
}

func Snapshot(fallback config.WebSearchConfig) (config.WebSearchConfig, error) {
	_, current, err := read(Path())
	if current != nil {
		return *current, err
	}
	return fallback, err
}

func field(parent *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(parent.Content); i += 2 {
		if parent.Content[i].Value == key {
			return parent.Content[i+1]
		}
	}
	node := &yaml.Node{Kind: yaml.MappingNode}
	parent.Content = append(parent.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, node)
	return node
}

func save(path string, p Update) (View, error) {
	var empty View
	if len(p.Providers) == 0 || p.DefaultCount < 1 || p.DefaultCount > 10 || p.RequestTimeoutMs < 1 || p.RequestTimeoutMs > 120000 || p.ChainTimeoutMs < 1 || p.ChainTimeoutMs > 120000 {
		return empty, errors.New("invalid search providers, count or timeout")
	}
	seen := map[string]bool{}
	for _, id := range p.Providers {
		if _, ok := Lookup(id); !ok || seen[id] {
			return empty, errors.New("unknown or duplicate provider")
		}
		seen[id] = true
	}
	unlock := agentconfig.LockConfigFileWrite(path)
	defer unlock()
	doc, existing, err := read(path)
	if err != nil {
		return empty, err
	}
	if existing == nil {
		existing = &config.WebSearchConfig{}
	}
	c := *existing
	c.Providers = strings.Join(p.Providers, ",")
	c.DefaultCount, c.ChainTimeoutMs, c.RequestTimeoutMs, c.StrictMultiQuery = p.DefaultCount, p.ChainTimeoutMs, p.RequestTimeoutMs, p.Strict
	root := field(doc.Content[0], "webSearch")
	if root.Kind != yaml.MappingNode {
		return empty, errors.New("webSearch must be a mapping")
	}
	// Older clients omit this field. Keep pins and allowlists intact even
	// when switching policy from either settings page.
	if p.NativeMode != "" {
		if p.NativeMode != NormalizeNativeMode(p.NativeMode) {
			return empty, errors.New("invalid native search mode")
		}
		native := field(root, "native")
		if native.Kind != yaml.MappingNode {
			return empty, errors.New("webSearch.native must be a mapping")
		}
		c.Native.Mode = p.NativeMode
		if err := field(native, "mode").Encode(p.NativeMode); err != nil {
			return empty, err
		}
	}
	for key, value := range map[string]any{"providers": c.Providers, "defaultCount": c.DefaultCount, "chainTimeoutMs": c.ChainTimeoutMs, "requestTimeoutMs": c.RequestTimeoutMs, "strictMultiQuery": c.StrictMultiQuery} {
		if err := field(root, key).Encode(value); err != nil {
			return empty, err
		}
	}
	a, _ := Lookup(p.Providers[0])
	secret := strings.TrimSpace(p.APIKey)
	var oldRef, newRef string
	if a.Spec == nil {
		if secret != "" || p.ResetKey || p.BaseURL != "" {
			return empty, errors.New("this adapter does not use an API key")
		}
	} else {
		s := a.Spec(&c.API)
		base := strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
		if base == "" {
			base = a.DefaultURL
		}
		if !validURL(base) {
			return empty, errors.New("use an HTTPS base URL without credentials, query or fragment")
		}
		if p.MaxResults < 1 || p.MaxResults > 10 || len(p.Model) > 200 || strings.Contains(p.Model, "${") || p.SummaryLimit < -1 || p.SummaryLimit > 800 {
			return empty, errors.New("invalid adapter options")
		}
		oldRef = s.APIKeyRef
		switch {
		case p.ResetKey:
			if secret != "" || base != a.DefaultURL {
				return empty, errors.New("reset requires the default URL and an empty key")
			}
			s.APIKeyRef, s.APIKey, s.APIKeyEnv = "", "", ""
		case secret != "":
			// The provider auth store supports environment templates. The
			// HTTP key field must only ever be interpreted as a literal.
			if len(secret) > 8192 || strings.ContainsAny(secret, "\r\n") || strings.Contains(secret, "${") {
				return empty, errors.New("invalid key")
			}
			// New immutable reference: publishing a new endpoint and rotating its
			// key must never send the new credential to a previous destination.
			newRef = "search." + a.ID + "." + uuid.NewString()
			s.APIKeyRef, s.APIKey, s.APIKeyEnv = newRef, "", ""
		case base != effectiveURL(*s, a):
			return empty, errors.New("enter a new key when changing the API base URL")
		}
		s.BaseURL, s.MaxResults = base, p.MaxResults
		if a.ID == "perplexity" {
			s.Model = strings.TrimSpace(p.Model)
		}
		if a.ID == "deepseek" {
			s.SummaryLimit = p.SummaryLimit
		}
		key, _ := Key(*s, a.KeyEnv)
		if secret == "" && key == "" && !p.ResetKey {
			return empty, errors.New("API key required")
		}
		apiNode := field(root, "api")
		if apiNode.Kind != yaml.MappingNode {
			return empty, errors.New("webSearch.api must be a mapping")
		}
		if err := field(apiNode, a.ID).Encode(*s); err != nil {
			return empty, err
		}
	}
	data, err := yaml.Marshal(doc)
	if err != nil {
		return empty, errors.New("cannot encode runtime.yaml")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return empty, errors.New("cannot create user settings directory")
	}
	if newRef != "" {
		if err := agentconfig.SaveProviderAuth(newRef, agentconfig.ProviderAuthRecord{KeyType: agentconfig.AuthKeyTypeAPIKey, APIKey: secret}); err != nil {
			return empty, errors.New("cannot save search credential")
		}
	}
	if err := agentconfig.WriteConfigFileAtomic(path, data, 0600); err != nil {
		if newRef != "" {
			_, _ = agentconfig.DeleteProviderAuth(newRef)
		}
		return empty, errors.New("cannot save runtime.yaml")
	}
	// Never delete user-managed refs (including shared model keys).
	prefix := "search." + a.ID + "."
	if (p.ResetKey || newRef != "") && strings.HasPrefix(oldRef, prefix) && uuid.Validate(strings.TrimPrefix(oldRef, prefix)) == nil {
		_, _ = agentconfig.DeleteProviderAuth(oldRef)
	}
	return describe(c), nil
}
