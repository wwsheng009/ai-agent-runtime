package subagentbatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

var ErrTurnSuspensionCASUnavailable = errors.New("subagentbatch: turn suspension CAS clear is unavailable")

// ClearTurnSuspensionIfMatch removes one exact parked-turn snapshot without
// allowing a stale sweep/run-end observer to delete a newer park episode.
//
// Stores without the optional atomic capability fail closed. A read-then-delete
// fallback would leave the very TOCTOU window this method exists to close.
func ClearTurnSuspensionIfMatch(ctx context.Context, store BatchStore, record *TurnSuspension) (bool, error) {
	if store == nil || record == nil {
		return false, nil
	}
	sessionID := strings.TrimSpace(record.SessionID)
	turnID := strings.TrimSpace(record.TurnID)
	if sessionID == "" || turnID == "" || record.ParkedAt.IsZero() {
		return false, fmt.Errorf("subagentbatch: parked-turn identity is incomplete")
	}
	episodeID := strings.TrimSpace(record.EpisodeID)
	if cas, ok := store.(TurnSuspensionCASStore); ok && cas != nil {
		return cas.ClearTurnSuspensionIfMatch(
			ctx,
			sessionID,
			turnID,
			episodeID,
			record.ParkedAt,
			record.SettlementEpoch,
		)
	}
	return false, ErrTurnSuspensionCASUnavailable
}

// SupportsTurnSuspensionCAS reports whether a store provides an atomic
// identity-fenced clear. Hosts use it for degraded-path diagnostics and can
// choose an explicit legacy/manual path for old custom stores.
func SupportsTurnSuspensionCAS(store BatchStore) bool {
	if store == nil {
		return false
	}
	_, ok := store.(TurnSuspensionCASStore)
	return ok
}
