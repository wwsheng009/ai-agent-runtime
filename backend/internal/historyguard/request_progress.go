package historyguard

import (
	"encoding/json"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const RequestProgressKey = "compact_request_progress"

func CountsRequests(mode string) bool {
	return strings.EqualFold(strings.TrimSpace(mode), "request")
}

// RequestProgress is session-local, not a provider quota. Use separate fields
// for the two names: provider and model IDs can themselves contain slashes.
// Snapshots stored in session context are immutable, even across shallow clones.
type RequestProgress struct {
	SessionID     string            `json:"session_id"`
	WindowID      int               `json:"window_id"`
	Revision      int               `json:"revision"`
	RetainedTurns int               `json:"retained_turns,omitempty"`
	Models        []RequestCount    `json:"models"`
	Inputs        InputConsumption  `json:"input_consumption,omitempty"`
	JobOutputs    JobOutputProgress `json:"job_outputs,omitzero"`
}

// Generation mirrors WindowID on the wire, including for an unseen model.
type RequestCount struct {
	Provider          string     `json:"provider"`
	Model             string     `json:"model"`
	Count             int        `json:"request_count"`
	Generation        int        `json:"compact_generation"`
	UserRequests      int        `json:"user_requests,omitempty"`
	AssistantRequests int        `json:"assistant_requests,omitempty"`
	Sent              SentWindow `json:"sent_window,omitzero"`
}

type RequestSource string

const (
	RequestFromUser      RequestSource = "user"
	RequestFromAssistant RequestSource = "assistant"
)

// Next returns a new snapshot. A pending request can be projected with the
// same rules as a success without mutating the durable counters.
func (item RequestCount) Next(source RequestSource) RequestCount {
	item.Count++
	item.Sent = SentWindow{}
	switch source {
	case RequestFromUser:
		item.UserRequests++
	case RequestFromAssistant:
		item.AssistantRequests++
	}
	return item
}

// Legacy snapshots and analytics backfills may only know the total.
func (item RequestCount) HasBreakdown() bool {
	return item.UserRequests >= 0 && item.AssistantRequests >= 0 &&
		item.UserRequests+item.AssistantRequests == item.Count
}

func (item RequestCount) fillMissingDetails(other RequestCount) RequestCount {
	if !item.HasBreakdown() && other.HasBreakdown() {
		item.UserRequests, item.AssistantRequests = other.UserRequests, other.AssistantRequests
	}
	if other.Sent.Known && (!item.Sent.Known || (item.Sent.Codex.Items == 0 && other.Sent.Codex.Items > 0)) {
		item.Sent = other.Sent
	}
	return item
}

// NextWindow invalidates *all* buckets. The window exists even before any
// successful request; a late event for a different route cannot reopen it.
func (p RequestProgress) NextWindow() RequestProgress {
	return RequestProgress{SessionID: p.SessionID, WindowID: p.WindowID + 1}
}

// Replaced records the trigger watermark, not a deduction from the visible
// total. Retained dialogue still counts, but a tool result alone cannot
// immediately retrigger the same compression.
func (p RequestProgress) Replaced(history []types.Message) RequestProgress {
	next := p.NextWindow()
	next.RetainedTurns = IndexWindow(history).dialogueTurns()
	next.Inputs = p.Inputs.retained(history)
	return next
}

// Compacted changes the prompt window, not the logical turn. Other history
// replacements (rewinds, restores and clears) must drop delivery evidence.
func (p RequestProgress) Compacted(history []types.Message) RequestProgress {
	next := p.Replaced(history)
	next.JobOutputs = p.JobOutputs
	return next
}

// AddEventSnapshot publishes absolute committed values, even if a listener
// missed the checkpoint and first sees the new window on a later request.
func (p RequestProgress) AddEventSnapshot(payload map[string]any, provider, model string) {
	item := p.Get(provider, model)
	payload["window_id"] = p.WindowID
	payload["window_revision"] = p.Revision
	payload["retained_turns"] = p.RetainedTurns
	payload["compact_request_generation"] = p.WindowID
	payload["compact_request_count"] = item.Count
	payload["compact_user_requests"] = item.UserRequests
	payload["compact_assistant_requests"] = item.AssistantRequests
}

func DecodeRequestProgress(sessionID string, raw any) RequestProgress {
	empty := RequestProgress{SessionID: sessionID}
	if raw == nil {
		return empty
	}
	progress, ok := raw.(RequestProgress)
	if !ok {
		// Session stores decode metadata into map[string]any.
		data, err := json.Marshal(raw)
		if err != nil || json.Unmarshal(data, &progress) != nil {
			return empty
		}
		// Legacy generations were per model. A single bucket is unambiguous;
		// after a multi-model reset we cannot prove which buckets are current.
		if progress.WindowID == 0 {
			for _, item := range progress.Models {
				progress.WindowID = max(progress.WindowID, item.Generation)
			}
			if progress.WindowID > 0 && len(progress.Models) > 1 {
				progress.Models = nil
			}
		}
	}
	if progress.SessionID != sessionID || progress.WindowID < 0 || progress.Revision < 0 || progress.RetainedTurns < 0 {
		return empty // e.g. a fork carrying a copy of its parent's context
	}
	return progress
}

func (p RequestProgress) Get(provider, model string) RequestCount {
	provider, model = strings.TrimSpace(provider), strings.TrimSpace(model)
	for _, item := range p.Models {
		if item.Provider == provider && item.Model == model && item.Count >= 0 && item.Generation == p.WindowID {
			return item
		}
	}
	return RequestCount{Provider: provider, Model: model, Generation: p.WindowID}
}

func (p RequestProgress) With(item RequestCount) RequestProgress {
	if item.Generation < p.WindowID || item.Count < 0 {
		return p
	}
	if item.Generation > p.WindowID {
		p = RequestProgress{SessionID: p.SessionID, WindowID: item.Generation}
	}
	for i, current := range p.Models {
		if current.Provider == item.Provider && current.Model == item.Model && current.Generation == item.Generation {
			if item.Count == current.Count {
				item = current.fillMissingDetails(item)
			}
			if current == item || current.Count > item.Count {
				return p
			}
			p.Models = append([]RequestCount(nil), p.Models...)
			p.Models[i] = item
			if item.Count > current.Count {
				p.Revision++
			}
			return p
		}
	}
	p.Models = append(p.Models[:len(p.Models):len(p.Models)], item)
	p.Revision++
	return p
}

func (p RequestProgress) Record(provider, model string) RequestProgress {
	return p.With(p.Get(provider, model).Next(""))
}

// Merge accepts absolute observations, never sums overlapping progress.
// Even an empty newer window is authoritative over all older models.
func (p RequestProgress) Merge(other RequestProgress) RequestProgress {
	if other.SessionID != p.SessionID || other.WindowID < p.WindowID {
		return p
	}
	if other.WindowID > p.WindowID {
		return other
	}
	retained := p.RetainedTurns
	if other.Revision > p.Revision {
		p, other = other, p
	}
	p.RetainedTurns = retained
	p.Inputs = p.Inputs.merge(other.Inputs)
	p.JobOutputs = p.JobOutputs.merge(other.JobOutputs)
	for _, item := range other.Models {
		if item.Generation == p.WindowID && item.Count > 0 {
			p = p.With(item)
		}
	}
	return p
}
