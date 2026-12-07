package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	mcpadmin "github.com/wwsheng009/ai-agent-runtime/internal/mcp/admin"
)

// chat_mcp_picker.go 实现 §4.8 的 /mcp 交互菜单：
//
//	Stage 1  选择 MCP Server（可搜索；状态标记与来源直接来自 /mcp list 的同一份投影）
//	Stage 2  选择动作（查看状态 / 启用|停用 / 移除 / 热重载）
//	确认      动作复用既有 /mcp 文本通道执行（单一写路径，不在选择器内另起一套）
//
// 与其它 picker 一致：备用屏租约先释放、主渲染恢复之后才执行动作；非交互 /
// 非 TTY / JSON 输出降级为现有纯文本面板（/mcp list），行为不退化。

const (
	chatMCPPickerActionStatus    = "查看状态"
	chatMCPPickerActionReload    = "热重载全部 MCP"
	chatMCPPickerActionRemove    = "移除"
	chatMCPPickerActionClearAuth = "清除授权"

	chatMCPPickerCancelLabel = "返回上一层"
)

// canOpenChatMCPPicker 与其它 lease-bound picker 的门禁一致：主呈现器空闲、
// 独占 viewport、没有竞争中的弹窗 / 备用屏、没有进行中的回合。
func canOpenChatMCPPicker(session *ChatSession) bool {
	if session == nil || session.NoInteractive || session.JSONOutput ||
		session.Interaction == nil || session.Surface == nil {
		return false
	}
	if !chatSurfaceScreenGate(session) {
		return false
	}
	if session.RuntimeEventBridge != nil && session.RuntimeEventBridge.isRunActive() {
		return false
	}
	return ui.CanUseFullScreenList(resumeFullScreenTerminal(session))
}

// mcpPickerAction 是一个可执行动作：标签 + 要转交给 /mcp 文本通道的命令。
type mcpPickerAction struct {
	Label    string
	Command  string
	Confirm  bool // 破坏性动作需要二次确认
	ReopenAt int  // 执行后回到哪一层：0=回到 server 列表，-1=结束
}

// openChatMCPPicker 是 /mcp 交互菜单入口（命令层 effect 的消费者）。
func openChatMCPPicker(session *ChatSession, _ MCPPickerRequest) {
	if !canOpenChatMCPPicker(session) {
		return
	}
	openChatMCPPickerWithService(session, newChatMCPService())
}

// openChatMCPPickerWithService 便于单测注入替身服务。
func openChatMCPPickerWithService(session *ChatSession, service chatMCPService) {
	if service == nil {
		_ = renderChatCommandResult(session, commandTextResult("错误: MCP 管理服务不可用"), false)
		return
	}
	for {
		items, err := chatMCPPickerItemsWithSession(service, session)
		if err != nil {
			_ = renderChatCommandResult(session, commandErrorResult(err), false)
			return
		}
		if len(items) == 0 {
			_ = renderChatCommandResult(session, commandTextResult(chatMCPListTextWithSession(service, session)), false)
			return
		}

		picked, err := selectChatMCPPickerList(session, "选择 MCP Server",
			"Enter 打开操作 · Esc 取消", buildChatMCPPickerServerItems(items))
		if err != nil {
			_ = renderChatCommandResult(session, commandErrorResult(err), false)
			return
		}
		if picked.Cancelled || picked.Index < 0 || picked.Index >= len(items) {
			_ = renderChatCommandResult(session, commandTextResult("已取消选择 MCP"), false)
			return
		}

		selected := items[picked.Index]
		name := strings.TrimSpace(selected.Config.Name)
		var actions []mcpPickerAction
		if chatSessionRemoteFlagTargetForName(session, name) != nil {
			actions = chatMCPRemoteFlagActions(name, selected.Config.IsEnabled())
		} else {
			actions = chatMCPPickerActions(name, selected.Config.IsEnabled(), chatMCPPickerAuthStateOf(selected))
		}

		actionPicked, err := selectChatMCPPickerList(session, "MCP: "+name,
			"Enter 执行 · Esc 返回", buildChatMCPPickerActionItems(actions))
		if err != nil {
			_ = renderChatCommandResult(session, commandErrorResult(err), false)
			return
		}
		if actionPicked.Cancelled || actionPicked.Index < 0 || actionPicked.Index >= len(actions) {
			continue // 回到 server 列表
		}

		action := actions[actionPicked.Index]
		if strings.TrimSpace(action.Command) == "" {
			continue // "返回上一层"：不执行任何命令，回到 server 列表
		}
		if action.Confirm {
			confirmed, err := confirmChatMCPPickerAction(session, name, action.Label)
			if err != nil {
				_ = renderChatCommandResult(session, commandErrorResult(err), false)
				return
			}
			if !confirmed {
				continue
			}
		}

		text := chatMCPCommandTextWithSessionService(session, action.Command, service, func() {
			refreshChatMCPTools(session)
		})
		_ = renderChatCommandResult(session, commandTextResult(text), false)
		if action.ReopenAt < 0 {
			return
		}
	}
}

