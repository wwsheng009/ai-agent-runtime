package commands

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimechatcore "github.com/wwsheng009/ai-agent-runtime/internal/chatcore"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type aicliProviderTurnExecutor struct {
	route          *ChatSession
	session        *ChatSession
	exposureReport *aicliFunctionExposureReport
	exposureLogged bool
	nextScope      func() aicliLogScope
}

// Freeze routing fields only. Never copy session locks, actor state or history.
func freezeChatRoute(s *ChatSession) *ChatSession {
	if s.Adapter == nil || s.Adapter.Name() != "codex" {
		return s
	}
	provider := s.Provider
	provider.Headers = rawChatProviderHeaders(s)
	provider.ModelCapabilities = chatSessionModelCapabilities(s)
	return &ChatSession{Provider: provider, ProviderName: s.ProviderName, Model: s.Model, BaseURL: s.BaseURL,
		RequestedModel: s.RequestedModel,
		Adapter:        s.Adapter, HTTPClient: s.HTTPClient, RetryConfig: s.RetryConfig, ReasoningEffort: s.ReasoningEffort,
		FastMode: s.FastMode, DisableTools: s.DisableTools, SessionUserID: s.SessionUserID, Logger: s.Logger,
		RuntimeSession: chatRuntimeSessionSnapshot(s)}
}

