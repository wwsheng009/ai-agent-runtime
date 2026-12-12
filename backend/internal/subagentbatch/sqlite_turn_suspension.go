package subagentbatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// IsDurable reports whether the store is backed by an on-disk database and
// therefore survives a process restart. The I9 gate (design §6.13) probes this
// before granting supervised suspension; in-memory stores answer false so the
// dispatch path degrades to the legacy synchronous semantics instead of
// promising a handle whose state dies with the process.
func (s *sqliteBatchStore) IsDurable() bool {
	if s == nil {
		return false
	}
	if batchDSNIsInMemory(s.dsn) {
		return false
	}
	// A file-backed store is reached either through Path (the documented durable
	// form) or through an explicit file: DSN. Anything else is process-local.
	if strings.TrimSpace(s.path) != "" {
		return true
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(s.dsn)), "file:")
}

// batchDSNIsInMemory recognises every DSN form the store treats as
// process-local: the empty DSN, `mode=memory`, and `:memory:` spellings.
func batchDSNIsInMemory(dsn string) bool {
	lower := strings.ToLower(strings.TrimSpace(dsn))
	if lower == "" {
		return true
	}
	if batchMemoryDSN(lower) {
		return true
	}
	return strings.Contains(lower, ":memory:")
}

// ParkTurnSuspension upserts the §6.12 parked-turn record. It is idempotent per
// (session_id, turn_id): re-parking the same turn overwrites the row instead of
// accumulating duplicates, which is what a retried dispatch after a crash needs.
func (s *sqliteBatchStore) ParkTurnSuspension(ctx context.Context, record *TurnSuspension) error {
	if record == nil {
		return fmt.Errorf("subagentbatch: turn suspension record is required")
	}
	record.normalize()
	if record.SessionID == "" || record.TurnID == "" {
		return fmt.Errorf("subagentbatch: turn suspension requires session_id and turn_id")
	}
	obligations, err := json.Marshal(jsonIDList(record.ObligationIDs))
	if err != nil {
		return fmt.Errorf("subagentbatch: encode obligation ids: %w", err)
	}
	policies, err := json.Marshal(jsonPolicyMap(record.ObligationPolicies))
	if err != nil {
		return fmt.Errorf("subagentbatch: encode obligation policies: %w", err)
	}
	resultsConsumed := 0
	if record.ResultsConsumed {
		resultsConsumed = 1
	}
	parkedAt := record.ParkedAt
	if parkedAt.IsZero() {
		parkedAt = Now()
	}
	var decisionWindow interface{}
	if !record.DecisionWindowUntil.IsZero() {
		decisionWindow = record.DecisionWindowUntil.UTC().Format(time.RFC3339Nano)
	}

	db, err := s.dbc(ctx)
	if err != nil {
		return err
	}
	// Parking is additive: a turn may acquire obligations over its lifetime
	// (a batch first, then a lightweight child), and re-parking must never
	// drop what the parent still owes. Only ClearTurnSuspension removes a
	// parked turn. A partial re-park previously erased every obligation id,
	// which silently un-parked work the parent was still waiting on.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var existingObligations, existingPolicies string
	mergeObligations := []string(nil)
	mergePolicies := map[string]FinalizationPolicy(nil)
	if err := tx.QueryRowContext(ctx, `
SELECT obligation_ids_json, obligation_policies_json
FROM turn_suspensions WHERE session_id = ? AND turn_id = ?`,
		record.SessionID, record.TurnID).Scan(&existingObligations, &existingPolicies); err == nil {
		mergeObligations = decodeJSONIDList(existingObligations)
		mergePolicies = decodeJSONPolicyMap(existingPolicies)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	record.ObligationIDs = mergeObligationIDs(mergeObligations, record.ObligationIDs)
	record.ObligationPolicies = mergeObligationPolicies(mergePolicies, record.ObligationPolicies)
	if obligations, err = json.Marshal(jsonIDList(record.ObligationIDs)); err != nil {
		return fmt.Errorf("subagentbatch: encode obligation ids: %w", err)
	}
	if policies, err = json.Marshal(jsonPolicyMap(record.ObligationPolicies)); err != nil {
		return fmt.Errorf("subagentbatch: encode obligation policies: %w", err)
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO turn_suspensions (
	session_id, turn_id, root_scope_id, obligation_ids_json, parked_at,
	decision_window_until, epoch, episode_id,
	obligation_policies_json, results_consumed, attempt, attention_generation, version, updated_at
 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?)
ON CONFLICT(session_id, turn_id) DO UPDATE SET
	root_scope_id = excluded.root_scope_id,
	obligation_ids_json = excluded.obligation_ids_json,
	parked_at = excluded.parked_at,
	decision_window_until = excluded.decision_window_until,
	epoch = excluded.epoch,
	episode_id = excluded.episode_id,
	obligation_policies_json = excluded.obligation_policies_json,
	results_consumed = excluded.results_consumed,
	attempt = excluded.attempt,
	status = 'parked', next_attempt_at = NULL,
	lease_owner = '', lease_until = NULL, resumed_at = NULL, completed_at = NULL,
	attention_generation = MAX(turn_suspensions.attention_generation, excluded.attention_generation),
	version = turn_suspensions.version + 1,
	updated_at = excluded.updated_at
`, record.SessionID, record.TurnID, record.RootScopeID, string(obligations),
		parkedAt.UTC().Format(time.RFC3339Nano), decisionWindow, record.Epoch,
		record.EpisodeID, string(policies), resultsConsumed, record.Attempt, record.AttentionGeneration,
		Now().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("subagentbatch: park turn suspension: %w", err)
	}
	// Payload and runnable state are one atomic write. A follow-up projection
	// could erase a resume lease or a newer cohort claimed after this commit.
	return tx.Commit()
}

// mergeObligationPolicies keeps a stored policy unless the caller supplies one.
func mergeObligationPolicies(existing, incoming map[string]FinalizationPolicy) map[string]FinalizationPolicy {
	if len(existing) == 0 && len(incoming) == 0 {
		return nil
	}
	merged := make(map[string]FinalizationPolicy, len(existing)+len(incoming))
	for id, policy := range existing {
		merged[id] = policy
	}
	for id, policy := range incoming {
		merged[id] = policy
	}
	return merged
}

// ParkTurnSuspensionIfMatch applies the parked-turn write only when the durable
// row still carries record.Version. A zero version means "insert a new row".
// The bool is false for a benign optimistic-concurrency conflict; callers must
// not treat the candidate as persisted in that case.
func (s *sqliteBatchStore) ParkTurnSuspensionIfMatch(ctx context.Context, record *TurnSuspension) (bool, error) {
	if record == nil {
		return false, fmt.Errorf("subagentbatch: turn suspension record is required")
	}
	record.normalize()
	if record.SessionID == "" || record.TurnID == "" {
		return false, fmt.Errorf("subagentbatch: turn suspension requires session_id and turn_id")
	}
	obligations, err := json.Marshal(jsonIDList(record.ObligationIDs))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: encode obligation ids: %w", err)
	}
	policies, err := json.Marshal(jsonPolicyMap(record.ObligationPolicies))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: encode obligation policies: %w", err)
	}
	resultsConsumed := 0
	if record.ResultsConsumed {
		resultsConsumed = 1
	}
	parkedAt := record.ParkedAt
	if parkedAt.IsZero() {
		parkedAt = Now()
	}
	var decisionWindow interface{}
	if !record.DecisionWindowUntil.IsZero() {
		decisionWindow = record.DecisionWindowUntil.UTC().Format(time.RFC3339Nano)
	}
	updatedAt := Now().Format(time.RFC3339Nano)

	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	expectedVersion := record.Version
	if expectedVersion <= 0 {
		result, err := db.ExecContext(ctx, `
INSERT INTO turn_suspensions (
	session_id, turn_id, root_scope_id, obligation_ids_json, parked_at,
	decision_window_until, epoch, episode_id,
	obligation_policies_json, results_consumed, attempt, attention_generation, version, updated_at
 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?)
ON CONFLICT(session_id, turn_id) DO NOTHING
`, record.SessionID, record.TurnID, record.RootScopeID, string(obligations),
			parkedAt.UTC().Format(time.RFC3339Nano), decisionWindow, record.Epoch,
			record.EpisodeID, string(policies), resultsConsumed, record.Attempt, record.AttentionGeneration, updatedAt)
		if err != nil {
			return false, fmt.Errorf("subagentbatch: insert turn suspension CAS: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return false, fmt.Errorf("subagentbatch: inspect turn suspension insert: %w", err)
		}
		if affected != 1 {
			return false, nil
		}
		record.Version = 1
		return true, nil
	}

	result, err := db.ExecContext(ctx, `
UPDATE turn_suspensions SET
	root_scope_id = ?, obligation_ids_json = ?, parked_at = ?,
	decision_window_until = ?, epoch = ?, episode_id = ?,
	obligation_policies_json = ?, results_consumed = ?, attempt = ?, attention_generation = ?,
	status = 'parked', next_attempt_at = NULL,
	lease_owner = '', lease_until = NULL, resumed_at = NULL, completed_at = NULL,
	version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND version = ?
`, record.RootScopeID, string(obligations), parkedAt.UTC().Format(time.RFC3339Nano),
		decisionWindow, record.Epoch, record.EpisodeID, string(policies),
		resultsConsumed, record.Attempt, record.AttentionGeneration, updatedAt,
		record.SessionID, record.TurnID, expectedVersion)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: update turn suspension CAS: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("subagentbatch: inspect turn suspension update: %w", err)
	}
	if affected != 1 {
		return false, nil
	}
	record.Version = expectedVersion + 1
	return true, nil
}

// GetTurnSuspension returns one live parked-turn record. ok=false means the
// turn is not parked (never parked, already completed, or the record was
// cleared).
//
// Done rows stay in the table for audit and are readable through
// TurnStateStore.GetTurn. Every decision that asks "is this turn still waiting"
// must see ok=false for them: returning a completed row let the finalization
// gate treat a finished turn as parked and re-park it forever.
func (s *sqliteBatchStore) GetTurnSuspension(ctx context.Context, sessionID, turnID string) (*TurnSuspension, bool, error) {
	record, found, err := s.getTurnRow(ctx, sessionID, turnID)
	if err != nil || !found || record == nil {
		return record, found, err
	}
	if record.Status == TurnStatusDone {
		return nil, false, nil
	}
	return record, true, nil
}

// getTurnRow is the unfiltered read: it returns the row whatever its status, so
// audit/diagnostic callers (TurnStateStore.GetTurn) still see completed turns.
func (s *sqliteBatchStore) getTurnRow(ctx context.Context, sessionID, turnID string) (*TurnSuspension, bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return nil, false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, false, err
	}
	var (
		record          TurnSuspension
		obligations     string
		policies        string
		parkedAt        sql.NullString
		decisionUntil   sql.NullString
		resultsConsumed int
		version         int64
		status          string
		leaseOwner      string
		nextAttempt     sql.NullString
		leaseUntil      sql.NullString
		resumedAt       sql.NullString
		completedAt     sql.NullString
		reportSeq       int
		lastReport      sql.NullString
		reportedRaw     string
	)
	err = db.QueryRowContext(ctx, `
SELECT session_id, turn_id, root_scope_id, obligation_ids_json, parked_at,
	decision_window_until, epoch, episode_id, obligation_policies_json,
	results_consumed, attempt, version,
	status, lease_owner, lease_until, resumed_at, completed_at, next_attempt_at,
	report_seq, last_report_at, reported_obligation_ids_json, attention_generation
FROM turn_suspensions WHERE session_id = ? AND turn_id = ?`, sessionID, turnID).
		Scan(&record.SessionID, &record.TurnID, &record.RootScopeID, &obligations,
			&parkedAt, &decisionUntil, &record.Epoch, &record.EpisodeID, &policies, &resultsConsumed,
			&record.Attempt, &version,
			&status, &leaseOwner, &leaseUntil, &resumedAt, &completedAt, &nextAttempt,
			&reportSeq, &lastReport, &reportedRaw, &record.AttentionGeneration)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("subagentbatch: read turn suspension: %w", err)
	}
	record.ObligationIDs = decodeJSONIDList(obligations)
	record.ObligationPolicies = decodeJSONPolicyMap(policies)
	record.ResultsConsumed = resultsConsumed != 0
	record.Version = version
	record.Status = TurnStatus(strings.TrimSpace(status))
	if record.Status == "" {
		record.Status = TurnStatusParked
	}
	record.LeaseOwner = leaseOwner
	record.NextAttemptAt = timeFromPtr(parseNullableBatchTime(nextAttempt))
	record.LeaseUntil = timeFromPtr(parseNullableBatchTime(leaseUntil))
	record.ResumedAt = timeFromPtr(parseNullableBatchTime(resumedAt))
	record.CompletedAt = timeFromPtr(parseNullableBatchTime(completedAt))
	record.ReportSeq = reportSeq
	record.LastReportAt = timeFromPtr(parseNullableBatchTime(lastReport))
	record.ReportedObligationIDs = decodeJSONIDList(reportedRaw)
	record.ParkedAt = parseBatchTime(parkedAt.String)
	if until := parseNullableBatchTime(decisionUntil); until != nil {
		record.DecisionWindowUntil = *until
	}
	return &record, true, nil
}

// ListTurnSuspensions returns every parked-turn record of one session, newest
// parked first. Read-only: the settlement wake path needs to find a parked turn
// after its run ended (when the derived runtime-state cache may be gone), and
// diagnostics report the durable waiting state from the same rows.
func (s *sqliteBatchStore) ListTurnSuspensions(ctx context.Context, sessionID string) ([]*TurnSuspension, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
SELECT session_id, turn_id, root_scope_id, obligation_ids_json, parked_at,
	decision_window_until, epoch, episode_id, obligation_policies_json,
	results_consumed, attempt, version,
	status, lease_owner, lease_until, resumed_at, completed_at, next_attempt_at,
	report_seq, last_report_at, reported_obligation_ids_json, attention_generation
FROM turn_suspensions WHERE session_id = ? AND status <> ?
ORDER BY parked_at DESC, turn_id ASC`, sessionID, string(TurnStatusDone))
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list turn suspensions: %w", err)
	}
	defer rows.Close()
	var out []*TurnSuspension
	for rows.Next() {
		var (
			record          TurnSuspension
			obligations     string
			policies        string
			parkedAt        sql.NullString
			decisionUntil   sql.NullString
			resultsConsumed int
			version         int64
			status          string
			leaseOwner      string
			nextAttempt     sql.NullString
			leaseUntil      sql.NullString
			resumedAt       sql.NullString
			completedAt     sql.NullString
			reportSeq       int
			lastReport      sql.NullString
			reportedRaw     string
		)
		if err := rows.Scan(&record.SessionID, &record.TurnID, &record.RootScopeID, &obligations,
			&parkedAt, &decisionUntil, &record.Epoch, &record.EpisodeID, &policies, &resultsConsumed,
			&record.Attempt, &version,
			&status, &leaseOwner, &leaseUntil, &resumedAt, &completedAt, &nextAttempt,
			&reportSeq, &lastReport, &reportedRaw, &record.AttentionGeneration); err != nil {
			return nil, fmt.Errorf("subagentbatch: read turn suspension row: %w", err)
		}
		record.ObligationIDs = decodeJSONIDList(obligations)
		record.ObligationPolicies = decodeJSONPolicyMap(policies)
		record.ResultsConsumed = resultsConsumed != 0
		record.Version = version
		record.Status = TurnStatus(strings.TrimSpace(status))
		if record.Status == "" {
			record.Status = TurnStatusParked
		}
		record.LeaseOwner = leaseOwner
		record.NextAttemptAt = timeFromPtr(parseNullableBatchTime(nextAttempt))
		record.LeaseUntil = timeFromPtr(parseNullableBatchTime(leaseUntil))
		record.ResumedAt = timeFromPtr(parseNullableBatchTime(resumedAt))
		record.CompletedAt = timeFromPtr(parseNullableBatchTime(completedAt))
		record.ReportSeq = reportSeq
		record.LastReportAt = timeFromPtr(parseNullableBatchTime(lastReport))
		record.ReportedObligationIDs = decodeJSONIDList(reportedRaw)
		record.ParkedAt = parseBatchTime(parkedAt.String)
		if until := parseNullableBatchTime(decisionUntil); until != nil {
			record.DecisionWindowUntil = *until
		}
		out = append(out, &record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("subagentbatch: iterate turn suspensions: %w", err)
	}
	return out, nil
}

// ListAllTurnSuspensions returns every parked-turn record in the store, newest
// parked first. Read-only, store-wide: the periodic settlement sweep needs to
// visit records of sessions whose terminal wake never arrived, so scoping the
// read to one session would hide exactly the rows the sweep exists to repair.
func (s *sqliteBatchStore) ListAllTurnSuspensions(ctx context.Context) ([]*TurnSuspension, error) {
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
SELECT session_id, turn_id, root_scope_id, obligation_ids_json, parked_at,
	decision_window_until, epoch, episode_id, obligation_policies_json,
	results_consumed, attempt, version,
	status, lease_owner, lease_until, resumed_at, completed_at, next_attempt_at,
	report_seq, last_report_at, reported_obligation_ids_json, attention_generation
FROM turn_suspensions
ORDER BY parked_at DESC, session_id ASC, turn_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list all turn suspensions: %w", err)
	}
	defer rows.Close()
	var out []*TurnSuspension
	for rows.Next() {
		var (
			record          TurnSuspension
			obligations     string
			policies        string
			parkedAt        sql.NullString
			decisionUntil   sql.NullString
			resultsConsumed int
			version         int64
			status          string
			leaseOwner      string
			nextAttempt     sql.NullString
			leaseUntil      sql.NullString
			resumedAt       sql.NullString
			completedAt     sql.NullString
			reportSeq       int
			lastReport      sql.NullString
			reportedRaw     string
		)
		if err := rows.Scan(&record.SessionID, &record.TurnID, &record.RootScopeID, &obligations,
			&parkedAt, &decisionUntil, &record.Epoch, &record.EpisodeID, &policies, &resultsConsumed,
			&record.Attempt, &version,
			&status, &leaseOwner, &leaseUntil, &resumedAt, &completedAt, &nextAttempt,
			&reportSeq, &lastReport, &reportedRaw, &record.AttentionGeneration); err != nil {
			return nil, fmt.Errorf("subagentbatch: read all turn suspension row: %w", err)
		}
		record.ObligationIDs = decodeJSONIDList(obligations)
		record.ObligationPolicies = decodeJSONPolicyMap(policies)
		record.ResultsConsumed = resultsConsumed != 0
		record.Version = version
		record.Status = TurnStatus(strings.TrimSpace(status))
		if record.Status == "" {
			record.Status = TurnStatusParked
		}
		record.LeaseOwner = leaseOwner
		record.NextAttemptAt = timeFromPtr(parseNullableBatchTime(nextAttempt))
		record.LeaseUntil = timeFromPtr(parseNullableBatchTime(leaseUntil))
		record.ResumedAt = timeFromPtr(parseNullableBatchTime(resumedAt))
		record.CompletedAt = timeFromPtr(parseNullableBatchTime(completedAt))
		record.ReportSeq = reportSeq
		record.LastReportAt = timeFromPtr(parseNullableBatchTime(lastReport))
		record.ReportedObligationIDs = decodeJSONIDList(reportedRaw)
		record.ParkedAt = parseBatchTime(parkedAt.String)
		if until := parseNullableBatchTime(decisionUntil); until != nil {
			record.DecisionWindowUntil = *until
		}
		out = append(out, &record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("subagentbatch: iterate all turn suspensions: %w", err)
	}
	return out, nil
}

// ClearTurnSuspension removes a parked-turn record once the turn resumes or is
// abandoned. Removing an absent record is not an error.
func (s *sqliteBatchStore) ClearTurnSuspension(ctx context.Context, sessionID, turnID string) error {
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
		`DELETE FROM turn_suspensions WHERE session_id = ? AND turn_id = ?`, sessionID, turnID); err != nil {
		return fmt.Errorf("subagentbatch: clear turn suspension: %w", err)
	}
	return nil
}

