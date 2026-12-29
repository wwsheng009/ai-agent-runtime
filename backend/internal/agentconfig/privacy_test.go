package agentconfig

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/privacy"
)

func TestGlobalPrivacyProviderFragment(t *testing.T) {
	_, userProviders, main, fragment := providerFragmentFixture(t)
	beforeMain, beforeUser := readFileOrFail(t, main), readFileOrFail(t, userProviders)
	_, err := InitGlobalConfigLayered(main, "")
	require.NoError(t, err)
	local := privacy.ProviderConfig{InheritRules: new(false), Rules: []privacy.Rule{{Pattern: "local"}}}
	_, err = UpdateProviderConfig(main, ProviderConfigUpdate{Name: "project-prov", Privacy: &local})
	require.NoError(t, err)
	presets := privacy.Defaults()
	presets.Enabled = true
	for _, global := range []privacy.Config{presets, {Enabled: true, Rules: []privacy.Rule{}}} {
		require.NoError(t, UpdateGlobalPrivacy(main, global))
		require.Equal(t, beforeMain, readFileOrFail(t, main))
		require.Equal(t, beforeUser, readFileOrFail(t, userProviders))
		require.Contains(t, readFileOrFail(t, fragment), "privacy:")

		cfg, err := ReloadGlobalConfig(main)
		require.NoError(t, err)
		p := cfg.Providers.Items["project-prov"]
		require.Equal(t, local, p.Privacy)
		require.Equal(t, global.Enabled, p.Privacy.Effective(p.GlobalPrivacy).Enabled)
		require.Equal(t, local.Rules, p.Privacy.Effective(p.GlobalPrivacy).Rules)
		other := cfg.Providers.Items["user-prov"]
		require.True(t, other.Privacy.InheritsGlobalRules())
		require.Equal(t, global.Enabled, other.Privacy.Effective(other.GlobalPrivacy).Enabled)
		require.Equal(t, global.Rules, other.Privacy.Effective(other.GlobalPrivacy).Rules)
	}
	off := privacy.Config{Enabled: false, Rules: presets.Rules}
	require.NoError(t, UpdateGlobalPrivacy(main, off))
	cfg, err := ReloadGlobalConfig(main)
	require.NoError(t, err)
	for _, name := range []string{"project-prov", "user-prov"} {
		p := cfg.Providers.Items[name]
		require.False(t, p.Privacy.Effective(p.GlobalPrivacy).Enabled)
	}
}
