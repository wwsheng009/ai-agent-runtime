package historyguard

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestSessionBudgetFiveChecks(t *testing.T) {
	store := new(memoryBudget)
	ctx := WithBudgetStore(t.Context(), store, "s")
	b := BudgetRequest{Provider: "p", Thread: "s", Policy: agentconfig.SessionPolicy{SessionRequirements: &agentconfig.SessionRequirements{
		MinUserInteractions: new(2), MinHistoryAssistantMessages: new(15), RequireSystemInstruction: new(true), RequireValidToolDefinition: new(true), MinPairedToolCalls: new(1),
	}}}
	view := InspectWire([]byte(`{"instructions":"private-instruction","tools":[{"name":"view","parameters":{"type":"object"},"type":"function"}],"input":[]}`))
	send := func(calls []types.ToolCall) UpstreamSessionProgress {
		a, err := b.Reserve(ctx, Send{Wire: view})
		require.NoError(t, err)
		require.NoError(t, a.Finish(ctx, Outcome{Success: true, Calls: calls}))
		require.NoError(t, a.Finish(ctx, Outcome{Success: true, Calls: calls}))
		monitor, err := ReadMonitor(ctx, store, "s")
		require.NoError(t, err)
		data, err := json.Marshal(monitor)
		require.NoError(t, err)
		require.NotContains(t, string(data), "private-")
		return monitor.Current
	}
	add := func(m *types.Message, turn string) {
		m.Metadata[types.MetadataKeyTurnID] = turn
		types.EnsureMessageIdentity(m, turn)
		b.History = append(b.History, *m)
		b.Progress = b.Progress.AdmitInputs(*m)
	}
	add(types.NewUserMessage("private-question"), "first")
	add(types.NewUserMessage("private-attachment"), "first")
	var calls []types.ToolCall
	for i := range 7 {
		calls = append(calls, types.ToolCall{ID: fmt.Sprintf("private-id-%d", i), Name: "view"})
	}
	first := send(calls)
	require.Equal(t, 7, *first.PendingPairs)
	require.Equal(t, 1, first.UserInteractions)
	require.Equal(t, 2, first.UserMessages)
	require.Equal(t, "unmet", first.Requirements.Status)
	assistant := types.NewAssistantMessage("")
	assistant.ToolCalls = calls
	add(assistant, "first")
	for i := 6; i >= 0; i-- {
		result := types.NewUserMessage("private-result")
		result.Role = "tool"
		result.ToolCallID = calls[i].ID
		if i != 6 {
			MarkExecution(result.Metadata, 7*time.Millisecond, i == 5)
		}
		add(result, "first")
		view.Calls[result.ToolCallID], view.Results[result.ToolCallID] = 1, 1
	}
	second := send(nil)
	require.Zero(t, *second.PendingPairs)
	require.Equal(t, 1, second.ToolContinuations)
	require.Equal(t, 6, second.ToolExecutions)
	require.Equal(t, 5, second.ToolPairs)
	require.Equal(t, 1, second.ToolFailures)
	add(types.NewUserMessage("private-followup"), "second")
	for range 13 {
		add(types.NewAssistantMessage("private-answer"), "second")
		view.Texts++
	}
	partial := send(nil)
	require.Equal(t, 14, partial.Requirements.Checks[1].Actual)
	require.Equal(t, "unmet", partial.Requirements.Status)
	add(types.NewAssistantMessage("private-last"), "second")
	view.Texts++
	complete := send(nil)
	require.Equal(t, 5, complete.Requirements.Passed)
	require.Equal(t, "met", complete.Requirements.Status)
	require.Equal(t, 5, complete.ToolPairs)
	require.Equal(t, 6, complete.ToolExecutions)
	// Receipts remain in the ledger, but a request without the results
	// cannot reuse a previous request's passing assessment.
	clear(view.Results)
	missing := send(nil)
	require.Equal(t, 5, missing.ToolPairs)
	require.Equal(t, "unmet", missing.Requirements.Checks[4].Status)
	require.Zero(t, missing.Requirements.Checks[4].Actual)
	view = InspectWire([]byte(`{"previous_response_id":"unknown","input":[]}`))
	last := send(nil)
	require.Equal(t, "unknown", last.Requirements.Status)
	require.Nil(t, last.PendingPairs)
	monitor, err := ReadMonitor(ctx, store, "s")
	require.NoError(t, err)
	require.Equal(t, "unmet", monitor.Requests[2].Requirements.Status)
	require.Equal(t, "met", monitor.Requests[3].Requirements.Status)
	require.Equal(t, monitor.Requests[1].ID, monitor.Tools[0].RequestID)
}

