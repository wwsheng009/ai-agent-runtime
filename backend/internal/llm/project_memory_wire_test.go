package llm

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestProjectMemoryAttemptRevalidatesBeforeFinalWire(t *testing.T) {
	memory := types.NewAssistantMessage("Project durable memory:\n- [decision] stale projection (id=mem_old)")
	memory.Metadata["context_stage"] = "project_memory"
	memory.Metadata["context_snapshot"] = true
	memory.Metadata["memory_version"] = 2

	current := true
	ctx, attempt := WithProjectMemoryAttempt(context.Background(), []types.Message{*memory}, func() bool {
		return current
	})
	req := &LLMRequest{Messages: []types.Message{*memory}}

	require.False(t, revalidateProjectMemory(ctx, req))
	wire, err := marshalProtocolRequestBody(ctx, "openai", map[string]interface{}{
		"messages": req.Messages,
	})
	require.NoError(t, err)
	require.Equal(t, []bool{true}, attempt.Serialized())
	require.Contains(t, string(wire), "stale projection")

	// Source invalidation is checked again at the provider boundary. The
	// request is rebuilt without the whole derived block, never with edited
	// memory prose or a stale citation list.
	current = false
	require.True(t, revalidateProjectMemory(ctx, req))
	require.Empty(t, req.Messages)
	wire, err = marshalProtocolRequestBody(ctx, "openai", map[string]interface{}{
		"messages": req.Messages,
	})
	require.NoError(t, err)
	require.Equal(t, []bool{false}, attempt.Serialized())
	require.False(t, strings.Contains(string(wire), "stale projection"))
}
