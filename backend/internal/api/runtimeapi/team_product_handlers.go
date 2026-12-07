package runtimeapi

import (
	"encoding/json"
	stderrors "errors"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

const maxTeamProductRequestBytes = 2 << 20

type createTeamDefinitionAPIRequest struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Config      json.RawMessage `json:"config"`
}

type updateTeamDefinitionAPIRequest struct {
	ExpectedVersion int64           `json:"expected_version"`
	Name            string          `json:"name"`
	Description     string          `json:"description,omitempty"`
	Config          json.RawMessage `json:"config"`
}

type createTeamRunDraftAPIRequest struct {
	DefinitionID              string          `json:"definition_id,omitempty"`
	ExpectedDefinitionVersion int64           `json:"expected_definition_version,omitempty"`
	PlanID                    string          `json:"plan_id,omitempty"`
	PlanRevision              int64           `json:"plan_revision,omitempty"`
	Goal                      string          `json:"goal"`
	Config                    json.RawMessage `json:"config,omitempty"`
}

type startTeamRunAPIRequest struct {
	ExpectedVersion int64 `json:"expected_version"`
}

type promptPreviewTeamRunAPIRequest struct {
	MemberID string `json:"member_id"`
	TaskID   string `json:"task_id"`
}

type teamRunOperationAPIResponse struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Status    string `json:"status"`
	RunID     string `json:"run_id"`
	EventSeq  int64  `json:"event_seq"`
	RequestID string `json:"request_id,omitempty"`
}

// ListTeamDefinitions lists only Definitions owned by the verified caller in
// the workspace asserted by that same trusted identity.
func (h *Handler) ListTeamDefinitions(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID", "invalid limit", "validation", false)
		return
	}
	definitions, err := store.ListTeamDefinitions(r.Context(), identity.OwnerID, identity.WorkspaceID, limit)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"definitions":  definitions,
		"count":        len(definitions),
		"limit":        limit,
		"capabilities": teamDefinitionCapabilities(store),
		"request_id":   teamProductRequestID(w, r),
	})
}

// CreateTeamDefinition creates reusable configuration owned by the verified
// caller. Owner and workspace are deliberately derived from trusted claims or
// a configured API-key binding, never from request JSON.
func (h *Handler) CreateTeamDefinition(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	var request createTeamDefinitionAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	definition, err := store.CreateTeamDefinition(r.Context(), team.TeamDefinitionCreateRequest{
		OwnerID:     identity.OwnerID,
		WorkspaceID: identity.WorkspaceID,
		Name:        request.Name,
		Description: request.Description,
		Config:      request.Config,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusCreated, map[string]interface{}{
		"definition":   definition,
		"capabilities": teamDefinitionCapabilities(store),
		"request_id":   teamProductRequestID(w, r),
	})
}

// GetTeamDefinition returns a Definition only when both the owner and
// workspace match the verified request identity. A mismatch is intentionally
// indistinguishable from a missing resource.
func (h *Handler) GetTeamDefinition(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	definition, err := store.GetTeamDefinition(r.Context(), identity.OwnerID, mux.Vars(r)["id"])
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if definition == nil || definition.WorkspaceID != identity.WorkspaceID {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_DEFINITION_NOT_FOUND", "Team Definition not found", "not_found", false)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"definition":   definition,
		"capabilities": teamDefinitionCapabilities(store),
		"request_id":   teamProductRequestID(w, r),
	})
}

// UpdateTeamDefinition performs a compare-and-swap update after checking the
// immutable workspace binding. Lifecycle fields are not accepted here.
func (h *Handler) UpdateTeamDefinition(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	definitionID := strings.TrimSpace(mux.Vars(r)["id"])
	current, err := store.GetTeamDefinition(r.Context(), identity.OwnerID, definitionID)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if current == nil || current.WorkspaceID != identity.WorkspaceID {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_DEFINITION_NOT_FOUND", "Team Definition not found", "not_found", false)
		return
	}
	var request updateTeamDefinitionAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	definition, err := store.UpdateTeamDefinition(r.Context(), team.TeamDefinitionUpdateRequest{
		ID:              definitionID,
		OwnerID:         identity.OwnerID,
		ExpectedVersion: request.ExpectedVersion,
		Name:            request.Name,
		Description:     request.Description,
		Config:          request.Config,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"definition":   definition,
		"capabilities": teamDefinitionCapabilities(store),
		"request_id":   teamProductRequestID(w, r),
	})
}

// ListTeamRuns returns only the verified caller's Runs in the trusted
// workspace. Legacy Team records remain a separate compatibility surface.
func (h *Handler) ListTeamRuns(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID", "invalid limit", "validation", false)
		return
	}
	sourceSessionID := strings.TrimSpace(r.URL.Query().Get("source_session_id"))
	var runs []team.TeamRun
	if sourceSessionID != "" {
		sourceLister, ok := store.(team.TeamRunSourceListStore)
		if !ok || sourceLister == nil {
			writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_RUN_SOURCE_FILTER_UNAVAILABLE",
				"Filtering Team Runs by source session is unavailable for this runtime store", "unavailable", true)
			return
		}
		runs, err = sourceLister.ListTeamRunsBySourceSession(
			r.Context(), identity.OwnerID, identity.WorkspaceID, sourceSessionID, limit,
		)
	} else {
		runs, err = store.ListTeamRuns(r.Context(), identity.OwnerID, identity.WorkspaceID, limit)
	}
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"runs":              runs,
		"count":             len(runs),
		"limit":             limit,
		"source_session_id": sourceSessionID,
		"capabilities":      teamRunCapabilities(store),
		"request_id":        teamProductRequestID(w, r),
	})
}

