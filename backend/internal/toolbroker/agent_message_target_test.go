package toolbroker

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	runtimeerrors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestClassifyBrokerExecutionErrorBatchTargets(t *testing.T) {
	cases := []struct {
		name         string
		err          error
		wantSentinel error
		wantNextPart string
	}{
		{
			name:         "batch worker target",
			err:          AgentBatchTaskNotMessageableError(ToolSubagentSend, "subagent_archive_batch_1", "batch_1", "archive"),
			wantSentinel: ErrAgentBatchTaskNotMessageable,
			wantNextPart: "wait",
		},
		{
			name:         "raw batch id target",
			err:          AgentBatchIDNotSessionError("batch_1"),
			wantSentinel: ErrAgentBatchIDNotSession,
			wantNextPart: "use_task_or_child_id",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			classified := classifyBrokerExecutionError(ToolSubagentSend, tc.err)
			require.True(t, runtimeerrors.Is(classified, runtimeerrors.ErrToolInvalidArgs),
				"semantic target rejection must not be classified as TOOL_BROKER_FAILURE: %v", classified)
			require.True(t, errors.Is(classified, tc.wantSentinel), "sentinel must stay visible through the classified error")
			var runtimeErr *runtimeerrors.RuntimeError
			require.True(t, errors.As(classified, &runtimeErr))
			require.Contains(t, runtimeErr.Context["next_action"], tc.wantNextPart)
		})
	}
}

