package memoryassembly

import (
	"context"
	"strings"
	"testing"
	"time"

	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

type maintenanceDreamAnalyzer struct{}

func (maintenanceDreamAnalyzer) AnalyzeDream(context.Context, []memorystore.Episode) (memorystore.DreamAnalysis, error) {
	return memorystore.DreamAnalysis{
		Text: "## Maintenance reflection\n\nReuse the verified task workflow.", Model: "maintenance-model",
	}, nil
}

type maintenanceRollupSource struct {
	session memoryruntime.SessionRef
}

func (s *maintenanceRollupSource) ListSessions(context.Context, string, int) ([]memoryruntime.SessionRef, error) {
	return []memoryruntime.SessionRef{s.session}, nil
}

func (s *maintenanceRollupSource) ReadTranscript(
	context.Context, memoryruntime.SessionRef, int,
) (memoryruntime.Transcript, error) {
	return memoryruntime.Transcript{}, nil
}

type maintenanceRollupSummarizer struct {
	calls int
}

func (s *maintenanceRollupSummarizer) SummarizeWindow(
	context.Context, memoryruntime.WindowSummaryInput,
) (memoryruntime.WindowSummary, error) {
	s.calls++
	return memoryruntime.WindowSummary{Text: "Maintenance recovered L1 window summary"}, nil
}

func TestMaintenanceEnabledAndScheduleDerivation(t *testing.T) {
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Memory.Generation.Enabled = true
	cfg.Memory.Generation.Trigger = "idle"
	cfg.Memory.Generation.TurnDigest.Enabled = true
	cfg.Memory.Generation.TurnDigest.IdleExtractMinutes = 7
	cfg.Memory.Freshness.Enabled = true
	cfg.Memory.Freshness.RevalidateIntervalHours = 3
	rt := &memoryruntime.Runtime{Config: memoryruntime.Config{TurnDigestIdleExtractMinutes: 7}}

	enabled := MaintenanceEnabled(MaintenanceOptions{Runtime: rt, Config: cfg})
	if !enabled {
		t.Fatal("idle/turn-digest/freshness config must enable maintenance")
	}
	derived := deriveMaintenanceSchedule(MaintenanceOptions{Runtime: rt, Config: cfg})
	if !derived.idleEnabled || !derived.turnDigestEnabled || !derived.freshnessEnabled {
		t.Fatalf("unexpected derived flags: %+v", derived)
	}
	if derived.idleExtractMinutes != 7 {
		t.Fatalf("idle extract minutes = %d, want 7", derived.idleExtractMinutes)
	}
	if derived.freshnessInterval.Hours() != 3 {
		t.Fatalf("freshness interval = %s, want 3h", derived.freshnessInterval)
	}
	if derived.coreRebuildEnabled {
		t.Fatal("Core rebuild scheduler must remain opt-in by default")
	}
}

func TestMaintenanceRollupRecoveryRequiresWindowSummary(t *testing.T) {
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Memory.Generation.Enabled = true
	cfg.Memory.Generation.TurnDigest.Enabled = true
	cfg.Memory.Generation.TurnDigest.WindowSummaryEnabled = false
	rt := &memoryruntime.Runtime{}
	options := MaintenanceOptions{Runtime: rt, Config: cfg}

	if deriveMaintenanceSchedule(options).rollupRecoveryEnabled {
		t.Fatal("rollup recovery must stay disabled when window summaries are disabled")
	}
	cfg.Memory.Generation.TurnDigest.WindowSummaryEnabled = true
	rt.Config.TurnDigestWindowSummaryEnabled = true
	if !deriveMaintenanceSchedule(options).rollupRecoveryEnabled {
		t.Fatal("enabled window summaries must schedule independent rollup recovery")
	}
}

func TestMaintenanceRunErrorReportsPartialFailuresWithoutJobDetails(t *testing.T) {
	run := memoryruntime.RunResult{Processed: 2, Skipped: 1, Errors: []string{"private job details"}}
	if err := maintenanceRunError(run, nil); err != nil {
		t.Fatalf("skipped job reported as failure: %v", err)
	}
	run.Failed = 1
	if err := maintenanceRunError(run, nil); err == nil || err.Error() != "memory maintenance: processed=2 failed=1 rolled_up=0 rollup_failed=0" {
		t.Fatalf("unexpected extraction diagnostic: %v", err)
	}
	run.Failed, run.RollupFailed = 0, 1
	if err := maintenanceRunError(run, nil); err == nil || !strings.Contains(err.Error(), "rollup_failed=1") {
		t.Fatalf("missing rollup failure: %v", err)
	}
	if err := maintenanceRunError(run, context.Canceled); err != context.Canceled {
		t.Fatalf("stage error lost: %v", err)
	}
}

func TestMaintenanceRunsRollupOnlyWorkWithoutPendingExtraction(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, err := memorystore.New(memorystore.Config{
		Root: t.TempDir(), Mode: "on", ProjectKey: "maintenance-rollup-only",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	source := &maintenanceRollupSource{session: memoryruntime.SessionRef{
		ID: "rollup-only-session", SessionGeneration: 1, State: "closed",
		LastActivityAt: now,
	}}
	rt := memoryruntime.New(store, source, nil, nil, memoryruntime.Config{
		Mode: "on", ProjectKey: store.ProjectKey(),
		TurnDigestEnabled: true, TurnDigestWindowSummaryEnabled: true,
		TurnDigestWindowTurns: 1, TurnDigestMaxPendingPerSession: 20,
	})
	rt.Clock = func() time.Time { return now }
	summarizer := &maintenanceRollupSummarizer{}
	rt.WindowSummarizer = summarizer
	_, err = store.RecordTurnDigest(ctx, memorystore.TurnDigest{
		SessionID: source.session.ID, SessionGeneration: 1, TurnID: "rollup-only-turn",
		MessageSeqEnd: 2, Outcome: "success", AssistantText: "durable completed turn",
		Status: memorystore.TurnDigestDone, RollupStatus: memorystore.TurnDigestRollupPending,
	})
	if err != nil {
		t.Fatal(err)
	}

	config := runtimecfg.DefaultRuntimeConfig()
	config.Memory.Generation.Enabled = true
	config.Memory.Generation.Trigger = "session_end"
	config.Memory.Generation.TurnDigest.Enabled = true
	config.Memory.Generation.TurnDigest.WindowSummaryEnabled = true
	config.Memory.Generation.TurnDigest.RecoveryOnStartup = false
	config.Memory.Maintenance.CaptureExtraction.Enabled = false
	config.Memory.Maintenance.JobDeadlineRepair.Enabled = false
	config.Memory.Consolidation.Enabled = false
	config.Memory.Retention.Enabled = false
	config.Memory.Freshness.Enabled = false
	config.Memory.Core.Rebuild.Enabled = false
	config.Memory.Dreaming.Enabled = false
	config.Memory.Injection.RecallTrace.RetentionDays = 0
	config.Memory.Feedback.ExposureRetentionDays = 0

	var stages []string
	runMaintenanceOwned(ctx, MaintenanceOptions{
		Runtime: rt, Config: config,
		OnStage: func(stage, result string) {
			stages = append(stages, stage+"="+result)
			if stage == "rollup_recovery" {
				cancel()
			}
		},
	})

	if summarizer.calls != 1 {
		t.Fatalf("rollup summarizer calls = %d, want 1; stages=%v", summarizer.calls, stages)
	}
	assertCtx := context.Background()
	ready, err := store.ListTurnDigestsForRollup(assertCtx, source.session.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(ready) != 0 {
		t.Fatalf("rollup-only digests remain pending: %+v; stages=%v", ready, stages)
	}
	windows, err := store.ListTurnWindows(assertCtx, source.session.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 1 || windows[0].Status != memorystore.TurnWindowDone {
		t.Fatalf("rollup windows = %+v, want one done window; stages=%v", windows, stages)
	}
}

func TestMaintenanceConvergesHistoricalDeadLetterDigest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, err := memorystore.New(memorystore.Config{
		Root: t.TempDir(), Mode: "on", ProjectKey: "maintenance-dead-letter-convergence",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	job, err := store.EnsureJob(ctx, memorystore.MemoryJob{
		Kind: "phase1_extract/v2", JobKey: "legacy-dead-letter-job",
		Status:    memorystore.JobStatusDeadLetter,
		SessionID: "legacy-dead-letter-session", SessionGeneration: 1,
		CaptureReceiptID: "legacy-dead-letter-receipt",
		SourceStartSeq:   1, SourceEndSeq: 2, SourceRevision: 1, SourceHash: "legacy-range",
		LastError: "historical terminal failure", DeadLetterReason: "historical terminal failure",
		CreatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := store.RecordTurnDigest(ctx, memorystore.TurnDigest{
		SessionID: job.SessionID, SessionGeneration: job.SessionGeneration,
		TurnID: "legacy-dead-letter-turn", CaptureReceiptID: job.CaptureReceiptID,
		MessageSeqStart: 1, MessageSeqEnd: 2, SourceRevision: 1, RangeHash: job.SourceHash,
		ProcessJobID: job.ID, Status: memorystore.TurnDigestPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime := memoryruntime.New(store, nil, nil, nil, memoryruntime.Config{
		Mode: "on", TurnDigestEnabled: true,
	})

	config := runtimecfg.DefaultRuntimeConfig()
	config.Memory.Generation.Enabled = true
	config.Memory.Generation.Trigger = "session_end"
	config.Memory.Generation.TurnDigest.Enabled = true
	config.Memory.Generation.TurnDigest.WindowSummaryEnabled = false
	config.Memory.Generation.TurnDigest.RecoveryOnStartup = false
	config.Memory.Maintenance.CaptureExtraction.Enabled = false
	config.Memory.Maintenance.JobDeadlineRepair.Enabled = false
	config.Memory.Consolidation.Enabled = false
	config.Memory.Retention.Enabled = false
	config.Memory.Freshness.Enabled = false
	config.Memory.Core.Rebuild.Enabled = false
	config.Memory.Dreaming.Enabled = false
	config.Memory.Injection.RecallTrace.RetentionDays = 0
	config.Memory.Feedback.ExposureRetentionDays = 0

	var stages []string
	runMaintenanceOwned(ctx, MaintenanceOptions{
		Runtime: runtime, Config: config,
		OnStage: func(stage, result string) {
			stages = append(stages, stage+"="+result)
			if stage == "dead_letter_digest_convergence" {
				cancel()
			}
		},
	})
	assertCtx := context.Background()
	closed, err := store.GetTurnDigestByCaptureReceipt(assertCtx, job.CaptureReceiptID)
	if err != nil {
		t.Fatal(err)
	}
	if closed.ID != digest.ID || closed.Status != memorystore.TurnDigestInvalidated ||
		closed.RollupStatus != memorystore.TurnDigestRollupSkipped {
		t.Fatalf("historical digest not converged: %+v; stages=%v", closed, stages)
	}
}

func TestMaintenanceCoreRebuildScheduleIsOptInAndUsesConfiguredInterval(t *testing.T) {
	config := runtimecfg.DefaultRuntimeConfig()
	config.Memory.Generation.Enabled = false
	config.Memory.Generation.TurnDigest.Enabled = false
	config.Memory.Consolidation.Enabled = false
	config.Memory.Retention.Enabled = false
	config.Memory.Freshness.Enabled = false
	config.Memory.Injection.RecallTrace.RetentionDays = 0
	config.Memory.Feedback.ExposureRetentionDays = 0
	config.Memory.Core.Rebuild.Enabled = true
	config.Memory.Core.Rebuild.Interval = 3 * time.Minute

	runtime := &memoryruntime.Runtime{}
	options := MaintenanceOptions{Runtime: runtime, Config: config}
	schedule := deriveMaintenanceSchedule(options)
	if !MaintenanceEnabled(options) {
		t.Fatal("enabled Core rebuild must start maintenance")
	}
	if !schedule.coreRebuildEnabled {
		t.Fatal("Core rebuild scheduler was not derived")
	}
	if schedule.coreRebuildInterval != 3*time.Minute {
		t.Fatalf("core rebuild interval = %s, want 3m", schedule.coreRebuildInterval)
	}
}

func TestMaintenanceDreamingScheduleIsOptInAndUsesConfiguredInterval(t *testing.T) {
	config := runtimecfg.DefaultRuntimeConfig()
	config.Memory.Generation.Enabled = false
	config.Memory.Generation.TurnDigest.Enabled = false
	config.Memory.Consolidation.Enabled = false
	config.Memory.Retention.Enabled = false
	config.Memory.Freshness.Enabled = false
	config.Memory.Injection.RecallTrace.RetentionDays = 0
	config.Memory.Feedback.ExposureRetentionDays = 0
	config.Memory.Dreaming = runtimecfg.MemoryDreamingConfig{
		Enabled: true, Interval: 3 * time.Minute, Limit: 12, MaxTokens: 640,
		Shadow: true, RetentionDays: 14,
	}

	options := MaintenanceOptions{Runtime: &memoryruntime.Runtime{}, Config: config}
	schedule := deriveMaintenanceSchedule(options)
	if !MaintenanceEnabled(options) {
		t.Fatal("enabled Dreaming must start maintenance")
	}
	if !schedule.dreamingEnabled {
		t.Fatal("Dreaming scheduler was not derived")
	}
	if schedule.dreamingInterval != 3*time.Minute || schedule.dreamingLimit != 12 ||
		schedule.dreamingMaxTokens != 640 || !schedule.dreamingShadow ||
		schedule.dreamingRetentionDays != 14 {
		t.Fatalf("dreaming schedule = %+v", schedule)
	}
}

func TestRunDreamingStageCreatesOneProposedPatchAndCoalesces(t *testing.T) {
	ctx := context.Background()
	store, err := memorystore.New(memorystore.Config{
		Root: t.TempDir(), Mode: "on", ProjectKey: "maintenance-dreaming",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, taskID := range []string{"dream-a", "dream-b"} {
		if _, err := store.CreateEpisode(ctx, memorystore.EpisodeInput{
			TaskID: taskID, SessionID: "dream-session",
			Problem: "recurring maintenance problem", Result: "resolved",
			Outcome:        memorystore.EpisodeOutcomeSuccess,
			SourceEventIDs: []string{"dream-event-" + taskID},
			EndedAt:        time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	if err := RunDreamingStage(ctx, store, 10, 800, false, 30, nil); err != nil {
		t.Fatal(err)
	}
	runs, err := store.ListDreamRuns(ctx, 10)
	if err != nil || len(runs) != 1 || runs[0].PatchCount != 1 {
		t.Fatalf("dream runs = %+v, %v", runs, err)
	}
	patches, err := store.ListPatches(ctx, memorystore.PatchFilter{
		Status: memorystore.PatchStatusProposed, Limit: 10,
	})
	if err != nil || len(patches) != 1 {
		t.Fatalf("dream patches = %+v, %v", patches, err)
	}

	if err := RunDreamingStage(ctx, store, 10, 800, false, 30, nil); err != nil {
		t.Fatal(err)
	}
	runs, err = store.ListDreamRuns(ctx, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("coalesced dream runs = %+v, %v", runs, err)
	}
	patches, err = store.ListPatches(ctx, memorystore.PatchFilter{
		Status: memorystore.PatchStatusProposed, Limit: 10,
	})
	if err != nil || len(patches) != 1 {
		t.Fatalf("coalesced dream patches = %+v, %v", patches, err)
	}

	if _, err := store.RejectPatch(ctx, patches[0].ID, "operator", "not useful"); err != nil {
		t.Fatal(err)
	}
	if err := RunDreamingStage(ctx, store, 10, 800, false, 30, nil); err != nil {
		t.Fatal(err)
	}
	runs, err = store.ListDreamRuns(ctx, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("source-hash dedupe after rejection = %+v, %v", runs, err)
	}
}

func TestRunDreamingStageShadowRecordsPreviewWithoutPatch(t *testing.T) {
	ctx := context.Background()
	store, err := memorystore.New(memorystore.Config{
		Root: t.TempDir(), Mode: "on", ProjectKey: "maintenance-dreaming-shadow",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, taskID := range []string{"shadow-a", "shadow-b"} {
		if _, err := store.CreateEpisode(ctx, memorystore.EpisodeInput{
			TaskID: taskID, SessionID: "shadow-session",
			Problem: "shadow maintenance problem", Outcome: memorystore.EpisodeOutcomeSuccess,
			SourceEventIDs: []string{"shadow-event-" + taskID}, EndedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := RunDreamingStage(ctx, store, 10, 800, true, 30, maintenanceDreamAnalyzer{}); err != nil {
		t.Fatal(err)
	}
	runs, err := store.ListDreamRuns(ctx, 10)
	if err != nil || len(runs) != 1 || runs[0].PatchCount != 0 ||
		!strings.Contains(runs[0].ReflectionText, "verified task workflow") {
		t.Fatalf("shadow dream runs = %+v, %v", runs, err)
	}
	patches, err := store.ListPatches(ctx, memorystore.PatchFilter{Limit: 10})
	if err != nil || len(patches) != 0 {
		t.Fatalf("shadow dream patches = %+v, %v", patches, err)
	}
}

func TestMaintenanceDreamingSchedulerRunsBoundedWorker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, err := memorystore.New(memorystore.Config{
		Root: t.TempDir(), Mode: "on", ProjectKey: "maintenance-dreaming-loop",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, taskID := range []string{"loop-a", "loop-b"} {
		if _, err := store.CreateEpisode(ctx, memorystore.EpisodeInput{
			TaskID: taskID, SessionID: "loop-session",
			Problem: "periodic dream problem", Result: "resolved",
			Outcome:        memorystore.EpisodeOutcomeSuccess,
			SourceEventIDs: []string{"loop-event-" + taskID},
			EndedAt:        time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	config := runtimecfg.DefaultRuntimeConfig()
	config.Memory.Generation.Enabled = false
	config.Memory.Generation.TurnDigest.Enabled = false
	config.Memory.Consolidation.Enabled = false
	config.Memory.Retention.Enabled = false
	config.Memory.Freshness.Enabled = false
	config.Memory.Injection.RecallTrace.RetentionDays = 0
	config.Memory.Feedback.ExposureRetentionDays = 0
	config.Memory.Dreaming = runtimecfg.MemoryDreamingConfig{
		Enabled: true, Interval: 10 * time.Millisecond, Limit: 10, MaxTokens: 800,
	}

	stageEvents := make(chan string, 4)
	runtime := &memoryruntime.Runtime{
		Store: store, Config: memoryruntime.Config{Mode: "on"},
		DreamAnalyzer: maintenanceDreamAnalyzer{},
	}
	stop := StartMaintenance(ctx, MaintenanceOptions{
		Runtime: runtime, Config: config,
		OwnerID:            "maintenance-dream-owner",
		OwnerRetryInterval: 5 * time.Millisecond,
		OnStage: func(stage, result string) {
			if stage == "dreaming" {
				stageEvents <- result
			}
		},
	})
	defer stop()

	select {
	case result := <-stageEvents:
		if result != "ok" {
			t.Fatalf("dreaming stage result = %q", result)
		}
		stop()
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for automatic Dreaming")
	}

	runs, err := store.ListDreamRuns(context.Background(), 10)
	if err != nil || len(runs) != 1 || runs[0].PatchCount != 1 {
		t.Fatalf("automatic dream runs = %+v, %v", runs, err)
	}
	patches, err := store.ListPatches(context.Background(), memorystore.PatchFilter{
		Status: memorystore.PatchStatusProposed, Limit: 10,
	})
	if err != nil || len(patches) != 1 ||
		patches[0].ProposedMetadata["dream_model"] != "maintenance-model" {
		t.Fatalf("automatic dream patch = %+v, %v", patches, err)
	}
}

func TestMaintenanceCoreRebuildSchedulerRunsBoundedWorker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, err := memorystore.New(memorystore.Config{
		Root: t.TempDir(), Mode: "on", ProjectKey: "maintenance-core-rebuild",
	})
	if err != nil {
		t.Fatalf("New store: %v", err)
	}
	defer store.Close()

	pinned := true
	if _, err := store.Append(memorystore.AppendNoteOptions{
		Text:   "The maintenance scheduler may only propose a reviewed Core candidate.",
		Pinned: &pinned,
	}); err != nil {
		t.Fatalf("append pinned source: %v", err)
	}

	config := runtimecfg.DefaultRuntimeConfig()
	config.Memory.Mode = "on"
	config.Memory.Generation.Enabled = false
	config.Memory.Generation.TurnDigest.Enabled = false
	config.Memory.Consolidation.Enabled = false
	config.Memory.Retention.Enabled = false
	config.Memory.Freshness.Enabled = false
	config.Memory.Injection.RecallTrace.RetentionDays = 0
	config.Memory.Feedback.ExposureRetentionDays = 0
	config.Memory.Core.Rebuild.Enabled = true
	config.Memory.Core.Rebuild.Interval = 10 * time.Millisecond
	config.Memory.Core.Rebuild.MaxRecords = 4
	config.Memory.Core.Rebuild.MaxUsageRows = 4
	config.Memory.Core.Rebuild.TokenBudget = 240

	stageEvents := make(chan string, 4)
	runtime := &memoryruntime.Runtime{
		Store: store,
		Config: memoryruntime.Config{
			Mode:                    "on",
			WorkerID:                "maintenance-core-worker",
			CoreRebuildMaxRecords:   4,
			CoreRebuildMaxUsageRows: 4,
			CoreRebuildTokenBudget:  240,
		},
	}
	stop := StartMaintenance(ctx, MaintenanceOptions{
		Runtime:            runtime,
		Config:             config,
		OwnerID:            "maintenance-core-owner",
		OwnerRetryInterval: 5 * time.Millisecond,
		OnStage: func(stage, result string) {
			if stage == "core_rebuild" {
				stageEvents <- result
			}
		},
	})
	defer stop()

	select {
	case result := <-stageEvents:
		if result != "ok" {
			t.Fatalf("core rebuild stage result = %q", result)
		}
		stop()
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for automatic Core rebuild")
	}

	candidates, err := store.ListCore(ctx, memorystore.CoreMemoryFilter{
		Status: memorystore.CoreStatusCandidate, Limit: 10,
	})
	if err != nil {
		t.Fatalf("list Core candidates: %v", err)
	}
	if len(candidates) != 1 {
		t.Fatalf("automatic Core rebuild candidates = %d, want 1", len(candidates))
	}
	if candidates[0].Status != memorystore.CoreStatusCandidate {
		t.Fatalf("automatic Core rebuild status = %s, want candidate", candidates[0].Status)
	}
	if _, err := store.GetCore(ctx); err == nil {
		t.Fatal("automatic Core rebuild must not activate a candidate")
	}
}

func TestMaintenanceRecoveryAndCaptureSchedulePolicy(t *testing.T) {
	tests := []struct {
		name                  string
		trigger               string
		generationEnabled     bool
		captureEnabled        bool
		recoveryOnStartup     bool
		wantMaintenance       bool
		wantStartupRecovery   bool
		wantStartupExtraction bool
		wantIdle              bool
		wantTurnThreshold     bool
	}{
		{
			name:    "startup recovery enabled without idle trigger",
			trigger: "session_end", generationEnabled: true, captureEnabled: true,
			recoveryOnStartup: true, wantMaintenance: true,
			wantStartupRecovery: true, wantStartupExtraction: true,
		},
		{
			name:    "manual trigger does not become automatic startup recovery",
			trigger: "manual", generationEnabled: true, captureEnabled: true,
			recoveryOnStartup: true, wantMaintenance: true,
		},
		{
			name:    "disabled generation keeps durable capture materializer but no worker",
			trigger: "manual", generationEnabled: false, captureEnabled: true,
			recoveryOnStartup: true, wantMaintenance: true,
		},
		{
			name:    "idle trigger enables retry workers",
			trigger: "idle", generationEnabled: true, captureEnabled: true,
			recoveryOnStartup: false, wantMaintenance: true, wantIdle: true,
		},
		{
			name:    "turn threshold trigger uses the threshold worker",
			trigger: "turn_threshold", generationEnabled: true, captureEnabled: true,
			recoveryOnStartup: false, wantMaintenance: true, wantTurnThreshold: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := runtimecfg.DefaultRuntimeConfig()
			config.Memory.Generation.Trigger = test.trigger
			config.Memory.Generation.Enabled = test.generationEnabled
			config.Memory.Generation.TurnDigest.Enabled = test.captureEnabled
			config.Memory.Generation.TurnDigest.RecoveryOnStartup = test.recoveryOnStartup
			runtime := &memoryruntime.Runtime{Config: memoryruntime.Config{
				TurnDigestIdleExtractMinutes: 1,
			}}
			options := MaintenanceOptions{Runtime: runtime, Config: config}
			schedule := deriveMaintenanceSchedule(options)
			if enabled := MaintenanceEnabled(options); enabled != test.wantMaintenance {
				t.Fatalf("MaintenanceEnabled = %t, want %t", enabled, test.wantMaintenance)
			}
			if schedule.startupRecovery != test.wantStartupRecovery {
				t.Fatalf("startupRecovery = %t, want %t", schedule.startupRecovery, test.wantStartupRecovery)
			}
			if schedule.captureStartupWorker != test.wantStartupExtraction {
				t.Fatalf("captureStartupWorker = %t, want %t", schedule.captureStartupWorker, test.wantStartupExtraction)
			}
			if schedule.idleEnabled != test.wantIdle {
				t.Fatalf("idleEnabled = %t, want %t", schedule.idleEnabled, test.wantIdle)
			}
			if schedule.turnThresholdEnabled != test.wantTurnThreshold {
				t.Fatalf("turnThresholdEnabled = %t, want %t", schedule.turnThresholdEnabled, test.wantTurnThreshold)
			}
			if test.trigger == "turn_threshold" && schedule.periodicCaptureExtraction {
				t.Fatal("turn_threshold must not be bypassed by the generic periodic capture drain")
			}
		})
	}
}

func TestMaintenanceCaptureExtractionScheduleIndependentOfIdle(t *testing.T) {
	config := runtimecfg.DefaultRuntimeConfig()
	config.Memory.Generation.Trigger = "session_end"
	config.Memory.Generation.TurnDigest.RecoveryOnStartup = false
	config.Memory.Maintenance.CaptureExtraction.Interval = 2 * time.Minute
	runtime := &memoryruntime.Runtime{}
	options := MaintenanceOptions{Runtime: runtime, Config: config}
	schedule := deriveMaintenanceSchedule(options)
	if !MaintenanceEnabled(options) || !schedule.periodicCaptureExtraction || schedule.idleEnabled {
		t.Fatalf("session_end maintenance schedule = %+v", schedule)
	}
	if schedule.captureExtractionInterval != 2*time.Minute {
		t.Fatalf("capture extraction interval = %s", schedule.captureExtractionInterval)
	}
	config.Memory.Maintenance.CaptureExtraction.Enabled = false
	options.Config = config
	schedule = deriveMaintenanceSchedule(options)
	if MaintenanceEnabled(options) == false || schedule.periodicCaptureExtraction {
		t.Fatalf("disabled extraction schedule should not enable its drain: %+v", schedule)
	}
}

func TestMaintenanceRepairsHistoricalJobDeadlinesOnlyWithOwnerLease(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, err := memorystore.New(memorystore.Config{
		Root: t.TempDir(), Mode: "on", ProjectKey: "maintenance-deadline-repair",
	})
	if err != nil {
		t.Fatalf("New store: %v", err)
	}
	defer store.Close()

	oldest := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	jobs := make([]memorystore.MemoryJob, 0, 2)
	for i, createdAt := range []time.Time{oldest, oldest.Add(time.Hour)} {
		job, ensureErr := store.EnsureJob(context.Background(), memorystore.MemoryJob{
			Kind: "phase1_extract", JobKey: []string{"historical-old", "historical-new"}[i],
			Status: memorystore.JobStatusPending, CreatedAt: createdAt,
		})
		if ensureErr != nil {
			t.Fatalf("EnsureJob(%d): %v", i, ensureErr)
		}
		jobs = append(jobs, job)
	}
	db, err := sqliteutil.OpenFile(store.DBPath(), true)
	if err != nil {
		t.Fatalf("open fixture database: %v", err)
	}
	for _, job := range jobs {
		if _, err := db.ExecContext(context.Background(),
			`UPDATE memory_jobs SET deadline_at = NULL WHERE id = ?`, job.ID); err != nil {
			_ = db.Close()
			t.Fatalf("clear fixture deadline: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close fixture database: %v", err)
	}

	blocker, acquired, err := store.AcquireMaintenanceLease(
		context.Background(), "operator-hold", "test", time.Minute,
	)
	if err != nil || !acquired {
		t.Fatalf("acquire blocking lease = acquired:%t err:%v", acquired, err)
	}
	config := runtimecfg.DefaultRuntimeConfig()
	config.Memory.Generation.Enabled = false
	config.Memory.Generation.TurnDigest.Enabled = false
	config.Memory.Consolidation.Enabled = false
	config.Memory.Freshness.Enabled = false
	config.Memory.Retention.Enabled = false
	config.Memory.Maintenance.JobDeadlineRepair = runtimecfg.MemoryJobDeadlineRepairConfig{
		Enabled: true, BatchSize: 1, Interval: 100 * time.Millisecond,
	}
	runtime := &memoryruntime.Runtime{Store: store}
	stageEvents := make(chan string, 4)
	stop := StartMaintenance(ctx, MaintenanceOptions{
		Runtime: runtime, Config: config,
		OwnerID: "deadline-repair-loop", OwnerRetryInterval: 10 * time.Millisecond,
		OnStage: func(stage, result string) {
			if stage == "job_deadline_repair" {
				stageEvents <- result
			}
		},
	})
	defer stop()

	time.Sleep(50 * time.Millisecond)
	summary, err := store.SummarizeJobs(context.Background())
	if err != nil {
		t.Fatalf("summarize while lease is blocked: %v", err)
	}
	if summary.MissingDeadlineJobs != len(jobs) {
		t.Fatalf("blocked repair changed jobs: missing deadlines = %d, want %d",
			summary.MissingDeadlineJobs, len(jobs))
	}
	if err := store.ReleaseMaintenanceLease(context.Background(), blocker); err != nil {
		t.Fatalf("release blocking lease: %v", err)
	}

	for remaining := len(jobs) - 1; remaining >= 0; remaining-- {
		select {
		case result := <-stageEvents:
			if result != "ok" {
				t.Fatalf("deadline repair stage result = %q", result)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for deadline repair pass; %d jobs should remain", remaining)
		}
		summary, err = store.SummarizeJobs(context.Background())
		if err != nil {
			t.Fatalf("summarize after repair pass: %v", err)
		}
		if summary.MissingDeadlineJobs != remaining {
			t.Fatalf("missing deadlines after pass = %d, want %d",
				summary.MissingDeadlineJobs, remaining)
		}
	}
}

func TestMaintenanceTurnThresholdHonorsCaptureExtractionGate(t *testing.T) {
	config := runtimecfg.DefaultRuntimeConfig()
	config.Memory.Generation.Enabled = true
	config.Memory.Generation.Trigger = "turn_threshold"
	config.Memory.Generation.TurnDigest.Enabled = true
	config.Memory.Maintenance.CaptureExtraction.Enabled = false
	options := MaintenanceOptions{Runtime: &memoryruntime.Runtime{}, Config: config}

	schedule := deriveMaintenanceSchedule(options)
	if schedule.turnThresholdEnabled || schedule.periodicCaptureExtraction {
		t.Fatalf("disabled capture extraction must disable both workers: %+v", schedule)
	}
	if !schedule.captureEnabled {
		t.Fatal("turn receipt materialization remains independent from extraction")
	}
}

func TestMaintenanceStartStopIsSafeWhenDisabled(t *testing.T) {
	stop := StartMaintenance(context.Background(), MaintenanceOptions{})
	stop()
}

func TestMaintenanceModeOffRecordsSkipAndDoesNotAcquireLease(t *testing.T) {
	store, err := memorystore.New(memorystore.Config{
		Root: t.TempDir(), Mode: "off", ProjectKey: "maintenance-off-test",
		Retention: memorystore.RetentionPolicy{Enabled: true},
	})
	if err != nil {
		t.Fatalf("New store: %v", err)
	}
	defer store.Close()
	runtime := &memoryruntime.Runtime{Store: store}
	config := runtimecfg.DefaultRuntimeConfig()
	config.Memory.Retention.Enabled = true
	stop := StartMaintenance(context.Background(), MaintenanceOptions{
		Runtime: runtime, Config: config,
	})
	stop()
	stats := runtime.DigestStats()
	if stats.LastSkipReason != "memory_mode_off" {
		t.Fatalf("LastSkipReason = %q, want memory_mode_off", stats.LastSkipReason)
	}
	if !stats.LastMaintenanceAt.IsZero() {
		t.Fatalf("mode-off maintenance must not report a stage: %+v", stats)
	}
}

func TestMaintenanceReleasesLeaseWhileIdle(t *testing.T) {
	store, err := memorystore.New(memorystore.Config{
		Root: t.TempDir(), Mode: "on", ProjectKey: "maintenance-loop-test",
		Retention: memorystore.RetentionPolicy{Enabled: true},
	})
	if err != nil {
		t.Fatalf("New store: %v", err)
	}
	defer store.Close()

	config := runtimecfg.DefaultRuntimeConfig()
	config.Memory.Retention.Enabled = true
	runtime := &memoryruntime.Runtime{Store: store}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := StartMaintenance(ctx, MaintenanceOptions{
		Runtime:            runtime,
		Config:             config,
		OwnerID:            "maintenance-loop",
		OwnerLeaseTTL:      250 * time.Millisecond,
		OwnerRetryInterval: 10 * time.Millisecond,
	})

	competitor := "maintenance-contender"
	var acquiredWhileIdle bool
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		lease, acquired, acquireErr := store.AcquireMaintenanceLease(
			context.Background(), competitor, "test", time.Second,
		)
		if acquireErr != nil {
			t.Fatalf("observe maintenance owner: %v", acquireErr)
		}
		if acquired {
			if err := store.ReleaseMaintenanceLease(context.Background(), lease); err != nil {
				t.Fatalf("release idle competitor lease: %v", err)
			}
			acquiredWhileIdle = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !acquiredWhileIdle {
		stop()
		t.Fatal("maintenance loop must not hold the lease while idle")
	}

	stop()
	replacement, acquired, err := store.AcquireMaintenanceLease(
		context.Background(), competitor, "test", time.Second,
	)
	if err != nil || !acquired {
		t.Fatalf("acquire after stop = %+v, acquired=%v, err=%v", replacement, acquired, err)
	}
}
