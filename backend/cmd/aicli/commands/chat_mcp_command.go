package commands

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	mcpadmin "github.com/wwsheng009/ai-agent-runtime/internal/mcp/admin"
	"github.com/wwsheng009/ai-agent-runtime/internal/mcp/config"
)

const chatMCPCommandTimeout = 60 * time.Second

const chatMCPCommandUsage = `用法:
  /mcp                                    交互菜单（选择 server → 查看状态/启停/移除/热重载）
  /mcp select                             同上；无全屏界面时降级为 /mcp list
  /mcp list                               列出全部 MCP 与连接状态
  /mcp status <name>                      查看单个 MCP 的配置与运行状态
  /mcp add <name> <url> [options]         新增 URL 传输（http(s)→streamable，ws(s)→websocket）
       --type streamable|sse|websocket    显式指定传输类型
       --trust local|trusted_remote|untrusted_remote
       --header "Name: Value"             可重复；URL 传输会映射为 HEADER_* 环境变量
       --env KEY=VALUE                    可重复
       --description <text> | --disabled
  /mcp add <name> --command <cmd> [--arg <arg>]...   新增 stdio 传输
  /mcp add-json <name> <JSON|@文件>       用一段 JSON 新增/更新（可粘 Claude/Cursor 片段）
  /mcp enable <name> | disable <name> [--session]
                                          启用/停用（默认写配置并热重载；
                                          --session 仅本会话生效、不写配置；
                                          全局停用时可 --session 临时连接）
  /mcp remove <name>                      删除并热重载
  /mcp reload                             重新加载配置并重连
  /mcp auth                               查看各 OAuth server 的授权状态
  /mcp auth <name>                        发起/继续授权（给出授权链接；已回调则直接完成）
  /mcp auth <name> <回调URL|code>          用回调 URL 或裸 code 完成授权
  /mcp auth <name> --clear                清除该 server 的 OAuth 令牌
  /mcp auth <name> --status               查看单个 server 的授权状态
  /mcp help                               显示本帮助`

// chatMCPService 抽象 /mcp 需要的管理能力，便于测试注入替身。
type chatMCPService interface {
	ConfigPath() string
	List(ctx context.Context) ([]mcpadmin.Item, error)
	Get(ctx context.Context, name string) (*config.MCPConfig, error)
	Add(ctx context.Context, req mcpadmin.UpsertRequest) (*config.MCPConfig, error)
	Remove(ctx context.Context, name string) error
	SetEnabled(ctx context.Context, name string, enabled bool) (*config.MCPConfig, error)
	Reload(ctx context.Context) error
}

// newChatMCPService 构造 /mcp 使用的管理服务：复用 chat 进程内的 MCP manager，
// 使启停/热重载直接作用于当前会话的连接与工具。
func newChatMCPService() chatMCPService {
	options := []mcpadmin.Option{mcpadmin.WithApplyOnMutate(true)}
	if manager := MCPManagerInstance; manager != nil {
		options = append(options, mcpadmin.WithManager(manager))
	}
	return mcpadmin.NewService(resolveMCPConfigPathForWrite(), options...)
}

// refreshChatMCPTools 把最新 MCP 工具重新注册进当前会话的 FunctionRegistry，
// 并应用会话级覆盖（临时连接登记 + 已停用 server 的函数撤销）；
// 失败不阻断命令输出（下一次注册或重启会话会覆盖）。
func refreshChatMCPTools(session *ChatSession) {
	if session == nil {
		return
	}
	if session.FunctionRegistry != nil {
		_ = registerMCPTools(session.FunctionRegistry, session)
	}
	refreshSessionScopedMCP(session)
}

func chatMCPCommandText(command string) string {
	return chatMCPCommandTextWithSessionService(nil, command, newChatMCPService(), nil)
}

// chatMCPCommandTextWithService 解析并执行 /mcp 子命令，返回纯文本结果；
// onMutate 在写操作成功后回调（用于刷新会话工具注册表）。
func chatMCPCommandTextWithService(command string, service chatMCPService, onMutate func()) string {
	return chatMCPCommandTextWithSessionService(nil, command, service, onMutate)
}

