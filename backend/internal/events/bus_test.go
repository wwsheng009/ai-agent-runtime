package events

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestBusLocalDisplayEchoIsSessionScopedAndEphemeral(t *testing.T) {
	bus := NewBusWithRetention(8)
	const kind = "session_compact_completed"
	event := Event{Type: kind, SessionID: "one", LocalUserEcho: []string{"private instruction", "pending input"}}
	public := 0
	checkPublic := func(e Event) {
		public++
		if e.LocalUserEcho != nil {
			t.Fatal("display text reached a public event")
		}
	}
	bus.Subscribe("", checkPublic)
	bus.Subscribe(kind, checkPublic)
	bus.SubscribeLocalDisplay(func() string { return "other" }, checkPublic)
	active := "one"
	var received []Event
	stop := bus.SubscribeLocalDisplay(func() string { return active }, func(e Event) {
		received = append(received, e)
	})
	bus.Publish(event)
	active = "two"
	bus.Publish(event)
	active = ""
	bus.Publish(Event{Type: kind, LocalUserEcho: event.LocalUserEcho})
	stop()
	active = "one"
	bus.Publish(event)
	if len(received) != 3 || !slices.Equal(received[0].LocalUserEcho, event.LocalUserEcho) ||
		received[1].LocalUserEcho != nil || received[2].LocalUserEcho != nil {
		t.Fatal("only the matching live display should receive the ordered batch")
	}
	if public != 12 {
		t.Fatalf("ordinary event delivery changed: got %d, want 12", public)
	}
	recent := bus.Recent(8)
	if len(recent) != 4 {
		t.Fatalf("retained %d events, want 4", len(recent))
	}
	for _, e := range recent {
		checkPublic(e)
	}
	raw, err := json.Marshal(received[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range event.LocalUserEcho {
		if strings.Contains(string(raw), text) {
			t.Fatal("display text entered JSON")
		}
	}
}

func TestBus_SubscribeAndPublish(t *testing.T) {
	bus := NewBus()
	called := 0

	bus.Subscribe("tool.requested", func(event Event) {
		called++
		if event.Type != "tool.requested" {
			t.Fatalf("unexpected event type: %s", event.Type)
		}
	})

	bus.Publish(Event{Type: "tool.requested"})
	if called != 1 {
		t.Fatalf("expected handler to be called once, got %d", called)
	}
}

func TestBus_SubscribeCancelable(t *testing.T) {
	bus := NewBus()
	called := 0

	unsubscribe := bus.SubscribeCancelable("session_end", func(event Event) {
		called++
	})
	bus.Publish(Event{Type: "session_end"})
	unsubscribe()
	bus.Publish(Event{Type: "session_end"})

	if called != 1 {
		t.Fatalf("expected handler to be called only before unsubscribe, got %d", called)
	}
	unsubscribe()
	bus.Publish(Event{Type: "session_end"})
	if called != 1 {
		t.Fatalf("expected unsubscribe to be idempotent, got %d", called)
	}
}

func TestBus_QueryByTraceID(t *testing.T) {
	bus := NewBusWithRetention(8)

	bus.Publish(Event{Type: "tool.requested", TraceID: "trace-1", SessionID: "session-a", Payload: map[string]interface{}{"team_id": "team-x"}})
	bus.Publish(Event{Type: "tool.completed", TraceID: "trace-1", SessionID: "session-a"})
	bus.Publish(Event{Type: "tool.requested", TraceID: "trace-2", SessionID: "session-b"})

	events := bus.Trace("trace-1", 10)
	if len(events) != 2 {
		t.Fatalf("expected 2 events for trace-1, got %d", len(events))
	}
	for _, event := range events {
		if event.TraceID != "trace-1" {
			t.Fatalf("expected trace-1, got %s", event.TraceID)
		}
	}
}

func TestBus_TeamIDFilterMatchesPayload(t *testing.T) {
	bus := NewBusWithRetention(8)

	bus.Publish(Event{Type: "tool.requested", TraceID: "trace-1", Payload: map[string]interface{}{"team_id": "team-a"}})
	bus.Publish(Event{Type: "tool.requested", TraceID: "trace-2", Payload: map[string]interface{}{"team_id": "team-b"}})
	bus.Publish(Event{Type: "tool.completed", TraceID: "trace-3"})

	traces := bus.RecentTraces(TraceFilter{TeamID: "team-a", Limit: 10})
	if len(traces) != 1 {
		t.Fatalf("expected 1 trace for team-a, got %d", len(traces))
	}
	if len(traces[0].TeamIDs) != 1 || traces[0].TeamIDs[0] != "team-a" {
		t.Fatalf("unexpected team IDs: %#v", traces[0].TeamIDs)
	}

	events := bus.Query(QueryFilter{TeamID: "team-b", Limit: 10})
	if len(events) != 1 || events[0].TraceID != "trace-2" {
		t.Fatalf("unexpected team filter result: %#v", events)
	}
}

func TestBus_QueryHonorsRetentionLimit(t *testing.T) {
	bus := NewBusWithRetention(2)

	bus.Publish(Event{Type: "tool.requested", TraceID: "trace-1"})
	bus.Publish(Event{Type: "tool.completed", TraceID: "trace-1"})
	bus.Publish(Event{Type: "subagent.started", TraceID: "trace-1"})

	events := bus.Recent(10)
	if len(events) != 2 {
		t.Fatalf("expected 2 retained events, got %d", len(events))
	}
	if events[0].Type != "tool.completed" || events[1].Type != "subagent.started" {
		t.Fatalf("unexpected retained event order: %#v", events)
	}
}

func TestBusRetentionHonorsByteLimitAndKeepsRealtimeDelivery(t *testing.T) {
	bus := NewBusWithLimits(10, 20)
	delivered := 0
	bus.Subscribe("e", func(Event) { delivered++ })

	bus.Publish(Event{Type: "e", TraceID: "one", Payload: map[string]interface{}{"content": "12345"}})
	bus.Publish(Event{Type: "e", TraceID: "two", Payload: map[string]interface{}{"content": "67890"}})
	bus.Publish(Event{Type: "e", TraceID: "oversized", Payload: map[string]interface{}{"content": "payload-exceeds-retention"}})

	if delivered != 3 {
		t.Fatalf("expected complete realtime delivery, got %d", delivered)
	}
	events := bus.Recent(10)
	if len(events) != 1 || events[0].TraceID != "two" {
		t.Fatalf("unexpected byte-bounded retention: %#v", events)
	}
	if bus.eventBytes > bus.byteLimit {
		t.Fatalf("retained bytes exceeded limit: %d > %d", bus.eventBytes, bus.byteLimit)
	}
}

func TestBusRetentionDeepClonesJSONPayloadContainers(t *testing.T) {
	bus := NewBusWithRetention(4)
	raw := []byte("original")
	nested := map[string]interface{}{"value": "before", "raw": raw}
	bus.Publish(Event{Type: "nested", Payload: map[string]interface{}{"nested": nested}})

	raw[0] = 'X'
	nested["value"] = "after"
	first := bus.Recent(1)
	retained := first[0].Payload["nested"].(map[string]interface{})
	if retained["value"] != "before" || string(retained["raw"].([]byte)) != "original" {
		t.Fatalf("retained payload changed with publisher mutation: %#v", retained)
	}
	retained["value"] = "reader mutation"
	second := bus.Recent(1)
	if second[0].Payload["nested"].(map[string]interface{})["value"] != "before" {
		t.Fatal("retained payload changed with reader mutation")
	}
}

func TestBusConcurrentPublishAndRead(t *testing.T) {
	bus := NewBusWithLimits(32, 4<<10)
	var wait sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for index := 0; index < 100; index++ {
				bus.Publish(Event{Type: "concurrent", Payload: map[string]interface{}{"index": index}})
				_ = bus.Recent(8)
			}
		}()
	}
	wait.Wait()
	if events := bus.Recent(100); len(events) > 32 {
		t.Fatalf("retention exceeded under concurrent access: %d", len(events))
	}
}

