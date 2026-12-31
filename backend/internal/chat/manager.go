package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// SessionManagerConfig Session 管理器配置
type SessionManagerConfig struct {
	TTL             time.Duration `yaml:"ttl" json:"ttl"`                         // 会话生存时间
	CleanupInterval time.Duration `yaml:"cleanupInterval" json:"cleanupInterval"` // 清理间隔
	AutoArchive     bool          `yaml:"autoArchive" json:"autoArchive"`         // 自动归档空闲会话
	IdleTimeout     time.Duration `yaml:"idleTimeout" json:"idleTimeout"`         // 空闲超时
}

// SessionManager 会话管理器
type SessionManager struct {
	storage SessionStorage
	config  *SessionManagerConfig

	// closeHook is invoked once when Close succeeds. Hosts inject it to emit a
	// session-scoped SessionEnd hook (Codex semantics) without coupling chat
	// to the agent/hook implementation.
	closeHookMu sync.RWMutex
	closeHook   func(ctx context.Context, session *Session)
	purgeHookMu sync.RWMutex
	purgeHook   SessionPurgeCoordinator
	purgeHookV2 SessionPurgeCoordinatorV2
	// closedSessions makes the close hook idempotent: repeated Close calls must
	// not emit duplicate session-scoped SessionEnd hooks.
	closedMu       sync.Mutex
	closedSessions map[string]struct{}

	// 清理定时器
	cleanupTicker *time.Ticker
	cleanupStop   chan struct{}

	// 归档定时器
	archiveTicker *time.Ticker
	archiveStop   chan struct{}
	stopOnce      sync.Once
}

// SetSessionCloseHook installs the session-close observer. Nil clears it.
func (m *SessionManager) SetSessionCloseHook(hook func(ctx context.Context, session *Session)) {
	if m == nil {
		return
	}
	m.closeHookMu.Lock()
	defer m.closeHookMu.Unlock()
	m.closeHook = hook
}

// SetSessionPurgeCoordinator installs the application-level half of the
// canonical/session-memory deletion protocol. The canonical storage owns the
// durable fence and invokes this callback after the fence is committed but
// before the source rows are removed.
func (m *SessionManager) SetSessionPurgeCoordinator(coordinator SessionPurgeCoordinator) {
	if m == nil {
		return
	}
	m.purgeHookMu.Lock()
	m.purgeHook = coordinator
	m.purgeHookMu.Unlock()
	if requirement, ok := m.storage.(SessionStoragePurgeRequirement); ok {
		requirement.SetSessionPurgeMemoryRequired(coordinator != nil)
	}
}

// SetSessionPurgeCoordinatorV2 installs the generation-qualified memory purge
// coordinator. The legacy coordinator, when present, remains as a fallback for
// integrations that have not migrated yet.
func (m *SessionManager) SetSessionPurgeCoordinatorV2(coordinator SessionPurgeCoordinatorV2) {
	if m == nil {
		return
	}
	m.purgeHookMu.Lock()
	m.purgeHookV2 = coordinator
	m.purgeHookMu.Unlock()
	if requirement, ok := m.storage.(SessionStoragePurgeRequirement); ok {
		requirement.SetSessionPurgeMemoryRequired(coordinator != nil || m.sessionPurgeCoordinator() != nil)
	}
}

func (m *SessionManager) sessionPurgeCoordinator() SessionPurgeCoordinator {
	if m == nil {
		return nil
	}
	m.purgeHookMu.RLock()
	defer m.purgeHookMu.RUnlock()
	return m.purgeHook
}

func (m *SessionManager) sessionPurgeCoordinatorV2() SessionPurgeCoordinatorV2 {
	if m == nil {
		return nil
	}
	m.purgeHookMu.RLock()
	defer m.purgeHookMu.RUnlock()
	return m.purgeHookV2
}

// DefaultSessionManagerConfig 默认配置
func DefaultSessionManagerConfig() *SessionManagerConfig {
	return &SessionManagerConfig{
		TTL:             7 * 24 * time.Hour, // 7天
		CleanupInterval: 1 * time.Hour,      // 每小时清理一次
		AutoArchive:     true,               // 自动归档空闲会话
		IdleTimeout:     24 * time.Hour,     // 24小时空闲后归档
	}
}

