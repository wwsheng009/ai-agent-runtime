package supervision

// ResumeResultsReceipt is the immutable identity captured when a complete
// result-bearing prompt is built. Hosts may acknowledge it only after that
// exact prompt has been durably accepted into the parent's history.
//
// The identity is intentionally private: callbacks must not read the mutable
// ResumeContext again or upgrade a stale receipt to the current park segment.
type ResumeResultsReceipt struct {
	parentSessionID    string
	turnID             string
	episodeID          string
	settlementIdentity string
}

// CaptureResumeResultsReceipt keeps CLI and API on the same result-delivery
// contract. A terminal lifecycle rollup alone is never proof of result delivery.
func CaptureResumeResultsReceipt(parentSessionID string, resume *ResumeContext, resultsReady bool) *ResumeResultsReceipt {
	if !ResumeRequiresResultsReceipt(resume, resultsReady) || !resume.SettlementIdentityComplete(parentSessionID) {
		return nil
	}
	return &ResumeResultsReceipt{
		parentSessionID:    resume.ParentSessionID,
		turnID:             resume.TurnID,
		episodeID:          resume.EpisodeID,
		settlementIdentity: resume.SettlementIdentity,
	}
}

// Identity returns a copy of the captured identity, never a newer ledger row.
func (r *ResumeResultsReceipt) Identity() (sessionID, turnID, episodeID, settlementIdentity string) {
	if r == nil {
		return "", "", "", ""
	}
	return r.parentSessionID, r.turnID, r.episodeID, r.settlementIdentity
}

// ResumeRequiresResultsReceipt validates the result-bearing projection shared
// by the CLI and API. resultsReady must come from BuildAgentSessionResumePrompt;
// it proves materialization/rendering, not just terminal control-plane state.
func ResumeRequiresResultsReceipt(resume *ResumeContext, resultsReady bool) bool {
	if !resultsReady || resume == nil || resume.Partial || !resume.Terminal ||
		resume.PendingCount != 0 || resume.TotalCount <= 0 ||
		!resume.SettlementIdentityComplete(resume.ParentSessionID) ||
		resume.SourceError != "" || resume.Truncated ||
		len(resume.Obligations) != resume.TotalCount || !resume.PromptCohortRepresented() {
		return false
	}
	return !resume.HasAgentSessionObligations() || resume.HasRenderableAgentSessionResults()
}