func TestBus_QueryFiltersByPrefixAndLimit(t *testing.T) {
	bus := NewBusWithRetention(8)

	bus.Publish(Event{Type: "tool.requested", TraceID: "trace-1"})
	bus.Publish(Event{Type: "tool.completed", TraceID: "trace-1"})
	bus.Publish(Event{Type: "tool.reduced", TraceID: "trace-1"})
	bus.Publish(Event{Type: "subagent.started", TraceID: "trace-1"})

	events := bus.Query(QueryFilter{
		TraceID:   "trace-1",
		EventType: "tool.",
		Limit:     2,
	})
	if len(events) != 2 {
		t.Fatalf("expected 2 filtered events, got %d", len(events))
	}
	if events[0].Type != "tool.completed" || events[1].Type != "tool.reduced" {
		t.Fatalf("unexpected filtered events: %#v", events)
	}
}

func TestBus_QueryFiltersByProfileResourceKind(t *testing.T) {
	bus := NewBusWithRetention(16)
	bus.Publish(Event{
		Type:    "context.profile.injected",
		TraceID: "trace-memory",
		Payload: map[string]interface{}{
			"profile_source_refs": []interface{}{
				"profile-resource:memory:E:/profiles/dev/agents/tester/memory/memory.json",
			},
		},
	})
	bus.Publish(Event{
		Type:    "recall.performed",
		TraceID: "trace-notes",
		Payload: map[string]interface{}{
			"source_refs": []interface{}{
				"profile-resource:notes:E:/profiles/dev/agents/tester/context/notes.md",
			},
		},
	})

	events := bus.Query(QueryFilter{ProfileResourceKind: "notes", Limit: 10})
	if len(events) != 1 {
		t.Fatalf("expected 1 notes event, got %d", len(events))
	}
	if events[0].TraceID != "trace-notes" {
		t.Fatalf("expected trace-notes, got %s", events[0].TraceID)
	}
}

