package llm

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	codexTerminalErrorCodeLimit    = 128
	codexTerminalErrorMessageLimit = 512
)

var (
	codexTerminalANSIPattern      = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	codexTerminalReferencePattern = regexp.MustCompile(`(?i)\bpirten_ref:v1:[^\s"'<>]+`)
	codexTerminalPrivatePattern   = regexp.MustCompile(`(?i)\bprivate-[A-Za-z0-9_.-]+`)
	codexTerminalBearerPattern    = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[^\s"'<>]+`)
)

type codexTerminalErrorInfo struct {
	Status  int
	Code    string
	Message string
	Headers []map[string]any
}

type codexTerminalErrorBody struct {
	Code    json.RawMessage `json:"code"`
	Type    json.RawMessage `json:"type"`
	Message json.RawMessage `json:"message"`
	Headers map[string]any  `json:"headers"`
}

type codexTerminalErrorEnvelope struct {
	Status     json.RawMessage         `json:"status"`
	StatusCode json.RawMessage         `json:"status_code"`
	Code       json.RawMessage         `json:"code"`
	Message    json.RawMessage         `json:"message"`
	Headers    map[string]any          `json:"headers"`
	Error      *codexTerminalErrorBody `json:"error"`
	Response   *struct {
		Error   *codexTerminalErrorBody `json:"error"`
		Headers map[string]any          `json:"headers"`
	} `json:"response"`
}

func parseCodexTerminalError(payload []byte) (codexTerminalErrorInfo, bool) {
	var envelope codexTerminalErrorEnvelope
	if json.Unmarshal(payload, &envelope) != nil {
		return codexTerminalErrorInfo{}, false
	}
	var info codexTerminalErrorInfo
	status := codexTerminalInt(envelope.Status)
	statusCode := codexTerminalInt(envelope.StatusCode)
	if status != 0 && statusCode != 0 && status != statusCode {
		return info, false
	}
	info.Status = max(status, statusCode)

	code := codexTerminalScalar(envelope.Code)
	if codexTerminalIsNumber(code) {
		if info.Status == 0 {
			info.Status, _ = strconv.Atoi(code)
		}
		code = ""
	}
	message := codexTerminalScalar(envelope.Message)
	nestedMessage := ""
	addHeaders := func(headers map[string]any) {
		if len(headers) > 0 {
			info.Headers = append(info.Headers, headers)
		}
	}
	addHeaders(envelope.Headers)
	applyNested := func(body *codexTerminalErrorBody) {
		if body == nil {
			return
		}
		addHeaders(body.Headers)
		inner := codexTerminalScalar(body.Code)
		if codexTerminalIsNumber(inner) {
			if info.Status == 0 {
				info.Status, _ = strconv.Atoi(inner)
			}
			inner = ""
		}
		if inner != "" && (code == "" || code == "400" || strings.EqualFold(code, "invalid_request_error")) {
			code = inner
		}
		if code == "" {
			code = codexTerminalScalar(body.Type)
			if codexTerminalIsNumber(code) {
				if info.Status == 0 {
					info.Status, _ = strconv.Atoi(code)
				}
				code = ""
			}
		}
		if nestedMessage == "" {
			nestedMessage = codexTerminalScalar(body.Message)
		}
	}
	applyNested(envelope.Error)
	if envelope.Response != nil {
		addHeaders(envelope.Response.Headers)
		applyNested(envelope.Response.Error)
	}
	if nestedMessage != "" {
		message = nestedMessage
	}
	info.Code = strings.TrimSpace(code)
	info.Message = strings.TrimSpace(message)
	return info, true
}

func codexTerminalScalar(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.TrimSpace(text)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var number json.Number
	if decoder.Decode(&number) == nil {
		return strings.TrimSpace(number.String())
	}
	return ""
}

func codexTerminalInt(raw json.RawMessage) int {
	text := codexTerminalScalar(raw)
	if text == "" {
		return 0
	}
	if value, err := strconv.Atoi(text); err == nil {
		return value
	}
	if value, err := strconv.ParseFloat(text, 64); err == nil {
		return int(value)
	}
	return 0
}

func codexTerminalIsNumber(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func sanitizeCodexTerminalErrorCode(code string) string {
	runes := make([]rune, 0, len(code))
	for _, r := range strings.TrimSpace(code) {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError || r == '\ufffd' {
			continue
		}
		runes = append(runes, r)
		if len(runes) >= codexTerminalErrorCodeLimit {
			break
		}
	}
	return strings.TrimSpace(string(runes))
}

func sanitizeCodexTerminalErrorMessage(message string) string {
	message = codexTerminalANSIPattern.ReplaceAllString(message, " ")
	var builder strings.Builder
	lastSpace := false
	for _, r := range message {
		if r == utf8.RuneError || r == '\ufffd' || unicode.Is(unicode.Cf, r) {
			continue
		}
		if unicode.IsSpace(r) {
			if !lastSpace && builder.Len() > 0 {
				builder.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		builder.WriteRune(r)
		lastSpace = false
	}
	text := strings.TrimSpace(builder.String())
	if text == "" {
		return ""
	}
	text = codexTerminalReferencePattern.ReplaceAllString(text, "[REDACTED]")
	text = codexTerminalPrivatePattern.ReplaceAllString(text, "[REDACTED]")
	text = codexTerminalBearerPattern.ReplaceAllString(text, "$1 [REDACTED]")
	runes := []rune(text)
	if len(runes) > codexTerminalErrorMessageLimit {
		text = string(runes[:codexTerminalErrorMessageLimit]) + "..."
	}
	return strings.TrimSpace(text)
}
