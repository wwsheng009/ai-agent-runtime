package chat

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
)

// CompactRefreshOutbox bridges the session DB and the project memory DB.
// Acknowledge only after the destination has durably accepted the job.
type CompactRefreshOutbox interface {
	ListCompactRefreshIntents(ctx context.Context, userID, projectKey string, limit int) ([]contextmgr.MemoryRefreshRequest, error)
	AckCompactRefreshIntent(ctx context.Context, userID string, request contextmgr.MemoryRefreshRequest) error
}

func insertCompactIntentsTx(ctx context.Context, tx *sql.Tx, s *Session) error {
	if !s.HistoryReplaced || s.writeSource == nil {
		return nil
	}
	if err := checkpointBudgetTx(ctx, tx, s); err != nil {
		return err
	}
	if err := insertCompactLedgerTx(ctx, tx, s); err != nil {
		return err
	}
	if s.writeSource.refresh == nil {
		return nil
	}
	req := s.writeSource.refresh
	if req.SessionID != s.ID || strings.TrimSpace(req.OperationID) == "" || strings.TrimSpace(req.ProjectKey) == "" {
		return errors.New("chat: invalid compact refresh identity")
	}
	// Use the DB incarnation even for a first save. The synchronous
	// post-commit publisher must use exactly the generation recovery will see.
	return tx.QueryRowContext(ctx, `
INSERT INTO session_compact_refresh_outbox
    (operation_id, project_key, user_id, session_id, session_generation, phase, reason)
SELECT ?, ?, user_id, id, session_generation, ?, ? FROM sessions
WHERE id = ? AND user_id = ? AND purge_state = 'active'
RETURNING session_generation`, req.OperationID, req.ProjectKey, req.Phase, req.Reason, s.ID, s.UserID).Scan(&s.SessionGeneration)
}

func (s *SQLiteSessionStorage) ListCompactRefreshIntents(ctx context.Context, userID, projectKey string, limit int) ([]contextmgr.MemoryRefreshRequest, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT o.operation_id, o.session_id, o.session_generation, o.phase, o.reason
FROM session_compact_refresh_outbox o JOIN sessions s ON s.id = o.session_id
WHERE o.project_key = ? AND o.user_id = ? AND s.user_id = o.user_id
  AND s.session_generation = o.session_generation AND s.purge_state = 'active'
ORDER BY o.rowid LIMIT ?`, projectKey, userID, min(max(limit, 1), 100))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contextmgr.MemoryRefreshRequest
	for rows.Next() {
		r := contextmgr.MemoryRefreshRequest{ProjectKey: projectKey}
		if err := rows.Scan(&r.OperationID, &r.SessionID, &r.SessionGeneration, &r.Phase, &r.Reason); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLiteSessionStorage) AckCompactRefreshIntent(ctx context.Context, userID string, req contextmgr.MemoryRefreshRequest) error {
	_, err := s.db.ExecContext(ctx, `
DELETE FROM session_compact_refresh_outbox
WHERE operation_id = ? AND user_id = ? AND project_key = ? AND session_id = ? AND session_generation = ?`,
		req.OperationID, userID, req.ProjectKey, req.SessionID, req.SessionGeneration)
	return err
}

func (s *lazySessionStorage) ListCompactRefreshIntents(ctx context.Context, userID, projectKey string, limit int) ([]contextmgr.MemoryRefreshRequest, error) {
	store, err := s.ensure(ctx)
	if err != nil {
		return nil, err
	}
	if outbox, ok := store.(CompactRefreshOutbox); ok {
		return outbox.ListCompactRefreshIntents(ctx, userID, projectKey, limit)
	}
	return nil, nil
}

func (s *lazySessionStorage) AckCompactRefreshIntent(ctx context.Context, userID string, req contextmgr.MemoryRefreshRequest) error {
	store, err := s.ensure(ctx)
	if err != nil {
		return err
	}
	if outbox, ok := store.(CompactRefreshOutbox); ok {
		return outbox.AckCompactRefreshIntent(ctx, userID, req)
	}
	return nil
}
