package subagentbatch

import (
	"context"
	"strconv"
	"strings"
	"time"
)

// FinalizationPolicy declares whether an obligation blocks the parent turn's
// finalization or only produces a late notification once the turn is done.
// The zero value is treated as required for compatibility with every existing
// batch / child-session / team obligation.
type FinalizationPolicy string

const (
	FinalizationPolicyRequired         FinalizationPolicy = "required"
	FinalizationPolicyDetached         FinalizationPolicy = "detached"
	FinalizationPolicyExplicitFollowup FinalizationPolicy = "explicit_followup"
)

// NormalizeFinalizationPolicy canonicalizes a policy value. Empty and unknown
// values fall back to required: an untyped old obligation must keep blocking
// the parent turn rather than silently becoming detached.
func NormalizeFinalizationPolicy(value FinalizationPolicy) FinalizationPolicy {
	switch FinalizationPolicy(strings.ToLower(strings.TrimSpace(string(value)))) {
	case FinalizationPolicyDetached:
		return FinalizationPolicyDetached
	case FinalizationPolicyExplicitFollowup:
		return FinalizationPolicyExplicitFollowup
	default:
		return FinalizationPolicyRequired
	}
}

// TurnSuspension is the §6.12 parked-turn record: the durable evidence that a
// parent turn handed work to background obligations and parked itself instead
// of blocking. The design names exactly these fields
// {turn_id, session_id, obligation_ids, parked_at, decision_window_until,
// resume_queue}; runtime-only bookkeeping (root scope for the wake plane) is
// carried alongside so a restart can re-enter the same supervision scope.
//
// The record is only meaningful on a durable store: on an in-memory store it
// dies with the process, which is why callers must gate on BatchStore.IsDurable
// before writing it (design §6.13 I9).
type TurnSuspension struct {
	// TurnID identifies the parked parent turn.
	TurnID string
	// EpisodeID identifies the logical episode of the parked turn. Automatic
	// resumes reuse this id; a user follow-up after finalization starts a new
	// episode. Empty is a legacy record and can only be notified, never
	// automatically resumed.
	EpisodeID string
	// SessionID is the parent session that owns the turn.
	SessionID string
	// RootScopeID groups every turn of one supervision scope (normally the
	// session id; kept explicit so a restart re-enters the same wake scope).
	RootScopeID string
	// ObligationIDs are the obligations dispatched before parking. Batch-backed
	// obligations stay bare ids (matching ResumeQueue); child agent sessions
	// dispatched by subagent_spawn carry the AgentSessionObligationPrefix so both
	// kinds share one persisted representation and no schema migration.
	ObligationIDs []string
	// ParkedAt is when the turn parked.
	ParkedAt time.Time
	// DecisionWindowUntil is the escalate-first decision deadline for the
	// parked obligations; zero means "no window recorded".
	DecisionWindowUntil time.Time
	// ResumeQueue holds the wake keys that will drive the resume; ordering is
	// the delivery order and duplicates are preserved.
	ResumeQueue []string
	// ObligationPolicies records a non-required policy per obligation. A
	// missing entry means required, which keeps every existing dispatch path
	// blocking finalization without a schema data migration.
	ObligationPolicies map[string]FinalizationPolicy
	// ResultsConsumed records that the parent run has already received the
	// child-result payload for this park epoch (for example through
	// subagent_wait). Settlement must not clear a child-result obligation before
	// this flag is true, otherwise a deadline/crash between child completion and
	// synthesis could finalize the turn with the results unread.
	//
	// Missing/false is the safe default for newly parked records. A new
	// obligation in the same epoch resets it to false.
	ResultsConsumed bool `json:"results_consumed,omitempty"`
	// SettlementEpoch advances whenever the settled-wake identity must change:
	// a new obligation was appended to the same park episode, or an automatic
	// resume ended without consuming result-bearing obligations. It is folded
	// into the settlement notify key so a wake that was already delivered cannot
	// permanently suppress the next settlement of the same turn.
	SettlementEpoch int `json:"settlement_epoch,omitempty"`
	// ResultsRetryCount bounds automatic re-wakes for the same terminal
	// obligation set whose results are still unconsumed. It prevents both a
	// permanent parked turn and an unbounded auto-resume loop when the parent
	// model repeatedly ends without calling subagent_wait.
	ResultsRetryCount int `json:"results_retry_count,omitempty"`
	// Version is the optimistic-concurrency token read from the durable row and
	// carried into ParkTurnSuspensionVersioned. Zero means "expect no row".
	Version int64 `json:"version,omitempty"`
	// State is the durable parked-turn state machine value. It lives on this
	// row (migration v9); readers must not keep a second projection.
	State TurnState `json:"state,omitempty"`
	// Attempt is the bounded delivery/recovery attempt counter.
	Attempt int `json:"attempt,omitempty"`
	// NextAttemptAt schedules a retry; zero means no scheduled attempt.
	NextAttemptAt time.Time `json:"next_attempt_at,omitempty"`
	// ClaimedBy is the current resume claim key.
	ClaimedBy string `json:"claimed_by,omitempty"`
	// ClaimedAt is when the current claim was taken.
	ClaimedAt time.Time `json:"claimed_at,omitempty"`
	// SubmittedAt is when the resume was proven started.
	SubmittedAt time.Time `json:"submitted_at,omitempty"`
	// ConsumedAt is when the parent consumed the settled results.
	ConsumedAt time.Time `json:"consumed_at,omitempty"`
	// ReportSeq counts delivered partial-completion reports for this park
	// episode; it is part of the delivery dedup key.
	ReportSeq int `json:"report_seq,omitempty"`
	// LastReportAt is when the last partial report was delivered.
	LastReportAt time.Time `json:"last_report_at,omitempty"`
	// ReportedObligationIDs is the durable watermark of terminal obligations
	// already reported, so an edge and the fallback sweep never repeat one.
	ReportedObligationIDs []string `json:"reported_obligation_ids,omitempty"`
}

