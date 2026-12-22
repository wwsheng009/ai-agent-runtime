package agentrole

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
)

func writeAgentRoleFixture(t *testing.T, project, name, body string) {
	t.Helper()
	dir := filepath.Join(project, ".agents", "agents")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name+".md"), []byte(body), 0o600))
}

func TestResolveAgentDefinitionProducesFrozenSnapshot(t *testing.T) {
	ctx := context.Background()
	project := t.TempDir()
	writeAgentRoleFixture(t, project, "file-reviewer", `---
name: file-reviewer
description: File reviewer
tools: [view, grep]
disallowedTools: [shell]
skills: [review-skill]
model: file-model
reasoningEffort: high
permissionMode: plan
maxTurns: 8
---
Review the requested files with concrete evidence.
`)

	resolver := Resolver{
		DiscoverOptions: agentdef.DiscoverOptions{ProjectRoot: project, UserHome: t.TempDir()},
	}
	resolved, err := resolver.Resolve(ctx, agentdef.RoleRef{Source: string(agentdef.SourceProject), Key: "file-reviewer"})
	require.NoError(t, err)
	require.Equal(t, "file-model", resolved.Binding.Model)
	require.Equal(t, "high", resolved.Binding.ReasoningEffort)
	require.Equal(t, 8, resolved.Binding.MaxTurns)
	require.Contains(t, resolved.Binding.PromptText, "Review the requested files")
	require.Equal(t, []string{"view", "grep"}, resolved.Binding.ToolAllowlist)
	require.Equal(t, []string{"shell"}, resolved.Binding.ToolDenylist)
	require.Equal(t, []string{"review-skill"}, resolved.Binding.SkillAllowlist)
	require.NotEmpty(t, resolved.Snapshot.ContentHash)
	require.Equal(t, agentdef.RoleSpecSchemaVersion, resolved.Snapshot.Spec.SchemaVersion)
	require.Equal(t, "file-reviewer", resolved.Snapshot.Spec.Name)
	require.Contains(t, resolved.Snapshot.Spec.RolePrompt, "Review the requested files")
	require.NotNil(t, resolved.Snapshot.Spec.ToolPolicy)
	require.Equal(t, []string{"view", "grep"}, resolved.Snapshot.Spec.ToolPolicy.Allowlist)
	require.Equal(t, []string{"shell"}, resolved.Snapshot.Spec.ToolPolicy.Denylist)
	require.NotNil(t, resolved.Snapshot.Spec.ModelPreference)
	require.Equal(t, "file-model", *resolved.Snapshot.Spec.ModelPreference.Model)

	// The snapshot must remain usable without consulting the filesystem again.
	rebuilt, err := resolved.Snapshot.Binding()
	require.NoError(t, err)
	require.Equal(t, resolved.Binding.PromptText, rebuilt.PromptText)
	require.Equal(t, resolved.Binding.Model, rebuilt.Model)
	require.Equal(t, resolved.Binding.ToolAllowlist, rebuilt.ToolAllowlist)
}

func TestResolveRejectsVersionedAndUnknownAgentDefinitions(t *testing.T) {
	ctx := context.Background()
	project := t.TempDir()
	writeAgentRoleFixture(t, project, "same", "---\nname: same\n---\nFile role.")
	resolver := Resolver{
		DiscoverOptions: agentdef.DiscoverOptions{ProjectRoot: project, UserHome: t.TempDir()},
	}

	_, err := resolver.Resolve(ctx, agentdef.RoleRef{Source: SourceAgentDef, Key: "same", Version: 2})
	require.ErrorIs(t, err, ErrRoleVersionUnset)

	_, err = resolver.Resolve(ctx, agentdef.RoleRef{Source: SourceAgentDef, Key: "missing"})
	require.ErrorIs(t, err, ErrRoleNotFound)

	_, err = resolver.Resolve(ctx, agentdef.RoleRef{Source: string(agentdef.SourceUser), Key: "same"})
	require.ErrorIs(t, err, ErrRoleNotFound)

	resolved, err := resolver.Resolve(ctx, agentdef.RoleRef{Source: SourceAuto, Key: "same"})
	require.NoError(t, err)
	require.Equal(t, string(agentdef.SourceProject), resolved.Ref.Source)
	require.Equal(t, "same", resolved.Ref.Key)
}

func TestResolveLegacyUsesFileDefinitionsAndUnknownFallback(t *testing.T) {
	ctx := context.Background()
	project := t.TempDir()
	writeAgentRoleFixture(t, project, "same", "---\nname: same\n---\nFile role.")
	resolver := Resolver{
		DiscoverOptions: agentdef.DiscoverOptions{ProjectRoot: project, UserHome: t.TempDir()},
	}

	resolved, found, err := resolver.ResolveLegacy(ctx, "same")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, string(agentdef.SourceProject), resolved.Ref.Source)

	resolved, found, err = resolver.ResolveLegacy(ctx, "missing")
	require.NoError(t, err)
	require.False(t, found)
	require.Nil(t, resolved)
}
