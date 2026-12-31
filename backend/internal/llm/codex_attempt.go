package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/httpclient"
)

type ReplaySafety string

const (
	ReplayAllowed        ReplaySafety = "allowed"
	ReplayNotStartedOnly ReplaySafety = "not_started_only"
	ReplayWriteUnknown   ReplaySafety = "write_unknown"
	ReplayBusinessOutput ReplaySafety = "business_output"
	ReplayCancelled      ReplaySafety = "cancelled"
	ReplayTerminal       ReplaySafety = "terminal"
)

type AttemptOutcome struct {
	Stage, Code, Terminal, Disposition, NextTransport string
	ProxyRoute                                        httpclient.ProxyRoute
	ErrorCode, Message                                string
	TextReceived, Started, Output                     bool
	Status, CloseCode                                 int
	RetryAfter                                        time.Time
	Safety                                            ReplaySafety
	cause                                             error
}

func (outcome *AttemptOutcome) Error() string {
	base := fmt.Sprintf("codex websocket %s: %s (%s, status %d, close %d)", outcome.Stage, outcome.Code, outcome.Safety, outcome.Status, outcome.CloseCode)
	details := make([]string, 0, 2)
	if code := strings.TrimSpace(outcome.ErrorCode); code != "" && !strings.EqualFold(code, outcome.Code) {
		details = append(details, code)
	}
	if message := strings.TrimSpace(outcome.Message); message != "" {
		details = append(details, message)
	}
	if len(details) == 0 {
		return base
	}
	return base + ": " + strings.Join(details, ": ")
}

func (outcome *AttemptOutcome) Unwrap() error { return outcome.cause }

func (outcome *AttemptOutcome) RetryErrorCode() string {
	if outcome == nil {
		return ""
	}
	return strings.TrimSpace(outcome.ErrorCode)
}

func (outcome *AttemptOutcome) HTTPStatusCode() int {
	if outcome == nil {
		return 0
	}
	return outcome.Status
}

func (stream *codexWebSocketStream) acceptEvent(payload []byte, kind string) bool {
	var envelope struct {
		ResponseID string `json:"response_id"`
		Response   struct {
			ID string `json:"id"`
		} `json:"response"`
	}
	if json.Unmarshal(payload, &envelope) != nil {
		return false
	}
	for _, id := range []string{envelope.ResponseID, envelope.Response.ID} {
		if id == "" {
			continue
		}
		if stream.responseID != "" && stream.responseID != id || id == stream.shared.previousResponseID() {
			return false
		}
		stream.responseID = id
	}
	stream.outcome.TextReceived = true
	switch kind {
	case "response.created":
		if stream.outcome.Started {
			return false
		}
		stream.created = stream.responseID != ""
		stream.outcome.Started = true
	case "response.interrupt.accepted", "response.interrupt.failed":
		return stream.outcome.Stage == "cancel"
	case "response.in_progress":
		stream.outcome.Started = true
	case "error", "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
		info, ok := parseCodexTerminalError(payload)
		if !ok {
			return kind != "error"
		}
		now := time.Now()
		if stream.lease != nil {
			now = stream.lease.host.clock()
		}
		stream.outcome.setTerminalInfo(info, now)
		if kind != "error" {
			break
		}
		switch stream.outcome.ErrorCode {
		case "websocket_connection_limit_reached", "previous_response_not_found":
			stream.outcome.Code = stream.outcome.ErrorCode
		default:
			stream.outcome.Code = "upstream_error"
		}
		stream.outcome.Safety = ReplayTerminal
	default:
		if strings.HasPrefix(kind, "response.output_") || strings.HasPrefix(kind, "response.reasoning") || strings.HasSuffix(kind, ".delta") || strings.HasPrefix(kind, "response.function_call") {
			stream.outcome.Output = true
			stream.outcome.Started = true
		}
	}
	return true
}

