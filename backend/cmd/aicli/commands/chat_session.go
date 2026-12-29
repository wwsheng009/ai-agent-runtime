package commands

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/aiclipaths"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	runtimegoal "github.com/wwsheng009/ai-agent-runtime/internal/goal"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/planmode"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	runtimeprofileinput "github.com/wwsheng009/ai-agent-runtime/internal/profileinput"
	runtimeprompt "github.com/wwsheng009/ai-agent-runtime/internal/prompt"
	"github.com/wwsheng009/ai-agent-runtime/internal/prompt/toolguidance"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolargs"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const (
	chatRuntimeContextProviderName    = sessionmeta.LegacyAICLIProviderName
	chatRuntimeContextProtocol        = sessionmeta.LegacyAICLIProviderProtocol
	chatRuntimeContextModel           = sessionmeta.LegacyAICLIModel
	chatRuntimeContextReasoningEffort = sessionmeta.LegacyAICLIReasoningEffort
	chatRuntimeContextApprovalReuse   = sessionmeta.LegacyAICLIApprovalReuse
	chatRuntimeContextStream          = sessionmeta.LegacyAICLIStream
	chatRuntimeContextFastMode        = sessionmeta.LegacyAICLIFastMode
	chatRuntimeContextDisableTools    = sessionmeta.LegacyAICLIDisableTools
	chatRuntimeContextDebugMode       = sessionmeta.LegacyAICLIDebugMode
	chatRuntimeContextMessageCount    = sessionmeta.LegacyAICLIMessageCount
	chatRuntimeContextProfileName     = sessionmeta.LegacyAICLIProfileName
	chatRuntimeContextProfileAgent    = sessionmeta.LegacyAICLIProfileAgent
	chatRuntimeContextProfileRoot     = sessionmeta.LegacyAICLIProfileRoot
)

type ChatSessionListFilter struct {
	State     runtimechat.SessionState
	Protocol  string
	Provider  string
	Model     string
	Workspace string
	Query     string
	Limit     int
	// HideSubagentSessions 由面向用户的会话列表显式开启。子 agent 创建的
	// 子会话会继承父会话的工作目录，若不过滤，它们会和用户会话混在一起；
	// 默认关闭以保持内部调用方（导出、清理、对账等）的既有范围不变。
	HideSubagentSessions bool
}

func newChatSessionManagerWithRuntimeConfig(dir string, runtimeConfig *runtimecfg.RuntimeConfig, runtimeConfigFile, explicitUserID string) (*runtimechat.SessionManager, string, string, error) {
	resolvedDir := strings.TrimSpace(dir)
	if resolvedDir == "" {
		if runtimeConfig != nil {
			resolved := sessionruntime.ResolvePaths(sessionruntime.ResolveOptions{
				Config:     runtimeConfig,
				ConfigFile: runtimeConfigFile,
				Mode:       sessionruntime.ModeCLILocal,
			})
			resolvedDir = strings.TrimSpace(resolved.SessionDir)
		}
		if resolvedDir == "" {
			resolvedDir = resolveDefaultChatSessionDir()
		}
	}

	storageConfig := runtimechat.DefaultPersistentSessionStorageConfig(resolvedDir)
	if runtimeConfig != nil {
		storageConfig.Backend = runtimeConfig.Sessions.Backend
		storageConfig.Path = runtimeConfig.Sessions.StorePath
		storageConfig.HistoryPageMessages = runtimeConfig.Sessions.HistoryPageMessages
		storageConfig.HistoryPageBytes = runtimeConfig.Sessions.HistoryPageBytes
		storageConfig.MaxInlineMessageBytes = runtimeConfig.Sessions.MaxInlineMessageBytes
		storageConfig.SQLiteCacheKiB = runtimeConfig.Sessions.SQLiteCacheKiB
		storageConfig.BusyTimeout = runtimeConfig.Sessions.BusyTimeout
	}
	// C 档驻留降级开关（默认关闭：不窗口化、不逐出、不懒加载）。
	// 设计：docs/plan/aicli-transcript-residency-and-lazy-history-design-20261020.md §15.1
	applyTranscriptResidencyConfig(runtimeConfig, resolvedDir)
	storage, err := runtimechat.OpenPersistentSessionStorage(storageConfig)
	if err != nil {
		return nil, "", "", err
	}

	cfg := runtimechat.DefaultSessionManagerConfig()
	cfg.CleanupInterval = 6 * time.Hour
	cfg.IdleTimeout = 72 * time.Hour

	userID := sessionruntime.ResolveSessionUserID(sessionruntime.IdentitySource{
		CLIUserID: strings.TrimSpace(explicitUserID),
		Config:    runtimeConfig,
		CLILocal:  true,
	})
	return runtimechat.NewSessionManager(storage, cfg), userID, resolvedDir, nil
}

func resolveDefaultChatSessionDir() string {
	return aiclipaths.DefaultSessionsDir()
}

func resolveDefaultChatLogDir() string {
	return aiclipaths.DefaultChatLogsDir()
}

// ResolveDefaultChatLogDir exposes the default chat log directory for command flags and callers
// outside the commands package.
func ResolveDefaultChatLogDir() string {
	return resolveDefaultChatLogDir()
}

func resolveChatSessionUserID() string {
	return sessionruntime.ResolveSessionUserID(sessionruntime.IdentitySource{CLILocal: true})
}

func loadRequestedRuntimeSession(ctx context.Context, manager *runtimechat.SessionManager, userID, sessionID string, resume bool) (*runtimechat.Session, error) {
	return loadRequestedRuntimeSessionWithFilter(ctx, manager, userID, sessionID, resume, ChatSessionListFilter{})
}

