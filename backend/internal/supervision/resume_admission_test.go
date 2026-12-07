package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

type staticParentTurnResolver struct {
	snapshot *ParentTurnSnapshot
	err      error
}

func (r staticParentTurnResolver) ResolveParentTurn(context.Context, string) (*ParentTurnSnapshot, error) {
	return r.snapshot, r.err
}

type stubAdmissionBackgroundJobs map[string]bool

func (s stubAdmissionBackgroundJobs) BackgroundJobTerminal(_ context.Context, jobID string) (bool, bool, error) {
	terminal, found := s[jobID]
	return terminal, found, nil
}

func newAdmissionBatchStore(t *testing.T, name string) subagentbatch.BatchStore {
	t.Helper()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		DSN: "file:" + name + "?mode=memory&cache=shared",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedAdmissionParkedBatch(t *testing.T, store subagentbatch.BatchStore, batchStatus subagentbatch.BatchStatus, episodeID string) string {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	batchID := "batch-admit"
	created, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         batchID,
		RootScopeID:     "sess-admit",
		ParentSessionID: "sess-admit",
		ParentTurnID:    "turn-admit",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          batchStatus,
		TaskCount:       1,
		CreatedAt:       now,
		UpdatedAt:       now,
	}, nil)
	require.NoError(t, err)
	require.True(t, created)
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn-admit",
		EpisodeID:     episodeID,
		SessionID:     "sess-admit",
		RootScopeID:   "sess-admit",
		ObligationIDs: []string{batchID},
		ParkedAt:      now,
	}))
	return batchID
}

func admissionParkedSnapshot(sessionID, turnID, episodeID string) *ParentTurnSnapshot {
	return &ParentTurnSnapshot{
		SessionID:          sessionID,
		Status:             "idle",
		SuspendedTurnID:    turnID,
		SuspendedEpisodeID: episodeID,
		Phase:              ParentTurnParked,
	}
}

