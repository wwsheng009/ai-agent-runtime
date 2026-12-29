package contextmgr

import (
	"slices"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Both history-window checkpoints and explicit compaction use the same
// extraction rules. The caller owns the envelope, token counter and replay.
type RuleSummaryOptions struct {
	Fallback bool
	Handoff  bool
	// Fits tests a candidate in the actual replacement, not a rune estimate.
	Fits              func(string) bool
	window, continued bool
}

type section int

// Priority order also defines the wire order. Every entry is one line, so a
// subsequent compact can merge sections instead of nesting a truncated digest.
const (
	original section = iota
	requests
	constraints
	active
	pending
	blockers
	remaining
	decisions
	durable
	prior
	completed
	modified
	verification
	failures
	references
	progress
	knowledgeTrace
	toolRequests
	outcomes
)

var sections = [...]struct {
	title        string
	items, runes int
}{
	original:       {"Original objective:", 1, 480},
	requests:       {"Current goal / recent user requests:", 16, 2200},
	constraints:    {"Constraints and preferences:", 12, 1400},
	active:         {"Active tasks:", 6, 800},
	pending:        {"Pending tasks:", 12, 1200},
	blockers:       {"Blockers:", 6, 800},
	remaining:      {"Remaining work:", 12, 1400},
	decisions:      {"Key decisions:", 12, 2200},
	durable:        {"Durable session context:", 8, 2200},
	prior:          {"Prior compacted context:", 4, 2400},
	completed:      {"Completed work:", 12, 1400},
	modified:       {"Modified files:", 24, 1600},
	verification:   {"Verification results:", 12, 1400},
	failures:       {"Recent tool failures to account for:", 12, 1800},
	references:     {"Critical references:", 16, 1800},
	progress:       {"Assistant progress:", 20, 2200},
	knowledgeTrace: {"Knowledge injections (re-derived each turn; body not carried):", 2, 400},
	toolRequests:   {"Recent tool requests:", 12, 1400},
	outcomes:       {"Tool outcomes:", 32, 3600},
}

type ruleDigest struct {
	opts RuleSummaryOptions
	rows [len(sections)][]string
}

func (d *ruleDigest) add(key section, text string) {
	text = summarizeLine(text, min(480, sections[key].runes))
	if text == "" {
		return
	}
	if key == requests && !continuation(text) && len(d.rows[original]) == 0 {
		d.rows[original] = []string{text}
	}
	rows := d.rows[key]
	if i := slices.Index(rows, text); i >= 0 {
		rows = slices.Delete(rows, i, i+1)
	}
	spec := sections[key]
	d.rows[key] = appendWithinBudgetLatest(rows, text, spec.items, spec.runes)
}

func continuation(text string) bool {
	switch strings.ToLower(strings.Trim(text, " 。！.!")) {
	case "继续", "继续处理", "继续执行", "好的", "可以", "执行", "按建议执行", "continue", "go on", "ok", "yes", "proceed":
		return true
	}
	return false
}

// SummaryDialogueText removes host envelopes without throwing away adjacent
// real user text. Metadata alone also identifies transient, unwrapped prompts.
func SummaryDialogueText(m types.Message) string {
	for _, key := range []string{"system_reminder", "ephemeral_instruction", types.MetadataKeyTransientPrompt} {
		if m.Metadata.GetBool(key, false) {
			return ""
		}
	}
	text := strings.TrimSpace(m.Content)
	if text == "" && m.HasContentParts() {
		var parts []string
		for _, part := range m.ContentParts {
			if part.Type == types.ContentPartText {
				parts = append(parts, part.Text)
			}
		}
		text = strings.TrimSpace(strings.Join(parts, "\n"))
	}
	for strings.Contains(text, "<system-reminder") {
		before, rest, _ := strings.Cut(text, "<system-reminder")
		_, after, ok := strings.Cut(rest, "</system-reminder>")
		if !ok {
			break
		}
		text = strings.TrimSpace(before + " " + after)
	}
	if types.IsControlPlanePromptText(text) || isMailboxText(text) || strings.HasPrefix(text, "<system-reminder") {
		return ""
	}
	return text
}

func BuildRuleSummary(history []types.Message, opts RuleSummaryOptions) string {
	d := ruleDigest{opts: opts}
	latest := make(map[string]int)
	// Mid-turn checkpoints are at the end, pre-turn checkpoints at the
	// beginning. Import them before applying current state in either case.
	for i, m := range history {
		stage := strings.ToLower(strings.TrimSpace(m.Metadata.GetString("context_stage", "")))
		if types.IsCompactionMessage(m) {
			portable := m.Metadata.GetBool("portable_checkpoint", false)
			native := strings.EqualFold(strings.TrimSpace(m.Metadata.GetString("compact_mode", "")), "native")
			if portable || (!native && (!opts.Handoff || m.Role == "user")) {
				d.importSummary(m.Content)
			}
		} else if IsDurablePromptStage(stage) {
			latest[stage] = i
		}
	}
	calls := make(map[string]types.ToolCall)
	for i, m := range history {
		stage := strings.ToLower(strings.TrimSpace(m.Metadata.GetString("context_stage", "")))
		if types.IsCompactionMessage(m) {
			continue
		}
		if stage != "" {
			if !opts.Handoff {
				if index, ok := latest[stage]; ok && index == i && stage != "todo_state" {
					d.state(stage, m)
				} else if stage == knowledgeStage && opts.window {
					d.add(knowledgeTrace, knowledgeCompactionTrace(m.Metadata))
				}
			}
			continue
		}
		switch m.Role {
		case "user", "assistant", "developer":
			if !opts.Handoff || m.Role != "developer" {
				d.dialogue(m.Role, SummaryDialogueText(m))
			}
			if !opts.Handoff && m.Role == "assistant" {
				for _, call := range m.ToolCalls {
					calls[call.ID] = call
					d.recordCall(call)
				}
			}
		case "tool":
			if !opts.Handoff {
				d.recordResult(calls[m.ToolCallID], m)
			}
		}
	}
	// Reconcile after all dialogue (including retained older plans), regardless
	// of the placement of the durable snapshot in the replay.
	if !opts.Handoff {
		if snapshot := latestToolTodos(history); snapshot != nil {
			d.todos(snapshot)
		} else if index, ok := latest["todo_state"]; ok {
			d.state("todo_state", history[index])
		}
	}
	return d.render()
}

const windowFailureTitle = "Failures to account for:"

func sectionForTitle(title string) section {
	if title == windowFailureTitle {
		return failures
	}
	for i, spec := range sections {
		if title == spec.title {
			return section(i)
		}
	}
	return -1
}

func (d *ruleDigest) importSummary(text string) {
	body, _ := types.CutCompactionSummaryHeading(text)
	// The window manager's older checkpoints start directly with a heading.
	// An inline "Original objective: do X" is prose, not a section header.
	first, _, _ := strings.Cut(body, "\n")
	known := strings.HasPrefix(body, "Fallback summary generated locally") || strings.HasPrefix(body, "Local text summary generated") || sectionForTitle(strings.TrimSpace(first)) >= 0
	if !known {
		// An unstructured provider checkpoint is not a local digest. Preserve
		// its readable body as a single bounded reference, never its envelope.
		if !strings.HasPrefix(body, "Fallback reason:") && !types.IsLegacyCompactionSummaryText(body) {
			d.add(prior, SummaryDialogueText(types.Message{Content: body}))
		}
		return
	}
	key := section(-1)
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		item, bullet := strings.CutPrefix(line, "- ")
		if !bullet {
			key = sectionForTitle(line)
			continue
		}
		if key < 0 || key == outcomes || key == toolRequests || key == knowledgeTrace ||
			strings.Contains(item, types.CompactionSummaryHeading) || strings.Contains(item, types.CompactionSummaryContinuedHeading) ||
			types.IsLegacyCompactionSummaryText(item) || strings.Contains(item, "Fallback reason:") {
			continue
		}
		// In old local checkpoints only these sections came from dialogue.
		// Never copy diagnostic, tool or durable state into a handoff.
		if d.opts.Handoff && key != original && key != requests && key != decisions && key != progress {
			continue
		}
		if key == failures && !strings.HasPrefix(item, "FAIL ") {
			continue
		}
		if key == remaining {
			// Old summaries treated their own section titles and checked-off
			// todo lists as open work. Never re-import those as next steps.
			hint := strings.TrimLeft(item, "-* ")
			lower := strings.ToLower(hint)
			if sectionForTitle(hint) >= 0 || strings.HasPrefix(lower, "todos:") || strings.HasPrefix(lower, "current todos:") ||
				strings.HasPrefix(lower, "[x]") || strings.HasPrefix(lower, "已完成") || strings.HasPrefix(lower, "已取消") {
				continue
			}
		}
		if key == original && len(d.rows[original]) > 0 {
			continue
		}
		d.add(key, SummaryDialogueText(types.Message{Content: item}))
	}
}

