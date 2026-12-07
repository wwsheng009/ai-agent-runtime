package supervision

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestTurnResumeConcurrentNudge(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "nudge-concurrent")
	for _, id := range []string{"batch-running", "batch-wait"} {
		_, err := store.UpdateBatch(ctx, id, -1, func(b *subagentbatch.SubagentBatch) {
			b.Status = subagentbatch.BatchCompleted
		})
		require.NoError(t, err)
	}
	var injected int32
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		InjectResume: func(_ context.Context, _ ResumeDelivery) error {
			atomic.AddInt32(&injected, 1)
			time.Sleep(10 * time.Millisecond)
			return nil
		},
	}}

	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := service.Nudge(ctx, park.SessionID, park.TurnID)
			require.NoError(t, err)
		}()
	}
	close(start)
	wg.Wait()
	require.Equal(t, int32(1), atomic.LoadInt32(&injected), "only one concurrent nudge may inject")

	loaded, found, err := store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusRunning, loaded.Status)
}
