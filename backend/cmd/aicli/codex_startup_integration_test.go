//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
)

// Run the real chat entrypoint in a child so the parent can withhold stdin
// until the server sees the warm frame. A scripted chat cannot prove timing.
func TestChatCodexPrewarmBeforeInput(t *testing.T) {
	if os.Getenv("AICLI_TEST_PREWARM_CHILD") == "1" {
		os.Args = []string{os.Args[0], "--config", "config.yaml", "--mesh=false", "chat",
			"--provider", "probe", "--model", "gpt-test", "--stream", "--disable-tools", "--fail-fast"}
		main()
		return
	}
	server := llmtest.NewResponses(t, func(conn *websocket.Conn, index int) bool {
		if index == 1 {
			return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"warm","status":"completed","output":[]}}`)) == nil
		}
		item := fmt.Sprintf(`{"id":"msg_%[1]d","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"REPLY_%[1]d","annotations":[]}]}`, index)
		for _, event := range []string{
			fmt.Sprintf(`{"type":"response.created","response":{"id":"response_%d","status":"in_progress","output":[]}}`, index),
			fmt.Sprintf(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_%d","type":"message","role":"assistant","status":"in_progress","content":[]}}`, index),
			fmt.Sprintf(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_%[1]d","delta":"REPLY_%[1]d"}`, index),
			fmt.Sprintf(`{"type":"response.output_item.done","output_index":0,"item":%s}`, item),
			fmt.Sprintf(`{"type":"response.completed","response":{"id":"response_%d","status":"completed","output":[%s],"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9}}}`, index, item),
		} {
			if conn.WriteMessage(websocket.TextMessage, []byte(event)) != nil {
				return false
			}
		}
		return true
	})
	dir := t.TempDir()
	cfg := fmt.Sprintf(`providers:
  default_provider: probe
  items:
    probe:
      enabled: true
      protocol: codex
      api_key: local-fake
      base_url: %s/v1
      default_model: gpt-test
      supported_models: [gpt-test]
      # Isolate the three chat turns from the independent title generation request.
      session_title:
        enabled: false
      model_capabilities:
        gpt-test:
          max_context_tokens: 128000
          prefer_websockets: true
      codex:
        identity_mode: full
        supports_websockets: true
`, server.URL)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0600))
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	bin, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.CommandContext(ctx, bin, "-test.run=^TestChatCodexPrewarmBeforeInput$")
	cmd.Dir = dir
	cmd.Env = []string{"AICLI_TEST_PREWARM_CHILD=1", "NO_COLOR=1", "PATH=" + os.Getenv("PATH")}
	for _, name := range []string{"HOME", "USERPROFILE", "AICLI_HOME", "LOCALAPPDATA", "APPDATA", "XDG_CONFIG_HOME", "TMP", "TEMP", "TMPDIR"} {
		cmd.Env = append(cmd.Env, name+"="+dir)
	}
	in, err := cmd.StdinPipe()
	require.NoError(t, err)
	out, err := os.CreateTemp(t.TempDir(), "chat-*.log")
	require.NoError(t, err)
	defer out.Close()
	cmd.Stdout, cmd.Stderr = out, out
	require.NoError(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
		if t.Failed() {
			data, _ := os.ReadFile(out.Name())
			t.Logf("wire %v, chat output: %s", server.Counts(), data)
		}
	}()
	require.Eventually(t, func() bool { return len(server.Frames()) > 0 }, 20*time.Second, 10*time.Millisecond)
	require.Equal(t, [3]int{1, 1, 0}, server.Counts())
	warm := server.Frames()[0]
	require.Equal(t, false, warm.Body["generate"])
	require.Empty(t, warm.Body["input"])
	require.NotEmpty(t, warm.Header.Get("Session-Id"))
	require.Equal(t, warm.Header.Get("Session-Id"), warm.Body["prompt_cache_key"])
	require.Empty(t, warm.Header.Get("X-Codex-Turn-Metadata"))
	for _, field := range []string{"instructions", "tools", "tool_choice", "text", "access_programs", "previous_response_id"} {
		require.NotContains(t, warm.Body, field)
	}
	for i := 1; i <= 3; i++ {
		_, err = fmt.Fprintf(in, "question-%d\n", i)
		require.NoError(t, err)
		reply := []byte(fmt.Sprintf("REPLY_%d", i+1))
		require.Eventually(t, func() bool {
			data, err := os.ReadFile(out.Name())
			_, after, found := bytes.Cut(data, reply)
			return err == nil && found && bytes.Contains(after, []byte("\n> "))
		}, 10*time.Second, 20*time.Millisecond, "chat stopped before reply %d", i)
	}
	require.NoError(t, in.Close())
	require.NoError(t, cmd.Wait())
	require.Equal(t, [3]int{1, 4, 0}, server.Counts())
	checkStartupDiagnostics(t, dir)
	for i, frame := range server.Frames()[1:] {
		require.NotContains(t, frame.Body, "generate")
		require.Len(t, frame.Body["input"], 1)
		require.Contains(t, fmt.Sprint(frame.Body["input"]), fmt.Sprintf("question-%d", i+1))
		if i == 0 {
			require.NotContains(t, frame.Body, "previous_response_id")
		} else {
			require.Equal(t, fmt.Sprintf("response_%d", i+1), frame.Body["previous_response_id"])
		}
	}
}

func checkStartupDiagnostics(t *testing.T, dir string) {
	t.Helper()
	var upgrades, warm, business, incremental int
	var startupID string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.Contains(d.Name(), "_transport_") || !strings.HasSuffix(path, ".json") {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var event struct {
			Name     string `json:"transport_event"`
			Prewarm  bool   `json:"transport_prewarm"`
			Previous *bool  `json:"has_previous_id"`
			Attempt  string `json:"provider_request_id"`
			Request  string `json:"llm_request_id"`
		}
		if err := json.Unmarshal(data, &event); err != nil {
			return err
		}
		if event.Prewarm {
			require.Empty(t, event.Request)
			require.NotEmpty(t, event.Attempt)
			if startupID == "" {
				startupID = event.Attempt
			}
			require.Equal(t, startupID, event.Attempt)
		}
		switch event.Name {
		case "handshake_succeeded":
			upgrades++
			require.True(t, event.Prewarm)
		case "write_succeeded":
			require.NotNil(t, event.Previous)
			if event.Prewarm {
				require.False(t, *event.Previous)
				warm++
			} else {
				business++
				if *event.Previous {
					incremental++
				}
			}
		}
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, [4]int{1, 1, 3, 2}, [4]int{upgrades, warm, business, incremental})
}
