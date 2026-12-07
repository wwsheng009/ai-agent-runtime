package runtimeapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type teamRunLifecycleAPIRequest struct {
	ExpectedVersion int64  `json:"expected_version"`
	Reason          string `json:"reason,omitempty"`
	Summary         string `json:"summary,omitempty"`
}

type teamRunAttemptAPIRequest struct {
	ExpectedVersion int64  `json:"expected_version"`
	Reason          string `json:"reason,omitempty"`
	Goal            string `json:"goal,omitempty"`
}

func (h *Handler) PauseTeamRun(w http.ResponseWriter, r *http.Request) {
	h.controlTeamRunLifecycle(w, r, team.TeamRunOperationKindPause)
}

func (h *Handler) ResumeTeamRun(w http.ResponseWriter, r *http.Request) {
	h.controlTeamRunLifecycle(w, r, team.TeamRunOperationKindResume)
}

func (h *Handler) CancelTeamRun(w http.ResponseWriter, r *http.Request) {
	h.controlTeamRunLifecycle(w, r, team.TeamRunOperationKindCancel)
}

func (h *Handler) controlTeamRunLifecycle(w http.ResponseWriter, r *http.Request, kind string) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	controller, ok := h.teamRunController(w, r)
	if !ok {
		return
	}
	var request teamRunLifecycleAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID",
			"Idempotency-Key header is required", "validation", false)
		return
	}
	runID := mux.Vars(r)["id"]
	if kind == team.TeamRunOperationKindCancel {
		current, err := h.teamProductStoreRun(r, identity, runID)
		if err != nil {
			writeTeamProductStoreError(w, r, err)
			return
		}
		if current.Status == team.TeamRunStatusActive || current.Status == "paused" {
			if lifecycle := h.teamLifecycleService(); lifecycle != nil {
				lifecycle.StopLoop(current.LegacyTeamID)
			}
			store := h.getTeamStore()
			if store != nil {
				reason := firstNonEmptyString(strings.TrimSpace(request.Reason), "team_run_cancel")
				summary := firstNonEmptyString(strings.TrimSpace(request.Summary), "canceled by Team Run lifecycle")
				if err := h.cancelActiveTeamTasksForSuspend(r.Context(), store, current.LegacyTeamID, reason, summary); err != nil {
					writeTeamProductStoreError(w, r, err)
					return
				}
				if err := h.idleTeamMatesForSuspend(r.Context(), store, current.LegacyTeamID); err != nil {
					writeTeamProductStoreError(w, r, err)
					return
				}
			}
		}
	}
	var (
		run       *team.TeamRun
		operation *team.TeamRunOperation
		err       error
	)
	switch kind {
	case team.TeamRunOperationKindPause:
		run, operation, err = controller.PauseTeamRun(r.Context(), team.TeamRunLifecycleRequest{
			OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID, RunID: runID,
			ExpectedVersion: request.ExpectedVersion, IdempotencyKey: idempotencyKey,
			RequestID: teamProductRequestID(w, r), Reason: request.Reason, Summary: request.Summary,
		})
	case team.TeamRunOperationKindResume:
		run, operation, err = controller.ResumeTeamRun(r.Context(), team.TeamRunLifecycleRequest{
			OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID, RunID: runID,
			ExpectedVersion: request.ExpectedVersion, IdempotencyKey: idempotencyKey,
			RequestID: teamProductRequestID(w, r), Reason: request.Reason, Summary: request.Summary,
		})
	case team.TeamRunOperationKindCancel:
		run, operation, err = controller.CancelTeamRun(r.Context(), team.TeamRunLifecycleRequest{
			OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID, RunID: runID,
			ExpectedVersion: request.ExpectedVersion, IdempotencyKey: idempotencyKey,
			RequestID: teamProductRequestID(w, r), Reason: request.Reason, Summary: request.Summary,
		})
	}
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if kind == team.TeamRunOperationKindPause || kind == team.TeamRunOperationKindResume {
		if lifecycle := h.teamLifecycleService(); lifecycle != nil {
			lifecycle.SyncLoops()
		}
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run":          run,
		"operation":    operation,
		"capabilities": h.teamRunCapabilitiesMap(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func (h *Handler) RetryTeamRun(w http.ResponseWriter, r *http.Request) {
	h.createTeamRunAttempt(w, r, team.TeamRunOperationKindRetry)
}

func (h *Handler) ReplanTeamRun(w http.ResponseWriter, r *http.Request) {
	h.createTeamRunAttempt(w, r, team.TeamRunOperationKindReplan)
}

func (h *Handler) createTeamRunAttempt(w http.ResponseWriter, r *http.Request, kind string) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	controller, ok := h.teamRunController(w, r)
	if !ok {
		return
	}
	var request teamRunAttemptAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID",
			"Idempotency-Key header is required", "validation", false)
		return
	}
	attempt := team.TeamRunAttemptRequest{
		OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID, RequestedBy: identity.OwnerID, RunID: mux.Vars(r)["id"],
		ExpectedVersion: request.ExpectedVersion, IdempotencyKey: idempotencyKey,
		RequestID: teamProductRequestID(w, r), Reason: request.Reason, Goal: request.Goal,
	}
	var (
		run       *team.TeamRun
		operation *team.TeamRunOperation
		err       error
	)
	if kind == team.TeamRunOperationKindRetry {
		run, operation, err = controller.RetryTeamRun(r.Context(), attempt)
	} else {
		run, operation, err = controller.ReplanTeamRun(r.Context(), attempt)
	}
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusCreated, map[string]interface{}{
		"run":          run,
		"operation":    operation,
		"capabilities": h.teamRunCapabilitiesMap(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func (h *Handler) ListTeamRunAttempts(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	controller, ok := h.teamRunController(w, r)
	if !ok {
		return
	}
	attempts, err := controller.ListTeamRunAttempts(r.Context(), identity.OwnerID, identity.WorkspaceID, mux.Vars(r)["id"])
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run_id":       mux.Vars(r)["id"],
		"attempts":     attempts,
		"count":        len(attempts),
		"capabilities": h.teamRunCapabilitiesMap(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func (h *Handler) ListTeamRunEvents(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	run, err := h.teamProductStoreRun(r, identity, mux.Vars(r)["id"])
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	afterSeq := int64(0)
	if raw := strings.TrimSpace(firstNonEmptyString(r.URL.Query().Get("after_seq"), r.URL.Query().Get("after"))); raw != "" {
		afterSeq, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || afterSeq < 0 {
			writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID", "invalid after_seq", "validation", false)
			return
		}
	}
	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID", "invalid limit", "validation", false)
		return
	}
	eventType := strings.TrimSpace(r.URL.Query().Get("event_type"))
	store := h.getTeamStore()
	if store == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_PRODUCT_RESOURCES_UNAVAILABLE",
			"Team store is unavailable", "unavailable", true)
		return
	}
	events := []team.TeamEventRecord{}
	if strings.TrimSpace(run.LegacyTeamID) != "" {
		events, err = store.ListTeamEvents(r.Context(), team.TeamEventFilter{
			TeamID: run.LegacyTeamID, AfterSeq: afterSeq, Limit: limit, EventType: eventType,
		})
		if err != nil {
			writeTeamProductStoreError(w, r, err)
			return
		}
	}
	nextCursor := afterSeq
	if len(events) > 0 {
		nextCursor = events[len(events)-1].Seq
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run_id":         run.ID,
		"legacy_team_id": run.LegacyTeamID,
		"events":         events,
		"count":          len(events),
		"after_seq":      afterSeq,
		"next_cursor":    nextCursor,
		"limit":          limit,
		"event_type":     eventType,
		"capabilities":   h.teamRunCapabilitiesMap(),
		"request_id":     teamProductRequestID(w, r),
	})
}

