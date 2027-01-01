package chat

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/tokenestimate"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// SessionState 会话状态
type SessionState string

const (
	StateActive   SessionState = "active"
	StateIdle     SessionState = "idle"
	StateClosed   SessionState = "closed"
	StateArchived SessionState = "archived"
)

const (
	sessionTitleLimit         = 48
	sessionSummaryLimit       = 120
	sessionTitleSourceDerived = "derived"
	sessionTitleSourceManual  = "manual"
	sessionTitleSourceCompact = "compact"

	// Compact lineage is stored on Metadata.Context so it survives persistence
	// without a schema migration. Compact currently rewrites history in place
	// (same session ID); these keys still record parent linkage + generation so
	// multi-round compact titles chain to the original root title.
	ContextCompactRootTitle       = "compact_root_title"
	ContextCompactParentSessionID = "compact_parent_session_id"
	ContextCompactRootSessionID   = "compact_root_session_id"
	ContextCompactGeneration      = "compact_generation"
	ContextCompactSourceSessionID = "compact_source_session_id"
	// ContextCompactBoundary 是最近一次 compaction checkpoint 的权威边界快照
	// （metadata context 持久化，无需 schema 迁移）。checkpoint 摘要只可靠地
	// 存在于 prompt 投影（session_prompt_messages）；投影损坏/legacy 重建时
	// 标记会丢，恢复端（CLI resume / runtime-server）需要 canonical 层权威
	// 边界兜底。由 SQLite 存储在每次写入时从装载的 history 镜像（见
	// sqlite_storage.go syncCompactBoundaryContext）。
	ContextCompactBoundary = "compact_boundary"
)

// SessionMetadata 会话元数据
type SessionMetadata struct {
	Tags        []string               `json:"tags" yaml:"tags"`
	Title       string                 `json:"title" yaml:"title"`
	TitleSource string                 `json:"titleSource,omitempty" yaml:"titleSource,omitempty"`
	Summary     string                 `json:"summary" yaml:"summary"`
	TotalTurns  int                    `json:"totalTurns" yaml:"totalTurns"`
	LastAgent   string                 `json:"lastAgent" yaml:"lastAgent"`
	LastSkill   string                 `json:"lastSkill" yaml:"lastSkill"`
	LastModel   string                 `json:"lastModel" yaml:"lastModel"`
	CreatedBy   string                 `json:"createdBy" yaml:"createdBy"`
	Context     map[string]interface{} `json:"context" yaml:"context"`
	// Storage-owned. Local appends and prompt rewrites never advance these.
	// HistoryFloor rejects even ordinary display syncs predating a deletion.
	HistoryRevision int64 `json:"historyRevision,omitempty" yaml:"-"`
	HistoryFloor    int64 `json:"historyFloor,omitempty" yaml:"-"`
}

// Session 用户会话
type Session struct {
	ID     string `json:"id" yaml:"id"`
	UserID string `json:"userId" yaml:"userId"`
	// SessionGeneration is the durable canonical incarnation token. It is
	// intentionally not part of the public session payload: memory/runtime
	// producers use it as an internal isolation fence.
	SessionGeneration     int64           `json:"-" yaml:"-"`
	State                 SessionState    `json:"state" yaml:"state"`
	History               []types.Message `json:"history" yaml:"history"`
	HeadOffset            int             `json:"headOffset,omitempty" yaml:"headOffset,omitempty"`
	CanonicalMessageCount int             `json:"canonicalMessageCount,omitempty" yaml:"canonicalMessageCount,omitempty"`
	Metadata              SessionMetadata `json:"metadata" yaml:"metadata"`
	CreatedAt             time.Time       `json:"createdAt" yaml:"createdAt"`
	UpdatedAt             time.Time       `json:"updatedAt" yaml:"updatedAt"`
	ExpiresAt             *time.Time      `json:"expiresAt,omitempty" yaml:"expiresAt,omitempty"`

	// LastActivityAt is the user-visible conversation activity time. SQLite
	// populates it from the newest canonical message row; other backends may
	// leave it zero and fall back to UpdatedAt via ActivityAt. It is transient:
	// maintenance updates (idle sweeps, metadata syncs) must not move it.
	LastActivityAt time.Time `json:"-" yaml:"-"`

	// PreserveUpdatedAt 是瞬态标志（不持久化）：置为 true 时，本会话的
	// UpdatedAt 不会被各 mutator 和存储层 Save/Update 强制刷新。
	// 仅用于"纯切换/恢复"路径（如 /resume、/load），避免仅仅查看一个会话
	// 就把它的"最近更新时间"顶到当前，导致排序位置跳动。
	PreserveUpdatedAt bool `json:"-" yaml:"-"`

	// HistoryLoaded distinguishes a metadata-only listing result from an
	// intentionally empty prompt projection. It is never serialized.
	HistoryLoaded           bool `json:"-" yaml:"-"`
	MetadataHasConversation bool `json:"metadataHasConversation,omitempty" yaml:"-"`

	// HistoryTruncated is a transient flag (never persisted) declaring that the
	// in-memory history was *deliberately* shortened by a rewind path
	// (backtrack, checkpoint restore). Storage may then physically delete the
	// canonical rows behind the new history. Without it a shorter history is
	// indistinguishable from a stale window that raced a concurrent persist, and
	// the removed messages stay in session_messages — resurrecting on the next
	// GET /history or Load. It only applies to the next successful Update.
	HistoryTruncated bool `json:"-" yaml:"-"`
	withdrawPrompt   bool

	// HistoryReplaced is a transient flag (never persisted) declaring that the
	// in-memory history is a deliberate compaction replacement (summary +
	// retained tail) rather than a stale/shorter window of the canonical
	// transcript. Storage replaces the prompt projection with the
	// caller-supplied history verbatim and must not rebuild it from the
	// canonical transcript: the canonical log is append-only for compactions
	// (see truncateCanonicalToHistoryTx), so a canonical rebuild would
	// resurrect pre-compaction messages and re-send them after the next
	// restore. One-shot: cleared after the next successful Update.
	HistoryReplaced bool `json:"-" yaml:"-"`

	// compactionTranscript is the immutable pre-replacement window for one
	// storage write. It includes any rows skipped by checkpoint throttling.
	// Only the compacted History is a prompt, never this slice.
	compactionTranscript []types.Message
	// Frozen before staging a replacement or a direct provider reply. The
	// candidate's own history length is not evidence of its source revision.
	writeSource *windowSource

	// HistoryTruncateAnchor identifies the visible-history message at which a
	// deliberate rewind cuts the canonical transcript. It is only meaningful
	// together with HistoryTruncated. A compacted prompt projection starts with
	// a summary that does not exist in session_messages, so the caller's shorter
	// history is not an exact canonical prefix; the stable message identity is
	// then the only safe way to map the rewind onto the append-only transcript.
	// HistoryTruncateKeepAnchor keeps that row and deletes everything after it.
	// Never serialized; one-shot cleared after the next successful Update.
	HistoryTruncateAnchor      *types.Message `json:"-" yaml:"-"`
	HistoryTruncateKeepAnchor  bool           `json:"-" yaml:"-"`
	HistoryTruncateSearchLimit int            `json:"-" yaml:"-"`
}

