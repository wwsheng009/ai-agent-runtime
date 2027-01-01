package chat

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// 会话相关错误
var (
	ErrInvalidSession     = errors.New("invalid session")
	ErrSessionNotFound    = errors.New("session not found")
	ErrSessionExpired     = errors.New("session expired")
	ErrInvalidMessageType = errors.New("invalid message type")
	ErrInvalidTags        = errors.New("invalid tags")
	// ErrUnaddressableSessionID 表示会话 ID 经规范化后仍无法按原串读回
	// （例如 "<nil>"）。这类 ID 一旦落库就是“写得进、读不出”的孤儿，
	// 必须在写入边界拒绝。
	ErrUnaddressableSessionID = errors.New("unaddressable session id")
	// ErrCleanupStalled 表示清理循环选中了候选会话但一轮下来没有任何实际
	// 删除进展。调用方必须停止循环而不是原地重扫（旧实现会无限空转）。
	ErrCleanupStalled = errors.New("session cleanup stalled")
	// ErrSessionPurgeCoordinatorUnavailable means the canonical store has
	// durably fenced a session, but its memory-store purge coordinator is not
	// available yet. The purge journal remains recoverable and the session must
	// not be made visible again.
	ErrSessionPurgeCoordinatorUnavailable = errors.New("session purge coordinator unavailable")
	// ErrSessionPurgeInProgress is returned when a canonical write races with
	// a session deletion fence.
	ErrSessionPurgeInProgress = errors.New("session purge in progress")
	// ErrSessionPurgeGenerationMismatch prevents an acknowledgement or
	// completion from an older deletion attempt from affecting a newer one.
	ErrSessionPurgeGenerationMismatch = errors.New("session purge generation mismatch")
)

// SessionStorage 会话存储接口
type SessionStorage interface {
	// Save 保存会话
	Save(ctx context.Context, session *Session) error

	// Load 加载会话
	Load(ctx context.Context, sessionID string) (*Session, error)

	// Delete 删除会话
	Delete(ctx context.Context, sessionID string) error

	// List 列出用户的所有会话
	List(ctx context.Context, userID string) ([]*Session, error)

	// ListWithState 列出用户指定状态的会话
	ListWithState(ctx context.Context, userID string, state SessionState) ([]*Session, error)

	// ListByTags 列出包含指定标签的会话
	ListByTags(ctx context.Context, userID string, tags []string) ([]*Session, error)

	// Update 更新会话
	Update(ctx context.Context, session *Session) error

	// AddMessage 添加消息到会话
	AddMessage(ctx context.Context, sessionID string, message interface{}) error

	// GetMessages 获取会话消息
	GetMessages(ctx context.Context, sessionID string) ([]interface{}, error)

	// Close 关闭会话
	Close(ctx context.Context, sessionID string) error

	// Cleanup 清理过期会话
	Cleanup(ctx context.Context, after time.Time) (int, error)

	// GetStatistics 获取存储统计信息
	GetStatistics(ctx context.Context, userID string) (*SessionStatistics, error)
}

// SessionStorageAllLister 可选接口：支持列出所有会话
type SessionStorageAllLister interface {
	ListAll(ctx context.Context, limit, offset int) ([]*Session, error)
}

// SessionStorageHistoryAppender 可选接口：原子追加消息并按上限截断
type SessionStorageHistoryAppender interface {
	AddMessageWithLimit(ctx context.Context, sessionID string, message types.Message, maxHistory int) error
}

// SessionStorageMetadataReader 可选接口：只读会话元数据（不含消息历史）。
// 只需要「存在性 + 状态」的调用方（诊断审计、P2-9 对账）必须优先走这条路径：
// SQLite 实现只读 sessions 单行，而 Load 还会把整段 prompt 历史反序列化到内存。
// 会话库连接池恒为单连接（SetMaxOpenConns(1)），大会话上的一次 Load 足以让并发
// 读取（启动期历史分页、/web/api/status 快照）排队数秒直至相互饿死。
type SessionStorageMetadataReader interface {
	LoadMetadata(ctx context.Context, sessionID string) (*Session, error)
}