// NewSessionManager 创建会话管理器
func NewSessionManager(storage SessionStorage, config *SessionManagerConfig) *SessionManager {
	if config == nil {
		config = DefaultSessionManagerConfig()
	}

	m := &SessionManager{
		storage:     storage,
		config:      config,
		cleanupStop: make(chan struct{}),
		archiveStop: make(chan struct{}),
	}

	// 启动清理定时器
	m.startCleanup()
	m.startArchive()

	return m
}

// Create 创建新会话
func (m *SessionManager) Create(ctx context.Context, userID string) (*Session, error) {
	if userID == "" {
		return nil, fmt.Errorf("userID cannot be empty")
	}

	session := NewSession(userID)
	if m.config != nil && m.config.TTL > 0 {
		session.SetTTL(m.config.TTL)
	}

	if err := m.storage.Save(ctx, session); err != nil {
		return nil, fmt.Errorf("failed to create session: %w", err)
	}
	m.closedMu.Lock()
	delete(m.closedSessions, session.ID)
	m.closedMu.Unlock()

	return session, nil
}

// Get 获取会话
func (m *SessionManager) Get(ctx context.Context, sessionID string) (*Session, error) {
	session, err := m.storage.Load(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("failed to load session: %w", err)
	}

	// 检查是否过期
	if session.IsExpired() {
		_ = m.Delete(ctx, sessionID)
		return nil, ErrSessionExpired
	}

	return session, nil
}

// GetMetadata 获取会话元数据（不含消息历史），存在性与过期语义与 Get 完全一致。
//
// 只需要「存在性 + 标题/摘要/时间/计数/工作区」的调用方（Web 侧栏列表、resume
// 目标校验等）必须走这里：Get 会把整段 prompt 投影反序列化进内存，而会话库
// 连接池恒为单连接（SetMaxOpenConns(1)），逐个候选 Get 会让列表请求把并发读
// （启动期历史分页、/web/api/status 快照、会话切换）排队到相互饿死。
// 存储不支持 SessionStorageMetadataReader 时回退到完整 Get，语义不变。
func (m *SessionManager) GetMetadata(ctx context.Context, sessionID string) (*Session, error) {
	reader, ok := m.storage.(SessionStorageMetadataReader)
	if !ok {
		return m.Get(ctx, sessionID)
	}

	session, err := reader.LoadMetadata(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("failed to load session metadata: %w", err)
	}

	// 过期检查与 Get 保持同一条语义：过期即回收并报 ErrSessionExpired。
	if session.IsExpired() {
		_ = m.Delete(ctx, sessionID)
		return nil, ErrSessionExpired
	}

	return session, nil
}

// CreateSession 创建新会话（Create的别名）
func (m *SessionManager) CreateSession(ctx context.Context, userID string) (*Session, error) {
	return m.Create(ctx, userID)
}

// PersistPreviewMetadata 把内存会话的渲染预览（标题/摘要）写回存储的元数据行，
// 供只读列表路径做一次性懒修复：这些行之后无需完整加载即可渲染预览。
//
// 语义与失败处理：
//   - 存储不支持 SessionStoragePreviewWriter → 静默成功（能力渐进，行为不变）；
//   - 会话未加载历史 → 静默跳过（预览派生需要历史，调用方必须先 Get）；
//   - 写入失败原样返回，由调用方决定是否忽略（渲染路径必须忽略：懒修复失败
//     只意味着下次列表请求再试一次，绝不能影响本次响应）；
//   - 只改元数据列，不改 updated_at / 计数 / 历史。
//
// 持久化的值取自 BuildPreview（即列表实际渲染的值），保证「写回的预览」与
// 「本来会渲染的预览」逐字一致；标题若在渲染时由历史派生，则把 title_source
// 标成 derived，使下次的 Session.PreviewNeedsHistory 判定为「不需要历史」。
func (m *SessionManager) PersistPreviewMetadata(ctx context.Context, session *Session) error {
	if m == nil || session == nil || !session.HistoryLoaded {
		return nil
	}
	writer, ok := m.storage.(SessionStoragePreviewWriter)
	if !ok {
		return nil
	}
	preview := session.BuildPreview()
	if preview == nil {
		return nil
	}
	title := strings.TrimSpace(preview.Title)
	titleSource := session.Metadata.TitleSource
	if title != strings.TrimSpace(session.Metadata.Title) {
		// 渲染时从历史派生的标题：标记来源，避免下次列表再走完整加载。
		titleSource = sessionTitleSourceDerived
	}
	summary := strings.TrimSpace(preview.Summary)
	return writer.UpdatePreviewMetadata(ctx, session.ID, title, titleSource, summary)
}

