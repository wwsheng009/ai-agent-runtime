package team

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
)

// Orchestrator coordinates ready task claims and release lifecycle.
type Orchestrator struct {
	Store        Store
	Claims       *PathClaimManager
	Scheduler    Scheduler
	Runner       *WorkerRunner
	Dispatcher   MailboxDispatcher
	LeaseManager *LeaseManager
	LeadPlanner  *LeadPlanner
	Mailbox      *MailboxService
	Events       *TeamEventBus
	// TerminalReporter receives the Team-level terminal outcome. Hosts wire
	// it to the parent mailbox; it must be idempotent.
	TerminalReporter       TerminalRunReportFunc
	MailboxWake            agentcontrol.MailboxWakeSource
	TaskWake               agentcontrol.TaskWakeSource
	LeaseDuration          time.Duration
	TickInterval           time.Duration
	Clock                  func() time.Time
	ExpertConcurrencyLimit int
	// OwnerID is this instance's durable orchestrator owner identity. When
	// empty, a random identity is minted per RunWithWake call.
	OwnerID string
	// OwnerInstance is an optional process/instance label recorded in the
	// owner lease for diagnostics.
	OwnerInstance string
	// OwnerLeaseTTL is the team owner lease duration. Defaults to
	// DefaultOrchestratorLeaseTTL.
	OwnerLeaseTTL time.Duration

	// Only the loop-local copy in runWithWake holds a live owner lease.
	ownerID    string
	ownerToken string
}

// NewOrchestrator builds a team orchestrator with defaults.
func NewOrchestrator(store Store, claims *PathClaimManager, scheduler Scheduler) *Orchestrator {
	return &Orchestrator{
		Store:         store,
		Claims:        claims,
		Scheduler:     scheduler,
		LeaseDuration: 10 * time.Minute,
		TickInterval:  1 * time.Second,
		Clock:         time.Now,
	}
}

// Run starts the orchestrator loop for a team.
func (o *Orchestrator) Run(ctx context.Context, teamID string) error {
	return o.RunWithWake(ctx, teamID, nil)
}

// RunWithWake starts the orchestrator loop for a team and accepts an optional
// wake channel for event-driven checks between fallback ticks.
func (o *Orchestrator) RunWithWake(ctx context.Context, teamID string, wake <-chan struct{}) error {
	if o == nil || o.Store == nil {
		return fmt.Errorf("orchestrator store is not configured")
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return fmt.Errorf("team id is required")
	}
	return o.runWithWake(ctx, teamID, wake)
}

// Use a value receiver deliberately: a host can start multiple loops from the
// same configuration. Each loop and its assignments must keep their own token.
func (o Orchestrator) runWithWake(ctx context.Context, teamID string, wake <-chan struct{}) error {
	interval := o.TickInterval
	if interval <= 0 {
		interval = 1 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	leaseTTL := o.OwnerLeaseTTL
	if leaseTTL <= 0 {
		leaseTTL = DefaultOrchestratorLeaseTTL
	}
	ownerID := strings.TrimSpace(o.OwnerID)
	if ownerID == "" {
		ownerID = uuid.NewString()
	}
	lease, acquired, err := o.Store.AcquireOrchestratorLease(ctx, OrchestratorLease{
		TeamID:        teamID,
		OwnerID:       ownerID,
		OwnerInstance: o.OwnerInstance,
	}, leaseTTL)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if !acquired || lease == nil {
		return ErrOrchestratorLeaseHeld
	}
	o.ownerID = ownerID
	o.ownerToken = lease.FencingToken
	renewInterval := leaseTTL / 3
	if renewInterval <= 0 {
		renewInterval = time.Second
	}
	nextRenewAt := o.clockNow().Add(renewInterval)
	defer func() {
		if o.ownerToken != "" {
			_ = o.Store.ReleaseOrchestratorLease(context.Background(), teamID, ownerID, o.ownerToken)
		}
	}()

	if err := o.Store.RecoverRunWorkers(ctx, *lease); err != nil {
		return fmt.Errorf("recover Run workers: %w", err)
	}

	var (
		mailboxWake     <-chan agentcontrol.MailboxWakeEvent
		unwatchMailbox  func()
		lastMailboxSeq  int64
		taskWake        <-chan agentcontrol.TaskWakeEvent
		unwatchTaskWake func()
		lastTaskWakeSeq int64
	)
	mailboxWakeSource := o.agentControlMailboxWakeSource()
	mailboxWake, unwatchMailbox = mailboxWakeSource.WatchAgentControlMailboxWake(ctx, agentcontrol.MailboxWakeFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		TeamID:   teamID,
	})
	defer unwatchMailbox()
	taskWakeRegistry := o.agentControlTaskWakeSource()
	taskWake, unwatchTaskWake = taskWakeRegistry.WatchAgentControlTaskWake(ctx, agentcontrol.TaskWakeFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		TeamID:   teamID,
	})
	defer unwatchTaskWake()
	initialSeq, err := o.lastAgentControlMailboxWakeSeq(ctx, teamID)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !IsSQLiteLockError(err) {
			return err
		}
	} else {
		lastMailboxSeq = initialSeq
	}
	initialTaskSeq, err := o.lastAgentControlTaskWakeSeq(ctx, teamID)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !IsSQLiteLockError(err) {
			return err
		}
	} else {
		lastTaskWakeSeq = initialTaskSeq
	}

	for {
		now := o.clockNow()
		if now.After(nextRenewAt) {
			renewed, err := o.Store.RenewOrchestratorLease(ctx, teamID, ownerID, o.ownerToken, leaseTTL)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if !IsSQLiteLockError(err) {
					return err
				}
			} else if !renewed {
				return ErrOrchestratorLeaseLost
			} else {
				nextRenewAt = o.clockNow().Add(renewInterval)
			}
		}
		locked := false
		team, err := o.Store.GetRun(ctx, teamID)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !IsSQLiteLockError(err) {
				return err
			}
			locked = true
		} else if team == nil || team.Status != RunStatusActive {
			return nil
		} else if err := o.tick(ctx, teamID); err != nil {
			if errors.Is(err, agentcontrol.ErrOrchestratorOwnerMismatch) {
				// A newer owner holds the lease: stop scheduling entirely.
				return ErrOrchestratorLeaseLost
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !IsSQLiteLockError(err) {
				return err
			}
			locked = true
		} else if o.ownerToken != "" {
			if err := o.Store.MarkOrchestratorTickSuccess(ctx, teamID, o.ownerToken); err != nil {
				if errors.Is(err, ErrOrchestratorLeaseLost) {
					return ErrOrchestratorLeaseLost
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if !IsSQLiteLockError(err) {
					return err
				}
				locked = true
			}
		}
		if locked {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(25 * time.Millisecond):
				continue
			}
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		case <-wake:
		case <-mailboxWake:
			nextSeq, err := o.lastAgentControlMailboxWakeSeq(ctx, teamID)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if !IsSQLiteLockError(err) {
					return err
				}
				continue
			}
			if nextSeq <= lastMailboxSeq {
				continue
			}
			lastMailboxSeq = nextSeq
		case <-taskWake:
			nextSeq, err := o.lastAgentControlTaskWakeSeq(ctx, teamID)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if !IsSQLiteLockError(err) {
					return err
				}
				continue
			}
			if nextSeq <= lastTaskWakeSeq {
				continue
			}
			lastTaskWakeSeq = nextSeq
		}
	}
}

