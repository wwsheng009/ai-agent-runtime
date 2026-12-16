package memoryruntime

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

type materializedCaptureSource struct {
	*fakeWindowSource
	receipt            chat.TurnCaptureReceipt
	validationCalls    int
	failValidationCall int
	markCalls          int
	failMarkCall       int
}

type paginatedMaterializedCaptureSource struct {
	*materializedCaptureSource
	receipts []chat.TurnCaptureReceipt
}

type blockingReceiptExtractor struct {
	delay  time.Duration
	result ExtractionResult
	calls  int
}

type userIsolationCaptureSource struct {
	*materializedCaptureSource
	receipts         []chat.TurnCaptureReceipt
	foreignSessionID string
	deferredIDs      []string
}

func (s *userIsolationCaptureSource) ListTurnCaptureReceipts(_ context.Context, limit int) ([]chat.TurnCaptureReceipt, error) {
	if limit <= 0 {
		limit = 100
	}
	out := make([]chat.TurnCaptureReceipt, 0, len(s.receipts))
	for _, receipt := range s.receipts {
		if receipt.State != "captured" && receipt.State != "materializing" && receipt.State != "deferred" {
			continue
		}
		out = append(out, receipt)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (s *userIsolationCaptureSource) ReadSessionIdentity(_ context.Context, sessionID string) (SessionIdentity, error) {
	if sessionID == s.foreignSessionID {
		return SessionIdentity{}, errSessionUserMismatch
	}
	for _, session := range s.fakeSource.sessions {
		if session.ID == sessionID {
			return SessionIdentity{Session: session}, nil
		}
	}
	return SessionIdentity{}, fmt.Errorf("memoryruntime: session %s not found", sessionID)
}

func (s *userIsolationCaptureSource) DeferTurnCaptureReceipt(
	_ context.Context, id, reason string, retryAt time.Time,
) error {
	for index := range s.receipts {
		if s.receipts[index].ID != id {
			continue
		}
		s.receipts[index].State = "deferred"
		s.receipts[index].LastError = reason
		s.receipts[index].RetryAt = retryAt
		s.deferredIDs = append(s.deferredIDs, id)
		return nil
	}
	return fmt.Errorf("memoryruntime: deferred receipt %s not found", id)
}

func (e *blockingReceiptExtractor) Extract(
	ctx context.Context,
	_ SessionRef,
	_ Transcript,
) (ExtractionResult, error) {
	e.calls++
	timer := time.NewTimer(e.delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return e.result, nil
	case <-ctx.Done():
		return ExtractionResult{}, ctx.Err()
	}
}

func (s *paginatedMaterializedCaptureSource) ListMaterializedTurnCaptureReceiptsPage(
	_ context.Context,
	after *chat.TurnCaptureReceipt,
	limit int,
) ([]chat.TurnCaptureReceipt, error) {
	return s.page(after, limit, "")
}

func (s *paginatedMaterializedCaptureSource) ListMaterializedTurnCaptureReceiptsForSessionPage(
	_ context.Context,
	sessionID string,
	after *chat.TurnCaptureReceipt,
	limit int,
) ([]chat.TurnCaptureReceipt, error) {
	return s.page(after, limit, sessionID)
}

func (s *paginatedMaterializedCaptureSource) page(
	after *chat.TurnCaptureReceipt,
	limit int,
	sessionID string,
) ([]chat.TurnCaptureReceipt, error) {
	if limit <= 0 {
		limit = 100
	}
	page := make([]chat.TurnCaptureReceipt, 0, limit)
	for _, receipt := range s.receipts {
		if receipt.State != "materialized" || (sessionID != "" && receipt.SessionID != sessionID) {
			continue
		}
		if after != nil && !captureReceiptCursorAfter(receipt, *after) {
			continue
		}
		page = append(page, receipt)
		if len(page) == limit {
			break
		}
	}
	return page, nil
}

func (s *materializedCaptureSource) ListTurnCaptureReceipts(_ context.Context, limit int) ([]chat.TurnCaptureReceipt, error) {
	if s.receipt.State == "captured" || s.receipt.State == "materializing" || s.receipt.State == "deferred" {
		return []chat.TurnCaptureReceipt{s.receipt}, nil
	}
	return nil, nil
}

func (s *materializedCaptureSource) ListTurnCaptureReceiptsForSession(_ context.Context, sessionID string, limit int) ([]chat.TurnCaptureReceipt, error) {
	if s.receipt.SessionID == sessionID &&
		(s.receipt.State == "captured" || s.receipt.State == "materializing" || s.receipt.State == "deferred") {
		return []chat.TurnCaptureReceipt{s.receipt}, nil
	}
	return nil, nil
}

func (s *materializedCaptureSource) ListMaterializedTurnCaptureReceipts(context.Context, int) ([]chat.TurnCaptureReceipt, error) {
	if s.receipt.State != "materialized" {
		return nil, nil
	}
	return []chat.TurnCaptureReceipt{s.receipt}, nil
}

func (s *materializedCaptureSource) ListMaterializedTurnCaptureReceiptsForSession(_ context.Context, sessionID string, limit int) ([]chat.TurnCaptureReceipt, error) {
	if s.receipt.State != "materialized" || s.receipt.SessionID != sessionID {
		return nil, nil
	}
	return []chat.TurnCaptureReceipt{s.receipt}, nil
}

func (s *materializedCaptureSource) ListMaterializedTurnCaptureReceiptsForSessionGenerationPage(
	_ context.Context, sessionID string, generation int64, after *chat.TurnCaptureReceipt, limit int,
) ([]chat.TurnCaptureReceipt, error) {
	receipt := s.receipt
	if receipt.State != "materialized" || receipt.SessionID != sessionID ||
		receipt.SessionGeneration != generation ||
		(after != nil && after.ID != "" && !captureReceiptCursorAfter(receipt, *after)) {
		return nil, nil
	}
	return []chat.TurnCaptureReceipt{receipt}, nil
}

func (s *materializedCaptureSource) HasTurnCaptureReceiptsForSession(_ context.Context, sessionID string) (bool, error) {
	return s.receipt.ID != "" && s.receipt.SessionID == sessionID, nil
}

func (s *materializedCaptureSource) ListTurnCaptureReceiptsForSessionGeneration(
	_ context.Context, sessionID string, generation int64, _ int,
) ([]chat.TurnCaptureReceipt, error) {
	receipt := s.receipt
	if receipt.SessionID != sessionID || receipt.SessionGeneration != generation ||
		(receipt.State != "captured" && receipt.State != "materializing" && receipt.State != "deferred") {
		return nil, nil
	}
	return []chat.TurnCaptureReceipt{receipt}, nil
}

func (s *materializedCaptureSource) HasTurnCaptureReceiptsForSessionGeneration(
	_ context.Context, sessionID string, generation int64,
) (bool, error) {
	return s.receipt.ID != "" && s.receipt.SessionID == sessionID &&
		s.receipt.SessionGeneration == generation, nil
}

func (s *materializedCaptureSource) GetTurnCaptureReceipt(context.Context, string) (chat.TurnCaptureReceipt, error) {
	return s.receipt, nil
}

func (s *materializedCaptureSource) ValidateTurnCaptureReceipt(context.Context, chat.TurnCaptureReceipt) error {
	s.validationCalls++
	if s.failValidationCall > 0 && s.validationCalls == s.failValidationCall {
		return fmt.Errorf("canonical range changed")
	}
	return nil
}

func (s *materializedCaptureSource) MarkTurnCaptureReceiptMaterialized(context.Context, string) error {
	s.markCalls++
	if s.failMarkCall > 0 && s.markCalls == s.failMarkCall {
		return fmt.Errorf("canonical acknowledgement unavailable")
	}
	s.receipt.State = "materialized"
	return nil
}

func (s *materializedCaptureSource) DeferTurnCaptureReceipt(_ context.Context, _ string, reason string, retryAt time.Time) error {
	s.receipt.State = "deferred"
	s.receipt.LastError = reason
	s.receipt.RetryAt = retryAt
	return nil
}

func newMaterializedCaptureRuntime(t *testing.T, failValidationCall int, materialize bool) (*Runtime, *memorystore.Store, *materializedCaptureSource, *fakeExtractor, memorystore.TurnCapture) {
	t.Helper()
	ctx := context.Background()
	// Leave room for later receipts while staying within the live clock's rollout window.
	now := time.Now().UTC().Add(-2 * time.Hour)
	transcript := Transcript{
		SessionID: "capture-session", Revision: 3,
		Messages: []TranscriptMessage{
			{ID: "capture-user", Seq: 1, Role: "user", Content: "remember the decision"},
			{ID: "capture-assistant", Seq: 2, Role: "assistant", Content: "use the durable capture path"},
		},
	}
	base := &fakeSource{sessions: []SessionRef{{
		ID: "capture-session", SessionGeneration: 1, WorkspacePath: "/workspace", State: "active",
		LastActivityAt: now, CanonicalCount: 2,
	}}}
	source := &materializedCaptureSource{
		fakeWindowSource:   &fakeWindowSource{fakeSource: base, window: transcript},
		failValidationCall: failValidationCall,
		receipt: chat.TurnCaptureReceipt{
			ProjectKey: "", ID: "capture-worker", SessionID: "capture-session", SessionGeneration: 1, TurnID: "turn-1",
			MessageSeqStart: 1, MessageSeqEnd: 2, CanonicalRevision: 3, RangeHash: "canonical-range",
			State: "materialized", Outcome: "success", UsageJSON: "{}", CreatedAt: now,
		},
	}
	extractor := &fakeExtractor{result: ExtractionResult{Model: "test-model", Candidates: []Candidate{{
		Kind: "decision", Text: "use the durable capture path", Confidence: 0.95,
		SourceMessageIDs: []string{"capture-assistant"},
	}}}}
	runtime, store := newRuntimeForTest(t, "shadow", base, extractor)
	runtime.Source = source
	runtime.Config.TurnDigestEnabled = true
	runtime.Config.TurnDigestRecoveryOnStartup = true
	runtime.Clock = time.Now
	capture := memorystore.TurnCapture{
		ID: source.receipt.ID, ProjectKey: store.ProjectKey(), SessionID: source.receipt.SessionID,
		SessionGeneration: source.receipt.SessionGeneration,
		TurnID:            source.receipt.TurnID, MessageSeqStart: source.receipt.MessageSeqStart,
		MessageSeqEnd: source.receipt.MessageSeqEnd, CanonicalRevision: source.receipt.CanonicalRevision,
		RangeHash: source.receipt.RangeHash, CreatedAt: now,
	}
	if materialize {
		_, err := store.MaterializeTurnCapture(ctx, capture)
		require.NoError(t, err)
	}
	return runtime, store, source, extractor, capture
}

func TestMaterializeTurnCaptureReceiptsSkipsReusedSessionGeneration(t *testing.T) {
	ctx := context.Background()
	runtime, store, source, _, _ := newMaterializedCaptureRuntime(t, 0, false)
	source.receipt.State = "captured"
	source.fakeSource.sessions[0].SessionGeneration = 2

	materialized, err := runtime.MaterializeTurnCaptureReceipts(ctx, 10)
	require.NoError(t, err)
	require.Zero(t, materialized)
	require.Equal(t, 0, source.markCalls, "a stale incarnation must not be acknowledged")
	require.Equal(t, "deferred", source.receipt.State)
	require.NotZero(t, source.receipt.RetryAt)

	status, err := store.Status(ctx)
	require.NoError(t, err)
	require.Empty(t, status.Jobs)
	require.Empty(t, status.TurnDigests)
}

func TestForeignUserCaptureReceiptDoesNotBlockCurrentUserExtraction(t *testing.T) {
	ctx := context.Background()
	runtime, store, source, extractor, _ := newMaterializedCaptureRuntime(t, 0, false)
	source.receipt.State = "captured"

	foreign := source.receipt
	foreign.ID = "capture-foreign-user"
	foreign.SessionID = "foreign-session"
	foreign.TurnID = "foreign-turn"
	foreign.RangeHash = "foreign-range"
	foreign.State = "deferred"
	foreign.CreatedAt = foreign.CreatedAt.Add(-time.Minute)
	foreign.RetryAt = time.Time{}

	isolated := &userIsolationCaptureSource{
		materializedCaptureSource: source,
		receipts:                  []chat.TurnCaptureReceipt{foreign, source.receipt},
		foreignSessionID:          foreign.SessionID,
	}
	runtime.Source = isolated

	materialized, err := runtime.MaterializeTurnCaptureReceipts(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 1, materialized, "the current-user receipt must still materialize")
	require.Equal(t, "materialized", source.receipt.State)
	require.Equal(t, []string{foreign.ID}, isolated.deferredIDs)
	require.Contains(t, isolated.receipts[0].LastError, "session_user_mismatch")
	require.NotZero(t, isolated.receipts[0].RetryAt)

	result, err := runtime.RunPendingTurnCaptureReceipts(ctx, TriggerStartup)
	require.NoError(t, err)
	require.Equal(t, 1, result.Processed, "foreign receipt must not block extraction: %+v", result)
	require.Empty(t, result.Errors)
	require.Equal(t, 1, extractor.calls)

	status, err := store.Status(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, status.Jobs[string(memorystore.JobStatusSucceeded)])
	require.Equal(t, 1, status.ByStatus[string(memorystore.StatusCandidate)])
	require.Zero(t, status.TurnDigests[string(memorystore.TurnDigestPending)])
}

func TestRunPendingTurnCaptureReceiptsCommitsOneTurnAtomically(t *testing.T) {
	ctx := context.Background()
	runtime, store, source, extractor, capture := newMaterializedCaptureRuntime(t, 0, true)
	runtime.Config.TurnDigestStoreText = true
	runtime.Config.TurnDigestWindowSummaryEnabled = true
	runtime.Config.TurnDigestWindowTurns = 1
	summarizer := &fakeWindowSummarizer{result: WindowSummary{Text: "captured window summary"}}
	runtime.WindowSummarizer = summarizer
	result, err := runtime.RunPendingTurnCaptureReceipts(ctx, TriggerStartup)
	require.NoError(t, err)
	require.Equal(t, 1, result.Processed,
		"startup may recover an already materialized, exact turn range from an active session")
	require.Equal(t, 1, extractor.calls)

	result, err = runtime.RunPendingTurnCaptureReceipts(ctx, TriggerSessionEnd)
	require.NoError(t, err)
	require.Zero(t, result.Processed, "session-end must not replay a receipt completed during startup")
	require.Zero(t, result.Candidates)
	require.Equal(t, 1, extractor.calls)

	digest, err := store.GetTurnDigestByTurn(ctx, capture.SessionID, capture.TurnID)
	require.NoError(t, err)
	require.Equal(t, memorystore.TurnDigestDone, digest.Status)
	require.Equal(t, "remember the decision", digest.UserText)
	require.Equal(t, "use the durable capture path", digest.AssistantText)
	require.False(t, digest.TextTruncated)
	status, err := store.Status(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, status.ByStatus[string(memorystore.StatusCandidate)])
	require.Equal(t, 1, status.Jobs[string(memorystore.JobStatusSucceeded)])
	require.Zero(t, status.TurnDigests[string(memorystore.TurnDigestPending)])

	result, err = runtime.RunPendingTurnCaptureReceipts(ctx, TriggerSessionEnd)
	require.NoError(t, err)
	require.Zero(t, result.Processed, "replay should skip the completed per-turn receipt")
	require.Equal(t, 1, extractor.calls, "replay must not invoke the extractor again")

	sessionEnd, err := runtime.RunSessionEnd(ctx, capture.SessionID)
	require.NoError(t, err)
	require.Equal(t, 1, sessionEnd.RolledUp)
	require.Equal(t, 1, summarizer.calls)
	require.Len(t, summarizer.inputs, 1)
	require.Equal(t, "remember the decision", summarizer.inputs[0].Digests[0].UserText)
	require.Equal(t, "use the durable capture path", summarizer.inputs[0].Digests[0].AssistantText)
	require.Zero(t, source.readCalls, "session-end must not fall back to full-session extraction after canonical capture")
	require.Equal(t, 1, extractor.calls, "session-end must not re-extract the canonical turn")

	runtime.Config.TurnDigestEnabled = false
	_, err = runtime.RunSessionEnd(ctx, capture.SessionID)
	require.NoError(t, err)
	require.Zero(t, source.readCalls, "disabling the turn digest feature must not make captured canonical turns eligible for fallback")

	require.Equal(t, 1, status.Jobs[string(memorystore.JobStatusSucceeded)])
}

func TestRunPendingTurnCaptureReceiptsReadsRangesLargerThanOnePage(t *testing.T) {
	ctx := context.Background()
	runtime, store, source, extractor, _ := newMaterializedCaptureRuntime(t, 0, false)

	const messageCount = 216
	messages := make([]TranscriptMessage, 0, messageCount)
	for seq := 1; seq <= messageCount; seq++ {
		messages = append(messages, TranscriptMessage{
			ID: fmt.Sprintf("capture-message-%d", seq), Seq: seq,
			Role: "assistant", Content: fmt.Sprintf("canonical message %d", seq),
		})
	}
	source.fakeSource.sessions[0].CanonicalCount = messageCount
	source.fakeWindowSource.window = Transcript{
		SessionID: source.receipt.SessionID, Revision: messageCount, Messages: messages,
	}
	source.receipt.MessageSeqStart = 1
	source.receipt.MessageSeqEnd = messageCount
	source.receipt.CanonicalRevision = messageCount
	source.receipt.RangeHash = "canonical-216-message-range"

	capture := memorystore.TurnCapture{
		ID: source.receipt.ID, ProjectKey: store.ProjectKey(),
		SessionID: source.receipt.SessionID, SessionGeneration: source.receipt.SessionGeneration,
		TurnID: source.receipt.TurnID, MessageSeqStart: source.receipt.MessageSeqStart,
		MessageSeqEnd: source.receipt.MessageSeqEnd, CanonicalRevision: source.receipt.CanonicalRevision,
		RangeHash: source.receipt.RangeHash, CreatedAt: source.receipt.CreatedAt,
	}
	_, err := store.MaterializeTurnCapture(ctx, capture)
	require.NoError(t, err)
	extractor.result.Candidates = []Candidate{{
		Kind: "decision", Text: "remember the last message", Confidence: 0.95,
		SourceMessageIDs: []string{"capture-message-216"},
	}}
	runtime.Config.MaxSourceMessages = 200

	result, err := runtime.RunPendingTurnCaptureReceipts(ctx, TriggerStartup)
	require.NoError(t, err)
	require.Empty(t, result.Errors)
	require.Equal(t, 1, result.Processed)
	require.Equal(t, 2, source.windowCalls, "216 canonical messages must be read as 200 + 16")
	require.Equal(t, 1, extractor.calls, "all bounded pages should feed one validated turn extraction")

	digest, err := store.GetTurnDigestByCaptureReceipt(ctx, capture.ID)
	require.NoError(t, err)
	require.Equal(t, memorystore.TurnDigestDone, digest.Status)
	jobs, err := store.ListJobs(ctx, 20)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, memorystore.JobStatusSucceeded, jobs[0].Status)
}

func TestRunPendingTurnCaptureReceiptsHeartbeatsSlowExtractionLease(t *testing.T) {
	runtime, store, _, _, capture := newMaterializedCaptureRuntime(t, 0, true)
	runtime.Config.Lease = 500 * time.Millisecond
	extractor := &blockingReceiptExtractor{
		delay: 1200 * time.Millisecond,
		result: ExtractionResult{Model: "test-model", Candidates: []Candidate{{
			Kind: "decision", Text: "long provider calls renew their job lease",
			Confidence: 0.95, SourceMessageIDs: []string{"capture-assistant"},
		}}},
	}
	runtime.Extractor = extractor

	result, err := runtime.RunPendingTurnCaptureReceipts(context.Background(), TriggerSessionEnd)
	require.NoError(t, err)
	require.Equal(t, 1, result.Processed)
	require.Equal(t, 1, extractor.calls)

	digest, err := store.GetTurnDigestByCaptureReceipt(context.Background(), capture.ID)
	require.NoError(t, err)
	require.Equal(t, memorystore.TurnDigestDone, digest.Status)
	status, err := store.Status(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 1, status.Jobs[string(memorystore.JobStatusSucceeded)])
	require.Equal(t, 1, status.ByStatus[string(memorystore.StatusCandidate)])
}

func TestCaptureBackedDigestStoresOnlyRedactedTextWhenEnabled(t *testing.T) {
	ctx := context.Background()
	runtime, store, source, _, capture := newMaterializedCaptureRuntime(t, 0, true)
	secret := "sk-" + strings.Repeat("a", 60)
	rawUserText := "keep the decision " + secret
	rawAssistantText := "confirmed decision " + secret
	source.fakeWindowSource.window.Messages[0].Content = rawUserText
	source.fakeWindowSource.window.Messages[1].Content = rawAssistantText
	runtime.Config.TurnDigestStoreText = true

	result, err := runtime.RunPendingTurnCaptureReceipts(ctx, TriggerSessionEnd)
	require.NoError(t, err)
	require.Equal(t, 1, result.Processed)
	digest, err := store.GetTurnDigestByTurn(ctx, capture.SessionID, capture.TurnID)
	require.NoError(t, err)
	expectedUserText, _ := RedactForPrompt(rawUserText)
	expectedAssistantText, _ := RedactForPrompt(rawAssistantText)
	require.Equal(t, expectedUserText, digest.UserText)
	require.Equal(t, expectedAssistantText, digest.AssistantText)
	if strings.Contains(digest.UserText, secret) || strings.Contains(digest.AssistantText, secret) {
		t.Fatal("capture-backed digest persisted secret-shaped text")
	}
}

func TestCaptureBackedDigestLeavesTextEmptyWhenDisabled(t *testing.T) {
	ctx := context.Background()
	runtime, store, _, _, capture := newMaterializedCaptureRuntime(t, 0, true)

	result, err := runtime.RunPendingTurnCaptureReceipts(ctx, TriggerSessionEnd)
	require.NoError(t, err)
	require.Equal(t, 1, result.Processed)
	digest, err := store.GetTurnDigestByTurn(ctx, capture.SessionID, capture.TurnID)
	require.NoError(t, err)
	require.Empty(t, digest.UserText)
	require.Empty(t, digest.AssistantText)
	require.False(t, digest.TextTruncated)
}

func TestRunPendingTurnCaptureReceiptsPaginatesPastCompletedReceipts(t *testing.T) {
	ctx := context.Background()
	runtime, store, source, extractor, firstCapture := newMaterializedCaptureRuntime(t, 0, true)
	runtime.Config.TurnDigestMaxDigestsPerRun = 2
	extractor.result.Candidates = nil

	receipts := []chat.TurnCaptureReceipt{source.receipt}
	captures := []memorystore.TurnCapture{firstCapture}
	for index := 2; index <= 3; index++ {
		receipt := source.receipt
		receipt.ID = fmt.Sprintf("capture-worker-%d", index)
		receipt.TurnID = fmt.Sprintf("turn-%d", index)
		receipt.RangeHash = fmt.Sprintf("canonical-range-%d", index)
		receipt.CreatedAt = receipt.CreatedAt.Add(time.Duration(index) * time.Second)
		receipts = append(receipts, receipt)
		captures = append(captures, memorystore.TurnCapture{
			ID: receipt.ID, ProjectKey: store.ProjectKey(), SessionID: receipt.SessionID,
			SessionGeneration: receipt.SessionGeneration,
			TurnID:            receipt.TurnID, MessageSeqStart: receipt.MessageSeqStart,
			MessageSeqEnd: receipt.MessageSeqEnd, CanonicalRevision: receipt.CanonicalRevision,
			RangeHash: receipt.RangeHash, CreatedAt: receipt.CreatedAt,
		})
	}
	for _, capture := range captures[1:] {
		_, err := store.MaterializeTurnCapture(ctx, capture)
		require.NoError(t, err)
	}
	runtime.Source = &paginatedMaterializedCaptureSource{
		materializedCaptureSource: source,
		receipts:                  receipts,
	}

	firstRun, err := runtime.RunPendingTurnCaptureReceiptsBounded(ctx, TriggerStartup, 1)
	require.NoError(t, err)
	require.Equal(t, 1, firstRun.Processed, "bounded recovery run: %+v", firstRun)
	require.Equal(t, 1, extractor.calls, "configured work batch must cap the first drain")

	secondRun, err := runtime.RunPendingTurnCaptureReceiptsBounded(ctx, TriggerIdle, 1)
	require.NoError(t, err)
	require.Equal(t, 1, secondRun.Processed,
		"bounded recovery must page past the completed receipt without exceeding its limit")
	require.Equal(t, 2, extractor.calls)
	thirdRun, err := runtime.RunPendingTurnCaptureReceiptsBounded(ctx, TriggerIdle, 1)
	require.NoError(t, err)
	require.Equal(t, 1, thirdRun.Processed)
	require.Equal(t, 3, extractor.calls)
	for _, capture := range captures {
		digest, err := store.GetTurnDigestByTurn(ctx, capture.SessionID, capture.TurnID)
		require.NoError(t, err)
		require.Equal(t, memorystore.TurnDigestDone, digest.Status)
	}
}

func TestRunPendingTurnCaptureReceiptsRevalidatesCanonicalRange(t *testing.T) {
	for _, tc := range []struct {
		name          string
		failCall      int
		extractorRuns int
	}{
		{name: "after_range_read", failCall: 2, extractorRuns: 0},
		{name: "before_commit", failCall: 3, extractorRuns: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime, store, _, extractor, capture := newMaterializedCaptureRuntime(t, tc.failCall, true)
			result, err := runtime.RunPendingTurnCaptureReceipts(context.Background(), TriggerSessionEnd)
			require.NoError(t, err)
			require.Equal(t, 1, result.Failed)
			require.Zero(t, result.Processed)
			require.Equal(t, tc.extractorRuns, extractor.calls)

			digest, err := store.GetTurnDigestByTurn(context.Background(), capture.SessionID, capture.TurnID)
			require.NoError(t, err)
			require.Equal(t, memorystore.TurnDigestPending, digest.Status)
			status, err := store.Status(context.Background())
			require.NoError(t, err)
			require.Zero(t, status.ByStatus[string(memorystore.StatusCandidate)],
				"changed canonical source must not commit extracted candidates")
			require.EqualValues(t, 1, status.Jobs[string(memorystore.JobStatusPending)])
		})
	}
}

