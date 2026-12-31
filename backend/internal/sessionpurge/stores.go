package sessionpurge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/background/jobfiles"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

const (
	artifactPurgeRetryPrefix = ".aicli-purge-retry-"
	artifactPurgeRetryAge    = time.Hour
)

type purgeRunner struct {
	ctx           context.Context
	db            *sql.DB
	tx            *sql.Tx
	dryRun        bool
	skipRowCounts bool
	result        *StoreResult
}

func (r *purgeRunner) queryer() rowQueryer {
	if r.tx != nil {
		return r.tx
	}
	return r.db
}

func (r *purgeRunner) execer() execer {
	if r.tx != nil {
		return r.tx
	}
	return r.db
}

func (r *purgeRunner) hasTable(table string) (bool, error) {
	return tableExists(r.ctx, r.queryer(), table)
}

func (r *purgeRunner) delete(table string, columns []string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if !r.dryRun && r.skipRowCounts {
		return r.deleteRows(table, columns, ids)
	}
	ok, err := r.hasTable(table)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	var rows int64
	if r.dryRun {
		rows, err = countRowsByIDs(r.ctx, r.queryer(), table, columns, ids)
	} else {
		rows, err = deleteRowsByIDs(r.ctx, r.execer(), table, columns, ids)
	}
	if err != nil {
		return err
	}
	r.result.Tables = append(r.result.Tables, TableResult{Table: table, Rows: rows})
	return nil
}

func (r *purgeRunner) queryIDs(table, idColumn string, filterColumns []string, ids []string) ([]string, error) {
	ok, err := r.hasTable(table)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return queryIDsByColumns(r.ctx, r.queryer(), table, idColumn, filterColumns, ids)
}

func (r *purgeRunner) deleteRows(table string, columns []string, ids []string) error {
	ok, err := r.hasTable(table)
	if err != nil || !ok {
		return err
	}
	rows, err := deleteRowsByIDs(r.ctx, r.execer(), table, columns, ids)
	if err != nil {
		return err
	}
	r.result.Tables = append(r.result.Tables, TableResult{Table: table, Rows: rows})
	return nil
}

func execAffected(ctx context.Context, e execer, query string, args ...interface{}) (int64, error) {
	result, err := e.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	affected, _ := result.RowsAffected()
	return affected, nil
}

func withStore(
	ctx context.Context,
	path string,
	opts Options,
	name string,
	fn func(*purgeRunner) error,
	afterCommit func() error,
) (StoreResult, error) {
	result := StoreResult{Name: name, Path: path}
	if strings.TrimSpace(path) == "" {
		result.Status = "absent"
		return result, nil
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			result.Status = "absent"
			return result, nil
		}
		result.Status = "failed"
		result.Error = err.Error()
		return result, err
	}
	db, err := openRuntimeDB(path, opts.DryRun)
	if err != nil {
		result.Status = "failed"
		result.Error = err.Error()
		return result, err
	}
	defer func() { _ = db.Close() }()

	var tx *sql.Tx
	if !opts.DryRun {
		tx, err = db.BeginTx(ctx, sqliteutil.WriteTxOptions)
		if err != nil {
			result.Status = "failed"
			result.Error = err.Error()
			return result, err
		}
	}
	runner := &purgeRunner{
		ctx:           ctx,
		db:            db,
		tx:            tx,
		dryRun:        opts.DryRun,
		skipRowCounts: opts.SkipRowCounts,
		result:        &result,
	}
	if err := fn(runner); err != nil {
		if tx != nil {
			_ = tx.Rollback()
		}
		result.Status = "failed"
		result.Error = err.Error()
		return result, err
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			result.Status = "failed"
			result.Error = err.Error()
			return result, err
		}
	}
	if afterCommit != nil {
		if err := afterCommit(); err != nil {
			result.Status = "failed"
			result.Error = err.Error()
			return result, err
		}
	}
	if opts.DryRun {
		result.Status = "planned"
	} else {
		result.Status = "pruned"
	}
	return result, nil
}

