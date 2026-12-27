package chat

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// SessionActorFactory creates a new session actor.
type SessionActorFactory func(sessionID string) (*SessionActor, error)

type SessionHubOptions struct {
	MaxActors     int
	IdleTTL       time.Duration
	SweepInterval time.Duration
}

func DefaultSessionHubOptions() SessionHubOptions {
	return SessionHubOptions{
		MaxActors:     32,
		IdleTTL:       15 * time.Minute,
		SweepInterval: time.Minute,
	}
}

// SessionHub keeps a registry of active session actors.
type SessionHub struct {
	mu         sync.RWMutex
	actors     map[string]*SessionActor
	lastAccess map[string]time.Time
	factory    SessionActorFactory
	options    SessionHubOptions
	stopSweep  chan struct{}
	stopOnce   sync.Once
}

// NewSessionHub preserves the unbounded behavior used by small test and
// embedded setups. Long-running hosts should use NewBoundedSessionHub.
func NewSessionHub(factory SessionActorFactory) *SessionHub {
	return newSessionHub(factory, SessionHubOptions{})
}

func NewBoundedSessionHub(factory SessionActorFactory, configured ...SessionHubOptions) *SessionHub {
	options := DefaultSessionHubOptions()
	if len(configured) > 0 {
		options = configured[0]
	}
	if options.MaxActors <= 0 && options.IdleTTL <= 0 {
		options = DefaultSessionHubOptions()
	}
	return newSessionHub(factory, options)
}

func newSessionHub(factory SessionActorFactory, options SessionHubOptions) *SessionHub {
	hub := &SessionHub{
		actors:     make(map[string]*SessionActor),
		lastAccess: make(map[string]time.Time),
		factory:    factory,
		options:    options,
		stopSweep:  make(chan struct{}),
	}
	if options.IdleTTL > 0 {
		interval := options.SweepInterval
		if interval <= 0 || interval > options.IdleTTL {
			interval = options.IdleTTL / 2
		}
		if interval <= 0 {
			interval = time.Minute
		}
		go hub.sweepLoop(interval)
	}
	return hub
}

// Peek is for diagnostics. Unlike Get, polling it never prolongs an actor's
// lifetime, starts a new actor, or triggers cleanup.
func (h *SessionHub) Peek(sessionID string) (*SessionActor, bool) {
	if h == nil {
		return nil, false
	}
	h.mu.RLock()
	actor := h.actors[NormalizeSessionID(sessionID)]
	h.mu.RUnlock()
	if actor == nil || actor.IsStopped() {
		return nil, false
	}
	return actor, true
}

// Get returns an actor if it exists and refreshes its idle age.
func (h *SessionHub) Get(sessionID string) (*SessionActor, bool) {
	if h == nil {
		return nil, false
	}
	sessionID = NormalizeSessionID(sessionID)
	if sessionID == "" {
		return nil, false
	}
	h.mu.Lock()
	actor, ok := h.actors[sessionID]
	if !ok {
		h.mu.Unlock()
		return nil, false
	}
	if actor == nil || actor.IsStopped() {
		delete(h.actors, sessionID)
		delete(h.lastAccess, sessionID)
		h.mu.Unlock()
		if actor != nil {
			actor.Stop()
		}
		return nil, false
	}
	h.lastAccess[sessionID] = time.Now()
	h.mu.Unlock()
	return actor, true
}