// ClearTurnSuspensionIfMatch removes a parked-turn row only when the durable
// park episode and result segment still match the caller's snapshot. The
// settlement epoch advances when a new obligation joins the same episode while
// parked_at stays stable, so checking only the park episode would let a stale
// settle delete newly appended work. A false result is a compare-and-swap miss,
// not an error.
func (s *sqliteBatchStore) ClearTurnSuspensionIfMatch(
	ctx context.Context,
	sessionID, turnID, episodeID string,
	parkedAt time.Time,
	Epoch int,
) (bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	episodeID = strings.TrimSpace(episodeID)
	if sessionID == "" || turnID == "" || parkedAt.IsZero() || Epoch < 0 {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
DELETE FROM turn_suspensions
WHERE session_id = ? AND turn_id = ? AND episode_id = ? AND parked_at = ?
  AND epoch = ?`,
		sessionID, turnID, episodeID, parkedAt.UTC().Format(time.RFC3339Nano), Epoch)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: clear turn suspension if match: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("subagentbatch: inspect turn suspension clear: %w", err)
	}
	if affected != 1 {
		return false, nil
	}
	// The identity-guarded DELETE above is the complete clear. A second,
	// unguarded delete on the same authoritative table could remove a newer
	// segment parked between the two statements; never repeat it here.
	return true, nil
}

// BumpUnconsumedSettlementRetry spends one attempt on an exact parked episode
// snapshot whose obligations are terminal but whose result-bearing children
// have not been consumed yet. The version fence makes the retry budget
// one-shot per observed run-end snapshot: concurrent observers cannot spend two
// retries for the same state. It is bounded by maxRetries and never touches a
// newer episode or an already-consumed record.
func (s *sqliteBatchStore) BumpUnconsumedSettlementRetry(
	ctx context.Context,
	sessionID, turnID, episodeID string,
	parkedAt time.Time,
	expectedVersion int64,
	maxRetries int,
) (bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	episodeID = strings.TrimSpace(episodeID)
	if sessionID == "" || turnID == "" || episodeID == "" || parkedAt.IsZero() || expectedVersion <= 0 {
		return false, nil
	}
	if maxRetries <= 0 {
		maxRetries = MaxUnconsumedSettlementRetries
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
UPDATE turn_suspensions
SET attempt = attempt + 1,
	version = version + 1,
	updated_at = ?
WHERE session_id = ? AND turn_id = ? AND episode_id = ? AND parked_at = ?
  AND version = ?
  AND results_consumed = 0
  AND attempt < ?`,
		Now().Format(time.RFC3339Nano),
		sessionID, turnID, episodeID, parkedAt.UTC().Format(time.RFC3339Nano),
		expectedVersion, maxRetries)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: bump unconsumed settlement retry: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("subagentbatch: inspect settlement retry bump: %w", err)
	}
	if affected != 1 {
		return false, nil
	}
	if err := s.advanceParkedTurnSettlementState(ctx, sessionID, turnID); err != nil {
		return false, err
	}
	return true, nil
}

