package runtimeapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	runtimeprompt "github.com/wwsheng009/ai-agent-runtime/internal/prompt"
)

func TestBuildRuntimeInstructionMessages_IncludesTaskDifficultyGuidanceWithoutProfile(t *testing.T) {
	messages := buildRuntimeInstructionMessages(nil, "codex")
	if len(messages) == 0 {
		t.Fatal("expected runtime instruction message")
	}
	content := primarySystemInstructionContent(messages)
	if !strings.Contains(content, "Task difficulty rating and subagent delegation policy:") {
		t.Fatalf("expected task difficulty guidance, got:\n%s", content)
	}
	if !strings.Contains(content, "difficulty_rationale") {
		t.Fatalf("expected difficulty rationale guidance, got:\n%s", content)
	}
}

func TestBuildRuntimeInstructionMessages_PreservesPromptTextAndAddsTaskDifficultyGuidance(t *testing.T) {
	messages := buildRuntimeInstructionMessages(&profileRuntimeState{
		PromptText: "Profile system prompt.",
	}, "codex")
	content := primarySystemInstructionContent(messages)
	if !strings.Contains(content, "Profile system prompt.") {
		t.Fatalf("expected profile prompt text, got:\n%s", content)
	}
	if !strings.Contains(content, "Task difficulty rating and subagent delegation policy:") {
		t.Fatalf("expected task difficulty guidance, got:\n%s", content)
	}
}

func TestBuildRuntimeInstructionMessages_AddsTaskDifficultyGuidanceToStructuredLayers(t *testing.T) {
	layers := runtimeprompt.NewLayers()
	layers.AddLayer(runtimeprompt.LayerBase, "Profile", "Profile system prompt.", "profile")
	layers.AddLayer(runtimeprompt.LayerDeveloper, "Tools", "Prefer rg when available.", "profile")

	messages := buildRuntimeInstructionMessages(&profileRuntimeState{
		PromptLayers: layers,
	}, "codex")
	content := primarySystemInstructionContent(messages)
	if !strings.Contains(content, "Profile system prompt.") {
		t.Fatalf("expected structured profile prompt, got:\n%s", content)
	}
	if !strings.Contains(content, "Task difficulty rating and subagent delegation policy:") {
		t.Fatalf("expected task difficulty guidance, got:\n%s", content)
	}
	if !messageListContainsText(messages, "Prefer rg when available.") {
		t.Fatalf("expected developer instruction to be preserved, got: %#v", messages)
	}
}

func TestBuildRuntimeInstructionMessages_IncludesMultiAgentCollaborationGuidanceOnce(t *testing.T) {
	messages := buildRuntimeInstructionMessages(&profileRuntimeState{
		PromptText: "Profile system prompt.",
	}, "codex")
	content := primarySystemInstructionContent(messages)
	if !strings.Contains(content, "Multi-agent collaboration guidance:") {
		t.Fatalf("expected collaboration guidance, got:\n%s", content)
	}
	if !strings.Contains(content, "continue meaningful non-overlapping work in the same turn") {
		t.Fatalf("expected spawn-then-work guidance, got:\n%s", content)
	}
	if strings.Count(content, "Multi-agent collaboration guidance:") != 1 {
		t.Fatalf("expected collaboration guidance once, got:\n%s", content)
	}

	again := withDelegationGuidance(messages)
	againContent := primarySystemInstructionContent(again)
	if strings.Count(againContent, "Multi-agent collaboration guidance:") != 1 ||
		strings.Count(againContent, "Task difficulty rating and subagent delegation policy:") != 1 {
		t.Fatalf("expected idempotent guidance composition, got:\n%s", againContent)
	}
}

func TestBuildRuntimeInstructionMessages_LoadsAgentsAfterProfile(t *testing.T) {
	homeDir := t.TempDir()
	workspace := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	if err := os.MkdirAll(filepath.Join(homeDir, ".aicli"), 0o755); err != nil {
		t.Fatalf("mkdir user config: %v", err)
	}
	for path, body := range map[string]string{
		filepath.Join(homeDir, ".aicli", "AGENTS.md"):  "User instruction marker.",
		filepath.Join(workspace, "AGENTS.md"):          "Workspace instruction marker.",
		filepath.Join(workspace, "AGENTS.override.md"): "Override must not load.",
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	structured := runtimeprompt.NewLayers()
	structured.AddLayer(runtimeprompt.LayerBase, "Profile", "Profile instruction marker.", "profile")
	states := map[string]*profileRuntimeState{
		"text":         {PromptText: "Profile instruction marker."},
		"empty_layers": {PromptText: "Profile instruction marker.", PromptLayers: runtimeprompt.NewLayers()},
		"structured":   {PromptText: "Must not duplicate structured profile.", PromptLayers: structured},
	}
	for stateName, state := range states {
		t.Run(stateName, func(t *testing.T) {
			for _, provider := range []string{"codex", "openai"} {
				for _, withWorkspace := range []bool{false, true} {
					path := ""
					if withWorkspace {
						path = workspace
					}
					for _, head := range []bool{false, true} {
						messages := buildRuntimeInstructionMessages(state, provider)
						if head {
							messages = buildRuntimeInstructionHeadMessages(state, provider)
						}
						messages = sessionUserContext(nil, path, "env").Inject(messages)
						var parts []string
						for _, message := range messages {
							if strings.Contains(message.Content, "User instruction marker.") && !runtimeprompt.IsSessionUserContext(message) {
								t.Fatalf("workspace instructions elevated to %s", message.Role)
							}
							parts = append(parts, message.Content)
						}
						content := strings.Join(parts, "\n\n")
						expected := []string{"Profile instruction marker.", "User instruction marker."}
						if withWorkspace {
							expected = append(expected, "Workspace instruction marker.")
						}
						last := -1
						for _, marker := range expected {
							index := strings.Index(content, marker)
							if strings.Count(content, marker) != 1 || index <= last {
								t.Fatalf("provider=%s workspace=%t head=%t: expected %q once in order, got:\n%s",
									provider, withWorkspace, head, marker, content)
							}
							last = index
						}
						if strings.Contains(content, "Override must not load.") ||
							strings.Contains(content, "Must not duplicate structured profile.") {
							t.Fatalf("unexpected instructions:\n%s", content)
						}
					}
				}
			}
		})
	}
}
