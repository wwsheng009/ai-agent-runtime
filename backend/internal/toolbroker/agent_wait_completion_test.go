package toolbroker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type completionReaderFunc func(context.Context, string, int64, int) ([]team.MailMessage, error)

func (f completionReaderFunc) ListAgentControlMailbox(ctx context.Context, owner string, cursor int64, limit int) ([]team.MailMessage, error) {
	return f(ctx, owner, cursor, limit)
}

func TestTerminalCompletionReadsExactLatestReference(t *testing.T) {
	for _, mode := range []string{"latest", "legacy", "missing", "owner", "child", "from", "kind", "type", "future", "zero_time", "empty", "status", "unknown", "utf8", "metadata_utf8", "identity_utf8", "struct_utf8", "custom_json", "read_error", "failed", "canceled", "timed_out", "orphaned"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Now().UTC()
			latest := BuildSubagentCompletionMailboxMessage("parent", "child", "/root/child", "general", "session_end", map[string]interface{}{"status": "idle", "source_event_seq": 2, "partial_summary": "latest partial"})
			latest.Seq = 2
			old := BuildSubagentCompletionMailboxMessage("parent", "child", "/root/child", "general", "session_end", map[string]interface{}{"status": "idle", "source_event_seq": 1, "partial_summary": "old partial"})
			old.Seq = 1
			record := subagentbatch.ExecutionRecord{ExecutionID: "child", Kind: subagentbatch.ExecutionKindAgentSession, Status: subagentbatch.ExecutionSucceeded, Version: 3, ResultRef: latest.ID, LastProgressAt: now.Add(time.Second)}
			owner := "parent"
			switch mode {
			case "legacy":
				record.ResultRef = ""
			case "missing":
				record.ResultRef = "not-recorded"
			case "owner":
				owner = "other-parent"
			case "child":
				latest.Metadata["session_id"] = "another-child"
			case "from":
				latest.FromAgent = "another-child"
			case "kind":
				latest.Kind = "message"
			case "type":
				latest.Metadata["message_type"] = "message"
			case "future":
				latest.CreatedAt = now.Add(time.Hour)
			case "zero_time":
				record.LastProgressAt = time.Time{}
			case "empty":
				latest.Body = ""
			case "status":
				latest.Metadata["status"] = "failed"
			case "unknown":
				latest.Metadata["status"] = "mystery"
			case "utf8":
				latest.Body = string([]byte{0xff})
			case "metadata_utf8":
				latest.Metadata["nested"] = map[string]interface{}{"text": string([]byte{0xff})}
			case "identity_utf8":
				latest.ToAgent = string([]byte{0xff})
			case "struct_utf8":
				latest.Metadata["nested"] = struct{ Text string }{Text: string([]byte{0xff})}
			case "custom_json":
				latest.Metadata["nested"] = json.RawMessage(`{"text":"custom"}`)
			case "timed_out", "orphaned":
				// A generic agent_completed projection is not exact evidence
				// for these outcomes. Reject rather than turn them into success.
				latest.Metadata["status"] = mode
			case "failed":
				latest.Metadata["status"] = "failed"
				latest.Metadata["error"] = "provider failed"
				record.Status = subagentbatch.ExecutionFailed
			case "canceled":
				latest.Metadata["status"] = "canceled"
				record.Status = subagentbatch.ExecutionCanceled
			}
			reader := completionReaderFunc(func(_ context.Context, gotOwner string, cursor int64, limit int) ([]team.MailMessage, error) {
				require.Equal(t, owner, gotOwner)
				require.Zero(t, cursor)
				if mode == "read_error" {
					return nil, errors.New("mailbox read failed")
				}
				return []team.MailMessage{old, latest}, nil
			})
			body, err := ReadAgentSessionCompletion(context.Background(), reader, owner, record)
			if mode == "legacy" || mode == "missing" {
				require.NoError(t, err)
				require.Empty(t, body)
				return
			}
			if mode != "latest" && mode != "failed" && mode != "canceled" {
				require.Error(t, err)
				require.Empty(t, body)
				return
			}
			require.NoError(t, err)
			require.Contains(t, body, "not proof of task success")
			require.NotContains(t, body, "old partial")
			var decoded team.MailMessage
			require.NoError(t, json.Unmarshal([]byte(body[strings.Index(body, "\n")+1:]), &decoded))
			require.Equal(t, latest.ID, decoded.ID)
			require.Equal(t, latest.Metadata["partial_summary"], decoded.Metadata["partial_summary"])
		})
	}
}