// chatMCPCommandTextWithSessionService 与 chatMCPCommandTextWithService 同逻辑，
// 额外携带当前会话以支持 `--session` 会话级启停与列表标注。
func chatMCPCommandTextWithSessionService(session *ChatSession, command string, service chatMCPService, onMutate func()) string {
	args := splitChatCommandFields(extractCommandArgument(command))
	if len(args) == 0 {
		return chatMCPListTextWithSession(service, session)
	}
	switch strings.ToLower(args[0]) {
	case "help", "-h", "--help":
		return chatMCPCommandUsage
	case "list", "ls":
		return chatMCPListTextWithSession(service, session)
	case "select", "pick", "menu", "choose":
		// 无可用全屏表面时的降级：回到列表面板（与 bare /mcp 同口径）。
		return chatMCPListTextWithSession(service, session)
	case "status", "show", "info":
		if len(args) < 2 {
			return "错误: 需要指定 MCP 名称\n用法: /mcp status <name>"
		}
		return chatMCPStatusTextWithSession(service, args[1], session)
	case "add":
		return chatMCPAddText(service, args[1:], onMutate)
	case "add-json":
		// JSON 含空格/引号/`&`，会 tokenizer 拆散：按原文取「子命令+名称」之后的内容。
		remainder := dropChatCommandWords(extractCommandArgument(command), 2)
		return chatMCPAddJSONText(service, args[1:], remainder, onMutate)
	case "remove", "rm", "delete":
		if len(args) < 2 {
			return "错误: 需要指定 MCP 名称\n用法: /mcp remove <name>"
		}
		return chatMCPMutationText(service, onMutate, "移除", args[1], func(ctx context.Context, name string) error {
			return service.Remove(ctx, name)
		})
	case "enable", "disable":
		enabled := strings.ToLower(args[0]) == "enable"
		name, sessionScoped, errText := parseChatMCPToggleArgs(args[1:], args[0])
		if errText != "" {
			return errText
		}
		if sessionScoped {
			// 仅本会话：不写配置文件；全局停用的 server 走会话私有临时连接。
			text, mutated := chatMCPSessionToggleText(session, name, enabled)
			if mutated && onMutate != nil {
				onMutate()
			}
			return text
		}
		action := "启用"
		if !enabled {
			action = "停用"
		}
		return chatMCPMutationText(service, onMutate, action, name, func(ctx context.Context, name string) error {
			_, err := service.SetEnabled(ctx, name, enabled)
			return err
		})
	case "reload":
		return chatMCPReloadText(service, onMutate)
	case "auth", "login":
		// 粘贴的回调 URL 含 `&`，会被 tokenizer 拆散：按原文取「子命令+名称」之后的内容。
		remainder := dropChatCommandWords(extractCommandArgument(command), 2)
		return chatMCPAuthText(service, args[1:], remainder, onMutate)
	default:
		return fmt.Sprintf("错误: 未知子命令 %q\n%s", args[0], chatMCPCommandUsage)
	}
}

func chatMCPListText(service chatMCPService) string {
	return chatMCPListTextWithSession(service, nil)
}

