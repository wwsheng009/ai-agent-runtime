package background

import (
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	runtimeerrors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
	runtimeexecutor "github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolcore/shellexec"
)

const (
	backgroundMetaPID             = "pid"
	backgroundMetaStatusPath      = "status_path"
	backgroundMetaRunnerPath      = "runner_path"
	backgroundMetaHeartbeatPath   = "heartbeat_path"
	backgroundMetaProcessIdentity = "process_identity"
	backgroundMetaWatchdogState   = "watchdog_state"
	backgroundMetaWatchdogCode    = "watchdog_error_code"
	backgroundMetaRecoveryAttempt = "recovery_attempt"
	backgroundMetaRecoveryMax     = "recovery_max_attempts"
	backgroundMetaNextRecoveryAt  = "next_recovery_at"

	watchdogStateStalled   = "stalled"
	watchdogStateZombie    = "zombie"
	watchdogStatePIDReused = "pid_reused"
	watchdogStateMissing   = "missing"

	watchdogCodeProcessStalled = "PROCESS_STALLED"
	watchdogCodeProcessZombie  = "PROCESS_ZOMBIE"
	watchdogCodePIDReused      = "PID_REUSED"
	watchdogCodeProcessLost    = "PROCESS_LOST"
)

// detachedShellLauncher is the test seam. Production uses the same function
// through launchDetachedShellWithRuntime; the runtime argument keeps each job
// on the shell it was submitted with.
var detachedShellLauncher = launchDetachedShellWithRuntime

// detachedShellForRunner is the shell used to build and host the detached
// runner. It is a variable so the host check and the runner generation can be
// driven from one place in tests — and so they can never disagree about which
// shell they are talking about (a mismatch here produces a .sh runner started
// by PowerShell).
var detachedShellForRunner = runtimeexecutor.CurrentShell

type detachedLaunchError struct {
	err       error
	retryable bool
}

func (e *detachedLaunchError) Error() string {
	if e == nil || e.err == nil {
		return "detached launch failed"
	}
	return e.err.Error()
}

