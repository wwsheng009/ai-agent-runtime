// Package privacy masks outbound message text. It never retains a mapping
// between requests or attempts to restore placeholders in model responses.
package privacy

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"

	"gopkg.in/yaml.v3"
)

// Config is the global redaction policy (providers.privacy) and the resolved
// policy for one outbound request.
type Config struct {
	Enabled bool   `yaml:"enabled" mapstructure:"enabled" json:"enabled"`
	Rules   []Rule `yaml:"rules" mapstructure:"rules" json:"rules"`
}

// ProviderConfig chooses which rule set a provider uses. The global Enabled
// switch is the default for every provider and is not inherited or overridden
// by providers; only models may explicitly override it via privacy_enabled.
type ProviderConfig struct {
	// InheritRules defaults to true unless local rules are present and the
	// field is omitted (legacy local-rule configs). When true, the provider
	// uses the global rule list instead of Rules.
	InheritRules *bool  `yaml:"inherit_rules,omitempty" mapstructure:"inherit_rules" json:"inherit_rules,omitempty"`
	Rules        []Rule `yaml:"rules,omitempty" mapstructure:"rules" json:"rules,omitempty"`
}

// UnmarshalYAML accepts the legacy inherit_global key as an alias for
// inherit_rules. The removed provider-level enabled field is ignored.
func (p *ProviderConfig) UnmarshalYAML(value *yaml.Node) error {
	var raw struct {
		InheritRules  *bool  `yaml:"inherit_rules"`
		InheritGlobal *bool  `yaml:"inherit_global"`
		Rules         []Rule `yaml:"rules"`
	}
	if err := value.Decode(&raw); err != nil {
		return err
	}
	p.InheritRules = raw.InheritRules
	if p.InheritRules == nil {
		p.InheritRules = raw.InheritGlobal
	}
	p.Rules = raw.Rules
	if p.InheritRules == nil && len(p.Rules) > 0 {
		inherit := false
		p.InheritRules = &inherit
	}
	return nil
}

// Defaults returns a fresh, editable policy. It is inactive until enabled or
// a model explicitly opts in. When the global switch is enabled it applies to
// all providers by default.
func Defaults() Config {
	return Config{Rules: []Rule{
		{Kind: "regex", Pattern: `(?i)\bBearer[ \t]+[A-Za-z0-9._~+/-]+=*`, Replacement: "[REDACTED]"},
		{Kind: "regex", Pattern: `(?i)\bskey["']?[ \t]*[:=][ \t]*["']?[^\s"',;&}]+`, Replacement: "[REDACTED]"},
		{Kind: "regex", Pattern: `(?i)\b(?:x-api-key|api[_-]?key)["']?[ \t]*[:=][ \t]*["']?[^\s"',;&}]+`, Replacement: "[REDACTED]"},
		{Kind: "regex", Pattern: `(?i)\b(?:sk|skey)-[A-Za-z0-9_-]{8,}`, Replacement: "[API_KEY]"},
		{Kind: "regex", Pattern: `(?i)\b(?:` + "auth" + `orization|proxy-` + "auth" + `orization|x-auth-token|access[_-]?token|refresh[_-]?token)["']?[ \t]*[:=][ \t]*["']?[^\s"',;&}\]]+`, Replacement: "[REDACTED]"},
		{Kind: "regex", Pattern: `(?i)\bpirten_ref:v1:[A-Za-z0-9_=-]+`, Replacement: "[REDACTED]"},
		{Kind: "regex", Pattern: `(?i)\bprivate-[A-Za-z0-9_.-]+`, Replacement: "[REDACTED]"},
	}}
}

func Global(cfg *Config) Config {
	if cfg == nil {
		return Defaults()
	}
	return cfg.Clone()
}

// InheritsGlobalRules reports whether the provider uses the global rule list.
// Omitting inherit_rules means inherit unless local rules are present; this
// keeps provider-local rules working without requiring an explicit flag.
func (p ProviderConfig) InheritsGlobalRules() bool {
	if p.InheritRules != nil {
		return *p.InheritRules
	}
	return len(p.Rules) == 0
}