func loadRequestedRuntimeSessionWithFilter(ctx context.Context, manager *runtimechat.SessionManager, userID, sessionID string, resume bool, filter ChatSessionListFilter) (*runtimechat.Session, error) {
	if manager == nil {
		return nil, nil
	}

	if trimmedID := strings.TrimSpace(sessionID); trimmedID != "" {
		session, err := manager.Get(ctx, trimmedID)
		if err != nil {
			return nil, err
		}
		// 显式会话 ID 加载不做用户归属校验：会话库由多个身份平面共享
		// （web/server 请求默认落到 "anonymous"，本地 CLI 解析 OS 用户），
		// 归属差异不代表越权访问。拒绝加载会让跨平面创建的会话无法续接，
		// 因此按显式 ID 加载时直接继续（不新增直连终端写入，见
		// TestChatInteractiveDirectWriterInventory 迁移门禁）。
		return session, nil
	}

	if !resume {
		return nil, nil
	}

	session, err := loadLatestResumableRuntimeSessionExcludingWithFilter(ctx, manager, userID, "", filter)
	if err != nil {
		if errors.Is(err, runtimechat.ErrSessionNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return session, nil
}

// stampResumeCacheLineage 给「从持久化历史续接」的运行时会话打 cache lineage
// 标签（§8.4 窄读法）：resume 表示本次运行续接的是持久化会话，其前缀缓存 key
// 连续性由 session id + 持久化 epoch 既有机制保证（本标签不改变任何行为）。
// 两条纪律：
//   - 只在确有对话历史时打标——空会话没有可续接的前缀，贴 resume 标签是误导；
//   - 必须回写存储——actor/executor 每轮从 store 重新加载会话，只改内存副本
//     会在下一轮丢失标签。回写失败只丢标签（best-effort 告警），不影响恢复。
func stampResumeCacheLineage(session *ChatSession, runtimeSession *runtimechat.Session) {
	if runtimeSession == nil || len(runtimeSession.GetMessages()) == 0 {
		return
	}
	runtimeSession.SetContext(agent.CacheLineageModeSessionContextKey, agent.CacheLineageModeResume)
	if session == nil || session.SessionManager == nil {
		return
	}
	if err := session.SessionManager.Update(context.Background(), runtimeSession); err != nil {
		warnIfChatSessionSyncFails(session, "persist cache lineage resume stamp", err)
	}
}

func restoreChatStateFromRuntimeSession(session *ChatSession, runtimeSession *runtimechat.Session) error {
	if session == nil || runtimeSession == nil {
		return nil
	}

	session.runtimeSessionUnpersisted = false
	previousSessionID := currentRuntimeSessionID(session)
	restoredRuntimeSession := runtimeSession.CloneWithoutHistory()
	if restoredRuntimeSession == nil {
		return runtimechat.ErrInvalidSession
	}
	if err := replaceRuntimeMessages(session, runtimeSession.History); err != nil {
		return err
	}
	restoredRuntimeSession.History = session.Messages
	restoredRuntimeSession.HistoryLoaded = runtimeSession.HistoryLoaded
	setChatRuntimeSessionPointer(session, restoredRuntimeSession)
	restoreLegacyRequestProgress(session)
	// Admission belongs to this session, not the previous CLI conversation.
	// Startup --add-dir entries are applied separately after restoration.
	rawRoots, _ := restoredRuntimeSession.GetContext(chatAllowedRootsContextKey)
	session.AllowedRoots = normalizePersistedAllowedRoots(rawRoots)
	updateChatRuntimeEventBridgePrimarySession(session)
	clearChatTurnRecovery(session)
	if !strings.EqualFold(strings.TrimSpace(previousSessionID), strings.TrimSpace(runtimeSession.ID)) {
		resetStableSharedToolSurface(session)
		// 会话身份已切换：上一会话的恢复态作答投影与“已检查”标记都不得泄漏到新会话。
		clearRestoredPendingPrompt(session)
		resetRestoredPendingPromptCheck(session)
	}
	session.MsgCount = countRuntimeUserMessages(session.Messages)
	session.TurnRequestCount = 0
	session.turnPrimed = false
	resetChatTurnTokenUsage(session)
	// 方案 2（工作区权威锚点）：恢复会话时优先用持久化的 workspace_path 固化
	// 会话工作区锚点（workspace 绑定属于会话身份，N9：不随 cwd 漂移）。必须在
	// hydrateChatProfileIdentityFromResumedSession 改写 ProfileRoot 之前执行，
	// 使锚点来自会话持久化状态而不是 profile 配置目录。
	freezeChatWorkspaceAnchor(session, nil, runtimeSessionWorkspacePath(runtimeSession))
	restoreChatRuntimeContext(session)
	// A4 resume 半程（Batch 11a）：把持久化的 profile 身份读回会话，并按该引用
	// 重新解析投影生效面（prompt/tools/skills/mcp 与身份一致；也避免下一次 sync
	// 因内存字段为空而删除 sessionmeta 里的 profile_ref）。启动路径解析出的显式/
	// 默认 profile 在 restore 之后投影，优先级更高（chat_setup.go:248-254）。
	if resumedProfileRef := hydrateChatProfileIdentityFromResumedSession(session); resumedProfileRef != "" {
		chatReapplyResumedProfileState(session, resumedProfileRef)
	}
	restoreChatRouteTransparency(session, session.RuntimeSession)
	restoreChatContextTokenUsage(session, session.RuntimeSession)
	// 持久化的窗口值可能来自旧配置（例如 max_context_tokens 上调前），而窗口
	// 解析优先取该缓存。恢复时用当前配置能力对账一次，让 /resume 不必依赖
	// 新建会话或 /model 重选就能显示正确窗口；此时 Interaction 可能尚未就绪，
	// 这里只做静默对齐，由后续状态渲染展示新值。
	reconcileChatContextWindowWithConfig(session, false)
	restoreChatTokenCount(session, session.RuntimeSession)
	refreshChatTitleMetadata(session)
	syncChatLoggerSessionMetadata(session)
	// 恢复会话时把当前 loopback 地址写成该会话的绑定，使后续
	// `aicli resume <id> --pprof/--debug` 能复用同一端口（mesh/bindings/，S3）。
	if !session.Ephemeral {
		persistChatMeshBindingForSession(session)
	}
	// mesh：会话恢复/切换后把活动会话写进本进程节点档案（S2）。
	syncChatMeshSession(session)
	if session.Interaction != nil {
		session.Interaction.RefreshStatus("")
	}
	return nil
}

// resetChatConversationRenderPlane clears both render data planes after a new
// session is created:
//   - bridge side: rebuilds renderEncoder/renderScene so sceneSnapshot() starts
//     empty (web client fallback source when the unified renderer is disabled);
//   - uiActor side: posts an empty ReplaceTranscriptAction so the semantic
//     transcript (web client primary source) no longer contains previous cells.
//
// It is a no-op when the corresponding plane is absent or the bridge has an
// active model run (matching replaceCanonicalHistoryProjection semantics).
func resetChatConversationRenderPlane(session *ChatSession) {
	if session == nil {
		return
	}
	if b := session.RuntimeEventBridge; b != nil {
		b.resetRenderPlaneForNewSession()
	}
	if session.Interaction != nil {
		session.Interaction.resetTranscriptForNewSession()
	}
}

// createNewRuntimeConversation builds a brand-new runtime session in memory.
// The empty shell is not written to durable storage yet: the first real
// conversation content (or an explicit /new hand-off) opens the session store.
func createNewRuntimeConversation(session *ChatSession, title string) error {
	if session == nil || session.SessionManager == nil {
		return fmt.Errorf("会话管理未启用")
	}
	if strings.TrimSpace(session.SessionUserID) == "" {
		return fmt.Errorf("session user id cannot be empty")
	}

	// Bootstrap also uses this helper for the first empty shell. Only rotate
	// chat-log/artifact paths when replacing an already-bound conversation.
	rotateDiagnostics := session.RuntimeSession != nil

	runtimeSession := runtimechat.NewSession(session.SessionUserID)
	if cfg := session.SessionManager.GetConfig(); cfg != nil && cfg.TTL > 0 {
		runtimeSession.SetTTL(cfg.TTL)
	}
	if strings.TrimSpace(title) != "" {
		runtimeSession.UpdateTitle(title)
	}

	if err := replaceRuntimeMessages(session, nil); err != nil {
		return err
	}
	session.MsgCount = 0
	session.TurnRequestCount = 0
	session.turnPrimed = false
	resetChatConversationTokenUsage(session)
	if rotateDiagnostics {
		session.AllowedRoots = nil
	}
	runtimeSession.SetContext(chatAllowedRootsContextKey, append([]string(nil), session.AllowedRoots...))
	setChatRuntimeSessionPointer(session, runtimeSession)
	// 方案 2（工作区权威锚点）：新会话建立时解析一次当前工作区并固化。此后
	// profile 热切换/配置覆盖不再改写它，/profile use 不会漂移工作目录。
	freezeChatWorkspaceAnchor(session, loadRuntimeToolConfig(session.Config, session), "")
	updateChatRuntimeEventBridgePrimarySession(session)
	// --- 新会话持久化状态与落库策略 ---
	//
	// Ephemeral 会话没有磁盘存储，但仍需在内存 session store 中注册，
	// 首次 sync 会按既有 Update 语义写入内存存储。
	//
	// 非 Ephemeral 会话统一标记 runtimeSessionUnpersisted=true（尚未落库），
	// 然后按存储类型决定首次落库时机：
	//   - Eager 存储（runtime-server / in-memory / file）：立即 sync。
	//     首次 sync 看到 unpersisted=true 直接走 Save（创建语义），
	//     不再依赖 "Update 失败 -> ErrSessionNotFound -> fallback Save"
	//     的错误探测路径；会话 ID 在首次 Save 后即可用可列出。
	//   - Deferred 存储（local lazy SQLite）：保持空 shell 在内存中，
	//     首次真实内容或内容 shutdown 时由 ensureChatRuntimeSessionPersisted
	//     触发 Save，避免启动时打开大 SQLite 数据库。
	if session.Ephemeral {
		session.runtimeSessionUnpersisted = false
	} else {
		session.runtimeSessionUnpersisted = true
	}
	clearChatTurnRecovery(session)
	clearRestoredPendingPrompt(session)
	resetRestoredPendingPromptCheck(session)
	resetStableSharedToolSurface(session)
	// /new 同时清空「仅本会话」的 MCP 覆盖并回收临时连接：--session 不跨对话延续。
	resetSessionScopedMCP(session)
	// 新会话也记录当前 loopback 地址：后续 `aicli resume <id> --pprof/--debug`
	// 能回到同一端口（mesh/bindings/，S3）。
	if !session.Ephemeral {
		persistChatMeshBindingForSession(session)
	}
	if rotateDiagnostics {
		if err := rotateChatSessionDiagnostics(session); err != nil {
			return err
		}
	}
	ensureChatSystemPromptMessage(session)
	// 落库时机：Ephemeral / Eager 存储立即 sync；Deferred 存储保持空 shell，
	// 首次真实内容或内容 shutdown 时由 ensureChatRuntimeSessionPersisted 触发。
	if session.Ephemeral || !sessionStorageDefersDurableOpen(session.SessionManager.GetStorage()) {
		if err := syncRuntimeSessionFromChat(session); err != nil {
			return err
		}
	}
	refreshChatTitleMetadata(session)
	syncChatLoggerSessionMetadata(session)
	if session.Interaction != nil {
		session.Interaction.RefreshStatus("")
	}
	// /new 契约：新会话必须清空渲染数据面。旧会话的 cells 不得残留在
	// uiActor 语义 transcript（micro web client screen snapshot 的第一数据源）
	// 或 bridge Scene 快照中，否则 "已创建新会话" 信息块会与旧消息混排。
	resetChatConversationRenderPlane(session)
	// mesh：新会话成为本进程的活动会话（S2）。
	syncChatMeshSession(session)
	return nil
}

// rotateChatSessionDiagnostics starts a fresh chat-log/artifact session for
// /new so Chat Log / Debug / HTTP / Shell paths no longer point at the previous
// conversation's diagnostic directory.
func rotateChatSessionDiagnostics(session *ChatSession) error {
	if session == nil {
		return nil
	}
	if session.Logger != nil {
		// /new 之后目录名必须等于新运行时会话 ID：此处 session.RuntimeSession
		// 已在 createNewRuntimeConversation 中替换为新会话，直接采用其 ID，
		// 避免先生成一个临时 chat log ID 再改名。
		if err := session.Logger.RotateSessionWithID(currentRuntimeSessionID(session)); err != nil {
			return fmt.Errorf("rotate chat log session: %w", err)
		}
	}
	if session.runtimeHTTPCapture != nil {
		session.runtimeHTTPCapture.Reset()
		session.runtimeHTTPCapture.SetArtifactDir(currentRuntimeHTTPArtifactDir(session))
	}
	session.localShellArtifactMu.Lock()
	session.localShellArtifactCounter = 0
	session.lastLocalShellArtifactPath = ""
	session.localShellArtifactMu.Unlock()
	session.ImagePaths = nil
	clearChatImageTokenMarks(session)
	return nil
}

// sessionStorageDefersDurableOpen reports whether the store intentionally
// delays opening its durable backend. The local lazy SQLite wrapper exposes
// Opened() for this probe; other backends create/open eagerly.
func sessionStorageDefersDurableOpen(storage runtimechat.SessionStorage) bool {
	type openedProbe interface{ Opened() bool }
	_, ok := storage.(openedProbe)
	return ok
}

// ensureChatRuntimeSessionPersisted flushes an in-memory new session into the
// durable store before actor/runtime paths that require a Loadable row.
func ensureChatRuntimeSessionPersisted(session *ChatSession) error {
	if session == nil || !session.runtimeSessionUnpersisted {
		return nil
	}
	if err := syncRuntimeSessionFromChat(session); err != nil {
		return err
	}
	// First durable flush is also the first safe moment to warm the actor;
	// bootstrap intentionally skipped warmup for unpersisted shells.
	if session.LocalRuntimeHost != nil && currentChatActorWarmup(session, currentRuntimeSessionID(session)) == nil {
		startChatActorWarmup(session)
	}
	return nil
}

// ensureSessionDurableBeforeActor makes "an actor's session row exists in the
// durable store" an explicit entry invariant for the local host: the actor
// factory and turn entry points call it before creating/looking up an actor,
// so a deferred-storage shell (runtimeSessionUnpersisted) can never surface as
// a mid-turn SESSION_NOT_FOUND from durable-dependent tools such as
// enter_plan_mode. It is idempotent and free for already-persisted sessions.
func ensureSessionDurableBeforeActor(session *ChatSession) error {
	if session == nil || !session.runtimeSessionUnpersisted {
		return nil
	}
	sessionID := currentRuntimeSessionID(session)
	if err := ensureChatRuntimeSessionPersisted(session); err != nil {
		return fmt.Errorf("session %s must be durable before actor startup: %w", sessionID, err)
	}
	return nil
}

// ensureSessionRowLoadable is the actor-creation probe (plan A2-a). It verifies
// the store can Load the row an actor is about to be built for, and gives the
// host one recovery attempt (restore from the in-memory snapshot) before
// failing actor creation at the entry boundary instead of mid-turn.
func ensureSessionRowLoadable(ctx context.Context, store runtimechat.SessionStorage, sessionID string, session *ChatSession) error {
	if store == nil {
		return fmt.Errorf("chat session storage is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := store.Load(ctx, sessionID); err == nil {
		return nil
	} else if !errors.Is(err, runtimechat.ErrSessionNotFound) {
		return fmt.Errorf("load session %s before actor startup: %w", sessionID, err)
	}
	if err := restoreChatRuntimeSessionRow(ctx, session, sessionID); err != nil {
		return fmt.Errorf("session %s is not loadable and could not be restored: %w", sessionID, err)
	}
	if _, err := store.Load(ctx, sessionID); err != nil {
		return fmt.Errorf("session %s is still not loadable after restore: %w", sessionID, err)
	}
	return nil
}

// restoreChatRuntimeSessionRow rebuilds a missing durable session row from the
// in-memory snapshot held by this process. It is the host half of the actor's
// EnsureSession self-heal hook: it runs only after a Load/Update returned
// ErrSessionNotFound, refuses to touch a different (or closed/archived)
// session, and can be disabled with AICLI_SESSION_SELF_HEAL=0.
func restoreChatRuntimeSessionRow(ctx context.Context, session *ChatSession, sessionID string) error {
	if session == nil || session.SessionManager == nil || session.RuntimeSession == nil {
		return fmt.Errorf("chat session is not configured")
	}
	requested := strings.TrimSpace(sessionID)
	if requested == "" {
		return fmt.Errorf("session id is required")
	}
	liveID := strings.TrimSpace(session.RuntimeSession.ID)
	if liveID != requested {
		return fmt.Errorf("refusing to restore session %s: host snapshot holds %s", requested, liveID)
	}
	switch session.RuntimeSession.State {
	case runtimechat.StateClosed, runtimechat.StateArchived:
		return fmt.Errorf("refusing to restore %s session %s", session.RuntimeSession.State, requested)
	}
	if !localChatSessionSelfHealEnabled() {
		return fmt.Errorf("session self-heal disabled by AICLI_SESSION_SELF_HEAL")
	}
	if session.runtimeSessionUnpersisted {
		// Actor already exists at this point, so flush without re-triggering
		// the warmup path.
		return syncRuntimeSessionFromChat(session)
	}
	storage := session.SessionManager.GetStorage()
	if storage == nil {
		return fmt.Errorf("chat session storage is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// Save may mutate the object it receives (remote backends backfill server
	// assigned fields), so hand over a shallow copy instead of the live one.
	snapshot := *session.RuntimeSession
	if err := storage.Save(ctx, &snapshot); err != nil {
		return fmt.Errorf("restore session %s: %w", requested, err)
	}
	return nil
}

// localChatSessionSelfHealEnabled gates the actor-side session self-heal.
// Default on; AICLI_SESSION_SELF_HEAL=0/false/off/no disables it so operators
// can fall back to strict SESSION_NOT_FOUND errors.
func localChatSessionSelfHealEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AICLI_SESSION_SELF_HEAL"))) {
	case "0", "false", "no", "off", "disable", "disabled":
		return false
	default:
		return true
	}
}

func loadRuntimeConversation(session *ChatSession, sessionID string) error {
	if session == nil || session.SessionManager == nil {
		return fmt.Errorf("会话管理未启用")
	}
	// 同步装载阶段（读取会话元数据 + 恢复 canonical 展示历史）先亮出恢复进度：
	// 这一段的耗时完全发生在命令返回之前，动态栏是唯一可见的反馈通道。
	//
	// 成功路径不在这里清除：后续阶段（replayLoadedSessionHistory 的回放、后台
	// 补齐的收尾）会接手进度行。提前清除会让底部保留区先收缩一行——历史区域
	// 随即多出一行，正好落进进度行原来的位置（用户看到「历史覆盖状态栏」，而
	// 且恰恰发生在最重的那次渲染之前）。只有确定没有后续阶段（空会话）时才在
	// 本函数内收尾。
	showChatResumeProgress(session, chatResumeProgressPhaseLoad, 0, 0)
	failLoad := func(err error) error {
		clearChatResumeProgress(session)
		return err
	}

	runtimeSession, err := session.SessionManager.Get(context.Background(), sessionID)
	if err != nil {
		return failLoad(err)
	}
	stampResumeCacheLineage(session, runtimeSession)
	// 与 loadRequestedRuntimeSessionWithFilter 保持一致：/resume、/load 按显式
	// ID 切换时不校验用户归属，否则 web/server 平面创建的会话在 CLI 无法续接。
	if err := applyRuntimeSessionExecutionContext(session, runtimeSession); err != nil {
		return failLoad(err)
	}
	if err := ensureRuntimeSessionCompatible(session, runtimeSession); err != nil {
		return failLoad(err)
	}
	if err := restoreChatStateFromRuntimeSession(session, runtimeSession); err != nil {
		return failLoad(err)
	}
	// G4 rearm 闸（同 resumeLatestRuntimeConversation）：按 ID 加载的历史会话
	// 若带 active goal，同样默认不自动续跑。
	disarmGoalContinuationAfterRestore(session)
	ensureChatSystemPromptMessage(session)
	if err := syncRuntimeSessionFromChatPreservingUpdatedAt(session); err != nil {
		return failLoad(err)
	}
	// Phase 1: 恢复后回放 canonical 完整转录（session_messages），而不是
	// 压缩/截断后的热上下文投影（session_prompt_messages）。best-effort：
	// 后端不支持分页或加载失败时保持投影展示，不阻塞恢复流程。
	showChatResumeProgress(session, chatResumeProgressPhaseRestore, 0, 0)
	loadResumeCanonicalHistory(session, sessionID)
	parkRestoredTeamAfterInteractiveResume(session)
	// 只有统一渲染会话才有「回放 + 后台补齐」的接手链（replayLoadedSessionHistory
	// 会刷新并最终清除进度行）；legacy/plain 的 printResumeSuccess 是一次性直写，
	// 没有接手者，必须在本函数内收尾，否则进度行会永久留在状态栏上。
	if !unifiedDirectInteractiveOutput(session) || (!hasVisibleChatHistory(session) && !session.resumeHistoryDeferredPending()) {
		clearChatResumeProgress(session)
	}
	return nil
}

// loadResumeCanonicalHistory 逐页读取 canonical 完整转录并填充
// session.ResumeHistory（仅用于展示，不参与模型上下文）。
// SQLite 等分页后端（SessionStorageHistoryPager）从最新页往前翻页取回全量；
// 文件/内存等无分页后端保持投影历史不变。
//
// 会话内 /resume、/load：统一渲染（窗口化恢复开启）时只同步装载最新一页，更早
// 的页登记给首帧之后的 startDeferredResumeHistoryLoad 逐页读取、逐页绘制；没有
// 增量绘制通道（plain / JSON / legacy 输出）时保持原有的一次性同步装载，保证
// 这些平面的输出顺序与内容完全不变。
func loadResumeCanonicalHistory(session *ChatSession, sessionID string) {
	// 默认恢复视图（非 --full 且热上下文带 compact 检查点）：compact 之前的历史
	// 已被摘要覆盖，不再从 canonical 转录回放，直接以恢复出的热上下文
	// （session.Messages）切出 checkpoint 之后的新增消息作为展示历史。
	// --full 保持原有的 canonical 全量回放。
	if session.resumeHistoryCompactViewPreferred() {
		applyResumeCompactView(session)
		return
	}
	session.markResumeHistoryCompactView(false)
	first, ok := loadNewestResumeHistoryPage(session, sessionID)
	if !ok || !first.HasMore {
		return
	}
	// 更早的页仍待装载：动态栏亮出恢复阶段行（具体计数在后台补齐任务读到
	// 首页 Total 后更新；这里先覆盖窗口化之前的同步装载窗口）。
	showChatResumeProgress(session, chatResumeProgressPhaseRestore, len(first.Messages), first.Total)
	if chatWindowedResumeHistoryEnabled(session) {
		session.deferResumeHistoryCompletionWithProgress(sessionID, first.NextBeforeSeq, first.Total, len(first.Messages))
		return
	}
	pages := fetchOlderResumeHistoryPages(context.Background(), session.SessionManager, sessionID, first.NextBeforeSeq)
	if len(pages) == 0 {
		return
	}
	session.prependResumeHistoryPages(session.resumeHistoryGenerationValue(), pages)
}

// loadResumeCanonicalHistoryForStartup 是启动恢复（aicli resume / chat --resume /
// --session）专用入口。启动关键路径的目标是让 composer 尽早出现在屏幕上：
// 同步只装载最新一页（多数会话一页即全量，行为与一次性装载完全一致），
// 更早的页交给首帧之后的 startDeferredResumeHistoryLoad 补齐。
// 窗口化被 env 关闭时退化为一次性同步装载。
func loadResumeCanonicalHistoryForStartup(session *ChatSession, sessionID string) {
	// 与 loadResumeCanonicalHistory 相同的默认口径：带 compact 检查点的会话走
	// 「compact 后视图」，避免启动首帧回放全量 canonical 转录；--full 保持原行为。
	if session.resumeHistoryCompactViewPreferred() {
		applyResumeCompactView(session)
		return
	}
	session.markResumeHistoryCompactView(false)
	first, ok := loadNewestResumeHistoryPage(session, sessionID)
	if !ok || !first.HasMore {
		return
	}
	// 与 loadResumeCanonicalHistory 相同：先亮出阶段行，后台补齐任务接手。
	showChatResumeProgress(session, chatResumeProgressPhaseRestore, len(first.Messages), first.Total)
	if !chatWindowedResumeHistoryEnabled(session) {
		pages := fetchOlderResumeHistoryPages(context.Background(), session.SessionManager, sessionID, first.NextBeforeSeq)
		if len(pages) > 0 {
			session.prependResumeHistoryPages(session.resumeHistoryGenerationValue(), pages)
		}
		return
	}
	session.deferResumeHistoryCompletionWithProgress(sessionID, first.NextBeforeSeq, first.Total, len(first.Messages))
}

// resumeHistoryHasCompactionCheckpoint 报告一组消息里是否存在最近一次 compact
// 的检查点（context_stage=compaction）。compact 摘要只存在于热上下文投影里，
// canonical 转录不保证保留该标记，因此默认视图只依据恢复出的 session.Messages
// 判断；检测不到时保持原有的 canonical 全量回放。
func resumeHistoryHasCompactionCheckpoint(messages []runtimetypes.Message) bool {
	for index := len(messages) - 1; index >= 0; index-- {
		stage := strings.TrimSpace(messages[index].Metadata.GetString("context_stage", ""))
		if strings.EqualFold(stage, "compaction") {
			return true
		}
	}
	return false
}

// resumeCompactBoundaryFromContext 读取存储层镜像的 compact 边界快照
// （runtimechat.ContextCompactBoundary）。消息级 checkpoint 扫描 miss
// （投影损坏 / legacy 重建丢标记）时，它是 canonical 层权威兜底。
func resumeCompactBoundaryFromContext(session *ChatSession) (runtimechat.CompactBoundary, bool) {
	if session == nil {
		return runtimechat.CompactBoundary{}, false
	}
	var (
		value interface{}
		ok    bool
	)
	withChatRuntimeSessionRead(session, func(runtimeSession *runtimechat.Session) {
		value, ok = runtimeSession.GetContext(runtimechat.ContextCompactBoundary)
	})
	if !ok {
		return runtimechat.CompactBoundary{}, false
	}
	return runtimechat.DecodeCompactBoundaryValue(value)
}

// resumeCompactBoundaryFallbackAvailable 报告会话是否携带 canonical 层权威
// compact 边界（消息级 checkpoint 扫描 miss 时的回退判定）。
func (s *ChatSession) resumeCompactBoundaryFallbackAvailable() bool {
	if s == nil || s.ResumeFullHistory || s.NoInteractive || s.JSONOutput {
		return false
	}
	_, ok := resumeCompactBoundaryFromContext(s)
	return ok
}

// resumeHistoryCompactViewPreferred 报告本次恢复是否应停在「compact 后视图」：
// 未显式请求 --full，且恢复出的热上下文带 compact 检查点。命中时直接展示
// session.Messages（compact 摘要被可见性过滤隐藏），不再加载 canonical 全量
// 转录，避免大会话在 UI 上回放所有历史。
func (s *ChatSession) resumeHistoryCompactViewPreferred() bool {
	if s == nil || s.ResumeFullHistory {
		return false
	}
	// 非交互 / JSON 输出不是 UI 回放路径：保持 canonical 全量语义，避免改变
	// 脚本、导出与 ACP 会话重放（session/load 历史重放）看到的历史。
	if s.NoInteractive || s.JSONOutput {
		return false
	}
	// 消息级 checkpoint 扫描 miss（投影损坏 / legacy 重建丢标记）时，回退到
	// 存储层镜像的 canonical 权威边界（ContextCompactBoundary）：只要边界在
	// canonical 层存在，compact 后视图就仍然成立，不再退化为 canonical 全量
	// 回放。
	return resumeHistoryHasCompactionCheckpoint(s.Messages) || s.resumeCompactBoundaryFallbackAvailable()
}

// markResumeHistoryCompactView 记录/复位「compact 后视图」状态（提示文案用）。
func (s *ChatSession) markResumeHistoryCompactView(active bool) {
	if s == nil {
		return
	}
	s.resumeHistoryCompactView.Store(active)
}

// resumeHistoryCompactViewActive 报告当前展示历史是否处于 compact 后视图。
func (s *ChatSession) resumeHistoryCompactViewActive() bool {
	return s != nil && s.resumeHistoryCompactView.Load()
}

// applyResumeCompactView 装载「compact 后视图」的展示历史：只保留最近一次
// compact 检查点之后新增的消息。热上下文会为保留最近消息而带回被摘要覆盖的旧
// 消息（见 compactruntime.buildLocalReplacementHistory），必须显式切掉，否则
// 默认恢复看起来仍像全量回放。全程只读热投影，不加载 canonical，首帧成本不变。
func applyResumeCompactView(session *ChatSession) {
	if session == nil {
		return
	}
	messages := resumeCompactViewPostCheckpointMessages(session)
	if len(messages) == 0 {
		// The latest checkpoint can be a pre-turn compaction whose replacement
		// tail is already the last canonical/prompt message. In that case there
		// is no post-checkpoint message yet, but replaying nothing makes resume
		// look broken. Keep the compact-view contract bounded by showing the
		// retained tail that is already in the hot projection (the messages
		// between the checkpoint and its replacement anchor), not the canonical
		// full transcript.
		messages = resumeCompactViewRetainedTailMessages(session)
	}
	session.setResumeHistory(messages)
	// setResumeHistory 按「canonical 全量就位」语义复位视图标记，这里必须重置回
	// compact 视图：展示历史是 checkpoint 之后的切片。
	session.markResumeHistoryCompactView(true)
}

// resumeCompactViewRetainedTailMaxMessages bounds the fallback view. The hot
// projection is already token-bounded, but tool-heavy turns can still contain
// large payloads; a compact resume should not re-render an unbounded slice.
const resumeCompactViewRetainedTailMaxMessages = 12

// resumeCompactViewRetainedTailMessages returns the retained messages between
// the latest compaction checkpoint and its replacement tail anchor. This is the
// part of the replacement history that is still carried in the model context;
// unlike the canonical transcript, it is already loaded and cheap to show.
//
// The post-anchor slice is preferred by resumeCompactViewPostCheckpointMessages
// when it has content. This helper only handles the zero-new-message boundary.
func resumeCompactViewRetainedTailMessages(session *ChatSession) []runtimetypes.Message {
	if session == nil || len(session.Messages) == 0 {
		return nil
	}
	messages := session.Messages
	checkpointIndex := -1
	for index := len(messages) - 1; index >= 0; index-- {
		if strings.EqualFold(strings.TrimSpace(messages[index].Metadata.GetString("context_stage", "")), "compaction") {
			checkpointIndex = index
			break
		}
	}
	if checkpointIndex < 0 || checkpointIndex+1 >= len(messages) {
		return nil
	}

	start, end := checkpointIndex+1, len(messages)
	anchor := strings.TrimSpace(messages[checkpointIndex].Metadata.GetString("replacement_tail_message_id", ""))
	if anchor != "" {
		for index := len(messages) - 1; index > checkpointIndex; index-- {
			if strings.TrimSpace(messages[index].Metadata.GetString("message_id", "")) != anchor {
				continue
			}
			end = index + 1
			break
		}
	}
	if start >= end {
		return nil
	}

	tail := messages[start:end]
	if len(tail) > resumeCompactViewRetainedTailMaxMessages {
		tail = tail[len(tail)-resumeCompactViewRetainedTailMaxMessages:]
	}
	// Do not start the visible retained window on an isolated tool result; it
	// would render without the assistant/tool shape that introduced it. Keep at
	// least one message so a tool-only hot projection still has visible content.
	for len(tail) > 1 && strings.EqualFold(strings.TrimSpace(tail[0].Role), "tool") {
		tail = tail[1:]
	}
	return cloneResumeDisplayMessages(tail)
}

// resumeCompactViewPostCheckpointMessages 从热上下文里切出最近一次 compact
// 之后新增的消息，按优先级：
//  1. 替换尾部锚点（compactruntime 写入的 replacement_tail_message_id）：锚点在
//     checkpoint 之后时取其后继；锚点是 checkpoint 自身（mid-turn 压缩）或位于
//     checkpoint 之前时，checkpoint 之后即新增消息；
//  2. 计数近似：post = canonical 非 system 消息数 - segment_end（被摘要覆盖的
//     非 system 消息数）。首次 compact 时热上下文与 canonical 等价，对单次
//     compact 的存量会话精确；多次 compact 的存量会话可能偏保守（多回放少量
//     已覆盖消息），不会丢 compact 后内容；
//  3. 消息级 checkpoint 缺失时的 canonical 兕底（resumeCompactBoundary）：
//     投影损坏 / legacy 重建丢标记时用存储层镜像的边界快照切片，切片规则
//     与消息级路径同构（锚点优先、segment_end 计数次之）；
//  4. 两者都不可用时返回整个热投影（维持旧行为）。
func resumeCompactViewPostCheckpointMessages(session *ChatSession) []runtimetypes.Message {
	if session == nil || len(session.Messages) == 0 {
		return nil
	}
	messages := session.Messages
	checkpointIndex := -1
	for index := len(messages) - 1; index >= 0; index-- {
		if strings.EqualFold(strings.TrimSpace(messages[index].Metadata.GetString("context_stage", "")), "compaction") {
			checkpointIndex = index
			break
		}
	}
	if checkpointIndex < 0 {
		return resumeCompactViewFallbackMessages(session, messages)
	}

	checkpoint := messages[checkpointIndex]
	if anchor := strings.TrimSpace(checkpoint.Metadata.GetString("replacement_tail_message_id", "")); anchor != "" {
		for index := len(messages) - 1; index >= 0; index-- {
			if strings.TrimSpace(messages[index].Metadata.GetString("message_id", "")) != anchor {
				continue
			}
			if index > checkpointIndex {
				return cloneResumeDisplayMessages(messages[index+1:])
			}
			// 锚点不晚于 checkpoint（mid-turn 压缩的锚点就是 checkpoint 本身，
			// 或替换里没有可锚定的后继消息）：checkpoint 之后即新增消息。
			return cloneResumeDisplayMessages(messages[checkpointIndex+1:])
		}
	}

	covered := resumeCompactMetadataInt(checkpoint.Metadata, "segment_end")
	canonicalTotal := 0
	if session.RuntimeSession != nil {
		canonicalTotal = session.RuntimeSession.CanonicalMessageCount
	}
	if covered <= 0 || canonicalTotal <= 0 {
		return cloneResumeDisplayMessages(messages)
	}
	systemCount := 0
	for index := range messages {
		if strings.EqualFold(strings.TrimSpace(messages[index].Role), "system") {
			systemCount++
		}
	}
	postCount := canonicalTotal - systemCount - covered
	if postCount <= 0 {
		// compact 后尚无新增消息：默认视图为空（collectVisibleChatHistory 在
		// compact 视图下以 ResumeHistory 为准，不再回退整份投影）。
		return nil
	}
	// 从尾部按非 system 计数收集：热投影被裁剪时结论同样成立。
	collected := make([]runtimetypes.Message, 0, postCount)
	for index := len(messages) - 1; index > checkpointIndex && len(collected) < postCount; index-- {
		if strings.EqualFold(strings.TrimSpace(messages[index].Role), "system") {
			continue
		}
		collected = append(collected, *messages[index].Clone())
	}
	for left, right := 0, len(collected)-1; left < right; left, right = left+1, right-1 {
		collected[left], collected[right] = collected[right], collected[left]
	}
	return collected
}

// resumeCompactViewFallbackMessages 是消息级 checkpoint miss 时的 canonical
// 兕底切片：优先用 boundary 快照里的替换尾部锚点在投影里定位后继；锚点不可
// 用（缺失/不在投影里）时按 segment_end 计数从尾部收非 system 消息；两者都
// 不可用才回退整份热投影（维持旧行为）。
func resumeCompactViewFallbackMessages(session *ChatSession, messages []runtimetypes.Message) []runtimetypes.Message {
	boundary, ok := resumeCompactBoundaryFromContext(session)
	if !ok {
		return cloneResumeDisplayMessages(messages)
	}
	if anchor := boundary.ReplacementTailMessageID; anchor != "" {
		for index := len(messages) - 1; index >= 0; index-- {
			if strings.TrimSpace(messages[index].Metadata.GetString("message_id", "")) != anchor {
				continue
			}
			// 兕底路径没有消息级 checkpoint 可比对锚点位置：锚点本身就是
			// 被摘要覆盖区的尾部，其后继就是 compact 后新增消息。
			return cloneResumeDisplayMessages(messages[index+1:])
		}
	}
	covered := boundary.SegmentEnd
	canonicalTotal := 0
	if session.RuntimeSession != nil {
		canonicalTotal = session.RuntimeSession.CanonicalMessageCount
	}
	if covered <= 0 || canonicalTotal <= 0 {
		return cloneResumeDisplayMessages(messages)
	}
	// 与消息级路径同构：segment_end 覆盖的是替换前的完整 history（含 system），
	// canonical 总数同样含 system，先对消投影里的 system 前缀再求差。
	systemCount := 0
	for index := range messages {
		if strings.EqualFold(strings.TrimSpace(messages[index].Role), "system") {
			systemCount++
		}
	}
	postCount := canonicalTotal - systemCount - covered
	if postCount <= 0 {
		// compact 后尚无新增消息：默认视图为空。
		return nil
	}
	collected := make([]runtimetypes.Message, 0, postCount)
	for index := len(messages) - 1; index >= 0 && len(collected) < postCount; index-- {
		if strings.EqualFold(strings.TrimSpace(messages[index].Role), "system") {
			continue
		}
		collected = append(collected, *messages[index].Clone())
	}
	for left, right := 0, len(collected)-1; left < right; left, right = left+1, right-1 {
		collected[left], collected[right] = collected[right], collected[left]
	}
	return collected
}

// cloneResumeDisplayMessages 拷贝展示用消息切片，避免展示历史与热上下文共享
// 可变消息体。空切片归一为 nil，与「无展示历史」语义一致。
func cloneResumeDisplayMessages(messages []runtimetypes.Message) []runtimetypes.Message {
	if len(messages) == 0 {
		return nil
	}
	cloned := make([]runtimetypes.Message, 0, len(messages))
	for index := range messages {
		cloned = append(cloned, *messages[index].Clone())
	}
	return cloned
}

// resumeCompactMetadataInt 读取 checkpoint 元数据里的整数值。消息经 JSON 持久化
// 读回后数字是 float64（Metadata 是普通 map，没有自定义反序列化），GetInt 只认
// int，这里必须自行收敛数值类型。
func resumeCompactMetadataInt(metadata runtimetypes.Metadata, key string) int {
	if metadata == nil {
		return 0
	}
	switch typed := metadata[key].(type) {
	case int:
		return typed
	case int8:
		return int(typed)
	case int16:
		return int(typed)
	case int32:
		return int(typed)
	case int64:
		return int(typed)
	case uint:
		return int(typed)
	case uint8:
		return int(typed)
	case uint16:
		return int(typed)
	case uint32:
		return int(typed)
	case uint64:
		return int(typed)
	case float32:
		return int(typed)
	case float64:
		return int(typed)
	default:
		return 0
	}
}

// withResumeFullHistory 是会话内 `/resume --full`、`/load --full` 的作用域开关：
// active 时在 fn 执行期间强制 canonical 全量回放，结束后恢复会话启动时的取值
// （`--full` 启动标志或默认 false）。恢复历史装载只在 fn 内发生，因此不需要
// 更粗粒度的并发保护。
func (s *ChatSession) withResumeFullHistory(active bool, fn func() error) error {
	if s == nil || !active {
		return fn()
	}
	previous := s.ResumeFullHistory
	s.ResumeFullHistory = true
	defer func() { s.ResumeFullHistory = previous }()
	return fn()
}

// loadNewestResumeHistoryPage 同步装载最新一页 canonical 转录（页内按 seq
// 升序，即展示历史的尾部）。无分页后端、空会话或读取失败返回 false，
// 保持投影历史不变（best-effort，与旧实现一致）。
func loadNewestResumeHistoryPage(session *ChatSession, sessionID string) (*runtimechat.SessionHistoryPage, bool) {
	if session == nil || session.SessionManager == nil {
		return nil, false
	}
	if _, ok := session.SessionManager.GetStorage().(runtimechat.SessionStorageHistoryPager); !ok {
		return nil, false
	}
	page, err := session.SessionManager.GetHistoryPage(context.Background(), sessionID, 0, 0)
	if err != nil || page == nil || len(page.Messages) == 0 {
		return nil, false
	}
	session.setResumeHistory(page.Messages)
	return page, true
}

// streamOlderResumeHistoryPages 从 beforeSeq 起继续往前翻页，每取到一页立即交给
// visit 处理（页序为「较新页 → 较早页」，与 GetHistoryPage 的翻页方向一致），
// 不再把所有页收集完才返回——这是「边读取、边渲染」的读取半程。
//
// visit 返回 false 表示调用方要求停止翻页（例如展示快照已被整体替换）。
// 返回已访问页数与错误：错误仅在分页读取失败时非 nil（「历史到头」不是错误）。
func streamOlderResumeHistoryPages(
	ctx context.Context,
	manager *runtimechat.SessionManager,
	sessionID string,
	beforeSeq int,
	visit func(page *runtimechat.SessionHistoryPage) bool,
) (int, error) {
	if manager == nil {
		return 0, nil
	}
	pages := 0
	for beforeSeq > 0 {
		page, err := manager.GetHistoryPage(ctx, sessionID, beforeSeq, 0)
		if err != nil {
			return pages, err
		}
		if page == nil || len(page.Messages) == 0 {
			return pages, nil
		}
		pages++
		if visit != nil && !visit(page) {
			return pages, nil
		}
		if !page.HasMore || page.NextBeforeSeq <= 0 || page.NextBeforeSeq >= beforeSeq {
			return pages, nil
		}
		beforeSeq = page.NextBeforeSeq
	}
	return pages, nil
}

// fetchOlderResumeHistoryPages 从 beforeSeq 起把更早的页全部取回，返回
// 「较新页 → 较早页」的页集合。best-effort：中途失败时返回已经取到的页。
// 需要边读边绘制的调用方应改用 streamOlderResumeHistoryPages。
func fetchOlderResumeHistoryPages(ctx context.Context, manager *runtimechat.SessionManager, sessionID string, beforeSeq int) [][]runtimetypes.Message {
	var pages [][]runtimetypes.Message
	_, _ = streamOlderResumeHistoryPages(ctx, manager, sessionID, beforeSeq, func(page *runtimechat.SessionHistoryPage) bool {
		pages = append(pages, page.Messages)
		return true
	})
	return pages
}

// resumeHistorySnapshot 返回展示历史的一致切片快照（元素按 canonical
// 只读约定共享）。首屏窗口化后较早的页由后台 goroutine 前插，读取方
// 必须经它取快照，避免与补齐写入竞争。
func (s *ChatSession) resumeHistorySnapshot() []runtimetypes.Message {
	if s == nil {
		return nil
	}
	s.resumeHistoryMu.RLock()
	defer s.resumeHistoryMu.RUnlock()
	return s.ResumeHistory
}

// resumeHistoryGenerationValue 读取当前展示历史 generation（整体替换即递增）。
func (s *ChatSession) resumeHistoryGenerationValue() uint64 {
	if s == nil {
		return 0
	}
	s.resumeHistoryMu.RLock()
	defer s.resumeHistoryMu.RUnlock()
	return s.resumeHistoryGeneration
}

// setResumeHistory 整体替换展示历史；generation 递增使在途的后台补齐任务放弃写入。
func (s *ChatSession) setResumeHistory(messages []runtimetypes.Message) {
	if s == nil {
		return
	}
	s.resumeHistoryMu.Lock()
	defer s.resumeHistoryMu.Unlock()
	// canonical 全量展示历史就位：无论此前是否处于 compact 后视图，都按完整
	// 转录呈现，提示文案同步复位。
	s.resumeHistoryCompactView.Store(false)
	s.ResumeHistory = messages
	s.resumeHistoryGeneration++
}

// clearResumeHistory 丢弃展示历史（压缩/整体替换投影后旧快照不再可信）。
func (s *ChatSession) clearResumeHistory() {
	s.setResumeHistory(nil)
}

// appendResumeHistoryMessage 跟随 live 消息追加展示历史；只有已经装载过
// canonical 展示历史时才追加（保持与旧实现的 nil 语义一致）。超过保留上限
// 后按 slack 批量裁剪：长任务不会把 live 消息无限累积在展示快照里。
func (s *ChatSession) appendResumeHistoryMessage(message runtimetypes.Message) {
	if s == nil {
		return
	}
	s.resumeHistoryMu.Lock()
	// A compact-after view may legitimately be empty: the latest checkpoint's
	// replacement tail can be the last canonical message. In that state the
	// display snapshot is nil, but subsequent live messages are exactly the
	// post-compact content this view is supposed to show. Do not let the nil
	// snapshot suppress them.
	if s.ResumeHistory == nil && !s.resumeHistoryCompactViewActive() {
		s.resumeHistoryMu.Unlock()
		return
	}
	s.ResumeHistory = append(s.ResumeHistory, *message.Clone())
	shouldTrim := s.resumeHistoryReplayBackendAvailable() &&
		len(s.ResumeHistory) > resumeHistoryRetainedAfterDelivery+resumeHistoryLiveTrimSlack
	s.resumeHistoryMu.Unlock()
	if shouldTrim {
		trimResumeHistoryAfterDelivery(s)
	}
}

// resumeHistoryReplayBackendAvailable 报告裁剪后的完整历史是否能从存储重新
// 分页读回。/history 的重放依赖这条能力；没有分页后端时不能做 live 裁剪，
// 否则保留窗口外的消息会成为唯一副本并永久丢失。
func (s *ChatSession) resumeHistoryReplayBackendAvailable() bool {
	if s == nil || s.SessionManager == nil {
		return false
	}
	_, ok := s.SessionManager.GetStorage().(runtimechat.SessionStorageHistoryPager)
	return ok
}

// prependResumeHistoryPages 把「较新页 → 较早页」的页集合展平为时间升序后
// 前插到展示历史（较早的页在时间上更靠前）。generation 不匹配说明快照已被
// 整体替换，返回 false 让调用方放弃这次补齐。
func (s *ChatSession) prependResumeHistoryPages(generation uint64, pages [][]runtimetypes.Message) bool {
	if s == nil || len(pages) == 0 {
		return false
	}
	total := 0
	for _, page := range pages {
		total += len(page)
	}
	if total == 0 {
		return false
	}
	s.resumeHistoryMu.Lock()
	defer s.resumeHistoryMu.Unlock()
	if s.resumeHistoryGeneration != generation || s.ResumeHistory == nil {
		return false
	}
	older := make([]runtimetypes.Message, 0, total+len(s.ResumeHistory))
	for index := len(pages) - 1; index >= 0; index-- {
		older = append(older, pages[index]...)
	}
	s.ResumeHistory = append(older, s.ResumeHistory...)
	return true
}

// prependResumeHistoryPage 把单页（页内按 seq 升序）前插到展示历史，供逐页装载
// 使用：每读回一页立即可见，而不是等所有页读完再一次性前插。
// generation 不匹配（快照已被整体替换）时返回 false，调用方应停止本次补齐。
func (s *ChatSession) prependResumeHistoryPage(generation uint64, page *runtimechat.SessionHistoryPage) bool {
	if s == nil || page == nil || len(page.Messages) == 0 {
		return false
	}
	return s.prependResumeHistoryPages(generation, [][]runtimetypes.Message{page.Messages})
}

// deferResumeHistoryCompletion 登记「较早页待补齐」游标，供首帧之后启动后台任务。
func (s *ChatSession) deferResumeHistoryCompletion(sessionID string, beforeSeq int) {
	s.deferResumeHistoryCompletionWithProgress(sessionID, beforeSeq, 0, 0)
}

// resumeHistoryDeferredPending 报告是否登记了「较早页待补齐」任务（尚未被
// startDeferredResumeHistoryLoad 取走）。装载阶段用它判断后续是否还有阶段会
// 接手进度行：有则不能提前清除（见 loadRuntimeConversation 的顺序契约）。
func (s *ChatSession) resumeHistoryDeferredPending() bool {
	if s == nil {
		return false
	}
	s.resumeHistoryMu.Lock()
	defer s.resumeHistoryMu.Unlock()
	return s.resumeHistoryDeferredSessionID != "" && s.resumeHistoryDeferredBeforeSeq > 0
}

// deferResumeHistoryCompletionWithProgress 额外登记恢复进度所需的规模与已装载量
// （canonical 消息条数）：total<=0 表示存储未给出总数，只展示已加载条数。
func (s *ChatSession) deferResumeHistoryCompletionWithProgress(sessionID string, beforeSeq, total, loaded int) {
	if s == nil || beforeSeq <= 0 {
		return
	}
	s.resumeHistoryMu.Lock()
	defer s.resumeHistoryMu.Unlock()
	s.resumeHistoryDeferredSessionID = sessionID
	s.resumeHistoryDeferredBeforeSeq = beforeSeq
	s.resumeHistoryDeferredTotal = total
	s.resumeHistoryDeferredLoaded = loaded
	// 登记补齐任务的同时挂起原生 scrollback 交付：装载的历史必须按 cell 顺序
	// 一次性写入（见 resumeHistoryBackfillInFlight 的说明）。清理由补齐任务
	// 的每条退出路径与装载收尾负责。
	s.resumeHistoryBackfillInFlight = true
}

// resumeHistoryBackfillInFlight 报告较早页后台补齐是否仍在进行：期间 UI 侧
// 必须挂起原生 scrollback 交付（ReplaceTranscriptAction.DeferHistoryDelivery）。
func (s *ChatSession) resumeHistoryBackfillInFlightNow() bool {
	if s == nil {
		return false
	}
	s.resumeHistoryMu.Lock()
	defer s.resumeHistoryMu.Unlock()
	return s.resumeHistoryBackfillInFlight
}

// clearResumeHistoryBackfillInFlight 结束交付挂起：调用后下一次授权式装载
// 替换会一次性按 cell 顺序铸造完整 transcript 并写入终端。
func (s *ChatSession) clearResumeHistoryBackfillInFlight() {
	if s == nil {
		return
	}
	s.resumeHistoryMu.Lock()
	defer s.resumeHistoryMu.Unlock()
	s.resumeHistoryBackfillInFlight = false
}

// 补齐较早页时「画几次」是这一段的成本杠杆。读取、前插与 reconcile 都必须逐页
// （顺序正确性依赖它们），只有统一帧发布可以合并：每次发布都会把整份转录重新
// 规划一遍，实测同一会话 42 页历史下每次发布让补齐段多花 ~130ms（帧本身让
// UI actor 重规划，补齐线程随后在锁/队列上排队）。
//
// 因此发布次数必须随历史规模**有界**，而不是按固定步长线性放大：42 页 × 固定
// 步长 3 会画 14 帧（≈1.8s），400 页就是 133 帧。这里按首帧已知的页数把补齐期间
// 的发布次数钳在 ~6 步以内（观感仍保留「分多步长出」），少于最小步长时退回
// 「每 3 页一帧」；尾部由装载收尾那一次授权式快照兜住，最后一页无需单独触发。
const (
	resumeHistoryIncrementalPublishMinStride = 3
	resumeHistoryIncrementalPublishMaxSteps  = 6
	resumeHistoryIncrementalPublishPageSize  = 100
)

// resumeHistoryIncrementalPublishStride 按首页给出的总消息数估算页数，求出把补齐
// 期间发布次数钳在 ~6 次所需的步长。Total 缺失时保守退回最小步长。
func resumeHistoryIncrementalPublishStride(page *runtimechat.SessionHistoryPage) int {
	pageSize := resumeHistoryIncrementalPublishPageSize
	total := 0
	if page != nil {
		if observed := len(page.Messages); observed > 0 {
			pageSize = observed
		}
		total = page.Total
	}
	stride := resumeHistoryIncrementalPublishMinStride
	if total <= 0 {
		return stride
	}
	pages := estimatedHistoryPageCount(total, pageSize)
	if bounded := (pages + resumeHistoryIncrementalPublishMaxSteps - 1) / resumeHistoryIncrementalPublishMaxSteps; bounded > stride {
		stride = bounded
	}
	return stride
}

// resumeHistoryEstimatedPageCount 按总消息数与观测页大小估算页数；信息不足时返回 0
// （调用方据此走保守分支，而不是猜一个数字）。
func resumeHistoryEstimatedPageCount(page *runtimechat.SessionHistoryPage) int {
	if page == nil || page.Total <= 0 {
		return 0
	}
	pageSize := resumeHistoryIncrementalPublishPageSize
	if observed := len(page.Messages); observed > 0 {
		pageSize = observed
	}
	return estimatedHistoryPageCount(page.Total, pageSize)
}

func estimatedHistoryPageCount(total, pageSize int) int {
	if total <= 0 || pageSize <= 0 {
		return 0
	}
	return (total + pageSize - 1) / pageSize
}

// resumeHistoryIncrementalStepIsLast 报告本次发布之后补齐段只剩不到一个步长的页，
// 即它大概率是**最后一次可见更新**：其后紧跟装载收尾的授权式替换。
//
// 这种发布不值得再铸造非授权快照：快照实测单次 0.25-2.3s（逐页补齐段里最贵的一
// 段），而收尾的授权式替换会在几百毫秒内整份覆盖它。跳过只让「最后一次可见更新」
// 推迟到收尾那一帧，内容不丢（数据面照旧插入 Scene）。页数未知时保守返回 false，
// 宁可多花一次快照，也不让补齐段退化成「最后一步看不见」。
//
// 首步（visited==1）永不跳过：它是「边读边画」对用户的第一次承诺，而且小历史
// （页数 ≤ 步长）下它是**唯一**的可见更新——允许跳过会让这类会话彻底看不到补齐
// 过程（回归测试 chat_resume_incremental_test.go:288 正是守住这一点）。
func resumeHistoryIncrementalStepIsLast(visited, stride, estimatedPages int) bool {
	if estimatedPages <= 0 || stride <= 0 || visited <= 1 {
		return false
	}
	return estimatedPages-visited < stride
}

// shouldPublishResumeHistoryIncrementalPage 报告第 pages 页（1-based，按补齐顺序）
// 取回后是否要发布统一快照：首页必发（用户立刻看到最新一页），其后每 stride 页
// 发一次。stride <= 0 视为最小步长。
func shouldPublishResumeHistoryIncrementalPage(pages, stride int) bool {
	if pages <= 1 {
		return true
	}
	if stride <= 0 {
		stride = resumeHistoryIncrementalPublishMinStride
	}
	return pages%stride == 0
}

// startDeferredResumeHistoryLoad 在首帧（最新页已 seed）之后补齐较早页：逐页读取、
// 逐页前插展示历史并增量 reconcile 进统一渲染数据面（锚点插入 + 按步长发布统一
// 帧），用户看到历史从最新一页往前分多步长出，而不是等全部页读完才一次性出现。
// 全部页读完后再做一次授权式装载收尾，让完整 generation 替换原生 scrollback。
//
// 未登记补齐任务时是 no-op，因此可以无条件在首帧之后调用。
func startDeferredResumeHistoryLoad(session *ChatSession) {
	if session == nil {
		return
	}
	if session.SessionManager == nil {
		// 没有会话管理器就不可能有待补齐任务；清掉调用方在同步回放期间展示的
		// 进度行，避免无持久化会话把「恢复历史会话…」永久留在动态栏。
		// 同时释放交付挂起：没有补齐任务接手，挂起必须立即结束。
		session.clearResumeHistoryBackfillInFlight()
		clearChatResumeProgress(session)
		return
	}
	session.resumeHistoryMu.Lock()
	sessionID := session.resumeHistoryDeferredSessionID
	beforeSeq := session.resumeHistoryDeferredBeforeSeq
	totalMessages := session.resumeHistoryDeferredTotal
	loadedMessages := session.resumeHistoryDeferredLoaded
	generation := session.resumeHistoryGeneration
	session.resumeHistoryDeferredSessionID = ""
	session.resumeHistoryDeferredBeforeSeq = 0
	session.resumeHistoryDeferredTotal = 0
	session.resumeHistoryDeferredLoaded = 0
	session.resumeHistoryMu.Unlock()
	if sessionID == "" || beforeSeq <= 0 {
		// 没有待补齐任务：清掉调用方在同步回放期间展示的恢复进度
		// （replayLoadedSessionHistory / presentChatStartupSession 的 best-effort 收尾）。
		session.clearResumeHistoryBackfillInFlight()
		clearChatResumeProgress(session)
		return
	}
	// 较早页补齐是首帧之后仍在进行的恢复工作：先在动态栏亮出进度，随后每读回
	// 一页更新已加载条数，全部完成后清除（收尾帧不再被进度行覆盖）。
	showChatResumeProgress(session, chatResumeProgressPhaseRestore, loadedMessages, totalMessages)
	go func() {
		// aborted 表示展示快照在补齐途中被整体替换（切换会话/压缩）：此时
		// 必须原地放弃——收官那一次 seed 针对的是新快照，不能拿旧会话的补齐
		// 去替它铸造一次授权式装载。
		aborted := false
		visited := 0
		loaded := loadedMessages
		// 步长在首页（唯一能读到 Total 的地方）确定一次：历史规模越大，发布次数
		// 越要压低（见 resumeHistoryIncrementalPublishStride 的成本说明）。
		publishStride := 0
		estimatedPages := 0
		pages, err := streamOlderResumeHistoryPagesWithRetry(
			context.Background(), session.SessionManager, sessionID, beforeSeq,
			func(page *runtimechat.SessionHistoryPage) bool {
				if !session.prependResumeHistoryPage(generation, page) {
					// 展示快照已被整体替换（切换会话/压缩）：放弃本次补齐。
					aborted = true
					return false
				}
				visited++
				loaded += len(page.Messages)
				if publishStride == 0 {
					publishStride = resumeHistoryIncrementalPublishStride(page)
					estimatedPages = resumeHistoryEstimatedPageCount(page)
				}
				// 逐页读取单独记一个标记：发布被合并后，恢复过程的阶段表仍要能
				// 区分「读了多少页」与「画了多少次」，否则观测面会以为页变少了。
				markChatStartup("resume_history_page")
				// 进度按条数走：页大小由存储决定，条数才是用户理解历史的量纲。
				showChatResumeProgress(session, chatResumeProgressPhaseRestore, loaded, totalMessages)
				if shouldPublishResumeHistoryIncrementalPage(visited, publishStride) {
					// 非授权快照是逐页补齐段里最贵的一段，且成本在**投递**而非构造
					// （实测构造 0-134ms、post 74ms-1.12s）。因此按步子分三档：首步
					// 阻塞投递保证可见，其后非阻塞投递（actor 忙就放弃中间态），末步
					// 直接跳过（收尾的授权式替换必覆盖它）。
					mode := resumeHistorySnapshotModeForStep(visited, publishStride, estimatedPages, page.HasMore)
					renderResumeHistoryPageIncremental(session, page.Messages, mode)
				}
				return true
			})
		if aborted {
			// 本次补齐被整体替换：清除自己登记的进度；接手的恢复操作会在自己的
			// 下一次更新里重新亮出进度行。
			session.clearResumeHistoryBackfillInFlight()
			clearChatResumeProgress(session)
			return
		}
		if pages == 0 {
			// 游标表明仍有较早页，因此「一页都没取到」只可能是存储读取失败。
			// 静默放弃会让用户以为会话只恢复了最新一页，必须显式提示。
			session.clearResumeHistoryBackfillInFlight()
			clearChatResumeProgress(session)
			notifyDeferredResumeHistoryFailure(session)
			return
		}
		completeDeferredResumeHistoryLoad(session, pages, err, func() {
			// 幂等重放：较早 unit 由 reconcile 的锚点插入 Scene，再请求统一帧；
			// bridge 持有稳定身份，已经 seed 过的最新页不会重复渲染。
			// 补齐同样属于「会话装载」：较早页即便全部命中已重放的事件日志
			// （seeded=false），装载好的生成也必须替换原生 scrollback，否则补回的
			// 历史只停留在 Scene 里，用户滚不到。
			printVisibleSessionLoadHistory(session, "")
		})
	}()
}

// completeDeferredResumeHistoryLoad 是较早页补齐段的收尾序列：
//  1. 部分失败提示（若读取中途出错）；
//  2. 全量 seed + 授权式原生 scrollback 替换 + 统一帧（renderFinal）；
//  3. composer 重钉；
//  4. 最后才撤掉进度行。
//
// 顺序是契约：收尾这次全量渲染是补齐段最贵的一次，进度行的底部保留区与它同帧
// 重排；若提前清除，历史区域立刻多出一行并占掉进度行原来的位置（用户看到的
// 就是「历史消息渲染覆盖动态状态栏」）。renderFinal 由调用方注入，测试据此
// 固化这条顺序。
func completeDeferredResumeHistoryLoad(session *ChatSession, pages int, err error, renderFinal func()) {
	if err != nil {
		// 已经补回一部分：已装载的页保留，明确告诉用户后面还有没补上的。
		notifyDeferredResumeHistoryPartialFailure(session, pages)
	}
	markChatStartup("resume_history_deferred")
	// 补齐较早页会触发全量 seed + 统一帧，是 ready 之后最贵的一段；立刻补
	// 一次 flush，否则这段耗时只能靠 500ms 采样间接推断。
	flushChatStartupTiming()
	// 收官之前先释放交付挂起：renderFinal 的授权式替换会从源重证明完整
	// transcript，并按 cell 顺序一次性铸造 + 写入原生 scrollback。释放必须
	// 早于 renderFinal，否则这一批仍会被挂起（装载的历史到不了终端）。
	session.clearResumeHistoryBackfillInFlight()
	if renderFinal != nil {
		renderFinal()
	}
	// 收官这一次全量 seed + 授权式快照是 ready 之后最后的固定成本，单独打点，
	// 否则它只能从 chat_loop_exit 里反推（补齐段的打点在它之前）。
	markChatStartup("resume_history_complete")
	// 展示历史已完成“重放 → scene cell → 屏幕”的全部用途。此后若继续整份驻留，
	// 18k 条消息会连同其 metadata 常驻内存（实测 157 MB 堆），而屏幕上真正被
	// 绘制的只有 historyWindow 的固定 400 行（fixed_bottom_surface.go:
	// historyWindowMaxLines），两者数量级完全脱钩。这里把它裁剪到固定上限；
	// 需要完整历史时 /history 会从存储重新分页读取（见 refreshResumeHistoryForReplay）。
	trimResumeHistoryAfterDelivery(session)
	// 补帧后重新钉住 composer，避免补页把主界面输入行挤掉。
	presentStartupInteractiveComposer(session)
	// 收尾的全量 seed 只是登记了原生 scrollback 重投递：真正的字节由统一渲染器
	// 在后续几十个批次里异步写向终端（大会话可达数 MB）。这里必须把动态行交给
	// 「装载历史」而不是就地清除，否则进度行正好在最长的阶段消失，用户看到动态
	// 状态栏整段空白、只剩历史消息在滚。
	markChatHistoryLoadPending(session)
	// 但「装载历史」是兜底提示，不是固定 30s 的秒表：重投递真正落地后立即撤行
	// （有界窗口仅在投递失败/挂起时生效，见 settleChatHistoryLoadWhenDelivered）。
	settleChatHistoryLoadWhenDelivered(session)
}

// resumeHistoryRetainedAfterDelivery 是展示历史在「装载交付完成」之后保留的
// 消息条数上限。
//
// 依据：屏幕真正绘制的只有 FixedBottomSurface.historyWindow，硬上限
// historyWindowMaxLines = 400 行（+ historyWindowHeadroom = 40 行冗余），
// 该窗口在装载交付时就已按 cell 顺序一次性铸造完毕。此后 ResumeHistory 唯一的
// 用途是「再次重放」（/history、重绘）与「跟随 live 消息追加」，512 条足以覆盖
// 一次完整重放所需的尾部窗口，且与 §15.1 的 MaxResidentCells=512 同量级。
//
// 需要完整历史时不再依赖这份缓存：refreshResumeHistoryForReplay 会从存储按页
// 重新读取（复用 GetHistoryPage 分页链路），因此裁剪不改变任何用户可见内容。
const resumeHistoryRetainedAfterDelivery = 512

// resumeHistoryLiveTrimSlack 给 live 追加留出少量余量：超过
// retained+slack 才搬一次窗口，避免每来一条消息都复制 512 条记录。
const resumeHistoryLiveTrimSlack = 128

// trimResumeHistoryAfterDelivery 在装载交付完成后把展示历史裁剪到固定上限，
// 消除「屏幕 400 行、内存 18k 条」的数量级脱钩。
//
// 安全前提（三条，缺一不可）：
//  1. 必须已有交付：resumeHistoryBackfillInFlight 为 false 且没有待补齐游标，
//     否则裁剪会丢掉尚未重放的页（会静默少显示历史）。
//  2. 只裁剪展示快照，绝不碰 session.Messages（模型上下文）；两者严格分离，
//     见 ChatSession.ResumeHistory 的字段注释。
//  3. 必须留可观测痕迹：裁剪次数与条数记入 resumeHistoryTrimCount/TrimmedOff，
//     由 §15.3 的 debug 端点报告（降级不得静默）。
//
// 裁剪后 Generation 递增，使在途的旧补齐任务放弃写入（与 setResumeHistory 一致）。
func trimResumeHistoryAfterDelivery(session *ChatSession) {
	if session == nil {
		return
	}
	session.resumeHistoryMu.Lock()
	defer session.resumeHistoryMu.Unlock()
	// 仍有待补齐的较早页 / 交付挂起中：此时裁剪会让尚未重放的行永久丢失。
	if session.resumeHistoryDeferredBeforeSeq > 0 || session.resumeHistoryBackfillInFlight {
		return
	}
	if len(session.ResumeHistory) <= resumeHistoryRetainedAfterDelivery {
		return
	}
	// 不从 SYSTEM 前缀中间截断：保留窗口必须从一个完整轮次的起点开始，否则
	// 重放会把半截 tool 链画成孤立行。向前对齐到最近一个非 tool 边界。
	keepFrom := len(session.ResumeHistory) - resumeHistoryRetainedAfterDelivery
	for keepFrom > 0 && keepFrom < len(session.ResumeHistory) {
		if !strings.EqualFold(strings.TrimSpace(session.ResumeHistory[keepFrom].Role), "tool") {
			break
		}
		keepFrom++
	}
	if keepFrom >= len(session.ResumeHistory) {
		// 尾部整段都是 tool 结果（异常形状）：放弃本次裁剪，保持完整快照。
		return
	}
	trimmed := keepFrom
	retained := make([]runtimetypes.Message, len(session.ResumeHistory)-keepFrom)
	copy(retained, session.ResumeHistory[keepFrom:])
	session.ResumeHistory = retained
	session.resumeHistoryGeneration++
	session.resumeHistoryTrimCount++
	session.resumeHistoryTrimmedOff = trimmed
}

// resumeHistoryTrimStats 返回裁剪观测值（次数、被裁剪条数），供 debug 端点报告。
func resumeHistoryTrimStats(session *ChatSession) (uint64, int) {
	if session == nil {
		return 0, 0
	}
	session.resumeHistoryMu.RLock()
	defer session.resumeHistoryMu.RUnlock()
	return session.resumeHistoryTrimCount, session.resumeHistoryTrimmedOff
}

// resumeHistoryTruncated 报告展示历史是否已被裁剪（不再持有完整转录）。
// 调用方据此决定是否需要在重放前从存储重新读取。
func (s *ChatSession) resumeHistoryTruncated() bool {
	if s == nil {
		return false
	}
	s.resumeHistoryMu.RLock()
	defer s.resumeHistoryMu.RUnlock()
	return s.resumeHistoryTrimmedOff > 0
}

// resumeHistoryCompactViewEmpty reports the display state where resume chose
// the compact-after view but the checkpoint has no post-anchor messages yet.
// This is a valid empty view, not a missing/torn history: /history must reload
// the canonical transcript on demand, and the resume summary should explain
// why the initial transcript is blank.
func (s *ChatSession) resumeHistoryCompactViewEmpty() bool {
	if s == nil || !s.resumeHistoryCompactViewActive() {
		return false
	}
	s.resumeHistoryMu.RLock()
	defer s.resumeHistoryMu.RUnlock()
	return len(s.ResumeHistory) == 0
}

// streamOlderResumeHistoryPagesWithRetry 是后台补齐较早页的有界重试版本。
// 调用方只会在分页游标表明「还有更早的页」时登记补齐任务，因此「一页都没取到」
// 意味着存储读取失败（分页查询错误、写事务争用等），而不是历史真的到头了；只有
// 这种情况下才重试。已经成功访问过页之后不再重试，避免重复访问同一页。
func streamOlderResumeHistoryPagesWithRetry(
	ctx context.Context,
	manager *runtimechat.SessionManager,
	sessionID string,
	beforeSeq int,
	visit func(page *runtimechat.SessionHistoryPage) bool,
) (int, error) {
	delays := [...]time.Duration{200 * time.Millisecond, 600 * time.Millisecond, 1500 * time.Millisecond}
	for attempt := 0; ; attempt++ {
		pages, err := streamOlderResumeHistoryPages(ctx, manager, sessionID, beforeSeq, visit)
		if pages > 0 || attempt >= len(delays) {
			return pages, err
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(delays[attempt]):
		}
	}
}

// notifyDeferredResumeHistoryFailure 在较早页补齐失败时给出一行可见提示：
// 会话已经可用，但原生 scrollback 里只有最新一页历史，用户可用 /history 重试。
func notifyDeferredResumeHistoryFailure(session *ChatSession) {
	if session == nil || session.Interaction == nil || !session.Interaction.UnifiedRendererEnabled() {
		return
	}
	printfDirectInteractiveOutput(session,
		"较早的历史分页加载失败，当前仅恢复最新一页；可稍后用 /history 重试。\n")
}

// notifyDeferredResumeHistoryPartialFailure 在较早页补到一半就中断时提示用户：
// 已经补回的部分保留在屏幕上，未补回的页可以用 /history 重试。
func notifyDeferredResumeHistoryPartialFailure(session *ChatSession, pages int) {
	if session == nil || session.Interaction == nil || !session.Interaction.UnifiedRendererEnabled() {
		return
	}
	// 直接传常量格式串：把 fmt.Sprintf 的结果当格式串会触发 go vet 的
	// printf 检查（non-constant format string），并让 `go test` 整包编译失败。
	printfDirectInteractiveOutput(session,
		"较早的历史分页加载中断（已补回 %d 页）；可稍后用 /history 重试。\n", pages)
}

func resumeLatestRuntimeConversation(session *ChatSession) error {
	if session == nil || session.SessionManager == nil {
		return fmt.Errorf("会话管理未启用")
	}
	// 最近会话的筛选需要分页扫描 metadata；同样在动态栏给出反馈。
	// 成功路径与 loadRuntimeConversation 相同：把进度行交给后续的回放/补齐阶段，
	// 避免在重渲染之前先收缩底部保留区（历史会占掉进度行的位置）。
	showChatResumeProgress(session, chatResumeProgressPhaseLoad, 0, 0)
	failResume := func(err error) error {
		clearChatResumeProgress(session)
		return err
	}

	runtimeSession, err := loadLatestResumableRuntimeSessionExcludingWithFilter(context.Background(), session.SessionManager, session.SessionUserID, currentRuntimeSessionID(session), session.SessionFilter)
	if err != nil {
		return failResume(err)
	}
	stampResumeCacheLineage(session, runtimeSession)
	if err := applyRuntimeSessionExecutionContext(session, runtimeSession); err != nil {
		return failResume(err)
	}
	if err := ensureRuntimeSessionCompatible(session, runtimeSession); err != nil {
		return failResume(err)
	}
	if err := restoreChatStateFromRuntimeSession(session, runtimeSession); err != nil {
		return failResume(err)
	}
	// G4 rearm 闸（DSH goal 借鉴）：恢复含 active goal 的历史会话后默认不
	// 自动续跑；/goal resume 或用户显式继续意图重新武装。普通会话（无 goal
	// 或非 active）零行为变化。
	disarmGoalContinuationAfterRestore(session)
	ensureChatSystemPromptMessage(session)
	if err := syncRuntimeSessionFromChatPreservingUpdatedAt(session); err != nil {
		return failResume(err)
	}
	parkRestoredTeamAfterInteractiveResume(session)
	// 与 loadRuntimeConversation 相同的交接规则：非统一会话没有接手链，
	// 由本函数直接收尾。
	if !unifiedDirectInteractiveOutput(session) || (!hasVisibleChatHistory(session) && !session.resumeHistoryDeferredPending()) {
		clearChatResumeProgress(session)
	}
	return nil
}

// parkRestoredTeamAfterInteractiveResume applies the interactive-resume
// contract to in-session /resume: the target conversation must come back in
// the waiting-for-input state, never by re-driving a team that the previous
// process left active. Without this, /resume into such a session leaves
// interactiveTeamPending() true with no live loop in this process, so
// waitForInteractivePromptReady blocks in waitForTeamTerminal forever and the
// ">" composer never renders.
func parkRestoredTeamAfterInteractiveResume(session *ChatSession) {
	teamID, suspended := suspendRestoredAmbientTeamForInteractiveResume(session)
	if !suspended {
		// 同一 ChatSession 可以连续 /resume 多个会话：本次没有停放任何团队时
		// 必须清掉上一次的提示，否则恢复确认里会重复出现已经不成立的停放说明。
		setChatResumeTeamNotice(session, "")
		return
	}
	setChatResumeTeamNotice(session, resumeTeamSuspendedNotice(teamID))
	// 恢复目标会话后 CLI 侧上下文已切换：把停放的团队从会话元数据中移除，
	// 避免下一个用户 turn 仍带着已暂停团队的 run meta。
	warnIfChatSessionSyncFails(session, "sync parked ambient team state", syncRuntimeSessionFromChatPreservingUpdatedAt(session))
}

// loadLatestResumableRuntimeSession returns the newest session that actually contains
// conversation content. It skips system-only shell sessions created during startup so
// /resume latest lands on the last meaningful thread instead of a blank placeholder.
func loadLatestResumableRuntimeSession(ctx context.Context, manager *runtimechat.SessionManager, userID string) (*runtimechat.Session, error) {
	return loadLatestResumableRuntimeSessionExcluding(ctx, manager, userID, "")
}

func loadLatestResumableRuntimeSessionExcluding(ctx context.Context, manager *runtimechat.SessionManager, userID, excludedSessionID string) (*runtimechat.Session, error) {
	return loadLatestResumableRuntimeSessionExcludingWithFilter(ctx, manager, userID, excludedSessionID, ChatSessionListFilter{})
}

func loadLatestResumableRuntimeSessionExcludingWithFilter(ctx context.Context, manager *runtimechat.SessionManager, userID, excludedSessionID string, filter ChatSessionListFilter) (*runtimechat.Session, error) {
	if manager == nil {
		return nil, nil
	}

	const pageSize = 100
	excludedSessionID = strings.TrimSpace(excludedSessionID)
	var fallback *runtimechat.Session
	for offset := 0; ; {
		previews, err := manager.ListPreviews(ctx, userID, pageSize, offset)
		if err != nil {
			return nil, err
		}
		if len(previews) == 0 {
			break
		}
		for _, preview := range previews {
			if preview == nil || strings.TrimSpace(preview.ID) == "" {
				continue
			}
			if excludedSessionID != "" && strings.EqualFold(strings.TrimSpace(preview.ID), excludedSessionID) {
				continue
			}
			// 先用元数据判定过滤条件，命中后才完整加载：这条路径会按页扫过全部
			// 历史会话，逐条 Get 会让「恢复最近会话」在大会话库上退化成
			// O(候选数 × 历史体积) 的全量反序列化。
			//
			// 「有对话」仍以加载后的权威判定为准（下面的 shouldSkipRuntimeResumeSession）：
			// 元数据计数会把只有 instructions 占位消息的会话算作有对话，与这里的
			// fallback 语义不等价，因此不能把它提前用于跳过加载。
			metadata, metadataErr := manager.GetMetadata(ctx, preview.ID)
			if metadataErr != nil || metadata == nil {
				continue
			}
			if !matchesChatSessionFilter(metadata, filter) {
				continue
			}
			loaded, loadErr := manager.Get(ctx, preview.ID)
			if loadErr != nil || loaded == nil {
				continue
			}
			if fallback == nil {
				fallback = loaded
			}
			if !shouldSkipRuntimeResumeSession(loaded, excludedSessionID, true) {
				return loaded, nil
			}
		}
		offset += len(previews)
		if len(previews) < pageSize {
			break
		}
	}
	if excludedSessionID == "" && fallback != nil {
		return fallback, nil
	}
	return nil, runtimechat.ErrSessionNotFound
}

func runtimeSessionHasConversation(session *runtimechat.Session) bool {
	if session == nil {
		return false
	}
	return chatMessagesHaveConversation(session.GetMessages())
}

func shouldSkipRuntimeResumeSession(session *runtimechat.Session, excludedSessionID string, requireConversation bool) bool {
	if session == nil {
		return true
	}
	excludedSessionID = strings.TrimSpace(excludedSessionID)
	if excludedSessionID != "" && strings.EqualFold(strings.TrimSpace(session.ID), excludedSessionID) {
		return true
	}
	return requireConversation && !runtimeSessionHasConversation(session)
}

func syncRuntimeSessionFromChat(session *ChatSession) error {
	return syncRuntimeSessionFromChatMode(session, false, false)
}

// syncRuntimeSessionFromChatPreservingUpdatedAt 与 syncRuntimeSessionFromChat
// 相同，但不会推进会话的 UpdatedAt：/resume、/load 只是切换查看目标，
// 不应把"最后更新时间"顶到当前，导致按更新时间排序时列表跳动。
func syncRuntimeSessionFromChatPreservingUpdatedAt(session *ChatSession) error {
	return syncRuntimeSessionFromChatMode(session, true, false)
}

// syncRuntimeSessionFromChatAfterPlanMutation persists a deliberate plan-mode
// transition performed by the CLI (/plan enter|exit|approve|quit|
// request_changes). It differs from the routine sync in one point: it must not
// restore the durable plan-mode context over the state the command just wrote
// (see the merge note inside syncRuntimeSessionFromChatMode).
func syncRuntimeSessionFromChatAfterPlanMutation(session *ChatSession) error {
	return syncRuntimeSessionFromChatMode(session, false, true)
}

// syncRuntimeSessionFromChatMode writes the CLI snapshot back to the session
// row. planMutated selects the write-through path used right after a
// deliberate CLI-side plan transition; routine end-of-turn syncs always pass
// false so the 2026-09-18 durable-plan protection stays in effect for them.
func syncRuntimeSessionFromChatMode(session *ChatSession, preserveUpdatedAt, planMutated bool) error {
	if session == nil || session.SessionManager == nil || chatRuntimeSessionPointer(session) == nil {
		return nil
	}

	// Clone 会整张复制 Metadata.Context：必须与并发的 anchor/context 写互斥。
	runtimeSession := cloneChatRuntimeSessionWithoutHistory(session)
	if runtimeSession == nil {
		return runtimechat.ErrInvalidSession
	}
	if preserveUpdatedAt {
		runtimeSession.PreserveUpdatedAt = true
	}
	runtimeSession.ReplaceHistory(session.Messages)
	return persistChatProjection(context.Background(), session, runtimeSession, planMutated, nil)
}

// Write a detached projection. Publish neither the new messages nor their
// cache generation until the store accepts the entire candidate.
func persistChatProjection(writeCtx context.Context, session *ChatSession, runtimeSession *runtimechat.Session, planMutated bool, compact *sharedChatAutoCompactReport) error {
	runtimeSession.MarkActive()
	runtimeSession.Metadata.LastModel = session.Model
	if runtimeSession.Metadata.Context == nil {
		runtimeSession.Metadata.Context = make(map[string]interface{})
	}
	ctx := snapshotChatRuntimeContext(session)
	sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.ProviderName, session.ProviderName, chatRuntimeContextProviderName)
	sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.ProviderProtocol, session.Provider.GetProtocol(), chatRuntimeContextProtocol)
	sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.Model, session.Model, chatRuntimeContextModel)
	sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.ReasoningEffort, runtimetypes.NormalizeReasoningEffort(session.ReasoningEffort), chatRuntimeContextReasoningEffort)
	for key, value := range map[string]interface{}{
		sessionmeta.RequestedProvider:        strings.TrimSpace(session.RequestedProvider),
		sessionmeta.EffectiveProvider:        strings.TrimSpace(firstNonEmptyChatValue(session.EffectiveProvider, session.ProviderName)),
		sessionmeta.RequestedModel:           strings.TrimSpace(session.RequestedModel),
		sessionmeta.EffectiveModel:           strings.TrimSpace(firstNonEmptyChatValue(session.EffectiveModel, session.Model)),
		sessionmeta.RequestedReasoningEffort: strings.TrimSpace(session.RequestedReasoningEffort),
		sessionmeta.EffectiveReasoningEffort: runtimetypes.NormalizeReasoningEffort(firstNonEmptyChatValue(session.EffectiveReasoningEffort, session.ReasoningEffort)),
		sessionmeta.RequestedPermissionMode:  strings.TrimSpace(ctx.RequestedPermissionMode),
		sessionmeta.EffectivePermissionMode:  strings.TrimSpace(firstNonEmptyChatValue(ctx.EffectivePermissionMode, string(ctx.PermissionMode))),
		sessionmeta.FallbackUsed:             session.FallbackUsed,
		sessionmeta.FallbackReason:           strings.TrimSpace(session.FallbackReason),
	} {
		if text, ok := value.(string); ok && text == "" {
			sessionmeta.Delete(runtimeSession.Metadata.Context, key)
			continue
		}
		sessionmeta.Set(runtimeSession.Metadata.Context, key, value)
	}
	if len(session.RouteWarnings) == 0 {
		sessionmeta.Delete(runtimeSession.Metadata.Context, sessionmeta.RouteWarnings)
	} else {
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.RouteWarnings, append([]string(nil), session.RouteWarnings...))
	}
	sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.ApprovalReuse, string(ctx.ApprovalReuseMode), chatRuntimeContextApprovalReuse)
	sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.Stream, session.Stream, chatRuntimeContextStream)
	sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.FastMode, session.FastMode, chatRuntimeContextFastMode)
	sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.DisableTools, session.DisableTools, chatRuntimeContextDisableTools)
	sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.DebugMode, ctx.DebugMode, chatRuntimeContextDebugMode)
	sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.MessageCount, len(runtimeSession.History), chatRuntimeContextMessageCount)
	if session.TokenCount > 0 {
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.TokenCount, session.TokenCount, chatRuntimeContextTokenCount)
	} else {
		sessionmeta.Delete(runtimeSession.Metadata.Context, sessionmeta.TokenCount, chatRuntimeContextTokenCount)
	}
	if session.InputTokenCount > 0 {
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.InputTokenCount, session.InputTokenCount, chatRuntimeContextInputTokenCount)
	} else {
		sessionmeta.Delete(runtimeSession.Metadata.Context, sessionmeta.InputTokenCount, chatRuntimeContextInputTokenCount)
	}
	if session.OutputTokenCount > 0 {
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.OutputTokenCount, session.OutputTokenCount, chatRuntimeContextOutputTokenCount)
	} else {
		sessionmeta.Delete(runtimeSession.Metadata.Context, sessionmeta.OutputTokenCount, chatRuntimeContextOutputTokenCount)
	}
	// The context anchor is owned by the ReAct loop (written per LLM call with
	// prompt identity). session.ContextTokenCount is a display value (provider
	// total or a local estimate); writing it back would clobber the anchor —
	// observed 2026-10-11: the CLI sync replaced the precise InputTotal anchor
	// (24,523) with the display total (24,559), and a session without provider
	// usage would replace it with an estimate. Legacy sessions without a
	// structured anchor keep the historical write-back.
	contextTokens, windowTokens, turnTokens := session.ContextTokenCount, session.ContextWindowTokenCount, session.TurnContextTokenCount
	if compact != nil {
		delete(runtimeSession.Metadata.Context, runtimechat.RuntimeContextAnchorFingerprintKey)
		contextTokens, turnTokens = compact.Result.TokenAfter, 0
		if compact.Status.MaxContextTokens > 0 {
			windowTokens = compact.Status.MaxContextTokens
		}
	}
	if !runtimechat.HasRuntimeSessionContextAnchor(runtimeSession) {
		if contextTokens > 0 {
			sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.ContextTokenCount, contextTokens, chatRuntimeContextContextTokenCount)
		} else {
			sessionmeta.Delete(runtimeSession.Metadata.Context, sessionmeta.ContextTokenCount, chatRuntimeContextContextTokenCount)
		}
	} else if anchor, ok := runtimeSessionContextRawInt(runtimeSession, chatRuntimeContextContextTokenCount); ok && anchor > 0 {
		// 2026-10-12 修复：结构化锚点存在时不能只跳过——canonical 侧可能残留
		// 锚点出现前的旧展示值；读取端按 canonical 优先解析时会把实时锚点遮蔽
		// 成陈旧小值（状态栏显示 0%）。用 loop 锚点对齐 canonical 双键，保证
		// 任何解析顺序都得到同一真值。
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.ContextTokenCount, anchor, chatRuntimeContextContextTokenCount)
	}
	if windowTokens > 0 {
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.ContextWindowCount, windowTokens, chatRuntimeContextContextWindowTokenCount)
	} else {
		sessionmeta.Delete(runtimeSession.Metadata.Context, sessionmeta.ContextWindowCount, chatRuntimeContextContextWindowTokenCount)
	}
	if turnTokens > 0 {
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.TurnContextCount, turnTokens, chatRuntimeContextTurnContextTokenCount)
	} else {
		sessionmeta.Delete(runtimeSession.Metadata.Context, sessionmeta.TurnContextCount, chatRuntimeContextTurnContextTokenCount)
	}
	if strings.TrimSpace(session.ProfileName) != "" {
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.ProfileName, session.ProfileName, chatRuntimeContextProfileName)
	}
	if strings.TrimSpace(session.ProfileAgent) != "" {
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.ProfileAgent, session.ProfileAgent, chatRuntimeContextProfileAgent)
	}
	if strings.TrimSpace(session.ProfileRoot) != "" {
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.ProfileRoot, session.ProfileRoot, chatRuntimeContextProfileRoot)
	}
	syncChatRuntimeContext(session, runtimeSession)

	// Plan mode is owned and persisted by the session actor: enter_plan_mode /
	// exit_plan_mode run mid-turn through the broker, while this sync writes the
	// CLI's pre-turn snapshot back to the same row. Reload the durable plan-mode
	// context before the update - otherwise the end-of-turn host write erases
	// the actor's state and the next turn silently loses plan-mode write gating
	// (observed 2026-09-18: plan_mode=active in the store at 15:16:31, host
	// clobbered to bypass_permissions at 15:16:32).
	//
	// The restore is skipped for a deliberate CLI plan transition
	// (planMutated): there the freshly computed local state is the newer
	// truth, and copying the stored context back silently reverts the user's
	// verdict (observed 2026-09-28: /plan approve computed
	// exited+last_exit_source=user, this merge restored the stored
	// active+pending_exit_request state, and the update kept plan mode active
	// while the command still archived the approve round).
	if !session.runtimeSessionUnpersisted {
		if stored, loadErr := session.SessionManager.GetStorage().Load(writeCtx, runtimeSession.ID); loadErr == nil && stored != nil {
			if !planMutated {
				if value, ok := stored.GetContext(planmode.ContextKey); ok {
					runtimeSession.SetContext(planmode.ContextKey, value)
				}
			}
			// Automatic admissions are owned by the actor, while /add-dir
			// already writes its explicit additions/removals through. A stale
			// CLI checkpoint must preserve the latest set, including empty.
			if value, ok := stored.GetContext(chatAllowedRootsContextKey); ok {
				runtimeSession.SetContext(chatAllowedRootsContextKey, normalizePersistedAllowedRoots(value))
			}
		}
	}
	// Plan mode is the effective permission mode while it is active: the host
	// snapshot above still carries the CLI mode (e.g. --yolo's
	// bypass_permissions), which made the persisted row - and every reader of
	// it, including the web UI selectors - report a mode that contradicted
	// plan-mode enforcement. Reflect the durable lifecycle state after the
	// merge; the exit path rewrites the CLI mode on the next sync.
	if planmode.IsActive(planmode.Load(runtimeSession)) {
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.PermissionMode, string(runtimepolicy.ModePlan), chatRuntimeContextPermissionMode)
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.EffectivePermissionMode, string(runtimepolicy.ModePlan))
	}

	// 首次落库走创建语义（Save），已持久化会话走更新语义（Update）。
	// 不再通过 "Update 失败 -> ErrSessionNotFound" 的错误探测来推断
	// 会话是否已存在：新建会话由 createNewRuntimeConversation 显式标记
	// runtimeSessionUnpersisted=true，Eager 存储（runtime-server 等）的
	// Save 会返回服务端分配的会话 ID 并回填，Deferred 存储（lazy SQLite）
	// 延迟到首个真实内容时落库。ErrSessionNotFound 仅保留为已持久化会话
	// 被外部删除（TTL 过期/手动清理）时的罕见竞态恢复路径。
	if err := writeCtx.Err(); err != nil {
		return err
	}
	if session.runtimeSessionUnpersisted {
		if err := session.SessionManager.GetStorage().Save(writeCtx, runtimeSession); err != nil {
			return err
		}
	} else {
		if err := session.SessionManager.Update(writeCtx, runtimeSession); err != nil {
			if errors.Is(err, runtimechat.ErrSessionNotFound) {
				if saveErr := session.SessionManager.GetStorage().Save(writeCtx, runtimeSession); saveErr != nil {
					return saveErr
				}
			} else {
				return err
			}
		}
	}
	session.runtimeSessionUnpersisted = false
	if compact != nil {
		runtimeSession.ClearHistoryReplaced()
	}
	// SQLite replaces History with the bounded prompt projection after the
	// canonical append commits. Keep the live CLI history on that projection as
	// well so a long-running process does not retain every previous turn.
	session.setPromptMessages(runtimeSession.History)
	session.StatusMessageCount = countChatStatusMessages(session.Messages)
	// 瞬态标志只服务于本次持久化，落库后必须清除，避免后续普通 sync
	// 克隆时把"保留 UpdatedAt"语义带进正常更新流程。
	runtimeSession.PreserveUpdatedAt = false
	setChatRuntimeSessionPointer(session, runtimeSession)
	updateChatRuntimeEventBridgePrimarySession(session)
	return nil
}

