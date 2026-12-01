package team

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateComposerProposalJSONCanonicalizesAndVerifiesHash(t *testing.T) {
	proposal := validComposerProposal(t)
	proposal.Blueprint.Name = "  Engineering Team  "
	proposal.Blueprint.WorkflowRef = &TeamBlueprintWorkflowReference{
		WorkflowKey: "  review-flow  ",
		Version:     3,
	}
	proposal.RoleSuggestions[0].Rationale = "  Keep the implementation bounded.  "
	proposal.Provenance.TraceID = "  trace-1  "
	proposal.ContentHash = ""

	// First validation intentionally has no hash. The returned proposal is the
	// normalized object from which callers must compute the content hash.
	raw, err := json.Marshal(proposal)
	require.NoError(t, err)
	_, normalized, findings := ValidateComposerProposalJSON(raw)
	require.Len(t, findings, 1)
	assert.Equal(t, "invalid_content_hash", findings[0].Code)
	assert.Equal(t, "Engineering Team", normalized.Blueprint.Name)
	assert.Equal(t, "Keep the implementation bounded.", normalized.RoleSuggestions[0].Rationale)
	assert.Equal(t, "trace-1", normalized.Provenance.TraceID)
	require.NotNil(t, normalized.WorkflowReference)
	assert.Equal(t, *normalized.Blueprint.WorkflowRef, *normalized.WorkflowReference)

	normalized.ContentHash = ComposerProposalContentHash(normalized)
	raw, err = json.Marshal(normalized)
	require.NoError(t, err)
	raw = append([]byte("\n  "), raw...)
	raw = append(raw, []byte("  \n")...)

	canonical, verified, findings := ValidateComposerProposalJSON(raw)
	require.Empty(t, findings)
	require.NotNil(t, canonical)
	assert.Equal(t, verified.ContentHash, ComposerProposalContentHash(verified))
	expected, err := json.Marshal(verified)
	require.NoError(t, err)
	assert.Equal(t, string(expected), string(canonical))
}

func TestValidateComposerProposalJSONRejectsMalformedAndUnknownEnvelope(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		code string
	}{
		{name: "empty", raw: `{}`, code: "blueprint_required"},
		{name: "truncated", raw: `{"blueprint":`, code: "invalid_object"},
		{name: "extra json value", raw: `{"blueprint":{},"provenance":{}} {}`, code: "invalid_object"},
		{name: "duplicate field", raw: `{"schema_version":1,"schema_version":1}`, code: "duplicate_field"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, _, findings := ValidateComposerProposalJSON(json.RawMessage(test.raw))
			require.NotEmpty(t, findings)
			assert.Equal(t, test.code, findings[0].Code)
		})
	}

	raw, err := json.Marshal(validComposerProposal(t))
	require.NoError(t, err)
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &object))
	object["future_field"] = json.RawMessage(`true`)
	raw, err = json.Marshal(object)
	require.NoError(t, err)
	_, _, findings := ValidateComposerProposalJSON(raw)
	require.NotEmpty(t, findings)
	assert.Equal(t, "unknown_field", findings[0].Code)
	assert.Equal(t, "config.future_field", findings[0].Path)

	proposal := validComposerProposal(t)
	proposalRaw, err := json.Marshal(proposal)
	require.NoError(t, err)
	object = nil
	require.NoError(t, json.Unmarshal(proposalRaw, &object))
	var blueprint map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(object["blueprint"], &blueprint))
	blueprint["future_blueprint_field"] = json.RawMessage(`true`)
	object["blueprint"], err = json.Marshal(blueprint)
	require.NoError(t, err)
	proposalRaw, err = json.Marshal(object)
	require.NoError(t, err)
	_, _, findings = ValidateComposerProposalJSON(proposalRaw)
	require.NotEmpty(t, findings)
	assert.Equal(t, "unknown_field", findings[0].Code)
	assert.Equal(t, "blueprint.future_blueprint_field", findings[0].Path)
}

func TestValidateComposerProposalJSONEnforcesRawByteLimit(t *testing.T) {
	prefix := []byte(`{"blueprint":{},"padding":"`)
	suffix := []byte(`"}`)
	raw := append([]byte(nil), prefix...)
	raw = append(raw, strings.Repeat("x", maxComposerProposalBytes-len(prefix)-len(suffix))...)
	raw = append(raw, suffix...)
	require.Len(t, raw, maxComposerProposalBytes)

	_, _, findings := ValidateComposerProposalJSON(raw)
	assert.NotContains(t, composerFindingCodes(findings), "config_size_invalid",
		"the configured maximum is inclusive")

	oversized := append([]byte(nil), raw[:len(raw)-2]...)
	oversized = append(oversized, 'x')
	oversized = append(oversized, suffix...)
	require.Len(t, oversized, maxComposerProposalBytes+1)
	_, _, findings = ValidateComposerProposalJSON(oversized)
	require.NotEmpty(t, findings)
	assert.Equal(t, "config_size_invalid", findings[0].Code)
}

