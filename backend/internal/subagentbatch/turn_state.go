package subagentbatch

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// TurnStatus is the documented durable status of one suspended turn:
// parked -> delivering -> running -> done, with a failed delivery returning to
// parked. Status and lease columns live on turn_suspensions itself; the old
// parked_turn_states projection table was dropped in migration v10.
type TurnStatus string

const (
	TurnStatusParked     TurnStatus = "parked"
	TurnStatusDelivering TurnStatus = "delivering"
	TurnStatusRunning    TurnStatus = "running"
	TurnStatusDone       TurnStatus = "done"
)

// TurnStateView is the state-machine view of one turn_suspensions row. Zero
// times mean the transition has not happened for this park episode. Callers
// that need the full aggregate use GetTurnSuspension instead.
type TurnStateView struct {
	SessionID     string
	TurnID        string
	EpisodeID     string
	RootScopeID   string
	Epoch         int
	Status        TurnStatus
	Attempt       int
	NextAttemptAt time.Time
	LeaseOwner    string
	LeaseUntil    time.Time
	ResumedAt     time.Time
	CompletedAt   time.Time
	UpdatedAt     time.Time
}

// TurnStateStore is the parked-turn state-machine surface. Every method reads
// or writes the turn_suspensions row; the interface stays separate from
// BatchStore so hosts can wire the state surface explicitly.
type TurnStateStore interface {
	ListDueTurns(ctx context.Context, now time.Time, limit int) ([]TurnStateView, error)
	UpdateTurnState(ctx context.Context, sessionID, turnID string, status TurnStatus, nextAttemptAt time.Time) (bool, error)
	// MarkTurnWakeReady arms the turn only from "parked". A sweep that
	// re-observes an already running/done turn must not move it back to a
	// runnable state.
	MarkTurnWakeReady(ctx context.Context, sessionID, turnID string) (bool, error)
	// ListTurns returns every non-done projection row, oldest first.
	ListTurns(ctx context.Context, limit int) ([]TurnStateView, error)
	ClaimTurnResume(ctx context.Context, sessionID, turnID, claimKey string, claimedAt time.Time) (bool, error)
	RenewTurnClaim(ctx context.Context, sessionID, turnID, claimKey string, at time.Time) (bool, error)
	MarkTurnSubmitted(ctx context.Context, sessionID, turnID, claimKey string) (bool, error)
	ReleaseTurnClaim(ctx context.Context, sessionID, turnID, claimKey string) (bool, error)
	GetTurnClaim(ctx context.Context, claimKey string) (*TurnStateView, bool, error)
	ListStaleTurnClaims(ctx context.Context, before time.Time, limit int) ([]TurnStateView, error)
	MarkTurnRecovered(ctx context.Context, sessionID, turnID string, submitted bool) (bool, error)
	// MarkTurnDelivered closes a settlement wake that was delivered as a
	// notification (no resume claim), so the next drain does not repeat it.
	MarkTurnDelivered(ctx context.Context, sessionID, turnID string) (bool, error)
	// MarkTurnReportDelivered records one partial-completion report. It is a
	// single version-CAS write over the same aggregate row.
	MarkTurnReportDelivered(ctx context.Context, sessionID, turnID string, expectedVersion int64, deltaIDs []string, now time.Time) (bool, error)
}

func (s *sqliteBatchStore) upsertTurnState(ctx context.Context, record *TurnSuspension, status TurnStatus) error {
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
UPDATE turn_suspensions SET
	episode_id = ?, root_scope_id = ?, epoch = ?,
	status = ?, attempt = ?, next_attempt_at = NULL,
	lease_owner = '', lease_until = NULL, resumed_at = NULL, completed_at = NULL,
	updated_at = ?
WHERE session_id = ? AND turn_id = ?
`, record.EpisodeID, record.RootScopeID, record.Epoch,
		string(status), record.Attempt, formatBatchTime(Now()), sessionID, turnID)
	if err != nil {
		return fmt.Errorf("subagentbatch: project parked turn state: %w", err)
	}
	return nil
}

func (s *sqliteBatchStore) deleteTurnState(ctx context.Context, sessionID, turnID string) error {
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
		`DELETE FROM turn_suspensions WHERE session_id = ? AND turn_id = ?`,
		sessionID, turnID); err != nil {
		return fmt.Errorf("subagentbatch: delete parked turn state: %w", err)
	}
	return nil
}

// advanceParkedTurnSettlementState re-arms the projection after a bounded
// unconsumed-result retry spent one attempt.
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
UPDATE turn_suspensions
SET status = ?,
	next_attempt_at = NULL,
	lease_owner = '',
	lease_until = NULL,
	resumed_at = NULL,
	completed_at = NULL,
	updated_at = ?
WHERE session_id = ? AND turn_id = ?`,
		string(TurnStatusParked), formatBatchTime(Now()), sessionID, turnID); err != nil {
		return fmt.Errorf("subagentbatch: advance parked turn state: %w", err)
	}
	return nil
}

