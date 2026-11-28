package toolbroker

import (
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
)

const cacheSafeSummaryMetadataKey = "cache_safe_summary"

func attachCacheSafeSummary(meta map[string]interface{}, summary string) map[string]interface{} {
	if meta == nil {
		meta = map[string]interface{}{}
	}
	meta[toolresult.MetadataKey] = toolresult.KindStructured
	summary = strings.TrimSpace(summary)
	if summary != "" {
		meta[cacheSafeSummaryMetadataKey] = summary
	}
	return meta
}

func spawnTeamCacheSafeSummary(result SpawnTeamResult) string {
	action := "Created"
	if !result.CreatedTeam {
		action = "Reused"
	}
	teamID := firstNonEmptyString(strings.TrimSpace(result.TeamID), "team")
	runID := firstNonEmptyString(strings.TrimSpace(result.RunID), teamID)
	parts := []string{
		fmt.Sprintf(
			"%s Team %s (compatibility Run ID %s, mode=%s) with %d teammates and %d tasks.",
			action, teamID, runID, firstNonEmptyString(strings.TrimSpace(result.CompatibilityMode), "unknown"),
			result.TeammateCount, result.TaskCount,
		),
	}
	if result.StartResult.Requested {
		switch strings.TrimSpace(result.StartResult.Status) {
		case "lifecycle_sync_requested":
			parts = append(parts, "The host Team lifecycle sync was requested; worker readiness/execution has not been verified.")
		case "blocked_no_executor":
			parts = append(parts, "Background execution was requested but BLOCKED: the execution side is unavailable, so these tasks cannot be dispatched and will stay ready until a durable team/agentControl store is configured.")
		case "unavailable":
			parts = append(parts, "Background execution was requested but no Team lifecycle host was available.")
		default:
			parts = append(parts, "Background execution was requested but not triggered.")
		}
	} else {
		parts = append(parts, "Background execution was not requested.")
	}
	if next := strings.TrimSpace(result.StartResult.NextAction); next != "" {
		parts = append(parts, "Next action: "+truncateCacheSafeSummary(next, 320)+".")
	}
	if result.Preflight.Status != "" {
		parts = append(parts, fmt.Sprintf(
			"Preflight status=%s (capability=%s).",
			result.Preflight.Status, firstNonEmptyString(strings.TrimSpace(result.Preflight.Capability), "unknown"),
		))
		if reason := truncateCacheSafeSummary(result.Preflight.Reason, 220); reason != "" {
			parts = append(parts, "Preflight note: "+reason)
		}
	}
	if len(result.Capabilities) > 0 {
		eventCursor := firstNonEmptyString(result.Capabilities["team_event_cursor"], "unknown")
		parts = append(parts, fmt.Sprintf(
			"Independent product Run=%s; Run history=%s; Team event cursor=%s.",
			firstNonEmptyString(result.Capabilities["product_run_resource"], "unknown"),
			firstNonEmptyString(result.Capabilities["independent_run_history"], "unknown"),
			eventCursor,
		))
		if eventCursor == "supported" {
			parts = append(parts, fmt.Sprintf("Continue observing with team_wait(team_id=%s, after_seq=%d).", teamID, result.EventSeq))
		} else {
			parts = append(parts, fmt.Sprintf("Team event cursor is unavailable; restart observation with team_wait(team_id=%s).", teamID))
		}
	} else {
		parts = append(parts, fmt.Sprintf("Team event cursor is unavailable; restart observation with team_wait(team_id=%s).", teamID))
	}
	return strings.Join(parts, " ")
}

