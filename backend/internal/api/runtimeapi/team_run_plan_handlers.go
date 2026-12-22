package runtimeapi

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type updateTeamRunPlanAPIRequest struct {
	ExpectedVersion int64           `json:"expected_version"`
	Plan            json.RawMessage `json:"plan"`
	ProposalHash    string          `json:"proposal_hash,omitempty"`
}

func (h *Handler) GetTeamRunPlan(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	editor, ok := h.teamRunPlanEditor(w, r)
	if !ok {
		return
	}
	run, err := editor.GetTeamRunPlan(r.Context(), identity.OwnerID, identity.WorkspaceID, mux.Vars(r)["id"])
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run":          run,
		"capabilities": h.teamRunPlanCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func (h *Handler) UpdateTeamRunPlan(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	editor, ok := h.teamRunPlanEditor(w, r)
	if !ok {
		return
	}
	var request updateTeamRunPlanAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	if len(strings.TrimSpace(string(request.Plan))) == 0 {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID",
			"plan is required", "validation", false)
		return
	}
	run, err := editor.UpdateTeamRunPlan(r.Context(), team.TeamRunPlanUpdateRequest{
		OwnerID:         identity.OwnerID,
		WorkspaceID:     identity.WorkspaceID,
		RunID:           mux.Vars(r)["id"],
		ExpectedVersion: request.ExpectedVersion,
		PlanConfig:      request.Plan,
		CreatedBy:       identity.OwnerID,
		ProposalHash:    strings.TrimSpace(request.ProposalHash),
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	payload := map[string]interface{}{
		"run":          run,
		"capabilities": h.teamRunPlanCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	}
	if proposalHash := strings.TrimSpace(request.ProposalHash); proposalHash != "" {
		payload["proposal_hash"] = proposalHash
	}
	writeTeamProductJSON(w, http.StatusOK, payload)
}

func (h *Handler) teamRunPlanEditor(w http.ResponseWriter, r *http.Request) (team.TeamRunPlanEditor, bool) {
	store := h.getTeamStore()
	editor, ok := store.(team.TeamRunPlanEditor)
	if !ok || editor == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_RUN_PLAN_UNAVAILABLE",
			"Team Run plan editing is unavailable for this runtime store", "unavailable", true)
		return nil, false
	}
	return editor, true
}

func (h *Handler) teamRunPlanCapabilities() map[string]string {
	store := h.getTeamStore()
	h.configureTeamRunRoutePreview(store)
	if productStore, ok := store.(team.TeamTemplateRunStore); ok {
		return h.teamRunCapabilitiesWithLLM(productStore)
	}
	return map[string]string{}
}
