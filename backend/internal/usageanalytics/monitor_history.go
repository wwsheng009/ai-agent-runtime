package usageanalytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

// Archive identity always comes from a visible live monitor, never from a query parameter.
type MonitorQuery struct {
	Provider   string
	Generation int
	WindowID   *int
	Before     int64
	Limit      int
}

type MonitorWindow struct {
	WindowID      int   `json:"window_id"`
	Attempts      int   `json:"attempts"`
	Tools         int   `json:"tools"`
	PayloadBytes  int64 `json:"payload_bytes"`
	Eligible      int   `json:"eligible"`
	CacheReports  int   `json:"cache_reports"`
	ReportedInput int64 `json:"reported_input"`
	CacheRead     int64 `json:"cache_read"`
}

type MonitorHistory struct {
	ArchiveID      string                       `json:"archive_id"`
	Revision       int64                        `json:"revision"`
	Provider       string                       `json:"provider"`
	Generation     int                          `json:"generation"`
	Archived       int                          `json:"archived"`
	ArchivedTools  int                          `json:"archived_tools"`
	Expected       int                          `json:"expected"`
	ExpectedTools  int                          `json:"expected_tools"`
	Pending        int                          `json:"pending"`
	PartialReasons []string                     `json:"partial_reasons"`
	RetentionSince int64                        `json:"retention_since,omitempty"`
	Windows        []MonitorWindow              `json:"windows"`
	Requests       []historyguard.RequestMetric `json:"requests"`
	Tools          []historyguard.ToolMetric    `json:"tools"`
	Turns          historyguard.MonitorTurns    `json:"turns,omitempty"`
	NextBefore     int64                        `json:"next_before,omitempty"`
}

func monitorThread(m *historyguard.SessionMonitor, q MonitorQuery) *historyguard.UpstreamSessionProgress {
	if m == nil {
		return nil
	}
	if m.Current.Provider == q.Provider && m.Current.Generation == q.Generation {
		return &m.Current
	}
	for i := range m.Rotations {
		t := &m.Rotations[i]
		if t.Provider == q.Provider && t.Generation == q.Generation {
			return t
		}
	}
	return nil
}

// MonitorHistory returns finalized attempts only. Coverage always refers to the
// whole thread, not the selected window/page or a parent's cost rollup.
func (s *Service) MonitorHistory(ctx context.Context, id string, m *historyguard.SessionMonitor, q MonitorQuery) (MonitorHistory, error) {
	t := monitorThread(m, q)
	if t == nil || id == "" {
		return MonitorHistory{}, errSessionNotFound(id)
	}
	out := MonitorHistory{ArchiveID: m.ArchiveID, Revision: m.Revision, Provider: t.Provider, Generation: t.Generation,
		Expected: t.ModelAttempts, ExpectedTools: t.ToolExecutions, Pending: t.Pending,
		PartialReasons: []string{}, Windows: []MonitorWindow{}, Requests: []historyguard.RequestMetric{}, Tools: []historyguard.ToolMetric{}}
	if t.Unknown {
		out.PartialReasons = append(out.PartialReasons, "unknown_thread")
	}
	if m.ArchiveID == "" {
		out.PartialReasons = append(out.PartialReasons, "legacy_ledger")
		return out, nil
	}
	store := s.Query()
	if store == nil || !s.monitorEnabled && !store.ReadOnly() {
		out.PartialReasons = append(out.PartialReasons, "collection_off")
	}
	if store == nil {
		return out, nil
	}
	// Read the page and its window totals from the same archive snapshot.
	tx, err := sqliteutil.BeginReadTx(ctx, store.readDB())
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if store.ReadOnly() {
		var tables int
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('usage_monitor_attempts','usage_monitor_retention')`).Scan(&tables)
		if err != nil {
			return out, err
		}
		if tables != 2 {
			out.PartialReasons = append(out.PartialReasons, "legacy_archive")
			return out, nil
		}
	}
	args := []any{id, m.ArchiveID, q.Provider, q.Generation, m.Revision}
	if err := out.readPage(ctx, tx, args, q); err != nil {
		return out, err
	}
	if err := out.readWindows(ctx, tx, args); err != nil {
		return out, err
	}
	if err := out.readTurns(ctx, tx, args); err != nil {
		return out, err
	}
	if out.Archived != out.Expected-out.Pending {
		out.PartialReasons = append(out.PartialReasons, "attempt_gap")
	}
	if out.ArchivedTools != out.ExpectedTools {
		out.PartialReasons = append(out.PartialReasons, "receipt_gap")
	}
	return out, nil
}

const monitorThreadSQL = ` FROM usage_monitor_attempts
 WHERE session_id=? AND archive_id=? AND provider=? AND generation=? AND attempt<=?`

func (out *MonitorHistory) readPage(ctx context.Context, tx *sql.Tx, args []any, q MonitorQuery) error {
	limit := normalizeLimit(q.Limit, 10, 50)
	query := `SELECT request_json,tools_json` + monitorThreadSQL
	if q.WindowID != nil {
		query += ` AND window_id=?`
		args = append(args, *q.WindowID)
	}
	if q.Before > 0 {
		query += ` AND attempt<?`
		args = append(args, q.Before)
	}
	rows, err := tx.QueryContext(ctx, query+` ORDER BY attempt DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if len(out.Requests) == limit {
			out.NextBefore = out.Requests[limit-1].ID
			break
		}
		var request, tools []byte
		if err := rows.Scan(&request, &tools); err != nil {
			return err
		}
		var r historyguard.RequestMetric
		var receipts []historyguard.ToolMetric
		if err := json.Unmarshal(request, &r); err != nil {
			return err
		}
		if err := json.Unmarshal(tools, &receipts); err != nil {
			return err
		}
		out.Requests = append(out.Requests, r)
		out.Tools = append(out.Tools, receipts...)
	}
	return rows.Err()
}