func TestMaterializeTurnCaptureReceiptRetriesCanonicalAcknowledgement(t *testing.T) {
	runtime, store, source, _, capture := newMaterializedCaptureRuntime(t, 0, true)
	source.receipt.State = "captured"
	source.failMarkCall = 1

	err := runtime.MaterializeTurnCaptureReceipt(context.Background(), capture.ID)
	require.Error(t, err)
	require.Equal(t, 1, source.markCalls)
	require.Equal(t, "captured", source.receipt.State,
		"failed acknowledgement must leave the canonical receipt retryable")

	source.failMarkCall = 0
	err = runtime.MaterializeTurnCaptureReceipt(context.Background(), capture.ID)
	require.NoError(t, err)
	require.Equal(t, 2, source.markCalls)
	require.Equal(t, "materialized", source.receipt.State)

	status, err := store.Status(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 1, status.Jobs[string(memorystore.JobStatusPending)],
		"ack retry must reuse the existing idempotent job")
	require.Zero(t, status.Jobs[string(memorystore.JobStatusSucceeded)])
}

func TestMaterializeTurnCaptureReceiptSkipsIneligibleSessions(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, runtime *Runtime, source *materializedCaptureSource)
	}{
		{
			name: "session_mode_disabled",
			setup: func(t *testing.T, runtime *Runtime, source *materializedCaptureSource) {
				runtime.Modes = fakeModes{source.receipt.SessionID: memorystore.SessionModeDisabled}
			},
		},
		{
			name: "missing_session_generation",
			setup: func(t *testing.T, runtime *Runtime, source *materializedCaptureSource) {
				source.receipt.SessionGeneration = 0
			},
		},
		{
			name: "session_mode_polluted",
			setup: func(t *testing.T, runtime *Runtime, source *materializedCaptureSource) {
				runtime.Modes = fakeModes{source.receipt.SessionID: memorystore.SessionModePolluted}
			},
		},
		{
			name: "subagent",
			setup: func(t *testing.T, runtime *Runtime, source *materializedCaptureSource) {
				runtime.Config.IncludeSubagents = false
				source.fakeSource.sessions[0].IsSubagent = true
			},
		},
		{
			name: "ephemeral",
			setup: func(t *testing.T, runtime *Runtime, source *materializedCaptureSource) {
				source.fakeSource.sessions[0].Ephemeral = true
			},
		},
		{
			name: "workspace_missing",
			setup: func(t *testing.T, runtime *Runtime, source *materializedCaptureSource) {
				runtime.Config.RequireWorkspaceMatch = true
				source.fakeSource.sessions[0].WorkspacePath = ""
			},
		},
		{
			name: "workspace_mismatch",
			setup: func(t *testing.T, runtime *Runtime, source *materializedCaptureSource) {
				runtime.Config.RequireWorkspaceMatch = true
				source.fakeSource.sessions[0].WorkspacePath = "/other-workspace"
			},
		},
		{
			name: "rollout_age",
			setup: func(t *testing.T, runtime *Runtime, source *materializedCaptureSource) {
				source.fakeSource.sessions[0].LastActivityAt = runtime.now().Add(-31 * 24 * time.Hour)
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runtime, store, source, _, capture := newMaterializedCaptureRuntime(t, 0, false)
			source.receipt.State = "captured"
			test.setup(t, runtime, source)

			err := runtime.MaterializeTurnCaptureReceipt(context.Background(), capture.ID)
			require.ErrorIs(t, err, errCaptureReceiptIneligible)
			require.Zero(t, source.markCalls,
				"ineligible receipts must stay unacknowledged and be deferred")
			require.Equal(t, "deferred", source.receipt.State)
			require.NotZero(t, source.receipt.RetryAt)
			status, err := store.Status(context.Background())
			require.NoError(t, err)
			require.Empty(t, status.Jobs)
			require.Empty(t, status.TurnDigests)
		})
	}
}

