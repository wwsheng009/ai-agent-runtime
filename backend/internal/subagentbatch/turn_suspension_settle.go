package subagentbatch

import (
	"context"
	"strings"
)

// TurnSettlementOutcome is the durable result of settling one observed parked
// turn snapshot. The store makes the bump-or-clear decision as one transition;
// callers only react to the outcome and never branch on HasChildResults
// themselves.
type TurnSettlementOutcome string

const (
	// TurnSettlementCleared: obligations were settled and the suspension row
	// was removed.
	TurnSettlementCleared TurnSettlementOutcome = "cleared"
	// TurnSettlementRetryBumped: result-bearing children are still unread, so
	// the settlement epoch/retry budget was advanced for another resume.
	TurnSettlementRetryBumped TurnSettlementOutcome = "retry_bumped"
	// TurnSettlementRetryExhausted: the bounded automatic resume budget is
	// already exhausted; the record intentionally stays parked for explicit
	// user/host recovery.
	TurnSettlementRetryExhausted TurnSettlementOutcome = "retry_exhausted"
	// TurnSettlementStale: the observed snapshot no longer matches the durable
	// row (episode/parked-at/version changed, row gone, or results became
	// consumed). No mutation was applied.
	TurnSettlementStale TurnSettlementOutcome = "stale"
)

// TurnSuspensionSettlementStore is the optional single-transition settlement
// capability. It replaces the caller-side "if child results then bump else
// clear" branch with one snapshot-fenced store operation.
type TurnSuspensionSettlementStore interface {
	SettleTurnSuspension(
		ctx context.Context,
		record *TurnSuspension,
		maxRetries int,
	) (TurnSettlementOutcome, error)
}

// SettleTurnSuspensionIfSupported invokes the atomic settlement capability.
// supported=false means the caller must retain its legacy stepwise fallback
// (for custom/test stores only); it is never a successful settlement.
func SettleTurnSuspensionIfSupported(
	ctx context.Context,
	store BatchStore,
	record *TurnSuspension,
	maxRetries int,
) (outcome TurnSettlementOutcome, supported bool, err error) {
	if store == nil || record == nil {
		return TurnSettlementStale, true, nil
	}
	settler, ok := store.(TurnSuspensionSettlementStore)
	if !ok || settler == nil {
		return "", false, nil
	}
	if strings.TrimSpace(record.SessionID) == "" || strings.TrimSpace(record.TurnID) == "" {
		return TurnSettlementStale, true, nil
	}
	outcome, err = settler.SettleTurnSuspension(ctx, record, maxRetries)
	return outcome, true, err
}
