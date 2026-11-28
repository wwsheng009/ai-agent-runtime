package memoryruntime

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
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

func TestRunDueCaptureJobsProcessesNewestCaptureFirst(t *testing.T) {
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

	extractor := &recordingExtractor{result: ExtractionResult{Candidates: []Candidate{{
		Kind: "decision", Text: "process the newest capture first",
		Confidence: 0.9, SourceMessageIDs: []string{"msg-4"},
	}}}}
	runtime.Extractor = extractor
	runtime.Source = &multiJobCaptureSource{
		materializedCaptureSource: source,
		receipts: map[string]chat.TurnCaptureReceipt{
			oldReceipt.ID: oldReceipt,
			newReceipt.ID: newReceipt,
		},
	}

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
		if job.CaptureReceiptID == oldReceipt.ID || job.CaptureReceiptID == newReceipt.ID {
			statusByTurn[job.CaptureReceiptID] = job.Status
		}
	}
	require.Equal(t, memorystore.JobStatusSucceeded, statusByTurn[newReceipt.ID])
	require.Equal(t, memorystore.JobStatusPending, statusByTurn[oldReceipt.ID])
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
