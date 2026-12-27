package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

// CaptureWorkspaceKey never resolves a missing/relative identity against the
// worker's cwd. Match the server's registry semantics, including Windows case.
func CaptureWorkspaceKey(path string) string {
	path = strings.TrimSpace(path)
	if !filepath.IsAbs(path) {
		return ""
	}
	path = filepath.Clean(path)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = filepath.Clean(real)
	}
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

type CaptureRouteQuery struct {
	UserID, Workspace, SessionID string
	Generation                   int64
	After                        *TurnCaptureReceipt
	Limit                        int
	Now                          time.Time
	Materialized                 bool
	Diagnostics                  bool
}

type RoutedCapture struct {
	TurnCaptureReceipt
	Subagent, Ephemeral bool
	ActivityAt          time.Time
}

func captureEphemeral(flags ...any) bool {
	for _, flag := range flags {
		switch strings.ToLower(strings.TrimSpace(fmt.Sprint(flag))) {
		case "true", "1", "yes":
			return true
		}
	}
	return false
}

type CaptureRouteStore interface {
	ListRoutedCaptures(context.Context, CaptureRouteQuery) ([]RoutedCapture, error)
}

func (q *CaptureRouteQuery) normalize() error {
	q.UserID = strings.TrimSpace(q.UserID)
	q.Workspace = CaptureWorkspaceKey(q.Workspace)
	if q.UserID == "" || q.Workspace == "" || q.Limit <= 0 {
		return fmt.Errorf("chat: capture route requires user, absolute workspace and limit")
	}
	if q.Now.IsZero() {
		q.Now = time.Now()
	}
	return nil
}

