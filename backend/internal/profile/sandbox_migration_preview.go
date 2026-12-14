package profile

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// SandboxMigrationPreview reports the proposed new-install template change and
// the sandbox declarations currently present in one profile. It is read-only
// and deliberately does not call Resolve or modify profile files.
type SandboxMigrationPreview struct {
	ProfileRoot             string                  `json:"profile_root,omitempty"`
	TemplateChanges         []SandboxTemplateChange `json:"template_changes"`
	ExistingDeclarations    []SandboxDeclaration    `json:"existing_declarations,omitempty"`
	AffectedCommands        []string                `json:"affected_commands"`
	AffectedFlows           []string                `json:"affected_flows"`
	CandidateSemantics      string                  `json:"candidate_semantics"`
	CandidateExecutionPaths []string                `json:"candidate_execution_paths"`
	UnchangedExecutionPaths []string                `json:"unchanged_execution_paths"`
}

// SandboxTemplateChange compares the default agent sandbox declaration before
// and after the proposed new-install template update.
type SandboxTemplateChange struct {
	Template      string      `json:"template"`
	Source        string      `json:"source"`
	Before        interface{} `json:"before,omitempty"`
	BeforeSet     bool        `json:"before_set"`
	NewInstall    interface{} `json:"new_install,omitempty"`
	NewInstallSet bool        `json:"new_install_set"`
	Changed       bool        `json:"changed"`
}

// SandboxDeclaration identifies a declaration and its YAML source. Field
// distinguishes agent.yaml's top-level sandbox from tools.sandbox.
type SandboxDeclaration struct {
	Agent  string      `json:"agent"`
	Field  string      `json:"field"`
	Source string      `json:"source"`
	Value  interface{} `json:"value"`
}

const defaultTemplateSandboxBeforeMigration = "workspace"

// PreviewSandboxMigration reads the embedded templates and, when root is
// non-empty, the profile rooted there. It performs no writes and does not
// change the profile resolver's current behavior.
func PreviewSandboxMigration(root string) (*SandboxMigrationPreview, error) {
	preview := &SandboxMigrationPreview{
		TemplateChanges: make([]SandboxTemplateChange, 0, len(TemplateNames())),
		AffectedCommands: []string{
			"/profile create <name> --template default",
		},
		AffectedFlows: []string{
			"首次内置 profile 播种（仅用户 profile 目录为空时）",
		},
		CandidateSemantics: "后续经评审的统一解析会把 agent.yaml 顶层 sandbox 与各层 tools.sandbox 作为独立约束，并按共同允许范围收敛；off 表示该层不增加限制。本预览不计算合并后的有效路径。",
		CandidateExecutionPaths: []string{
			"主 Profile",
			"--agent",
			"子会话",
			"Runtime API",
			"使用该 AgentDefinition 的 Team 成员",
		},
		UnchangedExecutionPaths: []string{
			"现有 profile 的解析与执行，包括 --agent、子 Agent、Runtime API 和 Team 成员",
		},
	}

	for _, name := range TemplateNames() {
		files, err := RenderTemplate(name, name, TemplateDefaultAgent)
		if err != nil {
			return nil, fmt.Errorf("render profile template %q: %w", name, err)
		}
		agentFile := files["agents/default/agent.yaml"]
		declarations, err := readSandboxYAML(agentFile)
		if err != nil {
			return nil, fmt.Errorf("parse embedded template %s: %w", name, err)
		}
		after, afterSet := lookupYAMLPathWithPresence(declarations, "sandbox")
		before, beforeSet := after, afterSet
		if name == "default" {
			before, beforeSet = defaultTemplateSandboxBeforeMigration, true
		}
		preview.TemplateChanges = append(preview.TemplateChanges, SandboxTemplateChange{
			Template:      name,
			Source:        filepath.ToSlash(filepath.Join("internal", "profile", "templates", name, "agents", "default", "agent.yaml")),
			Before:        before,
			BeforeSet:     beforeSet,
			NewInstall:    after,
			NewInstallSet: afterSet,
			Changed:       beforeSet != afterSet || !reflect.DeepEqual(before, after),
		})
	}

	root = strings.TrimSpace(root)
	if root == "" {
		return preview, nil
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve profile root %q: %w", root, err)
	}
	preview.ProfileRoot = filepath.Clean(absRoot)
	declarations, err := scanProfileSandboxDeclarations(preview.ProfileRoot)
	if err != nil {
		return nil, err
	}
	preview.ExistingDeclarations = declarations
	return preview, nil
}

