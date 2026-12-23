package team

import (
	"testing"

	"github.com/stretchr/testify/require"

	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelrouting"
)

// newTaskRouteCatalogFixture mirrors the provider shape that caused a live Team
// Run to dispatch an unavailable model: the level points at a model that still
// has a generic capability card, while the provider's verified supported_models
// list no longer contains it.
func newTaskRouteCatalogFixture() *modelrouting.ConfigCatalog {
	cfg := &agentconfig.Config{}
	cfg.Providers.Items = map[string]agentconfig.Provider{
		"mdkj": {
			Enabled:      true,
			DefaultModel: "gpt-6.3-astra",
			SupportedModels: []string{
				"gpt-6.3-astra",
				"gpt-6.1-sol",
			},
			ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
				"gpt-6.3-astra": {MaxContextTokens: 500000},
				"gpt-6.1-sol":   {MaxContextTokens: 500000},
				"gpt-6.1-terra": {MaxContextTokens: 500000},
			},
		},
	}
	return modelrouting.NewConfigCatalog(cfg)
}

func newTaskRouteDifficultyConfig() *agentconfig.AICLISubagentRoutingConfig {
	enabled := true
	inherit := true
	validate := true
	return &agentconfig.AICLISubagentRoutingConfig{
		Enabled:                   &enabled,
		DefaultDifficulty:         modelrouting.DifficultyNormal,
		InheritParentWhenMissing:  &inherit,
		ValidateModelCapabilities: &validate,
		Levels: map[string]agentconfig.AICLISubagentRouteProfile{
			modelrouting.DifficultyHard:   {Provider: "mdkj", Model: "gpt-6.1-terra"},
			modelrouting.DifficultyNormal: {Provider: "mdkj", Model: "gpt-6.1-sol"},
		},
	}
}

func TestResolveTaskModelRouteFallsBackWhenVerifiedSupportedModelsExcludeLevelModel(t *testing.T) {
	resolver := modelrouting.Resolver{
		Config:  newTaskRouteDifficultyConfig(),
		Catalog: newTaskRouteCatalogFixture(),
	}
	parent := modelrouting.ParentDefaults{
		Provider:        "mdkj",
		Model:           "gpt-6.3-astra",
		ReasoningEffort: "max",
	}
	resolution, err := ResolveTaskModelRoute(TaskRouteRequest{
		Run:  RunRecord{ID: "team-route-test"},
		Task: Task{ID: "task-hard", Difficulty: modelrouting.DifficultyHard, Goal: "Review architecture"},
	}, parent, resolver)
	require.NoError(t, err)
	require.NotNil(t, resolution.Route)
	require.False(t, resolution.Disabled)
	require.Equal(t, "mdkj", resolution.Route.Provider)
	require.Equal(t, "gpt-6.3-astra", resolution.Route.Model, "an unverified model must not reach task dispatch")
	require.Equal(t, modelrouting.SourceFallback, resolution.Route.Source)
	require.True(t, resolution.Route.FallbackUsed)
	require.Contains(t, resolution.Route.Warnings, "model_unsupported")
	require.Contains(t, resolution.Route.Warnings, "model_fallback_parent")
	require.Empty(t, resolution.Route.Error)
}

func TestResolveTaskModelRouteKeepsVerifiedLevelModel(t *testing.T) {
	resolver := modelrouting.Resolver{
		Config:  newTaskRouteDifficultyConfig(),
		Catalog: newTaskRouteCatalogFixture(),
	}
	parent := modelrouting.ParentDefaults{
		Provider: "mdkj",
		Model:    "gpt-6.3-astra",
	}
	resolution, err := ResolveTaskModelRoute(TaskRouteRequest{
		Run:  RunRecord{ID: "team-route-test"},
		Task: Task{ID: "task-normal", Difficulty: modelrouting.DifficultyNormal, Goal: "Review tests"},
	}, parent, resolver)
	require.NoError(t, err)
	require.NotNil(t, resolution.Route)
	require.Equal(t, "mdkj", resolution.Route.Provider)
	require.Equal(t, "gpt-6.1-sol", resolution.Route.Model)
	require.Equal(t, modelrouting.SourceDifficultyLevel, resolution.Route.Source)
	require.False(t, resolution.Route.FallbackUsed)
	require.NotContains(t, resolution.Route.Warnings, "model_unsupported")
}
