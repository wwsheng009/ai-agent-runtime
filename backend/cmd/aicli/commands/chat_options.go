package commands

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/wwsheng009/ai-agent-runtime/internal/acp"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
)

type chatCommandOptions struct {
	// One snapshot per startup; all selectors must see the same workspace defaults.
	workspacePath  string
	workspacePrefs *config.AICLIChatConfig

	ProfileFlag   string
	AgentFlag     string
	ProviderFlag  string
	ModelFlag     string
	StreamFlag    bool
	StreamChanged bool
	// FastFlag / FastChanged mirror Stream: CLI override for Codex Fast mode.
	// Effective only when the resolved provider protocol is codex.
	FastFlag    bool
	FastChanged bool
	// Headless 是 --headless：无人值守启动。跳过所有启动期交互选择器
	// (provider/model/reasoning/stream)，按 flag > 会话 > aicli.chat 配置 >
	// providers 默认 > 第一个可用 provider 的顺序自动解析；没有任何可用
	// provider 时直接报错退出而不是阻塞在交互选择器上。不影响 TUI/聊天循环。
	Headless               bool
	NoInteractive          bool
	CompatMode             bool   // --compat-mode：强制无 ANSI 的兼容控制台输入路径
	InputMode              string // --input-mode：auto|system|custom；system 保留 Win7 conhost IME
	Debug                  bool   // --debug：输出兼容控制台输入诊断信息到 stderr
	Message                string // resolved startup prompt; --message is an alias of --prompt
	ImagePaths             []string
	LogDir                 string
	RequestTimeoutFlag     string
	ReasoningEffortFlag    string
	ReasoningEffortChanged bool
	DisableTools           bool
	HTTPDebug              bool
	FailFast               bool
	CLISkillDirs           []string
	CLISkillsTopK          int
	CLISkillsMode          string
	CLISkillsDebug         bool
	// NoSkills 是 --no-skills：跳过 skill 自动发现（工作区/.agents、用户级与
	// 配置目录），仅保留显式 --skill/--skills-dir 指定的目录。
	NoSkills              bool
	PermissionMode        runtimepolicy.Mode
	PermissionModeChanged bool
	// CLIAllowTools / CLIDenyTools are product-facing permission overlays
	// (--allow-tool / --deny-tool). Applied after profile tool policy.
	CLIAllowTools []string
	CLIDenyTools  []string
	// RemoteFlag is the raw `--remote <spec>` value.
	RemoteFlag string
	// RemoteToken is an in-memory bearer override for the session-scoped
	// --remote target. It is never written to MCP config files.
	RemoteToken string
	// AllowedDirs is CLI --add-dir: pre-admitted external directories (§4.5).
	AllowedDirs []string
	// TrustGrant is CLI --trust: durable grant of the current workspace before decide.
	TrustGrant               bool
	ApprovalReuseMode        chatApprovalReuseMode
	JSONOutput               bool
	OutputFlag               string
	JSONEnvelope             bool
	SessionIDFlag            string
	ResumeFlag               bool
	FullHistoryFlag          bool
	ListSessionsFlag         bool
	SessionDirFlag           string
	SessionUserFlag          string
	SessionTitleFlag         string
	SessionStateFlag         string
	SessionProviderFilter    string
	SessionModelFilter       string
	SessionCurrentDirOnly    bool
	SessionQueryFlag         string
	SessionLimitFlag         int
	RuntimeServerFlag        string
	RuntimeModeFlag          string
	RuntimeMode              string
	RuntimeServerURL         string
	ProviderChanged          bool
	ModelChanged             bool
	OutputFormat             string
	InputReader              *bufio.Reader
	SessionFilter            ChatSessionListFilter
	SessionFeaturesRequested bool
	RenderOutputFile         string // --render-output-file：交互聊天终端镜像落盘路径
	// ScriptFile / ScriptLines 是 --script 的多轮输入源：文件路径 + 解析期
	// 已拆分的非空行（见 chat_scripted_input.go）。
	ScriptFile  string
	ScriptLines []string
	// TranscriptFile 是 --transcript-file：无 ANSI 的语义 transcript 落盘路径
	// （见 chat_runtime_events.go 的 appendTranscriptLine）。
	TranscriptFile string
	// BudgetTokens 是 --budget-tokens 的单轮 token 预算（PR-4 §6.4）；0 表示不限制。
	BudgetTokens int
	// ACPMCPMode / ACPMCPClientPlan / ACPMCPCapabilities 是 ACP 宿主专用的
	// MCP 装配输入：模式来自 --acp-mcp，计划来自 session/new|load|resume 的
	// mcpServers 快照，能力位来自本次 initialize 实际通告的 mcpCapabilities。
	// 其它入口保持零值：模式零值等价 merge，计划为 nil 时不装配会话级 MCP。
	ACPMCPMode         acpMCPMode
	ACPMCPClientPlan   *acpMCPClientPlan
	ACPMCPCapabilities acp.MCPCapabilities
	// ACPHost 标记该会话由 ACP 宿主（agent stdio）创建，用于开启只有 ACP 才需要
	// 的收口行为（如本地配置链 MCP 的 turn 边界工具面刷新）。其它入口保持 false。
	ACPHost bool
}