func TestBus_RecentTraces_GroupsAndOrdersByLatestEvent(t *testing.T) {
	bus := NewBusWithRetention(16)

	bus.Publish(Event{Type: "tool.requested", TraceID: "trace-1", AgentName: "agent-a", SessionID: "session-a", ToolName: "read_logs"})
	bus.Publish(Event{Type: "tool.completed", TraceID: "trace-1", AgentName: "agent-a", SessionID: "session-a", ToolName: "read_logs", Payload: map[string]interface{}{"mcp_name": "mcp-a", "transport_type": "stdio"}})
	bus.Publish(Event{Type: "tool.denied", TraceID: "trace-1", AgentName: "agent-a", ToolName: "write_file", Payload: map[string]interface{}{"policy": "read_only"}})
	bus.Publish(Event{Type: "patch.decision", TraceID: "trace-1", AgentName: "agent-a", ToolName: "subagent_spawn_batch", Payload: map[string]interface{}{"patch_decision": "approved_override", "patch_decision_policy": "strict", "patch_approval": map[string]interface{}{"ticket_id": "CAB-1"}}})
	bus.Publish(Event{Type: "mcp.transport.connected", TraceID: "trace-2", AgentName: "mcp-manager", Payload: map[string]interface{}{"mcp_name": "mcp-b", "transport_type": "websocket"}})

	traces := bus.RecentTraces(TraceFilter{Limit: 10})
	if len(traces) != 2 {
		t.Fatalf("expected 2 traces, got %d", len(traces))
	}
	if traces[0].TraceID != "trace-2" {
		t.Fatalf("expected most recent trace first, got %s", traces[0].TraceID)
	}
	if traces[1].TraceID != "trace-1" {
		t.Fatalf("expected trace-1 second, got %s", traces[1].TraceID)
	}
	if traces[1].EventCount != 4 {
		t.Fatalf("expected 4 events in trace-1, got %d", traces[1].EventCount)
	}
	if len(traces[1].MCPNames) != 1 || traces[1].MCPNames[0] != "mcp-a" {
		t.Fatalf("expected mcp-a summary, got %#v", traces[1].MCPNames)
	}
	if traces[1].Governance.DeniedEvents != 1 || traces[1].Governance.ToolDenied != 1 {
		t.Fatalf("expected governance denial summary, got %#v", traces[1].Governance)
	}
	if traces[1].Governance.Policies["read_only"] != 1 {
		t.Fatalf("expected read_only policy count, got %#v", traces[1].Governance.Policies)
	}
	if traces[1].Governance.PatchDecisions != 1 || traces[1].Governance.PatchApprovedOverride != 1 {
		t.Fatalf("expected patch governance summary, got %#v", traces[1].Governance)
	}
	if traces[1].Governance.PatchApprovalsWithTicket != 1 {
		t.Fatalf("expected patch approval ticket summary, got %#v", traces[1].Governance)
	}
	if len(traces[1].PatchApprovalTickets) != 1 || traces[1].PatchApprovalTickets[0] != "CAB-1" {
		t.Fatalf("expected patch approval tickets, got %#v", traces[1].PatchApprovalTickets)
	}
	if len(traces[0].TransportTypes) != 1 || traces[0].TransportTypes[0] != "websocket" {
		t.Fatalf("expected websocket transport summary, got %#v", traces[0].TransportTypes)
	}
}

func TestBus_RecentTraces_FiltersByPrefixAndEventType(t *testing.T) {
	bus := NewBusWithRetention(16)

	bus.Publish(Event{Type: "tool.requested", TraceID: "trace-1"})
	bus.Publish(Event{Type: "mcp.transport.connected", TraceID: "trace-2"})
	bus.Publish(Event{Type: "mcp.client.session.connected", TraceID: "ops-1"})

	traces := bus.RecentTraces(TraceFilter{
		TraceIDPrefix: "trace-",
		EventType:     "mcp.",
		Limit:         10,
	})
	if len(traces) != 1 {
		t.Fatalf("expected 1 filtered trace, got %d", len(traces))
	}
	if traces[0].TraceID != "trace-2" {
		t.Fatalf("expected trace-2, got %s", traces[0].TraceID)
	}
	if _, ok := traces[0].EventTypes["mcp.transport.connected"]; !ok {
		t.Fatalf("expected mcp.transport.connected summary, got %#v", traces[0].EventTypes)
	}
}

func TestBus_RecentTraces_ExecutionSummaryAndToolFilter(t *testing.T) {
	bus := NewBusWithRetention(32)

	bus.Publish(Event{Type: "tool.requested", TraceID: "trace-1", ToolName: "read_logs"})
	bus.Publish(Event{Type: "tool.completed", TraceID: "trace-1", ToolName: "read_logs"})
	bus.Publish(Event{Type: "tool.reduced", TraceID: "trace-1", ToolName: "read_logs", Payload: map[string]interface{}{"reducer": "text_truncation", "artifact_ref_count": 1}})
	bus.Publish(Event{Type: "subagent.batch.started", TraceID: "trace-1", ToolName: "subagent_spawn_batch"})
	bus.Publish(Event{Type: "subagent.started", TraceID: "trace-1", Payload: map[string]interface{}{
		"role":                   "researcher",
		"difficulty":             "hard",
		"route_source":           "difficulty_level",
		"route_provider":         "remote",
		"route_model":            "strong-model",
		"route_reasoning_effort": "high",
		"route_warnings":         []interface{}{"provider_fallback_parent"},
	}})
	bus.Publish(Event{Type: "subagent.completed", TraceID: "trace-1", Payload: map[string]interface{}{
		"role":               "researcher",
		"difficulty":         "hard",
		"route_provider":     "remote",
		"route_model":        "strong-model",
		"usage_total_tokens": 1200,
	}})
	bus.Publish(Event{Type: "subagent.batch.completed", TraceID: "trace-1", ToolName: "subagent_spawn_batch"})
	bus.Publish(Event{Type: "patch.applied", TraceID: "trace-1", ToolName: "subagent_spawn_batch", Payload: map[string]interface{}{"applied_by": []interface{}{"writer-1"}, "artifact_ref_count": 2}})
	bus.Publish(Event{Type: "tool.reduced", TraceID: "trace-2", ToolName: "run_tests", Payload: map[string]interface{}{"reducer": "go_test_json"}})

	traces := bus.RecentTraces(TraceFilter{ToolName: "read_logs", Limit: 10})
	if len(traces) != 1 {
		t.Fatalf("expected 1 filtered trace, got %d", len(traces))
	}
	trace := traces[0]
	if trace.TraceID != "trace-1" {
		t.Fatalf("expected trace-1, got %s", trace.TraceID)
	}
	if trace.Execution.ToolRequested != 1 || trace.Execution.ToolCompleted != 1 || trace.Execution.ToolReduced != 1 {
		t.Fatalf("unexpected tool execution summary: %#v", trace.Execution)
	}
	if trace.Execution.ArtifactRefs != 3 {
		t.Fatalf("expected artifact_refs=3, got %#v", trace.Execution)
	}
	if trace.Execution.Reducers["text_truncation"] != 1 {
		t.Fatalf("expected reducer summary, got %#v", trace.Execution.Reducers)
	}
	if trace.Execution.SubagentBatches != 1 || trace.Execution.SubagentBatchDone != 1 {
		t.Fatalf("unexpected subagent batch summary: %#v", trace.Execution)
	}
	if trace.Execution.SubagentStarted != 1 || trace.Execution.SubagentCompleted != 1 {
		t.Fatalf("unexpected subagent lifecycle summary: %#v", trace.Execution)
	}
	if trace.Execution.SubagentRoles["researcher"] != 1 {
		t.Fatalf("unexpected subagent role summary: %#v", trace.Execution.SubagentRoles)
	}
	if trace.Execution.SubagentDifficulties["hard"] != 1 ||
		trace.Execution.SubagentRouteSources["difficulty_level"] != 1 ||
		trace.Execution.SubagentRouteProviders["remote"] != 1 ||
		trace.Execution.SubagentRouteModels["strong-model"] != 1 ||
		trace.Execution.SubagentRouteReasoningEfforts["high"] != 1 ||
		trace.Execution.SubagentRouteWarnings["provider_fallback_parent"] != 1 {
		t.Fatalf("unexpected subagent route summary: %#v", trace.Execution)
	}
	if trace.Execution.PatchApplied != 1 || trace.Execution.AppliedBy["writer-1"] != 1 {
		t.Fatalf("unexpected patch apply summary: %#v", trace.Execution)
	}
	if trace.Execution.SubagentUsageTotalTokens != 1200 ||
		trace.Execution.SubagentUsageByDifficulty["hard"] != 1200 ||
		trace.Execution.SubagentUsageByProvider["remote"] != 1200 ||
		trace.Execution.SubagentUsageByModel["strong-model"] != 1200 {
		t.Fatalf("unexpected subagent usage summary: %#v", trace.Execution)
	}
}