func countRuntimeUserMessages(messages []runtimetypes.Message) int {
	count := 0
	for _, message := range messages {
		if strings.EqualFold(strings.TrimSpace(message.Role), "user") {
			count++
		}
	}
	return count
}

func warnIfChatSessionSyncFails(session *ChatSession, operation string, err error) {
	if session == nil || err == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "[会话保存失败] %s: %v\n", operation, err)
}

func printCurrentRuntimeSession(session *ChatSession) {
	if unifiedDirectInteractiveOutput(session) {
		_ = renderChatCommandResult(session, CommandResult{
			Blocks: []RenderBlock{{Document: buildChatCurrentSessionDocument(session)}},
			Action: CommandContinue,
		}, false)
		return
	}
	if session == nil || session.RuntimeSession == nil {
		return
	}

	preview := session.RuntimeSession.BuildPreview()
	if preview == nil {
		return
	}

	printChatSessionMetaRow("Session:", fmt.Sprintf("%s [%s]", preview.ID, preview.State))
	if sessionPath := currentRuntimeSessionPath(session); sessionPath != "" {
		printChatSessionMetaRow("Session File:", sessionPath)
	}
	if store := currentRuntimeSessionStoreSummary(session); store != "" {
		printChatSessionMetaRow("Session Store:", store)
	}
	if logPath := currentChatLogFile(session); logPath != "" {
		printChatSessionMetaRow("Chat Log File:", logPath)
	}
	if debugPath := currentDebugLogFile(session); debugPath != "" {
		printChatSessionMetaRow("Debug Log File:", debugPath)
	}
	if artifactDir := currentRuntimeHTTPArtifactDir(session); artifactDir != "" {
		printChatSessionMetaRow("HTTP Artifact Dir:", artifactDir)
	}
	if artifactDir := currentLocalShellArtifactDir(session); artifactDir != "" {
		printChatSessionMetaRow("Shell Artifact Dir:", artifactDir)
	}
	if session.runtimeHTTPCapture != nil {
		snapshot := session.runtimeHTTPCapture.Snapshot()
		if snapshot.RequestArtifactPath != "" {
			printChatSessionMetaRow("Last HTTP Req:", resolveAbsoluteChatPath(snapshot.RequestArtifactPath))
		}
		if snapshot.ResponseArtifactPath != "" {
			printChatSessionMetaRow("Last HTTP Resp:", resolveAbsoluteChatPath(snapshot.ResponseArtifactPath))
		}
	}
	if path := currentLastLocalShellArtifactPath(session); path != "" {
		printChatSessionMetaRow("Last Shell Out:", path)
	}
	if preview.Title != "" {
		printChatSessionMetaRow("Title:", preview.Title)
	}
	// Reuse the shared lineage printer so /session, resume success, and
	// /load all surface generation + root title + root id consistently.
	printChatSessionCompactLineage(session)
	if preview.MessageCount > 0 {
		printChatSessionMetaRow("History:", fmt.Sprintf("%d messages", preview.MessageCount))
	}
}