// GetSession 获取会话（Get的别名）
func (m *SessionManager) GetSession(ctx context.Context, sessionID string) (*Session, error) {
	return m.Get(ctx, sessionID)
}

// GetOrCreate 获取或创建会话（如果不存在则自动创建）
func (m *SessionManager) GetOrCreate(ctx context.Context, userID, sessionID string) (*Session, error) {
	if sessionID == "" {
		return m.Create(ctx, userID)
	}

	session, err := m.Get(ctx, sessionID)
	if err == nil {
		return session, nil
	}

	if errors.Is(err, ErrSessionNotFound) || errors.Is(err, ErrSessionExpired) || strings.Contains(err.Error(), "expired") {
		return m.Create(ctx, userID)
	}

	return nil, err
}

// AddMessage 添加消息到会话
func (m *SessionManager) AddMessage(ctx context.Context, sessionID string, message interface{}) error {
	msg, err := coerceMessage(message)
	if err != nil {
		return err
	}

	if appender, ok := m.storage.(SessionStorageHistoryAppender); ok {
		return appender.AddMessageWithLimit(ctx, sessionID, msg, 0)
	}

	if err := m.storage.AddMessage(ctx, sessionID, msg); err != nil {
		return err
	}
	return nil
}

func coerceMessage(message interface{}) (types.Message, error) {
	switch msg := message.(type) {
	case types.Message:
		return msg, nil
	case *types.Message:
		if msg == nil {
			return types.Message{}, fmt.Errorf("message cannot be nil")
		}
		return *msg, nil
	default:
		return types.Message{}, fmt.Errorf("invalid message type: %T", message)
	}
}

// Update 更新会话
func (m *SessionManager) Update(ctx context.Context, session *Session) error {
	if session == nil {
		return fmt.Errorf("session cannot be nil")
	}

	if session.ID == "" {
		return fmt.Errorf("session ID cannot be empty")
	}

	return m.storage.Update(ctx, session)
}

// Close 关闭会话
func (m *SessionManager) Close(ctx context.Context, sessionID string) error {
	if err := m.storage.Close(ctx, sessionID); err != nil {
		return err
	}
	m.closedMu.Lock()
	if m.closedSessions == nil {
		m.closedSessions = make(map[string]struct{})
	}
	_, alreadyClosed := m.closedSessions[sessionID]
	if !alreadyClosed {
		m.closedSessions[sessionID] = struct{}{}
	}
	m.closedMu.Unlock()
	if alreadyClosed {
		return nil
	}
	m.closeHookMu.RLock()
	hook := m.closeHook
	m.closeHookMu.RUnlock()
	if hook != nil {
		if session, err := m.Get(ctx, sessionID); err == nil && session != nil {
			hook(ctx, session)
		}
	}
	return nil
}

// Delete 删除会话
func (m *SessionManager) Delete(ctx context.Context, sessionID string) error {
	if protocol, ok := m.storage.(SessionStoragePurgeProtocol); ok {
		purge, err := protocol.BeginSessionPurge(ctx, sanitizeSessionID(sessionID), "explicit_delete")
		if err != nil {
			return err
		}
		return m.finishSessionPurge(ctx, protocol, purge)
	}
	return m.storage.Delete(ctx, sessionID)
}

func (m *SessionManager) finishSessionPurge(
	ctx context.Context,
	protocol SessionStoragePurgeProtocol,
	purge SessionPurgeRecord,
) error {
	if coordinator := m.sessionPurgeCoordinatorV2(); coordinator != nil {
		if err := coordinator(ctx, purge.SessionID, purge.SessionGeneration, purge.PurgeGeneration); err != nil {
			return err
		}
	} else if coordinator := m.sessionPurgeCoordinator(); coordinator != nil {
		if err := coordinator(ctx, purge.SessionID, purge.Generation); err != nil {
			return err
		}
	} else if purge.MemoryRequired && !purge.MemoryAcknowledged {
		return ErrSessionPurgeCoordinatorUnavailable
	}
	if qualified, ok := protocol.(SessionStoragePurgeProtocolV2); ok {
		if err := qualified.AcknowledgeSessionMemoryPurgeWithGenerations(
			ctx, purge.SessionID, purge.SessionGeneration, purge.PurgeGeneration); err != nil {
			return err
		}
	} else if err := protocol.AcknowledgeSessionMemoryPurge(ctx, purge.SessionID, purge.Generation); err != nil {
		return err
	}
	if qualified, ok := protocol.(SessionStoragePurgeProtocolV2); ok {
		return qualified.CompleteSessionPurgeWithGenerations(
			ctx, purge.SessionID, purge.SessionGeneration, purge.PurgeGeneration)
	}
	return protocol.CompleteSessionPurge(ctx, purge.SessionID, purge.Generation)
}

