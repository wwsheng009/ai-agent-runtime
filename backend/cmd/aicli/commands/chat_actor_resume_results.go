package commands

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// localSupervisionResumePrompt materializes the terminal lightweight-child
// cohort before the wake prompt is accepted. The durable results-consumed gate
// is only closed when the exact parked segment and every child result are
// verified and included in that prompt.
func (h *localChatRuntimeHost) localSupervisionResumePrompt(
	ctx context.Context,
	parentSessionID string,
	resume *supervision.ResumeContext,
) (string, bool) {
	if resume != nil && resume.HasAgentSessionObligations() {
		// Never reuse a result packet attached by an earlier projection. It is
		// valid only for the identity and cohort checked below.
		resume.AgentSessionResults = nil
	}
	prompt := supervision.AutoWakePromptFor(resume)
	if resume == nil || !resume.Terminal || resume.PendingCount != 0 || resume.TotalCount <= 0 {
		return prompt, false
	}
	if !localResumeSettlementIdentityComplete(parentSessionID, resume) {
		return prompt, false
	}
	if resume.SourceError != "" || resume.Truncated ||
		len(resume.Obligations) != resume.TotalCount || !localResumePromptCohortRepresented(resume) {
		return prompt, false
	}
	if !resume.HasAgentSessionObligations() {
		// Batch summaries and artifacts are already inlined by the generic
		// resume projection.
		return prompt, true
	}

	results, ready := h.localTerminalAgentSessionResumeResults(ctx, parentSessionID, resume)
	if !ready || !resume.AttachAgentSessionResults(results) {
		return prompt, false
	}
	if !resume.HasRenderableAgentSessionResults() {
		return supervision.AutoWakePromptFor(resume), false
	}
	return supervision.AutoWakePromptFor(resume), true
}

func localResumePromptCohortRepresented(resume *supervision.ResumeContext) bool {
	if resume == nil || len(resume.Obligations) == 0 {
		return false
	}
	for _, obligation := range resume.Obligations {
		if !obligation.Terminal {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(obligation.Kind)) {
		case "batch", "agent_session":
			// Batch rollups are already in ResumeContext.Text; agent_session
			// rows are attached below as a result packet.
		default:
			// Team/background-job result payloads have their own readers and
			// must not be silently acknowledged by this child-session packet.
			return false
		}
	}
	return true
}

func localResumeSettlementIdentityComplete(parentSessionID string, resume *supervision.ResumeContext) bool {
	if resume == nil {
		return false
	}
	return strings.TrimSpace(parentSessionID) != "" &&
		strings.TrimSpace(parentSessionID) == strings.TrimSpace(resume.ParentSessionID) &&
		strings.TrimSpace(resume.TurnID) != "" &&
		strings.TrimSpace(resume.EpisodeID) != "" &&
		strings.TrimSpace(resume.SettlementIdentity) != "" &&
		!resume.ParkedAt.IsZero() &&
		resume.SettlementEpoch >= 0
}

func (h *localChatRuntimeHost) localTerminalAgentSessionResumeResults(
	ctx context.Context,
	parentSessionID string,
	resume *supervision.ResumeContext,
) ([]supervision.AgentSessionResumeResult, bool) {
	if h == nil || resume == nil || h.SubagentBatches == nil ||
		!h.SubagentBatches.IsDurable() || h.ActorRegistry == nil {
		return nil, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	turnID := strings.TrimSpace(resume.TurnID)
	episodeID := strings.TrimSpace(resume.EpisodeID)
	settlementIdentity := strings.TrimSpace(resume.SettlementIdentity)
	if !localResumeSettlementIdentityComplete(parentSessionID, resume) ||
		turnID == "" || episodeID == "" || settlementIdentity == "" ||
		resume.SourceError != "" || resume.Truncated ||
		len(resume.Obligations) != resume.TotalCount || !localResumePromptCohortRepresented(resume) {
		return nil, false
	}

	record, found, err := h.SubagentBatches.GetTurnSuspension(ctx, parentSessionID, turnID)
	if err != nil || !found || record == nil ||
		strings.TrimSpace(record.SessionID) != parentSessionID ||
		strings.TrimSpace(record.EpisodeID) != episodeID ||
		record.SettlementIdentity() != settlementIdentity ||
		!record.ParkedAt.Equal(resume.ParkedAt) ||
		record.SettlementEpoch != resume.SettlementEpoch {
		return nil, false
	}
	if rootScopeID := strings.TrimSpace(resume.RootScopeID); rootScopeID != "" &&
		strings.TrimSpace(record.RootScopeID) != rootScopeID {
		return nil, false
	}

	// The resume projection and durable suspension must describe the same full
	// child cohort. A mismatch is stale or incomplete data, never permission to
	// close the result-consumption gate.
	recordChildren := record.ObligationAgentSessionIDs()
	resumeChildren := make(map[string]struct{}, len(recordChildren))
	for index, childID := range recordChildren {
		childID = strings.TrimSpace(childID)
		if childID == "" {
			return nil, false
		}
		if _, duplicate := resumeChildren[childID]; duplicate {
			return nil, false
		}
		recordChildren[index] = childID
		resumeChildren[childID] = struct{}{}
	}
	if len(resumeChildren) == 0 || len(resumeChildren) > toolbroker.SynthesisChildLimit {
		return nil, false
	}
	for _, obligation := range resume.Obligations {
		if !strings.EqualFold(strings.TrimSpace(obligation.Kind), "agent_session") {
			continue
		}
		childID := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(obligation.ID), "agent_session:"))
		if childID == "" || !obligation.Terminal {
			return nil, false
		}
		if _, found := resumeChildren[childID]; !found {
			return nil, false
		}
		delete(resumeChildren, childID)
	}
	if len(resumeChildren) != 0 {
		return nil, false
	}

	allTerminal, err := subagentbatch.TurnObligationsAllTerminalWithResolvers(
		ctx, h.SubagentBatches, record, h.obligationResolvers(),
	)
	if err != nil || !allTerminal {
		return nil, false
	}

	waitObligations := make([]toolbroker.AgentWaitObligation, 0, len(recordChildren))
	for _, childID := range recordChildren {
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
		waitResult.Synthesis == nil || waitResult.Synthesis.Truncated ||
		len(waitResult.Agents) != len(recordChildren) {
		return nil, false
	}

	results := make([]supervision.AgentSessionResumeResult, 0, len(waitResult.Agents))
	expectedResults := make(map[string]struct{}, len(recordChildren))
	for _, childID := range recordChildren {
		expectedResults[childID] = struct{}{}
	}
	for _, child := range waitResult.Agents {
		childID := strings.TrimSpace(child.SessionID)
		status := firstNonEmptyChatValue(child.CurrentTaskStatus, child.Status)
		if childID == "" || status == "" {
			return nil, false
		}
		if _, matched := expectedResults[childID]; !matched {
			return nil, false
		}
		delete(expectedResults, childID)
		results = append(results, supervision.AgentSessionResumeResult{
			SessionID: childID,
			Status:    status,
			Summary:   child.Output,
			Error:     child.Error,
		})
	}
	if len(expectedResults) != 0 {
		return nil, false
	}
	return results, true
}
