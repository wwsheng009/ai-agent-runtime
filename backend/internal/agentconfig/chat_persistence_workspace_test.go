package agentconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// withWorkspaceCwdForTest points WorkspacePrefsID at a fake cwd via the
// swappable workspaceCwd var (same pattern as userHomeDir in bootstrap.go).
func withWorkspaceCwdForTest(t *testing.T, cwd string) {
	t.Helper()
	prev := workspaceCwd
	t.Cleanup(func() {
		workspaceCwd = prev
	})
	workspaceCwd = func() (string, error) { return cwd, nil }
}

func stringPtrForTest(v string) *string { return &v }

func TestWorkspaceProfileMigratesOnLocalUpdate(t *testing.T) {
	home := t.TempDir()
	prevHome := userHomeDir
	t.Cleanup(func() { userHomeDir = prevHome })
	userHomeDir = func() (string, error) { return home, nil }
	parent := t.TempDir()
	child := filepath.Join(parent, "child")
	if err := SaveWorkspaceChatPreferencesForPath(parent, AICLIChatPreferenceUpdate{
		DefaultProfile: stringPtrForTest(" parent "), DefaultProvider: stringPtrForTest("inherited"),
	}); err != nil {
		t.Fatal(err)
	}
	path := WorkspacePrefsPathForPath(child)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ doc, want string }{
		{"profiles:\n  default_profile: solo\n", "solo"},
		{"profiles: {default_profile: solo}\naicli: {chat: {stream: false}}\n", "solo"},
		{"profiles: {default_profile: old}\naicli: {chat: {default_profile: new}}\n", "new"},
		{"profiles: {default_profile: old}\ndefault_profile: flat\n", "flat"},
	} {
		if err := os.WriteFile(path, []byte(tc.doc), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := LoadWorkspaceChatPreferencesForPath(child)
		if err != nil || got == nil || got.DefaultProfile != tc.want || got.DefaultProvider != "inherited" {
			t.Fatalf("merged %q: %+v, %v", tc.doc, got, err)
		}
		if err := SaveWorkspaceChatPreferencesForPath(child, AICLIChatPreferenceUpdate{FastMode: boolPtrPtrForTest(true)}); err != nil {
			t.Fatal(err)
		}
		local, err := loadWorkspaceChatPreferencesAt(path)
		if err != nil || local == nil || local.DefaultProfile != tc.want || local.DefaultProvider != "" {
			t.Fatalf("local after unrelated write: %+v, %v", local, err)
		}
		if err := SaveWorkspaceChatPreferencesForPath(child, AICLIChatPreferenceUpdate{DefaultProfile: stringPtrForTest("")}); err != nil {
			t.Fatal(err)
		}
		got, err = LoadWorkspaceChatPreferencesForPath(child)
		if err != nil || got == nil || got.DefaultProfile != "parent" || got.FastMode == nil || !*got.FastMode {
			t.Fatalf("clear should restore inheritance and preserve fast mode: %+v, %v", got, err)
		}
	}
}

func boolPtrForTest(v bool) *bool { return &v }

func boolPtrPtrForTest(v bool) **bool {
	inner := v
	innerPtr := &inner
	return &innerPtr
}

func sha256SumForTest(data []byte) []byte {
	sum := sha256.Sum256(data)
	return sum[:]
}

func hexForTest(b []byte) string { return hex.EncodeToString(b) }

func TestWorkspacePrefsIDForPath(t *testing.T) {
	if got := WorkspacePrefsIDForCleanedPath(""); got != "" {
		t.Fatalf("empty path should yield empty id, got %q", got)
	}
	a := WorkspacePrefsIDForCleanedPath(`E:\work\proj-a`)
	b := WorkspacePrefsIDForCleanedPath(`E:\work\proj-b`)
	if a == b {
		t.Fatalf("different workspaces should hash differently: %q", a)
	}
	if len(a) != 16 {
		t.Fatalf("expected 16 hex chars (8 bytes), got %d in %q", len(a), a)
	}
	if again := WorkspacePrefsIDForCleanedPath(`E:\work\proj-a`); again != a {
		t.Fatalf("hashing should be deterministic: %q vs %q", a, again)
	}
}

func TestWorkspacePrefsIDMatchesHeaderTemplateProjectIDShape(t *testing.T) {
	cwd := `E:\work\shape-check`
	id := WorkspacePrefsIDForCleanedPath(cwd)
	// Mirrors providerops.HeaderTemplateProjectID: sha256(clean) first 8 bytes.
	sum := sha256SumForTest([]byte(filepath.Clean(cwd)))
	want := hexForTest(sum[:8])
	if id != want {
		t.Fatalf("workspace id %q does not match header-template hashing %q", id, want)
	}
}