// SessionStoragePreviewWriter 可选接口：只写回会话的预览元数据（title /
// title_source / summary），不触碰消息历史与任何投影。
//
// 用途：列表类调用方（Web 侧栏、TUI 分页选择器）只读元数据渲染预览，
// 少量历史遗留行（标题或摘要为空）需要一次完整加载才能渲染。加载后把这些
// 派生值写回元数据行，这类行的代价就从「每次列表一次全量加载」变成「一次
// 全量加载 + 之后零加载」（懒迁移模型，与 refreshDerivedTitle 的持久化一致）。
//
// 实现必须满足：幂等；不修改 updated_at（否则一次懒修复会让列表顺序跳动）；
// 只更新指定列。不支持该接口的存储由调用方静默跳过（这是优化，不是语义）。
type SessionStoragePreviewWriter interface {
	UpdatePreviewMetadata(ctx context.Context, sessionID, title, titleSource, summary string) error
}

// SessionPurgeRecord is the durable cross-store deletion journal entry.
// MemoryRequired is fixed when the canonical deletion fence is first created;
// MemoryAcknowledged records the memory-store side of the protocol.
type SessionPurgeRecord struct {
	SessionID string
	// SessionGeneration identifies the canonical session incarnation.
	SessionGeneration int64
	// PurgeGeneration identifies this deletion attempt. Generation is retained
	// as a compatibility alias for older callers and equals PurgeGeneration.
	PurgeGeneration    int64
	Generation         int64
	Reason             string
	State              string
	MemoryRequired     bool
	MemoryAcknowledged bool
	UpdatedAt          time.Time
}

// SessionStoragePurgeProtocol is implemented by durable session stores that
// can fence writes before coordinating deletion with the separate memory DB.
type SessionStoragePurgeProtocol interface {
	BeginSessionPurge(ctx context.Context, sessionID, reason string) (SessionPurgeRecord, error)
	AcknowledgeSessionMemoryPurge(ctx context.Context, sessionID string, generation int64) error
	CompleteSessionPurge(ctx context.Context, sessionID string, generation int64) error
	ListPendingSessionPurges(ctx context.Context, limit int) ([]SessionPurgeRecord, error)
}

// SessionStoragePurgeRequirement is an optional control surface used by the
// application wiring to tell a durable session store whether a separate
// memory store must acknowledge each purge. The requirement is snapshotted
// into the journal when BeginSessionPurge commits.
type SessionStoragePurgeRequirement interface {
	SetSessionPurgeMemoryRequired(required bool)
}

// SessionStoragePurgeProtocolV2 carries both independent fencing tokens.
// The legacy protocol remains available for non-memory stores and older
// integrations.
type SessionStoragePurgeProtocolV2 interface {
	AcknowledgeSessionMemoryPurgeWithGenerations(ctx context.Context, sessionID string, sessionGeneration, purgeGeneration int64) error
	CompleteSessionPurgeWithGenerations(ctx context.Context, sessionID string, sessionGeneration, purgeGeneration int64) error
}

// SessionStorageExpiredLister lets SessionManager route TTL deletion through
// the same purge protocol as explicit deletion rather than bypassing it with a
// bulk DELETE.
type SessionStorageExpiredLister interface {
	ListExpiredSessionIDs(ctx context.Context, now, olderThan time.Time, limit int) ([]string, error)
}

// SessionPurgeCoordinator fences/cancels memory work for one canonical purge
// generation. Implementations must be idempotent because crash recovery may
// replay the same generation.
type SessionPurgeCoordinator func(ctx context.Context, sessionID string, generation int64) error

// SessionPurgeCoordinatorV2 is the generation-qualified coordinator used by
// memory runtime wiring. It prevents a purge acknowledgement from one
// canonical incarnation being applied to another incarnation with the same ID.
type SessionPurgeCoordinatorV2 func(ctx context.Context, sessionID string, sessionGeneration, purgeGeneration int64) error

// SessionStatistics 会话统计信息
type SessionStatistics struct {
	Total         int            `json:"total" yaml:"total"`
	Active        int            `json:"active" yaml:"active"`
	Idle          int            `json:"idle" yaml:"idle"`
	Closed        int            `json:"closed" yaml:"closed"`
	Archived      int            `json:"archived" yaml:"archived"`
	TotalMessages int            `json:"totalMessages" yaml:"totalMessages"`
	Tags          map[string]int `json:"tags" yaml:"tags"`
}

// InMemoryStorage 内存会话存储（用于开发和测试）
type InMemoryStorage struct {
	budgets     map[string][]byte
	sessions    map[string]*Session
	mu          sync.RWMutex
	sessionTags map[string]map[string]bool // tag -> sessionIDs
	receipts    map[string]TurnCaptureReceipt
}

