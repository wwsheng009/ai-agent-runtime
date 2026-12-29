package memoryruntime

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

type recordingExtractor struct {
	transcripts []Transcript
	result      ExtractionResult
}

func (e *recordingExtractor) Extract(_ context.Context, _ SessionRef, transcript Transcript) (ExtractionResult, error) {
	e.transcripts = append(e.transcripts, transcript)
	return e.result, nil
}

type multiJobCaptureSource struct {
	*materializedCaptureSource
	receipts map[string]chat.TurnCaptureReceipt
}

func (s *multiJobCaptureSource) GetTurnCaptureReceipt(_ context.Context, id string) (chat.TurnCaptureReceipt, error) {
	return s.receipts[id], nil
}

func (s *multiJobCaptureSource) ReadSessionIdentity(_ context.Context, sessionID string) (SessionIdentity, error) {
	for _, session := range s.fakeSource.sessions {
		if session.ID == sessionID {
			return SessionIdentity{Session: session}, nil
		}
	}
	return SessionIdentity{}, errSessionUserMismatch
}

func TestCaptureJobTimeoutLeavesStageReserve(t *testing.T) {
	runtime := &Runtime{Config: Config{CaptureJobTimeout: 90 * time.Second}}

	withoutDeadline := runtime.captureJobTimeoutForStage(context.Background())
	require.Equal(t, 90*time.Second, withoutDeadline)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	withReserve := runtime.captureJobTimeoutForStage(ctx)
	require.Greater(t, withReserve, 14*time.Second)
	require.Less(t, withReserve, 16*time.Second)

	tooShort, shortCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shortCancel()
	require.Zero(t, runtime.captureJobTimeoutForStage(tooShort))
}