// chatMCPListTextWithSession 渲染 MCP 列表；session 非 nil 时合并 --remote
// 临时目标，并附加会话级覆盖标注。
func chatMCPListTextWithSession(service chatMCPService, session *ChatSession) string {
	if service == nil {
		return "错误: MCP 管理服务不可用"
	}
	ctx, cancel := context.WithTimeout(context.Background(), chatMCPCommandTimeout)
	defer cancel()
	items, err := service.List(ctx)
	if err != nil {
		return "错误: 读取 MCP 列表失败: " + err.Error()
	}
	items = appendSessionRemoteFlagItem(items, session)
	configPath := strings.TrimSpace(service.ConfigPath())
	if len(items) == 0 {
		text := "当前没有配置 MCP Server"
		if configPath != "" {
			text += "（配置文件: " + configPath + "）"
		}
		return text + "\n用 /mcp add <name> <url> 或 aicli mcp add 新增。"
	}
	connected := 0
	for _, item := range items {
		if item.Status != nil && item.Status.Connected {
			connected++
		}
	}
	lines := []string{fmt.Sprintf("MCP Servers（%d 个，已连接 %d 个）", len(items), connected)}
	if configPath != "" {
		lines = append(lines, "配置: "+configPath)
	}
	for _, item := range items {
		lines = append(lines, chatMCPItemLines(item)...)
		if label := chatMCPStateLabel(session, item.Config.Name); label != "" {
			lines = append(lines, "    "+label)
		}
	}
	return strings.Join(lines, "\n")
}

// appendSessionRemoteFlagItem adds the --remote endpoint to the chat-local
// management view. The admin service's persisted config is intentionally unaware
// of this in-memory-only entry, even though MCPManagerInstance is serving it.
func appendSessionRemoteFlagItem(items []mcpadmin.Item, session *ChatSession) []mcpadmin.Item {
	if session == nil || session.RemoteFlagTarget == nil {
		return items
	}
	target := session.RemoteFlagTarget
	cfg := target.Config
	status := &config.MCPStatus{
		Name:          cfg.Name,
		Type:          cfg.Type,
		TrustLevel:    cfg.ResolvedTrustLevel(),
		ExecutionMode: cfg.ExecutionMode(),
		Enabled:       cfg.IsEnabled(),
	}
	if manager := MCPManagerInstance; manager != nil {
		if runtimeStatus, err := manager.GetMCPStatus(cfg.Name); err == nil && runtimeStatus != nil {
			copiedStatus := *runtimeStatus
			status = &copiedStatus
		}
	}
	// This target came from the CLI, not a config layer; never display stale
	// origin metadata from a same-named persisted entry that it replaced.
	status.ConfigSource = ""
	status.ConfigPath = ""
	status.ShadowedSources = nil
	item := mcpadmin.Item{Config: cfg, Status: status}

	for index := range items {
		if strings.EqualFold(strings.TrimSpace(items[index].Config.Name), strings.TrimSpace(cfg.Name)) {
			items[index] = item
			return items
		}
	}
	items = append(items, item)
	sort.Slice(items, func(i, j int) bool {
		return strings.ToLower(items[i].Config.Name) < strings.ToLower(items[j].Config.Name)
	})
	return items
}

func chatMCPStateLabel(session *ChatSession, name string) string {
	if label := sessionMCPStateLabel(session, name); label != "" {
		return label
	}
	if session != nil && session.RemoteFlagTarget != nil &&
		strings.EqualFold(strings.TrimSpace(session.RemoteFlagTarget.ServerName), strings.TrimSpace(name)) {
		return "本会话: --remote 临时连接（未写入配置）"
	}
	return ""
}

func chatMCPItemLines(item mcpadmin.Item) []string {
	name := strings.TrimSpace(item.Config.Name)
	if name == "" {
		name = "(未命名)"
	}
	enabled := item.Config.IsEnabled()
	marker := "○"
	status := "已停用"
	if enabled {
		marker = "◐"
		status = "已启用，未连接"
	}
	if item.Status != nil {
		switch {
		case item.Status.RequiresAuth:
			marker = "!"
			status = "需认证"
		case item.Status.Connected:
			marker = "●"
			status = "已连接"
		case !enabled:
			status = "已停用"
		}
		if item.Status.ToolCount > 0 {
			status += fmt.Sprintf(" · %d tools", item.Status.ToolCount)
		}
		if trust := strings.TrimSpace(string(item.Status.TrustLevel)); trust != "" {
			status += " · " + trust
		}
		if lastError := strings.TrimSpace(item.Status.LastError); lastError != "" {
			status += " · 错误: " + lastError
		}
	}
	transport := mcpadmin.NormalizeTransportType(item.Config.Type)
	if transport == "" {
		transport = "unknown"
	}
	lines := []string{fmt.Sprintf("%s %s [%s] %s", marker, name, transport, status)}
	if target := chatMCPEndpoint(item.Config); target != "" {
		lines = append(lines, "    "+target)
	}
	// 分层配置来源（§4.5 Step 1）：同名覆盖必须可见，否则「改了不生效」很难排查。
	if item.Status != nil {
		if source := mcpConfigSourceLabel(item.Status.ConfigSource, item.Status.ConfigPath); source != "" {
			lines = append(lines, "    来源: "+source)
		}
		for _, shadowed := range item.Status.ShadowedSources {
			lines = append(lines, fmt.Sprintf("    覆盖: %s (%s)", shadowed.Source, shadowed.Path))
		}
	}
	return lines
}

