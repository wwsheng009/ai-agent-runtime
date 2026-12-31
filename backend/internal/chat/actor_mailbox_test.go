package chat

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func newMailboxTestActor(t *testing.T, storage SessionStorage) (*SessionActor, *agentmailbox.MemoryStore, *InMemoryRuntimeStore) {
	t.Helper()
	session := NewSession("mailbox-test")
	require.NoError(t, storage.Save(t.Context(), session))
	provider := &runMetaSequenceProvider{name: "mailbox-test"}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: provider.Name()})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	parent := agent.NewAgentWithLLM(&agent.Config{Name: "parent", Model: provider.Name(), MaxSteps: 3}, nil, runtime)
	mailbox := agentmailbox.NewMemoryStore()
	coordinator := agentcoord.NewParentCoordinator(mailbox)
	coordinator.Required = mailbox.ListRequiredTasks
	parent.SetParentCoordinator(coordinator)
	states := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{Agent: parent, LLMRuntime: runtime, SessionStore: storage, StateStore: states, EventStore: states})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)
	return actor, mailbox, states
}

func appendMailboxTestReport(t *testing.T, mailbox *agentmailbox.MemoryStore, sessionID, turnID, taskID string) {
	t.Helper()
	appendMailboxTestReportStatus(t, mailbox, sessionID, turnID, taskID, agentmailbox.StatusCompleted, "done "+taskID, "")
}

func appendMailboxTestReportStatus(t *testing.T, mailbox *agentmailbox.MemoryStore, sessionID, turnID, taskID string, status agentmailbox.Status, summary, errorClass string) {
	t.Helper()
	_, _, err := mailbox.Append(t.Context(), agentmailbox.Message{
		ParentSessionID: sessionID, OriginTurnID: turnID, TaskID: taskID, ChildID: taskID,
		MessageID: "report-" + taskID, Kind: agentmailbox.KindTerminal, Status: status,
		Summary: summary, ErrorClass: errorClass, CreatedAt: time.Now().UTC(),
	})
	require.NoError(t, err)
}

func TestMailboxParentToolIdentityIsScopedToResumableTurn(t *testing.T) {
	actor, _, _ := newMailboxTestActor(t, NewInMemoryStorage())
	ctx := toolctx.WithSessionID(t.Context(), actor.id)
	bound := actor.withParentToolIdentity(ctx, "turn", "episode")
	require.True(t, toolctx.HasJobMailbox(bound, actor.id))
	require.Equal(t, agent.TurnIDFromContext(bound), toolctx.TurnID(bound))
	require.Equal(t, agent.EpisodeIDFromContext(bound), toolctx.EpisodeID(bound))
	require.False(t, toolctx.HasJobMailbox(toolctx.WithSessionID(bound, "child"), "child"))
	require.False(t, toolctx.HasJobMailbox(toolctx.WithEpisodeID(bound, "other"), actor.id))
	require.False(t, toolctx.HasJobMailbox(actor.withParentToolIdentity(ctx, "turn", ""), actor.id))
	actor.agent.SetParentCoordinator(nil)
	require.False(t, toolctx.HasJobMailbox(actor.withParentToolIdentity(ctx, "turn", "episode"), actor.id))
}

func TestMailboxAttentionPublishesOnlyOnWaitingTransition(t *testing.T) {
	actor, _, states := newMailboxTestActor(t, NewInMemoryStorage())
	ctx := t.Context()
	require.NoError(t, actor.updateState(ctx, func(state *RuntimeState) error {
		state.CurrentTurnID = "parked"
		state.CurrentEpisodeID = "episode"
		state.TurnPhase = ParentTurnPhaseWaiting
		state.PendingQuestion = &UserQuestionRequest{ID: "question"}
		return nil
	}))
	actor.mailboxAttention(ctx, "parked")
	require.Equal(t, ParentTurnPhaseWaiting, actor.State().TurnPhase)
	require.NoError(t, actor.updateState(ctx, func(state *RuntimeState) error {
		state.PendingQuestion = nil
		return nil
	}))
	actor.mailboxAttention(ctx, "previous")
	require.Equal(t, ParentTurnPhaseWaiting, actor.State().TurnPhase)
	actor.mailboxAttention(ctx, "parked")
	actor.mailboxAttention(ctx, "parked")
	require.Equal(t, ParentTurnPhaseAttention, actor.State().TurnPhase)
	events, err := states.ListEvents(ctx, actor.id, 0, 64)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, "parent.turn.attention_required", events[0].Type)
	require.Equal(t, "parked", events[0].Payload["turn_id"])
	require.Equal(t, "episode", events[0].Payload["episode_id"])
	require.Equal(t, "attention_required", events[0].Payload["turn_phase"])
	require.Equal(t, false, events[0].Payload["final"])
	require.Equal(t, "mailbox_resume_unavailable", events[0].Payload["reason"])
}

