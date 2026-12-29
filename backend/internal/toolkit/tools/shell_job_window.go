package tools

import (
	"context"

	"github.com/wwsheng009/ai-agent-runtime/internal/shelljob"
	toolcoreoutput "github.com/wwsheng009/ai-agent-runtime/internal/toolcore/output"
)

// Do not release the only copy until either the whole result fits or the
// archive exists. The regular Execute epilogue folds an archived capture.
func jobShellWindow(ctx context.Context, runtime ShellJobRuntime, run shelljob.Execution, sessionID, header string, meta map[string]any) string {
	if !run.PartialOutput() {
		full := header + run.Output
		fits := len(full) <= shellOutputBudgetBytes
		if !fits && !run.TimedOut {
			archiveShellOutputWindow(ctx, "bash", meta, full)
		}
		if id, _ := meta["artifact_source_id"].(string); fits || id != "" {
			if !run.TimedOut {
				_ = runtime.ForgetShell(context.Background(), run.JobID, sessionID)
			}
			return full
		}
	}
	header = toolcoreoutput.TrimToBytes(header, shellOutputBudgetBytes-512)
	window := run.OutputWindow(ctx, runtime, shellOutputBudgetBytes-len(header), "job_output job_id="+run.JobID)
	run.ApplyJobWindow(window, meta)
	return header + window.Body
}
