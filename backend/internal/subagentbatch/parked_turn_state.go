package subagentbatch

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// ParkedTurnState is the S8 single-row state machine for one parked turn. The
// legacy tables (turn_suspensions + supervision wake/claim stores) remain
// authoritative during the migration; this projection is dual-written first and
// becomes the read side only after the shadow-read comparison passes.
type ParkedTurnState string

const (
	ParkedTurnStateParked    ParkedTurnState = "parked"
	ParkedTurnStateWakeReady ParkedTurnState = "wake_ready"
	ParkedTurnStateClaimed   ParkedTurnState = "claimed"
	ParkedTurnStateSubmitted ParkedTurnState = "submitted"
	ParkedTurnStateConsumed  ParkedTurnState = "consumed"
	ParkedTurnStateSettled   ParkedTurnState = "settled"
)

// ParkedTurnStateRecord is one durable projection row. Zero times mean the
// transition has not happened for this park episode.
type ParkedTurnStateRecord struct {
	SessionID       string
	TurnID          string
	EpisodeID       string
	RootScopeID     string
	SettlementEpoch int
	State           ParkedTurnState
	Attempt         int
	NextAttemptAt   time.Time
	ClaimedBy       string
	ClaimedAt       time.Time
	SubmittedAt     time.Time
	ConsumedAt      time.Time
	UpdatedAt       time.Time
}

// ParkedTurnStateStore is the optional projection surface. It is deliberately
// separate from BatchStore so existing fakes and alternate stores keep
// compiling while the SQLite store grows the new table.
type ParkedTurnStateStore interface {
	GetParkedTurnState(ctx context.Context, sessionID, turnID string) (*ParkedTurnStateRecord, bool, error)
	ListDueParkedTurns(ctx context.Context, now time.Time, limit int) ([]ParkedTurnStateRecord, error)
	UpdateParkedTurnState(ctx context.Context, sessionID, turnID string, state ParkedTurnState, nextAttemptAt time.Time) (bool, error)
	// MarkParkedTurnWakeReady arms the projection only from "parked". A sweep
	// that re-observes an already consumed/submitted turn must not move it back
	// to a runnable state.
	MarkParkedTurnWakeReady(ctx context.Context, sessionID, turnID string) (bool, error)
	// ListParkedTurns returns the unsettled work set (parked + wake_ready).
	// Consumed/submitted rows are deliberately excluded: they are already
	// resumed and must not be re-armed by the sweep.
	ListParkedTurns(ctx context.Context, limit int) ([]ParkedTurnStateRecord, error)
	ClaimParkedTurnResume(ctx context.Context, sessionID, turnID, claimKey string, claimedAt time.Time) (bool, error)
	RenewParkedTurnClaim(ctx context.Context, sessionID, turnID, claimKey string, at time.Time) (bool, error)
	MarkParkedTurnSubmitted(ctx context.Context, sessionID, turnID, claimKey string) (bool, error)
	ReleaseParkedTurnClaim(ctx context.Context, sessionID, turnID, claimKey string) (bool, error)
	GetParkedTurnClaim(ctx context.Context, claimKey string) (*ParkedTurnStateRecord, bool, error)
	ListStaleParkedTurnClaims(ctx context.Context, before time.Time, limit int) ([]ParkedTurnStateRecord, error)
	MarkParkedTurnRecovered(ctx context.Context, sessionID, turnID string, submitted bool) (bool, error)
	// MarkParkedTurnDelivered closes a settlement wake that was delivered as a
	// notification (no resume claim), so the next drain does not repeat it.
	MarkParkedTurnDelivered(ctx context.Context, sessionID, turnID string) (bool, error)
}

func (s *sqliteBatchStore) upsertParkedTurnState(ctx context.Context, record *TurnSuspension, state ParkedTurnState) error {
	if s == nil || record == nil {
		return nil
	}
	sessionID := strings.TrimSpace(record.SessionID)
	turnID := strings.TrimSpace(record.TurnID)
	if sessionID == "" || turnID == "" {
		return nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `
INSERT INTO parked_turn_states (
	session_id, turn_id, episode_id, root_scope_id, settlement_epoch,
	state, attempt, next_attempt_at, claimed_by, claimed_at, submitted_at,
	consumed_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, 0, NULL, '', NULL, NULL, NULL, ?)
ON CONFLICT(session_id, turn_id) DO UPDATE SET
	episode_id = excluded.episode_id,
	root_scope_id = excluded.root_scope_id,
	settlement_epoch = excluded.settlement_epoch,
	state = excluded.state,
	attempt = 0,
	next_attempt_at = NULL,
	claimed_by = '',
	claimed_at = NULL,
	submitted_at = NULL,
	consumed_at = NULL,
	updated_at = excluded.updated_at
`, sessionID, turnID, record.EpisodeID, record.RootScopeID, record.SettlementEpoch,
		string(state), formatBatchTime(Now()))
	if err != nil {
		return fmt.Errorf("subagentbatch: project parked turn state: %w", err)
	}
	return nil
}