func (e *aicliProviderTurnExecutor) Complete(ctx context.Context, req runtimechatcore.ProviderTurnRequest) (*runtimechatcore.ProviderTurnResponse, error) {
	if e == nil || e.session == nil {
		return nil, fmt.Errorf("chat session is not configured")
	}
	session := e.session
	if e.route == nil {
		e.route = freezeChatRoute(session)
	}
	route := e.route
	if ctx == nil {
		ctx = context.Background()
	}
	if session.IsInterrupted() {
		return nil, userInterruptError()
	}

	logScope := aicliLogScope{}
	if e.nextScope != nil {
		logScope = e.nextScope()
	}

	current := sharedRequestSession(ctx, session)
	if req.Session.ThreadID == "" {
		req.Session = current
	} else if current.ThreadID == req.Session.ThreadID {
		req.Session = req.Session.AtEpoch(current.Epoch)
	}
	protocolMessages := runtimellm.RuntimeMessagesToProtocolMessages(req.Messages, route.Provider.GetProtocol(), route.ProviderName, route.Model)
	config := adapterRequestConfig(route, protocolMessages, req)
	if err := config.Identity.Validate(config.Metadata); err != nil {
		return nil, err
	}
	requestBody := route.Adapter.BuildRequest(config)
	requestBody = prepareChatSessionRequestBody(route, requestBody)
	requestContextTokens := countChatContextTokensForMessages(session, req.Messages)

	policy := runtimellm.ProviderMessagePrivacy(&route.Provider, route.RequestedModel, route.Model)
	bodyBytes, err := runtimellm.MarshalOutboundRequest(ctx, route.Adapter.Name(), requestBody, policy)
	if err != nil {
		return nil, fmt.Errorf("序列化请求失败: %w", err)
	}

	logpkg.Info("AICLI chat request",
		logpkg.String("provider", route.ProviderName),
		logpkg.String("protocol", route.Provider.GetProtocol()),
		logpkg.String("model", route.Model),
		logpkg.URL(route.BaseURL),
		logpkg.Bool("stream", req.Stream),
		logpkg.Int("messages", len(protocolMessages)),
		logpkg.Int("body_bytes", len(bodyBytes)),
	)

	if session.Logger != nil && session.Logger.logDir != "" {
		exposureReport := e.exposureReport
		if e.exposureLogged {
			exposureReport = nil
		} else if exposureReport != nil {
			e.exposureLogged = true
		}
		logContent := buildRequestLogContent(route.BaseURL, requestBody, exposureReport)
		if len(bodyBytes) > chatLogContentMaxBytes {
			logContent["body"] = summarizeRequestLogBody(requestBody, len(bodyBytes))
		}
		session.Logger.LogRequest(logScope, logContent)
	}

	httpReq, err := http.NewRequest(http.MethodPost, route.BaseURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("创建请求失败: %w", err)
	}
	httpReq = httpReq.WithContext(ctx)

	headerConfig := adapterAdapterConfig(route)
	if route.Adapter.Name() == "codex" {
		headerConfig.Identity = config.Identity
		headerConfig.RequestBody = requestBody
	}
	headers := route.Adapter.BuildHeaders(headerConfig)
	headers = runtimellm.ApplyModelCapabilityHeaders(headers, config.Model, chatSessionModelCapabilities(route))
	for key, value := range headers {
		httpReq.Header.Set(key, value)
	}

	startTime := time.Now()

	retryCfg := route.RetryConfig
	if req.Stream {
		retryCfg.Streaming = true
	}
	if shouldRenderInteractiveOutput(session) && session.Interaction != nil {
		retryCfg.RetryNotice = func(notice string) {
			session.Interaction.SetRetrying("")
			session.Interaction.RenderLocalSupplement(notice)
		}
	}

	if req.Stream && route.Adapter.Name() == "codex" {
		host := &session.codexResponses
		if local := session.LocalRuntimeHost; local != nil && local.Bootstrap != nil && local.Bootstrap.LLMRuntime() != nil {
			host = &local.Bootstrap.LLMRuntime().Responses
		}
		httpReq = httpReq.WithContext(host.ChatContext(httpReq.Context(), req.Session, retryCfg.DisableRetries))
	}
	onAttempt := func(_ int) {
		if requestContextTokens <= 0 {
			return
		}
		applyChatTurnContextTokens(session, requestContextTokens, 0, false)
	}
	var resp *http.Response
	var responseBody []byte
	var httpReport *httpRequestReport
	if req.Stream && route.Adapter.Name() == "codex" && runtimellm.CodexWebSocketEnabled(route.Provider.Codex, config.Model, chatSessionModelCapabilities(route), true) {
		onAttempt(1)
		resp, err = runtimellm.OpenChatCodexResponse(route.HTTPClient, httpReq, bodyBytes, route.ProviderName, config.Model, route.Provider)
		defer runtimellm.AbortCodexResponse(resp)
		retryCfg.DisableRetries = true
		onAttempt = nil
	} else if req.Stream && route.Adapter.Name() == "codex" {
		runtimellm.RetireCodexSocket(httpReq.Context())
	}
	if err == nil && resp == nil {
		client := runtimellm.CodexTurnHTTPClient(route.HTTPClient, httpReq, route.Adapter.Name(), route.ProviderName, config.Model)
		resp, responseBody, httpReport, err = sendHTTPRequest(client, httpReq, retryCfg, onAttempt)
		resp, err = runtimellm.CodexHTTPResult(httpReq.Context(), resp, err)
	}
	if err != nil {
		durationMs := time.Since(startTime).Milliseconds()
		logpkg.Error("AICLI chat request failed",
			logpkg.String("provider", route.ProviderName),
			logpkg.String("protocol", route.Provider.GetProtocol()),
			logpkg.String("model", route.Model),
			logpkg.URL(route.BaseURL),
			logpkg.Err(err),
		)
		if session.HTTPDebug && session.Logger != nil && session.Logger.logDir != "" {
			if writeErr := session.Logger.WriteDebugInfo(session.Logger.logDir, formatHTTPDebugReport(httpReq, bodyBytes, httpReport)); writeErr != nil {
				fmt.Fprintf(os.Stderr, "[调试日志写入失败] %v\n", writeErr)
			}
		}
		if session.Logger != nil && session.Logger.logDir != "" {
			content := map[string]interface{}{}
			if httpReport != nil {
				content["http_debug"] = httpReport
			}
			if len(content) == 0 {
				content = nil
			}
			session.Logger.LogResponse(logScope, content, responseBody, req.Stream, err, durationMs)
		}
		if requestContextTokens > 0 {
			applyChatContextTokens(session, requestContextTokens, 0, true)
		}
		return nil, fmt.Errorf("请求失败: %w", err)
	}

	if session.HTTPDebug && session.Logger != nil && session.Logger.logDir != "" {
		if writeErr := session.Logger.WriteDebugInfo(session.Logger.logDir, formatHTTPDebugReport(httpReq, bodyBytes, httpReport)); writeErr != nil {
			fmt.Fprintf(os.Stderr, "[调试日志写入失败] %v\n", writeErr)
		}
	}

	responseBytes := len(responseBody)
	needStreamBody := req.Stream && responseBody == nil && resp.Body != nil

	logpkg.Info("AICLI chat response received",
		logpkg.String("provider", route.ProviderName),
		logpkg.String("protocol", route.Provider.GetProtocol()),
		logpkg.String("model", route.Model),
		logpkg.URL(route.BaseURL),
		logpkg.Status(resp.StatusCode),
		logpkg.Latency(time.Since(startTime).Milliseconds()),
		logpkg.Int("response_bytes", responseBytes),
	)

	if resp.StatusCode != http.StatusOK {
		durationMs := time.Since(startTime).Milliseconds()
		logpkg.Warn("AICLI chat response non-200",
			logpkg.String("provider", route.ProviderName),
			logpkg.String("protocol", route.Provider.GetProtocol()),
			logpkg.String("model", route.Model),
			logpkg.URL(route.BaseURL),
			logpkg.Status(resp.StatusCode),
		)
		if session.Logger != nil && session.Logger.logDir != "" {
			session.Logger.LogResponse(logScope, nil, responseBody, req.Stream, fmt.Errorf("HTTP %d", resp.StatusCode), durationMs)
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(responseBody))
	}

	callbacks := adapter.StreamCallbacks{}
	if req.Stream {
		callbacks = adapter.StreamCallbacks{
			OnText: func(content string) {
				if session.IsInterrupted() {
					return
				}
				if req.EventSink != nil {
					req.EventSink(runtimechatcore.ChatEvent{
						Type:    runtimechatcore.EventResult,
						Content: content,
					})
				}
			},
			OnReasoning: func(reasoning string) {
				if session.IsInterrupted() {
					return
				}
				if req.EventSink != nil {
					req.EventSink(runtimechatcore.ChatEvent{
						Type:    runtimechatcore.EventPlanning,
						Content: reasoning,
					})
				}
			},
		}
	}

	var respReader io.Reader
	streamCapture := newTailCaptureBuffer(chatStreamCaptureMaxBytes)
	if needStreamBody {
		respReader = normalizeChatSessionStreamReader(route, io.TeeReader(resp.Body, streamCapture))
	} else {
		respReader = bytes.NewReader(responseBody)
	}

	assistantMsg, err := route.Adapter.HandleResponse(req.Stream, io.NopCloser(respReader), callbacks)

	if needStreamBody {
		resp.Body.Close()
	}

	if session.IsInterrupted() {
		return nil, userInterruptError()
	}
	err = runtimellm.FinishCodexResponse(resp, assistantMsg, streamCapture.Bytes(), err)
	if err != nil {
		if session.Logger != nil && session.Logger.logDir != "" {
			capturedBody := responseBody
			if capturedBody == nil {
				capturedBody = streamCapture.Bytes()
			}
			session.Logger.LogResponse(logScope, nil, capturedBody, req.Stream, err, time.Since(startTime).Milliseconds())
		}
		return nil, fmt.Errorf("响应处理失败: %w", err)
	}
	assistantMsg = normalizeChatSessionAssistantMessage(route, assistantMsg)

	if needStreamBody {
		responseBody = streamCapture.Bytes()
	}

	if strings.EqualFold(strings.TrimSpace(route.Provider.GetProtocol()), "codex") {
		_, imageErr := runtimellm.ProcessCodexAssistantImageGeneration(
			assistantMsg,
			currentGeneratedImageArtifactDir(session),
		)
		if imageErr != nil {
			logpkg.Warnf("AICLI codex image_generation save failed: %v", imageErr)
			if req.EventSink != nil {
				req.EventSink(runtimechatcore.ChatEvent{
					Type:    runtimechatcore.EventWarning,
					Content: fmt.Sprintf("保存生成图片失败: %v", imageErr),
				})
			}
		}
	}

	content, _ := assistantMsg["content"].(string)
	reasoning, _ := assistantMsg["reasoning_content"].(string)
	rawToolCalls, hasToolCalls := assistantMsg["tool_calls"].([]map[string]interface{})

	finishReason, _ := assistantMsg["finish_reason"].(string)
	if finishReason == "length" {
		warnMsg := "[输出因 token 限制被截断，可配置 max_token / max_tokens_limit 增大上限]"
		if req.EventSink != nil && shouldRenderInteractiveOutput(session) {
			req.EventSink(runtimechatcore.ChatEvent{
				Type:    runtimechatcore.EventWarning,
				Content: warnMsg,
			})
		}
		logpkg.Warn("AICLI response truncated by token limit",
			logpkg.String("provider", route.ProviderName),
			logpkg.String("model", route.Model),
			logpkg.String("finish_reason", finishReason),
		)
	}
	if responseHasTruncatedToolCalls(assistantMsg) {
		return nil, fmt.Errorf("模型输出在工具调用前被 token 限制截断，请缩短写入内容后重试")
	}

	usage := tokenUsageFromResponse(assistantMsg, responseBody)
	if session.Logger != nil && session.Logger.logDir != "" {
		logContent := map[string]interface{}{"streamed": req.Stream}
		if content != "" {
			logContent["content"] = content
		}
		if reasoning != "" {
			logContent["reasoning_content"] = reasoning
		}
		if hasToolCalls {
			logContent["tool_calls"] = rawToolCalls
		}
		if usageMap := runtimellm.TokenUsageToMap(usage); len(usageMap) > 0 {
			logContent["usage"] = usageMap
		}
		if session.HTTPDebug && httpReport != nil {
			logContent["http_debug"] = httpReport
		}
		session.Logger.LogResponse(logScope, logContent, responseBody, req.Stream, nil, time.Since(startTime).Milliseconds())
	}

	runtimeMessage, err := runtimeMessageFromAICLIMessage(assistantMsg)
	if err != nil {
		return nil, fmt.Errorf("构建共享 assistant 消息失败: %w", err)
	}
	if reasoning != "" {
		runtimeMessage.Metadata.Set(chatcoreReasoningMetadataKey, reasoning)
	}
	// Persist the provider-dependent reasoning replay decision with the message.
	// The producing provider is only known here, at record time; deciding it
	// later during serialization made the same history serialize differently
	// after a provider switch and invalidated the prompt-cache prefix.
	if strings.EqualFold(strings.TrimSpace(runtimeMessage.Role), "assistant") {
		runtimellm.RecordOpenAIReasoningReplayDecisionWithCapabilities(
			runtimeMessage.Metadata,
			route.ProviderName,
			acpChatResolvedModel(route),
			chatSessionModelCapabilities(route),
		)
	}

	applyChatTokenUsage(session, usage)
	if applied := applyChatContextTokensFromUsage(session, usage, 0, true); applied <= 0 && requestContextTokens > 0 {
		applyChatContextTokens(session, requestContextTokens, 0, true)
	}

	return &runtimechatcore.ProviderTurnResponse{
		Message: &runtimeMessage,
		Usage:   usage,
	}, nil
}