// chatMCPPickerItems 读取一次 MCP 列表（与 /mcp list 同源）。
func chatMCPPickerItems(service chatMCPService) ([]mcpadmin.Item, error) {
	return chatMCPPickerItemsWithSession(service, nil)
}

func chatMCPPickerItemsWithSession(service chatMCPService, session *ChatSession) ([]mcpadmin.Item, error) {
	ctx, cancel := context.WithTimeout(context.Background(), chatMCPCommandTimeout)
	defer cancel()
	items, err := service.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取 MCP 列表失败: %w", err)
	}
	items = appendSessionRemoteFlagItem(items, session)
	return items, nil
}

// buildChatMCPPickerServerItems 把 /mcp list 的行投影复用到选择器：第一行做标题，
// 其余行（endpoint / 来源 / 覆盖链）做详情，保证菜单与列表口径完全一致。
func buildChatMCPPickerServerItems(items []mcpadmin.Item) []ui.FullScreenListItem {
	rows := make([]ui.FullScreenListItem, 0, len(items))
	for _, item := range items {
		lines := chatMCPItemLines(item)
		title := item.Config.Name
		detail := ""
		if len(lines) > 0 {
			title = lines[0]
			detail = strings.TrimSpace(strings.Join(lines[1:], " · "))
		}
		rows = append(rows, ui.FullScreenListItem{
			Title:      title,
			Detail:     detail,
			SearchText: item.Config.Name,
		})
	}
	return rows
}

// buildChatMCPPickerActionItems 渲染动作列表（含"返回上一层"）。
func buildChatMCPPickerActionItems(actions []mcpPickerAction) []ui.FullScreenListItem {
	rows := make([]ui.FullScreenListItem, 0, len(actions))
	for _, action := range actions {
		rows = append(rows, ui.FullScreenListItem{
			Title:      action.Label,
			SearchText: action.Label,
		})
	}
	return rows
}

// chatMCPPickerAuthState 是选择器需要的一行授权态：是否配置 OAuth、是否已有令牌、
// 是否有未完成流程、当前是否被要求认证。
type chatMCPPickerAuthState struct {
	Configured bool
	Authorized bool
	Pending    bool
	NeedsAuth  bool
}

// chatMCPPickerAuthStateOf 从列表项推导授权态（令牌状态直接读本地令牌存储，零网络开销）。
func chatMCPPickerAuthStateOf(item mcpadmin.Item) chatMCPPickerAuthState {
	state := chatMCPPickerAuthState{Configured: item.Config.Auth != nil}
	if item.Status != nil {
		state.NeedsAuth = item.Status.RequiresAuth
	}
	if !state.Configured {
		return state
	}
	state.Pending = chatMCPAuthPendingActive(item.Config.Name)
	if status, ok := chatMCPAuthStatusFor(item.Config); ok {
		state.Authorized = status.Authenticated
		if status.NeedsAuth {
			state.NeedsAuth = true
		}
	}
	return state
}

// chatMCPPickerActions 按 server 当前状态给出动作集合。命令字符串全部落在既有
// /mcp 子命令上，选择器不新增写路径；OAuth 相关动作同样转交 /mcp auth 文本通道。
func chatMCPPickerActions(name string, enabled bool, authState chatMCPPickerAuthState) []mcpPickerAction {
	name = strings.TrimSpace(name)
	toggleLabel := "停用"
	toggleSub := "disable"
	if !enabled {
		toggleLabel = "启用"
		toggleSub = "enable"
	}
	sessionToggleLabel := "仅本会话停用"
	sessionToggleSub := "disable"
	if !enabled {
		sessionToggleLabel = "仅本会话启用"
		sessionToggleSub = "enable"
	}
	actions := []mcpPickerAction{
		{Label: chatMCPPickerActionStatus, Command: "/mcp status " + name, ReopenAt: 0},
	}
	if authState.Configured {
		authLabel := "认证"
		switch {
		case authState.Pending:
			authLabel = "完成授权"
		case authState.Authorized && !authState.NeedsAuth:
			authLabel = "重新认证"
		}
		actions = append(actions, mcpPickerAction{Label: authLabel, Command: "/mcp auth " + name, ReopenAt: 0})
		if authState.Authorized {
			actions = append(actions, mcpPickerAction{
				Label:    chatMCPPickerActionClearAuth,
				Command:  "/mcp auth " + name + " --clear",
				Confirm:  true,
				ReopenAt: 0,
			})
		}
	}
	actions = append(actions,
		mcpPickerAction{Label: toggleLabel, Command: "/mcp " + toggleSub + " " + name, ReopenAt: 0},
		mcpPickerAction{Label: sessionToggleLabel, Command: "/mcp " + sessionToggleSub + " " + name + " --session", ReopenAt: 0},
		mcpPickerAction{Label: chatMCPPickerActionReload, Command: "/mcp reload", ReopenAt: -1},
		mcpPickerAction{Label: chatMCPPickerActionRemove, Command: "/mcp remove " + name, Confirm: true, ReopenAt: 0},
		mcpPickerAction{Label: chatMCPPickerCancelLabel, Command: "", ReopenAt: -1},
	)
	return actions
}