// Effective resolves a provider into the policy for one request. Enabled comes
// from the global switch; rules come from the global list or provider-local
// rules. Local and global rules are never merged.
func (p ProviderConfig) Effective(global *Config) Config {
	g := Global(global)
	rules := p.Rules
	if p.InheritsGlobalRules() {
		rules = g.Rules
	}
	return Config{Enabled: g.Enabled, Rules: slices.Clone(rules)}
}

func (p ProviderConfig) Clone() ProviderConfig {
	if p.InheritRules != nil {
		v := *p.InheritRules
		p.InheritRules = &v
	}
	p.Rules = slices.Clone(p.Rules)
	return p
}

func (p ProviderConfig) Validate() error {
	_, err := compileRules(p.Rules)
	return err
}

type Rule struct {
	Kind        string `yaml:"kind" mapstructure:"kind" json:"kind"`
	Pattern     string `yaml:"pattern" mapstructure:"pattern" json:"pattern"`
	Replacement string `yaml:"replacement,omitempty" mapstructure:"replacement" json:"replacement,omitempty"`
	// Enabled defaults to true when omitted so existing configs stay active.
	Enabled *bool `yaml:"enabled,omitempty" mapstructure:"enabled" json:"enabled,omitempty"`
}

// IsEnabled reports whether a rule participates in redaction.
func (r Rule) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

func (r Rule) Clone() Rule {
	if r.Enabled != nil {
		v := *r.Enabled
		r.Enabled = &v
	}
	return r
}

func (c Config) Clone() Config {
	// Keep an explicitly cleared list as [] when returning it to the editors.
	rules := make([]Rule, len(c.Rules))
	for i, r := range c.Rules {
		rules[i] = r.Clone()
	}
	c.Rules = rules
	return c
}

func (c Config) Validate() error {
	_, err := compileRules(c.Rules)
	return err
}

type matcher struct {
	pattern     *regexp.Regexp
	replacement string
}

// Errors include the rule number, never the sensitive expression.
func compileRules(rules []Rule) ([]matcher, error) {
	matchers := make([]matcher, 0, len(rules))
	for i, r := range rules {
		if !r.IsEnabled() {
			continue
		}
		pattern := r.Pattern
		if pattern == "" {
			return nil, fmt.Errorf("privacy.rules[%d]: a non-empty pattern is required", i)
		}
		switch r.Kind {
		case "", "literal":
			pattern = regexp.QuoteMeta(pattern)
		case "regex":
		default:
			return nil, fmt.Errorf("privacy.rules[%d]: expected literal or regex", i)
		}
		re, err := regexp.Compile(pattern)
		if err != nil || re.MatchString("") {
			return nil, fmt.Errorf("privacy.rules[%d]: expected a valid Go regular expression that does not match empty text", i)
		}
		matchers = append(matchers, matcher{re, r.Replacement})
	}
	return matchers, nil
}

type requestMasker struct {
	matchers     []matcher
	placeholders map[string]string
	remaining    int
	matches      int
}

func (m *requestMasker) mask(text string) (string, error) {
	for _, rule := range m.matchers {
		if !rule.pattern.MatchString(text) {
			continue
		}
		text = rule.pattern.ReplaceAllStringFunc(text, func(match string) string {
			if match == "" || m.remaining < 0 {
				return ""
			}
			m.matches++
			value := rule.replacement
			if value == "" {
				value = m.placeholders[match]
				if value == "" {
					value = "[PRIVATE_" + strconv.Itoa(len(m.placeholders)+1) + "]"
					m.placeholders[match] = value
				}
			}
			// Bound cumulative expansion, including cascading replacements.
			if extra := len(value) - len(match); extra > 0 {
				m.remaining -= extra
				if m.remaining < 0 {
					return ""
				}
			}
			return value
		})
		if m.remaining < 0 {
			return "", fmt.Errorf("privacy replacement exceeded the request expansion limit")
		}
	}
	return text, nil
}
