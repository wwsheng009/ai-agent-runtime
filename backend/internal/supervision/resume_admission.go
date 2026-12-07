package supervision

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// ErrResumeClaimFenceLost reports that a terminal claim transition used a
// stale fencing version or observed a claim that is no longer live.
var ErrResumeClaimFenceLost = errors.New("resume claim fencing token is no longer current")

// ResumeAdmissionDecision is the host-neutral answer to "may this wake start a
// model turn for the parent?". Only ResumeSameParkedTurn authorizes an
// automatic continuation; every late/detached/stale settlement is notification
// only.
type ResumeAdmissionDecision string

const (
	ResumeSameParkedTurn ResumeAdmissionDecision = "resume_same_parked_turn"
	NotifyOnly           ResumeAdmissionDecision = "notify_only"
	RejectStale          ResumeAdmissionDecision = "reject_stale"
	RetryAdmission       ResumeAdmissionDecision = "retry_admission"
	// ResumeLegacy is a P0 compatibility bridge for non-terminal supervision
	// wakes that do not carry a policy yet (progress/approval/self-check). P1
	// removes it once every automatic entry point declares a policy.
	ResumeLegacy ResumeAdmissionDecision = "resume_legacy"
)

// ParentTurnState is the durable logical state used by admission.
type ParentTurnState string

const (
	ParentTurnRunning   ParentTurnState = "running"
	ParentTurnParked    ParentTurnState = "parked"
	ParentTurnFinalized ParentTurnState = "finalized"
	ParentTurnCanceled  ParentTurnState = "canceled"
	ParentTurnUnknown   ParentTurnState = "unknown"
)

// ParentTurnSnapshot is the host-provided durable view of one parent session.
// It intentionally contains only scalar identity/phase fields so both CLI and
// API adapters can build it from their existing runtime state stores.
type ParentTurnSnapshot struct {
	SessionID          string
	Status             string
	CurrentTurnID      string
	CurrentEpisodeID   string
	SuspendedTurnID    string
	SuspendedEpisodeID string
	FinalizedTurnID    string
	FinalizedEpisodeID string
	Phase              ParentTurnState
}

// WakeIdentity returns the logical turn/episode an attention wake should carry.
// It is used by approval projections, which are not settlement wakes but still
// must not route by "idle" alone. The phase selects the authoritative pair;
// unknown legacy state falls back in current -> suspended -> finalized order.
func (s *ParentTurnSnapshot) WakeIdentity() (turnID, episodeID string) {
	if s == nil {
		return "", ""
	}
	switch normalizeParentTurnState(s.Phase) {
	case ParentTurnParked:
		return firstNonEmptyString(s.SuspendedTurnID, s.CurrentTurnID, s.FinalizedTurnID),
			firstNonEmptyString(s.SuspendedEpisodeID, s.CurrentEpisodeID, s.FinalizedEpisodeID)
	case ParentTurnFinalized, ParentTurnCanceled:
		return firstNonEmptyString(s.FinalizedTurnID, s.CurrentTurnID, s.SuspendedTurnID),
			firstNonEmptyString(s.FinalizedEpisodeID, s.CurrentEpisodeID, s.SuspendedEpisodeID)
	case ParentTurnRunning:
		return firstNonEmptyString(s.CurrentTurnID, s.SuspendedTurnID, s.FinalizedTurnID),
			firstNonEmptyString(s.CurrentEpisodeID, s.SuspendedEpisodeID, s.FinalizedEpisodeID)
	default:
		return firstNonEmptyString(s.CurrentTurnID, s.SuspendedTurnID, s.FinalizedTurnID),
			firstNonEmptyString(s.CurrentEpisodeID, s.SuspendedEpisodeID, s.FinalizedEpisodeID)
	}
}

// AdoptSuspension projects the durable §6.12 parked-turn record onto this
// runtime-state snapshot. The suspension ledger is the source of truth; the
// RuntimeState fields are a cache written at run finalization. A suspension can
// land after that cache was finalized (the dispatch-before-park race), so every
// admission/read path must be able to recover Parked from the ledger instead of
// treating the stale cache as authoritative.
//
// A busy runtime state always wins: an actually executing/approval-blocked turn
// must not be reclassified as parked by a late record. An existing different
// suspension also wins, so an older record cannot steal a newer parked turn.
// The FinalizedTurnID marker is intentionally left intact; admission treats an
// explicit matching suspension as stronger evidence than an older finalization
// marker.
func (s *ParentTurnSnapshot) AdoptSuspension(record *subagentbatch.TurnSuspension) bool {
	if s == nil || record == nil {
		return false
	}
	turnID := strings.TrimSpace(record.TurnID)
	if turnID == "" || isBusyRuntimeStatus(s.Status) {
		return false
	}
	currentTurnID := strings.TrimSpace(s.CurrentTurnID)
	suspendedTurnID := strings.TrimSpace(s.SuspendedTurnID)
	finalizedTurnID := strings.TrimSpace(s.FinalizedTurnID)
	if suspendedTurnID != "" && suspendedTurnID != turnID {
		return false
	}
	if suspendedTurnID == "" && currentTurnID != "" && currentTurnID != turnID && finalizedTurnID != turnID {
		return false
	}
	if currentTurnID == turnID {
		// The parked turn has no executing run: keep the identity in the
		// suspended fields only, matching the actor's finalization contract.
		s.CurrentTurnID = ""
		s.CurrentEpisodeID = ""
	}
	s.SuspendedTurnID = turnID
	if episodeID := strings.TrimSpace(record.EpisodeID); episodeID != "" {
		s.SuspendedEpisodeID = episodeID
	}
	s.Phase = ParentTurnParked
	return true
}