// chatSessionModelCapabilities returns the configured per-model capabilities of
// the provider the session is currently routed to.
//
// It mirrors the provider resolution used by acpModelAcceptsImageInput: the
// session's own Provider snapshot wins, and a session that never carried one
// falls back to the loaded config by provider name.
func chatSessionModelCapabilities(session *ChatSession) map[string]config.ModelCapabilitySpec {
	if session == nil {
		return nil
	}
	provider := session.Provider
	if len(provider.ModelCapabilities) == 0 && session.Config != nil {
		if named, ok := session.Config.Providers.Items[strings.TrimSpace(session.ProviderName)]; ok {
			provider = named
		}
	}
	return provider.ModelCapabilities
}

func responseHasTruncatedToolCalls(msg map[string]interface{}) bool {
	if len(msg) == 0 {
		return false
	}
	content := payloadStringValue(msg["content"])
	if hasIncompleteToolCallMarkup(content) {
		return true
	}
	if !strings.EqualFold(strings.TrimSpace(payloadStringValue(msg["finish_reason"])), "length") {
		return false
	}
	return len(normalizeMapSlice(msg["tool_calls"])) > 0
}

func hasIncompleteToolCallMarkup(content string) bool {
	if !strings.Contains(content, "<tool_call>") {
		return false
	}
	return !strings.Contains(content, "</tool_call>")
}

