package skill

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExecutorSetRegistryKeepsDisabledImplicitIndexDisabled(t *testing.T) {
	source := NewRegistry(nil)
	require.NoError(t, source.Register(&Skill{Name: "alpha-skill", Description: "alpha"}))
	filtered := source.FilteredCopy([]string{"alpha-skill"})

	executor := NewExecutor(source, nil, nil)
	require.Nil(t, executor.implicitIndex)

	executor.SetRegistry(filtered)
	require.Same(t, filtered, executor.registry)
	require.Nil(t, executor.implicitIndex, "replacing a registry must not enable disabled implicit invocation tracking")

	executor.SetImplicitInvocationIndex(BuildImplicitInvocationIndex(filtered.ListSummaries()))
	before := executor.implicitIndex
	require.NotNil(t, before)

	executor.SetRegistry(source)
	require.Same(t, source, executor.registry)
	require.NotNil(t, executor.implicitIndex)
	require.NotSame(t, before, executor.implicitIndex, "an enabled implicit invocation index must be rebuilt for the narrowed registry")
}