func TestTerminalCompletionPaginationAndBound(t *testing.T) {
	for _, found := range []bool{true, false} {
		calls := 0
		now := time.Now().UTC()
		row := BuildSubagentCompletionMailboxMessage("parent", "child", "", "", "session_end", map[string]interface{}{"status": "idle"})
		record := subagentbatch.ExecutionRecord{ExecutionID: "child", Kind: subagentbatch.ExecutionKindAgentSession, Status: subagentbatch.ExecutionSucceeded, Version: 1, ResultRef: row.ID, LastProgressAt: now.Add(time.Second)}
		reader := completionReaderFunc(func(_ context.Context, owner string, cursor int64, limit int) ([]team.MailMessage, error) {
			calls++
			require.Equal(t, int64((calls-1)*128), cursor)
			if found && calls == 2 {
				row.Seq = cursor + 1
				return []team.MailMessage{row}, nil
			}
			rows := make([]team.MailMessage, limit)
			for i := range rows {
				rows[i].Seq = cursor + int64(i) + 1
				rows[i].ID = "other"
			}
			return rows, nil
		})
		body, err := ReadAgentSessionCompletion(context.Background(), reader, "parent", record)
		if found {
			require.NoError(t, err)
			require.NotEmpty(t, body)
			require.Equal(t, 2, calls)
		} else {
			require.Error(t, err)
			require.Empty(t, body)
			require.Equal(t, 32, calls)
		}
	}
}

func TestTerminalCompletionBodyStillRequiresLifecycleFence(t *testing.T) {
	for _, changed := range []bool{false, true} {
		now := time.Now().UTC()
		record := subagentbatch.ExecutionRecord{ExecutionID: "child", Kind: subagentbatch.ExecutionKindAgentSession, Status: subagentbatch.ExecutionSucceeded, Version: 2, ResultRef: "completion", LastProgressAt: now}
		loaded := false
		resolver := terminalSessionResolver(func(context.Context, string) (subagentbatch.ExecutionRecord, bool, error) {
			copy := record
			if loaded && changed {
				copy.Version++
			}
			return copy, true, nil
		})
		result, err := LoadTerminalAgentSessionResult(context.Background(), "child", resolver, nil,
			func(context.Context, string) (*AgentStatusResult, error) {
				return &AgentStatusResult{ID: "child", SessionID: "child", Exists: true, Status: "idle", ExecutionStatus: "pending"}, nil
			},
			func(context.Context, subagentbatch.ExecutionRecord) (string, error) {
				loaded = true
				return "durable completion, no verified final report", nil
			})
		require.NoError(t, err)
		require.True(t, loaded)
		require.Equal(t, "unavailable", result.ResultDisposition)
		identity := receiptTestSettlement()
		identity.ObligationIDs = []string{"agent_session:child"}
		ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement { return &identity })
		wait, err := BuildTerminalAgentWaitResult(ctx, nil, []AgentWaitObligation{{ObligationID: "agent_session:child", SubjectID: "child", SubjectKind: "agent_session", Terminal: true}}, nil,
			func(context.Context, AgentWaitObligation) ([]AgentStatusResult, error) {
				return []AgentStatusResult{*result}, nil
			})
		require.NoError(t, err)
		require.Equal(t, !changed, wait.MaterializedReceipt() != nil)
		require.Equal(t, "unavailable", wait.Synthesis.Children[0].ResultDisposition)
	}
}
