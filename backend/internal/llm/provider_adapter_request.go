package llm

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/providercompat"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelcard"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// RequestView binds the semantic input to one resolved target. Project it
// again on a route change; never feed the previous target's JSON back in.
type RequestView struct {
	Session                 SessionContext
	Codex                   agentconfig.CodexConfig
	Templates               map[string]string
	HeaderContext           agentconfig.HeaderTemplateContext
	ProviderName            string
	ReplayScope             string `json:"-"`
	Protocol                string
	BaseURL                 string
	APIPath                 string
	CompatibilityProfile    string
	RequestedModel          string
	Model                   string
	SupportsMaxOutputTokens *bool
	ModelCapabilities       map[string]agentconfig.ModelCapabilitySpec

	History  []types.Message
	Messages []map[string]interface{} // compatibility boundary: legacy Chat only
	Tools    []types.ToolDefinition
	Metadata map[string]interface{}

	ReasoningEffort        string
	ReasoningEffortBudgets map[string]int
	ReasoningModel         bool
	Thinking               *ThinkingConfig
	Stream                 bool
	MaxTokens              int
	Temperature            float64
	Timeout                time.Duration
	ImplicitBudget         bool
}

type providerAdapterRequestInput = RequestView

// Older providers may not have persisted the wire capabilities yet. Never
// import tools or change routing when looking up Responses defaults.
var codexModelCards = sync.OnceValue(func() *modelcard.Catalog {
	catalog, _, _ := modelcard.LoadSources([]modelcard.Source{modelcard.BuiltinSource()}, false)
	return catalog
})

// ConfigureCodexResponses is shared by runtime, gateway and direct CLI turns.
// A local output reservation is not a request to limit Responses generation.
func ConfigureCodexResponses(config *adapter.RequestConfig, spec agentconfig.ModelCapabilitySpec, supportsMax *bool, implicitBudget bool) {
	if supportsMax != nil && !*supportsMax {
		if config.Metadata == nil {
			config.Metadata = make(map[string]any)
		}
		config.Metadata[codexSupportsMaxOutputTokensMetadataKey] = false
	}
	lite := spec.UseResponsesLite
	if lite == nil {
		card, _ := codexModelCards().Resolve(modelcard.Context{RuntimeProtocol: "codex"}, config.Model)
		lite = card.UseResponsesLite
	}
	config.UseResponsesLite = lite != nil && *lite
	if !config.UseResponsesLite && !config.CodexCLIProfile {
		return
	}
	if strings.TrimSpace(config.ReasoningEffort) == "" {
		config.ReasoningEffort = strings.TrimSpace(spec.DefaultReasoningEffort)
	}
	if implicitBudget && supportsMax == nil && config.Metadata[codexSupportsMaxOutputTokensMetadataKey] == nil {
		config.MaxTokens = 0
	}
}

func buildProviderAdapterRequest(input providerAdapterRequestInput) adapter.RequestConfig {
	return input.Project()
}

