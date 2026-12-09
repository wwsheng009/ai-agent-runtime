// SubagentBatchCoordinator runs durable, background-able subagent_spawn_batch
// batches. It is the host-side driver for the host-neutral
// internal/subagentbatch control plane: it persists a batch + task records,
// detaches a worker from the parent turn, and runs the existing
// SubagentScheduler as the execution kernel, mirroring every transition back
// into the BatchStore so lifecycle events can be recovered after restart.
//
// Design contract: docs/plan/spawn-subagents-async-supervisor-plan.md
// sections 4.2 (coordinator), 4.3 (model), 4.4 (execution modes) and 6.1
// (decoupling execution from the parent call stack).
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/uniqid"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// BatchStartOptions describes the durable metadata of one background batch.
type BatchStartOptions struct {
	TraceID          string
	ParentSessionID  string
	ParentTurnID     string
	ParentToolCallID string
	RootScopeID      string
	// ParentEpisodeID binds the batch execution to the parent logical episode so
	// a resumed parent can reject stale-episode obligations (U2).
	ParentEpisodeID string
	Depth           int
	// ParentPromptCacheKey 是派发时刻父会话的 prompt-cache key（§6.4），透传到
	// 子代理运行选项供父/子 key 对账；空串表示父 epoch 不可观测。
	ParentPromptCacheKey string
	ExecutionMode        subagentbatch.ExecutionMode
	IdempotencyKey       string
	// BatchDeadline is an internal/operator budget. It is intentionally not
	// model-facing: the old wait_timeout_sec tool parameter was removed because
	// callers mistook it for a wait window and short values killed child runs
	// before their first model call.
	BatchDeadline time.Time
}

// BatchEmitter publishes a host-neutral lifecycle event. The loop wires it to
// its runtime event bus; tests can use it to assert on emitted transitions.
type BatchEmitter func(eventType string, payload map[string]interface{})

// BatchTerminalDeliveryStatus distinguishes a durable mailbox write from a
// compatibility fallback. A failed delivery remains recoverable from the
// terminal BatchStore record and must never be reported as delivered.
type BatchTerminalDeliveryStatus string

const (
	BatchTerminalDeliveryPersisted BatchTerminalDeliveryStatus = "persisted"
	BatchTerminalDeliveryFallback  BatchTerminalDeliveryStatus = "fallback"
	BatchTerminalDeliveryFailed    BatchTerminalDeliveryStatus = "failed"
)

// BatchTerminalNotification is the host-neutral terminal outbox item produced
// after the batch and all task results have reached durable terminal state.
type BatchTerminalNotification struct {
	Batch       subagentbatch.SubagentBatch
	EventType   string
	DeliveryKey string
	Payload     map[string]interface{}
}

// BatchTerminalDelivery is returned by a host terminal sink. DeliveryKey may
// be echoed by the sink when its durable mailbox uses a different canonical
// identifier; empty preserves the coordinator's deterministic key.
type BatchTerminalDelivery struct {
	Status           BatchTerminalDeliveryStatus
	DeliveryKey      string
	AlreadyDelivered bool
	Err              error
	// Attempts is how many times the sink was invoked before this outcome
	// (0 for an in-memory duplicate that never called the sink).
	Attempts int
}

// BatchTerminalReplayResult summarizes one durable recovery scan. Failed
// deliveries remain in the terminal batch ledger and are safe to retry.
type BatchTerminalReplayResult struct {
	Scanned   int
	Delivered int
	Duplicate int
	Failed    int
}

// ParkedBatchResumeResult summarizes one durable resume scan. A parked batch
// is launched only when the child logical turn's required obligations are known
// terminal; an unreadable ledger leaves it parked instead of guessing.
type ParkedBatchResumeResult struct {
	Scanned     int
	Resumed     int
	StillParked int
	Failed      int
	Errors      []string
}

// BatchTerminalSink writes the terminal control-plane notification (normally
// to the parent session mailbox). It runs before the runtime display mirror.
type BatchTerminalSink func(ctx context.Context, notification BatchTerminalNotification) BatchTerminalDelivery

// SubagentBatchCoordinatorConfig wires a coordinator to its durable store,
// execution kernel and event sink.
type SubagentBatchCoordinatorConfig struct {
	Store              subagentbatch.BatchStore
	Scheduler          *SubagentScheduler
	Emitter            BatchEmitter
	TerminalSink       BatchTerminalSink
	LifecycleProjector BatchLifecycleProjector
	// DefaultDeadline is an optional operator wall-clock budget applied when a
	// request carries no deadline. Zero (the default) means unbounded: the
	// parent controls convergence via subagent_close/subagent_cancel.
	DefaultDeadline         time.Duration
	TerminalDeliveryTimeout time.Duration
	// TerminalDeliveryAttempts bounds sink retries for one terminal
	// notification (default 3). A malformed mailbox database still fails fast;
	// a transient lock/IO hiccup no longer drops the only durable
	// "batch finished" notification.
	TerminalDeliveryAttempts int
	// TerminalDeliveryRetryDelay is the first backoff between attempts
	// (default 250ms, doubling per attempt).
	TerminalDeliveryRetryDelay time.Duration
	HeartbeatInterval          time.Duration
	// TaskProgressInterval enables throttled LastProgressAt write-back for
	// running background batches. Zero (the default) disables write-back
	// entirely, preserving the pre-M1 behavior of never touching
	// LastProgressAt. Hosts wire this from supervision.Config.TaskProgressInterval.
	TaskProgressInterval time.Duration
	// LiveSlotGate is the optional live-subagent admission gate shared by both
	// spawn paths. When set, StartBackground checks it before persisting a new
	// batch: a batch that would push the scope over agents.maxThreads is
	// rejected with an actionable error and no batch/task rows are written.
	// nil disables the check (pre-change behavior). Hosts wire this from
	// internal/subagentquota.
	LiveSlotGate SubagentLiveSlotGate
	// ParentHistoryFor, when set, resolves the parent session's completed-turn
	// history for fork requests (P2-1', task context=fork). The host closure
	// loads the parent session and returns its messages; BuildForkHistory in
	// the child factory performs the balanced-prefix trim, token-ceiling
	// check, and freeze. nil leaves fork tasks without a snapshot — each such
	// task then fails its child build with an actionable error instead of
	// silently degrading to fresh.
	ParentHistoryFor func(ctx context.Context, parentSessionID string) []types.Message
	// ObligationResolvers judge the child/team/job obligations that can keep a
	// parked child logical turn open. They are the same durable readers the
	// agent loop uses, so a batch resumer cannot disagree with the child's own
	// settle predicate after a restart.
	ObligationResolvers subagentbatch.ObligationResolvers
}

// SubagentLiveSlotGate admits (or rejects) a batch before it is persisted,
// based on how many live subagent identities the scope already holds across the
// agent registry and the batch ledger. It is implemented by the host
// (internal/subagentquota.Gate) and injected so the agent package stays
// host-neutral.
type SubagentLiveSlotGate interface {
	AdmitSubagentBatch(ctx context.Context, parentSessionID, rootScopeID string, requested int) error
}

// subagentExecutor is the kernel abstraction the coordinator drives. It is a
// small seam over *SubagentScheduler so tests can inject a fake executor and
// assert on durable batch lifecycle without spawning real child sessions.
type subagentExecutor interface {
	RunChildren(ctx context.Context, options SubagentRunOptions, tasks []SubagentTask) ([]SubagentResult, error)
}

// SubagentBatchCoordinator persists and drives background subagent batches.
type SubagentBatchCoordinator struct {
	store               subagentbatch.BatchStore
	executor            subagentExecutor
	emitter             BatchEmitter
	sink                BatchTerminalSink
	lifecycleProjector  BatchLifecycleProjector
	deadline            time.Duration
	deliveryTimeout     time.Duration
	deliveryAttempts    int
	deliveryRetryBase   time.Duration
	heartbeatEvery      time.Duration
	taskProgressEvery   time.Duration
	liveSlotGate        SubagentLiveSlotGate
	parentHistoryFor    func(ctx context.Context, parentSessionID string) []types.Message
	obligationResolvers subagentbatch.ObligationResolvers

	mu      sync.Mutex
	cancels map[string]context.CancelFunc
	owned   map[string]struct{}
	// abandoned is set after shutdown times out. It is intentionally separate
	// from owned: the worker may still unwind after its durable batch has been
	// orphaned, and late scheduler callbacks must not write task/result rows
	// back into a terminal record.
	abandoned map[string]struct{}
	workers   sync.WaitGroup
	stateMu   sync.Mutex
	closed    bool
	ownerID   string
	writeMu   sync.RWMutex

	terminalMu        sync.Mutex
	terminalDelivered map[string]struct{}
	emitterMu         sync.RWMutex
	lifecycleMu       sync.RWMutex

	taskProgressStats subagentTaskProgressStats
	progressErrMu     sync.Mutex
	progressErrLast   time.Time
	resumerOnce       sync.Once
}

// SubagentTaskProgressCounts is a point-in-time snapshot of the coordinator's
// TaskProgressInterval write-back counters. Hosts render it on /debug
// supervision to distinguish "producer is writing" from "throttled" and
// "dropped by CAS/terminal fence".
type SubagentTaskProgressCounts struct {
	// Writes counts durable LastProgressAt stamps committed by the
	// write-back: forced started/settle transitions plus throttled
	// refreshes.
	Writes int64
	// WindowSkipped counts refresh attempts coalesced because the task
	// already reported progress inside the current throttle window.
	WindowSkipped int64
	// ConflictsDropped counts CAS/fence rejections (stale version, terminal
	// task or batch) that are intentionally dropped without retry.
	ConflictsDropped int64
	// Errors counts write-back failures other than conflicts (best-effort).
	Errors int64
}

type subagentTaskProgressStats struct {
	writes           atomic.Int64
	windowSkipped    atomic.Int64
	conflictsDropped atomic.Int64
	errors           atomic.Int64
}

// taskProgressErrorEmitMinInterval throttles the best-effort
// subagent.batch.progress debug event so a persistently failing store cannot
// produce an event storm from the refresh ticker.
const taskProgressErrorEmitMinInterval = time.Second

// Terminal delivery retry policy (see TerminalDeliveryAttempts). The whole
// retry sequence stays inside TerminalDeliveryTimeout, so a hung sink cannot
// extend a worker's terminal path beyond the configured budget.
const (
	defaultTerminalDeliveryAttempts   = 3
	defaultTerminalDeliveryRetryDelay = 250 * time.Millisecond
)

// NewSubagentBatchCoordinator constructs a coordinator from a config. The
// store must be non-nil for StartBackground to work.
func NewSubagentBatchCoordinator(cfg SubagentBatchCoordinatorConfig) *SubagentBatchCoordinator {
	// Zero means "no wall-clock deadline": child sessions are long-lived and
	// their lifetime belongs to the parent (subagent_close/subagent_cancel).
	// A configured positive value remains an explicit operator budget.
	if cfg.DefaultDeadline < 0 {
		cfg.DefaultDeadline = 0
	}
	if cfg.TerminalDeliveryTimeout <= 0 {
		cfg.TerminalDeliveryTimeout = 5 * time.Second
	}
	if cfg.TerminalDeliveryAttempts <= 0 {
		cfg.TerminalDeliveryAttempts = defaultTerminalDeliveryAttempts
	}
	if cfg.TerminalDeliveryRetryDelay <= 0 {
		cfg.TerminalDeliveryRetryDelay = defaultTerminalDeliveryRetryDelay
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = time.Minute
	}
	var executor subagentExecutor
	if cfg.Scheduler != nil {
		executor = cfg.Scheduler
	}
	return &SubagentBatchCoordinator{
		store:               cfg.Store,
		executor:            executor,
		emitter:             cfg.Emitter,
		sink:                cfg.TerminalSink,
		lifecycleProjector:  cfg.LifecycleProjector,
		deadline:            cfg.DefaultDeadline,
		deliveryTimeout:     cfg.TerminalDeliveryTimeout,
		deliveryAttempts:    cfg.TerminalDeliveryAttempts,
		deliveryRetryBase:   cfg.TerminalDeliveryRetryDelay,
		heartbeatEvery:      cfg.HeartbeatInterval,
		taskProgressEvery:   cfg.TaskProgressInterval,
		liveSlotGate:        cfg.LiveSlotGate,
		parentHistoryFor:    cfg.ParentHistoryFor,
		obligationResolvers: cfg.ObligationResolvers,
		cancels:             make(map[string]context.CancelFunc),
		owned:               make(map[string]struct{}),
		abandoned:           make(map[string]struct{}),
		terminalDelivered:   make(map[string]struct{}),
		ownerID:             subagentbatch.NewID("coordinator"),
	}
}

// SetObligationResolvers installs or replaces the durable non-batch obligation
// readers used when deciding whether a parked child turn may resume. It is safe
// to call after construction: hosts often build the coordinator before the
// agent's resolver set is wired.
func (c *SubagentBatchCoordinator) SetObligationResolvers(resolvers subagentbatch.ObligationResolvers) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.obligationResolvers = resolvers
	c.mu.Unlock()
}

