package runtimeapi

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type bindTeamRunPlanAPIRequest struct {
	ExpectedVersion  int64  `json:"expected_version"`
	Source           string `json:"source,omitempty"`
	PlanID           string `json:"plan_id,omitempty"`
	PlanRevision     int64  `json:"plan_revision,omitempty"`
	BlueprintID      string `json:"blueprint_id,omitempty"`
	BlueprintVersion int64  `json:"blueprint_version,omitempty"`
	Goal             string `json:"goal,omitempty"`
}

type updateTeamRunPlanAPIRequest struct {
	ExpectedVersion int64           `json:"expected_version"`
	Plan            json.RawMessage `json:"plan"`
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
	state, err := editor.GetTeamRunPlan(r.Context(), identity.OwnerID, identity.WorkspaceID, mux.Vars(r)["id"])
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run":                state.Run,
		"plan_edit":          state.PlanEdit,
		"execution_snapshot": state.ExecutionSnapshot,
		"capabilities":       h.teamRunPlanCapabilities(),
		"request_id":         teamProductRequestID(w, r),
	})
}

func (h *Handler) BindTeamRunPlan(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	editor, ok := h.teamRunPlanEditor(w, r)
	if !ok {
		return
	}
	var request bindTeamRunPlanAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID",
			"Idempotency-Key header is required", "validation", false)
		return
	}
	state, err := editor.BindTeamRunPlan(r.Context(), team.TeamRunPlanBindRequest{
		OwnerID:          identity.OwnerID,
		WorkspaceID:      identity.WorkspaceID,
		RunID:            mux.Vars(r)["id"],
		ExpectedVersion:  request.ExpectedVersion,
		Source:           request.Source,
		PlanID:           request.PlanID,
		PlanRevision:     request.PlanRevision,
		BlueprintID:      request.BlueprintID,
		BlueprintVersion: request.BlueprintVersion,
		Goal:             request.Goal,
		IdempotencyKey:   idempotencyKey,
		CreatedBy:        identity.OwnerID,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run":                state.Run,
		"plan_edit":          state.PlanEdit,
		"execution_snapshot": state.ExecutionSnapshot,
		"capabilities":       h.teamRunPlanCapabilities(),
		"request_id":         teamProductRequestID(w, r),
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
	state, err := editor.UpdateTeamRunPlan(r.Context(), team.TeamRunPlanUpdateRequest{
		OwnerID:         identity.OwnerID,
		WorkspaceID:     identity.WorkspaceID,
		RunID:           mux.Vars(r)["id"],
		ExpectedVersion: request.ExpectedVersion,
		PlanConfig:      request.Plan,
		CreatedBy:       identity.OwnerID,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run":                state.Run,
		"plan_edit":          state.PlanEdit,
		"execution_snapshot": state.ExecutionSnapshot,
		"capabilities":       h.teamRunPlanCapabilities(),
		"request_id":         teamProductRequestID(w, r),
	})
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
	if productStore, ok := store.(team.TeamDefinitionRunStore); ok {
		return teamRunCapabilities(productStore)
	}
	return map[string]string{}
}
