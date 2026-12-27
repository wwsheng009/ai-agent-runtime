package errors

// ErrorCode 错误码
type ErrorCode string

const (
	// 网络错误
	ErrNetworkTimeout     ErrorCode = "NETWORK_TIMEOUT"
	ErrNetworkUnavailable ErrorCode = "NETWORK_UNAVAILABLE"

	// API 错误
	ErrAPIRateLimit       ErrorCode = "API_RATE_LIMIT"
	ErrAPIUnauthorized    ErrorCode = "API_UNAUTHORIZED"
	ErrAPIPaymentRequired ErrorCode = "API_PAYMENT_REQUIRED"
	ErrAPINotFound        ErrorCode = "API_NOT_FOUND"
	ErrAPIBadRequest      ErrorCode = "API_BAD_REQUEST"
	ErrAPIServerError     ErrorCode = "API_SERVER_ERROR"

	// 工具错误
	ErrToolNotFound         ErrorCode = "TOOL_NOT_FOUND"
	ErrToolExecution        ErrorCode = "TOOL_EXECUTION"
	ErrToolTimeout          ErrorCode = "TOOL_TIMEOUT"
	ErrWritePrecondition    ErrorCode = "WRITE_PRECONDITION_FAILED"
	ErrJobNotFound          ErrorCode = "JOB_NOT_FOUND"
	ErrTurnDeadlineExceeded ErrorCode = "TURN_DEADLINE_EXCEEDED"
	ErrAgentRunCanceled     ErrorCode = "AGENT_RUN_CANCELED"
	// ErrAgentRunSuperseded marks control-plane calls (subagent_approve /
	// answer question) whose target run ownership token is no longer current:
	// the child run was interrupted, replaced by a newer turn, or its session
	// already reached a terminal state. Replaying the same request_id cannot
	// succeed; read the child status/events and re-dispatch the work.
	ErrAgentRunSuperseded   ErrorCode = "AGENT_RUN_SUPERSEDED"
	ErrApprovalExpired      ErrorCode = "APPROVAL_EXPIRED"
	ErrSessionLeaseConflict ErrorCode = "SESSION_LEASE_CONFLICT"
	ErrToolInvalidArgs      ErrorCode = "TOOL_INVALID_ARGS"
	ErrToolPathNotFound     ErrorCode = "TOOL_PATH_NOT_FOUND"
	// ErrToolPathAccessFailed marks a path that exists-or-not could not be
	// determined because the stat failed with a permission or I/O error. It must
	// stay distinct from TOOL_PATH_NOT_FOUND: a typo fix cannot help, and the
	// model needs permission/ownership guidance instead of candidate retry.
	ErrToolPathAccessFailed ErrorCode = "TOOL_PATH_ACCESS_FAILED"
	// ErrToolStaleContext marks edit/apply_patch failures where the provided
	// old_string / @@ context no longer matches the workspace. Models must
	// re-view and rebuild rather than retry the same payload unchanged.
	ErrToolStaleContext ErrorCode = "STALE_CONTEXT"
	// ErrToolShellCompat marks shell/environment mismatch failures that are
	// recoverable by changing the command shape (missing utility, wrong shell
	// dialect, Unix-only pipeline on Windows, etc.). Generic — not tool-name bound.
	ErrToolShellCompat ErrorCode = "TOOL_SHELL_COMPAT"
	// ErrAgentSpawnDepthLimit marks subagent_spawn failures caused by MaxDepth.
	// Not retryable: continue locally or use a Team Run / an existing agent.
	ErrAgentSpawnDepthLimit ErrorCode = "SPAWN_DEPTH_LIMIT"
	// ErrAgentNestedDelegation marks a child attempting to create another
	// execution node without an explicit inherited delegation opt-in.
	ErrAgentNestedDelegation ErrorCode = "NESTED_DELEGATION_DISABLED"
	// ErrAgentSubagentCircuitOpen marks fail-fast rejection after consecutive
	// failed subagent batches. It is intentionally distinct from depth/policy.
	ErrAgentSubagentCircuitOpen ErrorCode = "SUBAGENT_CIRCUIT_OPEN"
	ErrToolBrokerFailure        ErrorCode = "TOOL_BROKER_FAILURE"
	ErrProcessStartFailed       ErrorCode = "PROCESS_START_FAILED"
	ErrShellUnavailable         ErrorCode = "SHELL_UNAVAILABLE"
	ErrProcessHealthcheck       ErrorCode = "PROCESS_HEALTHCHECK_FAILED"
	// ErrSearchProviderUnavailable marks a web_search native-routing failure
	// (P2-5) where mode=force has no usable native target: model capability not
	// declared, credential missing, or endpoint config invalid. Not retryable:
	// fix webSearch.native or the provider capability, or switch to prefer.
	ErrSearchProviderUnavailable ErrorCode = "SEARCH_PROVIDER_UNAVAILABLE"

	// Agent 错误
	ErrAgentMaxSteps   ErrorCode = "AGENT_MAX_STEPS"
	ErrAgentPermission ErrorCode = "AGENT_PERMISSION"
	// ErrAgentReadOnly is a non-overridable child/tool execution boundary.
	// Approval and bypass_permissions cannot widen this policy.
	ErrAgentReadOnly ErrorCode = "AGENT_READ_ONLY"
	// ErrAgentAlreadyExists marks a deterministic spawn conflict. Retrying the
	// same explicit child id cannot succeed; callers must reuse/close it or pick
	// another id.
	ErrAgentAlreadyExists ErrorCode = "AGENT_ALREADY_EXISTS"
	// ErrAgentBusy marks subagent_input attempts that require the caller to wait for
	// the active run or explicitly request interruption before resubmitting.
	ErrAgentBusy ErrorCode = "AGENT_BUSY"
	// ErrAgentThreadLimit marks subagent_spawn attempts rejected by
	// agents.maxThreads. The quota is a live count of active children, so the
	// caller must free capacity (close/reuse) instead of replaying the spawn.
	ErrAgentThreadLimit ErrorCode = "AGENT_THREAD_LIMIT"
	// ErrSubagentCapabilityUnsupported marks a spawn request whose optional
	// task fields ask for a capability the deployment did not grant at
	// admission time (capabilities negotiation, DSH-borrowing plan P1-1').
	// Not retryable: replaying the same task fields cannot succeed; the caller
	// must drop the refused field or extend the deployment capabilities.
	ErrSubagentCapabilityUnsupported ErrorCode = "SUBAGENT_CAPABILITY_UNSUPPORTED"
	// ErrAgentRegistryUnavailable marks durable agent-registry failures (store
	// not initialized/closed). Not model-retryable: the host must fix wiring.
	ErrAgentRegistryUnavailable ErrorCode = "AGENT_REGISTRY_UNAVAILABLE"
	// ErrAgentSessionNotFound marks an opaque session_ref_* that is not present
	// in the current parent session's durable handle registry.
	ErrAgentSessionNotFound ErrorCode = "AGENT_SESSION_NOT_FOUND"
	// ErrSessionNotFound marks the acting session's own record missing from the
	// session store (deleted, expired, or never persisted). It is a host-side
	// lifecycle failure, not a path/reference input error: replaying the same
	// call cannot succeed, and it must never be classified as TOOL_PATH_NOT_FOUND.
	ErrSessionNotFound     ErrorCode = "SESSION_NOT_FOUND"
	ErrContextBudget       ErrorCode = "CONTEXT_BUDGET_EXCEEDED"
	ErrStreamInterrupted   ErrorCode = "STREAM_INTERRUPTED"
	ErrUpstreamUnavailable ErrorCode = "UPSTREAM_UNAVAILABLE"

	// 内存错误
	ErrMemoryFull ErrorCode = "MEMORY_FULL"

	// Workflow 错误
	ErrWorkflowCycle ErrorCode = "WORKFLOW_CYCLE"
	ErrWorkflowStep  ErrorCode = "WORKFLOW_STEP"

	// Skill 错误
	ErrSkillNotFound     ErrorCode = "SKILL_NOT_FOUND"
	ErrSkillLoadFailed   ErrorCode = "SKILL_LOAD_FAILED"
	ErrInvalidManifest   ErrorCode = "INVALID_MANIFEST"
	ErrToolNotRegistered ErrorCode = "TOOL_NOT_REGISTERED"
	// ErrSkillUnavailable 表示技能存在但依赖不满足（如声明依赖的工具未在
	// 当前运行时 surface 注册），因此不进入可执行集合。错误 context 携带
	// missing_tools/reason/path/scope/hint，调用方据此给出可操作引导（SK-4）。
	ErrSkillUnavailable ErrorCode = "SKILL_UNAVAILABLE"

	// 验证错误
	ErrValidationFailed ErrorCode = "VALIDATION_FAILED"

	// 配置错误
	ErrConfigNotFound ErrorCode = "CONFIG_NOT_FOUND"
	ErrConfigInvalid  ErrorCode = "CONFIG_INVALID"
)