func (c *SubagentBatchCoordinator) obligationResolversSnapshot() subagentbatch.ObligationResolvers {
	if c == nil {
		return subagentbatch.ObligationResolvers{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.obligationResolvers
}

// SetLifecycleProjector installs or replaces the host lifecycle adapter. It
// is safe to call while workers are running; the callback is snapshotted before
// invocation and never called while coordinator write/terminal locks are held.
func (c *SubagentBatchCoordinator) SetLifecycleProjector(projector BatchLifecycleProjector) {
	if c == nil {
		return
	}
	c.lifecycleMu.Lock()
	c.lifecycleProjector = projector
	c.lifecycleMu.Unlock()
}

func (c *SubagentBatchCoordinator) lifecycleProjectorSnapshot() BatchLifecycleProjector {
	if c == nil {
		return nil
	}
	c.lifecycleMu.RLock()
	defer c.lifecycleMu.RUnlock()
	return c.lifecycleProjector
}

func (c *SubagentBatchCoordinator) coordinatorOwnerID() string {
	if c == nil {
		return ""
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if strings.TrimSpace(c.ownerID) == "" {
		c.ownerID = subagentbatch.NewID("coordinator")
	}
	return c.ownerID
}

// SetTerminalSink installs the durable parent-notification sink. Hosts may use
// this after lazy coordinator creation without replacing the batch store.
func (c *SubagentBatchCoordinator) SetTerminalSink(sink BatchTerminalSink) {
	if c == nil {
		return
	}
	c.terminalMu.Lock()
	c.sink = sink
	c.terminalMu.Unlock()
}

// SetScheduler replaces the execution kernel without changing the durable
// store. Hosts that share a coordinator across actors call this before a new
// batch starts so the current actor remains the scheduler parent.
func (c *SubagentBatchCoordinator) SetScheduler(scheduler *SubagentScheduler) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if scheduler == nil {
		c.executor = nil
	} else {
		c.executor = scheduler
	}
	c.mu.Unlock()
}

// SetLiveSlotGate installs or replaces the live-subagent admission gate. Hosts
// that inject a shared coordinator use it to attach the same ceiling the
// coordinator was not constructed with; a nil gate disables the check.
func (c *SubagentBatchCoordinator) SetLiveSlotGate(gate SubagentLiveSlotGate) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.liveSlotGate = gate
	c.mu.Unlock()
}

// liveSlotGateSnapshot reads the gate without holding the lock while calling it
// (the gate performs store I/O and must not run under c.mu).
func (c *SubagentBatchCoordinator) liveSlotGateSnapshot() SubagentLiveSlotGate {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.liveSlotGate
}

// SetTerminalSinkAndReplay is safe to call repeatedly. The durable mailbox
// message id is the cross-process idempotency boundary; the in-memory marker
// only avoids re-running a sink within this coordinator instance. It installs
// a sink and performs a bounded terminal recovery scan without racing replay
// against sink configuration.
func (c *SubagentBatchCoordinator) SetTerminalSinkAndReplay(ctx context.Context, sink BatchTerminalSink, parentSessionID string, limit int) (BatchTerminalReplayResult, error) {
	c.SetTerminalSink(sink)
	return c.ReplayTerminalDeliveries(ctx, parentSessionID, limit)
}

// SetEmitter replaces the display-mirror sink without changing the durable
// store or scheduler. Hosts use this when a coordinator is shared/injected.
func (c *SubagentBatchCoordinator) SetEmitter(emitter BatchEmitter) {
	if c == nil {
		return
	}
	c.emitterMu.Lock()
	c.emitter = emitter
	c.emitterMu.Unlock()
}

// HasEmitter reports whether a display-mirror emitter is already installed.
// Hosts that inject a shared coordinator use it to keep the agent's own
// runtime-event emitter when the injected coordinator arrived without one:
// the lazy default path always installs one, so an injected coordinator with a
// nil emitter would otherwise silently stop streaming batch events.
func (c *SubagentBatchCoordinator) HasEmitter() bool {
	if c == nil {
		return false
	}
	c.emitterMu.RLock()
	defer c.emitterMu.RUnlock()
	return c.emitter != nil
}

// HasTerminalSink reports whether a durable parent-notification sink is
// installed. Hosts use it to prove the terminal mailbox bridge is wired: without
// a sink the batch terminal stops at the in-memory supervision row and the
// parent never gets the durable "batch finished" mailbox message.
func (c *SubagentBatchCoordinator) HasTerminalSink() bool {
	if c == nil {
		return false
	}
	c.terminalMu.Lock()
	defer c.terminalMu.Unlock()
	return c.sink != nil
}

// Store exposes the durable control plane (used by hosts for recovery).
func (c *SubagentBatchCoordinator) Store() subagentbatch.BatchStore {
	if c == nil {
		return nil
	}
	return c.store
}

// ReplayTerminalDeliveries scans durable terminal batches and retries their
// parent-mailbox notification. It is intended for host startup after the sink
// is configured. Mailbox message-id idempotency makes replay safe even when a
// previous process committed the row but crashed before recording success.
func (c *SubagentBatchCoordinator) ReplayTerminalDeliveries(ctx context.Context, parentSessionID string, limit int) (BatchTerminalReplayResult, error) {
	var result BatchTerminalReplayResult
	if c == nil || c.store == nil {
		return result, fmt.Errorf("subagent batch coordinator is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	filter := subagentbatch.BatchFilter{
		ParentSessionID: strings.TrimSpace(parentSessionID),
		Status: []subagentbatch.BatchStatus{
			subagentbatch.BatchCompleted,
			subagentbatch.BatchFailed,
			subagentbatch.BatchCanceled,
			subagentbatch.BatchTimedOut,
			subagentbatch.BatchOrphaned,
		},
		ExecutionMode: []subagentbatch.ExecutionMode{subagentbatch.ExecutionModeBackground},
		Limit:         limit,
	}
	batches, err := c.store.ListBatches(ctx, filter)
	if err != nil {
		return result, err
	}
	var deliveryErrors []error
	for i := range batches {
		if err := ctx.Err(); err != nil {
			return result, errors.Join(errors.Join(deliveryErrors...), err)
		}
		batch := batches[i]
		result.Scanned++
		eventType, deliveryKey, payload := terminalNotificationFromBatch(&batch)
		if projectionErr := c.projectTerminalLifecycle(ctx, &batch, eventType, nil); projectionErr != nil {
			result.Failed++
			deliveryErrors = append(deliveryErrors, fmt.Errorf("batch %s: lifecycle projection: %w", batch.BatchID, projectionErr))
			payload["supervision_projection_error"] = projectionErr.Error()
		}
		if strings.TrimSpace(batch.ParentSessionID) == "" {
			result.Failed++
			deliveryErrors = append(deliveryErrors, fmt.Errorf("batch %s: parent session id is empty", batch.BatchID))
			continue
		}
		delivery := c.deliverTerminalOnce(ctx, &batch, eventType, deliveryKey, payload)
		if delivery.Err != nil || delivery.Status == BatchTerminalDeliveryFailed {
			result.Failed++
			deliveryErr := delivery.Err
			if deliveryErr == nil {
				deliveryErr = fmt.Errorf("terminal sink reported failed delivery")
			}
			deliveryErrors = append(deliveryErrors, fmt.Errorf("batch %s: %w", batch.BatchID, deliveryErr))
			continue
		}
		if delivery.AlreadyDelivered {
			result.Duplicate++
			continue
		}
		result.Delivered++
		c.recordTerminalDelivery(batch.BatchID, eventType, deliveryKey, delivery, payload)
		payload["replayed"] = true
		c.emit(eventType, payload)
	}
	return result, errors.Join(deliveryErrors...)
}

// StartBackground persists a batch (and its task records) and returns
// immediately with the durable handle; the worker keeps running after the
// parent turn returns. When IdempotencyKey is set and an existing batch holds
// the same key under the same parent session, the existing batch is returned
// and no duplicate batch is created.
func (c *SubagentBatchCoordinator) StartBackground(parentCtx context.Context, opts BatchStartOptions, tasks []SubagentTask) (*subagentbatch.SubagentBatch, error) {
	if c == nil || c.store == nil {
		return nil, fmt.Errorf("subagent batch coordinator is not configured")
	}
	c.stateMu.Lock()
	closed := c.closed
	c.stateMu.Unlock()
	if closed {
		return nil, fmt.Errorf("subagent batch coordinator is closed")
	}
	c.mu.Lock()
	executorReady := c.executor != nil
	c.mu.Unlock()
	if !executorReady {
		// Never persist a queued batch that cannot execute. A nil scheduler used
		// to create a parked parent with two immediately failed child rows.
		return nil, fmt.Errorf("subagent batch scheduler is not configured")
	}
	c.coordinatorOwnerID()
	if len(tasks) == 0 {
		return nil, fmt.Errorf("subagent batch requires at least one task")
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}

	// Live-slot admission (agents.maxThreads across both spawn paths). It runs
	// before any durable row is written so a rejected batch leaves no phantom
	// batch/task record behind. A caller-supplied idempotency key skips the
	// check: a replay must return the existing batch and must never be rejected
	// a second time by a ceiling the existing batch already counts against.
	if gate := c.liveSlotGateSnapshot(); gate != nil && strings.TrimSpace(opts.IdempotencyKey) == "" {
		if err := gate.AdmitSubagentBatch(parentCtx, opts.ParentSessionID, opts.RootScopeID, len(tasks)); err != nil {
			return nil, err
		}
	}

	mode := opts.ExecutionMode
	if mode == "" {
		mode = subagentbatch.ExecutionModeBackground
	}
	opts.ExecutionMode = mode
	now := subagentbatch.Now()
	deadline := opts.BatchDeadline
	if deadline.IsZero() && c.deadline > 0 {
		deadline = now.Add(c.deadline)
	}

	batch := &subagentbatch.SubagentBatch{
		BatchID:          subagentbatch.NewID("batch"),
		RootScopeID:      opts.RootScopeID,
		ParentSessionID:  opts.ParentSessionID,
		ParentTurnID:     opts.ParentTurnID,
		ParentEpisodeID:  opts.ParentEpisodeID,
		ParentToolCallID: opts.ParentToolCallID,
		TraceID:          opts.TraceID,
		ExecutionMode:    mode,
		Status:           subagentbatch.BatchQueued,
		IdempotencyKey:   opts.IdempotencyKey,
		TaskCount:        len(tasks),
		QueuedCount:      len(tasks),
		CreatedAt:        now,
		UpdatedAt:        now,
		BatchDeadline:    deadline,
		HeartbeatAt:      now,
		Version:          1,
	}

	records := make([]subagentbatch.SubagentTaskRecord, len(tasks))
	for i, task := range tasks {
		taskID := strings.TrimSpace(task.ID)
		if taskID == "" {
			taskID = subagentbatch.NewID("task")
			// Keep the in-memory task in sync with the durable record so the
			// worker (prepareTasks) and finalizeBatch resolve the same taskID.
			// Without this, an empty-ID task would be stored under a random id
			// but finalized under "task_<i>", making every RecordTaskResult
			// write fail with "task not found".
			tasks[i].ID = taskID
		}
		specBytes, err := json.Marshal(taskToBatchSpec(task, taskID))
		if err != nil {
			return nil, fmt.Errorf("subagent batch: encode task spec: %w", err)
		}
		records[i] = subagentbatch.SubagentTaskRecord{
			TaskID:        taskID,
			BatchID:       batch.BatchID,
			ParentTaskID:  firstDependency(task.DependsOn),
			DependencyIDs: task.DependsOn,
			Role:          task.Role,
			Difficulty:    task.Difficulty,
			ReadOnly:      task.ReadOnly,
			Status:        subagentbatch.TaskPending,
			OrderIndex:    i,
			Spec:          specBytes,
			UpdatedAt:     now,
			Version:       1,
			// P1-1 / H7: task_deadline had no producer at all, so the column was
			// NULL for every row and a stalled task could not be told apart from
			// one that never had a bound. Each task inherits the batch deadline
			// (the scheduler enforces the batch clock, so a tighter per-task
			// guess would time out work that the batch itself still allows).
			TaskDeadline: deadline,
		}
	}

	created, err := c.store.CreateBatch(parentCtx, batch, records)
	if err != nil {
		return nil, fmt.Errorf("subagent batch: create batch: %w", err)
	}
	if !created {
		// Idempotent replay: the existing batch is the durable truth.
		if batch.Status.Terminal() {
			eventType, _, _ := terminalNotificationFromBatch(batch)
			// A caller may replay an already-terminal idempotency key after a
			// process crashed between terminal persistence and projection. Do
			// not return the handle without giving the host projection another
			// at-least-once opportunity.
			_ = c.projectTerminalLifecycle(parentCtx, batch, eventType, nil)
			return batch, nil
		}
		// A replay can arrive after a process crashed between durable creation
		// and worker admission. Do not leave a queued record permanently stuck;
		// only this coordinator may claim the newly admitted worker below.
		if batch.Status != subagentbatch.BatchQueued {
			return batch, nil
		}
		// Never re-admit a queued replay from the caller's in-memory request.
		// The request may be retried with a different task list or deadline after
		// the durable CreateBatch committed but before worker admission. Loading
		// the task specs and metadata from the existing row makes the idempotency
		// key a true replay boundary rather than merely a duplicate-batch guard.
		durableTasks, loadErr := c.loadDurableTasks(parentCtx, batch.BatchID)
		if loadErr != nil {
			return batch, fmt.Errorf("subagent batch: load existing tasks: %w", loadErr)
		}
		durableOpts := opts
		durableOpts.TraceID = batch.TraceID
		durableOpts.ParentSessionID = batch.ParentSessionID
		durableOpts.ParentTurnID = batch.ParentTurnID
		durableOpts.ParentToolCallID = batch.ParentToolCallID
		durableOpts.RootScopeID = batch.RootScopeID
		durableOpts.ExecutionMode = batch.ExecutionMode
		durableOpts.IdempotencyKey = batch.IdempotencyKey
		durableOpts.BatchDeadline = batch.BatchDeadline
		if err := c.admitExistingBatch(parentCtx, batch, durableOpts, durableTasks, batch.BatchDeadline); err != nil {
			return batch, err
		}
		return batch, nil
	}

	// The worker must outlive the parent turn, but stay bounded by the batch
	// deadline. Detaching from the parent context avoids killing queued work
	// when the caller returns.
	workerCtx, cancel := context.WithCancel(agentWithoutCancel(parentCtx))
	if !deadline.IsZero() {
		var deadlineCancel context.CancelFunc
		workerCtx, deadlineCancel = context.WithDeadline(workerCtx, deadline)
		baseCancel := cancel
		cancel = func() {
			deadlineCancel()
			baseCancel()
		}
	}

	c.stateMu.Lock()
	if c.closed {
		c.stateMu.Unlock()
		cancel()
		_ = c.markBatchOrphaned(context.Background(), batch.BatchID, "coordinator closed before worker admission")
		return batch, fmt.Errorf("subagent batch coordinator is closed")
	}
	c.workers.Add(1)
	c.mu.Lock()
	if c.owned == nil {
		c.owned = make(map[string]struct{})
	}
	if c.cancels == nil {
		c.cancels = make(map[string]context.CancelFunc)
	}
	c.owned[batch.BatchID] = struct{}{}
	c.cancels[batch.BatchID] = cancel
	c.mu.Unlock()
	c.stateMu.Unlock()

	go func() {
		defer c.workers.Done()
		defer cancel()
		c.runBatch(workerCtx, batch.BatchID, opts, tasks)
	}()
	return batch, nil
}

func (c *SubagentBatchCoordinator) admitExistingBatch(parentCtx context.Context, batch *subagentbatch.SubagentBatch, opts BatchStartOptions, tasks []SubagentTask, deadline time.Time) error {
	if c == nil || batch == nil {
		return fmt.Errorf("subagent batch coordinator is not configured")
	}
	c.coordinatorOwnerID()
	c.mu.Lock()
	if _, alreadyOwned := c.owned[batch.BatchID]; alreadyOwned {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()
	workerCtx, cancel := context.WithCancel(agentWithoutCancel(parentCtx))
	if !deadline.IsZero() {
		var deadlineCancel context.CancelFunc
		workerCtx, deadlineCancel = context.WithDeadline(workerCtx, deadline)
		baseCancel := cancel
		cancel = func() {
			deadlineCancel()
			baseCancel()
		}
	}
	c.stateMu.Lock()
	if c.closed {
		c.stateMu.Unlock()
		cancel()
		return fmt.Errorf("subagent batch coordinator is closed")
	}
	c.mu.Lock()
	if c.owned == nil {
		c.owned = make(map[string]struct{})
	}
	if c.cancels == nil {
		c.cancels = make(map[string]context.CancelFunc)
	}
	if _, alreadyOwned := c.owned[batch.BatchID]; alreadyOwned {
		c.mu.Unlock()
		c.stateMu.Unlock()
		cancel()
		return nil
	}
	c.workers.Add(1)
	c.owned[batch.BatchID] = struct{}{}
	c.cancels[batch.BatchID] = cancel
	c.mu.Unlock()
	c.stateMu.Unlock()
	go func() {
		defer c.workers.Done()
		defer cancel()
		c.runBatch(workerCtx, batch.BatchID, opts, tasks)
	}()
	return nil
}

// loadDurableTasks reconstructs the scheduler-facing task slice from the
// persisted task specs. It is used only for idempotent admission replay; a
// retry must not execute a caller-supplied task definition that differs from
// the already committed batch.
func (c *SubagentBatchCoordinator) loadDurableTasks(ctx context.Context, batchID string) ([]SubagentTask, error) {
	if c == nil || c.store == nil {
		return nil, fmt.Errorf("subagent batch coordinator is not configured")
	}
	records, err := c.store.ListTasks(ctx, batchID)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("batch %s has no durable tasks", batchID)
	}
	tasks := make([]SubagentTask, 0, len(records))
	for _, record := range records {
		var spec subagentbatch.TaskSpec
		if len(record.Spec) == 0 {
			return nil, fmt.Errorf("task %s has no durable spec", record.TaskID)
		}
		if err := json.Unmarshal(record.Spec, &spec); err != nil {
			return nil, fmt.Errorf("decode task %s spec: %w", record.TaskID, err)
		}
		tasks = append(tasks, subagentTaskFromBatchSpec(record, spec))
	}
	return tasks, nil
}

// Get returns a batch by id from the durable store.
func (c *SubagentBatchCoordinator) Get(ctx context.Context, batchID string) (*subagentbatch.SubagentBatch, error) {
	if c == nil || c.store == nil {
		return nil, fmt.Errorf("subagent batch coordinator is not configured")
	}
	return c.store.GetBatch(ctx, batchID)
}

// Cancel requests cancellation of a running/queued batch: it durably marks the
// batch canceled and signals the worker context; pending tasks are recorded as
// canceled by the worker and the single terminal subagent.batch.canceled event
// is emitted by finalizeBatch (with cancel_reason/cancel_requested_at), so
// Cancel itself does not emit a duplicate terminal event. Cancel is idempotent
// for terminal batches (no-op).
func (c *SubagentBatchCoordinator) Cancel(ctx context.Context, batchID, reason string) error {
	if c == nil || c.store == nil {
		return fmt.Errorf("subagent batch coordinator is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := subagentbatch.Now()
	changed := false
	updated, err := c.store.UpdateBatch(ctx, batchID, -1, func(b *subagentbatch.SubagentBatch) {
		if b.Status.Terminal() {
			return
		}
		changed = true
		b.Status = subagentbatch.BatchCanceled
		b.CancelRequestedAt = &now
		b.CancelReason = reason
		b.FinishedAt = &now
		b.UpdatedAt = now
	})
	if err != nil {
		return fmt.Errorf("subagent batch: cancel %s: %w", batchID, err)
	}
	c.mu.Lock()
	cancel := c.cancels[batchID]
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	unowned := updated != nil &&
		updated.Status == subagentbatch.BatchCanceled &&
		strings.TrimSpace(updated.OwnerID) == "" &&
		strings.TrimSpace(updated.FencingToken) == ""
	if changed && unowned {
		// A queued batch can be canceled in the narrow window after durable
		// creation but before worker admission. The cancel function may already
		// be registered even though the worker has not claimed the durable row;
		// no worker will run finalizeBatch in that case, so close its task
		// records and deliver the terminal notification here.
		if err := c.finalizeUnownedCanceledBatch(ctx, updated, reason); err != nil {
			return fmt.Errorf("subagent batch: finalize cancel %s: %w", batchID, err)
		}
	}
	return nil
}

func (c *SubagentBatchCoordinator) finalizeUnownedCanceledBatch(ctx context.Context, batch *subagentbatch.SubagentBatch, reason string) error {
	if c == nil || c.store == nil || batch == nil {
		return nil
	}
	records, err := c.store.ListTasks(ctx, batch.BatchID)
	if err != nil {
		return err
	}
	var taskErrors []error
	for _, record := range records {
		if record.Status.Terminal() {
			continue
		}
		taskID := record.TaskID
		_, updateErr := c.store.UpdateTask(ctx, batch.BatchID, taskID, record.Version, func(task *subagentbatch.SubagentTaskRecord) {
			if task.Status.Terminal() {
				return
			}
			now := subagentbatch.Now()
			task.Status = subagentbatch.TaskCanceled
			task.ErrorClass = "canceled"
			task.ErrorCode = "batch_canceled"
			task.FinishedAt = &now
			task.UpdatedAt = now
		})
		if updateErr != nil {
			var conflict *subagentbatch.VersionConflictError
			if !errors.As(updateErr, &conflict) {
				taskErrors = append(taskErrors, fmt.Errorf("task %s: %w", taskID, updateErr))
			}
		}
	}
	if len(taskErrors) > 0 {
		return errors.Join(taskErrors...)
	}
	latest, err := c.store.GetBatch(ctx, batch.BatchID)
	if err != nil {
		return err
	}
	if latest == nil || latest.Status != subagentbatch.BatchCanceled {
		return nil
	}
	records, err = c.store.ListTasks(ctx, batch.BatchID)
	if err != nil {
		return err
	}
	queued, running, completed, failed, canceled, timedOut := subagentbatch.Counts(records)
	now := subagentbatch.Now()
	summary := subagentbatch.BatchSummary{
		BatchID:        latest.BatchID,
		Status:         subagentbatch.BatchCanceled,
		TaskCount:      latest.TaskCount,
		CompletedCount: completed,
		FailedCount:    failed,
		CanceledCount:  canceled,
		TimedOutCount:  timedOut,
		ElapsedMillis:  elapsedMillis(latest.CreatedAt, now),
		ErrorClass:     "canceled",
		CreatedAt:      latest.CreatedAt,
		FinishedAt:     now,
	}
	summaryJSON, _ := json.Marshal(summary)
	updated, err := c.store.UpdateBatch(ctx, latest.BatchID, latest.Version, func(current *subagentbatch.SubagentBatch) {
		if current.Status != subagentbatch.BatchCanceled {
			return
		}
		current.ResultSummary = summaryJSON
		current.ErrorClass = "canceled"
		current.ErrorDetail = reason
		current.QueuedCount = queued
		current.RunningCount = running
		current.CompletedCount = completed
		current.FailedCount = failed
		current.CanceledCount = canceled
		current.TimedOutCount = timedOut
		current.FinishedAt = latest.FinishedAt
		current.HeartbeatAt = now
	})
	if err != nil {
		var conflict *subagentbatch.VersionConflictError
		if errors.As(err, &conflict) {
			return nil
		}
		return err
	}
	if updated == nil || updated.Status != subagentbatch.BatchCanceled {
		return nil
	}
	eventType, deliveryKey, payload := terminalNotificationFromBatch(updated)
	if projectionErr := c.projectTerminalLifecycle(ctx, updated, eventType, nil); projectionErr != nil {
		payload["supervision_projection_error"] = projectionErr.Error()
	}
	delivery := c.deliverTerminalOnce(ctx, updated, eventType, deliveryKey, payload)
	c.recordTerminalDelivery(updated.BatchID, eventType, deliveryKey, delivery, payload)
	if !delivery.AlreadyDelivered {
		c.emit(eventType, payload)
	}
	return nil
}

// Shutdown stops workers owned by this coordinator and waits for their durable
// finalization. If a worker does not honor cancellation before ctx expires,
// its batch is marked orphaned so a later process can replay a terminal
// notification instead of observing a permanently running record.
func (c *SubagentBatchCoordinator) Shutdown(ctx context.Context, reason string) error {
	if c == nil || c.store == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.stateMu.Lock()
	c.closed = true
	c.stateMu.Unlock()
	c.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(c.cancels))
	for _, cancel := range c.cancels {
		if cancel != nil {
			cancels = append(cancels, cancel)
		}
	}
	c.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	done := make(chan struct{})
	go func() {
		c.workers.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		persistCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.abandonOwnedAndMarkOrphaned(persistCtx, reason); err != nil {
			return errors.Join(ctx.Err(), err)
		}
		return ctx.Err()
	}
}

// abandonOwnedAndMarkOrphaned establishes a write barrier before changing
// owned rows to orphaned. This closes the shutdown race where a stubborn
// scheduler returns after the timeout and its late finalize/progress callback
// otherwise writes task rows after the batch has become terminal.
func (c *SubagentBatchCoordinator) abandonOwnedAndMarkOrphaned(ctx context.Context, reason string) error {
	c.writeMu.Lock()
	c.mu.Lock()
	if c.abandoned == nil {
		c.abandoned = make(map[string]struct{})
	}
	for batchID := range c.owned {
		c.abandoned[batchID] = struct{}{}
	}
	c.mu.Unlock()
	defer c.writeMu.Unlock()
	return c.markOwnedOrphaned(ctx, reason)
}

func (c *SubagentBatchCoordinator) acquireBatchWrite(batchID string) (func(), bool) {
	if c == nil {
		return func() {}, false
	}
	c.writeMu.RLock()
	c.mu.Lock()
	_, abandoned := c.abandoned[batchID]
	c.mu.Unlock()
	if abandoned {
		c.writeMu.RUnlock()
		return func() {}, false
	}
	return c.writeMu.RUnlock, true
}

func (c *SubagentBatchCoordinator) markBatchOrphaned(ctx context.Context, batchID, reason string) error {
	batch, err := c.store.GetBatch(ctx, batchID)
	if err != nil {
		return err
	}
	if batch == nil || batch.Status.Terminal() {
		return nil
	}
	return c.convergeBatchTerminal(ctx, batch, subagentbatch.BatchOrphaned, reason)
}

// CancelOwnedForParent is the parent-cancel convergence entry (U2). It cancels
// this coordinator's live workers for the parent and then converges every
// non-terminal batch of that parent turn through the single terminal writer
// convergeBatchTerminal, so a cancelled parent can never leave owned child
// executions running or a second terminal path writing the same rows.
//
// An empty parentTurnID means "every non-terminal batch of this parent session".
func (c *SubagentBatchCoordinator) CancelOwnedForParent(ctx context.Context, parentSessionID, parentTurnID, reason string) (int, error) {
	if c == nil || c.store == nil {
		return 0, nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(reason) == "" {
		reason = "parent_turn_canceled"
	}
	parentTurnID = strings.TrimSpace(parentTurnID)

	batches, err := c.store.ListBatches(ctx, subagentbatch.BatchFilter{ParentSessionID: parentSessionID})
	if err != nil {
		return 0, err
	}
	// Stop the in-process workers first: their late callbacks must not write task
	// rows after the batch row is terminal.
	c.mu.Lock()
	for index := range batches {
		batch := &batches[index]
		if batch.Status.Terminal() {
			continue
		}
		if parentTurnID != "" && strings.TrimSpace(batch.ParentTurnID) != parentTurnID {
			continue
		}
		if cancel, ok := c.cancels[batch.BatchID]; ok && cancel != nil {
			cancel()
		}
	}
	c.mu.Unlock()

	canceled := 0
	var errs []error
	for index := range batches {
		batch := &batches[index]
		if batch.Status.Terminal() {
			continue
		}
		if parentTurnID != "" && strings.TrimSpace(batch.ParentTurnID) != parentTurnID {
			continue
		}
		if err := c.convergeBatchTerminal(ctx, batch, subagentbatch.BatchCanceled, reason); err != nil {
			errs = append(errs, fmt.Errorf("batch %s: %w", batch.BatchID, err))
			continue
		}
		canceled++
	}
	return canceled, errors.Join(errs...)
}

func (c *SubagentBatchCoordinator) markOwnedOrphaned(ctx context.Context, reason string) error {
	c.mu.Lock()
	batchIDs := make([]string, 0, len(c.owned))
	for batchID := range c.owned {
		batchIDs = append(batchIDs, batchID)
	}
	c.mu.Unlock()
	var errs []error
	for _, batchID := range batchIDs {
		batch, err := c.store.GetBatch(ctx, batchID)
		if err != nil {
			errs = append(errs, fmt.Errorf("batch %s: %w", batchID, err))
			continue
		}
		if batch == nil || batch.Status.Terminal() {
			continue
		}
		if err := c.convergeBatchTerminal(ctx, batch, subagentbatch.BatchOrphaned, reason); err != nil {
			errs = append(errs, fmt.Errorf("batch %s: %w", batchID, err))
		}
	}
	return errors.Join(errs...)
}

// convergeBatchTerminal is the recovery/shutdown counterpart of finalizeBatch.
// It never fabricates task results; it only closes the batch and emits one
// durable terminal notification from the resulting record.
func (c *SubagentBatchCoordinator) convergeBatchTerminal(ctx context.Context, batch *subagentbatch.SubagentBatch, status subagentbatch.BatchStatus, reason string) error {
	if c == nil || c.store == nil || batch == nil {
		return fmt.Errorf("subagent batch terminal convergence is not configured")
	}
	now := subagentbatch.Now()
	updated, err := c.store.UpdateBatch(ctx, batch.BatchID, batch.Version, func(current *subagentbatch.SubagentBatch) {
		if current.Status.Terminal() {
			return
		}
		current.Status = status
		current.ErrorClass = subagentbatch.CanonicalErrorClass(errors.New(reason))
		current.ErrorDetail = reason
		if status == subagentbatch.BatchCanceled {
			current.CancelReason = reason
			current.CancelRequestedAt = &now
		}
		current.UpdatedAt = now
		current.FinishedAt = &now
		current.HeartbeatAt = now
		current.RunningCount = 0
		current.QueuedCount = 0
	})
	if err != nil {
		var conflict *subagentbatch.VersionConflictError
		if errors.As(err, &conflict) {
			// A live worker, cancel request, or another recovery scanner advanced
			// this row after our snapshot. Never let stale recovery overwrite the
			// newer owner/state; a later bounded scan can reassess fresh durable
			// state if it is still recoverable.
			return nil
		}
		return err
	}
	if updated == nil || !updated.Status.Terminal() {
		return nil
	}
	eventType, deliveryKey, payload := terminalNotificationFromBatch(updated)
	if projectionErr := c.projectTerminalLifecycle(ctx, updated, eventType, nil); projectionErr != nil {
		payload["supervision_projection_error"] = projectionErr.Error()
	}
	delivery := c.deliverTerminalOnce(ctx, updated, eventType, deliveryKey, payload)
	c.recordTerminalDelivery(updated.BatchID, eventType, deliveryKey, delivery, payload)
	if delivery.Err != nil {
		return delivery.Err
	}
	if delivery.AlreadyDelivered {
		return nil
	}
	payload["recovered"] = true
	c.emit(eventType, payload)
	return nil
}

// RecoverStaleBatches converges non-terminal records left by a previous
// process. Fresh records are left alone so opening another actor in the same
// host cannot orphan a live worker. Parked rows are preserved as resumable
// unless their explicit deadline expired; a stale running row with durable
// parked-task evidence is demoted back to parked instead of being orphaned. A
// zero staleAfter intentionally makes all recoverable rows eligible.
func (c *SubagentBatchCoordinator) RecoverStaleBatches(ctx context.Context, staleAfter time.Duration, parentSessionID string, limit int) (int, error) {
	if c == nil || c.store == nil {
		return 0, fmt.Errorf("subagent batch coordinator is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	batches, err := c.store.ListBatches(ctx, subagentbatch.BatchFilter{
		ParentSessionID: strings.TrimSpace(parentSessionID),
		Status: []subagentbatch.BatchStatus{
			subagentbatch.BatchQueued,
			subagentbatch.BatchRunning,
			subagentbatch.BatchPartiallyCompleted,
			subagentbatch.BatchParked,
		},
		ExecutionMode: []subagentbatch.ExecutionMode{subagentbatch.ExecutionModeBackground},
		Limit:         limit,
	})
	if err != nil {
		return 0, err
	}
	cutoff := subagentbatch.Now().Add(-staleAfter)
	changed := 0
	for i := range batches {
		batch := batches[i]
		deadlineExpired := !batch.BatchDeadline.IsZero() && !batch.BatchDeadline.After(subagentbatch.Now())
		if batch.Status == subagentbatch.BatchParked {
			if !deadlineExpired {
				// A parked row is deliberately non-terminal and has no worker to
				// heartbeat. It must survive restart until the child logical turn
				// becomes resumable; orphaning it here would silently turn an
				// explicit wait into lost work.
				continue
			}
			if err := c.timeoutNonTerminalTasks(ctx, batch.BatchID, "batch deadline exceeded while parked"); err != nil {
				return changed, err
			}
			beforeVersion := batch.Version
			if err := c.convergeBatchTerminal(ctx, &batch, subagentbatch.BatchTimedOut, "batch deadline exceeded while parked"); err != nil {
				return changed, err
			}
			current, err := c.store.GetBatch(ctx, batch.BatchID)
			if err != nil {
				return changed, err
			}
			if current != nil && current.Version != beforeVersion && current.Status.Terminal() {
				changed++
			}
			continue
		}
		last := batch.HeartbeatAt
		if last.IsZero() {
			last = batch.UpdatedAt
		}
		deadlineActive := !batch.BatchDeadline.IsZero() && batch.BatchDeadline.After(subagentbatch.Now())
		if staleAfter > 0 && last.After(cutoff) && (deadlineActive || batch.BatchDeadline.IsZero()) {
			continue
		}
		if !deadlineExpired {
			recoveredParked, recoverErr := c.recoverRunningBatchAsParked(ctx, &batch)
			if recoverErr != nil {
				return changed, recoverErr
			}
			if recoveredParked {
				changed++
				continue
			}
		}
		reason := "stale worker after restart"
		status := subagentbatch.BatchOrphaned
		if deadlineExpired {
			reason = "batch deadline exceeded during recovery"
			status = subagentbatch.BatchTimedOut
		}
		beforeVersion := batch.Version
		if err := c.convergeBatchTerminal(ctx, &batch, status, reason); err != nil {
			return changed, err
		}
		current, err := c.store.GetBatch(ctx, batch.BatchID)
		if err != nil {
			return changed, err
		}
		if current != nil && current.Version != beforeVersion && current.Status.Terminal() {
			changed++
		}
	}
	return changed, nil
}

func (c *SubagentBatchCoordinator) timeoutNonTerminalTasks(ctx context.Context, batchID, reason string) error {
	if c == nil || c.store == nil {
		return nil
	}
	records, err := c.store.ListTasks(ctx, batchID)
	if err != nil {
		return err
	}
	now := subagentbatch.Now()
	for i := range records {
		if records[i].Status.Terminal() {
			continue
		}
		_, err := c.store.UpdateTask(ctx, batchID, records[i].TaskID, records[i].Version, func(task *subagentbatch.SubagentTaskRecord) {
			if task.Status.Terminal() {
				return
			}
			task.Status = subagentbatch.TaskTimedOut
			task.FinishedAt = &now
			task.ErrorClass = "timeout"
			task.ErrorCode = reason
			task.UpdatedAt = now
		})
		if err != nil {
			var conflict *subagentbatch.VersionConflictError
			if errors.As(err, &conflict) {
				return nil
			}
			return err
		}
	}
	return nil
}

const defaultParkedBatchResumeInterval = 5 * time.Second

// StartParkedBatchResumer starts at most one low-frequency resumer for this
// coordinator. It is used by hosts that materialize an agent after process
// restart: a parked child batch has no live worker, so no wake edge can bring
// it back by itself. The first pass runs immediately; later passes only inspect
// parked batches whose child logical turn has known-terminal obligations.
//
// The goroutine exits with ctx. A nil executor makes this a no-op, preserving
// the recovery-only coordinator contract.
func (c *SubagentBatchCoordinator) StartParkedBatchResumer(ctx context.Context, interval time.Duration, parentSessionID string, limit int) {
	if c == nil || c.store == nil {
		return
	}
	if !c.store.IsDurable() {
		return
	}
	c.mu.Lock()
	executor := c.executor
	c.mu.Unlock()
	if executor == nil {
		return
	}
	if interval <= 0 {
		interval = defaultParkedBatchResumeInterval
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.resumerOnce.Do(func() {
		go func() {
			_, _ = c.ResumeParkedBatches(ctx, parentSessionID, limit)
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					_, _ = c.ResumeParkedBatches(ctx, parentSessionID, limit)
				}
			}
		}()
	})
}

// ResumeParkedBatches claims every resumable parked background batch and
// launches a worker that re-runs only the parked tasks. Completed siblings stay
// untouched; a task is considered runnable only when its deterministic child
// TurnSuspension has no live required obligation (or no suspension remains).
//
// The durable batch CAS is the cross-process admission point: two hosts scan
// the same row, but only the winner can transition parked -> running. A
// non-durable store is rejected because a resume that dies with the process
// would violate the parking contract.
func (c *SubagentBatchCoordinator) ResumeParkedBatches(ctx context.Context, parentSessionID string, limit int) (ParkedBatchResumeResult, error) {
	var result ParkedBatchResumeResult
	if c == nil || c.store == nil {
		return result, fmt.Errorf("subagent batch coordinator is not configured")
	}
	if !c.store.IsDurable() {
		return result, nil
	}
	c.mu.Lock()
	executor := c.executor
	c.mu.Unlock()
	if executor == nil {
		return result, fmt.Errorf("subagent batch: scheduler is not configured for parked resume")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = 128
	}
	batches, err := c.store.ListBatches(ctx, subagentbatch.BatchFilter{
		ParentSessionID: strings.TrimSpace(parentSessionID),
		Status:          []subagentbatch.BatchStatus{subagentbatch.BatchParked},
		ExecutionMode:   []subagentbatch.ExecutionMode{subagentbatch.ExecutionModeBackground},
		Limit:           limit,
	})
	if err != nil {
		return result, err
	}
	batches = c.expandNestedParkedBatches(ctx, batches, limit)
	for i := range batches {
		batch := batches[i]
		result.Scanned++
		ready, readyErr := c.parkedBatchHasReadyTask(ctx, batch.BatchID)
		if readyErr != nil {
			result.Failed++
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", batch.BatchID, readyErr))
			continue
		}
		if !ready {
			result.StillParked++
			continue
		}
		launched, launchErr := c.launchParkedBatchResume(ctx, &batch)
		if launchErr != nil {
			result.Failed++
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", batch.BatchID, launchErr))
			continue
		}
		if launched {
			result.Resumed++
		} else {
			result.StillParked++
		}
	}
	return result, nil
}

// expandNestedParkedBatches follows batch obligations found on parked child
// suspensions. A child can park on a batch it spawned itself; that nested batch
// has a different parent_session_id, but it is still part of this resume tree.
// Expanding the scoped scan lets the base resumer revive the deepest resumable
// leaf first; the next tick can then satisfy its direct parent.
func (c *SubagentBatchCoordinator) expandNestedParkedBatches(ctx context.Context, batches []subagentbatch.SubagentBatch, limit int) []subagentbatch.SubagentBatch {
	if c == nil || c.store == nil {
		return batches
	}
	if limit <= 0 {
		limit = 128
	}
	maxBatches := limit * 4
	seen := make(map[string]struct{}, len(batches))
	for i := range batches {
		seen[batches[i].BatchID] = struct{}{}
	}
	queue := append([]subagentbatch.SubagentBatch(nil), batches...)
	for index := 0; index < len(queue) && len(batches) < maxBatches; index++ {
		records, err := c.store.ListTasks(ctx, queue[index].BatchID)
		if err != nil {
			continue
		}
		for i := range records {
			if records[i].Status != subagentbatch.TaskParked {
				continue
			}
			suspension, err := c.taskChildSuspension(ctx, &records[i])
			if err != nil || suspension == nil {
				continue
			}
			for _, nestedBatchID := range suspension.ObligationBatchIDs() {
				nestedBatchID = strings.TrimSpace(nestedBatchID)
				if nestedBatchID == "" {
					continue
				}
				if _, ok := seen[nestedBatchID]; ok {
					continue
				}
				nested, err := c.store.GetBatch(ctx, nestedBatchID)
				if err != nil || nested == nil || nested.Status != subagentbatch.BatchParked ||
					nested.ExecutionMode != subagentbatch.ExecutionModeBackground {
					continue
				}
				seen[nestedBatchID] = struct{}{}
				batches = append(batches, *nested)
				queue = append(queue, *nested)
				if len(batches) >= maxBatches {
					break
				}
			}
		}
	}
	return batches
}

func (c *SubagentBatchCoordinator) parkedBatchHasReadyTask(ctx context.Context, batchID string) (bool, error) {
	records, err := c.store.ListTasks(ctx, batchID)
	if err != nil {
		return false, err
	}
	foundParked := false
	for i := range records {
		if records[i].Status != subagentbatch.TaskParked {
			continue
		}
		foundParked = true
		ready, err := c.parkedTaskResumeReady(ctx, &records[i])
		if err != nil {
			return false, err
		}
		if ready {
			return true, nil
		}
	}
	if !foundParked {
		return false, fmt.Errorf("batch %s has no parked task", batchID)
	}
	return false, nil
}

// parkedTaskResumeReady resolves the child logical turn's TurnSuspension. A
// missing row is terminal evidence (the original run either cleared it before
// dying or never parked); an unreadable row is not.
func (c *SubagentBatchCoordinator) parkedTaskResumeReady(ctx context.Context, task *subagentbatch.SubagentTaskRecord) (bool, error) {
	if c == nil || c.store == nil || task == nil {
		return false, fmt.Errorf("subagent batch resume state is not configured")
	}
	record, err := c.taskChildSuspension(ctx, task)
	if err != nil {
		return false, err
	}
	if record == nil {
		return true, nil
	}
	return c.childSuspensionSettled(ctx, record)
}

func (c *SubagentBatchCoordinator) taskChildSuspension(ctx context.Context, task *subagentbatch.SubagentTaskRecord) (*subagentbatch.TurnSuspension, error) {
	if c == nil || c.store == nil || task == nil {
		return nil, fmt.Errorf("subagent batch resume state is not configured")
	}
	turnID := childTaskTurnID(task.TaskID)
	if turnID == "" {
		return nil, fmt.Errorf("task %s has no durable child turn identity", task.TaskID)
	}
	if sessionID := strings.TrimSpace(task.ChildSessionID); sessionID != "" {
		record, ok, err := c.store.GetTurnSuspension(ctx, sessionID, turnID)
		if err != nil {
			return nil, err
		}
		if ok && record != nil {
			return record, nil
		}
		return nil, nil
	}
	// Legacy parked rows may predate the child_session_id binding. The child
	// turn id is still deterministic, so recover the matching session from the
	// suspension ledger and persist the binding opportunistically.
	records, err := c.store.ListAllTurnSuspensions(ctx)
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		if record == nil || strings.TrimSpace(record.TurnID) != turnID {
			continue
		}
		if sess := strings.TrimSpace(record.SessionID); sess != "" {
			c.bindTaskChildSession(ctx, task.BatchID, task.TaskID, sess)
		}
		return record, nil
	}
	return nil, nil
}

func (c *SubagentBatchCoordinator) childSuspensionSettled(ctx context.Context, record *subagentbatch.TurnSuspension) (bool, error) {
	if record == nil {
		return true, nil
	}
	if len(record.RequiredObligationIDs()) == 0 {
		// The record carries only detached/explicit-followup evidence; it does
		// not block a child resume.
		return true, nil
	}
	return subagentbatch.TurnObligationsAllTerminalWithResolvers(ctx, c.store, record, c.obligationResolversSnapshot())
}

func (c *SubagentBatchCoordinator) launchParkedBatchResume(ctx context.Context, batch *subagentbatch.SubagentBatch) (bool, error) {
	if c == nil || c.store == nil || batch == nil {
		return false, fmt.Errorf("subagent batch resume state is not configured")
	}
	if !batch.BatchDeadline.IsZero() && !batch.BatchDeadline.After(subagentbatch.Now()) {
		return false, fmt.Errorf("batch deadline already exceeded; leave it to stale recovery")
	}
	tasks, err := c.loadDurableTasks(ctx, batch.BatchID)
	if err != nil {
		return false, err
	}
	records, err := c.store.ListTasks(ctx, batch.BatchID)
	if err != nil {
		return false, err
	}
	recordByID := make(map[string]*subagentbatch.SubagentTaskRecord, len(records))
	for i := range records {
		recordByID[records[i].TaskID] = &records[i]
	}
	selected := make([]SubagentTask, 0, len(tasks))
	for i := range tasks {
		record := recordByID[tasks[i].ID]
		if record == nil || record.Status != subagentbatch.TaskParked {
			continue
		}
		ready, err := c.parkedTaskResumeReady(ctx, record)
		if err != nil {
			return false, err
		}
		if !ready {
			continue
		}
		task := tasks[i]
		task.ChildSessionID = firstNonEmptyString(record.ChildSessionID, buildDurableSubagentSessionID(batch.BatchID, task.ID))
		task.Goal = parkedTaskResumeGoal(task.Goal, record.ResultSummary)
		selected = append(selected, task)
	}
	if len(selected) == 0 {
		return false, nil
	}

	now := subagentbatch.Now()
	ownerID := c.coordinatorOwnerID()
	claimToken := subagentBatchFencingToken(ownerID)
	updated, err := c.store.UpdateBatch(ctx, batch.BatchID, batch.Version, func(current *subagentbatch.SubagentBatch) {
		if current.Status != subagentbatch.BatchParked {
			return
		}
		current.Status = subagentbatch.BatchRunning
		current.OwnerID = ownerID
		current.FencingToken = claimToken
		current.HeartbeatAt = now
		current.UpdatedAt = now
	})
	if err != nil {
		var conflict *subagentbatch.VersionConflictError
		if errors.As(err, &conflict) {
			return false, nil
		}
		return false, err
	}
	if updated == nil || updated.Status != subagentbatch.BatchRunning || updated.OwnerID != ownerID || updated.FencingToken != claimToken {
		return false, nil
	}

	workerCtx, cancel := context.WithCancel(agentWithoutCancel(ctx))
	if !updated.BatchDeadline.IsZero() {
		var deadlineCancel context.CancelFunc
		workerCtx, deadlineCancel = context.WithDeadline(workerCtx, updated.BatchDeadline)
		baseCancel := cancel
		cancel = func() {
			deadlineCancel()
			baseCancel()
		}
	}
	c.stateMu.Lock()
	if c.closed {
		c.stateMu.Unlock()
		cancel()
		_ = c.restoreParkedAfterResumeAdmission(batch.BatchID, ownerID, claimToken)
		return false, fmt.Errorf("coordinator closed before parked resume admission")
	}
	c.workers.Add(1)
	c.mu.Lock()
	if c.owned == nil {
		c.owned = make(map[string]struct{})
	}
	if c.cancels == nil {
		c.cancels = make(map[string]context.CancelFunc)
	}
	c.owned[batch.BatchID] = struct{}{}
	c.cancels[batch.BatchID] = cancel
	c.mu.Unlock()
	c.stateMu.Unlock()

	opts := parkedBatchResumeOptions(updated)
	go func() {
		defer c.workers.Done()
		defer cancel()
		defer c.forgetCancel(batch.BatchID)
		c.runResumedParkedBatch(workerCtx, batch.BatchID, opts, tasks, selected, ownerID, claimToken)
	}()
	return true, nil
}

func parkedBatchResumeOptions(batch *subagentbatch.SubagentBatch) BatchStartOptions {
	if batch == nil {
		return BatchStartOptions{}
	}
	return BatchStartOptions{
		TraceID:          batch.TraceID,
		ParentSessionID:  batch.ParentSessionID,
		ParentTurnID:     batch.ParentTurnID,
		ParentEpisodeID:  batch.ParentEpisodeID,
		ParentToolCallID: batch.ParentToolCallID,
		RootScopeID:      batch.RootScopeID,
		ExecutionMode:    batch.ExecutionMode,
	}
}

func (c *SubagentBatchCoordinator) restoreParkedAfterResumeAdmission(batchID, ownerID, fencingToken string) error {
	if c == nil || c.store == nil {
		return nil
	}
	now := subagentbatch.Now()
	_, err := c.store.UpdateBatch(context.Background(), batchID, -1, func(batch *subagentbatch.SubagentBatch) {
		if batch.Status != subagentbatch.BatchRunning || batch.OwnerID != ownerID || batch.FencingToken != fencingToken {
			return
		}
		batch.Status = subagentbatch.BatchParked
		batch.OwnerID = ""
		batch.FencingToken = ""
		batch.UpdatedAt = now
		batch.HeartbeatAt = now
	})
	return err
}

// recoverRunningBatchAsParked is the crash bridge between the initial worker
// and the explicit parked row. If the process died after a task was parked but
// before finalizeBatch wrote BatchParked, the batch still looks running and the
// ordinary stale path would orphan it. A parked task row, or a running task
// whose deterministic child TurnSuspension still exists, is durable evidence
// that this is resumable work, not lost work.
func (c *SubagentBatchCoordinator) recoverRunningBatchAsParked(ctx context.Context, batch *subagentbatch.SubagentBatch) (bool, error) {
	if c == nil || c.store == nil || batch == nil || batch.Status.Terminal() {
		return false, nil
	}
	unlockWrite, writable := c.acquireBatchWrite(batch.BatchID)
	if !writable {
		return false, nil
	}
	defer unlockWrite()
	records, err := c.store.ListTasks(ctx, batch.BatchID)
	if err != nil {
		return false, err
	}
	resumable := make(map[string]struct{})
	for i := range records {
		record := records[i]
		switch record.Status {
		case subagentbatch.TaskParked:
			resumable[record.TaskID] = struct{}{}
		case subagentbatch.TaskRunning:
			hasSuspension, suspensionErr := c.taskHasChildSuspension(ctx, &record)
			if suspensionErr != nil {
				return false, suspensionErr
			}
			if !hasSuspension {
				return false, nil
			}
			resumable[record.TaskID] = struct{}{}
		default:
			if !record.Status.Terminal() {
				// A queued/ready sibling has no parked evidence; let the
				// ordinary stale/orphan decision own the batch.
				return false, nil
			}
		}
	}
	if len(resumable) == 0 {
		return false, nil
	}
	now := subagentbatch.Now()
	for i := range records {
		if _, ok := resumable[records[i].TaskID]; !ok || records[i].Status != subagentbatch.TaskRunning {
			continue
		}
		updated, updateErr := c.store.UpdateTask(ctx, batch.BatchID, records[i].TaskID, records[i].Version, func(current *subagentbatch.SubagentTaskRecord) {
			if current.Status != subagentbatch.TaskRunning {
				return
			}
			current.Status = subagentbatch.TaskParked
			current.FinishedAt = nil
			current.UpdatedAt = now
		})
		if updateErr != nil {
			var conflict *subagentbatch.VersionConflictError
			if errors.As(updateErr, &conflict) {
				return false, nil
			}
			return false, updateErr
		}
		if updated == nil || updated.Status != subagentbatch.TaskParked {
			return false, nil
		}
	}
	records, err = c.store.ListTasks(ctx, batch.BatchID)
	if err != nil {
		return false, err
	}
	counts := subagentbatch.DeriveTaskCounts(records)
	latest, err := c.store.GetBatch(ctx, batch.BatchID)
	if err != nil || latest == nil || latest.Status.Terminal() {
		return false, err
	}
	statuses := make(map[string]string, len(records))
	for _, record := range records {
		statuses[record.TaskID] = string(record.Status)
	}
	summaryJSON, _ := json.Marshal(subagentbatch.BatchSummary{
		BatchID:               latest.BatchID,
		Status:                subagentbatch.BatchParked,
		TaskCount:             len(records),
		CompletedCount:        counts.Completed,
		ParkedCount:           counts.Parked,
		FailedCount:           counts.FailedTotal(),
		FailedWithResultCount: counts.FailedWithResult,
		CanceledCount:         counts.Canceled,
		TimedOutCount:         counts.TimedOut,
		ElapsedMillis:         elapsedMillis(latest.CreatedAt, now),
		TaskStatuses:          statuses,
		CreatedAt:             latest.CreatedAt,
	})
	persisted, err := c.store.UpdateBatch(ctx, batch.BatchID, latest.Version, func(current *subagentbatch.SubagentBatch) {
		if current.Status.Terminal() {
			return
		}
		current.Status = subagentbatch.BatchParked
		current.ResultSummary = summaryJSON
		current.ErrorClass = ""
		current.ErrorDetail = ""
		current.FinishedAt = nil
		current.OwnerID = ""
		current.FencingToken = ""
		current.HeartbeatAt = now
		current.UpdatedAt = now
		current.QueuedCount = counts.Queued
		current.RunningCount = 0
		current.CompletedCount = counts.Completed
		current.FailedCount = counts.FailedTotal()
		current.CanceledCount = counts.Canceled
		current.TimedOutCount = counts.TimedOut
	})
	if err != nil {
		var conflict *subagentbatch.VersionConflictError
		if errors.As(err, &conflict) {
			return false, nil
		}
		return false, err
	}
	if persisted == nil || persisted.Status != subagentbatch.BatchParked {
		return false, nil
	}
	c.emit(runtimeevents.EventSubagentBatchParked, map[string]interface{}{
		"batch_id":          batch.BatchID,
		"parent_session_id": latest.ParentSessionID,
		"root_scope_id":     latest.RootScopeID,
		"trace_id":          latest.TraceID,
		"status":            string(subagentbatch.BatchParked),
		"parked_count":      counts.Parked,
		"task_count":        len(records),
		"recovered":         true,
	})
	return true, nil
}

func (c *SubagentBatchCoordinator) taskHasChildSuspension(ctx context.Context, task *subagentbatch.SubagentTaskRecord) (bool, error) {
	if c == nil || c.store == nil || task == nil {
		return false, nil
	}
	turnID := childTaskTurnID(task.TaskID)
	if turnID == "" {
		return false, nil
	}
	if sessionID := strings.TrimSpace(task.ChildSessionID); sessionID != "" {
		_, ok, err := c.store.GetTurnSuspension(ctx, sessionID, turnID)
		return ok, err
	}
	records, err := c.store.ListAllTurnSuspensions(ctx)
	if err != nil {
		return false, err
	}
	for _, record := range records {
		if record != nil && strings.TrimSpace(record.TurnID) == turnID {
			return true, nil
		}
	}
	return false, nil
}

func (c *SubagentBatchCoordinator) runResumedParkedBatch(ctx context.Context, batchID string, opts BatchStartOptions, tasks, selected []SubagentTask, ownerID, fencingToken string) {
	stopHeartbeat := c.startHeartbeat(ctx, batchID, ownerID, fencingToken)
	defer stopHeartbeat()
	progressWriteback := c.taskProgressWritebackEnabled(opts.ExecutionMode)
	stopProgress := func() {}
	if progressWriteback {
		stopProgress = c.startTaskProgressRefresher(ctx, batchID)
	}
	reports, runErr := c.runTasksWithProgress(ctx, batchID, opts, selected, progressWriteback)
	stopProgress()
	if len(reports) > 0 {
		merged, err := c.mergeResumeReports(ctx, batchID, tasks, selected, reports)
		if err != nil {
			c.emit("subagent.batch.progress", map[string]interface{}{
				"batch_id":    batchID,
				"error":       err.Error(),
				"error_class": subagentbatch.CanonicalErrorClass(err),
			})
			return
		}
		reports = merged
	}
	c.finalizeBatch(ctx, batchID, opts, tasks, reports, runErr)
}

func (c *SubagentBatchCoordinator) mergeResumeReports(ctx context.Context, batchID string, tasks, selected []SubagentTask, resumed []SubagentResult) ([]SubagentResult, error) {
	selectedByID := make(map[string]SubagentResult, len(selected))
	for i := range selected {
		if i < len(resumed) {
			selectedByID[selected[i].ID] = resumed[i]
		}
	}
	records, err := c.store.ListTasks(ctx, batchID)
	if err != nil {
		return nil, err
	}
	recordByID := make(map[string]*subagentbatch.SubagentTaskRecord, len(records))
	for i := range records {
		recordByID[records[i].TaskID] = &records[i]
	}
	merged := make([]SubagentResult, len(tasks))
	for i := range tasks {
		task := tasks[i]
		if result, ok := selectedByID[task.ID]; ok {
			merged[i] = result
			continue
		}
		record := recordByID[task.ID]
		if record == nil {
			continue
		}
		switch record.Status {
		case subagentbatch.TaskParked:
			merged[i] = parkedResultFromRecord(*record)
		default:
			if record.Status.Terminal() {
				merged[i] = resultFromRecord(*record)
			}
		}
	}
	return merged, nil
}

func resultFromRecord(record subagentbatch.SubagentTaskRecord) SubagentResult {
	result := SubagentResult{
		ID:        record.TaskID,
		Role:      record.Role,
		SessionID: record.ChildSessionID,
	}
	if len(record.ResultSummary) > 0 {
		var capsule subagentbatch.TaskResult
		if json.Unmarshal(record.ResultSummary, &capsule) == nil {
			result.SessionID = firstNonEmptyString(capsule.SessionID, result.SessionID)
			result.Success = capsule.Success
			result.Summary = capsule.Summary
			result.Findings = append([]string(nil), capsule.Findings...)
			result.Patches = batchPatchSpecsToFilePatches(capsule.Patches)
			result.Error = capsule.Error
			if capsule.UsageTotal > 0 {
				result.Usage = &types.TokenUsage{TotalTokens: capsule.UsageTotal}
			}
		}
	}
	switch record.Status {
	case subagentbatch.TaskSucceeded:
		result.Success = true
	case subagentbatch.TaskFailed, subagentbatch.TaskFailedWithResult:
		result.Success = false
	}
	return result
}

func parkedResultFromRecord(record subagentbatch.SubagentTaskRecord) SubagentResult {
	result := resultFromRecord(record)
	result.Success = false
	result.Error = ""
	result.TurnParked = true
	result.TurnID = childTaskTurnID(record.TaskID)
	result.EpisodeID = childTaskEpisodeID(record.TaskID)
	return result
}

func batchPatchSpecsToFilePatches(patches []subagentbatch.PatchSpec) []FilePatch {
	out := make([]FilePatch, 0, len(patches))
	for _, patch := range patches {
		out = append(out, FilePatch{
			Path:               patch.Path,
			Diff:               patch.Diff,
			Summary:            patch.Summary,
			ApplyStatus:        patch.ApplyStatus,
			AppliedBy:          patch.AppliedBy,
			VerificationStatus: patch.VerificationStatus,
			VerifiedBy:         patch.VerifiedBy,
			ArtifactRefs:       patch.ArtifactRefs,
		})
	}
	return out
}

func parkedTaskResumeGoal(goal string, capsuleJSON []byte) string {
	var capsule subagentbatch.TaskResult
	if len(capsuleJSON) == 0 || json.Unmarshal(capsuleJSON, &capsule) != nil {
		return goal
	}
	summary := strings.TrimSpace(capsule.Summary)
	if summary == "" && len(capsule.Findings) == 0 && len(capsule.Patches) == 0 {
		return goal
	}
	var b strings.Builder
	b.WriteString(strings.TrimSpace(goal))
	b.WriteString("\n\n[Durable continuation after a nested-obligation pause]\n")
	b.WriteString("This child logical turn was parked while its required nested work was still running. ")
	b.WriteString("That work is now terminal. Continue from the evidence below instead of restarting the task or spawning the same work again.\n")
	if summary != "" {
		b.WriteString("Previous partial output:\n")
		b.WriteString(summary)
		b.WriteString("\n")
	}
	if len(capsule.Findings) > 0 {
		b.WriteString("Previous findings:\n")
		for _, finding := range capsule.Findings {
			if trimmed := strings.TrimSpace(finding); trimmed != "" {
				b.WriteString("- ")
				b.WriteString(trimmed)
				b.WriteString("\n")
			}
		}
	}
	return b.String()
}

// subagentBatchFencingToken mints the token that pins one durable claim of a
// batch to its worker. Stale workers compare it by equality (see
// heartbeatBatch/finalize paths), so every claim must rotate the token even
// when the host clock is coarse: two claims inside one clock tick used to mint
// the same owner/nanosecond token, which let a superseded worker keep
// heartbeating a batch it no longer owned.
func subagentBatchFencingToken(ownerID string) string {
	return strings.TrimSpace(ownerID) + "/" + uniqid.Token()
}

// runBatch is the detached worker goroutine for one batch.
func (c *SubagentBatchCoordinator) runBatch(ctx context.Context, batchID string, opts BatchStartOptions, tasks []SubagentTask) {
	defer c.forgetCancel(batchID)

	now := subagentbatch.Now()
	ownerID := c.coordinatorOwnerID()
	current, err := c.store.GetBatch(ctx, batchID)
	if err != nil {
		// Cancellation can happen before the worker gets as far as its
		// durable claim. The worker context is then already canceled, so a
		// context-aware read fails even though the batch row is now terminal.
		// Re-read detached before entering finalizeBatch; otherwise the late
		// worker would write synthetic task results without an owner and leave
		// the terminal cancellation without its summary/outbox delivery.
		detached := agentWithoutCancel(ctx)
		if durable, readErr := c.store.GetBatch(detached, batchID); readErr == nil &&
			(durable == nil || durable.Status.Terminal()) {
			return
		}
		c.finalizeBatch(ctx, batchID, opts, tasks, nil, err)
		return
	}
	if current == nil || current.Status.Terminal() {
		return
	}
	unlockWrite, writable := c.acquireBatchWrite(batchID)
	if !writable {
		return
	}
	updated, err := c.store.UpdateBatch(ctx, batchID, current.Version, func(b *subagentbatch.SubagentBatch) {
		if b.Status.Terminal() {
			return
		}
		if b.Status != subagentbatch.BatchQueued && b.Status != subagentbatch.BatchRunning {
			return
		}
		if b.Status == subagentbatch.BatchRunning && b.OwnerID != ownerID {
			return
		}
		b.Status = subagentbatch.BatchRunning
		if b.StartedAt == nil {
			b.StartedAt = &now
		}
		b.HeartbeatAt = now
		b.OwnerID = ownerID
		b.FencingToken = subagentBatchFencingToken(ownerID)
	})
	unlockWrite()
	if err != nil {
		var conflict *subagentbatch.VersionConflictError
		if errors.As(err, &conflict) {
			// A sibling coordinator won the durable claim. It owns execution and
			// will perform terminal finalization; this worker must not fabricate a
			// second result set or terminal notification.
			return
		}
		// finalizeBatch persists the terminal state and emits the single
		// terminal lifecycle event; there is no separate early failure event.
		c.finalizeBatch(ctx, batchID, opts, tasks, nil, err)
		return
	}
	if updated == nil || updated.Status.Terminal() || updated.Status != subagentbatch.BatchRunning || updated.OwnerID != ownerID {
		return
	}
	claimToken := updated.FencingToken
	stopHeartbeat := c.startHeartbeat(ctx, batchID, ownerID, claimToken)
	defer stopHeartbeat()
	// M1/ADR-1: only background batches write progress back, and only when the
	// host opted in with a positive interval.
	progressWriteback := c.taskProgressWritebackEnabled(opts.ExecutionMode)
	stopProgress := func() {}
	if progressWriteback {
		stopProgress = c.startTaskProgressRefresher(ctx, batchID)
	}
	c.emit("subagent.batch.started", map[string]interface{}{
		"batch_id":            batchID,
		"parent_session_id":   opts.ParentSessionID,
		"parent_turn_id":      opts.ParentTurnID,
		"parent_tool_call_id": opts.ParentToolCallID,
		"trace_id":            opts.TraceID,
		"execution_mode":      string(opts.ExecutionMode),
		"task_count":          len(tasks),
	})

	reports, runErr := c.runTasksWithProgress(ctx, batchID, opts, tasks, progressWriteback)
	// Stop refreshing before finalization: the settle path below force-writes
	// its own stamps, and no throttled tick may race the terminal result CAS.
	stopProgress()
	c.finalizeBatch(ctx, batchID, opts, tasks, reports, runErr)
}

// startHeartbeat renews the durable owner lease while the scheduler is
// running. Recovery uses HeartbeatAt as its stale-worker fence, so a one-time
// claim timestamp is insufficient for batches that legitimately run longer
// than the restart grace period.
func (c *SubagentBatchCoordinator) startHeartbeat(ctx context.Context, batchID, ownerID, fencingToken string) func() {
	interval := c.heartbeatEvery
	if interval <= 0 {
		interval = time.Minute
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				heartbeatTimeout := interval
				if heartbeatTimeout > 5*time.Second {
					heartbeatTimeout = 5 * time.Second
				}
				persistCtx, cancel := context.WithTimeout(context.Background(), heartbeatTimeout)
				c.renewHeartbeat(persistCtx, batchID, ownerID, fencingToken)
				cancel()
			case <-ctx.Done():
				return
			case <-stop:
				return
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(stop) })
		<-done
	}
}

