package modelcard

import (
	"path"
	"regexp"
	"strings"
)

func cardMatchScore(ctx Context, modelID string, card Card) (int, bool) {
	modelScore, ok := modelMatcherScore(modelID, card.Match)
	if !ok {
		return 0, false
	}
	score := modelScore
	if len(card.Match.Protocols) > 0 {
		if !matchAnyFold(card.Match.Protocols, ctx.RuntimeProtocol, ctx.LoginProtocol) {
			return 0, false
		}
		score += 20
	}
	if len(card.Match.ProviderNames) > 0 {
		if !matchAnyFold(card.Match.ProviderNames, ctx.ProviderName) {
			return 0, false
		}
		score += 20
	}
	if len(card.Match.BaseURLContains) > 0 {
		if !containsAnyFold(ctx.BaseURL, card.Match.BaseURLContains) {
			return 0, false
		}
		score += 10
	}
	return score, true
}

func cardRecommendationScore(ctx Context, modelID string, card Card) (int, bool) {
	modelScore, ok := modelMatcherScore(modelID, card.Match)
	if !ok {
		return 0, false
	}
	score := modelScore
	if len(card.Match.ProviderNames) > 0 {
		if !matchAnyFold(card.Match.ProviderNames, ctx.ProviderName) {
			return 0, false
		}
		score += 20
	}
	if len(card.Match.BaseURLContains) > 0 {
		if !containsAnyFold(ctx.BaseURL, card.Match.BaseURLContains) {
			return 0, false
		}
		score += 10
	}
	return score, true
}

func fallbackCardMatchScore(ctx Context, card Card) (int, bool) {
	if !card.Fallback {
		return 0, false
	}
	score := 0
	if strings.TrimSpace(card.ProviderTemplate) != "" {
		if strings.TrimSpace(ctx.ProviderTemplate) == "" {
			return 0, false
		}
		if !strings.EqualFold(strings.TrimSpace(card.ProviderTemplate), strings.TrimSpace(ctx.ProviderTemplate)) {
			return 0, false
		}
		score += 30
	}
	if len(card.Match.Protocols) > 0 {
		if !matchAnyFold(card.Match.Protocols, ctx.RuntimeProtocol, ctx.LoginProtocol) {
			return 0, false
		}
		score += 20
	}
	if len(card.Match.ProviderNames) > 0 {
		if !matchAnyFold(card.Match.ProviderNames, ctx.ProviderName) {
			return 0, false
		}
		score += 20
	}
	if len(card.Match.BaseURLContains) > 0 {
		if !containsAnyFold(ctx.BaseURL, card.Match.BaseURLContains) {
			return 0, false
		}
		score += 10
	}
	return score, true
}

func modelMatcherScore(modelID string, match MatchSpec) (int, bool) {
	if matchAnyFold(match.ModelIDs, modelID) {
		return 100, true
	}
	if fuzzyMatchAnyModelID(match.ModelIDs, modelID) {
		return 90, true
	}
	if matchAnyFold(match.Aliases, modelID) {
		return 70, true
	}
	if fuzzyMatchAnyModelID(match.Aliases, modelID) {
		return 60, true
	}
	if matchAnyModelPatternFold(match.ModelPatterns, modelID) {
		return 30, true
	}
	return 0, false
}

func matchAnyFold(values []string, candidates ...string) bool {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		for _, candidate := range candidates {
			if strings.EqualFold(value, strings.TrimSpace(candidate)) {
				return true
			}
		}
	}
	return false
}

func fuzzyMatchAnyModelID(values []string, candidate string) bool {
	candidateVariants := modelIDVariants(candidate)
	if len(candidateVariants) == 0 {
		return false
	}
	for _, value := range values {
		valueVariants := modelIDVariants(value)
		for _, valueVariant := range valueVariants {
			if valueVariant == "" {
				continue
			}
			for _, candidateVariant := range candidateVariants {
				if valueVariant == candidateVariant {
					return true
				}
			}
		}
	}
	return false
}

