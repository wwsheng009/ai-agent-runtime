package team

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuiltInTeamProfilesProvideTheInitialRoleCatalog(t *testing.T) {
	profiles := BuiltInTeamProfiles()
	require.Len(t, profiles, 9)

	seen := make(map[string]struct{}, len(profiles))
	for _, builtIn := range profiles {
		require.True(t, builtIn.BuiltIn)
		require.Equal(t, int64(1), builtIn.Version)
		require.NotEmpty(t, builtIn.Config.ProfileKey)
		require.NotEmpty(t, builtIn.Config.Name)
		require.NotEmpty(t, builtIn.Config.RolePrompt)
		require.NotEmpty(t, builtIn.Config.Responsibilities)
		require.NotEmpty(t, builtIn.Config.Expertise)
		require.NotNil(t, builtIn.Config.OutputContract)
		require.NotNil(t, builtIn.Config.ReviewPolicy)
		require.NotNil(t, builtIn.Config.ToolPolicy)
		require.NotNil(t, builtIn.Config.ContextPolicy)
		require.NoError(t, ValidateTeammateProfile(builtIn.Config), builtIn.Config.ProfileKey)
		_, err := NormalizeTeammateProfileJSON(mustMarshalProfile(t, builtIn.Config))
		require.NoError(t, err, builtIn.Config.ProfileKey)
		assert.Empty(t, builtIn.Config.ToolPolicy.Allowlist, builtIn.Config.ProfileKey)
		assert.Empty(t, builtIn.Config.ToolPolicy.Denylist, builtIn.Config.ProfileKey)

		if _, exists := seen[builtIn.Config.ProfileKey]; exists {
			t.Fatalf("duplicate built-in profile key %q", builtIn.Config.ProfileKey)
		}
		seen[builtIn.Config.ProfileKey] = struct{}{}
	}
	assert.Equal(t, map[string]struct{}{
		"architect":         {},
		"backend-engineer":  {},
		"frontend-engineer": {},
		"researcher":        {},
		"qa-engineer":       {},
		"code-reviewer":     {},
		"devops-engineer":   {},
		"security-analyst":  {},
		"technical-writer":  {},
	}, seen)
}

func TestBuiltInTeamProfilesReturnIndependentValues(t *testing.T) {
	first := BuiltInTeamProfiles()
	require.NotEmpty(t, first)
	first[0].Config.Name = "mutated"
	first[0].Config.Responsibilities[0] = "mutated"
	first[0].Config.ToolPolicy.InheritTeamPolicy = false

	second := BuiltInTeamProfiles()
	require.Equal(t, "Architect", second[0].Config.Name)
	require.NotEqual(t, "mutated", second[0].Config.Responsibilities[0])
	require.True(t, second[0].Config.ToolPolicy.InheritTeamPolicy)
}

func mustMarshalProfile(t *testing.T, profile TeammateProfile) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(profile)
	require.NoError(t, err)
	return raw
}