func resolveChatInitialPrompt(cmd *cobra.Command) (string, error) {
	flags := cmd.Flags()
	prompt, message := "", ""
	promptChanged, messageChanged := false, false
	if flags.Lookup("prompt") != nil {
		prompt, _ = flags.GetString("prompt")
		promptChanged = flags.Changed("prompt")
	}
	if flags.Lookup("message") != nil {
		message, _ = flags.GetString("message")
		messageChanged = flags.Changed("message")
	}

	if promptChanged && messageChanged && prompt != message {
		return "", fmt.Errorf("--prompt 与 --message 指定了不同的启动消息")
	}
	if promptChanged {
		return prompt, nil
	}
	return message, nil
}

func normalizeChatConsoleInputMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	if mode == "" {
		mode = chatConsoleInputAuto
	}
	switch mode {
	case chatConsoleInputAuto, chatConsoleInputSystem, chatConsoleInputCustom:
		return mode, nil
	default:
		return "", fmt.Errorf(
			"--input-mode 必须是 %s、%s 或 %s，当前为 %q",
			chatConsoleInputAuto,
			chatConsoleInputSystem,
			chatConsoleInputCustom,
			raw,
		)
	}
}

func parseChatCommandOptions(cmd *cobra.Command, cfg *config.Config) (*chatCommandOptions, error) {
	if cmd == nil {
		return nil, fmt.Errorf("chat command is nil")
	}

	providerFlag, _ := cmd.Flags().GetString("provider")
	modelFlag, _ := cmd.Flags().GetString("model")
	profileFlag, _ := cmd.Flags().GetString("profile")
	agentFlag, _ := cmd.Flags().GetString("agent")
	streamFlag, _ := cmd.Flags().GetBool("stream")
	fastFlag := false
	fastChanged := false
	if cmd.Flags().Lookup("fast") != nil {
		fastFlag, _ = cmd.Flags().GetBool("fast")
		fastChanged = cmd.Flags().Changed("fast")
	}
	noInteractive, _ := cmd.Flags().GetBool("no-interactive")
	headlessFlag := false
	if cmd.Flags().Lookup("headless") != nil {
		headlessFlag, _ = cmd.Flags().GetBool("headless")
	}
	compatMode, _ := cmd.Flags().GetBool("compat-mode")
	inputModeFlag, _ := cmd.Flags().GetString("input-mode")
	inputMode, err := normalizeChatConsoleInputMode(inputModeFlag)
	if err != nil {
		return nil, err
	}
	debugMode, _ := cmd.Flags().GetBool("debug")
	message, err := resolveChatInitialPrompt(cmd)
	if err != nil {
		return nil, err
	}
	imagePaths, _ := cmd.Flags().GetStringSlice("image")
	logDir, _ := cmd.Flags().GetString("log-dir")
	requestTimeoutFlag, _ := cmd.Flags().GetString("request-timeout")
	reasoningEffortFlag, _ := cmd.Flags().GetString("reasoning-effort")
	turnBudgetTokens, _ := cmd.Flags().GetInt("budget-tokens")
	disableTools, _ := cmd.Flags().GetBool("disable-tools")
	httpDebug, _ := cmd.Flags().GetBool("debug-http")
	failFast, _ := cmd.Flags().GetBool("fail-fast")
	cliSkillDirs, _ := cmd.Flags().GetStringSlice("skills-dir")
	if flagSkillDirs, flagErr := cmd.Flags().GetStringSlice("skill"); flagErr == nil && len(flagSkillDirs) > 0 {
		cliSkillDirs = append(cliSkillDirs, flagSkillDirs...)
	}
	cliSkillsTopK, _ := cmd.Flags().GetInt("skills-top-k")
	cliSkillsMode, _ := cmd.Flags().GetString("skills-mode")
	cliSkillsDebug, _ := cmd.Flags().GetBool("skills-debug")
	cliNoSkills, _ := cmd.Flags().GetBool("no-skills")
	permissionModeFlag, _ := cmd.Flags().GetString("permission-mode")
	approvalReuseFlag, _ := cmd.Flags().GetString("approval-reuse")
	cliAllowTools, _ := cmd.Flags().GetStringSlice("allow-tool")
	cliDenyTools, _ := cmd.Flags().GetStringSlice("deny-tool")
	remoteFlag, _ := cmd.Flags().GetString("remote")
	remoteToken, _ := cmd.Flags().GetString("remote-token")
	remoteToken = strings.TrimSpace(remoteToken)
	if remoteToken != "" && strings.TrimSpace(remoteFlag) == "" {
		return nil, fmt.Errorf("--remote-token requires --remote")
	}
	addDirFlags, _ := cmd.Flags().GetStringSlice("add-dir")
	allowedDirs, err := applyChatAddDirFlagArgs(addDirFlags)
	if err != nil {
		return nil, err
	}
	trustGrant := false
	if cmd.Flags().Lookup("trust") != nil {
		trustGrant, _ = cmd.Flags().GetBool("trust")
	}
	yoloFlag, _ := cmd.Flags().GetBool("yolo")
	acceptEditsFlag, _ := cmd.Flags().GetBool("accept-edits")
	planModeFlag, _ := cmd.Flags().GetBool("plan")
	jsonOutput, _ := cmd.Flags().GetBool("json")
	outputFlag, _ := cmd.Flags().GetString("output")
	sessionIDFlag, _ := cmd.Flags().GetString("session")
	resumeFlag, _ := cmd.Flags().GetBool("resume")
	fullHistoryFlag := false
	if cmd.Flags().Lookup("full") != nil {
		fullHistoryFlag, _ = cmd.Flags().GetBool("full")
	}
	listSessionsFlag, _ := cmd.Flags().GetBool("list-sessions")
	sessionDirFlag, _ := cmd.Flags().GetString("session-dir")
	sessionUserFlag, _ := cmd.Flags().GetString("user")
	sessionTitleFlag, _ := cmd.Flags().GetString("title")
	sessionStateFlag, _ := cmd.Flags().GetString("session-state")
	sessionProviderFilterFlag, _ := cmd.Flags().GetString("session-provider")
	sessionModelFilterFlag, _ := cmd.Flags().GetString("session-model")
	sessionCurrentDirOnly, _ := cmd.Flags().GetBool("cwd")
	sessionWorkspaceFilterExplicit := sessionCurrentDirOnly && cmd.Flags().Changed("cwd")
	sessionQueryFlag, _ := cmd.Flags().GetString("session-query")
	sessionLimitFlag, _ := cmd.Flags().GetInt("session-limit")
	runtimeServerFlag, _ := cmd.Flags().GetString("runtime-server")
	runtimeModeFlag, _ := cmd.Flags().GetString("runtime-mode")
	renderOutputFile, _ := cmd.Flags().GetString("render-output-file")
	scriptFile, _ := cmd.Flags().GetString("script")
	scriptLines, err := loadChatScriptLines(scriptFile, noInteractive)
	if err != nil {
		return nil, err
	}
	transcriptFile, _ := cmd.Flags().GetString("transcript-file")

	outputFormat, err := resolveChatOutputFormat(noInteractive, outputFlag, jsonOutput)
	if err != nil {
		return nil, err
	}
	runtimeMode, runtimeServerURL, err := resolveAICLIRuntimeExecution(cfg, runtimeServerFlag, runtimeModeFlag, cmd.Flags().Changed("runtime-server"), cmd.Flags().Changed("runtime-mode"))
	if err != nil {
		return nil, err
	}
	permissionMode, err := resolveChatPermissionModeFlags(
		permissionModeFlag, cmd.Flags().Changed("permission-mode"), yoloFlag, acceptEditsFlag, planModeFlag)
	if err != nil {
		return nil, err
	}
	approvalReuseMode, err := parseChatApprovalReuseMode(approvalReuseFlag)
	if err != nil {
		return nil, err
	}

	sessionFilter := ChatSessionListFilter{
		State:    runtimechat.SessionState(strings.ToLower(strings.TrimSpace(sessionStateFlag))),
		Provider: strings.TrimSpace(sessionProviderFilterFlag),
		Model:    strings.TrimSpace(sessionModelFilterFlag),
		Query:    strings.TrimSpace(sessionQueryFlag),
		Limit:    sessionLimitFlag,
	}
	if sessionCurrentDirOnly {
		workspace := strings.TrimSpace(resolveLocalWorkspacePath(loadRuntimeToolConfig(cfg, nil), nil))
		if workspace == "" {
			currentDir, cwdErr := os.Getwd()
			if cwdErr != nil {
				return nil, fmt.Errorf("获取当前工作目录失败: %w", cwdErr)
			}
			workspace = currentDir
		}
		sessionFilter.Workspace = normalizeChatSessionWorkspace(workspace)
	}
	if sessionFilter.Protocol == "" && cmd.Flags().Changed("provider") && cfg != nil {
		if provider, ok := cfg.Providers.Items[strings.TrimSpace(providerFlag)]; ok {
			sessionFilter.defaultProviderProtocol(provider.GetProtocol())
		}
	}

	return &chatCommandOptions{
		ProfileFlag:            profileFlag,
		AgentFlag:              agentFlag,
		ProviderFlag:           providerFlag,
		ModelFlag:              modelFlag,
		StreamFlag:             streamFlag,
		StreamChanged:          cmd.Flags().Changed("stream"),
		FastFlag:               fastFlag,
		FastChanged:            fastChanged,
		Headless:               headlessFlag,
		NoInteractive:          noInteractive,
		CompatMode:             compatMode,
		InputMode:              inputMode,
		Debug:                  debugMode,
		Message:                message,
		ImagePaths:             imagePaths,
		LogDir:                 logDir,
		RequestTimeoutFlag:     requestTimeoutFlag,
		ReasoningEffortFlag:    reasoningEffortFlag,
		ReasoningEffortChanged: cmd.Flags().Changed("reasoning-effort"),
		BudgetTokens:           turnBudgetTokens,
		DisableTools:           disableTools,
		HTTPDebug:              httpDebug,
		FailFast:               failFast,
		CLISkillDirs:           cliSkillDirs,
		CLISkillsTopK:          cliSkillsTopK,
		CLISkillsMode:          cliSkillsMode,
		CLISkillsDebug:         cliSkillsDebug,
		NoSkills:               cliNoSkills,
		PermissionMode:         permissionMode,
		PermissionModeChanged:  cmd.Flags().Changed("permission-mode") || yoloFlag,
		CLIAllowTools:          append([]string(nil), cliAllowTools...),
		CLIDenyTools:           append([]string(nil), cliDenyTools...),
		RemoteFlag:             strings.TrimSpace(remoteFlag),
		RemoteToken:            remoteToken,
		AllowedDirs:            allowedDirs,
		TrustGrant:             trustGrant,
		ApprovalReuseMode:      approvalReuseMode,
		JSONOutput:             jsonOutput,
		OutputFlag:             outputFlag,
		JSONEnvelope:           useJSONEnvelope(cmd),
		SessionIDFlag:          sessionIDFlag,
		ResumeFlag:             resumeFlag,
		FullHistoryFlag:        fullHistoryFlag,
		ListSessionsFlag:       listSessionsFlag,
		SessionDirFlag:         sessionDirFlag,
		SessionUserFlag:        sessionUserFlag,
		SessionTitleFlag:       sessionTitleFlag,
		SessionStateFlag:       sessionStateFlag,
		SessionProviderFilter:  sessionProviderFilterFlag,
		SessionModelFilter:     sessionModelFilterFlag,
		SessionCurrentDirOnly:  sessionCurrentDirOnly,
		SessionQueryFlag:       sessionQueryFlag,
		SessionLimitFlag:       sessionLimitFlag,
		RuntimeServerFlag:      runtimeServerFlag,
		RuntimeModeFlag:        runtimeModeFlag,
		RuntimeMode:            runtimeMode,
		RuntimeServerURL:       runtimeServerURL,
		RenderOutputFile:       renderOutputFile,
		ScriptFile:             strings.TrimSpace(scriptFile),
		ScriptLines:            scriptLines,
		TranscriptFile:         strings.TrimSpace(transcriptFile),
		ProviderChanged:        cmd.Flags().Changed("provider"),
		ModelChanged:           cmd.Flags().Changed("model"),
		OutputFormat:           outputFormat,
		InputReader:            newTrackedStdinReader(),
		SessionFilter:          sessionFilter,
		SessionFeaturesRequested: listSessionsFlag || resumeFlag || strings.TrimSpace(sessionIDFlag) != "" || strings.TrimSpace(sessionDirFlag) != "" || strings.TrimSpace(sessionUserFlag) != "" ||
			sessionFilter.State != "" || sessionFilter.Provider != "" || sessionFilter.Model != "" || sessionWorkspaceFilterExplicit || sessionFilter.Query != "",
	}, nil
}

