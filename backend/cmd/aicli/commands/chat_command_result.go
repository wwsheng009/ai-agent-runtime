package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/render"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimegoal "github.com/wwsheng009/ai-agent-runtime/internal/goal"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// CommandAction describes the lifecycle action requested by a structured chat
// command. The zero value keeps the current chat running.
type CommandAction uint8

const (
	CommandContinue CommandAction = iota
	CommandQuit
)

// RenderBlock is one structured output fragment produced by a chat command.
// A CommandResult may contain several fragments, but the command adapter merges
// them into one retained command cell before touching the terminal.
type RenderBlock struct {
	Document render.Document
}

func chatNewSessionResult(session *ChatSession) CommandResult {
	// 协调器信息流只提交单行确认；plain/JSON 投影保留 meta 块。
	return CommandResult{
		Blocks: []RenderBlock{{Document: buildChatNewSessionDocument(session, chatCommandDocumentOwnedByCoordinator(session))}},
		Action: CommandContinue,
	}
}

// ResumePickerRequest is the immutable query carried by the typed /resume
// picker effect. It deliberately captures the parsed filter before dispatch:
// the alternate-screen interaction must not borrow mutable session filter state
// while it owns a ScreenLease.
type ResumePickerRequest struct {
	Filter ChatSessionListFilter
	// FullHistory 是 /resume --full：选中会话后按 canonical 全量转录回放；
	// false 时走默认的 compact 后视图口径（带 compact 检查点的会话只回放
	// compact 之后的上下文）。
	FullHistory bool
}

// BacktrackPickerRequest marks the destructive user-turn selection effect.
// It intentionally carries no mutable transcript data: turns are loaded after
// dispatch, and the eventual mutation is derived from the selected stable
// MessageID only after alternate-screen ownership has been released.
type BacktrackPickerRequest struct{}

// BacktrackApplyRequest is the immutable direct-mutation effect for
// `/backtrack <index> --apply|--submit`. The request is parsed before command
// dispatch and executed only after the unified command gate has claimed the
// command, so the legacy handler cannot regain ownership of the terminal.
// The domain mutation itself is followed by canonical Scene replacement and a
// single retained result cell in applyUnifiedBacktrackRequest.
type BacktrackApplyRequest struct {
	Request runtimechat.BacktrackRequest
}

// ModelPickerRequest is the immutable query carried by the typed /model
// picker effect. It captures the already-parsed explicit provider/model before
// dispatch: the alternate-screen interaction must not borrow mutable session
// state while it owns a ScreenLease. Empty Provider/Model mean the picker must
// ask for that stage; NeedReasoning requests the reasoning-effort stage when
// the interactive mutation did not pin a value and the model card supports it.
type ModelPickerRequest struct {
	Provider      string
	Model         string
	NeedReasoning bool
	// ProviderPicker requests the leading provider selection stage. The typed
	// /provider command sets it so the picker runs provider→model→reasoning;
	// the typed /model command leaves it false so the model stage lists the
	// current provider's catalog. A pinned Provider always skips the stage.
	ProviderPicker bool
}

// ThemePickerRequest marks the live-preview theme selection effect. It carries
// no mutable state: the picker snapshots the current theme axes and only its
// confirmed result becomes a unified apply + result cell after lease release.
type ThemePickerRequest struct{}

// SkillPickerRequest marks the skill selection effect. It carries no mutable
// state: the picker lists the function catalog after dispatch, and the
// confirmed skill becomes a composer draft (via RestoreComposerDraft) only
// after alternate-screen ownership has been released.
type SkillPickerRequest struct{}

// ExportPickerRequest marks the export session/format selection effect. It
// carries no mutable state: the picker lists candidate sessions after dispatch,
// and the export runs only after alternate-screen ownership is released.
type ExportPickerRequest struct{}

// MCPPickerRequest marks the MCP server/action selection effect. It carries no
// mutable state: the picker re-reads the layered MCP catalog after dispatch and
// the confirmed action (status / enable / disable / remove / reload) is applied
// through the existing /mcp text path only after alternate-screen ownership has
// been released.
type MCPPickerRequest struct{}

// UsageScreenRequest is the immutable query carried by the typed /usage
// alternate-screen effect. It captures the parsed subcommand before dispatch:
// Mode selects the cache views (overview / requests / trace) or the batch 1.3
// aggregation views (tools / subagents / errors). Limit bounds the row count of
// the requests/tools/subagents views, TraceID carries the message id for trace
// mode, FailedOnly restricts subagent mode to failures, and Top bounds the
// errors view. The viewer builds its snapshot from the cache analytics source
// and the usage analytics query layer only while it owns a ScreenLease, and
// commits no Scene cell in the main message stream.
type UsageScreenRequest struct {
	Mode       string
	Limit      int
	TraceID    string
	FailedOnly bool
	Top        int
}

// CommandResult is the renderer-neutral result of a local chat command.
type CommandResult struct {
	Blocks []RenderBlock
	Action CommandAction
	// SteeredUserInputs are already accepted by the actor. Echo them as
	// separate user cells, never as another send or a history mutation.
	SteeredUserInputs []string
	// ReplayHistory requests a transcript replay after the command cell is
	// committed. Only /load-style commands with a load side effect set it: the
	// confirmation document stays the atomic command cell, while the replayed
	// history is appended through the replay renderer as its own cells.
	// Plain/JSON/noninteractive projections ignore the flag; the replay
	// renderer falls back to plain output on its own.
	ReplayHistory bool
	// Screen requests one unified alternate-screen interaction (framework
	// §4.1: ScreenDocument / ScreenList / ScreenStages). 批次 5（D-E）起它是
	// CommandResult 上唯一的副屏效应字段：命令生产点直接返回 Spec（或经
	// dispatchChatScreenEffects 派发），框架是唯一获取/释放租约的地方；
	// picker 的选中结果经 Spec.AfterClose 在 close 序列完成后应用（I3）。
	// Nil means the result has no screen effect.
	Screen *chatScreenSpec
	// ApplyBacktrack requests the direct destructive transaction. It has no
	// document payload: the mutation must rebuild canonical history before its
	// result cell is committed, and submit/draft effects run only afterwards.
	ApplyBacktrack *BacktrackApplyRequest
	// SendObjective requests a chat send of the given objective after the
	// command cell is committed. Only /goal-set-style commands set it: the
	// confirmation document stays the atomic command cell, while the objective
	// request streams through the normal send pipeline as its own turn.
	// Plain/JSON/noninteractive projections ignore the flag; dispatch performs
	// the send for every projection that entered the structured path (JSON
	// mode still uses the legacy handler).
	SendObjective string
	// SendMessageAfterCommit requests a chat send of the given message after
	// the command cell is committed. Commands that share a captured execution
	// result with the AI (/shell, /cmd) and the plan revision round
	// (/plan request_changes, §4.4) set it: the result document stays the atomic
	// command cell, while the message streams through the normal send pipeline
	// as its own turn. Plain/JSON/noninteractive projections ignore the flag;
	// dispatch performs the send for every projection that entered the
	// structured path.
	SendMessageAfterCommit string
	// SendSkillTurn requests a post-commit chat turn for `/skill <name> <args>`.
	// The default /skill path no longer executes the skill directly: it registers
	// a one-shot per-turn pin (ProgramGuide system message + skill function and
	// declared programs overlaid onto the turn function surface) and streams the
	// command text through the normal send pipeline as its own turn, letting the
	// model choose which programs to call. `/skill --direct` keeps the legacy
	// executeDirectFunction result instead. Plain/JSON/non-interactive
	// projections never reach this field.
	SendSkillTurn *SendSkillTurnRequest
	// RestoreComposerDraft restores a failed-turn prompt after the command cell
	// is committed. This is a typed post-commit UI effect, not terminal output:
	// the actor remains the only composer renderer and refuses to overwrite a
	// draft that appeared while the command result was being committed.
	RestoreComposerDraft string
}

// SendSkillTurnRequest 描述一个 `/skill` 回合化请求：VisiblePrompt 作为普通用户
// 消息提交（同时是模型看到的请求文本，含 `/skill <name>` 调用标记），SkillName
// 用于定位 ProgramGuide 与程序清单，Prompt 保存名称之后的原始参数文本。pin 只对
// 这一次提交生效，回合结束不残留。
type SendSkillTurnRequest struct {
	// SkillName 是已解析到函数目录的 skill 函数名（`skill__<name>`）。
	SkillName string
	// Prompt 是命令名之后的原始参数文本（不含 /skill 与名称）。
	Prompt string
	// VisiblePrompt 是提交到会话与界面的完整命令文本：`/skill <name> <args>`。
	VisiblePrompt string
}

// Document merges all command fragments without rendering them. This is the
// atomic command-to-retained adapter boundary: one result becomes one cell.
func (r CommandResult) Document() render.Document {
	var doc render.Document
	for _, block := range r.Blocks {
		doc.Blocks = append(doc.Blocks, block.Document.Blocks...)
	}
	return doc
}

