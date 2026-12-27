package contextmgr

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func (d *ruleDigest) dialogue(role, text string) {
	if text == "" {
		return
	}
	if role == "user" {
		d.add(requests, text)
	} else if role == "assistant" {
		lower := strings.ToLower(text)
		switch {
		case looksLikeDecision(lower), strings.Contains(lower, "decided"), strings.Contains(lower, "root cause"), strings.Contains(text, "结论"), strings.Contains(text, "决定"), strings.Contains(text, "确定采用"):
			d.add(decisions, text)
		default:
			d.add(progress, text)
		}
	}
	for _, item := range extractConstraintHints(text) {
		d.add(constraints, item)
	}
	for _, item := range extractRemainingHints(text) {
		d.add(remaining, item)
	}
	for _, item := range extractReferenceHints(text) {
		d.add(references, item)
	}
	for _, line := range splitPromptLines(text) {
		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "blocked:"), strings.HasPrefix(lower, "blocker:"), strings.HasPrefix(line, "阻塞："), strings.HasPrefix(line, "等待用户确认"):
			d.add(blockers, line)
		case strings.HasPrefix(lower, "completed:"), strings.HasPrefix(lower, "done:"), strings.HasPrefix(line, "已完成："), strings.HasPrefix(lower, "- [x]"):
			d.add(completed, line)
			d.resolveTask(line)
		}
	}
}

type ruleTodo struct {
	Content string `json:"content"`
	Status  string `json:"status"`
}

// Live tools supply []TodoItem; restored transcripts use []any. Preserve an
// explicit empty list, which clears a previous snapshot.
func structuredTodos(md types.Metadata) ([]ruleTodo, bool) {
	raw, ok := md["todos"]
	if !ok {
		return nil, false
	}
	data, err := json.Marshal(raw)
	var rows []ruleTodo
	if err != nil || json.Unmarshal(data, &rows) != nil || rows == nil {
		return nil, false
	}
	for _, row := range rows {
		if strings.TrimSpace(row.Content) == "" {
			return nil, false
		}
		switch row.Status {
		case "pending", "in_progress", "blocked", "completed", "cancelled", "canceled":
		default:
			return nil, false
		}
	}
	return rows, true
}

func latestToolTodos(history []types.Message) []ruleTodo {
	for i := len(history) - 1; i >= 0; i-- {
		m := history[i]
		if m.Role != "tool" || m.Metadata.GetString("context_stage", "") != "" {
			continue
		}
		md := toolResultMetadata(m.Metadata)
		if rows, ok := structuredTodos(md); ok {
			if status, _ := executionStatus("todos", md, ""); status == "" || status == "PASS" {
				return rows
			}
		}
	}
	return nil
}

// WithoutSupersededTodoState keeps replay consistent with the summary. An
// older projection must not resurrect pending tasks after the tool row ages out.
func WithoutSupersededTodoState(history []types.Message) []types.Message {
	isTodo := func(m types.Message) bool {
		return strings.EqualFold(strings.TrimSpace(m.Metadata.GetString("context_stage", "")), "todo_state")
	}
	if !slices.ContainsFunc(history, isTodo) || latestToolTodos(history) == nil {
		return history
	}
	return slices.DeleteFunc(slices.Clone(history), isTodo)
}

func (d *ruleDigest) state(stage string, m types.Message) {
	label := durablePromptStageLabel(stage) + ": "
	d.rows[durable] = slices.DeleteFunc(d.rows[durable], func(v string) bool { return strings.HasPrefix(v, label) })
	if stage == "todo_state" {
		if rows, ok := structuredTodos(m.Metadata); ok {
			d.todos(rows)
			return
		}
		var rows []ruleTodo
		for _, line := range splitPromptLines(m.Content) {
			mark, body, ok := strings.Cut(line, "]")
			if !ok {
				continue
			}
			_, status, ok := strings.Cut(mark, "[")
			if !ok {
				continue
			}
			switch strings.ToLower(status) {
			case "x", "已完成", "completed":
				status = "completed"
			case " ", "待处理", "pending":
				status = "pending"
			case "进行中", "in_progress":
				status = "in_progress"
			case "已取消", "取消", "cancelled", "canceled":
				status = "cancelled"
			case "阻塞", "blocked":
				status = "blocked"
			default:
				continue
			}
			rows = append(rows, ruleTodo{strings.TrimSpace(body), status})
		}
		if len(rows) > 0 {
			d.todos(rows)
			return
		}
	}
	if body := strings.TrimSpace(m.Content); body != "" {
		d.add(durable, label+body)
		for _, item := range extractConstraintHints(body) {
			d.add(constraints, item)
		}
		for _, item := range extractRemainingHints(body) {
			d.add(remaining, item)
		}
	}
}

func (d *ruleDigest) todos(rows []ruleTodo) {
	d.rows[active], d.rows[pending] = nil, nil
	d.rows[durable] = slices.DeleteFunc(d.rows[durable], func(s string) bool { return strings.HasPrefix(s, "todos: ") })
	for _, key := range []section{completed, blockers} {
		d.rows[key] = slices.DeleteFunc(d.rows[key], func(s string) bool { return strings.HasPrefix(s, "[task] ") })
	}
	for _, row := range rows {
		text := strings.TrimSpace(row.Content)
		if text == "" {
			continue
		}
		d.resolveTask(text)
		switch row.Status {
		case "pending":
			d.add(pending, text)
		case "in_progress":
			d.add(active, text)
		case "blocked":
			d.add(blockers, "[task] "+text)
		case "completed":
			d.add(completed, "[task] "+text)
		}
	}
}

func taskText(text string) string {
	text = strings.Trim(strings.ToLower(text), " -*。.!！")
	for _, prefix := range []string{"[ ]", "[x]", "todo", "next step", "done", "completed", "下一步", "已完成", "待办"} {
		if strings.HasPrefix(text, prefix) {
			return strings.Trim(strings.TrimPrefix(text, prefix), " :：")
		}
	}
	return text
}

func (d *ruleDigest) resolveTask(text string) {
	key := taskText(text)
	for _, s := range []section{remaining, pending, active} {
		d.rows[s] = slices.DeleteFunc(d.rows[s], func(item string) bool { return taskText(item) == key })
	}
	// A one-line plan may have been classified both as progress and as
	// remaining work. Keep unrelated progress, not the duplicate instruction.
	d.rows[progress] = slices.DeleteFunc(d.rows[progress], func(item string) bool {
		return taskText(item) == key && len(extractRemainingHints(item)) > 0
	})
}
