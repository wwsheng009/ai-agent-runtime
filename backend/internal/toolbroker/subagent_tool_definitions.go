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
// substitute for these controls, so both host modes advertise the same block.
func subagentSessionToolDefinitions() []types.ToolDefinition {
	return []types.ToolDefinition{
		types.ToolDefinition{
			Name:        ToolSubagentSpawn,
			Description: "Create a child session for bounded, independent work that can run in parallel and whose result is needed. Required: message — the child's initial task prompt (aliases: goal, task). A call without a task prompt is rejected instead of creating an empty child session. Unsupported arguments (for example tools_whitelist) are rejected. Use read_only for the write boundary; read_only does not remove shell. Set shell=false only when the child must have no shell at all. Child lifetime is parent-controlled: there is no timeout_sec, use subagent_close/subagent_cancel to converge. Avoid delegation when the parent can finish the same work with fewer calls. Depth limit errors are not retryable: complete locally, reuse an existing child, or use team_run_create/team_run_start. This is separate from Team Run teammates.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id":                   map[string]interface{}{"type": "string", "description": "Optional explicit child session id."},
					"session_id":           map[string]interface{}{"type": "string", "description": "Alias for id."},
					"message":              map[string]interface{}{"type": "string", "description": "Required: the child's initial task prompt. a subagent_spawn call without a task prompt (or its alias goal/task) is rejected instead of creating an empty child session that has no task in context."},
					"goal":                 map[string]interface{}{"type": "string", "description": "Alias for message (subagent_spawn_batch/team run name the same concept goal). Prefer message."},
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
					"completion_requirement": map[string]interface{}{"type": "string", "enum": []string{"none"}, "description": "Optional child completion contract. Ordinary subagent_spawn sessions only support none; use team_run_create/team_run_start for complete_task Team workers."},
					"completionRequirement":  map[string]interface{}{"type": "string", "enum": []string{"none"}, "description": "Compatibility alias for completion_requirement. Ordinary children only support none."},
					"isolation":              map[string]interface{}{"type": "string", "enum": []string{"none", "worktree"}, "description": "Optional workspace isolation for the child. worktree creates a dedicated git worktree under .aicli/agent-worktrees; fails closed with no main-tree fallback."},
					"workspace_path":         spawnAgentWorkspacePathSchema(),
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
			Description: "List subagent_spawn child sessions plus durable subagent_spawn_batch batch-task rows for the current root session (the calling session's main-agent tree; the scope is host-derived and cannot be changed by the caller). This is a diagnostic/control inventory, not the child-result channel: consume reports through subagent_wait. Running batch tasks are always listed; terminal tasks require include_closed=true. This is separate from Team Run task progress.",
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
			Description: "Deliver a plain message to a subagent_spawn child session mailbox without starting a new turn (idle or busy); the child reads it on its next natural turn. Returns delivered/queued/triggered/duplicate. A closed child returns agent session is closed instead of silently dropping the message. This does not address Team Run teammates.",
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
			Description: "Send input to an existing subagent_spawn child session. interrupt=true stops the active run (bounded wait) before submitting the prompt. interrupt=false behaves like subagent_followup: an idle child starts a turn immediately, a busy child gets a queued mailbox delivery with trigger_turn=true (queued=true) that starts a turn when the current run ends. Returns delivered/queued/triggered/duplicate. A closed child returns agent session is closed. This does not address Team Run teammates.",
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
			Name:        ToolSubagentAnswer,
			Description: "Answer a pending question raised by a subagent_spawn child session. Use the question id from the parent-mailbox attention report (`result_ref=attention:<id>`) or from subagent_events. This resumes the waiting child; it is not a new prompt. Use subagent_approve for tool approvals, and team_task_report / team_send for Team Run teammates.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id":          map[string]interface{}{"type": "string", "description": "Child agent session id or path such as /root/worker."},
					"session_id":  map[string]interface{}{"type": "string", "description": "Alias for id."},
					"question_id": map[string]interface{}{"type": "string", "description": "Pending child question id from the mailbox attention result_ref or question_asked event."},
					"request_id":  map[string]interface{}{"type": "string", "description": "Alias for question_id."},
					"answer":      map[string]interface{}{"type": "string", "description": "Answer text delivered to the waiting child."},
				},
				"required": []string{"question_id", "answer"},
			},
		},
		types.ToolDefinition{
			Name:        ToolSubagentWait,
			Description: "Wait for the parent mailbox. Returns unread child reports (progress, attention, or terminal) plus the mailbox wait state. Each call returns one bounded mailbox page; continue with the previous latest_seq when more unread reports remain. It never reads or mutates child execution rows. Pass peek=true for one immediate non-blocking snapshot; omit peek when you intend to block. Consume returned messages directly. If timed_out, follow next_action and do not immediately repeat the same wait while independent work remains. Do not use this for Team Run teammate ids. " + agentguidance.WaitDisciplineText(),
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
			Description: "Read collaboration events. With id, reads recent runtime events for a subagent_spawn child session and optionally waits for new events. This is a diagnostic execution view; child results must be consumed through subagent_wait. If a batch task id has not been assigned a child session yet, returns pending=true rather than an error; use subagent_wait to observe readiness and read events after binding. If the child is waiting_approval, inspect the returned approval_requested event/status instead of polling repeatedly. When count=0 or timed_out, follow next_action and do not immediately re-call with the same id/after_seq; prefer subagent_wait for readiness. Results report latest_seq/has_more/unread_count: when has_more=true, consume the returned events first and only then re-call with after_seq=latest_seq. A repeated read with the same after_seq on a window that did not move returns unchanged=true plus repeat_count — treat it as \"no new events\" and do not re-read that window. Pass view=tool_progress for a token-cheap progress window (tool events plus terminal/approval events; filtered reports how many were dropped). Without id, returns only a read-only preview of agentmailbox v2 child reports; it never reads the legacy AgentControl mailbox and never advances the parent mailbox cursor. Do not use this for Team Run teammate ids such as member-1; call team_wait with the team run team_id for team lifecycle events.",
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
	}
}
