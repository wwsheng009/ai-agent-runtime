package team

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

const maxTeamPolicyPreferenceBudget = int64(1_000_000_000)

var ErrTeamPolicyPreferencesInvalid = errors.New("invalid Team policy or preferences")

// TeamPolicy describes hard, team-scoped behavioral constraints. The pointer
// fields preserve the distinction between an omitted constraint and an
// explicitly configured false value.
type TeamPolicy struct {
	Collaboration      *TeamCollaborationPolicy      `json:"collaboration,omitempty"`
	Quality            *TeamQualityPolicy            `json:"quality,omitempty"`
	ConflictResolution *TeamConflictResolutionPolicy `json:"conflict_resolution,omitempty"`
	FailureHandling    *TeamFailureHandlingPolicy    `json:"failure_handling,omitempty"`
	Delivery           *TeamDeliveryPolicy           `json:"delivery,omitempty"`
}

type TeamCollaborationPolicy struct {
	PeerContact             string `json:"peer_contact,omitempty"`
	MailboxBroadcastAllowed *bool  `json:"mailbox_broadcast_allowed,omitempty"`
	DuplicateWorkPolicy     string `json:"duplicate_work_policy,omitempty"`
}

type TeamQualityPolicy struct {
	RequireEvidenceForCompletion *bool    `json:"require_evidence_for_completion,omitempty"`
	ReviewRequiredForCodeChanges *bool    `json:"review_required_for_code_changes,omitempty"`
	TestRequiredWhenApplicable   *bool    `json:"test_required_when_applicable,omitempty"`
	ReviewSeverityLevels         []string `json:"review_severity_levels,omitempty"`
}

type TeamConflictResolutionPolicy struct {
	Strategy       string `json:"strategy,omitempty"`
	RecordDecision *bool  `json:"record_decision,omitempty"`
}

type TeamFailureHandlingPolicy struct {
	MaxRetries              *int  `json:"max_retries,omitempty"`
	RetryRequiresReason     *bool `json:"retry_requires_reason,omitempty"`
	EscalateAfterExhaustion *bool `json:"escalate_after_exhaustion,omitempty"`
}

type TeamDeliveryPolicy struct {
	MustReportUnverifiedItems *bool `json:"must_report_unverified_items,omitempty"`
	MustReportBlockers        *bool `json:"must_report_blockers,omitempty"`
	MustIncludeTaskSummary    *bool `json:"must_include_task_summary,omitempty"`
}

// TeamPreferences contains defaults which may be overridden by a more
// specific preference layer. It intentionally contains no policy fields.
type TeamPreferences struct {
	Execution     *TeamExecutionPreferences     `json:"execution,omitempty"`
	Planning      *TeamPlanningPreferences      `json:"planning,omitempty"`
	Communication *TeamCommunicationPreferences `json:"communication,omitempty"`
	Model         *TeamModelPreferences         `json:"model,omitempty"`
	Budget        *TeamBudgetPreferences        `json:"budget,omitempty"`
	Output        *TeamOutputPreferences        `json:"output,omitempty"`
}

type TeamExecutionPreferences struct {
	Mode           *string `json:"mode,omitempty"`
	MaxConcurrency *int    `json:"max_concurrency,omitempty"`
	MaxWriters     *int    `json:"max_writers,omitempty"`
}

type TeamPlanningPreferences struct {
	PlanningDepth   *string `json:"planning_depth,omitempty"`
	TaskGranularity *string `json:"task_granularity,omitempty"`
	ReplanOnBlocker *bool   `json:"replan_on_blocker,omitempty"`
}

type TeamCommunicationPreferences struct {
	ProgressUpdates *string `json:"progress_updates,omitempty"`
	PeerMessages    *string `json:"peer_messages,omitempty"`
}

type TeamModelPreferences struct {
	Provider        *string `json:"provider,omitempty"`
	Model           *string `json:"model,omitempty"`
	ReasoningEffort *string `json:"reasoning_effort,omitempty"`
}

type TeamBudgetPreferences struct {
	TokenBudget     *int64 `json:"token_budget,omitempty"`
	WallTimeSeconds *int64 `json:"wall_time_seconds,omitempty"`
	ToolCallBudget  *int64 `json:"tool_call_budget,omitempty"`
}

type TeamOutputPreferences struct {
	DetailLevel *string `json:"detail_level,omitempty"`
	FinalFormat *string `json:"final_format,omitempty"`
}

