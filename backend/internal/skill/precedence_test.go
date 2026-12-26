package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func precedenceRoots(t *testing.T) (string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	user := filepath.Join(home, ".agents", "skills")
	project := filepath.Join(home, "workspace", ".agents", "skills")
	require.NoError(t, os.MkdirAll(project, 0755))
	return user, project
}

func TestEffectiveSkillPrecedence(t *testing.T) {
	user, project := precedenceRoots(t)
	near := filepath.Join(filepath.Dir(filepath.Dir(project)), "sub", ".agents", "skills")
	userFile := writeStandardSkill(t, user, "shared", "---\nname: shared\ndescription: user\n---\nuser body\n")
	writeStandardSkill(t, user, "other", "---\nname: other\ndescription: other\n---\nother body\n")
	parent := writeStandardSkill(t, project, "shared", "---\nname: shared\ndescription: parent\n---\nparent body\n")
	winner := writeStandardSkill(t, near, "shared", "---\nname: SHARED\ndescription: nearest\n---\nproject body\n")
	loader := NewLoader(nil)
	for _, dirs := range [][]string{{user, project, near}, {near, project, user}} {
		full, err := loader.LoadAll(dirs)
		require.NoError(t, err)
		require.Len(t, full, 2)
		stubs, err := loader.DiscoverAll(dirs)
		require.NoError(t, err)
		require.Len(t, stubs, 2)
		for _, load := range []func([]string, *Registry) error{loader.LoadAllWithRegistry, loader.DiscoverAllWithRegistry} {
			r := NewRegistry(nil)
			require.NoError(t, load(dirs, r))
			require.Len(t, r.List(), 2)
			require.Len(t, r.ListSummaries(), 2)
			s, ok := r.Get(" Shared ")
			require.True(t, ok)
			require.Equal(t, winner, skillIdentityPath(s))
			summary, ok := r.GetSummary("shared")
			require.True(t, ok)
			require.Equal(t, winner, skillSummaryIdentityPath(summary))
			hydrated, err := r.Hydrate(s)
			require.NoError(t, err)
			require.Contains(t, hydrated.Body, "project body")
			for _, path := range []string{parent, userFile} {
				_, ok := r.GetByPath(path)
				require.False(t, ok)
				_, ok = r.GetSummaryByPath(path)
				require.False(t, ok)
			}
		}
	}
}

func TestEffectiveSkillUnavailableDoesNotFallThrough(t *testing.T) {
	user, project := precedenceRoots(t)
	writeStandardSkill(t, user, "shared", "---\nname: shared\ndescription: user\n---\nuser body\n")
	path := filepath.Join(project, "skill.yaml")
	require.NoError(t, os.WriteFile(path, []byte("name: shared\ndescription: project\ntools: [absent]\ntriggers:\n  - type: keyword\n    values: [project]\n    weight: 1\n"), 0644))
	mcp := newFakeSkillsMCPManager()
	loader := NewLoader(mcp)
	for _, load := range []func([]string, *Registry) error{loader.LoadAllWithRegistry, loader.DiscoverAllWithRegistry} {
		r := NewRegistry(mcp)
		require.NoError(t, load([]string{user, project}, r))
		require.Zero(t, r.Count())
		missing, ok := r.LookupUnavailable("SHARED")
		require.True(t, ok)
		require.Equal(t, path, missing.Path)
	}
}

func TestEffectiveSkillRegistryReplacesRoutingIndexes(t *testing.T) {
	user, project := precedenceRoots(t)
	makeSkill := func(root, keyword string) *Skill {
		return &Skill{
			Name: "shared", Description: keyword, Source: &SkillSource{Path: filepath.Join(root, "shared", "skill.yaml")},
			Triggers: []Trigger{{Type: "keyword", Values: []string{keyword}, Weight: 1},
				{Type: "pattern", Values: []string{keyword}, Weight: 1}},
		}
	}
	first, second := makeSkill(user, "personal"), makeSkill(project, "workspace")
	r := NewRegistry(nil)
	require.NoError(t, r.Register(first))
	require.NotEmpty(t, r.Search("personal"))
	require.NoError(t, r.Register(second))
	require.NoError(t, r.Register(first))
	require.Empty(t, r.Search("personal"))
	require.Zero(t, r.GetWeight(first))
	require.Equal(t, []*Skill{second}, r.Search("workspace"))
	_, ok := r.GetByPath(first.Source.Path)
	require.False(t, ok)
	r.Unregister(" SHARED ")
	require.Empty(t, r.ListSummaries())
	require.Empty(t, r.Search("workspace"))
}

func TestEffectiveSkillHotReload(t *testing.T) {
	user, project := precedenceRoots(t)
	userPath := writeStandardSkill(t, user, "shared", "---\nname: shared\ndescription: user\n---\nuser body\n")
	r := NewRegistry(nil)
	loader := NewLoader(nil)
	h, err := NewHotReload(loader, r)
	require.NoError(t, err)
	t.Cleanup(func() { _ = h.watcher.Close() })
	h.skillDirs = []string{user, project}
	check := func(path, body string) *Skill {
		t.Helper()
		require.Equal(t, 1, r.Count())
		s, ok := r.Get("shared")
		require.True(t, ok)
		require.Equal(t, path, skillIdentityPath(s))
		hydrated, err := r.Hydrate(s)
		require.NoError(t, err)
		require.Contains(t, hydrated.Body, body)
		return s
	}
	require.NoError(t, h.Reload())
	old := check(userPath, "user body")
	projectPath := writeStandardSkill(t, project, "shared", "---\nname: shared\ndescription: project\n---\nproject body\n")
	h.reloadSkill(projectPath)
	require.NotContains(t, r.loadedCache, userPath)
	_, err = r.Hydrate(old)
	require.Error(t, err)
	check(projectPath, "project body")
	h.reloadSkill(userPath)
	check(projectPath, "project body")
	loader.SetNameFilter(func(name string) bool { return !strings.EqualFold(name, "shared") })
	h.reloadSkill(projectPath)
	require.Zero(t, r.Count())
	require.NoError(t, h.Reload())
	require.Zero(t, r.Count())
	loader.SetNameFilter(nil)
	require.NoError(t, h.Reload())
	old = check(projectPath, "project body")
	require.NoError(t, os.Remove(projectPath))
	h.reloadSkill(projectPath)
	check(userPath, "user body")
	_, ok := r.GetSummaryByPath(projectPath)
	require.False(t, ok)
	require.NotContains(t, r.loadedCache, projectPath)
	_, err = r.Hydrate(old)
	require.Error(t, err)
}
