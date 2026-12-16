package agentconfig

import "strings"

const (
	InlineReasoningModeOff  = "off"
	InlineReasoningModeTags = "tags"
	InlineReasoningModeAuto = "auto"

	InlineReasoningUnclosedKeep      = "keep"
	InlineReasoningUnclosedToolCalls = "tool_calls"
	InlineReasoningUnclosedAlways    = "always"
)

var (
	defaultInlineReasoningTags       = []string{"analysis", "thinking", "think", "reasoning"}
	defaultInlineReasoningAnswerTags = []string{"final answer", "summary"}
)

// InlineReasoningConfig controls reclassification of non-standard thinking
// blocks embedded in assistant content (for example <analysis>...</analysis>
// or <thinking>...</thinking>) into the reasoning channel.
//
// Mode "off" (and nil) keeps legacy behavior. Mode "auto" enables the built-in
// tag vocabulary plus any explicitly configured tags; mode "tags" uses only the
// configured tags.
type InlineReasoningConfig struct {
	Mode           string   `yaml:"mode,omitempty" mapstructure:"mode" json:"mode,omitempty"`
	Tags           []string `yaml:"tags,omitempty" mapstructure:"tags" json:"tags,omitempty"`
	AnswerTags     []string `yaml:"answer_tags,omitempty" mapstructure:"answer_tags" json:"answer_tags,omitempty"`
	UnclosedPolicy string   `yaml:"unclosed_policy,omitempty" mapstructure:"unclosed_policy" json:"unclosed_policy,omitempty"`
}

// DefaultInlineReasoningTags returns a copy of the built-in reasoning tags.
func DefaultInlineReasoningTags() []string {
	return append([]string(nil), defaultInlineReasoningTags...)
}

// DefaultInlineReasoningAnswerTags returns a copy of the built-in answer
// wrapper tags.
func DefaultInlineReasoningAnswerTags() []string {
	return append([]string(nil), defaultInlineReasoningAnswerTags...)
}

// NormalizeInlineReasoningTagName canonicalizes a tag name. Both "thinking"
// and "<thinking>" (or "</thinking>") are accepted and normalized to the
// lower-case bare tag name. Internal whitespace is collapsed so tag names such
// as "final answer" remain one token.
func NormalizeInlineReasoningTagName(raw string) string {
	value := strings.TrimSpace(raw)
	value = strings.TrimPrefix(value, "<")
	value = strings.TrimPrefix(value, "/")
	value = strings.TrimSuffix(value, ">")
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

func normalizeInlineReasoningTagList(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, raw := range values {
		normalized := NormalizeInlineReasoningTagName(raw)
		if normalized == "" {
			continue
		}
		if _, exists := seen[normalized]; exists {
			continue
		}
		seen[normalized] = struct{}{}
		out = append(out, normalized)
	}
	return out
}

// NormalizeInlineReasoningTags canonicalizes, lowercases and dedupes inline
// reasoning tag names while preserving their first-seen order.
func NormalizeInlineReasoningTags(values []string) []string {
	return normalizeInlineReasoningTagList(values)
}

func unionInlineReasoningTagLists(lists ...[]string) []string {
	out := make([]string, 0)
	seen := make(map[string]struct{})
	for _, list := range lists {
		for _, raw := range list {
			normalized := NormalizeInlineReasoningTagName(raw)
			if normalized == "" {
				continue
			}
			if _, exists := seen[normalized]; exists {
				continue
			}
			seen[normalized] = struct{}{}
			out = append(out, normalized)
		}
	}
	return out
}

// CloneInlineReasoningConfig returns a detached copy of cfg.
func CloneInlineReasoningConfig(cfg *InlineReasoningConfig) *InlineReasoningConfig {
	if cfg == nil {
		return nil
	}
	cloned := *cfg
	if len(cfg.Tags) > 0 {
		cloned.Tags = append([]string(nil), cfg.Tags...)
	}
	if len(cfg.AnswerTags) > 0 {
		cloned.AnswerTags = append([]string(nil), cfg.AnswerTags...)
	}
	return &cloned
}

// NormalizeInlineReasoningConfig resolves the effective policy for runtime
// use. It returns nil when detection is disabled. Empty Mode is equivalent to
// "off"; unknown modes also fail closed to nil. For mode "auto", the built-in
// tag vocabulary is unioned with explicitly configured tags.
func NormalizeInlineReasoningConfig(cfg *InlineReasoningConfig) *InlineReasoningConfig {
	if cfg == nil {
		return nil
	}
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	switch mode {
	case "", InlineReasoningModeOff:
		return nil
	case InlineReasoningModeTags, InlineReasoningModeAuto:
	default:
		return nil
	}

	tags := normalizeInlineReasoningTagList(cfg.Tags)
	answerTags := normalizeInlineReasoningTagList(cfg.AnswerTags)
	if mode == InlineReasoningModeAuto {
		tags = unionInlineReasoningTagLists(defaultInlineReasoningTags, tags)
		answerTags = unionInlineReasoningTagLists(defaultInlineReasoningAnswerTags, answerTags)
	}
	if len(tags) == 0 && len(answerTags) == 0 {
		return nil
	}

	unclosed := strings.ToLower(strings.TrimSpace(cfg.UnclosedPolicy))
	switch unclosed {
	case InlineReasoningUnclosedKeep, InlineReasoningUnclosedToolCalls, InlineReasoningUnclosedAlways:
	default:
		unclosed = InlineReasoningUnclosedToolCalls
	}

	return &InlineReasoningConfig{
		Mode:           mode,
		Tags:           tags,
		AnswerTags:     answerTags,
		UnclosedPolicy: unclosed,
	}
}

// EffectiveInlineReasoning returns the normalized inline-reasoning policy for
// a model capability, or nil when disabled.
func (s ModelCapabilitySpec) EffectiveInlineReasoning() *InlineReasoningConfig {
	return NormalizeInlineReasoningConfig(s.InlineReasoning)
}

// InlineReasoningConfigIsEmpty reports whether cfg has no effective runtime
// behavior.
func InlineReasoningConfigIsEmpty(cfg *InlineReasoningConfig) bool {
	return NormalizeInlineReasoningConfig(cfg) == nil
}
