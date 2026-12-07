package commands

import (
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	mcpadmin "github.com/wwsheng009/ai-agent-runtime/internal/mcp/admin"
	mcpconfig "github.com/wwsheng009/ai-agent-runtime/internal/mcp/config"
)

// bare /mcp 与显式别名要求交互菜单；显式子命令必须继续走纯文本面板。
func TestChatMCPPickerRequested(t *testing.T) {
	for _, command := range []string{"/mcp", "/mcp select", "/mcp pick", "/mcp menu", "/mcp choose"} {
		if !chatMCPPickerRequested(command) {
			t.Fatalf("%q 应请求交互菜单", command)
		}
	}
	for _, command := range []string{
		"/mcp list", "/mcp ls", "/mcp status context7", "/mcp help",
		"/mcp enable x", "/mcp disable x", "/mcp remove x", "/mcp reload",
		"/mcp add foo https://example.com/mcp",
	} {
		if chatMCPPickerRequested(command) {
			t.Fatalf("%q 不得请求交互菜单", command)
		}
	}
}

// 无全屏表面（测试环境即无 TTY）时必须降级为列表文本，且不产生 picker effect。
func TestExecuteStructuredMCPCommandDegradesWithoutSurface(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	session := &ChatSession{}

	for _, command := range []string{"/mcp", "/mcp select"} {
		result := executeStructuredMCPCommand(session, command)
		if result.Screen != nil {
			t.Fatalf("%s 在无表面时不得请求选择器: %#v", command, result.Screen)
		}
		text := strings.TrimSpace(ui.RenderDocumentPlain(result.Document()))
		if text == "" {
			t.Fatalf("%s 降级后应给出列表文本", command)
		}
		// 降级结果绝不能是"未知子命令 select"这类解析错误。
		if strings.Contains(text, "未知子命令") {
			t.Fatalf("%s 降级结果不应报未知子命令:\n%s", command, text)
		}
	}
}

func TestChatMCPRemoteFlagActionsDoNotPersist(t *testing.T) {
	actions := chatMCPRemoteFlagActions("127-0-0-1", true)
	if len(actions) != 3 {
		t.Fatalf("remote action count = %d, want 3", len(actions))
	}
	if actions[0].Command != "/mcp status 127-0-0-1" {
		t.Fatalf("status action = %q", actions[0].Command)
	}
	if actions[1].Command != "/mcp disable 127-0-0-1 --session" {
		t.Fatalf("session toggle action = %q", actions[1].Command)
	}
	if actions[2].Command != "" || actions[2].Label != chatMCPPickerCancelLabel {
		t.Fatalf("cancel action = %+v", actions[2])
	}
	for _, action := range actions {
		if strings.HasPrefix(action.Command, "/mcp remove") ||
			(strings.HasPrefix(action.Command, "/mcp enable") && !strings.Contains(action.Command, "--session")) ||
			(strings.HasPrefix(action.Command, "/mcp disable") && !strings.Contains(action.Command, "--session")) {
			t.Fatalf("remote flag picker must not persist mutations: %+v", action)
		}
	}
}

