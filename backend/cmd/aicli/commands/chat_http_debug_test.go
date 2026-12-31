package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
)

func TestFormatRuntimeHTTPDebugEvent_PreservesFingerprintNotPromptLayout(t *testing.T) {
	layout := "base: system.md\ndeveloper: tools.md\nuser: AGENTS.md"
	output := formatRuntimeHTTPDebugEvent(runtimellm.HTTPDebugEvent{
		Source:      "gateway_client",
		Phase:       "request",
		Provider:    "openai",
		Protocol:    "responses",
		Model:       "gpt-5",
		URL:         "https://private-endpoint",
		RequestBody: "private-input", ResponseBodyPreview: "private-response",
		Error: "HTTP 502: private-response", RetryReason: "error: private-response",
		RequestMetadata: map[string]interface{}{
			"prompt_layout": layout,
			"trace_id":      "trace-1",
			"_request_debug": map[string]interface{}{
				"request_sha256":       "req-sha",
				"prompt_layout_sha256": "layout-sha",
				"message_count":        4,
				"prompt_layout_length": len(layout),
			},
		},
	})

	if !strings.Contains(output, "prompt_layout_sha256=layout-sha") {
		t.Fatalf("expected prompt layout fingerprint in output:\n%s", output)
	}
	if !strings.Contains(output, "prompt_layout_length=51") {
		t.Fatalf("expected prompt layout length in output:\n%s", output)
	}
	for _, unsafe := range []string{layout, "prompt_layout=", "request_metadata=", "trace-1", "private-"} {
		require.NotContains(t, output, unsafe)
	}
	require.Contains(t, output, "request_failed")
}

func TestFormatRuntimeHTTPDebugEvent_GeminiAdjacentPrefix(t *testing.T) {
	event := runtimellm.HTTPDebugEvent{
		Phase: "request", Protocol: "gemini", LLMRequestID: "req-2",
		RequestMetadata: map[string]any{
			// Force the compact metadata preview to end before _request_debug.
			"_large": strings.Repeat("x", 5000),
			"_request_debug": map[string]any{
				"contents_count": 5, "contents_sha256": "content-sha", "systemInstruction_sha256": "system-sha",
				"prefix_reason": "input_changed", "prefix_previous_request_id": "req-1",
				"prefix_items": 0, "previous_items": 3,
				"prefix_first_changed_index": 0, "prefix_first_changed_part": 4,
			},
		},
	}
	output := formatRuntimeHTTPDebugEvent(event)
	require.Contains(t, output, "contents_sha256=content-sha")
	require.Contains(t, output, "systemInstruction_sha256=system-sha")
	require.Contains(t, output, "contents_count=5")
	require.Contains(t, output, "llm_request_id=req-2 prefix_previous_request_id=req-1 prefix_reason=input_changed "+
		"prefix_items=0 previous_items=3 prefix_first_changed_index=0 prefix_first_changed_part=4")

	event.RequestMetadata["_request_debug"] = map[string]any{"prefix_reason": "cold", "prefix_items": 0, "previous_items": 0}
	output = formatRuntimeHTTPDebugEvent(event)
	require.Contains(t, output, "prefix_reason=cold prefix_items=0 previous_items=0")
	require.NotContains(t, output, "prefix_previous_request_id")
	require.NotContains(t, output, "prefix_first_changed")
}

func TestFormatRuntimeHTTPDebugEvent_IncludesRetryAttemptAndDelay(t *testing.T) {
	output := formatRuntimeHTTPDebugEvent(runtimellm.HTTPDebugEvent{
		Source:       "provider_wrapper",
		Phase:        "retry",
		Protocol:     "openai",
		Model:        "gpt-5",
		Attempt:      1,
		MaxAttempts:  3,
		Error:        "HTTP 429: rate limit reached",
		RetryReason:  "rate_limit",
		RetryDelayMS: 25,
	})

	if !strings.Contains(output, "attempt=1/3") {
		t.Fatalf("expected attempt label in output:\n%s", output)
	}
	if !strings.Contains(output, "retry_reason=rate_limit") {
		t.Fatalf("expected retry reason in output:\n%s", output)
	}
	if !strings.Contains(output, "next_retry_delay_ms=25") {
		t.Fatalf("expected retry delay in output:\n%s", output)
	}
}