func TestResumeAdmissionMatrix(t *testing.T) {
	ctx := context.Background()
	baseInput := ResumeAdmissionInput{
		RootScopeID:        "sess-admit",
		ParentSessionID:    "sess-admit",
		ParentTurnID:       "turn-admit",
		ParentEpisodeID:    "ep-admit",
		FinalizationPolicy: string(subagentbatch.FinalizationPolicyRequired),
		EventKind:          WakeEventTerminal,
	}

	t.Run("required matching parked episode", func(t *testing.T) {
		batches := newAdmissionBatchStore(t, "admit-required")
		batchID := seedAdmissionParkedBatch(t, batches, subagentbatch.BatchCompleted, "ep-admit")
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			Suspensions:  batches,
			ParentStates: staticParentTurnResolver{snapshot: admissionParkedSnapshot("sess-admit", "turn-admit", "ep-admit")},
		})
		in := baseInput
		in.ObligationID = batchID
		result, err := service.Evaluate(ctx, in)
		require.NoError(t, err)
		require.Equal(t, ResumeSameParkedTurn, result.Decision)
		require.NotEmpty(t, result.ClaimKey)
	})

	t.Run("required background job resumes same parked episode", func(t *testing.T) {
		batches := newAdmissionBatchStore(t, "admit-required-job")
		require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
			TurnID:        "turn-admit",
			EpisodeID:     "ep-admit",
			SessionID:     "sess-admit",
			RootScopeID:   "sess-admit",
			ObligationIDs: []string{subagentbatch.BackgroundJobObligationID("job-admit")},
			ParkedAt:      time.Now().UTC(),
		}))
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			Suspensions:    batches,
			ParentStates:   staticParentTurnResolver{snapshot: admissionParkedSnapshot("sess-admit", "turn-admit", "ep-admit")},
			BackgroundJobs: stubAdmissionBackgroundJobs{"job-admit": true},
		})
		in := baseInput
		in.ObligationID = "job-admit"
		result, err := service.Evaluate(ctx, in)
		require.NoError(t, err)
		require.Equal(t, ResumeSameParkedTurn, result.Decision)
		require.NotEmpty(t, result.ClaimKey)
	})

	t.Run("running required background job retries", func(t *testing.T) {
		batches := newAdmissionBatchStore(t, "admit-required-job-running")
		require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
			TurnID:        "turn-admit",
			EpisodeID:     "ep-admit",
			SessionID:     "sess-admit",
			RootScopeID:   "sess-admit",
			ObligationIDs: []string{subagentbatch.BackgroundJobObligationID("job-admit")},
			ParkedAt:      time.Now().UTC(),
		}))
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			Suspensions:    batches,
			ParentStates:   staticParentTurnResolver{snapshot: admissionParkedSnapshot("sess-admit", "turn-admit", "ep-admit")},
			BackgroundJobs: stubAdmissionBackgroundJobs{"job-admit": false},
		})
		in := baseInput
		in.ObligationID = "job-admit"
		result, err := service.Evaluate(ctx, in)
		require.NoError(t, err)
		require.Equal(t, RetryAdmission, result.Decision)
		require.Equal(t, "required_obligations_pending", result.Reason)
	})

	t.Run("required pending obligation retries", func(t *testing.T) {
		batches := newAdmissionBatchStore(t, "admit-pending")
		batchID := seedAdmissionParkedBatch(t, batches, subagentbatch.BatchRunning, "ep-admit")
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			Suspensions:  batches,
			ParentStates: staticParentTurnResolver{snapshot: admissionParkedSnapshot("sess-admit", "turn-admit", "ep-admit")},
		})
		in := baseInput
		in.ObligationID = batchID
		result, err := service.Evaluate(ctx, in)
		require.NoError(t, err)
		require.Equal(t, RetryAdmission, result.Decision)
		require.Equal(t, "required_obligations_pending", result.Reason)
	})

	t.Run("finalized parent is notification only", func(t *testing.T) {
		batches := newAdmissionBatchStore(t, "admit-finalized")
		batchID := seedAdmissionParkedBatch(t, batches, subagentbatch.BatchCompleted, "ep-admit")
		snapshot := admissionParkedSnapshot("sess-admit", "turn-admit", "ep-admit")
		snapshot.Phase = ParentTurnFinalized
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			Suspensions:  batches,
			ParentStates: staticParentTurnResolver{snapshot: snapshot},
		})
		in := baseInput
		in.ObligationID = batchID
		result, err := service.Evaluate(ctx, in)
		require.NoError(t, err)
		require.Equal(t, NotifyOnly, result.Decision)
	})

	t.Run("no matching suspension is notification only", func(t *testing.T) {
		batches := newAdmissionBatchStore(t, "admit-no-suspension")
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			Suspensions:  batches,
			ParentStates: staticParentTurnResolver{snapshot: &ParentTurnSnapshot{SessionID: "sess-admit", Status: "idle", Phase: ParentTurnFinalized}},
		})
		result, err := service.Evaluate(ctx, baseInput)
		require.NoError(t, err)
		require.Equal(t, NotifyOnly, result.Decision)
	})

	t.Run("detached policy is notification only", func(t *testing.T) {
		batches := newAdmissionBatchStore(t, "admit-detached")
		seedAdmissionParkedBatch(t, batches, subagentbatch.BatchCompleted, "ep-admit")
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			Suspensions:  batches,
			ParentStates: staticParentTurnResolver{snapshot: admissionParkedSnapshot("sess-admit", "turn-admit", "ep-admit")},
		})
		in := baseInput
		in.FinalizationPolicy = string(subagentbatch.FinalizationPolicyDetached)
		result, err := service.Evaluate(ctx, in)
		require.NoError(t, err)
		require.Equal(t, NotifyOnly, result.Decision)
	})

	t.Run("stale episode is rejected", func(t *testing.T) {
		batches := newAdmissionBatchStore(t, "admit-stale")
		batchID := seedAdmissionParkedBatch(t, batches, subagentbatch.BatchCompleted, "ep-new")
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			Suspensions:  batches,
			ParentStates: staticParentTurnResolver{snapshot: admissionParkedSnapshot("sess-admit", "turn-admit", "ep-new")},
		})
		in := baseInput
		in.ObligationID = batchID
		result, err := service.Evaluate(ctx, in)
		require.NoError(t, err)
		require.Equal(t, RejectStale, result.Decision)
		require.Equal(t, "episode_mismatch", result.Reason)
	})

	t.Run("turn without episode is legacy and notification only", func(t *testing.T) {
		batches := newAdmissionBatchStore(t, "admit-turn-only")
		batchID := seedAdmissionParkedBatch(t, batches, subagentbatch.BatchCompleted, "ep-admit")
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			Suspensions:  batches,
			ParentStates: staticParentTurnResolver{snapshot: admissionParkedSnapshot("sess-admit", "turn-admit", "ep-admit")},
		})
		in := baseInput
		in.ObligationID = batchID
		in.ParentEpisodeID = ""
		result, err := service.Evaluate(ctx, in)
		require.NoError(t, err)
		require.Equal(t, NotifyOnly, result.Decision)
		require.Equal(t, "missing_parent_episode_identity", result.Reason)
	})

	t.Run("missing identity is notification only", func(t *testing.T) {
		batches := newAdmissionBatchStore(t, "admit-missing-id")
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			Suspensions:  batches,
			ParentStates: staticParentTurnResolver{snapshot: &ParentTurnSnapshot{SessionID: "sess-admit", Status: "idle", Phase: ParentTurnFinalized}},
		})
		result, err := service.Evaluate(ctx, ResumeAdmissionInput{
			RootScopeID:     "sess-admit",
			ParentSessionID: "sess-admit",
			EventKind:       WakeEventTerminal,
		})
		require.NoError(t, err)
		require.Equal(t, NotifyOnly, result.Decision)
	})

	t.Run("legacy progress is allowed for idle non-finalized parent", func(t *testing.T) {
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			ParentStates: staticParentTurnResolver{snapshot: &ParentTurnSnapshot{
				SessionID: "sess-admit",
				Status:    "idle",
				Phase:     ParentTurnUnknown,
			}},
		})
		result, err := service.Evaluate(ctx, ResumeAdmissionInput{
			RootScopeID:     "sess-admit",
			ParentSessionID: "sess-admit",
			EventKind:       WakeEventProgress,
			WakeReason:      WakeReasonProgressCheck,
		})
		require.NoError(t, err)
		require.Equal(t, ResumeLegacy, result.Decision)
	})

	t.Run("legacy progress is notification only after finalization", func(t *testing.T) {
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			ParentStates: staticParentTurnResolver{snapshot: &ParentTurnSnapshot{
				SessionID: "sess-admit",
				Status:    "idle",
				Phase:     ParentTurnFinalized,
			}},
		})
		result, err := service.Evaluate(ctx, ResumeAdmissionInput{
			RootScopeID:     "sess-admit",
			ParentSessionID: "sess-admit",
			EventKind:       WakeEventProgress,
			WakeReason:      WakeReasonProgressCheck,
		})
		require.NoError(t, err)
		require.Equal(t, NotifyOnly, result.Decision)
		require.Equal(t, "parent_turn_finalized", result.Reason)
	})

	t.Run("legacy progress waits while parent is busy", func(t *testing.T) {
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			ParentStates: staticParentTurnResolver{snapshot: &ParentTurnSnapshot{
				SessionID: "sess-admit",
				Status:    "running",
				Phase:     ParentTurnRunning,
			}},
		})
		result, err := service.Evaluate(ctx, ResumeAdmissionInput{
			RootScopeID:     "sess-admit",
			ParentSessionID: "sess-admit",
			EventKind:       WakeEventProgress,
			WakeReason:      WakeReasonProgressCheck,
		})
		require.NoError(t, err)
		require.Equal(t, RetryAdmission, result.Decision)
	})

	t.Run("approval with matching parked identity resumes legacy", func(t *testing.T) {
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			ParentStates: staticParentTurnResolver{snapshot: admissionParkedSnapshot("sess-admit", "turn-admit", "ep-admit")},
		})
		result, err := service.Evaluate(ctx, ResumeAdmissionInput{
			RootScopeID:     "sess-admit",
			ParentSessionID: "sess-admit",
			ParentTurnID:    "turn-admit",
			ParentEpisodeID: "ep-admit",
			EventKind:       WakeEventApproval,
			WakeReason:      WakeReasonApprovalRequired,
		})
		require.NoError(t, err)
		require.Equal(t, ResumeLegacy, result.Decision)
		require.Equal(t, "legacy_approval_resume", result.Reason)
	})

	t.Run("approval without parent identity is notification only", func(t *testing.T) {
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			ParentStates: staticParentTurnResolver{snapshot: admissionParkedSnapshot("sess-admit", "turn-admit", "ep-admit")},
		})
		result, err := service.Evaluate(ctx, ResumeAdmissionInput{
			RootScopeID:     "sess-admit",
			ParentSessionID: "sess-admit",
			EventKind:       WakeEventApproval,
			WakeReason:      WakeReasonApprovalRequired,
		})
		require.NoError(t, err)
		require.Equal(t, NotifyOnly, result.Decision)
		require.Equal(t, "approval_missing_parent_identity", result.Reason)
	})

	t.Run("approval after finalization is notification only", func(t *testing.T) {
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			ParentStates: staticParentTurnResolver{snapshot: &ParentTurnSnapshot{
				SessionID:          "sess-admit",
				Status:             "idle",
				FinalizedTurnID:    "turn-admit",
				FinalizedEpisodeID: "ep-admit",
				Phase:              ParentTurnFinalized,
			}},
		})
		result, err := service.Evaluate(ctx, ResumeAdmissionInput{
			RootScopeID:     "sess-admit",
			ParentSessionID: "sess-admit",
			ParentTurnID:    "turn-admit",
			ParentEpisodeID: "ep-admit",
			EventKind:       WakeEventApproval,
			WakeReason:      WakeReasonApprovalRequired,
		})
		require.NoError(t, err)
		require.Equal(t, NotifyOnly, result.Decision)
		require.Equal(t, "parent_turn_finalized", result.Reason)
	})

	t.Run("approval waits while parent is busy", func(t *testing.T) {
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			ParentStates: staticParentTurnResolver{snapshot: &ParentTurnSnapshot{
				SessionID:        "sess-admit",
				Status:           "running",
				CurrentTurnID:    "turn-admit",
				CurrentEpisodeID: "ep-admit",
				Phase:            ParentTurnRunning,
			}},
		})
		result, err := service.Evaluate(ctx, ResumeAdmissionInput{
			RootScopeID:     "sess-admit",
			ParentSessionID: "sess-admit",
			ParentTurnID:    "turn-admit",
			ParentEpisodeID: "ep-admit",
			EventKind:       WakeEventApproval,
			WakeReason:      WakeReasonApprovalRequired,
		})
		require.NoError(t, err)
		require.Equal(t, RetryAdmission, result.Decision)
		require.Equal(t, "parent_turn_busy", result.Reason)
	})

	t.Run("approval episode mismatch rejects stale", func(t *testing.T) {
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			ParentStates: staticParentTurnResolver{snapshot: admissionParkedSnapshot("sess-admit", "turn-admit", "ep-admit")},
		})
		result, err := service.Evaluate(ctx, ResumeAdmissionInput{
			RootScopeID:     "sess-admit",
			ParentSessionID: "sess-admit",
			ParentTurnID:    "turn-admit",
			ParentEpisodeID: "ep-old",
			EventKind:       WakeEventApproval,
			WakeReason:      WakeReasonApprovalRequired,
		})
		require.NoError(t, err)
		require.Equal(t, RejectStale, result.Decision)
		require.Equal(t, "approval_episode_mismatch", result.Reason)
	})

	t.Run("unknown legacy non-terminal without identity is notification only", func(t *testing.T) {
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			ParentStates: staticParentTurnResolver{snapshot: &ParentTurnSnapshot{
				SessionID: "sess-admit",
				Status:    "idle",
				Phase:     ParentTurnUnknown,
			}},
		})
		result, err := service.Evaluate(ctx, ResumeAdmissionInput{
			RootScopeID:     "sess-admit",
			ParentSessionID: "sess-admit",
			EventKind:       "legacy_check",
		})
		require.NoError(t, err)
		require.Equal(t, NotifyOnly, result.Decision)
		require.Equal(t, "legacy_non_terminal_missing_identity", result.Reason)
	})

	t.Run("missing turn is derived from obligation ledger", func(t *testing.T) {
		batches := newAdmissionBatchStore(t, "admit-derive-turn")
		batchID := seedAdmissionParkedBatch(t, batches, subagentbatch.BatchCompleted, "ep-admit")
		service := NewResumeAdmissionService(ResumeAdmissionConfig{
			Suspensions:  batches,
			ParentStates: staticParentTurnResolver{snapshot: admissionParkedSnapshot("sess-admit", "turn-admit", "ep-admit")},
		})
		result, err := service.Evaluate(ctx, ResumeAdmissionInput{
			RootScopeID:        "sess-admit",
			ParentSessionID:    "sess-admit",
			ObligationID:       batchID,
			FinalizationPolicy: string(subagentbatch.FinalizationPolicyRequired),
			EventKind:          WakeEventTerminal,
		})
		require.NoError(t, err)
		require.Equal(t, ResumeSameParkedTurn, result.Decision)
		require.Equal(t, "turn-admit", result.Input.ParentTurnID)
		require.Equal(t, "ep-admit", result.Input.ParentEpisodeID)
	})
}

