package commands

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/aiclipaths"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
	"github.com/wwsheng009/ai-agent-runtime/internal/usageanalytics"
)

func TestSessionMonitorCLIAndWeb(t *testing.T) {
	runMonitorFixture(t, nil)
}

func runMonitorFixture(t *testing.T, checkBrowser func(*ChatSession, historyguard.BudgetRequest)) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv(usageanalytics.EnvDBPath, "")
	dir := aiclipaths.DefaultSessionsDir()
	require.True(t, strings.HasPrefix(dir, home))
	store, err := chat.NewSQLiteSessionStorage(chat.PersistentSessionStorageConfig{Path: filepath.Join(dir, aiclipaths.DefaultSessionHistoryFileName)})
	require.NoError(t, err)
	defer store.CloseStorage()
	s := chat.NewSession("u")
	ctx := context.Background()
	require.NoError(t, store.Save(ctx, s))
	b := historyguard.BudgetRequest{Thread: s.ID, Provider: "p", TurnID: "fixture-turn",
		Policy: agentconfig.SessionPolicy{AutoCompactCallLimit: new(95), AutoCompactCallReserve: new(5)}}
	b.History = []types.Message{{Role: "user", ContentParts: []types.ContentPart{
		{Type: types.ContentPartText, Text: "你a"},
		{Type: types.ContentPartImage, ImageURL: "data:image/png;base64,AQID"},
		{Type: types.ContentPartImage, Path: "private.png"},
	}}, {Role: "assistant", Content: "abc"}, {Role: "tool", Content: "123456"},
		{Role: "system", Content: "ab"}, {Role: "user", Content: "你你"}, {Role: "user", Content: "a"}}
	owner := chat.WithBudgetOwner(ctx, store, s.ID)
	attempt, err := b.Reserve(owner, historyguard.Send{Bytes: 100, Transport: "http"})
	require.NoError(t, err)
	session := &ChatSession{SessionManager: chat.NewSessionManager(store, nil), RuntimeSession: s}
	defer session.SessionManager.Stop()
	web := chatWebAnalysisStatusPayload(session, nil)
	require.Contains(t, strings.Join(web["monitor_lines"].([]string), " "), "调用 1/95（剩 94，距交接 89）")
	require.Contains(t, strings.Join(buildChatStatusBoxLines(session, 130), " "), "含预占 1")
	require.NoError(t, attempt.Finish(ctx, historyguard.Outcome{Success: true}))
	rejected, err := b.Reserve(owner, historyguard.Send{Bytes: 120, Transport: "http"})
	require.NoError(t, err)
	rejected.NoteIssue("http", 429)
	require.NoError(t, rejected.Finish(ctx, historyguard.Outcome{NoOutput: true}))
	retry, err := b.Reserve(owner, historyguard.Send{Bytes: 120, Transport: "http", Retry: true, RetryOf: rejected.ID()})
	require.NoError(t, err)
	require.NoError(t, retry.Finish(ctx, historyguard.Outcome{Success: true}))
	web = chatWebAnalysisStatusPayload(session, nil)
	cli := strings.Join(buildChatStatusBoxLines(session, 130), " ")
	for _, expected := range []string{
		"图片附件 2 · 已知 3 B · 1 张大小未知", "输入请求 #5", "#3 tool 6 B", "#5 user 6 B",
		"轮次 #1（近期记录）· 发送 3 · 无输出 1", "传输异常 1", "重发完成 1/1", "重发自 #3", "HTTP 429", "调用 3/95",
	} {
		require.Contains(t, strings.Join(web["monitor_lines"].([]string), " "), expected)
		require.Contains(t, cli, expected)
	}
	rows := []usageanalytics.SessionRollup{{SessionID: s.ID}}
	statsAttachMonitors("custom.db", rows, nil)
	require.Nil(t, rows[0].Budget)
	var detail usageanalytics.SessionUsageDetail
	statsAttachMonitors("", rows, &detail)
	require.Equal(t, web["session_metrics"], detail.SessionMetrics)
	monitor, err := (&localSessionMetaLookup{store: store}).ReadUsageMonitor(ctx, s.ID)
	require.NoError(t, err)
	require.Equal(t, detail.SessionMetrics, monitor)
	require.Equal(t, &historyguard.AttachmentStats{Count: 2, KnownBytes: 3, Unknown: 1}, monitor.Attachments)
	require.NotEmpty(t, monitor.ArchiveID)
	require.Equal(t, rows[0].Budget.Revision, detail.SessionMetrics.Revision)
	require.Equal(t, "未知", monitorLimit(nil, 0, true))
	require.Equal(t, int64(6), monitor.Revision)
	require.Len(t, monitor.Requests, 3)
	require.Equal(t, []int64{1, 3, 5}, []int64{attempt.ID(), rejected.ID(), retry.ID()})
	require.Equal(t, retry.ID(), monitor.InputRequestID)
	require.Equal(t, rejected.ID(), monitor.Requests[2].RetryOf)
	require.Equal(t, &historyguard.TransportIssue{Kind: "http", Code: 429}, monitor.Requests[1].Issue)
	require.Equal(t, &historyguard.MonitorTurn{
		Sends: 3, NoOutput: 1, Retries: 1, CompletedRetries: 1, Issues: 1, LastIssueID: 3, LastIssue: monitor.Requests[1].Issue,
	}, monitor.RecentTurns[1])
	for i, status := range []string{"completed", "no_output", "completed"} {
		require.Equal(t, status, monitor.Requests[i].Status)
		require.Equal(t, attempt.ID(), monitor.Requests[i].TurnRef)
	}
	require.Equal(t, []historyguard.MessageSize{
		{Index: 2, Role: "tool", Bytes: 6}, {Index: 4, Role: "user", Bytes: 6},
		{Index: 0, Role: "user", Bytes: 4}, {Index: 1, Role: "assistant", Bytes: 3},
		{Index: 3, Role: "system", Bytes: 2},
	}, monitor.Largest)
	for _, width := range []int{chatStatusMinimumContentWidth, chatStatusDefaultContentWidth} {
		var text strings.Builder
		for _, line := range buildChatStatusBoxLines(session, width) {
			require.LessOrEqual(t, ui.DisplayWidth(line), width+2)
			text.WriteString(strings.TrimSpace(strings.Trim(line, "│")))
		}
		compact := strings.ReplaceAll(text.String(), " ", "")
		for _, line := range web["monitor_lines"].([]string) {
			require.Contains(t, compact, strings.ReplaceAll(line, " ", ""))
		}
	}

	withWebTestSession(t, session)
	rec := httptest.NewRecorder()
	HandleChatWebAPIAnalysis(rec, httptest.NewRequest("GET", "/web/api/analysis/status", nil))
	require.Equal(t, 200, rec.Code)
	var status struct {
		Metrics json.RawMessage `json:"session_metrics"`
		Lines   []string        `json:"monitor_lines"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &status))
	want, err := json.Marshal(monitor)
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(status.Metrics))
	require.Equal(t, web["monitor_lines"], status.Lines)
	for _, private := range []string{"fixture-turn", "private.png", "你a", "base64,"} {
		require.NotContains(t, rec.Body.String(), private)
	}
	if checkBrowser != nil {
		checkBrowser(session, b)
	}
}

func TestSessionMonitorAttachments(t *testing.T) {
	for _, tc := range []struct {
		stats *historyguard.AttachmentStats
		want  string
	}{
		{nil, "图片附件 —"},
		{&historyguard.AttachmentStats{}, "图片附件 0"},
		{&historyguard.AttachmentStats{Count: 2, Unknown: 2}, "图片附件 2 · 大小未知"},
		{&historyguard.AttachmentStats{Count: 2, KnownBytes: 6}, "图片附件 2 · 共 6 B"},
		{&historyguard.AttachmentStats{Count: 4, KnownBytes: 6, Unknown: 2}, "图片附件 4 · 已知 6 B · 2 张大小未知"},
	} {
		m := &historyguard.SessionMonitor{Attachments: tc.stats}
		m.Window.Known = true
		require.Contains(t, sessionMonitorLines(m), "最近成功输入 · "+tc.want)
	}
}
