package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func BudgetFor(progress historyguard.RequestProgress, provider string, policy agentconfig.SessionPolicy, history []types.Message) historyguard.BudgetRequest {
	id := progress.SessionID
	session := HandoffSession(SessionContext{ThreadID: id}, id, history)
	return historyguard.BudgetRequest{Provider: provider, Thread: session.ThreadID, Progress: progress, Policy: policy, History: history}
}

type budgetKey struct{}
type routePolicyKey struct{}
type turnRetryKey struct{}

// WithTurnRetry classifies just the first ordinary send in a replayed turn,
// not its subsequent tool continuations or the preceding handoff.
func WithTurnRetry(ctx context.Context) context.Context {
	return context.WithValue(ctx, turnRetryKey{}, new(atomic.Bool))
}

// IsTurnRetry does not consume the one-shot send classification.
func IsTurnRetry(ctx context.Context) bool {
	retry, _ := ctx.Value(turnRetryKey{}).(*atomic.Bool)
	return retry != nil
}

type budgetCall struct {
	mu           sync.Mutex
	req          historyguard.BudgetRequest
	active       *historyguard.Attempt
	lastID       int64
	sent, closed bool
}

func IsBudgetBlocked(err error) bool { return errors.Is(err, historyguard.ErrBudgetBlocked) }
func budgetFrom(ctx context.Context) *budgetCall {
	c, _ := ctx.Value(budgetKey{}).(*budgetCall)
	return c
}

// One logical call may traverse multiple provider, gateway and WS retry loops.
// Charge only at the last boundary, not when scheduling any of those retries.
func BeginBudget(ctx context.Context, b historyguard.BudgetRequest) context.Context {
	if !b.Enabled() {
		return ctx
	}
	return context.WithValue(ctx, budgetKey{}, &budgetCall{req: b})
}
func (r *LLMRuntime) beginBudget(ctx context.Context, req *LLMRequest) (context.Context, error) {
	if budgetFrom(ctx) != nil {
		return ctx, nil
	}
	b := historyguard.CurrentBudget(ctx)
	// Gateway capability lookup selects a resource. Doing that here would
	// advance the selector before the real request (including on a 401).
	provider, _ := r.GetProvider(req.Provider)
	_, gateway := provider.(*GatewayClient)
	if !gateway {
		_, _, spec, _ := ResolveRuntimeModelCapability(r, req.Provider, req.Model)
		if spec.SessionPolicy != (agentconfig.SessionPolicy{}) {
			b.Policy = spec.SessionPolicy
		}
		if !b.Enabled() {
			return ctx, nil
		}
	}
	if b.Provider == "" {
		b.Provider = req.Provider
	}
	if b.Progress.SessionID == "" {
		b.Progress.SessionID = historyguard.BudgetSession(ctx)
	}
	b.History = req.Messages
	b.TurnID = req.Session.TurnID
	if req.Session.ThreadID != "" {
		if b.Thread != "" && b.Thread != req.Session.ThreadID {
			return ctx, fmt.Errorf("%w: request thread mismatch", historyguard.ErrBudgetBlocked)
		}
		b.Thread = req.Session.ThreadID
	}
	if b.Policy.HasHardLimit() && (b.Thread == "" || historyguard.BudgetSession(ctx) == "") {
		return ctx, fmt.Errorf("%w: session owner required", historyguard.ErrBudgetBlocked)
	}
	return context.WithValue(ctx, budgetKey{}, &budgetCall{req: b}), nil
}

