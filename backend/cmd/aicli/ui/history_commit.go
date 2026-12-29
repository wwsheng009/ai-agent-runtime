package ui

import (
	"errors"
	"fmt"
	"sort"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/render"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/scene"
)

var (
	ErrInvalidHistoryCommit = errors.New("invalid history commit")
	ErrDuplicateCommitToken = errors.New("duplicate history commit token")
	ErrDuplicateCommitRange = errors.New("duplicate history commit range")
	// ErrCommitNotPending / ErrCommitNotInFlight 是历史命名：三态归一后两者都
	// 表示"条目不是 queued（不可 claim/ack/fail）"。保留名字以稳定既有错误
	// 分类与诊断，不表示仍有独立的状态。
	ErrCommitNotPending        = errors.New("history commit is not pending")
	ErrCommitNotInFlight       = errors.New("history commit is not in flight")
	ErrHistoryCommitOutOfOrder = errors.New("history commit is not the oldest eligible effect")
	ErrDuplicateCommitAck      = errors.New("duplicate history commit acknowledgement")
	ErrStaleLayoutGeneration   = errors.New("stale history commit layout generation")
	ErrCommitSourceChanged     = errors.New("history commit source identity changed")
)

// SourceRange identifies a half-open range in one semantic cell source.
// It is not a physical terminal-row range.
type SourceRange struct {
	Start int
	End   int
}

func (r SourceRange) Valid() bool {
	return r.Start >= 0 && r.End >= r.Start
}

// DisplayRange identifies the half-open derived display-row range emitted by
// one layout generation.
type DisplayRange struct {
	Start int
	End   int
}

func (r DisplayRange) Valid() bool {
	return r.Start >= 0 && r.End >= r.Start
}

// HistoryCommit is the typed terminal effect for moving finalized display rows
// into native scrollback. Token, cell identity, revision, both ranges, and
// layout generation are all required; text is payload, never identity.
type HistoryCommit struct {
	Token       uint64
	CellID      scene.CellID
	Revision    uint64
	SourceRange SourceRange
	// FragmentID is zero for source-preserving commits. Rich renderers use a
	// stable non-zero ordinal to identify a physical presentation fragment when
	// a single semantic source range produces several display rows.
	FragmentID       uint64
	DisplayRange     DisplayRange
	LayoutGeneration uint64
	Lines            []render.Line
}

func (c HistoryCommit) Valid() bool {
	return c.Token != 0 && c.CellID != 0 && c.LayoutGeneration != 0 &&
		c.SourceRange.Valid() && c.SourceRange.End > c.SourceRange.Start &&
		c.DisplayRange.Valid() && c.DisplayRange.End > c.DisplayRange.Start
}

func (c HistoryCommit) Clone() HistoryCommit {
	c.Lines = cloneRenderLines(c.Lines)
	return c
}

// HistoryCommitState records terminal-effect progress separately from source
// and physical projection state. P1-1 六态归一：交付生命周期只有三态，物理写
// 窗口不再是一个状态，而由 HistoryEffectQueueState.WriteCursor 单独表达。
type HistoryCommitState uint8

const (
	// HistoryCommitQueued：已入队、未交付。可能已被 executor claim（游标指向）
	// 也可能还没有；两种情况下都还没有终态交付证明，且都会阻断更晚 token 的写。
	HistoryCommitQueued HistoryCommitState = iota
	// HistoryCommitDelivered：物理写成功并已进滚动区（原 Acked）。
	HistoryCommitDelivered
	// HistoryCommitQuarantined：交付不可证明或被拒绝（原 Failed/Invalidated/
	// Abandoned）。不再阻断有序交付；A1-3 步 3d 后不再细分 kind，未决计数、
	// 压缩资格与"同源防重铸"三个行为差异由条目上的 UnresolvedDelivery /
	// MayRemint 两个布尔轴表达（Failed 与 partial-invalidated 在两轴上同形，
	// 无法也无需区分）。
	HistoryCommitQuarantined
)

func (s HistoryCommitState) String() string {
	switch s {
	case HistoryCommitQueued:
		return "queued"
	case HistoryCommitDelivered:
		return "delivered"
	case HistoryCommitQuarantined:
		return "quarantined"
	default:
		return "unknown"
	}
}

// HistoryCommitEntry is an immutable snapshot of one ledger item.
type HistoryCommitEntry struct {
	Commit   HistoryCommit
	State    HistoryCommitState
	AckFrame uint64
	// UnresolvedDelivery（仅隔离态）: 交付不可证明，settle 前保持未决——不可
	// 压缩、阻断有序交付。与 MayHavePartiallyWritten 区分：后者是物理事实
	// （covered 强化会给已 settle 条目也写入该事实），前者是恢复义务。
	UnresolvedDelivery bool
	// MayRemint（仅隔离态）: 允许同一来源再次铸造（仅"invalidated 且未部分
	// 写入"一类）；其余隔离终态永久阻断同源重铸。Queued/Delivered 恒阻断。
	MayRemint               bool
	MayHavePartiallyWritten bool
	Failure                 error
	// InvalidationPending marks a Queued entry whose source/presentation was
	// invalidated while a write claim was outstanding. The claim is retained
	// (the cursor still names it) and the write result action resolves the
	// invalidation with the proof fact: Deferred/zero-write -> clean
	// invalidation, Committed -> invalidated with bytes on screen, partial
	// failure -> unresolved. The cursor alone never decides this.
	InvalidationPending bool
	// DeliveryEpoch is the ledger delivery generation this record was minted in
	// (see HistoryCommitLedger.deliveryEpoch; 0 is normalized to 1). A Delivered
	// record blocks a re-mint only inside its own generation: after a session
	// switch opens a new generation the same source identity must be mintable
	// again so the loaded history is re-appended below the previous one
	// (native scrollback is append-only).
	DeliveryEpoch uint64
}

func (e HistoryCommitEntry) Clone() HistoryCommitEntry {
	e.Commit = e.Commit.Clone()
	return e
}

// Unresolved reports whether the delivery still needs terminal recovery: a
// failed write is always unresolved, an invalidated write only when bytes may
// have partially landed. Settled quarantines are resolved by definition.
func (e HistoryCommitEntry) Unresolved() bool {
	return e.State == HistoryCommitQuarantined && e.UnresolvedDelivery
}

// IsSettled reports the settle 终态：已解决（无恢复义务）且永久阻断重铸。
func (e HistoryCommitEntry) IsSettled() bool {
	return e.State == HistoryCommitQuarantined && !e.UnresolvedDelivery && !e.MayRemint
}

// BlocksRemint reports whether this entry's source identity must block a second
// mint of the same range within the terminal epoch. Delivered and every
// quarantine block except an invalidated-clean identity (MayRemint), whose
// source was never physically delivered and is therefore free to be planned
// again.
func (e HistoryCommitEntry) BlocksRemint() bool {
	switch e.State {
	case HistoryCommitQueued, HistoryCommitDelivered:
		return true
	case HistoryCommitQuarantined:
		return !e.MayRemint
	default:
		return false
	}
}

type historyCommitRangeKey struct {
	cellID           scene.CellID
	revision         uint64
	sourceStart      int
	sourceEnd        int
	fragmentID       uint64
	layoutGeneration uint64
}

type historyCommitSourceKey struct {
	cellID      scene.CellID
	revision    uint64
	sourceStart int
	sourceEnd   int
	fragmentID  uint64
}

