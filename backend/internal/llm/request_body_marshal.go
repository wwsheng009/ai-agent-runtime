package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// requestBodyStablePrefixKeys 是上游请求体里「内容主体」字段的稳定前缀序。
//
// prompt caching 以请求序列化后的 token 前缀为键：同一次调用内的重试只要
// 改动了前缀区的字节，provider 就无法复用上一次 attempt（乃至上一轮请求）
// 已写入的缓存前缀。max_tokens / max_output_tokens 会随「退化回复扩容 /
// provider 上限回收」在 attempt 之间变化，不能排在内容主体之前——
// encoding/json 对 map 按字典序输出时它们恰好排在内容键前面，重试加宽/收窄
// 会直接改写请求体头部，整段前缀失配
// （session_20261028063206_ZW5KbyLq seq4→7/7→8 抓包）。
//
// 前缀区覆盖四个协议适配器的内容键：
//   - openai:    messages, tools
//   - anthropic: messages, system, tools
//   - gemini:    contents, systemInstruction, tools
//   - codex:     另见 codexRequestPrefixKeys，路由字段优先
//
// 这些字段在一次会话内只追加不改写；其余字段（含易变的预算参数与
// prompt_cache_key 等标量）随后按字典序输出，不落在可复用的缓存前缀内。
var requestBodyStablePrefixKeys = []string{
	"messages",
	"input",
	"contents",
	"system",
	"systemInstruction",
	"instructions",
	"tools",
	"functions",
}

// Match codex-rs ResponsesApiRequest: gateways can route before reading input.
// Keep compatible extensions (instructions, max_output_tokens, etc.) rather
// than round-tripping through a fixed schema that would discard them.
var codexRequestPrefixKeys = []string{
	"type", // WebSocket response.create envelope
	"model", "stream", "service_tier", "previous_response_id", "input", "instructions", "tools",
	"tool_choice", "parallel_tool_calls", "reasoning", "store", "stream_options",
	"include", "prompt_cache_key", "prompt_cache_options", "text", "generate", "client_metadata",
	"access_programs", "request_country",
}

// MarshalProtocolRequestBody selects the wire order by destination protocol,
// never by model name or the presence of an extension named "input".
func MarshalProtocolRequestBody(protocol string, body map[string]interface{}) ([]byte, error) {
	return marshalProtocolRequestBody(context.Background(), protocol, body)
}

func marshalProtocolRequestBody(ctx context.Context, protocol string, body map[string]interface{}) ([]byte, error) {
	prefix := requestBodyStablePrefixKeys
	if strings.EqualFold(strings.TrimSpace(protocol), "codex") {
		prefix = codexRequestPrefixKeys
	}
	var observe func([]string)
	var memory *ProjectMemoryAttempt
	var observePrefix func(RequestPrefix)
	if ctx != nil {
		observe, _ = ctx.Value(serializedToolsKey{}).(func([]string))
		memory, _ = ctx.Value(projectMemoryKey{}).(*ProjectMemoryAttempt)
		observePrefix, _ = ctx.Value(requestPrefixKey{}).(func(RequestPrefix))
	}
	if observePrefix != nil && strings.EqualFold(strings.TrimSpace(protocol), "codex") {
		record := observePrefix
		observePrefix = func(snapshot RequestPrefix) {
			if snapshot.field == "input" && len(snapshot.items) > 0 {
				snapshot.Codex = measureCodexInput(body["input"], len(snapshot.items))
			}
			record(snapshot)
		}
	}
	return marshalOrderedRequestBody(body, prefix, observe, memory, observePrefix)
}

// MarshalProviderRequestBody retains the content-first order for generic callers.
func MarshalProviderRequestBody(body map[string]interface{}) ([]byte, error) {
	return marshalOrderedRequestBody(body, requestBodyStablePrefixKeys, nil, nil, nil)
}