func (s *sqliteBatchStore) deleteParkedTurnState(ctx context.Context, sessionID, turnID string) error {
	if s == nil {
		return nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx,
		`DELETE FROM parked_turn_states WHERE session_id = ? AND turn_id = ?`,
		sessionID, turnID); err != nil {
		return fmt.Errorf("subagentbatch: delete parked turn state: %w", err)
	}
	return nil
}

// advanceParkedTurnSettlementState re-arms the projection when a bounded
// unconsumed-result retry advances the settlement epoch.
func (s *sqliteBatchStore) advanceParkedTurnSettlementState(ctx context.Context, sessionID, turnID string) error {
	if s == nil {
		return nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `
UPDATE parked_turn_states
SET settlement_epoch = settlement_epoch + 1,
	state = ?,
	attempt = attempt + 1,
	next_attempt_at = NULL,
	claimed_by = '',
	claimed_at = NULL,
	submitted_at = NULL,
	consumed_at = NULL,
	updated_at = ?
WHERE session_id = ? AND turn_id = ?`,
		string(ParkedTurnStateParked), formatBatchTime(Now()), sessionID, turnID); err != nil {
		return fmt.Errorf("subagentbatch: advance parked turn state: %w", err)
	}
	return nil
}

func (s *sqliteBatchStore) markParkedTurnConsumedState(ctx context.Context, sessionID, turnID string) error {
	if s == nil {
		return nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return err
	}
	now := formatBatchTime(Now())
	if _, err := db.ExecContext(ctx, `
UPDATE parked_turn_states
SET state = ?, consumed_at = ?, updated_at = ?
WHERE session_id = ? AND turn_id = ?`,
		string(ParkedTurnStateConsumed), now, now, sessionID, turnID); err != nil {
		return fmt.Errorf("subagentbatch: mark parked turn consumed: %w", err)
	}
	return nil
}

// GetParkedTurnState returns the projection row for one turn.
func (s *sqliteBatchStore) GetParkedTurnState(ctx context.Context, sessionID, turnID string) (*ParkedTurnStateRecord, bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return nil, false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, false, err
	}
	row := db.QueryRowContext(ctx, `
SELECT session_id, turn_id, episode_id, root_scope_id, settlement_epoch,
	state, attempt, next_attempt_at, claimed_by, claimed_at, submitted_at,
	consumed_at, updated_at
FROM parked_turn_states
WHERE session_id = ? AND turn_id = ?`, sessionID, turnID)
	record, err := scanParkedTurnState(row)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("subagentbatch: read parked turn state: %w", err)
	}
	return record, true, nil
}

