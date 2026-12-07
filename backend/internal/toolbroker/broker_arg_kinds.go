package toolbroker

import "fmt"

// brokerToolArgKinds declares the JSON kind the broker requires for every
// argument that execute() reads with a bare type assertion.
//
// The assertion form `if value, ok := args[key].(bool); ok` is the failure
// class this table closes: a mismatched kind is *not* reported anywhere, the
// request keeps its zero value, and the documented default is silently
// substituted for what the caller asked for. For these keys the default is the
// unsafe direction, so a wrong kind used to change the meaning of a call
// instead of failing it:
//
//   - subagent_apply_worktree keep: "true" removed the worktree the caller asked
//     to preserve (keep defaults to false, which deletes it).
//   - subagent_approve allow: "true" was denied as if allow were missing.
//   - team_mailbox/team_task_context mark_read: "true" left the digest
//     unread, so the same messages were reported again on the next call.
//   - subagent_list include_closed: "true" hid the closed children the caller
//     asked for.
//   - supervision_snapshot include_resolved: "true" dropped resolved rows.
//   - team_task_report/team_task_block notify_lead/auto_replan: "true"
//     silently skipped the lead notification or the replan.
//   - team_wait require_summary: "false"
//     fell back to the pointer default instead of the requested value.
//   - the identifier keys: a numeric id was dropped, and subagent_wait /
//     subagent_events then silently switched to mailbox-only mode on the
//     caller's own session instead of addressing the child.
//
// Numeric keys are validated here as well as at their read site: this table
// rejects a wrong kind before dispatch (so the error never depends on which
// service the tool reaches first), while the read site keeps the stricter
// coercion rules - a whole-number check, an int narrowing and range guards.
//
// Keys whose kind is already validated by a dedicated tool validator
// (subagent_spawn via spawnAgentFieldKinds, subagent_input via
// validateAgentMessageToolArgTypes) are not repeated here.
//
// Object- and list-valued keys are covered too, because dropping them is just
// as silent: `startup_acceptance` as a string launched the job with no
// acceptance gate, `patched_args` as a string approved the original arguments,
// and `ids: [1, 2]` emptied the target list so subagent_wait fell back to reading
// the caller's own mailbox.
var brokerToolArgKinds = map[string]map[string]string{
	ToolAskUserQuestion: {
		"required":    toolArgFieldBool,
		"suggestions": toolArgFieldStringOrList,
	},
	ToolPlanEnter: {
		"plan_path":        toolArgFieldStringOrList,
		"plan_write_paths": toolArgFieldStringOrList,
	},
	ToolPlanExit: {
		"decision": toolArgFieldString,
	},
	ToolPlanReview: {
		"plan_id":         toolArgFieldString,
		"plan_path":       toolArgFieldString,
		"version":         toolArgFieldNumber,
		"compare_version": toolArgFieldNumber,
	},
	ToolJobStart: {
		"command":             toolArgFieldString,
		"cwd":                 toolArgFieldString,
		"restart_policy":      toolArgFieldString,
		"finalization_policy": toolArgFieldString,
		"startup_acceptance":  toolArgFieldObject,
		"timeout_sec":         toolArgFieldNumber,
		"priority":            toolArgFieldNumber,
		"interactive":         toolArgFieldBool,
		"tty":                 toolArgFieldBool,
		"cols":                toolArgFieldNumber,
		"rows":                toolArgFieldNumber,
	},
	ToolJobOutput: {
		"job_id":     toolArgFieldString,
		"offset":     toolArgFieldNumber,
		"limit":      toolArgFieldNumber,
		"wait":       toolArgFieldString,
		"timeout_ms": toolArgFieldNumber,
	},
	ToolJobCancel: {
		"job_id":  toolArgFieldString,
		"task_id": toolArgFieldString,
		"reason":  toolArgFieldString,
	},
	ToolJobMonitor: {
		"cancel":          toolArgFieldBool,
		"job_id":          toolArgFieldString,
		"task_id":         toolArgFieldString,
		"check_after_ms":  toolArgFieldNumber,
		"max_duration_ms": toolArgFieldNumber,
	},
	ToolJobControl: {
		"job_id":  toolArgFieldString,
		"task_id": toolArgFieldString,
		"action":  toolArgFieldString,
		"reason":  toolArgFieldString,
	},
	ToolJobInput: {
		"job_id":        toolArgFieldString,
		"task_id":       toolArgFieldString,
		"session_id":    toolArgFieldString,
		"chars":         toolArgFieldString,
		"input":         toolArgFieldString,
		"yield_time_ms": toolArgFieldNumber,
		"close_stdin":   toolArgFieldBool,
	},
	ToolSubagentList: {
		"include_closed": toolArgFieldBool,
		"path_prefix":    toolArgFieldString,
	},
	ToolSubagentSend: {
		"id":         toolArgFieldString,
		"session_id": toolArgFieldString,
		"target":     toolArgFieldString,
	},
	ToolSubagentFollowup: {
		"id":         toolArgFieldString,
		"session_id": toolArgFieldString,
		"target":     toolArgFieldString,
	},
	ToolSubagentApprove: {
		"allow":        toolArgFieldBool,
		"request_id":   toolArgFieldString,
		"patched_args": toolArgFieldObject,
	},
	ToolSubagentWait: {
		"id":          toolArgFieldString,
		"session_id":  toolArgFieldString,
		"ids":         toolArgFieldStringOrList,
		"session_ids": toolArgFieldStringOrList,
		"after_seq":   toolArgFieldNumber,
		"timeout_ms":  toolArgFieldNumber,
		"peek":        toolArgFieldBool,
	},
	ToolSubagentEvents: {
		"id":         toolArgFieldString,
		"session_id": toolArgFieldString,
		"view":       toolArgFieldString,
		"after_seq":  toolArgFieldNumber,
		"limit":      toolArgFieldNumber,
		"wait_ms":    toolArgFieldNumber,
	},
	ToolSubagentClose: {
		"batch_id":   toolArgFieldString,
		"id":         toolArgFieldString,
		"session_id": toolArgFieldString,
	},
	ToolSubagentResume: {
		"id":         toolArgFieldString,
		"session_id": toolArgFieldString,
	},
	ToolSubagentApplyWorktree: {
		"keep":       toolArgFieldBool,
		"force":      toolArgFieldBool,
		"id":         toolArgFieldString,
		"session_id": toolArgFieldString,
		"paths":      toolArgFieldStringOrList,
	},
	ToolSubagentDiscardWorktree: {
		"id":         toolArgFieldString,
		"session_id": toolArgFieldString,
	},
	ToolTeamWait: {
		"require_summary": toolArgFieldBool,
		"team_id":         toolArgFieldString,
		"after_seq":       toolArgFieldNumber,
		"limit":           toolArgFieldNumber,
		"timeout_ms":      toolArgFieldNumber,
	},
	ToolTeamRunCreate: {
		"blueprint_key": toolArgFieldString,
		"definition_id": toolArgFieldString,
		"dry_run":       toolArgFieldBool,
		"goal":          toolArgFieldString,
		"plan_id":       toolArgFieldString,
		"plan_revision": toolArgFieldNumber,
		"version":       toolArgFieldNumber,
	},
	ToolTeamRunStart: {
		"expected_version": toolArgFieldNumber,
		"run_id":           toolArgFieldString,
	},
	ToolTeamRunStatus: {
		"after_seq": toolArgFieldNumber,
		"run_id":    toolArgFieldString,
	},
	ToolTeamSend: {
		"body":     toolArgFieldString,
		"kind":     toolArgFieldString,
		"metadata": toolArgFieldObject,
		"task_id":  toolArgFieldString,
		"team_id":  toolArgFieldString,
		"to_agent": toolArgFieldString,
	},
	ToolTeamMailbox: {
		"agent_id":  toolArgFieldString,
		"mark_read": toolArgFieldBool,
		"team_id":   toolArgFieldString,
		"limit":     toolArgFieldNumber,
	},
	ToolTeamTaskSpec: {
		"task_id": toolArgFieldString,
		"team_id": toolArgFieldString,
	},
	ToolTeamTaskContext: {
		"include_dependencies": toolArgFieldBool,
		"include_mailbox":      toolArgFieldBool,
		"mark_read":            toolArgFieldBool,
		"task_id":              toolArgFieldString,
		"team_id":              toolArgFieldString,
		"context_budget":       toolArgFieldNumber,
		"mailbox_limit":        toolArgFieldNumber,
	},
	ToolTeamTaskReport: {
		"auto_replan":   toolArgFieldBool,
		"blocker":       toolArgFieldString,
		"handoff_to":    toolArgFieldString,
		"notify_lead":   toolArgFieldBool,
		"fencing_token": toolArgFieldString,
		"result_ref":    toolArgFieldString,
		"summary":       toolArgFieldString,
		"task_id":       toolArgFieldString,
		"task_status":   toolArgFieldString,
		"team_id":       toolArgFieldString,
	},
	ToolTeamTaskBlock: {
		"auto_replan":   toolArgFieldBool,
		"blocker":       toolArgFieldString,
		"handoff_to":    toolArgFieldString,
		"notify_lead":   toolArgFieldBool,
		"fencing_token": toolArgFieldString,
		"summary":       toolArgFieldString,
		"task_id":       toolArgFieldString,
		"task_status":   toolArgFieldString,
		"team_id":       toolArgFieldString,
	},
	ToolTeamProfileList:           {"limit": toolArgFieldNumber, "status": toolArgFieldString},
	ToolTeamProfileRead:           {"profile_id": toolArgFieldString},
	ToolTeamProfileCreate:         {"config": toolArgFieldObject},
	ToolTeamProfileUpdate:         {"config": toolArgFieldObject, "expected_version": toolArgFieldNumber, "profile_id": toolArgFieldString},
	ToolTeamProfilePublish:        {"expected_version": toolArgFieldNumber, "profile_id": toolArgFieldString, "version": toolArgFieldNumber},
	ToolTeamWorkflowList:          {"limit": toolArgFieldNumber, "status": toolArgFieldString},
	ToolTeamWorkflowRead:          {"workflow_id": toolArgFieldString},
	ToolTeamWorkflowCreate:        {"config": toolArgFieldObject},
	ToolTeamWorkflowUpdate:        {"config": toolArgFieldObject, "expected_version": toolArgFieldNumber, "workflow_id": toolArgFieldString},
	ToolTeamWorkflowPublish:       {"expected_version": toolArgFieldNumber, "version": toolArgFieldNumber, "workflow_id": toolArgFieldString},
	ToolTeamDefinitionList:        {"limit": toolArgFieldNumber},
	ToolTeamDefinitionRead:        {"definition_id": toolArgFieldString},
	ToolTeamDefinitionCreate:      {"config": toolArgFieldObject, "description": toolArgFieldString, "name": toolArgFieldString},
	ToolTeamDefinitionUpdate:      {"config": toolArgFieldObject, "definition_id": toolArgFieldString, "description": toolArgFieldString, "expected_version": toolArgFieldNumber, "name": toolArgFieldString},
	ToolTeamDefinitionValidate:    {"definition_id": toolArgFieldString, "expected_version": toolArgFieldNumber},
	ToolTeamDefinitionPublish:     {"definition_id": toolArgFieldString, "expected_version": toolArgFieldNumber},
	ToolTeamDefinitionReadVersion: {"definition_id": toolArgFieldString, "version": toolArgFieldNumber},
	ToolTeamPlanList:              {"limit": toolArgFieldNumber, "status": toolArgFieldString},
	ToolTeamPlanCompile: {
		"blueprint_key":     toolArgFieldString,
		"blueprint_version": toolArgFieldNumber,
		"definition_id":     toolArgFieldString,
		"expected_revision": toolArgFieldNumber,
		"goal":              toolArgFieldString,
		"plan_id":           toolArgFieldString,
	},
	ToolTeamPlanRead: {"plan_id": toolArgFieldString},
	ToolSupervisionSnapshot: {
		"include_resolved": toolArgFieldBool,
		"after_seq":        toolArgFieldNumber,
		"limit":            toolArgFieldNumber,
	},
	ToolSupervisionDescendants: {
		"include_terminal": toolArgFieldBool,
		"include_results":  toolArgFieldBool,
		"health":           toolArgFieldString,
		"mode":             toolArgFieldString,
		"after_seq":        toolArgFieldNumber,
		"limit":            toolArgFieldNumber,
	},
	ToolSubagentStatus: {
		"include_terminal": toolArgFieldBool,
		"include_results":  toolArgFieldBool,
		"include_digest":   toolArgFieldBool,
		"include_resolved": toolArgFieldBool,
		"health":           toolArgFieldString,
		"mode":             toolArgFieldString,
		"after_seq":        toolArgFieldNumber,
		"limit":            toolArgFieldNumber,
	},
	ToolSubagentInspectTask: {
		"include_status":   toolArgFieldBool,
		"id":               toolArgFieldString,
		"session_id":       toolArgFieldString,
		"target":           toolArgFieldString,
		"agent":            toolArgFieldString,
		"child_session_id": toolArgFieldString,
		"task_id":          toolArgFieldString,
		"sections":         toolArgFieldStringOrList,
		"offset":           toolArgFieldNumber,
		"limit":            toolArgFieldNumber,
		"max_chars":        toolArgFieldNumber,
	},
	ToolReadAgentResult: {
		"id":        toolArgFieldString,
		"task_id":   toolArgFieldString,
		"sections":  toolArgFieldStringOrList,
		"offset":    toolArgFieldNumber,
		"limit":     toolArgFieldNumber,
		"max_chars": toolArgFieldNumber,
	},
	ToolAckLifecycle: {
		"decision":         toolArgFieldString,
		"note":             toolArgFieldString,
		"notification_id":  toolArgFieldString,
		"reason":           toolArgFieldString,
		"state":            toolArgFieldString,
		"until":            toolArgFieldString,
		"expected_version": toolArgFieldNumber,
	},
	ToolControlDescendant: {
		"action":           toolArgFieldString,
		"cascade":          toolArgFieldString,
		"notification_id":  toolArgFieldString,
		"reason":           toolArgFieldString,
		"expected_version": toolArgFieldNumber,
		"extend_by_ms":     toolArgFieldNumber,
		"new_deadline":     toolArgFieldString,
		"extend_which":     toolArgFieldString,
	},
}

