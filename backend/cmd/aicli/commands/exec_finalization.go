package commands

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// buildExecFinalizationIncomplete preserves the durable child results when the
// headless parent hits its deadline. The result is best-effort: a missing
// control plane still yields a structured finalization_incomplete document, just
// without child rows.
func buildExecFinalizationIncomplete(ctx context.Context, session *ExecSession) *ExecFinalizationIncomplete {
	finalization := &ExecFinalizationIncomplete{Reason: "parent_exec_timeout"}
	if session == nil || session.ChatSession == nil {
		return finalization
	}
	host := session.ChatSession.LocalRuntimeHost
	if host == nil || host.SubagentBatches == nil {
		return finalization
	}
	store := host.SubagentBatches
	parentSessionID := strings.TrimSpace(currentRuntimeSessionID(session.ChatSession))
	if parentSessionID == "" {
		return finalization
	}
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	turnID := ""
	if host.RuntimeStore != nil {
		if state, stateErr := host.RuntimeStore.LoadState(ctx, parentSessionID); stateErr == nil && state != nil {
			turnID = strings.TrimSpace(state.CurrentTurnID)
		}
	}

	seenBatch := make(map[string]struct{})
	seenChild := make(map[string]struct{})
	addBatch := func(batch *subagentbatch.SubagentBatch) {
		if batch == nil {
			return
		}
		batchID := strings.TrimSpace(batch.BatchID)
		if batchID == "" {
			return
		}
		if _, exists := seenBatch[batchID]; exists {
			return
		}
		seenBatch[batchID] = struct{}{}
		finalization.BatchIDs = append(finalization.BatchIDs, batchID)

		packet := agent.BuildBatchSynthesisPacket(ctx, store, batch)
		if packet == nil {
			return
		}
		terminal := packet.CompletedCount + packet.FailedCount + packet.CanceledCount + packet.TimedOutCount
		finalization.CompletedObligations += terminal
		if remaining := packet.TaskCount - terminal; remaining > 0 {
			finalization.PendingObligations += remaining
		}
		if packet.Truncated {
			finalization.Truncated = true
		}
		for _, child := range packet.Children {
			addExecChildResult(finalization, seenChild, child)
		}
	}

	// The timeout still reports the durable results of the batches anchored to
	// the same parent turn.
	if turnID != "" {
		batches, err := store.ListBatches(ctx, subagentbatch.BatchFilter{ParentSessionID: parentSessionID})
		if err == nil {
			for _, batch := range batches {
				if strings.TrimSpace(batch.ParentTurnID) == turnID {
					addBatch(&batch)
				}
			}
		}
	}

	return finalization
}

func addExecChildResult(
	finalization *ExecFinalizationIncomplete,
	seenChild map[string]struct{},
	child toolbroker.SynthesisChildResult,
) {
	if finalization == nil {
		return
	}
	key := strings.TrimSpace(child.TaskID) + "|" + strings.TrimSpace(child.SessionID)
	if key == "|" {
		return
	}
	if _, exists := seenChild[key]; exists {
		return
	}
	seenChild[key] = struct{}{}
	if len(finalization.ChildResults) >= toolbroker.SynthesisChildLimit {
		finalization.Truncated = true
		return
	}
	finalization.ChildResults = append(finalization.ChildResults, child)
}