func (e *detachedLaunchError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

const (
	detachBlockInvalidJob        = "invalid_job"
	detachBlockNoLogDir          = "no_log_dir"
	detachBlockRunnerHostMissing = "runner_host_missing"
	detachBlockDisabled          = "disabled"
)

// detachedRunnerHostAvailable reports whether the platform can host the
// detached runner script. Unix always can (/bin/sh + setsid/nohup). On Windows
// the runner needs a host process, and there are two:
//
//   - a POSIX shell (Git Bash / MSYS2 / busybox), which runs the plain sh
//     runner directly — no PowerShell involved;
//   - PowerShell, which runs the generated .ps1 runner.
//
// The §7 Win7 fleet explicitly includes machines where PowerShell is removed or
// trimmed (windows7-compat-internals.md §7), so a box whose only host is a
// POSIX shell must still be allowed to detach. Machines with neither host fall
// back to native in-process supervision instead (2026-09-29). Overridable in
// tests.
var detachedRunnerHostAvailable = defaultDetachedRunnerHostAvailable

func defaultDetachedRunnerHostAvailable() bool {
	if runtime.GOOS != "windows" {
		return true
	}
	if _, ok := detachedRunnerPosixHost(); ok {
		return true
	}
	if _, ok := detachedRunnerPowerShellHost(); ok {
		return true
	}
	if _, err := exec.LookPath("pwsh"); err == nil {
		return true
	}
	if _, err := exec.LookPath("powershell"); err == nil {
		return true
	}
	return false
}

// detachedRunnerHost returns the shell that will host the runner, plus whether
// that host runs a sh script (as opposed to a .ps1 script).
//
// On Windows a POSIX shell is preferred when it is really there; otherwise the
// caller falls back to the PowerShell runner, whose host comes from
// DefaultUserShell. The fallback is what keeps a forced-but-uninstalled bash
// path from producing a .sh runner that nothing can start: the check and the
// generation both read this one answer.
func detachedRunnerHost() (runtimeexecutor.Shell, bool) {
	return detachedRunnerHostFor(nil)
}

func detachedRunnerHostFor(shellRuntime *runtimeexecutor.ShellRuntime) (runtimeexecutor.Shell, bool) {
	if runtime.GOOS != "windows" {
		return detachedShellForRuntime(shellRuntime), true
	}
	if shell, ok := detachedRunnerPosixHostFor(shellRuntime); ok {
		return shell, true
	}
	if shell, ok := detachedRunnerPowerShellHostFor(shellRuntime); ok {
		return shell, false
	}
	return runtimeexecutor.DefaultUserShell(), false
}

func detachedShellForRuntime(shellRuntime *runtimeexecutor.ShellRuntime) runtimeexecutor.Shell {
	if shellRuntime != nil && strings.TrimSpace(shellRuntime.Shell.Path) != "" {
		return shellRuntime.Shell
	}
	return detachedShellForRunner()
}

// detachedRunnerPosixHost returns the POSIX shell that can host a sh runner, if
// one is actually present on disk.
//
// The stat check matters: CurrentShell() reports what *would* run commands, and
// the config allows a forced path that has since been uninstalled. Trusting it
// blindly would select a runner that can never start.
func detachedRunnerPosixHost() (runtimeexecutor.Shell, bool) {
	return detachedRunnerPosixHostFor(nil)
}

func detachedRunnerPosixHostFor(shellRuntime *runtimeexecutor.ShellRuntime) (runtimeexecutor.Shell, bool) {
	shell := detachedShellForRuntime(shellRuntime)
	if !shell.SpeaksPosix() {
		return runtimeexecutor.Shell{}, false
	}
	path := strings.TrimSpace(shell.Path)
	if path == "" {
		return runtimeexecutor.Shell{}, false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return runtimeexecutor.Shell{}, false
	}
	return shell, true
}

// detachedRunnerPowerShellHost accepts the resolver's selected PowerShell even
// when it is only reachable through shell.path and is not on PATH. The .ps1
// runner host must be the same executable the resolver proved usable, otherwise
// a portable pwsh installation silently loses detached execution.
func detachedRunnerPowerShellHost() (runtimeexecutor.Shell, bool) {
	return detachedRunnerPowerShellHostFor(nil)
}

func detachedRunnerPowerShellHostFor(shellRuntime *runtimeexecutor.ShellRuntime) (runtimeexecutor.Shell, bool) {
	shell := detachedShellForRuntime(shellRuntime)
	switch shell.Type {
	case runtimeexecutor.ShellTypePowerShell, runtimeexecutor.ShellTypePwsh:
	default:
		return runtimeexecutor.Shell{}, false
	}
	path := strings.TrimSpace(shell.Path)
	if path == "" {
		return runtimeexecutor.Shell{}, false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return runtimeexecutor.Shell{}, false
	}
	return shell, true
}

func (m *Manager) canUseDetachedExecution(managed *managedJob) bool {
	return m.detachedExecutionBlockReason(managed) == ""
}

// detachedExecutionBlockReason returns "" when the detached runner may run
// this job, or a reason string when the job must stay on the native
// in-process path (see (*Manager).runJob).
func (m *Manager) detachedExecutionBlockReason(managed *managedJob) string {
	if m == nil || managed == nil {
		return detachBlockInvalidJob
	}
	if m.config.DisableDetached {
		return detachBlockDisabled
	}
	if strings.TrimSpace(managed.logPath) == "" {
		return detachBlockNoLogDir
	}
	if !detachedRunnerHostAvailable() {
		return detachBlockRunnerHostMissing
	}
	return ""
}

func (m *Manager) runDetachedJob(managed *managedJob) {
	if managed == nil {
		return
	}
	ctx := managed.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	req := managed.request
	startedAt := time.Now().UTC()

	launch, err := m.launchDetachedShellWithRetry(ctx, managed)
	if err != nil {
		if ctx.Err() != nil {
			if stderrors.Is(ctx.Err(), context.DeadlineExceeded) {
				m.markTimedOut(managed, "command timed out during detached launch")
			} else {
				m.markCancelled(context.Background(), managed, ctx.Err().Error())
			}
			return
		}
		if m.scheduleDetachedRecovery(managed, "launch_failed", err.Error()) {
			return
		}
		m.failJobWithErrorCode(managed, runtimeerrors.ErrProcessStartFailed, err)
		return
	}

	managed.mu.Lock()
	if managed.info.Metadata == nil {
		managed.info.Metadata = map[string]interface{}{}
	}
	managed.info.Metadata[backgroundMetaPID] = launch.PID
	managed.info.Metadata[backgroundMetaStatusPath] = launch.StatusPath
	managed.info.Metadata[backgroundMetaRunnerPath] = launch.RunnerPath
	managed.info.Metadata[backgroundMetaHeartbeatPath] = launch.HeartbeatPath
	delete(managed.info.Metadata, backgroundMetaWatchdogState)
	delete(managed.info.Metadata, backgroundMetaWatchdogCode)
	delete(managed.info.Metadata, backgroundMetaNextRecoveryAt)
	delete(managed.info.Metadata, "watchdog_detected_at")
	if health := inspectProcess(launch.PID); health.Identity != "" {
		managed.info.Metadata[backgroundMetaProcessIdentity] = health.Identity
	}
	managed.mu.Unlock()

	// Group the runner and everything it spawns so cancel/reap can kill the
	// whole tree as one unit (2026-09-28, P2). Detached jobs intentionally do
	// not use kill-on-close: they must survive this runtime process.
	if tree, treeErr := attachProcessTree(launch.PID, false); treeErr == nil {
		managed.mu.Lock()
		managed.tree = tree
		if managed.info.Metadata == nil {
			managed.info.Metadata = map[string]interface{}{}
		}
		managed.info.Metadata[backgroundMetaProcessGroup] = tree.GroupID()
		managed.mu.Unlock()
	}
	processAlive := func() bool {
		return managedDetachedProcessMatches(managed, inspectProcess(launch.PID))
	}
	if !m.acceptStartedProcess(ctx, managed, startedAt, launch.PID, processAlive) {
		m.releaseJobTree(managed)
		_ = terminateManagedProcess(managed, launch.PID)
		return
	}

	var deadline time.Time
	timeout := time.Duration(req.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = m.config.DefaultTimeout
	}
	if timeout > 0 {
		deadline = startedAt.Add(timeout)
	}
	m.monitorDetachedJob(ctx, managed, launch.PID, launch.StatusPath, deadline)
}

func (m *Manager) recoverDetachedRunningJob(job Job) bool {
	pid, ok := detachedPID(job.Metadata)
	if !ok {
		return false
	}
	statusPath, ok := stringMetadataValue(job.Metadata, backgroundMetaStatusPath)
	if !ok {
		return false
	}

	managed := m.managedJobFromStored(job)
	if managed == nil {
		return true
	}

	if exitCode, ok := readDetachedExitCode(statusPath); ok {
		m.mu.Lock()
		if _, exists := m.jobs[job.ID]; !exists {
			m.jobs[job.ID] = managed
		}
		m.mu.Unlock()
		m.emitLogOutput(context.Background(), managed)
		m.completeJob(managed, exitCode)
		return true
	}

	health := inspectProcess(pid)
	if !detachedProcessMatches(job.Metadata, health) {
		state := watchdogStateMissing
		if health.Zombie {
			state = watchdogStateZombie
		} else if health.Running {
			state = watchdogStatePIDReused
		}
		setDetachedWatchdogMetadata(job.Metadata, state, time.Now().UTC())
		return false
	}

	m.mu.Lock()
	if _, exists := m.jobs[job.ID]; !exists {
		m.jobs[job.ID] = managed
	}
	m.mu.Unlock()
	// A new Windows Job Object would not include existing descendants. Killing
	// that object first would remove the root needed for the verified walk.
	if runtime.GOOS != "windows" {
		tree, treeErr := attachProcessTree(pid, false)
		if treeErr == nil {
			managed.mu.Lock()
			managed.tree = tree
			if managed.info.Metadata == nil {
				managed.info.Metadata = map[string]interface{}{}
			}
			managed.info.Metadata[backgroundMetaProcessGroup] = tree.GroupID()
			managed.mu.Unlock()
		}
	}
	m.appendJobEvent(context.Background(), job.ID, "running", map[string]interface{}{
		"status":    StatusRunning,
		"pid":       pid,
		"recovered": true,
	})
	m.appendJobEvent(context.Background(), job.ID, "adopted", map[string]interface{}{
		"status":    StatusRunning,
		"pid":       pid,
		"recovered": true,
	})

	var deadline time.Time
	timeout := time.Duration(managed.request.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = m.config.DefaultTimeout
	}
	if timeout > 0 && job.StartedAt != nil && !job.StartedAt.IsZero() {
		deadline = job.StartedAt.Add(timeout)
	}

	m.jobWG.Add(1)
	go func() {
		defer m.jobWG.Done()
		m.monitorDetachedJob(managed.ctx, managed, pid, statusPath, deadline)
	}()
	return true
}

func (m *Manager) monitorDetachedJob(ctx context.Context, managed *managedJob, pid int, statusPath string, deadline time.Time) {
	if managed == nil {
		return
	}
	ticker := time.NewTicker(m.config.MonitorInterval)
	defer ticker.Stop()

	missingStatusSince := time.Time{}
	startedMonitoringAt := time.Now()
	heartbeatMonitor := newDetachedHeartbeatMonitor(startedMonitoringAt)
	managed.mu.RLock()
	heartbeatPath, _ := stringMetadataValue(managed.info.Metadata, backgroundMetaHeartbeatPath)
	managed.mu.RUnlock()
	for {
		if ctx != nil {
			select {
			case <-ctx.Done():
				return
			default:
			}
		}

		m.emitLogOutput(context.Background(), managed)

		if !deadline.IsZero() && time.Now().After(deadline) {
			_ = terminateManagedProcess(managed, pid)
			m.markTimedOut(managed, "command timed out")
			return
		}
		state := readDetachedControl(statusPath)
		if exitCode, ok := parseDetachedExitCode(state); ok {
			m.emitLogOutput(context.Background(), managed)
			m.completeJob(managed, exitCode)
			return
		}
		health := inspectProcess(pid)
		if health.Zombie {
			m.markDetachedWatchdogFailure(managed, watchdogStateZombie, "background process became a zombie before recording an exit status")
			return
		}
		if !managedDetachedProcessMatches(managed, health) {
			if missingStatusSince.IsZero() {
				missingStatusSince = time.Now().UTC()
			} else if time.Since(missingStatusSince) >= 500*time.Millisecond {
				state := watchdogStateMissing
				message := "background process exited before recording an exit status"
				if health.Running {
					state = watchdogStatePIDReused
					message = "background process PID was reused before an exit status was recorded"
				}
				m.markDetachedWatchdogFailure(managed, state, message)
				return
			}
		} else {
			missingStatusSince = time.Time{}
			// Older runners keep the heartbeat in a separate file. New ones
			// publish it in the status file already read on this tick.
			if heartbeatPath != "" && heartbeatPath != statusPath {
				state = readDetachedControl(heartbeatPath)
			}
			if heartbeatPath != "" && heartbeatMonitor.stalled(state, time.Now(), m.config.HeartbeatTimeout) {
				_ = terminateManagedProcess(managed, pid)
				m.markDetachedWatchdogFailure(managed, watchdogStateStalled, "background process heartbeat stalled")
				return
			}
		}

		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

func (m *Manager) launchDetachedShellWithRetry(ctx context.Context, managed *managedJob) (*detachedLaunch, error) {
	if managed == nil {
		return nil, fmt.Errorf("background job is nil")
	}
	maxAttempts := m.config.LaunchMaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	var lastErr error
	attempts := 0
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		attempts = attempt
		managed.mu.Lock()
		if managed.info.Metadata == nil {
			managed.info.Metadata = map[string]interface{}{}
		}
		managed.info.Metadata["launch_attempt"] = attempt
		managed.info.Metadata["launch_max_attempts"] = maxAttempts
		managed.mu.Unlock()
		launch, err := detachedShellLauncher(managed.shellRuntime, managed.info.Command, managed.info.Cwd, managed.logPath)
		if err == nil {
			return launch, nil
		}
		lastErr = err
		if attempt >= maxAttempts || !detachedLaunchRetryable(err) {
			break
		}
		m.appendJobEvent(context.Background(), managed.info.ID, "launch_retry", map[string]interface{}{
			"attempt":      attempt,
			"next_attempt": attempt + 1,
			"max_attempts": maxAttempts,
			"error":        err.Error(),
		})
		delay := time.Duration(attempt) * m.config.RetryBackoff
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return nil, ctx.Err()
		}
	}
	return nil, fmt.Errorf("launch detached command after %d attempt(s): %w", attempts, lastErr)
}

func detachedLaunchRetryable(err error) bool {
	if err == nil {
		return false
	}
	var launchErr *detachedLaunchError
	if stderrors.As(err, &launchErr) {
		return launchErr.retryable
	}
	// Injected/custom launchers return ordinary errors and are assumed to fail
	// before process creation. The built-in launcher always classifies errors.
	return true
}

func detachedProcessMatches(metadata map[string]interface{}, health processHealth) bool {
	if !health.Running || health.Zombie {
		return false
	}
	expected, _ := stringMetadataValue(metadata, backgroundMetaProcessIdentity)
	return expected == "" || health.Identity == "" || expected == health.Identity
}

func managedDetachedProcessMatches(managed *managedJob, health processHealth) bool {
	if managed == nil {
		return false
	}
	managed.mu.RLock()
	expected, _ := stringMetadataValue(managed.info.Metadata, backgroundMetaProcessIdentity)
	managed.mu.RUnlock()
	return health.Running && !health.Zombie && (expected == "" || health.Identity == "" || expected == health.Identity)
}

type detachedHeartbeatMonitor struct {
	lastValue   string
	lastAdvance time.Time
}

func newDetachedHeartbeatMonitor(startedAt time.Time) *detachedHeartbeatMonitor {
	if startedAt.IsZero() {
		startedAt = time.Now()
	}
	return &detachedHeartbeatMonitor{lastAdvance: startedAt}
}

func (monitor *detachedHeartbeatMonitor) stalled(value string, now time.Time, timeout time.Duration) bool {
	if timeout <= 0 {
		return false
	}
	if value != "" && value != monitor.lastValue {
		monitor.lastValue = value
		monitor.lastAdvance = now
	}
	return now.Sub(monitor.lastAdvance) > timeout
}

func (m *Manager) markDetachedWatchdogFailure(managed *managedJob, state, message string) {
	if managed == nil {
		return
	}
	managed.mu.Lock()
	if managed.info.Metadata == nil {
		managed.info.Metadata = map[string]interface{}{}
	}
	setDetachedWatchdogMetadata(managed.info.Metadata, state, time.Now().UTC())
	jobID := managed.info.ID
	code, _ := stringMetadataValue(managed.info.Metadata, backgroundMetaWatchdogCode)
	managed.mu.Unlock()
	m.appendJobEvent(context.Background(), jobID, "watchdog_detected", map[string]interface{}{
		"state":      state,
		"error_code": code,
		"error":      strings.TrimSpace(message),
	})
	if m.scheduleDetachedRecovery(managed, state, message) {
		return
	}
	if state == watchdogStateStalled {
		m.markTimedOut(managed, message)
		return
	}
	m.orphanJob(managed, message)
}

func (m *Manager) scheduleDetachedRecovery(managed *managedJob, reason, message string) bool {
	if m == nil || managed == nil || normalizeRestartPolicy(managed.request.RestartPolicy) != RestartPolicyRerun {
		return false
	}

	managed.mu.Lock()
	if managed.info.Status == StatusCancelled {
		managed.scheduled = false
		managed.mu.Unlock()
		return true
	}
	if managed.info.Metadata == nil {
		managed.info.Metadata = map[string]interface{}{}
	}
	previousAttempts, _ := intMetadataValue(managed.info.Metadata, backgroundMetaRecoveryAttempt)
	attempt := previousAttempts + 1
	maxAttempts := m.config.RecoveryMaxAttempts
	if maxAttempts > 0 && attempt > maxAttempts {
		managed.mu.Unlock()
		return false
	}
	delay := backgroundRecoveryDelay(m.config.RecoveryBackoffSchedule, attempt)
	nextRecoveryAt := time.Now().UTC().Add(delay)
	managed.info.Metadata[backgroundMetaRecoveryAttempt] = attempt
	managed.info.Metadata[backgroundMetaRecoveryMax] = maxAttempts
	managed.info.Metadata[backgroundMetaNextRecoveryAt] = nextRecoveryAt.Format(time.RFC3339Nano)
	managed.info.Metadata["recovery_reason"] = strings.TrimSpace(reason)
	managed.info.Metadata[backgroundMetaLaunchState] = launchStateQueued
	managed.info.Metadata[backgroundMetaProcessStarted] = false
	if startup := normalizeStartupAcceptance(managed.request.Startup); startup.Probe == StartupProbeNone {
		managed.info.Metadata[backgroundMetaHealthcheckState] = healthcheckStateNotConfigured
	} else {
		managed.info.Metadata[backgroundMetaHealthcheckState] = healthcheckStatePending
	}
	delete(managed.info.Metadata, backgroundMetaStartupAcceptedAt)
	delete(managed.info.Metadata, backgroundMetaHealthcheckError)
	delete(managed.info.Metadata, backgroundMetaPID)
	delete(managed.info.Metadata, backgroundMetaProcessIdentity)
	managed.info.Message = fmt.Sprintf("automatic recovery %d scheduled in %s: %s", attempt, delay, strings.TrimSpace(message))
	managed.scheduled = true
	snapshot := managed.info
	managed.mu.Unlock()

	if !m.persistJobStateCAS(managed) {
		// A concurrent writer (typically a cancel from another instance that
		// shares the store) finalized the job; do not schedule further
		// recovery (2026-09-28).
		managed.mu.RLock()
		terminal := isTerminalStatus(managed.info.Status)
		managed.mu.RUnlock()
		if terminal {
			return true
		}
	}
	m.appendJobEvent(context.Background(), snapshot.ID, "recovery_scheduled", map[string]interface{}{
		"attempt":          attempt,
		"max_attempts":     maxAttempts,
		"delay_ms":         delay.Milliseconds(),
		"next_recovery_at": nextRecoveryAt.Format(time.RFC3339Nano),
		"reason":           strings.TrimSpace(reason),
	})
	return m.waitAndQueueDetachedRecovery(managed, attempt, reason, delay)
}

func (m *Manager) waitAndQueueDetachedRecovery(managed *managedJob, attempt int, reason string, delay time.Duration) bool {
	if m == nil || managed == nil {
		return false
	}

	timer := time.NewTimer(delay)
	defer timer.Stop()
	ctx := managed.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-timer.C:
	case <-ctx.Done():
		return true
	case <-m.stopCh:
		return true
	}

	managed.mu.Lock()
	if managed.info.Status == StatusCancelled {
		managed.scheduled = false
		managed.mu.Unlock()
		return true
	}
	managed.info.Status = StatusPending
	managed.info.StartedAt = nil
	managed.info.FinishedAt = nil
	managed.info.ExitCode = nil
	// A requeued job gets a fresh queue window; otherwise a stale deadline
	// would expire it the moment it returns to the queue (2026-09-28).
	queuedAt := time.Now().UTC()
	managed.info.QueuedAt = &queuedAt
	if m.config.QueueTimeout > 0 {
		deadline := queuedAt.Add(m.config.QueueTimeout)
		managed.info.DeadlineAt = &deadline
	} else {
		managed.info.DeadlineAt = nil
	}
	managed.info.Message = fmt.Sprintf("automatic recovery %d queued", attempt)
	managed.scheduled = false
	delete(managed.info.Metadata, backgroundMetaPID)
	delete(managed.info.Metadata, backgroundMetaProcessIdentity)
	delete(managed.info.Metadata, backgroundMetaNextRecoveryAt)
	managed.info.Metadata[backgroundMetaLaunchState] = launchStateQueued
	managed.info.Metadata[backgroundMetaProcessStarted] = false
	snapshot := managed.info
	managed.mu.Unlock()

	if !m.persistJobStateCAS(managed) {
		managed.mu.RLock()
		terminal := isTerminalStatus(managed.info.Status)
		managed.mu.RUnlock()
		if terminal {
			return true
		}
	}
	m.appendJobEvent(context.Background(), snapshot.ID, "recovery_queued", map[string]interface{}{
		"attempt": attempt,
		"reason":  strings.TrimSpace(reason),
	})
	m.notifyDispatcher()
	return true
}

