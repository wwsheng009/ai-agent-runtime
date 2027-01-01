package historyguard

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// MarkExecution is called only after dispatch, never for a synthetic rejection.
func MarkExecution(metadata types.Metadata, elapsed time.Duration, failed bool) {
	metadata["budget_executed"] = true
	metadata["budget_duration_ms"] = int(elapsed.Milliseconds())
	metadata["budget_failed"] = failed
}

// An explicit rejection is evidence of zero executions. Older results without
// a dispatch receipt (including interrupted approvals) remain unknown.
func MarkNotExecuted(metadata types.Metadata) types.Metadata {
	if metadata == nil {
		metadata = types.NewMetadata()
	}
	metadata["budget_executed"] = false
	return metadata
}

type Check struct {
	Name    string `json:"name"`
	Actual  int    `json:"actual"`
	Minimum int    `json:"minimum"`
	Missing int    `json:"missing"`
	Status  string `json:"status"`
	Source  string `json:"source"`
}
type Assessment struct {
	Version int     `json:"version"`
	Status  string  `json:"status"`
	Passed  int     `json:"passed"`
	Checks  []Check `json:"checks"`
}

func (a *Assessment) check(name, source string, value, minValue int, known bool) {
	if minValue <= 0 {
		return
	}
	c := Check{Name: name, Source: source, Actual: value, Minimum: minValue, Missing: max(0, minValue-value), Status: "met"}
	switch {
	case !known:
		c.Status = "unknown"
		if a.Status != "unmet" {
			a.Status = "unknown"
		}
	case value < minValue:
		c.Status = "unmet"
		a.Status = "unmet"
	default:
		a.Passed++
	}
	a.Checks = append(a.Checks, c)
}
func flag(v *bool) int {
	if v != nil && *v {
		return 1
	}
	return 0
}

type ToolMetric struct {
	Name       string `json:"name"`
	RequestID  int64  `json:"request_id,omitempty"`
	Generation int    `json:"generation"`
	Provider   string `json:"provider"`
	DurationMS int64  `json:"duration_ms"`
	Failed     bool   `json:"failed"`
	Bytes      int    `json:"bytes"`
}
type MessageSize struct {
	Role  string `json:"role"`
	Index int    `json:"index"`
	Bytes int    `json:"bytes"`
}

// AttachmentStats describes the latest successful input, not cumulative wire
// traffic. Older snapshots without this field have no attachment measurement.
type AttachmentStats struct {
	Count      int   `json:"count"`
	KnownBytes int64 `json:"known_bytes"`
	Unknown    int   `json:"unknown"`
}

// The first occurrence owns both text and images, even when it has no parts.
// Without a stable ID there is no evidence that two messages are duplicates.
func duplicateInput(seen map[string]bool, id string) bool {
	if id == "" {
		return false
	}
	if seen[id] {
		return true
	}
	seen[id] = true
	return false
}

// Measure inline images before taking the ledger writer lock. Never fetch a
// URL, reopen a local file, or retain a decoded copy of an attachment.
func measureAttachments(history []types.Message) *AttachmentStats {
	stats := &AttachmentStats{}
	seen := make(map[string]bool)
	for i := range history {
		m := &history[i]
		if duplicateInput(seen, types.MessageID(*m)) {
			continue
		}
		for _, part := range m.ContentParts {
			if part.Type != types.ContentPartImage {
				continue
			}
			stats.Count++
			header, data, ok := strings.Cut(part.ImageURL, ",")
			if ok && strings.HasPrefix(header, "data:") && strings.HasSuffix(header, ";base64") {
				decoder := base64.NewDecoder(base64.StdEncoding, strings.NewReader(data))
				if n, err := io.Copy(io.Discard, decoder); err == nil && n > 0 {
					stats.KnownBytes += n
					continue
				}
			}
			stats.Unknown++
		}
	}
	return stats
}

type WireEvidence struct {
	Known, System  bool
	Tools          map[string]bool
	Calls, Results map[string]int
	Texts          int
}

