package schedule

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// 立即执行（run now）语义
//
// 「立即执行」是一次**不改变排期**的手动触发：它只执行一次作业体，不推进
// Record.ScheduledAt、不改 Status、不写 DeliveryReceipt，也绝不调用 commit()。
// 因此它与排期推进天然正交：
//   - 定时到期仍按既有规则触发（手动执行不消耗下一次 occurrence）；
//   - 一次性任务手动执行后仍保持其原有目标（除非其目标已过期）；
//   - 幂等键带 run-now 前缀 + 启动时刻，与到期扫描的 occurrence 键不冲突。
//
// 与到期扫描的差异（有意为之）：
//   - 不 claim 任务租约：claim 属于「到期推进」的竞态保护，手动执行不做推进；
//   - 不做 misfire 判定、不做分组：每次手动执行只针对一个任务；
//   - 不做交付账本去重：手动执行必须每次真实发生（账本键为空）。

// NowRunStatus 是一次手动执行的受理状态。
type NowRunStatus string

const (
	// NowRunStarted 表示已受理并在后台开始执行。
	NowRunStarted NowRunStatus = "started"
	// NowRunRunning 表示同一任务已有一次手动执行在进行中（本次不重复执行）。
	NowRunRunning NowRunStatus = "running"
	// NowRunRejected 表示受理被拒绝（见 Code/Message）。
	NowRunRejected NowRunStatus = "rejected"
)

// NowRunResult 是「立即执行」的受理回执。执行本身在后台进行，结果落在
// schedule_job_runs 运行历史里；回执不代表执行成功。
type NowRunResult struct {
	ID      string       `json:"id"`
	Status  NowRunStatus `json:"status"`
	Code    Code         `json:"code,omitempty"`
	Message string       `json:"message,omitempty"`
	// TargetKind 回显执行上下文，便于前端说明「结果会回到哪里」。
	TargetKind TargetKind `json:"targetKind,omitempty"`
	// StartedAt 是受理时刻（UTC）。
	StartedAt time.Time `json:"startedAt"`
}

// NowRunner 是「立即执行一次」的执行入口（由调度领导者在任期内注册）。
//
// 必须由真正持有执行能力的调度运行时实现：drain-only 宿主运行时没有
// Executor，注册它会让手动执行静默失败，因此不注册即视为不支持。
type NowRunner interface {
	RunTaskNow(ctx context.Context, task Task) error
}

// SetNowRunner 注册/清除「立即执行」执行入口（nil = 当前进程不支持）。
func (s *Service) SetNowRunner(runner NowRunner) {
	s.nowMu.Lock()
	s.nowRunner = runner
	s.nowMu.Unlock()
}

// SetLogf 注入日志回调（当前用于后台手动执行的失败留痕）。
func (s *Service) SetLogf(logf func(format string, args ...any)) {
	s.nowMu.Lock()
	if logf == nil {
		logf = func(string, ...any) {}
	}
	s.logf = logf
	s.nowMu.Unlock()
}

func (s *Service) nowRunnerSnapshot() (NowRunner, func(format string, args ...any)) {
	s.nowMu.RLock()
	defer s.nowMu.RUnlock()
	logf := s.logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return s.nowRunner, logf
}