func resolveMaxTokens(session *ChatSession) int {
	if session == nil {
		return runtimellm.CappedDefaultMaxTokens
	}
	protocol := session.Provider.GetProtocol()
	model := strings.TrimSpace(session.Model)
	providerLimit := session.Provider.GetMaxTokensLimit()
	capability, hasCapability := reasoningEffortCapabilityForRequest(session)
	// Prefer an explicit session override when present; otherwise use the
	// Claude Code-style capped model default instead of the full provider ceiling.
	resolved := runtimellm.ResolveRequestMaxTokens(protocol, model, 0, capability, hasCapability, providerLimit)
	if resolved.Default > 0 {
		return resolved.Default
	}
	if providerLimit > 0 {
		return minInt(providerLimit, runtimellm.CappedDefaultMaxTokens)
	}
	return runtimellm.CappedDefaultMaxTokens
}

func adapterRequestConfig(session *ChatSession, messages []map[string]interface{}, req runtimechatcore.ProviderTurnRequest) adapter.RequestConfig {
	reasoningCapability, hasCapability := reasoningEffortCapabilityForRequest(session)
	reasoningModel := reasoningCapability.ReasoningModel
	if session.Adapter != nil {
		reasoningModel = reasoningModel || session.Adapter.IsReasoningModel(session.Model)
	}

	requestReasoningEffort := runtimetypes.NormalizeReasoningEffort(session.ReasoningEffort)
	config := adapter.RequestConfig{
		Model:                  session.Model,
		Messages:               messages,
		Stream:                 req.Stream,
		MaxTokens:              resolveMaxTokens(session),
		ReasoningEffort:        requestReasoningEffort,
		ReasoningModel:         reasoningModel,
		ReasoningEffortBudgets: nil,
		Temperature:            0.7,
	}
	if hasCapability && len(reasoningCapability.ReasoningEffortBudgets) > 0 {
		config.ReasoningEffortBudgets = make(map[string]int, len(reasoningCapability.ReasoningEffortBudgets))
		for key, value := range reasoningCapability.ReasoningEffortBudgets {
			config.ReasoningEffortBudgets[key] = value
		}
	}
	config.Metadata = map[string]interface{}{}
	for key, value := range req.Metadata {
		config.Metadata[key] = value
	}
	if choice, exists := config.Metadata["tool_choice"]; exists {
		config.ToolChoice = choice
	} else if session.DisableTools {
		// Keep the session-frozen definitions in the request while disabling
		// invocation through the provider-native choice field.
		config.Metadata[runtimellm.MetadataKeyDisableTools] = true
		config.Metadata["tool_choice"] = "none"
		config.ToolChoice = "none"
	}
	if requestReasoningEffort != "" {
		config.Metadata["reasoning_effort"] = requestReasoningEffort
	}
	snapshot := req.Session
	if snapshot.ThreadID == "" {
		snapshot = sharedRequestSession(context.Background(), session)
	}
	if sessionID := snapshot.ThreadID; sessionID != "" {
		if session.Provider.GetProtocol() == "codex" {
			config.Identity = adapter.NewCodexIdentity(snapshot, session.Provider.Codex, rawChatProviderHeaders(session), headerTemplateContext(session))
		}
		// Derive the cache key from the durable prompt-cache generation the
		// session maintains: append-only turns keep the bare session key, any
		// history rewrite (compact / restore / rollback) moves the request to
		// the next "sessionID#prompt-cache-epoch-N" generation so the provider
		// never associates a rewritten prefix with the previous cache.
		config.Metadata["prompt_cache_key"] = sharedChatPromptCacheKeyForEpoch(sessionID, snapshot.Epoch)
		config.Metadata["session_id"] = sessionID
	}
	if outputDir := currentGeneratedImageArtifactDir(session); strings.TrimSpace(outputDir) != "" {
		config.Metadata[runtimellm.MetadataKeyGeneratedImageOutputDir] = outputDir
	}
	// Codex Fast mode maps to Responses API service_tier="priority".
	if session.FastMode && chatSessionSupportsFastMode(session) {
		config.Metadata["service_tier"] = codexServiceTierPriority
	}
	if defs := req.Tools; len(defs) > 0 {
		if strings.EqualFold(strings.TrimSpace(session.Provider.GetProtocol()), "codex") {
			config.Functions = runtimellm.BuildToolDefinitionsForRequest(
				defs,
				session.Provider.GetProtocol(),
				session.Model,
				session.Provider.ModelCapabilities,
				false,
			)
		} else {
			catalog := ensureFunctionCatalog(session)
			builder := catalog.Builder(session.Provider.GetProtocol())
			config.Functions = builder.BuildFunctions(toolDefinitionsToSchemas(defs))
		}
	} else if strings.EqualFold(strings.TrimSpace(session.Provider.GetProtocol()), "codex") {
		config.Functions = runtimellm.BuildToolDefinitionsForRequest(
			nil,
			session.Provider.GetProtocol(),
			session.Model,
			session.Provider.ModelCapabilities,
			false,
		)
	}
	return config
}

func adapterAdapterConfig(session *ChatSession) adapter.AdapterConfig {
	return adapter.AdapterConfig{
		Type:    session.Provider.GetProtocol(),
		APIKey:  session.Provider.GetAPIKey(),
		Timeout: 120 * time.Second,
		Headers: effectiveChatProviderHeaders(session),
	}
}

func tokenUsageFromResponse(assistantMsg map[string]interface{}, raw []byte) *runtimetypes.TokenUsage {
	if usage := runtimellm.ExtractTokenUsageFromResponseBody(raw); usage != nil {
		return usage
	}
	if usage := runtimellm.ExtractTokenUsageFromValue(assistantMsg["usage"]); usage != nil {
		return usage
	}
	return nil
}
