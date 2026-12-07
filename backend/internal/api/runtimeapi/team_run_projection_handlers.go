package runtimeapi

import (
	"net/http"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// ListTeamRunTasks reads the execution task projection by Run identity.
// Callers do not need to know the internal legacy Team id used by the
// scheduler; the response exposes it only for diagnostics.
func (h *Handler) ListTeamRunTasks(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	projection, ok := store.(team.TeamRunProjectionReader)
	if !ok {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_RUN_PROJECTION_UNAVAILABLE",
			"Team Run task projection is unavailable", "unavailable", true)
		return
	}
	runID := strings.TrimSpace(mux.Vars(r)["id"])
	statuses, err := parseTaskStatuses(r.URL.Query().Get("status"))
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_RUN_TASK_FILTER_INVALID",
			err.Error(), "validation", false)
		return
	}
	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_RUN_TASK_FILTER_INVALID",
			"invalid limit", "validation", false)
		return
	}
	assignee := strings.TrimSpace(r.URL.Query().Get("assignee"))
	var assigneePtr *string
	if assignee != "" {
		assigneePtr = &assignee
	}
	parentTaskParam := strings.TrimSpace(r.URL.Query().Get("parent_task_id"))
	var parentTaskID *string
	if parentTaskParam != "" {
		if strings.EqualFold(parentTaskParam, "null") || strings.EqualFold(parentTaskParam, "root") {
			parentTaskParam = ""
		}
		parentTaskID = &parentTaskParam
	}
	includeDeps := parseOptionalBoolDefault(r.URL.Query().Get("include_dependencies"), true)
	includeDependents := parseOptionalBool(r.URL.Query().Get("include_dependents"))
	taskIDs := parseIDList(r.URL.Query().Get("task_ids"))

	tasks, legacyTeamID, err := projection.ListTeamRunTasks(r.Context(), identity.OwnerID, identity.WorkspaceID, runID, team.TaskFilter{
		Status:       statuses,
		Assignee:     assigneePtr,
		ParentTaskID: parentTaskID,
		Limit:        limit,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if len(taskIDs) > 0 {
		allowed := make(map[string]struct{}, len(taskIDs))
		for _, id := range taskIDs {
			allowed[id] = struct{}{}
		}
		filtered := make([]team.Task, 0, len(tasks))
		for _, task := range tasks {
			if _, ok := allowed[task.ID]; ok {
				filtered = append(filtered, task)
			}
		}
		tasks = filtered
	}
	response := map[string]interface{}{
		"run_id":               runID,
		"legacy_team_id":       legacyTeamID,
		"tasks":                tasks,
		"count":                len(tasks),
		"limit":                limit,
		"status":               statuses,
		"assignee":             assigneePtr,
		"parent_task_id":       parentTaskID,
		"task_ids":             taskIDs,
		"include_dependencies": includeDeps,
		"include_dependents":   includeDependents,
		"capabilities":         teamRunProjectionCapabilities(store),
		"request_id":           teamProductRequestID(w, r),
	}
	if store, ok := store.(team.Store); ok && legacyTeamID != "" && len(tasks) > 0 {
		if includeDeps {
			depsByTask := make(map[string][]string, len(tasks))
			for _, task := range tasks {
				deps, err := store.ListTaskDependencies(r.Context(), task.ID)
				if err != nil {
					writeTeamProductStoreError(w, r, err)
					return
				}
				depsByTask[task.ID] = deps
			}
			response["dependencies"] = depsByTask
		}
		if includeDependents {
			dependentsByTask := make(map[string][]string, len(tasks))
			for _, task := range tasks {
				dependents, err := store.ListTaskDependents(r.Context(), task.ID)
				if err != nil {
					writeTeamProductStoreError(w, r, err)
					return
				}
				dependentsByTask[task.ID] = dependents
			}
			response["dependents"] = dependentsByTask
		}
	}
	writeTeamProductJSON(w, http.StatusOK, response)
}

// ListTeamRunTeammates reads the teammate projection by Run identity.
func (h *Handler) ListTeamRunTeammates(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	projection, ok := store.(team.TeamRunProjectionReader)
	if !ok {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_RUN_PROJECTION_UNAVAILABLE",
			"Team Run teammate projection is unavailable", "unavailable", true)
		return
	}
	runID := strings.TrimSpace(mux.Vars(r)["id"])
	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_RUN_TEAMMATE_FILTER_INVALID",
			"invalid limit", "validation", false)
		return
	}
	stateFilterRaw := strings.TrimSpace(r.URL.Query().Get("state"))
	var stateFilter *team.TeammateState
	if stateFilterRaw != "" {
		parsed, err := parseTeammateState(stateFilterRaw)
		if err != nil {
			writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_RUN_TEAMMATE_FILTER_INVALID",
				err.Error(), "validation", false)
			return
		}
		stateFilter = &parsed
	}
	teammates, legacyTeamID, err := projection.ListTeamRunTeammates(
		r.Context(), identity.OwnerID, identity.WorkspaceID, runID,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if stateFilter != nil {
		filtered := make([]team.Teammate, 0, len(teammates))
		for _, mate := range teammates {
			if mate.State == *stateFilter {
				filtered = append(filtered, mate)
			}
		}
		teammates = filtered
	}
	if limit > 0 && len(teammates) > limit {
		teammates = teammates[:limit]
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run_id":         runID,
		"legacy_team_id": legacyTeamID,
		"teammates":      teammates,
		"count":          len(teammates),
		"limit":          limit,
		"state":          stateFilter,
		"capabilities":   teamRunProjectionCapabilities(store),
		"request_id":     teamProductRequestID(w, r),
	})
}

func teamRunProjectionCapabilities(store team.TeamDefinitionRunStore) map[string]string {
	read := "unsupported"
	if _, ok := store.(team.TeamRunProjectionReader); ok {
		read = "supported"
	}
	return map[string]string{
		"run_tasks_read":     read,
		"run_teammates_read": read,
	}
}