// MaxUnconsumedSettlementRetries is the bounded automatic retry budget for a
// parked turn whose obligations are terminal but whose child results have not
// been consumed by the parent. A value of 3 leaves room for a transient model
// miss while still stopping a wake loop.
const MaxUnconsumedSettlementRetries = 3

// ResultsRetryExhausted reports whether automatic resume has spent its bounded
// budget while result-bearing child output is still unread. The record stays
// parked on purpose: the next action is an explicit user/host decision, not
// another silent wake. A record with no result-bearing obligation never enters
// this state.
func (t *TurnSuspension) ResultsRetryExhausted() bool {
	if t == nil || !t.HasChildResults() || t.ResultsConsumed {
		return false
	}
	return t.ResultsRetryCount >= MaxUnconsumedSettlementRetries
}

// Clone returns a deep copy so callers cannot mutate stored slices.
func (t *TurnSuspension) Clone() *TurnSuspension {
	if t == nil {
		return nil
	}
	out := *t
	out.EpisodeID = strings.TrimSpace(t.EpisodeID)
	out.ObligationIDs = append([]string(nil), t.ObligationIDs...)
	out.ResumeQueue = append([]string(nil), t.ResumeQueue...)
	out.SettlementEpoch = t.SettlementEpoch
	out.ResultsRetryCount = t.ResultsRetryCount
	out.Version = t.Version
	if len(t.ObligationPolicies) > 0 {
		out.ObligationPolicies = make(map[string]FinalizationPolicy, len(t.ObligationPolicies))
		for id, policy := range t.ObligationPolicies {
			out.ObligationPolicies[id] = NormalizeFinalizationPolicy(policy)
		}
	}
	return &out
}

// SettlementIdentity returns the stable identity of this exact parked result
// segment. It changes on a new park episode and whenever SettlementEpoch
// advances, allowing delayed result-consumption repairs to be rejected.
func (t *TurnSuspension) SettlementIdentity() string {
	if t == nil {
		return ""
	}
	turnID := strings.TrimSpace(t.TurnID)
	episodeID := strings.TrimSpace(t.EpisodeID)
	if turnID == "" || episodeID == "" || t.ParkedAt.IsZero() {
		return ""
	}
	identity := turnID + ":" + episodeID + ":" + strconv.FormatInt(t.ParkedAt.UTC().UnixNano(), 10)
	if t.SettlementEpoch > 0 {
		identity += ":e" + strconv.Itoa(t.SettlementEpoch)
	}
	return identity
}

