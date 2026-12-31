package commands

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryredact"
)

const (
	runtimeHTTPArtifactMaxFiles = 256
	runtimeHTTPArtifactMaxBytes = 64 * 1024 * 1024
)

type runtimeHTTPArtifactEnvelope struct {
	Sequence                 int             `json:"sequence"`
	CapturedAt               string          `json:"captured_at"`
	Source                   string          `json:"source,omitempty"`
	Phase                    string          `json:"phase,omitempty"`
	Transport                string          `json:"transport,omitempty"`
	TransportEvent           string          `json:"transport_event,omitempty"`
	TransportEventName       string          `json:"transport_event_name,omitempty"`
	TransportReason          string          `json:"transport_reason,omitempty"`
	HasPreviousID            *bool           `json:"has_previous_id,omitempty"`
	TransportFrameType       string          `json:"transport_frame_type,omitempty"`
	TransportFrameBytes      int             `json:"transport_frame_bytes,omitempty"`
	TransportFrameCount      int             `json:"transport_frame_count,omitempty"`
	TransportReadBytes       int             `json:"transport_read_bytes,omitempty"`
	TransportVerified        bool            `json:"transport_verified,omitempty"`
	TransportPrewarm         bool            `json:"transport_prewarm,omitempty"`
	Provider                 string          `json:"provider,omitempty"`
	Protocol                 string          `json:"protocol,omitempty"`
	Model                    string          `json:"model,omitempty"`
	Attempt                  int             `json:"attempt,omitempty"`
	MaxAttempts              int             `json:"max_attempts,omitempty"`
	Method                   string          `json:"method,omitempty"`
	ResponseStatusCode       int             `json:"response_status_code,omitempty"`
	FailureStage             string          `json:"failure_stage,omitempty"`
	ProxyRoute               string          `json:"proxy_route,omitempty"`
	RetryReason              string          `json:"retry_reason,omitempty"`
	ErrorCode                string          `json:"error_code,omitempty"`
	RetryDelayMS             int64           `json:"retry_delay_ms,omitempty"`
	LogicalTurnID            string          `json:"logical_turn_id,omitempty"`
	LLMRequestID             string          `json:"llm_request_id,omitempty"`
	RetryAttemptID           string          `json:"retry_attempt_id,omitempty"`
	ProviderRequestID        string          `json:"provider_request_id,omitempty"`
	StreamID                 string          `json:"stream_id,omitempty"`
	RequestedProvider        string          `json:"requested_provider,omitempty"`
	EffectiveProvider        string          `json:"effective_provider,omitempty"`
	RequestedModel           string          `json:"requested_model,omitempty"`
	EffectiveModel           string          `json:"effective_model,omitempty"`
	RequestedReasoningEffort string          `json:"requested_reasoning_effort,omitempty"`
	EffectiveReasoningEffort string          `json:"effective_reasoning_effort,omitempty"`
	RequestedPermissionMode  string          `json:"requested_permission_mode,omitempty"`
	EffectivePermissionMode  string          `json:"effective_permission_mode,omitempty"`
	RouteWarnings            []string        `json:"route_warnings,omitempty"`
	FallbackUsed             bool            `json:"fallback_used,omitempty"`
	FallbackReason           string          `json:"fallback_reason,omitempty"`
	BodyBytes                int             `json:"body_bytes,omitempty"`
	BodyCapture              string          `json:"body_capture,omitempty"`
	BodyCapturedBytes        int             `json:"body_captured_bytes,omitempty"`
	BodyTruncated            bool            `json:"body_truncated,omitempty"`
	BodyFormat               string          `json:"body_format,omitempty"`
	BodyJSON                 json.RawMessage `json:"body_json,omitempty"`
	BodyText                 string          `json:"body_text,omitempty"`

	TransportQueue *runtimellm.TransportQueueStats `json:"transport_queue,omitempty"`
}

func writeRuntimeHTTPArtifact(session *ChatSession, event runtimellm.HTTPDebugEvent) (string, error) {
	if session == nil || session.runtimeHTTPCapture == nil {
		return "", nil
	}
	dir := currentRuntimeHTTPArtifactDir(session)
	if strings.TrimSpace(dir) == "" {
		return "", nil
	}
	session.runtimeHTTPCapture.SetArtifactDir(dir)
	return writeRuntimeHTTPArtifactInDir(session.runtimeHTTPCapture, dir, event, session.HTTPDebug)
}

func writeRuntimeHTTPArtifactInDir(capture *chatRuntimeHTTPCapture, dir string, event runtimellm.HTTPDebugEvent, debug bool) (string, error) {
	switch event.Phase {
	case "request", "response", "transport", "retry":
	default:
		return "", nil
	}
	event.Source = httpDiagnosticToken(event.Source)
	path, sequence := capture.NextArtifactPath(dir, event.Phase, event.Source)
	if path == "" {
		return "", nil
	}

	envelope := buildRuntimeHTTPArtifactEnvelope(sequence, event)
	written, err := runtimeHTTPLogs.write(path, envelope, event, debug, time.Now())
	if err != nil || !written {
		return "", err
	}
	capture.RecordArtifactPath(event.Phase, path)
	return path, nil
}