func TestValidateComposerProposalJSONRejectsInvalidBlueprintRoleLimitsAndReference(t *testing.T) {
	proposal := validComposerProposal(t)
	proposal.Blueprint.Limits.MaxTasks = 0
	proposal.RoleSuggestions[0].Role = "Backend Engineer"
	proposal.Blueprint.WorkflowRef = &TeamBlueprintWorkflowReference{
		WorkflowKey: "engineering-flow",
		Version:     2,
	}
	proposal.WorkflowReference = &TeamBlueprintWorkflowReference{
		WorkflowKey: "different-flow",
		Version:     2,
	}
	proposal.ContentHash = ComposerProposalContentHash(proposal)
	raw, err := json.Marshal(proposal)
	require.NoError(t, err)

	_, _, findings := ValidateComposerProposalJSON(raw)
	codes := composerFindingCodes(findings)
	assert.Contains(t, codes, "invalid_max_tasks")
	assert.Contains(t, codes, "invalid_role")
	assert.Contains(t, codes, "workflow_reference_mismatch")
}

func TestValidateComposerProposalJSONRejectsPlannerGraphFields(t *testing.T) {
	raw, err := json.Marshal(validComposerProposal(t))
	require.NoError(t, err)
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &object))
	// Product planner output is a separate TeamPlanConfig contract. A cyclic
	// graph must not be smuggled into a Composer Blueprint proposal.
	object["plan"] = json.RawMessage(`{
		"tasks": [
			{"id":"a","depends_on":["b"]},
			{"id":"b","depends_on":["a"]}
		]
	}`)
	raw, err = json.Marshal(object)
	require.NoError(t, err)

	_, _, findings := ValidateComposerProposalJSON(raw)
	require.NotEmpty(t, findings)
	assert.Equal(t, "unknown_field", findings[0].Code)
	assert.Equal(t, "config.plan", findings[0].Path)
}

func TestValidateComposerProposalJSONRejectsMissingProvenanceAndHashMismatch(t *testing.T) {
	proposal := validComposerProposal(t)
	raw, err := json.Marshal(proposal)
	require.NoError(t, err)
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &object))
	delete(object, "provenance")
	raw, err = json.Marshal(object)
	require.NoError(t, err)
	_, _, findings := ValidateComposerProposalJSON(raw)
	require.NotEmpty(t, findings)
	assert.Equal(t, "provenance_required", findings[0].Code)

	proposal = validComposerProposal(t)
	proposal.Blueprint.Name = "Changed after hashing"
	raw, err = json.Marshal(proposal)
	require.NoError(t, err)
	_, _, findings = ValidateComposerProposalJSON(raw)
	require.NotEmpty(t, findings)
	assert.Contains(t, composerFindingCodes(findings), "content_hash_mismatch")
}

func TestValidateComposerSessionRequestRejectsExecutionCapabilities(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*ComposerSessionRequest)
		code   string
	}{
		{
			name: "permission mode",
			mutate: func(request *ComposerSessionRequest) {
				request.Boundary.PermissionMode = "bypass_permissions"
			},
			code: "permission_mode_forbidden",
		},
		{
			name: "non-canonical permission mode",
			mutate: func(request *ComposerSessionRequest) {
				request.Boundary.PermissionMode = " none "
			},
			code: "permission_mode_forbidden",
		},
		{
			name: "tools",
			mutate: func(request *ComposerSessionRequest) {
				request.Boundary.ToolsEnabled = true
			},
			code: "tools_forbidden",
		},
		{
			name: "skills",
			mutate: func(request *ComposerSessionRequest) {
				request.Boundary.SkillsEnabled = true
			},
			code: "skills_forbidden",
		},
		{
			name: "team creation",
			mutate: func(request *ComposerSessionRequest) {
				request.Boundary.CanCreateTeam = true
			},
			code: "team_creation_forbidden",
		},
		{
			name: "task creation",
			mutate: func(request *ComposerSessionRequest) {
				request.Boundary.CanCreateTask = true
			},
			code: "task_creation_forbidden",
		},
		{
			name: "run creation",
			mutate: func(request *ComposerSessionRequest) {
				request.Boundary.CanCreateRun = true
			},
			code: "run_creation_forbidden",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := validComposerSessionRequest()
			test.mutate(&request)
			err := ValidateComposerSessionRequest(request)
			require.Error(t, err)
			var contractErr *ComposerSessionContractError
			require.ErrorAs(t, err, &contractErr)
			assert.Contains(t, composerFindingCodes(contractErr.Findings), test.code)
		})
	}
	assert.NoError(t, ValidateComposerSessionRequest(validComposerSessionRequest()))
}

