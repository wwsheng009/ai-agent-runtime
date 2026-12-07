package supervision

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// AgentSessionResumeResultReader materializes the terminal result packet for an
// already-validated child cohort. The host owns the broker/registry lookup;
// supervision owns the identity, cohort, and terminality gates so the CLI and
// API hosts cannot drift (the historical source of the API results-consumption
// gap).
type AgentSessionResumeResultReader func(ctx context.Context, childIDs []string) ([]AgentSessionResumeResult, bool)

// MaterializeAgentSessionResumeResults validates one resume against the durable
// suspension and reads exactly one result per child. It returns ok=false on any
// mismatch: a stale/incomplete projection must never close the durable
// results-consumption gate.
func MaterializeAgentSessionResumeResults(
	ctx context.Context,
	batches subagentbatch.BatchStore,
	resolvers subagentbatch.ObligationResolvers,
	parentSessionID string,
	resume *ResumeContext,
	reader AgentSessionResumeResultReader,
) ([]AgentSessionResumeResult, bool) {
	if batches == nil || resume == nil || reader == nil {
		return nil, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	if !resume.SettlementIdentityComplete(parentSessionID) ||
		resume.SourceError != "" || resume.Truncated ||
		len(resume.Obligations) != resume.TotalCount || !resume.PromptCohortRepresented() {
		return nil, false
	}

	record, found, err := batches.GetTurnSuspension(ctx, parentSessionID, strings.TrimSpace(resume.TurnID))
	if err != nil || !found || record == nil ||
		strings.TrimSpace(record.SessionID) != parentSessionID ||
		strings.TrimSpace(record.EpisodeID) != strings.TrimSpace(resume.EpisodeID) ||
		record.SettlementIdentity() != strings.TrimSpace(resume.SettlementIdentity) ||
		!record.ParkedAt.Equal(resume.ParkedAt) ||
		record.SettlementEpoch != resume.SettlementEpoch {
		return nil, false
	}
	if rootScopeID := strings.TrimSpace(resume.RootScopeID); rootScopeID != "" &&
		strings.TrimSpace(record.RootScopeID) != rootScopeID {
		return nil, false
	}

	children, ok := ValidateAgentSessionResumeCohort(record, resume)
	if !ok {
		return nil, false
	}
	allTerminal, err := subagentbatch.TurnObligationsAllTerminalWithResolvers(ctx, batches, record, resolvers)
	if err != nil || !allTerminal {
		return nil, false
	}

	results, ok := reader(ctx, children)
	if !ok || len(results) != len(children) {
		return nil, false
	}
	expected := make(map[string]struct{}, len(children))
	for _, childID := range children {
		expected[childID] = struct{}{}
	}
	for _, result := range results {
		childID := strings.TrimSpace(result.SessionID)
		if childID == "" {
			return nil, false
		}
		if _, matched := expected[childID]; !matched {
			return nil, false
		}
		delete(expected, childID)
	}
	if len(expected) != 0 {
		return nil, false
	}
	return results, true
}
