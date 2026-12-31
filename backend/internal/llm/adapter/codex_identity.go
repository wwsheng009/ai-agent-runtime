package adapter

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf16"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/buildinfo"
)

// SessionContext is a value snapshot, never reconstructed from metadata or cache keys.
// The zero value is an unclassified request and deliberately uses the old path.
type SessionContext struct {
	ThreadID, RootID, ParentThreadID string
	TurnID, ParentTurnID, RootTurnID string
	ThreadSource                     string
	SubagentKind                     string
	Epoch                            int
	CompactStrategy                  string
	CompactCacheKey                  string
	Compaction                       CompactionContext
}

type CompactionContext struct {
	Trigger        string `json:"trigger,omitempty"`
	Reason         string `json:"reason,omitempty"`
	Implementation string `json:"implementation"`
	Phase          string `json:"phase,omitempty"`
}

func (s SessionContext) AtEpoch(epoch int) SessionContext {
	s.Epoch = max(0, epoch)
	return s
}

func (s SessionContext) HasBusinessTurn() bool {
	return validIdentityID(s.ThreadID) && validIdentityID(s.TurnID)
}

// CodexIdentityMetadata is built once after model selection. Private maps are
// read-only; both the header and body builders return independent copies.
type CodexIdentityMetadata struct {
	compacted       bool
	thread          string
	full            bool
	headers, client map[string]string
	err             error
}

// NewCodexTitleIdentity keeps provider routing/auth templates but never the
// chat's resolved headers. The wire cache key and the temporary thread own
// their affinity headers even when the chat has configured static overrides.
func NewCodexTitleIdentity(s SessionContext, policy agentconfig.CodexConfig, templates map[string]string, provider, model string) CodexIdentityMetadata {
	// Only the standalone title task defaults to full so it can identify
	// itself as thread_title. An explicit mode always wins. This local copy
	// must not upgrade the provider's legacy default for normal chat.
	if policy.IdentityMode == "" {
		policy.IdentityMode = "full"
	}
	ctx := agentconfig.HeaderTemplateContext{
		SessionID: s.ThreadID, Client: buildinfo.Originator(), Provider: provider, Model: model,
	}
	filtered := make(map[string]string, len(templates))
	for key, value := range templates {
		key = strings.TrimSpace(key)
		if reservedIdentityKey(key) || strings.EqualFold(key, CodexResponsesLiteHeader) {
			continue
		}
		switch strings.ToLower(key) {
		case "thread-id", "session-id", "x-client-request-id", "x-parent-session-id":
			continue
		case "x-session-id", "x-session-affinity", "x-opencode-session":
			value = agentconfig.HeaderTemplateSessionID
		}
		filtered[key] = value
	}
	if policy.IdentityMode == "legacy" {
		// Do not add thread headers in legacy mode, or fall back to the
		// provider's pre-expanded chat headers when the filtered map is empty.
		return CodexIdentityMetadata{headers: agentconfig.ResolveHeaderTemplates(filtered, ctx)}
	}
	return NewCodexIdentity(s, policy, filtered, ctx)
}

func NewCodexIdentity(s SessionContext, policy agentconfig.CodexConfig, templates map[string]string, ctx agentconfig.HeaderTemplateContext) CodexIdentityMetadata {
	if !validIdentityID(s.ThreadID) || policy.IdentityMode == "" || policy.IdentityMode == "legacy" {
		return CodexIdentityMetadata{compacted: s.CompactStrategy != ""}
	}
	id := CodexIdentityMetadata{thread: s.ThreadID, full: policy.IdentityMode == "full", compacted: s.CompactStrategy != ""}
	if id.err = policy.Validate("codex", templates); id.err != nil {
		return id
	}
	ctx.SessionID, ctx.ParentSessionID, ctx.Client = s.ThreadID, s.ParentThreadID, buildinfo.Originator()
	id.headers = make(map[string]string)
	if id.full {
		id.project(s)
	}
	overrides := agentconfig.ResolveHeaderTemplates(templates, ctx)
	for key, value := range overrides {
		// Validate already rejected conflicting templates. Keep the projected
		// value (including omission for an unverified parent) for exact aliases.
		if policy.ProjectsHeader(key) {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "thread-id", "session-id", "x-client-request-id":
			if !validIdentityID(value) {
				continue
			}
		}
		setHeaderValueCaseInsensitive(id.headers, strings.TrimSpace(key), value)
	}
	return id
}

func validIdentityID(v string) bool { return validCodexHeaderID(v) && !strings.ContainsAny(v, "{}") }

func (id CodexIdentityMetadata) buildHeaders(base map[string]string) map[string]string {
	headers := mergeHeaderMaps(base, id.headers)
	if id.thread == "" {
		return headers
	}
	thread := getHeaderValueCaseInsensitive(headers, "Thread-Id")
	if thread == "" {
		thread = id.thread
		headers["Thread-Id"] = thread
	}
	if getHeaderValueCaseInsensitive(headers, "X-Client-Request-Id") == "" {
		headers["X-Client-Request-Id"] = thread
	}
	return headers
}

