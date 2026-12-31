//go:build integration

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Exercise both the input loop and the actor: changing only the UI manager
// would let a successful /new confirmation hide a write to the legacy DB.
func TestProfileLegacyResumeNewUsesSharedStore(t *testing.T) {
	if id := os.Getenv("AICLI_TEST_LEGACY_RESUME_ID"); id != "" {
		os.Args = []string{os.Args[0], "--config", "config.yaml", "--mesh=false",
			"--yolo", "--pprof", "--debug", "--web", "resume", id,
			"--headless", "--disable-tools", "--stream=false", "--fail-fast", "--script", "turns.txt"}
		main()
		return
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"local","object":"chat.completion","model":"fixture","choices":[{"index":0,"message":{"role":"assistant","content":"offline-reply"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	home, work := t.TempDir(), t.TempDir()
	profile := filepath.Join(home, ".aicli", "profiles", "minimal")
	agent := filepath.Join(profile, "agents", "default")
	require.NoError(t, os.MkdirAll(filepath.Join(agent, "prompts"), 0700))
	write := func(dir, name, body string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0600))
	}
	write(profile, "profile.yaml", "profile:\n  name: minimal\n  default_agent: default\nagents:\n  default:\n    model: fixture\n")
	write(filepath.Join(agent, "prompts"), "system.md", "Test profile.")
	write(profile, "runtime.yaml", "sessions:\n  dir: private\n  storePath: private.sqlite\n")
	write(work, "turns.txt", "legacy-followup\n/new\nfresh-question\n/exit\n")
	write(work, "config.yaml", fmt.Sprintf(`profiles:
  default_profile: retired
providers:
  default_provider: probe
  items:
    probe:
      enabled: true
      protocol: openai
      api_keys: [local-fixture]
      base_url: %s/v1
      default_model: fixture
      supported_models: [fixture]
      session_title:
        enabled: false
`, server.URL))

	open := func(dir string) *chat.SessionManager {
		t.Helper()
		store, err := chat.OpenPersistentSessionStorage(chat.DefaultPersistentSessionStorageConfig(dir))
		require.NoError(t, err)
		manager := chat.NewSessionManager(store, chat.DefaultSessionManagerConfig())
		t.Cleanup(manager.Stop)
		return manager
	}
	legacy := filepath.Join(agent, "sessions")
	m := open(legacy)
	original := chat.NewSession("tester")
	original.SetContext(sessionmeta.ProfileRef, "minimal")
	original.SetContext(sessionmeta.ProfileAgent, "default")
	original.ReplaceHistory([]types.Message{*types.NewUserMessage("old-question")})
	require.NoError(t, m.GetStorage().Save(t.Context(), original))
	m.Stop()

	bin, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-test.run=^TestProfileLegacyResumeNewUsesSharedStore$")
	cmd.Dir = work
	cmd.Env = []string{"AICLI_TEST_LEGACY_RESUME_ID=" + original.ID, "AICLI_SESSION_USER=tester", "PATH=" + os.Getenv("PATH")}
	for _, key := range []string{"HOME", "USERPROFILE", "AICLI_HOME", "LOCALAPPDATA", "APPDATA", "XDG_CONFIG_HOME", "TMP", "TEMP", "TMPDIR"} {
		cmd.Env = append(cmd.Env, key+"="+home)
	}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.Contains(t, string(out), "old-question")
	require.NoFileExists(t, filepath.Join(profile, "private", "private.sqlite"))

	onlySession := func(dir string) *chat.Session {
		t.Helper()
		m := open(dir)
		rows, err := m.List(t.Context(), "tester")
		require.NoError(t, err)
		require.Len(t, rows, 1, "%s: %s", dir, out)
		s, err := m.Get(t.Context(), rows[0].ID)
		require.NoError(t, err)
		return s
	}
	checkConversation := func(s *chat.Session, want ...string) {
		t.Helper()
		require.Equal(t, "minimal", sessionmeta.String(s.Metadata.Context, sessionmeta.ProfileRef))
		require.Equal(t, "default", sessionmeta.String(s.Metadata.Context, sessionmeta.ProfileAgent))
		var conversation []string
		for _, msg := range s.GetMessages() {
			if msg.Role == "user" || msg.Role == "assistant" {
				conversation = append(conversation, msg.Content)
			}
		}
		require.Equal(t, want, conversation)
	}
	old := onlySession(legacy)
	require.Equal(t, original.ID, old.ID)
	checkConversation(old, "old-question", "legacy-followup", "offline-reply")
	fresh := onlySession(filepath.Join(home, ".aicli", "sessions"))
	require.NotEqual(t, old.ID, fresh.ID)
	checkConversation(fresh, "fresh-question", "offline-reply")
}
