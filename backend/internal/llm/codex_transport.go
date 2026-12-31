package llm

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
)

type CodexResponsesTransport struct {
	mu            sync.Mutex
	threads       map[string]*codexThread
	closed        bool
	used          int
	snapshotBytes int
	idleSeq       uint64
	changed       chan struct{}
	now           func() time.Time
	capacity      int
	ttl           time.Duration
	revisions     map[string]uint64
}

type codexThread struct {
	ctx            context.Context
	cancel         context.CancelFunc
	gate           chan struct{}
	waiting        int
	active, stale  bool
	business       bool
	retireSeq      uint64
	startupTried   bool
	nextDialReason string             // under host.mu, consumed on the next dial
	startupCancel  context.CancelFunc // guarded by host.mu, only during speculative startup
	current        RouteIdentity
	conn           *codexSharedConnection
	generation     uint64
	idleSeq        uint64
	timer          *time.Timer
	policies       map[RouteIdentity]codexFallback
}

type RouteIdentity struct {
	provider    string
	fingerprint [sha256.Size]byte
}

type codexFallback struct {
	sessionHTTP       bool
	until, retryAfter time.Time
}

type codexSampleKey struct{}
type codexSample struct {
	host       *CodexResponsesTransport
	session    SessionContext
	policy     retryPolicy
	httpOnly   bool
	httpIdle   time.Duration
	attempts   int
	reselected bool
	started    time.Time
	pending    *AttemptOutcome
	recovery   adapter.CodexRecovery
	route      RouteIdentity
	limit      int
}

func (host *CodexResponsesTransport) sample(ctx context.Context, session SessionContext, policy retryPolicy) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Value(codexTurnContextKey{}) == nil && session.HasBusinessTurn() {
		ctx = new(CodexTurnState).WithContext(ctx)
	}
	return context.WithValue(ctx, codexSampleKey{}, &codexSample{host: host, session: session, policy: policy, started: time.Now()})
}

func (host *CodexResponsesTransport) ChatContext(ctx context.Context, session SessionContext, disableRetries bool) context.Context {
	return host.ChatContextWithLimit(ctx, session, disableRetries, 0)
}

// ChatContextWithLimit shares one elapsed-time limit across both transports.
func (host *CodexResponsesTransport) ChatContextWithLimit(ctx context.Context, session SessionContext, disableRetries bool, maxElapsed time.Duration) context.Context {
	retries := codexMaxWebSocketAttempts // Five WS retries and one HTTP fallback.
	if disableRetries {
		retries = 0
	}
	return host.sample(ctx, session, newRuntimeRetryPolicy(retries, 0, RetryTuning{MaxElapsedTime: maxElapsed}, nil))
}

func (host *CodexResponsesTransport) clock() time.Time {
	if host.now != nil {
		return host.now()
	}
	return time.Now()
}

func (host *CodexResponsesTransport) ActiveConnections() int {
	host.mu.Lock()
	defer host.mu.Unlock()
	return host.used
}

func (host *CodexResponsesTransport) revision(provider string) uint64 {
	host.mu.Lock()
	defer host.mu.Unlock()
	return host.revisions[provider]
}

func (route codexWebSocketRoute) identity(req *http.Request, proxy *agentconfig.ProxyConfig, session SessionContext) RouteIdentity {
	headers := req.Header.Clone()
	for _, key := range []string{codexTurnHeader, "X-Codex-Turn-Metadata", "X-Client-Request-Id", "Traceparent", "Tracestate", "Content-Length"} {
		headers.Del(key)
	}
	var network http.RoundTripper
	if route.client != nil {
		network = route.client.Transport
	}
	data, _ := json.Marshal([]any{route.source, route.endpoint, route.keyID, headers, session.RootID, session.ParentThreadID, proxy, fmt.Sprintf("%p", network), route.config})
	if session.CompactStrategy != "" {
		data = fmt.Appendf(data, ":window:%d", session.Epoch)
	}
	return RouteIdentity{route.provider, sha256.Sum256(data)}
}

