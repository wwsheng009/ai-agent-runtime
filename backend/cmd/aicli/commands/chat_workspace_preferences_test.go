package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func TestChatWorkspaceProfileStartup(t *testing.T) {
	isolateWorkspacePrefsForTest(t)
	isolateUserProfileLayer(t)
	root, a, b := t.TempDir(), t.TempDir(), t.TempDir()
	writeProfileCommandFixtures(t, root)
	cfg := &agentconfig.Config{Profiles: &agentconfig.ProfilesConfig{Root: root, DefaultProfile: "minimal"}}
	check := func(opts *chatCommandOptions, want string) {
		t.Helper()
		state, err := resolveChatStartupProfileState(cfg, opts)
		if err != nil || state == nil || state.Reference != want {
			t.Fatalf("want %q, got %+v, %v", want, state, err)
		}
	}
	// --profile beats config and is saved even alongside a one-shot --model.
	opts := &chatCommandOptions{workspacePath: a, ProfileFlag: " coding ", ModelChanged: true}
	check(opts, "coding")
	if _, err := os.Stat(agentconfig.WorkspacePrefsPathForPath(a)); !os.IsNotExist(err) {
		t.Fatal("resolving a profile before successful bootstrap must not save it")
	}
	persistChatStartupPreferences(cfg, opts, nil, &chatRuntimeState{
		modelSource: chatPreferenceSourceFlag, modelName: "one-shot",
		streamSource: chatPreferenceSourceInteractive, shouldStream: false,
	})
	prefs, err := agentconfig.LoadWorkspaceChatPreferencesForPath(a)
	if err != nil || prefs == nil || prefs.DefaultProfile != "coding" || prefs.DefaultModel != "" || prefs.Stream == nil || *prefs.Stream {
		t.Fatalf("startup patch = %+v, %v", prefs, err)
	}
	check(&chatCommandOptions{workspacePath: a}, "coding")
	check(&chatCommandOptions{workspacePath: b}, "minimal")
	check(&chatCommandOptions{workspacePath: a, ProfileFlag: "minimal"}, "minimal")
	if state, err := resolveChatStartupProfileState(cfg, &chatCommandOptions{workspacePath: a, ResumeFlag: true}); err != nil || state != nil {
		t.Fatalf("resume must wait for the saved binding, not select a workspace/config default: %+v, %v", state, err)
	}
	check(&chatCommandOptions{workspacePath: a, ResumeFlag: true, ProfileFlag: "minimal"}, "minimal")
	child := &chatCommandOptions{workspacePath: filepath.Join(a, "subdir")}
	check(child, "coding")
	persistChatStartupPreferences(cfg, child, nil, &chatRuntimeState{})
	if _, err := os.Stat(agentconfig.WorkspacePrefsPathForPath(child.workspacePath)); !os.IsNotExist(err) {
		t.Fatal("inherited profile must not become an explicit child override")
	}
	persistChatStartupPreferences(cfg, &chatCommandOptions{workspacePath: a, ProfileFlag: "auto"}, nil, &chatRuntimeState{})
	persistChatStartupPreferences(cfg, &chatCommandOptions{workspacePath: a, ProfileFlag: "minimal"}, runtimechat.NewSession("tester"), &chatRuntimeState{})
	persistChatStartupPreferences(cfg, &chatCommandOptions{workspacePath: a, ProfileFlag: "minimal", ResumeFlag: true}, nil, &chatRuntimeState{})
	check(&chatCommandOptions{workspacePath: a}, "coding")
	if err := os.RemoveAll(filepath.Join(root, "coding")); err != nil {
		t.Fatal(err)
	}
	check(&chatCommandOptions{workspacePath: a}, "minimal")
	if _, err := resolveChatStartupProfileState(cfg, &chatCommandOptions{workspacePath: a, ProfileFlag: "coding"}); err == nil {
		t.Fatal("an invalid explicit --profile must still fail")
	}
	cfg.Profiles.DefaultProfile = ""
	if state, err := resolveChatStartupProfileState(cfg, &chatCommandOptions{workspacePath: a}); state != nil || err != nil {
		t.Fatalf("stale preference with no config default: %+v, %v", state, err)
	}
}