func TestRunDueCaptureJobsBoundsProviderTimeoutBeforeStageDeadline(t *testing.T) {
	runtime, store, _, _, capture := newMaterializedCaptureRuntime(t, 0, true)
	runtime.Config.CaptureJobTimeout = 1200 * time.Millisecond
	runtime.Extractor = &blockingReceiptExtractor{
		delay: 5 * time.Second,
		result: ExtractionResult{Candidates: []Candidate{{
			Kind: "fact", Text: "should not commit after timeout",
			Confidence: 0.9, SourceMessageIDs: []string{"capture-assistant"},
		}}},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	started := time.Now()
	result, err := runtime.RunDueCaptureJobsBounded(ctx, TriggerStartup, 10)
	elapsed := time.Since(started)

	require.NoError(t, err, "a per-job provider timeout must not fail the maintenance stage")
	require.GreaterOrEqual(t, result.Failed, 1)
	require.Less(t, elapsed, 4*time.Second)

	jobs, err := store.ListJobs(context.Background(), 20)
	require.NoError(t, err)
	var job memorystore.MemoryJob
	for _, candidate := range jobs {
		if candidate.CaptureReceiptID == capture.ID {
			job = candidate
			break
		}
	}
	require.Equal(t, capture.ID, job.CaptureReceiptID)
	require.Equal(t, memorystore.JobStatusPending, job.Status)
	require.Contains(t, job.LastError, "context deadline exceeded")
	require.True(t, job.RetryAt.After(time.Now().UTC()))
}

func newTwoCaptureRuntime(t *testing.T) (*Runtime, *memorystore.Store, string, string) {
	t.Helper()
	ctx := context.Background()
	runtime, store, source, _, _ := newMaterializedCaptureRuntime(t, 0, false)
	runtime.Clock = time.Now

	session := source.fakeSource.sessions[0]
	session.CanonicalCount = 4
	source.fakeWindowSource.window = Transcript{
		SessionID: session.ID, Revision: 4,
		Messages: []TranscriptMessage{
			{ID: "msg-1", Seq: 1, Role: "user", Content: "old turn"},
			{ID: "msg-2", Seq: 2, Role: "assistant", Content: "old answer"},
			{ID: "msg-3", Seq: 3, Role: "user", Content: "new turn"},
			{ID: "msg-4", Seq: 4, Role: "assistant", Content: "new answer"},
		},
	}

	now := time.Now().UTC()
	oldReceipt := chat.TurnCaptureReceipt{
		ID: "capture-old", SessionID: session.ID, SessionGeneration: 1, TurnID: "turn-old",
		MessageSeqStart: 1, MessageSeqEnd: 2, CanonicalRevision: 4,
		RangeHash: "old-range", State: "materialized", Outcome: "success",
		CreatedAt: now.Add(-2 * time.Hour),
	}
	newReceipt := chat.TurnCaptureReceipt{
		ID: "capture-new", SessionID: session.ID, SessionGeneration: 1, TurnID: "turn-new",
		MessageSeqStart: 3, MessageSeqEnd: 4, CanonicalRevision: 4,
		RangeHash: "new-range", State: "materialized", Outcome: "success",
		CreatedAt: now.Add(-time.Hour),
	}
	for _, receipt := range []chat.TurnCaptureReceipt{oldReceipt, newReceipt} {
		_, err := store.MaterializeTurnCapture(ctx, memorystore.TurnCapture{
			ID: receipt.ID, ProjectKey: store.ProjectKey(), SessionID: receipt.SessionID,
			SessionGeneration: receipt.SessionGeneration, TurnID: receipt.TurnID,
			MessageSeqStart: receipt.MessageSeqStart, MessageSeqEnd: receipt.MessageSeqEnd,
			CanonicalRevision: receipt.CanonicalRevision, RangeHash: receipt.RangeHash,
			CreatedAt: receipt.CreatedAt,
		})
		require.NoError(t, err)
	}

	runtime.Source = &multiJobCaptureSource{
		materializedCaptureSource: source,
		receipts: map[string]chat.TurnCaptureReceipt{
			oldReceipt.ID: oldReceipt,
			newReceipt.ID: newReceipt,
		},
	}
	return runtime, store, oldReceipt.ID, newReceipt.ID
}

func TestRunDueCaptureJobsProcessesNewestCaptureFirst(t *testing.T) {
	ctx := context.Background()
	runtime, store, oldID, newID := newTwoCaptureRuntime(t)
	extractor := &recordingExtractor{result: ExtractionResult{Candidates: []Candidate{{
		Kind: "decision", Text: "process the newest capture first",
		Confidence: 0.9, SourceMessageIDs: []string{"msg-4"},
	}}}}
	runtime.Extractor = extractor

	result, err := runtime.RunDueCaptureJobsBounded(ctx, TriggerStartup, 1)
	require.NoError(t, err)
	require.Equal(t, 1, result.Processed)
	require.Len(t, extractor.transcripts, 1)
	require.Equal(t, 3, extractor.transcripts[0].Messages[0].Seq,
		"newest capture must be processed before the older backlog")

	jobs, err := store.ListJobs(ctx, 20)
	require.NoError(t, err)
	statusByTurn := make(map[string]memorystore.JobStatus)
	for _, job := range jobs {
		if job.CaptureReceiptID == oldID || job.CaptureReceiptID == newID {
			statusByTurn[job.CaptureReceiptID] = job.Status
		}
	}
	require.Equal(t, memorystore.JobStatusSucceeded, statusByTurn[newID])
	require.Equal(t, memorystore.JobStatusPending, statusByTurn[oldID])
}

func TestRunDueCaptureJobsReconcilesInvalidatedDigest(t *testing.T) {
	for _, mismatch := range []bool{false, true} {
		t.Run(fmt.Sprintf("mismatch=%t", mismatch), func(t *testing.T) {
			ctx := context.Background()
			rt, store, _, extractor, capture := newMaterializedCaptureRuntime(t, 0, true)
			// Simulate a pre-fix rewind where the digest changed but its job did not.
			db, err := sqliteutil.OpenFile(store.DBPath(), true)
			require.NoError(t, err)
			defer db.Close()
			turnID := capture.TurnID
			if mismatch {
				turnID += "-different"
			}
			_, err = db.ExecContext(ctx, "UPDATE memory_turn_digests SET status='invalidated', turn_id=? WHERE capture_receipt_id=?", turnID, capture.ID)
			require.NoError(t, err)
			result, err := rt.RunDueCaptureJobsBounded(ctx, TriggerStartup, 1)
			require.NoError(t, err)
			require.Zero(t, extractor.calls)
			digest, err := store.GetTurnDigestByCaptureReceipt(ctx, capture.ID)
			require.NoError(t, err)
			job, err := store.GetJob(ctx, digest.ProcessJobID)
			require.NoError(t, err)
			require.Zero(t, job.Attempt)
			if mismatch {
				require.Equal(t, 1, result.Failed)
				require.Equal(t, memorystore.JobStatusPending, job.Status)
				return
			}
			require.Equal(t, 1, result.Skipped)
			require.Zero(t, result.Failed)
			require.Equal(t, memorystore.JobStatusCancelled, job.Status)
			require.Equal(t, "capture_digest_invalidated", job.LastError)
			due, err := store.ListDueCaptureExtractionJobs(ctx, time.Now(), 1)
			require.NoError(t, err)
			require.Empty(t, due)
		})
	}
}

func TestRunDueCaptureJobsProviderFailures(t *testing.T) {
	for _, tc := range []struct {
		status  int
		blocked bool
	}{{401, true}, {403, true}, {404, true}, {429, false}, {503, false}} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			ctx := context.Background()
			rt, store, oldID, newID := newTwoCaptureRuntime(t)
			extractor := &fakeExtractor{err: newMemoryStageError("extraction", "", "test", "", "test",
				diagnosticHTTPError{status: tc.status, body: "private upstream response"})}
			rt.Extractor = extractor
			result, err := rt.RunDueCaptureJobsBounded(ctx, TriggerStartup, 2)
			require.NoError(t, err)
			require.Equal(t, tc.blocked, result.ExtractionBlocked)
			require.Equal(t, extractor.calls, result.Failed)
			require.NotContains(t, fmt.Sprint(result.Errors), "private upstream response")
			get := func(id string) memorystore.MemoryJob {
				t.Helper()
				digest, err := store.GetTurnDigestByCaptureReceipt(ctx, id)
				require.NoError(t, err)
				job, err := store.GetJob(ctx, digest.ProcessJobID)
				require.NoError(t, err)
				return job
			}
			first, rest := get(newID), get(oldID)
			require.Equal(t, 1, first.Attempt)
			require.NotContains(t, first.LastError, "private upstream response")
			require.Contains(t, first.LastError, fmt.Sprintf("http_status=%d", tc.status))
			require.Equal(t, memorystore.JobStatusPending, rest.Status)
			if tc.blocked {
				require.Equal(t, 1, extractor.calls)
				require.Equal(t, memorystore.JobStatusFailed, first.Status)
				require.True(t, first.RetryAt.IsZero())
				require.Zero(t, rest.Attempt)
			} else {
				require.Equal(t, 2, extractor.calls)
				require.Equal(t, memorystore.JobStatusPending, first.Status)
				require.True(t, first.RetryAt.After(time.Now()))
			}
		})
	}
}