// historyCommitCellKey identifies one immutable cell revision. Delivery
// coverage is tracked per cell revision, not per fragment: a resize re-wraps
// the same source at a different width, which produces different fragment
// boundaries for identical content.
type historyCommitCellKey struct {
	cellID   scene.CellID
	revision uint64
}

type openCellRevision struct {
	count int
	// Nonzero only when all queued fragments of this revision share a layout.
	// Rebasing one fragment can temporarily leave the revision mixed.
	generation uint64
}

// completedCellDelivery guards a drained revision against replay at another
// width. A quarantined final write also consumes its range under the no-replay
// policy. Only Delivered entries count as proof of a successful physical write.
//
// Why this exists: fragment identity (SourceRange + FragmentID) is produced by
// the layout at one width. A resize re-wraps the same cell, so the fragments get
// new identities and the range-based dedup accepts them as brand-new commits —
// the terminal then appends content that already sits in native scrollback. That
// is the "everything duplicates after a resize" report.
//
// Once the last queued fragment is delivered or quarantined against replay,
// a different layout must not re-emit the revision. While fragments remain
// queued, ordinary same-generation progress must still flow.
type completedCellDelivery struct {
	generation uint64
	// epoch is the delivery epoch that produced this record. A session switch
	// opens a new epoch and deliberately allows the same source to be appended
	// again (append-only: old rows stay, the loaded history follows them).
	epoch uint64
	// sourceHash is the plan-input fingerprint observed for this revision when
	// the ledger later confirms it is fully settled. Cell IDs and revisions can
	// be reused when a transcript is replaced (backtrack/session switch), so
	// revision identity alone is not enough to skip layout. The first
	// observation records the fingerprint and deliberately lays out once; a
	// different fingerprint forces the cell back through layout.
	sourceHash    uint64
	hasSourceHash bool
}

func historyCommitSourceIdentity(commit HistoryCommit) historyCommitSourceKey {
	return historyCommitSourceKey{
		cellID:      commit.CellID,
		revision:    commit.Revision,
		sourceStart: commit.SourceRange.Start,
		sourceEnd:   commit.SourceRange.End,
		fragmentID:  commit.FragmentID,
	}
}

// historyCommitSourceKeyLess 定义 allocation 序（= mint 序，A1-3 步 3a）：
// cellID → revision → sourceStart → fragmentID → sourceEnd。
//
// 定理与前提（mint 序 = allocation 序）见
// docs/plan/aicli-render-a1-3-row-cursor-plan.md §1.2：常规流式按流序分配
// cell ID，prepend/中部插入的 cell ID 更晚分配也更晚进入规划；唯一反例
// （两页在首次规划前同装）由装载契约排除并钉测试。
func historyCommitSourceKeyLess(a, b historyCommitSourceKey) bool {
	if a.cellID != b.cellID {
		return a.cellID < b.cellID
	}
	if a.revision != b.revision {
		return a.revision < b.revision
	}
	if a.sourceStart != b.sourceStart {
		return a.sourceStart < b.sourceStart
	}
	if a.fragmentID != b.fragmentID {
		return a.fragmentID < b.fragmentID
	}
	return a.sourceEnd < b.sourceEnd
}

func historyCommitKey(c HistoryCommit) historyCommitRangeKey {
	return historyCommitRangeKey{
		cellID:           c.CellID,
		revision:         c.Revision,
		sourceStart:      c.SourceRange.Start,
		sourceEnd:        c.SourceRange.End,
		fragmentID:       c.FragmentID,
		layoutGeneration: c.LayoutGeneration,
	}
}

// historyCommitTombstone 是终态压缩后保留的来源阻断身份：
//   - permanent=true：已结算且不可重铸的隔离终态，跨交付代次永久阻断同源铸造
//     （settle 契约：来源身份保持终态）；
//   - permanent=false：Delivered（已交付）记录，只在交付代次 epoch 内阻断。
//     会话切换会开启新一代次，此时同一来源可重新铸造——新会话历史按 append-only
//     语义重新追加在旧内容下方。
type historyCommitTombstone struct {
	epoch     uint64
	permanent bool
}

// HistoryCommitLedger is reducer-owned effect progress. It deliberately has
// no terminal I/O and does not infer identity from line text or hashes.
type HistoryCommitLedger struct {
	byToken  map[uint64]HistoryCommitEntry
	byRange  map[historyCommitRangeKey]uint64
	bySource map[historyCommitSourceKey]map[uint64]struct{}
	// queueHeadToken 是队列头指针：最小未交付（Queued）token，0 = 队列为空。
	// 它与 HistoryEffectQueueState.WriteCursor（交付游标，可能正在物理写的
	// token）配对：claim 只允许头指针位置，交付/取消后头指针向前跳过终态。
	// P1-1 第 3 步：pendingCount 已删除 —— 空队列判据直接由头指针表达
	// （HasPending），不再维护一个与状态转移并行的计数镜像。production pprof
	// 显示旧的整表扫描在 per-claim 排序护栏上是热点，因此头指针只向前推进，
	// 终态吸收（Delivered/Quarantined 不回退）保证跳过扫描摊还 O(1)。
	queueHeadToken uint64
	// unresolvedCount caches the number of entries that require terminal
	// recovery (failed, or invalidated with MayHavePartiallyWritten). It keeps
	// hasUnresolvedTerminalDelivery O(1); production pprof showed the previous
	// full-map scan inside the per-action wake predicate as a hot spot.
	unresolvedCount int
	// compactedTerminalSources 是被终态压缩剪除、但来源身份仍需阻断再次铸造的
	// source key 最小集（Delivered/Settled 等阻断态）。P2-1：Delivered transcript 条目
	// 与 settle 后的隔离终态条目不再被任何读取方消费（行载荷已置 nil 或无用），
	// 但 "该来源已交付" 在**同一交付代次内**必须阻断重复铸造（append-only 去重）。
	// 代次口径见 historyCommitTombstone / deliveryEpoch。
	compactedTerminalSources map[historyCommitSourceKey]historyCommitTombstone
	// deliveryEpoch 是 ledger 内部的逻辑交付代次（1-based；0 视同 1）。会话切换
	// （授权式装载发布到不同 runtime session）开启新一代次：上一代次的 Delivered
	// 记录不再阻断重铸，新会话历史重新追加在旧内容下方（append-only：旧行保留）。
	// 它与 TerminalEpoch 是两回事：后者计数物理终端代次（测试钉住"无物理动作不
	// 推进"），这里只是交付账本的去重口径。Queued（在途写入必然落地）与已结算的
	// 隔离终态跨代次仍然阻断。
	deliveryEpoch uint64
	// compactedEntries 是累计剪除的条目数（单调，soak 观测用：证明压缩确实发生）。
	compactedEntries uint64
	// acksSinceCompact 是距上次终态压缩的成功 ack 数。装载期 ledger 会一次性
	// 铸造到全量 token（实测 86k 条，绝大多数是 Queued、不可剪除），此时
	// 「len > 高水位」恒真——旧实现每个 ack 都触发一次全量扫描，退化为
	// O(acks × ledger)（生产 pprof：交付期 compactResolvedIfLarge 占 58.8% cum，
	// 其中 mapaccess2 35.7s）。压缩改按 ack 窗口摊还，见 compactResolvedIfLarge。
	acksSinceCompact uint64
	// compactedOnce 标记本 ledger 已至少压缩过一次：首次越界仍立即压缩，
	// 之后才进入摊还窗口（保持既有语义与单测）。
	compactedOnce bool
	// compactScans 是累计全量扫描次数（测试/soak 观测：证明摊还生效）。
	compactScans uint64
	// tokens is the deduplicated, ascending set of live token identities. It
	// mirrors byToken keys so orderedTokens avoids a per-call sort allocation;
	// 终态压缩成对删除 byToken 与这里的元素，因此镜像始终精确。
	tokens []uint64
	// mintedFrontier 是「已铸造前缀上界」（allocation 序，单调，A1-3 步 3a）：
	// sourceKey ≤ frontier ⇔ 该来源在当前 terminal epoch 已铸造过（3c 起附带
	// remintable 例外）。它是纯镜像，3a 不改变任何判定；为 3b 的规划 skip 与
	// 3c 的 tombstone 删除提供 O(1) 判定。mintedFrontierValid=false 表示尚未
	// 铸造任何来源。
	mintedFrontier      historyCommitSourceKey
	mintedFrontierValid bool
	// completedCells 记录已结束交付且不允许因重新折行而重放的版本。
	// 片段身份随宽度变化，仅凭片段键无法识别“这段源已经交付过”；宽度变化时
	// 用这条宽度无关事实拦截重铸，避免同一内容被再次写入原生 scrollback
	// （用户可见的“resize 后大量重复”）。按 epoch 判定，会话切换后可重新追加。
	completedCells map[historyCommitCellKey]completedCellDelivery
	// openCellRevisions 是该 revision 尚未终结（未 Delivered/Quarantined）的
	// 条目计数。只有归零时才能判定“整份已交付”，否则流式单元的剩余分片会被
	// 误判成重播而永久丢失。
	openCellRevisions map[historyCommitCellKey]openCellRevision
	// deliveredCellCounts tracks unique Delivered CellIDs incrementally. The old
	// eviction guard rebuilt a set by scanning byToken on every trim check;
	// production pprof recorded 5–9 GB of transient allocations from this path.
	deliveredCellCounts map[scene.CellID]int
	// deliveredCellSnapshot is a read-only materialization reused until the next
	// Delivered transition. Callers must not mutate it.
	deliveredCellSnapshot      map[scene.CellID]bool
	deliveredCellSnapshotValid bool
}

