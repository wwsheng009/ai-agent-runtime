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

type createTeamTemplateAPIRequest struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Config      json.RawMessage `json:"config"`
}

type updateTeamTemplateAPIRequest struct {
	ExpectedVersion int64           `json:"expected_version"`
	Name            string          `json:"name"`
	Description     string          `json:"description,omitempty"`
	Config          json.RawMessage `json:"config"`
}

type createTeamRunDraftAPIRequest struct {
	TemplateID              string          `json:"template_id,omitempty"`
	ExpectedTemplateVersion int64           `json:"expected_template_version,omitempty"`
	Goal                    string          `json:"goal"`
	Config                  json.RawMessage `json:"config,omitempty"`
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

// ListTeamTemplates lists only Templates owned by the verified caller in
// the workspace asserted by that same trusted identity.
func (h *Handler) ListTeamTemplates(w http.ResponseWriter, r *http.Request) {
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
	definitions, err := store.ListTeamTemplates(r.Context(), identity.OwnerID, identity.WorkspaceID, limit)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"templates":    definitions,
		"count":        len(definitions),
		"limit":        limit,
		"capabilities": h.teamTemplateCapabilities(store),
		"request_id":   teamProductRequestID(w, r),
	})
}

// CreateTeamTemplate creates reusable configuration owned by the verified
// caller. Owner and workspace are deliberately derived from trusted claims or
// a configured API-key binding, never from request JSON.
func (h *Handler) CreateTeamTemplate(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	var request createTeamTemplateAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	definition, err := store.CreateTeamTemplate(r.Context(), team.TeamTemplateCreateRequest{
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
		"template":     definition,
		"capabilities": h.teamTemplateCapabilities(store),
		"request_id":   teamProductRequestID(w, r),
	})
}

// GetTeamTemplate returns a Template only when both the owner and
// workspace match the verified request identity. A mismatch is intentionally
// indistinguishable from a missing resource.
func (h *Handler) GetTeamTemplate(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	definition, err := store.GetTeamTemplate(r.Context(), identity.OwnerID, mux.Vars(r)["id"])
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if definition == nil || definition.WorkspaceID != identity.WorkspaceID {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_TEMPLATE_NOT_FOUND", "Team Template not found", "not_found", false)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"template":     definition,
		"capabilities": h.teamTemplateCapabilities(store),
		"request_id":   teamProductRequestID(w, r),
	})
}

