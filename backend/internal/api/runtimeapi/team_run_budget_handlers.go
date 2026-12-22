package runtimeapi

import (
	"net/http"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// GetTeamRunBudget returns the frozen budget limits and durable usage for one
// owner/workspace-scoped Product Run. Budget state is read-only here; usage is
// recorded by task execution and exhaustion is enforced by the scheduler.
func (h *Handler) GetTeamRunBudget(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	reader, ok := store.(team.TeamRunBudgetReader)
	if !ok || reader == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_RUN_BUDGET_UNAVAILABLE",
			"Team Run budget state is unavailable for this runtime store", "unavailable", true)
		return
	}
	runID := strings.TrimSpace(mux.Vars(r)["id"])
	budget, err := reader.GetTeamRunBudget(r.Context(), identity.OwnerID, identity.WorkspaceID, runID)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run_id":       runID,
		"budget":       budget,
		"capabilities": h.teamRunCapabilitiesWithLLM(store),
		"request_id":   teamProductRequestID(w, r),
	})
}