func TestFormatRuntimeHTTPDebugEvent_IncludesWebSocketVerification(t *testing.T) {
	output := formatRuntimeHTTPDebugEvent(runtimellm.HTTPDebugEvent{
		Source:              "provider_wrapper",
		Phase:               "transport",
		Transport:           "websocket",
		TransportEvent:      "completed",
		TransportEventName:  "response.completed",
		TransportReason:     "output_conflict",
		TransportFrameType:  "text",
		TransportFrameCount: 3,
		TransportReadBytes:  512,
		TransportQueue:      &runtimellm.TransportQueueStats{Limit: "events", Depth: 1600, Bytes: 78400, PendingBytes: 49, WaitMS: 23},
		TransportVerified:   true,
		TransportPrewarm:    true,
		Protocol:            "codex",
		Model:               "gpt-6.1-sol",
	})

	for _, want := range []string{
		"transport=websocket",
		"transport_event=completed",
		"transport_event_name=response.completed",
		"transport_reason=output_conflict",
		"transport_frame_count=3",
		"transport_read_bytes=512",
		"queue_limit=events queue_depth=1600 queue_bytes=78400 queue_pending_bytes=49 queue_wait_ms=23",
		"transport_verified=true",
		"transport_prewarm=true",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected %q in output:\n%s", want, output)
		}
	}
}

func TestRuntimeHTTPStartupReporterRoutesWriteFailures(t *testing.T) {
	previous := chatDiagnosticSink.Swap(nil)
	t.Cleanup(func() { chatDiagnosticSink.Store(previous) })
	logger := NewChatLogger("probe", "codex", "test", true, "https://example.com")
	require.NoError(t, logger.SetLogDir(t.TempDir()))
	session := &ChatSession{Logger: logger, runtimeHTTPCapture: &chatRuntimeHTTPCapture{}}
	report := newCodexStartupReporter(session)
	emit := func() {
		report(runtimellm.HTTPDebugEvent{Phase: "transport", TransportPrewarm: true, TransportEvent: "attempt"})
	}

	// A file in place of the artifact directory also fails on Windows and as root.
	dir := logger.RuntimeHTTPArtifactDir()
	require.NoError(t, os.Remove(dir))
	require.NoError(t, os.WriteFile(dir, nil, 0o600))
	require.Contains(t, captureStderr(t, emit), "[runtime HTTP artifact 写入失败]")

	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	session.Surface = ui.NewFixedBottomSurface(ui.NewTerminal())
	session.Surface.EnableForTest(160, 12)
	coord.SetSurface(session.Surface)
	checkNotice := func(want string) {
		t.Helper()
		stderr := captureStderr(t, func() {
			emit()
			coord.waitUIActorIdle()
		})
		require.Empty(t, stderr)
		require.Contains(t, chatDynamicStatusRowText(coord, 160), want)
	}
	checkNotice("[runtime HTTP artifact 写入失败]")

	// Let artifact creation succeed, then fail the separate debug log append.
	require.NoError(t, os.Remove(dir))
	require.NoError(t, os.Remove(logger.DebugLogPath()))
	require.NoError(t, os.Mkdir(logger.DebugLogPath(), 0o700))
	checkNotice("[调试日志写入失败]")
}

func TestRuntimeHTTPStartupReporterIsBoundToOriginalSession(t *testing.T) {
	logger := NewChatLogger("probe", "codex", "test", true, "https://example.com")
	require.NoError(t, logger.SetLogDir(t.TempDir()))
	capture := &chatRuntimeHTTPCapture{}
	session := &ChatSession{Logger: logger, runtimeHTTPCapture: capture}
	report := newCodexStartupReporter(session)
	event := runtimellm.HTTPDebugEvent{
		Phase: "transport", Transport: "websocket", TransportPrewarm: true,
		TransportEvent: "attempt", TransportReason: "initial",
	}
	report(runtimellm.HTTPDebugEvent{Phase: "request", RequestBody: "private-prompt"})
	report(event)
	oldDir, oldLog := logger.RuntimeHTTPArtifactDir(), logger.DebugLogPath()
	paths, err := filepath.Glob(filepath.Join(oldDir, "*.json"))
	require.NoError(t, err)
	require.Len(t, paths, 1)
	before, err := os.ReadFile(oldLog)
	require.NoError(t, err)
	require.Contains(t, string(before), "transport_prewarm=true")
	require.NotContains(t, string(before), "private-prompt")

	require.NoError(t, logger.RotateSessionWithID("session_20261229000001_newprobe"))
	newDir := currentRuntimeHTTPArtifactDir(session)
	require.NotEqual(t, oldDir, newDir)
	capture.SetArtifactDir(newDir)
	event.TransportEvent = "completed"
	report(event)
	require.Equal(t, newDir, capture.Snapshot().ArtifactDir)
	paths, err = filepath.Glob(filepath.Join(newDir, "*.json"))
	require.NoError(t, err)
	require.Empty(t, paths)
	after, err := os.ReadFile(oldLog)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestRuntimeHTTPHandshakeDiagnosticsRedactTextAndJSON(t *testing.T) {
	logger := NewChatLogger("test", "codex", "test", false, "https://example.com")
	require.NoError(t, logger.SetLogDir(t.TempDir()))
	session := &ChatSession{Logger: logger, HTTPDebug: true, runtimeHTTPCapture: &chatRuntimeHTTPCapture{}}
	report := newRuntimeHTTPDebugReporter(session)
	event := runtimellm.HTTPDebugEvent{
		Phase: "transport", Transport: "websocket", TransportEvent: "failed",
		FailureStage: "handshake", ProxyRoute: "environment", ResponseStatusCode: 403,
		ErrorCode: "websocket_handshake_forbidden", Error: "403 canaryPeer via http://canaryUser@canaryProxy.invalid",
		URL: "wss://example.com/?q=canaryQuery", RequestBody: "canaryPrompt",
		ResponseBodyRaw: []byte(`{"message":"canaryBody"}`), ResponseBodyPreview: "canaryText",
	}
	report(event)
	// These would pass an ordinary token regexp. Neither is a local enum.
	event.FailureStage, event.ProxyRoute = "canaryStage", "canaryProxy.invalid:8080"
	report(event)
	log, err := os.ReadFile(logger.DebugLogPath())
	require.NoError(t, err)
	for _, field := range []string{"failure_stage=handshake", "proxy_route=environment", "response_status=403", "websocket_handshake_forbidden"} {
		require.Contains(t, string(log), field)
	}
	require.NotContains(t, string(log), "canary")
	require.NotContains(t, string(log), "request_failed")
	paths, err := filepath.Glob(filepath.Join(logger.RuntimeHTTPArtifactDir(), "*_transport_*.json"))
	require.NoError(t, err)
	require.Len(t, paths, 2)
	for i, path := range paths {
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "canary")
		var fields map[string]any
		require.NoError(t, json.Unmarshal(raw, &fields))
		require.Equal(t, "websocket_handshake_forbidden", fields["error_code"])
		if i == 0 {
			require.Equal(t, "handshake", fields["failure_stage"])
			require.Equal(t, "environment", fields["proxy_route"])
		}
	}
}