func chatMCPEndpoint(cfg config.MCPConfig) string {
	if mcpadmin.IsURLTransport(cfg.Type) {
		return strings.TrimSpace(cfg.URL)
	}
	parts := make([]string, 0, len(cfg.Args)+1)
	if command := strings.TrimSpace(cfg.Command); command != "" {
		parts = append(parts, command)
	}
	parts = append(parts, cfg.Args...)
	return strings.TrimSpace(strings.Join(parts, " "))
}

func chatMCPStatusText(service chatMCPService, name string) string {
	return chatMCPStatusTextWithSession(service, name, nil)
}

// chatMCPStatusTextWithSession 渲染单个 MCP 状态；session 内的 --remote
// 临时目标从内存配置读取，其它 server 仍从管理服务读取。
func chatMCPStatusTextWithSession(service chatMCPService, name string, session *ChatSession) string {
	if service == nil {
		return "错误: MCP 管理服务不可用"
	}
	ctx, cancel := context.WithTimeout(context.Background(), chatMCPCommandTimeout)
	defer cancel()
	var (
		cfg *config.MCPConfig
		err error
	)
	if target := chatSessionRemoteFlagTargetForName(session, name); target != nil {
		copy := target.Config
		cfg = &copy
	} else {
		cfg, err = service.Get(ctx, name)
		if err != nil {
			return fmt.Sprintf("错误: 读取 MCP %q 失败: %v", name, err)
		}
	}
	if cfg == nil {
		return fmt.Sprintf("错误: 未找到 MCP %q", name)
	}

	lines := []string{strings.TrimSpace(cfg.Name)}
	appendField := func(label, value string) {
		if strings.TrimSpace(value) != "" {
			lines = append(lines, "  "+label+": "+value)
		}
	}
	transport := mcpadmin.NormalizeTransportType(cfg.Type)
	if transport == "" {
		transport = "unknown"
	}
	appendField("类型", transport)
	appendField("信任级别", strings.TrimSpace(string(cfg.ResolvedTrustLevel())))
	appendField("地址", strings.TrimSpace(cfg.URL))
	appendField("命令", chatMCPEndpoint(*cfg))
	appendField("描述", strings.TrimSpace(cfg.Description))
	if cfg.MaxParallelCalls > 0 {
		appendField("并行上限", fmt.Sprintf("%d", cfg.MaxParallelCalls))
	}
	if cfg.Timeout.Duration > 0 {
		appendField("超时", cfg.Timeout.Duration.String())
	}
	if len(cfg.Env) > 0 {
		appendField("环境变量", fmt.Sprintf("%d 项", len(cfg.Env)))
	}

	if chatSessionRemoteFlagTargetForName(session, cfg.Name) == nil {
		if items, err := service.List(ctx); err == nil {
			for _, item := range items {
				if !strings.EqualFold(strings.TrimSpace(item.Config.Name), strings.TrimSpace(cfg.Name)) || item.Status == nil {
					continue
				}
				status := "未连接"
				if item.Status.Connected {
					status = "已连接"
				}
				status += fmt.Sprintf("（%d tools）", item.Status.ToolCount)
				appendField("运行状态", status)
				if !item.Status.LastConnect.IsZero() {
					appendField("最近连接", item.Status.LastConnect.Format(time.RFC3339))
				}
				appendField("最近错误", strings.TrimSpace(item.Status.LastError))
				break
			}
		}
	}
	if target := chatSessionRemoteFlagTargetForName(session, cfg.Name); target != nil {
		status := "未连接"
		if manager := MCPManagerInstance; manager != nil {
			if runtimeStatus, err := manager.GetMCPStatus(cfg.Name); err == nil && runtimeStatus != nil {
				status = "未连接"
				if runtimeStatus.Connected {
					status = "已连接"
				}
				status += fmt.Sprintf("（%d tools）", runtimeStatus.ToolCount)
				appendField("最近错误", strings.TrimSpace(runtimeStatus.LastError))
			}
		}
		appendField("运行状态", status)
		appendField("会话来源", "--remote 临时连接（未写入配置）")
	} else if label := chatMCPStateLabel(session, cfg.Name); label != "" {
		appendField("会话覆盖", label)
	}
	return strings.Join(lines, "\n")
}