func TestBus_RecentTraces_AggregatesProfileProvenance(t *testing.T) {
	bus := NewBusWithRetention(16)

	bus.Publish(Event{
		Type:    "context.profile.injected",
		TraceID: "trace-profile",
		Payload: map[string]interface{}{
			"profile_source_refs": []interface{}{
				"profile-resource:memory:E:/profiles/dev/agents/tester/memory/memory.json",
				"profile-resource:notes:E:/profiles/dev/agents/tester/context/notes.md",
			},
		},
	})
	bus.Publish(Event{
		Type:    "recall.performed",
		TraceID: "trace-profile",
		Payload: map[string]interface{}{
			"source_refs": []interface{}{
				"profile-resource:memory:E:/profiles/dev/agents/tester/memory/memory.json",
			},
		},
	})

	traces := bus.RecentTraces(TraceFilter{TraceIDPrefix: "trace-", Limit: 10})
	if len(traces) != 1 {
		t.Fatalf("expected 1 trace, got %d", len(traces))
	}
	trace := traces[0]
	if trace.Provenance.ProfileContextInjected != 1 {
		t.Fatalf("expected profile_context_injected=1, got %#v", trace.Provenance)
	}
	if trace.Provenance.RecallWithSourceRefs != 1 {
		t.Fatalf("expected recall_with_source_refs=1, got %#v", trace.Provenance)
	}
	if len(trace.Provenance.ProfileResourceRefs) != 2 {
		t.Fatalf("expected 2 unique profile refs, got %#v", trace.Provenance.ProfileResourceRefs)
	}
	if trace.Provenance.ProfileResourceCount != 2 || trace.Provenance.ProfileMemoryCount != 1 || trace.Provenance.ProfileNotesCount != 1 {
		t.Fatalf("unexpected provenance display counts: %#v", trace.Provenance)
	}
	if len(trace.Provenance.ProfileResourceLabels) != 2 {
		t.Fatalf("expected compact labels, got %#v", trace.Provenance.ProfileResourceLabels)
	}
	if trace.Provenance.ProfileResourceKinds["memory"] != 2 {
		t.Fatalf("expected memory kind count 2, got %#v", trace.Provenance.ProfileResourceKinds)
	}
	if trace.Provenance.ProfileResourceKinds["notes"] != 1 {
		t.Fatalf("expected notes kind count 1, got %#v", trace.Provenance.ProfileResourceKinds)
	}
}

func TestBus_RecentTraces_AggregatesPromptLayoutSummary(t *testing.T) {
	bus := NewBusWithRetention(16)

	bus.Publish(Event{
		Type:    "llm.request.started",
		TraceID: "trace-prompt",
		Payload: map[string]interface{}{
			"prompt_layout_summary": "layers=base/system -> developer/developer | sources=system.md, tools.md",
			"prompt_layout_length":  128,
			"total_message_chars":   512,
			"instruction_tokens":    32,
			"total_tokens":          128,
			"prompt_layers":         []string{"base/system", "developer/developer"},
			"prompt_sources":        []string{"system.md", "tools.md"},
		},
	})

	traces := bus.RecentTraces(TraceFilter{TraceIDPrefix: "trace-", Limit: 10})
	if len(traces) != 1 {
		t.Fatalf("expected 1 trace, got %d", len(traces))
	}
	trace := traces[0]
	if trace.Prompt.LayoutsObserved != 1 || trace.Prompt.InstructionChars != 128 || trace.Prompt.TotalChars != 512 {
		t.Fatalf("unexpected prompt summary counts: %#v", trace.Prompt)
	}
	if trace.Prompt.InstructionTokens != 32 || trace.Prompt.TotalTokens != 128 {
		t.Fatalf("unexpected prompt token counts: %#v", trace.Prompt)
	}
	if trace.Prompt.Layers["base/system"] != 1 || trace.Prompt.Layers["developer/developer"] != 1 {
		t.Fatalf("unexpected prompt layer counts: %#v", trace.Prompt.Layers)
	}
	if trace.Prompt.SourceCount != 2 {
		t.Fatalf("expected 2 prompt sources, got %#v", trace.Prompt)
	}
	if len(trace.Prompt.Sources) != 2 || trace.Prompt.Sources[0] != "system.md" || trace.Prompt.Sources[1] != "tools.md" {
		t.Fatalf("unexpected prompt sources: %#v", trace.Prompt.Sources)
	}
}

