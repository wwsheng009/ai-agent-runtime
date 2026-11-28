package schedule

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// countingRunner 记录被手动执行的次数，用于断言「立即执行」只触发一次。
type countingRunner struct {
	calls atomic.Int32
	gate  chan struct{}
	err   error
}

func (r *countingRunner) RunTaskNow(ctx context.Context, task Task) error {
	r.calls.Add(1)
	if r.gate != nil {
		<-r.gate
	}
	return r.err
}

func newRunNowService(t *testing.T, now time.Time) (*Service, *SQLiteStore) {
	t.Helper()
	store, err := NewMemoryStore()
	if err != nil {
		t.Fatalf("NewMemoryStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return NewService(store, func() time.Time { return now }), store
}

func TestRunNowWithoutRunnerIsRejected(t *testing.T) {
	now := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	svc, _ := newRunNowService(t, now)
	every := int64(300)
	rec, err := svc.Create("session-1", CreateRequest{Prompt: "ping", Title: "Ping", EverySeconds: &every}, OriginManual)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// 未注册 NowRunner（例如 drain-only 宿主）必须如实拒绝，而不是静默成功。
	result, err := svc.RunNow("session-1", rec.ID)
	if err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	if result.Status != NowRunRejected || result.Code != CodeHeadlessExecutorUnavailable {
		t.Fatalf("expected headless_executor_unavailable, got %+v", result)
	}
}

func TestRunNowDoesNotMoveSchedule(t *testing.T) {
	now := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	svc, store := newRunNowService(t, now)
	runner := &countingRunner{}
	svc.SetNowRunner(runner)
	every := int64(300)
	rec, err := svc.Create("session-1", CreateRequest{Prompt: "ping", Title: "Ping", EverySeconds: &every}, OriginManual)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	result, err := svc.RunNow("session-1", rec.ID)
	if err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	if result.Status != NowRunStarted {
		t.Fatalf("expected started, got %+v", result)
	}
	waitForCalls(t, runner, 1)

	// 设计红线：手动执行绝不推进排期、不改状态。
	after, ok, err := store.Get(rec.ID)
	if err != nil || !ok {
		t.Fatalf("Get: ok=%v err=%v", ok, err)
	}
	if !after.Record.ScheduledAt.Equal(rec.ScheduledAt) {
		t.Fatalf("scheduledAt moved: %v -> %v", rec.ScheduledAt, after.Record.ScheduledAt)
	}
	if after.Status != StatusActive {
		t.Fatalf("status changed: %v", after.Status)
	}
}

func TestRunNowRejectsConcurrentManualRun(t *testing.T) {
	now := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	svc, _ := newRunNowService(t, now)
	release := make(chan struct{})
	runner := &countingRunner{gate: release}
	svc.SetNowRunner(runner)
	every := int64(300)
	rec, err := svc.Create("session-1", CreateRequest{Prompt: "ping", Title: "Ping", EverySeconds: &every}, OriginManual)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	first, err := svc.RunNow("session-1", rec.ID)
	if err != nil || first.Status != NowRunStarted {
		t.Fatalf("first RunNow = %+v, err=%v", first, err)
	}
	waitForCalls(t, runner, 1)

	// 同任务重复手动执行：返回 running + invalid_state，不重复触发执行。
	second, err := svc.RunNow("session-1", rec.ID)
	if err != nil {
		t.Fatalf("second RunNow: %v", err)
	}
	if second.Status != NowRunRunning || second.Code != CodeInvalidState {
		t.Fatalf("expected running/invalid_state, got %+v", second)
	}
	if got := runner.calls.Load(); got != 1 {
		t.Fatalf("runner must be called once, got %d", got)
	}

	close(release)
	waitManualRunsDrained(t, svc, rec.ID)
}

func TestRunNowUnknownTaskIsRejected(t *testing.T) {
	now := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	svc, _ := newRunNowService(t, now)
	runner := &countingRunner{}
	svc.SetNowRunner(runner)

	result, err := svc.RunNow("session-1", "missing-id")
	if err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	if result.Status != NowRunRejected || result.Code != CodeNotFound {
		t.Fatalf("expected not_found, got %+v", result)
	}
	if got := runner.calls.Load(); got != 0 {
		t.Fatalf("runner must not be called, got %d", got)
	}
}

func TestRunNowFailureIsLoggedNotReturned(t *testing.T) {
	now := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	svc, _ := newRunNowService(t, now)
	runner := &countingRunner{err: errors.New("boom")}
	svc.SetNowRunner(runner)
	var mu sync.Mutex
	var logged int
	svc.SetLogf(func(string, ...any) {
		mu.Lock()
		logged++
		mu.Unlock()
	})
	every := int64(300)
	rec, err := svc.Create("session-1", CreateRequest{Prompt: "ping", Title: "Ping", EverySeconds: &every}, OriginManual)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// 执行失败不回吐给调用方：回执仍是 started（已受理），失败只落日志。
	result, err := svc.RunNow("session-1", rec.ID)
	if err != nil || result.Status != NowRunStarted {
		t.Fatalf("RunNow = %+v, err=%v", result, err)
	}
	waitForCalls(t, runner, 1)
	waitManualRunsDrained(t, svc, rec.ID)

	mu.Lock()
	defer mu.Unlock()
	if logged == 0 {
		t.Fatal("expected failure to be logged")
	}
}

func TestRenderRunNowFramingMarksScheduleUnmoved(t *testing.T) {
	now := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	rec := Record{
		ID:          "rec-1",
		Prompt:      "check repo",
		Plan:        []string{"git status", "  ", "summarize todos"},
		ScheduledAt: now.Add(time.Hour),
		Goal:        "keep main clean",
	}
	text := RenderRunNowFraming(rec, now)
	for _, want := range []string{
		"[SCHEDULE MANUAL RUN]",
		`"trigger":"run_now"`,
		`"schedule_moved":"false"`,
		"git status",
		"summarize todos",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("framing missing %q:\n%s", want, text)
		}
	}
	// 空步骤不应产生空行污染。
	if strings.Contains(text, "task_plan:\n\n") {
		t.Fatalf("blank plan step leaked into framing:\n%s", text)
	}
}

func waitForCalls(t *testing.T, runner *countingRunner, want int32) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if runner.calls.Load() >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("runner calls = %d, want >= %d", runner.calls.Load(), want)
}

func waitManualRunsDrained(t *testing.T, svc *Service, id string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		svc.manualRunMu.Lock()
		busy := svc.manualRuns[id]
		svc.manualRunMu.Unlock()
		if !busy {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("manual run for %s did not drain", id)
}
