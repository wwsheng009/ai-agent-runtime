package supervision

import "context"

// AgentSessionResumePromptMaterializer is the host port that reads the terminal
// child result packet. The host owns the broker/registry I/O; supervision owns
// every gate that decides whether the durable results-consumption receipt may
// be closed.
type AgentSessionResumePromptMaterializer func(ctx context.Context, parentSessionID string, resume *ResumeContext) ([]AgentSessionResumeResult, bool)

// BuildAgentSessionResumePrompt assembles the wake prompt and reports whether
// the durable results-consumption gate may be closed by the same delivery.
//
// The second return is true only when the resume is fully terminal, carries the
// exact park identity, and (for a lightweight-child cohort) every child result
// was materialized and rendered. Batch-only cohorts are ready as soon as the
// generic projection inlined them. This is the CLI/API shared implementation;
// hosts only supply the result reader.
func BuildAgentSessionResumePrompt(
	ctx context.Context,
	parentSessionID string,
	resume *ResumeContext,
	materialize AgentSessionResumePromptMaterializer,
) (string, bool) {
	if resume != nil && resume.HasAgentSessionObligations() {
		// Never reuse a result packet attached by an earlier projection. It is
		// valid only for the identity and cohort checked below.
		resume.AgentSessionResults = nil
	}
	prompt := AutoWakePromptFor(resume)
	if resume == nil || !resume.Terminal || resume.PendingCount != 0 || resume.TotalCount <= 0 {
		return prompt, false
	}
	if !resume.SettlementIdentityComplete(parentSessionID) {
		return prompt, false
	}
	if resume.SourceError != "" || resume.Truncated ||
		len(resume.Obligations) != resume.TotalCount || !resume.PromptCohortRepresented() {
		return prompt, false
	}
	if !resume.HasAgentSessionObligations() {
		// Batch summaries and artifacts are already inlined by the generic
		// resume projection.
		return prompt, true
	}
	if materialize == nil {
		return prompt, false
	}
	results, ready := materialize(ctx, parentSessionID, resume)
	if !ready || !resume.AttachAgentSessionResults(results) {
		return prompt, false
	}
	if !resume.HasRenderableAgentSessionResults() {
		return AutoWakePromptFor(resume), false
	}
	return AutoWakePromptFor(resume), true
}
