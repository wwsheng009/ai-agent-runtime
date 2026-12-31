package adapter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"net/url"
	"sort"
	"strconv"
	"strings"

	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// CodexAdapter Codex (OpenAI Responses API) 协议适配器
// Codex 使用 Responses API 格式，事件驱动的 SSE 流式响应
// 关键区别：使用 input/output 替代 messages，事件类型为 response.xxx
type CodexAdapter struct{}

const codexResponseOutputItemsKey = "response_output_items"
const (
	codexPromptCacheKeyMetadataKey = "prompt_cache_key"
	codexSessionIDMetadataKey      = "session_id"
	codexConversationIDMetadataKey = "conversation_id"
	codexServiceTierMetadataKey    = "service_tier"
	// codexServiceTierPriority is the request body value for Fast mode.
	codexServiceTierPriority                = "priority"
	codexServiceTierDefault                 = "default"
	codexServiceTierFast                    = "fast"
	codexImageGenerationToolType            = "image_generation"
	codexImageGenerationCallType            = "image_generation_call"
	codexSupportsMaxOutputTokensMetadataKey = "supports_max_output_tokens"
	// codexResponseMetadataKey separates caller-explicit Responses metadata
	// from RequestConfig.Metadata, which also carries aicli-internal routing,
	// tracing, and adapter controls. Only values nested under this key may be
	// emitted as the upstream top-level metadata parameter.
	codexResponseMetadataKey = "response_metadata"
	// codexSupportsSamplingMetadataKey 控制是否发送 temperature/top_p。
	// Codex CLI 协议本身没有采样参数,而官方 Responses API 支持;默认不发送,
	// 仅当上游确认支持(metadata supports_sampling=true)时才透传,避免破坏
	// 严格校验请求体的 Codex 兼容上游。
	codexSupportsSamplingMetadataKey = "supports_sampling"
	// codexStripReasoningClientStateMetadataKey mirrors
	// llm.MetadataKeyStripReasoningClientState: drop replayed reasoning items
	// for this request only.
	codexStripReasoningClientStateMetadataKey = "strip_reasoning_client_state"
	codexToolSchemaCompactBytes               = 5000
	codexToolSchemaCompactDepth               = 3
)

// Name 返回适配器名称
func (a *CodexAdapter) Name() string {
	return "codex"
}

// CodexStreamState Codex 流式状态管理
// 事件驱动，需要跟踪 output_item 和 reasoning_summary
type CodexStreamState struct {
	ResponseID   string
	Model        string
	Content      strings.Builder
	Reasoning    strings.Builder
	Refusal      strings.Builder
	ToolCalls    map[int]*CodexToolCall // index -> tool call
	ToolItemKeys map[string]int
	OutputItems  map[int]map[string]interface{}
	FinishReason string
	Usage        map[string]int64
	// UsageDetails 保留官方 Responses usage 的明细(input_tokens_details /
	// output_tokens_details),流式合并时不被丢弃。
	UsageDetails map[string]interface{}
	ErrorCode    string
	ErrorMessage string
	ErrorStatus  int
	Annotations  []map[string]interface{}
	// AnnotationDeltas 累积官方 response.output_text.annotation.delta 事件
	// 的 delta(annotation_index -> 片段)。url_citation 等 annotation 的 url
	// 字段可能通过 delta 事件流式到达,added 事件中为空串。
	AnnotationDeltas map[int]string
	// SafetyItems 累积官方 response.item_safety.* 事件的内容安全过滤信息
	// (code/reason),供调用方诊断被过滤的输出。
	SafetyItems   []map[string]interface{}
	UnknownEvents map[string]int
	ImagePhases   map[string]map[string]struct{}

	// BuiltinToolEvents records official Responses built-in tool events/items
	// (web_search_call, file_search_call, code_interpreter_call, computer_call,
	// mcp_call, audio, ...) that this adapter does not execute. They are surfaced
	// in the result and turned into an explicit error instead of being silently
	// dropped into UnknownEvents.
	BuiltinToolEvents map[string]int

	// 追踪当前 output item
	CurrentItemIndex   int
	CurrentItemType    string // "message", "function_call", "reasoning"
	CurrentItemStarted bool
	NextSyntheticIndex int

	// 追踪 reasoning summary
	SummaryIndex        int
	SummaryStarted      bool
	SummaryParts        map[int]*codexReasoningSummaryPartState
	SummaryEmittedParts int
	// SummaryItemID 标识当前 summary 流所属的 reasoning item
	// (response.reasoning_summary_*. 事件的 item_id)。上游在**每个** item 内
	// 都从 summary_index=0 重新编号，所以 part 状态必须以 item 为隔离边界，
	// 否则下一个 item 的 part 会复用上一个 item 的状态（EmittedEnd 非零导致
	// 跨 item 丢失分隔符，Content 被前后 item 的片段拼接污染）。
	SummaryItemID string
}

// codexReasoningSummaryPartState keeps delta/done reconciliation local to one
// protocol-level summary part. A summary_index boundary is semantic; arbitrary
// SSE delta boundaries are not.
type codexReasoningSummaryPartState struct {
	Content    strings.Builder
	EmittedEnd int
}

// CodexToolCall 工具调用状态
type CodexToolCall struct {
	CallID    string
	Name      string
	Kind      string
	Arguments strings.Builder
}

// NewCodexStreamState 创建新的 Codex 流式状态
func NewCodexStreamState() *CodexStreamState {
	return &CodexStreamState{
		ToolCalls:          make(map[int]*CodexToolCall),
		ToolItemKeys:       make(map[string]int),
		OutputItems:        make(map[int]map[string]interface{}),
		Usage:              make(map[string]int64),
		UsageDetails:       make(map[string]interface{}),
		AnnotationDeltas:   make(map[int]string),
		UnknownEvents:      make(map[string]int),
		BuiltinToolEvents:  make(map[string]int),
		ImagePhases:        make(map[string]map[string]struct{}),
		SummaryParts:       make(map[int]*codexReasoningSummaryPartState),
		CurrentItemIndex:   -1,
		NextSyntheticIndex: 1000000,
	}
}

func (a *CodexAdapter) requestInput(config RequestConfig) (string, []map[string]any) {
	stripReasoningItems, _ := requestMetadataBool(config.Metadata, codexStripReasoningClientStateMetadataKey)
	if config.UseResponsesLite || config.CodexCLIProfile {
		options := codexInputOptions{StripReasoningItems: stripReasoningItems}
		if config.CodexCLIProfile {
			options.IDs = newCodexInputIDs(a.resolvePromptCacheKey(config), config.Identity.thread)
			options.Summary = config.codexCLISummary()
		}
		return "", a.convertMessagesToCodexInputWithOptions(config.Messages, options)
	}
	return a.buildCodexInstructionsAndInput(config.Messages, stripReasoningItems)
}

func stripCodexInternalFields(item map[string]any) map[string]any {
	const internal = "internal_chat_message_metadata_passthrough"
	_, hasMetadata := item[internal]
	_, hasArgs := item["encrypted_function_args"]
	_, hasContent := item["encrypted_content"]
	switch item["type"] {
	case "reasoning", "compaction", "compaction_summary", "context_compaction":
		hasContent = false
	}
	if !hasMetadata && !hasArgs && !hasContent {
		return item
	}
	clean := maps.Clone(item)
	delete(clean, internal)
	delete(clean, "encrypted_function_args")
	if hasContent {
		delete(clean, "encrypted_content")
	}
	return clean
}

// BuildRequest converts chat messages to a Responses request.
func (a *CodexAdapter) BuildRequest(config RequestConfig) map[string]interface{} {
	instructions, input := a.requestInput(config)
	if config.StripCodexInternal {
		for index, item := range input {
			input[index] = stripCodexInternalFields(item)
		}
	}
	promptCacheKey := a.resolvePromptCacheKey(config)

	request := map[string]interface{}{
		"model":  config.Model,
		"input":  input, // Codex 使用 input 数组格式
		"stream": config.Stream,
		// This adapter replays full conversation state via input/prompt_cache_key,
		// so requests should stay stateless across Codex-compatible upstreams.
		"store": false,
	}
	// store / previous_response_id:默认 stateless(store=false)。仅当调用方在
	// metadata 中显式覆盖 store,或提供 previous_response_id 续接服务端记忆时
	// 才发送,兼顾官方 Responses 多轮语义与 Codex 兼容上游的严格校验。
	if store, ok := requestMetadataBool(config.Metadata, "store"); ok {
		request["store"] = store
	}
	if previousResponseID := strings.TrimSpace(stringFromMetadata(config.Metadata, "previous_response_id")); previousResponseID != "" {
		request["previous_response_id"] = previousResponseID
	}
	if instructions != "" {
		request["instructions"] = instructions
	}
	if promptCacheKey != "" {
		request["prompt_cache_key"] = promptCacheKey
	}
	if serviceTier := resolveCodexServiceTier(config.Metadata); serviceTier != "" {
		request["service_tier"] = serviceTier
	}

	// 设置 max_output_tokens（仅对支持该字段的 Codex 兼容上游发送）。
	// metadata 中的显式值优先,支持官方 Responses 的字符串取值(如 "inf")。
	if metadataAllowsCodexMaxOutputTokens(config.Metadata) {
		if explicit, ok := codexExplicitMaxOutputTokens(config.Metadata); ok {
			request["max_output_tokens"] = explicit
		} else if config.MaxTokens > 0 {
			request["max_output_tokens"] = config.MaxTokens
		} else if !config.UseResponsesLite && !config.CodexCLIProfile {
			request["max_output_tokens"] = 4096
		}
	}

	applyCodexResponseTextFormat(request, config)
	if config.UseResponsesLite {
		applyCodexLiteControls(request, config)
	} else if config.CodexCLIProfile {
		applyCodexCLIControls(request, config)
	} else if effort := NormalizeCodexReasoningEffort(config.ReasoningEffort); effort != "" {
		request["reasoning"] = map[string]interface{}{
			"effort":  effort,
			"summary": "auto",
		}
		request["include"] = []string{"reasoning.encrypted_content"}
	}

	// Only project the frozen tool surface; never inject additional callables.
	var tools []map[string]any
	if config.codexCLISummary() {
		request["tools"] = []map[string]any{}
		request["tool_choice"] = "auto"
		request["parallel_tool_calls"] = false
	} else {
		tools = mergeCodexTools(config.Functions)
	}
	if len(tools) > 0 {
		if config.UseResponsesLite {
			declaration := map[string]any{
				"type": "additional_tools", "role": "developer", "tools": codexLiteTools(tools),
			}
			if config.CodexCLIProfile {
				newCodexInputIDs(promptCacheKey, config.Identity.thread).assign(declaration)
			}
			request["input"] = append([]map[string]any{declaration}, input...)
		} else {
			request["tools"] = tools
		}
	}
	if len(tools) > 0 || config.UseResponsesLite {
		request["tool_choice"] = "auto"
		if config.ToolChoice != nil {
			request["tool_choice"] = normalizeCodexToolChoice(config.ToolChoice)
		}
		if config.UseResponsesLite || codexToolsContainType(tools, codexImageGenerationToolType) {
			request["parallel_tool_calls"] = false
		} else if parallel, ok := requestMetadataBool(config.Metadata, "parallel_tool_calls"); ok {
			request["parallel_tool_calls"] = parallel
		} else if config.CodexCLIProfile {
			extra, _ := openAICompatibleMetadataObject(config.Metadata, "extra_body")
			if _, specified := extra["parallel_tool_calls"]; !specified {
				request["parallel_tool_calls"] = request["tool_choice"] != "none"
			}
		}
	}
	applyCodexSamplingParams(request, config)
	applyCodexStreamOptions(request, config)
	applyCodexStop(request, config)
	applyCodexUser(request, config)
	applyCodexTruncation(request, config)
	applyCodexExtraBody(request, config)
	if config.Identity.compacted {
		request["store"] = false
		delete(request, "previous_response_id")
	}
	if !config.Identity.full {
		applyCodexResponseMetadata(request, config)
	}

	return request
}

// applyCodexResponseTextFormat 将 OpenAI Chat 风格 / Responses 风格的
// response_format 转换为 Responses API 的 text.format(结构化输出)。
func applyCodexResponseTextFormat(request map[string]interface{}, config RequestConfig) {
	raw, ok := openAICompatibleMetadataValue(config.Metadata, "response_format")
	if !ok {
		return
	}
	responseFormat, ok := raw.(map[string]interface{})
	if !ok || len(responseFormat) == 0 {
		return
	}

	switch strings.ToLower(strings.TrimSpace(asCodexString(responseFormat["type"]))) {
	case "", "text":
		// 默认文本输出,无需显式声明 text.format。
		return
	case "json_object":
		// Responses API 没有 json_object 模式,发送该字段会导致上游报错;
		// 保持默认文本输出。需要强制 JSON 时请使用 json_schema。
		return
	case "json_schema":
		format := buildCodexJSONSchemaFormat(responseFormat)
		if format == nil {
			return
		}
		request["text"] = map[string]interface{}{"format": format}
	}
}

// buildCodexJSONSchemaFormat 同时接受两种 json_schema 形态:
//   - Chat Completions 风格:{"type":"json_schema","json_schema":{"name":...,"schema":...}}
//   - Responses 风格:{"type":"json_schema","name":...,"schema":...,"strict":...}
func buildCodexJSONSchemaFormat(responseFormat map[string]interface{}) map[string]interface{} {
	schemaSource := responseFormat
	if nested, ok := responseFormat["json_schema"].(map[string]interface{}); ok && len(nested) > 0 {
		schemaSource = nested
	}

	schema, ok := schemaSource["schema"]
	if !ok || schema == nil {
		return nil
	}
	switch typed := schema.(type) {
	case map[string]interface{}:
		if len(typed) == 0 {
			return nil
		}
	case []interface{}:
		if len(typed) == 0 {
			return nil
		}
	default:
		return nil
	}

	format := map[string]interface{}{
		"type":   "json_schema",
		"name":   "response_schema",
		"schema": schema,
	}
	if name := strings.TrimSpace(asCodexString(schemaSource["name"])); name != "" {
		format["name"] = name
	}
	if strict, ok := schemaSource["strict"].(bool); ok {
		format["strict"] = strict
	}
	if description := strings.TrimSpace(asCodexString(schemaSource["description"])); description != "" {
		format["description"] = description
	}
	return format
}

// applyCodexSamplingParams 在 upstream 明确支持时透传 temperature/top_p。
func applyCodexSamplingParams(request map[string]interface{}, config RequestConfig) {
	if !metadataAllowsCodexSampling(config.Metadata) {
		return
	}
	if temperature, ok := openAICompatibleMetadataNumber(config.Metadata, "temperature"); ok {
		request["temperature"] = temperature
	} else if config.Temperature > 0 {
		request["temperature"] = config.Temperature
	}
	if topP, ok := openAICompatibleMetadataNumber(config.Metadata, "top_p"); ok {
		request["top_p"] = topP
	}
}

func metadataAllowsCodexSampling(metadata map[string]interface{}) bool {
	if len(metadata) == 0 {
		return false
	}
	value, ok := metadata[codexSupportsSamplingMetadataKey]
	if !ok || value == nil {
		return false
	}
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "true", "1", "yes", "on":
			return true
		case "false", "0", "no", "off":
			return false
		}
	}
	return false
}

// applyCodexStreamOptions 透传官方 Responses 的 stream_options(如
// {"include_usage": true})。仅流式请求时发送,非流式发送会被上游忽略或报错。
func applyCodexStreamOptions(request map[string]interface{}, config RequestConfig) {
	if !config.Stream {
		return
	}
	streamOptions, ok := openAICompatibleMetadataObject(config.Metadata, "stream_options")
	if !ok {
		return
	}
	request["stream_options"] = streamOptions
}

// applyCodexStop 透传官方 Responses 的 stop 参数(单个字符串或字符串数组)。
func applyCodexStop(request map[string]interface{}, config RequestConfig) {
	stop, ok := openAICompatibleMetadataStopValue(config.Metadata["stop"])
	if !ok {
		return
	}
	request["stop"] = stop
}

// applyCodexUser 透传官方 Responses 的顶层 user 参数(终端用户标识,用于
// 审计与安全策略)。
func applyCodexUser(request map[string]interface{}, config RequestConfig) {
	if user := strings.TrimSpace(stringFromMetadata(config.Metadata, "user")); user != "" {
		request["user"] = user
	}
}

// applyCodexTruncation 透传官方 Responses 的 truncation 参数(auto/disabled),
// 仅接受合法取值,避免非法值导致上游 400。
func applyCodexTruncation(request map[string]interface{}, config RequestConfig) {
	value := strings.ToLower(strings.TrimSpace(stringFromMetadata(config.Metadata, "truncation")))
	switch value {
	case "auto", "disabled":
		request["truncation"] = value
	}
}

// applyCodexExtraBody 合并 metadata 中的 extra_body 到请求顶层,与 OpenAI 层
// 行为一致:不覆盖已存在的键,便于调用方透传官方 SDK 未建模的扩展字段。
func applyCodexExtraBody(request map[string]interface{}, config RequestConfig) {
	extraBody, _ := openAICompatibleMetadataObject(config.Metadata, "extra_body")
	if config.UseResponsesLite {
		extraBody = codexLiteExtraBody(extraBody)
	}
	if config.Identity.full {
		config.Identity.applyBody(request, extraBody, config.Metadata[codexResponseMetadataKey])
		for key, value := range extraBody {
			if _, exists := request[key]; !exists && key != "metadata" && key != "client_metadata" {
				request[key] = value
			}
		}
		return
	}
	mergeOpenAICompatibleExtraBody(request, extraBody)
}

// codexResponseMetadataReservedKeys 是适配器已消费、不得透传到上游 metadata 的键。
var codexResponseMetadataReservedKeys = map[string]struct{}{
	"prompt_cache_key":           {},
	"session_id":                 {},
	"conversation_id":            {},
	"service_tier":               {},
	"supports_max_output_tokens": {},
	"supports_sampling":          {},
	"max_output_tokens":          {},
	"store":                      {},
	"previous_response_id":       {},
	"user":                       {},
	"truncation":                 {},
	"response_format":            {},
	"stream_options":             {},
	"stop":                       {},
	"top_p":                      {},
	"temperature":                {},
	"frequency_penalty":          {},
	"presence_penalty":           {},
	"tool_choice":                {},
	"parallel_tool_calls":        {},
	"thinking":                   {},
	"extra_body":                 {},
	"response_metadata":          {},
}

// applyCodexResponseMetadata 透传上游 Responses API 官方支持的顶层 metadata。
// RequestConfig.Metadata 同时承载 aicli 内部的路由、追踪和适配器控制字段，不能
// 整体视为上游 metadata。只有调用方显式放在 response_metadata 对象中的字符串
// 值才会透传；默认不发送 metadata，以兼容严格校验的 Codex-compatible 上游。
func applyCodexResponseMetadata(request map[string]interface{}, config RequestConfig) {
	explicit, ok := openAICompatibleMetadataObject(config.Metadata, codexResponseMetadataKey)
	if !ok || len(explicit) == 0 {
		return
	}
	metadata := make(map[string]string, len(explicit))
	for key, value := range explicit {
		if isCodexReservedMetadataKey(key) {
			continue
		}
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			continue
		}
		metadata[key] = text
	}
	if len(metadata) > 0 {
		request["metadata"] = metadata
	}
}

func isCodexReservedMetadataKey(key string) bool {
	if _, reserved := codexResponseMetadataReservedKeys[key]; reserved {
		return true
	}
	return strings.HasPrefix(key, "codex_")
}

func (a *CodexAdapter) resolvePromptCacheKey(config RequestConfig) string {
	if key := strings.TrimSpace(stringFromMetadata(config.Metadata, codexPromptCacheKeyMetadataKey)); key != "" {
		return key
	}
	if key := strings.TrimSpace(stringFromMetadata(config.Metadata, codexSessionIDMetadataKey)); key != "" {
		return key
	}
	if key := strings.TrimSpace(stringFromMetadata(config.Metadata, codexConversationIDMetadataKey)); key != "" {
		return key
	}
	return ""
}

