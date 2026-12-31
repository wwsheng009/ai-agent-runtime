package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
)

const midReplyFailure = `{"type":"response.failed","response":{"id":"broken","status":"failed","error":{"code":"server_error","message":"pirten: connection lost mid-reply (unexpected EOF)"},"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}}`

func failMidReply(before string, failure string, failures int) func(*websocket.Conn, int) bool {
	return func(conn *websocket.Conn, n int) bool {
		if n > failures {
			return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(n)) == nil
		}
		if conn.WriteJSON(json.RawMessage(`{"type":"response.created","response":{"id":"broken"}}`)) != nil {
			return false
		}
		if before != "" && conn.WriteJSON(json.RawMessage(before)) != nil {
			return false
		}
		return conn.WriteJSON(json.RawMessage(failure)) == nil
	}
}

func TestCodexResampleServerError(t *testing.T) {
	for _, path := range responsesPaths {
		t.Run(path, func(t *testing.T) {
			server := llmtest.NewResponses(t, failMidReply("", midReplyFailure, 1))
			r := responsesRuntime(t, server, path, fullResponsesConfig())
			r.config.RetryTuning.Schedule = []time.Duration{time.Millisecond}
			usage := NewAttemptUsageTracker()
			var events []RetryEvent
			ctx := WithRetryEventReporter(WithAttemptUsageTracker(t.Context(), usage), func(e RetryEvent) {
				events = append(events, e)
			})
			require.NoError(t, sampleResponses(ctx, r, path, "turn"))
			require.Equal(t, [3]int{2, 2, 0}, server.Counts())
			require.Equal(t, 1, usage.Attempts())
			require.Len(t, events, 1)
			require.False(t, events[0].PartialOutput)
			require.Equal(t, "codex_server_error", events[0].RetryReason)
			frames := server.Frames()
			require.Equal(t, frames[0].Body["input"], frames[1].Body["input"])
			require.NotContains(t, frames[1].Body, "previous_response_id")
		})
	}
}

func TestCodexResampleFallback(t *testing.T) {
	for _, path := range responsesPaths {
		t.Run(path, func(t *testing.T) {
			server := llmtest.NewResponses(t, failMidReply("", midReplyFailure, 2))
			r := responsesRuntime(t, server, path, fullResponsesConfig())
			r.config.RetryTuning.Schedule = []time.Duration{time.Millisecond}
			now := time.Now()
			r.Responses.now = func() time.Time { return now }
			sample := func() error { return sampleResponses(t.Context(), r, path, "turn") }
			require.NoError(t, sample())
			require.Equal(t, [3]int{2, 2, 1}, server.Counts())
			require.NoError(t, sample())
			require.Equal(t, [3]int{2, 2, 2}, server.Counts())
			now = now.Add(6 * time.Minute)
			require.NoError(t, sample())
			require.Equal(t, [3]int{3, 3, 2}, server.Counts())
		})
	}
}

func TestCodexResampleLimits(t *testing.T) {
	for _, mode := range []string{"disabled", "stop", "deadline", "elapsed", "cancel", "exhausted"} {
		t.Run(mode, func(t *testing.T) {
			failure := midReplyFailure
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if mode == "deadline" {
				failure = strings.Replace(failure, `"error":{`, `"error":{"headers":{"Retry-After":"90"},`, 1)
			}
			server := llmtest.NewResponses(t, failMidReply("", failure, 100))
			server.Post = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }
			r := responsesRuntime(t, server, "direct-aggregate", fullResponsesConfig())
			r.config.RetryTuning.Schedule = []time.Duration{time.Millisecond}
			switch mode {
			case "disabled":
				r.config.MaxRetries = 0
			case "stop":
				r.config.RetryRules = []RetryRule{{Enabled: true, Action: RetryRuleActionStop, ErrorCode: RetryErrorCodeMatcher{Codes: []string{"server_error"}}}}
			case "elapsed":
				r.config.RetryTuning.MaxElapsedTime = time.Nanosecond
			case "cancel":
				ctx = WithRetryEventReporter(ctx, func(RetryEvent) { cancel() })
			}
			err := sampleResponses(ctx, r, "direct-aggregate", "turn")
			if mode == "cancel" {
				require.ErrorIs(t, err, context.Canceled)
			} else {
				require.True(t, ReplayBlocked(err), "%v", err)
			}
			if mode == "exhausted" {
				require.Equal(t, [3]int{2, 2, 3}, server.Counts())
			} else {
				require.Equal(t, [3]int{1, 1, 0}, server.Counts())
			}
		})
	}
}

