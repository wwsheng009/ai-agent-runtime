package llm

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type recordingWebSocketConn struct {
	net.Conn
	wire *bytes.Buffer
}

func TestResponsesPingInsideFragmentedCompletion(test *testing.T) {
	pong := make(chan string, 1)
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		if index != 1 {
			return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
		}
		conn.SetPongHandler(func(payload string) error {
			pong <- payload
			return nil
		})
		payload := bytes.Replace(llmtest.Completed(index), []byte(`"ok"`), []byte(`"汉字"`), 1)
		split := bytes.Index(payload, []byte("汉")) + 1
		var wire bytes.Buffer
		fragment := func(opcode byte, data []byte) {
			wire.WriteByte(opcode)
			wire.WriteByte(byte(len(data)))
			wire.Write(data)
		}
		fragment(0x01, payload[:100])
		fragment(0x00, payload[100:split])
		fragment(0x89, []byte("mid-frame"))
		fragment(0x80, payload[split:])
		_, err := wire.WriteTo(conn.UnderlyingConn())
		return err == nil
	})
	runtime := responsesRuntime(test, server, "direct-aggregate", incrementalConfig())
	ctx, cancel := context.WithTimeout(test.Context(), 5*time.Second)
	defer cancel()
	request := continuationRequest(0)
	response, err := runtime.Call(ctx, request)
	require.NoError(test, err)
	require.Equal(test, "汉字", response.Content)
	select {
	case payload := <-pong:
		require.Equal(test, "mid-frame", payload)
	case <-ctx.Done():
		test.Fatal("missing Pong during fragmented response")
	}
	request.Messages = append(request.Messages, types.Message{Role: "assistant", Content: response.Content}, types.Message{Role: "user", Content: "next"})
	require.NoError(test, runSample(ctx, runtime, "direct-aggregate", request))
	require.Equal(test, [3]int{1, 2, 0}, server.Counts())
	require.Equal(test, "response_1", server.Frames()[1].Body["previous_response_id"])
	require.Len(test, server.Frames()[1].Body["input"], 1)
}

func TestResponsesLocalReadLimit(test *testing.T) {
	server := llmtest.NewResponses(test, func(conn *websocket.Conn, index int) bool {
		writer, err := conn.NextWriter(websocket.TextMessage)
		if err != nil {
			return false
		}
		block := bytes.Repeat([]byte(" "), 64<<10)
		for range maxCodexFrameBytes / len(block) {
			if _, err := writer.Write(block); err != nil {
				return false
			}
		}
		_, err = writer.Write(llmtest.Completed(index))
		return err == nil && writer.Close() == nil
	})
	server.Compression = true
	config := fullResponsesConfig()
	config.Websocket.Compression = &server.Compression
	runtime := responsesRuntime(test, server, "direct-aggregate", config)
	err := sampleResponses(test.Context(), runtime, "direct-aggregate", "turn")
	require.True(test, ReplayBlocked(err), "%v", err)
	require.Equal(test, [3]int{1, 1, 0}, server.Counts())
	require.Zero(test, runtime.Responses.ActiveConnections())
}

func (conn *recordingWebSocketConn) Write(data []byte) (int, error) {
	written, err := conn.Conn.Write(data)
	conn.wire.Write(data[:written])
	return written, err
}

func checkClientFragments(test *testing.T, wire []byte, compressed bool, expected string) int {
	test.Helper()
	frames := bytes.NewReader(wire)
	var message bytes.Buffer
	count := 0
	for frames.Len() > 0 {
		flags, err := frames.ReadByte()
		require.NoError(test, err)
		var opcode byte
		if count == 0 {
			opcode = websocket.TextMessage
			if compressed {
				opcode |= 0x40
			}
		}
		require.Equal(test, opcode, flags&0x7f)
		header, err := frames.ReadByte()
		require.NoError(test, err)
		require.NotZero(test, header&0x80)
		length := uint64(header & 0x7f)
		switch length {
		case 126:
			var short uint16
			require.NoError(test, binary.Read(frames, binary.BigEndian, &short))
			length = uint64(short)
		case 127:
			require.NoError(test, binary.Read(frames, binary.BigEndian, &length))
		}
		require.LessOrEqual(test, length, uint64(1<<20))
		var mask [4]byte
		_, err = io.ReadFull(frames, mask[:])
		require.NoError(test, err)
		payload := make([]byte, length)
		_, err = io.ReadFull(frames, payload)
		require.NoError(test, err)
		for index := range payload {
			payload[index] ^= mask[index%4]
		}
		message.Write(payload)
		require.Equal(test, frames.Len() == 0, flags&0x80 != 0)
		count++
	}
	data := message.Bytes()
	if compressed {
		message.Write([]byte{0, 0, 255, 255, 1, 0, 0, 255, 255})
		reader := flate.NewReader(&message)
		defer reader.Close()
		var err error
		data, err = io.ReadAll(io.LimitReader(reader, int64(len(expected)+1)))
		require.NoError(test, err)
	}
	require.True(test, string(data) == expected, "reassembled create differs from the serialized request")
	return count
}

