package llm

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/providercompat"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

var ErrRemoteCompactUnsupported = errors.New("remote compact unsupported")

// Recheck the actual route at send time: a gateway can select a different
// resource from the one that supplied the runtime's capability snapshot.
// Neither an alias nor its target may override the other's explicit opt-out.
func nativeCompactDisabled(cards map[string]agentconfig.ModelCapabilitySpec, requested, resolved string) bool {
	exact := false
	for _, name := range []string{requested, resolved} {
		if card, ok := cards[strings.TrimSpace(name)]; ok {
			exact = true
			if enabled := card.SupportsRemoteCompact; enabled != nil && !*enabled {
				return true
			}
		}
	}
	enabled := cards["*"].SupportsRemoteCompact
	return !exact && enabled != nil && !*enabled
}

type RemoteCompactRequest struct {
	Session            SessionContext `json:"-"`
	PromptCacheKey     string
	SessionID          string
	TaskID             string
	Provider           string
	Model              string
	History            []types.Message
	Tools              []types.ToolDefinition
	OmitTools          bool
	KeepRecentMessages int
	Phase              string
	TriggerTokenLimit  int
	MaxContextTokens   int
}

type RemoteCompactResponse struct {
	ReplacementHistory []types.Message
	CompactedMessages  int
	CheckpointIDs      []string
	Usage              *types.TokenUsage
	UsageSource        string
}

type RemoteCompactionProvider interface {
	RemoteCompact(ctx context.Context, req RemoteCompactRequest) (*RemoteCompactResponse, error)
}

const remoteCompactPlaceholder = "Compacted context stored remotely."

// UsesNativeReplay covers protocols with signed or opaque response blocks.
func UsesNativeReplay(protocol string) bool {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "codex", "anthropic", "gemini":
		return true
	}
	return false
}

// NativeReplayScope is local to checkpoint and reasoning metadata. Bind to the actual
// endpoint and account, not just a gateway alias. Never persist credentials
// or put the scope in provider JSON or the prompt cache key.
func NativeReplayScope(provider, model, baseURL, path, profile, account string, headers ...map[string]string) string {
	mac := hmac.New(sha256.New, []byte(account))
	_ = json.NewEncoder(mac).Encode([]string{"codex-checkpoint-v1", provider, model, baseURL, path, profile})
	// A proxy can select a different tenant even with an unchanged key.
	// Include configured headers, not dynamic transport IDs. Empty headers
	// preserve the existing scope for routes that don't configure any.
	for _, h := range headers {
		if len(h) > 0 {
			_ = json.NewEncoder(mac).Encode(h)
		}
	}
	return fmt.Sprintf("%x", mac.Sum(nil))
}

func (r *RemoteCompactResponse) bindReplayScope(scope string) {
	if r == nil {
		return
	}
	for i := range r.ReplacementHistory {
		msg := &r.ReplacementHistory[i]
		if msg.Metadata.GetString("compact_mode", "") == agentconfig.CompactModeNative {
			msg.Metadata["compact_replay_scope"] = scope
		}
		// Native responses may also contain assistant output items with IDs.
		// They need the same account binding as the encrypted checkpoint.
		if msg.Role == "assistant" {
			if block := types.GetReasoningBlock(msg.Metadata); block != nil && block.Format == "openai_responses" {
				if block.Metadata == nil {
					block.Metadata = make(map[string]any)
				}
				block.Metadata[providercompat.NativeReplayScopeKey] = scope
				types.SetReasoningBlock(msg.Metadata, block)
			}
		}
	}
}

func compactBody(config adapter.RequestConfig) map[string]interface{} {
	codexAdapter := &adapter.CodexAdapter{}
	built := codexAdapter.BuildRequest(config)

	request := map[string]interface{}{
		"model":               built["model"],
		"input":               built["input"],
		"tools":               []interface{}{},
		"parallel_tool_calls": false,
	}
	if instructions, ok := built["instructions"].(string); ok && strings.TrimSpace(instructions) != "" {
		request["instructions"] = instructions
	}
	if key, ok := built["prompt_cache_key"].(string); ok {
		if trimmed := strings.TrimSpace(key); trimmed != "" {
			request["prompt_cache_key"] = trimmed
		}
	}
	if tools, ok := built["tools"]; ok && tools != nil {
		request["tools"] = tools
	}
	if parallel, ok := built["parallel_tool_calls"]; ok {
		request["parallel_tool_calls"] = parallel
	}
	if reasoning, ok := built["reasoning"]; ok && reasoning != nil {
		request["reasoning"] = reasoning
	}
	if text, ok := built["text"]; ok && text != nil {
		request["text"] = text
	}
	if client, ok := built["client_metadata"]; ok {
		request["client_metadata"] = client
	}
	return request
}

