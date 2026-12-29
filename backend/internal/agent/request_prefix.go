package agent

import (
	"crypto/sha256"
	"slices"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Actors create a new loop for each run. Keep just the last successful
// projection on the agent, never in the session or canonical transcript.
// Compare within the conversation window, not the provider cache generation:
// withdrawing an unconsumed prompt rotates the key without replacing the
// window. Matching digests never authorize a cache hit or transport reuse.
type requestPrefixWindow struct {
	session, provider, model string
	window                   int
}

type requestPrefixState struct {
	requestPrefixWindow
	sequence  uint64
	requestID string
	wire      llm.RequestPrefix
	recall    recallPosition
}

func (a *Agent) beginRequestPrefix(w requestPrefixWindow) requestPrefixState {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.requestPrefix.sequence++
	if w.session == "" || w != a.requestPrefix.requestPrefixWindow {
		return requestPrefixState{requestPrefixWindow: w, sequence: a.requestPrefix.sequence}
	}
	return a.requestPrefix
}

func (a *Agent) commitRequestPrefix(prev requestPrefixState, id string, wire llm.RequestPrefix, recall recallPosition) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if prev.sequence != a.requestPrefix.sequence {
		return // late completion of an older request
	}
	next := requestPrefixState{requestPrefixWindow: prev.requestPrefixWindow, sequence: prev.sequence}
	if prev.session != "" && wire.Bytes() <= 2<<20 {
		next.requestID, next.wire, next.recall = id, wire, recall
	}
	a.requestPrefix = next
}

// Only a position and a digest survive the turn. The current selector, not
// the previous request, supplies every byte and source proof of the block.
type recallPosition struct {
	userID string
	digest [sha256.Size]byte
}

// Position only the final, budgeted request view. The loop's prompt history
// keeps its snapshots in place for reuse, admission and revocation checks.
func positionProjectMemory(messages []types.Message, previous recallPosition) ([]types.Message, recallPosition) {
	firstUser, priorUser, stable, recall := -1, -1, -1, -1
	for i, msg := range messages {
		if msg.Role == "user" && types.ConversationRole(msg) == "user" {
			if firstUser < 0 {
				firstUser = i
			}
			if previous.userID != "" && types.MessageID(msg) == previous.userID {
				priorUser = i
			}
		}
		if !types.IsProjectMemoryProjection(msg) || msg.Metadata.GetInt("memory_version", 0) != 2 {
			continue
		}
		if msg.Metadata.GetString(types.MetadataKeyContextStage, "") == "project_memory" {
			stable = i
		} else {
			recall = i
		}
	}
	if firstUser < 0 || (stable < 0 && recall < 0) {
		return messages, recallPosition{}
	}
	// Insert only at a user boundary, never inside a tool exchange. Do not
	// lift historical data into privileged system/developer instructions.
	out := slices.Clone(messages)
	move := func(from, to int) {
		block := out[from]
		copy(out[to+1:from+1], out[to:from])
		out[to] = block
	}
	if stable > firstUser && (recall < 0 || stable < recall) {
		move(stable, firstUser+1)
		if priorUser > firstUser && priorUser < stable {
			priorUser++
		}
		stable = firstUser + 1
	}
	if recall < 0 {
		return out, recallPosition{}
	}
	digest := sha256.Sum256([]byte(out[recall].Content))
	if priorUser >= 0 && priorUser < recall && previous.digest == digest {
		at := priorUser + 1
		if at == stable {
			at++
		}
		if at <= recall {
			move(recall, at)
			return out, previous
		}
	}
	// A different recall stays at the new tail. Remember its position only
	// when it can be reproduced exactly after an identifiable user message.
	i := recall - 1
	if i == stable {
		i--
	}
	if i >= 0 && types.ConversationRole(out[i]) == "user" {
		return out, recallPosition{userID: types.MessageID(out[i]), digest: digest}
	}
	return out, recallPosition{}
}
