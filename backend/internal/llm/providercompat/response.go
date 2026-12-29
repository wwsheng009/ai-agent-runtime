package providercompat

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	llmadapter "github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const assistantReasoningDetailsKey = "reasoning_details"
const NativeReplayScopeKey = "native_replay_scope"

// streamScannerBufPool 复用 NormalizeStreamReadCloser 内 SSE 扫描的起始缓冲。
//
// 该 goroutine 每个流式响应启动一次，原实现 make([]byte, 0, 1024*1024) 让每次
// 都按最坏情况付 1MB 分配，而 bufio.Scanner 只在遇到超长行时才 grow 到上限。
// 池化后常态分配降为 0；只回收未 grow 过头的缓冲，避免池长期钉住大块内存。
var streamScannerBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, 0, streamScannerStartBytes)
		return &buf
	},
}

const (
	streamScannerStartBytes   = 64 * 1024
	streamScannerMaxBytes     = 20 * 1024 * 1024
	maxPooledStreamScannerBuf = 1024 * 1024
)

func acquireStreamScannerBuf() *[]byte {
	return streamScannerBufPool.Get().(*[]byte)
}

func releaseStreamScannerBuf(buf *[]byte) {
	if buf == nil || cap(*buf) > maxPooledStreamScannerBuf {
		return
	}
	*buf = (*buf)[:0]
	streamScannerBufPool.Put(buf)
}

// NormalizeProcessResult applies provider-specific fixes to a protocol-parsed
// process result.
func (c Chain) NormalizeProcessResult(result *llmadapter.ProcessResult) *llmadapter.ProcessResult {
	if result == nil {
		return nil
	}
	for _, adapter := range c.adapters {
		adapter.NormalizeProcessResult(c.ctx, result)
	}
	if block := result.ReasoningBlock; block != nil && c.ctx.ReplayScope != "" {
		switch block.Format {
		case "openai_responses", "anthropic_thinking", "gemini_thought":
			if block.Metadata == nil {
				block.Metadata = make(map[string]any)
			}
			block.Metadata[NativeReplayScopeKey] = c.ctx.ReplayScope
		}
	}
	return result
}

func (c Chain) normalizeStreamAdapterChunk(chunk map[string]interface{}) map[string]interface{} {
	for _, adapter := range c.adapters {
		if normalized, ok := adapter.NormalizeStreamChunk(c.ctx, chunk); ok {
			chunk = normalized
		}
	}
	return chunk
}

// NormalizeStreamChunks applies provider-specific fixes to one streaming JSON
// chunk before the protocol adapter accumulates it. Configured response
// markers are stripped first, then inline reasoning blocks may split one input
// chunk into multiple ordered output chunks (for example <thinking>...</thinking>
// followed by content, or a buffered unclosed block committed by tool_calls).
func (c Chain) NormalizeStreamChunks(chunk map[string]interface{}) []map[string]interface{} {
	chunk = stripStreamChunkMarkers(c.ctx.ResponseMarkers, chunk)
	chunks := []map[string]interface{}{chunk}
	if c.inlineReasoning != nil {
		chunks = c.inlineReasoning.NormalizeChunk(chunk)
	}
	for index, item := range chunks {
		chunks[index] = c.normalizeStreamAdapterChunk(item)
	}
	return chunks
}

// FlushStreamChunks emits any inline-reasoning buffers still pending at end of
// stream (for example an unclosed <thinking> block under the tool_calls policy).
func (c Chain) FlushStreamChunks() []map[string]interface{} {
	if c.inlineReasoning == nil {
		return nil
	}
	chunks := c.inlineReasoning.FlushChunks()
	for index, item := range chunks {
		chunks[index] = c.normalizeStreamAdapterChunk(item)
	}
	return chunks
}

// NormalizeStreamChunk is the single-chunk compatibility form. When inline
// reasoning is enabled it treats the chunk as a complete standalone unit (used
// by legacy per-chunk pipelines); the SSE stream wrapper uses
// NormalizeStreamChunks so state is preserved across chunks.
func (c Chain) NormalizeStreamChunk(chunk map[string]interface{}) map[string]interface{} {
	if c.inlineReasoning == nil {
		chunk = stripStreamChunkMarkers(c.ctx.ResponseMarkers, chunk)
		return c.normalizeStreamAdapterChunk(chunk)
	}
	chunks := c.NormalizeStreamChunks(chunk)
	chunks = append(chunks, c.FlushStreamChunks()...)
	if len(chunks) == 0 {
		return clearInlineStreamContent(stripStreamChunkMarkers(c.ctx.ResponseMarkers, chunk))
	}
	if len(chunks) == 1 {
		return chunks[0]
	}
	return mergeInlineStreamChunks(chunks)
}

