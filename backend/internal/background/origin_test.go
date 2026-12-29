package background

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestJobOriginContextRoundTrip(t *testing.T) {
	origin := JobOrigin{
		RootScopeID:        "root",
		ParentSessionID:    "sess",
		ParentTurnID:       "turn",
		ParentEpisodeID:    "ep",
		SettlementID:       "settle",
		SettlementCohortID: "cohort",
		FinalizationPolicy: string(JobPolicyRequired),
	}
	ctx := WithJobOrigin(context.Background(), origin)
	require.Equal(t, origin, JobOriginFromContext(ctx))
}

func TestJobMailboxTerminalEvents(t *testing.T) {
	for _, event := range []string{"completed", "failed", "timed_out", "cancelled", "canceled", "interrupted", "expired", "abandoned", "orphaned", "scheduler_stuck", "recovered_pending_ignored"} {
		require.True(t, IsTerminalJobEvent(event), event)
	}
	for _, event := range []string{"output", "running", "queued", MonitorCheckEventType, "process_created", "recovery_scheduled"} {
		require.False(t, IsTerminalJobEvent(event), event)
	}
}

func TestPromoteShellRejectsWrongOwnerAndPreservesTerminal(t *testing.T) {
	ctx := context.Background()
	managed := &managedJob{info: Job{ID: "job", SessionID: "parent", Status: StatusRunning}}
	manager := &Manager{jobs: map[string]*managedJob{"job": managed}}
	origin := JobOrigin{ParentSessionID: "other", ParentTurnID: "turn", ParentEpisodeID: "episode", FinalizationPolicy: "required"}
	_, err := manager.PromoteShell(ctx, "job", origin)
	require.Error(t, err)
	origin.ParentSessionID = "parent"
	managed.info.Status = StatusCompleted
	job, err := manager.PromoteShell(ctx, "job", origin)
	require.NoError(t, err)
	require.Equal(t, StatusCompleted, job.Status)
	require.Empty(t, JobOriginFromMetadata(job.Metadata))
	jobs, err := manager.ListJobs(ctx, JobFilter{SessionID: "parent", RequiredTurnID: "turn"})
	require.NoError(t, err)
	require.Empty(t, jobs)
}

func TestPromoteShellSetsWaitBudgetOnlyOnFirstAutomaticPromotion(t *testing.T) {
	origin := JobOrigin{ParentSessionID: "parent", ParentTurnID: "turn", ParentEpisodeID: "episode", FinalizationPolicy: "required"}
	explicit := make(map[string]any)
	ApplyJobOrigin(explicit, origin)
	manager := &Manager{jobs: map[string]*managedJob{
		"shell":    {info: Job{ID: "shell", SessionID: "parent", Status: StatusRunning}},
		"explicit": {info: Job{ID: "explicit", SessionID: "parent", Status: StatusRunning, Metadata: explicit}},
	}}
	before := time.Now()
	job, err := manager.PromoteShell(t.Context(), "shell", origin)
	require.NoError(t, err)
	until, err := time.Parse(time.RFC3339Nano, job.Metadata[JobMetadataShellWaitUntil].(string))
	require.NoError(t, err)
	require.False(t, until.Before(before.Add(5*time.Minute)))
	require.False(t, until.After(time.Now().Add(5*time.Minute)))
	retry, err := manager.PromoteShell(t.Context(), "shell", origin)
	require.NoError(t, err)
	require.Equal(t, job.Metadata, retry.Metadata)
	require.Equal(t, StatusRunning, retry.Status)
	required, err := manager.PromoteShell(t.Context(), "explicit", origin)
	require.NoError(t, err)
	require.NotContains(t, required.Metadata, JobMetadataShellWaitUntil)
}

