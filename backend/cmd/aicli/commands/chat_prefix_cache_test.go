package commands

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/privacy"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestChatPrefixCacheSelectionLifecycle(t *testing.T) {
	s := &ChatSession{RuntimeSession: runtimechat.NewSession("test"), ProviderName: "one",
		Model: "a", Provider: agentconfig.Provider{Protocol: "openai", BaseURL: "https://a.example"}}
	catalog := ensureFunctionCatalog(s)
	catalog.RegisterFunction(&testFunction{name: "view"})
	catalog.RegisterFunction(&testFunction{name: "grep"})
	choose := func() *aicliFunctionSelection {
		return stableSharedFunctionSelection(s, freezeChatRoute(s))
	}
	a := choose()
	require.Equal(t, []string{"grep", "view"}, a.FinalFunctionNames)
	first := s.sharedPrefixes.entries[0].selection
	a.Schemas[0]["parameters"].(map[string]any)["type"] = "changed"
	a.FinalFunctionNames[0] = "injected"
	s.Model, s.Provider.Protocol = "b", "codex"
	choose()
	require.Len(t, s.sharedPrefixes.entries, 2)
	s.Model, s.Provider.Protocol = "a", "openai"
	again := choose()
	require.Same(t, first, s.sharedPrefixes.entries[0].selection)
	require.Equal(t, "grep", again.FinalFunctionNames[0])
	require.Equal(t, "object", again.Schemas[0]["parameters"].(map[string]any)["type"])

	rollback := s.RuntimeSession.ApplyCompactHistory([]types.Message{*types.NewSystemMessage("summary")})
	rollback()
	choose()
	require.Same(t, first, s.sharedPrefixes.entries[0].selection)
	s.RuntimeSession.ApplyCompactHistory([]types.Message{*types.NewSystemMessage("summary")})
	choose()
	require.Len(t, s.sharedPrefixes.entries, 1)
	require.NotSame(t, first, s.sharedPrefixes.entries[0].selection)
	require.Equal(t, 1, s.sharedPrefixes.window.window)
	require.Equal(t, 1, s.sharedPrefixes.window.epoch)
	s.Model = "b"
	choose()
	require.Len(t, s.sharedPrefixes.entries, 2)

	p := policy.NewToolExecutionPolicy([]string{"view"}, false)
	catalog.SetToolPolicy(p)
	defs := stableSharedToolDefinitions(s)
	require.Len(t, defs, 1)
	require.Equal(t, "view", defs[0].Name)
	require.Len(t, s.sharedPrefixes.entries, 1)
	p.DeniedTools = map[string]bool{"view": true}
	require.Empty(t, choose().Schemas)
	require.Empty(t, stableSharedToolDefinitions(s))
	catalog.SetToolPolicy(nil)
	choose()
	catalog.RemoveFunction("grep")
	require.Equal(t, []string{"view"}, choose().FinalFunctionNames)
}

func TestChatPrefixCacheScopeAndFrozenAccount(t *testing.T) {
	s := &ChatSession{Model: "m", ProviderName: "a", Provider: agentconfig.Provider{
		Protocol: "openai", BaseURL: "https://a.example", APIKeys: []string{"one", "two"},
	}}
	require.Zero(t, chatPrefixRoute(s), "unresolved pool cannot identify one account")
	route := freezeChatRoute(s)
	require.Len(t, s.Provider.APIKeys, 2)
	scope := chatPrefixRoute(route)
	require.NotZero(t, scope)
	key := route.Provider.GetAPIKey()
	require.Contains(t, s.Provider.APIKeys, key)
	for range 12 {
		require.Equal(t, key, adapterAdapterConfig(route).APIKey)
		require.Equal(t, scope, chatPrefixRoute(route))
	}
	for _, mutate := range []func(*ChatSession){
		func(r *ChatSession) { r.Provider.APIKeys = []string{"other"} },
		func(r *ChatSession) { r.Provider.Headers = map[string]string{"x-account": "two"} },
		func(r *ChatSession) { r.Provider.BaseURL += "/other" },
		func(r *ChatSession) { r.Provider.Compatibility.Profile = "dialect" },
		func(r *ChatSession) { r.Provider.GlobalPrivacy = &privacy.Config{Enabled: true} },
		func(r *ChatSession) { r.Provider.Protocol = "anthropic" },
	} {
		other := freezeChatRoute(route)
		mutate(other)
		require.NotEqual(t, scope, chatPrefixRoute(other))
	}
}

func TestChatPrefixCacheBoundsAndSchema(t *testing.T) {
	s := &ChatSession{Model: "first"}
	version := new(byte)
	load := func(model, description string) *aicliFunctionSelection {
		s.Model = model
		return s.sharedPrefixes.selectTools(chatPrefixWindow{}, chatPrefixRoute(s), version,
			&aicliFunctionSelection{Schemas: []map[string]any{{"name": "view", "description": description}}})
	}
	load("first", "read")
	first := s.sharedPrefixes.entries[0].selection
	for i := 1; i < maxChatPrefixRoutes; i++ {
		load(fmt.Sprint(i), "read")
	}
	load("first", "read")
	require.Same(t, first, s.sharedPrefixes.entries[0].selection)
	load("new", "read")
	require.Len(t, s.sharedPrefixes.entries, maxChatPrefixRoutes)
	require.Same(t, first, s.sharedPrefixes.entries[1].selection)
	require.Equal(t, "changed", load("first", "changed").Schemas[0]["description"])
	require.NotSame(t, first, s.sharedPrefixes.entries[0].selection)
	large := strings.Repeat("x", maxChatPrefixBytes/2)
	load("large", large)
	load("large2", large)
	require.Len(t, s.sharedPrefixes.entries, 1)
	require.Len(t, load("large2", large+large).Schemas, 1)
	require.Empty(t, s.sharedPrefixes.entries)
}

func TestChatPrefixCacheLateResponse(t *testing.T) {
	s := &ChatSession{RuntimeSession: runtimechat.NewSession("test")}
	start := func(content string) chatPrefixAttempt {
		var prefix llm.RequestPrefix
		ctx := llm.WithRequestPrefixObserver(t.Context(), func(p llm.RequestPrefix) { prefix = p })
		_, err := llm.MarshalOutboundRequest(ctx, "openai", map[string]any{"messages": []any{content}}, privacy.Config{})
		require.NoError(t, err)
		return s.sharedPrefixes.begin(currentPrefixWindow(s), chatPrefixRoute(s), prefix)
	}
	old := start("old")
	start("new").commit(s)
	old.commit(s)
	require.Equal(t, 1, start("new").matched)
	stale := start("invalid")
	s.RuntimeSession.ClearHistory()
	require.Equal(t, "cold", start("fresh").reason)
	start("fresh").commit(s)
	stale.commit(s)
	require.Equal(t, 1, start("fresh").matched)
	resetStableSharedToolSurface(s)
	stale.commit(s)
	require.Empty(t, s.sharedPrefixes.entries)
}