// Keep the expression identical to the index. Old rows without turn evidence
// are ungrouped; malformed JSON must not prevent opening an existing store.
const monitorTurnRefSQL = `CASE WHEN json_valid(request_json) THEN json_extract(request_json,'$.turn_ref') END`

// The cursor and window select rows, not the scope of a turn. Read all
// retained sends for just the turns on this page in the same transaction.
func (out *MonitorHistory) readTurns(ctx context.Context, tx *sql.Tx, args []any) error {
	refs := make(map[int64]bool)
	for _, r := range out.Requests {
		if r.TurnRef > 0 && !refs[r.TurnRef] {
			refs[r.TurnRef] = true
			args = append(args, r.TurnRef)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	query := `SELECT attempt, ` + monitorTurnRefSQL + `,
 json_extract(request_json,'$.status'), COALESCE(json_extract(request_json,'$.retry'),0),
 json_extract(request_json,'$.issue'),
 CASE WHEN tool_count>0 THEN (SELECT count(*) FROM json_each(tools_json)
 WHERE json_extract(value,'$.failed')=1) ELSE 0 END` + monitorThreadSQL +
		` AND ` + monitorTurnRefSQL + ` IN (?` + strings.Repeat(",?", len(refs)-1) + `)`
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	out.Turns = make(historyguard.MonitorTurns, len(refs))
	for rows.Next() {
		var r historyguard.RequestMetric
		var failed int
		var issue []byte
		if err := rows.Scan(&r.ID, &r.TurnRef, &r.Status, &r.Retry, &issue, &failed); err != nil {
			return err
		}
		if len(issue) > 0 {
			if err := json.Unmarshal(issue, &r.Issue); err != nil {
				return err
			}
		}
		out.Turns.Add(r, failed)
	}
	return rows.Err()
}

// Show whole-window trends for the windows on this page. Repeated windows on
// adjacent pages have identical denominators; only the request rows paginate.
func (out *MonitorHistory) readWindows(ctx context.Context, tx *sql.Tx, args []any) error {
	var cutoff int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(cutoff_ns),0) FROM usage_monitor_retention`).Scan(&cutoff); err != nil {
		return err
	}
	if cutoff > 0 {
		out.RetentionSince = time.Unix(0, cutoff).UnixMilli()
	}
	// Coverage includes off-page attempts, even for an empty filtered page.
	// Keep this scan on the narrow thread index; payloads and usage are only
	// needed for the (at most 50) distinct windows actually shown.
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(tool_count),0)`+monitorThreadSQL, args...).
		Scan(&out.Archived, &out.ArchivedTools); err != nil {
		return err
	}
	if len(out.Requests) == 0 {
		return nil
	}
	windows := make(map[int]bool)
	for _, r := range out.Requests {
		if !windows[r.WindowID] {
			windows[r.WindowID] = true
			args = append(args, r.WindowID)
		}
	}
	filter := ` AND window_id IN (?` + strings.Repeat(",?", len(windows)-1) + `)`
	rows, err := tx.QueryContext(ctx, `SELECT window_id,COUNT(*),SUM(tool_count),SUM(payload_bytes),SUM(eligible),
 COUNT(cache_read),COALESCE(SUM(reported_input),0),COALESCE(SUM(cache_read),0)`+monitorThreadSQL+filter+` GROUP BY window_id ORDER BY window_id DESC`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var w MonitorWindow
		if err := rows.Scan(&w.WindowID, &w.Attempts, &w.Tools, &w.PayloadBytes, &w.Eligible, &w.CacheReports, &w.ReportedInput, &w.CacheRead); err != nil {
			return err
		}
		out.Windows = append(out.Windows, w)
	}
	return rows.Err()
}