// RunNow 受理一次「立即执行」。任务归属校验与 Pause/Resume 同口径
// （会话型任务需要原会话或创建会话；非会话任务按不可猜的 ID 管理）。
//
// 受理成功后执行在后台进行：HTTP 面立即返回，避免长作业撑爆请求超时。
// 执行结果写入运行历史，不回投「成功」给调用方——回执只表示已受理。
func (s *Service) RunNow(sessionID, id string) (NowRunResult, error) {
	if s == nil || s.store == nil {
		return NowRunResult{}, inputError(CodeInternal, "schedule service is not configured")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return NowRunResult{}, inputError(CodeNotFound, "id is required")
	}
	current, ok, err := s.store.Get(id)
	if err != nil {
		return NowRunResult{}, err
	}
	if !ok || !taskOwnedBy(current, sessionID) {
		return NowRunResult{ID: id, Status: NowRunRejected, Code: taskAccessDeniedCode(current, sessionID),
			Message: "task not found for the current session"}, nil
	}
	runner, logf := s.nowRunnerSnapshot()
	if runner == nil {
		return NowRunResult{ID: id, Status: NowRunRejected, Code: CodeHeadlessExecutorUnavailable,
			Message:    "this process cannot execute jobs (no scheduler executor registered)",
			TargetKind: current.TargetKind}, nil
	}
	// 并发护栏：同一任务不允许两次手动执行同时进行（避免重复产出与重复历史）。
	// 到期扫描的 claim 与此无关——手动执行不做排期推进。
	if !s.beginManualRun(id) {
		return NowRunResult{ID: id, Status: NowRunRunning, Code: CodeInvalidState,
			Message:    "a manual run for this task is already in progress",
			TargetKind: current.TargetKind}, nil
	}
	startedAt := s.clock().UTC()
	result := NowRunResult{ID: id, Status: NowRunStarted, TargetKind: current.TargetKind, StartedAt: startedAt}
	// 后台执行：一次手动执行最长可达 embeddedTurnTimeout（10m），远超控制面
	// 写超时（30s）。执行结果只落运行历史，不让 HTTP 请求等待。
	go func(task Task) {
		defer s.endManualRun(task.Record.ID)
		ctx, cancel := context.WithTimeout(context.Background(), embeddedTurnTimeout)
		defer cancel()
		if err := runner.RunTaskNow(ctx, task); err != nil {
			logf("schedule: manual run of %s failed: %v", task.Record.ID, err)
		}
		s.emitChanged()
	}(current)
	return result, nil
}

// beginManualRun 标记某任务有一次手动执行在进行中；已在进行时返回 false。
func (s *Service) beginManualRun(id string) bool {
	s.manualRunMu.Lock()
	defer s.manualRunMu.Unlock()
	if s.manualRuns == nil {
		s.manualRuns = map[string]bool{}
	}
	if s.manualRuns[id] {
		return false
	}
	s.manualRuns[id] = true
	return true
}

// endManualRun 清除手动执行标记（执行结束或受理后异常退出）。
func (s *Service) endManualRun(id string) {
	s.manualRunMu.Lock()
	defer s.manualRunMu.Unlock()
	delete(s.manualRuns, id)
}

// RenderRunNowFraming 渲染一次手动执行的会话投递文本。
//
// 与 RenderReminderFraming 区分：手动执行不是「到点提醒」，措辞必须让模型
// 知道这是用户此刻主动触发的一次执行，且不代表排期已推进。
func RenderRunNowFraming(rec Record, now time.Time) string {
	payload := map[string]string{
		"schedule_id":    rec.ID,
		"trigger":        "run_now",
		"triggered_at":   now.UTC().Format(time.RFC3339Nano),
		"prompt":         rec.Prompt,
		"scheduled_at":   rec.ScheduledAt.UTC().Format(time.RFC3339Nano),
		"schedule_moved": "false",
	}
	if goal := strings.TrimSpace(rec.Goal); goal != "" {
		payload["goal"] = goal
	}
	encoded, _ := json.Marshal(payload)
	lines := []string{
		"[SCHEDULE MANUAL RUN]",
		"The user manually triggered this scheduled task to run NOW.",
		"This is not the scheduled occurrence: the task's schedule is unchanged.",
		"run_json: " + string(encoded),
	}
	if prompt := strings.TrimSpace(rec.Prompt); prompt != "" {
		lines = append(lines, "task_prompt:", prompt)
	}
	if plan := renderPlanSteps(rec.Plan); plan != "" {
		lines = append(lines, "task_plan:", plan)
	}
	return strings.Join(lines, "\n")
}

// renderPlanSteps 把计划步骤渲染成多行文本（跳过空白项）。
//
// Record.Plan 是 []string：手动执行只需要把步骤原样交给模型，
// 因此与到点投递保持同一渲染口径，不做额外编号。
func renderPlanSteps(plan []string) string {
	steps := make([]string, 0, len(plan))
	for _, step := range plan {
		if trimmed := strings.TrimSpace(step); trimmed != "" {
			steps = append(steps, trimmed)
		}
	}
	return strings.Join(steps, "\n")
}