// normalizeCodexToolChoice 将调用方传入的 tool_choice 归一化为官方 Responses
// API 形态:
//   - 字符串("auto"/"none"/"required"/"any")直接透传;
//   - Responses 风格 {"type":"function","name":"x"} 透传;
//   - Chat 风格 {"type":"function","function":{"name":"x"}} 展平为
//     {"type":"function","name":"x"}(Chat 嵌套形态会被严格校验的
//     Responses 上游以 400 拒绝)。
func normalizeCodexToolChoice(raw interface{}) interface{} {
	if raw == nil {
		return nil
	}
	if _, ok := raw.(string); ok {
		return raw
	}
	choice, ok := raw.(map[string]interface{})
	if !ok || len(choice) == 0 {
		return raw
	}
	choiceType := strings.ToLower(strings.TrimSpace(asCodexString(choice["type"])))
	if choiceType != "function" {
		return choice
	}
	if name := strings.TrimSpace(asCodexString(choice["name"])); name != "" {
		return map[string]interface{}{"type": "function", "name": name}
	}
	if fnObj, ok := choice["function"].(map[string]interface{}); ok {
		if name := strings.TrimSpace(asCodexString(fnObj["name"])); name != "" {
			return map[string]interface{}{"type": "function", "name": name}
		}
	}
	return nil
}

// resolveCodexServiceTier maps metadata service_tier to the Responses API value.
// Accepted inputs: "priority" / "fast" → "priority" (Fast mode); "default"/empty → omit.
func resolveCodexServiceTier(metadata map[string]interface{}) string {
	raw := strings.ToLower(strings.TrimSpace(stringFromMetadata(metadata, codexServiceTierMetadataKey)))
	switch raw {
	case "", codexServiceTierDefault:
		return ""
	case codexServiceTierPriority, codexServiceTierFast:
		return codexServiceTierPriority
	default:
		// Pass through unknown tiers (e.g. "flex") for forward compatibility.
		return raw
	}
}

func stringFromMetadata(metadata map[string]interface{}, key string) string {
	if len(metadata) == 0 {
		return ""
	}
	value, ok := metadata[key]
	if !ok || value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case []byte:
		return string(typed)
	case json.RawMessage:
		return string(typed)
	default:
		return fmt.Sprint(typed)
	}
}

func metadataAllowsCodexMaxOutputTokens(metadata map[string]interface{}) bool {
	if len(metadata) == 0 {
		return true
	}
	value, ok := metadata[codexSupportsMaxOutputTokensMetadataKey]
	if !ok || value == nil {
		return true
	}
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "false", "0", "no", "off":
			return false
		case "true", "1", "yes", "on":
			return true
		}
	}
	return true
}

// codexExplicitMaxOutputTokens 读取 metadata 中显式声明的 max_output_tokens。
// 官方 Responses API 除数字外还接受字符串 "inf"(不设上限),因此这里同时
// 接受数字与字符串,避免把 "inf" 当作非法整数丢弃。
func codexExplicitMaxOutputTokens(metadata map[string]interface{}) (interface{}, bool) {
	if len(metadata) == 0 {
		return nil, false
	}
	raw, ok := metadata["max_output_tokens"]
	if !ok || raw == nil {
		return nil, false
	}
	switch typed := raw.(type) {
	case string:
		value := strings.TrimSpace(typed)
		if value == "" {
			return nil, false
		}
		return value, true
	case int:
		if typed > 0 {
			return typed, true
		}
	case int64:
		if typed > 0 {
			return typed, true
		}
	case float64:
		if typed > 0 {
			return int64(typed), true
		}
	}
	return nil, false
}

func (a *CodexAdapter) buildCodexInstructionsAndInput(messages []map[string]interface{}, stripReasoningItems bool) (string, []map[string]interface{}) {
	if len(messages) == 0 {
		return "", nil
	}

	// Only the leading system/developer prefix becomes top-level instructions.
	// Later developer/system turn-context messages must stay in input so goal /
	// recall / todo snapshots can grow append-only without rewriting the
	// provider instructions prefix used for prompt caching.
	instructionParts := make([]string, 0, 2)
	inputMessages := make([]map[string]interface{}, 0, len(messages))
	inLeadingInstructions := true

	for _, msg := range messages {
		if outputItems := decodeSliceOfMaps(msg[codexResponseOutputItemsKey]); len(outputItems) > 0 {
			inLeadingInstructions = false
			inputMessages = append(inputMessages, msg)
			continue
		}

		role, _ := msg["role"].(string)
		role = strings.ToLower(strings.TrimSpace(role))
		switch role {
		case "system", "developer":
			if inLeadingInstructions {
				if content := extractCodexMessageText(msg); content != "" {
					instructionParts = append(instructionParts, content)
				}
				continue
			}
			inputMessages = append(inputMessages, msg)
		default:
			inLeadingInstructions = false
			inputMessages = append(inputMessages, msg)
		}
	}

	return strings.Join(instructionParts, "\n\n"), a.convertMessagesToCodexInputWithOptions(inputMessages, codexInputOptions{
		StripReasoningItems: stripReasoningItems,
	})
}

// NormalizeCodexReasoningEffort 仅去除 Codex reasoning effort 的首尾空白。
func NormalizeCodexReasoningEffort(effort string) string {
	return strings.TrimSpace(effort)
}

// codexInputOptions carries per-request input assembly switches.
type codexInputOptions struct {
	IDs     *codexInputIDs
	Summary bool

	// StripReasoningItems drops replayed reasoning items, which are the items
	// carrying upstream-issued encrypted_content. The one-shot recovery for
	// HTTP 400 invalid_encrypted_content sets it so the next attempt does not
	// resend a blob the upstream cannot verify. Function calls, their outputs
	// and messages still replay, so tool continuity is preserved.
	StripReasoningItems bool
}

func (a *CodexAdapter) convertMessagesToCodexInputWithOptions(messages []map[string]interface{}, options codexInputOptions) []map[string]interface{} {
	input := make([]map[string]interface{}, 0, len(messages))
	toolCallKinds := make(map[string]string)

	for index, msg := range messages {
		if outputItems := decodeSliceOfMaps(msg[codexResponseOutputItemsKey]); len(outputItems) > 0 {
			registerCodexToolKindsFromOutputItems(toolCallKinds, outputItems)
			for _, item := range outputItems {
				if options.StripReasoningItems &&
					strings.EqualFold(strings.TrimSpace(asCodexString(item["type"])), "reasoning") {
					continue
				}
				replay := ensureCodexInputItemID(item)
				if !isReplayableCodexReasoningItem(replay) {
					// store=false: the upstream only accepts the exact
					// id/encrypted_content pair it issued. Summary-only reasoning
					// items (derived ids, or blobs whose original id was lost)
					// fail the whole request with "Item with id 'rs_...' not
					// found", so omit them instead.
					continue
				}
				input = append(input, replay)
			}
			continue
		}

		role, _ := msg["role"].(string)
		role = strings.ToLower(strings.TrimSpace(role))

		switch role {
		case "user", "assistant", "developer", "system":
			content := extractCodexMessageText(msg)
			name := strings.TrimSpace(asCodexString(msg["name"]))
			if role == "assistant" {
				// Display-only reasoning text is never replayed as an input
				// item: it carries no upstream id or encrypted_content, so a
				// stateless (store=false) request cannot resolve it. This also
				// covers model switches that fold text-only reasoning from
				// another protocol (for example deepseek reasoning_content)
				// into a Responses transcript.
				if parts := extractCodexUserInputParts(msg); len(parts) > 0 {
					item := map[string]interface{}{
						"type":    "message",
						"role":    "assistant",
						"content": parts,
					}
					if name != "" {
						item["name"] = name
					}
					input = append(input, item)
				} else if content != "" {
					item := buildCodexAssistantMessageItem(content)
					if name != "" {
						item["name"] = name
					}
					input = append(input, item)
				}
			} else {
				// Codex input accepts developer messages. Map residual system
				// turn-context items to developer so they stay in the append-only
				// conversation stream instead of top-level instructions.
				inputRole := role
				if role == "system" {
					inputRole = "developer"
				}
				inputItem := map[string]interface{}{
					"type": "message",
					"role": inputRole,
				}
				if name != "" {
					inputItem["name"] = name
				}
				if role == "user" {
					if parts := extractCodexUserInputParts(msg); len(parts) > 0 {
						inputItem["content"] = parts
					} else if content != "" {
						inputItem["content"] = []map[string]interface{}{{
							"type": "input_text",
							"text": content,
						}}
					} else {
						inputItem["content"] = []map[string]interface{}{}
					}
				} else if content != "" {
					inputItem["content"] = []map[string]interface{}{{
						"type": "input_text",
						"text": content,
					}}
				} else {
					// Skip empty residual instruction messages.
					continue
				}
				if options.IDs != nil && !(options.Summary && index == len(messages)-1 && role == "user") {
					options.IDs.assign(inputItem)
				}
				input = append(input, inputItem)
			}

			// Keep converted parallel calls in assistant order, just like native
			// output items. Results are linked by call_id, not by adjacency.
			if role == "assistant" {
				if toolCallsRaw := decodeSliceOfMaps(msg["tool_calls"]); len(toolCallsRaw) > 0 {
					for _, tc := range toolCallsRaw {
						if item := buildCodexFunctionCallItem(tc); item != nil {
							registerCodexToolKind(toolCallKinds, item)
							input = append(input, item)
						}
					}
				}
			}

		case "tool":
			// 处理工具调用结果消息
			toolCallID := strings.TrimSpace(asCodexString(msg["tool_call_id"]))
			content := codexToolMessageContentString(msg["content"])
			itemType := "function_call_output"
			if kind := strings.TrimSpace(toolCallKinds[toolCallID]); kind == "custom_tool_call" {
				itemType = "custom_tool_call_output"
			}
			item := map[string]interface{}{
				"type":    itemType,
				"id":      codexToolCallItemID(itemType, toolCallID),
				"call_id": toolCallID,
				"output":  content,
			}
			if itemType == "custom_tool_call_output" {
				if name := codexToolNameForCallID(toolCallKinds, toolCallID); name != "" {
					item["name"] = name
				}
			}
			input = append(input, item)
		}
	}

	// Compare original results before masking, so two conflicting outputs
	// cannot become an apparently identical replay.
	return redactCodexToolReferences(deduplicateExactCodexToolTrace(input))
}

// deduplicateExactCodexToolTrace removes byte-equivalent replay copies of a
// Responses tool call or result. Session history can contain the same completed
// tool exchange more than once after a resumed/duplicated turn; replaying those
// entries violates Responses' session-wide call_id uniqueness even though the
// duplicate carries no new information. Conflicting entries are intentionally
// retained so ValidateCodexToolCallTrace still rejects ambiguous histories
// rather than silently choosing which call or result to trust.
func deduplicateExactCodexToolTrace(input []map[string]interface{}) []map[string]interface{} {
	if len(input) < 2 {
		return input
	}

	seenCalls := make(map[string]string)
	seenOutputs := make(map[string]string)
	filtered := make([]map[string]interface{}, 0, len(input))
	changed := false
	for _, item := range input {
		itemType := strings.ToLower(strings.TrimSpace(asCodexString(item["type"])))
		var seen map[string]string
		switch itemType {
		case "function_call", "custom_tool_call":
			seen = seenCalls
		case "function_call_output", "custom_tool_call_output":
			seen = seenOutputs
		default:
			filtered = append(filtered, item)
			continue
		}

		callID := strings.TrimSpace(asCodexString(item["call_id"]))
		if callID == "" {
			filtered = append(filtered, item)
			continue
		}
		encoded, err := json.Marshal(item)
		if err != nil {
			filtered = append(filtered, item)
			continue
		}
		signature := string(encoded)
		if previous, exists := seen[callID]; exists && previous == signature {
			changed = true
			continue
		}
		if _, exists := seen[callID]; !exists {
			seen[callID] = signature
		}
		filtered = append(filtered, item)
	}
	if !changed {
		return input
	}
	return filtered
}

// codexToolMessageContentString 将 tool 消息的 content 规范为官方
// function_call_output.output 要求的字符串:字符串原样保留,非字符串
// (对象/数组等结构化结果)按 JSON 序列化,避免工具结果在回放中丢空。
func codexToolMessageContentString(raw interface{}) string {
	switch typed := raw.(type) {
	case nil:
		return ""
	case string:
		return typed
	default:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return ""
		}
		return string(encoded)
	}
}

// codexToolCallInputString 将 custom_tool_call 的 input 规范为字符串:
// 官方 Responses 中 custom_tool_call.input 接受任意 JSON 值(通常为对象),
// 字符串原样保留,非字符串按 JSON 序列化,避免对象/数组输入被
// fmt.Sprint 打成 "map[...]" 垃圾串后传给上层工具执行。
func codexToolCallInputString(raw interface{}) string {
	switch typed := raw.(type) {
	case nil:
		return ""
	case string:
		return typed
	default:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return ""
		}
		return string(encoded)
	}
}

func registerCodexToolKindsFromOutputItems(kinds map[string]string, items []map[string]interface{}) {
	for _, item := range items {
		registerCodexToolKind(kinds, item)
	}
}

func registerCodexToolKind(kinds map[string]string, item map[string]interface{}) {
	if kinds == nil || len(item) == 0 {
		return
	}
	itemType, _ := item["type"].(string)
	normalizedType := strings.TrimSpace(itemType)
	if normalizedType != "function_call" && normalizedType != "custom_tool_call" {
		return
	}
	callID, _ := item["call_id"].(string)
	if strings.TrimSpace(callID) == "" {
		callID, _ = item["id"].(string)
	}
	callID = strings.TrimSpace(callID)
	if callID == "" {
		return
	}
	kinds[callID] = normalizedType
	if name, _ := item["name"].(string); strings.TrimSpace(name) != "" {
		kinds[callID+"#name"] = strings.TrimSpace(name)
	}
}

func codexToolNameForCallID(kinds map[string]string, callID string) string {
	if len(kinds) == 0 {
		return ""
	}
	return strings.TrimSpace(kinds[strings.TrimSpace(callID)+"#name"])
}

const CodexResponsesLiteHeader = "X-OpenAI-Internal-Codex-Responses-Lite"

// BuildHeaders 构建请求头
func (a *CodexAdapter) BuildHeaders(cfg AdapterConfig) map[string]string {
	headers := map[string]string{
		"Content-Type":  "application/json",
		"Authorization": "Bearer " + cfg.APIKey,
	}
	if stream, _ := cfg.RequestBody["stream"].(bool); stream {
		headers["Accept"] = "text/event-stream"
	}
	// Match Responses session affinity using the final wire key. In gateway
	// mode this is already scoped; never substitute the raw runtime session ID.
	if key, _ := cfg.RequestBody["prompt_cache_key"].(string); validCodexHeaderID(key) {
		headers["Session-Id"] = key
	}
	if cfg.Identity.thread != "" || cfg.Identity.headers != nil {
		headers = cfg.Identity.buildHeaders(headers)
	} else {
		if thread := getHeaderValueCaseInsensitive(cfg.Headers, "Thread-Id"); validCodexHeaderID(thread) {
			headers["X-Client-Request-Id"] = thread
		}
		headers = mergeHeaderMaps(headers, cfg.Headers)
	}
	// An empty prewarm or tool-free Lite turn has no additional_tools item.
	if cfg.RequestBody["tools"] == nil && (cfg.UseResponsesLite || CodexToolDeclarations(cfg.RequestBody) != nil) {
		setHeaderValueCaseInsensitive(headers, CodexResponsesLiteHeader, "true")
	}
	return headers
}

func validCodexHeaderID(value string) bool {
	if value == "" || len(value) > 256 {
		return false
	}
	for _, ch := range value {
		if ch < '!' || ch > '~' {
			return false
		}
	}
	return true
}

// GetAPIPath 获取默认 API 路径
// Codex Responses API 路径
func (a *CodexAdapter) GetAPIPath() string {
	return "/v1/responses"
}

// GetDefaultModel 获取默认模型
func (a *CodexAdapter) GetDefaultModel() string {
	return "gpt-5.4"
}

// IsReasoningModel 判断是否为推理模型
func (a *CodexAdapter) IsReasoningModel(model string) bool {
	return looksLikeOpenAIReasoningModel(model) ||
		isReasoningModelPrefix(model) ||
		strings.Contains(strings.ToLower(strings.TrimSpace(model)), "gpt-4.1")
}

// HandleResponse 处理完整响应（流式或非流式）
func (a *CodexAdapter) HandleResponse(isStream bool, respBody io.Reader, callbacks StreamCallbacks) (map[string]interface{}, error) {
	if isStream {
		result, err := a.handleCodexStreamResponse(respBody, callbacks)
		if err != nil {
			return nil, err
		}
		if err := validateCodexToolCalls(result); err != nil {
			return nil, err
		}
		if err := validateCodexBuiltinToolEvents(result); err != nil {
			return nil, err
		}
		procResult := a.ProcessResponse(result)
		assistantMsg := attachReasoningBlock(a.BuildAssistantMessage(procResult.Content, procResult.ToolCalls, procResult.Reasoning), procResult.ReasoningBlock)
		attachCodexResultMetadata(assistantMsg, result)
		return assistantMsg, nil
	}

	rawBody, err := io.ReadAll(respBody)
	if err != nil {
		return nil, fmt.Errorf("读取响应失败: %w", err)
	}

	// 某些 Codex 网关在 stream=false 时仍会返回 SSE；这里按响应体内容自适应解析。
	if looksLikeCodexSSEResponse(rawBody) {
		result, err := a.handleCodexStreamResponse(bytes.NewReader(rawBody), callbacks)
		if err != nil {
			return nil, err
		}
		if err := validateCodexToolCalls(result); err != nil {
			return nil, err
		}
		if err := validateCodexBuiltinToolEvents(result); err != nil {
			return nil, err
		}
		procResult := a.ProcessResponse(result)
		assistantMsg := attachReasoningBlock(a.BuildAssistantMessage(procResult.Content, procResult.ToolCalls, procResult.Reasoning), procResult.ReasoningBlock)
		attachCodexResultMetadata(assistantMsg, result)
		return assistantMsg, nil
	}
	result, err := a.handleCodexNonStreamResponse(bytes.NewReader(rawBody), callbacks)
	if err != nil {
		return nil, err
	}
	if err := validateCodexToolCalls(result); err != nil {
		return nil, err
	}
	if err := validateCodexBuiltinToolEvents(result); err != nil {
		return nil, err
	}
	procResult := a.ProcessResponse(result)
	assistantMsg := attachReasoningBlock(a.BuildAssistantMessage(procResult.Content, procResult.ToolCalls, procResult.Reasoning), procResult.ReasoningBlock)
	attachCodexResultMetadata(assistantMsg, result)
	return assistantMsg, nil
}

func validateCodexToolCalls(result map[string]interface{}) error {
	var malformed []MalformedToolCall
	for index, call := range decodeSliceOfMaps(result["tool_calls"]) {
		kind := strings.ToLower(strings.TrimSpace(asCodexString(call["type"])))
		callID := strings.TrimSpace(asCodexString(call["id"]))
		name := strings.TrimSpace(asCodexString(call["name"]))
		if callID == "" {
			return &codexResponseError{kind: "codex response invalid", code: "invalid_tool_call", message: fmt.Sprintf("tool call %d is missing a call id", index)}
		}
		if name == "" {
			return &codexResponseError{kind: "codex response invalid", code: "invalid_tool_call", message: fmt.Sprintf("tool call %d is missing a name", index)}
		}
		if kind == "custom_tool_call" {
			continue
		}
		arguments := strings.TrimSpace(asCodexString(call["arguments"]))
		if arguments == "" {
			continue
		}
		var decoded map[string]interface{}
		parseErr := json.Unmarshal([]byte(arguments), &decoded)
		if parseErr != nil || decoded == nil {
			malformed = append(malformed, newMalformedToolCall(index, callID, name, arguments, 0, parseErr, decoded))
		}
	}
	if len(malformed) > 0 {
		// codex 用 response.incomplete 表达截断；把 incomplete 原因带出来，
		// 让上层能区分「预算截断」与「非法 JSON 字面量」。
		return newCodexMalformedToolCallError(codexIncompleteReason(result), malformed)
	}
	return nil
}