func TestMailboxForegroundActorUsesFreshRequestedTurnID(t *testing.T) {
	store := newTestSQLiteSessionStorage(t, nil)
	actor, _, _ := newMailboxTestActor(t, store)
	ctx := agent.WithTurnID(t.Context(), "turn_requested")
	var selected string
	option := SubmitPromptOption{TurnIDSelected: func(turnID string) { selected = turnID }}
	first, err := actor.SubmitPrompt(ctx, "review", nil, option)
	require.NoError(t, err)
	require.Equal(t, "turn_requested", selected)
	require.Equal(t, selected, first.TurnID)
	require.Equal(t, selected, actor.State().FinalizedTurnID)
	second, err := actor.SubmitPrompt(ctx, "review again", nil, option)
	require.NoError(t, err)
	require.NotEqual(t, first.TurnID, second.TurnID)
	require.Equal(t, selected, second.TurnID)
	third, err := actor.SubmitPrompt(agent.WithTurnID(t.Context(), "outer-turn"), "different caller", nil)
	require.NoError(t, err)
	require.NotEqual(t, "outer-turn", third.TurnID)
}

func TestMailboxCommitAfterNonUTF8ShellOutput(t *testing.T) {
	ctx := t.Context()
	store := newTestSQLiteSessionStorage(t, nil)
	session := NewSession("mailbox-shell")
	session.AddMessage(*types.NewUserMessage("check"))
	require.NoError(t, store.Save(ctx, session))
	actor := &SessionActor{sessionStore: store}
	identity := agent.NewBuilderIdentity("turn")
	builder := agent.NewMessageBuilderWithIdentity(session.GetMessages(), identity)
	builder.AppendToolResults([]types.ToolCall{{ID: "shell", Name: "shell"}}, []agent.ToolResultPayload{
		{ToolCallID: "shell", Content: "输出\xff\xfe\xe4\xb8 OK"},
	})
	reminder := agent.NewSystemReminderMessage(agent.SystemReminder{Kind: "child_mailbox", Body: "two reports", Durable: true})
	reminder.Metadata.Set("mailbox_seq", "2")
	identity.GrantMessage(reminder)
	builder.Add(*reminder)
	commit := actor.historyCheckpointLoopConfig(nil, nil, session).CommitDurableTranscript
	require.NoError(t, commit(ctx, builder.Messages()))
	rows, err := store.transcriptTail(ctx, session.ID, 2)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, "输出���� OK", rows[0].Content)
	require.Equal(t, builder.Messages()[1].Content, rows[0].Content)
	require.Equal(t, reminder.Content, rows[1].Content)
	require.Equal(t, "2", rows[1].Metadata.GetString("mailbox_seq", ""))
}

func TestMailboxCommitFailureDoesNotFinalize(t *testing.T) {
	actor, mailbox, states := newMailboxTestActor(t, NewInMemoryStorage())
	appendMailboxTestReport(t, mailbox, actor.id, "prior", "child")
	_, err := actor.SubmitPrompt(t.Context(), "read reports", nil)
	require.ErrorIs(t, err, errMailboxTranscriptCommit)
	state := actor.State()
	require.Equal(t, ParentTurnPhaseAttention, state.TurnPhase)
	require.Empty(t, state.FinalizedTurnID)
	cursor, err := mailbox.Cursor(t.Context(), actor.id, agentmailbox.ConsumerParent)
	require.NoError(t, err)
	require.Zero(t, cursor)
	events, err := states.ListEvents(t.Context(), actor.id, 0, 64)
	require.NoError(t, err)
	for _, event := range events {
		require.NotEqual(t, "parent.turn.finalized", event.Type)
	}
}