// TeamSettingsLayers follows the architecture's precedence order. Runtime,
// global, Team, and Profile policies are constraint layers; the remaining
// layers are preference-only, with task preferences taking the highest
// preference precedence. Task instructions themselves are not accepted as a
// policy input.
type TeamSettingsLayers struct {
	RuntimePolicy      TeamPolicy
	GlobalPolicy       TeamPolicy
	TeamPolicy         TeamPolicy
	ProfilePolicy      TeamPolicy
	GlobalPreferences  TeamPreferences
	TeamPreferences    TeamPreferences
	ProfilePreferences TeamPreferences
	RunOverrides       TeamPreferences
	TaskOverrides      TeamPreferences
}

type TeamEffectiveSettings struct {
	Policy      TeamPolicy      `json:"policy"`
	Preferences TeamPreferences `json:"preferences"`
}

// TeamPolicyPreferencesValidationError reports a field-addressable schema or
// merge error without coupling the policy domain to an HTTP response format.
type TeamPolicyPreferencesValidationError struct {
	Field  string
	Reason string
}

func (e *TeamPolicyPreferencesValidationError) Error() string {
	if e == nil {
		return ErrTeamPolicyPreferencesInvalid.Error()
	}
	return fmt.Sprintf("%s: %s: %s", ErrTeamPolicyPreferencesInvalid, e.Field, e.Reason)
}

func (e *TeamPolicyPreferencesValidationError) Unwrap() error {
	return ErrTeamPolicyPreferencesInvalid
}

func teamPolicyPreferencesFieldError(field, format string, args ...interface{}) error {
	return &TeamPolicyPreferencesValidationError{
		Field:  field,
		Reason: fmt.Sprintf(format, args...),
	}
}

func cloneTeamPolicy(policy TeamPolicy) TeamPolicy {
	if policy.Collaboration != nil {
		value := *policy.Collaboration
		value.MailboxBroadcastAllowed = cloneBool(value.MailboxBroadcastAllowed)
		policy.Collaboration = &value
	}
	if policy.Quality != nil {
		value := *policy.Quality
		value.RequireEvidenceForCompletion = cloneBool(value.RequireEvidenceForCompletion)
		value.ReviewRequiredForCodeChanges = cloneBool(value.ReviewRequiredForCodeChanges)
		value.TestRequiredWhenApplicable = cloneBool(value.TestRequiredWhenApplicable)
		if value.ReviewSeverityLevels != nil {
			value.ReviewSeverityLevels = append([]string(nil), value.ReviewSeverityLevels...)
		}
		policy.Quality = &value
	}
	if policy.ConflictResolution != nil {
		value := *policy.ConflictResolution
		value.RecordDecision = cloneBool(value.RecordDecision)
		policy.ConflictResolution = &value
	}
	if policy.FailureHandling != nil {
		value := *policy.FailureHandling
		value.MaxRetries = cloneInt(value.MaxRetries)
		value.RetryRequiresReason = cloneBool(value.RetryRequiresReason)
		value.EscalateAfterExhaustion = cloneBool(value.EscalateAfterExhaustion)
		policy.FailureHandling = &value
	}
	if policy.Delivery != nil {
		value := *policy.Delivery
		value.MustReportUnverifiedItems = cloneBool(value.MustReportUnverifiedItems)
		value.MustReportBlockers = cloneBool(value.MustReportBlockers)
		value.MustIncludeTaskSummary = cloneBool(value.MustIncludeTaskSummary)
		policy.Delivery = &value
	}
	return policy
}

func cloneTeamPreferences(preferences TeamPreferences) TeamPreferences {
	if preferences.Execution != nil {
		value := *preferences.Execution
		value.Mode = cloneString(value.Mode)
		value.MaxConcurrency = cloneInt(value.MaxConcurrency)
		value.MaxWriters = cloneInt(value.MaxWriters)
		preferences.Execution = &value
	}
	if preferences.Planning != nil {
		value := *preferences.Planning
		value.PlanningDepth = cloneString(value.PlanningDepth)
		value.TaskGranularity = cloneString(value.TaskGranularity)
		value.ReplanOnBlocker = cloneBool(value.ReplanOnBlocker)
		preferences.Planning = &value
	}
	if preferences.Communication != nil {
		value := *preferences.Communication
		value.ProgressUpdates = cloneString(value.ProgressUpdates)
		value.PeerMessages = cloneString(value.PeerMessages)
		preferences.Communication = &value
	}
	if preferences.Model != nil {
		value := *preferences.Model
		value.Provider = cloneString(value.Provider)
		value.Model = cloneString(value.Model)
		value.ReasoningEffort = cloneString(value.ReasoningEffort)
		preferences.Model = &value
	}
	if preferences.Budget != nil {
		value := *preferences.Budget
		value.TokenBudget = cloneInt64(value.TokenBudget)
		value.WallTimeSeconds = cloneInt64(value.WallTimeSeconds)
		value.ToolCallBudget = cloneInt64(value.ToolCallBudget)
		preferences.Budget = &value
	}
	if preferences.Output != nil {
		value := *preferences.Output
		value.DetailLevel = cloneString(value.DetailLevel)
		value.FinalFormat = cloneString(value.FinalFormat)
		preferences.Output = &value
	}
	return preferences
}