func TestRunDueCaptureJobsIgnoresTerminalHistoryPage(t *testing.T) {
	ctx := context.Background()
	runtime, store, _, _, capture := newMaterializedCaptureRuntime(t, 0, true)

	jobsBefore, err := store.ListJobs(ctx, 10)
	require.NoError(t, err)
	var pending memorystore.MemoryJob
	for _, job := range jobsBefore {
		if job.CaptureReceiptID == capture.ID {
			pending = job
			break
		}
	}
	require.Equal(t, capture.ID, pending.CaptureReceiptID)
	require.Equal(t, memorystore.JobStatusPending, pending.Status)

	// Fill more than one newest-first ListJobs page with successful terminal
	// history. Before the due-job query this pushed the old pending capture out
	// of the bounded queue forever.
	base := pending.CreatedAt.UTC().Add(time.Hour)
	for index := 0; index < 501; index++ {
		_, err := store.EnsureJob(ctx, memorystore.MemoryJob{
			Kind: "phase1_extract/v2", JobKey: fmt.Sprintf("history-%03d", index),
			Status:    memorystore.JobStatusSucceeded,
			SessionID: fmt.Sprintf("history-session-%03d", index), SessionGeneration: 1,
			CaptureReceiptID: fmt.Sprintf("history-receipt-%03d", index),
			SourceStartSeq:   1, SourceEndSeq: 2, SourceRevision: 1,
			SourceHash: fmt.Sprintf("history-hash-%03d", index),
			CreatedAt:  base.Add(time.Duration(index) * time.Second),
		})
		require.NoError(t, err)
	}
	page, err := store.ListJobs(ctx, 500)
	require.NoError(t, err)
	require.Len(t, page, 500)
	for _, job := range page {
		require.NotEqual(t, capture.ID, job.CaptureReceiptID,
			"fixture must hide the pending capture behind terminal history")
	}

	result, err := runtime.RunDueCaptureJobsBounded(ctx, TriggerStartup, 10)
	require.NoError(t, err)
	require.Equal(t, 1, result.Processed)
	digest, err := store.GetTurnDigestByCaptureReceipt(ctx, capture.ID)
	require.NoError(t, err)
	require.Equal(t, memorystore.TurnDigestDone, digest.Status)
}