func printChatSessionSummaries(manager *runtimechat.SessionManager, userID, currentID string, filter ChatSessionListFilter) error {
	if manager == nil {
		return fmt.Errorf("会话管理未启用")
	}

	sessions, err := listFilteredChatSessionsExcluding(manager, userID, filter, currentID)
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		if strings.TrimSpace(currentID) != "" {
			fmt.Println("暂无其他历史会话")
		} else {
			fmt.Println("暂无可用会话")
		}
		return nil
	}

	now := time.Now()
	if strings.TrimSpace(currentID) != "" {
		fmt.Println("历史会话:")
	} else {
		fmt.Println("可用会话:")
	}
	for _, item := range sessions {
		if item == nil {
			continue
		}

		for _, line := range clampSessionSummaryLines(renderRuntimeSessionSummaryLines(item, now), ui.GetTerminalWidth()) {
			fmt.Println(line)
		}
	}
	return nil
}

// printCurrentChatSessionSummaries keeps /sessions on the semantic output path
// after TerminalSession has become the primary owner. The historical helper
// above remains a plain/startup projection used before interactive ownership
// exists and by compatibility callers that intentionally write to stdout.
func printCurrentChatSessionSummaries(session *ChatSession, filter ChatSessionListFilter) error {
	if session == nil {
		return fmt.Errorf("当前没有活动会话")
	}
	if !unifiedDirectInteractiveOutput(session) {
		return printChatSessionSummaries(session.SessionManager, session.SessionUserID, currentRuntimeSessionID(session), filter)
	}
	if session.SessionManager == nil {
		return fmt.Errorf("会话管理未启用")
	}

	sessions, err := listFilteredChatSessionsExcluding(session.SessionManager, session.SessionUserID, filter, currentRuntimeSessionID(session))
	if err != nil {
		return err
	}
	lines := make([]string, 0, len(sessions)*2+1)
	if len(sessions) == 0 {
		if currentRuntimeSessionID(session) != "" {
			lines = append(lines, "暂无其他历史会话")
		} else {
			lines = append(lines, "暂无可用会话")
		}
	} else {
		if currentRuntimeSessionID(session) != "" {
			lines = append(lines, "历史会话:")
		} else {
			lines = append(lines, "可用会话:")
		}
		now := time.Now()
		for _, item := range sessions {
			if item == nil {
				continue
			}
			lines = append(lines, clampSessionSummaryLines(renderRuntimeSessionSummaryLines(item, now), ui.GetTerminalWidth())...)
		}
	}
	printChatCommandOutput(session, strings.Join(lines, "\n"))
	return nil
}

