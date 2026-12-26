package agentmailbox

import (
	"context"
	"fmt"
	"sort"
	"sync"
)

// MemoryStore is a concurrency-safe in-memory Store used by tests and early
// host assembly. It keeps the same idempotency and cursor semantics as the
// durable adapter.
type MemoryStore struct {
	mu              sync.RWMutex
	sessions        map[string]*memorySession
	byID            map[string]Message
	highWater       map[string]int64
	required        map[string]map[string]struct{}
	requiredWatch   map[string]RequiredTaskWatchState
	directBindings  map[string]DirectExecutionKey
	directTerminals map[DirectExecutionKey]Message
	directCloses    map[DirectExecutionKey]DirectCloseIntent
	purgedSessions  map[string]struct{}
}

type memorySession struct {
	messages []Message
	cursors  map[string]int64
}

var (
	_ Store             = (*MemoryStore)(nil)
	_ TaskMessageReader = (*MemoryStore)(nil)
)

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		sessions:       make(map[string]*memorySession),
		byID:           make(map[string]Message),
		highWater:      make(map[string]int64),
		requiredWatch:  make(map[string]RequiredTaskWatchState),
		directBindings: make(map[string]DirectExecutionKey),
		directCloses:   make(map[DirectExecutionKey]DirectCloseIntent),
		purgedSessions: make(map[string]struct{}),
	}
}

