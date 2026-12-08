package runtimeapi

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
)

func TestSessionLeaseHeldByThisProcess(t *testing.T) {
	ctx := context.Background()
	store := runtimechat.NewInMemoryRuntimeStore(4)
	hostname, _ := os.Hostname()

	// A store with lease capability but no lease is not owned by this process.
	require.False(t, sessionLeaseHeldByThisProcess(ctx, store, "sess-unleased"))

	_, err := store.AcquireLease(ctx, runtimechat.LeaseRequest{
		SessionID: "sess-unleased", OwnerID: "test-owner", OwnerKind: "actor",
		PID: os.Getpid(), Hostname: hostname, TTL: time.Minute,
	})
	require.NoError(t, err)
	require.True(t, sessionLeaseHeldByThisProcess(ctx, store, "sess-unleased"))

	require.NoError(t, store.ReleaseLease(ctx, "sess-unleased", "test-owner"))
	require.False(t, sessionLeaseHeldByThisProcess(ctx, store, "sess-unleased"))
}
