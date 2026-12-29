package adapter

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wwsheng009/ai-agent-runtime/internal/memoryredact"
)

const maxCodexPublicErrorRunes = 512

var (
	codexANSIRegexp      = regexp.MustCompile(`\x1b(?:\][^\x07\x1b]*(?:\x07|\x1b\\)|\[[0-?]*[ -/]*[@-~])`)
	codexBearerRegexp    = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{4,}`)
	codexReferenceRegexp = regexp.MustCompile(`(?i)\b[a-z][a-z0-9_-]*_ref\s*:\s*v\d+\s*:\s*[^\s,;]+`)
)

// CodexFailureDetails is the provider-facing part of a Responses error that is
// safe to retain on an attempt outcome. Message is still raw here and must be
// passed through SanitizeCodexErrorText before it is shown to a caller.
type CodexFailureDetails struct {
	Code       string
	Message    string
	StatusCode int
}

// ParseCodexEventError extracts the error code, message, and HTTP-like status
// from top-level error events and nested response.failed envelopes.
func ParseCodexEventError(event map[string]interface{}) CodexFailureDetails {
	code, message, status := codexErrorDetails(event)
	return CodexFailureDetails{Code: code, Message: message, StatusCode: status}
}

// CodexFailureDetailsOf reports whether err is a provider response error
// returned by the Codex adapter and, if so, returns its raw details.
func CodexFailureDetailsOf(err error) (CodexFailureDetails, bool) {
	var failure *codexResponseError
	if !errors.As(err, &failure) || failure == nil {
		return CodexFailureDetails{}, false
	}
	return CodexFailureDetails{
		Code:       strings.TrimSpace(failure.code),
		Message:    failure.message,
		StatusCode: failure.status,
	}, true
}

// SanitizeCodexErrorText converts an upstream error message into a bounded,
// single-line diagnostic. It strips terminal control sequences, redacts
// credential/reference shapes, and limits the result to a fixed rune budget.
func SanitizeCodexErrorText(raw string) string {
	if raw == "" {
		return ""
	}
	text := strings.ToValidUTF8(raw, "")
	text = codexANSIRegexp.ReplaceAllString(text, " ")
	text = codexBearerRegexp.ReplaceAllString(text, "Bearer [REDACTED]")
	text = codexReferenceRegexp.ReplaceAllString(text, "[REDACTED]")
	if redacted, _ := memoryredact.Redact(text); redacted != text {
		text = redacted
	}

	var out strings.Builder
	out.Grow(min(len(text), maxCodexPublicErrorRunes*4))
	written := 0
	pendingSpace := false
	for _, r := range text {
		if r == utf8.RuneError || unicode.Is(unicode.Cf, r) {
			continue
		}
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			pendingSpace = written > 0
			continue
		}
		if pendingSpace {
			if written >= maxCodexPublicErrorRunes {
				break
			}
			out.WriteByte(' ')
			written++
			pendingSpace = false
		}
		if written >= maxCodexPublicErrorRunes {
			break
		}
		out.WriteRune(r)
		written++
	}
	return strings.TrimSpace(out.String())
}

func codexErrorFromEvent(event map[string]interface{}) (string, string) {
	code, message, _ := codexErrorDetails(event)
	return code, message
}

func codexErrorDetails(event map[string]interface{}) (string, string, int) {
	if len(event) == 0 {
		return "", "", 0
	}
	status := codexErrorStatus(event)
	code := strings.TrimSpace(asCodexString(event["code"]))
	// Some gateways place the numeric HTTP status in "code".
	if codexHTTPStatusValue(code) > 0 {
		code = ""
	}
	message := strings.TrimSpace(asCodexString(event["message"]))
	response := decodeMap(event["response"])
	for _, raw := range []interface{}{event["error"], response["error"]} {
		if text, ok := raw.(string); ok {
			if message == "" {
				message = strings.TrimSpace(text)
			}
			continue
		}
		nested := decodeMap(raw)
		if len(nested) == 0 {
			continue
		}
		// Gateways may put the HTTP status or a generic request category at
		// the top level. Preserve the actual Responses error code underneath.
		inner := strings.TrimSpace(asCodexString(nested["code"]))
		if inner != "" && (code == "" || code == "400" || strings.EqualFold(code, "invalid_request_error")) {
			code = inner
		}
		if code == "" {
			code = strings.TrimSpace(asCodexString(nested["type"]))
		}
		if nestedMessage := strings.TrimSpace(asCodexString(nested["message"])); nestedMessage != "" && message == "" {
			message = nestedMessage
		}
	}
	return code, message, status
}

func codexErrorStatus(event map[string]interface{}) int {
	if len(event) == 0 {
		return 0
	}
	for _, key := range []string{"status_code", "http_status", "status"} {
		if status := codexHTTPStatusValue(event[key]); status > 0 {
			return status
		}
	}
	if status := codexHTTPStatusValue(event["code"]); status > 0 {
		return status
	}
	response := decodeMap(event["response"])
	for _, container := range []map[string]interface{}{response, decodeMap(event["error"]), decodeMap(response["error"])} {
		for _, key := range []string{"status_code", "http_status", "status"} {
			if status := codexHTTPStatusValue(container[key]); status > 0 {
				return status
			}
		}
	}
	return 0
}

func codexHTTPStatusValue(raw interface{}) int {
	text := strings.TrimSpace(asCodexString(raw))
	if text == "" {
		return 0
	}
	value, err := strconv.Atoi(text)
	if err != nil || value < 400 || value > 599 {
		return 0
	}
	return value
}