// tryExecuteStructuredChatCommand recognizes commands that have completed the
// structured-output migration. A matched command must never fall through to its
// legacy stdout handler.
func tryExecuteStructuredChatCommand(session *ChatSession, command string) (CommandResult, bool, error) {
	cmdLower := strings.ToLower(strings.TrimSpace(command))
	if chatSessionUsesRuntimeServer(session) {
		if notice, blocked := chatRuntimeServerUnsupportedCommand(cmdLower); blocked {
			return commandErrorResult(errors.New(notice)), true, nil
		}
		if result, handled := tryExecuteRuntimeServerControlCommand(session, command); handled {
			return result, true, nil
		}
	}
	// /gateway is claimed unconditionally: it has no legacy handler and must be
	// recognized in every output mode (docs/gateway/12-connection-control.md).
	if commandMatches(cmdLower, "/gateway") {
		result, handled := executeStructuredGatewayCommand(session, command)
		if handled {
			return result, true, nil
		}
	}
	// /provider and /model are fully migrated: status is a finite read-only
	// report, bare /provider opens the typed provider→model→reasoning picker,
	// bare /model opens the model-only picker, and explicit mutations apply
	// through the unified command cell. They must be recognized before the
	// broad legacy fence so no variant can revive the terminal writer.
	if commandMatches(cmdLower, "/provider") && unifiedDirectInteractiveOutput(session) {
		if result, handled := executeStructuredProviderCommand(session, command); handled {
			return result, true, nil
		}
	}
	if commandMatches(cmdLower, "/model") && unifiedDirectInteractiveOutput(session) {
		if result, handled := executeStructuredModelCommand(session, command); handled {
			return result, true, nil
		}
	}
	// /theme is fully migrated: read-only queries stay finite documents, select
	// opens the typed live-preview picker, and explicit set variants apply
	// through the unified command cell. It must be recognized before the broad
	// /theme legacy fence so no variant can revive the terminal writer.
	if commandMatches(cmdLower, "/theme") && unifiedDirectInteractiveOutput(session) {
		if result, handled := executeStructuredThemeCommand(session, command); handled {
			return result, true, nil
		}
	}
	// /skills is fully migrated: explicit list queries stay finite documents,
	// bare /skills and /skills select open the typed picker (whose confirmed
	// selection becomes a composer draft), and /skill <name> <prompt> executes
	// through the unified command cell. Both must be recognized before the broad
	// legacy fence so no variant can revive the terminal writer.
	if commandMatches(cmdLower, "/skills") && unifiedDirectInteractiveOutput(session) {
		if result, handled := executeStructuredSkillsMenuCommand(session, command); handled {
			return result, true, nil
		}
	}
	if commandMatches(cmdLower, "/skill") && unifiedDirectInteractiveOutput(session) {
		if result, handled := executeStructuredSkillCommand(session, command); handled {
			return result, true, nil
		}
	}
	// /call is fully migrated: direct function invocation resolves, authorizes
	// and executes through the unified command cell. It must be recognized
	// before the broad legacy fence so no variant can revive the terminal
	// writer (same contract as /skill).
	if commandMatches(cmdLower, "/call") && unifiedDirectInteractiveOutput(session) {
		if result, handled := executeStructuredDirectFunctionCommand(session, command); handled {
			return result, true, nil
		}
	}
	// /export is fully migrated: explicit targets/formats apply through the
	// unified command cell, and bare /export opens the typed session/format
	// picker. It must be recognized before the broad /export legacy fence so no
	// variant can revive the terminal writer.
	if commandMatches(cmdLower, "/export") && unifiedDirectInteractiveOutput(session) {
		if result, handled := executeStructuredExportCommand(session, command); handled {
			return result, true, nil
		}
	}
	// /login is fully migrated: the prompter already routes through the unified
	// composer, and the result is rendered as one unified command cell. It must
	// be recognized before the broad /login legacy fence so no variant can
	// revive the terminal writer.
	if commandMatches(cmdLower, "/login") && unifiedDirectInteractiveOutput(session) {
		if result, handled := executeStructuredLoginCommand(session, command); handled {
			return result, true, nil
		}
	}
	// The backtrack picker and apply path are effects, but list/audit/preview
	// requests are finite read-only reports, and bare /backtrack degrades to
	// the turn list when the picker is unavailable. Claim those here; /rewind
	// keeps its legacy alias semantics (numeric/empty/list) and its remaining
	// checkpoint-id namespace degrades to one typed message.
	if (commandMatches(cmdLower, "/backtrack") || commandMatches(cmdLower, "/rewind")) && unifiedDirectInteractiveOutput(session) {
		if result, handled := executeStructuredBacktrackQueryCommand(session, command); handled {
			return result, true, nil
		}
	}
	// A direct /resume target has no picker interaction: it can restore the
	// canonical session, commit one semantic confirmation cell, then replay
	// history through the existing CommandResult post-commit boundary. Bare
	// /resume and its workspace-filtered form are typed picker effects; direct
	// target restore remains a finite CommandResult + history replay.
	if commandMatches(cmdLower, "/resume") && unifiedDirectInteractiveOutput(session) {
		if result, handled := executeStructuredResumeCommand(session, command); handled {
			return result, true, nil
		}
	}
	// /clear, /yolo and /image are finite single-shot commands whose unified
	// variants submit one confirmation (when needed) plus one mutation/result
	// cell. They must be claimed before the compatibility fence and the broad
	// legacy gate so no variant can revive the terminal writer.
	if (commandMatches(cmdLower, "/clear") || commandMatches(cmdLower, "/cls")) && unifiedDirectInteractiveOutput(session) {
		return executeStructuredClearCommand(session, command), true, nil
	}
	if commandMatches(cmdLower, "/yolo") && unifiedDirectInteractiveOutput(session) {
		return executeStructuredYoloCommand(session, command), true, nil
	}
	if commandMatches(cmdLower, "/image") && unifiedDirectInteractiveOutput(session) {
		return executeStructuredImageCommand(session, command), true, nil
	}
	// /exit、/quit、/q 是有限单发命令：一个 farewell 单元格 + CommandQuit 动作，
	// Phase B 统一返回退出请求（忙时由 chatBusyCommandUnsafeEffect 拦截为 quit）。
	if (commandMatches(cmdLower, "/exit") || commandMatches(cmdLower, "/quit") || commandMatches(cmdLower, "/q")) && unifiedDirectInteractiveOutput(session) {
		return executeStructuredExitCommand(), true, nil
	}
	// The unified interactive session has no legacy terminal writer. Commands
	// whose old implementation still owns a raw prompt, a fullscreen picker, or
	// Direct terminal output must be claimed here before dispatch clears the prompt or
	// reaches handleCommand. Plain, JSON and --no-interactive projections keep
	// their established command implementations until those commands receive a
	// native semantic interaction model.
	if commandMatches(cmdLower, "/trust") && unifiedDirectInteractiveOutput(session) {
		return executeStructuredTrustCommand(session, command), true, nil
	}
	if commandMatches(cmdLower, "/add-dir") && unifiedDirectInteractiveOutput(session) {
		return executeStructuredAddDirCommand(session, command), true, nil
	}
	if commandMatches(cmdLower, "/agents") && unifiedDirectInteractiveOutput(session) {
		return executeStructuredAgentsCommand(session, command), true, nil
	}
	if commandMatches(cmdLower, "/bots") && unifiedDirectInteractiveOutput(session) {
		return executeStructuredBotsCommand(session, command), true, nil
	}
	if commandMatches(cmdLower, "/agent") && unifiedDirectInteractiveOutput(session) {
		return executeStructuredAgentTranscriptCommand(session, command), true, nil
	}
	if commandMatches(cmdLower, "/compact") && unifiedDirectInteractiveOutput(session) {
		return executeStructuredCompactCommand(session, command), true, nil
	}
	if commandMatches(cmdLower, "/retry") && unifiedDirectInteractiveOutput(session) {
		return executeStructuredRetryCommand(session, command), true, nil
	}
	// /stop（2026-10-18 入口审计 R3）：可键入的回合中断，与 Esc 共用唯一决策点；
	// 任何输出模式都认领，忙时由 runtimeCommandHost 的 inline 通道立即执行。
	if commandMatches(cmdLower, "/stop") {
		return executeStructuredStopCommand(session), true, nil
	}
	// /hotkeys（批次 3）：键位表是典型分页器内容，统一出口迁入只读副屏；
	// reload 保留主屏回执（短确认）并在其后打开同一副屏。plain 会话仍走
	// 同一构建函数的行内文档（与 /help 同策略）；JSON 出口保留在
	// handleCommand → handleHotkeysCommand。
	if commandMatches(cmdLower, "/hotkeys") {
		return executeStructuredHotkeysCommand(session, command), true, nil
	}
	if commandMatches(cmdLower, "/keytest") {
		return executeStructuredKeytestCommand(session, command), true, nil
	}
	// /shell and /cmd are fully migrated: the command runs captured and the
	// result is rendered as one unified command cell, then the output is
	// shared with the AI through the post-commit send effect. They must be
	// recognized before the gate so no variant can revive the legacy terminal
	// writer or the fail-closed unified guard.
	if (commandMatches(cmdLower, "/shell") || commandMatches(cmdLower, "/cmd")) && unifiedDirectInteractiveOutput(session) {
		return executeStructuredShellCommand(session, command), true, nil
	}
	// 会话级 Agent 路由管理（方案 §5.2）：/routing 是新增命名空间，没有 legacy
	// 实现，因此在宽围栏之前无条件接管。show/doctor 是只读行内文本，写入类
	// 子命令只改会话层覆盖（下一 turn 生效），忙时由队列策略拒绝（§5.4）。
	if commandMatches(cmdLower, "/routing") {
		result, handled := tryExecuteStructuredRoutingCommand(session, command)
		return result, handled, nil
	}
	// 会话 profile 热切换（设计 §17.1/§17.2，Batch 11a）：/profile 同为新增
	// 命名空间，没有 legacy 实现，因此在宽围栏之前无条件接管。只读子命令
	// （status/list/show/diff）零副作用；use/reload/off/save 走唯一执行核心
	// （applyRuntimeProfileSwitch / applyRuntimeProfileDetach，D21）。
	if commandMatches(cmdLower, "/profile") {
		result, handled := tryExecuteStructuredProfileCommand(session, command)
		return result, handled, nil
	}
	if !commandMatches(cmdLower, "/debug") && !commandMatches(cmdLower, "/status") && !commandMatches(cmdLower, "/usage") && !commandMatches(cmdLower, "/load") &&
		!commandMatches(cmdLower, "/account") && !commandMatches(cmdLower, "/accounts") &&
		!commandMatches(cmdLower, "/goal") && !commandMatches(cmdLower, "/memory") && !commandMatches(cmdLower, "/stream") &&
		cmdLower != "/s" && cmdLower != "/n" && cmdLower != "/normal" && !commandMatches(cmdLower, "/fast") && !commandMatches(cmdLower, "/reasoning") &&
		!commandMatches(cmdLower, "/reasoning_effort") && !commandMatches(cmdLower, "/reasoning-effort") &&
		!commandMatches(cmdLower, "/title") && !commandMatches(cmdLower, "/rename") && !commandMatches(cmdLower, "/function") &&
		!commandMatches(cmdLower, "/describe") && !commandMatches(cmdLower, "/functions") && !commandMatches(cmdLower, "/catalog") &&
		!commandMatches(cmdLower, "/sessions") && !commandMatches(cmdLower, "/help") && !commandMatches(cmdLower, "/?") &&
		!commandMatches(cmdLower, "/new") && cmdLower != "/session" && !commandMatches(cmdLower, "/history") && !commandMatches(cmdLower, "/h") &&
		!commandMatches(cmdLower, "/queue") && !commandMatches(cmdLower, chatTodosCommandName) &&
		!commandMatches(cmdLower, chatScheduleCommandName) && !commandMatches(cmdLower, "/attach") &&
		!commandMatches(cmdLower, "/permission-mode") && !commandMatches(cmdLower, "/mode") && !permissionModeColonShorthand(cmdLower) &&
		!commandMatches(cmdLower, "/approval-reuse") && !commandMatches(cmdLower, "/grants") &&
		!commandMatches(cmdLower, "/plan") && !commandMatches(cmdLower, "/plans") &&
		!commandMatches(cmdLower, "/timeline") && !commandMatches(cmdLower, "/collab") &&
		!commandMatches(cmdLower, "/mcp") && !commandMatches(cmdLower, "/web") && !commandMatches(cmdLower, "/routing") &&
		!commandMatches(cmdLower, "/lsp") && !commandMatches(cmdLower, "/profile") && !commandMatches(cmdLower, "/tools") {
		return CommandResult{}, false, nil
	}

	// Pure slash-command documents are deliberately recognized before the
	// legacy handler calls beginDirectInteractiveOutput. This keeps finite
	// output on the semantic command-cell path and prevents legacy terminal-write
	// helpers (session rows in particular) from reaching a unified terminal.
	if commandMatches(cmdLower, "/help") || commandMatches(cmdLower, "/?") {
		// 统一会话对 /help 全变体（含带参形式）直接渲染帮助文档；plain/JSON
		// 保留带参形式回落 legacy 的既有行为。
		if strings.TrimSpace(extractCommandArgument(command)) != "" && !unifiedDirectInteractiveOutput(session) {
			return CommandResult{}, false, nil
		}
		if unifiedDirectInteractiveOutput(session) {
			return chatScreenDocResult(chatScreenHelpSpec()), true, nil
		}
		return CommandResult{
			Blocks: []RenderBlock{{Document: buildChatSlashHelpDocument()}},
			Action: CommandContinue,
		}, true, nil
	}

	if commandMatches(cmdLower, "/queue") {
		return executeStructuredQueueCommand(session, command), true, nil
	}

	// /todos（v1.3.1）：只读任务列表查看，数据面复用 web 任务列表面板的
	// transcript 回放通道（web_todo_snapshot.go）。运行时交互注册声明见
	// chat_todos_command.go 顶部注释（业务域 C12 / screen|inline / read）。
	if commandMatches(cmdLower, chatTodosCommandName) {
		return executeStructuredTodosCommand(session, command), true, nil
	}

	// /schedule（P4）：自动化任务只读目录，数据面 = in-process schedule store
	// （与 schedule_* 工具、frontend 面板、micro web 任务页签同源）。运行时
	// 交互注册声明见 chat_schedule_command.go 顶部注释（业务域 C12 / inline / read）。
	if commandMatches(cmdLower, chatScheduleCommandName) {
		return executeStructuredScheduleCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/attach") {
		return executeStructuredAttachmentCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/permission-mode") || commandMatches(cmdLower, "/mode") || permissionModeColonShorthand(cmdLower) {
		return executeStructuredPermissionModeCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/approval-reuse") {
		return executeStructuredApprovalReuseCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/grants") {
		return executeStructuredGrantsCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/plans") {
		return executeStructuredPlansCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/plan") {
		return executeStructuredPlanCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/timeline") {
		return executeStructuredTimelineCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/collab") {
		return executeStructuredCollabCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/mcp") {
		return executeStructuredMCPCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/lsp") {
		return executeStructuredLSPCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/web") {
		return executeStructuredWebCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/function") || commandMatches(cmdLower, "/describe") {
		name, jsonOutput := extractCommandArgumentOptions(command)
		if name == "" {
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatPlainTextCommandDocument("错误: 需要指定 function 名称\n用法: /function <name> [--json] 或 /describe <name> [--json]")}},
				Action: CommandContinue,
			}, true, nil
		}
		return CommandResult{
			Blocks: []RenderBlock{{Document: buildChatFunctionDescriptorDocument(session, name, jsonOutput)}},
			Action: CommandContinue,
		}, true, nil
	}

	if commandMatches(cmdLower, "/functions") || commandMatches(cmdLower, "/catalog") {
		prompt, jsonOutput := extractCommandArgumentOptions(command)
		// bare /functions（无 prompt）与 /functions --json 同源：列出当前
		// catalog（builtin + skill）；只有显式给出 prompt 才做暴露预览。
		if prompt == "" {
			if unifiedDirectInteractiveOutput(session) {
				return chatScreenDocResult(chatScreenFunctionsSpec("函数目录", buildChatFunctionCatalogDocument(session, jsonOutput))), true, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatFunctionCatalogDocument(session, jsonOutput)}},
				Action: CommandContinue,
			}, true, nil
		}
		if unifiedDirectInteractiveOutput(session) {
			return chatScreenDocResult(chatScreenFunctionsSpec("函数暴露预览", buildChatFunctionExposureDocument(session, prompt, jsonOutput))), true, nil
		}
		return CommandResult{
			Blocks: []RenderBlock{{Document: buildChatFunctionExposureDocument(session, prompt, jsonOutput)}},
			Action: CommandContinue,
		}, true, nil
	}

	if commandMatches(cmdLower, "/sessions") {
		if session == nil {
			return CommandResult{}, true, fmt.Errorf("会话管理未启用")
		}
		filter := session.SessionFilter
		filter.Query = strings.TrimSpace(extractCommandArgument(command))
		doc, err := buildChatSessionSummariesDocument(session.SessionManager, session.SessionUserID, currentRuntimeSessionID(session), filter)
		if err != nil {
			return CommandResult{}, true, err
		}
		if unifiedDirectInteractiveOutput(session) {
			return chatScreenDocResult(chatScreenSessionsSpec(doc)), true, nil
		}
		return CommandResult{
			Blocks: []RenderBlock{{Document: doc}},
			Action: CommandContinue,
		}, true, nil
	}

	if cmdLower == "/session" {
		return CommandResult{
			Blocks: []RenderBlock{{Document: buildChatCurrentSessionDocument(session)}},
			Action: CommandContinue,
		}, true, nil
	}

	if commandMatches(cmdLower, "/new") {
		if strings.TrimSpace(extractCommandArgument(command)) != "" {
			if unifiedDirectInteractiveOutput(session) {
				return commandTextResult("错误: /new 不接受参数\n用法: /new"), true, nil
			}
			return CommandResult{}, false, nil
		}
		if session == nil {
			return CommandResult{}, true, fmt.Errorf("会话管理未启用")
		}
		if session.newSharedChat != nil {
			// Exit only the legacy host's input loop. The successor prints
			// the confirmation once its new ID and paths are available.
			if err := session.newSharedChat(); err != nil {
				return CommandResult{}, true, err
			}
			return CommandResult{Action: CommandQuit}, true, nil
		}
		if err := createNewRuntimeConversation(session, ""); err != nil {
			return CommandResult{}, true, err
		}
		return chatNewSessionResult(session), true, nil
	}

	if commandMatches(cmdLower, "/history") || commandMatches(cmdLower, "/h") {
		if strings.TrimSpace(extractCommandArgument(command)) != "" {
			if unifiedDirectInteractiveOutput(session) {
				return commandTextResult("错误: /history 不接受参数\n用法: /history"), true, nil
			}
			return CommandResult{}, false, nil
		}
		// A unified session already owns one canonical Scene transcript. Replaying
		// those same cells into the primary viewport would either duplicate them
		// or be a no-op after idempotent reconcile. Seed any just-restored history
		// and open the semantic pager instead, so /history is an actual history
		// reader rather than a one-time startup side effect.
		if unifiedDirectInteractiveOutput(session) && hasVisibleChatHistory(session) {
			printFullVisibleChatHistory(session, "")
			return CommandResult{Action: CommandContinue, Screen: chatScreenSpecRef(chatScreenTranscriptSpec("command"))}, true, nil
		}
		// Plain/noninteractive projections retain the established replay behavior.
		// Claim it here so the unified command gate never sends /history to a
		// legacy handler merely to show its empty-state message.
		if printFullVisibleChatHistory(session, "对话历史") != 0 {
			return CommandResult{}, true, nil
		}
		return CommandResult{
			Blocks: []RenderBlock{{Document: render.SingleLineDoc(render.TextSpan("当前会话暂无历史消息"))}},
			Action: CommandContinue,
		}, true, nil
	}

	if commandMatches(cmdLower, "/status") {
		// /status accepts no arguments. 统一会话提交 typed 拒绝；plain 保留
		// legacy 报错路径（错误消息在所有模式可见）。
		if strings.TrimSpace(extractCommandArgument(command)) != "" {
			if unifiedDirectInteractiveOutput(session) {
				return commandTextResult("错误: /status 不接受参数\n用法: /status"), true, nil
			}
			return CommandResult{}, false, nil
		}
		if unifiedDirectInteractiveOutput(session) {
			return chatScreenDocResult(chatScreenStatusSpec(session)), true, nil
		}
		return CommandResult{
			Blocks: []RenderBlock{{Document: buildChatStatusDocument(session)}},
			Action: CommandContinue,
		}, true, nil
	}

	if commandMatches(cmdLower, "/usage") {
		// /usage is a finite read-only cache report: the §6.4 pure render
		// functions build one command cell, and argument/source degradation
		// errors stay inside the document so the unified command gate never
		// observes a fall-through.
		return executeStructuredUsageCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/tools") {
		// /tools（只读）：当前会话工具面目录 + 来源账本——与 web
		// /api/runtime/tools 同一 toolsurface 实现点（§14/§17 收官）。
		// unified TTY：Screen 副屏（chatToolsScreenSpec，能力不足由框架降级
		// 主屏内联文档）；plain/no-interactive：RenderBlock Document 单元格
		//（与 /status 的非 unified 分支同形）。
		body, ok := buildToolsScreenBody(session)
		if !ok {
			if unifiedDirectInteractiveOutput(session) {
				return commandTextResult("当前会话没有可枚举的工具面（未附着 runtime 或未冻结）"), true, nil
			}
			return CommandResult{}, false, nil
		}
		if unifiedDirectInteractiveOutput(session) {
			return chatScreenDocResult(chatToolsScreenSpec(body)), true, nil
		}
		return CommandResult{
			Blocks: []RenderBlock{{Document: textLinesDocument(strings.Split(body, "\n"))}},
			Action: CommandContinue,
		}, true, nil
	}

	if commandMatches(cmdLower, "/account") || commandMatches(cmdLower, "/accounts") {
		// /account (one provider) and /accounts (all providers) share the
		// account/balance implementation with `aicli balance` — the former also
		// owns show/detect — while each renders on its own alternate screen on a
		// unified TTY. Both stay inside a CommandResult: no branch may fall
		// through to the legacy terminal writer.
		return executeStructuredChatAccountCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/load") {
		// 成功路径结构化：加载副作用在此执行，确认文档为原子命令 cell；历史
		// 回放（逐消息 cell）由 dispatch 在提交确认 cell 后通过 ReplayHistory
		// 触发。参数/加载错误在统一会话提交 typed 单元格；plain 保留 legacy
		// 可见性路径。
		sessionID, fullHistory, parseErr := parseSessionTargetAndFullFlag(extractCommandArgument(command))
		if parseErr != nil {
			if unifiedDirectInteractiveOutput(session) {
				return commandTextResult(fmt.Sprintf("错误: %v\n用法: /load <session-id> [--full]", parseErr)), true, nil
			}
			return CommandResult{}, false, nil
		}
		sessionID = strings.TrimSpace(sessionID)
		if sessionID == "" || session == nil {
			if unifiedDirectInteractiveOutput(session) {
				return commandTextResult("错误: 需要指定会话 ID\n用法: /load <session-id> [--full]"), true, nil
			}
			return CommandResult{}, false, nil
		}
		if err := session.withResumeFullHistory(fullHistory, func() error {
			return loadRuntimeConversation(session, sessionID)
		}); err != nil {
			if unifiedDirectInteractiveOutput(session) {
				return commandErrorResult(err), true, nil
			}
			return CommandResult{}, false, nil
		}
		return CommandResult{
			// 协调器信息流只提交单行确认（标题/compact/计数），meta 块只在
			// plain/JSON 投影保留；与 /resume 的确认形状一致。
			Blocks:        []RenderBlock{{Document: buildChatLoadDocument(session, chatCommandDocumentOwnedByCoordinator(session))}},
			Action:        CommandContinue,
			ReplayHistory: hasVisibleChatHistory(session),
		}, true, nil
	}

	if commandMatches(cmdLower, "/title") || commandMatches(cmdLower, "/rename") {
		// A successful title mutation has no interactive prompt/modal behavior,
		// so it can commit its confirmation as one retained command cell.
		// 缺参与无会话错误在统一会话提交 typed 单元格；plain 保留 legacy 路径。
		title := strings.TrimSpace(extractCommandArgument(command))
		if title == "" {
			if unifiedDirectInteractiveOutput(session) {
				return commandTextResult("错误: 需要指定会话标题\n用法: /title <title> 或 /rename <title>"), true, nil
			}
			return CommandResult{}, false, nil
		}
		if session == nil || session.RuntimeSession == nil {
			if unifiedDirectInteractiveOutput(session) {
				return commandErrorResult(fmt.Errorf("当前没有活动会话")), true, nil
			}
			return CommandResult{}, false, nil
		}
		if err := updateChatSessionTitle(session, title); err != nil {
			return CommandResult{}, true, err
		}
		return CommandResult{
			Blocks: []RenderBlock{{Document: buildChatTitleUpdatedDocument()}},
			Action: CommandContinue,
		}, true, nil
	}

	if commandMatches(cmdLower, "/goal") {
		// 成功路径结构化：状态视图与 clear/pause/resume/complete/设置目标。
		// 失败路径同样在本分支收敛为 typed error（统一分派经
		// commandErrorResult 渲染 "错误: ..." 文档）：交互统一分派下 legacy
		// handler 已被门禁关闭，若退回 handled=false 只会得到通用"参数或状态
		// 形式不受支持"，实测丢失"goal 已完成；请使用 /goal clear…"等精确
		// 原因（2026-10-14 ConPTY 实测）。--json 变体保持 legacy（JSON 投影
		// 不在文档契约内）。设置目标成功后经 SendObjective 在确认 cell 提交后
		// 触发 AI 目标请求（与 ReplayHistory 同款 post-commit 声明）。
		if session == nil {
			return CommandResult{}, false, nil
		}
		arg := strings.TrimSpace(extractCommandArgument(command))
		switch strings.ToLower(arg) {
		case "", "status":
			goal, ok, err := currentSessionGoal(session)
			if err != nil {
				return CommandResult{}, true, err
			}
			var goalPtr *runtimegoal.SessionGoal
			if ok {
				goalPtr = goal
			}
			// G4 提示行由 goalStatusTrailingHints 单点产出（与 legacy 共用），
			// 防"一套入口有提示、另一套没有"的漂移。
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatGoalStatusDocument(goalPtr, goalStatusTrailingHints(session, goalPtr)...)}},
				Action: CommandContinue,
			}, true, nil
		case "clear":
			return executeStructuredGoalClear(session)
		case "pause", "resume", "complete":
			return executeStructuredGoalStatusChange(session, strings.ToLower(arg))
		}
		if fields := strings.Fields(arg); len(fields) > 0 && strings.EqualFold(fields[0], "budget") {
			rest := strings.TrimSpace(strings.TrimPrefix(arg, fields[0]))
			if _, jsonOutput := stripJSONOption(rest); jsonOutput {
				if unifiedDirectInteractiveOutput(session) {
					return commandTextResult("提示: /goal --json 仅在非交互/脚本投影可用"), true, nil
				}
				return CommandResult{}, false, nil
			}
			message, err := applyGoalBudgetCommand(session, rest)
			if err != nil {
				return CommandResult{}, true, err
			}
			goal, ok, err := currentSessionGoal(session)
			if err != nil {
				return CommandResult{}, true, err
			}
			if !ok || goal == nil {
				return CommandResult{}, true, fmt.Errorf("当前会话未设置 goal")
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatGoalMutationDocument(message, *goal)}},
				Action: CommandContinue,
			}, true, nil
		}
		objective, jsonOutput := stripJSONOption(arg)
		if jsonOutput {
			if unifiedDirectInteractiveOutput(session) {
				return commandTextResult("提示: /goal --json 仅在非交互/脚本投影可用"), true, nil
			}
			return CommandResult{}, false, nil
		}
		return executeStructuredGoalSet(session, objective)
	}

	if commandMatches(cmdLower, "/memory") {
		// 成功路径结构化：status/add/list/search 均为文档输出；参数用法错误、
		// store 打开/读写错误与未知动词保持 legacy（消息需在所有模式可见）。
		if session == nil {
			return CommandResult{}, false, nil
		}
		arg := strings.TrimSpace(extractCommandArgument(command))
		store, err := openChatMemoryCommandStore(session, arg)
		if err != nil {
			return CommandResult{}, false, nil
		}
		defer store.Close()
		if arg == "" || strings.EqualFold(firstToken(arg), "status") {
			status := chatMemoryRuntimeStatusForSession(session)
			if store.Mode() != "off" {
				status.Backlog, _ = chatMemoryDiagnosticRuntime(session, store).PreviewJobBacklog(context.Background(), 100)
			}
			doc, ready := buildChatMemoryStatusDocument(store, status)
			if !ready {
				return CommandResult{}, false, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: doc}},
				Action: CommandContinue,
			}, true, nil
		}
		verb, rest := splitFirstToken(arg)
		switch strings.ToLower(verb) {
		case "core":
			return executeChatMemoryCoreCommand(store, rest, session), true, nil
		case "episodes":
			limit, valid := parseOptionalMemoryLimit(rest, 20)
			if !valid || store.Mode() == "off" {
				return commandTextResult("用法: /memory episodes [limit]"), true, nil
			}
			episodes, episodeErr := store.ListEpisodes(context.Background(), memorystore.EpisodeFilter{Limit: limit})
			if episodeErr != nil {
				return commandTextResult("错误: 无法读取 memory episodes"), true, nil
			}
			lines := []string{fmt.Sprintf("memory episodes: count=%d", len(episodes))}
			for _, episode := range episodes {
				lines = append(lines, fmt.Sprintf(
					"  id=%s task=%s session=%s outcome=%s memory=%s",
					episode.ID, episode.TaskID, episode.SessionID, episode.Outcome, episode.MemoryID,
				))
			}
			return commandTextResult(strings.Join(lines, "\n")), true, nil
		case "feedback":
			parts := strings.Fields(rest)
			if len(parts) < 2 || store.Mode() == "off" {
				return commandTextResult("用法: /memory feedback <id> helpful|irrelevant|stale|incorrect [comment]"), true, nil
			}
			comment := strings.TrimSpace(strings.TrimPrefix(rest, parts[0]+" "+parts[1]))
			feedback, feedbackErr := store.RecordFeedback(context.Background(), memorystore.FeedbackInput{
				MemoryID: parts[0], Kind: memorystore.MemoryFeedbackKind(parts[1]),
				Comment: comment, Actor: "local_cli",
			})
			if feedbackErr != nil {
				return commandTextResult("错误: " + feedbackErr.Error()), true, nil
			}
			return commandTextResult(fmt.Sprintf(
				"memory feedback: id=%s memory=%s kind=%s", feedback.ID, feedback.MemoryID, feedback.Kind,
			)), true, nil
		case "patches":
			status := memorystore.PatchStatus(strings.TrimSpace(firstToken(rest)))
			patches, patchErr := store.ListPatches(context.Background(), memorystore.PatchFilter{
				Status: status, Limit: 50,
			})
			if patchErr != nil {
				return commandTextResult("错误: 无法读取 memory patches"), true, nil
			}
			lines := []string{fmt.Sprintf("memory patches: count=%d", len(patches))}
			for _, patch := range patches {
				lines = append(lines, fmt.Sprintf(
					"  id=%s status=%s risk=%s operation=%s",
					patch.ID, patch.Status, patch.RiskLevel, patch.Operation,
				))
			}
			return commandTextResult(strings.Join(lines, "\n")), true, nil
		case "patch":
			action, patchRest := splitFirstToken(rest)
			patchID, patchArg := splitFirstToken(patchRest)
			if strings.TrimSpace(action) == "" || strings.TrimSpace(patchID) == "" {
				return commandTextResult("用法: /memory patch approve|reject|apply|rollback <id> [note|reason]"), true, nil
			}
			var patch memorystore.MemoryPatch
			var patchErr error
			switch strings.ToLower(action) {
			case "approve":
				patch, patchErr = store.ApprovePatch(context.Background(), patchID, "local_cli", patchArg)
			case "reject":
				patch, patchErr = store.RejectPatch(context.Background(), patchID, "local_cli", patchArg)
			case "apply":
				patch, patchErr = store.ApplyPatch(context.Background(), patchID, memorystore.PatchApplyOptions{
					AutoApproveLowRisk: true, Actor: "local_cli",
				})
			case "rollback":
				patch, patchErr = store.RollbackPatch(context.Background(), patchID, "local_cli", patchArg)
			default:
				return commandTextResult("用法: /memory patch approve|reject|apply|rollback <id> [note|reason]"), true, nil
			}
			if patchErr != nil {
				return commandTextResult("错误: " + patchErr.Error()), true, nil
			}
			return commandTextResult(fmt.Sprintf(
				"memory patch: id=%s status=%s operation=%s", patch.ID, patch.Status, patch.Operation,
			)), true, nil
		case "dream":
			action, dreamRest := splitFirstToken(rest)
			if !strings.EqualFold(action, "run") || store.Mode() == "off" {
				return commandTextResult("用法: /memory dream run [limit] [--shadow] [--force]"), true, nil
			}
			shadow := hasExactCommandFlag(dreamRest, "--shadow")
			force := hasExactCommandFlag(dreamRest, "--force")
			limitArgs := strings.ReplaceAll(strings.ReplaceAll(dreamRest, "--shadow", ""), "--force", "")
			limit, valid := parseOptionalMemoryLimit(limitArgs, 20)
			if !valid {
				return commandTextResult("用法: /memory dream run [limit] [--shadow] [--force]"), true, nil
			}
			options := memorystore.DreamRunOptions{
				Limit: limit, CreatedBy: "local_cli", Shadow: shadow, Force: force,
			}
			var run memorystore.DreamRun
			var dreamErr error
			host := localChatRuntimeHostOf(session)
			if host != nil && host.MemoryRuntime != nil && host.MemoryRuntime.Store != nil &&
				host.MemoryRuntime.Store.ProjectKey() == store.ProjectKey() {
				run, dreamErr = host.MemoryRuntime.RunDreaming(context.Background(), options)
			} else {
				run, dreamErr = store.RunDreamPipeline(context.Background(), options)
			}
			if dreamErr != nil {
				return commandTextResult("错误: " + dreamErr.Error()), true, nil
			}
			return commandTextResult(fmt.Sprintf(
				"memory dream: id=%s status=%s input=%d patches=%d",
				run.ID, run.Status, run.InputCount, run.PatchCount,
			)), true, nil
		case "add", "note", "flush", "remember":
			text := strings.TrimSpace(rest)
			if text == "" {
				return CommandResult{}, false, nil
			}
			note, err := store.Append(memorystore.AppendNoteOptions{
				Text:      text,
				Source:    "manual",
				SessionID: chatSessionID(session),
			})
			if err != nil {
				return CommandResult{}, false, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatMemoryAddDocument(note)}},
				Action: CommandContinue,
			}, true, nil
		case "list", "ls", "recent":
			limit, filters, valid := parseChatMemoryListArgs(rest)
			if !valid {
				return CommandResult{}, false, nil
			}
			page, err := store.SearchRecords(context.Background(), filters.query("", limit))
			if err != nil {
				return CommandResult{}, false, nil
			}
			notes := chatMemoryNotesFromSearchHits(page.Items)
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatMemoryListDocument(notes, limit, store.Root(), chatMemoryFilterLabel(filters))}},
				Action: CommandContinue,
			}, true, nil
		case "search", "find", "query":
			query, filters, valid := parseChatMemorySearchArgs(rest)
			if !valid {
				return CommandResult{}, false, nil
			}
			result, err := store.SearchRecords(context.Background(), filters.query(query, 8))
			if err != nil {
				return CommandResult{}, false, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatMemorySearchDocument(result.Items, query, chatMemoryFilterLabel(filters))}},
				Action: CommandContinue,
			}, true, nil
		case "show":
			id := strings.TrimSpace(firstToken(rest))
			if id == "" || store.Mode() == "off" {
				return CommandResult{}, false, nil
			}
			record, err := store.GetRecord(context.Background(), id)
			if err != nil {
				return CommandResult{}, false, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatMemoryRecordDocument(record)}},
				Action: CommandContinue,
			}, true, nil
		case "history", "versions":
			id, valid := parseChatMemoryHistoryArgs(rest)
			if !valid {
				return commandTextResult("用法: /memory history <id>"), true, nil
			}
			if store.Mode() == "off" {
				return commandTextResult("错误: memory history 需要启用 v2 memory mode"), true, nil
			}
			versions, historyMore, historyErr := store.ListRecordVersionsPage(context.Background(), id, 100)
			if historyErr != nil {
				return commandTextResult("错误: 无法读取 memory history（记录不存在或历史不可用；内部诊断已隐藏）"), true, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatMemoryHistoryDocument(id, versions, historyMore)}},
				Action: CommandContinue,
			}, true, nil
		case "rollback":
			args, valid := parseChatMemoryRollbackArgs(rest)
			if !valid {
				return commandTextResult("用法: /memory rollback <id> <version> --expected-revision <n> --reason <text> --yes [--revert-supersede]"), true, nil
			}
			if store.Mode() == "off" {
				return commandTextResult("错误: memory rollback 需要启用 v2 memory mode"), true, nil
			}
			record, rollbackErr := store.RollbackRecord(context.Background(), args.ID, memorystore.RecordRollbackOptions{
				TargetVersion: args.TargetVersion, ExpectedRevision: args.ExpectedRevision,
				Reason: args.Reason, ChangedBy: "local_cli", RevertSupersede: args.RevertSupersede,
			})
			if rollbackErr != nil {
				return commandTextResult(chatMemoryRollbackErrorMessage(rollbackErr)), true, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatMemoryRollbackDocument(record)}},
				Action: CommandContinue,
			}, true, nil
		case "revalidate":
			id := strings.TrimSpace(firstToken(rest))
			if id == "" || store.Mode() == "off" {
				return CommandResult{}, false, nil
			}
			record, err := store.RevalidateRecord(context.Background(), id)
			if err != nil {
				return CommandResult{}, false, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatMemoryRecordDocument(record)}},
				Action: CommandContinue,
			}, true, nil
		case "why":
			id := strings.TrimSpace(firstToken(rest))
			if id == "" || store.Mode() == "off" {
				return CommandResult{}, false, nil
			}
			record, err := store.GetRecord(context.Background(), id)
			if err != nil {
				return CommandResult{}, false, nil
			}
			usage, _ := store.ListUsage(context.Background(), memorystore.UsageFilter{MemoryID: id, Limit: 20})
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatMemoryWhyDocument(record, usage)}},
				Action: CommandContinue,
			}, true, nil
		case "why-not", "why_not":
			query := strings.TrimSpace(rest)
			if query == "" || store.Mode() == "off" {
				return CommandResult{}, false, nil
			}
			limit, tokenBudget := chatMemoryInjectionDiagnosticsBudget(session)
			selection, err := store.DiagnoseInjection(memorystore.InjectOptions{
				Query: query, Limit: limit, TokenBudget: tokenBudget, SessionID: chatSessionID(session),
				SkipTrace: true,
			})
			if err != nil {
				return CommandResult{}, false, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatMemoryWhyNotDocument(query, selection)}},
				Action: CommandContinue,
			}, true, nil
		case "correct":
			id, text := splitFirstToken(rest)
			if store.Mode() == "off" || strings.TrimSpace(id) == "" || strings.TrimSpace(text) == "" {
				return CommandResult{}, false, nil
			}
			record, err := store.CorrectRecord(context.Background(), strings.TrimSpace(id), strings.TrimSpace(text))
			if err != nil {
				return CommandResult{}, false, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatMemoryCorrectionDocument(record)}},
				Action: CommandContinue,
			}, true, nil
		case "forget":
			id := strings.TrimSpace(firstToken(rest))
			if store.Mode() == "off" || id == "" || !hasExactCommandFlag(rest, "--yes") {
				return CommandResult{}, false, nil
			}
			if err := store.DeleteRecord(context.Background(), id); err != nil {
				return CommandResult{}, false, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: textLinesDocument([]string{"提示: 已遗忘 id=" + id + "（tombstone + suppression）"})}},
				Action: CommandContinue,
			}, true, nil
		case "stale":
			if store.Mode() == "off" {
				return CommandResult{}, false, nil
			}
			limit := 10
			if token := strings.TrimSpace(firstToken(rest)); token != "" {
				if n, err := strconv.Atoi(token); err == nil && n > 0 {
					limit = n
				}
			}
			page, err := store.ListRecords(context.Background(), memorystore.RecordFilter{Status: memorystore.StatusActive, Limit: 200})
			if err != nil {
				return CommandResult{}, false, nil
			}
			stale := make([]memorystore.Record, 0)
			for _, record := range page.Items {
				if record.Freshness != memorystore.FreshnessFresh {
					stale = append(stale, record)
					if len(stale) >= limit {
						break
					}
				}
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatMemoryStaleDocument(stale)}},
				Action: CommandContinue,
			}, true, nil
		case "jobs":
			if store.Mode() == "off" {
				return CommandResult{}, false, nil
			}
			jobVerb, jobArgs := splitFirstToken(rest)
			if strings.EqualFold(jobVerb, "backlog") {
				options, valid := parseMemoryBacklogOptions(jobArgs)
				if !valid {
					return commandTextResult(memoryBacklogUsage), true, nil
				}
				runtime := &memoryruntime.Runtime{Store: store}
				if options.mode == "" || options.mode == memoryruntime.BacklogRecoveryRelease {
					runtime = chatMemoryDiagnosticRuntime(session, store)
				}
				if options.mode == "" {
					report, reportErr := runtime.PreviewJobBacklog(context.Background(), options.limit)
					if reportErr != nil {
						return commandTextResult("错误: memory backlog 分类不可用（内部诊断已隐藏）"), true, nil
					}
					return CommandResult{
						Blocks: []RenderBlock{{Document: buildChatMemoryBacklogDocument(report)}},
						Action: CommandContinue,
					}, true, nil
				}
				result, recoveryErr := runtime.RecoverJobBacklog(context.Background(), options.recovery())
				if recoveryErr != nil {
					return commandTextResult("错误: memory backlog 恢复不可用（内部诊断已隐藏）"), true, nil
				}
				return CommandResult{
					Blocks: []RenderBlock{{Document: buildChatMemoryBacklogRecoveryDocument(result)}},
					Action: CommandContinue,
				}, true, nil
			}
			if strings.EqualFold(jobVerb, "backfill") {
				limit, apply, valid := parseMemoryBackfillOptions(jobArgs)
				if !valid || (apply && !hasExactCommandFlag(jobArgs, "--yes")) {
					return commandTextResult("用法: /memory jobs backfill [limit 1..500] [--apply --yes]"), true, nil
				}
				host := localChatRuntimeHostOf(session)
				if host == nil || host.MemoryRuntime == nil || host.MemoryRuntime.Store == nil {
					return commandTextResult("错误: legacy backfill 需要已绑定的 memory runtime"), true, nil
				}
				result, backfillErr := host.MemoryRuntime.BackfillLegacySessions(
					context.Background(),
					memoryruntime.LegacyBackfillOptions{Limit: limit, Apply: apply},
				)
				if backfillErr != nil {
					return commandTextResult("错误: legacy backfill 不可用（内部诊断已隐藏）"), true, nil
				}
				return CommandResult{
					Blocks: []RenderBlock{{Document: buildChatMemoryBackfillDocument(result)}},
					Action: CommandContinue,
				}, true, nil
			}
			if strings.EqualFold(jobVerb, "replay-preview") ||
				strings.EqualFold(jobVerb, "replay_preview") {
				limit := 100
				if token := strings.TrimSpace(firstToken(jobArgs)); token != "" {
					n, parseErr := strconv.Atoi(token)
					if parseErr != nil || n <= 0 {
						return commandTextResult("用法: /memory jobs replay-preview [limit 1..500]"), true, nil
					}
					limit = n
				}
				if limit > 500 {
					limit = 500
				}
				host := localChatRuntimeHostOf(session)
				if host == nil || host.MemoryRuntime == nil || host.MemoryRuntime.Store == nil {
					return commandTextResult("错误: digest recovery preview 需要已绑定的 memory runtime"), true, nil
				}
				if host.MemoryRuntime.Store.ProjectKey() != store.ProjectKey() {
					return commandTextResult("错误: digest recovery preview 的 workspace 不匹配"), true, nil
				}
				report, reportErr := host.MemoryRuntime.PreviewDigestReplayRecovery(
					context.Background(), limit,
				)
				if reportErr != nil {
					// Keep provider/source/database details out of the CLI
					// operator surface; the runtime has already classified
					// safe per-digest outcomes for successful reports.
					return commandTextResult("错误: digest recovery preview 不可用（内部诊断已隐藏）"), true, nil
				}
				return CommandResult{
					Blocks: []RenderBlock{{Document: buildChatMemoryDigestReplayDocument(report)}},
					Action: CommandContinue,
				}, true, nil
			}
			if strings.EqualFold(jobVerb, "replay") {
				id, options := splitFirstToken(jobArgs)
				reason, valid := parseMemoryJobOperatorOptions(options)
				if id == "" || !valid || !hasExactCommandFlag(options, "--yes") {
					return commandTextResult("用法: /memory jobs replay <digest-id> --yes [--reason <text>]"), true, nil
				}
				host := localChatRuntimeHostOf(session)
				if host == nil || host.MemoryRuntime == nil || host.MemoryRuntime.Store == nil {
					return commandTextResult("错误: digest replay 需要已绑定的 memory runtime"), true, nil
				}
				if host.MemoryRuntime.Store.ProjectKey() != store.ProjectKey() {
					return commandTextResult("错误: digest replay 的 workspace 不匹配"), true, nil
				}
				result, replayErr := host.MemoryRuntime.ReplayDigest(context.Background(), id, reason)
				if replayErr != nil {
					message := "digest replay 失败（内部诊断已隐藏）"
					switch {
					case errors.Is(replayErr, memorystore.ErrDigestNotFound):
						message = "digest 不存在"
					case errors.Is(replayErr, memorystore.ErrDigestReplayIneligible),
						errors.Is(replayErr, memorystore.ErrJobConflict),
						errors.Is(replayErr, memorystore.ErrSessionPurgeGenerationMismatch):
						message = "digest 当前不可重放"
					}
					return commandTextResult("错误: " + message), true, nil
				}
				if result.Classification != memorystore.DigestReplayApplied &&
					result.Classification != memorystore.DigestReplayAlreadyQueued &&
					result.Classification != memorystore.DigestReplayAlreadyProcessed {
					return commandTextResult("提示: digest 未重放 classification=" + string(result.Classification) +
						" reason=" + result.Reason), true, nil
				}
				return CommandResult{
					Blocks: []RenderBlock{{Document: buildChatMemoryDigestReplayResultDocument(result)}},
					Action: CommandContinue,
				}, true, nil
			}
			if strings.EqualFold(jobVerb, "deadline-repair") ||
				strings.EqualFold(jobVerb, "deadline_repair") {
				limit, apply, reason, valid := parseMemoryJobDeadlineRepairOptions(jobArgs)
				if !valid || (apply && !hasExactCommandFlag(jobArgs, "--yes")) {
					return commandTextResult(
						"用法: /memory jobs deadline-repair [limit 1..500] [--apply --yes] [--reason <text>]",
					), true, nil
				}
				if !apply {
					plan, planErr := store.PlanMissingJobDeadlines(context.Background(), limit)
					if planErr != nil {
						return commandTextResult("错误: deadline repair 预览不可用（内部诊断已隐藏）"), true, nil
					}
					return CommandResult{
						Blocks: []RenderBlock{{Document: buildChatMemoryJobDeadlineRepairDocument(plan)}},
						Action: CommandContinue,
					}, true, nil
				}
				lease, acquired, leaseErr := store.AcquireMaintenanceLease(
					context.Background(),
					fmt.Sprintf("operator-deadline-repair-%d", time.Now().UnixNano()),
					"operator", 2*time.Minute,
				)
				if leaseErr != nil {
					return commandTextResult("错误: deadline repair 执行不可用（内部诊断已隐藏）"), true, nil
				}
				if !acquired {
					return commandTextResult("错误: memory maintenance 正忙，请稍后重试"), true, nil
				}
				ownedCtx := memorystore.WithMaintenanceLease(context.Background(), lease)
				result, repairErr := store.RepairMissingJobDeadlines(ownedCtx,
					memorystore.JobDeadlineRepairOptions{Limit: limit, Reason: reason})
				releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				releaseErr := store.ReleaseMaintenanceLease(releaseCtx, lease)
				cancel()
				if repairErr != nil || releaseErr != nil {
					return commandTextResult("错误: deadline repair 执行失败（内部诊断已隐藏）"), true, nil
				}
				return CommandResult{
					Blocks: []RenderBlock{{Document: buildChatMemoryJobDeadlineRepairDocument(result)}},
					Action: CommandContinue,
				}, true, nil
			}
			if strings.EqualFold(jobVerb, "retry") || strings.EqualFold(jobVerb, "dead-letter") {
				action := strings.ToLower(jobVerb)
				id, options := splitFirstToken(jobArgs)
				reason, valid := parseMemoryJobOperatorOptions(options)
				if id == "" || !valid || !hasExactCommandFlag(options, "--yes") {
					return commandTextResult("用法: /memory jobs " + action + " <id> --yes [--reason <text>]"), true, nil
				}
				var opErr error
				if action == "retry" {
					opErr = store.RequeueJob(context.Background(), id, reason)
				} else {
					opErr = store.DeadLetterJob(context.Background(), id, reason)
				}
				if opErr != nil {
					message := "操作失败（内部错误已隐藏）"
					switch {
					case errors.Is(opErr, memorystore.ErrJobConflict):
						message = "操作冲突：任务状态已变化或不允许此操作"
					case errors.Is(opErr, memorystore.ErrJobNotFound):
						message = "任务不存在"
					}
					return commandTextResult("错误: " + message), true, nil
				}
				return commandTextResult("提示: memory job 操作已完成 id=" + id + " action=" + action), true, nil
			}
			if strings.EqualFold(jobVerb, "deadline-requeue") ||
				strings.EqualFold(jobVerb, "deadline_requeue") {
				limit, maxAttempt, apply, reason, valid := parseMemoryJobDeadlineRequeueOptions(jobArgs)
				if !valid || (apply && !hasExactCommandFlag(jobArgs, "--yes")) {
					return commandTextResult(
						"用法: /memory jobs deadline-requeue [limit 1..500] [--max-attempt N] [--apply --yes] [--reason <text>]",
					), true, nil
				}
				jobs, listErr := store.ListJobDiagnostics(context.Background(), memorystore.JobDiagnosticFilter{
					Status: string(memorystore.JobStatusFailed), Limit: 500,
				})
				if listErr != nil {
					return commandTextResult("错误: deadline requeue 预览不可用（内部诊断已隐藏）"), true, nil
				}
				eligible := make([]memorystore.JobDiagnostic, 0, len(jobs))
				for _, job := range jobs {
					if job.Attempt > maxAttempt ||
						!strings.Contains(strings.ToLower(job.LastError), "job deadline exceeded") {
						continue
					}
					eligible = append(eligible, job)
					if len(eligible) >= limit {
						break
					}
				}
				if !apply {
					return CommandResult{
						Blocks: []RenderBlock{{Document: buildChatMemoryJobDeadlineRequeueDocument(
							eligible, false, 0, 0,
						)}},
						Action: CommandContinue,
					}, true, nil
				}
				requeued, failed := 0, 0
				for _, job := range eligible {
					if opErr := store.RequeueJob(context.Background(), job.ID, reason); opErr != nil {
						failed++
						continue
					}
					requeued++
				}
				return CommandResult{
					Blocks: []RenderBlock{{Document: buildChatMemoryJobDeadlineRequeueDocument(
						eligible, true, requeued, failed,
					)}},
					Action: CommandContinue,
				}, true, nil
			}
			limit := 20
			if token := strings.TrimSpace(firstToken(rest)); token != "" {
				if n, err := strconv.Atoi(token); err == nil && n > 0 {
					limit = n
				}
			}
			jobs, err := store.ListJobs(context.Background(), limit)
			if err != nil {
				return CommandResult{}, false, nil
			}
			summary, summaryErr := store.SummarizeJobs(context.Background())
			if summaryErr != nil {
				return CommandResult{
					Blocks: []RenderBlock{{Document: buildChatMemoryJobsSummaryDocument(jobs, nil)}},
					Action: CommandContinue,
				}, true, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatMemoryJobsSummaryDocument(jobs, &summary)}},
				Action: CommandContinue,
			}, true, nil
		case "consolidate":
			if store.Mode() == "off" {
				return CommandResult{}, false, nil
			}
			runtimeConfig := loadRuntimeToolConfig(session.Config, session)
			cfg := memoryruntime.Config{Mode: store.Mode(), ProjectKey: store.ProjectKey()}
			if runtimeConfig != nil {
				cfg.ConsolidationDisabled = !runtimeConfig.Memory.Consolidation.Enabled
				cfg.ConsolidationInterval = time.Duration(runtimeConfig.Memory.Consolidation.IntervalHours) * time.Hour
				cfg.MaxConsolidationRecords = runtimeConfig.Memory.Consolidation.MaxRecords
				cfg.MaxConsolidationUnusedDays = runtimeConfig.Memory.Consolidation.MaxUnusedDays
				cfg.SummaryTokenBudget = runtimeConfig.Memory.Consolidation.SummaryTokenBudget
				cfg.ConsolidationModel = runtimeConfig.Memory.Consolidation.Model
			}
			if session.LocalRuntimeHost != nil && session.LocalRuntimeHost.Bootstrap != nil {
				cfg = memoryruntime.WithLLMProjectSummarizer(cfg, session.LocalRuntimeHost.Bootstrap.LLMRuntime())
			}
			result, err := memoryruntime.NewConsolidator(store, cfg).RunForcedForSession(
				context.Background(), "manual", chatSessionID(session),
			)
			if err != nil {
				return CommandResult{}, false, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatMemoryConsolidateDocument(result)}},
				Action: CommandContinue,
			}, true, nil
		case "export":
			target := strings.TrimSpace(rest)
			if store.Mode() == "off" {
				return CommandResult{}, false, nil
			}
			if target == "" {
				target = filepath.Join(store.Root(), "memory-export.jsonl")
			}
			body, err := store.ExportJSONL(context.Background())
			if err != nil {
				return CommandResult{}, false, nil
			}
			if err := os.WriteFile(target, []byte(body), 0o644); err != nil {
				return CommandResult{}, false, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: textLinesDocument([]string{fmt.Sprintf("提示: 已导出 %d bytes → %s", len(body), target)})}},
				Action: CommandContinue,
			}, true, nil
		case "purge-windows", "purge_windows":
			if store.Mode() == "off" || !hasExactCommandFlag(rest, "--yes") {
				return CommandResult{}, false, nil
			}
			sessionID, all, parseErr := parseMemoryTurnWindowPurgeArgs(rest)
			if parseErr != nil {
				return commandTextResult("错误: " + parseErr.Error() + "\n用法: /memory purge-windows --yes (--session <id> | --all)"), true, nil
			}
			purged, err := store.PurgeTurnWindows(context.Background(), sessionID)
			if err != nil {
				return CommandResult{}, false, nil
			}
			scope := "project"
			if !all {
				scope = "session=" + sessionID
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: textLinesDocument([]string{
					fmt.Sprintf("提示: 已清理 L1 turn windows scope=%s", scope),
					fmt.Sprintf("windows=%d digests_released=%d", purged.Windows, purged.Digests),
					"L2 memory 未删除。",
				})}},
				Action: CommandContinue,
			}, true, nil
		case "reset":
			if store.Mode() == "off" || !hasExactCommandFlag(rest, "--yes") {
				return CommandResult{}, false, nil
			}
			if err := store.Reset(context.Background()); err != nil {
				return CommandResult{}, false, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: render.SingleLineDoc(render.TextSpan("提示: 已重置项目记忆（需重新授权）"))}},
				Action: CommandContinue,
			}, true, nil
		case "mode":
			modeArg := strings.ToLower(strings.TrimSpace(firstToken(rest)))
			if modeArg == "" || modeArg == "status" {
				return CommandResult{
					Blocks: []RenderBlock{{Document: textLinesDocument([]string{
						fmt.Sprintf("memory.mode=%s", store.Mode()),
						fmt.Sprintf("injection.mode=%s db=%s", store.InjectionMode(), store.DBPath()),
						"提示: /memory mode off|shadow|on 写入 runtime.yaml",
					})}},
					Action: CommandContinue,
				}, true, nil
			}
			target, changed, err := setChatMemoryMode(session, modeArg)
			if err != nil {
				return CommandResult{}, false, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: textLinesDocument([]string{
					fmt.Sprintf("提示: memory.mode=%s 已写入 %s（changed=%d）", modeArg, target, changed),
					"配置在下一次加载/会话启动生效；off 不会删除已有记忆。",
				})}},
				Action: CommandContinue,
			}, true, nil
		case "session-mode", "session_mode":
			fields := strings.Fields(rest)
			if len(fields) != 2 {
				return commandTextResult("用法: /memory session-mode <session-id> enabled|disabled|polluted"), true, nil
			}
			mode := memorystore.SessionMode(strings.ToLower(fields[1]))
			switch mode {
			case memorystore.SessionModeEnabled, memorystore.SessionModeDisabled, memorystore.SessionModePolluted:
			default:
				return commandTextResult("错误: session mode 必须是 enabled / disabled / polluted"), true, nil
			}
			if err := store.SetSessionMode(context.Background(), fields[0], mode, ""); err != nil {
				return commandTextResult("错误: " + err.Error()), true, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: textLinesDocument([]string{
					fmt.Sprintf("提示: session=%s memory_mode=%s", fields[0], mode),
				})}},
				Action: CommandContinue,
			}, true, nil
		case "activate", "summary-activate", "summary_activate":
			id := strings.TrimSpace(firstToken(rest))
			if id == "" {
				return commandTextResult("用法: /memory activate <summary-id>"), true, nil
			}
			summary, err := store.ActivateSummary(context.Background(), id)
			if err != nil {
				return commandTextResult("错误: " + err.Error()), true, nil
			}
			return CommandResult{
				Blocks: []RenderBlock{{Document: textLinesDocument([]string{
					fmt.Sprintf("提示: 已激活 summary %s revision=%d", summary.ID, summary.Revision),
				})}},
				Action: CommandContinue,
			}, true, nil
		default:
			return CommandResult{}, false, nil
		}
	}

	if commandMatches(cmdLower, "/stream") {
		return executeStructuredStreamCommand(session, command, nil), true, nil
	}

	// /normal 是 /n 的目录全名（catalog: Name=/normal，Alias=/n）；三个形式都必须在
	// 结构化分派内被认领，否则全名会落到 legacy 门禁（"尚未迁移…已在 interactive TTY
	// 中禁用"）——同一语义的三入口不允许有一个被拒。
	if cmdLower == "/s" || cmdLower == "/n" || cmdLower == "/normal" {
		stream := cmdLower == "/s"
		return executeStructuredStreamCommand(session, command, &stream), true, nil
	}

	if commandMatches(cmdLower, "/fast") {
		return executeStructuredFastCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/reasoning") {
		return executeStructuredReasoningCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/reasoning_effort") || commandMatches(cmdLower, "/reasoning-effort") {
		return executeStructuredReasoningEffortCommand(session, command), true, nil
	}

	if commandMatches(cmdLower, "/debug") {
		if unifiedDirectInteractiveOutput(session) {
			result, handled := tryExecuteStructuredDebugCommand(session, command)
			return result, handled, nil
		}
		fields := strings.Fields(strings.TrimSpace(extractCommandArgument(command)))
		if len(fields) == 1 {
			switch strings.ToLower(fields[0]) {
			case "display", "show", "info":
				// Keep the existing non-unified projection compatible. The
				// unified branch above handles all read-only variants through
				// the CommandResult/Scene pipeline.
				if session != nil && session.RuntimeEventBridge != nil {
					session.RuntimeEventBridge.recordInteractionAnchor("debug")
				}
				return CommandResult{
					Blocks: []RenderBlock{{Document: buildChatDebugDisplayDocument(session)}},
					Action: CommandContinue,
				}, true, nil
			}
		}
	}

	return CommandResult{}, false, nil
}