// A --remote target exists only in this chat session, so its picker must not
// offer persistent enable/disable/remove actions that operate on mcp.yaml.
func chatMCPRemoteFlagActions(name string, enabled bool) []mcpPickerAction {
	name = strings.TrimSpace(name)
	toggleLabel := "仅本会话停用"
	toggleSub := "disable"
	if !enabled {
		toggleLabel = "仅本会话启用"
		toggleSub = "enable"
	}
	return []mcpPickerAction{
		{Label: chatMCPPickerActionStatus, Command: "/mcp status " + name, ReopenAt: 0},
		{Label: toggleLabel, Command: "/mcp " + toggleSub + " " + name + " --session", ReopenAt: 0},
		{Label: chatMCPPickerCancelLabel, Command: "", ReopenAt: -1},
	}
}

// confirmChatMCPPickerAction 是破坏性动作的二次确认（同一套全屏列表交互）。
func confirmChatMCPPickerAction(session *ChatSession, name, label string) (bool, error) {
	picked, err := selectChatMCPPickerList(session, label+" "+name,
		"Enter 确认 · Esc 取消", []ui.FullScreenListItem{
			{Title: "取消"},
			{Title: "确认" + label + " " + name},
		})
	if err != nil {
		return false, err
	}
	if picked.Cancelled || picked.Index <= 0 {
		return false, nil
	}
	return true, nil
}

// chatMCPPickerLeaseHooks binds the shared lease lifecycle
// (chat_picker_common.go) to this picker's UI-actor action identity.
var chatMCPPickerLeaseHooks = chatPickerLeaseHooks{
	Open:  func(leaseID uint64) ui.UIAction { return ui.OpenMCPPicker{LeaseID: leaseID} },
	Close: func(leaseID uint64) ui.UIAction { return ui.CloseMCPPicker{LeaseID: leaseID} },
}

// selectChatMCPPickerList 执行一次「接管备用屏 → 全屏列表 → 释放备用屏」的生命
// 周期：返回前必须等 actor 观察到 LeaseReleased，调用方才能继续碰终端或再开列表。
func selectChatMCPPickerList(session *ChatSession, title, subtitle string, items []ui.FullScreenListItem) (ui.FullScreenListResult, error) {
	// 批次 2：租约与 close 序列由统一框架承担；键位导航仍留在全屏列表原语内。
	var picked ui.FullScreenListResult
	res := runChatPickerScreen(session, chatPickerScreen{
		ID:    "mcp.picker",
		Title: title,
		Hooks: chatMCPPickerLeaseHooks,
		Run: func(s *ChatSession, lease ui.ScreenLease) error {
			var pickErr error
			picked, pickErr = ui.SelectFullScreenListWithLease(context.Background(), resumeFullScreenTerminal(s), ui.FullScreenListOptions{
				Title:        title,
				Subtitle:     subtitle,
				EmptyMessage: "没有可选项",
				ConfirmLabel: "确认",
				Items:        items,
			}, lease)
			return pickErr
		},
	})
	if res.Degraded {
		return ui.FullScreenListResult{}, fmt.Errorf("打开 MCP 选择器失败: %w", errChatPickerScreenUnavailable)
	}
	if res.Err == nil {
		return picked, nil
	}
	// 兼容映射：legacy 对 open 阶段的两个哨兵与 close 阶段的 actor 未就绪
	// 原样透传（调用方按 errors.Is 判定），其余经统一文案映射。
	if res.Phase == chatPickerPhaseOpen &&
		(errors.Is(res.Err, errChatPickerStateUncommitted) || errors.Is(res.Err, errChatPickerRenderNotReady)) {
		return ui.FullScreenListResult{}, res.Err
	}
	if errors.Is(res.Err, errChatPickerActorNotIdle) {
		return ui.FullScreenListResult{}, errChatPickerActorNotIdle
	}
	return ui.FullScreenListResult{}, chatPickerScreenErrorText("MCP 选择器", res)
}