func TestBus_RecentTraces_AggregatesRecoverySignals(t *testing.T) {
	bus := NewBusWithRetention(16)

	bus.Publish(Event{
		Type:    "session_end",
		TraceID: "trace-recovery",
		Payload: map[string]interface{}{
			"error_type":                    "prompt_preflight",
			"failure_reason_code":           "active_turn_not_compactable",
			"replacement_history_available": true,
		},
	})
	bus.Publish(Event{
		Type:    "team.task.blocked",
		TraceID: "trace-recovery",
		Payload: map[string]interface{}{
			"replan_error_type":                  "prompt_preflight",
			"replan_failure_reason_code":         "prompt_still_exceeds_budget_after_compaction",
			"replan_replacement_history_applied": true,
		},
	})
	bus.Publish(Event{
		Type:    "team.summary.failed",
		TraceID: "trace-recovery",
		Payload: map[string]interface{}{
			"summary_source":              "fallback",
			"fallback_reason":             "lead_session_error",
			"error_type":                  "prompt_preflight",
			"failure_reason_code":         "prompt_still_exceeds_budget_after_compaction",
			"replacement_history_applied": true,
		},
	})
	bus.Publish(Event{
		Type:    "team.summary",
		TraceID: "trace-recovery",
		Payload: map[string]interface{}{
			"summary_source":              "fallback",
			"fallback_reason":             "lead_session_error",
			"error_type":                  "prompt_preflight",
			"failure_reason_code":         "prompt_still_exceeds_budget_after_compaction",
			"replacement_history_applied": true,
		},
	})
	bus.Publish(Event{
		Type:    "team.summary.generated",
		TraceID: "trace-recovery",
		Payload: map[string]interface{}{
			"summary_source":  "fallback",
			"fallback_reason": "lead_output_empty",
		},
	})

	traces := bus.RecentTraces(TraceFilter{TraceIDPrefix: "trace-", Limit: 10})
	if len(traces) != 1 {
		t.Fatalf("expected 1 trace, got %d", len(traces))
	}
	trace := traces[0]
	if trace.Recovery.PromptPreflightEvents != 4 {
		t.Fatalf("expected 4 prompt preflight events, got %#v", trace.Recovery)
	}
	if trace.Recovery.PromptPreflightByEventType["session_end"] != 1 {
		t.Fatalf("expected session_end preflight count, got %#v", trace.Recovery.PromptPreflightByEventType)
	}
	if trace.Recovery.PromptPreflightByEventType["team.task.blocked/replan"] != 1 {
		t.Fatalf("expected team.task.blocked/replan preflight count, got %#v", trace.Recovery.PromptPreflightByEventType)
	}
	if trace.Recovery.PromptPreflightFailureCodes["prompt_still_exceeds_budget_after_compaction"] != 3 {
		t.Fatalf("expected repeated failure code count, got %#v", trace.Recovery.PromptPreflightFailureCodes)
	}
	if trace.Recovery.ReplacementHistoryAvailable != 1 || trace.Recovery.ReplacementHistoryApplied != 3 {
		t.Fatalf("unexpected replacement history recovery counts: %#v", trace.Recovery)
	}
	if trace.Recovery.SummaryFailureEvents != 1 || trace.Recovery.SummaryFailureReasons["lead_session_error"] != 1 {
		t.Fatalf("unexpected summary failure recovery counts: %#v", trace.Recovery)
	}
	if trace.Recovery.SummaryFallbacks != 2 {
		t.Fatalf("expected 2 summary fallbacks, got %#v", trace.Recovery)
	}
	if trace.Recovery.SummaryFallbackReasons["lead_session_error"] != 1 || trace.Recovery.SummaryFallbackReasons["lead_output_empty"] != 1 {
		t.Fatalf("unexpected summary fallback reasons: %#v", trace.Recovery.SummaryFallbackReasons)
	}
}

