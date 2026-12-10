package toolbroker

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// AgentBatchCloseTarget is a resolved command address, never a second lifecycle
// record. Empty TaskID means the whole batch, including unbound queued tasks.
type AgentBatchCloseTarget struct {
	BatchID    string
	TaskID     string
	SessionIDs []string
}

type AgentBatchCanceler interface {
	Cancel(context.Context, string, string) error
	CancelTask(context.Context, string, string, string) error
}

// ResolveAgentBatchCloseTarget shares the same trusted caller scope in both
// hosts. Unknown targets may fall back to session resolution; lookup errors may not.
func ResolveAgentBatchCloseTarget(ctx context.Context, store subagentbatch.BatchStore, caller, target string) (*AgentBatchCloseTarget, error) {
	caller, target = strings.TrimSpace(caller), strings.TrimSpace(target)
	if store == nil || caller == "" || target == "" {
		return nil, nil
	}
	batch, found, err := subagentbatch.FindBatchByIDInParentSession(ctx, store, caller, target)
	if err != nil {
		return nil, err
	}
	if found {
		tasks, err := store.ListTasks(ctx, batch.BatchID)
		if err != nil {
			return nil, err
		}
		result := &AgentBatchCloseTarget{BatchID: batch.BatchID}
		for _, task := range tasks {
			result.SessionIDs = appendCloseSessionID(result.SessionIDs, task.ChildSessionID)
		}
		return result, nil
	}
	task, batchID, found, err := subagentbatch.FindTaskByChildSessionIDInParentSession(ctx, store, caller, target)
	if err != nil {
		return nil, err
	}
	if !found {
		task, batchID, found, err = subagentbatch.FindTaskByIDInParentSession(ctx, store, caller, target)
		if err != nil || !found {
			return nil, err
		}
	}
	return &AgentBatchCloseTarget{BatchID: batchID, TaskID: task.TaskID, SessionIDs: appendCloseSessionID(nil, task.ChildSessionID)}, nil
}

func ResolveScopedCloseAgentRecord(ctx context.Context, store agentcontrol.AgentRegistryReader, root, target string) (agentcontrol.AgentRecord, bool, error) {
	if store == nil || strings.TrimSpace(root) == "" {
		return agentcontrol.AgentRecord{}, false, nil
	}
	filter := agentcontrol.AgentFilter{RootSessionID: root, IncludeClosed: true, Limit: 1}
	if strings.HasPrefix(target, "/") {
		filter.AgentPath = target
	} else {
		filter.SessionID = target
	}
	records, err := store.ListAgentControlAgents(ctx, filter)
	if err == nil && len(records) == 0 && !strings.HasPrefix(target, "/") {
		filter.SessionID, filter.AgentID = "", target
		records, err = store.ListAgentControlAgents(ctx, filter)
	}
	if err != nil || len(records) == 0 {
		return agentcontrol.AgentRecord{}, false, err
	}
	return records[0].Normalize(), true, nil
}

// CloseScopedAgentSessionIdentities retires the resolved containers, including
// targets addressed by task/batch id. It does not declare their execution terminal.
func CloseScopedAgentSessionIdentities(ctx context.Context, store agentcontrol.AgentRegistryStore, root string, sessions []string) error {
	if store == nil {
		return nil
	}
	closedAt := time.Now().UTC()
	for _, sessionID := range sessions {
		record, found, err := ResolveScopedCloseAgentRecord(ctx, store, root, sessionID)
		if err != nil {
			return err
		}
		if found && record.AgentPath != "" {
			if _, err := store.CloseAgentControlAgentSubtree(ctx, record.RootSessionID, record.AgentPath, closedAt); err != nil {
				return err
			}
		}
	}
	return nil
}

