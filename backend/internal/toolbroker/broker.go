package toolbroker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentguidance"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	runtimeerrors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
	"github.com/wwsheng009/ai-agent-runtime/internal/isolation/worktree"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelrouting"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/schedule"
	"github.com/wwsheng009/ai-agent-runtime/internal/schedulehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolargs"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const (
	ToolAskUserQuestion = "ask_user_question"
	// Plan family (naming contract B4, tool-surface-inventory §4.5, optional
	// low-priority batch): plan_* is canonical; the *_plan_mode spellings stay
	// callable as aliases.
	ToolPlanEnter  = "plan_enter"
	ToolPlanExit   = "plan_exit"
	ToolPlanReview = "plan_review"
	// Background jobs (naming contract B1, tool-surface-inventory §4.1): the
	// job_* family is the canonical wire spelling for background command jobs;
	// task_* / write_stdin / task_input stay callable through normalizeToolName
	// as compatibility aliases (no second advertised name).
	ToolJobStart   = "job_start"
	ToolJobOutput  = "job_output"
	ToolJobCancel  = "job_cancel"
	ToolJobMonitor = "job_monitor"
	ToolJobControl = "job_control"
	ToolJobInput   = "job_input"
	// Job list/search round out the job_* read surface (§4.1): job_list answers
	// "what is running" without a job_id; job_search full-text scans commands.
	ToolJobList   = "job_list"
	ToolJobSearch = "job_search"
	// Subagent family (naming contract B3, tool-surface-inventory §4.4):
	// subagent_* is the canonical wire spelling for the child-session surface;
	// the *_agent and generic spellings stay callable as aliases.
	ToolSubagentSpawn           = "subagent_spawn"
	ToolSubagentList            = "subagent_list"
	ToolSubagentSend            = "subagent_send"
	ToolSubagentFollowup        = "subagent_followup"
	ToolSubagentInput           = "subagent_input"
	ToolSubagentApprove         = "subagent_approve"
	ToolSubagentWait            = "subagent_wait"
	ToolSubagentEvents          = "subagent_events"
	ToolSubagentClose           = "subagent_close"
	ToolSubagentResume          = "subagent_resume"
	ToolSubagentApplyWorktree   = "subagent_apply_worktree"
	ToolSubagentDiscardWorktree = "subagent_discard_worktree"
	// Team family (naming contract B2, tool-surface-inventory §4.3): team_* is
	// the canonical wire spelling; the mixed spawn_team/wait_team/read_task_*
	// spellings stay callable through normalizeToolName as aliases.
	ToolTeamSpawn              = "team_spawn"
	ToolTeamWait               = "team_wait"
	ToolTeamSend               = "team_send"
	ToolTeamMailbox            = "team_mailbox"
	ToolTeamTaskSpec           = "team_task_spec"
	ToolTeamTaskContext        = "team_task_context"
	ToolTeamTaskReport         = "team_task_report"
	ToolTeamTaskBlock          = "team_task_block"
	ToolSupervisionSnapshot    = "supervision_snapshot"
	ToolSupervisionDescendants = "supervision_descendants"
	ToolReadAgentResult        = "read_agent_result"
	// Control verbs renamed into the subagent_* family: the wire name now says
	// what the verb does. The legacy spellings stay callable (normalizeToolName
	// maps them onto these constants) so existing prompts, hosts and pointers
	// keep working without a second advertised name.
	ToolAckLifecycle      = "subagent_ack_lifecycle"
	ToolControlDescendant = "subagent_control"
	// P2 C3-1 inspection primitive names (plan §C3-1, change #7):
	// subagent_status is the ledger overview and subagent_inspect_task the
	// bounded deep look at one subject. Both are façades over the same
	// AgentSupervisionController data plane as supervision_descendants /
	// read_agent_result - no new storage is created.
	ToolSubagentStatus      = "subagent_status"
	ToolSubagentInspectTask = "subagent_inspect_task"
	// Schedule (automation tasks) family. Distinct from job_* (background jobs)
	// and team_* / read_task_* (workflow): schedule_* delivers a reminder to the
	// original session when due.
	ToolScheduleCreate = "schedule_create"
	ToolScheduleList   = "schedule_list"
	ToolScheduleUpdate = "schedule_update"
	ToolScheduleDelete = "schedule_delete"
)

// WaitSegmentBudget is the host-provided accounting for consecutive no-progress
// active wait segments on the calling turn (design §16.2/§16.3). It was
// introduced for subagent_wait and is shared with team_wait (2026-09-26 hardening
// plan §5）：两个等待工具的预算键都是"调用方当前挂起 turn"，因此任一义务的终态
// 进展都会清零同一个计数器。
//
// Both methods are fail-open by construction: active=false means the host has no
// budget key for this call (turn not parked / no durable store / policy
// disabled) and the wait stays unbounded by this judgement.
type WaitSegmentBudget interface {
	// BudgetVerdict reports the caller's current budget state without consuming
	// anything; exhausted=true forbids opening another observation window.
	BudgetVerdict(ctx context.Context) (consecutive, limit int, active, exhausted bool)
	// ObserveWaitSegment records one closed window. progress=true (an obligation
	// reached a terminal state / the awaited entity became terminal during the
	// window) resets the counter.
	ObserveWaitSegment(ctx context.Context, progress bool) (consecutive, limit int, active, exhausted bool)
}

// Broker provides synthetic tools backed by runtime services.
type Broker struct {
	UserInput UserInputHandler
	PlanMode  PlanModeController
	// PlanReview backs the read-only plan_review tool (open a plan in the
	// review surface). Optional: nil keeps the tool out of the advertised set.
	PlanReview           PlanReviewController
	Background           *background.Manager
	AgentSessions        AgentSessionController
	SessionContextStore  SessionContextStore
	TeamStore            team.Store
	TeamClaims           *team.PathClaimManager
	TeamPlanner          *team.LeadPlanner
	TeamDispatcher       TeamMailboxDispatcher
	TeamEvents           *team.TeamEventBus
	TeamLifecycleChanged func()
	// ExecutorProbe reports whether the execution side can actually dispatch a
	// team task: durable=true means an AgentControl registry store exists that
	// workers can be registered in and dispatched from. It is a provider, not a
	// snapshot, so a late store attach/detach is observed on the next spawn.
	//
	// P0-2: without it, team_spawn happily returned created_team=true +
	// auto_started=true while team_tasks stayed ready forever (no worker could
	// ever pick them up), so callers had no way to tell "queued" from "dead".
	// nil keeps the historical behaviour (no executor preflight).
	ExecutorProbe func() ExecutorAvailability
	// ExecutionSupervisor registers durable execution runs for spawned child
	// sessions (P3). Optional: nil keeps spawn behavior unchanged.
	ExecutionSupervisor *supervision.ExecutionSupervisor
	// Supervision is the host-side control-plane capability behind
	// supervision_snapshot / supervision_descendants / subagent_ack_lifecycle /
	// subagent_control (P2-12 方案 3). Optional: nil keeps those tools out of
	// Definitions() entirely, so a host without durable supervision never
	// advertises a tool it cannot serve.
	// WaitTimeoutPolicy optionally supplies the operator's wait-window policy
	// (agents.defaultWaitTimeoutMs / minWaitTimeoutMs / maxWaitTimeoutMs /
	// waitTimeoutMode) for team_wait, which resolves its window inside the
	// broker instead of in the session host. It is a provider, not a snapshot:
	// the host reads its live config on every wait, so a late runtime config
	// update still takes effect. nil falls back to the shared defaults, never to
	// an unbounded wait.
	WaitTimeoutPolicy func() agentcontrol.WaitTimeoutPolicy
	// WaitBudget optionally bounds active wait windows for the calling turn.
	// subagent_wait resolves its budget in the session host; team_wait resolves its
	// window inside the broker, so the host injects the same per-turn budget here
	// (plan §16.3 同口径). nil keeps team waits unbounded by this judgement.
	WaitBudget  WaitSegmentBudget
	Supervision AgentSupervisionController
	// Schedule backs the schedule_* automation-task tools. Optional: nil keeps
	// the whole family out of Definitions() and the execute switch.
	Schedule *schedule.Service
	// SchedulePresence 是创建回执的在岗检查探针（S3 §4.1）。nil → 默认
	// schedulehost.ProbePresence(...)；测试注入固定值，避开本机真实 mesh 状态。
	SchedulePresence func() schedulehost.Presence
	// agentEventsReads remembers the last subagent_events window per
	// caller/target cursor so an identical repeated read can answer with an
	// explicit unchanged/repeat_count signal (plan P1-7 待补) instead of a
	// silently identical payload. Lazily created; see agentEventsReadsMemo.
	agentEventsReads *agentEventsReadMemo
}

// agentEventsReadsMemoInit guards lazy creation of Broker.agentEventsReads.
// Hosts build Brokers as values (often &Broker{...}) and share them across
// goroutines, so the memo is created under a package lock and reached through a
// pointer: copying a Broker never copies the memo itself.
var agentEventsReadsMemoInit sync.Mutex

func (b *Broker) agentEventsReadsMemo() *agentEventsReadMemo {
	agentEventsReadsMemoInit.Lock()
	defer agentEventsReadsMemoInit.Unlock()
	if b.agentEventsReads == nil {
		b.agentEventsReads = newAgentEventsReadMemo(agentEventsReadMemoLimit)
	}
	return b.agentEventsReads
}

func withBrokerSourceMetadata(metadata map[string]interface{}) map[string]interface{} {
	return toolresult.WithSource(metadata, toolresult.SourceBroker)
}

func withVolatileEmptyReplayMetadata(metadata map[string]interface{}) map[string]interface{} {
	if metadata == nil {
		metadata = map[string]interface{}{}
	} else {
		cloned := make(map[string]interface{}, len(metadata)+1)
		for key, value := range metadata {
			cloned[key] = value
		}
		metadata = cloned
	}
	// Polling / state tools can be empty now and non-empty later under the same
	// arguments. Opt them out of the run-scoped empty negative cache.
	metadata[types.ToolMetadataEmptyReplayCacheKey] = false
	return metadata
}

func withBrokerSourceDefinitions(definitions []types.ToolDefinition) []types.ToolDefinition {
	if len(definitions) == 0 {
		return nil
	}
	out := make([]types.ToolDefinition, len(definitions))
	copy(out, definitions)
	for index := range out {
		out[index].Metadata = withBrokerSourceMetadata(out[index].Metadata)
		if isVolatileEmptyReplayTool(out[index].Name) {
			out[index].Metadata = withVolatileEmptyReplayMetadata(out[index].Metadata)
		}
	}
	return out
}

func isVolatileEmptyReplayTool(name string) bool {
	switch normalizeToolName(name) {
	case ToolJobOutput, ToolSubagentList, ToolSubagentWait, ToolSubagentEvents, ToolTeamWait, ToolTeamMailbox, ToolTeamTaskSpec, ToolTeamTaskContext, ToolSupervisionSnapshot, ToolSupervisionDescendants, ToolSubagentStatus, ToolSubagentInspectTask, ToolReadAgentResult:
		return true
	default:
		return false
	}
}

// brokerToolCanonicalNames 是 broker 接管派发的**规范名**单一真源。
//
// 为什么是数据而不是 `switch`：`IsBrokerTool` 只回答"这个工具归不归 broker 管"，而外部还需要
// **枚举**这份名单——`toolregistry_contract_test.go` 用它把"broker 派发面 ⊆ 注册表
// orchestration 组"焊死（该方向此前靠**手抄常量名单**兜底，新增 broker 工具时会静默漏检）。
// 改成表后，新增工具只改这一处，且立刻被对账测试看到。
//
// 别名（background_task / spawn_agent / plan-review / EnterPlanMode …）**不在表内**：入口统一经
// `normalizeToolName` 归一后再查表。
var brokerToolCanonicalNames = []string{
	ToolAskUserQuestion,
	ToolPlanEnter, ToolPlanExit, ToolPlanReview,
	ToolJobStart, ToolJobOutput, ToolJobCancel, ToolJobMonitor, ToolJobControl, ToolJobInput, ToolJobList, ToolJobSearch,
	ToolScheduleCreate, ToolScheduleList, ToolScheduleUpdate, ToolScheduleDelete,
	ToolSubagentSpawn, ToolSubagentList, ToolSubagentSend, ToolSubagentFollowup, ToolSubagentInput, ToolSubagentApprove,
	ToolSubagentWait, ToolSubagentEvents, ToolSubagentClose, ToolSubagentResume,
	ToolSubagentApplyWorktree, ToolSubagentDiscardWorktree, ToolSubagentStatus, ToolSubagentInspectTask,
	ToolTeamSpawn, ToolTeamWait, ToolTeamSend, ToolTeamMailbox,
	ToolTeamTaskSpec, ToolTeamTaskContext, ToolTeamTaskReport, ToolTeamTaskBlock,
	ToolSupervisionSnapshot, ToolSupervisionDescendants, ToolReadAgentResult,
	ToolAckLifecycle, ToolControlDescendant,
}

var brokerToolCanonicalSet = func() map[string]bool {
	set := make(map[string]bool, len(brokerToolCanonicalNames))
	for _, name := range brokerToolCanonicalNames {
		set[name] = true
	}
	return set
}()

// IsBrokerTool returns true if the tool is handled by the broker.
func (b *Broker) IsBrokerTool(name string) bool {
	return brokerToolCanonicalSet[normalizeToolName(name)]
}

