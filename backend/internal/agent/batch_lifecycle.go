package agent

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// BatchTerminalLifecycle is the host-neutral terminal projection emitted by a
// subagent_spawn_batch batch.  The agent package deliberately does not depend on
// supervision: hosts can translate this record into their own durable
// lifecycle/notification protocol.
type BatchTerminalLifecycle struct {
	// ExecutionID is the canonical lifecycle identity. For batch executions it
	// aliases BatchID; keeping both fields in the in-process contract makes the
	// parent/child relation explicit without adding a second durable identity.
	ExecutionID      string
	BatchID          string
	RootScopeID      string
	ParentSessionID  string
	ParentTurnID     string
	ParentEpisodeID  string
	ParentToolCallID string
	TraceID          string
	ExecutionMode    subagentbatch.ExecutionMode
	Status           subagentbatch.BatchStatus
	EventType        string
	SubjectVersion   int64
	TaskCount        int
	CompletedCount   int
	FailedCount      int
	CanceledCount    int
	TimedOutCount    int
	ErrorClass       string
	Error            string
}

// BatchLifecycleProjector persists a terminal batch transition in a host's
// lifecycle control plane. It is best-effort from the agent runtime's point of
// view: a projection error must not change the already durable child/batch
// result or prevent compatibility terminal delivery.
type BatchLifecycleProjector func(context.Context, BatchTerminalLifecycle) error

func (e BatchTerminalLifecycle) normalized() BatchTerminalLifecycle {
	e.BatchID = strings.TrimSpace(e.BatchID)
	e.ExecutionID = strings.TrimSpace(e.ExecutionID)
	if e.ExecutionID == "" {
		e.ExecutionID = e.BatchID
	}
	e.RootScopeID = strings.TrimSpace(e.RootScopeID)
	e.ParentSessionID = strings.TrimSpace(e.ParentSessionID)
	if e.RootScopeID == "" {
		e.RootScopeID = e.ParentSessionID
	}
	e.ParentTurnID = strings.TrimSpace(e.ParentTurnID)
	e.ParentToolCallID = strings.TrimSpace(e.ParentToolCallID)
	e.TraceID = strings.TrimSpace(e.TraceID)
	e.EventType = strings.TrimSpace(e.EventType)
	if e.EventType == "" && e.Status.Terminal() {
		e.EventType = batchTerminalEventType(e.Status)
	}
	if e.SubjectVersion <= 0 {
		e.SubjectVersion = 1
	}
	return e
}
