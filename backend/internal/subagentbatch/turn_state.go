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
	GetTurn(ctx context.Context, sessionID, turnID string) (*TurnSuspension, bool, error)
	ListParkedTurns(ctx context.Context, limit int) ([]*TurnSuspension, error)
	ListExpiredLeases(ctx context.Context, now time.Time, limit int) ([]*TurnSuspension, error)
	// TryLeaseTurn is one CAS: parked -> delivering.
	TryLeaseTurn(ctx context.Context, sessionID, turnID, owner string, expectedVersion int64, now, until time.Time) (*TurnSuspension, bool, error)
	// MarkTurnRunning is delivering -> running for the lease owner.
	MarkTurnRunning(ctx context.Context, sessionID, turnID, owner string, now time.Time) (bool, error)
	// ReleaseTurnLease is delivering -> parked for the lease owner.
	ReleaseTurnLease(ctx context.Context, sessionID, turnID, owner string, now time.Time) (bool, error)
	// CompleteTurn is the single done / parked+epoch+1 write (explicit done bit).
	CompleteTurn(ctx context.Context, sessionID, turnID string, expectedEpoch int64, done bool, now time.Time) (TurnCompletion, error)
	AppendObligation(ctx context.Context, sessionID, turnID, obligationID string, policy FinalizationPolicy, expectedVersion int64) (bool, error)
	MarkResultsConsumed(ctx context.Context, sessionID, turnID string, expectedEpoch int64, now time.Time) (bool, error)
	MarkPartialReportDelivered(ctx context.Context, sessionID, turnID string, expectedVersion int64, deltaIDs []string, now time.Time) (bool, error)

	// Read extensions used by the legacy admission/reconcile adapters.
	ListTurns(ctx context.Context, limit int) ([]TurnStateView, error)
	GetTurnClaim(ctx context.Context, claimKey string) (*TurnStateView, bool, error)
	RenewTurnLease(ctx context.Context, sessionID, turnID, owner string, until time.Time) (bool, error)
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

// ListTurns returns every non-done projection row, oldest first. It
// deliberately includes running/delivering rows so the sweep sees the same work
// set as the legacy store-wide scan; TryLeaseTurn is the CAS that prevents
// an already resumed turn from being re-leased. A non-positive limit means no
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

func turnStateAffected(result sql.Result, transition string) (bool, error) {
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("subagentbatch: inspect parked turn %s: %w", transition, err)
	}
	return affected == 1, nil
}

// TurnCompletion is the outcome of one CompleteTurn transition.
// TurnCompletion reports the durable result of one Complete decision.
// RetryBumped is true only when this call spent one bounded unconsumed-result
// retry; the loop uses it to project the retry (and the one exhaustion edge).
type TurnCompletion struct {
	Status          TurnStatus
	ResultsConsumed bool
	CompletedAt     time.Time
	Epoch           int
	Attempt         int
	RetryBumped     bool
	// RetryExhausted reports that the automatic-resume budget is spent and the
	// turn stays parked until an explicit repair. It is the only signal that
	// survives delivery-time attempt accounting, where RetryBumped is false for
	// every run end.
	RetryExhausted bool
}

// GetTurn loads the aggregate row by identity.
func (s *sqliteBatchStore) GetTurn(ctx context.Context, sessionID, turnID string) (*TurnSuspension, bool, error) {
	// History/audit read: done rows are part of the answer here, which is why
	// this path bypasses the "still parked" filter of GetTurnSuspension.
	return s.getTurnRow(ctx, sessionID, turnID)
}

// ListParkedTurns returns up to limit rows whose status is parked.
func (s *sqliteBatchStore) ListParkedTurns(ctx context.Context, limit int) ([]*TurnSuspension, error) {
	return s.listTurnsByStatus(ctx, TurnStatusParked, limit)
}

