package remotetools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	runtimeexecutor "github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/shelljob"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolcore"
	toolcoreoutput "github.com/wwsheng009/ai-agent-runtime/internal/toolcore/output"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolkit"
)

// ToolShell is the canonical name of the remote command tool.
const ToolShell = "shell"

const emptyCommandOutputNotice = "Command completed successfully with no output."

// remoteShellTool runs one command on the remote host under the command policy.
//
// Design notes (review S4 / D7):
//
//   - the command string is executed through the platform shell, because that is
//     what "run this command" means to a model, but the policy checks deny,
//     allowlist, metachars and destructive classification first;
//   - a timeout promotes the same job instead of restarting the command;
//   - omitted bytes remain accessible through that job or a complete archive.
type remoteShellTool struct {
	*toolkit.BaseTool
	remoteToolBase
	sandbox *Sandbox
	shell   runtimeexecutor.Shell
	// artifacts optionally archives a complete snapshot before folding.
	artifacts *ArtifactStore
	// jobs is the single target-side core job runtime shared with job_*.
	jobs *background.Manager
}

func newRemoteShellTool(cfg *Config, workspace *Workspace, sandbox *Sandbox, artifacts *ArtifactStore, jobs *background.Manager) *remoteShellTool {
	shell := resolvedShellForConfig(cfg)
	parameters := map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"command": map[string]interface{}{
				"type":        "string",
				"description": shellCommandParameterDescription(shell),
			},
			"workdir": map[string]interface{}{
				"type":        "string",
				"description": "Working directory for THIS command only. An absolute path is used as-is; a relative path is resolved against the session workspace root (NOT against the previous call's workdir, and not against the process CWD). Omit to use the session workspace root. The choice does not persist: every call must pass workdir again to run elsewhere. The directory must already exist.",
			},
			"timeout_ms": map[string]interface{}{
				"type":        "integer",
				"minimum":     1,
				"description": "Optional command timeout in milliseconds. Defaults to the server-configured limit.",
			},
		},
		"required":             []string{"command"},
		"additionalProperties": false,
	}
	tool := &remoteShellTool{
		remoteToolBase: remoteToolBase{cfg: cfg, workspace: workspace},
		sandbox:        sandbox,
		shell:          shell,
		artifacts:      artifacts,
		jobs:           jobs,
	}
	tool.BaseTool = toolkit.NewBaseTool(
		ToolShell,
		tool.describe(shellToolDescription(
			"Run one command on the remote host inside the workspace, subject to the target's command policy. Every call starts a core background job and waits for it; timeout_ms only bounds that wait, so a timed-out command keeps running as a job.",
			shell)),
		"1.0.0",
		parameters,
		true,
	)
	return tool
}