// ActiveSessionIDs returns up to limit active session IDs (deterministic order
// is not required; used by the runtime observation SessionSource).
func (h *SessionHub) ActiveSessionIDs(limit int) []string {
	if h == nil || limit <= 0 {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := make([]string, 0, len(h.actors))
	for id, actor := range h.actors {
		if actor == nil || actor.IsStopped() {
			delete(h.actors, id)
			delete(h.lastAccess, id)
			continue
		}
		ids = append(ids, id)
		if len(ids) >= limit {
			break
		}
	}
	return ids
}

// InvalidateStableToolSurfaces 清除所有活跃会话的稳定工具面缓存。
// 返回处理的会话数；MCP 目录变化（连接/重载/启停）后由宿主调用，
// 使各会话在下个 turn 边界重新冻结包含最新 MCP 工具的工具面。
func (h *SessionHub) InvalidateStableToolSurfaces(ctx context.Context) int {
	if h == nil {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.RLock()
	actors := make([]*SessionActor, 0, len(h.actors))
	for _, actor := range h.actors {
		if actor != nil {
			actors = append(actors, actor)
		}
	}
	h.mu.RUnlock()

	cleared := 0
	for _, actor := range actors {
		if err := actor.InvalidateStableToolSurface(ctx); err == nil {
			cleared++
		}
	}
	return cleared
}

// WakeMailbox routes a durable inbox notification without inspecting or
// controlling the recipient's run. The recipient consumes its own instructions.
func (h *SessionHub) WakeMailbox(sessionID string) error {
	actor, err := h.GetOrCreate(sessionID)
	if err != nil {
		return err
	}
	actor.Start()
	actor.wakeInstructions()
	return nil
}

// GetOrCreate returns an existing actor or creates a new one.
func (h *SessionHub) GetOrCreate(sessionID string) (*SessionActor, error) {
	if h == nil {
		return nil, fmt.Errorf("session hub is nil")
	}
	sessionID = NormalizeSessionID(sessionID)
	if sessionID == "" {
		return nil, fmt.Errorf("session id is required")
	}
	if actor, ok := h.Get(sessionID); ok {
		return actor, nil
	}
	h.mu.Lock()
	if actor, ok := h.actors[sessionID]; ok {
		if actor != nil && !actor.IsStopped() {
			h.lastAccess[sessionID] = time.Now()
			h.mu.Unlock()
			return actor, nil
		}
		delete(h.actors, sessionID)
		delete(h.lastAccess, sessionID)
		h.mu.Unlock()
		if actor != nil {
			actor.Stop()
		}
		return h.GetOrCreate(sessionID)
	}
	if h.factory == nil {
		h.mu.Unlock()
		return nil, fmt.Errorf("session hub factory is not configured")
	}
	actor, err := h.factory(sessionID)
	if err != nil {
		h.mu.Unlock()
		return nil, err
	}
	h.actors[sessionID] = actor
	h.lastAccess[sessionID] = time.Now()
	evicted := h.evictOverflowLocked(sessionID)
	h.mu.Unlock()
	stopActors(evicted)
	return actor, nil
}

func (h *SessionHub) evictOverflowLocked(exclude string) []*SessionActor {
	if h.options.MaxActors <= 0 || len(h.actors) <= h.options.MaxActors {
		return nil
	}
	type candidate struct {
		id     string
		access time.Time
	}
	var candidates []candidate
	for id, actor := range h.actors {
		if id == exclude || !sessionActorEvictable(actor) {
			continue
		}
		candidates = append(candidates, candidate{id: id, access: h.lastAccess[id]})
	}
	var evicted []*SessionActor
	for len(h.actors) > h.options.MaxActors && len(candidates) > 0 {
		oldest := 0
		for index := 1; index < len(candidates); index++ {
			if candidates[index].access.Before(candidates[oldest].access) {
				oldest = index
			}
		}
		id := candidates[oldest].id
		evicted = append(evicted, h.actors[id])
		delete(h.actors, id)
		delete(h.lastAccess, id)
		candidates = append(candidates[:oldest], candidates[oldest+1:]...)
	}
	return evicted
}

func sessionActorEvictable(actor *SessionActor) bool {
	if actor == nil {
		return true
	}
	// Steered input may outlive the run it targeted. Keep its actor until the
	// next model request claims it or the user explicitly clears the queue.
	if actor.LiveUserInputCount() > 0 {
		return false
	}
	state, ok := actor.StateSummary()
	if !ok {
		return true
	}
	if state.Status != SessionIdle && state.Status != SessionStopped {
		return false
	}
	return !state.PendingTool && !state.PendingApproval && !state.PendingQuestion &&
		state.CurrentTurnID == "" && state.ActiveJobCount == 0
}

// RegisterOrGet installs a host-built actor for sessionID when the hub has no
// live actor for that session, or returns the already-registered actor. The
// boolean reports whether the supplied actor was installed. A rejected
// candidate remains owned by the caller, which must stop it so its resources
// and agent are released.
//
// This is the registration seam used by host executors that materialize a
// child SessionActor from a prepared agent/loop configuration (for example a
// durable subagent batch task) while keeping SessionHub as the single actor
// registry and lifecycle owner.
func (h *SessionHub) RegisterOrGet(sessionID string, actor *SessionActor) (*SessionActor, bool) {
	if h == nil || actor == nil {
		return nil, false
	}
	sessionID = NormalizeSessionID(sessionID)
	if sessionID == "" {
		return nil, false
	}
	if actor.IsStopped() {
		return nil, false
	}
	h.mu.Lock()
	existing, ok := h.actors[sessionID]
	if ok && existing != nil && !existing.IsStopped() {
		h.lastAccess[sessionID] = time.Now()
		h.mu.Unlock()
		return existing, false
	}
	var stale *SessionActor
	if ok {
		stale = existing
		delete(h.actors, sessionID)
		delete(h.lastAccess, sessionID)
	}
	h.actors[sessionID] = actor
	h.lastAccess[sessionID] = time.Now()
	evicted := h.evictOverflowLocked(sessionID)
	h.mu.Unlock()
	if stale != nil {
		stale.Stop()
	}
	stopActors(evicted)
	return actor, true
}

func (h *SessionHub) sweepLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case now := <-ticker.C:
			h.evictIdle(now)
		case <-h.stopSweep:
			return
		}
	}
}

