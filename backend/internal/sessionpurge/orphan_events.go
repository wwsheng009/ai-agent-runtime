package sessionpurge

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

const orphanBatchSize = 500

type OrphanEventReport struct {
	Path            string    `json:"path"`
	Status          string    `json:"status"`
	Cutoff          time.Time `json:"cutoff"`
	CandidateJobs   int       `json:"candidate_jobs"`
	CandidateEvents int64     `json:"candidate_events"`
	DeletedJobs     int       `json:"deleted_jobs"`
	DeletedEvents   int64     `json:"deleted_events"`
	Batches         int       `json:"committed_batches"`
	MaxBatchMS      int64     `json:"max_batch_ms"`
	PeakWALBytes    int64     `json:"peak_wal_bytes"`
	FreePages       int64     `json:"free_pages"`
}

type eventGroup struct {
	id    string
	count int64
}

// PruneOrphanEvents never opens a job manager, guesses log paths or touches
// sessions. Close the planning connection before the second offline probe.
func PruneOrphanEvents(ctx context.Context, path string, opts Options) (OrphanEventReport, error) {
	opts = normalizeOptions(opts)
	r := OrphanEventReport{Path: path, Status: "blocked", Cutoff: opts.Now.Add(-opts.OlderThan)}
	if opts.OlderThan < 7*24*time.Hour {
		return r, fmt.Errorf("orphan event retention must be at least 7 days")
	}
	db, err := openRuntimeDB(path, true)
	if err != nil {
		return r, err
	}
	plan, err := orphanGroups(ctx, db, r.Cutoff, nil)
	db.Close()
	if err != nil {
		return r, err
	}
	r.CandidateJobs = len(plan)
	for _, group := range plan {
		r.CandidateEvents += group.count
	}
	if opts.DryRun {
		r.Status = "planned"
		return r, nil
	}
	if opts.BeforeWrite == nil {
		return r, fmt.Errorf("offline probe required")
	}
	if err := opts.BeforeWrite(); err != nil {
		return r, err
	}
	db, err = openRuntimeDB(path, false)
	if err != nil {
		return r, err
	}
	defer db.Close()
	r.Status = "partial"
	for len(plan) > 0 {
		start := time.Now()
		n := min(len(plan), orphanBatchSize)
		jobs, events, err := pruneEventBatch(ctx, db, r.Cutoff, plan[:n])
		if err != nil {
			return r, err
		}
		r.Batches++
		r.DeletedJobs += jobs
		r.DeletedEvents += events
		r.MaxBatchMS = max(r.MaxBatchMS, time.Since(start).Milliseconds())
		if wal, err := os.Stat(path + "-wal"); err == nil {
			r.PeakWALBytes = max(r.PeakWALBytes, wal.Size())
		}
		plan = plan[n:]
	}
	if err := db.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&r.FreePages); err != nil {
		return r, err
	}
	r.Status = "pruned"
	return r, nil
}

// Stream the (job_id,seq) index; timestamps must parse individually, even
// when MAX(created_at) would hide a malformed value or a zone offset.
func orphanGroups(ctx context.Context, q rowQueryer, cutoff time.Time, ids []string) ([]eventGroup, error) {
	query := `SELECT job_id, created_at FROM background_job_events e
		WHERE NOT EXISTS (SELECT 1 FROM background_jobs j WHERE j.id=e.job_id)`
	var args []interface{}
	if ids != nil {
		filter, values, err := idSetPredicate([]string{"job_id"}, ids)
		if err != nil {
			return nil, err
		}
		query += " AND " + filter
		args = values
	}
	rows, err := q.QueryContext(ctx, query+" ORDER BY job_id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []eventGroup
	var group eventGroup
	eligible := false
	for rows.Next() {
		var id, raw sql.NullString
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if id.String != group.id {
			if eligible {
				result = append(result, group)
			}
			group = eventGroup{id: id.String}
			eligible = strings.TrimSpace(group.id) != "" && utf8.ValidString(group.id)
		}
		group.count++
		if eligible {
			ts, ok := parseRuntimeTime(raw.String)
			eligible = ok && !ts.IsZero() && ts.Before(cutoff)
		}
	}
	if eligible {
		result = append(result, group)
	}
	return result, rows.Err()
}

func pruneEventBatch(ctx context.Context, db *sql.DB, cutoff time.Time, plan []eventGroup) (int, int64, error) {
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	ids := make([]string, 0, len(plan))
	expected := make(map[string]int64, len(plan))
	for _, group := range plan {
		ids = append(ids, group.id)
		expected[group.id] = group.count
	}
	groups, err := orphanGroups(ctx, tx, cutoff, ids)
	if err != nil {
		return 0, 0, err
	}
	ids = ids[:0]
	var count int64
	for _, group := range groups {
		if expected[group.id] == group.count {
			ids = append(ids, group.id)
			count += group.count
		}
	}
	affected, err := deleteRowsByIDs(ctx, tx, "background_job_events", []string{"job_id"}, ids)
	if err != nil {
		return 0, 0, err
	}
	if affected != count {
		return 0, 0, fmt.Errorf("unexpected orphan event count: got %d, expected %d", affected, count)
	}
	return len(ids), affected, tx.Commit()
}
