package runtimeapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
)

func TestAgentChatWorkspaceRecallWithBoundDirectory(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte("func WorkspaceMarker() {}"), 0600))
	for _, tc := range []struct {
		name, mode       string
		actor, react, on bool
	}{
		{"default orchestration", "", false, false, false},
		{"default direct ReAct", "", false, true, false},
		{"default session actor", "", true, true, false},
		{"disabled session actor", "disabled", true, true, false},
		{"enabled session actor", "signals", true, true, true},
		{"enabled orchestration", "signals", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewHandler(skill.NewRegistry(nil), nil, nil)
			cfg := runtimecfg.DefaultRuntimeConfig()
			cfg.Workspace.Enabled = tc.mode != ""
			cfg.Workspace.Mode = tc.mode
			h.SetRuntimeConfig(cfg, "")
			provider := &testLLMProvider{name: "test-model", content: "ok"}
			rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model"})
			require.NoError(t, rt.RegisterProvider("test-model", provider))
			h.SetLLMRuntime(rt)
			if tc.actor {
				manager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
				defer manager.Stop()
				h.SetSessionManager(manager)
			}
			body := fmt.Sprintf(`{"messages":[{"role":"user","content":"check main.go"}],"enable_react":%t,"user_id":"ws-user","workspace_path":%q}`, tc.react, dir)
			rec := httptest.NewRecorder()
			h.AgentChat(rec, httptest.NewRequest(http.MethodPost, "/api/agent/chat", strings.NewReader(body)))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.NotEmpty(t, provider.requests)
			messages := provider.requests[0].Messages
			require.Equal(t, tc.on, messageListContainsText(messages, "WorkspaceMarker"))
			require.Equal(t, tc.on && tc.react, messageListContainsText(messages, "Workspace recall:"))
			require.Equal(t, tc.on && !tc.react, messageListContainsText(messages, "Workspace context:"))
		})
	}
}

func TestWorkspaceContextRequiresOptIn(t *testing.T) {
	dir := t.TempDir()
	// Even the ordinary greeting matches the file if the signal gate is bypassed.
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("// hello there\npackage demo\nfunc SearchDocs() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, mode, override, query string
		enabled, want               bool
	}{
		{"default", "", "", "search docs", false, false},
		{"disabled", "disabled", "", "search docs", true, false},
		{"invalid", "unexpected", "", "search docs", true, false},
		{"no signal", "", "", "hello there", true, false},
		{"no match", "signals", "", "missing.go", true, false},
		{"signals", "", "", "search docs", true, true},
		{"context override", "broad", "disabled", "search docs", true, false},
		{"broad", "", "broad", "hello there", false, true},
		{"workspace mode", " signals ", "", "search docs", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := runtimecfg.DefaultRuntimeConfig()
			cfg.Workspace.Enabled, cfg.Workspace.Mode = tc.enabled, tc.mode
			cfg.Context.WorkspaceMode = tc.override
			ctx, err := (&Handler{}).buildWorkspaceContext(dir, tc.query, cfg)
			if err != nil || (ctx != nil) != tc.want {
				t.Fatalf("got context=%t err=%v, want context=%t", ctx != nil, err, tc.want)
			}
			if tc.want && !strings.Contains(ctx.Summary, "SearchDocs") {
				t.Fatalf("missing symbol: %s", ctx.Summary)
			}
		})
	}
}

func TestWorkspaceRecallReadsOnlyRequestedFileAndReflectsEdits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "focus.go")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("func Unrelated() {}"), 0600); err != nil {
		t.Fatal(err)
	}
	h := &Handler{}
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Workspace.Enabled = true
	for _, version := range []string{"First", "Second"} {
		if err := os.WriteFile(path, []byte("func "+version+"() {}"), 0600); err != nil {
			t.Fatal(err)
		}
		ctx, err := h.buildWorkspaceContext(dir, "check focus.go", cfg)
		if err != nil || ctx == nil || len(ctx.Files) != 1 || ctx.Files[0] != path ||
			len(ctx.Symbols) != 1 || ctx.Symbols[0].Name != version || len(ctx.References) != 0 {
			t.Fatalf("expected only %s from focus.go, got %+v, err=%v", version, ctx, err)
		}
	}
}

// Measure a cold request with a bound directory, not repeated cache hits.
func BenchmarkChatWorkspaceCold(b *testing.B) {
	dir := b.TempDir()
	body := []byte("package demo\nfunc SearchDocs() {}\n" + strings.Repeat("// call SearchDocs()\n", 1000))
	for i := range 64 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file%d.go", i)), body, 0600); err != nil {
			b.Fatal(err)
		}
	}
	for _, mode := range []string{"default", "disabled", "signals"} {
		b.Run(mode, func(b *testing.B) {
			cfg := runtimecfg.DefaultRuntimeConfig()
			cfg.Workspace.Enabled = mode != "default"
			if mode == "disabled" {
				cfg.Workspace.Mode = mode
			}
			b.ReportAllocs()
			for b.Loop() {
				h := &Handler{}
				ctx, err := h.buildWorkspaceContext(dir, "search docs file42.go", cfg)
				if err != nil {
					b.Fatal(err)
				}
				runtime.KeepAlive(ctx)
			}
		})
	}
}