func resolveChatProviderName(cfg *config.Config, opts *chatCommandOptions, loadedRuntimeSession *runtimechat.Session) string {
	providerName, _ := resolveChatProviderChoice(cfg, opts, loadedRuntimeSession)
	return providerName
}

func resolveChatModelName(provider config.Provider, opts *chatCommandOptions, loadedRuntimeSession *runtimechat.Session) string {
	if opts == nil {
		return provider.DefaultModel
	}

	modelName := opts.ModelFlag
	if !opts.ModelChanged && loadedRuntimeSession != nil {
		if storedModel := runtimeSessionContextString(loadedRuntimeSession, chatRuntimeContextModel); storedModel != "" {
			modelName = storedModel
		}
	}
	if modelName == "" && !opts.NoInteractive && !opts.Headless {
		modelName = selectModelWithReader(provider, chatOptionInputReader(opts))
	}
	if modelName == "" {
		modelName = provider.DefaultModel
	}
	return modelName
}

func resolveChatStreamMode(opts *chatCommandOptions, loadedRuntimeSession *runtimechat.Session) bool {
	stream, _ := resolveChatStreamChoice(nil, opts, loadedRuntimeSession)
	return stream
}

// resolveChatFastModeChoice restores Fast mode preference.
// Priority: --fast flag > session metadata > workspace chat-prefs (D5) >
// config aicli.chat.fast_mode > default false.
// Fast is only effective for protocol=codex; callers gate request/status on protocol.
func resolveChatFastModeChoice(cfg *config.Config, opts *chatCommandOptions, loadedRuntimeSession *runtimechat.Session) bool {
	if opts != nil && opts.FastChanged {
		return opts.FastFlag
	}
	if loadedRuntimeSession != nil {
		if stored, ok := runtimeSessionContextBool(loadedRuntimeSession, chatRuntimeContextFastMode); ok {
			return stored
		}
	}
	// Workspace-scoped preference (D5): /fast persists here, so it must be
	// restored here too or the write side is dead.
	if saved := resolveWorkspaceChatPreferences(opts, loadedRuntimeSession).FastMode; saved != nil {
		return *saved
	}
	if cfg != nil && cfg.AICLI != nil && cfg.AICLI.Chat != nil && cfg.AICLI.Chat.FastMode != nil {
		return *cfg.AICLI.Chat.FastMode
	}
	return false
}

