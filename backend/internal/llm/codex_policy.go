package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
)

type codexKeyID struct{}

func retryableCodexUpgrade(status int) bool {
	switch status {
	case 0, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

func withStandaloneCodexSample(ctx context.Context, session SessionContext, policy retryPolicy) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if current, _ := ctx.Value(codexSampleKey{}).(*codexSample); current != nil {
		return ctx
	}
	return (*CodexResponsesTransport)(nil).sample(ctx, session, policy)
}

type codexFallbackBody struct {
	io.ReadCloser
	ctx context.Context
}

func CodexHTTPResult(ctx context.Context, response *http.Response, err error) (*http.Response, error) {
	sample, _ := ctx.Value(codexSampleKey{}).(*codexSample)
	if sample == nil || !sample.httpOnly {
		return response, err
	}
	outcome := AttemptOutcome{Stage: "http", NextTransport: "http"}
	if response != nil {
		outcome.Status = response.StatusCode
		if err == nil && outcome.Status == http.StatusOK && response.Body != nil {
			response.Body = &codexFallbackBody{ReadCloser: response.Body, ctx: ctx}
			return response, nil
		}
		if response.Body != nil {
			response.Body.Close()
		}
	}
	return nil, outcome.failure(ctx, "fallback_failed", err)
}

func (route codexWebSocketRoute) useHTTP(ctx context.Context, sample *codexSample, after, now time.Time) (*http.Response, error) {
	if ctx.Err() != nil || after.After(now) {
		return nil, (AttemptOutcome{Stage: "fallback", Safety: ReplayTerminal, RetryAfter: after, NextTransport: "http"}).failure(ctx, "retry_after", ctx.Err())
	}
	sample.httpOnly = true
	route.reportTransport(ctx, "selected", HTTPDebugEvent{Transport: "http", Method: http.MethodPost})
	return nil, nil
}

func (route codexWebSocketRoute) now() time.Time {
	if route.lease != nil {
		return route.lease.host.clock()
	}
	return time.Now()
}

func (lease *codexLease) fallback(now time.Time) codexFallback {
	if lease == nil {
		return codexFallback{}
	}
	lease.host.mu.Lock()
	defer lease.host.mu.Unlock()
	current := lease.thread.policies[lease.key]
	if !current.sessionHTTP && !now.Before(current.until) && !now.Before(current.retryAfter) {
		delete(lease.thread.policies, lease.key)
		return codexFallback{}
	}
	return current
}

func (lease *codexLease) cool(now time.Time, outcome *AttemptOutcome) {
	if lease == nil {
		return
	}
	lease.host.mu.Lock()
	defer lease.host.mu.Unlock()
	if !lease.currentLocked() {
		return
	}
	policy := lease.thread.policies[lease.key]
	if outcome.Status == http.StatusTooManyRequests {
		if outcome.RetryAfter.After(now) {
			policy.retryAfter = outcome.RetryAfter
			lease.thread.policies[lease.key] = policy
		}
		return
	}
	policy.sessionHTTP = policy.sessionHTTP || outcome.Status == http.StatusUpgradeRequired
	policy.until = now.Add(5 * time.Minute)
	if outcome.RetryAfter.After(policy.until) {
		policy.until = outcome.RetryAfter
	}
	policy.retryAfter = outcome.RetryAfter
	lease.thread.policies[lease.key] = policy
}

func (route codexWebSocketRoute) execute(req *http.Request, body []byte, config agentconfig.CodexConfig, proxy *agentconfig.ProxyConfig, timeout time.Duration) (*http.Response, error) {
	ctx := req.Context()
	sample, _ := ctx.Value(codexSampleKey{}).(*codexSample)
	if sample == nil {
		sample = &codexSample{policy: newRuntimeRetryPolicy(0, 0, RetryTuning{}, nil)}
	}
	if sample.httpOnly {
		return nil, nil
	}
	if sample.host != nil && sample.session.HasBusinessTurn() && route.provider != "" && req.Header.Get(codexTurnHeader) == "" {
		wait, cancel := context.WithTimeout(ctx, 15*time.Second)
		lease, err := sample.host.acquire(wait, sample.session.ThreadID, route.identity(req, proxy, sample.session))
		cancel()
		if err != nil {
			return nil, err
		}
		route.lease = lease
		route.epoch = sample.session.Epoch
		route.reuse = route.config.ReuseEnabled()
		now := route.now()
		if current := lease.fallback(now); current.sessionHTTP || !current.until.IsZero() || now.Before(current.retryAfter) {
			if !lease.finish(false) {
				return nil, localFailure(ctx, "route_expired")
			}
			return route.useHTTP(ctx, sample, current.retryAfter, now)
		}
	}
	now := route.now
	budget := sample.policy.initialMaxAttempts()
	if budget <= 0 {
		budget = 7
	}
	started := time.Now()
	for attempt := sample.attempts + 1; ; attempt++ {
		sample.attempts = attempt
		var response *http.Response
		var err error
		if route.reuse && !route.lease.thread.startupTried {
			route.lease.thread.startupTried = true
			if route.config.StartupMode() == "prewarm" {
				err = route.prewarmOnce(ctx, req.Header, body, proxy, timeout, config.IdentityMode == "full")
			}
		}
		if err == nil {
			response, err = route.openWebSocket(ctx, body, req.Header, proxy, timeout)
		}
		if err == nil {
			stream := response.Body.(*codexWebSocketStream)
			<-stream.ready
			select {
			case <-stream.done:
				if stream.outcome.Safety == ReplayNotStartedOnly {
					err = &stream.outcome
					stream.shared.retire()
					stream.Close()
				}
			default:
			}
			if err == nil {
				return response, nil
			}
		}
		var failure *AttemptOutcome
		if !errors.As(err, &failure) {
			route.lease.finish(false)
			return nil, err
		}
		if ctx.Err() != nil {
			route.lease.finish(false)
			return nil, failure.failure(ctx, "cancelled", ctx.Err())
		}
		retryDial := failure.Code == "upgrade_rejected" && failure.Safety == ReplayAllowed && retryableCodexUpgrade(failure.Status)
		retryLimit := failure.Safety == ReplayNotStartedOnly && failure.NextTransport == "websocket" && attempt == 1 && budget > 1
		if retryDial && attempt < min(6, budget-1) || retryLimit {
			delay := sample.policy.delayForDecision(attempt, retryDecision{Retryable: true})
			delay = max(delay, failure.RetryAfter.Sub(now()))
			deadline, limited := ctx.Deadline()
			if (!limited || time.Until(deadline) > delay) && sample.policy.canRetryAfter(started, time.Now(), delay) && waitRetryDelay(ctx, delay) == nil {
				continue
			}
		}
		if retryDial || failure.NextTransport == "http" || failure.Status == http.StatusTooManyRequests {
			route.lease.cool(now(), failure)
		}
		current := route.lease.finish(false)
		canSwitch := retryDial && attempt < budget || failure.NextTransport == "http" && (failure.Safety == ReplayAllowed || attempt < budget)
		if !ReplayBlocked(err) && canSwitch {
			if !current {
				return nil, localFailure(ctx, "route_expired")
			}
			return route.useHTTP(ctx, sample, failure.RetryAfter, now())
		}
		if !ReplayBlocked(err) {
			failure.Safety = ReplayTerminal
		}
		return nil, err
	}
}

var errCodexStartupYield = errors.New("foreground turn queued before prewarm write")

func (route codexWebSocketRoute) prewarmOnce(ctx context.Context, headers http.Header, body []byte, proxy *agentconfig.ProxyConfig, timeout time.Duration, fullIdentity bool) error {
	route.responsesLite = headers.Get(adapter.CodexResponsesLiteHeader) == "true"
	prewarmBody, ok := buildCodexPrewarmBody(body, fullIdentity, route.responsesLite)
	if !ok {
		return nil
	}
	route.prewarm = true
	route.codexTurnRoute = codexTurnRoute{}
	headers = headers.Clone()
	headers.Del("X-Codex-Turn-Metadata")
	shared, status, err := route.borrow(ctx, headers, proxy, timeout)
	if err != nil {
		return err
	}
	// A server may upgrade successfully but ignore generate=false. Reserve
	// most of a short business deadline for the actual request.
	budget := 2 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)/4)
	}
	warmCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	response, err := route.send(warmCtx, shared, status, prewarmBody)
	if err == errCodexStartupYield {
		return nil // No write: return the untouched connection to the waiting turn.
	}
	if err != nil {
		shared.retire()
	} else {
		_, readErr := io.Copy(io.Discard, response.Body)
		err = response.Body.(*codexWebSocketStream).Finish(readErr)
	}
	var failure *AttemptOutcome
	if errors.As(err, &failure) && failure.Code == "message_too_large" && failure.NextTransport == "http" {
		failure.Safety = ReplayAllowed
		return failure
	}
	return nil
}
