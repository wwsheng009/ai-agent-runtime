package llmtest

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type Responses struct {
	*httptest.Server
	mu              sync.Mutex
	upgrades, posts int
	creates         int
	frames          []Create
	connections     []*websocket.Conn
	Compression     bool
	Handshake       func(int, http.Header) int
	Post            func(http.ResponseWriter, *http.Request)
	Reply           func(*websocket.Conn, int) bool
}

type Create struct {
	Connection int
	Header     http.Header
	Body       map[string]any
}

func NewResponses(test testing.TB, reply func(*websocket.Conn, int) bool) *Responses {
	server := &Responses{Reply: reply}
	server.Server = httptest.NewServer(server)
	test.Cleanup(func() { server.Close(); server.Disconnect() })
	return server
}

func (server *Responses) Disconnect() {
	server.mu.Lock()
	defer server.mu.Unlock()
	for _, conn := range server.connections {
		conn.Close()
	}
}

func (server *Responses) Ping() error {
	server.mu.Lock()
	defer server.mu.Unlock()
	return server.connections[len(server.connections)-1].WriteControl(websocket.PingMessage, []byte("probe"), time.Now().Add(time.Second))
}

func (server *Responses) Counts() [3]int {
	server.mu.Lock()
	defer server.mu.Unlock()
	return [3]int{server.upgrades, server.creates, server.posts}
}

func (server *Responses) TakeFrames() []Create {
	server.mu.Lock()
	defer server.mu.Unlock()
	frames := server.frames
	server.frames = nil
	return frames
}

func (server *Responses) Frames() []Create {
	server.mu.Lock()
	defer server.mu.Unlock()
	return append([]Create(nil), server.frames...)
}

func (server *Responses) FailFallback(kind string) {
	server.Handshake = func(int, http.Header) int { return http.StatusUpgradeRequired }
	server.Post = func(writer http.ResponseWriter, req *http.Request) {
		switch kind {
		case "redirect":
			if req.URL.Path != "/redirected" {
				http.Redirect(writer, req, "/redirected", http.StatusTemporaryRedirect)
				return
			}
			writer.WriteHeader(http.StatusServiceUnavailable)
		case "truncated":
			writer.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(writer, `data: {"type":"response.output_text.delta","delta":"partial"}`+"\n\n")
		case "empty-result":
			writer.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(writer, `data: {"type":"response.completed","response":{"status":"completed","output":[]}}`+"\n\n")
		default:
			writer.WriteHeader(http.StatusServiceUnavailable)
		}
	}
}

func (server *Responses) ServeHTTP(writer http.ResponseWriter, req *http.Request) {
	server.mu.Lock()
	if req.Method == http.MethodPost {
		server.posts++
		server.mu.Unlock()
		if server.Post != nil {
			server.Post(writer, req)
			return
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(writer, "data: %s\n\n", Completed(0))
		return
	}
	server.upgrades++
	number := server.upgrades
	server.mu.Unlock()
	headers := http.Header{"X-Codex-Turn-State": {"fixture"}}
	if server.Handshake != nil {
		if status := server.Handshake(number, headers); status != 0 {
			for key, values := range headers {
				writer.Header()[key] = values
			}
			writer.WriteHeader(status)
			return
		}
	}
	upgrader := websocket.Upgrader{EnableCompression: server.Compression}
	conn, err := upgrader.Upgrade(writer, req, headers)
	if err != nil {
		return
	}
	defer conn.Close()
	server.mu.Lock()
	server.connections = append(server.connections, conn)
	server.mu.Unlock()
	for {
		var frame map[string]any
		if conn.ReadJSON(&frame) != nil || frame["type"] != "response.create" {
			return
		}
		server.mu.Lock()
		server.frames = append(server.frames, Create{number, req.Header, frame})
		server.creates++
		index := server.creates
		server.mu.Unlock()
		if server.Reply != nil {
			if !server.Reply(conn, index) {
				return
			}
		} else if conn.WriteMessage(websocket.TextMessage, Completed(index)) != nil {
			return
		}
	}
}

func Completed(index int) []byte {
	return []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":"response_%d","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}}`, index))
}

func Fault(kind string) func(*websocket.Conn, int) bool {
	return func(conn *websocket.Conn, index int) bool {
		if kind == "empty" {
			return false
		}
		if kind == "malformed" {
			conn.WriteJSON(json.RawMessage(`{"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","name":"read_logs","call_id":"test","arguments":"{"}]}}`))
			return true
		}
		if kind == "rejected" {
			conn.WriteJSON(json.RawMessage(`{"type":"response.completed","response":{"status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}}`))
			return true
		}
		conn.WriteJSON(json.RawMessage(`{"type":"response.created","response":{"id":"fixture"}}`))
		switch kind {
		case "text":
			conn.WriteJSON(json.RawMessage(`{"type":"response.output_text.delta","delta":"sample"}`))
		case "tool":
			conn.WriteJSON(json.RawMessage(`{"type":"response.output_item.added","item":{"type":"function_call","name":"probe","call_id":"test"}}`))
		}
		return false
	}
}