func (o *Orchestrator) lastMailboxSeq(ctx context.Context, teamID string) (int64, error) {
	if o == nil || o.Store == nil {
		return 0, nil
	}
	if store, ok := o.Store.(MailSequenceStore); ok {
		return store.LastMailSeq(ctx, teamID)
	}
	messages, err := o.Store.ListMail(ctx, MailFilter{
		TeamID:   teamID,
		AfterSeq: 0,
		Limit:    1,
	})
	if err != nil {
		return 0, err
	}
	if len(messages) == 0 {
		return 0, nil
	}
	return messages[0].Seq, nil
}

func (o *Orchestrator) lastAgentControlMailboxWakeSeq(ctx context.Context, teamID string) (int64, error) {
	if o == nil || o.Store == nil {
		return 0, nil
	}
	return o.agentControlMailboxWakeSource().LastAgentControlMailboxWakeSeq(ctx, agentcontrol.MailboxWakeFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		TeamID:   teamID,
	})
}

func (o *Orchestrator) lastAgentControlTaskWakeSeq(ctx context.Context, teamID string) (int64, error) {
	if o == nil || o.Store == nil {
		return 0, nil
	}
	return o.agentControlTaskWakeSource().LastAgentControlTaskWakeSeq(ctx, agentcontrol.TaskWakeFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		TeamID:   teamID,
	})
}

func (o *Orchestrator) clockNow() time.Time {
	if o != nil && o.Clock != nil {
		return o.Clock().UTC()
	}
	return time.Now().UTC()
}

func (o *Orchestrator) agentControlTaskWakeSource() agentcontrol.TaskWakeSource {
	if o != nil && o.TaskWake != nil {
		return o.TaskWake
	}
	if o == nil {
		return NewAgentControlTaskRegistry(nil)
	}
	return NewAgentControlTaskRegistry(o.Store)
}

func (o *Orchestrator) agentControlMailboxWakeSource() agentcontrol.MailboxWakeSource {
	if o != nil && o.MailboxWake != nil {
		return o.MailboxWake
	}
	if o == nil {
		return NewAgentControlMailboxWake(nil)
	}
	return NewAgentControlMailboxWake(o.Store)
}

func (o *Orchestrator) markAgentControlTasksReady(ctx context.Context, teamID string) (int64, error) {
	if o == nil || o.Store == nil {
		return 0, fmt.Errorf("orchestrator store is not configured")
	}
	return NewAgentControlTaskRegistry(o.Store).MarkAgentControlTasksReady(ctx, agentcontrol.TaskReadyRequest{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		TeamID:   teamID,
	})
}

