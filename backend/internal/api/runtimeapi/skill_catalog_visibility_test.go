package runtimeapi

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
)

func registerCatalogTestSkill(t *testing.T, registry *skill.Registry, name, path string) {
	t.Helper()
	dir := filepath.Dir(path)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(path, []byte("---\nname: "+name+"\ndescription: "+name+" skill\n---\n"), 0o644))
	require.NoError(t, registry.Register(&skill.Skill{
		Name:        name,
		Description: name + " skill",
		Source: &skill.SkillSource{
			Path:  path,
			Dir:   dir,
			Layer: "repo",
		},
	}))
}

// The resident catalog must only advertise skills the session can actually
// open. Entries outside the workspace/admitted/read-only roots are hidden
// without prompting and without recording an admission.
func TestBuildSkillCatalogMessagesFiltersUnreadableEntries(t *testing.T) {
	workspace, external := t.TempDir(), t.TempDir()
	registry := skill.NewRegistry(nil)
	registerCatalogTestSkill(t, registry, "inside", filepath.Join(workspace, "skills", "inside", "SKILL.md"))
	registerCatalogTestSkill(t, registry, "outside", filepath.Join(external, "skills", "outside", "SKILL.md"))

	messages := buildSkillCatalogMessages(registry, &agentconfig.SkillsRuntimeConfig{}, skill.CatalogVisibilityOptions{
		WorkspaceRoot:  workspace,
		PermissionMode: "default",
	})
	require.Len(t, messages, 1)
	require.Contains(t, messages[0].Content, "inside")
	require.NotContains(t, messages[0].Content, "outside")

	// With the same external root admitted, the entry becomes visible.
	messages = buildSkillCatalogMessages(registry, &agentconfig.SkillsRuntimeConfig{}, skill.CatalogVisibilityOptions{
		WorkspaceRoot:  workspace,
		AllowedRoots:   []string{external},
		PermissionMode: "default",
	})
	require.Len(t, messages, 1)
	require.Contains(t, messages[0].Content, "inside")
	require.Contains(t, messages[0].Content, "outside")

	// Session switch: rebuilding for the other workspace must re-evaluate the
	// catalog, not reuse the previous visibility result.
	messages = buildSkillCatalogMessages(registry, &agentconfig.SkillsRuntimeConfig{}, skill.CatalogVisibilityOptions{
		WorkspaceRoot:  external,
		PermissionMode: "default",
	})
	require.Len(t, messages, 1)
	require.Contains(t, messages[0].Content, "outside")
	require.NotContains(t, messages[0].Content, "inside")
}

func TestBuildSkillCatalogMessagesHidesAllWhenViewDenied(t *testing.T) {
	workspace := t.TempDir()
	registry := skill.NewRegistry(nil)
	registerCatalogTestSkill(t, registry, "inside", filepath.Join(workspace, "skills", "inside", "SKILL.md"))

	messages := buildSkillCatalogMessages(registry, &agentconfig.SkillsRuntimeConfig{}, skill.CatalogVisibilityOptions{
		WorkspaceRoot:  workspace,
		PermissionMode: "bypass_permissions",
		ToolAllowed:    func(name string) bool { return name != "view" },
	})
	require.Empty(t, messages)
}