// SessionPreview 会话预览信息
type SessionPreview struct {
	ID           string       `json:"id" yaml:"id"`
	UserID       string       `json:"userId" yaml:"userId"`
	State        SessionState `json:"state" yaml:"state"`
	Title        string       `json:"title,omitempty" yaml:"title,omitempty"`
	Summary      string       `json:"summary,omitempty" yaml:"summary,omitempty"`
	MessageCount int          `json:"messageCount" yaml:"messageCount"`
	CreatedAt    time.Time    `json:"createdAt" yaml:"createdAt"`
	UpdatedAt    time.Time    `json:"updatedAt" yaml:"updatedAt"`
	// LastActivityAt is the last conversational activity time. UpdatedAt stays
	// the persisted row-modification time for diagnostics and TTL decisions.
	LastActivityAt time.Time `json:"lastActivityAt,omitempty" yaml:"lastActivityAt,omitempty"`
	Tags           []string  `json:"tags,omitempty" yaml:"tags,omitempty"`
}

// NewSession 创建新会话
func NewSession(userID string) *Session {
	now := time.Now()

	return &Session{
		ID:            generateSessionID(),
		UserID:        userID,
		State:         StateActive,
		History:       make([]types.Message, 0),
		HeadOffset:    0,
		HistoryLoaded: true,
		Metadata: SessionMetadata{
			Tags:       []string{},
			TotalTurns: 0,
			Context:    make(map[string]interface{}),
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

// ActivityAt reports the user-visible last activity time. It deliberately
// prefers the read-time derived LastActivityAt so row maintenance (idle sweep,
// metadata sync, tag/title edits) cannot move a session to the top of the list.
// Backends that do not derive it fall back to the legacy UpdatedAt value.
func (s *Session) ActivityAt() time.Time {
	if s == nil {
		return time.Time{}
	}
	if !s.LastActivityAt.IsZero() {
		return s.LastActivityAt
	}
	return s.UpdatedAt
}

// ActivityAt is the preview-side counterpart of Session.ActivityAt.
func (p *SessionPreview) ActivityAt() time.Time {
	if p == nil {
		return time.Time{}
	}
	if !p.LastActivityAt.IsZero() {
		return p.LastActivityAt
	}
	return p.UpdatedAt
}

// AddMessage 添加消息到会话
func (s *Session) AddMessage(msg types.Message) {
	prevTurnID := ""
	if len(s.History) > 0 {
		prevTurnID = types.TurnID(s.History[len(s.History)-1])
	}
	_ = types.EnsureMessageIdentity(&msg, prevTurnID)

	prevLen := len(s.History)
	if s.CanonicalMessageCount < prevLen {
		s.CanonicalMessageCount = prevLen
	}
	s.History = append(s.History, msg)
	s.HistoryLoaded = true
	s.CanonicalMessageCount++
	if !strings.EqualFold(strings.TrimSpace(msg.Role), "system") {
		s.LastActivityAt = time.Now()
	}
	if s.HeadOffset > 0 {
		if s.HeadOffset < prevLen {
			s.HeadOffset++
		} else {
			s.HeadOffset = len(s.History)
		}
	}
	if !s.PreserveUpdatedAt {
		s.UpdatedAt = time.Now()
	}

	// 更新元数据
	s.updateMetadata(msg)
	s.refreshDerivedMetadata()
}

// StampMessageTurnID 把调用方已知的回合身份盖到消息上。
//
// 背景（2026-10-14）：会话历史与 runtime 事件流的 turn 身份曾长期分裂——
// runtime 事件用 handler 采纳的客户端 turn id，而 user 消息落库时无人盖章，
// EnsureMessageIdentity 只好自造 turn_<uuid>，后续 assistant/tool 行按
// 「继承最近前驱」跟进自造 id。前端 mapSessionHistoryToMessages 按
// runtimeTurnId === anchorTurnId 匹配实时占位与历史投影，两个 id 空间不同时
// 匹配必然落空（现场表现为迟到工具行整块垫在结论正文后面）。
//
// 语义与 EnsureMessageIdentity 一致：消息已带 turn_id 时不覆盖（caller 盖章
// 是「补缺」而不是「改写」）；空 turnID 是 no-op，调用方无需预判。
// 返回是否写入了 metadata（与 EnsureMessageIdentity 的 changed 口径一致）。
func StampMessageTurnID(msg *types.Message, turnID string) bool {
	if msg == nil {
		return false
	}
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		return false
	}
	if existing := types.TurnID(*msg); existing != "" {
		return false
	}
	if msg.Metadata == nil {
		msg.Metadata = types.NewMetadata()
	}
	msg.Metadata.Set(types.MetadataKeyTurnID, turnID)
	return true
}

// GetRecentMessages 获取最近的 n 条消息
func (s *Session) GetRecentMessages(n int) []types.Message {
	if n <= 0 {
		return []types.Message{}
	}
	history := s.visibleHistory()
	if len(history) <= n {
		return append([]types.Message(nil), history...)
	}
	return append([]types.Message(nil), history[len(history)-n:]...)
}

// GetMessages 获取所有消息
func (s *Session) GetMessages() []types.Message {
	history := s.visibleHistory()
	return append([]types.Message(nil), history...)
}

// ClearHistory 清空历史消息
func (s *Session) ClearHistory() {
	s.ClearHistoryReplaced()
	s.History = make([]types.Message, 0)
	s.HeadOffset = 0
	s.CanonicalMessageCount = 0
	s.HistoryLoaded = true
	if !s.PreserveUpdatedAt {
		s.UpdatedAt = time.Now()
	}
	s.Metadata.TotalTurns = 0
	s.Metadata.Summary = ""
	s.advanceWindow(nil)
	// The next turn should emit SessionStart with source=clear.
	s.SetContext(ContextPendingSessionStartSource, "clear")
	s.SetContext(sessionHookStartedContextKey, nil)
}

func (s *Session) RequestProgress() historyguard.RequestProgress {
	return historyguard.DecodeRequestProgress(s.ID, s.Metadata.Context[historyguard.RequestProgressKey])
}

// AdoptHistoryCommit synchronizes a successful cloned checkpoint without
// replacing the history still owned by the running loop.
func (s *Session) AdoptHistoryCommit(from *Session) {
	s.CanonicalMessageCount = from.CanonicalMessageCount
	s.Metadata.HistoryRevision = from.Metadata.HistoryRevision
	s.Metadata.HistoryFloor = from.Metadata.HistoryFloor
	s.SessionGeneration = from.SessionGeneration
}

// ReplaceHistory 替换会话历史
func (s *Session) ReplaceHistory(messages []types.Message) {
	if len(messages) == 0 {
		s.ClearHistory()
		return
	}

	cloned := make([]types.Message, len(messages))
	for i, msg := range messages {
		cloned[i] = *msg.Clone()
	}
	// P4（session-message-identity-protocol-20261017）：热路径 substance 继承
	// （InheritMessageIdentitiesBeforeNewTurns）已退役——P1/P2 落地后消息在创建
	// 处即获得身份（builder GrantMessage / AddMessage 铸造），rebuilt 窗口的行
	// 自带 id；无 id 行只存在于 P4 前的历史快照（已由 backfill-identities 补齐，
	// 完成率 100%）。EnsureHistoryMessageIdentities 保留：为「仍无 id」的兜底
	// 行铸造身份，保障存量 replay 窗口可对齐；其对无 id 行的铸造与协议一致
	// （缺失才铸，已带 id 不覆盖）。压缩/重建窗口若出现整段无 id 的行，
	// observeIdentityMissing 的计数会非零——那是显式观测信号，不再静默继承。
	_ = types.EnsureHistoryMessageIdentities(cloned)

	s.History = cloned
	s.HistoryLoaded = true
	if len(cloned) > s.CanonicalMessageCount {
		s.CanonicalMessageCount = len(cloned)
	}
	if s.HeadOffset > 0 {
		if s.HeadOffset > len(s.History) {
			s.HeadOffset = len(s.History)
		}
	}
	if !s.PreserveUpdatedAt {
		s.UpdatedAt = time.Now()
	}
	s.refreshDerivedMetadata()
}

// MarkHistoryTruncated declares that the current in-memory history supersedes
// the stored transcript and that the canonical rows behind it were deliberately
// removed. Only rewind paths (backtrack, checkpoint restore) may call this: the
// storage layer deletes rows only when the shorter history is an exact prefix
// of the stored transcript, so an accidental call cannot drop unrelated turns.
func (s *Session) MarkHistoryTruncated() {
	if s == nil {
		return
	}
	s.HistoryTruncated = true
}

// MarkHistoryTruncatedAt declares a deliberate rewind whose canonical cutoff is
// identified by anchor rather than by an exact prefix. This is required for a
// compacted prompt projection (summary + retained tail), which is not a prefix
// of the append-only canonical transcript. searchLimit bounds the canonical
// tail scan used to locate the anchor row.
func (s *Session) MarkHistoryTruncatedAt(anchor types.Message, keepAnchor bool, searchLimit int) {
	if s == nil {
		return
	}
	s.HistoryTruncated = true
	cloned := *anchor.Clone()
	s.HistoryTruncateAnchor = &cloned
	s.HistoryTruncateKeepAnchor = keepAnchor
	if searchLimit < 0 {
		searchLimit = 0
	}
	s.HistoryTruncateSearchLimit = searchLimit
}

// MarkHistoryReplaced declares that the current in-memory history is a
// deliberate compaction replacement (summary + retained tail). Only
// model-driven compaction paths (pre-turn / mid-turn auto compact, explicit
// actor compaction) may call this; the storage layer then persists the
// replacement verbatim instead of rebuilding the projection from the
// append-only canonical transcript.
func (s *Session) MarkHistoryReplaced() {
	if s == nil {
		return
	}
	s.HistoryReplaced = true
}

// ClearHistoryReplaced consumes the one-shot replacement flag after the
// replacement has been persisted, so a later ordinary sync cannot keep
// re-asserting a stale history as authoritative.
func (s *Session) ClearHistoryReplaced() {
	if s == nil {
		return
	}
	s.HistoryReplaced = false
	s.compactionTranscript = nil
	s.writeSource = nil
}

// EnsureMessageIdentities backfills stable message_id / turn_id on loaded history.
// Returns true when metadata was written (caller should persist when durable).
func (s *Session) EnsureMessageIdentities() bool {
	if s == nil || len(s.History) == 0 {
		return false
	}
	return types.EnsureHistoryMessageIdentities(s.History)
}

// AddTag 添加标签
func (s *Session) AddTag(tag string) {
	for _, t := range s.Metadata.Tags {
		if t == tag {
			return
		}
	}
	s.Metadata.Tags = append(s.Metadata.Tags, tag)
	if !s.PreserveUpdatedAt {
		s.UpdatedAt = time.Now()
	}
}

// AddTags 添加多个标签
func (s *Session) AddTags(tags ...string) {
	for _, tag := range tags {
		s.AddTag(tag)
	}
}

// HasTag 检查是否有指定标签
func (s *Session) HasTag(tag string) bool {
	for _, t := range s.Metadata.Tags {
		if t == tag {
			return true
		}
	}
	return false
}

// RemoveTag 移除标签
func (s *Session) RemoveTag(tag string) {
	var tags []string
	for _, t := range s.Metadata.Tags {
		if t != tag {
			tags = append(tags, t)
		}
	}
	s.Metadata.Tags = tags
	if !s.PreserveUpdatedAt {
		s.UpdatedAt = time.Now()
	}
}

// SetTTL 设置会话生存时间
func (s *Session) SetTTL(ttl time.Duration) {
	expiresAt := time.Now().Add(ttl)
	s.ExpiresAt = &expiresAt
	if !s.PreserveUpdatedAt {
		s.UpdatedAt = time.Now()
	}
}

// SetContext 设置上下文
func (s *Session) SetContext(key string, value interface{}) {
	if s.Metadata.Context == nil {
		s.Metadata.Context = make(map[string]interface{})
	}
	s.Metadata.Context[key] = value
	if !s.PreserveUpdatedAt {
		s.UpdatedAt = time.Now()
	}
}

// GetContext 获取上下文
func (s *Session) GetContext(key string) (interface{}, bool) {
	if s.Metadata.Context == nil {
		return nil, false
	}
	value, exists := s.Metadata.Context[key]
	return value, exists
}

// UpdateState 更新会话状态
func (s *Session) UpdateState(state SessionState) {
	s.State = state
	if !s.PreserveUpdatedAt {
		s.UpdatedAt = time.Now()
	}

	// 如果关闭或归档，设置过期时间
	if state == StateClosed || state == StateArchived {
		expiresAt := time.Now().Add(30 * 24 * time.Hour) // 30天后过期
		s.ExpiresAt = &expiresAt
	}
}

// IsActive 检查会话是否活跃
func (s *Session) IsActive() bool {
	if s.State != StateActive {
		return false
	}

	if s.ExpiresAt != nil && time.Now().After(*s.ExpiresAt) {
		return false
	}

	return true
}

// UpdateTitle 更新会话标题
func (s *Session) UpdateTitle(title string) {
	s.Metadata.Title = strings.TrimSpace(title)
	s.Metadata.TitleSource = sessionTitleSourceManual
	if !s.PreserveUpdatedAt {
		s.UpdatedAt = time.Now()
	}
}

// CompactRootTitleCandidate returns the title that multi-round compact should
// inherit. Call this before ReplaceHistory so compaction summary text does not
// become the new root title.
func (s *Session) CompactRootTitleCandidate() string {
	if s == nil {
		return ""
	}
	if root := strings.TrimSpace(contextStringValue(s.Metadata.Context, ContextCompactRootTitle)); root != "" {
		return root
	}
	title := strings.TrimSpace(s.Metadata.Title)
	if title == "" {
		title = strings.TrimSpace(s.effectiveTitle())
	}
	return stripCompactTitleMarker(title)
}

// ApplyCompactTitleLineage records compact parent/root linkage + generation for
// diagnostics. It intentionally does NOT rewrite the display title: compaction
// is a model-context operation and must never change what the user sees as the
// session title. Legacy titles that already embed the old " · compact #N"
// marker are repaired to their root title. parentSessionID is the session that
// was compacted to produce the current history (usually the same ID when
// compact rewrites in place). rootTitleHint should be captured before history
// rewrite (see CompactRootTitleCandidate); when empty, existing lineage context
// or the current title is used.
func (s *Session) ApplyCompactTitleLineage(parentSessionID, rootTitleHint string) {
	if s == nil {
		return
	}

	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		parentSessionID = strings.TrimSpace(s.ID)
	}

	rootTitle := strings.TrimSpace(contextStringValue(s.Metadata.Context, ContextCompactRootTitle))
	rootSessionID := strings.TrimSpace(contextStringValue(s.Metadata.Context, ContextCompactRootSessionID))
	generation := contextIntValue(s.Metadata.Context, ContextCompactGeneration)

	if rootTitle == "" {
		rootTitle = strings.TrimSpace(rootTitleHint)
	}
	if rootTitle == "" {
		rootTitle = strings.TrimSpace(s.Metadata.Title)
		if rootTitle == "" {
			rootTitle = strings.TrimSpace(s.effectiveTitle())
		}
	}
	rootTitle = stripCompactTitleMarker(rootTitle)
	if rootTitle == "" {
		rootTitle = "(untitled)"
	}
	if rootSessionID == "" {
		rootSessionID = parentSessionID
		if rootSessionID == "" {
			rootSessionID = strings.TrimSpace(s.ID)
		}
	}
	if generation < 0 {
		generation = 0
	}
	generation++

	// Compaction never rewrites the user-visible title. Repair legacy titles
	// that still embed the old " · compact #N" marker (manual titles are left
	// untouched so a user-typed marker survives).
	if !protectedSessionTitle(s.Metadata.TitleSource) {
		if cleaned, changed := repairCompactTitleMarker(strings.TrimSpace(s.Metadata.Title)); changed {
			s.Metadata.Title = cleaned
			if s.Metadata.TitleSource == sessionTitleSourceCompact {
				s.Metadata.TitleSource = sessionTitleSourceDerived
			}
		}
	}
	s.SetContext(ContextCompactRootTitle, rootTitle)
	s.SetContext(ContextCompactRootSessionID, rootSessionID)
	s.SetContext(ContextCompactParentSessionID, parentSessionID)
	s.SetContext(ContextCompactSourceSessionID, parentSessionID)
	s.SetContext(ContextCompactGeneration, generation)
	if !s.PreserveUpdatedAt {
		s.UpdatedAt = time.Now()
	}
}

// repairCompactTitleMarker strips a legacy " · compact #N" marker from a title
// and reports whether the title changed. Compaction no longer edits titles, so
// any marker found in persisted data is legacy and can be safely removed.
func repairCompactTitleMarker(title string) (string, bool) {
	cleaned := stripCompactTitleMarker(strings.TrimSpace(title))
	if cleaned == title {
		return title, false
	}
	if cleaned == "" {
		cleaned = "(untitled)"
	}
	return cleaned, true
}

func formatCompactChildTitle(rootTitle string, generation int) string {
	rootTitle = strings.TrimSpace(rootTitle)
	if rootTitle == "" {
		rootTitle = "(untitled)"
	}
	if generation < 1 {
		generation = 1
	}
	return rootTitle + " · compact #" + itoaCompactGeneration(generation)
}

func stripCompactTitleMarker(title string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		return ""
	}
	const marker = " · compact #"
	if idx := strings.LastIndex(title, marker); idx >= 0 {
		// Only strip a trailing marker with a generation suffix.
		suffix := title[idx+len(marker):]
		if isCompactGenerationSuffix(suffix) {
			return strings.TrimSpace(title[:idx])
		}
	}
	return title
}

