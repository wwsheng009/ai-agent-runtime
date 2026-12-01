package team

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	// ComposerProposalSchemaVersion is the version of the model-facing proposal
	// envelope. It is independent from the Blueprint and Product Plan schemas.
	ComposerProposalSchemaVersion = 1

	// ComposerSessionPermissionModeNone is the only permission mode accepted by
	// a ComposerSession. Composer generation must not become an executable lead
	// turn by inheriting the legacy bypass_permissions mode.
	ComposerSessionPermissionModeNone = "none"

	maxComposerProposalBytes       = maxTeamRunSnapshotBytes
	maxComposerProposalSuggestions = maxTeamBlueprintMembers
	maxComposerProposalFindings    = 256
	maxComposerProposalTextLength  = 4096
)

var (
	ErrComposerProposalInvalid        = errors.New("invalid Team Composer proposal")
	ErrComposerSessionContractInvalid = errors.New("invalid Team Composer session contract")
)

// ComposerProposal is a model-generated, reviewable proposal. It is not a
// TeamDefinition, TeamPlan, TeamRun, or legacy Team execution record.
//
// Policy and preferences are carried by the normalized Blueprint draft. The
// top-level WorkflowReference is an audit-friendly projection of
// Blueprint.WorkflowRef; ValidateComposerProposalJSON reconciles both values
// and emits a canonical copy. No reference is resolved by this contract:
// owner/workspace authorization and published-version checks belong to the
// authenticated handler that will consume a proposal later.
type ComposerProposal struct {
	SchemaVersion     int                             `json:"schema_version"`
	Blueprint         TeamBlueprint                   `json:"blueprint"`
	RoleSuggestions   []ComposerRoleSuggestion        `json:"role_suggestions,omitempty"`
	WorkflowReference *TeamBlueprintWorkflowReference `json:"workflow_reference,omitempty"`
	Risks             []ComposerProposalFinding       `json:"risks,omitempty"`
	Gaps              []ComposerProposalFinding       `json:"gaps,omitempty"`
	Provenance        ComposerProvenance              `json:"provenance"`
	ContentHash       string                          `json:"content_hash"`
	Findings          []ComposerProposalFinding       `json:"findings,omitempty"`
}

// ComposerRoleSuggestion is deliberately a suggestion, not a live member or
// an authorization grant. A later save path must resolve Profile references
// under the authenticated owner/workspace scope.
type ComposerRoleSuggestion struct {
	Role        string                         `json:"role"`
	MemberKey   string                         `json:"member_key"`
	DisplayName string                         `json:"display_name"`
	ProfileRef  *TeamBlueprintProfileReference `json:"profile_ref,omitempty"`
	Rationale   string                         `json:"rationale,omitempty"`
}

// ComposerProposalFinding is used for risks, gaps, and field-addressable
// validation findings. Path is required so a UI can locate the issue without
// guessing from a free-form message.
type ComposerProposalFinding struct {
	Path     string `json:"path"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Severity string `json:"severity"`
}

// ComposerProvenance identifies the request and the tool-free route that
// produced a proposal. It intentionally contains no owner secret or mutable
// execution state.
type ComposerProvenance struct {
	RequestID       string `json:"request_id"`
	Adapter         string `json:"adapter"`
	LeadSessionID   string `json:"lead_session_id"`
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort"`
	TraceID         string `json:"trace_id,omitempty"`
}

// ComposerSessionBoundary is an explicit negative capability contract. All
// fields must remain false for a ComposerSession. Keeping the boundary in the
// request makes accidental reuse of an execution session observable in tests
// and in future adapters.
type ComposerSessionBoundary struct {
	PermissionMode string `json:"permission_mode"`
	ToolsEnabled   bool   `json:"tools_enabled"`
	SkillsEnabled  bool   `json:"skills_enabled"`
	CanCreateTeam  bool   `json:"can_create_team"`
	CanCreateTask  bool   `json:"can_create_task"`
	CanCreateRun   bool   `json:"can_create_run"`
}