func TestParentTurnSnapshotAdoptSuspension(t *testing.T) {
	record := &subagentbatch.TurnSuspension{
		SessionID: "sess-adopt",
		TurnID:    "turn-adopt",
		EpisodeID: "ep-adopt",
	}

	t.Run("busy runtime state wins", func(t *testing.T) {
		snapshot := &ParentTurnSnapshot{SessionID: "sess-adopt", Status: "running", Phase: ParentTurnRunning}
		require.False(t, snapshot.AdoptSuspension(record))
		require.Equal(t, ParentTurnRunning, snapshot.Phase)
		require.Empty(t, snapshot.SuspendedTurnID)
	})

	t.Run("different parked turn wins", func(t *testing.T) {
		snapshot := &ParentTurnSnapshot{
			SessionID:       "sess-adopt",
			Status:          "idle",
			SuspendedTurnID: "turn-other",
			Phase:           ParentTurnParked,
		}
		require.False(t, snapshot.AdoptSuspension(record))
		require.Equal(t, "turn-other", snapshot.SuspendedTurnID)
	})

	t.Run("same current turn becomes parked", func(t *testing.T) {
		snapshot := &ParentTurnSnapshot{
			SessionID:        "sess-adopt",
			Status:           "idle",
			CurrentTurnID:    "turn-adopt",
			CurrentEpisodeID: "ep-adopt",
			Phase:            ParentTurnRunning,
		}
		require.True(t, snapshot.AdoptSuspension(record))
		require.Equal(t, ParentTurnParked, snapshot.Phase)
		require.Empty(t, snapshot.CurrentTurnID)
		require.Equal(t, "turn-adopt", snapshot.SuspendedTurnID)
		require.Equal(t, "ep-adopt", snapshot.SuspendedEpisodeID)
	})

	t.Run("late suspension after finalization marker", func(t *testing.T) {
		snapshot := &ParentTurnSnapshot{
			SessionID:          "sess-adopt",
			Status:             "idle",
			FinalizedTurnID:    "turn-adopt",
			FinalizedEpisodeID: "ep-adopt",
			Phase:              ParentTurnFinalized,
		}
		require.True(t, snapshot.AdoptSuspension(record))
		require.Equal(t, ParentTurnParked, snapshot.Phase)
		require.Equal(t, "turn-adopt", snapshot.SuspendedTurnID)
	})

	t.Run("unrelated current turn wins", func(t *testing.T) {
		snapshot := &ParentTurnSnapshot{
			SessionID:     "sess-adopt",
			Status:        "idle",
			CurrentTurnID: "turn-other",
		}
		require.False(t, snapshot.AdoptSuspension(record))
		require.Equal(t, "turn-other", snapshot.CurrentTurnID)
	})
}

