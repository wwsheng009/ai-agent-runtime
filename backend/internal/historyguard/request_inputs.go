package historyguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// InputConsumption is shared by all model buckets in a window. Missing means
// historical/unknown, false means admitted, true means consumed. Keep receipts
// only for retained rows so a stale display save cannot rearm a submission.
// Like Models, this map is immutable after publication.
type InputConsumption map[string]bool

func (c InputConsumption) Pending(msg types.Message) bool {
	done, known := c[types.MessageID(msg)]
	return known && !done && types.ConversationRole(msg) == "user"
}

func (c InputConsumption) retained(history []types.Message) InputConsumption {
	if len(c) == 0 {
		return nil
	}
	var out InputConsumption
	for _, msg := range history {
		id := types.MessageID(msg)
		if done, known := c[id]; known && types.ConversationRole(msg) == "user" {
			if out == nil {
				out = make(InputConsumption)
			}
			out[id] = done
		}
	}
	return out
}

func (c InputConsumption) merge(other InputConsumption) InputConsumption {
	if len(c) == 0 {
		return other
	}
	var out InputConsumption
	for id, done := range other {
		if current, known := c[id]; known && (current || !done) {
			continue
		}
		if out == nil {
			out = maps.Clone(c)
		}
		out[id] = done
	}
	if out == nil {
		return c
	}
	return out
}

// AdmitInputs registers only explicitly submitted, already identified rows.
// Never call this with a replay/history slice. Registration is not a request.
func (p RequestProgress) AdmitInputs(messages ...types.Message) RequestProgress {
	var added InputConsumption
	for _, msg := range messages {
		id := types.MessageID(msg)
		if _, known := p.Inputs[id]; known || id == "" || types.ConversationRole(msg) != "user" {
			continue
		}
		if added == nil {
			added = make(InputConsumption)
		}
		added[id] = false
	}
	p.Inputs = p.Inputs.merge(added)
	return p
}

// PendingStart protects the whole suffix from the first pending row, even
// across intervening assistant/tool rows. A partial projection cannot replace
// a window if any pending ID is missing or ambiguous.
func (c InputConsumption) PendingStart(history []types.Message) (int, error) {
	start := len(history)
	var missing map[string]bool
	for id, done := range c {
		if !done {
			if missing == nil {
				missing = make(map[string]bool)
			}
			missing[id] = true
		}
	}
	if len(missing) == 0 {
		return start, nil
	}
	for i, msg := range history {
		id := types.MessageID(msg)
		if done, known := c[id]; !known || done {
			continue
		}
		if !missing[id] || types.ConversationRole(msg) != "user" {
			return 0, errors.New("ambiguous pending input in conversation window")
		}
		delete(missing, id)
		start = min(start, i)
	}
	if len(missing) > 0 {
		return 0, errors.New("pending input missing from conversation window")
	}
	return start, nil
}

// ValidateReplacement requires a one-to-one ordered copy of pending inputs.
// Compare payloads only after matching identities, never to infer identity.
func (c InputConsumption) ValidateReplacement(before, after []types.Message) error {
	i, err := c.PendingStart(before)
	if err != nil || i == len(before) {
		return err
	}
	j, err := c.PendingStart(after)
	if err != nil {
		return err
	}
	for _, row := range before[i:] {
		if !c.Pending(row) {
			continue
		}
		for j < len(after) && !c.Pending(after[j]) {
			j++
		}
		if j == len(after) || types.MessageID(row) != types.MessageID(after[j]) ||
			row.Content != after[j].Content || !slices.Equal(row.ContentParts, after[j].ContentParts) ||
			!sameInputImages(row.Metadata, after[j].Metadata) {
			return errors.New("pending input changed during window replacement")
		}
		j++
	}
	return nil
}

// Older messages can carry their only image references in metadata. Compare
// the JSON shape: SQLite reloads []map[string]any as []any.
func sameInputImages(a, b types.Metadata) bool {
	left, right := a[types.MetadataKeyInputImages], b[types.MetadataKeyInputImages]
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	x, err := json.Marshal(left)
	if err != nil {
		return false
	}
	y, err := json.Marshal(right)
	return err == nil && bytes.Equal(x, y)
}

// RequestBinding freezes the semantic IDs present at the send boundary. A
// later admission cannot change the source of an already running request.
type RequestBinding struct {
	session    string
	base       RequestCount
	inputs     []string
	Sent       SentWindow
	JobOutputs JobOutputProgress
}

func (p RequestProgress) BindRequest(provider, model string, sent []types.Message) RequestBinding {
	b := RequestBinding{session: p.SessionID, base: p.Get(provider, model)}
	b.Sent.Known = true
	for _, msg := range sent {
		b.Sent.count(msg)
		if len(p.Inputs) != 0 && p.Inputs.Pending(msg) {
			b.inputs = append(b.inputs, types.MessageID(msg))
		}
	}
	return b
}

func (b RequestBinding) Source() RequestSource {
	if len(b.inputs) != 0 {
		return RequestFromUser
	}
	return RequestFromAssistant
}

func (p RequestProgress) CommitRequest(b RequestBinding) RequestProgress {
	if p.SessionID != b.session || p.Get(b.base.Provider, b.base.Model) != b.base {
		return p // stale generation or duplicate completion
	}
	if len(b.inputs) > 0 {
		for _, id := range b.inputs {
			if done, known := p.Inputs[id]; !known || done {
				return p
			}
		}
		p.Inputs = maps.Clone(p.Inputs)
		for _, id := range b.inputs {
			p.Inputs[id] = true
		}
	}
	next := b.base.Next(b.Source())
	next.Sent = b.Sent
	p.JobOutputs = p.JobOutputs.merge(b.JobOutputs)
	return p.With(next)
}
