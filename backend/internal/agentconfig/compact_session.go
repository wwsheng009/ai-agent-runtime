package agentconfig

import (
	"fmt"
	"strings"
)

const (
	CompactSessionCodex   = "codex"
	CompactSessionNew     = "new_session"
	CompactSessionVersion = 1
)

func NormalizeCompactSessionStrategy(value string) (string, bool) {
	strategy := strings.ToLower(strings.TrimSpace(value))
	return strategy, strategy == "" || strategy == CompactSessionCodex || strategy == CompactSessionNew
}

func ResolveCompactSession(cards map[string]ModelCapabilitySpec, model string) (string, string) {
	for _, key := range []string{strings.TrimSpace(model), "*"} {
		card := cards[key]
		strategy, _ := NormalizeCompactSessionStrategy(card.CompactSessionStrategy)
		if strategy == "" {
			continue
		}
		if card.CompactSessionMigrated {
			return strategy, "legacy_custom"
		}
		if key == "*" {
			return strategy, "wildcard"
		}
		return strategy, "model"
	}
	return CompactSessionCodex, "default"
}

func (provider *Provider) MigrateCompactSessions() {
	if provider.CompactSessionVersion != 0 || provider.GetProtocol() != "codex" {
		return
	}
	provider.CompactSessionVersion = CompactSessionVersion
	cards := provider.ModelCapabilities
	if strings.TrimSpace(cards["*"].CompactSessionStrategy) != "" {
		return
	}
	for model, card := range cards {
		mode, _ := NormalizeAutoCompactMode(card.AutoCompactMode)
		if mode == CompactModeCustom && strings.TrimSpace(card.CompactSessionStrategy) == "" {
			card.CompactSessionStrategy = CompactSessionNew
			card.CompactSessionMigrated = true
			cards[model] = card
		}
	}
}

func (provider *Provider) validateCompactSessions(name string) error {
	for model, card := range provider.ModelCapabilities {
		path := fmt.Sprintf("providers.items.%s.model_capabilities.%s.compact_session_strategy", name, model)
		if provider.GetProtocol() != "codex" && strings.TrimSpace(card.CompactSessionStrategy) != "" {
			return fmt.Errorf("%s: requires codex protocol", path)
		}
		mode, _ := NormalizeAutoCompactMode(card.AutoCompactMode)
		strategy, _ := ResolveCompactSession(provider.ModelCapabilities, model)
		policy := card.SessionPolicy.WithDefaults(provider.ModelCapabilities["*"].SessionPolicy)
		if err := policy.Validate(strategy); err != nil {
			return fmt.Errorf("providers.items.%s.model_capabilities.%s.%w", name, model, err)
		}
		if strategy == CompactSessionNew && mode == CompactModeNative {
			return fmt.Errorf("%s: %s cannot use new_session", path, mode)
		}
	}
	return nil
}
