package subagentbatch

import (
	"context"
	"errors"
	"fmt"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

// TurnSweepStore rotates the bounded recovery work set independently of turn
// progress. Read-only ListParkedTurns must not mutate scheduling or audit state.
type TurnSweepStore interface {
	TakeTurnSweep(context.Context, int) ([]*TurnSuspension, error)
}

// TakeTurnSweep persists round-robin selection before any resolver or injector
// runs. Unchanged faults, busy parents and read failures all yield their place
// on the next pass, including after a process restart. This is not a delivery
// lease: normal version/identity CAS still owns every turn transition.
func (s *sqliteBatchStore) TakeTurnSweep(ctx context.Context, limit int) ([]*TurnSuspension, error) {
	if s == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 256
	}
	db, err := s.dbc(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `
SELECT session_id, turn_id FROM turn_suspensions
WHERE status IN (?, ?)
ORDER BY sweep_seq ASC, updated_at ASC, session_id ASC, turn_id ASC LIMIT ?`,
		string(TurnStatusParked), string(TurnStatusNeedsAttention), limit)
	if err != nil {
		return nil, fmt.Errorf("subagentbatch: select turn sweep: %w", err)
	}
	type turnKey struct{ sessionID, turnID string }
	var keys []turnKey
	for rows.Next() {
		var key turnKey
		if err := rows.Scan(&key.sessionID, &key.turnID); err != nil {
			_ = rows.Close()
			return nil, err
		}
		keys = append(keys, key)
	}
	readErr := rows.Err()
	closeErr := rows.Close()
	if readErr != nil {
		return nil, readErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if len(keys) == 0 {
		return nil, nil
	}
	var seq int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sweep_seq), 0) FROM turn_suspensions`).Scan(&seq); err != nil {
		return nil, err
	}
	for _, key := range keys {
		seq++
		if _, err := tx.ExecContext(ctx, `
UPDATE turn_suspensions SET sweep_seq = ? WHERE session_id = ? AND turn_id = ?`,
			seq, key.sessionID, key.turnID); err != nil {
			return nil, fmt.Errorf("subagentbatch: rotate turn sweep: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	var records []*TurnSuspension
	var loadErr error
	for _, key := range keys {
		record, found, err := s.GetTurnSuspension(ctx, key.sessionID, key.turnID)
		if err != nil {
			loadErr = errors.Join(loadErr, fmt.Errorf("subagentbatch: load turn sweep %s/%s: %w", key.sessionID, key.turnID, err))
			continue
		}
		if found && record != nil {
			records = append(records, record)
		}
	}
	return records, loadErr
}