// UpdateTeamTemplate performs a compare-and-swap update after checking the
// immutable workspace binding. Lifecycle fields are not accepted here.
func (h *Handler) UpdateTeamTemplate(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	templateID := strings.TrimSpace(mux.Vars(r)["id"])
	current, err := store.GetTeamTemplate(r.Context(), identity.OwnerID, templateID)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if current == nil || current.WorkspaceID != identity.WorkspaceID {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_TEMPLATE_NOT_FOUND", "Team Template not found", "not_found", false)
		return
	}
	var request updateTeamTemplateAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	definition, err := store.UpdateTeamTemplate(r.Context(), team.TeamTemplateUpdateRequest{
		ID:              templateID,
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
		"template":     definition,
		"capabilities": h.teamTemplateCapabilities(store),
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
		"capabilities":      h.teamRunCapabilitiesWithLLM(store),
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
		OwnerID:                 identity.OwnerID,
		WorkspaceID:             identity.WorkspaceID,
		RequestedBy:             identity.OwnerID,
		TemplateID:              request.TemplateID,
		ExpectedTemplateVersion: request.ExpectedTemplateVersion,
		Goal:                    request.Goal,
		Config:                  request.Config,
		IdempotencyKey:          idempotencyKey,
		RequestID:               requestID,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusCreated, map[string]interface{}{
		"run":          run,
		"capabilities": h.teamRunCapabilitiesWithLLM(store),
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
		"capabilities": h.teamRunCapabilitiesWithLLM(productStore),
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
	view := *run
	response := map[string]interface{}{
		"run":          &view,
		"capabilities": h.teamRunCapabilitiesWithLLM(store),
		"request_id":   teamProductRequestID(w, r),
	}
	// The terminal projection may lag a summary commit. Only enrich this
	// authorized detail response, not the directory, CAS or event cursor.
	status := team.TeamStatus(run.Status)
	if team.IsTerminalTeamStatus(status) {
		ref := team.TeamRunTerminalRef{RunID: run.ID, TeamID: run.ID}
		summary, err := ref.ReadSummary(r.Context(), store, status)
		if err != nil {
			writeTeamProductStoreError(w, r, err)
			return
		}
		view.SummaryState = summary.State
		if summary.Text != "" {
			response["latest_summary"] = summary.Text
			response["latest_summary_seq"] = summary.Event.Seq
			response["latest_summary_fallback"] = summary.Event.Payload["used_fallback"] == true ||
				summary.Event.Payload["summary_source"] == team.FinalSummarySourceFallback
		}
	}
	writeTeamProductJSON(w, http.StatusOK, response)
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
		"capabilities": h.teamRunCapabilitiesWithLLM(store),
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
		"capabilities":     h.teamRunCapabilitiesWithLLM(store),
		"request_id":       teamProductRequestID(w, r),
	})
}

// teamRunSessionLivenessCapability reports whether the store actually validates
// that snapshot teammates point at live runtime sessions. Preflight and Start
// enforce this as soon as a checker is installed, so advertising "unsupported"
// unconditionally would contradict the observed behavior.
func teamRunSessionLivenessCapability(store team.TeamTemplateRunStore) string {
	reporter, ok := store.(team.TeamRunSessionLivenessReporter)
	if !ok || !reporter.TeamRunSessionLivenessEnabled() {
		return "unsupported"
	}
	return "supported"
}

func teamRunRoutePreviewCapability(store team.TeamTemplateRunStore) string {
	reporter, ok := store.(team.TeamRunRoutePreviewReporter)
	if !ok || !reporter.TeamRunRoutePreviewEnabled() {
		return "unsupported"
	}
	return "supported"
}

func teamRunProjectionReadCapability(store team.TeamTemplateRunStore) string {
	if _, ok := store.(team.TeamRunExecutionReader); ok {
		return "supported"
	}
	return "unsupported"
}

func teamTemplateCapabilities(store team.TeamTemplateRunStore) map[string]string {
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
	if _, ok := store.(team.TeamTemplateArchiver); ok {
		definitionArchive = "supported"
	}
	blueprintValidation := "unsupported"
	blueprintPublish := "unsupported"
	blueprintVersionRead := "unsupported"
	if _, ok := store.(team.TeamTemplateRevisionStore); ok {
		blueprintValidation = "supported"
		blueprintPublish = "supported"
		blueprintVersionRead = "supported"
	}
	definitionCompose := "unsupported"
	if _, ok := store.(team.TeamTemplateRunStore); ok {
		definitionCompose = "supported"
	}
	return map[string]string{
		"template_read":           "supported",
		"template_create":         "supported",
		"template_update":         "supported",
		"template_archive":        definitionArchive,
		"template_validate":       blueprintValidation,
		"template_publish":        blueprintPublish,
		"template_compose":        definitionCompose,
		"template_version_read":   blueprintVersionRead,
		"run_draft_create":        "supported",
		"run_execution":           runExecution,
		"run_preflight":           runPreflight,
		"run_prompt_preview":      runPromptPreview,
		"run_tasks_read":          teamRunProjectionReadCapability(store),
		"run_teammates_read":      teamRunProjectionReadCapability(store),
		"run_plan_read":           runPlanRead,
		"run_plan_edit":           runPlanEdit,
		"planner_compile":         "unsupported",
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

// teamTemplateCapabilities narrows store-level capabilities by the runtime
// dependencies actually installed on this handler. Composer needs a configured
// LLM runtime.
func (h *Handler) teamTemplateCapabilities(store team.TeamTemplateRunStore) map[string]string {
	capabilities := teamTemplateCapabilities(store)
	if h == nil || h.llmRuntime == nil {
		capabilities["template_compose"] = "unsupported"
	}
	return capabilities
}

func teamRunCapabilities(store team.TeamTemplateRunStore) map[string]string {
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
		"planner_compile":         "unsupported",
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

// teamRunCapabilitiesWithLLM augments the store-only capability projection
// with the handler's configured Lead Plan adapter. The standalone helper stays
// conservative for callers that do not have an LLM runtime.
func (h *Handler) teamRunCapabilitiesWithLLM(store team.TeamTemplateRunStore) map[string]string {
	capabilities := teamRunCapabilities(store)
	if h != nil && h.llmRuntime != nil {
		if _, ok := store.(team.TeamRunPlanEditor); ok {
			capabilities["planner_compile"] = "supported"
		}
	}
	return capabilities
}

func teamRunArtifactCapabilities(store team.TeamTemplateRunStore) (download, retention string) {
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

// Keep the product read and any legacy Team reads on the same store across reloads.
type teamProductResourceStore interface {
	team.Store
	team.TeamTemplateRunStore
}

func (h *Handler) teamProductStore(w http.ResponseWriter, r *http.Request) (teamProductResourceStore, bool) {
	store := h.getTeamStore()
	productStore, ok := store.(teamProductResourceStore)
	if !ok || productStore == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_PRODUCT_RESOURCES_UNAVAILABLE",
			"Team Template/Run resources are unavailable", "unavailable", true)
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
	case stderrors.Is(err, team.ErrTeamTemplateConfigInvalid):
		var validationErr *team.TeamTemplateValidationError
		if stderrors.As(err, &validationErr) {
			writeTeamTemplateFindingsError(w, r, http.StatusBadRequest, "TEAM_TEMPLATE_INVALID",
				"Team Template validation failed", "validation", validationErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_TEMPLATE_INVALID",
				"Team Template validation failed", "validation", false)
		}
	case stderrors.Is(err, team.ErrTeamMemberBindingNotFound):
		var referenceErr *team.TeamTemplateReferenceError
		if stderrors.As(err, &referenceErr) {
			writeTeamTemplateFindingsError(w, r, http.StatusUnprocessableEntity, "TEAM_MEMBER_BINDING_NOT_FOUND",
				"Team member binding could not be resolved", "validation", referenceErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusNotFound, "TEAM_MEMBER_BINDING_NOT_FOUND",
				"Team member binding not found", "not_found", false)
		}
	case stderrors.Is(err, team.ErrTeamMemberBindingDisabled):
		var referenceErr *team.TeamTemplateReferenceError
		if stderrors.As(err, &referenceErr) {
			writeTeamTemplateFindingsError(w, r, http.StatusConflict, "TEAM_MEMBER_BINDING_DISABLED",
				"Team member binding is disabled", "conflict", referenceErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusConflict, "TEAM_MEMBER_BINDING_DISABLED",
				"Team member binding is disabled", "conflict", false)
		}
	case stderrors.Is(err, team.ErrTeamMemberBindingRoleMismatch):
		var referenceErr *team.TeamTemplateReferenceError
		if stderrors.As(err, &referenceErr) {
			writeTeamTemplateFindingsError(w, r, http.StatusConflict, "TEAM_MEMBER_BINDING_ROLE_MISMATCH",
				"Team member binding does not match the member key", "conflict", referenceErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusConflict, "TEAM_MEMBER_BINDING_ROLE_MISMATCH",
				"Team member binding does not match the member key", "conflict", false)
		}
	case stderrors.Is(err, team.ErrTeamMemberBindingCapacityInsufficient):
		var referenceErr *team.TeamTemplateReferenceError
		if stderrors.As(err, &referenceErr) {
			writeTeamTemplateFindingsError(w, r, http.StatusConflict, "TEAM_MEMBER_BINDING_CAPACITY_INSUFFICIENT",
				"Team member binding capacity is lower than the member slot capacity", "conflict", referenceErr.Findings)
		} else {
			writeTeamProductError(w, r, http.StatusConflict, "TEAM_MEMBER_BINDING_CAPACITY_INSUFFICIENT",
				"Team member binding capacity is lower than the member slot capacity", "conflict", false)
		}
	case stderrors.Is(err, team.ErrTeamMemberBindingConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_MEMBER_BINDING_CONFLICT",
			"That workspace user is already bound to this member", "conflict", false)
	case stderrors.Is(err, team.ErrTeamMemberBindingVersionConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_MEMBER_BINDING_VERSION_CONFLICT",
			"Team member binding version conflict", "conflict", false)
	case stderrors.Is(err, team.ErrTeamTemplateVersionNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_TEMPLATE_VERSION_NOT_FOUND",
			"Team Template version not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamPlanTemplateNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_PLAN_BLUEPRINT_NOT_FOUND",
			"Team Plan Template revision not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamPlanRoleUnavailable):
		writeTeamProductError(w, r, http.StatusUnprocessableEntity, "TEAM_PLAN_ROLE_UNAVAILABLE",
			"Team Plan references a role that is not configured by the Team Template", "validation", false)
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
	case stderrors.Is(err, team.ErrTeamTemplateNotFound):
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_TEMPLATE_NOT_FOUND", "Team Template not found", "not_found", false)
	case stderrors.Is(err, team.ErrTeamTemplateVersionConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_TEMPLATE_VERSION_CONFLICT", "Team Template version conflict", "conflict", false)
	case stderrors.Is(err, team.ErrTeamTemplateArchived):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_TEMPLATE_ARCHIVED", "Team Template is archived", "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunIdempotencyConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_IDEMPOTENCY_CONFLICT", "Idempotency-Key was already used with a different request", "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunOperationIdempotencyConflict):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_OPERATION_IDEMPOTENCY_CONFLICT", "Lifecycle Idempotency-Key was already used with a different request", "conflict", false)
	case stderrors.Is(err, team.ErrTeamRunNotEditable):
		writeTeamProductError(w, r, http.StatusConflict, "TEAM_RUN_NOT_EDITABLE", "Only a draft Team Run can change its plan", "conflict", false)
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

func writeTeamTemplateFindingsError(w http.ResponseWriter, r *http.Request, status int, code, message, category string, findings []team.TeamTemplateFinding) {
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
