package toolbroker

import (
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentguidance"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelrouting"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// subagentSessionToolDefinitions is the single canonical model-facing surface
// for ordinary child sessions. Team Runs use the team_* family and are not a
// substitute for these mailbox operations, so both hosts advertise the same block.
func subagentSessionToolDefinitions() []types.ToolDefinition {
	return []types.ToolDefinition{
		types.ToolDefinition{
			Name:        ToolSubagentSpawn,
			Description: "Create a child session for bounded, independent work that can run in parallel and whose result is needed. Required: message — the child's initial task prompt (aliases: goal, task). A call without a task prompt is rejected instead of creating an empty child session. Unsupported arguments (for example tools_whitelist) are rejected. Use read_only to disable write tools. Set shell=false to disable shell. The returned id/session_id is the child session id and path is its agent path; pass target as that session_id or path to subagent_send/subagent_followup/subagent_input, not a batch_id. Coordinate through mailbox messages and signals; the recipient owns execution and lifecycle. There is no timeout_sec. Consume actual status and results through subagent_wait. Once all current required terminal reports are consumed, the parent may finish without querying or closing each child. Avoid delegation when the parent can finish the same work with fewer calls. Depth limit errors are not retryable: complete locally or reuse an existing child. This is separate from Team Run teammates.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id":         map[string]interface{}{"type": "string", "description": "Optional explicit child session id."},
					"session_id": map[string]interface{}{"type": "string", "description": "Alias for id."},
					"message":    map[string]interface{}{"type": "string", "description": "Required: the child's initial task prompt. a subagent_spawn call without a task prompt (or its alias goal/task) is rejected instead of creating an empty child session that has no task in context."},
					"goal":       map[string]interface{}{"type": "string", "description": "Alias for message (subagent_spawn_batch/team run name the same concept goal). Prefer message."},
					"task":       map[string]interface{}{"type": "string", "description": "Alias for message. Prefer message."},
					"prompt":     map[string]interface{}{"type": "string", "description": "Alias for message."},
					"agent_type": map[string]interface{}{"type": "string", "description": "Optional portable agent definition (builtin/user/project) whose defaults (read_only, permission_mode, model, provider) fill fields the call left empty; explicit args win. Also accepted as an orchestration role hint for the child agent."},
					"agent_ref": map[string]interface{}{
						"type":        "object",
						"description": "Optional explicit reusable Agent Definition reference. source may be builtin, user, project, profile, or agent_definition; key identifies the role. An explicit reference must resolve and fails closed. Legacy agent_type remains supported.",
						"properties": map[string]interface{}{
							"source":  map[string]interface{}{"type": "string", "description": "Role source: builtin, user, project, profile, agent_definition, or auto to resolve a file Agent Definition."},
							"key":     map[string]interface{}{"type": "string", "description": "Agent Definition name."},
							"version": map[string]interface{}{"type": "integer", "minimum": 0, "description": "Must be omitted; file Agent Definitions are unversioned."},
						},
						"required":             []string{"key"},
						"additionalProperties": false,
					},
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
					"permission_mode":        map[string]interface{}{"type": "string", "enum": []string{"default", "accept_edits", "plan", "bypass_permissions", "dont_ask"}, "description": "Omit to inherit the parent session's mode, subject to agent-definition defaults. read_only does not select a permission mode. Explicit plan and the plan agent's default are preserved. The parent session mode is the ceiling for the session tree: plan and dont_ask cannot be widened, and bypass_permissions pins approval-asking default/accept_edits children. Other requests wider than the parent mode are blocked by default and pinned back to the parent mode, reported in route_warnings plus a next_action. Set AICLI_AGENTS_ALLOW_PERMISSION_ESCALATION=1 to explicitly allow children to request a wider mode for trusted bounded subtasks. Use bypass_permissions only when the child task is trusted and bounded. Use dont_ask for unattended/CI children that must fail closed (deny instead of prompting)."},
					"completion_requirement": map[string]interface{}{"type": "string", "enum": []string{"none"}, "description": "Optional child completion contract. Ordinary subagent_spawn sessions only support none; use team_run_create/team_run_start for complete_task Team workers."},
					"completionRequirement":  map[string]interface{}{"type": "string", "enum": []string{"none"}, "description": "Compatibility alias for completion_requirement. Ordinary children only support none."},
					"isolation":              map[string]interface{}{"type": "string", "enum": []string{"none", "worktree"}, "description": "Optional workspace isolation for the child. worktree creates a dedicated git worktree under .aicli/agent-worktrees; fails closed with no main-tree fallback."},
					"workspace_path":         spawnAgentWorkspacePathSchema(),
					"read_only":              map[string]interface{}{"type": "boolean", "description": runtimepolicy.ReadOnlyChildOptionDescription + spawnAgentReadOnlyPermissionDescription},
					"shell":                  map[string]interface{}{"type": "boolean", "description": runtimepolicy.ChildShellOptionDescription},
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
			Description: "Read-only diagnostic inventory of child sessions (direct subagent_spawn plus materialized subagent_spawn_batch workers) and durable batch-task rows for the current root session (the caller's main-agent tree; the scope is host-derived). Use this tool to query child status when needed. This is not the child-result consumption channel or a completion gate: consume reports through subagent_wait; querying every child is not required. Running batch tasks are always listed; terminal tasks require include_closed=true. Batch-task rows carry batch_id, current_task_id, and messageable: true once the worker's real child session exists, false while unbound (rejected until materialized). A raw batch_id is a group handle, not a session: use task_id/child_session_id for session tools. This read never closes, resumes, or reconciles child lifecycle. This is separate from Team Run task progress.",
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
			Description: "Required: target and message. Deliver a plain message to an existing child session mailbox (direct subagent_spawn or a materialized subagent_spawn_batch worker) without requesting a new turn. The recipient reads it on its next natural turn. Returns a delivery receipt, not execution status or completion. The parent may query status through read-only tools, but must not mutate the recipient lifecycle. Pass target as an existing child_session_id, agent path, or a durable task_id that resolves to a materialized child session; a raw batch_id is a batch handle rather than a session id and is rejected, and an unbound batch task is rejected until its worker session exists—no fake session is created. This does not address Team Run teammates.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"target":  map[string]interface{}{"type": "string", "description": "Child_session_id, agent path such as /root/worker, or a durable batch task_id that resolves to a materialized worker. Never pass a raw batch_id (batch_*)."},
					"message": map[string]interface{}{"type": "string", "description": "Message to deliver."},
				},
				"required": []string{"target", "message"},
			},
		},
		types.ToolDefinition{
			Name:        ToolSubagentFollowup,
			Description: "Required: target and message. Enqueue a follow-up task in an existing child session mailbox (direct subagent_spawn or a materialized subagent_spawn_batch worker) with trigger_turn=true. The recipient owns admission and execution after its current owner finishes; interrupt=true is not needed. Returns a delivery receipt, not proof that a run started or completed. Consume the recipient's actual status and terminal result through subagent_wait; a closed recipient rejects the task through its own report rather than being revived by the parent. Pass target as an existing child_session_id, agent path, or task_id that resolves to a materialized worker; raw batch_id values and unbound batch tasks are rejected. This does not address Team Run teammates.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"target":  map[string]interface{}{"type": "string", "description": "Child_session_id, agent path such as /root/worker, or a durable batch task_id that resolves to a materialized worker. Never pass a raw batch_id (batch_*)."},
					"message": map[string]interface{}{"type": "string", "description": "Follow-up task prompt."},
				},
				"required": []string{"target", "message"},
			},
		},
		types.ToolDefinition{
			Name:        ToolSubagentInput,
			Description: "Required: target and message. Enqueue input for an existing child session (direct subagent_spawn or a materialized subagent_spawn_batch worker). interrupt=false behaves like subagent_followup. interrupt=true enqueues an interrupt signal carrying the next prompt; the recipient cancels and waits for its own run owner before admitting that prompt. The parent does not stop, wait on, or replace the child run directly. Returns a delivery receipt, not cancellation or completion confirmation; actual status and results arrive through subagent_wait. Pass target as an existing child_session_id, agent path, or task_id that resolves to a materialized worker; raw batch_id values and unbound batch tasks are rejected. This does not address Team Run teammates.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"target":    map[string]interface{}{"type": "string", "description": "Child_session_id, agent path such as /root/worker, or a materialized batch task_id. Never pass a raw batch_id (batch_*)."},
					"message":   map[string]interface{}{"type": "string", "description": "Prompt to send to the child agent."},
					"interrupt": map[string]interface{}{"type": "boolean", "description": "Request an interrupt signal carrying the next prompt; the recipient owns cancellation and subsequent admission."},
				},
				"required": []string{"target", "message"},
			},
		},
		types.ToolDefinition{
			Name:        ToolSubagentApprove,
			Description: "Required: target, request_id, and allow. Enqueue an approval decision signal for an existing child session (direct subagent_spawn or a materialized subagent_spawn_batch worker). Use the request id from a subagent_wait attention report; do not repeatedly wait for the same decision. Returns a signal delivery receipt, not proof that approval was applied or a run resumed. The recipient validates the attention identity and owns execution; consume its actual status and result through subagent_wait. This is not a new task dispatch. Pass target as the child_session_id, agent path, or a task_id resolving to the materialized worker; raw batch_id and unbound batch task targets are rejected.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"target":       map[string]interface{}{"type": "string", "description": "Child_session_id, agent path such as /root/worker, or a materialized batch task_id. Never pass a raw batch_id (batch_*)."},
					"request_id":   map[string]interface{}{"type": "string", "description": "Pending approval request id from subagent_wait status or approval_requested event."},
					"allow":        map[string]interface{}{"type": "boolean", "description": "true to approve the child tool call, false to deny it."},
					"patched_args": map[string]interface{}{"type": "object", "description": "Optional replacement tool arguments to use when approving."},
				},
				"required": []string{"target", "request_id", "allow"},
			},
		},
		types.ToolDefinition{
			Name:        ToolSubagentAnswer,
			Description: "Required: target, question_id, and answer. Enqueue an answer signal for an existing child session (direct subagent_spawn or a materialized subagent_spawn_batch worker). Use the question id from the parent-mailbox attention report (`result_ref=attention:<id>`). Returns a signal delivery receipt, not proof that the answer was applied or a run resumed. The recipient validates the pending question and owns continuation; consume its actual status and result through subagent_wait. This is not a new prompt or task dispatch. Use subagent_approve for tool approvals, and team_task_report / team_send for Team Run teammates. Pass target as the child_session_id, agent path, or a task_id resolving to the materialized worker; raw batch_id and unbound batch task targets are rejected.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"target":      map[string]interface{}{"type": "string", "description": "Child_session_id, agent path such as /root/worker, or a materialized batch task_id. Never pass a raw batch_id (batch_*)."},
					"question_id": map[string]interface{}{"type": "string", "description": "Pending child question id from the mailbox attention result_ref or question_asked event."},
					"request_id":  map[string]interface{}{"type": "string", "description": "Alias for question_id."},
					"answer":      map[string]interface{}{"type": "string", "description": "Answer text delivered to the waiting child."},
				},
				"required": []string{"target", "question_id", "answer"},
			},
		},
		types.ToolDefinition{
			Name:        ToolSubagentWait,
			Description: "Wait for the parent mailbox. Returns unread child reports (progress, attention, or terminal) plus the mailbox wait state. This tool takes no target id: do not pass batch_id, task_id, or session_id; it only observes the parent mailbox. ready_ids are mailbox task ids (not child_session_id); each message carries task_id and child_id. Each call returns one bounded mailbox page; continue with the previous latest_seq when more unread reports remain. It never reads or mutates child execution rows. Once all current required terminal reports are consumed, the parent may finish without querying or closing each child. Delivery receipts, progress, and attention are not terminal reports. Pass peek=true for one immediate non-blocking snapshot; omit peek when you intend to block. Consume returned messages directly. If timed_out, follow next_action and do not immediately repeat the same wait while independent work remains. Do not use this for Team Run teammate ids. " + agentguidance.WaitDisciplineText(),
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"after_seq":  map[string]interface{}{"type": "integer", "description": "Wait only for parent-mailbox reports after this mailbox sequence (use the latest_seq from the previous wait)."},
					"timeout_ms": map[string]interface{}{"type": "integer", "description": agentguidance.WaitTimeoutArgText(agentcontrol.DefaultWaitTimeoutMs, agentcontrol.MinWaitTimeoutMs, agentcontrol.MaxWaitTimeoutMs)},
					"peek":       map[string]interface{}{"type": "boolean", "description": "Return one non-blocking snapshot immediately without opening a wait window or consuming the active-wait budget. Use peek only for a cheap readiness check; omit it when you intend to block for completion."},
				},
			},
		},
		types.ToolDefinition{
			Name:        ToolSubagentEvents,
			Description: "Read collaboration events. With target, reads recent runtime events for a subagent_spawn child session and optionally waits for new events. This is a diagnostic execution view; child results must be consumed through subagent_wait. Do not pass a batch_id (batch_*): it identifies a group, not one child session; pass a batch task_id or child_session_id as target instead. If a batch task id has not been assigned a child session yet, returns pending=true rather than an error; use subagent_wait to observe readiness and read events after binding. If the child is waiting_approval, inspect the returned approval_requested event/status instead of polling repeatedly. When count=0 or timed_out, follow next_action and do not immediately re-call with the same target/after_seq; prefer subagent_wait for readiness. Results report latest_seq/has_more/unread_count: when has_more=true, consume the returned events first and only then re-call with after_seq=latest_seq. A repeated read with the same after_seq on a window that did not move returns unchanged=true plus repeat_count — treat it as \"no new events\" and do not re-read that window. Pass view=tool_progress for a token-cheap progress window (tool events plus terminal/approval events; filtered reports how many were dropped). Omit target to return only a read-only preview of agentmailbox v2 child reports; it never reads the legacy AgentControl mailbox and never advances the parent mailbox cursor. Do not use this for Team Run teammate ids such as member-1; call team_wait with the team run team_id for team lifecycle events.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"target":    map[string]interface{}{"type": "string", "description": "Child_session_id, agent path such as /root/worker, or a batch task id from a dispatch receipt (a task id resolves to its child session inside your own session scope while the task is running). Do not pass a batch_id (batch_*): it identifies a group, not one child session. Omit target to read parent mailbox/collab events."},
					"after_seq": map[string]interface{}{"type": "integer", "description": "Only return events after this sequence number."},
					"limit":     map[string]interface{}{"type": "integer", "description": "Maximum number of events to return."},
					"wait_ms":   map[string]interface{}{"type": "integer", "description": agentguidance.EventsWaitArgText(agentcontrol.MinWaitTimeoutMs, agentcontrol.MaxWaitTimeoutMs)},
					"view":      map[string]interface{}{"type": "string", "enum": []string{AgentEventsViewAll, AgentEventsViewToolProgress}, "description": "Projection of the window: all (default) or tool_progress (tool events plus terminal/approval events)."},
				},
			},
		},
		types.ToolDefinition{
			Name:        ToolSubagentClose,
			Description: "Enqueue close signals for a direct subagent_spawn child session, agent path, one durable batch task, or a whole subagent_spawn_batch batch. Required: target or batch_id. batch_id requests close for the whole batch; unmaterialized tasks are handled by their scheduler. Returns signal delivery receipts, not proof that children stopped or tasks were canceled. Each recipient owns cancellation, run-owner completion, pending-interaction retirement, and its terminal report. Consume actual results through subagent_wait. Do not close children merely to let the parent finish after all current required terminal reports have been consumed.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"target":   map[string]interface{}{"type": "string", "description": "Direct child session id, agent path such as /root/worker, a batch task_id, a child_session_id, or a batch_id. Use batch_id to make batch-wide close explicit."},
					"batch_id": map[string]interface{}{"type": "string", "description": "subagent_spawn_batch batch id from the dispatch receipt; request close signals for the batch. Use target with a task_id or child_session_id to address one task."},
				},
				"anyOf": []map[string]interface{}{
					{"required": []string{"target"}},
					{"required": []string{"batch_id"}},
				},
			},
		},
		types.ToolDefinition{
			Name:        ToolSubagentResume,
			Description: "Required: target. Enqueue a resume signal in the mailbox of an existing child session (direct subagent_spawn or a materialized subagent_spawn_batch worker). Returns a signal delivery receipt, not execution status. The recipient decides whether it can resume; the parent does not recreate its actor, reopen a closed session, or approve pending work. Consume actual status and results through subagent_wait. Pass target as the child_session_id, agent path, or a task_id resolving to the materialized worker; raw batch_id and unbound batch task targets are rejected.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"target": map[string]interface{}{"type": "string", "description": "Child_session_id, agent path such as /root/worker, or a materialized batch task_id. Never pass a raw batch_id (batch_*)."},
				},
				"required": []string{"target"},
			},
		},
		types.ToolDefinition{
			Name:        ToolSubagentApplyWorktree,
			Description: "Required: target. Apply a direct subagent_spawn child's worktree isolation changes into the main repository. Durable batch workers are not supported. Default removes the worktree after apply; set keep=true to preserve it. Call this from the parent after reviewing child output; completion does not auto-apply. Applies only tracked changes reachable from the isolation branch and, when paths is set, only those paths (the rest are reported as skipped_paths); refuses to overwrite local main-tree changes unless force=true.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"target": map[string]interface{}{"type": "string", "description": "Child agent session id or path such as /root/worker."},
					"paths":  map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Optional relative paths to apply. Empty applies all tracked changes from the isolation branch."},
					"keep":   map[string]interface{}{"type": "boolean", "description": "When true, keep the worktree after apply (default false removes it)."},
					"force":  map[string]interface{}{"type": "boolean", "description": "When true, overwrite local main-tree changes in the applied paths. Default false refuses the apply and returns conflicts plus next_action instead of losing local edits."},
				},
				"required": []string{"target"},
			},
		},
		types.ToolDefinition{
			Name:        ToolSubagentDiscardWorktree,
			Description: "Required: target. Discard a direct subagent_spawn child's worktree isolation without applying changes to the main repository. Durable batch workers are not supported. Use when rejecting isolated work after reviewing its result. A close signal is not worktree cleanup confirmation; workspace disposal is separate from the parent's mailbox completion gate.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"target": map[string]interface{}{"type": "string", "description": "Child agent session id or path such as /root/worker."},
				},
				"required": []string{"target"},
			},
		},
	}
}
