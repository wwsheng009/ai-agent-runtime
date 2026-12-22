package runtimeapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type teamTemplateVersionAPIRequest struct {
	ExpectedVersion int64 `json:"expected_version,omitempty"`
}

// ValidateTeamTemplate validates the persisted draft against the Team Template
// v1 schema.
func (h *Handler) ValidateTeamTemplate(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	blueprintStore, ok := store.(team.TeamTemplateRevisionStore)
	if !ok || blueprintStore == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_TEMPLATE_VALIDATE_UNAVAILABLE",
			"Team Template validation is unavailable for this runtime store", "unavailable", true)
		return
	}
	var request teamTemplateVersionAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	report, err := blueprintStore.ValidateTeamTemplate(r.Context(), team.TeamTemplateRevisionRequest{
		OwnerID:         identity.OwnerID,
		WorkspaceID:     identity.WorkspaceID,
		TemplateID:      strings.TrimSpace(mux.Vars(r)["id"]),
		ExpectedVersion: request.ExpectedVersion,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"validation":   report,
		"capabilities": h.teamTemplateCapabilities(store),
		"request_id":   teamProductRequestID(w, r),
	})
}

// PublishTeamTemplate creates an immutable Template revision. It does not
// create a Team Run or start execution.
func (h *Handler) PublishTeamTemplate(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	blueprintStore, ok := store.(team.TeamTemplateRevisionStore)
	if !ok || blueprintStore == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_TEMPLATE_PUBLISH_UNAVAILABLE",
			"Team Template publication is unavailable for this runtime store", "unavailable", true)
		return
	}
	var request teamTemplateVersionAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	if request.ExpectedVersion <= 0 {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID",
			"expected_version must be positive", "validation", false)
		return
	}
	requestID := teamProductRequestID(w, r)
	definition, revision, err := blueprintStore.PublishTeamTemplate(r.Context(), team.TeamTemplateRevisionRequest{
		OwnerID:         identity.OwnerID,
		WorkspaceID:     identity.WorkspaceID,
		TemplateID:      strings.TrimSpace(mux.Vars(r)["id"]),
		ExpectedVersion: request.ExpectedVersion,
		CreatedBy:       identity.OwnerID,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"template":     definition,
		"version":      revision.Version,
		"revision":     revision,
		"capabilities": h.teamTemplateCapabilities(store),
		"request_id":   requestID,
	})
}

// GetTeamTemplateVersion returns an immutable revision only within the
// authenticated owner/workspace scope.
func (h *Handler) GetTeamTemplateVersion(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	blueprintStore, ok := store.(team.TeamTemplateRevisionStore)
	if !ok || blueprintStore == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_TEMPLATE_VERSION_READ_UNAVAILABLE",
			"Team Template version reads are unavailable for this runtime store", "unavailable", true)
		return
	}
	version, err := strconv.ParseInt(strings.TrimSpace(mux.Vars(r)["version"]), 10, 64)
	if err != nil || version <= 0 {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID",
			"version must be a positive integer", "validation", false)
		return
	}
	revision, err := blueprintStore.GetTeamTemplateVersion(r.Context(), identity.OwnerID,
		identity.WorkspaceID, strings.TrimSpace(mux.Vars(r)["id"]), version)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"revision":     revision,
		"capabilities": h.teamTemplateCapabilities(store),
		"request_id":   teamProductRequestID(w, r),
	})
}