// ParentTurnStateResolver reads the parent session's durable turn snapshot.
// Returning an error keeps the wake durable (RetryAdmission); it never falls
// back to "idle means resumable".
type ParentTurnStateResolver interface {
	ResolveParentTurn(ctx context.Context, sessionID string) (*ParentTurnSnapshot, error)
}

// ParentTurnSnapshotFunc adapts a host callback to ParentTurnStateResolver.
type ParentTurnSnapshotFunc func(ctx context.Context, sessionID string) (*ParentTurnSnapshot, error)

func (f ParentTurnSnapshotFunc) ResolveParentTurn(ctx context.Context, sessionID string) (*ParentTurnSnapshot, error) {
	if f == nil {
		return nil, fmt.Errorf("parent turn snapshot resolver is nil")
	}
	return f(ctx, sessionID)
}

// ResumeAdmissionInput is the durable identity of one wake.
type ResumeAdmissionInput struct {
	RootScopeID        string
	ParentSessionID    string
	ParentTurnID       string
	ParentEpisodeID    string
	ObligationID       string
	SettlementID       string
	SettlementCohortID string
	FinalizationPolicy string
	WakeID             string
	EventKind          string
	WakeReason         string
}

// ResumeAdmissionInputFromWake projects the durable wake row into the shared
// admission input. It is the one conversion used by both CLI and API paths.
func ResumeAdmissionInputFromWake(w WakePending) ResumeAdmissionInput {
	return normalizeResumeAdmissionInput(ResumeAdmissionInput{
		RootScopeID:        w.RootScopeID,
		ParentSessionID:    w.TargetParentSessionID,
		ParentTurnID:       firstNonEmptyString(strings.TrimSpace(w.ParentTurnID), strings.TrimSpace(w.TurnID)),
		ParentEpisodeID:    w.ParentEpisodeID,
		ObligationID:       w.ObligationID,
		SettlementID:       w.SettlementID,
		SettlementCohortID: w.SettlementCohortID,
		FinalizationPolicy: w.FinalizationPolicy,
		WakeID:             w.WakeID,
		EventKind:          w.EventKind,
		WakeReason:         w.WakeReason,
	})
}

// ResumeAdmissionResult includes the normalized identity and an optional
// suspension snapshot used by the delivery path.
type ResumeAdmissionResult struct {
	Decision            ResumeAdmissionDecision
	Reason              string
	Input               ResumeAdmissionInput
	Suspension          *subagentbatch.TurnSuspension
	RequiredObligations []string
	ClaimKey            string
}

// ResumeAdmissionConfig wires the shared admission service. Hosts must use the
// same service for CLI and API; only the parent-state adapter and delivery
// callback differ.
type ResumeAdmissionConfig struct {
	Suspensions    subagentbatch.BatchStore
	ParentStates   ParentTurnStateResolver
	AgentSessions  subagentbatch.AgentSessionObligationResolver
	Teams          subagentbatch.TeamObligationResolver
	BackgroundJobs subagentbatch.BackgroundJobObligationResolver
	Now            func() time.Time
	// ClaimStaleAfter bounds how long a `claimed` settlement may remain
	// unresolved before recovery converges it to submitted. Zero uses 5m.
	ClaimStaleAfter time.Duration
}

// ResumeClaimRecoveryResult is the evidence-aware recovery breakdown. Pending
// rows stay claimed and remain queryable; they are not counted as converged.
type ResumeClaimRecoveryResult struct {
	Submitted   int
	Unsubmitted int
	Pending     int
	Unknown     int
}

// Converged reports how many stale rows reached a durable decision.
func (r ResumeClaimRecoveryResult) Converged() int {
	return r.Submitted + r.Unsubmitted + r.Unknown
}

// ResumeAdmissionService is the single decision point for automatic resumes.
type ResumeAdmissionService struct {
	suspensions     subagentbatch.BatchStore
	parentStates    ParentTurnStateResolver
	agentSessions   subagentbatch.AgentSessionObligationResolver
	teams           subagentbatch.TeamObligationResolver
	backgroundJobs  subagentbatch.BackgroundJobObligationResolver
	now             func() time.Time
	claimStaleAfter time.Duration
}

func NewResumeAdmissionService(cfg ResumeAdmissionConfig) *ResumeAdmissionService {
	now := cfg.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	staleAfter := cfg.ClaimStaleAfter
	if staleAfter <= 0 {
		staleAfter = 5 * time.Minute
	}
	return &ResumeAdmissionService{
		suspensions:     cfg.Suspensions,
		parentStates:    cfg.ParentStates,
		agentSessions:   cfg.AgentSessions,
		teams:           cfg.Teams,
		backgroundJobs:  cfg.BackgroundJobs,
		now:             now,
		claimStaleAfter: staleAfter,
	}
}

// RecoverStaleClaims converges claims stuck in `claimed` past the configured
// lease.
func (s *ResumeAdmissionService) RecoverStaleClaims(ctx context.Context) (int64, error) {
	result, err := s.RecoverStaleClaimsDetailed(ctx)
	return int64(result.Converged()), err
}