func (s *SQLiteSessionStorage) ListRoutedCaptures(ctx context.Context, q CaptureRouteQuery) ([]RoutedCapture, error) {
	if err := q.normalize(); err != nil {
		return nil, err
	}
	// Keep path canonicalization in Go. Stream the ordered join and apply
	// the page limit only to owned rows (no LIMIT on the shared outbox).
	query := `
SELECT r.id,r.session_id,r.session_generation,r.turn_id,r.message_seq_start,r.message_seq_end,
       r.canonical_revision,r.range_hash,r.trace_id,r.user_message_id,r.assistant_message_id,
       r.outcome,r.steps,r.usage_json,r.state,r.created_at,COALESCE(r.materialized_at,''),
       COALESCE(r.last_error,''),r.attempt_count,COALESCE(r.retry_at,''),
       CASE WHEN json_valid(CAST(s.metadata_json AS TEXT)) THEN
         json_extract(CAST(s.metadata_json AS TEXT),'$.context.workspace_path',
                      '$.context.agent_parent_session_id','$.context.agent_type',
                      '$.context.ephemeral','$.context.temporary','$.context.transient') ELSE '[]' END,
       CASE WHEN ? THEN COALESCE((SELECT m.created_at FROM session_messages m
         WHERE m.session_id=s.id AND LOWER(COALESCE(m.role,''))<>'system' ORDER BY m.seq DESC LIMIT 1),s.created_at) ELSE '' END
FROM session_turn_capture_receipts r JOIN sessions s ON s.id=r.session_id
WHERE s.user_id=? AND s.purge_state='active' AND s.session_generation=r.session_generation
  AND r.session_generation>0`
	args := []any{q.Diagnostics, q.UserID}
	if q.SessionID != "" {
		query += ` AND r.session_id=?`
		args = append(args, q.SessionID)
	}
	if q.Generation > 0 {
		query += ` AND r.session_generation=?`
		args = append(args, q.Generation)
	}
	switch {
	case q.Diagnostics:
		query += ` ORDER BY r.state='materialized', CASE WHEN r.state<>'materialized' THEN r.created_at END, r.created_at DESC,r.id`
	case q.Materialized:
		query += ` AND r.state='materialized'`
		if a := q.After; a != nil {
			query += ` AND (COALESCE(r.materialized_at,''),r.created_at,r.id) > (?,?,?)`
			args = append(args, captureReceiptTimeKey(a.MaterializedAt), captureReceiptTimeKey(a.CreatedAt), a.ID)
		}
		query += ` ORDER BY COALESCE(r.materialized_at,''),r.created_at,r.id`
	default:
		query += ` AND r.state IN ('captured','materializing','deferred')
 AND (r.retry_at IS NULL OR r.retry_at='' OR r.retry_at<=?)`
		args = append(args, captureReceiptTimeKey(q.Now))
		if a := q.After; a != nil {
			query += ` AND (r.created_at,r.id) > (?,?)`
			args = append(args, captureReceiptTimeKey(a.CreatedAt), a.ID)
		}
		query += ` ORDER BY r.created_at,r.id`
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoutedCapture
	owned := map[string]bool{}
	for rows.Next() {
		var route, activity string
		receipt, err := scanTurnCaptureReceipt(rows, &route, &activity)
		if err != nil {
			return nil, err
		}
		var fields []any
		if json.Unmarshal([]byte(route), &fields) != nil || len(fields) != 6 {
			continue
		}
		path, _ := fields[0].(string)
		match, known := owned[path]
		if !known {
			match = CaptureWorkspaceKey(path) == q.Workspace
			owned[path] = match
		}
		if match {
			parent, _ := fields[1].(string)
			agent, _ := fields[2].(string)
			out = append(out, RoutedCapture{TurnCaptureReceipt: receipt,
				Subagent:  strings.TrimSpace(parent) != "" || strings.TrimSpace(agent) != "",
				Ephemeral: captureEphemeral(fields[3:]...), ActivityAt: parseCaptureTime(activity)})
			if len(out) == q.Limit {
				break
			}
		}
	}
	return out, rows.Err()
}

func (s *lazySessionStorage) ListRoutedCaptures(ctx context.Context, q CaptureRouteQuery) ([]RoutedCapture, error) {
	if q.Diagnostics {
		// Do not call ensure: opening the normal store can create/migrate it.
		db, err := sqliteutil.OpenReadOnly(ctx, s.cfg.Path)
		if err != nil {
			return nil, err
		}
		defer db.Close()
		return (&SQLiteSessionStorage{db: db}).ListRoutedCaptures(ctx, q)
	}
	store, err := s.ensure(ctx)
	if err != nil {
		return nil, err
	}
	routed, ok := store.(CaptureRouteStore)
	if !ok {
		return nil, fmt.Errorf("chat: capture routing unavailable")
	}
	return routed.ListRoutedCaptures(ctx, q)
}

func (s *InMemoryStorage) ListRoutedCaptures(ctx context.Context, q CaptureRouteQuery) ([]RoutedCapture, error) {
	if err := q.normalize(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []RoutedCapture
	for _, r := range s.receipts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		session := s.sessions[r.SessionID]
		if session == nil || session.UserID != q.UserID || r.SessionGeneration <= 0 ||
			session.SessionGeneration != r.SessionGeneration ||
			q.SessionID != "" && r.SessionID != q.SessionID ||
			q.Generation > 0 && q.Generation != r.SessionGeneration {
			continue
		}
		field := func(key string) string {
			value, _ := session.Metadata.Context[key].(string)
			return strings.TrimSpace(value)
		}
		if CaptureWorkspaceKey(field("workspace_path")) != q.Workspace {
			continue
		}
		if !q.Diagnostics {
			if q.Materialized {
				if r.State != "materialized" || q.After != nil && !captureReceiptAfter(r, *q.After) {
					continue
				}
			} else if (r.State != "captured" && r.State != "deferred" && r.State != "materializing") ||
				r.RetryAt.After(q.Now) || q.After != nil && !captureReceiptAfter(r, *q.After) {
				continue
			}
		}
		child := field("agent_parent_session_id") != "" || field("agent_type") != ""
		meta := session.Metadata.Context
		out = append(out, RoutedCapture{TurnCaptureReceipt: r, Subagent: child, ActivityAt: session.ActivityAt(),
			Ephemeral: captureEphemeral(meta["ephemeral"], meta["temporary"], meta["transient"])})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if q.Diagnostics && (a.State == "materialized" || b.State == "materialized") {
			if a.State != b.State {
				return b.State == "materialized"
			}
			if !a.CreatedAt.Equal(b.CreatedAt) {
				return a.CreatedAt.After(b.CreatedAt)
			}
			return a.ID < b.ID
		}
		return captureReceiptAfter(b.TurnCaptureReceipt, a.TurnCaptureReceipt)
	})
	if len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}