func TestSubmitShellPersistsJobOrigin(t *testing.T) {
	manager := NewManager(Config{})
	t.Cleanup(func() { require.NoError(t, manager.Close()) })

	ctx := WithJobOrigin(context.Background(), JobOrigin{
		RootScopeID:        "root",
		ParentSessionID:    "sess",
		ParentTurnID:       "turn-origin",
		ParentEpisodeID:    "ep-origin",
		SettlementID:       "settle-origin",
		SettlementCohortID: "cohort-origin",
		FinalizationPolicy: string(JobPolicyDetached),
	})
	job, err := manager.SubmitShell(ctx, "sess", BackgroundTaskArgs{Command: shellEchoCommand("origin")})
	require.NoError(t, err)
	require.NotNil(t, job)

	origin := JobOriginFromMetadata(job.Metadata)
	require.Equal(t, "root", origin.RootScopeID)
	require.Equal(t, "sess", origin.ParentSessionID)
	require.Equal(t, "turn-origin", origin.ParentTurnID)
	require.Equal(t, "ep-origin", origin.ParentEpisodeID)
	require.Equal(t, string(JobPolicyDetached), origin.FinalizationPolicy)
}

func TestSubmitShellWithoutOriginKeepsLegacyMetadata(t *testing.T) {
	manager := NewManager(Config{})
	t.Cleanup(func() { require.NoError(t, manager.Close()) })

	job, err := manager.SubmitShell(context.Background(), "sess-legacy", BackgroundTaskArgs{Command: shellEchoCommand("legacy")})
	require.NoError(t, err)
	require.NotNil(t, job)
	require.Empty(t, JobOriginFromMetadata(job.Metadata).ParentTurnID)
	require.Empty(t, JobOriginFromMetadata(job.Metadata).ParentEpisodeID)
}

func TestParseJobFinalizationPolicy(t *testing.T) {
	cases := []struct {
		in   string
		want JobFinalizationPolicy
		ok   bool
	}{
		{in: "", want: JobPolicyDetached, ok: true},
		{in: "detached", want: JobPolicyDetached, ok: true},
		{in: " REQUIRED ", want: JobPolicyRequired, ok: true},
		{in: "explicit-followup", want: JobPolicyExplicitFollowup, ok: true},
		{in: "explicit_followup", want: JobPolicyExplicitFollowup, ok: true},
		{in: "sometimes", ok: false},
	}
	for _, tc := range cases {
		got, ok := ParseJobFinalizationPolicy(tc.in)
		require.Equalf(t, tc.ok, ok, "ParseJobFinalizationPolicy(%q)", tc.in)
		require.Equalf(t, tc.want, got, "ParseJobFinalizationPolicy(%q)", tc.in)
	}
}

func TestManagerBackgroundJobTerminalAndDurability(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "background.sqlite")
	manager := NewManager(Config{StorePath: path})
	t.Cleanup(func() { _ = manager.Close() })
	require.NotNil(t, manager.store, "a path-backed job store must be resumable after restart")

	job, err := manager.SubmitShell(ctx, "sess-obligation", BackgroundTaskArgs{Command: shellEchoCommand("obligation")})
	require.NoError(t, err)

	done, timedOut, err := manager.WaitJob(ctx, job.ID, 10*time.Second)
	require.NoError(t, err)
	require.False(t, timedOut)
	require.NotNil(t, done)
	require.Equal(t, StatusCompleted, done.Status)

	stored, err := manager.GetJob(ctx, job.ID)
	require.NoError(t, err)
	require.Equal(t, StatusCompleted, stored.Status)

	_, err = manager.GetJob(ctx, "job-missing")
	require.Error(t, err)
}

func TestManagerJobStoreDurability(t *testing.T) {
	memory := NewManager(Config{})
	t.Cleanup(func() { _ = memory.Close() })
	require.Nil(t, memory.store, "the in-memory fallback cannot persist jobs across restart")

	durable := NewManager(Config{StorePath: filepath.Join(t.TempDir(), "background.sqlite")})
	t.Cleanup(func() { _ = durable.Close() })
	require.NotNil(t, durable.store, "a path-backed job store must persist jobs across restart")
}