// ListDueParkedTurns returns wake-ready rows whose next attempt is due.
func (s *sqliteBatchStore) ListDueParkedTurns(ctx context.Context, now time.Time, limit int) ([]ParkedTurnStateRecord, error) {
	if s == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 64
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
SELECT session_id, turn_id, episode_id, root_scope_id, settlement_epoch,
	state, attempt, next_attempt_at, claimed_by, claimed_at, submitted_at,
	consumed_at, updated_at
FROM parked_turn_states
WHERE state = ? AND (next_attempt_at IS NULL OR next_attempt_at <= ?)
ORDER BY next_attempt_at ASC, updated_at ASC
LIMIT ?`, string(ParkedTurnStateWakeReady), formatBatchTime(now), limit)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list due parked turns: %w", err)
	}
	defer rows.Close()
	records := make([]ParkedTurnStateRecord, 0, limit)
	for rows.Next() {
		record, scanErr := scanParkedTurnState(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("subagentbatch: scan due parked turn: %w", scanErr)
		}
		records = append(records, *record)
	}
	return records, rows.Err()
}

// ListParkedTurns returns every non-settled projection row, oldest first. It
// deliberately includes consumed/submitted rows so the sweep sees the same work
// set as the legacy store-wide scan; MarkParkedTurnWakeReady is the CAS that
// prevents an already resumed turn from being re-armed. A non-positive limit
// means no limit.
func (s *sqliteBatchStore) ListParkedTurns(ctx context.Context, limit int) ([]ParkedTurnStateRecord, error) {
	if s == nil {
		return nil, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	bound := -1
	if limit > 0 {
		bound = limit
	}
	rows, err := db.QueryContext(ctx, `
SELECT session_id, turn_id, episode_id, root_scope_id, settlement_epoch,
	state, attempt, next_attempt_at, claimed_by, claimed_at, submitted_at,
	consumed_at, updated_at
FROM parked_turn_states
WHERE state <> ?
ORDER BY updated_at ASC
LIMIT ?`, string(ParkedTurnStateSettled), bound)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list parked turns: %w", err)
	}
	defer rows.Close()
	records := make([]ParkedTurnStateRecord, 0, 16)
	for rows.Next() {
		record, scanErr := scanParkedTurnState(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("subagentbatch: scan parked turn: %w", scanErr)
		}
		records = append(records, *record)
	}
	return records, rows.Err()
}

// MarkParkedTurnDelivered closes a notification-only settlement delivery.
func (s *sqliteBatchStore) MarkParkedTurnDelivered(ctx context.Context, sessionID, turnID string) (bool, error) {
	if s == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	now := formatBatchTime(Now())
	result, err := db.ExecContext(ctx, `
UPDATE parked_turn_states
SET state = ?, submitted_at = ?, claimed_by = '', claimed_at = NULL, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND state IN (?, ?)`,
		string(ParkedTurnStateSubmitted), now, now, sessionID, turnID,
		string(ParkedTurnStateParked), string(ParkedTurnStateWakeReady))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: mark parked turn delivered: %w", err)
	}
	return parkedTurnStateAffected(result, "delivered")
}

// UpdateParkedTurnState is the transition primitive used by the migration and
// its tests. A zero nextAttemptAt means "no scheduled attempt".
func (s *sqliteBatchStore) UpdateParkedTurnState(
	ctx context.Context,
	sessionID, turnID string,
	state ParkedTurnState,
	nextAttemptAt time.Time,
) (bool, error) {
	if s == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	var next interface{}
	if !nextAttemptAt.IsZero() {
		next = formatBatchTime(nextAttemptAt)
	}
	result, err := db.ExecContext(ctx, `
UPDATE parked_turn_states
SET state = ?, next_attempt_at = ?, updated_at = ?
WHERE session_id = ? AND turn_id = ?`,
		string(state), next, formatBatchTime(Now()), sessionID, turnID)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: update parked turn state: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("subagentbatch: inspect parked turn update: %w", err)
	}
	return affected == 1, nil
}

// MarkParkedTurnWakeReady transitions parked -> wake_ready. It is a compare-
// and-set on the projected state so an already resumed turn is never re-armed.
func (s *sqliteBatchStore) MarkParkedTurnWakeReady(ctx context.Context, sessionID, turnID string) (bool, error) {
	if s == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
UPDATE parked_turn_states
SET state = ?, next_attempt_at = NULL, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND state = ?`,
		string(ParkedTurnStateWakeReady), formatBatchTime(Now()), sessionID, turnID,
		string(ParkedTurnStateParked))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: mark parked turn wake ready: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("subagentbatch: inspect parked turn wake-ready: %w", err)
	}
	return affected == 1, nil
}

// MarkParkedTurnClaimed transitions parked/wake_ready -> claimed.
func (s *sqliteBatchStore) MarkParkedTurnClaimed(ctx context.Context, sessionID, turnID, claimedBy string) (bool, error) {
	if s == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	now := formatBatchTime(Now())
	result, err := db.ExecContext(ctx, `
UPDATE parked_turn_states
SET state = ?, claimed_by = ?, claimed_at = ?, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND state IN (?, ?)`,
		string(ParkedTurnStateClaimed), strings.TrimSpace(claimedBy), now, now,
		sessionID, turnID, string(ParkedTurnStateParked), string(ParkedTurnStateWakeReady))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: mark parked turn claimed: %w", err)
	}
	return parkedTurnStateAffected(result, "claimed")
}

// ClaimParkedTurnResume is the exactly-once claim CAS. claimed_by is the fence
// token and attempt counts delivery attempts for this park episode.
func (s *sqliteBatchStore) ClaimParkedTurnResume(
	ctx context.Context,
	sessionID, turnID, claimKey string,
	claimedAt time.Time,
) (bool, error) {
	if s == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	claimKey = strings.TrimSpace(claimKey)
	if sessionID == "" || turnID == "" || claimKey == "" {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	at := formatBatchTime(claimedAt)
	result, err := db.ExecContext(ctx, `
UPDATE parked_turn_states
SET state = ?, claimed_by = ?, claimed_at = ?, attempt = attempt + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND state IN (?, ?, ?)`,
		string(ParkedTurnStateClaimed), claimKey, at, at, sessionID, turnID,
		string(ParkedTurnStateParked), string(ParkedTurnStateWakeReady), string(ParkedTurnStateConsumed))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: claim parked turn resume: %w", err)
	}
	return parkedTurnStateAffected(result, "claimed")
}

