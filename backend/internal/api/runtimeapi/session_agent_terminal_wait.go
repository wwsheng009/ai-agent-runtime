package runtimeapi

import (
	"context"
	"fmt"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

func (c *sessionAgentController) terminalWaitJob(ctx context.Context, row toolbroker.AgentWaitObligation) (*toolbroker.AgentWaitJobResult, error) {
	if c == nil || c.handler == nil {
		return nil, fmt.Errorf("terminal wait: background manager unavailable")
	}
	// A result read must use the already owned job store, not lazily replace
	// the manager (and potentially recover/interrupt jobs) as a side effect.
	c.handler.backgroundMu.Lock()
	manager := c.handler.backgroundManager
	c.handler.backgroundMu.Unlock()
	if manager == nil {
		return nil, fmt.Errorf("terminal wait: background manager unavailable")
	}
	return toolbroker.ReadTerminalJobResult(ctx, manager, toolctx.SessionID(ctx), row)
}

// terminalWaitResults reads durable results without starting actors or opening
// an observation window, including batch tasks without a child session row.
func (c *sessionAgentController) terminalWaitResults(ctx context.Context, obligation toolbroker.AgentWaitObligation) ([]toolbroker.AgentStatusResult, error) {
	if obligation.SubjectKind == "batch" {
		store := c.handler.peekSubagentBatchStore()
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
			id := firstNonEmptyString(task.ChildSessionID, task.TaskID)
			results = append(results, *apiBatchTaskStatusResult(id, obligation.SubjectID, task))
		}
		return results, nil
	}
	runs, _ := c.handler.getSupervisionStore().(supervision.ExecutionRunStore)
	result, err := toolbroker.LoadTerminalAgentSessionResult(ctx, obligation.SubjectID,
		c.handler.agentSessionObligationResolver(), runs,
		func(ctx context.Context, id string) (*toolbroker.AgentStatusResult, error) {
			return c.snapshotWithTerminalRead(ctx, id, true)
		},
		func(ctx context.Context, record subagentbatch.ExecutionRecord) (string, error) {
			return toolbroker.ReadAgentSessionCompletion(ctx, c.terminalWaitCompletionReader(),
				toolctx.SessionID(ctx), record)
		})
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf("terminal wait: child result unavailable for %s", obligation.SubjectID)
	}
	return []toolbroker.AgentStatusResult{*result}, nil
}

// Terminal reads must not lazily open runtime/event stores or launch recovery.
// Use the same existing mailbox source as the producer, with runtime fallback
// for embedded hosts that implement both interfaces on a single store.
func (c *sessionAgentController) terminalWaitCompletionReader() toolbroker.AgentSessionCompletionReader {
	c.handler.sessionRuntimeMu.RLock()
	defer c.handler.sessionRuntimeMu.RUnlock()
	if reader, ok := c.handler.sessionEventStore.(toolbroker.AgentSessionCompletionReader); ok {
		return reader
	}
	reader, _ := c.handler.sessionRuntimeStore.(toolbroker.AgentSessionCompletionReader)
	return reader
}