func listFilteredChatSessionsExcluding(manager *runtimechat.SessionManager, userID string, filter ChatSessionListFilter, excludedID string) ([]*runtimechat.Session, error) {
	limit := filter.Limit
	filter.Limit = 0
	sessions, err := listFilteredChatSessions(manager, userID, filter)
	if err != nil {
		return nil, err
	}

	excludedID = strings.TrimSpace(excludedID)
	filtered := make([]*runtimechat.Session, 0, len(sessions))
	for _, session := range sessions {
		if session == nil || (excludedID != "" && strings.EqualFold(strings.TrimSpace(session.ID), excludedID)) {
			continue
		}
		if excludedID != "" {
			loaded, loadErr := manager.Get(context.Background(), session.ID)
			if loadErr != nil || !runtimeSessionHasConversation(loaded) {
				continue
			}
			session = loaded
		}
		filtered = append(filtered, session)
		if limit > 0 && len(filtered) >= limit {
			break
		}
	}
	return filtered, nil
}

func listFilteredChatSessions(manager *runtimechat.SessionManager, userID string, filter ChatSessionListFilter) ([]*runtimechat.Session, error) {
	if manager == nil {
		return nil, fmt.Errorf("会话管理未启用")
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	filtered := make([]*runtimechat.Session, 0, min(limit, 100))
	const pageSize = 100
	for offset := 0; len(filtered) < limit; {
		sessions, err := manager.ListMetadataPage(context.Background(), userID, pageSize, offset)
		if err != nil {
			return nil, err
		}
		if len(sessions) == 0 {
			break
		}
		for _, session := range sessions {
			if session == nil || !matchesChatSessionFilter(session, filter) {
				continue
			}
			filtered = append(filtered, session)
			if len(filtered) >= limit {
				break
			}
		}
		offset += len(sessions)
		if len(sessions) < pageSize {
			break
		}
	}
	return filtered, nil
}

func listResumeCandidateChatSessions(manager *runtimechat.SessionManager, userID string, filter ChatSessionListFilter, currentID string) ([]*runtimechat.Session, error) {
	limit := filter.Limit
	filter.Limit = 0

	sessions, err := listFilteredChatSessions(manager, userID, filter)
	if err != nil {
		return nil, err
	}

	candidates := make([]*runtimechat.Session, 0, len(sessions))
	for _, session := range sessions {
		if session == nil || strings.EqualFold(strings.TrimSpace(session.ID), strings.TrimSpace(currentID)) {
			continue
		}
		loaded, loadErr := manager.Get(context.Background(), session.ID)
		if loadErr != nil || shouldSkipRuntimeResumeSession(loaded, currentID, true) {
			continue
		}
		candidates = append(candidates, loaded)
		if limit > 0 && len(candidates) >= limit {
			break
		}
	}
	// Re-sort after filter/load so UI order matches true recency even if a
	// storage backend returned unstable equal-time order or skipped rows.
	sortChatSessionsByRecency(candidates)
	return candidates, nil
}

// listResumeCandidateChatSessionMetadata 是 listResumeCandidateChatSessions 的
// 元数据版：只走 ListMetadataPage（sessions 单表分页查询），不为每个候选做完整
// manager.Get。
//
// 动机：完整 Get 会把整段 prompt 投影反序列化进内存，而会话库连接池恒为单连接；
// Web 侧栏列表按候选逐个 Get 会把并发读（历史分页、/web/api/status、会话切换）
// 排队到相互饿死。侧栏只需要标题/摘要/时间/消息数/工作区，全部可由元数据行渲染
// （标题/摘要缺失的少数行由调用方按需回退，见 Session.PreviewNeedsHistory）。
//
// 「有对话」判定与 TUI 分页选择器同源（resumePickerMetadataHasConversation：
// 元数据行携带 canonical 计数），保证列表口径与选择器一致。
func listResumeCandidateChatSessionMetadata(manager *runtimechat.SessionManager, userID string, filter ChatSessionListFilter, currentID string) ([]*runtimechat.Session, error) {
	limit := filter.Limit
	filter.Limit = 0

	sessions, err := listFilteredChatSessions(manager, userID, filter)
	if err != nil {
		return nil, err
	}

	candidates := make([]*runtimechat.Session, 0, len(sessions))
	for _, session := range sessions {
		if session == nil || strings.EqualFold(strings.TrimSpace(session.ID), strings.TrimSpace(currentID)) {
			continue
		}
		if !resumePickerMetadataHasConversation(session) {
			continue
		}
		candidates = append(candidates, session)
		if limit > 0 && len(candidates) >= limit {
			break
		}
	}
	// 与完整版同一排序口径：UpdatedAt 降序、ID 升序兜底，列表位置不跳动。
	sortChatSessionsByRecency(candidates)
	return candidates, nil
}

// sortChatSessionsByRecency orders sessions newest-first, with ID ASC as a
// stable tie-break so equal UpdatedAt values never flip between listings.
func sortChatSessionsByRecency(sessions []*runtimechat.Session) {
	if len(sessions) <= 1 {
		return
	}
	sort.SliceStable(sessions, func(i, j int) bool {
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

func matchesChatSessionFilter(session *runtimechat.Session, filter ChatSessionListFilter) bool {
	if session == nil {
		return false
	}

	if filter.HideSubagentSessions && isSubagentRuntimeSession(session) {
		return false
	}

	if filter.State != "" && session.State != filter.State {
		return false
	}

	if protocol := strings.TrimSpace(filter.Protocol); protocol != "" {
		storedProtocol := runtimeSessionContextString(session, chatRuntimeContextProtocol)
		if storedProtocol == "" || !strings.EqualFold(storedProtocol, protocol) {
			return false
		}
	}

	if provider := strings.TrimSpace(filter.Provider); provider != "" {
		if !strings.EqualFold(runtimeSessionContextString(session, chatRuntimeContextProviderName), provider) {
			return false
		}
	}

	if model := strings.TrimSpace(filter.Model); model != "" {
		if !strings.EqualFold(runtimeSessionContextString(session, chatRuntimeContextModel), model) {
			return false
		}
	}

	if workspace := strings.TrimSpace(filter.Workspace); workspace != "" {
		storedWorkspace := runtimeSessionWorkspacePath(session)
		if !sameChatSessionWorkspace(storedWorkspace, workspace) {
			return false
		}
	}

	query := strings.ToLower(strings.TrimSpace(filter.Query))
	if query == "" {
		return true
	}

	preview := session.BuildPreview()
	candidates := []string{
		session.ID,
		preview.Title,
		preview.Summary,
		runtimeSessionContextString(session, runtimechat.ContextCompactRootTitle),
		runtimeSessionContextString(session, chatRuntimeContextProviderName),
		runtimeSessionContextString(session, chatRuntimeContextModel),
		runtimeSessionWorkspacePath(session),
	}
	for _, candidate := range candidates {
		if strings.Contains(strings.ToLower(candidate), query) {
			return true
		}
	}
	return false
}

// isSubagentRuntimeSession 判断会话是否由子 agent 创建。spawn 子会话时宿主
// 会持久化 agent_parent_session_id；更老的记录可能只有 agent_path/agent_depth
// 或 root_session_id，因此这里按同一组派生物做兜底，避免把根会话误判为子会话。
func isSubagentRuntimeSession(session *runtimechat.Session) bool {
	if session == nil {
		return false
	}
	if agentcontrol.ContextString(session, toolbroker.AgentSessionContextParentSessionID) != "" {
		return true
	}
	if agentcontrol.SessionDepth(session) > 0 {
		return true
	}
	if path := agentcontrol.ContextString(session, toolbroker.AgentSessionContextPath); path != "" {
		// 根 agent 的稳定路径是 /root（带尾斜杠也只是同一身份）。
		if normalized := strings.TrimRight(path, "/"); normalized != "" && normalized != "/root" {
			return true
		}
	}
	rootSessionID := agentcontrol.ContextString(session, toolbroker.AgentSessionContextRootSessionID)
	return rootSessionID != "" && !strings.EqualFold(rootSessionID, strings.TrimSpace(session.ID))
}

func sameChatSessionWorkspace(left, right string) bool {
	left = normalizeChatSessionWorkspace(left)
	right = normalizeChatSessionWorkspace(right)
	if left == "" || right == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(left, right)
	}
	return left == right
}

func normalizeChatSessionWorkspace(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if absolute, err := filepath.Abs(path); err == nil {
		path = absolute
	}
	return filepath.Clean(path)
}

func runtimeSessionWorkspacePath(session *runtimechat.Session) string {
	if session == nil || session.Metadata.Context == nil {
		return ""
	}
	if workspace := normalizeChatSessionWorkspace(runtimeSessionContextString(session, sessionmeta.WorkspacePath)); workspace != "" {
		return workspace
	}

	// Older aicli sessions froze cwd only inside the environment context block.
	// Keep them resumable by the cwd filter without changing the storage schema.
	block := strings.TrimSpace(runtimeSessionContextString(session, sessionmeta.EnvironmentContextBlock))
	if block == "" {
		return ""
	}
	var environment struct {
		CWD string `xml:"cwd"`
	}
	if err := xml.Unmarshal([]byte(block), &environment); err != nil {
		return ""
	}
	return normalizeChatSessionWorkspace(environment.CWD)
}

func promptStartupSessionSelection(manager *runtimechat.SessionManager, userID string, filter ChatSessionListFilter) (*runtimechat.Session, bool, error) {
	return promptStartupSessionSelectionWithReader(manager, userID, filter, newTrackedStdinReader())
}

func promptStartupSessionSelectionWithReader(manager *runtimechat.SessionManager, userID string, filter ChatSessionListFilter, reader *bufio.Reader) (*runtimechat.Session, bool, error) {
	sessions, err := listFilteredChatSessions(manager, userID, filter)
	if err != nil {
		return nil, false, err
	}
	if len(sessions) == 0 {
		return nil, true, nil
	}

	uiPrintSessionSelectionSummary(len(sessions), filter)
	optionWidth := startupSessionOptionLabelWidth()

	for {
		printChatSelectionLine("  %-*s %s", optionWidth, "[1]", "恢复最近可恢复会话")
		printChatSelectionLine("  %-*s %s", optionWidth, "[2]", "选择历史会话")
		printChatSelectionLine("  %-*s %s", optionWidth, "[3]", "新建会话")
		printChatSelectionPrompt("请输入选项 (默认: 1): ")

		input, _ := reader.ReadString('\n')
		choice := strings.TrimSpace(input)
		switch choice {
		case "", "1":
			return sessions[0], false, nil
		case "2":
			return promptSelectSessionFromList(reader, sessions)
		case "3":
			return nil, true, nil
		default:
			printChatSelectionWarning("无效的选择，请重新输入")
		}
	}
}

func promptSelectSessionFromList(reader *bufio.Reader, sessions []*runtimechat.Session) (*runtimechat.Session, bool, error) {
	if len(sessions) == 0 {
		return nil, true, nil
	}

	printChatSelectionLine("历史会话:")
	now := time.Now()
	for index, session := range sessions {
		if session == nil {
			continue
		}
		lines := clampSessionSummaryLines(renderRuntimeSessionSummaryLines(session, now), ui.GetTerminalWidth())
		if len(lines) == 0 {
			continue
		}
		if len(lines) > 0 {
			lines[0] = fmt.Sprintf("  [%-2d] %s", index+1, strings.TrimSpace(lines[0]))
		}
		for _, line := range lines {
			printChatSelectionLine("%s", line)
		}
	}

	for {
		printChatSelectionPrompt("请输入编号或会话 ID (默认: 1): ")

		input, _ := reader.ReadString('\n')
		choice := strings.TrimSpace(input)
		if choice == "" || choice == "1" {
			return sessions[0], false, nil
		}

		var index int
		if _, err := fmt.Sscanf(choice, "%d", &index); err == nil {
			if index >= 1 && index <= len(sessions) {
				return sessions[index-1], false, nil
			}
			printChatSelectionWarning("无效的选择，请重新输入")
			continue
		}

		for _, session := range sessions {
			if session != nil && session.ID == choice {
				return session, false, nil
			}
		}

		printChatSelectionWarning("未找到会话，请重新输入")
	}
}

func uiPrintSessionSelectionSummary(count int, filter ChatSessionListFilter) {
	printChatSelectionBlankLine()
	printChatSelectionLine("检测到历史会话:")
	printChatSelectionLine("  %-12s %d", "匹配会话:", count)
	if filter.State != "" {
		printChatSelectionLine("  %-12s %s", "state:", filter.State)
	}
	if filter.Protocol != "" {
		printChatSelectionLine("  %-12s %s", "protocol:", filter.Protocol)
	}
	if filter.Provider != "" {
		printChatSelectionLine("  %-12s %s", "provider:", filter.Provider)
	}
	if filter.Model != "" {
		printChatSelectionLine("  %-12s %s", "model:", filter.Model)
	}
	if filter.Query != "" {
		printChatSelectionLine("  %-12s %s", "query:", filter.Query)
	}
}

func startupSessionOptionLabelWidth() int {
	return 4
}

func currentRuntimeSessionID(session *ChatSession) string {
	return chatRuntimeSessionID(session)
}

// updateChatRuntimeEventBridgePrimarySession publishes the current runtime
// session identity to the asynchronous event bridge. The bridge deliberately
// routes with this protected value instead of dereferencing ChatSession's
// mutable RuntimeSession pointer from its worker goroutine.
func updateChatRuntimeEventBridgePrimarySession(session *ChatSession) {
	if session == nil || session.RuntimeEventBridge == nil {
		return
	}
	session.RuntimeEventBridge.setPrimarySessionID(currentRuntimeSessionID(session))
}

func runtimeSessionCreatedAt(session *ChatSession) time.Time {
	if session == nil || session.RuntimeSession == nil {
		return time.Time{}
	}
	return session.RuntimeSession.CreatedAt
}

// fileSessionJSONPath nests file-backend session JSON under YYYY/MM/DD, matching Codex.
func fileSessionJSONPath(sessionDir, sessionID string, createdAt time.Time) string {
	sessionDir = strings.TrimSpace(sessionDir)
	sessionID = filepath.Base(strings.TrimSpace(sessionID))
	if sessionDir == "" || sessionID == "" || sessionID == "." {
		return ""
	}
	partitionAt := createdAt
	if partitionAt.IsZero() {
		if parsed, ok := aiclipaths.ParseTimestampedSessionIDTime(sessionID); ok {
			partitionAt = parsed
		} else {
			partitionAt = time.Now()
		}
	}
	return aiclipaths.JoinDatePartition(sessionDir, partitionAt, sessionID+".json")
}

// resolveFileSessionJSONPath prefers an existing on-disk session file (dated or
// legacy flat layout) and otherwise returns the preferred dated path.
func resolveFileSessionJSONPath(sessionDir, sessionID string, createdAt time.Time) string {
	sessionDir = resolveAbsoluteChatPath(sessionDir)
	sessionID = filepath.Base(strings.TrimSpace(sessionID))
	if sessionDir == "" || sessionID == "" || sessionID == "." {
		return ""
	}

	preferred := resolveAbsoluteChatPath(fileSessionJSONPath(sessionDir, sessionID, createdAt))
	legacy := resolveAbsoluteChatPath(filepath.Join(sessionDir, sessionID+".json"))

	for _, candidate := range []string{preferred, legacy} {
		if candidate == "" {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	if preferred != "" {
		return preferred
	}
	return legacy
}

func currentRuntimeSessionPath(session *ChatSession) string {
	if session == nil {
		return ""
	}
	if session.SessionManager != nil {
		if pathReader, ok := session.SessionManager.GetStorage().(interface{ Path() string }); ok {
			if path := resolveAbsoluteChatPath(pathReader.Path()); path != "" {
				return path
			}
		}
	}
	sessionDir := resolveAbsoluteChatPath(session.SessionDir)
	sessionID := currentRuntimeSessionID(session)
	if sessionDir == "" || sessionID == "" {
		return ""
	}
	return resolveFileSessionJSONPath(sessionDir, sessionID, runtimeSessionCreatedAt(session))
}

func currentRuntimeSessionArtifactRoot(session *ChatSession) string {
	if session == nil {
		return ""
	}
	if sessionDir := resolveAbsoluteChatPath(session.SessionDir); sessionDir != "" {
		if sessionID := filepath.Base(strings.TrimSpace(currentRuntimeSessionID(session))); sessionID != "" && sessionID != "." {
			return filepath.Join(sessionDir, sessionID+".artifacts")
		}
	}
	sessionPath := currentRuntimeSessionPath(session)
	if sessionPath == "" {
		return ""
	}
	baseName := strings.TrimSuffix(filepath.Base(sessionPath), filepath.Ext(sessionPath))
	if baseName == "" {
		return ""
	}
	return resolveAbsoluteChatPath(filepath.Join(filepath.Dir(sessionPath), baseName+".artifacts"))
}

func currentCanonicalSessionArtifactDir(session *ChatSession) string {
	if session == nil {
		return ""
	}
	sessionID := filepath.Base(strings.TrimSpace(currentRuntimeSessionID(session)))
	if sessionID == "" || sessionID == "." {
		return ""
	}
	baseDir := resolveAbsoluteChatPath(session.SessionDir)
	if baseDir == "" {
		if sessionPath := currentRuntimeSessionPath(session); sessionPath != "" {
			baseDir = filepath.Dir(sessionPath)
		}
	}
	if baseDir == "" {
		return ""
	}
	return filepath.Join(baseDir, "session-artifacts", sessionID)
}

func currentRuntimeSessionStoreSummary(session *ChatSession) string {
	sessionDir := ""
	if session != nil {
		sessionDir = resolveAbsoluteChatPath(session.SessionDir)
	}
	if sessionDir == "" {
		return ""
	}
	backend := "file"
	if session != nil && session.SessionManager != nil {
		if _, ok := session.SessionManager.GetStorage().(interface{ Path() string }); ok {
			backend = "sqlite"
		}
	}
	defaultDir := resolveAbsoluteChatPath(resolveDefaultChatSessionDir())
	if defaultDir == "" {
		return fmt.Sprintf("%s (%s)", sessionDir, backend)
	}
	if pathWithinBaseDir(defaultDir, currentRuntimeSessionPath(session)) {
		return fmt.Sprintf("%s (%s; default)", sessionDir, backend)
	}
	return fmt.Sprintf("%s (%s; custom; default %s)", sessionDir, backend, defaultDir)
}

func resolveAbsoluteChatPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	// Windows 风格的绝对路径（盘符或 UNC）在 Linux/macOS 上会被 filepath.Abs
	// 当作相对路径拼上 cwd（例如 "E:\logs\a.json" 变成
	// "<cwd>/E:\logs\a.json"），让错误信息与 /debug 元数据展示假路径。
	// 这类路径原样返回；Windows 上 filepath.Abs 本就返回同一结果。
	if isWindowsStyleAbsolutePath(path) {
		return path
	}
	resolved, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return filepath.Clean(resolved)
}

// isWindowsStyleAbsolutePath 识别盘符（X:\ 或 X:/）与 UNC（\\server\share）
// 前缀。要求盘符后紧跟分隔符，避免把 "a:b" 这类合法 POSIX 相对路径误判。
func isWindowsStyleAbsolutePath(path string) bool {
	if len(path) >= 3 && path[1] == ':' && (path[2] == '\\' || path[2] == '/') {
		c := path[0]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return true
		}
	}
	return strings.HasPrefix(path, `\\`)
}

func pathWithinBaseDir(baseDir, targetPath string) bool {
	baseDir = resolveAbsoluteChatPath(baseDir)
	targetPath = resolveAbsoluteChatPath(targetPath)
	if baseDir == "" || targetPath == "" {
		return false
	}
	relative, err := filepath.Rel(baseDir, targetPath)
	if err != nil {
		return false
	}
	relative = filepath.Clean(relative)
	if relative == "." {
		return true
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator))
}

func ensureRuntimeSessionCompatible(session *ChatSession, runtimeSession *runtimechat.Session) error {
	if session == nil || runtimeSession == nil {
		return nil
	}

	storedProtocol := runtimeSessionContextString(runtimeSession, chatRuntimeContextProtocol)
	currentProtocol := session.Provider.GetProtocol()
	if storedProtocol != "" && currentProtocol != "" && !strings.EqualFold(storedProtocol, currentProtocol) {
		return fmt.Errorf("会话协议为 %s，当前 provider 协议为 %s，无法在当前 chat 中恢复", storedProtocol, currentProtocol)
	}
	return nil
}

func applyRuntimeSessionExecutionContext(session *ChatSession, runtimeSession *runtimechat.Session) error {
	if session == nil || runtimeSession == nil {
		return nil
	}

	storedProtocol := runtimeSessionContextString(runtimeSession, chatRuntimeContextProtocol)
	providerName := runtimeSessionContextString(runtimeSession, chatRuntimeContextProviderName)
	modelName := runtimeSessionContextString(runtimeSession, chatRuntimeContextModel)
	reasoningEffort := runtimetypes.NormalizeReasoningEffort(runtimeSessionContextString(runtimeSession, chatRuntimeContextReasoningEffort))
	if strings.TrimSpace(storedProtocol) == "" &&
		strings.TrimSpace(providerName) == "" &&
		strings.TrimSpace(modelName) == "" &&
		strings.TrimSpace(reasoningEffort) == "" {
		return nil
	}

	if strings.TrimSpace(providerName) == "" && strings.TrimSpace(storedProtocol) != "" {
		if resolved, ok := resolveChatSessionProviderNameByProtocol(session, storedProtocol); ok {
			providerName = resolved
		}
	} else if session.Config != nil && strings.TrimSpace(providerName) != "" {
		if canonicalProvider, ok := canonicalEnabledProviderName(session.Config, providerName); ok {
			providerName = canonicalProvider
		} else if strings.TrimSpace(storedProtocol) != "" {
			if resolved, ok := resolveChatSessionProviderNameByProtocol(session, storedProtocol); ok {
				providerName = resolved
			}
		}
	}
	if strings.TrimSpace(providerName) == "" {
		providerName = currentModelCommandProvider(session)
	}
	if strings.TrimSpace(providerName) == "" {
		if strings.TrimSpace(storedProtocol) != "" {
			return fmt.Errorf("会话协议为 %s，但当前配置中找不到可恢复的 provider", storedProtocol)
		}
		return nil
	}

	providerCtx, _, err := resolveModelCommandExecutionContext(session, providerName, modelName)
	if err != nil {
		if strings.TrimSpace(storedProtocol) == "" {
			return err
		}
		return fmt.Errorf("会话协议为 %s，但无法恢复对应 provider/model: %w", storedProtocol, err)
	}
	if strings.TrimSpace(storedProtocol) != "" && !strings.EqualFold(providerCtx.Provider.GetProtocol(), storedProtocol) {
		return fmt.Errorf("会话协议为 %s，解析出的 provider %s 协议为 %s，无法恢复",
			storedProtocol, providerCtx.ProviderName, providerCtx.Provider.GetProtocol())
	}

	resolvedReasoning, warning, err := resolveChatReasoningEffort(providerCtx.Provider, providerCtx.Model, reasoningEffort, false)
	if err != nil {
		return err
	}
	if warning != "" {
		fmt.Fprintln(os.Stderr, warning)
	}
	if storedStream, ok := runtimeSessionContextBool(runtimeSession, chatRuntimeContextStream); ok {
		session.Stream = storedStream
	}
	if storedFastMode, ok := runtimeSessionContextBool(runtimeSession, chatRuntimeContextFastMode); ok {
		session.FastMode = storedFastMode
	}
	// A restore binds the saved route to its own window. Do not preflight
	// the outgoing CLI conversation against the restored provider.
	installChatExecutionContext(session, providerCtx, resolvedReasoning)
	restoreChatRouteTransparency(session, runtimeSession)
	if err := refreshLocalRuntimeAfterSelection(session, true, chatActorRebuildReasonSessionRestore); err != nil {
		warnIfChatSessionSyncFails(session, "refresh local runtime after resume", err)
	}
	if session.Interaction != nil {
		session.Interaction.RefreshStatus("")
	}
	return nil
}

func restoreChatRouteTransparency(session *ChatSession, runtimeSession *runtimechat.Session) {
	if session == nil || runtimeSession == nil {
		return
	}
	context := runtimeSession.Metadata.Context
	storedPermissionMode := sessionmeta.String(context, sessionmeta.PermissionMode)
	ctx := snapshotChatRuntimeContext(session)
	session.RequestedProvider = firstNonEmptyChatValue(
		sessionmeta.String(context, sessionmeta.RequestedProvider),
		session.RequestedProvider,
		session.ProviderName,
	)
	session.EffectiveProvider = firstNonEmptyChatValue(
		session.ProviderName,
		sessionmeta.String(context, sessionmeta.EffectiveProvider),
	)
	session.RequestedModel = firstNonEmptyChatValue(
		sessionmeta.String(context, sessionmeta.RequestedModel),
		session.RequestedModel,
		session.Model,
	)
	session.EffectiveModel = firstNonEmptyChatValue(
		session.Model,
		sessionmeta.String(context, sessionmeta.EffectiveModel),
	)
	session.RequestedReasoningEffort = firstNonEmptyChatValue(
		sessionmeta.String(context, sessionmeta.RequestedReasoningEffort),
		session.RequestedReasoningEffort,
		session.ReasoningEffort,
	)
	session.EffectiveReasoningEffort = firstNonEmptyChatValue(
		session.ReasoningEffort,
		sessionmeta.String(context, sessionmeta.EffectiveReasoningEffort),
	)
	// CLI 显式指定的权限模式（--yolo / --permission-mode）优先：
	// 恢复会话时保留构建阶段写入的 Requested/EffectivePermissionMode，
	// 不被旧会话存储的 route 元数据覆盖。
	if !session.permissionModeCLIChanged {
		requestedPermissionMode := firstNonEmptyChatValue(
			sessionmeta.String(context, sessionmeta.RequestedPermissionMode),
			storedPermissionMode,
			ctx.RequestedPermissionMode,
			string(ctx.PermissionMode),
		)
		effectivePermissionMode := firstNonEmptyChatValue(
			string(ctx.PermissionMode),
			sessionmeta.String(context, sessionmeta.EffectivePermissionMode),
			storedPermissionMode,
		)
		session.runtimeCtxMu.Lock()
		session.RequestedPermissionMode = requestedPermissionMode
		session.EffectivePermissionMode = effectivePermissionMode
		session.runtimeCtxMu.Unlock()
	}
	session.RouteWarnings = runtimeSessionRouteWarnings(runtimeSession)
	session.FallbackUsed, _ = sessionmeta.Bool(context, sessionmeta.FallbackUsed)
	session.FallbackReason = sessionmeta.String(context, sessionmeta.FallbackReason)
}

func runtimeSessionRouteWarnings(runtimeSession *runtimechat.Session) []string {
	if runtimeSession == nil {
		return nil
	}
	value, ok := sessionmeta.Value(runtimeSession.Metadata.Context, sessionmeta.RouteWarnings)
	if !ok || value == nil {
		return nil
	}
	result := make([]string, 0)
	switch warnings := value.(type) {
	case []string:
		for _, warning := range warnings {
			if warning = strings.TrimSpace(warning); warning != "" {
				result = append(result, warning)
			}
		}
	case []interface{}:
		for _, warning := range warnings {
			if text := strings.TrimSpace(fmt.Sprint(warning)); text != "" && text != "<nil>" {
				result = append(result, text)
			}
		}
	}
	return result
}

func resolveChatSessionProviderNameByProtocol(session *ChatSession, protocol string) (string, bool) {
	if session == nil {
		return "", false
	}
	protocol = strings.TrimSpace(protocol)
	if protocol == "" {
		return "", false
	}
	currentProvider := currentModelCommandProvider(session)
	if strings.EqualFold(session.Provider.GetProtocol(), protocol) && strings.TrimSpace(currentProvider) != "" {
		return currentProvider, true
	}
	return resolveEnabledProviderNameByProtocol(session.Config, protocol, currentProvider)
}

func runtimeSessionContextString(session *runtimechat.Session, key string) string {
	if session == nil || session.Metadata.Context == nil {
		return ""
	}
	return sessionmeta.String(session.Metadata.Context, key)
}

func runtimeSessionCompactGeneration(session *runtimechat.Session) int {
	generation, _ := runtimeSessionContextInt(session, runtimechat.ContextCompactGeneration)
	return generation
}

func runtimeSessionContextBool(session *runtimechat.Session, key string) (bool, bool) {
	if session == nil || session.Metadata.Context == nil {
		return false, false
	}
	return sessionmeta.Bool(session.Metadata.Context, key)
}

func ensureChatSystemPromptMessage(session *ChatSession) {
	syncChatSystemPromptMessage(session)
}

func composeChatSystemPromptWithGuidance(session *ChatSession) string {
	cwd, _ := os.Getwd()
	return composeChatSystemPromptWithGuidanceForCWD(session, cwd)
}

// composeDurableChatSystemPromptWithGuidance builds the session-persisted system
// prefix. Environment facts are frozen once per session; active goal guidance is
// intentionally omitted so goal status changes never rewrite historical turns or
// the provider instructions prefix used for prompt caching.
func composeDurableChatSystemPromptWithGuidance(session *ChatSession) string {
	cwd, _ := os.Getwd()
	return composeDurableChatSystemPromptWithGuidanceForCWD(session, cwd)
}

func composeChatSystemPromptWithGuidanceForCWD(session *ChatSession, cwd string) string {
	// Outbound instructions must stay byte-stable for provider prompt caching.
	// Active goal guidance is injected as a frozen turn-context message instead.
	return composeDurableChatSystemPromptWithGuidanceForCWD(session, cwd)
}

func composeDurableChatSystemPromptWithGuidanceForCWD(session *ChatSession, cwd string) string {
	if session == nil {
		return ""
	}
	snapshot := ensureSessionEnvironmentSnapshot(session, cwd)
	lines := make([]string, 0, 7)
	// FR-7 prompt 组合模式：replace（默认）保持既有顺序（profile 文本在
	// 内置基础提示之前，逐字节不变）；append 把 profile 文本叠加在内置基础
	// 提示（环境上下文 + agentguidance 等）之后。模式判定统一走
	// profileinput，避免 CLI 自造第二套方言。
	profilePrompt := strings.TrimSpace(session.SystemPromptText)
	appendProfilePrompt := runtimeprofileinput.ProfilePromptModeIsAppend(session.ProfilePromptMode)
	if profilePrompt != "" && !appendProfilePrompt {
		lines = append(lines, profilePrompt)
	}
	if context := strings.TrimSpace(snapshot.ContextBlock); context != "" {
		lines = append(lines, "Environment context:\n"+context)
	}
	guidanceFacts := chatSessionToolGuidanceFacts(session)
	if guidance := strings.TrimSpace(runtimeprompt.RenderShellExecutionGuidanceFacts(guidanceFacts, snapshot.CapabilityGuidance)); guidance != "" {
		lines = append(lines, guidance)
	}
	if guidance := strings.TrimSpace(runtimeprompt.RenderFileEditingGuidanceFacts(guidanceFacts)); guidance != "" {
		lines = append(lines, guidance)
	}
	if guidance := strings.TrimSpace(runtimeprompt.RenderTodosGuidanceFacts(guidanceFacts)); guidance != "" {
		lines = append(lines, guidance)
	}
	if guidance := strings.TrimSpace(runtimeprompt.RenderParallelToolGuidanceFacts(guidanceFacts)); guidance != "" {
		lines = append(lines, guidance)
	}
	if guidance := strings.TrimSpace(runtimeprompt.RenderTaskDifficultyGuidanceFacts(guidanceFacts)); guidance != "" {
		lines = append(lines, guidance)
	}
	if guidance := strings.TrimSpace(runtimeprompt.RenderMultiAgentCollaborationGuidanceFacts(guidanceFacts)); guidance != "" {
		lines = append(lines, guidance)
	}
	if instructions := renderLocalChatWorkspaceInstructions(cwd); instructions != "" {
		lines = append(lines, instructions)
	}
	if profilePrompt != "" && appendProfilePrompt {
		lines = append(lines, profilePrompt)
	}
	return strings.Join(lines, "\n\n")
}

// composeDurableChatSystemPromptHeadForCWD is the surface-independent part of
// the durable prompt: profile text plus environment context, without any tool
// guidance. Child agents inherit this head and render guidance from their own
// resolved tool policy.
func composeDurableChatSystemPromptHeadForCWD(session *ChatSession, cwd string) string {
	if session == nil {
		return ""
	}
	snapshot := ensureSessionEnvironmentSnapshot(session, cwd)
	lines := make([]string, 0, 3)
	profilePrompt := strings.TrimSpace(session.SystemPromptText)
	appendProfilePrompt := runtimeprofileinput.ProfilePromptModeIsAppend(session.ProfilePromptMode)
	if profilePrompt != "" && !appendProfilePrompt {
		lines = append(lines, profilePrompt)
	}
	if context := strings.TrimSpace(snapshot.ContextBlock); context != "" {
		lines = append(lines, "Environment context:\n"+context)
	}
	if instructions := renderLocalChatWorkspaceInstructions(cwd); instructions != "" {
		lines = append(lines, instructions)
	}
	if profilePrompt != "" && appendProfilePrompt {
		lines = append(lines, profilePrompt)
	}
	return strings.Join(lines, "\n\n")
}

func composeChatSystemPromptHeadForCWD(session *ChatSession, cwd string) string {
	return composeDurableChatSystemPromptHeadForCWD(session, cwd)
}

func renderLocalChatWorkspaceInstructions(workspacePath string) string {
	layers, err := runtimeprompt.LoadWorkspaceInstructions(workspacePath, 0)
	if err != nil || layers == nil || !layers.HasAny() {
		return ""
	}

	parts := make([]string, 0, len(layers.Fragments))
	for _, fragment := range layers.Fragments {
		body := strings.TrimSpace(fragment.Body)
		if body == "" {
			continue
		}
		title := strings.TrimSpace(fragment.Title)
		if title == "" {
			parts = append(parts, body)
			continue
		}
		parts = append(parts, title+":\n"+body)
	}
	if len(parts) == 0 {
		return ""
	}
	return "Agent instructions:\n\n" + strings.Join(parts, "\n\n")
}

// chatSessionToolGuidanceFacts derives tool-visibility facts from the session's
// resolved tool policy so prompt guidance sections follow the actual model
// surface: sections whose subject tools were removed (profile denylist /
// read-only stripping) are withheld instead of steering toward unavailable
// tools. nil facts (no policy / no narrowing) keep the legacy unconditional
// sections byte-for-byte.
func chatSessionToolGuidanceFacts(session *ChatSession) *runtimeprompt.ToolGuidanceFacts {
	return toolguidance.FactsFromPolicy(session.ToolPolicy)
}

// ensureSessionEnvironmentSnapshot freezes measured environment facts onto the
// session once and reuses them for later multi-turn prompt composition. Probe
// only when no frozen snapshot exists (session create / first ensure / restore
// of a legacy session without the freeze keys).
func ensureSessionEnvironmentSnapshot(session *ChatSession, cwd string) runtimeprompt.EnvironmentSnapshot {
	if session == nil {
		return runtimeprompt.CaptureEnvironmentSnapshot(cwd)
	}
	if snap, ok := loadSessionEnvironmentSnapshot(session); ok {
		return snap
	}
	snap := runtimeprompt.CaptureEnvironmentSnapshot(cwd)
	storeSessionEnvironmentSnapshot(session, snap)
	return snap
}

func loadSessionEnvironmentSnapshot(session *ChatSession) (runtimeprompt.EnvironmentSnapshot, bool) {
	ctx := chatRuntimeContextMapSnapshot(session)
	if ctx == nil {
		return runtimeprompt.EnvironmentSnapshot{}, false
	}
	contextBlock := strings.TrimSpace(sessionmeta.String(ctx, sessionmeta.EnvironmentContextBlock))
	if contextBlock == "" {
		return runtimeprompt.EnvironmentSnapshot{}, false
	}
	snap := runtimeprompt.EnvironmentSnapshot{
		ContextBlock:       contextBlock,
		CapabilityGuidance: strings.TrimSpace(sessionmeta.String(ctx, sessionmeta.EnvironmentCapabilityGuidance)),
		Values:             loadEnvironmentValuesMap(ctx),
	}
	if probedAt := strings.TrimSpace(sessionmeta.String(ctx, sessionmeta.EnvironmentProbedAt)); probedAt != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, probedAt); err == nil {
			snap.ProbedAt = parsed
		} else if parsed, err := time.Parse(time.RFC3339, probedAt); err == nil {
			snap.ProbedAt = parsed
		}
	}
	return snap, true
}

