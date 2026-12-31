package commands

import (
	"bufio"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
)

type modelProbeTestPrompter struct {
	testLoginPrompter
	prompt func(label string) (string, error)
}

func (p *modelProbeTestPrompter) PromptText(label, current string, required bool) (string, error) {
	return p.prompt(label)
}

func modelProbeConsentServer(t *testing.T, image bool, lists, posts *atomic.Int32) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			lists.Add(1)
			if image {
				_, _ = io.WriteString(w, `{"data":[{"id":"custom-image-model"}]}`)
			} else {
				_, _ = io.WriteString(w, `{"data":[{"id":"m-test"}]}`)
			}
			return
		}
		posts.Add(1)
		if r.URL.Path == "/v1/chat/completions" {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestLoginModelProbeConsent(t *testing.T) {
	for _, tc := range []struct {
		name, answer                 string
		headless, yes, probe, skip   bool
		image, interrupt, wantPrompt bool
		wantPosts                    int32
	}{
		{name: "headless default", headless: true},
		{name: "headless opt in", headless: true, probe: true, wantPosts: 3},
		{name: "yes alone is not consent", yes: true},
		{name: "explicit opt in with yes", yes: true, probe: true, wantPosts: 3},
		{name: "explicit opt out", skip: true},
		{name: "only images", image: true},
		{name: "Enter", wantPrompt: true},
		{name: "decline", answer: "n", wantPrompt: true},
		{name: "unexpected input", answer: "1", wantPrompt: true},
		{name: "interrupted", answer: "yes", interrupt: true, wantPrompt: true},
		{name: "accept", answer: "y", wantPrompt: true, wantPosts: 3},
		{name: "accept uppercase", answer: " YES ", wantPrompt: true, wantPosts: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts, lists atomic.Int32
			server := modelProbeConsentServer(t, tc.image, &lists, &posts)
			req := autoProbeLoginTestRequest(t, server.URL)
			req.Interactive, req.Yes = !tc.headless, tc.yes
			req.ProbeModels, req.SkipModelProbe = tc.probe, tc.skip
			req.DryRun = !tc.interrupt
			prompts := 0
			req.Prompter = &modelProbeTestPrompter{prompt: func(label string) (string, error) {
				prompts++
				if lists.Load() != 1 || posts.Load() != 0 || prompts != 1 || !tc.wantPrompt {
					t.Fatalf("prompt %q: lists=%d probes=%d prompts=%d", label, lists.Load(), posts.Load(), prompts)
				}
				for _, want := range []string{"可能产生费用", "sol", "1 个模型", "3 次补全请求", "y/N", "回车跳过"} {
					if !strings.Contains(label, want) {
						t.Fatalf("prompt %q missing %q", label, want)
					}
				}
				if tc.interrupt {
					return tc.answer, io.EOF
				}
				return tc.answer, nil
			}}
			result, err := runProviderLogin(req)
			if posts.Load() != tc.wantPosts || lists.Load() != 1 || (prompts == 1) != tc.wantPrompt {
				t.Fatalf("lists=%d probes=%d prompts=%d err=%v", lists.Load(), posts.Load(), prompts, err)
			}
			if tc.interrupt {
				if !errors.Is(err, io.EOF) {
					t.Fatalf("expected cancellation, got %v", err)
				}
				for _, path := range []string{req.Config.ConfigFilePath, req.AuthStorePath} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatalf("unexpected write to %s", path)
					}
				}
				return
			}
			if err != nil || !result.ListVerified || (result.CallStatus == "verified") != (tc.wantPosts > 0) {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
	}
}

func TestChatScriptModelProbeConsentOnTerminal(t *testing.T) {
	oldTTY := chatIsInteractiveTerminal
	chatIsInteractiveTerminal = func() bool { return true }
	t.Cleanup(func() { chatIsInteractiveTerminal = oldTTY })

	var posts, lists atomic.Int32
	server := modelProbeConsentServer(t, false, &lists, &posts)

	cfg := chatModelAddTestConfig(t, filepath.Join(t.TempDir(), "config.yaml"), "alpha", "existing", []string{"existing"})
	seedChatRefreshableProvider(cfg, "alpha", server.URL)
	session := &ChatSession{
		Config:        cfg,
		ScriptedInput: newChatScriptedInput([]string{"/exit"}),
		InputReader:   bufio.NewReader(strings.NewReader("yes\n")),
	}
	login := "/login sol --protocol openai --api-key dummy --default-model m-test --skip-account --skip-site-detect --dry-run --base-url " + server.URL
	result, handled := executeStructuredLoginCommand(session, login)
	if text := ui.RenderDocumentPlain(result.Document()); !handled || !strings.Contains(text, "调用未验证") {
		t.Fatalf("script login: %s", text)
	}
	lines, _, err := runChatProviderRefresh(session, chatProviderRefreshRequest{Names: []string{"alpha"}, DryRun: true})
	if err != nil || !strings.Contains(strings.Join(lines, "\n"), "协议未确认") {
		t.Fatalf("script refresh: %v, %v", lines, err)
	}
	if lists.Load() != 2 || posts.Load() != 0 {
		t.Fatalf("script without opt-in: lists=%d probes=%d", lists.Load(), posts.Load())
	}
	result, _ = executeStructuredLoginCommand(session, login+" --probe-models")
	if text := ui.RenderDocumentPlain(result.Document()); !strings.Contains(text, "调用已验证") || posts.Load() != 3 {
		t.Fatalf("script opt-in: %s, probes=%d", text, posts.Load())
	}
	if line, _ := session.InputReader.ReadString('\n'); line != "yes\n" {
		t.Fatal("script consumed terminal input as consent")
	}
}

func TestModelProbeConsentFlags(t *testing.T) {
	cmd := NewLoginCommand(nil)
	if flag := cmd.Flags().Lookup("probe-models"); flag == nil || flag.DefValue != "false" {
		t.Fatalf("probe-models must be opt-in: %+v", flag)
	}
	parsed, err := parseChatLoginCommandRequest("/login --probe-models --dry-run")
	if err != nil || !parsed.ProbeModels || parsed.SkipModelProbe {
		t.Fatalf("chat login: %+v, %v", parsed, err)
	}
	const conflict = " --probe-models --skip-model-probe"
	if _, err := parseChatLoginCommandRequest("/login" + conflict); err == nil {
		t.Fatal("/login accepted conflicting flags")
	}
	if _, _, err := parseChatProviderRefreshCommand("/provider refresh" + conflict); err == nil {
		t.Fatal("/provider refresh accepted conflicting flags")
	}
	if _, err := runProviderLogin(providerLoginRequest{ProbeModels: true, SkipModelProbe: true}); err == nil || !strings.Contains(err.Error(), "--probe-models") {
		t.Fatalf("login should reject conflicts before reading credentials: %v", err)
	}
}

func TestProviderRefreshModelProbeConsent(t *testing.T) {
	for _, tc := range []struct {
		name, flag string
		prompt     bool
		wantPosts  int32
	}{
		{name: "no prompt available"},
		{name: "decline", prompt: true},
		{name: "explicit skip", flag: "--skip-model-probe", prompt: true},
		{name: "explicit opt in", flag: "--probe-models", prompt: true, wantPosts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
					_, _ = io.WriteString(w, `{"data":[{"id":"existing"},{"id":"new-model"}]}`)
					return
				}
				posts.Add(1)
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "config.yaml")
			cfg := chatModelAddTestConfig(t, path, "alpha", "existing", []string{"existing"})
			seedChatRefreshableProvider(cfg, "alpha", server.URL)
			req, ok, err := parseChatProviderRefreshCommand("/provider refresh alpha " + tc.flag)
			if !ok || err != nil {
				t.Fatalf("parse: %v", err)
			}
			prompts := 0
			if tc.prompt {
				req.ConfirmProbe = func(string, int, int) (bool, error) {
					prompts++
					return false, nil
				}
			}
			run, warnings, err := chatProviderRefreshProviders(&ChatSession{Config: cfg}, req)
			if err != nil || len(warnings) > 0 || len(run.Outcomes) != 1 {
				t.Fatalf("outcomes=%+v warnings=%v err=%v", run.Outcomes, warnings, err)
			}
			if posts.Load() != tc.wantPosts || (prompts == 1) != (tc.prompt && tc.flag == "") {
				t.Fatalf("posts=%d prompts=%d", posts.Load(), prompts)
			}
			models := readProviderModelsInConfig(t, path, "alpha")
			if !containsFold(models, "existing") || containsFold(models, "new-model") != (tc.wantPosts > 0) || containsFold(run.Outcomes[0].Unconfirmed, "new-model") != (tc.wantPosts == 0) {
				t.Fatalf("models=%v outcome=%+v", models, run.Outcomes[0])
			}
		})
	}
}