// ResumePendingSessionPurges replays durable deletion journal entries after
// the memory runtime becomes available. Both sides of the protocol are
// idempotent, so a crash at any phase can be retried safely.
func (m *SessionManager) ResumePendingSessionPurges(ctx context.Context) (int, error) {
	protocol, ok := m.storage.(SessionStoragePurgeProtocol)
	if !ok {
		return 0, nil
	}
	if m.sessionPurgeCoordinator() == nil && m.sessionPurgeCoordinatorV2() == nil {
		return 0, nil
	}
	pending, err := protocol.ListPendingSessionPurges(ctx, sessionCleanupBatchSize)
	if err != nil {
		return 0, err
	}
	completed := 0
	for _, purge := range pending {
		if err := m.finishSessionPurge(ctx, protocol, purge); err != nil {
			return completed, fmt.Errorf("resume session purge %s generation %d: %w",
				purge.SessionID, purge.Generation, err)
		}
		completed++
	}
	return completed, nil
}

// List 列出用户的所有会话
func (m *SessionManager) List(ctx context.Context, userID string) ([]*Session, error) {
	return m.storage.List(ctx, userID)
}

// ListAll returns sessions across every user. It is used by host-level
// invalidations that are not scoped to one user (for example a workspace shell
// settings change).
func (m *SessionManager) ListAll(ctx context.Context, limit, offset int) ([]*Session, error) {
	if m == nil || m.storage == nil {
		return nil, fmt.Errorf("session storage is not configured")
	}
	lister, ok := m.storage.(SessionStorageAllLister)
	if !ok {
		return nil, fmt.Errorf("session storage does not support listing all sessions")
	}
	return lister.ListAll(ctx, limit, offset)
}

func (m *SessionManager) ListMetadataPage(ctx context.Context, userID string, limit, offset int) ([]*Session, error) {
	if pager, ok := m.storage.(SessionStorageMetadataPager); ok {
		return pager.ListMetadataPage(ctx, userID, limit, offset)
	}
	sessions, err := m.storage.List(ctx, userID)
	if err != nil {
		return nil, err
	}
	if offset >= len(sessions) {
		return []*Session{}, nil
	}
	if offset > 0 {
		sessions = sessions[offset:]
	}
	if limit > 0 && len(sessions) > limit {
		sessions = sessions[:limit]
	}
	return sessions, nil
}

// ListActive 列出用户的活跃会话
func (m *SessionManager) ListActive(ctx context.Context, userID string) ([]*Session, error) {
	return m.storage.ListWithState(ctx, userID, StateActive)
}

// ListByTags 列出包含指定标签的会话
func (m *SessionManager) ListByTags(ctx context.Context, userID string, tags []string) ([]*Session, error) {
	if len(tags) == 0 {
		return nil, fmt.Errorf("tags cannot be empty")
	}

	return m.storage.ListByTags(ctx, userID, tags)
}

// GetStatistics 获取用户会话统计
func (m *SessionManager) GetStatistics(ctx context.Context, userID string) (*SessionStatistics, error) {
	return m.storage.GetStatistics(ctx, userID)
}

// GetHistory 获取会话历史
func (m *SessionManager) GetHistory(ctx context.Context, sessionID string, limit int) ([]types.Message, error) {
	page, err := m.GetHistoryPage(ctx, sessionID, 0, limit)
	if err != nil {
		return nil, err
	}
	return page.Messages, nil
}