// CreateTeamRunDraft creates only an inert immutable-snapshot draft. No Team
// execution or lifecycle operation is implied by this endpoint.
func (h *Handler) CreateTeamRunDraft(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	var request createTeamRunDraftAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID", "Idempotency-Key header is required", "validation", false)
		return
	}
	requestID := teamProductRequestID(w, r)
	run, err := store.CreateTeamRunDraft(r.Context(), team.TeamRunCreateRequest{
		OwnerID:                   identity.OwnerID,
		WorkspaceID:               identity.WorkspaceID,
		RequestedBy:               identity.OwnerID,
		DefinitionID:              request.DefinitionID,
		ExpectedDefinitionVersion: request.ExpectedDefinitionVersion,
		PlanID:                    request.PlanID,
		PlanRevision:              request.PlanRevision,
		Goal:                      request.Goal,
		Config:                    request.Config,
		IdempotencyKey:            idempotencyKey,
		RequestID:                 requestID,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusCreated, map[string]interface{}{
		"run":          run,
		"capabilities": teamRunCapabilities(store),
		"request_id":   requestID,
	})
}

// StartTeamRun performs the only currently supported product lifecycle
// mutation. The store atomically validates the immutable snapshot, projects
// the legacy Team runtime, records a durable start event, and transitions the
// Run. The existing supervisor/orchestrator remains the execution authority.
func (h *Handler) StartTeamRun(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	productStore, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	starter, ok := productStore.(team.TeamRunStarter)
	if !ok || starter == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_RUN_START_UNAVAILABLE",
			"Team Run Start is unavailable for this runtime store", "unavailable", true)
		return
	}
	var request startTeamRunAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID",
			"Idempotency-Key header is required", "validation", false)
		return
	}
	runID := strings.TrimSpace(mux.Vars(r)["id"])
	current, err := productStore.GetTeamRun(r.Context(), identity.OwnerID, runID)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if current == nil || current.WorkspaceID != identity.WorkspaceID {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_RUN_NOT_FOUND", "Team Run not found", "not_found", false)
		return
	}
	if artifactStore, ok := productStore.(team.TeamRunArtifactStore); ok && artifactStore != nil &&
		artifactStore.TeamRunArtifactStorageEnabled() {
		// Start performs the bounded retention sweep promised by the artifact
		// lifecycle. A sweep failure must not block Run execution.
		_, _ = artifactStore.SweepExpiredTeamRunArtifacts(
			r.Context(), identity.OwnerID, identity.WorkspaceID, team.TeamRunArtifactDefaultPruneLimit,
		)
	}
	requestID := teamProductRequestID(w, r)
	run, err := starter.StartTeamRun(r.Context(), team.TeamRunStartRequest{
		OwnerID:         identity.OwnerID,
		WorkspaceID:     identity.WorkspaceID,
		RunID:           runID,
		ExpectedVersion: request.ExpectedVersion,
		IdempotencyKey:  idempotencyKey,
		RequestID:       requestID,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if lifecycle := h.teamLifecycleService(); lifecycle != nil {
		lifecycle.SyncLoops()
	}
	response := map[string]interface{}{
		"run":          run,
		"capabilities": teamRunCapabilities(productStore),
		"request_id":   requestID,
	}
	if run != nil && strings.TrimSpace(run.StartOperationID) != "" {
		operation := teamRunOperationAPIResponse{
			ID:        strings.TrimSpace(run.StartOperationID),
			Kind:      team.TeamRunStartOperationKind,
			Status:    team.TeamRunOperationStatusCompleted,
			RunID:     run.ID,
			EventSeq:  run.EventSeq,
			RequestID: run.StartOperationRequestID,
		}
		response["operation_id"] = operation.ID
		response["operation"] = operation
	}
	writeTeamProductJSON(w, http.StatusOK, response)
}

// GetTeamRun is owner/workspace scoped and deliberately returns a not-found
// response for resources belonging to another workspace.
func (h *Handler) GetTeamRun(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	run, err := store.GetTeamRun(r.Context(), identity.OwnerID, mux.Vars(r)["id"])
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if run == nil || run.WorkspaceID != identity.WorkspaceID {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_RUN_NOT_FOUND", "Team Run not found", "not_found", false)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run":          run,
		"capabilities": teamRunCapabilities(store),
		"request_id":   teamProductRequestID(w, r),
	})
}

// GetTeamRunPreflight evaluates the immutable Run snapshot without creating a
// legacy Team or changing any lifecycle state. The Start handler repeats the
// same checks inside its transaction, so this response is explanatory rather
// than a client-supplied readiness assertion.
func (h *Handler) GetTeamRunPreflight(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	preflighter, ok := store.(team.TeamRunPreflighter)
	if !ok || preflighter == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_RUN_PREFLIGHT_UNAVAILABLE",
			"Team Run preflight is unavailable for this runtime store", "unavailable", true)
		return
	}
	runID := strings.TrimSpace(mux.Vars(r)["id"])
	run, err := store.GetTeamRun(r.Context(), identity.OwnerID, runID)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if run == nil || run.WorkspaceID != identity.WorkspaceID {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_RUN_NOT_FOUND", "Team Run not found", "not_found", false)
		return
	}
	report, err := preflighter.PreflightTeamRun(r.Context(), team.TeamRunPreflightRequest{
		OwnerID:     identity.OwnerID,
		WorkspaceID: identity.WorkspaceID,
		RunID:       runID,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run":          run,
		"run_id":       runID,
		"preflight":    report,
		"readiness":    report != nil && report.Ready,
		"capabilities": teamRunCapabilities(store),
		"request_id":   teamProductRequestID(w, r),
	})
}