func TestSaveAndLoadWorkspaceChatPreferences_RoundTrip(t *testing.T) {
	home := t.TempDir()
	cwd := `E:\work\roundtrip`
	withWorkspaceCwdForTest(t, cwd)
	prevHome := userHomeDir
	t.Cleanup(func() { userHomeDir = prevHome })
	userHomeDir = func() (string, error) { return home, nil }

	path := WorkspacePrefsPath()
	if path == "" {
		t.Fatalf("WorkspacePrefsPath should resolve under fake home")
	}
	if filepath.Base(filepath.Dir(path)) != WorkspacePrefsIDForCleanedPath(cwd) {
		t.Fatalf("preference path %s should live in hash dir for cwd", path)
	}
	err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		DefaultProvider: stringPtrForTest("openrouter"),
		DefaultModel:    stringPtrForTest("anthropic/claude-sonnet-4"),
		ReasoningEffort: stringPtrForTest("high"),
		Stream:          boolPtrPtrForTest(true),
	})
	if err != nil {
		t.Fatalf("SaveWorkspaceChatPreferences: %v", err)
	}

	prefs, err := LoadWorkspaceChatPreferences()
	if err != nil {
		t.Fatalf("LoadWorkspaceChatPreferences: %v", err)
	}
	if prefs == nil {
		t.Fatalf("preferences should be loaded, got nil")
	}
	if prefs.DefaultProvider != "openrouter" {
		t.Fatalf("DefaultProvider = %q, want openrouter", prefs.DefaultProvider)
	}
	if prefs.DefaultModel != "anthropic/claude-sonnet-4" {
		t.Fatalf("DefaultModel = %q, want anthropic/claude-sonnet-4", prefs.DefaultModel)
	}
	if prefs.ReasoningEffort != "high" {
		t.Fatalf("ReasoningEffort = %q, want high", prefs.ReasoningEffort)
	}
	if prefs.Stream == nil || !*prefs.Stream {
		t.Fatalf("Stream = %v, want true", prefs.Stream)
	}

	// Second save merges without clobbering untouched keys.
	if err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		DefaultModel: stringPtrForTest("anthropic/claude-opus-4"),
	}); err != nil {
		t.Fatalf("second SaveWorkspaceChatPreferences: %v", err)
	}
	prefs, err = LoadWorkspaceChatPreferences()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if prefs.DefaultProvider != "openrouter" {
		t.Fatalf("merge lost DefaultProvider: %q", prefs.DefaultProvider)
	}
	if prefs.DefaultModel != "anthropic/claude-opus-4" {
		t.Fatalf("merge did not update DefaultModel: %q", prefs.DefaultModel)
	}
	if prefs.ReasoningEffort != "high" {
		t.Fatalf("merge lost ReasoningEffort: %q", prefs.ReasoningEffort)
	}
}

func TestWorkspacePreferencesAreScopedPerWorkspace(t *testing.T) {
	home := t.TempDir()
	prevHome := userHomeDir
	t.Cleanup(func() { userHomeDir = prevHome })
	userHomeDir = func() (string, error) { return home, nil }

	withWorkspaceCwdForTest(t, `E:\work\alpha`)
	if err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		DefaultProvider: stringPtrForTest("alpha-provider"),
	}); err != nil {
		t.Fatalf("save alpha: %v", err)
	}

	withWorkspaceCwdForTest(t, `E:\work\beta`)
	prefs, err := LoadWorkspaceChatPreferences()
	if err != nil {
		t.Fatalf("load beta: %v", err)
	}
	if prefs != nil && prefs.DefaultProvider != "" {
		t.Fatalf("beta should see no preferences, got %+v", prefs)
	}

	// Beta saves its own; alpha must stay intact.
	if err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		DefaultProvider: stringPtrForTest("beta-provider"),
	}); err != nil {
		t.Fatalf("save beta: %v", err)
	}
	withWorkspaceCwdForTest(t, `E:\work\alpha`)
	prefs, err = LoadWorkspaceChatPreferences()
	if err != nil {
		t.Fatalf("reload alpha: %v", err)
	}
	if prefs == nil || prefs.DefaultProvider != "alpha-provider" {
		t.Fatalf("alpha preferences leaked or lost: %+v", prefs)
	}
}

func TestLoadWorkspaceChatPreferences_MissingFile(t *testing.T) {
	home := t.TempDir()
	prevHome := userHomeDir
	t.Cleanup(func() { userHomeDir = prevHome })
	userHomeDir = func() (string, error) { return home, nil }
	withWorkspaceCwdForTest(t, `E:\work\nothing-here`)

	prefs, err := LoadWorkspaceChatPreferences()
	if err != nil {
		t.Fatalf("missing file should not error: %v", err)
	}
	if prefs != nil && (prefs.DefaultProvider != "" || prefs.DefaultModel != "") {
		t.Fatalf("missing file should yield empty prefs, got %+v", prefs)
	}
}

