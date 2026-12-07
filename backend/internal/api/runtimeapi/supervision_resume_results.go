package runtimeapi

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// apiSupervisionResumePrompt is the API host's twin of the CLI
// localSupervisionResumePrompt: it materializes the terminal lightweight-child
// cohort before the wake prompt is accepted, so the durable results-consumed
// gate can be closed by the same delivery. Without this the API host resumed an
// agent_session cohort without ever closing the gate, and the turn parked again
// after MaxUnconsumedSettlementRetries.
func (h *Handler) apiSupervisionResumePrompt(
	ctx context.Context,
	parentSessionID string,
	resume *supervision.ResumeContext,
) (string, bool) {
	return supervision.BuildAgentSessionResumePrompt(ctx, parentSessionID, resume, h.apiTerminalAgentSessionResumeResults)
}

// apiTerminalAgentSessionResumeResults keeps only the host-specific I/O: the
// identity/cohort/terminality gates live in
// supervision.MaterializeAgentSessionResumeResults so the two hosts share one
// contract.
func (h *Handler) apiTerminalAgentSessionResumeResults(
	ctx context.Context,
	parentSessionID string,
	resume *supervision.ResumeContext,
) ([]supervision.AgentSessionResumeResult, bool) {
	if h == nil || resume == nil {
		return nil, false
	}
	store := h.getSubagentBatchStore()
	if store == nil || !store.IsDurable() {
		return nil, false
	}
	return supervision.MaterializeAgentSessionResumeResults(
		ctx,
		store,
		h.obligationResolvers(),
		parentSessionID,
		resume,
		func(ctx context.Context, childIDs []string) ([]supervision.AgentSessionResumeResult, bool) {
			waitObligations := make([]toolbroker.AgentWaitObligation, 0, len(childIDs))
			for _, childID := range childIDs {
				waitObligations = append(waitObligations, toolbroker.AgentWaitObligation{
					ObligationID: subagentbatch.AgentSessionObligationID(childID),
					SubjectKind:  "agent_session",
					SubjectID:    childID,
					State:        supervision.ObligationStateCompleted,
					Terminal:     true,
				})
			}
			controller := &sessionAgentController{handler: h}
			waitResult, err := toolbroker.BuildTerminalAgentWaitResult(
				ctx, nil, waitObligations, nil, controller.terminalWaitResults,
			)
			if err != nil || waitResult == nil || waitResult.PendingCount != 0 ||
				waitResult.Synthesis == nil || waitResult.Synthesis.Truncated {
				return nil, false
			}
			results := make([]supervision.AgentSessionResumeResult, 0, len(waitResult.Agents))
			for _, child := range waitResult.Agents {
				childID := strings.TrimSpace(child.SessionID)
				status := firstNonEmptyString(child.CurrentTaskStatus, child.Status)
				if childID == "" || status == "" {
					return nil, false
				}
				results = append(results, supervision.AgentSessionResumeResult{
					SessionID: childID,
					Status:    status,
					Summary:   child.Output,
					Error:     child.Error,
				})
			}
			return results, true
		},
	)
}