func TestCommitDurableTranscriptRestoresSessionAfterUpdateFailure(t *testing.T) {
	storage := newTestSQLiteSessionStorage(t, nil)
	actor, _, _ := newMailboxTestActor(t, storage)
	session, err := storage.Load(t.Context(), actor.id)
	require.NoError(t, err)

	// Simulate a builder that is ahead of the durable session. A failed Update
	// must not leave this incremental prompt in the live session, otherwise the
	// actor's final persist can append it after the mailbox reminder and create
	// a duplicate user turn.
	session.AddMessage(*types.NewUserMessage("uncommitted live prompt"))
	messages := session.GetMessages()
	actor.sessionStore = &failingUpdateStorage{SQLiteSessionStorage: storage}

	commit := actor.historyCheckpointLoopConfig(nil, nil, session).CommitDurableTranscript
	require.NotNil(t, commit)
	err = commit(t.Context(), messages)
	require.ErrorIs(t, err, errMailboxTranscriptCommit)
	require.Empty(t, session.History, "failed commit must restore the durable projection")
}

func TestMailboxPassiveWakeWithStaggeredReports(t *testing.T) {
	store := newTestSQLiteSessionStorage(t, nil)
	actor, mailbox, states := newMailboxTestActor(t, store)
	actor.agent.ParentCoordinator().Required = func(context.Context, string, string) ([]string, error) {
		return []string{"fast", "slow"}, nil
	}
	ctx := t.Context()
	result, err := actor.SubmitPrompt(ctx, "dispatch", nil)
	require.NoError(t, err)
	require.True(t, result.WaitingForMailbox)
	for index, task := range []string{"fast", "slow"} {
		appendMailboxTestReport(t, mailbox, actor.id, result.TurnID, task)
		actor.notifyMailboxWake(team.MailMessage{Kind: string(agentmailbox.KindTerminal)})
		require.Eventually(t, func() bool {
			cursor, err := mailbox.Cursor(ctx, actor.id, agentmailbox.ConsumerParent)
			return err == nil && cursor == int64(index+1) && actor.activeRunTurnID() == ""
		}, 5*time.Second, 10*time.Millisecond)
		state := actor.State()
		if task == "fast" {
			require.Equal(t, ParentTurnPhaseWaiting, state.TurnPhase)
			require.Empty(t, state.FinalizedTurnID)
		} else {
			require.Equal(t, result.TurnID, state.FinalizedTurnID)
		}
	}
	rows, err := store.transcriptTail(ctx, actor.id, 32)
	require.NoError(t, err)
	var reminders []string
	for _, row := range rows {
		if seq := row.Metadata.GetString("mailbox_seq", ""); seq != "" {
			reminders = append(reminders, seq)
			require.Equal(t, result.TurnID, types.TurnID(row))
			if seq == "2" {
				require.NotContains(t, row.Content, "task=fast")
			}
		}
	}
	require.Equal(t, []string{"1", "2"}, reminders)
	events, err := states.ListEvents(ctx, actor.id, 0, 64)
	require.NoError(t, err)
	var phases []string
	for _, event := range events {
		if event.Type == EventSessionEnd {
			phases = append(phases, event.Payload["turn_phase"].(string))
		}
	}
	require.Equal(t, []string{"waiting", "waiting", "finalized"}, phases)
}