// Definitions returns tool definitions exposed to the LLM.
func (b *Broker) Definitions() []types.ToolDefinition {
	definitions := []types.ToolDefinition{
		{
			Name:        ToolAskUserQuestion,
			Description: "Ask the user for required input and wait for an answer.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"prompt": map[string]interface{}{
						"type":        "string",
						"description": "Question to show the user.",
					},
					"suggestions": map[string]interface{}{
						"type":  "array",
						"items": map[string]interface{}{"type": "string"},
					},
					"required": map[string]interface{}{
						"type":        "boolean",
						"description": "Whether the answer is required to continue.",
					},
				},
				"required": []string{"prompt"},
			},
		},
	}
	if b != nil && b.PlanMode != nil {
		definitions = append(definitions,
			types.ToolDefinition{
				Name:        ToolPlanEnter,
				Description: "Enter plan mode for the current session. Restricts writes to the plan artifact (default plan.md) until exit_plan_mode. Prefer this before large implementation work when a plan should be reviewed first. Nested re-enter keeps the original previous permission mode. Entering is user-gated by default: the request is confirmed interactively (or denied when there is no interactive user, e.g. headless runs) unless the host runs with model autonomy enabled, so ask the user to confirm instead of retrying a denial.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"plan_path": map[string]interface{}{
							"anyOf": []map[string]interface{}{
								{"type": "string"},
								{
									"type":  "array",
									"items": map[string]interface{}{"type": "string"},
								},
							},
							"description": "Plan artifact path (default plan.md). Accepts a single path or an array whose first entry is the primary artifact and whose remaining entries are additional writable plan paths.",
						},
						"plan_write_paths": map[string]interface{}{
							"type":        "array",
							"items":       map[string]interface{}{"type": "string"},
							"description": "Additional plan files writable while plan mode is active (union with plan_path).",
						},
					},
				},
				// plan_path is a write target that legitimately does not exist
				// yet: without this opt-out the generic read-path preflight
				// denies enter_plan_mode with TOOL_PATH_NOT_FOUND before the
				// tool runs, contradicting the schema's "default plan.md"
				// semantics (templates are meant to be created after entry).
				Metadata: map[string]interface{}{
					types.ToolMetadataPathPreflightKey: false,
				},
			},
			types.ToolDefinition{
				Name:        ToolPlanExit,
				Description: "Submit the plan for review or exit plan mode. decision=approve asks the user to approve and start implementation: interactive hosts raise the ordinary approval prompt (allow = exit plan mode and implement; deny = stay in plan mode and the user's feedback comes back to you), while hosts running with model autonomy apply it directly. request_changes stays in plan mode for your own revision pass; quit asks the user to close plan mode without executing. After a denial, revise the plan instead of retrying the same request.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"decision": map[string]interface{}{
							"type":        "string",
							"enum":        []string{"approve", "request_changes", "quit"},
							"description": "Required exit decision: approve | request_changes | quit.",
						},
						"notes": map[string]interface{}{
							"type":        "string",
							"description": "Optional notes recorded with the exit decision.",
						},
					},
					"required": []string{"decision"},
				},
			},
		)
	}
	if b != nil && b.PlanReview != nil {
		definitions = append(definitions,
			types.ToolDefinition{
				Name:        ToolPlanReview,
				Description: "Open a plan in the review surface (read-only). Use it when the user asks to see, revisit or judge a plan without changing plan state - for example an archived plan from the plans browser, or the current session plan after a restart. Returns the plan text plus the verdict entry points; it never approves, edits or exits a plan. Deciding a review is a user action (approve / request_changes / quit).",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"plan_id": map[string]interface{}{
							"type":        "string",
							"description": "Archived plan id (may contain \"/\", e.g. ai-agent-runtime/plan). Empty means the current session plan.",
						},
						"plan_path": map[string]interface{}{
							"type":        "string",
							"description": "Plan file path relative to the workspace; used when the plan is not archived yet.",
						},
						"version": map[string]interface{}{
							"type":        "integer",
							"description": "Archived snapshot version to read; 0 or omitted means latest.",
						},
						"compare_version": map[string]interface{}{
							"type":        "integer",
							"description": "Add a round-to-round unified diff to the result: compare this archived version against \"version\" (0 or omitted = the previous round). Requires an archived plan; the diff is bounded and reports truncation/coarse flags.",
						},
					},
				},
			},
		)
	}
	if b != nil && b.Supervision != nil {
		definitions = append(definitions, supervisionToolDefinitions()...)
	}
	if b != nil && b.Schedule != nil {
		definitions = append(definitions, scheduleToolDefinitions()...)
	}
	definitions = append(definitions,
		types.ToolDefinition{
			Name:        ToolJobStart,
			Description: "Run a long-running background job and return a job id (naming contract: the job_* family owns background command jobs). Pass that exact job_id to job_output; never guess or synthesize an id. Commands execute through the detected user shell; prefer the cwd parameter for directory changes instead of embedding cd in the command. Use restart_policy=rerun only when automatic infrastructure-failure recovery is safe for the command. A finished process with a non-zero exit code completes the job (status completed + exit_code); only launch/timeout/cancel/healthcheck failures hard-fail. This is not a reminder: nothing waits for a future time (schedule_create owns reminders).",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"command": map[string]interface{}{
						"type":        "string",
						"description": "Shell command to execute through the detected user shell. Prefer the cwd parameter for directory changes; use pwd/Get-Location on PowerShell/pwsh or cd/echo %cd% on cmd only when printing the current directory.",
					},
					"cwd": map[string]interface{}{
						"type":        "string",
						"description": "Working directory.",
					},
					"timeout_sec": map[string]interface{}{
						"type":        "integer",
						"description": "Optional command timeout in seconds. Omit or use zero for no execution deadline.",
					},
					"priority": map[string]interface{}{
						"type":        "integer",
						"description": "Queue priority.",
					},
					"restart_policy": map[string]interface{}{
						"type":        "string",
						"description": "Infrastructure-failure recovery policy: fail (default) or rerun. Rerun automatically requeues after heartbeat stalls, zombie detection, process loss, PID reuse, or repeated launch failure, and may repeat command side effects.",
					},
					"finalization_policy": map[string]interface{}{
						"type":        "string",
						"enum":        []string{"detached", "required", "explicit_followup"},
						"description": "Whether this job gates the current parent turn. detached (default) lets the parent finalize immediately and delivers a notification-only result; required parks the parent and resumes the same turn/episode when the job reaches a terminal state; explicit_followup never auto-resumes and expects a later user turn. required needs turn/episode identity and a durable job store.",
					},
					"startup_acceptance": map[string]interface{}{
						"type":        "object",
						"description": "Optional generic startup acceptance gate. Defaults to a process-liveness check after a short grace period. TCP and HTTP probes require caller-supplied targets; the runtime does not infer application endpoints.",
						"properties": map[string]interface{}{
							"probe": map[string]interface{}{
								"type":        "string",
								"enum":        []string{"none", "process", "tcp", "http"},
								"description": "Acceptance probe type.",
							},
							"grace_period_ms": map[string]interface{}{
								"type":        "integer",
								"minimum":     0,
								"description": "Delay before evaluating the probe.",
							},
							"timeout_ms": map[string]interface{}{
								"type":        "integer",
								"minimum":     0,
								"description": "Maximum time allowed for acceptance.",
							},
							"address": map[string]interface{}{
								"type":        "string",
								"description": "TCP host:port supplied by the caller.",
							},
							"url": map[string]interface{}{
								"type":        "string",
								"description": "Absolute HTTP or HTTPS URL supplied by the caller.",
							},
						},
					},
					"interactive": map[string]interface{}{
						"type":        "boolean",
						"description": "Open a long-lived interactive session whose stdin stays open for job_input instead of a fire-and-forget command job. Default false.",
					},
					"tty": map[string]interface{}{
						"type":        "boolean",
						"description": "Request a PTY for an interactive session; platforms without ConPTY fall back to a pipe. Default false.",
					},
					"cols": map[string]interface{}{
						"type":        "integer",
						"minimum":     1,
						"description": "Optional terminal width for an interactive session.",
					},
					"rows": map[string]interface{}{
						"type":        "integer",
						"minimum":     1,
						"description": "Optional terminal height for an interactive session.",
					},
				},
				"required": []string{"command"},
			},
		},
		types.ToolDefinition{
			Name:        ToolJobOutput,
			Description: "Read background job output, process/heartbeat health, quiet duration, and automatic recovery state by offset. Prefer wait=output/exit over repeated polling: the call blocks until new output appears, the job reaches a terminal state, or timeout_ms elapses, and reports wait_condition (immediate/output/exit/timeout) plus waited_ms. Inspect status and exit_code in the structured result; non-zero exit with status completed is a content result, not a tool crash. error_code is set only for hard failures.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"job_id": map[string]interface{}{
						"type":        "string",
						"description": "Background job id.",
					},
					"offset": map[string]interface{}{
						"type":        "integer",
						"description": "Read offset.",
					},
					"limit": map[string]interface{}{
						"type":        "integer",
						"description": "Maximum bytes to return.",
					},
					"wait": map[string]interface{}{
						"type":        "string",
						"enum":        []string{"none", "output", "exit"},
						"description": "none (default) returns immediately; output waits for new output or a terminal state; exit waits only for a terminal state. Timeout is not an error: check wait_condition.",
					},
					"timeout_ms": map[string]interface{}{
						"type":        "integer",
						"minimum":     1,
						"description": "Optional wait budget in milliseconds for wait=output/exit. Defaults to 30000, clamped to 1000..120000.",
					},
				},
				"required": []string{"job_id"},
			},
		},
		types.ToolDefinition{
			Name:        ToolJobInput,
			Description: "Write to the stdin of a running interactive background session (alias: task_input) and return the output produced since the previous exchange. Use job_start with interactive=true to open a session; one-shot jobs are not interactive and return not_interactive (use job_output instead). Prefer wait over repeated polling: the call blocks until new output appears, the session exits, or yield_time_ms elapses, and reports wait_condition (output/exit/timeout) plus waited_ms. The result's next_offset is the authoritative cursor to pass to job_output next. Never guess or synthesize a job_id.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"job_id": map[string]interface{}{
						"type":        "string",
						"description": "Interactive session job id returned by job_start (interactive=true).",
					},
					"task_id": map[string]interface{}{
						"type":        "string",
						"description": "Alias for job_id.",
					},
					"session_id": map[string]interface{}{
						"type":        "string",
						"description": "Alias for job_id.",
					},
					"chars": map[string]interface{}{
						"type":        "string",
						"description": "Characters to write to the session's stdin (append a newline to submit a line).",
					},
					"input": map[string]interface{}{
						"type":        "string",
						"description": "Alias for chars.",
					},
					"yield_time_ms": map[string]interface{}{
						"type":        "integer",
						"minimum":     1,
						"description": "Optional wait budget in milliseconds. Defaults to 250 (empty input 5000); clamped to 250..30000.",
					},
					"close_stdin": map[string]interface{}{
						"type":        "boolean",
						"description": "Optional: close the session's stdin after writing, so a well-behaved process exits on EOF.",
					},
				},
				"required": []string{"job_id"},
			},
		},
		types.ToolDefinition{
			Name:        ToolJobCancel,
			Description: "Terminate a running background job by job id (alias: task_id). Uses the same cancellation path as job_output: request cancel first, then process-tree termination. The structured result distinguishes unknown ids, already-finished jobs (cancelled=false), and accepted cancellations (cancelled=true); a non-zero exit_code on a finished job is a content result, not a tool crash.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"job_id": map[string]interface{}{
						"type":        "string",
						"description": "Background job id returned by job_start.",
					},
					"task_id": map[string]interface{}{
						"type":        "string",
						"description": "Alias for job_id.",
					},
					"reason": map[string]interface{}{
						"type":        "string",
						"description": "Optional audit note recorded with the cancellation.",
					},
				},
				"required": []string{},
			},
		},
		types.ToolDefinition{
			Name:        ToolJobControl,
			Description: "Control a background job's lifecycle (alias: task_id). action=pause holds a queued job (running jobs cannot be paused), action=resume re-queues a paused job with a fresh queue window, action=abandon drops a queued/paused job as terminal 'abandoned', action=requeue creates a NEW job from a terminal one (same session/command; the new job records requeued_from). Use job_cancel to cancel a running job.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"job_id": map[string]interface{}{
						"type":        "string",
						"description": "Background job id returned by job_start.",
					},
					"task_id": map[string]interface{}{
						"type":        "string",
						"description": "Alias for job_id.",
					},
					"action": map[string]interface{}{
						"type":        "string",
						"enum":        []string{"pause", "resume", "abandon", "requeue"},
						"description": "Lifecycle control to apply: pause | resume | abandon | requeue.",
					},
					"reason": map[string]interface{}{
						"type":        "string",
						"description": "Optional audit note recorded with the control event.",
					},
				},
				"required": []string{"action"},
			},
		},
		types.ToolDefinition{
			Name:        ToolJobMonitor,
			Description: "Arm a one-shot check on a running background job (alias: task_id). When the deadline arrives the session is woken once with the job's current state, so a wait loop is never needed; the terminal transition wakes the session on its own as well. Optional max_duration_ms additionally terminates the job at its own deadline (cancel_source=monitor_max_duration) as a watchdog. Monitoring an already-finished job returns scheduled=false as a content result.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"job_id": map[string]interface{}{
						"type":        "string",
						"description": "Background job id returned by job_start.",
					},
					"task_id": map[string]interface{}{
						"type":        "string",
						"description": "Alias for job_id.",
					},
					"check_after_ms": map[string]interface{}{
						"type":        "integer",
						"minimum":     5000,
						"description": "Check deadline in milliseconds. Defaults to 45000, clamped to 5000..600000.",
					},
					"max_duration_ms": map[string]interface{}{
						"type":        "integer",
						"minimum":     5000,
						"description": "Optional auto-termination deadline in milliseconds, clamped to 5000..3600000, for jobs that must not run forever.",
					},
					"cancel": map[string]interface{}{
						"type":        "boolean",
						"description": "Disarm every check armed on the job without touching the job itself (the terminal transition still wakes the session). Cannot be combined with check_after_ms/max_duration_ms.",
					},
				},
				"required": []string{},
			},
		},
		types.ToolDefinition{
			Name:        ToolJobList,
			Description: "List background jobs (the job_* read surface) without a job_id: newest-first page with id, status, kind, command, session, cwd, and exit code. Filter by session_id, status (pending/running/completed/failed/cancelled/timed_out/interrupted/expired/abandoned/paused), and limit (default 50, max 200). This is not a reminder listing; schedule_list owns automation tasks.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"session_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional session filter.",
					},
					"status": map[string]interface{}{
						"type": "array",
						"items": map[string]interface{}{
							"type": "string",
							"enum": []string{"pending", "running", "completed", "failed", "cancelled", "timed_out", "interrupted", "expired", "abandoned", "paused"},
						},
						"description": "Optional status filter (repeatable).",
					},
					"limit": map[string]interface{}{
						"type":        "integer",
						"minimum":     1,
						"description": "Optional page size. Defaults to 50, clamped to 200.",
					},
				},
			},
		},
		types.ToolDefinition{
			Name:        ToolJobSearch,
			Description: "Search background jobs by a case-insensitive substring match over command text, job id, and cwd (the job_* read surface). Returns the newest 50 matches with the same summary shape as job_list. Use job_output with a returned job_id to read bytes.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"query": map[string]interface{}{
						"type":        "string",
						"description": "Case-insensitive substring to match against command/id/cwd.",
					},
					"session_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional session filter.",
					},
				},
				"required": []string{"query"},
			},
		},
	)
	if b == nil || b.TeamStore == nil {
		if b == nil || b.AgentSessions == nil {
			return withBrokerSourceDefinitions(definitions)
		}
		return withBrokerSourceDefinitions(append(definitions,
			types.ToolDefinition{
				Name:        ToolSubagentSpawn,
				Description: "Create a child session for bounded, independent work that can run in parallel and whose result is needed. Required: message — the child's initial task prompt (aliases: goal, task). A call without a task prompt is rejected instead of creating an empty child session. Unsupported arguments (for example tools_whitelist) are rejected. Use read_only for the write boundary; read_only does not remove shell. Set shell=false only when the child must have no shell at all. Child lifetime is parent-controlled: there is no timeout_sec, use subagent_close/subagent_cancel to converge. Avoid delegation when the parent can finish the same work with fewer calls. Depth limit errors are not retryable: complete locally, reuse an existing child, or use team_spawn. This is separate from team_spawn teammates.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":                   map[string]interface{}{"type": "string", "description": "Optional explicit child session id."},
						"session_id":           map[string]interface{}{"type": "string", "description": "Alias for id."},
						"message":              map[string]interface{}{"type": "string", "description": "Required: the child's initial task prompt. a subagent_spawn call without a task prompt (or its alias goal/task) is rejected instead of creating an empty child session that has no task in context."},
						"goal":                 map[string]interface{}{"type": "string", "description": "Alias for message (subagent_spawn_batch/team_spawn name the same concept goal). Prefer message."},
						"task":                 map[string]interface{}{"type": "string", "description": "Alias for message. Prefer message."},
						"prompt":               map[string]interface{}{"type": "string", "description": "Alias for message."},
						"agent_type":           map[string]interface{}{"type": "string", "description": "Optional portable agent definition (builtin/user/project) whose defaults (read_only, permission_mode, model, provider) fill fields the call left empty; explicit args win. Also accepted as an orchestration role hint for the child agent."},
						"difficulty":           map[string]interface{}{"type": "string", "enum": []string{"easy", "normal", "hard", "expert"}, "description": "Optional task difficulty hint for local child routing."},
						"difficulty_rationale": map[string]interface{}{"type": "string", "description": "Optional short rationale for the selected task difficulty."},
						"task_type": map[string]interface{}{
							"type":        "string",
							"enum":        modelrouting.TaskTypes(),
							"description": "Optional closed-enum task category for routing and audit.",
						},
						"task_subject": map[string]interface{}{
							"type":        "string",
							"description": "Optional audit-only one-line task summary.",
						},
						"provider":               map[string]interface{}{"type": "string", "description": "Optional provider override hint. Runtime policy may deny or ignore it."},
						"model":                  map[string]interface{}{"type": "string", "description": "Optional model hint stored on the child session."},
						"reasoning_effort":       map[string]interface{}{"type": "string", "description": "Optional reasoning effort hint for the child session."},
						"thinking_effort":        map[string]interface{}{"type": "string", "description": "Compatibility alias for reasoning_effort."},
						"permission_mode":        map[string]interface{}{"type": "string", "enum": []string{"default", "accept_edits", "plan", "bypass_permissions", "dont_ask"}, "description": "Optional permission mode for the child agent run. Omit it to inherit the parent session's mode, subject to agent-definition defaults and read_only's conservative plan fallback. Implicit read_only children inherit a bypass_permissions parent while their static write boundary stays enforced. Explicit plan and the plan agent's default are preserved; plan may still require external-directory admission. The parent session mode is the ceiling for the session tree: plan and dont_ask cannot be widened, and bypass_permissions pins approval-asking default/accept_edits children. Other requests wider than the parent mode are blocked by default and pinned back to the parent mode, reported in route_warnings plus a next_action. Set AICLI_AGENTS_ALLOW_PERMISSION_ESCALATION=1 to explicitly allow children to request a wider mode for trusted bounded subtasks. Use bypass_permissions only when the child task is trusted and bounded; otherwise default may wait for approval. Use dont_ask for unattended/CI children that must fail closed (deny instead of prompting)."},
						"completion_requirement": map[string]interface{}{"type": "string", "enum": []string{"none"}, "description": "Optional child completion contract. Ordinary subagent_spawn sessions only support none; use team_spawn for complete_task Team workers."},
						"completionRequirement":  map[string]interface{}{"type": "string", "enum": []string{"none"}, "description": "Compatibility alias for completion_requirement. Ordinary children only support none."},
						"isolation":              map[string]interface{}{"type": "string", "enum": []string{"none", "worktree"}, "description": "Optional workspace isolation for the child. worktree creates a dedicated git worktree under .aicli/agent-worktrees; fails closed with no main-tree fallback."},
						"read_only":              map[string]interface{}{"type": "boolean", "description": runtimepolicy.ReadOnlyChildOptionDescription + spawnAgentReadOnlyPermissionDescription},
						"shell":                  map[string]interface{}{"type": "boolean", "description": "Set false to remove shell-like tools from this child and deny them at execution. Omit or set true to inherit: read_only children can run only read-only commands; writable children get the parent's shell surface. shell only narrows the inherited surface: it cannot add a shell tool the parent policy denies. The parent controls child lifetime; there is no per-child timeout_sec field."},
						"fork_context":           map[string]interface{}{"type": "boolean", "description": "Whether to copy the parent session history into the child session."},
						"fork_turns":             map[string]interface{}{"type": "string", "description": "Optional fork mode: none, all, or a positive integer. Overrides fork_context when provided."},
						"progress_timeout_sec":   map[string]interface{}{"type": "integer", "minimum": 0, "description": "Optional no-progress timeout in seconds; a child without progress for this long is treated as stalled."},
						"approval_timeout_sec":   map[string]interface{}{"type": "integer", "minimum": 0, "description": "Optional approval wait timeout in seconds for child tool approvals."},
						"cancel_grace_sec":       map[string]interface{}{"type": "integer", "minimum": 0, "description": "Optional grace period in seconds before a cancelled child is force-stopped."},
					},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentList,
				Description: "List subagent_spawn child sessions plus durable subagent_spawn_batch batch-task rows for the current root session (the calling session's main-agent tree; the scope is host-derived and cannot be changed by the caller). Running batch tasks are always listed; terminal tasks require include_closed=true. This is separate from team_spawn task progress.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"path_prefix":    map[string]interface{}{"type": "string", "description": "Optional agent path prefix filter inside the caller's tree, for example /root. Batch-task rows carry no agent path and are only included when this filter is absent or covers the whole tree."},
						"include_closed": map[string]interface{}{"type": "boolean", "description": "Whether to include closed/archived child sessions."},
					},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentSend,
				Description: "Deliver a plain message to a subagent_spawn child session mailbox without starting a new turn (idle or busy); the child reads it on its next natural turn. Returns delivered/queued/triggered/duplicate. A closed child returns agent session is closed instead of silently dropping the message. This does not address team_spawn teammates.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"target":     map[string]interface{}{"type": "string", "description": "Target child agent session id or path such as /root/worker."},
						"id":         map[string]interface{}{"type": "string", "description": "Alias for target."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for target."},
						"message":    map[string]interface{}{"type": "string", "description": "Message to deliver."},
					},
					"required": []string{"message"},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentFollowup,
				Description: "Send a follow-up task to a subagent_spawn child session and start a new turn. If the child is busy, the message is queued in its mailbox with trigger_turn=true and a new turn starts automatically when the current run ends (returns queued=true); interrupt=true is not needed. Returns delivered/queued/triggered/duplicate. A closed child returns agent session is closed.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"target":     map[string]interface{}{"type": "string", "description": "Target child agent session id or path such as /root/worker."},
						"id":         map[string]interface{}{"type": "string", "description": "Alias for target."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for target."},
						"message":    map[string]interface{}{"type": "string", "description": "Follow-up task prompt."},
					},
					"required": []string{"message"},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentInput,
				Description: "Send input to an existing subagent_spawn child session. interrupt=true stops the active run (bounded wait) before submitting the prompt. interrupt=false behaves like subagent_followup: an idle child starts a turn immediately, a busy child gets a queued mailbox delivery with trigger_turn=true (queued=true) that starts a turn when the current run ends. Returns delivered/queued/triggered/duplicate. A closed child returns agent session is closed. This does not address team_spawn teammates.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":         map[string]interface{}{"type": "string", "description": "Child agent session id or path such as /root/worker."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for id."},
						"message":    map[string]interface{}{"type": "string", "description": "Prompt to send to the child agent."},
						"interrupt":  map[string]interface{}{"type": "boolean", "description": "Whether to interrupt an active child run before submitting the new prompt."},
					},
					"required": []string{"message"},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentApprove,
				Description: "Approve or deny a pending tool approval request in a subagent_spawn child session. Use this when subagent_wait/subagent_events reports waiting_approval; do not repeatedly wait for the same approval.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":           map[string]interface{}{"type": "string", "description": "Child agent session id or path such as /root/worker."},
						"session_id":   map[string]interface{}{"type": "string", "description": "Alias for id."},
						"request_id":   map[string]interface{}{"type": "string", "description": "Pending approval request id from subagent_wait status or approval_requested event."},
						"allow":        map[string]interface{}{"type": "boolean", "description": "true to approve the child tool call, false to deny it."},
						"patched_args": map[string]interface{}{"type": "object", "description": "Optional replacement tool arguments to use when approving."},
					},
					"required": []string{"request_id", "allow"},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentWait,
				Description: "Wait for subagent_spawn progress or, without ids, for a parent mailbox event. Pass peek=true for one immediate non-blocking snapshot (no wait window, no active-wait budget); omit peek when you intend to block. Batch results include every current snapshot and each ready agent's output once. Consume ready outputs directly. If timed_out, follow next_action and do not immediately repeat the same wait while independent work remains. waiting_approval requires approval handling. obligations[] covers both batch tasks and lightweight child sessions (agent_session rows): a non-terminal row keeps the result pending (never a finalize verdict) and terminal rows join the baseline. Do not use this for team_spawn teammate ids. " + agentguidance.WaitDisciplineText(),
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":          map[string]interface{}{"type": "string", "description": "Child agent session id, agent path such as /root/worker, or a batch task id from a dispatch receipt (a task id resolves to its child session inside your own session scope while the task is running)."},
						"session_id":  map[string]interface{}{"type": "string", "description": "Alias for id."},
						"ids":         map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Child ids or paths. Returns when any becomes ready and reports all current ready/pending ids."},
						"session_ids": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Alias for ids."},
						"after_seq":   map[string]interface{}{"type": "integer", "description": "When no id is provided, wait only for parent mailbox/collab events after this session event sequence."},
						"timeout_ms":  map[string]interface{}{"type": "integer", "description": agentguidance.WaitTimeoutArgText(agentcontrol.DefaultWaitTimeoutMs, agentcontrol.MinWaitTimeoutMs, agentcontrol.MaxWaitTimeoutMs)},
						"peek":        map[string]interface{}{"type": "boolean", "description": "Return one non-blocking snapshot immediately without opening a wait window or consuming the active-wait budget. Use peek only for a cheap readiness check; omit it when you intend to block for completion."},
					},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentEvents,
				Description: "Read collaboration events. With id, reads recent runtime events for a subagent_spawn child session and optionally waits for new events. If the child is waiting_approval, inspect the returned approval_requested event/status instead of polling repeatedly. When count=0 or timed_out, follow next_action and do not immediately re-call with the same id/after_seq; prefer subagent_wait for readiness. Results report latest_seq/has_more/unread_count: when has_more=true, consume the returned events first and only then re-call with after_seq=latest_seq. A repeated read with the same after_seq on a window that did not move returns unchanged=true plus repeat_count — treat it as \"no new events\" and do not re-read that window. Pass view=tool_progress for a token-cheap progress window (tool events plus terminal/approval events; filtered reports how many were dropped). Without id, reads the current parent session mailbox/collab events after after_seq. Do not use this for team_spawn teammate ids such as member-1.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":         map[string]interface{}{"type": "string", "description": "Child agent session id, agent path such as /root/worker, or a batch task id from a dispatch receipt (a task id resolves to its child session inside your own session scope while the task is running). Omit to read parent mailbox/collab events."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for id."},
						"after_seq":  map[string]interface{}{"type": "integer", "description": "Only return events after this sequence number."},
						"limit":      map[string]interface{}{"type": "integer", "description": "Maximum number of events to return."},
						"wait_ms":    map[string]interface{}{"type": "integer", "description": agentguidance.EventsWaitArgText(agentcontrol.MinWaitTimeoutMs, agentcontrol.MaxWaitTimeoutMs)},
						"view":       map[string]interface{}{"type": "string", "enum": []string{AgentEventsViewAll, AgentEventsViewToolProgress}, "description": "Projection of the window: all (default) or tool_progress (tool events plus terminal/approval events)."},
					},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentClose,
				Description: "Stop and close a child agent session, agent path, or a subagent_spawn_batch batch. Closing a parent path also closes its descendant child sessions; closing a batch (batch_id) closes every child session of that batch in one call.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":         map[string]interface{}{"type": "string", "description": "Child agent session id, agent path such as /root/worker, or a subagent_spawn_batch batch id."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for id."},
						"batch_id":   map[string]interface{}{"type": "string", "description": "subagent_spawn_batch batch id from the dispatch receipt; closes every child session of the batch in one call (equivalent to passing the batch id as id)."},
					},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentResume,
				Description: "Recreate an in-memory actor for an existing child agent session.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":         map[string]interface{}{"type": "string", "description": "Child agent session id or path such as /root/worker."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for id."},
					},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentApplyWorktree,
				Description: "Apply a subagent_spawn child's worktree isolation changes into the main repository. Default removes the worktree after apply; set keep=true to preserve it. Call this from the parent after reviewing child output; completion does not auto-apply and a session cannot apply or discard its own worktree. Applies only tracked changes reachable from the isolation branch and, when paths is set, only those paths (the rest are reported as skipped_paths); unrelated main-tree paths are never touched, branch-side deletions are reported as deferred_deletions instead of being applied, and local main-tree changes in the applied paths are refused unless force=true.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":         map[string]interface{}{"type": "string", "description": "Child agent session id or path such as /root/worker."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for id."},
						"paths":      map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Optional relative paths to apply. Empty applies all tracked changes from the isolation branch."},
						"keep":       map[string]interface{}{"type": "boolean", "description": "When true, keep the worktree after apply (default false removes it)."},
						"force":      map[string]interface{}{"type": "boolean", "description": "When true, overwrite local main-tree changes in the applied paths. Default false refuses the apply and returns conflicts plus next_action instead of losing local edits."},
					},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentDiscardWorktree,
				Description: "Discard a subagent_spawn child's worktree isolation without applying changes to the main repository. Use when rejecting isolated work; only the parent/orchestrator can discard a child's worktree (a session cannot discard its own), and subagent_close also cleans up remaining worktrees.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":         map[string]interface{}{"type": "string", "description": "Child agent session id or path such as /root/worker."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for id."},
					},
				},
			},
		))
	}
	if b.AgentSessions != nil {
		definitions = append(definitions,
			types.ToolDefinition{
				Name:        ToolSubagentSpawn,
				Description: "Create a child session for bounded, independent work that can run in parallel and whose result is needed. Required: message — the child's initial task prompt (aliases: goal, task). A call without a task prompt is rejected instead of creating an empty child session. Unsupported arguments (for example tools_whitelist) are rejected. Use read_only for the write boundary; read_only does not remove shell. Set shell=false only when the child must have no shell at all. Child lifetime is parent-controlled: there is no timeout_sec, use subagent_close/subagent_cancel to converge. Avoid delegation when the parent can finish the same work with fewer calls. Depth limit errors are not retryable: complete locally, reuse an existing child, or use team_spawn. This is separate from team_spawn teammates.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":                   map[string]interface{}{"type": "string", "description": "Optional explicit child session id."},
						"session_id":           map[string]interface{}{"type": "string", "description": "Alias for id."},
						"message":              map[string]interface{}{"type": "string", "description": "Required: the child's initial task prompt. a subagent_spawn call without a task prompt (or its alias goal/task) is rejected instead of creating an empty child session that has no task in context."},
						"goal":                 map[string]interface{}{"type": "string", "description": "Alias for message (subagent_spawn_batch/team_spawn name the same concept goal). Prefer message."},
						"task":                 map[string]interface{}{"type": "string", "description": "Alias for message. Prefer message."},
						"prompt":               map[string]interface{}{"type": "string", "description": "Alias for message."},
						"agent_type":           map[string]interface{}{"type": "string", "description": "Optional portable agent definition (builtin/user/project) whose defaults (read_only, permission_mode, model, provider) fill fields the call left empty; explicit args win. Also accepted as an orchestration role hint for the child agent."},
						"difficulty":           map[string]interface{}{"type": "string", "enum": []string{"easy", "normal", "hard", "expert"}, "description": "Optional task difficulty hint for local child routing."},
						"difficulty_rationale": map[string]interface{}{"type": "string", "description": "Optional short rationale for the selected task difficulty."},
						"task_type": map[string]interface{}{
							"type":        "string",
							"enum":        modelrouting.TaskTypes(),
							"description": "Optional closed-enum task category for routing and audit.",
						},
						"task_subject": map[string]interface{}{
							"type":        "string",
							"description": "Optional audit-only one-line task summary.",
						},
						"provider":               map[string]interface{}{"type": "string", "description": "Optional provider override hint. Runtime policy may deny or ignore it."},
						"model":                  map[string]interface{}{"type": "string", "description": "Optional model hint stored on the child session."},
						"reasoning_effort":       map[string]interface{}{"type": "string", "description": "Optional reasoning effort hint for the child session."},
						"thinking_effort":        map[string]interface{}{"type": "string", "description": "Compatibility alias for reasoning_effort."},
						"permission_mode":        map[string]interface{}{"type": "string", "enum": []string{"default", "accept_edits", "plan", "bypass_permissions", "dont_ask"}, "description": "Optional permission mode for the child agent run. Omit it to inherit the parent session's mode, subject to agent-definition defaults and read_only's conservative plan fallback. Implicit read_only children inherit a bypass_permissions parent while their static write boundary stays enforced. Explicit plan and the plan agent's default are preserved; plan may still require external-directory admission. The parent session mode is the ceiling for the session tree: plan and dont_ask cannot be widened, and bypass_permissions pins approval-asking default/accept_edits children. Other requests wider than the parent mode are blocked by default and pinned back to the parent mode, reported in route_warnings plus a next_action. Set AICLI_AGENTS_ALLOW_PERMISSION_ESCALATION=1 to explicitly allow children to request a wider mode for trusted bounded subtasks. Use bypass_permissions only when the child task is trusted and bounded; otherwise default may wait for approval. Use dont_ask for unattended/CI children that must fail closed (deny instead of prompting)."},
						"completion_requirement": map[string]interface{}{"type": "string", "enum": []string{"none"}, "description": "Optional child completion contract. Ordinary subagent_spawn sessions only support none; use team_spawn for complete_task Team workers."},
						"completionRequirement":  map[string]interface{}{"type": "string", "enum": []string{"none"}, "description": "Compatibility alias for completion_requirement. Ordinary children only support none."},
						"isolation":              map[string]interface{}{"type": "string", "enum": []string{"none", "worktree"}, "description": "Optional workspace isolation for the child. worktree creates a dedicated git worktree under .aicli/agent-worktrees; fails closed with no main-tree fallback."},
						"read_only":              map[string]interface{}{"type": "boolean", "description": runtimepolicy.ReadOnlyChildOptionDescription + spawnAgentReadOnlyPermissionDescription},
						"shell":                  map[string]interface{}{"type": "boolean", "description": "Set false to remove shell-like tools from this child and deny them at execution. Omit or set true to inherit: read_only children can run only read-only commands; writable children get the parent's shell surface. shell only narrows the inherited surface: it cannot add a shell tool the parent policy denies. The parent controls child lifetime; there is no per-child timeout_sec field."},
						"fork_context":           map[string]interface{}{"type": "boolean", "description": "Whether to copy the parent session history into the child session."},
						"fork_turns":             map[string]interface{}{"type": "string", "description": "Optional fork mode: none, all, or a positive integer. Overrides fork_context when provided."},
						"progress_timeout_sec":   map[string]interface{}{"type": "integer", "minimum": 0, "description": "Optional no-progress timeout in seconds; a child without progress for this long is treated as stalled."},
						"approval_timeout_sec":   map[string]interface{}{"type": "integer", "minimum": 0, "description": "Optional approval wait timeout in seconds for child tool approvals."},
						"cancel_grace_sec":       map[string]interface{}{"type": "integer", "minimum": 0, "description": "Optional grace period in seconds before a cancelled child is force-stopped."},
					},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentList,
				Description: "List subagent_spawn child sessions plus durable subagent_spawn_batch batch-task rows for the current root session (the calling session's main-agent tree; the scope is host-derived and cannot be changed by the caller). Running batch tasks are always listed; terminal tasks require include_closed=true. This is separate from team_spawn task progress.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"path_prefix":    map[string]interface{}{"type": "string", "description": "Optional agent path prefix filter inside the caller's tree, for example /root. Batch-task rows carry no agent path and are only included when this filter is absent or covers the whole tree."},
						"include_closed": map[string]interface{}{"type": "boolean", "description": "Whether to include closed/archived child sessions."},
					},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentSend,
				Description: "Deliver a plain message to a subagent_spawn child session mailbox without starting a new turn (idle or busy); the child reads it on its next natural turn. Returns delivered/queued/triggered/duplicate. A closed child returns agent session is closed instead of silently dropping the message. This does not address team_spawn teammates.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"target":     map[string]interface{}{"type": "string", "description": "Target child agent session id or path such as /root/worker."},
						"id":         map[string]interface{}{"type": "string", "description": "Alias for target."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for target."},
						"message":    map[string]interface{}{"type": "string", "description": "Message to deliver."},
					},
					"required": []string{"message"},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentFollowup,
				Description: "Send a follow-up task to a subagent_spawn child session and start a new turn. If the child is busy, the message is queued in its mailbox with trigger_turn=true and a new turn starts automatically when the current run ends (returns queued=true); interrupt=true is not needed. Returns delivered/queued/triggered/duplicate. A closed child returns agent session is closed.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"target":     map[string]interface{}{"type": "string", "description": "Target child agent session id or path such as /root/worker."},
						"id":         map[string]interface{}{"type": "string", "description": "Alias for target."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for target."},
						"message":    map[string]interface{}{"type": "string", "description": "Follow-up task prompt."},
					},
					"required": []string{"message"},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentInput,
				Description: "Send input to an existing subagent_spawn child session. interrupt=true stops the active run (bounded wait) before submitting the prompt. interrupt=false behaves like subagent_followup: an idle child starts a turn immediately, a busy child gets a queued mailbox delivery with trigger_turn=true (queued=true) that starts a turn when the current run ends. Returns delivered/queued/triggered/duplicate. A closed child returns agent session is closed. This does not address team_spawn teammates.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":         map[string]interface{}{"type": "string", "description": "Child agent session id or path such as /root/worker."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for id."},
						"message":    map[string]interface{}{"type": "string", "description": "Prompt to send to the child agent."},
						"interrupt":  map[string]interface{}{"type": "boolean", "description": "Whether to interrupt an active child run before submitting the new prompt."},
					},
					"required": []string{"message"},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentApprove,
				Description: "Approve or deny a pending tool approval request in a subagent_spawn child session. Use this when subagent_wait/subagent_events reports waiting_approval; do not repeatedly wait for the same approval.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":           map[string]interface{}{"type": "string", "description": "Child agent session id or path such as /root/worker."},
						"session_id":   map[string]interface{}{"type": "string", "description": "Alias for id."},
						"request_id":   map[string]interface{}{"type": "string", "description": "Pending approval request id from subagent_wait status or approval_requested event."},
						"allow":        map[string]interface{}{"type": "boolean", "description": "true to approve the child tool call, false to deny it."},
						"patched_args": map[string]interface{}{"type": "object", "description": "Optional replacement tool arguments to use when approving."},
					},
					"required": []string{"request_id", "allow"},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentWait,
				Description: "Wait for subagent_spawn children to become idle, blocked, failed, or waiting_approval. Pass peek=true for one immediate non-blocking snapshot (no wait window, no active-wait budget); omit peek when you intend to block. Batch results include every current snapshot and each ready output once. Consume ready outputs directly. If timed_out, follow next_action and do not immediately repeat the same wait while independent work remains. obligations[] covers both batch tasks and lightweight child sessions (agent_session rows): a non-terminal row keeps the result pending (never a finalize verdict) and terminal rows join the baseline. Use team_wait for team_spawn teammates. " + agentguidance.WaitDisciplineText(),
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":          map[string]interface{}{"type": "string", "description": "Child agent session id, agent path such as /root/worker, or a batch task id from a dispatch receipt (a task id resolves to its child session inside your own session scope while the task is running)."},
						"session_id":  map[string]interface{}{"type": "string", "description": "Alias for id."},
						"ids":         map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Child ids or paths. Returns when any becomes ready and reports all current ready/pending ids."},
						"session_ids": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Alias for ids."},
						"timeout_ms":  map[string]interface{}{"type": "integer", "description": agentguidance.WaitTimeoutArgText(agentcontrol.DefaultWaitTimeoutMs, agentcontrol.MinWaitTimeoutMs, agentcontrol.MaxWaitTimeoutMs)},
						"peek":        map[string]interface{}{"type": "boolean", "description": "Return one non-blocking snapshot immediately without opening a wait window or consuming the active-wait budget. Use peek only for a cheap readiness check; omit it when you intend to block for completion."},
					},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentEvents,
				Description: "Read collaboration events. With id, reads recent runtime events for a subagent_spawn child session and optionally waits for new events. If the child is waiting_approval, inspect the returned approval_requested event/status instead of polling repeatedly. When count=0 or timed_out, follow next_action and do not immediately re-call with the same id/after_seq; prefer subagent_wait for readiness. Results report latest_seq/has_more/unread_count: when has_more=true, consume the returned events first and only then re-call with after_seq=latest_seq. A repeated read with the same after_seq on a window that did not move returns unchanged=true plus repeat_count — treat it as \"no new events\" and do not re-read that window. Pass view=tool_progress for a token-cheap progress window (tool events plus terminal/approval events; filtered reports how many were dropped). Without id, reads the current parent session mailbox/collab events after after_seq. Do not use this for team_spawn teammate ids such as member-1; call team_wait with the team_spawn team_id for team lifecycle events.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":         map[string]interface{}{"type": "string", "description": "Child agent session id, agent path such as /root/worker, or a batch task id from a dispatch receipt (a task id resolves to its child session inside your own session scope while the task is running). Omit to read parent mailbox/collab events."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for id."},
						"after_seq":  map[string]interface{}{"type": "integer", "description": "Only return events after this sequence number."},
						"limit":      map[string]interface{}{"type": "integer", "description": "Maximum number of events to return."},
						"wait_ms":    map[string]interface{}{"type": "integer", "description": agentguidance.EventsWaitArgText(agentcontrol.MinWaitTimeoutMs, agentcontrol.MaxWaitTimeoutMs)},
						"view":       map[string]interface{}{"type": "string", "enum": []string{AgentEventsViewAll, AgentEventsViewToolProgress}, "description": "Projection of the window: all (default) or tool_progress (tool events plus terminal/approval events)."},
					},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentClose,
				Description: "Stop and close a child agent session, agent path, or a subagent_spawn_batch batch. Closing a parent path also closes its descendant child sessions; closing a batch (batch_id) closes every child session of that batch in one call.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":         map[string]interface{}{"type": "string", "description": "Child agent session id, agent path such as /root/worker, or a subagent_spawn_batch batch id."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for id."},
						"batch_id":   map[string]interface{}{"type": "string", "description": "subagent_spawn_batch batch id from the dispatch receipt; closes every child session of the batch in one call (equivalent to passing the batch id as id)."},
					},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentResume,
				Description: "Recreate an in-memory actor for an existing child agent session.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":         map[string]interface{}{"type": "string", "description": "Child agent session id or path such as /root/worker."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for id."},
					},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentApplyWorktree,
				Description: "Apply a subagent_spawn child's worktree isolation changes into the main repository. Default removes the worktree after apply; set keep=true to preserve it. Call this from the parent after reviewing child output; completion does not auto-apply. Applies only tracked changes reachable from the isolation branch and, when paths is set, only those paths (the rest are reported as skipped_paths); refuses to overwrite local main-tree changes unless force=true.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":         map[string]interface{}{"type": "string", "description": "Child agent session id or path such as /root/worker."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for id."},
						"paths":      map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Optional relative paths to apply. Empty applies all tracked changes from the isolation branch."},
						"keep":       map[string]interface{}{"type": "boolean", "description": "When true, keep the worktree after apply (default false removes it)."},
						"force":      map[string]interface{}{"type": "boolean", "description": "When true, overwrite local main-tree changes in the applied paths. Default false refuses the apply and returns conflicts plus next_action instead of losing local edits."},
					},
				},
			},
			types.ToolDefinition{
				Name:        ToolSubagentDiscardWorktree,
				Description: "Discard a subagent_spawn child's worktree isolation without applying changes to the main repository. Use when rejecting isolated work; subagent_close also cleans up remaining worktrees.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":         map[string]interface{}{"type": "string", "description": "Child agent session id or path such as /root/worker."},
						"session_id": map[string]interface{}{"type": "string", "description": "Alias for id."},
					},
				},
			},
		)
	}
	if b == nil || b.TeamStore == nil {
		return withBrokerSourceDefinitions(definitions)
	}
	reportOutcomeSchema := team.TaskOutcomeContractSchemaFor(team.TaskOutcomeDone, team.TaskOutcomeFailed, team.TaskOutcomeBlocked, team.TaskOutcomeHandoff)
	reportOutcomeProperties, _ := reportOutcomeSchema["properties"].(map[string]interface{})
	blockOutcomeSchema := team.TaskOutcomeContractSchemaFor(team.TaskOutcomeBlocked, team.TaskOutcomeHandoff)
	blockOutcomeProperties, _ := blockOutcomeSchema["properties"].(map[string]interface{})
	definitions = append(definitions,
		types.ToolDefinition{
			Name:        ToolTeamSpawn,
			Description: "Create or reuse a legacy Team with optional teammates and tasks. Use when the user asks to spin up a team or delegate work to multiple agents. If auto_start is true, this requests host Team lifecycle synchronization; it does not prove that workers are ready or executing. Check start_result.status and capabilities in the receipt, and use team_wait to observe persisted state when lifecycle synchronization was requested.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"team_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional explicit team id. If provided and exists, defaults to reuse unless allow_existing is false.",
					},
					"workspace_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional workspace id for the team.",
					},
					"lead_session_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional lead session id for the team.",
					},
					"strategy": map[string]interface{}{
						"type":        "string",
						"description": "Optional scheduling strategy label.",
					},
					"status": map[string]interface{}{
						"type":        "string",
						"description": "Optional team status: active, paused, done, failed, partially_completed, canceled. Defaults to active.",
					},
					"max_teammates": map[string]interface{}{
						"type":        "integer",
						"description": "Optional maximum concurrent teammates.",
					},
					"max_writers": map[string]interface{}{
						"type":        "integer",
						"description": "Optional maximum concurrent writers (tasks with write paths).",
					},
					"allow_existing": map[string]interface{}{
						"type":        "boolean",
						"description": "Whether to reuse an existing team_id if present. Defaults to true.",
					},
					"auto_start": map[string]interface{}{
						"type":        "boolean",
						"description": "Whether to request host synchronization of the legacy Team lifecycle. Defaults to true. A lifecycle_sync_requested status is not proof that a worker is ready or executing; unavailable means no lifecycle trigger was issued. Check the structured start_result.",
					},
					"teammates": map[string]interface{}{
						"type": "array",
						"items": map[string]interface{}{
							"type": "object",
							"properties": map[string]interface{}{
								"id": map[string]interface{}{
									"type":        "string",
									"description": "Optional teammate id (stable).",
								},
								"name": map[string]interface{}{
									"type":        "string",
									"description": "Human-friendly teammate name.",
								},
								"profile": map[string]interface{}{
									"type":        "string",
									"description": "Optional profile id to use for this teammate.",
								},
								"session_id": map[string]interface{}{
									"type":        "string",
									"description": "Optional session id; needed for active execution.",
								},
								"state": map[string]interface{}{
									"type":        "string",
									"description": "Initial state: idle, busy, blocked, offline. Defaults to idle.",
								},
								"capabilities": map[string]interface{}{
									"type":  "array",
									"items": map[string]interface{}{"type": "string"},
								},
							},
						},
					},
					"tasks": map[string]interface{}{
						"type": "array",
						"items": map[string]interface{}{
							"type": "object",
							"properties": map[string]interface{}{
								"id": map[string]interface{}{
									"type":        "string",
									"description": "Optional stable task id.",
								},
								"title": map[string]interface{}{
									"type":        "string",
									"description": "Task title.",
								},
								"goal": map[string]interface{}{
									"type":        "string",
									"description": "Task goal or objective.",
								},
								"difficulty": map[string]interface{}{
									"type":        "string",
									"enum":        []string{"easy", "normal", "hard", "expert"},
									"description": "Optional local routing/audit metadata. When routing is enabled, difficulty may affect this teammate task's provider/model/reasoning through local policy; task payloads cannot directly set provider, model, permission mode, or tool policy.",
								},
								"difficulty_rationale": map[string]interface{}{
									"type":        "string",
									"description": "Optional short rationale for the selected task difficulty.",
								},
								"task_type": map[string]interface{}{
									"type":        "string",
									"enum":        modelrouting.TaskTypes(),
									"description": "Optional closed-enum task category for local routing (replaces the routing role axis). The runtime floors difficulty by category and records it in the route audit.",
								},
								"task_subject": map[string]interface{}{
									"type":        "string",
									"description": "Optional one-line description of what this task touches. Audit-only: never used for routing maps.",
								},
								"inputs": map[string]interface{}{
									"type":  "array",
									"items": map[string]interface{}{"type": "string"},
								},
								"read_paths": map[string]interface{}{
									"type":  "array",
									"items": map[string]interface{}{"type": "string"},
								},
								"write_paths": map[string]interface{}{
									"type":  "array",
									"items": map[string]interface{}{"type": "string"},
								},
								"deliverables": map[string]interface{}{
									"type":  "array",
									"items": map[string]interface{}{"type": "string"},
								},
								"priority": map[string]interface{}{
									"type":        "integer",
									"description": "Optional priority (higher is more important).",
								},
								"assignee": map[string]interface{}{
									"type":        "string",
									"description": "Optional teammate id to assign.",
								},
								"depends_on": map[string]interface{}{
									"type":        "array",
									"items":       map[string]interface{}{"type": "string"},
									"description": "Optional list of task ids this task depends on.",
								},
							},
						},
					},
				},
			},
		},
		types.ToolDefinition{
			Name:        ToolTeamWait,
			Description: "Wait for a team_spawn run for one bounded observation window and return recent persisted team lifecycle events. For continuation, pass the returned next_cursor back as after_seq; latest_seq is only the durable Team high-water mark and may be beyond the returned event page, so never use latest_seq as the continuation cursor. A timeout only ends this observation and never marks the Team failed. Team terminal state and summary state are independent: show a final summary only when summary_state=ready; report pending/failed separately, and do not offer summary retry unless a supported action is exposed. Use this after team_spawn auto_start=true instead of subagent_wait/subagent_events; those are only for subagent_spawn child sessions. " + agentguidance.WaitDisciplineText(),
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"team_id": map[string]interface{}{
						"type":        "string",
						"description": "Team id returned by team_spawn. If omitted, defaults to the current active team run when one is bound in context.",
					},
					"after_seq": map[string]interface{}{
						"type":        "integer",
						"description": "Non-negative Team-local sequence; only include persisted team events after it. On continuation, pass the previous result's next_cursor; latest_seq is a high-water mark and may skip events if used here.",
					},
					"timeout_ms": map[string]interface{}{
						"type":        "integer",
						"description": agentguidance.WaitTimeoutArgText(agentcontrol.DefaultWaitTimeoutMs, agentcontrol.MinWaitTimeoutMs, agentcontrol.MaxWaitTimeoutMs),
					},
					"limit": map[string]interface{}{
						"type":        "integer",
						"description": "Maximum recent team events to return. Defaults to 24.",
					},
					"require_summary": map[string]interface{}{
						"type":        "boolean",
						"description": "Whether a done team should wait for team.summary. Defaults to true when a lead planner is configured, otherwise false.",
					},
				},
			},
		},
		types.ToolDefinition{
			Name:        ToolTeamSend,
			Description: describeRequiresActiveTeamRun("Send a direct or broadcast mailbox message within the current team."),
			Metadata:    metadataRequiresActiveTeamRun(nil),
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"team_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional team id override; must match the current run when present.",
					},
					"to_agent": map[string]interface{}{
						"type":        "string",
						"description": "Recipient agent id. Use * to broadcast.",
					},
					"kind": map[string]interface{}{
						"type":        "string",
						"description": "Message kind such as info, question, warning, or done.",
					},
					"body": map[string]interface{}{
						"type":        "string",
						"description": "Message body.",
					},
					"task_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional related task id.",
					},
					"metadata": map[string]interface{}{
						"type":                 "object",
						"additionalProperties": true,
					},
				},
				"required": []string{"body"},
			},
		},
		types.ToolDefinition{
			Name:        ToolTeamMailbox,
			Description: describeRequiresActiveTeamRun("Read unread mailbox context for the current teammate, including broadcast messages."),
			Metadata:    metadataRequiresActiveTeamRun(nil),
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"team_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional team id override; must match the current run when present.",
					},
					"agent_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional teammate id override.",
					},
					"limit": map[string]interface{}{
						"type":        "integer",
						"description": "Maximum unread messages to summarize.",
					},
					"mark_read": map[string]interface{}{
						"type":        "boolean",
						"description": "Whether to mark returned messages as read. Defaults to true.",
					},
				},
			},
		},
		types.ToolDefinition{
			Name:        ToolTeamTaskSpec,
			Description: describeRequiresActiveTeamRun("Read the current task specification for the team run."),
			Metadata:    metadataRequiresActiveTeamRun(nil),
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"team_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional team id override; must match the current run when present.",
					},
					"task_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional task id override; defaults to the current run task.",
					},
				},
			},
		},
		types.ToolDefinition{
			Name:        ToolTeamTaskContext,
			Description: describeRequiresActiveTeamRun("Read the current task specification plus richer team context for the active task."),
			Metadata:    metadataRequiresActiveTeamRun(nil),
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"team_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional team id override; must match the current run when present.",
					},
					"task_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional task id override; defaults to the current run task.",
					},
					"include_dependencies": map[string]interface{}{
						"type":        "boolean",
						"description": "Whether to include dependency and dependent task ids. Defaults to true.",
					},
					"include_mailbox": map[string]interface{}{
						"type":        "boolean",
						"description": "Whether to include an unread mailbox digest for the current teammate. Defaults to true.",
					},
					"mailbox_limit": map[string]interface{}{
						"type":        "integer",
						"description": "Maximum unread mailbox messages to summarize when mailbox context is included.",
					},
					"mark_read": map[string]interface{}{
						"type":        "boolean",
						"description": "Whether mailbox messages included in the context should be marked read. Defaults to true.",
					},
					"context_budget": map[string]interface{}{
						"type":        "integer",
						"description": "Budget hint passed to the team context builder.",
					},
				},
			},
		},
		types.ToolDefinition{
			Name:        ToolTeamTaskReport,
			Description: describeRequiresActiveTeamRun("Report a structured done, failed, blocked, or handoff outcome for the current team task."),
			Metadata: metadataRequiresActiveTeamRun(map[string]interface{}{
				"canonical": true,
				"replaces":  []string{ToolTeamTaskBlock},
			}),
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"team_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional team id override; must match the current run when present.",
					},
					"task_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional task id override; defaults to the current run task.",
					},
					"task_status":   reportOutcomeProperties["task_status"],
					"summary":       reportOutcomeProperties["summary"],
					"blocker":       reportOutcomeProperties["blocker"],
					"handoff_to":    reportOutcomeProperties["handoff_to"],
					"fencing_token": reportOutcomeProperties["fencing_token"],
					"result_ref": map[string]interface{}{
						"type":        "string",
						"description": "Optional result reference stored on the task for done or failed outcomes.",
					},
					"notify_lead": map[string]interface{}{
						"type":        "boolean",
						"description": "Whether blocked or handoff outcomes should notify the lead or handoff recipient. Defaults to true.",
					},
					"auto_replan": map[string]interface{}{
						"type":        "boolean",
						"description": "Whether blocked outcomes should invoke the lead planner. Defaults to true unless handing off to a non-lead recipient.",
					},
				},
				"required": []string{"task_status", "summary"},
			},
		},
		types.ToolDefinition{
			Name:        ToolTeamTaskBlock,
			Description: describeRequiresActiveTeamRun("Compatibility alias for team_task_report when reporting blocked or handoff outcomes."),
			Metadata: metadataRequiresActiveTeamRun(map[string]interface{}{
				"compatibility_alias": true,
				"canonical_tool":      ToolTeamTaskReport,
			}),
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"team_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional team id override; must match the current run when present.",
					},
					"task_id": map[string]interface{}{
						"type":        "string",
						"description": "Optional task id override; defaults to the current run task.",
					},
					"summary": map[string]interface{}{
						"type":        "string",
						"description": "Outcome summary. Legacy shorthand when no structured status fields are provided.",
					},
					"task_status":   blockOutcomeProperties["task_status"],
					"blocker":       blockOutcomeProperties["blocker"],
					"handoff_to":    blockOutcomeProperties["handoff_to"],
					"fencing_token": blockOutcomeProperties["fencing_token"],
					"notify_lead": map[string]interface{}{
						"type":        "boolean",
						"description": "Whether to send a mailbox message to the lead or handoff target. Defaults to true.",
					},
					"auto_replan": map[string]interface{}{
						"type":        "boolean",
						"description": "Whether to invoke the lead planner for follow-up tasks. Defaults to true unless handing off to a non-lead recipient.",
					},
				},
			},
		},
	)
	return withBrokerSourceDefinitions(definitions)
}