func NewHistoryCommitLedger() *HistoryCommitLedger {
	return &HistoryCommitLedger{
		byToken:                  make(map[uint64]HistoryCommitEntry),
		byRange:                  make(map[historyCommitRangeKey]uint64),
		bySource:                 make(map[historyCommitSourceKey]map[uint64]struct{}),
		compactedTerminalSources: make(map[historyCommitSourceKey]historyCommitTombstone),
		completedCells:           make(map[historyCommitCellKey]completedCellDelivery),
		openCellRevisions:        make(map[historyCommitCellKey]openCellRevision),
		deliveredCellCounts:      make(map[scene.CellID]int),
		tokens:                   make([]uint64, 0, 64),
	}
}

func (l *HistoryCommitLedger) Enqueue(commit HistoryCommit) error {
	if l == nil {
		return fmt.Errorf("%w: nil ledger", ErrInvalidHistoryCommit)
	}
	if l.byToken == nil {
		l.byToken = make(map[uint64]HistoryCommitEntry)
	}
	if l.byRange == nil {
		l.byRange = make(map[historyCommitRangeKey]uint64)
	}
	if l.bySource == nil {
		l.bySource = make(map[historyCommitSourceKey]map[uint64]struct{})
	}
	if !commit.Valid() {
		return ErrInvalidHistoryCommit
	}
	if _, exists := l.byToken[commit.Token]; exists {
		return ErrDuplicateCommitToken
	}
	if l.cellRevisionFullyDelivered(commit) {
		// Width-independent dedup: this cell revision already crossed the writer
		// in full under a different layout generation, so this fragment is a
		// re-render caused by a resize/re-wrap. Emitting it again would append
		// duplicate content to native scrollback.
		return ErrDuplicateCommitRange
	}
	if l.cellRevisionHasQueuedFragmentsFrom(commit) {
		// The revision still has unwritten payloads. A re-wrap produces new
		// fragment identities for the same source, so admitting this candidate
		// would queue the content twice. The existing queued token is rebased in
		// place (`rebasePending`) instead.
		return ErrDuplicateCommitRange
	}
	key := historyCommitKey(commit)
	if token, exists := l.byRange[key]; exists {
		previous := l.byToken[token]
		if l.entryBlocksRemintInEpoch(previous) {
			return ErrDuplicateCommitRange
		}
	}
	sourceKey := historyCommitSourceIdentity(commit)
	// 已压缩的阻断身份仍然生效：调用方绕过 enqueueHistoryCandidates 的直接入队
	// （测试、手写状态）同样不得在同一交付代次内二次铸造同一来源。
	if l.tombstoneBlocksRemint(sourceKey) {
		return ErrDuplicateCommitRange
	}
	entry := HistoryCommitEntry{
		Commit:        commit.Clone(),
		State:         HistoryCommitQueued,
		DeliveryEpoch: l.currentDeliveryEpoch(),
	}
	l.byToken[commit.Token] = entry
	l.byRange[key] = commit.Token
	l.tokens = insertSortedToken(l.tokens, commit.Token)
	if l.bySource[sourceKey] == nil {
		l.bySource[sourceKey] = make(map[uint64]struct{})
	}
	l.bySource[sourceKey][commit.Token] = struct{}{}
	l.advanceMintedFrontier(sourceKey)
	l.noteCellRevisionProgress(entry)
	if l.queueHeadToken == 0 || commit.Token < l.queueHeadToken {
		l.queueHeadToken = commit.Token
	}
	return nil
}

// cellRevisionFullyDelivered reports whether delivery of this exact cell
// revision already closed under an earlier layout generation.
//
// This is the width-independent dedup proof. Fragment identity (SourceRange +
// FragmentID) is produced by the layout at one width; a resize re-wraps the same
// cell, so the fragments get new identities and range-based dedup accepts them
// as brand-new commits, appending content that already sits in native
// scrollback. The no-replay decision survives the re-wrap, including for
// a final fragment whose write could only be quarantined.
func (l *HistoryCommitLedger) cellRevisionFullyDelivered(commit HistoryCommit) bool {
	if l == nil || len(l.completedCells) == 0 || commit.CellID == 0 {
		return false
	}
	record, ok := l.completedCells[historyCommitCellKey{cellID: commit.CellID, revision: commit.Revision}]
	if !ok {
		return false
	}
	if record.epoch != 0 && record.epoch != l.currentDeliveryEpoch() {
		// Previous epoch (a different runtime session): append-only reload may
		// re-emit this source below the existing scrollback.
		return false
	}
	// A same-generation plan is the ordinary incremental path: remaining
	// fragments must still flow. Only a generation change proves a re-render.
	return record.generation != 0 && record.generation != commit.LayoutGeneration
}

