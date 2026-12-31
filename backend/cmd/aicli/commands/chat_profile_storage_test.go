package commands

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/aiclipaths"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	profilesys "github.com/wwsheng009/ai-agent-runtime/internal/profile"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func profileStorageFixture(t *testing.T) string {
	t.Helper()
	isolateUserProfileLayer(t)
	isolateWorkspacePrefsForTest(t)
	t.Setenv("AICLI_MESH_DIR", t.TempDir())
	chdirTest(t, t.TempDir())
	root, err := profilesys.LayerRoot("user")
	require.NoError(t, err)
	writeProfileCommandFixtures(t, root)
	return root
}

func TestChatProfileSharedSessionStore(t *testing.T) {
	root := profileStorageFixture(t)
	cfg := &config.Config{}
	ctx := context.Background()
	// A profile runtime can configure execution, not redirect session history.
	writeTestFile(t, filepath.Join(root, "minimal", "runtime.yaml"),
		"sessions:\n  dir: private-history\n  storePath: private.sqlite\ngoal:\n  maxRounds: 17\n")
	agentDir := filepath.Join(root, "minimal", "agents", "reviewer")
	writeTestFile(t, filepath.Join(agentDir, "prompts", "system.md"), "Reviewer prompt.")
	// Reopen the store for each launch; a shared in-memory manager could
	// otherwise hide a change in the on-disk database or user scope.
	create := func(ref, agent string) string {
		t.Helper()
		opts := &chatCommandOptions{ProfileFlag: ref, AgentFlag: agent}
		profile, err := resolveChatStartupProfileState(cfg, opts)
		require.NoError(t, err)
		applyProfileDefaultsToChatOptions(opts, profile)
		p, err := prepareChatPersistence(cfg, opts, profile)
		require.NoError(t, err)
		defer p.runtimeSessionManager.Stop()
		require.Equal(t, resolveDefaultChatSessionDir(), p.resolvedSessionDir)
		s, err := p.runtimeSessionManager.Create(ctx, p.sessionUserID)
		require.NoError(t, err)
		chat := &ChatSession{Config: cfg, SessionManager: p.runtimeSessionManager, RuntimeSession: s, SessionUserID: p.sessionUserID}
		require.True(t, applyProfileStateToChatSession(chat, profile))
		require.NoError(t, syncRuntimeSessionFromChat(chat))
		require.NoError(t, p.runtimeSessionManager.AddMessage(ctx, s.ID, *types.NewUserMessage("shared")))
		return s.ID
	}
	minimalID := create("minimal", "reviewer")
	codingID := create("coding", "")
	require.NoDirExists(t, filepath.Join(agentDir, "sessions"))

	// The fixture already includes an old coding/agents/coder/sessions directory.
	// It must not receive a database even when it exists.
	require.NoFileExists(t, filepath.Join(root, "coding", "agents", "coder", "sessions", aiclipaths.DefaultSessionHistoryFileName))
	cfg.Profiles = &config.ProfilesConfig{DefaultProfile: "coding"}
	list, err := prepareChatPersistence(cfg, &chatCommandOptions{ListSessionsFlag: true}, nil)
	require.NoError(t, err)
	defer list.runtimeSessionManager.Stop()
	rows, err := list.runtimeSessionManager.List(ctx, list.sessionUserID)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.ElementsMatch(t, []string{minimalID, codingID}, []string{rows[0].ID, rows[1].ID})
	coding, err := list.runtimeSessionManager.Get(ctx, codingID)
	require.NoError(t, err)
	require.Equal(t, "coding", sessionmeta.String(coding.Metadata.Context, sessionmeta.ProfileRef))

	cmd := NewResumeCommand(func() *config.Config { return cfg })
	require.NoError(t, applyResumeCommandArgs(cmd, []string{minimalID}))
	resume, err := parseChatCommandOptions(cmd, cfg)
	require.NoError(t, err)
	// Exercise the actual startup order. A different configured default must
	// not be projected onto the shell before it reads the saved binding.
	resume.NoInteractive = true
	resume.LogDir = t.TempDir()
	startup, err := resolveChatStartupProfileState(cfg, resume)
	require.NoError(t, err)
	applyProfileDefaultsToChatOptions(resume, startup)
	loaded, err := prepareChatPersistence(cfg, resume, startup)
	require.NoError(t, err)
	defer loaded.runtimeSessionManager.Stop()
	require.Equal(t, minimalID, loaded.loadedRuntimeSession.ID)
	require.Equal(t, 17, loaded.goalDefaultMaxRounds)
	require.Equal(t, "minimal", sessionmeta.String(loaded.loadedRuntimeSession.Metadata.Context, sessionmeta.ProfileRef))
	restored, cleanup, err := bootstrapChatSessionShell(cfg, resume, startup, loaded, &chatRuntimeState{
		providerName: "fixture", provider: config.Provider{Protocol: "openai"}, modelName: "saved-model",
	})
	require.NoError(t, err)
	defer cleanup()
	require.Equal(t, "minimal", restored.ProfileReference)
	require.Equal(t, "reviewer", restored.ProfileAgent)
	require.Contains(t, restored.SystemPromptText, "Reviewer prompt.")
	require.Equal(t, 17, restored.goalDefaultMaxRounds)
	require.Empty(t, resume.ModelFlag)
	saved, err := loaded.runtimeSessionManager.GetStorage().Load(ctx, minimalID)
	require.NoError(t, err)
	require.Equal(t, "minimal", sessionmeta.String(saved.Metadata.Context, sessionmeta.ProfileRef))
	require.Equal(t, "reviewer", sessionmeta.String(saved.Metadata.Context, sessionmeta.ProfileAgent))
}