// Execute runs a broker tool without an originating tool call id.
func (b *Broker) Execute(ctx context.Context, sessionID, toolName string, args map[string]interface{}) (interface{}, map[string]interface{}, error) {
	result, metadata, err := b.execute(ctx, sessionID, toolName, args, "")
	if err == nil {
		metadata = annotateIgnoredBrokerToolArgs(toolName, args, metadata)
	}
	return result, withBrokerSourceMetadata(metadata), classifyBrokerExecutionError(toolName, err)
}

// ExecuteToolCall runs a broker tool for a concrete tool call.
func (b *Broker) ExecuteToolCall(ctx context.Context, sessionID string, call types.ToolCall) (interface{}, map[string]interface{}, error) {
	result, metadata, err := b.execute(ctx, sessionID, call.Name, call.Args, call.ID)
	if err == nil {
		metadata = annotateIgnoredBrokerToolArgs(call.Name, call.Args, metadata)
	}
	return result, withBrokerSourceMetadata(metadata), classifyBrokerExecutionError(call.Name, err)
}

func classifyBrokerExecutionError(toolName string, err error) error {
	if err == nil {
		return nil
	}
	var runtimeErr *runtimeerrors.RuntimeError
	if stderrors.As(err, &runtimeErr) {
		return err
	}
	lower := strings.ToLower(strings.TrimSpace(err.Error()))
	code := runtimeerrors.ErrToolBrokerFailure
	switch {
	case strings.Contains(lower, "session already exists"):
		code = runtimeerrors.ErrAgentAlreadyExists
	case strings.Contains(lower, "session is busy"):
		code = runtimeerrors.ErrAgentBusy
	case strings.Contains(lower, "session run was superseded"):
		// The approval/question target run is gone (interrupted, replaced by a
		// newer turn, or its session already terminal). This is a lifecycle
		// conflict, not a broker malfunction: keep the generic
		// TOOL_BROKER_FAILURE bucket for real broker failures only.
		code = runtimeerrors.ErrAgentRunSuperseded
	case strings.Contains(lower, "agent session reference not found"),
		strings.Contains(lower, "unknown agent session reference"),
		strings.Contains(lower, "agent session not found"):
		code = runtimeerrors.ErrAgentSessionNotFound
	case strings.Contains(lower, "session not found"):
		// The acting session's own record is missing (deleted, expired, or
		// never persisted). Keep this ahead of the generic "not found" branch
		// so raw store text cannot be mislabeled as TOOL_PATH_NOT_FOUND.
		code = runtimeerrors.ErrSessionNotFound
	case strings.Contains(lower, "notification") && (strings.Contains(lower, "not found") || strings.Contains(lower, "load notification")):
		// A supervision notification that cannot be loaded (stale or
		// fabricated id, or a row from another host's scope) is an args/scope
		// problem, not a broker malfunction. Keep this case ahead of the
		// generic "not found" branch so the model sees a retryable input error
		// instead of TOOL_BROKER_FAILURE. The message also tells it to re-read
		// supervision_snapshot for a live notification_id.
		code = runtimeerrors.ErrToolInvalidArgs
	case strings.Contains(lower, "sqlite3: interrupted"),
		strings.Contains(lower, "database operation interrupted"):
		code = runtimeerrors.ErrStreamInterrupted
	case strings.Contains(lower, "not found"):
		code = runtimeerrors.ErrToolPathNotFound
	case strings.Contains(lower, "required"), strings.Contains(lower, "invalid "), strings.Contains(lower, "unknown broker tool"):
		code = runtimeerrors.ErrToolInvalidArgs
	}
	return runtimeerrors.WrapWithContext(code, "broker tool execution failed", err, map[string]interface{}{
		"tool": strings.TrimSpace(toolName),
	})
}

func brokerIntArg(value interface{}) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int32:
		return int(typed)
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	default:
		return 0
	}
}

func decorateBackgroundTaskResult(job background.Job) BackgroundTaskResult {
	result := BackgroundTaskResult{
		JobID: job.ID, Status: string(job.Status), Message: job.Message, RestartPolicy: job.RestartPolicy,
	}
	if origin := background.JobOriginFromMetadata(job.Metadata); origin.FinalizationPolicy != "" {
		result.FinalizationPolicy = background.JobFinalizationPolicy(origin.FinalizationPolicy)
		result.ParentTurnID = origin.ParentTurnID
		result.ParentEpisodeID = origin.ParentEpisodeID
	}
	if value, ok := job.Metadata["launch_state"].(string); ok {
		result.LaunchState = value
	}
	if value, ok := job.Metadata["healthcheck_state"].(string); ok {
		result.HealthcheckState = value
	}
	if value, ok := job.Metadata["startup_probe"].(string); ok {
		result.StartupProbe = value
	}
	result.StartupGraceMs = int64(brokerIntArg(job.Metadata["startup_grace_ms"]))
	if alreadyOpen, _ := job.Metadata["already_open"].(bool); alreadyOpen {
		// 幂等复用要显式可见：调用方据此确认"新进程未启动、这是既有会话"。
		result.AlreadyOpen = true
		if strings.TrimSpace(result.Message) == "" {
			result.Message = "reused the live interactive session for this command; the job_id above is the running session"
		}
	}
	return result
}