func parseMemoryJobOperatorOptions(options string) (string, bool) {
	fields := strings.Fields(options)
	reason := ""
	for i := 0; i < len(fields); i++ {
		switch fields[i] {
		case "--yes":
			// Confirmation is checked separately with exact-token matching.
		case "--reason":
			if i+1 >= len(fields) || reason != "" {
				return "", false
			}
			i++
			reason = fields[i]
			if len(reason) > 256 {
				return "", false
			}
		default:
			return "", false
		}
	}
	return reason, true
}

const memoryBacklogUsage = "用法: /memory jobs backlog [limit 1..500] [--class <class>] [--retry|--dead-letter] [--apply --yes] [--reason <text>]\n" +
	"或: /memory jobs backlog --release-local <review_id> [--apply --yes]"

type chatMemoryBacklogOptions struct {
	reviewID string
	limit    int
	mode     memoryruntime.BacklogRecoveryMode
	class    memoryruntime.MemoryBacklogClass
	apply    bool
	reason   string
}

func (o chatMemoryBacklogOptions) recovery() memoryruntime.BacklogRecoveryOptions {
	return memoryruntime.BacklogRecoveryOptions{
		Mode: o.mode, Class: o.class, Limit: o.limit, ReviewID: o.reviewID,
		Apply: o.apply, Reason: o.reason,
	}
}