// DefaultTeamPolicy returns a fresh copy of the conservative Team defaults.
// Callers can safely modify the returned pointers and slices.
func DefaultTeamPolicy() TeamPolicy {
	return TeamPolicy{
		Collaboration: &TeamCollaborationPolicy{
			PeerContact:             "when_blocked_or_dependency_needed",
			MailboxBroadcastAllowed: boolPointer(true),
			DuplicateWorkPolicy:     "avoid_and_report_overlap",
		},
		Quality: &TeamQualityPolicy{
			RequireEvidenceForCompletion: boolPointer(true),
			ReviewRequiredForCodeChanges: boolPointer(true),
			TestRequiredWhenApplicable:   boolPointer(true),
			ReviewSeverityLevels:         []string{"critical", "high", "medium", "low"},
		},
		ConflictResolution: &TeamConflictResolutionPolicy{
			Strategy:       "lead_decides_after_evidence",
			RecordDecision: boolPointer(true),
		},
		FailureHandling: &TeamFailureHandlingPolicy{
			MaxRetries:              intPointer(1),
			RetryRequiresReason:     boolPointer(true),
			EscalateAfterExhaustion: boolPointer(true),
		},
		Delivery: &TeamDeliveryPolicy{
			MustReportUnverifiedItems: boolPointer(true),
			MustReportBlockers:        boolPointer(true),
			MustIncludeTaskSummary:    boolPointer(true),
		},
	}
}

// DefaultTeamPreferences returns a fresh baseline before user, Team, Profile,
// Run, and task preference layers are applied.
func DefaultTeamPreferences() TeamPreferences {
	return TeamPreferences{
		Execution: &TeamExecutionPreferences{
			Mode:           stringPointer("dependency_aware_parallel"),
			MaxConcurrency: intPointer(4),
			MaxWriters:     intPointer(2),
		},
		Planning: &TeamPlanningPreferences{
			PlanningDepth:   stringPointer("standard"),
			TaskGranularity: stringPointer("medium"),
			ReplanOnBlocker: boolPointer(true),
		},
		Communication: &TeamCommunicationPreferences{
			ProgressUpdates: stringPointer("milestones_and_blockers"),
			PeerMessages:    stringPointer("task_relevant_only"),
		},
		Model:  &TeamModelPreferences{},
		Budget: &TeamBudgetPreferences{},
		Output: &TeamOutputPreferences{
			DetailLevel: stringPointer("normal"),
			FinalFormat: stringPointer("structured_markdown"),
		},
	}
}

// NormalizeTeamPolicyJSON strictly decodes and validates a policy object.
func NormalizeTeamPolicyJSON(raw json.RawMessage) (json.RawMessage, error) {
	var policy TeamPolicy
	if err := decodeStrictTeamSettingsObject(raw, &policy, "policy"); err != nil {
		return nil, err
	}
	normalized, err := normalizeTeamPolicy(policy)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return nil, teamPolicyPreferencesFieldError("policy", "encode policy: %v", err)
	}
	return encoded, nil
}

// NormalizeTeamPreferencesJSON strictly decodes and validates a preference
// object. Runtime availability and hard resource caps are checked by the
// execution service; this function only validates the stable schema.
func NormalizeTeamPreferencesJSON(raw json.RawMessage) (json.RawMessage, error) {
	var preferences TeamPreferences
	if err := decodeStrictTeamSettingsObject(raw, &preferences, "preferences"); err != nil {
		return nil, err
	}
	normalized, err := normalizeTeamPreferences(preferences)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return nil, teamPolicyPreferencesFieldError("preferences", "encode preferences: %v", err)
	}
	return encoded, nil
}

func decodeStrictTeamSettingsObject(raw json.RawMessage, target interface{}, field string) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return teamPolicyPreferencesFieldError(field, "must be a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return teamPolicyPreferencesFieldError(field, "decode: %v", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		return teamPolicyPreferencesFieldError(field, "must contain exactly one JSON object")
	}
	return nil
}

