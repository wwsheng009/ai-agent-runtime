package memoryassembly

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

// MaintenanceHost is the host-owned half of the memory maintenance loop.
// Runtime methods stay on the shared object; only host-specific logging and
// consolidation construction are callbacks.
type MaintenanceHost interface {
	RunConsolidation(context.Context) error
}

type MaintenanceOptions struct {
	Runtime *memoryruntime.Runtime
	Config  *runtimecfg.RuntimeConfig
	Host    MaintenanceHost
	OnError func(stage string, err error)
	// OnStage receives every stage outcome, including successful/no-op stages.
	// This is additive so existing hosts can continue using OnError only.
	OnStage func(stage, result string)

	// OwnerID is normally generated once per maintenance-loop incarnation.
	// The other lease settings are injectable for bounded tests/embedders.
	OwnerID            string
	OwnerKind          string
	OwnerLeaseTTL      time.Duration
	OwnerRetryInterval time.Duration
}

const (
	defaultMaintenanceOwnerKind  = "runtime"
	defaultMaintenanceLeaseTTL   = time.Minute
	defaultMaintenanceLeaseRetry = 5 * time.Second
)

// MaintenanceEnabled reports whether any ticker/maintenance feature is on.
func MaintenanceEnabled(opts MaintenanceOptions) bool {
	cfg := deriveMaintenanceSchedule(opts)
	return cfg.compactRefreshEnabled || cfg.idleEnabled || cfg.consolidationEnabled || cfg.retentionEnabled ||
		cfg.lifecycleEnabled || cfg.turnDigestEnabled || cfg.captureEnabled ||
		cfg.startupRecovery || cfg.freshnessEnabled || cfg.periodicCaptureExtraction ||
		cfg.jobDeadlineRepairEnabled || cfg.coreRebuildEnabled || cfg.dreamingEnabled
}

// StartMaintenance starts the shared ticker loop and returns a stop function
// that cancels the loop and waits for its goroutine. The returned stop is
// always non-nil.
func StartMaintenance(ctx context.Context, opts MaintenanceOptions) func() {
	if !MaintenanceEnabled(opts) {
		return func() {}
	}
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMaintenance(loopCtx, opts)
	}()
	return func() {
		cancel()
		timer := time.NewTimer(2 * time.Minute)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			if opts.OnError != nil {
				opts.OnError("maintenance_stop_timeout", context.DeadlineExceeded)
			}
		}
	}
}

type maintenanceSchedule struct {
	compactRefreshEnabled      bool
	idleEnabled                bool
	consolidationEnabled       bool
	retentionEnabled           bool
	lifecycleEnabled           bool
	freshnessEnabled           bool
	turnDigestEnabled          bool
	rollupRecoveryEnabled      bool
	turnThresholdEnabled       bool
	captureEnabled             bool
	startupRecovery            bool
	captureStartupWorker       bool
	periodicCaptureExtraction  bool
	captureExtractionInterval  time.Duration
	captureExtractionBatchSize int
	coreRebuildEnabled         bool
	coreRebuildInterval        time.Duration
	dreamingEnabled            bool
	dreamingInterval           time.Duration
	dreamingLimit              int
	dreamingMaxTokens          int
	dreamingShadow             bool
	dreamingRetentionDays      int
	jobDeadlineRepairEnabled   bool
	jobDeadlineRepairInterval  time.Duration
	jobDeadlineRepairBatchSize int
	idleExtractMinutes         int
	freshnessInterval          time.Duration
}