// PreviewTeamRunPrompt reads one immutable Run snapshot and returns a
// user-visible composition projection. It never resolves mutable Profiles,
// runtime sessions, or system/runtime policy.
func (h *Handler) PreviewTeamRunPrompt(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	var request promptPreviewTeamRunAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	runID := strings.TrimSpace(mux.Vars(r)["id"])
	run, err := store.GetTeamRun(r.Context(), identity.OwnerID, runID)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if run == nil || run.WorkspaceID != identity.WorkspaceID {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_RUN_NOT_FOUND", "Team Run not found", "not_found", false)
		return
	}
	if strings.TrimSpace(run.ExecutionSnapshotID) != "" {
		if editor, ok := store.(team.TeamRunPlanEditor); ok && editor != nil {
			snapshot, snapshotErr := editor.GetTeamRunExecutionSnapshot(r.Context(), identity.OwnerID, identity.WorkspaceID, run.ID)
			if snapshotErr != nil {
				writeTeamProductStoreError(w, r, snapshotErr)
				return
			}
			if snapshot != nil {
				run.Snapshot = snapshot.Snapshot
				run.SnapshotChecksum = snapshot.Checksum
				run.SnapshotSchema = snapshot.SchemaVersion
			}
		}
	}
	preview, err := team.PreviewTeamRunPrompt(*run, request.MemberID, request.TaskID)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run_id":           preview.RunID,
		"version":          preview.Version,
		"task_id":          preview.TaskID,
		"effective_prompt": preview.Composition.EffectivePrompt,
		"manifest":         preview.Composition.Manifest,
		"capabilities":     teamRunCapabilities(store),
		"request_id":       teamProductRequestID(w, r),
	})
}

// teamRunSessionLivenessCapability reports whether the store actually validates
// that snapshot teammates point at live runtime sessions. Preflight and Start
// enforce this as soon as a checker is installed, so advertising "unsupported"
// unconditionally would contradict the observed behavior.
func teamRunSessionLivenessCapability(store team.TeamDefinitionRunStore) string {
	reporter, ok := store.(team.TeamRunSessionLivenessReporter)
	if !ok || !reporter.TeamRunSessionLivenessEnabled() {
		return "unsupported"
	}
	return "supported"
}

func teamRunRoutePreviewCapability(store team.TeamDefinitionRunStore) string {
	reporter, ok := store.(team.TeamRunRoutePreviewReporter)
	if !ok || !reporter.TeamRunRoutePreviewEnabled() {
		return "unsupported"
	}
	return "supported"
}

func teamRunProjectionReadCapability(store team.TeamDefinitionRunStore) string {
	if _, ok := store.(team.TeamRunProjectionReader); ok {
		return "supported"
	}
	return "unsupported"
}

func teamDefinitionCapabilities(store team.TeamDefinitionRunStore) map[string]string {
	runExecution := "unsupported"
	if _, ok := store.(team.TeamRunStarter); ok {
		runExecution = "supported"
	}
	runPreflight := "unsupported"
	if _, ok := store.(team.TeamRunPreflighter); ok {
		runPreflight = "supported"
	}
	runPromptPreview := "supported"
	runPlanRead := "unsupported"
	runPlanEdit := "unsupported"
	snapshotFreeze := "unsupported"
	if _, ok := store.(team.TeamRunPlanEditor); ok {
		runPlanRead = "supported"
		runPlanEdit = "supported"
		snapshotFreeze = "supported"
	}
	runPause, runResume, runCancel, runRetry, runReplan, attemptLineage := "unsupported", "unsupported", "unsupported", "unsupported", "unsupported", "unsupported"
	if _, ok := store.(team.TeamRunController); ok {
		runPause, runResume, runCancel = "supported", "supported", "supported"
		runRetry, runReplan, attemptLineage = "supported", "supported", "supported"
	}
	runEventCursor, runHistory := "unsupported", "unsupported"
	if reporter, ok := store.(team.TeamRunEventHistoryReporter); ok && reporter.TeamRunEventsEnabled() {
		runEventCursor, runHistory = "supported", "supported"
	}
	gateRead, gateRuntime, reviewGate, boundedFixCycle := "unsupported", "unsupported", "unsupported", "unsupported"
	if _, ok := store.(team.TeamRunGateReader); ok {
		gateRead = "supported"
		_, applies := store.(team.TeamReviewGateApplier)
		_, fails := store.(team.TeamReviewGateFailureApplier)
		if applies && fails {
			gateRuntime, reviewGate, boundedFixCycle = "supported", "supported", "supported"
		}
	}
	budgetHardStop := "unsupported"
	if _, ok := store.(team.TeamRunBudgetStore); ok {
		budgetHardStop = "supported"
	}
	artifactDownload, artifactRetention := teamRunArtifactCapabilities(store)
	workerSessionLiveness := teamRunSessionLivenessCapability(store)
	routePreview := teamRunRoutePreviewCapability(store)
	definitionArchive := "unsupported"
	if _, ok := store.(team.TeamDefinitionArchiver); ok {
		definitionArchive = "supported"
	}
	blueprintValidation := "unsupported"
	blueprintPublish := "unsupported"
	blueprintVersionRead := "unsupported"
	if _, ok := store.(team.TeamDefinitionBlueprintStore); ok {
		blueprintValidation = "supported"
		blueprintPublish = "supported"
		blueprintVersionRead = "supported"
	}
	return map[string]string{
		"definition_read":         "supported",
		"definition_create":       "supported",
		"definition_update":       "supported",
		"definition_archive":      definitionArchive,
		"definition_validate":     blueprintValidation,
		"definition_publish":      blueprintPublish,
		"definition_version_read": blueprintVersionRead,
		"run_draft_create":        "supported",
		"run_execution":           runExecution,
		"run_preflight":           runPreflight,
		"run_prompt_preview":      runPromptPreview,
		"run_tasks_read":          teamRunProjectionReadCapability(store),
		"run_teammates_read":      teamRunProjectionReadCapability(store),
		"run_plan_read":           runPlanRead,
		"run_plan_edit":           runPlanEdit,
		"snapshot_freeze":         snapshotFreeze,
		"run_route_preview":       routePreview,
		"run_event_cursor":        runEventCursor,
		"run_history":             runHistory,
		"run_retry":               runRetry,
		"run_replan":              runReplan,
		"run_pause":               runPause,
		"run_resume":              runResume,
		"run_cancel":              runCancel,
		"worker_session_liveness": workerSessionLiveness,
		"budget_hard_stop":        budgetHardStop,
		"event_stream":            runEventCursor,
		"artifact_download":       artifactDownload,
		"artifact_retention":      artifactRetention,
		"attempt_lineage":         attemptLineage,
		"gate_read":               gateRead,
		"gate_runtime":            gateRuntime,
		"review_gate":             reviewGate,
		"bounded_fix_cycle":       boundedFixCycle,
	}
}

