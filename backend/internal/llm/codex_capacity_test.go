package llm

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestResponsesRuntimeCapacity(test *testing.T) {
	const slots, threads, rounds = 32, 40, 8
	ctx, cancel := context.WithTimeout(test.Context(), 30*time.Second)
	defer cancel()
	resume := make(chan struct{})
	server := llmtest.NewResponses(test, nil)
	runtime := responsesRuntime(test, server, "direct-aggregate", incrementalConfig())
	host := &runtime.Responses
	readers := make(map[*codexSharedConnection]bool)
	server.Reply = func(conn *websocket.Conn, index int) bool {
		if index <= threads {
			host.mu.Lock()
			for _, thread := range host.threads {
				if thread.conn != nil {
					readers[thread.conn] = true
				}
			}
			host.mu.Unlock()
		}
		select {
		case <-resume:
		case <-ctx.Done():
			return false
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	}
	results := make(chan error, threads)
	sample := func(thread string, round int) {
		request := continuationRequest(0)
		request.Session.RootID, request.Session.ThreadID = thread, thread
		request.Messages[0].Content = thread
		for range round {
			request.Messages = append(request.Messages, types.Message{Role: "assistant", Content: "ok"}, types.Message{Role: "user", Content: thread})
		}
		results <- runSample(ctx, runtime, "direct-aggregate", request)
	}
	collect := func(count int) {
		test.Helper()
		for range count {
			select {
			case err := <-results:
				require.NoError(test, err)
			case <-ctx.Done():
				test.Fatal("capacity wait did not drain")
			}
		}
	}
	for index := range threads {
		go sample(fmt.Sprintf("thread-%d", index), 0)
	}
	require.EventuallyWithT(test, func(check *assert.CollectT) {
		host.mu.Lock()
		defer host.mu.Unlock()
		require.Equal(check, [3]int{slots, slots, 0}, server.Counts(), "threads=%d used=%d finished=%d", len(host.threads), host.used, len(results))
		require.Equal(check, threads, len(host.threads))
		require.Equal(check, slots, host.used)
		for _, thread := range host.threads {
			require.True(check, thread.active)
		}
	}, 10*time.Second, 10*time.Millisecond)
	close(resume)
	collect(threads)
	host.mu.Lock()
	var active []string
	for name, thread := range host.threads {
		if !thread.conn.closed() {
			active = append(active, name)
		}
	}
	host.mu.Unlock()
	require.Len(test, active, slots)
	require.Len(test, readers, threads)
	for round := 1; round <= rounds; round++ {
		for _, name := range active {
			go sample(name, round)
		}
		collect(slots)
	}
	require.Equal(test, [3]int{threads, threads + slots*rounds, 0}, server.Counts())
	checkCapacityFrames(test, server.Frames())
	host.mu.Lock()
	used := host.snapshotBytes
	host.mu.Unlock()
	require.Positive(test, used)
	require.LessOrEqual(test, used, codexHostSnapshotLimit)
	host.Close()
	for conn := range readers {
		select {
		case <-conn.readerDone:
		case <-ctx.Done():
			test.Fatal("reader outlived shutdown")
		}
	}
	require.Zero(test, host.ActiveConnections())
	require.Zero(test, host.snapshotBytes)
	require.Empty(test, host.threads)
}

func checkCapacityFrames(test *testing.T, frames []llmtest.Create) {
	test.Helper()
	owners := make(map[int]string)
	previous := make(map[int]string)
	for index, frame := range frames {
		input := frame.Body["input"].([]any)
		require.Len(test, input, 1)
		content := input[0].(map[string]any)["content"].([]any)
		name := content[0].(map[string]any)["text"].(string)
		if owner, reused := owners[frame.Connection]; reused {
			require.Equal(test, owner, name)
			require.Equal(test, previous[frame.Connection], frame.Body["previous_response_id"])
		} else {
			require.NotContains(test, frame.Body, "previous_response_id")
			owners[frame.Connection] = name
		}
		previous[frame.Connection] = fmt.Sprintf("response_%d", index+1)
	}
}

func TestResponsesSnapshotCapacity(test *testing.T) {
	host := new(CodexResponsesTransport)
	var slots []*codexSharedConnection
	for range codexHostSnapshotLimit / codexContinuationMaxBytes {
		conn := &codexSharedConnection{host: host}
		conn.replaceSnapshotLocked(&CodexContinuationSnapshot{Bytes: codexContinuationMaxBytes})
		slots = append(slots, conn)
	}
	require.Equal(test, codexHostSnapshotLimit, host.snapshotBytes)
	extra := &codexSharedConnection{host: host}
	extra.replaceSnapshotLocked(&CodexContinuationSnapshot{Bytes: 1})
	require.Nil(test, extra.snapshot)
	slots[0].replaceSnapshotLocked(nil)
	extra.replaceSnapshotLocked(&CodexContinuationSnapshot{Bytes: 1})
	require.NotNil(test, extra.snapshot)
	for _, conn := range append(slots, extra) {
		conn.replaceSnapshotLocked(nil)
	}
	require.Zero(test, host.snapshotBytes)
}
