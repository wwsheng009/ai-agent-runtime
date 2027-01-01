package chat

import (
	"context"
	"encoding/json"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/checkpoint"
	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Command represents a session actor command.
type Command interface {
	isCommand()
}

// SubmitPrompt triggers a new prompt execution.
type SubmitPrompt struct {
	Ctx context.Context
	// RunCtx, when set by a background submitter, owns execution after durable
	// admission. Ctx still bounds queueing, history persistence and state claim.
	RunCtx           context.Context
	Prompt           string
	ImagePaths       []string
	ImageArtifactDir string
	RunMeta          *team.RunMeta
	RouteOverride    *RunRouteOverride
	// TurnSystemMessages 是本回合一次性 system 注入（如 /skill 的 ProgramGuide）。
	TurnSystemMessages []runtimetypes.Message
	// ReplaceHistory replaces the durable history before the prompt is appended.
	ReplaceHistory []runtimetypes.Message
	// PromptPrefix holds other user submissions in this same request.
	PromptPrefix []runtimetypes.Message
	// TurnPinnedTools 是本回合一次性工具叠加通道（skill tools-pin 已废除，
	// /skill 不再填充；通道保留给未来经评审的回合级注入需求），只影响本次
	// run，不写回会话级稳定工具面。
	TurnPinnedTools []runtimetypes.ToolDefinition
	// TurnIDSelected receives the actor-authoritative identity after durable
	// suspension lookup and before the prompt is loaded or persisted.
	TurnIDSelected func(string)
	// RetryInputID identifies an admitted CLI input, never a new submission.
	RetryInputID string
	// TriggerTurnAuto marks a prompt submitted by the P0-3b trigger_turn drain.
	TriggerTurnAuto bool
	// mailboxInstruction is accepted by the receiving actor itself. It carries
	// reply routing, not caller authority over the recipient's runtime state.
	mailboxInstruction *team.MailMessage
	// Accepted is notified after the prompt has been appended to session history,
	// persisted, and the run has claimed runtime state. It is a delivery receipt,
	// not a turn-completion/finalization signal.
	Accepted chan error
	Reply    chan SubmitResult
}

func (cmd SubmitPrompt) acknowledgeAccepted(err error) {
	if cmd.Accepted == nil {
		return
	}
	select {
	case cmd.Accepted <- err:
	default:
	}
}

// RunRouteOverride carries per-run model routing values for a chat execution.
// It is intentionally limited to LLM request routing fields and must not affect
// permission mode, tool approval, or workspace policy.
type RunRouteOverride struct {
	Provider        string
	Model           string
	ReasoningEffort string
	// Context-only team/task scope, matching the direct Web branch: these do
	// not create an active team run or enable team tools.
	TeamID string
	TaskID string
	// DisableTools is a per-run execution override. The request catalog stays
	// visible while tool choice is forced to none and execution is denied.
	DisableTools bool
	// DisableSkillRoute prevents the first run from executing tryRouteSkill.
	// Callers that only route when explicitly requested set this true.
	DisableSkillRoute bool
	// MaxSteps and Thinking are request-scoped loop overrides. They are
	// intentionally kept out of the persisted session route so a single turn
	// cannot silently change later turns.
	MaxSteps int
	Thinking *runtimetypes.ThinkingConfig
}

// Clone returns a defensive copy of the route override.
func (r *RunRouteOverride) Clone() *RunRouteOverride {
	if r == nil {
		return nil
	}
	clone := *r
	clone.Thinking = runtimetypes.CloneThinkingConfig(r.Thinking)
	return &clone
}

// SubmitResult carries the outcome of SubmitPrompt.
type SubmitResult struct {
	Result *agent.Result
	Err    error
}

// ContinueSession resumes execution without appending a new user prompt.
type ContinueSession struct {
	mailbox *mailboxWake
	Ctx     context.Context
	// RunCtx is detached from the short admission context when a host needs an
	// acceptance receipt for a background continuation. Keeping the two
	// contexts separate prevents a successful delivery receipt from being
	// followed by cancellation of the model run when the caller's deadline
	// expires.
	RunCtx               context.Context
	ContinuationPrompt   string
	ContinuationMetadata map[string]interface{}
	StripMetadataKeys    []string
	RunMeta              *team.RunMeta
	Reply                chan SubmitResult
	Accepted             chan error
}

// ContinueOption customizes ContinueSession without changing the visible
// conversation history contract.
type ContinueOption struct {
	mailbox              *mailboxWake
	ContinuationPrompt   string
	ContinuationMetadata map[string]interface{}
	StripMetadataKeys    []string
}

// ApproveTool responds to a pending approval request.
type ApproveTool struct {
	Ctx       context.Context
	RequestID string
	Allow     bool
	// PatchedArgs optionally replaces the tool arguments on an allow.
	PatchedArgs json.RawMessage
	// §4.8：审批选项。RememberScope 取 ""|once|session|project（"" 等价 once）；
	// RememberPattern 仅在宿主显式给出时使用（HTTP 面不暴露，恒由引擎派生）；
	// Feedback 是用户的自由文本说明，拒绝时随决策原因回给模型。
	RememberScope   string
	RememberPattern string
	Feedback        string
	Reply           chan error
}

// RetirePendingInteraction clears a parked approval/tool/question without
// resuming the run. Used when a session is closed/cancelled: the decision is
// recorded and published so parent inboxes do not stay unresolved forever.
type RetirePendingInteraction struct {
	Ctx    context.Context
	Reason string
	Reply  chan retirePendingInteractionResult
}

type retirePendingInteractionResult struct {
	canceledTurn bool
	err          error
}

// AnswerQuestion answers a pending user question request.
type AnswerQuestion struct {
	Ctx        context.Context
	QuestionID string
	Answer     string
	Reply      chan error
}

// FailQuestion fails a pending user question request without an answer:
// used when no surface can produce a real answer so the parked
// ask_user_question call ends with an error instead of a fabricated one.
type FailQuestion struct {
	Ctx        context.Context
	QuestionID string
	Cause      error
	Reply      chan error
}

// InterruptOutcome reports whether an active run was canceled.
type InterruptOutcome struct {
	ActiveRunCancelled bool
	// TurnMismatch reports that a caller-supplied turn_id did not match the
	// active run. ObservedTurnID is the identity found instead.
	TurnMismatch   bool
	ObservedTurnID string
}

// Interrupt attempts to stop an active execution.
type Interrupt struct {
	Ctx    context.Context
	TurnID string
	Reply  chan InterruptOutcome
}

// RewindResult carries the outcome of a checkpoint rewind.
type RewindResult struct {
	Result *checkpoint.RestoreResult
	Err    error
}

// RewindTo requests a rewind to a checkpoint.
type RewindTo struct {
	Ctx          context.Context
	CheckpointID string
	Mode         string
	Reply        chan RewindResult
}

// BacktrackCommandResult carries the outcome of a user-turn backtrack command.
type BacktrackCommandResult struct {
	Result *BacktrackResult
	Err    error
}

// BacktrackTo requests a user-turn backtrack (or preview when PreviewOnly is set).
type BacktrackTo struct {
	Ctx     context.Context
	Request BacktrackRequest
	Reply   chan BacktrackCommandResult
}

// CompactResult carries the outcome of a manual session compaction request.
type CompactResult struct {
	Result *compactruntime.Result
	Status compactruntime.Status
	Err    error
}

// CompactSession requests a manual session compaction.
type CompactSession struct {
	Ctx   context.Context
	Mode  string
	Reply chan CompactResult
}

// DeliverMailboxMessage notifies the actor of a mailbox message.
type DeliverMailboxMessage struct {
	Ctx     context.Context
	Message team.MailMessage
	Reply   chan error
}

// SubscribeEvents attaches a channel to the runtime event bus.
type SubscribeEvents struct {
	Ctx       context.Context
	EventType string
	Ch        chan runtimeevents.Event
	Reply     chan error
}

func (SubmitPrompt) isCommand()             {}
func (ContinueSession) isCommand()          {}
func (ApproveTool) isCommand()              {}
func (RetirePendingInteraction) isCommand() {}
func (AnswerQuestion) isCommand()           {}
func (FailQuestion) isCommand()             {}
func (Interrupt) isCommand()                {}
func (RewindTo) isCommand()                 {}
func (BacktrackTo) isCommand()              {}
func (CompactSession) isCommand()           {}
func (DeliverMailboxMessage) isCommand()    {}
func (SubscribeEvents) isCommand()          {}
