package commands

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/aiclipaths"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/usageanalytics"
)

func currentSessionMonitor(session *ChatSession, id string) *historyguard.SessionMonitor {
	if session == nil || id == "" {
		return nil
	}
	var store chat.SessionStorage
	if host := session.LocalRuntimeHost; host != nil {
		store = host.SessionStore
	}
	if store == nil && session.SessionManager != nil {
		store = session.SessionManager.GetStorage()
	}
	reader, ok := store.(chat.MonitorReader)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	snapshots, _ := reader.ReadSessionMonitors(ctx, []string{id}, true, func(s *chat.Session) bool { return s.ID == id })
	return snapshots[id]
}

// Do not join arbitrary imported analytics rows with a local session by ID.
func statsAttachMonitors(dbOverride string, rows []usageanalytics.SessionRollup, detail *usageanalytics.SessionUsageDetail) {
	if len(rows) == 0 || strings.TrimSpace(dbOverride) != "" || strings.TrimSpace(os.Getenv(usageanalytics.EnvDBPath)) != "" {
		return
	}
	path := filepath.Join(aiclipaths.DefaultSessionsDir(), aiclipaths.DefaultSessionHistoryFileName)
	if _, err := os.Stat(path); err != nil {
		return
	}
	db, err := statsOpenReadOnlySQLite(path)
	if err != nil {
		return
	}
	defer db.Close()
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = strings.TrimSpace(row.RuntimeSessionID)
		if ids[i] == "" {
			ids[i] = row.SessionID
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	snapshots, err := chat.ReadSQLiteMonitors(ctx, db, ids, detail != nil, func(*chat.Session) bool { return true })
	if err != nil {
		return
	}
	for i, id := range ids {
		rows[i].AttachMonitor(snapshots[id])
		if detail != nil {
			detail.SessionMetrics = snapshots[id]
			detail.Session.Budget = rows[i].Budget
		}
	}
}

func monitorLimit(a *historyguard.Allowance, used int, unknown bool) string {
	if unknown {
		return "未知"
	}
	if a == nil {
		return strconv.Itoa(used)
	}
	return fmt.Sprintf("%d/%d（剩 %d，距交接 %d）", a.Used, a.Limit, a.Remaining, a.UntilHandoff)
}
func statsBudgetLabel(b *usageanalytics.SessionBudgetSummary) string {
	if b == nil {
		return "—"
	}
	label := fmt.Sprintf("#%d", b.Generation)
	for _, a := range []*historyguard.Allowance{b.Turns, b.Calls} {
		if a == nil {
			label += " —"
		} else {
			label += fmt.Sprintf(" %d/%d", a.Used, a.Limit)
		}
	}
	if b.Partial {
		label += " (partial)"
	}
	return label
}

func sessionMonitorLines(m *historyguard.SessionMonitor) []string {
	if m == nil {
		return nil
	}
	c := m.Current
	lines := []string{
		fmt.Sprintf("第 %d 代 · 客户端观测 · 修订 %d · 不含子会话", c.Generation, m.Revision),
		"助手 " + monitorLimit(c.Turns, c.AssistantTurns, c.Unknown) + " · 调用 " + monitorLimit(c.Calls, c.ModelAttempts, c.Unknown),
		fmt.Sprintf("含预占 %d · 不确定 %d · 重发 %d · 工具续请求 %d · 压缩 %d", c.Pending, c.Uncertain, c.RetryAttempts, c.ToolContinuations, c.CompactAttempts),
	}
	statuses := map[string]string{"met": "已满足", "unmet": "未满足", "unknown": "未知", "not_applicable": "不适用"}
	names := map[string]string{"user_interactions": "真实交互", "history_assistant_messages": "有效助手历史", "system_instruction": "系统指令", "valid_tool_definition": "有效声明", "paired_tool_calls": "工具配对"}
	lines = append(lines, "最低要求（本地规则）："+statuses[c.Requirements.Status])
	for _, check := range c.Requirements.Checks {
		actual := strconv.Itoa(check.Actual)
		if check.Status == "unknown" {
			actual = "未知"
		}
		lines = append(lines, fmt.Sprintf("%s %s/%d · %s", names[check.Name], actual, check.Minimum, statuses[check.Status]))
	}
	l := m.Local
	lines = append(lines, fmt.Sprintf("本地累计观测：交互 %d · 工具执行 %d · 配对 %d · 发送 %d（%d B）", l.UserInteractions, l.ToolExecutions, l.ToolPairs, l.ModelAttempts, l.PayloadBytes))
	if m.Window.Known {
		lines = append(lines, fmt.Sprintf("窗口 %d：用户 %d · 助手 %d · 正文 %d B", m.WindowID, m.Window.Users, m.Window.Assistants, m.MessageBytes))
		lines = append(lines, "最近成功输入 · 图片附件 "+monitorAttachments(m.Attachments))
		if len(m.Largest) > 0 {
			label := "正文 Top 5"
			if m.InputRequestID > 0 {
				label = fmt.Sprintf("输入请求 #%d · %s", m.InputRequestID, label)
			}
			parts := []string{label}
			for _, row := range m.Largest[:min(5, len(m.Largest))] {
				role := row.Role
				switch role {
				case "system", "developer", "user", "assistant", "tool":
				default:
					role = "未知"
				}
				parts = append(parts, fmt.Sprintf("#%d %s %d B", row.Index+1, role, row.Bytes))
			}
			lines = append(lines, strings.Join(parts, " · "))
		}
	}
	shown := false
	for i := len(m.Requests) - 1; i >= 0; i-- {
		r := m.Requests[i]
		if r.Provider != c.Provider || r.Generation != c.Generation {
			continue
		}
		if !shown {
			elapsed := "—"
			if r.Status != "pending" {
				elapsed = fmt.Sprintf("%d ms", r.DurationMS)
			}
			line := fmt.Sprintf("最近发送 #%d · %s · %d B · %s · %s", r.ID, r.Transport, r.Bytes, elapsed, r.Status)
			if r.TurnRef > 0 {
				line += fmt.Sprintf(" · 轮次 #%d", r.TurnRef)
			}
			if r.RetryOf > 0 {
				line += fmt.Sprintf(" · 重发自 #%d", r.RetryOf)
			}
			lines = append(lines, line)
			if turn := m.RecentTurns[r.TurnRef]; turn != nil {
				summary := fmt.Sprintf("轮次 #%d（近期记录）· 发送 %d · 无输出 %d · 不确定 %d · 工具失败 %d · 传输异常 %d",
					r.TurnRef, turn.Sends, turn.NoOutput, turn.Uncertain, turn.ToolFailures, turn.Issues)
				if turn.Retries > 0 {
					summary += fmt.Sprintf(" · 重发完成 %d/%d", turn.CompletedRetries, turn.Retries)
				}
				lines = append(lines, summary)
			}
			shown = true
		}
		if issue := r.Issue; issue != nil {
			kind := map[string]string{"http": "HTTP", "ws_close": "WS 关闭", "ws_write": "WS 写入失败",
				"ws_protocol": "无效 WS 事件", "ws_terminal": "WS 返回失败", "network": "网络错误",
				"timeout": "超时", "cancelled": "已取消"}[issue.Kind]
			if kind == "" {
				kind = "未知"
			}
			if issue.Code != 0 {
				kind += fmt.Sprintf(" %d", issue.Code)
			}
			lines = append(lines, fmt.Sprintf("最近传输异常 #%d · %s · %s", r.ID, kind, r.Status))
			break
		}
	}
	return lines
}

func monitorAttachments(a *historyguard.AttachmentStats) string {
	switch {
	case a == nil:
		return "—"
	case a.Count == 0:
		return "0"
	case a.Unknown == a.Count:
		return fmt.Sprintf("%d · 大小未知", a.Count)
	case a.Unknown > 0:
		return fmt.Sprintf("%d · 已知 %d B · %d 张大小未知", a.Count, a.KnownBytes, a.Unknown)
	default:
		return fmt.Sprintf("%d · 共 %d B", a.Count, a.KnownBytes)
	}
}
