package commands

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// localSupervisionResumePrompt delegates every gate to
// supervision.BuildAgentSessionResumePrompt; the host supplies only the result
// reader, so the CLI and API cannot drift.
func (h *localChatRuntimeHost) localSupervisionResumePrompt(
	ctx context.Context,
	parentSessionID string,
	resume *supervision.ResumeContext,
) (string, bool) {
	return supervision.BuildAgentSessionResumePrompt(ctx, parentSessionID, resume, h.localTerminalAgentSessionResumeResults)
}

// localTerminalAgentSessionResumeResults keeps only the host-specific I/O: the
// identity/cohort/terminality gates live in
// supervision.MaterializeAgentSessionResumeResults so the API host cannot drift.
func (h *localChatRuntimeHost) localTerminalAgentSessionResumeResults(
	ctx context.Context,
	parentSessionID string,
	resume *supervision.ResumeContext,
) ([]supervision.AgentSessionResumeResult, bool) {
	if h == nil || resume == nil || h.SubagentBatches == nil ||
		!h.SubagentBatches.IsDurable() || h.ActorRegistry == nil {
		return nil, false
	}
	return supervision.MaterializeAgentSessionResumeResults(
		ctx,
		h.SubagentBatches,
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
			waitResult, err := toolbroker.BuildTerminalAgentWaitResult(
				ctx, nil, waitObligations, nil, h.ActorRegistry.localTerminalWaitResults,
			)
			if err != nil || waitResult == nil || waitResult.PendingCount != 0 ||
				waitResult.Synthesis == nil || waitResult.Synthesis.Truncated {
				return nil, false
			}
			results := make([]supervision.AgentSessionResumeResult, 0, len(waitResult.Agents))
			for _, child := range waitResult.Agents {
				childID := strings.TrimSpace(child.SessionID)
				status := firstNonEmptyChatValue(child.CurrentTaskStatus, child.Status)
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