func TestBus_TraceStats_AggregatesRecentTraces(t *testing.T) {
	bus := NewBusWithRetention(16)

	bus.Publish(Event{
		Type:      "tool.requested",
		TraceID:   "trace-1",
		AgentName: "agent-a",
		SessionID: "session-a",
		ToolName:  "read_logs",
	})
	bus.Publish(Event{
		Type:      "mcp.transport.connected",
		TraceID:   "trace-1",
		AgentName: "mcp-manager",
		Payload: map[string]interface{}{
			"mcp_name":       "echo-test",
			"transport_type": "websocket",
		},
	})
	bus.Publish(Event{
		Type:      "tool.completed",
		TraceID:   "trace-2",
		AgentName: "agent-b",
		SessionID: "session-b",
		ToolName:  "run_tests",
	})
	bus.Publish(Event{
		Type:    "subagent.denied",
		TraceID: "trace-2",
		Payload: map[string]interface{}{
			"policy": "single_writer",
		},
	})
	bus.Publish(Event{
		Type:    "patch.decision",
		TraceID: "trace-2",
		Payload: map[string]interface{}{
			"patch_decision":        "blocked",
			"patch_decision_policy": "warn",
		},
	})
	bus.Publish(Event{
		Type:     "tool.reduced",
		TraceID:  "trace-2",
		ToolName: "run_tests",
		Payload: map[string]interface{}{
			"reducer":            "go_test_json",
			"artifact_ref_count": 1,
		},
	})
	bus.Publish(Event{
		Type:    "subagent.batch.started",
		TraceID: "trace-2",
	})
	bus.Publish(Event{
		Type:    "subagent.started",
		TraceID: "trace-2",
		Payload: map[string]interface{}{
			"role":                   "verifier",
			"difficulty":             "normal",
			"route_source":           "role_override",
			"route_provider":         "local",
			"route_model":            "verify-model",
			"route_reasoning_effort": "low",
			"route_warnings":         []string{"difficulty_missing_defaulted"},
		},
	})
	bus.Publish(Event{
		Type:    "subagent.completed",
		TraceID: "trace-2",
		Payload: map[string]interface{}{
			"difficulty":         "normal",
			"route_provider":     "local",
			"route_model":        "verify-model",
			"usage_total_tokens": 300,
		},
	})
	bus.Publish(Event{
		Type:    "session_end",
		TraceID: "trace-2",
		Payload: map[string]interface{}{
			"error_type":                    "prompt_preflight",
			"failure_reason_code":           "active_turn_not_compactable",
			"replacement_history_available": true,
		},
	})
	bus.Publish(Event{
		Type:    "team.summary.generated",
		TraceID: "trace-2",
		Payload: map[string]interface{}{
			"summary_source":  "fallback",
			"fallback_reason": "lead_session_error",
		},
	})

	stats := bus.TraceStats(TraceFilter{TraceIDPrefix: "trace-", Limit: 10})
	if stats.TraceCount != 2 {
		t.Fatalf("expected 2 traces, got %d", stats.TraceCount)
	}
	if stats.EventCount != 11 {
		t.Fatalf("expected 11 events, got %d", stats.EventCount)
	}
	if stats.EventTypes["tool.requested"] != 1 || stats.EventTypes["tool.completed"] != 1 {
		t.Fatalf("unexpected event type stats: %#v", stats.EventTypes)
	}
	if stats.Agents["agent-a"] != 1 || stats.Agents["agent-b"] != 1 {
		t.Fatalf("unexpected agent stats: %#v", stats.Agents)
	}
	if stats.MCPNames["echo-test"] != 1 {
		t.Fatalf("unexpected mcp stats: %#v", stats.MCPNames)
	}
	if stats.TransportTypes["websocket"] != 1 {
		t.Fatalf("unexpected transport stats: %#v", stats.TransportTypes)
	}
	if stats.Governance.DeniedEvents != 1 || stats.Governance.SubagentDenied != 1 {
		t.Fatalf("unexpected governance stats: %#v", stats.Governance)
	}
	if stats.Governance.Policies["single_writer"] != 1 {
		t.Fatalf("unexpected governance policy stats: %#v", stats.Governance.Policies)
	}
	if stats.Governance.PatchDecisions != 1 || stats.Governance.PatchBlocked != 1 {
		t.Fatalf("unexpected patch governance stats: %#v", stats.Governance)
	}
	if stats.Governance.PatchPolicies["warn"] != 1 {
		t.Fatalf("unexpected patch policy stats: %#v", stats.Governance.PatchPolicies)
	}
	if stats.Execution.ToolReduced != 1 || stats.Execution.Reducers["go_test_json"] != 1 {
		t.Fatalf("unexpected execution reducer stats: %#v", stats.Execution)
	}
	if stats.Execution.ArtifactRefs != 1 {
		t.Fatalf("unexpected artifact ref stats: %#v", stats.Execution)
	}
	if stats.Execution.SubagentBatches != 1 || stats.Execution.SubagentStarted != 1 {
		t.Fatalf("unexpected subagent execution stats: %#v", stats.Execution)
	}
	if stats.Execution.SubagentRoles["verifier"] != 1 {
		t.Fatalf("unexpected subagent roles: %#v", stats.Execution.SubagentRoles)
	}
	if stats.Execution.SubagentDifficulties["normal"] != 1 ||
		stats.Execution.SubagentRouteSources["role_override"] != 1 ||
		stats.Execution.SubagentRouteProviders["local"] != 1 ||
		stats.Execution.SubagentRouteModels["verify-model"] != 1 ||
		stats.Execution.SubagentRouteReasoningEfforts["low"] != 1 ||
		stats.Execution.SubagentRouteWarnings["difficulty_missing_defaulted"] != 1 {
		t.Fatalf("unexpected subagent route stats: %#v", stats.Execution)
	}
	if stats.Recovery.PromptPreflightEvents != 1 || stats.Recovery.PromptPreflightByEventType["session_end"] != 1 {
		t.Fatalf("unexpected prompt preflight recovery stats: %#v", stats.Recovery)
	}
	if stats.Execution.SubagentUsageTotalTokens != 300 ||
		stats.Execution.SubagentUsageByDifficulty["normal"] != 300 ||
		stats.Execution.SubagentUsageByProvider["local"] != 300 ||
		stats.Execution.SubagentUsageByModel["verify-model"] != 300 {
		t.Fatalf("unexpected subagent usage stats: %#v", stats.Execution)
	}
	if stats.Recovery.PromptPreflightFailureCodes["active_turn_not_compactable"] != 1 {
		t.Fatalf("unexpected prompt preflight failure code stats: %#v", stats.Recovery.PromptPreflightFailureCodes)
	}
	if stats.Recovery.ReplacementHistoryAvailable != 1 {
		t.Fatalf("unexpected replacement history stats: %#v", stats.Recovery)
	}
	if stats.Recovery.SummaryFallbacks != 1 || stats.Recovery.SummaryFallbackReasons["lead_session_error"] != 1 {
		t.Fatalf("unexpected summary fallback recovery stats: %#v", stats.Recovery)
	}
	if stats.Provenance.ProfileContextInjected != 0 || stats.Provenance.RecallWithSourceRefs != 0 {
		t.Fatalf("unexpected provenance defaults: %#v", stats.Provenance)
	}
	if len(stats.LatestTraceIDs) != 2 || stats.LatestTraceIDs[0] != "trace-2" {
		t.Fatalf("unexpected latest trace order: %#v", stats.LatestTraceIDs)
	}
}