// execute runs a broker tool.
func (b *Broker) execute(ctx context.Context, sessionID, toolName string, args map[string]interface{}, toolCallID string) (interface{}, map[string]interface{}, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	args = toolargs.Normalize(args)
	if err := validateBrokerToolArgKinds(toolName, args); err != nil {
		return nil, nil, err
	}
	handleAliases, err := b.loadSessionHandleAliases(ctx, sessionID)
	if err != nil {
		return nil, nil, err
	}
	switch normalizeToolName(toolName) {
	case ToolAskUserQuestion:
		if b.UserInput == nil {
			return nil, nil, fmt.Errorf("user input handler is not configured")
		}
		request := AskUserQuestionArgs{}
		if value, ok := args["prompt"].(string); ok {
			request.Prompt = strings.TrimSpace(value)
		}
		if request.Prompt == "" {
			return nil, nil, fmt.Errorf("prompt is required")
		}
		request.Required = true
		if value, ok := args["required"].(bool); ok {
			request.Required = value
		}
		if raw, ok := args["suggestions"]; ok {
			switch items := raw.(type) {
			case []string:
				request.Suggestions = append([]string(nil), items...)
			case []interface{}:
				for _, item := range items {
					if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
						request.Suggestions = append(request.Suggestions, strings.TrimSpace(text))
					}
				}
			}
		}
		questionID := deterministicQuestionID(toolCallID, request)
		answer, err := b.UserInput.AskUserQuestion(ctx, UserQuestionRequest{
			ID:          questionID,
			SessionID:   sessionID,
			ToolCallID:  strings.TrimSpace(toolCallID),
			Prompt:      request.Prompt,
			Suggestions: request.Suggestions,
			Required:    request.Required,
			CreatedAt:   time.Now().UTC(),
		})
		if err != nil {
			return nil, nil, err
		}
		return AskUserQuestionResult{QuestionID: questionID, Answer: answer}, map[string]interface{}{
			toolresult.MetadataKey: toolresult.KindStructured,
		}, nil

	case ToolPlanEnter:
		if b.PlanMode == nil {
			return nil, nil, fmt.Errorf("plan mode controller is not configured")
		}
		primaryPath, extraPaths := planPathArgs(args)
		req := EnterPlanModeArgs{PlanPath: primaryPath, PlanWritePaths: extraPaths, Source: "model"}
		result, err := b.PlanMode.EnterPlanMode(ctx, sessionID, req)
		if err != nil {
			return nil, nil, err
		}
		meta := map[string]interface{}{
			toolresult.MetadataKey: toolresult.KindStructured,
		}
		if result != nil {
			meta["active"] = result.Active
			meta["permission_mode"] = result.PermissionMode
			meta["plan_path"] = result.PlanPath
		}
		return result, meta, nil

	case ToolPlanExit:
		if b.PlanMode == nil {
			return nil, nil, fmt.Errorf("plan mode controller is not configured")
		}
		req := ExitPlanModeArgs{}
		if value, ok := args["decision"].(string); ok {
			req.Decision = strings.TrimSpace(value)
		}
		if value, ok := args["notes"].(string); ok {
			req.Notes = strings.TrimSpace(value)
		}
		if req.Decision == "" {
			return nil, nil, fmt.Errorf("decision is required (approve|request_changes|quit)")
		}
		// The broker is the model-facing path: tag the decision author so the
		// host can keep approve/quit user-gated.
		req.Source = "model"
		result, err := b.PlanMode.ExitPlanMode(ctx, sessionID, req)
		if err != nil {
			return nil, nil, err
		}
		meta := map[string]interface{}{
			toolresult.MetadataKey: toolresult.KindStructured,
		}
		if result != nil {
			meta["active"] = result.Active
			meta["permission_mode"] = result.PermissionMode
			meta["exit_decision"] = result.ExitDecision
			meta["pending_exit_request"] = result.PendingExitRequest
			if result.ExitSource != "" {
				meta["exit_source"] = result.ExitSource
			}
		}
		return result, meta, nil

	case ToolPlanReview:
		if b.PlanReview == nil {
			return nil, nil, fmt.Errorf("plan review controller is not configured")
		}
		req := PlanReviewArgs{}
		if value, ok := args["plan_id"].(string); ok {
			req.PlanID = strings.TrimSpace(value)
		}
		if value, ok := args["plan_path"].(string); ok {
			req.PlanPath = strings.TrimSpace(value)
		}
		if value, ok := args["version"].(float64); ok && value > 0 {
			req.Version = int(value)
		}
		if value, ok := args["compare_version"].(float64); ok && value > 0 {
			req.CompareVersion = int(value)
		}
		result, err := b.PlanReview.ReviewPlan(ctx, sessionID, req)
		if err != nil {
			return nil, nil, err
		}
		meta := map[string]interface{}{
			toolresult.MetadataKey: toolresult.KindStructured,
		}
		if result != nil {
			meta["active"] = result.Active
			meta["status"] = result.Status
			meta["plan_id"] = result.PlanID
			meta["plan_path"] = result.PlanPath
			meta["version"] = result.Version
			meta["review_round"] = result.ReviewRound
			meta["source"] = result.Source
			if result.Diff != nil {
				meta["diff_from_version"] = result.Diff.FromVersion
				meta["diff_to_version"] = result.Diff.ToVersion
				meta["diff_added"] = result.Diff.Added
				meta["diff_removed"] = result.Diff.Removed
				if result.Diff.Truncated {
					meta["diff_truncated"] = true
				}
			}
			meta["truncated"] = result.Truncated
		}
		return result, meta, nil

	case ToolJobStart:
		if b.Background == nil {
			return nil, nil, fmt.Errorf("background manager is not configured")
		}
		command, _ := args["command"].(string)
		command = strings.TrimSpace(command)
		if command == "" {
			return nil, nil, fmt.Errorf("command is required")
		}
		req := BackgroundTaskArgs{Command: command}
		if value, ok := args["cwd"].(string); ok {
			req.Cwd = strings.TrimSpace(value)
		}
		if value, ok, err := brokerToolArgInt(ToolJobStart, args, "timeout_sec"); err != nil {
			return nil, nil, err
		} else if ok {
			req.TimeoutSec = value
		}
		if value, ok, err := brokerToolArgInt(ToolJobStart, args, "priority"); err != nil {
			return nil, nil, err
		} else if ok {
			req.Priority = value
		}
		if value, ok := args["restart_policy"].(string); ok {
			req.RestartPolicy = background.RestartPolicy(strings.TrimSpace(value))
		}
		policy, ok := background.ParseJobFinalizationPolicy(brokerTaskStringArg(args, "finalization_policy"))
		if !ok {
			return nil, nil, fmt.Errorf("unsupported finalization_policy %q: use detached, required or explicit_followup",
				strings.TrimSpace(brokerTaskStringArg(args, "finalization_policy")))
		}
		if value, ok := args["startup_acceptance"].(map[string]interface{}); ok {
			startup := &background.StartupAcceptance{}
			if probe, ok := value["probe"].(string); ok {
				startup.Probe = background.StartupProbeType(strings.TrimSpace(probe))
			}
			gracePeriodMs, _, err := brokerToolArgInt(ToolJobStart+" startup_acceptance", value, "grace_period_ms")
			if err != nil {
				return nil, nil, err
			}
			startup.GracePeriodMs = gracePeriodMs
			startupTimeoutMs, _, err := brokerToolArgInt(ToolJobStart+" startup_acceptance", value, "timeout_ms")
			if err != nil {
				return nil, nil, err
			}
			startup.TimeoutMs = startupTimeoutMs
			startup.Address, _ = value["address"].(string)
			startup.URL, _ = value["url"].(string)
			req.Startup = startup
		}
		if value, ok := args["interactive"].(bool); ok {
			req.Interactive = value
		}
		if value, ok := args["tty"].(bool); ok {
			req.TTY = value
		}
		if value, ok, colsErr := brokerToolArgInt(ToolJobStart, args, "cols"); colsErr != nil {
			return nil, nil, colsErr
		} else if ok {
			req.Cols = value
		}
		if value, ok, rowsErr := brokerToolArgInt(ToolJobStart, args, "rows"); rowsErr != nil {
			return nil, nil, rowsErr
		} else if ok {
			req.Rows = value
		}
		// Capture the submitting logical turn/episode from the run context, not
		// from model arguments. A job terminal after the parent turn finalized
		// must be able to prove which episode it belonged to and stay
		// notification-only.
		parentSessionID := strings.TrimSpace(toolctx.SessionID(ctx))
		if parentSessionID == "" {
			parentSessionID = strings.TrimSpace(sessionID)
		}
		parentTurnID := strings.TrimSpace(toolctx.TurnID(ctx))
		parentEpisodeID := strings.TrimSpace(toolctx.EpisodeID(ctx))
		if policy == background.JobPolicyRequired && (parentSessionID == "" || parentTurnID == "" || parentEpisodeID == "") {
			return nil, nil, fmt.Errorf("finalization_policy=required needs the submitting session, turn and episode identity; use detached when no resumable parent turn exists")
		}
		if policy == background.JobPolicyRequired && !b.Background.JobStoreDurable() {
			return nil, nil, fmt.Errorf("finalization_policy=required needs a durable background job store; use detached when this host cannot resume the job after a restart")
		}
		ctx = background.WithJobOrigin(ctx, background.JobOrigin{
			RootScopeID:        parentSessionID,
			ParentSessionID:    parentSessionID,
			ParentTurnID:       parentTurnID,
			ParentEpisodeID:    parentEpisodeID,
			FinalizationPolicy: string(policy),
		})
		var job *background.Job
		var submitErr error
		if req.Interactive {
			// Interactive sessions keep stdin open for job_input instead of
			// entering the detached runner (2026-10-11).
			job, submitErr = b.Background.OpenTerminal(ctx, sessionID, background.TerminalOpenArgs{
				Command:    command,
				Cwd:        req.Cwd,
				TTY:        req.TTY,
				Cols:       req.Cols,
				Rows:       req.Rows,
				TimeoutSec: req.TimeoutSec,
			})
		} else {
			job, submitErr = b.Background.SubmitShell(ctx, sessionID, req)
		}
		if submitErr != nil {
			if stderrors.Is(submitErr, background.ErrInteractiveBusy) {
				// 单槽显式 busy（2026-10-14）：交互槽被占用且请求的是不同命令时
				// 不再静默返回正在运行的会话，而是给出可行动的 busy 内容结果，
				// 避免调用方误以为新会话已启动。
				busyResult := map[string]interface{}{
					"busy":    true,
					"message": submitErr.Error(),
				}
				busyMetadata := map[string]interface{}{
					toolresult.MetadataKey: toolresult.KindStructured,
					"busy":                 true,
				}
				var busyErr *background.InteractiveBusyError
				if stderrors.As(submitErr, &busyErr) && busyErr != nil {
					displayJobID := strings.TrimSpace(busyErr.ExistingJobID)
					if handleAliases != nil && displayJobID != "" {
						if alias := strings.TrimSpace(handleAliases.Jobs.aliasFor(displayJobID)); alias != "" {
							displayJobID = alias
						}
					}
					busyResult["job_id"] = displayJobID
					busyResult["occupying_job_id"] = busyErr.ExistingJobID
					busyResult["occupying_command"] = busyErr.ExistingCommand
					busyResult["next_action"] = fmt.Sprintf(
						"Cancel the occupying interactive job with job_cancel (job_id=%s), or wait for it to finish, then retry job_start.",
						displayJobID)
					busyMetadata["occupying_job_id"] = busyErr.ExistingJobID
					busyMetadata["occupying_command"] = busyErr.ExistingCommand
				}
				return busyResult, busyMetadata, nil
			}
			return nil, nil, submitErr
		}
		if policy == background.JobPolicyRequired && job != nil {
			if alreadyOpen, _ := job.Metadata["already_open"].(bool); alreadyOpen {
				return nil, nil, fmt.Errorf(
					"finalization_policy=required cannot adopt already-open interactive job %s; close that session first or use finalization_policy=detached",
					strings.TrimSpace(job.ID))
			}
		}
		jobAlias := strings.TrimSpace(job.ID)
		if handleAliases != nil {
			jobAlias = handleAliases.Jobs.register(job.ID, deterministicHandleAlias(backgroundJobAliasPrefix, toolCallID, ToolJobStart, args))
			if err := b.saveSessionHandleAliases(ctx, sessionID, handleAliases); err != nil {
				return nil, nil, err
			}
		}
		resultMetadata := map[string]interface{}{
			toolresult.MetadataKey: toolresult.KindStructured,
			"job_id":               strings.TrimSpace(job.ID),
			"job_alias":            jobAlias,
			"status":               string(job.Status),
			"restart_policy":       job.RestartPolicy,
			"finalization_policy":  string(policy),
			"parent_turn_id":       parentTurnID,
			"parent_episode_id":    parentEpisodeID,
		}
		for _, key := range []string{
			"timeout_requested_ms", "timeout_effective_ms", "timeout_ms", "timeout_source",
			"launch_state", "healthcheck_state", "startup_probe", "startup_grace_ms",
			"already_open",
		} {
			if value, ok := job.Metadata[key]; ok {
				resultMetadata[key] = value
			}
		}
		outputSummary := decorateBackgroundTaskResult(*job)
		outputSummary.JobID = jobAlias
		return outputSummary, resultMetadata, nil

	case ToolJobOutput:
		if b.Background == nil {
			return nil, nil, fmt.Errorf("background manager is not configured")
		}
		jobID, _ := args["job_id"].(string)
		jobID = strings.TrimSpace(jobID)
		if jobID == "" {
			return nil, nil, fmt.Errorf("job_id is required")
		}
		resolvedJobID := jobID
		jobAlias := ""
		if handleAliases != nil {
			resolvedJobID, jobAlias, err = handleAliases.Jobs.resolve(jobID, backgroundJobAliasPrefix, "background job")
			if err != nil {
				return nil, nil, err
			}
		}
		offset := int64(0)
		limit := 0
		if value, ok, err := toolArgInt64(ToolJobOutput, args, "offset"); err != nil {
			return nil, nil, err
		} else if ok {
			offset = value
		}
		if value, ok, err := brokerToolArgInt(ToolJobOutput, args, "limit"); err != nil {
			return nil, nil, err
		} else if ok {
			limit = value
		}
		waitMode := strings.ToLower(brokerTaskStringArg(args, "wait"))
		switch waitMode {
		case "", "none":
			waitMode = "none"
		case "output", "exit":
		default:
			return nil, nil, fmt.Errorf("unsupported wait mode %q: use none, output or exit", waitMode)
		}
		timeoutMs := int64(0)
		if value, ok, waitErr := toolArgInt64(ToolJobOutput, args, "timeout_ms"); waitErr != nil {
			return nil, nil, waitErr
		} else if ok {
			timeoutMs = value
		}
		output, waitCondition, waitedMs, err := b.readTaskOutputWithWait(ctx, resolvedJobID, offset, limit, waitMode, timeoutMs)
		if err != nil {
			if runtimeerrors.Is(err, runtimeerrors.ErrJobNotFound) {
				return nil, nil, fmt.Errorf("%w; use the exact job_id returned by job_start instead of guessing an id", err)
			}
			return nil, nil, err
		}
		displayJobID := strings.TrimSpace(output.JobID)
		if handleAliases != nil {
			displayJobID = handleAliases.Jobs.aliasFor(output.JobID)
			if displayJobID == strings.TrimSpace(output.JobID) && jobAlias != "" {
				displayJobID = jobAlias
			}
		}
		outputMetadata := map[string]interface{}{
			toolresult.MetadataKey: toolresult.KindStructured,
			"job_id":               strings.TrimSpace(output.JobID),
			"job_alias":            displayJobID,
			"status":               output.Status,
			"next_offset":          output.NextOffset,
		}
		if waitMode != "none" {
			outputMetadata["wait_condition"] = waitCondition
			outputMetadata["waited_ms"] = waitedMs
		}
		for key, value := range map[string]interface{}{
			"error_code":           output.ErrorCode,
			"timeout_requested_ms": output.TimeoutRequestedMs,
			"timeout_effective_ms": output.TimeoutEffectiveMs,
			"timeout_source":       output.TimeoutSource,
			"cancel_source":        output.CancelSource,
			"launch_state":         output.LaunchState,
			"process_started":      output.ProcessStarted,
			"process_alive":        output.ProcessAlive,
			"startup_probe":        output.StartupProbe,
			"startup_grace_ms":     output.StartupGraceMs,
			"startup_accepted_at":  output.StartupAcceptedAt,
			"healthcheck_state":    output.HealthcheckState,
			"healthcheck_error":    output.HealthcheckError,
			"queue_position":       int64(output.QueuePosition),
			"active_jobs":          int64(output.ActiveJobs),
			"max_concurrent":       int64(output.MaxConcurrent),
			"scheduler_state":      output.SchedulerState,
			"next_action":          output.NextAction,
		} {
			if textValue, ok := value.(string); ok && strings.TrimSpace(textValue) == "" {
				continue
			}
			if intValue, ok := value.(int64); ok && intValue == 0 {
				continue
			}
			outputMetadata[key] = value
		}
		return TaskOutputResult{
			JobID: displayJobID, Status: output.Status, Output: output.Output,
			NextOffset: output.NextOffset, ExitCode: output.ExitCode, Message: output.Message,
			ErrorCode: output.ErrorCode, TimeoutRequestedMs: output.TimeoutRequestedMs,
			TimeoutEffectiveMs: output.TimeoutEffectiveMs, TimeoutSource: output.TimeoutSource,
			CancelSource: output.CancelSource, WatchdogState: output.WatchdogState,
			WatchdogErrorCode: output.WatchdogErrorCode, LaunchAttempt: output.LaunchAttempt,
			LaunchMaxAttempts: output.LaunchMaxAttempts, ProcessState: output.ProcessState,
			HeartbeatAgeMs: output.HeartbeatAgeMs, LastOutputAt: output.LastOutputAt,
			QuietForMs: output.QuietForMs, RecoveryAttempt: output.RecoveryAttempt,
			RecoveryMaxAttempts: output.RecoveryMaxAttempts, NextRecoveryAt: output.NextRecoveryAt,
			LaunchState: output.LaunchState, ProcessStarted: output.ProcessStarted,
			ProcessAlive: output.ProcessAlive, StartupProbe: output.StartupProbe,
			StartupGraceMs: output.StartupGraceMs, StartupAcceptedAt: output.StartupAcceptedAt,
			HealthcheckState: output.HealthcheckState, HealthcheckError: output.HealthcheckError,
			QueuePosition: output.QueuePosition, ActiveJobs: output.ActiveJobs,
			MaxConcurrent: output.MaxConcurrent, SchedulerState: output.SchedulerState,
			NextAction: output.NextAction,
		}, outputMetadata, nil

	case ToolJobInput:
		if b.Background == nil {
			return nil, nil, fmt.Errorf("background manager is not configured")
		}
		jobID := brokerTaskStringArg(args, "job_id")
		if jobID == "" {
			jobID = brokerTaskStringArg(args, "task_id")
		}
		if jobID == "" {
			jobID = brokerTaskStringArg(args, "session_id")
		}
		if jobID == "" {
			return nil, nil, fmt.Errorf("job_id is required (task_id/session_id are accepted as aliases)")
		}
		resolvedJobID := jobID
		displayJobID := jobID
		if handleAliases != nil {
			resolvedJobID, displayJobID, err = handleAliases.Jobs.resolve(jobID, backgroundJobAliasPrefix, "background job")
			if err != nil {
				return nil, nil, err
			}
		}
		// Read stdin payloads raw: a trailing newline is what submits a line to
		// an interactive process, so trimming would silently break REPL input.
		input, _ := args["chars"].(string)
		if input == "" {
			input, _ = args["input"].(string)
		}
		yieldMs := 0
		if value, ok, yieldErr := brokerToolArgInt(ToolJobInput, args, "yield_time_ms"); yieldErr != nil {
			return nil, nil, yieldErr
		} else if ok {
			yieldMs = value
		}
		closeStdin, _ := args["close_stdin"].(bool)

		exchange, writeErr := b.Background.WriteStdin(ctx, resolvedJobID, input, yieldMs)
		if writeErr != nil {
			if errorCode, nextAction, actionable := classifyWriteStdinError(writeErr); actionable {
				// Actionable content result: a non-interactive or non-local
				// session is the wrong tool/instance, not a crash.
				return map[string]interface{}{
					"job_id":      displayJobID,
					"ok":          false,
					"error_code":  errorCode,
					"message":     writeErr.Error(),
					"next_action": nextAction,
				}, map[string]interface{}{
					toolresult.MetadataKey: toolresult.KindStructured,
					"job_id":               strings.TrimSpace(jobID),
					"job_alias":            displayJobID,
					"ok":                   false,
					"error_code":           errorCode,
				}, nil
			}
			return nil, nil, writeErr
		}
		if closeStdin {
			_, _ = b.Background.CloseTerminal(ctx, resolvedJobID)
		}
		writeMetadata := map[string]interface{}{
			toolresult.MetadataKey: toolresult.KindStructured,
			"job_id":               strings.TrimSpace(exchange.JobID),
			"job_alias":            displayJobID,
			"status":               exchange.Status,
			"next_offset":          exchange.NextOffset,
			"wait_condition":       exchange.WaitCondition,
			"waited_ms":            exchange.WaitedMs,
			"exited":               exchange.Exited,
		}
		return map[string]interface{}{
			"job_id":         displayJobID,
			"status":         exchange.Status,
			"output":         exchange.Output,
			"next_offset":    exchange.NextOffset,
			"wait_condition": exchange.WaitCondition,
			"waited_ms":      exchange.WaitedMs,
			"exited":         exchange.Exited,
			"exit_code":      exchange.ExitCode,
		}, writeMetadata, nil

	case ToolJobCancel:
		if b.Background == nil {
			return nil, nil, fmt.Errorf("background manager is not configured")
		}
		jobID := brokerTaskStringArg(args, "job_id")
		if jobID == "" {
			jobID = brokerTaskStringArg(args, "task_id")
		}
		if jobID == "" {
			return nil, nil, fmt.Errorf("job_id is required (task_id is accepted as an alias)")
		}
		resolvedJobID := jobID
		displayJobID := jobID
		if handleAliases != nil {
			resolvedJobID, displayJobID, err = handleAliases.Jobs.resolve(jobID, backgroundJobAliasPrefix, "background job")
			if err != nil {
				return nil, nil, err
			}
		}
		job, killErr := b.Background.CancelJob(ctx, resolvedJobID)
		killMetadata := map[string]interface{}{
			toolresult.MetadataKey: toolresult.KindStructured,
			"job_id":               strings.TrimSpace(jobIDValue(job, resolvedJobID)),
			"job_alias":            displayJobID,
		}
		if reason := brokerTaskStringArg(args, "reason"); reason != "" {
			killMetadata["reason"] = reason
		}
		if killErr != nil {
			if runtimeerrors.Is(killErr, runtimeerrors.ErrJobNotFound) {
				return nil, nil, fmt.Errorf("%w; use the exact job_id returned by job_start instead of guessing an id", killErr)
			}
			// 已结束不是错误：明确回报状态与 exit_code，避免模型把它当成 kill 失败。
			if job != nil && strings.Contains(killErr.Error(), "already finished") {
				finalStatus := string(job.Status)
				killMetadata["status"] = finalStatus
				killMetadata["cancelled"] = false
				return map[string]interface{}{
					"job_id":    displayJobID,
					"status":    finalStatus,
					"cancelled": false,
					"message":   "job already finished; nothing to kill",
					"exit_code": job.ExitCode,
				}, killMetadata, nil
			}
			return nil, nil, killErr
		}
		finalStatus := ""
		var exitCode *int
		if job != nil {
			finalStatus = string(job.Status)
			exitCode = job.ExitCode
		}
		killMetadata["status"] = finalStatus
		killMetadata["cancelled"] = true
		killMetadata["cancel_source"] = "user_request"
		return map[string]interface{}{
			"job_id":    displayJobID,
			"status":    finalStatus,
			"cancelled": true,
			"message":   "cancel requested; process-tree termination may take a moment, re-read job_output for the final status",
			"exit_code": exitCode,
		}, killMetadata, nil

	case ToolJobControl:
		if b.Background == nil {
			return nil, nil, fmt.Errorf("background manager is not configured")
		}
		jobID := brokerTaskStringArg(args, "job_id")
		if jobID == "" {
			jobID = brokerTaskStringArg(args, "task_id")
		}
		if jobID == "" {
			return nil, nil, fmt.Errorf("job_id is required (task_id is accepted as an alias)")
		}
		action := strings.ToLower(strings.TrimSpace(brokerTaskStringArg(args, "action")))
		switch action {
		case "pause", "resume", "abandon", "requeue":
		default:
			return nil, nil, fmt.Errorf("action must be one of pause, resume, abandon, requeue (got %q)", action)
		}
		resolvedJobID := jobID
		displayJobID := jobID
		if handleAliases != nil {
			resolvedJobID, displayJobID, err = handleAliases.Jobs.resolve(jobID, backgroundJobAliasPrefix, "background job")
			if err != nil {
				return nil, nil, err
			}
		}
		var (
			controlled *background.Job
			controlErr error
		)
		switch action {
		case "pause":
			controlled, controlErr = b.Background.PauseJob(ctx, resolvedJobID)
		case "resume":
			controlled, controlErr = b.Background.ResumeJob(ctx, resolvedJobID)
		case "abandon":
			controlled, controlErr = b.Background.AbandonJob(ctx, resolvedJobID)
		case "requeue":
			controlled, controlErr = b.Background.RequeueJob(ctx, resolvedJobID)
		}
		controlMetadata := map[string]interface{}{
			toolresult.MetadataKey: toolresult.KindStructured,
			"job_id":               strings.TrimSpace(jobIDValue(controlled, resolvedJobID)),
			"job_alias":            displayJobID,
			"action":               action,
		}
		if reason := brokerTaskStringArg(args, "reason"); reason != "" {
			controlMetadata["reason"] = reason
		}
		if controlErr != nil {
			if runtimeerrors.Is(controlErr, runtimeerrors.ErrJobNotFound) {
				return nil, nil, fmt.Errorf("%w; use the exact job_id returned by job_start instead of guessing an id", controlErr)
			}
			// 状态冲突（已结束 / 运行中 / 未暂停 / 仍在进行）是内容结果：回报当前
			// 状态让模型改走 job_cancel 或先等待，而不是当成工具崩溃。
			if controlled != nil {
				status := string(controlled.Status)
				controlMetadata["status"] = status
				controlMetadata["applied"] = false
				return map[string]interface{}{
					"job_id":  displayJobID,
					"action":  action,
					"status":  status,
					"applied": false,
					"message": controlErr.Error(),
				}, controlMetadata, nil
			}
			return nil, nil, controlErr
		}
		status := ""
		if controlled != nil {
			status = string(controlled.Status)
		}
		controlMetadata["status"] = status
		controlMetadata["applied"] = true
		result := map[string]interface{}{
			"job_id":  displayJobID,
			"action":  action,
			"status":  status,
			"applied": true,
			"message": "control applied; re-read job_output for the current state",
		}
		if action == "requeue" && controlled != nil {
			result["new_job_id"] = controlled.ID
			controlMetadata["new_job_id"] = controlled.ID
		}
		return result, controlMetadata, nil

	case ToolJobMonitor:
		if b.Background == nil {
			return nil, nil, fmt.Errorf("background manager is not configured")
		}
		jobID := monitorJobIDArg(args)
		if jobID == "" {
			return nil, nil, fmt.Errorf("job_id is required (task_id is accepted as an alias)")
		}
		resolvedJobID := jobID
		displayJobID := jobID
		if handleAliases != nil {
			resolvedJobID, displayJobID, err = handleAliases.Jobs.resolve(jobID, backgroundJobAliasPrefix, "background job")
			if err != nil {
				return nil, nil, err
			}
		}
		return b.monitorBackgroundTask(ctx, resolvedJobID, displayJobID, args)

	case ToolSubagentSpawn:
		if b.AgentSessions == nil {
			return nil, nil, fmt.Errorf("agent session controller is not configured")
		}
		message, messageAlias, err := normalizeSpawnAgentToolArgs(args)
		if err != nil {
			return nil, nil, err
		}
		if err := validateSpawnAgentArgTypes(args); err != nil {
			return nil, nil, err
		}
		// 父侧工具调用归位（D）：subagent_spawn 调用的 tool_call_id 只存在于
		// broker 执行上下文（不来自模型入参），在此注入请求，宿主随子会话
		// 上下文持久化；subagent.progress 镜像据此回填 parent_tool_call_id，
		// 前端/ACP 才能把子代理进度挂到对应的 subagent_spawn 行上。
		request := SpawnAgentArgs{Message: message, ParentToolCallID: strings.TrimSpace(toolCallID)}
		if value, ok := args["id"].(string); ok {
			request.ID = strings.TrimSpace(value)
			if err := rejectRenderedPlaceholderID(ToolSubagentSpawn, "id", request.ID); err != nil {
				return nil, nil, err
			}
		}
		if value, ok := args["session_id"].(string); ok && strings.TrimSpace(request.ID) == "" {
			request.SessionID = strings.TrimSpace(value)
			if err := rejectRenderedPlaceholderID(ToolSubagentSpawn, "session_id", request.SessionID); err != nil {
				return nil, nil, err
			}
		}
		if value, ok := args["agent_type"].(string); ok {
			request.AgentType = strings.TrimSpace(value)
		}
		if value, ok := args["difficulty"].(string); ok {
			if strings.TrimSpace(value) != "" {
				difficulty, ok := modelrouting.NormalizeDifficulty(value)
				if !ok {
					return nil, nil, fmt.Errorf("invalid agent difficulty: %s", strings.TrimSpace(value))
				}
				request.Difficulty = difficulty
			}
		}
		if value, ok := args["difficulty_rationale"].(string); ok {
			request.DifficultyRationale = strings.TrimSpace(value)
		}
		if value, ok := args["task_type"].(string); ok {
			request.TaskType = strings.TrimSpace(value)
		}
		if value, ok := args["task_subject"].(string); ok {
			request.TaskSubject = strings.TrimSpace(value)
		}
		if value, ok := args["provider"].(string); ok {
			request.Provider = strings.TrimSpace(value)
		}
		if value, ok := args["model"].(string); ok {
			request.Model = strings.TrimSpace(value)
		}
		if value, ok := args["reasoning_effort"].(string); ok {
			request.ReasoningEffort = strings.TrimSpace(value)
		}
		if value, ok := args["thinking_effort"].(string); ok {
			request.ThinkingEffort = strings.TrimSpace(value)
			if request.ReasoningEffort == "" {
				request.ReasoningEffort = request.ThinkingEffort
				if request.ThinkingEffort != "" {
					request.RouteWarnings = append(request.RouteWarnings, "thinking_effort_alias_used")
				}
			}
		}
		permissionModeExplicit := false
		if value, ok := args["permission_mode"].(string); ok {
			permissionMode, err := normalizeSpawnAgentPermissionMode(value)
			if err != nil {
				return nil, nil, err
			}
			request.PermissionMode = permissionMode
			request.RequestedPermissionMode = strings.TrimSpace(value)
			permissionModeExplicit = strings.TrimSpace(value) != ""
		}
		if value, ok := args["completion_requirement"].(string); ok {
			request.CompletionRequirement = strings.TrimSpace(value)
		}
		if request.CompletionRequirement == "" {
			if value, ok := args["completionRequirement"].(string); ok {
				request.CompletionRequirement = strings.TrimSpace(value)
			}
		}
		normalizedCompletionRequirement, err := normalizeSpawnAgentCompletionRequirement(request.CompletionRequirement)
		if err != nil {
			return nil, nil, err
		}
		request.CompletionRequirement = normalizedCompletionRequirement
		if value, ok := args["isolation"].(string); ok {
			isolation, err := worktree.NormalizeMode(value)
			if err != nil {
				return nil, nil, err
			}
			request.Isolation = isolation
		}
		readOnlyExplicit := false
		if value, ok := args["read_only"].(bool); ok {
			request.ReadOnly = value
			readOnlyExplicit = true
		}
		if value, ok := args["shell"].(bool); ok {
			request.Shell = &value
		}
		// The parent run's permission mode is the session-level policy for the
		// whole session tree: an omitted child mode inherits it, and a child may
		// not silently re-introduce approval prompts in a --yolo parent session
		// (see ResolveSpawnAgentPermissionPolicy).
		parentPermissionMode := ""
		if runMeta, ok := team.GetRunMeta(ctx); ok && runMeta != nil {
			parentPermissionMode = normalizeKnownSpawnAgentPermissionMode(runMeta.PermissionMode)
		}
		// completion_requirement belongs to the spawned child and must never be
		// copied from the parent run's Team task contract.
		if strings.TrimSpace(request.CompletionRequirement) == "" && strings.TrimSpace(request.AgentType) != "" {
			requirement, err := resolveSpawnAgentCompletionRequirement(request.AgentType)
			if err != nil {
				return nil, nil, err
			}
			if requirement != "" {
				request.CompletionRequirement = requirement
			}
		}
		request.RequestedProvider = strings.TrimSpace(request.Provider)
		request.RequestedModel = strings.TrimSpace(request.Model)
		request.RequestedReasoningEffort = strings.TrimSpace(request.ReasoningEffort)
		request.RequestedRouteCaptured = true
		if strings.TrimSpace(request.AgentType) != "" {
			applySpawnAgentAgentdefDefaults(&request, permissionModeExplicit, readOnlyExplicit)
		}
		// Resolve only after capturing the original request and applying agentdef
		// defaults. Inheriting earlier would mask the plan agent's default; an
		// implicit read_only plan, however, must not override a --yolo parent.
		request = ResolveSpawnAgentPermissionPolicy(request, parentPermissionMode)
		request.EffectivePermissionMode = request.PermissionMode
		if value, ok := args["fork_context"].(bool); ok {
			request.ForkContext = &value
		}
		if value, ok := args["fork_turns"].(string); ok {
			request.ForkTurns = strings.TrimSpace(value)
		}
		// Read the supervision budgets through toolArgInt64: a tool call
		// decoded from JSON carries float64 (or json.Number on the toolexec
		// preflight path), never int64, so the old direct assertions dropped
		// these keys for every real caller - and made the non-negative check
		// below unreachable for them. The wall-clock timeout_sec is no longer
		// model-facing; TimeoutSec stays in the struct for internal callers.
		if value, ok, err := toolArgInt64(ToolSubagentSpawn, args, "progress_timeout_sec"); err != nil {
			return nil, nil, err
		} else if ok {
			request.ProgressTimeoutSec = value
		}
		if value, ok, err := toolArgInt64(ToolSubagentSpawn, args, "approval_timeout_sec"); err != nil {
			return nil, nil, err
		} else if ok {
			request.ApprovalTimeoutSec = value
		}
		if value, ok, err := toolArgInt64(ToolSubagentSpawn, args, "cancel_grace_sec"); err != nil {
			return nil, nil, err
		} else if ok {
			request.CancelGraceSec = value
		}
		if request.TimeoutSec < 0 || request.ProgressTimeoutSec < 0 || request.ApprovalTimeoutSec < 0 || request.CancelGraceSec < 0 {
			return nil, nil, fmt.Errorf("supervision timeout values must be non-negative")
		}
		explicitSessionID := strings.TrimSpace(firstNonEmptyToolValue(request.ID, request.SessionID)) != ""
		result, err := b.AgentSessions.Spawn(ctx, strings.TrimSpace(sessionID), request)
		if err != nil {
			return nil, nil, err
		}
		actualSessionID := ""
		if result != nil {
			actualSessionID = firstNonEmptyToolValue(result.SessionID, result.ID)
		}
		if handleAliases != nil && !explicitSessionID && actualSessionID != "" {
			handleAliases.Sessions.register(actualSessionID, deterministicHandleAlias(agentSessionAliasPrefix, toolCallID, ToolSubagentSpawn, args))
			if err := b.saveSessionHandleAliases(ctx, sessionID, handleAliases); err != nil {
				return nil, nil, err
			}
		}
		aliasedResult := aliasAgentStatusResult(result, handleAliases)
		aliasedSessionID := actualSessionID
		if aliasedResult != nil {
			aliasedSessionID = firstNonEmptyToolValue(aliasedResult.SessionID, aliasedResult.ID)
		}
		metadata := map[string]interface{}{
			"session_id":    actualSessionID,
			"session_alias": aliasedSessionID,
			"status":        valueOrEmptyAgentStatus(result),
			"created":       result != nil && result.Created,
			"queued":        result != nil && result.Queued,
		}
		if messageAlias != "" {
			metadata["arg_aliases"] = []string{messageAlias + "->message"}
		}
		if b.ExecutionSupervisor != nil && result != nil && result.Created {
			runID, deadlineAt, runErr := startSpawnExecutionRun(ctx, b.ExecutionSupervisor, strings.TrimSpace(sessionID), request, result)
			if runErr != nil {
				metadata["supervision_error"] = runErr.Error()
			} else if runID != "" {
				metadata["run_id"] = runID
				if deadlineAt != "" {
					metadata["execution_deadline_at"] = deadlineAt
				}
				metadata["supervision_policy"] = spawnSupervisionPolicyEnforce
			}
		}
		if result != nil {
			if provider := strings.TrimSpace(result.Provider); provider != "" {
				metadata["provider"] = provider
			}
			if model := strings.TrimSpace(result.Model); model != "" {
				metadata["model"] = model
			}
			if effort := strings.TrimSpace(result.ReasoningEffort); effort != "" {
				metadata["reasoning_effort"] = effort
			}
			if permissionMode := strings.TrimSpace(result.PermissionMode); permissionMode != "" {
				metadata["permission_mode"] = permissionMode
			}
			if requirement := strings.TrimSpace(request.CompletionRequirement); requirement != "" {
				metadata["completion_requirement"] = requirement
			}
			if isolation := strings.TrimSpace(result.Isolation); isolation != "" {
				metadata["isolation"] = isolation
			} else if isolation := strings.TrimSpace(request.Isolation); isolation != "" {
				metadata["isolation"] = isolation
			}
			if path := strings.TrimSpace(result.WorktreePath); path != "" {
				metadata["worktree_path"] = path
			}
			if branch := strings.TrimSpace(result.WorktreeBranch); branch != "" {
				metadata["worktree_branch"] = branch
			}
			if repoRoot := strings.TrimSpace(result.WorktreeRepoRoot); repoRoot != "" {
				metadata["worktree_repo_root"] = repoRoot
			}
			if result.ReadOnly {
				metadata["read_only"] = true
			}
			if difficulty := strings.TrimSpace(result.Difficulty); difficulty != "" {
				metadata["difficulty"] = difficulty
			}
			if taskType := strings.TrimSpace(result.TaskType); taskType != "" {
				metadata["task_type"] = taskType
			}
			if taskSubject := strings.TrimSpace(result.TaskSubject); taskSubject != "" {
				metadata["task_subject"] = taskSubject
			}
			if source := strings.TrimSpace(result.RouteSource); source != "" {
				metadata["route_source"] = source
			}
			if result.FallbackUsed {
				metadata["fallback_used"] = true
			}
			if reason := strings.TrimSpace(result.FallbackReason); reason != "" {
				metadata["fallback_reason"] = reason
			}
			for key, value := range map[string]string{
				"requested_provider":         result.RequestedProvider,
				"effective_provider":         firstNonEmptyToolValue(result.EffectiveProvider, result.Provider),
				"requested_model":            result.RequestedModel,
				"effective_model":            firstNonEmptyToolValue(result.EffectiveModel, result.Model),
				"requested_reasoning_effort": result.RequestedReasoningEffort,
				"effective_reasoning_effort": firstNonEmptyToolValue(result.EffectiveReasoningEffort, result.ReasoningEffort),
				"requested_permission_mode":  result.RequestedPermissionMode,
				"effective_permission_mode":  firstNonEmptyToolValue(result.EffectivePermissionMode, result.PermissionMode),
			} {
				if value = strings.TrimSpace(value); value != "" {
					metadata[key] = value
				}
			}
			if len(result.RouteWarnings) > 0 {
				metadata["route_warnings"] = append([]string(nil), result.RouteWarnings...)
			}
			// G7：结构化回执（与 cache-safe 摘要同源），供 UI / 二次消费读取。
			if line := agentRouteReceiptLine(result); line != "" {
				metadata["route_receipt"] = line
			}
			// A child whose permission escalation was blocked is pinned to the
			// parent session mode: tell the caller how to proceed instead of
			// leaving a silently narrowed child behind (H13).
			if nextAction := SpawnAgentPermissionEscalationNextAction(
				result.RouteWarnings,
				firstNonEmptyToolValue(result.EffectivePermissionMode, result.PermissionMode),
			); nextAction != "" {
				metadata["next_action"] = nextAction
			}
		}
		return aliasedResult, attachCacheSafeSummary(metadata, agentStatusCacheSafeSummary(aliasedResult)), nil

	case ToolSubagentList:
		if b.AgentSessions == nil {
			return nil, nil, fmt.Errorf("agent session controller is not configured")
		}
		request := ListAgentsArgs{}
		if value, ok := args["path_prefix"].(string); ok {
			request.PathPrefix = strings.TrimSpace(value)
		}
		if value, ok := args["include_closed"].(bool); ok {
			request.IncludeClosed = value
		}
		// Scope is host-derived: the calling session's root session (its main
		// agent). A model-supplied parent_session_id is deliberately ignored so
		// a call can never read another agent's tree; the dropped key surfaces
		// through annotateIgnoredBrokerToolArgs.
		result, err := b.AgentSessions.List(ctx, strings.TrimSpace(sessionID), request)
		if err != nil {
			return nil, nil, err
		}
		aliasedResult := aliasAgentListResult(result, handleAliases)
		return aliasedResult, attachCacheSafeSummary(map[string]interface{}{
			"count": valueOrZeroAgentListCount(result),
		}, agentListCacheSafeSummary(aliasedResult)), nil

	case ToolSubagentSend, ToolSubagentFollowup:
		if b.AgentSessions == nil {
			return nil, nil, fmt.Errorf("agent session controller is not configured")
		}
		if err := validateAgentMessageArgTypes(toolName, args); err != nil {
			return nil, nil, err
		}
		request := AgentMessageArgs{}
		if value, ok := args["target"].(string); ok {
			request.Target = strings.TrimSpace(value)
		}
		if value, ok := args["id"].(string); ok {
			request.ID = strings.TrimSpace(value)
		}
		if value, ok := args["session_id"].(string); ok {
			request.SessionID = strings.TrimSpace(value)
		}
		if value, ok := args["message"].(string); ok {
			request.Message = strings.TrimSpace(value)
		}
		sessionRef := strings.TrimSpace(firstNonEmptyToolValue(request.Target, request.ID, request.SessionID))
		actualSessionID := sessionRef
		if handleAliases != nil {
			actualSessionID, _, err = handleAliases.Sessions.resolve(sessionRef, agentSessionAliasPrefix, "agent session")
			if err != nil {
				return nil, nil, err
			}
		}
		request.Target = actualSessionID
		request.ID = ""
		request.SessionID = actualSessionID
		if err := b.rejectTeamTeammateAgentRefs(ctx, sessionID, toolName, actualSessionID); err != nil {
			return nil, nil, err
		}
		var result *AgentMessageResult
		if toolName == ToolSubagentFollowup {
			if strings.TrimSpace(actualSessionID) == strings.TrimSpace(sessionID) {
				return nil, nil, fmt.Errorf("subagent_followup target cannot be the current/root session")
			}
			result, err = b.AgentSessions.FollowupTask(ctx, strings.TrimSpace(sessionID), request)
		} else {
			result, err = b.AgentSessions.SendMessage(ctx, strings.TrimSpace(sessionID), request)
		}
		if err != nil {
			return nil, nil, err
		}
		aliasedResult := aliasAgentMessageResult(result, handleAliases)
		summary := map[string]interface{}{
			"session_id":    strings.TrimSpace(actualSessionID),
			"session_alias": aliasSessionValue(actualSessionID, handleAliases),
			"delivered":     result != nil && result.Delivered,
			"triggered":     result != nil && result.Triggered,
		}
		// v2 fields stay absent unless a host sets them, so a disabled
		// MessageSemanticsV2 switch keeps the pre-v2 summary identical.
		if result != nil && result.Queued {
			summary["queued"] = true
		}
		if result != nil && result.Duplicate {
			summary["duplicate"] = true
		}
		// F4: subagent_send never starts a turn. Surface that in the delivery
		// receipt (and point an idle child at subagent_followup) so "delivered"
		// cannot be mistaken for "the child will act on this".
		if toolName == ToolSubagentSend && result != nil && !result.Triggered {
			summary["turn_started"] = false
			nextAction := "message_queued_no_turn: subagent_send never starts a turn; the child reads it on its next natural turn. Use subagent_followup if the child must act now."
			if result.Status != nil && strings.EqualFold(strings.TrimSpace(result.Status.Status), "idle") {
				summary["no_turn_expected"] = true
				nextAction = "idle_child_message_queued: subagent_send never starts a turn and this child is idle, so the message is read only when something else wakes the child. Use subagent_followup to start a turn now, or subagent_input to interrupt/steer."
			}
			summary["next_action"] = nextAction
		}
		return aliasedResult, attachCacheSafeSummary(summary, agentMessageCacheSafeSummary(aliasedResult)), nil

	case ToolSubagentInput:
		if b.AgentSessions == nil {
			return nil, nil, fmt.Errorf("agent session controller is not configured")
		}
		if err := validateAgentMessageArgTypes(toolName, args); err != nil {
			return nil, nil, err
		}
		request := SendAgentInputArgs{}
		if value, ok := args["id"].(string); ok {
			request.ID = strings.TrimSpace(value)
		}
		if value, ok := args["session_id"].(string); ok && strings.TrimSpace(request.ID) == "" {
			request.SessionID = strings.TrimSpace(value)
		}
		if value, ok := args["message"].(string); ok {
			request.Message = strings.TrimSpace(value)
		}
		if value, ok := args["interrupt"].(bool); ok {
			request.Interrupt = &value
		}
		sessionRef := strings.TrimSpace(firstNonEmptyToolValue(request.ID, request.SessionID))
		actualSessionID := sessionRef
		if handleAliases != nil {
			actualSessionID, _, err = handleAliases.Sessions.resolve(sessionRef, agentSessionAliasPrefix, "agent session")
			if err != nil {
				return nil, nil, err
			}
		}
		if strings.TrimSpace(request.ID) != "" {
			request.ID = actualSessionID
		} else {
			request.SessionID = actualSessionID
		}
		result, err := b.AgentSessions.SendInput(ctx, request)
		if err != nil {
			return nil, nil, err
		}
		aliasedResult := aliasAgentStatusResult(result, handleAliases)
		aliasedSessionID := actualSessionID
		if aliasedResult != nil {
			aliasedSessionID = firstNonEmptyToolValue(aliasedResult.SessionID, aliasedResult.ID)
		}
		summary := map[string]interface{}{
			"session_id":    actualSessionID,
			"session_alias": aliasedSessionID,
			"status":        valueOrEmptyAgentStatus(result),
			"queued":        result != nil && result.Queued,
		}
		if result != nil && result.Delivered {
			summary["delivered"] = true
		}
		if result != nil && result.Triggered {
			summary["triggered"] = true
		}
		if result != nil && result.Duplicate {
			summary["duplicate"] = true
		}
		if result != nil && strings.TrimSpace(result.NextAction) != "" {
			// AC-P2-7b：审批优先等引导必须模型可见（steer 回执）。
			summary["next_action"] = strings.TrimSpace(result.NextAction)
		}
		return aliasedResult, attachCacheSafeSummary(summary, agentStatusCacheSafeSummary(aliasedResult)), nil

	case ToolSupervisionSnapshot, ToolSupervisionDescendants, ToolSubagentStatus, ToolSubagentInspectTask, ToolReadAgentResult, ToolAckLifecycle, ToolControlDescendant:
		return b.executeSupervisionTool(ctx, toolName, sessionID, args)

	case ToolSubagentApprove:
		if b.AgentSessions == nil {
			return nil, nil, fmt.Errorf("agent session controller is not configured")
		}
		request := ResolveAgentApprovalArgs{}
		if value, ok := args["id"].(string); ok {
			request.ID = strings.TrimSpace(value)
		}
		if value, ok := args["session_id"].(string); ok && strings.TrimSpace(request.ID) == "" {
			request.SessionID = strings.TrimSpace(value)
		}
		if value, ok := args["request_id"].(string); ok {
			request.RequestID = strings.TrimSpace(value)
		}
		allowValue, hasAllow := args["allow"].(bool)
		if !hasAllow {
			return nil, nil, fmt.Errorf("allow is required")
		}
		request.Allow = allowValue
		if patched, ok := args["patched_args"]; ok {
			raw, err := marshalToolJSONArg(patched)
			if err != nil {
				return nil, nil, fmt.Errorf("patched_args: %w", err)
			}
			request.PatchedArgs = raw
		}
		sessionRef := strings.TrimSpace(firstNonEmptyToolValue(request.ID, request.SessionID))
		if sessionRef == "" {
			return nil, nil, fmt.Errorf("id is required")
		}
		if request.RequestID == "" {
			return nil, nil, fmt.Errorf("request_id is required")
		}
		actualSessionID := sessionRef
		if handleAliases != nil {
			actualSessionID, _, err = handleAliases.Sessions.resolve(sessionRef, agentSessionAliasPrefix, "agent session")
			if err != nil {
				return nil, nil, err
			}
		}
		if err := b.rejectTeamTeammateAgentRefs(ctx, sessionID, ToolSubagentApprove, actualSessionID); err != nil {
			return nil, nil, err
		}
		if strings.TrimSpace(request.ID) != "" {
			request.ID = actualSessionID
		} else {
			request.SessionID = actualSessionID
		}
		result, err := b.AgentSessions.ResolveApproval(ctx, request)
		if err != nil {
			return nil, nil, err
		}
		aliasedResult := aliasAgentApprovalResult(result, handleAliases)
		aliasedSessionID := actualSessionID
		if aliasedResult != nil {
			aliasedSessionID = strings.TrimSpace(aliasedResult.SessionID)
		}
		status := ""
		if result != nil && result.Status != nil {
			status = strings.TrimSpace(result.Status.Status)
		}
		resolution := ""
		if result != nil {
			resolution = strings.TrimSpace(result.Resolution)
		}
		return aliasedResult, attachCacheSafeSummary(map[string]interface{}{
			"session_id":    actualSessionID,
			"session_alias": aliasedSessionID,
			"request_id":    request.RequestID,
			"allowed":       result != nil && result.Allowed,
			"resolved":      result != nil && result.Resolved,
			"resumed":       result != nil && result.Resumed,
			"resolution":    resolution,
			"status":        status,
		}, agentApprovalCacheSafeSummary(aliasedResult)), nil

	case ToolSubagentWait:
		if b.AgentSessions == nil {
			return nil, nil, fmt.Errorf("agent session controller is not configured")
		}
		request := WaitAgentArgs{}
		if value, ok := args["id"].(string); ok {
			request.ID = strings.TrimSpace(value)
		}
		if value, ok := args["session_id"].(string); ok && strings.TrimSpace(request.ID) == "" {
			request.SessionID = strings.TrimSpace(value)
		}
		if value, ok, err := brokerToolArgInt(ToolSubagentWait, args, "timeout_ms"); err != nil {
			return nil, nil, err
		} else if ok {
			request.TimeoutMs = value
		}
		if value, ok, err := toolArgInt64(ToolSubagentWait, args, "after_seq"); err != nil {
			return nil, nil, err
		} else if ok {
			request.AfterSeq = value
		}
		if value, ok := args["peek"].(bool); ok {
			request.Peek = value
		}
		request.IDs = coerceStringSlice(args["ids"])
		request.SessionIDs = coerceStringSlice(args["session_ids"])
		if strings.TrimSpace(request.ID) == "" && strings.TrimSpace(request.SessionID) == "" && len(request.IDs) == 0 && len(request.SessionIDs) == 0 {
			request.SessionID = strings.TrimSpace(sessionID)
			request.MailboxOnly = true
		}
		if handleAliases != nil {
			if request.ID, _, err = handleAliases.Sessions.resolve(request.ID, agentSessionAliasPrefix, "agent session"); err != nil {
				return nil, nil, err
			}
			if request.SessionID, _, err = handleAliases.Sessions.resolve(request.SessionID, agentSessionAliasPrefix, "agent session"); err != nil {
				return nil, nil, err
			}
			for index, value := range request.IDs {
				if request.IDs[index], _, err = handleAliases.Sessions.resolve(value, agentSessionAliasPrefix, "agent session"); err != nil {
					return nil, nil, err
				}
			}
			for index, value := range request.SessionIDs {
				if request.SessionIDs[index], _, err = handleAliases.Sessions.resolve(value, agentSessionAliasPrefix, "agent session"); err != nil {
					return nil, nil, err
				}
			}
		}
		if err := b.rejectTeamTeammateAgentRefs(ctx, sessionID, ToolSubagentWait, request.ID, request.SessionID); err != nil {
			return nil, nil, err
		}
		if err := b.rejectTeamTeammateAgentRefs(ctx, sessionID, ToolSubagentWait, append(request.IDs, request.SessionIDs...)...); err != nil {
			return nil, nil, err
		}
		result, err := b.AgentSessions.Wait(ctx, request)
		if err != nil {
			return nil, nil, err
		}
		aliasedResult := aliasAgentWaitResult(result, handleAliases)
		aliasedMatchedSessionID := ""
		if aliasedResult != nil {
			aliasedMatchedSessionID = strings.TrimSpace(aliasedResult.MatchedSessionID)
		}
		summary := map[string]interface{}{
			"session_id":    valueOrEmptyWaitMatchedSession(result),
			"session_alias": aliasedMatchedSessionID,
			"status":        waitResultStatus(result),
			"timed_out":     result != nil && result.TimedOut,
			"ready_count":   valueOrZeroWaitReadyCount(result),
			"pending_count": valueOrZeroWaitPendingCount(result),
			"waited_ms":     valueOrZeroWaitedMs(result),
			"next_action":   valueOrEmptyWaitNextAction(result),
			"latest_seq":    valueOrZeroWaitSeq(result),
			// 等待预算耗尽 ⇒ 宿主不再开窗，next_action=suspend（§16.2/§16.3）。
			"wait_budget_exhausted": result != nil && result.WaitBudgetExhausted,
		}
		// F7: expose the observed budget before it is spent, not only the
		// exhausted verdict.
		if result != nil && result.WaitBudgetLimit > 0 {
			summary["wait_budget_consecutive"] = result.WaitBudgetConsecutive
			summary["wait_budget_limit"] = result.WaitBudgetLimit
		}
		return aliasedResult, attachCacheSafeSummary(summary, agentWaitCacheSafeSummary(aliasedResult)), nil

	case ToolSubagentEvents:
		if b.AgentSessions == nil {
			return nil, nil, fmt.Errorf("agent session controller is not configured")
		}
		request := ReadAgentEventsArgs{}
		if value, ok := args["id"].(string); ok {
			request.ID = strings.TrimSpace(value)
		}
		if value, ok := args["session_id"].(string); ok && strings.TrimSpace(request.ID) == "" {
			request.SessionID = strings.TrimSpace(value)
		}
		if value, ok, err := toolArgInt64(ToolSubagentEvents, args, "after_seq"); err != nil {
			return nil, nil, err
		} else if ok {
			request.AfterSeq = value
		}
		if value, ok, err := brokerToolArgInt(ToolSubagentEvents, args, "limit"); err != nil {
			return nil, nil, err
		} else if ok {
			request.Limit = value
		}
		if value, ok, err := brokerToolArgInt(ToolSubagentEvents, args, "wait_ms"); err != nil {
			return nil, nil, err
		} else if ok {
			request.WaitMs = value
		}
		if value, ok := args["view"].(string); ok {
			request.View = strings.TrimSpace(value)
		}
		noTarget := strings.TrimSpace(request.ID) == "" && strings.TrimSpace(request.SessionID) == ""
		if noTarget {
			request.SessionID = strings.TrimSpace(sessionID)
			request.MailboxOnly = true
		}
		sessionRef := strings.TrimSpace(firstNonEmptyToolValue(request.ID, request.SessionID))
		actualSessionID := sessionRef
		if handleAliases != nil {
			actualSessionID, _, err = handleAliases.Sessions.resolve(sessionRef, agentSessionAliasPrefix, "agent session")
			if err != nil {
				return nil, nil, err
			}
		}
		if !request.MailboxOnly {
			if err := b.rejectTeamTeammateAgentRefs(ctx, sessionID, ToolSubagentEvents, actualSessionID); err != nil {
				return nil, nil, err
			}
		}
		if strings.TrimSpace(request.ID) != "" {
			request.ID = actualSessionID
		} else {
			request.SessionID = actualSessionID
		}
		if strings.TrimSpace(actualSessionID) == "" {
			return nil, nil, fmt.Errorf("id is required")
		}
		result, err := b.readAgentEventsWithView(ctx, request)
		if err != nil {
			return nil, nil, err
		}
		result = FinalizeAgentEventsResult(result)
		if caller := strings.TrimSpace(sessionID); caller != "" && result != nil {
			repeatCount, unchanged := b.agentEventsReadsMemo().observe(agentEventsReadKey{
				callerSessionID: caller,
				targetSessionID: actualSessionID,
				view:            NormalizeAgentEventsView(request.View),
				afterSeq:        request.AfterSeq,
				limit:           request.Limit,
			}, valueOrZeroEventsSeq(result))
			if unchanged {
				result = MarkAgentEventsRepeatedRead(result, request.AfterSeq, repeatCount)
			}
		}
		aliasedResult := aliasAgentEventsResult(result, handleAliases)
		aliasedSessionID := actualSessionID
		if aliasedResult != nil {
			aliasedSessionID = strings.TrimSpace(aliasedResult.SessionID)
		}
		summary := map[string]interface{}{
			"session_id":    valueOrEmptyEventsSession(result),
			"session_alias": aliasedSessionID,
			"count":         valueOrZeroEventsCount(result),
			"latest_seq":    valueOrZeroEventsSeq(result),
			"timed_out":     result != nil && result.TimedOut,
			"next_action":   valueOrEmptyEventsNextAction(result),
		}
		if aliasedResult != nil && aliasedResult.Unchanged {
			summary["unchanged"] = true
			summary["repeat_count"] = aliasedResult.RepeatCount
		}
		return aliasedResult, attachCacheSafeSummary(summary, agentEventsCacheSafeSummary(aliasedResult)), nil

	case ToolSubagentClose:
		if b.AgentSessions == nil {
			return nil, nil, fmt.Errorf("agent session controller is not configured")
		}
		sessionKey := agentSessionRefArgValue(args["id"])
		if sessionKey == "" {
			sessionKey = agentSessionRefArgValue(args["session_id"])
		}
		if sessionKey == "" {
			// F6: a subagent_spawn_batch batch id converges the whole batch — the
			// host resolves it to every child session, so one call replaces N.
			sessionKey = agentSessionRefArgValue(args["batch_id"])
		}
		if sessionKey == "" {
			return nil, nil, fmt.Errorf("id is required")
		}
		actualSessionID := sessionKey
		if handleAliases != nil {
			actualSessionID, _, err = handleAliases.Sessions.resolve(sessionKey, agentSessionAliasPrefix, "agent session")
			if err != nil {
				return nil, nil, err
			}
		}
		result, err := b.AgentSessions.Close(ctx, actualSessionID)
		if err != nil {
			return nil, nil, err
		}
		// A closed child may have its id reused later; drop the read-window memo
		// so the next caller cannot inherit a stale repeat streak.
		b.agentEventsReadsMemo().forgetTarget(actualSessionID)
		aliasedResult := aliasAgentStatusResult(result, handleAliases)
		aliasedSessionID := actualSessionID
		if aliasedResult != nil {
			aliasedSessionID = firstNonEmptyToolValue(aliasedResult.SessionID, aliasedResult.ID)
		}
		return aliasedResult, attachCacheSafeSummary(map[string]interface{}{
			"session_id":    actualSessionID,
			"session_alias": aliasedSessionID,
			"status":        valueOrEmptyAgentStatus(result),
		}, agentStatusCacheSafeSummary(aliasedResult)), nil

	case ToolSubagentResume:
		if b.AgentSessions == nil {
			return nil, nil, fmt.Errorf("agent session controller is not configured")
		}
		sessionKey := agentSessionRefArgValue(args["id"])
		if sessionKey == "" {
			sessionKey = agentSessionRefArgValue(args["session_id"])
		}
		if sessionKey == "" {
			return nil, nil, fmt.Errorf("id is required")
		}
		actualSessionID := sessionKey
		if handleAliases != nil {
			actualSessionID, _, err = handleAliases.Sessions.resolve(sessionKey, agentSessionAliasPrefix, "agent session")
			if err != nil {
				return nil, nil, err
			}
		}
		result, err := b.AgentSessions.Resume(ctx, actualSessionID)
		if err != nil {
			return nil, nil, err
		}
		aliasedResult := aliasAgentStatusResult(result, handleAliases)
		aliasedSessionID := actualSessionID
		if aliasedResult != nil {
			aliasedSessionID = firstNonEmptyToolValue(aliasedResult.SessionID, aliasedResult.ID)
		}
		return aliasedResult, attachCacheSafeSummary(map[string]interface{}{
			"session_id":    actualSessionID,
			"session_alias": aliasedSessionID,
			"status":        valueOrEmptyAgentStatus(result),
		}, agentStatusCacheSafeSummary(aliasedResult)), nil

	case ToolSubagentApplyWorktree:
		if b.AgentSessions == nil {
			return nil, nil, fmt.Errorf("agent session controller is not configured")
		}
		request := ApplyAgentWorktreeArgs{}
		if value, ok := args["id"].(string); ok {
			request.ID = strings.TrimSpace(value)
		}
		if value, ok := args["session_id"].(string); ok && strings.TrimSpace(request.ID) == "" {
			request.SessionID = strings.TrimSpace(value)
		}
		request.Paths = coerceStringSlice(args["paths"])
		if value, ok := args["keep"].(bool); ok {
			request.Keep = value
		}
		if value, ok := args["force"].(bool); ok {
			request.Force = value
		}
		sessionRef := strings.TrimSpace(firstNonEmptyToolValue(request.ID, request.SessionID))
		if sessionRef == "" {
			return nil, nil, fmt.Errorf("id is required")
		}
		actualSessionID := sessionRef
		if handleAliases != nil {
			actualSessionID, _, err = handleAliases.Sessions.resolve(sessionRef, agentSessionAliasPrefix, "agent session")
			if err != nil {
				return nil, nil, err
			}
		}
		if err := b.rejectTeamTeammateAgentRefs(ctx, sessionID, ToolSubagentApplyWorktree, actualSessionID); err != nil {
			return nil, nil, err
		}
		if err := b.rejectSelfWorktreeOperation(sessionID, actualSessionID, ToolSubagentApplyWorktree); err != nil {
			return nil, nil, err
		}
		if strings.TrimSpace(request.ID) != "" {
			request.ID = actualSessionID
		} else {
			request.SessionID = actualSessionID
		}
		result, err := b.AgentSessions.ApplyWorktree(ctx, request)
		if err != nil {
			return nil, nil, err
		}
		aliasedResult := aliasAgentWorktreeResult(result, handleAliases)
		aliasedSessionID := actualSessionID
		if aliasedResult != nil {
			aliasedSessionID = firstNonEmptyToolValue(aliasedResult.SessionID, aliasedResult.ID)
		}
		return aliasedResult, attachCacheSafeSummary(map[string]interface{}{
			"session_id":    actualSessionID,
			"session_alias": aliasedSessionID,
			"action":        valueOrEmptyWorktreeAction(result),
			"applied":       result != nil && result.Applied,
			"removed":       result != nil && result.Removed,
			"kept":          result != nil && result.Kept,
			"worktree_path": valueOrEmptyWorktreePath(result),
		}, agentWorktreeCacheSafeSummary(aliasedResult)), nil

	case ToolSubagentDiscardWorktree:
		if b.AgentSessions == nil {
			return nil, nil, fmt.Errorf("agent session controller is not configured")
		}
		request := DiscardAgentWorktreeArgs{}
		if value, ok := args["id"].(string); ok {
			request.ID = strings.TrimSpace(value)
		}
		if value, ok := args["session_id"].(string); ok && strings.TrimSpace(request.ID) == "" {
			request.SessionID = strings.TrimSpace(value)
		}
		sessionRef := strings.TrimSpace(firstNonEmptyToolValue(request.ID, request.SessionID))
		if sessionRef == "" {
			return nil, nil, fmt.Errorf("id is required")
		}
		actualSessionID := sessionRef
		if handleAliases != nil {
			actualSessionID, _, err = handleAliases.Sessions.resolve(sessionRef, agentSessionAliasPrefix, "agent session")
			if err != nil {
				return nil, nil, err
			}
		}
		if err := b.rejectTeamTeammateAgentRefs(ctx, sessionID, ToolSubagentDiscardWorktree, actualSessionID); err != nil {
			return nil, nil, err
		}
		if err := b.rejectSelfWorktreeOperation(sessionID, actualSessionID, ToolSubagentDiscardWorktree); err != nil {
			return nil, nil, err
		}
		if strings.TrimSpace(request.ID) != "" {
			request.ID = actualSessionID
		} else {
			request.SessionID = actualSessionID
		}
		result, err := b.AgentSessions.DiscardWorktree(ctx, request)
		if err != nil {
			return nil, nil, err
		}
		aliasedResult := aliasAgentWorktreeResult(result, handleAliases)
		aliasedSessionID := actualSessionID
		if aliasedResult != nil {
			aliasedSessionID = firstNonEmptyToolValue(aliasedResult.SessionID, aliasedResult.ID)
		}
		return aliasedResult, attachCacheSafeSummary(map[string]interface{}{
			"session_id":    actualSessionID,
			"session_alias": aliasedSessionID,
			"action":        valueOrEmptyWorktreeAction(result),
			"discarded":     result != nil && result.Discarded,
			"removed":       result != nil && result.Removed,
			"worktree_path": valueOrEmptyWorktreePath(result),
		}, agentWorktreeCacheSafeSummary(aliasedResult)), nil

	case ToolTeamSpawn:
		if b.TeamStore == nil {
			return nil, nil, fmt.Errorf("team store is not configured")
		}
		request := SpawnTeamArgs{}
		if err := validateSpawnTeamArgTypes(args); err != nil {
			return nil, nil, err
		}
		if value, ok := args["team_id"].(string); ok {
			request.TeamID = strings.TrimSpace(value)
			if err := rejectRenderedPlaceholderID(ToolTeamSpawn, "team_id", request.TeamID); err != nil {
				return nil, nil, err
			}
		}
		if value, ok := args["workspace_id"].(string); ok {
			request.WorkspaceID = strings.TrimSpace(value)
		}
		if value, ok := args["lead_session_id"].(string); ok {
			request.LeadSessionID = strings.TrimSpace(value)
		}
		if isCurrentPlaceholder(request.LeadSessionID) {
			request.LeadSessionID = strings.TrimSpace(sessionID)
		}
		if currentSessionID := strings.TrimSpace(sessionID); currentSessionID != "" {
			// For chat-originated team_spawn calls, keep the lead bound to the
			// current session. This prevents the model from inventing a detached
			// lead_session_id that would break ambient team state and prompt gating.
			request.LeadSessionID = currentSessionID
		}
		if value, ok := args["workspace_id"].(string); ok {
			request.WorkspaceID = strings.TrimSpace(value)
			if isOptionalIdentityPlaceholder(request.WorkspaceID) {
				request.WorkspaceID = ""
			}
		}
		if value, ok := args["strategy"].(string); ok {
			request.Strategy = strings.TrimSpace(value)
		}
		if value, ok := args["status"].(string); ok {
			request.Status = strings.TrimSpace(value)
		}
		// Numeric reads go through toolArgInt64 so every JSON spelling reaches
		// the request; the previous float64/int assertions dropped json.Number
		// and Go-native int64/uint values that validateSpawnTeamArgTypes accepts.
		if value, ok, err := toolArgInt64(ToolTeamSpawn, args, "max_teammates"); err != nil {
			return nil, nil, err
		} else if ok {
			request.MaxTeammates = int(value)
		}
		if value, ok, err := toolArgInt64(ToolTeamSpawn, args, "max_writers"); err != nil {
			return nil, nil, err
		} else if ok {
			request.MaxWriters = int(value)
		}
		if value, ok := args["allow_existing"].(bool); ok {
			request.AllowExisting = &value
		}
		if value, ok := args["auto_start"].(bool); ok {
			request.AutoStart = &value
		}
		if raw, ok := args["teammates"]; ok {
			entries, err := coerceObjectArray(raw, "teammates")
			if err != nil {
				return nil, nil, err
			}
			for index, entry := range entries {
				if err := validateSpawnTeamTeammateTypes(index, entry); err != nil {
					return nil, nil, err
				}
				spec := SpawnTeammateSpec{}
				if value, ok := entry["id"].(string); ok {
					spec.ID = strings.TrimSpace(value)
					if isOptionalIdentityPlaceholder(spec.ID) {
						spec.ID = ""
					}
				}
				if value, ok := entry["name"].(string); ok {
					spec.Name = strings.TrimSpace(value)
				}
				if value, ok := entry["profile"].(string); ok {
					spec.Profile = strings.TrimSpace(value)
				}
				if value, ok := entry["session_id"].(string); ok {
					spec.SessionID = strings.TrimSpace(value)
					if isOptionalIdentityPlaceholder(spec.SessionID) {
						spec.SessionID = ""
					}
				}
				if value, ok := entry["state"].(string); ok {
					spec.State = strings.TrimSpace(value)
				}
				if caps := coerceStringSlice(entry["capabilities"]); len(caps) > 0 {
					spec.Capabilities = caps
				}
				request.Teammates = append(request.Teammates, spec)
			}
		}
		if raw, ok := args["tasks"]; ok {
			entries, err := coerceObjectArray(raw, "tasks")
			if err != nil {
				return nil, nil, err
			}
			for index, entry := range entries {
				if err := validateSpawnTeamTaskTypes(index, entry); err != nil {
					return nil, nil, err
				}
				spec := SpawnTaskSpec{}
				if value, ok := entry["id"].(string); ok {
					spec.ID = strings.TrimSpace(value)
					if isOptionalIdentityPlaceholder(spec.ID) {
						spec.ID = ""
					}
				}
				if value, ok := entry["title"].(string); ok {
					spec.Title = strings.TrimSpace(value)
				}
				if value, ok := entry["goal"].(string); ok {
					spec.Goal = strings.TrimSpace(value)
				}
				if value, ok := entry["difficulty"].(string); ok {
					difficulty, ok := team.NormalizeTaskDifficulty(value)
					if !ok {
						return nil, nil, fmt.Errorf("invalid task difficulty: %s", strings.TrimSpace(value))
					}
					spec.Difficulty = difficulty
				}
				if value, ok := entry["difficulty_rationale"].(string); ok {
					spec.DifficultyRationale = strings.TrimSpace(value)
				}
				if value, ok := entry["task_type"].(string); ok {
					spec.TaskType = strings.TrimSpace(value)
				}
				if value, ok := entry["task_subject"].(string); ok {
					spec.TaskSubject = strings.TrimSpace(value)
				}
				spec.Inputs = coerceStringSlice(entry["inputs"])
				spec.ReadPaths = coerceStringSlice(entry["read_paths"])
				spec.WritePaths = coerceStringSlice(entry["write_paths"])
				spec.Deliverables = coerceStringSlice(entry["deliverables"])
				if value, ok, err := toolArgInt64("team_spawn tasks[]", entry, "priority"); err != nil {
					return nil, nil, err
				} else if ok {
					spec.Priority = int(value)
				}
				if value, ok := entry["assignee"].(string); ok {
					spec.Assignee = strings.TrimSpace(value)
				}
				spec.DependsOn = coerceStringSlice(entry["depends_on"])
				request.Tasks = append(request.Tasks, spec)
			}
		}
		preparedTaskSpecs, err := b.prepareSpawnTaskSpecs(request.Tasks)
		if err != nil {
			return nil, nil, err
		}
		request.Tasks = preparedTaskSpecs

		allowExisting := true
		if request.AllowExisting != nil {
			allowExisting = *request.AllowExisting
		}
		autoStart := true
		if request.AutoStart != nil {
			autoStart = *request.AutoStart
		}

		var createdTeam bool
		var teamID string
		if strings.TrimSpace(request.TeamID) != "" {
			teamID = strings.TrimSpace(request.TeamID)
			existing, err := b.TeamStore.GetTeam(ctx, teamID)
			if err != nil {
				return nil, nil, err
			}
			if existing != nil {
				if !allowExisting {
					return nil, nil, fmt.Errorf("team_id already exists")
				}
				if team.IsTerminalTeamStatus(existing.Status) ||
					(strings.TrimSpace(existing.LeadSessionID) != "" &&
						strings.TrimSpace(request.LeadSessionID) != "" &&
						!strings.EqualFold(strings.TrimSpace(existing.LeadSessionID), strings.TrimSpace(request.LeadSessionID))) {
					teamID = b.nextAvailableTeamID(ctx, teamID)
					status, err := parseTeamStatus(request.Status)
					if err != nil {
						return nil, nil, err
					}
					teamRecord := team.Team{
						ID:            teamID,
						WorkspaceID:   request.WorkspaceID,
						LeadSessionID: request.LeadSessionID,
						Status:        status,
						Strategy:      request.Strategy,
						MaxTeammates:  request.MaxTeammates,
						MaxWriters:    request.MaxWriters,
					}
					createdID, err := b.TeamStore.CreateTeam(ctx, teamRecord)
					if err != nil {
						return nil, nil, err
					}
					teamID = createdID
					createdTeam = true
				}
			} else {
				status, err := parseTeamStatus(request.Status)
				if err != nil {
					return nil, nil, err
				}
				teamRecord := team.Team{
					ID:            teamID,
					WorkspaceID:   request.WorkspaceID,
					LeadSessionID: request.LeadSessionID,
					Status:        status,
					Strategy:      request.Strategy,
					MaxTeammates:  request.MaxTeammates,
					MaxWriters:    request.MaxWriters,
				}
				createdID, err := b.TeamStore.CreateTeam(ctx, teamRecord)
				if err != nil {
					return nil, nil, err
				}
				teamID = createdID
				createdTeam = true
			}
		} else {
			status, err := parseTeamStatus(request.Status)
			if err != nil {
				return nil, nil, err
			}
			teamRecord := team.Team{
				WorkspaceID:   request.WorkspaceID,
				LeadSessionID: request.LeadSessionID,
				Status:        status,
				Strategy:      request.Strategy,
				MaxTeammates:  request.MaxTeammates,
				MaxWriters:    request.MaxWriters,
			}
			createdID, err := b.TeamStore.CreateTeam(ctx, teamRecord)
			if err != nil {
				return nil, nil, err
			}
			teamID = createdID
			createdTeam = true
		}

		request.Teammates, err = b.ensureAutoStartTeammates(ctx, teamID, request, autoStart)
		if err != nil {
			return nil, nil, err
		}
		teammateIDs := make([]string, 0, len(request.Teammates))
		if allocator, ok := b.TeamDispatcher.(interface {
			EnsureTeammateSessionIDs(teamID string, specs []SpawnTeammateSpec) []SpawnTeammateSpec
		}); ok {
			request.Teammates = allocator.EnsureTeammateSessionIDs(teamID, request.Teammates)
		}
		var teammateProjector TeamTeammateAgentProjector
		if projector, ok := b.TeamDispatcher.(TeamTeammateAgentProjector); ok {
			teammateProjector = projector
		}
		for _, spec := range request.Teammates {
			state, err := parseTeammateState(spec.State)
			if err != nil {
				return nil, nil, err
			}
			teammate := team.Teammate{
				ID:           strings.TrimSpace(spec.ID),
				TeamID:       teamID,
				Name:         strings.TrimSpace(spec.Name),
				Profile:      strings.TrimSpace(spec.Profile),
				SessionID:    strings.TrimSpace(spec.SessionID),
				State:        state,
				Capabilities: append([]string(nil), spec.Capabilities...),
			}
			var previous *team.Teammate
			if teammateProjector != nil && strings.TrimSpace(teammate.ID) != "" {
				previous, err = b.TeamStore.GetTeammate(ctx, teammate.ID)
				if err != nil {
					return nil, nil, err
				}
			}
			id, err := b.TeamStore.UpsertTeammate(ctx, teammate)
			if err != nil {
				return nil, nil, err
			}
			if teammateProjector != nil {
				updated, err := b.TeamStore.GetTeammate(ctx, id)
				if err != nil {
					return nil, nil, err
				}
				if updated == nil {
					teammate.ID = id
					updated = &teammate
				}
				if err := teammateProjector.SyncTeamTeammateAgent(ctx, previous, *updated); err != nil {
					return nil, nil, err
				}
			}
			teammateIDs = append(teammateIDs, id)
		}

		taskIDs := make([]string, 0, len(request.Tasks))
		taskIndex := make(map[string]string, len(request.Tasks))
		resolvedTaskSpecs := make([]SpawnTaskSpec, len(request.Tasks))
		copy(resolvedTaskSpecs, request.Tasks)
		resolvedTaskIDs := make(map[string]string, len(resolvedTaskSpecs))
		for index := range resolvedTaskSpecs {
			specID := strings.TrimSpace(resolvedTaskSpecs[index].ID)
			if specID == "" {
				continue
			}
			if existingTask, err := b.TeamStore.GetTask(ctx, specID); err == nil && existingTask != nil {
				if strings.TrimSpace(existingTask.TeamID) == strings.TrimSpace(teamID) && (existingTask.Status == team.TaskStatusPending || existingTask.Status == team.TaskStatusReady || existingTask.Status == team.TaskStatusRunning || existingTask.Status == team.TaskStatusBlocked) {
					resolvedTaskIDs[specID] = specID
					continue
				}
				resolvedTaskSpecs[index].ID = b.nextAvailableTaskID(ctx, specID)
			} else if err != nil {
				return nil, nil, err
			}
			resolvedTaskIDs[specID] = strings.TrimSpace(resolvedTaskSpecs[index].ID)
		}
		taskRegistry := team.NewAgentControlTaskRegistry(b.TeamStore)
		for _, spec := range resolvedTaskSpecs {
			taskID := strings.TrimSpace(spec.ID)
			if taskID != "" {
				if existingTask, err := b.TeamStore.GetTask(ctx, taskID); err == nil && existingTask != nil && strings.TrimSpace(existingTask.TeamID) == strings.TrimSpace(teamID) {
					taskIDs = append(taskIDs, existingTask.ID)
					if strings.TrimSpace(spec.ID) != "" {
						taskIndex[strings.TrimSpace(spec.ID)] = existingTask.ID
					}
					continue
				} else if err != nil {
					return nil, nil, err
				}
			}
			created, err := taskRegistry.CreateAgentControlTask(ctx, agentcontrol.TaskCreateRequest{
				ID:                  taskID,
				Workflow:            agentcontrol.WorkflowSpawnTeam,
				TeamID:              teamID,
				Title:               strings.TrimSpace(spec.Title),
				Goal:                strings.TrimSpace(spec.Goal),
				Difficulty:          strings.TrimSpace(spec.Difficulty),
				DifficultyRationale: strings.TrimSpace(spec.DifficultyRationale),
				TaskType:            strings.TrimSpace(spec.TaskType),
				TaskSubject:         strings.TrimSpace(spec.TaskSubject),
				Priority:            spec.Priority,
				Assignee:            strings.TrimSpace(spec.Assignee),
				Inputs:              append([]string(nil), spec.Inputs...),
				ReadPaths:           append([]string(nil), spec.ReadPaths...),
				WritePaths:          append([]string(nil), spec.WritePaths...),
				Deliverables:        append([]string(nil), spec.Deliverables...),
			})
			if err != nil {
				return nil, nil, err
			}
			if created == nil || strings.TrimSpace(created.ID) == "" {
				return nil, nil, fmt.Errorf("task creation did not return a task id")
			}
			createdID := strings.TrimSpace(created.ID)
			taskIDs = append(taskIDs, createdID)
			if strings.TrimSpace(spec.ID) != "" {
				taskIndex[strings.TrimSpace(spec.ID)] = createdID
			}
		}

		for _, spec := range resolvedTaskSpecs {
			if len(spec.DependsOn) == 0 {
				continue
			}
			if strings.TrimSpace(spec.ID) == "" {
				return nil, nil, fmt.Errorf("task depends_on requires explicit task id")
			}
			dependencyWriter := team.NewAgentControlTaskRegistry(b.TeamStore)
			taskID := taskIndex[strings.TrimSpace(spec.ID)]
			if taskID == "" {
				return nil, nil, fmt.Errorf("task id %s was not created", strings.TrimSpace(spec.ID))
			}
			for _, dep := range spec.DependsOn {
				dep = strings.TrimSpace(dep)
				if dep == "" {
					continue
				}
				if mapped, ok := resolvedTaskIDs[dep]; ok && mapped != "" {
					dep = mapped
				}
				depID := taskIndex[dep]
				if depID == "" {
					return nil, nil, fmt.Errorf("dependency %s not found", dep)
				}
				if err := dependencyWriter.CreateAgentControlTaskDependency(ctx, agentcontrol.TaskDependencyCreateRequest{
					Workflow:    agentcontrol.WorkflowSpawnTeam,
					TeamID:      teamID,
					TaskID:      taskID,
					DependsOnID: depID,
				}); err != nil {
					return nil, nil, err
				}
			}
		}

		autoStarted := false
		startResult := SpawnTeamStartResult{
			Requested: autoStart,
			Status:    "not_requested",
		}
		// P0-2：先问执行侧是否真的可用。历史上这里只看 b.TeamLifecycleChanged
		// 是否非空，于是「有生命周期触发器」被当成「有执行者」：在
		// agent_control store 缺失（sources.agents=not_configured）的进程里，
		// team_spawn 仍返回 created_team=true / auto_started=true，
		// 而任务永远停在 ready，调用方无从分辨。
		executor := ExecutorAvailability{Durable: true, RegistryAvailable: true}
		if b.ExecutorProbe != nil {
			executor = b.ExecutorProbe()
		}
		executorReady := executor.Ready()
		if autoStart {
			switch {
			case !executorReady:
				startResult.Status = "blocked_no_executor"
				startResult.NextAction = executor.NextAction("team tasks were created but cannot be dispatched")
			case b.TeamLifecycleChanged == nil:
				startResult.Status = "unavailable"
				startResult.NextAction = "execution was not triggered because this broker has no Team lifecycle host; configure the host before relying on background execution"
			default:
				b.notifyTeamLifecycleChanged()
				autoStarted = true
				startResult.Status = "lifecycle_sync_requested"
			}
		}
		preflightResult := SpawnTeamPreflightResult{
			Status:     "not_run",
			Capability: "unsupported",
			Reason:     "team_spawn uses the legacy Team compatibility path and does not evaluate an independent product Team Run preflight",
		}
		if !executorReady {
			// 执行侧不可用时，把 preflight 从「没跑」升级为「跑了且失败」，
			// 这是调用方能判别「排队中」与「根本没人执行」的唯一信号。
			preflightResult = SpawnTeamPreflightResult{
				Status:     "failed",
				Capability: "executor_availability",
				Reason:     executor.ReasonText(),
			}
		}
		capabilities := map[string]string{
			"team_wait":               "supported",
			"team_event_cursor":       "unsupported",
			"team_lifecycle_sync":     "unsupported",
			"product_run_resource":    "unsupported",
			"product_run_preflight":   "unsupported",
			"independent_run_history": "unsupported",
		}
		if b.TeamLifecycleChanged != nil {
			capabilities["team_lifecycle_sync"] = "supported"
		}
		rawMeta := map[string]interface{}{
			"operation":            ToolTeamSpawn,
			"team_id":              teamID,
			"run_id":               teamID,
			"compatibility_mode":   "legacy_team_view",
			"created_team":         createdTeam,
			"auto_start_requested": autoStart,
			"auto_started":         autoStarted,
			"start_result":         startResult,
			"preflight":            preflightResult,
			"capabilities":         capabilities,
		}
		if len(taskIDs) == 1 {
			rawMeta["task_id"] = taskIDs[0]
		}
		result := SpawnTeamResult{
			Operation:          ToolTeamSpawn,
			TeamID:             teamID,
			RunID:              teamID,
			CompatibilityMode:  "legacy_team_view",
			Capabilities:       capabilities,
			Preflight:          preflightResult,
			StartResult:        startResult,
			CreatedTeam:        createdTeam,
			AutoStartRequested: autoStart,
			AutoStarted:        autoStarted,
			TeammateIDs:        teammateIDs,
			TaskIDs:            taskIDs,
			TeammateCount:      len(teammateIDs),
			TaskCount:          len(taskIDs),
		}
		if sequenceStore, ok := b.TeamStore.(team.TeamEventSequenceStore); ok {
			if eventSeq, err := sequenceStore.LastTeamEventSeq(ctx, teamID); err == nil {
				result.EventSeq = eventSeq
				result.Capabilities["team_event_cursor"] = "supported"
				rawMeta["event_seq"] = eventSeq
			} else {
				// Keep the distinction between stores without the cursor contract
				// and stores whose cursor read failed for this invocation.
				result.Capabilities["team_event_cursor"] = "unavailable"
			}
			rawMeta["capabilities"] = result.Capabilities
		}
		return result, attachCacheSafeSummary(rawMeta, spawnTeamCacheSafeSummary(result)), nil

	case ToolTeamWait:
		request := WaitTeamArgs{}
		if value, ok := args["team_id"].(string); ok {
			request.TeamID = strings.TrimSpace(value)
		}
		if value, ok, err := toolArgInt64(ToolTeamWait, args, "after_seq"); err != nil {
			return nil, nil, err
		} else if ok {
			request.AfterSeq = value
		}
		if value, ok, err := brokerToolArgInt(ToolTeamWait, args, "timeout_ms"); err != nil {
			return nil, nil, err
		} else if ok {
			request.TimeoutMs = value
		}
		if value, ok, err := brokerToolArgInt(ToolTeamWait, args, "limit"); err != nil {
			return nil, nil, err
		} else if ok {
			request.Limit = value
		}
		if value, ok := args["require_summary"].(bool); ok {
			request.RequireSummary = &value
		}
		result, err := b.executeWaitTeam(ctx, sessionID, request)
		if err != nil {
			return nil, nil, err
		}
		return result, attachCacheSafeSummary(map[string]interface{}{
			"team_id":         result.TeamID,
			"status":          result.Status,
			"terminal":        result.Terminal,
			"summary_ready":   result.SummaryReady,
			"summary_state":   result.SummaryState,
			"timed_out":       result.TimedOut,
			"wait_timeout_ms": result.WaitTimeoutMs,
			// Same echo as subagent_wait: the model must be able to see that its
			// requested team window was normalized, not silently replaced.
			"wait_timeout_requested_ms": result.WaitTimeoutRequestedMs,
			"wait_timeout_clamped":      result.WaitTimeoutClamped,
			"execution_continues":       result.ExecutionContinues,
			"next_action":               result.NextAction,
			"next_cursor":               result.NextCursor,
			"latest_seq":                result.LatestSeq,
			// Same ledger echo as subagent_wait: pending_count is the number of
			// non-terminal task rows in the team view (plan §C3-4 / AC-P2-4g).
			"pending_count":  result.PendingCount,
			"terminal_count": result.TerminalCount,
			"waited_ms":      result.WaitedMs,
		}, waitTeamCacheSafeSummary(result)), nil

	case ToolTeamSend:
		if b.TeamStore == nil {
			return nil, nil, fmt.Errorf("team store is not configured")
		}
		request := SendTeamMessageArgs{}
		if value, ok := args["team_id"].(string); ok {
			request.TeamID = strings.TrimSpace(value)
		}
		if value, ok := args["to_agent"].(string); ok {
			request.ToAgent = strings.TrimSpace(value)
		}
		if value, ok := args["kind"].(string); ok {
			request.Kind = strings.TrimSpace(value)
		}
		if value, ok := args["body"].(string); ok {
			request.Body = strings.TrimSpace(value)
		}
		if value, ok := args["task_id"].(string); ok {
			request.TaskID = strings.TrimSpace(value)
		}
		if value, ok := args["metadata"].(map[string]interface{}); ok {
			request.Metadata = value
		}
		if request.Body == "" {
			return nil, nil, fmt.Errorf("body is required")
		}
		teamID, agentID, currentTaskID, err := b.resolveTeamScope(ctx, sessionID, request.TeamID)
		if err != nil {
			return nil, nil, err
		}
		taskID := firstNonEmptyString(request.TaskID, currentTaskID)
		message := team.MailMessage{
			TeamID:    teamID,
			FromAgent: agentID,
			ToAgent:   firstNonEmptyString(request.ToAgent, "*"),
			Kind:      firstNonEmptyString(request.Kind, "info"),
			Body:      request.Body,
			Metadata:  request.Metadata,
		}
		if taskID != "" {
			message.TaskID = &taskID
		}
		messageID, err := team.NewMailboxService(b.TeamStore).Send(ctx, message)
		if err != nil {
			return nil, nil, err
		}
		message.ID = messageID
		if b.TeamDispatcher != nil {
			if dispatchErr := b.TeamDispatcher.DispatchTeamMailboxMessage(ctx, message); dispatchErr != nil {
				rawMeta := map[string]interface{}{
					"team_id":        teamID,
					"from_agent":     agentID,
					"to_agent":       message.ToAgent,
					"dispatch_error": dispatchErr.Error(),
				}
				result := SendTeamMessageResult{
					MessageID: messageID,
					TeamID:    teamID,
					FromAgent: agentID,
					ToAgent:   message.ToAgent,
					Kind:      message.Kind,
					TaskID:    taskID,
				}
				return result, attachCacheSafeSummary(rawMeta, sendTeamMessageCacheSafeSummary(result)), nil
			}
		}
		result := SendTeamMessageResult{
			MessageID: messageID,
			TeamID:    teamID,
			FromAgent: agentID,
			ToAgent:   message.ToAgent,
			Kind:      message.Kind,
			TaskID:    taskID,
		}
		return result, attachCacheSafeSummary(map[string]interface{}{
			"team_id":    teamID,
			"from_agent": agentID,
			"to_agent":   message.ToAgent,
		}, sendTeamMessageCacheSafeSummary(result)), nil

	case ToolTeamMailbox:
		if b.TeamStore == nil {
			return nil, nil, fmt.Errorf("team store is not configured")
		}
		request := ReadMailboxDigestArgs{}
		if value, ok := args["team_id"].(string); ok {
			request.TeamID = strings.TrimSpace(value)
		}
		if value, ok := args["agent_id"].(string); ok {
			request.AgentID = strings.TrimSpace(value)
		}
		if value, ok, err := brokerToolArgInt(ToolTeamMailbox, args, "limit"); err != nil {
			return nil, nil, err
		} else if ok {
			request.Limit = value
		}
		if value, ok := args["mark_read"].(bool); ok {
			request.MarkRead = &value
		}
		teamID, defaultAgentID, _, err := b.resolveTeamScope(ctx, sessionID, request.TeamID)
		if err != nil {
			return nil, nil, err
		}
		agentID := firstNonEmptyString(request.AgentID, defaultAgentID)
		if agentID == "" {
			return nil, nil, fmt.Errorf("agent id is required")
		}
		markedRead := true
		if request.MarkRead != nil {
			markedRead = *request.MarkRead
		}
		digestResult, err := team.NewMailboxService(b.TeamStore).ReadDigest(ctx, teamID, agentID, request.Limit, markedRead)
		if err != nil {
			return nil, nil, err
		}
		if digestResult == nil {
			digestResult = &team.MailboxDigest{}
		}
		result := ReadMailboxDigestResult{
			TeamID:       teamID,
			AgentID:      agentID,
			Digest:       digestResult.Digest,
			MessageIDs:   append([]string(nil), digestResult.MessageIDs...),
			MessageCount: digestResult.MessageCount,
			MarkedRead:   digestResult.MarkedRead,
		}
		return result, attachCacheSafeSummary(map[string]interface{}{
			"team_id":       teamID,
			"agent_id":      agentID,
			"message_count": digestResult.MessageCount,
			"marked_read":   digestResult.MarkedRead,
		}, readMailboxDigestCacheSafeSummary(result)), nil

	case ToolTeamTaskSpec:
		if b.TeamStore == nil {
			return nil, nil, fmt.Errorf("team store is not configured")
		}
		request := ReadTaskSpecArgs{}
		if value, ok := args["team_id"].(string); ok {
			request.TeamID = strings.TrimSpace(value)
		}
		if value, ok := args["task_id"].(string); ok {
			request.TaskID = strings.TrimSpace(value)
		}
		_, _, task, err := b.loadScopedTask(ctx, sessionID, request.TeamID, request.TaskID)
		if err != nil {
			return nil, nil, err
		}
		result := buildTaskSpecResult(task)
		return result, attachCacheSafeSummary(map[string]interface{}{
			"team_id": task.TeamID,
			"task_id": task.ID,
			"status":  string(task.Status),
		}, readTaskSpecCacheSafeSummary(result)), nil

	case ToolTeamTaskContext:
		if b.TeamStore == nil {
			return nil, nil, fmt.Errorf("team store is not configured")
		}
		request := ReadTaskContextArgs{}
		if value, ok := args["team_id"].(string); ok {
			request.TeamID = strings.TrimSpace(value)
		}
		if value, ok := args["task_id"].(string); ok {
			request.TaskID = strings.TrimSpace(value)
		}
		if value, ok := args["include_dependencies"].(bool); ok {
			request.IncludeDependencies = &value
		}
		if value, ok := args["include_mailbox"].(bool); ok {
			request.IncludeMailbox = &value
		}
		if value, ok, err := brokerToolArgInt(ToolTeamTaskContext, args, "mailbox_limit"); err != nil {
			return nil, nil, err
		} else if ok {
			request.MailboxLimit = value
		}
		if value, ok := args["mark_read"].(bool); ok {
			request.MarkRead = &value
		}
		if value, ok, err := brokerToolArgInt(ToolTeamTaskContext, args, "context_budget"); err != nil {
			return nil, nil, err
		} else if ok {
			request.ContextBudget = value
		}
		teamID, agentID, task, err := b.loadScopedTask(ctx, sessionID, request.TeamID, request.TaskID)
		if err != nil {
			return nil, nil, err
		}
		result := ReadTaskContextResult{
			Spec: buildTaskSpecResult(task),
		}

		builder := team.NewContextBuilder(b.TeamStore)
		if digest, digestErr := builder.Build(ctx, teamID, task.ID, request.ContextBudget); digestErr != nil {
			return nil, nil, digestErr
		} else if digest != nil {
			result.TeamContext = strings.TrimSpace(digest.Summary)
		}

		includeDependencies := true
		if request.IncludeDependencies != nil {
			includeDependencies = *request.IncludeDependencies
		}
		if includeDependencies {
			if deps, depsErr := b.TeamStore.ListTaskDependencies(ctx, task.ID); depsErr != nil {
				return nil, nil, depsErr
			} else if len(deps) > 0 {
				result.Dependencies = append([]string(nil), deps...)
			}
			if dependents, dependentsErr := b.TeamStore.ListTaskDependents(ctx, task.ID); dependentsErr != nil {
				return nil, nil, dependentsErr
			} else if len(dependents) > 0 {
				result.Dependents = append([]string(nil), dependents...)
			}
		}

		includeMailbox := true
		if request.IncludeMailbox != nil {
			includeMailbox = *request.IncludeMailbox
		}
		if includeMailbox && agentID != "" {
			markRead := true
			if request.MarkRead != nil {
				markRead = *request.MarkRead
			}
			mailbox := team.NewMailboxService(b.TeamStore)
			digestResult, digestErr := mailbox.ReadDigest(ctx, teamID, agentID, request.MailboxLimit, markRead)
			if digestErr != nil {
				return nil, nil, digestErr
			}
			if digestResult != nil {
				result.MailboxDigest = digestResult.Digest
				result.MessageIDs = append([]string(nil), digestResult.MessageIDs...)
				result.MessageCount = digestResult.MessageCount
				result.MarkedRead = digestResult.MarkedRead
			}
		}

		return result, attachCacheSafeSummary(map[string]interface{}{
			"team_id":             teamID,
			"task_id":             task.ID,
			"message_count":       result.MessageCount,
			"dependency_count":    len(result.Dependencies),
			"dependent_count":     len(result.Dependents),
			"mailbox_marked_read": result.MarkedRead,
		}, readTaskContextCacheSafeSummary(result)), nil

	case ToolTeamTaskBlock:
		request := ReportTaskOutcomeArgs{}
		if value, ok := args["team_id"].(string); ok {
			request.TeamID = strings.TrimSpace(value)
		}
		if value, ok := args["task_id"].(string); ok {
			request.TaskID = strings.TrimSpace(value)
		}
		if value, ok := args["task_status"].(string); ok {
			request.TaskStatus = strings.TrimSpace(value)
		}
		if value, ok := args["summary"].(string); ok {
			request.Summary = strings.TrimSpace(value)
		}
		if value, ok := args["blocker"].(string); ok {
			request.Blocker = strings.TrimSpace(value)
		}
		if value, ok := args["handoff_to"].(string); ok {
			request.HandoffTo = strings.TrimSpace(value)
		}
		if value, ok := args["fencing_token"].(string); ok {
			request.FencingToken = strings.TrimSpace(value)
		}
		if value, ok := args["notify_lead"].(bool); ok {
			request.NotifyLead = &value
		}
		if value, ok := args["auto_replan"].(bool); ok {
			request.AutoReplan = &value
		}
		// Team outcome execution always resolves through an active scoped task.
		result, meta, err := b.executeReportTaskOutcome(ctx, sessionID, request, team.TaskOutcomeBlocked, false, team.TaskOutcomeBlocked, team.TaskOutcomeHandoff)
		if err != nil {
			return nil, nil, err
		}
		return BlockCurrentTaskResult(result), meta, nil

	case ToolTeamTaskReport:
		request := ReportTaskOutcomeArgs{}
		if value, ok := args["team_id"].(string); ok {
			request.TeamID = strings.TrimSpace(value)
		}
		if value, ok := args["task_id"].(string); ok {
			request.TaskID = strings.TrimSpace(value)
		}
		if value, ok := args["task_status"].(string); ok {
			request.TaskStatus = strings.TrimSpace(value)
		}
		if value, ok := args["summary"].(string); ok {
			request.Summary = strings.TrimSpace(value)
		}
		if value, ok := args["blocker"].(string); ok {
			request.Blocker = strings.TrimSpace(value)
		}
		if value, ok := args["handoff_to"].(string); ok {
			request.HandoffTo = strings.TrimSpace(value)
		}
		if value, ok := args["fencing_token"].(string); ok {
			request.FencingToken = strings.TrimSpace(value)
		}
		if value, ok := args["result_ref"].(string); ok {
			request.ResultRef = strings.TrimSpace(value)
		}
		if value, ok := args["notify_lead"].(bool); ok {
			request.NotifyLead = &value
		}
		if value, ok := args["auto_replan"].(bool); ok {
			request.AutoReplan = &value
		}
		// Team outcome execution always resolves through an active scoped task.
		return b.executeReportTaskOutcome(ctx, sessionID, request, "", true, team.TaskOutcomeDone, team.TaskOutcomeFailed, team.TaskOutcomeBlocked, team.TaskOutcomeHandoff)

	case ToolScheduleCreate, ToolScheduleList, ToolScheduleUpdate, ToolScheduleDelete:
		return b.executeScheduleTool(ctx, sessionID, toolName, args)

	case ToolJobList:
		return b.executeJobList(ctx, sessionID, args)

	case ToolJobSearch:
		return b.executeJobSearch(ctx, sessionID, args)

	default:
		return nil, nil, fmt.Errorf("unknown broker tool: %s", toolName)
	}
}

