package llm

import (
	"bytes"
	"context"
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
)

func (req RemoteCompactRequest) compactV2Request(requested, model string, cards map[string]agentconfig.ModelCapabilitySpec) *LLMRequest {
	key := strings.TrimSpace(req.PromptCacheKey)
	if key == "" {
		key = PromptCacheKeyForEpoch(req.SessionID, req.Session.Epoch)
	}
	card, _ := ResolveCodexWireCapability(requested, model, cards)
	effort := strings.TrimSpace(cards[requested].CompactReasoningEffort)
	if effort == "" {
		_, effort = CompactSummarySettings(card)
	}
	return &LLMRequest{
		Session: req.Session, Model: requested, Stream: true, Provider: req.Provider,
		Messages: historyguard.DropOrphanedToolResults(req.History), Tools: req.Tools, ReasoningEffort: effort,
		Metadata: map[string]any{
			MetadataKeyInternalOperation: "compact", "compact_mode": "native",
			MetadataKeyOmitTools:     req.OmitTools,
			MetadataKeyOmitMaxTokens: true, "session_id": key, "prompt_cache_key": key,
		},
	}
}

func compactV2Body(config adapter.RequestConfig) (map[string]any, error) {
	codex := &adapter.CodexAdapter{}
	if err := validateCodexRequest(codex, config); err != nil {
		return nil, err
	}
	body := codex.BuildRequest(config)
	input, ok := body["input"].([]map[string]any)
	if !ok {
		return nil, errors.New("invalid compact v2 input")
	}
	for _, item := range input {
		if item["type"] == "compaction_trigger" {
			return nil, errors.New("duplicate compact v2 trigger")
		}
	}
	body["input"] = append(input, map[string]any{"type": "compaction_trigger"})
	body["stream"], body["store"] = true, false
	delete(body, "previous_response_id")
	delete(body, "max_output_tokens")
	return body, nil
}

func (provider *ProviderWrapper) remoteCompactV2(ctx context.Context, req RemoteCompactRequest, requested, model string) (*RemoteCompactResponse, error) {
	cards := provider.modelCapabilities()
	request := req.compactV2Request(requested, model, cards)
	config := provider.convertRequest(provider.toChatRequest(request))
	body, err := compactV2Body(config)
	if err != nil {
		return nil, err
	}
	body = prepareChatRequestBody(provider.providerCompatContext(model), config, body)
	payload, err := provider.marshalChatRequest(ctx, requested, model, body)
	if err != nil {
		return nil, err
	}
	codex := &adapter.CodexAdapter{}
	url := provider.buildURL(codex.GetAPIPath(), model)
	headers := codex.BuildHeaders(adapter.AdapterConfig{
		Identity: config.Identity, UseResponsesLite: config.UseResponsesLite, Type: "codex", Model: model,
		RequestBody: body, Headers: provider.config.Headers, APIKey: provider.config.APIKey, Timeout: provider.config.Timeout,
	})
	headers = ApplyModelCapabilityHeaders(headers, model, cards)
	result, _, err := sendCompactV2(ctx, provider.providerHTTPClient(false), url, headers, payload, req, provider.nativeReplayScope(model))
	return result, err
}

func (gateway *GatewayClient) remoteCompactV2(ctx context.Context, req RemoteCompactRequest, selected *SelectedResource, requested, model string) (*RemoteCompactResponse, error) {
	cards := selectedProviderModelCapabilities(selected)
	request := req.compactV2Request(requested, model, cards)
	config := gateway.buildAdapterRequest(requested, request, selected, "codex")
	body, err := compactV2Body(config)
	if err != nil {
		return nil, err
	}
	body = prepareGatewayRequestBody(selected, "codex", config, body)
	scopeGatewayChatCacheKey(body, selected, "codex", config)
	payload, err := marshalGatewayChatRequest(ctx, selected, "codex", requested, model, body)
	if err != nil {
		return nil, err
	}
	codex := &adapter.CodexAdapter{}
	url := buildGatewayProviderURL(selected.Provider, codex.GetAPIPath(), model)
	headers := codex.BuildHeaders(adapter.AdapterConfig{
		Identity: config.Identity, UseResponsesLite: config.UseResponsesLite, Type: "codex", Model: model,
		RequestBody: body, APIKey: selected.KeyValue, Timeout: gateway.defaultTimeout,
	})
	headers = ApplyModelCapabilityHeaders(headers, model, cards)
	client := gateway.httpClient
	if client == nil {
		client = &http.Client{Timeout: gateway.defaultTimeout}
	}
	start := time.Now()
	result, status, err := sendCompactV2(ctx, client, url, headers, payload, req, selectedNativeReplayScope(selected, model))
	gateway.resourceManager.RecordResult(selected, err == nil, err, status, time.Since(start).Milliseconds())
	return result, err
}

