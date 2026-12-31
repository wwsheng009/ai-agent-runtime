package toolbroker

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestBrokerRestoresSubagentControlSurface(t *testing.T) {
	for _, name := range []string{
		ToolSubagentSpawn,
		ToolSubagentList,
		ToolSubagentSend,
		ToolSubagentFollowup,
		ToolSubagentInput,
		ToolSubagentApprove,
		ToolSubagentAnswer,
		ToolSubagentWait,
		ToolSubagentEvents,
		ToolSubagentClose,
		ToolSubagentResume,
		ToolSubagentApplyWorktree,
		ToolSubagentDiscardWorktree,
		ToolSubagentInspectTask,
	} {
		require.True(t, brokerToolCanonicalSet[name], "%s must be classified as a broker tool", name)
	}
}

func TestBrokerSourceDefinitionsDoNotFilterSubagentTools(t *testing.T) {
	input := []types.ToolDefinition{
		{Name: ToolSubagentList},
		{Name: ToolSubagentEvents},
		{Name: ToolSubagentSend},
		{Name: ToolSubagentClose},
		{Name: ToolSubagentInspectTask},
	}
	filtered := withBrokerSourceDefinitions(input)
	require.Len(t, filtered, len(input))
}

func TestSupervisionDefinitionsExposeOnlySubagentAdvertisedNames(t *testing.T) {
	names := make(map[string]bool)
	for _, definition := range supervisionToolDefinitions() {
		names[definition.Name] = true
	}
	for _, want := range []string{ToolSubagentInspectTask} {
		require.True(t, names[want], "%s must be advertised", want)
	}
	for _, retired := range []string{"subagent_status", "subagent_ack_lifecycle", "subagent_control", "supervision_snapshot", "supervision_descendants", "read_agent_result"} {
		require.False(t, names[retired], "%s must not be advertised", retired)
	}
}

type surfaceSupervisionStub struct{}

func (surfaceSupervisionStub) ReadAgentResult(context.Context, string, ReadAgentResultArgs) (supervision.ReadResultPayload, error) {
	return supervision.ReadResultPayload{}, nil
}

func TestBrokerDefinitionsAdvertiseSubagentInspectWhenResultReaderWired(t *testing.T) {
	definitions := (&Broker{Supervision: surfaceSupervisionStub{}}).Definitions()
	names := make(map[string]bool, len(definitions))
	for _, definition := range definitions {
		names[definition.Name] = true
	}
	for _, want := range []string{ToolSubagentInspectTask} {
		require.True(t, names[want], "%s must be advertised when Supervision is wired", want)
	}
}

func TestBrokerDefinitionsAdvertiseCompleteSubagentSurfaceOnce(t *testing.T) {
	broker := &Broker{
		AgentSessions: waitSurfaceStub{},
		Supervision:   surfaceSupervisionStub{},
	}
	definitions := broker.Definitions()
	counts := make(map[string]int, len(definitions))
	for _, definition := range definitions {
		counts[definition.Name]++
	}
	for _, want := range []string{
		ToolSubagentSpawn,
		ToolSubagentList,
		ToolSubagentSend,
		ToolSubagentFollowup,
		ToolSubagentInput,
		ToolSubagentApprove,
		ToolSubagentAnswer,
		ToolSubagentWait,
		ToolSubagentEvents,
		ToolSubagentClose,
		ToolSubagentResume,
		ToolSubagentApplyWorktree,
		ToolSubagentDiscardWorktree,
		ToolSubagentInspectTask,
	} {
		require.Equalf(t, 1, counts[want], "%s must be advertised exactly once", want)
	}
	for _, retired := range []string{"subagent_status", "subagent_ack_lifecycle", "subagent_control", "supervision_snapshot", "supervision_descendants", "read_agent_result"} {
		require.Zero(t, counts[retired], "%s must not be advertised", retired)
	}
}

func TestExecuteToolCallAllowsSubagentInspect(t *testing.T) {
	broker := &Broker{Supervision: surfaceSupervisionStub{}}
	_, _, err := broker.ExecuteToolCall(context.Background(), "parent", types.ToolCall{
		ID:   "call-inspect",
		Name: ToolSubagentInspectTask,
		Args: map[string]interface{}{"id": "child-1"},
	})
	require.NoError(t, err)
}

type waitSurfaceStub struct {
	AgentSessionController
}