// RecoverStaleClaimsDetailed reaps stale projection claims. A turn whose parent
// snapshot proves the resume started becomes submitted; every other stale claim
// returns to wake_ready so the next sweep can retry it.
func (s *ResumeAdmissionService) RecoverStaleClaimsDetailed(ctx context.Context) (ResumeClaimRecoveryResult, error) {
	projection, ok := s.projection()
	if !ok {
		return ResumeClaimRecoveryResult{}, nil
	}
	cutoff := s.clock().Add(-s.claimStaleAfter)
	stale, err := projection.ListExpiredLeases(ctx, cutoff, 1000)
	if err != nil {
		return ResumeClaimRecoveryResult{}, err
	}
	result := ResumeClaimRecoveryResult{}
	for _, row := range stale {
		if row == nil || strings.TrimSpace(row.LeaseOwner) == "" {
			continue
		}
		submitted := s.resumeStarted(ctx, row.SessionID, row.TurnID)
		var applied bool
		var markErr error
		if submitted {
			applied, markErr = projection.MarkTurnRunning(ctx, row.SessionID, row.TurnID, row.LeaseOwner, s.clock())
		} else {
			applied, markErr = projection.ReleaseTurnLease(ctx, row.SessionID, row.TurnID, row.LeaseOwner, s.clock())
		}
		if markErr != nil {
			return result, markErr
		}
		if !applied {
			continue
		}
		if submitted {
			result.Submitted++
		} else {
			result.Unsubmitted++
		}
	}
	return result, nil
}

func (s *ResumeAdmissionService) resumeStarted(ctx context.Context, sessionID, turnID string) bool {
	if s == nil || s.parentStates == nil {
		return false
	}
	snapshot, err := s.parentStates.ResolveParentTurn(ctx, sessionID)
	if err != nil || snapshot == nil {
		return false
	}
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		return false
	}
	return strings.TrimSpace(snapshot.CurrentTurnID) == turnID ||
		strings.TrimSpace(snapshot.FinalizedTurnID) == turnID
}

// PruneClaims removes terminal claim history older than the retention window.
// It is safe to call from host maintenance; claimed rows are never removed.
// PruneClaims is a no-op: settled parked-turn rows are deleted with the turn,
// so there is no separate terminal claim history to retain.
func (s *ResumeAdmissionService) PruneClaims(context.Context) (int64, error) {
	return 0, nil
}