func normalizeTeamPolicy(policy TeamPolicy) (TeamPolicy, error) {
	policy = cloneTeamPolicy(policy)
	if policy.Collaboration != nil {
		policy.Collaboration.PeerContact = strings.TrimSpace(policy.Collaboration.PeerContact)
		policy.Collaboration.DuplicateWorkPolicy = strings.TrimSpace(policy.Collaboration.DuplicateWorkPolicy)
		if value := policy.Collaboration.PeerContact; value != "" &&
			value != "never" && value != "when_blocked_or_dependency_needed" && value != "proactive" {
			return TeamPolicy{}, teamPolicyPreferencesFieldError("policy.collaboration.peer_contact", "must be never, when_blocked_or_dependency_needed, or proactive")
		}
		if value := policy.Collaboration.DuplicateWorkPolicy; value != "" &&
			value != "allow" && value != "avoid_and_report_overlap" {
			return TeamPolicy{}, teamPolicyPreferencesFieldError("policy.collaboration.duplicate_work_policy", "must be allow or avoid_and_report_overlap")
		}
	}
	if policy.Quality != nil {
		policy.Quality.ReviewSeverityLevels = normalizeTeamPolicyStringList(policy.Quality.ReviewSeverityLevels)
		for _, level := range policy.Quality.ReviewSeverityLevels {
			if level != "critical" && level != "high" && level != "medium" && level != "low" {
				return TeamPolicy{}, teamPolicyPreferencesFieldError("policy.quality.review_severity_levels", "contains unsupported severity %q", level)
			}
		}
	}
	if policy.ConflictResolution != nil {
		policy.ConflictResolution.Strategy = strings.TrimSpace(policy.ConflictResolution.Strategy)
		if value := policy.ConflictResolution.Strategy; value != "" &&
			value != "lead_decides_after_evidence" && value != "consensus_after_evidence" && value != "first_reported_wins" {
			return TeamPolicy{}, teamPolicyPreferencesFieldError("policy.conflict_resolution.strategy", "is unsupported")
		}
	}
	if policy.FailureHandling != nil && policy.FailureHandling.MaxRetries != nil {
		value := *policy.FailureHandling.MaxRetries
		if value < 0 || value > 10 {
			return TeamPolicy{}, teamPolicyPreferencesFieldError("policy.failure_handling.max_retries", "must be between 0 and 10")
		}
	}
	return policy, nil
}

func normalizeTeamPreferences(preferences TeamPreferences) (TeamPreferences, error) {
	preferences = cloneTeamPreferences(preferences)
	if preferences.Execution != nil {
		preferences.Execution.Mode = normalizeOptionalTeamString(preferences.Execution.Mode)
		if value := teamStringValue(preferences.Execution.Mode); value != "" &&
			value != "dependency_aware_parallel" && value != "sequential" && value != "parallel" {
			return TeamPreferences{}, teamPolicyPreferencesFieldError("preferences.execution.mode", "must be dependency_aware_parallel, sequential, or parallel")
		}
		for _, limit := range []struct {
			field string
			value *int
		}{
			{"preferences.execution.max_concurrency", preferences.Execution.MaxConcurrency},
			{"preferences.execution.max_writers", preferences.Execution.MaxWriters},
		} {
			if limit.value != nil && (*limit.value < 1 || *limit.value > 128) {
				return TeamPreferences{}, teamPolicyPreferencesFieldError(limit.field, "must be between 1 and 128")
			}
		}
		if preferences.Execution.MaxConcurrency != nil && preferences.Execution.MaxWriters != nil &&
			*preferences.Execution.MaxWriters > *preferences.Execution.MaxConcurrency {
			return TeamPreferences{}, teamPolicyPreferencesFieldError("preferences.execution.max_writers", "cannot exceed max_concurrency")
		}
	}
	if preferences.Planning != nil {
		preferences.Planning.PlanningDepth = normalizeOptionalTeamString(preferences.Planning.PlanningDepth)
		preferences.Planning.TaskGranularity = normalizeOptionalTeamString(preferences.Planning.TaskGranularity)
		if value := teamStringValue(preferences.Planning.PlanningDepth); value != "" &&
			value != "light" && value != "standard" && value != "deep" {
			return TeamPreferences{}, teamPolicyPreferencesFieldError("preferences.planning.planning_depth", "must be light, standard, or deep")
		}
		if value := teamStringValue(preferences.Planning.TaskGranularity); value != "" &&
			value != "small" && value != "medium" && value != "large" {
			return TeamPreferences{}, teamPolicyPreferencesFieldError("preferences.planning.task_granularity", "must be small, medium, or large")
		}
	}
	if preferences.Communication != nil {
		preferences.Communication.ProgressUpdates = normalizeOptionalTeamString(preferences.Communication.ProgressUpdates)
		preferences.Communication.PeerMessages = normalizeOptionalTeamString(preferences.Communication.PeerMessages)
		if value := teamStringValue(preferences.Communication.ProgressUpdates); value != "" &&
			value != "none" && value != "milestones_and_blockers" && value != "continuous" {
			return TeamPreferences{}, teamPolicyPreferencesFieldError("preferences.communication.progress_updates", "is unsupported")
		}
		if value := teamStringValue(preferences.Communication.PeerMessages); value != "" &&
			value != "task_relevant_only" && value != "allow_broadcast" {
			return TeamPreferences{}, teamPolicyPreferencesFieldError("preferences.communication.peer_messages", "is unsupported")
		}
	}
	if preferences.Model != nil {
		preferences.Model.Provider = normalizeOptionalTeamString(preferences.Model.Provider)
		preferences.Model.Model = normalizeOptionalTeamString(preferences.Model.Model)
		preferences.Model.ReasoningEffort = normalizeOptionalTeamString(preferences.Model.ReasoningEffort)
		if value := teamStringValue(preferences.Model.ReasoningEffort); value != "" &&
			value != "low" && value != "medium" && value != "high" && value != "max" {
			return TeamPreferences{}, teamPolicyPreferencesFieldError("preferences.model.reasoning_effort", "must be low, medium, high, or max")
		}
		for _, item := range []struct {
			field string
			value *string
		}{
			{"preferences.model.provider", preferences.Model.Provider},
			{"preferences.model.model", preferences.Model.Model},
		} {
			if item.value != nil && len(*item.value) > 128 {
				return TeamPreferences{}, teamPolicyPreferencesFieldError(item.field, "must be at most 128 characters")
			}
		}
	}
	if preferences.Budget != nil {
		for _, budget := range []struct {
			field string
			value *int64
		}{
			{"preferences.budget.token_budget", preferences.Budget.TokenBudget},
			{"preferences.budget.wall_time_seconds", preferences.Budget.WallTimeSeconds},
			{"preferences.budget.tool_call_budget", preferences.Budget.ToolCallBudget},
		} {
			if budget.value != nil && (*budget.value < 1 || *budget.value > maxTeamPolicyPreferenceBudget) {
				return TeamPreferences{}, teamPolicyPreferencesFieldError(budget.field, "must be between 1 and %d", maxTeamPolicyPreferenceBudget)
			}
		}
	}
	if preferences.Output != nil {
		preferences.Output.DetailLevel = normalizeOptionalTeamString(preferences.Output.DetailLevel)
		preferences.Output.FinalFormat = normalizeOptionalTeamString(preferences.Output.FinalFormat)
		if value := teamStringValue(preferences.Output.DetailLevel); value != "" &&
			value != "concise" && value != "normal" && value != "detailed" {
			return TeamPreferences{}, teamPolicyPreferencesFieldError("preferences.output.detail_level", "must be concise, normal, or detailed")
		}
		if value := teamStringValue(preferences.Output.FinalFormat); value != "" &&
			value != "structured_markdown" && value != "markdown" && value != "json" && value != "text" {
			return TeamPreferences{}, teamPolicyPreferencesFieldError("preferences.output.final_format", "is unsupported")
		}
	}
	return preferences, nil
}