// SettleTurnSuspension performs the snapshot-fenced bump-or-clear transition
// for one settled parked turn. The caller has already proven the observed
// obligation set terminal; this method only ensures that the durable row still
// represents that same snapshot before deciding between another bounded retry
// and clearing the turn.
// MarkTurnResultsConsumedIfMatch closes the synthesis gate only for the exact
// suspension snapshot that delivered the result packet. In particular, a
// delayed receipt from an older episode or settlement segment cannot mark a
// newer park as consumed.
func (s *sqliteBatchStore) MarkTurnResultsConsumedIfMatch(
	ctx context.Context,
	sessionID, turnID, episodeID string,
	parkedAt time.Time,
	Epoch int,
) (bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	episodeID = strings.TrimSpace(episodeID)
	if sessionID == "" || turnID == "" || episodeID == "" || parkedAt.IsZero() || Epoch < 0 {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
UPDATE turn_suspensions
SET results_consumed = 1, version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND episode_id = ? AND parked_at = ?
  AND epoch = ? AND results_consumed = 0`,
		Now().Format(time.RFC3339Nano),
		sessionID, turnID, episodeID, parkedAt.UTC().Format(time.RFC3339Nano), Epoch)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: mark turn results consumed if match: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("subagentbatch: inspect results-consumption receipt: %w", err)
	}
	if affected != 1 {
		return false, nil
	}
	return true, nil
}

// ListStalledRunningTurns returns running rows whose resume started before the
// cutoff. A running row holds no lease, so this listing is the only way the
// recovery pass can find a resume that never produced a parent run.
func (s *sqliteBatchStore) ListStalledRunningTurns(ctx context.Context, before time.Time, limit int) ([]*TurnSuspension, error) {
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
WHERE status = ? AND COALESCE(resumed_at, updated_at) IS NOT NULL
  AND julianday(COALESCE(resumed_at, updated_at)) < julianday(?)
ORDER BY julianDay(COALESCE(resumed_at, updated_at)) ASC
LIMIT ?`, string(TurnStatusRunning), formatBatchTime(before), limit)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list stalled running turns: %w", err)
	}
	type turnKey struct{ sessionID, turnID string }
	keys := make([]turnKey, 0, limit)
	for rows.Next() {
		var key turnKey
		if err := rows.Scan(&key.sessionID, &key.turnID); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("subagentbatch: scan stalled running turn: %w", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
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

// ReopenRunningTurn is the running -> parked recovery transition. It advances
// the epoch because the abandoned resume segment is closed: a late receipt from
// it must never acknowledge the new one.
func (s *sqliteBatchStore) ReopenRunningTurn(ctx context.Context, sessionID, turnID string, expectedVersion int64, now time.Time) (bool, error) {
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
SET status = ?, resumed_at = NULL, lease_owner = '', lease_until = NULL,
	epoch = epoch + 1, version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND version = ? AND status = ?`,
		string(TurnStatusParked), formatBatchTime(now),
		sessionID, turnID, expectedVersion, string(TurnStatusRunning))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: reopen stalled running turn: %w", err)
	}
	return turnStateAffected(result, "reopened")
}

// ResetTurnAttempt clears the spent automatic-resume budget for one parked
// segment. It is a deliberate repair, never part of the normal settle loop.
func (s *sqliteBatchStore) ResetTurnAttempt(ctx context.Context, sessionID, turnID string, expectedEpoch int64, minAttempt int, now time.Time) (bool, error) {
	if s == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return false, nil
	}
	if minAttempt <= 0 {
		minAttempt = MaxUnconsumedSettlementRetries
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
UPDATE turn_suspensions
SET attempt = 0, version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND epoch = ? AND status = ? AND attempt >= ?`,
		formatBatchTime(now),
		sessionID, turnID, expectedEpoch, string(TurnStatusParked), minAttempt)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: reset turn attempt budget: %w", err)
	}
	return turnStateAffected(result, "attempt-reset")
}

// jsonIDList keeps the persisted payload a JSON array even for nil input, so a
// record with no obligations/queue round-trips as [] and not as null.
func jsonIDList(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func decodeJSONIDList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil
	}
	if len(values) == 0 {
		return nil
	}
	return values
}

// jsonPolicyMap keeps the persisted payload an object even for nil input, so a
// legacy record upgraded by the v4 migration reads back as an empty map.
func jsonPolicyMap(values map[string]FinalizationPolicy) map[string]FinalizationPolicy {
	if values == nil {
		return map[string]FinalizationPolicy{}
	}
	return values
}

func decodeJSONPolicyMap(raw string) map[string]FinalizationPolicy {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var values map[string]FinalizationPolicy
	if err := json.Unmarshal([]byte(raw), &values); err != nil || len(values) == 0 {
		return nil
	}
	out := make(map[string]FinalizationPolicy, len(values))
	for id, policy := range values {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		normalized := NormalizeFinalizationPolicy(policy)
		if normalized == FinalizationPolicyRequired {
			continue
		}
		out[id] = normalized
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
