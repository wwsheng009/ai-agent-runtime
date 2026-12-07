package subagentbatch

import (
	"context"
	"database/sql"
	"encoding/json"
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
	resumeQueue, err := json.Marshal(jsonIDList(record.ResumeQueue))
	if err != nil {
		return fmt.Errorf("subagentbatch: encode resume queue: %w", err)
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
	_, err = db.ExecContext(ctx, `
INSERT INTO turn_suspensions (
	session_id, turn_id, root_scope_id, obligation_ids_json, parked_at,
	decision_window_until, resume_queue_json, episode_id,
	obligation_policies_json, results_consumed, settlement_epoch,
	results_retry_count, version, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?)
ON CONFLICT(session_id, turn_id) DO UPDATE SET
	root_scope_id = excluded.root_scope_id,
	obligation_ids_json = excluded.obligation_ids_json,
	parked_at = excluded.parked_at,
	decision_window_until = excluded.decision_window_until,
	resume_queue_json = excluded.resume_queue_json,
	episode_id = excluded.episode_id,
	obligation_policies_json = excluded.obligation_policies_json,
	results_consumed = excluded.results_consumed,
	settlement_epoch = excluded.settlement_epoch,
	results_retry_count = excluded.results_retry_count,
	version = turn_suspensions.version + 1,
	updated_at = excluded.updated_at
`, record.SessionID, record.TurnID, record.RootScopeID, string(obligations),
		parkedAt.UTC().Format(time.RFC3339Nano), decisionWindow, string(resumeQueue),
		record.EpisodeID, string(policies), resultsConsumed,
		record.SettlementEpoch, record.ResultsRetryCount,
		Now().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("subagentbatch: park turn suspension: %w", err)
	}
	return s.upsertTurnState(ctx, record, TurnStateParked)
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
	resumeQueue, err := json.Marshal(jsonIDList(record.ResumeQueue))
	if err != nil {
		return false, fmt.Errorf("subagentbatch: encode resume queue: %w", err)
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
	decision_window_until, resume_queue_json, episode_id,
	obligation_policies_json, results_consumed, settlement_epoch,
	results_retry_count, version, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?)
ON CONFLICT(session_id, turn_id) DO NOTHING
`, record.SessionID, record.TurnID, record.RootScopeID, string(obligations),
			parkedAt.UTC().Format(time.RFC3339Nano), decisionWindow, string(resumeQueue),
			record.EpisodeID, string(policies), resultsConsumed,
			record.SettlementEpoch, record.ResultsRetryCount, updatedAt)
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
		if err := s.upsertTurnState(ctx, record, TurnStateParked); err != nil {
			return false, err
		}
		return true, nil
	}

	result, err := db.ExecContext(ctx, `
UPDATE turn_suspensions SET
	root_scope_id = ?, obligation_ids_json = ?, parked_at = ?,
	decision_window_until = ?, resume_queue_json = ?, episode_id = ?,
	obligation_policies_json = ?, results_consumed = ?, settlement_epoch = ?,
	results_retry_count = ?, version = version + 1, updated_at = ?
WHERE session_id = ? AND turn_id = ? AND version = ?
`, record.RootScopeID, string(obligations), parkedAt.UTC().Format(time.RFC3339Nano),
		decisionWindow, string(resumeQueue), record.EpisodeID, string(policies),
		resultsConsumed, record.SettlementEpoch, record.ResultsRetryCount, updatedAt,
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
	if err := s.upsertTurnState(ctx, record, TurnStateParked); err != nil {
		return false, err
	}
	return true, nil
}

// GetTurnSuspension returns one parked-turn record. ok=false means the turn is
// not parked (never parked, already resumed, or the record was cleared).
func (s *sqliteBatchStore) GetTurnSuspension(ctx context.Context, sessionID, turnID string) (*TurnSuspension, bool, error) {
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
		record            TurnSuspension
		obligations       string
		resumeQueue       string
		policies          string
		parkedAt          sql.NullString
		decisionUntil     sql.NullString
		resultsConsumed   int
		settlementEpoch   int
		resultsRetryCount int
		version           int64
		state             string
		attempt           int
		claimedBy         string
		nextAttempt       sql.NullString
		claimedAt         sql.NullString
		submittedAt       sql.NullString
		consumedAt        sql.NullString
		reportSeq         int
		lastReport        sql.NullString
		reportedRaw       string
	)
	err = db.QueryRowContext(ctx, `
SELECT session_id, turn_id, root_scope_id, obligation_ids_json, parked_at,
	decision_window_until, resume_queue_json, episode_id, obligation_policies_json,
	results_consumed, settlement_epoch, results_retry_count, version,
	state, attempt, claimed_by, next_attempt_at, claimed_at, submitted_at, consumed_at,
	report_seq, last_report_at, reported_obligation_ids_json
FROM turn_suspensions WHERE session_id = ? AND turn_id = ?`, sessionID, turnID).
		Scan(&record.SessionID, &record.TurnID, &record.RootScopeID, &obligations,
			&parkedAt, &decisionUntil, &resumeQueue, &record.EpisodeID, &policies, &resultsConsumed,
			&settlementEpoch, &resultsRetryCount, &version,
			&state, &attempt, &claimedBy, &nextAttempt, &claimedAt, &submittedAt, &consumedAt,
			&reportSeq, &lastReport, &reportedRaw)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("subagentbatch: read turn suspension: %w", err)
	}
	record.ObligationIDs = decodeJSONIDList(obligations)
	record.ResumeQueue = decodeJSONIDList(resumeQueue)
	record.ObligationPolicies = decodeJSONPolicyMap(policies)
	record.ResultsConsumed = resultsConsumed != 0
	record.SettlementEpoch = settlementEpoch
	record.ResultsRetryCount = resultsRetryCount
	record.Version = version
	record.State = TurnState(strings.TrimSpace(state))
	if record.State == "" {
		record.State = TurnStateParked
	}
	record.Attempt = attempt
	record.ClaimedBy = claimedBy
	record.NextAttemptAt = timeFromPtr(parseNullableBatchTime(nextAttempt))
	record.ClaimedAt = timeFromPtr(parseNullableBatchTime(claimedAt))
	record.SubmittedAt = timeFromPtr(parseNullableBatchTime(submittedAt))
	record.ConsumedAt = timeFromPtr(parseNullableBatchTime(consumedAt))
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
	decision_window_until, resume_queue_json, episode_id, obligation_policies_json,
	results_consumed, settlement_epoch, results_retry_count, version,
	state, attempt, claimed_by, next_attempt_at, claimed_at, submitted_at, consumed_at,
	report_seq, last_report_at, reported_obligation_ids_json
FROM turn_suspensions WHERE session_id = ?
ORDER BY parked_at DESC, turn_id ASC`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list turn suspensions: %w", err)
	}
	defer rows.Close()
	var out []*TurnSuspension
	for rows.Next() {
		var (
			record            TurnSuspension
			obligations       string
			resumeQueue       string
			policies          string
			parkedAt          sql.NullString
			decisionUntil     sql.NullString
			resultsConsumed   int
			settlementEpoch   int
			resultsRetryCount int
			version           int64
			state             string
			attempt           int
			claimedBy         string
			nextAttempt       sql.NullString
			claimedAt         sql.NullString
			submittedAt       sql.NullString
			consumedAt        sql.NullString
			reportSeq         int
			lastReport        sql.NullString
			reportedRaw       string
		)
		if err := rows.Scan(&record.SessionID, &record.TurnID, &record.RootScopeID, &obligations,
			&parkedAt, &decisionUntil, &resumeQueue, &record.EpisodeID, &policies, &resultsConsumed,
			&settlementEpoch, &resultsRetryCount, &version,
			&state, &attempt, &claimedBy, &nextAttempt, &claimedAt, &submittedAt, &consumedAt,
			&reportSeq, &lastReport, &reportedRaw); err != nil {
			return nil, fmt.Errorf("subagentbatch: read turn suspension row: %w", err)
		}
		record.ObligationIDs = decodeJSONIDList(obligations)
		record.ResumeQueue = decodeJSONIDList(resumeQueue)
		record.ObligationPolicies = decodeJSONPolicyMap(policies)
		record.ResultsConsumed = resultsConsumed != 0
		record.SettlementEpoch = settlementEpoch
		record.ResultsRetryCount = resultsRetryCount
		record.Version = version
		record.State = TurnState(strings.TrimSpace(state))
		if record.State == "" {
			record.State = TurnStateParked
		}
		record.Attempt = attempt
		record.ClaimedBy = claimedBy
		record.NextAttemptAt = timeFromPtr(parseNullableBatchTime(nextAttempt))
		record.ClaimedAt = timeFromPtr(parseNullableBatchTime(claimedAt))
		record.SubmittedAt = timeFromPtr(parseNullableBatchTime(submittedAt))
		record.ConsumedAt = timeFromPtr(parseNullableBatchTime(consumedAt))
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
	decision_window_until, resume_queue_json, episode_id, obligation_policies_json,
	results_consumed, settlement_epoch, results_retry_count, version,
	state, attempt, claimed_by, next_attempt_at, claimed_at, submitted_at, consumed_at,
	report_seq, last_report_at, reported_obligation_ids_json
FROM turn_suspensions
ORDER BY parked_at DESC, session_id ASC, turn_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: list all turn suspensions: %w", err)
	}
	defer rows.Close()
	var out []*TurnSuspension
	for rows.Next() {
		var (
			record            TurnSuspension
			obligations       string
			resumeQueue       string
			policies          string
			parkedAt          sql.NullString
			decisionUntil     sql.NullString
			resultsConsumed   int
			settlementEpoch   int
			resultsRetryCount int
			version           int64
			state             string
			attempt           int
			claimedBy         string
			nextAttempt       sql.NullString
			claimedAt         sql.NullString
			submittedAt       sql.NullString
			consumedAt        sql.NullString
			reportSeq         int
			lastReport        sql.NullString
			reportedRaw       string
		)
		if err := rows.Scan(&record.SessionID, &record.TurnID, &record.RootScopeID, &obligations,
			&parkedAt, &decisionUntil, &resumeQueue, &record.EpisodeID, &policies, &resultsConsumed,
			&settlementEpoch, &resultsRetryCount, &version,
			&state, &attempt, &claimedBy, &nextAttempt, &claimedAt, &submittedAt, &consumedAt,
			&reportSeq, &lastReport, &reportedRaw); err != nil {
			return nil, fmt.Errorf("subagentbatch: read all turn suspension row: %w", err)
		}
		record.ObligationIDs = decodeJSONIDList(obligations)
		record.ResumeQueue = decodeJSONIDList(resumeQueue)
		record.ObligationPolicies = decodeJSONPolicyMap(policies)
		record.ResultsConsumed = resultsConsumed != 0
		record.SettlementEpoch = settlementEpoch
		record.ResultsRetryCount = resultsRetryCount
		record.Version = version
		record.State = TurnState(strings.TrimSpace(state))
		if record.State == "" {
			record.State = TurnStateParked
		}
		record.Attempt = attempt
		record.ClaimedBy = claimedBy
		record.NextAttemptAt = timeFromPtr(parseNullableBatchTime(nextAttempt))
		record.ClaimedAt = timeFromPtr(parseNullableBatchTime(claimedAt))
		record.SubmittedAt = timeFromPtr(parseNullableBatchTime(submittedAt))
		record.ConsumedAt = timeFromPtr(parseNullableBatchTime(consumedAt))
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
	return s.deleteTurnState(ctx, sessionID, turnID)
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
	settlementEpoch int,
) (bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	episodeID = strings.TrimSpace(episodeID)
	if sessionID == "" || turnID == "" || parkedAt.IsZero() || settlementEpoch < 0 {
		return false, nil
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
DELETE FROM turn_suspensions
WHERE session_id = ? AND turn_id = ? AND episode_id = ? AND parked_at = ?
  AND settlement_epoch = ?`,
		sessionID, turnID, episodeID, parkedAt.UTC().Format(time.RFC3339Nano), settlementEpoch)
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
	if err := s.deleteTurnState(ctx, sessionID, turnID); err != nil {
		return false, err
	}
	return true, nil
}

// BumpUnconsumedSettlementRetry advances the settlement epoch for one exact
// parked episode snapshot whose obligations are terminal but whose
// result-bearing children have not been consumed yet. The version fence makes
// the retry budget one-shot per observed run-end snapshot: concurrent observers
// cannot spend two retries for the same state. It is bounded by maxRetries and
// never touches a newer episode or an already-consumed record.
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
SET settlement_epoch = settlement_epoch + 1,
	results_retry_count = results_retry_count + 1,
	version = version + 1,
	updated_at = ?
WHERE session_id = ? AND turn_id = ? AND episode_id = ? AND parked_at = ?
  AND version = ?
  AND results_consumed = 0
  AND results_retry_count < ?`,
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
func (s *sqliteBatchStore) SettleTurnSuspension(
	ctx context.Context,
	record *TurnSuspension,
	maxRetries int,
) (TurnSettlementOutcome, error) {
	if record == nil {
		return TurnSettlementStale, nil
	}
	sessionID := strings.TrimSpace(record.SessionID)
	turnID := strings.TrimSpace(record.TurnID)
	episodeID := strings.TrimSpace(record.EpisodeID)
	if sessionID == "" || turnID == "" || record.ParkedAt.IsZero() ||
		record.Version <= 0 || record.SettlementEpoch < 0 {
		return TurnSettlementStale, nil
	}
	if maxRetries <= 0 {
		maxRetries = MaxUnconsumedSettlementRetries
	}
	if record.HasChildResults() && !record.ResultsConsumed {
		if record.ResultsRetryCount >= maxRetries {
			// Verify the snapshot is still current before reporting exhaustion;
			// a newer segment may already have reset the budget.
			db, err := s.dbc(ctx)
			if err != nil {
				return TurnSettlementStale, err
			}
			var one int
			err = db.QueryRowContext(ctx, `
SELECT 1 FROM turn_suspensions
WHERE session_id = ? AND turn_id = ? AND episode_id = ? AND parked_at = ?
  AND version = ? AND results_consumed = 0 AND results_retry_count >= ?`,
				sessionID, turnID, episodeID, record.ParkedAt.UTC().Format(time.RFC3339Nano),
				record.Version, maxRetries,
			).Scan(&one)
			if err == sql.ErrNoRows {
				return TurnSettlementStale, nil
			}
			if err != nil {
				return TurnSettlementStale, fmt.Errorf("subagentbatch: verify retry exhaustion: %w", err)
			}
			return TurnSettlementRetryExhausted, nil
		}
		applied, err := s.BumpUnconsumedSettlementRetry(
			ctx,
			sessionID,
			turnID,
			episodeID,
			record.ParkedAt,
			record.Version,
			maxRetries,
		)
		if err != nil {
			return TurnSettlementStale, err
		}
		if !applied {
			return TurnSettlementStale, nil
		}
		return TurnSettlementRetryBumped, nil
	}

	db, err := s.dbc(ctx)
	if err != nil {
		return TurnSettlementStale, err
	}
	result, err := db.ExecContext(ctx, `
DELETE FROM turn_suspensions
WHERE session_id = ? AND turn_id = ? AND episode_id = ? AND parked_at = ?
  AND settlement_epoch = ? AND version = ?`,
		sessionID, turnID, episodeID, record.ParkedAt.UTC().Format(time.RFC3339Nano),
		record.SettlementEpoch, record.Version)
	if err != nil {
		return TurnSettlementStale, fmt.Errorf("subagentbatch: settle turn suspension clear: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return TurnSettlementStale, fmt.Errorf("subagentbatch: inspect settled turn clear: %w", err)
	}
	if affected == 1 {
		if err := s.deleteTurnState(ctx, sessionID, turnID); err != nil {
			return TurnSettlementStale, err
		}
		return TurnSettlementCleared, nil
	}
	return TurnSettlementStale, nil
}

// MarkTurnResultsConsumedIfMatch closes the synthesis gate only for the exact
// suspension snapshot that delivered the result packet. In particular, a
// delayed receipt from an older episode or settlement segment cannot mark a
// newer park as consumed.
func (s *sqliteBatchStore) MarkTurnResultsConsumedIfMatch(
	ctx context.Context,
	sessionID, turnID, episodeID string,
	parkedAt time.Time,
	settlementEpoch int,
) (bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	episodeID = strings.TrimSpace(episodeID)
	if sessionID == "" || turnID == "" || episodeID == "" || parkedAt.IsZero() || settlementEpoch < 0 {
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
  AND settlement_epoch = ? AND results_consumed = 0`,
		Now().Format(time.RFC3339Nano),
		sessionID, turnID, episodeID, parkedAt.UTC().Format(time.RFC3339Nano), settlementEpoch)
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
	if err := s.markParkedTurnConsumedState(ctx, sessionID, turnID); err != nil {
		return false, err
	}
	return true, nil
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