// ClaimReadyTasks assigns and claims ready tasks, returning accepted assignments.
func (o *Orchestrator) ClaimReadyTasks(ctx context.Context, teamID string, limit int) ([]Assignment, error) {
	if o == nil || o.Store == nil {
		return nil, fmt.Errorf("orchestrator store is not configured")
	}
	if teamID == "" {
		return nil, fmt.Errorf("team id is required")
	}
	teamRecord, err := o.Store.GetRun(ctx, teamID)
	if err != nil {
		return nil, err
	}
	if teamRecord == nil {
		return nil, fmt.Errorf("team not found: %s", teamID)
	}
	// ClaimReadyTasks is also exposed through a Runtime API endpoint, so it
	// must enforce the lifecycle state itself rather than relying on Run's
	// polling loop to call it only for active Teams.
	if teamRecord.Status != RunStatusActive {
		return nil, nil
	}
	_, _ = o.markAgentControlTasksReady(ctx, teamID)

	readyTasks, err := o.Store.ListTasks(ctx, TaskFilter{
		TeamID: teamID,
		Status: []TaskStatus{TaskStatusReady},
		Limit:  limit,
	})
	if err != nil {
		return nil, err
	}
	if len(readyTasks) == 0 {
		return nil, nil
	}

	teammates, err := o.Store.ListRunWorkers(ctx, teamID)
	if err != nil {
		return nil, err
	}
	teammatesByID := make(map[string]RunWorker, len(teammates))
	busySessions := make(map[string]struct{}, len(teammates))
	for _, mate := range teammates {
		teammatesByID[strings.TrimSpace(mate.ID)] = mate
		sessionKey := strings.ToLower(strings.TrimSpace(mate.SessionID))
		if sessionKey != "" && mate.State == RunWorkerStateBusy {
			busySessions[sessionKey] = struct{}{}
		}
	}
	// Prefer an idle alias that owns ready pinned work. Otherwise, choosing
	// the first teammate for a shared session could strand tasks pinned to a
	// later teammate indefinitely.
	pinnedSessionAssignees := make(map[string]string)
	for _, task := range readyTasks {
		assignee := taskAssigneeID(task)
		if assignee == "" {
			continue
		}
		mate, ok := teammatesByID[assignee]
		if !ok || mate.State != RunWorkerStateIdle {
			continue
		}
		sessionKey := strings.ToLower(strings.TrimSpace(mate.SessionID))
		if sessionKey == "" {
			continue
		}
		if _, busy := busySessions[sessionKey]; busy {
			continue
		}
		if _, exists := pinnedSessionAssignees[sessionKey]; !exists {
			pinnedSessionAssignees[sessionKey] = assignee
		}
	}
	idle := make([]RunWorker, 0, len(teammates))
	seenSessions := make(map[string]struct{}, len(teammates))
	activeCount := 0
	for _, mate := range teammates {
		// A roster entry is not runnable merely because its persisted state is
		// idle. Without a bound session the runner cannot execute the claim and
		// would turn otherwise valid queued work into a failed attempt.
		sessionKey := strings.ToLower(strings.TrimSpace(mate.SessionID))
		if mate.State == RunWorkerStateIdle && sessionKey != "" {
			if _, busy := busySessions[sessionKey]; busy {
				continue
			}
			if pinned, exists := pinnedSessionAssignees[sessionKey]; exists && pinned != strings.TrimSpace(mate.ID) {
				continue
			}
			if _, duplicate := seenSessions[sessionKey]; duplicate {
				continue
			}
			seenSessions[sessionKey] = struct{}{}
			idle = append(idle, mate)
			continue
		}
		if mate.State == RunWorkerStateBusy || mate.State == RunWorkerStateBlocked {
			activeCount++
		}
	}
	if len(idle) == 0 {
		return nil, nil
	}

	maxConcurrency := teamRecord.MaxConcurrency
	if maxConcurrency <= 0 {
		// Legacy rows written before max_concurrency existed only carried the
		// shared teammate/concurrency bound.
		maxConcurrency = teamRecord.MaxTeammates
	}
	maxWriters := teamRecord.MaxWriters
	// maxConcurrency caps how many teammates may work at the same time; it must not
	// decide which roster entries are eligible. Truncating the idle list by roster
	// order dropped teammates that own a ready pinned task and stranded that task.
	claimSlots := -1
	if maxConcurrency > 0 {
		available := maxConcurrency - activeCount
		if available <= 0 {
			return nil, nil
		}
		claimSlots = available
	}

	writerSlots := -1
	if maxWriters > 0 {
		running, err := o.Store.ListTasks(ctx, TaskFilter{
			TeamID: teamID,
			Status: []TaskStatus{TaskStatusRunning},
		})
		if err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		inUse := 0
		for _, task := range running {
			if len(task.WritePaths) == 0 {
				continue
			}
			if task.LeaseUntil != nil && task.LeaseUntil.Before(now) {
				continue
			}
			inUse++
		}
		writerSlots = maxWriters - inUse
		if writerSlots < 0 {
			writerSlots = 0
		}
	}
	expertSlots := -1
	if o.ExpertConcurrencyLimit > 0 {
		running, err := o.Store.ListTasks(ctx, TaskFilter{
			TeamID: teamID,
			Status: []TaskStatus{TaskStatusRunning},
		})
		if err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		inUse := 0
		for _, task := range running {
			if !isExpertTask(task) {
				continue
			}
			if task.LeaseUntil != nil && task.LeaseUntil.Before(now) {
				continue
			}
			inUse++
		}
		expertSlots = o.ExpertConcurrencyLimit - inUse
		if expertSlots < 0 {
			expertSlots = 0
		}
	}

	scheduler := o.Scheduler
	if scheduler == nil {
		scheduler = &RoundRobinScheduler{}
	}

	leaseDuration := o.LeaseDuration
	if leaseDuration <= 0 {
		leaseDuration = 10 * time.Minute
	}

	idleByID := make(map[string]RunWorker, len(idle))
	for _, mate := range idle {
		idleByID[mate.ID] = mate
	}

	assignments := make([]Assignment, 0, len(readyTasks))
	assignedTeammates := make(map[string]bool)
	taskClaimWriter := NewAgentControlTaskRegistry(o.Store)

	pinned := make([]Task, 0)
	unassigned := make([]Task, 0)
	for _, task := range readyTasks {
		if task.Assignee != nil && strings.TrimSpace(*task.Assignee) != "" {
			pinned = append(pinned, task)
		} else {
			unassigned = append(unassigned, task)
		}
	}

	canAssignWriter := func(task Task) bool {
		if writerSlots < 0 {
			return true
		}
		if len(task.WritePaths) == 0 {
			return true
		}
		return writerSlots > 0
	}
	canAssignExpert := func(task Task) bool {
		if expertSlots < 0 {
			return true
		}
		if !isExpertTask(task) {
			return true
		}
		return expertSlots > 0
	}

	claimAssignment := func(task Task, mate RunWorker) (bool, error) {
		leaseUntil := time.Now().UTC().Add(leaseDuration)
		claimRequest := agentcontrol.TaskClaimRequest{
			ID:              task.ID,
			Workflow:        agentcontrol.WorkflowSpawnTeam,
			TeamID:          task.TeamID,
			Assignee:        mate.ID,
			LeaseUntil:      leaseUntil,
			ExpectedVersion: task.Version,
			OwnerID:         o.ownerID,
			OwnerToken:      o.ownerToken,
		}
		if o.Claims != nil {
			claimRequest.UsePathClaims = true
			claimRequest.WorkspaceRoot = o.Claims.root
			claimRequest.ReadPaths = task.ReadPaths
			claimRequest.WritePaths = task.WritePaths
		}
		record, claimed, err := taskClaimWriter.ClaimAgentControlTask(ctx, claimRequest)
		if err != nil {
			return false, err
		}
		if !claimed {
			return false, nil
		}
		if record != nil {
			task.Attempt = record.Attempt
			task.FencingToken = record.FencingToken
		}
		if !claimRequest.UsePathClaims {
			_ = o.Store.UpdateRunWorkerState(ctx, mate.ID, RunWorkerStateBusy)
		}
		assignments = append(assignments, Assignment{Task: task, Worker: mate})
		assignedTeammates[mate.ID] = true
		if writerSlots > 0 && len(task.WritePaths) > 0 {
			writerSlots--
		}
		if expertSlots > 0 && isExpertTask(task) {
			expertSlots--
		}
		return true, nil
	}

	for _, task := range pinned {
		if limit > 0 && len(assignments) >= limit {
			break
		}
		if claimSlots >= 0 && len(assignments) >= claimSlots {
			break
		}
		assignee := strings.TrimSpace(*task.Assignee)
		if assignee == "" {
			continue
		}
		mate, ok := idleByID[assignee]
		if !ok || assignedTeammates[assignee] {
			continue
		}
		if !canAssignWriter(task) {
			continue
		}
		if !canAssignExpert(task) {
			continue
		}
		if _, err := claimAssignment(task, mate); err != nil {
			return nil, err
		}
	}

	available := make([]RunWorker, 0, len(idle))
	for _, mate := range idle {
		if !assignedTeammates[mate.ID] {
			available = append(available, mate)
		}
	}
	if len(available) == 0 || len(unassigned) == 0 {
		return assignments, nil
	}

	remainingLimit := len(unassigned)
	if limit > 0 {
		remainingLimit = limit - len(assignments)
		if remainingLimit <= 0 {
			return assignments, nil
		}
	}
	if remainingLimit < len(unassigned) {
		unassigned = unassigned[:remainingLimit]
	}
	if len(unassigned) > len(available) {
		unassigned = unassigned[:len(available)]
	}

	proposed := scheduler.Select(available, unassigned)
	if len(proposed) == 0 {
		return assignments, nil
	}
	for _, assignment := range proposed {
		if limit > 0 && len(assignments) >= limit {
			break
		}
		if claimSlots >= 0 && len(assignments) >= claimSlots {
			break
		}
		if assignedTeammates[assignment.Worker.ID] {
			continue
		}
		if !canAssignWriter(assignment.Task) {
			continue
		}
		if !canAssignExpert(assignment.Task) {
			continue
		}
		if _, err := claimAssignment(assignment.Task, assignment.Worker); err != nil {
			return nil, err
		}
	}

	return assignments, nil
}