func (input RequestView) Project() adapter.RequestConfig {
	metadata := map[string]any(types.Metadata(input.Metadata).Clone())
	protocol := strings.ToLower(strings.TrimSpace(input.Protocol))
	compatCtx := providercompat.Context{
		ProviderName:            input.ProviderName,
		Protocol:                input.Protocol,
		BaseURL:                 input.BaseURL,
		APIPath:                 input.APIPath,
		Profile:                 input.CompatibilityProfile,
		Model:                   input.Model,
		SupportsMaxOutputTokens: input.SupportsMaxOutputTokens,
		ConfiguredCapabilities:  input.ModelCapabilities,
	}
	modelCapabilities := providercompat.MergeCapabilities(compatCtx, input.ModelCapabilities)
	var capability agentconfig.ModelCapabilitySpec
	var hasCapability bool
	if protocol == "codex" {
		capability, hasCapability = ResolveCodexWireCapability(input.RequestedModel, input.Model, modelCapabilities)
	} else {
		capability, hasCapability = ResolveModelCapabilitySpec(input.Model, modelCapabilities)
	}
	compat := providercompat.NewChain(compatCtx)

	messages := input.Messages
	if protocol == "codex" {
		input.History = codexWindowInput(input.History)
	}
	if input.History != nil {
		// Legacy protocol maps keep their historical sanitizers, but a
		// canonical request must not silently lose calls or invent results.
		exchanges, err := historyguard.IndexToolExchanges(input.History)
		if err != nil {
			return adapter.RequestConfig{ProjectionError: err}
		}
		hint := strings.TrimSpace(input.ProviderName)
		// Gemini compares the provider and model independently for signed
		// replay. A model name is not a provider identity.
		if hint == "" && protocol != "gemini" {
			hint = input.Model
		}
		messages = make([]map[string]any, 0, len(input.History))
		var geminiResults []map[string]any
		var geminiIDs []string
		for i, msg := range input.History {
			if protocol == "codex" && codexContextStage(msg) == "correction" {
				continue
			}
			if msg.Metadata.GetString("compact_mode", "") == "native" && msg.Metadata.GetString(types.MetadataKeyContextStage, "") == "compaction" {
				scope := msg.Metadata.GetString("compact_replay_scope", "")
				// Two missing scopes are not proof of a shared account.
				if protocol != "codex" || scope == "" || scope != input.ReplayScope {
					if !msg.Metadata.GetBool("portable_checkpoint", false) || strings.TrimSpace(msg.Content) == "" || msg.Content == remoteCompactPlaceholder {
						return adapter.RequestConfig{ProjectionError: fmt.Errorf("message %d: native checkpoint has no portable summary; keep the original route", i)}
					}
					msg = *types.NewUserMessage(msg.Content)
				}
			}
			if ref, ok := exchanges[i]; ok && protocol == "gemini" {
				// IndexToolExchanges guarantees a complete, contiguous batch.
				// Keep the model turn last until all responses are ready, then
				// emit one user turn in call order (IDs may be absent).
				calls := input.History[ref.Message].ToolCalls
				if i == ref.Message+1 {
					geminiResults = make([]map[string]any, len(calls))
					geminiIDs = geminiFunctionCallIDs(messages[len(messages)-1]["parts"])
				}
				id := msg.ToolCallID
				if ref.Call < len(geminiIDs) {
					id = geminiIDs[ref.Call]
				}
				geminiResults[ref.Call] = geminiFunctionResponsePart(calls[ref.Call].Name, id, msg.Content)
				if i == ref.Message+len(calls) {
					messages = append(messages, map[string]any{"role": "user", "parts": geminiResults})
				}
				continue
			}
			if msg.Role == "user" && len(msg.ContentParts) > 0 {
				if parts, err := projectImageParts(protocol, msg); err != nil {
					return adapter.RequestConfig{ProjectionError: fmt.Errorf("message %d: %w", i, err)}
				} else if parts != nil {
					messages = append(messages, parts)
					continue
				}
			}
			messages = append(messages, projectRuntimeMessage(msg, protocol, hint, input.Model, input.ReplayScope))
		}
	}
	switch protocol {
	case "codex":
		before := len(messages)
		messages = sanitizeCodexProtocolMessages(messages)
		if dropped := before - len(messages); dropped > 0 {
			metadata["tool_replay_sanitized"] = true
			metadata["tool_replay_dropped_messages"] = dropped
		}
		if !compat.SupportsMaxOutputTokens() {
			metadata[codexSupportsMaxOutputTokensMetadataKey] = false
		}
	case "openai":
		before := len(messages)
		messages = sanitizeOpenAICompatibleProtocolMessages(messages)
		if dropped := before - len(messages); dropped > 0 {
			metadata["tool_replay_sanitized"] = true
			metadata["tool_replay_dropped_messages"] = dropped
		}
		before = len(messages)
		messages = compat.NormalizeOpenAICompatibleMessages(messages)
		if merged := before - len(messages); merged > 0 {
			metadata["provider_compat_system_messages_merged"] = merged
		}
	case "anthropic":
		before := len(messages)
		messages = sanitizeAnthropicProtocolMessages(messages)
		if dropped := before - len(messages); dropped > 0 {
			metadata["tool_replay_sanitized"] = true
			metadata["tool_replay_dropped_messages"] = dropped
		}
		messages = compat.NormalizeAnthropicCompatibleMessages(messages)
	}

	// Tool definitions are part of the provider prompt-cache prefix. Never use a
	// per-request execution decision (compact/disable_tools/tool_choice) to remove
	// or rewrite that prefix. Callers that need a no-tool operation must express
	// it through tool_choice while retaining the frozen session surface.
	omitTools := metadataBool(metadata[MetadataKeyOmitTools])
	if omitTools {
		input.Tools = nil
		OmitToolFields(metadata)
	} else if metadataDisablesTools(metadata) {
		if _, exists := metadata["tool_choice"]; !exists {
			metadata["tool_choice"] = "none"
		}
	}
	input.Tools = slices.Clone(input.Tools)
	for i := range input.Tools {
		tool := &input.Tools[i]
		tool.Parameters = types.CloneJSONMap(tool.Parameters)
		tool.Metadata = types.CloneJSONMap(tool.Metadata)
	}
	var tools interface{}
	isTitle := metadata[MetadataKeyInternalOperation] == titleOperation
	if isTitle {
		// Never import the chat surface or synthesize native tools (e.g. images).
		if protocol == "codex" && input.Session.ThreadSource == titleOperation && len(input.Tools) == 1 && input.Tools[0].Name == titleTool {
			tools = BuildToolDefinitionsForRequest(input.Tools, protocol, input.Model, nil, false)
		}
	} else if !omitTools && metadata[MetadataKeyInternalOperation] == HandoffOperation {
		tools = BuildToolDefinitionsForRequest(input.Tools, protocol, input.Model, nil, false)
	} else if !omitTools && (len(input.Tools) > 0 || CodexImageGenerationEnabled(input.Protocol, input.Model, modelCapabilities)) {
		tools = BuildToolDefinitionsForRequestWithImageOptions(
			input.Tools,
			input.Protocol,
			input.Model,
			modelCapabilities,
			false,
			CodexImageGenerationOptionsFromMetadata(metadata),
		)
	}

	reasoningConfig := resolveRequestReasoningConfig(input.ReasoningEffort, input.Thinking, input.Metadata)
	// Model-card efforts describe selectable/default values. Do not turn them
	// into a wire-level allowlist: callers may explicitly use newer or
	// provider-specific values before the local card is updated.
	requestReasoningEffort := reasoningConfig.ReasoningEffort
	reasoningModel := ReasoningModelEnabled(capability, input.ReasoningModel)
	reasoningEffortBudgets := input.ReasoningEffortBudgets
	if len(reasoningEffortBudgets) == 0 && hasCapability {
		reasoningEffortBudgets = capability.ReasoningEffortBudgets
	}

	// Resolve/clamp MaxTokens with Claude Code-style default/upperLimit logic.
	// Positive request budgets are only clamped to the hard ceiling; zero/unset
	// budgets fall back to the capped model default (8k) unless env overrides.
	// Internal callers can set MetadataKeyOmitMaxTokens to suppress that default
	// and leave max_tokens absent from the wire request. An explicit positive
	// budget still wins over the omit flag.
	maxTokens := 0
	reservation, _ := metadata[MetadataKeyOutputReservation].(int)
	implicitBudget := isTitle || input.ImplicitBudget
	if reservation > 0 && reservation == input.MaxTokens {
		_, envOverride := readMaxOutputTokensEnv()
		implicitBudget = !envOverride
	}
	if input.MaxTokens > 0 {
		maxTokens = CapRequestMaxTokens(input.Protocol, input.Model, input.MaxTokens, capability, hasCapability, 0)
	} else if !metadataOmitsMaxTokens(metadata) {
		resolved := ResolveRequestMaxTokens(input.Protocol, input.Model, 0, capability, hasCapability, 0)
		maxTokens = resolved.Default
		implicitBudget = resolved.Implicit
	}

	var identity adapter.CodexIdentityMetadata
	if protocol == "codex" && isTitle {
		identity = adapter.NewCodexTitleIdentity(input.Session, input.Codex, input.Templates, input.ProviderName, input.Model)
	} else if protocol == "codex" {
		input.HeaderContext.Provider, input.HeaderContext.Model = input.ProviderName, input.Model
		identity = adapter.NewCodexIdentity(input.Session, input.Codex, input.Templates, input.HeaderContext)
	}
	config := adapter.RequestConfig{
		Identity:               identity,
		Model:                  input.Model,
		Messages:               messages,
		Stream:                 input.Stream,
		MaxTokens:              maxTokens,
		ReasoningEffort:        requestReasoningEffort,
		ReasoningEffortBudgets: maps.Clone(reasoningEffortBudgets),
		ReasoningModel:         reasoningModel,
		Thinking:               reasoningConfig.Thinking,
		Temperature:            input.Temperature,
		Functions:              tools,
		ToolChoice:             metadata["tool_choice"],
		StopSequences:          providerAdapterStopSequences(metadata),
		Timeout:                input.Timeout,
		Metadata:               metadata,
	}
	if protocol == "codex" {
		config.CodexCLIProfile = input.Codex.RequestProfile == "cli"
		config.StripCodexInternal = !input.Codex.InternalReplayEnabled(input.BaseURL, input.APIPath)
		ConfigureCodexResponses(&config, capability, input.SupportsMaxOutputTokens, implicitBudget)
	}
	return config
}

