package agentconfig

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
	"gopkg.in/yaml.v3"
)

// AICLIChatPreferenceUpdate describes a partial update to the persisted chat defaults.
type AICLIChatPreferenceUpdate struct {
	DefaultProfile  *string // nil leaves the workspace selection alone; empty clears it.
	DefaultProvider *string
	DefaultModel    *string
	ReasoningEffort *string
	// Stream 使用指针指针以便在“不修改”、“显式 true”、“显式 false”三种语义之间区分。
	// 外层指针为 nil 表示不修改；非 nil 时内层指针的值会被写入配置（包括 false）。
	Stream **bool
	// FastMode 与 Stream 相同的三态语义；仅对 Codex 协议的 Fast service tier 偏好生效。
	FastMode **bool
	// Routing 三态语义（方案 §3.3）：nil=不修改；非 nil 时写入/替换
	// aicli.chat.routing 子树（内层 nil 表示清除该节）。仅在工作区偏好文件
	// （chat-prefs.yaml）中有意义，全局配置不参与解析。
	Routing *AICLIWorkspaceRoutingPreferences
}

// UpdateAICLIChatPreferences updates the aicli.chat section inside a config file
// without rewriting unrelated top-level sections.
//
// 整份「读-改-写」在 config_file_write.go 的写事务内完成：与 routing / theme /
// provider 等写者共用同一把配置文件写锁（§3.4 M11 / §12 R4）。
func UpdateAICLIChatPreferences(configPath string, update AICLIChatPreferenceUpdate) (*AICLIChatConfig, error) {
	configPath = strings.TrimSpace(configPath)
	if configPath == "" {
		return nil, fmt.Errorf("config path is required")
	}
	// Layered configs: aicli.chat edits go back to the layer that owns the
	// section instead of always landing in the highest layer (design §7).
	configPath = routeConfigWritePath(configPath, chatUpdateWriteKeys(update)...)

	var current *AICLIChatConfig
	err := updateConfigFileDocument(configPath, configDocumentWriteOptions{createStarterWhenMissing: true}, func(_ *yaml.Node, root *yaml.Node) error {
		loaded, err := currentAICLIChatConfig(root)
		if err != nil {
			return err
		}
		applyAICLIChatPreferenceUpdate(loaded, update)

		sectionNode, err := marshalYAMLNode(loaded)
		if err != nil {
			return err
		}
		aicliNode := mappingValue(root, "aicli")
		if aicliNode == nil || aicliNode.Kind != yaml.MappingNode {
			aicliNode = &yaml.Node{Kind: yaml.MappingNode}
			upsertYAMLMappingValue(root, "aicli", aicliNode)
		}
		upsertYAMLMappingValue(aicliNode, "chat", sectionNode)
		current = loaded
		return nil
	})
	if err != nil {
		return nil, err
	}
	return current, nil
}

func applyAICLIChatPreferenceUpdate(current *AICLIChatConfig, update AICLIChatPreferenceUpdate) {
	if current == nil {
		return
	}
	if update.DefaultProfile != nil {
		current.DefaultProfile = strings.TrimSpace(*update.DefaultProfile)
	}
	if update.DefaultProvider != nil {
		current.DefaultProvider = strings.TrimSpace(*update.DefaultProvider)
	}
	if update.DefaultModel != nil {
		current.DefaultModel = strings.TrimSpace(*update.DefaultModel)
	}
	if update.ReasoningEffort != nil {
		current.ReasoningEffort = runtimetypes.NormalizeReasoningEffort(*update.ReasoningEffort)
	}
	if update.Stream != nil {
		if *update.Stream == nil {
			current.Stream = nil
		} else {
			value := **update.Stream
			current.Stream = &value
		}
	}
	if update.FastMode != nil {
		if *update.FastMode == nil {
			current.FastMode = nil
		} else {
			value := **update.FastMode
			current.FastMode = &value
		}
	}
	if update.Routing != nil {
		current.Routing = update.Routing
	}
}

