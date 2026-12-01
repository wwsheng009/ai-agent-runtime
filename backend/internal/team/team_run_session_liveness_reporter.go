package team

// TeamRunSessionLivenessReporter reports whether session liveness validation is
// actually active on a store.
//
// The capability tables used to hardcode worker_session_liveness as
// "unsupported" even after preflight and Start began rejecting snapshot
// teammates bound to deleted sessions. Clients therefore kept rendering an
// "unsupported" warning for behavior the server already performed. Reporting
// the real state keeps the advertised capability and the enforced behavior in
// agreement.
type TeamRunSessionLivenessReporter interface {
	// TeamRunSessionLivenessEnabled reports whether the configured checker can
	// actually query runtime session storage. A checker that is installed but
	// has no session manager/storage is only an unknown-result fallback and
	// must not be advertised as supported.
	TeamRunSessionLivenessEnabled() bool
}

// TeamRunSessionLivenessAvailability is an optional extension implemented by
// adapters whose checker can distinguish "installed" from "queryable". Stores
// keep the fallback behavior for older/custom checkers: installing one still
// means the checker is active unless the adapter explicitly reports otherwise.
type TeamRunSessionLivenessAvailability interface {
	SessionLivenessAvailable() bool
}

// TeamRunSessionLivenessEnabled reports whether a session existence checker is
// installed on this store and has a queryable runtime session source.
func (s *SQLiteStore) TeamRunSessionLivenessEnabled() bool {
	checker := s.teamRunSessionLiveness()
	if checker == nil {
		return false
	}
	if availability, ok := checker.(TeamRunSessionLivenessAvailability); ok {
		return availability.SessionLivenessAvailable()
	}
	return true
}