func teamRunCapabilities(store team.TeamDefinitionRunStore) map[string]string {
	runStart := "unsupported"
	if _, ok := store.(team.TeamRunStarter); ok {
		runStart = "supported"
	}
	runPreflight := "unsupported"
	if _, ok := store.(team.TeamRunPreflighter); ok {
		runPreflight = "supported"
	}
	runPromptPreview := "supported"
	runPlanRead := "unsupported"
	runPlanEdit := "unsupported"
	snapshotFreeze := "unsupported"
	if _, ok := store.(team.TeamRunPlanEditor); ok {
		runPlanRead = "supported"
		runPlanEdit = "supported"
		snapshotFreeze = "supported"
	}
	runPause, runResume, runCancel, runRetry, runReplan, attemptLineage := "unsupported", "unsupported", "unsupported", "unsupported", "unsupported", "unsupported"
	if _, ok := store.(team.TeamRunController); ok {
		runPause, runResume, runCancel = "supported", "supported", "supported"
		runRetry, runReplan, attemptLineage = "supported", "supported", "supported"
	}
	runEventCursor, runHistory := "unsupported", "unsupported"
	if reporter, ok := store.(team.TeamRunEventHistoryReporter); ok && reporter.TeamRunEventsEnabled() {
		runEventCursor, runHistory = "supported", "supported"
	}
	gateRead, gateRuntime, reviewGate, boundedFixCycle := "unsupported", "unsupported", "unsupported", "unsupported"
	if _, ok := store.(team.TeamRunGateReader); ok {
		gateRead = "supported"
		_, applies := store.(team.TeamReviewGateApplier)
		_, fails := store.(team.TeamReviewGateFailureApplier)
		if applies && fails {
			gateRuntime, reviewGate, boundedFixCycle = "supported", "supported", "supported"
		}
	}
	budgetHardStop := "unsupported"
	if _, ok := store.(team.TeamRunBudgetStore); ok {
		budgetHardStop = "supported"
	}
	artifactDownload, artifactRetention := teamRunArtifactCapabilities(store)
	workerSessionLiveness := teamRunSessionLivenessCapability(store)
	routePreview := teamRunRoutePreviewCapability(store)
	return map[string]string{
		"run_draft_read":          "supported",
		"run_draft_list":          "supported",
		"run_draft_create":        "supported",
		"run_preflight":           runPreflight,
		"run_prompt_preview":      runPromptPreview,
		"run_tasks_read":          teamRunProjectionReadCapability(store),
		"run_teammates_read":      teamRunProjectionReadCapability(store),
		"run_plan_read":           runPlanRead,
		"run_plan_edit":           runPlanEdit,
		"snapshot_freeze":         snapshotFreeze,
		"run_route_preview":       routePreview,
		"run_event_cursor":        runEventCursor,
		"run_history":             runHistory,
		"run_start":               runStart,
		"run_retry":               runRetry,
		"run_replan":              runReplan,
		"run_pause":               runPause,
		"run_resume":              runResume,
		"run_cancel":              runCancel,
		"worker_session_liveness": workerSessionLiveness,
		"budget_hard_stop":        budgetHardStop,
		"event_stream":            runEventCursor,
		"artifact_download":       artifactDownload,
		"artifact_retention":      artifactRetention,
		"attempt_lineage":         attemptLineage,
		"gate_read":               gateRead,
		"gate_runtime":            gateRuntime,
		"review_gate":             reviewGate,
		"bounded_fix_cycle":       boundedFixCycle,
	}
}

func teamRunArtifactCapabilities(store team.TeamDefinitionRunStore) (download, retention string) {
	artifactStore, ok := store.(team.TeamRunArtifactStore)
	if !ok || artifactStore == nil || !artifactStore.TeamRunArtifactStorageEnabled() {
		return "unsupported", "unsupported"
	}
	return "supported", "supported"
}

