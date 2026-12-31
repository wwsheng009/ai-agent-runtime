package commands

import (
	"context"
	"fmt"
	"strings"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
)

type chatCompactReport struct {
	RequestedMode string
	Result        *compactruntime.Result
	Status        compactruntime.Status
	// Lineage fields are filled after a successful compact when the runtime
	// session still carries compact title metadata (generation / root title).
	Generation int
	Title      string
	RootTitle  string
	// HistoryMessages 是服务端 compact 结果里替换历史的条数（server 模式）。
	// CLI 不重建消息体，仅保真展示；本地路径保持 0，展示以 Result 为准。
	HistoryMessages int
}

const compactTokenSourceObservedUsage = "observed_usage"

var runManualChatCompact = executeManualChatCompact

// beginChatCompactStatus shows the live "Compacting context…" row for the
// synchronous manual compact path. The returned func clears only that state;
// callers must defer it so error/skip paths cannot leave a stuck activity row.
func beginChatCompactStatus(session *ChatSession) func() {
	if session == nil || session.Interaction == nil {
		return func() {}
	}
	session.Interaction.SetCompacting()
	return func() {
		session.Interaction.ClearCompacting()
		// applyChatCompactContextUsage 可能在 compacting 状态仍在时先调用过
		// RefreshStatus；这里再按最终 session 快照重绘一次，确保底部状态栏的
		// Context 比例/窗口/token 段在命令返回前一定采用新值。
		session.Interaction.RefreshStatus("")
	}
}

func executeManualChatCompact(session *ChatSession, requestedMode string) (*chatCompactReport, error) {
	if session == nil {
		return nil, fmt.Errorf("当前没有活动会话")
	}
	if session.RuntimeSession == nil {
		return nil, fmt.Errorf("当前没有可压缩的持久化会话")
	}

	ctx := session.cancelCtx
	if ctx == nil {
		ctx = context.Background()
	}
	if session.LocalRuntimeHost == nil || session.LocalRuntimeHost.SessionHub == nil {
		// runtime-server 模式：本地没有 actor，/compact 走远端 compact 命令
		//（与 interrupt 同一命令通道）。服务端返回的 status/result 会映射回
		// 本地报告结构，供 /compact 渲染与 token 统计复用。
		if exec, ok := session.ChatExecutor.(aicliRuntimeCompactExecutor); ok {
			return exec.CompactSession(ctx, session, requestedMode)
		}
		return nil, fmt.Errorf("当前会话未初始化本地 runtime host，无法执行 /compact")
	}
	actor, err := chatActorForSession(ctx, session)
	if err != nil {
		return nil, err
	}

	result, status, err := actor.Compact(ctx, requestedMode)
	if err != nil || status.HandoffText != "" || status.Mode == compactruntime.ModeHandoff {
		return &chatCompactReport{
			RequestedMode: requestedMode,
			Result:        result,
			Status:        status,
		}, err
	}
	if syncErr := syncRuntimeSessionBackIntoCLI(session); syncErr != nil {
		return &chatCompactReport{
			RequestedMode: requestedMode,
			Result:        result,
			Status:        status,
		}, syncErr
	}
	applyChatCompactContextUsage(session, result, status, true)
	if syncErr := syncRuntimeSessionFromChat(session); syncErr != nil {
		return &chatCompactReport{
			RequestedMode: requestedMode,
			Result:        result,
			Status:        status,
		}, syncErr
	}
	report := &chatCompactReport{
		RequestedMode: requestedMode,
		Result:        result,
		Status:        status,
	}
	attachChatCompactLineage(report, session)
	return report, nil
}

// chatCompactLineageSnapshot 是压缩血缘在锁内取出的字段快照。
type chatCompactLineageSnapshot struct {
	generation    int
	hasGeneration bool
	rootTitle     string
	title         string
}

// readChatCompactLineageSnapshot 在 runtimeContextMapMu 读锁下执行（由
// chatRuntimeSessionRead 保证），只读。BuildPreview 依赖历史，故这里不能退化成
// chatRuntimeSessionSnapshot（无历史会静默读到空标题）。
func readChatCompactLineageSnapshot(runtimeSession *runtimechat.Session) chatCompactLineageSnapshot {
	snapshot := chatCompactLineageSnapshot{
		rootTitle: strings.TrimSpace(runtimeSessionContextString(runtimeSession, runtimechat.ContextCompactRootTitle)),
	}
	if generation, ok := runtimeSessionContextInt(runtimeSession, runtimechat.ContextCompactGeneration); ok && generation > 0 {
		snapshot.generation = generation
		snapshot.hasGeneration = true
	}
	title := strings.TrimSpace(runtimeSession.Metadata.Title)
	if title == "" {
		if preview := runtimeSession.BuildPreview(); preview != nil {
			title = strings.TrimSpace(preview.Title)
		}
	}
	snapshot.title = title
	return snapshot
}

func attachChatCompactLineage(report *chatCompactReport, session *ChatSession) {
	if report == nil || session == nil {
		return
	}
	lineage, ok := chatRuntimeSessionRead(session, readChatCompactLineageSnapshot)
	if !ok {
		return
	}
	if lineage.hasGeneration {
		report.Generation = lineage.generation
	}
	if lineage.rootTitle != "" {
		report.RootTitle = lineage.rootTitle
	}
	if lineage.title != "" {
		report.Title = lineage.title
	}
}

func normalizeChatCompactMode(value string) (string, error) {
	mode, ok := compactruntime.ParseCommandMode(value)
	if !ok {
		return "", fmt.Errorf("无效的压缩模式: %s（可选值: auto|summary|native|deterministic|custom|handoff）", value)
	}
	return mode, nil
}