func waitTeamCacheSafeSummary(result WaitTeamResult) string {
	lines := []string{
		fmt.Sprintf("Team %s status=%s.", firstNonEmptyString(strings.TrimSpace(result.TeamID), "team"), firstNonEmptyString(strings.TrimSpace(result.Status), "unknown")),
	}
	if result.Terminal {
		lines = append(lines, "Team is terminal.")
	} else if result.TimedOut {
		lines = append(lines, "Wait timed out before terminal state; team execution continues.")
	} else {
		lines = append(lines, "Team is still running.")
	}
	if result.Terminal {
		summaryState := strings.TrimSpace(result.SummaryState)
		if summaryState == "" {
			summaryState = "unknown"
		}
		lines = append(lines, "Summary state: "+summaryState+".")
	}
	// Team-task ledger echo (plan §C3-4 统一返回契约 / AC-P2-4g): the compact
	// summary must carry the same pending/terminal view the structured payload
	// returns, so a cached or compacted result cannot hide pending tasks.
	if len(result.Obligations) > 0 {
		// 口径统一（P0-3）：这里必须与 /api/runtime/health 的 team_tasks 分档同源，
		// 否则同一批任务在 team_wait 里显示「2 pending」、在 health 里显示
		// 「ready=2, pending=0」，读起来像两件事。先给出 ready/running 真值，
		// 再补总量口径；ready 不等于「正在运行」。
		if states := teamTaskStateBreakdown(result.Obligations); states != "" {
			lines = append(lines, "Task states: "+states+".")
		}
		lines = append(lines, fmt.Sprintf(
			"Task ledger: %d rows, %d pending, %d terminal.",
			len(result.Obligations), result.PendingCount, result.TerminalCount,
		))
		if delta := result.TerminalDelta; len(delta) > 0 {
			shown := delta
			if len(shown) > 8 {
				shown = shown[:8]
			}
			line := "Finished during wait: " + strings.Join(shown, ", ")
			if remaining := len(delta) - len(shown); remaining > 0 {
				line += fmt.Sprintf(" (+%d more)", remaining)
			}
			lines = append(lines, line+".")
		}
	}
	if nextAction := strings.TrimSpace(result.NextAction); nextAction != "" {
		lines = append(lines, "Next action: "+nextAction+".")
	}
	if result.SummaryState == "ready" && result.SummaryReady {
		lines = append(lines, "Final summary is ready.")
		if summary := truncateCacheSafeSummary(result.Summary, 420); summary != "" {
			lines = append(lines, "Final summary: "+summary)
		}
	}
	if result.EventCount > 0 {
		lines = append(lines, fmt.Sprintf(
			"Returned %d lifecycle events. Continue with next_cursor=%d; latest_seq=%d is only the durable high-water mark.",
			result.EventCount, result.NextCursor, result.LatestSeq,
		))
	}
	return strings.Join(lines, "\n")
}

// teamTaskStateBreakdown renders the team-task ledger in the same buckets
// /api/runtime/health exposes (ready / running / pending / blocked / done /
// failed / cancelled). Only non-zero buckets are printed, so a ready-only team
// reads as "ready=2" instead of being summarised as "running".
//
// It returns "" when no obligation carries a recognisable state, so callers do
// not print an empty "Task states: ." line.
func teamTaskStateBreakdown(obligations []AgentWaitObligation) string {
	order := []string{"ready", "running", "pending", "blocked", "done", "failed", "cancelled"}
	counts := make(map[string]int, len(order))
	recognised := 0
	for _, obligation := range obligations {
		state := strings.ToLower(strings.TrimSpace(obligation.State))
		if state == "" {
			continue
		}
		counts[state]++
		recognised++
	}
	if recognised == 0 {
		return ""
	}
	parts := make([]string, 0, len(order))
	for _, state := range order {
		if counts[state] > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", state, counts[state]))
		}
	}
	return strings.Join(parts, ", ")
}

func sendTeamMessageCacheSafeSummary(result SendTeamMessageResult) string {
	parts := []string{
		fmt.Sprintf("Sent %s team message from %s to %s.", firstNonEmptyString(strings.TrimSpace(result.Kind), "info"), firstNonEmptyString(strings.TrimSpace(result.FromAgent), "current_agent"), firstNonEmptyString(strings.TrimSpace(result.ToAgent), "*")),
	}
	if strings.TrimSpace(result.TaskID) != "" {
		parts = append(parts, "Linked to the current task.")
	}
	return strings.Join(parts, " ")
}

