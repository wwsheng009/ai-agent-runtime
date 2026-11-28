package runtimeapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type compileTeamPlanAPIRequest struct {
	BlueprintID      string `json:"blueprint_id"`
	BlueprintVersion int64  `json:"blueprint_version"`
	PlanID           string `json:"plan_id,omitempty"`
	ExpectedRevision int64  `json:"expected_revision,omitempty"`
	Goal             string `json:"goal"`
}

// ListTeamPlans lists compiled Plans in the authenticated owner/workspace
// scope. A query-supplied owner or workspace is intentionally ignored.
func (h *Handler) ListTeamPlans(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamPlanRegistryStore(w, r)
	if !ok {
		return
	}
	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PLAN_INVALID",
			"invalid limit", "validation", false)
		return
	}
	plans, err := registry.ListTeamPlans(
		r.Context(),
		identity.OwnerID,
		identity.WorkspaceID,
		strings.TrimSpace(r.URL.Query().Get("status")),
		limit,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"plans":        plans,
		"count":        len(plans),
		"limit":        limit,
		"capabilities": teamPlanCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

// CompileTeamPlan compiles a published Blueprint revision into a new immutable
// Plan revision. Supplying plan_id and expected_revision appends a new revision
// to an existing Plan through the domain CAS fence.
func (h *Handler) CompileTeamPlan(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamPlanRegistryStore(w, r)
	if !ok {
		return
	}
	var request compileTeamPlanAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PLAN_INVALID",
			"Idempotency-Key header is required", "validation", false)
		return
	}
	plan, revision, err := registry.CompileTeamPlan(r.Context(), team.TeamPlanCompileRequest{
		OwnerID:          identity.OwnerID,
		WorkspaceID:      identity.WorkspaceID,
		BlueprintID:      request.BlueprintID,
		BlueprintVersion: request.BlueprintVersion,
		PlanID:           request.PlanID,
		ExpectedRevision: request.ExpectedRevision,
		Goal:             request.Goal,
		IdempotencyKey:   idempotencyKey,
		CreatedBy:        identity.OwnerID,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusCreated, map[string]interface{}{
		"plan":         plan,
		"revision":     revision,
		"capabilities": teamPlanCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

// GetTeamPlan returns the mutable Plan projection together with its latest
// immutable revision. Both reads are constrained by the same scope.
func (h *Handler) GetTeamPlan(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamPlanRegistryStore(w, r)
	if !ok {
		return
	}
	planID := strings.TrimSpace(mux.Vars(r)["id"])
	plan, err := registry.GetTeamPlan(r.Context(), identity.OwnerID, identity.WorkspaceID, planID)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if plan == nil {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_PLAN_NOT_FOUND",
			"Team Plan not found", "not_found", false)
		return
	}
	response := map[string]interface{}{
		"plan":         plan,
		"capabilities": teamPlanCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	}
	if plan.LatestRevision > 0 {
		revision, err := registry.GetTeamPlanRevision(
			r.Context(), identity.OwnerID, identity.WorkspaceID, plan.ID, plan.LatestRevision,
		)
		if err != nil {
			writeTeamProductStoreError(w, r, err)
			return
		}
		if revision == nil {
			writeTeamProductError(w, r, http.StatusNotFound, "TEAM_PLAN_REVISION_NOT_FOUND",
				"Team Plan revision not found", "not_found", false)
			return
		}
		response["revision"] = revision
	}
	writeTeamProductJSON(w, http.StatusOK, response)
}

// ListTeamPlanRevisions returns immutable revisions newest-first.
func (h *Handler) ListTeamPlanRevisions(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamPlanRegistryStore(w, r)
	if !ok {
		return
	}
	planID := strings.TrimSpace(mux.Vars(r)["id"])
	revisions, err := registry.ListTeamPlanRevisions(
		r.Context(), identity.OwnerID, identity.WorkspaceID, planID,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"plan_id":      planID,
		"revisions":    revisions,
		"count":        len(revisions),
		"capabilities": teamPlanCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

// GetTeamPlanRevision returns one immutable compiled Plan revision.
func (h *Handler) GetTeamPlanRevision(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamPlanRegistryStore(w, r)
	if !ok {
		return
	}
	revisionNumber, err := strconv.ParseInt(strings.TrimSpace(mux.Vars(r)["revision"]), 10, 64)
	if err != nil || revisionNumber <= 0 {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PLAN_INVALID",
			"revision must be a positive integer", "validation", false)
		return
	}
	revision, err := registry.GetTeamPlanRevision(
		r.Context(),
		identity.OwnerID,
		identity.WorkspaceID,
		strings.TrimSpace(mux.Vars(r)["id"]),
		revisionNumber,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if revision == nil {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_PLAN_REVISION_NOT_FOUND",
			"Team Plan revision not found", "not_found", false)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"revision":     revision,
		"capabilities": teamPlanCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func (h *Handler) teamPlanRegistryStore(w http.ResponseWriter, r *http.Request) (team.TeamPlanRegistry, bool) {
	store := h.getTeamStore()
	registry, ok := store.(team.TeamPlanRegistry)
	if !ok || registry == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_PLAN_REGISTRY_UNAVAILABLE",
			"Team Plan Registry is unavailable for this runtime store", "unavailable", true)
		return nil, false
	}
	return registry, true
}

func teamPlanCapabilities() map[string]string {
	return map[string]string{
		"plan_read":          "supported",
		"plan_list":          "supported",
		"plan_compile":       "supported",
		"plan_revision_read": "supported",
		"plan_revision_list": "supported",
		"plan_graph":         "supported",
		"plan_run_binding":   "supported",
		"gate_runtime":       "unsupported",
	}
}
