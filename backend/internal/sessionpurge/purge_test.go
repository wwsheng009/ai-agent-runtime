package sessionpurge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBackgroundFilesRemovedOnlyAfterPurgeCommit(t *testing.T) {
	ctx := context.Background()
	fixture := newPurgeFixture(t)
	path := fixture.paths.Background
	logDir := t.TempDir()
	fixture.paths.BackgroundLogDir = logDir
	execSQL(t, path, "ALTER TABLE background_jobs ADD COLUMN log_path TEXT")
	execSQL(t, path, "ALTER TABLE background_jobs ADD COLUMN metadata_json TEXT")
	var old, active []string
	for _, id := range []string{"job-old", "job-running"} {
		base := filepath.Join(logDir, id)
		paths := []string{base + ".log", base + ".ps1", base + ".status", base + ".status.heartbeat"}
		for _, file := range paths {
			require.NoError(t, os.WriteFile(file, []byte("data"), 0o600))
		}
		meta, err := json.Marshal(map[string]string{
			"runner_path": paths[1], "status_path": paths[2], "heartbeat_path": paths[3],
		})
		require.NoError(t, err)
		execSQL(t, path, "UPDATE background_jobs SET log_path=?, metadata_json=? WHERE id=?", paths[0], string(meta), id)
		if id == "job-old" {
			old = paths
		} else {
			active = paths
		}
	}
	opts := Options{Now: fixture.now, OlderThan: 30 * 24 * time.Hour, DryRun: true}
	_, err := Run(ctx, fixture.paths, opts)
	require.NoError(t, err)
	for _, file := range old {
		require.FileExists(t, file)
	}
	opts.DryRun = false
	execSQL(t, path, `CREATE TRIGGER reject_delete BEFORE DELETE ON background_jobs
		BEGIN SELECT RAISE(ABORT, 'keep files'); END`)
	_, err = purgeBackgroundStore(ctx, path, logDir, []string{"old-session"}, opts)
	require.ErrorContains(t, err, "keep files")
	for _, file := range old {
		require.FileExists(t, file)
	}
	execSQL(t, path, "DROP TRIGGER reject_delete")
	_, err = purgeBackgroundStore(ctx, path, logDir, []string{"background-protected"}, opts)
	require.ErrorContains(t, err, "still active")
	opts.FastCandidates = true
	_, err = Run(ctx, fixture.paths, opts)
	require.NoError(t, err)
	for _, file := range old {
		require.NoFileExists(t, file)
	}
	for _, file := range active {
		require.FileExists(t, file)
	}
}