type codexLease struct {
	host   *CodexResponsesTransport
	thread *codexThread
	key    RouteIdentity
	queued time.Duration
	once   sync.Once
}

func (lease *codexLease) currentLocked() bool {
	thread := lease.thread
	return !lease.host.closed && !thread.stale && thread.ctx.Err() == nil && thread.current == lease.key
}

func (lease *codexLease) beginWrite(ctx context.Context, shared *codexSharedConnection, prewarm bool) error {
	if lease == nil {
		return nil
	}
	lease.host.mu.Lock()
	defer lease.host.mu.Unlock()
	if !lease.currentLocked() || lease.thread.conn != shared {
		return localFailure(ctx, "route_expired")
	}
	// Decide under the same lock as acquire: a turn that queued before
	// the speculative write gets the upgraded socket without a warm frame.
	if prewarm && lease.thread.startupCancel != nil && lease.thread.waiting > 0 {
		return errCodexStartupYield
	}
	lease.thread.business = !prewarm
	return nil
}

func (host *CodexResponsesTransport) markStaleLocked(thread *codexThread) *codexSharedConnection {
	thread.stale = true
	if thread.startupCancel != nil {
		thread.startupCancel()
	}
	if thread.business {
		return nil
	}
	if thread.timer != nil {
		thread.timer.Stop()
	}
	conn := thread.conn
	thread.conn = nil
	if thread.active && conn == nil {
		host.notifyLocked()
	}
	return conn
}

func RetireCodexSocket(ctx context.Context) {
	sample, _ := ctx.Value(codexSampleKey{}).(*codexSample)
	if sample == nil || sample.host == nil {
		return
	}
	host := sample.host
	host.mu.Lock()
	var conn *codexSharedConnection
	if thread := host.threads[sample.session.ThreadID]; thread != nil {
		thread.retireSeq++
		conn = host.markStaleLocked(thread)
	}
	host.mu.Unlock()
	conn.retire()
}

func localFailure(ctx context.Context, code string) error {
	return (AttemptOutcome{Stage: "queue", Safety: ReplayTerminal}).failure(ctx, code, ctx.Err())
}

func (host *CodexResponsesTransport) newThreadLocked(id string) *codexThread {
	if host.threads == nil {
		host.threads = make(map[string]*codexThread)
		host.changed = make(chan struct{})
	}
	lifetime, cancel := context.WithCancel(context.Background())
	thread := &codexThread{ctx: lifetime, cancel: cancel, gate: make(chan struct{}, 1), policies: make(map[RouteIdentity]codexFallback)}
	host.threads[id] = thread
	return thread
}

func (host *CodexResponsesTransport) acquire(ctx context.Context, id string, key RouteIdentity) (*codexLease, error) {
	started := time.Now()
	host.mu.Lock()
	if host.closed {
		host.mu.Unlock()
		return nil, localFailure(ctx, "host_closed")
	}
	thread := host.threads[id]
	if thread == nil {
		thread = host.newThreadLocked(id)
	}
	if thread.waiting >= 8 {
		host.mu.Unlock()
		return nil, localFailure(ctx, "queue_full")
	}
	revision, retireSeq := host.revisions[key.provider], thread.retireSeq
	if cancel := thread.startupCancel; cancel != nil {
		// Give a nearly complete handshake or empty response a short grace
		// period. A slow relay must not consume the first turn's deadline.
		grace := 100 * time.Millisecond
		if deadline, ok := ctx.Deadline(); ok {
			grace = min(grace, time.Until(deadline)/4)
		}
		timer := time.AfterFunc(grace, cancel)
		defer timer.Stop()
	}
	thread.waiting++
	host.mu.Unlock()
	locked := false
	select {
	case thread.gate <- struct{}{}:
		locked = true
	case <-ctx.Done():
	case <-thread.ctx.Done():
	}
	host.mu.Lock()
	thread.waiting--
	if !locked || ctx.Err() != nil || thread.ctx.Err() != nil || host.closed || revision != host.revisions[key.provider] || retireSeq != thread.retireSeq {
		if locked {
			<-thread.gate
		}
		host.mu.Unlock()
		return nil, localFailure(ctx, "queue_cancelled")
	}
	thread.active = true
	if thread.timer != nil {
		thread.timer.Stop()
	}
	var retire *codexSharedConnection
	if thread.current != key || thread.stale {
		if thread.stale {
			thread.nextDialReason = "route_retired"
		} else if thread.generation != 0 {
			thread.nextDialReason = "route_changed"
		}
		retire, thread.conn = thread.conn, nil
	}
	thread.current, thread.stale = key, false
	host.mu.Unlock()
	retire.retire()
	return &codexLease{host: host, thread: thread, key: key, queued: time.Since(started)}, nil
}