func (waitSurfaceStub) Wait(context.Context, WaitAgentArgs) (*AgentWaitResult, error) {
	return &AgentWaitResult{
		LatestSeq: 7,
		Mailbox: &agentcoord.WaitResult{
			Satisfied: true,
			Reason:    "satisfied",
		},
	}, nil
}

func TestSubagentWaitMetadataCarriesDeferredAck(t *testing.T) {
	broker := &Broker{AgentSessions: waitSurfaceStub{}}
	_, metadata, err := broker.ExecuteToolCall(context.Background(), "parent", types.ToolCall{
		ID:   "call-wait",
		Name: ToolSubagentWait,
		Args: map[string]interface{}{},
	})
	require.NoError(t, err)
	require.Equal(t, int64(7), metadata["mailbox_ack_seq"])
	require.Equal(t, "parent", metadata["mailbox_ack_session_id"])
	require.Equal(t, 64*1024, metadata[toolresult.MetadataModelVisibleBudgetKey])
}

type mailboxEventsSurfaceStub struct {
	AgentSessionController
	got WaitAgentArgs
}

func (s *mailboxEventsSurfaceStub) Wait(_ context.Context, args WaitAgentArgs) (*AgentWaitResult, error) {
	s.got = args
	return &AgentWaitResult{
		LatestSeq:    3,
		PendingCount: 1,
		Mailbox: &agentcoord.WaitResult{
			Satisfied: true,
			Messages: []agentmailbox.Message{{
				MessageID:       "report-1",
				ParentSessionID: "parent",
				TaskID:          "task-1",
				ChildID:         "child-1",
				Kind:            agentmailbox.KindTerminal,
				Status:          agentmailbox.StatusCompleted,
				Summary:         "implemented",
				Seq:             3,
			}},
		},
	}, nil
}

func TestParentMailboxWaitAndPreviewKeepJobOutputPrivate(t *testing.T) {
	ctx := t.Context()
	box := agentmailbox.NewMemoryStore()
	parent := agentcoord.NewParentCoordinator(box)
	report, _, err := box.Append(ctx, agentmailbox.Message{
		MessageID: "mail", ParentSessionID: "parent", TaskID: "job_1",
		Kind: agentmailbox.KindTerminal, Status: agentmailbox.StatusCompleted,
		Summary: "private command", ResultBody: "private stdout", DisplayName: "private title",
		ResultRef: "background_job:job_1", Partial: true,
	})
	require.NoError(t, err)
	for _, peek := range []bool{false, true} {
		result, err := ReadParentMailboxPage(ctx, parent, "parent", WaitAgentArgs{Peek: peek, MailboxPreview: peek})
		require.NoError(t, err)
		require.Equal(t, report.Seq, result.LatestSeq)
		require.Len(t, result.Mailbox.Messages, 1)
		message := result.Mailbox.Messages[0]
		require.Contains(t, message.Summary, "job_output job_id=job_1")
		require.NotContains(t, message.Summary, "private")
		require.Empty(t, message.DisplayName)
		require.Empty(t, message.ResultBody)
		require.False(t, message.Partial)
		preview := parentMailboxEventItems(*result.Mailbox)
		require.Empty(t, preview[0].Payload["result_body"])
	}
	stored, err := box.ReadAfter(ctx, "parent", agentmailbox.ConsumerParent, 0, 1)
	require.NoError(t, err)
	require.Equal(t, report, stored[0])
}

func TestSubagentEventsWithoutTargetReadsAgentMailboxOnly(t *testing.T) {
	stub := &mailboxEventsSurfaceStub{}
	broker := &Broker{AgentSessions: stub}
	result, metadata, err := broker.ExecuteToolCall(context.Background(), "parent", types.ToolCall{
		ID:   "call-events",
		Name: ToolSubagentEvents,
		Args: map[string]interface{}{},
	})
	require.NoError(t, err)
	require.True(t, stub.got.MailboxOnly)
	require.True(t, stub.got.MailboxPreview)
	require.True(t, stub.got.Peek)
	require.Nil(t, metadata["mailbox_ack_seq"], "events preview must not acknowledge the parent mailbox")
	payload, ok := result.(*AgentEventsResult)
	require.True(t, ok)
	require.Len(t, payload.Events, 1)
	require.Equal(t, parentMailboxEventType, payload.Events[0].Type)
	require.Equal(t, int64(3), payload.Events[0].Seq)
	require.Equal(t, int64(3), payload.Events[0].Payload["mailbox_seq"])
	require.Contains(t, payload.NextAction, "subagent_wait")
	require.Equal(t, true, metadata["read_only"])
}