func isCompactGenerationSuffix(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func itoaCompactGeneration(n int) string {
	if n <= 0 {
		return "0"
	}
	// Avoid importing strconv solely for this small helper on the hot title path.
	const digits = "0123456789"
	if n < 10 {
		return digits[n : n+1]
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = digits[n%10]
		n /= 10
	}
	return string(buf[i:])
}

func contextStringValue(ctx map[string]interface{}, key string) string {
	if ctx == nil {
		return ""
	}
	raw, ok := ctx[key]
	if !ok || raw == nil {
		return ""
	}
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case fmt.Stringer:
		return strings.TrimSpace(v.String())
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func contextIntValue(ctx map[string]interface{}, key string) int {
	if ctx == nil {
		return 0
	}
	raw, ok := ctx[key]
	if !ok || raw == nil {
		return 0
	}
	switch v := raw.(type) {
	case int:
		return v
	case int32:
		return int(v)
	case int64:
		return int(v)
	case float32:
		return int(v)
	case float64:
		return int(v)
	case string:
		n := 0
		for _, r := range strings.TrimSpace(v) {
			if r < '0' || r > '9' {
				return 0
			}
			n = n*10 + int(r-'0')
		}
		return n
	default:
		return 0
	}
}

type sessionTitleStateSnapshot struct {
	Title       string
	TitleSource string
	RootTitle   string
	RootID      string
	ParentID    string
	SourceID    string
	Generation  interface{}
	HasRoot     bool
	HasRootID   bool
	HasParent   bool
	HasSource   bool
	HasGen      bool
}

func snapshotSessionTitleState(session *Session) sessionTitleStateSnapshot {
	if session == nil {
		return sessionTitleStateSnapshot{}
	}
	snap := sessionTitleStateSnapshot{
		Title:       session.Metadata.Title,
		TitleSource: session.Metadata.TitleSource,
	}
	if session.Metadata.Context == nil {
		return snap
	}
	if v, ok := session.Metadata.Context[ContextCompactRootTitle]; ok {
		snap.HasRoot = true
		snap.RootTitle = contextStringValue(session.Metadata.Context, ContextCompactRootTitle)
		_ = v
	}
	if _, ok := session.Metadata.Context[ContextCompactRootSessionID]; ok {
		snap.HasRootID = true
		snap.RootID = contextStringValue(session.Metadata.Context, ContextCompactRootSessionID)
	}
	if _, ok := session.Metadata.Context[ContextCompactParentSessionID]; ok {
		snap.HasParent = true
		snap.ParentID = contextStringValue(session.Metadata.Context, ContextCompactParentSessionID)
	}
	if _, ok := session.Metadata.Context[ContextCompactSourceSessionID]; ok {
		snap.HasSource = true
		snap.SourceID = contextStringValue(session.Metadata.Context, ContextCompactSourceSessionID)
	}
	if v, ok := session.Metadata.Context[ContextCompactGeneration]; ok {
		snap.HasGen = true
		snap.Generation = v
	}
	return snap
}

func restoreSessionTitleState(session *Session, snap sessionTitleStateSnapshot) {
	if session == nil {
		return
	}
	session.Metadata.Title = snap.Title
	session.Metadata.TitleSource = snap.TitleSource
	if session.Metadata.Context == nil {
		if !snap.HasRoot && !snap.HasRootID && !snap.HasParent && !snap.HasSource && !snap.HasGen {
			return
		}
		session.Metadata.Context = make(map[string]interface{})
	}
	restoreContextValue(session.Metadata.Context, ContextCompactRootTitle, snap.RootTitle, snap.HasRoot)
	restoreContextValue(session.Metadata.Context, ContextCompactRootSessionID, snap.RootID, snap.HasRootID)
	restoreContextValue(session.Metadata.Context, ContextCompactParentSessionID, snap.ParentID, snap.HasParent)
	restoreContextValue(session.Metadata.Context, ContextCompactSourceSessionID, snap.SourceID, snap.HasSource)
	if snap.HasGen {
		session.Metadata.Context[ContextCompactGeneration] = snap.Generation
	} else {
		delete(session.Metadata.Context, ContextCompactGeneration)
	}
}

func restoreContextValue(ctx map[string]interface{}, key, value string, present bool) {
	if ctx == nil {
		return
	}
	if present {
		ctx[key] = value
		return
	}
	delete(ctx, key)
}

// LastMessage 返回最后一条消息
func (s *Session) LastMessage() *types.Message {
	history := s.visibleHistory()
	if len(history) == 0 {
		return nil
	}
	return history[len(history)-1].Clone()
}

// SessionID 返回会话 ID，供 runtime 通过接口解耦访问。
func (s *Session) SessionID() string {
	if s == nil {
		return ""
	}
	return s.ID
}

// MessageCount 返回消息数量
func (s *Session) MessageCount() int {
	if s == nil {
		return 0
	}
	if s.CanonicalMessageCount > len(s.visibleHistory()) {
		return s.CanonicalMessageCount
	}
	return len(s.visibleHistory())
}

// BuildPreview 构建会话预览
func (s *Session) BuildPreview() *SessionPreview {
	if s == nil {
		return nil
	}

	title := s.effectiveTitle()

	summary := strings.TrimSpace(s.Metadata.Summary)
	if summary == "" {
		summary = summarizeSessionText(s.lastContent(), sessionSummaryLimit)
	}

	preview := &SessionPreview{
		ID:             s.ID,
		UserID:         s.UserID,
		State:          s.State,
		Title:          title,
		Summary:        summary,
		MessageCount:   s.MessageCount(),
		CreatedAt:      s.CreatedAt,
		UpdatedAt:      s.UpdatedAt,
		LastActivityAt: s.ActivityAt(),
	}
	if len(s.Metadata.Tags) > 0 {
		preview.Tags = append([]string(nil), s.Metadata.Tags...)
	}
	return preview
}

// PreviewNeedsHistory 报告 BuildPreview 是否会读取消息历史来渲染标题/摘要。
//
// 只读元数据的列表路径（Web 侧栏、分页选择器）用它决定是否需要为这一行回退
// 到完整加载：元数据已带标题与摘要时，BuildPreview 完全不碰历史，可以零 Load
// 渲染；标题为空（需从消息派生）或摘要为空（需从最后一条消息生成）时才需要
// 历史。判定必须与 BuildPreview/effectiveTitle 的实际取值路径一致，否则列表
// 会渲染出与完整加载不同的标题/摘要。
//
// HistoryLoaded=true 的会话（内存中的当前会话）恒为 false：历史已在内存里，
// 无需任何读取。
func (s *Session) PreviewNeedsHistory() bool {
	if s == nil {
		return true
	}
	if s.HistoryLoaded {
		return false
	}
	// 摘要为空时 BuildPreview 会回退到 lastContent()（需要历史）。
	if strings.TrimSpace(s.Metadata.Summary) == "" {
		return true
	}

	title := strings.TrimSpace(s.Metadata.Title)
	titleSource := strings.TrimSpace(s.Metadata.TitleSource)
	// manual 标题恒返回存储值；compact 标题恒返回（修复标记后的）存储值：
	// 两条路径都不会回退到 derivedTitle()。
	if protectedSessionTitle(titleSource) || titleSource == sessionTitleSourceCompact {
		return false
	}
	if cleaned, changed := repairCompactTitleMarker(title); changed {
		title = cleaned
	}
	// 标题为空 → derivedTitle()（需要历史）；标题是旧的压缩摘要/指令污染时
	// effectiveTitle 也会重新派生（需要历史）。
	return title == "" || shouldRepairLegacyDerivedTitle(title)
}

func (s *Session) HasConversation() bool {
	if s == nil {
		return false
	}
	if !s.HistoryLoaded && len(s.History) == 0 {
		return s.MetadataHasConversation
	}
	for _, message := range s.visibleHistory() {
		if !strings.EqualFold(strings.TrimSpace(message.Role), "system") {
			return true
		}
	}
	return false
}

// Clone 克隆会话（不包含敏感信息）
func (s *Session) Clone() *Session {
	if s == nil {
		return nil
	}
	clone := s.CloneWithoutHistory()
	clone.History = make([]types.Message, len(s.History))
	clone.compactionTranscript = s.compactionTranscript
	clone.HistoryLoaded = s.HistoryLoaded

	for i, msg := range s.History {
		clone.History[i] = *msg.Clone()
	}

	clone.refreshDerivedMetadata()
	return clone
}

// CloneForMetadataUpdate is the metadata-persist path's clone: it copies the
// session metadata and a shallow history slice, then refreshes derived
// metadata exactly like Clone. It must not be used when callers will mutate
// message contents; the goal/persist hook only reads history.
func (s *Session) CloneForMetadataUpdate() *Session {
	if s == nil {
		return nil
	}
	clone := s.CloneWithoutHistory()
	clone.History = append(clone.History, s.History...)
	clone.compactionTranscript = s.compactionTranscript
	clone.HistoryLoaded = s.HistoryLoaded
	clone.refreshDerivedMetadata()
	return clone
}

// CloneWithoutHistory clones session metadata without retaining or copying the
// prompt projection. HistoryLoaded is false until the caller supplies history.
func (s *Session) CloneWithoutHistory() *Session {
	if s == nil {
		return nil
	}

	var expiresAt *time.Time
	if s.ExpiresAt != nil {
		copyTime := *s.ExpiresAt
		expiresAt = &copyTime
	}

	clone := &Session{
		ID:                         s.ID,
		writeSource:                s.writeSource,
		SessionGeneration:          s.SessionGeneration,
		UserID:                     s.UserID,
		State:                      s.State,
		HeadOffset:                 s.HeadOffset,
		CanonicalMessageCount:      s.CanonicalMessageCount,
		MetadataHasConversation:    s.HasConversation(),
		Metadata:                   s.Metadata,
		CreatedAt:                  s.CreatedAt,
		UpdatedAt:                  s.UpdatedAt,
		LastActivityAt:             s.LastActivityAt,
		ExpiresAt:                  expiresAt,
		PreserveUpdatedAt:          s.PreserveUpdatedAt,
		HistoryTruncated:           s.HistoryTruncated,
		withdrawPrompt:             s.withdrawPrompt,
		HistoryReplaced:            s.HistoryReplaced,
		HistoryTruncateKeepAnchor:  s.HistoryTruncateKeepAnchor,
		HistoryTruncateSearchLimit: s.HistoryTruncateSearchLimit,
		HistoryLoaded:              false,
	}
	if s.HistoryTruncateAnchor != nil {
		anchor := *s.HistoryTruncateAnchor.Clone()
		clone.HistoryTruncateAnchor = &anchor
	}

	// 克隆标签
	tags := make([]string, len(s.Metadata.Tags))
	copy(tags, s.Metadata.Tags)
	clone.Metadata.Tags = tags

	// 克隆上下文
	if s.Metadata.Context != nil {
		context := make(map[string]interface{})
		for k, v := range s.Metadata.Context {
			context[k] = v
		}
		clone.Metadata.Context = context
	}

	return clone
}

// updateMetadata 根据消息更新元数据
func (s *Session) updateMetadata(msg types.Message) {
	if msg.Role == "assistant" {
		s.Metadata.LastAgent = "default"
	}
}

func (s *Session) refreshDerivedMetadata() {
	messageCount := len(s.visibleHistory())
	if s.CanonicalMessageCount > messageCount {
		messageCount = s.CanonicalMessageCount
	}
	s.Metadata.TotalTurns = messageCount
	s.refreshDerivedTitle()
	s.Metadata.Summary = summarizeSessionText(s.lastContent(), sessionSummaryLimit)
}

func (s *Session) refreshDerivedTitle() {
	currentTitle := strings.TrimSpace(s.Metadata.Title)
	titleSource := strings.TrimSpace(s.Metadata.TitleSource)

	// Manual and generated titles are independent of history rewrites.
	if protectedSessionTitle(titleSource) {
		return
	}

	// Repair legacy " · compact #N" markers: compaction no longer edits titles.
	// This also migrates titles persisted by the old in-place lineage scheme.
	if cleaned, changed := repairCompactTitleMarker(currentTitle); changed {
		s.Metadata.Title = cleaned
		currentTitle = cleaned
		if titleSource == sessionTitleSourceCompact {
			titleSource = sessionTitleSourceDerived
			s.Metadata.TitleSource = titleSource
		}
	}
	if titleSource == sessionTitleSourceCompact {
		return
	}

	// A non-empty derived title is sticky: compaction and other history
	// rewrites must not re-derive the title from surviving messages. Legacy
	// titles that are actually compaction summaries are still repaired below.
	if currentTitle != "" && titleSource == sessionTitleSourceDerived && !shouldRepairLegacyDerivedTitle(currentTitle) {
		return
	}

	derivedTitle := s.derivedTitle()
	if strings.TrimSpace(derivedTitle) == "" {
		if currentTitle != "" && shouldRepairLegacyDerivedTitle(currentTitle) {
			s.Metadata.Title = ""
			s.Metadata.TitleSource = ""
		}
		return
	}

	if currentTitle != "" && titleSource != sessionTitleSourceDerived && !shouldRepairLegacyDerivedTitle(currentTitle) {
		return
	}

	s.Metadata.Title = derivedTitle
	s.Metadata.TitleSource = sessionTitleSourceDerived
}

func (s *Session) effectiveTitle() string {
	currentTitle := strings.TrimSpace(s.Metadata.Title)
	derivedTitle := s.derivedTitle()
	titleSource := strings.TrimSpace(s.Metadata.TitleSource)

	if protectedSessionTitle(titleSource) {
		return currentTitle
	}

	// Legacy compact titles embed " · compact #N"; strip the marker so lists
	// show the stable root title (compaction no longer edits titles). Manual
	// titles are excluded above so a user-typed marker survives.
	if cleaned, changed := repairCompactTitleMarker(currentTitle); changed {
		currentTitle = cleaned
		if titleSource == sessionTitleSourceCompact {
			titleSource = sessionTitleSourceDerived
		}
	}
	if titleSource == sessionTitleSourceCompact {
		return currentTitle
	}

	if currentTitle == "" {
		return derivedTitle
	}

	if titleSource == sessionTitleSourceDerived {
		// Sticky derived titles: keep the stored title unless it is a legacy
		// compaction summary that should be repaired to a real message.
		if shouldRepairLegacyDerivedTitle(currentTitle) {
			if strings.TrimSpace(derivedTitle) != "" {
				return derivedTitle
			}
			return ""
		}
		return currentTitle
	}

	if shouldRepairLegacyDerivedTitle(currentTitle) {
		if strings.TrimSpace(derivedTitle) != "" {
			return derivedTitle
		}
		if strings.TrimSpace(currentTitle) != "" {
			return ""
		}
	}

	return currentTitle
}

func (s *Session) derivedTitle() string {
	return summarizeSessionText(s.titleSourceContent(), sessionTitleLimit)
}

func (s *Session) titleSourceContent() string {
	if s == nil {
		return ""
	}

	history := s.visibleHistory()
	for _, role := range []string{"user", "assistant"} {
		for _, msg := range history {
			if !strings.EqualFold(strings.TrimSpace(msg.Role), role) {
				continue
			}
			if isContextManagementArtifact(msg) {
				continue
			}
			if content := strings.TrimSpace(msg.Content); content != "" && !shouldIgnoreDerivedTitleContent(content) {
				return content
			}
		}
	}

	for _, msg := range history {
		if isInstructionMessageRole(msg.Role) || strings.EqualFold(strings.TrimSpace(msg.Role), "tool") {
			continue
		}
		if isContextManagementArtifact(msg) {
			continue
		}
		if content := strings.TrimSpace(msg.Content); content != "" && !shouldIgnoreDerivedTitleContent(content) {
			return content
		}
	}

	return ""
}

func isInstructionMessageRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "system", "developer":
		return true
	default:
		return false
	}
}