func (h *Handler) requireTeamProductIdentity(w http.ResponseWriter, r *http.Request) (teamProductIdentity, bool) {
	identity, ok := h.resolveTeamProductIdentity(r)
	if !ok {
		if h.localSingleUserTeamIdentityAllowed(r) {
			// Same unconfigured-local-install fallback as the legacy Team
			// routes: a host with no API-key binding and no JWT secret cannot
			// verify any identity, so demanding one would be a permanent
			// lockout rather than a boundary.
			return teamProductIdentity{
				OwnerID:     localSingleUserTeamOwnerID,
				WorkspaceID: localSingleUserTeamWorkspaceID,
			}, true
		}
		writeTeamProductUnauthenticated(w, r)
		return teamProductIdentity{}, false
	}
	return identity, true
}

// localSingleUserTeamIdentityAllowed reports whether this request may use the
// implicit single-user loopback principal.
func (h *Handler) localSingleUserTeamIdentityAllowed(r *http.Request) bool {
	if h == nil || r == nil {
		return false
	}
	return isDirectLoopbackRequest(r) && !teamIdentitySourceConfigured(h.getScopeResolverConfig())
}

// writeTeamProductUnauthenticated rejects the request with an actionable hint:
// the previous bare "verified user and workspace identity are required" left
// local users with no idea what to configure or how.
func writeTeamProductUnauthenticated(w http.ResponseWriter, r *http.Request) {
	message := "verified user and workspace identity are required"
	if hint := teamProductIdentityRemediationHint(r); hint != "" {
		message += ": " + hint
	}
	writeTeamProductError(w, r, http.StatusUnauthorized, "TEAM_PRODUCT_UNAUTHENTICATED",
		message, "authorization", false)
}

// teamProductIdentityRemediationHint explains how to obtain a verifiable
// identity on a host that has an identity source configured but received no
// usable credential.
func teamProductIdentityRemediationHint(r *http.Request) string {
	if r == nil {
		return ""
	}
	if !isDirectLoopbackRequest(r) && !hasValidRuntimeAccessToken(r, "") {
		// Non-loopback callers need the runtime access token before identity
		// even becomes relevant.
		return "remote access requires the runtime access token; " +
			"configure a Team identity to use the product API"
	}
	return "configure a Team identity by binding an API key with " +
		"PUT /api/runtime/auth/policy {\"api_key_scopes\":{\"<key>\":{\"user_id\":\"...\",\"workspace_id\":\"...\"}}} " +
		"and send it as X-API-Key, or enable JWT claims with jwt_claims_enabled + jwt_secret and send a signed bearer token"
}

func (h *Handler) teamProductStore(w http.ResponseWriter, r *http.Request) (team.TeamDefinitionRunStore, bool) {
	store := h.getTeamStore()
	productStore, ok := store.(team.TeamDefinitionRunStore)
	if !ok || productStore == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_PRODUCT_RESOURCES_UNAVAILABLE",
			"Team Definition/Run resources are unavailable", "unavailable", true)
		return nil, false
	}
	h.configureTeamRunRoutePreview(store)
	return productStore, true
}

func (h *Handler) configureTeamRunRoutePreview(store team.Store) {
	if h == nil || store == nil {
		return
	}
	if routePreviewStore, ok := store.(team.TeamRunRoutePreviewConfigurer); ok && routePreviewStore != nil {
		routePreviewStore.SetTeamRunRouteResolver(h.newTeamTaskRouteResolver())
	}
}

func decodeTeamProductJSON(w http.ResponseWriter, r *http.Request, target interface{}) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTeamProductRequestBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID",
			"invalid Team product request", "validation", false)
		return false
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); err != io.EOF {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID",
			"request body must contain one JSON object", "validation", false)
		return false
	}
	return true
}

