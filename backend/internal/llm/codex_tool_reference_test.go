package llm

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"

	"github.com/stretchr/testify/require"
)

func TestResponsesToolLogReferenceAcrossWindows(t *testing.T) {
	server := llmtest.NewResponses(t, llmtest.ToolThenText)
	runtime := responsesRuntime(t, server, "direct-stream", incrementalConfig())
	foreign := "pirten_ref:v1:" + strings.Repeat("X", 50)
	sample := func(step, epoch int, followup bool) {
		t.Helper()
		req := continuationRequest(step)
		req.Session = req.Session.AtEpoch(epoch)
		key := "thread"
		if epoch != 0 {
			key = "thread#prompt-cache-epoch-1"
			req.Messages[0].Content = "checkpoint"
		}
		req.Metadata = map[string]any{"prompt_cache_key": key}
		if step > 0 {
			req.Messages[2].Content = "log: " + foreign
		}
		if followup {
			req.Messages = append(req.Messages, *types.NewAssistantMessage("ok"), *types.NewUserMessage("continue"))
		}
		require.NoError(t, runSample(t.Context(), runtime, "direct-stream", req))
		if step > 0 {
			require.Equal(t, "log: "+foreign, req.Messages[2].Content)
		}
	}

	sample(0, 0, false)
	sample(1, 0, false)
	sample(1, 1, false)
	sample(2, 1, false)
	server.Disconnect()
	require.Eventually(t, func() bool { return runtime.Responses.ActiveConnections() == 0 }, time.Second, time.Millisecond)
	sample(2, 1, false)
	sample(2, 1, true)

	frames := server.Frames()
	require.Len(t, frames, 6)
	for i, previous := range []string{"", "first", "", "response_3", "", "response_5"} {
		body := frames[i].Body
		encoded, err := json.Marshal(body)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), foreign)
		if previous == "" {
			require.NotContains(t, body, "previous_response_id")
		} else {
			require.Equal(t, previous, body["previous_response_id"])
			require.Len(t, body["input"], 1)
		}
		if i == 1 || i == 2 || i == 4 {
			require.Contains(t, string(encoded), "log: [REDACTED]")
		}
	}
}