func shouldRepairLegacyDerivedTitle(title string) bool {
	return shouldIgnoreDerivedTitleContent(title)
}

// isContextManagementArtifact reports whether a message is a synthetic
// context-management artifact (compaction summaries, recall/ledger/workspace
// snapshots, corrections, todo state, ...) rather than a real conversational
// message. Such messages must never drive derived titles or previews.
func isContextManagementArtifact(msg types.Message) bool {
	if stage := strings.TrimSpace(msg.Metadata.GetString("context_stage", "")); stage != "" {
		return true
	}
	return types.IsLegacyCompactionSummaryText(msg.Content)
}

// needsLegacyTitleRepair reports whether a persisted title requires the lazy
// legacy-title repair on load: compact markers ("title · compact #N"), titles
// derived from compaction summaries, or instruction-pollution titles that
// survived older writes. Manual titles are always left untouched.
func needsLegacyTitleRepair(source, title string) bool {
	if protectedSessionTitle(strings.TrimSpace(source)) {
		return false
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return false
	}
	if strings.TrimSpace(source) == sessionTitleSourceCompact {
		return true
	}
	if cleaned := stripCompactTitleMarker(title); cleaned != title {
		return true
	}
	return shouldRepairLegacyDerivedTitle(title)
}

func shouldIgnoreDerivedTitleContent(content string) bool {
	if strings.TrimSpace(content) == "" {
		return false
	}
	normalized := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(content)), " "))
	switch {
	case strings.HasPrefix(normalized, "shell guidance:"):
		return true
	case strings.HasPrefix(normalized, "file editing guidance:"):
		return true
	case strings.HasPrefix(normalized, "parallel tool guidance:"):
		return true
	case strings.HasPrefix(normalized, "detected operating system:"):
		return true
	case strings.HasPrefix(normalized, "running shell commands="):
		return true
	case strings.HasPrefix(normalized, "\u2022 running shell commands="):
		return true
	case strings.HasPrefix(normalized, "exit code:") && strings.Contains(normalized, " shell:"):
		return true
	case strings.HasPrefix(normalized, "runtime tool result contract:"):
		return true
	case strings.HasPrefix(normalized, "compacted context from earlier turns:"):
		return true
	case strings.HasPrefix(normalized, "compacted context from earlier turns (continued):"):
		return true
	default:
		return false
	}
}