// Evaluate applies the admission matrix without consuming the claim. Claim is a
// separate CAS step so a budget-deferred wake does not burn the settlement.
func (s *ResumeAdmissionService) Evaluate(ctx context.Context, in ResumeAdmissionInput) (ResumeAdmissionResult, error) {
	in = normalizeResumeAdmissionInput(in)
	result := ResumeAdmissionResult{Input: in, Decision: NotifyOnly}
	policy := normalizeAdmissionPolicy(in.FinalizationPolicy)
	turnIdentityProvided := strings.TrimSpace(in.ParentTurnID) != ""
	episodeIdentityProvided := strings.TrimSpace(in.ParentEpisodeID) != ""

	if policy == string(subagentbatch.FinalizationPolicyDetached) ||
		policy == string(subagentbatch.FinalizationPolicyExplicitFollowup) {
		result.Reason = "policy_not_resumable"
		return result, nil
	}

	// Non-terminal legacy wakes have three distinct families:
	//   - approval: attention wake, requires a durable parent turn identity;
	//   - progress/wait-feedback: bounded, explicitly legacy idle behavior;
	//   - unknown: no identity means notification-only.
	if policy == "" && !isTerminalAdmissionWake(in) {
		return s.evaluateLegacyNonTerminalAdmission(ctx, in)
	}

	if s == nil {
		result.Decision = RetryAdmission
		result.Reason = "admission_service_unwired"
		return result, nil
	}
	if s.parentStates == nil {
		result.Decision = RetryAdmission
		result.Reason = "parent_state_resolver_unwired"
		return result, nil
	}
	snapshot, err := s.parentStates.ResolveParentTurn(ctx, in.ParentSessionID)
	if err != nil {
		result.Decision = RetryAdmission
		result.Reason = "parent_state_unreadable"
		return result, nil
	}
	if snapshot == nil {
		result.Decision = RetryAdmission
		result.Reason = "parent_state_missing"
		return result, nil
	}
	if isBusyRuntimeStatus(snapshot.Status) {
		result.Decision = RetryAdmission
		result.Reason = "parent_turn_busy"
		return result, nil
	}
	// Phase is the host adapter's reconciled view. Hosts that can recover a
	// late suspension from the ledger project Phase=Parked before calling
	// admission (see ParentTurnSnapshot.AdoptSuspension); a snapshot that still
	// says finalized/canceled is an explicit "do not resurrect" decision. This
	// check intentionally precedes the suspension-store wiring check so a
	// finalized parent consumes the late wake as notification-only even on a
	// partial host.
	if phase := normalizeParentTurnState(snapshot.Phase); phase == ParentTurnFinalized || phase == ParentTurnCanceled {
		result.Reason = "parent_turn_" + string(phase)
		return result, nil
	}
	if s.suspensions == nil {
		result.Decision = RetryAdmission
		result.Reason = "suspension_store_unwired"
		return result, nil
	}
	record, resolveReason, err := s.resolveSuspension(ctx, in)
	if err != nil {
		result.Decision = RetryAdmission
		result.Reason = "suspension_unreadable"
		return result, nil
	}
	if record == nil {
		result.Reason = resolveReason
		return result, nil
	}
	if in.ParentTurnID == "" {
		in.ParentTurnID = strings.TrimSpace(record.TurnID)
		result.Input.ParentTurnID = in.ParentTurnID
	}
	if in.ParentEpisodeID == "" {
		if turnIdentityProvided && !episodeIdentityProvided {
			// The wake named a turn but no episode: that is a legacy/pre-identity
			// wake and must not be upgraded from whatever episode is parked now.
			result.Reason = "missing_parent_episode_identity"
			return result, nil
		}
		in.ParentEpisodeID = strings.TrimSpace(record.EpisodeID)
		result.Input.ParentEpisodeID = in.ParentEpisodeID
	}
	if strings.TrimSpace(in.SettlementCohortID) == "" && !record.ParkedAt.IsZero() {
		in.SettlementCohortID = settlementIdentity(record, record.ParkedAt.UTC().UnixNano())
		result.Input.SettlementCohortID = in.SettlementCohortID
	}
	if strings.TrimSpace(in.SettlementID) == "" {
		in.SettlementID = in.SettlementCohortID
		result.Input.SettlementID = in.SettlementID
	}
	if strings.TrimSpace(record.EpisodeID) == "" {
		result.Reason = "legacy_suspension_without_episode"
		return result, nil
	}
	if in.ParentEpisodeID == "" {
		result.Reason = "missing_parent_episode_identity"
		return result, nil
	}
	if in.ParentEpisodeID != strings.TrimSpace(record.EpisodeID) {
		result.Decision = RejectStale
		result.Reason = "episode_mismatch"
		return result, nil
	}
	if finalized := strings.TrimSpace(snapshot.FinalizedTurnID); finalized != "" && finalized == in.ParentTurnID &&
		strings.TrimSpace(snapshot.SuspendedTurnID) != in.ParentTurnID {
		finalizedEpisode := strings.TrimSpace(snapshot.FinalizedEpisodeID)
		if finalizedEpisode == "" || in.ParentEpisodeID == "" || finalizedEpisode == in.ParentEpisodeID {
			result.Reason = "parent_turn_finalized"
			return result, nil
		}
	}
	required := record.RequiredObligationIDs()
	result.Suspension = record
	result.RequiredObligations = required
	if len(required) == 0 {
		result.Reason = "no_required_obligations"
		return result, nil
	}
	requiredRecord := record.Clone()
	requiredRecord.ObligationIDs = required
	requiredSet := make(map[string]bool, len(required))
	for _, id := range required {
		requiredSet[id] = true
	}
	requiredRecord.ObligationIDs = nil
	for _, id := range record.ObligationIDs {
		if requiredSet[strings.TrimSpace(id)] {
			requiredRecord.ObligationIDs = append(requiredRecord.ObligationIDs, id)
		}
	}
	settled, err := subagentbatch.TurnObligationsAllTerminalWithResolvers(ctx, s.suspensions, requiredRecord, subagentbatch.ObligationResolvers{
		AgentSessions:  s.agentSessions,
		Teams:          s.teams,
		BackgroundJobs: s.backgroundJobs,
	})
	if err != nil {
		result.Decision = RetryAdmission
		result.Reason = "obligations_unreadable"
		return result, nil
	}
	if !settled {
		result.Decision = RetryAdmission
		result.Reason = "required_obligations_pending"
		return result, nil
	}
	if snapshot.SuspendedTurnID == "" || strings.TrimSpace(snapshot.SuspendedTurnID) != in.ParentTurnID {
		result.Decision = RetryAdmission
		result.Reason = "parent_not_parked_for_turn"
		return result, nil
	}
	if suspendedEpisode := strings.TrimSpace(snapshot.SuspendedEpisodeID); suspendedEpisode != "" &&
		suspendedEpisode != in.ParentEpisodeID {
		result.Decision = RejectStale
		result.Reason = "runtime_episode_mismatch"
		return result, nil
	}
	result.ClaimKey = DeriveResumeClaimKey(in.ParentSessionID, in.ParentTurnID, in.ParentEpisodeID, in.SettlementCohortID, in.SettlementID)
	if s.turnAlreadyResumed(ctx, in) {
		result.Decision = NotifyOnly
		result.Reason = "settlement_already_submitted"
		return result, nil
	}
	claim, claimErr := s.getClaim(ctx, result.ClaimKey)
	if claimErr != nil {
		result.Decision = RetryAdmission
		result.Reason = "resume_claim_unreadable"
		return result, nil
	}
	if claim != nil {
		switch claim.State {
		case ResumeClaimStateSubmitted:
			result.Decision = NotifyOnly
			result.Reason = "settlement_already_submitted"
			return result, nil
		case ResumeClaimStateClaimed:
			result.Decision = RetryAdmission
			result.Reason = "settlement_claimed"
			return result, nil
		}
	}
	result.Decision = ResumeSameParkedTurn
	result.Reason = "matching_parked_episode"
	return result, nil
}

