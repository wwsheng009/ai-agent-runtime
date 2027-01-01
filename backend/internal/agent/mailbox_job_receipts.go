package agent

import (
	"encoding/json"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Bind only the intersection of the original tool results and the outgoing
// request. The prompt can append an advisory, but cannot omit any of the
// receipt. This delta is discarded if the request fails.
func (loop *ReActLoop) bindJobOutputs(history, sent []types.Message) historyguard.JobOutputProgress {
	var delta historyguard.JobOutputProgress
	var visible map[string]string
	for _, msg := range history {
		id := receiptJobID(msg)
		if id == "" || types.TurnID(msg) != loop.turnID {
			continue
		}
		old, ok := delta.Jobs[id]
		if !ok {
			old = loop.requestProgress.JobOutputs.Jobs[id]
		}
		if old.TerminalStatus != "" {
			continue // already confirmed; do not reparse large pages on every step
		}
		if visible == nil {
			visible = make(map[string]string)
			for _, row := range sent {
				if row.Role == "tool" {
					visible[row.ToolCallID] = row.Content
				}
			}
		}
		if !strings.HasPrefix(visible[msg.ToolCallID], msg.Content) {
			continue
		}
		view := agentcoord.JobView{Offset: old.Offset}
		page := advanceJobRead(&view, id, msg)
		next := historyguard.JobOutputReceipt{Offset: view.Offset}
		if page != nil && agentmailboxadapter.JobOutputAtEnd(*page) {
			next.TerminalStatus, next.ExitCode = page.Status, page.ExitCode
		} else if next.Offset == old.Offset {
			continue
		}
		if delta.Jobs == nil {
			delta.TurnID = loop.turnID
			delta.Jobs = make(map[string]historyguard.JobOutputReceipt)
		}
		delta.Jobs[id] = next
	}
	return delta
}

func receiptJobID(msg types.Message) string {
	if msg.Role != "tool" || msg.ToolCallID == "" || msg.Content == "" {
		return ""
	}
	return msg.Metadata.GetString("job_output_id", msg.Metadata.GetString("job_id", ""))
}

// A terminal report can race a successful read. Recheck its identity, status,
// and exit requirements when it arrives, not against the mailbox ACK.
func jobViewFromReceipt(report agentmailbox.Message, saved historyguard.JobOutputReceipt, history, prompt []types.Message) agentcoord.JobView {
	view := agentcoord.JobView{Offset: saved.Offset}
	if saved.TerminalStatus != "" && agentmailboxadapter.JobOutputCoversReport(background.TaskOutputResult{
		JobID: report.TaskID, Status: saved.TerminalStatus, ExitCode: saved.ExitCode,
		NextOffset: saved.Offset, TotalOutputBytes: saved.Offset,
	}, report) {
		view.Delivered = true
		return view
	}
	for _, msg := range history {
		if receiptJobID(msg) != report.TaskID {
			continue
		}
		if turn := types.TurnID(msg); turn != "" && report.OriginTurnID != "" && turn != report.OriginTurnID {
			continue
		}
		if alias := msg.Metadata.GetString("job_alias", ""); alias != "" {
			view.Handle = alias
		}
		if !visibleJobReceipt(msg, prompt) {
			continue
		}
		if page := advanceJobRead(&view, report.TaskID, msg); page != nil && agentmailboxadapter.JobOutputCoversReport(*page, report) {
			view.Delivered = true
			break
		}
	}
	return view
}

func visibleJobReceipt(message types.Message, prompt []types.Message) bool {
	for _, visible := range prompt {
		if visible.Role == "tool" && visible.ToolCallID == message.ToolCallID && strings.HasPrefix(visible.Content, message.Content) {
			return true
		}
	}
	return false
}

// Shell promotion and interactive exchanges can cover bytes, but only a
// contiguous job_output page can confirm both the exit and the last byte.
func advanceJobRead(view *agentcoord.JobView, id string, message types.Message) *background.TaskOutputResult {
	md := message.Metadata
	if md.GetBool("promoted", false) {
		cursor := md["job_output_offset"]
		if cursor == nil {
			cursor = md["next_offset"]
		}
		view.Offset = max(view.Offset, int64FromMetadata(cursor))
		return nil
	}
	isOutput := md.GetString("job_output_id", "") != ""
	if !isOutput && md.GetString("job_input_id", "") != id {
		return nil
	}
	var output background.TaskOutputResult
	if json.Unmarshal([]byte(message.Content), &output) != nil || output.JobID == "" {
		return nil
	}
	view.Handle = output.JobID
	// A random seek must not acknowledge a gap. The retained base,
	// unlike the requested offset, can advance past evicted bytes.
	start := output.NextOffset - int64(len(output.Output))
	covered := max(view.Offset, output.OutputBaseOffset)
	if start > covered || int64FromMetadata(md["job_output_start"]) > covered || output.NextOffset < view.Offset {
		return nil
	}
	view.Offset = output.NextOffset
	if !isOutput {
		return nil
	}
	return &output
}
