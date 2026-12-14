package runtimeapi

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// SetAgentMailboxStore installs the host-owned parent mailbox. The coordinator
// is rebuilt against the current execution ledger so required task ids always
// come from durable batch rows, never from model-supplied state.
func (h *Handler) SetAgentMailboxStore(store agentmailbox.Store) {
	if h == nil {
		return
	}
	batchStore := h.peekSubagentBatchStore()
	h.agentMailboxMu.Lock()
	h.agentMailbox = store
	h.parentCoordinator = h.buildAPIParentCoordinator(store, batchStore)
	h.agentMailboxMu.Unlock()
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

// purgeAgentMailboxSession removes one deleted parent session's mailbox,
// cursors, required-task rows and generic outbox. It is best-effort and never
// changes the session deletion result.
func (h *Handler) purgeAgentMailboxSession(ctx context.Context, sessionID string) {
	if h == nil {
		return
	}
	store, ok := h.AgentMailboxStore().(agentmailbox.MaintenanceStore)
	if !ok || store == nil {
		return
	}
	_ = store.PurgeSession(ctx, sessionID)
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
