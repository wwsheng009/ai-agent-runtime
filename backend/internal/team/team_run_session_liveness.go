package team

import (
	"context"
	"strings"
)

// TeamRunSessionLiveness reports whether a runtime session id still exists.
//
// Preflight and Start both project the Run snapshot into a legacy Team, and
// both previously accepted any non-empty session_id. A snapshot pointing at a
// deleted session therefore preflighted as ready and only failed after Start
// consumed the Run (task summary "[SESSION_NOT_FOUND] ..."), leaving a
// terminal Run for a mistake that was detectable up front.
type TeamRunSessionLiveness interface {
	// SessionExists reports whether sessionID is a live runtime session.
	// Implementations must treat an empty id as absent.
	SessionExists(ctx context.Context, sessionID string) bool
}

// SetTeamRunSessionLiveness configures optional session validation for Team Run
// preflight and Start. When unset, session existence is not checked and only
// the empty-session rule applies (the previous behavior).
func (s *SQLiteStore) SetTeamRunSessionLiveness(checker TeamRunSessionLiveness) {
	if s == nil {
		return
	}
	s.sessionLivenessMu.Lock()
	s.sessionLiveness = checker
	s.sessionLivenessMu.Unlock()
}

func (s *SQLiteStore) teamRunSessionLiveness() TeamRunSessionLiveness {
	if s == nil {
		return nil
	}
	s.sessionLivenessMu.RLock()
	defer s.sessionLivenessMu.RUnlock()
	return s.sessionLiveness
}

// applySessionLivenessFindings appends one blocker per snapshot teammate whose
// bound session no longer exists. It is a no-op when no checker is configured
// or the session id is empty (the empty case is already reported separately).
func (s *SQLiteStore) applySessionLivenessFindings(ctx context.Context, projection *teamRunProjection) {
	if s == nil || projection == nil {
		return
	}
	checker := s.teamRunSessionLiveness()
	if checker == nil {
		return
	}
	reported := make(map[string]struct{}, len(projection.Teammates))
	for _, mate := range projection.Teammates {
		sessionID := strings.TrimSpace(mate.SessionID)
		if sessionID == "" {
			continue
		}
		key := strings.ToLower(sessionID)
		if _, seen := reported[key]; seen {
			continue
		}
		if checker.SessionExists(ctx, sessionID) {
			continue
		}
		reported[key] = struct{}{}
		projection.Findings = append(projection.Findings, PreflightFinding{
			Severity:    PreflightSeverityBlocker,
			Code:        PreflightCodeTeammateSessionMissing,
			TeamID:      projection.Team.ID,
			TeammateID:  mate.ID,
			Message:     "The teammate is bound to a runtime session that does not exist: " + sessionID,
			Remediation: "Bind the teammate to an existing runtime session before starting the Run.",
		})
	}
}
