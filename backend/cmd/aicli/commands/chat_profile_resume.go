package commands

import (
	"fmt"
	"os"
	"strings"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
)

// chat_profile_resume.go 实现 A4 的 resume 半程（Batch 11a）：把持久化的 profile
// 身份读回会话，并按该引用重新解析/投影生效面。
//
// 读方向与写方向对称：`syncChatRuntimeContext`（chat_team_binding.go:318-322）把
// `session.ProfileReference` 写进 sessionmeta 的 profile_ref；resume 路径必须读回来，
// 否则 ① `/profile status` 显示"无 profile 基线"（展示缺失）；② 下一次 sync 会因为
// 内存字段为空而**删除** sessionmeta 里的 profile_ref（绑定静默丢失）；③ 会话以基线
// （更宽）工具面运行，profile 声明的收窄失效（FR-9/NFR-3）。
//
// 恢复时仅本次显式选择可替换持久化绑定；工作区和配置默认值均只用于新聊天。

// The saved agent need not be the profile's current default. A standalone
// --agent also has a persisted ref, but it is not a profile package.
func resolveSavedChatProfile(cfg *config.Config, ref, agent string) (*chatProfileState, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, nil
	}
	if name, ok := strings.CutPrefix(ref, "agentdef:"); ok {
		return resolveChatAgentdefState(name, "")
	}
	return resolveChatProfileState(cfg, &chatCommandOptions{ProfileFlag: ref, AgentFlag: agent})
}

// hydrateChatProfileIdentityFromResumedSession 从运行时会话元数据回填 profile 身份
// 字段（引用/名称/agent/根目录），返回回填的引用；无持久化绑定或会话已有绑定时返回 ""。
func hydrateChatProfileIdentityFromResumedSession(session *ChatSession) string {
	if session == nil {
		return ""
	}
	// 启动阶段已经解析的显式选择或持久化绑定不再重复投影。
	if strings.TrimSpace(session.ProfileReference) != "" || strings.TrimSpace(session.ProfileName) != "" {
		return ""
	}
	ctx := chatRuntimeContextMapSnapshot(session)
	if ctx == nil {
		return ""
	}
	ref := strings.TrimSpace(sessionmeta.String(ctx, sessionmeta.ProfileRef))
	if ref == "" {
		return ""
	}
	session.ProfileReference = ref
	session.ProfileName = strings.TrimSpace(sessionmeta.String(ctx, sessionmeta.ProfileName))
	session.ProfileAgent = strings.TrimSpace(sessionmeta.String(ctx, sessionmeta.ProfileAgent))
	session.ProfileRoot = strings.TrimSpace(sessionmeta.String(ctx, sessionmeta.ProfileRoot))
	return ref
}

// /load and /resume reuse the same ChatSession. Only an actual change of
// conversation should discard its old profile, not startup or an actor refresh.
func restoreChatProfileBinding(session *ChatSession, switched bool) error {
	hadProfile := session.ProfileReference != "" || session.ProfileName != ""
	if switched && hadProfile {
		clearChatProfileSurface(session)
	}
	ref := hydrateChatProfileIdentityFromResumedSession(session)
	var state *chatProfileState
	if ref != "" {
		state = chatReapplyResumedProfileState(session, ref)
	}
	if !switched || (!hadProfile && ref == "") {
		return nil
	}
	// Rebuild from the target's base policy, even for /profile off sessions.
	applyChatPermissionsOverlay(session, sessionWorkspaceAnchor(session))
	if session.FunctionCatalog != nil {
		session.FunctionCatalog.SetToolPolicy(session.ToolPolicy)
	}
	cfg := loadRuntimeToolConfig(session.Config, session)
	session.goalMaxContinuations = cfg.Goal.MaxConsecutiveContinuations
	session.goalDefaultTokenBudget = cfg.Goal.DefaultTokenBudget
	session.goalDefaultMaxRounds = cfg.Goal.MaxRounds
	return materializeChatSessionSandbox(session, state)
}

// chatReapplyResumedProfileState 按持久化引用重新解析并投影生效面，保证 prompt/tools/
// skills/mcp 与身份一致（不谎报：不会出现"状态栏说 profile X、实际按基线跑"）。
//
// 解析失败（profile 被删除/磁盘编辑出错）时保留身份字段并提示 `/profile reload`：
// R18 口径——失败不改动会话状态，绑定不丢、可恢复；同时保证下一次 sync 不会误删
// sessionmeta 中的绑定。
func chatReapplyResumedProfileState(session *ChatSession, ref string) *chatProfileState {
	ref = strings.TrimSpace(ref)
	if session == nil || ref == "" {
		return nil
	}
	state, err := resolveSavedChatProfile(session.Config, ref, session.ProfileAgent)
	if err != nil || state == nil || !state.Active() {
		reason := "profile 未解析出可用 agent"
		if err != nil {
			reason = err.Error()
		}
		message := fmt.Sprintf("Warning: 恢复会话的 profile %q 解析失败: %s；本会话暂按基线运行，修复后用 /profile reload", ref, reason)
		if !NotifyChatDiagnostic(message) {
			fmt.Fprintf(newChatSystemOutputWriter(os.Stderr), "%s\n", message)
		}
		return nil
	}
	applyProfileStateToChatSession(session, state)
	return state
}
