package runtimeapi

import (
	"net/http"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// ListTeamRunGates returns the durable gate state for one owner/workspace
// scoped Run. Gate state is projected by Start and advanced only by structured
// review outcomes; clients cannot mutate it through this endpoint.
func (h *Handler) ListTeamRunGates(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	reader, ok := store.(team.TeamRunGateReader)
	if !ok || reader == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_RUN_GATES_UNAVAILABLE",
			"Team Run gates are unavailable for this runtime store", "unavailable", true)
		return
	}
	runID := strings.TrimSpace(mux.Vars(r)["id"])
	gates, err := reader.ListTeamRunGates(r.Context(), identity.OwnerID, identity.WorkspaceID, runID)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run_id":       runID,
		"gates":        gates,
		"count":        len(gates),
		"capabilities": h.teamRunCapabilitiesWithLLM(store),
		"request_id":   teamProductRequestID(w, r),
	})
}
