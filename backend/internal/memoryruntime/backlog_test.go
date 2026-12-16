package memoryruntime

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

func TestBacklogClassificationAndControlledRecovery(t *testing.T) {
	ctx := context.Background()
	store, err := memorystore.New(memorystore.Config{Root: t.TempDir(), Mode: "on"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	insert := func(kind string, status memorystore.JobStatus, lastError string, attempt int) {
		t.Helper()
		_, err := store.EnsureJob(ctx, memorystore.MemoryJob{
			Kind: kind, JobKey: kind + ":" + string(status) + ":" + lastError,
			ProjectKey: store.ProjectKey(), Status: status, Attempt: attempt, MaxAttempts: 3,
			LastError: lastError,
		})
		require.NoError(t, err)
	}
	insert("phase1_extract/v2", memorystore.JobStatusFailed, "invalid extraction JSON: unexpected end of JSON input", 3)
	insert("phase1_extract/v2", memorystore.JobStatusFailed, "context deadline exceeded", 2)
	insert("phase1_extract/v2", memorystore.JobStatusFailed, "401 unauthorized", 3)
	insert("phase1_extract/v2", memorystore.JobStatusPending, "", 0)
	insert("phase1_rollup", memorystore.JobStatusFailed, "incomplete window", 1)
	insert("phase2_consolidate", memorystore.JobStatusDeadLetter, "consolidation attempts exhausted", 3)

	report, err := (&Runtime{Store: store}).PreviewJobBacklog(ctx, 100)
	require.NoError(t, err)
	require.Equal(t, 6, report.Scanned)
	require.Equal(t, 1, report.ByClass[string(BacklogClassInvalidJSON)])
	require.Equal(t, 1, report.ByClass[string(BacklogClassDeadline)])
	require.Equal(t, 1, report.ByClass[string(BacklogClassAuth)])
	require.Equal(t, 1, report.ByClass[string(BacklogClassReady)])
	require.Equal(t, 1, report.ByClass[string(BacklogClassIncomplete)])
	require.Equal(t, 1, report.ByClass[string(BacklogClassDeadLetter)])
	require.Equal(t, 3, report.Retryable)
	require.Equal(t, 2, report.DeadLetters)
	require.Len(t, report.Items, 6)
}

func TestClassifyBacklogJobDoesNotLeakRawError(t *testing.T) {
	item := classifyBacklogJob(memorystore.JobDiagnostic{
		ID: "job-secret", Kind: "phase1_extract/v2", Status: "failed",
		Attempt: 1, MaxAttempts: 3,
		LastError: "provider token sk-secret-value was rejected with 401",
	})
	require.Equal(t, BacklogClassAuth, item.Class)
	require.Equal(t, "dead_letter", item.SuggestedAction)
	require.NotContains(t, item.SuggestedAction, "sk-secret-value")
}

func TestBacklogRecoveryDryRunAndApply(t *testing.T) {
	ctx := context.Background()
	store, err := memorystore.New(memorystore.Config{Root: t.TempDir(), Mode: "on"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	retryJob, err := store.EnsureJob(ctx, memorystore.MemoryJob{
		Kind: "phase1_extract/v2", JobKey: "recover-retry", ProjectKey: store.ProjectKey(),
		Status: memorystore.JobStatusFailed, Attempt: 1, MaxAttempts: 3,
		LastError: "invalid extraction JSON: unexpected end of JSON input",
	})
	require.NoError(t, err)
	authJob, err := store.EnsureJob(ctx, memorystore.MemoryJob{
		Kind: "phase1_extract/v2", JobKey: "recover-auth", ProjectKey: store.ProjectKey(),
		Status: memorystore.JobStatusFailed, Attempt: 3, MaxAttempts: 3,
		LastError: "401 unauthorized",
	})
	require.NoError(t, err)
	runtime := &Runtime{Store: store}

	dryRun, err := runtime.RecoverJobBacklog(ctx, BacklogRecoveryOptions{
		Mode: BacklogRecoveryRetry, Class: BacklogClassInvalidJSON, Limit: 10,
	})
	require.NoError(t, err)
	require.False(t, dryRun.Apply)
	require.Equal(t, 1, dryRun.Eligible)
	require.Zero(t, dryRun.Applied)
	stillFailed, err := store.GetJob(ctx, retryJob.ID)
	require.NoError(t, err)
	require.Equal(t, memorystore.JobStatusFailed, stillFailed.Status)

	applied, err := runtime.RecoverJobBacklog(ctx, BacklogRecoveryOptions{
		Mode: BacklogRecoveryRetry, Class: BacklogClassInvalidJSON, Limit: 10,
		Apply: true, Reason: "operator recovery",
	})
	require.NoError(t, err)
	require.Equal(t, 1, applied.Applied)
	requeued, err := store.GetJob(ctx, retryJob.ID)
	require.NoError(t, err)
	require.Equal(t, memorystore.JobStatusPending, requeued.Status)

	deadLetter, err := runtime.RecoverJobBacklog(ctx, BacklogRecoveryOptions{
		Mode: BacklogRecoveryDeadLetter, Class: BacklogClassAuth, Limit: 10,
		Apply: true, Reason: "permanent auth failure",
	})
	require.NoError(t, err)
	require.Equal(t, 1, deadLetter.Applied)
	terminal, err := store.GetJob(ctx, authJob.ID)
	require.NoError(t, err)
	require.Equal(t, memorystore.JobStatusDeadLetter, terminal.Status)
}

func TestBacklogRouteRecoveryRequiresExplicitClassAndHonorsLimit(t *testing.T) {
	ctx := context.Background()
	rt, store, _, extractor, capture := newMaterializedCaptureRuntime(t, 0, true)
	extractor.err = newMemoryStageError("extraction", "", "", "", "", diagnosticHTTPError{status: 404})
	run, err := rt.RunPendingTurnCaptureReceipts(ctx, TriggerStartup)
	require.NoError(t, err)
	require.Equal(t, 1, run.Failed)
	digest, err := store.GetTurnDigestByCaptureReceipt(ctx, capture.ID)
	require.NoError(t, err)
	require.Equal(t, memorystore.TurnDigestPending, digest.Status)
	options := BacklogRecoveryOptions{Mode: BacklogRecoveryRetry, Limit: 1, Apply: true}
	batch, err := rt.RecoverJobBacklog(ctx, options)
	require.NoError(t, err)
	require.Zero(t, batch.Eligible)
	options.Class = "invalid"
	_, err = rt.RecoverJobBacklog(ctx, options)
	require.Error(t, err)
	options.Class = BacklogClassProviderRoute
	batch, err = rt.RecoverJobBacklog(ctx, options)
	require.NoError(t, err)
	require.Equal(t, 1, batch.Applied)
	extractor.err = nil
	run, err = rt.RunDueCaptureJobsBounded(ctx, TriggerStartup, 1)
	require.NoError(t, err)
	require.Equal(t, 1, run.Processed)
	job, err := store.GetJob(ctx, digest.ProcessJobID)
	require.NoError(t, err)
	require.Equal(t, memorystore.JobStatusSucceeded, job.Status)
	require.Equal(t, 2, job.Attempt)
	completed, err := store.GetTurnDigestByCaptureReceipt(ctx, capture.ID)
	require.NoError(t, err)
	require.Equal(t, digest.ProcessJobID, completed.ProcessJobID)
	require.Equal(t, memorystore.TurnDigestDone, completed.Status)

	for _, key := range []string{"old1", "old2"} {
		_, err = store.EnsureJob(ctx, memorystore.MemoryJob{
			Kind: "phase1_extract/v2", JobKey: key, ProjectKey: store.ProjectKey(),
			Status: memorystore.JobStatusFailed, Attempt: 3, MaxAttempts: 3,
			LastError: "memoryruntime: stage=extraction error_class=request http_status=404",
		})
		require.NoError(t, err)
	}
	options.Apply = false
	preview, err := rt.RecoverJobBacklog(ctx, options)
	require.NoError(t, err)
	require.Equal(t, 2, preview.Eligible)
	require.Len(t, preview.Items, 1)
	require.Equal(t, "verify_route_then_retry", preview.Items[0].SuggestedAction)
	require.Zero(t, preview.Applied)
	options.Apply = true
	batch, err = rt.RecoverJobBacklog(ctx, options)
	require.NoError(t, err)
	require.Equal(t, 2, batch.Eligible)
	require.Equal(t, 1, batch.Applied)
}

func TestBacklogDeadLetterClosesLinkedCaptureDigest(t *testing.T) {
	ctx := context.Background()
	store, err := memorystore.New(memorystore.Config{
		Root: t.TempDir(), ProjectKey: "backlog-dead-letter-digest", Mode: "on",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	capture := memorystore.TurnCapture{
		ID: "backlog-receipt", ProjectKey: store.ProjectKey(),
		SessionID: "backlog-session", SessionGeneration: 1, TurnID: "backlog-turn",
		MessageSeqStart: 1, MessageSeqEnd: 2, CanonicalRevision: 1, RangeHash: "backlog-range",
	}
	materialized, err := store.MaterializeTurnCapture(ctx, capture)
	require.NoError(t, err)
	now := time.Now().UTC()
	claimed, err := store.ClaimJobs(ctx, memorystore.ClaimJobOptions{
		WorkerID: "backlog-worker", Kind: "phase1_extract/v2",
		ProjectKey: store.ProjectKey(), Limit: 1, Now: now,
	})
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	require.NoError(t, store.FailJobForWorkerAttempt(
		ctx, claimed[0].ID, "backlog-worker", claimed[0].Attempt,
		"401 unauthorized", now.Add(time.Hour),
	))
	pending, err := store.GetTurnDigestByCaptureReceipt(ctx, capture.ID)
	require.NoError(t, err)
	require.Equal(t, memorystore.TurnDigestPending, pending.Status)

	runtime := &Runtime{Store: store}
	result, err := runtime.RecoverJobBacklog(ctx, BacklogRecoveryOptions{
		Mode: BacklogRecoveryDeadLetter, Class: BacklogClassAuth, Limit: 10,
		Apply: true, Reason: "permanent auth failure",
	})
	require.NoError(t, err)
	require.Equal(t, 1, result.Applied)
	terminal, err := store.GetTurnDigestByCaptureReceipt(ctx, capture.ID)
	require.NoError(t, err)
	require.Equal(t, memorystore.TurnDigestInvalidated, terminal.Status)
	require.Equal(t, memorystore.TurnDigestRollupSkipped, terminal.RollupStatus)
	require.Equal(t, "permanent auth failure", terminal.LastError)
	require.Equal(t, materialized.DigestID, terminal.ID)
}
