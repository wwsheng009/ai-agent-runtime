package background

import (
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

// MarshalJSON keeps zero-duration waits explicit on job_output receipts without
// adding wait fields to plain REST and remote reads. FitOutputPage measures the
// same representation that the model receives.
func (p TaskOutputResult) MarshalJSON() ([]byte, error) {
	type page TaskOutputResult
	if p.WaitCondition == "" {
		return json.Marshal(page(p))
	}
	return json.Marshal(struct {
		page
		WaitedMs int64 `json:"waited_ms"`
	}{page(p), p.WaitedMs})
}

// CompleteOutput bounds a text page without changing the raw byte API of
// Manager.ReadOutput. A writer may have stopped halfway through a rune even
// at the current EOF. Leave that suffix for the next read from the same job.
func (p *TaskOutputResult) CompleteOutput(limit int) {
	start := p.NextOffset - int64(len(p.Output))
	if start > 0 && start == p.OutputBaseOffset {
		// The ring may have evicted the first bytes of a character.
		for len(p.Output) > 0 && !utf8.RuneStart(p.Output[0]) {
			p.Output = p.Output[1:]
			start++
		}
		// For text consumers the first recoverable byte is the rune
		// boundary, not the raw ring boundary. Otherwise the receipt looks
		// like a random seek, even on every retry from offset zero.
		p.OutputBaseOffset = start
	}
	end := len(p.Output)
	if limit > 0 && limit < end {
		// A tiny limit must still make progress on one complete character.
		_, size := utf8.DecodeRuneInString(p.Output)
		end = max(size, limit)
	}
	if end > 0 && (start+int64(end) < p.TotalOutputBytes || !IsTerminalStatus(JobStatus(p.Status))) {
		i := end - 1
		for i > 0 && end-i < utf8.UTFMax && !utf8.RuneStart(p.Output[i]) {
			i--
		}
		if !utf8.FullRuneInString(p.Output[i:end]) {
			end = i
		}
	}
	p.Output = p.Output[:end]
	p.NextOffset = start + int64(end)
}

// FitOutputPage charges diagnostics and JSON escaping to the same budget on
// both surfaces. Only the contiguous prefix in the final JSON earns a cursor.
func (p *TaskOutputResult) FitOutputPage(limit, budget int) ([]byte, error) {
	p.CompleteOutput(limit)
	for {
		body, err := json.MarshalIndent(p, "", "  ")
		if err != nil || len(body) <= budget {
			return body, err
		}
		_, first := utf8.DecodeRuneInString(p.Output)
		if len(p.Output) <= first {
			return nil, fmt.Errorf("job_output: diagnostics exceed the %d-byte page budget", budget)
		}
		p.CompleteOutput(len(p.Output) / 2)
	}
}