// ListExpiredLeases returns delivering rows whose lease deadline is before now.
func (s *sqliteBatchStore) ListExpiredLeases(ctx context.Context, now time.Time, limit int) ([]*TurnSuspension, error) {
	if s == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
SELECT session_id, turn_id FROM turn_suspensions
WHERE status = ? AND lease_until IS NOT NULL AND julianday(lease_until) < julianday(?)
ORDER BY lease_until ASC
LIMIT ?`, string(TurnStatusDelivering), formatBatchTime(now), limit)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list expired leases: %w", err)
	}
	defer rows.Close()
	type turnKey struct{ sessionID, turnID string }
	keys := make([]turnKey, 0, limit)
	for rows.Next() {
		var key turnKey
		if err := rows.Scan(&key.sessionID, &key.turnID); err != nil {
			return nil, fmt.Errorf("subagentbatch: scan expired lease: %w", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	out := make([]*TurnSuspension, 0, len(keys))
	for _, key := range keys {
		record, found, getErr := s.GetTurnSuspension(ctx, key.sessionID, key.turnID)
		if getErr != nil {
			return nil, getErr
		}
		if found && record != nil {
			out = append(out, record)
		}
	}
	return out, nil
}

// TryLeaseTurn is the one-CAS parked -> delivering transition.
//
// It deliberately does not spend the automatic-resume budget: a lease proves
// only that one delivery attempt started, and an injection that fails or whose
// process dies is not a resume the parent ever saw. RecordTurnResumeDelivery is
// the single accounting point, charged once the parent actor accepted it.
func (s *sqliteBatchStore) TryLeaseTurn(
	ctx context.Context,
	sessionID, turnID, owner string,
	expectedVersion int64,
	now, until time.Time,
) (*TurnSuspension, bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	owner = strings.TrimSpace(owner)
	if s == nil || sessionID == "" || turnID == "" || owner == "" {
		return nil, false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, false, err
	}
	result, err := db.ExecContext(ctx, `
UPDATE turn_suspensions
SET status = ?, lease_owner = ?, lease_until = ?,
	version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND version = ? AND status = ?
  AND (lease_until IS NULL OR julianday(lease_until) < julianday(?))`,
		string(TurnStatusDelivering), owner, formatBatchTime(until), formatBatchTime(now),
		sessionID, turnID, expectedVersion, string(TurnStatusParked), formatBatchTime(now))
	if err != nil {
		return nil, false, fmt.Errorf("subagentbatch: try lease turn: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, false, fmt.Errorf("subagentbatch: inspect turn lease: %w", err)
	}
	if affected != 1 {
		return nil, false, nil
	}
	record, found, err := s.GetTurnSuspension(ctx, sessionID, turnID)
	if err != nil || !found {
		return nil, false, err
	}
	return record, true, nil
}

// MarkTurnRunning is the delivering -> running transition for the lease owner.
func (s *sqliteBatchStore) MarkTurnRunning(ctx context.Context, sessionID, turnID, owner string, now time.Time) (bool, error) {
	if s == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	owner = strings.TrimSpace(owner)
	if sessionID == "" || turnID == "" || owner == "" {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
UPDATE turn_suspensions
SET status = ?, resumed_at = ?, lease_owner = '', lease_until = NULL,
	version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND status = ? AND lease_owner = ?`,
		string(TurnStatusRunning), formatBatchTime(now), formatBatchTime(now),
		sessionID, turnID, string(TurnStatusDelivering), owner)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: mark turn running: %w", err)
	}
	return turnStateAffected(result, "running")
}