func TestChatProfileResumeIgnoresMissingDefault(t *testing.T) {
	profileStorageFixture(t)
	cfg := &config.Config{Profiles: &config.ProfilesConfig{DefaultProfile: "retired"}}
	for _, opts := range []*chatCommandOptions{
		{SessionIDFlag: "existing"}, {ResumeFlag: true}, {ListSessionsFlag: true},
	} {
		state, err := resolveChatStartupProfileState(cfg, opts)
		require.NoError(t, err)
		require.Nil(t, state)
	}
	_, err := resolveChatStartupProfileState(cfg, &chatCommandOptions{})
	require.Error(t, err, "new chats still validate the default")
	_, err = resolveChatStartupProfileState(cfg, &chatCommandOptions{SessionIDFlag: "existing", ProfileFlag: "retired"})
	require.Error(t, err, "explicit selection still validates the profile")
}

func TestChatProfileLoadKeepsBindingsPerSession(t *testing.T) {
	root := profileStorageFixture(t)
	ctx := context.Background()
	chat, cleanup := newProfileSwitchTestSession(t, root)
	defer cleanup()
	_, err := applyRuntimeProfileSwitch(chat, "coding")
	require.NoError(t, err)
	original := currentRuntimeSessionID(chat)
	store := chat.SessionManager.GetStorage()
	for _, ref := range []string{"minimal", ""} {
		target := runtimechat.NewSession(chat.SessionUserID)
		if ref != "" {
			target.SetContext(sessionmeta.ProfileRef, ref)
			target.SetContext(sessionmeta.ProfileAgent, "coder")
		}
		target.ReplaceHistory([]types.Message{*types.NewUserMessage("target")})
		require.NoError(t, store.Save(ctx, target))
		require.NoError(t, loadRuntimeConversation(chat, target.ID))
		require.Equal(t, ref, chat.ProfileReference)
		if ref == "" {
			require.Empty(t, chat.SystemPromptText)
			require.Empty(t, chat.ProfileAgent)
			require.Nil(t, chat.BaseToolPolicy)
		} else {
			require.Contains(t, chat.SystemPromptText, "Minimal prompt.")
			require.Error(t, chat.ToolPolicy.AllowTool("grep"))
		}
		saved, err := store.Load(ctx, target.ID)
		require.NoError(t, err)
		require.Equal(t, ref, sessionmeta.String(saved.Metadata.Context, sessionmeta.ProfileRef))
	}
	saved, err := store.Load(ctx, original)
	require.NoError(t, err)
	require.Equal(t, "coding", sessionmeta.String(saved.Metadata.Context, sessionmeta.ProfileRef))
}

