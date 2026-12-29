package shelljob

import (
	"context"
	"fmt"
	"unicode/utf8"

	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	toolcoreoutput "github.com/wwsheng009/ai-agent-runtime/internal/toolcore/output"
)

// Window is a view of one job snapshot. NextOffset acknowledges only the
// contiguous head, never the sampled tail or any presentation text.
type Window struct {
	Body, Action string
	NextOffset   int64
	HeadBytes    int
	TailBytes    int
}

// OutputWindow is used when the caller cannot display the entire snapshot.
// reader identifies the actual backing job or a successfully stored capture.
func (e Execution) OutputWindow(ctx context.Context, runtime Runtime, budget int, reader string) Window {
	base, total := e.OutputBaseOffset, e.TotalOutputBytes
	evicted := ""
	if base > 0 {
		evicted = fmt.Sprintf(" first %d bytes evicted;", base)
	}
	action := func(offset int64) string {
		return fmt.Sprintf("%s offset=%d", reader, offset)
	}
	notice := func(next, tailStart int64) string {
		return fmt.Sprintf("\n[output window: %d bytes;%s omitted [%d,%d); read with %s; follow next_offset]\n",
			total, evicted, next, tailStart, action(next))
	}
	// Reserve the longest possible notice before seeking, so a later render
	// never has to fold the cursor away or charge the verdict a second time.
	reserve := len(notice(total, total))
	if reserve+16 > budget {
		notice = func(next, _ int64) string { return "\n[" + action(next) + "]\n" }
		reserve = len(notice(total, total))
	}
	size := max(0, min(len(e.Output), budget-reserve))
	head := toolcoreoutput.TrimToBytes(e.Output, size/2)
	next := base + int64(len(head))
	if base > 0 {
		head = skipPartialRune(head)
	}

	tail := ""
	if n := size - size/2; n > 0 {
		if e.NextOffset == total {
			tail = e.Output[len(e.Output)-n:]
		} else if page, err := runtime.ReadShell(ctx, e.JobID, total-int64(n), n); err == nil && page.NextOffset == total && len(page.Output) <= n {
			tail = page.Output
		}
		tail = skipPartialRune(tail)
	}
	tailStart := total - int64(len(tail))
	if e.TimedOut {
		page := background.TaskOutputResult{Status: e.Status, Output: tail, NextOffset: total, TotalOutputBytes: total}
		page.CompleteOutput(0)
		tail = page.Output
	}
	return Window{
		Body:   toolcoreoutput.TrimToBytes(head+notice(next, tailStart)+tail, budget),
		Action: action(next), NextOffset: next, HeadBytes: len(head), TailBytes: len(tail),
	}
}

func skipPartialRune(text string) string {
	for len(text) > 0 && !utf8.RuneStart(text[0]) {
		text = text[1:]
	}
	return text
}

// ApplyJobWindow publishes exactly the cursor advertised in the body.
func (e Execution) ApplyJobWindow(w Window, meta map[string]any) {
	meta[toolcoreoutput.KeyTruncated] = true
	meta[toolcoreoutput.KeyIsTruncated] = true
	meta["total_output_bytes"] = e.TotalOutputBytes
	meta["output_base_offset"] = e.OutputBaseOffset
	meta["retained_output_bytes"] = w.HeadBytes + w.TailBytes
	meta["omitted_output_bytes"] = e.TotalOutputBytes - int64(w.HeadBytes+w.TailBytes)
	meta["job_output_offset"] = w.NextOffset
	meta["next_offset"] = w.NextOffset
	meta[toolcoreoutput.KeyNextAction] = w.Action
	if e.PartialOutput() {
		delete(meta, "total_output_lines")
	}
}
