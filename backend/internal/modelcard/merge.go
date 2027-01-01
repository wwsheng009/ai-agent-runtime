package modelcard

import (
	"reflect"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

func MergeCapability(existing, remote, card, compat agentconfig.ModelCapabilitySpec) agentconfig.ModelCapabilitySpec {
	var merged agentconfig.ModelCapabilitySpec
	merged.SessionPolicy = existing.SessionPolicy.Clone()
	merged.CompactSessionStrategy = existing.CompactSessionStrategy
	merged.CompactSessionMigrated = existing.CompactSessionMigrated
	// Outbound privacy is local policy, never a capability advertised by a model.
	if existing.PrivacyEnabled != nil {
		merged.PrivacyEnabled = new(*existing.PrivacyEnabled)
	}
	fillCapabilityMissing(&merged, existing)
	fillCapabilityMissing(&merged, remote)
	fillCapabilityMissing(&merged, card)
	fillCapabilityMissing(&merged, compat)
	return merged
}

// MergeCapabilityPreferCard makes card-managed fields authoritative, then keeps
// any remaining provider-local fields that the card does not set.
func MergeCapabilityPreferCard(card, existing agentconfig.ModelCapabilitySpec) agentconfig.ModelCapabilitySpec {
	card.PrivacyEnabled = existing.PrivacyEnabled
	card.SessionPolicy = existing.SessionPolicy
	card.CompactSessionStrategy = existing.CompactSessionStrategy
	card.CompactSessionMigrated = existing.CompactSessionMigrated
	// Refresh may discover support, but must not undo a local opt-out.
	if existing.SupportsRemoteCompact != nil && !*existing.SupportsRemoteCompact {
		card.SupportsRemoteCompact = nil
	}
	if existing.UseResponsesLite != nil {
		card.UseResponsesLite = nil
	}
	return MergeCapability(card, existing, agentconfig.ModelCapabilitySpec{}, agentconfig.ModelCapabilitySpec{})
}

// MergeCapabilityPreferRemote makes endpoint-declared fields authoritative, then
// keeps any remaining provider-local fields the endpoint does not declare.
//
// 用于「刷新模型元数据」（aicli provider refresh-models / 重新拉取 /models）：
// 端点能声明的字段（input_modalities / reasoning_* / max_context_tokens /
// max_tokens）以端点为权威，可以覆盖配置里由兜底 model card 或旧端点写下的
// 过期值；端点没有的字段（native_tools / auto_compact_* /
// replay_reasoning_content / compact_reasoning_effort ...）保留本地配置。
//
// 与 login 语义（MergeCapability 的 existing 优先）相反：login 期间不动用户
// 已保存的显式配置，刷新命令才做覆盖。
func MergeCapabilityPreferRemote(remote, existing agentconfig.ModelCapabilitySpec) agentconfig.ModelCapabilitySpec {
	remote.PrivacyEnabled = existing.PrivacyEnabled
	remote.SessionPolicy = existing.SessionPolicy
	remote.CompactSessionStrategy = existing.CompactSessionStrategy
	remote.CompactSessionMigrated = existing.CompactSessionMigrated
	if existing.SupportsRemoteCompact != nil && !*existing.SupportsRemoteCompact {
		remote.SupportsRemoteCompact = nil
	}
	return MergeCapability(remote, existing, agentconfig.ModelCapabilitySpec{}, agentconfig.ModelCapabilitySpec{})
}

func CloneCapabilitySpec(input agentconfig.ModelCapabilitySpec) agentconfig.ModelCapabilitySpec {
	input.SessionPolicy = input.SessionPolicy.Clone()
	if input.PrivacyEnabled != nil {
		input.PrivacyEnabled = new(*input.PrivacyEnabled)
	}
	if len(input.InputModalities) > 0 {
		input.InputModalities = append([]string(nil), input.InputModalities...)
	}
	if len(input.ReasoningEfforts) > 0 {
		input.ReasoningEfforts = append([]string(nil), input.ReasoningEfforts...)
	}
	if len(input.ReasoningEffortBudgets) > 0 {
		budgets := make(map[string]int, len(input.ReasoningEffortBudgets))
		for key, value := range input.ReasoningEffortBudgets {
			budgets[key] = value
		}
		input.ReasoningEffortBudgets = budgets
	}
	if input.NativeTools.WebSearch != nil {
		webSearch := *input.NativeTools.WebSearch
		if webSearch.Enabled != nil {
			enabled := *webSearch.Enabled
			webSearch.Enabled = &enabled
		}
		input.NativeTools.WebSearch = &webSearch
	}
	if input.SupportsSearchTool != nil {
		supports := *input.SupportsSearchTool
		input.SupportsSearchTool = &supports
	}
	if input.PreferWebsockets != nil {
		prefer := *input.PreferWebsockets
		input.PreferWebsockets = &prefer
	}
	if input.UseResponsesLite != nil {
		input.UseResponsesLite = new(*input.UseResponsesLite)
	}
	if input.SupportsRemoteCompact != nil {
		input.SupportsRemoteCompact = new(*input.SupportsRemoteCompact)
	}
	return input
}

func fillCapabilityMissing(target *agentconfig.ModelCapabilitySpec, source agentconfig.ModelCapabilitySpec) {
	if target == nil || capabilityIsEmpty(source) {
		return
	}
	if len(target.InputModalities) == 0 && len(source.InputModalities) > 0 {
		target.InputModalities = append([]string(nil), source.InputModalities...)
	}
	if !target.NativeTools.ImageGeneration && source.NativeTools.ImageGeneration {
		target.NativeTools.ImageGeneration = true
	}
	if !target.NativeTools.ImagesGenerationsAPI && source.NativeTools.ImagesGenerationsAPI {
		target.NativeTools.ImagesGenerationsAPI = true
	}
	fillNativeWebSearch(target, source.NativeTools.WebSearch)
	if target.SupportsSearchTool == nil && source.SupportsSearchTool != nil {
		value := *source.SupportsSearchTool
		target.SupportsSearchTool = &value
	}
	if strings.TrimSpace(target.WebSearchToolType) == "" && strings.TrimSpace(source.WebSearchToolType) != "" {
		target.WebSearchToolType = strings.TrimSpace(source.WebSearchToolType)
	}
	if !target.ReasoningModel && source.ReasoningModel {
		target.ReasoningModel = true
	}
	// replay_reasoning_content 是端点行为声明（*bool，nil = 未声明），只补空不覆盖，
	// 与其它字段一致：显式声明必须能在 merge 中存活，否则 login / 刷新会把用户
	// 写下的契约悄悄抹掉。
	if target.ReplayReasoningContent == nil && source.ReplayReasoningContent != nil {
		value := *source.ReplayReasoningContent
		target.ReplayReasoningContent = &value
	}
	// Don't pair a mode with a lower-priority source's literal UA or version.
	if !target.HasUserAgentConfig() && source.HasUserAgentConfig() {
		target.UserAgentMode = strings.TrimSpace(source.UserAgentMode)
		target.UserAgent = strings.TrimSpace(source.UserAgent)
		target.CodexVersion = strings.TrimSpace(source.CodexVersion)
	}
	if target.PreferWebsockets == nil && source.PreferWebsockets != nil {
		value := *source.PreferWebsockets
		target.PreferWebsockets = &value
	}
	if target.UseResponsesLite == nil && source.UseResponsesLite != nil {
		target.UseResponsesLite = new(*source.UseResponsesLite)
	}
	fillInlineReasoningConfigMissing(target, source.InlineReasoning)
	if len(target.ReasoningEfforts) == 0 && len(source.ReasoningEfforts) > 0 {
		target.ReasoningEfforts = append([]string(nil), source.ReasoningEfforts...)
	}
	if len(target.ReasoningEffortBudgets) == 0 && len(source.ReasoningEffortBudgets) > 0 {
		target.ReasoningEffortBudgets = make(map[string]int, len(source.ReasoningEffortBudgets))
		for key, value := range source.ReasoningEffortBudgets {
			target.ReasoningEffortBudgets[key] = value
		}
	}
	if strings.TrimSpace(target.DefaultReasoningEffort) == "" && strings.TrimSpace(source.DefaultReasoningEffort) != "" {
		target.DefaultReasoningEffort = strings.TrimSpace(source.DefaultReasoningEffort)
	}
	if target.MaxContextTokens <= 0 && source.MaxContextTokens > 0 {
		target.MaxContextTokens = source.MaxContextTokens
	}
	if target.MaxTokens <= 0 && source.MaxTokens > 0 {
		target.MaxTokens = source.MaxTokens
	}
	if target.AutoCompactRatio <= 0 && source.AutoCompactRatio > 0 {
		target.AutoCompactRatio = source.AutoCompactRatio
	}
	if target.AutoCompactTokenLimit <= 0 && source.AutoCompactTokenLimit > 0 {
		target.AutoCompactTokenLimit = source.AutoCompactTokenLimit
	}
	if target.AutoCompactRoundLimit <= 0 && source.AutoCompactRoundLimit > 0 {
		target.AutoCompactRoundLimit = source.AutoCompactRoundLimit
	}
	if strings.TrimSpace(target.AutoCompactRoundMode) == "" && strings.TrimSpace(source.AutoCompactRoundMode) != "" {
		target.AutoCompactRoundMode = strings.TrimSpace(source.AutoCompactRoundMode)
	}
	if strings.TrimSpace(target.AutoCompactMode) == "" && strings.TrimSpace(source.AutoCompactMode) != "" {
		target.AutoCompactMode = strings.TrimSpace(source.AutoCompactMode)
	}
	if strings.TrimSpace(target.AutoCompactPrompt) == "" {
		target.AutoCompactPrompt = source.AutoCompactPrompt
	}
	if strings.TrimSpace(target.AutoCompactResumePrompt) == "" {
		target.AutoCompactResumePrompt = source.AutoCompactResumePrompt
	}
	if target.SupportsRemoteCompact == nil && source.SupportsRemoteCompact != nil {
		target.SupportsRemoteCompact = new(*source.SupportsRemoteCompact)
	}
	if strings.TrimSpace(target.CompactReasoningEffort) == "" && strings.TrimSpace(source.CompactReasoningEffort) != "" {
		target.CompactReasoningEffort = strings.TrimSpace(source.CompactReasoningEffort)
	}
}

func fillInlineReasoningConfigMissing(target *agentconfig.ModelCapabilitySpec, source *agentconfig.InlineReasoningConfig) {
	if target == nil || source == nil {
		return
	}
	if target.InlineReasoning == nil {
		target.InlineReasoning = agentconfig.CloneInlineReasoningConfig(source)
		return
	}
	current := target.InlineReasoning
	if strings.TrimSpace(current.Mode) == "" {
		current.Mode = strings.TrimSpace(source.Mode)
	}
	if len(current.Tags) == 0 && len(source.Tags) > 0 {
		current.Tags = append([]string(nil), source.Tags...)
	}
	if len(current.AnswerTags) == 0 && len(source.AnswerTags) > 0 {
		current.AnswerTags = append([]string(nil), source.AnswerTags...)
	}
	if strings.TrimSpace(current.UnclosedPolicy) == "" {
		current.UnclosedPolicy = strings.TrimSpace(source.UnclosedPolicy)
	}
}

// fillNativeWebSearch fills the web search declaration target-first: an
// existing explicit declaration survives, missing scalar fields are borrowed,
// and a missing block is copied wholesale (nil = not declared).
func fillNativeWebSearch(target *agentconfig.ModelCapabilitySpec, source *agentconfig.NativeWebSearchCapability) {
	if target == nil || source == nil {
		return
	}
	if target.NativeTools.WebSearch == nil {
		copied := *source
		target.NativeTools.WebSearch = &copied
		return
	}
	current := target.NativeTools.WebSearch
	if !current.Supported && source.Supported {
		current.Supported = true
	}
	if strings.TrimSpace(current.ToolType) == "" {
		current.ToolType = strings.TrimSpace(source.ToolType)
	}
	if strings.TrimSpace(current.Protocol) == "" {
		current.Protocol = strings.TrimSpace(source.Protocol)
	}
}

func CapabilityFieldNames(spec agentconfig.ModelCapabilitySpec) []string {
	fields := make([]string, 0, 16)
	if len(spec.InputModalities) > 0 {
		fields = append(fields, "input_modalities")
	}
	if spec.NativeTools.ImageGeneration {
		fields = append(fields, "native_tools.image_generation")
	}
	if spec.NativeTools.ImagesGenerationsAPI {
		fields = append(fields, "native_tools.images_generations_api")
	}
	if nativeSearch := spec.EffectiveNativeWebSearch(); nativeSearch.Enabled != nil || nativeSearch.Supported ||
		nativeSearch.ToolType != "" || nativeSearch.Protocol != "" {
		fields = append(fields, "native_tools.web_search")
	}
	if spec.ReasoningModel {
		fields = append(fields, "reasoning_model")
	}
	if spec.ReplayReasoningContent != nil {
		fields = append(fields, "replay_reasoning_content")
	}
	if strings.TrimSpace(spec.UserAgentMode) != "" {
		fields = append(fields, "user_agent_mode")
	}
	if strings.TrimSpace(spec.UserAgent) != "" {
		fields = append(fields, "user_agent")
	}
	if strings.TrimSpace(spec.CodexVersion) != "" {
		fields = append(fields, "codex_version")
	}
	if spec.PrivacyEnabled != nil {
		fields = append(fields, "privacy_enabled")
	}
	if spec.PreferWebsockets != nil {
		fields = append(fields, "prefer_websockets")
	}
	if spec.UseResponsesLite != nil {
		fields = append(fields, "use_responses_lite")
	}
	if !agentconfig.InlineReasoningConfigIsEmpty(spec.InlineReasoning) {
		fields = append(fields, "inline_reasoning")
	}
	if len(spec.ReasoningEfforts) > 0 {
		fields = append(fields, "reasoning_efforts")
	}
	if len(spec.ReasoningEffortBudgets) > 0 {
		fields = append(fields, "reasoning_effort_budgets")
	}
	if strings.TrimSpace(spec.DefaultReasoningEffort) != "" {
		fields = append(fields, "default_reasoning_effort")
	}
	if spec.MaxContextTokens > 0 {
		fields = append(fields, "max_context_tokens")
	}
	if spec.MaxTokens > 0 {
		fields = append(fields, "max_tokens")
	}
	if spec.AutoCompactRatio > 0 {
		fields = append(fields, "auto_compact_ratio")
	}
	if spec.AutoCompactTokenLimit > 0 {
		fields = append(fields, "auto_compact_token_limit")
	}
	if spec.AutoCompactRoundLimit > 0 {
		fields = append(fields, "auto_compact_round_limit")
	}
	if spec.AutoCompactMessageLimit != nil {
		fields = append(fields, "auto_compact_message_limit")
	}
	if spec.AutoCompactAssistantTurnLimit != nil {
		fields = append(fields, "auto_compact_assistant_turn_limit")
	}
	if spec.AutoCompactAssistantTurnReserve != nil {
		fields = append(fields, "auto_compact_assistant_turn_reserve")
	}
	if spec.AutoCompactCallLimit != nil {
		fields = append(fields, "auto_compact_call_limit")
	}
	if spec.AutoCompactCallReserve != nil {
		fields = append(fields, "auto_compact_call_reserve")
	}
	if spec.SessionRequirements != nil {
		fields = append(fields, "session_requirements")
	}
	if strings.TrimSpace(spec.AutoCompactRoundMode) != "" {
		fields = append(fields, "auto_compact_round_mode")
	}
	if strings.TrimSpace(spec.AutoCompactMode) != "" {
		fields = append(fields, "auto_compact_mode")
	}
	if strings.TrimSpace(spec.CompactSessionStrategy) != "" {
		fields = append(fields, "compact_session_strategy")
	}
	if strings.TrimSpace(spec.AutoCompactPrompt) != "" {
		fields = append(fields, "auto_compact_prompt")
	}
	if strings.TrimSpace(spec.AutoCompactResumePrompt) != "" {
		fields = append(fields, "auto_compact_resume_prompt")
	}
	if spec.SupportsRemoteCompact != nil {
		fields = append(fields, "supports_remote_compact")
	}
	if strings.TrimSpace(spec.CompactReasoningEffort) != "" {
		fields = append(fields, "compact_reasoning_effort")
	}
	return fields
}

// CapabilitySpecsEqual reports whether two capability specs are semantically equal.
func CapabilitySpecsEqual(a, b agentconfig.ModelCapabilitySpec) bool {
	if !reflect.DeepEqual(a.SessionPolicy, b.SessionPolicy) {
		return false
	}
	if !stringSlicesEqualFoldOrder(a.InputModalities, b.InputModalities) {
		return false
	}
	if a.NativeTools.ImageGeneration != b.NativeTools.ImageGeneration ||
		a.NativeTools.ImagesGenerationsAPI != b.NativeTools.ImagesGenerationsAPI {
		return false
	}
	aNativeSearch := a.EffectiveNativeWebSearch()
	bNativeSearch := b.EffectiveNativeWebSearch()
	if !boolPointersEqual(aNativeSearch.Enabled, bNativeSearch.Enabled) ||
		aNativeSearch.Supported != bNativeSearch.Supported ||
		aNativeSearch.ToolType != bNativeSearch.ToolType ||
		aNativeSearch.Protocol != bNativeSearch.Protocol {
		return false
	}
	if a.ReasoningModel != b.ReasoningModel {
		return false
	}
	if !boolPointersEqual(a.PrivacyEnabled, b.PrivacyEnabled) ||
		!boolPointersEqual(a.ReplayReasoningContent, b.ReplayReasoningContent) {
		return false
	}
	if strings.TrimSpace(a.UserAgentMode) != strings.TrimSpace(b.UserAgentMode) ||
		strings.TrimSpace(a.UserAgent) != strings.TrimSpace(b.UserAgent) ||
		strings.TrimSpace(a.CodexVersion) != strings.TrimSpace(b.CodexVersion) ||
		!boolPointersEqual(a.PreferWebsockets, b.PreferWebsockets) ||
		!boolPointersEqual(a.UseResponsesLite, b.UseResponsesLite) {
		return false
	}
	if !inlineReasoningConfigsEqual(a.InlineReasoning, b.InlineReasoning) {
		return false
	}
	if !stringSlicesEqualFoldOrder(a.ReasoningEfforts, b.ReasoningEfforts) {
		return false
	}
	if !intMapsEqual(a.ReasoningEffortBudgets, b.ReasoningEffortBudgets) {
		return false
	}
	if strings.TrimSpace(a.DefaultReasoningEffort) != strings.TrimSpace(b.DefaultReasoningEffort) {
		return false
	}
	if a.MaxContextTokens != b.MaxContextTokens ||
		a.MaxTokens != b.MaxTokens ||
		a.AutoCompactRatio != b.AutoCompactRatio ||
		a.AutoCompactTokenLimit != b.AutoCompactTokenLimit ||
		a.AutoCompactRoundLimit != b.AutoCompactRoundLimit ||
		!boolPointersEqual(a.SupportsRemoteCompact, b.SupportsRemoteCompact) {
		return false
	}
	if strings.TrimSpace(a.AutoCompactRoundMode) != strings.TrimSpace(b.AutoCompactRoundMode) {
		return false
	}
	if strings.TrimSpace(a.AutoCompactMode) != strings.TrimSpace(b.AutoCompactMode) ||
		strings.TrimSpace(a.CompactSessionStrategy) != strings.TrimSpace(b.CompactSessionStrategy) ||
		a.AutoCompactPrompt != b.AutoCompactPrompt || a.AutoCompactResumePrompt != b.AutoCompactResumePrompt {
		return false
	}
	if strings.TrimSpace(a.CompactReasoningEffort) != strings.TrimSpace(b.CompactReasoningEffort) {
		return false
	}
	return true
}

func inlineReasoningConfigsEqual(a, b *agentconfig.InlineReasoningConfig) bool {
	left := agentconfig.NormalizeInlineReasoningConfig(a)
	right := agentconfig.NormalizeInlineReasoningConfig(b)
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	if left.Mode != right.Mode || left.UnclosedPolicy != right.UnclosedPolicy {
		return false
	}
	return stringSetEqualFold(left.Tags, right.Tags) && stringSetEqualFold(left.AnswerTags, right.AnswerTags)
}

func stringSetEqualFold(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, value := range a {
		counts[strings.ToLower(strings.TrimSpace(value))]++
	}
	for _, value := range b {
		key := strings.ToLower(strings.TrimSpace(value))
		if counts[key] == 0 {
			return false
		}
		counts[key]--
	}
	for _, count := range counts {
		if count != 0 {
			return false
		}
	}
	return true
}

func stringSlicesEqualFoldOrder(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(strings.TrimSpace(a[i]), strings.TrimSpace(b[i])) {
			return false
		}
	}
	return true
}

func boolPointersEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func intMapsEqual(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func capabilityIsEmpty(spec agentconfig.ModelCapabilitySpec) bool {
	effectiveNativeSearch := spec.EffectiveNativeWebSearch()
	return len(spec.InputModalities) == 0 &&
		!spec.NativeTools.ImageGeneration &&
		!spec.NativeTools.ImagesGenerationsAPI &&
		effectiveNativeSearch.Enabled == nil && !effectiveNativeSearch.Supported &&
		effectiveNativeSearch.ToolType == "" &&
		effectiveNativeSearch.Protocol == "" &&
		!spec.ReasoningModel &&
		spec.ReplayReasoningContent == nil &&
		!spec.HasUserAgentConfig() &&
		spec.PrivacyEnabled == nil &&
		spec.PreferWebsockets == nil &&
		spec.UseResponsesLite == nil &&
		agentconfig.InlineReasoningConfigIsEmpty(spec.InlineReasoning) &&
		len(spec.ReasoningEfforts) == 0 &&
		len(spec.ReasoningEffortBudgets) == 0 &&
		strings.TrimSpace(spec.DefaultReasoningEffort) == "" &&
		spec.MaxContextTokens == 0 &&
		spec.MaxTokens == 0 &&
		spec.AutoCompactRatio == 0 &&
		spec.AutoCompactTokenLimit == 0 &&
		spec.AutoCompactRoundLimit == 0 &&
		spec.SessionPolicy == (agentconfig.SessionPolicy{}) &&
		strings.TrimSpace(spec.AutoCompactRoundMode) == "" &&
		strings.TrimSpace(spec.AutoCompactMode) == "" &&
		strings.TrimSpace(spec.CompactSessionStrategy) == "" &&
		strings.TrimSpace(spec.AutoCompactPrompt) == "" &&
		strings.TrimSpace(spec.AutoCompactResumePrompt) == "" &&
		spec.SupportsRemoteCompact == nil &&
		strings.TrimSpace(spec.CompactReasoningEffort) == ""
}
