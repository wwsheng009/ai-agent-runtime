package llm

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const codexReplayAttribution = "internal_chat_message_metadata_passthrough"

func codexReplayDiff(original, replay map[string]any) []string {
	changed := make(map[string]bool)
	var compare func(string, map[string]any, map[string]any)
	compare = func(prefix string, before, after map[string]any) {
		keys := maps.Clone(before)
		maps.Copy(keys, after)
		for key := range keys {
			left, had := before[key]
			right, has := after[key]
			if had == has && reflect.DeepEqual(left, right) {
				continue
			}
			switch key {
			case "content":
				parts, partsOK := left.([]any)
				items, itemsOK := right.([]any)
				if prefix == "" && partsOK && itemsOK && len(parts) == len(items) {
					for index, part := range parts {
						source, sourceOK := part.(map[string]any)
						target, targetOK := items[index].(map[string]any)
						if sourceOK && targetOK {
							compare("content[].", source, target)
						} else if !reflect.DeepEqual(part, items[index]) {
							changed["content[]"] = true
						}
					}
					continue
				}
			case codexReplayAttribution, "metadata":
				source, sourceOK := left.(map[string]any)
				target, targetOK := right.(map[string]any)
				if prefix == "" && sourceOK && targetOK {
					compare(key+".", source, target)
					continue
				}
			case "type", "role", "id", "phase", "status", "encrypted_content", "turn_id", "create_time", "content_token_count", "text", "annotations", "logprobs":
			default:
				key = "other"
			}
			changed[prefix+key] = true
		}
	}
	compare("", original, replay)
	return slices.Sorted(maps.Keys(changed))
}

func TestCodexReplayDiffOnlyReportsFieldNames(test *testing.T) {
	before := map[string]any{"id": "private", "private_key": nil, "content": []any{
		map[string]any{"text": "private", "annotations": []any{}, "logprobs": []any{}},
	}}
	after := map[string]any{"id": "changed", "content": []any{
		map[string]any{"text": "changed", "annotations": nil, "private_key": "private"},
	}}
	before[codexReplayAttribution] = map[string]any{"turn_id": "private", "content_token_count": 1.0}
	after[codexReplayAttribution] = map[string]any{"turn_id": "private"}
	require.Equal(test, []string{
		"content[].annotations", "content[].logprobs", "content[].other", "content[].text",
		"id", codexReplayAttribution + ".content_token_count", "other",
	}, codexReplayDiff(before, after))
}

func TestCodexRequestProfileAssistantReplayHTTP(test *testing.T) {
	for _, scenario := range []struct {
		name     string
		internal *bool
		omitID   bool
	}{
		{name: "relay"},
		{name: "opt_in", internal: new(true)},
		{name: "no_native_id", omitID: true},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			outputs := make([]map[string]any, 3)
			for index := range outputs {
				outputs[index] = map[string]any{
					"type": "message", "id": fmt.Sprintf("msg_fixture_%d", index), "role": "assistant", "status": "completed", "phase": "final_answer",
					"content": []any{map[string]any{"type": "output_text", "text": fmt.Sprintf("reply %d", index), "annotations": []any{}, "logprobs": []any{}}},
				}
			}
			expected := []map[string]any{outputs[0], maps.Clone(outputs[1])}
			if scenario.omitID {
				delete(outputs[1], "id")
				delete(expected[1], "id")
				delete(expected[1], "status")
			} else {
				outputs[1]["metadata"] = map[string]any{"turn_id": "private"}
				outputs[1][codexReplayAttribution] = map[string]any{"turn_id": "private", "create_time": 1.5, "content_token_count": 2.0}
				outputs[1]["encrypted_content"] = "opaque"
				if scenario.internal != nil && *scenario.internal {
					expected[1][codexReplayAttribution] = map[string]any{"turn_id": "private", "create_time": 1.5}
					expected[1]["encrypted_content"] = "opaque"
				}
			}
			server := llmtest.NewResponses(test, nil)
			server.Post = func(writer http.ResponseWriter, request *http.Request) {
				step := server.Counts()[2] - 1
				var body struct{ Input []map[string]any }
				if step >= len(outputs) || json.NewDecoder(request.Body).Decode(&body) != nil {
					test.Error("unexpected replay request")
					writer.WriteHeader(http.StatusBadRequest)
					return
				}
				seen := 0
				for _, item := range body.Input {
					if item["role"] != "assistant" {
						continue
					}
					if seen >= step {
						test.Error("duplicate assistant replay")
						break
					}
					if diff := codexReplayDiff(expected[seen], item); len(diff) > 0 {
						test.Errorf("request %d assistant %d: unexpected replay fields %v", step+1, seen+1, diff)
					}
					seen++
				}
				if seen != step {
					test.Error("missing assistant replay")
				}
				writer.Header().Set("Content-Type", "text/event-stream")
				item, _ := json.Marshal(outputs[step])
				fmt.Fprintf(writer, "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":%s}\n\n", item)
				fmt.Fprintf(writer, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_%d\",\"status\":\"completed\",\"output\":[%s]}}\n\n", step, item)
			}
			provider, err := NewProvider(&ProviderConfig{
				Name: "local", Type: "codex", BaseURL: server.URL, MaxRetries: 1, MaxTransportRetries: 1,
				Codex: agentconfig.CodexConfig{
					RequestProfile: "cli", IdentityMode: "full", SupportsWebsockets: new(false), SupportsInternalReplay: scenario.internal,
				},
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"*": {UseResponsesLite: new(false)}},
			})
			require.NoError(test, err)
			request := &LLMRequest{
				Model: "sample", Stream: true, ReasoningEffort: "high",
				Session:  SessionContext{ThreadID: "root", RootID: "root", TurnID: "turn"},
				Messages: []types.Message{*types.NewSystemMessage("policy")},
			}
			for step, prompt := range []string{"first", "second", "summarize"} {
				if step == 2 {
					request.Session.Compaction = CompactionContext{Implementation: "summary", Trigger: "automatic"}
					request.Metadata = map[string]any{MetadataKeyInternalOperation: "compact", "compact_mode": "summary"}
				}
				request.Messages = append(request.Messages, *types.NewUserMessage(prompt))
				response, err := provider.Call(test.Context(), request)
				if err != nil {
					test.Fatalf("request %d failed: %T", step+1, err)
				}
				assistant := types.NewAssistantMessage(response.Content)
				types.SetReasoningBlock(assistant.Metadata, response.ReasoningBlock)
				request.Messages = append(request.Messages, *assistant)
			}
			require.Equal(test, [3]int{0, 0, 3}, server.Counts())
		})
	}
}
