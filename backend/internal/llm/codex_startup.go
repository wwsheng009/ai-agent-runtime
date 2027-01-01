package llm

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// StartCodexPrewarm schedules one best-effort startup for a known local route.
// cacheKey is the caller's current prompt-cache generation, not a turn ID.
// Do not select a Gateway resource or create a business turn just to warm it.
// A false result leaves the ordinary first-request policy in charge.
func (r *LLMRuntime) StartCodexPrewarm(ctx context.Context, provider, model string, session SessionContext, cacheKey string) bool {
	return r.StartCodexPrewarmWithEffort(ctx, provider, model, session, cacheKey, "")
}

// StartCodexPrewarmWithEffort snapshots the user's model setting, not a
// business turn. A subsequent change still invalidates the warm response ID.
func (r *LLMRuntime) StartCodexPrewarmWithEffort(ctx context.Context, provider, model string, session SessionContext, cacheKey, effort string) bool {
	if r == nil || ctx.Err() != nil || provider == "" || model == "" || session.ThreadID == "" || session.CompactStrategy != "" ||
		session.RootID != session.ThreadID || session.ParentThreadID != "" || session.TurnID != "" {
		return false
	}
	revision := r.Responses.revision(provider)
	registered, err := r.GetProvider(provider)
	p, ok := registered.(*ProviderWrapper)
	if err != nil || !ok || p == nil || p.config == nil || p.config.Name != provider ||
		!p.shouldUseCodexWebSocket(p.resolveModel(model)) {
		return false
	}
	cfg := p.config.Codex
	mode := cfg.Websocket.StartupMode()
	// Startup has no durable turn owner. Warm the connection only; an
	// unaccounted response.create would bypass the ordinary send gate.
	if _, spec, ok := p.ResolveModelCapability(model); ok && mode == "prewarm" && (spec.HasHardLimit() || spec.SessionRequirements != nil) {
		mode = "connect"
	}
	if mode != "prewarm" && mode != "connect" {
		return false
	}
	// Use the same model mapping, header templates, auth and HTTP transport
	// as a real streaming call. No transcript, workspace instructions or tools.
	// Let the adapter derive Session-Id from the same key as the first turn.
	// Both socket reuse and a 426 fallback depend on this stable route header.
	request, _, body, headers, err := p.buildStreamingBody(ctx, ChatRequest{
		Session: session, Model: model, Stream: true, ReasoningEffort: effort,
		Metadata: map[string]any{"prompt_cache_key": cacheKey},
	})
	if err != nil {
		return false
	}
	url := p.buildURL(p.adapter.GetAPIPath(), request.Model)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return false
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	if req.Header.Get(codexTurnHeader) != "" {
		return false
	}
	route := codexWebSocketRoute{
		source: "provider_wrapper", provider: provider, model: request.Model, endpoint: req.URL.String(),
		config: cfg.Websocket, reuse: true, prewarm: true, epoch: session.Epoch,
		client: p.providerHTTPClient(true), idle: p.streamReadTimeout(),
	}
	proxy, timeout := p.config.Proxy, p.config.Timeout
	key := route.identity(req, proxy, session)
	warmCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	route.lease = r.Responses.tryStartup(session.ThreadID, key, revision, cancel)
	if route.lease == nil {
		cancel()
		return false
	}
	if httpDebugActive(warmCtx) {
		// Correlate just the speculative dial and warm frame. No business
		// turn or LLM request is created for a startup attempt.
		warmCtx = withHTTPDebugRetryAttempt(warmCtx, 1, 1)
	}
	go func() {
		defer cancel()
		var err error
		if mode == "connect" {
			req.Header.Del("X-Codex-Turn-Metadata")
			_, _, err = route.borrow(warmCtx, req.Header, proxy, timeout)
		} else {
			err = route.prewarmOnce(warmCtx, req.Header, body, proxy, timeout, cfg.IdentityMode == "full")
		}
		var failure *AttemptOutcome
		if errors.As(err, &failure) && (failure.NextTransport == "http" || failure.Status == http.StatusTooManyRequests) {
			route.lease.cool(route.now(), failure)
		}
		route.lease.finish(err == nil && warmCtx.Err() == nil)
	}()
	return true
}

func (host *CodexResponsesTransport) capacityLimit() int {
	if host.capacity > 0 {
		return host.capacity
	}
	return 32
}

// Only a new thread can be claimed speculatively. An existing thread may
// already be serving a turn, carrying a continuation or in HTTP cooldown.
func (host *CodexResponsesTransport) tryStartup(id string, key RouteIdentity, revision uint64, cancel context.CancelFunc) *codexLease {
	host.mu.Lock()
	defer host.mu.Unlock()
	if host.closed || host.threads[id] != nil || host.revisions[key.provider] != revision || host.used >= host.capacityLimit() {
		return nil
	}
	thread := host.newThreadLocked(id)
	thread.gate <- struct{}{}
	thread.current, thread.active = key, true
	thread.startupTried, thread.startupCancel = true, cancel
	return &codexLease{host: host, thread: thread, key: key}
}
