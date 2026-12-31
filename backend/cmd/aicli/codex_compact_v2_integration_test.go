//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
)

func TestExecCodexCompactV2(test *testing.T) {
	if prompt := os.Getenv("AICLI_TEST_V2_PROMPT"); prompt != "" {
		args := []string{os.Args[0], "--mesh=false", "--config", "config.yaml", "exec"}
		if prompt != "first-question" {
			args = append(args, "resume", "--last")
		}
		os.Args = append(args, "--stream", "--disable-tools", "--no-skills", "--permission-mode", "default",
			"--provider", "probe", "--model", "fixture", "--reasoning-effort", "high", "--runtime-mode", "local",
			"--session-dir", "sessions", "--log-dir", "logs", "--fail-fast", "--timeout", "30s", "--json", prompt)
		main()
		return
	}
	for _, lite := range []bool{false, true} {
		test.Run(fmt.Sprintf("lite=%t", lite), func(test *testing.T) {
			runExecCodexCompactV2(test, lite)
		})
	}
}

func runExecCodexCompactV2(test *testing.T, lite bool) {
	type sample struct {
		input                   []map[string]any
		thread, session, window string
	}
	requests := make(chan sample, 4)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]json.RawMessage
		var row sample
		if request.Method != http.MethodPost || request.URL.Path != "/v1/responses" || request.Header.Get("Accept") != "text/event-stream" ||
			json.NewDecoder(request.Body).Decode(&body) != nil || json.Unmarshal(body["input"], &row.input) != nil || len(row.input) == 0 {
			test.Error("unexpected transport, route or input")
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		row.thread = request.Header.Get("Thread-Id")
		row.session = request.Header.Get("Session-Id")
		row.window = request.Header.Get("X-Codex-Window-Id")
		var cache string
		var reasoning struct{ Effort string }
		if json.Unmarshal(body["prompt_cache_key"], &cache) != nil || cache != row.session || row.session == "" || row.thread == "" || row.window == "" ||
			json.Unmarshal(body["reasoning"], &reasoning) != nil || reasoning.Effort != "high" || (request.Header.Get(adapter.CodexResponsesLiteHeader) == "true") != lite {
			test.Error("unexpected identity, effort or layout")
		}
		for _, key := range []string{"tools", "parallel_tool_calls", "tool_choice", "previous_response_id"} {
			if _, present := body[key]; present {
				test.Errorf("unexpected field: %s", key)
			}
		}
		select {
		case requests <- row:
		default:
			test.Error("extra request")
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		item := `{"type":"message","role":"assistant","status":"completed","id":"msg_fixture","content":[{"type":"output_text","text":"ok"}]}`
		if row.input[len(row.input)-1]["type"] == "compaction_trigger" {
			item = `{"type":"compaction","encrypted_content":"fixture-block"}`
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(writer, "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":%s}\n\n", item)
		fmt.Fprintf(writer, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[%s]}}\n\n", item)
	}))
	defer server.Close()
	home, work := test.TempDir(), test.TempDir()
	config := fmt.Sprintf(`providers:
  default_provider: probe
  items:
    probe:
      protocol: codex
      enabled: true
      api_keys: [local-fixture]
      base_url: %s/v1
      default_model: fixture
      supported_models: [fixture]
      session_title:
        enabled: false
      codex:
        request_profile: cli
        identity_mode: full
        supports_websockets: false
        remote_compaction: v2
      model_capabilities:
        fixture:
          reasoning_model: true
          reasoning_efforts: [high]
          use_responses_lite: %t
          supports_remote_compact: true
          auto_compact_round_limit: 2
          auto_compact_round_mode: request
          auto_compact_mode: native
          compact_reasoning_effort: high
`, server.URL, lite)
	require.NoError(test, os.WriteFile(filepath.Join(work, "config.yaml"), []byte(config), 0600))
	bin, err := os.Executable()
	require.NoError(test, err)
	ctx, cancel := context.WithTimeout(test.Context(), 90*time.Second)
	defer cancel()
	for _, prompt := range []string{"first-question", "second-question", "pending-question"} {
		cmd := exec.CommandContext(ctx, bin, "-test.run=^TestExecCodexCompactV2$")
		cmd.Dir = work
		cmd.Env = []string{"AICLI_TEST_V2_PROMPT=" + prompt, "PATH=" + os.Getenv("PATH"), "NO_PROXY=*"}
		for _, name := range []string{"HOME", "USERPROFILE", "AICLI_HOME", "LOCALAPPDATA", "APPDATA", "XDG_CONFIG_HOME", "TMP", "TEMP", "TMPDIR"} {
			cmd.Env = append(cmd.Env, name+"="+home)
		}
		require.NoError(test, cmd.Run())
	}
	require.Equal(test, 4, len(requests))
	first, second, compact, resume := <-requests, <-requests, <-requests, <-requests
	for index, row := range []sample{first, second, compact, resume} {
		require.True(test, row.thread == first.thread && row.session == first.session)
		require.Equal(test, index == 3, row.window != first.window)
		data, err := json.Marshal(row.input)
		require.NoError(test, err)
		require.Equal(test, index == 3, strings.Contains(string(data), "pending-question"))
		var triggers, blocks int
		for _, item := range row.input {
			switch item["type"] {
			case "additional_tools":
				test.Fatal("disabled tool surface restored")
			case "compaction_trigger":
				triggers++
			case "compaction":
				blocks++
				require.True(test, item["encrypted_content"] == "fixture-block")
			}
		}
		require.Equal(test, []int{0, 0, 1, 0}[index], triggers)
		require.Equal(test, []int{0, 0, 0, 1}[index], blocks)
	}
	require.Greater(test, len(second.input), len(first.input))
	require.Greater(test, len(compact.input), len(second.input))
	require.True(test, reflect.DeepEqual(first.input, second.input[:len(first.input)]))
	require.True(test, reflect.DeepEqual(second.input, compact.input[:len(second.input)]))
	require.True(test, compact.input[len(compact.input)-1]["type"] == "compaction_trigger")
}
