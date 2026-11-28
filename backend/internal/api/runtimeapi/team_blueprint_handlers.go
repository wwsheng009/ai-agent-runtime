package runtimeapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type teamBlueprintVersionAPIRequest struct {
	ExpectedVersion int64 `json:"expected_version,omitempty"`
}

// ValidateTeamDefinition validates the persisted draft against Blueprint v1.
// Unresolved Profile references are returned as warnings; publication is the
// operation that requires every reference to resolve to an immutable revision.
func (h *Handler) ValidateTeamDefinition(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	blueprintStore, ok := store.(team.TeamDefinitionBlueprintStore)
	if !ok || blueprintStore == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_DEFINITION_VALIDATE_UNAVAILABLE",
			"Team Blueprint validation is unavailable for this runtime store", "unavailable", true)
		return
	}
	var request teamBlueprintVersionAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	report, err := blueprintStore.ValidateTeamDefinition(r.Context(), team.TeamDefinitionBlueprintRequest{
		OwnerID:         identity.OwnerID,
		WorkspaceID:     identity.WorkspaceID,
		DefinitionID:    strings.TrimSpace(mux.Vars(r)["id"]),
		ExpectedVersion: request.ExpectedVersion,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"validation":   report,
		"capabilities": teamDefinitionCapabilities(store),
		"request_id":   teamProductRequestID(w, r),
	})
}

// PublishTeamDefinition creates an immutable Blueprint revision. It does not
// create a Team Run or start execution.
func (h *Handler) PublishTeamDefinition(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	blueprintStore, ok := store.(team.TeamDefinitionBlueprintStore)
	if !ok || blueprintStore == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_DEFINITION_PUBLISH_UNAVAILABLE",
			"Team Blueprint publication is unavailable for this runtime store", "unavailable", true)
		return
	}
	var request teamBlueprintVersionAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	if request.ExpectedVersion <= 0 {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID",
			"expected_version must be positive", "validation", false)
		return
	}
	requestID := teamProductRequestID(w, r)
	definition, revision, err := blueprintStore.PublishTeamDefinition(r.Context(), team.TeamDefinitionBlueprintRequest{
		OwnerID:         identity.OwnerID,
		WorkspaceID:     identity.WorkspaceID,
		DefinitionID:    strings.TrimSpace(mux.Vars(r)["id"]),
		ExpectedVersion: request.ExpectedVersion,
		CreatedBy:       identity.OwnerID,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"definition":   definition,
		"version":      revision.Version,
		"revision":     revision,
		"capabilities": teamDefinitionCapabilities(store),
		"request_id":   requestID,
	})
}

// GetTeamDefinitionVersion returns an immutable revision only within the
// authenticated owner/workspace scope.
func (h *Handler) GetTeamDefinitionVersion(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	blueprintStore, ok := store.(team.TeamDefinitionBlueprintStore)
	if !ok || blueprintStore == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_DEFINITION_VERSION_READ_UNAVAILABLE",
			"Team Blueprint version reads are unavailable for this runtime store", "unavailable", true)
		return
	}
	version, err := strconv.ParseInt(strings.TrimSpace(mux.Vars(r)["version"]), 10, 64)
	if err != nil || version <= 0 {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID",
			"version must be a positive integer", "validation", false)
		return
	}
	revision, err := blueprintStore.GetTeamDefinitionVersion(r.Context(), identity.OwnerID,
		identity.WorkspaceID, strings.TrimSpace(mux.Vars(r)["id"]), version)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"revision":     revision,
		"capabilities": teamDefinitionCapabilities(store),
		"request_id":   teamProductRequestID(w, r),
	})
}
