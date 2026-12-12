package toolbroker

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/outputdrain"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TerminalJobOutputLimit bounds each inline result. A prefix/tail is useful for
// inspection, but must never attest that the whole required-job result arrived.
const TerminalJobOutputLimit = 16 * 1024

type AgentWaitJobResult struct {
	JobID            string `json:"job_id"`
	Status           string `json:"status"`
	Command          string `json:"command,omitempty"`
	Output           string `json:"output,omitempty"`
	ExitCode         *int   `json:"exit_code,omitempty"`
	Message          string `json:"message,omitempty"`
	ErrorCode        string `json:"error_code,omitempty"`
	NextOffset       int64  `json:"next_offset"`
	Truncated        bool   `json:"truncated,omitempty"`
	IncompleteReason string `json:"incomplete_reason,omitempty"`
	// Native read evidence; decoding wire data cannot manufacture completeness.
	complete bool
}

type TerminalJobReader interface {
	GetJob(context.Context, string) (*background.Job, error)
	ReadOutput(context.Context, background.TaskOutputArgs) (background.TaskOutputResult, error)
}

type AgentWaitJobLoader func(context.Context, AgentWaitObligation) (*AgentWaitJobResult, error)

// ReadTerminalJobResult is shared by both hosts. The owner is trusted host
// context, not a tool argument. Read from byte zero with one extra byte to detect
// truncation; offset continuity also detects a pruned in-memory buffer prefix.
func ReadTerminalJobResult(ctx context.Context, reader TerminalJobReader, owner string, row AgentWaitObligation) (*AgentWaitJobResult, error) {
	if reader == nil || strings.TrimSpace(owner) == "" || row.SubjectKind != "background_job" ||
		row.SubjectID == "" || row.ObligationID != subagentbatch.BackgroundJobObligationID(row.SubjectID) {
		return nil, fmt.Errorf("terminal wait: invalid required-job reader, owner or obligation")
	}
	job, err := reader.GetJob(ctx, row.SubjectID)
	if err != nil {
		return nil, err
	}
	if job == nil || job.ID != row.SubjectID || job.SessionID != owner {
		return nil, fmt.Errorf("terminal wait: required job %s is unavailable in the parent scope", row.SubjectID)
	}
	result := &AgentWaitJobResult{JobID: job.ID, Status: string(job.Status), Command: job.Command, Message: job.Message, ExitCode: job.ExitCode}
	if !background.IsTerminalStatus(job.Status) {
		result.IncompleteReason = "job is still live"
		return result, nil
	}
	out, err := reader.ReadOutput(ctx, background.TaskOutputArgs{JobID: job.ID, Limit: TerminalJobOutputLimit + 1})
	if err != nil {
		return nil, err
	}
	if out.JobID != job.ID || out.Status != string(job.Status) ||
		(job.ExitCode == nil) != (out.ExitCode == nil) ||
		(job.ExitCode != nil && out.ExitCode != nil && *job.ExitCode != *out.ExitCode) {
		return nil, fmt.Errorf("terminal wait: job identity/status changed while loading %s", job.ID)
	}
	result.Output, result.NextOffset = out.Output, out.NextOffset
	result.Message, result.ErrorCode = firstNonEmptySynthesisValue(out.Message, job.Message), out.ErrorCode
	if out.ExitCode != nil {
		exit := *out.ExitCode
		result.ExitCode = &exit
	}
	if len(out.Output) > TerminalJobOutputLimit {
		result.Output = out.Output[:TerminalJobOutputLimit]
		result.Truncated = true
	}
	switch {
	case result.Truncated:
		result.IncompleteReason = "output exceeds inline result limit"
	case out.NextOffset != int64(len(out.Output)):
		result.IncompleteReason = "output prefix is unavailable"
	case !utf8.ValidString(out.Output):
		result.IncompleteReason = "output cannot be represented losslessly as UTF-8"
	case job.Status == background.StatusCompleted && out.ExitCode == nil:
		result.IncompleteReason = "completed process has no exit code"
	}
	if drain := out.OutputDrain; drain != nil {
		if drain.DrainedAt == "" || (drain.Phase != outputdrain.PhaseDrained && drain.Phase != outputdrain.PhaseLateDiscarded) {
			result.IncompleteReason = "terminal output drain is not settled"
		} else if (drain.TerminalEpoch != "" || drain.DrainedBytes > 0 || drain.AbsorbedBytes > 0) &&
			(drain.DrainedBytes != int64(len(out.Output)) || drain.AbsorbedBytes != drain.DrainedBytes) {
			// Legacy flat-key reconstructions have no byte accounting. Do not
			// treat their zero defaults as authoritative empty-output evidence.
			result.IncompleteReason = "output does not match the terminal drain byte boundary"
		}
	}
	result.complete = result.IncompleteReason == ""
	return result, nil
}

func jobResultStatus(job AgentWaitJobResult) string {
	status := subagentbatch.ExecutionStatusForBackgroundJobStatus(job.Status)
	// completed is the process lifecycle, NOT a successful test/command verdict.
	if status == subagentbatch.ExecutionSucceeded {
		if job.ExitCode == nil {
			return "unknown"
		}
		if *job.ExitCode != 0 {
			return "failed"
		}
	}
	return string(status)
}