func (c *SubagentBatchCoordinator) renewHeartbeat(ctx context.Context, batchID, ownerID, fencingToken string) {
	unlockWrite, writable := c.acquireBatchWrite(batchID)
	if !writable {
		return
	}
	defer unlockWrite()
	current, err := c.store.GetBatch(ctx, batchID)
	if err != nil || current == nil || current.Status.Terminal() || current.OwnerID != ownerID || current.FencingToken != fencingToken {
		return
	}
	_, _ = c.store.UpdateBatch(ctx, batchID, current.Version, func(batch *subagentbatch.SubagentBatch) {
		if batch.Status.Terminal() || batch.OwnerID != ownerID || batch.FencingToken != fencingToken {
			return
		}
		batch.HeartbeatAt = subagentbatch.Now()
	})
}

// TaskProgressWriteCounts returns a snapshot of the TaskProgressInterval
// write-back counters for host debug surfaces. Safe to call concurrently.
func (c *SubagentBatchCoordinator) TaskProgressWriteCounts() SubagentTaskProgressCounts {
	if c == nil {
		return SubagentTaskProgressCounts{}
	}
	return SubagentTaskProgressCounts{
		Writes:           c.taskProgressStats.writes.Load(),
		WindowSkipped:    c.taskProgressStats.windowSkipped.Load(),
		ConflictsDropped: c.taskProgressStats.conflictsDropped.Load(),
		Errors:           c.taskProgressStats.errors.Load(),
	}
}