func TestClearWorkspaceChatPreferences(t *testing.T) {
	home := t.TempDir()
	prevHome := userHomeDir
	t.Cleanup(func() { userHomeDir = prevHome })
	userHomeDir = func() (string, error) { return home, nil }
	withWorkspaceCwdForTest(t, `E:\work\clearable`)

	if err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		DefaultProvider: stringPtrForTest("p"),
	}); err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := ClearWorkspaceChatPreferences(); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if _, err := os.Stat(WorkspacePrefsPath()); !os.IsNotExist(err) {
		t.Fatalf("preference file should be removed, stat err = %v", err)
	}
	// Clearing again is a no-op.
	if err := ClearWorkspaceChatPreferences(); err != nil {
		t.Fatalf("second clear should not error: %v", err)
	}
}

// withWorkspaceHomeForTest pins the user home to a temp dir for the test.
func withWorkspaceHomeForTest(t *testing.T, home string) {
	t.Helper()
	prev := userHomeDir
	t.Cleanup(func() { userHomeDir = prev })
	userHomeDir = func() (string, error) { return home, nil }
}

func TestWorkspacePrefsInheritFromAncestorDirectory(t *testing.T) {
	withWorkspaceHomeForTest(t, t.TempDir())
	root := t.TempDir()
	parent := filepath.Join(root, "parent")
	child := filepath.Join(parent, "child")

	withWorkspaceCwdForTest(t, parent)
	if err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		DefaultProvider: stringPtrForTest("inherited-provider"),
		DefaultModel:    stringPtrForTest("inherited-model"),
	}); err != nil {
		t.Fatalf("save parent: %v", err)
	}

	// The child has no file of its own and must inherit the parent's values.
	withWorkspaceCwdForTest(t, child)
	prefs, err := LoadWorkspaceChatPreferences()
	if err != nil {
		t.Fatalf("load child: %v", err)
	}
	if prefs == nil || prefs.DefaultProvider != "inherited-provider" || prefs.DefaultModel != "inherited-model" {
		t.Fatalf("child should inherit parent prefs, got %+v", prefs)
	}
}

func TestWorkspacePrefsChildOverridesInheritedKeys(t *testing.T) {
	withWorkspaceHomeForTest(t, t.TempDir())
	root := t.TempDir()
	parent := filepath.Join(root, "parent")
	child := filepath.Join(parent, "child")

	withWorkspaceCwdForTest(t, parent)
	if err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		DefaultProvider: stringPtrForTest("parent-provider"),
		DefaultModel:    stringPtrForTest("parent-model"),
		ReasoningEffort: stringPtrForTest("low"),
	}); err != nil {
		t.Fatalf("save parent: %v", err)
	}

	// The child stores only the key it overrides; the rest is inherited.
	withWorkspaceCwdForTest(t, child)
	if err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		DefaultModel: stringPtrForTest("child-model"),
	}); err != nil {
		t.Fatalf("save child: %v", err)
	}

	prefs, err := LoadWorkspaceChatPreferences()
	if err != nil {
		t.Fatalf("load child: %v", err)
	}
	if prefs == nil {
		t.Fatalf("child prefs should load, got nil")
	}
	if prefs.DefaultModel != "child-model" {
		t.Fatalf("child should override inherited model, got %q", prefs.DefaultModel)
	}
	if prefs.DefaultProvider != "parent-provider" {
		t.Fatalf("child should inherit parent provider, got %q", prefs.DefaultProvider)
	}
	if prefs.ReasoningEffort != "low" {
		t.Fatalf("child should inherit parent reasoning, got %q", prefs.ReasoningEffort)
	}
}