// NormalizeTeamProductConfigJSON preserves existing Team config fields while
// validating the optional structured policy/preferences sections. Legacy
// configs without either section remain byte-for-byte compatible after normal
// JSON canonicalization.
func NormalizeTeamProductConfigJSON(raw json.RawMessage, maxBytes int) (json.RawMessage, error) {
	canonical, err := normalizeTeamResourceJSON(raw, maxBytes)
	if err != nil {
		return nil, err
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(canonical, &object); err != nil {
		return nil, fmt.Errorf("%w: decode normalized Team config: %v", ErrTeamResourceInvalid, err)
	}
	for _, section := range []struct {
		key       string
		normalize func(json.RawMessage) (json.RawMessage, error)
	}{
		{"policy", NormalizeTeamPolicyJSON},
		{"preferences", NormalizeTeamPreferencesJSON},
	} {
		rawSection, exists := object[section.key]
		if !exists {
			continue
		}
		normalized, err := section.normalize(rawSection)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrTeamResourceInvalid, err)
		}
		object[section.key] = normalized
	}
	canonical, err = json.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("%w: encode normalized Team config: %v", ErrTeamResourceInvalid, err)
	}
	if len(canonical) > maxBytes {
		return nil, fmt.Errorf("%w: normalized config exceeds %d bytes", ErrTeamResourceInvalid, maxBytes)
	}
	return canonical, nil
}

