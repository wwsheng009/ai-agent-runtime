package commands

import (
	"bufio"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelcard"
)

func TestSessionPolicyModelSelection(t *testing.T) {
	p := config.Provider{Enabled: true, DefaultModel: "beta", SupportedModels: []string{"beta", " * ", "alpha"},
		ModelCapabilities: map[string]config.ModelCapabilitySpec{"*": {}, "prefix-*": {}}}
	s := &ChatSession{Provider: p, ProviderName: "p", Model: "alpha"}
	for _, list := range [][]string{
		modelPickerModelOptions(p, "alpha"), runtimeModelSelectionOptions(s), collectRuntimeProviderModels(p),
	} {
		require.Equal(t, []string{"alpha", "beta"}, list)
	}
	require.Equal(t, "alpha", selectModelWithReaderNumeric(p, bufio.NewReader(strings.NewReader("1\n"))))
	require.Equal(t, []string{"beta", " * ", "alpha"}, p.SupportedModels)
	require.Error(t, chatModelAdditionTextError(p, "ok *"))
	_, _, err := resolveModelCommandExecutionContext(s, "p", "*")
	require.Error(t, err)
	s.Config = &config.Config{}
	s.Config.Providers.Items = map[string]config.Provider{"p": p}
	_, _, err = resolveModelCommandExecutionContext(s, "p", "*")
	require.Error(t, err)
}

func TestSessionPolicyAliasAndRefresh(t *testing.T) {
	p := config.Provider{Protocol: "codex", ModelMappings: map[string]string{"friendly": "target"},
		ModelCapabilities: map[string]config.ModelCapabilitySpec{
			"*": {CompactSessionStrategy: "new_session", SessionPolicy: config.SessionPolicy{
				AutoCompactCallLimit: new(95), AutoCompactCallReserve: new(5),
				SessionRequirements: &config.SessionRequirements{RequireSystemInstruction: new(true)},
			}},
			"friendly": {SessionPolicy: config.SessionPolicy{AutoCompactCallReserve: new(0),
				SessionRequirements: &config.SessionRequirements{RequireSystemInstruction: new(false)}}},
			"target": {SessionPolicy: config.SessionPolicy{AutoCompactCallLimit: new(40)}},
		}}
	original := p.ModelCapabilities["friendly"]
	refresh := refreshProviderModelCapabilitiesFromEndpoint("p", "codex", p,
		[]providerModelInfo{{ID: "friendly", MaxContextTokens: 256000}})
	p.ModelCapabilities = refresh.nextCapabilities
	require.Equal(t, 256000, p.ModelCapabilities["friendly"].MaxContextTokens)
	for _, card := range []config.ModelCapabilitySpec{
		p.ModelCapabilities["friendly"], modelcard.MergeCapabilityPreferCard(p.ModelCapabilities["*"], original),
		modelcard.MergeCapabilityPreferRemote(p.ModelCapabilities["*"], original),
	} {
		require.Equal(t, original.SessionPolicy, card.SessionPolicy)
		require.NotSame(t, original.AutoCompactCallReserve, card.AutoCompactCallReserve)
		require.NotSame(t, original.SessionRequirements, card.SessionRequirements)
	}
	s := &ChatSession{ProviderName: "p", Provider: p, RequestedModel: "friendly", Model: "target"}
	policy := resolveSharedChatPromptBudget(s).SessionPolicy
	require.Equal(t, 95, *policy.AutoCompactCallLimit)
	require.Zero(t, *policy.AutoCompactCallReserve)
	require.False(t, *policy.SessionRequirements.RequireSystemInstruction)
	s.RequestedProvider = "different"
	require.Equal(t, 40, *resolveSharedChatPromptBudget(s).SessionPolicy.AutoCompactCallLimit)
}