func isExpertTask(task Task) bool {
	difficulty, ok := NormalizeTaskDifficulty(task.Difficulty)
	return ok && difficulty == TaskDifficultyExpert
}

func (o *Orchestrator) tick(ctx context.Context, teamID string) error {
	if o.LeaseManager != nil {
		if _, err := o.LeaseManager.ReclaimExpired(ctx, teamID); err != nil {
			return err
		}
	}
	budgetExhausted, err := o.enforceBudgetBeforeScheduling(ctx, teamID)
	if err != nil {
		return err
	}
	if budgetExhausted {
		return o.checkTerminalState(ctx, teamID)
	}
	dependencyFailures, err := ReconcileFailedTaskDependencies(ctx, o.Store, teamID)
	if err != nil {
		return err
	}
	publishDependencyFailureEvents(o.Events, teamID, dependencyFailures)
	_, _ = o.markAgentControlTasksReady(ctx, teamID)

	assignments, err := o.ClaimReadyTasks(ctx, teamID, 0)
	if err != nil {
		return err
	}
	if len(assignments) > 0 {
		if o.Runner != nil {
			for _, assignment := range assignments {
				go o.executeAssignment(ctx, teamID, assignment)
			}
		}
		return nil
	}
	return o.checkTerminalState(ctx, teamID)
}

