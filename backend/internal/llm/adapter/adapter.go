package adapter

import (
	"io"
	"time"

	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
	anthropictypes "github.com/wwsheng009/ai-agent-runtime/internal/types/anthropic"
)

// RequestConfig 请求配置
type RequestConfig struct {
	ProjectionError        error                 `json:"-"`
	Identity               CodexIdentityMetadata `json:"-"`
	UseResponsesLite       bool                  `json:"-"`
	CodexCLIProfile        bool                  `json:"-"`
	StripCodexInternal     bool                  `json:"-"`
	Model                  string
	Messages               []map[string]interface{} // 支持复杂消息格式（Function Call 等）
	Stream                 bool
	MaxTokens              int
	ReasoningEffort        string
	ReasoningEffortBudgets map[string]int
	ReasoningModel         bool
	Thinking               *anthropictypes.Thinking
	Temperature            float64
	Timeout                time.Duration
	Functions              interface{} // Function Call 配置（tools, tools 等）
	ToolChoice             interface{} // Anthropic: {"type":"auto"}, OpenAI: "auto"/"required"/etc.
	StopSequences          []string
	Metadata               map[string]interface{}
}

// AdapterConfig 适配器配置
type AdapterConfig struct {
	UseResponsesLite bool                   `json:"-"`
	Identity         CodexIdentityMetadata  `json:"-"`
	Type             string                 // provider 类型
	APIKey           string                 // API key
	Timeout          time.Duration          // 请求超时
	Model            string                 // 最终发送到上游的模型
	RequestBody      map[string]interface{} // 已构建的请求体，用于 header 派生逻辑
	Headers          map[string]string      // 调用方附加的自定义 headers
}

// StreamCallbacks 统一流式增量回调。
type StreamCallbacks struct {
	OnText      func(string)
	OnReasoning func(string)
	OnImage     func(map[string]interface{})
	// OnToolCall 在模型开始流式输出工具调用参数时触发（首个参数增量/条目到达）。
	// 只承载"模型已开始产出"的时序信号（首字时间打点），内容仍由适配器累积在
	// 最终消息里；纯 tool-call 轮次没有文本/思考增量，缺了它首字时间就没法观测。
	OnToolCall func()
	// CodexRecovery belongs to one sampling loop, never to the shared adapter.
	CodexRecovery *CodexRecovery
}

// EmitText 发出正文增量。
func (c StreamCallbacks) EmitText(text string) {
	if text == "" || c.OnText == nil {
		return
	}
	c.OnText(text)
}

// EmitReasoning 发出 reasoning 增量。
func (c StreamCallbacks) EmitReasoning(reasoning string) {
	if reasoning == "" || c.OnReasoning == nil {
		return
	}
	c.OnReasoning(reasoning)
}

// EmitImage 发出图片进度或结果元数据。
func (c StreamCallbacks) EmitImage(metadata map[string]interface{}) {
	if c.OnImage == nil {
		return
	}
	c.OnImage(metadata)
}

// EmitToolCall 发出工具调用开始（参数增量）信号。
func (c StreamCallbacks) EmitToolCall() {
	if c.OnToolCall == nil {
		return
	}
	c.OnToolCall()
}

// ProtocolAdapter 协议适配器接口
type ProtocolAdapter interface {
	// Name 返回适配器名称
	Name() string

	// BuildRequest 构建请求体
	BuildRequest(config RequestConfig) map[string]interface{}

	// BuildHeaders 构建请求头
	BuildHeaders(adapterConfig AdapterConfig) map[string]string

	// ExtractResponse 从响应中提取内容
	ExtractResponse(result map[string]interface{}) string

	// ExtractReasoning 从响应中提取推理内容（thinking）
	ExtractReasoning(result map[string]interface{}) string

	// ExtractStreamContent 从流式响应中提取内容
	ExtractStreamContent(result map[string]interface{}) string

	// ExtractStreamReasoning 从流式响应中提取推理内容（推理模型）
	ExtractStreamReasoning(result map[string]interface{}) string

	// BuildAssistantMessage 构建 assistant 消息（用于添加到对话历史）
	// content: 文本内容
	// toolCalls: ToolCalls 数据（从响应中提取的原始格式）
	// reasoning: 推理内容
	BuildAssistantMessage(content string, toolCalls []map[string]interface{}, reasoning string) map[string]interface{}

	// HandleResponse 处理完整响应（流式或非流式）
	// isStream: 是否为流式请求
	// respBody: 响应体
	// callbacks: 流式模式下实时返回正文与 reasoning 增量
	// 返回: assistant 消息（可直接添加到 messages），包含 role, content, tool_calls, reasoning_content 等
	HandleResponse(isStream bool, respBody io.Reader, callbacks StreamCallbacks) (map[string]interface{}, error)

	// ProcessResponse 统一处理响应，提取 reasoning、content 和 tool_calls
	ProcessResponse(result map[string]interface{}) ProcessResult

	// IsReasoningModel 判断是否为推理模型
	IsReasoningModel(model string) bool

	// GetAPIPath 获取默认 API 路径
	GetAPIPath() string
}

// ProcessResult 响应处理结果
type ProcessResult struct {
	Reasoning        string                       // 推理/thinking 内容
	ReasoningPresent bool                         // 是否显式返回了 reasoning 字段（允许空字符串）
	ReasoningBlock   *runtimetypes.ReasoningBlock // 统一 reasoning 抽象
	Refusal          string                       // provider 返回的结构化拒绝文本
	Content          string                       // 普通内容
	HasToolCalls     bool                         // 是否包含 Function Call
	ToolCalls        []map[string]interface{}     // Function Call 原始数据
}
