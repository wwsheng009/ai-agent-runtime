package llm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const v2Item = `{"type":"compaction","encrypted_content":"fixture"}`
const v2Done = "data: " + `{"type":"response.output_item.done","item":` + v2Item + "}\n\n"
const v2End = "data: " + `{"type":"response.completed","response":{"status":"completed","output":[` + v2Item + `],"usage":{"input_tokens":17,"output_tokens":4}}}` + "\n\n"

func TestCompactV2HTTP(test *testing.T) {
	for _, route := range []string{"direct", "gateway"} {
		for _, lite := range []bool{false, true} {
			test.Run(fmt.Sprintf("%s/lite=%t", route, lite), func(test *testing.T) {
				server := llmtest.NewResponses(test, nil)
				server.Post = func(writer http.ResponseWriter, request *http.Request) {
					var body map[string]any
					if json.NewDecoder(request.Body).Decode(&body) != nil || request.URL.Path != "/selected/responses" {
						test.Error("unexpected route or payload")
					}
					items := decodeSliceOfMaps(body["input"])
					if len(items) < 3 || items[len(items)-1]["type"] != "compaction_trigger" || (items[0]["type"] == "additional_tools") != lite {
						test.Error("unexpected compact input")
					}
					if body["stream"] != true || body["store"] != false || body["max_output_tokens"] != nil || body["model"] != "target" {
						test.Error("unexpected controls")
					}
					if request.Header.Get(adapter.CodexResponsesLiteHeader) == "true" != lite || request.Header.Get("Accept") != "text/event-stream" {
						test.Error("incorrect transport")
					}
					if body["prompt_cache_key"] == nil || body["prompt_cache_key"] != request.Header.Get("Session-Id") {
						test.Error("cache mismatch")
					}
					if decodeMapAny(body["reasoning"])["effort"] != "high" {
						test.Error("incorrect effort")
					}
					writer.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(writer, v2Done+v2End)
				}
				policy := agentconfig.CodexConfig{RemoteCompaction: "v2", RequestProfile: "cli", IdentityMode: "full"}
				cards := map[string]agentconfig.ModelCapabilitySpec{"target": {UseResponsesLite: &lite, CompactReasoningEffort: "high", SupportsRemoteCompact: new(true)}}
				provider, err := NewProvider(&ProviderConfig{
					Name: "test", Type: "codex", BaseURL: server.URL, APIPath: "/selected/responses", Codex: policy,
					ModelMappings: map[string]string{"alias": "target"}, ModelCapabilities: cards,
				})
				require.NoError(test, err)
				compactor := provider.(RemoteCompactionProvider)
				if route == "gateway" {
					selected := &SelectedResource{Model: "target", Provider: &ProviderResource{
						Name: "test", Type: "codex", BaseURL: server.URL, APIPath: "/selected/responses", Codex: policy, ModelCapabilities: cards,
					}}
					compactor = NewGatewayClient(&gatewayTestResourceManager{selected: selected}, "alias")
				}
				result, err := compactor.RemoteCompact(test.Context(), RemoteCompactRequest{
					Model: "alias", History: remoteCompactTestHistory(), SessionID: "thread", Tools: []types.ToolDefinition{{Name: "view"}},
				})
				require.NoError(test, err)
				rows := result.ReplacementHistory
				require.True(test, rows[len(rows)-1].Metadata.GetString("compact_replay_scope", "") != "")
				require.Equal(test, [3]int{0, 0, 1}, server.Counts())
			})
		}
	}
}