func (t *remoteShellTool) Execute(ctx context.Context, params map[string]interface{}) (*toolkit.ToolResult, error) {
	if err := contextErr(ctx); err != nil {
		return remoteErrorResult(err), nil
	}
	command, _ := params["command"].(string)
	if strings.TrimSpace(command) == "" {
		return remoteErrorResult(newToolError(CodeInvalidArgument, "pass command", "command is required")), nil
	}
	if t.sandbox == nil {
		return remoteErrorResult(newToolError(CodeCommandDenied, "enable profile all/ops and configure allowedCommands", "shell is not enabled on this target")), nil
	}
	rule, err := t.sandbox.CheckCommand(command)
	if err != nil {
		result := remoteErrorResult(err)
		if result.Metadata == nil {
			result.Metadata = map[string]interface{}{}
		}
		result.Metadata["policy_rule"] = rule
		addCommandDiagnostics(result.Metadata, command)
		return result, nil
	}

	// The default cwd follows the session's effective workspace. When the client
	// narrowed the session with MCP roots, falling back to the server's base root
	// would hand the command a directory outside the declaration.
	effective := workspaceForCall(ctx, t.workspace)
	workdir := effective.Root()
	if raw, ok := params["workdir"].(string); ok && strings.TrimSpace(raw) != "" {
		resolved, resolveErr := t.resolve(ctx, raw)
		if resolveErr != nil {
			return remoteErrorResult(resolveErr), nil
		}
		isDir, dirErr := isDirectory(resolved)
		if dirErr != nil {
			return remoteErrorResult(newToolError(CodeInvalidArgument, "check the directory", "cannot stat workdir: %v", dirErr)), nil
		}
		if !isDir {
			return remoteErrorResult(newToolError(CodeInvalidArgument, "pass a directory path", "workdir is not a directory: %s", t.cleanDisplayPath(resolved))), nil
		}
		workdir = resolved
	}

	timeout := t.sandbox.Timeout()
	if requested := intParam(params, "timeout_ms", 0); requested > 0 {
		timeout = time.Duration(requested) * time.Millisecond
	}

	if t.jobs == nil {
		return remoteErrorResult(newToolError(CodeUnsupported, "configure jobs.root on the target", "background job runtime is not configured")), nil
	}
	owner := remoteJobOwner(ctx, t.cfg)
	if owner == "" {
		return remoteErrorResult(newToolError(
			CodeUnsupported,
			"call the tool from a session-bound MCP client; a stateless request cannot own a job",
			"remote shell requires a stable session owner",
		)), nil
	}

	started := time.Now()
	execution, execErr := shelljob.Execute(ctx, shelljob.NewManagerRuntime(t.jobs), shelljob.Request{
		SessionID:   owner,
		Command:     command,
		Workdir:     workdir,
		WaitTimeout: timeout,
		OutputLimit: t.captureLimit(),
		KeepJob:     true,
	})
	if execErr != nil {
		stage := shelljob.StageOf(execErr)
		jobID := shelljob.JobIDOf(execErr)
		switch {
		case stage == "owner":
			return remoteErrorResult(newToolError(
				CodeUnsupported,
				"call the tool from a session-bound MCP client",
				"remote shell requires a stable session owner",
			)), nil
		case stage == "wait" && ctx.Err() != nil:
			metadata := map[string]interface{}{
				"command":     command,
				"workdir":     t.cleanDisplayPath(workdir),
				"duration_ms": time.Since(started).Milliseconds(),
				"timed_out":   false,
				"exit_code":   -1,
				"job_id":      jobID,
				"remote":      true,
				"workspace":   effective.Root(),
				"policy_rule": rule,
				"shell":       shellLabel(t.shell),
				"shell_type":  string(t.shell.Type),
			}
			metadata["error_code"] = toolcore.ErrCancelled
			metadata["next_action"] = "retry the call if the command must complete"
			addCommandDiagnostics(metadata, command)
			body, metadata := t.shapeModelOutput(ToolShell, "", metadata)
			return &toolkit.ToolResult{
				Success:    false,
				OutputKind: "text",
				Content:    body,
				Error:      fmt.Errorf("request cancelled"),
				Metadata:   metadata,
			}, nil
		case stage == "read":
			return remoteErrorResult(newToolError(
				CodeInternal,
				fmt.Sprintf("retry job_output job_id=%s offset=0", jobID),
				"read shell job output: %v", execErr,
			)), nil
		default:
			return remoteErrorResult(newToolError(
				CodeCommandDenied,
				"check that the command exists on the target and the jobs.root is writable",
				"cannot start shell job: %v", execErr,
			)), nil
		}
	}

	duration := time.Since(started)
	capture := execution.Output
	exitCode := -1
	if execution.ExitCode != nil {
		exitCode = *execution.ExitCode
	}
	// Keep diagnostics separate: cursors refer to the raw job, not its header.
	var header, footer string
	switch {
	case execution.TimedOut && strings.EqualFold(execution.Status, "pending"):
		queue := ""
		switch execution.SchedulerState {
		case "dispatched":
			queue = " (dispatched and starting)"
		case "queued", "saturated", "recovering":
			queue = fmt.Sprintf(" (scheduler=%s", execution.SchedulerState)
			if execution.QueuePosition > 0 {
				queue += fmt.Sprintf(", queue position %d", execution.QueuePosition)
			}
			if execution.MaxConcurrent > 0 {
				queue += fmt.Sprintf(", %d/%d slots active", execution.ActiveJobs, execution.MaxConcurrent)
			}
			queue += ")"
		default:
			if execution.MaxConcurrent > 0 {
				queue = fmt.Sprintf(" (%d/%d slots active)", execution.ActiveJobs, execution.MaxConcurrent)
			}
		}
		header = fmt.Sprintf("Command did not start within %s; background job %s%s\n\n",
			timeout, execution.JobID, queue)
	case execution.TimedOut:
		header = fmt.Sprintf("Command still running after %s; moved to background job %s\n\n",
			timeout, execution.JobID)
	case execution.Status == "completed" && exitCode != 0:
		header = fmt.Sprintf("Command failed: exit status %d\n\n", exitCode)
	case execution.Status == "orphaned":
		header = fmt.Sprintf("Command outcome could not be recorded (job %s was orphaned); the output below was captured before the outcome was lost. Verify with job_output before retrying.\n\n", execution.JobID)
	case execution.Status == "interrupted":
		header = fmt.Sprintf("Command outcome was lost (job %s was interrupted before its result was recorded); verify with job_output before retrying.\n\n", execution.JobID)
	case execution.Status == "failed":
		header = "Command failed: job status failed\n\n"
	case execution.Status == "cancelled":
		header = "Command cancelled.\n\n"
	case execution.TotalOutputBytes == 0:
		header = emptyCommandOutputNotice
	}
	if msg := strings.TrimSpace(execution.Message); msg != "" &&
		(execution.Status == "pending" || execution.Status == "failed" ||
			execution.Status == "orphaned" || execution.Status == "interrupted") {
		footer = "\n\n" + msg
	}
	if execution.WaitDelayUsed {
		delay := "the configured wait delay"
		if execution.WaitDelayMs > 0 {
			delay = fmt.Sprintf("%dms", execution.WaitDelayMs)
		}
		footer += fmt.Sprintf(
			"\n\n[runtime] command process exited, but descendants kept the output pipe open; "+
				"the job was settled after %s and the remaining process tree was terminated. "+
				"Output produced after that point may be missing. Use job_start (or a service manager) for long-lived processes.",
			delay)
	}
	if execution.TimedOut && execution.NextAction != "" {
		footer += "\n\nNext: " + execution.NextAction
	}
	metadata := map[string]interface{}{
		"command":              command,
		"workdir":              t.cleanDisplayPath(workdir),
		"duration_ms":          duration.Milliseconds(),
		"timeout_ms":           timeout.Milliseconds(),
		"timed_out":            execution.TimedOut,
		"exit_code":            exitCode,
		"output_bytes":         len(capture),
		"total_output_bytes":   execution.TotalOutputBytes,
		"total_output_lines":   strings.Count(capture, "\n"),
		"output_capture_limit": t.captureLimit(),
		"job_first":            true,
		"remote":               true,
		"workspace":            effective.Root(),
		"policy_rule":          rule,
		"shell":                shellLabel(t.shell),
		"shell_type":           string(t.shell.Type),
	}
	addCommandDiagnostics(metadata, command)
	if execution.TimedOut {
		metadata["next_offset"] = execution.NextOffset
		metadata["promoted"] = true
		if execution.QueuePosition > 0 {
			metadata["queue_position"] = execution.QueuePosition
		}
		if execution.ActiveJobs > 0 {
			metadata["active_jobs"] = execution.ActiveJobs
		}
		if execution.MaxConcurrent > 0 {
			metadata["max_concurrent"] = execution.MaxConcurrent
		}
		if execution.SchedulerState != "" {
			metadata["scheduler_state"] = execution.SchedulerState
		}
		if execution.Message != "" {
			metadata["message"] = execution.Message
		}
		if execution.NextAction != "" {
			metadata["next_action"] = execution.NextAction
		} else {
			metadata["next_action"] = fmt.Sprintf("job_output job_id=%s offset=%d", execution.JobID, execution.NextOffset)
		}
	} else if execution.Status == "completed" && execution.TotalOutputBytes == 0 {
		metadata["output_empty"] = true
	}
	if execution.WaitDelayUsed {
		metadata["wait_delay_used"] = true
		metadata["wait_delay_ms"] = execution.WaitDelayMs
		metadata["output_truncated_by_wait_delay"] = true
	}

	body, keepJob, archiveErr := t.finalizeShellOutput(ctx, execution, header, footer, metadata)
	if keepJob {
		metadata["job_id"] = execution.JobID
		metadata["job_status"] = execution.Status
		metadata["exit_code_known"] = execution.ExitCode != nil
	} else {
		_ = t.jobs.ForgetJob(context.Background(), execution.JobID, owner)
	}
	if archiveErr != nil {
		metadata[toolcoreoutput.KeyErrorCode] = toolcore.ErrArtifactWriteFailed
		next, _ := metadata[toolcoreoutput.KeyNextAction].(string)
		return &toolkit.ToolResult{
			Success: false, OutputKind: "text", Content: body, Metadata: metadata,
			Error: shellFailureError(fmt.Errorf("artifact archive failed: %w", archiveErr), toolcore.ErrArtifactWriteFailed, next),
		}, nil
	}
	if execution.TimedOut || (execution.Status == "completed" && exitCode == 0) {
		return remoteTextResult(body, metadata), nil
	}

	// A recovery cursor takes priority over generic retry advice on failure.
	next, _ := metadata[toolcoreoutput.KeyNextAction].(string)
	if isUnknownOutcomeStatus(execution.Status) {
		// The command may have completed successfully; only the record of the
		// outcome was lost. Report that distinctly so callers do not treat a
		// possibly-successful run as a failure, and point at the job record.
		if next == "" {
			next = fmt.Sprintf("the captured output may be complete: check job_output job_id=%s before retrying, then retry only if the work is not done", execution.JobID)
		}
		metadata["error_code"] = CodeCommandOutcomeUnknown
		metadata["exit_code_known"] = false
		metadata["next_action"] = next
		return &toolkit.ToolResult{
			Success:    false,
			OutputKind: "text",
			Content:    body,
			Error: shellFailureError(
				fmt.Errorf("command outcome unknown: %s", execution.Status),
				CodeCommandOutcomeUnknown, next),
			Metadata: metadata,
		}, nil
	}
	metadata["error_code"] = CodeCommandFailed
	if execution.Status == "cancelled" {
		metadata["error_code"] = toolcore.ErrCancelled
		if next == "" {
			next = "start a new shell call if the command is still needed"
		}
		metadata["next_action"] = next
		return &toolkit.ToolResult{
			Success:    false,
			OutputKind: "text",
			Content:    body,
			Error:      shellFailureError(fmt.Errorf("command cancelled"), toolcore.ErrCancelled, next),
			Metadata:   metadata,
		}, nil
	}
	if next == "" {
		next = "check the command output and the target environment"
	}
	metadata["next_action"] = next
	return &toolkit.ToolResult{
		Success:    false,
		OutputKind: "text",
		Content:    body,
		Error: shellFailureError(
			fmt.Errorf("command failed: %s", execution.Status),
			CodeCommandFailed, next),
		Metadata: metadata,
	}, nil
}

