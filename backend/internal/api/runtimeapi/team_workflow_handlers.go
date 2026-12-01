package runtimeapi

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type createTeamWorkflowAPIRequest struct {
	Config json.RawMessage `json:"config"`
}

type updateTeamWorkflowAPIRequest struct {
	ExpectedVersion int64           `json:"expected_version"`
	Config          json.RawMessage `json:"config"`
}

type publishTeamWorkflowAPIRequest struct {
	ExpectedVersion int64 `json:"expected_version"`
	Version         int64 `json:"version,omitempty"`
}

type cloneTeamWorkflowAPIRequest struct {
	WorkflowKey   string `json:"workflow_key,omitempty"`
	Name          string `json:"name,omitempty"`
	Description   string `json:"description,omitempty"`
	SourceVersion int64  `json:"source_version,omitempty"`
}

// ListTeamWorkflows returns only Workflows in the authenticated
// owner/workspace scope. The status and limit filters are query-only
// conveniences; neither can widen the identity scope.
func (h *Handler) ListTeamWorkflows(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamWorkflowRegistryStore(w, r)
	if !ok {
		return
	}
	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_WORKFLOW_INVALID",
			"invalid limit", "validation", false)
		return
	}
	workflows, err := registry.ListTeamWorkflows(
		r.Context(), identity.OwnerID, identity.WorkspaceID,
		strings.TrimSpace(r.URL.Query().Get("status")), limit,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"workflows":    workflows,
		"count":        len(workflows),
		"limit":        limit,
		"capabilities": teamWorkflowCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

// CreateTeamWorkflow stores the first immutable Workflow revision. Owner and
// workspace are always taken from the trusted request identity.
func (h *Handler) CreateTeamWorkflow(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamWorkflowRegistryStore(w, r)
	if !ok {
		return
	}
	var request createTeamWorkflowAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	workflow, err := registry.CreateTeamWorkflow(r.Context(), team.TeamWorkflowCreateRequest{
		OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
		CreatedBy: identity.OwnerID, Config: request.Config,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	version, err := registry.GetTeamWorkflowVersion(
		r.Context(), identity.OwnerID, identity.WorkspaceID, workflow.ID, workflow.LatestVersion,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusCreated, map[string]interface{}{
		"workflow":     workflow,
		"version":      version,
		"capabilities": teamWorkflowCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

// GetTeamWorkflow returns the mutable registry projection and its latest
// immutable revision.
func (h *Handler) GetTeamWorkflow(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamWorkflowRegistryStore(w, r)
	if !ok {
		return
	}
	workflow, ok := h.getScopedTeamWorkflow(w, r, registry, identity)
	if !ok {
		return
	}
	version, err := registry.GetTeamWorkflowVersion(
		r.Context(), identity.OwnerID, identity.WorkspaceID, workflow.ID, workflow.LatestVersion,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"workflow":     workflow,
		"version":      version,
		"capabilities": teamWorkflowCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

// UpdateTeamWorkflow appends an immutable revision using latest_version as a
// compare-and-swap fence. Workflow identity fields remain stable in the store.
func (h *Handler) UpdateTeamWorkflow(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamWorkflowRegistryStore(w, r)
	if !ok {
		return
	}
	var request updateTeamWorkflowAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	workflow, err := registry.UpdateTeamWorkflow(r.Context(), team.TeamWorkflowUpdateRequest{
		ID:      strings.TrimSpace(mux.Vars(r)["id"]),
		OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
		ExpectedVersion: request.ExpectedVersion, CreatedBy: identity.OwnerID,
		Config: request.Config,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	version, err := registry.GetTeamWorkflowVersion(
		r.Context(), identity.OwnerID, identity.WorkspaceID, workflow.ID, workflow.LatestVersion,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"workflow":     workflow,
		"version":      version,
		"capabilities": teamWorkflowCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func (h *Handler) ListTeamWorkflowVersions(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamWorkflowRegistryStore(w, r)
	if !ok {
		return
	}
	versions, err := registry.ListTeamWorkflowVersions(
		r.Context(), identity.OwnerID, identity.WorkspaceID, strings.TrimSpace(mux.Vars(r)["id"]),
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"workflow_id":  strings.TrimSpace(mux.Vars(r)["id"]),
		"versions":     versions,
		"count":        len(versions),
		"capabilities": teamWorkflowCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func (h *Handler) GetTeamWorkflowVersion(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamWorkflowRegistryStore(w, r)
	if !ok {
		return
	}
	versionNumber, err := strconv.ParseInt(strings.TrimSpace(mux.Vars(r)["version"]), 10, 64)
	if err != nil || versionNumber <= 0 {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_WORKFLOW_INVALID",
			"version must be a positive integer", "validation", false)
		return
	}
	version, err := registry.GetTeamWorkflowVersion(
		r.Context(), identity.OwnerID, identity.WorkspaceID,
		strings.TrimSpace(mux.Vars(r)["id"]), versionNumber,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"version":      version,
		"capabilities": teamWorkflowCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func (h *Handler) PublishTeamWorkflow(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamWorkflowRegistryStore(w, r)
	if !ok {
		return
	}
	var request publishTeamWorkflowAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	if request.ExpectedVersion <= 0 {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_WORKFLOW_INVALID",
			"expected_version must be positive", "validation", false)
		return
	}
	workflow, err := registry.PublishTeamWorkflow(r.Context(), team.TeamWorkflowPublishRequest{
		ID:      strings.TrimSpace(mux.Vars(r)["id"]),
		OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
		ExpectedVersion: request.ExpectedVersion, Version: request.Version,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	version, err := registry.GetTeamWorkflowVersion(
		r.Context(), identity.OwnerID, identity.WorkspaceID,
		workflow.ID, workflow.PublishedVersion,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"workflow":     workflow,
		"version":      version,
		"capabilities": teamWorkflowCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func (h *Handler) ArchiveTeamWorkflow(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamWorkflowRegistryStore(w, r)
	if !ok {
		return
	}
	workflowID := strings.TrimSpace(mux.Vars(r)["id"])
	if err := registry.ArchiveTeamWorkflow(r.Context(), team.TeamWorkflowArchiveRequest{
		ID: workflowID, OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
	}); err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"workflow_id": workflowID,
		"archived":    true,
		"request_id":  teamProductRequestID(w, r),
	})
}

func (h *Handler) CloneTeamWorkflow(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamWorkflowRegistryStore(w, r)
	if !ok {
		return
	}
	var request cloneTeamWorkflowAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	workflow, err := registry.CloneTeamWorkflow(r.Context(), team.TeamWorkflowCloneRequest{
		ID:      strings.TrimSpace(mux.Vars(r)["id"]),
		OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
		CreatedBy: identity.OwnerID, WorkflowKey: request.WorkflowKey,
		Name: request.Name, Description: request.Description,
		SourceVersion: request.SourceVersion,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	version, err := registry.GetTeamWorkflowVersion(
		r.Context(), identity.OwnerID, identity.WorkspaceID, workflow.ID, workflow.LatestVersion,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusCreated, map[string]interface{}{
		"workflow":     workflow,
		"version":      version,
		"capabilities": teamWorkflowCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func (h *Handler) teamWorkflowRegistryStore(w http.ResponseWriter, r *http.Request) (team.TeamWorkflowRegistry, bool) {
	store := h.getTeamStore()
	registry, ok := store.(team.TeamWorkflowRegistry)
	if !ok || registry == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_WORKFLOW_REGISTRY_UNAVAILABLE",
			"Team Workflow Registry is unavailable for this runtime store", "unavailable", true)
		return nil, false
	}
	return registry, true
}

func (h *Handler) getScopedTeamWorkflow(w http.ResponseWriter, r *http.Request, registry team.TeamWorkflowRegistry, identity teamProductIdentity) (*team.TeamWorkflow, bool) {
	workflow, err := registry.GetTeamWorkflow(
		r.Context(), identity.OwnerID, identity.WorkspaceID, strings.TrimSpace(mux.Vars(r)["id"]),
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return nil, false
	}
	if workflow == nil {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_WORKFLOW_NOT_FOUND",
			"Team Workflow not found", "not_found", false)
		return nil, false
	}
	return workflow, true
}

func teamWorkflowCapabilities() map[string]string {
	return map[string]string{
		"workflow_read":         "supported",
		"workflow_list":         "supported",
		"workflow_create":       "supported",
		"workflow_update":       "supported",
		"workflow_publish":      "supported",
		"workflow_archive":      "supported",
		"workflow_clone":        "supported",
		"workflow_version_read": "supported",
		"planner_compile":       "unsupported",
		"gate_runtime":          "unsupported",
	}
}
