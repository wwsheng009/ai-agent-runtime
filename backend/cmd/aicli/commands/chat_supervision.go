package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// 2026-09-22 手动核查（Manual Audit）入口。
//
// 方案：docs/plan/supervision-manual-audit-plan-20260922.md
//
// 背景：turn 结束的自动 drain + digest-only self-check 会占用业务回合槽、在
// turn 结束路径内联阻塞，而且缺少"用户静默期"闸门（用户正在打字时仍会起一个
// 监督 turn）。调整后自动核查默认关闭（supervision.turn_end_check，nil/false
// 等价），改由用户显式发起核查：
//
//	/supervision status  —— 只读：开关状态 + digest 计数 + wake 预算
//	/supervision audit   —— 只读：digest 明细 + descendants 矩阵 + pending wake
//	/supervision wake    —— pending wake 明细 + 预算；--deliver 显式投递
//
// ack/defer/resolve/control/list/watchdog 直接委托 /debug supervision 的既有实现
// （同一 store + CAS 语义 + 同一审计行），/debug supervision 保持原样，既有脚本
// 与文档不受影响；/supervision 只是它的上层入口。

// chatSupervisionUsageText documents the manual audit entry.
func chatSupervisionUsageText() string {
	return strings.TrimRight(strings.Join([]string{
		"/supervision status [--team <team_id>] [--limit N] [--json]",
		"    只读：自动核查开关（supervision.turn_end_check）、root scope、lifecycle digest 计数与 wake 预算。",
		"/supervision audit [--team <team_id>] [--limit N] [--json]",
		"    只读核查：digest 明细 + descendants 矩阵 + 未领取 durable wake（不投递、不改任何状态）。",
		"/supervision wake [--deliver] [--team <team_id>] [--limit N] [--json]",
		"    查看积压 durable wake 与预算；--deliver 在父会话可运行时显式投递一次监督 turn（父会话忙/预算耗尽时 wake 保持 pending）。",
		"/supervision resume [<turn_id>] [--json]",
		"    人工恢复：清除挂起 turn 已耗尽的自动 resume 预算并立即投递一次 resume（省略 turn_id 时处理当前会话全部挂起 turn）。",
		"/supervision list|ack|defer|resolve|control|watchdog ...",
		"    委托 /debug supervision 的既有动作子命令（同一实现与审计语义）：",
		chatDebugSupervisionUsageText(),
	}, "\n"), "\n")
}

// chatSupervisionRequest is the parsed CLI input of /supervision.
type chatSupervisionRequest struct {
	Subcommand string
	TeamID     string
	Limit      int
	JSON       bool
	Deliver    bool
	// TurnID is the positional turn id of `/supervision resume`.
	TurnID string
	// Forward is the verbatim delegated argument ("supervision <sub> ...") for
	// the ack/defer/resolve/control/list/watchdog family.
	Forward string
}