func TestBus_TraceStats_AggregatesProfileProvenance(t *testing.T) {
	bus := NewBusWithRetention(16)

	bus.Publish(Event{
		Type:    "context.profile.injected",
		TraceID: "trace-one",
		Payload: map[string]interface{}{
			"profile_source_refs": []interface{}{
				"profile-resource:memory:E:/profiles/dev/agents/tester/memory/memory.json",
			},
		},
	})
	bus.Publish(Event{
		Type:    "recall.performed",
		TraceID: "trace-two",
		Payload: map[string]interface{}{
			"source_refs": []interface{}{
				"profile-resource:notes:E:/profiles/dev/agents/tester/context/notes.md",
			},
		},
	})

	stats := bus.TraceStats(TraceFilter{TraceIDPrefix: "trace-", Limit: 10})
	if stats.Provenance.ProfileContextInjected != 1 {
		t.Fatalf("expected 1 profile context event, got %#v", stats.Provenance)
	}
	if stats.Provenance.RecallWithSourceRefs != 1 {
		t.Fatalf("expected 1 recall provenance event, got %#v", stats.Provenance)
	}
	if len(stats.Provenance.ProfileResourceRefs) != 2 {
		t.Fatalf("expected 2 unique profile refs, got %#v", stats.Provenance.ProfileResourceRefs)
	}
	if stats.Provenance.ProfileResourceCount != 2 || stats.Provenance.ProfileMemoryCount != 1 || stats.Provenance.ProfileNotesCount != 1 {
		t.Fatalf("unexpected provenance display counts: %#v", stats.Provenance)
	}
	if stats.Provenance.ProfileResourceKinds["memory"] != 1 || stats.Provenance.ProfileResourceKinds["notes"] != 1 {
		t.Fatalf("unexpected profile resource kinds: %#v", stats.Provenance.ProfileResourceKinds)
	}
}

func TestBus_TraceStats_AggregatesPromptLayoutSummary(t *testing.T) {
	bus := NewBusWithRetention(16)

	bus.Publish(Event{
		Type:    "llm.request.started",
		TraceID: "trace-one",
		Payload: map[string]interface{}{
			"prompt_layout_length": 96,
			"instruction_tokens":   24,
			"prompt_layers":        []string{"base/system", "developer/developer"},
			"prompt_sources":       []string{"system.md"},
		},
	})
	bus.Publish(Event{
		Type:    "llm.request.started",
		TraceID: "trace-two",
		Payload: map[string]interface{}{
			"prompt_layout_length": 144,
			"instruction_tokens":   36,
			"total_tokens":         200,
			"prompt_layers":        []string{"base/system", "user/developer"},
			"prompt_sources":       []string{"AGENTS.md"},
		},
	})

	stats := bus.TraceStats(TraceFilter{TraceIDPrefix: "trace-", Limit: 10})
	if stats.Prompt.LayoutsObserved != 2 {
		t.Fatalf("unexpected prompt stats: %#v", stats.Prompt)
	}
	if stats.Prompt.InstructionChars != 144 {
		t.Fatalf("expected instruction_chars=144 (max), got %d", stats.Prompt.InstructionChars)
	}
	if stats.Prompt.InstructionTokens != 36 {
		t.Fatalf("expected instruction_tokens=36 (max), got %d", stats.Prompt.InstructionTokens)
	}
	if stats.Prompt.TotalTokens != 200 {
		t.Fatalf("expected total_tokens=200 (max), got %d", stats.Prompt.TotalTokens)
	}
	if stats.Prompt.Layers["base/system"] != 2 || stats.Prompt.Layers["developer/developer"] != 1 || stats.Prompt.Layers["user/developer"] != 1 {
		t.Fatalf("unexpected prompt layer stats: %#v", stats.Prompt.Layers)
	}
	if stats.Prompt.SourceCount != 2 {
		t.Fatalf("expected prompt source_count=2, got %#v", stats.Prompt)
	}
	if len(stats.Prompt.Sources) != 2 || stats.Prompt.Sources[0] != "AGENTS.md" || stats.Prompt.Sources[1] != "system.md" {
		t.Fatalf("unexpected prompt sources: %#v", stats.Prompt.Sources)
	}
}