// validateBrokerToolArgKinds rejects an argument whose JSON kind does not match
// the kind the tool reads. It runs before dispatch, so the caller receives the
// mismatch instead of a silently defaulted call. Unknown keys stay advisory and
// are reported by annotateIgnoredBrokerToolArgs, because models legitimately add
// harmless extra keys that must not fail a call.
func validateBrokerToolArgKinds(toolName string, args map[string]interface{}) error {
	if len(args) == 0 {
		return nil
	}
	name := normalizeToolName(toolName)
	kinds, ok := brokerToolArgKinds[name]
	if !ok {
		return nil
	}
	for key, want := range kinds {
		value, exists := args[key]
		if !exists || value == nil {
			continue
		}
		if brokerToolArgMatchesKind(value, want) {
			continue
		}
		message := fmt.Sprintf("%s argument %q must be a %s, got %T (%v)",
			name, key, want, value, value)
		if hint := brokerArgKindHint(key); hint != "" {
			message += "; " + hint
		}
		return fmt.Errorf("%s", message)
	}
	return validateBrokerToolNestedArgKinds(name, args)
}

func brokerToolArgMatchesKind(value interface{}, want string) bool {
	switch want {
	case toolArgFieldString:
		_, ok := value.(string)
		return ok
	case toolArgFieldBool:
		_, ok := value.(bool)
		return ok
	case toolArgFieldNumber:
		return isToolJSONNumber(value)
	case toolArgFieldObject:
		_, ok := value.(map[string]interface{})
		return ok
	case toolArgFieldStringOrList:
		switch typed := value.(type) {
		case string:
			return true
		case []string:
			return true
		case []interface{}:
			for _, item := range typed {
				if _, ok := item.(string); !ok {
					return false
				}
			}
			return true
		default:
			return false
		}
	default:
		return true
	}
}