func writeTeamProductStoreError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case stderrors.Is(err, team.ErrTeamBlueprintInvalid):
		var validationErr *team.TeamBlueprintValidationError
		if stderrors.As(err, &validationErr) {
			writeTeamBlueprintFindingsError(w, r, http.StatusBadRequest, "TEAM_DEFINITION_INVALID",
				"Team Blueprint validation failed", "validation", validationErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_DEFINITION_INVALID",
				"Team Blueprint validation failed", "validation", false)
		}
	case stderrors.Is(err, team.ErrTeamDefinitionProfileNotPublished):
		var referenceErr *team.TeamDefinitionReferenceError
		if stderrors.As(err, &referenceErr) {
			writeTeamBlueprintFindingsError(w, r, http.StatusConflict, "TEAM_DEFINITION_PROFILE_VERSION_UNPUBLISHED",
				"Team Definition references an unpublished Team Profile version", "conflict", referenceErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusConflict, "TEAM_DEFINITION_PROFILE_VERSION_UNPUBLISHED",
				"Team Definition references an unpublished Team Profile version", "conflict", false)
		}
	case stderrors.Is(err, team.ErrTeamDefinitionProfileUnresolved):
		var referenceErr *team.TeamDefinitionReferenceError
		if stderrors.As(err, &referenceErr) {
			writeTeamBlueprintFindingsError(w, r, http.StatusUnprocessableEntity, "TEAM_DEFINITION_PROFILE_UNRESOLVED",
				"Team Definition Profile reference could not be resolved", "validation", referenceErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusUnprocessableEntity, "TEAM_DEFINITION_PROFILE_UNRESOLVED",
				"Team Definition Profile reference could not be resolved", "validation", false)
		}
	case stderrors.Is(err, team.ErrTeamDefinitionWorkflowUnresolved):
		var referenceErr *team.TeamDefinitionReferenceError
		if stderrors.As(err, &referenceErr) {
			writeTeamBlueprintFindingsError(w, r, http.StatusUnprocessableEntity, "TEAM_DEFINITION_WORKFLOW_UNRESOLVED",
				"Team Definition Workflow reference could not be resolved", "validation", referenceErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusUnprocessableEntity, "TEAM_DEFINITION_WORKFLOW_UNRESOLVED",
				"Team Definition Workflow reference could not be resolved", "validation", false)
		}
	case stderrors.Is(err, team.ErrTeamMemberBindingNotFound):
		var referenceErr *team.TeamDefinitionReferenceError
		if stderrors.As(err, &referenceErr) {
			writeTeamBlueprintFindingsError(w, r, http.StatusUnprocessableEntity, "TEAM_MEMBER_BINDING_NOT_FOUND",
				"Team member binding could not be resolved", "validation", referenceErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusNotFound, "TEAM_MEMBER_BINDING_NOT_FOUND",
				"Team member binding not found", "not_found", false)
		}
	case stderrors.Is(err, team.ErrTeamMemberBindingDisabled):
		var referenceErr *team.TeamDefinitionReferenceError
		if stderrors.As(err, &referenceErr) {
			writeTeamBlueprintFindingsError(w, r, http.StatusConflict, "TEAM_MEMBER_BINDING_DISABLED",
				"Team member binding is disabled", "conflict", referenceErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusConflict, "TEAM_MEMBER_BINDING_DISABLED",
				"Team member binding is disabled", "conflict", false)
		}
	case stderrors.Is(err, team.ErrTeamMemberBindingProfileMismatch):
		var referenceErr *team.TeamDefinitionReferenceError
		if stderrors.As(err, &referenceErr) {
			writeTeamBlueprintFindingsError(w, r, http.StatusConflict, "TEAM_MEMBER_BINDING_PROFILE_MISMATCH",
				"Team member binding does not match the role slot", "conflict", referenceErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusConflict, "TEAM_MEMBER_BINDING_PROFILE_MISMATCH",
				"Team member binding does not match the role slot", "conflict", false)
		}
	case stderrors.Is(err, team.ErrTeamMemberBindingConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_MEMBER_BINDING_CONFLICT",
			"That workspace user is already bound to this Profile", "conflict", false)
	case stderrors.Is(err, team.ErrTeamMemberBindingVersionConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_MEMBER_BINDING_VERSION_CONFLICT",
			"Team member binding version conflict", "conflict", false)
	case stderrors.Is(err, team.ErrTeamWorkflowNotPublished):
		var referenceErr *team.TeamDefinitionReferenceError
		if stderrors.As(err, &referenceErr) {
			writeTeamBlueprintFindingsError(w, r, http.StatusConflict, "TEAM_DEFINITION_WORKFLOW_VERSION_UNPUBLISHED",
				"Team Definition references an unpublished Team Workflow version", "conflict", referenceErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusConflict, "TEAM_WORKFLOW_NOT_PUBLISHED",
				"Team Workflow version is not published", "conflict", false)
		}
	case stderrors.Is(err, team.ErrTeamDefinitionVersionNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_DEFINITION_VERSION_NOT_FOUND",
			"Team Definition version not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamWorkflowInvalid):
		var validationErr *team.TeamWorkflowValidationError
		if stderrors.As(err, &validationErr) {
			writeTeamWorkflowFindingsError(w, r, http.StatusBadRequest, "TEAM_WORKFLOW_INVALID",
				"Team Workflow validation failed", "validation", validationErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_WORKFLOW_INVALID",
				"Team Workflow validation failed", "validation", false)
		}
	case stderrors.Is(err, team.ErrTeamWorkflowNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_WORKFLOW_NOT_FOUND",
			"Team Workflow not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamWorkflowVersionNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_WORKFLOW_VERSION_NOT_FOUND",
			"Team Workflow version not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamWorkflowVersionConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_WORKFLOW_VERSION_CONFLICT",
			"Team Workflow version conflict", "conflict", false)
	case stderrors.Is(err, team.ErrTeamWorkflowKeyConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_WORKFLOW_KEY_CONFLICT",
			"Team Workflow key already exists in this workspace", "conflict", false)
	case stderrors.Is(err, team.ErrTeamWorkflowArchived):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_WORKFLOW_ARCHIVED",
			"Team Workflow is archived", "conflict", false)
	case stderrors.Is(err, team.ErrTeamWorkflowUnresolved):
		writeTeamProductError(w, r, http.StatusUnprocessableEntity, "TEAM_WORKFLOW_UNRESOLVED",
			"Team Workflow reference could not be resolved", "validation", false)
	case stderrors.Is(err, team.ErrTeamPlanNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_PLAN_NOT_FOUND",
			"Team Plan not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamPlanRevisionNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_PLAN_REVISION_NOT_FOUND",
			"Team Plan revision not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamPlanBlueprintNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_PLAN_BLUEPRINT_NOT_FOUND",
			"Team Plan Blueprint revision not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamPlanBlueprintArchived):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_PLAN_BLUEPRINT_ARCHIVED",
			"Team Plan cannot be compiled from an archived Blueprint", "conflict", false)
	case stderrors.Is(err, team.ErrTeamPlanWorkflowUnresolved):
		writeTeamProductError(w, r, http.StatusUnprocessableEntity, "TEAM_PLAN_WORKFLOW_UNRESOLVED",
			"Team Plan Workflow reference could not be resolved", "validation", false)
	case stderrors.Is(err, team.ErrTeamPlanRoleUnavailable):
		writeTeamProductError(w, r, http.StatusUnprocessableEntity, "TEAM_PLAN_ROLE_UNAVAILABLE",
			"Team Plan references a role that is not configured by the Blueprint", "validation", false)
	case stderrors.Is(err, team.ErrTeamPlanVersionConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_PLAN_VERSION_CONFLICT",
			"Team Plan revision conflict", "conflict", false)
	case stderrors.Is(err, team.ErrTeamPlanIdempotencyConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_PLAN_IDEMPOTENCY_CONFLICT",
			"Idempotency-Key was already used with a different Plan request", "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunPlanInvalid):
		var validationErr *team.TeamRunPlanValidationError
		if stderrors.As(err, &validationErr) {
			writeTeamPlanFindingsError(w, r, http.StatusBadRequest, "TEAM_RUN_PLAN_INVALID",
				"Team Run cannot be created from the supplied Plan binding", "validation", validationErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_RUN_PLAN_INVALID",
				"Team Run cannot be created from the supplied Plan binding", "validation", false)
		}
	case stderrors.Is(err, team.ErrTeamPlanInvalid):
		var validationErr *team.TeamPlanValidationError
		if stderrors.As(err, &validationErr) {
			writeTeamPlanFindingsError(w, r, http.StatusBadRequest, "TEAM_PLAN_INVALID",
				"Team Plan validation failed", "validation", validationErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PLAN_INVALID",
				"Team Plan validation failed", "validation", false)
		}
	case stderrors.Is(err, team.ErrTeamProfileNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_PROFILE_NOT_FOUND", "Team Profile not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamProfileVersionNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_PROFILE_VERSION_NOT_FOUND", "Team Profile version not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamProfileVersionConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_PROFILE_VERSION_CONFLICT", "Team Profile version conflict", "conflict", false)
	case stderrors.Is(err, team.ErrTeamProfileArchived):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_PROFILE_ARCHIVED", "Team Profile is archived", "conflict", false)
	case stderrors.Is(err, team.ErrTeamProfileKeyConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_PROFILE_KEY_CONFLICT", "Team Profile key already exists in this workspace", "conflict", false)
	case stderrors.Is(err, team.ErrTeamProfileInvalid):
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PROFILE_INVALID", err.Error(), "validation", false)
	case stderrors.Is(err, team.ErrTeamDefinitionNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_DEFINITION_NOT_FOUND", "Team Definition not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamDefinitionVersionConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_DEFINITION_VERSION_CONFLICT", "Team Definition version conflict", "conflict", false)
	case stderrors.Is(err, team.ErrTeamDefinitionArchived):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_DEFINITION_ARCHIVED", "Team Definition is archived", "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunIdempotencyConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_IDEMPOTENCY_CONFLICT", "Idempotency-Key was already used with a different request", "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunPlanIdempotencyConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_PLAN_IDEMPOTENCY_CONFLICT", "Plan Idempotency-Key was already used with a different request", "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunOperationIdempotencyConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_OPERATION_IDEMPOTENCY_CONFLICT", "Lifecycle Idempotency-Key was already used with a different request", "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunNotEditable):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_NOT_EDITABLE", "Only a draft Team Run can change its plan", "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunExecutionSnapshotNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_RUN_EXECUTION_SNAPSHOT_NOT_FOUND", "Team Run execution snapshot not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamRunNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_RUN_NOT_FOUND", "Team Run not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamRunNotDeletable):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_NOT_DELETABLE", err.Error(), "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunVersionConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_VERSION_CONFLICT", "Team Run version conflict", "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunInvalidTransition):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_INVALID_TRANSITION", "Team Run cannot be started in its current state", "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunStartIdempotencyConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_START_IDEMPOTENCY_CONFLICT", "Start Idempotency-Key was already used with a different request", "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunSnapshotCorrupt):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_SNAPSHOT_CORRUPT", "Team Run snapshot integrity check failed", "integrity", false)
	case stderrors.Is(err, team.ErrTeamPromptPreviewInvalid):
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_RUN_PROMPT_PREVIEW_INVALID", "The selected member or task is not available in the immutable Run snapshot", "validation", false)
	case stderrors.Is(err, team.ErrTeamPromptPreviewUnavailable):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_PROMPT_PREVIEW_UNAVAILABLE", "Prompt Preview cannot be composed from this Run snapshot", "unavailable", false)
	case stderrors.Is(err, team.ErrTeamRunProjectionConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_PROJECTION_CONFLICT", "Team Run legacy projection conflicts with an existing Team", "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunPreflightBlocked):
		var blocked *team.TeamRunPreflightBlockedError
		if stderrors.As(err, &blocked) {
			writeTeamProductJSON(w, http.StatusConflict, map[string]interface{}{
				"error": map[string]interface{}{
					"code":       "TEAM_RUN_PREFLIGHT_BLOCKED",
					"message":    "Team Run preflight has blockers",
					"category":   "conflict",
					"retryable":  false,
					"request_id": teamProductRequestID(w, r),
					"findings":   blocked.Findings,
				},
				"code":       "TEAM_RUN_PREFLIGHT_BLOCKED",
				"request_id": teamProductRequestID(w, r),
				"findings":   blocked.Findings,
			})
		} else {
			writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_PREFLIGHT_BLOCKED", "Team Run preflight has blockers", "conflict", false)
		}
	case stderrors.Is(err, team.ErrTeamRunArtifactNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_RUN_ARTIFACT_NOT_FOUND", "Team Run artifact not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamRunArtifactDeleted):
		writeTeamProductError(w, r, http.StatusGone, "TEAM_RUN_ARTIFACT_DELETED", "Team Run artifact has been deleted", "gone", false)
	case stderrors.Is(err, team.ErrTeamRunArtifactExpired):
		writeTeamProductError(w, r, http.StatusGone, "TEAM_RUN_ARTIFACT_EXPIRED", "Team Run artifact retention has expired", "gone", false)
	case stderrors.Is(err, team.ErrTeamRunArtifactContentUnavailable):
		writeTeamProductError(w, r, http.StatusGone, "TEAM_RUN_ARTIFACT_CONTENT_UNAVAILABLE", "Team Run artifact content is unavailable", "gone", false)
	case stderrors.Is(err, team.ErrTeamRunArtifactTooLarge):
		writeTeamProductError(w, r, http.StatusRequestEntityTooLarge, "TEAM_RUN_ARTIFACT_TOO_LARGE", err.Error(), "validation", false)
	case stderrors.Is(err, team.ErrTeamRunArtifactQuotaExceeded):
		writeTeamProductError(w, r, http.StatusUnprocessableEntity, "TEAM_RUN_ARTIFACT_QUOTA_EXCEEDED", err.Error(), "validation", false)
	case stderrors.Is(err, team.ErrTeamRunArtifactIdempotencyConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_ARTIFACT_IDEMPOTENCY_CONFLICT", "Idempotency-Key was already used with different artifact content or metadata", "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunArtifactStorageUnavailable):
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_RUN_ARTIFACT_STORAGE_UNAVAILABLE", "Team Run artifact storage is unavailable", "unavailable", true)
	case stderrors.Is(err, team.ErrTeamRunArtifactStorageKeyInvalid):
		writeTeamProductError(w, r, http.StatusInternalServerError, "TEAM_RUN_ARTIFACT_INTEGRITY_FAILED", "Team Run artifact storage metadata is invalid", "integrity", false)
	case stderrors.Is(err, team.ErrTeamRunArtifactIntegrityFailed):
		writeTeamProductError(w, r, http.StatusGone, "TEAM_RUN_ARTIFACT_INTEGRITY_FAILED", "Team Run artifact content failed its integrity check", "integrity", false)
	case stderrors.Is(err, team.ErrTeamRunArtifactInvalid):
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_RUN_ARTIFACT_INVALID", err.Error(), "validation", false)
	case stderrors.Is(err, team.ErrTeamRunArtifactsPresent):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_ARTIFACTS_PRESENT",
			"Delete active artifacts before deleting the Team Run draft", "conflict", false)
	case stderrors.Is(err, team.ErrTeamResourceInvalid):
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID", err.Error(), "validation", false)
	default:
		writeTeamProductError(w, r, http.StatusInternalServerError, "TEAM_PRODUCT_INTERNAL", "Team product resource operation failed", "internal", false)
	}
}