// cellRevisionSettled reports whether a finalized cell revision has no queued
// work and has already completed delivery in the current delivery epoch.
//
// cellRevisionFullyDelivered is deliberately narrower: it only answers "would
// this candidate re-render content that already crossed the writer under
// another layout generation?". Planning has a different question: can this
// *whole cell* be omitted from the layout pass because no fragment can mint a
// new commit? A revision that completed in the current epoch with zero
// openCellRevisions has no such fragment, regardless of whether the width
// changed. Omitting it turns a full re-plan from O(entire history) into O(new
// or still-unsettled cells).
func (l *HistoryCommitLedger) cellRevisionSettled(cellID scene.CellID, revision uint64, sourceHash uint64) bool {
	if !l.cellRevisionSettledCandidate(cellID, revision) {
		return false
	}
	key := historyCommitCellKey{cellID: cellID, revision: revision}
	record, ok := l.completedCells[key]
	if !ok {
		return false
	}
	if !record.hasSourceHash {
		record.sourceHash = sourceHash
		record.hasSourceHash = true
		l.completedCells[key] = record
		// Unknown content: do not skip the first observation. The next plan
		// can prove that the same layout input has already been delivered.
		return false
	}
	if record.sourceHash != sourceHash {
		record.sourceHash = sourceHash
		l.completedCells[key] = record
		// The cell revision was reused for different content (backtrack or a
		// replacement transcript). Layout and delivery must run again.
		return false
	}
	return true
}

// cellRevisionSettledCandidate is the cheap pre-check used before hashing a
// cell's full source. The source fingerprint is only needed for revisions that
// already have a same-epoch completed record and zero open fragments; a queued
// or stream-growing cell must not pay that hash cost on every plan.
func (l *HistoryCommitLedger) cellRevisionSettledCandidate(cellID scene.CellID, revision uint64) bool {
	if l == nil || cellID == 0 || revision == 0 {
		return false
	}
	key := historyCommitCellKey{cellID: cellID, revision: revision}
	if l.openCellRevisions[key].count > 0 {
		return false
	}
	record, ok := l.completedCells[key]
	if !ok {
		return false
	}
	// Same epoch rule as cellRevisionFullyDelivered: a different runtime
	// session may append the loaded history again, so it must be re-planned.
	return record.epoch == 0 || record.epoch == l.currentDeliveryEpoch()
}

// cellRevisionHasQueuedFragmentsFrom reports whether this cell revision still
// has unwritten (Queued) payloads minted under a *different* layout generation.
//
// It closes the second half of resize duplication: a re-wrap produces new
// fragment identities for content that is already queued but not yet written.
// Admitting those as fresh commits would deliver the same source twice; the
// existing token is rebased in place instead (same token, new payload).
//
// Same-generation candidates are the ordinary incremental path (a long cell
// streams fragment by fragment) and must not be suppressed.
func (l *HistoryCommitLedger) cellRevisionHasQueuedFragmentsFrom(commit HistoryCommit) bool {
	if l == nil || commit.CellID == 0 {
		return false
	}
	open := l.openCellRevisions[historyCommitCellKey{cellID: commit.CellID, revision: commit.Revision}]
	if open.count == 0 || (open.generation != 0 && open.generation == commit.LayoutGeneration) {
		return false
	}
	for token := range l.byToken {
		entry, ok := l.byToken[token]
		if !ok || entry.State != HistoryCommitQueued {
			continue
		}
		if entry.Commit.CellID == commit.CellID && entry.Commit.Revision == commit.Revision &&
			entry.Commit.LayoutGeneration != commit.LayoutGeneration {
			return true
		}
	}
	return false
}

// Called exactly once on enqueue and once on leaving Queued. Strengthening
// a quarantine or settling it does not retire another fragment.
func (l *HistoryCommitLedger) noteCellRevisionProgress(entry HistoryCommitEntry) {
	commit := entry.Commit
	if commit.CellID == 0 || commit.LayoutGeneration == 0 {
		return
	}
	key := historyCommitCellKey{cellID: commit.CellID, revision: commit.Revision}
	open := l.openCellRevisions[key]
	if entry.State == HistoryCommitQueued {
		// Enqueue has proved that no queued fragment uses a different layout.
		if l.openCellRevisions == nil {
			l.openCellRevisions = make(map[historyCommitCellKey]openCellRevision)
		}
		open.count++
		open.generation = commit.LayoutGeneration
		l.openCellRevisions[key] = open
		return
	}
	if open.count > 1 {
		open.count--
		l.openCellRevisions[key] = open
		return
	}
	delete(l.openCellRevisions, key)
	// A late write belongs to the session that minted it. It can drain the
	// queue but must never certify the current session's reused cell ID.
	epoch := l.currentDeliveryEpoch()
	// A failed final fragment may already be on screen. Its exact range
	// cannot guard against a new wrap. Clean invalidations remain retryable.
	if !entry.BlocksRemint() || (entry.DeliveryEpoch != 0 && entry.DeliveryEpoch != epoch) {
		return
	}
	if l.completedCells == nil {
		l.completedCells = make(map[historyCommitCellKey]completedCellDelivery)
	}
	record := l.completedCells[key]
	if record.epoch != epoch || record.generation != commit.LayoutGeneration {
		// Even at the same width a different session needs its own proof and
		// first observation of the plan-input fingerprint.
		l.completedCells[key] = completedCellDelivery{generation: commit.LayoutGeneration, epoch: epoch}
	}
}

// advanceMintedFrontier 单调推进已铸造前缀上界（A1-3 步 3a）。
func (l *HistoryCommitLedger) advanceMintedFrontier(key historyCommitSourceKey) {
	if !l.mintedFrontierValid || historyCommitSourceKeyLess(l.mintedFrontier, key) {
		l.mintedFrontier = key
		l.mintedFrontierValid = true
	}
}

// mintedThrough reports whether this source identity has been minted at least
// once in the current terminal epoch according to the mint frontier
// (allocation order). 3a 语义：纯镜像判定；3b 起用于规划 skip。
func (l *HistoryCommitLedger) mintedThrough(key historyCommitSourceKey) bool {
	if l == nil || !l.mintedFrontierValid {
		return false
	}
	return !historyCommitSourceKeyLess(l.mintedFrontier, key)
}

// currentDeliveryEpoch 归一化交付代次：0 值 ledger（手写测试状态）视同第 1 代。
func (l *HistoryCommitLedger) currentDeliveryEpoch() uint64 {
	if l == nil || l.deliveryEpoch == 0 {
		return 1
	}
	return l.deliveryEpoch
}

// openDeliveryEpoch 开启新一代交付代次（会话切换）。单调递增，永不回退。
func (l *HistoryCommitLedger) openDeliveryEpoch() {
	if l == nil {
		return
	}
	l.deliveryEpoch = l.currentDeliveryEpoch() + 1
}

// entryBlocksRemintInEpoch 是 BlocksRemint 的代次化口径：Queued（在途写入必然
// 落地）与不可重铸的隔离终态跨代次阻断；Delivered 记录只在它被交付的那一代次
// 内阻断。会话切换后旧代次的 Delivered 来源可再次铸造（历史重新追加）。
func (l *HistoryCommitLedger) entryBlocksRemintInEpoch(entry HistoryCommitEntry) bool {
	switch entry.State {
	case HistoryCommitQueued:
		return true
	case HistoryCommitDelivered:
		return entry.DeliveryEpoch == 0 || entry.DeliveryEpoch == l.currentDeliveryEpoch()
	case HistoryCommitQuarantined:
		return !entry.MayRemint
	default:
		return false
	}
}

// tombstoneBlocksRemint 是压缩墓碑的代次化口径（见 historyCommitTombstone）。
func (l *HistoryCommitLedger) tombstoneBlocksRemint(key historyCommitSourceKey) bool {
	if l == nil {
		return false
	}
	block, ok := l.compactedTerminalSources[key]
	if !ok {
		return false
	}
	if block.permanent {
		return true
	}
	return block.epoch == 0 || block.epoch == l.currentDeliveryEpoch()
}

