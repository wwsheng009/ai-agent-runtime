package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
)

func TestFormatRuntimeHTTPDebugEvent_SurfacesPromptLayoutSeparately(t *testing.T) {
	layout := "base: system.md\ndeveloper: tools.md\nuser: AGENTS.md"
	output := formatRuntimeHTTPDebugEvent(runtimellm.HTTPDebugEvent{
		Source:   "gateway_client",
		Phase:    "request",
		Provider: "openai",
		Protocol: "responses",
		Model:    "gpt-5",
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
	if !strings.Contains(output, "[http-debug/runtime] prompt_layout="+layout) {
		t.Fatalf("expected prompt layout preview line in output:\n%s", output)
	}
	if !strings.Contains(output, "\"prompt_layout\":\"[omitted:51 chars]\"") {
		t.Fatalf("expected prompt layout placeholder in request metadata:\n%s", output)
	}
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
		TransportFrameType:  "text",
		TransportFrameCount: 3,
		TransportReadBytes:  512,
		TransportVerified:   true,
		Protocol:            "codex",
		Model:               "gpt-6.1-sol",
	})

	for _, want := range []string{
		"transport=websocket",
		"transport_event=completed",
		"transport_event_name=response.completed",
		"transport_frame_count=3",
		"transport_read_bytes=512",
		"transport_verified=true",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected %q in output:\n%s", want, output)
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
