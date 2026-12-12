package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func (r *localActorRegistry) localTerminalWaitJob(ctx context.Context, row toolbroker.AgentWaitObligation) (*toolbroker.AgentWaitJobResult, error) {
	if r == nil || r.Host == nil || r.Host.Background == nil {
		return nil, fmt.Errorf("terminal wait: background manager unavailable")
	}
	return toolbroker.ReadTerminalJobResult(ctx, r.Host.Background, r.Host.baseRuntimeSessionID(), row)
}

// localTerminalWaitResults reads results without materializing child actors or
// waiting for new events. Batch workers need not have a SessionStore row (and
// canceled-before-start tasks need not have a child session id).
func (r *localActorRegistry) localTerminalWaitResults(ctx context.Context, obligation toolbroker.AgentWaitObligation) ([]toolbroker.AgentStatusResult, error) {
	if obligation.SubjectKind == "batch" {
		store := r.Host.SubagentBatches
		batch, err := store.GetBatch(ctx, obligation.SubjectID)
		if err != nil {
			return nil, err
		}
		tasks, err := store.ListTasks(ctx, obligation.SubjectID)
		if err != nil {
			return nil, err
		}
		if batch == nil || len(tasks) < batch.TaskCount {
			return nil, fmt.Errorf("terminal wait: incomplete task ledger for batch %s", obligation.SubjectID)
		}
		results := make([]toolbroker.AgentStatusResult, 0, len(tasks))
		for _, task := range tasks {
			id := firstNonEmptyChatValue(task.ChildSessionID, task.TaskID)
			results = append(results, *localBatchTaskStatusResult(id, obligation.SubjectID, task))
		}
		return results, nil
	}
	var runs supervision.ExecutionRunStore
	if r.Host.Supervision != nil {
		runs, _ = r.Host.Supervision.Store.(supervision.ExecutionRunStore)
	}
	result, err := toolbroker.LoadTerminalAgentSessionResult(ctx, obligation.SubjectID,
		r.Host.agentSessionObligationResolver(), runs, r.localTerminalWaitSessionSnapshot,
		func(ctx context.Context, record subagentbatch.ExecutionRecord) (string, error) {
			return toolbroker.ReadAgentSessionCompletion(ctx, localCompletionMailboxReader(r.Host),
				r.Host.baseRuntimeSessionID(), record)
		})
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf("terminal wait: child result unavailable for %s", obligation.SubjectID)
	}
	return []toolbroker.AgentStatusResult{*result}, nil
}

func (r *localActorRegistry) localTerminalWaitSessionSnapshot(ctx context.Context, sessionID string) (*toolbroker.AgentStatusResult, error) {
	result, err := r.agentSnapshotWithTerminalRead(ctx, sessionID, true)
	if err != nil || result == nil {
		return result, err
	}
	if result.Exists && result.Output == "" && r.Host.SessionStore != nil {
		// agentSnapshot uses LoadMetadata for cheap polling. The terminal read
		// is result-bearing, so load history once instead of claiming that the
		// parent consumed a metadata-only snapshot.
		session, err := r.Host.SessionStore.Load(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		if session != nil {
			messages := session.GetMessages()
			for i := len(messages) - 1; i >= 0; i-- {
				if messages[i].Role == "user" {
					break
				}
				if messages[i].Role == "assistant" {
					result.Output = strings.TrimSpace(messages[i].Content)
					break
				}
			}
		}
	}
	return result, nil
}
