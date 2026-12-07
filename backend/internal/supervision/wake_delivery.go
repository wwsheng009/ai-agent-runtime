package supervision

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

// WakeReasonResultsConsumptionRetryPrefix is the control-plane-only wake
// family used to repair a results-consumption marker after prompt acceptance.
// A per-turn suffix prevents repairs for different turns from coalescing.
const WakeReasonResultsConsumptionRetryPrefix = "turn_results_consumption_retry"

// ResultsConsumptionRetryWakeReason builds a durable marker-only wake reason.
// Optional episode/settlement identity makes separate park segments distinct
// in the scheduler's coalescing key. The one-argument form is retained for
// legacy callers and rows.
func ResultsConsumptionRetryWakeReason(turnID string, identity ...string) string {
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		return WakeReasonResultsConsumptionRetryPrefix
	}
	reason := WakeReasonResultsConsumptionRetryPrefix + ":" + turnID
	episodeID := ""
	settlementIdentity := ""
	if len(identity) > 0 {
		episodeID = strings.TrimSpace(identity[0])
	}
	if len(identity) > 1 {
		settlementIdentity = strings.TrimSpace(identity[1])
	}
	if episodeID != "" {
		reason += ":" + episodeID
	}
	if settlementIdentity != "" {
		sum := sha256.Sum256([]byte(settlementIdentity))
		reason += ":" + hex.EncodeToString(sum[:8])
	}
	return reason
}

// IsSettlementWakeReason reports whether a wake is derived from durable
// obligation state rather than a one-shot event. Settlement wakes are
// level-triggered: re-deriving one after a consumption is the recovery path, so
// the delivered-notify-key ledger must not tombstone them. Duplicate turns are
// prevented by the settlement claim (settlement_already_submitted), not by the
// key.
func IsSettlementWakeReason(reason string) bool {
	return strings.EqualFold(strings.TrimSpace(reason), WakeReasonObligationSettled)
}

// IsResultsConsumptionRetryWake reports whether reason names the marker-only
// repair path.
func IsResultsConsumptionRetryWake(reason string) bool {
	reason = strings.TrimSpace(reason)
	return strings.EqualFold(reason, WakeReasonResultsConsumptionRetryPrefix) ||
		strings.HasPrefix(strings.ToLower(reason), strings.ToLower(WakeReasonResultsConsumptionRetryPrefix)+":")
}

// AcceptedDeliveryError reports a failure that happened after the host had
// durably accepted the wake prompt.  The acceptance boundary is deliberately
// separate from the post-acceptance work: a caller must not submit the same
// prompt again merely because a marker or the model run failed afterwards.
// RetryMarker requests a host-provided marker-only repair; it never authorizes
// another model prompt submission.
type AcceptedDeliveryError struct {
	Err         error
	RetryMarker bool
}

func (e *AcceptedDeliveryError) Error() string {
	if e == nil || e.Err == nil {
		return "supervision wake delivery accepted with post-acceptance failure"
	}
	return e.Err.Error()
}

func (e *AcceptedDeliveryError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// NewAcceptedDeliveryError wraps a post-acceptance failure.  A nil error is
// kept nil so callers can use it at the receipt boundary without inventing a
// failure.
func NewAcceptedDeliveryError(err error, retryMarker bool) error {
	if err == nil {
		return nil
	}
	return &AcceptedDeliveryError{Err: err, RetryMarker: retryMarker}
}

// AcceptedDelivery extracts the post-acceptance classification from err.
func AcceptedDelivery(err error) (*AcceptedDeliveryError, bool) {
	if err == nil {
		return nil, false
	}
	var accepted *AcceptedDeliveryError
	if !errors.As(err, &accepted) || accepted == nil {
		return nil, false
	}
	return accepted, true
}

func joinDeliveryErrors(primary, secondary error) error {
	return errors.Join(primary, secondary)
}