// RenewParkedTurnClaim extends the lease for the current claim holder.
func (s *sqliteBatchStore) RenewParkedTurnClaim(
	ctx context.Context,
	sessionID, turnID, claimKey string,
	at time.Time,
) (bool, error) {
	if s == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	claimKey = strings.TrimSpace(claimKey)
	if sessionID == "" || turnID == "" || claimKey == "" {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	renewedAt := formatBatchTime(at)
	result, err := db.ExecContext(ctx, `
UPDATE parked_turn_states
SET claimed_at = ?, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND state = ? AND claimed_by = ?`,
		renewedAt, renewedAt, sessionID, turnID,
		string(ParkedTurnStateClaimed), claimKey)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: renew parked turn claim: %w", err)
	}
	return parkedTurnStateAffected(result, "renewed")
}

// MarkParkedTurnSubmitted transitions claimed -> submitted only for the holder.
func (s *sqliteBatchStore) MarkParkedTurnSubmitted(ctx context.Context, sessionID, turnID, claimKey string) (bool, error) {
	if s == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	claimKey = strings.TrimSpace(claimKey)
	if sessionID == "" || turnID == "" || claimKey == "" {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	now := formatBatchTime(Now())
	result, err := db.ExecContext(ctx, `
UPDATE parked_turn_states
SET state = ?, submitted_at = COALESCE(submitted_at, ?), updated_at = ?
WHERE session_id = ? AND turn_id = ? AND claimed_by = ? AND state IN (?, ?)`,
		string(ParkedTurnStateSubmitted), now, now, sessionID, turnID, claimKey,
		string(ParkedTurnStateClaimed), string(ParkedTurnStateSubmitted))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: mark parked turn submitted: %w", err)
	}
	applied, affectedErr := parkedTurnStateAffected(result, "submitted")
	if affectedErr != nil || applied {
		return applied, affectedErr
	}
	// The turn may have settled or re-parked while the resume was in flight. A
	// deleted row or a cleared claim means there is nothing left to fence; only
	// a competing holder is a real fence loss.
	_, owner, found, probeErr := s.probeParkedTurnClaim(ctx, sessionID, turnID)
	if probeErr != nil {
		return false, probeErr
	}
	if !found || owner == "" || owner == claimKey {
		return true, nil
	}
	return false, nil
}

func (s *sqliteBatchStore) probeParkedTurnClaim(ctx context.Context, sessionID, turnID string) (ParkedTurnState, string, bool, error) {
	db, err := s.dbc(ctx)
	if err != nil {
		return "", "", false, err
	}
	var state, owner string
	err = db.QueryRowContext(ctx, `
SELECT state, claimed_by FROM parked_turn_states WHERE session_id = ? AND turn_id = ?`,
		sessionID, turnID).Scan(&state, &owner)
	if err == sql.ErrNoRows {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("subagentbatch: probe parked turn: %w", err)
	}
	return ParkedTurnState(state), owner, true, nil
}