func readMailboxDigestCacheSafeSummary(result ReadMailboxDigestResult) string {
	header := fmt.Sprintf("Mailbox digest for %s with %d messages.", firstNonEmptyString(strings.TrimSpace(result.AgentID), "current_agent"), result.MessageCount)
	if result.MarkedRead {
		header += " Messages marked read."
	} else {
		header += " Messages left unread."
	}
	digest := truncateCacheSafeSummary(result.Digest, 400)
	if digest == "" {
		return header
	}
	return header + "\nDigest: " + digest
}

func readTaskSpecCacheSafeSummary(result ReadTaskSpecResult) string {
	lines := make([]string, 0, 5)
	if title := truncateCacheSafeSummary(result.Title, 160); title != "" {
		lines = append(lines, "Task: "+title)
	} else {
		lines = append(lines, "Task specification loaded.")
	}
	if status := strings.TrimSpace(result.Status); status != "" {
		lines = append(lines, "Status: "+status)
	}
	if goal := truncateCacheSafeSummary(result.Goal, 220); goal != "" {
		lines = append(lines, "Goal: "+goal)
	}
	if summary := truncateCacheSafeSummary(result.Summary, 220); summary != "" {
		lines = append(lines, "Summary: "+summary)
	}
	if assignee := strings.TrimSpace(result.Assignee); assignee != "" {
		lines = append(lines, "Assignee: "+assignee)
	}
	return strings.Join(lines, "\n")
}

func readTaskContextCacheSafeSummary(result ReadTaskContextResult) string {
	lines := make([]string, 0, 6)
	specSummary := readTaskSpecCacheSafeSummary(result.Spec)
	if specSummary != "" {
		lines = append(lines, specSummary)
	}
	if teamContext := truncateCacheSafeSummary(result.TeamContext, 260); teamContext != "" {
		lines = append(lines, "Team context: "+teamContext)
	}
	if mailbox := truncateCacheSafeSummary(result.MailboxDigest, 220); mailbox != "" {
		lines = append(lines, "Mailbox: "+mailbox)
	}
	if len(result.Dependencies) > 0 || len(result.Dependents) > 0 {
		lines = append(lines, fmt.Sprintf("Dependencies: %d. Dependents: %d.", len(result.Dependencies), len(result.Dependents)))
	}
	if result.MessageCount > 0 {
		if result.MarkedRead {
			lines = append(lines, fmt.Sprintf("Included %d mailbox messages and marked them read.", result.MessageCount))
		} else {
			lines = append(lines, fmt.Sprintf("Included %d mailbox messages without marking them read.", result.MessageCount))
		}
	}
	return strings.Join(lines, "\n")
}

func reportTaskOutcomeCacheSafeSummary(result ReportTaskOutcomeResult) string {
	lines := make([]string, 0, 6)
	status := firstNonEmptyString(strings.TrimSpace(result.Outcome), strings.TrimSpace(result.Status))
	if status != "" {
		lines = append(lines, "Task outcome: "+status)
	} else {
		lines = append(lines, "Task outcome recorded.")
	}
	if summary := truncateCacheSafeSummary(result.Summary, 220); summary != "" {
		lines = append(lines, "Summary: "+summary)
	}
	if blocker := truncateCacheSafeSummary(result.Blocker, 180); blocker != "" {
		lines = append(lines, "Blocker: "+blocker)
	}
	if handoff := strings.TrimSpace(result.HandoffTo); handoff != "" {
		lines = append(lines, "Handoff to: "+handoff)
	}
	if result.Replanned {
		lines = append(lines, fmt.Sprintf("Replanned %d follow-up tasks.", len(result.PlannedTaskIDs)))
	}
	if replanError := truncateCacheSafeSummary(result.ReplanError, 180); replanError != "" {
		lines = append(lines, "Replan error: "+replanError)
	}
	return strings.Join(lines, "\n")
}