func buildRuntimeHTTPArtifactEnvelope(sequence int, event runtimellm.HTTPDebugEvent) runtimeHTTPArtifactEnvelope {
	route := runtimeHTTPArtifactRouteMetadata(event.RequestMetadata)
	event = httpDiagnosticEvent(event)
	envelope := runtimeHTTPArtifactEnvelope{
		Sequence:            sequence,
		CapturedAt:          time.Now().Format(time.RFC3339Nano),
		Source:              strings.TrimSpace(event.Source),
		Phase:               strings.TrimSpace(event.Phase),
		Transport:           strings.TrimSpace(event.Transport),
		TransportEvent:      strings.TrimSpace(event.TransportEvent),
		TransportEventName:  strings.TrimSpace(event.TransportEventName),
		TransportReason:     event.TransportReason,
		TransportFrameType:  strings.TrimSpace(event.TransportFrameType),
		TransportFrameBytes: event.TransportFrameBytes,
		TransportFrameCount: event.TransportFrameCount,
		TransportReadBytes:  event.TransportReadBytes,
		TransportQueue:      event.TransportQueue,
		TransportVerified:   event.TransportVerified,
		TransportPrewarm:    event.TransportPrewarm,
		Provider:            strings.TrimSpace(event.Provider),
		Protocol:            strings.TrimSpace(event.Protocol),
		Model:               strings.TrimSpace(event.Model),
		Attempt:             event.Attempt,
		MaxAttempts:         event.MaxAttempts,
		Method:              strings.TrimSpace(event.Method),
		ResponseStatusCode:  event.ResponseStatusCode,
		FailureStage:        event.FailureStage,
		ProxyRoute:          string(event.ProxyRoute),
		RetryReason:         event.RetryReason,
		ErrorCode:           event.ErrorCode,
		RetryDelayMS:        event.RetryDelayMS,
		LogicalTurnID:       strings.TrimSpace(event.LogicalTurnID),
		LLMRequestID:        strings.TrimSpace(event.LLMRequestID),
		RetryAttemptID:      strings.TrimSpace(event.RetryAttemptID),
		ProviderRequestID:   strings.TrimSpace(event.ProviderRequestID),
		StreamID:            strings.TrimSpace(event.StreamID),
	}
	// A confirmed full write must be distinguishable from older captures
	// that didn't report whether response.create carried a previous ID.
	if event.HasPreviousID || envelope.TransportEvent == "write_succeeded" {
		hasPreviousID := event.HasPreviousID
		envelope.HasPreviousID = &hasPreviousID
	}
	if route != nil {
		envelope.RequestedProvider = route.RequestedProvider
		envelope.EffectiveProvider = route.EffectiveProvider
		envelope.RequestedModel = route.RequestedModel
		envelope.EffectiveModel = route.EffectiveModel
		envelope.RequestedReasoningEffort = route.RequestedReasoningEffort
		envelope.EffectiveReasoningEffort = route.EffectiveReasoningEffort
		envelope.RequestedPermissionMode = route.RequestedPermissionMode
		envelope.EffectivePermissionMode = route.EffectivePermissionMode
		for _, warning := range route.RouteWarnings {
			if code := httpDiagnosticToken(warning); code != "" && len(envelope.RouteWarnings) < 8 {
				envelope.RouteWarnings = append(envelope.RouteWarnings, code)
			}
		}
		envelope.FallbackUsed = route.FallbackUsed
		envelope.FallbackReason = httpDiagnosticToken(route.FallbackReason)
	}
	if event.Error != "" && envelope.ErrorCode == "" {
		envelope.ErrorCode = "request_failed"
	}
	switch envelope.Phase {
	case "request":
		envelope.BodyBytes = event.RequestBodyBytes
	case "response":
		envelope.BodyBytes = event.ResponseBodyBytes
	}
	if envelope.Phase == "request" || envelope.Phase == "response" {
		envelope.BodyCapture = "empty"
		if envelope.BodyBytes > 0 {
			envelope.BodyCapture = "not_captured"
		}
	}
	return envelope
}

type runtimeHTTPRouteMetadata struct {
	RequestedProvider        string
	EffectiveProvider        string
	RequestedModel           string
	EffectiveModel           string
	RequestedReasoningEffort string
	EffectiveReasoningEffort string
	RequestedPermissionMode  string
	EffectivePermissionMode  string
	RouteWarnings            []string
	FallbackUsed             bool
	FallbackReason           string
}