func TestResumeAdmissionClaimIsExactlyOnce(t *testing.T) {
	ctx := context.Background()
	batches := newAdmissionBatchStore(t, "admit-claim")
	batchID := seedAdmissionParkedBatch(t, batches, subagentbatch.BatchCompleted, "ep-admit")
	service := NewResumeAdmissionService(ResumeAdmissionConfig{
		Suspensions:  batches,
		ParentStates: staticParentTurnResolver{snapshot: admissionParkedSnapshot("sess-admit", "turn-admit", "ep-admit")},
	})
	result, err := service.Evaluate(ctx, ResumeAdmissionInput{
		RootScopeID:        "sess-admit",
		ParentSessionID:    "sess-admit",
		ParentTurnID:       "turn-admit",
		ParentEpisodeID:    "ep-admit",
		ObligationID:       batchID,
		FinalizationPolicy: string(subagentbatch.FinalizationPolicyRequired),
		EventKind:          WakeEventTerminal,
	})
	require.NoError(t, err)
	require.Equal(t, ResumeSameParkedTurn, result.Decision)

	claim, won, err := service.Claim(ctx, result)
	require.NoError(t, err)
	require.True(t, won)
	require.Equal(t, ResumeClaimStateClaimed, claim.State)

	_, won, err = service.Claim(ctx, result)
	require.NoError(t, err)
	require.False(t, won, "the second claim must lose the durable exactly-once boundary")

	require.NoError(t, service.MarkSubmitted(ctx, claim, "turn-model-1"))
	retry, err := service.Evaluate(ctx, ResumeAdmissionInput{
		RootScopeID:        "sess-admit",
		ParentSessionID:    "sess-admit",
		ParentTurnID:       "turn-admit",
		ParentEpisodeID:    "ep-admit",
		ObligationID:       batchID,
		FinalizationPolicy: string(subagentbatch.FinalizationPolicyRequired),
		EventKind:          WakeEventTerminal,
	})
	require.NoError(t, err)
	require.Equal(t, NotifyOnly, retry.Decision)
	require.Equal(t, "settlement_already_submitted", retry.Reason)
}

