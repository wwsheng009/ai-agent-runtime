package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
)

func TestWriteRuntimeHTTPArtifact_PersistsRawBodiesAndTracksLatestPaths(t *testing.T) {
	sessionDir := t.TempDir()
	session := &ChatSession{
		SessionDir:         sessionDir,
		RuntimeSession:     &runtimechat.Session{ID: "session-1", State: runtimechat.StateActive},
		runtimeHTTPCapture: &chatRuntimeHTTPCapture{},
	}

	requestPath, err := writeRuntimeHTTPArtifact(session, runtimellm.HTTPDebugEvent{
		Source:   "gateway_client",
		Phase:    "request",
		Provider: "nvidia",
		Protocol: "openai",
		Model:    "z-ai/glm4.7",
		Method:   "POST",
		URL:      "https://example.com/v1/chat/completions",
		RequestMetadata: map[string]interface{}{
			"trace_id": "trace-1",
			"tool_availability": map[string]interface{}{
				"requires_active_team_run": []string{"team_task_spec"},
			},
		},
		RequestBodyBytes: len(`{"messages":[{"role":"user","content":"hello"}]}`),
		RequestBodyRaw:   []byte(`{"messages":[{"role":"user","content":"hello"}]}`),
	})
	if err != nil {
		t.Fatalf("write request artifact: %v", err)
	}

	responseBody := "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>ls</tool_call>\"}}]}\n\n"
	responsePath, err := writeRuntimeHTTPArtifact(session, runtimellm.HTTPDebugEvent{
		Source:              "gateway_client",
		Phase:               "response",
		Provider:            "nvidia",
		Protocol:            "openai",
		Model:               "z-ai/glm4.7",
		Method:              "POST",
		URL:                 "https://example.com/v1/chat/completions",
		ResponseStatusCode:  200,
		ResponseBodyBytes:   len(responseBody),
		ResponseBodyPreview: responseBody,
		ResponseBodyRaw:     []byte(responseBody),
	})
	if err != nil {
		t.Fatalf("write response artifact: %v", err)
	}

	expectedDir := filepath.Join(sessionDir, "session-1.artifacts", "runtime-http")
	if requestPath != filepath.Join(expectedDir, "001_request_gateway_client.json") {
		t.Fatalf("unexpected request path: %s", requestPath)
	}
	if responsePath != filepath.Join(expectedDir, "001_response_gateway_client.json") {
		t.Fatalf("unexpected response path: %s", responsePath)
	}

	responseData, err := os.ReadFile(responsePath)
	if err != nil {
		t.Fatalf("read response artifact: %v", err)
	}
	var envelope runtimeHTTPArtifactEnvelope
	if err := json.Unmarshal(responseData, &envelope); err != nil {
		t.Fatalf("unmarshal response artifact: %v", err)
	}
	if envelope.Sequence != 1 || envelope.Phase != "response" {
		t.Fatalf("unexpected response envelope: %+v", envelope)
	}
	if envelope.BodyFormat != "text" || envelope.BodyText != responseBody {
		t.Fatalf("expected full SSE response body, got %+v", envelope)
	}

	requestData, err := os.ReadFile(requestPath)
	if err != nil {
		t.Fatalf("read request artifact: %v", err)
	}
	var requestEnvelope runtimeHTTPArtifactEnvelope
	if err := json.Unmarshal(requestData, &requestEnvelope); err != nil {
		t.Fatalf("unmarshal request artifact: %v", err)
	}
	if requestEnvelope.RequestMetadata["trace_id"] != "trace-1" {
		t.Fatalf("expected request trace metadata, got %+v", requestEnvelope.RequestMetadata)
	}
	availability, ok := requestEnvelope.RequestMetadata["tool_availability"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected tool_availability metadata, got %+v", requestEnvelope.RequestMetadata["tool_availability"])
	}
	requires, ok := availability["requires_active_team_run"].([]interface{})
	if !ok || len(requires) != 1 || requires[0] != "team_task_spec" {
		t.Fatalf("unexpected requires_active_team_run metadata: %+v", availability["requires_active_team_run"])
	}

	snapshot := session.runtimeHTTPCapture.Snapshot()
	if snapshot.ArtifactDir != expectedDir {
		t.Fatalf("unexpected artifact dir snapshot: %+v", snapshot)
	}
	if snapshot.RequestArtifactPath != requestPath || snapshot.ResponseArtifactPath != responsePath {
		t.Fatalf("unexpected artifact paths snapshot: %+v", snapshot)
	}
}