// ListDueTurns returns parked rows whose next attempt is due.
func (s *sqliteBatchStore) ListDueTurns(ctx context.Context, now time.Time, limit int) ([]TurnStateView, error) {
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
SELECT session_id, turn_id, episode_id, root_scope_id, epoch,
	status, attempt, next_attempt_at, lease_owner, lease_until, resumed_at,
	completed_at, updated_at
FROM turn_suspensions
WHERE status = ? AND results_consumed = 0 AND (next_attempt_at IS NULL OR next_attempt_at <= ?)
ORDER BY next_attempt_at ASC, updated_at ASC
LIMIT ?`, string(TurnStatusParked), formatBatchTime(now), limit)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list due parked turns: %w", err)
	}
	defer rows.Close()
	records := make([]TurnStateView, 0, limit)
	for rows.Next() {
		record, scanErr := scanTurnState(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("subagentbatch: scan due parked turn: %w", scanErr)
		}
		records = append(records, *record)
	}
	return records, rows.Err()
}

// ListTurns returns every non-done projection row, oldest first. It
// deliberately includes running/delivering rows so the sweep sees the same work
// set as the legacy store-wide scan; MarkTurnWakeReady is the CAS that prevents
// an already resumed turn from being re-armed. A non-positive limit means no
// limit.
func (s *sqliteBatchStore) ListTurns(ctx context.Context, limit int) ([]TurnStateView, error) {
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
SELECT session_id, turn_id, episode_id, root_scope_id, epoch,
	status, attempt, next_attempt_at, lease_owner, lease_until, resumed_at,
	completed_at, updated_at
FROM turn_suspensions
WHERE status <> ?
ORDER BY updated_at ASC
LIMIT ?`, string(TurnStatusDone), bound)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list parked turns: %w", err)
	}
	defer rows.Close()
	records := make([]TurnStateView, 0, 16)
	for rows.Next() {
		record, scanErr := scanTurnState(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("subagentbatch: scan parked turn: %w", scanErr)
		}
		records = append(records, *record)
	}
	return records, rows.Err()
}

// MarkTurnDelivered closes a notification-only settlement delivery: the turn
// becomes running, gets its resume timestamp, and drops any delivery lease.
func (s *sqliteBatchStore) MarkTurnDelivered(ctx context.Context, sessionID, turnID string) (bool, error) {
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
UPDATE turn_suspensions
SET status = ?, resumed_at = ?, lease_owner = '', lease_until = NULL, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND status IN (?, ?)`,
		string(TurnStatusRunning), now, now, sessionID, turnID,
		string(TurnStatusParked), string(TurnStatusDelivering))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: mark parked turn delivered: %w", err)
	}
	return turnStateAffected(result, "delivered")
}

// UpdateTurnState is the transition primitive used by the migration and
// its tests. A zero nextAttemptAt means "no scheduled attempt".
func (s *sqliteBatchStore) UpdateTurnState(
	ctx context.Context,
	sessionID, turnID string,
	status TurnStatus,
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
UPDATE turn_suspensions
SET status = ?, next_attempt_at = ?, updated_at = ?
WHERE session_id = ? AND turn_id = ?`,
		string(status), next, formatBatchTime(Now()), sessionID, turnID)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: update parked turn state: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("subagentbatch: inspect parked turn update: %w", err)
	}
	return affected == 1, nil
}