// MergeTeamPolicies applies hard constraints using stricter-wins semantics.
// Boolean requirements are ORed, broadcast permission is ANDed, retry caps
// take the minimum, and review severities are unioned. Different conflict
// resolution strategies cannot be safely ranked, so the merge rejects them.
func MergeTeamPolicies(layers ...TeamPolicy) (TeamPolicy, error) {
	result := TeamPolicy{}
	explicitConflictStrategy := ""
	for index, unnormalized := range layers {
		layer, err := normalizeTeamPolicy(unnormalized)
		if err != nil {
			return TeamPolicy{}, err
		}
		if layer.Collaboration != nil {
			if value := layer.Collaboration.PeerContact; value != "" {
				candidateRank := peerContactStrictness(value)
				if result.Collaboration == nil ||
					result.Collaboration.PeerContact == "" ||
					candidateRank < peerContactStrictness(result.Collaboration.PeerContact) {
					if result.Collaboration == nil {
						result.Collaboration = &TeamCollaborationPolicy{}
					}
					result.Collaboration.PeerContact = value
				}
			}
			if layer.Collaboration.MailboxBroadcastAllowed != nil {
				if result.Collaboration == nil {
					result.Collaboration = &TeamCollaborationPolicy{}
				}
				result.Collaboration.MailboxBroadcastAllowed = mergeAllowedBool(
					result.Collaboration.MailboxBroadcastAllowed,
					layer.Collaboration.MailboxBroadcastAllowed,
				)
			}
			if value := layer.Collaboration.DuplicateWorkPolicy; value != "" {
				if result.Collaboration == nil {
					result.Collaboration = &TeamCollaborationPolicy{}
				}
				if result.Collaboration.DuplicateWorkPolicy == "" ||
					value == "avoid_and_report_overlap" {
					result.Collaboration.DuplicateWorkPolicy = value
				}
			}
		}
		if layer.Quality != nil {
			if result.Quality == nil {
				result.Quality = &TeamQualityPolicy{}
			}
			result.Quality.RequireEvidenceForCompletion = mergeRequiredBool(result.Quality.RequireEvidenceForCompletion, layer.Quality.RequireEvidenceForCompletion)
			result.Quality.ReviewRequiredForCodeChanges = mergeRequiredBool(result.Quality.ReviewRequiredForCodeChanges, layer.Quality.ReviewRequiredForCodeChanges)
			result.Quality.TestRequiredWhenApplicable = mergeRequiredBool(result.Quality.TestRequiredWhenApplicable, layer.Quality.TestRequiredWhenApplicable)
			result.Quality.ReviewSeverityLevels = unionSortedStrings(result.Quality.ReviewSeverityLevels, layer.Quality.ReviewSeverityLevels)
		}
		if layer.ConflictResolution != nil {
			if strategy := layer.ConflictResolution.Strategy; strategy != "" {
				if explicitConflictStrategy != "" && explicitConflictStrategy != strategy {
					return TeamPolicy{}, teamPolicyPreferencesFieldError(
						"policy.conflict_resolution.strategy",
						"layers %d and a previous layer use incompatible strategies %q and %q",
						index+1,
						explicitConflictStrategy,
						strategy,
					)
				}
				explicitConflictStrategy = strategy
				if result.ConflictResolution == nil {
					result.ConflictResolution = &TeamConflictResolutionPolicy{}
				}
				result.ConflictResolution.Strategy = strategy
			}
			if layer.ConflictResolution.RecordDecision != nil {
				if result.ConflictResolution == nil {
					result.ConflictResolution = &TeamConflictResolutionPolicy{}
				}
				result.ConflictResolution.RecordDecision = mergeRequiredBool(
					result.ConflictResolution.RecordDecision,
					layer.ConflictResolution.RecordDecision,
				)
			}
		}
		if layer.FailureHandling != nil {
			if result.FailureHandling == nil {
				result.FailureHandling = &TeamFailureHandlingPolicy{}
			}
			result.FailureHandling.MaxRetries = mergeRetryCap(result.FailureHandling.MaxRetries, layer.FailureHandling.MaxRetries)
			result.FailureHandling.RetryRequiresReason = mergeRequiredBool(result.FailureHandling.RetryRequiresReason, layer.FailureHandling.RetryRequiresReason)
			result.FailureHandling.EscalateAfterExhaustion = mergeRequiredBool(result.FailureHandling.EscalateAfterExhaustion, layer.FailureHandling.EscalateAfterExhaustion)
		}
		if layer.Delivery != nil {
			if result.Delivery == nil {
				result.Delivery = &TeamDeliveryPolicy{}
			}
			result.Delivery.MustReportUnverifiedItems = mergeRequiredBool(result.Delivery.MustReportUnverifiedItems, layer.Delivery.MustReportUnverifiedItems)
			result.Delivery.MustReportBlockers = mergeRequiredBool(result.Delivery.MustReportBlockers, layer.Delivery.MustReportBlockers)
			result.Delivery.MustIncludeTaskSummary = mergeRequiredBool(result.Delivery.MustIncludeTaskSummary, layer.Delivery.MustIncludeTaskSummary)
		}
	}
	return applyDefaultTeamPolicy(result), nil
}