// taskProgressWritebackEnabled reports whether M1 progress write-back applies
// to one worker. Hosts opt in with interval > 0 and ADR-1 restricts the
// feature to background batches: wait/foreground batches keep the pre-M1
// behavior (no LastProgressAt writes at all).
func (c *SubagentBatchCoordinator) taskProgressWritebackEnabled(mode subagentbatch.ExecutionMode) bool {
	return c != nil && c.taskProgressEvery > 0 && mode == subagentbatch.ExecutionModeBackground
}

// startTaskProgressRefresher launches the throttled LastProgressAt writer for
// one claimed background batch. The returned stop function is idempotent and
// only returns after the refresher goroutine exited, so callers can stop it
// before finalizing without racing a late progress write against the settle
// path.
func (c *SubagentBatchCoordinator) startTaskProgressRefresher(ctx context.Context, batchID string) func() {
	if c == nil || c.taskProgressEvery <= 0 {
		return func() {}
	}
	interval := c.taskProgressEvery
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				writeTimeout := interval
				if writeTimeout > 5*time.Second {
					writeTimeout = 5 * time.Second
				}
				persistCtx, cancel := context.WithTimeout(context.Background(), writeTimeout)
				c.refreshBatchTaskProgress(persistCtx, batchID, interval)
				cancel()
			case <-ctx.Done():
				return
			case <-stop:
				return
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(stop) })
		<-done
	}
}