func TestChatProfileHonorsHostSessionStore(t *testing.T) {
	root := profileStorageFixture(t)
	t.Setenv("AICLI_SESSION_USER", "")
	path := filepath.Join(t.TempDir(), "host.yaml")
	hostDir := filepath.Join(filepath.Dir(path), "shared")
	writeTestFile(t, path, "sessions:\n  dir: shared\n  storePath: shared.sqlite\n  defaultUserId: host-user\n"+
		"sessionRuntime:\n  leaseStorePath: host-leases.sqlite\n")
	writeTestFile(t, filepath.Join(root, "minimal", "runtime.yaml"),
		"sessions:\n  dir: private-history\n  storePath: private.sqlite\n  defaultUserId: private-user\n"+
			"sessionRuntime:\n  storePath: private-state.sqlite\n  leaseStorePath: private-leases.sqlite\ngoal:\n  maxRounds: 17\n")
	cfg := &config.Config{SkillsRuntime: &config.SkillsRuntimeConfig{ConfigFile: path}}
	opts := &chatCommandOptions{ProfileFlag: "minimal"}
	profile, err := resolveChatStartupProfileState(cfg, opts)
	require.NoError(t, err)
	applyProfileDefaultsToChatOptions(opts, profile)
	p, err := prepareChatPersistence(cfg, opts, profile)
	require.NoError(t, err)
	defer p.runtimeSessionManager.Stop()
	require.Equal(t, hostDir, p.resolvedSessionDir)
	require.Equal(t, "host-user", p.sessionUserID)
	_, err = p.runtimeSessionManager.Create(context.Background(), p.sessionUserID)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(hostDir, "shared.sqlite"))

	// Actor bootstrap also constructs a session manager. Its history, runtime
	// state and lease must agree with the manager that loaded the session.
	chat := &ChatSession{Config: cfg, SessionDir: p.resolvedSessionDir}
	require.True(t, applyProfileStateToChatSession(chat, profile))
	actor, err := loadLocalChatRuntimeConfig(cfg, chat)
	require.NoError(t, err)
	require.Equal(t, "shared.sqlite", actor.Sessions.StorePath)
	require.Equal(t, "host-user", actor.Sessions.DefaultUserID)
	require.Equal(t, hostDir, actor.Sessions.Dir)
	require.Equal(t, filepath.Join(hostDir, "runtime", "session_runtime.sqlite"), actor.SessionRuntime.StorePath)
	require.Equal(t, filepath.Join(filepath.Dir(path), "host-leases.sqlite"), actor.SessionRuntime.LeaseStorePath)
	require.Equal(t, 17, actor.Goal.MaxRounds)
	require.Equal(t, actor.Sessions, loadRuntimeToolConfig(cfg, chat).Sessions)

	// A profile file can disappear between resolution and capability startup.
	// Falling back to the built-in execution config must not change stores.
	chat.RuntimeConfigPath = filepath.Join(root, "minimal", "missing.yaml")
	fallback, err := loadLocalChatRuntimeConfig(cfg, chat)
	require.NoError(t, err)
	require.Equal(t, actor.Sessions, fallback.Sessions)
	require.Equal(t, actor.SessionRuntime.LeaseStorePath, fallback.SessionRuntime.LeaseStorePath)
	require.Equal(t, actor.Sessions, loadRuntimeToolConfig(cfg, chat).Sessions)

	chat.RuntimeConfigPath = profile.RuntimeConfigPath()
	chat.Ephemeral = true
	memory, err := loadLocalChatRuntimeConfig(cfg, chat)
	require.NoError(t, err)
	require.Empty(t, memory.Sessions.Dir)
	require.Empty(t, memory.Sessions.StorePath)
	require.Empty(t, memory.SessionRuntime.StorePath)
	require.Empty(t, memory.SessionRuntime.LeaseStorePath)
	require.Equal(t, memory.Sessions, loadRuntimeToolConfig(cfg, chat).Sessions)
}

