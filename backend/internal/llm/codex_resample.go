package llm

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// CodexRecoveryFor binds the parser to just this sampling loop, including its
// HTTP fallback. Ordinary SSE requests do not participate.
func CodexRecoveryFor(resp *http.Response) *adapter.CodexRecovery {
	if resp == nil {
		return nil
	}
	var ctx context.Context
	switch body := resp.Body.(type) {
	case *codexWebSocketStream:
		ctx = body.ctx
	case *codexFallbackBody:
		ctx = body.ctx
	default:
		return nil
	}
	sample, _ := ctx.Value(codexSampleKey{}).(*codexSample)
	if sample == nil {
		return nil
	}
	return &sample.recovery
}

func codexDisconnected(err error) bool {
	var timeout net.Error
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		switch closeErr.Code {
		case websocket.CloseNormalClosure, websocket.CloseGoingAway, websocket.CloseNoStatusReceived,
			websocket.CloseAbnormalClosure, websocket.CloseInternalServerErr, websocket.CloseServiceRestart, websocket.CloseTryAgainLater:
			return true
		}
		return false
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, ErrStreamIdleTimeout) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNABORTED) || errors.As(err, &timeout) && timeout.Timeout()
}

// A wire attempt stays blocked for generic replay. Only its sampling owner
// may consume this offer, after the parser and the transport both agree.
func offerCodexResample(ctx context.Context, outcome *AttemptOutcome) {
	sample, _ := ctx.Value(codexSampleKey{}).(*codexSample)
	if sample == nil || ctx.Err() != nil || !sample.recovery.Eligible || len(sample.recovery.Partial) > codexContinuationMaxBytes {
		return
	}
	if outcome.Terminal == "" && (outcome.Code == "closed_before_terminal" || outcome.Code == "fallback_stream_failed") &&
		codexDisconnected(outcome.cause) {
		sample.pending = outcome
		return
	}
	detail, ok := adapter.CodexFailureDetailsOf(outcome.cause)
	if ok && detail.Code == "duplicate_tool_call" && (outcome.Terminal == "response.completed" || outcome.Code == "fallback_stream_failed") {
		outcome.ErrorCode = detail.Code
		sample.pending = outcome
		return
	}
	if outcome.Terminal != "response.failed" || outcome.Safety != ReplayTerminal || outcome.ErrorCode != "server_error" {
		return
	}
	if !ok || detail.Code != outcome.ErrorCode || !retryableCodexUpgrade(detail.StatusCode) ||
		!retryableCodexUpgrade(outcome.Status) || !classifyRetryableLLMError(outcome.cause).Retryable {
		return
	}
	// Use the structured server_error, not a vendor name or a particular
	// disconnect message. Never resample a disguised permanent rejection.
	if containsAny(strings.ToLower(detail.Message), "invalid_prompt", "invalid prompt", "content_filter", "insufficient_quota") {
		return
	}
	sample.pending = outcome
}

// The runtime's generic outer loop must not charge the WS attempts a second
// time against HTTP. This is only called for an approved sampling retry.
func codexRetryAttempt(ctx context.Context, attempt int) int {
	if sample, _ := ctx.Value(codexSampleKey{}).(*codexSample); sample != nil && sample.httpOnly {
		return sample.attempts
	}
	return attempt
}

// RetryCodexSample is only for owners of a full model request. A nil next
// request means stop; return the original typed error unless cancelled.
func RetryCodexSample(ctx context.Context, req *LLMRequest, attempt int, err error) (*LLMRequest, error) {
	sample, _ := ctx.Value(codexSampleKey{}).(*codexSample)
	var failure *AttemptOutcome
	if sample == nil || req == nil || sample.pending == nil || !errors.As(err, &failure) || failure != sample.pending {
		return nil, err
	}
	sample.pending = nil
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	decision, matched := decisionFromRetryRules(failure, sample.policy.Rules)
	if !matched {
		reason := "codex_stream_interrupted"
		if failure.ErrorCode == "server_error" {
			reason = "codex_server_error"
		} else if failure.ErrorCode == "duplicate_tool_call" {
			reason = "codex_tool_result_reused"
		} else if failure.Code == "fallback_failed" {
			reason = "codex_http_failed"
		}
		decision = retryDecision{Retryable: true, Reason: reason}
	}
	// Handshake and sampling retries share the WS budget. Its final slot
	// switches transport; HTTP has at most five retries and cannot switch back.
	limit := sample.policy.maxAttemptsForDecision(decision)
	cap := codexMaxWebSocketAttempts + 1
	if sample.httpOnly {
		cap--
		attempt = sample.attempts
	}
	if limit <= 0 || limit > cap {
		limit = cap
	}
	if sample.limit > 0 {
		limit = min(limit, sample.limit)
	}
	attempt = max(sample.attempts, attempt)
	if !decision.Retryable || attempt >= limit {
		return nil, err
	}
	now := time.Now()
	if sample.host != nil {
		now = sample.host.clock()
	}
	delay := max(time.Duration(0), failure.RetryAfter.Sub(now))
	if sample.httpOnly || attempt+1 < limit {
		delay = max(delay, sample.policy.delayForDecision(attempt, decision))
	}
	deadline, limited := ctx.Deadline()
	if (limited && time.Until(deadline) <= delay) || !sample.policy.canRetryAfter(sample.started, time.Now(), delay) {
		return nil, err
	}
	recovery := &sample.recovery
	if !recovery.BindHistory(req.Messages) {
		return nil, err
	}
	meta := retryExecutionMeta{
		Source: "codex_sampling", Provider: req.Provider, Protocol: "codex", Model: req.Model,
		PartialOutput: recovery.Partial != "", ContinueOutput: recovery.Partial != "",
	}
	result := retryExecutionResult{Decision: decision, MaxAttempts: limit, Delay: delay}
	if _, waitErr := reportAndWaitRetry(ctx, attempt, failure, meta, result); waitErr != nil {
		return nil, waitErr
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	sample.limit, sample.attempts = limit, attempt
	if recovery.Partial == recovery.Prefix {
		return req, nil
	}

	// Re-project the current step's authorized history (including tool results
	// and any revocations), not an earlier cached prompt or raw session data.
	// Replace only our own provisional assistant item. Never synthesize a new
	// developer instruction, persist failed IDs or mutate the caller's slice.
	next := *req
	history := req.Messages
	if recovery.Prefix != "" {
		n := len(history)
		if n == 0 || history[n-1].Role != "assistant" || history[n-1].Content != recovery.Prefix || len(history[n-1].ToolCalls) != 0 {
			return nil, err
		}
		history = history[:n-1]
	}
	recovery.Prefix = recovery.Partial
	next.Messages = append(slices.Clip(history), types.Message{Role: "assistant", Content: recovery.Prefix})
	return &next, nil
}