func TestSessionBudgetLiteDeclarations(t *testing.T) {
	const members = `[{"type":"function","name":"view","parameters":{"type":"object"}},{"type":"custom","name":"edit"},{"type":"function","name":"missing_schema"}]`
	const ns = `{"type":"namespace","name":"functions","tools":` + members + `}`
	const prefix = `{"type":"additional_tools","role":"developer","tools":[` + ns + `]}`
	w := InspectWire([]byte(`{"input":[` + prefix + `]}`))
	require.True(t, w.Known)
	require.False(t, w.System, "the tool declaration is not an instruction")
	require.Equal(t, map[string]bool{"view": true, "edit": true}, w.Tools)

	for _, body := range []string{
		`{"input":[{"type":"additional_tools","role":"user","tools":[` + ns + `]}]}`,
		`{"input":[{"role":"user","content":"task"},` + prefix + `]}`,
		`{"tools":[],"input":[` + prefix + `]}`,
		`{"input":[{"type":"additional_tools","role":"developer","tools":[{"type":"namespace","name":"other","tools":` + members + `}]}]}`,
		`{"input":[{"type":"additional_tools","role":"developer","tools":[{"type":"namespace","name":"functions","tools":[` + ns + `]}]}]}`,
	} {
		require.Empty(t, InspectWire([]byte(body)).Tools, body)
	}
}

func TestSessionBudgetWireEvidence(t *testing.T) {
	store := new(memoryBudget)
	ctx := WithBudgetStore(t.Context(), store, "s")
	msg := types.NewUserMessage("你a")
	types.EnsureMessageIdentity(msg, "turn")
	b := BudgetRequest{Provider: "p", Thread: "s", History: []types.Message{*msg},
		Policy: agentconfig.SessionPolicy{SessionRequirements: &agentconfig.SessionRequirements{
			RequireSystemInstruction: new(true), RequireValidToolDefinition: new(true),
		}}}
	b.Progress = b.Progress.AdmitInputs(*msg)
	const input = `"input":[{"role":"user","content":"你a"}]`
	var payload int
	for _, tc := range []struct {
		fields, system, tools string
	}{
		{`"instructions":"rule","tools":[{"type":"function","name":"view","parameters":{"type":"object"}}]`, "met", "met"},
		{`"instructions":"  ","tools":[{"type":"custom","name":"edit"}]`, "unmet", "met"},
		{`"instructions":"rule","tools":[{"type":"custom","name":"  "},{"type":"function","name":"view"}]`, "met", "unmet"},
	} {
		body := []byte(`{` + input + `,` + tc.fields + `}`)
		a, err := b.Reserve(ctx, Send{Wire: InspectWire(body), Bytes: len(body)})
		require.NoError(t, err)
		require.NoError(t, a.Finish(ctx, Outcome{Success: true}))
		payload += len(body)
		m, err := ReadMonitor(ctx, store, "s")
		require.NoError(t, err)
		require.Len(t, m.Current.Requirements.Checks, 2)
		require.Equal(t, tc.system, m.Current.Requirements.Checks[0].Status, tc.fields)
		require.Equal(t, tc.tools, m.Current.Requirements.Checks[1].Status, tc.fields)
		require.Equal(t, 1, m.Current.UserInteractions)
		require.Equal(t, 4, m.MessageBytes)
		require.EqualValues(t, payload, m.Current.PayloadBytes)
	}
}

func TestSessionBudgetInputSnapshot(t *testing.T) {
	store := new(memoryBudget)
	ctx := WithBudgetStore(t.Context(), store, "s")
	b := BudgetRequest{Provider: "p", Thread: "s", TurnID: "private-turn",
		Policy: agentconfig.SessionPolicy{AutoCompactCallLimit: new(10)}}
	for i, text := range []string{"a", "你a", "123", "12345", "你你", "abcd", "ab"} {
		msg := types.NewUserMessage(text)
		types.EnsureMessageIdentity(msg, "")
		b.History = append(b.History, *msg)
		if i == 1 {
			b.History = append(b.History, *msg)
		}
	}
	send := func(outcome Outcome) {
		a, err := b.Reserve(ctx, Send{})
		require.NoError(t, err)
		require.NoError(t, a.Finish(ctx, outcome))
	}
	send(Outcome{Success: true})
	b.History = nil
	send(Outcome{NoOutput: true})
	b.TurnID = "private-next"
	send(Outcome{})
	b.TurnID = ""
	send(Outcome{})
	m, err := ReadMonitor(ctx, store, "s")
	require.NoError(t, err)
	require.Equal(t, 25, m.MessageBytes)
	require.Equal(t, []MessageSize{
		{Role: "user", Index: 5, Bytes: 6}, {Role: "user", Index: 4, Bytes: 5},
		{Role: "user", Index: 1, Bytes: 4}, {Role: "user", Index: 6, Bytes: 4},
		{Role: "user", Index: 3, Bytes: 3},
	}, m.Largest)
	require.Equal(t, m.Requests[0].ID, m.InputRequestID)
	require.Equal(t, m.Requests[0].ID, m.Requests[0].TurnRef)
	require.Equal(t, m.Requests[0].TurnRef, m.Requests[1].TurnRef)
	require.Equal(t, m.Requests[2].ID, m.Requests[2].TurnRef)
	require.Zero(t, m.Requests[3].TurnRef)
	data, err := json.Marshal(m)
	require.NoError(t, err)
	require.NotContains(t, string(data), "private-")
	require.NotContains(t, string(data), "你")
}