func TestMailboxPromotedShellWakesWithDurableProgressWithoutTerminal(t *testing.T) {
	ctx := t.Context()
	store := newTestSQLiteSessionStorage(t, nil)
	actor, mailbox, states := newMailboxTestActor(t, store)
	now := time.Now().UTC()
	deadline := now.Add(4 * time.Minute)
	coordinator := actor.agent.ParentCoordinator()
	coordinator.RequiredJobs = func(context.Context, string, string) ([]agentcoord.RequiredJob, error) {
		return []agentcoord.RequiredJob{{
			ID: "job_slow", Status: "running", CommandName: "du",
			StartedAt: now.Add(-time.Minute), WaitUntil: deadline,
		}}, nil
	}
	coordinator.Now = func() time.Time { return deadline }
	result, err := actor.SubmitPrompt(ctx, "check disk", nil)
	require.NoError(t, err)
	require.True(t, result.WaitingForMailbox)
	require.Eventually(t, func() bool {
		return actor.State().FinalizedTurnID == result.TurnID && actor.activeRunTurnID() == ""
	}, 5*time.Second, 10*time.Millisecond)

	page, err := mailbox.ReadAfter(ctx, actor.id, agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Equal(t, agentmailbox.KindProgress, page[0].Kind)
	require.Equal(t, agentmailbox.StatusRunning, page[0].Status)
	require.Equal(t, result.TurnID, page[0].OriginTurnID)
	cursor, err := coordinator.Cursor(ctx, actor.id)
	require.NoError(t, err)
	require.Equal(t, page[0].Seq, cursor)
	rows, err := store.transcriptTail(ctx, actor.id, 32)
	require.NoError(t, err)
	var reminders []string
	for _, row := range rows {
		if row.Metadata.GetString("mailbox_seq", "") != "" {
			require.Equal(t, result.TurnID, types.TurnID(row))
			require.Equal(t, "developer", row.Role)
			require.Equal(t, types.InstructionSourceBackgroundJob, types.InstructionSourceOf(row))
			reminders = append(reminders, row.Content)
		}
	}
	require.Len(t, reminders, 1)
	require.Contains(t, reminders[0], "job_id=job_slow status=running")
	require.NotContains(t, reminders[0], "[Child mailbox]")
	require.Contains(t, reminders[0], "not canceled")

	events, err := states.ListEvents(ctx, actor.id, 0, 64)
	require.NoError(t, err)
	var phases []string
	for _, event := range events {
		switch event.Type {
		case "parent.turn.waiting":
			require.Equal(t, "background_job_pending", event.Payload["reason"])
			require.Equal(t, "job_slow", event.Payload["job_id"])
			require.Equal(t, "du", event.Payload["command_name"])
			require.Equal(t, "running", event.Payload["job_status"])
			require.Equal(t, deadline.Format(time.RFC3339Nano), event.Payload["shell_wait_until"])
			require.GreaterOrEqual(t, event.Payload["elapsed_ms"].(int64), int64(60000))
		case EventSessionEnd:
			phases = append(phases, event.Payload["turn_phase"].(string))
		}
	}
	require.Equal(t, []string{"waiting", "finalized"}, phases)
}

func TestMailboxWaitingWaitsForRequiredChildrenWithoutWallClockTimeout(t *testing.T) {
	store := newTestSQLiteSessionStorage(t, nil)
	actor, mailbox, _ := newMailboxTestActor(t, store)
	actor.agent.ParentCoordinator().Required = func(context.Context, string, string) ([]string, error) {
		return []string{"child-a", "child-b"}, nil
	}
	result, err := actor.SubmitPrompt(t.Context(), "dispatch", nil)
	require.NoError(t, err)
	require.True(t, result.WaitingForMailbox)
	require.Equal(t, ParentTurnPhaseWaiting, actor.State().TurnPhase)

	// Simulate a turn that has been parked far beyond the old fixed timeout.
	// Pending required children must keep the turn waiting based on mailbox
	// state rather than elapsed wall-clock time.
	backdateWaitingState := func() {
		require.NoError(t, actor.updateState(t.Context(), func(state *RuntimeState) error {
			state.UpdatedAt = time.Now().UTC().Add(-2 * time.Hour)
			return nil
		}))
	}
	backdateWaitingState()
	require.Never(t, func() bool {
		return actor.State().TurnPhase != ParentTurnPhaseWaiting
	}, 800*time.Millisecond, 50*time.Millisecond)

	// A failed child outcome is still a terminal mailbox report and must wake
	// the parent to consume it; the other child keeps the turn waiting.
	appendMailboxTestReportStatus(t, mailbox, actor.id, result.TurnID, "child-a",
		agentmailbox.StatusFailed, "child-a failed", "child_failed")
	actor.notifyMailboxWake(team.MailMessage{Kind: string(agentmailbox.KindTerminal)})
	require.Eventually(t, func() bool {
		cursor, err := mailbox.Cursor(t.Context(), actor.id, agentmailbox.ConsumerParent)
		return err == nil && cursor == 1 && actor.activeRunTurnID() == "" &&
			actor.State().TurnPhase == ParentTurnPhaseWaiting
	}, 5*time.Second, 10*time.Millisecond)
	require.Empty(t, actor.State().FinalizedTurnID)

	backdateWaitingState()
	require.Never(t, func() bool {
		return actor.State().TurnPhase == ParentTurnPhaseAttention
	}, 600*time.Millisecond, 50*time.Millisecond)

	// Canceled/timed-out children also deliver terminal reports; once the last
	// required task reports, the parked turn resumes and finalizes.
	appendMailboxTestReportStatus(t, mailbox, actor.id, result.TurnID, "child-b",
		agentmailbox.StatusCanceled, "child-b canceled", "canceled")
	actor.notifyMailboxWake(team.MailMessage{Kind: string(agentmailbox.KindTerminal)})
	require.Eventually(t, func() bool {
		state := actor.State()
		return state.FinalizedTurnID == result.TurnID && state.TurnPhase == ParentTurnPhaseFinalized &&
			actor.activeRunTurnID() == ""
	}, 5*time.Second, 10*time.Millisecond)
	cursor, err := mailbox.Cursor(t.Context(), actor.id, agentmailbox.ConsumerParent)
	require.NoError(t, err)
	require.Equal(t, int64(2), cursor)
}

func TestMailboxWaitingEscalatesOnlyOnChildAttention(t *testing.T) {
	store := newTestSQLiteSessionStorage(t, nil)
	actor, mailbox, states := newMailboxTestActor(t, store)
	actor.agent.ParentCoordinator().Required = func(context.Context, string, string) ([]string, error) {
		return []string{"needs-user"}, nil
	}
	result, err := actor.SubmitPrompt(t.Context(), "dispatch", nil)
	require.NoError(t, err)
	require.True(t, result.WaitingForMailbox)

	_, _, err = mailbox.Append(t.Context(), agentmailbox.Message{
		ParentSessionID: actor.id, OriginTurnID: result.TurnID, TaskID: "needs-user", ChildID: "needs-user",
		MessageID: "attention-needs-user", Kind: agentmailbox.KindAttention,
		Status: agentmailbox.StatusNeedsAttention, Summary: "choose an option", CreatedAt: time.Now().UTC(),
	})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return actor.State().TurnPhase == ParentTurnPhaseAttention
	}, 5*time.Second, 20*time.Millisecond)
	state := actor.State()
	require.Equal(t, "child_attention_required", state.LastRunTerminalReason)

	events, err := states.ListEvents(t.Context(), actor.id, 0, 64)
	require.NoError(t, err)
	found := false
	for _, event := range events {
		if event.Type == "parent.turn.attention_required" {
			require.Equal(t, "child_attention_required", event.Payload["reason"])
			found = true
		}
	}
	require.True(t, found, "expected parent.turn.attention_required event")
}