// Preserve a slot even when the provider omitted the ID. Local call_<index>
// placeholders are for matching results in history, not for the Gemini wire.
func geminiFunctionCallIDs(parts any) []string {
	var ids []string
	for _, part := range decodeSliceOfMaps(parts) {
		call, ok := part["functionCall"].(map[string]any)
		if !ok {
			continue
		}
		id, _ := call["id"].(string)
		ids = append(ids, id)
	}
	return ids
}

const defaultClaudeMaxOutputTokens = 128000

func looksLikeClaudeModel(model string) bool {
	normalized := strings.ToLower(strings.TrimSpace(model))
	if normalized == "" {
		return false
	}
	return strings.HasPrefix(normalized, "claude-") ||
		strings.HasPrefix(normalized, "claude.") ||
		strings.HasPrefix(normalized, "anthropic.claude") ||
		strings.Contains(normalized, ".claude-") ||
		strings.Contains(normalized, "/claude-")
}

func providerAdapterStopSequences(metadata map[string]interface{}) []string {
	if len(metadata) == 0 {
		return nil
	}
	raw, ok := metadata["stop_sequences"]
	if !ok {
		return nil
	}
	switch values := raw.(type) {
	case []string:
		return append([]string(nil), values...)
	case []interface{}:
		result := make([]string, 0, len(values))
		for _, value := range values {
			text, ok := value.(string)
			if !ok {
				continue
			}
			result = append(result, text)
		}
		return result
	default:
		return nil
	}
}

func chatToolsToToolDefinitions(tools []Tool) []types.ToolDefinition {
	if len(tools) == 0 {
		return nil
	}
	normalized := make([]types.ToolDefinition, 0, len(tools))
	for _, tool := range tools {
		normalized = append(normalized, types.ToolDefinition{
			Name:        tool.Function.Name,
			Description: tool.Function.Description,
			Parameters:  cloneDeepMapStringAny(tool.Function.Parameters),
			Metadata:    cloneDeepMapStringAny(tool.Metadata),
		})
	}
	return normalized
}