// ComposerSessionRequest is the only input accepted by a ComposerSession
// adapter. The adapter may ask a model for text, but it must not create or
// mutate any Team product or legacy execution resource.
type ComposerSessionRequest struct {
	Adapter         string                  `json:"adapter"`
	RequestID       string                  `json:"request_id"`
	LeadSessionID   string                  `json:"lead_session_id"`
	Prompt          string                  `json:"prompt"`
	Provider        string                  `json:"provider"`
	Model           string                  `json:"model"`
	ReasoningEffort string                  `json:"reasoning_effort"`
	Boundary        ComposerSessionBoundary `json:"boundary"`
}

// ComposerSessionResponse contains model text and audit provenance only. It
// intentionally has no tool-call, task, Team, or Run result fields.
type ComposerSessionResponse struct {
	Text       string             `json:"text"`
	Provenance ComposerProvenance `json:"provenance"`
}

// ComposerSession is an independent, tool-free adapter contract. It must not
// be implemented by the legacy LeadPlanner/SessionClient path.
type ComposerSession interface {
	Generate(ctx context.Context, request ComposerSessionRequest) (*ComposerSessionResponse, error)
}

// ValidateComposerProposalJSON strictly decodes and canonicalizes a proposal
// envelope. It validates the embedded Blueprint and structured settings, but
// does not resolve Profile/Workflow references or perform any persistence.
func ValidateComposerProposalJSON(raw json.RawMessage) (json.RawMessage, ComposerProposal, []ComposerProposalFinding) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || len(raw) > maxComposerProposalBytes {
		return nil, ComposerProposal{}, []ComposerProposalFinding{
			composerFinding("config", "config_size_invalid", "must be a non-empty JSON object within the configured size limit", "error"),
		}
	}
	if !utf8.Valid(raw) {
		return nil, ComposerProposal{}, []ComposerProposalFinding{
			composerFinding("config", "invalid_json", "must be valid UTF-8 JSON", "error"),
		}
	}

	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, ComposerProposal{}, []ComposerProposalFinding{
			composerFinding("config", "invalid_object", "must be exactly one JSON object", "error"),
		}
	}
	if err := validateNoDuplicateComposerJSONKeys(raw); err != nil {
		code := "invalid_object"
		message := "must be exactly one JSON object"
		if errors.Is(err, errComposerDuplicateJSONKey) {
			code = "duplicate_field"
			message = "must not contain duplicate object fields"
		}
		return nil, ComposerProposal{}, []ComposerProposalFinding{
			composerFinding("config", code, message, "error"),
		}
	}
	if blueprintRaw, ok := object["blueprint"]; !ok || isJSONNull(blueprintRaw) {
		return nil, ComposerProposal{}, []ComposerProposalFinding{
			composerFinding("blueprint", "blueprint_required", "must be a JSON object", "error"),
		}
	}
	if provenanceRaw, ok := object["provenance"]; !ok || isJSONNull(provenanceRaw) {
		return nil, ComposerProposal{}, []ComposerProposalFinding{
			composerFinding("provenance", "provenance_required", "must be a JSON object", "error"),
		}
	}

	var proposal ComposerProposal
	if err := decodeStrictComposerJSON(raw, &proposal); err != nil {
		path := "config"
		code := "invalid_schema"
		message := "does not match the Composer proposal schema"
		if field := unknownJSONField(err); field != "" {
			path = composerJSONFieldPath(raw, field)
			code = "unknown_field"
			message = "contains an unknown field"
		}
		return nil, ComposerProposal{}, []ComposerProposalFinding{
			composerFinding(path, code, message, "error"),
		}
	}

	findings := make([]ComposerProposalFinding, 0, 8)
	add := func(path, code, message string) {
		findings = append(findings, composerFinding(path, code, message, "error"))
	}

	if proposal.SchemaVersion != ComposerProposalSchemaVersion {
		add("schema_version", "unsupported_schema_version", "must be 1")
	}

	blueprintRaw, err := json.Marshal(proposal.Blueprint)
	if err != nil {
		add("blueprint", "encode_failed", "could not encode the Blueprint draft")
	} else {
		canonicalBlueprint, blueprint, blueprintFindings := ValidateTeamBlueprint(blueprintRaw)
		for _, finding := range blueprintFindings {
			path := "blueprint"
			if strings.TrimSpace(finding.Path) != "" {
				path += "." + finding.Path
			}
			findings = append(findings, composerFinding(path, finding.Code, finding.Message, finding.Severity))
		}
		if len(blueprintFindings) == 0 {
			proposal.Blueprint = blueprint
			if canonicalBlueprint == nil {
				add("blueprint", "normalize_failed", "could not normalize the Blueprint draft")
			}
		}
	}

	normalizeComposerWorkflowReference(&proposal, add)
	validateComposerRoleSuggestions(&proposal, add)
	validateComposerFindingList("risks", proposal.Risks, add)
	validateComposerFindingList("gaps", proposal.Gaps, add)
	validateComposerFindingList("findings", proposal.Findings, add)
	validateComposerProvenance(&proposal.Provenance, add)

	if len(findings) > 0 {
		return nil, proposal, findings
	}

	proposal.ContentHash = strings.ToLower(strings.TrimSpace(proposal.ContentHash))
	if len(proposal.ContentHash) != sha256.Size*2 || !isLowerHex(proposal.ContentHash) {
		add("content_hash", "invalid_content_hash", "must be a 64-character SHA-256 hex digest")
	} else if expected := ComposerProposalContentHash(proposal); expected == "" || proposal.ContentHash != expected {
		add("content_hash", "content_hash_mismatch", "does not match the normalized proposal content")
	}
	if len(findings) > 0 {
		return nil, proposal, findings
	}

	canonical, err := json.Marshal(proposal)
	if err != nil {
		return nil, proposal, []ComposerProposalFinding{
			composerFinding("config", "encode_failed", "could not normalize the Composer proposal", "error"),
		}
	}
	if len(canonical) > maxComposerProposalBytes {
		return nil, proposal, []ComposerProposalFinding{
			composerFinding("config", "config_size_invalid", "normalized Composer proposal exceeds the configured size limit", "error"),
		}
	}
	return canonical, proposal, nil
}