func storeSessionEnvironmentSnapshot(session *ChatSession, snap runtimeprompt.EnvironmentSnapshot) {
	if session == nil {
		return
	}
	withRuntimeContextWrite(session, func(ctx map[string]interface{}) {
		sessionmeta.Set(ctx, sessionmeta.EnvironmentContextBlock, strings.TrimSpace(snap.ContextBlock))
		sessionmeta.Set(ctx, sessionmeta.EnvironmentCapabilityGuidance, strings.TrimSpace(snap.CapabilityGuidance))
		if len(snap.Values) > 0 {
			sessionmeta.Set(ctx, sessionmeta.EnvironmentValues, cloneEnvironmentValuesMap(snap.Values))
		}
		probedAt := snap.ProbedAt
		if probedAt.IsZero() {
			probedAt = time.Now().UTC()
		}
		sessionmeta.Set(ctx, sessionmeta.EnvironmentProbedAt, probedAt.UTC().Format(time.RFC3339Nano))
	})
}

func loadEnvironmentValuesMap(context map[string]interface{}) map[string]interface{} {
	if context == nil {
		return nil
	}
	value, ok := sessionmeta.Value(context, sessionmeta.EnvironmentValues)
	if !ok || value == nil {
		return nil
	}
	typed, ok := value.(map[string]interface{})
	if !ok {
		return nil
	}
	return cloneEnvironmentValuesMap(typed)
}