func (req RemoteCompactRequest) buildBody(model, scope string, identity adapter.CodexIdentityMetadata, internalReplay bool) (map[string]any, error) {
	key := strings.TrimSpace(req.PromptCacheKey)
	if key == "" {
		key = PromptCacheKeyForEpoch(req.SessionID, req.Session.Epoch)
	}
	config := codexRemoteCompactAdapterRequest(model, req.History, key, scope)
	config.Identity = identity
	config.StripCodexInternal = !internalReplay
	if err := validateCodexRequest(&adapter.CodexAdapter{}, config); err != nil {
		return nil, err
	}
	return compactBody(config), nil
}

func codexRemoteCompactAdapterRequest(model string, history []types.Message, promptCacheKey, scope string) adapter.RequestConfig {
	metadata := map[string]interface{}{}
	if key := strings.TrimSpace(promptCacheKey); key != "" {
		metadata["session_id"] = key
		metadata["prompt_cache_key"] = key
	}
	// Remote compaction accepts historical projections that may contain an
	// orphaned tool result after an earlier turn was dropped. The normal model
	// request must reject that trace, but Codex's wire sanitizer has always
	// removed such results before the compact request is built. Apply that
	// narrow historical cleanup before the semantic index runs; do not weaken
	// validation for ordinary requests or for an assistant call with no result.
	view := RequestView{
		Protocol:    "codex",
		Model:       strings.TrimSpace(model),
		History:     historyguard.DropOrphanedToolResults(history),
		ReplayScope: scope,
	}
	projected := view.Project()
	return adapter.RequestConfig{
		Model: view.Model, Messages: projected.Messages, ProjectionError: projected.ProjectionError, Metadata: metadata,
	}
}

func decodeCodexRemoteCompactResponse(history []types.Message, body []byte) (*RemoteCompactResponse, error) {
	var payload map[string]interface{}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("failed to decode remote compact response: %w", err)
	}
	if err := adapter.CodexResponseFailure(payload); err != nil {
		return nil, err
	}
	// A partial response can echo user messages without the final checkpoint.
	// Do not install those as a successful replacement for the entire history.
	if status, _ := payload["status"].(string); status != "" && !strings.EqualFold(status, "completed") {
		return nil, fmt.Errorf("remote compact response not completed: %s", status)
	}

	output := canonicalizeCodexOutputItems(payload["output"])
	if len(output) == 0 {
		return nil, fmt.Errorf("remote compact response missing output items")
	}
	replacement := cloneRuntimeMessages(filterSystemMessages(history))
	addedMessages := 0
	for _, item := range output {
		if message := codexRemoteOutputItemToMessage(item); message != nil {
			replacement = append(replacement, *message)
			addedMessages++
		}
	}
	if addedMessages == 0 {
		return nil, fmt.Errorf("remote compact response produced no replayable messages")
	}
	var usage *types.TokenUsage
	if rawUsage, ok := payload["usage"]; ok {
		usage = normalizeUsageValue(rawUsage)
	}
	usageSource := ""
	if rawSource, ok := payload["usage_source"]; ok {
		usageSource = strings.TrimSpace(fmt.Sprintf("%v", rawSource))
	}
	return &RemoteCompactResponse{
		ReplacementHistory: replacement,
		CompactedMessages:  maxRemoteCompactedMessages(len(history), len(replacement)),
		Usage:              usage,
		UsageSource:        usageSource,
	}, nil
}

func codexRemoteOutputItemToMessage(item map[string]interface{}) *types.Message {
	if len(item) == 0 {
		return nil
	}
	itemType, _ := item["type"].(string)
	switch strings.ToLower(strings.TrimSpace(itemType)) {
	case "message":
		return codexRemoteMessageItemToMessage(item)
	case "compaction", "context_compaction":
		// A marker without a checkpoint must not replace the entire history.
		if encrypted, _ := item["encrypted_content"].(string); strings.TrimSpace(encrypted) == "" {
			return nil
		}
		return codexOpaqueOutputItemMessage(item)
	default:
		return nil
	}
}