func clearInlineStreamContent(chunk map[string]interface{}) map[string]interface{} {
	if len(chunk) == 0 {
		return chunk
	}
	out := make(map[string]interface{}, len(chunk))
	for key, value := range chunk {
		if key != "choices" {
			out[key] = value
		}
	}
	choices, _ := chunk["choices"].([]interface{})
	cleared := make([]interface{}, 0, len(choices))
	for _, rawChoice := range choices {
		choice, ok := rawChoice.(map[string]interface{})
		if !ok {
			cleared = append(cleared, rawChoice)
			continue
		}
		clonedChoice := make(map[string]interface{}, len(choice))
		for key, value := range choice {
			if key == "delta" {
				continue
			}
			clonedChoice[key] = value
		}
		delta, _ := choice["delta"].(map[string]interface{})
		clonedDelta := make(map[string]interface{}, len(delta))
		for key, value := range delta {
			if key == "content" || key == "reasoning_content" || key == "reasoning" {
				continue
			}
			clonedDelta[key] = value
		}
		if _, hadContent := delta["content"]; hadContent {
			clonedDelta["content"] = ""
		}
		clonedChoice["delta"] = clonedDelta
		cleared = append(cleared, clonedChoice)
	}
	out["choices"] = cleared
	return out
}

func mergeInlineStreamChunks(chunks []map[string]interface{}) map[string]interface{} {
	if len(chunks) == 0 {
		return nil
	}
	last := chunks[len(chunks)-1]
	out := make(map[string]interface{}, len(last))
	for key, value := range last {
		if key != "choices" {
			out[key] = value
		}
	}
	lastChoices, _ := last["choices"].([]interface{})
	if len(lastChoices) == 0 {
		out["choices"] = []interface{}{}
		return out
	}
	lastChoice, _ := lastChoices[0].(map[string]interface{})
	mergedChoice := make(map[string]interface{}, len(lastChoice))
	for key, value := range lastChoice {
		if key != "delta" {
			mergedChoice[key] = value
		}
	}
	lastDelta, _ := lastChoice["delta"].(map[string]interface{})
	mergedDelta := make(map[string]interface{}, len(lastDelta)+2)
	for key, value := range lastDelta {
		if key == "content" || key == "reasoning_content" || key == "reasoning" {
			continue
		}
		mergedDelta[key] = value
	}
	var contentBuilder, reasoningBuilder strings.Builder
	for _, chunk := range chunks {
		choices, _ := chunk["choices"].([]interface{})
		if len(choices) == 0 {
			continue
		}
		choice, _ := choices[0].(map[string]interface{})
		delta, _ := choice["delta"].(map[string]interface{})
		if text, ok := delta["content"].(string); ok {
			contentBuilder.WriteString(text)
		}
		if text, ok := delta["reasoning_content"].(string); ok {
			reasoningBuilder.WriteString(text)
		}
	}
	if contentBuilder.Len() > 0 {
		mergedDelta["content"] = contentBuilder.String()
	}
	if reasoningBuilder.Len() > 0 {
		mergedDelta["reasoning_content"] = reasoningBuilder.String()
	}
	mergedChoice["delta"] = mergedDelta
	out["choices"] = []interface{}{mergedChoice}
	return out
}

// stripStreamChunkMarkers removes configured literal markers from the delta
// content, reasoning_content and reasoning fields of every choice in an
// OpenAI-style streaming chunk. The chunk is returned unchanged when markers
// is empty or nothing matched. In-place mutation is safe: the chunk was
// freshly decoded from a single SSE data line and is not shared.
func stripStreamChunkMarkers(markers []string, chunk map[string]interface{}) map[string]interface{} {
	if len(markers) == 0 || len(chunk) == 0 {
		return chunk
	}
	choices, ok := chunk["choices"].([]interface{})
	if !ok || len(choices) == 0 {
		return chunk
	}
	for _, rawChoice := range choices {
		choice, ok := rawChoice.(map[string]interface{})
		if !ok {
			continue
		}
		delta, ok := choice["delta"].(map[string]interface{})
		if !ok {
			continue
		}
		for _, key := range []string{"content", "reasoning_content", "reasoning"} {
			value, ok := delta[key].(string)
			if !ok {
				continue
			}
			if cleaned := agentconfig.StripMarkers(value, markers); cleaned != value {
				delta[key] = cleaned
			}
		}
	}
	return chunk
}

// NormalizeProcessResult applies provider-specific process result fixes.
func NormalizeProcessResult(ctx Context, result *llmadapter.ProcessResult) *llmadapter.ProcessResult {
	return NewChain(ctx).NormalizeProcessResult(result)
}

