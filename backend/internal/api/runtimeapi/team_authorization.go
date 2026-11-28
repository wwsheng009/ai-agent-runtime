package runtimeapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/gorilla/mux"
)

type legacyTeamIdentityContextKey struct{}
type legacyTeamLocalModeContextKey struct{}

// localSingleUserTeamIdentity is the implicit principal of an unconfigured
// local install. It is a fixed constant on purpose: it must never be derived
// from request headers, query parameters, or the request body, so a caller
// still cannot choose which team it owns. It only applies to direct loopback
// requests on a host that has no identity source configured at all (see
// teamIdentitySourceConfigured), which is the single-user desktop case.
const (
	localSingleUserTeamOwnerID     = "local-user"
	localSingleUserTeamWorkspaceID = "local-workspace"
)

// teamIdentitySourceConfigured reports whether this host can ever verify a Team
// product identity. Scope resolution being enabled is not enough: an install
// with no API-key bindings and no JWT secret has no way to establish an
// identity, so enforcing "verified identity required" there is a dead end
// rather than a security boundary.
func teamIdentitySourceConfigured(config ScopeResolverConfig) bool {
	if !config.Enabled {
		return false
	}
	if len(config.APIKeyScopes) > 0 {
		return true
	}
	return config.JWTClaimsEnabled && strings.TrimSpace(config.JWTSecret) != ""
}

// legacyTeamAuthorizationMiddleware applies the workspace boundary that
// legacy Team records themselves do not carry an owner field for. Every
// request requires an independently verified Team product identity;
// loopback transport and the Runtime access token alone are not identities.
func (h *Handler) legacyTeamAuthorizationMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if next == nil {
			http.NotFound(w, r)
			return
		}
		if !h.getScopeResolverConfig().Enabled && isDirectLoopbackRequest(r) {
			// Explicitly unconfigured local development mode retains the
			// single-user loopback experience. Any non-loopback request still
			// fails closed below; disabling scope resolution is not a remote
			// authorization bypass.
			ctx := context.WithValue(r.Context(), legacyTeamLocalModeContextKey{}, true)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if isDirectLoopbackRequest(r) && !teamIdentitySourceConfigured(h.getScopeResolverConfig()) {
			// Scope resolution is enabled, but this host has no API-key binding
			// and no JWT secret, so no request could ever present a verifiable
			// identity. Demanding one here would permanently lock local users
			// out of the Team panel with no self-service way back in. Fall back
			// to the fixed single-user loopback principal, which callers cannot
			// influence. Remote requests and hosts that do have an identity
			// source configured still fail closed below.
			identity := teamProductIdentity{
				OwnerID:     localSingleUserTeamOwnerID,
				WorkspaceID: localSingleUserTeamWorkspaceID,
			}
			ctx := context.WithValue(r.Context(), legacyTeamIdentityContextKey{}, identity)
			ctx = context.WithValue(ctx, legacyTeamLocalModeContextKey{}, true)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		identity, ok := h.requireLegacyTeamIdentity(w, r)
		if !ok {
			return
		}

		if teamID := strings.TrimSpace(mux.Vars(r)["id"]); teamID != "" {
			store := h.getTeamStore()
			if store == nil {
				writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_STORE_UNAVAILABLE",
					"Team resources are unavailable", "unavailable", true)
				return
			}
			record, err := store.GetTeam(r.Context(), teamID)
			if err != nil {
				writeTeamProductError(w, r, http.StatusInternalServerError, "TEAM_PRODUCT_INTERNAL",
					"Team resource authorization failed", "internal", false)
				return
			}
			if record == nil || !strings.EqualFold(strings.TrimSpace(record.WorkspaceID), identity.WorkspaceID) {
				// Keep missing and foreign-workspace records indistinguishable.
				writeTeamProductError(w, r, http.StatusNotFound, "TEAM_NOT_FOUND",
					"Team not found", "not_found", false)
				return
			}
		}

		ctx := context.WithValue(r.Context(), legacyTeamIdentityContextKey{}, identity)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func legacyTeamLocalModeFromRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	local, _ := r.Context().Value(legacyTeamLocalModeContextKey{}).(bool)
	return local
}

func (h *Handler) requireLegacyTeamIdentity(w http.ResponseWriter, r *http.Request) (teamProductIdentity, bool) {
	if identity, ok := legacyTeamIdentityFromRequest(r); ok {
		return identity, true
	}
	identity, ok := h.resolveTeamProductIdentity(r)
	if !ok {
		if h.localSingleUserTeamIdentityAllowed(r) {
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

func legacyTeamIdentityFromRequest(r *http.Request) (teamProductIdentity, bool) {
	if r == nil {
		return teamProductIdentity{}, false
	}
	identity, ok := r.Context().Value(legacyTeamIdentityContextKey{}).(teamProductIdentity)
	if !ok || strings.TrimSpace(identity.OwnerID) == "" || strings.TrimSpace(identity.WorkspaceID) == "" {
		return teamProductIdentity{}, false
	}
	return identity, true
}

func rejectLegacyTeamWorkspaceMismatch(w http.ResponseWriter, r *http.Request) {
	writeTeamProductError(w, r, http.StatusForbidden, "TEAM_WORKSPACE_FORBIDDEN",
		"Team workspace does not match the verified caller identity", "authorization", false)
}