func (b *Broker) nextAvailableTeamID(ctx context.Context, base string) string {
	base = strings.TrimSpace(base)
	if base == "" {
		base = "team"
	}
	candidate := base
	for index := 2; ; index++ {
		record, err := b.TeamStore.GetTeam(ctx, candidate)
		if err == nil && record == nil {
			return candidate
		}
		candidate = fmt.Sprintf("%s_v%d", base, index)
	}
}

func (b *Broker) nextAvailableTaskID(ctx context.Context, base string) string {
	base = strings.TrimSpace(base)
	if base == "" {
		base = "task"
	}
	candidate := base
	for index := 2; ; index++ {
		record, err := b.TeamStore.GetTask(ctx, candidate)
		if err == nil && record == nil {
			return candidate
		}
		candidate = fmt.Sprintf("%s_v%d", base, index)
	}
}

func isCurrentPlaceholder(value string) bool {
	return strings.EqualFold(strings.TrimSpace(value), "current")
}

// isOptionalIdentityPlaceholder reports whether an optional identity argument
// carries no usable value: the "current" keyword and the placeholder text a
// model copies out of an empty tool result both mean "omit this id and let the
// runtime generate or resolve it".
func isOptionalIdentityPlaceholder(value string) bool {
	return isCurrentPlaceholder(value) || isRenderedPlaceholderReference(value)
}