// resolveSuspension finds the parked turn for a wake. The wake normally carries
// the turn explicitly; older host projections only carry the obligation/batch
// id, so admission derives the unique owning suspension from that durable
// relation. Ambiguity is retryable, never guessed.
func (s *ResumeAdmissionService) resolveSuspension(ctx context.Context, in ResumeAdmissionInput) (*subagentbatch.TurnSuspension, string, error) {
	if s == nil || s.suspensions == nil {
		return nil, "suspension_store_unwired", nil
	}
	if turnID := strings.TrimSpace(in.ParentTurnID); turnID != "" {
		record, ok, err := s.suspensions.GetTurnSuspension(ctx, in.ParentSessionID, turnID)
		if err != nil {
			return nil, "suspension_unreadable", err
		}
		if !ok || record == nil {
			return nil, "no_matching_parked_turn", nil
		}
		if obligationID := strings.TrimSpace(in.ObligationID); obligationID != "" && !suspensionHasObligation(record, obligationID) {
			return nil, "obligation_not_in_parked_turn", nil
		}
		return record, "", nil
	}
	obligationID := strings.TrimSpace(in.ObligationID)
	if obligationID == "" {
		return nil, "missing_parent_turn_identity", nil
	}
	records, err := s.suspensions.ListTurnSuspensions(ctx, in.ParentSessionID)
	if err != nil {
		return nil, "suspension_unreadable", err
	}
	var matched *subagentbatch.TurnSuspension
	for _, record := range records {
		if record == nil || !suspensionHasObligation(record, obligationID) {
			continue
		}
		if matched != nil && matched.TurnID != record.TurnID {
			return nil, "ambiguous_parked_turn", fmt.Errorf("obligation %s belongs to multiple parked turns", obligationID)
		}
		matched = record
	}
	if matched == nil {
		return nil, "no_matching_parked_turn", nil
	}
	return matched, "", nil
}

func suspensionHasObligation(record *subagentbatch.TurnSuspension, obligationID string) bool {
	if record == nil {
		return false
	}
	obligationID = strings.TrimSpace(obligationID)
	if obligationID == "" {
		return false
	}
	candidates := []string{
		obligationID,
		subagentbatch.AgentSessionObligationID(obligationID),
		subagentbatch.TeamObligationID(obligationID),
		subagentbatch.BackgroundJobObligationID(obligationID),
	}
	for _, existing := range record.ObligationIDs {
		for _, candidate := range candidates {
			if strings.TrimSpace(existing) == candidate {
				return true
			}
		}
	}
	return false
}

// Claim wins the durable exactly-once boundary for one settlement. A false
// return means another process/attempt already claimed or submitted it.
func (s *ResumeAdmissionService) Claim(ctx context.Context, result ResumeAdmissionResult) (ResumeClaim, bool, error) {
	if result.Decision != ResumeSameParkedTurn {
		return ResumeClaim{}, false, nil
	}
	// S8 fence: the projection is written on submit/release/consume and is
	// consulted before the legacy claim row. Once the turn is submitted or its
	// results consumed, no replayed wake may claim it again.
	if s.turnAlreadyResumed(ctx, result.Input) {
		return ResumeClaim{}, false, nil
	}
	claimKey := strings.TrimSpace(result.ClaimKey)
	if claimKey == "" {
		claimKey = DeriveResumeClaimKey(result.Input.ParentSessionID, result.Input.ParentTurnID, result.Input.ParentEpisodeID, result.Input.SettlementCohortID, result.Input.SettlementID)
	}
	claim := ResumeClaim{
		ClaimKey:           claimKey,
		RootScopeID:        result.Input.RootScopeID,
		ParentSessionID:    result.Input.ParentSessionID,
		ParentTurnID:       result.Input.ParentTurnID,
		ParentEpisodeID:    result.Input.ParentEpisodeID,
		SettlementID:       result.Input.SettlementID,
		SettlementCohortID: result.Input.SettlementCohortID,
		State:              ResumeClaimStateClaimed,
		ClaimedAt:          s.clock(),
	}
	projection, ok := s.projection()
	if !ok {
		return ResumeClaim{}, false, fmt.Errorf("resume admission requires a parked-turn projection")
	}
	current, found, err := projection.GetTurn(ctx, claim.ParentSessionID, claim.ParentTurnID)
	if err != nil || !found || current == nil {
		return ResumeClaim{}, false, err
	}
	_, won, err := projection.TryLeaseTurn(
		ctx, claim.ParentSessionID, claim.ParentTurnID, claimKey, current.Version,
		claim.ClaimedAt, claim.ClaimedAt.Add(s.claimStaleAfter),
	)
	if err != nil || !won {
		return ResumeClaim{}, false, err
	}
	claim.Version = 1
	claim.DeliveryAttempt = 1
	return claim, true, nil
}

func (s *ResumeAdmissionService) projection() (subagentbatch.TurnStateStore, bool) {
	if s == nil || s.suspensions == nil {
		return nil, false
	}
	projection, ok := s.suspensions.(subagentbatch.TurnStateStore)
	return projection, ok
}

func (s *ResumeAdmissionService) MarkSubmitted(ctx context.Context, claim ResumeClaim, _ string) error {
	if s == nil {
		return nil
	}
	projection, ok := s.projection()
	if !ok {
		return ErrResumeClaimFenceLost
	}
	won, err := projection.MarkTurnRunning(ctx, claim.ParentSessionID, claim.ParentTurnID, claim.ClaimKey, s.clock())
	if err != nil {
		return err
	}
	if !won {
		return ErrResumeClaimFenceLost
	}
	return nil
}

