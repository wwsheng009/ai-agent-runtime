package agent

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

func TestMemoryContextBudgetDistinguishesExplicitZero(t *testing.T) {
	require.Positive(t, newDefaultContextManager(&Config{}, nil).Budget.ProjectMemoryTokens)
	for _, value := range []any{0, int32(0), int64(0), float64(0)} {
		cfg := &Config{Options: map[string]any{"context_project_memory_tokens": value}}
		require.Zero(t, newDefaultContextManager(cfg, nil).Budget.ProjectMemoryTokens)
	}
	cfg := &Config{Options: map[string]any{"context_project_memory_tokens": 250}}
	require.Equal(t, 250, newDefaultContextManager(cfg, nil).Budget.ProjectMemoryTokens)
}

func TestMemoryConfigFromOptionsCarriesReadPolicy(t *testing.T) {
	cfg := memoryConfigFromOptions(map[string]interface{}{
		"memory_stale_behavior":    "warn",
		"memory_freshness_enabled": false,
		"memory_redaction_enabled": false,
	}, memorystore.Config{})
	require.Equal(t, "warn", cfg.StaleBehavior)
	require.True(t, cfg.FreshnessDisabled)
	require.True(t, cfg.DisableSecretFilter)

	for _, options := range []map[string]interface{}{
		nil, {}, {"memory_redaction_enabled": "unexpected"},
		{"memory_redaction_enabled": true},
	} {
		cfg := memoryConfigFromOptions(options, memorystore.Config{})
		require.False(t, cfg.FreshnessDisabled)
		require.False(t, cfg.DisableSecretFilter, "absent/invalid input must keep the safe default")
	}
}

func TestMemoryConfigFromOptionsCarriesInjectionCategoryBudgets(t *testing.T) {
	cfg := memoryConfigFromOptions(map[string]interface{}{
		"memory_injection_budget_core":      0.20,
		"memory_injection_budget_task":      0.15,
		"memory_injection_budget_retrieved": 0.40,
		"memory_injection_budget_procedure": 0.15,
		"memory_injection_budget_reference": 0.10,
	}, memorystore.Config{})
	require.True(t, cfg.CategoryBudgetsEnabled)
	require.Equal(t, memorystore.InjectionCategoryBudgets{
		Core: 0.20, Task: 0.15, Retrieved: 0.40,
		Procedure: 0.15, Reference: 0.10,
	}, cfg.CategoryBudgets)
}
