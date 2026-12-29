package prompt

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestLayersCompileInstructionMessages_PreservesDeveloperForCodex(t *testing.T) {
	layers := NewLayers()
	layers.AddLayer(LayerBase, "Profile System", "System guardrails", "system.md")
	layers.AddLayer(LayerDeveloper, "Profile Tools", "Prefer rg when available", "tools.md")
	layers.AddLayer(LayerUser, "Workspace Instructions", "Stay inside the repo", "AGENTS.md")

	messages := layers.CompileInstructionMessages("codex")
	if len(messages) != 3 {
		t.Fatalf("expected 3 instruction messages, got %#v", messages)
	}
	if messages[0].Role != "system" {
		t.Fatalf("expected first message role system, got %q", messages[0].Role)
	}
	if messages[1].Role != "developer" {
		t.Fatalf("expected second message role developer, got %q", messages[1].Role)
	}
	if messages[2].Role != "developer" {
		t.Fatalf("expected third message role developer, got %q", messages[2].Role)
	}
	if got := messages[0].Metadata["prompt_layer"]; got != LayerBase {
		t.Fatalf("expected base layer metadata, got %#v", got)
	}
	if got := messages[1].Metadata["prompt_layer"]; got != LayerDeveloper {
		t.Fatalf("expected developer layer metadata, got %#v", got)
	}
	if got := messages[2].Metadata["prompt_layer"]; got != LayerUser {
		t.Fatalf("expected user layer metadata, got %#v", got)
	}
}

func TestLayersCompileInstructionMessages_CollapsesDeveloperForAnthropic(t *testing.T) {
	layers := NewLayers()
	layers.AddLayer(LayerBase, "Profile System", "System guardrails", "")
	layers.AddLayer(LayerUser, "Workspace Instructions", "Stay inside the repo", "AGENTS.md")

	messages := layers.CompileInstructionMessages("anthropic")
	if len(messages) != 2 {
		t.Fatalf("expected instruction layers to preserve boundaries, got %#v", messages)
	}
	if messages[0].Role != "system" {
		t.Fatalf("expected first collapsed system message, got %q", messages[0].Role)
	}
	if messages[1].Role != "system" {
		t.Fatalf("expected second collapsed system message, got %q", messages[1].Role)
	}
	if messages[0].Metadata["prompt_layer"] != LayerBase {
		t.Fatalf("expected base layer metadata, got %#v", messages[0].Metadata["prompt_layer"])
	}
	if messages[1].Metadata["prompt_layer"] != LayerUser {
		t.Fatalf("expected user layer metadata, got %#v", messages[1].Metadata["prompt_layer"])
	}
}

func TestLayersRenderModelVisibleLayout_IncludesStableLayerMarkers(t *testing.T) {
	layers := NewLayers()
	layers.AddLayer(LayerBase, "Base", "Base guardrail", "system.md")
	layers.AddLayer(LayerDeveloper, "Tools", "Prefer rg", "tools.md")
	layers.AddLayer(LayerUser, "Workspace", "Read AGENTS", "AGENTS.md")

	layout := layers.RenderModelVisibleLayout("codex")
	expected := `[base/system]
# Base
Source: system.md
Base guardrail

[developer/developer]
# Tools
Source: tools.md
Prefer rg

[user/developer]
# Workspace
Source: AGENTS.md
Read AGENTS`
	if layout != expected {
		t.Fatalf("unexpected model-visible layout:\n%s", layout)
	}
}

func TestSummarizeInstructionMessages_ExtractsLayersAndSources(t *testing.T) {
	messages := []runtimetypes.Message{
		{
			Role:    RoleSystem,
			Content: "Base guardrail",
			Metadata: runtimetypes.Metadata{
				"prompt_layer":  "base",
				"prompt_source": "system.md",
			},
		},
		{
			Role:    RoleDeveloper,
			Content: "Prefer rg",
			Metadata: runtimetypes.Metadata{
				"prompt_layer":  "developer",
				"prompt_source": "tools.md",
			},
		},
		{
			Role:    RoleDeveloper,
			Content: "Read AGENTS",
			Metadata: runtimetypes.Metadata{
				"prompt_layer":  "user",
				"prompt_source": `E:\projects\ai\ai-agent-runtime\AGENTS.md`,
			},
		},
	}

	summary := SummarizeInstructionMessages(messages)
	expectedSummary := "layers=base/system -> developer/developer -> user/developer | sources=system.md, tools.md, AGENTS.md"
	if summary.Summary != expectedSummary {
		t.Fatalf("unexpected layout summary: %q", summary.Summary)
	}
	if len(summary.Layers) != 3 || summary.Layers[0] != "base/system" || summary.Layers[2] != "user/developer" {
		t.Fatalf("unexpected layers: %#v", summary.Layers)
	}
	if len(summary.Sources) != 3 || summary.Sources[0] != "system.md" || summary.Sources[2] != "AGENTS.md" {
		t.Fatalf("unexpected sources: %#v", summary.Sources)
	}
}

