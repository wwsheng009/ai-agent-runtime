package historyguard

import (
	"context"
	"errors"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
	"sync"
	"sync/atomic"
	"testing"
)

func TestSessionBudgetAdmission(t *testing.T) {
	for _, limits := range [][2]int{{80, 95}, {0, 95}} {
		var store memoryBudget
		ctx := WithBudgetStore(context.Background(), &store, "s")
		policy := agentconfig.SessionPolicy{AutoCompactAssistantTurnLimit: new(limits[0]), AutoCompactCallLimit: new(limits[1])}
		b := BudgetRequest{Provider: "p", Thread: "s", Policy: policy}
		n := limits[0]
		if n == 0 {
			n = limits[1]
		}
		for i := 1; i < n; i++ {
			a, err := b.Reserve(ctx, Send{Bytes: 10})
			if err != nil {
				t.Fatal(err)
			}
			if err = a.Finish(ctx, Outcome{Success: true}); err != nil {
				t.Fatal(err)
			}
			_ = a.Finish(ctx, Outcome{Success: true})
		}
		var wins atomic.Int32
		var winner *Attempt
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				a, err := b.Reserve(ctx, Send{})
				if err == nil {
					winner = a
					wins.Add(1)
				} else if !errors.Is(err, ErrBudgetBlocked) {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if wins.Load() != 1 {
			t.Fatal(wins.Load())
		}
		b.Progress.WindowID++
		if _, err := b.Reserve(ctx, Send{}); !errors.Is(err, ErrBudgetBlocked) {
			t.Fatal("window reset", err)
		}
		b.Thread = "new"
		if _, err := b.Reserve(ctx, Send{}); !errors.Is(err, ErrBudgetBlocked) {
			t.Fatal("uncommitted thread accepted", err)
		}
		if _, err := AdvanceBudget(store.raw, b.Progress, b.Thread); !errors.Is(err, ErrBudgetBlocked) {
			t.Fatal("rotated with in-flight request", err)
		}
		if err := winner.Finish(ctx, Outcome{Success: true}); err != nil {
			t.Fatal(err)
		}
		raw, err := AdvanceBudget(store.raw, b.Progress, b.Thread)
		if err != nil {
			t.Fatal(err)
		}
		store.raw = raw
		a, err := b.Reserve(ctx, Send{})
		if err != nil {
			t.Fatal(err)
		}
		_ = a.Finish(ctx, Outcome{NoOutput: true})
		snap, err := ReadMonitor(ctx, &store, "s")
		if err != nil || snap.Current.Generation != 2 || snap.Current.AssistantTurns != 0 || snap.Local.ModelAttempts != n+1 || len(snap.Rotations) != 1 {
			t.Fatalf("snapshot: %+v %v", snap, err)
		}
	}
}

type memoryBudget struct {
	mu  sync.Mutex
	raw []byte
}

func (m *memoryBudget) BudgetData(_ context.Context, _ string, update func([]byte) ([]byte, error)) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if update == nil {
		return m.raw, nil
	}
	data, err := update(m.raw)
	if err == nil {
		m.raw = data
	}
	return data, err
}
func TestSessionBudgetCacheCoverage(t *testing.T) {
	var c SessionTotals
	for _, u := range []*types.TokenUsage{{PromptTokens: 100, CacheReadTokens: 90, CacheReadReported: true}, {PromptTokens: 900, CacheReadReported: true}, {PromptTokens: 200}} {
		c.addUsage(u)
	}
	if c.CacheRead != 90 || c.ReportedInput != 1000 || c.CacheReports != 2 {
		t.Fatal(c)
	}
}