func TestResolveAgentMessageTargetArgRejectsConflicts(t *testing.T) {
	target, err := resolveAgentMessageTargetArg(ToolSubagentSend, map[string]interface{}{
		"id": "child-1",
	}, true)
	require.NoError(t, err)
	require.Equal(t, "child-1", target)

	target, err = resolveAgentMessageTargetArg(ToolSubagentSend, map[string]interface{}{
		"target": "child-1",
		"id":     "child-1",
	}, true)
	require.NoError(t, err, "identical aliases must remain accepted")
	require.Equal(t, "child-1", target)

	_, err = resolveAgentMessageTargetArg(ToolSubagentSend, map[string]interface{}{
		"target":     "child-1",
		"id":         "child-2",
		"session_id": "child-3",
	}, true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid arguments")
	require.Contains(t, err.Error(), "conflicting target fields")

	_, err = resolveAgentMessageTargetArg(ToolSubagentInput, map[string]interface{}{
		"id":         "child-1",
		"session_id": "child-2",
	}, true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "conflicting target fields")

	target, err = resolveAgentMessageTargetArg(ToolSubagentInput, map[string]interface{}{
		"target": "child-1",
	}, true)
	require.NoError(t, err)
	require.Equal(t, "child-1", target)
}

type conflictingTargetSurfaceStub struct {
	AgentSessionController
	called    bool
	inputArgs SendAgentInputArgs
}

func (s *conflictingTargetSurfaceStub) SendMessage(context.Context, string, AgentMessageArgs) (*AgentMessageResult, error) {
	s.called = true
	return &AgentMessageResult{}, nil
}

func (s *conflictingTargetSurfaceStub) SendInput(_ context.Context, args SendAgentInputArgs) (*AgentStatusResult, error) {
	s.called = true
	s.inputArgs = args
	return &AgentStatusResult{ID: args.ID}, nil
}

func (s *conflictingTargetSurfaceStub) Close(context.Context, string) (*AgentStatusResult, error) {
	s.called = true
	return &AgentStatusResult{}, nil
}

func (s *conflictingTargetSurfaceStub) ReadEvents(context.Context, ReadAgentEventsArgs) (*AgentEventsResult, error) {
	s.called = true
	return &AgentEventsResult{}, nil
}

func TestSubagentSendRejectsConflictingTargetsBeforeDispatch(t *testing.T) {
	stub := &conflictingTargetSurfaceStub{}
	broker := &Broker{AgentSessions: stub}
	_, _, err := broker.ExecuteToolCall(context.Background(), "parent", types.ToolCall{
		ID:   "call-conflict",
		Name: ToolSubagentSend,
		Args: map[string]interface{}{
			"target":  "child-1",
			"id":      "child-2",
			"message": "steer",
		},
	})
	require.Error(t, err)
	require.True(t, runtimeerrors.Is(err, runtimeerrors.ErrToolInvalidArgs), "got %v", err)
	require.Contains(t, err.Error(), "conflicting target fields")
	require.False(t, stub.called, "conflicting target arguments must be rejected before dispatch")
}

func TestSubagentInputAcceptsTargetAlias(t *testing.T) {
	stub := &conflictingTargetSurfaceStub{}
	broker := &Broker{AgentSessions: stub}
	_, _, err := broker.ExecuteToolCall(context.Background(), "parent", types.ToolCall{
		ID:   "call-input-target",
		Name: ToolSubagentInput,
		Args: map[string]interface{}{
			"target":  "child-1",
			"message": "steer now",
		},
	})
	require.NoError(t, err)
	require.True(t, stub.called)
	require.Equal(t, "child-1", stub.inputArgs.ID)
	require.Equal(t, "steer now", stub.inputArgs.Message)
}

func TestSubagentInputRejectsConflictingTargetAliasesBeforeDispatch(t *testing.T) {
	stub := &conflictingTargetSurfaceStub{}
	broker := &Broker{AgentSessions: stub}
	_, _, err := broker.ExecuteToolCall(context.Background(), "parent", types.ToolCall{
		ID:   "call-input-conflict",
		Name: ToolSubagentInput,
		Args: map[string]interface{}{
			"target":  "child-1",
			"id":      "child-2",
			"message": "steer",
		},
	})
	require.Error(t, err)
	require.True(t, runtimeerrors.Is(err, runtimeerrors.ErrToolInvalidArgs), "got %v", err)
	require.Contains(t, err.Error(), "conflicting target fields")
	require.False(t, stub.called)
}

func TestSubagentCloseRejectsConflictingTargetAliasesBeforeDispatch(t *testing.T) {
	stub := &conflictingTargetSurfaceStub{}
	broker := &Broker{AgentSessions: stub}
	_, _, err := broker.ExecuteToolCall(context.Background(), "parent", types.ToolCall{
		ID:   "call-close-conflict",
		Name: ToolSubagentClose,
		Args: map[string]interface{}{
			"id":       "batch-1",
			"batch_id": "batch-2",
		},
	})
	require.Error(t, err)
	require.True(t, runtimeerrors.Is(err, runtimeerrors.ErrToolInvalidArgs), "got %v", err)
	require.Contains(t, err.Error(), "conflicting target fields")
	require.False(t, stub.called, "conflicting close aliases must be rejected before dispatch")
}

func TestSubagentEventsRejectsConflictingTargetAliasesBeforeDispatch(t *testing.T) {
	stub := &conflictingTargetSurfaceStub{}
	broker := &Broker{AgentSessions: stub}
	_, _, err := broker.ExecuteToolCall(context.Background(), "parent", types.ToolCall{
		ID:   "call-events-conflict",
		Name: ToolSubagentEvents,
		Args: map[string]interface{}{
			"id":         "task-1",
			"session_id": "task-2",
		},
	})
	require.Error(t, err)
	require.True(t, runtimeerrors.Is(err, runtimeerrors.ErrToolInvalidArgs), "got %v", err)
	require.Contains(t, err.Error(), "conflicting target fields")
	require.False(t, stub.called, "conflicting events aliases must be rejected before dispatch")
}

func TestSubagentToolDescriptionsStateBatchBoundary(t *testing.T) {
	definitions := (&Broker{AgentSessions: waitSurfaceStub{}, Supervision: surfaceSupervisionStub{}}).Definitions()
	byName := make(map[string]string, len(definitions))
	for _, definition := range definitions {
		byName[definition.Name] = definition.Description
	}
	require.Contains(t, byName[ToolSubagentList], "messageable: true")
	require.Contains(t, byName[ToolSubagentList], "false while unbound")
	require.Contains(t, byName[ToolSubagentSend], "batch_id")
	require.Contains(t, byName[ToolSubagentSend], "materialized subagent_spawn_batch worker")
	require.Contains(t, byName[ToolSubagentSend], "no fake session is created")
	require.Contains(t, byName[ToolSubagentFollowup], "batch_id")
	require.Contains(t, byName[ToolSubagentInput], "batch_id")
	require.Contains(t, byName[ToolSubagentSpawn], "not a batch_id")
	require.Contains(t, byName[ToolSubagentWait], "takes no target id")
	require.Contains(t, byName[ToolSubagentWait], "ready_ids are mailbox task ids")
	require.Contains(t, byName[ToolSubagentClose], "batch_id requests close for the whole batch")
	require.Contains(t, byName[ToolSubagentResume], "materialized subagent_spawn_batch worker")
	require.Contains(t, byName[ToolSubagentApprove], "batch_id")
	require.Contains(t, byName[ToolSubagentAnswer], "batch_id")
	require.Contains(t, byName[ToolSubagentEvents], "Do not pass a batch_id")
	require.Contains(t, byName[ToolSubagentInspectTask], "Do not pass a batch_id")
	for _, name := range []string{
		ToolSubagentSend,
		ToolSubagentFollowup,
		ToolSubagentInput,
		ToolSubagentApprove,
		ToolSubagentAnswer,
		ToolSubagentResume,
	} {
		require.Contains(t, byName[name], "Required: target", "%s description must state the required target", name)
	}
	require.Contains(t, byName[ToolSubagentEvents], "With target")
	require.Contains(t, byName[ToolSubagentEvents], "Omit target")
	require.Contains(t, byName[ToolSubagentClose], "Required: target or batch_id")
}

func TestSubagentToolDescriptionsKeepLifecycleAtRecipient(t *testing.T) {
	for _, definition := range subagentSessionToolDefinitions() {
		require.NotContains(t, definition.Description, "parent-controlled", definition.Name)
		require.NotContains(t, definition.Description, "to converge", definition.Name)
		require.NotContains(t, definition.Description, "bounded wait", definition.Name)
		switch definition.Name {
		case ToolSubagentList:
			require.Contains(t, definition.Description, "query child status when needed")
			require.Contains(t, definition.Description, "never closes, resumes, or reconciles")
		case ToolSubagentSend:
			require.Contains(t, definition.Description, "may query status through read-only tools")
			require.Contains(t, definition.Description, "must not mutate the recipient lifecycle")
		case ToolSubagentFollowup, ToolSubagentInput, ToolSubagentClose, ToolSubagentResume:
			require.Contains(t, definition.Description, "receipt", definition.Name)
			require.Contains(t, definition.Description, "subagent_wait", definition.Name)
		case ToolSubagentWait:
			require.Contains(t, definition.Description, "without querying or closing each child")
			require.Contains(t, definition.Description, "attention are not terminal reports")
		}
	}
}

func TestSubagentSessionToolsAdvertiseCanonicalTarget(t *testing.T) {
	definitions := (&Broker{AgentSessions: waitSurfaceStub{}, Supervision: surfaceSupervisionStub{}}).Definitions()
	byName := make(map[string]types.ToolDefinition, len(definitions))
	for _, definition := range definitions {
		byName[definition.Name] = definition
	}
	for _, name := range []string{
		ToolSubagentSend,
		ToolSubagentFollowup,
		ToolSubagentInput,
		ToolSubagentApprove,
		ToolSubagentAnswer,
		ToolSubagentEvents,
		ToolSubagentClose,
		ToolSubagentResume,
		ToolSubagentApplyWorktree,
		ToolSubagentDiscardWorktree,
	} {
		definition, ok := byName[name]
		require.True(t, ok, "%s definition missing", name)
		properties, ok := definition.Parameters["properties"].(map[string]interface{})
		require.True(t, ok, "%s properties missing", name)
		require.Containsf(t, properties, "target", "%s must advertise canonical target", name)
		require.NotContainsf(t, properties, "id", "%s must not advertise legacy id alias", name)
		require.NotContainsf(t, properties, "session_id", "%s must not advertise legacy session_id alias", name)
	}
	for _, name := range []string{
		ToolSubagentSend,
		ToolSubagentFollowup,
		ToolSubagentInput,
		ToolSubagentApprove,
		ToolSubagentAnswer,
		ToolSubagentResume,
		ToolSubagentApplyWorktree,
		ToolSubagentDiscardWorktree,
	} {
		definition := byName[name]
		required, ok := definition.Parameters["required"].([]string)
		require.True(t, ok, "%s required must be []string", name)
		require.Containsf(t, required, "target", "%s must require target", name)
	}
	require.Contains(t, byName[ToolSubagentClose].Parameters, "anyOf")
	_, eventsHasRequired := byName[ToolSubagentEvents].Parameters["required"]
	require.False(t, eventsHasRequired, "subagent_events target must stay optional")
	inspect := byName[ToolSubagentInspectTask]
	properties, ok := inspect.Parameters["properties"].(map[string]interface{})
	require.True(t, ok)
	for _, key := range []string{"target", "task_id"} {
		require.Containsf(t, properties, key, "subagent_inspect_task must advertise %s", key)
	}
	for _, hidden := range []string{"id", "session_id", "child_session_id", "agent"} {
		require.NotContainsf(t, properties, hidden, "subagent_inspect_task must not advertise legacy alias %s", hidden)
	}
}