func (m *Manager) resumeDetachedRecovery(managed *managedJob, reason string) bool {
	if m == nil || managed == nil {
		return false
	}
	managed.mu.Lock()
	attempt, attemptOK := intMetadataValue(managed.info.Metadata, backgroundMetaRecoveryAttempt)
	nextText, nextOK := stringMetadataValue(managed.info.Metadata, backgroundMetaNextRecoveryAt)
	nextRecoveryAt, parseErr := time.Parse(time.RFC3339Nano, nextText)
	if !attemptOK || attempt < 1 || !nextOK || parseErr != nil {
		managed.mu.Unlock()
		return false
	}
	delay := time.Until(nextRecoveryAt)
	if delay < 0 {
		delay = 0
	}
	managed.scheduled = true
	managed.info.Message = fmt.Sprintf("automatic recovery %d resumed; queued in %s", attempt, delay)
	snapshot := managed.info
	managed.mu.Unlock()

	if !m.persistJobStateCAS(managed) {
		managed.mu.RLock()
		terminal := isTerminalStatus(managed.info.Status)
		managed.mu.RUnlock()
		if terminal {
			return true
		}
	}
	m.appendJobEvent(context.Background(), snapshot.ID, "recovery_resumed", map[string]interface{}{
		"attempt":          attempt,
		"delay_ms":         delay.Milliseconds(),
		"next_recovery_at": nextRecoveryAt.Format(time.RFC3339Nano),
		"reason":           strings.TrimSpace(reason),
	})
	return m.waitAndQueueDetachedRecovery(managed, attempt, reason, delay)
}

