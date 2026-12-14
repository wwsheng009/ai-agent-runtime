package skill

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeCatalogSkillFile(t *testing.T, dir, name string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte("---\nname: demo\ndescription: demo\n---\n"), 0o644))
	return path
}

func TestFilterCatalogEntriesKeepsWorkspaceSkill(t *testing.T) {
	workspace := t.TempDir()
	dir := filepath.Join(workspace, ".agents", "skills", "demo")
	path := writeCatalogSkillFile(t, dir, "SKILL.md")

	visible, hidden := FilterCatalogEntries([]SkillCatalogEntry{{
		Name: "demo", SourcePath: path, SourceDir: dir,
	}}, CatalogVisibilityOptions{WorkspaceRoot: workspace, PermissionMode: "default"})

	require.Len(t, visible, 1)
	require.Equal(t, "demo", visible[0].Name)
	require.Empty(t, hidden)
}

func TestFilterCatalogEntriesHidesUnadmittedExternalSkill(t *testing.T) {
	workspace, external := t.TempDir(), t.TempDir()
	dir := filepath.Join(external, "skills", "demo")
	path := writeCatalogSkillFile(t, dir, "SKILL.md")

	visible, hidden := FilterCatalogEntries([]SkillCatalogEntry{{
		Name: "demo", SourcePath: path, SourceDir: dir,
	}}, CatalogVisibilityOptions{WorkspaceRoot: workspace, PermissionMode: "default"})

	require.Empty(t, visible)
	require.Len(t, hidden, 1)
	require.Contains(t, hidden[0].Reason, "outside the readable scope")
}

func TestFilterCatalogEntriesAdmitsExternalSkillForReadOnlyOrBypass(t *testing.T) {
	workspace, external := t.TempDir(), t.TempDir()
	dir := filepath.Join(external, "skills", "demo")
	path := writeCatalogSkillFile(t, dir, "SKILL.md")
	entry := SkillCatalogEntry{Name: "demo", SourcePath: path, SourceDir: dir}

	visible, hidden := FilterCatalogEntries([]SkillCatalogEntry{entry}, CatalogVisibilityOptions{
		WorkspaceRoot: workspace, ReadOnlyRoots: []string{external}, PermissionMode: "default",
	})
	require.Len(t, visible, 1)
	require.Empty(t, hidden)

	visible, hidden = FilterCatalogEntries([]SkillCatalogEntry{entry}, CatalogVisibilityOptions{
		WorkspaceRoot: workspace, PermissionMode: "bypass_permissions",
	})
	require.Len(t, visible, 1)
	require.Empty(t, hidden)
}

func TestFilterCatalogEntriesUsesAdmittedRoots(t *testing.T) {
	workspace, external := t.TempDir(), t.TempDir()
	dir := filepath.Join(external, "skills", "demo")
	path := writeCatalogSkillFile(t, dir, "SKILL.md")

	visible, hidden := FilterCatalogEntries([]SkillCatalogEntry{{
		Name: "demo", SourcePath: path, SourceDir: dir,
	}}, CatalogVisibilityOptions{
		WorkspaceRoot: workspace, AllowedRoots: []string{external}, PermissionMode: "default",
	})
	require.Len(t, visible, 1)
	require.Empty(t, hidden)

	// A narrower static sandbox still wins over an admitted root.
	visible, hidden = FilterCatalogEntries([]SkillCatalogEntry{{
		Name: "demo", SourcePath: path, SourceDir: dir,
	}}, CatalogVisibilityOptions{
		WorkspaceRoot: workspace, AllowedRoots: []string{external}, PermissionMode: "bypass_permissions",
		StaticSandboxAllows: func(string) bool { return false },
	})
	require.Empty(t, visible, "a static sandbox denial must not be bypassed by an admitted root")
	require.Len(t, hidden, 1)
}

func TestFilterCatalogEntriesHidesMissingInstructionFile(t *testing.T) {
	workspace := t.TempDir()
	dir := filepath.Join(workspace, "skills", "demo")

	visible, hidden := FilterCatalogEntries([]SkillCatalogEntry{{
		Name: "demo", SourcePath: filepath.Join(dir, "SKILL.md"), SourceDir: dir,
	}}, CatalogVisibilityOptions{WorkspaceRoot: workspace, PermissionMode: "default"})

	require.Empty(t, visible)
	require.Len(t, hidden, 1)
	require.Contains(t, hidden[0].Reason, "not readable")
}

func TestFilterCatalogEntriesHidesEverythingWhenViewIsDenied(t *testing.T) {
	workspace := t.TempDir()
	dir := filepath.Join(workspace, "skills", "demo")
	path := writeCatalogSkillFile(t, dir, "SKILL.md")

	visible, hidden := FilterCatalogEntries([]SkillCatalogEntry{{
		Name: "demo", SourcePath: path, SourceDir: dir,
	}}, CatalogVisibilityOptions{
		WorkspaceRoot: workspace, PermissionMode: "bypass_permissions",
		ToolAllowed: func(name string) bool { return name != "view" },
	})

	require.Empty(t, visible)
	require.Len(t, hidden, 1)
	require.Contains(t, hidden[0].Reason, "view tool unavailable")
}

func TestFilterCatalogEntriesKeepsSingleFileSkillAndProgrammaticEntries(t *testing.T) {
	workspace := t.TempDir()
	path := writeCatalogSkillFile(t, workspace, "SKILL.md")

	visible, hidden := FilterCatalogEntries([]SkillCatalogEntry{
		{Name: "single-file", SourcePath: path},
		{Name: "programmatic"},
	}, CatalogVisibilityOptions{
		WorkspaceRoot: workspace, PermissionMode: "default",
		ToolAllowed: func(string) bool { return true },
	})

	require.Len(t, visible, 2)
	require.Empty(t, hidden)
}
