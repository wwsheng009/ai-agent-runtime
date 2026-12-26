package commands

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/functions"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimebootstrap "github.com/wwsheng009/ai-agent-runtime/internal/bootstrap"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
)

func writeHotReloadChatTestSkill(t *testing.T, root, name, description string) {
	t.Helper()
	dir := filepath.Join(root, name)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	content := "---\nname: " + name + "\ndescription: " + description + "\n---\n\nbody\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644))
}

func TestEffectiveSkillWatchedOverrideAndRestore(t *testing.T) {
	env := newSkillReloadTestEnv(t, true, false)
	const name = "watched-demo"
	const function = "skill__watched-demo"
	waitFor := func(root, description string) {
		t.Helper()
		want := filepath.Join(root, name, "SKILL.md")
		require.Eventually(t, func() bool {
			fn := env.session.SkillsBinding.SkillFunctionForName(function)
			return fn != nil && fn.sourcePath == want && fn.summary.Description == description
		}, 10*time.Second, 50*time.Millisecond)
		require.Equal(t, 1, env.manager.Registry().Count())
		require.Equal(t, []string{function}, env.session.FunctionCatalog.SkillFunctionNames())
		require.Equal(t, want, env.session.FunctionCatalog.Descriptor(function).Source.Path)
	}
	user := filepath.Join(os.Getenv("USERPROFILE"), ".agents", "skills")
	writeHotReloadChatTestSkill(t, user, name, "user")
	waitFor(user, "user")
	writeHotReloadChatTestSkill(t, env.root, name, "project")
	waitFor(env.root, "project")
	require.NoError(t, os.RemoveAll(filepath.Join(env.root, name)))
	waitFor(user, "user")
}

func TestEffectiveSkillAcrossChatSurfaces(t *testing.T) {
	home := isolateSkillDiscoveryHome(t)
	workspace := t.TempDir()
	chdirTest(t, workspace)
	userRoot := filepath.Join(home, ".agents", "skills")
	projectRoot := filepath.Join(workspace, ".agents", "skills")
	write := func(root, label string) string {
		dir := filepath.Join(root, "shared-demo")
		require.NoError(t, os.MkdirAll(dir, 0755))
		path := filepath.Join(dir, "SKILL.md")
		require.NoError(t, os.WriteFile(path, []byte("---\nname: shared-demo\ndescription: "+label+" description\n---\n"+label+" instructions\n"), 0644))
		return path
	}
	userPath := write(userRoot, "user")
	cfg := &config.Config{SkillsRuntime: &config.SkillsRuntimeConfig{Enabled: true, SkillDir: userRoot, SkillDirs: []string{projectRoot}}}
	session := &ChatSession{Config: cfg, FunctionRegistry: functions.NewFunctionRegistry(), WorkspaceAnchor: workspace}
	binding, err := initSkillFunctions(cfg, session, nil, nil, 0, "")
	require.NoError(t, err)
	require.NotNil(t, binding)
	t.Cleanup(func() { _ = binding.Close() })
	const function = "skill__shared-demo"
	controller := newChatSkillMentionCompletionController(session)
	check := func(want, hidden, label string) *SkillFunction {
		t.Helper()
		catalog := session.FunctionCatalog
		require.Equal(t, []string{function}, catalog.SkillFunctionNames())
		require.Contains(t, catalog.SkillSchema(function)["description"], label+" description")
		report := buildFunctionCatalogReport(catalog)
		entries := chatSkillCatalogEntries(session, catalog, report, "")
		require.Len(t, entries, 1)
		require.Equal(t, want, entries[0].Descriptor.Source.Path)
		web := buildChatWebSkillSummaries(session, report)
		require.Len(t, web, 1)
		require.Equal(t, label+" description", web[0].Description)
		fn := binding.SkillFunctionForName(function)
		require.NotNil(t, fn)
		require.Same(t, fn, binding.skillFunctionByPath(want))
		for _, ref := range []string{"SHARED-demo", want, function} {
			name, isSkill, err := resolveDirectCallableFunctionName(session, ref, true)
			require.NoError(t, err)
			require.True(t, isSkill)
			require.Equal(t, function, name)
		}
		if hidden != "" {
			require.Nil(t, binding.skillFunctionByPath(hidden))
			_, _, err := resolveDirectCallableFunctionName(session, hidden, true)
			require.Error(t, err)
		}
		for _, prefix := range []string{"sha", "shared-demo"} {
			items := controller.collectCandidatesLocked(prefix)
			require.Len(t, items, 1)
			require.Equal(t, filepath.ToSlash(want), items[0].Path)
		}
		mentions := collectSkillMentionNames("$shared-demo", skillMentionKnownNames(session))
		selected, diag := resolveMentionedTextSkills(context.Background(), session, mentions, nil)
		require.Empty(t, diag.Skipped)
		require.Len(t, selected.skills, 1)
		require.Contains(t, selected.skills[0].skill.Body, label+" instructions")
		prompt, ok := buildSkillMainLoopInjection(session, function, map[string]interface{}{"prompt": "use this"})
		require.True(t, ok)
		require.Contains(t, prompt, label+" instructions")
		return fn
	}
	old := check(userPath, "", "user")
	projectPath := write(projectRoot, "project")
	_, err = runSkillReloadCommand(session)
	require.NoError(t, err)
	_, err = old.skillResolver()
	require.Error(t, err)
	check(projectPath, userPath, "project")
	cfg.SkillsRuntime.DisabledSkills = []string{"SHARED-DEMO"}
	require.NoError(t, refreshSkillsRuntimeBinding(session, cfg))
	require.Empty(t, session.FunctionCatalog.SkillFunctionNames())
	require.Empty(t, controller.collectCandidatesLocked("shared"))
	_, _, err = resolveDirectCallableFunctionName(session, userPath, true)
	require.Error(t, err)
	cfg.SkillsRuntime.DisabledSkills = nil
	require.NoError(t, refreshSkillsRuntimeBinding(session, cfg))
	check(projectPath, userPath, "project")
	require.NoError(t, os.Remove(projectPath))
	_, err = runSkillReloadCommand(session)
	require.NoError(t, err)
	check(userPath, projectPath, "user")
}