func setDetachedWatchdogMetadata(metadata map[string]interface{}, state string, detectedAt time.Time) {
	if metadata == nil {
		return
	}
	metadata[backgroundMetaWatchdogState] = state
	metadata[backgroundMetaWatchdogCode] = detachedWatchdogErrorCode(state)
	metadata["watchdog_detected_at"] = detectedAt.Format(time.RFC3339Nano)
}

func detachedWatchdogErrorCode(state string) string {
	switch state {
	case watchdogStateStalled:
		return watchdogCodeProcessStalled
	case watchdogStateZombie:
		return watchdogCodeProcessZombie
	case watchdogStatePIDReused:
		return watchdogCodePIDReused
	default:
		return watchdogCodeProcessLost
	}
}

func (m *Manager) emitLogOutput(ctx context.Context, managed *managedJob) {
	if m == nil || managed == nil || strings.TrimSpace(managed.logPath) == "" {
		return
	}
	file, err := os.Open(managed.logPath)
	if err != nil {
		return
	}
	defer file.Close()

	managed.outputMu.Lock()
	defer managed.outputMu.Unlock()

	if _, err := file.Seek(managed.outputOffset, io.SeekStart); err != nil {
		return
	}

	buf := make([]byte, defaultOutputEventChunkBytes)
	for {
		n, readErr := file.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			start := managed.outputOffset
			next := start + int64(n)
			if managed.outputTerminal() {
				managed.recordLateOutput(n)
				managed.outputOffset = next
				continue
			}
			_, _ = managed.output.Write(chunk)
			managed.outputAbsorbedBytes += int64(n)
			managed.outputOffset = next
			m.appendJobEvent(ctx, managed.info.ID, "output", map[string]interface{}{
				"offset":      start,
				"next_offset": next,
				"size":        len(chunk),
				"stream":      "combined",
				"chunk":       string(chunk),
			})
		}
		if readErr != nil {
			break
		}
	}
}

