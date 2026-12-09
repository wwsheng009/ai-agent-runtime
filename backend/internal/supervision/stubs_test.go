package supervision

import (
	"context"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// stubTeamObligationResolver maps team id -> terminal for supervision tests.
type stubTeamObligationResolver map[string]bool

func (s stubTeamObligationResolver) TeamObligationView(_ context.Context, teamID string) (subagentbatch.ObligationView, bool, error) {
	terminal, found := s[teamID]
	return stubObligationViewForTerminal(terminal, found)
}

// stubObligationViewForTerminal converts a fake's legacy bool answer into the
// single view contract every resolver now implements.
func stubObligationViewForTerminal(terminal, found bool) (subagentbatch.ObligationView, bool, error) {
	if !found {
		return subagentbatch.ObligationView{}, false, nil
	}
	if terminal {
		return subagentbatch.ObligationView{State: subagentbatch.ObligationSucceeded, Terminal: true}, true, nil
	}
	return subagentbatch.ObligationView{State: subagentbatch.ObligationRunning}, true, nil
}
