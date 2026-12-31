package compactruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestNativeV2Recovery(test *testing.T) {
	for _, scenario := range []string{"success", "interrupted", "text_only", "strict", "rejected_http", "rejected_sse", "disabled", "canceled", "omit_tools"} {
		test.Run(scenario, func(test *testing.T) {
			ctx, cancel := context.WithCancel(test.Context())
			defer cancel()
			calls := make(chan string, 6)
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				var body struct {
					Input      []map[string]any
					Tools      json.RawMessage
					ToolChoice json.RawMessage `json:"tool_choice"`
				}
				if request.URL.Path != "/v1/responses" || json.NewDecoder(request.Body).Decode(&body) != nil || len(body.Input) == 0 {
					test.Error("unexpected compact route or body")
					writer.WriteHeader(http.StatusBadRequest)
					return
				}
				writer.Header().Set("Content-Type", "text/event-stream")
				if scenario == "omit_tools" && (body.Tools != nil || body.ToolChoice != nil || body.Input[0]["type"] == "additional_tools") {
					test.Error("tool fields on text-only compaction or fallback")
				}
				input, _ := json.Marshal(body.Input)
				if body.Input[len(body.Input)-1]["type"] == "compaction_trigger" {
					calls <- "native"
					switch scenario {
					case "rejected_http":
						writer.WriteHeader(http.StatusBadRequest)
						fmt.Fprint(writer, `{"error":{"code":"invalid_vault_reference","message":"private-fixture"}}`)
						return
					case "rejected_sse":
						fmt.Fprint(writer, `data: {"type":"response.failed","response":{"error":{"code":"invalid_vault_reference","message":"private-fixture"}}}`+"\n\n")
						return
					}
					if strings.Contains(string(input), "pending-marker") {
						test.Error("pending input sent to compactor")
					}
					if scenario != "text_only" {
						fmt.Fprint(writer, `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"compaction","encrypted_content":"fixture-block"}}`+"\n\n")
						if scenario == "canceled" {
							writer.(http.Flusher).Flush()
							cancel()
						}
						if scenario == "success" {
							fmt.Fprint(writer, `data: {"type":"response.completed","response":{"status":"completed","output":[]}}`+"\n\n")
						}
						return
					}
				} else if strings.Contains(string(input), "pending-marker") {
					calls <- "resume"
					if strings.Count(string(input), "fixture-block") != 1 {
						test.Error("expected one replayed checkpoint")
					}
				} else {
					calls <- "summary"
				}
				fmt.Fprint(writer, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"New summary of previous work"}]}]}}`+"\n\n")
			}))
			defer server.Close()
			provider, err := llm.NewProvider(&llm.ProviderConfig{
				Name: "test", Type: "codex", BaseURL: server.URL, DefaultModel: "m",
				Codex: agentconfig.CodexConfig{RemoteCompaction: "v2", RequestProfile: "cli", SupportsWebsockets: new(false)},
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"m": {
					SupportsRemoteCompact: new(scenario != "disabled"), UseResponsesLite: new(scenario == "omit_tools"),
				}},
			})
			require.NoError(test, err)
			runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "test", DefaultModel: "m"})
			defer runtime.Responses.Close()
			require.NoError(test, runtime.RegisterProvider("test", provider))
			req := Request{
				Provider: "test", Model: "m", Mode: ModeAuto, Force: true, PendingInput: true,
				History: []types.Message{*types.NewSystemMessage("base"), *types.NewUserMessage("question"),
					*types.NewAssistantMessage(strings.Repeat("reply ", 500)), *types.NewUserMessage("pending-marker")},
			}
			if scenario == "strict" || scenario == "disabled" {
				req.Mode = ModeNative
			}
			if scenario == "omit_tools" {
				req.Tools = []types.ToolDefinition{{Name: "view"}}
				req.OmitTools = true
			}
			result, status, err := New(runtime, nil).MaybeCompact(ctx, req)
			if scenario == "disabled" {
				require.NoError(test, err)
				require.Nil(test, result)
				require.Equal(test, "remote_compact_disabled", status.Reason)
				require.Zero(test, len(calls))
				return
			}
			require.Positive(test, len(calls))
			require.Equal(test, "native", <-calls)
			if scenario == "canceled" {
				require.ErrorIs(test, err, context.Canceled)
				require.Nil(test, result)
				require.Empty(test, status.NativeFallbackReason)
				require.Zero(test, len(calls))
				return
			}
			if strings.HasPrefix(scenario, "rejected_") {
				require.True(test, llm.IsHistoryRejection(err))
				require.False(test, strings.Contains(err.Error(), "private-fixture"))
				require.Zero(test, len(calls))
				return
			}
			if scenario == "strict" {
				require.Error(test, err)
				require.True(test, result == nil)
				require.Zero(test, len(calls))
				return
			}
			require.NoError(test, err)
			require.NotNil(test, result, status.Reason)
			rows := result.ReplacementHistory
			require.True(test, rows[len(rows)-1].Content == "pending-marker")
			if scenario == "success" {
				require.Equal(test, ModeNative, status.Mode)
				_, err = provider.Call(test.Context(), &llm.LLMRequest{Model: "m", Stream: true, Messages: rows})
				require.NoError(test, err)
				require.Equal(test, 1, len(calls))
				require.Equal(test, "resume", <-calls)
			} else {
				require.Equal(test, ModeSummary, status.Mode)
				require.Equal(test, "remote_compact_failed", status.NativeFallbackReason)
				require.Equal(test, 1, len(calls))
				require.Equal(test, "summary", <-calls)
			}
		})
	}
}