func TestWriteRuntimeHTTPArtifactUsesSessionHTTPDirAndKeepsOrderAcrossRestart(t *testing.T) {
	logger := NewChatLogger("codex_ee", "codex", "gpt-5.2-code", false, "https://example.com")
	if err := logger.SetLogDir(t.TempDir()); err != nil {
		t.Fatalf("set log dir: %v", err)
	}
	session := &ChatSession{
		RuntimeSession:     &runtimechat.Session{ID: "session-1", State: runtimechat.StateActive},
		Logger:             logger,
		runtimeHTTPCapture: &chatRuntimeHTTPCapture{},
	}

	requestPath, err := writeRuntimeHTTPArtifact(session, runtimellm.HTTPDebugEvent{
		Source: "gateway_client",
		Phase:  "request",
		Method: "POST",
		URL:    "https://example.com/v1/chat/completions",
	})
	if err != nil {
		t.Fatalf("write request artifact: %v", err)
	}

	wantDir := filepath.Join(logger.SessionDirPath(), "http")
	if got := logger.RuntimeHTTPArtifactDir(); got != wantDir {
		t.Fatalf("unexpected session HTTP artifact dir: got %q want %q", got, wantDir)
	}
	if filepath.Dir(requestPath) != wantDir {
		t.Fatalf("request artifact must live in session http dir: %q", requestPath)
	}
	if filepath.Base(requestPath) != "001_request_gateway_client.json" {
		t.Fatalf("unexpected first request artifact name: %q", filepath.Base(requestPath))
	}

	// 模拟进程重启/会话恢复：新的 capture 必须沿用目录内已有序号，按序追加而不是覆盖。
	restarted := &ChatSession{
		RuntimeSession:     &runtimechat.Session{ID: "session-1", State: runtimechat.StateActive},
		Logger:             logger,
		runtimeHTTPCapture: &chatRuntimeHTTPCapture{},
	}
	nextPath, err := writeRuntimeHTTPArtifact(restarted, runtimellm.HTTPDebugEvent{
		Source: "gateway_client",
		Phase:  "request",
		Method: "POST",
		URL:    "https://example.com/v1/chat/completions",
	})
	if err != nil {
		t.Fatalf("write second request artifact: %v", err)
	}
	if filepath.Base(nextPath) != "002_request_gateway_client.json" {
		t.Fatalf("expected ordered request artifact after restart, got %q", filepath.Base(nextPath))
	}
	entries, err := os.ReadDir(wantDir)
	if err != nil {
		t.Fatalf("read session http dir: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected two request artifacts, got %d", len(entries))
	}
}