func TestLoadWorkspaceInstructions_LoadsUserInstructionsBeforeWorkspaceInstructions(t *testing.T) {
	root := t.TempDir()
	homeDir := filepath.Join(root, "home")
	projectDir := filepath.Join(root, "repo")
	workDir := filepath.Join(projectDir, "pkg", "feature")
	if err := os.MkdirAll(filepath.Join(homeDir, ".aicli"), 0o755); err != nil {
		t.Fatalf("mkdir user config dir: %v", err)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir work dir: %v", err)
	}

	userInstructionPath := filepath.Join(homeDir, ".aicli", "AGENTS.md")
	writePromptFile(t, userInstructionPath, "User instructions")
	writePromptFile(t, filepath.Join(projectDir, "AGENTS.md"), "Root instructions")
	writePromptFile(t, filepath.Join(workDir, "AGENTS.md"), "Feature instructions")
	writePromptFile(t, filepath.Join(workDir, "AGENTS.override.md"), "Override must not load")

	layers, err := loadWorkspaceInstructions(workDir, 4096, homeDir)
	if err != nil {
		t.Fatalf("loadWorkspaceInstructions: %v", err)
	}
	if layers == nil || len(layers.Fragments) != 3 {
		t.Fatalf("expected 3 instruction fragments, got %#v", layers)
	}
	for index, fragment := range layers.Fragments {
		if fragment.Layer != LayerUser {
			t.Fatalf("expected instruction fragment %d to use user layer, got %#v", index, fragment)
		}
	}

	if layers.Fragments[0].Source != userInstructionPath {
		t.Fatalf("expected user AGENTS first, got %#v", layers.Fragments[0])
	}
	if layers.Fragments[1].Source != filepath.Join(projectDir, "AGENTS.md") {
		t.Fatalf("expected root AGENTS second, got %#v", layers.Fragments[1])
	}
	if layers.Fragments[2].Source != filepath.Join(workDir, "AGENTS.md") {
		t.Fatalf("expected leaf AGENTS third, got %#v", layers.Fragments[2])
	}
	for _, fragment := range layers.Fragments {
		if fragment.Body == "Override must not load" {
			t.Fatal("AGENTS.override.md must not be loaded")
		}
	}
}

func TestLoadWorkspaceInstructions_LoadsUserInstructionsWithoutWorkspacePath(t *testing.T) {
	root := t.TempDir()
	homeDir := filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(homeDir, ".aicli"), 0o755); err != nil {
		t.Fatalf("mkdir user config dir: %v", err)
	}
	userInstructionPath := filepath.Join(homeDir, ".aicli", "AGENTS.md")
	writePromptFile(t, userInstructionPath, "User-only instructions")

	layers, err := loadWorkspaceInstructions("", 4096, homeDir)
	if err != nil {
		t.Fatalf("loadWorkspaceInstructions: %v", err)
	}
	if layers == nil || len(layers.Fragments) != 1 {
		t.Fatalf("expected one user instruction fragment, got %#v", layers)
	}
	if layers.Fragments[0].Source != userInstructionPath || layers.Fragments[0].Body != "User-only instructions" {
		t.Fatalf("unexpected user instruction fragment: %#v", layers.Fragments[0])
	}
}

func TestLoadWorkspaceInstructions_DeduplicatesUserFileInWorkspaceAncestors(t *testing.T) {
	homeDir := t.TempDir()
	workDir := filepath.Join(homeDir, ".aicli", "workspace")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	userPath := filepath.Join(homeDir, ".aicli", "AGENTS.md")
	writePromptFile(t, userPath, "User instructions")
	writePromptFile(t, filepath.Join(workDir, "AGENTS.md"), "Workspace instructions")

	layers, err := loadWorkspaceInstructions(workDir, 4096, homeDir)
	if err != nil {
		t.Fatalf("loadWorkspaceInstructions: %v", err)
	}
	if len(layers.Fragments) != 2 || layers.Fragments[0].Source != userPath {
		t.Fatalf("expected user instructions exactly once before workspace, got %#v", layers.Fragments)
	}
}

func TestLoadWorkspaceInstructions_IgnoresOverrideOnlyDirectory(t *testing.T) {
	workDir := t.TempDir()
	writePromptFile(t, filepath.Join(workDir, "AGENTS.override.md"), "Must not load")

	layers, err := loadWorkspaceInstructions(workDir, 4096, "")
	if err != nil {
		t.Fatalf("loadWorkspaceInstructions: %v", err)
	}
	if layers.HasAny() {
		t.Fatalf("expected no instructions from override-only directory, got %#v", layers.Fragments)
	}
}

func TestLoadWorkspaceInstructions_EnforcesUTF8ByteBudget(t *testing.T) {
	homeDir := t.TempDir()
	workDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(homeDir, ".aicli"), 0o755); err != nil {
		t.Fatalf("mkdir user config: %v", err)
	}
	writePromptFile(t, filepath.Join(homeDir, ".aicli", "AGENTS.md"), "用户级")
	writePromptFile(t, filepath.Join(workDir, "AGENTS.md"), strings.Repeat("工作区🙂", 100))

	for _, budget := range []int{1, 2, 3, 8, 9, 10, 64, 128} {
		t.Run(strconv.Itoa(budget), func(t *testing.T) {
			layers, err := loadWorkspaceInstructions(workDir, budget, homeDir)
			if err != nil {
				t.Fatalf("loadWorkspaceInstructions: %v", err)
			}
			total := 0
			for _, fragment := range layers.Fragments {
				if !utf8.ValidString(fragment.Body) {
					t.Fatalf("instruction body must remain valid UTF-8: %q", fragment.Body)
				}
				total += len(fragment.Body)
			}
			if total > budget {
				t.Fatalf("instruction bodies exceed byte budget: got %d, limit %d", total, budget)
			}
		})
	}
}

func TestResolveWorkspaceInstructionDir_NormalizesRelativePaths(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get cwd: %v", err)
	}
	got, err := resolveWorkspaceInstructionDir(".")
	if err != nil {
		t.Fatalf("resolveWorkspaceInstructionDir: %v", err)
	}
	if got != filepath.Clean(cwd) {
		t.Fatalf("expected absolute workspace path %q, got %q", cwd, got)
	}
}