// ReleaseParkedTurnClaim returns claimed -> wake_ready only for the holder.
func (s *sqliteBatchStore) ReleaseParkedTurnClaim(ctx context.Context, sessionID, turnID, claimKey string) (bool, error) {
	if s == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	claimKey = strings.TrimSpace(claimKey)
	if sessionID == "" || turnID == "" || claimKey == "" {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
UPDATE parked_turn_states
SET state = ?, claimed_by = '', claimed_at = NULL, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND state = ? AND claimed_by = ?`,
		string(ParkedTurnStateWakeReady), formatBatchTime(Now()), sessionID, turnID,
		string(ParkedTurnStateClaimed), claimKey)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: release parked turn claim: %w", err)
	}
	applied, affectedErr := parkedTurnStateAffected(result, "released")
	if affectedErr != nil || applied {
		return applied, affectedErr
	}
	// Nothing to release when the turn settled or re-parked under the in-flight
	// delivery; only a competing holder is a real fence loss.
	_, owner, found, probeErr := s.probeParkedTurnClaim(ctx, sessionID, turnID)
	if probeErr != nil {
		return false, probeErr
	}
	if !found || owner == "" || owner == claimKey {
		return true, nil
	}
	return false, nil
}

// GetParkedTurnClaim resolves the projection row currently holding one claim key.
func (s *sqliteBatchStore) GetParkedTurnClaim(ctx context.Context, claimKey string) (*ParkedTurnStateRecord, bool, error) {
	claimKey = strings.TrimSpace(claimKey)
	if s == nil || claimKey == "" {
		return nil, false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, false, err
	}
	row := db.QueryRowContext(ctx, `
SELECT session_id, turn_id, episode_id, root_scope_id, settlement_epoch,
	state, attempt, next_attempt_at, claimed_by, claimed_at, submitted_at,
	consumed_at, updated_at
FROM parked_turn_states
WHERE claimed_by = ?
LIMIT 1`, claimKey)
	record, err := scanParkedTurnState(row)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("subagentbatch: read parked turn claim: %w", err)
	}
	return record, true, nil
}

// ListStaleParkedTurnClaims returns claims whose lease expired.
func (s *sqliteBatchStore) ListStaleParkedTurnClaims(ctx context.Context, before time.Time, limit int) ([]ParkedTurnStateRecord, error) {
	if s == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 1000
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
SELECT session_id, turn_id, episode_id, root_scope_id, settlement_epoch,
	state, attempt, next_attempt_at, claimed_by, claimed_at, submitted_at,
	consumed_at, updated_at
FROM parked_turn_states
WHERE state = ? AND claimed_at IS NOT NULL AND claimed_at < ?
ORDER BY claimed_at ASC
LIMIT ?`, string(ParkedTurnStateClaimed), formatBatchTime(before), limit)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list stale parked claims: %w", err)
	}
	defer rows.Close()
	records := make([]ParkedTurnStateRecord, 0, 16)
	for rows.Next() {
		record, scanErr := scanParkedTurnState(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("subagentbatch: scan stale parked claim: %w", scanErr)
		}
		records = append(records, *record)
	}
	return records, rows.Err()
}

// MarkParkedTurnRecovered converges a stale claim: a resume that provably
// started becomes submitted; otherwise the turn returns to wake_ready.
func (s *sqliteBatchStore) MarkParkedTurnRecovered(ctx context.Context, sessionID, turnID string, submitted bool) (bool, error) {
	if s == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	now := formatBatchTime(Now())
	var result sql.Result
	if submitted {
		result, err = db.ExecContext(ctx, `
UPDATE parked_turn_states
SET state = ?, submitted_at = ?, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND state = ?`,
			string(ParkedTurnStateSubmitted), now, now, sessionID, turnID,
			string(ParkedTurnStateClaimed))
	} else {
		result, err = db.ExecContext(ctx, `
UPDATE parked_turn_states
SET state = ?, claimed_by = '', claimed_at = NULL, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND state = ?`,
			string(ParkedTurnStateWakeReady), now, sessionID, turnID,
			string(ParkedTurnStateClaimed))
	}
	if err != nil {
		return false, fmt.Errorf("subagentbatch: recover parked turn claim: %w", err)
	}
	return parkedTurnStateAffected(result, "recovered")
}

func parkedTurnStateAffected(result sql.Result, transition string) (bool, error) {
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("subagentbatch: inspect parked turn %s: %w", transition, err)
	}
	return affected == 1, nil
}

type parkedTurnStateScanner interface {
	Scan(dest ...interface{}) error
}

func scanParkedTurnState(row parkedTurnStateScanner) (*ParkedTurnStateRecord, error) {
	var (
		record                              ParkedTurnStateRecord
		state                               string
		nextAttempt, claimedAt, submittedAt sql.NullString
		consumedAt, updatedAt               sql.NullString
	)
	if err := row.Scan(
		&record.SessionID, &record.TurnID, &record.EpisodeID, &record.RootScopeID,
		&record.SettlementEpoch, &state, &record.Attempt, &nextAttempt,
		&record.ClaimedBy, &claimedAt, &submittedAt, &consumedAt, &updatedAt,
	); err != nil {
		return nil, err
	}
	record.State = ParkedTurnState(state)
	record.NextAttemptAt = timeFromPtr(parseNullableBatchTime(nextAttempt))
	record.ClaimedAt = timeFromPtr(parseNullableBatchTime(claimedAt))
	record.SubmittedAt = timeFromPtr(parseNullableBatchTime(submittedAt))
	record.ConsumedAt = timeFromPtr(parseNullableBatchTime(consumedAt))
	record.UpdatedAt = timeFromPtr(parseNullableBatchTime(updatedAt))
	return &record, nil
}