func TestMailboxPassiveWakeThenNextPrompt(t *testing.T) {
	storage := newTestSQLiteSessionStorage(t, nil)
	actor, mailbox, states := newMailboxTestActor(t, storage)
	ctx := t.Context()
	var requiredTurn string
	actor.agent.ParentCoordinator().Required = func(_ context.Context, _, turnID string) ([]string, error) {
		if requiredTurn == "" {
			requiredTurn = turnID
		}
		if requiredTurn == turnID {
			return []string{"one", "two"}, nil
		}
		return nil, nil
	}
	result, err := actor.SubmitPrompt(ctx, "dispatch", nil)
	require.NoError(t, err)
	require.True(t, result.WaitingForMailbox)
	require.Equal(t, ParentTurnPhaseWaiting, actor.State().TurnPhase)
	appendMailboxTestReport(t, mailbox, actor.id, result.TurnID, "one")
	appendMailboxTestReport(t, mailbox, actor.id, result.TurnID, "two")
	actor.notifyMailboxWake(team.MailMessage{Kind: string(agentmailbox.KindTerminal)})
	require.Eventually(t, func() bool {
		return actor.State().FinalizedTurnID == result.TurnID && actor.activeRunTurnID() == ""
	}, 5*time.Second, 10*time.Millisecond)
	cursor, err := mailbox.Cursor(ctx, actor.id, agentmailbox.ConsumerParent)
	require.NoError(t, err)
	require.Equal(t, int64(2), cursor)
	followup, err := actor.SubmitPrompt(ctx, "review mailbox", nil)
	require.NoError(t, err)
	require.True(t, followup.Success)
	require.NotEqual(t, result.TurnID, followup.TurnID)
	rows, err := storage.transcriptTail(ctx, actor.id, 32)
	require.NoError(t, err)
	var reminders []string
	for _, row := range rows {
		if seq := row.Metadata.GetString("mailbox_seq", ""); seq != "" {
			reminders = append(reminders, seq)
			require.Equal(t, result.TurnID, types.TurnID(row))
		}
	}
	require.Equal(t, []string{"2"}, reminders)
	events, err := states.ListEvents(ctx, actor.id, 0, 64)
	require.NoError(t, err)
	var phases []string
	for _, event := range events {
		if event.Type == EventSessionEnd {
			phases = append(phases, event.Payload["turn_phase"].(string))
		}
	}
	require.Equal(t, []string{"waiting", "finalized", "finalized"}, phases)
}

