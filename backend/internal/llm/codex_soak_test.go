package llm

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func BenchmarkResponsesRuntimeSoak(bench *testing.B) {
	const slots = 32
	server := llmtest.NewResponses(bench, nil)
	owner := responsesRuntime(bench, server, "direct-aggregate", incrementalConfig())
	host := &owner.Responses
	results := make(chan error, slots)
	threads := make(map[int]string)
	previous := make(map[int]string)
	readers := make([]*codexSharedConnection, 0, slots)
	peakSnapshot := 0
	turns := 0
	batch := func() {
		incremental := turns%2 != 0
		for index := range slots {
			name := fmt.Sprintf("thread-%d", index)
			request := continuationRequest(0)
			request.Session.RootID, request.Session.ThreadID = name, name
			request.Session.TurnID = fmt.Sprintf("turn-%d", turns)
			request.Messages[0].Content = name
			if incremental {
				request.Messages = append(request.Messages, types.Message{Role: "assistant", Content: "ok"}, types.Message{Role: "user", Content: name})
			}
			go func() { results <- runSample(bench.Context(), owner, "direct-aggregate", request) }()
		}
		for range slots {
			require.NoError(bench, <-results)
		}
		frames := server.TakeFrames()
		require.Len(bench, frames, slots)
		for index, frame := range frames {
			input := frame.Body["input"].([]any)
			require.Len(bench, input, 1)
			content := input[0].(map[string]any)["content"].([]any)
			name := content[0].(map[string]any)["text"].(string)
			if turns == 0 {
				threads[frame.Connection] = name
			}
			require.Equal(bench, threads[frame.Connection], name)
			if incremental {
				require.Equal(bench, previous[frame.Connection], frame.Body["previous_response_id"])
			} else {
				require.NotContains(bench, frame.Body, "previous_response_id")
			}
			previous[frame.Connection] = fmt.Sprintf("response_%d", turns*slots+index+1)
		}
		turns++
		require.Equal(bench, [3]int{slots, turns * slots, 0}, server.Counts())
		host.mu.Lock()
		used, retained := host.used, host.snapshotBytes
		host.mu.Unlock()
		require.Equal(bench, slots, used)
		require.Positive(bench, retained)
		require.LessOrEqual(bench, retained, codexHostSnapshotLimit)
		peakSnapshot = max(peakSnapshot, retained)
	}
	batch()
	batch()
	host.mu.Lock()
	for _, thread := range host.threads {
		readers = append(readers, thread.conn)
	}
	host.mu.Unlock()
	require.Len(bench, readers, slots)
	heap := func() uint64 {
		runtime.GC()
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return stats.HeapAlloc
	}
	initial := heap()
	for bench.Loop() {
		batch()
	}
	final := heap()
	host.Close()
	deadline := time.After(5 * time.Second)
	for _, conn := range readers {
		select {
		case <-conn.readerDone:
		case <-deadline:
			bench.Fatal("reader outlived shutdown")
		}
	}
	require.Zero(bench, host.ActiveConnections())
	require.Zero(bench, host.snapshotBytes)
	require.Empty(bench, host.threads)
	bench.Logf("turns=%d wire=%v peakSnapshot=%d heapStart=%d heapEnd=%d", turns, server.Counts(), peakSnapshot, initial, final)
}