// RunTaskNow 执行一次手动触发（同步；由 Service.RunNow 在后台调用）。
//
// 前置条件：Runtime 配置了 Executor（会话目标）或 HeadlessExecutor
// （workspace/headless 目标）。会话目标优先就近投递进原会话；投递不可用且
// 允许内嵌时，经租约仲裁器取会话租约后自跑一次 turn。
func (r *Runtime) RunTaskNow(ctx context.Context, task Task) error {
	if r == nil {
		return fmt.Errorf("schedule: runtime is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, embeddedTurnTimeout)
		defer cancel()
	}
	started := r.opts.Clock()
	if task.TargetKind == TargetSession {
		return r.runNowSession(ctx, task, started)
	}
	return r.runNowHeadless(ctx, task, started)
}

// runNowSession 把一次手动执行投递进原会话（或内嵌执行）。
func (r *Runtime) runNowSession(ctx context.Context, task Task, started time.Time) error {
	sessionID := strings.TrimSpace(task.SessionID)
	if sessionID == "" {
		return inputError(CodeSessionRequired, "session target without a session binding")
	}
	text := RenderRunNowFraming(task.Record, started)
	env := DeliveryEnvelope{SessionID: sessionID, Text: text}
	runStarted := r.opts.Clock()
	err := DeliverEnvelopeTo(ctx, r.opts.Deliverer, env)
	if err == nil {
		// 手动执行不推进排期：只落运行历史（键与到期 occurrence 隔离）。
		r.recordManualRun(task, runStarted, HeadlessTurnResult{SessionID: sessionID}, nil, r.opts.Clock())
		return nil
	}
	// 内嵌补位：与到期投递同一门（mode 允许 + Executor/Arbiter 齐备）。
	if r.tryEmbedded(sessionID, text) {
		r.recordManualRun(task, runStarted, HeadlessTurnResult{SessionID: sessionID}, nil, r.opts.Clock())
		return nil
	}
	finished := r.opts.Clock()
	r.recordManualRun(task, runStarted, HeadlessTurnResult{}, err, finished)
	if r.opts.FallbackToMailbox {
		if sqlStore, ok := r.opts.Store.(*SQLiteStore); ok {
			if perr := sqlStore.AppendPendingMessage(task.Record.ID, sessionID, text,
				"manual run delivery failed: "+err.Error(), r.opts.Clock()); perr != nil {
				r.opts.Logf("schedule: append pending for manual run %s: %v", task.Record.ID, perr)
			}
		}
	}
	return fmt.Errorf("deliver manual run to session %s: %w", sessionID, err)
}

// runNowHeadless 执行一次手动触发（workspace/headless 目标）。
func (r *Runtime) runNowHeadless(ctx context.Context, task Task, started time.Time) error {
	exec, ok := r.opts.Executor.(HeadlessExecutor)
	if !ok || exec == nil {
		r.recordManualRun(task, started, HeadlessTurnResult{}, fmt.Errorf("%s", missingHeadlessExecutorError),
			r.opts.Clock(), CodeHeadlessExecutorUnavailable)
		return fmt.Errorf("%s", missingHeadlessExecutorError)
	}
	runStarted := r.opts.Clock()
	result, err := exec.ExecuteHeadlessTurn(ctx, HeadlessTurnRequest{
		JobID:           task.Record.ID,
		Goal:            task.Record.Goal,
		Plan:            task.Record.Plan,
		Prompt:          task.Record.Prompt,
		Profile:         task.TargetProfile,
		Provider:        task.TargetProvider,
		Model:           task.TargetModel,
		ReasoningEffort: task.TargetReasoningEffort,
		Workspace:       task.TargetWorkspace,
		TargetKind:      task.TargetKind,
	})
	finished := r.opts.Clock()
	if finished.Before(runStarted) {
		finished = runStarted
	}
	r.recordManualRun(task, runStarted, result, err, finished)
	if err != nil {
		return err
	}
	// 结果回投创建者会话（与到期执行同一路径；best-effort）。
	r.deliverJobResult(task, result)
	return nil
}

// recordManualRun 落一条手动执行的运行历史。键前缀 manual-run 与到期扫描的
// occurrence/blocked 键区分，重复调用只会追加新的历史行（键含启动时刻）。
func (r *Runtime) recordManualRun(task Task, started time.Time, result HeadlessTurnResult, runErr error, finished time.Time, errorCodes ...Code) {
	key := "manual-run:" + task.Record.ID + ":" + started.UTC().Format(time.RFC3339Nano)
	r.recordJobRunWithKey(task, started, result, runErr, finished, key, errorCodes...)
}
