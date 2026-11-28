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
	// TeamRunSessionLivenessEnabled reports whether a session existence checker
	// is installed, i.e. whether preflight and Start reject missing sessions.
	TeamRunSessionLivenessEnabled() bool
}

// TeamRunSessionLivenessEnabled reports whether a session existence checker is
// installed on this store.
func (s *SQLiteStore) TeamRunSessionLivenessEnabled() bool {
	return s.teamRunSessionLiveness() != nil
}