func (b *Broker) workspaceRoot() string {
	if b == nil || b.TeamClaims == nil {
		return ""
	}
	return b.TeamClaims.Root()
}

func (b *Broker) ensureAutoStartTeammates(ctx context.Context, teamID string, request SpawnTeamArgs, autoStart bool) ([]SpawnTeammateSpec, error) {
	specs := append([]SpawnTeammateSpec(nil), request.Teammates...)
	if !autoStart || len(request.Tasks) == 0 || len(specs) > 0 {
		return specs, nil
	}
	if b == nil || b.TeamStore == nil {
		return specs, nil
	}
	existing, err := b.TeamStore.ListTeammates(ctx, strings.TrimSpace(teamID))
	if err != nil {
		return nil, err
	}
	if len(existing) > 0 {
		return specs, nil
	}
	return synthesizeAutoStartTeammates(request.Tasks, request.MaxTeammates), nil
}

func synthesizeAutoStartTeammates(tasks []SpawnTaskSpec, maxTeammates int) []SpawnTeammateSpec {
	seen := make(map[string]struct{}, len(tasks))
	specs := make([]SpawnTeammateSpec, 0, len(tasks))
	for _, task := range tasks {
		assignee := strings.TrimSpace(task.Assignee)
		if assignee == "" {
			continue
		}
		key := strings.ToLower(assignee)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		specs = append(specs, SpawnTeammateSpec{
			ID:   assignee,
			Name: assignee,
		})
	}
	if len(specs) > 0 {
		return specs
	}

	count := len(tasks)
	if maxTeammates > 0 && count > maxTeammates {
		count = maxTeammates
	}
	if count <= 0 {
		return nil
	}
	specs = make([]SpawnTeammateSpec, 0, count)
	for index := 0; index < count; index++ {
		specs = append(specs, SpawnTeammateSpec{
			ID:   fmt.Sprintf("mate-%d", index+1),
			Name: fmt.Sprintf("Teammate %d", index+1),
		})
	}
	return specs
}