func TestRunPurgesAcrossRelatedStoresWithProtection(t *testing.T) {
	fixture := newPurgeFixture(t)
	opts := Options{
		OlderThan:      30 * 24 * time.Hour,
		IncludeOrphans: true,
		IncludeTeam:    true,
		DryRun:         true,
		Now:            fixture.now,
	}

	dryReport, err := Run(context.Background(), fixture.paths, opts)
	require.NoError(t, err)
	require.Equal(t, "planned", dryReport.Status)
	require.Equal(t, 6, dryReport.CandidateCount, "old-session/orphan-runtime/orphan-cells/orphan-usage/orphan-artifact/old-team")
	require.Equal(t, 7, dryReport.ProtectedCandidates)
	require.Contains(t, dryReport.CandidateSamples, "old-session")
	require.Contains(t, dryReport.CandidateSamples, "orphan-runtime")
	require.Contains(t, dryReport.CandidateSamples, "orphan-cells")
	require.Contains(t, dryReport.CandidateSamples, "orphan-usage")
	require.Contains(t, dryReport.CandidateSamples, "orphan-artifact")
	require.Contains(t, dryReport.CandidateSamples, "old-team")
	require.Equal(t, int64(1), queryInt(t, fixture.paths.History, `SELECT COUNT(*) FROM sessions WHERE id='old-session'`))
	require.Equal(t, int64(1), queryInt(t, fixture.paths.Runtime, `SELECT COUNT(*) FROM session_events WHERE session_id='old-session'`))
	require.Equal(t, int64(1), queryInt(t, fixture.paths.Artifacts, `SELECT COUNT(*) FROM blobs WHERE id='blob-old'`))

	opts.DryRun = false
	applyReport, err := Run(context.Background(), fixture.paths, opts)
	require.NoError(t, err)
	require.Equal(t, "pruned", applyReport.Status)
	require.NotEmpty(t, applyReport.Stores)

	// history 级联
	require.Zero(t, queryInt(t, fixture.paths.History, `SELECT COUNT(*) FROM sessions WHERE id='old-session'`))
	require.Zero(t, queryInt(t, fixture.paths.History, `SELECT COUNT(*) FROM session_messages WHERE session_id='old-session'`))
	require.Zero(t, queryInt(t, fixture.paths.History, `SELECT COUNT(*) FROM session_prompt_messages WHERE session_id='old-session'`))
	require.Zero(t, queryInt(t, fixture.paths.History, `SELECT COUNT(*) FROM sessions WHERE id='old-team'`))

	// cells 级联：缓存跟随会话删除，但其它会话的 cell 保留。
	require.Zero(t, queryInt(t, fixture.paths.Cells, `SELECT COUNT(*) FROM session_cells WHERE session_id='old-session'`))
	require.Zero(t, queryInt(t, fixture.paths.Cells, `SELECT COUNT(*) FROM session_cells WHERE session_id='orphan-cells'`))
	require.Equal(t, int64(1), queryInt(t, fixture.paths.Cells, `SELECT COUNT(*) FROM session_cells WHERE session_id='recent-session'`))

	// runtime 级联
	for _, table := range []string{
		"session_events", "session_tool_receipts", "cache_requests",
		"session_runtime_state", "agent_control_mailbox_records",
	} {
		require.Zero(t, queryInt(t, fixture.paths.Runtime, `SELECT COUNT(*) FROM `+table+` WHERE session_id='old-session'`), table)
	}
	require.Zero(t, queryInt(t, fixture.paths.Runtime, `SELECT COUNT(*) FROM session_events WHERE session_id='orphan-runtime'`))
	require.Equal(t, int64(1), queryInt(t, fixture.paths.Runtime, `SELECT COUNT(*) FROM session_runtime_state WHERE session_id='recent-orphan'`))

	// analytics 级联
	require.Zero(t, queryInt(t, fixture.paths.UsageAnalytics, `SELECT COUNT(*) FROM usage_sessions WHERE session_id='old-session'`))
	require.Zero(t, queryInt(t, fixture.paths.UsageAnalytics, `SELECT COUNT(*) FROM usage_sessions WHERE session_id='orphan-usage'`))
	require.Zero(t, queryInt(t, fixture.paths.UsageAnalytics, `SELECT COUNT(*) FROM usage_requests WHERE session_id='old-session'`))
	require.Zero(t, queryInt(t, fixture.paths.UsageAnalytics, `SELECT COUNT(*) FROM usage_subagents WHERE child_session_id='old-session'`))
	require.Zero(t, queryInt(t, fixture.paths.UsageAnalytics, `SELECT COUNT(*) FROM usage_subagents WHERE parent_session_id='old-session'`))

	// artifacts 级联：旧 checkpoint/blob 删除，共享 blob 保留
	require.Zero(t, queryInt(t, fixture.paths.Artifacts, `SELECT COUNT(*) FROM artifacts WHERE session_id='old-session'`))
	require.Zero(t, queryInt(t, fixture.paths.Artifacts, `SELECT COUNT(*) FROM artifacts WHERE session_id='orphan-artifact'`))
	require.Zero(t, queryInt(t, fixture.paths.Artifacts, `SELECT COUNT(*) FROM checkpoints WHERE id='cp-old'`))
	require.Zero(t, queryInt(t, fixture.paths.Artifacts, `SELECT COUNT(*) FROM blobs WHERE id='blob-old'`))
	require.Equal(t, int64(1), queryInt(t, fixture.paths.Artifacts, `SELECT COUNT(*) FROM blobs WHERE id='blob-shared'`))
	require.Equal(t, int64(1), queryInt(t, fixture.paths.Artifacts, `SELECT COUNT(*) FROM checkpoints WHERE id='cp-recent'`))

	// agent-control 级联
	require.Zero(t, queryInt(t, fixture.paths.AgentControl, `SELECT COUNT(*) FROM agent_control_agents WHERE agent_id='a-old'`))
	require.Zero(t, queryInt(t, fixture.paths.AgentControl, `SELECT COUNT(*) FROM agent_control_agent_wake_events WHERE agent_id='a-old'`))
	require.Equal(t, int64(1), queryInt(t, fixture.paths.AgentControl, `SELECT COUNT(*) FROM agent_control_agents WHERE agent_id='a-child'`))

	// background 级联
	require.Zero(t, queryInt(t, fixture.paths.Background, `SELECT COUNT(*) FROM background_jobs WHERE id='job-old'`))
	require.Zero(t, queryInt(t, fixture.paths.Background, `SELECT COUNT(*) FROM background_job_events WHERE job_id='job-old'`))
	require.Equal(t, int64(1), queryInt(t, fixture.paths.Background, `SELECT COUNT(*) FROM background_jobs WHERE id='job-running'`))

	// schedule 级联
	require.Zero(t, queryInt(t, fixture.paths.Schedule, `SELECT COUNT(*) FROM schedule_tasks WHERE id='task-old'`))
	require.Zero(t, queryInt(t, fixture.paths.Schedule, `SELECT COUNT(*) FROM schedule_delivery_history WHERE schedule_id='task-old'`))
	require.Zero(t, queryInt(t, fixture.paths.Schedule, `SELECT COUNT(*) FROM schedule_delivery_intents WHERE schedule_id='task-old'`))
	require.Zero(t, queryInt(t, fixture.paths.Schedule, `SELECT COUNT(*) FROM schedule_pending_messages WHERE session_id='old-session'`))
	require.Equal(t, int64(1), queryInt(t, fixture.paths.Schedule, `SELECT COUNT(*) FROM schedule_tasks WHERE id='task-protected'`))

	// team 级联
	require.Zero(t, queryInt(t, fixture.paths.Team, `SELECT COUNT(*) FROM team_runs WHERE id='team-old'`))
	require.Zero(t, queryInt(t, fixture.paths.Team, `SELECT COUNT(*) FROM team_run_events WHERE run_id='team-old'`))
	require.Zero(t, queryInt(t, fixture.paths.Team, `SELECT COUNT(*) FROM team_run_workers WHERE session_id='old-team'`))
	require.Zero(t, queryInt(t, fixture.paths.Team, `SELECT COUNT(*) FROM team_run_workers WHERE run_id='team-old'`))
	require.Zero(t, queryInt(t, fixture.paths.Team, `SELECT COUNT(*) FROM team_run_owner_leases WHERE run_id='team-old'`))
	require.Equal(t, int64(1), queryInt(t, fixture.paths.Team, `SELECT COUNT(*) FROM team_runs WHERE id='team-lease-protected'`))
	require.Equal(t, int64(1), queryInt(t, fixture.paths.Team, `SELECT COUNT(*) FROM team_runs WHERE id='team-protected'`))

	// 保护会话一律保留
	for _, sessionID := range []string{
		"protected-session", "leased-session", "background-protected",
		"schedule-protected", "agent-parent", "team-protected", "lease-protected",
	} {
		require.Equal(t, int64(1), queryInt(t, fixture.paths.History, `SELECT COUNT(*) FROM sessions WHERE id='`+sessionID+`'`), sessionID)
	}

	// 幂等：第二次 apply 不应报错，也不应再有可删候选。
	secondReport, err := Run(context.Background(), fixture.paths, opts)
	require.NoError(t, err)
	require.Zero(t, secondReport.CandidateCount)
}

