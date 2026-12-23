package runtimeapi

import (
	"net/http"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// ListTeamRunTasks reads the execution tasks by Run identity. The Run ID is
// also the runtime execution identity, so there is no second ID to expose.
func (h *Handler) ListTeamRunTasks(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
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

	tasks, err := store.ListTeamRunTasks(r.Context(), identity.OwnerID, identity.WorkspaceID, runID, team.TaskFilter{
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
		"tasks":                tasks,
		"count":                len(tasks),
		"limit":                limit,
		"status":               statuses,
		"assignee":             assigneePtr,
		"parent_task_id":       parentTaskID,
		"task_ids":             taskIDs,
		"include_dependencies": includeDeps,
		"include_dependents":   includeDependents,
		"capabilities":         teamRunExecutionReadCapabilities(),
		"request_id":           teamProductRequestID(w, r),
	}
	if len(tasks) > 0 {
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

// ListTeamRunWorkers reads the Run's worker records by Run identity.
func (h *Handler) ListTeamRunWorkers(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	runID := strings.TrimSpace(mux.Vars(r)["id"])
	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_RUN_WORKER_FILTER_INVALID",
			"invalid limit", "validation", false)
		return
	}
	stateFilterRaw := strings.TrimSpace(r.URL.Query().Get("state"))
	var stateFilter *team.RunWorkerState
	if stateFilterRaw != "" {
		parsed, err := parseRunWorkerState(stateFilterRaw)
		if err != nil {
			writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_RUN_WORKER_FILTER_INVALID",
				err.Error(), "validation", false)
			return
		}
		stateFilter = &parsed
	}
	workers, err := store.ListTeamRunWorkers(
		r.Context(), identity.OwnerID, identity.WorkspaceID, runID,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if stateFilter != nil {
		filtered := make([]team.RunWorker, 0, len(workers))
		for _, worker := range workers {
			if worker.State == *stateFilter {
				filtered = append(filtered, worker)
			}
		}
		workers = filtered
	}
	if limit > 0 && len(workers) > limit {
		workers = workers[:limit]
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run_id":       runID,
		"workers":      workers,
		"count":        len(workers),
		"limit":        limit,
		"state":        stateFilter,
		"capabilities": teamRunExecutionReadCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func teamRunExecutionReadCapabilities() map[string]string {
	return map[string]string{
		"run_tasks_read":   "supported",
		"run_workers_read": "supported",
	}
}