func TestChatProfileRelativeSessionDirAnchoredAtCLI(t *testing.T) {
	root := profileStorageFixture(t)
	writeTestFile(t, filepath.Join(root, "minimal", "runtime.yaml"),
		"sessions:\n  dir: private-history\n  storePath: private.sqlite\n")
	cfg := &config.Config{}
	opts := &chatCommandOptions{ProfileFlag: "minimal", SessionDirFlag: "relative-history"}
	want, err := filepath.Abs(opts.SessionDirFlag)
	require.NoError(t, err)
	profile, err := resolveChatStartupProfileState(cfg, opts)
	require.NoError(t, err)
	p, err := prepareChatPersistence(cfg, opts, profile)
	require.NoError(t, err)
	defer p.runtimeSessionManager.Stop()
	_, err = p.runtimeSessionManager.Create(context.Background(), p.sessionUserID)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(want, aiclipaths.DefaultSessionHistoryFileName))
	chat := &ChatSession{Config: cfg, SessionDir: p.resolvedSessionDir}
	require.True(t, applyProfileStateToChatSession(chat, profile))
	actor, err := loadLocalChatRuntimeConfig(cfg, chat)
	require.NoError(t, err)
	require.Equal(t, want, actor.Sessions.Dir)
	require.Equal(t, filepath.Join(want, "runtime", "session_runtime.sqlite"), actor.SessionRuntime.StorePath)
	require.Equal(t, actor.Sessions, loadRuntimeToolConfig(cfg, chat).Sessions)
}

func TestChatProfileLegacySessionResume(t *testing.T) {
	root := profileStorageFixture(t)
	cfg := &config.Config{}
	ctx := context.Background()
	first := filepath.Join(root, "minimal", "agents", "reviewer", "sessions")
	// A missing profile.yaml must not hide an existing database or mask
	// an ambiguous ID. History belongs to the session, not to a live profile.
	second := filepath.Join(root, "retired", "agents", "coder", "sessions")
	s := runtimechat.NewSession("tester")
	// The active profile may have changed since creation. The directory is
	// not the profile binding.
	s.SetContext(sessionmeta.ProfileRef, "coding")
	s.SetContext(sessionmeta.ProfileAgent, "coder")
	save := func(dir string) {
		t.Helper()
		m, _, _, err := newChatSessionManager(dir)
		require.NoError(t, err)
		defer m.Stop()
		require.NoError(t, m.GetStorage().Save(ctx, s))
		require.NoError(t, m.AddMessage(ctx, s.ID, *types.NewUserMessage("legacy")))
	}
	save(first)
	resume := func(dir string) (*chatPersistenceState, error) {
		return prepareChatPersistence(cfg, &chatCommandOptions{
			SessionIDFlag: s.ID, SessionDirFlag: dir, SessionFeaturesRequested: true,
		}, nil)
	}
	_, err := resume(t.TempDir())
	require.ErrorIs(t, err, runtimechat.ErrSessionNotFound, "explicit --session-dir is authoritative")
	path := filepath.Join(t.TempDir(), "host.yaml")
	cfg.SkillsRuntime = &config.SkillsRuntimeConfig{ConfigFile: path}
	writeTestFile(t, path, "sessions:\n  storePath: isolated.sqlite\n")
	_, err = resume("")
	require.ErrorIs(t, err, runtimechat.ErrSessionNotFound, "a custom host database is authoritative")
	// The packaged runtime.yaml spells out the default SQLite filename.
	writeTestFile(t, path, "sessions:\n  backend: sqlite\n  storePath: "+aiclipaths.DefaultSessionHistoryFileName+"\n")
	cfg.Profiles = &config.ProfilesConfig{Items: map[string]config.ProfileConfig{
		"minimal": {Root: filepath.Join(root, "coding")},
	}}
	p, err := resume("")
	require.NoError(t, err)
	t.Cleanup(p.runtimeSessionManager.Stop)
	require.True(t, p.legacyProfileStore)
	require.Equal(t, first, p.resolvedSessionDir)
	require.Equal(t, s.ID, p.loadedRuntimeSession.ID)
	require.Len(t, p.loadedRuntimeSession.GetMessages(), 1)
	require.Equal(t, "coding", sessionmeta.String(p.loadedRuntimeSession.Metadata.Context, sessionmeta.ProfileRef))
	require.NotNil(t, p.resumedProfile)
	require.Equal(t, "coding", p.resumedProfile.Reference)
	p.runtimeSessionManager.Stop()
	explicit, err := resume(first)
	require.NoError(t, err)
	require.False(t, explicit.legacyProfileStore, "explicit --session-dir should also apply to /new")
	explicit.runtimeSessionManager.Stop()
	require.NoFileExists(t, filepath.Join(second, aiclipaths.DefaultSessionHistoryFileName))

	save(second)
	_, err = resume("")
	require.ErrorContains(t, err, "--session-dir")
	require.ErrorContains(t, err, s.ID)
	save(resolveDefaultChatSessionDir())
	p, err = resume("")
	require.NoError(t, err)
	defer p.runtimeSessionManager.Stop()
	require.False(t, p.legacyProfileStore)
	require.Equal(t, resolveDefaultChatSessionDir(), p.resolvedSessionDir)
}