func codexRemoteMessageItemToMessage(item map[string]interface{}) *types.Message {
	role := strings.ToLower(strings.TrimSpace(stringValue(item["role"])))
	content := codexOutputText(item["content"])
	switch role {
	case "assistant":
		message := types.NewAssistantMessage(content)
		if message != nil && item["id"] != nil {
			types.SetReasoningBlock(message.Metadata, reasoningBlockFromCodexOutputItems([]map[string]interface{}{item}))
		}
		return message
	case "user":
		return types.NewUserMessage(content)
	case "developer", "system":
		return types.NewSystemMessage(content)
	default:
		return nil
	}
}

func codexOpaqueOutputItemMessage(item map[string]interface{}) *types.Message {
	message := types.NewAssistantMessage(remoteCompactPlaceholder)
	if message == nil {
		return nil
	}
	message.Metadata["context_stage"] = "compaction"
	message.Metadata["compact_mode"] = agentconfig.CompactModeNative
	types.SetReasoningBlock(message.Metadata, &types.ReasoningBlock{
		Format:         "openai_responses",
		Streamable:     true,
		ReplayRequired: true,
		Visibility:     types.ReasoningVisibilityOpaque,
		Metadata: map[string]interface{}{
			reasoningMetadataCodexOutputItemsKey: []map[string]interface{}{item},
		},
	})
	return message
}

func codexOutputText(raw interface{}) string {
	parts := decodeSliceOfMaps(raw)
	if len(parts) == 0 {
		return strings.TrimSpace(stringValue(raw))
	}
	texts := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == nil {
			continue
		}
		if text, ok := part["text"].(string); ok && strings.TrimSpace(text) != "" {
			texts = append(texts, strings.TrimSpace(text))
		}
	}
	return strings.TrimSpace(strings.Join(texts, "\n"))
}

func filterSystemMessages(history []types.Message) []types.Message {
	if len(history) == 0 {
		return nil
	}
	filtered := make([]types.Message, 0, len(history))
	for _, message := range history {
		if strings.EqualFold(strings.TrimSpace(message.Role), "system") {
			filtered = append(filtered, *message.Clone())
		}
	}
	return filtered
}

func cloneRuntimeMessages(messages []types.Message) []types.Message {
	if len(messages) == 0 {
		return nil
	}
	cloned := make([]types.Message, len(messages))
	for index := range messages {
		cloned[index] = *messages[index].Clone()
	}
	return cloned
}

func maxRemoteCompactedMessages(before, after int) int {
	if before <= after {
		return 0
	}
	return before - after
}

func resolveCompactAPIPath(configuredPath, defaultPath string) string {
	configuredPath = strings.TrimSpace(configuredPath)
	if configuredPath == "" {
		return defaultPath
	}
	normalized := "/" + strings.Trim(strings.TrimSpace(configuredPath), "/")
	if strings.HasSuffix(normalized, "/compact") {
		return normalized
	}
	if strings.HasSuffix(strings.TrimSpace(defaultPath), "/compact") {
		return normalized + "/compact"
	}
	return normalized
}

func resolveCompactURL(baseURL, configuredPath, defaultPath string) string {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = "https://api.openai.com"
	}
	apiPath := resolveCompactAPIPath(configuredPath, defaultPath)
	return agentconfig.JoinBaseURLAndPath(baseURL, apiPath)
}

func sendRemoteCompactRequest(
	ctx context.Context,
	client *http.Client,
	url string,
	headers map[string]string,
	bodyBytes []byte,
) ([]byte, int, error) {
	ctx = BeginBudget(ctx, historyguard.CurrentBudget(ctx))
	defer FinishBudget(ctx, nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, 0, fmt.Errorf("failed to create remote compact request: %w", err)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	resp, err := budgetClient(client, req).Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to send remote compact request: %w", err)
	}
	defer resp.Body.Close()

	responseBody, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, resp.StatusCode, fmt.Errorf("failed to read remote compact response: %w", readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return responseBody, resp.StatusCode, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(responseBody))
	}
	return responseBody, resp.StatusCode, FinishBudget(ctx, &LLMResponse{})
}

func buildCodexRemoteCompactHeaders(apiKey string, timeout time.Duration, requestBody map[string]interface{}, headers map[string]string, identity adapter.CodexIdentityMetadata) map[string]string {
	codexAdapter := &adapter.CodexAdapter{}
	return codexAdapter.BuildHeaders(adapter.AdapterConfig{
		Identity:    identity,
		Type:        "codex",
		APIKey:      apiKey,
		Timeout:     timeout,
		Model:       stringValue(requestBody["model"]),
		RequestBody: requestBody,
		Headers:     headers,
	})
}