func writeTeamBlueprintFindingsError(w http.ResponseWriter, r *http.Request, status int, code, message, category string, findings []team.TeamBlueprintFinding) {
	requestID := teamProductRequestID(w, r)
	payload := map[string]interface{}{
		"error": map[string]interface{}{
			"code":       code,
			"message":    message,
			"category":   category,
			"retryable":  false,
			"request_id": requestID,
			"findings":   findings,
		},
		"code":       code,
		"request_id": requestID,
		"findings":   findings,
	}
	writeTeamProductJSON(w, status, payload)
}

func writeTeamWorkflowFindingsError(w http.ResponseWriter, r *http.Request, status int, code, message, category string, findings []team.TeamWorkflowFinding) {
	requestID := teamProductRequestID(w, r)
	payload := map[string]interface{}{
		"error": map[string]interface{}{
			"code":       code,
			"message":    message,
			"category":   category,
			"retryable":  false,
			"request_id": requestID,
			"findings":   findings,
		},
		"code":       code,
		"request_id": requestID,
		"findings":   findings,
	}
	writeTeamProductJSON(w, status, payload)
}

func writeTeamPlanFindingsError(w http.ResponseWriter, r *http.Request, status int, code, message, category string, findings []team.TeamPlanFinding) {
	requestID := teamProductRequestID(w, r)
	payload := map[string]interface{}{
		"error": map[string]interface{}{
			"code":       code,
			"message":    message,
			"category":   category,
			"retryable":  false,
			"request_id": requestID,
			"findings":   findings,
		},
		"code":       code,
		"request_id": requestID,
		"findings":   findings,
	}
	writeTeamProductJSON(w, status, payload)
}

func writeTeamProductError(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	code string,
	message string,
	category string,
	retryable bool,
) {
	requestID := teamProductRequestID(w, r)
	payload := map[string]interface{}{
		"error": map[string]interface{}{
			"code":       code,
			"message":    message,
			"category":   category,
			"retryable":  retryable,
			"request_id": requestID,
		},
		"code":       code,
		"request_id": requestID,
	}
	writeTeamProductJSON(w, status, payload)
}

func writeTeamProductJSON(w http.ResponseWriter, status int, payload interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func teamProductRequestID(w http.ResponseWriter, r *http.Request) string {
	if requestID := strings.TrimSpace(w.Header().Get("X-Request-ID")); requestID != "" {
		return requestID
	}
	requestID := strings.TrimSpace(requestIDFromRequest(r))
	if requestID == "" {
		requestID = uuid.NewString()
	}
	w.Header().Set("X-Request-ID", requestID)
	return requestID
}