func parseMemoryBacklogOptions(options string) (chatMemoryBacklogOptions, bool) {
	result := chatMemoryBacklogOptions{limit: 100}
	fields := strings.Fields(options)
	seenLimit, seenApply, seenDryRun, confirmed := false, false, false, false
	for index := 0; index < len(fields); index++ {
		token := fields[index]
		switch {
		case strings.EqualFold(token, "--yes"):
			confirmed = true
		case strings.EqualFold(token, "--release-local"):
			if result.mode != "" || index+1 >= len(fields) || seenLimit {
				return chatMemoryBacklogOptions{}, false
			}
			index++
			result.mode, result.reviewID = memoryruntime.BacklogRecoveryRelease, fields[index]
			result.limit, seenLimit = 1, true
		case strings.EqualFold(token, "--retry"):
			if result.mode != "" {
				return chatMemoryBacklogOptions{}, false
			}
			result.mode = memoryruntime.BacklogRecoveryRetry
		case strings.EqualFold(token, "--dead-letter"), strings.EqualFold(token, "--dead_letter"):
			if result.mode != "" {
				return chatMemoryBacklogOptions{}, false
			}
			result.mode = memoryruntime.BacklogRecoveryDeadLetter
		case strings.EqualFold(token, "--class"):
			if result.class != "" || index+1 >= len(fields) {
				return chatMemoryBacklogOptions{}, false
			}
			index++
			class := memoryruntime.MemoryBacklogClass(strings.ToLower(strings.TrimSpace(fields[index])))
			if !class.Valid() {
				return chatMemoryBacklogOptions{}, false
			}
			result.class = class
		case strings.EqualFold(token, "--apply"):
			if seenDryRun {
				return chatMemoryBacklogOptions{}, false
			}
			result.apply = true
			seenApply = true
		case strings.EqualFold(token, "--dry-run"), strings.EqualFold(token, "--dry_run"):
			if seenApply {
				return chatMemoryBacklogOptions{}, false
			}
			seenDryRun = true
			result.apply = false
		case strings.EqualFold(token, "--reason"):
			if index+1 >= len(fields) || result.reason != "" {
				return chatMemoryBacklogOptions{}, false
			}
			index++
			result.reason = fields[index]
			if len(result.reason) > 256 {
				return chatMemoryBacklogOptions{}, false
			}
		case strings.EqualFold(token, "--limit"):
			if seenLimit || index+1 >= len(fields) {
				return chatMemoryBacklogOptions{}, false
			}
			index++
			n, err := strconv.Atoi(fields[index])
			if err != nil || n <= 0 || n > 500 {
				return chatMemoryBacklogOptions{}, false
			}
			result.limit = n
			seenLimit = true
		default:
			if seenLimit {
				return chatMemoryBacklogOptions{}, false
			}
			n, err := strconv.Atoi(token)
			if err != nil || n <= 0 || n > 500 {
				return chatMemoryBacklogOptions{}, false
			}
			result.limit = n
			seenLimit = true
		}
	}
	if result.mode == "" && (result.class != "" || result.apply || result.reason != "") {
		return chatMemoryBacklogOptions{}, false
	}
	if (result.apply && !confirmed) || !result.recovery().ValidReviewTarget() {
		return chatMemoryBacklogOptions{}, false
	}
	return result, true
}

