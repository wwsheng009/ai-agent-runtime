package commands

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"sync"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
)

const (
	maxChatPrefixRoutes = 6
	maxChatPrefixBytes  = 2 << 20 // encoded selections + retained digests
)

type chatPrefixWindow struct {
	session string
	window  int
	epoch   int
}

func currentPrefixWindow(s *ChatSession) chatPrefixWindow {
	w, _ := chatRuntimeSessionRead(s, func(r *runtimechat.Session) chatPrefixWindow {
		return chatPrefixWindow{
			session: r.ID, window: r.RequestProgress().WindowID,
			epoch: chatContextIntValue(r.Metadata.Context, agent.PromptCacheEpochSessionContextKey),
		}
	})
	return w
}

type chatPrefixKey [sha256.Size]byte

// The route digest is local only. Never keep headers, account material or
// endpoint strings in cache entries, or use this digest as a provider key.
func chatPrefixRoute(s *ChatSession) chatPrefixKey {
	p := &s.Provider
	keys := p.GetAllAPIKeys()
	if len(keys) > 1 {
		// No account has been selected yet, e.g. a standalone compaction.
		return chatPrefixKey{}
	}
	key := ""
	if len(keys) == 1 {
		key = keys[0]
	}
	account := llm.NativeReplayScope(s.ProviderName, s.Model, p.BaseURL, p.APIPath, p.Compatibility.Profile, key)
	policy := llm.ProviderMessagePrivacy(p, s.RequestedModel, s.Model)
	data, err := json.Marshal([]any{account, p.GetProtocol(), s.BaseURL, s.SessionUserID, effectiveChatProviderHeaders(s), policy})
	if err != nil {
		return chatPrefixKey{}
	}
	return sha256.Sum256(data)
}

type chatPrefixEntry struct {
	route, surface chatPrefixKey
	selection      *aicliFunctionSelection
	selectionBytes int
	wire           llm.RequestPrefix
	attempt        uint64
}

type chatPrefixCache struct {
	mu      sync.Mutex
	window  chatPrefixWindow
	version *byte
	entries []*chatPrefixEntry // most recently used first
}

// Called with mu held. A different window can never find a prior snapshot,
// even on routes that haven't been selected since the checkpoint.
func (c *chatPrefixCache) touch(w chatPrefixWindow, route chatPrefixKey) *chatPrefixEntry {
	if c.window != w {
		c.window, c.entries = w, nil
	}
	for i, entry := range c.entries {
		if entry.route == route {
			copy(c.entries[1:i+1], c.entries[:i])
			c.entries[0] = entry
			return entry
		}
	}
	entry := &chatPrefixEntry{route: route}
	c.entries = slices.Insert(c.entries, 0, entry)
	return entry
}

func (c *chatPrefixCache) trim() {
	remaining := maxChatPrefixBytes
	for i, entry := range c.entries {
		remaining -= entry.selectionBytes + entry.wire.Bytes()
		if i >= maxChatPrefixRoutes || remaining < 0 {
			clear(c.entries[i:])
			c.entries = c.entries[:i]
			return
		}
	}
}

func (c *chatPrefixCache) selectTools(w chatPrefixWindow, route chatPrefixKey, version *byte, visible *aicliFunctionSelection) *aicliFunctionSelection {
	raw, err := json.Marshal(visible)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.version != version {
		c.entries, c.version = nil, version
	}
	if err != nil || route == (chatPrefixKey{}) || len(raw) > maxChatPrefixBytes {
		c.entries = slices.DeleteFunc(c.entries, func(e *chatPrefixEntry) bool { return e.route == route })
		return cloneFunctionSelection(projectMutationFunctions(visible))
	}
	key := sha256.Sum256(raw)
	entry := c.touch(w, route)
	if entry.selection == nil || entry.surface != key {
		selection := projectMutationFunctions(visible)
		data, err := json.Marshal(selection)
		if err != nil || len(data)+entry.wire.Bytes() > maxChatPrefixBytes {
			c.entries = slices.Delete(c.entries, 0, 1)
			return cloneFunctionSelection(selection)
		}
		*entry = chatPrefixEntry{
			route: route, surface: key, selection: cloneFunctionSelection(selection),
			selectionBytes: len(data), attempt: entry.attempt + 1,
		}
	}
	c.trim()
	return cloneFunctionSelection(entry.selection)
}

// Bind the observation to this exact entry and attempt. A late response
// cannot restore an evicted surface, cross windows, or overwrite a newer send.
type chatPrefixAttempt struct {
	window         chatPrefixWindow
	entry          *chatPrefixEntry
	id             uint64
	next           llm.RequestPrefix
	matched, prior int
	reason         string
}

func (c *chatPrefixCache) begin(w chatPrefixWindow, route chatPrefixKey, next llm.RequestPrefix) chatPrefixAttempt {
	if route == (chatPrefixKey{}) {
		return chatPrefixAttempt{reason: "unavailable"}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.touch(w, route)
	c.trim()
	entry.attempt++
	matched, prior, reason := next.Compare(entry.wire)
	return chatPrefixAttempt{window: w, entry: entry, id: entry.attempt, next: next,
		matched: matched, prior: prior, reason: reason}
}

func (a chatPrefixAttempt) commit(s *ChatSession) {
	if a.entry == nil || a.window != currentPrefixWindow(s) {
		return
	}
	c := &s.sharedPrefixes
	c.mu.Lock()
	defer c.mu.Unlock()
	if a.window != c.window || a.entry.attempt != a.id || !slices.Contains(c.entries, a.entry) {
		return
	}
	if a.reason == "unavailable" || a.entry.selectionBytes+a.next.Bytes() > maxChatPrefixBytes {
		a.entry.wire = llm.RequestPrefix{}
		return
	}
	a.entry.wire = a.next
	c.trim()
}