func chatSessionRemoteFlagTargetForName(session *ChatSession, name string) *remoteFlagTarget {
	target := sessionRemoteFlagTarget(session)
	if target == nil {
		return nil
	}
	if !strings.EqualFold(
		strings.TrimSpace(target.ServerName),
		strings.TrimSpace(name),
	) {
		return nil
	}
	return target
}

type chatMCPAddOptions struct {
	transport   string
	target      string
	command     string
	args        []string
	headers     []string
	env         []string
	description string
	trust       string
	disabled    bool
}

func chatMCPAddText(service chatMCPService, args []string, onMutate func()) string {
	if service == nil {
		return "错误: MCP 管理服务不可用"
	}
	if len(args) == 0 {
		return "错误: 需要指定 MCP 名称\n用法: /mcp add <name> <url> 或 /mcp add <name> --command <cmd> [--arg <arg>]..."
	}
	name := strings.TrimSpace(args[0])
	if name == "" {
		return "错误: MCP 名称不能为空"
	}
	opts, errText := parseChatMCPAddOptions(args[1:])
	if errText != "" {
		return errText
	}
	transport := chatMCPResolveTransport(opts)
	enabled := !opts.disabled
	request := mcpadmin.UpsertRequest{Name: name, Type: transport, Enabled: &enabled}
	if opts.description != "" {
		description := opts.description
		request.Description = &description
	}
	if opts.trust != "" {
		request.TrustLevel = opts.trust
	}
	if mcpadmin.IsURLTransport(transport) {
		target := strings.TrimSpace(opts.target)
		if target == "" {
			return "错误: URL 传输需要 <url> 或 --url\n用法: /mcp add " + name + " <url> [--type streamable|sse|websocket]"
		}
		request.URL = target
	} else {
		command := strings.TrimSpace(opts.command)
		if command == "" {
			command = strings.TrimSpace(opts.target)
		}
		if command == "" {
			return "错误: stdio 传输需要 --command <cmd> 或 <command>\n用法: /mcp add " + name + " --command <cmd> [--arg <arg>]..."
		}
		request.Command = command
		request.Args = append([]string(nil), opts.args...)
	}
	if headers := parseMCPHeaderOptions(opts.headers); len(headers) > 0 {
		request.Headers = headers
	}
	if env := parseChatMCPEnvOptions(opts.env); len(env) > 0 {
		request.Env = env
	}

	ctx, cancel := context.WithTimeout(context.Background(), chatMCPCommandTimeout)
	defer cancel()
	if _, err := service.Add(ctx, request); err != nil {
		return fmt.Sprintf("错误: 新增 MCP %q 失败: %v", name, err)
	}
	if onMutate != nil {
		onMutate()
	}
	lines := []string{fmt.Sprintf("✓ 已新增 MCP %q（%s）", name, transport)}
	if path := strings.TrimSpace(service.ConfigPath()); path != "" {
		lines = append(lines, "  配置: "+path)
	}
	lines = append(lines, "  用 /mcp status "+name+" 查看连接状态与工具数。")
	return strings.Join(lines, "\n")
}