// validateCodexBuiltinToolEvents turns official built-in tool events/items
// (web_search_call, file_search_call, code_interpreter_call, computer_call,
// mcp_call, audio, ...) into an explicit error. The adapter cannot execute
// these tools, so silently dropping them would make the agent appear to hang
// after the model requested a tool call. Surfacing a named error keeps the
// failure diagnosable and prevents the unsupported item from being replayed
// into the next request.
func validateCodexBuiltinToolEvents(result map[string]interface{}) error {
	names := make([]string, 0, 4)
	seen := make(map[string]struct{})
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	for eventType := range decodeMap(result["sse_builtin_tool_events"]) {
		add(eventType)
	}
	for _, item := range decodeSliceOfMaps(result[codexResponseOutputItemsKey]) {
		if isCodexBuiltinToolItemType(asCodexString(item["type"])) {
			add("item:" + strings.TrimSpace(asCodexString(item["type"])))
		}
	}
	if len(names) == 0 {
		return nil
	}
	sort.Strings(names)
	return &codexResponseError{
		kind:    "codex unsupported built-in tool",
		code:    "unsupported_builtin_tool",
		message: fmt.Sprintf("upstream returned built-in tool events/items that this adapter does not execute: %s", strings.Join(names, ", ")),
	}
}

func attachCodexResultMetadata(assistantMsg map[string]interface{}, result map[string]interface{}) {
	if finishReason := strings.TrimSpace(asCodexString(result["finish_reason"])); finishReason != "" {
		assistantMsg["finish_reason"] = finishReason
	}
	// BuildAssistantMessage 只保留 content/tool_calls/reasoning,usage(含
	// input_tokens_details/output_tokens_details 明细)在这里回填,避免流式
	// 与包装路径丢失 provider 上报的用量。
	if usage := result["usage"]; usage != nil {
		assistantMsg["usage"] = usage
	}
	metadata := decodeMap(assistantMsg["metadata"])
	if annotations := decodeSliceOfMaps(result["annotations"]); len(annotations) > 0 {
		if metadata == nil {
			metadata = map[string]interface{}{}
		}
		metadata["annotations"] = annotations
	}
	if safetyItems := decodeSliceOfMaps(result["item_safety"]); len(safetyItems) > 0 {
		if metadata == nil {
			metadata = map[string]interface{}{}
		}
		metadata["item_safety"] = safetyItems
	}
	if unknownEvents := decodeMap(result["sse_unknown_events"]); len(unknownEvents) > 0 {
		if metadata == nil {
			metadata = map[string]interface{}{}
		}
		metadata["sse_unknown_events"] = unknownEvents
	}
	if builtinToolEvents := decodeMap(result["sse_builtin_tool_events"]); len(builtinToolEvents) > 0 {
		if metadata == nil {
			metadata = map[string]interface{}{}
		}
		metadata["sse_builtin_tool_events"] = builtinToolEvents
	}
	refusal := strings.TrimSpace(asCodexString(result["refusal"]))
	if refusal != "" {
		assistantMsg["refusal"] = refusal
		if metadata == nil {
			metadata = map[string]interface{}{}
		}
		metadata["refusal"] = refusal
		metadata["refused"] = true
	}
	if len(metadata) > 0 {
		assistantMsg["metadata"] = metadata
	}
}

func looksLikeCodexSSEResponse(body []byte) bool {
	trimmed := strings.TrimSpace(string(body))
	trimmed = strings.TrimPrefix(trimmed, "\uFEFF")
	return strings.HasPrefix(trimmed, "event:") || strings.HasPrefix(trimmed, "data:")
}

// handleCodexStreamResponse 处理 Codex 流式响应
// Codex SSE 格式：
//
//	event: response.created
//	data: {"type":"response.created","response":{"id":"resp_xxx","model":"gpt-4.1","status":"in_progress"}}
//
//	event: response.output_text.delta
//	data: {"type":"response.output_text.delta","delta":"Hello"}
//
//	event: response.completed
//	data: {"type":"response.completed","response":{"id":"resp_xxx","status":"completed","stop_reason":"end_turn"}}
func (a *CodexAdapter) handleCodexStreamResponse(respBody io.Reader, callbacks StreamCallbacks) (map[string]interface{}, error) {
	state := NewCodexStreamState()
	recovery := callbacks.CodexRecovery
	if recovery != nil {
		recovery.Reset()
		if recovery.Prefix != "" && callbacks.OnText != nil {
			flush := recovery.filterText(&callbacks)
			defer flush()
		}
	}
	if err := scanSSEFrames(respBody, func(frame SSEFrame) (bool, error) {
		data := strings.TrimSpace(frame.Data)
		frameEvent := strings.ToLower(strings.TrimSpace(frame.Event))
		if data == "" {
			if isCodexFailureEventType(frameEvent) {
				return false, &codexResponseError{
					kind:    "codex stream error",
					code:    "empty_" + strings.ReplaceAll(frameEvent, ".", "_") + "_event",
					message: "upstream returned an empty " + frameEvent + " event",
				}
			}
			if isCodexDoneEventType(frameEvent) && state.FinishReason == "" {
				state.FinishReason = "stop"
			}
			return true, nil
		}
		if data == "[DONE]" {
			if isCodexFailureEventType(frameEvent) {
				return false, &codexResponseError{kind: "codex stream error", message: data}
			}
			if state.FinishReason == "" {
				state.FinishReason = "stop"
			}
			return false, nil
		}

		var event map[string]interface{}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			if strings.EqualFold(strings.TrimSpace(frame.Event), "error") {
				return false, &codexResponseError{kind: "codex stream error", message: data}
			}
			return false, fmt.Errorf("malformed_stream_event: event=%s: %w", frame.Event, err)
		}

		eventType := resolveCodexEventType(frame.Event, event)
		if recovery != nil {
			if !recovery.acceptEvent(eventType, event) {
				recovery = nil
			} else if eventType == "response.failed" {
				recovery.FailedEvent = data
			}
		}
		a.processCodexEvent(state, eventType, event, callbacks)
		return eventType == "error" || !CodexTerminalEvent(eventType), nil
	}); err != nil {
		if recovery != nil {
			recovery.capture(state)
		}
		return state.ToMap(), err
	}

	// EOF is not completion. In particular never pass unfinished tool calls
	// from a truncated HTTP fallback to the executor.
	if callbacks.CodexRecovery != nil && state.FinishReason == "" {
		if recovery != nil {
			recovery.capture(state)
		}
		return state.ToMap(), io.ErrUnexpectedEOF
	}

	if err := state.StreamError(); err != nil {
		if recovery != nil {
			recovery.capture(state)
		}
		return state.ToMap(), err
	}

	result := state.ToMap()
	// Unsafe events veto another retry, not the merge of an already
	// accepted prefix into a successful continuation (which may call tools).
	if callbacks.CodexRecovery != nil {
		if err := callbacks.CodexRecovery.finish(result); err != nil {
			// A continuation may echo a completed call. Never return it to
			// the executor; the sampling owner must prove a matching result.
			if recovery != nil && len(recovery.observed) != 0 {
				recovery.capture(state)
			}
			return nil, err
		}
	}
	return result, nil
}

func CodexTerminalEvent(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "done", "response.done", "response.completed", "response.failed", "response.incomplete", "response.cancelled", "response.canceled", "error":
		return true
	}
	return false
}

// processCodexEvent 处理单个 Codex 事件
func (a *CodexAdapter) processCodexEvent(state *CodexStreamState, eventType string, event map[string]interface{}, callbacks StreamCallbacks) {
	// 获取事件类型
	if eventType == "" {
		if t, ok := event["type"].(string); ok {
			eventType = t
		}
	}

	switch eventType {
	case "response.created", "response.queued", "response.in_progress":
		a.handleResponseCreated(state, event)

	case "response.output_item.added":
		a.handleOutputItemAdded(state, event, callbacks)
	case "response.content_part.added":
		a.handleContentPartAdded(state, event)

	case "response.image_generation_call.partial_image":
		a.handleImageGenerationCallPartialImage(state, event, callbacks)
	case "response.image_generation_call.in_progress":
		a.emitCodexImageProgress(callbacks, state, nil, event, "started")
	case "response.image_generation_call.generating":
		a.emitCodexImageProgress(callbacks, state, nil, event, "generating")
	case "response.image_generation_call.completed":
		a.emitCodexImageProgress(callbacks, state, nil, event, "completed")
	case "response.image_generation_call.failed":
		a.emitCodexImageProgress(callbacks, state, nil, event, "failed")

	case "response.output_text.delta":
		a.handleOutputTextDelta(state, event, callbacks)
	case "response.output_text.done":
		a.handleOutputTextDone(state, event, callbacks)
	case "response.output_text.annotation.added":
		a.handleOutputTextAnnotationAdded(state, event)
	case "response.output_text.annotation.delta":
		a.handleOutputTextAnnotationDelta(state, event)
	case "response.content_part.done":
		a.handleContentPartDone(state, event, callbacks)
	case "response.refusal.delta":
		a.handleRefusalDelta(state, event, callbacks)
	case "response.refusal.done":
		a.handleRefusalDone(state, event, callbacks)

	case "response.function_call_arguments.delta":
		a.handleFunctionCallArgumentsDelta(state, event, callbacks)
	case "response.function_call_arguments.done":
		a.handleFunctionCallArgumentsDone(state, event)

	case "response.custom_tool_call_input.delta":
		a.handleCustomToolCallInputDelta(state, event, callbacks)
	case "response.custom_tool_call_input.done":
		a.handleCustomToolCallInputDone(state, event)

	case "response.reasoning_summary_part.added":
		a.handleReasoningSummaryPartAdded(state, event)

	case "response.reasoning_summary_text.delta":
		a.handleReasoningSummaryTextDelta(state, event, callbacks)
	case "response.reasoning_summary_text.done":
		a.handleReasoningSummaryTextDone(state, event, callbacks)

	case "response.reasoning_summary_part.done":
		// 推理块结束，无需特殊处理

	case "response.reasoning_text.delta":
		a.handleReasoningTextDelta(state, event, callbacks)
	case "response.reasoning_text.done":
		a.handleReasoningTextDone(state, event, callbacks)

	case "response.output_item.done":
		a.handleOutputItemDone(state, event, callbacks)

	case "response.usage.updated":
		if usage := decodeMap(event["usage"]); usage != nil {
			mergeCodexUsage(state, usage)
		}

	case "response.item_safety.message.delta",
		"response.item_safety.message.done",
		"response.item_safety.message.part.added",
		"response.item_safety.message.part.delta",
		"response.item_safety.message.part.done":
		a.handleItemSafetyEvent(state, event)

	case "response.completed":
		a.handleResponseCompleted(state, event, callbacks)

	case "response.failed":
		a.recoverCodexResponseSnapshot(state, event, callbacks)
		a.handleResponseFailed(state, event, callbacks)
	case "response.cancelled", "response.canceled":
		a.recoverCodexResponseSnapshot(state, event, callbacks)
		a.handleResponseCancelled(state, event, callbacks)

	case "response.incomplete":
		a.recoverCodexResponseSnapshot(state, event, callbacks)
		a.handleResponseIncomplete(state, event, callbacks)

	case "error":
		a.handleErrorEvent(state, event, callbacks)

	case "done", "response.done":
		a.handleResponseCompleted(state, event, callbacks)

	default:
		if isCodexBuiltinToolEventType(eventType) {
			// Official built-in tool events are recognized but not executable by
			// this adapter. Record them explicitly so the caller gets a
			// diagnosable error instead of a silent drop.
			state.RecordBuiltinToolEvent(eventType)
			return
		}
		state.RecordUnknownEvent(eventType)
	}
}

func resolveCodexEventType(frameEvent string, event map[string]interface{}) string {
	frameType := strings.ToLower(strings.TrimSpace(frameEvent))
	payloadType := strings.ToLower(strings.TrimSpace(asCodexString(event["type"])))
	if isCodexFailureEventType(payloadType) {
		return payloadType
	}
	if frameType == "error" || isCodexFailureEventType(frameType) {
		return frameType
	}
	if payloadType != "" {
		return payloadType
	}
	if codexEventHasErrorPayload(event) {
		return "error"
	}
	if frameType == "message" {
		return ""
	}
	return frameType
}

func isCodexFailureEventType(eventType string) bool {
	switch strings.ToLower(strings.TrimSpace(eventType)) {
	case "error", "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
		return true
	default:
		return false
	}
}

// codexBuiltinToolEventPrefixes are official Responses streaming events for
// built-in tools that this adapter does not execute. They are matched by
// prefix so new sub-events (e.g. response.web_search_call.searching) stay
// covered without per-event maintenance.
var codexBuiltinToolEventPrefixes = []string{
	"response.audio",
	"response.audio_transcript",
	"response.code_interpreter_call",
	"response.file_search_call",
	"response.web_search_call",
	"response.mcp_call",
	"response.mcp_list_tools",
	"response.computer_call",
	"response.local_shell_call",
	"response.shell_call",
	"response.apply_patch_call",
	"response.program",
	"response.tool_search_call",
}

// codexAudioLifecycleEvents are output-audio completion markers. They carry no
// executable tool call, and some OpenAI-compatible gateways emit them at the
// end of text-only streams. Treating these markers as unsupported built-in
// tool events makes otherwise complete responses fail deterministically.
// Actual audio content events (response.audio.delta and
// response.audio_transcript.delta) remain covered by the prefixes above.
var codexAudioLifecycleEvents = map[string]struct{}{
	"response.audio.done":            {},
	"response.audio.transcript.done": {},
	"response.audio_transcript.done": {},
}

// codexBuiltinToolItemTypes are official Responses output item types for
// built-in tools that this adapter does not execute. image_generation_call is
// excluded: it has dedicated handling in this adapter.
var codexBuiltinToolItemTypes = map[string]struct{}{
	"file_search_call":        {},
	"web_search_call":         {},
	"code_interpreter_call":   {},
	"computer_call":           {},
	"computer_call_output":    {},
	"local_shell_call":        {},
	"local_shell_call_output": {},
	"shell_call":              {},
	"shell_call_output":       {},
	"apply_patch_call":        {},
	"apply_patch_call_output": {},
	"mcp_call":                {},
	"mcp_call_output":         {},
	"mcp_approval_request":    {},
	"mcp_approval_response":   {},
	"mcp_list_tools":          {},
	"program":                 {},
	"program_output":          {},
	"function_web_search":     {},
	"tool_search_call":        {},
	"tool_search_output":      {},
	"compaction":              {},
	"compaction_trigger":      {},
	"audio":                   {},
	"audio_output":            {},
}

func isCodexBuiltinToolEventType(eventType string) bool {
	normalized := strings.ToLower(strings.TrimSpace(eventType))
	if _, ok := codexAudioLifecycleEvents[normalized]; ok {
		return false
	}
	for _, prefix := range codexBuiltinToolEventPrefixes {
		if strings.HasPrefix(normalized, prefix) {
			return true
		}
	}
	return false
}

func isCodexBuiltinToolItemType(itemType string) bool {
	_, ok := codexBuiltinToolItemTypes[strings.ToLower(strings.TrimSpace(itemType))]
	return ok
}

func isCodexDoneEventType(eventType string) bool {
	switch strings.ToLower(strings.TrimSpace(eventType)) {
	case "done", "response.completed", "response.done":
		return true
	default:
		return false
	}
}

func codexEventHasErrorPayload(event map[string]interface{}) bool {
	raw, exists := event["error"]
	if !exists || raw == nil {
		return false
	}
	switch typed := raw.(type) {
	case string:
		return strings.TrimSpace(typed) != ""
	case map[string]interface{}:
		return len(typed) > 0
	default:
		return true
	}
}

// handleResponseCreated 处理 response.created 事件
func (a *CodexAdapter) handleResponseCreated(state *CodexStreamState, event map[string]interface{}) {
	if resp, ok := event["response"].(map[string]interface{}); ok {
		if id, ok := resp["id"].(string); ok {
			state.ResponseID = id
		}
		if model, ok := resp["model"].(string); ok {
			state.Model = model
		}
	}
}

// handleOutputItemAdded 处理 response.output_item.added 事件
func (a *CodexAdapter) handleOutputItemAdded(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	item, ok := event["item"].(map[string]interface{})
	if !ok {
		return
	}

	itemType, _ := item["type"].(string)
	index := getIntIndex(event)
	if index == -1 {
		if itemType == "custom_tool_call" {
			key := codexToolItemKeyFromItem(item)
			if key == "" {
				key = codexToolItemKeyFromEvent(event)
			}
			if existing, ok := state.ToolItemKeys[key]; ok {
				index = existing
			} else {
				index = state.NextSyntheticIndex
				state.NextSyntheticIndex++
				if key != "" {
					state.ToolItemKeys[key] = index
				}
			}
		} else if itemType == codexImageGenerationCallType {
			index = state.CurrentItemIndex
			if index == -1 {
				index = state.NextSyntheticIndex
				state.NextSyntheticIndex++
			}
		} else if isCodexBuiltinToolItemType(itemType) {
			index = state.NextSyntheticIndex
			state.NextSyntheticIndex++
		} else {
			return
		}
	}

	state.CurrentItemIndex = index
	state.CurrentItemType = itemType
	state.CurrentItemStarted = true
	state.OutputItems[index] = cloneInterfaceMap(item)

	// 如果是 function_call，初始化 ToolCall
	if itemType == "function_call" || itemType == "custom_tool_call" {
		// 工具条目开始即"模型已开始产出"：纯 tool-call 轮次没有文本/思考增量，
		// 该信号用于首字时间打点（内容仍走 ToolCalls 累积）。
		callbacks.EmitToolCall()
		tc, exists := state.ToolCalls[index]
		if !exists {
			tc = &CodexToolCall{Kind: itemType}
			state.ToolCalls[index] = tc
		}
		if tc.Kind == "" {
			tc.Kind = itemType
		}
		if callID := strings.TrimSpace(asCodexString(item["call_id"])); tc.CallID == "" {
			tc.CallID = callID
		}
		if tc.CallID == "" {
			// 部分兼容网关只给 item id 而非 call_id,这里兜底提取。
			if id := strings.TrimSpace(asCodexString(item["id"])); id != "" {
				tc.CallID = id
			}
		}
		if name := strings.TrimSpace(asCodexString(item["name"])); tc.Name == "" {
			tc.Name = name
		}
		if itemType == "custom_tool_call" {
			appendMissingCodexText(&tc.Arguments, codexToolCallInputString(item["input"]), nil)
		} else {
			appendMissingCodexText(&tc.Arguments, asCodexString(item["arguments"]), nil)
		}
		for _, key := range codexToolItemKeys(item) {
			state.ToolItemKeys[key] = index
		}
		return
	}

	if isCodexBuiltinToolItemType(itemType) {
		state.RecordBuiltinToolEvent(itemType)
		state.OutputItems[index] = cloneInterfaceMap(item)
		return
	}

	if itemType == codexImageGenerationCallType {
		a.emitCodexImageProgress(callbacks, state, item, event, "started")
	}
}

func (a *CodexAdapter) handleContentPartAdded(state *CodexStreamState, event map[string]interface{}) {
	part := decodeMap(event["part"])
	if part == nil {
		return
	}
	state.AddAnnotations(part["annotations"])
}