// ComposerProposalContentHash computes the normalized content digest used by
// ValidateComposerProposalJSON. The content_hash field itself is excluded so
// the digest is stable and cannot be self-referential.
func ComposerProposalContentHash(proposal ComposerProposal) string {
	input := composerProposalHashInput{
		SchemaVersion:     proposal.SchemaVersion,
		Blueprint:         proposal.Blueprint,
		RoleSuggestions:   proposal.RoleSuggestions,
		WorkflowReference: proposal.WorkflowReference,
		Risks:             proposal.Risks,
		Gaps:              proposal.Gaps,
		Provenance:        proposal.Provenance,
		Findings:          proposal.Findings,
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ValidateComposerSessionRequest checks the negative-capability boundary
// before an adapter is called.
func ValidateComposerSessionRequest(request ComposerSessionRequest) error {
	findings := make([]ComposerProposalFinding, 0, 4)
	add := func(path, code, message string) {
		findings = append(findings, composerFinding(path, code, message, "error"))
	}
	requestID := strings.TrimSpace(request.RequestID)
	if requestID == "" || requestID != request.RequestID || !validProfileText(requestID, 256) {
		add("request_id", "request_id_required", "is required and must be valid text")
	}
	leadSessionID := strings.TrimSpace(request.LeadSessionID)
	if leadSessionID == "" || leadSessionID != request.LeadSessionID || !validProfileText(leadSessionID, 256) {
		add("lead_session_id", "lead_session_id_required", "is required for provenance and must be valid text")
	}
	adapter := strings.TrimSpace(request.Adapter)
	if adapter == "" || adapter != request.Adapter || !validProfileText(adapter, 256) {
		add("adapter", "adapter_required", "is required and must be canonical valid text")
	}
	if strings.TrimSpace(request.Prompt) == "" {
		add("prompt", "prompt_required", "is required")
	} else if !validProfileText(request.Prompt, maxTeamRunGoalLength) {
		add("prompt", "invalid_prompt", "must be valid text within the supported size limit")
	}
	validateComposerRoute(request.Provider, request.Model, request.ReasoningEffort, add)
	validateComposerBoundary(request.Boundary, add)
	if len(findings) > 0 {
		return &ComposerSessionContractError{Findings: findings}
	}
	return nil
}

// ValidateComposerSessionResponse checks that an adapter returned only model
// text and preserved the request's route/provenance.
func ValidateComposerSessionResponse(request ComposerSessionRequest, response *ComposerSessionResponse) error {
	findings := make([]ComposerProposalFinding, 0, 4)
	add := func(path, code, message string) {
		findings = append(findings, composerFinding(path, code, message, "error"))
	}
	if err := ValidateComposerSessionRequest(request); err != nil {
		var contractErr *ComposerSessionContractError
		if errors.As(err, &contractErr) {
			findings = append(findings, contractErr.Findings...)
		} else {
			add("request", "invalid_request", "does not satisfy the Composer session contract")
		}
	}
	if response == nil {
		add("response", "response_required", "must contain model text")
	} else {
		if strings.TrimSpace(response.Text) == "" {
			add("text", "text_required", "must contain model text")
		} else if !validProfileText(response.Text, maxTeamRunSnapshotBytes) || len(response.Text) > maxTeamRunSnapshotBytes {
			add("text", "invalid_text", "must be valid text within the supported size limit")
		}
		provenance := response.Provenance
		validateComposerProvenance(&provenance, add)
		if provenance.Adapter != strings.TrimSpace(request.Adapter) {
			add("provenance.adapter", "adapter_mismatch", "must match the Composer session adapter")
		}
		if provenance.RequestID != strings.TrimSpace(request.RequestID) {
			add("provenance.request_id", "request_id_mismatch", "must match the Composer session request")
		}
		if provenance.LeadSessionID != strings.TrimSpace(request.LeadSessionID) {
			add("provenance.lead_session_id", "lead_session_id_mismatch", "must match the Composer session request")
		}
		if provenance.Provider != strings.TrimSpace(request.Provider) {
			add("provenance.provider", "provider_mismatch", "must match the Composer session request")
		}
		if provenance.Model != strings.TrimSpace(request.Model) {
			add("provenance.model", "model_mismatch", "must match the Composer session request")
		}
		if provenance.ReasoningEffort != strings.TrimSpace(request.ReasoningEffort) {
			add("provenance.reasoning_effort", "reasoning_effort_mismatch", "must match the Composer session request")
		}
	}
	if len(findings) > 0 {
		return &ComposerSessionContractError{Findings: findings}
	}
	return nil
}

type ComposerSessionContractError struct {
	Findings []ComposerProposalFinding
}

func (e *ComposerSessionContractError) Error() string {
	if e == nil || len(e.Findings) == 0 {
		return ErrComposerSessionContractInvalid.Error()
	}
	return fmt.Sprintf("%s: %s: %s", ErrComposerSessionContractInvalid, e.Findings[0].Path, e.Findings[0].Message)
}

func (e *ComposerSessionContractError) Unwrap() error {
	return ErrComposerSessionContractInvalid
}

type composerProposalHashInput struct {
	SchemaVersion     int                             `json:"schema_version"`
	Blueprint         TeamBlueprint                   `json:"blueprint"`
	RoleSuggestions   []ComposerRoleSuggestion        `json:"role_suggestions,omitempty"`
	WorkflowReference *TeamBlueprintWorkflowReference `json:"workflow_reference,omitempty"`
	Risks             []ComposerProposalFinding       `json:"risks,omitempty"`
	Gaps              []ComposerProposalFinding       `json:"gaps,omitempty"`
	Provenance        ComposerProvenance              `json:"provenance"`
	Findings          []ComposerProposalFinding       `json:"findings,omitempty"`
}

func decodeStrictComposerJSON(raw json.RawMessage, target interface{}) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errors.New("trailing JSON")
		}
		return err
	}
	return nil
}