// MergeTeamPreferences overlays partial preference objects in argument order.
// The function clones values and never mutates its inputs.
func MergeTeamPreferences(layers ...TeamPreferences) (TeamPreferences, error) {
	result := TeamPreferences{}
	for _, unnormalized := range layers {
		layer, err := normalizeTeamPreferences(unnormalized)
		if err != nil {
			return TeamPreferences{}, err
		}
		if layer.Execution != nil {
			if result.Execution == nil {
				result.Execution = &TeamExecutionPreferences{}
			}
			overlayString(&result.Execution.Mode, layer.Execution.Mode)
			overlayInt(&result.Execution.MaxConcurrency, layer.Execution.MaxConcurrency)
			overlayInt(&result.Execution.MaxWriters, layer.Execution.MaxWriters)
		}
		if layer.Planning != nil {
			if result.Planning == nil {
				result.Planning = &TeamPlanningPreferences{}
			}
			overlayString(&result.Planning.PlanningDepth, layer.Planning.PlanningDepth)
			overlayString(&result.Planning.TaskGranularity, layer.Planning.TaskGranularity)
			overlayBool(&result.Planning.ReplanOnBlocker, layer.Planning.ReplanOnBlocker)
		}
		if layer.Communication != nil {
			if result.Communication == nil {
				result.Communication = &TeamCommunicationPreferences{}
			}
			overlayString(&result.Communication.ProgressUpdates, layer.Communication.ProgressUpdates)
			overlayString(&result.Communication.PeerMessages, layer.Communication.PeerMessages)
		}
		if layer.Model != nil {
			if result.Model == nil {
				result.Model = &TeamModelPreferences{}
			}
			overlayString(&result.Model.Provider, layer.Model.Provider)
			overlayString(&result.Model.Model, layer.Model.Model)
			overlayString(&result.Model.ReasoningEffort, layer.Model.ReasoningEffort)
		}
		if layer.Budget != nil {
			if result.Budget == nil {
				result.Budget = &TeamBudgetPreferences{}
			}
			overlayInt64(&result.Budget.TokenBudget, layer.Budget.TokenBudget)
			overlayInt64(&result.Budget.WallTimeSeconds, layer.Budget.WallTimeSeconds)
			overlayInt64(&result.Budget.ToolCallBudget, layer.Budget.ToolCallBudget)
		}
		if layer.Output != nil {
			if result.Output == nil {
				result.Output = &TeamOutputPreferences{}
			}
			overlayString(&result.Output.DetailLevel, layer.Output.DetailLevel)
			overlayString(&result.Output.FinalFormat, layer.Output.FinalFormat)
		}
	}
	return normalizeTeamPreferences(result)
}

// ResolveTeamEffectiveSettings returns a deterministic effective policy and
// preference set for one member/task context. Policy overrides are never read
// from preference layers, so Run/task preferences cannot weaken hard policy.
func ResolveTeamEffectiveSettings(layers TeamSettingsLayers) (*TeamEffectiveSettings, error) {
	policy, err := MergeTeamPolicies(
		layers.RuntimePolicy,
		layers.GlobalPolicy,
		layers.TeamPolicy,
		layers.ProfilePolicy,
	)
	if err != nil {
		return nil, err
	}
	preferences, err := MergeTeamPreferences(
		DefaultTeamPreferences(),
		layers.GlobalPreferences,
		layers.TeamPreferences,
		layers.ProfilePreferences,
		layers.RunOverrides,
		layers.TaskOverrides,
	)
	if err != nil {
		return nil, err
	}
	return &TeamEffectiveSettings{Policy: policy, Preferences: preferences}, nil
}

func peerContactStrictness(value string) int {
	switch value {
	case "never":
		return 0
	case "when_blocked_or_dependency_needed":
		return 1
	case "proactive":
		return 2
	default:
		return 1
	}
}

func mergeRequiredBool(current, candidate *bool) *bool {
	if current == nil {
		return cloneBool(candidate)
	}
	if candidate == nil {
		return cloneBool(current)
	}
	return boolPointer(*current || *candidate)
}

func mergeAllowedBool(current, candidate *bool) *bool {
	if current == nil {
		return cloneBool(candidate)
	}
	if candidate == nil {
		return cloneBool(current)
	}
	return boolPointer(*current && *candidate)
}