func marshalOrderedRequestBody(body map[string]interface{}, prefixKeys []string, observe func([]string), memory *ProjectMemoryAttempt, observePrefix func(RequestPrefix)) ([]byte, error) {
	if body == nil {
		return json.Marshal(body)
	}

	ordered := make([]string, 0, len(body))
	seen := make(map[string]bool, len(body))
	for _, key := range prefixKeys {
		if _, ok := body[key]; !ok || seen[key] {
			continue
		}
		seen[key] = true
		ordered = append(ordered, key)
	}
	rest := make([]string, 0, len(body)-len(ordered))
	for key := range body {
		if !seen[key] {
			rest = append(rest, key)
		}
	}
	sort.Strings(rest)
	ordered = append(ordered, rest...)

	var buf bytes.Buffer
	buf.WriteByte('{')
	encoder := json.NewEncoder(&buf)
	// Keep offsets, not slices: later writes can reallocate the buffer. Never
	// rescan or decode the (potentially multi-MB) history for tool diagnostics.
	var toolsStart, toolsEnd int
	var messagesStart, messagesEnd int
	var prefix RequestPrefix
	for i, key := range ordered {
		if i > 0 {
			buf.WriteByte(',')
		}
		encodedKey, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		buf.Write(encodedKey)
		buf.WriteByte(':')
		start := buf.Len()
		// 直接把值编码进最终 buffer。旧实现先 json.Marshal 出一份完整
		// []byte 再 Write 复制一次：长会话的 messages 字段可达数十 MB，
		// 每次请求都会制造一份同尺寸的临时缓冲。json.Encoder 的默认
		// 选项与 json.Marshal 一致（compact + HTML 转义），只多一个
		// 结尾换行，Truncate 掉即可保持逐字节等价。
		if err := encoder.Encode(body[key]); err != nil {
			return nil, err
		}
		if buf.Len() == 0 || buf.Bytes()[buf.Len()-1] != '\n' {
			return nil, fmt.Errorf("json encoder did not terminate value for key %q", key)
		}
		buf.Truncate(buf.Len() - 1)
		if observePrefix != nil {
			prefix.add(key, buf.Bytes()[start:buf.Len()])
		}
		if key == "tools" || (key == "functions" && toolsStart == 0) {
			toolsStart, toolsEnd = start, buf.Len()
		}
		if memory != nil && messagesStart == 0 && (key == "messages" || key == "input" || key == "contents") {
			messagesStart, messagesEnd = start, buf.Len()
		}
	}
	buf.WriteByte('}')
	if observe != nil {
		observe(serializedToolNames(buf.Bytes()[toolsStart:toolsEnd]))
	}
	if memory != nil {
		memory.observe(buf.Bytes()[messagesStart:messagesEnd])
	}
	if observePrefix != nil {
		observePrefix(prefix)
	}
	return buf.Bytes(), nil
}

type serializedToolsKey struct{}

// WithSerializedToolObserver observes successfully encoded adapter requests.
// Only names leave the serializer; nil means unknown, [] means measured empty.
func WithSerializedToolObserver(ctx context.Context, observe func([]string)) context.Context {
	return context.WithValue(ctx, serializedToolsKey{}, observe)
}

func serializedToolNames(raw []byte) []string {
	type named struct {
		Name string `json:"name"`
	}
	var tools []struct {
		named
		Type                 string  `json:"type"`
		Function             *named  `json:"function"`
		FunctionDeclarations []named `json:"functionDeclarations"`
	}
	if len(raw) != 0 && json.Unmarshal(raw, &tools) != nil {
		return nil
	}
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		switch {
		case tool.FunctionDeclarations != nil: // Gemini
			for _, fn := range tool.FunctionDeclarations {
				if fn.Name == "" {
					return nil
				}
				names = append(names, fn.Name)
			}
		case tool.Function != nil && tool.Function.Name != "": // Chat Completions
			names = append(names, tool.Function.Name)
		case tool.Name != "": // Responses, Anthropic, legacy functions
			names = append(names, tool.Name)
		case tool.Type != "" && tool.Type != "function":
			// Native tools such as web_search may have a type but no function name.
			continue
		default:
			return nil
		}
	}
	return names
}