func currentAICLIChatConfig(root *yaml.Node) (*AICLIChatConfig, error) {
	current := &AICLIChatConfig{}
	if root == nil {
		return current, nil
	}
	aicliNode := mappingValue(root, "aicli")
	if aicliNode == nil {
		return current, nil
	}
	chatNode := mappingValue(aicliNode, "chat")
	if chatNode == nil {
		return current, nil
	}
	if err := decodeYAMLNode(chatNode, current); err != nil {
		return nil, fmt.Errorf("decode aicli.chat section: %w", err)
	}
	return current, nil
}

func parseYAMLDocument(raw []byte) (*yaml.Node, error) {
	var document yaml.Node
	if len(bytes.TrimSpace(raw)) == 0 {
		document = yaml.Node{
			Kind: yaml.DocumentNode,
			Content: []*yaml.Node{{
				Kind: yaml.MappingNode,
			}},
		}
		return &document, nil
	}
	if err := yaml.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("parse config yaml: %w", err)
	}
	return &document, nil
}

func ensureYAMLRootMapping(document *yaml.Node) (*yaml.Node, error) {
	if document == nil {
		return nil, fmt.Errorf("config root document is nil")
	}
	if document.Kind == 0 {
		document.Kind = yaml.DocumentNode
	}
	if document.Kind != yaml.DocumentNode {
		return nil, fmt.Errorf("config root must be a yaml document")
	}
	if len(document.Content) == 0 {
		document.Content = []*yaml.Node{{Kind: yaml.MappingNode}}
	}
	root := document.Content[0]
	if root.Kind == 0 {
		root.Kind = yaml.MappingNode
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("config root must be a mapping")
	}
	return root, nil
}

func currentMappingValue(root *yaml.Node, key string) *yaml.Node {
	if root == nil || root.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Kind == yaml.ScalarNode && root.Content[i].Value == key {
			return root.Content[i+1]
		}
	}
	return nil
}

func mappingValue(root *yaml.Node, key string) *yaml.Node {
	return currentMappingValue(root, key)
}

func upsertYAMLMappingValue(root *yaml.Node, key string, value *yaml.Node) {
	if root == nil || key == "" || value == nil {
		return
	}
	if root.Kind == 0 {
		root.Kind = yaml.MappingNode
	}
	if root.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Kind == yaml.ScalarNode && root.Content[i].Value == key {
			root.Content[i+1] = value
			return
		}
	}
	root.Content = append(root.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		value,
	)
}

func marshalYAMLNode(value interface{}) (*yaml.Node, error) {
	raw, err := yaml.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("marshal yaml node: %w", err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("decode yaml node: %w", err)
	}
	if len(document.Content) == 0 {
		return &yaml.Node{Kind: yaml.MappingNode}, nil
	}
	return document.Content[0], nil
}

func decodeYAMLNode(node *yaml.Node, target interface{}) error {
	if node == nil {
		return nil
	}
	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	if err := encoder.Encode(node); err != nil {
		_ = encoder.Close()
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	return yaml.Unmarshal(buf.Bytes(), target)
}

func writeFileAtomic(path string, data []byte) error {
	return writeFileAtomicWithMode(path, data, 0)
}

// writeFileAtomicWithMode writes data through a same-directory temp file and
// renames it into place. mode=0 preserves the existing mode (or 0644 for a new
// file); an explicit mode (for example 0600 for providers.yaml) always wins.
func writeFileAtomicWithMode(path string, data []byte, mode os.FileMode) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("config path is required")
	}

	if mode == 0 {
		mode = os.FileMode(0o644)
		if info, err := os.Stat(path); err == nil {
			mode = info.Mode()
		}
	}

	dir := filepath.Dir(path)
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create config directory: %w", err)
		}
	}

	temp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config file: %w", err)
	}
	tempPath := temp.Name()
	defer func() {
		_ = temp.Close()
		_ = os.Remove(tempPath)
	}()

	if err := temp.Chmod(mode); err != nil {
		return fmt.Errorf("prepare temp config file mode: %w", err)
	}
	if _, err := temp.Write(data); err != nil {
		return fmt.Errorf("write temp config file: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close temp config file: %w", err)
	}

	if err := os.Rename(tempPath, path); err != nil {
		_ = os.Remove(path)
		if retryErr := os.Rename(tempPath, path); retryErr != nil {
			return fmt.Errorf("replace config file: %w (retry after remove: %v)", err, retryErr)
		}
	}
	return nil
}