func applyDefaultTeamPolicy(policy TeamPolicy) TeamPolicy {
	defaults := DefaultTeamPolicy()
	if policy.Collaboration == nil {
		policy.Collaboration = defaults.Collaboration
	} else {
		if policy.Collaboration.PeerContact == "" {
			policy.Collaboration.PeerContact = defaults.Collaboration.PeerContact
		}
		if policy.Collaboration.MailboxBroadcastAllowed == nil {
			policy.Collaboration.MailboxBroadcastAllowed = cloneBool(defaults.Collaboration.MailboxBroadcastAllowed)
		}
		if policy.Collaboration.DuplicateWorkPolicy == "" {
			policy.Collaboration.DuplicateWorkPolicy = defaults.Collaboration.DuplicateWorkPolicy
		}
	}
	if policy.Quality == nil {
		policy.Quality = defaults.Quality
	} else {
		if policy.Quality.RequireEvidenceForCompletion == nil {
			policy.Quality.RequireEvidenceForCompletion = cloneBool(defaults.Quality.RequireEvidenceForCompletion)
		}
		if policy.Quality.ReviewRequiredForCodeChanges == nil {
			policy.Quality.ReviewRequiredForCodeChanges = cloneBool(defaults.Quality.ReviewRequiredForCodeChanges)
		}
		if policy.Quality.TestRequiredWhenApplicable == nil {
			policy.Quality.TestRequiredWhenApplicable = cloneBool(defaults.Quality.TestRequiredWhenApplicable)
		}
		if policy.Quality.ReviewSeverityLevels == nil {
			policy.Quality.ReviewSeverityLevels = append([]string(nil), defaults.Quality.ReviewSeverityLevels...)
		}
	}
	if policy.ConflictResolution == nil {
		policy.ConflictResolution = defaults.ConflictResolution
	} else {
		if policy.ConflictResolution.Strategy == "" {
			policy.ConflictResolution.Strategy = defaults.ConflictResolution.Strategy
		}
		if policy.ConflictResolution.RecordDecision == nil {
			policy.ConflictResolution.RecordDecision = cloneBool(defaults.ConflictResolution.RecordDecision)
		}
	}
	if policy.FailureHandling == nil {
		policy.FailureHandling = defaults.FailureHandling
	} else {
		if policy.FailureHandling.MaxRetries == nil {
			policy.FailureHandling.MaxRetries = cloneInt(defaults.FailureHandling.MaxRetries)
		}
		if policy.FailureHandling.RetryRequiresReason == nil {
			policy.FailureHandling.RetryRequiresReason = cloneBool(defaults.FailureHandling.RetryRequiresReason)
		}
		if policy.FailureHandling.EscalateAfterExhaustion == nil {
			policy.FailureHandling.EscalateAfterExhaustion = cloneBool(defaults.FailureHandling.EscalateAfterExhaustion)
		}
	}
	if policy.Delivery == nil {
		policy.Delivery = defaults.Delivery
	} else {
		if policy.Delivery.MustReportUnverifiedItems == nil {
			policy.Delivery.MustReportUnverifiedItems = cloneBool(defaults.Delivery.MustReportUnverifiedItems)
		}
		if policy.Delivery.MustReportBlockers == nil {
			policy.Delivery.MustReportBlockers = cloneBool(defaults.Delivery.MustReportBlockers)
		}
		if policy.Delivery.MustIncludeTaskSummary == nil {
			policy.Delivery.MustIncludeTaskSummary = cloneBool(defaults.Delivery.MustIncludeTaskSummary)
		}
	}
	return policy
}

func mergeRetryCap(current, candidate *int) *int {
	if current == nil {
		return cloneInt(candidate)
	}
	if candidate == nil || *current <= *candidate {
		return cloneInt(current)
	}
	return cloneInt(candidate)
}

func unionSortedStrings(left, right []string) []string {
	if left == nil && right == nil {
		return nil
	}
	values := make(map[string]struct{}, len(left)+len(right))
	for _, value := range left {
		values[value] = struct{}{}
	}
	for _, value := range right {
		values[value] = struct{}{}
	}
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func normalizeTeamPolicyStringList(values []string) []string {
	if values == nil {
		return nil
	}
	unique := make(map[string]struct{}, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			unique[value] = struct{}{}
		}
	}
	result := make([]string, 0, len(unique))
	for value := range unique {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func normalizeOptionalTeamString(value *string) *string {
	if value == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil
	}
	return stringPointer(trimmed)
}

func teamStringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func overlayString(target **string, value *string) {
	if value != nil {
		*target = stringPointer(*value)
	}
}

func overlayInt(target **int, value *int) {
	if value != nil {
		*target = intPointer(*value)
	}
}

func overlayInt64(target **int64, value *int64) {
	if value != nil {
		copy := *value
		*target = &copy
	}
}

func overlayBool(target **bool, value *bool) {
	if value != nil {
		*target = boolPointer(*value)
	}
}

func cloneBool(value *bool) *bool {
	if value == nil {
		return nil
	}
	return boolPointer(*value)
}

func cloneInt(value *int) *int {
	if value == nil {
		return nil
	}
	return intPointer(*value)
}

func cloneInt64(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func cloneString(value *string) *string {
	if value == nil {
		return nil
	}
	return stringPointer(*value)
}

func boolPointer(value bool) *bool {
	return &value
}

func intPointer(value int) *int {
	return &value
}

func stringPointer(value string) *string {
	return &value
}
