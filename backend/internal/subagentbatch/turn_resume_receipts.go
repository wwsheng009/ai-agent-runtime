package subagentbatch

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

func validResumeSnapshot(row *TurnSuspension) bool {
	return row != nil && strings.TrimSpace(row.SessionID) != "" && strings.TrimSpace(row.TurnID) != "" &&
		!row.ParkedAt.IsZero() && row.Epoch >= 0
}

// RecordTurnResumeDelivery charges at most once for the captured result segment.
// Both the receipt insert and the charge commit, or neither does. No identity is
// re-read and upgraded to a newer park, even after a process restart.
func (s *sqliteBatchStore) RecordTurnResumeDelivery(ctx context.Context, expected *TurnSuspension, maxAttempts int, now time.Time) (bool, error) {
	if s == nil || !validResumeSnapshot(expected) {
		return false, nil
	}
	if maxAttempts <= 0 {
		maxAttempts = MaxUnconsumedSettlementRetries
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	inserted, err := tx.ExecContext(ctx, `
INSERT INTO turn_resume_delivery_receipts (session_id, turn_id, episode_id, parked_at, epoch, accepted_at)
SELECT session_id, turn_id, episode_id, parked_at, epoch, ? FROM turn_suspensions
WHERE session_id = ? AND turn_id = ? AND episode_id = ? AND parked_at = ? AND epoch = ?
  AND results_consumed = 0 AND attempt < ? AND status IN (?, ?)
ON CONFLICT DO NOTHING`, formatBatchTime(now), expected.SessionID, expected.TurnID, expected.EpisodeID,
		formatBatchTime(expected.ParkedAt), expected.Epoch, maxAttempts, string(TurnStatusDelivering), string(TurnStatusRunning))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: insert delivery receipt: %w", err)
	}
	written, err := turnStateAffected(inserted, "delivery-receipt")
	if err != nil || !written {
		return false, err
	}
	charged, err := tx.ExecContext(ctx, `
UPDATE turn_suspensions SET attempt = attempt + 1, version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND episode_id = ? AND parked_at = ? AND epoch = ?`,
		formatBatchTime(now), expected.SessionID, expected.TurnID, expected.EpisodeID, formatBatchTime(expected.ParkedAt), expected.Epoch)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: charge delivery receipt: %w", err)
	}
	written, err = turnStateAffected(charged, "delivery-charge")
	if err != nil || !written {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// RepairLegacyTurnAttempt is an automatic, one-shot repair for an exhausted
// legacy episode with no modern accepted-delivery evidence. Its durable receipt
// survives re-parking, re-exhaustion, clearing the row, and process restart.
// Named episodes share a receipt across park timestamps/epochs; anonymous legacy
// rows use their original park timestamp as the only available episode identity.
// Manual ResetTurnAttempt remains a separate operator action.
func (s *sqliteBatchStore) RepairLegacyTurnAttempt(ctx context.Context, expected *TurnSuspension, minAttempt int, now time.Time) (bool, error) {
	if s == nil || !validResumeSnapshot(expected) || expected.Version <= 0 {
		return false, nil
	}
	if minAttempt <= 0 {
		minAttempt = MaxUnconsumedSettlementRetries
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	inserted, err := tx.ExecContext(ctx, `
INSERT INTO turn_resume_legacy_repair_receipts
 (session_id, turn_id, episode_id, parked_at, observed_epoch, observed_version, repaired_at)
SELECT session_id, turn_id, episode_id, parked_at, epoch, version, ? FROM turn_suspensions t
WHERE session_id = ? AND turn_id = ? AND episode_id = ? AND parked_at = ? AND epoch = ? AND version = ?
   AND status = ? AND results_consumed = 0 AND attempt >= ?
   AND NOT EXISTS (SELECT 1 FROM turn_resume_legacy_repair_receipts r
     WHERE r.session_id = t.session_id AND r.turn_id = t.turn_id
       AND r.episode_id = t.episode_id
       AND (t.episode_id <> '' OR r.parked_at = t.parked_at))
   AND NOT EXISTS (SELECT 1 FROM turn_resume_delivery_receipts d
     WHERE d.session_id = t.session_id AND d.turn_id = t.turn_id
       AND d.episode_id = t.episode_id
       AND (t.episode_id <> '' OR d.parked_at = t.parked_at))
ON CONFLICT DO NOTHING`, formatBatchTime(now), expected.SessionID, expected.TurnID, expected.EpisodeID,
		formatBatchTime(expected.ParkedAt), expected.Epoch, expected.Version, string(TurnStatusParked), minAttempt)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: insert legacy repair receipt: %w", err)
	}
	written, err := turnStateAffected(inserted, "legacy-repair-receipt")
	if err != nil || !written {
		return false, err
	}
	reset, err := tx.ExecContext(ctx, `
UPDATE turn_suspensions SET attempt = 0, version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND episode_id = ? AND parked_at = ? AND epoch = ? AND version = ?
  AND status = ? AND results_consumed = 0 AND attempt >= ?`,
		formatBatchTime(now), expected.SessionID, expected.TurnID, expected.EpisodeID,
		formatBatchTime(expected.ParkedAt), expected.Epoch, expected.Version, string(TurnStatusParked), minAttempt)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: apply legacy repair: %w", err)
	}
	written, err = turnStateAffected(reset, "legacy-repair-reset")
	if err != nil || !written {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