// normalize trims identifiers and drops empty obligation/queue entries so the
// primary key and the JSON payload cannot disagree on "same record".
func (t *TurnSuspension) normalize() {
	if t == nil {
		return
	}
	t.TurnID = strings.TrimSpace(t.TurnID)
	t.EpisodeID = strings.TrimSpace(t.EpisodeID)
	t.SessionID = strings.TrimSpace(t.SessionID)
	t.RootScopeID = strings.TrimSpace(t.RootScopeID)
	if t.RootScopeID == "" {
		t.RootScopeID = t.SessionID
	}
	t.ObligationIDs = normalizeIDList(t.ObligationIDs)
	t.ResumeQueue = normalizeIDList(t.ResumeQueue)
	if t.SettlementEpoch < 0 {
		t.SettlementEpoch = 0
	}
	if t.ResultsRetryCount < 0 {
		t.ResultsRetryCount = 0
	}
	if t.Version < 0 {
		t.Version = 0
	}
	if len(t.ObligationPolicies) == 0 {
		t.ObligationPolicies = nil
		return
	}
	policies := make(map[string]FinalizationPolicy, len(t.ObligationPolicies))
	for id, policy := range t.ObligationPolicies {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		normalized := NormalizeFinalizationPolicy(policy)
		if normalized == FinalizationPolicyRequired {
			// Required is the implicit default. Keeping it out of the map keeps
			// old and new records byte-identical for existing dispatch paths.
			continue
		}
		policies[id] = normalized
	}
	if len(policies) == 0 {
		t.ObligationPolicies = nil
		return
	}
	t.ObligationPolicies = policies
}

// AppendObligation adds one obligation to the parked record. It returns false
// for an empty or already-present id. A genuinely new obligation starts an
// unconsumed segment and advances the settlement epoch so the next terminal
// settlement cannot be mistaken for the already-delivered previous one.
func (t *TurnSuspension) AppendObligation(obligationID string) bool {
	if t == nil {
		return false
	}
	obligationID = strings.TrimSpace(obligationID)
	if obligationID == "" {
		return false
	}
	for _, existing := range t.ObligationIDs {
		if strings.TrimSpace(existing) == obligationID {
			return false
		}
	}
	if len(normalizeIDList(t.ObligationIDs)) > 0 {
		t.SettlementEpoch++
	}
	t.ObligationIDs = append(t.ObligationIDs, obligationID)
	t.ResultsConsumed = false
	t.ResultsRetryCount = 0
	return true
}

// MarkObligationReengaged records that a triggered follow-up/input handed new
// work to an already-listed child session. The obligation id is unchanged, but
// the parent now owes a new result segment; advance the settlement epoch so the
// prior delivered settlement cannot suppress the next completion.
func (t *TurnSuspension) MarkObligationReengaged(obligationID string) bool {
	if t == nil {
		return false
	}
	obligationID = strings.TrimSpace(obligationID)
	if obligationID == "" {
		return false
	}
	found := false
	for _, existing := range t.ObligationIDs {
		if strings.TrimSpace(existing) == obligationID {
			found = true
			break
		}
	}
	if !found {
		if len(normalizeIDList(t.ObligationIDs)) > 0 {
			t.SettlementEpoch++
		}
		t.ObligationIDs = append(t.ObligationIDs, obligationID)
	} else {
		t.SettlementEpoch++
	}
	t.ResultsConsumed = false
	t.ResultsRetryCount = 0
	return true
}

// PolicyForObligation returns the declared policy for one obligation. Missing
// entries are required, including every obligation written before policies
// existed.
func (t *TurnSuspension) PolicyForObligation(obligationID string) FinalizationPolicy {
	if t == nil {
		return FinalizationPolicyRequired
	}
	obligationID = strings.TrimSpace(obligationID)
	if policy, ok := t.ObligationPolicies[obligationID]; ok {
		return NormalizeFinalizationPolicy(policy)
	}
	return FinalizationPolicyRequired
}

// RequiredObligationIDs returns only the obligations that block finalization.
// Detached / explicit-followup entries stay on the record for evidence but do
// not gate the parent turn.
func (t *TurnSuspension) RequiredObligationIDs() []string {
	if t == nil {
		return nil
	}
	ids := normalizeIDList(t.ObligationIDs)
	if len(ids) == 0 {
		return nil
	}
	required := make([]string, 0, len(ids))
	for _, id := range ids {
		if t.PolicyForObligation(id) != FinalizationPolicyRequired {
			continue
		}
		required = append(required, id)
	}
	return required
}