func parseMemoryBackfillOptions(options string) (limit int, apply bool, valid bool) {
	limit = 20
	seenLimit, seenApply, seenDryRun := false, false, false
	fields := strings.Fields(options)
	for index := 0; index < len(fields); index++ {
		token := fields[index]
		switch {
		case strings.EqualFold(token, "--yes"):
			continue
		case strings.EqualFold(token, "--apply"):
			if seenDryRun {
				return 0, false, false
			}
			apply = true
			seenApply = true
		case strings.EqualFold(token, "--dry-run"), strings.EqualFold(token, "--dry_run"):
			if seenApply {
				return 0, false, false
			}
			seenDryRun = true
			apply = false
		case strings.EqualFold(token, "--limit"):
			if seenLimit || index+1 >= len(fields) {
				return 0, false, false
			}
			index++
			n, err := strconv.Atoi(fields[index])
			if err != nil || n <= 0 || n > 500 {
				return 0, false, false
			}
			limit = n
			seenLimit = true
		default:
			if seenLimit {
				return 0, false, false
			}
			n, err := strconv.Atoi(token)
			if err != nil || n <= 0 || n > 500 {
				return 0, false, false
			}
			limit = n
			seenLimit = true
		}
	}
	return limit, apply, true
}

func parseMemoryJobDeadlineRepairOptions(options string) (limit int, apply bool, reason string, valid bool) {
	limit = 100
	fields := strings.Fields(options)
	seenLimit := false
	seenApply := false
	seenDryRun := false
	for index := 0; index < len(fields); index++ {
		token := fields[index]
		switch {
		case strings.EqualFold(token, "--yes"):
			continue
		case strings.EqualFold(token, "--apply"):
			if seenDryRun {
				return 0, false, "", false
			}
			apply = true
			seenApply = true
		case strings.EqualFold(token, "--dry-run"), strings.EqualFold(token, "--dry_run"):
			if seenApply {
				return 0, false, "", false
			}
			seenDryRun = true
			apply = false
		case strings.EqualFold(token, "--limit"):
			if seenLimit || index+1 >= len(fields) {
				return 0, false, "", false
			}
			index++
			n, err := strconv.Atoi(fields[index])
			if err != nil || n <= 0 {
				return 0, false, "", false
			}
			limit = n
			seenLimit = true
		case strings.EqualFold(token, "--reason"):
			if index+1 >= len(fields) || reason != "" {
				return 0, false, "", false
			}
			index++
			reason = fields[index]
			if len(reason) > 256 {
				return 0, false, "", false
			}
		default:
			if seenLimit {
				return 0, false, "", false
			}
			n, err := strconv.Atoi(token)
			if err != nil || n <= 0 {
				return 0, false, "", false
			}
			limit = n
			seenLimit = true
		}
	}
	if limit > 500 {
		limit = 500
	}
	return limit, apply, reason, true
}

