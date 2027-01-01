package agent

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// ToolResultPayload 是写入 tool_result 前的标准化负载。
type ToolResultPayload struct {
	ToolCallID string
	Content    string
	Metadata   types.Metadata
}

// MessageBuilder 负责构建并修复 tool_use/tool_result 历史。
type MessageBuilder struct {
	history []types.Message
	// identity 是 P1「创建时授予」（session-message-identity-protocol-20261017
	// §3 INV-1）的可选身份源：非 nil 时，本 builder 新追加的消息
	// 在构造处一次性铸 message_id/turn_id，不再依赖 persist 时的 substance 反推。
	// nil 时保持历史行为，不铸造身份。
	identity *BuilderIdentity
	// imageAttachmentTokenLimit bounds the estimated prompt cost of one
	// passthrough image. Zero keeps the legacy unlimited behaviour.
	imageAttachmentTokenLimit int
}

// BuilderIdentity 是一个 run 的身份上下文：turn_id 由 actor 在 run 边界授予，
// 序号在 builder 内单调递增。GrantMessage 把身份写进消息 metadata（已带 id 的
// 消息不覆盖）。
type BuilderIdentity struct {
	TurnID string
	seq    int
}

// NewBuilderIdentity 以 run 边界已知的 turn_id 构造身份源。
func NewBuilderIdentity(turnID string) *BuilderIdentity {
	return &BuilderIdentity{TurnID: strings.TrimSpace(turnID)}
}

// GrantMessage 在创建时授予身份：缺失 message_id 铸 msg_<uuid>；缺失 turn_id
// 盖本 run 的 turn_id。已带 id 的消息保持不变（重放/继承场景）。
func (bi *BuilderIdentity) GrantMessage(message *types.Message) {
	if bi == nil || message == nil {
		return
	}
	bi.seq++
	if types.MessageID(*message) == "" {
		if message.Metadata == nil {
			message.Metadata = types.NewMetadata()
		}
		message.Metadata.Set(types.MetadataKeyMessageID, "msg_"+strings.ReplaceAll(uuid.NewString(), "-", ""))
	}
	if types.TurnID(*message) == "" && bi.TurnID != "" {
		if message.Metadata == nil {
			message.Metadata = types.NewMetadata()
		}
		message.Metadata.Set(types.MetadataKeyTurnID, bi.TurnID)
	}
}

// NewMessageBuilder 创建一个新的 message builder。
func NewMessageBuilder(history []types.Message) *MessageBuilder {
	return NewMessageBuilderWithIdentity(history, nil)
}

// NewMessageBuilderWithIdentity 创建带身份源的 builder（INV-1 接线点）：run 起
// 点传入 NewBuilderIdentity(turnID)，本 run 新建的消息即获得创建时授予的身份。
func NewMessageBuilderWithIdentity(history []types.Message, identity *BuilderIdentity) *MessageBuilder {
	builder := &MessageBuilder{
		history:  make([]types.Message, 0, len(history)),
		identity: identity,
	}
	for _, message := range history {
		builder.history = append(builder.history, *message.Clone())
	}
	return builder
}

// WithImageAttachmentTokenLimit bounds the estimated prompt cost of one
// passthrough image attached by AppendToolResults. Non-positive disables it.
func (b *MessageBuilder) WithImageAttachmentTokenLimit(limit int) *MessageBuilder {
	if b == nil {
		return b
	}
	b.imageAttachmentTokenLimit = limit
	return b
}

// Messages 返回已构建的消息历史。
func (b *MessageBuilder) Messages() []types.Message {
	messages := make([]types.Message, len(b.history))
	for index := range b.history {
		messages[index] = *b.history[index].Clone()
	}
	return messages
}

// Add 在副本上授予身份，避免把 durable 的 id 写回共享的 prompt 元数据。
func (b *MessageBuilder) Add(message types.Message) {
	cloned := message.Clone()
	b.identity.GrantMessage(cloned)
	b.history = append(b.history, *cloned)
}

// AppendAssistantAction 追加 assistant 消息，并修复缺失的 tool ids。
func (b *MessageBuilder) AppendAssistantAction(content string, toolCalls []types.ToolCall, reasoning *types.ReasoningBlock, metadata types.Metadata) []types.ToolCall {
	return b.appendAssistantMessage(content, toolCalls, reasoning, metadata).ToolCalls
}