// ExpandAgentBatchCloseSessions starts with already-authorized session targets.
// It finds their task bindings inside the host-derived root, and recursively
// cancels batches they own without touching reader siblings or their ancestors.
func ExpandAgentBatchCloseSessions(ctx context.Context, store subagentbatch.BatchStore, registry agentcontrol.AgentRegistryReader, root string, sessions []string, targets []AgentBatchCloseTarget) ([]string, []AgentBatchCloseTarget, error) {
	if store == nil {
		return sessions, targets, nil
	}
	root = strings.TrimSpace(root)
	ids := make([]string, 0, len(sessions))
	closing := make(map[string]bool)
	for _, id := range sessions {
		ids = appendCloseSessionID(ids, id)
		closing[strings.TrimSpace(id)] = true
	}
	seen := make(map[string]bool)
	add := func(target AgentBatchCloseTarget) {
		if target.TaskID != "" && seen[target.BatchID+"\x00"] {
			return // a whole-batch command already covers this binding
		}
		key := target.BatchID + "\x00" + target.TaskID
		if !seen[key] {
			seen[key] = true
			if target.TaskID == "" {
				kept := targets[:0]
				for _, existing := range targets {
					if existing.BatchID != target.BatchID {
						kept = append(kept, existing)
					}
				}
				targets = kept
			}
			targets = append(targets, target)
		}
	}
	initial := targets
	targets = nil
	for _, target := range initial {
		add(target)
	}
	if len(ids) == 0 || root == "" {
		return ids, targets, nil
	}
	owners, children, err := closeRegistrySessionTree(ctx, registry, root)
	if err != nil {
		return nil, nil, err
	}
	// Registry owners bridge ordinary spawns between batch generations. Merely
	// searching an owner for a binding never authorizes closing it or a sibling.
	parents := append([]string{root}, ids...)
	parents = append(parents, owners...)
	bindings := make(map[string][]AgentBatchCloseTarget)
	closeSession := func(child string) {
		child = strings.TrimSpace(child)
		if child == "" || closing[child] {
			return
		}
		ids = append(ids, child)
		closing[child] = true
		parents = append(parents, child)
		for _, binding := range bindings[child] {
			add(binding)
		}
	}
	searched, expanded := make(map[string]bool), make(map[string]bool)
	for index := 0; index < len(parents); index++ {
		parent := strings.TrimSpace(parents[index])
		closingParent := closing[parent]
		if parent == "" || searched[parent] && (!closingParent || expanded[parent]) {
			continue
		}
		searched[parent] = true
		if closingParent {
			expanded[parent] = true
			for _, child := range children[parent] {
				closeSession(child)
			}
		}
		batches, err := store.ListBatches(ctx, subagentbatch.BatchFilter{ParentSessionID: parent})
		if err != nil {
			return nil, nil, err
		}
		for _, batch := range batches {
			// Production nested batches use the immediate owner as RootScopeID;
			// older records can use the tree root or omit it. A foreign explicit
			// scope is not made valid by sharing a parent session identifier.
			scope := strings.TrimSpace(batch.RootScopeID)
			if scope != "" && scope != parent && scope != root {
				continue
			}
			tasks, err := store.ListTasks(ctx, batch.BatchID)
			if err != nil {
				return nil, nil, err
			}
			if closingParent {
				add(AgentBatchCloseTarget{BatchID: batch.BatchID})
			}
			for _, task := range tasks {
				child := strings.TrimSpace(task.ChildSessionID)
				if child != "" {
					binding := AgentBatchCloseTarget{BatchID: batch.BatchID, TaskID: task.TaskID}
					bindings[child] = append(bindings[child], binding)
					if closingParent {
						closeSession(child)
					} else if closing[child] {
						add(binding)
					}
					parents = append(parents, child)
				}
			}
		}
	}
	return ids, targets, nil
}

func closeRegistrySessionTree(ctx context.Context, registry agentcontrol.AgentRegistryReader, root string) ([]string, map[string][]string, error) {
	children := make(map[string][]string)
	if registry == nil {
		return nil, children, nil
	}
	records, err := registry.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{RootSessionID: root, IncludeClosed: true})
	if err != nil {
		return nil, nil, err
	}
	var owners []string
	byPath := make(map[string]string)
	for _, record := range records {
		if record.RootSessionID == root && record.SessionID != "" {
			byPath[record.AgentPath] = record.SessionID
			owners = appendCloseSessionID(owners, record.SessionID)
		}
	}
	for _, record := range records {
		if record.RootSessionID != root || record.SessionID == "" {
			continue
		}
		if parent := strings.TrimSpace(record.ParentSessionID); parent != "" {
			owners = appendCloseSessionID(owners, parent)
			children[parent] = appendCloseSessionID(children[parent], record.SessionID)
		}
		// AgentPath is also authoritative for legacy rows lacking a parent id.
		if index := strings.LastIndex(record.AgentPath, "/"); index > 0 {
			if parent := byPath[record.AgentPath[:index]]; parent != "" {
				children[parent] = appendCloseSessionID(children[parent], record.SessionID)
			}
		}
	}
	return owners, children, nil
}

