package supervision

import (
	"context"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// ParentTurnState is the durable logical state used by admission.
type ParentTurnState string

const (
	ParentTurnRunning   ParentTurnState = "running"
	ParentTurnParked    ParentTurnState = "parked"
	ParentTurnFinalized ParentTurnState = "finalized"
	ParentTurnCanceled  ParentTurnState = "canceled"
	ParentTurnUnknown   ParentTurnState = "unknown"
)

// ParentTurnSnapshot is the host-provided durable view of one parent session.
// It intentionally contains only scalar identity/phase fields so both CLI and
// API adapters can build it from their existing runtime state stores.
type ParentTurnSnapshot struct {
	SessionID          string
	Status             string
	CurrentTurnID      string
	CurrentEpisodeID   string
	SuspendedTurnID    string
	SuspendedEpisodeID string
	FinalizedTurnID    string
	FinalizedEpisodeID string
	Phase              ParentTurnState
}

// WakeIdentity returns the logical turn/episode an attention wake should carry.
// It is used by approval projections, which are not settlement wakes but still
// must not route by "idle" alone. The phase selects the authoritative pair;
// unknown legacy state falls back in current -> suspended -> finalized order.
func (s *ParentTurnSnapshot) WakeIdentity() (turnID, episodeID string) {
	if s == nil {
		return "", ""
	}
	switch normalizeParentTurnState(s.Phase) {
	case ParentTurnParked:
		return firstNonEmptyString(s.SuspendedTurnID, s.CurrentTurnID, s.FinalizedTurnID),
			firstNonEmptyString(s.SuspendedEpisodeID, s.CurrentEpisodeID, s.FinalizedEpisodeID)
	case ParentTurnFinalized, ParentTurnCanceled:
		return firstNonEmptyString(s.FinalizedTurnID, s.CurrentTurnID, s.SuspendedTurnID),
			firstNonEmptyString(s.FinalizedEpisodeID, s.CurrentEpisodeID, s.SuspendedEpisodeID)
	case ParentTurnRunning:
		return firstNonEmptyString(s.CurrentTurnID, s.SuspendedTurnID, s.FinalizedTurnID),
			firstNonEmptyString(s.CurrentEpisodeID, s.SuspendedEpisodeID, s.FinalizedEpisodeID)
	default:
		return firstNonEmptyString(s.CurrentTurnID, s.SuspendedTurnID, s.FinalizedTurnID),
			firstNonEmptyString(s.CurrentEpisodeID, s.SuspendedEpisodeID, s.FinalizedEpisodeID)
	}
}

// AdoptSuspension projects the durable §6.12 parked-turn record onto this
// runtime-state snapshot. The suspension ledger is the source of truth; the
// RuntimeState fields are a cache written at run finalization. A suspension can
// land after that cache was finalized (the dispatch-before-park race), so every
// admission/read path must be able to recover Parked from the ledger instead of
// treating the stale cache as authoritative.
//
// A busy runtime state always wins: an actually executing/approval-blocked turn
// must not be reclassified as parked by a late record. An existing different
// suspension also wins, so an older record cannot steal a newer parked turn.
// The FinalizedTurnID marker is intentionally left intact; admission treats an
// explicit matching suspension as stronger evidence than an older finalization
// marker.
func (s *ParentTurnSnapshot) AdoptSuspension(record *subagentbatch.TurnSuspension) bool {
	if s == nil || record == nil {
		return false
	}
	turnID := strings.TrimSpace(record.TurnID)
	if turnID == "" || isBusyRuntimeStatus(s.Status) {
		return false
	}
	currentTurnID := strings.TrimSpace(s.CurrentTurnID)
	suspendedTurnID := strings.TrimSpace(s.SuspendedTurnID)
	finalizedTurnID := strings.TrimSpace(s.FinalizedTurnID)
	if suspendedTurnID != "" && suspendedTurnID != turnID {
		return false
	}
	if suspendedTurnID == "" && currentTurnID != "" && currentTurnID != turnID && finalizedTurnID != turnID {
		return false
	}
	if currentTurnID == turnID {
		// The parked turn has no executing run: keep the identity in the
		// suspended fields only, matching the actor's finalization contract.
		s.CurrentTurnID = ""
		s.CurrentEpisodeID = ""
	}
	s.SuspendedTurnID = turnID
	if episodeID := strings.TrimSpace(record.EpisodeID); episodeID != "" {
		s.SuspendedEpisodeID = episodeID
	}
	s.Phase = ParentTurnParked
	return true
}

// ParentTurnStateResolver reads the parent session's durable turn snapshot.
// Returning an error keeps the wake durable (RetryAdmission); it never falls
// back to "idle means resumable".
type ParentTurnStateResolver interface {
	ResolveParentTurn(ctx context.Context, sessionID string) (*ParentTurnSnapshot, error)
}

// ParentTurnSnapshotFunc adapts a host callback to ParentTurnStateResolver.
type ParentTurnSnapshotFunc func(ctx context.Context, sessionID string) (*ParentTurnSnapshot, error)

func (f ParentTurnSnapshotFunc) ResolveParentTurn(ctx context.Context, sessionID string) (*ParentTurnSnapshot, error) {
	if f == nil {
		return nil, fmt.Errorf("parent turn snapshot resolver is nil")
	}
	return f(ctx, sessionID)
}

func normalizeParentTurnState(state ParentTurnState) ParentTurnState {
	switch ParentTurnState(strings.ToLower(strings.TrimSpace(string(state)))) {
	case ParentTurnRunning:
		return ParentTurnRunning
	case ParentTurnParked:
		return ParentTurnParked
	case ParentTurnFinalized:
		return ParentTurnFinalized
	case ParentTurnCanceled:
		return ParentTurnCanceled
	default:
		return ParentTurnUnknown
	}
}

func isBusyRuntimeStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "waiting_approval", "waiting_input", "rewinding":
		return true
	default:
		return false
	}
}