func (d *ruleDigest) render() string {
	// Keep the objective once even after its occurrence ages out of requests.
	if len(d.rows[original]) > 0 {
		d.rows[requests] = slices.DeleteFunc(d.rows[requests], func(s string) bool { return s == d.rows[original][0] })
	}
	var lines []string
	lines = append(lines, compactionHeading(d.opts.continued))
	switch {
	case d.opts.Fallback:
		lines = append(lines, "Fallback summary generated locally because provider compact summary was unavailable.")
	case !d.opts.window:
		lines = append(lines, "Local text summary generated from the available conversation.")
	}
	prefix := strings.Join(lines, "\n")
	// Keep one recent entry per high-priority section before spending space
	// on additional rows. Bound the number of calls to the real token counter.
	tiers := [...]struct {
		last        section
		rows, width int
	}{
		{outcomes, 32, 480}, {knowledgeTrace, 6, 320},
		{references, 3, 220}, {references, 2, 150},
		{prior, 1, 100}, {prior, 1, 56}, {prior, 1, 24},
	}
	for _, tier := range tiers {
		var b strings.Builder
		b.WriteString(prefix)
		for i, spec := range sections {
			key := section(i)
			rows := d.rows[key]
			if len(rows) == 0 || key > tier.last {
				continue
			}
			if d.opts.window {
				rows = appendWithinBudgetLatest(rows[:len(rows)-1], rows[len(rows)-1], max(1, spec.items*2/3), spec.runes*2/3)
			}
			rows = rows[max(0, len(rows)-tier.rows):]
			title := spec.title
			if d.opts.window && key == failures {
				title = windowFailureTitle
			}
			b.WriteString("\n" + title)
			for _, row := range rows {
				b.WriteString("\n- " + summarizeLine(row, tier.width))
			}
		}
		if b.Len() == len(prefix) {
			return ""
		}
		if d.opts.Fits == nil || d.opts.Fits(b.String()) {
			return b.String()
		}
	}
	return ""
}