func sendCompactV2(ctx context.Context, client *http.Client, url string, headers map[string]string, payload []byte, original RemoteCompactRequest, scope string) (*RemoteCompactResponse, int, error) {
	ctx = BeginBudget(ctx, historyguard.CurrentBudget(ctx))
	defer FinishBudget(ctx, nil)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, errors.New("invalid compact v2 endpoint")
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	request.Header.Set("Accept", "text/event-stream")
	response, err := budgetClient(client, request).Do(request)
	if err != nil {
		if IsBudgetBlocked(err) {
			return nil, 0, err
		}
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, errors.New("compact v2 transport failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if response.StatusCode == http.StatusBadRequest {
			data, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
			if rejected := compactV2HistoryError(newProviderHTTPError(response.StatusCode, string(data), nil)); rejected != nil {
				return nil, response.StatusCode, rejected
			}
		}
		return nil, response.StatusCode, fmt.Errorf("compact v2 HTTP %d", response.StatusCode)
	}
	result, err := original.decodeCompactV2(response.Body)
	if ctx.Err() != nil {
		return nil, response.StatusCode, ctx.Err()
	}
	result.bindReplayScope(scope)
	if err == nil {
		err = FinishBudget(ctx, &LLMResponse{})
	}
	return result, response.StatusCode, err
}

func compactV2HistoryError(err error) error {
	switch historyRejectionCode(err) {
	case "UPSTREAM_HISTORY_REFERENCE_INVALID":
		return errors.New("compact v2: 历史上下文引用无效")
	case "UPSTREAM_COMPACTION_DENIED":
		return errors.New(`compact v2: {"code":"invalid_request_error","message":"不支持上下文压缩，请新开一个会话"}`)
	}
	return nil
}

func (req RemoteCompactRequest) decodeCompactV2(reader io.Reader) (*RemoteCompactResponse, error) {
	invalid := errors.New("invalid compact v2 stream or checkpoint")
	limited := &io.LimitedReader{R: reader, N: 32 << 20}
	var done, completed map[string]any
	var responseID string
	checkpoint := func(item map[string]any) bool {
		switch item["type"] {
		case "compaction", "compaction_summary", "context_compaction":
			return true
		}
		return false
	}
	valid := func(item map[string]any) bool {
		blob, _ := item["encrypted_content"].(string)
		_, idOK := item["id"].(string)
		return (item["id"] == nil || idOK) && strings.TrimSpace(blob) != "" && (item["status"] == nil || item["status"] == "completed")
	}
	err := adapter.ScanSSEFrames(limited, func(frame adapter.SSEFrame) (bool, error) {
		if frame.Data == "" && frame.Event == "" {
			return true, nil
		}
		var event struct {
			Type     string         `json:"type"`
			Item     map[string]any `json:"item"`
			Response map[string]any `json:"response"`
			Error    any            `json:"error"`
		}
		if json.Unmarshal([]byte(frame.Data), &event) != nil {
			return false, invalid
		}
		if event.Type == "" {
			event.Type = frame.Event
		} else if frame.Event != "" && frame.Event != "message" && frame.Event != event.Type {
			return false, invalid
		}
		response := event.Response
		if event.Error != nil || response["error"] != nil || event.Type == "error" || event.Type == "response.failed" {
			data := frame.Data
			if response["error"] != nil {
				encoded, _ := json.Marshal(response)
				data = string(encoded)
			}
			if rejected := compactV2HistoryError(errors.New(data)); rejected != nil {
				return false, rejected
			}
			return false, invalid
		}
		if id, _ := response["id"].(string); id != "" {
			if responseID != "" && responseID != id {
				return false, invalid
			}
			responseID = id
		}
		switch event.Type {
		case "response.created", "response.in_progress", "response.output_item.added", "ping":
		case "response.output_item.done":
			if done != nil || !checkpoint(event.Item) || !valid(event.Item) {
				return false, invalid
			}
			done = event.Item
		case "response.completed":
			if response["status"] != "completed" || response["error"] != nil || response["incomplete_details"] != nil {
				return false, invalid
			}
			output, ok := response["output"].([]any)
			if !ok && response["output"] != nil || len(output) > 1 {
				return false, invalid
			}
			if len(output) == 1 {
				item, _ := output[0].(map[string]any)
				if !checkpoint(item) || !valid(item) || done != nil && (item["encrypted_content"] != done["encrypted_content"] || item["type"] != done["type"] || item["id"] != done["id"]) {
					return false, invalid
				}
				done = item
			}
			completed = response
			return false, nil
		default:
			return false, invalid
		}
		return true, nil
	})
	if IsHistoryRejection(err) {
		return nil, err
	}
	if err != nil || limited.N == 0 || completed == nil || done == nil {
		return nil, invalid
	}
	completed["output"] = []any{done}
	data, err := json.Marshal(completed)
	if err != nil {
		return nil, invalid
	}
	return decodeCodexRemoteCompactResponse(req.History, data)
}
