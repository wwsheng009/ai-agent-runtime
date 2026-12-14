package profile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreviewSandboxMigrationShowsDefaultDeltaAndPreservesOtherTemplates(t *testing.T) {
	preview, err := PreviewSandboxMigration("")
	if err != nil {
		t.Fatalf("PreviewSandboxMigration: %v", err)
	}

	changes := make(map[string]SandboxTemplateChange, len(preview.TemplateChanges))
	for _, change := range preview.TemplateChanges {
		changes[change.Template] = change
	}
	defaultChange, ok := changes["default"]
	if !ok {
		t.Fatal("default template missing from preview")
	}
	if !defaultChange.Changed || !defaultChange.BeforeSet || defaultChange.Before != "workspace" {
		t.Fatalf("expected default template to preview removal of top-level workspace sandbox, got %#v", defaultChange)
	}
	if defaultChange.NewInstallSet {
		t.Fatalf("new default template should omit top-level sandbox, got %#v", defaultChange.NewInstall)
	}

	for _, name := range []string{"coding", "docs", "full", "minimal", "review"} {
		change, ok := changes[name]
		if !ok {
			t.Errorf("template %q missing from preview", name)
			continue
		}
		if change.Changed || !change.BeforeSet || !change.NewInstallSet ||
			change.Before != "workspace" || change.NewInstall != "workspace" {
			t.Errorf("template %q should retain its explicit workspace sandbox, got %#v", name, change)
		}
	}

	report := FormatSandboxMigrationPreview(preview)
	for _, want := range []string{
		"agent.yaml 顶层 sandbox",
		"tools.sandbox",
		"/profile create <name> --template default",
		"现有文件不会自动迁移",
		"候选解析规则（未启用）",
		"共同允许范围",
		"--agent",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("preview report missing %q:\n%s", want, report)
		}
	}
}

func TestPreviewSandboxMigrationSeparatesExistingDeclarationsAndDoesNotWrite(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"profile.yaml": `profile:
  name: preview-fixture
  default_agent: default
tools:
  sandbox:
    profile_level: true
agents:
  default:
    tools:
      sandbox:
        inline_agent: true
`,
		"agents/default/agent.yaml": `sandbox: workspace
tools:
  sandbox:
    agent_tools: true
`,
		"agents/default/workspace/workspace.yaml": `tools:
  sandbox:
    workspace_tools: true
`,
		"agents/default/tools/policy.yaml": `sandbox:
  policy_file: true
`,
	}
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	preview, err := PreviewSandboxMigration(root)
	if err != nil {
		t.Fatalf("PreviewSandboxMigration: %v", err)
	}
	if len(preview.ExistingDeclarations) != 6 {
		t.Fatalf("expected six declarations from distinct sources, got %#v", preview.ExistingDeclarations)
	}

	found := map[string]bool{}
	for _, declaration := range preview.ExistingDeclarations {
		found[declaration.Agent+"|"+declaration.Field+"|"+declaration.Source] = true
	}
	for _, want := range []string{
		"*|tools.sandbox|" + filepath.ToSlash(filepath.Join(root, "profile.yaml")) + "#tools.sandbox",
		"default|tools.sandbox|" + filepath.ToSlash(filepath.Join(root, "profile.yaml")) + "#agents.default.tools.sandbox",
		"default|sandbox|" + filepath.ToSlash(filepath.Join(root, "agents", "default", "agent.yaml")) + "#sandbox",
		"default|tools.sandbox|" + filepath.ToSlash(filepath.Join(root, "agents", "default", "agent.yaml")) + "#tools.sandbox",
		"default|tools.sandbox|" + filepath.ToSlash(filepath.Join(root, "agents", "default", "workspace", "workspace.yaml")) + "#tools.sandbox",
		"default|tool_policy.sandbox|" + filepath.ToSlash(filepath.Join(root, "agents", "default", "tools", "policy.yaml")) + "#sandbox",
	} {
		if !found[want] {
			t.Errorf("missing declaration source %q, found %#v", want, found)
		}
	}

	report := FormatSandboxMigrationPreview(preview)
	for _, want := range []string{
		"agents/default/agent.yaml#sandbox",
		"agents/default/agent.yaml#tools.sandbox",
		"agents/default/workspace/workspace.yaml#tools.sandbox",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report missing source %q:\n%s", want, report)
		}
	}

	for rel, before := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read back %s: %v", rel, err)
		}
		if string(after) != before {
			t.Errorf("preview modified %s", rel)
		}
	}
}

func TestPreviewSandboxMigrationRejectsMalformedProfileWithoutWriting(t *testing.T) {
	root := t.TempDir()
	profilePath := filepath.Join(root, "profile.yaml")
	const malformed = "profile: [\n"
	if err := os.WriteFile(profilePath, []byte(malformed), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := PreviewSandboxMigration(root); err == nil {
		t.Fatal("expected malformed profile YAML to fail preview")
	}
	after, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != malformed {
		t.Fatal("failed preview modified profile.yaml")
	}
}