// MarkTurnWakeReady keeps the turn parked and clears any stale delivery lease.
// It is a compare-and-set on parked so an already resumed turn is not re-armed.
func (s *sqliteBatchStore) MarkTurnWakeReady(ctx context.Context, sessionID, turnID string) (bool, error) {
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
UPDATE turn_suspensions
SET status = ?, next_attempt_at = NULL, lease_owner = '', lease_until = NULL, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND status = ? AND results_consumed = 0`,
		string(TurnStatusParked), formatBatchTime(Now()), sessionID, turnID,
		string(TurnStatusParked))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: mark parked turn wake ready: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("subagentbatch: inspect parked turn wake-ready: %w", err)
	}
	return affected == 1, nil
}

// MarkTurnClaimed transitions parked -> delivering and starts the 30s lease.
func (s *sqliteBatchStore) MarkTurnClaimed(ctx context.Context, sessionID, turnID, claimedBy string) (bool, error) {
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
	now := Now()
	result, err := db.ExecContext(ctx, `
UPDATE turn_suspensions
SET status = ?, lease_owner = ?, lease_until = ?, attempt = attempt + 1,
	version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND status = ?`,
		string(TurnStatusDelivering), strings.TrimSpace(claimedBy),
		formatBatchTime(now.Add(TurnResumeLeaseWindow)), formatBatchTime(now),
		sessionID, turnID, string(TurnStatusParked))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: mark parked turn claimed: %w", err)
	}
	return turnStateAffected(result, "claimed")
}

// ClaimTurnResume is the exactly-once claim CAS. lease_owner is the fence
// token and attempt counts delivery attempts for this park episode.
func (s *sqliteBatchStore) ClaimTurnResume(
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
UPDATE turn_suspensions
SET status = ?, lease_owner = ?, lease_until = ?, attempt = attempt + 1,
	version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ?
  AND (status = ? OR (status = ? AND results_consumed = 1))`,
		string(TurnStatusDelivering), claimKey,
		formatBatchTime(claimedAt.Add(TurnResumeLeaseWindow)), at,
		sessionID, turnID, string(TurnStatusParked), string(TurnStatusRunning))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: claim parked turn resume: %w", err)
	}
	return turnStateAffected(result, "claimed")
}

// RenewTurnClaim extends the lease for the current claim holder.
func (s *sqliteBatchStore) RenewTurnClaim(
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
UPDATE turn_suspensions
SET lease_until = ?, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND status = ? AND lease_owner = ?`,
		formatBatchTime(at.Add(TurnResumeLeaseWindow)), renewedAt, sessionID, turnID,
		string(TurnStatusDelivering), claimKey)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: renew parked turn claim: %w", err)
	}
	return turnStateAffected(result, "renewed")
}

// MarkTurnSubmitted transitions delivering -> running only for the holder.
func (s *sqliteBatchStore) MarkTurnSubmitted(ctx context.Context, sessionID, turnID, claimKey string) (bool, error) {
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
UPDATE turn_suspensions
SET status = ?, resumed_at = COALESCE(resumed_at, ?),
	lease_owner = '', lease_until = NULL, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND lease_owner = ? AND status IN (?, ?)`,
		string(TurnStatusRunning), now, now, sessionID, turnID, claimKey,
		string(TurnStatusDelivering), string(TurnStatusRunning))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: mark parked turn submitted: %w", err)
	}
	applied, affectedErr := turnStateAffected(result, "submitted")
	if affectedErr != nil || applied {
		return applied, affectedErr
	}
	// The turn may have been completed or re-parked while the resume was in
	// flight. A deleted row or a cleared lease means there is nothing left to
	// fence; only a competing holder is a real fence loss.
	_, owner, found, probeErr := s.probeParkedTurnClaim(ctx, sessionID, turnID)
	if probeErr != nil {
		return false, probeErr
	}
	if !found || owner == "" || owner == claimKey {
		return true, nil
	}
	return false, nil
}

func (s *sqliteBatchStore) probeParkedTurnClaim(ctx context.Context, sessionID, turnID string) (TurnStatus, string, bool, error) {
	db, err := s.dbc(ctx)
	if err != nil {
		return "", "", false, err
	}
	var status, owner string
	err = db.QueryRowContext(ctx, `
SELECT status, lease_owner FROM turn_suspensions WHERE session_id = ? AND turn_id = ?`,
		sessionID, turnID).Scan(&status, &owner)
	if err == sql.ErrNoRows {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("subagentbatch: probe parked turn: %w", err)
	}
	return TurnStatus(status), owner, true, nil
}

