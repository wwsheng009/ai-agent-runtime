package prompt

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	defaultWorkspaceInstructionBudget = 12 * 1024
	workspaceInstructionFileName      = "AGENTS.md"
)

// LoadWorkspaceInstructions loads user-level instructions first, then discovers
// workspace-level instruction files from the workspace root toward the current
// directory and appends them as layered prompt fragments.
func LoadWorkspaceInstructions(path string, budgetBytes int) (*Layers, error) {
	homeDir, _ := os.UserHomeDir()
	return loadWorkspaceInstructions(path, budgetBytes, homeDir)
}

func loadWorkspaceInstructions(path string, budgetBytes int, homeDir string) (*Layers, error) {
	path = strings.TrimSpace(path)
	if budgetBytes <= 0 {
		budgetBytes = defaultWorkspaceInstructionBudget
	}

	layers := NewLayers()
	remaining := budgetBytes
	seen := make(map[string]struct{})

	if homeDir = strings.TrimSpace(homeDir); homeDir != "" {
		userInstructionPath := filepath.Join(homeDir, ".aicli", workspaceInstructionFileName)
		var err error
		remaining, err = appendWorkspaceInstruction(
			layers,
			userInstructionPath,
			"User Instructions",
			remaining,
			seen,
		)
		if err != nil {
			return nil, err
		}
	}

	if path == "" {
		return layers, nil
	}
	start, err := resolveWorkspaceInstructionDir(path)
	if err != nil {
		return nil, err
	}

	for _, dir := range workspaceAncestorDirs(start) {
		filePath := filepath.Join(dir, workspaceInstructionFileName)
		var err error
		remaining, err = appendWorkspaceInstruction(
			layers,
			filePath,
			workspaceInstructionTitle(start, dir),
			remaining,
			seen,
		)
		if err != nil {
			return nil, err
		}
		if remaining <= 0 {
			break
		}
	}

	return layers, nil
}

func appendWorkspaceInstruction(
	layers *Layers,
	filePath, title string,
	remaining int,
	seen map[string]struct{},
) (int, error) {
	info, err := os.Stat(filePath)
	if err != nil || info.IsDir() || remaining <= 0 {
		return remaining, nil
	}

	key := instructionPathKey(filePath)
	if _, ok := seen[key]; ok {
		return remaining, nil
	}
	seen[key] = struct{}{}

	content, err := loadPromptFile(filePath)
	if err != nil {
		return remaining, fmt.Errorf("read workspace instruction file %s: %w", filePath, err)
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return remaining, nil
	}

	if len(content) > remaining {
		content = truncateWorkspaceInstruction(content, remaining)
	}
	if strings.TrimSpace(content) == "" {
		return remaining, nil
	}
	layers.AddLayer(LayerUser, title, content, filePath)
	return remaining - len(content), nil
}

func instructionPathKey(path string) string {
	cleaned := filepath.Clean(path)
	if absolute, err := filepath.Abs(cleaned); err == nil {
		cleaned = absolute
	}
	if os.PathSeparator == '\\' {
		return strings.ToLower(cleaned)
	}
	return cleaned
}

func resolveWorkspaceInstructionDir(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return filepath.Clean(path), nil
	}
	return filepath.Dir(filepath.Clean(path)), nil
}

func workspaceAncestorDirs(start string) []string {
	if strings.TrimSpace(start) == "" {
		return nil
	}
	parts := make([]string, 0, 8)
	current := filepath.Clean(start)
	for {
		parts = append(parts, current)
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	for left, right := 0, len(parts)-1; left < right; left, right = left+1, right-1 {
		parts[left], parts[right] = parts[right], parts[left]
	}
	return parts
}

func workspaceInstructionTitle(startDir, ownerDir string) string {
	startDir = filepath.Clean(startDir)
	ownerDir = filepath.Clean(ownerDir)
	if sameDirectory(startDir, ownerDir) {
		return "Workspace Instructions"
	}
	rel, err := filepath.Rel(ownerDir, startDir)
	if err != nil || strings.TrimSpace(rel) == "" || rel == "." {
		return "Workspace Instructions"
	}
	return "Workspace Instructions (" + filepath.ToSlash(rel) + ")"
}

func sameDirectory(left, right string) bool {
	return strings.EqualFold(filepath.Clean(left), filepath.Clean(right))
}

func truncateWorkspaceInstruction(content string, limit int) string {
	if limit <= 0 {
		return ""
	}
	content = strings.TrimSpace(content)
	if len(content) <= limit {
		return content
	}
	suffix := "\n\nNote: content truncated for prompt budget."
	if len(suffix) > limit {
		suffix = ""
		if limit >= 3 {
			suffix = "..."
		}
	}
	end := limit - len(suffix)
	for end > 0 && !utf8.RuneStart(content[end]) {
		end--
	}
	return strings.TrimSpace(content[:end]) + suffix
}