func (o *Orchestrator) enforceBudgetBeforeScheduling(ctx context.Context, teamID string) (bool, error) {
	store, ok := o.Store.(TeamRunBudgetStore)
	if !ok || store == nil {
		return false, nil
	}
	status, err := store.GetTeamRunBudgetForRun(ctx, teamID)
	if err != nil {
		return false, err
	}
	if status == nil || !status.Configured || !status.Exhausted {
		return false, nil
	}
	reason := firstNonEmptyString(status.ExhaustedReason, "budget_exhausted")
	marked, err := store.MarkTeamRunBudgetExhausted(ctx, teamID, reason)
	if err != nil {
		return false, err
	}
	failed, err := store.FailUnstartedTasksForBudget(ctx, teamID, reason)
	if err != nil {
		return false, err
	}
	for _, task := range failed {
		o.publish("task.failed", teamID, map[string]interface{}{
			"task_id":        task.ID,
			"assignee":       taskAssigneeID(task),
			"summary":        task.Summary,
			"failure_reason": "budget_exhausted",
			"budget_reason":  reason,
		})
	}
	if marked || len(failed) > 0 {
		o.publish(TeamRunBudgetExhaustedEvent, teamID, budgetStatusPayload(status))
	}
	return true, nil
}

func (o *Orchestrator) recordTaskRunUsage(ctx context.Context, teamID string, assignment Assignment, result *TaskRunResult) {
	store, ok := o.Store.(TeamRunBudgetStore)
	if !ok || store == nil || result == nil {
		return
	}
	tokens, toolCalls, elapsedMS := taskRunUsageTotals(result)
	_, err := store.RecordTeamRunTaskUsage(ctx, teamID, TeamRunTaskUsageRecord{
		TaskID:    assignment.Task.ID,
		AgentID:   assignment.Worker.ID,
		Attempt:   assignment.Task.Attempt,
		Tokens:    tokens,
		ToolCalls: toolCalls,
		ElapsedMS: elapsedMS,
	})
	if err != nil {
		logger.Debug("team orchestrator: record budget usage failed",
			logger.String("team_id", teamID),
			logger.String("task_id", assignment.Task.ID),
			logger.String("error", err.Error()),
		)
	}
}

func budgetStatusPayload(status *TeamRunBudgetStatus) map[string]interface{} {
	if status == nil {
		return map[string]interface{}{"status": "budget_exhausted"}
	}
	return map[string]interface{}{
		"run_id":           status.RunID,
		"configured":       status.Configured,
		"limits":           status.Limits,
		"used":             status.Used,
		"remaining":        status.Remaining,
		"exhausted":        status.Exhausted,
		"exhausted_reason": status.ExhaustedReason,
		"exhausted_at":     status.ExhaustedAt,
	}
}

func taskRunUsageTotals(result *TaskRunResult) (int64, int64, int64) {
	if result == nil {
		return 0, 0, 0
	}
	var tokens int64
	if result.Usage != nil {
		tokens = int64(result.Usage.TotalTokens)
		if tokens <= 0 {
			tokens = int64(result.Usage.PromptTokens + result.Usage.CompletionTokens)
		}
	}
	toolCalls := int64(result.ToolCalls)
	if toolCalls < 0 {
		toolCalls = 0
	}
	elapsedMS := result.Duration.Milliseconds()
	if elapsedMS < 0 {
		elapsedMS = 0
	}
	return tokens, toolCalls, elapsedMS
}