// resumeClaimModelTurnID records the logical turn the resume belongs to. The
// wake IDs are only an audit fallback for legacy claims without a turn id.
func resumeClaimModelTurnID(claim ResumeClaim, fallback string) string {
	if turnID := strings.TrimSpace(claim.ParentTurnID); turnID != "" {
		return turnID
	}
	return strings.TrimSpace(fallback)
}

// ClaimRenewInterval returns the heartbeat cadence for a live claimed row. It
// stays well inside ClaimStaleAfter so a slow model turn is never mistaken for
// a crashed delivery; short test/configuration windows get a proportionally
// short (but non-zero) interval.
func (s *ResumeAdmissionService) ClaimRenewInterval() time.Duration {
	if s == nil || s.claimStaleAfter <= 0 {
		return time.Minute
	}
	interval := s.claimStaleAfter / 3
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	if interval >= s.claimStaleAfter {
		interval = s.claimStaleAfter / 2
		if interval <= 0 {
			interval = s.claimStaleAfter
		}
	}
	return interval
}

// RenewClaim refreshes the lease timestamp of a claimed settlement while its
// delivery is still in flight. Renewal advances the fencing version and returns
// the new claim token; callers must use that returned claim for every later
// MarkSubmitted/Release operation. A claim that already moved to
// submitted/released reports false.
func (s *ResumeAdmissionService) RenewClaim(ctx context.Context, claim ResumeClaim) (ResumeClaim, bool, error) {
	if s == nil {
		return ResumeClaim{}, false, nil
	}
	projection, ok := s.projection()
	if !ok {
		return ResumeClaim{}, false, nil
	}
	at := s.clock()
	won, err := projection.RenewTurnLease(ctx, claim.ParentSessionID, claim.ParentTurnID, claim.ClaimKey, at.Add(s.claimStaleAfter))
	if err != nil || !won {
		return ResumeClaim{}, false, err
	}
	claim.ClaimedAt = at
	claim.Version++
	return claim, true, nil
}

func (s *ResumeAdmissionService) Release(ctx context.Context, claim ResumeClaim) error {
	if s == nil {
		return nil
	}
	projection, ok := s.projection()
	if !ok {
		return nil
	}
	won, err := projection.ReleaseTurnLease(ctx, claim.ParentSessionID, claim.ParentTurnID, claim.ClaimKey, s.clock())
	if err != nil {
		return err
	}
	if !won {
		return ErrResumeClaimFenceLost
	}
	return nil
}

// turnAlreadyResumed reports whether the suspension row proves this turn was
// already submitted or consumed. A missing store stays permissive so
// in-memory paths keep their current behavior.
func (s *ResumeAdmissionService) turnAlreadyResumed(ctx context.Context, input ResumeAdmissionInput) bool {
	if s == nil || s.suspensions == nil {
		return false
	}
	sessionID := strings.TrimSpace(input.ParentSessionID)
	turnID := strings.TrimSpace(input.ParentTurnID)
	if sessionID == "" || turnID == "" {
		return false
	}
	record, found, err := s.suspensions.GetTurnSuspension(ctx, sessionID, turnID)
	if err != nil || !found || record == nil {
		return false
	}
	if !record.ResumedAt.IsZero() {
		return true
	}
	return record.Status == subagentbatch.TurnStatusRunning
}

func (s *ResumeAdmissionService) getClaim(ctx context.Context, claimKey string) (*ResumeClaim, error) {
	claimKey = strings.TrimSpace(claimKey)
	if claimKey == "" {
		return nil, nil
	}
	if s == nil {
		return nil, nil
	}
	projection, ok := s.projection()
	if !ok {
		return nil, nil
	}
	row, found, err := projection.GetTurnClaim(ctx, claimKey)
	if err != nil || !found || row == nil {
		return nil, err
	}
	state := ResumeClaimStateClaimed
	if !row.ResumedAt.IsZero() {
		state = ResumeClaimStateSubmitted
	}
	claim := &ResumeClaim{
		ClaimKey:        claimKey,
		RootScopeID:     row.RootScopeID,
		ParentSessionID: row.SessionID,
		ParentTurnID:    row.TurnID,
		ParentEpisodeID: row.EpisodeID,
		State:           state,
		ClaimedAt:       row.LeaseUntil,
		DeliveryAttempt: row.Attempt,
		Version:         1,
	}
	if !row.ResumedAt.IsZero() {
		submittedAt := row.ResumedAt
		claim.SubmittedAt = &submittedAt
	}
	return claim, nil
}

// LookupClaim returns a snapshot of the durable settlement claim for recovery
// code that reconciles a wake's pre-acceptance fence. A missing claim is not
// evidence either way and must remain ambiguous.
func (s *ResumeAdmissionService) LookupClaim(ctx context.Context, claimKey string) (*ResumeClaim, error) {
	return s.getClaim(ctx, claimKey)
}