// refreshBatchTaskProgress stamps LastProgressAt on every non-terminal task of
// the batch at most once per window. The stored LastProgressAt is the throttle
// state: a fresh stamp coalesces the tick, a stale/nil one triggers one
// CAS-versioned write whose rejection (stale version, terminal task/batch) is
// dropped silently. Progress is best-effort and must never affect execution.
func (c *SubagentBatchCoordinator) refreshBatchTaskProgress(ctx context.Context, batchID string, interval time.Duration) {
	if c == nil || c.store == nil {
		return
	}
	unlockWrite, writable := c.acquireBatchWrite(batchID)
	if !writable {
		return
	}
	records, err := c.store.ListTasks(ctx, batchID)
	unlockWrite()
	if err != nil {
		c.taskProgressStats.errors.Add(1)
		c.emitTaskProgressError(batchID, "", err)
		return
	}
	now := subagentbatch.Now()
	for i := range records {
		record := records[i]
		if record.Status.Terminal() {
			continue
		}
		if record.LastProgressAt != nil && !record.LastProgressAt.IsZero() && now.Sub(*record.LastProgressAt) < interval {
			c.taskProgressStats.windowSkipped.Add(1)
			continue
		}
		c.writeTaskProgress(ctx, batchID, record.TaskID, record.Version, now)
	}
}

// writeTaskProgress applies one throttled LastProgressAt stamp using the
// version read by refreshBatchTaskProgress. It is best-effort: conflicts are
// counted and dropped, other failures are counted and reported through a
// rate-limited debug event, and neither path reports back to the caller.
func (c *SubagentBatchCoordinator) writeTaskProgress(ctx context.Context, batchID, taskID string, expectedVersion int64, now time.Time) {
	unlockWrite, writable := c.acquireBatchWrite(batchID)
	if !writable {
		return
	}
	_, err := c.store.UpdateTask(ctx, batchID, taskID, expectedVersion, func(task *subagentbatch.SubagentTaskRecord) {
		task.LastProgressAt = &now
	})
	unlockWrite()
	if err == nil {
		c.taskProgressStats.writes.Add(1)
		return
	}
	c.recordTaskProgressWriteError(batchID, taskID, err)
}

// recordTaskProgressWriteError classifies one failed progress write: CAS/fence
// rejections (stale version, terminal task or batch) are dropped silently,
// everything else is counted and reported through a rate-limited debug event.
// Callers must already hold no batch write barrier.
func (c *SubagentBatchCoordinator) recordTaskProgressWriteError(batchID, taskID string, err error) {
	if err == nil {
		return
	}
	var conflict *subagentbatch.VersionConflictError
	if errors.As(err, &conflict) {
		c.taskProgressStats.conflictsDropped.Add(1)
		return
	}
	c.taskProgressStats.errors.Add(1)
	c.emitTaskProgressError(batchID, taskID, err)
}

// emitTaskProgressError publishes the existing best-effort
// subagent.batch.progress event pattern, rate-limited to
// taskProgressErrorEmitMinInterval so a persistent store failure cannot storm
// the bus.
func (c *SubagentBatchCoordinator) emitTaskProgressError(batchID, taskID string, err error) {
	if c == nil || err == nil {
		return
	}
	now := time.Now()
	c.progressErrMu.Lock()
	if !c.progressErrLast.IsZero() && now.Sub(c.progressErrLast) < taskProgressErrorEmitMinInterval {
		c.progressErrMu.Unlock()
		return
	}
	c.progressErrLast = now
	c.progressErrMu.Unlock()
	payload := map[string]interface{}{
		"batch_id":    batchID,
		"error":       err.Error(),
		"error_class": subagentbatch.CanonicalErrorClass(err),
	}
	if strings.TrimSpace(taskID) != "" {
		payload["task_id"] = taskID
	}
	c.emit("subagent.batch.progress", payload)
}

// runTasksWithProgress runs the tasks through the scheduler, mirroring task
// transitions (started) into the store along the way. Result persistence is
// deferred to finalizeBatch so the worker writes the cohort atomically and
// avoids racing per-task CAS from parallel wave goroutines.
func (c *SubagentBatchCoordinator) runTasksWithProgress(ctx context.Context, batchID string, opts BatchStartOptions, tasks []SubagentTask, progressWriteback bool) ([]SubagentResult, error) {
	c.mu.Lock()
	executor := c.executor
	c.mu.Unlock()
	if executor == nil {
		return nil, fmt.Errorf("subagent batch: scheduler is not configured")
	}
	runOpts := SubagentRunOptions{
		TraceID:          opts.TraceID,
		ParentSessionID:  opts.ParentSessionID,
		ParentToolCallID: opts.ParentToolCallID,
		Depth:            opts.Depth,
		BatchID:          batchID,
		// §6.4：父会话 prompt-cache key 随批次选项透传（StartBackground 时刻生成）。
		ParentPromptCacheKey: opts.ParentPromptCacheKey,
		OnTaskEvent: func(taskID, event string) {
			c.recordTaskEvent(ctx, batchID, taskID, event, progressWriteback)
		},
		OnTaskBound: func(taskID, childSessionID string) {
			c.bindTaskChildSession(ctx, batchID, taskID, childSessionID)
		},
	}
	// Fork snapshot injection (P2-1'): only load the parent history when at
	// least one task actually requests context=fork — a normal batch must not
	// pay a parent-session load per run. A nil result leaves the fork task to
	// fail its child build with the actionable host-not-wired error.
	if c.parentHistoryFor != nil && subagentTasksRequestFork(tasks) {
		runOpts.ParentHistory = c.parentHistoryFor(ctx, opts.ParentSessionID)
	}
	return executor.RunChildren(ctx, runOpts, tasks)
}

// bindTaskChildSession writes the child session id onto the task row as soon as
// the scheduler knows it (P1-1 / H7). The terminal settle path keeps its own
// backfill as a correction; this is the runtime binding that makes a task
// resolvable by task_id while it is still running, instead of only after it
// settled. Strictly best-effort: a conflict or store error must never fail the
// child run, and an existing binding is never overwritten.
func (c *SubagentBatchCoordinator) bindTaskChildSession(ctx context.Context, batchID, taskID, childSessionID string) {
	taskID = strings.TrimSpace(taskID)
	childSessionID = strings.TrimSpace(childSessionID)
	if c == nil || c.store == nil || taskID == "" || childSessionID == "" {
		return
	}
	unlockWrite, writable := c.acquireBatchWrite(batchID)
	if !writable {
		return
	}
	defer unlockWrite()
	batch, err := c.store.GetBatch(ctx, batchID)
	if err != nil || batch == nil || batch.Status.Terminal() {
		return
	}
	task, err := c.store.GetTask(ctx, batchID, taskID)
	if err != nil || task == nil || task.Status.Terminal() {
		return
	}
	if strings.TrimSpace(task.ChildSessionID) == childSessionID {
		return
	}
	if _, err := c.store.UpdateTask(ctx, batchID, taskID, task.Version, func(current *subagentbatch.SubagentTaskRecord) {
		if current.Status.Terminal() {
			return
		}
		if strings.TrimSpace(current.ChildSessionID) != "" {
			return
		}
		current.ChildSessionID = childSessionID
	}); err != nil {
		c.recordTaskProgressWriteError(batchID, taskID, err)
	}
}

// recordTaskEvent mirrors a single task lifecycle transition into the store.
func (c *SubagentBatchCoordinator) recordTaskEvent(ctx context.Context, batchID, taskID, event string, progressWriteback bool) {
	now := subagentbatch.Now()
	switch event {
	case "started":
		unlockWrite, writable := c.acquireBatchWrite(batchID)
		if !writable {
			return
		}
		progressStamped := false
		_, err := c.store.UpdateTask(ctx, batchID, taskID, -1, func(t *subagentbatch.SubagentTaskRecord) {
			if t.Status.Terminal() {
				return
			}
			resumed := t.Status == subagentbatch.TaskParked
			t.Status = subagentbatch.TaskRunning
			if t.StartedAt == nil {
				t.StartedAt = &now
			}
			if resumed {
				t.Attempt++
			}
			// M1: the started transition forces a progress stamp in the same
			// write; it is a state transition, not a throttled refresh, so the
			// TaskProgressInterval window never suppresses it (ADR-1: only
			// background batches participate).
			if progressWriteback {
				t.LastProgressAt = &now
				progressStamped = true
			}
			t.UpdatedAt = now
		})
		unlockWrite()
		if err == nil {
			if progressStamped {
				c.taskProgressStats.writes.Add(1)
			}
			c.emit("subagent.task.started", map[string]interface{}{
				"batch_id": batchID,
				"task_id":  taskID,
			})
		}
	}
}