func (o *Orchestrator) executeAssignment(ctx context.Context, teamID string, assignment Assignment) {
	if o == nil || o.Runner == nil {
		return
	}
	// Runner is host configuration shared across loops, not a place to
	// install assignment defaults concurrently.
	runner := *o.Runner
	if runner.Budget == nil {
		runner.Budget, _ = o.Store.(TeamRunBudgetReader)
	}
	runCtx := DetachedTaskExecutionContext(ctx)
	team := o.loadTeam(runCtx, teamID)
	o.publish("task.started", teamID, map[string]interface{}{
		"task_id":  assignment.Task.ID,
		"assignee": assignment.Worker.ID,
	})
	o.sendLeadProgress(runCtx, teamID, assignment, "progress", fmt.Sprintf("Started task: %s", summarizeTaskTitle(assignment.Task)), nil)
	result, err := runner.StartTask(runCtx, team, assignment.Worker, assignment.Task)
	o.recordTaskRunUsage(runCtx, teamID, assignment, result)
	if result != nil && result.OutcomeApplied {
		summary := strings.TrimSpace(firstNonEmptyString(result.Summary, summarizeRunSuccess(result), summarizeRunFailure(result, err)))
		switch result.Outcome {
		case TaskOutcomeBlocked, TaskOutcomeHandoff:
			o.setRunWorkerState(runCtx, assignment.Worker.ID, RunWorkerStateBlocked)
			payload := map[string]interface{}{
				"task_id":    assignment.Task.ID,
				"assignee":   assignment.Worker.ID,
				"summary":    summary,
				"trace_id":   resultTraceID(result),
				"handoff_to": result.HandoffTo,
			}
			appendTaskDispatchRoutePayload(payload, result.Route)
			o.publish("task.blocked", teamID, payload)
			return
		case TaskOutcomeFailed:
			o.setRunWorkerState(runCtx, assignment.Worker.ID, RunWorkerStateIdle)
			o.sendLeadProgress(runCtx, teamID, assignment, "failed", summary, result.Route)
			if termErr := o.checkTerminalState(context.Background(), teamID); termErr != nil {
				logger.Debug("team orchestrator: terminal check failed",
					logger.String("team_id", teamID),
					logger.String("task_id", assignment.Task.ID),
					logger.String("error", termErr.Error()),
				)
			}
			return
		default:
			o.setRunWorkerState(runCtx, assignment.Worker.ID, RunWorkerStateIdle)
			o.sendLeadProgress(runCtx, teamID, assignment, "done", summary, result.Route)
			if termErr := o.checkTerminalState(context.Background(), teamID); termErr != nil {
				logger.Debug("team orchestrator: terminal check failed",
					logger.String("team_id", teamID),
					logger.String("task_id", assignment.Task.ID),
					logger.String("error", termErr.Error()),
				)
			}
			return
		}
	}
	if err != nil || result == nil || !result.Success {
		summary := summarizeRunFailure(result, err)
		_ = o.failTaskWithRunResult(runCtx, assignment, summary, result, err)
		o.sendLeadProgress(runCtx, teamID, assignment, "failed", summary, taskRunRoute(result))
		if termErr := o.checkTerminalState(context.Background(), teamID); termErr != nil {
			logger.Debug("team orchestrator: terminal check failed",
				logger.String("team_id", teamID),
				logger.String("task_id", assignment.Task.ID),
				logger.String("error", termErr.Error()),
			)
		}
		return
	}
	if result.Blocked {
		summary := summarizeRunBlocked(result)
		autoReplan := !strings.EqualFold(strings.TrimSpace(result.ErrorType), "task_route_resolution")
		plannedTaskIDs, dependencyCount, replanError, blockErr := o.BlockTask(runCtx, team, assignment, summary, result.HandoffTo, result.Route, autoReplan)
		payload := map[string]interface{}{
			"task_id":          assignment.Task.ID,
			"assignee":         assignment.Worker.ID,
			"summary":          summary,
			"trace_id":         resultTraceID(result),
			"planned_task_ids": plannedTaskIDs,
			"dependency_count": dependencyCount,
			"block_error":      errorString(blockErr),
			"replanned":        len(plannedTaskIDs) > 0,
			"handoff_to":       result.HandoffTo,
		}
		if replanError != "" {
			payload["replan_error"] = replanError
		}
		appendTaskDispatchRoutePayload(payload, result.Route)
		o.publish("task.blocked", teamID, payload)
		return
	}
	summary := summarizeRunSuccess(result)
	_ = o.completeTaskWithRunResult(runCtx, assignment, summary, result)
	o.sendLeadProgress(runCtx, teamID, assignment, "done", summary, result.Route)
	if termErr := o.checkTerminalState(context.Background(), teamID); termErr != nil {
		logger.Debug("team orchestrator: terminal check failed",
			logger.String("team_id", teamID),
			logger.String("task_id", assignment.Task.ID),
			logger.String("error", termErr.Error()),
		)
	}
}

