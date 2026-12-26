package agentconfig

import (
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/useragent"
	"golang.org/x/net/http/httpguts"
)

const (
	UserAgentModeInherit = "inherit"
	UserAgentModeCodex   = "codex"
	UserAgentModeCustom  = "custom"
)

// HasUserAgentConfig distinguishes an explicit inherit from an unspecified
// model. Only the latter can receive a User-Agent from a fallback model card.
func (spec ModelCapabilitySpec) HasUserAgentConfig() bool {
	return strings.TrimSpace(spec.UserAgentMode) != "" ||
		strings.TrimSpace(spec.UserAgent) != "" || strings.TrimSpace(spec.CodexVersion) != ""
}

func (spec ModelCapabilitySpec) ValidateUserAgent() error {
	mode := strings.TrimSpace(spec.UserAgentMode)
	switch mode {
	case UserAgentModeInherit:
		return nil
	case UserAgentModeCodex:
		if !useragent.ValidCodexVersion(spec.CodexVersion) {
			return fmt.Errorf("codex_version must be a version such as 0.180.0")
		}
	case "", UserAgentModeCustom:
		if mode == "" && strings.TrimSpace(spec.CodexVersion) != "" {
			return fmt.Errorf("codex_version requires user_agent_mode: codex")
		}
		if mode == UserAgentModeCustom && strings.TrimSpace(spec.UserAgent) == "" {
			return fmt.Errorf("user_agent is required for custom mode")
		}
		if !httpguts.ValidHeaderFieldValue(spec.UserAgent) {
			return fmt.Errorf("user_agent contains invalid HTTP header characters")
		}
	default:
		return fmt.Errorf("user_agent_mode must be inherit, codex or custom")
	}
	return nil
}

// ResolveUserAgent returns only the model override. Legacy user_agent values
// are literal, even if they look like a version or a generated Codex string.
func (spec ModelCapabilitySpec) ResolveUserAgent() string {
	switch strings.TrimSpace(spec.UserAgentMode) {
	case UserAgentModeCodex:
		return useragent.BuildCodexUserAgent(spec.CodexVersion, useragent.CurrentCodexUserAgentContext())
	case "", UserAgentModeCustom:
		if httpguts.ValidHeaderFieldValue(spec.UserAgent) {
			return strings.TrimSpace(spec.UserAgent)
		}
	}
	return ""
}