// ReleaseTurnClaim returns delivering -> parked only for the holder.
func (s *sqliteBatchStore) ReleaseTurnClaim(ctx context.Context, sessionID, turnID, claimKey string) (bool, error) {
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
UPDATE turn_suspensions
SET status = ?, lease_owner = '', lease_until = NULL, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND status = ? AND lease_owner = ?`,
		string(TurnStatusParked), formatBatchTime(Now()), sessionID, turnID,
		string(TurnStatusDelivering), claimKey)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: release parked turn claim: %w", err)
	}
	applied, affectedErr := turnStateAffected(result, "released")
	if affectedErr != nil || applied {
		return applied, affectedErr
	}
	// Nothing to release when the turn completed or re-parked under the
	// in-flight delivery; only a competing holder is a real fence loss.
	_, owner, found, probeErr := s.probeParkedTurnClaim(ctx, sessionID, turnID)
	if probeErr != nil {
		return false, probeErr
	}
	if !found || owner == "" || owner == claimKey {
		return true, nil
	}
	return false, nil
}

// GetTurnClaim resolves the projection row currently holding one lease.
func (s *sqliteBatchStore) GetTurnClaim(ctx context.Context, claimKey string) (*TurnStateView, bool, error) {
	claimKey = strings.TrimSpace(claimKey)
	if s == nil || claimKey == "" {
		return nil, false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, false, err
	}
	row := db.QueryRowContext(ctx, `
SELECT session_id, turn_id, episode_id, root_scope_id, epoch,
	status, attempt, next_attempt_at, lease_owner, lease_until, resumed_at,
	completed_at, updated_at
FROM turn_suspensions
WHERE lease_owner = ?
LIMIT 1`, claimKey)
	record, err := scanTurnState(row)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("subagentbatch: read parked turn claim: %w", err)
	}
	return record, true, nil
}

// ListStaleTurnClaims returns delivering rows whose lease expired.
func (s *sqliteBatchStore) ListStaleTurnClaims(ctx context.Context, before time.Time, limit int) ([]TurnStateView, error) {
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
SELECT session_id, turn_id, episode_id, root_scope_id, epoch,
	status, attempt, next_attempt_at, lease_owner, lease_until, resumed_at,
	completed_at, updated_at
FROM turn_suspensions
WHERE status = ? AND lease_until IS NOT NULL AND lease_until < ?
ORDER BY lease_until ASC
LIMIT ?`, string(TurnStatusDelivering), formatBatchTime(before), limit)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list stale parked claims: %w", err)
	}
	defer rows.Close()
	records := make([]TurnStateView, 0, 16)
	for rows.Next() {
		record, scanErr := scanTurnState(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("subagentbatch: scan stale parked claim: %w", scanErr)
		}
		records = append(records, *record)
	}
	return records, rows.Err()
}

// MarkTurnRecovered converges a stale delivery: a resume that provably started
// becomes running; otherwise the turn returns to parked.
func (s *sqliteBatchStore) MarkTurnRecovered(ctx context.Context, sessionID, turnID string, submitted bool) (bool, error) {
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
UPDATE turn_suspensions
SET status = ?, resumed_at = COALESCE(resumed_at, ?), lease_owner = '',
	lease_until = NULL, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND status = ?`,
			string(TurnStatusRunning), now, now, sessionID, turnID,
			string(TurnStatusDelivering))
	} else {
		result, err = db.ExecContext(ctx, `
UPDATE turn_suspensions
SET status = ?, lease_owner = '', lease_until = NULL, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND status = ?`,
			string(TurnStatusParked), now, sessionID, turnID,
			string(TurnStatusDelivering))
	}
	if err != nil {
		return false, fmt.Errorf("subagentbatch: recover parked turn claim: %w", err)
	}
	return turnStateAffected(result, "recovered")
}

func turnStateAffected(result sql.Result, transition string) (bool, error) {
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("subagentbatch: inspect parked turn %s: %w", transition, err)
	}
	return affected == 1, nil
}

type turnStateScanner interface {
	Scan(dest ...interface{}) error
}

func scanTurnState(row turnStateScanner) (*TurnStateView, error) {
	var (
		record                            TurnStateView
		status                            string
		nextAttempt, leaseUntil           sql.NullString
		resumedAt, completedAt, updatedAt sql.NullString
	)
	if err := row.Scan(
		&record.SessionID, &record.TurnID, &record.EpisodeID, &record.RootScopeID,
		&record.Epoch, &status, &record.Attempt, &nextAttempt,
		&record.LeaseOwner, &leaseUntil, &resumedAt, &completedAt, &updatedAt,
	); err != nil {
		return nil, err
	}
	record.Status = TurnStatus(status)
	record.NextAttemptAt = timeFromPtr(parseNullableBatchTime(nextAttempt))
	record.LeaseUntil = timeFromPtr(parseNullableBatchTime(leaseUntil))
	record.ResumedAt = timeFromPtr(parseNullableBatchTime(resumedAt))
	record.CompletedAt = timeFromPtr(parseNullableBatchTime(completedAt))
	record.UpdatedAt = timeFromPtr(parseNullableBatchTime(updatedAt))
	return &record, nil
}