func resolveChatStreamChoice(cfg *config.Config, opts *chatCommandOptions, loadedRuntimeSession *runtimechat.Session) (bool, chatPreferenceSource) {
	if opts == nil {
		return false, chatPreferenceSourceDefault
	}

	if opts.StreamChanged {
		return opts.StreamFlag, chatPreferenceSourceFlag
	}

	if loadedRuntimeSession != nil {
		if storedStream, ok := runtimeSessionContextBool(loadedRuntimeSession, chatRuntimeContextStream); ok {
			return storedStream, chatPreferenceSourceSession
		}
	}

	// Workspace-scoped preference (D5): a saved stream choice stops the
	// interactive mode prompt from re-firing in this working directory.
	if saved := resolveWorkspaceChatPreferences(opts, loadedRuntimeSession).Stream; saved != nil {
		return *saved, chatPreferenceSourceWorkspace
	}

	if cfg != nil && cfg.AICLI != nil && cfg.AICLI.Chat != nil && cfg.AICLI.Chat.Stream != nil {
		return *cfg.AICLI.Chat.Stream, chatPreferenceSourceConfig
	}

	if loadedRuntimeSession == nil && !opts.NoInteractive && !opts.Headless {
		return selectStreamModeWithReader(chatOptionInputReader(opts)), chatPreferenceSourceInteractive
	}

	return opts.StreamFlag, chatPreferenceSourceDefault
}
