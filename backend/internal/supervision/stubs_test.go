package supervision

import "context"

// stubTeamObligationResolver maps team id -> terminal for supervision tests.
type stubTeamObligationResolver map[string]bool

func (s stubTeamObligationResolver) TeamTerminal(_ context.Context, teamID string) (bool, bool, error) {
	terminal, found := s[teamID]
	return terminal, found, nil
}