// isUnknownOutcomeStatus reports whether a job status means "the result was not
// recorded" rather than "the command failed". An orphaned job is the common
// case: the manager lost the outcome across a restart, so the captured output
// may well be complete and the command may have succeeded.
func isUnknownOutcomeStatus(status string) bool {
	switch strings.TrimSpace(strings.ToLower(status)) {
	case "orphaned", "unknown", "interrupted":
		return true
	default:
		return false
	}
}

func (t *remoteShellTool) captureLimit() int {
	if t == nil || t.cfg == nil {
		return DefaultMaxOutputBytes
	}
	if t.cfg.Limits.MaxOutputBytes > 0 {
		return t.cfg.Limits.MaxOutputBytes
	}
	if t.cfg.Limits.CaptureLimit > 0 {
		return t.cfg.Limits.CaptureLimit
	}
	return DefaultMaxOutputBytes
}

// Decide retention only after accounting for the actual shell window and
// the result of archiving. Never fold a job window a second time.
func (t *remoteShellTool) finalizeShellOutput(ctx context.Context, run shelljob.Execution, header, footer string, meta map[string]any) (string, bool, error) {
	budget := toolcoreoutput.ResolveCap(ToolShell, 0, 0, t.modelVisibleCap())
	meta[toolcoreoutput.KeyModelVisibleBudget] = budget
	meta[toolcoreoutput.KeySkipRenderTruncation] = true
	keep := run.TimedOut || isUnknownOutcomeStatus(run.Status) || run.PartialOutput()
	if !run.PartialOutput() && len(header)+len(run.Output)+len(footer) <= budget {
		meta[toolcoreoutput.KeyIsTruncated] = false
		return header + run.Output + footer, keep, nil
	}

	ref, err := t.archiveShellSnapshot(run)
	archived := err == nil && !ref.IsZero()
	keep = keep || !archived
	meta["output_window_archived"] = archived
	meta["output_truncated"] = true
	reader := "job_output job_id=" + run.JobID
	if archived {
		meta[toolcoreoutput.KeyArtifactRef] = ref.String()
		meta[toolcoreoutput.KeyArtifactID] = ref.ID
		meta["artifact_total_bytes"] = run.TotalOutputBytes
		archiveReader := "artifact_read artifact_id=" + ref.ID
		if keep {
			footer = "\n[" + archiveReader + "]" + footer
		} else {
			reader = archiveReader
		}
	}
	// Leave space for a compact cursor and the verdict even with verbose
	// diagnostics or a small configured window.
	extra := max(0, budget-160)
	header = toolcoreoutput.TrimToBytes(header, extra)
	footer = toolcoreoutput.TrimToBytes(footer, extra-len(header))
	window := run.OutputWindow(ctx, shelljob.NewManagerRuntime(t.jobs), budget-len(header)-len(footer), reader)
	run.ApplyJobWindow(window, meta)
	if !keep {
		delete(meta, "job_output_offset")
	}
	meta["output_bytes"] = window.HeadBytes + window.TailBytes
	meta["output_window_bytes"] = budget
	meta["output_window_total_bytes"] = run.TotalOutputBytes
	meta["output_window_head_bytes"] = window.HeadBytes
	meta["output_window_tail_bytes"] = window.TailBytes
	meta["output_window_omitted_start"] = window.NextOffset
	meta["output_window_omitted_end"] = run.TotalOutputBytes - int64(window.TailBytes)
	meta["output_window_omitted_bytes"] = meta["omitted_output_bytes"]
	return header + window.Body + footer, keep, err
}

