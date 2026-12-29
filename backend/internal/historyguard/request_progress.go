package historyguard

import (
	"encoding/json"
	"strings"
)

const RequestProgressKey = "compact_request_progress"

func CountsRequests(mode string) bool {
	return strings.EqualFold(strings.TrimSpace(mode), "request")
}

// RequestProgress is session-local, not a provider quota. Use separate fields
// for the two names: provider and model IDs can themselves contain slashes.
// Snapshots stored in session context are immutable, even across shallow clones.
type RequestProgress struct {
	SessionID string         `json:"session_id"`
	Models    []RequestCount `json:"models"`
}

type RequestCount struct {
	Provider          string `json:"provider"`
	Model             string `json:"model"`
	Count             int    `json:"request_count"`
	Generation        int    `json:"compact_generation"`
	UserRequests      int    `json:"user_requests,omitempty"`
	AssistantRequests int    `json:"assistant_requests,omitempty"`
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

func (item RequestCount) Reset() RequestCount {
	return RequestCount{Provider: item.Provider, Model: item.Model, Generation: item.Generation + 1}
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
	}
	if progress.SessionID != sessionID {
		return empty // e.g. a fork carrying a copy of its parent's context
	}
	return progress
}

func (p RequestProgress) Get(provider, model string) RequestCount {
	provider, model = strings.TrimSpace(provider), strings.TrimSpace(model)
	for _, item := range p.Models {
		if item.Provider == provider && item.Model == model && item.Count >= 0 && item.Generation >= 0 {
			return item
		}
	}
	return RequestCount{Provider: provider, Model: model}
}

func (p RequestProgress) With(item RequestCount) RequestProgress {
	p.Models = append([]RequestCount(nil), p.Models...)
	for i, current := range p.Models {
		if current.Provider == item.Provider && current.Model == item.Model {
			p.Models[i] = item
			return p
		}
	}
	p.Models = append(p.Models, item)
	return p
}

func (p RequestProgress) Record(provider, model string) RequestProgress {
	return p.With(p.Get(provider, model).Next(""))
}

func (p RequestProgress) Reset(provider, model string) RequestProgress {
	return p.With(p.Get(provider, model).Reset())
}