var errComposerDuplicateJSONKey = errors.New("duplicate Composer JSON object key")

func validateNoDuplicateComposerJSONKeys(raw json.RawMessage) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := consumeComposerJSONValue(decoder, 0); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			return errors.New("trailing JSON")
		}
		return err
	}
	return nil
}

func consumeComposerJSONValue(decoder *json.Decoder, depth int) error {
	const maxJSONDepth = 128
	if depth > maxJSONDepth {
		return errors.New("Composer JSON nesting exceeds the supported depth")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, isDelimiter := token.(json.Delim)
	if !isDelimiter {
		return nil
	}
	switch delimiter {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := token.(string)
			if !ok {
				return errors.New("Composer JSON object key is not a string")
			}
			if _, exists := seen[key]; exists {
				return errComposerDuplicateJSONKey
			}
			seen[key] = struct{}{}
			if err := consumeComposerJSONValue(decoder, depth+1); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim('}') {
			return errors.New("invalid Composer JSON object")
		}
	case '[':
		for decoder.More() {
			if err := consumeComposerJSONValue(decoder, depth+1); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim(']') {
			return errors.New("invalid Composer JSON array")
		}
	default:
		return errors.New("unexpected Composer JSON delimiter")
	}
	return nil
}

func composerJSONFieldPath(raw json.RawMessage, field string) string {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	path, found, err := findComposerJSONKeyPath(decoder, field, nil, 0)
	if err != nil || !found || len(path) == 0 {
		return "config"
	}
	if len(path) == 1 {
		return "config." + path[0]
	}
	var result strings.Builder
	for index, part := range path {
		if strings.HasPrefix(part, "[") {
			result.WriteString(part)
			continue
		}
		if index > 0 {
			result.WriteByte('.')
		}
		result.WriteString(part)
	}
	return result.String()
}

func findComposerJSONKeyPath(decoder *json.Decoder, field string, parent []string, depth int) ([]string, bool, error) {
	const maxJSONDepth = 128
	if depth > maxJSONDepth {
		return nil, false, errors.New("Composer JSON nesting exceeds the supported depth")
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, false, err
	}
	delimiter, isDelimiter := token.(json.Delim)
	if !isDelimiter {
		return nil, false, nil
	}
	switch delimiter {
	case '{':
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return nil, false, err
			}
			key, ok := keyToken.(string)
			if !ok {
				return nil, false, errors.New("Composer JSON object key is not a string")
			}
			path := append(append([]string(nil), parent...), key)
			if key == field {
				return path, true, nil
			}
			if foundPath, found, err := findComposerJSONKeyPath(decoder, field, path, depth+1); err != nil || found {
				return foundPath, found, err
			}
		}
		_, err := decoder.Token()
		return nil, false, err
	case '[':
		index := 0
		for decoder.More() {
			path := append(append([]string(nil), parent...), fmt.Sprintf("[%d]", index))
			if foundPath, found, err := findComposerJSONKeyPath(decoder, field, path, depth+1); err != nil || found {
				return foundPath, found, err
			}
			index++
		}
		_, err := decoder.Token()
		return nil, false, err
	default:
		return nil, false, errors.New("unexpected Composer JSON delimiter")
	}
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func normalizeComposerWorkflowReference(proposal *ComposerProposal, add func(string, string, string)) {
	if proposal == nil {
		return
	}
	if proposal.WorkflowReference != nil {
		proposal.WorkflowReference.WorkflowKey = strings.TrimSpace(proposal.WorkflowReference.WorkflowKey)
		if proposal.WorkflowReference.WorkflowKey == "" ||
			len(proposal.WorkflowReference.WorkflowKey) > 64 ||
			!teamBlueprintKeyPattern.MatchString(proposal.WorkflowReference.WorkflowKey) {
			add("workflow_reference.workflow_key", "invalid_workflow_key", "must be a lowercase kebab-case key of at most 64 bytes")
		}
		if proposal.WorkflowReference.Version <= 0 {
			add("workflow_reference.version", "invalid_workflow_version", "must be positive")
		}
	}
	if proposal.Blueprint.WorkflowRef == nil && proposal.WorkflowReference != nil {
		ref := *proposal.WorkflowReference
		proposal.Blueprint.WorkflowRef = &ref
		return
	}
	if proposal.Blueprint.WorkflowRef != nil && proposal.WorkflowReference == nil {
		ref := *proposal.Blueprint.WorkflowRef
		proposal.WorkflowReference = &ref
		return
	}
	if proposal.Blueprint.WorkflowRef != nil && proposal.WorkflowReference != nil &&
		(proposal.Blueprint.WorkflowRef.WorkflowKey != proposal.WorkflowReference.WorkflowKey ||
			proposal.Blueprint.WorkflowRef.Version != proposal.WorkflowReference.Version) {
		add("workflow_reference", "workflow_reference_mismatch", "must match blueprint.workflow_ref")
	}
}

func validateComposerRoleSuggestions(proposal *ComposerProposal, add func(string, string, string)) {
	if proposal == nil {
		return
	}
	if len(proposal.RoleSuggestions) > maxComposerProposalSuggestions {
		add("role_suggestions", "too_many_role_suggestions", fmt.Sprintf("must contain at most %d entries", maxComposerProposalSuggestions))
	}
	roles := make(map[string]struct{}, len(proposal.RoleSuggestions))
	members := make(map[string]struct{}, len(proposal.RoleSuggestions))
	for index := range proposal.RoleSuggestions {
		suggestion := &proposal.RoleSuggestions[index]
		base := fmt.Sprintf("role_suggestions[%d]", index)
		suggestion.Role = strings.TrimSpace(suggestion.Role)
		suggestion.MemberKey = strings.TrimSpace(suggestion.MemberKey)
		suggestion.DisplayName = strings.TrimSpace(suggestion.DisplayName)
		suggestion.Rationale = strings.TrimSpace(suggestion.Rationale)
		if suggestion.Role == "" || (suggestion.Role != "lead" &&
			(!teamBlueprintKeyPattern.MatchString(suggestion.Role) || len(suggestion.Role) > 64)) {
			add(base+".role", "invalid_role", "must be lead or a lowercase kebab-case role key")
		}
		if suggestion.MemberKey == "" || len(suggestion.MemberKey) > 64 ||
			!teamBlueprintKeyPattern.MatchString(suggestion.MemberKey) {
			add(base+".member_key", "invalid_member_key", "must be a lowercase kebab-case key of at most 64 bytes")
		}
		if suggestion.DisplayName == "" || !validProfileText(suggestion.DisplayName, 128) {
			add(base+".display_name", "invalid_display_name", "is required and must be valid text")
		}
		if !validProfileText(suggestion.Rationale, maxComposerProposalTextLength) {
			add(base+".rationale", "invalid_rationale", "must be valid text within the supported size limit")
		}
		if _, exists := roles[suggestion.Role]; exists {
			add(base+".role", "duplicate_role", "must be unique within the proposal")
		}
		roles[suggestion.Role] = struct{}{}
		if _, exists := members[suggestion.MemberKey]; exists {
			add(base+".member_key", "duplicate_member_key", "must be unique within the proposal")
		}
		members[suggestion.MemberKey] = struct{}{}
		if suggestion.ProfileRef != nil {
			validateBlueprintProfileReference(base+".profile_ref", suggestion.ProfileRef, add)
		}
	}
}

func validateComposerFindingList(path string, values []ComposerProposalFinding, add func(string, string, string)) {
	if len(values) > maxComposerProposalFindings {
		add(path, "too_many_findings", fmt.Sprintf("must contain at most %d entries", maxComposerProposalFindings))
	}
	for index := range values {
		finding := &values[index]
		base := fmt.Sprintf("%s[%d]", path, index)
		finding.Path = strings.TrimSpace(finding.Path)
		finding.Code = strings.TrimSpace(finding.Code)
		finding.Message = strings.TrimSpace(finding.Message)
		finding.Severity = strings.ToLower(strings.TrimSpace(finding.Severity))
		if finding.Path == "" || !validProfileText(finding.Path, 1024) {
			add(base+".path", "invalid_finding_path", "is required and must be valid text within the supported size limit")
		}
		if finding.Code == "" || !validProfileText(finding.Code, 128) {
			add(base+".code", "invalid_finding_code", "is required and must be valid text within the supported size limit")
		}
		if finding.Message == "" || !validProfileText(finding.Message, maxComposerProposalTextLength) {
			add(base+".message", "invalid_finding_message", "is required and must be valid text")
		}
		switch finding.Severity {
		case "info", "warning", "error":
		default:
			add(base+".severity", "invalid_finding_severity", "must be info, warning, or error")
		}
	}
}

func validateComposerProvenance(provenance *ComposerProvenance, add func(string, string, string)) {
	if provenance == nil {
		return
	}
	provenance.RequestID = strings.TrimSpace(provenance.RequestID)
	provenance.Adapter = strings.TrimSpace(provenance.Adapter)
	provenance.LeadSessionID = strings.TrimSpace(provenance.LeadSessionID)
	provenance.Provider = strings.TrimSpace(provenance.Provider)
	provenance.Model = strings.TrimSpace(provenance.Model)
	provenance.ReasoningEffort = strings.TrimSpace(provenance.ReasoningEffort)
	provenance.TraceID = strings.TrimSpace(provenance.TraceID)
	required := []struct {
		path  string
		value string
	}{
		{path: "provenance.request_id", value: provenance.RequestID},
		{path: "provenance.adapter", value: provenance.Adapter},
		{path: "provenance.lead_session_id", value: provenance.LeadSessionID},
		{path: "provenance.provider", value: provenance.Provider},
		{path: "provenance.model", value: provenance.Model},
		{path: "provenance.reasoning_effort", value: provenance.ReasoningEffort},
	}
	for _, field := range required {
		if field.value == "" || !validProfileText(field.value, 256) {
			add(field.path, "provenance_required", "is required and must be valid text")
		}
	}
	if provenance.TraceID != "" && !validProfileText(provenance.TraceID, 256) {
		add("provenance.trace_id", "invalid_trace_id", "must be valid text")
	}
}

func validateComposerRoute(provider, model, reasoningEffort string, add func(string, string, string)) {
	if provider == "" || provider != strings.TrimSpace(provider) || !validProfileText(provider, 256) {
		add("provider", "provider_required", "is required and must be valid text")
	}
	if model == "" || model != strings.TrimSpace(model) || !validProfileText(model, 256) {
		add("model", "model_required", "is required and must be valid text")
	}
	if reasoningEffort == "" || reasoningEffort != strings.TrimSpace(reasoningEffort) || !validProfileText(reasoningEffort, 64) {
		add("reasoning_effort", "reasoning_effort_required", "is required and must be valid text")
	}
}

func validateComposerBoundary(boundary ComposerSessionBoundary, add func(string, string, string)) {
	if boundary.PermissionMode != ComposerSessionPermissionModeNone {
		add("boundary.permission_mode", "permission_mode_forbidden", "must be none for Composer sessions")
	}
	if boundary.ToolsEnabled {
		add("boundary.tools_enabled", "tools_forbidden", "Composer sessions must not enable tools")
	}
	if boundary.SkillsEnabled {
		add("boundary.skills_enabled", "skills_forbidden", "Composer sessions must not enable skills")
	}
	if boundary.CanCreateTeam {
		add("boundary.can_create_team", "team_creation_forbidden", "Composer sessions must not create Teams")
	}
	if boundary.CanCreateTask {
		add("boundary.can_create_task", "task_creation_forbidden", "Composer sessions must not create Tasks")
	}
	if boundary.CanCreateRun {
		add("boundary.can_create_run", "run_creation_forbidden", "Composer sessions must not create Runs")
	}
}

func composerFinding(path, code, message, severity string) ComposerProposalFinding {
	return ComposerProposalFinding{
		Path:     path,
		Code:     code,
		Message:  message,
		Severity: severity,
	}
}

func isLowerHex(value string) bool {
	for _, character := range value {
		if (character < '0' || character > '9') &&
			(character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}
