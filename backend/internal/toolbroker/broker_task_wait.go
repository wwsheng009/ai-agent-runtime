package toolbroker

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	toolcoreoutput "github.com/wwsheng009/ai-agent-runtime/internal/toolcore/output"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
)

const (
	jobOutputBudget = toolcoreoutput.ShellOutputBudgetBytes
	// Leave room for process diagnostics. JSON escaping can still expand
	// the page, so check the encoded size before committing its cursor.
	jobOutputPageBytes = jobOutputBudget - 1024

	// taskOutputWaitDefaultMs 是 wait 模式默认长轮询上限：足够等一个中短任务的
	// 下一步输出，又明显小于常规 provider 请求超时。
	taskOutputWaitDefaultMs = 30_000
	// 边界收敛：太短等于没等，太长会挤占回合预算。
	taskOutputWaitMinMs = 1_000
	taskOutputWaitMaxMs = 120_000
	// 轮询间隔：后台输出落到文件/环形缓冲，250ms 足以覆盖追加感知延迟，
	// 又不会在等待期间制造明显 CPU 占用。
	taskOutputWaitInterval = 250 * time.Millisecond
)

func fitJobOutputPage(page *TaskOutputResult, limit int) error {
	_, err := page.FitOutputPage(limit, jobOutputBudget)
	return err
}

// WriteStdin returns the entire exchange. Only expose a complete JSON page
// and point job_output at the first byte not actually shown to the model.
func jobInputResult(handle string, exchange *background.TerminalReadResult) (map[string]any, map[string]any, error) {
	page := TaskOutputResult{
		JobID: handle, Status: exchange.Status, Output: exchange.Output,
		NextOffset: exchange.NextOffset, TotalOutputBytes: exchange.NextOffset,
		ExitCode: exchange.ExitCode, WaitCondition: exchange.WaitCondition, WaitedMs: exchange.WaitedMs,
	}
	if start := exchange.NextOffset - int64(len(exchange.Output)); start > exchange.Offset {
		page.OutputBaseOffset = start // ring eviction, not an intentional seek
	}
	// Reserve space for the exchange-only fields (including explicit nulls).
	if _, err := page.FitOutputPage(jobOutputPageBytes, jobOutputPageBytes); err != nil {
		return nil, nil, err
	}
	body := map[string]any{
		"job_id": handle, "status": page.Status, "output": page.Output,
		"next_offset": page.NextOffset, "total_output_bytes": page.TotalOutputBytes,
		"output_base_offset": page.OutputBaseOffset, "exit_code": page.ExitCode,
		"wait_condition": page.WaitCondition, "waited_ms": page.WaitedMs, "exited": exchange.Exited,
	}
	if page.NextOffset < page.TotalOutputBytes {
		body["next_action"] = "Read remaining output with job_output at next_offset before sending more input."
	}
	meta := map[string]any{
		toolresult.MetadataKey:                     toolresult.KindStructured,
		toolresult.MetadataModelVisibleBudgetKey:   jobOutputBudget,
		toolresult.MetadataSkipRenderTruncationKey: true,
		"job_id": exchange.JobID, "job_alias": handle, "status": page.Status,
		"job_output_start": exchange.Offset, "next_offset": page.NextOffset,
		"wait_condition": page.WaitCondition, "waited_ms": page.WaitedMs, "exited": exchange.Exited,
	}
	if page.ExitCode != nil {
		meta["job_exit_code"] = *page.ExitCode
	}
	return body, meta, nil
}

// wait 条件：调用方据此知道「为什么返回」，无需再猜是否该继续等。
const (
	taskOutputConditionImmediate = "immediate"
	taskOutputConditionOutput    = "output"
	taskOutputConditionExit      = "exit"
	taskOutputConditionTimeout   = "timeout"
)

func brokerTaskStringArg(args map[string]interface{}, key string) string {
	value, _ := args[key].(string)
	return strings.TrimSpace(value)
}

// jobIDValue prefers the real job id after a mutation and falls back to the
// resolved id when the manager returned no snapshot.
func jobIDValue(job *background.Job, fallback string) string {
	if job != nil && strings.TrimSpace(job.ID) != "" {
		return job.ID
	}
	return fallback
}

// effectiveTaskOutputWaitTimeout 归一化 timeout_ms：<=0 用默认值，超界收敛到边界，
// 保证任何一次等待都是有界的。
func effectiveTaskOutputWaitTimeout(timeoutMs int64) time.Duration {
	switch {
	case timeoutMs <= 0:
		return time.Duration(taskOutputWaitDefaultMs) * time.Millisecond
	case timeoutMs < taskOutputWaitMinMs:
		return time.Duration(taskOutputWaitMinMs) * time.Millisecond
	case timeoutMs > taskOutputWaitMaxMs:
		return time.Duration(taskOutputWaitMaxMs) * time.Millisecond
	default:
		return time.Duration(timeoutMs) * time.Millisecond
	}
}

// readTaskOutputWithWait 实现 task_output 的 wait 语义：
//   - none：立即返回；
//   - output：等到有新输出（offset 之后有字节）或 job 进入终态；
//   - exit：只等到 job 进入终态。
//
// 超时不是错误：返回 timeout 条件与最后一次读取到的状态，模型可据此决定再次
// 等待（继续 offset 增量）还是先做别的事。调用方应优先使用 wait 而不是反复
// 轮询，避免 polling guard 软刹车与多余回合。
func (b *Broker) readTaskOutputWithWait(ctx context.Context, jobID string, offset int64, limit int, waitMode string, timeoutMs int64) (background.TaskOutputResult, string, int64, error) {
	startedAt := time.Now()
	if limit <= 0 || limit > jobOutputPageBytes {
		limit = jobOutputPageBytes
	}
	if waitMode != "none" && b != nil && b.Background != nil {
		b.Background.BeginOutputWait(jobID)
		defer b.Background.EndOutputWait(jobID)
	}
	read := func() (background.TaskOutputResult, error) {
		result, err := b.Background.ReadOutput(ctx, background.TaskOutputArgs{JobID: jobID, Offset: offset, Limit: max(limit, 2*utf8.UTFMax)})
		// wait=output should not wake up on an incomplete character.
		result.CompleteOutput(limit)
		return result, err
	}
	match := func(result background.TaskOutputResult) string {
		if background.IsTerminalStatus(background.JobStatus(strings.TrimSpace(result.Status))) {
			return taskOutputConditionExit
		}
		if waitMode == "output" && (result.NextOffset > offset || strings.TrimSpace(result.Output) != "") {
			return taskOutputConditionOutput
		}
		return ""
	}

	result, err := read()
	if err != nil {
		return result, "", 0, err
	}
	if waitMode == "none" {
		return result, taskOutputConditionImmediate, 0, nil
	}
	if condition := match(result); condition != "" {
		return result, condition, time.Since(startedAt).Milliseconds(), nil
	}

	deadline := time.Now().Add(effectiveTaskOutputWaitTimeout(timeoutMs))
	ticker := time.NewTicker(taskOutputWaitInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return result, "", time.Since(startedAt).Milliseconds(), ctx.Err()
		case <-ticker.C:
			result, err = read()
			if err != nil {
				return result, "", time.Since(startedAt).Milliseconds(), err
			}
			if condition := match(result); condition != "" {
				return result, condition, time.Since(startedAt).Milliseconds(), nil
			}
			if time.Now().After(deadline) {
				return result, taskOutputConditionTimeout, time.Since(startedAt).Milliseconds(), nil
			}
		}
	}
}