func deriveMaintenanceSchedule(opts MaintenanceOptions) maintenanceSchedule {
	cfg := opts.Config
	rt := opts.Runtime
	result := maintenanceSchedule{}
	if cfg == nil || rt == nil {
		return result
	}
	generation := cfg.Memory.Generation
	_, result.compactRefreshEnabled = (CompactMemoryRefresher{Runtime: rt}).CompactRefreshProject()
	trigger := strings.ToLower(strings.TrimSpace(generation.Trigger))
	result.idleEnabled = generation.Enabled && (trigger == "idle" || trigger == "both")
	result.consolidationEnabled = cfg.Memory.Consolidation.Enabled
	result.retentionEnabled = cfg.Memory.Injection.RecallTrace.RetentionDays > 0 ||
		cfg.Memory.Feedback.ExposureRetentionDays > 0
	result.lifecycleEnabled = cfg.Memory.Retention.Enabled
	result.freshnessEnabled = cfg.Memory.Freshness.Enabled
	result.freshnessInterval = time.Duration(cfg.Memory.Freshness.RevalidateIntervalHours) * time.Hour
	if result.freshnessInterval <= 0 {
		result.freshnessInterval = 24 * time.Hour
	}
	result.turnDigestEnabled = generation.Enabled && generation.TurnDigest.Enabled
	result.rollupRecoveryEnabled = result.turnDigestEnabled &&
		rt.Config.TurnDigestWindowSummaryEnabled
	captureExtraction := cfg.Memory.Maintenance.CaptureExtraction
	result.turnThresholdEnabled = generation.Enabled && generation.TurnDigest.Enabled &&
		captureExtraction.Enabled && trigger == string(memoryruntime.TriggerTurnThreshold)
	// Capture/materialization is independent from the LLM generation gate. A
	// disabled generator must not strand canonical receipts; they remain
	// materializable and visible as queued/deferred work.
	result.captureEnabled = generation.TurnDigest.Enabled
	result.periodicCaptureExtraction = captureExtraction.Enabled &&
		trigger != string(memoryruntime.TriggerTurnThreshold)
	result.captureExtractionInterval = captureExtraction.Interval
	if result.captureExtractionInterval <= 0 {
		result.captureExtractionInterval = 5 * time.Minute
	}
	coreRebuild := cfg.Memory.Core.Rebuild
	result.coreRebuildEnabled = coreRebuild.Enabled
	result.coreRebuildInterval = coreRebuild.Interval
	if result.coreRebuildInterval <= 0 {
		result.coreRebuildInterval = 24 * time.Hour
	}
	dreaming := cfg.Memory.Dreaming
	result.dreamingEnabled = dreaming.Enabled
	result.dreamingInterval = dreaming.Interval
	if result.dreamingInterval <= 0 {
		result.dreamingInterval = 24 * time.Hour
	}
	result.dreamingLimit = dreaming.Limit
	if result.dreamingLimit <= 0 {
		result.dreamingLimit = 20
	}
	if result.dreamingLimit > 100 {
		result.dreamingLimit = 100
	}
	result.dreamingMaxTokens = dreaming.MaxTokens
	if result.dreamingMaxTokens <= 0 {
		result.dreamingMaxTokens = 800
	}
	if result.dreamingMaxTokens > 4000 {
		result.dreamingMaxTokens = 4000
	}
	result.dreamingShadow = dreaming.Shadow
	result.dreamingRetentionDays = dreaming.RetentionDays
	if result.dreamingRetentionDays <= 0 {
		result.dreamingRetentionDays = 30
	}
	result.captureExtractionBatchSize = captureExtraction.BatchSize
	deadlineRepair := cfg.Memory.Maintenance.JobDeadlineRepair
	result.jobDeadlineRepairEnabled = deadlineRepair.Enabled
	result.jobDeadlineRepairInterval = deadlineRepair.Interval
	if result.jobDeadlineRepairInterval <= 0 {
		result.jobDeadlineRepairInterval = 30 * time.Minute
	}
	result.jobDeadlineRepairBatchSize = deadlineRepair.BatchSize
	if result.jobDeadlineRepairBatchSize <= 0 {
		result.jobDeadlineRepairBatchSize = 100
	}
	result.startupRecovery = generation.Enabled &&
		generation.TurnDigest.RecoveryOnStartup && trigger != "manual"
	result.captureStartupWorker = result.captureEnabled && result.startupRecovery
	result.idleExtractMinutes = rt.Config.TurnDigestIdleExtractMinutes
	if result.idleExtractMinutes <= 0 {
		result.idleExtractMinutes = 30
	}
	return result
}

func runMaintenance(ctx context.Context, opts MaintenanceOptions) {
	rt := opts.Runtime
	if rt == nil || rt.Store == nil {
		return
	}
	storeMode := strings.ToLower(strings.TrimSpace(rt.Store.Mode()))
	if storeMode != "on" && storeMode != "shadow" {
		rt.RecordMaintenanceSkip("memory_mode_" + storeMode)
		return
	}
	runMaintenanceOwned(ctx, opts)
}