func TestParentTurnSnapshotWakeIdentity(t *testing.T) {
	cases := []struct {
		name     string
		snapshot *ParentTurnSnapshot
		wantTurn string
		wantEpi  string
	}{
		{
			name: "parked",
			snapshot: &ParentTurnSnapshot{
				Phase:              ParentTurnParked,
				SuspendedTurnID:    "turn-parked",
				SuspendedEpisodeID: "ep-parked",
			},
			wantTurn: "turn-parked",
			wantEpi:  "ep-parked",
		},
		{
			name: "finalized",
			snapshot: &ParentTurnSnapshot{
				Phase:              ParentTurnFinalized,
				FinalizedTurnID:    "turn-final",
				FinalizedEpisodeID: "ep-final",
			},
			wantTurn: "turn-final",
			wantEpi:  "ep-final",
		},
		{
			name: "running",
			snapshot: &ParentTurnSnapshot{
				Phase:            ParentTurnRunning,
				CurrentTurnID:    "turn-current",
				CurrentEpisodeID: "ep-current",
			},
			wantTurn: "turn-current",
			wantEpi:  "ep-current",
		},
		{
			name: "legacy fallback prefers current",
			snapshot: &ParentTurnSnapshot{
				CurrentTurnID:    "turn-current",
				CurrentEpisodeID: "ep-current",
				SuspendedTurnID:  "turn-parked",
			},
			wantTurn: "turn-current",
			wantEpi:  "ep-current",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			turnID, episodeID := tc.snapshot.WakeIdentity()
			require.Equal(t, tc.wantTurn, turnID)
			require.Equal(t, tc.wantEpi, episodeID)
		})
	}
}