// GetHistoryPage returns a bounded canonical history page. beforeSeq is an
// exclusive cursor; zero starts from the newest message.
func (m *SessionManager) GetHistoryPage(ctx context.Context, sessionID string, beforeSeq, limit int) (*SessionHistoryPage, error) {
	if pager, ok := m.storage.(SessionStorageHistoryPager); ok {
		page, err := pager.GetMessagePage(ctx, sessionID, beforeSeq, limit)
		if err != nil {
			return nil, err
		}
		return m.ensureHistoryPageIdentities(ctx, sessionID, page)
	}
	if reader, ok := m.storage.(SessionStorageRecentHistoryReader); ok {
		if beforeSeq <= 0 {
			messages, err := reader.GetRecentMessages(ctx, sessionID, limit)
			if err != nil {
				return nil, err
			}
			total, countErr := m.MessageCount(ctx, sessionID)
			if countErr != nil {
				total = len(messages)
			}
			page := buildSessionHistoryPage(messages, total-len(messages)+1, total)
			return m.ensureHistoryPageIdentities(ctx, sessionID, page)
		}
	}
	session, err := m.Get(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if session.EnsureMessageIdentities() {
		_ = m.Update(ctx, session)
	}
	total := session.MessageCount()
	end := total
	if beforeSeq > 0 && beforeSeq <= total+1 {
		end = beforeSeq - 1
	}
	if end < 0 {
		end = 0
	}
	start := 0
	if limit > 0 && end > limit {
		start = end - limit
	}
	history := session.visibleHistory()
	if end > len(history) {
		end = len(history)
	}
	if start > end {
		start = end
	}
	messages := append([]types.Message(nil), history[start:end]...)
	return buildSessionHistoryPage(messages, start+1, total), nil
}

// Backfill legacy selectors without replacing canonical rows, totals or cursors
// with the model's prompt projection. The two have different sequence spaces.
func (m *SessionManager) ensureHistoryPageIdentities(ctx context.Context, sessionID string, page *SessionHistoryPage) (*SessionHistoryPage, error) {
	if page == nil || len(page.Messages) == 0 {
		return page, nil
	}
	needsIdentity := false
	for _, msg := range page.Messages {
		if types.MessageID(msg) == "" {
			needsIdentity = true
			break
		}
	}
	if !needsIdentity {
		return page, nil
	}

	if session, err := m.Get(ctx, sessionID); err == nil && session != nil {
		if aligned := alignedHistoryPageProjection(page, session.visibleHistory()); aligned != nil {
			changed := session.EnsureMessageIdentities()
			for i, source := range aligned {
				row := &page.Messages[i]
				if types.MessageID(*row) == "" {
					if row.Metadata == nil {
						row.Metadata = types.NewMetadata()
					}
					row.Metadata.Set(types.MetadataKeyMessageID, types.MessageID(source))
				}
				StampMessageTurnID(row, types.TurnID(source))
			}
			if changed {
				_ = m.Update(ctx, session)
			}
			return page, nil
		}
	}

	// Compacted, deduplicated or unpositioned pages may have no prompt
	// counterpart. Stamp the page in memory rather than guessing by content.
	_ = types.EnsureHistoryMessageIdentities(page.Messages)
	return page, nil
}

func alignedHistoryPageProjection(page *SessionHistoryPage, history []types.Message) []types.Message {
	if page.FirstSeq < 1 || page.LastSeq > page.Total || page.LastSeq-page.FirstSeq+1 != len(page.Messages) {
		return nil
	}
	// CLI startup may prepend a system prompt to an imported transcript.
	if len(history) == page.Total+1 && strings.EqualFold(history[0].Role, "system") {
		history = history[1:]
	}
	if len(history) != page.Total {
		return nil
	}
	window := history[page.FirstSeq-1 : page.LastSeq]
	for i, row := range page.Messages {
		if row.ToolCallID != window[i].ToolCallID || !transcriptCommitMessageEqual(row, window[i]) {
			return nil
		}
	}
	return window
}

func buildSessionHistoryPage(messages []types.Message, firstSeq, total int) *SessionHistoryPage {
	page := &SessionHistoryPage{Messages: messages, Total: total}
	if len(messages) == 0 {
		return page
	}
	page.FirstSeq = max(firstSeq, 1)
	page.LastSeq = page.FirstSeq + len(messages) - 1
	page.HasMore = page.FirstSeq > 1
	if page.HasMore {
		page.NextBeforeSeq = page.FirstSeq
	}
	return page
}

func (m *SessionManager) MessageCount(ctx context.Context, sessionID string) (int, error) {
	if counter, ok := m.storage.(SessionStorageMessageCounter); ok {
		return counter.MessageCount(ctx, sessionID)
	}
	session, err := m.Get(ctx, sessionID)
	if err != nil {
		return 0, err
	}
	return session.MessageCount(), nil
}

func (m *SessionManager) StreamHistory(ctx context.Context, sessionID string, visit func(seq int, message types.Message) error) error {
	if visit == nil {
		return fmt.Errorf("history visitor cannot be nil")
	}
	if streamer, ok := m.storage.(SessionStorageHistoryStreamer); ok {
		return streamer.StreamMessages(ctx, sessionID, visit)
	}
	session, err := m.Get(ctx, sessionID)
	if err != nil {
		return err
	}
	for index, message := range session.visibleHistory() {
		if err := visit(index+1, message); err != nil {
			return err
		}
	}
	return nil
}

// ClearHistory 清空会话历史
func (m *SessionManager) ClearHistory(ctx context.Context, sessionID string) error {
	// Mark the next turn's SessionStart source before clearing. This must
	// happen for both storage paths (direct message clear and session update).
	if err := m.SetContext(ctx, sessionID, ContextPendingSessionStartSource, "clear"); err != nil {
		return err
	}
	if err := m.SetContext(ctx, sessionID, sessionHookStartedContextKey, nil); err != nil {
		return err
	}
	if clearer, ok := m.storage.(SessionStorageHistoryClearer); ok {
		return clearer.ClearMessages(ctx, sessionID)
	}
	session, err := m.Get(ctx, sessionID)
	if err != nil {
		return err
	}

	session.ClearHistory()
	if !session.PreserveUpdatedAt {
		session.UpdatedAt = time.Now()
	}

	return m.storage.Update(ctx, session)
}

// Archive 归档会话
func (m *SessionManager) Archive(ctx context.Context, sessionID string) error {
	session, err := m.Get(ctx, sessionID)
	if err != nil {
		return err
	}

	session.UpdateState(StateArchived)
	return m.storage.Update(ctx, session)
}

// Activate 激活会话
func (m *SessionManager) Activate(ctx context.Context, sessionID string) error {
	session, err := m.Get(ctx, sessionID)
	if err != nil {
		return err
	}

	session.UpdateState(StateActive)
	return m.storage.Update(ctx, session)
}

// SetTTL 设置会话 TTL
func (m *SessionManager) SetTTL(session *Session, ttl time.Duration) {
	if session == nil {
		return
	}

	session.SetTTL(ttl)
}

// AddTag 为会话添加标签
func (m *SessionManager) AddTag(ctx context.Context, sessionID, tag string) error {
	session, err := m.Get(ctx, sessionID)
	if err != nil {
		return err
	}

	session.AddTag(tag)
	return m.storage.Update(ctx, session)
}

// RemoveTag 从会话移除标签
func (m *SessionManager) RemoveTag(ctx context.Context, sessionID, tag string) error {
	session, err := m.Get(ctx, sessionID)
	if err != nil {
		return err
	}

	session.RemoveTag(tag)
	return m.storage.Update(ctx, session)
}

// AddTags 为会话添加多个标签
func (m *SessionManager) AddTags(ctx context.Context, sessionID string, tags ...string) error {
	session, err := m.Get(ctx, sessionID)
	if err != nil {
		return err
	}

	for _, tag := range tags {
		session.AddTag(tag)
	}
	return m.storage.Update(ctx, session)
}

// UpdateContext 更新会话上下文（SetContext的别名）
func (m *SessionManager) UpdateContext(ctx context.Context, sessionID, key string, value interface{}) error {
	return m.SetContext(ctx, sessionID, key, value)
}

// SetTitle 设置会话标题
func (m *SessionManager) SetTitle(ctx context.Context, sessionID, title string) error {
	session, err := m.Get(ctx, sessionID)
	if err != nil {
		return err
	}

	session.UpdateTitle(title)
	return m.storage.Update(ctx, session)
}

// SetContext 设置会话上下文
func (m *SessionManager) SetContext(ctx context.Context, sessionID, key string, value interface{}) error {
	session, err := m.Get(ctx, sessionID)
	if err != nil {
		return err
	}

	session.SetContext(key, value)
	return m.storage.Update(ctx, session)
}

// startCleanup 启动清理定时器
func (m *SessionManager) startCleanup() {
	if m.config.CleanupInterval <= 0 {
		return
	}

	m.cleanupTicker = time.NewTicker(m.config.CleanupInterval)

	go func() {
		for {
			select {
			case <-m.cleanupTicker.C:
				m.Cleanup()
			case <-m.cleanupStop:
				m.cleanupTicker.Stop()
				return
			}
		}
	}()
}

// startArchive 启动归档定时器
func (m *SessionManager) startArchive() {
	if !m.config.AutoArchive || m.config.CleanupInterval <= 0 {
		return
	}

	m.archiveTicker = time.NewTicker(m.config.CleanupInterval)

	go func() {
		for {
			select {
			case <-m.archiveTicker.C:
				m.ArchiveIdleSessions()
			case <-m.archiveStop:
				m.archiveTicker.Stop()
				return
			}
		}
	}()
}

// Cleanup 清理过期会话
func (m *SessionManager) Cleanup() int {
	ctx := context.Background()

	removed, err := m.CleanupExpired(ctx)
	if err != nil {
		// log error
		return 0
	}

	return removed
}

// CleanupExpired 清理过期会话（Cleanup的别名，带context和返回值）
func (m *SessionManager) CleanupExpired(ctx context.Context) (int, error) {
	after := time.Now().Add(-m.config.TTL)

	if protocol, ok := m.storage.(SessionStoragePurgeProtocol); ok {
		lister, listOK := m.storage.(SessionStorageExpiredLister)
		if !listOK {
			return 0, fmt.Errorf("failed to cleanup expired sessions: storage does not list expired sessions")
		}
		if _, err := m.ResumePendingSessionPurges(ctx); err != nil {
			return 0, fmt.Errorf("failed to resume pending session purges: %w", err)
		}
		now := time.Now()
		removed := 0
		for {
			ids, err := lister.ListExpiredSessionIDs(ctx, now, after, sessionCleanupBatchSize)
			if err != nil {
				return removed, fmt.Errorf("failed to list expired sessions: %w", err)
			}
			if len(ids) == 0 {
				return removed, nil
			}
			deleted := 0
			for _, id := range ids {
				purge, err := protocol.BeginSessionPurge(ctx, id, "ttl_expired")
				if err != nil {
					if errors.Is(err, ErrSessionNotFound) {
						continue
					}
					return removed, fmt.Errorf("failed to fence expired session %s: %w", id, err)
				}
				if err := m.finishSessionPurge(ctx, protocol, purge); err != nil {
					if errors.Is(err, ErrSessionNotFound) {
						continue
					}
					return removed, fmt.Errorf("failed to purge expired session %s: %w", id, err)
				}
				deleted++
			}
			removed += deleted
			if deleted == 0 {
				return removed, fmt.Errorf("%w: no expired session made purge progress", ErrCleanupStalled)
			}
		}
	}
	removed, err := m.storage.Cleanup(ctx, after)
	if err != nil {
		return 0, fmt.Errorf("failed to cleanup expired sessions: %w", err)
	}
	return removed, nil
}

// SessionSearchOptions 会话搜索选项
type SessionSearchOptions struct {
	UserID string       `json:"userId,omitempty" yaml:"userId,omitempty"`
	Tags   []string     `json:"tags,omitempty" yaml:"tags,omitempty"`
	State  SessionState `json:"state,omitempty" yaml:"state,omitempty"`
	Limit  int          `json:"limit,omitempty" yaml:"limit,omitempty"`
	Offset int          `json:"offset,omitempty" yaml:"offset,omitempty"`
}

// SearchSessions 搜索会话
func (m *SessionManager) SearchSessions(ctx context.Context, opts *SessionSearchOptions) ([]*Session, error) {
	if opts == nil {
		opts = &SessionSearchOptions{}
	}

	var sessions []*Session
	var err error

	// 按用户ID筛选
	if opts.UserID != "" {
		sessions, err = m.storage.List(ctx, opts.UserID)
		if err != nil {
			return nil, fmt.Errorf("failed to list sessions: %w", err)
		}
	} else {
		listAller, ok := m.storage.(SessionStorageAllLister)
		if !ok {
			return nil, fmt.Errorf("storage does not support listing all sessions")
		}
		sessions, err = listAller.ListAll(ctx, 0, 0)
		if err != nil {
			return nil, fmt.Errorf("failed to list sessions: %w", err)
		}
	}

	// 按状态筛选
	if opts.State != "" {
		var filtered []*Session
		for _, session := range sessions {
			if session.State == opts.State {
				filtered = append(filtered, session)
			}
		}
		sessions = filtered
	}

	// 按标签筛选（AND逻辑）
	if len(opts.Tags) > 0 {
		var filtered []*Session
		for _, session := range sessions {
			hasAllTags := true
			for _, tag := range opts.Tags {
				if !session.HasTag(tag) {
					hasAllTags = false
					break
				}
			}
			if hasAllTags {
				filtered = append(filtered, session)
			}
		}
		sessions = filtered
	}

	// 应用分页
	if opts.Offset > 0 || opts.Limit > 0 {
		if opts.Offset >= len(sessions) {
			return []*Session{}, nil
		}
		end := opts.Offset + opts.Limit
		if end > len(sessions) || opts.Limit == 0 {
			end = len(sessions)
		}
		sessions = sessions[opts.Offset:end]
	}

	return sessions, nil
}

// GetLatest 获取用户最近更新的会话
func (m *SessionManager) GetLatest(ctx context.Context, userID string) (*Session, error) {
	sessions, err := m.ListMetadataPage(ctx, userID, 1, 0)
	if err != nil {
		return nil, err
	}
	if len(sessions) == 0 {
		return nil, ErrSessionNotFound
	}
	return m.Get(ctx, sessions[0].ID)
}

// ListPreviews 列出会话预览信息
func (m *SessionManager) ListPreviews(ctx context.Context, userID string, limit, offset int) ([]*SessionPreview, error) {
	if lister, ok := m.storage.(SessionStoragePreviewLister); ok {
		return lister.ListPreviews(ctx, userID, limit, offset)
	}
	sessions, err := m.List(ctx, userID)
	if err != nil {
		return nil, err
	}

	if offset > 0 {
		if offset >= len(sessions) {
			return []*SessionPreview{}, nil
		}
		sessions = sessions[offset:]
	}
	if limit > 0 && limit < len(sessions) {
		sessions = sessions[:limit]
	}

	previews := make([]*SessionPreview, 0, len(sessions))
	for _, session := range sessions {
		if session == nil {
			continue
		}
		previews = append(previews, session.BuildPreview())
	}
	return previews, nil
}

// ArchiveSession 归档会话（Archive的别名）
func (m *SessionManager) ArchiveSession(ctx context.Context, sessionID string) error {
	return m.Archive(ctx, sessionID)
}

// ArchiveIdleSessions 归档空闲会话
func (m *SessionManager) ArchiveIdleSessions() {
	ctx := context.Background()
	idleThreshold := time.Now().Add(-m.config.IdleTimeout)
	if archiver, ok := m.storage.(SessionStorageIdleArchiver); ok {
		_, _ = archiver.ArchiveIdleSessions(ctx, idleThreshold, 128)
		return
	}

	listAller, ok := m.storage.(SessionStorageAllLister)
	if !ok {
		return
	}
	sessions, err := listAller.ListAll(ctx, 0, 0)
	if err != nil {
		return
	}

	for _, session := range sessions {
		if session.State == StateActive && session.UpdatedAt.Before(idleThreshold) {
			// The idle transition is maintenance, not user activity. Preserve
			// UpdatedAt so a sweep cannot jump the session to the top of
			// recency-sorted lists; the store's Update path would otherwise
			// stamp "now" on every storage backend.
			session.PreserveUpdatedAt = true
			session.UpdateState(StateIdle)
			_ = m.storage.Update(ctx, session)
			session.PreserveUpdatedAt = false
		}
	}
}

// Stop 停止管理器（停止定时器）
func (m *SessionManager) Stop() {
	m.stopOnce.Do(func() {
		if m.cleanupTicker != nil {
			close(m.cleanupStop)
		}

		if m.archiveTicker != nil {
			close(m.archiveStop)
		}

		if closer, ok := m.storage.(SessionStorageCloser); ok {
			_ = closer.CloseStorage()
		}
	})
}

// GetConfig 获取配置
func (m *SessionManager) GetConfig() *SessionManagerConfig {
	return m.config
}

// SetConfig 设置配置
func (m *SessionManager) SetConfig(config *SessionManagerConfig) {
	m.config = config
}

// GetStorage 获取存储实现
func (m *SessionManager) GetStorage() SessionStorage {
	return m.storage
}