// Inspect the mapped, privacy-filtered full Responses projection. Never retain
// prompt bodies. WS deltas are used only to measure payload size.
func InspectWire(body []byte) WireEvidence {
	var w WireEvidence
	type callable struct {
		Type, Name string
		Parameters map[string]any
	}
	var p struct {
		Instructions string
		Tools        []callable
		Input        []struct {
			Type, Role string
			Content    json.RawMessage
			Call       string `json:"call_id"`
			Tools      []struct {
				Type, Name string
				Tools      []callable
			}
		}
		Previous string `json:"previous_response_id"`
	}
	if json.Unmarshal(body, &p) != nil || p.Input == nil || p.Previous != "" {
		return w
	}
	w.Known = true
	w.System = strings.TrimSpace(p.Instructions) != ""
	w.Tools = map[string]bool{}
	w.Calls = map[string]int{}
	w.Results = map[string]int{}
	// Responses Lite replaces top-level tools with a developer prefix. Only
	// the functions namespace maps to the unqualified names used by receipts.
	if p.Tools == nil && len(p.Input) > 0 && p.Input[0].Type == "additional_tools" && p.Input[0].Role == "developer" {
		for _, ns := range p.Input[0].Tools {
			if ns.Type == "namespace" && ns.Name == "functions" {
				p.Tools = append(p.Tools, ns.Tools...)
			}
		}
	}
	for _, tool := range p.Tools {
		if strings.TrimSpace(tool.Name) == "" {
			continue
		}
		if tool.Type == "custom" || (tool.Type == "function" && tool.Parameters["type"] == "object") {
			w.Tools[tool.Name] = true
		}
	}
	for _, v := range p.Input {
		switch v.Type {
		case "additional_tools":
			continue // A declaration is not a system instruction.
		case "function_call", "custom_tool_call":
			w.Calls[v.Call]++
		case "function_call_output", "custom_tool_call_output":
			w.Results[v.Call]++
		}
		if len(v.Content) == 0 {
			continue
		}
		var text string
		if json.Unmarshal(v.Content, &text) != nil {
			var parts []struct{ Text string }
			if json.Unmarshal(v.Content, &parts) == nil {
				for _, part := range parts {
					if strings.TrimSpace(part.Text) != "" {
						text = part.Text
						break
					}
				}
			}
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		switch v.Role {
		case "system", "developer":
			w.System = true
		case "assistant":
			w.Texts++
		}
	}
	return w
}

func (b *budgetBook) observe(t *threadState, r BudgetRequest, w WireEvidence, requestID int64) {
	b.WindowID = r.Progress.WindowID
	b.Window = r.Progress.BindRequest(r.Provider, "", r.History).Sent
	b.Largest = nil
	b.MessageBytes = 0
	seen := map[string]bool{}
	results := map[string]types.Message{}
	for _, m := range r.History {
		if m.ToolCallID != "" {
			results[m.ToolCallID] = m
		}
	}
	history, pairs, system := 0, 0, 0
	paired := map[string]bool{}
	historyKnown, pairsKnown := w.Known, w.Known
	for i, m := range r.History {
		id := types.MessageID(m)
		if duplicateInput(seen, id) {
			continue
		}
		n := len(m.Content)
		if len(m.ContentParts) > 0 {
			n = 0
			for _, p := range m.ContentParts {
				n += len(p.Text)
			}
		}
		b.MessageBytes += n
		b.Largest = append(b.Largest, MessageSize{Role: m.Role, Index: i, Bytes: n})
		switch types.ConversationRole(m) {
		case "user":
			if r.Progress.Inputs.Pending(m) && !t.Batches["msg/"+id] {
				t.Batches["msg/"+id] = true
				t.UserMessages++
				b.Local.UserMessages++
				batch := types.TurnID(m)
				if batch == "" {
					t.Batches["unknown"] = true
					continue
				}
				if !t.Batches["turn/"+batch] {
					t.Batches["turn/"+batch] = true
					t.UserInteractions++
					b.Local.UserInteractions++
				}
			}
		case "assistant":
			if m.Metadata.GetBool("partial", false) || m.Metadata.GetBool("interrupted", false) || m.Metadata.GetBool("failed", false) {
				continue
			}
			valid := false
			if strings.TrimSpace(m.Content) != "" {
				if w.Texts > 0 {
					w.Texts--
					valid = true
				} else {
					historyKnown = false
				}
			}
			for _, call := range m.ToolCalls {
				k := call.ID
				res, ok := results[k]
				if !ok || k == "" || paired[k] || w.Calls[k] != 1 || w.Results[k] != 1 {
					continue
				}
				if t.Proposed[k] != call.Name || call.Name == "" {
					continue
				}
				if t.Returned == nil {
					t.Returned = map[string]bool{}
				}
				t.Returned[k] = true
				receipt, ok := t.Receipts[k]
				if !ok {
					executed, known := res.Metadata["budget_executed"].(bool)
					if !executed {
						pairsKnown = pairsKnown && known
						continue
					}
					receipt = ToolMetric{Name: call.Name, RequestID: requestID, Generation: t.Generation, Provider: t.Provider, DurationMS: int64(res.Metadata.GetInt("budget_duration_ms", 0)), Failed: res.Metadata.GetBool("budget_failed", false), Bytes: len(res.Content)}
					t.Receipts[k] = receipt
					t.ToolExecutions++
					b.Local.ToolExecutions++
					if receipt.Failed {
						t.ToolFailures++
						b.Local.ToolFailures++
					}
					b.Tools = append(b.Tools, receipt)
					if len(b.Tools) > 128 {
						b.Tools = b.Tools[len(b.Tools)-128:]
					}
				}
				if receipt.Failed {
					continue
				}
				valid = true
				paired[k] = true
				pairs++
				if !t.Pairs[k] {
					t.Pairs[k] = true
					t.ToolPairs++
					b.Local.ToolPairs++
				}
			}
			if valid {
				if id == "" {
					historyKnown = false
				} else {
					history++
				}
			}
		}
	}
	sort.SliceStable(b.Largest, func(i, j int) bool { return b.Largest[i].Bytes > b.Largest[j].Bytes })
	b.Largest = b.Largest[:min(len(b.Largest), 5)]
	if w.System {
		system = 1
	}
	a := Assessment{Version: 1, Status: "not_applicable"}
	if rule := r.Policy.SessionRequirements; rule != nil {
		a.Status = "met"
		a.check("user_interactions", "submissions", t.UserInteractions, agentconfig.PolicyInt(rule.MinUserInteractions), !t.Unknown && !t.Batches["unknown"])
		a.check("history_assistant_messages", "input", history, agentconfig.PolicyInt(rule.MinHistoryAssistantMessages), historyKnown)
		a.check("system_instruction", "wire", system, flag(rule.RequireSystemInstruction), w.Known)
		a.check("valid_tool_definition", "wire", len(w.Tools), flag(rule.RequireValidToolDefinition), w.Known)
		a.check("paired_tool_calls", "receipt", pairs, agentconfig.PolicyInt(rule.MinPairedToolCalls), pairsKnown || pairs >= agentconfig.PolicyInt(rule.MinPairedToolCalls))
		if len(a.Checks) == 0 {
			a.Status = "not_applicable"
		}
	}
	t.Requirements = a
}