func (host *CodexResponsesTransport) notifyLocked() {
	if host.changed != nil {
		close(host.changed)
	}
	host.changed = make(chan struct{})
}

func (host *CodexResponsesTransport) reserve(ctx context.Context, thread *codexThread) error {
	for {
		host.mu.Lock()
		if host.closed || ctx.Err() != nil || thread.ctx.Err() != nil {
			host.mu.Unlock()
			return localFailure(ctx, "host_closed")
		}
		if thread.stale {
			host.mu.Unlock()
			return localFailure(ctx, "route_expired")
		}
		if host.used < host.capacityLimit() {
			host.used++
			host.mu.Unlock()
			return nil
		}
		if thread.startupCancel != nil {
			host.mu.Unlock()
			return localFailure(ctx, "capacity_full")
		}
		var oldest *codexThread
		for _, candidate := range host.threads {
			if !candidate.active && !candidate.conn.closed() && (oldest == nil || candidate.idleSeq < oldest.idleSeq) {
				oldest = candidate
			}
		}
		if oldest != nil {
			conn := oldest.conn
			oldest.conn = nil
			oldest.nextDialReason = "capacity_evicted"
			oldest.timer.Stop()
			host.mu.Unlock()
			conn.retire()
			continue
		}
		changed := host.changed
		host.mu.Unlock()
		select {
		case <-ctx.Done():
			return localFailure(ctx, "capacity_timeout")
		case <-thread.ctx.Done():
			return localFailure(ctx, "thread_closed")
		case <-changed:
		}
	}
}

func (host *CodexResponsesTransport) release() {
	host.mu.Lock()
	host.used--
	host.notifyLocked()
	host.mu.Unlock()
}

func (route codexWebSocketRoute) borrow(ctx context.Context, headers http.Header, proxy *agentconfig.ProxyConfig, timeout time.Duration) (*codexSharedConnection, int, error) {
	var release func()
	route.dialReason = "single_use"
	if lease := route.lease; lease != nil {
		host, thread := lease.host, lease.thread
		host.mu.Lock()
		if !lease.currentLocked() {
			host.mu.Unlock()
			return nil, 0, localFailure(ctx, "route_expired")
		}
		thread.business = false
		shared := thread.conn
		route.dialReason, thread.nextDialReason = thread.nextDialReason, ""
		if !route.reuse || shared.closed() {
			thread.conn = nil
		}
		host.mu.Unlock()
		if route.reuse && !shared.closed() {
			route.reportTransport(ctx, "reused", HTTPDebugEvent{})
			return shared, 0, nil
		}
		switch {
		case !route.reuse:
			route.dialReason = "single_use"
		case shared != nil:
			route.dialReason = shared.closedReason()
		case route.dialReason == "":
			route.dialReason = "initial"
		}
		shared.retire()
		wait, cancel := context.WithTimeout(ctx, 15*time.Second-lease.queued)
		queueStart := time.Now()
		err := host.reserve(wait, thread)
		lease.queued += time.Since(queueStart)
		cancel()
		if err != nil {
			return nil, 0, err
		}
		release = host.release
	}
	dialCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if route.lease != nil {
		stop := context.AfterFunc(route.lease.thread.ctx, cancel)
		defer stop()
	}
	conn, response, err := route.dial(dialCtx, headers, proxy, timeout)
	if lease := route.lease; lease != nil {
		lease.host.mu.Lock()
		if !lease.currentLocked() || ctx.Err() != nil {
			lease.host.mu.Unlock()
			if conn != nil {
				conn.Close()
			}
			release()
			return nil, 0, localFailure(ctx, "route_expired")
		}
		if err == nil {
			lease.thread.generation++
			shared := newCodexConnection(conn, response.Header, release, lease.host, lease.thread.generation)
			lease.thread.conn = shared
			lease.host.mu.Unlock()
			return shared, response.StatusCode, nil
		}
		lease.host.mu.Unlock()
		release()
	}
	if err != nil {
		return nil, 0, err
	}
	return newCodexConnection(conn, response.Header, nil, nil, 0), response.StatusCode, nil
}

