package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/boundary"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/render/encoding"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/scene"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

func newReActHistoryHarness(t *testing.T, width, height int) (*nativeScrollbackRegressionHarness, func(runtimeevents.Event)) {
	t.Helper()
	h := newNativeScrollbackRegressionHarness(t)
	h.post(t,
		Resize{Width: width, Height: height, Generation: 1},
		SetSemanticActiveCellProjectionAction{Enabled: true},
		ShowPromptAction{Line: "> "},
	)

	encoder := encoding.NewEventEncoder()
	encoder.EnableReasoningOrderingBarrier(true)
	renderScene := scene.New()
	renderMapper := scene.NewChangeSetMapper(renderScene)
	return h, func(event runtimeevents.Event) {
		t.Helper()
		if _, _, err := renderMapper.Apply(encoder.Encode(event)); err != nil {
			t.Fatalf("apply %s: %v", event.Type, err)
		}
		if !h.controller.Post(ReplaceTranscriptAction{Snapshot: renderScene.Snapshot()}) {
			t.Fatalf("post snapshot after %s", event.Type)
		}
		h.controller.WaitIdle()
		h.flush()
	}
}

// An unread job can force another model request instead of a tool or final
// message. Nothing from the new step may wait for session_end to be visible.
func TestReActSnapshotWithoutFinalReleasesNextStepHistory(t *testing.T) {
	const width, height = 72, 10
	h, apply := newReActHistoryHarness(t, width, height)
	emit := func(step int, typ string, payload map[string]any) {
		t.Helper()
		payload["turn_id"] = "turn-continued"
		payload["step"] = step
		payload["stream_id"] = fmt.Sprintf("stream-%d", step)
		apply(runtimeevents.Event{Type: typ, Payload: payload})
	}
	const answer, output = "CONTINUED-ANSWER", "NEXT-TOOL-OUTPUT"
	emit(272, "llm.request.started", map[string]any{})
	emit(272, runtimechat.EventAssistantDelta, map[string]any{"delta": "CONTINUED", "sequence": 1})
	emit(272, "llm.request.finished", map[string]any{"success": true, "assistant_snapshot": answer})
	emit(272, "assistant.reasoning", map[string]any{
		"mode": "replace", "reasoning": map[string]any{"metadata": map[string]any{"opaque": true}},
	})
	emit(273, "llm.request.started", map[string]any{})
	emit(273, "llm.request.finished", map[string]any{"success": true})
	emit(273, "tool.requested", map[string]any{"tool_call_id": "next", "tool_name": "job_output"})
	emit(273, "tool.completed", map[string]any{"tool_call_id": "next", "output": output})

	state := h.controller.AppState()
	frontier, _ := canonicalHistoryCommitFrontier(state)
	if len(frontier) != 2 || len(state.Transcript.Cells) != 2 {
		t.Fatalf("before session end: frontier=%d cells=%+v", len(frontier), state.Transcript.Cells)
	}
	markers := []string{boundary.FormatAssistantBlockChrome(answer), "└  " + output}
	assertPhysicalMarkersExactlyOnce(t, h.physical.String(), width, height, markers)
	emit(273, runtimechat.EventSessionEnd, map[string]any{"success": false})
	assertPhysicalMarkersExactlyOnce(t, h.physical.String(), width, height, markers)
}

