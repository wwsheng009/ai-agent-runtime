package team

import (
	"encoding/json"
	"errors"
	"strings"
)

// ParseComposerProposalText converts raw model text into a validated Composer
// proposal. The server owns the envelope provenance and content hash: any
// copies supplied by the model are overwritten before validation.
//
// The structural portion of the proposal is returned with findings even when
// validation fails, so a UI can display field-addressable errors. canonical is
// non-nil only when the normalized proposal is structurally valid.
func ParseComposerProposalText(text string, provenance ComposerProvenance) (json.RawMessage, ComposerProposal, []ComposerProposalFinding) {
	raw, invalid := extractComposerProposalObject(text)
	if invalid != nil {
		return nil, ComposerProposal{}, []ComposerProposalFinding{*invalid}
	}
	if err := validateNoDuplicateComposerJSONKeys(raw); err != nil {
		code, message := "invalid_object", "must be exactly one JSON object"
		if errors.Is(err, errComposerDuplicateJSONKey) {
			code, message = "duplicate_field", "must not contain duplicate object fields"
		}
		return nil, ComposerProposal{}, []ComposerProposalFinding{composerFinding("config", code, message, "error")}
	}
	var proposal ComposerProposal
	if err := decodeStrictComposerJSON(raw, &proposal); err != nil {
		path, code, message := "config", "invalid_schema", "does not match the Composer proposal schema"
		if field := unknownJSONField(err); field != "" {
			path, code, message = composerJSONFieldPath(raw, field), "unknown_field", "contains an unknown field"
		}
		return nil, ComposerProposal{}, []ComposerProposalFinding{composerFinding(path, code, message, "error")}
	}
	proposal.SchemaVersion = ComposerProposalSchemaVersion
	proposal.Provenance = provenance
	proposal.ContentHash = ""

	withEnvelope, err := json.Marshal(proposal)
	if err != nil {
		return nil, ComposerProposal{}, []ComposerProposalFinding{
			composerFinding("config", "encode_failed", "could not encode the Composer proposal", "error"),
		}
	}
	canonical, normalized, findings := ValidateComposerProposalJSON(withEnvelope)
	if len(findings) == 0 {
		return canonical, normalized, nil
	}
	if len(findings) != 1 || findings[0].Code != "invalid_content_hash" {
		return nil, normalized, findings
	}
	normalized.ContentHash = ComposerProposalContentHash(normalized)
	hashed, err := json.Marshal(normalized)
	if err != nil {
		return nil, normalized, []ComposerProposalFinding{
			composerFinding("config", "encode_failed", "could not encode the Composer proposal", "error"),
		}
	}
	canonical, verified, findings := ValidateComposerProposalJSON(hashed)
	if len(findings) > 0 {
		return nil, verified, findings
	}
	return canonical, verified, nil
}

func extractComposerProposalObject(text string) (json.RawMessage, *ComposerProposalFinding) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, &ComposerProposalFinding{Path: "config", Code: "empty_response", Message: "must contain one JSON proposal object", Severity: "error"}
	}
	if strings.HasPrefix(trimmed, "```") {
		firstNewline := strings.IndexByte(trimmed, '\n')
		if firstNewline < 0 {
			return nil, &ComposerProposalFinding{Path: "config", Code: "invalid_json", Message: "must contain a closed fenced JSON object", Severity: "error"}
		}
		language := strings.ToLower(strings.TrimSpace(trimmed[3:firstNewline]))
		if language != "" && language != "json" {
			return nil, &ComposerProposalFinding{Path: "config", Code: "invalid_object", Message: "must be one JSON object without commentary", Severity: "error"}
		}
		body := trimmed[firstNewline+1:]
		end := strings.LastIndex(body, "```")
		if end < 0 || strings.TrimSpace(body[end+3:]) != "" {
			return nil, &ComposerProposalFinding{Path: "config", Code: "invalid_object", Message: "must be one JSON object without commentary", Severity: "error"}
		}
		trimmed = strings.TrimSpace(body[:end])
	}
	if trimmed == "" || trimmed[0] != '{' {
		return nil, &ComposerProposalFinding{Path: "config", Code: "invalid_object", Message: "must be one JSON object without commentary", Severity: "error"}
	}
	return json.RawMessage(trimmed), nil
}
