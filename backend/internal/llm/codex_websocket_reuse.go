package llm

import (
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	maxCodexFrameBytes = 32 << 20
	// Match the reference Responses event channel's burst capacity, but
	// keep a separate byte budget and bound how long the socket stops reading.
	maxCodexQueueEvents = 1600
	maxCodexQueueWait   = 5 * time.Second
)

type codexSharedConnection struct {
	conn       *websocket.Conn
	host       *CodexResponsesTransport
	snapshot   *CodexContinuationSnapshot
	generation uint64
	limit      string
	mu         sync.Mutex
	current    *codexInbox
	done       chan struct{}
	readerDone chan struct{}
	readErr    error
	retireOnce sync.Once
	release    func()
	previousID string
}

type codexInbox struct {
	events  chan []byte
	bytes   atomic.Int64
	reader  *io.PipeReader
	writer  *io.PipeWriter
	space   chan struct{}
	maxWait time.Duration
	// Guarded by shared.mu. A pending frame still belongs to this response.
	waiting  bool
	pressure *TransportQueueStats
}

func newCodexConnection(conn *websocket.Conn, header http.Header, release func(), host *CodexResponsesTransport, generation uint64) *codexSharedConnection {
	shared := &codexSharedConnection{conn: conn, host: host, generation: generation, limit: header.Get("X-Codex-Websocket-Max-Message-Bytes"), release: release, done: make(chan struct{}), readerDone: make(chan struct{})}
	go shared.readLoop()
	return shared
}

func (shared *codexSharedConnection) retire() {
	if shared == nil {
		return
	}
	shared.retireOnce.Do(func() {
		close(shared.done)
		if shared.host != nil {
			shared.host.mu.Lock()
			shared.replaceSnapshotLocked(nil)
			shared.host.mu.Unlock()
		}
		shared.conn.Close()
		if shared.release != nil {
			shared.release()
		}
	})
}

func (shared *codexSharedConnection) closed() bool {
	if shared == nil {
		return true
	}
	select {
	case <-shared.done:
		return true
	default:
		return false
	}
}

func (shared *codexSharedConnection) attach(idle time.Duration) *codexInbox {
	shared.mu.Lock()
	defer shared.mu.Unlock()
	if shared.current != nil || shared.closed() {
		return nil
	}
	reader, writer := io.Pipe()
	shared.current = &codexInbox{
		events: make(chan []byte, maxCodexQueueEvents), reader: reader, writer: writer,
		space: make(chan struct{}, 1), maxWait: min(idle, maxCodexQueueWait),
	}
	return shared.current
}

func (shared *codexSharedConnection) detach(id string) bool {
	shared.mu.Lock()
	defer shared.mu.Unlock()
	clean := shared.current != nil && !shared.current.waiting && len(shared.current.events) == 0 && !shared.closed()
	if shared.current != nil {
		shared.current.signalSpace()
		shared.current.events = nil
		shared.current.bytes.Store(0)
	}
	shared.current = nil
	shared.previousID = id
	return clean
}

func (shared *codexSharedConnection) setReadErr(err error) {
	shared.mu.Lock()
	shared.readErr = err
	shared.mu.Unlock()
}

func (shared *codexSharedConnection) readError() error {
	shared.mu.Lock()
	defer shared.mu.Unlock()
	return shared.readErr
}

// Expose a fixed reason on the next attempt, never the peer close text.
func (shared *codexSharedConnection) closedReason() string {
	err := shared.readError()
	var closeErr *websocket.CloseError
	switch {
	case errors.As(err, &closeErr):
		if closeErr.Code == websocket.CloseAbnormalClosure {
			return "unexpected_eof"
		}
		return "peer_closed"
	case errors.Is(err, errCodexUnownedEvent):
		return "unowned_event"
	case err != nil && !errors.Is(err, net.ErrClosed):
		return "read_error"
	default:
		return "not_reusable"
	}
}

var errCodexUnownedEvent = errors.New("unowned websocket event")
var errCodexQueueOverflow = errors.New("websocket queue overflow")