func modelIDVariants(value string) []string {
	normalized := normalizeModelID(value)
	if normalized == "" {
		return nil
	}
	out := []string{normalized}
	add := func(candidate string) {
		candidate = normalizeModelID(candidate)
		if candidate == "" {
			return
		}
		for _, existing := range out {
			if existing == candidate {
				return
			}
		}
		out = append(out, candidate)
	}

	add(strings.TrimPrefix(normalized, "anthropic."))
	add(strings.TrimPrefix(normalized, "models/"))
	if idx := strings.LastIndex(normalized, "/"); idx >= 0 && idx+1 < len(normalized) {
		add(normalized[idx+1:])
	}
	if idx := strings.LastIndex(normalized, "."); idx >= 0 && idx+1 < len(normalized) && modelIDDotPrefixLooksNamespace(normalized[:idx]) {
		add(normalized[idx+1:])
	}
	// 区域/分组前缀（如 cn:glm-5.3、global:gpt-6-sol）：冒号前缀是网关的
	// 分组展示，不属于模型标识；剥离后作为模糊变体参与匹配（分值低于精确
	// 命中），让去掉前缀的卡片能覆盖带前缀的网关模型 ID。纯数字后缀
	//（如版本号 :0）不做前缀剥离，避免产生 "0" 之类的噪声变体。
	if idx := strings.Index(normalized, ":"); idx > 0 && idx+1 < len(normalized) {
		prefix, rest := normalized[:idx], normalized[idx+1:]
		if modelIDColonPrefixLooksNamespace(prefix) && !modelIDAllDigits(rest) {
			add(rest)
		}
	}
	for _, variant := range append([]string(nil), out...) {
		withoutVersionSuffix := strings.TrimSuffix(variant, ":0")
		add(withoutVersionSuffix)
		add(strings.TrimSuffix(withoutVersionSuffix, "-v1"))
		add(strings.TrimSuffix(variant, "-v1"))
	}
	return out
}

func modelIDDotPrefixLooksNamespace(prefix string) bool {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return false
	}
	for _, r := range prefix {
		if r >= '0' && r <= '9' {
			return false
		}
		if (r >= 'a' && r <= 'z') || r == '.' || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

// modelIDColonPrefixLooksNamespace 判断冒号前缀是否像网关的区域/分组 token
// （小写字母、数字、_、-，长度受限），用于 cn: / global: 一类前缀的剥离判定。
func modelIDColonPrefixLooksNamespace(prefix string) bool {
	if prefix == "" || len(prefix) > 32 {
		return false
	}
	for _, r := range prefix {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func modelIDAllDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func normalizeModelID(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.Trim(value, `"'`)
	value = strings.TrimPrefix(value, "models/")
	return value
}

func containsAnyFold(value string, needles []string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return false
	}
	for _, needle := range needles {
		needle = strings.ToLower(strings.TrimSpace(needle))
		if needle != "" && strings.Contains(value, needle) {
			return true
		}
	}
	return false
}

// matchAnyModelPatternFold 支持 glob 与正则两类 model_patterns：
//   - glob（如 gpt-*、gpt-[0-9]*、gpthelp/*）按完整模型 ID 及去命名空间
//     后的变体匹配，使 gpthelp/gpt-6.1-sol 这类网关模型也能命中标准 gpt
//     规则，同时避免把 gpt-* 误当成正则命中 gpthelp/foo；
//   - 正则（含 ^、$、\、(、|、+、{}、.* 等）只匹配原始完整模型 ID，保持
//     自动探测写入的精确正则卡不会泄漏到未探测的命名空间别名。
func matchAnyModelPatternFold(patterns []string, modelID string) bool {
	variants := modelIDVariants(modelID)
	if len(variants) == 0 {
		return false
	}
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		if modelPatternLooksLikeRegex(pattern) {
			if re, err := regexp.Compile("(?i)" + pattern); err == nil {
				if re.MatchString(strings.TrimSpace(modelID)) {
					return true
				}
				continue
			}
		}
		lowerPattern := strings.ToLower(pattern)
		for _, variant := range variants {
			if ok, err := path.Match(lowerPattern, variant); err == nil && ok {
				return true
			}
		}
	}
	return false
}

func modelPatternLooksLikeRegex(pattern string) bool {
	if strings.ContainsAny(pattern, `^$\()|+{}`) {
		return true
	}
	return strings.Contains(pattern, ".*")
}