func (o *Orchestrator) sendLeadProgress(ctx context.Context, teamID string, assignment Assignment, kind string, summary string, route *TaskExecutionRoute) {
	if o == nil || o.Mailbox == nil {
		return
	}
	kind = strings.TrimSpace(kind)
	if kind == "" {
		kind = "progress"
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return
	}
	message := MailMessage{
		TeamID:    strings.TrimSpace(teamID),
		FromAgent: strings.TrimSpace(assignment.Worker.ID),
		ToAgent:   "lead",
		Kind:      kind,
		Body:      summary,
	}
	if taskID := strings.TrimSpace(assignment.Task.ID); taskID != "" {
		message.TaskID = &taskID
	}
	if route != nil {
		metadata := map[string]interface{}{}
		appendTaskDispatchRoutePayload(metadata, route)
		if len(metadata) > 0 {
			message.Metadata = metadata
		}
	}
	messageID, err := o.Mailbox.Send(ctx, message)
	if err != nil {
		return
	}
	message.ID = messageID
	if o.Dispatcher != nil {
		_ = o.Dispatcher.DispatchTeamMailboxMessage(ctx, message)
	}
}

func (o *Orchestrator) loadTeam(ctx context.Context, teamID string) RunRecord {
	if o == nil || o.Store == nil {
		return RunRecord{ID: teamID}
	}
	team, err := o.Store.GetRun(ctx, teamID)
	if err != nil || team == nil {
		return RunRecord{ID: teamID}
	}
	return *team
}

func (o *Orchestrator) checkTerminalState(ctx context.Context, teamID string) error {
	_, err := ReconcileTerminalRunState(ctx, TerminalRunServices{
		Store:      o.Store,
		Planner:    o.LeadPlanner,
		Mailbox:    o.Mailbox,
		Events:     o.Events,
		OnTerminal: o.TerminalReporter,
	}, teamID)
	return err
}

func (o *Orchestrator) setRunWorkerState(ctx context.Context, teammateID string, state RunWorkerState) {
	if o == nil || o.Store == nil || strings.TrimSpace(teammateID) == "" {
		return
	}
	_ = o.Store.UpdateRunWorkerState(ctx, strings.TrimSpace(teammateID), state)
}

// BlockTask marks the task as blocked, releases claims, notifies a recipient,
// and optionally replans follow-up work for internal runtime Runs.
func (o *Orchestrator) BlockTask(ctx context.Context, team RunRecord, assignment Assignment, summary, handoffTo string, route *TaskExecutionRoute, autoReplan bool) ([]string, int, string, error) {
	if o == nil || o.Store == nil {
		return nil, 0, "", fmt.Errorf("orchestrator store is not configured")
	}
	result, err := ApplyBlockedTaskOutcome(ctx, TaskOutcomeApplyServices{
		Store:   o.Store,
		Claims:  o.Claims,
		Mailbox: o.Mailbox,
		Planner: o.LeadPlanner,
	}, BlockedTaskOutcomeRequest{
		Run:          team,
		Task:         assignment.Task,
		ReporterID:   assignment.Worker.ID,
		FencingToken: assignment.Task.FencingToken,
		Outcome: TaskOutcomeContract{
			Summary:   strings.TrimSpace(summary),
			HandoffTo: strings.TrimSpace(handoffTo),
		},
		Route:      route.Clone(),
		AutoReplan: &autoReplan,
	})
	if err != nil {
		return nil, 0, "", err
	}
	if result == nil {
		return nil, 0, "", nil
	}
	var (
		plannedTaskIDs  []string
		dependencyCount int
	)
	if result.PlanResult != nil {
		plannedTaskIDs = make([]string, 0, len(result.PlanResult.Tasks))
		for _, task := range result.PlanResult.Tasks {
			if strings.TrimSpace(task.ID) == "" {
				continue
			}
			plannedTaskIDs = append(plannedTaskIDs, task.ID)
		}
		dependencyCount = len(result.PlanResult.Dependencies)
	}
	return plannedTaskIDs, dependencyCount, result.ReplanError, nil
}

// ReclaimExpiredTasks reclaims tasks whose leases have expired.
func (o *Orchestrator) ReclaimExpiredTasks(ctx context.Context, teamID string, asOf time.Time, limit int, dryRun bool) ([]LeaseReclaim, error) {
	if o == nil || o.Store == nil {
		return nil, fmt.Errorf("orchestrator store is not configured")
	}
	manager := NewLeaseManager(o.Store, o.Claims)
	return manager.ReclaimExpiredTasks(ctx, teamID, asOf, limit, dryRun)
}

// CompleteTask marks the task as done and releases related claims.
func (o *Orchestrator) CompleteTask(ctx context.Context, assignment Assignment, summary string) error {
	return o.completeTaskWithRunResult(ctx, assignment, summary, nil)
}