// FormatSandboxMigrationPreview renders a stable, human-readable report.
func FormatSandboxMigrationPreview(preview *SandboxMigrationPreview) string {
	if preview == nil {
		return "只读迁移预览不可用"
	}
	lines := []string{
		"Profile sandbox 迁移预览（只读，不写入文件）",
		"解析与执行行为保持当前状态。本预览只描述 default 新建模板的变化。",
		"",
		"内置模板差异（agent.yaml 顶层 sandbox）",
	}
	for _, change := range preview.TemplateChanges {
		before := formatSandboxValue(change.Before, change.BeforeSet)
		after := formatSandboxValue(change.NewInstall, change.NewInstallSet)
		status := "保留"
		if change.Changed {
			status = "新建模板变化"
		}
		lines = append(lines, fmt.Sprintf(
			"  %s: %s → %s（%s；来源 %s）",
			change.Template, before, after, status, change.Source,
		))
	}

	if preview.ProfileRoot != "" {
		lines = append(lines, "", "现有配置声明（保持原样）", "  Profile 根目录: "+preview.ProfileRoot)
		if len(preview.ExistingDeclarations) == 0 {
			lines = append(lines, "  未发现 sandbox 声明")
		}
		for _, declaration := range preview.ExistingDeclarations {
			lines = append(lines, fmt.Sprintf(
				"  agent=%s %s=%s（来源 %s）",
				declaration.Agent, declaration.Field,
				formatSandboxValue(declaration.Value, true), declaration.Source,
			))
		}
	} else {
		lines = append(lines, "", "未指定现有 Profile 根目录，只预览内置模板。")
	}

	lines = append(lines,
		"",
		"受影响的生成入口",
	)
	for _, command := range preview.AffectedCommands {
		lines = append(lines, "  "+command)
	}
	for _, flow := range preview.AffectedFlows {
		lines = append(lines, "  "+flow)
	}
	lines = append(lines, "当前不受影响的执行入口")
	for _, executionPath := range preview.UnchangedExecutionPaths {
		lines = append(lines, "  "+executionPath)
	}
	lines = append(lines,
		"",
		"候选解析规则（未启用）",
		"  "+preview.CandidateSemantics,
		"  涉及入口: "+strings.Join(preview.CandidateExecutionPaths, "、"),
		"",
		"agent.yaml 顶层 sandbox 与 tools.sandbox 是不同字段，来源和声明值分别列出。",
		"现有文件不会自动迁移；后续解析规则调整需另行评审。",
	)
	return strings.Join(lines, "\n")
}

func scanProfileSandboxDeclarations(root string) ([]SandboxDeclaration, error) {
	profilePath := filepath.Join(root, "profile.yaml")
	profile, err := readSandboxYAMLFile(profilePath)
	if err != nil {
		return nil, fmt.Errorf("read profile for migration preview: %w", err)
	}
	var result []SandboxDeclaration
	addSandboxDeclaration(&result, "*", "tools.sandbox", profilePath, profile, "tools", "sandbox")

	agentIDs := map[string]struct{}{}
	if agents, ok := lookupYAMLPath(profile, "agents").(map[string]interface{}); ok {
		for agentID := range agents {
			agentIDs[agentID] = struct{}{}
			addSandboxDeclaration(&result, agentID, "tools.sandbox", profilePath, profile,
				"agents", agentID, "tools", "sandbox")
		}
	}
	agentsRoot := filepath.Join(root, "agents")
	entries, err := os.ReadDir(agentsRoot)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read agents directory %s: %w", agentsRoot, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			agentIDs[entry.Name()] = struct{}{}
		}
	}

	orderedIDs := make([]string, 0, len(agentIDs))
	for agentID := range agentIDs {
		orderedIDs = append(orderedIDs, agentID)
	}
	sort.Strings(orderedIDs)
	for _, agentID := range orderedIDs {
		agentDir := filepath.Join(agentsRoot, agentID)
		agentPath := filepath.Join(agentDir, "agent.yaml")
		if raw, readErr := readOptionalSandboxYAMLFile(agentPath); readErr != nil {
			return nil, readErr
		} else if raw != nil {
			addSandboxDeclaration(&result, agentID, "sandbox", agentPath, raw, "sandbox")
			addSandboxDeclaration(&result, agentID, "tools.sandbox", agentPath, raw, "tools", "sandbox")
		}

		workspacePath := filepath.Join(agentDir, "workspace", "workspace.yaml")
		if raw, readErr := readOptionalSandboxYAMLFile(workspacePath); readErr != nil {
			return nil, readErr
		} else if raw != nil {
			addSandboxDeclaration(&result, agentID, "tools.sandbox", workspacePath, raw, "tools", "sandbox")
		}

		toolPolicyPath := filepath.Join(agentDir, "tools", "policy.yaml")
		if raw, readErr := readOptionalSandboxYAMLFile(toolPolicyPath); readErr != nil {
			return nil, readErr
		} else if raw != nil {
			addSandboxDeclaration(&result, agentID, "tool_policy.sandbox", toolPolicyPath, raw, "sandbox")
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Agent != result[j].Agent {
			return result[i].Agent < result[j].Agent
		}
		if result[i].Source != result[j].Source {
			return result[i].Source < result[j].Source
		}
		return result[i].Field < result[j].Field
	})
	return result, nil
}

func addSandboxDeclaration(
	result *[]SandboxDeclaration,
	agentID, field, source string,
	document interface{},
	path ...string,
) {
	value, ok := lookupYAMLPathWithPresence(document, path...)
	if !ok {
		return
	}
	*result = append(*result, SandboxDeclaration{
		Agent:  agentID,
		Field:  field,
		Source: filepath.ToSlash(source) + "#" + strings.Join(path, "."),
		Value:  value,
	})
}

func readOptionalSandboxYAMLFile(path string) (map[string]interface{}, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	document, err := readSandboxYAML(raw)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return document, nil
}

func readSandboxYAMLFile(path string) (map[string]interface{}, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	document, err := readSandboxYAML(raw)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return document, nil
}

func readSandboxYAML(raw []byte) (map[string]interface{}, error) {
	document := map[string]interface{}{}
	if err := yaml.Unmarshal(raw, &document); err != nil {
		return nil, err
	}
	return document, nil
}

func lookupYAMLPath(document interface{}, path ...string) interface{} {
	value, _ := lookupYAMLPathWithPresence(document, path...)
	return value
}

func lookupYAMLPathWithPresence(document interface{}, path ...string) (interface{}, bool) {
	current := document
	for _, key := range path {
		object, ok := current.(map[string]interface{})
		if !ok {
			return nil, false
		}
		current, ok = object[key]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func formatSandboxValue(value interface{}, declared bool) string {
	if !declared {
		return "未声明"
	}
	raw, err := yaml.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return strings.TrimSpace(string(raw))
}
