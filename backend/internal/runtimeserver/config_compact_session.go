package runtimeserver

import (
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

func prepareCompactSessionSave(current, next any, authoritative bool) {
	object := func(value any) map[string]any {
		record, _ := value.(map[string]any)
		return record
	}
	previous := configDocumentProviderItems(object(current))
	for name, raw := range configDocumentProviderItems(object(next)) {
		provider := object(raw)
		protocol, _ := provider["protocol"].(string)
		if protocol == "" {
			protocol, _ = provider["type"].(string)
		}
		if !strings.EqualFold(strings.TrimSpace(protocol), "codex") {
			continue
		}
		old := object(previous[name])
		_, versioned := provider["compact_session_version"]
		if versioned && authoritative {
			continue
		}
		cards := object(provider["model_capabilities"])
		prior := object(old["model_capabilities"])
		_, migrated := old["compact_session_version"]
		wildcard, _ := object(prior["*"])["compact_session_strategy"].(string)
		for model, value := range prior {
			before, after := object(value), object(cards[model])
			if after == nil {
				continue
			}
			if _, present := after["compact_session_strategy"]; present {
				continue
			}
			strategy, _ := before["compact_session_strategy"].(string)
			mode, _ := before["auto_compact_mode"].(string)
			if !migrated && wildcard == "" && strategy == "" && strings.EqualFold(strings.TrimSpace(mode), agentconfig.CompactModeCustom) {
				strategy = agentconfig.CompactSessionNew
			}
			if strategy != "" {
				after["compact_session_strategy"] = strategy
			}
		}
		if !versioned {
			for _, value := range cards {
				card := object(value)
				mode, _ := card["auto_compact_mode"].(string)
				if migrated || card["compact_session_strategy"] != nil || strings.EqualFold(strings.TrimSpace(mode), agentconfig.CompactModeCustom) {
					provider["compact_session_version"] = agentconfig.CompactSessionVersion
					break
				}
			}
		}
	}
}