// parkTaskResult moves one task to the non-terminal parked state and stores the
// partial result capsule that a later resume uses as continuation evidence. It
// deliberately does not use RecordTaskResult: that path stamps FinishedAt and is
// reserved for terminal outcomes. The transition is CAS-guarded and idempotent.
func (c *SubagentBatchCoordinator) parkTaskResult(ctx context.Context, batchID, taskID string, result *subagentbatch.TaskResult, progressWriteback bool) (alreadyParked bool, err error) {
	if c == nil || c.store == nil {
		return false, fmt.Errorf("subagent batch coordinator is not configured")
	}
	unlockWrite, writable := c.acquireBatchWrite(batchID)
	if !writable {
		return false, &subagentbatch.VersionConflictError{Kind: "batch", ID: batchID, Expected: -1}
	}
	defer unlockWrite()

	batch, err := c.store.GetBatch(ctx, batchID)
	if err != nil {
		return false, err
	}
	if batch == nil {
		return false, fmt.Errorf("subagent batch %q not found", batchID)
	}
	if batch.Status.Terminal() {
		return false, &subagentbatch.VersionConflictError{Kind: "batch", ID: batchID, Expected: -1, Actual: batch.Version}
	}
	task, err := c.store.GetTask(ctx, batchID, taskID)
	if err != nil {
		return false, err
	}
	if task == nil {
		return false, fmt.Errorf("subagent task %q not found", taskID)
	}
	if task.Status.Terminal() {
		return false, &subagentbatch.VersionConflictError{Kind: "task", ID: taskID, Expected: -1, Actual: task.Version}
	}
	alreadyParked = task.Status == subagentbatch.TaskParked

	payload, err := json.Marshal(result)
	if err != nil {
		return false, fmt.Errorf("subagentbatch: marshal parked result: %w", err)
	}
	if task.Status == subagentbatch.TaskPending || task.Status == subagentbatch.TaskReady {
		now := subagentbatch.Now()
		promoted, promoteErr := c.store.UpdateTask(ctx, batchID, taskID, task.Version, func(current *subagentbatch.SubagentTaskRecord) {
			if current.Status.Terminal() {
				return
			}
			current.Status = subagentbatch.TaskRunning
			if current.StartedAt == nil {
				current.StartedAt = &now
			}
			current.UpdatedAt = now
		})
		if promoteErr != nil {
			return false, promoteErr
		}
		if promoted == nil {
			return false, fmt.Errorf("subagent task %q promotion returned nil", taskID)
		}
		task = promoted
	}
	if task.Status != subagentbatch.TaskRunning && task.Status != subagentbatch.TaskParked {
		return false, fmt.Errorf("subagent task %q cannot park from %s", taskID, task.Status)
	}

	now := subagentbatch.Now()
	updated, err := c.store.UpdateTask(ctx, batchID, taskID, task.Version, func(current *subagentbatch.SubagentTaskRecord) {
		if current.Status.Terminal() {
			return
		}
		current.Status = subagentbatch.TaskParked
		current.ResultSummary = payload
		current.FinishedAt = nil
		current.ErrorClass = ""
		current.ErrorCode = ""
		if progressWriteback {
			current.LastProgressAt = &now
		}
		current.UpdatedAt = now
	})
	if err != nil {
		return false, err
	}
	if updated == nil || updated.Status != subagentbatch.TaskParked {
		return false, fmt.Errorf("subagent task %q did not enter parked state", taskID)
	}
	return alreadyParked, nil
}

// prepareTaskResult advances a task to a legal source state and records its
// terminal result using an exact task-version CAS. The older -1 write path was
// able to turn pending/ready rows directly into failed (an illegal transition)
// and could overwrite a result committed by a sibling owner. Keeping the
// read/promote/result sequence behind the coordinator write barrier also makes
// local lifecycle emission correspond to the durable mutation that succeeded.
func (c *SubagentBatchCoordinator) prepareTaskResult(ctx context.Context, batchID, taskID string, status subagentbatch.TaskStatus, result *subagentbatch.TaskResult, progressWriteback bool) (alreadyTerminal bool, err error) {
	if c == nil || c.store == nil {
		return false, fmt.Errorf("subagent batch coordinator is not configured")
	}
	unlockWrite, writable := c.acquireBatchWrite(batchID)
	if !writable {
		return false, &subagentbatch.VersionConflictError{Kind: "batch", ID: batchID, Expected: -1}
	}
	defer unlockWrite()

	batch, err := c.store.GetBatch(ctx, batchID)
	if err != nil {
		return false, err
	}
	if batch == nil {
		return false, fmt.Errorf("subagent batch %q not found", batchID)
	}
	if batch.Status.Terminal() && batch.Status != subagentbatch.BatchCanceled {
		return false, &subagentbatch.VersionConflictError{Kind: "batch", ID: batchID, Expected: -1, Actual: batch.Version}
	}

	task, err := c.store.GetTask(ctx, batchID, taskID)
	if err != nil {
		return false, err
	}
	if task == nil {
		return false, fmt.Errorf("subagent task %q not found", taskID)
	}
	if task.Status.Terminal() {
		if task.Status == status && (batch.Status != subagentbatch.BatchCanceled || status == subagentbatch.TaskCanceled) {
			return true, nil
		}
		return false, &subagentbatch.VersionConflictError{Kind: "batch", ID: batchID, Expected: -1, Actual: batch.Version}
	}

	version := task.Version
	if status == subagentbatch.TaskSucceeded || status == subagentbatch.TaskFailed || status == subagentbatch.TaskFailedWithResult {
		switch task.Status {
		case subagentbatch.TaskPending, subagentbatch.TaskReady, subagentbatch.TaskParked:
			progressStamped := false
			updated, updateErr := c.store.UpdateTask(ctx, batchID, taskID, version, func(current *subagentbatch.SubagentTaskRecord) {
				if current.Status.Terminal() {
					return
				}
				now := subagentbatch.Now()
				current.Status = subagentbatch.TaskRunning
				if current.StartedAt == nil {
					current.StartedAt = &now
				}
				// M1: the settle path force-writes a progress stamp in the
				// same write; it is not a throttled refresh (background only).
				if progressWriteback {
					current.LastProgressAt = &now
					progressStamped = true
				}
				current.UpdatedAt = now
			})
			if updateErr != nil {
				return false, updateErr
			}
			if updated == nil {
				return false, fmt.Errorf("subagent task %q promotion returned nil", taskID)
			}
			if progressStamped {
				c.taskProgressStats.writes.Add(1)
			}
			version = updated.Version
		case subagentbatch.TaskRunning:
			// M1: force a fresh progress stamp right before the terminal
			// result CAS so the throttle window can never leave the last
			// stamp older than the result. Best-effort: on failure keep the
			// version read above so the result write behaves exactly as
			// before (a CAS conflict here implies that write would conflict
			// too). The batch write barrier is already held by this method.
			if progressWriteback {
				now := subagentbatch.Now()
				stamped, stampErr := c.store.UpdateTask(ctx, batchID, taskID, version, func(current *subagentbatch.SubagentTaskRecord) {
					current.LastProgressAt = &now
				})
				if stampErr == nil && stamped != nil {
					c.taskProgressStats.writes.Add(1)
					version = stamped.Version
				} else if stampErr != nil {
					c.recordTaskProgressWriteError(batchID, taskID, stampErr)
				}
			}
		default:
			return false, fmt.Errorf("subagent task %q cannot settle from %s", taskID, task.Status)
		}
	}
	// M3 (§3.4 改动 3): the durable capsule carries TaskResult.SessionID, but the
	// task row itself had no producer for ChildSessionID, so session-keyed reads
	// (read_agent_result / include_results) could only fall back to the capsule.
	// Backfill it through the same CAS/fence discipline as the result write, but
	// strictly best-effort: a failure here must never turn into a result-write
	// failure, and a conflict (stale version, terminal batch) is an expected
	// loser that is dropped silently instead of overwriting another owner's row.
	if result != nil {
		if sessionID := strings.TrimSpace(result.SessionID); sessionID != "" && strings.TrimSpace(task.ChildSessionID) == "" {
			updated, sessionErr := c.store.UpdateTask(ctx, batchID, taskID, version, func(current *subagentbatch.SubagentTaskRecord) {
				if strings.TrimSpace(current.ChildSessionID) == "" {
					current.ChildSessionID = sessionID
				}
			})
			switch {
			case sessionErr == nil && updated != nil:
				version = updated.Version
			case sessionErr != nil:
				var conflict *subagentbatch.VersionConflictError
				if !errors.As(sessionErr, &conflict) {
					c.emit("subagent.batch.progress", map[string]interface{}{
						"batch_id":    batchID,
						"task_id":     taskID,
						"field":       "child_session_id",
						"error":       sessionErr.Error(),
						"error_class": subagentbatch.CanonicalErrorClass(sessionErr),
					})
				}
			}
		}
	}
	if err := c.store.RecordTaskResult(ctx, batchID, taskID, version, status, result); err != nil {
		return false, err
	}
	return false, nil
}

// batchAbortReason captures why a worker stopped before producing reports for
// every task, so unfinished tasks can be durably classified instead of being
// recorded as generic failures.
type batchAbortReason int

const (
	batchAbortNone batchAbortReason = iota
	batchAbortCanceled
	batchAbortTimedOut
)

// reportProduced reports whether a SubagentResult carries real child output.
// The scheduler returns one result per started task, but a zero slot here means
// the task never ran; such tasks must be classified from the batch-level abort
// reason rather than treated as failures (TaskPending -> TaskFailed is not even
// a legal transition).
func reportProduced(r SubagentResult) bool {
	return r.TurnParked || r.Success || r.Error != "" || r.Summary != "" || r.SessionID != "" ||
		len(r.Findings) > 0 || len(r.Patches) > 0
}

// resultHasDeliverable reports whether a durable result capsule carries
// something a parent can actually use (P0-2). The predicate is deliberately
// about payload, not about Error: a capsule that only carries the failure
// reason has nothing to hand back, so it must stay a bare failed. SessionID
// counts because it makes the child transcript retrievable through
// read_agent_result even when the summary is empty.
func resultHasDeliverable(res *subagentbatch.TaskResult) bool {
	if res == nil {
		return false
	}
	return strings.TrimSpace(res.Summary) != "" ||
		len(res.Findings) > 0 ||
		len(res.Patches) > 0 ||
		strings.TrimSpace(res.ArtifactRef) != "" ||
		strings.TrimSpace(res.SessionID) != ""
}

// finalizeBatch persists per-task results, computes the terminal batch status
// and summary, and emits the matching terminal lifecycle event.
func (c *SubagentBatchCoordinator) finalizeBatch(ctx context.Context, batchID string, opts BatchStartOptions, tasks []SubagentTask, reports []SubagentResult, runErr error) {
	now := subagentbatch.Now()
	if reports == nil {
		reports = make([]SubagentResult, len(tasks))
	}
	// Classify tasks that never produced a report by the batch-level reason the
	// worker stopped: an explicit cancel maps them to TaskCanceled, a deadlined
	// worker to TaskTimedOut, so durable task records and the terminal batch
	// status agree. A plain "failed" would not even be a legal transition from
	// TaskPending.
	abortReason := batchAbortNone
	switch {
	case ctx.Err() == context.Canceled:
		abortReason = batchAbortCanceled
	case ctx.Err() == context.DeadlineExceeded:
		abortReason = batchAbortTimedOut
	}
	// The worker context may already be canceled or past its deadline by the
	// time finalization runs, so durable writes must use a detached context;
	// otherwise RecordTaskResult/UpdateBatch fail inside dead transactions and
	// the ledger never reflects the terminal task/batch states. Classification
	// (abortReason and terminalBatchStatus) still uses the original ctx.
	persistCtx := agentWithoutCancel(ctx)
	var unlockWrite func()
	var writable bool
	unlockWrite, writable = c.acquireBatchWrite(batchID)
	if !writable {
		return
	}
	unlockWrite()
	statuses := make(map[string]string, len(tasks))
	var criticalErrors []string
	resultWriteBlocked := false
	unreported := false
	// M1/ADR-1: background batches with an opted-in interval force a progress
	// stamp on the settle path.
	progressWriteback := c.taskProgressWritebackEnabled(opts.ExecutionMode)

	for i, task := range tasks {
		taskID := strings.TrimSpace(task.ID)
		if taskID == "" {
			taskID = "task_" + fmt.Sprint(i)
		}
		var result subagentResultForStore
		var ts subagentbatch.TaskStatus
		result.TaskID = taskID
		result.Role = task.Role
		if i < len(reports) && reportProduced(reports[i]) {
			r := reports[i]
			result = subagentResultForStore{
				TaskID:        taskID,
				Role:          task.Role,
				SessionID:     r.SessionID,
				UsageTotal:    usageTotal(r.Usage),
				Success:       r.Success && r.Error == "",
				Summary:       r.Summary,
				Findings:      r.Findings,
				Patches:       batchFilePatchesToSpec(r.Patches),
				Error:         r.Error,
				RouteWarnings: append([]string(nil), r.Route.Warnings...),
			}
			switch {
			case r.TurnParked && abortReason == batchAbortNone:
				ts = subagentbatch.TaskParked
			case r.Success && r.Error == "":
				ts = subagentbatch.TaskSucceeded
			default:
				ts = subagentbatch.TaskFailed
				criticalErrors = append(criticalErrors, compactTaskError(taskID, r.Error))
			}
		} else {
			unreported = true
			switch abortReason {
			case batchAbortCanceled:
				result.Error = "batch canceled before task ran"
				ts = subagentbatch.TaskCanceled
			case batchAbortTimedOut:
				result.Error = "batch deadline exceeded before task ran"
				ts = subagentbatch.TaskTimedOut
			default:
				result.Error = "batch aborted before task ran"
				// The durable preflight below promotes pending/ready rows through
				// running before recording failed. A scheduler may already have
				// emitted started for this same zero-report slot.
				ts = subagentbatch.TaskFailed
				criticalErrors = append(criticalErrors, compactTaskError(taskID, result.Error))
			}
		}
		taskResult := &subagentbatch.TaskResult{
			TaskID:        result.TaskID,
			Role:          result.Role,
			SessionID:     result.SessionID,
			Success:       result.Success,
			Summary:       result.Summary,
			Findings:      result.Findings,
			Patches:       result.Patches,
			Error:         result.Error,
			UsageTotal:    result.UsageTotal,
			ArtifactRef:   result.ArtifactRef,
			RouteWarnings: append([]string(nil), result.RouteWarnings...),
		}
		// P0-2: a failure that still produced a deliverable is not a bare
		// failure. The terminal status must say so, otherwise the parent has to
		// choose between trusting the status (and re-dispatching work that
		// already exists) and trusting the payload (which P0-1 made readable).
		// The zero-report branch above keeps TaskFailed: it has no payload.
		if ts == subagentbatch.TaskFailed && resultHasDeliverable(taskResult) {
			ts = subagentbatch.TaskFailedWithResult
		}
		var alreadyTerminal bool
		var prepareErr error
		if ts == subagentbatch.TaskParked {
			alreadyTerminal, prepareErr = c.parkTaskResult(persistCtx, batchID, taskID, taskResult, progressWriteback)
		} else {
			alreadyTerminal, prepareErr = c.prepareTaskResult(persistCtx, batchID, taskID, ts, taskResult, progressWriteback)
		}
		if prepareErr != nil {
			var conflict *subagentbatch.VersionConflictError
			if errors.As(prepareErr, &conflict) && conflict.Kind == "batch" {
				resultWriteBlocked = true
			} else {
				c.emit("subagent.batch.progress", map[string]interface{}{
					"batch_id":    batchID,
					"task_id":     taskID,
					"error":       prepareErr.Error(),
					"error_class": subagentbatch.CanonicalErrorClass(prepareErr),
				})
			}
			continue
		}
		statuses[taskID] = string(ts)
		if alreadyTerminal {
			continue
		}
		eventType := "subagent.task.completed"
		if ts == subagentbatch.TaskParked {
			eventType = runtimeevents.EventSubagentTaskParked
		}
		payload := map[string]interface{}{
			"batch_id": batchID,
			"task_id":  taskID,
			"status":   string(ts),
		}
		if ts == subagentbatch.TaskParked {
			payload["parent_session_id"] = opts.ParentSessionID
			payload["trace_id"] = opts.TraceID
		}
		c.emit(eventType, payload)
	}
	if resultWriteBlocked {
		// A durable batch fence won while task results were being flushed. Do not
		// derive a terminal summary from a partial cohort or emit any lifecycle
		// events from this stale worker.
		return
	}
	if unreported && abortReason == batchAbortNone && runErr == nil {
		runErr = errors.New("batch aborted before task ran")
	}

	unlockWrite, writable = c.acquireBatchWrite(batchID)
	if !writable {
		return
	}
	batch, err := c.store.GetBatch(persistCtx, batchID)
	if err != nil || batch == nil {
		batch = &subagentbatch.SubagentBatch{BatchID: batchID, CreatedAt: now}
	}
	records, listErr := c.store.ListTasks(persistCtx, batchID)
	unlockWrite()
	if listErr != nil {
		c.emit("subagent.batch.progress", map[string]interface{}{
			"batch_id":    batchID,
			"error":       listErr.Error(),
			"error_class": subagentbatch.CanonicalErrorClass(listErr),
		})
		return
	}
	counts := subagentbatch.DeriveTaskCounts(records)
	completed, failed, canceled, timedOut := counts.Completed, counts.FailedTotal(), counts.Canceled, counts.TimedOut
	if len(records) != len(tasks) {
		c.emit("subagent.batch.progress", map[string]interface{}{
			"batch_id":    batchID,
			"error":       fmt.Sprintf("durable task count %d does not match requested count %d", len(records), len(tasks)),
			"error_class": "durability",
		})
		return
	}
	if counts.Parked > 0 {
		if counts.Running > 0 || counts.Queued > 0 {
			c.emit("subagent.batch.progress", map[string]interface{}{
				"batch_id": batchID,
				"error": fmt.Sprintf(
					"parked batch still has live tasks: parked=%d running=%d queued=%d",
					counts.Parked, counts.Running, counts.Queued,
				),
				"error_class": "durability",
			})
			return
		}
		summary := subagentbatch.BatchSummary{
			BatchID:               batchID,
			Status:                subagentbatch.BatchParked,
			TaskCount:             len(tasks),
			CompletedCount:        completed,
			ParkedCount:           counts.Parked,
			FailedCount:           failed,
			FailedWithResultCount: counts.FailedWithResult,
			CanceledCount:         canceled,
			TimedOutCount:         timedOut,
			ElapsedMillis:         elapsedMillis(batch.CreatedAt, now),
			CriticalErrors:        compactStrings(criticalErrors),
			TaskStatuses:          statuses,
			CreatedAt:             batch.CreatedAt,
		}
		summaryJSON, _ := json.Marshal(summary)
		unlockWrite, writable = c.acquireBatchWrite(batchID)
		if !writable {
			return
		}
		latest, latestErr := c.store.GetBatch(persistCtx, batchID)
		unlockWrite()
		if latestErr != nil || latest == nil || latest.Status.Terminal() ||
			latest.OwnerID != c.coordinatorOwnerID() || strings.TrimSpace(latest.FencingToken) == "" {
			return
		}
		unlockWrite, writable = c.acquireBatchWrite(batchID)
		if !writable {
			return
		}
		persisted, updateErr := c.store.UpdateBatch(persistCtx, batchID, latest.Version, func(b *subagentbatch.SubagentBatch) {
			if b.Status.Terminal() || b.OwnerID != c.coordinatorOwnerID() || b.FencingToken != latest.FencingToken {
				return
			}
			b.Status = subagentbatch.BatchParked
			b.ResultSummary = summaryJSON
			b.ErrorClass = ""
			b.ErrorDetail = ""
			b.UpdatedAt = now
			b.FinishedAt = nil
			b.HeartbeatAt = now
			b.QueuedCount = counts.Queued
			b.RunningCount = 0
			b.CompletedCount = completed
			b.FailedCount = failed
			b.CanceledCount = canceled
			b.TimedOutCount = timedOut
			// Parked means no worker currently owns execution. Clearing the
			// lease makes the CAS claim in ResumeParkedBatches unambiguous and
			// prevents heartbeat renewal from resurrecting a stopped worker.
			b.OwnerID = ""
			b.FencingToken = ""
		})
		unlockWrite()
		if updateErr != nil || persisted == nil || persisted.Status != subagentbatch.BatchParked {
			return
		}
		c.emit(runtimeevents.EventSubagentBatchParked, map[string]interface{}{
			"batch_id":          batchID,
			"parent_session_id": latest.ParentSessionID,
			"root_scope_id":     latest.RootScopeID,
			"trace_id":          latest.TraceID,
			"status":            string(subagentbatch.BatchParked),
			"parked_count":      counts.Parked,
			"task_count":        len(tasks),
			"task_statuses":     statuses,
		})
		return
	}
	for _, record := range records {
		if !record.Status.Terminal() {
			c.emit("subagent.batch.progress", map[string]interface{}{
				"batch_id":    batchID,
				"task_id":     record.TaskID,
				"error":       fmt.Sprintf("task remains non-terminal during finalization: %s", record.Status),
				"error_class": "durability",
			})
			return
		}
	}

	status, errorClass := c.terminalBatchStatus(ctx, batch, runErr, failed, canceled, timedOut, completed)
	summary := subagentbatch.BatchSummary{
		BatchID:               batchID,
		Status:                status,
		TaskCount:             len(tasks),
		CompletedCount:        completed,
		FailedCount:           failed,
		FailedWithResultCount: counts.FailedWithResult,
		CanceledCount:         canceled,
		TimedOutCount:         timedOut,
		ElapsedMillis:         elapsedMillis(batch.CreatedAt, now),
		ErrorClass:            errorClass,
		CriticalErrors:        compactStrings(criticalErrors),
		TaskStatuses:          statuses,
		CreatedAt:             batch.CreatedAt,
		FinishedAt:            now,
	}
	summaryJSON, _ := json.Marshal(summary)

	errorDetail := ""
	if runErr != nil {
		errorDetail = runErr.Error()
	}
	finishedAt := now
	// Re-read the row after task result writes and finalize only if this worker
	// still owns the durable fencing token. A cancel/recovery/sibling worker may
	// have advanced the row while the scheduler was running; unguarded -1 CAS
	// would otherwise allow a late worker to resurrect or rewrite a terminal row.
	unlockWrite, writable = c.acquireBatchWrite(batchID)
	if !writable {
		return
	}
	latest, latestErr := c.store.GetBatch(persistCtx, batchID)
	unlockWrite()
	if latestErr != nil || latest == nil || latest.OwnerID != c.coordinatorOwnerID() || strings.TrimSpace(latest.FencingToken) == "" || (latest.Status.Terminal() && latest.Status != subagentbatch.BatchCanceled) {
		return
	}
	unlockWrite, writable = c.acquireBatchWrite(batchID)
	if !writable {
		return
	}
	persistedBatch, updateErr := c.store.UpdateBatch(persistCtx, batchID, latest.Version, func(b *subagentbatch.SubagentBatch) {
		if b.OwnerID != c.coordinatorOwnerID() || b.FencingToken != latest.FencingToken {
			return
		}
		// Cancel() durably marks a batch canceled (a terminal state) before the
		// worker finalizes, so an owner-matched canceled batch still needs its
		// final summary/counts persisted; only the status flip is skipped once the
		// batch is already terminal, avoiding a terminal->terminal re-transition.
		if !b.Status.Terminal() {
			b.Status = status
		}
		b.ResultSummary = summaryJSON
		b.ErrorClass = errorClass
		b.ErrorDetail = errorDetail
		b.UpdatedAt = now
		b.FinishedAt = &finishedAt
		b.HeartbeatAt = now
		// Keep the durable count columns consistent with the summary so
		// recovery/dashboards never see a completed batch with zero counts.
		// Every durable task was verified terminal above, so queued is derived
		// (not "everything the four legacy counters did not cover"): the old
		// subtraction silently re-labelled skipped rows as queued work.
		b.QueuedCount = counts.Queued
		b.RunningCount = 0
		b.CompletedCount = completed
		b.FailedCount = failed
		b.CanceledCount = canceled
		b.TimedOutCount = timedOut
	})
	unlockWrite()
	if updateErr != nil {
		// Another owner may have converged the row between our read and CAS
		// update. Re-read the durable terminal record and let its mailbox
		// idempotency boundary decide whether a notification is still needed;
		// never emit from the stale non-terminal snapshot.
		latestAfter, readErr := c.store.GetBatch(persistCtx, batchID)
		if readErr != nil || latestAfter == nil || !latestAfter.Status.Terminal() {
			return
		}
		persistedBatch = latestAfter
		batch = latestAfter
		runErr = nil
		status = latestAfter.Status
		summary.Status = status
		if len(latestAfter.ResultSummary) > 0 {
			var durableSummary subagentbatch.BatchSummary
			if json.Unmarshal(latestAfter.ResultSummary, &durableSummary) == nil && durableSummary.BatchID != "" {
				summary = durableSummary
			}
		}
	} else if persistedBatch == nil || !persistedBatch.Status.Terminal() {
		// A successful CAS must return the updated terminal row. Treat any
		// anomalous/partial store response as non-deliverable rather than
		// fabricating a terminal event from the pre-finalization snapshot.
		return
	} else {
		status = persistedBatch.Status
		summary.Status = status
	}

	c.emitTerminalEvent(persistCtx, persistedBatch, batchID, status, opts, summary, runErr, batch.CancelReason, batch.CancelRequestedAt)
}

