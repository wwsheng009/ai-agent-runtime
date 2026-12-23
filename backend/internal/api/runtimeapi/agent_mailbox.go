package runtimeapi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

const directCloseRecoveryInterval = time.Second

// SetAgentMailboxStore installs the host-owned parent mailbox. The coordinator
// is rebuilt against the current execution ledger so required task ids always
// come from durable batch rows, never from model-supplied state.
func (h *Handler) SetAgentMailboxStore(store agentmailbox.Store) {
	if h == nil {
		return
	}
	h.resetAgentChildCompletionReplayClaims()
	batchStore := h.peekSubagentBatchStore()
	h.agentMailboxMu.Lock()
	h.agentMailbox = store
	h.parentCoordinator = h.buildAPIParentCoordinator(store, batchStore)
	h.agentMailboxMu.Unlock()
	h.reconcilePendingDirectCloseIntentsAsync(store)
	// Dependency installation order must not defer completion recovery until a
	// query (or the next periodic registry tick).
	h.recoverAgentChildCompletions(context.Background(), h.getAgentControlAgentStore())
	if teamStore := h.getTeamStore(); teamStore != nil {
		go h.replayTerminalTeamReports(context.Background(), teamStore)
	}
	h.backgroundMu.Lock()
	manager := h.backgroundManager
	h.backgroundMu.Unlock()
	if manager != nil {
		go h.replayRequiredBackgroundReports(context.Background(), manager)
	}
}

func (h *Handler) reconcilePendingDirectCloseIntentsAsync(store agentmailbox.Store) {
	if h == nil {
		return
	}
	recovery, closeOK := store.(agentmailbox.DirectCloseRecoveryStore)
	_, watchOK := store.(agentmailbox.RequiredTaskWatchStore)

	// SetAgentMailboxStore is also used for store replacement and test
	// teardown.  Keep exactly one recovery loop attached to the current store;
	// otherwise a stale loop can write attention into a replacement store (or
	// continue using a closed SQLite handle).
	h.directCloseRecoveryMu.Lock()
	defer h.directCloseRecoveryMu.Unlock()
	if h.directCloseRecoveryCancel != nil {
		h.directCloseRecoveryCancel()
		h.directCloseRecoveryCancel = nil
		h.directCloseRecoveryWG.Wait()
	}
	if h.supervisionRuntimeClosed.Load() || !closeOK && !watchOK || closeOK && recovery == nil {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	h.directCloseRecoveryCancel = cancel
	h.directCloseRecoveryWG.Add(1)
	go func() {
		defer h.directCloseRecoveryWG.Done()
		ticker := time.NewTicker(directCloseRecoveryInterval)
		defer ticker.Stop()

		reconcile := func() {
			passCtx, passCancel := agentmailbox.CloseWaitContext(ctx)
			defer passCancel()
			if closeOK {
				result, err := agentmailbox.ReconcilePendingDirectCloseIntents(
					passCtx, store, agentmailbox.DirectCloseReconcileOptions{},
				)
				if err != nil {
					h.publishRuntimeEvent("agent_mailbox.direct_close_reconcile_failed", "", map[string]interface{}{
						"error": err.Error(),
					})
				} else if result.Scanned > 0 {
					h.publishRuntimeEvent("agent_mailbox.direct_close_reconciled", "", map[string]interface{}{
						"scanned":   result.Scanned,
						"completed": result.Completed,
						"attention": result.Attention,
					})
				}
			}
			if watchOK {
				requiredResult, requiredErr := h.reconcilePendingRequiredTasks(passCtx)
				if requiredErr != nil {
					h.publishRuntimeEvent("agent_mailbox.required_task_reconcile_failed", "", map[string]interface{}{
						"error": requiredErr.Error(),
					})
				} else if requiredResult.Scanned > 0 {
					h.publishRuntimeEvent("agent_mailbox.required_task_reconciled", "", map[string]interface{}{
						"scanned":   requiredResult.Scanned,
						"alive":     requiredResult.Alive,
						"observed":  requiredResult.Observed,
						"woken":     requiredResult.Woken,
						"attention": requiredResult.Attention,
						"settled":   requiredResult.Settled,
					})
				}
			}
			h.reconcileIdleSubagentBatchCancellations(passCtx)
		}

		// Recover immediately after install/restart, then keep retrying due
		// intents.  The store itself applies NextAttemptAt/backoff, so polling
		// does not create duplicate terminals or attention messages.
		reconcile()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				reconcile()
			}
		}
	}()
}

