package runtimeapi

import (
	"net/http"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// DeleteTeamDefinition archives a Definition so it disappears from listings
// without breaking Runs that still reference its id and version.
func (h *Handler) DeleteTeamDefinition(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	archiver, ok := store.(team.TeamDefinitionArchiver)
	if !ok || archiver == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_PRODUCT_RESOURCES_UNAVAILABLE",
			"Team Definition deletion is unavailable", "unavailable", true)
		return
	}
	definitionID := mux.Vars(r)["id"]
	// Confirm the workspace binding before archiving: OwnerID alone would let a
	// caller delete a Definition belonging to a different workspace.
	current, err := store.GetTeamDefinition(r.Context(), identity.OwnerID, definitionID)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if current == nil || current.WorkspaceID != identity.WorkspaceID {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_DEFINITION_NOT_FOUND", "Team Definition not found", "not_found", false)
		return
	}
	if err := archiver.ArchiveTeamDefinition(r.Context(), identity.OwnerID, identity.WorkspaceID, definitionID); err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"definition_id": definitionID,
		"archived":      true,
		"request_id":    teamProductRequestID(w, r),
	})
}

// DeleteTeamRun removes a never-started draft. Started and terminal Runs are
// retained as the execution record.
func (h *Handler) DeleteTeamRun(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	deleter, ok := store.(team.TeamRunDraftDeleter)
	if !ok || deleter == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_PRODUCT_RESOURCES_UNAVAILABLE",
			"Team Run deletion is unavailable", "unavailable", true)
		return
	}
	runID := mux.Vars(r)["id"]
	run, err := store.GetTeamRun(r.Context(), identity.OwnerID, runID)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if run == nil || run.WorkspaceID != identity.WorkspaceID {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_RUN_NOT_FOUND", "Team Run not found", "not_found", false)
		return
	}
	if err := deleter.DeleteTeamRunDraft(r.Context(), identity.OwnerID, identity.WorkspaceID, runID); err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run_id":     runID,
		"deleted":    true,
		"request_id": teamProductRequestID(w, r),
	})
}
