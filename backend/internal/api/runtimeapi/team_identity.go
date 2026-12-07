package runtimeapi

import "strings"

// localSingleUserTeamIdentity is the implicit principal of an unconfigured
// local install. It is a fixed constant on purpose: it must never be derived
// from request headers, query parameters, or the request body, so a caller
// still cannot choose which team it owns.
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