// RebasePending updates only the display payload of an unstarted effect after
// a layout generation change. Token and semantic source identity are retained;
// resize therefore never creates a second history handoff token.
func (l *HistoryCommitLedger) RebasePending(token uint64, replacement HistoryCommit) error {
	entry, ok := l.entry(token)
	if !ok || entry.State != HistoryCommitQueued {
		return ErrCommitNotPending
	}
	current := entry.Commit
	if current.CellID != replacement.CellID || current.Revision != replacement.Revision ||
		current.SourceRange != replacement.SourceRange || current.FragmentID != replacement.FragmentID {
		return ErrCommitSourceChanged
	}
	replacement.Token = token
	if !replacement.Valid() {
		return ErrInvalidHistoryCommit
	}
	oldKey := historyCommitKey(current)
	newKey := historyCommitKey(replacement)
	if existing, exists := l.byRange[newKey]; exists && existing != token {
		return ErrDuplicateCommitRange
	}
	delete(l.byRange, oldKey)
	if current.LayoutGeneration != replacement.LayoutGeneration {
		key := historyCommitCellKey{cellID: current.CellID, revision: current.Revision}
		if open, ok := l.openCellRevisions[key]; ok {
			open.generation = 0
			if open.count == 1 {
				open.generation = replacement.LayoutGeneration
			}
			l.openCellRevisions[key] = open
		}
	}
	entry.Commit = replacement.Clone()
	l.byToken[token] = entry
	l.byRange[newKey] = token
	return nil
}

// Invalidate prevents a queued effect from being consumed after transcript
// replacement. mayHavePartiallyWritten is the physical fact supplied by the
// caller: true only when a write provably started (or its coverage is
// unknown). A partially written cancellation counts as an unresolved terminal
// delivery; the counter is monotonic (unresolved entries never revert).
//
// Callers that hold a claim must not guess this fact from the write cursor:
// record the intent with MarkInvalidationPending and resolve it from the write
// result action (which carries the proof).
func (l *HistoryCommitLedger) Invalidate(token uint64, mayHavePartiallyWritten bool) error {
	return l.invalidateQueued(token, mayHavePartiallyWritten)
}

// MarkInvalidationPending records that a queued entry must be invalidated, but
// keeps it (and its write claim) alive until the in-flight write result
// arrives. The result resolves the pending invalidation with its proof fact.
func (l *HistoryCommitLedger) MarkInvalidationPending(token uint64) error {
	entry, ok := l.entry(token)
	if !ok || entry.State != HistoryCommitQueued {
		return ErrCommitNotPending
	}
	if !entry.InvalidationPending {
		entry.InvalidationPending = true
		l.byToken[token] = entry
	}
	return nil
}

// ResolveInvalidation completes a pending invalidation with the physical fact
// carried by the write result action.
func (l *HistoryCommitLedger) ResolveInvalidation(token uint64, mayHavePartiallyWritten bool) error {
	entry, ok := l.entry(token)
	if !ok || entry.State != HistoryCommitQueued || !entry.InvalidationPending {
		return ErrCommitNotPending
	}
	entry.InvalidationPending = false
	l.byToken[token] = entry
	return l.invalidateQueued(token, mayHavePartiallyWritten)
}

func (l *HistoryCommitLedger) invalidateQueued(token uint64, mayHavePartiallyWritten bool) error {
	entry, ok := l.entry(token)
	if !ok || entry.State != HistoryCommitQueued {
		return ErrCommitNotPending
	}
	entry.State = HistoryCommitQuarantined
	entry.UnresolvedDelivery = mayHavePartiallyWritten
	entry.MayRemint = !mayHavePartiallyWritten
	entry.InvalidationPending = false
	entry.MayHavePartiallyWritten = mayHavePartiallyWritten
	if mayHavePartiallyWritten {
		l.unresolvedCount++
	}
	l.byToken[token] = entry
	l.noteCellRevisionProgress(entry)
	l.advanceQueueHeadAfterTerminal(token)
	return nil
}

// Ack accepts a terminal effect only for the layout generation that produced
// it. A stale acknowledgement remains in-flight for the caller's recovery
// policy; it never advances semantic handoff progress.
func (l *HistoryCommitLedger) Ack(token, frame, currentGeneration uint64) error {
	entry, ok := l.entry(token)
	if !ok {
		return ErrCommitNotInFlight
	}
	if entry.State == HistoryCommitDelivered {
		return ErrDuplicateCommitAck
	}
	if entry.State != HistoryCommitQueued {
		return ErrCommitNotInFlight
	}
	if entry.Commit.LayoutGeneration != currentGeneration {
		return ErrStaleLayoutGeneration
	}
	entry.State = HistoryCommitDelivered
	entry.AckFrame = frame
	entry.Failure = nil
	entry.MayHavePartiallyWritten = false
	// Transcript source can always rebuild its payload; nothing retains rendered
	// lines past ack (A2 第二刀后不再有 Active-origin 交付).
	entry.Commit.Lines = nil
	l.byToken[token] = entry
	l.noteCellRevisionProgress(entry)
	l.noteDeliveredCell(entry.Commit.CellID, 1)
	l.acksSinceCompact++
	l.advanceQueueHeadAfterTerminal(token)
	return nil
}

// nextQueuedToken returns the smallest live token greater than from that is
// still Queued, or 0 when none remains. It walks the cached
// ascending token slice; the walk is bounded by the number of consecutive
// terminal tokens after from, so the total cost is amortized O(1) per
// terminal transition across the ledger's lifetime.
func (l *HistoryCommitLedger) nextQueuedToken(from uint64) uint64 {
	tokens := l.orderedTokens()
	// Binary-search the first token above `from`, then scan forward only over
	// the terminal run. The previous implementation skipped the token prefix
	// with a linear walk, which is O(total ledger) per Ack — on resumed
	// sessions with tens of thousands of accumulated tokens that alone pinned
	// a core (production pprof: nextNonTerminalToken 9% flat). Acks proceed
	// oldest-first, so the forward scan stays amortized O(1) per transition.
	index := sort.Search(len(tokens), func(i int) bool { return tokens[i] > from })
	for ; index < len(tokens); index++ {
		if entry, ok := l.byToken[tokens[index]]; ok &&
			entry.State == HistoryCommitQueued {
			return tokens[index]
		}
	}
	return 0
}

// advanceQueueHeadAfterTerminal moves the queue-head cursor past token after a
// Queued -> terminal transition (Delivered or Quarantined). Terminal states are
// absorbing, so the head only ever moves forward and the bounded recompute scan
// stays amortized O(1) per terminal transition. Skipping this refresh pins the
// head on a terminal token and makes hasOlderQueuedToken report a phantom older
// effect forever, which deadlocks every later claim behind out-of-order
// rejection.
func (l *HistoryCommitLedger) advanceQueueHeadAfterTerminal(token uint64) {
	if l.queueHeadToken == token {
		l.queueHeadToken = l.nextQueuedToken(token)
	}
}

