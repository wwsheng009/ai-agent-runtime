package chat

import (
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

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