func TestMailboxPassiveWakeDrainsMultiplePages(t *testing.T) {
	storage := newTestSQLiteSessionStorage(t, nil)
	actor, mailbox, _ := newMailboxTestActor(t, storage)
	actor.agent.ParentCoordinator().Required = func(context.Context, string, string) ([]string, error) {
		return []string{"required"}, nil
	}
	result, err := actor.SubmitPrompt(t.Context(), "dispatch", nil)
	require.NoError(t, err)
	require.True(t, result.WaitingForMailbox)
	for index := range agentmailbox.DefaultReadLimit {
		appendMailboxTestReport(t, mailbox, actor.id, result.TurnID, fmt.Sprintf("optional-%d", index))
	}
	appendMailboxTestReport(t, mailbox, actor.id, result.TurnID, "required")
	actor.notifyMailboxWake(team.MailMessage{Kind: string(agentmailbox.KindTerminal)})
	require.Eventually(t, func() bool {
		return actor.State().FinalizedTurnID == result.TurnID
	}, 4*time.Second, 20*time.Millisecond)
	cursor, err := mailbox.Cursor(t.Context(), actor.id, agentmailbox.ConsumerParent)
	require.NoError(t, err)
	require.Equal(t, int64(agentmailbox.DefaultReadLimit+1), cursor)
}

func TestIsTerminalMailboxMessage(t *testing.T) {
	cases := []struct {
		name string
		msg  team.MailMessage
		want bool
	}{
		{name: "terminal kind", msg: team.MailMessage{Kind: string(agentmailbox.KindTerminal)}, want: true},
		{name: "completion kind", msg: team.MailMessage{Kind: agentcontrol.MailboxKindSubagentCompleted}, want: true},
		{name: "completion metadata", msg: team.MailMessage{Metadata: map[string]interface{}{agentcontrol.MetadataKeyMailboxKind: agentcontrol.MailboxKindSubagentCompleted}}, want: true},
		{name: "progress message", msg: team.MailMessage{Kind: agentcontrol.MailboxKindAgentMessage}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isTerminalMailboxMessage(tc.msg); got != tc.want {
				t.Fatalf("isTerminalMailboxMessage() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMailboxWakeBudgetDeduplicatesAndBounds(t *testing.T) {
	var budget mailboxWakeBudget
	first := &mailboxWake{turnID: "turn-1", seq: 7}
	if !budget.admitted(first) {
		t.Fatal("first wake should be admitted")
	}
	budget.record(first)
	if budget.admitted(&mailboxWake{turnID: "turn-1", seq: 7}) {
		t.Fatal("duplicate sequence should be rejected")
	}
	if budget.admitted(&mailboxWake{turnID: "turn-1", seq: 6}) {
		t.Fatal("older sequence should be rejected")
	}
	for seq := int64(8); seq <= mailboxWakeLimit+7; seq++ {
		wake := &mailboxWake{turnID: "turn-1", seq: seq}
		if seq <= mailboxWakeLimit+6 {
			if !budget.admitted(wake) {
				t.Fatalf("sequence %d should be admitted", seq)
			}
			budget.record(wake)
			continue
		}
		if budget.admitted(wake) {
			t.Fatalf("sequence %d should exceed wake limit", seq)
		}
	}
	if !budget.admitted(&mailboxWake{turnID: "turn-2", seq: 1}) {
		t.Fatal("new turn should reset wake budget")
	}
}

type failingUpdateStorage struct {
	*SQLiteSessionStorage
}

func (s *failingUpdateStorage) Update(context.Context, *Session) error {
	return fmt.Errorf("forced update failure")
}