func TestCodexResamplePartial(t *testing.T) {
	for _, path := range responsesPaths {
		for _, mode := range []string{"append", "echo", "fallback"} {
			t.Run(path+"/"+mode, func(t *testing.T) {
				const first = `{"type":"response.output_text.delta","delta":"第一段。"}`
				server := llmtest.NewResponses(t, func(conn *websocket.Conn, n int) bool {
					if n == 1 {
						return failMidReply(first, midReplyFailure, 1)(conn, n)
					}
					if mode == "fallback" {
						return failMidReply(`{"type":"response.output_text.delta","delta":"第二段。"}`, midReplyFailure, 2)(conn, n)
					}
					if mode == "echo" {
						conn.WriteJSON(json.RawMessage(`{"type":"response.output_text.delta","delta":"第一"}`))
						conn.WriteJSON(json.RawMessage(`{"type":"response.output_text.delta","delta":"段。ok"}`))
						return conn.WriteMessage(websocket.TextMessage, []byte(strings.Replace(string(llmtest.Completed(n)), `"ok"`, `"第一段。ok"`, 1))) == nil
					}
					return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(n)) == nil
				})
				post := make(chan map[string]any, 1)
				server.Post = func(w http.ResponseWriter, r *http.Request) {
					var body map[string]any
					json.NewDecoder(r.Body).Decode(&body)
					post <- body
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "data: %s\n\n", llmtest.Completed(3))
				}
				r := responsesRuntime(t, server, path, fullResponsesConfig())
				r.config.RetryTuning.Schedule = []time.Duration{time.Millisecond}
				provider, err := r.GetProvider("p")
				require.NoError(t, err)
				if gateway, ok := provider.(*GatewayClient); ok {
					gateway.SetStreamReadTimeout(time.Second)
				}
				var text strings.Builder
				var events []RetryEvent
				collect := func(chunk StreamChunk) {
					if chunk.Type == EventTypeText {
						text.WriteString(chunk.Content)
					}
				}
				ctx := WithRetryEventReporter(t.Context(), func(e RetryEvent) { events = append(events, e) })
				req := &LLMRequest{Provider: "p", Model: "gpt-test", Stream: true, Messages: llmtest.History(1),
					Session: SessionContext{ThreadID: "thread", RootID: "thread", TurnID: "turn"}}
				want := "第一段。ok"
				if mode == "fallback" {
					want = "第一段。第二段。ok"
				}
				if strings.HasSuffix(path, "-stream") {
					ch, err := r.Stream(ctx, req)
					require.NoError(t, err)
					for chunk := range ch {
						require.Empty(t, chunk.Error)
						collect(chunk)
					}
				} else {
					resp, err := r.Call(WithStreamReporter(ctx, collect), req)
					require.NoError(t, err)
					require.Equal(t, want, resp.Content)
					require.Empty(t, resp.ToolCalls)
				}
				require.Equal(t, want, text.String())
				require.NotEmpty(t, events)
				for _, event := range events {
					require.True(t, event.PartialOutput)
					require.True(t, event.ContinueOutput)
				}
				require.Equal(t, "ok", req.Messages[:4][3].Content, "must not overwrite caller's backing array")
				frames := server.Frames()
				require.Len(t, frames, 2)
				checkContinuationInput(t, frames[0].Body, frames[1].Body, "第一段。")
				if mode == "fallback" {
					require.Len(t, post, 1)
					checkContinuationInput(t, frames[0].Body, <-post, "第一段。第二段。")
				}
			})
		}
	}
}

func checkContinuationInput(t *testing.T, first, next map[string]any, text string) {
	t.Helper()
	require.NotContains(t, next, "previous_response_id")
	input := next["input"].([]any)
	history := first["input"].([]any)
	require.Len(t, input, len(history)+1)
	require.Equal(t, history, input[:len(history)])
	msg := input[len(history)].(map[string]any)
	require.Equal(t, "assistant", msg["role"])
	require.Equal(t, text, msg["content"].([]any)[0].(map[string]any)["text"])
}