func TestValidateComposerSessionResponseRejectsRouteAndProvenanceMismatch(t *testing.T) {
	request := validComposerSessionRequest()
	response := &ComposerSessionResponse{
		Text: "proposal text",
		Provenance: ComposerProvenance{
			RequestID:       request.RequestID,
			Adapter:         "tool-free-composer",
			LeadSessionID:   request.LeadSessionID,
			Provider:        request.Provider,
			Model:           request.Model,
			ReasoningEffort: request.ReasoningEffort,
		},
	}
	require.NoError(t, ValidateComposerSessionResponse(request, response))

	tests := []struct {
		name   string
		mutate func(*ComposerSessionResponse)
		code   string
	}{
		{
			name: "provider",
			mutate: func(response *ComposerSessionResponse) {
				response.Provenance.Provider = "other-provider"
			},
			code: "provider_mismatch",
		},
		{
			name: "model",
			mutate: func(response *ComposerSessionResponse) {
				response.Provenance.Model = "other-model"
			},
			code: "model_mismatch",
		},
		{
			name: "reasoning effort",
			mutate: func(response *ComposerSessionResponse) {
				response.Provenance.ReasoningEffort = "low"
			},
			code: "reasoning_effort_mismatch",
		},
		{
			name: "request id",
			mutate: func(response *ComposerSessionResponse) {
				response.Provenance.RequestID = "other-request"
			},
			code: "request_id_mismatch",
		},
		{
			name: "adapter",
			mutate: func(response *ComposerSessionResponse) {
				response.Provenance.Adapter = "different-adapter"
			},
			code: "adapter_mismatch",
		},
		{
			name: "lead session id",
			mutate: func(response *ComposerSessionResponse) {
				response.Provenance.LeadSessionID = "other-session"
			},
			code: "lead_session_id_mismatch",
		},
		{
			name: "missing adapter provenance",
			mutate: func(response *ComposerSessionResponse) {
				response.Provenance.Adapter = ""
			},
			code: "provenance_required",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidate := *response
			test.mutate(&candidate)
			err := ValidateComposerSessionResponse(request, &candidate)
			require.Error(t, err)
			var contractErr *ComposerSessionContractError
			require.ErrorAs(t, err, &contractErr)
			assert.Contains(t, composerFindingCodes(contractErr.Findings), test.code)
		})
	}
	badRequest := validComposerSessionRequest()
	badRequest.Boundary.ToolsEnabled = true
	err := ValidateComposerSessionResponse(badRequest, response)
	require.Error(t, err)
	var invalidRequestErr *ComposerSessionContractError
	require.ErrorAs(t, err, &invalidRequestErr)
	assert.Contains(t, composerFindingCodes(invalidRequestErr.Findings), "tools_forbidden")

	oversized := *response
	oversized.Text = strings.Repeat("x", maxTeamRunSnapshotBytes+1)
	err = ValidateComposerSessionResponse(request, &oversized)
	require.Error(t, err)
	var oversizedErr *ComposerSessionContractError
	require.ErrorAs(t, err, &oversizedErr)
	assert.Contains(t, composerFindingCodes(oversizedErr.Findings), "invalid_text")
}

func validComposerProposal(t *testing.T) ComposerProposal {
	t.Helper()
	canonical, _, findings := ValidateTeamBlueprint(validTeamBlueprintConfig("team-lead", "backend-engineer", 0, 0))
	require.Empty(t, findings)
	var blueprint TeamBlueprint
	require.NoError(t, json.Unmarshal(canonical, &blueprint))
	proposal := ComposerProposal{
		SchemaVersion: ComposerProposalSchemaVersion,
		Blueprint:     blueprint,
		RoleSuggestions: []ComposerRoleSuggestion{{
			Role:        "backend",
			MemberKey:   "backend-suggestion",
			DisplayName: "Backend Engineer",
			Rationale:   "Owns the backend implementation.",
		}},
		Provenance: ComposerProvenance{
			RequestID:       "request-1",
			Adapter:         "tool-free-composer",
			LeadSessionID:   "lead-session-1",
			Provider:        "provider-1",
			Model:           "model-1",
			ReasoningEffort: "medium",
		},
	}
	proposal.ContentHash = ComposerProposalContentHash(proposal)
	return proposal
}

func validComposerSessionRequest() ComposerSessionRequest {
	return ComposerSessionRequest{
		Adapter:         "tool-free-composer",
		RequestID:       "request-1",
		LeadSessionID:   "lead-session-1",
		Prompt:          "Draft a reviewable team proposal.",
		Provider:        "provider-1",
		Model:           "model-1",
		ReasoningEffort: "medium",
		Boundary: ComposerSessionBoundary{
			PermissionMode: ComposerSessionPermissionModeNone,
		},
	}
}

func composerFindingCodes(findings []ComposerProposalFinding) []string {
	codes := make([]string, 0, len(findings))
	for _, finding := range findings {
		codes = append(codes, finding.Code)
	}
	return codes
}

func TestComposerContractErrorsWrapSentinels(t *testing.T) {
	err := ValidateComposerSessionRequest(ComposerSessionRequest{})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrComposerSessionContractInvalid))
	assert.True(t, strings.Contains(err.Error(), "request_id"))
}