// handleOutputTextAnnotationDelta 处理官方 response.output_text.annotation.delta
// 事件。url_citation 等 annotation 的 url 字段可能通过 delta 事件流式到达
// (added 事件中 url 为空串),这里按 annotation_index 累积并回填。
func (a *CodexAdapter) handleOutputTextAnnotationDelta(state *CodexStreamState, event map[string]interface{}) {
	if state == nil {
		return
	}
	delta := asCodexString(event["delta"])
	if strings.TrimSpace(delta) == "" {
		return
	}
	index := codexIntValue(event["annotation_index"])
	if index < 0 {
		index = codexIntValue(event["index"])
	}
	if index < 0 {
		return
	}
	state.ApplyAnnotationDelta(index, delta)
}

// handleItemSafetyEvent 处理官方 response.item_safety.message.* 事件族
// (delta/done/part.added/part.delta/part.done)。这些事件携带内容安全过滤
// 信息(item_safety 数组,含 code/reason),累积后随结果返回,供调用方诊断
// 被过滤的输出,而不是静默丢弃。
func (a *CodexAdapter) handleItemSafetyEvent(state *CodexStreamState, event map[string]interface{}) {
	if state == nil {
		return
	}
	for _, item := range decodeSliceOfMaps(event["item_safety"]) {
		if len(item) == 0 {
			continue
		}
		state.AddSafetyItem(item)
	}
}

// AddSafetyItem 去重追加一条 item_safety 记录(按 code+reason 判重)。
func (s *CodexStreamState) AddSafetyItem(item map[string]interface{}) {
	if s == nil || len(item) == 0 {
		return
	}
	code := asCodexString(item["code"])
	reason := asCodexString(item["reason"])
	for _, existing := range s.SafetyItems {
		if asCodexString(existing["code"]) == code && asCodexString(existing["reason"]) == reason {
			return
		}
	}
	s.SafetyItems = append(s.SafetyItems, cloneInterfaceMap(item))
}

// handleOutputTextDelta 处理 response.output_text.delta 事件
func (a *CodexAdapter) handleOutputTextDelta(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	delta, _ := event["delta"].(string)
	if delta == "" {
		return
	}

	state.Content.WriteString(delta)
	callbacks.EmitText(delta)
}

func (a *CodexAdapter) handleOutputTextDone(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	// Keep raw text so trailing newlines from deltas still match done snapshots.
	text := asCodexString(event["text"])
	if strings.TrimSpace(text) == "" {
		return
	}
	appendMissingCodexText(&state.Content, text, callbacks.EmitText)
}

func (a *CodexAdapter) handleContentPartDone(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	part := decodeMap(event["part"])
	if part == nil {
		return
	}
	state.AddAnnotations(part["annotations"])
	switch strings.ToLower(strings.TrimSpace(asCodexString(part["type"]))) {
	case "output_text":
		appendMissingCodexText(&state.Content, asCodexString(part["text"]), callbacks.EmitText)
	case "refusal":
		refusal := asCodexString(part["refusal"])
		if refusal == "" {
			refusal = asCodexString(part["text"])
		}
		appendMissingCodexText(&state.Refusal, refusal, nil)
		appendMissingCodexText(&state.Content, refusal, callbacks.EmitText)
	}
}

func (a *CodexAdapter) handleOutputTextAnnotationAdded(state *CodexStreamState, event map[string]interface{}) {
	if annotation := decodeMap(event["annotation"]); annotation != nil {
		state.AddAnnotation(annotation)
	}
}

func (a *CodexAdapter) handleRefusalDelta(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	delta := asCodexString(event["delta"])
	if delta == "" {
		return
	}
	state.Refusal.WriteString(delta)
	state.Content.WriteString(delta)
	callbacks.EmitText(delta)
}

func (a *CodexAdapter) handleRefusalDone(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	refusal := asCodexString(event["refusal"])
	if refusal == "" {
		refusal = asCodexString(event["text"])
	}
	appendMissingCodexText(&state.Refusal, refusal, nil)
	appendMissingCodexText(&state.Content, refusal, callbacks.EmitText)
}

// handleFunctionCallArgumentsDelta 处理 response.function_call_arguments.delta 事件
func (a *CodexAdapter) handleFunctionCallArgumentsDelta(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	index := resolveCodexToolIndex(state, event)
	if index == -1 {
		return
	}

	delta, _ := event["delta"].(string)
	if delta == "" {
		return
	}

	tc, exists := state.ToolCalls[index]
	if !exists {
		tc = &CodexToolCall{}
		state.ToolCalls[index] = tc
	}
	if tc.Arguments.Len() == 0 {
		callbacks.EmitToolCall()
	}
	tc.Arguments.WriteString(delta)
}

func (a *CodexAdapter) handleFunctionCallArgumentsDone(state *CodexStreamState, event map[string]interface{}) {
	index := resolveCodexToolIndex(state, event)
	if index == -1 {
		return
	}
	tc, exists := state.ToolCalls[index]
	if !exists {
		tc = &CodexToolCall{Kind: "function_call"}
		state.ToolCalls[index] = tc
	}
	if tc.Kind == "" {
		tc.Kind = "function_call"
	}
	if name := strings.TrimSpace(asCodexString(event["name"])); tc.Name == "" {
		tc.Name = name
	}
	if callID := strings.TrimSpace(asCodexString(event["call_id"])); tc.CallID == "" {
		tc.CallID = callID
	}
	if tc.CallID == "" {
		// 部分兼容网关只给 item id 而非 call_id。
		if id := strings.TrimSpace(asCodexString(event["id"])); id != "" {
			tc.CallID = id
		}
	}
	appendMissingCodexText(&tc.Arguments, asCodexString(event["arguments"]), nil)
}

func (a *CodexAdapter) handleCustomToolCallInputDelta(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	key := codexToolItemKeyFromEvent(event)
	if key == "" {
		return
	}
	index, ok := state.ToolItemKeys[key]
	if !ok {
		index = state.NextSyntheticIndex
		state.NextSyntheticIndex++
		state.ToolItemKeys[key] = index
	}

	delta, _ := event["delta"].(string)
	if delta == "" {
		return
	}

	tc, exists := state.ToolCalls[index]
	if !exists {
		tc = &CodexToolCall{Kind: "custom_tool_call"}
		if callID, _ := event["call_id"].(string); strings.TrimSpace(callID) != "" {
			tc.CallID = strings.TrimSpace(callID)
		}
		state.ToolCalls[index] = tc
	}
	if tc.Kind == "" {
		tc.Kind = "custom_tool_call"
	}
	if tc.Arguments.Len() == 0 {
		callbacks.EmitToolCall()
	}
	tc.Arguments.WriteString(delta)
}

func (a *CodexAdapter) handleCustomToolCallInputDone(state *CodexStreamState, event map[string]interface{}) {
	key := codexToolItemKeyFromEvent(event)
	if key == "" {
		return
	}
	index, ok := state.ToolItemKeys[key]
	if !ok {
		index = state.NextSyntheticIndex
		state.NextSyntheticIndex++
		state.ToolItemKeys[key] = index
	}
	tc, exists := state.ToolCalls[index]
	if !exists {
		tc = &CodexToolCall{Kind: "custom_tool_call"}
		state.ToolCalls[index] = tc
	}
	if tc.Kind == "" {
		tc.Kind = "custom_tool_call"
	}
	if callID := strings.TrimSpace(asCodexString(event["call_id"])); tc.CallID == "" {
		tc.CallID = callID
	}
	if tc.CallID == "" {
		if id := strings.TrimSpace(asCodexString(event["id"])); id != "" {
			tc.CallID = id
		}
	}
	if name := strings.TrimSpace(asCodexString(event["name"])); tc.Name == "" {
		tc.Name = name
	}
	// done 快照是权威值:对象型 input 直接替换 delta 拼接结果
	// (避免 "{\"command\":" + 完整对象 拼接成非法 JSON),
	// 字符串型 input 走前缀兼容/追加兜底。
	applyAuthoritativeCodexToolArguments(&tc.Arguments, codexToolCallInputString(event["input"]))
}

// beginReasoningSummaryItem resets per-item reasoning part state when the
// protocol moves to a new reasoning item. Upstream payloads reuse
// summary_index (0..n-1) inside every item; without this isolation the next
// item's parts would inherit the previous item's EmittedEnd/Content, dropping
// the newline separator at item boundaries and corrupting buffered content.
func (s *CodexStreamState) beginReasoningSummaryItem(itemID string) {
	if itemID == "" || itemID == s.SummaryItemID {
		return
	}
	s.SummaryItemID = itemID
	s.SummaryParts = nil
	s.SummaryEmittedParts = 0
}

// handleReasoningSummaryPartAdded 处理 response.reasoning_summary_part.added 事件
func (a *CodexAdapter) handleReasoningSummaryPartAdded(state *CodexStreamState, event map[string]interface{}) {
	state.beginReasoningSummaryItem(asCodexString(event["item_id"]))
	// 注意：使用 summary_index 而非 index
	summaryIndex := getSummaryIndex(event)
	state.SummaryIndex = summaryIndex
	state.SummaryStarted = true
	state.reasoningSummaryPart(summaryIndex)
}

// handleReasoningSummaryTextDelta 处理 response.reasoning_summary_text.delta 事件
func (a *CodexAdapter) handleReasoningSummaryTextDelta(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	state.beginReasoningSummaryItem(asCodexString(event["item_id"]))
	// 注意：使用 summary_index 而非 index
	summaryIndex := getSummaryIndex(event)
	delta := asCodexString(event["delta"])
	if delta == "" {
		return
	}

	state.SummaryIndex = summaryIndex
	state.SummaryStarted = true
	part := state.reasoningSummaryPart(summaryIndex)
	part.Content.WriteString(delta)
	state.flushReasoningSummaryPart(part, callbacks.EmitReasoning)
}

// handleReasoningSummaryTextDone reconciles the authoritative text against the
// matching summary part rather than the response-wide reasoning buffer. This
// avoids replaying a partial part when a done snapshot extends it, and lets the
// same semantic separator be used by delta and snapshot recovery paths.
func (a *CodexAdapter) handleReasoningSummaryTextDone(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	state.beginReasoningSummaryItem(asCodexString(event["item_id"]))
	text := asCodexString(event["text"])
	if strings.TrimSpace(text) == "" {
		return
	}

	summaryIndex := getSummaryIndex(event)
	state.SummaryIndex = summaryIndex
	state.SummaryStarted = true
	part := state.reasoningSummaryPart(summaryIndex)
	appendMissingCodexText(&part.Content, text, nil)
	state.flushReasoningSummaryPart(part, callbacks.EmitReasoning)
}

func (s *CodexStreamState) reasoningSummaryPart(summaryIndex int) *codexReasoningSummaryPartState {
	if s.SummaryParts == nil {
		s.SummaryParts = make(map[int]*codexReasoningSummaryPartState)
	}
	part := s.SummaryParts[summaryIndex]
	if part == nil {
		part = &codexReasoningSummaryPartState{}
		s.SummaryParts[summaryIndex] = part
	}
	return part
}

// flushReasoningSummaryPart emits a newline only before the first visible byte
// of a later protocol summary part. Leading whitespace is buffered until the
// part proves non-empty, then preserved byte-for-byte with the rest of the part.
// Subsequent deltas in the same part are emitted unchanged. The separator is
// gated on accumulated content (not EmittedParts) so that the first part of a
// new reasoning item still separates from the previous item's last part.
func (s *CodexStreamState) flushReasoningSummaryPart(part *codexReasoningSummaryPartState, emit func(string)) {
	if s == nil || part == nil {
		return
	}
	text := part.Content.String()
	separator := ""
	if part.EmittedEnd == 0 {
		if strings.TrimSpace(text) == "" {
			return
		}
		if s.Reasoning.Len() > 0 {
			separator = "\n"
			s.Reasoning.WriteString(separator)
		}
		s.SummaryEmittedParts++
	}
	if part.EmittedEnd >= len(text) {
		return
	}
	missing := text[part.EmittedEnd:]
	s.Reasoning.WriteString(missing)
	part.EmittedEnd = len(text)
	if emit != nil {
		// Keep the semantic boundary attached to visible text. Downstream
		// reasoning filters may intentionally suppress whitespace-only blocks.
		emit(separator + missing)
	}
}

// handleReasoningTextDelta 处理 response.reasoning_text.delta 事件
func (a *CodexAdapter) handleReasoningTextDelta(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	// 注意：使用 content_index 而非 index
	delta, _ := event["delta"].(string)
	if delta == "" {
		return
	}

	state.Reasoning.WriteString(delta)
	callbacks.EmitReasoning(delta)
}

func (a *CodexAdapter) handleReasoningTextDone(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	// Keep raw text (including trailing newlines). TrimSpace here previously broke
	// appendMissingCodexText matching against delta-accumulated buffers that still
	// carried a trailing '\n', causing the full reasoning body to be appended again.
	text := asCodexString(event["text"])
	if strings.TrimSpace(text) == "" {
		return
	}
	appendMissingCodexText(&state.Reasoning, text, callbacks.EmitReasoning)
}

func appendMissingCodexText(builder *strings.Builder, authoritative string, emit func(string)) {
	if builder == nil || authoritative == "" {
		return
	}
	current := builder.String()
	if current == authoritative || strings.HasSuffix(current, authoritative) {
		return
	}
	trimCurrent := strings.TrimSpace(current)
	trimAuth := strings.TrimSpace(authoritative)
	if trimAuth == "" {
		return
	}
	// Delta streams often keep trailing newlines while done/recover snapshots may
	// trim them (or the reverse). Treat whitespace-only disagreements as covered
	// so we never re-emit a full duplicate body.
	if trimCurrent == trimAuth ||
		strings.HasPrefix(trimCurrent, trimAuth) ||
		strings.HasSuffix(trimCurrent, trimAuth) {
		return
	}
	// Recover snapshots may insert separators between reasoning items (item
	// boundaries become "\n") that streaming deltas never emitted. Compare
	// line breaks independently of text: identical prose with different
	// newline layout must not be re-emitted in full (and must not glue a
	// duplicate body onto the display buffer later).
	if foldLineBreaks(trimCurrent) == foldLineBreaks(trimAuth) {
		return
	}
	missing := authoritative
	if strings.HasPrefix(authoritative, current) {
		missing = authoritative[len(current):]
	} else if trimCurrent != "" && strings.HasPrefix(trimAuth, trimCurrent) {
		// current is a whitespace-variant prefix of the authoritative snapshot.
		remainder := trimAuth[len(trimCurrent):]
		if remainder == "" {
			return
		}
		if idx := strings.Index(authoritative, remainder); idx >= 0 {
			missing = authoritative[idx:]
		} else {
			missing = remainder
		}
	}
	if missing == "" {
		return
	}
	builder.WriteString(missing)
	if emit != nil {
		emit(missing)
	}
}

// foldLineBreaks strips every CR/LF byte so callers can compare reasoning
// prose independently of newline layout (streaming deltas vs compacted
// snapshots may differ only in where item separators are inserted).
func foldLineBreaks(text string) string {
	if !strings.ContainsAny(text, "\r\n") {
		return text
	}
	var builder strings.Builder
	builder.Grow(len(text))
	for i := 0; i < len(text); i++ {
		if text[i] != '\r' && text[i] != '\n' {
			builder.WriteByte(text[i])
		}
	}
	return builder.String()
}

// applyAuthoritativeCodexToolArguments merges a done/completed tool-argument
// snapshot into the stream buffer. Compatible prefixes still extend in place;
// incompatible complete JSON objects replace the buffer so compacted final
// snapshots cannot concatenate two different tool payloads into invalid JSON.
func applyAuthoritativeCodexToolArguments(builder *strings.Builder, authoritative string) {
	if builder == nil {
		return
	}
	if strings.TrimSpace(authoritative) == "" {
		return
	}
	current := builder.String()
	if current == authoritative {
		return
	}
	if current != "" {
		if strings.HasPrefix(authoritative, current) ||
			strings.HasPrefix(current, authoritative) ||
			strings.HasSuffix(current, authoritative) {
			appendMissingCodexText(builder, authoritative, nil)
			return
		}
		trimCurrent := strings.TrimSpace(current)
		trimAuth := strings.TrimSpace(authoritative)
		if trimCurrent == trimAuth ||
			strings.HasPrefix(trimAuth, trimCurrent) ||
			strings.HasPrefix(trimCurrent, trimAuth) ||
			strings.HasSuffix(trimCurrent, trimAuth) {
			appendMissingCodexText(builder, authoritative, nil)
			return
		}
	}
	if isCodexJSONObjectArguments(authoritative) {
		builder.Reset()
		builder.WriteString(authoritative)
		return
	}
	appendMissingCodexText(builder, authoritative, nil)
}