// Reuse the logical call across retries, but bind policy at the actual route.
// Reserve still fails closed if the selected card requires a missing owner.
func (g *GatewayClient) bindSelectedBudget(ctx context.Context, selected *SelectedResource, model string) context.Context {
	c := budgetFrom(ctx)
	if c == nil {
		return ctx
	}
	_, spec, _ := g.selectedCapability(selected, model)
	// A failed handshake can be followed by a different resource with no
	// policy of its own. Never mutate the logical request's fallback policy.
	b := c.req
	if spec.SessionPolicy != (agentconfig.SessionPolicy{}) {
		b.Policy = spec.SessionPolicy
		ctx = context.WithValue(ctx, routePolicyKey{}, b.Policy)
	}
	if !b.Enabled() {
		c.mu.Lock()
		defer c.mu.Unlock()
		// If a preceding send is unresolved, keep the boundary so send()
		// settles it as uncertain before the unmetered replacement.
		if c.active == nil {
			return context.WithValue(ctx, budgetKey{}, (*budgetCall)(nil))
		}
	}
	return ctx
}
func (c *budgetCall) send(ctx context.Context, transport string, body []byte, size int, warm bool) (*historyguard.Attempt, error) {
	if c == nil {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, historyguard.ErrBudgetBlocked
	}
	if err := c.active.Finish(ctx, historyguard.Outcome{}); err != nil {
		return nil, err
	}
	c.active = nil
	s := historyguard.Send{Transport: transport, Bytes: size, FullBytes: len(body), Wire: historyguard.InspectWire(body), Prewarm: warm, Retry: c.sent && !warm}
	// An outer turn replay has no proven predecessor within this call.
	if s.Retry {
		s.RetryOf = c.lastID
	}
	if retry, _ := ctx.Value(turnRetryKey{}).(*atomic.Bool); retry != nil && !warm && !c.req.Compact && !retry.Swap(true) {
		s.Retry = true
	}
	b := c.req
	if policy, ok := ctx.Value(routePolicyKey{}).(agentconfig.SessionPolicy); ok {
		b.Policy = policy
	}
	a, err := b.Reserve(ctx, s)
	if err != nil {
		return nil, err
	}
	if warm {
		return nil, a.Finish(ctx, historyguard.Outcome{})
	}
	c.sent = true
	c.lastID = a.ID()
	c.active = a
	return a, nil
}
func (c *budgetCall) finish(ctx context.Context, result historyguard.Outcome, final bool) error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if final {
		c.closed = true
	}
	a := c.active
	c.active = nil
	return a.Finish(ctx, result)
}
func FinishBudget(ctx context.Context, resp *LLMResponse) error {
	if budgetFrom(ctx) == nil {
		return nil
	}
	result := historyguard.Outcome{}
	if resp != nil {
		result.Success = true
		result.Usage = resp.Usage
		result.Calls = resp.ToolCalls
	}
	return budgetFrom(ctx).finish(ctx, result, true)
}

// The final SSE aggregate has the complete tool list and provider usage.
// A Done notification alone contains neither, and may be delivered twice.
func finishStreamBudget(ctx context.Context, raw []byte, message map[string]any) error {
	if budgetFrom(ctx) == nil {
		return nil
	}
	usage := extractUsageFromResponseBody(raw)
	if usage == nil {
		usage = normalizeUsageValue(message["usage"])
	}
	result := historyguard.Outcome{Success: true, Usage: usage}
	for _, entry := range normalizeGatewayToolCalls(message["tool_calls"]) {
		item, _ := entry.(map[string]any)
		id, _ := item["id"].(string)
		if id == "" {
			id, _ = item["call_id"].(string)
		}
		name, _ := item["name"].(string)
		if fn, ok := item["function"].(map[string]any); ok {
			name, _ = fn["name"].(string)
		}
		result.Calls = append(result.Calls, types.ToolCall{ID: id, Name: name})
	}
	return budgetFrom(ctx).finish(ctx, result, true)
}

type budgetTransport struct {
	base     http.RoundTripper
	template *http.Request
}

func budgetClient(client *http.Client, req *http.Request) *http.Client {
	if budgetFrom(req.Context()) == nil {
		return client
	}
	if client == nil {
		client = http.DefaultClient
	}
	scoped := *client
	if _, ok := scoped.Transport.(*budgetTransport); ok {
		return client
	}
	if scoped.Transport == nil {
		scoped.Transport = http.DefaultTransport
	}
	scoped.Transport = &budgetTransport{scoped.Transport, req}
	scoped.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &scoped
}
func (t *budgetTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	c := budgetFrom(ctx)
	get := req.GetBody
	if get == nil {
		get = t.template.GetBody
	}
	var data []byte
	if get != nil {
		if body, err := get(); err == nil {
			data, _ = io.ReadAll(body)
			body.Close()
		}
	}
	size := len(data)
	if size == 0 {
		size = max(0, int(req.ContentLength))
	}
	attempt, err := c.send(ctx, "http", data, size, false)
	if err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			attempt.NoteIssue("cancelled", 0)
		case errors.Is(err, context.DeadlineExceeded):
			attempt.NoteIssue("timeout", 0)
		default:
			attempt.NoteIssue("network", 0)
		}
	} else if resp != nil {
		if resp.StatusCode >= 300 {
			attempt.NoteIssue("http", resp.StatusCode)
		}
		switch resp.StatusCode {
		case 400, 401, 403, 404, 413, 422, 429:
			if e := c.finish(ctx, historyguard.Outcome{NoOutput: true}, false); e != nil {
				resp.Body.Close()
				return nil, e
			}
		}
	}
	return resp, err
}