// startupAcceptanceFieldKinds are the nested startup_acceptance keys read with a
// bare string assertion. The numeric keys are covered by the strict readers at
// the read site; the string keys are validated here so a wrong kind cannot
// quietly launch a job whose acceptance probe never runs.
var startupAcceptanceFieldKinds = map[string]string{
	"probe":   toolArgFieldString,
	"address": toolArgFieldString,
	"url":     toolArgFieldString,
}

func validateBrokerToolNestedArgKinds(name string, args map[string]interface{}) error {
	if name != ToolJobStart {
		return nil
	}
	startup, ok := args["startup_acceptance"].(map[string]interface{})
	if !ok {
		return nil
	}
	for key, want := range startupAcceptanceFieldKinds {
		value, exists := startup[key]
		if !exists || value == nil {
			continue
		}
		if brokerToolArgMatchesKind(value, want) {
			continue
		}
		return fmt.Errorf("%s startup_acceptance argument %q must be a %s, got %T (%v); omit it to skip the startup probe",
			name, key, want, value, value)
	}
	return nil
}

// brokerArgKindHint names the safe direction for a rejected key, so the model
// retries with a usable value instead of dropping the argument entirely.
func brokerArgKindHint(key string) string {
	switch key {
	case "keep":
		return "pass true to keep the worktree after applying it, or omit it to remove the worktree"
	case "allow":
		return "pass true to approve or false to deny; a non-boolean value leaves the pending approval undecided"
	case "mark_read":
		return "pass true to mark the reported messages read, or omit it to keep them unread"
	case "include_closed", "include_resolved", "include_dependencies", "include_mailbox":
		return "pass true to include the extra rows in the result, or omit it to keep the compact default"
	case "notify_lead", "auto_replan":
		return "pass true to notify the lead or trigger the replan, or omit it to skip it"
	case "allow_existing", "auto_start":
		return "pass the boolean explicitly; omitting it uses the runtime default"
	case "required":
		return "pass false to allow an unanswered question, or omit it for the required default"
	case "startup_acceptance":
		return "pass a JSON object such as {\"probe\":\"process\"}, not a stringified object"
	case "patched_args":
		return "pass the replacement arguments as a JSON object, not a stringified object"
	case "metadata":
		return "pass the message metadata as a JSON object"
	case "ids", "session_ids":
		return "pass one session reference as a string, or a JSON array of strings"
	case "paths", "suggestions":
		return "pass a JSON array of strings, or a single string"
	case "id", "session_id", "target", "team_id", "agent_id", "task_id", "job_id", "request_id", "notification_id", "to_agent":
		return "handle references are strings as returned by the runtime; a non-string reference can never be resolved"
	default:
		return ""
	}
}