// NewInMemoryStorage 创建内存存储
func NewInMemoryStorage() *InMemoryStorage {
	return &InMemoryStorage{
		sessions:    make(map[string]*Session),
		sessionTags: make(map[string]map[string]bool),
		receipts:    make(map[string]TurnCaptureReceipt),
	}
}

// Save 保存会话
func (s *InMemoryStorage) Save(ctx context.Context, session *Session) error {
	if session == nil {
		return ErrInvalidSession
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if session.ID == "" {
		session.ID = generateSessionID()
	}

	if session.CreatedAt.IsZero() {
		session.CreatedAt = time.Now()
	}

	if !session.PreserveUpdatedAt {
		session.UpdatedAt = time.Now()
	}

	stored := session.Clone()
	if stored == nil {
		return ErrInvalidSession
	}
	stored.PreserveUpdatedAt = false
	stored.ClearHistoryReplaced()
	if existing := s.sessions[stored.ID]; existing != nil {
		preserveStoredTitle(&stored.Metadata, existing.Metadata)
	}
	if err := s.checkpointBudgetLocked(session); err != nil {
		return err
	}
	s.sessions[stored.ID] = stored

	// 更新标签索引
	s.updateTagIndex(stored)
	session.ClearHistoryReplaced()

	return nil
}

// Load 加载会话
func (s *InMemoryStorage) Load(ctx context.Context, sessionID string) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	session, exists := s.sessions[sessionID]
	if !exists {
		return nil, ErrSessionNotFound
	}

	return cloneSession(session), nil
}

// UpdatePreviewMetadata 只写回预览元数据（见 SessionStoragePreviewWriter）。
// updated_at 保持不变：懒修复不得让列表顺序跳动。
func (s *InMemoryStorage) UpdatePreviewMetadata(ctx context.Context, sessionID, title, titleSource, summary string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	session, exists := s.sessions[sessionID]
	if !exists {
		return ErrSessionNotFound
	}
	if session.Metadata.Title == title && session.Metadata.TitleSource == titleSource && session.Metadata.Summary == summary {
		return nil
	}
	if !protectedSessionTitle(session.Metadata.TitleSource) {
		session.Metadata.Title = title
		session.Metadata.TitleSource = titleSource
	}
	session.Metadata.Summary = summary
	return nil
}

// Delete 删除会话
func (s *InMemoryStorage) Delete(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	session, exists := s.sessions[sessionID]
	if !exists {
		return ErrSessionNotFound
	}

	// 移除标签索引
	s.removeFromTagIndex(session)

	delete(s.sessions, sessionID)
	delete(s.budgets, sessionID)
	// A new session may reuse this ID. Its first turn must never resolve
	// to the deleted session's outbox, even when the turn ID also matches.
	for id, receipt := range s.receipts {
		if receipt.SessionID == sessionID {
			delete(s.receipts, id)
		}
	}

	return nil
}

// List 列出用户的所有会话
func (s *InMemoryStorage) List(ctx context.Context, userID string) ([]*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	var results []*Session

	for _, session := range s.sessions {
		if session.UserID == userID {
			results = append(results, cloneSession(session))
		}
	}

	// 按更新时间排序（最新的在前）
	s.sortSessionsByUpdated(results)

	return results, nil
}

// ListWithState 列出用户指定状态的会话
func (s *InMemoryStorage) ListWithState(ctx context.Context, userID string, state SessionState) ([]*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	var results []*Session

	for _, session := range s.sessions {
		if session.UserID == userID && session.State == state {
			results = append(results, cloneSession(session))
		}
	}

	s.sortSessionsByUpdated(results)

	return results, nil
}