// 返回已授予身份的同一行，供请求视图通过 Add 克隆。重新构造会让本轮
// 续请求缺失 message_id，直到下轮重载持久历史才能识别这条助手消息。
func (b *MessageBuilder) appendAssistantMessage(content string, toolCalls []types.ToolCall, reasoning *types.ReasoningBlock, metadata types.Metadata) types.Message {
	assistant := types.NewAssistantMessage(content)
	assistant.ToolCalls = normalizeToolCalls(toolCalls)
	if len(metadata) > 0 {
		assistant.Metadata = metadata.Clone()
	}
	if reasoning != nil {
		types.SetReasoningBlock(assistant.Metadata, reasoning)
	}
	// P1 INV-1：创建时授予身份（identity 为 nil 时保持历史行为）。
	b.identity.GrantMessage(assistant)
	b.history = append(b.history, *assistant)
	return *assistant
}

// AppendToolResults 追加一组 tool_result，并自动补齐缺失结果。
func (b *MessageBuilder) AppendToolResults(toolCalls []types.ToolCall, results []ToolResultPayload) {
	normalizedCalls := normalizeToolCalls(toolCalls)
	normalizedResults := alignToolResults(normalizedCalls, results)

	for _, result := range normalizedResults {
		message := types.NewToolMessage(result.ToolCallID, result.Content)
		if len(result.Metadata) > 0 {
			message.Metadata = result.Metadata.Clone()
		}
		// P1 INV-1：创建时授予身份（identity 为 nil 时保持历史行为）。
		b.identity.GrantMessage(message)
		b.history = append(b.history, *message)
	}
	// 工具结果里的图片直通附件必须在整批 tool_result 之后注入 user 消息：
	// provider 协议只在 user 角色渲染 image block。
	b.appendImagePassthroughMessages(normalizedResults)
}

func normalizeToolCalls(toolCalls []types.ToolCall) []types.ToolCall {
	if len(toolCalls) == 0 {
		return nil
	}

	normalized := make([]types.ToolCall, len(toolCalls))
	for index, toolCall := range toolCalls {
		normalized[index] = toolCall
		if strings.TrimSpace(normalized[index].ID) == "" {
			normalized[index].ID = types.DeterministicToolCallID("toolcall_", index, normalized[index].Name, normalized[index].Args)
		}
		if normalized[index].Args == nil {
			normalized[index].Args = map[string]interface{}{}
		}
	}

	return normalized
}

func alignToolResults(toolCalls []types.ToolCall, results []ToolResultPayload) []ToolResultPayload {
	if len(toolCalls) == 0 && len(results) == 0 {
		return nil
	}

	normalized := make([]ToolResultPayload, 0, len(toolCalls))
	used := make([]bool, len(results))
	byID := make(map[string]int, len(results))

	for index, result := range results {
		if strings.TrimSpace(result.ToolCallID) == "" {
			continue
		}
		byID[result.ToolCallID] = index
	}

	for index, toolCall := range toolCalls {
		if resultIndex, ok := byID[toolCall.ID]; ok {
			used[resultIndex] = true
			normalized = append(normalized, normalizeToolResult(toolCall.ID, results[resultIndex]))
			continue
		}

		for candidateIndex := range results {
			if used[candidateIndex] {
				continue
			}
			used[candidateIndex] = true
			normalized = append(normalized, normalizeToolResult(toolCall.ID, results[candidateIndex]))
			goto matched
		}

		normalized = append(normalized, ToolResultPayload{
			ToolCallID: toolCall.ID,
			Content:    fmt.Sprintf("Tool execution failed: missing tool_result for call %s", toolCall.ID),
			Metadata: types.Metadata{
				"auto_repaired": true,
				"missing":       true,
				"tool_name":     toolCall.Name,
				"tool_index":    index,
			},
		})
	matched:
	}

	return normalized
}

func normalizeToolResult(toolCallID string, result ToolResultPayload) ToolResultPayload {
	normalized := ToolResultPayload{
		ToolCallID: toolCallID,
		Content:    strings.TrimSpace(result.Content),
		Metadata:   result.Metadata.Clone(),
	}
	if !utf8.ValidString(normalized.Content) {
		normalized.Content = string([]rune(normalized.Content))
	}
	if normalized.Metadata == nil {
		normalized.Metadata = types.NewMetadata()
	}
	if normalized.Content == "" {
		normalized.Content = fmt.Sprintf("Tool execution finished with no inline result for call %s", toolCallID)
		normalized.Metadata["auto_repaired"] = true
		normalized.Metadata["empty"] = true
	}
	return normalized
}
