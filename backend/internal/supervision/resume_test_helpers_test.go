package supervision

import "context"

// staticObligationSource serves a fixed ledger for resume tests that do not
// need a real batch store.
type staticObligationSource struct {
	obligations []ObligationRef
	err         error
	parents     []string
}

func (s *staticObligationSource) ListObligations(_ context.Context, parentSessionID string) ([]ObligationRef, error) {
	s.parents = append(s.parents, parentSessionID)
	if s.err != nil {
		return nil, s.err
	}
	return s.obligations, nil
}