// 运行中的 aicli chat：动态安装一个 skill（新建目录 + SKILL.md）后，无需重启
// 即可进入会话函数面。覆盖 DiscoverOnly + EnableHotReload 的目录监听、事件
// 防抖刷新与会话函数面重建的整条链路。
func TestInitSkillFunctionsWithManager_HotReloadPicksUpNewSkill(t *testing.T) {
	tempDir := t.TempDir()
	chdirTest(t, tempDir)
	// 隔离用户级目录，避免真实 HOME 下的 skills 混入计数。
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	// 隔离进程级 MCP 兜底，避免其它测试的全局状态改变 MCP 来源。
	previousMCP := MCPManagerInstance
	MCPManagerInstance = nil
	t.Cleanup(func() { MCPManagerInstance = previousMCP })

	skillRoot := filepath.Join(tempDir, ".agents", "skills")
	require.NoError(t, os.MkdirAll(skillRoot, 0o755))
	writeHotReloadChatTestSkill(t, skillRoot, "seed-skill", "seed")

	runtimeConfig := runtimecfg.DefaultRuntimeConfig()
	runtimeConfig.HotReload.Enabled = true
	shared, err := runtimebootstrap.NewManager(&runtimebootstrap.Options{
		Config:          runtimeConfig,
		SkillDir:        skillRoot,
		DiscoverOnly:    true,
		EnableHotReload: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = shared.Stop() })
	require.NotNil(t, shared.HotReload())

	cfg := &config.Config{
		SkillsRuntime: &config.SkillsRuntimeConfig{Enabled: true, SkillDir: skillRoot},
	}
	session := &ChatSession{
		ProviderName:     "nvidia",
		Model:            "test-model",
		FunctionRegistry: functions.NewFunctionRegistry(),
		FunctionCatalog:  newAICLIFunctionCatalog("openai", nil),
		Config:           cfg,
	}
	binding, err := initSkillFunctionsWithManager(cfg, session, nil, shared, nil, 0, "")
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.NotNil(t, session.SkillsBinding)
	require.Equal(t, 1, session.FunctionCatalog.Stats().SkillFunctions,
		"seed skill must be present in the session function surface")

	// 运行中安装新 skill：只写文件，不触碰任何进程内状态。
	writeHotReloadChatTestSkill(t, skillRoot, "runtime-skill", "installed while running")

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if session.FunctionCatalog.Stats().SkillFunctions >= 2 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("newly installed skill did not reach the session function surface without restart (stats=%+v)",
		session.FunctionCatalog.Stats())
}

// 新工作区（启动时一个技能目录都不存在）：第一次安装 skill 也必须热加载。
// 覆盖空集合 binding + StartEmpty/WatchRoots 候选监听 + 安装后函数面重建。
func TestInitSkillFunctionsWithManager_HotReloadPicksUpFirstInstall(t *testing.T) {
	tempDir := t.TempDir()
	chdirTest(t, tempDir)
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	previousMCP := MCPManagerInstance
	MCPManagerInstance = nil
	t.Cleanup(func() { MCPManagerInstance = previousMCP })

	cfg := &config.Config{
		SkillsRuntime: &config.SkillsRuntimeConfig{Enabled: true},
	}
	session := &ChatSession{
		ProviderName:     "nvidia",
		Model:            "test-model",
		FunctionRegistry: functions.NewFunctionRegistry(),
		FunctionCatalog:  newAICLIFunctionCatalog("openai", nil),
		Config:           cfg,
	}

	runtimeConfig := runtimecfg.DefaultRuntimeConfig()
	runtimeConfig.HotReload.Enabled = true
	shared, err := runtimebootstrap.NewManager(&runtimebootstrap.Options{
		Config:          runtimeConfig,
		DiscoverOnly:    true,
		EnableHotReload: true,
		WatchSkillDirs:  resolveChatSkillWatchDirs(cfg, session),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = shared.Stop() })
	require.NotNil(t, shared.HotReload(), "empty workspace must still keep hot reload capability")

	binding, err := initSkillFunctionsWithManager(cfg, session, nil, shared, nil, 0, "")
	require.NoError(t, err)
	require.NotNil(t, binding, "empty workspace with hot reload must keep an empty skills binding")
	require.Equal(t, 0, session.FunctionCatalog.Stats().SkillFunctions)

	// 第一次安装：创建标准安装位并写入 SKILL.md。
	skillRoot := filepath.Join(tempDir, ".agents", "skills")
	writeHotReloadChatTestSkill(t, skillRoot, "first-install", "installed into a brand new workspace")

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if session.FunctionCatalog.Stats().SkillFunctions >= 1 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("first install did not reach the session function surface without restart (stats=%+v)",
		session.FunctionCatalog.Stats())
}