func (s *ResumeAdmissionService) clock() time.Time {
	if s != nil && s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

// DeriveResumeClaimKey is the stable exactly-once key for one settlement
// cohort. Several wake sources (critical lifecycle + settlement sweep) for the
// same parked epoch share the cohort and therefore the same claim. A later park
// epoch in the same episode has a new cohort and may resume again. Without a
// cohort the episode itself is the fallback, which is the conservative
// one-resume-per-episode behavior for legacy records.
func DeriveResumeClaimKey(sessionID, turnID, episodeID, cohortID, settlementID string) string {
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	episodeID = strings.TrimSpace(episodeID)
	cohortID = strings.TrimSpace(cohortID)
	settlementID = strings.TrimSpace(settlementID)
	if sessionID == "" || turnID == "" || episodeID == "" {
		return ""
	}
	parts := []string{sessionID, turnID, episodeID}
	if cohortID != "" {
		parts = append(parts, cohortID)
	} else if settlementID != "" {
		parts = append(parts, settlementID)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return "rc-" + hex.EncodeToString(sum[:16])
}

func normalizeResumeAdmissionInput(in ResumeAdmissionInput) ResumeAdmissionInput {
	in.RootScopeID = strings.TrimSpace(in.RootScopeID)
	in.ParentSessionID = strings.TrimSpace(in.ParentSessionID)
	in.ParentTurnID = strings.TrimSpace(in.ParentTurnID)
	in.ParentEpisodeID = strings.TrimSpace(in.ParentEpisodeID)
	in.ObligationID = strings.TrimSpace(in.ObligationID)
	in.SettlementID = strings.TrimSpace(in.SettlementID)
	in.SettlementCohortID = strings.TrimSpace(in.SettlementCohortID)
	in.FinalizationPolicy = normalizeAdmissionPolicy(in.FinalizationPolicy)
	in.WakeID = strings.TrimSpace(in.WakeID)
	in.EventKind = strings.TrimSpace(in.EventKind)
	in.WakeReason = strings.TrimSpace(in.WakeReason)
	return in
}

func normalizeAdmissionPolicy(policy string) string {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case string(subagentbatch.FinalizationPolicyDetached):
		return string(subagentbatch.FinalizationPolicyDetached)
	case string(subagentbatch.FinalizationPolicyExplicitFollowup), "explicit-followup":
		return string(subagentbatch.FinalizationPolicyExplicitFollowup)
	case "":
		return ""
	default:
		return string(subagentbatch.FinalizationPolicyRequired)
	}
}

func normalizeParentTurnState(state ParentTurnState) ParentTurnState {
	switch ParentTurnState(strings.ToLower(strings.TrimSpace(string(state)))) {
	case ParentTurnRunning:
		return ParentTurnRunning
	case ParentTurnParked:
		return ParentTurnParked
	case ParentTurnFinalized:
		return ParentTurnFinalized
	case ParentTurnCanceled:
		return ParentTurnCanceled
	default:
		return ParentTurnUnknown
	}
}

func isBusyRuntimeStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "waiting_approval", "waiting_input", "rewinding":
		return true
	default:
		return false
	}
}

func (s *ResumeAdmissionService) evaluateLegacyNonTerminalAdmission(ctx context.Context, in ResumeAdmissionInput) (ResumeAdmissionResult, error) {
	result := ResumeAdmissionResult{Input: in, Decision: NotifyOnly}
	if isApprovalAdmissionWake(in) {
		return s.evaluateApprovalAdmission(ctx, in)
	}

	var snapshot *ParentTurnSnapshot
	if s != nil && s.parentStates != nil {
		resolved, err := s.parentStates.ResolveParentTurn(ctx, in.ParentSessionID)
		if err != nil {
			// An unreadable parent state must not be treated as an idle
			// invitation for a progress turn.
			result.Decision = RetryAdmission
			result.Reason = "parent_state_unreadable"
			return result, nil
		}
		snapshot = resolved
		if snapshot != nil {
			switch normalizeParentTurnState(snapshot.Phase) {
			case ParentTurnFinalized, ParentTurnCanceled:
				result.Reason = "parent_turn_finalized"
				return result, nil
			}
			if isBusyRuntimeStatus(snapshot.Status) {
				result.Decision = RetryAdmission
				result.Reason = "parent_turn_busy"
				return result, nil
			}
			if finalized := strings.TrimSpace(snapshot.FinalizedTurnID); finalized != "" &&
				finalized == strings.TrimSpace(in.ParentTurnID) {
				result.Reason = "parent_turn_finalized"
				return result, nil
			}
		}
	}

	if !isProgressAdmissionWake(in) {
		if strings.TrimSpace(in.ParentTurnID) == "" || strings.TrimSpace(in.ParentEpisodeID) == "" {
			result.Reason = "legacy_non_terminal_missing_identity"
			return result, nil
		}
		if snapshot == nil {
			result.Reason = "parent_state_missing"
			return result, nil
		}
		if approvalIdentityMatches(in.ParentTurnID, in.ParentEpisodeID, snapshot.SuspendedTurnID, snapshot.SuspendedEpisodeID) {
			result.Decision = ResumeLegacy
			result.Reason = "legacy_non_terminal"
			return result, nil
		}
		if approvalIdentityMatches(in.ParentTurnID, in.ParentEpisodeID, snapshot.CurrentTurnID, snapshot.CurrentEpisodeID) {
			result.Decision = RetryAdmission
			result.Reason = "legacy_turn_in_flight"
			return result, nil
		}
		if approvalIdentityMatches(in.ParentTurnID, in.ParentEpisodeID, snapshot.FinalizedTurnID, snapshot.FinalizedEpisodeID) {
			result.Reason = "parent_turn_finalized"
			return result, nil
		}
		if snapshotContainsTurnIdentity(snapshot, in.ParentTurnID) {
			result.Decision = RejectStale
			result.Reason = "legacy_episode_mismatch"
			return result, nil
		}
		result.Decision = RejectStale
		result.Reason = "legacy_turn_identity_mismatch"
		return result, nil
	}

	result.Decision = ResumeLegacy
	result.Reason = "legacy_non_terminal"
	return result, nil
}