func (outcome *AttemptOutcome) setTerminalInfo(info codexTerminalErrorInfo, now time.Time) {
	outcome.Status = info.Status
	outcome.ErrorCode = sanitizeCodexTerminalErrorCode(info.Code)
	outcome.Message = sanitizeCodexTerminalErrorMessage(info.Message)
	for _, headers := range info.Headers {
		for name, value := range headers {
			if strings.EqualFold(name, "retry-after") {
				if delay, ok := parseRetryAfterHeaderValue(fmt.Sprint(value), now); ok && now.Add(delay).After(outcome.RetryAfter) {
					outcome.RetryAfter = now.Add(delay)
				}
			}
		}
	}
}

func ReplayBlocked(err error) bool {
	var outcome *AttemptOutcome
	return errors.As(err, &outcome) && outcome.Safety != ReplayAllowed && outcome.Safety != ReplayNotStartedOnly
}

func (outcome AttemptOutcome) failure(ctx context.Context, code string, cause error) *AttemptOutcome {
	outcome.Code, outcome.cause, outcome.Disposition = code, cause, "retired"
	switch {
	case ctx.Err() != nil:
		outcome.Safety = ReplayCancelled
		outcome.cause = ctx.Err()
	case outcome.Terminal != "":
		outcome.Safety = ReplayTerminal
	case outcome.Output:
		outcome.Safety = ReplayBusinessOutput
	case outcome.Safety == "":
		outcome.Safety = ReplayWriteUnknown
	}
	return &outcome
}

func AbortCodexResponse(response *http.Response) {
	if response != nil {
		if stream, ok := response.Body.(*codexWebSocketStream); ok {
			stream.Finish(context.Canceled)
		}
	}
}

func FinishCodexResponse(response *http.Response, message map[string]any, body []byte, err error) error {
	if response == nil {
		return err
	}
	switch response.Body.(type) {
	case *codexWebSocketStream, *codexFallbackBody:
		if err == nil {
			err = validateStreamingAggregateResponse("codex", body, message)
		}
	}
	return finishCodexAttempt(response, err)
}

func finishCodexAttempt(response *http.Response, err error) error {
	if stream, ok := response.Body.(*codexWebSocketStream); ok {
		return stream.Finish(err)
	}
	if fallback, ok := response.Body.(*codexFallbackBody); ok && err != nil {
		outcome := AttemptOutcome{Stage: "http", NextTransport: "http", Status: response.StatusCode}
		if r := CodexRecoveryFor(response); r != nil && r.FailedEvent != "" {
			outcome.Terminal = "response.failed"
			raw := []byte(r.FailedEvent)
			if info, ok := parseCodexTerminalError(raw); ok {
				outcome.setTerminalInfo(info, time.Now())
			}
			RecordDiscardedAttemptUsage(fallback.ctx, raw)
		}
		failure := outcome.failure(fallback.ctx, "fallback_stream_failed", err)
		offerCodexResample(fallback.ctx, failure)
		return failure
	}
	return err
}

func (stream *codexWebSocketStream) Finish(err error) error {
	stream.finalize.Do(func() {
		stream.Close()
		result := stream.outcome
		if !stream.prewarm && result.Status == http.StatusTooManyRequests && stream.lease != nil {
			stream.lease.cool(stream.lease.host.clock(), &result)
		}
		if result.Code != "" {
			stream.err = &result
		} else if err != nil || result.Terminal != "response.completed" && result.Terminal != "done" && result.Terminal != "response.done" || stream.ctx.Err() != nil {
			result.Stage = "validate"
			stream.err = result.failure(stream.ctx, "response_rejected", err)
		}
		if stream.err != nil && !stream.prewarm {
			RecordDiscardedAttemptUsage(stream.ctx, stream.usage)
		}
		clean := stream.shared.detach(stream.responseID)
		reusable := stream.reuse && clean && (stream.drained || stream.err == nil && result.Terminal == "response.completed")
		if !reusable {
			stream.shared.retire()
		} else {
			stream.commitContinuation()
		}
		if stream.prewarm {
			stream.shared.clearPreviousID()
		} else if stream.lease.finish(reusable) && !stream.explicit && !stream.drained {
			if failure, ok := stream.err.(*AttemptOutcome); ok {
				offerCodexResample(stream.ctx, failure)
			}
		}
	})
	return stream.err
}