func TestRuntimeHTTPDebugReporterPersistsTransportWithoutVerboseHTTP(t *testing.T) {
	logger := NewChatLogger("mdkj", "codex", "gpt-6.1-sol", false, "https://example.com")
	require.NoError(t, logger.SetLogDir(t.TempDir()))
	session := &ChatSession{
		ProviderName: "mdkj", Model: "gpt-6.1-sol", Logger: logger,
		runtimeHTTPCapture: &chatRuntimeHTTPCapture{},
	}
	report := newRuntimeHTTPDebugReporter(session)
	report(runtimellm.HTTPDebugEvent{Phase: "request", RequestBody: "private-prompt"})
	report(runtimellm.HTTPDebugEvent{
		Phase: "transport", Source: "provider_wrapper", Protocol: "codex", Model: session.Model,
		Transport: "websocket", TransportEvent: "fallback", ProviderRequestID: "req-1",
		ResponseStatusCode: 426, Error: "WebSocket handshake returned HTTP 426 Upgrade Required",
	})
	report(runtimellm.HTTPDebugEvent{Phase: "transport", Transport: "http", TransportEvent: "selected"})
	report(runtimellm.HTTPDebugEvent{Phase: "response", ResponseStatusCode: 200, ResponseBodyPreview: "private-response"})

	snapshot := session.runtimeHTTPCapture.Snapshot()
	require.Empty(t, snapshot.ErrorText)
	require.Equal(t, 200, snapshot.ResponseStatus)
	require.Equal(t, "001_request_runtime.json", filepath.Base(snapshot.RequestArtifactPath))
	require.Equal(t, "001_response_runtime.json", filepath.Base(snapshot.ResponseArtifactPath))
	log, err := os.ReadFile(logger.DebugLogPath())
	require.NoError(t, err)
	require.Contains(t, string(log), "transport=websocket transport_event=fallback provider=mdkj")
	require.Contains(t, string(log), "request_id=req-1 response_status=426")
	require.Contains(t, string(log), "transport=http transport_event=selected")
	require.NotContains(t, string(log), "transport_verified=true")
	require.NotContains(t, string(log), "private-")

	paths, err := filepath.Glob(filepath.Join(logger.RuntimeHTTPArtifactDir(), "*_transport_*.json"))
	require.NoError(t, err)
	require.Len(t, paths, 2)
	raw, err := os.ReadFile(paths[0])
	require.NoError(t, err)
	var event runtimellm.HTTPDebugEvent
	require.NoError(t, json.Unmarshal(raw, &event))
	require.Equal(t, "fallback", event.TransportEvent)
	require.Equal(t, 426, event.ResponseStatusCode)
	require.Equal(t, "req-1", event.ProviderRequestID)
	require.False(t, event.TransportVerified)
}