func TestRecordTurnDigestCaptureReceiptIneligibleIsSkipped(t *testing.T) {
	runtime, store, source, _, capture := newMaterializedCaptureRuntime(t, 0, false)
	source.receipt.State = "captured"
	runtime.Modes = fakeModes{source.receipt.SessionID: memorystore.SessionModeDisabled}

	err := runtime.RecordTurnDigest(context.Background(), chat.TurnDigest{
		SessionID:        source.receipt.SessionID,
		TurnID:           source.receipt.TurnID,
		CaptureReceiptID: source.receipt.ID,
	})
	require.NoError(t, err, "an ineligible receipt is a skipped capture, not a failure")
	require.Zero(t, source.markCalls)
	require.Equal(t, "deferred", source.receipt.State)
	digest, err := store.GetTurnDigestByCaptureReceipt(context.Background(), capture.ID)
	require.Error(t, err)
	require.Empty(t, digest.ID)
}

func TestMaterializeTurnCaptureReceiptDefersCanonicalValidationFailure(t *testing.T) {
	runtime, store, source, _, capture := newMaterializedCaptureRuntime(t, 0, false)
	source.receipt.State = "captured"
	source.failValidationCall = 1

	err := runtime.MaterializeTurnCaptureReceipt(context.Background(), capture.ID)
	require.NoError(t, err)
	require.Equal(t, "deferred", source.receipt.State)
	require.NotEmpty(t, source.receipt.LastError)
	require.False(t, source.receipt.RetryAt.IsZero())

	status, err := store.Status(context.Background())
	require.NoError(t, err)
	require.Zero(t, status.Jobs[string(memorystore.JobStatusPending)])
	require.Zero(t, status.Jobs[string(memorystore.JobStatusSucceeded)])
}

func TestRunSessionEndMaterializesCaptureWhenGenerationDisabled(t *testing.T) {
	runtime, store, source, extractor, _ := newMaterializedCaptureRuntime(t, 0, false)
	source.receipt.State = "captured"
	runtime.Config.GenerationDisabled = true

	_, err := runtime.RunSessionEnd(context.Background(), source.receipt.SessionID)
	require.NoError(t, err)
	require.Equal(t, "materialized", source.receipt.State,
		"capture handoff must progress independently of the LLM generation gate")
	require.Zero(t, extractor.calls)

	status, err := store.Status(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 1, status.Jobs[string(memorystore.JobStatusPending)])
	require.Zero(t, status.Jobs[string(memorystore.JobStatusSucceeded)])
	require.Zero(t, status.ByStatus[string(memorystore.StatusCandidate)])
}
