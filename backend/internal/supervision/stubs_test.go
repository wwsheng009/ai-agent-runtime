package supervision

import (
	"context"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// stubTeamObligationResolver maps team id -> terminal for supervision tests.
type stubTeamObligationResolver map[string]bool

func (s stubTeamObligationResolver) TeamExecution(_ context.Context, teamID string) (subagentbatch.ExecutionRecord, bool, error) {
	terminal, found := s[teamID]
	return stubObligationViewForTerminal(terminal, found)
}

// stubObligationViewForTerminal converts a fake's legacy bool answer into the
// single execution record every resolver now implements.
func stubObligationViewForTerminal(terminal, found bool) (subagentbatch.ExecutionRecord, bool, error) {
	if !found {
		return subagentbatch.ExecutionRecord{}, false, nil
	}
	status := subagentbatch.ExecutionRunning
	if terminal {
		status = subagentbatch.ExecutionSucceeded
	}
	return subagentbatch.ExecutionRecord{Status: status}, true, nil
}