// ListByTags 列出包含指定标签的会话
func (s *InMemoryStorage) ListByTags(ctx context.Context, userID string, tags []string) ([]*Session, error) {
	if len(tags) == 0 {
		return nil, ErrInvalidTags
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	// 找到包含所有指定标签的会话ID
	candidateIDs := s.getSessionIDsByTags(tags)

	var results []*Session

	for _, sessionID := range candidateIDs {
		if session, ok := s.sessions[sessionID]; ok && session.UserID == userID {
			results = append(results, cloneSession(session))
		}
	}

	s.sortSessionsByUpdated(results)

	return results, nil
}

// Update 更新会话
func (s *InMemoryStorage) Update(ctx context.Context, session *Session) error {
	if session == nil || session.ID == "" {
		return ErrInvalidSession
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.sessions[session.ID]; !exists {
		return ErrSessionNotFound
	}

	if !session.PreserveUpdatedAt {
		session.UpdatedAt = time.Now()
	}
	stored := session.Clone()
	if stored == nil {
		return ErrInvalidSession
	}
	stored.PreserveUpdatedAt = false
	stored.ClearHistoryReplaced()
	preserveStoredTitle(&stored.Metadata, s.sessions[stored.ID].Metadata)
	if err := s.checkpointBudgetLocked(session); err != nil {
		return err
	}
	s.sessions[stored.ID] = stored

	s.updateTagIndex(stored)
	session.ClearHistoryReplaced()

	return nil
}

// AddMessage 添加消息到会话
func (s *InMemoryStorage) AddMessage(ctx context.Context, sessionID string, message interface{}) error {
	msg, ok := message.(types.Message)
	if !ok {
		return ErrInvalidMessageType
	}
	return s.AddMessageWithLimit(ctx, sessionID, msg, 0)
}

// AddMessageWithLimit 原子追加消息。maxHistory 保留在接口签名中仅为兼容，
// 固定条数上限已移除：请求历史只允许由模型驱动的压缩改写，不允许静默截断。
func (s *InMemoryStorage) AddMessageWithLimit(ctx context.Context, sessionID string, message types.Message, maxHistory int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_ = maxHistory

	s.mu.Lock()
	defer s.mu.Unlock()

	session, exists := s.sessions[sessionID]
	if !exists {
		return ErrSessionNotFound
	}

	session.AddMessage(message)

	s.sessions[sessionID] = session

	return nil
}

// GetMessages 获取会话消息
func (s *InMemoryStorage) GetMessages(ctx context.Context, sessionID string) ([]interface{}, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	session, exists := s.sessions[sessionID]
	if !exists {
		return nil, ErrSessionNotFound
	}

	messages := make([]interface{}, len(session.History))
	for i, msg := range session.History {
		messages[i] = msg
	}

	return messages, nil
}

// Close 关闭会话
func (s *InMemoryStorage) Close(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	session, exists := s.sessions[sessionID]
	if !exists {
		return ErrSessionNotFound
	}

	session.MarkClosed()
	s.sessions[sessionID] = session

	return nil
}

// Cleanup 清理过期会话
func (s *InMemoryStorage) Cleanup(ctx context.Context, after time.Time) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var removed int
	var idsToRemove []string
	now := time.Now()

	for id, session := range s.sessions {
		if session.ExpiresAt != nil {
			if session.ExpiresAt.Before(now) {
				idsToRemove = append(idsToRemove, id)
			}
			continue
		}
		if session.UpdatedAt.Before(after) {
			idsToRemove = append(idsToRemove, id)
		}
	}

	for _, id := range idsToRemove {
		session := s.sessions[id]
		s.removeFromTagIndex(session)
		delete(s.sessions, id)
		removed++
	}

	return removed, nil
}

// GetStatistics 获取存储统计信息
func (s *InMemoryStorage) GetStatistics(ctx context.Context, userID string) (*SessionStatistics, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	stats := &SessionStatistics{
		Tags: make(map[string]int),
	}

	for _, session := range s.sessions {
		if session.UserID == userID {
			switch session.State {
			case StateActive:
				stats.Active++
			case StateIdle:
				stats.Idle++
			case StateClosed:
				stats.Closed++
			case StateArchived:
				stats.Archived++
			}
			stats.Total++
			stats.TotalMessages += len(session.History)

			for _, tag := range session.Metadata.Tags {
				stats.Tags[tag]++
			}
		}
	}

	return stats, nil
}

// updateTagIndex 更新标签索引
func (s *InMemoryStorage) updateTagIndex(session *Session) {
	// 先移除旧标签的索引
	for tag := range s.sessionTags {
		if ids, ok := s.sessionTags[tag]; ok {
			delete(ids, session.ID)
			if len(ids) == 0 {
				delete(s.sessionTags, tag)
			}
		}
	}

	// 添加新标签的索引
	for _, tag := range session.Metadata.Tags {
		if s.sessionTags[tag] == nil {
			s.sessionTags[tag] = make(map[string]bool)
		}
		s.sessionTags[tag][session.ID] = true
	}
}

// removeFromTagIndex 从标签索引中移除会话
func (s *InMemoryStorage) removeFromTagIndex(session *Session) {
	for tag, ids := range s.sessionTags {
		delete(ids, session.ID)
		if len(ids) == 0 {
			delete(s.sessionTags, tag)
		}
	}
}

// getSessionIDsByTags 查找包含所有指定标签的会话ID
func (s *InMemoryStorage) getSessionIDsByTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}

	var candidateIDs []string

	// 获取第一个标签的所有会话ID
	firstTag := tags[0]
	if ids, ok := s.sessionTags[firstTag]; ok {
		for id := range ids {
			candidateIDs = append(candidateIDs, id)
		}
	}

	// 过滤掉不包含其他标签的会话
	for _, tag := range tags[1:] {
		var filtered []string

		if existingIDs, ok := s.sessionTags[tag]; ok {
			for _, id := range candidateIDs {
				if existingIDs[id] {
					filtered = append(filtered, id)
				}
			}
		}

		candidateIDs = filtered
		if len(candidateIDs) == 0 {
			break
		}
	}

	return candidateIDs
}