type answerSurfaceStub struct {
	AgentSessionController
	gotSessionID  string
	gotQuestionID string
	gotAnswer     string
}

func (s *answerSurfaceStub) AnswerQuestion(_ context.Context, target, questionID, answer string) error {
	s.gotSessionID = target
	s.gotQuestionID = questionID
	s.gotAnswer = answer
	return nil
}

func TestSubagentAnswerDispatchesToController(t *testing.T) {
	stub := &answerSurfaceStub{}
	broker := &Broker{AgentSessions: stub}
	result, metadata, err := broker.ExecuteToolCall(context.Background(), "parent", types.ToolCall{
		ID:   "call-answer",
		Name: ToolSubagentAnswer,
		Args: map[string]interface{}{
			"id":          "child-1",
			"question_id": "attention:question-1",
			"answer":      "use staging",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "child-1", stub.gotSessionID)
	require.Equal(t, "question-1", stub.gotQuestionID)
	require.Equal(t, "use staging", stub.gotAnswer)
	require.Equal(t, true, metadata["accepted"])
	require.Equal(t, true, metadata["queued"])
	require.NotContains(t, metadata, "answered")
	payload, ok := result.(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "question-1", payload["question_id"])
	require.Equal(t, "signal_queued", payload["status"])
	require.Equal(t, AgentMailboxSignalAnswer, payload["signal"])
	require.Contains(t, payload["next_action"], "subagent_wait")
	require.NotContains(t, payload, "answered", "delivery must not claim the recipient applied the answer")
}

func TestSubagentWaitDefinitionIsMailboxOnly(t *testing.T) {
	definitions := (&Broker{AgentSessions: waitSurfaceStub{}}).Definitions()
	var wait *types.ToolDefinition
	for index := range definitions {
		if definitions[index].Name == ToolSubagentWait {
			wait = &definitions[index]
			break
		}
	}
	require.NotNil(t, wait)
	properties, ok := wait.Parameters["properties"].(map[string]interface{})
	require.True(t, ok)
	require.Contains(t, properties, "after_seq")
	require.Contains(t, properties, "timeout_ms")
	require.Contains(t, properties, "peek")
	require.NotContains(t, properties, "id")
	require.NotContains(t, properties, "ids")
	require.NotContains(t, properties, "session_ids")
	require.NotContains(t, wait.Description, "obligations")
}

// Only List is implemented: any attempt to close, resume, or otherwise manage a
// child through the embedded nil controller fails this read-only routing test.
type statusQuerySurfaceStub struct {
	AgentSessionController
	status      string
	calls       int
	gotParentID string
	gotArgs     ListAgentsArgs
}

func (s *statusQuerySurfaceStub) List(_ context.Context, parentID string, args ListAgentsArgs) (*AgentListResult, error) {
	s.calls++
	s.gotParentID = parentID
	s.gotArgs = args
	return &AgentListResult{
		Agents: []AgentStatusResult{{ID: "child-1", SessionID: "child-1", Status: s.status, Exists: true}},
		Count:  1,
	}, nil
}

func TestSubagentListQueriesStatusWithoutLifecycleCalls(t *testing.T) {
	for _, status := range []string{"running", "waiting_approval", "completed", "closed"} {
		t.Run(status, func(t *testing.T) {
			stub := &statusQuerySurfaceStub{status: status}
			broker := &Broker{AgentSessions: stub}
			result, metadata, err := broker.ExecuteToolCall(context.Background(), "parent", types.ToolCall{
				ID:   "call-status",
				Name: ToolSubagentList,
				Args: map[string]interface{}{"include_closed": true},
			})
			require.NoError(t, err)
			require.Equal(t, 1, stub.calls)
			require.Equal(t, "parent", stub.gotParentID)
			require.True(t, stub.gotArgs.IncludeClosed)
			payload, ok := result.(*AgentListResult)
			require.True(t, ok)
			require.Len(t, payload.Agents, 1)
			require.Equal(t, status, payload.Agents[0].Status)
			require.Equal(t, status, stub.status, "observing status must not change it")
			require.NotContains(t, metadata, "mailbox_ack_seq", "status queries do not consume terminal reports")
		})
	}
}