// HasChildResults reports whether this park epoch owns a result-producing
// obligation (subagent batch or lightweight agent session). Team and background
// job obligations are intentionally excluded: their completion is delivered by
// their own control-plane payload and has no SynthesisPacket contract.
func (t *TurnSuspension) HasChildResults() bool {
	if t == nil {
		return false
	}
	for _, obligationID := range normalizeIDList(t.ObligationIDs) {
		if IsAgentSessionObligation(obligationID) || strings.HasPrefix(obligationID, "batch") {
			return true
		}
	}
	return false
}

func normalizeIDList(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// AgentSessionObligationPrefix marks an obligation backed by a child agent
// session (a lightweight subagent_spawn child) instead of a subagent batch. The
// obligation stays a single string entry so the §6.12 record keeps exactly one
// persisted representation (obligation_ids_json) and needs no schema change;
// readers that only understand batches must skip prefixed ids.
const AgentSessionObligationPrefix = "agent_session:"

// AgentSessionObligationID renders the obligation id for one child session.
func AgentSessionObligationID(sessionID string) string {
	return AgentSessionObligationPrefix + strings.TrimSpace(sessionID)
}

// IsAgentSessionObligation reports whether an obligation id is backed by a
// child agent session.
func IsAgentSessionObligation(obligationID string) bool {
	return strings.HasPrefix(strings.TrimSpace(obligationID), AgentSessionObligationPrefix)
}

// AgentSessionIDFromObligation returns the child session id encoded in an
// agent-session obligation id ("" when the id is batch-backed).
func AgentSessionIDFromObligation(obligationID string) string {
	trimmed := strings.TrimSpace(obligationID)
	if !strings.HasPrefix(trimmed, AgentSessionObligationPrefix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(trimmed, AgentSessionObligationPrefix))
}

// SubjectIDFromObligation maps an obligation id to the supervision subject id
// it gates: batch ids stay as-is; agent-session/team/background-job ids lose
// their transport prefix. Unknown ids are returned trimmed so callers can still
// match a future obligation family without silently dropping it.
func SubjectIDFromObligation(obligationID string) string {
	trimmed := strings.TrimSpace(obligationID)
	switch {
	case IsAgentSessionObligation(trimmed):
		return AgentSessionIDFromObligation(trimmed)
	case IsTeamObligation(trimmed):
		return TeamIDFromObligation(trimmed)
	case IsBackgroundJobObligation(trimmed):
		return BackgroundJobIDFromObligation(trimmed)
	default:
		return trimmed
	}
}

// ObligationAgentSessionIDs lists the child-session obligations in record
// order (batch-backed ids are ignored).
func (t *TurnSuspension) ObligationAgentSessionIDs() []string {
	if t == nil {
		return nil
	}
	obligations := normalizeIDList(t.ObligationIDs)
	if len(obligations) == 0 {
		return nil
	}
	var sessionIDs []string
	for _, obligation := range obligations {
		if sessionID := AgentSessionIDFromObligation(obligation); sessionID != "" {
			sessionIDs = append(sessionIDs, sessionID)
		}
	}
	return sessionIDs
}

// TeamObligationPrefix marks an obligation backed by a durable team run
// (team_run_start) instead of a subagent batch or a child session.
// It follows the same single-string representation as
// AgentSessionObligationPrefix: one persisted form (obligation_ids_json), no
// schema migration, and readers that only understand batches must skip
// prefixed ids.
const TeamObligationPrefix = "team:"

// TeamObligationID renders the obligation id for one team run.
func TeamObligationID(teamID string) string {
	return TeamObligationPrefix + strings.TrimSpace(teamID)
}

// IsTeamObligation reports whether an obligation id is backed by a team run.
func IsTeamObligation(obligationID string) bool {
	return strings.HasPrefix(strings.TrimSpace(obligationID), TeamObligationPrefix)
}

// TeamIDFromObligation returns the team id encoded in a team obligation id
// ("" when the id is batch- or child-session-backed).
func TeamIDFromObligation(obligationID string) string {
	trimmed := strings.TrimSpace(obligationID)
	if !strings.HasPrefix(trimmed, TeamObligationPrefix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(trimmed, TeamObligationPrefix))
}

// ObligationTeamIDs lists the team-run obligations in record order
// (batch- and child-session-backed ids are ignored).
func (t *TurnSuspension) ObligationTeamIDs() []string {
	if t == nil {
		return nil
	}
	obligations := normalizeIDList(t.ObligationIDs)
	if len(obligations) == 0 {
		return nil
	}
	var teamIDs []string
	for _, obligation := range obligations {
		if teamID := TeamIDFromObligation(obligation); teamID != "" {
			teamIDs = append(teamIDs, teamID)
		}
	}
	return teamIDs
}

// BackgroundJobObligationPrefix marks an obligation backed by a durable
// background job (job_start with finalization_policy=required). The job lives
// in the background manager/store, not in the batch table, so the settle and
// resume predicates must ask the host for its durable state. The prefix keeps
// one persisted representation (obligation_ids_json) and prevents a job id from
// being mistaken for a batch id.
const BackgroundJobObligationPrefix = "job:"

// BackgroundJobObligationID renders the obligation id for one background job.
func BackgroundJobObligationID(jobID string) string {
	return BackgroundJobObligationPrefix + strings.TrimSpace(jobID)
}

// IsBackgroundJobObligation reports whether an obligation id is backed by a
// background job.
func IsBackgroundJobObligation(obligationID string) bool {
	return strings.HasPrefix(strings.TrimSpace(obligationID), BackgroundJobObligationPrefix)
}

// BackgroundJobIDFromObligation returns the job id encoded in a job obligation
// id ("" when the id is batch-, child-session-, or team-backed).
func BackgroundJobIDFromObligation(obligationID string) string {
	trimmed := strings.TrimSpace(obligationID)
	if !strings.HasPrefix(trimmed, BackgroundJobObligationPrefix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(trimmed, BackgroundJobObligationPrefix))
}

// ObligationBackgroundJobIDs lists the background-job obligations in record
// order (batch-, child-session-, and team-backed ids are ignored).
func (t *TurnSuspension) ObligationBackgroundJobIDs() []string {
	if t == nil {
		return nil
	}
	obligations := normalizeIDList(t.ObligationIDs)
	if len(obligations) == 0 {
		return nil
	}
	var jobIDs []string
	for _, obligation := range obligations {
		if jobID := BackgroundJobIDFromObligation(obligation); jobID != "" {
			jobIDs = append(jobIDs, jobID)
		}
	}
	return jobIDs
}

// TurnObligationsSettled reports whether every obligation referenced by the
// parked-turn record reached a terminal state, i.e. whether the parked turn may
// end (design §6.12 / EC-E1 "turn 永不结束").
//
// This is the batch-only entry point kept for callers that never write
// child-session obligations; it delegates to TurnObligationsSettledWith with a
// nil resolver (a record carrying agent_session: obligations therefore stays
// parked — conservative, never cleared on a guess). Callers that also park
// subagent_spawn children must pass their durable child-session resolver via the
// With form.
func TurnObligationsSettled(ctx context.Context, store BatchStore, record *TurnSuspension) (bool, error) {
	return TurnObligationsSettledWith(ctx, store, record, nil)
}

// obligationBatchIDs returns the batch ids that gate this parked turn.
// ResumeQueue carries the batch wake keys written by the dispatcher
// (parkBackgroundTurn writes exactly [batch_id]); ObligationIDs[0] is the same
// batch id and only serves as a fallback for records written without a queue.
// ObligationBatchIDs exposes the same list to the abandon executor (EC-E7 /
// EC-C5): abandoning a parked turn must cascade-cancel exactly the obligations
// the settle check reads, so both paths share one resolution rule.
func (t *TurnSuspension) ObligationBatchIDs() []string {
	if t == nil {
		return nil
	}
	if ids := normalizeIDList(t.ResumeQueue); len(ids) > 0 {
		return ids
	}
	obligations := normalizeIDList(t.ObligationIDs)
	if len(obligations) == 0 {
		return nil
	}
	for _, obligation := range obligations {
		// Child-session / team-run obligations are not batches; the fallback
		// exists for batch ids written without a resume queue.
		if IsAgentSessionObligation(obligation) || IsTeamObligation(obligation) || IsBackgroundJobObligation(obligation) {
			continue
		}
		return []string{obligation}
	}
	return nil
}
