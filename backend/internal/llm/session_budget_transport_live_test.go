//go:build live_budget

package llm

import "net/http"

// BudgetAttemptIDForTest binds the inner transport to the reservation made
// just before RoundTrip. Ledger revisions also advance on settlement/handoff.
func BudgetAttemptIDForTest(req *http.Request) int64 {
	c := budgetFrom(req.Context())
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active.ID()
}

// WrapBudgetHTTPForTest instruments both real provider clients before registration.
// Keep this test-only: no second listener, credential forwarding or global hooks.
func WrapBudgetHTTPForTest(provider LegacyChatProvider, wrap func(http.RoundTripper) http.RoundTripper) {
	p := provider.(*ProviderWrapper)
	for _, client := range []*http.Client{p.httpClient, p.streamHTTPClient} {
		next := client.Transport
		if next == nil {
			next = http.DefaultTransport
		}
		client.Transport = wrap(next)
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
}