func isCodexJSONObjectArguments(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed[0] != '{' {
		return false
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal([]byte(trimmed), &decoded); err != nil || decoded == nil {
		return false
	}
	return true
}

// resolveCodexToolCallSlot selects the stable slot for a function/custom tool
// call. Identity keys (call_id / item id) always win over output_index so that
// response.completed recovery merges into stream-created tool calls instead of
// colliding with them when the final output array is compacted.
func resolveCodexToolCallSlot(state *CodexStreamState, event map[string]interface{}, item map[string]interface{}) int {
	if state == nil {
		return -1
	}
	keys := codexToolItemKeys(item)
	if key := codexToolItemKeyFromEvent(event); key != "" {
		found := false
		for _, existing := range keys {
			if existing == key {
				found = true
				break
			}
		}
		if !found {
			keys = append(keys, key)
		}
	}
	for _, key := range keys {
		if existing, ok := state.ToolItemKeys[key]; ok {
			bindCodexToolItemKeys(state, item, existing)
			if eventKey := codexToolItemKeyFromEvent(event); eventKey != "" {
				state.ToolItemKeys[eventKey] = existing
			}
			return existing
		}
	}

	index := getIntIndex(event)
	if index >= 0 {
		if tc, exists := state.ToolCalls[index]; exists {
			itemCallID := strings.TrimSpace(asCodexString(item["call_id"]))
			if itemCallID != "" && tc.CallID != "" && !strings.EqualFold(tc.CallID, itemCallID) {
				// Live stream already stored a different tool at this output_index.
				// Allocate a fresh slot instead of merging unrelated payloads.
				index = -1
			}
		}
	}
	if index < 0 {
		index = state.NextSyntheticIndex
		state.NextSyntheticIndex++
	}
	bindCodexToolItemKeys(state, item, index)
	if eventKey := codexToolItemKeyFromEvent(event); eventKey != "" {
		state.ToolItemKeys[eventKey] = index
	}
	return index
}

func bindCodexToolItemKeys(state *CodexStreamState, item map[string]interface{}, index int) {
	if state == nil {
		return
	}
	for _, key := range codexToolItemKeys(item) {
		state.ToolItemKeys[key] = index
	}
}

// handleOutputItemDone 处理 response.output_item.done 事件
func (a *CodexAdapter) handleOutputItemDone(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	item, _ := event["item"].(map[string]interface{})
	itemType, _ := item["type"].(string)
	index := -1
	if itemType == "function_call" || itemType == "custom_tool_call" {
		// Prefer call_id / item id over raw output_index. response.completed often
		// re-emits a compacted output[] whose array positions no longer match the
		// live stream output_index values (e.g. multiple reasoning items collapse
		// into one). Using the compacted index would merge unrelated tool calls
		// and corrupt JSON arguments.
		index = resolveCodexToolCallSlot(state, event, item)
	} else {
		index = getIntIndex(event)
	}
	if index == -1 {
		if itemType == codexImageGenerationCallType || isCodexBuiltinToolItemType(itemType) {
			index = state.CurrentItemIndex
			if index == -1 {
				index = state.NextSyntheticIndex
				state.NextSyntheticIndex++
			}
		}
	}
	if index == -1 {
		return
	}

	if itemType == "function_call" || itemType == "custom_tool_call" {
		tc, exists := state.ToolCalls[index]
		if !exists {
			tc = &CodexToolCall{Kind: itemType}
			state.ToolCalls[index] = tc
		}
		if tc.Kind == "" {
			tc.Kind = itemType
		}
		if callID := strings.TrimSpace(asCodexString(item["call_id"])); callID != "" {
			tc.CallID = callID
		}
		if name := strings.TrimSpace(asCodexString(item["name"])); name != "" {
			// Authoritative done/completed snapshots win over any earlier placeholder.
			tc.Name = name
		}
		if itemType == "function_call" {
			applyAuthoritativeCodexToolArguments(&tc.Arguments, asCodexString(item["arguments"]))
		} else {
			applyAuthoritativeCodexToolArguments(&tc.Arguments, codexToolCallInputString(item["input"]))
		}
		bindCodexToolItemKeys(state, item, index)
		if key := codexToolItemKeyFromEvent(event); key != "" {
			state.ToolItemKeys[key] = index
		}
	} else if itemType == "message" {
		a.recoverCodexMessageItem(state, item, callbacks)
	} else if itemType == "reasoning" {
		a.recoverCodexReasoningItem(state, item, callbacks)
	} else if itemType == codexImageGenerationCallType {
		phase := strings.ToLower(strings.TrimSpace(asCodexString(item["status"])))
		switch phase {
		case "failed", "generating":
		case "in_progress", "queued":
			phase = "started"
		default:
			phase = "completed"
		}
		a.emitCodexImageProgress(callbacks, state, item, event, phase)
	} else if isCodexBuiltinToolItemType(itemType) {
		state.RecordBuiltinToolEvent(itemType)
	}
	state.OutputItems[index] = cloneInterfaceMap(item)

	// 可以在这里验证完整的 output item
	state.CurrentItemStarted = false
}

func (a *CodexAdapter) recoverCodexReasoningItem(state *CodexStreamState, item map[string]interface{}, callbacks StreamCallbacks) {
	appendMissingCodexText(&state.Reasoning, codexReasoningSummaryText(item["summary"]), callbacks.EmitReasoning)
	for _, part := range decodeSliceOfMaps(item["content"]) {
		if strings.EqualFold(strings.TrimSpace(asCodexString(part["type"])), "reasoning_text") {
			appendMissingCodexText(&state.Reasoning, asCodexString(part["text"]), callbacks.EmitReasoning)
		}
	}
}

// codexReasoningSummaryText is the canonical representation used by streaming
// recovery, response.completed snapshots, and non-stream Responses payloads.
// The provider's summary_index partitions complete semantic parts, so visible
// parts are separated with a newline. Text within each part remains untouched.
func codexReasoningSummaryText(raw interface{}) string {
	parts := decodeSliceOfMaps(raw)
	if len(parts) == 0 {
		return ""
	}
	texts := make([]string, 0, len(parts))
	for _, part := range parts {
		if !strings.EqualFold(strings.TrimSpace(asCodexString(part["type"])), "summary_text") {
			continue
		}
		text := asCodexString(part["text"])
		if strings.TrimSpace(text) == "" {
			continue
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, "\n")
}

func (a *CodexAdapter) recoverCodexMessageItem(state *CodexStreamState, item map[string]interface{}, callbacks StreamCallbacks) {
	content, _ := item["content"].([]interface{})
	for _, rawPart := range content {
		part := decodeMap(rawPart)
		if part == nil {
			continue
		}
		state.AddAnnotations(part["annotations"])
		switch strings.ToLower(strings.TrimSpace(asCodexString(part["type"]))) {
		case "output_text":
			appendMissingCodexText(&state.Content, asCodexString(part["text"]), callbacks.EmitText)
		case "refusal":
			refusal := asCodexString(part["refusal"])
			if refusal == "" {
				refusal = asCodexString(part["text"])
			}
			appendMissingCodexText(&state.Refusal, refusal, nil)
			appendMissingCodexText(&state.Content, refusal, callbacks.EmitText)
		}
	}
}

// handleResponseCompleted consumes the authoritative response snapshot carried
// by response.completed/response.done. Some compatible gateways omit deltas,
// so final output items must be recoverable from this event alone.
func (a *CodexAdapter) handleResponseCompleted(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	resp := a.recoverCodexResponseSnapshot(state, event, callbacks)

	status := strings.ToLower(strings.TrimSpace(asCodexString(resp["status"])))
	switch status {
	case "failed":
		a.handleResponseFailed(state, resp, callbacks)
		return
	case "cancelled", "canceled":
		a.handleResponseCancelled(state, resp, callbacks)
		return
	case "incomplete":
		a.handleResponseIncomplete(state, resp, callbacks)
		return
	}
	if stopReason := strings.TrimSpace(asCodexString(resp["stop_reason"])); stopReason != "" {
		state.FinishReason = stopReason
	}
	if state.FinishReason == "" {
		state.FinishReason = "stop"
	}
}

func (a *CodexAdapter) recoverCodexResponseSnapshot(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) map[string]interface{} {
	resp := decodeMap(event["response"])
	if resp == nil {
		resp = event
	}
	if id := strings.TrimSpace(asCodexString(resp["id"])); id != "" {
		state.ResponseID = id
	}
	if model := strings.TrimSpace(asCodexString(resp["model"])); model != "" {
		state.Model = model
	}
	if usage := decodeMap(resp["usage"]); usage != nil {
		mergeCodexUsage(state, usage)
	}
	a.recoverCodexFinalOutput(state, decodeSliceOfMaps(resp["output"]), callbacks)
	return resp
}

func (a *CodexAdapter) recoverCodexFinalOutput(state *CodexStreamState, output []map[string]interface{}, callbacks StreamCallbacks) {
	var content strings.Builder
	var refusal strings.Builder
	var reasoning strings.Builder
	// completed.output can omit earlier reasoning items. Match live items by
	// identity first; a shifted message must not overwrite a tool or its
	// reasoning reference. With no live events the array decides the order.
	liveSlots := make(map[string]int, len(state.OutputItems))
	for slot, live := range state.OutputItems {
		if id, _ := live["id"].(string); id != "" {
			liveSlots[id] = slot
		}
	}
	for index, item := range output {
		itemType := strings.ToLower(strings.TrimSpace(asCodexString(item["type"])))
		id, _ := item["id"].(string)
		if slot, ok := liveSlots[id]; ok && state.OutputItems[slot]["type"] == itemType {
			index = slot
			// Some snapshots omit fields delivered with output_item.done.
			// Never transplant an opaque value between different IDs.
			cloned := false
			for _, key := range []string{"encrypted_content", "encrypted_function_args", "internal_chat_message_metadata_passthrough", "phase", "namespace"} {
				if value := state.OutputItems[slot][key]; value != nil && item[key] == nil {
					if !cloned {
						item = cloneInterfaceMap(item)
						cloned = true
					}
					item[key] = value
				}
			}
		} else if live := state.OutputItems[index]; live != nil &&
			(live["type"] != itemType || (live["id"] != nil && id != "" && live["id"] != id)) {
			index = state.NextSyntheticIndex
			state.NextSyntheticIndex++
		}
		switch itemType {
		case "message":
			state.OutputItems[index] = cloneInterfaceMap(item)
			for _, part := range decodeSliceOfMaps(item["content"]) {
				state.AddAnnotations(part["annotations"])
				switch strings.ToLower(strings.TrimSpace(asCodexString(part["type"]))) {
				case "output_text":
					content.WriteString(asCodexString(part["text"]))
				case "refusal":
					text := asCodexString(part["refusal"])
					if text == "" {
						text = asCodexString(part["text"])
					}
					refusal.WriteString(text)
					content.WriteString(text)
				}
			}
		case "reasoning":
			state.OutputItems[index] = cloneInterfaceMap(item)
			summaryText := codexReasoningSummaryText(item["summary"])
			if summaryText != "" {
				if reasoning.Len() > 0 && !strings.HasSuffix(reasoning.String(), "\n") {
					// Distinct reasoning items must remain distinct display
					// lines. Streaming deltas separate parts per event, but the
					// compacted completed snapshot joins items without a
					// separator, gluing the last part of item N to the first of
					// item N+1 (e.g. "p3p4", "p6p10").
					reasoning.WriteString("\n")
				}
				reasoning.WriteString(summaryText)
			}
			for _, part := range decodeSliceOfMaps(item["content"]) {
				if strings.EqualFold(strings.TrimSpace(asCodexString(part["type"])), "reasoning_text") {
					text := asCodexString(part["text"])
					if text == "" {
						continue
					}
					if reasoning.Len() > 0 && !strings.HasSuffix(reasoning.String(), "\n") {
						reasoning.WriteString("\n")
					}
					reasoning.WriteString(text)
				}
			}
		default:
			event := map[string]interface{}{"output_index": float64(index), "item": item}
			a.handleOutputItemDone(state, event, callbacks)
		}
	}
	appendMissingCodexText(&state.Content, content.String(), callbacks.EmitText)
	appendMissingCodexText(&state.Refusal, refusal.String(), nil)
	appendMissingCodexText(&state.Reasoning, reasoning.String(), callbacks.EmitReasoning)
	state.CurrentItemStarted = false
}

func mergeCodexUsage(state *CodexStreamState, usage map[string]interface{}) {
	if state == nil {
		return
	}
	for _, key := range []string{"input_tokens", "output_tokens", "total_tokens"} {
		if value, ok := numericValue(usage[key]); ok {
			state.Usage[key] = int64(value)
		}
	}
	for _, key := range []string{"input_tokens_details", "output_tokens_details"} {
		if details, ok := usage[key].(map[string]interface{}); ok && len(details) > 0 {
			state.UsageDetails[key] = details
		}
	}
}

// handleResponseFailed 处理 response.failed 事件
func (a *CodexAdapter) handleResponseFailed(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	if a.shouldEmitFailedImageProgress(state) {
		a.emitCodexImageProgress(callbacks, state, nil, event, "failed")
	}
	state.FinishReason = "failed"
	code, message, status := codexErrorDetails(event)
	state.SetErrorDetails(code, message, status)
}

func (a *CodexAdapter) handleResponseCancelled(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	if a.shouldEmitFailedImageProgress(state) {
		a.emitCodexImageProgress(callbacks, state, nil, event, "failed")
	}
	state.FinishReason = "failed"
	code, message := codexErrorFromEvent(event)
	if code == "" {
		code = "response_cancelled"
	}
	if message == "" {
		message = "codex response was cancelled before completion"
	}
	state.SetError(code, message)
}

// handleResponseIncomplete 处理 response.incomplete 事件
func (a *CodexAdapter) handleResponseIncomplete(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	if a.shouldEmitFailedImageProgress(state) {
		a.emitCodexImageProgress(callbacks, state, nil, event, "failed")
	}
	if reason := codexIncompleteReason(event); isCodexMaxOutputStop(reason) {
		state.FinishReason = reason
		return
	}
	state.FinishReason = "incomplete"
	code, message := codexIncompleteMessage(event)
	state.SetError(code, message)
}

func (a *CodexAdapter) handleErrorEvent(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	if a.shouldEmitFailedImageProgress(state) {
		a.emitCodexImageProgress(callbacks, state, nil, event, "failed")
	}
	state.FinishReason = "failed"
	code, message, status := codexErrorDetails(event)
	state.SetErrorDetails(code, message, status)
}

func (a *CodexAdapter) handleImageGenerationCallPartialImage(state *CodexStreamState, event map[string]interface{}, callbacks StreamCallbacks) {
	if !a.isCurrentImageGenerationCall(state) {
		return
	}
	item := decodeMap(event["item"])
	if item == nil && state != nil {
		item = cloneInterfaceMap(state.OutputItems[state.CurrentItemIndex])
	}
	a.emitCodexImageProgress(callbacks, state, item, event, "partial")
}

func (a *CodexAdapter) emitCodexImageProgress(callbacks StreamCallbacks, state *CodexStreamState, item map[string]interface{}, event map[string]interface{}, phase string) {
	if callbacks.OnImage == nil {
		return
	}

	metadata := map[string]interface{}{
		"phase": strings.TrimSpace(phase),
	}
	if state != nil {
		if state.ResponseID != "" {
			metadata["response_id"] = state.ResponseID
		}
		if index := state.CurrentItemIndex; index >= 0 {
			metadata["output_index"] = index
		}
	}
	if index, ok := numericValue(firstPresentValue(event, "output_index", "item_index")); ok {
		metadata["output_index"] = int(index)
	}

	source := item
	if source == nil {
		source = decodeMap(event)
	}
	if source != nil {
		if value, ok := source["id"].(string); ok {
			value = strings.TrimSpace(value)
			if value != "" {
				metadata["image_id"] = value
				metadata["sanitized_id"] = sanitizeGeneratedImageID(value)
			}
		} else if value, ok := source["call_id"].(string); ok {
			value = strings.TrimSpace(value)
			if value != "" {
				metadata["image_id"] = value
				metadata["sanitized_id"] = sanitizeGeneratedImageID(value)
			}
		}
		if value, ok := source["item_id"].(string); ok {
			value = strings.TrimSpace(value)
			if value != "" {
				metadata["item_id"] = value
				if _, exists := metadata["image_id"]; !exists {
					metadata["image_id"] = value
					metadata["sanitized_id"] = sanitizeGeneratedImageID(value)
				}
			}
		}
		if prompt := strings.TrimSpace(asCodexString(source["revised_prompt"])); prompt != "" {
			metadata["revised_prompt"] = prompt
		}
		if prompt := strings.TrimSpace(asCodexString(source["prompt"])); prompt != "" && metadata["revised_prompt"] == nil {
			metadata["revised_prompt"] = prompt
		}
	}

	if progress, ok := codexImageProgressValue(event); ok {
		metadata["progress"] = progress
	}
	if errorCode, message := codexErrorFromEvent(event); strings.TrimSpace(message) != "" {
		metadata["error"] = strings.TrimSpace(message)
		if strings.TrimSpace(errorCode) != "" {
			metadata["error_code"] = strings.TrimSpace(errorCode)
		}
	}
	if state != nil && !state.ShouldEmitImagePhase(codexImagePhaseKey(metadata), phase) {
		return
	}

	callbacks.EmitImage(metadata)
}

func codexImagePhaseKey(metadata map[string]interface{}) string {
	if index, ok := numericValue(metadata["output_index"]); ok {
		return fmt.Sprintf("output:%d", int(index))
	}
	for _, key := range []string{"image_id", "item_id", "sanitized_id"} {
		if value := strings.TrimSpace(asCodexString(metadata[key])); value != "" {
			return key + ":" + value
		}
	}
	return "current"
}

func (s *CodexStreamState) ShouldEmitImagePhase(key, phase string) bool {
	if s == nil {
		return true
	}
	phase = strings.ToLower(strings.TrimSpace(phase))
	if phase == "" || phase == "partial" {
		return true
	}
	if s.ImagePhases[key] == nil {
		s.ImagePhases[key] = make(map[string]struct{})
	}
	if _, exists := s.ImagePhases[key][phase]; exists {
		return false
	}
	s.ImagePhases[key][phase] = struct{}{}
	return true
}

func (a *CodexAdapter) isCurrentImageGenerationCall(state *CodexStreamState) bool {
	if state == nil {
		return false
	}
	return state.CurrentItemStarted && strings.EqualFold(strings.TrimSpace(state.CurrentItemType), codexImageGenerationCallType)
}

func sanitizeGeneratedImageID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "generated_image"
	}

	var builder strings.Builder
	for _, ch := range value {
		switch {
		case ch >= 'a' && ch <= 'z':
			builder.WriteRune(ch)
		case ch >= 'A' && ch <= 'Z':
			builder.WriteRune(ch)
		case ch >= '0' && ch <= '9':
			builder.WriteRune(ch)
		case ch == '-' || ch == '_':
			builder.WriteRune(ch)
		default:
			builder.WriteByte('_')
		}
	}

	result := builder.String()
	if result == "" {
		return "generated_image"
	}
	return result
}

func (a *CodexAdapter) shouldEmitFailedImageProgress(state *CodexStreamState) bool {
	return a.isCurrentImageGenerationCall(state)
}

func codexImageProgressValue(event map[string]interface{}) (float64, bool) {
	if len(event) == 0 {
		return 0, false
	}
	if value, ok := numericValue(event["progress"]); ok {
		return clampFloat64(value, 0, 1), true
	}
	if value, ok := numericValue(event["progress_ratio"]); ok {
		return clampFloat64(value, 0, 1), true
	}
	index, indexOK := numericValue(firstPresentValue(event, "index", "output_index", "item_index"))
	total, totalOK := numericValue(firstPresentValue(event, "count", "total", "total_count", "image_count"))
	if indexOK && totalOK && total > 0 {
		return clampFloat64(index/total, 0, 1), true
	}
	if value, ok := numericValue(event["partial_image"]); ok {
		return clampFloat64(value, 0, 1), true
	}
	return 0, false
}

func firstPresentValue(values map[string]interface{}, keys ...string) interface{} {
	for _, key := range keys {
		if value, ok := values[key]; ok {
			return value
		}
	}
	return nil
}