func parseMemoryJobDeadlineRequeueOptions(options string) (limit, maxAttempt int, apply bool, reason string, valid bool) {
	limit = 100
	maxAttempt = 0
	fields := strings.Fields(options)
	seenLimit, seenMaxAttempt, seenApply, seenDryRun := false, false, false, false
	for index := 0; index < len(fields); index++ {
		token := fields[index]
		switch {
		case strings.EqualFold(token, "--yes"):
			continue
		case strings.EqualFold(token, "--apply"):
			if seenDryRun {
				return 0, 0, false, "", false
			}
			apply = true
			seenApply = true
		case strings.EqualFold(token, "--dry-run"), strings.EqualFold(token, "--dry_run"):
			if seenApply {
				return 0, 0, false, "", false
			}
			seenDryRun = true
			apply = false
		case strings.EqualFold(token, "--limit"):
			if seenLimit || index+1 >= len(fields) {
				return 0, 0, false, "", false
			}
			index++
			n, err := strconv.Atoi(fields[index])
			if err != nil || n <= 0 || n > 500 {
				return 0, 0, false, "", false
			}
			limit = n
			seenLimit = true
		case strings.EqualFold(token, "--max-attempt"), strings.EqualFold(token, "--max_attempt"):
			if seenMaxAttempt || index+1 >= len(fields) {
				return 0, 0, false, "", false
			}
			index++
			n, err := strconv.Atoi(fields[index])
			if err != nil || n < 0 || n > 100 {
				return 0, 0, false, "", false
			}
			maxAttempt = n
			seenMaxAttempt = true
		case strings.EqualFold(token, "--reason"):
			if index+1 >= len(fields) || reason != "" {
				return 0, 0, false, "", false
			}
			index++
			reason = fields[index]
			if len(reason) > 256 {
				return 0, 0, false, "", false
			}
		default:
			if seenLimit {
				return 0, 0, false, "", false
			}
			n, err := strconv.Atoi(token)
			if err != nil || n <= 0 || n > 500 {
				return 0, 0, false, "", false
			}
			limit = n
			seenLimit = true
		}
	}
	return limit, maxAttempt, apply, reason, true
}

