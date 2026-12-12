package subagentbatch

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

// TurnAttentionStore is a separate capability: decision delivery never consumes
// child results or charges/resets the settlement retry budget.
type TurnAttentionStore interface {
	HasTurnAttention(context.Context, *TurnSuspension, string) (bool, error)
	ClaimTurnAttention(context.Context, *TurnSuspension, string, string, time.Time, time.Time) (*TurnSuspension, bool, error)
	AcceptTurnAttention(context.Context, *TurnSuspension, string, time.Time) (bool, error)
	RequireTurnAttention(context.Context, *TurnSuspension, time.Time) (bool, error)
}

func (s *sqliteBatchStore) HasTurnAttention(ctx context.Context, expected *TurnSuspension, key string) (bool, error) {
	if !validResumeSnapshot(expected) || strings.TrimSpace(key) == "" {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	var found bool
	err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM turn_attention_receipts
WHERE session_id = ? AND turn_id = ? AND episode_id = ? AND parked_at = ? AND generation = ? AND attention_key = ?)`,
		expected.SessionID, expected.TurnID, expected.EpisodeID, formatBatchTime(expected.ParkedAt), expected.AttentionGeneration, key).Scan(&found)
	return found, err
}

func (s *sqliteBatchStore) ClaimTurnAttention(ctx context.Context, expected *TurnSuspension, key, owner string, now, until time.Time) (*TurnSuspension, bool, error) {
	if !validResumeSnapshot(expected) || expected.Version <= 0 || strings.TrimSpace(owner) == "" || strings.TrimSpace(key) == "" {
		return nil, false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, false, err
	}
	result, err := db.ExecContext(ctx, `
UPDATE turn_suspensions SET status = ?, lease_owner = ?, lease_until = ?,
 version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND version = ? AND epoch = ?
 AND episode_id = ? AND parked_at = ? AND attention_generation = ?
 AND status IN (?, ?) AND (lease_until IS NULL OR julianday(lease_until) < julianday(?))
 AND NOT EXISTS (SELECT 1 FROM turn_attention_receipts r
   WHERE r.session_id = turn_suspensions.session_id AND r.turn_id = turn_suspensions.turn_id
   AND r.episode_id = turn_suspensions.episode_id AND r.parked_at = turn_suspensions.parked_at
   AND r.generation = turn_suspensions.attention_generation AND r.attention_key = ?)`,
		string(TurnStatusDelivering), owner, formatBatchTime(until), formatBatchTime(now),
		expected.SessionID, expected.TurnID, expected.Version, expected.Epoch,
		expected.EpisodeID, formatBatchTime(expected.ParkedAt), expected.AttentionGeneration,
		string(TurnStatusParked), string(TurnStatusNeedsAttention), formatBatchTime(now), key)
	if err != nil {
		return nil, false, fmt.Errorf("subagentbatch: claim turn attention: %w", err)
	}
	won, err := turnStateAffected(result, "attention-claim")
	if err != nil || !won {
		return nil, false, err
	}
	// Return the captured claim, not an unguarded re-read that might already
	// describe a repark/new cohort.
	claimed := expected.Clone()
	claimed.Version++
	claimed.Status, claimed.LeaseOwner, claimed.LeaseUntil = TurnStatusDelivering, owner, until
	return claimed, true, nil
}

// AcceptTurnAttention records durable prompt acceptance independently of the
// current row: a fast parent may already have reparked or dispatched new work.
// The receipt belongs only to the captured generation. Projection changes still
// require the exact claim, so an old delivery cannot overwrite a new cohort.
func (s *sqliteBatchStore) AcceptTurnAttention(ctx context.Context, expected *TurnSuspension, key string, now time.Time) (bool, error) {
	if !validResumeSnapshot(expected) || expected.LeaseOwner == "" || strings.TrimSpace(key) == "" {
		return false, nil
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
	_, err = tx.ExecContext(ctx, `INSERT INTO turn_attention_receipts
(session_id, turn_id, episode_id, parked_at, generation, attention_key, accepted_at)
VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		expected.SessionID, expected.TurnID, expected.EpisodeID, formatBatchTime(expected.ParkedAt), expected.AttentionGeneration, key, formatBatchTime(now))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: accept turn attention: %w", err)
	}
	_, err = tx.ExecContext(ctx, `UPDATE turn_suspensions
SET status = ?, lease_owner = '', lease_until = NULL, version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND episode_id = ? AND parked_at = ?
 AND epoch = ? AND attention_generation = ? AND status = ? AND lease_owner = ?`,
		string(TurnStatusNeedsAttention), formatBatchTime(now), expected.SessionID, expected.TurnID,
		expected.EpisodeID, formatBatchTime(expected.ParkedAt), expected.Epoch, expected.AttentionGeneration,
		string(TurnStatusDelivering), expected.LeaseOwner)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// RequireTurnAttention is the run-end transition. It keeps unread results and
// the exact identity intact; completion is deliberately not inferred.
func (s *sqliteBatchStore) RequireTurnAttention(ctx context.Context, expected *TurnSuspension, now time.Time) (bool, error) {
	if !validResumeSnapshot(expected) || expected.Version <= 0 {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
UPDATE turn_suspensions SET status = ?, lease_owner = '', lease_until = NULL,
 version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND epoch = ? AND version = ?
 AND episode_id = ? AND parked_at = ? AND attention_generation = ?
 AND status IN (?, ?, ?)`,
		string(TurnStatusNeedsAttention), formatBatchTime(now),
		expected.SessionID, expected.TurnID, expected.Epoch, expected.Version,
		expected.EpisodeID, formatBatchTime(expected.ParkedAt), expected.AttentionGeneration,
		string(TurnStatusParked), string(TurnStatusRunning), string(TurnStatusDelivering))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: require turn attention: %w", err)
	}
	return turnStateAffected(result, "attention-required")
}