func agentStatusCacheSafeSummary(result *AgentStatusResult) string {
	if result == nil {
		return ""
	}
	lines := make([]string, 0, 5)
	sessionRef := firstNonEmptyString(strings.TrimSpace(result.SessionID), strings.TrimSpace(result.ID), "child_agent")
	status := firstNonEmptyString(strings.TrimSpace(result.Status), "unknown")
	lines = append(lines, fmt.Sprintf("Child agent %s status: %s.", sessionRef, status))
	if strings.TrimSpace(result.AgentType) != "" {
		lines = append(lines, "Agent type: "+strings.TrimSpace(result.AgentType))
	}
	stateNotes := make([]string, 0, 4)
	if result.Created {
		stateNotes = append(stateNotes, "created")
	}
	if result.Queued {
		stateNotes = append(stateNotes, "queued")
	}
	if result.PendingApproval {
		stateNotes = append(stateNotes, "waiting approval")
	}
	if result.PendingQuestion {
		stateNotes = append(stateNotes, "waiting question answer")
	}
	if result.TimedOut {
		stateNotes = append(stateNotes, "timed out")
	}
	if len(stateNotes) > 0 {
		lines = append(lines, "Flags: "+strings.Join(stateNotes, ", "))
	}
	if result.MessageCount > 0 {
		lines = append(lines, fmt.Sprintf("Messages: %d.", result.MessageCount))
	}
	outputPreview := truncateCacheSafeSummary(result.Output, 200)
	if outputPreview != "" {
		lines = append(lines, "Output: "+outputPreview)
	}
	if preview := truncateCacheSafeSummary(result.LastMessagePreview, 180); preview != "" && outputPreview == "" {
		lines = append(lines, "Last message: "+preview)
	}
	if errText := truncateCacheSafeSummary(result.Error, 180); errText != "" {
		lines = append(lines, "Error: "+errText)
	}
	// G7：与 agent 侧 renderSubagentResults 同格式的一行路由回执，让
	// subagent_spawn 的决策者也能直接看到实际档位/模型/告警数。
	if line := agentRouteReceiptLine(result); line != "" {
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// agentRouteReceiptLine 渲染 subagent_spawn 的单行路由回执。未路由时返回空串
// （未启用路由是常态，不制造噪音），格式与 agent 包的
// renderSubagentRouteReceipts 保持一致：
//
//	route: <id> · <difficulty>(<source>) · provider/model · effort=… · warnings=N
func agentRouteReceiptLine(result *AgentStatusResult) string {
	if result == nil {
		return ""
	}
	difficulty := strings.TrimSpace(result.Difficulty)
	provider := strings.TrimSpace(result.Provider)
	model := strings.TrimSpace(result.Model)
	if difficulty == "" && provider == "" && model == "" {
		return ""
	}
	label := firstNonEmptyString(strings.TrimSpace(result.SessionID), strings.TrimSpace(result.ID), "child_agent")
	if difficulty == "" {
		difficulty = "unrouted"
	} else if source := strings.TrimSpace(result.RouteSource); source != "" {
		difficulty += "(" + source + ")"
	}
	target := "unrouted"
	if provider != "" || model != "" {
		target = strings.Trim(provider+"/"+model, "/")
	}
	parts := []string{"route: " + label, difficulty, target}
	if effort := strings.TrimSpace(result.ReasoningEffort); effort != "" {
		parts = append(parts, "effort="+effort)
	}
	if count := len(result.RouteWarnings); count > 0 {
		parts = append(parts, fmt.Sprintf("warnings=%d", count))
	}
	return strings.Join(parts, " · ")
}

func agentApprovalCacheSafeSummary(result *AgentApprovalResult) string {
	if result == nil {
		return ""
	}
	sessionRef := firstNonEmptyString(strings.TrimSpace(result.SessionID), "child_agent")
	decision := "denied"
	if result.Allowed {
		decision = "approved"
	}
	notApplied := ApprovalResolutionNotApplied(result.Resolution)
	if notApplied {
		decision = "not applied"
	}
	lines := []string{fmt.Sprintf("Child agent %s approval %s.", sessionRef, decision)}
	if notApplied {
		lines = append(lines, "The child run had already terminated; the decision was recorded but no work was resumed.")
	}
	if requestID := strings.TrimSpace(result.RequestID); requestID != "" {
		lines = append(lines, "Request: "+requestID)
	}
	if result.Status != nil {
		if status := strings.TrimSpace(result.Status.Status); status != "" {
			lines = append(lines, "Status: "+status)
		}
	}
	return strings.Join(lines, "\n")
}

func agentWaitCacheSafeSummary(result *AgentWaitResult) string {
	if result == nil {
		return ""
	}
	lines := []string{
		fmt.Sprintf("Waited on child agents. Ready: %d. Pending: %d.", result.ReadyCount, result.PendingCount),
	}
	if result.TimedOut {
		lines = append(lines, "Wait timed out before a ready agent was found.")
	}
	if len(result.ReadyIDs) > 0 {
		lines = append(lines, "Ready ids: "+strings.Join(result.ReadyIDs, ", ")+".")
	}
	if len(result.PendingIDs) > 0 {
		lines = append(lines, "Pending ids: "+strings.Join(result.PendingIDs, ", ")+".")
	}
	if result.WaitedMs > 0 {
		lines = append(lines, fmt.Sprintf("Waited: %d ms.", result.WaitedMs))
	}
	if nextAction := strings.TrimSpace(result.NextAction); nextAction != "" {
		lines = append(lines, "Next action: "+nextAction+".")
	}
	if result.Event != nil {
		lines[0] = fmt.Sprintf("Waited on parent mailbox. Events: %d.", len(result.Events))
		lines = append(lines, fmt.Sprintf("Event: %s", result.Event.Type))
		if result.LatestSeq > 0 {
			lines = append(lines, fmt.Sprintf("Latest seq: %d.", result.LatestSeq))
		}
		if result.Event.SessionID != "" {
			lines = append(lines, "Session: "+result.Event.SessionID)
		}
		if body, ok := result.Event.Payload["body"].(string); ok {
			if preview := truncateCacheSafeSummary(body, 180); preview != "" {
				lines = append(lines, "Message: "+preview)
			}
		}
	}
	if result.Agent != nil {
		lines = append(lines, agentStatusCacheSafeSummary(result.Agent))
	}
	return strings.Join(lines, "\n")
}

func agentListCacheSafeSummary(result *AgentListResult) string {
	if result == nil {
		return ""
	}
	lines := []string{
		fmt.Sprintf("Listed %d child agent(s).", result.Count),
	}
	for _, agent := range result.Agents {
		if len(lines) >= 7 {
			lines = append(lines, "Additional agents omitted from summary.")
			break
		}
		sessionRef := firstNonEmptyString(strings.TrimSpace(agent.SessionID), strings.TrimSpace(agent.ID), "child_agent")
		status := firstNonEmptyString(strings.TrimSpace(agent.Status), "unknown")
		if path := strings.TrimSpace(agent.Path); path != "" {
			lines = append(lines, fmt.Sprintf("- %s %s status=%s", path, sessionRef, status))
			continue
		}
		lines = append(lines, fmt.Sprintf("- %s status=%s", sessionRef, status))
	}
	return strings.Join(lines, "\n")
}

func agentMessageCacheSafeSummary(result *AgentMessageResult) string {
	if result == nil {
		return ""
	}
	sessionRef := firstNonEmptyString(strings.TrimSpace(result.TargetSessionID), "child_agent")
	action := "Delivered message"
	if result.Triggered {
		action = "Triggered follow-up task"
	}
	lines := []string{fmt.Sprintf("%s for %s.", action, sessionRef)}
	if result.Status != nil {
		lines = append(lines, agentStatusCacheSafeSummary(result.Status))
	}
	return strings.Join(lines, "\n")
}

func agentWorktreeCacheSafeSummary(result *AgentWorktreeResult) string {
	if result == nil {
		return ""
	}
	sessionRef := firstNonEmptyString(strings.TrimSpace(result.SessionID), strings.TrimSpace(result.ID), "child_agent")
	action := firstNonEmptyString(strings.TrimSpace(result.Action), "worktree")
	lines := []string{fmt.Sprintf("Child agent %s worktree %s.", sessionRef, action)}
	flags := make([]string, 0, 4)
	if result.Applied {
		flags = append(flags, "applied")
	}
	if result.Discarded {
		flags = append(flags, "discarded")
	}
	if result.Removed {
		flags = append(flags, "removed")
	}
	if result.Kept {
		flags = append(flags, "kept")
	}
	if len(flags) > 0 {
		lines = append(lines, "Flags: "+strings.Join(flags, ", "))
	}
	if path := strings.TrimSpace(result.WorktreePath); path != "" {
		lines = append(lines, "Worktree path: "+path)
	}
	if branch := strings.TrimSpace(result.WorktreeBranch); branch != "" {
		lines = append(lines, "Branch: "+branch)
	}
	if len(result.Paths) > 0 {
		lines = append(lines, fmt.Sprintf("Paths: %d selected.", len(result.Paths)))
	}
	if diff := truncateCacheSafeSummary(result.DiffStat, 180); diff != "" {
		lines = append(lines, "Diff: "+diff)
	}
	if result.Status != nil {
		lines = append(lines, agentStatusCacheSafeSummary(result.Status))
	}
	return strings.Join(lines, "\n")
}

func agentEventsCacheSafeSummary(result *AgentEventsResult) string {
	if result == nil {
		return ""
	}
	subject := "child agent"
	for _, event := range result.Events {
		if isCollaborationEventType(event.Type) {
			subject = "parent mailbox"
			break
		}
	}
	lines := []string{
		fmt.Sprintf("Read %d events from %s %s.", result.Count, subject, firstNonEmptyString(strings.TrimSpace(result.SessionID), "session")),
	}
	if result.TimedOut {
		lines = append(lines, "Read timed out while waiting for new events.")
	}
	if result.Unchanged {
		lines = append(lines, fmt.Sprintf("Unchanged window: identical read #%d with the same after_seq returned no new events.", result.RepeatCount))
	}
	if nextAction := strings.TrimSpace(result.NextAction); nextAction != "" {
		lines = append(lines, "Next action: "+nextAction+".")
	}
	if len(result.Events) > 0 {
		types := make([]string, 0, len(result.Events))
		seen := make(map[string]struct{}, len(result.Events))
		for _, event := range result.Events {
			eventType := strings.TrimSpace(event.Type)
			if eventType == "" {
				continue
			}
			if _, ok := seen[eventType]; ok {
				continue
			}
			seen[eventType] = struct{}{}
			types = append(types, eventType)
			if len(types) == 4 {
				break
			}
		}
		if len(types) > 0 {
			lines = append(lines, "Event types: "+strings.Join(types, ", "))
		}
	}
	return strings.Join(lines, "\n")
}

func isCollaborationEventType(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "mailbox_received", "subagent.completed", "team.completed", "team.summary":
		return true
	default:
		return false
	}
}

func truncateCacheSafeSummary(text string, maxLen int) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if text == "" || maxLen <= 0 {
		return text
	}
	if len(text) <= maxLen {
		return text
	}
	if maxLen <= 3 {
		return text[:maxLen]
	}
	return text[:maxLen-3] + "..."
}