// parseChatSupervisionRequest parses /supervision arguments. Bare /supervision
// degrades to the read-only `status` report, mirroring bare /debug.
func parseChatSupervisionRequest(argument string) (chatSupervisionRequest, error) {
	req := chatSupervisionRequest{}
	fields := splitChatCommandFields(argument)
	if len(fields) > 0 && strings.EqualFold(strings.TrimSpace(fields[0]), "supervision") {
		fields = fields[1:]
	}
	if len(fields) == 0 {
		req.Subcommand = "status"
		return req, nil
	}
	req.Subcommand = strings.ToLower(strings.TrimSpace(fields[0]))
	switch req.Subcommand {
	case "help", "-h", "--help":
		req.Subcommand = "help"
		return req, nil
	case "list", "ack", "defer", "resolve", "control", "watchdog", "supervisor", "execution-supervisor":
		// 动作/明细子命令原样转发给 /debug supervision：解析、CAS 版本校验与
		// 审计写入都只有一份实现，避免两条入口的语义漂移。
		req.Forward = "supervision " + strings.Join(fields, " ")
		return req, nil
	case "status", "audit", "wake", "resume":
	default:
		return req, fmt.Errorf("未知 supervision 子命令 %q\n用法：%s", req.Subcommand, chatSupervisionUsageText())
	}
	for index := 1; index < len(fields); index++ {
		token := strings.TrimSpace(fields[index])
		if token == "" {
			continue
		}
		name, value, hasValue := strings.Cut(token, "=")
		switch strings.ToLower(name) {
		case "--json":
			req.JSON = true
		case "--deliver", "--apply":
			req.Deliver = true
		case "--dry-run":
			// 默认就是预览（dry-run）；显式写出来等价，仅便于脚本自解释。
			req.Deliver = false
		case "--team":
			if !hasValue {
				index++
				if index >= len(fields) {
					return req, fmt.Errorf("--team 缺少取值\n用法：%s", chatSupervisionUsageText())
				}
				value = fields[index]
			}
			req.TeamID = strings.TrimSpace(value)
		case "--limit":
			if !hasValue {
				index++
				if index >= len(fields) {
					return req, fmt.Errorf("--limit 缺少取值\n用法：%s", chatSupervisionUsageText())
				}
				value = fields[index]
			}
			limit, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || limit <= 0 {
				return req, fmt.Errorf("--limit 需要正整数，收到 %q", value)
			}
			req.Limit = limit
		default:
			// Positional turn id of /supervision resume.
			if req.Subcommand == "resume" && !strings.HasPrefix(token, "-") && req.TurnID == "" {
				req.TurnID = token
				continue
			}
			return req, fmt.Errorf("未知参数 %q\n用法：%s", token, chatSupervisionUsageText())
		}
	}
	if req.Subcommand != "wake" && req.Deliver {
		return req, fmt.Errorf("--deliver 仅适用于 /supervision wake")
	}
	if req.Subcommand == "resume" && req.TurnID != "" && strings.ContainsAny(req.TurnID, " \t") {
		return req, fmt.Errorf("turn id 不能包含空白，收到 %q", req.TurnID)
	}
	return req, nil
}

// handleSupervisionCommand is the /supervision entry used by the legacy
// dispatcher. Unified terminals go through the structured command cell so no
// variant can revive the legacy terminal writer.
func handleSupervisionCommand(session *ChatSession, command string) bool {
	if unifiedDirectInteractiveOutput(session) {
		if result, handled := tryExecuteStructuredSupervisionCommand(session, command); handled {
			_ = renderChatCommandResult(session, result, false)
			return false
		}
	}
	text, err := handleChatSupervisionCommand(session, extractCommandArgument(command))
	if err != nil {
		printChatCommandOutput(session, "错误: "+err.Error())
		return false
	}
	printChatCommandOutput(session, text)
	return false
}

// tryExecuteStructuredSupervisionCommand renders /supervision as one finite
// command cell. It always claims the command (unknown subcommands become an
// explicit usage error instead of a silent fall-through).
func tryExecuteStructuredSupervisionCommand(session *ChatSession, command string) (CommandResult, bool) {
	text, err := handleChatSupervisionCommand(session, extractCommandArgument(command))
	if err != nil {
		return commandTextResult("错误: " + err.Error()), true
	}
	return commandTextResult(text), true
}

// handleChatSupervisionCommand runs one manual audit command and returns the
// finite text report (or a delegated /debug supervision result).
func handleChatSupervisionCommand(session *ChatSession, argument string) (string, error) {
	req, err := parseChatSupervisionRequest(argument)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	switch req.Subcommand {
	case "help":
		return chatSupervisionUsageText(), nil
	case "status":
		return runChatSupervisionAudit(ctx, session, req, false)
	case "audit":
		return runChatSupervisionAudit(ctx, session, req, true)
	case "wake":
		return runChatSupervisionWake(ctx, session, req)
	case "resume":
		return runChatSupervisionResume(ctx, session, req)
	default:
		if req.Forward != "" {
			return handleChatDebugSupervisionCommand(session, req.Forward)
		}
		return "", fmt.Errorf("未知 supervision 子命令 %q\n用法：%s", req.Subcommand, chatSupervisionUsageText())
	}
}