func parseChatMCPAddOptions(args []string) (chatMCPAddOptions, string) {
	var opts chatMCPAddOptions
	for index := 0; index < len(args); index++ {
		token := args[index]
		if !strings.HasPrefix(token, "--") && !strings.HasPrefix(token, "-") {
			if opts.target == "" {
				opts.target = token
				continue
			}
			return opts, "错误: 多余的参数 " + token
		}
		next := func() (string, bool) {
			if index+1 < len(args) {
				index++
				return args[index], true
			}
			return "", false
		}
		switch token {
		case "--type", "-t":
			value, ok := next()
			if !ok {
				return opts, "错误: " + token + " 需要取值"
			}
			opts.transport = value
		case "--url":
			value, ok := next()
			if !ok {
				return opts, "错误: --url 需要取值"
			}
			opts.target = value
		case "--command", "-c":
			value, ok := next()
			if !ok {
				return opts, "错误: --command 需要取值"
			}
			opts.command = value
		case "--arg", "-a":
			value, ok := next()
			if !ok {
				return opts, "错误: --arg 需要取值"
			}
			opts.args = append(opts.args, value)
		case "--header", "-H":
			value, ok := next()
			if !ok {
				return opts, "错误: --header 需要取值（示例: --header \"Authorization: Bearer x\"）"
			}
			opts.headers = append(opts.headers, value)
		case "--env", "-e":
			value, ok := next()
			if !ok {
				return opts, "错误: --env 需要取值（示例: --env API_KEY=xxx）"
			}
			opts.env = append(opts.env, value)
		case "--description", "-d":
			value, ok := next()
			if !ok {
				return opts, "错误: --description 需要取值"
			}
			opts.description = value
		case "--trust":
			value, ok := next()
			if !ok {
				return opts, "错误: --trust 需要取值"
			}
			opts.trust = value
		case "--disabled":
			opts.disabled = true
		case "--enabled":
			opts.disabled = false
		default:
			return opts, "错误: 未知参数 " + token + "\n" + chatMCPCommandUsage
		}
	}
	return opts, ""
}

// parseChatMCPToggleArgs 解析 enable/disable 的位置参数：<name> 与可选的 --session。
func parseChatMCPToggleArgs(args []string, subcommand string) (name string, sessionScoped bool, errText string) {
	for _, token := range args {
		switch token {
		case "--session", "-s":
			sessionScoped = true
		default:
			if name != "" {
				return "", sessionScoped, "错误: 多余的参数 " + token + "\n" + chatMCPCommandUsage
			}
			name = strings.TrimSpace(token)
		}
	}
	if name == "" {
		return "", sessionScoped, "错误: 需要指定 MCP 名称\n用法: /mcp " + strings.ToLower(strings.TrimSpace(subcommand)) + " <name> [--session]"
	}
	return name, sessionScoped, ""
}

func chatMCPResolveTransport(opts chatMCPAddOptions) string {
	if explicit := strings.TrimSpace(opts.transport); explicit != "" {
		return mcpadmin.NormalizeTransportType(explicit)
	}
	if strings.TrimSpace(opts.command) != "" {
		return "stdio"
	}
	target := strings.ToLower(strings.TrimSpace(opts.target))
	switch {
	case strings.HasPrefix(target, "ws://"), strings.HasPrefix(target, "wss://"):
		return "websocket"
	case strings.HasPrefix(target, "http://"), strings.HasPrefix(target, "https://"):
		return "streamable"
	default:
		return "stdio"
	}
}