func (t *remoteShellTool) archiveShellSnapshot(run shelljob.Execution) (toolcore.ArtifactRef, error) {
	// A running job is still appending. An over-limit snapshot already has
	// a durable reader, so don't load it into memory or fail the command.
	if t.artifacts == nil || run.TimedOut || run.TotalOutputBytes == 0 ||
		run.TotalOutputBytes > t.artifacts.maxBytes || run.OutputBaseOffset > 0 {
		return toolcore.ArtifactRef{}, nil
	}
	if !run.PartialOutput() {
		return t.artifacts.PutRef(targetName(t.cfg), []byte(run.Output))
	}
	if run.LogPath == "" {
		return toolcore.ArtifactRef{}, nil
	}
	return t.artifacts.putLogRef(targetName(t.cfg), run.LogPath, run.TotalOutputBytes)
}

// shellFailureError builds the error a failed shell call reports.
//
// The code and recovery hint go into the error text on purpose. The MCP
// projection includes Content for failed results, but some clients render only
// Error; keeping the class here means those clients still see an actionable
// failure instead of a bare "command failed: exit status 1".
func shellFailureError(cause error, code, nextAction string) error {
	message := cause.Error()
	if trimmed := strings.TrimSpace(code); trimmed != "" {
		message = trimmed + ": " + message
	}
	if trimmed := strings.TrimSpace(nextAction); trimmed != "" {
		message += " (next: " + trimmed + ")"
	}
	return fmt.Errorf("%s", message)
}