func (lease *codexLease) finish(healthy bool) bool {
	if lease == nil {
		return true
	}
	current := false
	lease.once.Do(func() {
		host, thread := lease.host, lease.thread
		host.mu.Lock()
		current = lease.currentLocked()
		thread.startupCancel = nil
		thread.active, thread.business = false, false
		conn := thread.conn
		keep := healthy && current && !conn.closed()
		if keep {
			ttl := host.ttl
			if ttl <= 0 {
				ttl = 15 * time.Minute
			}
			// Two returns can share a clock tick. Order them under the lock
			// and fence any expiry callback left over from an earlier lease.
			host.idleSeq++
			thread.idleSeq = host.idleSeq
			seq, since := thread.idleSeq, host.clock()
			thread.timer = time.AfterFunc(ttl, func() {
				host.mu.Lock()
				expire := !thread.active && thread.conn == conn && thread.idleSeq == seq && host.clock().Sub(since) >= ttl
				if expire {
					thread.conn = nil
					thread.nextDialReason = "idle_timeout"
				}
				host.mu.Unlock()
				if expire {
					conn.retire()
				}
			})
		} else {
			thread.conn = nil
			if conn != nil {
				thread.nextDialReason = conn.closedReason()
			}
		}
		host.notifyLocked()
		host.mu.Unlock()
		if !keep {
			conn.retire()
		}
		<-thread.gate
	})
	return current
}

func (host *CodexResponsesTransport) invalidate(provider string) {
	var retired []*codexSharedConnection
	host.mu.Lock()
	if host.revisions == nil {
		host.revisions = make(map[string]uint64)
	}
	host.revisions[provider]++
	for _, thread := range host.threads {
		for key := range thread.policies {
			if key.provider == provider {
				delete(thread.policies, key)
			}
		}
		if thread.current.provider != provider {
			continue
		}
		if conn := host.markStaleLocked(thread); conn != nil {
			retired = append(retired, conn)
		}
	}
	host.mu.Unlock()
	for _, conn := range retired {
		conn.retire()
	}
}

func (host *CodexResponsesTransport) CloseThread(id string) {
	host.mu.Lock()
	thread := host.threads[id]
	if thread == nil {
		host.mu.Unlock()
		return
	}
	delete(host.threads, id)
	thread.cancel()
	if thread.timer != nil {
		thread.timer.Stop()
	}
	conn := thread.conn
	host.mu.Unlock()
	conn.retire()
}

func (host *CodexResponsesTransport) Close() {
	host.mu.Lock()
	host.closed = true
	ids := make([]string, 0, len(host.threads))
	for id := range host.threads {
		ids = append(ids, id)
	}
	host.mu.Unlock()
	for _, id := range ids {
		host.CloseThread(id)
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		host.mu.Lock()
		used, changed := host.used, host.changed
		host.mu.Unlock()
		if used == 0 {
			return
		}
		select {
		case <-changed:
		case <-timer.C:
			return
		}
	}
}
