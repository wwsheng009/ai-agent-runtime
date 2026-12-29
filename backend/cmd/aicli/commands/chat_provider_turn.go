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
	provider := s.Provider
	// GetAPIKey may sample a pool or reload an auth reference. Bind the
	// replay scope, prefix digest and request headers to the same account.
	selected := provider.GetAPIKey()
	provider.APIKey, provider.APIKeys = "", []string{selected}
	provider.APIKeyRef, provider.AuthRef = "", ""
	provider.Headers = rawChatProviderHeaders(s)
	provider.ModelCapabilities = chatSessionModelCapabilities(s)
	return &ChatSession{Provider: provider, ProviderName: s.ProviderName, Model: s.Model, BaseURL: s.BaseURL,
		RequestedModel: s.RequestedModel,
		Adapter:        s.Adapter, HTTPClient: s.HTTPClient, RetryConfig: s.RetryConfig, ReasoningEffort: s.ReasoningEffort,
		FastMode: s.FastMode, DisableTools: s.DisableTools, SessionUserID: s.SessionUserID, Logger: s.Logger,
		SessionDir: s.SessionDir, RuntimeSession: chatRuntimeSessionSnapshot(s)}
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
	config := adapterRequestConfig(route, nil, req)
	if config.ProjectionError != nil {
		return nil, config.ProjectionError
	}
	if err := config.Identity.Validate(config.Metadata); err != nil {
		return nil, err
	}
	requestBody := route.Adapter.BuildRequest(config)
	requestBody = prepareChatSessionRequestBody(route, requestBody)
	requestContextTokens := countChatContextTokensForMessages(session, req.Messages)

	policy := runtimellm.ProviderMessagePrivacy(&route.Provider, route.RequestedModel, route.Model)
	window := currentPrefixWindow(session)
	currentTarget := func() bool {
		return window == currentPrefixWindow(session) && route.Model == session.Model &&
			route.ProviderName == session.ProviderName && route.BaseURL == session.BaseURL &&
			route.Provider.GetProtocol() == session.Provider.GetProtocol()
	}
	var prefix runtimellm.RequestPrefix
	encodeCtx := runtimellm.WithRequestPrefixObserver(ctx, func(p runtimellm.RequestPrefix) { prefix = p })
	bodyBytes, err := runtimellm.MarshalOutboundRequest(encodeCtx, route.Adapter.Name(), requestBody, policy)
	if err != nil {
		return nil, fmt.Errorf("序列化请求失败: %w", err)
	}

	attempt := chatPrefixAttempt{reason: "session_changed"}
	if window.session == req.Session.ThreadID && window.epoch == req.Session.Epoch {
		attempt = session.sharedPrefixes.begin(window, chatPrefixRoute(route), prefix)
	}
	endpoint := runtimellm.GenerationRequestURL(route.Adapter.Name(), route.BaseURL, config.Model, req.Stream)
	logpkg.Info("AICLI chat request",
		logpkg.String("provider", route.ProviderName),
		logpkg.String("protocol", route.Provider.GetProtocol()),
		logpkg.String("model", route.Model),
		logpkg.URL(endpoint),
		logpkg.Bool("stream", req.Stream),
		logpkg.Int("messages", len(config.Messages)),
		logpkg.Int("body_bytes", len(bodyBytes)),
		logpkg.Int("prefix_items", attempt.matched),
		logpkg.Int("previous_items", attempt.prior),
		logpkg.String("prefix_reason", attempt.reason),
	)

	if session.Logger != nil && session.Logger.logDir != "" {
		exposureReport := e.exposureReport
		if e.exposureLogged {
			exposureReport = nil
		} else if exposureReport != nil {
			e.exposureLogged = true
		}
		logContent := buildRequestLogContent(endpoint, requestBody, exposureReport)
		if len(bodyBytes) > chatLogContentMaxBytes {
			logContent["body"] = summarizeRequestLogBody(requestBody, len(bodyBytes))
		}
		session.Logger.LogRequest(logScope, logContent)
	}

	httpReq, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("创建请求失败: %w", err)
	}
	httpReq = httpReq.WithContext(ctx)

	headerConfig := adapterAdapterConfig(route)
	if route.Adapter.Name() == "codex" {
		headerConfig.Identity = config.Identity
		headerConfig.UseResponsesLite = config.UseResponsesLite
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
			logpkg.URL(endpoint),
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
		if requestContextTokens > 0 && currentTarget() {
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
		logpkg.URL(endpoint),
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
			logpkg.URL(endpoint),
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

	attempt.commit(session)
	applyChatTokenUsage(session, usage)
	if currentTarget() {
		if applied := applyChatContextTokensFromUsage(session, usage, 0, true); applied <= 0 && requestContextTokens > 0 {
			applyChatContextTokens(session, requestContextTokens, 0, true)
		}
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

func adapterRequestConfig(session *ChatSession, messages []map[string]interface{}, req runtimechatcore.ProviderTurnRequest) adapter.RequestConfig {
	reasoningCapability, hasCapability := reasoningEffortCapabilityForRequest(session)
	protocol := session.Provider.GetProtocol()
	providerLimit := session.Provider.GetMaxTokensLimit()
	budget := runtimellm.ResolveRequestMaxTokens(protocol, session.Model, 0, reasoningCapability, hasCapability, providerLimit)
	reasoningModel := reasoningCapability.ReasoningModel
	if session.Adapter != nil {
		reasoningModel = reasoningModel || session.Adapter.IsReasoningModel(session.Model)
	}

	requestReasoningEffort := runtimetypes.NormalizeReasoningEffort(session.ReasoningEffort)
	config := runtimellm.RequestView{
		ProviderName:            session.ProviderName,
		Protocol:                protocol,
		BaseURL:                 session.Provider.BaseURL,
		APIPath:                 session.Provider.APIPath,
		CompatibilityProfile:    session.Provider.Compatibility.Profile,
		Codex:                   session.Provider.Codex,
		Templates:               rawChatProviderHeaders(session),
		HeaderContext:           headerTemplateContext(session),
		ModelCapabilities:       chatSessionModelCapabilities(session),
		SupportsMaxOutputTokens: session.Provider.SupportsMaxOutputTokens,
		Model:                   session.Model,
		Messages:                messages,
		History:                 req.Messages,
		Tools:                   req.Tools,
		Stream:                  req.Stream,
		MaxTokens:               budget.Default,
		ImplicitBudget:          budget.Implicit,
		ReasoningEffort:         requestReasoningEffort,
		ReasoningModel:          reasoningModel,
		ReasoningEffortBudgets:  reasoningCapability.ReasoningEffortBudgets,
		Temperature:             0.7,
	}
	config.Metadata = map[string]interface{}{}
	for key, value := range req.Metadata {
		config.Metadata[key] = value
	}
	if _, exists := config.Metadata["tool_choice"]; !exists && session.DisableTools {
		// Keep the session-frozen definitions in the request while disabling
		// invocation through the provider-native choice field.
		config.Metadata[runtimellm.MetadataKeyDisableTools] = true
		config.Metadata["tool_choice"] = "none"
	}
	if requestReasoningEffort != "" {
		config.Metadata["reasoning_effort"] = requestReasoningEffort
	}
	snapshot := req.Session
	if snapshot.ThreadID == "" {
		snapshot = sharedRequestSession(context.Background(), session)
	}
	config.Session = snapshot
	config.ReplayScope = chatNativeReplayScope(config.ProviderName, chatReplayProvider(session), config.Model)
	if sessionID := snapshot.ThreadID; sessionID != "" {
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
	return config.Project()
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