func (s *MemoryStore) Append(ctx context.Context, msg Message) (Message, bool, error) {
	if err := contextErr(ctx); err != nil {
		return Message{}, false, err
	}
	normalized, err := msg.Normalize()
	if err != nil {
		return Message{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, purged := s.purgedSessions[normalized.ParentSessionID]; purged {
		return Message{}, false, fmt.Errorf("%w: parent session %s is already purged", ErrPurgeBlocked, normalized.ParentSessionID)
	}
	return s.appendLocked(normalized)
}

func (s *MemoryStore) appendLocked(normalized Message) (Message, bool, error) {
	key := mailboxMessageKey(normalized.ParentSessionID, normalized.MessageID)
	if existing, ok := s.byID[key]; ok {
		if !SameMessagePayload(existing, normalized) {
			return Message{}, false, ErrMessageConflict
		}
		return existing, false, nil
	}
	session := s.sessions[normalized.ParentSessionID]
	if session == nil {
		session = &memorySession{cursors: make(map[string]int64)}
		s.sessions[normalized.ParentSessionID] = session
	}
	if normalized.Kind == KindProgress {
		existingProgress := false
		filtered := session.messages[:0]
		for _, message := range session.messages {
			if message.Kind == KindProgress && message.TaskID == normalized.TaskID &&
				message.OriginTurnID == normalized.OriginTurnID && message.ExecutionGeneration == normalized.ExecutionGeneration {
				existingProgress = true
				delete(s.byID, mailboxMessageKey(message.ParentSessionID, message.MessageID))
				continue
			}
			filtered = append(filtered, message)
		}
		session.messages = filtered
		if !existingProgress && len(session.messages) >= DefaultMaxMessagesPerParent {
			return Message{}, false, ErrMailboxFull
		}
	}
	high := s.highWater[normalized.ParentSessionID]
	if high < int64(len(session.messages)) {
		high = int64(len(session.messages))
	}
	normalized.Seq = high + 1
	s.highWater[normalized.ParentSessionID] = normalized.Seq
	session.messages = append(session.messages, normalized)
	s.byID[key] = normalized
	return normalized, true, nil
}

func (s *MemoryStore) ReadAfter(ctx context.Context, parentSessionID, consumer string, afterSeq int64, limit int) ([]Message, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	if _, err := normalizeConsumer(consumer); err != nil {
		return nil, err
	}
	parentSessionID = trimSpace(parentSessionID)
	if parentSessionID == "" {
		return nil, nil
	}
	limit = NormalizeReadLimit(limit)
	s.mu.RLock()
	defer s.mu.RUnlock()
	session := s.sessions[parentSessionID]
	if session == nil {
		return nil, nil
	}
	start := 0
	for start < len(session.messages) && session.messages[start].Seq <= afterSeq {
		start++
	}
	end := start + limit
	if end > len(session.messages) {
		end = len(session.messages)
	}
	out := make([]Message, end-start)
	copy(out, session.messages[start:end])
	return out, nil
}

func (s *MemoryStore) ReadTaskMessages(ctx context.Context, parentSessionID string, taskIDs []string, limit int) ([]Message, error) {
	return s.ReadTaskMessagesBefore(ctx, parentSessionID, taskIDs, 0, limit)
}

func (s *MemoryStore) ReadTaskMessagesBefore(ctx context.Context, parentSessionID string, taskIDs []string, beforeSeq int64, limit int) ([]Message, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	parentSessionID = trimSpace(parentSessionID)
	if parentSessionID == "" || len(taskIDs) == 0 {
		return nil, nil
	}
	limit = NormalizeReadLimit(limit)
	wanted := make(map[string]struct{}, len(taskIDs))
	for _, taskID := range taskIDs {
		if taskID = trimSpace(taskID); taskID != "" {
			wanted[taskID] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	session := s.sessions[parentSessionID]
	if session == nil {
		return nil, nil
	}
	out := make([]Message, 0, limit)
	end := len(session.messages)
	if beforeSeq > 0 {
		end = sort.Search(end, func(i int) bool { return session.messages[i].Seq >= beforeSeq })
	}
	for index := end - 1; index >= 0; index-- {
		message := session.messages[index]
		if _, ok := wanted[message.TaskID]; !ok {
			continue
		}
		out = append(out, message)
		if len(out) >= limit {
			break
		}
	}
	for left, right := 0, len(out)-1; left < right; left, right = left+1, right-1 {
		out[left], out[right] = out[right], out[left]
	}
	return out, nil
}

func (s *MemoryStore) Ack(ctx context.Context, parentSessionID, consumer string, seq int64) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	consumer, err := normalizeConsumer(consumer)
	if err != nil {
		return err
	}
	parentSessionID = trimSpace(parentSessionID)
	if parentSessionID == "" {
		return nil
	}
	if seq < 0 {
		return ErrAckBeyondHighMark
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.sessions[parentSessionID]
	if session == nil {
		if seq == 0 {
			return nil
		}
		return ErrAckBeyondHighMark
	}
	high := s.highWater[parentSessionID]
	if high < int64(len(session.messages)) {
		high = int64(len(session.messages))
	}
	if seq > high {
		return ErrAckBeyondHighMark
	}
	if seq > session.cursors[consumer] {
		session.cursors[consumer] = seq
	}
	return nil
}

func (s *MemoryStore) Cursor(ctx context.Context, parentSessionID, consumer string) (int64, error) {
	if err := contextErr(ctx); err != nil {
		return 0, err
	}
	consumer, err := normalizeConsumer(consumer)
	if err != nil {
		return 0, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	session := s.sessions[trimSpace(parentSessionID)]
	if session == nil {
		return 0, nil
	}
	return session.cursors[consumer], nil
}

func (s *MemoryStore) HighWater(ctx context.Context, parentSessionID string) (int64, error) {
	if err := contextErr(ctx); err != nil {
		return 0, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	session := s.sessions[trimSpace(parentSessionID)]
	if session == nil || len(session.messages) == 0 {
		return s.highWater[trimSpace(parentSessionID)], nil
	}
	high := s.highWater[trimSpace(parentSessionID)]
	if last := session.messages[len(session.messages)-1].Seq; high < last {
		high = last
	}
	return high, nil
}

func mailboxMessageKey(parentSessionID, messageID string) string {
	return parentSessionID + "\x00" + messageID
}