func hasExactCommandFlag(args, flag string) bool {
	for _, token := range strings.Fields(args) {
		if strings.EqualFold(token, flag) {
			return true
		}
	}
	return false
}

func parseMemoryTurnWindowPurgeArgs(args string) (sessionID string, all bool, err error) {
	fields := strings.Fields(args)
	for index := 0; index < len(fields); index++ {
		token := strings.TrimSpace(fields[index])
		switch {
		case strings.EqualFold(token, "--yes"):
			continue
		case strings.EqualFold(token, "--all"):
			all = true
		case strings.EqualFold(token, "--session"):
			index++
			if index >= len(fields) || strings.TrimSpace(fields[index]) == "" ||
				strings.HasPrefix(strings.TrimSpace(fields[index]), "--") {
				return "", false, fmt.Errorf("--session 需要会话 ID")
			}
			sessionID = strings.TrimSpace(fields[index])
		default:
			return "", false, fmt.Errorf("无法识别参数 %q", token)
		}
	}
	if all == (sessionID != "") {
		return "", false, fmt.Errorf("必须且只能指定 --session <id> 或 --all")
	}
	return sessionID, all, nil
}

// tryExecuteStructuredDebugCommand retains finite diagnostics, debug toggles,
// and archive export as one semantic command transaction. None of these
// variants owns a prompt or a background stream; /debug display is the sole
// alternate-screen variant and commits no Scene cell (see CommandResult.Screen).
func tryExecuteStructuredDebugCommand(session *ChatSession, command string) (CommandResult, bool) {
	action, opts, err := parseChatDebugCommand(extractCommandArgument(command))
	if err != nil {
		if unifiedDirectInteractiveOutput(session) {
			return commandTextResult("错误: " + err.Error() + "\n" + chatDebugUsageText()), true
		}
		return CommandResult{}, false
	}

	switch action {
	case "on", "off":
		return executeStructuredDebugModeCommand(session, action == "on"), true
	case "status":
		return CommandResult{
			Blocks: []RenderBlock{{Document: buildChatDebugModeStatusDocument(session)}},
			Action: CommandContinue,
		}, true
	case "routing":
		return CommandResult{
			Blocks: []RenderBlock{{Document: buildChatDebugRoutingDocument(session)}},
			Action: CommandContinue,
		}, true
	case "display":
		// §5.5 debug display captures the model-tail interaction anchor. The
		// command submission point uses it for tail-anchored insertion rather
		// than appending an unrelated ordinary command cell.
		if session != nil && session.RuntimeEventBridge != nil {
			session.RuntimeEventBridge.recordInteractionAnchor("debug")
		}
		// /debug display renders on a dedicated alternate screen (like /resume
		// list and /history), never into the main message stream: no Scene cell
		// is committed, and dispatch opens the lease-bound viewer instead.
		return CommandResult{
			Action: CommandContinue,
			Screen: chatScreenSpecRef(chatScreenDebugDisplaySpec(session)),
		}, true
	case "export":
		result, err := exportChatDebugArchive(session, opts)
		if err != nil {
			return commandErrorResult(err), true
		}
		return CommandResult{
			Blocks: []RenderBlock{{Document: buildChatDebugArchiveDocument(result)}},
			Action: CommandContinue,
		}, true
	default:
		return commandTextResult("错误: 未知 /debug 子命令: " + action + "\n" + chatDebugUsageText()), true
	}
}

func executeStructuredDebugModeCommand(session *ChatSession, enabled bool) CommandResult {
	if session == nil {
		return commandErrorResult(fmt.Errorf("当前没有活动会话"))
	}
	setChatDebugModeState(session, enabled)
	if session.Surface != nil {
		session.Surface.SetPaintTraceEnabled(enabled)
	}
	var warnings []error
	if err := syncRuntimeSessionFromChat(session); err != nil {
		warnings = append(warnings, fmt.Errorf("切换 debug mode 后同步会话失败: %w", err))
	}
	return commandResultWithWarnings(buildChatDebugModeMutationDocument(enabled), warnings...)
}

func executeStructuredExitCommand() CommandResult {
	return CommandResult{
		Blocks: []RenderBlock{{Document: render.SingleLineDoc(render.TextSpan("再见！"))}},
		Action: CommandQuit,
	}
}

func executeStructuredQueueCommand(session *ChatSession, command string) CommandResult {
	if session == nil {
		return commandErrorResult(fmt.Errorf("当前没有活动会话"))
	}
	switch strings.ToLower(strings.TrimSpace(extractCommandArgument(command))) {
	case "", "status":
		count, draining := queuedInteractiveInputState(session)
		livePending := 0
		if actor, ok := liveInputActorForSession(session); ok {
			livePending = actor.LiveUserInputCount()
			count += livePending
		}
		state := fmt.Sprintf("%d pending", count)
		if draining {
			state += " (draining)"
		}
		lines := []string{"当前 queued input: " + state}
		if livePending > 0 {
			lines = append(lines, fmt.Sprintf("已转发到运行中 turn 的消息: %d（/queue clear 可取消尚未注入模型的消息）", livePending))
		}
		if deferred := deferredSlashCommandSnapshot(session); len(deferred) > 0 {
			lines = append(lines, fmt.Sprintf("暂存 slash 命令 (%d，Ready 后执行；/queue clear 取消): %s",
				len(deferred), strings.Join(deferred, ", ")))
		}
		return commandTextResult(strings.Join(lines, "\n"))
	case "clear":
		discarded := discardPendingInteractiveInput(session)
		deferred := clearDeferredSlashCommands(session)
		if actor, ok := liveInputActorForSession(session); ok {
			discarded += actor.ClearLiveUserInput()
		}
		refreshChatComposerContext(session)
		return commandTextResult(fmt.Sprintf("已清空 queued input: %d；已清空暂存命令: %d", discarded, deferred))
	case "steer":
		return steerQueuedInteractiveInput(session)
	default:
		return commandTextResult("错误: /queue 仅支持 status、clear 或 steer\n用法: /queue [status|clear|steer]")
	}
}

func steerQueuedInteractiveInput(session *ChatSession) CommandResult {
	if session == nil || session.InputQueue == nil {
		return commandTextResult("当前没有可转发的排队输入")
	}
	actor, ok := liveInputActorForSession(session)
	if !ok {
		return commandTextResult("当前执行器不支持运行中消息追加；排队输入未更改")
	}
	if !actor.RunInFlight() {
		return commandTextResult("当前没有正在运行的本地 turn；排队输入未更改")
	}

	items := session.InputQueue.takeLiveUserInputItems()
	if len(items) == 0 {
		return commandTextResult("队列中没有可追加的普通用户消息")
	}
	inputs := make([]string, 0, len(items))
	for _, item := range items {
		inputs = append(inputs, item.Text)
	}
	count, err := actor.QueueLiveUserInput(inputs)
	if err != nil {
		session.InputQueue.requeueFrontItems(items)
		return commandTextResult(fmt.Sprintf("消息追加失败，排队输入已保留：%v", err))
	}
	refreshChatComposerContext(session)
	result := commandTextResult(fmt.Sprintf(
		"已将 %d 条排队消息加入当前 turn；它们会在下一次模型请求前追加到对话中。若当前 turn 先结束，消息会保留到下一次模型请求。",
		count,
	))
	result.SteeredUserInputs = inputs
	return result
}

func liveInputActorForSession(session *ChatSession) (*runtimechat.SessionActor, bool) {
	if session == nil || session.LocalRuntimeHost == nil || session.LocalRuntimeHost.SessionHub == nil {
		return nil, false
	}
	actor, ok := session.LocalRuntimeHost.SessionHub.Get(currentRuntimeSessionID(session))
	return actor, ok && actor != nil
}

func executeStructuredAttachmentCommand(session *ChatSession, command string) CommandResult {
	if session == nil {
		return commandErrorResult(fmt.Errorf("当前没有活动会话"))
	}
	arg := strings.TrimSpace(extractCommandArgument(command))
	if arg == "" {
		if len(session.ImagePaths) == 0 {
			return commandTextResult("当前无待发送图片附件")
		}
		lines := []string{fmt.Sprintf("待发送图片附件 (%d):", len(session.ImagePaths))}
		for index, path := range session.ImagePaths {
			lines = append(lines, fmt.Sprintf("  [%d] %s", index+1, path))
		}
		return commandTextResult(strings.Join(lines, "\n"))
	}
	if strings.EqualFold(arg, "paste") || strings.EqualFold(arg, "clipboard") {
		message, err := attachClipboardImage(session, true)
		if err != nil {
			return commandTextResult("错误: " + chatClipboardImageErrorMessage(err))
		}
		return commandTextResult(message)
	}
	if strings.EqualFold(arg, "clear") {
		count := len(session.ImagePaths)
		session.ImagePaths = nil
		refreshChatComposerContext(session)
		return commandTextResult(fmt.Sprintf("已清空 %d 个待发送图片附件", count))
	}
	if strings.HasPrefix(strings.ToLower(arg), "remove ") {
		if len(session.ImagePaths) == 0 {
			return commandTextResult("错误: 当前没有可移除的图片附件")
		}
		index, err := strconv.Atoi(strings.TrimSpace(arg[len("remove "):]))
		if err != nil || index < 1 || index > len(session.ImagePaths) {
			return commandTextResult(fmt.Sprintf("错误: 附件序号无效，可选范围为 1-%d", len(session.ImagePaths)))
		}
		removed := session.ImagePaths[index-1]
		session.ImagePaths = append(session.ImagePaths[:index-1], session.ImagePaths[index:]...)
		clearChatImageTokenMark(session, removed)
		refreshChatComposerContext(session)
		return commandTextResult(fmt.Sprintf("已移除图片附件: %s (当前剩余 %d 个)", removed, len(session.ImagePaths)))
	}
	path := strings.Trim(arg, `"'`)
	if warnings := llm.ValidateLocalInputImagePaths([]string{path}); len(warnings) > 0 {
		return commandTextResult(fmt.Sprintf("错误: 无法添加图片附件 %q；请确认文件存在、可读且为支持的非 SVG 图片", path))
	}
	prepared, err := prepareChatImageAttachment(session, path)
	if err != nil {
		return commandTextResult(fmt.Sprintf("错误: 图片预处理失败: %v", err))
	}
	if prepared.Path == "" {
		return commandTextResult("提示: " + prepared.Note)
	}
	path = prepared.Path
	for _, existing := range session.ImagePaths {
		if strings.EqualFold(strings.TrimSpace(existing), path) {
			return commandTextResult(fmt.Sprintf("提示: 图片附件已存在: %s", path))
		}
	}
	session.ImagePaths = append(session.ImagePaths, path)
	refreshChatComposerContext(session)
	message := fmt.Sprintf("已添加图片附件: %s (当前共 %d 个)", path, len(session.ImagePaths))
	if prepared.Note != "" {
		message = prepared.Note + "；" + message
	}
	return commandTextResult(message)
}

// executeStructuredCompactCommand keeps the synchronous compact mutation and
// its outcome in one Scene-backed command transaction. Compact has no prompt,
// picker, or long-lived terminal effect; the report is therefore safe to
// commit after runtime state and title metadata have been reconciled.
func executeStructuredCompactCommand(session *ChatSession, command string) CommandResult {
	if session == nil {
		return commandErrorResult(fmt.Errorf("当前没有活动会话"))
	}
	mode, err := normalizeChatCompactMode(extractCommandArgument(command))
	if err != nil {
		return commandErrorResult(err)
	}
	// /compact 是同步执行、可能耗时数秒的命令；先点亮状态行，结束后无论
	// 成功/跳过/失败都清态，避免用户面对一个无反馈的 Ready 界面。
	defer beginChatCompactStatus(session)()
	report, compactErr := runManualChatCompact(session, mode)
	if report != nil {
		applyChatCompactContextUsage(session, report.Result, report.Status, true)
		if report.Result != nil {
			refreshChatTitleMetadata(session)
		}
	}
	if compactErr != nil {
		if report == nil {
			return commandErrorResult(compactErr)
		}
		return commandTextResult(formatChatCompactReport(report) + "\n错误: " + compactErr.Error())
	}
	return commandTextResult(formatChatCompactReport(report))
}