// NormalizeStreamChunk applies provider-specific streaming chunk fixes.
func NormalizeStreamChunk(ctx Context, chunk map[string]interface{}) map[string]interface{} {
	return NewChain(ctx).NormalizeStreamChunk(chunk)
}

// NormalizeStreamReader wraps an SSE stream and normalizes each data JSON chunk
// as it is read. Non-SSE lines and non-JSON data payloads pass through.
func NormalizeStreamReader(ctx Context, reader io.Reader) io.Reader {
	return NormalizeStreamReadCloser(ctx, reader)
}

// NormalizeStreamReadCloser is the lifecycle-aware form of
// NormalizeStreamReader. Closing the returned reader unblocks a normalizer
// goroutine that is waiting to write into its pipe and closes the source when
// the source exposes an io.Closer.
func NormalizeStreamReadCloser(ctx Context, reader io.Reader) io.ReadCloser {
	if reader == nil {
		return nil
	}
	chain := NewChain(ctx)
	if len(chain.adapters) == 0 && chain.inlineReasoning == nil {
		return &passthroughReadCloser{Reader: reader, source: closerFor(reader)}
	}

	pipeReader, pipeWriter := io.Pipe()
	result := &normalizedStreamReadCloser{PipeReader: pipeReader, source: closerFor(reader)}
	go func() {
		scanner := bufio.NewScanner(reader)
		// 与 internal/llm/adapter 的 SSE 扫描同理：起始缓冲按最坏情况
		// 预分配 1MB 会在每个流式响应上白付一次分配（Scanner 只在遇到超长
		// 行时才 grow）。这里池化 64KB 起始缓冲。
		buf := acquireStreamScannerBuf()
		scanner.Buffer(*buf, streamScannerMaxBytes)
		defer releaseStreamScannerBuf(buf)
		// P1-6：SSE 允许一个事件用多行 data:（以空行分隔事件，多行按规范用
		// \n 拼接）。逐行归一化在多行事件上必然失效——每一行都不是完整 JSON，
		// 兼容转换被跳过，原生对象参数随后在聚合层被丢弃成 {}。这里按「事件」
		// 缓冲 data 行，只有确认整个事件后（空行/非 data 行/EOF）才尝试解析与
		// 归一化，并把结果重新按单行 data: 发出，事件边界不变。
		var dataLines []string
		flushData := func() error {
			if len(dataLines) == 0 {
				return nil
			}
			// 首选：按 SSE 规范把同一事件的多行 data 用 \n 拼接后整体解析
			// （多行 JSON / 被拆开的事件）。失败且确实有多行时，退回逐行解析
			// ——部分中转省略空行分隔，多行其实是多个独立单行事件。
			var output []string
			if joined, ok := normalizeSSEDataPayload(&chain, strings.Join(dataLines, "\n")); ok {
				output = joined
			} else if len(dataLines) == 1 && strings.TrimSpace(dataLines[0]) == "[DONE]" {
				output = append(output, encodeStreamChunks(chain.FlushStreamChunks())...)
				output = append(output, dataLines[0])
			} else if len(dataLines) > 1 {
				output = make([]string, 0, len(dataLines))
				for _, data := range dataLines {
					if strings.TrimSpace(data) == "[DONE]" {
						output = append(output, encodeStreamChunks(chain.FlushStreamChunks())...)
						output = append(output, data)
						continue
					}
					if normalized, ok := normalizeSSEDataPayload(&chain, data); ok {
						output = append(output, normalized...)
					} else {
						output = append(output, data)
					}
				}
			} else {
				output = dataLines
			}
			for index, data := range output {
				if _, err := fmt.Fprintln(pipeWriter, "data: "+data); err != nil {
					return err
				}
				if index < len(output)-1 {
					if _, err := fmt.Fprintln(pipeWriter); err != nil {
						return err
					}
				}
			}
			dataLines = dataLines[:0]
			return nil
		}
		for scanner.Scan() {
			line := scanner.Text()
			if data, ok := strings.CutPrefix(line, "data:"); ok {
				dataLines = append(dataLines, strings.TrimSpace(data))
				continue
			}
			// 事件边界或其它 SSE 行（event:/id:/注释/空行）：先冲刷挂起的 data 行。
			if err := flushData(); err != nil {
				_ = pipeWriter.CloseWithError(err)
				return
			}
			if _, err := fmt.Fprintln(pipeWriter, line); err != nil {
				_ = pipeWriter.CloseWithError(err)
				return
			}
		}
		if err := flushData(); err != nil {
			_ = pipeWriter.CloseWithError(err)
			return
		}
		if extra := encodeStreamChunks(chain.FlushStreamChunks()); len(extra) > 0 {
			// Ensure pending deferred reasoning is still emitted for streams that
			// end without an explicit [DONE] or finish_reason chunk.
			if _, err := fmt.Fprintln(pipeWriter); err != nil {
				_ = pipeWriter.CloseWithError(err)
				return
			}
			for _, data := range extra {
				if _, err := fmt.Fprintln(pipeWriter, "data: "+data); err != nil {
					_ = pipeWriter.CloseWithError(err)
					return
				}
				if _, err := fmt.Fprintln(pipeWriter); err != nil {
					_ = pipeWriter.CloseWithError(err)
					return
				}
			}
		}
		if err := scanner.Err(); err != nil {
			_ = pipeWriter.CloseWithError(err)
			return
		}
		_ = pipeWriter.Close()
	}()
	return result
}