// terminalBatchStatus decides the durable terminal status for the batch. Order
// matters: the worker context's own outcome wins (an expired deadline yields
// timed_out, an explicit cancel yields canceled — whichever fired on the
// context first), then run errors, then derived per-task counts (canceled,
// timed_out, failed), and finally all-succeeded (completed).
func (c *SubagentBatchCoordinator) terminalBatchStatus(ctx context.Context, batch *subagentbatch.SubagentBatch, runErr error, failed, canceled, timedOut, completed int) (subagentbatch.BatchStatus, string) {
	if ctx.Err() == context.DeadlineExceeded {
		return subagentbatch.BatchTimedOut, "deadline"
	}
	if batch != nil && batch.CancelRequestedAt != nil {
		return subagentbatch.BatchCanceled, "canceled"
	}
	if runErr != nil {
		return subagentbatch.BatchFailed, subagentbatch.CanonicalErrorClass(runErr)
	}
	if canceled > 0 {
		return subagentbatch.BatchCanceled, "canceled"
	}
	if timedOut > 0 {
		return subagentbatch.BatchTimedOut, "timeout"
	}
	if failed > 0 {
		return subagentbatch.BatchFailed, "task_failure"
	}
	return subagentbatch.BatchCompleted, ""
}

func (c *SubagentBatchCoordinator) emitTerminalEvent(ctx context.Context, batch *subagentbatch.SubagentBatch, batchID string, status subagentbatch.BatchStatus, opts BatchStartOptions, summary subagentbatch.BatchSummary, runErr error, cancelReason string, cancelRequestedAt *time.Time) {
	payload := terminalPayload(batch, batchID, status, opts, summary)
	if runErr != nil {
		payload["error"] = runErr.Error()
		payload["error_class"] = summary.ErrorClass
	}
	eventType := batchTerminalEventType(status)
	if status == subagentbatch.BatchCanceled {
		// The cancel metadata only lives on the batch record, not on the
		// summary; carry it here so the single terminal event keeps the reason
		// the (now removed) premature Cancel() event used to carry.
		if cancelReason != "" {
			payload["cancel_reason"] = cancelReason
		}
		if cancelRequestedAt != nil {
			payload["cancel_requested_at"] = cancelRequestedAt
		}
	}
	deliveryKey := batchTerminalDeliveryKey(opts.ParentSessionID, batchID, status)
	payload["delivery_key"] = deliveryKey
	payload["display_mirror"] = true
	payload["mirror_source"] = "subagent_batch_terminal_mailbox"
	if projectionErr := c.projectTerminalLifecycle(ctx, batch, eventType, &summary); projectionErr != nil {
		payload["supervision_projection_error"] = projectionErr.Error()
	}
	c.attachSynthesisPacket(ctx, batch, payload)
	delivery := c.deliverTerminalOnce(ctx, batch, eventType, deliveryKey, payload)
	c.recordTerminalDelivery(batchID, eventType, deliveryKey, delivery, payload)
	if delivery.AlreadyDelivered {
		return
	}
	c.emit(eventType, payload)
}

func terminalPayload(batch *subagentbatch.SubagentBatch, batchID string, status subagentbatch.BatchStatus, opts BatchStartOptions, summary subagentbatch.BatchSummary) map[string]interface{} {
	parentSessionID := opts.ParentSessionID
	parentTurnID := opts.ParentTurnID
	parentToolCallID := opts.ParentToolCallID
	traceID := opts.TraceID
	rootScopeID := opts.RootScopeID
	executionMode := opts.ExecutionMode
	if batch != nil {
		if strings.TrimSpace(parentSessionID) == "" {
			parentSessionID = batch.ParentSessionID
		}
		if strings.TrimSpace(parentTurnID) == "" {
			parentTurnID = batch.ParentTurnID
		}
		if strings.TrimSpace(parentToolCallID) == "" {
			parentToolCallID = batch.ParentToolCallID
		}
		if strings.TrimSpace(traceID) == "" {
			traceID = batch.TraceID
		}
		if strings.TrimSpace(rootScopeID) == "" {
			rootScopeID = batch.RootScopeID
		}
		if executionMode == "" {
			executionMode = batch.ExecutionMode
		}
	}
	return map[string]interface{}{
		"batch_id":            batchID,
		"parent_session_id":   parentSessionID,
		"parent_turn_id":      parentTurnID,
		"parent_tool_call_id": parentToolCallID,
		"trace_id":            traceID,
		"root_scope_id":       rootScopeID,
		"execution_mode":      string(executionMode),
		"status":              string(status),
		"task_count":          summary.TaskCount,
		"completed_count":     summary.CompletedCount,
		"failed_count":        summary.FailedCount,
		"canceled_count":      summary.CanceledCount,
		"timed_out_count":     summary.TimedOutCount,
		"elapsed_ms":          summary.ElapsedMillis,
	}
}

func terminalNotificationFromBatch(batch *subagentbatch.SubagentBatch) (string, string, map[string]interface{}) {
	if batch == nil {
		return runtimeevents.EventSubagentBatchFailed, "", map[string]interface{}{}
	}
	var summary subagentbatch.BatchSummary
	if len(batch.ResultSummary) > 0 {
		_ = json.Unmarshal(batch.ResultSummary, &summary)
	}
	if summary.BatchID == "" {
		summary.BatchID = batch.BatchID
	}
	if summary.Status == "" {
		summary.Status = batch.Status
	}
	if summary.TaskCount == 0 {
		summary.TaskCount = batch.TaskCount
	}
	if summary.CompletedCount == 0 {
		summary.CompletedCount = batch.CompletedCount
	}
	if summary.FailedCount == 0 {
		summary.FailedCount = batch.FailedCount
	}
	if summary.CanceledCount == 0 {
		summary.CanceledCount = batch.CanceledCount
	}
	if summary.TimedOutCount == 0 {
		summary.TimedOutCount = batch.TimedOutCount
	}
	payload := terminalPayload(batch, batch.BatchID, batch.Status, BatchStartOptions{}, summary)
	if batch.ErrorDetail != "" {
		payload["error"] = batch.ErrorDetail
		payload["error_class"] = batch.ErrorClass
	}
	if batch.CancelReason != "" {
		payload["cancel_reason"] = batch.CancelReason
	}
	if batch.CancelRequestedAt != nil {
		payload["cancel_requested_at"] = batch.CancelRequestedAt
	}
	eventType := batchTerminalEventType(batch.Status)
	deliveryKey := batchTerminalDeliveryKey(batch.ParentSessionID, batch.BatchID, batch.Status)
	payload["delivery_key"] = deliveryKey
	payload["display_mirror"] = true
	payload["mirror_source"] = "subagent_batch_terminal_mailbox"
	return eventType, deliveryKey, payload
}

