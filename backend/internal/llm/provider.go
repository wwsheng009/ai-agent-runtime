package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	runtimehttpclient "github.com/wwsheng009/ai-agent-runtime/internal/pkg/httpclient"
	"github.com/wwsheng009/ai-agent-runtime/internal/privacy"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolargs"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Provider ??? Runtime Provider ??
type Provider interface {
	Name() string
	Call(ctx context.Context, req *LLMRequest) (*LLMResponse, error)
	Stream(ctx context.Context, req *LLMRequest) (<-chan StreamChunk, error)
	CountTokens(text string) int
	GetCapabilities() *ModelCapabilities
	CheckHealth(ctx context.Context) error
}

// ModelCatalogProvider ?????????
type ModelCatalogProvider interface {
	SupportedModels() []string
}

// LegacyChatProvider ???? Chat API??????????
type LegacyChatProvider interface {
	Provider
	ModelCatalogProvider
	Chat(ctx context.Context, request ChatRequest) (*ChatResponse, error)
	ChatStream(ctx context.Context, request ChatRequest, onResponse func(ChatChunk)) error
}

// ChatRequest 聊天请求
type ChatRequest struct {
	// Internal calls share retry/transport code with legacy Chat but retain
	// typed history and tools until the actual target has been resolved.
	runtimeRequest         *LLMRequest
	Session                SessionContext         `json:"-"`
	Model                  string                 `json:"model"`
	Messages               []Message              `json:"messages"`
	MaxTokens              int                    `json:"max_tokens,omitempty"`
	Temperature            float64                `json:"temperature,omitempty"`
	ReasoningEffort        string                 `json:"reasoning_effort,omitempty"`
	ReasoningEffortBudgets map[string]int         `json:"reasoning_effort_budgets,omitempty"`
	ReasoningModel         bool                   `json:"reasoning_model,omitempty"`
	Thinking               *ThinkingConfig        `json:"thinking,omitempty"`
	Stream                 bool                   `json:"stream,omitempty"`
	Tools                  []Tool                 `json:"tools,omitempty"`
	ToolChoice             string                 `json:"tool_choice,omitempty"`
	Metadata               map[string]interface{} `json:"metadata,omitempty"`
}

// Message 消息
type Message struct {
	Role         string                 `json:"role"`
	Content      string                 `json:"content,omitempty"`
	ContentParts []types.ContentPart    `json:"content_parts,omitempty"`
	ToolCalls    []ToolCall             `json:"tool_calls,omitempty"`
	ToolCallID   string                 `json:"tool_call_id,omitempty"`
	Reasoning    string                 `json:"reasoning,omitempty"`
	Metadata     map[string]interface{} `json:"metadata,omitempty"`
}

// Tool 工具
type Tool struct {
	Type     string                 `json:"type"`
	Function ToolFunction           `json:"function"`
	Metadata map[string]interface{} `json:"metadata,omitempty"`
}

// ToolFunction 工具函数
type ToolFunction struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	Parameters  map[string]interface{} `json:"parameters"`
}

// ToolCall 工具调用
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function ToolCallFunc `json:"function"`
}

// ToolCallFunc 工具调用函数
type ToolCallFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ChatResponse 聊天响应
type ChatResponse struct {
	ID           string                 `json:"id"`
	Object       string                 `json:"object"`
	Created      int64                  `json:"created"`
	Model        string                 `json:"model"`
	Choices      []Choice               `json:"choices"`
	Usage        Usage                  `json:"usage"`
	FinishReason string                 `json:"finish_reason,omitempty"`
	Metadata     map[string]interface{} `json:"metadata,omitempty"`
}

// Choice 选择
type Choice struct {
	Index        int           `json:"index"`
	Message      Message       `json:"message"`
	FinishReason string        `json:"finish_reason"`
	Delta        *MessageDelta `json:"delta,omitempty"`
}

// MessageDelta 消息增量（流式响应）
type MessageDelta struct {
	Role      string     `json:"role,omitempty"`
	Content   string     `json:"content,omitempty"`
	Reasoning string     `json:"reasoning,omitempty"`
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
}