func runtimeHTTPArtifactRouteMetadata(metadata map[string]interface{}) *runtimeHTTPRouteMetadata {
	if len(metadata) == 0 {
		return nil
	}
	route, _ := metadata["route"].(map[string]interface{})
	if len(route) == 0 {
		return nil
	}
	field := func(key string) string {
		value, _ := route[key].(string)
		return httpDiagnosticLabel(value)
	}
	result := &runtimeHTTPRouteMetadata{
		RequestedProvider:        field("requested_provider"),
		EffectiveProvider:        field("effective_provider"),
		RequestedModel:           field("requested_model"),
		EffectiveModel:           field("effective_model"),
		RequestedReasoningEffort: field("requested_reasoning_effort"),
		EffectiveReasoningEffort: field("effective_reasoning_effort"),
		RequestedPermissionMode:  field("requested_permission_mode"),
		EffectivePermissionMode:  field("effective_permission_mode"),
		FallbackReason:           field("fallback_reason"),
	}
	result.FallbackUsed, _ = route["fallback_used"].(bool)
	switch warnings := route["route_warnings"].(type) {
	case []string:
		result.RouteWarnings = append([]string(nil), warnings...)
	case []interface{}:
		for _, warning := range warnings {
			if text, ok := warning.(string); ok {
				result.RouteWarnings = append(result.RouteWarnings, text)
			}
		}
	}
	return result
}

var diagnosticCode = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
var diagnosticLabel = regexp.MustCompile(`^[\p{L}\p{N}_.:/@+-]{1,192}$`)

func httpDiagnosticLabel(s string) string {
	s = strings.TrimSpace(s)
	if !diagnosticLabel.MatchString(s) || strings.Contains(s, "://") || memoryredact.DetectSecret(s) != "" {
		return ""
	}
	return s
}

func httpDiagnosticToken(s string) string {
	if !diagnosticCode.MatchString(s) || memoryredact.DetectSecret(s) != "" {
		return ""
	}
	return s
}

// Failure stages are local enums (AttemptOutcome.Stage). An arbitrary token
// from an upstream or a test can still look like a valid identifier, so keep
// only known values instead of relying on the generic token filter.
func httpDiagnosticFailureStage(s string) string {
	switch s {
	case "handshake", "encode", "write", "read", "protocol", "terminal",
		"cancel", "validate", "queue", "http", "fallback":
		return s
	default:
		return ""
	}
}

// Never fall back to a preview, a partial JSON document or an unstructured
// stream: these cannot be reliably redacted by key before persistence.
func (e *runtimeHTTPArtifactEnvelope) captureJSON(event runtimellm.HTTPDebugEvent) {
	if e.BodyCapture != "not_captured" {
		return
	}
	body := event.RequestBodyRaw
	if e.Phase == "response" {
		body = event.ResponseBodyRaw
	}
	if len(body) != e.BodyBytes {
		e.BodyCapture = "incomplete"
		return
	}
	var doc map[string]any
	if len(body) > 256<<10 || json.Unmarshal(body, &doc) != nil || doc == nil {
		e.BodyCapture = "unsupported"
		return
	}
	data, err := json.Marshal(redactDiagnosticJSON(doc, 0))
	if err != nil {
		return
	}
	e.BodyCapture = "redacted"
	if len(data) > aicliRuntimeHTTPDebugBodyLimit {
		e.BodyText = truncateUTF8ByteSlice(data, aicliRuntimeHTTPDebugBodyLimit)
		e.BodyFormat, e.BodyTruncated = "text", true
		e.BodyCapturedBytes = len(e.BodyText)
		return
	}
	e.BodyJSON, e.BodyFormat, e.BodyCapturedBytes = data, "json", len(data)
}

func currentRuntimeHTTPArtifactDir(session *ChatSession) string {
	if session == nil {
		return ""
	}
	if session.Logger != nil {
		if dir := session.Logger.RuntimeHTTPArtifactDir(); dir != "" {
			return resolveAbsoluteChatPath(dir)
		}
	}
	artifactRoot := currentRuntimeSessionArtifactRoot(session)
	if artifactRoot == "" {
		return ""
	}
	return resolveAbsoluteChatPath(filepath.Join(artifactRoot, "runtime-http"))
}

func currentChatLogFile(session *ChatSession) string {
	if session == nil || session.Logger == nil {
		return ""
	}
	return resolveAbsoluteChatPath(session.Logger.SessionLogPath())
}

func currentDebugLogFile(session *ChatSession) string {
	if session == nil || session.Logger == nil {
		return ""
	}
	return resolveAbsoluteChatPath(session.Logger.DebugLogPath())
}

func firstNonZero(values ...int) int {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

var sensitiveDiagnosticField = regexp.MustCompile(`(?i)authorization|cookie|password|passwd|pwd|secret|token|api[_-]?key|private[_-]?key|credential|signature|headers|image|base64|arguments|url|encrypted_content`)

func redactDiagnosticJSON(value any, depth int) any {
	if depth >= 16 {
		return "[omitted]"
	}
	switch v := value.(type) {
	case string:
		redacted, _ := memoryredact.Redact(v)
		return redacted
	case map[string]any:
		for key, item := range v {
			if memoryredact.DetectSecret(key) != "" {
				delete(v, key)
			} else if sensitiveDiagnosticField.MatchString(key) {
				v[key] = "[redacted]"
			} else {
				v[key] = redactDiagnosticJSON(item, depth+1)
			}
		}
	case []any:
		for i, item := range v {
			v[i] = redactDiagnosticJSON(item, depth+1)
		}
	}
	return value
}
