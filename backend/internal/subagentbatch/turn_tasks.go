package subagentbatch

import (
	"context"
	"strings"
)

// ListRequiredTaskIDsForTurn returns every durable task id recorded for one
// logical parent turn. Task ids are the parent-facing identity carried by
// mailbox messages; batch ids never enter the parent contract.
func ListRequiredTaskIDsForTurn(ctx context.Context, store BatchStore, parentSessionID, turnID string) ([]string, error) {
	parentSessionID = strings.TrimSpace(parentSessionID)
	turnID = strings.TrimSpace(turnID)
	if store == nil || parentSessionID == "" || turnID == "" {
		return nil, nil
	}
	batches, err := store.ListBatches(ctx, BatchFilter{ParentSessionID: parentSessionID})
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	out := make([]string, 0)
	for _, batch := range batches {
		if strings.TrimSpace(batch.ParentTurnID) != turnID {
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