func (h *SessionHub) evictIdle(now time.Time) {
	if h == nil || h.options.IdleTTL <= 0 {
		return
	}
	cutoff := now.Add(-h.options.IdleTTL)
	h.mu.Lock()
	var evicted []*SessionActor
	for id, actor := range h.actors {
		if h.lastAccess[id].After(cutoff) || !sessionActorEvictable(actor) {
			continue
		}
		evicted = append(evicted, actor)
		delete(h.actors, id)
		delete(h.lastAccess, id)
	}
	h.mu.Unlock()
	stopActors(evicted)
}

// Stop stops and removes an actor.
func (h *SessionHub) Stop(sessionID string) {
	_ = h.StopContext(context.Background(), sessionID)
}

// StopAsync stops and removes an actor without waiting for it to exit.
// The stop is delivered and the run is cancelled; the actor loop finishes in
// the background once its run goroutines return.
//
// Safe to call from the actor's own run goroutine (self-stop, e.g. a tool
// call that closes the current session), where Stop/StopContext would
// deadlock waiting for the caller itself to return.
func (h *SessionHub) StopAsync(sessionID string) {
	if h == nil {
		return
	}
	actor := h.take(sessionID)
	if actor != nil {
		actor.StopAsync()
	}
}

// StopContext stops and removes an actor, waiting at most until ctx expires.
func (h *SessionHub) StopContext(ctx context.Context, sessionID string) error {
	if h == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	actor := h.take(sessionID)
	if actor == nil {
		return nil
	}
	return actor.StopContext(ctx)
}

// take removes and returns the actor registered for sessionID, or nil.
func (h *SessionHub) take(sessionID string) *SessionActor {
	sessionID = NormalizeSessionID(sessionID)
	if sessionID == "" {
		return nil
	}
	h.mu.Lock()
	actor := h.actors[sessionID]
	delete(h.actors, sessionID)
	delete(h.lastAccess, sessionID)
	h.mu.Unlock()
	return actor
}

// StopAll stops all actors managed by the hub and its eviction worker.
func (h *SessionHub) StopAll() {
	if h == nil {
		return
	}
	h.stopOnce.Do(func() { close(h.stopSweep) })
	h.mu.Lock()
	actors := make([]*SessionActor, 0, len(h.actors))
	for _, actor := range h.actors {
		actors = append(actors, actor)
	}
	h.actors = make(map[string]*SessionActor)
	h.lastAccess = make(map[string]time.Time)
	h.mu.Unlock()
	stopActors(actors)
}

func stopActors(actors []*SessionActor) {
	for _, actor := range actors {
		if actor != nil {
			actor.Stop()
		}
	}
}