func (s *Session) lastContent() string {
	history := s.visibleHistory()
	for i := len(history) - 1; i >= 0; i-- {
		if content := strings.TrimSpace(history[i].Content); content != "" {
			return content
		}
	}
	return ""
}

func (s *Session) visibleHistory() []types.Message {
	if s == nil {
		return nil
	}
	if s.HeadOffset <= 0 || s.HeadOffset >= len(s.History) {
		return s.History
	}
	return s.History[:s.HeadOffset]
}

// SetHeadOffset sets the visible history length.
func (s *Session) SetHeadOffset(offset int) {
	if s == nil {
		return
	}
	if offset < 0 {
		offset = 0
	}
	if offset > len(s.History) {
		offset = len(s.History)
	}
	s.HeadOffset = offset
	if !s.PreserveUpdatedAt {
		s.UpdatedAt = time.Now()
	}
	s.refreshDerivedMetadata()
}

func summarizeSessionText(text string, limit int) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if text == "" || limit <= 0 {
		return ""
	}

	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	if limit <= 3 {
		return string(runes[:limit])
	}
	return string(runes[:limit-3]) + "..."
}

// IsExpired 检查会话是否已过期
func (s *Session) IsExpired() bool {
	if s.ExpiresAt == nil {
		return false
	}
	return time.Now().After(*s.ExpiresAt)
}

// MarkIdle 标记为空闲状态
func (s *Session) MarkIdle() {
	s.UpdateState(StateIdle)
}

// MarkActive 标记为活跃状态
func (s *Session) MarkActive() {
	s.UpdateState(StateActive)
}

// MarkClosed 关闭会话
func (s *Session) MarkClosed() {
	s.UpdateState(StateClosed)
}

// GetTokenCount 获取会话的 Token 估计数（简化版）
func (s *Session) GetTokenCount() int {
	count := 0
	for _, msg := range s.History {
		count += tokenestimate.Estimate(msg.Content, tokenestimate.ProfileGeneric)
	}
	return count
}

// generateSessionID 生成会话 ID
func generateSessionID() string {
	return "session_" + time.Now().Format("20060102150405") + "_" +
		randomString(8)
}

// randomString 生成随机字符串
func randomString(length int) string {
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, length)
	for i := range b {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(charset))))
		b[i] = charset[n.Int64()]
	}
	return string(b)
}