func (h *Handler) teamRunController(w http.ResponseWriter, r *http.Request) (team.TeamRunController, bool) {
	store := h.getTeamStore()
	controller, ok := store.(team.TeamRunController)
	if !ok || controller == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_RUN_LIFECYCLE_UNAVAILABLE",
			"Team Run lifecycle controls are unavailable for this runtime store", "unavailable", true)
		return nil, false
	}
	return controller, true
}

func (h *Handler) teamProductStoreRun(r *http.Request, identity teamProductIdentity, runID string) (*team.TeamRun, error) {
	store, ok := h.getTeamStore().(team.TeamDefinitionRunStore)
	if !ok || store == nil {
		return nil, team.ErrTeamRunNotFound
	}
	run, err := store.GetTeamRun(r.Context(), identity.OwnerID, strings.TrimSpace(runID))
	if err != nil {
		return nil, err
	}
	if run == nil || run.WorkspaceID != identity.WorkspaceID {
		return nil, team.ErrTeamRunNotFound
	}
	return run, nil
}

func (h *Handler) teamRunCapabilitiesMap() map[string]string {
	store := h.getTeamStore()
	h.configureTeamRunRoutePreview(store)
	if productStore, ok := store.(team.TeamDefinitionRunStore); ok {
		return teamRunCapabilities(productStore)
	}
	return map[string]string{}
}