func (id *CodexIdentityMetadata) project(s SessionContext) {
	window := fmt.Sprintf("%s:%d", s.ThreadID, max(0, s.Epoch))
	client := map[string]string{"thread_id": s.ThreadID}
	id.client = client
	compatibility := func(key, value string) {
		if value != "" {
			client[key] = value
			id.headers[key] = value
		}
	}
	compatibility("originator", buildinfo.Originator())
	if validIdentityID(window) {
		compatibility("x-codex-window-id", window)
	}
	if !validIdentityID(s.RootID) {
		slog.Debug("Codex request identity reduced", "reason", "unverified_lineage")
		return
	}
	turn := map[string]any{"session_id": s.RootID, "thread_id": s.ThreadID, "window_id": window, "window_number": max(0, s.Epoch), "request_kind": "turn"}
	if s.ThreadSource != "" {
		turn["thread_source"] = s.ThreadSource
	}
	client["session_id"] = s.RootID
	if validIdentityID(s.TurnID) {
		client["turn_id"], turn["turn_id"] = s.TurnID, s.TurnID
		if s.RootID == s.ThreadID && s.ParentThreadID == "" && s.SubagentKind == "" && (s.RootTurnID == "" || s.RootTurnID == s.TurnID) {
			client["root_turn_id"], turn["root_turn_id"] = s.TurnID, s.TurnID
		}
		for k, v := range map[string]string{"parent_turn_id": s.ParentTurnID, "root_turn_id": s.RootTurnID} {
			if validIdentityID(v) && validIdentityID(s.ParentThreadID) {
				client[k], turn[k] = v, v
			}
		}
	}
	if validIdentityID(s.ParentThreadID) {
		turn["parent_thread_id"] = s.ParentThreadID
		compatibility("x-codex-parent-thread-id", s.ParentThreadID)
	}
	switch s.SubagentKind {
	case "thread_spawn":
		compatibility("x-openai-subagent", "collab_spawn")
		turn["subagent_kind"] = s.SubagentKind
	case "review", "compact", "memory_consolidation":
		compatibility("x-openai-subagent", s.SubagentKind)
		turn["subagent_kind"] = s.SubagentKind
	}
	if s.Compaction.Implementation != "" {
		turn["request_kind"], turn["compaction"] = "compaction", s.Compaction
	}
	body, _ := json.Marshal(turn)
	client["x-codex-turn-metadata"] = string(body)
	if header := codexTurnHeader(turn); header != "" {
		id.headers["x-codex-turn-metadata"] = header
	}
}

const codexTurnHeaderLimit = 8096

func codexTurnHeader(turn map[string]any) string {
	encode := func() string {
		raw, _ := json.Marshal(turn)
		var b strings.Builder
		for _, r := range string(raw) {
			if r < 127 {
				b.WriteRune(r)
			} else {
				for _, u := range utf16.Encode([]rune{r}) {
					fmt.Fprintf(&b, `\u%04x`, u)
				}
			}
			if b.Len() > codexTurnHeaderLimit {
				return ""
			}
		}
		return b.String()
	}
	if v := encode(); v != "" {
		return v
	}
	// Body has already been encoded. Drop only optional descriptive fields.
	if c, ok := turn["compaction"].(CompactionContext); ok {
		c.Reason = ""
		turn["compaction"] = c
		if v := encode(); v != "" {
			return v
		}
	}
	slog.Debug("Codex turn header omitted", "reason", "ascii_byte_budget")
	return ""
}

func reservedIdentityKey(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "client_metadata", "session_id", "thread_id", "turn_id", "parent_thread_id",
		"parent_turn_id", "root_turn_id", "root_session_id", "parent_session_id",
		"subagent_kind", "request_kind", "window_id", "window_number", "context_window_id",
		"compaction", "originator", "x-codex-installation-id", "x-codex-window-id",
		"x-codex-turn-metadata", "x-codex-turn-state", "x-openai-subagent", "x-codex-parent-thread-id",
		"identity_mode", "session_id_source", "inherit_root_cache_key":
		return true
	}
	return false
}

func metadataStrings(raw any, client bool) (map[string]string, error) {
	out := make(map[string]string)
	add := func(k, v string) {
		if reservedIdentityKey(k) || !client && (isCodexReservedMetadataKey(k) || strings.TrimSpace(v) == "") {
			return
		}
		out[k] = v
	}
	switch m := raw.(type) {
	case map[string]string:
		for k, v := range m {
			add(k, v)
		}
	case map[string]any:
		for k, val := range m {
			v, ok := val.(string)
			if !ok {
				if client {
					return nil, fmt.Errorf("extra_body.client_metadata must contain only strings")
				}
				continue
			}
			add(k, v)
		}
	default:
		if client {
			return nil, fmt.Errorf("extra_body.client_metadata must be a string map")
		}
	}
	return out, nil
}

func (id CodexIdentityMetadata) Validate(metadata map[string]any) error {
	if id.err != nil {
		return id.err
	}
	if id.full {
		extra, _ := openAICompatibleMetadataObject(metadata, "extra_body")
		if raw, ok := extra["client_metadata"]; ok {
			_, err := metadataStrings(raw, true)
			return err
		}
	}
	return nil
}

func (id CodexIdentityMetadata) applyBody(request, extra map[string]any, responseMetadata any) {
	var client map[string]string
	if raw, ok := extra["client_metadata"]; ok {
		client, _ = metadataStrings(raw, true)
	}
	if client == nil {
		client = make(map[string]string)
	}
	for k, v := range id.client {
		client[k] = v
	}
	request["client_metadata"] = client
	for _, raw := range []any{extra["metadata"], responseMetadata} {
		if raw == nil {
			continue
		}
		if fields, _ := metadataStrings(raw, false); len(fields) > 0 {
			request["metadata"] = fields
		}
	}
}