func TestCompactV2GatewayOmitTools(test *testing.T) {
	for _, lite := range []bool{false, true} {
		test.Run(fmt.Sprintf("lite=%t", lite), func(test *testing.T) {
			server := llmtest.NewResponses(test, nil)
			server.Post = func(writer http.ResponseWriter, request *http.Request) {
				var body map[string]any
				if json.NewDecoder(request.Body).Decode(&body) != nil {
					test.Error("invalid request")
					writer.WriteHeader(http.StatusBadRequest)
					return
				}
				items := decodeSliceOfMaps(body["input"])
				if len(items) == 0 || items[0]["type"] == "additional_tools" {
					test.Error("expected text-only input")
					writer.WriteHeader(http.StatusBadRequest)
					return
				}
				native := items[len(items)-1]["type"] == "compaction_trigger"
				for _, key := range []string{"tools", "tool_choice", "parallel_tool_calls"} {
					if _, exists := body[key]; exists {
						test.Errorf("native=%t: unexpected %s", native, key)
					}
				}
				writer.Header().Set("Content-Type", "text/event-stream")
				if native {
					fmt.Fprint(writer, v2End)
				} else {
					fmt.Fprintf(writer, "data: %s\n\n", llmtest.Completed(1))
				}
			}
			selected := &SelectedResource{Model: "target", Provider: &ProviderResource{
				Name: "test", Type: "codex", BaseURL: server.URL,
				Codex:             agentconfig.CodexConfig{RemoteCompaction: "v2", RequestProfile: "cli", SupportsWebsockets: new(false)},
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"target": {UseResponsesLite: &lite, SupportsRemoteCompact: new(true)}},
			}}
			gateway := NewGatewayClient(&gatewayTestResourceManager{selected: selected}, "target")
			tools := []types.ToolDefinition{{Name: "view"}}
			_, err := gateway.RemoteCompact(test.Context(), RemoteCompactRequest{
				Model: "target", History: remoteCompactTestHistory(), Tools: tools, OmitTools: true,
			})
			require.NoError(test, err)
			_, err = gateway.Call(test.Context(), &LLMRequest{
				Model: "target", Messages: remoteCompactTestHistory(), Stream: true, Tools: tools,
				Metadata: map[string]any{MetadataKeyInternalOperation: "compact", "compact_mode": "summary", MetadataKeyOmitTools: true},
			})
			require.NoError(test, err)
			require.Equal(test, [3]int{0, 0, 2}, server.Counts())
		})
	}
}

func TestCompactV2Terminal(test *testing.T) {
	for name, stream := range map[string]string{
		"missing_terminal": v2Done, "bare_done": v2Done + "data: [DONE]\n\n",
		"failed":       "data: {\"type\":\"response.failed\"}\n\n" + v2End,
		"bad_event":    "event: response.failed\n" + v2End,
		"incomplete":   strings.Replace(v2End, `"completed"`, `"incomplete"`, 1),
		"no_status":    strings.Replace(v2End, `"status":"completed",`, "", 1),
		"no_item":      strings.Replace(v2End, v2Item, "", 1),
		"text":         strings.Replace(v2End, v2Item, `{"type":"message","role":"assistant"}`, 1),
		"empty":        strings.Replace(v2End, "fixture", " ", 1),
		"repeated":     v2Done + v2Done + v2End,
		"ambiguous":    strings.Replace(v2End, v2Item, v2Item+","+v2Item, 1),
		"conflict":     v2Done + strings.Replace(v2End, "fixture", "other", 1),
		"malformed_id": v2Done + strings.Replace(v2End, `"type":"compaction"`, `"type":"compaction","id":[]`, 1),
		"cut":          v2Done + v2End[:len(v2End)-5],
	} {
		test.Run(name, func(test *testing.T) {
			result, err := (RemoteCompactRequest{}).decodeCompactV2(strings.NewReader(stream))
			require.Error(test, err)
			require.True(test, result == nil)
		})
	}
	for _, stream := range []string{v2End, v2Done + v2End, v2Done + strings.Replace(v2End, v2Item, "", 1)} {
		result, err := (RemoteCompactRequest{}).decodeCompactV2(strings.NewReader(stream))
		require.NoError(test, err)
		require.Equal(test, 1, len(result.ReplacementHistory))
		require.NotNil(test, result.Usage)
	}
}