// chatSupervisionReport is the read-only manual audit payload. It is the same
// object for the text and --json projections, so scripts and humans never see
// divergent numbers.
type chatSupervisionReport struct {
	GeneratedAt      string                      `json:"generated_at"`
	Subcommand       string                      `json:"subcommand"`
	AutoAuditEnabled bool                        `json:"auto_audit_enabled"`
	TurnEndCheck     bool                        `json:"turn_end_check"`
	Scopes           []string                    `json:"scopes,omitempty"`
	Digest           *supervision.Digest         `json:"digest,omitempty"`
	Snapshot         *supervision.Snapshot       `json:"snapshot,omitempty"`
	ParkedTurns      []chatSupervisionParkedTurn `json:"parked_turns,omitempty"`

	Delivery string   `json:"delivery,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// chatSupervisionParkedTurn is the durable parked-turn row that /supervision
// status|audit renders. AttemptExhausted is the explicit blocked state: the
// automatic resume budget is spent, so nothing but the manual
// /supervision resume entry will ever wake this turn again.
type chatSupervisionParkedTurn struct {
	SessionID        string `json:"session_id"`
	TurnID           string `json:"turn_id"`
	EpisodeID        string `json:"episode_id,omitempty"`
	Status           string `json:"status"`
	Attempt          int    `json:"attempt"`
	AttemptLimit     int    `json:"attempt_limit"`
	AttemptExhausted bool   `json:"attempt_exhausted"`
	ResultsConsumed  bool   `json:"results_consumed"`
	ObligationCount  int    `json:"obligation_count"`
	ParkedAt         string `json:"parked_at,omitempty"`
	SettlementID     string `json:"settlement_id,omitempty"`
}

func runChatSupervisionAudit(ctx context.Context, session *ChatSession, req chatSupervisionRequest, detailed bool) (string, error) {
	report, err := chatSupervisionBuildReport(ctx, session, req, detailed)
	if err != nil {
		return "", err
	}
	if req.JSON {
		return chatSupervisionJSONText(report)
	}
	return chatSupervisionReportText(report, detailed), nil
}

func runChatSupervisionWake(ctx context.Context, session *ChatSession, req chatSupervisionRequest) (string, error) {
	report, err := chatSupervisionBuildReport(ctx, session, req, false)
	if err != nil {
		return "", err
	}
	if req.Deliver {
		delivery, err := chatSupervisionDeliverWake(ctx, session, req)
		if err != nil {
			return "", err
		}
		report.Delivery = delivery
	}
	if req.JSON {
		return chatSupervisionJSONText(report)
	}
	return chatSupervisionWakeText(report, req.Deliver), nil
}

// chatSupervisionBuildReport collects the read-only picture. detailed adds the
// digest rows and the descendants matrix (audit); status keeps counters only.
func chatSupervisionBuildReport(ctx context.Context, session *ChatSession, req chatSupervisionRequest, detailed bool) (chatSupervisionReport, error) {
	report := chatSupervisionReport{
		GeneratedAt:      time.Now().UTC().Format(time.RFC3339),
		Subcommand:       req.Subcommand,
		AutoAuditEnabled: chatSupervisionAutoAuditEnabled(session),
		TurnEndCheck:     chatSupervisionAutoAuditEnabled(session),
	}
	report.Scopes = chatDebugSupervisionScopes(session, req.TeamID)
	if len(report.Scopes) == 0 {
		return report, fmt.Errorf("supervision scope is required：当前会话缺少 runtime session id")
	}
	sessionID := strings.TrimSpace(currentRuntimeSessionID(session))
	if sessionID == "" {
		return report, fmt.Errorf("supervision scope is required：当前会话缺少 runtime session id")
	}
	controller := chatSupervisionController(session)
	if controller == nil {
		return report, fmt.Errorf("当前会话没有 supervision 控制面：本地宿主未启用监督控制面（durable store 未接线）")
	}
	digest, err := controller.SupervisionSnapshot(ctx, sessionID, toolbroker.SupervisionSnapshotArgs{Limit: req.Limit})
	if err != nil {
		return report, fmt.Errorf("读取 lifecycle digest 失败：%w", err)
	}
	report.Digest = digest
	report.ParkedTurns = chatSupervisionParkedTurns(ctx, session, sessionID)
	if detailed {
		snapshot, err := controller.SupervisionDescendants(ctx, sessionID, toolbroker.SupervisionDescendantsArgs{
			Mode:            "descendants",
			Health:          "any",
			IncludeTerminal: false,
			Limit:           req.Limit,
		})
		if err != nil {
			return report, fmt.Errorf("读取 descendants 矩阵失败：%w", err)
		}
		report.Snapshot = snapshot
	}

	return report, nil
}

// chatSupervisionParkedTurns reads the durable parked-turn rows of this
// session. It is a read-only projection: no lease, no receipt, no mutation.
func chatSupervisionParkedTurns(ctx context.Context, session *ChatSession, sessionID string) []chatSupervisionParkedTurn {
	if session == nil || session.LocalRuntimeHost == nil {
		return nil
	}
	store := session.LocalRuntimeHost.SubagentBatches
	if store == nil || !store.IsDurable() {
		return nil
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	records, err := store.ListTurnSuspensions(ctx, sessionID)
	if err != nil {
		return nil
	}
	rows := make([]chatSupervisionParkedTurn, 0, len(records))
	for _, record := range records {
		if record == nil {
			continue
		}
		status := strings.TrimSpace(string(record.Status))
		if status == "" {
			status = string(subagentbatch.TurnStatusParked)
		}
		parkedAt := ""
		if !record.ParkedAt.IsZero() {
			parkedAt = record.ParkedAt.UTC().Format(time.RFC3339)
		}
		rows = append(rows, chatSupervisionParkedTurn{
			SessionID:        record.SessionID,
			TurnID:           record.TurnID,
			EpisodeID:        record.EpisodeID,
			Status:           status,
			Attempt:          record.Attempt,
			AttemptLimit:     subagentbatch.MaxUnconsumedSettlementRetries,
			AttemptExhausted: record.ResultsRetryExhausted(),
			ResultsConsumed:  record.ResultsConsumed,
			ObligationCount:  len(record.ObligationIDs),
			ParkedAt:         parkedAt,
			SettlementID:     record.SettlementIdentity(),
		})
	}
	return rows
}

// chatSupervisionController resolves the local control-plane reader, which
// already enforces the same scope rules as the model-facing tools (a session
// can never widen its own scope).
func chatSupervisionController(session *ChatSession) *localSupervisionToolController {
	if session == nil || session.LocalRuntimeHost == nil {
		return nil
	}
	return newLocalSupervisionToolController(session.LocalRuntimeHost, session)
}

// chatSupervisionAutoAuditEnabled reports the effective supervision.turn_end_check
// value of this session's host (nil/false = manual audit only).
func chatSupervisionAutoAuditEnabled(session *ChatSession) bool {
	if session == nil || session.LocalRuntimeHost == nil {
		return false
	}
	return session.LocalRuntimeHost.supervisionConfig.TurnEndCheckEnabled()
}

func chatSupervisionDeliverWake(ctx context.Context, session *ChatSession, req chatSupervisionRequest) (string, error) {
	if session == nil || session.LocalRuntimeHost == nil {
		return "", fmt.Errorf("当前会话没有本地宿主，无法投递 durable wake")
	}
	consumer := session.LocalRuntimeHost.supervisionWake
	if consumer == nil {
		return "宿主未装配 wake consumer（supervisionWake=nil）：wake 保持 pending，下一次自然 turn 的 preflight digest 仍会注入。", nil
	}
	parentSessionID := strings.TrimSpace(currentRuntimeSessionID(session))
	if parentSessionID == "" {
		return "", fmt.Errorf("supervision scope is required：当前会话缺少 runtime session id")
	}
	delivered := make([]string, 0, 2)
	busy := false
	limited := false
	for _, scope := range chatDebugSupervisionScopes(session, req.TeamID) {
		teamID := ""
		if scope != parentSessionID {
			// team scope：父会话仍是本会话（team lead），团队只作为 root scope。
			teamID = scope
		}
		// Manual delivery is a non-event caller, but it still goes through the
		// lifecycle-owned dispatcher so it cannot overlap an event-path attempt
		// for the same parent and so team scopes keep their target identity.
		err := session.LocalRuntimeHost.requestSupervisedWakeDrainAndWaitForTeam(ctx, scope, parentSessionID, teamID)
		switch {
		case err == nil:
			delivered = append(delivered, scope)
		case errors.Is(err, supervision.ErrWakeParentBusy):
			busy = true
		case errors.Is(err, supervision.ErrWakeRateLimited):
			limited = true
		default:
			return "", fmt.Errorf("投递 durable wake 失败（scope=%s）：%w", scope, err)
		}
	}
	switch {
	case len(delivered) > 0:
		return fmt.Sprintf("已请求投递（scope=%s）：父会话可运行且预算允许时已转为一次监督 turn；否则 wake 保持 pending。", strings.Join(delivered, ", ")), nil
	case busy:
		return "父会话当前不可运行（running / waiting approval / waiting input / rewinding）：wake 保持 pending，下一次自然 turn 的 preflight digest 仍会注入。", nil
	case limited:
		return "wake 预算已耗尽（窗口内该 class 已达上限）：wake 保持 pending，窗口滚动后可再投递；关键行也可先 ack/defer 处理。", nil
	default:
		return "没有匹配的未领取 durable wake：无需投递。", nil
	}
}

// runChatSupervisionResume is the manual repair entry for a parked turn that
// nothing wakes any more. It clears the spent automatic-resume budget (or
// reopens a stalled running row) and immediately nudges the same resume
// service the lifecycle paths use, so the manual and automatic routes cannot
// drift apart.
func runChatSupervisionResume(ctx context.Context, session *ChatSession, req chatSupervisionRequest) (string, error) {
	if session == nil || session.LocalRuntimeHost == nil {
		return "", fmt.Errorf("当前会话没有本地宿主，无法恢复挂起 turn")
	}
	host := session.LocalRuntimeHost
	store := host.SubagentBatches
	if store == nil || !store.IsDurable() {
		return "", fmt.Errorf("当前会话没有 durable 挂起记录存储（subagent batch store 未接线）：无法执行 /supervision resume")
	}
	parentSessionID := strings.TrimSpace(currentRuntimeSessionID(session))
	if parentSessionID == "" {
		return "", fmt.Errorf("supervision scope is required：当前会话缺少 runtime session id")
	}
	records, err := store.ListTurnSuspensions(ctx, parentSessionID)
	if err != nil {
		return "", fmt.Errorf("读取挂起 turn 失败：%w", err)
	}
	requested := strings.TrimSpace(req.TurnID)
	targets := make([]*subagentbatch.TurnSuspension, 0, len(records))
	for _, record := range records {
		if record == nil {
			continue
		}
		if requested != "" && !strings.EqualFold(strings.TrimSpace(record.TurnID), requested) {
			continue
		}
		targets = append(targets, record)
	}
	if len(targets) == 0 {
		if requested != "" {
			return fmt.Sprintf("没有找到 turn %s 的挂起记录（可能已结束或已被清理）：无需恢复。", requested), nil
		}
		return "当前会话没有挂起 turn：无需恢复。", nil
	}
	service := supervision.TurnResumeService{Host: host.turnResumeHost("")}
	lines := []string{"supervision resume（人工恢复挂起 turn）"}
	for _, record := range targets {
		lines = append(lines, chatSupervisionResumeOne(ctx, service, store, record)...)
	}
	if req.JSON {
		payload, marshalErr := json.MarshalIndent(map[string]interface{}{
			"subcommand": "resume",
			"session_id": parentSessionID,
			"output":     lines,
		}, "", "  ")
		if marshalErr != nil {
			return "", fmt.Errorf("序列化 supervision resume 结果失败：%w", marshalErr)
		}
		return string(payload), nil
	}
	return strings.Join(lines, "\n"), nil
}

// chatSupervisionResumeOne repairs one parked row and reports what happened.
func chatSupervisionResumeOne(
	ctx context.Context,
	service supervision.TurnResumeService,
	store subagentbatch.BatchStore,
	record *subagentbatch.TurnSuspension,
) []string {
	turnID := strings.TrimSpace(record.TurnID)
	status := strings.TrimSpace(string(record.Status))
	lines := []string{fmt.Sprintf(
		"  - turn=%s status=%s attempt=%d/%d results_consumed=%t episode=%s",
		chatSupervisionDash(turnID),
		chatSupervisionDash(chatSupervisionTurnStatus(status)),
		record.Attempt,
		subagentbatch.MaxUnconsumedSettlementRetries,
		record.ResultsConsumed,
		chatSupervisionDash(record.EpisodeID),
	)}
	if turnID == "" {
		lines = append(lines, "    跳过：挂起记录缺少 turn id。")
		return lines
	}
	switch status {
	case string(subagentbatch.TurnStatusDone):
		lines = append(lines, "    跳过：turn 已结束（done）。")
		return lines
	case string(subagentbatch.TurnStatusRunning):
		// A running row whose parent run never started holds no lease, so the
		// expired-lease recovery cannot see it; reopening is the documented
		// stalled-resume repair, applied here on operator request.
		stallStore, ok := store.(subagentbatch.TurnStallRecoveryStore)
		if !ok || stallStore == nil {
			lines = append(lines, "    跳过：store 不支持重开 running 行（缺少 TurnStallRecoveryStore）。")
			return lines
		}
		reopened, err := stallStore.ReopenRunningTurn(ctx, record.SessionID, turnID, record.Version, time.Now().UTC())
		if err != nil {
			lines = append(lines, fmt.Sprintf("    失败：重开 running 行出错：%v", err))
			return lines
		}
		if !reopened {
			lines = append(lines, "    跳过：running 行已被并发更新（version 变化），请重试。")
			return lines
		}
		lines = append(lines, "    已重开：running → parked（stalled resume 人工修复）。")
	}
	if record.ResultsRetryExhausted() {
		resetStore, ok := store.(subagentbatch.TurnAttemptResetStore)
		if !ok || resetStore == nil {
			lines = append(lines, "    跳过：store 不支持重置 attempt 预算（缺少 TurnAttemptResetStore）。")
			return lines
		}
		reset, err := resetStore.ResetTurnAttempt(
			ctx, record.SessionID, turnID, int64(record.Epoch),
			subagentbatch.MaxUnconsumedSettlementRetries, time.Now().UTC(),
		)
		if err != nil {
			lines = append(lines, fmt.Sprintf("    失败：重置 attempt 预算出错：%v", err))
			return lines
		}
		if !reset {
			lines = append(lines, "    跳过：预算重置未生效（epoch/status 已变化），请重试。")
			return lines
		}
		lines = append(lines, fmt.Sprintf("    已重置自动 resume 预算（attempt %d → 0）。", record.Attempt))
	}
	result, err := service.Nudge(ctx, record.SessionID, turnID)
	if err != nil {
		lines = append(lines, fmt.Sprintf("    失败：投递 resume 出错：%v", err))
		return lines
	}
	switch {
	case result.Injected:
		lines = append(lines, fmt.Sprintf("    已投递 resume（attempt 计费=%t）：父会话已接管本次 turn。", result.AttemptRecorded))
	case result.Deferred:
		lines = append(lines, "    父会话当前不可运行：已排入宿主的有界重查队列，恢复空闲后会再次投递。")
	case result.Armed:
		lines = append(lines, "    已登记 wake_ready：投递将经由 supervised wake drain 完成。")
	case result.Partial:
		lines = append(lines, "    义务仍未全部终态：已投递一次进度报告，等子代理终态后再次 resume。")
	case result.Settled:
		lines = append(lines, "    跳过：该 turn 已结清（无待投递 resume）。")
	default:
		lines = append(lines, "    跳过：没有可投递的 resume（记录可能已变化或义务未终态）。")
	}
	return lines
}

func chatSupervisionTurnStatus(status string) string {
	if strings.TrimSpace(status) == "" {
		return string(subagentbatch.TurnStatusParked)
	}
	return status
}

func chatSupervisionJSONText(report chatSupervisionReport) (string, error) {
	payload, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return "", fmt.Errorf("序列化 supervision 报告失败：%w", err)
	}
	return string(payload), nil
}

func chatSupervisionReportText(report chatSupervisionReport, detailed bool) string {
	title := "supervision 状态（manual audit / status）"
	if detailed {
		title = "supervision 手动核查（manual audit / audit）"
	}
	lines := []string{title}
	lines = append(lines, fmt.Sprintf("  自动核查（turn 结束 drain + digest-only self-check）：%s", chatSupervisionAutoAuditStateText(report.AutoAuditEnabled)))
	lines = append(lines, fmt.Sprintf("  根 scope：%s", strings.Join(report.Scopes, ", ")))
	lines = append(lines, fmt.Sprintf("  生成时间：%s", report.GeneratedAt))
	lines = append(lines, chatSupervisionDigestText(report.Digest, detailed)...)
	lines = append(lines, chatSupervisionParkedTurnsText(report.ParkedTurns)...)
	if detailed {
		lines = append(lines, chatSupervisionSnapshotText(report.Snapshot)...)
	}

	for _, warning := range report.Warnings {
		lines = append(lines, "  警告："+warning)
	}
	if detailed {
		lines = append(lines, "  提示：/supervision list 查看通知明细；ack/defer/resolve/control 见 /supervision help；显式投递用 /supervision wake --deliver。")
	} else {
		lines = append(lines, "  提示：/supervision audit 查看明细；/supervision wake 查看并投递积压 wake；/supervision help 查看全部子命令。")
	}
	return strings.Join(lines, "\n")
}

// chatSupervisionParkedTurnsText renders the durable parked rows and flags the
// explicit blocked state: an exhausted turn is invisible to Nudge/Sweep and the
// only closure left is the manual /supervision resume entry.
func chatSupervisionParkedTurnsText(rows []chatSupervisionParkedTurn) []string {
	if len(rows) == 0 {
		return []string{"  挂起 turn：无"}
	}
	exhausted := 0
	lines := []string{fmt.Sprintf("  挂起 turn：%d", len(rows))}
	for _, row := range rows {
		line := fmt.Sprintf("    - turn=%s status=%s attempt=%d/%d results_consumed=%t obligations=%d episode=%s",
			chatSupervisionDash(row.TurnID),
			chatSupervisionDash(row.Status),
			row.Attempt,
			row.AttemptLimit,
			row.ResultsConsumed,
			row.ObligationCount,
			chatSupervisionDash(row.EpisodeID),
		)
		if row.ParkedAt != "" {
			line += " parked_at=" + row.ParkedAt
		}
		if row.AttemptExhausted {
			exhausted++
			line += " blocked=resume_budget_exhausted"
		}
		lines = append(lines, line)
	}
	if exhausted > 0 {
		lines = append(lines, fmt.Sprintf(
			"  ⚠ %d 个挂起 turn 的自动 resume 预算已耗尽（不会被 Sweep/Nudge 再唤醒）：执行 /supervision resume <turn_id> 人工恢复。",
			exhausted,
		))
	}
	return lines
}

func chatSupervisionWakeText(report chatSupervisionReport, deliverRequested bool) string {
	lines := []string{"supervision wake（手动投递）"}
	lines = append(lines, fmt.Sprintf("  自动核查（turn 结束 drain + digest-only self-check）：%s", chatSupervisionAutoAuditStateText(report.AutoAuditEnabled)))
	lines = append(lines, fmt.Sprintf("  根 scope：%s", strings.Join(report.Scopes, ", ")))

	for _, warning := range report.Warnings {
		lines = append(lines, "  警告："+warning)
	}
	if report.Delivery != "" {
		lines = append(lines, "  投递结果："+report.Delivery)
	} else if deliverRequested {
		lines = append(lines, "  投递结果：未执行（宿主未装配 wake consumer）。")
	} else {
		lines = append(lines, "  提示：以上仅为预览（不 claim、不 resolve）；需要立即尝试投递时执行 /supervision wake --deliver。")
	}
	return strings.Join(lines, "\n")
}

func chatSupervisionAutoAuditStateText(enabled bool) string {
	if enabled {
		return "开启（supervision.turn_end_check=true，恢复 2026-09-16 §6.5 规则 2 的 turn 结束自动闭合语义）"
	}
	return "关闭（默认；turn 结束不 drain、不起 digest-only self-check，改用 /supervision audit|wake 手动核查）"
}

func chatSupervisionDigestText(digest *supervision.Digest, detailed bool) []string {
	if digest == nil {
		return []string{"  lifecycle digest：不可用（宿主未接线或读取失败）"}
	}
	lines := []string{fmt.Sprintf(
		"  lifecycle digest：critical_unresolved=%d action_required=%d auto_actions_in_progress=%d resolved_since_last_turn=%d stale=%d snapshot_seq=%d next_seq=%d",
		digest.CriticalUnresolved,
		digest.ActionRequired,
		digest.AutoActionsInProgress,
		digest.ResolvedSinceLastTurn,
		digest.StaleSubjects,
		digest.SnapshotSeq,
		digest.NextSeq,
	)}
	if digest.Truncated {
		lines = append(lines, "  （digest 已截断：用 /supervision audit --limit N 提高上限，或先处理关键行）")
	}
	if !detailed {
		return lines
	}
	if len(digest.Items) == 0 {
		lines = append(lines, "    未决行：无")
		return lines
	}
	for _, item := range digest.Items {
		line := fmt.Sprintf("    - %s:%s state=%s", item.SubjectKind, item.SubjectID, item.SupervisionState)
		if item.Reason != "" {
			line += " reason=" + item.Reason
		}
		if item.RecommendedAction != "" {
			line += " recommended=" + item.RecommendedAction
		}
		if len(item.AllowedActions) > 0 {
			line += " allowed=" + strings.Join(item.AllowedActions, ",")
		}
		if item.ActionRequired {
			line += " action_required=true"
		}
		if item.Stale {
			line += " stale=true"
		}
		if item.NotificationID != "" {
			line += " notification=" + item.NotificationID
		}
		lines = append(lines, line)
	}
	return lines
}

func chatSupervisionSnapshotText(snapshot *supervision.Snapshot) []string {
	if snapshot == nil {
		return []string{"  descendants 矩阵：不可用"}
	}
	lines := []string{fmt.Sprintf(
		"  descendants 矩阵：rows=%d action_required=%d stalled=%d timed_out=%d orphaned=%d invalid=%d canceling=%d terminal_unacknowledged=%d",
		len(snapshot.Descendants),
		snapshot.Summary.ActionRequired,
		snapshot.Summary.Stalled,
		snapshot.Summary.TimedOut,
		snapshot.Summary.Orphaned,
		snapshot.Summary.Invalid,
		snapshot.Summary.Canceling,
		snapshot.Summary.TerminalUnacknowledged,
	)}
	if snapshot.Truncated {
		lines = append(lines, "  （矩阵已截断：用 /supervision audit --limit N 提高上限）")
	}
	for _, row := range snapshot.Descendants {
		line := fmt.Sprintf("    - %s:%s execution=%s supervision=%s", row.Kind, row.ID, chatSupervisionDash(row.ExecutionStatus), row.SupervisionState)
		if row.HeartbeatAgeMs > 0 {
			line += fmt.Sprintf(" heartbeat_age=%s", (time.Duration(row.HeartbeatAgeMs) * time.Millisecond).Truncate(time.Second))
		}
		if row.ProgressAgeMs > 0 {
			line += fmt.Sprintf(" progress_age=%s", (time.Duration(row.ProgressAgeMs) * time.Millisecond).Truncate(time.Second))
		}
		if row.ExecutionDeadlineAt != nil {
			line += " deadline=" + row.ExecutionDeadlineAt.UTC().Format(time.RFC3339)
		}
		lines = append(lines, line)
	}
	return lines
}

func chatSupervisionDash(value string) string {
	if strings.TrimSpace(value) == "" {
		return "-"
	}
	return value
}

// chatSupervisionSubcommandQueueSafe reports whether a /supervision subcommand
// is read-only and therefore safe to park in the busy input queue. Actions
// (wake/ack/defer/resolve/control) are rejected while the agent is busy so a
// deferred mutation can never change supervision state at an invisible moment.
func chatSupervisionSubcommandQueueSafe(args []string) bool {
	if len(args) == 0 {
		// 裸 /supervision = status，只读。
		return true
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "status", "audit", "help", "-h", "--help", "list", "watchdog", "supervisor", "execution-supervisor":
		return true
	default:
		return false
	}
}