// sortSessionsByUpdated 按更新时间排序
func (s *InMemoryStorage) sortSessionsByUpdated(sessions []*Session) {
	if len(sessions) <= 1 {
		return
	}

	sort.Slice(sessions, func(i, j int) bool {
		left, right := sessions[i], sessions[j]
		if left == nil {
			return false
		}
		if right == nil {
			return true
		}
		leftAt, rightAt := left.ActivityAt(), right.ActivityAt()
		if !leftAt.Equal(rightAt) {
			return leftAt.After(rightAt)
		}
		return strings.TrimSpace(left.ID) < strings.TrimSpace(right.ID)
	})
}

func cloneSession(session *Session) *Session {
	if session == nil {
		return nil
	}
	return session.Clone()
}

// Get 加载会话（别名，为了向后兼容）
func (s *InMemoryStorage) Get(ctx context.Context, sessionID string) (*Session, error) {
	return s.Load(ctx, sessionID)
}

// Exists 检查会话是否存在
func (s *InMemoryStorage) Exists(ctx context.Context, sessionID string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	_, exists := s.sessions[sessionID]
	return exists, nil
}

// ListByUser 列出用户的所有会话（别名，支持分页）
func (s *InMemoryStorage) ListByUser(ctx context.Context, userID string, limit, offset int) ([]*Session, error) {
	sessions, err := s.List(ctx, userID)
	if err != nil {
		return nil, err
	}

	// 应用分页（limit <= 0 表示不限量，与 SQLite 存储一致）
	if offset >= len(sessions) {
		return []*Session{}, nil
	}

	end := offset + limit
	if limit <= 0 || end > len(sessions) {
		end = len(sessions)
	}

	return sessions[offset:end], nil
}

// List 列出所有会话（扩展版本，支持分页）
func (s *InMemoryStorage) ListAll(ctx context.Context, limit, offset int) ([]*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	var allSessions []*Session
	for _, session := range s.sessions {
		allSessions = append(allSessions, cloneSession(session))
	}

	s.sortSessionsByUpdated(allSessions)

	// 应用分页（limit <= 0 表示不限量，与 SQLite 存储一致）
	if offset >= len(allSessions) {
		return []*Session{}, nil
	}

	end := offset + limit
	if limit <= 0 || end > len(allSessions) {
		end = len(allSessions)
	}

	return allSessions[offset:end], nil
}

// SearchMetadata 按metadata的context搜索
func (s *InMemoryStorage) SearchContext(ctx context.Context, key string, value interface{}) ([]*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	var results []*Session

	for _, session := range s.sessions {
		if session.Metadata.Context != nil {
			if val, ok := session.Metadata.Context[key]; ok && val == value {
				results = append(results, cloneSession(session))
			}
		}
	}

	s.sortSessionsByUpdated(results)

	return results, nil
}

// SearchTags 按标签搜索会话
func (s *InMemoryStorage) SearchTags(ctx context.Context, tag string) ([]*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	ids, ok := s.sessionTags[tag]
	if !ok {
		return []*Session{}, nil
	}

	var results []*Session
	for id := range ids {
		if session, exists := s.sessions[id]; exists {
			results = append(results, cloneSession(session))
		}
	}

	s.sortSessionsByUpdated(results)

	return results, nil
}