func numericValue(value interface{}) (float64, bool) {
	switch typed := value.(type) {
	case int:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case float32:
		return float64(typed), true
	case float64:
		return typed, true
	case json.Number:
		if parsed, err := typed.Float64(); err == nil {
			return parsed, true
		}
	case string:
		if strings.TrimSpace(typed) == "" {
			return 0, false
		}
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func clampFloat64(value, min, max float64) float64 {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

// CodexResponseFailure checks the JSON envelope before accepting output from
// /responses or /responses/compact. Some gateways return errors with HTTP 200.
func CodexResponseFailure(resp map[string]interface{}) error {
	if !strings.EqualFold(strings.TrimSpace(asCodexString(resp["status"])), "failed") && !codexEventHasErrorPayload(resp) {
		return nil
	}
	code, message, status := codexErrorDetails(resp)
	if message == "" {
		message = "unknown codex response failure"
	}
	return &codexResponseError{kind: "codex response failed", code: code, message: message, status: status}
}

// handleCodexNonStreamResponse 处理非流式响应
func (a *CodexAdapter) handleCodexNonStreamResponse(respBody io.Reader, callbacks StreamCallbacks) (map[string]interface{}, error) {
	var resp map[string]interface{}
	if err := json.NewDecoder(respBody).Decode(&resp); err != nil {
		return nil, fmt.Errorf("解析响应失败: %w", err)
	}
	if err := CodexResponseFailure(resp); err != nil {
		return nil, err
	}
	status := strings.ToLower(strings.TrimSpace(asCodexString(resp["status"])))
	incompleteFinishReason := ""
	switch status {
	case "incomplete":
		if reason := codexIncompleteReason(resp); isCodexMaxOutputStop(reason) {
			incompleteFinishReason = reason
			break
		}
		code, message := codexIncompleteMessage(resp)
		if message == "" {
			message = "unknown codex incomplete response"
		}
		return nil, &codexResponseError{kind: "codex response incomplete", code: code, message: message}
	}

	result := make(map[string]interface{})
	if incompleteFinishReason != "" {
		result["finish_reason"] = incompleteFinishReason
	} else if status == "completed" {
		result["finish_reason"] = "stop"
	}

	// 提取基本信息
	if id, ok := resp["id"].(string); ok {
		result["id"] = id
	}
	if model, ok := resp["model"].(string); ok {
		result["model"] = model
	}
	if stopReason, ok := resp["stop_reason"].(string); ok {
		result["finish_reason"] = stopReason
	}

	// 提取 usage
	if usage, ok := resp["usage"].(map[string]interface{}); ok {
		result["usage"] = usage
	}

	// 处理 output 数组
	output, ok := resp["output"].([]interface{})
	if !ok {
		return result, nil
	}
	if len(output) > 0 {
		result[codexResponseOutputItemsKey] = output
	}

	var content strings.Builder
	var reasoning strings.Builder
	toolCalls := make([]map[string]interface{}, 0)
	annotations := make([]map[string]interface{}, 0)

	for _, item := range output {
		itemMap, ok := item.(map[string]interface{})
		if !ok {
			continue
		}

		itemType, _ := itemMap["type"].(string)

		switch itemType {
		case "message":
			// 提取 message 内容
			if contentArr, ok := itemMap["content"].([]interface{}); ok {
				for _, c := range contentArr {
					if cMap, ok := c.(map[string]interface{}); ok {
						annotations = append(annotations, decodeSliceOfMaps(cMap["annotations"])...)
						if cType, ok := cMap["type"].(string); ok {
							if cType == "output_text" {
								if text, ok := cMap["text"].(string); ok {
									content.WriteString(text)
									callbacks.EmitText(text)
								}
							} else if cType == "refusal" {
								refusal := strings.TrimSpace(asCodexString(cMap["refusal"]))
								if refusal == "" {
									refusal = strings.TrimSpace(asCodexString(cMap["text"]))
								}
								if refusal != "" {
									result["refusal"] = refusal
									content.WriteString(refusal)
									callbacks.EmitText(refusal)
								}
							}
						}
					}
				}
			}

		case "function_call":
			// 提取工具调用
			tc := make(map[string]interface{})
			callID := strings.TrimSpace(asCodexString(itemMap["call_id"]))
			if callID == "" {
				callID = strings.TrimSpace(asCodexString(itemMap["id"]))
			}
			name := strings.TrimSpace(asCodexString(itemMap["name"]))
			args := strings.TrimSpace(asCodexString(itemMap["arguments"]))
			if callID == "" {
				callID = stableCodexCallID(name, args)
			}
			tc["id"] = callID
			tc["name"] = name
			tc["arguments"] = args
			toolCalls = append(toolCalls, tc)

		case "custom_tool_call":
			tc := map[string]interface{}{
				"type": itemType,
			}
			callID := strings.TrimSpace(asCodexString(itemMap["call_id"]))
			if callID == "" {
				callID = strings.TrimSpace(asCodexString(itemMap["id"]))
			}
			name := strings.TrimSpace(asCodexString(itemMap["name"]))
			input := strings.TrimSpace(codexToolCallInputString(itemMap["input"]))
			if input == "" {
				// 部分网关用 arguments 承载 custom tool 输入,这里回退兜底,
				// 与 buildCodexFunctionCallItem 的 input/arguments 互用一致。
				input = strings.TrimSpace(codexToolCallInputString(itemMap["arguments"]))
			}
			if callID == "" {
				// Responses 要求 output 侧 item id 非空;缺 call_id/id 时派生
				// 稳定 id,避免整条 custom tool 调用丢失 id。
				callID = stableCodexCallID(name, input)
			}
			tc["id"] = callID
			tc["input"] = input
			tc["arguments"] = input
			tc["name"] = name
			toolCalls = append(toolCalls, tc)

		case "reasoning":
			// 提取推理内容
			reasoning.WriteString(codexReasoningSummaryText(itemMap["summary"]))
		}
	}

	result["content"] = content.String()
	if reasoning.Len() > 0 {
		result["reasoning"] = reasoning.String()
	}
	if len(toolCalls) > 0 {
		result["tool_calls"] = toolCalls
	}
	if len(annotations) > 0 {
		result["annotations"] = annotations
	}

	return result, nil
}

// ToMap 将状态转换为 map
func (s *CodexStreamState) ToMap() map[string]interface{} {
	result := make(map[string]interface{})

	if s.ResponseID != "" {
		result["id"] = s.ResponseID
	}
	if s.Model != "" {
		result["model"] = s.Model
	}

	result["content"] = s.Content.String()
	if s.Refusal.Len() > 0 {
		result["refusal"] = s.Refusal.String()
	}

	if s.Reasoning.Len() > 0 {
		result["reasoning"] = s.Reasoning.String()
	}

	if s.FinishReason != "" {
		result["finish_reason"] = s.FinishReason
	}
	if s.ErrorCode != "" {
		result["error_code"] = s.ErrorCode
	}
	if s.ErrorMessage != "" {
		result["error"] = s.ErrorMessage
	}

	if len(s.Usage) > 0 {
		if len(s.UsageDetails) == 0 {
			result["usage"] = s.Usage
		} else {
			usage := make(map[string]interface{}, len(s.Usage)+len(s.UsageDetails))
			for key, value := range s.Usage {
				usage[key] = value
			}
			for key, value := range s.UsageDetails {
				usage[key] = value
			}
			result["usage"] = usage
		}
	}
	s.MergeAnnotationDeltas()
	if len(s.Annotations) > 0 {
		result["annotations"] = s.Annotations
	}
	if len(s.SafetyItems) > 0 {
		result["item_safety"] = s.SafetyItems
	}
	if len(s.UnknownEvents) > 0 {
		unknownEvents := make(map[string]interface{}, len(s.UnknownEvents))
		for eventType, count := range s.UnknownEvents {
			unknownEvents[eventType] = count
		}
		result["sse_unknown_events"] = unknownEvents
	}
	if len(s.BuiltinToolEvents) > 0 {
		builtinToolEvents := make(map[string]interface{}, len(s.BuiltinToolEvents))
		for eventType, count := range s.BuiltinToolEvents {
			builtinToolEvents[eventType] = count
		}
		result["sse_builtin_tool_events"] = builtinToolEvents
	}

	// 转换 ToolCalls
	if len(s.ToolCalls) > 0 {
		keys := make([]int, 0, len(s.ToolCalls))
		for index := range s.ToolCalls {
			keys = append(keys, index)
		}
		sort.Ints(keys)

		toolCalls := make([]map[string]interface{}, 0, len(keys))
		for _, index := range keys {
			tc := s.ToolCalls[index]
			callID := strings.TrimSpace(tc.CallID)
			if callID == "" {
				// Responses 要求 output 侧 function_call id 非空;部分兼容
				// 网关不发 call_id/id,这里派生稳定 id 兜底,保证协议完整。
				callID = stableCodexCallID(tc.Name, tc.Arguments.String())
			}
			call := map[string]interface{}{
				"id":        callID,
				"name":      tc.Name,
				"arguments": tc.Arguments.String(),
			}
			if strings.TrimSpace(tc.Kind) != "" {
				call["type"] = tc.Kind
			}
			if tc.Kind == "custom_tool_call" {
				call["input"] = tc.Arguments.String()
			}
			toolCalls = append(toolCalls, call)
		}
		if len(toolCalls) > 0 {
			result["tool_calls"] = toolCalls
		}
	}

	if len(s.OutputItems) > 0 {
		keys := make([]int, 0, len(s.OutputItems))
		for index := range s.OutputItems {
			keys = append(keys, index)
		}
		sort.Ints(keys)

		outputItems := make([]map[string]interface{}, 0, len(keys))
		for _, index := range keys {
			if item := s.OutputItems[index]; item != nil {
				outputItems = append(outputItems, cloneInterfaceMap(item))
			}
		}
		if len(outputItems) > 0 {
			result[codexResponseOutputItemsKey] = outputItems
		}
	}

	return result
}

func (s *CodexStreamState) AddAnnotations(raw interface{}) {
	for _, annotation := range decodeSliceOfMaps(raw) {
		s.AddAnnotation(annotation)
	}
}

func (s *CodexStreamState) AddAnnotation(annotation map[string]interface{}) {
	if s == nil || len(annotation) == 0 {
		return
	}
	encoded, _ := json.Marshal(annotation)
	for _, existing := range s.Annotations {
		existingJSON, _ := json.Marshal(existing)
		if bytes.Equal(existingJSON, encoded) {
			// 已存在:尝试回填可能先于 added 到达的 delta。
			if index := codexIntValue(existing["index"]); index >= 0 {
				s.mergeAnnotationDelta(index)
			}
			return
		}
	}
	s.Annotations = append(s.Annotations, cloneInterfaceMap(annotation))
	if index := codexIntValue(annotation["index"]); index >= 0 {
		s.mergeAnnotationDelta(index)
	}
}

// codexIntValue 读取 event/annotation 中的整数字段,失败返回 -1。
func codexIntValue(raw interface{}) int {
	if value, ok := numericValue(raw); ok {
		return int(value)
	}
	return -1
}

// ApplyAnnotationDelta 累积官方 annotation.delta 片段并回填已注册的
// annotation(url 字段为空时),多次 delta 按序拼接。
func (s *CodexStreamState) ApplyAnnotationDelta(index int, delta string) {
	if s == nil || delta == "" || index < 0 {
		return
	}
	if s.AnnotationDeltas == nil {
		s.AnnotationDeltas = make(map[int]string)
	}
	s.AnnotationDeltas[index] += delta
	s.mergeAnnotationDelta(index)
}

// mergeAnnotationDelta 将 index 对应的累积 delta(多段拼接后的权威完整值)
// 回填到已注册 annotation 的 url 字段:url 为空或与累积 delta 不一致(旧
// 快照/部分值)时覆盖。保持引用而非副本,确保最终结果可见。
func (s *CodexStreamState) mergeAnnotationDelta(index int) {
	delta := s.AnnotationDeltas[index]
	if strings.TrimSpace(delta) == "" {
		return
	}
	for _, annotation := range s.Annotations {
		if codexIntValue(annotation["index"]) != index {
			continue
		}
		url, _ := annotation["url"].(string)
		if strings.TrimSpace(url) == "" || url != delta {
			annotation["url"] = delta
		}
	}
}

// MergeAnnotationDeltas 在结果组装前把累积的 annotation delta 回填到所有
// 已注册 annotation(顺序保护:delta 先于 added 到达时)。
func (s *CodexStreamState) MergeAnnotationDeltas() {
	if s == nil || len(s.AnnotationDeltas) == 0 {
		return
	}
	for index := range s.AnnotationDeltas {
		s.mergeAnnotationDelta(index)
	}
}

func (s *CodexStreamState) RecordUnknownEvent(eventType string) {
	if s == nil {
		return
	}
	eventType = strings.TrimSpace(eventType)
	if eventType == "" {
		eventType = "(missing)"
	}
	s.UnknownEvents[eventType]++
}

// RecordBuiltinToolEvent records an official Responses built-in tool event or
// item type so the caller can surface a diagnosable unsupported-tool error
// instead of silently losing the tool call.
func (s *CodexStreamState) RecordBuiltinToolEvent(eventType string) {
	if s == nil {
		return
	}
	eventType = strings.TrimSpace(eventType)
	if eventType == "" {
		return
	}
	s.BuiltinToolEvents[eventType]++
}

func (s *CodexStreamState) SetError(code, message string) {
	s.SetErrorDetails(code, message, 0)
}

func (s *CodexStreamState) SetErrorDetails(code, message string, status int) {
	if s == nil {
		return
	}
	if s.ErrorStatus == 0 && status > 0 {
		s.ErrorStatus = status
	}
	code = strings.TrimSpace(code)
	message = strings.TrimSpace(message)
	if s.ErrorCode == "" && code != "" {
		s.ErrorCode = code
	}
	if message == "" {
		return
	}
	if s.ErrorMessage == "" {
		s.ErrorMessage = message
		return
	}
	if !strings.Contains(s.ErrorMessage, message) {
		s.ErrorMessage = s.ErrorMessage + "; " + message
	}
}

func (s *CodexStreamState) StreamError() error {
	if s == nil {
		return nil
	}
	switch strings.TrimSpace(s.FinishReason) {
	case "failed":
		message := strings.TrimSpace(s.ErrorMessage)
		if message == "" {
			message = "unknown codex stream failure"
		}
		return &codexResponseError{
			kind:    "codex response failed",
			code:    strings.TrimSpace(s.ErrorCode),
			message: message,
			status:  s.ErrorStatus,
		}
	case "incomplete":
		message := strings.TrimSpace(s.ErrorMessage)
		if message == "" {
			message = "unknown codex stream incomplete response"
		}
		return &codexResponseError{
			kind:    "codex response incomplete",
			code:    strings.TrimSpace(s.ErrorCode),
			message: message,
			status:  s.ErrorStatus,
		}
	default:
		return nil
	}
}

type codexResponseError struct {
	kind    string
	code    string
	message string
	status  int
}

func (e *codexResponseError) Error() string {
	if e == nil {
		return ""
	}
	kind := strings.TrimSpace(e.kind)
	if code := strings.TrimSpace(e.code); code != "" {
		kind = fmt.Sprintf("%s (code=%s)", kind, code)
	}
	message := SanitizeCodexErrorText(e.message)
	switch {
	case kind == "":
		return message
	case message == "":
		return kind
	default:
		return fmt.Sprintf("%s: %s", kind, message)
	}
}

func (e *codexResponseError) RetryErrorCode() string {
	if e == nil {
		return ""
	}
	return strings.TrimSpace(e.code)
}

func (e *codexResponseError) HTTPStatusCode() int {
	if e == nil {
		return 0
	}
	return e.status
}

func codexIncompleteMessage(event map[string]interface{}) (string, string) {
	if len(event) == 0 {
		return "incomplete", ""
	}
	if details, ok := event["incomplete_details"]; ok {
		if encoded := stringifyCodexEventField(details); encoded != "" {
			return "incomplete", encoded
		}
	}
	if response, ok := event["response"].(map[string]interface{}); ok {
		if details, ok := response["incomplete_details"]; ok {
			if encoded := stringifyCodexEventField(details); encoded != "" {
				return "incomplete", encoded
			}
		}
	}
	return "incomplete", strings.TrimSpace(asCodexString(event["message"]))
}

func codexIncompleteReason(event map[string]interface{}) string {
	if len(event) == 0 {
		return ""
	}
	if details := decodeMap(event["incomplete_details"]); details != nil {
		if reason := strings.TrimSpace(asCodexString(details["reason"])); reason != "" {
			return reason
		}
	}
	if response := decodeMap(event["response"]); response != nil {
		return codexIncompleteReason(response)
	}
	return ""
}

func isCodexMaxOutputStop(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "max_output_tokens", "max_tokens", "length", "max_output_tokens_exceeded":
		return true
	default:
		return false
	}
}

func stringifyCodexEventField(value interface{}) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	default:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return strings.TrimSpace(fmt.Sprint(typed))
		}
		return strings.TrimSpace(string(encoded))
	}
}

func asCodexString(value interface{}) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	default:
		return fmt.Sprint(typed)
	}
}

func cloneInterfaceMap(raw map[string]interface{}) map[string]interface{} {
	if len(raw) == 0 {
		return nil
	}
	cloned := make(map[string]interface{}, len(raw))
	for key, value := range raw {
		cloned[key] = value
	}
	return cloned
}

// getIntIndex 从事件中获取 index 字段
func getIntIndex(event map[string]interface{}) int {
	if index, ok := numericValue(event["index"]); ok {
		return int(index)
	}
	if outputIndex, ok := numericValue(event["output_index"]); ok {
		return int(outputIndex)
	}
	return -1
}

func resolveCodexToolIndex(state *CodexStreamState, event map[string]interface{}) int {
	if index := getIntIndex(event); index >= 0 {
		if key := codexToolItemKeyFromEvent(event); key != "" {
			state.ToolItemKeys[key] = index
		}
		return index
	}
	key := codexToolItemKeyFromEvent(event)
	if key == "" {
		return -1
	}
	if index, exists := state.ToolItemKeys[key]; exists {
		return index
	}
	index := state.NextSyntheticIndex
	state.NextSyntheticIndex++
	state.ToolItemKeys[key] = index
	return index
}

func codexToolItemKeyFromEvent(event map[string]interface{}) string {
	if key, _ := event["item_id"].(string); strings.TrimSpace(key) != "" {
		return strings.TrimSpace(key)
	}
	if key, _ := event["call_id"].(string); strings.TrimSpace(key) != "" {
		return strings.TrimSpace(key)
	}
	if item := decodeMap(event["item"]); item != nil {
		return codexToolItemKeyFromItem(item)
	}
	return ""
}

func codexToolItemKeyFromItem(item map[string]interface{}) string {
	if item == nil {
		return ""
	}
	if key, _ := item["id"].(string); strings.TrimSpace(key) != "" {
		return strings.TrimSpace(key)
	}
	if key, _ := item["call_id"].(string); strings.TrimSpace(key) != "" {
		return strings.TrimSpace(key)
	}
	return ""
}

func codexToolItemKeys(item map[string]interface{}) []string {
	if item == nil {
		return nil
	}
	keys := make([]string, 0, 2)
	if key, _ := item["id"].(string); strings.TrimSpace(key) != "" {
		keys = append(keys, strings.TrimSpace(key))
	}
	if key, _ := item["call_id"].(string); strings.TrimSpace(key) != "" {
		trimmed := strings.TrimSpace(key)
		if len(keys) == 0 || keys[0] != trimmed {
			keys = append(keys, trimmed)
		}
	}
	return keys
}

func mergeCodexTools(groups ...interface{}) []map[string]interface{} {
	merged := make([]map[string]interface{}, 0)

	for _, group := range groups {
		for _, tool := range normalizeCodexTools(group) {
			if tool == nil {
				continue
			}
			merged = append(merged, tool)
		}
	}

	if len(merged) == 0 {
		return nil
	}
	return merged
}

// getSummaryIndex 从事件中获取 summary_index 字段
func getSummaryIndex(event map[string]interface{}) int {
	if summaryIndex, ok := numericValue(event["summary_index"]); ok {
		return int(summaryIndex)
	}
	return 0
}

func normalizeCodexTools(raw interface{}) []map[string]interface{} {
	tools := decodeToolsToMaps(raw)
	if len(tools) == 0 {
		return nil
	}

	normalized := make([]map[string]interface{}, 0, len(tools))
	for _, tool := range tools {
		if tool == nil {
			continue
		}

		// OpenAI 风格: {"type":"function","function":{...}}
		if fnRaw, ok := tool["function"]; ok {
			fn := decodeMap(fnRaw)
			out := map[string]interface{}{
				"type": "function",
			}
			if name, ok := fn["name"]; ok {
				out["name"] = name
			}
			if desc, ok := fn["description"]; ok {
				out["description"] = desc
			}
			if params, ok := fn["parameters"]; ok && params != nil {
				out["parameters"] = params
			}
			if _, ok := out["parameters"]; !ok {
				out["parameters"] = emptyCodexObjectParameters()
			}
			if strict, ok := tool["strict"].(bool); ok {
				out["strict"] = strict
			} else if strict, ok := fn["strict"].(bool); ok {
				out["strict"] = strict
			} else {
				out["strict"] = false
			}
			out = sanitizeCodexTool(out)
			normalized = append(normalized, out)
			continue
		}

		// 已是 Codex 扁平格式
		flat := make(map[string]interface{}, len(tool)+2)
		for key, value := range tool {
			flat[key] = value
		}
		if toolType, _ := flat["type"].(string); strings.TrimSpace(toolType) != "" && !strings.EqualFold(strings.TrimSpace(toolType), "function") {
			normalized = append(normalized, flat)
			continue
		}
		if _, ok := flat["type"]; !ok {
			flat["type"] = "function"
		}
		if _, ok := flat["parameters"]; !ok {
			flat["parameters"] = emptyCodexObjectParameters()
		} else if flat["parameters"] == nil {
			flat["parameters"] = emptyCodexObjectParameters()
		}
		if strict, ok := flat["strict"].(bool); ok {
			flat["strict"] = strict
		} else {
			flat["strict"] = false
		}
		normalized = append(normalized, sanitizeCodexTool(flat))
	}

	return normalized
}

func codexToolsContainType(tools []map[string]interface{}, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	for _, tool := range tools {
		if tool == nil {
			continue
		}
		toolType, _ := tool["type"].(string)
		if strings.EqualFold(strings.TrimSpace(toolType), target) {
			return true
		}
	}
	return false
}

// NormalizeCodexToolsForRequest normalizes tools for the Codex/Responses API.
func NormalizeCodexToolsForRequest(raw interface{}) []map[string]interface{} {
	return normalizeCodexTools(raw)
}

func sanitizeCodexTool(tool map[string]interface{}) map[string]interface{} {
	if tool == nil {
		return nil
	}

	sanitized := make(map[string]interface{}, len(tool))
	for key, value := range tool {
		sanitized[key] = value
	}

	strict, _ := sanitized["strict"].(bool)
	if params := decodeMap(sanitized["parameters"]); params != nil {
		parameters := sanitizeCodexSchemaMap(params, false, strict)
		compactLargeCodexToolSchema(parameters, strict)
		sanitized["parameters"] = parameters
	} else if strings.EqualFold(strings.TrimSpace(asCodexString(sanitized["type"])), "function") || sanitized["type"] == nil {
		sanitized["parameters"] = emptyCodexObjectParameters()
	}

	return sanitized
}