func purgeHistoryStore(ctx context.Context, path string, ids []string, opts Options) (StoreResult, error) {
	var artifactDirs []string
	root := artifactSessionRoot(path, opts.ArtifactSessionRoot)
	result, err := withStore(ctx, path, opts, "history", func(r *purgeRunner) error {
		// Re-read under BEGIN IMMEDIATE. A previously missing ID that now
		// has an owner is just as unsafe as a changed generation or TTL.
		if r.tx != nil && opts.expectedHistory != nil {
			history, err := readHistory(ctx, r.tx)
			if err != nil {
				return err
			}
			current := make(map[string]historySession, len(history))
			for _, session := range history {
				current[session.ID] = session
			}
			fenced := make(map[string]bool)
			if err := protectHistoryDB(ctx, r.tx, false, func(id, _ string) { fenced[id] = true }); err != nil {
				return err
			}
			for _, id := range ids {
				if current[id] != opts.expectedHistory[id] || fenced[id] {
					return fmt.Errorf("history ownership changed during scan; repeat dry-run")
				}
			}
		}
		// Drop the projection first so v10 need not re-inline messages about to be purged.
		if err := r.delete("session_prompt_messages", []string{"session_id"}, ids); err != nil {
			return err
		}
		if err := r.delete("session_messages", []string{"session_id"}, ids); err != nil {
			return err
		}
		if err := r.delete("sessions", []string{"id"}, ids); err != nil {
			return err
		}
		for _, sessionID := range ids {
			if sessionID == "." || sessionID == ".." || strings.ContainsAny(sessionID, `/\`) {
				continue
			}
			target := filepath.Join(root, sessionID)
			if !pathWithin(root, target) {
				continue
			}
			if _, err := os.Stat(target); err == nil {
				artifactDirs = append(artifactDirs, target)
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		r.result.ArtifactDirs = int64(len(artifactDirs))
		return nil
	}, nil)
	if err != nil || opts.DryRun {
		return result, err
	}
	if err := retireArtifactDirs(root, artifactDirs, opts.Now); err != nil {
		result.Status = "failed"
		result.Error = err.Error()
		return result, err
	}
	return result, nil
}

func artifactSessionRoot(historyPath, override string) string {
	root := strings.TrimSpace(override)
	if root != "" {
		return root
	}
	if strings.TrimSpace(historyPath) == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(historyPath), "session-artifacts")
}

func retireArtifactDirs(root string, dirs []string, now time.Time) error {
	var errs []error
	for index, dir := range dirs {
		if !pathWithin(root, dir) {
			errs = append(errs, fmt.Errorf("artifact directory escapes root: %s", dir))
			continue
		}
		marker := filepath.Join(root, fmt.Sprintf("%s%d-%d-%d", artifactPurgeRetryPrefix, now.UnixNano(), os.Getpid(), index))
		if err := os.Rename(dir, marker); err != nil {
			errs = append(errs, fmt.Errorf("quarantine session artifacts %s: %w", dir, err))
			continue
		}
		if err := os.RemoveAll(marker); err != nil {
			errs = append(errs, fmt.Errorf("remove quarantined session artifacts %s: %w", marker, err))
		}
	}
	return errors.Join(errs...)
}

func cleanupArtifactPurgeRetries(root string, now time.Time, minAge time.Duration) error {
	root = strings.TrimSpace(root)
	if root == "" {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if minAge <= 0 {
		minAge = artifactPurgeRetryAge
	}
	threshold := now.Add(-minAge)
	var errs []error
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), artifactPurgeRetryPrefix) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			errs = append(errs, fmt.Errorf("stat artifact retry %s: %w", entry.Name(), err))
			continue
		}
		if info.ModTime().After(threshold) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
			errs = append(errs, fmt.Errorf("remove artifact retry %s: %w", entry.Name(), err))
		}
	}
	return errors.Join(errs...)
}

func purgeRuntimeStore(ctx context.Context, path string, ids []string, opts Options) (StoreResult, error) {
	return withStore(ctx, path, opts, "runtime", func(r *purgeRunner) error {
		tables := []struct {
			name    string
			columns []string
		}{
			{"session_events", []string{"session_id"}},
			{"session_tool_receipts", []string{"session_id"}},
			{"cache_requests", []string{"session_id"}},
			{"session_runtime_state", []string{"session_id"}},
			{"agent_control_mailbox_records", []string{"session_id"}},
			{"session_actor_leases", []string{"session_id"}},
		}
		for _, table := range tables {
			if err := r.delete(table.name, table.columns, ids); err != nil {
				return err
			}
		}
		return nil
	}, nil)
}

// purgeCellsStore removes the TUI write-through cell cache for deleted
// sessions. Cells are rebuildable from history, so they follow the session
// cascade rather than carrying their own retention policy.
func purgeCellsStore(ctx context.Context, path string, ids []string, opts Options) (StoreResult, error) {
	return withStore(ctx, path, opts, "cells", func(r *purgeRunner) error {
		return r.delete("session_cells", []string{"session_id"}, ids)
	}, nil)
}

func purgeAnalyticsStore(ctx context.Context, path string, ids []string, opts Options) (StoreResult, error) {
	return withStore(ctx, path, opts, "analytics", func(r *purgeRunner) error {
		tables := []struct {
			name    string
			columns []string
		}{
			{"usage_requests", []string{"session_id"}},
			{"usage_sessions", []string{"session_id"}},
			{"usage_turns", []string{"session_id"}},
			{"usage_tool_calls", []string{"session_id"}},
			{"usage_session_turn_keys", []string{"session_id"}},
			{"usage_lsp_requests", []string{"session_id"}},
			{"usage_lsp_first_publish", []string{"session_id"}},
			{"usage_render_fence_drops", []string{"session_id"}},
			{"analytics_legacy_llm_requests", []string{"session_id"}},
			{"analytics_legacy_turns", []string{"session_id"}},
			{"analytics_legacy_sessions", []string{"session_id"}},
			{"usage_routes", []string{"session_id", "child_session_id"}},
			{"usage_subagents", []string{"parent_session_id", "child_session_id"}},
		}
		for _, table := range tables {
			if err := r.delete(table.name, table.columns, ids); err != nil {
				return err
			}
		}
		return nil
	}, nil)
}

func purgeArtifactsStore(ctx context.Context, path string, ids []string, opts Options) (StoreResult, error) {
	return withStore(ctx, path, opts, "artifacts", func(r *purgeRunner) error {
		checkpointIDs, err := r.queryIDs("checkpoints", "id", []string{"session_id"}, ids)
		if err != nil {
			return err
		}
		blobIDs, err := queryArtifactBlobIDs(r, ids)
		if err != nil {
			return err
		}
		if err := purgeArtifactIndex(r, ids); err != nil {
			return err
		}
		if err := r.delete("artifacts", []string{"session_id"}, ids); err != nil {
			return err
		}
		if err := r.delete("memory_entries", []string{"session_id"}, ids); err != nil {
			return err
		}
		if len(checkpointIDs) > 0 {
			if err := r.delete("checkpoint_files", []string{"checkpoint_id"}, checkpointIDs); err != nil {
				return err
			}
		}
		if err := r.delete("checkpoints", []string{"id"}, checkpointIDs); err != nil {
			return err
		}
		if len(blobIDs) > 0 {
			if err := deleteUnreferencedBlobs(r, blobIDs, checkpointIDs); err != nil {
				return err
			}
		}
		return nil
	}, nil)
}

func purgeArtifactIndex(r *purgeRunner, ids []string) error {
	q := r.queryer()
	external, err := hasColumn(r.ctx, q, "artifacts", "docid")
	if err != nil {
		return err
	}
	if external {
		// v6 AFTER DELETE removes the exact postings. Never DELETE from an
		// external-content FTS table directly as well.
		var ready bool
		err := q.QueryRowContext(r.ctx, `SELECT EXISTS(
			SELECT 1 FROM sqlite_master WHERE type='trigger' AND tbl_name='artifacts' AND name='artifacts_fts_ad'
		) AND EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='artifacts_fts')`).Scan(&ready)
		if err != nil {
			return err
		}
		if !ready {
			return fmt.Errorf("artifact external index or delete trigger missing")
		}
		return nil
	}
	if ok, err := r.hasTable("artifacts_fts"); err != nil || !ok {
		return err
	}
	// v5 has independent, undated copies. Only remove copies whose artifact
	// and session both match a row about to be deleted.
	predicate, args, err := idSetPredicate([]string{"session_id"}, ids)
	if err != nil {
		return err
	}
	where := ` FROM artifacts_fts WHERE ` + predicate + ` AND EXISTS (
		SELECT 1 FROM artifacts a WHERE a.id=artifacts_fts.id AND a.session_id=artifacts_fts.session_id)`
	var rows int64
	if r.dryRun {
		err = q.QueryRowContext(r.ctx, "SELECT count(*)"+where, args...).Scan(&rows)
	} else {
		rows, err = execAffected(r.ctx, r.execer(), "DELETE"+where, args...)
	}
	if err != nil {
		return fmt.Errorf("purge legacy artifact index: %w", err)
	}
	r.result.Tables = append(r.result.Tables, TableResult{Table: "artifacts_fts", Rows: rows})
	return nil
}

func queryArtifactBlobIDs(r *purgeRunner, ids []string) ([]string, error) {
	if ok, err := r.hasTable("checkpoint_files"); err != nil || !ok {
		return nil, err
	}
	if ok, err := r.hasTable("checkpoints"); err != nil || !ok {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	predicate, args, err := idSetPredicate([]string{"session_id"}, ids)
	if err != nil {
		return nil, err
	}
	query := fmt.Sprintf(`
		SELECT DISTINCT before_blob_id FROM checkpoint_files
		WHERE checkpoint_id IN (SELECT id FROM checkpoints WHERE %s)
		  AND before_blob_id IS NOT NULL AND before_blob_id <> ''
		UNION
		SELECT DISTINCT after_blob_id FROM checkpoint_files
		WHERE checkpoint_id IN (SELECT id FROM checkpoints WHERE %s)
		  AND after_blob_id IS NOT NULL AND after_blob_id <> ''
	`, predicate, predicate)
	queryArgs := append(append([]interface{}{}, args...), args...)
	return queryStringIDs(r.ctx, r.queryer(), query, queryArgs...)
}

func deleteUnreferencedBlobs(r *purgeRunner, blobIDs []string, checkpointIDs []string) error {
	if len(blobIDs) == 0 {
		return nil
	}
	ok, err := r.hasTable("blobs")
	if err != nil || !ok {
		return err
	}
	var total int64
	candidateCheckpoints := make(map[string]struct{}, len(checkpointIDs))
	for _, checkpointID := range checkpointIDs {
		candidateCheckpoints[checkpointID] = struct{}{}
	}
	predicate, args, err := idSetPredicate([]string{"id"}, blobIDs)
	if err != nil {
		return err
	}
	if r.dryRun {
		refPredicate, refArgs, err := idSetPredicate([]string{"before_blob_id", "after_blob_id"}, blobIDs)
		if err != nil {
			return err
		}
		rows, err := r.queryer().QueryContext(r.ctx, fmt.Sprintf(`
				SELECT before_blob_id, after_blob_id, checkpoint_id
				FROM checkpoint_files
				WHERE %s
			`, refPredicate), refArgs...)
		if err != nil {
			return err
		}
		chunkSet := make(map[string]struct{}, len(blobIDs))
		for _, id := range blobIDs {
			chunkSet[id] = struct{}{}
		}
		blocked := make(map[string]struct{})
		for rows.Next() {
			var before, after, checkpointID sql.NullString
			if err := rows.Scan(&before, &after, &checkpointID); err != nil {
				_ = rows.Close()
				return err
			}
			if _, candidateCheckpoint := candidateCheckpoints[checkpointID.String]; candidateCheckpoint {
				continue
			}
			for _, value := range []string{before.String, after.String} {
				if _, inChunk := chunkSet[value]; inChunk {
					blocked[value] = struct{}{}
				}
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, id := range blobIDs {
			if _, isBlocked := blocked[id]; !isBlocked {
				total++
			}
		}
	} else {
		affected, err := execAffected(r.ctx, r.execer(), fmt.Sprintf(`
			DELETE FROM blobs
			WHERE %s
			  AND NOT EXISTS (
				SELECT 1 FROM checkpoint_files cf
				WHERE cf.before_blob_id = blobs.id OR cf.after_blob_id = blobs.id
			  )
		`, predicate), args...)
		if err != nil {
			return err
		}
		total += affected
	}
	r.result.Tables = append(r.result.Tables, TableResult{Table: "blobs", Rows: total, Detail: "unreferenced only"})
	return nil
}

func purgeAgentControlStore(ctx context.Context, path string, ids []string, opts Options) (StoreResult, error) {
	return withStore(ctx, path, opts, "agent-control", func(r *purgeRunner) error {
		agentIDs, err := r.queryIDs("agent_control_agents", "agent_id", []string{"session_id"}, ids)
		if err != nil {
			return err
		}
		if len(agentIDs) > 0 {
			if err := r.delete("agent_control_agent_wake_events", []string{"agent_id"}, agentIDs); err != nil {
				return err
			}
		}
		if err := r.delete("agent_control_agent_wake_events", []string{"session_id"}, ids); err != nil {
			return err
		}
		if err := r.delete("agent_control_agents", []string{"session_id"}, ids); err != nil {
			return err
		}
		if err := r.delete("agent_control_global_mailbox_records", []string{"session_id"}, ids); err != nil {
			return err
		}
		return nil
	}, nil)
}

func purgeBackgroundStore(ctx context.Context, path, logDir string, ids []string, opts Options) (StoreResult, error) {
	var files []jobfiles.Files
	return withStore(ctx, path, opts, "background", func(r *purgeRunner) error {
		ok, err := r.hasTable("background_jobs")
		if err != nil || !ok || len(ids) == 0 {
			return err
		}
		predicate, args, err := idSetPredicate([]string{"session_id"}, ids)
		if err != nil {
			return err
		}
		// Read only files belonging to the rows selected in this transaction.
		// Older schemas may have no file metadata. Never guess from a directory scan.
		columns := "id, status, '', ''"
		if !r.dryRun && logDir != "" {
			var count int
			if err := r.queryer().QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('background_jobs')
				WHERE name IN ('log_path','metadata_json')`).Scan(&count); err != nil {
				return err
			}
			if count == 2 {
				columns = "id, status, COALESCE(log_path,''), COALESCE(metadata_json,'')"
			}
		}
		rows, err := r.queryer().QueryContext(ctx, "SELECT "+columns+" FROM background_jobs WHERE "+predicate, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		var jobIDs []string
		for rows.Next() {
			var f jobfiles.Files
			var status, metadata string
			if err := rows.Scan(&f.ID, &status, &f.Log, &metadata); err != nil {
				return err
			}
			// A job may have started after the candidate protection pass.
			if !isTerminalBackgroundStatus(status) {
				return fmt.Errorf("background job %s is still active", f.ID)
			}
			jobIDs = append(jobIDs, f.ID)
			if f.Log != "" || metadata != "" {
				_ = json.Unmarshal([]byte(metadata), &f)
				files = append(files, f)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := r.delete("background_job_events", []string{"job_id"}, jobIDs); err != nil {
			return err
		}
		return r.delete("background_jobs", []string{"id"}, jobIDs)
	}, func() error {
		var failures []error
		for _, f := range files {
			if err := f.Remove(logDir); err != nil {
				failures = append(failures, err)
			}
		}
		return errors.Join(failures...)
	})
}

func purgeScheduleStore(ctx context.Context, path string, ids []string, opts Options) (StoreResult, error) {
	return withStore(ctx, path, opts, "schedule", func(r *purgeRunner) error {
		taskIDs, err := r.queryIDs("schedule_tasks", "id", []string{"session_id", "created_by_session_id"}, ids)
		if err != nil {
			return err
		}
		if len(taskIDs) > 0 {
			if err := r.delete("schedule_delivery_history", []string{"schedule_id"}, taskIDs); err != nil {
				return err
			}
			if err := r.delete("schedule_delivery_intents", []string{"schedule_id"}, taskIDs); err != nil {
				return err
			}
			if err := r.delete("schedule_pending_messages", []string{"schedule_id"}, taskIDs); err != nil {
				return err
			}
			if err := r.delete("schedule_job_runs", []string{"schedule_id"}, taskIDs); err != nil {
				return err
			}
		}
		if err := r.delete("schedule_pending_messages", []string{"session_id"}, ids); err != nil {
			return err
		}
		if err := r.delete("schedule_job_runs", []string{"session_id"}, ids); err != nil {
			return err
		}
		if err := r.delete("schedule_tasks", []string{"id"}, taskIDs); err != nil {
			return err
		}
		return nil
	}, nil)
}

func purgeTeamStore(ctx context.Context, path string, ids []string, opts Options) (StoreResult, error) {
	return withStore(ctx, path, opts, "team", func(r *purgeRunner) error {
		teamIDs, err := queryTeamRunIDsByLeadSession(r, ids)
		if err != nil {
			return err
		}
		if len(teamIDs) > 0 {
			for _, table := range []string{
				"team_run_events",
				"team_run_path_claims",
				"team_run_mailbox_receipts",
			} {
				if err := r.delete(table, []string{"run_id"}, teamIDs); err != nil {
					return err
				}
			}
			for _, table := range []string{
				"agent_control_task_graph_events",
				"agent_control_task_dependencies",
				"agent_control_task_records",
				"agent_control_mailbox_records",
			} {
				if err := r.delete(table, []string{"team_id"}, teamIDs); err != nil {
					return err
				}
			}
			if err := r.delete("agent_control_wake_events", []string{"team_id"}, teamIDs); err != nil {
				return err
			}
			if err := r.delete("team_run_workers", []string{"run_id"}, teamIDs); err != nil {
				return err
			}
			if err := r.delete("team_run_owner_leases", []string{"run_id"}, teamIDs); err != nil {
				return err
			}
			for _, table := range []string{
				"team_run_operations",
				"team_run_gates",
				"team_run_budget_state",
				"team_run_usage",
				"team_run_artifacts",
			} {
				if err := r.delete(table, []string{"run_id"}, teamIDs); err != nil {
					return err
				}
			}
			if err := r.delete("team_runs", []string{"id"}, teamIDs); err != nil {
				return err
			}
		}
		if err := r.delete("team_run_workers", []string{"session_id"}, ids); err != nil {
			return err
		}
		if err := r.delete("agent_control_task_records", []string{"session_id"}, ids); err != nil {
			return err
		}
		if err := r.delete("agent_control_wake_events", []string{"session_id"}, ids); err != nil {
			return err
		}
		if err := r.delete("agent_control_mailbox_records", []string{"session_id"}, ids); err != nil {
			return err
		}
		return nil
	}, nil)
}

func queryTeamRunIDsByLeadSession(r *purgeRunner, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ok, err := r.hasTable("team_runs")
	if err != nil || !ok {
		return nil, err
	}
	predicate, args, err := idSetPredicate([]string{"json_extract(config_snapshot_json, '$.config.lead_session_id')"}, ids)
	if err != nil {
		return nil, err
	}
	query := `
		SELECT DISTINCT id
		FROM team_runs
		WHERE json_valid(config_snapshot_json) AND (` + predicate + `)
	`
	values, err := queryStringIDs(r.ctx, r.queryer(), query, args...)
	if err != nil {
		return nil, fmt.Errorf("query team_runs lead sessions: %w", err)
	}
	return values, nil
}