// reconcileIdleSubagentBatchCancellations shares the mailbox host's existing
// recovery cadence. It only lets the batch coordinator consume already-durable
// cancellation intent after proving the execution is idle and fenced; API
// request handlers continue to write intent only.
func (h *Handler) reconcileIdleSubagentBatchCancellations(ctx context.Context) {
	if h == nil || h.supervisionRuntimeClosed.Load() {
		return
	}
	store := h.peekSubagentBatchStore()
	if store == nil {
		return
	}
	coordinator := agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{Store: store})
	settled, err := coordinator.ReconcileIdleCancellations(ctx, "", 512)
	if err != nil {
		h.publishRuntimeEvent("subagent_batch.idle_cancel_reconcile_failed", "", map[string]interface{}{
			"error": err.Error(),
		})
	} else if settled > 0 {
		h.publishRuntimeEvent("subagent_batch.idle_cancel_reconciled", "", map[string]interface{}{
			"settled": settled,
		})
	}
}

func (h *Handler) AgentMailboxStore() agentmailbox.Store {
	if h == nil {
		return nil
	}
	h.agentMailboxMu.RLock()
	defer h.agentMailboxMu.RUnlock()
	return h.agentMailbox
}

func (h *Handler) ParentCoordinator() *agentcoord.ParentCoordinator {
	if h == nil {
		return nil
	}
	h.agentMailboxMu.RLock()
	defer h.agentMailboxMu.RUnlock()
	return h.parentCoordinator
}

func (h *Handler) refreshParentCoordinator() {
	if h == nil {
		return
	}
	batchStore := h.peekSubagentBatchStore()
	h.agentMailboxMu.Lock()
	h.parentCoordinator = h.buildAPIParentCoordinator(h.agentMailbox, batchStore)
	h.agentMailboxMu.Unlock()
}

func (h *Handler) buildAPIParentCoordinator(mailbox agentmailbox.Store, store subagentbatch.BatchStore) *agentcoord.ParentCoordinator {
	if mailbox == nil {
		return nil
	}
	coordinator := agentcoord.NewParentCoordinator(mailbox)
	coordinator.TaskIDs = apiMailboxTaskResolver(store)
	coordinator.Required = func(ctx context.Context, parentSessionID, turnID string) ([]string, error) {
		batchIDs, err := subagentbatch.ListRequiredTaskIDsForTurn(ctx, store, parentSessionID, turnID)
		if err != nil {
			return nil, err
		}
		jobIDs, err := h.requiredBackgroundJobIDs(ctx, parentSessionID, turnID)
		if err != nil {
			return nil, err
		}
		var childIDs []string
		if required, ok := mailbox.(agentmailbox.RequiredTaskStore); ok && required != nil {
			childIDs, err = required.ListRequiredTasks(ctx, parentSessionID, turnID)
			if err != nil {
				return nil, err
			}
		}
		return mergeRequiredTaskIDs(batchIDs, jobIDs, childIDs), nil
	}
	return coordinator
}

func (h *Handler) requiredBackgroundJobIDs(ctx context.Context, parentSessionID, turnID string) ([]string, error) {
	if h == nil {
		return nil, nil
	}
	h.backgroundMu.Lock()
	manager := h.backgroundManager
	h.backgroundMu.Unlock()
	return agentmailboxadapter.RequiredJobIDs(ctx, manager, parentSessionID, turnID)
}