// Usage 使用情况
type Usage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	CachedTokens        int `json:"cached_tokens,omitempty"`
	CacheReadTokens     int `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int `json:"cache_creation_tokens,omitempty"`
	// UncachedInputTokens 未命中缓存的输入 token（见 types.TokenUsage 同名注释）。
	UncachedInputTokens   int  `json:"uncached_input_tokens,omitempty"`
	CacheReadReported     bool `json:"cache_read_reported,omitempty"`
	CacheCreationReported bool `json:"cache_creation_reported,omitempty"`
	// CacheMissTokens / CacheMissReported：provider 显式上报的 miss 计数与
	// 「是否显式给出该字段」（见 types.TokenUsage 同名注释）。
	CacheMissTokens   int  `json:"cache_miss_tokens,omitempty"`
	CacheMissReported bool `json:"cache_miss_reported,omitempty"`
	ReasoningTokens   int  `json:"reasoning_tokens,omitempty"`
}

// ChatChunk 聊天流式响应块
type ChatChunk struct {
	ID      string        `json:"id"`
	Object  string        `json:"object"`
	Created int64         `json:"created"`
	Model   string        `json:"model"`
	Choices []ChoiceChunk `json:"choices"`
}

// ChoiceChunk 选择块
type ChoiceChunk struct {
	Index        int          `json:"index"`
	Delta        MessageDelta `json:"delta"`
	FinishReason string       `json:"finish_reason,omitempty"`
}

// ProviderConfig 提供者配置
type ProviderConfig struct {
	SessionTitle agentconfig.SessionTitleConfig `json:"-"`
	Privacy      privacy.Config                 `json:"-"`
	Codex        agentconfig.CodexConfig        `json:"codex,omitempty"`
	// Preserve raw CLI templates separately from legacy registration-time headers.
	CodexHeaderTemplates map[string]string                 `json:"-"`
	HeaderContext        agentconfig.HeaderTemplateContext `json:"-"`
	// Name is the stable configured provider identity. It is distinct from Type,
	// which identifies the protocol adapter.
	Name                    string                                     `json:"name,omitempty"`
	Type                    string                                     `json:"type"` // openai, anthropic, gemini, codex
	APIKey                  string                                     `json:"apiKey"`
	BaseURL                 string                                     `json:"baseUrl"`
	APIPath                 string                                     `json:"apiPath,omitempty"`
	CompatibilityProfile    string                                     `json:"compatibilityProfile,omitempty"`
	Timeout                 time.Duration                              `json:"timeout"`
	MaxRetries              int                                        `json:"maxRetries"`
	MaxTransportRetries     int                                        `json:"maxTransportRetries"`
	RetryTuning             RetryTuning                                `json:"retryTuning,omitempty"`
	RetryRules              []RetryRule                                `json:"retryRules,omitempty"`
	DefaultModel            string                                     `json:"defaultModel,omitempty"`
	SupportedModels         []string                                   `json:"supportedModels,omitempty"`
	ModelMappings           map[string]string                          `json:"modelMappings,omitempty"`
	ModelCapabilities       map[string]agentconfig.ModelCapabilitySpec `json:"modelCapabilities,omitempty"`
	Headers                 map[string]string                          `json:"headers,omitempty"`
	HeaderMappings          map[string]string                          `json:"headerMappings,omitempty"`
	HeaderMappingRules      []HeaderMappingRule                        `json:"headerMappingRules,omitempty"`
	SupportsMaxOutputTokens *bool                                      `json:"supportsMaxOutputTokens,omitempty"`
	Proxy                   *agentconfig.ProxyConfig                   `json:"proxy,omitempty"`
	RequestsPerMinute       int                                        `json:"requestsPerMinute,omitempty"`
	// ResponseMarkerRules carries provider-scoped response marker strip rules.
	// They are resolved against the effective model per request and applied
	// before adapter parsing (stream chunks via providercompat, non-stream
	// bodies in gateway_client / provider_wrapper).
	ResponseMarkerRules []agentconfig.ResponseMarkerRule `json:"responseMarkerRules,omitempty"`

	// StreamReadTimeout 流式读取的空闲超时；<=0 表示不启用（默认）。
	// 只对"该有数据却没有数据"的空闲窗口生效，不影响持续产出数据的长任务。
	StreamReadTimeout time.Duration `json:"-"`
	// ResponseHeaderTimeout 上游响应头的等待上限；<=0 表示不启用。
	// 覆盖"连接已建立但服务端不返回任何响应头"的挂起场景。
	ResponseHeaderTimeout time.Duration `json:"-"`
}

// tokenBucketLimiter implements a simple sliding-window rate limiter.
// It tracks request timestamps and blocks when the per-minute cap is reached.
type tokenBucketLimiter struct {
	limit int
	mu    struct {
		sync.Mutex
		timestamps []time.Time
	}
}

func newTokenBucketLimiter(rpm int) *tokenBucketLimiter {
	if rpm <= 0 {
		return nil
	}
	return &tokenBucketLimiter{limit: rpm}
}

// Wait blocks until a request slot is available or ctx is cancelled.
func (l *tokenBucketLimiter) Wait(ctx context.Context) error {
	if l == nil {
		return nil
	}
	for {
		if l.tryAcquire() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (l *tokenBucketLimiter) tryAcquire() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	windowStart := now.Add(-time.Minute)

	// evict expired entries
	valid := l.mu.timestamps[:0]
	for _, ts := range l.mu.timestamps {
		if ts.After(windowStart) {
			valid = append(valid, ts)
		}
	}
	l.mu.timestamps = valid

	if len(l.mu.timestamps) >= l.limit {
		return false
	}
	l.mu.timestamps = append(l.mu.timestamps, now)
	return true
}

// ProviderWrapper Provider 包装器，使用 ProtocolAdapter
type ProviderWrapper struct {
	config           *ProviderConfig
	adapter          adapter.ProtocolAdapter
	tokenizer        *Tokenizer
	limiter          *tokenBucketLimiter // nil when RequestsPerMinute <= 0
	httpClientMu     sync.Mutex
	httpClient       *http.Client
	streamHTTPClient *http.Client
}

// ListModelCapabilities returns a detached copy of the configured model capability map.
func (p *ProviderWrapper) ListModelCapabilities() map[string]agentconfig.ModelCapabilitySpec {
	if p == nil || p.config == nil || len(p.config.ModelCapabilities) == 0 {
		return nil
	}
	return CloneModelCapabilityMap(p.config.ModelCapabilities)
}

// streamReadTimeout returns the configured streaming idle timeout (0 = disabled).
func (p *ProviderWrapper) streamReadTimeout() time.Duration {
	if p == nil || p.config == nil {
		return 0
	}
	return p.config.StreamReadTimeout
}

// DefaultModelName returns the provider-level default model from its config.
func (p *ProviderWrapper) DefaultModelName() string {
	if p == nil || p.config == nil {
		return ""
	}
	return strings.TrimSpace(p.config.DefaultModel)
}

func (p *ProviderWrapper) modelCapabilities() map[string]agentconfig.ModelCapabilitySpec {
	if p == nil || p.config == nil {
		return nil
	}
	return providerModelCapabilitiesWithFallback(p.config.ModelCapabilities, "", p.config.Type, p.config.BaseURL)
}

// ApplyModelCapabilityHeaders applies request headers declared by the selected
// model after adapter defaults and provider headers have been merged.
func ApplyModelCapabilityHeaders(headers map[string]string, model string, capabilities map[string]agentconfig.ModelCapabilitySpec) map[string]string {
	if len(headers) == 0 {
		headers = make(map[string]string)
	}
	capability, ok := ResolveModelCapabilitySpec(model, capabilities)
	if !ok {
		return headers
	}
	if userAgent := capability.ResolveUserAgent(); userAgent != "" {
		setHeaderValueCaseInsensitive(headers, "User-Agent", userAgent)
	}
	return headers
}

func setHeaderValueCaseInsensitive(headers map[string]string, key, value string) {
	for existing := range headers {
		if strings.EqualFold(existing, key) {
			headers[existing] = value
			return
		}
	}
	headers[key] = value
}

// ResolveModelCapability exposes provider/model capability metadata for runtime
// features such as auto compaction.
func (p *ProviderWrapper) ResolveModelCapability(requestedModel string) (string, agentconfig.ModelCapabilitySpec, bool) {
	if p == nil || p.config == nil {
		return strings.TrimSpace(requestedModel), agentconfig.ModelCapabilitySpec{}, false
	}

	requestedModel = strings.TrimSpace(requestedModel)
	model := requestedModel
	if model == "" {
		model = p.DefaultModelName()
	}
	cards := p.modelCapabilities()
	if name, card, ok := ResolveMappedModelCapability(model, p.config.ModelMappings, cards); ok {
		if nativeCompactDisabled(cards, model, p.resolveModel(model)) {
			card.SupportsRemoteCompact = new(false)
		}
		return name, card, true
	}
	return requestedModel, agentconfig.ModelCapabilitySpec{}, false
}

// ResolveRequestMaxTokens resolves the Claude Code-style request budget for a
// provider/model pair when the caller has no explicit budget (0). Embedded API
// hosts (runtime-server) seed agent.Config.DefaultMaxTokens from this instead
// of the legacy 4096 fallback: a positive explicit budget short-circuits the
// capability-aware resolution downstream, and a reasoning model (chain of
// thought shares the completion budget) then burns it before finishing tool
// arguments (2026-10-04 deepseek-flash `write` truncation incident). The
// resolved value keeps the 8k slot-reservation cap for regular models and the
// model default (uncapped) for reasoning models.
func (p *ProviderWrapper) ResolveRequestMaxTokens(requestedModel string) (int, bool) {
	if p == nil || p.config == nil {
		return 0, false
	}
	model, capability, hasCapability := p.ResolveModelCapability(requestedModel)
	resolved := ResolveRequestMaxTokens(p.config.Type, model, 0, capability, hasCapability, 0)
	if resolved.Default <= 0 {
		return 0, false
	}
	return resolved.Default, true
}

// RemoteCompact invokes a provider-native remote compaction endpoint when the
// configured protocol supports it.
func (p *ProviderWrapper) RemoteCompact(ctx context.Context, req RemoteCompactRequest) (*RemoteCompactResponse, error) {
	if p == nil || p.config == nil {
		return nil, fmt.Errorf("provider config is required")
	}
	if !strings.EqualFold(strings.TrimSpace(p.config.Type), "codex") {
		return nil, ErrRemoteCompactUnsupported
	}

	requested := strings.TrimSpace(req.Model)
	if requested == "" {
		requested = p.config.DefaultModel
	}
	model := strings.TrimSpace(p.resolveModel(requested))
	if nativeCompactDisabled(p.modelCapabilities(), requested, model) {
		return nil, ErrRemoteCompactUnsupported
	}
	if p.config.Codex.RemoteCompaction == "v2" {
		return p.remoteCompactV2(ctx, req, requested, model)
	}
	headerCtx := p.config.HeaderContext
	headerCtx.Provider, headerCtx.Model = p.config.Name, model
	identity := adapter.NewCodexIdentity(req.Session, p.config.Codex, p.config.identityTemplates(), headerCtx)
	scope := p.nativeReplayScope(model)
	url := resolveCompactURL(p.config.BaseURL, p.config.APIPath, (&adapter.CodexAdapter{}).GetAPIPath()+"/compact")
	requestBody, err := req.buildBody(model, scope, identity, p.config.Codex.InternalReplayEnabled(url, ""))
	if err != nil {
		return nil, err
	}
	bodyBytes, marshalErr := MarshalOutboundRequest(ctx, "codex", requestBody, p.messagePrivacy(requested, model))
	if marshalErr != nil {
		return nil, fmt.Errorf("failed to marshal remote compact request body: %w", marshalErr)
	}
	reportHTTPDebug(ctx, HTTPDebugEvent{
		Source:           "provider_wrapper",
		Phase:            "request",
		Protocol:         p.config.Type,
		Model:            model,
		Method:           http.MethodPost,
		URL:              url,
		RequestMetadata:  buildHTTPDebugRequestMetadataActiveWithBody(ctx, nil, p.config.Type, p.config.CompatibilityProfile, requestBody, bodyBytes),
		RequestBody:      truncateHTTPDebugBytes(bodyBytes, 32768),
		RequestBodyBytes: len(bodyBytes),
		RequestBodyRaw:   boundHTTPDebugRawBody(bodyBytes),
	})

	headers := buildCodexRemoteCompactHeaders(p.config.APIKey, p.config.Timeout, requestBody, p.config.Headers, identity)
	headers = ApplyModelCapabilityHeaders(headers, model, p.modelCapabilities())
	client := p.providerHTTPClient(false)
	responseBody, statusCode, err := sendRemoteCompactRequest(ctx, client, url, headers, bodyBytes)
	if err != nil {
		reportHTTPDebug(ctx, HTTPDebugEvent{
			Source:              "provider_wrapper",
			Phase:               "response",
			Protocol:            p.config.Type,
			Model:               model,
			Method:              http.MethodPost,
			URL:                 url,
			ResponseStatusCode:  statusCode,
			ResponseBodyBytes:   len(responseBody),
			ResponseBodyPreview: truncateHTTPDebugBytes(responseBody, 4096),
			ResponseBodyRaw:     boundHTTPDebugRawBody(responseBody),
			Error:               err.Error(),
		})
		return nil, err
	}
	reportHTTPDebug(ctx, HTTPDebugEvent{
		Source:              "provider_wrapper",
		Phase:               "response",
		Protocol:            p.config.Type,
		Model:               model,
		Method:              http.MethodPost,
		URL:                 url,
		ResponseStatusCode:  statusCode,
		ResponseBodyBytes:   len(responseBody),
		ResponseBodyPreview: truncateHTTPDebugBytes(responseBody, 4096),
		ResponseBodyRaw:     boundHTTPDebugRawBody(responseBody),
	})

	response, err := decodeCodexRemoteCompactResponse(req.History, responseBody)
	response.bindReplayScope(scope)
	return response, err
}

func (p *ProviderWrapper) nativeReplayScope(model string) string {
	if p == nil || p.config == nil {
		return ""
	}
	c := p.config
	if !UsesNativeReplay(c.Type) {
		return ""
	}
	return NativeReplayScope(c.Name, model, c.BaseURL, c.APIPath, c.CompatibilityProfile, c.APIKey, c.Headers)
}

// NewProvider 创建新的 Provider
func NewProvider(config *ProviderConfig) (LegacyChatProvider, error) {
	if config == nil {
		return nil, fmt.Errorf("provider config is required")
	}
	if err := agentconfig.ValidateCompatibilityProfile(config.Type, config.CompatibilityProfile); err != nil {
		return nil, fmt.Errorf("invalid provider compatibility profile: %w", err)
	}
	if err := config.Privacy.Validate(); err != nil {
		return nil, err
	}
	if err := config.Codex.Validate(config.Type, config.Headers, config.CodexHeaderTemplates); err != nil {
		return nil, err
	}

	// 创建 ProtocolAdapter
	a, err := adapter.NewAdapter(config.Type)
	if err != nil {
		return nil, fmt.Errorf("failed to create adapter: %w", err)
	}

	httpClient, streamHTTPClient := newProviderWrapperHTTPClients(config)
	return &ProviderWrapper{
		config:           config,
		adapter:          a,
		tokenizer:        NewTokenizer(providerTokenizerStrategy(config.Type)),
		limiter:          newTokenBucketLimiter(config.RequestsPerMinute),
		httpClient:       httpClient,
		streamHTTPClient: streamHTTPClient,
	}, nil
}

func newProviderWrapperHTTPClients(config *ProviderConfig) (*http.Client, *http.Client) {
	var timeout time.Duration
	var proxy *agentconfig.ProxyConfig
	var opts []runtimehttpclient.ProviderHTTPClientOptions
	if config != nil {
		timeout = config.Timeout
		proxy = config.Proxy
		if config.ResponseHeaderTimeout > 0 {
			opts = append(opts, runtimehttpclient.ProviderHTTPClientOptions{
				ResponseHeaderTimeout: config.ResponseHeaderTimeout,
			})
		}
	}

	client := newProviderHTTPClient(timeout, proxy, false, opts...)
	streamClient := &http.Client{
		Transport: client.Transport,
	}
	return client, streamClient
}

func (p *ProviderWrapper) providerHTTPClient(stream bool) *http.Client {
	if p == nil {
		return newProviderHTTPClient(0, nil, stream)
	}
	if stream {
		if p.streamHTTPClient != nil {
			return p.streamHTTPClient
		}
	} else if p.httpClient != nil {
		return p.httpClient
	}

	p.httpClientMu.Lock()
	defer p.httpClientMu.Unlock()
	if p.httpClient == nil || p.streamHTTPClient == nil {
		p.httpClient, p.streamHTTPClient = newProviderWrapperHTTPClients(p.config)
	}
	if stream {
		return p.streamHTTPClient
	}
	return p.httpClient
}

// responseHeaderTimeoutError is returned by doRequest when the response-header
// guard fires. Its message reuses the standard transport wording so
// isResponseHeaderTimeoutError (text match) classifies it as the
// hung-upstream signature; unlike wrapping context.DeadlineExceeded, the
// message stays clean (no "context deadline exceeded" suffix) and callers that
// assert on the message keep working.
type responseHeaderTimeoutError struct {
	timeout time.Duration
}

func (e *responseHeaderTimeoutError) Error() string {
	return fmt.Sprintf("timeout awaiting response headers (response-header guard after %s)", e.timeout)
}

func (e *responseHeaderTimeoutError) Timeout() bool   { return true }
func (e *responseHeaderTimeoutError) Temporary() bool { return true }

// cancelOnCloseReadCloser keeps the guarded request context alive while the
// caller is consuming the response body, then releases it when the body is
// closed. Cancelling as soon as headers arrive would tear down a still-live
// streaming response and defeat connection reuse; never cancelling would keep
// the child context reachable until the transport is collected.
type cancelOnCloseReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (r *cancelOnCloseReadCloser) Close() error {
	if r == nil {
		return nil
	}
	if r.cancel != nil {
		r.once.Do(r.cancel)
	}
	if r.ReadCloser == nil {
		return nil
	}
	return r.ReadCloser.Close()
}

// doRequest performs client.Do with a hard bound on the response-header wait.
// The transport-level ResponseHeaderTimeout only applies to HTTP/1.1; HTTP/2
// requests bypass it (the http2 transport used here has no equivalent wired
// up), so a half-dead upstream that accepts the connection and the request
// but never returns headers would hang forever — the exact shape seen on
// HTTP/2 providers. This guard covers both protocols, using the same
// watchdog pattern as the stream idle timeout: on timeout the request
// context is cancelled and RoundTrip is guaranteed to unwind, so no
// goroutine leaks; on success the response body keeps streaming under the
// still-live request context.
func (p *ProviderWrapper) doRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	timeout := DefaultResponseHeaderTimeout
	if p != nil && p.config != nil && p.config.ResponseHeaderTimeout > 0 {
		timeout = p.config.ResponseHeaderTimeout
	}
	if timeout <= 0 {
		return client.Do(req)
	}

	reqCtx, cancelRequest := context.WithCancel(req.Context())
	req = req.WithContext(reqCtx)

	type roundTripResult struct {
		resp *http.Response
		err  error
	}
	done := make(chan roundTripResult, 1)
	go func() {
		// NOTE: this must stay a raw client.Do — routing through
		// p.doRequest would recurse forever (one goroutine per level).
		resp, err := client.Do(req)
		done <- roundTripResult{resp: resp, err: err}
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-done:
		// Request finished normally. Deliberately do NOT call
		// cancelRequest() here: cancelling would tear down the (still
		// in-flight, body-not-yet-read) connection, defeating keep-alive
		// reuse. Transfer cancellation to the response body instead; the
		// wrapper releases the child context when the caller closes the body.
		if r.err == nil && r.resp != nil && r.resp.Body != nil {
			r.resp.Body = &cancelOnCloseReadCloser{
				ReadCloser: r.resp.Body,
				cancel:     cancelRequest,
			}
		} else {
			// A nil response/body cannot be consumed, so there is no
			// keep-alive lifecycle to preserve.
			if r.resp != nil && r.resp.Body != nil {
				_ = r.resp.Body.Close()
			}
			cancelRequest()
		}
		return r.resp, r.err
	case <-timer.C:
		// Abort the round trip; RoundTrip unwinds once the request context
		// is cancelled, so the goroutine does not leak.
		cancelRequest()
		r := <-done
		if r.resp != nil {
			// The response arrived inside the cancellation race window.
			return r.resp, nil
		}
		if r.err != nil && !errors.Is(r.err, context.Canceled) {
			return nil, r.err
		}
		// Reuse the transport-level wording so hung-upstream classification
		// (isResponseHeaderTimeoutError and the streak guard) treats this
		// attempt exactly like a ResponseHeaderTimeout.
		return nil, &responseHeaderTimeoutError{timeout: timeout}
	}
}

// Chat 执行聊天请求
func (p *ProviderWrapper) Chat(ctx context.Context, request ChatRequest) (*ChatResponse, error) {
	// 转换为 Adapter 请求
	adapterRequest := p.convertRequest(request)

	// 构建请求体
	if err := validateCodexRequest(p.adapter, adapterRequest); err != nil {
		return nil, err
	}
	requestBody := p.buildChatBody(adapterRequest)
	propagatePromptCacheKey(requestBody, request.Metadata, p.config.Type)
	bodyBytes, err := p.marshalChatRequest(ctx, request.Model, adapterRequest.Model, requestBody)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request body: %w", err)
	}

	// 构建请求 URL
	url := GenerationRequestURL(p.config.Type, p.buildURL(p.adapter.GetAPIPath(), adapterRequest.Model), adapterRequest.Model, false)
	reportHTTPDebug(ctx, HTTPDebugEvent{
		Source:           "provider_wrapper",
		Phase:            "request",
		Protocol:         p.config.Type,
		Model:            adapterRequest.Model,
		Method:           http.MethodPost,
		URL:              url,
		RequestMetadata:  buildHTTPDebugRequestMetadataActiveWithBody(ctx, request.Metadata, p.config.Type, p.config.CompatibilityProfile, requestBody, bodyBytes),
		RequestBody:      truncateHTTPDebugBytes(bodyBytes, 32768),
		RequestBodyBytes: len(bodyBytes),
		RequestBodyRaw:   boundHTTPDebugRawBody(bodyBytes),
	})

	// 创建 HTTP 请求
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// 设置请求头
	adapterConfig := adapter.AdapterConfig{
		UseResponsesLite: adapterRequest.UseResponsesLite,
		Identity:         adapterRequest.Identity,
		Type:             p.config.Type,
		APIKey:           p.config.APIKey,
		Timeout:          p.config.Timeout,
		Model:            adapterRequest.Model,
		RequestBody:      requestBody,
		Headers:          p.config.Headers,
	}
	headers := ApplyModelCapabilityHeaders(p.adapter.BuildHeaders(adapterConfig), adapterRequest.Model, p.modelCapabilities())
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	// 发送请求
	client := CodexTurnHTTPClient(p.providerHTTPClient(false), req, p.adapter.Name(), p.config.Name, adapterRequest.Model)
	resp, err := p.doRequest(client, req)
	if err != nil {
		reportHTTPDebug(ctx, HTTPDebugEvent{
			Source:   "provider_wrapper",
			Phase:    "response",
			Protocol: p.config.Type,
			Model:    adapterRequest.Model,
			Method:   http.MethodPost,
			URL:      url,
			Error:    err.Error(),
		})
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()

	// 检查状态码
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		reportHTTPDebug(ctx, HTTPDebugEvent{
			Source:              "provider_wrapper",
			Phase:               "response",
			Protocol:            p.config.Type,
			Model:               adapterRequest.Model,
			Method:              http.MethodPost,
			URL:                 url,
			ResponseStatusCode:  resp.StatusCode,
			ResponseBodyBytes:   len(body),
			ResponseBodyPreview: truncateHTTPDebugBytes(body, 4096),
			ResponseBodyRaw:     boundHTTPDebugRawBody(body),
			Error:               fmt.Sprintf("HTTP %d", resp.StatusCode),
		})
		return nil, newProviderHTTPError(resp.StatusCode, string(body), resp.Header)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	reportHTTPDebug(ctx, HTTPDebugEvent{
		Source:              "provider_wrapper",
		Phase:               "response",
		Protocol:            p.config.Type,
		Model:               adapterRequest.Model,
		Method:              http.MethodPost,
		URL:                 url,
		ResponseStatusCode:  resp.StatusCode,
		ResponseBodyBytes:   len(body),
		ResponseBodyPreview: truncateHTTPDebugBytes(body, 4096),
		ResponseBodyRaw:     boundHTTPDebugRawBody(body),
	})
	if err := validateNonStreamingChatResponseBody(p.config.Type, body); err != nil {
		return nil, err
	}

	body = agentconfig.StripMarkersBytes(body, agentconfig.ResolveResponseMarkers(p.config.ResponseMarkerRules, adapterRequest.Model))

	// 使用 adapter 处理响应
	callbacks := adapter.StreamCallbacks{
		OnText: func(content string) {
			if !request.Stream || content == "" {
				return
			}
			reportStreamChunk(ctx, StreamChunk{
				Type:    EventTypeText,
				Content: content,
				Metadata: map[string]interface{}{
					"provider": p.config.Type,
					"model":    adapterRequest.Model,
				},
			})
		},
		OnReasoning: func(reasoning string) {
			if !request.Stream || reasoning == "" {
				return
			}
			reportStreamChunk(ctx, StreamChunk{
				Type:    EventTypeReasoning,
				Content: reasoning,
				Metadata: map[string]interface{}{
					"provider": p.config.Type,
					"model":    adapterRequest.Model,
				},
			})
		},
		OnImage: func(metadata map[string]interface{}) {
			if !request.Stream || len(metadata) == 0 {
				return
			}
			chunkMetadata := map[string]interface{}{
				"provider": p.config.Type,
				"model":    adapterRequest.Model,
			}
			for key, value := range metadata {
				chunkMetadata[key] = value
			}
			reportStreamChunk(ctx, StreamChunk{
				Type:     EventTypeImage,
				Metadata: chunkMetadata,
			})
		},
		OnToolCall: func() {
			if !request.Stream {
				return
			}
			// 纯 tool-call 轮次的首字信号（见 adapter.StreamCallbacks.OnToolCall）。
			reportStreamChunk(ctx, StreamChunk{
				Type: EventTypeToolCall,
				Metadata: map[string]interface{}{
					"provider": p.config.Type,
					"model":    adapterRequest.Model,
				},
			})
		},
	}
	assistantMsg, err := p.adapter.HandleResponse(request.Stream, bytes.NewReader(body), callbacks)
	if err != nil {
		return nil, fmt.Errorf("failed to handle response: %w", err)
	}
	assistantMsg = p.normalizeAssistantMessage(adapterRequest.Model, assistantMsg)
	if assistantMessageHasTruncatedToolCall(assistantMsg) {
		return nil, fmt.Errorf("truncated_tool_call: model output was truncated before completing a tool call; split long file writes into smaller chunks and retry")
	}
	if err := validateAssistantMessageSemantics(assistantMsg); err != nil {
		return nil, err
	}
	if strings.EqualFold(strings.TrimSpace(p.config.Type), "codex") {
		if outputDir := strings.TrimSpace(stringValue(request.Metadata[MetadataKeyGeneratedImageOutputDir])); outputDir != "" {
			if _, imageErr := ProcessCodexAssistantImageGenerationWithOptions(assistantMsg, outputDir, CodexImageGenerationOptionsFromMetadata(request.Metadata)); imageErr != nil {
				metadata := decodeMapAny(assistantMsg["metadata"])
				if metadata == nil {
					metadata = map[string]interface{}{}
				}
				metadata["generated_images_error"] = imageErr.Error()
				assistantMsg["metadata"] = metadata
			}
		}
	}

	content, _ := assistantMsg["content"].(string)
	usage, usageSource := p.requestUsage(request, body, assistantMsg, content)

	// 构建响应
	response := &ChatResponse{
		ID:      fmt.Sprintf("chat_%d", time.Now().Unix()),
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   request.Model,
		Choices: []Choice{
			{
				Index: 0,
				Message: Message{
					Role:    "assistant",
					Content: content,
				},
				FinishReason: assistantMessageFinishReason(assistantMsg),
			},
		},
		Usage: chatUsageFromTokenUsage(usage),
	}
	if usageSource != "" {
		response.Metadata = map[string]interface{}{
			"usage_source": usageSource,
		}
	}
	if metadata := decodeMapAny(assistantMsg["metadata"]); len(metadata) > 0 {
		response.Choices[0].Message.Metadata = cloneMapStringAny(metadata)
	}

	// 提取 tool_calls
	if toolCalls, ok := assistantMsg["tool_calls"]; ok {
		switch tcSlice := toolCalls.(type) {
		case []interface{}:
			if len(tcSlice) > 0 {
				response.Choices[0].Message.ToolCalls = p.convertToolCalls(tcSlice)
				if response.Choices[0].FinishReason == "stop" {
					response.Choices[0].FinishReason = "tool_calls"
				}
			}
		case []map[string]interface{}:
			if len(tcSlice) > 0 {
				normalized := make([]interface{}, 0, len(tcSlice))
				for _, tc := range tcSlice {
					normalized = append(normalized, tc)
				}
				response.Choices[0].Message.ToolCalls = p.convertToolCalls(normalized)
				if response.Choices[0].FinishReason == "stop" {
					response.Choices[0].FinishReason = "tool_calls"
				}
			}
		}
	}

	if reasoningBlock := extractReasoningFromAssistantMessage(assistantMsg); reasoningBlock != nil {
		response.Choices[0].Message.Reasoning = reasoningBlock.DisplayText()
		if response.Metadata == nil {
			response.Metadata = make(map[string]interface{})
		}
		response.Metadata[assistantReasoningDetailsKey] = reasoningBlock.ToMap()
	} else if reasoning, ok := assistantMsg["reasoning_content"].(string); ok {
		if response.Metadata == nil {
			response.Metadata = make(map[string]interface{})
		}
		response.Metadata["reasoning_content"] = reasoning
		if reasoning != "" {
			response.Choices[0].Message.Reasoning = reasoning
		}
	}

	return response, nil
}

// ChatStream 执行流式聊天请求
func (p *ProviderWrapper) ChatStream(ctx context.Context, request ChatRequest, onResponse func(ChatChunk)) error {
	if p.shouldUseCodexWebSocket(request.Model) {
		policy := newProviderRetryPolicy(p.config.MaxRetries, p.config.MaxTransportRetries, p.config.RetryTuning, p.config.RetryRules)
		ctx = withStandaloneCodexSample(ctx, request.Session, applyRequestRetryPolicy(policy, request.Metadata))
	}
	// 转换为 Adapter 请求
	adapterRequest := p.convertRequest(request)
	adapterRequest.Stream = true

	// 构建请求体
	if err := validateCodexRequest(p.adapter, adapterRequest); err != nil {
		return err
	}
	requestBody := p.buildChatBody(adapterRequest)
	propagatePromptCacheKey(requestBody, request.Metadata, p.config.Type)
	bodyBytes, err := p.marshalChatRequest(ctx, request.Model, adapterRequest.Model, requestBody)
	if err != nil {
		return fmt.Errorf("failed to marshal request body: %w", err)
	}

	// 构建请求 URL
	url := GenerationRequestURL(p.config.Type, p.buildURL(p.adapter.GetAPIPath(), adapterRequest.Model), adapterRequest.Model, true)
	reportHTTPDebug(ctx, HTTPDebugEvent{
		Source:           "provider_wrapper",
		Phase:            "request",
		Protocol:         p.config.Type,
		Model:            adapterRequest.Model,
		Method:           http.MethodPost,
		URL:              url,
		RequestMetadata:  buildHTTPDebugRequestMetadataActiveWithBody(ctx, request.Metadata, p.config.Type, p.config.CompatibilityProfile, requestBody, bodyBytes),
		RequestBody:      truncateHTTPDebugBytes(bodyBytes, 32768),
		RequestBodyBytes: len(bodyBytes),
		RequestBodyRaw:   boundHTTPDebugRawBody(bodyBytes),
	})

	// 创建 HTTP 请求
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(bodyBytes))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	// 设置请求头
	adapterConfig := adapter.AdapterConfig{
		UseResponsesLite: adapterRequest.UseResponsesLite,
		Identity:         adapterRequest.Identity,
		Type:             p.config.Type,
		APIKey:           p.config.APIKey,
		Timeout:          p.config.Timeout,
		Model:            adapterRequest.Model,
		RequestBody:      requestBody,
		Headers:          p.config.Headers,
	}
	headers := ApplyModelCapabilityHeaders(p.adapter.BuildHeaders(adapterConfig), adapterRequest.Model, p.modelCapabilities())
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	// 发送请求
	client := p.providerHTTPClient(true)
	resp, err := p.doStreamingRequest(client, req, bodyBytes, adapterRequest.Model)
	defer AbortCodexResponse(resp)
	if err != nil {
		reportHTTPDebug(ctx, HTTPDebugEvent{
			Source:   "provider_wrapper",
			Phase:    "response",
			Protocol: p.config.Type,
			Model:    adapterRequest.Model,
			Method:   http.MethodPost,
			URL:      url,
			Error:    err.Error(),
		})
		return fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()

	// 检查状态码
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		reportHTTPDebug(ctx, HTTPDebugEvent{
			Source:              "provider_wrapper",
			Phase:               "response",
			Protocol:            p.config.Type,
			Model:               adapterRequest.Model,
			Method:              http.MethodPost,
			URL:                 url,
			ResponseStatusCode:  resp.StatusCode,
			ResponseBodyBytes:   len(body),
			ResponseBodyPreview: truncateHTTPDebugBytes(body, 4096),
			ResponseBodyRaw:     boundHTTPDebugRawBody(body),
			Error:               fmt.Sprintf("HTTP %d", resp.StatusCode),
		})
		return newProviderHTTPError(resp.StatusCode, string(body), resp.Header)
	}

	// 使用 adapter 处理流式响应
	callbacks := adapter.StreamCallbacks{
		OnText: func(content string) {
			if onResponse != nil && content != "" {
				onResponse(ChatChunk{
					ID:      fmt.Sprintf("chat_%d", time.Now().Unix()),
					Object:  "chat.completion.chunk",
					Created: time.Now().Unix(),
					Model:   request.Model,
					Choices: []ChoiceChunk{
						{
							Index: 0,
							Delta: MessageDelta{
								Content: content,
							},
						},
					},
				})
			}
		},
		OnReasoning: func(reasoning string) {
			if onResponse != nil && reasoning != "" {
				onResponse(ChatChunk{
					ID:      fmt.Sprintf("chat_%d", time.Now().Unix()),
					Object:  "chat.completion.chunk",
					Created: time.Now().Unix(),
					Model:   request.Model,
					Choices: []ChoiceChunk{
						{
							Index: 0,
							Delta: MessageDelta{
								Reasoning: reasoning,
							},
						},
					},
				})
			}
		},
	}

	var responseBuffer bytes.Buffer
	streamReader := p.normalizeStreamReadCloser(adapterRequest.Model, newTeeReadCloser(wrapStreamIdleTimeout(resp.Body, p.streamReadTimeout()), &responseBuffer))
	defer streamReader.Close()
	callbacks.CodexRecovery = CodexRecoveryFor(resp)
	assistantMsg, err := p.adapter.HandleResponse(true, streamReader, callbacks)
	_ = streamReader.Close()
	responseBody := append([]byte(nil), responseBuffer.Bytes()...)
	if err == nil {
		assistantMsg = p.normalizeAssistantMessage(adapterRequest.Model, assistantMsg)
		err = validateStreamingAggregateResponse(p.config.Type, responseBody, assistantMsg)
	}
	err = finishCodexAttempt(resp, err)
	reportHTTPDebug(ctx, HTTPDebugEvent{
		Source:              "provider_wrapper",
		Phase:               "response",
		Protocol:            p.config.Type,
		Model:               adapterRequest.Model,
		Method:              http.MethodPost,
		URL:                 url,
		ResponseStatusCode:  resp.StatusCode,
		ResponseBodyBytes:   len(responseBody),
		ResponseBodyPreview: truncateHTTPDebugBytes(responseBody, 4096),
		ResponseBodyRaw:     boundHTTPDebugRawBody(responseBody),
		Error:               errorString(err),
	})
	if err != nil {
		return fmt.Errorf("failed to handle stream response: %w", err)
	}
	if assistantMessageHasTruncatedToolCall(assistantMsg) {
		return fmt.Errorf("truncated_tool_call: model output was truncated before completing a tool call; split long file writes into smaller chunks and retry")
	}

	if err := finishStreamBudget(ctx, responseBody, assistantMsg); err != nil {
		return err
	}
	// 发送结束块（如果完成原因不是 stop）
	if finishReason, ok := assistantMsg["finish_reason"].(string); ok && finishReason != "" {
		onResponse(ChatChunk{
			ID:      fmt.Sprintf("chat_%d", time.Now().Unix()),
			Object:  "chat.completion.chunk",
			Created: time.Now().Unix(),
			Model:   request.Model,
			Choices: []ChoiceChunk{
				{
					Index:        0,
					Delta:        MessageDelta{},
					FinishReason: finishReason,
				},
			},
		})
	}

	return nil
}

// Name 返回提供者名称
func (p *ProviderWrapper) Name() string {
	return p.adapter.Name()
}

// SupportedModels 返回支持的模型列表
func (p *ProviderWrapper) SupportedModels() []string {
	if len(p.config.SupportedModels) > 0 {
		return append([]string(nil), p.config.SupportedModels...)
	}

	// 简化实现，返回常见模型
	switch p.config.Type {
	case "openai":
		return []string{"gpt-4", "gpt-4-turbo", "gpt-3.5-turbo", "gpt-4o", "o1", "o1-mini"}
	case "anthropic":
		return []string{
			"claude-fable-5",
			"claude-mythos-5",
			"claude-opus-5",
			"claude-sonnet-5",
			"claude-opus-4-8",
			"claude-opus-4-7",
			"claude-opus-4-6",
			"claude-sonnet-4-6",
			"claude-haiku-4-5",
		}
	case "gemini":
		return []string{"gemini-pro", "gemini-1.5-pro"}
	case "codex":
		return []string{"gpt-4-turbo", "gpt-4o"}
	default:
		return []string{"gpt-4"}
	}
}

// ModelSources reports provenance, not permission or successful inference.
// Read the original provider config: the routing alias set has lost this distinction.
func (p *ProviderWrapper) ModelSources() map[string]string {
	sources := make(map[string]string)
	if p == nil || p.config == nil {
		return sources
	}
	source := "configured"
	if len(p.config.SupportedModels) == 0 {
		source = "example"
	}
	for _, name := range p.SupportedModels() {
		sources[strings.TrimSpace(name)] = source
	}
	for alias, target := range p.config.ModelMappings {
		sources[strings.TrimSpace(target)] = "mapped"
		sources[strings.TrimSpace(alias)] = "mapped"
	}
	if name := p.DefaultModelName(); name != "" {
		sources[name] = "configured"
	}
	for name := range sources {
		if agentconfig.ConcreteModelName(name) == "" {
			delete(sources, name)
		}
	}
	return sources
}

// ConfiguredModelAvailability checks the model sent to the account, not its
// alias, capability card or the protocol defaults returned by SupportedModels.
func (p *ProviderWrapper) ConfiguredModelAvailability(requestedModel string) (bool, bool) {
	if p == nil || p.config == nil {
		return false, false
	}
	model := strings.TrimSpace(requestedModel)
	if model == "" {
		model = p.DefaultModelName()
	}
	return ConfiguredModelAvailability(model, p.config.ModelMappings, p.config.SupportedModels)
}

// ConfiguredModelAvailability applies the same one-step mapping as the request
// adapter. Callers supply the requested model (or provider default), not a
// pre-mapped name. Only a non-empty supported_models list is authoritative.
func ConfiguredModelAvailability(model string, mappings map[string]string, supportedModels []string) (supported, configured bool) {
	if len(supportedModels) == 0 {
		return false, false
	}
	target := strings.TrimSpace(mapProviderModel(model, mappings))
	if target == "" {
		return false, true
	}
	for _, name := range supportedModels {
		if strings.EqualFold(strings.TrimSpace(name), target) {
			return true, true
		}
	}
	return false, true
}

func (p *ProviderWrapper) resolveModel(model string) string {
	if model == "" {
		model = p.config.DefaultModel
	}
	return mapProviderModel(model, p.config.ModelMappings)
}

func mapProviderModel(model string, mappings map[string]string) string {
	if model == "" {
		return model
	}
	if mapped := mappings[model]; mapped != "" {
		return mapped
	}
	if wildcard := mappings["*"]; wildcard != "" {
		return wildcard
	}
	return model
}

// Call ???? Runtime ?????????
func (p *ProviderWrapper) Call(ctx context.Context, req *LLMRequest) (*LLMResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	ctx = withHTTPDebugRequestMetadata(ctx, req.Metadata)
	if err := p.limiter.Wait(ctx); err != nil {
		return nil, fmt.Errorf("rate limit wait cancelled: %w", err)
	}
	revalidateProjectMemory(ctx, req)
	if req.Stream {
		response, err := p.callStreamingAggregate(ctx, req)
		if err == nil && response != nil {
			p.startSessionTitle(ctx, req)
		}
		return response, err
	}

	chatReq := p.toChatRequest(req)
	// Validate once before entering the provider retry loop. The Codex
	// Responses input is deterministic for a given history; a malformed tool
	// trace cannot be repaired by replaying it or rotating a provider.
	if err := validateCodexRequest(p.adapter, p.convertRequest(chatReq)); err != nil {
		return nil, err
	}
	policy := newProviderRetryPolicy(p.config.MaxRetries, p.config.MaxTransportRetries, p.config.RetryTuning, p.config.RetryRules)
	policy = applyRequestRetryPolicy(policy, req.Metadata)
	var lastErr error
	startedAt := time.Now()
	resolvedModel := p.resolveModel(chatReq.Model)
	activeMaxAttempts := policy.initialMaxAttempts()
	maxTokensRecovered := false
	clientStateStripped := false
	outputBudgetEscalations := 0
	var consecutiveHeaderTimeouts int
	var transportAttempts int
	var degenerateReplies int
	var malformedSyntaxResamples int

	for attempt := 1; retryAttemptAllowed(policy.MaxAttempts, attempt) && transportAttemptAllowed(policy.MaxTransportAttempts, transportAttempts); attempt++ {
		attemptCtx := withHTTPDebugRetryAttempt(ctx, attempt, activeMaxAttempts)
		if attempt > 1 {
			revalidateProjectMemory(attemptCtx, req)
		}
		chatResp, err := p.Chat(attemptCtx, chatReq)
		if err == nil {
			if chatResp == nil {
				err = fmt.Errorf("empty provider response")
			} else if choicesErr := newEmptyProviderChoicesError(chatResp); choicesErr != nil {
				err = choicesErr
			} else if reasoningErr := newReasoningOnlyEmptyReplyError(chatResp); reasoningErr != nil {
				err = reasoningErr
			} else {
				p.startSessionTitle(ctx, req)
				return p.toLLMResponse(chatResp), nil
			}
		}

		lastErr = err
		// P0-3 item 4：被判失败/重放的尝试同样消耗了 provider 预算。把已解码响应
		// 里 provider 上报的 usage 记入 ctx 账本，由 agent 层计入 run 用量与预算，
		// 而不是只给最终成功的那一次记账。
		RecordDiscardedChatUsage(attemptCtx, chatResp)
		// A finite provider or transport budget is the configured retry
		// phase: response-header failures must be allowed to consume that
		// budget instead of being stopped by the unlimited-loop guard. Only
		// when both budgets are unlimited/disabled does the hung-upstream
		// guard apply. Once it fires, hand the transient failure to an
		// enclosing finite runtime loop rather than making it terminal.
		if policy.MaxAttempts <= 0 &&
			policy.MaxTransportAttempts <= 0 &&
			trackHeaderTimeoutStreak(&consecutiveHeaderTimeouts, err) {
			reportHTTPDebug(attemptCtx, HTTPDebugEvent{
				Source:   "provider_wrapper",
				Phase:    "response",
				Protocol: p.config.Type,
				Model:    resolvedModel,
				Method:   http.MethodPost,
				URL:      p.buildURL(p.adapter.GetAPIPath(), resolvedModel),
				Error:    "repeated response-header timeout; upstream appears hung, aborting retries",
			})
			// The guard intentionally cuts short an unlimited provider-local
			// retry burst. Hand the transient transport failure to the
			// enclosing runtime retry loop instead of making it terminal.
			return nil, markRetryExhaustedForNextLayer("provider call failed after retries", attempt, err)
		}
		if IsHistoryRejection(err) {
			return nil, err
		}
		// A replayed reasoning item whose encrypted_content the upstream cannot
		// verify fails the whole request deterministically. When the recovery is
		// configured, rebuild once without replayed reasoning items instead of
		// resending the same unverifiable ciphertext.
		if applyInvalidEncryptedContentRecovery(&clientStateStripped, policy.StripClientStateOnInvalidEncryptedContent, err) {
			chatReq.Metadata = withStrippedReasoningClientState(chatReq.Metadata)
			reportHTTPDebug(attemptCtx, HTTPDebugEvent{
				Source:      "provider_wrapper",
				Phase:       "response",
				Protocol:    p.config.Type,
				Model:       resolvedModel,
				Method:      http.MethodPost,
				URL:         p.buildURL(p.adapter.GetAPIPath(), resolvedModel),
				Attempt:     attempt,
				MaxAttempts: activeMaxAttempts,
				Error:       "invalid_encrypted_content: stripped replayed reasoning client state for the next attempt",
			})
			if activeMaxAttempts < attempt+1 {
				activeMaxAttempts = attempt + 1
			}
			if policy.MaxAttempts > 0 && policy.MaxAttempts < activeMaxAttempts {
				policy.MaxAttempts = activeMaxAttempts
			}
			continue
		}
		// Deterministic max_tokens ceiling rejections can be repaired once by
		// lowering the request budget to the provider-reported limit.
		if !maxTokensRecovered && applyMaxTokensLimitRecovery(&chatReq.MaxTokens, err) {
			maxTokensRecovered = true
			if activeMaxAttempts < attempt+1 {
				activeMaxAttempts = attempt + 1
			}
			if policy.MaxAttempts > 0 && policy.MaxAttempts < activeMaxAttempts {
				policy.MaxAttempts = activeMaxAttempts
			}
			continue
		}
		// A reasoning-only empty reply or a truncated tool call burned the whole
		// completion budget (finish_reason=length). Widen the budget handed to
		// the next attempt instead of replaying the identical one; the retry
		// loop below keeps its own budget, backoff and events.
		if escalateOutputBudgetForDegenerateReply(&chatReq.MaxTokens, outputBudgetEscalations, err) {
			outputBudgetEscalations++
			reportHTTPDebug(attemptCtx, HTTPDebugEvent{
				Source:      "provider_wrapper",
				Phase:       "response",
				Protocol:    p.config.Type,
				Model:       resolvedModel,
				Method:      http.MethodPost,
				URL:         p.buildURL(p.adapter.GetAPIPath(), resolvedModel),
				Attempt:     attempt,
				MaxAttempts: activeMaxAttempts,
				Error: fmt.Sprintf("%s: widened max_tokens to %d for the next attempt",
					classifyRetryableLLMError(err).Reason, chatReq.MaxTokens),
			})
			if activeMaxAttempts < attempt+1 {
				activeMaxAttempts = attempt + 1
			}
			if policy.MaxAttempts > 0 && policy.MaxAttempts < activeMaxAttempts {
				policy.MaxAttempts = activeMaxAttempts
			}
		}
		// A run of degenerate replies means the same prompt keeps burning its
		// whole completion budget on reasoning. The budget widening above is the
		// only lever that changes the next sample; once it is exhausted the loop
		// stops here with a terminal exhaustion error instead of replaying the
		// identical request until the attempt budget is gone.
		if trackMalformedSyntaxResample(&malformedSyntaxResamples, err) {
			return nil, markRetryExhausted(
				"provider call aborted after replaying a syntax-degenerate tool-arguments request", attempt, err)
		}
		if trackDegenerateOutputReply(&degenerateReplies, err) {
			return nil, markRetryExhausted(
				"provider call aborted after repeated degenerate replies", attempt, err)
		}
		// P0-3 item 3：provider 层重采样与 agent 层反馈回注共享同一份 per-run
		// 退化恢复配额，避免两层计数相乘。
		if !consumeDegenerateRecoveryBudget(attemptCtx, err) {
			return nil, markRetryExhausted(
				"provider call aborted after the shared degenerate-recovery budget was exhausted", attempt, err)
		}
		// Charge a transport failure to the transport budget immediately after
		// the failed call.  prepareRetry waits for the backoff delay, so counting
		// afterwards can let the parent context expire during that wait before
		// the configured transport ceiling is observed.
		transportFailure := isTransportBudgetError(err)
		if transportFailure {
			transportAttempts++
			if policy.MaxTransportAttempts > 0 && transportAttempts >= policy.MaxTransportAttempts {
				// The tighter transport budget is exhausted before any
				// response was received: the upstream is unreachable right
				// now. The transport budget still binds inside this loop
				// (fast-fail instead of burning the business budget), but
				// the transient failure is handed to the enclosing runtime
				// loop, which owns the total retry guarantee and can retry
				// after a backoff once the upstream recovers.
				return nil, markRetryExhaustedForNextLayer("provider transport call failed after retries", policy.MaxTransportAttempts, err)
			}
		}
		retryResult, retryErr := prepareRetry(attemptCtx, policy, startedAt, attempt, err, retryExecutionMeta{
			Source:   "provider_wrapper",
			Protocol: p.config.Type,
			Model:    resolvedModel,
		})
		if retryErr != nil {
			return nil, retryErr
		}
		activeMaxAttempts = retryResult.MaxAttempts
		if isReasoningOnlyStopReply(err) {
			// 正常 stop 的 reasoning-only（模型只输出了思维链就结束）：同一条
			// prompt 重采样只会复现同一个退化样本，继续循环只会把 attempt
			// 预算烧在相同请求上（线上事故里连续 3 次退化后直接终态报错）。
			// 直接交回上层：agent loop 的反馈回注会改写 prompt 后再请求，
			// 而 length 型仍留在循环里吃预算升级（8k→16k→32k→64k）。
			return nil, err
		}
		if !retryResult.Decision.Retryable {
			return nil, err
		}
		if retryResult.Retry {
			continue
		}
	}

	// Business budget exhausted. Transport/stream-class failures are handed to
	// the enclosing runtime loop (it owns the total retry guarantee); only
	// deterministic, non-retryable failures become terminal here.
	if isHandoffEligibleError(lastErr) {
		return nil, markRetryExhaustedForNextLayer("provider call failed after retries", policy.MaxAttempts, lastErr)
	}
	return nil, markRetryExhausted("provider call failed after retries", policy.MaxAttempts, lastErr)
}

type emptyProviderChoicesError struct {
	model string
}

func (e *emptyProviderChoicesError) Error() string {
	if e == nil {
		return ""
	}
	parts := []string{"empty_provider_choices"}
	if model := strings.TrimSpace(e.model); model != "" {
		parts = append(parts, fmt.Sprintf("model=%s", model))
	}
	return strings.Join(parts, ": ")
}

func (e *emptyProviderChoicesError) RetryErrorCode() string {
	return "empty_provider_choices"
}

func newEmptyProviderChoicesError(resp *ChatResponse) error {
	if resp == nil || len(resp.Choices) > 0 {
		return nil
	}
	return &emptyProviderChoicesError{model: resp.Model}
}

func validateNonStreamingChatResponseBody(protocol string, body []byte) error {
	if !strings.EqualFold(strings.TrimSpace(protocol), "openai") {
		return nil
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	rawChoices, exists := payload["choices"]
	if !exists {
		return &emptyProviderChoicesError{}
	}
	if len(rawChoices) == 0 || strings.EqualFold(strings.TrimSpace(string(rawChoices)), "null") {
		return &emptyProviderChoicesError{model: stringFromRawJSON(payload["model"])}
	}
	var choices []json.RawMessage
	if err := json.Unmarshal(rawChoices, &choices); err == nil && len(choices) == 0 {
		return &emptyProviderChoicesError{model: stringFromRawJSON(payload["model"])}
	}
	return nil
}

func stringFromRawJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return value
}

type reasoningOnlyEmptyReplyError struct {
	finishReason string
	usage        Usage
}

func (e *reasoningOnlyEmptyReplyError) Error() string {
	if e == nil {
		return ""
	}
	parts := []string{"reasoning_only_empty_reply"}
	if reason := strings.TrimSpace(e.finishReason); reason != "" {
		parts = append(parts, fmt.Sprintf("finish_reason=%s", reason))
	}
	parts = append(parts, "reasoning_present=true", "content_empty=true", "tool_calls=0")
	if usage := reasoningOnlyUsageForensics(e.usage); usage != "" {
		parts = append(parts, usage)
	}
	return strings.Join(parts, ": ")
}

func (e *reasoningOnlyEmptyReplyError) RetryErrorCode() string {
	return "reasoning_only_empty_reply"
}

func newReasoningOnlyEmptyReplyError(resp *ChatResponse) error {
	if resp == nil || len(resp.Choices) == 0 {
		return nil
	}

	choice := resp.Choices[0]
	message := choice.Message
	if strings.TrimSpace(message.Content) != "" || len(message.ToolCalls) > 0 {
		return nil
	}

	reasoning := strings.TrimSpace(message.Reasoning)
	if reasoning == "" && len(message.Metadata) > 0 {
		if metaReasoning, ok := message.Metadata["reasoning_content"].(string); ok {
			reasoning = strings.TrimSpace(metaReasoning)
		}
	}
	if reasoning == "" {
		return nil
	}

	finishReason := strings.TrimSpace(choice.FinishReason)
	if finishReason == "" {
		finishReason = strings.TrimSpace(resp.FinishReason)
	}
	return &reasoningOnlyEmptyReplyError{finishReason: finishReason, usage: resp.Usage}
}

// reasoningOnlyUsageForensics renders the token accounting that separates the two
// root causes of a reasoning-only reply: "the model spent the completion budget on
// reasoning" (completion_tokens 与 reasoning_tokens 接近，常伴 finish_reason=length)
// versus "the provider reported no budget pressure" (finish_reason=stop 下的主动
// 空答复)。上层据此在"扩大 max_tokens"与"改写 prompt 重新提问"之间选择。
func reasoningOnlyUsageForensics(usage Usage) string {
	parts := make([]string, 0, 3)
	if usage.PromptTokens > 0 {
		parts = append(parts, fmt.Sprintf("prompt_tokens=%d", usage.PromptTokens))
	}
	if usage.CompletionTokens > 0 {
		parts = append(parts, fmt.Sprintf("completion_tokens=%d", usage.CompletionTokens))
	}
	if usage.ReasoningTokens > 0 {
		parts = append(parts, fmt.Sprintf("reasoning_tokens=%d", usage.ReasoningTokens))
	}
	return strings.Join(parts, " ")
}

func (p *ProviderWrapper) buildStreamingBody(ctx context.Context, chatReq ChatRequest) (adapter.RequestConfig, map[string]interface{}, []byte, map[string]string, error) {
	adapterRequest := p.convertRequest(chatReq)
	adapterRequest.Stream = true
	if err := validateCodexRequest(p.adapter, adapterRequest); err != nil {
		return adapter.RequestConfig{}, nil, nil, nil, err
	}
	requestBody := p.buildChatBody(adapterRequest)
	propagatePromptCacheKey(requestBody, chatReq.Metadata, p.config.Type)
	bodyBytes, err := p.marshalChatRequest(ctx, chatReq.Model, adapterRequest.Model, requestBody)
	if err != nil {
		return adapter.RequestConfig{}, nil, nil, nil, fmt.Errorf("failed to marshal request body: %w", err)
	}
	adapterConfig := adapter.AdapterConfig{
		UseResponsesLite: adapterRequest.UseResponsesLite,
		Identity:         adapterRequest.Identity,
		Type:             p.config.Type,
		APIKey:           p.config.APIKey,
		Timeout:          p.config.Timeout,
		Model:            adapterRequest.Model,
		RequestBody:      requestBody,
		Headers:          p.config.Headers,
	}
	return adapterRequest, requestBody, bodyBytes, ApplyModelCapabilityHeaders(p.adapter.BuildHeaders(adapterConfig), adapterRequest.Model, p.modelCapabilities()), nil
}

func (p *ProviderWrapper) callStreamingAggregate(ctx context.Context, req *LLMRequest) (*LLMResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}

	request := p.toChatRequest(req)
	adapterRequest, requestBody, bodyBytes, headers, err := p.buildStreamingBody(ctx, request)
	if err != nil {
		return nil, err
	}

	url := GenerationRequestURL(p.config.Type, p.buildURL(p.adapter.GetAPIPath(), adapterRequest.Model), adapterRequest.Model, true)
	client := p.providerHTTPClient(true)
	policy := newProviderRetryPolicy(p.config.MaxRetries, p.config.MaxTransportRetries, p.config.RetryTuning, p.config.RetryRules)
	policy = applyRequestRetryPolicy(policy, req.Metadata)
	ctx = withStandaloneCodexSample(ctx, req.Session, policy)
	var lastErr error
	startedAt := time.Now()
	activeMaxAttempts := policy.initialMaxAttempts()
	maxTokensRecovered := false
	clientStateStripped := false
	outputBudgetEscalations := 0
	var consecutiveHeaderTimeouts int
	var transportAttempts int
	var degenerateReplies int
	var malformedSyntaxResamples int

	for attempt := 1; retryAttemptAllowed(policy.MaxAttempts, attempt) && transportAttemptAllowed(policy.MaxTransportAttempts, transportAttempts); attempt++ {
		attemptCtx := withHTTPDebugRetryAttempt(ctx, attempt, activeMaxAttempts)
		if attempt > 1 && revalidateProjectMemory(attemptCtx, req) {
			adapterRequest, requestBody, bodyBytes, headers, err = p.buildStreamingBody(ctx, request)
			if err != nil {
				return nil, err
			}
		}
		reportHTTPDebug(attemptCtx, HTTPDebugEvent{
			Source:           "provider_wrapper",
			Phase:            "request",
			Protocol:         p.config.Type,
			Model:            adapterRequest.Model,
			Method:           http.MethodPost,
			URL:              url,
			RequestMetadata:  buildHTTPDebugRequestMetadataActiveWithBody(attemptCtx, req.Metadata, p.config.Type, p.config.CompatibilityProfile, requestBody, bodyBytes),
			RequestBody:      truncateHTTPDebugBytes(bodyBytes, 32768),
			RequestBodyBytes: len(bodyBytes),
			RequestBodyRaw:   boundHTTPDebugRawBody(bodyBytes),
		})

		httpReq, err := http.NewRequestWithContext(attemptCtx, "POST", url, bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, fmt.Errorf("failed to create request: %w", err)
		}
		for key, value := range headers {
			httpReq.Header.Set(key, value)
		}

		resp, err := p.doStreamingRequest(client, httpReq, bodyBytes, adapterRequest.Model)
		if ReplayBlocked(err) {
			return nil, err
		}
		defer AbortCodexResponse(resp)
		if err != nil {
			reportHTTPDebug(attemptCtx, HTTPDebugEvent{
				Source:   "provider_wrapper",
				Phase:    "response",
				Protocol: p.config.Type,
				Model:    adapterRequest.Model,
				Method:   http.MethodPost,
				URL:      url,
				Error:    err.Error(),
			})
			lastErr = fmt.Errorf("failed to send request: %w", err)
			// A finite provider or transport budget is the configured retry
			// phase: response-header failures must be allowed to consume that
			// budget instead of being stopped by the unlimited-loop guard.
			// Only when both budgets are unlimited/disabled does the guard
			// apply. Once it fires, hand the transient failure to an enclosing
			// finite runtime loop rather than making it terminal.
			if policy.MaxAttempts <= 0 &&
				policy.MaxTransportAttempts <= 0 &&
				trackHeaderTimeoutStreak(&consecutiveHeaderTimeouts, err) {
				reportHTTPDebug(attemptCtx, HTTPDebugEvent{
					Source:   "provider_wrapper",
					Phase:    "response",
					Protocol: p.config.Type,
					Model:    adapterRequest.Model,
					Method:   http.MethodPost,
					URL:      url,
					Error:    "repeated response-header timeout; upstream appears hung, aborting retries",
				})
				// The guard intentionally cuts short an unlimited
				// provider-local retry burst. Hand the transient transport
				// failure to the enclosing runtime retry loop.
				return nil, markRetryExhaustedForNextLayer("streaming aggregate call failed after retries", attempt, lastErr)
			}
			// Count the failed transport call before prepareRetry sleeps. This
			// guarantees that the tighter transport ceiling, rather than the
			// outer context deadline, determines the terminal error.
			transportFailure := isTransportBudgetError(lastErr)
			if transportFailure {
				transportAttempts++
				if policy.MaxTransportAttempts > 0 && transportAttempts >= policy.MaxTransportAttempts {
					// Request-phase transport budget exhausted before any
					// response headers arrived. The transport budget still
					// binds inside this loop (fast-fail instead of burning
					// the business budget), but the transient failure is
					// handed to the enclosing runtime loop — same semantics
					// as the response-phase exhaustion below — so the outer
					// loop can retry after a backoff and surface
					// "Retrying attempt=..." progress instead of a hard stop.
					return nil, markRetryExhaustedForNextLayer("provider transport stream failed after retries", policy.MaxTransportAttempts, lastErr)
				}
			}
			retryResult, retryErr := prepareRetry(attemptCtx, policy, startedAt, attempt, lastErr, retryExecutionMeta{
				Source:   "provider_wrapper",
				Protocol: p.config.Type,
				Model:    adapterRequest.Model,
			})
			if retryErr != nil {
				return nil, retryErr
			}
			activeMaxAttempts = retryResult.MaxAttempts
			if retryResult.Retry {
				continue
			}
			break
		}

		// A response was received (whatever its status): the upstream is
		// alive, so any prior response-header timeout streak is void.
		consecutiveHeaderTimeouts = 0

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			responseBody, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			reportHTTPDebug(attemptCtx, HTTPDebugEvent{
				Source:              "provider_wrapper",
				Phase:               "response",
				Protocol:            p.config.Type,
				Model:               adapterRequest.Model,
				Method:              http.MethodPost,
				URL:                 url,
				ResponseStatusCode:  resp.StatusCode,
				ResponseBodyBytes:   len(responseBody),
				ResponseBodyPreview: truncateHTTPDebugBytes(responseBody, 4096),
				ResponseBodyRaw:     boundHTTPDebugRawBody(responseBody),
				Error:               fmt.Sprintf("HTTP %d", resp.StatusCode),
			})
			lastErr = newProviderHTTPError(resp.StatusCode, string(responseBody), resp.Header)
			if IsHistoryRejection(lastErr) {
				return nil, lastErr
			}
			// A replayed reasoning item whose encrypted_content the upstream
			// cannot verify fails the whole request deterministically. When the
			// recovery is configured, rebuild once without replayed reasoning
			// items instead of resending the same unverifiable ciphertext.
			if applyInvalidEncryptedContentRecovery(&clientStateStripped, policy.StripClientStateOnInvalidEncryptedContent, lastErr) {
				request.Metadata = withStrippedReasoningClientState(request.Metadata)
				rebuiltAdapterRequest, rebuiltBody, rebuiltBytes, rebuiltHeaders, rebuildErr := p.buildStreamingBody(ctx, request)
				if rebuildErr != nil {
					return nil, rebuildErr
				}
				adapterRequest = rebuiltAdapterRequest
				requestBody = rebuiltBody
				bodyBytes = rebuiltBytes
				headers = rebuiltHeaders
				reportHTTPDebug(attemptCtx, HTTPDebugEvent{
					Source:      "provider_wrapper",
					Phase:       "response",
					Protocol:    p.config.Type,
					Model:       adapterRequest.Model,
					Method:      http.MethodPost,
					URL:         url,
					Attempt:     attempt,
					MaxAttempts: activeMaxAttempts,
					Error:       "invalid_encrypted_content: stripped replayed reasoning client state for the next attempt",
				})
				if activeMaxAttempts < attempt+1 {
					activeMaxAttempts = attempt + 1
				}
				if policy.MaxAttempts > 0 && policy.MaxAttempts < activeMaxAttempts {
					policy.MaxAttempts = activeMaxAttempts
				}
				continue
			}
			if !maxTokensRecovered && applyMaxTokensLimitRecovery(&request.MaxTokens, lastErr) {
				rebuiltAdapterRequest, rebuiltBody, rebuiltBytes, rebuiltHeaders, rebuildErr := p.buildStreamingBody(ctx, request)
				if rebuildErr != nil {
					return nil, rebuildErr
				}
				adapterRequest = rebuiltAdapterRequest
				requestBody = rebuiltBody
				bodyBytes = rebuiltBytes
				headers = rebuiltHeaders
				maxTokensRecovered = true
				if activeMaxAttempts < attempt+1 {
					activeMaxAttempts = attempt + 1
				}
				if policy.MaxAttempts > 0 && policy.MaxAttempts < activeMaxAttempts {
					policy.MaxAttempts = activeMaxAttempts
				}
				continue
			}
			retryResult, retryErr := prepareRetry(attemptCtx, policy, startedAt, attempt, lastErr, retryExecutionMeta{
				Source:   "provider_wrapper",
				Protocol: p.config.Type,
				Model:    adapterRequest.Model,
			})
			if retryErr != nil {
				return nil, retryErr
			}
			activeMaxAttempts = retryResult.MaxAttempts
			if retryResult.Retry {
				continue
			}
			break
		}

		emissionState := &streamEmissionState{}
		callbacks := adapter.StreamCallbacks{
			OnText: func(content string) {
				if content == "" {
					return
				}
				emissionState.markText(content)
				reportStreamChunk(attemptCtx, StreamChunk{
					Type:    EventTypeText,
					Content: content,
					Metadata: map[string]interface{}{
						"provider": p.config.Type,
						"model":    adapterRequest.Model,
					},
				})
			},
			OnReasoning: func(reasoning string) {
				if reasoning == "" {
					return
				}
				emissionState.markReasoning(reasoning)
				reportStreamChunk(attemptCtx, StreamChunk{
					Type:    EventTypeReasoning,
					Content: reasoning,
					Metadata: map[string]interface{}{
						"provider": p.config.Type,
						"model":    adapterRequest.Model,
					},
				})
			},
			OnImage: func(metadata map[string]interface{}) {
				if len(metadata) == 0 {
					return
				}
				emissionState.markImage(metadata)
				chunkMetadata := map[string]interface{}{
					"provider": p.config.Type,
					"model":    adapterRequest.Model,
				}
				for key, value := range metadata {
					chunkMetadata[key] = value
				}
				reportStreamChunk(attemptCtx, StreamChunk{
					Type:     EventTypeImage,
					Metadata: chunkMetadata,
				})
			},
			OnToolCall: func() {
				// 纯 tool-call 轮次的首字信号（见 adapter.StreamCallbacks.OnToolCall）。
				emissionState.markText("tool")
				reportStreamChunk(attemptCtx, StreamChunk{
					Type: EventTypeToolCall,
					Metadata: map[string]interface{}{
						"provider": p.config.Type,
						"model":    adapterRequest.Model,
					},
				})
			},
		}

		var responseBuffer bytes.Buffer
		streamReader := p.normalizeStreamReadCloser(adapterRequest.Model, newTeeReadCloser(wrapStreamIdleTimeout(resp.Body, p.streamReadTimeout()), &responseBuffer))
		defer streamReader.Close()
		callbacks.CodexRecovery = CodexRecoveryFor(resp)
		assistantMsg, handleErr := p.adapter.HandleResponse(true, streamReader, callbacks)
		_ = streamReader.Close()
		resp.Body.Close()
		responseBody := append([]byte(nil), responseBuffer.Bytes()...)

		if handleErr == nil {
			assistantMsg = p.normalizeAssistantMessage(adapterRequest.Model, assistantMsg)
			handleErr = validateStreamingAggregateResponse(p.config.Type, responseBody, assistantMsg)
		}
		handleErr = finishCodexAttempt(resp, handleErr)
		if ReplayBlocked(handleErr) {
			return nil, handleErr
		}
		reportHTTPDebug(attemptCtx, HTTPDebugEvent{
			Source:              "provider_wrapper",
			Phase:               "response",
			Protocol:            p.config.Type,
			Model:               adapterRequest.Model,
			Method:              http.MethodPost,
			URL:                 url,
			ResponseStatusCode:  resp.StatusCode,
			ResponseBodyBytes:   len(responseBody),
			ResponseBodyPreview: truncateHTTPDebugBytes(responseBody, 4096),
			ResponseBodyRaw:     boundHTTPDebugRawBody(responseBody),
			Error:               errorString(handleErr),
		})

		if handleErr != nil {
			lastErr = fmt.Errorf("failed to handle stream response: %w", handleErr)
			// P0-3 item 4：退化重放（reasoning-only 烧满预算、参数非法、聚合校验
			// 失败）这一次尝试已经真实消耗了 token，但响应体带着 provider 上报的
			// usage。记入 ctx 账本，由 agent 层计入 run 用量与预算。
			RecordDiscardedAttemptUsage(attemptCtx, responseBody)
			if IsHistoryRejection(lastErr) {
				return nil, lastErr
			}
			// Partial-output replay policy: transient failures (SSE EOF,
			// connection reset, idle timeout, 5xx/429, stream interruption)
			// keep retrying even when partial text was already emitted — the
			// retry regenerates the full response and duplicated partial
			// output is accepted. The llm.retry event carries the
			// partial_output marker so downstream UI can annotate the replay.
			// Only non-retryable causes (quota, invalid request, content
			// filter, user cancellation) stay suppressed after emission.
			if emissionState.emittedAnything() {
				lastErr = withPartialOutputMarker(lastErr)
				if mustSuppressRetryAfterEmission(lastErr) {
					return nil, suppressRetry(lastErr)
				}
			}
			// Transport/stream-class failures (SSE stream EOF, connection
			// reset, idle timeout) count toward the tighter transport budget.
			// Once that budget is exhausted, hand the transient failure to
			// the enclosing runtime loop instead of burning the whole
			// business budget on a dead upstream: the inner loop fast-fails,
			// the outer loop guarantees the total retry count.
			if isTransportBudgetError(lastErr) || isRetryableTransportError(lastErr, strings.ToLower(lastErr.Error())) {
				transportAttempts++
				if policy.MaxTransportAttempts > 0 && transportAttempts >= policy.MaxTransportAttempts {
					return nil, markRetryExhaustedForNextLayer("streaming aggregate call failed after retries", attempt, lastErr)
				}
			}
			// A reasoning-only empty reply or a truncated tool call burned the
			// whole completion budget. The streaming body is prebuilt, so
			// widening the budget requires rebuilding it for the next attempt.
			if escalateOutputBudgetForDegenerateReply(&request.MaxTokens, outputBudgetEscalations, lastErr) {
				outputBudgetEscalations++
				rebuiltAdapterRequest, rebuiltBody, rebuiltBytes, rebuiltHeaders, rebuildErr := p.buildStreamingBody(ctx, request)
				if rebuildErr != nil {
					return nil, rebuildErr
				}
				adapterRequest = rebuiltAdapterRequest
				requestBody = rebuiltBody
				bodyBytes = rebuiltBytes
				headers = rebuiltHeaders
				reportHTTPDebug(attemptCtx, HTTPDebugEvent{
					Source:      "provider_wrapper",
					Phase:       "response",
					Protocol:    p.config.Type,
					Model:       adapterRequest.Model,
					Method:      http.MethodPost,
					URL:         url,
					Attempt:     attempt,
					MaxAttempts: activeMaxAttempts,
					Error: fmt.Sprintf("%s: widened max_tokens to %d for the next attempt",
						classifyRetryableLLMError(lastErr).Reason, request.MaxTokens),
				})
				if activeMaxAttempts < attempt+1 {
					activeMaxAttempts = attempt + 1
				}
				if policy.MaxAttempts > 0 && policy.MaxAttempts < activeMaxAttempts {
					policy.MaxAttempts = activeMaxAttempts
				}
			}
			// Same bound as the non-streaming wrapper loop: once the budget
			// widenings are spent, repeated degenerate replies get a terminal
			// exhaustion error instead of another identical replay.
			if trackMalformedSyntaxResample(&malformedSyntaxResamples, lastErr) {
				if emissionState.emittedAnything() {
					lastErr = withPartialOutputMarker(lastErr)
				}
				return nil, markRetryExhausted(
					"streaming aggregate call aborted after replaying a syntax-degenerate tool-arguments request", attempt, lastErr)
			}
			if trackDegenerateOutputReply(&degenerateReplies, lastErr) {
				if emissionState.emittedAnything() {
					lastErr = withPartialOutputMarker(lastErr)
				}
				return nil, markRetryExhausted(
					"streaming aggregate call aborted after repeated degenerate replies", attempt, lastErr)
			}
			// P0-3 item 3：与 agent 层共享同一份 per-run 退化恢复配额。
			if !consumeDegenerateRecoveryBudget(attemptCtx, lastErr) {
				if emissionState.emittedAnything() {
					lastErr = withPartialOutputMarker(lastErr)
				}
				return nil, markRetryExhausted(
					"streaming aggregate call aborted after the shared degenerate-recovery budget was exhausted", attempt, lastErr)
			}
			retryResult, retryErr := prepareRetry(attemptCtx, policy, startedAt, attempt, lastErr, retryExecutionMeta{
				Source:        "provider_wrapper",
				Protocol:      p.config.Type,
				Model:         adapterRequest.Model,
				PartialOutput: errHasPartialOutput(lastErr),
			})
			if retryErr != nil {
				return nil, retryErr
			}
			if isReasoningOnlyStopReply(lastErr) {
				// 与 callChat 的非流式门控一致：stop 型 reasoning-only 不在内层
				// 重采样（同 prompt 只会复现同一个退化样本），交回 agent loop 由
				// 反馈回注改写 prompt 后再请求。这里不走 handoff / 退化熔断，
				// 让原始错误分类完整到达上层；reasoning 不计入 emittedAnything，
				// 因此正常不会带上"部分输出"标记。
				if emissionState.emittedAnything() {
					lastErr = withPartialOutputMarker(lastErr)
				}
				return nil, lastErr
			}
			activeMaxAttempts = retryResult.MaxAttempts
			if retryResult.Retry {
				continue
			}
			break
		}

		if strings.EqualFold(strings.TrimSpace(p.config.Type), "codex") {
			if outputDir := strings.TrimSpace(stringValue(req.Metadata[MetadataKeyGeneratedImageOutputDir])); outputDir != "" {
				if _, imageErr := ProcessCodexAssistantImageGenerationWithOptions(assistantMsg, outputDir, CodexImageGenerationOptionsFromMetadata(req.Metadata)); imageErr != nil {
					metadata := decodeMapAny(assistantMsg["metadata"])
					if metadata == nil {
						metadata = map[string]interface{}{}
					}
					metadata["generated_images_error"] = imageErr.Error()
					assistantMsg["metadata"] = metadata
				}
			}
		}

		content, _ := assistantMsg["content"].(string)
		usage, usageSource := p.requestUsage(request, responseBody, assistantMsg, content)

		response := &ChatResponse{
			ID:      fmt.Sprintf("chat_%d", time.Now().Unix()),
			Object:  "chat.completion",
			Created: time.Now().Unix(),
			Model:   request.Model,
			Choices: []Choice{
				{
					Index: 0,
					Message: Message{
						Role: "assistant",
					},
					FinishReason: assistantMessageFinishReason(assistantMsg),
				},
			},
			Usage: chatUsageFromTokenUsage(usage),
		}
		response.Choices[0].Message.Content = content
		if usageSource != "" {
			response.Metadata = map[string]interface{}{
				"usage_source": usageSource,
			}
		}
		if metadata := decodeMapAny(assistantMsg["metadata"]); len(metadata) > 0 {
			response.Choices[0].Message.Metadata = cloneMapStringAny(metadata)
		}
		if toolCalls, ok := assistantMsg["tool_calls"]; ok {
			switch tcSlice := toolCalls.(type) {
			case []interface{}:
				if len(tcSlice) > 0 {
					response.Choices[0].Message.ToolCalls = p.convertToolCalls(tcSlice)
					if response.Choices[0].FinishReason == "stop" {
						response.Choices[0].FinishReason = "tool_calls"
					}
				}
			case []map[string]interface{}:
				if len(tcSlice) > 0 {
					normalized := make([]interface{}, 0, len(tcSlice))
					for _, tc := range tcSlice {
						normalized = append(normalized, tc)
					}
					response.Choices[0].Message.ToolCalls = p.convertToolCalls(normalized)
					if response.Choices[0].FinishReason == "stop" {
						response.Choices[0].FinishReason = "tool_calls"
					}
				}
			}
		}
		if reasoningBlock := extractReasoningFromAssistantMessage(assistantMsg); reasoningBlock != nil {
			response.Choices[0].Message.Reasoning = reasoningBlock.DisplayText()
			if response.Metadata == nil {
				response.Metadata = make(map[string]interface{})
			}
			response.Metadata[assistantReasoningDetailsKey] = reasoningBlock.ToMap()
		} else if reasoning, ok := assistantMsg["reasoning_content"].(string); ok {
			if response.Metadata == nil {
				response.Metadata = make(map[string]interface{})
			}
			response.Metadata["reasoning_content"] = reasoning
			if reasoning != "" {
				response.Choices[0].Message.Reasoning = reasoning
			}
		}
		return p.toLLMResponse(response), nil
	}

	if isHandoffEligibleError(lastErr) {
		return nil, markRetryExhaustedForNextLayer("streaming aggregate call failed after retries", policy.MaxAttempts, lastErr)
	}
	return nil, markRetryExhausted("streaming aggregate call failed after retries", policy.MaxAttempts, lastErr)
}

// Stream ???? Runtime ????????
func (p *ProviderWrapper) Stream(ctx context.Context, req *LLMRequest) (<-chan StreamChunk, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	ctx = withHTTPDebugRequestMetadata(ctx, req.Metadata)

	ch := make(chan StreamChunk, 32)
	go func() {
		defer close(ch)

		sawDone := false
		err := p.ChatStream(ctx, p.toChatRequest(req), func(chunk ChatChunk) {
			for _, choice := range chunk.Choices {
				if choice.Delta.Content != "" {
					sendStreamChunk(ctx, ch, StreamChunk{Type: EventTypeText, Content: choice.Delta.Content})
				}
				if choice.Delta.Reasoning != "" {
					sendStreamChunk(ctx, ch, StreamChunk{Type: EventTypeReasoning, Content: choice.Delta.Reasoning})
				}
				if choice.FinishReason != "" {
					sawDone = true
					sendStreamChunk(ctx, ch, StreamChunk{Type: EventTypeDone, Done: true, Metadata: map[string]interface{}{"finish_reason": choice.FinishReason}})
				}
			}
		})
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case ch <- StreamChunk{Type: EventTypeError, Error: err.Error(), Cause: err, Done: true}:
			}
			return
		}
		if !sawDone {
			select {
			case <-ctx.Done():
				return
			case ch <- StreamChunk{Type: EventTypeDone, Done: true}:
			}
		}
	}()

	return ch, nil
}

// CountTokens ???? Token ?
func (p *ProviderWrapper) CountTokens(text string) int {
	if p.tokenizer == nil {
		p.tokenizer = NewTokenizer(providerTokenizerStrategy(p.config.Type))
	}
	return p.tokenizer.Count(text)
}

// GetCapabilities ??????
func (p *ProviderWrapper) GetCapabilities() *ModelCapabilities {
	caps := &ModelCapabilities{
		MaxContextTokens:  DefaultContextWindowTokens,
		MaxOutputTokens:   4096,
		SupportsTools:     true,
		SupportsStreaming: true,
		SupportsJSONMode:  true,
	}

	switch p.config.Type {
	case "anthropic":
		caps.MaxOutputTokens = 8192
	case "gemini":
		caps.SupportsVision = true
		caps.MaxOutputTokens = 8192
	case "codex", "openai", "":
		caps.SupportsVision = true
	}

	return caps
}

// CheckHealth probes the configured endpoint instead of only validating the
// in-process adapter. Without a network probe a local provider can be reported
// healthy while its base URL (for example http://127.0.0.1:7863) is not
// listening at all, which makes the UI and automation diagnostics misleading.
//
// The probe intentionally uses HEAD and treats any non-5xx response as
// reachable: 401/403/404 still prove that the endpoint is serving HTTP, while
// 502/503/504 usually indicate an upstream or local gateway failure. Providers
// without an explicit base URL keep the legacy configuration-level check
// because their adapter may use a non-HTTP transport or an internal default.
func (p *ProviderWrapper) CheckHealth(ctx context.Context) error {
	if p == nil || p.config == nil {
		return fmt.Errorf("provider config is required")
	}
	if p.adapter == nil {
		return fmt.Errorf("provider adapter is required")
	}
	baseURL := strings.TrimSpace(p.config.BaseURL)
	if baseURL == "" {
		return nil
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("invalid provider base URL %q", baseURL)
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
	default:
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodHead, baseURL, nil)
	if err != nil {
		return fmt.Errorf("build provider health request: %w", err)
	}
	req.Header.Set("User-Agent", "aicli-provider-health/1")
	resp, err := p.providerHTTPClient(false).Do(req)
	if err != nil {
		return fmt.Errorf("provider endpoint %s unreachable: %w", parsed.Host, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	if resp.StatusCode >= http.StatusInternalServerError {
		return fmt.Errorf("provider endpoint %s returned HTTP %d", parsed.Host, resp.StatusCode)
	}
	return nil
}

func (p *ProviderWrapper) requestUsage(req ChatRequest, body []byte, msg map[string]any, content string) (*types.TokenUsage, string) {
	if req.runtimeRequest != nil {
		return resolveUnifiedTokenUsage(p.config.Type, body, msg, req.runtimeRequest.Messages, content, p.tokenizer)
	}
	return resolveUnifiedChatTokenUsage(p.config.Type, body, msg, req.Messages, content, p.tokenizer)
}

func (p *ProviderWrapper) toChatRequest(req *LLMRequest) ChatRequest {
	reasoningConfig := resolveRequestReasoningConfig(req.ReasoningEffort, req.Thinking, req.Metadata)
	resolvedModel := p.resolveModel(req.Model)
	capability, _ := ResolveModelCapabilitySpec(resolvedModel, p.modelCapabilities())
	reasoningModel := ReasoningModelEnabled(capability, req.ReasoningModel)
	requestReasoningEffort := reasoningConfig.ReasoningEffort

	return ChatRequest{
		runtimeRequest:         req,
		Session:                req.Session,
		Model:                  req.Model,
		MaxTokens:              req.MaxTokens,
		Temperature:            req.Temperature,
		ReasoningEffort:        requestReasoningEffort,
		ReasoningEffortBudgets: capability.ReasoningEffortBudgets,
		ReasoningModel:         reasoningModel,
		Thinking:               reasoningConfig.Thinking,
		Stream:                 req.Stream,
		Metadata:               req.Metadata,
	}
}

func (p *ProviderWrapper) toLLMResponse(resp *ChatResponse) *LLMResponse {
	if resp == nil {
		return nil
	}

	metadata := cloneMapStringAny(resp.Metadata)
	if len(metadata) == 0 {
		metadata = nil
	}
	result := &LLMResponse{
		Model:    resp.Model,
		Metadata: metadata,
		Usage: &types.TokenUsage{
			PromptTokens:          resp.Usage.PromptTokens,
			CompletionTokens:      resp.Usage.CompletionTokens,
			TotalTokens:           resp.Usage.TotalTokens,
			CachedTokens:          resp.Usage.CachedTokens,
			CacheReadTokens:       resp.Usage.CacheReadTokens,
			CacheCreationTokens:   resp.Usage.CacheCreationTokens,
			CacheReadReported:     resp.Usage.CacheReadReported,
			CacheCreationReported: resp.Usage.CacheCreationReported,
			ReasoningTokens:       resp.Usage.ReasoningTokens,
		},
	}
	if len(resp.Choices) == 0 {
		return result
	}

	choice := resp.Choices[0]
	if len(choice.Message.Metadata) > 0 {
		if result.Metadata == nil {
			result.Metadata = make(map[string]interface{}, len(choice.Message.Metadata))
		}
		for key, value := range choice.Message.Metadata {
			result.Metadata[key] = value
		}
	}
	result.Content = choice.Message.Content
	result.Reasoning = choice.Message.Reasoning
	result.FinishReason = strings.TrimSpace(choice.FinishReason)
	if result.FinishReason == "" {
		result.FinishReason = strings.TrimSpace(resp.FinishReason)
	}
	if result.FinishReason != "" {
		if result.Metadata == nil {
			result.Metadata = map[string]interface{}{}
		}
		if _, exists := result.Metadata["finish_reason"]; !exists {
			result.Metadata["finish_reason"] = result.FinishReason
		}
	}
	if reasoningBlock := types.ReasoningBlockFromMap(result.Metadata[assistantReasoningDetailsKey]); reasoningBlock != nil {
		result.ReasoningBlock = reasoningBlock
		if result.Reasoning == "" {
			result.Reasoning = reasoningBlock.DisplayText()
		}
	}
	if result.Model == "" {
		result.Model = p.Name()
	}
	if len(choice.Message.ToolCalls) > 0 {
		result.ToolCalls = make([]types.ToolCall, 0, len(choice.Message.ToolCalls))
		for _, call := range choice.Message.ToolCalls {
			callType := strings.ToLower(strings.TrimSpace(call.Type))
			var args map[string]interface{}
			rawInput := ""
			if callType == "custom_tool_call" {
				rawInput = call.Function.Arguments
				args = toolargs.DecodeFreeform(rawInput)
			} else {
				args = parseToolArguments(call.Function.Arguments)
			}
			result.ToolCalls = append(result.ToolCalls, types.ToolCall{
				ID:       call.ID,
				Type:     callType,
				Name:     call.Function.Name,
				Args:     args,
				RawInput: rawInput,
			})
		}
	}

	return result
}

func providerTokenizerStrategy(providerType string) string {
	switch providerType {
	case "openai", "codex", "gemini":
		return "openai"
	case "anthropic":
		return "anthropic"
	default:
		return "simple"
	}
}

func mapFromMetadata(metadata types.Metadata) map[string]interface{} {
	if len(metadata) == 0 {
		return nil
	}
	result := make(map[string]interface{}, len(metadata))
	for key, value := range metadata {
		result[key] = value
	}
	return result
}

func cloneMapStringAny(input map[string]interface{}) map[string]interface{} {
	if len(input) == 0 {
		return make(map[string]interface{})
	}
	output := make(map[string]interface{}, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}

// convertRequest 转换请求格式
func (p *ProviderWrapper) buildChatBody(req adapter.RequestConfig) map[string]any {
	return prepareChatRequestBody(p.providerCompatContext(req.Model), req, p.adapter.BuildRequest(req))
}

func (p *ProviderWrapper) convertRequest(request ChatRequest) adapter.RequestConfig {
	metadata := cloneMapStringAny(request.Metadata)
	if strings.TrimSpace(request.ToolChoice) != "" {
		if _, exists := metadata["tool_choice"]; !exists {
			metadata["tool_choice"] = strings.TrimSpace(request.ToolChoice)
		}
	}
	resolvedModel := p.resolveModel(request.Model)

	requestedModel := request.Model
	if requestedModel == "" {
		requestedModel = p.config.DefaultModel
	}
	scope := p.nativeReplayScope(resolvedModel)
	var messages []map[string]any
	var history []types.Message
	var tools []types.ToolDefinition
	if req := request.runtimeRequest; req != nil {
		history, tools = req.Messages, req.Tools
	} else {
		tools = chatToolsToToolDefinitions(request.Tools)
		hint := resolvedModel
		if strings.EqualFold(p.config.Type, "gemini") {
			hint = p.config.Name
		}
		for _, msg := range request.Messages {
			messages = append(messages, providerMessageToAdapterMessage(msg, p.config.Type, hint, resolvedModel, scope))
		}
	}

	return buildProviderAdapterRequest(providerAdapterRequestInput{
		Session:                 request.Session,
		Codex:                   p.config.Codex,
		Templates:               p.config.identityTemplates(),
		HeaderContext:           p.config.HeaderContext,
		ProviderName:            p.config.Name,
		ReplayScope:             scope,
		Protocol:                p.config.Type,
		BaseURL:                 p.config.BaseURL,
		APIPath:                 p.config.APIPath,
		CompatibilityProfile:    p.config.CompatibilityProfile,
		RequestedModel:          requestedModel,
		Model:                   resolvedModel,
		SupportsMaxOutputTokens: p.config.SupportsMaxOutputTokens,
		ModelCapabilities:       p.modelCapabilities(),
		Messages:                messages,
		History:                 history,
		Tools:                   tools,
		Metadata:                metadata,
		ReasoningEffort:         request.ReasoningEffort,
		ReasoningEffortBudgets:  request.ReasoningEffortBudgets,
		ReasoningModel:          request.ReasoningModel,
		Thinking:                request.Thinking,
		Stream:                  request.Stream,
		MaxTokens:               request.MaxTokens,
		Temperature:             request.Temperature,
		Timeout:                 p.config.Timeout,
	})
}

// convertTools 转换工具定义（从 OpenAI 嵌套格式转换为协议特定格式）
func (p *ProviderWrapper) convertTools(tools []Tool, protocol string, model string, includeMeta bool) interface{} {
	return BuildToolDefinitionsForRequest(
		chatToolsToToolDefinitions(tools),
		protocol,
		model,
		p.config.ModelCapabilities,
		includeMeta,
	)
}

// HandleResponse 处理 HTTP 响应
func (p *ProviderWrapper) HandleResponse(isStream bool, respBody io.Reader, callbacks adapter.StreamCallbacks) (map[string]interface{}, error) {
	model := ""
	if p != nil && p.config != nil {
		model = p.config.DefaultModel
	}
	if isStream {
		streamReader := p.normalizeStreamReadCloser(model, respBody)
		if streamReader != nil {
			defer streamReader.Close()
			respBody = streamReader
		}
	}
	assistantMsg, err := p.adapter.HandleResponse(isStream, respBody, callbacks)
	if err != nil {
		return assistantMsg, err
	}
	return p.normalizeAssistantMessage(model, assistantMsg), nil
}

// buildURL 构建完整请求 URL
func (p *ProviderWrapper) buildURL(apiPath, model string) string {
	baseURL := p.config.BaseURL
	if baseURL == "" {
		baseURL = "https://api.openai.com"
	}
	if configured := strings.TrimSpace(p.config.APIPath); configured != "" {
		apiPath = configured
	}
	if strings.TrimSpace(model) != "" {
		apiPath = strings.ReplaceAll(apiPath, "{model}", model)
	}
	apiPath = normalizeGeminiGenerateAPIPath(p.config.Type, apiPath, model)
	if strings.TrimSpace(apiPath) == "" {
		return strings.TrimRight(baseURL, "/") + "/"
	}
	return agentconfig.JoinBaseURLAndPath(baseURL, apiPath)
}

// GenerationRequestURL binds Gemini's transport to the request, not the
// frozen route. Its JSON body has no stream flag. Leave custom paths alone.
func GenerationRequestURL(protocol, endpoint, model string, stream bool) string {
	if !strings.EqualFold(protocol, "gemini") || model == "" {
		return endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return endpoint
	}
	path := strings.TrimSuffix(u.Path, "/")
	switch {
	case path == "", path == "/v1beta/models":
		path = "/v1beta/models/" + model
	case strings.HasSuffix(path, ":streamGenerateContent"):
		path = strings.TrimSuffix(path, ":streamGenerateContent")
	case strings.HasSuffix(path, ":generateContent"):
		path = strings.TrimSuffix(path, ":generateContent")
	default:
		return endpoint
	}
	q := u.Query()
	if stream {
		u.Path = path + ":streamGenerateContent"
		q.Set("alt", "sse")
	} else {
		u.Path = path + ":generateContent"
		if q.Get("alt") == "sse" {
			q.Del("alt")
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// normalizeGeminiGenerateAPIPath repairs the legacy gemini.generate template
// default that stored the model-list endpoint (/v1beta/models) in api_path
// instead of the streamGenerateContent endpoint. Existing provider configs
// remain usable without a manual migration.
func normalizeGeminiGenerateAPIPath(protocol, apiPath, model string) string {
	if !strings.EqualFold(strings.TrimSpace(protocol), "gemini") {
		return apiPath
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return apiPath
	}
	if strings.Trim(strings.TrimSpace(apiPath), "/") == "v1beta/models" {
		return "/v1beta/models/" + model + ":streamGenerateContent?alt=sse"
	}
	return apiPath
}

// convertToolCalls 转换 tool_calls 格式
func (p *ProviderWrapper) convertToolCalls(tcSlice []interface{}) []ToolCall {
	result := make([]ToolCall, 0, len(tcSlice))
	for _, tc := range tcSlice {
		if tcMap, ok := tc.(map[string]interface{}); ok {
			toolCall := ToolCall{
				ID:   "",
				Type: "function",
			}
			if id, ok := tcMap["id"].(string); ok {
				toolCall.ID = id
			}
			if toolCall.ID == "" {
				if id, ok := tcMap["call_id"].(string); ok {
					toolCall.ID = id
				}
			}
			if callType, ok := tcMap["type"].(string); ok && strings.TrimSpace(callType) != "" {
				toolCall.Type = strings.ToLower(strings.TrimSpace(callType))
			}
			if name, ok := tcMap["name"].(string); ok {
				toolCall.Function.Name = name
			}
			if args, ok := tcMap["arguments"].(string); ok {
				toolCall.Function.Arguments = args
			}
			if toolCall.Type == "custom_tool_call" {
				if input, ok := tcMap["input"].(string); ok && (input != "" || toolCall.Function.Arguments == "") {
					toolCall.Function.Arguments = input
				}
			}
			if fn, ok := tcMap["function"].(map[string]interface{}); ok {
				if name, ok := fn["name"].(string); ok {
					toolCall.Function.Name = name
				}
				if args, ok := fn["arguments"].(string); ok && toolCall.Function.Arguments == "" {
					toolCall.Function.Arguments = args
				}
			}
			result = append(result, toolCall)
		}
	}
	return result
}

func assistantMessageFinishReason(assistantMsg map[string]interface{}) string {
	if finishReason, ok := assistantMsg["finish_reason"].(string); ok {
		if finishReason = strings.TrimSpace(finishReason); finishReason != "" {
			return finishReason
		}
	}
	return "stop"
}
