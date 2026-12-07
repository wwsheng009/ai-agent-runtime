package runtimeapi

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTeamIdentitySourceConfigured(t *testing.T) {
	require.False(t, teamIdentitySourceConfigured(ScopeResolverConfig{Enabled: false}))
	require.False(t, teamIdentitySourceConfigured(ScopeResolverConfig{Enabled: true}))
	require.False(t, teamIdentitySourceConfigured(ScopeResolverConfig{
		Enabled: true, JWTClaimsEnabled: true,
	}))
	require.True(t, teamIdentitySourceConfigured(ScopeResolverConfig{
		Enabled: true, JWTClaimsEnabled: true, JWTSecret: "secret",
	}))
	require.True(t, teamIdentitySourceConfigured(ScopeResolverConfig{
		Enabled:      true,
		APIKeyScopes: map[string]UsageScope{"k": {UserID: "u", WorkspaceID: "w"}},
	}))
}