// spawnAgentMessageAliasKeys are the alternative keys callers use for the
// subagent_spawn task prompt. subagent_spawn_batch and team_spawn name the same concept
// `goal`, so prompts written for those tools routinely send it to subagent_spawn;
// silently ignoring it created a child session with an empty prompt, and the
// child then correctly reported that no task was visible in its context.
var spawnAgentMessageAliasKeys = []string{"goal", "task", "prompt"}

// spawnAgentToolArgKeys is the fail-closed allowlist of subagent_spawn arguments.
// Every key the broker consumes must be listed here: a key that is accepted but
// never read is a silent intent drop (callers used to pass tools_whitelist,
// which subagent_spawn does not implement).
var spawnAgentToolArgKeys = []string{
	"id", "session_id", "message", "goal", "task", "prompt",
	"agent_type", "difficulty", "difficulty_rationale",
	"task_type", "task_subject",
	"provider", "model", "reasoning_effort", "thinking_effort",
	"permission_mode", "completion_requirement", "completionRequirement",
	"isolation", "read_only", "shell", "fork_context", "fork_turns",
	"progress_timeout_sec", "approval_timeout_sec", "cancel_grace_sec",
}

// unsupportedSpawnAgentArgHint teaches the caller what to use instead of the
// rejected key. Empty means the generic message is enough.
func unsupportedSpawnAgentArgHint(key string) string {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "tools_whitelist", "tool_whitelist", "tools", "whitelist":
		return "subagent_spawn does not restrict the child tool surface; use read_only/permission_mode, or subagent_spawn_batch for per-task tools_whitelist"
	case "description", "content", "text", "instruction", "instructions", "task_description":
		return "did you mean message"
	case "objective", "task_goal", "goal_text":
		return "did you mean message (alias goal)"
	case "timeout_sec", "timeout", "deadline", "deadline_sec":
		return "child sessions have no model-set wall-clock limit; the parent controls lifetime with subagent_close/subagent_cancel (use progress_timeout_sec for stall detection), so omit this key"
	default:
		return ""
	}
}

// normalizeSpawnAgentToolArgs validates a subagent_spawn call and resolves its task
// prompt. It fails closed on unsupported keys and on a missing prompt so the
// caller can correct the call instead of receiving a child session that has no
// task in context.
func normalizeSpawnAgentToolArgs(args map[string]interface{}) (message string, alias string, err error) {
	allowed := make(map[string]struct{}, len(spawnAgentToolArgKeys))
	for _, key := range spawnAgentToolArgKeys {
		allowed[key] = struct{}{}
	}
	unsupported := make([]string, 0, 2)
	for key := range args {
		if _, ok := allowed[key]; !ok {
			unsupported = append(unsupported, key)
		}
	}
	if len(unsupported) > 0 {
		sort.Strings(unsupported)
		described := make([]string, 0, len(unsupported))
		for _, key := range unsupported {
			if hint := unsupportedSpawnAgentArgHint(key); hint != "" {
				described = append(described, fmt.Sprintf("%s (%s)", key, hint))
				continue
			}
			described = append(described, key)
		}
		return "", "", fmt.Errorf("subagent_spawn invalid arguments: unsupported argument(s): %s; supported arguments: %s",
			strings.Join(described, ", "), strings.Join(spawnAgentToolArgKeys, ", "))
	}
	if value, ok := args["message"].(string); ok {
		message = strings.TrimSpace(value)
	}
	if message == "" {
		for _, key := range spawnAgentMessageAliasKeys {
			value, ok := args[key].(string)
			if !ok {
				continue
			}
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				message = trimmed
				alias = key
				break
			}
		}
	}
	if message == "" {
		return "", "", fmt.Errorf("subagent_spawn invalid arguments: message is required (accepted aliases: %s); pass the child's initial task prompt, or use subagent_send/subagent_followup to reach an existing child",
			strings.Join(spawnAgentMessageAliasKeys, ", "))
	}
	return message, alias, nil
}

func (b *Broker) prepareSpawnTaskSpecs(specs []SpawnTaskSpec) ([]SpawnTaskSpec, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	root := strings.TrimSpace(b.workspaceRoot())
	resolved := make([]SpawnTaskSpec, len(specs))
	copy(resolved, specs)
	seenIDs := make(map[string]struct{}, len(resolved))
	for _, spec := range resolved {
		id := strings.TrimSpace(spec.ID)
		if id == "" {
			continue
		}
		if _, ok := seenIDs[id]; ok {
			return nil, fmt.Errorf("duplicate team_spawn task id %q", id)
		}
		seenIDs[id] = struct{}{}
	}
	for index := range resolved {
		if strings.TrimSpace(resolved[index].Goal) != "" || strings.TrimSpace(resolved[index].Title) != "" {
			continue
		}
		return nil, fmt.Errorf("team_spawn task %d is missing goal: every task needs goal (or title) so the teammate receives its assignment; note that subagent_spawn uses message, while team_spawn tasks declare the assignment as goal", index+1)
	}
	if root == "" {
		return resolved, nil
	}
	for index := range resolved {
		normalizedReads, err := b.normalizeSpawnPaths(root, resolved[index], resolved[index].ReadPaths, true)
		if err != nil {
			return nil, err
		}
		normalizedWrites, err := b.normalizeSpawnPaths(root, resolved[index], resolved[index].WritePaths, false)
		if err != nil {
			return nil, err
		}
		resolved[index].ReadPaths = normalizedReads
		resolved[index].WritePaths = normalizedWrites
	}
	return resolved, nil
}

func (b *Broker) normalizeSpawnPaths(root string, spec SpawnTaskSpec, paths []string, mustExist bool) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	normalized := make([]string, 0, len(paths))
	for _, rawPath := range paths {
		relativePath, absolutePath, err := resolveSpawnTaskPath(root, rawPath)
		if err != nil {
			return nil, fmt.Errorf("task %s path %q invalid: %w", spawnTaskLabel(spec), rawPath, err)
		}
		if mustExist {
			info, statErr := os.Stat(absolutePath)
			if statErr != nil {
				return nil, fmt.Errorf("task %s read_path %q not found under workspace root %s", spawnTaskLabel(spec), rawPath, root)
			}
			if !info.IsDir() && strings.HasSuffix(normalizeSpawnPathSeparators(strings.TrimSpace(rawPath)), "/") {
				return nil, fmt.Errorf("task %s read_path %q expected directory under workspace root %s", spawnTaskLabel(spec), rawPath, root)
			}
		}
		normalized = append(normalized, relativePath)
	}
	return normalized, nil
}