func waitMaintenanceRetry(ctx context.Context, interval time.Duration) bool {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

func runMaintenanceOwned(ctx context.Context, opts MaintenanceOptions) {
	cfg := deriveMaintenanceSchedule(opts)
	rt := opts.Runtime
	if rt == nil {
		return
	}
	report := func(stage string, err error) {
		if err != nil && opts.OnError != nil {
			opts.OnError(stage, err)
		}
		result := "ok"
		if err != nil {
			result = err.Error()
		}
		if opts.OnStage != nil {
			opts.OnStage(stage, result)
		}
		rt.RecordMaintenanceStage(stage, result)
	}
	ownerID := strings.TrimSpace(opts.OwnerID)
	if ownerID == "" {
		ownerID = uuid.NewString()
	}
	ownerKind := strings.TrimSpace(opts.OwnerKind)
	if ownerKind == "" {
		ownerKind = defaultMaintenanceOwnerKind
	}
	leaseTTL := opts.OwnerLeaseTTL
	if leaseTTL <= 0 {
		leaseTTL = defaultMaintenanceLeaseTTL
	}
	retryInterval := opts.OwnerRetryInterval
	if retryInterval <= 0 {
		retryInterval = defaultMaintenanceLeaseRetry
	}
	runStage := func(stage string, fn func(context.Context) error) bool {
		var lease memorystore.MaintenanceLease
		for {
			acquiredLease, acquired, err := rt.Store.AcquireMaintenanceLease(
				ctx, ownerID, ownerKind, leaseTTL,
			)
			if err != nil {
				if ctx.Err() != nil {
					return false
				}
				report("maintenance_owner_acquire", err)
				if !waitMaintenanceRetry(ctx, retryInterval) {
					return false
				}
				continue
			}
			if !acquired {
				if !waitMaintenanceRetry(ctx, retryInterval) {
					return false
				}
				continue
			}
			lease = acquiredLease
			break
		}

		ownedCtx, cancel := context.WithCancel(ctx)
		leaseCtx := memorystore.WithMaintenanceLease(ownedCtx, lease)
		heartbeatDone := make(chan struct{})
		go func() {
			defer close(heartbeatDone)
			interval := leaseTTL / 3
			if interval <= 0 {
				interval = time.Second
			}
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-ownedCtx.Done():
					return
				case <-ticker.C:
					if _, renewErr := rt.Store.RenewMaintenanceLease(ownedCtx, lease, leaseTTL); renewErr != nil {
						report("maintenance_owner_renew", renewErr)
						cancel()
						return
					}
				}
			}
		}()

		stageCtx, stageCancel := context.WithTimeout(leaseCtx, 2*time.Minute)
		err := executeMaintenanceStage(stageCtx, fn)
		stageCancel()
		report(stage, err)
		if leaseErr := rt.Store.ValidateMaintenanceLeaseContext(leaseCtx); leaseErr != nil {
			report(stage+"_lease", leaseErr)
		}
		cancel()
		<-heartbeatDone
		releaseCtx, releaseCancel := context.WithTimeout(context.Background(), 2*time.Second)
		if releaseErr := rt.Store.ReleaseMaintenanceLease(releaseCtx, lease); releaseErr != nil &&
			!errors.Is(releaseErr, memorystore.ErrMaintenanceLeaseLost) {
			report("maintenance_owner_release", releaseErr)
		}
		releaseCancel()
		return ctx.Err() == nil
	}
	if cfg.captureEnabled {
		if !runStage("capture_materialization", func(stageCtx context.Context) error {
			limit := rt.Config.TurnDigestMaxDigestsPerRun
			if cfg.captureExtractionBatchSize > 0 && (limit <= 0 || cfg.captureExtractionBatchSize < limit) {
				limit = cfg.captureExtractionBatchSize
			}
			_, err := rt.MaterializeTurnCaptureReceipts(stageCtx, limit)
			return err
		}) {
			return
		}
	}
	// A compact commits the transcript before running project-memory effects.
	// Recover the durable post-compact outbox before ordinary extraction so a
	// process that died between those two boundaries does not leave the next
	// prompt on the stale memory revision indefinitely.
	recoverRefresh := func(stageCtx context.Context) error {
		return maintenanceRunError(rt.RunPendingCompactionRefreshJobs(stageCtx, cfg.captureExtractionBatchSize))
	}
	var refreshTick <-chan time.Time
	if cfg.compactRefreshEnabled {
		if !runStage("compact_refresh_recovery", recoverRefresh) {
			return
		}
		// A startup scan can precede the crashed process's lease expiry.
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		refreshTick = ticker.C
	}
	if cfg.jobDeadlineRepairEnabled {
		if !runStage("job_deadline_repair", func(stageCtx context.Context) error {
			_, err := rt.Store.RepairMissingJobDeadlines(stageCtx, memorystore.JobDeadlineRepairOptions{
				Limit:  cfg.jobDeadlineRepairBatchSize,
				Reason: "automatic maintenance deadline repair",
			})
			return err
		}) {
			return
		}
	}
	var extractionBlocked bool
	if cfg.captureStartupWorker {
		if !runStage("capture_extraction_recovery", func(stageCtx context.Context) error {
			run, err := rt.RunDueCaptureJobsBounded(
				stageCtx, memoryruntime.TriggerStartup, cfg.captureExtractionBatchSize,
			)
			extractionBlocked = run.ExtractionBlocked
			return maintenanceRunError(run, err)
		}) {
			return
		}
	}
	if cfg.startupRecovery && !extractionBlocked {
		// This stage is deliberately legacy-only. Receipt-backed work was
		// materialized and claimed above; RecoverPendingPhase1 skips any session
		// that has a canonical capture receipt.
		if !runStage("legacy_phase1_recovery", func(stageCtx context.Context) error {
			return maintenanceRunError(rt.RecoverPendingPhase1(stageCtx, memoryruntime.TriggerStartup))
		}) {
			return
		}
	}
	if cfg.rollupRecoveryEnabled {
		if !runStage("rollup_recovery", func(stageCtx context.Context) error {
			return maintenanceRunError(rt.RecoverPendingRollups(stageCtx, maintenanceRollupTrigger(cfg)))
		}) {
			return
		}
	}
	if cfg.turnDigestEnabled {
		if !runStage("dead_letter_digest_convergence", func(stageCtx context.Context) error {
			_, err := rt.Store.ConvergeDeadLetterDigests(stageCtx, rt.Config.TurnDigestMaxDigestsPerRun)
			return err
		}) {
			return
		}
	}
	if cfg.freshnessEnabled {
		if !runStage("freshness", func(stageCtx context.Context) error {
			_, err := rt.SweepFreshness(stageCtx)
			return err
		}) {
			return
		}
	}
	digestEnabled := cfg.idleEnabled || cfg.captureEnabled || cfg.periodicCaptureExtraction || cfg.turnThresholdEnabled
	maintenanceEnabled := cfg.consolidationEnabled || cfg.retentionEnabled || cfg.lifecycleEnabled || cfg.freshnessEnabled
	lastFreshnessSweep := time.Now()
	var digestTicker, maintenanceTicker *time.Ticker
	var digestTick, maintenanceTick <-chan time.Time
	if digestEnabled {
		digestInterval := time.Duration(cfg.idleExtractMinutes) * time.Minute
		if (cfg.periodicCaptureExtraction || cfg.turnThresholdEnabled) &&
			(!cfg.idleEnabled || cfg.captureExtractionInterval < digestInterval) {
			digestInterval = cfg.captureExtractionInterval
		}
		digestTicker = time.NewTicker(digestInterval)
		digestTick = digestTicker.C
		defer digestTicker.Stop()
	}
	if maintenanceEnabled {
		maintenanceTicker = time.NewTicker(30 * time.Minute)
		maintenanceTick = maintenanceTicker.C
		defer maintenanceTicker.Stop()
	}
	var jobDeadlineRepairTicker *time.Ticker
	var jobDeadlineRepairTick <-chan time.Time
	if cfg.jobDeadlineRepairEnabled {
		jobDeadlineRepairTicker = time.NewTicker(cfg.jobDeadlineRepairInterval)
		jobDeadlineRepairTick = jobDeadlineRepairTicker.C
		defer jobDeadlineRepairTicker.Stop()
	}
	var coreRebuildTicker *time.Ticker
	var coreRebuildTick <-chan time.Time
	if cfg.coreRebuildEnabled {
		coreRebuildTicker = time.NewTicker(cfg.coreRebuildInterval)
		coreRebuildTick = coreRebuildTicker.C
		defer coreRebuildTicker.Stop()
	}
	var dreamingTicker *time.Ticker
	var dreamingTick <-chan time.Time
	if cfg.dreamingEnabled {
		dreamingTicker = time.NewTicker(cfg.dreamingInterval)
		dreamingTick = dreamingTicker.C
		defer dreamingTicker.Stop()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-refreshTick:
			if !runStage("compact_refresh_recovery", recoverRefresh) {
				return
			}
		case <-jobDeadlineRepairTick:
			if !runStage("job_deadline_repair", func(stageCtx context.Context) error {
				_, err := rt.Store.RepairMissingJobDeadlines(stageCtx, memorystore.JobDeadlineRepairOptions{
					Limit:  cfg.jobDeadlineRepairBatchSize,
					Reason: "automatic maintenance deadline repair",
				})
				return err
			}) {
				return
			}
		case <-coreRebuildTick:
			if !runStage("core_rebuild", func(stageCtx context.Context) error {
				_, err := memoryruntime.NewCoreRebuilder(rt.Store, rt.Config).Run(stageCtx)
				return err
			}) {
				return
			}
		case <-dreamingTick:
			if !runStage("dreaming", func(stageCtx context.Context) error {
				return RunDreamingStage(
					stageCtx, rt.Store, cfg.dreamingLimit, cfg.dreamingMaxTokens,
					cfg.dreamingShadow, cfg.dreamingRetentionDays, rt.DreamAnalyzer,
				)
			}) {
				return
			}
		case <-digestTick:
			if cfg.captureEnabled {
				if !runStage("capture_materialization", func(stageCtx context.Context) error {
					limit := rt.Config.TurnDigestMaxDigestsPerRun
					if cfg.captureExtractionBatchSize > 0 && (limit <= 0 || cfg.captureExtractionBatchSize < limit) {
						limit = cfg.captureExtractionBatchSize
					}
					_, err := rt.MaterializeTurnCaptureReceipts(stageCtx, limit)
					return err
				}) {
					return
				}
			}
			if cfg.idleEnabled {
				if !runStage("capture_extraction", func(stageCtx context.Context) error {
					return maintenanceRunError(rt.RunDueCaptureJobsBounded(
						stageCtx, memoryruntime.TriggerIdle, cfg.captureExtractionBatchSize,
					))
				}) {
					return
				}
			}
			if cfg.turnThresholdEnabled {
				if !runStage("capture_extraction_threshold", func(stageCtx context.Context) error {
					return maintenanceRunError(rt.RunTurnThreshold(stageCtx, rt.Config.MaxSessionsPerRun))
				}) {
					return
				}
			}
			if cfg.periodicCaptureExtraction && !cfg.idleEnabled {
				if !runStage("capture_extraction_maintenance", func(stageCtx context.Context) error {
					return maintenanceRunError(rt.RunDueCaptureJobsBounded(
						stageCtx, memoryruntime.TriggerSessionEnd, cfg.captureExtractionBatchSize,
					))
				}) {
					return
				}
			}
			if cfg.rollupRecoveryEnabled {
				if !runStage("rollup_recovery", func(stageCtx context.Context) error {
					return maintenanceRunError(rt.RecoverPendingRollups(stageCtx, maintenanceRollupTrigger(cfg)))
				}) {
					return
				}
			}
			if cfg.turnDigestEnabled {
				if !runStage("dead_letter_digest_convergence", func(stageCtx context.Context) error {
					_, err := rt.Store.ConvergeDeadLetterDigests(stageCtx, rt.Config.TurnDigestMaxDigestsPerRun)
					return err
				}) {
					return
				}
				if !runStage("turn_digest_retention", func(stageCtx context.Context) error {
					_, err := rt.PruneTurnDigests(stageCtx)
					return err
				}) {
					return
				}
				if !runStage("turn_window_retention", func(stageCtx context.Context) error {
					_, err := rt.PruneTurnWindows(stageCtx)
					return err
				}) {
					return
				}
			}
		case <-maintenanceTick:
			if cfg.consolidationEnabled && opts.Host != nil {
				if !runStage("consolidation", opts.Host.RunConsolidation) {
					return
				}
			}
			if cfg.lifecycleEnabled {
				if !runStage("lifecycle", func(stageCtx context.Context) error {
					_, err := rt.Store.SweepLifecycle(stageCtx, time.Now().UTC())
					return err
				}) {
					return
				}
			}
			if cfg.freshnessEnabled && time.Since(lastFreshnessSweep) >= cfg.freshnessInterval {
				if !runStage("freshness", func(stageCtx context.Context) error {
					_, err := rt.SweepFreshness(stageCtx)
					return err
				}) {
					return
				}
				lastFreshnessSweep = time.Now()
			}
			if cfg.retentionEnabled {
				if !runStage("diagnostics_retention", func(stageCtx context.Context) error {
					_, err := rt.Store.PruneDiagnostics(stageCtx, time.Now().UTC())
					return err
				}) {
					return
				}
			}
		}
	}
}

// Workers may finish a bounded sweep while some individual jobs fail. Keep
// per-job diagnostics in the store and report only counts to the scheduler.
func maintenanceRunError(run memoryruntime.RunResult, err error) error {
	if err != nil || (run.Failed == 0 && run.RollupFailed == 0) {
		return err
	}
	return fmt.Errorf("memory maintenance: processed=%d failed=%d rolled_up=%d rollup_failed=%d",
		run.Processed, run.Failed, run.RolledUp, run.RollupFailed)
}

func maintenanceRollupTrigger(cfg maintenanceSchedule) memoryruntime.Trigger {
	if cfg.idleEnabled {
		return memoryruntime.TriggerIdle
	}
	return memoryruntime.TriggerStartup
}

func executeMaintenanceStage(ctx context.Context, fn func(context.Context) error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("maintenance stage panic: %v", recovered)
		}
	}()
	return fn(ctx)
}