func executeStructuredPermissionModeCommand(session *ChatSession, command string) CommandResult {
	if session == nil {
		return commandErrorResult(fmt.Errorf("当前没有活动会话"))
	}
	value := permissionModeCommandArgument(command)
	if value == "" {
		mode := chatSessionPermissionMode(session)
		if chatPlanModeActive(session) {
			// Plan 生效期间 CLI 字段仍是 --yolo 的模式，展示口径统一为 plan。
			mode = runtimepolicy.ModePlan
		}
		return commandTextResult(fmt.Sprintf("当前 permission-mode: %s", mode))
	}
	mode, err := parseChatPermissionMode(value, false)
	if err != nil {
		return commandErrorResult(err)
	}
	if mode == "bypass_permissions" {
		confirmed, message := evalBypassPermissionModeConfirmation(session, "/permission-mode")
		if !confirmed {
			if message == "" {
				message = "已取消，permission-mode 保持为 " + chatRuntimePermissionModeLabel(session)
			}
			return commandTextResult(message)
		}
	}
	setChatPermissionMode(session, mode)
	message := fmt.Sprintf("提示: 已切换到 permission-mode=%s", mode)
	if err := syncRuntimeSessionFromChat(session); err != nil {
		message += fmt.Sprintf("\n警告: 切换 permission mode 后同步会话失败: %v", err)
	}
	return commandTextResult(message)
}

func executeStructuredApprovalReuseCommand(session *ChatSession, command string) CommandResult {
	if session == nil {
		return commandErrorResult(fmt.Errorf("当前没有活动会话"))
	}
	value := strings.ToLower(strings.TrimSpace(extractCommandArgument(command)))
	if value == "" || value == "status" || value == "list" {
		lines := []string{fmt.Sprintf("当前 approval-reuse: %s", formatChatApprovalReuseMode(chatSessionApprovalReuseMode(session)))}
		if session.RuntimeEventBridge != nil {
			grants := session.RuntimeEventBridge.approvalGrantStatusLines(time.Now())
			if len(grants) > 0 {
				lines = append(lines, fmt.Sprintf("生效中的审批复用授权: %d", len(grants)))
				lines = append(lines, grants...)
				lines = append(lines, "使用 /approval-reuse clear 可立即撤销全部授权")
				return commandTextResult(strings.Join(lines, "\n"))
			}
		}
		lines = append(lines, "当前没有生效的审批复用授权")
		return commandTextResult(strings.Join(lines, "\n"))
	}
	if value == "clear" || value == "revoke" {
		cleared := 0
		if session.RuntimeEventBridge != nil {
			cleared = session.RuntimeEventBridge.clearApprovalGrants()
		}
		return commandTextResult(fmt.Sprintf("已撤销 approval-reuse 授权: %d", cleared))
	}
	mode, err := parseChatApprovalReuseMode(value)
	if err != nil {
		return commandErrorResult(err)
	}
	setChatApprovalReuseMode(session, mode)
	cleared := 0
	if session.RuntimeEventBridge != nil {
		cleared = session.RuntimeEventBridge.clearApprovalGrants()
	}
	message := fmt.Sprintf("提示: 已切换到 approval-reuse=%s；已撤销旧作用域授权 %d 条", formatChatApprovalReuseMode(mode), cleared)
	if err := syncRuntimeSessionFromChat(session); err != nil {
		message += fmt.Sprintf("\n警告: 切换 approval reuse 后同步会话失败: %v", err)
	}
	return commandTextResult(message)
}

func executeStructuredStreamCommand(session *ChatSession, command string, forced *bool) CommandResult {
	if session == nil {
		return commandErrorResult(fmt.Errorf("当前没有活动会话"))
	}
	req := streamCommandRequest{}
	if forced != nil {
		req = streamCommandRequest{Action: streamCommandSet, Value: *forced}
	} else {
		parsed, err := parseStreamCommandRequest(command)
		if err != nil {
			return commandTextResult(fmt.Sprintf("错误: %v\n用法: /stream [on|off|toggle|status]", err))
		}
		req = parsed
	}
	if req.Action == streamCommandStatus {
		return commandResultWithWarnings(buildChatStreamStatusDocument(session))
	}

	previous := session.Stream
	if req.Action == streamCommandToggle {
		session.Stream = !session.Stream
	} else {
		session.Stream = req.Value
	}
	syncChatSessionActorStreaming(session)
	var warnings []error
	if err := syncRuntimeSessionFromChat(session); err != nil {
		warnings = append(warnings, fmt.Errorf("切换 stream 后同步会话失败: %w", err))
	}
	if session.Interaction != nil {
		session.Interaction.RefreshStatus("")
	}
	if previous != session.Stream {
		if err := saveStreamCommandPreference(session); err != nil {
			warnings = append(warnings, err)
		}
	}
	return commandResultWithWarnings(buildChatStreamToggleDocument(session), warnings...)
}

func executeStructuredFastCommand(session *ChatSession, command string) CommandResult {
	if session == nil {
		return commandErrorResult(fmt.Errorf("当前没有活动会话"))
	}
	req, err := parseFastCommandRequest(command)
	if err != nil {
		return commandTextResult(fmt.Sprintf("错误: %v\n用法: /fast [on|off|toggle|status]", err))
	}
	if req.Action == fastCommandStatus {
		return commandResultWithWarnings(buildChatFastStatusDocument(session))
	}
	if !chatSessionSupportsFastMode(session) {
		protocol := strings.TrimSpace(session.Provider.GetProtocol())
		if protocol == "" {
			protocol = "(unknown)"
		}
		return commandTextResult(fmt.Sprintf("错误: Fast 模式仅支持 codex 协议（当前: %s）", protocol))
	}

	previous := session.FastMode
	if req.Action == fastCommandToggle {
		session.FastMode = !session.FastMode
	} else {
		session.FastMode = req.Value
	}
	var warnings []error
	if err := syncRuntimeSessionFromChat(session); err != nil {
		warnings = append(warnings, fmt.Errorf("切换 fast 后同步会话失败: %w", err))
	}
	if session.Interaction != nil {
		session.Interaction.RefreshStatus("")
	}
	if previous != session.FastMode {
		if err := saveFastCommandPreference(session); err != nil {
			warnings = append(warnings, err)
		}
	}
	return commandResultWithWarnings(buildChatFastToggleDocument(session), warnings...)
}

func executeStructuredReasoningCommand(session *ChatSession, command string) CommandResult {
	if session == nil {
		return commandErrorResult(fmt.Errorf("当前没有活动会话"))
	}
	req, err := parseReasoningCommandRequest(command)
	if err != nil {
		return commandTextResult(fmt.Sprintf("错误: %v\n用法: /reasoning [on|off|status]", err))
	}
	if req.Action == reasoningCommandSet {
		session.SuppressReasoningOutput = !req.Value
		if session.Interaction != nil {
			session.Interaction.RefreshStatus("")
		}
	}
	return commandResultWithWarnings(buildChatReasoningStatusDocument(session))
}

func executeStructuredReasoningEffortCommand(session *ChatSession, command string) CommandResult {
	if session == nil {
		return commandErrorResult(fmt.Errorf("当前没有活动会话"))
	}
	req, err := parseReasoningEffortCommandRequest(command)
	if err != nil {
		return commandTextResult(fmt.Sprintf("错误: %v\n用法: /reasoning_effort [status|select|clear|<value>]", err))
	}
	switch req.Action {
	case reasoningEffortCommandStatus:
		return commandResultWithWarnings(buildChatReasoningEffortStatusDocument(session))
	case reasoningEffortCommandSelect:
		selected, err := selectStructuredReasoningEffort(session)
		if err != nil {
			if isChatInteractivePromptCancelError(err) {
				return commandTextResult("已取消 reasoning_effort 选择")
			}
			return commandErrorResult(err)
		}
		warnings, err := applyStructuredReasoningEffortSelection(session, selected, false)
		if err != nil {
			return commandErrorResult(err)
		}
		return commandResultWithWarnings(buildChatReasoningEffortStatusDocument(session), warnings...)
	case reasoningEffortCommandClear, reasoningEffortCommandSet:
		raw := req.Value
		explicit := req.Action == reasoningEffortCommandSet
		warnings, err := applyStructuredReasoningEffortSelection(session, raw, explicit)
		if err != nil {
			return commandErrorResult(err)
		}
		return commandResultWithWarnings(buildChatReasoningEffortStatusDocument(session), warnings...)
	default:
		return commandTextResult("错误: 无法识别的 reasoning_effort 操作")
	}
}

// applyStructuredReasoningEffortSelection shares the legacy mutation semantics
// while returning every non-fatal diagnostic to the CommandResult path. It
// must not invoke the legacy warning helpers because unified sessions have no
// stderr writer.
func applyStructuredReasoningEffortSelection(session *ChatSession, raw string, explicit bool) ([]error, error) {
	if session == nil {
		return nil, fmt.Errorf("当前没有活动会话")
	}
	before := snapshotChatRuntimeSelection(session)
	reasoning := runtimetypes.NormalizeReasoningEffort(raw)
	var warnings []error
	if reasoning != "" {
		resolved, warning, err := resolveChatReasoningEffort(session.Provider, effectiveRuntimeModel(session), reasoning, explicit)
		if err != nil {
			return nil, err
		}
		if warning != "" {
			warnings = append(warnings, fmt.Errorf("%s", warning))
		}
		reasoning = resolved
	}

	session.ReasoningEffort = reasoning
	if err := syncRuntimeSessionFromChat(session); err != nil {
		warnings = append(warnings, fmt.Errorf("切换 reasoning_effort 后同步会话失败: %w", err))
	}
	if err := refreshLocalRuntimeAfterSelection(session, before.changed(session), chatActorRebuildReasonReasoningSelection); err != nil {
		warnings = append(warnings, fmt.Errorf("切换 reasoning_effort 后刷新本地 runtime 失败: %w", err))
	}
	if session.Interaction != nil {
		session.Interaction.RefreshStatus("")
	}
	if err := saveReasoningEffortCommandPreference(session); err != nil {
		warnings = append(warnings, err)
	}
	return warnings, nil
}

func commandTextResult(text string) CommandResult {
	return CommandResult{
		Blocks: []RenderBlock{{Document: buildChatPlainTextCommandDocument(text)}},
		Action: CommandContinue,
	}
}

func commandResultWithWarnings(doc render.Document, warnings ...error) CommandResult {
	blocks := []RenderBlock{{Document: doc}}
	for _, warning := range warnings {
		if warning == nil {
			continue
		}
		blocks = append(blocks, RenderBlock{Document: buildChatPlainTextCommandDocument("警告: " + warning.Error())})
	}
	return CommandResult{Blocks: blocks, Action: CommandContinue}
}

func executeStructuredGoalClear(session *ChatSession) (CommandResult, bool, error) {
	// 语义单点：clearGoalCore（与 legacy 共用）；本函数只负责文档渲染。
	if err := clearGoalCore(session); err != nil {
		return CommandResult{}, true, err
	}
	return CommandResult{
		Blocks: []RenderBlock{{Document: buildChatGoalClearDocument()}},
		Action: CommandContinue,
	}, true, nil
}

func executeStructuredGoalStatusChange(session *ChatSession, verb string) (CommandResult, bool, error) {
	status, message, ok := goalStatusChangeTarget(verb)
	if !ok {
		return CommandResult{}, false, nil
	}
	// 语义单点：applyGoalStatusChange（与 legacy 共用，含 G4 rearm 与续跑 kick）；
	// 2026-10-18 真机根因：此前本入口缺 rearm，"/goal resume 没有作用"。
	goal, err := applyGoalStatusChange(session, status, message, "user", "")
	if err != nil {
		if errors.Is(err, errGoalNotSet) {
			return CommandResult{
				Blocks: []RenderBlock{{Document: buildChatGoalNoneDocument()}},
				Action: CommandContinue,
			}, true, nil
		}
		return CommandResult{}, true, err
	}
	return CommandResult{
		Blocks: []RenderBlock{{Document: buildChatGoalMutationDocument(message, goal)}},
		Action: CommandContinue,
	}, true, nil
}

func executeStructuredGoalSet(session *ChatSession, objective string) (CommandResult, bool, error) {
	// 语义单点：setGoalCore（与 legacy 共用）；本函数只负责文档与 SendObjective
	// 声明（发送在确认 cell 提交后触发）。
	goal, replaced, err := setGoalCore(session, objective)
	if err != nil {
		return CommandResult{}, true, err
	}
	return CommandResult{
		Blocks:        []RenderBlock{{Document: buildChatGoalSetDocument(replaced, &goal)}},
		Action:        CommandContinue,
		SendObjective: objective,
	}, true, nil
}

func commandErrorResult(err error) CommandResult {
	message := "错误: structured command failed"
	if err != nil {
		message = "错误: " + err.Error()
	}
	return CommandResult{
		Blocks: []RenderBlock{{Document: render.SingleLineDoc(render.TextSpan(message))}},
		Action: CommandContinue,
	}
}