func TestResumeAdmissionAllowsNextParkedEpochInSameEpisode(t *testing.T) {
	ctx := context.Background()
	batches := newAdmissionBatchStore(t, "admit-next-epoch")
	batchID := seedAdmissionParkedBatch(t, batches, subagentbatch.BatchCompleted, "ep-admit")
	service := NewResumeAdmissionService(ResumeAdmissionConfig{
		Suspensions:  batches,
		ParentStates: staticParentTurnResolver{snapshot: admissionParkedSnapshot("sess-admit", "turn-admit", "ep-admit")},
	})
	input := ResumeAdmissionInput{
		RootScopeID:        "sess-admit",
		ParentSessionID:    "sess-admit",
		ParentTurnID:       "turn-admit",
		ParentEpisodeID:    "ep-admit",
		ObligationID:       batchID,
		FinalizationPolicy: string(subagentbatch.FinalizationPolicyRequired),
		EventKind:          WakeEventTerminal,
	}
	first, err := service.Evaluate(ctx, input)
	require.NoError(t, err)
	require.Equal(t, ResumeSameParkedTurn, first.Decision)
	claim, won, err := service.Claim(ctx, first)
	require.NoError(t, err)
	require.True(t, won)
	require.NoError(t, service.MarkSubmitted(ctx, claim, "turn-model-1"))

	// Same logical episode, next park epoch: a new dispatch cohort must be able
	// to resume again instead of being blocked by the first settlement claim.
	record, ok, err := batches.GetTurnSuspension(ctx, "sess-admit", "turn-admit")
	require.NoError(t, err)
	require.True(t, ok)
	record.ParkedAt = record.ParkedAt.Add(time.Minute)
	require.NoError(t, batches.ParkTurnSuspension(ctx, record))

	second, err := service.Evaluate(ctx, input)
	require.NoError(t, err)
	require.Equal(t, ResumeSameParkedTurn, second.Decision)
	require.NotEqual(t, first.ClaimKey, second.ClaimKey)
}