func TestCodexResampleUnsafe(t *testing.T) {
	for name, before := range map[string]string{
		"function":  `{"type":"response.output_item.added","item":{"type":"function_call","call_id":"a","name":"probe"}}`,
		"orphan":    `{"type":"response.function_call_arguments.delta","delta":"{"}`,
		"custom":    `{"type":"response.custom_tool_call_input.delta","delta":"x"}`,
		"builtin":   `{"type":"response.web_search_call.in_progress"}`,
		"refusal":   `{"type":"response.refusal.delta","delta":"refused"}`,
		"markup":    `{"type":"response.output_text.delta","delta":"<tool_call>"}`,
		"unknown":   `{"type":"response.unknown"}`,
		"snapshot":  `{"type":"response.in_progress","response":{"output":[{"type":"image_generation_call"}]}}`,
		"malformed": `{"type":"response.output_item.done","item":{"type":"message","content":[false]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			server := llmtest.NewResponses(t, failMidReply(before, midReplyFailure, 1))
			r := responsesRuntime(t, server, "gateway-stream", fullResponsesConfig())
			require.True(t, ReplayBlocked(sampleResponses(t.Context(), r, "gateway-stream", "turn")))
			require.Equal(t, [3]int{1, 1, 0}, server.Counts())
		})
	}
}

func TestCodexResampleTerminal(t *testing.T) {
	for name, failure := range map[string]string{
		"invalid":          strings.Replace(midReplyFailure, "server_error", "invalid_prompt", 1),
		"quota":            strings.Replace(midReplyFailure, "server_error", "insufficient_quota", 1),
		"context":          strings.Replace(midReplyFailure, "server_error", "context_length_exceeded", 1),
		"permanent":        strings.Replace(midReplyFailure, "pirten:", "invalid_request_error:", 1),
		"forbidden":        strings.Replace(midReplyFailure, `"error":{`, `"error":{"status_code":403,`, 1),
		"conflict-type":    strings.Replace(midReplyFailure, `"error":{`, `"error":{"type":"invalid_request_error",`, 1),
		"conflict-status":  strings.Replace(midReplyFailure, `"error":{`, `"status_code":500,"error":{"status_code":403,`, 1),
		"snapshot-tool":    strings.Replace(midReplyFailure, `"error":`, `"output":[{"type":"function_call","call_id":"c"}],"error":`, 1),
		"mixed-tool":       strings.Replace(midReplyFailure, `"error":`, `"output":[{"type":"message","tool_calls":[{"id":"c"}]}],"error":`, 1),
		"mixed-refusal":    strings.Replace(midReplyFailure, `"error":`, `"output":[{"type":"message","refusal":"no"}],"error":`, 1),
		"snapshot-refusal": strings.Replace(midReplyFailure, `"error":`, `"output":[{"type":"message","content":[{"type":"refusal"}]}],"error":`, 1),
		"incomplete":       strings.Replace(midReplyFailure, "response.failed", "response.incomplete", 1),
		"ambiguous":        `{"type":"error","error":{"code":"server_error","message":"unexpected EOF"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			server := llmtest.NewResponses(t, failMidReply("", failure, 1))
			r := responsesRuntime(t, server, "direct-aggregate", fullResponsesConfig())
			require.True(t, ReplayBlocked(sampleResponses(t.Context(), r, "direct-aggregate", "turn")))
			require.Equal(t, [3]int{1, 1, 0}, server.Counts())
		})
	}
}

func TestCodexResampleSharedBudget(t *testing.T) {
	for _, tc := range []struct {
		retries int
		want    [3]int
	}{
		{2, [3]int{2, 1, 1}},
		{-1, [3]int{6, 5, 1}},
	} {
		t.Run(fmt.Sprint(tc.retries), func(t *testing.T) {
			server := llmtest.NewResponses(t, failMidReply("", midReplyFailure, 100))
			server.Handshake = func(n int, _ http.Header) int {
				if n == 1 {
					return http.StatusBadGateway
				}
				return 0
			}
			r := responsesRuntime(t, server, "direct-stream", fullResponsesConfig())
			r.config.MaxRetries = tc.retries
			r.config.RetryTuning.Schedule = []time.Duration{time.Millisecond}
			require.NoError(t, sampleResponses(t.Context(), r, "direct-stream", "turn"))
			require.Equal(t, tc.want, server.Counts())
		})
	}
}

// Exhaust WS, lose the first HTTP response and receive a repeated tool call
// on the next one. Only the last HTTP attempt should reach the caller.
func TestCodexResampleHTTPRetainsToolHistory(t *testing.T) {
	for _, path := range responsesPaths {
		t.Run(path, func(t *testing.T) {
			server := llmtest.NewResponses(t, failMidReply("", midReplyFailure, 2))
			posts := make(chan map[string]any, 3)
			server.Post = func(w http.ResponseWriter, req *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				select {
				case posts <- body:
				default:
					t.Error("HTTP budget exceeded")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				switch server.Counts()[2] {
				case 1:
					fmt.Fprint(w, `data: {"type":"response.output_text.delta","delta":"answer: "}`+"\n\n")
				case 2:
					fmt.Fprint(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","call_id":"call_a","name":"read_logs","arguments":"{}"}]}}`+"\n\n")
				default:
					fmt.Fprintf(w, "data: %s\n\n", llmtest.Completed(3))
				}
			}
			r := responsesRuntime(t, server, path, fullResponsesConfig())
			r.config.RetryTuning.Schedule = []time.Duration{time.Millisecond}
			req := &LLMRequest{Provider: "p", Model: "gpt-test", Stream: true, Messages: llmtest.History(1),
				Session: SessionContext{ThreadID: "thread", RootID: "thread", TurnID: "turn"}}
			require.NoError(t, runSample(t.Context(), r, path, req))
			require.Equal(t, [3]int{2, 2, 3}, server.Counts())
			first, second, third := <-posts, <-posts, <-posts
			require.Equal(t, server.Frames()[0].Body["input"], first["input"])
			checkContinuationInput(t, first, second, "answer: ")
			require.Equal(t, second["input"], third["input"])
		})
	}
}