func (o *Orchestrator) completeTaskWithRunResult(ctx context.Context, assignment Assignment, summary string, result *TaskRunResult) error {
	if o == nil || o.Store == nil {
		return fmt.Errorf("orchestrator store is not configured")
	}
	_, err := ApplyTerminalTaskOutcome(ctx, TaskOutcomeApplyServices{
		Store:  o.Store,
		Claims: o.Claims,
		Events: o.Events,
	}, TerminalTaskOutcomeRequest{
		Task:          assignment.Task,
		ReporterID:    assignment.Worker.ID,
		FencingToken:  assignment.Task.FencingToken,
		DefaultStatus: TaskOutcomeDone,
		Outcome: TaskOutcomeContract{
			Summary: strings.TrimSpace(summary),
		},
		TraceID: resultTraceID(result),
		Route:   taskRunRoute(result),
	})
	return err
}

// FailTask marks the task as failed and releases related claims.
func (o *Orchestrator) FailTask(ctx context.Context, assignment Assignment, summary string) error {
	return o.failTaskWithRunResult(ctx, assignment, summary, nil, nil)
}

func (o *Orchestrator) failTaskWithRunResult(ctx context.Context, assignment Assignment, summary string, result *TaskRunResult, runErr error) error {
	if o == nil || o.Store == nil {
		return fmt.Errorf("orchestrator store is not configured")
	}
	if current, loadErr := o.Store.GetTask(ctx, strings.TrimSpace(assignment.Task.ID)); loadErr == nil && current != nil {
		switch current.Status {
		case TaskStatusDone, TaskStatusFailed, TaskStatusCancelled:
			return nil
		}
	}
	errorText := ""
	if result != nil {
		errorText = strings.TrimSpace(result.Error)
	}
	if errorText == "" && runErr != nil {
		errorText = strings.TrimSpace(runErr.Error())
	}
	_, err := ApplyTerminalTaskOutcome(ctx, TaskOutcomeApplyServices{
		Store:  o.Store,
		Claims: o.Claims,
		Events: o.Events,
	}, TerminalTaskOutcomeRequest{
		Task:          assignment.Task,
		ReporterID:    assignment.Worker.ID,
		FencingToken:  assignment.Task.FencingToken,
		DefaultStatus: TaskOutcomeFailed,
		Outcome: TaskOutcomeContract{
			Summary: strings.TrimSpace(summary),
		},
		TraceID:       resultTraceID(result),
		Route:         taskRunRoute(result),
		Error:         errorText,
		ErrorType:     taskRunErrorType(result),
		ErrorMetadata: taskRunErrorMetadata(result),
	})
	return err
}

func taskRunRoute(result *TaskRunResult) *TaskExecutionRoute {
	if result == nil {
		return nil
	}
	return result.Route.Clone()
}

func (o *Orchestrator) publish(eventType, teamID string, payload map[string]interface{}) {
	if o == nil {
		return
	}
	event := TeamEvent{
		Type:    eventType,
		TeamID:  teamID,
		Payload: payload,
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	if o.Events != nil {
		o.Events.Publish(event)
	}
	if o.Store != nil {
		_, _ = o.Store.AppendTeamEvent(context.Background(), event)
	}
}

func summarizeRunFailure(result *TaskRunResult, err error) string {
	if result != nil {
		if strings.TrimSpace(result.Summary) != "" {
			return result.Summary
		}
		if strings.TrimSpace(result.Error) != "" {
			return truncateLine(result.Error, 240)
		}
		if strings.TrimSpace(result.Output) != "" {
			return truncateLine(result.Output, 240)
		}
	}
	if err != nil {
		return truncateLine(err.Error(), 240)
	}
	return "task failed"
}

func summarizeRunSuccess(result *TaskRunResult) string {
	if result == nil {
		return ""
	}
	if strings.TrimSpace(result.Summary) != "" {
		return result.Summary
	}
	if strings.TrimSpace(result.Output) != "" {
		return truncateLine(result.Output, 240)
	}
	return ""
}

func summarizeRunBlocked(result *TaskRunResult) string {
	if result == nil {
		return "task blocked"
	}
	if strings.TrimSpace(result.Summary) != "" {
		return result.Summary
	}
	if strings.TrimSpace(result.Output) != "" {
		return truncateLine(result.Output, 240)
	}
	return "task blocked"
}

func resultTraceID(result *TaskRunResult) string {
	if result == nil {
		return ""
	}
	return strings.TrimSpace(result.TraceID)
}

func taskRunErrorType(result *TaskRunResult) string {
	if result == nil {
		return ""
	}
	return strings.TrimSpace(result.ErrorType)
}

func taskRunErrorMetadata(result *TaskRunResult) map[string]interface{} {
	if result == nil || len(result.ErrorMetadata) == 0 {
		return nil
	}
	cloned := make(map[string]interface{}, len(result.ErrorMetadata))
	for key, value := range result.ErrorMetadata {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		cloned[key] = value
	}
	return cloned
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
