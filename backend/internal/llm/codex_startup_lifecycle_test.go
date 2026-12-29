package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
)

func TestResponsesStartupPrewarmLimit(test *testing.T) {
	for _, mode := range []string{"handshake", "1009", "late-1009"} {
		test.Run(mode, func(test *testing.T) {
			server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
				if index == 1 && mode != "handshake" {
					if mode == "late-1009" {
						conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.metadata"}`))
					}
					conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseMessageTooBig, ""), time.Now().Add(time.Second))
					return false
				}
				return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
			})
			server.Handshake = func(index int, headers http.Header) int {
				if index == 1 && mode == "handshake" {
					headers.Set("X-Codex-Websocket-Max-Message-Bytes", "0")
				}
				return 0
			}
			server.Post = func(writer http.ResponseWriter, req *http.Request) {
				var body map[string]any
				assert.NoError(test, json.NewDecoder(req.Body).Decode(&body))
				assert.Len(test, body["input"], 1)
				assert.NotContains(test, body, "generate")
				assert.NotContains(test, body, "previous_response_id")
				assert.NotContains(test, body["client_metadata"], "request_kind")
				writer.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(writer, "data: %s\n\n", llmtest.Completed(0))
			}
			config := incrementalConfig()
			config.Websocket.Startup = "prewarm"
			runtime := responsesRuntime(test, server, "direct-aggregate", config)
			clock := llmtest.Clock{Now: time.Now()}
			runtime.Responses.now = func() time.Time { return clock.Now }
			sample := func() { require.NoError(test, sampleResponses(test.Context(), runtime, "direct-aggregate", "turn")) }
			sample()
			clock.Now = clock.Now.Add(4 * time.Minute)
			sample()
			if mode == "late-1009" {
				require.Equal(test, [3]int{2, 3, 0}, server.Counts())
				return
			}
			warmups := 0
			if mode == "1009" {
				warmups = 1
			}
			require.Equal(test, [3]int{1, warmups, 2}, server.Counts())
			clock.Now = clock.Now.Add(time.Minute)
			sample()
			require.Equal(test, [3]int{2, warmups + 1, 2}, server.Counts())
			require.NotContains(test, server.Frames()[warmups].Body, "generate")
		})
	}
}

func TestResponsesStartupExpired(test *testing.T) {
	for _, transition := range []string{"reload", "reopen", "rollback"} {
		for _, phase := range []string{"upgrade", "426", "completed"} {
			test.Run(transition+"/"+phase, func(test *testing.T) {
				checkExpiredStartup(test, transition, phase)
			})
		}
	}
}

func TestResponsesStartupInvalidatesWaiters(test *testing.T) {
	for _, transition := range []string{"reload", "rollback"} {
		test.Run(transition, func(test *testing.T) { checkStartupWaiters(test, transition) })
	}
}

func checkStartupWaiters(test *testing.T, transition string) {
	ctx, cancel := context.WithTimeout(test.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if index == 1 {
			close(started)
			<-ctx.Done()
			return false
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	config := incrementalConfig()
	config.Websocket.Startup = "prewarm"
	runtime := responsesRuntime(test, server, "direct-aggregate", config)
	host := &runtime.Responses
	provider, err := runtime.GetProvider("p")
	require.NoError(test, err)
	host.capacity = 1
	results := make(chan error, 3)
	sample := func() { results <- sampleResponses(ctx, runtime, "direct-aggregate", "turn") }
	go sample()
	select {
	case <-started:
	case <-ctx.Done():
		test.Fatal("startup not reached")
	}
	go sample()
	require.Eventually(test, func() bool {
		host.mu.Lock()
		defer host.mu.Unlock()
		return host.threads["thread"].waiting == 1
	}, time.Second, time.Millisecond)
	count := 2
	if transition == "reload" {
		count++
		other := continuationRequest(0)
		other.Session.RootID, other.Session.ThreadID = "other", "other"
		go func() { results <- runSample(ctx, runtime, "direct-aggregate", other) }()
		require.Eventually(test, func() bool {
			host.mu.Lock()
			defer host.mu.Unlock()
			thread := host.threads["other"]
			return thread != nil && thread.active && thread.conn == nil
		}, time.Second, time.Millisecond)
		require.NoError(test, runtime.ReplaceProviderRegistration("p", provider))
	} else {
		RetireCodexSocket(host.ChatContext(ctx, SessionContext{ThreadID: "thread"}, true))
	}
	for range count {
		select {
		case err := <-results:
			require.True(test, ReplayBlocked(err), "old sample returned %v", err)
		case <-time.After(time.Second):
			test.Fatal("invalidation blocked on unanswered prewarm")
		}
	}
	require.Zero(test, host.ActiveConnections())
	require.Equal(test, [3]int{1, 1, 0}, server.Counts())
	require.NoError(test, sampleResponses(ctx, runtime, "direct-aggregate", "next"))
	require.Equal(test, [3]int{2, 2, 0}, server.Counts())
}

func checkExpiredStartup(test *testing.T, transition, phase string) {
	ctx, cancel := context.WithTimeout(test.Context(), 5*time.Second)
	defer cancel()
	started, resume := make(chan struct{}), make(chan struct{})
	pause := func() {
		close(started)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	}
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if phase == "completed" && index == 1 {
			pause()
			return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"expired","status":"completed","output":[]}}`)) == nil
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
	})
	server.Handshake = func(index int, headers http.Header) int {
		if index == 1 && phase != "completed" {
			pause()
			if phase == "426" {
				return http.StatusUpgradeRequired
			}
		}
		return 0
	}
	config := incrementalConfig()
	config.Websocket.Startup = "prewarm"
	runtime := responsesRuntime(test, server, "direct-aggregate", config)
	host := &runtime.Responses
	sample := func() error { return sampleResponses(ctx, runtime, "direct-aggregate", "turn") }
	result := make(chan error, 1)
	go func() { result <- sample() }()
	select {
	case <-started:
	case <-ctx.Done():
		test.Fatal("startup not reached")
	}
	switch transition {
	case "reload":
		provider, err := runtime.GetProvider("p")
		require.NoError(test, err)
		require.NoError(test, runtime.ReplaceProviderRegistration("p", provider))
	case "reopen":
		host.CloseThread("thread")
		require.NoError(test, sample())
	case "rollback":
		RetireCodexSocket(host.ChatContext(ctx, SessionContext{ThreadID: "thread"}, true))
	}
	close(resume)
	select {
	case err := <-result:
		require.True(test, ReplayBlocked(err), "old sample returned %v, wire counts %v", err, server.Counts())
	case <-ctx.Done():
		test.Fatal("expired startup did not exit")
	}
	creates := 0
	if phase == "completed" {
		creates++
		require.Equal(test, false, server.Frames()[0].Body["generate"])
	}
	if transition == "reopen" {
		creates++
		require.Equal(test, 1, host.ActiveConnections())
	} else {
		require.Equal(test, [3]int{1, creates, 0}, server.Counts())
		require.Zero(test, host.ActiveConnections())
		require.Zero(test, host.snapshotBytes)
		require.NoError(test, sample())
	}
	require.Equal(test, [3]int{2, creates + 1, 0}, server.Counts())
	business := server.Frames()[creates]
	require.Equal(test, 2, business.Connection)
	require.NotContains(test, business.Body, "generate")
	require.NotContains(test, business.Body, "previous_response_id")
	require.Len(test, business.Body["input"], 1)
}