func TestBus_GovernanceStats_FocusesOnDeniedEvents(t *testing.T) {
	bus := NewBusWithRetention(16)

	bus.Publish(Event{
		Type:      "tool.denied",
		TraceID:   "trace-1",
		AgentName: "agent-a",
		SessionID: "session-a",
		ToolName:  "write_file",
		Payload: map[string]interface{}{
			"policy":   "read_only",
			"reason":   "read-only policy blocks write-like tool: write_file",
			"mcp_name": "local-mcp",
		},
	})
	bus.Publish(Event{
		Type:      "subagent.denied",
		TraceID:   "trace-2",
		AgentName: "agent-b",
		Payload: map[string]interface{}{
			"policy": "single_writer",
			"reason": "single-writer policy violation: 2 writer subagents requested",
		},
	})
	bus.Publish(Event{
		Type:    "tool.completed",
		TraceID: "trace-3",
	})
	bus.Publish(Event{
		Type:    "patch.decision",
		TraceID: "trace-3",
		Payload: map[string]interface{}{
			"patch_decision":        "approved_override",
			"patch_decision_policy": "strict",
			"patch_approval": map[string]interface{}{
				"ticket_id": "CAB-9",
			},
		},
	})

	stats := bus.GovernanceStats(TraceFilter{TraceIDPrefix: "trace-", Limit: 10})
	if stats.TraceCount != 3 {
		t.Fatalf("expected 3 governance traces, got %d", stats.TraceCount)
	}
	if stats.DeniedEvents != 2 || stats.ToolDenied != 1 || stats.SubagentDenied != 1 {
		t.Fatalf("unexpected governance totals: %#v", stats)
	}
	if stats.PatchDecisions != 1 || stats.PatchApprovedOverride != 1 || stats.PatchApprovalsWithTicket != 1 {
		t.Fatalf("unexpected patch governance totals: %#v", stats)
	}
	if stats.Policies["read_only"] != 1 || stats.Policies["single_writer"] != 1 {
		t.Fatalf("unexpected policy stats: %#v", stats.Policies)
	}
	if stats.PatchPolicies["strict"] != 1 {
		t.Fatalf("unexpected patch policy stats: %#v", stats.PatchPolicies)
	}
	if stats.Reasons["read-only policy blocks write-like tool: write_file"] != 1 {
		t.Fatalf("unexpected reason stats: %#v", stats.Reasons)
	}
	if stats.Tools["write_file"] != 1 {
		t.Fatalf("unexpected tool stats: %#v", stats.Tools)
	}
	if stats.Agents["agent-a"] != 1 || stats.Agents["agent-b"] != 1 {
		t.Fatalf("unexpected agent stats: %#v", stats.Agents)
	}
	if stats.MCPNames["local-mcp"] != 1 {
		t.Fatalf("unexpected mcp stats: %#v", stats.MCPNames)
	}
}

func TestBus_GovernanceStats_AggregatesProvenance(t *testing.T) {
	bus := NewBusWithRetention(16)
	bus.Publish(Event{
		Type:    "patch.decision",
		TraceID: "trace-governance-prov",
		Payload: map[string]interface{}{
			"patch_decision": "blocked",
		},
	})
	bus.Publish(Event{
		Type:    "checkpoint_created",
		TraceID: "trace-governance-prov",
		Payload: map[string]interface{}{
			"profile_source_refs": []interface{}{
				"profile-resource:memory:E:/profiles/dev/agents/tester/memory/memory.json",
			},
		},
	})

	stats := bus.GovernanceStats(TraceFilter{TraceIDPrefix: "trace-", ProfileResourceKind: "memory", Limit: 10})
	if stats.TraceCount != 1 {
		t.Fatalf("expected 1 trace, got %d", stats.TraceCount)
	}
	if stats.Provenance.ProfileResourceCount != 1 || stats.Provenance.ProfileMemoryCount != 1 {
		t.Fatalf("unexpected provenance summary: %#v", stats.Provenance)
	}
}

// P0-2：正文流式 delta 默认免留存（Recent/Query 环只承载诊断事件），
// 且留存条目的深拷贝与尺寸估算不在 Publish 独占锁内执行。
func TestBus_StreamDeltaEventsSkipRetention(t *testing.T) {
	bus := NewBus()
	bus.Publish(Event{Type: "assistant_delta", Payload: map[string]interface{}{"delta": "chunk"}})
	bus.Publish(Event{Type: "assistant.reasoning", Payload: map[string]interface{}{"delta": "thought"}})
	bus.Publish(Event{Type: "tool.completed", Payload: map[string]interface{}{"name": "demo"}})

	events := bus.Recent(10)
	if len(events) != 1 {
		t.Fatalf("stream delta 必须免留存，仅 tool.completed 入环: %#v", events)
	}
	if events[0].Type != "tool.completed" {
		t.Fatalf("unexpected retained type: %s", events[0].Type)
	}
}

func TestBus_RetentionStillClonesNonDeltaPayload(t *testing.T) {
	bus := NewBus()
	event := Event{Type: "tool.completed", Payload: map[string]interface{}{"name": "demo"}}
	bus.Publish(event)
	// 发布方在 handler 之外修改 payload 不得污染留存副本（深拷贝语义保持）。
	event.Payload["name"] = "mutated"

	events := bus.Recent(10)
	if len(events) != 1 || events[0].Payload["name"] != "demo" {
		t.Fatalf("retained copy must be isolated from publisher mutations: %#v", events)
	}
}

func BenchmarkBusPublishStreamDelta(b *testing.B) {
	bus := NewBus()
	bus.Subscribe("", func(Event) {})
	bus.Subscribe("assistant_delta", func(Event) {})
	payload := map[string]interface{}{
		"stream_id": "s1",
		"sequence":  1,
		"delta":     "hello world chunk",
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		bus.Publish(Event{Type: "assistant_delta", TraceID: "t1", Payload: payload})
	}
}

func BenchmarkBusPublishDiagnosticEvent(b *testing.B) {
	bus := NewBus()
	bus.Subscribe("", func(Event) {})
	bus.Subscribe("tool.completed", func(Event) {})
	payload := map[string]interface{}{"name": "demo", "index": 1}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		bus.Publish(Event{Type: "tool.completed", TraceID: "t1", Payload: payload})
	}
}

// P0-2 收口：并发发布基准——4 发布者共享总线（留存免 delta + COW 订阅列表），
// 稳态应为零分配、亚微秒级。
func BenchmarkBusPublishStreamDeltaConcurrent(b *testing.B) {
	bus := NewBus()
	bus.Subscribe("", func(Event) {})
	bus.Subscribe("assistant_delta", func(Event) {})
	payload := map[string]interface{}{
		"stream_id": "s1",
		"sequence":  1,
		"delta":     "hello world chunk",
	}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			bus.Publish(Event{Type: "assistant_delta", TraceID: "t1", Payload: payload})
		}
	})
}
