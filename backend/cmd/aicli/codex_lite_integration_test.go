//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
)

// Exercise the actual ACP host, including its local output reservation and the
// independent title task. No provider config, state or network outside the fixture.
func TestACPCodexLite(t *testing.T) {
	const model = "pirten/gpt-6.3-astra"
	if os.Getenv("AICLI_TEST_ACP_LITE_CHILD") == "1" {
		os.Args = []string{os.Args[0], "--config", "config.yaml", "--mesh=false", "agent", "stdio", "--stream",
			"--provider", "probe", "--model", model, "--reasoning-effort", "xhigh", "--session-dir", "sessions", "--log-dir", "logs"}
		main()
		return
	}
	server := llmtest.NewResponses(t, func(conn *websocket.Conn, i int) bool {
		var data []byte
		switch i {
		case 1:
			data = []byte(`{"type":"response.completed","response":{"id":"warm","status":"completed","output":[]}}`)
		case 2:
			data = llmtest.Completed(i)
		default:
			data = []byte(`{"type":"response.completed","response":{"id":"title","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"{\"title\":\"本地标题\"}"}]}]}}`)
		}
		return conn.WriteMessage(websocket.TextMessage, data) == nil
	})
	dir := t.TempDir()
	cfg := fmt.Sprintf(`providers:
  default_provider: probe
  items:
    probe:
      enabled: true
      protocol: codex
      %s: test
      base_url: %s/v1
      default_model: %[3]s
      supported_models: [%[3]s]
      model_capabilities:
        %[3]s:
          max_context_tokens: 128000
          reasoning_model: true
          reasoning_efforts: [low, high, xhigh]
          prefer_websockets: true
          use_responses_lite: true
      codex:
        identity_mode: full
        supports_websockets: true
`, "api_key", server.URL, model)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0600))
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	bin, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.CommandContext(ctx, bin, "-test.run=^TestACPCodexLite$")
	cmd.Dir = dir
	cmd.Env = []string{"AICLI_TEST_ACP_LITE_CHILD=1", "NO_COLOR=1", "PATH=" + os.Getenv("PATH")}
	for _, name := range []string{"HOME", "USERPROFILE", "AICLI_HOME", "LOCALAPPDATA", "APPDATA", "XDG_CONFIG_HOME", "TMP", "TEMP", "TMPDIR"} {
		cmd.Env = append(cmd.Env, name+"="+dir)
	}
	in, err := cmd.StdinPipe()
	require.NoError(t, err)
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())
	defer func() {
		in.Close()
		if t.Failed() {
			cancel()
		}
		require.NoError(t, cmd.Wait())
	}()
	send, recv := json.NewEncoder(in), json.NewDecoder(out)
	var id int
	rpc := func(method string, params map[string]any) map[string]any {
		t.Helper()
		id++
		require.NoError(t, send.Encode(map[string]any{"id": id, "jsonrpc": "2.0", "method": method, "params": params}))
		for {
			var message map[string]any
			require.NoError(t, recv.Decode(&message), method)
			if message["id"] == float64(id) {
				require.Nil(t, message["error"])
				return message["result"].(map[string]any)
			}
		}
	}
	rpc("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}})
	sid := rpc("session/new", map[string]any{"cwd": dir, "mcpServers": []any{}})["sessionId"]
	result := rpc("session/prompt", map[string]any{"sessionId": sid, "prompt": []map[string]any{{"type": "text", "text": "reply OK"}}})
	require.Equal(t, "end_turn", result["stopReason"])
	var saved any
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && saved != "本地标题"; {
		time.Sleep(50 * time.Millisecond)
		for _, s := range rpc("session/list", map[string]any{})["sessions"].([]any) {
			if row := s.(map[string]any); row["sessionId"] == sid {
				saved = row["title"]
			}
		}
	}
	require.Equal(t, "本地标题", saved)
	checkACPLiteFrames(t, server.Frames())
}

func checkACPLiteFrames(t *testing.T, frames []llmtest.Create) {
	t.Helper()
	require.Equal(t, 3, len(frames))
	warm, main, title := frames[0], frames[1], frames[2]
	require.Equal(t, warm.Connection, main.Connection)
	require.NotEqual(t, main.Connection, title.Connection)
	for i, f := range frames {
		b := f.Body
		t.Logf("frame=%d model=%v effort=%v max_output_tokens=%v previous=%v", i, b["model"], b["reasoning"], b["max_output_tokens"], b["previous_response_id"])
		require.Equal(t, "pirten/gpt-6.3-astra", b["model"])
		require.Equal(t, map[string]any{"effort": "xhigh", "context": "all_turns"}, b["reasoning"])
		require.Equal(t, false, b["parallel_tool_calls"])
		require.Equal(t, "low", b["text"].(map[string]any)["verbosity"])
		for _, key := range []string{"tools", "instructions", "max_output_tokens"} {
			_, present := b[key]
			require.False(t, present, "frame %d: unexpected %s", i, key)
		}
		items := b["input"].([]any)
		if i == 0 {
			require.Empty(t, items)
			require.Equal(t, false, b["generate"])
			continue
		}
		require.GreaterOrEqual(t, len(items), 3)
		require.Equal(t, "additional_tools", items[0].(map[string]any)["type"])
		require.Equal(t, "developer", items[1].(map[string]any)["role"])
	}
	require.Equal(t, "warm", main.Body["previous_response_id"])
	require.Nil(t, title.Body["previous_response_id"])
	format := title.Body["text"].(map[string]any)["format"].(map[string]any)
	require.Equal(t, "codex_output_schema", format["name"])
}