func TestResponsesMessageBoundary(test *testing.T) {
	const size = 1 << 20
	const prefix = `{"type":"response.create","input":"`
	for _, mode := range []string{"smaller", "equal", "larger", "compression", "declined", "compressed-fragments"} {
		test.Run(mode, func(test *testing.T) {
			input := strings.Repeat("a", size-len(prefix)-1) + "汉字"
			if mode == "compressed-fragments" {
				noise := make([]byte, size+size/4)
				_, err := rand.NewChaCha8([32]byte{}).Read(noise)
				require.NoError(test, err)
				input = base64.StdEncoding.EncodeToString(noise) + "汉字"
			}
			body := []byte(`{"input":"` + input + `"}`)
			expected := prefix + input + `"}`
			length := len(expected)
			server := llmtest.NewResponses(test, nil)
			server.Compression = mode == "compression" || mode == "compressed-fragments"
			limit := length
			switch mode {
			case "smaller":
				limit++
			case "larger":
				limit--
			}
			server.Handshake = func(index int, header http.Header) int {
				header.Set("X-Codex-Websocket-Max-Message-Bytes", fmt.Sprint(limit))
				return 0
			}
			fallback := make(chan bool, 1)
			server.Post = func(writer http.ResponseWriter, req *http.Request) {
				data, err := io.ReadAll(req.Body)
				fallback <- err == nil && bytes.Equal(body, data)
				writer.WriteHeader(http.StatusOK)
			}
			var wire bytes.Buffer
			ctx, cancel := context.WithTimeout(test.Context(), 5*time.Second)
			defer cancel()
			ctx = context.WithValue(ctx, codexDialKey{}, func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, err := new(net.Dialer).DialContext(ctx, network, address)
				return &recordingWebSocketConn{Conn: conn, wire: &wire}, err
			})
			ctx = withStandaloneCodexSample(ctx, SessionContext{}, newRuntimeRetryPolicy(1, 0, RetryTuning{}, nil))
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, bytes.NewReader(body))
			require.NoError(test, err)
			config := fullResponsesConfig()
			compress := server.Compression || mode == "declined"
			config.Websocket.Compression = &compress
			provider := &ProviderWrapper{config: &ProviderConfig{Type: "codex", Codex: config}}
			response, err := provider.doStreamingRequest(server.Client(), req, body, "model")
			require.NoError(test, err)
			defer AbortCodexResponse(response)
			defer response.Body.Close()
			_, err = io.Copy(io.Discard, response.Body)
			require.NoError(test, err)
			_, frames, found := bytes.Cut(wire.Bytes(), []byte("\r\n\r\n"))
			require.True(test, found)
			if mode == "larger" {
				require.Equal(test, [3]int{1, 0, 1}, server.Counts())
				require.True(test, <-fallback)
				require.Empty(test, frames)
				return
			}
			require.Equal(test, [3]int{1, 1, 0}, server.Counts())
			require.True(test, server.Frames()[0].Body["input"] == input)
			require.NotEmpty(test, frames)
			count := checkClientFragments(test, frames, server.Compression, expected)
			if mode == "compressed-fragments" {
				require.Equal(test, 2, count)
				return
			}
			if server.Compression {
				require.Equal(test, 1, count)
				require.Equal(test, byte(0xc1), frames[0])
				require.Less(test, len(frames), size)
				return
			}
			require.Len(test, frames, 14+length+6)
			require.Equal(test, byte(0x01), frames[0])
			require.Equal(test, byte(0xff), frames[1])
			require.Equal(test, uint64(size), binary.BigEndian.Uint64(frames[2:10]))
			require.Equal(test, byte(0x80), frames[14+size])
		})
	}
}