type detachedLaunch struct {
	PID           int
	StatusPath    string
	RunnerPath    string
	HeartbeatPath string
}

func launchDetachedShell(command, cwd, logPath string) (*detachedLaunch, error) {
	return launchDetachedShellWithRuntime(nil, command, cwd, logPath)
}

func launchDetachedShellWithRuntime(runtime *runtimeexecutor.ShellRuntime, command, cwd, logPath string) (*detachedLaunch, error) {
	logPath = strings.TrimSpace(logPath)
	command = strings.TrimSpace(command)
	if logPath == "" || command == "" {
		return nil, &detachedLaunchError{err: fmt.Errorf("detached launch requires command and log path")}
	}
	if runtime != nil {
		if runtime.ResolveErr != nil {
			return nil, &detachedLaunchError{err: runtime.ResolveErr}
		}
		if strings.TrimSpace(runtime.Shell.Path) == "" {
			return nil, &detachedLaunchError{err: fmt.Errorf("%w: detached shell runtime has no executable", runtimeexecutor.ErrShellUnavailable)}
		}
	}
	statusPath := strings.TrimSuffix(logPath, filepath.Ext(logPath)) + ".status"
	runnerPath := strings.TrimSuffix(logPath, filepath.Ext(logPath))
	// One host decision drives both the runner format and the process that
	// starts it, so a Windows box on Git Bash gets a .sh runner hosted by bash
	// and never a .sh runner handed to PowerShell.
	hostShell, posixHost := detachedRunnerHostFor(runtime)
	commandShell := detachedShellForRuntime(runtime)
	if posixHost {
		// A sh runner can only host a POSIX command shell; the host decision is
		// the command decision in that case.
		commandShell = hostShell
	}
	runnerPath += detachedRunnerExtension(posixHost)
	delivery := runtimeexecutor.CurrentScriptDelivery()
	if runtime != nil {
		delivery = runtime.EffectiveDelivery()
	}

	if err := os.Remove(statusPath); err != nil && !os.IsNotExist(err) {
		return nil, &detachedLaunchError{err: err, retryable: true}
	}
	if err := writeDetachedRunner(runnerPath, commandShell, posixHost, command, cwd, logPath, statusPath, delivery); err != nil {
		return nil, &detachedLaunchError{err: err, retryable: true}
	}
	pid, err := startDetachedRunner(runnerPath, hostShell, posixHost, runtime)
	if err != nil {
		// Before a successful launch no job metadata points to this file.
		retryable := detachedRunnerStartRetryable(err)
		if retryable {
			_ = os.Remove(runnerPath)
		}
		return nil, &detachedLaunchError{err: err, retryable: retryable}
	}
	return &detachedLaunch{
		PID:           pid,
		StatusPath:    statusPath,
		RunnerPath:    runnerPath,
		HeartbeatPath: statusPath,
	}, nil
}