// A tool-calling ReAct step has no intermediate assistant.message. The
// renderer must still close that step before mounting the tool cell, otherwise
// the first mutable cell remains a history barrier and later rounds disappear
// from native scrollback.
func TestReActToolRoundsKeepEarlierHistoryVisible(t *testing.T) {
	const width, height = 72, 10
	h, apply := newReActHistoryHarness(t, width, height)

	const traceID = "trace-native-react-rounds"
	for step := 1; step <= 5; step++ {
		streamID := fmt.Sprintf("stream-%d", step)
		turnID := "turn-native-react-rounds"
		apply(runtimeevents.Event{Type: "llm.request.started", Payload: map[string]interface{}{
			"trace_id": traceID, "turn_id": turnID, "stream_id": streamID, "step": step,
		}})
		assistantMarker := fmt.Sprintf("REACT-ROUND-%02d-ASSISTANT", step)
		apply(runtimeevents.Event{Type: runtimechat.EventAssistantDelta, Payload: map[string]interface{}{
			"trace_id": traceID, "turn_id": turnID, "stream_id": streamID,
			"step": step, "sequence": uint64(1), "delta": assistantMarker,
		}})
		apply(runtimeevents.Event{Type: "llm.request.finished", Payload: map[string]interface{}{
			"trace_id": traceID, "turn_id": turnID, "stream_id": streamID, "step": step, "success": true,
		}})
		callID := fmt.Sprintf("react-call-%d", step)
		apply(runtimeevents.Event{Type: "tool.requested", Payload: map[string]interface{}{
			"trace_id": traceID, "turn_id": turnID, "step": step,
			"tool_call_id": callID, "tool_name": "read_file", "arg_preview": assistantMarker,
		}})

		state := h.controller.State()
		if state.Active.Phase != ActiveCellMutable || state.Active.Kind != scene.KindToolChain {
			t.Fatalf("round %d did not hand active ownership to tool: %+v", step, state.Active)
		}
		toolMarker := fmt.Sprintf("REACT-ROUND-%02d-TOOL", step)
		apply(runtimeevents.Event{Type: "tool.completed", Payload: map[string]interface{}{
			"trace_id": traceID, "turn_id": turnID, "step": step,
			"tool_call_id": callID, "output": toolMarker,
		}})
	}

	finalStream := "stream-final"
	apply(runtimeevents.Event{Type: "llm.request.started", Payload: map[string]interface{}{
		"trace_id": traceID, "turn_id": "turn-native-react-rounds", "stream_id": finalStream, "step": 6,
	}})
	finalMarker := "REACT-FINAL-ASSISTANT"
	apply(runtimeevents.Event{Type: runtimechat.EventAssistantDelta, Payload: map[string]interface{}{
		"trace_id": traceID, "turn_id": "turn-native-react-rounds", "stream_id": finalStream,
		"step": 6, "sequence": uint64(1), "delta": finalMarker,
	}})
	apply(runtimeevents.Event{Type: "llm.request.finished", Payload: map[string]interface{}{
		"trace_id": traceID, "turn_id": "turn-native-react-rounds", "stream_id": finalStream, "step": 6, "success": true,
	}})
	apply(runtimeevents.Event{Type: runtimechat.EventAssistantMessage, Payload: map[string]interface{}{
		"trace_id": traceID, "turn_id": "turn-native-react-rounds", "stream_id": finalStream, "content": finalMarker,
	}})

	state := h.controller.State()
	if state.Active.Phase != ActiveCellInactive || state.HistoryEffects.ProjectionUnknown || state.HistoryEffects.HasPending() {
		t.Fatalf("ReAct rounds did not settle: active=%+v effects=%+v", state.Active, state.HistoryEffects)
	}
	for _, cell := range state.Transcript.Cells {
		if cell.Phase != scene.CellCommitted {
			t.Fatalf("transcript retained mutable cell after final: %+v", cell)
		}
	}

	markers := make([]string, 0, 11)
	for step := 1; step <= 5; step++ {
		markers = append(markers,
			boundary.FormatAssistantBlockChrome(fmt.Sprintf("REACT-ROUND-%02d-ASSISTANT", step)),
			// 单行工具输出是工具头的唯一内容行，语义行带 closing "└" 标记
			// （与 legacy head+content 投影一致）；此处按物理语义行断言。
			"└  "+fmt.Sprintf("REACT-ROUND-%02d-TOOL", step),
		)
	}
	markers = append(markers, boundary.FormatAssistantBlockChrome(finalMarker))
	assertPhysicalMarkersExactlyOnce(t, h.physical.String(), width, height, markers)
	if !strings.Contains(h.physical.String(), "REACT-ROUND-01-ASSISTANT") {
		t.Fatal("the first ReAct round never reached native history")
	}
}
