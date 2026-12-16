package commands

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
)

func TestParseMemoryBacklogOptions(t *testing.T) {
	preview, valid := parseMemoryBacklogOptions("")
	require.True(t, valid)
	require.Equal(t, 100, preview.limit)
	require.Empty(t, preview.mode)

	recovery, valid := parseMemoryBacklogOptions(
		"50 --retry --class invalid_json --apply --yes --reason operator",
	)
	require.True(t, valid)
	require.Equal(t, 50, recovery.limit)
	require.Equal(t, memoryruntime.BacklogRecoveryRetry, recovery.mode)
	require.Equal(t, memoryruntime.BacklogClassInvalidJSON, recovery.class)
	require.True(t, recovery.apply)
	require.Equal(t, "operator", recovery.reason)

	route, valid := parseMemoryBacklogOptions("1 --retry --class provider_route --dry-run")
	require.True(t, valid)
	require.Equal(t, memoryruntime.BacklogClassProviderRoute, route.class)
	require.False(t, route.apply)
	_, valid = parseMemoryBacklogOptions("--retry --class unsupported")
	require.False(t, valid)

	_, valid = parseMemoryBacklogOptions("--class auth")
	require.False(t, valid, "class filtering requires a recovery mode")

	_, valid = parseMemoryBacklogOptions("--retry --dead-letter")
	require.False(t, valid)

	_, valid = parseMemoryBacklogOptions("--retry --apply --dry-run")
	require.False(t, valid)
}

func TestParseMemoryBackfillOptions(t *testing.T) {
	limit, apply, valid := parseMemoryBackfillOptions("")
	require.True(t, valid)
	require.Equal(t, 20, limit)
	require.False(t, apply)

	limit, apply, valid = parseMemoryBackfillOptions("50 --apply --yes")
	require.True(t, valid)
	require.Equal(t, 50, limit)
	require.True(t, apply)

	_, _, valid = parseMemoryBackfillOptions("--apply --dry-run")
	require.False(t, valid)
}