func TestChatMCPPickerItemsIncludesSessionRemoteFlagTarget(t *testing.T) {
	isolateProcessMCPManager(t)
	target, err := buildRemoteFlagTargetWithToken("http://127.0.0.1:18765", "session-token")
	if err != nil {
		t.Fatalf("build remote flag target: %v", err)
	}
	MCPManagerInstance = &statusProbeManager{serverName: target.ServerName, connected: true}
	session := &ChatSession{RemoteFlagTarget: target}

	items, err := chatMCPPickerItemsWithSession(newFakeChatMCPService(), session)
	if err != nil {
		t.Fatalf("list picker items: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("picker items = %d, want one session-only remote target: %+v", len(items), items)
	}
	if items[0].Config.Name != target.ServerName || items[0].Status == nil || !items[0].Status.Connected {
		t.Fatalf("session remote picker item = %+v", items[0])
	}
}

// 动作集合必须覆盖状态/启停/移除/热重载，且全部落在既有 /mcp 子命令上（非 OAuth server）。
func TestChatMCPPickerActionsMapToExistingSubcommands(t *testing.T) {
	enabled := chatMCPPickerActions("context7", true, chatMCPPickerAuthState{})
	labels := make([]string, 0, len(enabled))
	byLabel := map[string]mcpPickerAction{}
	for _, action := range enabled {
		labels = append(labels, action.Label)
		byLabel[action.Label] = action
	}
	want := []string{chatMCPPickerActionStatus, "停用", "仅本会话停用", chatMCPPickerActionReload, chatMCPPickerActionRemove, chatMCPPickerCancelLabel}
	if strings.Join(labels, "|") != strings.Join(want, "|") {
		t.Fatalf("动作顺序 = %v, want %v", labels, want)
	}
	if got := byLabel[chatMCPPickerActionStatus].Command; got != "/mcp status context7" {
		t.Fatalf("状态动作 = %q", got)
	}
	if got := byLabel["停用"].Command; got != "/mcp disable context7" {
		t.Fatalf("停用动作 = %q", got)
	}
	if got := byLabel["仅本会话停用"].Command; got != "/mcp disable context7 --session" {
		t.Fatalf("仅本会话停用动作 = %q", got)
	}
	if !byLabel[chatMCPPickerActionRemove].Confirm {
		t.Fatal("移除必须要求二次确认")
	}
	if got := byLabel[chatMCPPickerCancelLabel].Command; got != "" {
		t.Fatalf("返回上一层不应携带命令: %q", got)
	}

	// 停用的 server：动作变为"启用"。
	disabled := chatMCPPickerActions("local-fs", false, chatMCPPickerAuthState{})
	found := ""
	foundSession := ""
	for _, action := range disabled {
		if action.Label == "启用" {
			found = action.Command
		}
		if action.Label == "仅本会话启用" {
			foundSession = action.Command
		}
		if action.Label == "停用" {
			t.Fatalf("已停用 server 不应再给停用动作: %#v", disabled)
		}
	}
	if found != "/mcp enable local-fs" {
		t.Fatalf("启用动作 = %q", found)
	}
	if foundSession != "/mcp enable local-fs --session" {
		t.Fatalf("仅本会话启用动作 = %q", foundSession)
	}
}

// server 列表行必须复用 /mcp list 的同一份投影（标题行 + 详情行）。
func TestBuildChatMCPPickerServerItemsReusesListProjection(t *testing.T) {
	items := []mcpadmin.Item{
		{Config: mcpconfig.MCPConfig{
			Name:    "context7",
			Type:    "streamable",
			URL:     "https://mcp.context7.com/mcp",
			Command: "",
		}},
	}
	rows := buildChatMCPPickerServerItems(items)
	if len(rows) != 1 {
		t.Fatalf("rows = %#v", rows)
	}
	if !strings.Contains(rows[0].Title, "context7") || !strings.Contains(rows[0].Title, "已停用") {
		t.Fatalf("标题应复用 list 投影（含状态标记）: %q", rows[0].Title)
	}
	if !strings.Contains(rows[0].Detail, "mcp.context7.com") {
		t.Fatalf("详情应带 endpoint: %q", rows[0].Detail)
	}
	if rows[0].SearchText != "context7" {
		t.Fatalf("搜索文本应为 server 名: %q", rows[0].SearchText)
	}
}

func TestBuildChatMCPPickerActionItems(t *testing.T) {
	rows := buildChatMCPPickerActionItems(chatMCPPickerActions("x", true, chatMCPPickerAuthState{}))
	if len(rows) != 6 {
		t.Fatalf("动作行数 = %d", len(rows))
	}
	for _, row := range rows {
		if strings.TrimSpace(row.Title) == "" || row.SearchText == "" {
			t.Fatalf("动作行必须可搜索且有标题: %#v", row)
		}
	}
}