func appendCloseSessionID(ids []string, id string) []string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ids
	}
	for _, existing := range ids {
		if existing == id {
			return ids
		}
	}
	return append(ids, id)
}

func RequestAgentBatchClose(ctx context.Context, canceler AgentBatchCanceler, targets []AgentBatchCloseTarget) error {
	for _, target := range targets {
		var err error
		if target.TaskID == "" {
			err = canceler.Cancel(ctx, target.BatchID, "subagent_close")
		} else {
			err = canceler.CancelTask(ctx, target.BatchID, target.TaskID, "subagent_close")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// AgentCloseTargetStatus is a read-through receipt of durable facts. Request
// acceptance and terminal execution are separate fields, not new stored states.
type AgentCloseTargetStatus struct {
	BatchID           string `json:"batch_id"`
	TaskID            string `json:"task_id,omitempty"`
	Status            string `json:"status"`
	ExecutionStatus   string `json:"execution_status"`
	CancelRequestedAt string `json:"cancel_requested_at,omitempty"`
}

func ApplyAgentBatchCloseReceipt(ctx context.Context, store subagentbatch.BatchStore, targets []AgentBatchCloseTarget, primary *AgentBatchCloseTarget, result *AgentStatusResult) error {
	pending := false
	for _, target := range targets {
		batch, err := store.GetBatch(ctx, target.BatchID)
		if err != nil {
			return err
		}
		if batch == nil {
			return fmt.Errorf("closed batch %q disappeared before receipt", target.BatchID)
		}
		item := AgentCloseTargetStatus{BatchID: batch.BatchID, Status: string(batch.Status), ExecutionStatus: string(subagentbatch.ExecutionStatusFromBatch(batch.Status))}
		terminal := batch.Status.Terminal()
		if batch.CancelRequestedAt != nil {
			item.CancelRequestedAt = batch.CancelRequestedAt.Format(time.RFC3339Nano)
		}
		if target.TaskID != "" {
			task, err := store.GetTask(ctx, target.BatchID, target.TaskID)
			if err != nil {
				return err
			}
			if task == nil {
				return fmt.Errorf("closed task %q disappeared before receipt", target.TaskID)
			}
			item.TaskID, item.Status = task.TaskID, string(task.Status)
			item.ExecutionStatus = string(subagentbatch.ExecutionStatusFromTask(task.Status))
			terminal = task.Status.Terminal()
			if requests, ok := store.(subagentbatch.TaskCancellationStore); ok {
				rows, err := requests.ListTaskCancellationRequests(ctx, target.BatchID)
				if err != nil {
					return err
				}
				for _, row := range rows {
					if row.TaskID == task.TaskID {
						item.CancelRequestedAt = row.RequestedAt.Format(time.RFC3339Nano)
					}
				}
			}
		}
		result.CloseTargets = append(result.CloseTargets, item)
		pending = pending || !terminal
		if primary != nil && target.BatchID == primary.BatchID && target.TaskID == primary.TaskID {
			result.Exists = true
			result.BatchID, result.BatchStatus = batch.BatchID, string(batch.Status)
			result.CurrentTaskID = item.TaskID
			if item.TaskID != "" {
				result.CurrentTaskStatus = item.Status
			}
			result.ExecutionStatus = item.ExecutionStatus
			result.Status = closeReceiptSessionStatus(item.ExecutionStatus)
		}
	}
	if pending {
		// Session/identity cleanup is not proof that a worker has unwound.
		result.Status = "running"
		result.ExecutionStatus = "running"
		result.NextAction = "wait_for_durable_terminal"
	}
	return nil
}

func closeReceiptSessionStatus(execution string) string {
	switch subagentbatch.ExecutionStatus(execution) {
	case subagentbatch.ExecutionSucceeded:
		return "idle"
	case subagentbatch.ExecutionFailed, subagentbatch.ExecutionCanceled, subagentbatch.ExecutionTimedOut, subagentbatch.ExecutionOrphaned:
		return "stopped"
	default:
		return "running"
	}
}