func cloneEnvironmentValuesMap(values map[string]interface{}) map[string]interface{} {
	if len(values) == 0 {
		return nil
	}
	cloned := make(map[string]interface{}, len(values))
	for key, value := range values {
		switch typed := value.(type) {
		case []string:
			cloned[key] = append([]string(nil), typed...)
		case []interface{}:
			cloned[key] = append([]interface{}(nil), typed...)
		default:
			cloned[key] = value
		}
	}
	return cloned
}

func renderActiveGoalGuidance(session *ChatSession) string {
	goal, ok, err := currentSessionGoal(session)
	if err != nil || !ok || goal == nil {
		return ""
	}
	// 文案由 internal/goal 共享渲染器产出：runtime-server actor 的 run 前钩子
	// 复用同一实现，两条路径的 turn 指引必须逐字一致（含预算行与 update_goal
	// 可用性条款）。
	return runtimegoal.RenderTurnGuidance(goal, canCurrentChatPathUpdateGoal(session))
}

func canCurrentChatPathUpdateGoal(session *ChatSession) bool {
	return chatToolAvailable(session, updateGoalFunctionName)
}

func runtimeMessageFromAICLIMessage(raw map[string]interface{}) (runtimetypes.Message, error) {
	normalized := normalizeAICLIMessageMap(raw)
	recoverAssistantToolCallsFromReasoning(normalized)
	role, _ := normalized["role"].(string)
	role = strings.TrimSpace(role)
	if role == "" {
		return runtimetypes.Message{}, fmt.Errorf("message role cannot be empty")
	}

	message := runtimetypes.Message{
		Role:      role,
		Metadata:  runtimetypes.NewMetadata(),
		ToolCalls: decodeRuntimeToolCalls(normalized["tool_calls"]),
	}
	if content, ok := normalized["content"].(string); ok {
		message.Content = content
	}
	if toolCallID, ok := normalized["tool_call_id"].(string); ok {
		message.ToolCallID = toolCallID
	}
	if metadata, ok := normalized["metadata"].(map[string]interface{}); ok {
		for key, value := range metadata {
			if strings.TrimSpace(key) == "" {
				continue
			}
			message.Metadata[key] = value
		}
	}
	if reasoning, ok := normalized["reasoning_content"].(string); ok {
		message.Metadata.Set("reasoning_content", reasoning)
	}
	if reasoningBlock := runtimellm.ReasoningBlockFromAssistantMessage(normalized); reasoningBlock != nil {
		runtimetypes.SetReasoningBlock(message.Metadata, reasoningBlock)
		if text := strings.TrimSpace(reasoningBlock.DisplayText()); text != "" {
			message.Metadata.Set(chatcoreReasoningMetadataKey, text)
		}
	} else if reasoning, ok := normalized["reasoning_content"].(string); ok && strings.TrimSpace(reasoning) != "" {
		message.Metadata.Set(chatcoreReasoningMetadataKey, strings.TrimSpace(reasoning))
		runtimetypes.SetReasoningBlock(message.Metadata, &runtimetypes.ReasoningBlock{
			Summary:    strings.TrimSpace(reasoning),
			Visibility: runtimetypes.ReasoningVisibilitySummary,
		})
	}
	return message, nil
}