func (l *HistoryCommitLedger) Fail(token uint64, err error, mayHavePartiallyWritten bool) error {
	entry, ok := l.entry(token)
	if !ok || entry.State != HistoryCommitQueued {
		return ErrCommitNotInFlight
	}
	entry.State = HistoryCommitQuarantined
	entry.UnresolvedDelivery = true
	entry.MayRemint = false
	entry.Failure = err
	entry.MayHavePartiallyWritten = mayHavePartiallyWritten
	// A failed quarantine is always unresolved regardless of
	// MayHavePartiallyWritten.
	l.unresolvedCount++
	l.byToken[token] = entry
	l.noteCellRevisionProgress(entry)
	l.advanceQueueHeadAfterTerminal(token)
	return nil
}

// SettleUnresolvedWithoutReplay retires unresolved terminal deliveries in
// place instead of replacing native scrollback. Normal interaction must never
// replay history, so a range whose bytes cannot be proven (failed write, or an
// invalidated claimed token that may have partially landed) is quarantined:
// it stops counting as an unresolved delivery so ordered handoff can resume,
// while its source identity stays terminal so the same range is never minted
// twice. The trade-off is deliberate and visible: an unproven range is not
// re-emitted, and a partially written range may leave visible rows incomplete.
// Append-only delivery never rebuilds scrollback; the settle quarantines the
// unproven range in place instead.
func (l *HistoryCommitLedger) SettleUnresolvedWithoutReplay() bool {
	if l == nil || l.unresolvedCount == 0 {
		return false
	}
	settled := false
	for token, entry := range l.byToken {
		if !entry.Unresolved() {
			continue
		}
		entry.State = HistoryCommitQuarantined
		entry.UnresolvedDelivery = false
		entry.MayRemint = false
		entry.MayHavePartiallyWritten = false
		l.byToken[token] = entry
		settled = true
	}
	if settled {
		// The counter only ever counted the exact states retired above, so it
		// is safe to clear instead of rescanning the whole ledger.
		l.unresolvedCount = 0
	}
	return settled
}

func (l *HistoryCommitLedger) Entry(token uint64) (HistoryCommitEntry, bool) {
	entry, ok := l.entry(token)
	return entry.Clone(), ok
}

// Entries returns a token-ordered detached ledger view. Ordering is part of
// the terminal-effect contract: a presenter must consume the oldest eligible
// pending commit before newer history ranges.
func (l *HistoryCommitLedger) Entries() []HistoryCommitEntry {
	if l == nil || len(l.byToken) == 0 {
		return nil
	}
	tokens := l.orderedTokens()
	entries := make([]HistoryCommitEntry, 0, len(tokens))
	for _, token := range tokens {
		entry := l.byToken[token]
		entries = append(entries, entry.Clone())
	}
	return entries
}

// HasPending is allocation-free and is intended for scheduler decisions. The
// detached Entries view is deliberately reserved for diagnostics and callers
// that actually need payload ownership.
//
// The queue-head cursor answers this in O(1): head != 0 iff at least one Queued
// entry exists. Only externally constructed ledgers (tests that write byToken
// directly, bypassing Enqueue) leave the head unset; the ordered-token cache
// mismatch is the same signal orderedTokens() uses to detect them, and only
// then does this pay for a scan.
func (l *HistoryCommitLedger) HasPending() bool {
	if l == nil {
		return false
	}
	if l.queueHeadToken != 0 {
		return true
	}
	if len(l.tokens) != len(l.byToken) {
		return l.nextQueuedToken(0) != 0
	}
	return false
}

// DeliveredCellIDs 返回**已交付**（State=Delivered）的 cell 身份集合。
//
// 这是逐出守卫（§14.3 H3）需要的唯一事实：只有已进入原生 scrollback 的 cell
// 才允许离开驻留窗口。与 Entries() 不同，这里不克隆每条目的 payload（交付期
// 账本可有 8 万条、每条带 Commit.Lines），只读 Commit.CellID。调用方必须持有
// actor 互斥量（本方法不加锁）。
//
// 第二个返回值 known 表示"能否判定"：账本为空时为 false —— 既可能是首帧尚未
// 铸提交，也可能是该装配路径根本不产生提交，无法区分，调用方据此决定是否拦截。
func (l *HistoryCommitLedger) DeliveredCellIDs() (map[scene.CellID]bool, bool) {
	if l == nil || len(l.byToken) == 0 {
		return nil, false
	}
	if l.deliveredCellSnapshotValid {
		return l.deliveredCellSnapshot, true
	}
	snapshot := make(map[scene.CellID]bool, len(l.deliveredCellCounts))
	for id, count := range l.deliveredCellCounts {
		if count > 0 {
			snapshot[id] = true
		}
	}
	l.deliveredCellSnapshot = snapshot
	l.deliveredCellSnapshotValid = true
	return snapshot, true
}

// noteDeliveredCell maintains the incremental delivered-cell projection. It is
// called only where an entry enters/leaves the Delivered terminal state, so
// eviction checks no longer scan byToken.
func (l *HistoryCommitLedger) noteDeliveredCell(id scene.CellID, delta int) {
	if l == nil || id == 0 || delta == 0 {
		return
	}
	if l.deliveredCellCounts == nil {
		if delta < 0 {
			return
		}
		l.deliveredCellCounts = make(map[scene.CellID]int)
	}
	count := l.deliveredCellCounts[id] + delta
	if count <= 0 {
		delete(l.deliveredCellCounts, id)
	} else {
		l.deliveredCellCounts[id] = count
	}
	l.deliveredCellSnapshot = nil
	l.deliveredCellSnapshotValid = false
}

// DeliveryBlockers 报告"当前是否还有**不可证明交付**的 cell"（§14.3 H3 的
// 否定项）。逐出守卫在存在未决/可能部分写入的条目时必须整体停止：
// 这些条目对应的屏幕字节可能已经写出，也可能没有；此时逐出会让恢复路径
// 无法判断该补写还是跳过（R5 / partial-zero-write 互锁）。
//
// 与 DeliveredCellIDs 同一口径：不克隆 payload，只读状态位。
func (l *HistoryCommitLedger) DeliveryBlockers() (blocked bool, reason string) {
	if l == nil {
		return false, ""
	}
	for _, entry := range l.byToken {
		if entry.State == HistoryCommitDelivered {
			continue
		}
		switch entry.State {
		case HistoryCommitQueued:
			// 失效中：写声明仍在途，屏幕上可能有字节也可能没有 → 恢复路径
			// 需要先判定（比单纯"未交付"更强的阻断原因）。
			if entry.InvalidationPending || entry.MayHavePartiallyWritten || entry.UnresolvedDelivery {
				return true, "projection_unknown"
			}
			// 队列里还有未交付行：不能逐出（顺序语义：必须先交付再逐出）。
			return true, "unacked_rows"
		case HistoryCommitQuarantined:
			if entry.UnresolvedDelivery || entry.MayHavePartiallyWritten || entry.InvalidationPending {
				return true, "projection_unknown"
			}
			// 已结算的隔离终态（确定未写入 / 已确定不可重建）不阻断逐出。
		default:
			return true, "unsettled_delivery"
		}
	}
	return false, ""
}

// QueuedCount counts Queued entries by scanning the ledger. Diagnostic-only
// (env-gated trace): production emptiness/ordering decisions use the O(1)
// queue-head cursor instead.
func (l *HistoryCommitLedger) QueuedCount() int {
	if l == nil {
		return 0
	}
	count := 0
	for _, entry := range l.byToken {
		if entry.State == HistoryCommitQueued {
			count++
		}
	}
	return count
}