func parseChatMCPEnvOptions(values []string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	parsed := make(map[string]string, len(values))
	for _, item := range values {
		parts := strings.SplitN(item, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		if key == "" {
			continue
		}
		parsed[key] = parts[1]
	}
	return parsed
}

func chatMCPMutationText(
	service chatMCPService,
	onMutate func(),
	action string,
	name string,
	mutate func(context.Context, string) error,
) string {
	if service == nil {
		return "错误: MCP 管理服务不可用"
	}
	ctx, cancel := context.WithTimeout(context.Background(), chatMCPCommandTimeout)
	defer cancel()
	if err := mutate(ctx, name); err != nil {
		return fmt.Sprintf("错误: %s MCP %q 失败: %v", action, name, err)
	}
	if onMutate != nil {
		onMutate()
	}
	lines := []string{fmt.Sprintf("✓ 已%s MCP %q", action, name)}
	if path := strings.TrimSpace(service.ConfigPath()); path != "" {
		lines = append(lines, "  配置: "+path)
	}
	return strings.Join(lines, "\n")
}

func chatMCPReloadText(service chatMCPService, onMutate func()) string {
	if service == nil {
		return "错误: MCP 管理服务不可用"
	}
	ctx, cancel := context.WithTimeout(context.Background(), chatMCPCommandTimeout)
	defer cancel()
	if err := service.Reload(ctx); err != nil {
		return "错误: 热重载 MCP 配置失败: " + err.Error()
	}
	if onMutate != nil {
		onMutate()
	}
	summary := ""
	if items, err := service.List(ctx); err == nil {
		connected := 0
		for _, item := range items {
			if item.Status != nil && item.Status.Connected {
				connected++
			}
		}
		summary = fmt.Sprintf("（%d 个，已连接 %d 个）", len(items), connected)
	}
	return "✓ 已热重载 MCP 配置" + summary
}

// executeStructuredMCPCommand 把 /mcp 结果投影为统一的命令单元。
//
// bare /mcp（以及 /mcp select|pick|menu）在可交互屏幕上开 §4.8 的
// server→动作选择器；其余子命令与无屏幕场景保持既有纯文本面板。
func executeStructuredMCPCommand(session *ChatSession, command string) CommandResult {
	if chatMCPPickerRequested(command) && canOpenChatMCPPicker(session) {
		return CommandResult{
			Action: CommandContinue,
			Screen: chatScreenEffectSpec("mcp.picker", "MCP 服务器", func(s *ChatSession) {
				openChatMCPPicker(s, MCPPickerRequest{})
			}),
		}
	}
	text := chatMCPCommandTextWithSessionService(session, command, newChatMCPService(), func() {
		refreshChatMCPTools(session)
	})
	if id, title, ok := chatMCPReadOnlyScreenIdentity(command); ok && unifiedDirectInteractiveOutput(session) {
		// 批次 3 尾批：服务器清单/状态是有限只读页面，走 ScreenDocument；
		// 启停与热重载回执保持主屏内联单元格。
		return chatScreenDocResult(chatScreenMCPReadOnlySpec(id, title, text))
	}
	return commandTextResult(text)
}

// chatMCPReadOnlyScreenIdentity 判定 /mcp 的只读 list/status 子命令并给出副屏
// 身份；bare /mcp 与 select 别名走 picker（见 chatMCPPickerRequested），
// 动作回执与工具启停结果不进入副屏。
func chatMCPReadOnlyScreenIdentity(command string) (string, string, bool) {
	fields := strings.Fields(extractCommandArgument(command))
	if len(fields) == 0 {
		return "", "", false
	}
	switch strings.ToLower(fields[0]) {
	case "list", "ls":
		return "mcp.list", "MCP 服务器列表", true
	case "status":
		return "mcp.status", "MCP 服务器状态", true
	default:
		return "", "", false
	}
}

// chatMCPPickerRequested 判定命令是否要求交互菜单：bare /mcp 与显式 select 别名。
// `/mcp list`（显式列表）永不开选择器，保证脚本/非 TTY 口径稳定。
func chatMCPPickerRequested(command string) bool {
	args := splitChatCommandFields(extractCommandArgument(command))
	if len(args) == 0 {
		return true
	}
	switch strings.ToLower(args[0]) {
	case "select", "pick", "menu", "choose":
		return true
	default:
		return false
	}
}