func detachedRunnerStartRetryable(err error) bool {
	if err == nil {
		return false
	}
	var exitErr *exec.ExitError
	if stderrors.As(err, &exitErr) {
		return false
	}
	var parseErr *strconv.NumError
	return !stderrors.As(err, &parseErr)
}

// detachedRunnerExtension picks the runner file extension for the chosen host.
func detachedRunnerExtension(posixHost bool) string {
	if posixHost {
		return ".sh"
	}
	return ".ps1"
}

func writeDetachedRunner(path string, shell runtimeexecutor.Shell, posixHost bool, command, cwd, logPath, statusPath string, delivery ...runtimeexecutor.ScriptDelivery) error {
	scriptDelivery := runtimeexecutor.CurrentScriptDelivery()
	if len(delivery) > 0 && delivery[0] != "" {
		scriptDelivery = delivery[0]
	}
	if posixHost {
		return writeUnixDetachedRunner(path, shell, command, cwd, logPath, statusPath, scriptDelivery)
	}
	return writeWindowsDetachedRunner(path, shell, command, cwd, logPath, statusPath, scriptDelivery)
}

// posixRunnerInvocation builds the argv and optional stdin payload the runner
// script uses to invoke the real shell.
//
// On Windows the executable path comes back as `C:\Program Files\Git\bin\
// bash.exe`, and it is about to be embedded in a *sh* line where it may be
// re-parsed by MSYS. Forward slashes are accepted by both the MSYS path
// converter and CreateProcess, so normalizing the first argv element removes a
// class of quoting/escaping surprises without touching the payload.
func posixRunnerInvocation(shell runtimeexecutor.Shell, command string, delivery ...runtimeexecutor.ScriptDelivery) ([]string, string) {
	scriptDelivery := runtimeexecutor.CurrentScriptDelivery()
	if len(delivery) > 0 && delivery[0] != "" {
		scriptDelivery = delivery[0]
	}
	argv, stdinScript := shell.DeriveExecInvocation(
		runtimeexecutor.WrapPowerShellExitCode(shell, command),
		scriptDelivery,
	)
	if runtime.GOOS == "windows" && len(argv) > 0 {
		argv[0] = filepath.ToSlash(argv[0])
	}
	return argv, stdinScript
}

func writeUnixDetachedRunner(path string, shell runtimeexecutor.Shell, command, cwd, logPath, statusPath string, delivery ...runtimeexecutor.ScriptDelivery) error {
	if runtime.GOOS == "windows" {
		// Every path embedded below reaches either a shell builtin (`cd`) or a
		// cygwin open()/CreateProcess pair, and `C:/...` is accepted by all of
		// them while `C:\...` depends on which converter sees it first.
		// Normalizing all of them here keeps the rule to one line instead of a
		// per-site judgement call. The caller's own copies stay untouched: the
		// manager reads the status file back with the original Windows form.
		cwd = filepath.ToSlash(cwd)
		logPath = filepath.ToSlash(logPath)
		statusPath = filepath.ToSlash(statusPath)
	}
	lines := []string{
		"#!/bin/sh",
		"set +e",
	}
	if strings.TrimSpace(cwd) != "" {
		lines = append(lines,
			fmt.Sprintf("if ! cd %s; then", shellQuote(cwd)),
			fmt.Sprintf("  printf 'failed to change directory: %%s\\n' %s >> %s 2>&1", shellQuote(cwd), shellQuote(logPath)),
			fmt.Sprintf("  printf \"%%s\" \"1\" > %s", shellQuote(statusPath)),
			"  exit 0",
			"fi",
		)
	}
	// Only one writer may own the file at a time. Start the heartbeat after
	// cd (its failure writes a final code directly) and join it before exit.
	lines = append(lines,
		fmt.Sprintf("heartbeat_path=%s", shellQuote(statusPath)),
		"printf 'running:0' > \"$heartbeat_path\"",
		"(tick=0; while sleep 1 && kill -0 $$ 2>/dev/null; do tick=$((tick+1)); printf 'running:%s' \"$tick\" > \"$heartbeat_path\"; done) &",
		"heartbeat_pid=$!",
		"trap 'kill \"$heartbeat_pid\" 2>/dev/null || true' EXIT",
	)
	argv, stdinScript := posixRunnerInvocation(shell, command, delivery...)
	commandLine := buildShellCommandLine(argv)
	if stdinScript == "" {
		lines = append(lines, fmt.Sprintf("%s >> %s 2>&1", commandLine, shellQuote(logPath)))
	} else {
		delimiter := posixHeredocDelimiter(stdinScript)
		lines = append(lines,
			fmt.Sprintf("%s >> %s 2>&1 <<'%s'", commandLine, shellQuote(logPath), delimiter),
			stdinScript,
			delimiter,
		)
	}
	lines = append(lines,
		`code=$?`,
		"kill \"$heartbeat_pid\" 2>/dev/null || true",
		"wait \"$heartbeat_pid\" 2>/dev/null || true",
		"trap - EXIT",
		fmt.Sprintf("printf \"%%s\" \"$code\" > %s", shellQuote(statusPath)),
	)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o755); err != nil {
		return err
	}
	return os.Chmod(path, 0o755)
}

func writeWindowsDetachedRunner(path string, shell runtimeexecutor.Shell, command, cwd, logPath, statusPath string, delivery ...runtimeexecutor.ScriptDelivery) error {
	content := buildWindowsDetachedRunnerContent(shell, command, cwd, logPath, statusPath, delivery...)
	// Windows PowerShell 5.1 decodes a BOM-less .ps1 using the active ANSI code
	// page. The runner embeds the user command as a PowerShell string, so a
	// non-ASCII command would corrupt before it reaches the temporary script.
	return os.WriteFile(path, append([]byte{0xEF, 0xBB, 0xBF}, content...), 0o644)
}