// holdsPlan reports whether the ledger still records any delivery lifecycle.
// Planning memoizes its *inputs*, never the ledger itself, so this is what lets
// a memo hit prove that the plan it claims to have reconciled still exists: a
// plan that produced candidates and was reconciled into a ledger that no longer
// holds any entry is a state the memo alone can never repair.
func (l *HistoryCommitLedger) holdsPlan() bool {
	return l != nil && (len(l.byToken) > 0 || len(l.compactedTerminalSources) > 0)
}

// prunableResolvedEntry 判定一个已终结的条目是否仍被任何读取方消费载荷。
// 保留集合只有一类：未决交付（UnresolvedDelivery）——settle 之前必须保持
// 可寻址。
//
// 其余终态（Delivered、settled 隔离、invalidated 且未部分写入）的载荷
// 无人再读，只剩"该来源已交付"这一身份事实，可压缩为 tombstone。
func prunableResolvedEntry(entry HistoryCommitEntry) bool {
	switch entry.State {
	case HistoryCommitDelivered:
		return true
	case HistoryCommitQuarantined:
		return !entry.UnresolvedDelivery
	default:
		return false
	}
}

// historyLedgerCompactHighWater/Target 是 P2-1 终态压缩的窗口门限。ledger 的
// live 库存超过高水位时，从最老 token 起把"已终结且载荷无人消费"的条目回收，
// 直到回落到目标水位。窗口化而非即时剪除：近期已确认条目对排障与 executor 断言
// 仍有价值（ack 帧、状态转换），而库存增长被硬性有界。测试可临时调小这两个值。
var (
	historyLedgerCompactHighWater = 4096
	historyLedgerCompactTarget    = 2048
)

// compactResolvedIfLarge 把 live 库存从高水位压回目标水位，返回回收条目数。
// 只有超过高水位才扫描，且每次最多扫一遍；被保留的非可剪除条目（未决交付、
// Acked+Active 前缀证明）不参与回收，因此库存上界 = 高水位 + 保留集合。
func (l *HistoryCommitLedger) compactResolvedIfLarge() int {
	if l == nil {
		return 0
	}
	if len(l.byToken) <= historyLedgerCompactHighWater {
		// 回落到水位以内：窗口复位，下一次越界立即压缩（保持既有语义）。
		l.acksSinceCompact = 0
		l.compactedOnce = false
		return 0
	}
	// 摊还窗口（2026-10-08 性能修复）：ledger 在恢复装载期一次性持有全量 token
	// （86k 条，多数为 Queued 保留集），「超过高水位」恒真；旧实现每个 ack 都
	// 全量扫描 + 逐条剪除，O(acks × ledger)。改为首次越界立即压缩，此后每积累
	// 一个窗口宽度（highWater-target）个 ack 再压缩一次。保留集合（Queued/
	// 未决交付）本就不参与回收，库存上界语义不变。
	step := historyLedgerCompactHighWater - historyLedgerCompactTarget
	if step < 1 {
		step = 1
	}
	if l.compactedOnce && l.acksSinceCompact < uint64(step) {
		return 0
	}
	l.compactedOnce = true
	l.acksSinceCompact = 0
	l.compactScans++
	// 快照一份有序 token：pruneEntry 会原地收缩 l.tokens，直接在内部切片上
	// range 会跳过/重复元素。
	tokens := append([]uint64(nil), l.orderedTokens()...)
	pruned := 0
	for _, token := range tokens {
		if len(l.byToken) <= historyLedgerCompactTarget {
			break
		}
		entry, ok := l.byToken[token]
		if !ok || !prunableResolvedEntry(entry) {
			continue
		}
		l.pruneEntry(token, entry)
		pruned++
	}
	return pruned
}

// pruneResolvedToken 在终态转换后回收单条目的全部索引与载荷（P2-1 ledger 终态
// 压缩）。返回是否发生剪除。调用方必须在条目不再被本回合后续读取之前调用（ack
// 之后 reducer 仍会用 Entry 取 Active-origin 的提交，而 Active 条目永不被剪除）。
func (l *HistoryCommitLedger) pruneResolvedToken(token uint64) bool {
	if l == nil {
		return false
	}
	entry, ok := l.byToken[token]
	if !ok || !prunableResolvedEntry(entry) {
		return false
	}
	l.pruneEntry(token, entry)
	return true
}

// pruneEntry 从全部索引里移除一个条目，并把其来源身份（阻断态时）转存为压缩
// tombstone。delete 与 range 组合是安全的：调用点按 token 逐个剪除，不依赖遍历
// 期间的一致快照。
func (l *HistoryCommitLedger) pruneEntry(token uint64, entry HistoryCommitEntry) {
	if entry.State == HistoryCommitDelivered {
		l.noteDeliveredCell(entry.Commit.CellID, -1)
	}
	delete(l.byToken, token)
	key := historyCommitKey(entry.Commit)
	// 同一 range key 可能已指向更新 token（Invalidated 非部分写入允许同区间重入队），
	// 只有仍指向本 token 时才删除，避免误删在册条目的登记。
	if l.byRange[key] == token {
		delete(l.byRange, key)
	}
	l.tokens = removeSortedToken(l.tokens, token)
	sourceKey := historyCommitSourceIdentity(entry.Commit)
	if tokens := l.bySource[sourceKey]; tokens != nil {
		delete(tokens, token)
		if len(tokens) == 0 {
			delete(l.bySource, sourceKey)
		}
	}
	// Delivered/Settled 等阻断态：身份必须留下。Invalidated 非部分写入不阻断
	//（既有语义），因此不留 tombstone。
	if entry.BlocksRemint() {
		if l.compactedTerminalSources == nil {
			l.compactedTerminalSources = make(map[historyCommitSourceKey]historyCommitTombstone)
		}
		block := historyCommitTombstone{
			epoch: entry.DeliveryEpoch,
			// settle 终态（不可重铸的隔离）跨代次永久阻断；Delivered 只阻断本代。
			permanent: entry.State == HistoryCommitQuarantined,
		}
		if block.epoch == 0 {
			block.epoch = l.currentDeliveryEpoch()
		}
		if previous, ok := l.compactedTerminalSources[sourceKey]; ok {
			// 同一来源可能先后在不同代次被剪除：永久阻断取或；代次取较新者
			// （代次单调递增，旧代次的墓碑表示已被更新的阻断吸收）。
			if previous.permanent {
				block.permanent = true
			}
			if previous.epoch > block.epoch {
				block.epoch = previous.epoch
			}
		}
		l.compactedTerminalSources[sourceKey] = block
	}
	l.compactedEntries++
}

// hasTerminalRecordForSource reports whether this source identity already blocks
// a second mint in the ledger's *current* delivery epoch. Delivered records from
// an earlier delivery epoch deliberately do not block: a session switch must be
// able to re-mint the same source identity so the loaded history is re-appended
// (native scrollback is append-only).
func (l *HistoryCommitLedger) hasTerminalRecordForSource(key historyCommitSourceKey) bool {
	if l == nil {
		return false
	}
	// A1-3 步 3b：游标早出——未铸造（且无墓碑，墓碑必然已铸造）的来源不可能
	// 有终态记录。
	if !l.mintedThrough(key) {
		return false
	}
	if l.tombstoneBlocksRemint(key) {
		return true
	}
	for token := range l.bySource[key] {
		entry, ok := l.byToken[token]
		if !ok {
			continue
		}
		if l.entryBlocksRemintInEpoch(entry) {
			return true
		}
	}
	return false
}