// evaluateApprovalAdmission keeps the approval channel as an attention wake,
// not a settlement claim. It may wake an idle parent only when the wake carries
// a turn+episode that still matches durable parent state. Missing identity,
// finalized parents and stale episodes stay notification-only.
func (s *ResumeAdmissionService) evaluateApprovalAdmission(ctx context.Context, in ResumeAdmissionInput) (ResumeAdmissionResult, error) {
	result := ResumeAdmissionResult{Input: in, Decision: NotifyOnly}
	turnID := strings.TrimSpace(in.ParentTurnID)
	episodeID := strings.TrimSpace(in.ParentEpisodeID)
	if turnID == "" || episodeID == "" {
		result.Reason = "approval_missing_parent_identity"
		return result, nil
	}
	if s == nil || s.parentStates == nil {
		result.Decision = RetryAdmission
		result.Reason = "parent_state_resolver_unwired"
		return result, nil
	}
	snapshot, err := s.parentStates.ResolveParentTurn(ctx, in.ParentSessionID)
	if err != nil {
		result.Decision = RetryAdmission
		result.Reason = "parent_state_unreadable"
		return result, nil
	}
	if snapshot == nil {
		result.Reason = "parent_state_missing"
		return result, nil
	}
	phase := normalizeParentTurnState(snapshot.Phase)
	if phase == ParentTurnFinalized || phase == ParentTurnCanceled {
		result.Reason = "parent_turn_" + string(phase)
		return result, nil
	}
	if isBusyRuntimeStatus(snapshot.Status) {
		result.Decision = RetryAdmission
		result.Reason = "parent_turn_busy"
		return result, nil
	}

	if approvalIdentityMatches(turnID, episodeID, snapshot.SuspendedTurnID, snapshot.SuspendedEpisodeID) {
		result.Decision = ResumeLegacy
		result.Reason = "legacy_approval_resume"
		return result, nil
	}
	if approvalIdentityMatches(turnID, episodeID, snapshot.CurrentTurnID, snapshot.CurrentEpisodeID) {
		// The run may have ended between the state read and this decision. Do
		// not start a second concurrent turn; let the next transition retry.
		result.Decision = RetryAdmission
		result.Reason = "approval_parent_turn_in_flight"
		return result, nil
	}
	if approvalIdentityMatches(turnID, episodeID, snapshot.FinalizedTurnID, snapshot.FinalizedEpisodeID) {
		result.Reason = "parent_turn_finalized"
		return result, nil
	}
	if snapshotContainsTurnIdentity(snapshot, turnID) {
		result.Decision = RejectStale
		result.Reason = "approval_episode_mismatch"
		return result, nil
	}
	result.Decision = RejectStale
	result.Reason = "approval_turn_identity_mismatch"
	return result, nil
}

func isApprovalAdmissionWake(in ResumeAdmissionInput) bool {
	if strings.EqualFold(strings.TrimSpace(in.EventKind), WakeEventApproval) {
		return true
	}
	return WakeBudgetClassOf(in.WakeReason) == WakeBudgetClassApproval
}

func isProgressAdmissionWake(in ResumeAdmissionInput) bool {
	switch strings.ToLower(strings.TrimSpace(in.EventKind)) {
	case WakeEventProgress, WakeEventWaitFeedback, WakeEventWaitFeedbackSilence:
		return true
	}
	return WakeBudgetClassOf(in.WakeReason) == WakeBudgetClassProgress
}

func approvalIdentityMatches(turnID, episodeID, snapshotTurnID, snapshotEpisodeID string) bool {
	turnID = strings.TrimSpace(turnID)
	episodeID = strings.TrimSpace(episodeID)
	snapshotTurnID = strings.TrimSpace(snapshotTurnID)
	snapshotEpisodeID = strings.TrimSpace(snapshotEpisodeID)
	return turnID != "" && episodeID != "" &&
		turnID == snapshotTurnID && episodeID == snapshotEpisodeID
}

func snapshotContainsTurnIdentity(snapshot *ParentTurnSnapshot, turnID string) bool {
	if snapshot == nil {
		return false
	}
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		return false
	}
	return turnID == strings.TrimSpace(snapshot.CurrentTurnID) ||
		turnID == strings.TrimSpace(snapshot.SuspendedTurnID) ||
		turnID == strings.TrimSpace(snapshot.FinalizedTurnID)
}

func isTerminalAdmissionWake(in ResumeAdmissionInput) bool {
	if strings.EqualFold(strings.TrimSpace(in.EventKind), WakeEventTerminal) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(in.WakeReason), WakeReasonObligationSettled) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(in.EventKind), WakeEventLifecycle) &&
		strings.TrimSpace(in.ObligationID) != "" {
		return true
	}
	return false
}
