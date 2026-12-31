package llm

import "context"

type prefixAttemptKey struct{}

// RequestPrefixAttempt follows a synchronous provider call. Re-encodes (e.g.
// after revocation or fallback) replace the candidate, never the baseline.
type RequestPrefixAttempt struct {
	previous   RequestPrefix
	previousID string
	current    RequestPrefix
}

func WithRequestPrefixAttempt(ctx context.Context, previous RequestPrefix, previousID string) (context.Context, *RequestPrefixAttempt) {
	a := &RequestPrefixAttempt{previous: previous, previousID: previousID}
	ctx = context.WithValue(ctx, prefixAttemptKey{}, a)
	return WithRequestPrefixObserver(ctx, func(p RequestPrefix) { a.current = p }), a
}

// Snapshot returns only digests; the owner commits them on success.
func (a *RequestPrefixAttempt) Snapshot() RequestPrefix {
	return a.current
}

// AddDiagnostics is shared by HTTP debug (each send) and llm.request.finished
// (last attempt). A missing observation isn't a match or a cache miss.
func (a *RequestPrefixAttempt) AddDiagnostics(dst map[string]any) {
	if a == nil || dst == nil {
		return
	}
	p, prev := a.current, a.previous
	if p.Codex.Items > 0 {
		dst["codex_input"] = p.Codex
	}
	if p.route != prev.route {
		prev = RequestPrefix{}
	}
	matched, prior, reason := p.Compare(prev)
	dst["prefix_reason"] = reason
	dst["prefix_items"] = matched
	dst["previous_items"] = prior
	if prior > 0 {
		dst["prefix_previous_request_id"] = a.previousID
	}
	if reason != "input_changed" {
		return
	}
	dst["prefix_first_changed_index"] = matched // zero-based, including truncation
	if matched >= len(p.gemini) || matched >= len(prev.gemini) {
		return
	}
	before, after := prev.gemini[matched].Parts, p.gemini[matched].Parts
	i := 0
	for i < min(len(before), len(after)) && before[i] == after[i] {
		i++
	}
	if i < max(len(before), len(after)) {
		dst["prefix_first_changed_part"] = i
	}
}

// Bind the measurement to the selected route rather than a gateway alias.
// The scope never enters the provider payload or debug metadata.
func withPrefixRoute(ctx context.Context, protocol, provider, model, base, path, profile, account string, headers ...map[string]string) context.Context {
	if ctx == nil {
		return ctx
	}
	observe, _ := ctx.Value(requestPrefixKey{}).(func(RequestPrefix))
	if observe == nil {
		return ctx
	}
	scope := NativeReplayScope(provider, model, base, path, profile, account, headers...)
	return WithRequestPrefixObserver(ctx, func(p RequestPrefix) {
		p.route = protocol + ":" + scope
		observe(p)
	})
}