func TestRunSkipsTeamStoreByDefault(t *testing.T) {
	fixture := newPurgeFixture(t)
	report, err := Run(context.Background(), fixture.paths, Options{
		OlderThan:      30 * 24 * time.Hour,
		IncludeOrphans: true,
		IncludeTeam:    false,
		DryRun:         true,
		Now:            fixture.now,
	})
	require.NoError(t, err)
	require.Contains(t, report.Warnings, "team store skipped; pass --include-team to include teams/teammates")
	require.Contains(t, report.CandidateSamples, "old-team")
	for _, store := range report.Stores {
		require.NotEqual(t, "team", store.Name)
	}
}

func TestRunFastApplyProtectsRecentActivityWithoutOrphanScan(t *testing.T) {
	fixture := newPurgeFixture(t)
	recent := fixture.now.Add(-time.Hour).Format(time.RFC3339Nano)
	execSQL(t, fixture.paths.Runtime, `INSERT INTO session_runtime_state (session_id, status, updated_at) VALUES ('fast-recent', 'idle', ?)`, recent)
	execSQL(t, fixture.paths.Runtime, `INSERT INTO session_events (session_id, created_at) VALUES ('fast-recent', ?)`, recent)
	execSQL(t, fixture.paths.History, `INSERT INTO sessions (id, updated_at, expires_at) VALUES ('fast-recent', ?, NULL)`, fixture.now.Add(-30*24*time.Hour).Format(time.RFC3339Nano))

	report, err := Run(context.Background(), fixture.paths, Options{
		OlderThan:      7 * 24 * time.Hour,
		IncludeOrphans: true,
		IncludeTeam:    true,
		DryRun:         false,
		FastCandidates: true,
		Profile:        true,
		Now:            fixture.now,
	})
	require.NoError(t, err)
	require.Equal(t, "pruned", report.Status)
	require.True(t, report.FastCandidates)
	require.Contains(t, report.TimingsMS, "protection_recent")
	require.Zero(t, report.OrphanCandidates)
	require.Equal(t, int64(1), queryInt(t, fixture.paths.History, `SELECT COUNT(*) FROM sessions WHERE id='fast-recent'`))
	require.Zero(t, queryInt(t, fixture.paths.History, `SELECT COUNT(*) FROM sessions WHERE id='old-session'`))
	require.Zero(t, queryInt(t, fixture.paths.Runtime, `SELECT COUNT(*) FROM session_events WHERE session_id='old-session'`))
	require.Equal(t, int64(1), queryInt(t, fixture.paths.Runtime, `SELECT COUNT(*) FROM session_runtime_state WHERE session_id='recent-orphan'`))
}

func TestRunCleansStaleArtifactRetryMarkersWithoutCandidates(t *testing.T) {
	root := t.TempDir()
	stale := filepath.Join(root, artifactPurgeRetryPrefix+"stale")
	require.NoError(t, os.MkdirAll(stale, 0o755))
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(stale, now.Add(-2*artifactPurgeRetryAge), now.Add(-2*artifactPurgeRetryAge)))

	report, err := Run(context.Background(), Paths{}, Options{
		OlderThan:           30 * 24 * time.Hour,
		IncludeOrphans:      true,
		DryRun:              false,
		Now:                 now,
		ArtifactSessionRoot: root,
	})
	require.NoError(t, err)
	require.Zero(t, report.CandidateCount)
	require.NoDirExists(t, stale)
}