func TestChatWorkspaceProfileSwitchAndClear(t *testing.T) {
	isolateWorkspacePrefsForTest(t)
	root, workspace := t.TempDir(), t.TempDir()
	writeProfileCommandFixtures(t, root)
	session, cleanup := newProfileSwitchTestSession(t, root)
	defer cleanup()
	session.WorkspaceAnchor = workspace
	if err := agentconfig.SaveWorkspaceChatPreferencesForPath(workspace, agentconfig.AICLIChatPreferenceUpdate{DefaultModel: stringValuePtr("existing")}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ command, want string }{
		{"/profile use coding", "coding"},
		{"/profile show minimal", "coding"},
		{"/profile use unknown-test-profile", "coding"},
		{"/profile use minimal", "minimal"},
		{"/profile off", ""},
	} {
		text, _ := chatProfileCommandText(session, tc.command)
		prefs, err := agentconfig.LoadWorkspaceChatPreferencesForPath(workspace)
		if err != nil || prefs == nil || prefs.DefaultProfile != tc.want || prefs.DefaultModel != "existing" {
			t.Fatalf("%s: %s; saved %+v, %v", tc.command, text, prefs, err)
		}
	}
	if got := loadWorkspaceChatPrefsForTest(t); got != nil {
		t.Fatalf("profile switch wrote to process cwd: %+v", got)
	}
	// A corrupt preference file must neither be overwritten nor undo a switch.
	path := agentconfig.WorkspacePrefsPathForPath(workspace)
	for _, raw := range []string{"[", "aicli: invalid", "aicli: {chat: []}", "profiles: invalid"} {
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		text, _ := chatProfileCommandText(session, "/profile use coding")
		if session.ProfileReference != "coding" || !strings.Contains(text, "保存工作区 profile 偏好失败") {
			t.Fatalf("missing warning or switch rolled back for %q: %s", raw, text)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != raw {
			t.Fatalf("corrupt file changed: %q, %v", got, err)
		}
	}
}

func TestChatWorkspaceProfileIgnoresChildSelection(t *testing.T) {
	isolateWorkspacePrefsForTest(t)
	session := &ChatSession{WorkspaceAnchor: t.TempDir(), RuntimeSession: runtimechat.NewSession("child")}
	session.RuntimeSession.SetContext(toolbroker.AgentSessionContextDepth, 1)
	for _, ref := range []string{"solo", ""} {
		session.ProfileReference = ref
		if warning := rememberChatProfileSelection(session); warning != "" {
			t.Fatal(warning)
		}
		if _, err := os.Stat(agentconfig.WorkspacePrefsPathForPath(session.WorkspaceAnchor)); !os.IsNotExist(err) {
			t.Fatalf("child session must not write workspace preferences: %v", err)
		}
	}
}

func TestACPWorkspacePreferencesUseConfiguredRoot(t *testing.T) {
	isolateWorkspacePrefsForTest(t)
	workspace := t.TempDir()
	path := filepath.Join(t.TempDir(), "acp-runtime.yaml")
	if err := os.WriteFile(path, []byte("workspace:\n  root: "+filepath.ToSlash(workspace)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &agentconfig.Config{SkillsRuntime: &agentconfig.SkillsRuntimeConfig{ConfigFile: path}}
	if err := agentconfig.SaveWorkspaceChatPreferencesForPath(workspace, agentconfig.AICLIChatPreferenceUpdate{
		DefaultModel: stringValuePtr("saved-model"),
	}); err != nil {
		t.Fatal(err)
	}
	opts := &chatCommandOptions{ACPHost: true, SessionDirFlag: t.TempDir(), SessionFeaturesRequested: true}
	state, err := prepareChatPersistence(cfg, opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(state.runtimeSessionManager.Stop)
	if model := resolveWorkspaceChatPreferences(opts, nil).DefaultModel; model != "saved-model" {
		t.Fatalf("ACP startup read %q from %q, want workspace %q", model, opts.workspacePath, workspace)
	}
}

func TestChatWorkspacePreferencesFollowRestoredSession(t *testing.T) {
	isolateWorkspacePrefsForTest(t)
	workspace := t.TempDir()
	loaded := runtimechat.NewSession("tester")
	loaded.Metadata.Context[sessionmeta.WorkspacePath] = workspace
	_, session := newProviderConfigOptionTestHost("session", "alpha", "alpha-mini")
	session.RuntimeSession = loaded
	session.Stream, session.FastMode = false, true
	for _, save := range []func(*ChatSession) error{persistChatPreferences, saveFastCommandPreference, saveStreamCommandPreference} {
		if err := save(session); err != nil {
			t.Fatal(err)
		}
	}
	session.ReasoningEffort = "high"
	if err := saveReasoningEffortCommandPreference(session); err != nil {
		t.Fatal(err)
	}
	if got := loadWorkspaceChatPrefsForTest(t); got != nil {
		t.Fatalf("session preferences leaked to process cwd: %+v", got)
	}
	// No in-memory config mirror or stored selection: restore from the bound
	// workspace even when the launching directory differs.
	opts := &chatCommandOptions{workspacePath: t.TempDir(), NoInteractive: true, StreamFlag: true}
	if provider, source := resolveChatProviderChoice(nil, opts, loaded); provider != "alpha" || source != chatPreferenceSourceWorkspace {
		t.Fatalf("provider: %s (%s)", provider, source)
	}
	if model, source := resolveChatModelChoice(nil, session.Provider, chatPreferenceSourceWorkspace, opts, loaded); model != "alpha-mini" || source != chatPreferenceSourceWorkspace {
		t.Fatalf("model: %s (%s)", model, source)
	}
	if effort, _, source, _, err := resolveChatReasoningChoice(nil, session.Provider, session.Model, opts, loaded); err != nil || effort != "high" || source != chatPreferenceSourceWorkspace {
		t.Fatalf("effort: %s (%s), %v", effort, source, err)
	}
	if stream, source := resolveChatStreamChoice(nil, opts, loaded); stream || source != chatPreferenceSourceWorkspace || !resolveChatFastModeChoice(nil, opts, loaded) {
		t.Fatal("stream/fast were not restored from the session's workspace")
	}
	loaded.Metadata.Context[chatRuntimeContextReasoningEffort] = "low"
	if effort, _, source, _, _ := resolveChatReasoningChoice(nil, session.Provider, session.Model, opts, loaded); effort != "low" || source != chatPreferenceSourceSession {
		t.Fatalf("stored session effort must still win: %s (%s)", effort, source)
	}
}