// projectTerminalLifecycle is deliberately best-effort. The batch row has
// already reached a durable terminal state before this function is called;
// replay scans invoke it again so a transient host/supervision outage is
// recoverable without changing mailbox or tool-result semantics.
func (c *SubagentBatchCoordinator) projectTerminalLifecycle(ctx context.Context, batch *subagentbatch.SubagentBatch, eventType string, summary *subagentbatch.BatchSummary) error {
	projector := c.lifecycleProjectorSnapshot()
	if projector == nil || batch == nil || !batch.Status.Terminal() {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	projectionTimeout := c.deliveryTimeout
	if projectionTimeout <= 0 {
		projectionTimeout = 5 * time.Second
	}
	projectionCtx, projectionCancel := context.WithTimeout(agentWithoutCancel(ctx), projectionTimeout)
	defer projectionCancel()
	var resolved subagentbatch.BatchSummary
	if summary != nil {
		resolved = *summary
	} else if len(batch.ResultSummary) > 0 {
		_ = json.Unmarshal(batch.ResultSummary, &resolved)
	}
	if resolved.BatchID == "" {
		resolved.BatchID = batch.BatchID
	}
	if resolved.Status == "" {
		resolved.Status = batch.Status
	}
	if resolved.TaskCount == 0 {
		resolved.TaskCount = batch.TaskCount
	}
	if resolved.CompletedCount == 0 {
		resolved.CompletedCount = batch.CompletedCount
	}
	if resolved.FailedCount == 0 {
		resolved.FailedCount = batch.FailedCount
	}
	if resolved.CanceledCount == 0 {
		resolved.CanceledCount = batch.CanceledCount
	}
	if resolved.TimedOutCount == 0 {
		resolved.TimedOutCount = batch.TimedOutCount
	}
	errorDetail := batch.ErrorDetail
	if errorDetail == "" && len(resolved.CriticalErrors) > 0 {
		errorDetail = strings.Join(resolved.CriticalErrors, "; ")
	}
	return projector(projectionCtx, BatchTerminalLifecycle{
		ExecutionID:      batch.ExecutionID(),
		BatchID:          batch.BatchID,
		RootScopeID:      batch.RootScopeID,
		ParentSessionID:  batch.ParentSessionID,
		ParentTurnID:     batch.ParentTurnID,
		ParentEpisodeID:  batch.ParentEpisodeID,
		ParentToolCallID: batch.ParentToolCallID,
		TraceID:          batch.TraceID,
		ExecutionMode:    batch.ExecutionMode,
		Status:           batch.Status,
		EventType:        eventType,
		SubjectVersion:   batch.Version,
		TaskCount:        resolved.TaskCount,
		CompletedCount:   resolved.CompletedCount,
		FailedCount:      resolved.FailedCount,
		CanceledCount:    resolved.CanceledCount,
		TimedOutCount:    resolved.TimedOutCount,
		ErrorClass:       firstNonEmptyString(batch.ErrorClass, resolved.ErrorClass),
		Error:            errorDetail,
	}.normalized())
}

func batchTerminalEventType(status subagentbatch.BatchStatus) string {
	switch status {
	case subagentbatch.BatchFailed:
		return runtimeevents.EventSubagentBatchFailed
	case subagentbatch.BatchCanceled:
		return runtimeevents.EventSubagentBatchCanceled
	case subagentbatch.BatchTimedOut:
		return runtimeevents.EventSubagentBatchTimedOut
	case subagentbatch.BatchOrphaned:
		return runtimeevents.EventSubagentBatchOrphaned
	default:
		return "subagent.batch.completed"
	}
}

func batchTerminalDeliveryKey(parentSessionID, batchID string, status subagentbatch.BatchStatus) string {
	raw := strings.Join([]string{
		strings.TrimSpace(parentSessionID),
		strings.TrimSpace(batchID),
		strings.TrimSpace(string(status)),
	}, "\x00")
	sum := sha256.Sum256([]byte(raw))
	return fmt.Sprintf("subagent_batch_terminal_%x", sum[:16])
}

func (c *SubagentBatchCoordinator) deliverTerminalOnce(ctx context.Context, batch *subagentbatch.SubagentBatch, eventType, deliveryKey string, payload map[string]interface{}) BatchTerminalDelivery {
	failed := func(err error) BatchTerminalDelivery {
		return BatchTerminalDelivery{Status: BatchTerminalDeliveryFailed, DeliveryKey: deliveryKey, Err: err}
	}
	if c == nil {
		return failed(fmt.Errorf("subagent batch coordinator is not configured"))
	}
	c.attachSynthesisPacket(ctx, batch, payload)
	c.terminalMu.Lock()
	defer c.terminalMu.Unlock()
	if c.terminalDelivered == nil {
		c.terminalDelivered = make(map[string]struct{})
	}
	if _, ok := c.terminalDelivered[deliveryKey]; ok {
		return BatchTerminalDelivery{Status: BatchTerminalDeliveryPersisted, DeliveryKey: deliveryKey, AlreadyDelivered: true}
	}
	if c.sink == nil {
		return failed(fmt.Errorf("subagent batch terminal sink is not configured"))
	}
	if batch == nil || !batch.Status.Terminal() {
		return failed(fmt.Errorf("subagent batch terminal state was not persisted before delivery"))
	}
	deliveryCtx := ctx
	if deliveryCtx == nil {
		deliveryCtx = context.Background()
	}
	timeout := c.deliveryTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	deliveryCtx, cancel := context.WithTimeout(deliveryCtx, timeout)
	defer cancel()
	attempts := c.deliveryAttempts
	if attempts <= 0 {
		attempts = defaultTerminalDeliveryAttempts
	}
	retryBase := c.deliveryRetryBase
	if retryBase <= 0 {
		retryBase = defaultTerminalDeliveryRetryDelay
	}
	// Bounded retry: a transient mailbox lock/IO hiccup must not drop the only
	// durable "batch finished" notification. The in-memory duplicate marker is
	// only set on success, so a failed sequence stays recoverable through the
	// startup replay as before. The terminal lock is held across the retries
	// (bounded by deliveryTimeout); this keeps the duplicate check atomic.
	var delivery BatchTerminalDelivery
	for attempt := 1; attempt <= attempts; attempt++ {
		if attempt > 1 {
			delay := retryBase * time.Duration(1<<uint(attempt-2))
			select {
			case <-deliveryCtx.Done():
				return BatchTerminalDelivery{
					Status:      BatchTerminalDeliveryFailed,
					DeliveryKey: deliveryKey,
					Attempts:    attempt - 1,
					Err:         fmt.Errorf("terminal delivery retry canceled after %d attempt(s): %w", attempt-1, deliveryCtx.Err()),
				}
			case <-time.After(delay):
			}
		}
		delivery = c.sink(deliveryCtx, BatchTerminalNotification{
			Batch:       *batch,
			EventType:   eventType,
			DeliveryKey: deliveryKey,
			Payload:     cloneBatchPayload(payload),
		})
		delivery.Attempts = attempt
		if strings.TrimSpace(delivery.DeliveryKey) == "" {
			delivery.DeliveryKey = deliveryKey
		}
		if delivery.Err == nil && (delivery.Status == BatchTerminalDeliveryPersisted || delivery.Status == BatchTerminalDeliveryFallback) {
			c.terminalDelivered[deliveryKey] = struct{}{}
			return delivery
		}
		if delivery.Err == nil {
			// An invalid status is a wiring error, not a transient failure:
			// retrying would hide it.
			status := delivery.Status
			delivery.Status = BatchTerminalDeliveryFailed
			delivery.Err = fmt.Errorf("subagent batch terminal sink returned invalid delivery status %q", status)
			return delivery
		}
		delivery.Status = BatchTerminalDeliveryFailed
	}
	return delivery
}

// attachSynthesisPacket adds the compact child-result packet to a terminal
// payload. It is best-effort: a missing/unreadable task ledger leaves the
// original payload untouched rather than failing terminal delivery.
func (c *SubagentBatchCoordinator) attachSynthesisPacket(ctx context.Context, batch *subagentbatch.SubagentBatch, payload map[string]interface{}) {
	if c == nil || batch == nil || payload == nil {
		return
	}
	if _, exists := payload["synthesis_packet"]; exists {
		return
	}
	packet := c.buildSynthesisPacket(ctx, batch)
	if packet == nil {
		return
	}
	payload["synthesis_packet"] = packet
	payload["next_action"] = toolbroker.ContinueParentWorkNextAction
}

func (c *SubagentBatchCoordinator) buildSynthesisPacket(ctx context.Context, batch *subagentbatch.SubagentBatch) *toolbroker.SynthesisPacket {
	if c == nil {
		return nil
	}
	return BuildBatchSynthesisPacket(ctx, c.store, batch)
}

// BuildBatchSynthesisPacket is the host-independent packet builder shared by
// the coordinator's terminal delivery and headless timeout finalization. It
// reads the durable task ledger so it remains usable after the worker context
// was canceled.
func BuildBatchSynthesisPacket(ctx context.Context, store subagentbatch.BatchStore, batch *subagentbatch.SubagentBatch) *toolbroker.SynthesisPacket {
	if store == nil || batch == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	} else {
		// The worker context may already be canceled when the terminal event is
		// delivered. The task ledger is the authoritative result source and must
		// still be readable for the synthesis packet.
		ctx = agentWithoutCancel(ctx)
	}
	records, err := store.ListTasks(ctx, batch.BatchID)
	if err != nil || len(records) == 0 {
		return nil
	}
	sort.SliceStable(records, func(i, j int) bool {
		left, right := records[i].FinishedAt, records[j].FinishedAt
		if left == nil {
			return false
		}
		if right == nil {
			return true
		}
		return left.Before(*right)
	})
	packet := &toolbroker.SynthesisPacket{
		BatchID:    strings.TrimSpace(batch.BatchID),
		Status:     string(batch.Status),
		TaskCount:  len(records),
		NextAction: toolbroker.ContinueParentWorkNextAction,
	}
	if !batch.CreatedAt.IsZero() && batch.FinishedAt != nil && !batch.FinishedAt.IsZero() {
		packet.ElapsedMs = batch.FinishedAt.Sub(batch.CreatedAt).Milliseconds()
	}
	for _, record := range records {
		child := toolbroker.SynthesisChildResult{
			TaskID:      strings.TrimSpace(record.TaskID),
			SessionID:   strings.TrimSpace(record.ChildSessionID),
			Status:      string(record.Status),
			ArtifactRef: strings.TrimSpace(record.ArtifactRef),
			Error:       strings.TrimSpace(record.ErrorCode),
		}
		if record.StartedAt != nil && record.FinishedAt != nil {
			child.DurationMs = record.FinishedAt.Sub(*record.StartedAt).Milliseconds()
		}
		if len(record.ResultSummary) > 0 {
			var result subagentbatch.TaskResult
			if json.Unmarshal(record.ResultSummary, &result) == nil {
				child.Summary = strings.TrimSpace(result.Summary)
				if strings.TrimSpace(result.Error) != "" {
					child.Error = strings.TrimSpace(result.Error)
				}
				if strings.TrimSpace(result.ArtifactRef) != "" {
					child.ArtifactRef = strings.TrimSpace(result.ArtifactRef)
				}
				if len(result.RouteWarnings) > 0 {
					child.RouteWarnings = append([]string(nil), result.RouteWarnings...)
				}
			}
		}
		if len(record.Spec) > 0 {
			var spec subagentbatch.TaskSpec
			if json.Unmarshal(record.Spec, &spec) == nil {
				if len(spec.RouteWarnings) > 0 {
					child.RouteWarnings = append([]string(nil), spec.RouteWarnings...)
				}
			}
		}
		if len(packet.Children) < toolbroker.SynthesisChildLimit {
			packet.Children = append(packet.Children, child)
		} else {
			packet.Truncated = true
		}
		switch record.Status {
		case subagentbatch.TaskSucceeded:
			packet.CompletedCount++
			packet.CompletionOrder = append(packet.CompletionOrder, child.TaskID)
		case subagentbatch.TaskFailed, subagentbatch.TaskFailedWithResult:
			packet.FailedCount++
			packet.CompletionOrder = append(packet.CompletionOrder, child.TaskID)
		case subagentbatch.TaskCanceled:
			packet.CanceledCount++
			packet.CompletionOrder = append(packet.CompletionOrder, child.TaskID)
		case subagentbatch.TaskTimedOut:
			packet.TimedOutCount++
			packet.CompletionOrder = append(packet.CompletionOrder, child.TaskID)
		}
	}
	return packet
}

// recordTerminalDelivery annotates the terminal event payload with the durable
// delivery outcome and emits the companion delivery-failed alert. It must be
// called without terminalMu held: the alert travels through the same display
// emitter as the terminal event, and calling host code while holding the
// delivery lock would invite a lock-order inversion.
func (c *SubagentBatchCoordinator) recordTerminalDelivery(batchID, eventType, deliveryKey string, delivery BatchTerminalDelivery, payload map[string]interface{}) {
	if c == nil {
		return
	}
	if payload != nil {
		if key := strings.TrimSpace(delivery.DeliveryKey); key != "" {
			payload["delivery_key"] = key
		}
		payload["mailbox_delivery_status"] = string(delivery.Status)
		if delivery.Err != nil {
			payload["mailbox_delivery_error"] = delivery.Err.Error()
		}
		if delivery.Attempts > 0 {
			payload["mailbox_delivery_attempts"] = delivery.Attempts
		}
	}
	if delivery.AlreadyDelivered || delivery.Status != BatchTerminalDeliveryFailed {
		return
	}
	alert := map[string]interface{}{
		"batch_id":                  batchID,
		"terminal_event_type":       eventType,
		"delivery_key":              firstNonEmptyString(strings.TrimSpace(delivery.DeliveryKey), deliveryKey),
		"mailbox_delivery_status":   string(delivery.Status),
		"mailbox_delivery_attempts": delivery.Attempts,
		"display_mirror":            true,
		"mirror_source":             "subagent_batch_terminal_delivery",
	}
	if delivery.Err != nil {
		alert["mailbox_delivery_error"] = delivery.Err.Error()
	}
	c.emit(runtimeevents.EventSubagentBatchDeliveryFailed, alert)
}

func cloneBatchPayload(payload map[string]interface{}) map[string]interface{} {
	cloned := make(map[string]interface{}, len(payload))
	for key, value := range payload {
		cloned[key] = value
	}
	return cloned
}

func (c *SubagentBatchCoordinator) emit(eventType string, payload map[string]interface{}) {
	if c == nil {
		return
	}
	c.emitterMu.RLock()
	emitter := c.emitter
	c.emitterMu.RUnlock()
	if emitter != nil {
		emitter(eventType, payload)
	}
}

func (c *SubagentBatchCoordinator) forgetCancel(batchID string) {
	c.mu.Lock()
	delete(c.cancels, batchID)
	delete(c.owned, batchID)
	c.mu.Unlock()
}

// --- helpers ------------------------------------------------------------

// subagentResultForStore is the host-side bridge between a scheduler report
// and a durable TaskResult capsule.
type subagentResultForStore struct {
	TaskID    string
	Role      string
	SessionID string
	// UsageTotal is the child's token total (usageTotal convention: TotalTokens,
	// nil usage contributes 0). It travels into TaskResult.UsageTotal so
	// read_agent_result/include_results can report a real total.
	UsageTotal    int
	Success       bool
	Summary       string
	Findings      []string
	Patches       []subagentbatch.PatchSpec
	Error         string
	ArtifactRef   string
	RouteWarnings []string
}

func taskToBatchSpec(t SubagentTask, taskID string) subagentbatch.TaskSpec {
	patches := make([]subagentbatch.PatchSpec, 0, len(t.PatchContext))
	for _, p := range t.PatchContext {
		patches = append(patches, subagentbatch.PatchSpec{
			Path:               p.Path,
			Diff:               p.Diff,
			Summary:            p.Summary,
			ApplyStatus:        p.ApplyStatus,
			AppliedBy:          p.AppliedBy,
			VerificationStatus: p.VerificationStatus,
			VerifiedBy:         p.VerifiedBy,
			ArtifactRefs:       p.ArtifactRefs,
		})
	}
	return subagentbatch.TaskSpec{
		ID:                    taskID,
		Role:                  t.Role,
		TaskType:              t.TaskType,
		TaskSubject:           t.TaskSubject,
		Goal:                  t.Goal,
		Difficulty:            t.Difficulty,
		DifficultyRationale:   t.DifficultyRationale,
		Provider:              t.Provider,
		Model:                 t.Model,
		ReasoningEffort:       t.ReasoningEffort,
		ToolsWhitelist:        t.ToolsWhitelist,
		DependsOn:             t.DependsOn,
		Patches:               patches,
		BudgetTokens:          t.BudgetTokens,
		TimeoutSec:            t.TimeoutSec,
		ReadOnly:              t.ReadOnly,
		ShellDisabled:         t.ShellDisabled,
		CompletionRequirement: t.CompletionRequirement,
		// Context/ForkMessages 必须进 durable spec：幂等 admission replay 用
		// loadDurableTasks 从 spec 重建任务，丢弃它们会把 fork（含 last:N 窗口）
		// 静默降级为 fresh。
		Context:      t.Context,
		ForkMessages: t.ForkMessages,
		// §13.5 观察收口：任务定义面必须完整进 durable spec——replay 后约束不得
		// 静默放宽（agentdef 收窄、步数上限、写者并集）或让契约缺失（回执 schema、
		// handoff 载荷）。
		AgentType:             t.AgentType,
		MaxTurns:              t.MaxTurns,
		WritePaths:            append([]string(nil), t.WritePaths...),
		ReadOnlySource:        t.ReadOnlySource,
		ReadOnlyFilteredTools: append([]string(nil), t.ReadOnlyFilteredTools...),
		ShellFilteredTools:    append([]string(nil), t.ShellFilteredTools...),
		ReportSchema:          cloneInterfaceMap(t.ReportSchema),
		ReportSchemaGranted:   t.ReportSchemaGranted,
		HandoffIn:             handoffToBatchSpec(t.HandoffIn),
		// 解码期路由告警（agentdef 绑定失败、被拒 fork 窗口、写者串行化提示）
		// 必须进 durable spec：spawn 期决策以它们为种子并进入父级路由回执，
		// replay 丢失会让回执/审计静默失去证据（§13.5 完整性审计收口）。
		RouteWarnings: append([]string(nil), t.RouteWarnings...),
	}
}

// handoffToBatchSpec / handoffFromBatchSpec 在 agent.Handoff 与可持久化的
// subagentbatch.HandoffSpec 之间搬运五键契约（nil 安全；切片复制避免别名）。
func handoffToBatchSpec(in *Handoff) *subagentbatch.HandoffSpec {
	if in == nil {
		return nil
	}
	return &subagentbatch.HandoffSpec{
		Status:    string(in.Status),
		Summary:   in.Summary,
		Evidence:  append([]string(nil), in.Evidence...),
		NextSteps: append([]string(nil), in.NextSteps...),
		Blocker:   in.Blocker,
	}
}

func handoffFromBatchSpec(in *subagentbatch.HandoffSpec) *Handoff {
	if in == nil {
		return nil
	}
	return &Handoff{
		Status:    HandoffStatus(in.Status),
		Summary:   in.Summary,
		Evidence:  append([]string(nil), in.Evidence...),
		NextSteps: append([]string(nil), in.NextSteps...),
		Blocker:   in.Blocker,
	}
}

func subagentTaskFromBatchSpec(record subagentbatch.SubagentTaskRecord, spec subagentbatch.TaskSpec) SubagentTask {
	taskID := strings.TrimSpace(record.TaskID)
	if taskID == "" {
		taskID = strings.TrimSpace(spec.ID)
	}
	patches := make([]FilePatch, 0, len(spec.Patches))
	for _, patch := range spec.Patches {
		patches = append(patches, FilePatch{
			Path:               patch.Path,
			Diff:               patch.Diff,
			Summary:            patch.Summary,
			ApplyStatus:        patch.ApplyStatus,
			AppliedBy:          patch.AppliedBy,
			VerificationStatus: patch.VerificationStatus,
			VerifiedBy:         patch.VerifiedBy,
			ArtifactRefs:       patch.ArtifactRefs,
		})
	}
	return SubagentTask{
		ID:                    taskID,
		ChildSessionID:        strings.TrimSpace(record.ChildSessionID),
		Role:                  spec.Role,
		TaskType:              spec.TaskType,
		TaskSubject:           spec.TaskSubject,
		Goal:                  spec.Goal,
		Difficulty:            spec.Difficulty,
		DifficultyRationale:   spec.DifficultyRationale,
		Provider:              spec.Provider,
		Model:                 spec.Model,
		ReasoningEffort:       spec.ReasoningEffort,
		ToolsWhitelist:        append([]string(nil), spec.ToolsWhitelist...),
		DependsOn:             append([]string(nil), spec.DependsOn...),
		PatchContext:          patches,
		BudgetTokens:          spec.BudgetTokens,
		TimeoutSec:            spec.TimeoutSec,
		ReadOnly:              spec.ReadOnly,
		ShellDisabled:         spec.ShellDisabled,
		CompletionRequirement: spec.CompletionRequirement,
		Context:               spec.Context,
		ForkMessages:          spec.ForkMessages,
		AgentType:             spec.AgentType,
		MaxTurns:              spec.MaxTurns,
		WritePaths:            append([]string(nil), spec.WritePaths...),
		ReadOnlySource:        spec.ReadOnlySource,
		ReadOnlyFilteredTools: append([]string(nil), spec.ReadOnlyFilteredTools...),
		ShellFilteredTools:    append([]string(nil), spec.ShellFilteredTools...),
		ReportSchema:          cloneInterfaceMap(spec.ReportSchema),
		ReportSchemaGranted:   spec.ReportSchemaGranted,
		HandoffIn:             handoffFromBatchSpec(spec.HandoffIn),
		RouteWarnings:         append([]string(nil), spec.RouteWarnings...),
	}
}

func firstDependency(deps []string) string {
	if len(deps) == 0 {
		return ""
	}
	return deps[0]
}

func batchFilePatchesToSpec(patches []FilePatch) []subagentbatch.PatchSpec {
	out := make([]subagentbatch.PatchSpec, 0, len(patches))
	for _, p := range patches {
		out = append(out, subagentbatch.PatchSpec{
			Path:               p.Path,
			Diff:               p.Diff,
			Summary:            p.Summary,
			ApplyStatus:        p.ApplyStatus,
			AppliedBy:          p.AppliedBy,
			VerificationStatus: p.VerificationStatus,
			VerifiedBy:         p.VerifiedBy,
			ArtifactRefs:       p.ArtifactRefs,
		})
	}
	return out
}

func compactTaskError(taskID, message string) string {
	message = strings.TrimSpace(message)
	if message == "" {
		return taskID + ": error"
	}
	if len(message) > 240 {
		message = message[:240] + "..."
	}
	return taskID + ": " + message
}

func compactStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func elapsedMillis(start time.Time, end time.Time) int64 {
	if start.IsZero() {
		return 0
	}
	d := end.Sub(start)
	if d < 0 {
		d = 0
	}
	return d.Milliseconds()
}