// ReleaseTurnLease is the delivering -> parked transition for failure/expiry.
func (s *sqliteBatchStore) ReleaseTurnLease(ctx context.Context, sessionID, turnID, owner string, now time.Time) (bool, error) {
	if s == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	owner = strings.TrimSpace(owner)
	if sessionID == "" || turnID == "" || owner == "" {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
UPDATE turn_suspensions
SET status = ?, lease_owner = '', lease_until = NULL,
	version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND status = ? AND lease_owner = ?`,
		string(TurnStatusParked), formatBatchTime(now),
		sessionID, turnID, string(TurnStatusDelivering), owner)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: release turn lease: %w", err)
	}
	return turnStateAffected(result, "released")
}

// CompleteTurn performs the single running/delivering/parked -> done or
// -> parked+epoch+1 write. The caller decides done from the strict join and
// the consumed gate; this method re-checks only the expected epoch and never
// infers completion from results_consumed.
func (s *sqliteBatchStore) CompleteTurn(
	ctx context.Context,
	sessionID, turnID string,
	expectedEpoch int64,
	done bool,
	now time.Time,
) (TurnCompletion, error) {
	var completion TurnCompletion
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if s == nil || sessionID == "" || turnID == "" {
		return completion, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return completion, err
	}
	status := string(TurnStatusParked)
	completedAt := any(nil)
	epochExpr := "epoch + 1"
	if done {
		status = string(TurnStatusDone)
		completedAt = formatBatchTime(now)
		epochExpr = "epoch"
	}
	result, err := db.ExecContext(ctx, fmt.Sprintf(`
UPDATE turn_suspensions
SET status = ?,
	results_consumed = CASE WHEN ? THEN 1 ELSE results_consumed END,
	completed_at = ?,
	epoch = %s,
	lease_owner = '', lease_until = NULL,
	version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND epoch = ? AND status IN (?, ?, ?)`, epochExpr),
		status, done, completedAt, formatBatchTime(now),
		sessionID, turnID, expectedEpoch,
		string(TurnStatusRunning), string(TurnStatusDelivering), string(TurnStatusParked))
	if err != nil {
		return completion, fmt.Errorf("subagentbatch: complete turn: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return completion, fmt.Errorf("subagentbatch: inspect turn completion: %w", err)
	}
	if affected != 1 {
		return completion, nil
	}
	// Re-read through the unfiltered accessor: a done row is exactly the
	// outcome this transition just wrote, so the "still parked" filter would
	// erase it from the returned completion.
	record, found, err := s.getTurnRow(ctx, sessionID, turnID)
	if err != nil {
		return completion, err
	}
	if !found || record == nil {
		return completion, nil
	}
	completion.Status = record.Status
	completion.ResultsConsumed = record.ResultsConsumed
	completion.CompletedAt = record.CompletedAt
	completion.Epoch = record.Epoch
	completion.Attempt = record.Attempt
	return completion, nil
}

// AppendObligation adds one obligation (and optional policy) with a version CAS.
func (s *sqliteBatchStore) AppendObligation(
	ctx context.Context,
	sessionID, turnID, obligationID string,
	policy FinalizationPolicy,
	expectedVersion int64,
) (bool, error) {
	record, found, err := s.GetTurnSuspension(ctx, sessionID, turnID)
	if err != nil || !found || record == nil {
		return false, err
	}
	if expectedVersion <= 0 || record.Version != expectedVersion {
		return false, nil
	}
	changed := record.AppendObligation(obligationID)
	if policy != "" && policy != FinalizationPolicyRequired {
		if record.ObligationPolicies == nil {
			record.ObligationPolicies = map[string]FinalizationPolicy{}
		}
		record.ObligationPolicies[strings.TrimSpace(obligationID)] = NormalizeFinalizationPolicy(policy)
		changed = true
	}
	if !changed {
		return true, nil
	}
	return s.ParkTurnSuspensionIfMatch(ctx, record)
}

// MarkResultsConsumed sets the durable receipt for one epoch without changing status.
func (s *sqliteBatchStore) MarkResultsConsumed(ctx context.Context, sessionID, turnID string, expectedEpoch int64, now time.Time) (bool, error) {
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
SET results_consumed = 1, version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND epoch = ? AND results_consumed = 0`,
		formatBatchTime(now), sessionID, turnID, expectedEpoch)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: mark results consumed: %w", err)
	}
	return turnStateAffected(result, "results-consumed")
}

// RenewTurnLease extends the delivering lease for the current owner.
func (s *sqliteBatchStore) RenewTurnLease(ctx context.Context, sessionID, turnID, owner string, until time.Time) (bool, error) {
	if s == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	owner = strings.TrimSpace(owner)
	if sessionID == "" || turnID == "" || owner == "" {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
UPDATE turn_suspensions
SET lease_until = ?, version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND status = ? AND lease_owner = ?`,
		formatBatchTime(until), formatBatchTime(Now()), sessionID, turnID,
		string(TurnStatusDelivering), owner)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: renew turn lease: %w", err)
	}
	return turnStateAffected(result, "renewed")
}

// listTurnsByStatus is the shared read for parked-turn work sets.
func (s *sqliteBatchStore) listTurnsByStatus(ctx context.Context, status TurnStatus, limit int) ([]*TurnSuspension, error) {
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
SELECT session_id, turn_id FROM turn_suspensions
WHERE status = ?
ORDER BY updated_at ASC
LIMIT ?`, string(status), bound)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list turns by status: %w", err)
	}
	defer rows.Close()
	type turnKey struct{ sessionID, turnID string }
	keys := make([]turnKey, 0, 16)
	for rows.Next() {
		var key turnKey
		if err := rows.Scan(&key.sessionID, &key.turnID); err != nil {
			return nil, fmt.Errorf("subagentbatch: scan turn status row: %w", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	out := make([]*TurnSuspension, 0, len(keys))
	for _, key := range keys {
		record, found, getErr := s.GetTurnSuspension(ctx, key.sessionID, key.turnID)
		if getErr != nil {
			return nil, getErr
		}
		if found && record != nil {
			out = append(out, record)
		}
	}
	return out, nil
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
