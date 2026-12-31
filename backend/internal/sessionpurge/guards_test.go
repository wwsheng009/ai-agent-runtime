package sessionpurge

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSplitStoreProtection(t *testing.T) {
	f := newPurgeFixture(t)
	p := f.paths
	root := t.TempDir()
	p.SessionLease = filepath.Join(root, "leases.sqlite")
	p.AgentRegistry = filepath.Join(root, "agents.sqlite")
	p.AgentMailbox = filepath.Join(root, "mail.sqlite")
	p.ProfileHistories = []string{filepath.Join(root, "profile.sqlite")}
	p.LegacyAgentControl, p.AgentControl = p.AgentControl, ""
	old := f.now.Add(-200 * time.Hour).Format(time.RFC3339)
	boundary := f.now.Add(-168 * time.Hour).Format(time.RFC3339)
	createSQL(t, p.SessionLease, []string{`CREATE TABLE session_actor_leases(session_id,expires_at,heartbeat_at)`})
	execSQL(t, p.SessionLease, `INSERT INTO session_actor_leases VALUES('beat',?,?),('invalid','?',?),('lease','2030-01-01T00:00:00Z',?)`, old, boundary, old, old)
	createSQL(t, p.AgentRegistry, []string{
		`CREATE TABLE agent_control_agents(session_id,parent_session_id,root_session_id,status,closed_at,updated_at)`,
		`CREATE TABLE agent_control_agent_wake_events(session_id,parent_session_id,root_session_id,created_at)`,
	})
	execSQL(t, p.AgentRegistry, `INSERT INTO agent_control_agents VALUES(NULL,'parent','root','active',NULL,?),('closed',NULL,NULL,'closed',?,?)`, old, boundary, boundary)
	execSQL(t, p.AgentRegistry, `INSERT INTO agent_control_agent_wake_events VALUES(NULL,NULL,'orphan-runtime',?)`, boundary)
	createSQL(t, p.AgentMailbox, []string{`CREATE TABLE agent_control_global_mailbox_records(session_id,created_at,updated_at)`})
	execSQL(t, p.AgentMailbox, `INSERT INTO agent_control_global_mailbox_records VALUES('mail',?,?)`, old, boundary)
	createSQL(t, p.ProfileHistories[0], []string{`CREATE TABLE sessions(id)`, `INSERT INTO sessions VALUES('orphan-cells')`})
	createSQL(t, p.History, []string{`CREATE TABLE session_purge_journal(session_id,state)`, `INSERT INTO session_purge_journal VALUES('orphan-usage','draining')`})
	execSQL(t, p.Runtime, `INSERT INTO session_events VALUES('broken',''), ('zone','2026-10-26T07:00:00-05:00')`)
	owners := []string{"parent", "root", "closed", "mail", "zone", "broken", "lease", "beat", "invalid"}
	for _, id := range owners {
		execSQL(t, p.History, `INSERT INTO sessions VALUES(?,?,NULL)`, id, old)
	}
	opts := Options{DryRun: true, IncludeOrphans: true, Now: f.now, OlderThan: 168 * time.Hour}
	dry, err := Run(context.Background(), p, opts)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"old-session", "old-team", "orphan-artifact"}, dry.CandidateSamples)
	require.Equal(t, 1, dry.ProtectionCounts["profile_owner"])
	require.Equal(t, 1, dry.ProtectionCounts["purge_in_progress"])
	opts.DryRun = false
	report, err := Run(context.Background(), p, opts)
	require.NoError(t, err)
	require.Equal(t, dry.CandidateSamples, report.CandidateSamples)
	require.Equal(t, int64(2), queryInt(t, p.LegacyAgentControl, `SELECT count(*) FROM agent_control_agents`))
	for _, id := range owners {
		require.Equal(t, int64(1), queryInt(t, p.History, `SELECT count(*) FROM sessions WHERE id=?`, id))
	}
}

func TestApplyRejectsStaleSessionPlan(t *testing.T) {
	f := newPurgeFixture(t)
	execSQL(t, f.paths.History, `ALTER TABLE sessions ADD COLUMN session_generation INTEGER DEFAULT 1`)
	opts := Options{Now: f.now, IncludeOrphans: true}
	ctx := context.Background()
	opts.BeforeWrite = func() error { return errors.New("in use") }
	_, err := Run(ctx, f.paths, opts)
	require.ErrorContains(t, err, "in use")
	opts.BeforeWrite = func() error {
		execSQL(t, f.paths.History, `UPDATE sessions SET session_generation=2 WHERE id='old-session'`)
		return nil
	}
	_, err = Run(ctx, f.paths, opts)
	require.ErrorContains(t, err, "ownership changed")
	opts.BeforeWrite = func() error {
		execSQL(t, f.paths.Runtime, `INSERT INTO session_actor_leases VALUES('old-session','2030-01-01T00:00:00Z',?)`, f.now.Format(time.RFC3339))
		return nil
	}
	_, err = Run(ctx, f.paths, opts)
	require.ErrorContains(t, err, "protection changed")
	require.Equal(t, int64(1), queryInt(t, f.paths.History, `SELECT count(*) FROM sessions WHERE id='old-session'`))
	require.Equal(t, int64(1), queryInt(t, f.paths.Runtime, `SELECT count(*) FROM session_events WHERE session_id='orphan-runtime'`))
}