// normalizeSpawnPathSeparators accepts Windows-style separators on every host:
// spawn specs routinely carry `.\docs\aicli` even when the runtime runs on
// Linux, where literal backslashes would be treated as file-name characters and
// every such read_path would fail as "not found".
func normalizeSpawnPathSeparators(path string) string {
	if !strings.Contains(path, `\`) {
		return path
	}
	return strings.ReplaceAll(path, `\`, "/")
}

func resolveSpawnTaskPath(root string, rawPath string) (string, string, error) {
	root = strings.TrimSpace(root)
	rawPath = normalizeSpawnPathSeparators(strings.TrimSpace(rawPath))
	if rawPath == "" {
		return "", "", fmt.Errorf("path is empty")
	}
	if root == "" {
		return filepath.ToSlash(filepath.Clean(rawPath)), filepath.Clean(rawPath), nil
	}

	absolutePath := rawPath
	if !filepath.IsAbs(absolutePath) {
		absolutePath = filepath.Join(root, rawPath)
	}
	absolutePath = filepath.Clean(absolutePath)
	root = filepath.Clean(root)

	relativePath, err := filepath.Rel(root, absolutePath)
	if err != nil {
		return "", "", fmt.Errorf("resolve relative path: %w", err)
	}
	if relativePath == ".." || strings.HasPrefix(relativePath, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("path escapes workspace root")
	}
	return filepath.ToSlash(filepath.Clean(relativePath)), absolutePath, nil
}

func spawnTaskLabel(spec SpawnTaskSpec) string {
	if title := strings.TrimSpace(spec.Title); title != "" {
		return title
	}
	if id := strings.TrimSpace(spec.ID); id != "" {
		return id
	}
	if goal := strings.TrimSpace(spec.Goal); goal != "" {
		return goal
	}
	return "unnamed task"
}

// classifyWriteStdinError maps the background package's interactive sentinels
// onto an actionable content result instead of a hard tool failure
// (2026-10-11).
func classifyWriteStdinError(err error) (code, nextAction string, actionable bool) {
	switch {
	case stderrors.Is(err, background.ErrNotInteractive):
		return "NOT_INTERACTIVE",
			"Use job_start with interactive=true to open a session, or job_output for one-shot jobs; do not retry job_input on a non-interactive job.",
			true
	case stderrors.Is(err, background.ErrSessionNotLocal):
		return "SESSION_NOT_LOCAL",
			"This interactive session is owned by another runtime instance; drive it from that instance, or use job_output/job_cancel here.",
			true
	case stderrors.Is(err, background.ErrSessionNotAvailable):
		return "SESSION_NOT_AVAILABLE",
			"The session has closed or exited; open a new one with job_start interactive=true, or read the final output with job_output.",
			true
	default:
		return "", "", false
	}
}

// normalizeToolName folds any tool-name spelling onto its canonical wire name.
//
// 归一表的唯一真源是 internal/toolregistry.Normalize（叶子包，只依赖标准库）。
// 本函数此前是第二份逐字复制的 switch（~100 行），任何一次改名都要在两处同步，
// 正是"多入口"要消灭的形态；现在只做转发。
//
// 旧拼写（task_output / spawn_agent / spawn_team / enter_plan_mode …）仍然
// 可调用，但它们**只存在于这一张表里**，不再作为独立名字出现在常量、
// taxonomy、能力表或测试清单中。
func normalizeToolName(name string) string {
	return toolregistry.Normalize(name)
}

func waitResultStatus(result *AgentWaitResult) string {
	if result == nil {
		return "missing"
	}
	if result.Agent != nil && strings.TrimSpace(result.Agent.Status) != "" {
		return strings.TrimSpace(result.Agent.Status)
	}
	for index := range result.Agents {
		if strings.EqualFold(strings.TrimSpace(result.Agents[index].SessionID), strings.TrimSpace(result.MatchedSessionID)) && strings.TrimSpace(result.Agents[index].Status) != "" {
			return strings.TrimSpace(result.Agents[index].Status)
		}
	}
	if result.TimedOut {
		return "timeout"
	}
	return "missing"
}

func parseTeamStatus(raw string) (team.TeamStatus, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return team.TeamStatusActive, nil
	case string(team.TeamStatusActive):
		return team.TeamStatusActive, nil
	case string(team.TeamStatusPaused):
		return team.TeamStatusPaused, nil
	case string(team.TeamStatusDone):
		return team.TeamStatusDone, nil
	case string(team.TeamStatusFailed):
		return team.TeamStatusFailed, nil
	case string(team.TeamStatusPartiallyCompleted):
		return team.TeamStatusPartiallyCompleted, nil
	case string(team.TeamStatusCanceled):
		return team.TeamStatusCanceled, nil
	default:
		return "", fmt.Errorf("invalid team status: %s", raw)
	}
}

func parseTeammateState(raw string) (team.TeammateState, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return team.TeammateStateIdle, nil
	case string(team.TeammateStateIdle):
		return team.TeammateStateIdle, nil
	case string(team.TeammateStateBusy):
		return team.TeammateStateBusy, nil
	case string(team.TeammateStateBlocked):
		return team.TeammateStateBlocked, nil
	case string(team.TeammateStateOffline):
		return team.TeammateStateOffline, nil
	default:
		return "", fmt.Errorf("invalid teammate state: %s", raw)
	}
}

func coerceStringSlice(value interface{}) []string {
	switch typed := value.(type) {
	case []string:
		clone := make([]string, 0, len(typed))
		for _, item := range typed {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				clone = append(clone, trimmed)
			}
		}
		return clone
	case []interface{}:
		clone := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					clone = append(clone, trimmed)
				}
			}
		}
		return clone
	case string:
		if trimmed := strings.TrimSpace(typed); trimmed != "" {
			return []string{trimmed}
		}
	}
	return nil
}

func marshalToolJSONArg(value interface{}) (json.RawMessage, error) {
	switch typed := value.(type) {
	case nil:
		return nil, nil
	case json.RawMessage:
		if len(typed) == 0 {
			return nil, nil
		}
		if !json.Valid(typed) {
			return nil, fmt.Errorf("invalid JSON")
		}
		return append(json.RawMessage(nil), typed...), nil
	case []byte:
		if len(typed) == 0 {
			return nil, nil
		}
		if !json.Valid(typed) {
			return nil, fmt.Errorf("invalid JSON")
		}
		return append(json.RawMessage(nil), typed...), nil
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return nil, nil
		}
		if !json.Valid([]byte(text)) {
			return nil, fmt.Errorf("invalid JSON string")
		}
		return json.RawMessage(text), nil
	default:
		raw, err := json.Marshal(typed)
		if err != nil {
			return nil, err
		}
		if string(raw) == "null" {
			return nil, nil
		}
		return raw, nil
	}
}

func coerceObjectArray(value interface{}, field string) ([]map[string]interface{}, error) {
	switch typed := value.(type) {
	case []map[string]interface{}:
		clone := make([]map[string]interface{}, 0, len(typed))
		for _, item := range typed {
			if item != nil {
				clone = append(clone, item)
			}
		}
		return clone, nil
	case []interface{}:
		clone := make([]map[string]interface{}, 0, len(typed))
		for _, item := range typed {
			entry, ok := item.(map[string]interface{})
			if !ok {
				return nil, fmt.Errorf("%s must be an array of objects", field)
			}
			clone = append(clone, entry)
		}
		return clone, nil
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return nil, nil
		}
		var items []map[string]interface{}
		if err := json.Unmarshal([]byte(text), &items); err == nil {
			return coerceObjectArray(items, field)
		}
		var generic []interface{}
		if err := json.Unmarshal([]byte(text), &generic); err != nil {
			return nil, fmt.Errorf("%s must be an array of objects or a JSON array string: %w", field, err)
		}
		return coerceObjectArray(generic, field)
	default:
		if value == nil {
			return nil, nil
		}
		return nil, fmt.Errorf("%s must be an array of objects", field)
	}
}

func (b *Broker) resolveTeamScope(ctx context.Context, sessionID, explicitTeamID string) (teamID string, agentID string, taskID string, err error) {
	runMeta, ok := team.GetRunMeta(ctx)
	if !ok || runMeta == nil || runMeta.Team == nil || strings.TrimSpace(runMeta.Team.TeamID) == "" {
		return "", "", "", fmt.Errorf("team tools require an active team run; call team_spawn first from the lead chat or continue within an active team task")
	}
	teamID = strings.TrimSpace(explicitTeamID)
	runTeamID := strings.TrimSpace(runMeta.Team.TeamID)
	if teamID != "" && runTeamID != "" && teamID != runTeamID {
		if b != nil && b.TeamStore != nil {
			existing, storeErr := b.TeamStore.GetTeam(ctx, teamID)
			if storeErr != nil {
				return "", "", "", storeErr
			}
			if existing == nil {
				teamID = runTeamID
			} else {
				return "", "", "", fmt.Errorf("team_id does not match current run")
			}
		} else {
			return "", "", "", fmt.Errorf("team_id does not match current run")
		}
	}
	if teamID == "" {
		teamID = runTeamID
	}
	agentID = strings.TrimSpace(runMeta.Team.AgentID)
	taskID = strings.TrimSpace(runMeta.Team.CurrentTaskID)
	if agentID == "" {
		agentID = "lead"
	}
	return teamID, agentID, taskID, nil
}

func (b *Broker) resolveWaitTeamID(ctx context.Context, sessionID, explicitTeamID string) (string, error) {
	if b == nil || b.TeamStore == nil {
		return "", fmt.Errorf("team store is not configured")
	}
	teamID := strings.TrimSpace(explicitTeamID)
	if teamID != "" {
		return teamID, nil
	}
	if runMeta, ok := team.GetRunMeta(ctx); ok && runMeta != nil && runMeta.Team != nil {
		if scoped := strings.TrimSpace(runMeta.Team.TeamID); scoped != "" {
			return scoped, nil
		}
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", fmt.Errorf("team_id is required")
	}
	teams, err := b.TeamStore.ListTeams(ctx, team.TeamFilter{Limit: 64})
	if err != nil {
		return "", err
	}
	var matches []team.Team
	for _, item := range teams {
		if strings.EqualFold(strings.TrimSpace(item.LeadSessionID), sessionID) {
			matches = append(matches, item)
		}
	}
	if len(matches) == 1 {
		return strings.TrimSpace(matches[0].ID), nil
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("team_id is required because multiple teams belong to this lead session")
	}
	return "", fmt.Errorf("team_id is required")
}

// waitTimeoutPolicy returns the operator's wait-window policy for waits the
// broker resolves itself (team_wait). A broker with no provider keeps the shared
// defaults (agents defaults: 30s window, 10s..1h bounds, clamp), so a wait can
// never become unbounded just because a host forgot to wire the provider.
func (b *Broker) waitTimeoutPolicy() agentcontrol.WaitTimeoutPolicy {
	if b == nil || b.WaitTimeoutPolicy == nil {
		return agentcontrol.WaitTimeoutPolicy{}.Normalize()
	}
	return b.WaitTimeoutPolicy().Normalize()
}

func (b *Broker) executeWaitTeam(ctx context.Context, sessionID string, request WaitTeamArgs) (WaitTeamResult, error) {
	if b == nil || b.TeamStore == nil {
		return WaitTeamResult{}, fmt.Errorf("team store is not configured")
	}
	if request.AfterSeq < 0 {
		return WaitTeamResult{}, fmt.Errorf("after_seq must be a non-negative Team-local sequence")
	}
	// team_wait is a wait path like any other: its observation window is
	// normalized against the same agents.minWaitTimeoutMs /
	// agents.maxWaitTimeoutMs / waitTimeoutMode policy the session hosts apply to
	// subagent_wait and subagent_events. Resolving before any side effect keeps a
	// rejected out-of-range request from reconciling or notifying first.
	resolution, err := agentcontrol.ResolveWaitTimeout(request.TimeoutMs, b.waitTimeoutPolicy())
	if err != nil {
		return WaitTeamResult{}, err
	}
	request.TimeoutMs = resolution.EffectiveMs
	teamID, err := b.resolveWaitTeamID(ctx, sessionID, request.TeamID)
	if err != nil {
		return WaitTeamResult{}, err
	}
	if sequenceStore, ok := b.TeamStore.(team.TeamEventSequenceStore); ok {
		latestSeq, sequenceErr := sequenceStore.LastTeamEventSeq(ctx, teamID)
		if sequenceErr != nil {
			return WaitTeamResult{}, sequenceErr
		}
		if request.AfterSeq > latestSeq {
			return WaitTeamResult{}, fmt.Errorf(
				"TEAM_WAIT_CURSOR_RESYNC_REQUIRED: after_seq=%d is ahead of team %q latest_seq=%d; re-read the Team snapshot and restart event reading from after_seq=0",
				request.AfterSeq,
				teamID,
				latestSeq,
			)
		}
	}
	b.notifyTeamLifecycleChanged()
	if _, err := team.ReconcileTerminalTeamState(ctx, team.TerminalTeamServices{
		Store:   b.TeamStore,
		Planner: b.TeamPlanner,
		Events:  b.TeamEvents,
	}, teamID); err != nil {
		return WaitTeamResult{}, err
	}
	if request.Limit <= 0 {
		request.Limit = 24
	}
	if request.Limit > 100 {
		request.Limit = 100
	}
	// Team-task obligation ledger (plan §C3-4 统一返回契约 / AC-P2-4g): the
	// baseline is read before the observation window starts, so terminal_delta
	// reports exactly the tasks that finished during this wait segment. Both
	// ledger reads are fail-open (plan §13.8): a task-store failure must not turn
	// a successful observation into an error, it only leaves the ledger view off.
	baselineRows, baselineErr := b.readWaitTeamTaskLedger(ctx, teamID)
	var baselineTerminal []string
	if baselineErr == nil {
		for _, row := range baselineRows {
			if row.Terminal {
				baselineTerminal = append(baselineTerminal, row.ObligationID)
			}
		}
	}
	attachLedger := func(result WaitTeamResult) (WaitTeamResult, bool) {
		rows, ledgerErr := b.readWaitTeamTaskLedger(ctx, teamID)
		if ledgerErr != nil {
			return result, false
		}
		return *ApplyWaitTeamLedger(&result, rows, baselineTerminal), true
	}
	// Active-wait budget (plan §16.2/§16.3, shared with subagent_wait since the
	// 2026-09-26 hardening plan §5): the host injects the caller-turn budget, so
	// both wait tools draw from one counter keyed by the parked turn. A window
	// this call never opened (team already terminal+ready on entry) must not
	// consume budget; an opened window counts as progress iff a task reached a
	// terminal state during it — or the team itself became terminal — mirroring
	// subagent_wait's terminal_delta rule.
	budget := b.WaitBudget
	budgetConsecutive, budgetLimit := 0, 0
	budgetActive, budgetExhausted := false, false
	if budget != nil {
		budgetConsecutive, budgetLimit, budgetActive, budgetExhausted = budget.BudgetVerdict(ctx)
	}
	teamWasTerminal := false
	if current, teamErr := b.TeamStore.GetTeam(ctx, teamID); teamErr == nil && current != nil {
		teamWasTerminal = team.IsTerminalTeamStatus(current.Status)
	}
	windowOpened := false
	observeBudget := func(result WaitTeamResult, ledgerOK bool) WaitTeamResult {
		if budget == nil || !budgetActive || !windowOpened {
			return result
		}
		if !ledgerOK {
			// 账本复读失败：fail-open——不把读不到账本谎报成"无进展"。
			return result
		}
		progress := len(result.TerminalDelta) > 0 || (result.Terminal && !teamWasTerminal)
		consecutive, limit, _, exhausted := budget.ObserveWaitSegment(ctx, progress)
		if exhausted {
			result = *SuspendWaitTeamResultForBudget(&result, consecutive, limit)
		}
		return result
	}
	// waited_ms is measured from the start of the observation loop, not from the
	// call entry, so it reports the window actually spent waiting (AC-P2-4b) and
	// stays comparable with subagent_wait's waited_ms.
	started := time.Now()
	stampWaited := func(result WaitTeamResult) WaitTeamResult {
		result.WaitedMs = time.Since(started).Milliseconds()
		return result
	}
	if budgetActive && budgetExhausted {
		// 预算耗尽：不再打开新的活动等待窗口（与 subagent_wait 同判据）。账本视图
		// 照旧返回，I1 继续兜底收尾；没有开窗就不谎报超时。
		result, snapshotErr := b.readWaitTeamSnapshot(ctx, teamID, request)
		if snapshotErr != nil {
			result = WaitTeamResult{TeamID: teamID}
		}
		withLedger, _ := attachLedger(result)
		stamped := stampWaited(withLedger)
		return *SuspendWaitTeamResultForBudget(&stamped, budgetConsecutive, budgetLimit), nil
	}
	// request.TimeoutMs is already the effective window (see ResolveWaitTimeout
	// above): a zero/negative request became agents.defaultWaitTimeoutMs and an
	// out-of-range one was clamped or rejected there.
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(request.TimeoutMs)*time.Millisecond)
	defer cancel()

	// Event-driven path: subscribe to the team lifecycle wake registry so a
	// durable team event (team.completed / team.summary / task.*) wakes the
	// wait immediately. A slow fallback ticker remains as a catch-up for
	// stores without a wake source or for missed notifications.
	wakeFilter := agentcontrol.WakeFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		Kind:     agentcontrol.WakeKindTeam,
		TeamID:   teamID,
	}
	var wakeCh <-chan agentcontrol.WakeEvent
	var lastWakeSeq int64
	if ws, ok := b.TeamStore.(agentcontrol.WakeSource); ok {
		wakeCh, _ = ws.WatchAgentControlWake(waitCtx, wakeFilter)
		lastWakeSeq, _ = ws.LastAgentControlWakeSeq(waitCtx, wakeFilter)
	}

	// Fallback poll interval is intentionally long: the event-driven path
	// covers the normal case, so this ticker only guards against missed wake
	// notifications or stores without a wake source.
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return WaitTeamResult{}, ctx.Err()
			}
			result, snapshotErr := b.readWaitTeamSnapshot(ctx, teamID, request)
			if snapshotErr != nil {
				result = WaitTeamResult{TeamID: teamID}
			}
			withLedger, ledgerOK := attachLedger(finalizeWaitTeamTimeout(result, resolution))
			return stampWaited(observeBudget(withLedger, ledgerOK)), nil
		default:
		}
		result, err := b.readWaitTeamSnapshot(ctx, teamID, request)
		if err != nil {
			return WaitTeamResult{}, err
		}
		if result.Terminal && (!b.waitTeamRequiresSummary(request) || waitTeamSummaryResolved(result)) {
			result = *ApplyWaitTeamTimeout(&result, resolution.RequestedMs, request.TimeoutMs, resolution.Clamped)
			if result.SummaryState == "failed" {
				result.NextAction = "team execution is terminal and final summary generation failed; inspect summary_payload for diagnostics; this tool does not expose a summary retry action"
			} else if result.SummaryState == "pending" && !b.waitTeamRequiresSummary(request) {
				result.NextAction = "team execution is terminal and summary is still pending; this wait did not require summary readiness, and no summary retry action is exposed"
			}
			withLedger, ledgerOK := attachLedger(result)
			return stampWaited(observeBudget(withLedger, ledgerOK)), nil
		}
		// The loop is about to block: this call now owns an observation window,
		// so a budget-armed turn pays for it whether or not it sees progress.
		windowOpened = true
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return WaitTeamResult{}, ctx.Err()
			}
			withLedger, ledgerOK := attachLedger(finalizeWaitTeamTimeout(result, resolution))
			return stampWaited(observeBudget(withLedger, ledgerOK)), nil
		case wake, ok := <-wakeCh:
			if !ok {
				wakeCh = nil
				continue
			}
			if wake.Seq > lastWakeSeq {
				lastWakeSeq = wake.Seq
			}
			// Re-read the snapshot immediately with fresh durable data.
		case <-ticker.C:
		}
	}
}

// readWaitTeamTaskLedger reads the awaited team's tasks as obligation-ledger
// rows (plan §C3-4 统一返回契约 / AC-P2-4g): subject_kind "team_task" with the
// task id as the obligation id, so the team view carries the same row shape the
// subagent_wait batch rows use. DeadlineAt stays empty until per-task deadlines
// exist on the dispatch side (plan C3-4 派发接口) — an invented deadline would be
// worse than a missing one. Callers treat every error as fail-open (plan §13.8).
func (b *Broker) readWaitTeamTaskLedger(ctx context.Context, teamID string) ([]AgentWaitObligation, error) {
	if b == nil || b.TeamStore == nil {
		return nil, nil
	}
	tasks, err := b.TeamStore.ListTasks(ctx, team.TaskFilter{TeamID: strings.TrimSpace(teamID)})
	if err != nil {
		return nil, err
	}
	rows := make([]AgentWaitObligation, 0, len(tasks))
	for _, task := range tasks {
		id := strings.TrimSpace(task.ID)
		if id == "" {
			continue
		}
		rows = append(rows, AgentWaitObligation{
			ObligationID: id,
			SubjectKind:  "team_task",
			SubjectID:    id,
			State:        string(task.Status),
			Terminal:     team.IsTerminalTaskStatus(task.Status),
		})
	}
	return rows, nil
}

func finalizeWaitTeamTimeout(result WaitTeamResult, resolution agentcontrol.WaitTimeoutResolution) WaitTeamResult {
	result.TimedOut = true
	result = *ApplyWaitTeamTimeout(&result, resolution.RequestedMs, resolution.EffectiveMs, resolution.Clamped)
	result.ExecutionContinues = !result.Terminal
	if result.ExecutionContinues {
		result.NextAction = "team execution continues; wait timeout only ended this observation. Continue independent work or inspect current team status before waiting again"
	} else if result.Terminal && result.SummaryState == "failed" {
		result.NextAction = "team execution is terminal and final summary generation failed; inspect summary_payload for diagnostics; this tool does not expose a summary retry action"
	} else if result.Terminal && !result.SummaryReady {
		result.NextAction = "team execution is terminal but summary is not ready; this observation ended without changing Team state; wait again only if summary readiness is still required"
	} else {
		result.NextAction = "consume the terminal team result"
	}
	return result
}

func waitTeamSummaryResolved(result WaitTeamResult) bool {
	return result.SummaryReady || result.SummaryState == "failed"
}

func (b *Broker) waitTeamRequiresSummary(request WaitTeamArgs) bool {
	if request.RequireSummary != nil {
		return *request.RequireSummary
	}
	return b != nil && b.TeamPlanner != nil
}

func (b *Broker) readWaitTeamSnapshot(ctx context.Context, teamID string, request WaitTeamArgs) (WaitTeamResult, error) {
	record, err := b.TeamStore.GetTeam(ctx, teamID)
	if err != nil {
		return WaitTeamResult{}, err
	}
	if record == nil {
		return WaitTeamResult{}, fmt.Errorf("team not found: %s", teamID)
	}
	events, err := b.TeamStore.ListTeamEvents(ctx, team.TeamEventFilter{
		TeamID:   teamID,
		AfterSeq: request.AfterSeq,
		Limit:    request.Limit,
	})
	if err != nil {
		return WaitTeamResult{}, err
	}
	result := WaitTeamResult{
		TeamID:     strings.TrimSpace(record.ID),
		Status:     string(record.Status),
		Terminal:   team.IsTerminalTeamStatus(record.Status),
		Events:     make([]WaitTeamEventResult, 0, len(events)),
		NextCursor: request.AfterSeq,
	}
	for _, event := range events {
		item := WaitTeamEventResult{
			Seq:       event.Seq,
			Type:      strings.TrimSpace(event.Type),
			TeamID:    strings.TrimSpace(event.TeamID),
			Payload:   cloneAliasPayloadMap(event.Payload),
			CreatedAt: event.Timestamp,
		}
		result.Events = append(result.Events, item)
		if item.Seq > result.LatestSeq {
			result.LatestSeq = item.Seq
		}
		if item.Seq > result.NextCursor {
			result.NextCursor = item.Seq
		}
		if item.Type == "team.summary" {
			result.SummaryReady = true
			result.SummaryEventSeq = item.Seq
			result.Summary = firstNonEmptyString(payloadString(item.Payload, "summary"), result.Summary)
			result.SummarySource = firstNonEmptyString(payloadString(item.Payload, "summary_source"), result.SummarySource)
			result.SummaryPayload = cloneAliasPayloadMap(item.Payload)
		}
	}
	result.EventCount = len(result.Events)
	summaryEvent, summaryErr := b.latestTeamSummaryStateEvent(ctx, teamID)
	if summaryErr != nil {
		return WaitTeamResult{}, summaryErr
	}
	if summaryEvent != nil {
		result.SummaryEventSeq = summaryEvent.Seq
		result.SummaryPayload = cloneAliasPayloadMap(summaryEvent.Payload)
		if summaryEvent.Seq > result.LatestSeq {
			result.LatestSeq = summaryEvent.Seq
		}
		if summaryEvent.Type == "team.summary.failed" {
			result.SummaryReady = false
			result.SummaryState = "failed"
			result.Summary = ""
			result.SummarySource = ""
		} else {
			result.SummaryReady = true
			result.Summary = payloadString(summaryEvent.Payload, "summary")
			result.SummarySource = payloadString(summaryEvent.Payload, "summary_source")
			if strings.TrimSpace(payloadString(summaryEvent.Payload, "error_type")) != "" {
				// A fallback summary can be usable while still reporting that
				// primary summary generation failed; preserve both facts.
				result.SummaryState = "failed"
			} else {
				result.SummaryState = "ready"
			}
		}
	}
	if sequenceStore, ok := b.TeamStore.(team.TeamEventSequenceStore); ok {
		latestSeq, sequenceErr := sequenceStore.LastTeamEventSeq(ctx, teamID)
		if sequenceErr != nil {
			return WaitTeamResult{}, sequenceErr
		}
		if latestSeq > result.LatestSeq {
			result.LatestSeq = latestSeq
		}
	}
	if summaryEvent == nil {
		switch {
		case result.Terminal:
			result.SummaryState = "pending"
		default:
			result.SummaryState = "not_applicable"
		}
	}
	return result, nil
}

func (b *Broker) latestTeamSummaryStateEvent(ctx context.Context, teamID string) (*team.TeamEventRecord, error) {
	var latest *team.TeamEventRecord
	for _, eventType := range []string{"team.summary", "team.summary.failed"} {
		events, err := b.TeamStore.ListTeamEvents(ctx, team.TeamEventFilter{
			TeamID:    strings.TrimSpace(teamID),
			EventType: eventType,
		})
		if err != nil {
			return nil, err
		}
		for index := range events {
			if latest == nil || events[index].Seq > latest.Seq {
				record := events[index]
				latest = &record
			}
		}
	}
	return latest, nil
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func normalizeSpawnAgentPermissionMode(raw string) (string, error) {
	mode := runtimepolicy.Mode(strings.ToLower(strings.TrimSpace(raw)))
	switch mode {
	case "":
		return "", nil
	case runtimepolicy.ModeDefault, runtimepolicy.ModeAcceptEdits, runtimepolicy.ModePlan, runtimepolicy.ModeBypassPermissions, runtimepolicy.ModeDontAsk:
		return string(mode), nil
	case "dont-ask":
		return string(runtimepolicy.ModeDontAsk), nil
	default:
		return "", fmt.Errorf("invalid agent permission_mode: %s", strings.TrimSpace(raw))
	}
}

// normalizeSpawnAgentCompletionRequirement validates the public subagent_spawn
// contract. Ordinary children have no Team task identity, so complete_task can
// only be introduced later by TeammateRunner for a bound Team assignment.
func normalizeSpawnAgentCompletionRequirement(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	switch strings.ToLower(trimmed) {
	case "":
		return "", nil
	case string(agentdef.CompletionNone):
		return string(agentdef.CompletionNone), nil
	case string(agentdef.CompletionCompleteTask), "complete-task", "completetask":
		return "", runtimeerrors.Newf(runtimeerrors.ErrValidationFailed, "subagent_spawn completion_requirement %q is not supported: ordinary child sessions have no Team task identity; use team_spawn or a Team assignment for complete_task workers", trimmed)
	default:
		return "", runtimeerrors.Newf(runtimeerrors.ErrValidationFailed, "invalid subagent_spawn completion_requirement %q: ordinary child sessions only support none", trimmed)
	}
}

// resolveSpawnAgentCompletionRequirement fills completion from agentdef when
// subagent_spawn only provided agent_type. Missing definitions are not errors.
func resolveSpawnAgentCompletionRequirement(agentType string) (string, error) {
	agentType = strings.TrimSpace(agentType)
	if agentType == "" {
		return "", nil
	}
	def, err := agentdef.Resolve(agentType, agentdef.DiscoverOptions{})
	if err != nil || def == nil {
		return "", nil
	}
	return normalizeSpawnAgentCompletionRequirement(string(def.CompletionRequirement))
}

// applySpawnAgentAgentdefDefaults fills permission_mode / read_only / model /
// provider from the portable agent definition when subagent_spawn only provided
// agent_type (or left those fields empty). Explicit spawn args win.
func applySpawnAgentAgentdefDefaults(request *SpawnAgentArgs, permissionModeExplicit, readOnlyExplicit bool) {
	if request == nil {
		return
	}
	agentType := strings.TrimSpace(request.AgentType)
	if agentType == "" {
		return
	}
	def, err := agentdef.Resolve(agentType, agentdef.DiscoverOptions{})
	if err != nil || def == nil {
		return
	}
	binding, err := agentdef.BuildBinding(def)
	if err != nil || binding == nil {
		return
	}

	if !readOnlyExplicit && binding.ReadOnly != nil && *binding.ReadOnly {
		request.ReadOnly = true
	}
	if !permissionModeExplicit && strings.TrimSpace(request.PermissionMode) == "" {
		if mode := strings.TrimSpace(string(binding.PermissionMode)); mode != "" {
			if normalized, err := normalizeSpawnAgentPermissionMode(mode); err == nil && normalized != "" {
				request.PermissionMode = normalized
			}
		}
	}
	if strings.TrimSpace(request.Provider) == "" {
		request.Provider = strings.TrimSpace(binding.Provider)
	}
	if strings.TrimSpace(request.Model) == "" {
		request.Model = strings.TrimSpace(binding.Model)
	}
	if strings.TrimSpace(request.ReasoningEffort) == "" && strings.TrimSpace(request.ThinkingEffort) == "" {
		request.ReasoningEffort = strings.TrimSpace(binding.ReasoningEffort)
	}
}

func buildTaskSpecResult(task *team.Task) ReadTaskSpecResult {
	if task == nil {
		return ReadTaskSpecResult{}
	}
	result := ReadTaskSpecResult{
		TaskID:              task.ID,
		TeamID:              task.TeamID,
		Title:               task.Title,
		Goal:                task.Goal,
		Difficulty:          task.Difficulty,
		DifficultyRationale: task.DifficultyRationale,
		TaskType:            task.TaskType,
		TaskSubject:         task.TaskSubject,
		Inputs:              append([]string(nil), task.Inputs...),
		Status:              string(task.Status),
		Priority:            task.Priority,
		ReadPaths:           append([]string(nil), task.ReadPaths...),
		WritePaths:          append([]string(nil), task.WritePaths...),
		Deliverables:        append([]string(nil), task.Deliverables...),
		Summary:             task.Summary,
	}
	if task.Assignee != nil {
		result.Assignee = strings.TrimSpace(*task.Assignee)
	}
	if task.ResultRef != nil {
		result.ResultRef = strings.TrimSpace(*task.ResultRef)
	}
	return result
}

func (b *Broker) loadScopedTask(ctx context.Context, sessionID, explicitTeamID, explicitTaskID string) (string, string, *team.Task, error) {
	if b == nil || b.TeamStore == nil {
		return "", "", nil, fmt.Errorf("team store is not configured")
	}
	teamID, agentID, currentTaskID, err := b.resolveTeamScope(ctx, sessionID, explicitTeamID)
	if err != nil {
		return "", "", nil, err
	}
	taskID := firstNonEmptyString(explicitTaskID, currentTaskID)
	if taskID == "" {
		return "", "", nil, fmt.Errorf("task_id is required")
	}
	task, err := b.TeamStore.GetTask(ctx, taskID)
	if err != nil {
		return "", "", nil, err
	}
	if task == nil {
		return "", "", nil, fmt.Errorf("task not found: %s", taskID)
	}
	if teamID != "" && strings.TrimSpace(task.TeamID) != "" && strings.TrimSpace(task.TeamID) != teamID {
		return "", "", nil, fmt.Errorf("task does not belong to team: %s", teamID)
	}
	return teamID, agentID, task, nil
}

func (b *Broker) executeReportTaskOutcome(ctx context.Context, sessionID string, request ReportTaskOutcomeArgs, defaultStatus team.TaskOutcomeStatus, requireStructured bool, allowed ...team.TaskOutcomeStatus) (ReportTaskOutcomeResult, map[string]interface{}, error) {
	if b == nil || b.TeamStore == nil {
		return ReportTaskOutcomeResult{}, nil, fmt.Errorf("team store is not configured")
	}
	teamID, agentID, task, err := b.loadScopedTask(ctx, sessionID, request.TeamID, request.TaskID)
	if err != nil {
		return ReportTaskOutcomeResult{}, nil, err
	}
	outcome, structured, err := team.NormalizeTaskOutcomeContract(defaultStatus, team.TaskOutcomeContract{
		Status:    team.TaskOutcomeStatus(request.TaskStatus),
		Summary:   request.Summary,
		Blocker:   request.Blocker,
		HandoffTo: request.HandoffTo,
	})
	if err != nil {
		return ReportTaskOutcomeResult{}, nil, err
	}
	if requireStructured && !structured {
		return ReportTaskOutcomeResult{}, nil, fmt.Errorf("task_status is required")
	}
	if err := team.ValidateAllowedTaskOutcomeStatus(outcome, allowed...); err != nil {
		return ReportTaskOutcomeResult{}, nil, err
	}
	runMeta := activeRunMeta(ctx)
	route := team.TaskExecutionRouteFromRunMeta(runMeta)
	fencingToken := strings.TrimSpace(request.FencingToken)
	if fencingToken == "" && runMeta != nil && runMeta.Team != nil &&
		strings.EqualFold(strings.TrimSpace(runMeta.Team.TeamID), strings.TrimSpace(teamID)) &&
		strings.TrimSpace(runMeta.Team.CurrentTaskID) == strings.TrimSpace(task.ID) {
		fencingToken = strings.TrimSpace(runMeta.Team.FencingToken)
	}
	switch outcome.Status {
	case team.TaskOutcomeDone, team.TaskOutcomeFailed:
		applyOutcome := outcome
		if !structured {
			applyOutcome.Status = ""
		}
		var resultRef *string
		if strings.TrimSpace(request.ResultRef) != "" {
			value := strings.TrimSpace(request.ResultRef)
			resultRef = &value
		}
		result, err := team.ApplyTerminalTaskOutcome(ctx, team.TaskOutcomeApplyServices{
			Store:  b.TeamStore,
			Claims: b.TeamClaims,
			Events: b.TeamEvents,
		}, team.TerminalTaskOutcomeRequest{
			Task:            *task,
			TeammateID:      agentID,
			FencingToken:    fencingToken,
			Outcome:         applyOutcome,
			ResultRef:       resultRef,
			Route:           route.Clone(),
			DefaultStatus:   outcome.Status,
			SkipStateUpdate: true,
		})
		if err != nil {
			return ReportTaskOutcomeResult{}, nil, err
		}
		if b.TeamLifecycleChanged != nil {
			b.notifyTeamLifecycleChanged()
		} else if _, err := team.ReconcileTerminalTeamState(ctx, team.TerminalTeamServices{
			Store:               b.TeamStore,
			Planner:             b.TeamPlanner,
			Mailbox:             team.NewMailboxService(b.TeamStore),
			Events:              b.TeamEvents,
			IgnoreBusyTeammates: true,
		}, teamID); err != nil {
			if !team.IsSQLiteLockError(err) {
				return ReportTaskOutcomeResult{}, nil, err
			}
		}
		payload := map[string]interface{}{
			"team_id":    teamID,
			"task_id":    task.ID,
			"status":     string(result.Status),
			"outcome":    string(result.Outcome.Status),
			"blocked_by": agentID,
		}
		if blocker := strings.TrimSpace(result.Outcome.Blocker); blocker != "" {
			payload["blocker"] = blocker
		}
		if result.ResultRef != nil {
			payload["result_ref"] = *result.ResultRef
		}
		resultPayload := ReportTaskOutcomeResult{
			TaskID:    task.ID,
			TeamID:    teamID,
			Status:    string(result.Status),
			Outcome:   string(result.Outcome.Status),
			Summary:   result.Summary,
			Blocker:   strings.TrimSpace(result.Outcome.Blocker),
			ResultRef: firstNonEmptyString(payloadString(payload, "result_ref")),
			BlockedBy: agentID,
		}
		return resultPayload, attachCacheSafeSummary(payload, reportTaskOutcomeCacheSafeSummary(resultPayload)), nil

	case team.TaskOutcomeBlocked, team.TaskOutcomeHandoff:
		applyOutcome := outcome
		if !structured {
			applyOutcome.Status = ""
		}
		teamRecord, loadErr := b.TeamStore.GetTeam(ctx, teamID)
		if loadErr != nil {
			return ReportTaskOutcomeResult{}, nil, loadErr
		}
		if teamRecord == nil {
			teamRecord = &team.Team{ID: teamID}
		}
		result, err := team.ApplyBlockedTaskOutcome(ctx, team.TaskOutcomeApplyServices{
			Store:   b.TeamStore,
			Claims:  b.TeamClaims,
			Mailbox: team.NewMailboxService(b.TeamStore),
			Planner: b.TeamPlanner,
		}, team.BlockedTaskOutcomeRequest{
			Team:            *teamRecord,
			Task:            *task,
			TeammateID:      agentID,
			FencingToken:    fencingToken,
			Outcome:         applyOutcome,
			Route:           route.Clone(),
			NotifyRecipient: request.NotifyLead,
			AutoReplan:      request.AutoReplan,
			SkipStateUpdate: true,
		})
		if err != nil {
			return ReportTaskOutcomeResult{}, nil, err
		}
		var (
			messageID       string
			plannedTaskIDs  []string
			dependencyCount int
			replanError     string
		)
		if result.Message != nil {
			messageID = result.Message.ID
			if b.TeamDispatcher != nil {
				if dispatchErr := b.TeamDispatcher.DispatchTeamMailboxMessage(ctx, *result.Message); dispatchErr != nil {
					replanError = firstNonEmptyString(replanError, dispatchErr.Error())
				}
			}
		}
		if result.ReplanError != "" {
			replanError = firstNonEmptyString(replanError, result.ReplanError)
		}
		if result.PlanResult != nil {
			for _, planned := range result.PlanResult.Tasks {
				if strings.TrimSpace(planned.ID) == "" {
					continue
				}
				plannedTaskIDs = append(plannedTaskIDs, planned.ID)
			}
			dependencyCount = len(result.PlanResult.Dependencies)
		}
		payload := map[string]interface{}{
			"team_id":      teamID,
			"task_id":      task.ID,
			"status":       string(team.TaskStatusBlocked),
			"outcome":      string(result.Outcome.Status),
			"blocker":      strings.TrimSpace(result.Outcome.Blocker),
			"blocked_by":   agentID,
			"message_id":   messageID,
			"handoff_to":   result.HandoffTo,
			"replanned":    len(plannedTaskIDs) > 0,
			"replan_error": replanError,
		}
		resultPayload := ReportTaskOutcomeResult{
			TaskID:          task.ID,
			TeamID:          teamID,
			Status:          string(team.TaskStatusBlocked),
			Outcome:         string(result.Outcome.Status),
			Summary:         result.Summary,
			Blocker:         strings.TrimSpace(result.Outcome.Blocker),
			BlockedBy:       agentID,
			HandoffTo:       result.HandoffTo,
			MessageID:       messageID,
			Replanned:       len(plannedTaskIDs) > 0,
			PlannedTaskIDs:  plannedTaskIDs,
			DependencyCount: dependencyCount,
			ReplanError:     replanError,
		}
		return resultPayload, attachCacheSafeSummary(payload, reportTaskOutcomeCacheSafeSummary(resultPayload)), nil
	default:
		return ReportTaskOutcomeResult{}, nil, fmt.Errorf("unsupported task outcome: %s", outcome.Status)
	}
}

func activeRunMeta(ctx context.Context) *team.RunMeta {
	runMeta, ok := team.GetRunMeta(ctx)
	if !ok {
		return nil
	}
	return runMeta
}

func (b *Broker) notifyTeamLifecycleChanged() {
	if b == nil || b.TeamLifecycleChanged == nil {
		return
	}
	b.TeamLifecycleChanged()
}

func (b *Broker) rejectTeamTeammateAgentRefs(ctx context.Context, parentSessionID, toolName string, refs ...string) error {
	if b == nil || b.TeamStore == nil {
		return nil
	}
	spawnAgentRefs := b.currentSpawnAgentRefs(ctx, parentSessionID)
	seen := map[string]struct{}{}
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		if _, ok := seen[ref]; ok {
			continue
		}
		seen[ref] = struct{}{}
		if _, ok := spawnAgentRefs[normalizeToolRefKey(ref)]; ok {
			continue
		}
		teammate, err := b.TeamStore.GetTeammate(ctx, ref)
		if err != nil {
			return err
		}
		if teammate == nil {
			continue
		}
		return fmt.Errorf("%s is a subagent_spawn child-session tool, but %q is a team_spawn teammate id in team %q; use subagent_spawn child session ids/paths with this tool, or call team_wait with team_id %q for team_spawn progress", toolName, ref, strings.TrimSpace(teammate.TeamID), strings.TrimSpace(teammate.TeamID))
	}
	return nil
}

// rejectSelfWorktreeOperation blocks a session from applying or discarding its
// own worktree. Both are parent-side review actions: a self-apply bypasses the
// isolation sign-off — and can overwrite the main tree while the session is
// still running, as in the 2026-09-27 incident where a child applied its own
// worktree mid-turn and wiped unrelated uncommitted changes — while a
// self-discard destroys the only copy of unreviewed work.
func (b *Broker) rejectSelfWorktreeOperation(callerSessionID, targetSessionID, toolName string) error {
	caller := strings.TrimSpace(callerSessionID)
	target := strings.TrimSpace(targetSessionID)
	if caller == "" || target == "" || caller != target {
		return nil
	}
	return fmt.Errorf(
		"%s is a parent-side operation: session %s cannot target its own worktree; finish and report, and let the parent/orchestrator act on it (subagent_close also cleans remaining worktrees)",
		toolName, target,
	)
}

func (b *Broker) currentSpawnAgentRefs(ctx context.Context, parentSessionID string) map[string]struct{} {
	if b == nil || b.AgentSessions == nil || strings.TrimSpace(parentSessionID) == "" {
		return nil
	}
	result, err := b.AgentSessions.List(ctx, strings.TrimSpace(parentSessionID), ListAgentsArgs{IncludeClosed: true})
	if err != nil || result == nil || len(result.Agents) == 0 {
		return nil
	}
	refs := make(map[string]struct{}, len(result.Agents)*3)
	for _, agent := range result.Agents {
		if !agentStatusLooksLikeSpawnAgentChild(agent) {
			continue
		}
		addToolRefKey(refs, agent.ID)
		addToolRefKey(refs, agent.SessionID)
		addToolRefKey(refs, agent.Path)
	}
	return refs
}

func agentStatusLooksLikeSpawnAgentChild(agent AgentStatusResult) bool {
	if strings.EqualFold(strings.TrimSpace(agent.AgentType), agentcontrol.AgentTypeChild) {
		return true
	}
	if strings.TrimSpace(agent.AgentType) == "" && strings.TrimSpace(agent.TeamID) == "" && strings.TrimSpace(agent.TeammateID) == "" {
		return true
	}
	return false
}

func addToolRefKey(refs map[string]struct{}, ref string) {
	if refs == nil {
		return
	}
	if key := normalizeToolRefKey(ref); key != "" {
		refs[key] = struct{}{}
	}
}

func normalizeToolRefKey(ref string) string {
	return strings.ToLower(strings.TrimSpace(ref))
}

func payloadString(payload map[string]interface{}, key string) string {
	if payload == nil {
		return ""
	}
	value, ok := payload[key]
	if !ok {
		return ""
	}
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

// stringValue renders an argument value as text. A nil value (an absent or
// explicitly null JSON argument) must render as empty: fmt.Sprintf("%v", nil)
// yields the literal "<nil>", and callers that read identifiers through this
// helper then treated that text as a real reference. That defect is what
// produced agent sessions literally named "<nil>" (subagent_resume received
// {"id": null} and resolved it as a session reference). Typed nil pointers,
// maps, slices and interfaces read as empty for the same reason.
func stringValue(value interface{}) string {
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case fmt.Stringer:
		return typed.String()
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Ptr, reflect.Map, reflect.Slice, reflect.Interface, reflect.Func, reflect.Chan:
		if reflected.IsNil() {
			return ""
		}
	}
	return fmt.Sprintf("%v", value)
}

// agentSessionRefArgValue reads an agent-session reference argument (id or
// session_id) for the tools that act on an existing child session. Absent, JSON
// null, and the placeholder tokens a model copies out of a rendered tool result
// ("<nil>", "null") all read as empty, so the caller raises "id is required"
// instead of resolving a bogus reference into a session literally named "<nil>".
func agentSessionRefArgValue(value interface{}) string {
	text := strings.TrimSpace(stringValue(value))
	if isRenderedPlaceholderReference(text) {
		return ""
	}
	return text
}

// rejectRenderedPlaceholderID fails a call that asks for an explicit entity id
// using the placeholder text that appears in rendered tool output when an id was
// empty. Accepting such a value as a real name is what created agent sessions
// and teams literally called "<nil>".
func rejectRenderedPlaceholderID(toolName, field, value string) error {
	if !isRenderedPlaceholderReference(value) {
		return nil
	}
	return fmt.Errorf(
		"%s: %s %q is a rendered placeholder, not an id: omit %s to let the runtime generate one, or pass the id returned by the tool that created the entity",
		toolName, field, value, field)
}

func deterministicQuestionID(toolCallID string, request AskUserQuestionArgs) string {
	payload := struct {
		ToolCallID  string   `json:"tool_call_id,omitempty"`
		Prompt      string   `json:"prompt"`
		Suggestions []string `json:"suggestions,omitempty"`
		Required    bool     `json:"required"`
	}{
		ToolCallID:  strings.TrimSpace(toolCallID),
		Prompt:      strings.TrimSpace(request.Prompt),
		Suggestions: append([]string(nil), request.Suggestions...),
		Required:    request.Required,
	}
	encoded, err := json.Marshal(payload)
	if err != nil || len(encoded) == 0 {
		encoded = []byte(strings.TrimSpace(request.Prompt))
	}
	sum := sha256.Sum256(encoded)
	return "q_" + hex.EncodeToString(sum[:8])
}
