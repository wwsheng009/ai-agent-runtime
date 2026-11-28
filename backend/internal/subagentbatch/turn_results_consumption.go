package subagentbatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrTurnResultsConsumptionCASUnavailable means that a durable store cannot
// apply an identity-fenced result-consumption receipt. A caller must keep the
// suspension open; there is no turn-only fallback.
var ErrTurnResultsConsumptionCASUnavailable = errors.New(
	"subagentbatch: identity-fenced turn result consumption is unavailable",
)

// MarkTurnResultsConsumedForIdentity applies a result-consumption receipt to
// one exact parked suspension snapshot. The operation is deliberately
// fail-closed: a durable store without the CAS capability is an error, and an
// incomplete identity is never upgraded by reading the current suspension.
func MarkTurnResultsConsumedForIdentity(
	ctx context.Context,
	store BatchStore,
	sessionID, turnID, episodeID string,
	parkedAt time.Time,
	settlementEpoch int,
) (bool, error) {
	if store == nil || !store.IsDurable() {
		return false, nil
	}
	marker, ok := store.(TurnResultsConsumptionCASStore)
	if !ok || marker == nil {
		return false, ErrTurnResultsConsumptionCASUnavailable
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	episodeID = strings.TrimSpace(episodeID)
	if sessionID == "" || turnID == "" || episodeID == "" || parkedAt.IsZero() || settlementEpoch < 0 {
		return false, fmt.Errorf("subagentbatch: turn result consumption identity is incomplete")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	record, ok, err := store.GetTurnSuspension(ctx, sessionID, turnID)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: read parked turn for result receipt: %w", err)
	}
	if !ok || record == nil ||
		strings.TrimSpace(record.EpisodeID) != episodeID ||
		!record.ParkedAt.Equal(parkedAt) ||
		record.SettlementEpoch != settlementEpoch {
		return false, nil
	}
	if record.ResultsConsumed {
		// A duplicate receipt for this exact snapshot is successful and
		// idempotent. The identity check above prevents this shortcut from
		// acknowledging a different episode/settlement segment.
		return true, nil
	}
	return marker.MarkTurnResultsConsumedIfMatch(
		ctx,
		sessionID,
		turnID,
		episodeID,
		parkedAt,
		settlementEpoch,
	)
}

// MarkTurnResultsConsumedForSettlementIdentity resolves the current row only
// to obtain its CAS fields, and first compares the row's complete settlement
// identity with the caller's expected value. A late receipt for an older
// episode therefore becomes a benign stale miss; it cannot mark a newer row
// that reuses the same turn id.
func MarkTurnResultsConsumedForSettlementIdentity(
	ctx context.Context,
	store BatchStore,
	sessionID, turnID, episodeID, expectedSettlementIdentity string,
) (bool, error) {
	if store == nil || !store.IsDurable() {
		return false, nil
	}
	expectedSettlementIdentity = strings.TrimSpace(expectedSettlementIdentity)
	if expectedSettlementIdentity == "" {
		return false, fmt.Errorf("subagentbatch: settlement identity is required")
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	episodeID = strings.TrimSpace(episodeID)
	if sessionID == "" || turnID == "" || episodeID == "" {
		return false, fmt.Errorf("subagentbatch: turn result consumption identity is incomplete")
	}
	if _, ok := store.(TurnResultsConsumptionCASStore); !ok {
		return false, ErrTurnResultsConsumptionCASUnavailable
	}
	record, ok, err := store.GetTurnSuspension(ctx, sessionID, turnID)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: read parked turn for result receipt: %w", err)
	}
	if !ok || record == nil {
		return false, nil
	}
	if strings.TrimSpace(record.EpisodeID) != episodeID ||
		record.SettlementIdentity() != expectedSettlementIdentity {
		return false, nil
	}
	return MarkTurnResultsConsumedForIdentity(
		ctx,
		store,
		sessionID,
		turnID,
		episodeID,
		record.ParkedAt,
		record.SettlementEpoch,
	)
}