func emptyCodexObjectParameters() map[string]interface{} {
	return map[string]interface{}{
		"type":                 "object",
		"properties":           map[string]interface{}{},
		"additionalProperties": false,
	}
}

func sanitizeCodexSchemaMap(schema map[string]interface{}, optional bool, strict bool) map[string]interface{} {
	if schema == nil {
		return nil
	}

	sanitized := make(map[string]interface{}, len(schema)+2)
	for key, value := range schema {
		if key == "default" {
			continue
		}
		sanitized[key] = value
	}
	if constValue, ok := sanitized["const"]; ok {
		delete(sanitized, "const")
		if _, hasEnum := sanitized["enum"]; !hasEnum {
			sanitized["enum"] = []interface{}{constValue}
		}
	}
	normalizeCodexSchemaRequired(sanitized)
	normalizeCodexSchemaEnum(sanitized)
	normalizeCodexSchemaType(sanitized)
	inferCodexSchemaType(sanitized)
	pruneUnsupportedCodexSchemaKeywords(sanitized)
	if !codexSchemaHasShape(sanitized) {
		return map[string]interface{}{}
	}

	for _, key := range []string{"properties", "items", "anyOf", "oneOf", "allOf"} {
		switch key {
		case "properties":
			if rawProps, exists := sanitized[key]; exists {
				props := decodeMap(rawProps)
				requiredSet := buildRequiredSet(sanitized["required"])
				names := make([]string, 0, len(props))
				sanitizedProps := make(map[string]interface{}, len(props))
				for name, prop := range props {
					names = append(names, name)
					sanitizedProp := sanitizeCodexSchemaValue(prop, strict && !requiredSet[name], strict)
					sanitizedProps[name] = sanitizedProp
				}
				sanitized["properties"] = sanitizedProps
				if strict {
					sort.Strings(names)
					sanitized["required"] = names
				}
			}
		case "items":
			if items, exists := sanitized[key]; exists {
				sanitized["items"] = sanitizeCodexSchemaValue(items, false, strict)
			}
		default:
			if _, exists := sanitized[key]; exists {
				if variants := sanitizeCodexSchemaVariants(sanitized[key], strict); len(variants) > 0 {
					sanitized[key] = variants
				} else {
					delete(sanitized, key)
				}
			}
		}
	}
	sanitizeCodexSchemaDefinitions(sanitized, strict)
	pruneUnreachableCodexSchemaDefinitions(sanitized)
	if additional, exists := sanitized["additionalProperties"]; exists {
		if _, ok := additional.(bool); !ok {
			sanitized["additionalProperties"] = sanitizeCodexSchemaValue(additional, false, strict)
		}
	}

	if schemaType, ok := sanitized["type"]; ok {
		if typeContains(schemaType, "object") {
			if strict {
				sanitized["additionalProperties"] = false
			}
			if _, exists := sanitized["properties"]; !exists {
				sanitized["properties"] = map[string]interface{}{}
			}
			if strict {
				if _, exists := sanitized["required"]; !exists {
					sanitized["required"] = []string{}
				}
			}
		}
		if typeContains(schemaType, "array") {
			if _, exists := sanitized["items"]; !exists {
				sanitized["items"] = map[string]interface{}{"type": "string"}
			}
		}
	}

	if optional {
		makeCodexSchemaNullable(sanitized)
	}

	return sanitized
}

func sanitizeCodexSchemaValue(raw interface{}, optional bool, strict bool) interface{} {
	if _, ok := raw.(bool); ok {
		return sanitizeCodexSchemaMap(map[string]interface{}{"type": "string"}, optional, strict)
	}
	if schema := decodeMap(raw); schema != nil {
		return sanitizeCodexSchemaMap(schema, optional, strict)
	}
	return map[string]interface{}{}
}

func sanitizeCodexSchemaVariants(raw interface{}, strict bool) []interface{} {
	var values []interface{}
	switch typed := raw.(type) {
	case []interface{}:
		values = typed
	case []map[string]interface{}:
		values = make([]interface{}, len(typed))
		for index, value := range typed {
			values[index] = value
		}
	default:
		encoded, err := json.Marshal(raw)
		if err != nil || json.Unmarshal(encoded, &values) != nil {
			return nil
		}
	}
	if len(values) == 0 {
		return nil
	}
	out := make([]interface{}, 0, len(values))
	for _, value := range values {
		out = append(out, sanitizeCodexSchemaValue(value, false, strict))
	}
	return out
}

func sanitizeCodexSchemaDefinitions(schema map[string]interface{}, strict bool) {
	for _, key := range []string{"$defs", "definitions"} {
		raw, exists := schema[key]
		if !exists {
			continue
		}
		definitions := decodeMap(raw)
		if definitions == nil {
			delete(schema, key)
			continue
		}
		sanitized := make(map[string]interface{}, len(definitions))
		for name, definition := range definitions {
			sanitized[name] = sanitizeCodexSchemaValue(definition, false, strict)
		}
		schema[key] = sanitized
	}
}

func normalizeCodexSchemaRequired(schema map[string]interface{}) {
	raw, exists := schema["required"]
	if !exists {
		return
	}
	var required []string
	switch typed := raw.(type) {
	case []string:
		required = append([]string(nil), typed...)
	case []interface{}:
		for _, value := range typed {
			if name, ok := value.(string); ok {
				required = append(required, name)
			}
		}
	default:
		delete(schema, "required")
		return
	}
	if len(required) == 0 {
		// JSON Schema requires `required` to be an array when present. In Go,
		// normalizing an empty slice through a nil accumulator would otherwise
		// serialize it as `null`, which several Responses-compatible providers
		// reject before inference starts. Omission is equivalent for non-strict
		// schemas; strict normalization reconstructs the complete array later.
		delete(schema, "required")
		return
	}
	schema["required"] = required
}

func normalizeCodexSchemaEnum(schema map[string]interface{}) {
	raw, exists := schema["enum"]
	if !exists {
		return
	}
	if _, ok := raw.([]interface{}); ok {
		return
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		delete(schema, "enum")
		return
	}
	var values []interface{}
	if err := json.Unmarshal(encoded, &values); err != nil {
		delete(schema, "enum")
		return
	}
	schema["enum"] = values
}

func normalizeCodexSchemaType(schema map[string]interface{}) {
	raw, exists := schema["type"]
	if !exists {
		return
	}
	allowed := func(value string) bool {
		switch value {
		case "object", "string", "number", "integer", "boolean", "array", "null":
			return true
		default:
			return false
		}
	}
	switch typed := raw.(type) {
	case string:
		if !allowed(typed) {
			delete(schema, "type")
		}
	case []string:
		values := make([]interface{}, 0, len(typed))
		for _, value := range typed {
			if allowed(value) {
				values = append(values, value)
			}
		}
		if len(values) == 0 {
			delete(schema, "type")
		} else {
			schema["type"] = values
		}
	case []interface{}:
		values := make([]interface{}, 0, len(typed))
		for _, rawValue := range typed {
			if value, ok := rawValue.(string); ok && allowed(value) {
				values = append(values, value)
			}
		}
		if len(values) == 0 {
			delete(schema, "type")
		} else {
			schema["type"] = values
		}
	default:
		delete(schema, "type")
	}
}

type codexDefinitionRef struct {
	table string
	name  string
}

func pruneUnreachableCodexSchemaDefinitions(schema map[string]interface{}) {
	definitions := map[string]map[string]interface{}{}
	for _, table := range []string{"$defs", "definitions"} {
		if values := decodeMap(schema[table]); values != nil {
			definitions[table] = values
		}
	}
	if len(definitions) == 0 {
		return
	}

	reachable := make(map[codexDefinitionRef]bool)
	queue := collectCodexDefinitionRefs(schema, false)
	for len(queue) > 0 {
		ref := queue[0]
		queue = queue[1:]
		if reachable[ref] {
			continue
		}
		reachable[ref] = true
		definition := definitions[ref.table][ref.name]
		if definition != nil {
			queue = append(queue, collectCodexDefinitionRefs(definition, true)...)
		}
	}

	for table, values := range definitions {
		for name := range values {
			if !reachable[codexDefinitionRef{table: table, name: name}] {
				delete(values, name)
			}
		}
		if len(values) == 0 {
			delete(schema, table)
		}
	}
}

func collectCodexDefinitionRefs(value interface{}, includeDefinitionTables bool) []codexDefinitionRef {
	refs := make([]codexDefinitionRef, 0)
	var visit func(interface{})
	visit = func(current interface{}) {
		switch typed := current.(type) {
		case map[string]interface{}:
			if rawRef, _ := typed["$ref"].(string); rawRef != "" {
				if ref, ok := parseCodexDefinitionRef(rawRef); ok {
					refs = append(refs, ref)
				}
			}
			if properties := decodeMap(typed["properties"]); properties != nil {
				for _, property := range properties {
					visit(property)
				}
			}
			for _, key := range []string{"items", "anyOf", "oneOf", "allOf"} {
				visit(typed[key])
			}
			if _, isBool := typed["additionalProperties"].(bool); !isBool {
				visit(typed["additionalProperties"])
			}
			if includeDefinitionTables {
				for _, table := range []string{"$defs", "definitions"} {
					if definitions := decodeMap(typed[table]); definitions != nil {
						for _, definition := range definitions {
							visit(definition)
						}
					}
				}
			}
		case []interface{}:
			for _, child := range typed {
				visit(child)
			}
		}
	}
	visit(value)
	return refs
}

func parseCodexDefinitionRef(raw string) (codexDefinitionRef, bool) {
	fragment := strings.TrimPrefix(raw, "#")
	if fragment == raw {
		return codexDefinitionRef{}, false
	}
	if decoded, err := url.PathUnescape(fragment); err == nil {
		fragment = decoded
	}
	parts := strings.Split(strings.TrimPrefix(fragment, "/"), "/")
	if len(parts) < 2 {
		return codexDefinitionRef{}, false
	}
	table := strings.ReplaceAll(strings.ReplaceAll(parts[0], "~1", "/"), "~0", "~")
	name := strings.ReplaceAll(strings.ReplaceAll(parts[1], "~1", "/"), "~0", "~")
	if (table == "$defs" || table == "definitions") && name != "" {
		return codexDefinitionRef{table: table, name: name}, true
	}
	return codexDefinitionRef{}, false
}

func inferCodexSchemaType(schema map[string]interface{}) {
	if schema == nil || schema["type"] != nil || schema["$ref"] != nil {
		return
	}
	for _, key := range []string{"anyOf", "oneOf", "allOf"} {
		if schema[key] != nil {
			return
		}
	}
	for _, key := range []string{"properties", "required", "additionalProperties"} {
		if _, exists := schema[key]; exists {
			schema["type"] = "object"
			return
		}
	}
	for _, key := range []string{"items", "prefixItems"} {
		if _, exists := schema[key]; exists {
			schema["type"] = "array"
			return
		}
	}
	for _, key := range []string{"enum", "format"} {
		if _, exists := schema[key]; exists {
			schema["type"] = "string"
			return
		}
	}
	for _, key := range []string{"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf"} {
		if _, exists := schema[key]; exists {
			schema["type"] = "number"
			return
		}
	}
}

func pruneUnsupportedCodexSchemaKeywords(schema map[string]interface{}) {
	for key := range schema {
		switch key {
		case "$ref", "type", "description", "encrypted", "enum",
			"items", "properties", "required", "additionalProperties",
			"anyOf", "oneOf", "allOf", "$defs", "definitions":
		default:
			delete(schema, key)
		}
	}
}

func codexSchemaHasShape(schema map[string]interface{}) bool {
	for _, key := range []string{"$ref", "type", "enum", "items", "properties", "required", "additionalProperties", "anyOf", "oneOf", "allOf"} {
		if _, exists := schema[key]; exists {
			return true
		}
	}
	return false
}

func compactLargeCodexToolSchema(schema map[string]interface{}, strict bool) {
	if codexSchemaFitsCompactBudget(schema) {
		return
	}
	stripCodexSchemaDescriptions(schema)
	if strict || codexSchemaFitsCompactBudget(schema) {
		return
	}
	rewriteCodexDefinitionRefs(schema)
	delete(schema, "$defs")
	delete(schema, "definitions")
	if codexSchemaFitsCompactBudget(schema) {
		return
	}
	collapseDeepCodexSchemaObjects(schema, 0)
	if !codexSchemaFitsCompactBudget(schema) {
		pruneCodexSchemaCompositions(schema)
	}
}

func codexSchemaFitsCompactBudget(schema map[string]interface{}) bool {
	encoded, err := json.Marshal(schema)
	return err == nil && len(encoded) <= codexToolSchemaCompactBytes
}

func stripCodexSchemaDescriptions(value interface{}) {
	switch typed := value.(type) {
	case map[string]interface{}:
		delete(typed, "description")
		if properties := decodeMap(typed["properties"]); properties != nil {
			for _, property := range properties {
				stripCodexSchemaDescriptions(property)
			}
		}
		for _, key := range []string{"items", "anyOf", "oneOf", "allOf"} {
			stripCodexSchemaDescriptions(typed[key])
		}
		if _, isBool := typed["additionalProperties"].(bool); !isBool {
			stripCodexSchemaDescriptions(typed["additionalProperties"])
		}
		for _, key := range []string{"$defs", "definitions"} {
			if definitions := decodeMap(typed[key]); definitions != nil {
				for _, definition := range definitions {
					stripCodexSchemaDescriptions(definition)
				}
			}
		}
	case []interface{}:
		for _, child := range typed {
			stripCodexSchemaDescriptions(child)
		}
	}
}

func rewriteCodexDefinitionRefs(value interface{}) {
	switch typed := value.(type) {
	case map[string]interface{}:
		if ref, _ := typed["$ref"].(string); strings.HasPrefix(ref, "#/$defs/") || strings.HasPrefix(ref, "#/definitions/") {
			for key := range typed {
				delete(typed, key)
			}
			return
		}
		if properties := decodeMap(typed["properties"]); properties != nil {
			for _, property := range properties {
				rewriteCodexDefinitionRefs(property)
			}
		}
		for _, key := range []string{"items", "anyOf", "oneOf", "allOf"} {
			rewriteCodexDefinitionRefs(typed[key])
		}
		if _, isBool := typed["additionalProperties"].(bool); !isBool {
			rewriteCodexDefinitionRefs(typed["additionalProperties"])
		}
	case []interface{}:
		for _, child := range typed {
			rewriteCodexDefinitionRefs(child)
		}
	}
}

func collapseDeepCodexSchemaObjects(value interface{}, depth int) {
	switch typed := value.(type) {
	case map[string]interface{}:
		if depth >= codexToolSchemaCompactDepth && codexSchemaIsComplex(typed) {
			for key := range typed {
				delete(typed, key)
			}
			return
		}
		if properties := decodeMap(typed["properties"]); properties != nil {
			for _, property := range properties {
				collapseDeepCodexSchemaObjects(property, depth+1)
			}
		}
		for _, key := range []string{"items", "anyOf", "oneOf", "allOf"} {
			collapseDeepCodexSchemaObjects(typed[key], depth+1)
		}
		if _, isBool := typed["additionalProperties"].(bool); !isBool {
			collapseDeepCodexSchemaObjects(typed["additionalProperties"], depth+1)
		}
	case []interface{}:
		for _, child := range typed {
			collapseDeepCodexSchemaObjects(child, depth)
		}
	}
}

func codexSchemaIsComplex(schema map[string]interface{}) bool {
	for _, key := range []string{"properties", "items", "anyOf", "oneOf", "allOf", "additionalProperties", "$ref"} {
		if _, exists := schema[key]; exists {
			return true
		}
	}
	return false
}

func pruneCodexSchemaCompositions(value interface{}) {
	switch typed := value.(type) {
	case map[string]interface{}:
		for _, key := range []string{"anyOf", "oneOf", "allOf"} {
			if _, exists := typed[key]; exists {
				for existing := range typed {
					delete(typed, existing)
				}
				return
			}
		}
		if properties := decodeMap(typed["properties"]); properties != nil {
			for _, property := range properties {
				pruneCodexSchemaCompositions(property)
			}
		}
		pruneCodexSchemaCompositions(typed["items"])
		if _, isBool := typed["additionalProperties"].(bool); !isBool {
			pruneCodexSchemaCompositions(typed["additionalProperties"])
		}
	case []interface{}:
		for _, child := range typed {
			pruneCodexSchemaCompositions(child)
		}
	}
}

func buildRequiredSet(raw interface{}) map[string]bool {
	result := make(map[string]bool)
	switch typed := raw.(type) {
	case []string:
		for _, name := range typed {
			result[name] = true
		}
	case []interface{}:
		for _, item := range typed {
			if name, ok := item.(string); ok {
				result[name] = true
			}
		}
	}
	return result
}

func makeCodexSchemaNullable(schema map[string]interface{}) {
	if schema == nil {
		return
	}

	if enumValues, ok := schema["enum"].([]interface{}); ok {
		hasNull := false
		for _, value := range enumValues {
			if value == nil {
				hasNull = true
				break
			}
		}
		if !hasNull {
			schema["enum"] = append(enumValues, nil)
		}
	}

	if schemaType, ok := schema["type"]; ok {
		schema["type"] = addNullToSchemaType(schemaType)
		return
	}

	if anyOf := decodeSliceOfMaps(schema["anyOf"]); len(anyOf) > 0 {
		for _, variant := range anyOf {
			if typeContains(variant["type"], "null") {
				return
			}
		}
		schema["anyOf"] = append(anyOf, map[string]interface{}{"type": "null"})
	}
}

func addNullToSchemaType(raw interface{}) interface{} {
	switch typed := raw.(type) {
	case string:
		if typed == "null" {
			return typed
		}
		return []interface{}{typed, "null"}
	case []string:
		out := make([]interface{}, 0, len(typed)+1)
		hasNull := false
		for _, item := range typed {
			out = append(out, item)
			if item == "null" {
				hasNull = true
			}
		}
		if !hasNull {
			out = append(out, "null")
		}
		return out
	case []interface{}:
		hasNull := false
		out := make([]interface{}, 0, len(typed)+1)
		for _, item := range typed {
			out = append(out, item)
			if s, ok := item.(string); ok && s == "null" {
				hasNull = true
			}
		}
		if !hasNull {
			out = append(out, "null")
		}
		return out
	default:
		return raw
	}
}

func typeContains(raw interface{}, target string) bool {
	switch typed := raw.(type) {
	case string:
		return typed == target
	case []string:
		for _, item := range typed {
			if item == target {
				return true
			}
		}
	case []interface{}:
		for _, item := range typed {
			if s, ok := item.(string); ok && s == target {
				return true
			}
		}
	}
	return false
}

func decodeToolsToMaps(raw interface{}) []map[string]interface{} {
	switch typed := raw.(type) {
	case []map[string]interface{}:
		return typed
	case []interface{}:
		out := make([]map[string]interface{}, 0, len(typed))
		for _, item := range typed {
			if m, ok := item.(map[string]interface{}); ok {
				out = append(out, m)
				continue
			}
			if decoded := decodeMap(item); decoded != nil {
				out = append(out, decoded)
			}
		}
		return out
	default:
		decoded := decodeSliceOfMaps(raw)
		if len(decoded) > 0 {
			return decoded
		}
		if single := decodeMap(raw); single != nil {
			return []map[string]interface{}{single}
		}
	}
	return nil
}

func decodeSliceOfMaps(raw interface{}) []map[string]interface{} {
	if raw == nil {
		return nil
	}
	bytes, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out []map[string]interface{}
	if err := json.Unmarshal(bytes, &out); err != nil {
		return nil
	}
	return out
}