type Clock struct{ Now time.Time }

func ToolThenText(conn *websocket.Conn, index int) bool {
	if index == 1 {
		return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"first","status":"completed","output":[{"type":"function_call","call_id":"call_a","name":"read_logs","arguments":"{}"}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}}`)) == nil
	}
	return conn.WriteMessage(websocket.TextMessage, Completed(index)) == nil
}

func History(step int) []types.Message {
	messages := []types.Message{{Role: "user", Content: "check"}, {Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call_a", Name: "read_logs", Args: map[string]any{}}}}, *types.NewToolMessage("call_a", "ok"), {Role: "assistant", Content: "ok"}, {Role: "user", Content: "next"}}
	return messages[:1+2*min(step, 2)]
}

func (server *Responses) CheckFull(test testing.TB) {
	server.CheckReuse(test, false)
}

func (server *Responses) CheckReuse(test testing.TB, incremental bool) {
	test.Helper()
	require.Equal(test, [3]int{1, 3, 0}, server.Counts())
	for step, frame := range server.Frames() {
		require.Equal(test, 1, frame.Connection)
		require.Empty(test, frame.Header.Get("X-Codex-Turn-State"))
		input := frame.Body["input"].([]any)
		if incremental && step > 0 {
			require.Equal(test, []string{"", "first", "response_2"}[step], frame.Body["previous_response_id"])
			require.Len(test, input, 1)
			item := input[0].(map[string]any)
			if step == 1 {
				require.Equal(test, "function_call_output", item["type"])
				require.Equal(test, "call_a", item["call_id"])
				require.Equal(test, "ok", item["output"])
			} else {
				require.Equal(test, "user", item["role"])
				require.Equal(test, "next", item["content"].([]any)[0].(map[string]any)["text"])
			}
		} else {
			require.NotContains(test, frame.Body, "previous_response_id")
			require.Len(test, input, 1+step*2)
		}
		if !incremental && step > 0 {
			require.Equal(test, "function_call", input[1].(map[string]any)["type"])
			require.Equal(test, "function_call_output", input[2].(map[string]any)["type"])
		}
		client := frame.Body["client_metadata"].(map[string]any)
		if step < 2 {
			require.Equal(test, "turn-a", client["turn_id"])
			require.NotEmpty(test, client["x-codex-turn-state"])
		} else {
			require.Equal(test, "turn-b", client["turn_id"])
			require.NotContains(test, client, "x-codex-turn-state")
		}
	}
}

type FaultConn struct {
	net.Conn
	Mode     string
	upgraded bool
}

func (conn *FaultConn) Write(data []byte) (int, error) {
	if !conn.upgraded {
		conn.upgraded = true
		return conn.Conn.Write(data)
	}
	size := len(data)
	switch conn.Mode {
	case "partial":
		size /= 2
	case "unwritten":
		size = 0
	}
	written, _ := conn.Conn.Write(data[:size])
	return written, net.ErrClosed
}
