package llm

import (
	"context"
	"crypto/sha256"
	"encoding/json"

	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
)

type requestPrefixKey struct{}

// WithRequestPrefixObserver measures the full projection after dialect and
// privacy processing, before transport-specific deltas. It neither retains
// plaintext nor grants permission to omit any part of a subsequent request.
func WithRequestPrefixObserver(ctx context.Context, observe func(RequestPrefix)) context.Context {
	return context.WithValue(ctx, requestPrefixKey{}, observe)
}

// RequestPrefix is immutable after serialization. The zero value denotes
// absence of a usable baseline, not an empty or fully matching request.
type RequestPrefix struct {
	Codex  historyguard.CodexInput
	field  string
	route  string // local account/endpoint digest, never exported
	items  []prefixItem
	static [5][sha256.Size]byte
	gemini []struct {
		Parts []prefixItem `json:"parts"`
	}
}

type prefixItem [sha256.Size]byte

// Hash the actual encoded item without materializing a second message tree
// or copying potentially large tool results / images into RawMessages.
func (d *prefixItem) UnmarshalJSON(raw []byte) error {
	*d = sha256.Sum256(raw)
	return nil
}

func (p *RequestPrefix) add(key string, encoded []byte) {
	switch key {
	case "messages", "input", "contents":
		if p.field != "" {
			// Multiple candidate arrays are ambiguous. Fail closed.
			p.items = nil
			return
		}
		p.field = key
		if json.Unmarshal(encoded, &p.items) != nil {
			p.items = nil
		} else if key == "contents" {
			// Adjacent user inputs (including memory) share one Gemini
			// content. Locate changes within that item without counting a
			// partial match as a matching item.
			if json.Unmarshal(encoded, &p.gemini) != nil {
				p.gemini = nil
			}
		}
	case "instructions":
		p.static[0] = sha256.Sum256(encoded)
	case "system":
		p.static[1] = sha256.Sum256(encoded)
	case "systemInstruction":
		p.static[2] = sha256.Sum256(encoded)
	case "tools":
		p.static[3] = sha256.Sum256(encoded)
	case "functions":
		p.static[4] = sha256.Sum256(encoded)
	}
}

func (p RequestPrefix) Bytes() int {
	n := (len(p.static)+cap(p.items))*sha256.Size + len(p.route) + cap(p.gemini)*24
	for _, item := range p.gemini {
		n += cap(item.Parts) * sha256.Size
	}
	return n
}

// Compare reports a common prefix in complete wire items, not tokens, source
// messages, a cache hit, or a valid WebSocket continuation.
func (p RequestPrefix) Compare(previous RequestPrefix) (matched, prior int, reason string) {
	prior = len(previous.items)
	switch {
	case len(p.items) == 0:
		return 0, prior, "unavailable"
	case prior == 0 || p.route != previous.route:
		return 0, 0, "cold"
	case p.field != previous.field || p.static != previous.static:
		return 0, prior, "layout_changed"
	}
	for matched < min(prior, len(p.items)) && p.items[matched] == previous.items[matched] {
		matched++
	}
	if matched < prior {
		return matched, prior, "input_changed"
	}
	return matched, prior, "prefix_preserved"
}