func decodeMap(raw interface{}) map[string]interface{} {
	if raw == nil {
		return nil
	}
	if m, ok := raw.(map[string]interface{}); ok {
		return m
	}
	bytes, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out map[string]interface{}
	if err := json.Unmarshal(bytes, &out); err != nil {
		return nil
	}
	return out
}

// ExtractResponse 从响应中提取内容
func (a *CodexAdapter) ExtractResponse(result map[string]interface{}) string {
	if content, ok := result["content"].(string); ok {
		return content
	}
	return ""
}

// ExtractReasoning 从响应中提取推理内容
func (a *CodexAdapter) ExtractReasoning(result map[string]interface{}) string {
	if reasoning, ok := result["reasoning"].(string); ok {
		return reasoning
	}
	return ""
}

// ProcessResponse 统一处理响应
func (a *CodexAdapter) ProcessResponse(result map[string]interface{}) ProcessResult {
	pr := ProcessResult{
		Content:   a.ExtractResponse(result),
		Reasoning: a.ExtractReasoning(result),
	}
	if outputItems := decodeSliceOfMaps(result[codexResponseOutputItemsKey]); len(outputItems) > 0 || strings.TrimSpace(pr.Reasoning) != "" {
		visibility := runtimetypes.ReasoningVisibilitySummary
		if strings.TrimSpace(pr.Reasoning) == "" {
			visibility = runtimetypes.ReasoningVisibilityOpaque
		}
		pr.ReasoningBlock = &runtimetypes.ReasoningBlock{
			Format:     "openai_responses",
			Summary:    strings.TrimSpace(pr.Reasoning),
			Streamable: true,
			Visibility: visibility,
			Metadata:   map[string]interface{}{},
		}
		if len(outputItems) > 0 {
			pr.ReasoningBlock.Metadata["response_output_items"] = outputItems
		}
	}

	if tc, ok := result["tool_calls"].([]map[string]interface{}); ok {
		pr.ToolCalls = tc
		pr.HasToolCalls = len(tc) > 0
	}

	return pr
}

// ExtractStreamContent 从流式响应中提取内容
func (a *CodexAdapter) ExtractStreamContent(result map[string]interface{}) string {
	return a.ExtractResponse(result)
}

// ExtractStreamReasoning 从流式响应中提取推理内容
func (a *CodexAdapter) ExtractStreamReasoning(result map[string]interface{}) string {
	return a.ExtractReasoning(result)
}

// ExtractStreamToolCalls 从流式累积数据中提取 ToolCalls
func (a *CodexAdapter) ExtractStreamToolCalls(streamData map[string]interface{}) []map[string]interface{} {
	if tc, ok := streamData["tool_calls"].([]map[string]interface{}); ok {
		return tc
	}
	return nil
}

// BuildAssistantMessage 构建 assistant 消息
func (a *CodexAdapter) BuildAssistantMessage(content string, toolCalls []map[string]interface{}, reasoning string) map[string]interface{} {
	msg := map[string]interface{}{
		"role":    "assistant",
		"content": content,
	}

	if len(toolCalls) > 0 {
		if normalized := NormalizeToolCalls(toolCalls); len(normalized) > 0 {
			msg["tool_calls"] = normalized
		}
	}

	if reasoning != "" {
		msg["reasoning_content"] = reasoning
	}
	if outputItems := buildCodexResponseOutputItems(content, toolCalls, reasoning); len(outputItems) > 0 {
		msg[codexResponseOutputItemsKey] = outputItems
		if reasoningDetails := buildCodexReasoningDetails(reasoning, outputItems); len(reasoningDetails) > 0 {
			msg[assistantReasoningDetailsKey] = reasoningDetails
		}
	}

	return msg
}

func extractCodexMessageText(msg map[string]interface{}) string {
	if msg == nil {
		return ""
	}
	switch typed := msg["content"].(type) {
	case string:
		return strings.TrimSpace(typed)
	case []interface{}:
		parts := make([]string, 0, len(typed))
		for _, rawPart := range typed {
			part := decodeMap(rawPart)
			if part == nil {
				continue
			}
			text, _ := part["text"].(string)
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			parts = append(parts, text)
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func extractCodexUserInputParts(msg map[string]interface{}) []map[string]interface{} {
	if msg == nil {
		return nil
	}
	switch typed := msg["content"].(type) {
	case []map[string]interface{}:
		return normalizeCodexInputPartsFromMaps(typed)
	case []interface{}:
		return normalizeCodexInputParts(typed)
	default:
		return nil
	}
}

func normalizeCodexInputParts(raw []interface{}) []map[string]interface{} {
	if len(raw) == 0 {
		return nil
	}
	parts := make([]map[string]interface{}, 0, len(raw))
	for _, item := range raw {
		part := decodeMap(item)
		if canonical := normalizeCodexInputPart(part); canonical != nil {
			parts = append(parts, canonical)
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return parts
}

func normalizeCodexInputPartsFromMaps(raw []map[string]interface{}) []map[string]interface{} {
	if len(raw) == 0 {
		return nil
	}
	parts := make([]map[string]interface{}, 0, len(raw))
	for _, part := range raw {
		if canonical := normalizeCodexInputPart(part); canonical != nil {
			parts = append(parts, canonical)
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return parts
}

func normalizeCodexInputPart(part map[string]interface{}) map[string]interface{} {
	if len(part) == 0 {
		return nil
	}
	partType, _ := part["type"].(string)
	switch strings.ToLower(strings.TrimSpace(partType)) {
	case "input_text", "text":
		text, _ := part["text"].(string)
		if strings.TrimSpace(text) == "" {
			return nil
		}
		canonical := map[string]interface{}{
			"type": "input_text",
			"text": text,
		}
		// 官方 input_text part 支持可选 name(多 agent 场景),保留它。
		if name := strings.TrimSpace(asCodexString(part["name"])); name != "" {
			canonical["name"] = name
		}
		return canonical
	case "output_text", "summary_text":
		text, _ := part["text"].(string)
		if strings.TrimSpace(text) == "" {
			return nil
		}
		canonical := map[string]interface{}{
			"type": "output_text",
			"text": text,
		}
		// 官方允许 output_text part 携带 annotations(url_citation /
		// file_citation 等),保留它们以便带引用继续对话。
		if annotations := decodeSliceOfMaps(part["annotations"]); len(annotations) > 0 {
			canonical["annotations"] = annotations
		}
		// 官方 output_text part 支持可选 name(多 agent 场景),保留它。
		if name := strings.TrimSpace(asCodexString(part["name"])); name != "" {
			canonical["name"] = name
		}
		return canonical
	case "input_image", "image_url":
		imageURL, _ := part["image_url"].(string)
		if strings.TrimSpace(imageURL) == "" {
			return nil
		}
		canonical := map[string]interface{}{
			"type":      "input_image",
			"image_url": strings.TrimSpace(imageURL),
		}
		// 官方 Responses input_image 支持 detail: auto/low/high。
		if detail := normalizeCodexImageDetail(part["detail"]); detail != "" {
			canonical["detail"] = detail
		}
		// 官方 input_image part 支持可选 name,保留它。
		if name := strings.TrimSpace(asCodexString(part["name"])); name != "" {
			canonical["name"] = name
		}
		return canonical
	case "input_file":
		// 官方两种形态:
		//   {"type":"input_file","file_id":"file_..."}
		//   {"type":"input_file","filename":"...","file_data":"data:..."}
		fileID := strings.TrimSpace(asCodexString(part["file_id"]))
		filename := strings.TrimSpace(asCodexString(part["filename"]))
		fileData := strings.TrimSpace(asCodexString(part["file_data"]))
		if fileID == "" && filename == "" && fileData == "" {
			return nil
		}
		if fileID != "" && filename == "" && fileData == "" {
			canonical := map[string]interface{}{
				"type":    "input_file",
				"file_id": fileID,
			}
			if name := strings.TrimSpace(asCodexString(part["name"])); name != "" {
				canonical["name"] = name
			}
			return canonical
		}
		if filename == "" || !strings.HasPrefix(fileData, "data:") {
			return nil
		}
		canonical := map[string]interface{}{
			"type":      "input_file",
			"filename":  filename,
			"file_data": fileData,
		}
		if name := strings.TrimSpace(asCodexString(part["name"])); name != "" {
			canonical["name"] = name
		}
		return canonical
	case "input_audio":
		audio := strings.TrimSpace(asCodexString(part["input_audio"]))
		if !strings.HasPrefix(audio, "data:audio/") {
			return nil
		}
		canonical := map[string]interface{}{
			"type":        "input_audio",
			"input_audio": audio,
		}
		if format := strings.ToLower(strings.TrimSpace(asCodexString(part["format"]))); format != "" {
			canonical["format"] = format
		}
		if name := strings.TrimSpace(asCodexString(part["name"])); name != "" {
			canonical["name"] = name
		}
		return canonical
	case "input_video":
		// 官方 Responses input_video 两种形态:
		//   {"type":"input_video","video_url":"https://..."}
		//   {"type":"input_video","filename":"...","file_data":"data:video/..."}
		videoURL := strings.TrimSpace(asCodexString(part["video_url"]))
		filename := strings.TrimSpace(asCodexString(part["filename"]))
		fileData := strings.TrimSpace(asCodexString(part["file_data"]))
		if videoURL != "" && filename == "" && fileData == "" {
			canonical := map[string]interface{}{
				"type":      "input_video",
				"video_url": videoURL,
			}
			if name := strings.TrimSpace(asCodexString(part["name"])); name != "" {
				canonical["name"] = name
			}
			return canonical
		}
		if filename == "" || !strings.HasPrefix(fileData, "data:") {
			return nil
		}
		canonical := map[string]interface{}{
			"type":      "input_video",
			"filename":  filename,
			"file_data": fileData,
		}
		if name := strings.TrimSpace(asCodexString(part["name"])); name != "" {
			canonical["name"] = name
		}
		return canonical
	default:
		return nil
	}
}

// normalizeCodexImageDetail 仅透传官方允许的 detail 取值(auto/low/high),
// 避免非法值导致上游 400。
func normalizeCodexImageDetail(raw interface{}) string {
	detail := strings.ToLower(strings.TrimSpace(asCodexString(raw)))
	switch detail {
	case "auto", "low", "high":
		return detail
	default:
		return ""
	}
}

func buildCodexResponseOutputItems(content string, toolCalls []map[string]interface{}, reasoning string) []map[string]interface{} {
	items := make([]map[string]interface{}, 0, len(toolCalls)+2)
	if reasoning != "" {
		items = append(items, buildCodexReasoningItem(reasoning))
	}
	if content != "" {
		items = append(items, buildCodexAssistantMessageItem(content))
	}
	for _, tc := range toolCalls {
		if item := buildCodexFunctionCallItem(tc); item != nil {
			items = append(items, item)
		}
	}
	if len(items) == 0 {
		return nil
	}
	return items
}

func buildCodexReasoningDetails(reasoning string, outputItems []map[string]interface{}) map[string]interface{} {
	details := map[string]interface{}{
		"format":     "openai_responses",
		"streamable": true,
	}
	if strings.TrimSpace(reasoning) != "" {
		details["summary"] = strings.TrimSpace(reasoning)
		details["visibility"] = "summary"
	} else {
		details["visibility"] = "opaque"
	}
	if len(outputItems) > 0 {
		details["metadata"] = map[string]interface{}{
			"response_output_items": outputItems,
		}
	}
	if len(details) == 0 {
		return nil
	}
	return details
}

func buildCodexReasoningItem(reasoning string) map[string]interface{} {
	item := map[string]interface{}{
		"type": "reasoning",
		"summary": []map[string]interface{}{
			{
				"type": "summary_text",
				"text": reasoning,
			},
		},
	}
	item["id"] = stableCodexReasoningTextID(reasoning)
	return item
}

// stableCodexReasoningTextID derives a deterministic id from the reasoning
// text so rebuilt reasoning items keep a stable wire id across steps.
// The Responses protocol validates the reasoning item id prefix: reasoning
// items use rs_ (tool-call items use fc_/ctc_). Any other prefix is rejected
// by the upstream validator with HTTP 400 ("Invalid 'input[N].id' ...
// Expected an ID that begins with 'rs'"), so the derived id must be rs_.
func stableCodexReasoningTextID(reasoning string) string {
	hasher := fnv.New64a()
	hasher.Write([]byte(reasoning))
	return fmt.Sprintf("rs_%x", hasher.Sum64())
}

// stableCodexCallID derives a deterministic call id from the tool name and
// arguments so tool-call items keep a non-empty wire id even when the upstream
// gateway omits call_id/id (Responses output items require a non-empty id).
// Derived ids are stable across replay of the same call content, so
// function_call_output round-trips keep matching.
func stableCodexCallID(name, arguments string) string {
	hasher := fnv.New64a()
	hasher.Write([]byte(name))
	hasher.Write([]byte{0})
	hasher.Write([]byte(arguments))
	return fmt.Sprintf("call_%x", hasher.Sum64())
}

// codexToolCallItemID derives the Responses input item id for a tool-call
// item. call_id stays the tool call id, so the derived item id is stable across
// replay and keeps call/output pairing.
func codexToolCallItemID(itemType, callID string) string {
	callID = strings.TrimSpace(callID)
	if callID == "" {
		return ""
	}
	prefix := codexToolCallItemIDPrefix(itemType)
	if strings.HasPrefix(callID, prefix) {
		return callID
	}
	if strings.HasPrefix(callID, "call_") {
		return prefix + strings.TrimPrefix(callID, "call_")
	}
	return prefix + callID
}

// Match codex-rs ResponseItem::id_prefix. Only call_id is shared between
// call and output. Gateways requiring legacy IDs adapt them in providercompat.
func codexToolCallItemIDPrefix(itemType string) string {
	switch strings.TrimSpace(itemType) {
	case "function_call_output":
		return "fco_"
	case "custom_tool_call":
		return "ctc_"
	case "custom_tool_call_output":
		return "ctco_"
	default:
		return "fc_"
	}
}

func buildCodexAssistantMessageItem(content string) map[string]interface{} {
	return map[string]interface{}{
		"type": "message",
		"role": "assistant",
		"content": []map[string]interface{}{
			{
				"type": "output_text",
				"text": content,
			},
		},
	}
}

func buildCodexFunctionCallItem(raw map[string]interface{}) map[string]interface{} {
	if raw == nil {
		return nil
	}

	toolType, _ := raw["type"].(string)
	toolType = strings.TrimSpace(toolType)
	if toolType == "" {
		toolType = "function_call"
	}
	callID, _ := raw["call_id"].(string)
	if callID == "" {
		callID, _ = raw["id"].(string)
	}

	name, _ := raw["name"].(string)
	arguments, _ := raw["arguments"].(string)
	input := codexToolCallInputString(raw["input"])

	if fnObj, ok := raw["function"].(map[string]interface{}); ok {
		if name == "" {
			name, _ = fnObj["name"].(string)
		}
		if arguments == "" {
			arguments, _ = fnObj["arguments"].(string)
		}
	}

	if name == "" {
		// 没有名字就无法执行工具,丢弃;缺 call_id 则派生稳定 id 兜底,
		// 避免把上游缺失字段升级为整条工具调用丢失。
		return nil
	}
	if callID == "" {
		callID = stableCodexCallID(name, arguments)
	}

	if toolType == "custom_tool_call" {
		if input == "" {
			input = arguments
		}
		return map[string]interface{}{
			"type":    "custom_tool_call",
			"id":      codexToolCallItemID(toolType, callID),
			"call_id": callID,
			"name":    name,
			"input":   input,
		}
	}

	return map[string]interface{}{
		"type":      "function_call",
		"id":        codexToolCallItemID(toolType, callID),
		"call_id":   callID,
		"name":      name,
		"arguments": arguments,
	}
}

// Only replay the original reasoning ID and encrypted content together.
func isReplayableCodexReasoningItem(item map[string]interface{}) bool {
	if len(item) == 0 {
		return false
	}
	if strings.ToLower(strings.TrimSpace(asCodexString(item["type"]))) != "reasoning" {
		return true
	}
	if strings.TrimSpace(asCodexString(item["encrypted_content"])) == "" {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(asCodexString(item["id"])), "rs_")
}

// Preserve server-issued IDs. Only converted or legacy tool history needs
// deterministic IDs derived from call_id; never rename an opaque reference.
func ensureCodexInputItemID(item map[string]interface{}) map[string]interface{} {
	if len(item) == 0 {
		return item
	}
	itemType := strings.TrimSpace(asCodexString(item["type"]))
	switch itemType {
	case "function_call", "custom_tool_call", "function_call_output", "custom_tool_call_output":
		callID := strings.TrimSpace(asCodexString(item["call_id"]))
		if callID == "" {
			callID = strings.TrimSpace(asCodexString(item["id"]))
		}
		if callID == "" {
			return item
		}
		id := strings.TrimSpace(asCodexString(item["id"]))
		prefix := codexToolCallItemIDPrefix(itemType)
		validID := strings.HasPrefix(id, prefix) && len(id) > len(prefix)
		if validID && item["call_id"] == callID {
			return item
		}
		cloned := cloneInterfaceMap(item)
		cloned["call_id"] = callID
		if !validID {
			cloned["id"] = codexToolCallItemID(itemType, callID)
		}
		return cloned
	case "reasoning":
		id := strings.TrimSpace(asCodexString(item["id"]))
		encrypted := strings.TrimSpace(asCodexString(item["encrypted_content"])) != ""
		if encrypted && strings.HasPrefix(id, "rs_") {
			// Replay the original id/blob pair verbatim; renaming the id breaks
			// the upstream encrypted-content verification.
			return item
		}
		base := item
		if encrypted {
			// No verifiable upstream id: never send the blob under a derived id.
			base = cloneInterfaceMap(item)
			delete(base, "encrypted_content")
		}
		wantID := codexReasoningItemID(base)
		if wantID == "" || strings.TrimSpace(asCodexString(base["id"])) == wantID {
			return base
		}
		cloned := cloneInterfaceMap(base)
		cloned["id"] = wantID
		return cloned
	default:
		return item
	}
}

// codexReasoningItemID derives the Responses input item id for a reasoning
// item. The upstream validates the prefix exactly like fc_/ctc_ for tool-call
// items: reasoning item ids must begin with rs_. Canonicalized or legacy
// history may carry a synthetic "reasoning_<hash>" id (or another non-rs
// value), so the prefix is normalized instead of forwarded verbatim; the
// suffix is preserved to keep the derived id byte-stable across replay steps
// (prompt-cache prefixes stay identical). Items without an id derive one from
// the payload.
func codexReasoningItemID(item map[string]interface{}) string {
	id := strings.TrimSpace(asCodexString(item["id"]))
	if strings.HasPrefix(id, "rs_") {
		return id
	}
	if strings.HasPrefix(id, "reasoning_") {
		return "rs_" + strings.TrimPrefix(id, "reasoning_")
	}
	if id != "" {
		return "rs_" + id
	}
	return stableCodexReasoningItemID(item)
}

// stableCodexReasoningItemID derives a deterministic id from the reasoning
// item payload (summary + encrypted_content) so replayed reasoning items keep
// a stable rs_-prefixed wire id without perturbing prompt-cache prefix
// continuity.
func stableCodexReasoningItemID(item map[string]interface{}) string {
	hasher := fnv.New64a()
	if summary, ok := item["summary"]; ok {
		encoded, _ := json.Marshal(summary)
		hasher.Write(encoded)
	}
	hasher.Write([]byte{0})
	if encrypted, ok := item["encrypted_content"].(string); ok {
		hasher.Write([]byte(encrypted))
	}
	return fmt.Sprintf("rs_%x", hasher.Sum64())
}

// IsCodexModel 判断是否为 Codex 模型
func IsCodexModel(model string) bool {
	model = strings.ToLower(model)
	return strings.Contains(model, "code-") ||
		strings.Contains(model, "codex") ||
		strings.HasPrefix(model, "gpt-5") ||
		strings.Contains(model, "gpt-4.1") ||
		strings.Contains(model, "o1") ||
		strings.Contains(model, "o3")
}
