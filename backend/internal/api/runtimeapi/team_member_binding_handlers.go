package runtimeapi

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// TeamMemberBindingTargetAuthorizer decides whether the authenticated
// workspace principal may attribute a member binding to another user. Hosts
// must implement it from a trusted workspace membership source and a
// binding-administrator permission. Without one, bindings are restricted to
// the authenticated principal.
type TeamMemberBindingTargetAuthorizer interface {
	AuthorizeTeamMemberBindingTarget(ctx context.Context, identity teamProductIdentity, targetUserID string) error
}

type TeamMemberBindingTargetAuthorizerFunc func(context.Context, teamProductIdentity, string) error

func (f TeamMemberBindingTargetAuthorizerFunc) AuthorizeTeamMemberBindingTarget(
	ctx context.Context,
	identity teamProductIdentity,
	targetUserID string,
) error {
	if f == nil {
		return fmt.Errorf("Team member binding authorization is unavailable")
	}
	return f(ctx, identity, targetUserID)
}

// SetTeamMemberBindingTargetAuthorizer installs the trusted workspace
// membership/permission check used for cross-user member bindings. Passing nil
// restores the fail-closed self-only default.
func (h *Handler) SetTeamMemberBindingTargetAuthorizer(authorizer TeamMemberBindingTargetAuthorizer) {
	if h == nil {
		return
	}
	h.teamMemberBindingMu.Lock()
	h.teamMemberBindingAuthorizer = authorizer
	h.teamMemberBindingMu.Unlock()
}

type teamMemberBindingAPIRequest struct {
	UserID          string `json:"user_id"`
	ProfileKey      string `json:"profile_key"`
	DisplayName     string `json:"display_name,omitempty"`
	Capacity        int    `json:"capacity"`
	Enabled         *bool  `json:"enabled,omitempty"`
	ExpectedVersion int64  `json:"expected_version,omitempty"`
}

func (h *Handler) teamMemberBindingStore(w http.ResponseWriter, r *http.Request) (team.TeamMemberBindingStore, bool) {
	store := h.getTeamStore()
	bindingStore, ok := store.(team.TeamMemberBindingStore)
	if !ok || bindingStore == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_MEMBER_BINDINGS_UNAVAILABLE",
			"Team member bindings are unavailable", "unavailable", true)
		return nil, false
	}
	return bindingStore, true
}

func teamMemberBindingCapabilities() map[string]string {
	return map[string]string{
		"member_binding_read":   "supported",
		"member_binding_create": "supported",
		"member_binding_update": "supported",
		"member_binding_delete": "supported",
	}
}

func (h *Handler) ListTeamMemberBindings(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamMemberBindingStore(w, r)
	if !ok {
		return
	}
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			limit = parsed
		}
	}
	bindings, err := store.ListTeamMemberBindings(
		r.Context(), identity.WorkspaceID, r.URL.Query().Get("profile_key"), limit,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"bindings":     bindings,
		"count":        len(bindings),
		"limit":        limit,
		"capabilities": teamMemberBindingCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func (h *Handler) GetTeamMemberBinding(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamMemberBindingStore(w, r)
	if !ok {
		return
	}
	binding, err := store.GetTeamMemberBinding(
		r.Context(), identity.WorkspaceID, strings.TrimSpace(mux.Vars(r)["id"]),
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	if binding == nil {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_MEMBER_BINDING_NOT_FOUND",
			"Team member binding not found", "not_found", false)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"binding":      binding,
		"capabilities": teamMemberBindingCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func (h *Handler) CreateTeamMemberBinding(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamMemberBindingStore(w, r)
	if !ok {
		return
	}
	var request teamMemberBindingAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	enabled := true
	if request.Enabled != nil {
		enabled = *request.Enabled
	}
	userID, err := h.teamMemberBindingTargetUser(r.Context(), identity, request.UserID)
	if err != nil {
		writeTeamProductError(w, r, http.StatusForbidden, "TEAM_MEMBER_BINDING_FORBIDDEN",
			err.Error(), "authorization", false)
		return
	}
	binding, err := store.CreateTeamMemberBinding(r.Context(), team.TeamMemberBindingRequest{
		WorkspaceID: identity.WorkspaceID,
		UserID:      userID,
		ProfileKey:  request.ProfileKey,
		DisplayName: request.DisplayName,
		Capacity:    request.Capacity,
		Enabled:     enabled,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusCreated, map[string]interface{}{
		"binding":      binding,
		"capabilities": teamMemberBindingCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func (h *Handler) UpdateTeamMemberBinding(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamMemberBindingStore(w, r)
	if !ok {
		return
	}
	var request teamMemberBindingAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	enabled := true
	if request.Enabled != nil {
		enabled = *request.Enabled
	}
	userID, err := h.teamMemberBindingTargetUser(r.Context(), identity, request.UserID)
	if err != nil {
		writeTeamProductError(w, r, http.StatusForbidden, "TEAM_MEMBER_BINDING_FORBIDDEN",
			err.Error(), "authorization", false)
		return
	}
	binding, err := store.UpdateTeamMemberBinding(r.Context(), team.TeamMemberBindingRequest{
		ID:              strings.TrimSpace(mux.Vars(r)["id"]),
		WorkspaceID:     identity.WorkspaceID,
		UserID:          userID,
		ProfileKey:      request.ProfileKey,
		DisplayName:     request.DisplayName,
		Capacity:        request.Capacity,
		Enabled:         enabled,
		ExpectedVersion: request.ExpectedVersion,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"binding":      binding,
		"capabilities": teamMemberBindingCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}

func (h *Handler) teamMemberBindingTargetUser(
	ctx context.Context,
	identity teamProductIdentity,
	requested string,
) (string, error) {
	target := strings.TrimSpace(requested)
	if target == "" {
		target = strings.TrimSpace(identity.OwnerID)
	}
	if target == "" {
		return "", fmt.Errorf("target user_id is required")
	}
	if target == strings.TrimSpace(identity.OwnerID) {
		return target, nil
	}
	h.teamMemberBindingMu.RLock()
	authorizer := h.teamMemberBindingAuthorizer
	h.teamMemberBindingMu.RUnlock()
	if authorizer != nil {
		if err := authorizer.AuthorizeTeamMemberBindingTarget(ctx, identity, target); err != nil {
			return "", err
		}
		return target, nil
	}
	return "", fmt.Errorf("cross-user Team member bindings require configured workspace membership authorization")
}

func (h *Handler) DeleteTeamMemberBinding(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamMemberBindingStore(w, r)
	if !ok {
		return
	}
	expectedVersion, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("expected_version")), 10, 64)
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID",
			"expected_version must be a positive integer", "validation", false)
		return
	}
	err = store.DeleteTeamMemberBinding(
		r.Context(), identity.WorkspaceID, strings.TrimSpace(mux.Vars(r)["id"]), expectedVersion,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"binding_id":   strings.TrimSpace(mux.Vars(r)["id"]),
		"deleted":      true,
		"capabilities": teamMemberBindingCapabilities(),
		"request_id":   teamProductRequestID(w, r),
	})
}