func formatChatCompactReport(report *chatCompactReport) string {
	if report == nil {
		return "压缩未执行"
	}
	mode := strings.TrimSpace(report.Status.Mode)
	if mode == "" {
		mode = strings.TrimSpace(report.RequestedMode)
	}
	if mode == "" {
		mode = compactruntime.ModeAuto
	}

	if report.Result == nil {
		if text := report.Status.HandoffText; text != "" {
			hint := "本地交接摘要（原会话未修改）。请检查后复制到新会话："
			if reason := report.Status.Reason; reason != "" {
				hint = "压缩未执行: " + reason + "\n" + hint
			}
			return hint + "\n" + text
		}
		parts := []string{
			fmt.Sprintf("压缩未执行: %s", formatCompactSkipReason(report.Status)),
			fmt.Sprintf("mode=%s", mode),
		}
		if report.Status.ResolvedProvider != "" {
			parts = append(parts, "provider="+report.Status.ResolvedProvider)
		}
		if report.Status.ResolvedModel != "" {
			parts = append(parts, "model="+report.Status.ResolvedModel)
		}
		if report.Status.TokenBefore > 0 {
			parts = append(parts, fmt.Sprintf("token_before=%d", report.Status.TokenBefore))
			parts = append(parts, "token_source="+compactTokenSourceObservedUsage)
		}
		if report.Status.TriggerTokenLimit > 0 {
			parts = append(parts, fmt.Sprintf("trigger_token_limit=%d", report.Status.TriggerTokenLimit))
		}
		return strings.Join(parts, " | ")
	}

	parts := []string{
		"压缩完成",
		fmt.Sprintf("mode=%s", report.Result.Mode),
	}
	if report.Status.NativeFallbackReason != "" {
		parts = append(parts, "native → summary: "+report.Status.NativeFallbackReason)
	}
	if report.Result.UsageSource == "deterministic_fallback" {
		parts = append(parts, "模型摘要不可用，已使用本地规则摘要")
	}
	if report.Result.ResolvedProvider != "" {
		parts = append(parts, "provider="+report.Result.ResolvedProvider)
	}
	if report.Result.ResolvedModel != "" {
		parts = append(parts, "model="+report.Result.ResolvedModel)
	}
	historyMessages := len(report.Result.ReplacementHistory)
	if historyMessages == 0 && report.HistoryMessages > 0 {
		historyMessages = report.HistoryMessages
	}
	parts = append(parts,
		fmt.Sprintf("token_before=%d", report.Result.TokenBefore),
		fmt.Sprintf("token_after=%d", report.Result.TokenAfter),
		"token_source="+compactTokenSourceObservedUsage,
		fmt.Sprintf("compacted_messages=%d", report.Result.CompactedMessages),
		fmt.Sprintf("history_messages=%d", historyMessages),
	)
	if len(report.Result.CheckpointIDs) > 0 {
		parts = append(parts, "checkpoint_id="+report.Result.CheckpointIDs[len(report.Result.CheckpointIDs)-1])
	}
	if reconciliation := report.Result.Reconciliation; reconciliation != nil {
		parts = append(parts, fmt.Sprintf("context_drift=%d", reconciliation.DriftCount))
		if reconciliation.CorrectionMade {
			parts = append(parts, "correction=applied")
		}
	}
	if report.Generation > 0 {
		parts = append(parts, fmt.Sprintf("generation=%d", report.Generation))
	}
	if report.Title != "" {
		parts = append(parts, "title="+report.Title)
	} else if report.RootTitle != "" {
		// Fallback when title is empty but root lineage was recorded.
		parts = append(parts, "root_title="+report.RootTitle)
	}
	return strings.Join(parts, " | ")
}

func formatCompactSkipReason(status compactruntime.Status) string {
	switch strings.TrimSpace(status.Reason) {
	case "missing_model_capability":
		return "reason=missing_model_capability; " + compactCapabilityHint(status)
	case "remote_compact_unsupported":
		return "reason=remote_compact_unsupported; 当前供应商不支持原生协议压缩，可用 `/compact summary` 生成模型摘要"
	case "remote_compact_disabled":
		return "当前模型已关闭原生压缩，可用 `/compact summary` 或 `/compact deterministic`"
	case "no_readable_history":
		return "没有可用于交接的对话文本"
	default:
		return "reason=" + blankToDash(status.Reason)
	}
}

func compactCapabilityHint(status compactruntime.Status) string {
	provider := strings.TrimSpace(status.ResolvedProvider)
	model := strings.TrimSpace(status.ResolvedModel)

	targetPath := "`providers.items.<provider>.model_capabilities.<model>`"
	wildcardPath := "`providers.items.<provider>.model_capabilities.*`"
	switch {
	case provider != "" && model != "":
		targetPath = fmt.Sprintf("`providers.items.%s.model_capabilities.%s`", provider, model)
		wildcardPath = fmt.Sprintf("`providers.items.%s.model_capabilities.*`", provider)
	case provider != "":
		targetPath = fmt.Sprintf("`providers.items.%s.model_capabilities.<model>`", provider)
		wildcardPath = fmt.Sprintf("`providers.items.%s.model_capabilities.*`", provider)
	}

	hint := fmt.Sprintf("请在 %s 或 %s 配置 `max_context_tokens` 或 `auto_compact_token_limit`", targetPath, wildcardPath)
	if strings.EqualFold(strings.TrimSpace(status.Mode), compactruntime.ModeNative) {
		hint += "；端点支持原生协议压缩时，可配置 `supports_remote_compact: true` 或 `auto_compact_mode: native`"
	}
	return hint
}