// addCommandDiagnostics exposes the exact command bytes for client-vs-server
// escape diagnosis without changing the model-visible body.
//
// A client that sends a single backslash inside a JSON string can turn
// `common\tenantctx` into a literal TAB before the command reaches the server.
// Conversely, a client that decodes the returned TextContent a second time can
// turn the server's backslash into a TAB while rendering. These fields let the
// next report distinguish the two cases:
//
//	command_has_tab / command_tab_count: the server received a real TAB.
//	command_has_backslash / command_backslash_count: the server received `\`.
//	command_escaped: Go-quoted form; a literal backslash is `\\`, a TAB is `\t`.
//
// Metadata only: the body and success/error contract are untouched.
func addCommandDiagnostics(metadata map[string]interface{}, command string) {
	if metadata == nil {
		return
	}
	metadata["command_escaped"] = fmt.Sprintf("%q", command)
	metadata["command_has_tab"] = strings.ContainsRune(command, '\t')
	metadata["command_tab_count"] = strings.Count(command, "\t")
	metadata["command_has_newline"] = strings.ContainsRune(command, '\n')
	metadata["command_newline_count"] = strings.Count(command, "\n")
	metadata["command_has_backslash"] = strings.Contains(command, `\`)
	metadata["command_backslash_count"] = strings.Count(command, `\`)
}