func TestChatProfileLegacyLongResume(t *testing.T) {
	root := profileStorageFixture(t)
	ctx := context.Background()
	dir := filepath.Join(root, "minimal", "agents", "default", "sessions")
	m, _, _, err := newChatSessionManager(dir)
	require.NoError(t, err)
	t.Cleanup(m.Stop)
	s := runtimechat.NewSession("tester")
	s.SetContext(sessionmeta.ProfileRef, "agentdef:explore")
	s.SetContext(sessionmeta.ProfileAgent, "explore")
	// Older imports may not carry message/turn IDs. Exercise every page,
	// including the short oldest page, after startup adds a system prompt.
	const total = 3104
	for i := 1; i <= total; i++ {
		s.History = append(s.History, *types.NewUserMessage(strconv.Itoa(i)))
	}
	require.NoError(t, m.GetStorage().Save(ctx, s))
	m.Stop()

	cfg := &config.Config{Profiles: &config.ProfilesConfig{DefaultProfile: "coding"}}
	opts := &chatCommandOptions{SessionIDFlag: s.ID, NoInteractive: true, LogDir: t.TempDir()}
	startup, err := resolveChatStartupProfileState(cfg, opts)
	require.NoError(t, err)
	p, err := prepareChatPersistence(cfg, opts, startup)
	require.NoError(t, err)
	defer p.runtimeSessionManager.Stop()
	require.Equal(t, dir, p.resolvedSessionDir)
	chat, cleanup, err := bootstrapChatSessionShell(cfg, opts, startup, p, &chatRuntimeState{
		providerName: "fixture", provider: config.Provider{Protocol: "openai"}, modelName: "saved-model",
	})
	require.NoError(t, err)
	defer cleanup()
	require.Equal(t, "agentdef:explore", chat.ProfileReference)
	require.NotEmpty(t, chat.SystemPromptText)
	require.NotNil(t, chat.ToolPolicy)
	newest, ok := loadNewestResumeHistoryPage(chat, s.ID)
	require.True(t, ok)
	next := total
	check := func(page *runtimechat.SessionHistoryPage) bool {
		require.Equal(t, total, page.Total)
		require.Equal(t, next, page.LastSeq)
		for i := len(page.Messages) - 1; i >= 0; i-- {
			require.Equal(t, strconv.Itoa(next), page.Messages[i].Content)
			next--
		}
		return true
	}
	check(newest)
	pages, err := streamOlderResumeHistoryPages(ctx, chat.SessionManager, s.ID, newest.NextBeforeSeq, check)
	require.NoError(t, err)
	require.Positive(t, pages)
	require.Zero(t, next)
}