func encodeStreamChunks(chunks []map[string]interface{}) []string {
	if len(chunks) == 0 {
		return nil
	}
	out := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		payload, err := json.Marshal(chunk)
		if err != nil {
			continue
		}
		out = append(out, string(payload))
	}
	return out
}

// normalizeSSEDataPayload 把一段 SSE data 载荷（已按事件拼接）解析为 JSON 对象
// 并做兼容转换；不是 JSON 对象（含 [DONE]/空载荷）时返回 ok=false，调用方按原样
// 透传，保证非 JSON 事件与未知事件不被改写。一个输入事件可能产出多个有序
// JSON 载荷（内联思考块分流时按段拆分）。
func normalizeSSEDataPayload(chain *Chain, raw string) ([]string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[DONE]" {
		return nil, false
	}
	var chunk map[string]interface{}
	if err := json.Unmarshal([]byte(trimmed), &chunk); err != nil {
		return nil, false
	}
	normalized := chain.NormalizeStreamChunks(chunk)
	out := make([]string, 0, len(normalized))
	for _, item := range normalized {
		payload, err := json.Marshal(item)
		if err != nil {
			return nil, false
		}
		out = append(out, string(payload))
	}
	return out, true
}

type passthroughReadCloser struct {
	io.Reader
	source io.Closer
	once   sync.Once
	err    error
}

func (r *passthroughReadCloser) Close() error {
	if r == nil {
		return nil
	}
	r.once.Do(func() {
		if r.source != nil {
			r.err = r.source.Close()
		}
	})
	return r.err
}

type normalizedStreamReadCloser struct {
	*io.PipeReader
	source io.Closer
	once   sync.Once
	err    error
}

func (r *normalizedStreamReadCloser) Close() error {
	if r == nil {
		return nil
	}
	r.once.Do(func() {
		pipeErr := r.PipeReader.Close()
		if r.source != nil {
			r.err = r.source.Close()
		}
		if r.err == nil {
			r.err = pipeErr
		}
	})
	return r.err
}

func closerFor(reader io.Reader) io.Closer {
	closer, _ := reader.(io.Closer)
	return closer
}

func processResultFromAssistantMessage(message map[string]interface{}) (*llmadapter.ProcessResult, bool) {
	if len(message) == 0 {
		return nil, false
	}
	result := &llmadapter.ProcessResult{}
	if content, ok := message["content"].(string); ok {
		result.Content = content
	}
	if reasoning, ok := message["reasoning_content"].(string); ok {
		result.Reasoning = reasoning
		result.ReasoningPresent = true
	} else if reasoning, ok := message["reasoning"].(string); ok {
		result.Reasoning = reasoning
		result.ReasoningPresent = true
	}
	if block := types.ReasoningBlockFromMap(message[assistantReasoningDetailsKey]); block != nil {
		result.ReasoningBlock = block
	}
	if toolCalls := decodeSliceOfMaps(message["tool_calls"]); len(toolCalls) > 0 {
		result.ToolCalls = toolCalls
		result.HasToolCalls = true
	}
	return result, true
}

func assistantMessageFromProcessResult(message map[string]interface{}, result *llmadapter.ProcessResult) map[string]interface{} {
	if result == nil {
		return message
	}
	normalized := cloneMapStringAny(message)
	normalized["content"] = result.Content
	if result.HasToolCalls || len(result.ToolCalls) > 0 {
		normalized["tool_calls"] = result.ToolCalls
	}
	if result.ReasoningPresent {
		normalized["reasoning_content"] = result.Reasoning
	}
	if result.ReasoningBlock != nil {
		normalized[assistantReasoningDetailsKey] = result.ReasoningBlock.ToMap()
	}
	return normalized
}

func decodeSliceOfMaps(value interface{}) []map[string]interface{} {
	switch typed := value.(type) {
	case []map[string]interface{}:
		return typed
	case []interface{}:
		result := make([]map[string]interface{}, 0, len(typed))
		for _, item := range typed {
			if mapped, ok := item.(map[string]interface{}); ok {
				result = append(result, mapped)
			}
		}
		return result
	default:
		return nil
	}
}