// hasResolvedRecordForSource reports whether this source identity was ever
// resolved (or is still live) in ANY delivery epoch. The acknowledgment path
// uses it to attribute a proof for a compacted token to the record that was
// minted: re-qualifying against the current epoch would quarantine every late
// ack that crosses a session switch as ErrCommitSourceChanged.
func (l *HistoryCommitLedger) hasResolvedRecordForSource(key historyCommitSourceKey) bool {
	if l == nil {
		return false
	}
	if !l.mintedThrough(key) {
		return false
	}
	if _, ok := l.compactedTerminalSources[key]; ok {
		return true
	}
	for token := range l.bySource[key] {
		entry, ok := l.byToken[token]
		if !ok {
			continue
		}
		if entry.BlocksRemint() {
			return true
		}
	}
	return false
}

func (l *HistoryCommitLedger) hasUnresolvedTerminalDelivery() bool {
	// Counter-backed O(1) predicate. The counter is monotonic: entries reach
	// failed or invalidated-with-partial-write and never revert to a resolved
	// state except through the explicit SettleUnresolvedWithoutReplay pass.
	return l != nil && l.unresolvedCount > 0
}

// pruneCompactedSourcesNotInTranscript 在 transcript 整体替换（会话装载）边界按
// 当前 transcript 有界化压缩来源墓碑：只保留 cellID 仍在 transcript 中的阻断身份。
//
// 背景（A1-3 步 3c / R5）：frontier 的「sourceKey ≤ frontier ⇒ 已铸造」只在单一
// transcript 代际内成立。会话装载会引入 key 低于旧 frontier 的新来源，此时 frontier
// 不再是精确的「已铸造」判据，因此阻断真相只能是墓碑本身；装载边界剪除已被移除
// 的 cell 的来源后，墓碑规模 ≤ 当前会话来源数（不再随历史交付行数无界增长）。
// 仍在新 transcript 的 cell 保留阻断：native scrollback 是 append-only，装载重放
// 同一来源绝不能重复追加。
func (l *HistoryCommitLedger) pruneCompactedSourcesNotInTranscript(cells []scene.TranscriptCell) {
	if l == nil || len(l.compactedTerminalSources) == 0 {
		return
	}
	present := make(map[scene.CellID]struct{}, len(cells))
	for index := range cells {
		present[cells[index].ID] = struct{}{}
	}
	for key := range l.compactedTerminalSources {
		if _, ok := present[key.cellID]; !ok {
			delete(l.compactedTerminalSources, key)
		}
	}
}

func (l *HistoryCommitLedger) hasOlderQueuedToken(token uint64) bool {
	// O(1) equivalent of the previous full-map scan: an earlier Queued token
	// exists exactly when the queue head is still older than token. See the
	// queueHeadToken field comment.
	return l != nil && l.queueHeadToken != 0 && l.queueHeadToken < token
}

func (l *HistoryCommitLedger) orderedTokens() []uint64 {
	if l == nil || len(l.byToken) == 0 {
		return nil
	}
	if len(l.tokens) == len(l.byToken) {
		// Fast path: every key went through Enqueue, so the cached ascending
		// slice is authoritative. Return the internal slice as a read-only
		// view: callers must only iterate it within the current actor turn
		// and must never mutate or retain it across ledger mutations
		// (Enqueue may shift elements in place). Production pprof showed the
		// previous per-call copy as a top allocation source on resumed
		// sessions where every Pending/Entries call copied the full history.
		return l.tokens
	}
	// Defensive fallback: an externally constructed ledger (tests, hand-rolled
	// state) bypassed Enqueue. Rebuild the ordering from the map so behavior
	// stays identical even though the cache never observed those keys.
	tokens := make([]uint64, 0, len(l.byToken))
	for token := range l.byToken {
		tokens = append(tokens, token)
	}
	sort.Slice(tokens, func(i, j int) bool { return tokens[i] < tokens[j] })
	return tokens
}

// Clone returns an independent ledger. AppState snapshots must never retain
// actor-owned maps or render-line slices.
func (l *HistoryCommitLedger) Clone() *HistoryCommitLedger {
	clone := NewHistoryCommitLedger()
	if l == nil {
		return clone
	}
	for token, entry := range l.byToken {
		clone.byToken[token] = entry.Clone()
	}
	for key, token := range l.byRange {
		clone.byRange[key] = token
	}
	for key, tokens := range l.bySource {
		cloneTokens := make(map[uint64]struct{}, len(tokens))
		for token := range tokens {
			cloneTokens[token] = struct{}{}
		}
		clone.bySource[key] = cloneTokens
	}
	if len(l.completedCells) > 0 {
		clone.completedCells = make(map[historyCommitCellKey]completedCellDelivery, len(l.completedCells))
		for key, record := range l.completedCells {
			clone.completedCells[key] = record
		}
	}
	if len(l.openCellRevisions) > 0 {
		clone.openCellRevisions = make(map[historyCommitCellKey]openCellRevision, len(l.openCellRevisions))
		for key, open := range l.openCellRevisions {
			clone.openCellRevisions[key] = open
		}
	}
	if len(l.deliveredCellCounts) > 0 {
		clone.deliveredCellCounts = make(map[scene.CellID]int, len(l.deliveredCellCounts))
		for id, count := range l.deliveredCellCounts {
			clone.deliveredCellCounts[id] = count
		}
	}
	if len(l.compactedTerminalSources) > 0 {
		clone.compactedTerminalSources = make(map[historyCommitSourceKey]historyCommitTombstone, len(l.compactedTerminalSources))
		for key, block := range l.compactedTerminalSources {
			clone.compactedTerminalSources[key] = block
		}
	}
	clone.deliveryEpoch = l.deliveryEpoch
	clone.compactedEntries = l.compactedEntries
	clone.acksSinceCompact = l.acksSinceCompact
	clone.compactedOnce = l.compactedOnce
	clone.compactScans = l.compactScans
	clone.queueHeadToken = l.queueHeadToken
	clone.unresolvedCount = l.unresolvedCount
	clone.mintedFrontier = l.mintedFrontier
	clone.mintedFrontierValid = l.mintedFrontierValid
	clone.tokens = append([]uint64(nil), l.tokens...)
	return clone
}

func (l *HistoryCommitLedger) entry(token uint64) (HistoryCommitEntry, bool) {
	if l == nil || l.byToken == nil {
		return HistoryCommitEntry{}, false
	}
	entry, ok := l.byToken[token]
	return entry, ok
}

// insertSortedToken inserts token into the ascending slice s and returns it.
// s must already be sorted ascending; token is assumed absent (Enqueue is the
// only insertion point and terminal compaction removes the mirror entry
// together with its byToken key, so duplicates cannot occur).
func insertSortedToken(s []uint64, token uint64) []uint64 {
	at := sort.Search(len(s), func(i int) bool { return s[i] >= token })
	s = append(s, 0)
	copy(s[at+1:], s[at:])
	s[at] = token
	return s
}

// removeSortedToken removes token from the ascending slice s and returns it.
// The slice mirrors byToken keys; terminal compaction is its only removal path.
func removeSortedToken(s []uint64, token uint64) []uint64 {
	at := sort.Search(len(s), func(i int) bool { return s[i] >= token })
	if at >= len(s) || s[at] != token {
		return s
	}
	copy(s[at:], s[at+1:])
	return s[:len(s)-1]
}