// posixRunnerHostArgv builds the argv used to start the sh runner with the
// POSIX shell itself. busybox-w32 exposes sh as an applet and therefore needs
// its `sh` prefix here too, just as DeriveExecArgs does for the inner command.
func posixRunnerHostArgv(shell runtimeexecutor.Shell, path string) []string {
	argv := make([]string, 0, len(shell.Prefix)+1)
	argv = append(argv, shell.Prefix...)
	argv = append(argv, filepath.ToSlash(path))
	return argv
}

// posixHeredocDelimiter picks a delimiter that does not occur in the script.
// The runner file is written by the runtime, not interpolated through a shell,
// so only the script content itself can terminate the here-doc early.
func posixHeredocDelimiter(script string) string {
	base := "__AICLI_SCRIPT_END__"
	delimiter := base
	for suffix := 1; strings.Contains(script, delimiter); suffix++ {
		delimiter = fmt.Sprintf("%s_%d__", base, suffix)
	}
	return delimiter
}

func startDetachedRunner(path string, shell runtimeexecutor.Shell, posixHost bool, runtimes ...*runtimeexecutor.ShellRuntime) (int, error) {
	var shellRuntime *runtimeexecutor.ShellRuntime
	if len(runtimes) > 0 {
		shellRuntime = runtimes[0]
	}
	env := os.Environ()
	if shellRuntime != nil {
		env = shellRuntime.ApplyEnv(env)
	} else {
		env = runtimeexecutor.ApplyShellEnvOverrides(env)
	}
	env = runtimeexecutor.NeutralizeConsoleStylingEnv(env)
	if runtime.GOOS == "windows" {
		if posixHost {
			// POSIX host: the runner is a plain sh script, so the shell that
			// speaks the same language starts it directly. No PowerShell process
			// is involved, which is what makes detaching work on Win7 boxes
			// without one. The script path is a single argv element (no shell
			// re-parsing here), and ToSlash keeps MSYS's path converter happy.
			//
			// Prefix matters: busybox-w32 exposes sh as an applet, so its argv
			// is `busybox.exe sh runner.sh`. Dropping the prefix would hand the
			// script to the applet dispatcher as if it were an applet name.
			return startDetachedProcess(shell.Path, posixRunnerHostArgv(shell, path), env)
		}
		launcher := windowsPowerShellHost()
		switch shell.Type {
		case runtimeexecutor.ShellTypePowerShell, runtimeexecutor.ShellTypePwsh:
			if strings.TrimSpace(shell.Path) != "" {
				launcher = shell.Path
			}
		}
		// Spawn the runner directly instead of bouncing through a per-job
		// `Start-Process` wrapper: the wrapper waited for a full PowerShell
		// cold start, measured at ~10-14s per job on a loaded machine, which
		// made the scheduler watchdog treat a slow launch as a stuck worker
		// (2026-09-29). exec.Cmd.Start returns as soon as the process exists.
		return startDetachedProcess(launcher, []string{
			"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", path,
		}, env)
	}
	script := fmt.Sprintf("if command -v setsid >/dev/null 2>&1; then setsid /bin/sh %s >/dev/null 2>&1 < /dev/null & echo $!; else nohup /bin/sh %s >/dev/null 2>&1 < /dev/null & echo $!; fi", shellQuote(path), shellQuote(path))
	launcher := exec.Command("/bin/sh", "-c", script)
	launcher.Env = env
	out, err := launcher.Output()
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

func readDetachedExitCode(path string) (int, bool) {
	return parseDetachedExitCode(readDetachedControl(path))
}

func readDetachedControl(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// Running tokens must never look like the bare integer exit status that
// older managers and runners use. An empty read can race a heartbeat write.
func parseDetachedExitCode(value string) (int, bool) {
	if value == "" || strings.HasPrefix(value, "running:") {
		return 0, false
	}
	code, err := strconv.Atoi(value)
	if err != nil {
		return 0, false
	}
	return code, true
}

func detachedPID(metadata map[string]interface{}) (int, bool) {
	return intMetadataValue(metadata, backgroundMetaPID)
}

func terminateProcess(pid int) error {
	return terminateRecordedProcess(pid, "")
}

func terminateManagedProcess(managed *managedJob, pid int) error {
	managed.mu.RLock()
	identity, _ := stringMetadataValue(managed.info.Metadata, backgroundMetaProcessIdentity)
	managed.mu.RUnlock()
	return terminateRecordedProcess(pid, identity)
}

// terminateJobProcess is the cancellation kill hook. It is a variable so tests
// can pin the ordering contract: the job must already be terminal when its
// process is killed, otherwise a racing wait path can finalize the job as
// "completed" with a signal exit code instead of "cancelled".
var terminateJobProcess = terminateRecordedProcess

func shellQuote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

func buildShellCommandLine(args []string) string {
	if len(args) == 0 {
		return ""
	}
	quoted := make([]string, 0, len(args))
	for _, arg := range args {
		quoted = append(quoted, shellQuote(arg))
	}
	return strings.Join(quoted, " ")
}

func buildWindowsDetachedRunnerContent(shell runtimeexecutor.Shell, command, cwd, logPath, statusPath string, delivery ...runtimeexecutor.ScriptDelivery) string {
	wrappedCommand := runtimeexecutor.WrapPowerShellExitCode(shell, command)
	commandArgs := shell.DeriveExecArgs(wrappedCommand, false)
	scriptFile := ""
	if shell.Type == runtimeexecutor.ShellTypePowerShell || shell.Type == runtimeexecutor.ShellTypePwsh {
		scriptDelivery := runtimeexecutor.CurrentScriptDelivery()
		if len(delivery) > 0 && delivery[0] != "" {
			scriptDelivery = delivery[0]
		}
		if argv, stdinScript := shell.DeriveExecInvocation(wrappedCommand, scriptDelivery); stdinScript != "" {
			// A detached runner cannot feed stdin to a child while also keeping
			// its own heartbeat alive. Write the script to a short temporary
			// .ps1 path and use -File instead of putting a huge -EncodedCommand
			// payload back onto the Windows command line.
			commandArgs = append([]string(nil), argv...)
			scriptFile = stdinScript
		}
	}
	// The detached runner starts a second PowerShell process for the user
	// command. Harden that child too, otherwise Git/Node output arrives as UTF-8
	// bytes and PowerShell's default GBK output encoding turns it into mojibake
	// before the log writer sees it.
	if scriptFile == "" {
		commandArgs = shellexec.HardenPowerShellArgs(commandArgs, shell, commandArgs[0])
	}
	quotedArgs := make([]string, 0, len(commandArgs)-1)
	if scriptFile == "" {
		for _, arg := range commandArgs[1:] {
			quotedArgs = append(quotedArgs, powershellQuote(arg))
		}
	}

	lines := []string{
		"$ErrorActionPreference = 'Stop'",
		// The runner captures the child PowerShell's stdout through a pipeline.
		// Decode that pipe as UTF-8 as well; hardening only the child would make
		// the child emit UTF-8 while this parent still reads it as GBK and writes
		// the already-mojibake string to the UTF-8 log.
		"[Console]::OutputEncoding=[System.Text.Encoding]::UTF8",
	}
	lines = append(lines, fmt.Sprintf("$shellPath = %s", powershellQuote(shell.Path)))
	lines = append(lines, "$shellScript = $null", "$shellScriptPath = $null")
	if scriptFile != "" {
		lines = append(lines,
			fmt.Sprintf("$shellScript = %s", powershellQuote(scriptFile)),
			"$shellArgs = @()",
		)
	} else {
		lines = append(lines, fmt.Sprintf("$shellArgs = @(%s)", strings.Join(quotedArgs, ", ")))
	}
	lines = append(lines,
		`$systemRoot = [Environment]::GetEnvironmentVariable('SystemRoot')`,
		`$env:PATH = "$systemRoot\System32\WindowsPowerShell\v1.0;$systemRoot\System32;$systemRoot;$env:PATH"`,
		fmt.Sprintf("$heartbeatPath = %s", powershellQuote(statusPath)),
		"[System.IO.File]::WriteAllText($heartbeatPath, 'running:0')",
		// New-Object instead of [Type]::new(): the latter is PowerShell 5+
		// syntax and the §7 Win7 fleet includes hosts without WMF 5.1
		// (2026-09-29).
		fmt.Sprintf("$writer = New-Object -TypeName System.IO.StreamWriter -ArgumentList %s, $true, (New-Object -TypeName System.Text.UTF8Encoding -ArgumentList $false)", powershellQuote(logPath)),
		"$scriptExitCode = 0",
		"$ownerPid = $PID",
		"$heartbeatBlock = {",
		"  param($path, $parentPid)",
		"  while ($null -ne (Get-Process -Id $parentPid -ErrorAction SilentlyContinue)) {",
		"    try { [System.IO.File]::WriteAllText([string]$path, ('running:' + [DateTimeOffset]::UtcNow.Ticks.ToString())) } catch {}",
		"    Start-Sleep -Milliseconds 500",
		"  }",
		"}",
		// Start-ThreadJob runs in-process and is ~4-6s cheaper than Start-Job
		// on a cold PowerShell host; that overhead used to sit between the
		// runner and the user command (2026-09-29). Windows PowerShell 5.1
		// has no ThreadJob module, so keep the Start-Job fallback.
		"$heartbeatJob = $null",
		"if (Get-Command Start-ThreadJob -ErrorAction SilentlyContinue) {",
		"  $heartbeatJob = Start-ThreadJob -ArgumentList $heartbeatPath, $ownerPid -ScriptBlock $heartbeatBlock",
		"} else {",
		"  $heartbeatJob = Start-Job -ArgumentList $heartbeatPath, $ownerPid -ScriptBlock $heartbeatBlock",
		"}",
		"try {",
	)
	if strings.TrimSpace(cwd) != "" {
		lines = append(lines, fmt.Sprintf("  Set-Location -LiteralPath %s", powershellQuote(cwd)))
	}
	if scriptFile != "" {
		lines = append(lines,
			"  $shellScriptPath = [System.IO.Path]::Combine([System.IO.Path]::GetTempPath(), ([System.IO.Path]::GetRandomFileName() + '.ps1'))",
			// Windows PowerShell 5.1 needs the BOM to decode a .ps1 as UTF-8.
			"  [System.IO.File]::WriteAllText($shellScriptPath, $shellScript, (New-Object System.Text.UTF8Encoding $true))",
			"  $shellArgs = @('-NoProfile', '-NonInteractive', '-File', $shellScriptPath)",
		)
	}
	lines = append(lines,
		"  & $shellPath @shellArgs 2>&1 | ForEach-Object { $writer.WriteLine($_) }",
		"  if ($null -ne $LASTEXITCODE) { $scriptExitCode = $LASTEXITCODE }",
		"} catch {",
		"  $writer.WriteLine($_.ToString())",
		"  $scriptExitCode = 1",
		"} finally {",
		// Stop/Remove-Job without -Force: -Force is PowerShell 3+ and these
		// hosts may still be on 2.0 (2026-09-29).
		"  if ($null -ne $heartbeatJob) {",
		"    Stop-Job -Job $heartbeatJob -ErrorAction SilentlyContinue",
		"    Remove-Job -Job $heartbeatJob -ErrorAction SilentlyContinue",
		"  }",
		"  if ($null -ne $shellScriptPath) { Remove-Item -LiteralPath $shellScriptPath -ErrorAction SilentlyContinue }",
		"  $writer.Dispose()",
		"}",
		fmt.Sprintf("[System.IO.File]::WriteAllText(%s, [string]$scriptExitCode, (New-Object System.Text.UTF8Encoding $false))", powershellQuote(statusPath)),
		"exit 0",
	)
	return strings.Join(lines, "\r\n") + "\r\n"
}

func powershellQuote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", "''") + "'"
}

func windowsPowerShellHost() string {
	if path, err := exec.LookPath("pwsh"); err == nil {
		return path
	}
	if path, err := exec.LookPath("powershell"); err == nil {
		return path
	}
	return "powershell"
}
