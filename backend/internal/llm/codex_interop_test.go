package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
	"golang.org/x/net/websocket"
)

func TestResponsesIndependentPeer(test *testing.T) {
	const size = 1 << 20
	large := strings.Repeat("汉字", size/6+100)
	var upgrades, creates, posts atomic.Int32
	peer := websocket.Server{Handler: func(conn *websocket.Conn) {
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		assert.Contains(test, conn.Request().Header.Get("Sec-WebSocket-Extensions"), "permessage-deflate")
		for step, want := range []string{large, "next"} {
			var payload []byte
			if !assert.NoError(test, websocket.Message.Receive(conn, &payload)) {
				return
			}
			if step == 0 {
				if !assert.Equal(test, size, len(payload)) {
					return
				}
				var tail []byte
				if !assert.NoError(test, websocket.Message.Receive(conn, &tail)) {
					return
				}
				payload = append(payload, tail...)
			}
			var create struct {
				Type     string
				Previous string `json:"previous_response_id"`
				Input    []struct{ Content []struct{ Text string } }
			}
			if !assert.NoError(test, json.Unmarshal(payload, &create)) || !assert.Len(test, create.Input, 1) || !assert.Len(test, create.Input[0].Content, 1) {
				return
			}
			assert.Equal(test, "response.create", create.Type)
			assert.Equal(test, []string{"", "response_1"}[step], create.Previous)
			assert.True(test, create.Input[0].Content[0].Text == want, "unexpected input at step %d", step)
			creates.Add(1)
			if !assert.NoError(test, websocket.Message.Send(conn, string(llmtest.Completed(step+1)))) {
				return
			}
		}
	}}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost {
			posts.Add(1)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		upgrades.Add(1)
		peer.ServeHTTP(writer, request)
	}))
	test.Cleanup(server.Close)
	config := incrementalConfig()
	config.Websocket.Compression = config.Websocket.Reuse
	runtime := responsesRuntime(test, &llmtest.Responses{Server: server}, "direct-aggregate", config)
	ctx, cancel := context.WithTimeout(test.Context(), 10*time.Second)
	defer cancel()
	request := continuationRequest(0)
	request.Messages[0].Content = large
	require.NoError(test, runSample(ctx, runtime, "direct-aggregate", request))
	request.Messages = append(request.Messages, types.Message{Role: "assistant", Content: "ok"}, types.Message{Role: "user", Content: "next"})
	require.NoError(test, runSample(ctx, runtime, "direct-aggregate", request))
	require.Equal(test, [3]int32{1, 2, 0}, [3]int32{upgrades.Load(), creates.Load(), posts.Load()})
}