func TestSessionBudgetAttachmentBytes(t *testing.T) {
	store := new(memoryBudget)
	ctx := WithBudgetStore(t.Context(), store, "s")
	msg := types.NewUserMessage("fallback is not another copy")
	types.EnsureMessageIdentity(msg, "turn")
	msg.ContentParts = []types.ContentPart{
		{Type: types.ContentPartText, Text: "你a"},
		{Type: types.ContentPartImage, ImageURL: "data:image/png;base64,AQIDBA==", Path: "private.png"},
		{Type: types.ContentPartImage, ImageURL: "data:image/jpeg;base64,BQY="},
		{Type: types.ContentPartImage, ImageURL: "https://example.invalid/private.png"},
		{Type: types.ContentPartImage, ImageURL: "data:image/png;base64,broken!"},
	}
	b := BudgetRequest{Provider: "p", Thread: "s", History: []types.Message{*msg, *msg},
		Policy: agentconfig.SessionPolicy{AutoCompactCallLimit: new(10)}}
	read := func() *SessionMonitor {
		t.Helper()
		m, err := ReadMonitor(ctx, store, "s")
		require.NoError(t, err)
		require.NotNil(t, m)
		return m
	}
	send := func(s Send, result Outcome) *SessionMonitor {
		t.Helper()
		a, err := b.Reserve(ctx, s)
		require.NoError(t, err)
		require.NoError(t, a.Finish(ctx, result))
		return read()
	}
	success := Outcome{Success: true}
	want := &AttachmentStats{Count: 4, KnownBytes: 6, Unknown: 2}
	for i := 1; i <= 3; i++ {
		m := send(Send{Bytes: 321}, success)
		require.Equal(t, 4, m.MessageBytes)
		require.Equal(t, want, m.Attachments)
		require.EqualValues(t, i*321, m.Local.PayloadBytes)
		require.Equal(t, m.Local.PayloadBytes, m.Current.PayloadBytes)
		require.NotContains(t, string(store.raw), "private.png")
		require.NotContains(t, string(store.raw), "AQIDBA==")
	}

	// None of these sends should replace the last successful business input.
	b.History = nil
	require.Equal(t, want, send(Send{}, Outcome{}).Attachments)
	require.Equal(t, want, send(Send{}, Outcome{NoOutput: true}).Attachments)
	require.Equal(t, want, send(Send{Prewarm: true}, success).Attachments)
	b.Compact = true
	require.Equal(t, want, send(Send{}, success).Attachments)
	b.Compact = false
	b.Progress.WindowID++
	raw, err := AdvanceBudget(store.raw, b.Progress, b.Thread)
	require.NoError(t, err)
	store.raw = raw
	m := read()
	require.Nil(t, m.Attachments)
	require.Zero(t, m.MessageBytes)
	require.Empty(t, m.Largest)
	require.Zero(t, m.InputRequestID)
	require.EqualValues(t, 963, m.Local.PayloadBytes)

	// A plain first occurrence takes precedence over a replay with the same ID.
	plain := *msg
	plain.Content, plain.ContentParts = "a", nil
	b.History = []types.Message{plain, *msg}
	m = send(Send{}, success)
	require.Equal(t, 1, m.MessageBytes)
	require.Equal(t, &AttachmentStats{}, m.Attachments)

	// A pre-measurement ledger has no attachment field even with a known window.
	var legacy map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(store.raw, &legacy))
	require.JSONEq(t, `{"count":0,"known_bytes":0,"unknown":0}`, string(legacy["attachments"]))
	delete(legacy, "attachments")
	store.raw, err = json.Marshal(legacy)
	require.NoError(t, err)
	m = read()
	require.True(t, m.Window.Known)
	require.Nil(t, m.Attachments)
}