func recoverAssistantToolCallsFromReasoning(normalized map[string]interface{}) {
	if len(normalized) == 0 {
		return
	}
	role, _ := normalized["role"].(string)
	if !strings.EqualFold(strings.TrimSpace(role), "assistant") {
		return
	}

	existing := decodeRuntimeToolCalls(normalized["tool_calls"])
	recovered := decodeRuntimeToolCallsFromCodexOutputItems(normalized)
	if len(recovered) <= len(existing) {
		return
	}
	normalized["tool_calls"] = runtimellm.EncodeRuntimeToolCalls(recovered)
}

func decodeRuntimeToolCallsFromCodexOutputItems(normalized map[string]interface{}) []runtimetypes.ToolCall {
	if len(normalized) == 0 {
		return nil
	}
	block := runtimellm.ReasoningBlockFromAssistantMessage(normalized)
	if block == nil || len(block.Metadata) == 0 {
		return nil
	}
	items := normalizeMapSlice(block.Metadata["response_output_items"])
	if len(items) == 0 {
		return nil
	}

	result := make([]runtimetypes.ToolCall, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		itemType, _ := item["type"].(string)
		if !strings.EqualFold(strings.TrimSpace(itemType), "function_call") {
			continue
		}

		call := runtimetypes.ToolCall{}
		if id, ok := item["call_id"].(string); ok {
			call.ID = strings.TrimSpace(id)
		} else if id, ok := item["id"].(string); ok {
			call.ID = strings.TrimSpace(id)
		}
		if name, ok := item["name"].(string); ok {
			call.Name = strings.TrimSpace(name)
		}
		switch args := item["arguments"].(type) {
		case map[string]interface{}:
			call.Args = args
		case string:
			call.Args = decodeToolArguments(args)
		}
		if fn, ok := item["function"].(map[string]interface{}); ok {
			if call.Name == "" {
				if name, ok := fn["name"].(string); ok {
					call.Name = strings.TrimSpace(name)
				}
			}
			switch args := fn["arguments"].(type) {
			case map[string]interface{}:
				call.Args = args
			case string:
				call.Args = decodeToolArguments(args)
			}
		}
		if call.Name != "" {
			result = append(result, call)
		}
	}
	return result
}

func aicliMessageFromRuntimeMessage(message runtimetypes.Message) (map[string]interface{}, error) {
	if strings.TrimSpace(message.Role) == "" {
		return nil, fmt.Errorf("message role cannot be empty")
	}

	raw := map[string]interface{}{
		"role":    strings.TrimSpace(message.Role),
		"content": message.Content,
	}
	if message.ToolCallID != "" {
		raw["tool_call_id"] = message.ToolCallID
	}
	if len(message.ToolCalls) > 0 {
		raw["tool_calls"] = runtimellm.EncodeRuntimeToolCalls(message.ToolCalls)
	}
	if block := runtimetypes.GetReasoningBlock(message.Metadata); block != nil {
		if encoded := block.ToMap(); len(encoded) > 0 {
			raw["reasoning_details"] = encoded
		}
		if text := strings.TrimSpace(block.DisplayText()); text != "" {
			raw["reasoning_content"] = text
		}
	}
	if value, exists := message.Metadata["reasoning_content"]; exists {
		raw["reasoning_content"] = value
	}
	if value, exists := message.Metadata["finish_reason"]; exists {
		raw["finish_reason"] = value
	}
	mergeAICLIMessageMetadata(raw, message.Metadata)
	return raw, nil
}

func normalizeAICLIMessageMap(raw map[string]interface{}) map[string]interface{} {
	if len(raw) == 0 {
		return map[string]interface{}{}
	}

	data, err := json.Marshal(raw)
	if err != nil {
		cloned := make(map[string]interface{}, len(raw))
		for key, value := range raw {
			cloned[key] = value
		}
		return cloned
	}

	var cloned map[string]interface{}
	if err := json.Unmarshal(data, &cloned); err != nil || cloned == nil {
		cloned = make(map[string]interface{}, len(raw))
		for key, value := range raw {
			cloned[key] = value
		}
	}

	if normalizedCalls := normalizeMapSlice(cloned["tool_calls"]); len(normalizedCalls) > 0 {
		cloned["tool_calls"] = normalizedCalls
	}
	return cloned
}

func normalizeMapSlice(raw interface{}) []map[string]interface{} {
	switch typed := raw.(type) {
	case []map[string]interface{}:
		return typed
	case []interface{}:
		result := make([]map[string]interface{}, 0, len(typed))
		for _, item := range typed {
			if value, ok := item.(map[string]interface{}); ok {
				result = append(result, value)
			}
		}
		return result
	default:
		return nil
	}
}

func mergeAICLIMessageMetadata(raw map[string]interface{}, metadata runtimetypes.Metadata) {
	exported := exportRuntimeMessageMetadata(metadata)
	if len(exported) == 0 {
		return
	}
	existing, _ := raw["metadata"].(map[string]interface{})
	if existing == nil {
		raw["metadata"] = exported
		return
	}
	for key, value := range exported {
		if _, ok := existing[key]; ok {
			continue
		}
		existing[key] = value
	}
}

func exportRuntimeMessageMetadata(metadata runtimetypes.Metadata) map[string]interface{} {
	if len(metadata) == 0 {
		return nil
	}
	exported := make(map[string]interface{}, len(metadata))
	for key, value := range metadata {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		exported[key] = value
	}
	if len(exported) == 0 {
		return nil
	}
	return exported
}

func decodeRuntimeToolCalls(raw interface{}) []runtimetypes.ToolCall {
	items := normalizeMapSlice(raw)
	if len(items) == 0 {
		return nil
	}

	result := make([]runtimetypes.ToolCall, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}

		call := runtimetypes.ToolCall{}
		if id, ok := item["id"].(string); ok {
			call.ID = id
		}
		if name, ok := item["name"].(string); ok {
			call.Name = name
		}

		if typ, ok := item["type"].(string); ok && strings.EqualFold(strings.TrimSpace(typ), "custom_tool_call") {
			// codex 扁平 custom 形状：input 是 freeform 原样文本（如 patch），
			// 不按 JSON 解析，保留 Type + RawInput 以便编码侧原样回写。
			call.Type = "custom_tool_call"
			switch input := item["input"].(type) {
			case string:
				call.RawInput = input
			case map[string]interface{}:
				call.Args = input
			}
		} else {
			switch args := item["input"].(type) {
			case map[string]interface{}:
				call.Args = args
			case string:
				call.Args = decodeToolArguments(args)
			}

			switch args := item["arguments"].(type) {
			case map[string]interface{}:
				call.Args = args
			case string:
				call.Args = decodeToolArguments(args)
			}

			if fn, ok := item["function"].(map[string]interface{}); ok {
				if call.Name == "" {
					call.Name, _ = fn["name"].(string)
				}
				switch args := fn["arguments"].(type) {
				case map[string]interface{}:
					call.Args = args
				case string:
					call.Args = decodeToolArguments(args)
				}
			}
		}

		if call.Name != "" {
			result = append(result, call)
		}
	}
	return result
}

func decodeToolArguments(raw string) map[string]interface{} {
	return toolargs.DecodeJSON(raw)
}

func blankToDash(value string) string {
	if strings.TrimSpace(value) == "" {
		return "-"
	}
	return value
}

// resumeSessionTitleColumnMaxWidth caps title padding so long titles do not push
// the shared counts/time columns off-screen in non-fullscreen resume lists.
const resumeSessionTitleColumnMaxWidth = 36

func renderRuntimeSessionSummaryLines(session *runtimechat.Session, now time.Time) []string {
	if session == nil {
		return nil
	}

	preview := session.BuildPreview()
	title := strings.TrimSpace(preview.Title)
	if title == "" {
		title = "(untitled)"
	}

	protocol := strings.TrimSpace(runtimeSessionContextString(session, chatRuntimeContextProtocol))
	provider := strings.TrimSpace(runtimeSessionContextString(session, chatRuntimeContextProviderName))
	model := strings.TrimSpace(runtimeSessionContextString(session, chatRuntimeContextModel))
	turnCount, messageCount := runtimeSessionConversationCounts(session)
	generation := runtimeSessionCompactGeneration(session)

	// Selection lists put title first; session ID stays available via search/detail
	// paths (for example full-screen SearchText) but must not occupy column 1.
	header := fmt.Sprintf("  %s [%s]", title, session.State)
	if generation > 0 {
		// Keep a compact badge even when the title already embeds "· compact #N",
		// so /sessions rows remain scannable when titles are truncated.
		header += fmt.Sprintf(" compact=#%d", generation)
	}
	header += fmt.Sprintf(" 协议=%s 最后更新=%s 轮次=%d 消息=%d",
		blankToDash(protocol),
		formatSessionUpdatedAt(session.ActivityAt(), now),
		turnCount,
		messageCount,
	)
	if provider != "" || model != "" {
		header += fmt.Sprintf(" provider=%s model=%s", blankToDash(provider), blankToDash(model))
	}

	lines := []string{header}
	if workspace := runtimeSessionWorkspacePath(session); workspace != "" {
		lines = append(lines, fmt.Sprintf("    工作目录: %s", workspace))
	}
	if preview.Summary != "" && strings.TrimSpace(preview.Summary) != title {
		lines = append(lines, fmt.Sprintf("    摘要: %s", strings.TrimSpace(preview.Summary)))
	}
	return lines
}

// renderRuntimeResumeCurrentSessionLine renders the non-selectable current
// session row shown at the top of /resume so users can verify a just-renamed
// title without leaving the chat process.
func renderRuntimeResumeCurrentSessionLine(session *runtimechat.Session, now time.Time, titleWidth int) string {
	if session == nil {
		return ""
	}
	turnCount, messageCount := runtimeSessionConversationCounts(session)
	title := formatCurrentResumeSessionTitle(runtimeResumeSessionTitle(session))
	if titleWidth > 0 {
		// Current rows use a longer label ("当前 · title（不可选）"); pad to the
		// shared column width when history rows exist so counts still align.
		title = fitDisplayText(title, titleWidth)
		title = padDisplayText(title, titleWidth)
	}
	if generation := runtimeSessionCompactGeneration(session); generation > 0 {
		return fmt.Sprintf("%s  compact #%d  %d轮/%d条消息  %s",
			title,
			generation,
			turnCount,
			messageCount,
			formatSessionRelativeTime(session.ActivityAt(), now),
		)
	}
	return fmt.Sprintf("%s  %d轮/%d条消息  %s",
		title,
		turnCount,
		messageCount,
		formatSessionRelativeTime(session.ActivityAt(), now),
	)
}

func renderRuntimeResumeSessionLine(session *runtimechat.Session, now time.Time, titleWidth int) string {
	if session == nil {
		return ""
	}
	turnCount, messageCount := runtimeSessionConversationCounts(session)
	title := runtimeResumeSessionTitle(session)
	if titleWidth > 0 {
		title = fitDisplayText(title, titleWidth)
		title = padDisplayText(title, titleWidth)
	}
	// Title first for resume/fallback pickers; session ID is never column 1.
	// Keep compact generation as a separate badge so truncated titles stay scannable.
	// Resume lists only show relative age ("3分钟前") to keep rows scannable.
	if generation := runtimeSessionCompactGeneration(session); generation > 0 {
		return fmt.Sprintf("%s  compact #%d  %d轮/%d条消息  %s",
			title,
			generation,
			turnCount,
			messageCount,
			formatSessionRelativeTime(session.ActivityAt(), now),
		)
	}
	return fmt.Sprintf("%s  %d轮/%d条消息  %s",
		title,
		turnCount,
		messageCount,
		formatSessionRelativeTime(session.ActivityAt(), now),
	)
}

// maxRuntimeResumeSessionTitleWidth returns the display width needed to align
// title-first resume rows so the counts/time columns line up across the list.
// The result is capped so one very long title cannot monopolize the row.
func maxRuntimeResumeSessionTitleWidth(sessions []*runtimechat.Session) int {
	maxWidth := 0
	for _, session := range sessions {
		if session == nil {
			continue
		}
		width := ui.DisplayWidth(runtimeResumeSessionTitle(session))
		if width > maxWidth {
			maxWidth = width
		}
	}
	if maxWidth > resumeSessionTitleColumnMaxWidth {
		return resumeSessionTitleColumnMaxWidth
	}
	return maxWidth
}

func padDisplayText(value string, width int) string {
	if width <= 0 {
		return value
	}
	if padding := width - ui.DisplayWidth(value); padding > 0 {
		return value + strings.Repeat(" ", padding)
	}
	return value
}

// fitDisplayText truncates value to the given display width, appending "..." when
// needed. Width is measured with ui.DisplayWidth so CJK titles stay aligned.
func fitDisplayText(value string, width int) string {
	if width <= 0 || ui.DisplayWidth(value) <= width {
		return value
	}
	return truncateStatusValue(value, width)
}

// A conversation turn is one persisted user message. Message count includes
// system, assistant, and tool messages so the two values describe both the
// conversational depth and the amount of history that will be restored.
func runtimeSessionConversationCounts(session *runtimechat.Session) (turnCount, messageCount int) {
	if session == nil {
		return 0, 0
	}
	messages := session.GetMessages()
	return countRuntimeUserMessages(messages), session.MessageCount()
}

func runtimeResumeSessionTitle(session *runtimechat.Session) string {
	if session == nil {
		return "(untitled)"
	}
	preview := session.BuildPreview()
	title := ""
	if preview != nil {
		title = strings.TrimSpace(preview.Title)
		if title == "" {
			title = strings.TrimSpace(preview.Summary)
		}
	}
	title = sanitizeRuntimeResumeSessionTitle(title)
	if title == "" {
		return "(untitled)"
	}
	return title
}

func sanitizeRuntimeResumeSessionTitle(title string) string {
	title = strings.Join(strings.Fields(strings.TrimSpace(title)), " ")
	if title == "" {
		return ""
	}

	lowerTitle := strings.ToLower(title)
	for _, marker := range []string{" session:", " session file:", " session store:", " chat log file:", " debug log file:"} {
		if index := strings.Index(lowerTitle, marker); index >= 0 {
			title = strings.TrimRight(strings.TrimSpace(title[:index]), ",，;；:：")
			lowerTitle = strings.ToLower(title)
		}
	}
	return title
}

func formatSessionUpdatedAt(updatedAt time.Time, now time.Time) string {
	if updatedAt.IsZero() {
		return "-"
	}
	displayTime := updatedAt
	if !now.IsZero() && now.Location() != nil {
		displayTime = updatedAt.In(now.Location())
	}
	return fmt.Sprintf("%s (%s)", displayTime.Format("2006-01-02 15:04"), formatSessionRelativeTime(updatedAt, now))
}

func formatSessionRelativeTime(updatedAt time.Time, now time.Time) string {
	if updatedAt.IsZero() {
		return "-"
	}
	delta := now.Sub(updatedAt)
	suffix := "前"
	if delta < 0 {
		delta = -delta
		suffix = "后"
	}

	if delta < time.Minute {
		if suffix == "前" {
			return "刚刚"
		}
		return "即将"
	}
	if delta < time.Hour {
		return fmt.Sprintf("%d分钟%s", int(delta.Minutes()), suffix)
	}
	if delta < 24*time.Hour {
		return fmt.Sprintf("%d小时%s", int(delta.Hours()), suffix)
	}
	return fmt.Sprintf("%d天%s", int(delta.Hours()/24), suffix)
}

func clampSessionSummaryLines(lines []string, width int) []string {
	if len(lines) == 0 {
		return nil
	}
	if width <= 0 {
		width = 80
	}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, truncateStatusValue(line, width))
	}
	return out
}