func TestResumeAdmissionRecoversStaleProjectionClaim(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	batches := newAdmissionBatchStore(t, "admit-stale-projection")
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID: "turn-admit", EpisodeID: "ep-admit", SessionID: "sess-admit",
		RootScopeID: "sess-admit", ObligationIDs: []string{"batch-admit"},
		ParkedAt: now.Add(-20 * time.Minute),
	}))
	projection, ok := batches.(subagentbatch.ParkedTurnStateStore)
	require.True(t, ok)
	won, err := projection.ClaimParkedTurnResume(ctx, "sess-admit", "turn-admit", "recover-stale", now.Add(-10*time.Minute))
	require.NoError(t, err)
	require.True(t, won)

	service := NewResumeAdmissionService(ResumeAdmissionConfig{
		Suspensions: batches,
		ParentStates: staticParentTurnResolver{snapshot: &ParentTurnSnapshot{
			SessionID: "sess-admit", CurrentTurnID: "turn-admit", Phase: ParentTurnRunning,
		}},
		Now:             func() time.Time { return now },
		ClaimStaleAfter: time.Minute,
	})
	result, err := service.RecoverStaleClaimsDetailed(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, result.Submitted)

	state, found, err := projection.GetParkedTurnState(ctx, "sess-admit", "turn-admit")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.ParkedTurnStateSubmitted, state.State)
	require.False(t, state.SubmittedAt.IsZero())
}

func TestResumeClaimModelTurnIDPrefersLogicalTurn(t *testing.T) {
	require.Equal(t, "turn-logical", resumeClaimModelTurnID(ResumeClaim{ParentTurnID: "turn-logical"}, "wake-a,wake-b"))
	require.Equal(t, "wake-a,wake-b", resumeClaimModelTurnID(ResumeClaim{}, "wake-a,wake-b"))
}

// TestResumeAdmissionRenewsClaimBeforeRecovery proves the lease heartbeat is a
// real fence: a long-running delivery that refreshes claimed_at must not be
// recovered as stale, the old version cannot complete a terminal transition,
// and the renewed version is the only token that can submit the claim.
func TestDrainRunnableWithAdmissionConsumesNotifyOnlyWithoutTurn(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t, "admit-drain-notify")
	scheduler := NewWakeScheduler(store, WakeSchedulerConfig{})
	_, err := scheduler.ScheduleWake(ctx, WakeRequest{
		RootScopeID:           "sess-drain",
		TargetParentSessionID: "sess-drain",
		TurnID:                "turn-drain",
		ParentEpisodeID:       "ep-drain",
		FinalizationPolicy:    string(subagentbatch.FinalizationPolicyDetached),
		WakeReason:            "background_job_completed",
		ObligationID:          "job-1",
		EventKind:             WakeEventTerminal,
		EventSeq:              9,
	})
	require.NoError(t, err)

	claimed, digest, err := scheduler.DrainRunnableWithAdmission(ctx, "sess-drain", "", "sess-drain", nil,
		func(context.Context, WakePending) (ResumeAdmissionDecision, error) {
			return NotifyOnly, nil
		})
	require.NoError(t, err)
	require.Empty(t, claimed)
	require.Nil(t, digest)
	pending, err := store.ListWakePending(ctx, WakeFilter{RootScopeID: "sess-drain", UnclaimedOnly: true})
	require.NoError(t, err)
	require.Empty(t, pending, "notification-only must close the wake row")
	delivered, err := store.IsWakeDelivered(ctx, DeriveNotifyKey("turn-drain", "job-1", WakeEventTerminal, 9))
	require.NoError(t, err)
	require.True(t, delivered, "notification-only consumption must suppress replay wakes")
}
