package llm

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/prompt"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestSessionUserContextWire(t *testing.T) {
	const workspace, env, ask = "workspace-rules", "environment-snapshot", "actual-request"
	prefix := prompt.SessionUserContext{Workspace: workspace, Environment: env}
	history := []types.Message{*types.NewSystemMessage("base-policy"), *types.NewUserMessage(ask)}
	req := &LLMRequest{Model: "test-model", Messages: prefix.Inject(prefix.Inject(history))}
	for _, protocol := range []string{"codex", "openai", "anthropic", "gemini"} {
		t.Run(protocol, func(t *testing.T) {
			provider, err := NewProvider(&ProviderConfig{
				Name: "test", Type: protocol, BaseURL: "http://localhost", DefaultModel: req.Model,
			})
			require.NoError(t, err)
			p := provider.(*ProviderWrapper)
			_, _, data, _, err := p.buildStreamingBody(t.Context(), p.toChatRequest(req))
			require.NoError(t, err)
			var direct map[string]any
			require.NoError(t, json.Unmarshal(data, &direct))
			gateway := (&GatewayClient{}).buildAdapterRequest(req.Model, req, nil, protocol)
			cli := adapter.RequestConfig{Model: req.Model, Messages: RuntimeMessagesToProtocolMessages(req.Messages, protocol)}
			for name, body := range map[string]map[string]any{
				"provider": direct,
				"gateway":  wireRequest(t, p.adapter.BuildRequest(gateway)),
				"cli":      wireRequest(t, p.adapter.BuildRequest(cli)),
			} {
				t.Run(name, func(t *testing.T) {
					wire := wireText(body)
					for _, text := range []string{"base-policy", workspace, env, ask} {
						require.Equal(t, 1, strings.Count(wire, text), wire)
					}
					require.NotContains(t, wire, "session_user_context")
					require.NotContains(t, wire, "prompt_layer")
					list, parts := "messages", "content"
					switch protocol {
					case "codex":
						list = "input"
					case "gemini":
						list, parts = "contents", "parts"
					}
					items := wireArrayField(t, body, list)
					first, i := findWireMessage(t, items, workspace)
					second, j := findWireMessage(t, items, ask)
					require.Equal(t, "user", wireRole(first))
					require.Equal(t, "user", wireRole(second))
					require.NotContains(t, wireText(first), "base-policy")
					if protocol == "openai" {
						require.Equal(t, i+1, j)
						require.Equal(t, workspace+"\n\n"+env, first[parts])
						require.Equal(t, ask, second[parts])
						return
					}
					texts := []string{workspace, env}
					if protocol == "codex" {
						require.Equal(t, i+1, j)
						require.Equal(t, []any{map[string]any{"type": "input_text", "text": ask}}, second[parts])
					} else {
						require.Equal(t, i, j)
						texts = append(texts, ask)
					}
					blocks := wireArrayField(t, first, parts)
					require.Len(t, blocks, len(texts))
					for k, text := range texts {
						block := map[string]any{"text": text}
						switch protocol {
						case "codex":
							block["type"] = "input_text"
						case "anthropic":
							block["type"] = "text"
						}
						require.Equal(t, block, blocks[k])
					}
				})
			}
		})
	}
}

func TestSessionUserContextWireUsesRewrittenText(t *testing.T) {
	msg := (prompt.SessionUserContext{Workspace: "original", Environment: "original-env"}).Message()
	msg.Content = "replaced"
	for _, protocol := range []string{"codex", "openai", "anthropic", "gemini"} {
		wire := wireText(RuntimeMessagesToProtocolMessages([]types.Message{*msg}, protocol))
		require.Contains(t, wire, "replaced")
		require.NotContains(t, wire, "original")
	}
}