// purgeAgentMailboxSession removes one deleted parent session's mailbox only
// after the mailbox store has proved that no required obligation, close intent,
// or unpublished delivery snapshot remains. A failure is returned to the
// lifecycle caller; silently dropping it would turn an uncertain purge into a
// successful deletion.
func (h *Handler) purgeAgentMailboxSession(ctx context.Context, sessionID string) error {
	if h == nil {
		return nil
	}
	// Batch execution has its own immutable child-report outbox. Check that
	// ledger before purging the generic mailbox; otherwise a terminal report
	// still waiting in the execution database could be stranded by session
	// deletion.
	var childReports subagentbatch.ChildReportOutboxPurgeStore
	if batchStore := h.peekSubagentBatchStore(); batchStore != nil {
		if guard, ok := batchStore.(subagentbatch.ChildReportOutboxPurgeStore); ok && guard != nil {
			childReports = guard
			fence, ok := batchStore.(subagentbatch.ChildReportPurgeFenceStore)
			if !ok || fence == nil {
				// A read-only validation is not enough: a child task can
				// finish between validation and generic mailbox deletion.
				// Without a writer fence we cannot prove that a late report
				// will not be orphaned by a successful session delete.
				return fmt.Errorf("%w: child report purge fence is unavailable", agentmailbox.ErrPurgeBlocked)
			}
			lease, err := fence.BeginChildReportPurge(ctx, sessionID)
			if err != nil {
				if errors.Is(err, subagentbatch.ErrChildReportPurgeBlocked) {
					return fmt.Errorf("%w: %v", agentmailbox.ErrPurgeBlocked, err)
				}
				return err
			}
			fenceCommitted := false
			defer func() {
				if lease.Created && !fenceCommitted {
					// If the generic purge already committed, the child
					// fence is the only remaining protection against a
					// late report.  A later attempt resumes this lease.
					_ = fence.ReleaseChildReportPurge(context.Background(), lease)
				}
			}()
			if err := childReports.ValidateChildReportPurge(ctx, sessionID); err != nil {
				if errors.Is(err, subagentbatch.ErrChildReportPurgeBlocked) {
					return fmt.Errorf("%w: %v", agentmailbox.ErrPurgeBlocked, err)
				}
				return err
			}
			genericPurged, err := h.purgeGenericAndChildReports(ctx, sessionID, childReports)
			if err != nil {
				if genericPurged {
					fenceCommitted = true
				}
				return err
			}
			// Both destructive stores have committed.  Keep the fence if
			// the final state transition is ambiguous; releasing it could
			// allow a late task update to recreate an orphan report.
			fenceCommitted = true
			if err := fence.CompleteChildReportPurge(ctx, lease); err != nil {
				return err
			}
			return nil
		}
	}
	_, err := h.purgeGenericAndChildReports(ctx, sessionID, childReports)
	return err
}

func (h *Handler) purgeGenericAndChildReports(
	ctx context.Context,
	sessionID string,
	childReports subagentbatch.ChildReportOutboxPurgeStore,
) (bool, error) {
	genericPurged := false
	store, ok := h.AgentMailboxStore().(agentmailbox.MaintenanceStore)
	if ok && store != nil {
		if err := store.PurgeSession(ctx, sessionID); err != nil {
			return false, err
		}
		genericPurged = true
	}
	if childReports != nil {
		if err := childReports.PurgeChildReportsForParent(ctx, sessionID); err != nil {
			if errors.Is(err, subagentbatch.ErrChildReportPurgeBlocked) {
				return genericPurged, fmt.Errorf("%w: %v", agentmailbox.ErrPurgeBlocked, err)
			}
			return genericPurged, err
		}
	}
	return genericPurged, nil
}

func mergeRequiredTaskIDs(groups ...[]string) []string {
	out := make([]string, 0)
	seen := make(map[string]bool)
	for _, group := range groups {
		for _, id := range group {
			id = strings.TrimSpace(id)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func apiMailboxTaskResolver(store subagentbatch.BatchStore) agentcoord.TaskResolver {
	return func(ctx context.Context, parentSessionID string, ids []string) ([]string, error) {
		if store == nil || len(ids) == 0 {
			return append([]string(nil), ids...), nil
		}
		out := make([]string, 0, len(ids))
		seen := make(map[string]bool, len(ids))
		for _, id := range ids {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			batch, found, err := subagentbatch.FindBatchByIDInParentSession(ctx, store, parentSessionID, id)
			if err != nil {
				return nil, err
			}
			if !found {
				if !seen[id] {
					seen[id] = true
					out = append(out, id)
				}
				continue
			}
			tasks, err := store.ListTasks(ctx, batch.BatchID)
			if err != nil {
				return nil, err
			}
			for _, task := range tasks {
				taskID := strings.TrimSpace(task.TaskID)
				if taskID == "" || seen[taskID] {
					continue
				}
				seen[taskID] = true
				out = append(out, taskID)
			}
		}
		return out, nil
	}
}