func TestRuntimeHTTPArtifactResumeAfterLongWebSocketSession(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{
		"999_request_provider_wrapper.json",
		"1430_response_provider_wrapper.json",
		"1563_transport_provider_wrapper.json",
		"1564_transport_provider_wrapper.json.bak",
		"0000-not-an-artifact.json",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	capture := new(chatRuntimeHTTPCapture)
	capture.SetArtifactDir(dir)
	for _, event := range []struct {
		phase string
		want  int
	}{{"request", 1564}, {"transport", 1565}, {"response", 1564}} {
		path, seq := capture.NextArtifactPath(dir, event.phase, "provider_wrapper")
		if seq != event.want || filepath.Base(path) != fmt.Sprintf("%d_%s_provider_wrapper.json", event.want, event.phase) {
			t.Fatalf("resumed %s at %d (%s), want %d", event.phase, seq, path, event.want)
		}
	}
}

func TestBuildRuntimeHTTPArtifactEnvelopeMarksBoundedBody(t *testing.T) {
	envelope := buildRuntimeHTTPArtifactEnvelope(1, runtimellm.HTTPDebugEvent{
		Phase:             "request",
		LogicalTurnID:     "turn-1",
		LLMRequestID:      "request-1",
		RetryAttemptID:    "attempt-1",
		ProviderRequestID: "provider-request-1",
		StreamID:          "stream-1",
		ErrorCode:         "STREAM_INTERRUPTED",
		RequestBodyBytes:  4096,
		RequestBodyRaw:    []byte(`{"bounded":true}`),
	})
	if !envelope.BodyTruncated || envelope.BodyBytes != 4096 {
		t.Fatalf("expected original body size and truncation marker, got %+v", envelope)
	}
	if envelope.BodyCapturedBytes != len(`{"bounded":true}`) {
		t.Fatalf("unexpected captured body size: %+v", envelope)
	}
	if envelope.LogicalTurnID != "turn-1" || envelope.LLMRequestID != "request-1" ||
		envelope.RetryAttemptID != "attempt-1" || envelope.ProviderRequestID != "provider-request-1" ||
		envelope.StreamID != "stream-1" {
		t.Fatalf("expected top-level correlation ids, got %+v", envelope)
	}
	if envelope.ErrorCode != "STREAM_INTERRUPTED" {
		t.Fatalf("expected structured error code, got %+v", envelope)
	}
}

func TestBuildRuntimeHTTPArtifactEnvelopePersistsWebSocketLifecycle(t *testing.T) {
	queue := runtimellm.TransportQueueStats{Limit: "bytes", Depth: 2, Bytes: 32 << 20, PendingBytes: 64, WaitMS: 52}
	envelope := buildRuntimeHTTPArtifactEnvelope(2, runtimellm.HTTPDebugEvent{
		Source:              "provider_wrapper",
		Phase:               "transport",
		Transport:           "websocket",
		TransportEvent:      "completed",
		TransportEventName:  "response.completed",
		TransportReason:     "output_conflict",
		HasPreviousID:       true,
		TransportFrameType:  "text",
		TransportFrameBytes: 64,
		TransportFrameCount: 3,
		TransportReadBytes:  256,
		TransportQueue:      &queue,
		TransportVerified:   true,
		TransportPrewarm:    true,
	})
	if envelope.Transport != "websocket" ||
		envelope.TransportEvent != "completed" ||
		envelope.TransportEventName != "response.completed" ||
		envelope.TransportReason != "output_conflict" || envelope.HasPreviousID == nil || !*envelope.HasPreviousID ||
		envelope.TransportFrameType != "text" ||
		envelope.TransportFrameBytes != 64 ||
		envelope.TransportFrameCount != 3 ||
		envelope.TransportReadBytes != 256 ||
		envelope.TransportQueue == nil || *envelope.TransportQueue != queue ||
		!envelope.TransportVerified || !envelope.TransportPrewarm {
		t.Fatalf("unexpected WebSocket artifact metadata: %+v", envelope)
	}
}

func TestRuntimeHTTPArtifactPreviousIDPresence(t *testing.T) {
	for _, tc := range []struct {
		event   string
		hasID   bool
		present bool
	}{
		{"attempt", false, false},
		{"write_succeeded", false, true},
		{"write_succeeded", true, true},
		{"incremental", true, true},
	} {
		data, err := json.Marshal(buildRuntimeHTTPArtifactEnvelope(1, runtimellm.HTTPDebugEvent{
			Phase: "transport", Transport: "websocket", TransportEvent: tc.event, HasPreviousID: tc.hasID,
		}))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		value, present := fields["has_previous_id"]
		if present != tc.present || present && value != tc.hasID {
			t.Fatalf("%s has_previous_id = %v (present %t)", tc.event, value, present)
		}
	}
}

func TestBuildRuntimeHTTPArtifactEnvelopePersistsRequestedAndEffectiveRoute(t *testing.T) {
	envelope := buildRuntimeHTTPArtifactEnvelope(1, runtimellm.HTTPDebugEvent{
		RequestMetadata: map[string]interface{}{
			"route": map[string]interface{}{
				"requested_provider":         "configured-alias",
				"effective_provider":         "canonical-provider",
				"requested_model":            "friendly-model",
				"effective_model":            "canonical-model",
				"requested_reasoning_effort": "xhigh",
				"effective_reasoning_effort": "high",
				"requested_permission_mode":  "plan",
				"effective_permission_mode":  "plan",
				"route_warnings":             []string{"explicit_reasoning_override_denied"},
				"fallback_used":              true,
				"fallback_reason":            "route_policy",
			},
		},
	})
	if envelope.RequestedProvider != "configured-alias" || envelope.EffectiveProvider != "canonical-provider" ||
		envelope.RequestedModel != "friendly-model" || envelope.EffectiveModel != "canonical-model" {
		t.Fatalf("unexpected provider/model route metadata: %+v", envelope)
	}
	if envelope.RequestedReasoningEffort != "xhigh" || envelope.EffectiveReasoningEffort != "high" ||
		envelope.RequestedPermissionMode != "plan" || envelope.EffectivePermissionMode != "plan" {
		t.Fatalf("unexpected reasoning/permission route metadata: %+v", envelope)
	}
	if !envelope.FallbackUsed || envelope.FallbackReason != "route_policy" || len(envelope.RouteWarnings) != 1 {
		t.Fatalf("unexpected route warning metadata: %+v", envelope)
	}
}

func TestWithRuntimeHTTPRouteMetadataUsesCurrentSessionRouteWithoutMutatingInput(t *testing.T) {
	input := map[string]interface{}{"trace_id": "trace-1"}
	session := &ChatSession{
		ProviderName:             "canonical-provider",
		Model:                    "canonical-model",
		ReasoningEffort:          "high",
		RequestedProvider:        "configured-alias",
		EffectiveProvider:        "canonical-provider",
		RequestedModel:           "friendly-model",
		EffectiveModel:           "canonical-model",
		RequestedReasoningEffort: "xhigh",
		EffectiveReasoningEffort: "high",
		RequestedPermissionMode:  "plan",
		EffectivePermissionMode:  "plan",
		RouteWarnings:            []string{"explicit_reasoning_override_denied"},
		FallbackUsed:             true,
		FallbackReason:           "route_policy",
	}

	metadata := withRuntimeHTTPRouteMetadata(input, session)
	if _, exists := input["route"]; exists {
		t.Fatal("expected input metadata to remain unchanged")
	}
	if metadata["trace_id"] != "trace-1" {
		t.Fatalf("expected existing metadata to be retained, got %+v", metadata)
	}
	route, ok := metadata["route"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected route metadata object, got %#v", metadata["route"])
	}
	if route["requested_provider"] != "configured-alias" || route["effective_provider"] != "canonical-provider" ||
		route["requested_model"] != "friendly-model" || route["effective_model"] != "canonical-model" {
		t.Fatalf("unexpected provider/model route metadata: %+v", route)
	}
	if route["requested_reasoning_effort"] != "xhigh" || route["effective_reasoning_effort"] != "high" ||
		route["fallback_used"] != true || route["fallback_reason"] != "route_policy" {
		t.Fatalf("unexpected reasoning/fallback route metadata: %+v", route)
	}
}

func TestPruneRuntimeHTTPArtifactsEnforcesCountAndByteBudgets(t *testing.T) {
	dir := t.TempDir()
	baseTime := time.Now().Add(-time.Hour)
	for index := 1; index <= 5; index++ {
		path := filepath.Join(dir, fmt.Sprintf("%03d_request_runtime.json", index))
		if err := os.WriteFile(path, []byte("12345678"), 0644); err != nil {
			t.Fatalf("write artifact: %v", err)
		}
		stamp := baseTime.Add(time.Duration(index) * time.Second)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatalf("set artifact timestamp: %v", err)
		}
	}
	if err := pruneRuntimeHTTPArtifacts(dir, 3, 20); err != nil {
		t.Fatalf("prune artifacts: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read artifact directory: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	want := []string{"004_request_runtime.json", "005_request_runtime.json"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("expected newest artifacts %v, got %v", want, names)
	}
}