func (shared *codexSharedConnection) previousResponseID() string {
	shared.mu.Lock()
	defer shared.mu.Unlock()
	return shared.previousID
}

func (shared *codexSharedConnection) clearPreviousID() {
	shared.mu.Lock()
	shared.previousID = ""
	shared.mu.Unlock()
}

func (shared *codexSharedConnection) readLoop() {
	defer close(shared.readerDone)
	defer shared.retire()
	for {
		kind, reader, err := shared.conn.NextReader()
		if err != nil {
			shared.setReadErr(err)
			return
		}
		if kind != websocket.TextMessage {
			shared.setReadErr(errors.New("non-text websocket event"))
			return
		}
		payload, err := io.ReadAll(io.LimitReader(reader, maxCodexFrameBytes+1))
		if err != nil || len(payload) > maxCodexFrameBytes {
			shared.setReadErr(errors.New("invalid websocket event size"))
			return
		}
		if !shared.enqueue(payload) {
			return
		}
	}
}

// readLoop is the only producer. Under shared.mu, detach cannot replace the
// channel and the consumer can only make more room. Charge only accepted data.
func (inbox *codexInbox) tryEnqueue(payload []byte) string {
	if inbox.bytes.Load()+int64(len(payload)) > maxCodexFrameBytes {
		return "bytes"
	}
	if len(inbox.events) == cap(inbox.events) {
		return "events"
	}
	inbox.bytes.Add(int64(len(payload)))
	inbox.events <- payload
	return ""
}

func (shared *codexSharedConnection) enqueue(payload []byte) bool {
	shared.mu.Lock()
	defer shared.mu.Unlock()
	inbox := shared.current
	if inbox == nil {
		shared.readErr = errCodexUnownedEvent
		return false
	}
	limit := inbox.tryEnqueue(payload)
	if limit == "" {
		return true
	}

	// Wait for the pipe consumer without holding the connection lock. Use
	// one deadline for this frame, even if several reads must free bytes.
	start := time.Now()
	timer := time.NewTimer(inbox.maxWait)
	defer timer.Stop()
	inbox.waiting = true
	defer func() { inbox.waiting = false }()
	pressure := TransportQueueStats{
		Limit: limit, Depth: len(inbox.events), Bytes: inbox.bytes.Load(), PendingBytes: len(payload),
	}
	for {
		shared.mu.Unlock()
		expired := false
		select {
		case <-inbox.space:
		case <-shared.done:
		case <-timer.C:
			expired = true
		}
		shared.mu.Lock()
		if shared.current != inbox || shared.closed() {
			return false
		}
		// Check once more even on timeout: scheduling may have delayed both
		// goroutines and the consumer may already have freed enough space.
		limit = inbox.tryEnqueue(payload)
		if limit == "" {
			pressure.WaitMS = time.Since(start).Milliseconds()
			if inbox.pressure == nil || pressure.WaitMS > inbox.pressure.WaitMS {
				inbox.pressure = &pressure
			}
			return true
		}
		if expired {
			inbox.pressure = &TransportQueueStats{
				Limit: limit, Depth: len(inbox.events), Bytes: inbox.bytes.Load(),
				PendingBytes: len(payload), WaitMS: time.Since(start).Milliseconds(),
			}
			shared.readErr = errCodexQueueOverflow
			// Interrupt a pump blocked in PipeWriter.Write, including cases
			// where the application has stopped reading the response entirely.
			inbox.writer.CloseWithError(errCodexQueueOverflow)
			return false
		}
	}
}

func (shared *codexSharedConnection) queueStats(inbox *codexInbox) *TransportQueueStats {
	shared.mu.Lock()
	defer shared.mu.Unlock()
	return inbox.pressure
}

func (inbox *codexInbox) consume(payload []byte) []byte {
	inbox.bytes.Add(-int64(len(payload)))
	inbox.signalSpace()
	return payload
}

func (inbox *codexInbox) signalSpace() {
	select {
	case inbox.space <- struct{}{}:
	default:
	}
}