func TestWorkspacePrefsInheritAcrossMultipleLevels(t *testing.T) {
	withWorkspaceHomeForTest(t, t.TempDir())
	root := t.TempDir()
	grandparent := filepath.Join(root, "gp")
	parent := filepath.Join(grandparent, "parent")
	child := filepath.Join(parent, "child")

	withWorkspaceCwdForTest(t, grandparent)
	if err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		DefaultProvider: stringPtrForTest("gp-provider"),
	}); err != nil {
		t.Fatalf("save grandparent: %v", err)
	}
	withWorkspaceCwdForTest(t, parent)
	if err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		DefaultModel: stringPtrForTest("parent-model"),
	}); err != nil {
		t.Fatalf("save parent: %v", err)
	}
	withWorkspaceCwdForTest(t, child)
	if err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		ReasoningEffort: stringPtrForTest("high"),
	}); err != nil {
		t.Fatalf("save child: %v", err)
	}

	// A deeper subdirectory accumulates the whole ancestor chain.
	prefs, err := LoadWorkspaceChatPreferences()
	if err != nil {
		t.Fatalf("load child: %v", err)
	}
	if prefs == nil {
		t.Fatalf("child prefs should load, got nil")
	}
	if prefs.DefaultProvider != "gp-provider" {
		t.Fatalf("child should inherit grandparent provider, got %q", prefs.DefaultProvider)
	}
	if prefs.DefaultModel != "parent-model" {
		t.Fatalf("child should inherit parent model, got %q", prefs.DefaultModel)
	}
	if prefs.ReasoningEffort != "high" {
		t.Fatalf("child should keep its own reasoning, got %q", prefs.ReasoningEffort)
	}
}
func TestWorkspacePrefsChildWriteDoesNotLeakIntoParent(t *testing.T) {
	withWorkspaceHomeForTest(t, t.TempDir())
	root := t.TempDir()
	parent := filepath.Join(root, "parent")
	child := filepath.Join(parent, "child")

	withWorkspaceCwdForTest(t, parent)
	if err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		DefaultProvider: stringPtrForTest("parent-provider"),
	}); err != nil {
		t.Fatalf("save parent: %v", err)
	}
	withWorkspaceCwdForTest(t, child)
	if err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		DefaultModel: stringPtrForTest("child-model"),
	}); err != nil {
		t.Fatalf("save child: %v", err)
	}

	// Inheritance only flows parent -> child; the parent must not pick up the
	// descendant's keys.
	withWorkspaceCwdForTest(t, parent)
	prefs, err := LoadWorkspaceChatPreferences()
	if err != nil {
		t.Fatalf("load parent: %v", err)
	}
	if prefs == nil || prefs.DefaultModel != "" {
		t.Fatalf("parent must not inherit from its child, got %+v", prefs)
	}
}

func TestWorkspacePrefsInheritanceChainOrder(t *testing.T) {
	withWorkspaceHomeForTest(t, t.TempDir())
	root := t.TempDir()
	parent := filepath.Join(root, "parent")
	child := filepath.Join(parent, "child")

	chain := WorkspacePrefsInheritanceChainPaths(child)
	if len(chain) == 0 {
		t.Fatalf("inheritance chain should not be empty")
	}
	childPath := WorkspacePrefsPathForPath(child)
	parentPath := WorkspacePrefsPathForPath(parent)
	if got := chain[len(chain)-1]; got != childPath {
		t.Fatalf("chain must end at the workspace's own prefs file: %s vs %s", got, childPath)
	}
	parentIdx, childIdx := -1, -1
	for i, p := range chain {
		if p == parentPath {
			parentIdx = i
		}
		if p == childPath {
			childIdx = i
		}
	}
	if parentIdx < 0 || childIdx < 0 || parentIdx >= childIdx {
		t.Fatalf("parent prefs must precede child prefs: parentIdx=%d childIdx=%d chain=%v", parentIdx, childIdx, chain)
	}
}

func TestWorkspacePrefsDeepMergeRoutingSubtree(t *testing.T) {
	withWorkspaceHomeForTest(t, t.TempDir())
	root := t.TempDir()
	parent := filepath.Join(root, "parent")
	child := filepath.Join(parent, "child")

	withWorkspaceCwdForTest(t, parent)
	if err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		Routing: &AICLIWorkspaceRoutingPreferences{
			MainAgent: &AICLIMainAgentRoutingConfig{DefaultDifficulty: "standard"},
		},
	}); err != nil {
		t.Fatalf("save parent routing: %v", err)
	}

	withWorkspaceCwdForTest(t, child)
	subEnabled := true
	if err := SaveWorkspaceChatPreferences(AICLIChatPreferenceUpdate{
		Routing: &AICLIWorkspaceRoutingPreferences{
			SubAgent: &AICLISubagentRoutingConfig{Enabled: &subEnabled},
		},
	}); err != nil {
		t.Fatalf("save child routing: %v", err)
	}

	prefs, err := LoadWorkspaceRoutingPreferences()
	if err != nil {
		t.Fatalf("load routing: %v", err)
	}
	if prefs == nil {
		t.Fatalf("routing prefs should load, got nil")
	}
	if prefs.MainAgent == nil || prefs.MainAgent.DefaultDifficulty != "standard" {
		t.Fatalf("child should inherit parent routing.main_agent, got %+v", prefs.MainAgent)
	}
	if prefs.SubAgent == nil || prefs.SubAgent.Enabled == nil || !*prefs.SubAgent.Enabled {
		t.Fatalf("child routing.sub_agent should be present, got %+v", prefs.SubAgent)
	}
}
