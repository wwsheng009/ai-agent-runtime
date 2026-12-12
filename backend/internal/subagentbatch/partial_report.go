package subagentbatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

// PartialReportConfig bounds how often a parked turn reports partial
// completion to the model. The fallback sweep runs on its own cadence; this
// config only governs delivery decisions.
type PartialReportConfig struct {
	// Debounce is the minimum delay after the first successful terminal before
	// a partial report is allowed. Failures bypass it.
	Debounce time.Duration
	// MinGap coalesces successful terminal deltas that arrive close together.
	MinGap time.Duration
	// MaxPerEpoch caps partial reports for one park episode.
	MaxPerEpoch int
	// FallbackInterval is the periodic sweep cadence used to repair a lost
	// edge event. It does not gate edge delivery.
	FallbackInterval time.Duration
}

// DefaultPartialReportConfig returns the documented defaults: failures are
// immediate, successful completions coalesce for 30s, and the sweep repairs
// lost edges every 5 minutes.
func DefaultPartialReportConfig() PartialReportConfig {
	return PartialReportConfig{
		Debounce:         2 * time.Second,
		MinGap:           30 * time.Second,
		MaxPerEpoch:      5,
		FallbackInterval: 5 * time.Minute,
	}
}

// NewlyTerminalObligations returns terminal views that have not been reported
// yet. Order follows the obligation order on the record so delivery is stable.
func NewlyTerminalObligations(views []ObligationView, reportedIDs []string) []ObligationView {
	if len(views) == 0 {
		return nil
	}
	reported := make(map[string]struct{}, len(reportedIDs))
	for _, id := range reportedIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed != "" {
			reported[trimmed] = struct{}{}
		}
	}
	delta := make([]ObligationView, 0, len(views))
	for _, view := range views {
		if !view.Terminal {
			continue
		}
		if _, ok := reported[strings.TrimSpace(view.ID)]; ok {
			continue
		}
		delta = append(delta, view)
	}
	return delta
}

// PartialReportDue decides whether one delta may be delivered now. The second
// return value is a stable reason for metrics/logs.
func PartialReportDue(record *TurnSuspension, delta []ObligationView, now time.Time, cfg PartialReportConfig) (bool, string) {
	if len(delta) == 0 {
		return false, "no_delta"
	}
	if record == nil {
		return false, "no_record"
	}
	if record.Status != "" && record.Status != TurnStatusParked && record.Status != TurnStatusNeedsAttention {
		return false, "not_parked"
	}
	if cfg.MaxPerEpoch > 0 && record.ReportSeq >= cfg.MaxPerEpoch {
		return false, "budget_exhausted"
	}
	if hasFailureDelta(delta) {
		// A failure is actionable immediately: the parent may cancel siblings.
		return true, "failure_immediate"
	}
	if record.LastReportAt.IsZero() {
		if cfg.Debounce > 0 && !record.ParkedAt.IsZero() && now.Sub(record.ParkedAt) < cfg.Debounce {
			return false, "debounce"
		}
		return true, "first_report"
	}
	if cfg.MinGap > 0 && now.Sub(record.LastReportAt) < cfg.MinGap {
		return false, "min_gap"
	}
	return true, "delta"
}

func hasFailureDelta(delta []ObligationView) bool {
	for _, view := range delta {
		if view.Terminal && view.State != ObligationSucceeded {
			return true
		}
	}
	return false
}

// PartialReportDeltaHash is a stable identity for one delta; it is part of the
// delivery dedup key so a crash replay cannot report the same batch twice.
func PartialReportDeltaHash(delta []ObligationView) string {
	ids := make([]string, 0, len(delta))
	for _, view := range delta {
		ids = append(ids, strings.TrimSpace(view.ID))
	}
	sort.Strings(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, "\x00")))
	return hex.EncodeToString(sum[:8])
}

// MarkPartialReportDelivered records one delivered partial report. The update is a
// single version-CAS row write: merge the current watermark with deltaIDs,
// increment report_seq, and bump version. A stale writer gets ok=false.
func (s *sqliteBatchStore) MarkPartialReportDelivered(
	ctx context.Context,
	sessionID, turnID string,
	expectedVersion int64,
	deltaIDs []string,
	now time.Time,
) (bool, error) {
	if s == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" || len(deltaIDs) == 0 {
		return false, nil
	}
	record, found, err := s.GetTurnSuspension(ctx, sessionID, turnID)
	if err != nil || !found || record == nil {
		return false, err
	}
	if record.Status != "" && record.Status != TurnStatusParked && record.Status != TurnStatusNeedsAttention {
		return false, nil
	}
	if expectedVersion > 0 && record.Version != expectedVersion {
		return false, nil
	}
	merged := mergeObligationIDs(record.ReportedObligationIDs, deltaIDs)
	encoded, err := json.Marshal(merged)
	if err != nil {
		return false, err
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
UPDATE turn_suspensions
SET report_seq = report_seq + 1,
	last_report_at = ?,
	reported_obligation_ids_json = ?,
	version = version + 1,
	updated_at = ?
WHERE session_id = ? AND turn_id = ? AND version = ?`,
		formatBatchTime(now), string(encoded), formatBatchTime(now),
		sessionID, turnID, record.Version)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}

	return affected == 1, nil
}

func mergeObligationIDs(existing, delta []string) []string {
	seen := make(map[string]struct{}, len(existing)+len(delta))
	out := make([]string, 0, len(existing)+len(delta))
	for _, id := range append(append([]string{}, existing...), delta...) {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}
