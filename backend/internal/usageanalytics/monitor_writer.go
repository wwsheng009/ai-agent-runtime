package usageanalytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
)

// The queue carries only local IDs. It never owns admission or copies event
// payloads. The next successful read repairs gaps within the ledger's tail.
type monitorLookup interface {
	ReadUsageMonitor(context.Context, string) (*historyguard.SessionMonitor, error)
}

type monitorWriter struct {
	mu     sync.Mutex
	ids    chan string
	queued map[string]bool
	done   chan struct{}
	closed bool
}

func (c *collector) startMonitorWriter(lookup monitorLookup) *monitorWriter {
	w := &monitorWriter{ids: make(chan string, 128), queued: make(map[string]bool), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		for id := range w.ids {
			w.mu.Lock()
			delete(w.queued, id)
			w.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			m, err := lookup.ReadUsageMonitor(ctx, id)
			cancel()
			if err == nil && m != nil && m.ArchiveID != "" {
				err = c.store.archiveMonitor(id, m)
			}
			if err != nil {
				c.reportWriteFailure("usage_monitor_attempts", err)
			}
		}
	}()
	return w
}

func (w *monitorWriter) enqueue(id string) {
	if w == nil || id == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.queued[id] {
		return
	}
	select {
	case w.ids <- id:
		w.queued[id] = true
	default:
		// Coverage compares archived attempts to ledger totals on every read.
	}
}

func (w *monitorWriter) close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.ids)
	}
	w.mu.Unlock()
	<-w.done
}

func (s *Store) archiveMonitor(id string, m *historyguard.SessionMonitor) error {
	tools := make(map[int64][]historyguard.ToolMetric)
	for _, tool := range m.Tools {
		if tool.RequestID > 0 {
			tools[tool.RequestID] = append(tools[tool.RequestID], tool)
		}
	}
	return s.withWriteTx(func(tx *sql.Tx) error {
		var through, cutoff int64
		err := tx.QueryRow(`SELECT
 COALESCE((SELECT through_attempt FROM usage_monitor_heads WHERE session_id=? AND archive_id=?),0),
 COALESCE((SELECT cutoff_ns FROM usage_monitor_retention WHERE id=1),0)`, id, m.ArchiveID).Scan(&through, &cutoff)
		if err != nil {
			return err
		}
		// Never advance past a concurrent pending attempt, and never resurrect
		// pruned rows by replaying a previously archived ledger snapshot.
		next := m.Revision
		for _, r := range m.Requests {
			if r.Status == "pending" {
				next = min(next, r.ID-1)
				continue
			}
			if r.ID <= through || r.ID > m.Revision || r.SentAt <= 0 || time.UnixMilli(r.SentAt).UnixNano() < cutoff {
				continue
			}
			if err := insertMonitorAttempt(tx, id, m.ArchiveID, r, tools[r.ID]); err != nil {
				return err
			}
		}
		if next <= through {
			return nil
		}
		_, err = tx.Exec(`INSERT INTO usage_monitor_heads(session_id, archive_id, through_attempt) VALUES(?,?,?)
ON CONFLICT(session_id, archive_id) DO UPDATE SET through_attempt=MAX(through_attempt,excluded.through_attempt)`, id, m.ArchiveID, next)
		return err
	})
}

func insertMonitorAttempt(tx *sql.Tx, id, archive string, r historyguard.RequestMetric, tools []historyguard.ToolMetric) error {
	request, err := json.Marshal(r)
	if err != nil {
		return err
	}
	receipts, err := json.Marshal(tools)
	if err != nil {
		return err
	}
	eligible := r.Status == "completed" && !r.Compact && !r.Prewarm
	var input, cached *int
	if eligible && r.UsageReported && r.Cached != nil && *r.Cached >= 0 && *r.Cached <= r.Input {
		input, cached = &r.Input, r.Cached
	}
	_, err = tx.Exec(`INSERT INTO usage_monitor_attempts
(session_id,archive_id,attempt,provider,generation,window_id,started_at_unix_nano,payload_bytes,
 eligible,reported_input,cache_read,request_json,tools_json,tool_count)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(session_id,archive_id,attempt) DO NOTHING`,
		id, archive, r.ID, r.Provider, r.Generation, r.WindowID, time.UnixMilli(r.SentAt).UnixNano(),
		r.Bytes, eligible, input, cached, string(request), string(receipts), len(tools))
	return err
}
