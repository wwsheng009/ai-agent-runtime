package runtimeserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/api/runtimeapi"
	"github.com/wwsheng009/ai-agent-runtime/internal/privacy"
	"gopkg.in/yaml.v3"
)

var configDocumentEnvPattern = regexp.MustCompile(`\$\{([^}:]+)(:-([^}]*))?\}`)

type LocalConfigDocumentService struct {
	baseConfigPath string
	snapshotPath   string
	hotReloader    ConfigDocumentHotReloader
}

func NewLocalConfigDocumentService(configPath string) *LocalConfigDocumentService {
	info := ResolveAgentConfigSnapshotInfo(configPath)
	if strings.TrimSpace(info.BasePath) == "" && strings.TrimSpace(info.SnapshotPath) == "" {
		return nil
	}
	return &LocalConfigDocumentService{
		baseConfigPath: info.BasePath,
		snapshotPath:   info.SnapshotPath,
	}
}

func (s *LocalConfigDocumentService) SetHotReloader(hotReloader ConfigDocumentHotReloader) {
	if s == nil {
		return
	}
	s.hotReloader = hotReloader
}

func (s *LocalConfigDocumentService) LoadDocument() (*runtimeapi.ConfigDocument, error) {
	documentPath := s.documentPath()
	if s == nil || strings.TrimSpace(documentPath) == "" {
		return nil, fmt.Errorf("config path is required")
	}

	format := detectConfigDocumentFormat(documentPath)
	effectiveDocument, err := s.loadEffectiveDocument(format)
	if err != nil {
		return nil, err
	}

	raw := effectiveDocument.Raw
	parsed := effectiveDocument.Parsed
	warnings := append(
		buildConfigDocumentWarnings(nil, nil, nil),
		s.snapshotWarning(effectiveDocument.SourcePath, effectiveDocument.SnapshotRecovered)...,
	)
	if effectiveDocument.Layered != nil && configDocumentHasProviderFragment(effectiveDocument.Layered.Layers) {
		warnings = append(warnings,
			"provider 配置来自独立的 providers.yaml；保存时 provider 相关键会写回该文件，通用配置仍写回 config.yaml。")
	}
	warnings = append(warnings,
		"结构化保存会重新序列化整个文档，注释和手工排版可能会丢失；原始 YAML 模式更适合保留注释。",
	)

	doc := &runtimeapi.ConfigDocument{
		PrivacyDefaults:        new(privacy.Defaults()),
		Path:                   resolveAbsolutePath(documentPath),
		Format:                 format,
		Raw:                    string(raw),
		Parsed:                 parsed,
		Sections:               summarizeConfigSections(parsed),
		SizeBytes:              len(raw),
		RestartRequired:        false,
		SupportsStructuredSave: true,
		Warnings:               warnings,
	}

	if info, statErr := os.Stat(effectiveDocument.SourcePath); statErr == nil {
		doc.UpdatedAt = info.ModTime().UTC().Format("2006-01-02T15:04:05Z07:00")
	}
	if effectiveDocument.Layered != nil {
		doc.Layers = configDocumentLayers(effectiveDocument.Layered)
		doc.Origins = effectiveDocument.Layered.Origins
	}

	return doc, nil
}

func (s *LocalConfigDocumentService) PreviewDocument(
	req runtimeapi.ConfigDocumentSaveRequest,
) (*runtimeapi.ConfigDocument, error) {
	documentPath := s.documentPath()
	if s == nil || strings.TrimSpace(documentPath) == "" {
		return nil, fmt.Errorf("config path is required")
	}

	format := detectConfigDocumentFormat(documentPath)
	currentDocument, err := s.loadEffectiveDocument(format)
	if err != nil {
		return nil, err
	}

	content, mergedSparseStructured, err := s.resolveDocumentBytesWithCurrent(
		req,
		format,
		currentDocument.Parsed,
	)
	if err != nil {
		return nil, err
	}
	if err := validateConfigDocument(content, format); err != nil {
		return nil, err
	}

	parsed, err := parseConfigDocumentValue(content, format)
	if err != nil {
		return nil, err
	}

	currentParsed := currentDocument.Parsed
	impact := analyzeConfigDocumentRuntimeImpact(currentParsed, parsed)
	attachConfigDocumentPathLayers(impact, currentDocument.Layered)

	warnings := append([]string{
		"这是预览结果，尚未写入磁盘。",
	}, buildConfigDocumentWarnings(impact, nil, nil)...)
	if mergedSparseStructured {
		warnings = append(warnings,
			"检测到本次 structured 草稿只包含局部节点，预览结果已自动按当前有效配置补齐其余未提交部分。",
		)
	}
	warnings = append(warnings,
		s.snapshotWarning(
			currentDocument.SourcePath,
			currentDocument.SnapshotRecovered,
		)...,
	)
	warnings = append(warnings,
		"结构化保存会重新序列化整个文档，注释和手工排版可能会丢失；原始 YAML 模式更适合保留注释。",
	)

	preview := &runtimeapi.ConfigDocument{
		PrivacyDefaults:        new(privacy.Defaults()),
		Path:                   resolveAbsolutePath(documentPath),
		Format:                 format,
		Raw:                    string(content),
		Parsed:                 parsed,
		Sections:               summarizeConfigSections(parsed),
		SizeBytes:              len(content),
		RestartRequired:        impact != nil && len(impact.RestartRequiredPaths) > 0,
		SupportsStructuredSave: true,
		RuntimeImpact:          impact,
		Warnings:               warnings,
	}
	if currentDocument.Layered != nil {
		preview.Layers = configDocumentLayers(currentDocument.Layered)
		preview.Origins = currentDocument.Layered.Origins
	}
	return preview, nil
}

func (s *LocalConfigDocumentService) SaveDocument(req runtimeapi.ConfigDocumentSaveRequest) (*runtimeapi.ConfigDocument, error) {
	documentPath := s.documentPath()
	if s == nil || strings.TrimSpace(documentPath) == "" {
		return nil, fmt.Errorf("config path is required")
	}

	format := detectConfigDocumentFormat(documentPath)

	// 非分层保存是「读当前文档 → 合并本次提交 → 写回同一文件」的读-改-写，必须与包外其它
	// 配置写者（aicli 的 chat/theme/provider/routing 等）共用同一把写锁。分层保存的落盘由
	// ApplyMergedDocumentChanges 按层文件各自取同一把锁，因此那里会先释放本文档锁，
	// 避免对同一文件二次取锁自锁。
	unlockDocument := agentconfig.LockConfigFileWrite(documentPath)
	documentLockHeld := true
	releaseDocumentLock := func() {
		if documentLockHeld {
			documentLockHeld = false
			unlockDocument()
		}
	}
	defer releaseDocumentLock()

	currentDocument, err := s.loadEffectiveDocument(format)
	if err != nil {
		return nil, err
	}
	currentParsed := currentDocument.Parsed

	content, mergedSparseStructured, err := s.resolveDocumentBytesWithCurrent(
		req,
		format,
		currentDocument.Parsed,
	)
	if err != nil {
		return nil, err
	}

	if err := validateConfigDocument(content, format); err != nil {
		return nil, err
	}
	nextParsed, err := parseConfigDocumentValue(content, format)
	if err != nil {
		return nil, err
	}
	nextCfg, err := decodeConfigDocumentAgentConfig(content, format)
	if err != nil {
		return nil, err
	}
	impact := analyzeConfigDocumentRuntimeImpact(currentParsed, nextParsed)
	attachConfigDocumentPathLayers(impact, currentDocument.Layered)
	if layered := currentDocument.Layered; layered != nil {
		// Layered mode: send every changed key back to the layer that owns it.
		// Writing the merged result to one file would pin lower-layer values
		// into the highest layer and flatten the stack (design §7 R-1).
		// New keys fall back to the highest present layer, never to the snapshot.
		//
		// 先释放本文档锁：ApplyMergedDocumentChanges 会对每个层文件取同一把锁，
		// 目标层可能就是 documentPath 本身，持锁进入即自锁。
		releaseDocumentLock()
		fallback := strings.TrimSpace(layered.SourcePath)
		if fallback == "" {
			fallback = documentPath
		}
		if _, err := agentconfig.ApplyMergedDocumentChanges(layered, nextParsed, fallback); err != nil {
			return nil, err
		}
	} else {
		writeErr := writeFilePreserveMode(documentPath, content)
		releaseDocumentLock()
		if writeErr != nil {
			return nil, writeErr
		}
	}
	if documentLockHeld {
		// 兜底：分支若被后续修改绕过释放（新增分层判断等），到此处也必须归还锁。
		releaseDocumentLock()
	}

	doc, err := s.LoadDocument()
	if err != nil {
		return nil, err
	}
	doc.RuntimeImpact = impact
	doc.RestartRequired = impact != nil && len(impact.RestartRequiredPaths) > 0

	applyWarnings := make([]string, 0, 1)
	hotReloadPaths := []string(nil)
	if impact != nil {
		hotReloadPaths = impact.HotReloadPaths
	}
	if s.hotReloader != nil {
		hotReloadResult := s.hotReloader.Apply(nextCfg, hotReloadPaths)
		if impact != nil {
			impact.AppliedPaths = hotReloadResult.AppliedPaths
		}
		applyWarnings = append(applyWarnings, hotReloadResult.Warnings...)
	} else if impact != nil && len(impact.HotReloadPaths) > 0 {
		applyWarnings = append(applyWarnings,
			"当前服务未接入热重载执行器，可热重载变更尚未自动应用到运行中进程。")
	}
	var appliedPaths []string
	if impact != nil {
		appliedPaths = impact.AppliedPaths
	}
	doc.Warnings = buildConfigDocumentWarnings(impact, appliedPaths, applyWarnings)
	if mergedSparseStructured {
		doc.Warnings = append(doc.Warnings,
			"检测到本次 structured 保存只包含局部节点，已自动与当前有效配置合并后写入，避免覆盖整份运行时配置。",
		)
	}
	doc.Warnings = append(doc.Warnings,
		s.snapshotWarning(
			currentDocument.SourcePath,
			currentDocument.SnapshotRecovered,
		)...,
	)
	if currentDocument.Layered != nil {
		doc.Warnings = append(doc.Warnings,
			"分层配置已启用：本次保存按层分摊写回，每个改动键写入它来源的配置文件，未改动的文件不受影响。")
		if configDocumentHasProviderFragment(currentDocument.Layered.Layers) {
			doc.Warnings = append(doc.Warnings,
				"provider 配置已拆分到 providers.yaml：provider 键写回该文件，非 provider 键写回主配置。")
		}
	}
	if !strings.EqualFold(strings.TrimSpace(req.Mode), "raw") {
		doc.Warnings = append(doc.Warnings,
			"结构化保存会重新序列化整个文档，注释和手工排版可能会丢失；原始 YAML 模式更适合保留注释。",
		)
	}
	return doc, nil
}

func (s *LocalConfigDocumentService) documentPath() string {
	if s == nil {
		return ""
	}
	if strings.TrimSpace(s.snapshotPath) != "" {
		return strings.TrimSpace(s.snapshotPath)
	}
	return strings.TrimSpace(s.baseConfigPath)
}

func (s *LocalConfigDocumentService) currentSourcePath() string {
	if s == nil {
		return ""
	}
	if strings.TrimSpace(s.snapshotPath) != "" && fileExists(s.snapshotPath) {
		return strings.TrimSpace(s.snapshotPath)
	}
	return strings.TrimSpace(s.baseConfigPath)
}

func (s *LocalConfigDocumentService) loadEffectiveDocument(
	format string,
) (*effectiveConfigDocument, error) {
	if s == nil {
		return nil, fmt.Errorf("config path is required")
	}
	// Layered mode: serve the same merged document the CLI computes. Single
	// layer setups keep the byte-identical single-file path below.
	if agentconfig.MergeModeFromEnv() == agentconfig.MergeModeOn &&
		!agentconfig.IsExplicitConfigPath(s.baseConfigPath) {
		merged, err := agentconfig.LoadMergedConfigDocument()
		if err != nil {
			return nil, err
		}
		if merged.MultiLayer() {
			parsed, parseErr := parseConfigDocumentValue(merged.MergedYAML, format)
			if parseErr != nil {
				return nil, parseErr
			}
			return &effectiveConfigDocument{
				Raw:        merged.MergedYAML,
				Parsed:     parsed,
				SourcePath: merged.SourcePath,
				Layered:    merged,
			}, nil
		}
	}
	return loadEffectiveConfigDocument(s.baseConfigPath, s.snapshotPath, format)
}

// configDocumentLayers converts the layered stack into the API shape.
func configDocumentLayers(merged *agentconfig.MergedConfigDocument) []runtimeapi.ConfigDocumentLayer {
	if merged == nil {
		return nil
	}
	layers := make([]runtimeapi.ConfigDocumentLayer, 0, len(merged.Layers))
	for _, layer := range merged.Layers {
		layers = append(layers, runtimeapi.ConfigDocumentLayer{
			Kind:     string(layer.Kind),
			Path:     resolveAbsolutePath(layer.Path),
			Present:  layer.Present,
			ReadOnly: layer.ReadOnly,
			Fragment: layer.Fragment,
			Section:  layer.Section,
		})
	}
	return layers
}

func configDocumentHasProviderFragment(layers []agentconfig.ConfigLayer) bool {
	for _, layer := range layers {
		if layer.Present && layer.Fragment && layer.Section == "providers" {
			return true
		}
	}
	return false
}

// attachConfigDocumentPathLayers attributes every changed path to the layer its
// write will land in, so the runtime impact can name the file an edit touches
// (design §9 H4). No-op when layering is off or nothing changed.
func attachConfigDocumentPathLayers(
	impact *runtimeapi.ConfigDocumentRuntimeImpact,
	merged *agentconfig.MergedConfigDocument,
) {
	if impact == nil || merged == nil || len(impact.ChangedPaths) == 0 {
		return
	}
	layers := make(map[string]string, len(impact.ChangedPaths))
	for _, path := range impact.ChangedPaths {
		if kind := merged.WriteLayerKindFor(path); kind != "" {
			layers[path] = kind
		}
	}
	if len(layers) > 0 {
		impact.PathLayers = layers
	}
}

func (s *LocalConfigDocumentService) snapshotWarning(sourcePath string, recovered bool) []string {
	if s == nil || strings.TrimSpace(s.snapshotPath) == "" {
		return nil
	}

	warnings := []string{
		fmt.Sprintf("运行时配置页面读写的是快照文件，启动配置仅作为初始种子: %s",
			resolveAbsolutePath(s.snapshotPath)),
	}
	if !sameConfigPath(sourcePath, s.snapshotPath) {
		warnings = append(warnings,
			fmt.Sprintf("当前尚未生成运行时快照，展示内容来自启动配置；首次保存后将写入快照文件。源文件: %s",
				resolveAbsolutePath(sourcePath)),
		)
	}
	if recovered {
		warnings = append(warnings,
			fmt.Sprintf("检测到运行时快照只包含局部节点，当前展示的是启动配置与快照自动合成后的有效配置；下次保存会修复快照文件。快照: %s",
				resolveAbsolutePath(s.snapshotPath)),
		)
	}
	return warnings
}

func (s *LocalConfigDocumentService) resolveDocumentBytes(
	req runtimeapi.ConfigDocumentSaveRequest,
	format string,
) ([]byte, error) {
	if req.Raw != nil {
		return normalizeDocumentBytes([]byte(*req.Raw), format), nil
	}
	if req.Parsed != nil {
		content, err := marshalConfigDocumentValue(req.Parsed, format)
		if err != nil {
			return nil, err
		}
		return normalizeDocumentBytes(content, format), nil
	}
	return nil, fmt.Errorf("raw or parsed config content is required")
}

func (s *LocalConfigDocumentService) resolveDocumentBytesWithCurrent(
	req runtimeapi.ConfigDocumentSaveRequest,
	format string,
	currentParsed interface{},
) ([]byte, bool, error) {
	if req.Raw != nil {
		content, err := s.resolveDocumentBytes(req, format)
		return content, false, err
	}
	if req.Parsed == nil {
		return nil, false, fmt.Errorf("raw or parsed config content is required")
	}

	normalizedParsed := normalizeConfigDocumentValue(req.Parsed)
	// The workspace editor submits the complete structured document. In that
	// request shape, omitting a previously declared optional field is an
	// intentional clear (for example, selecting Codex WebSocket "undeclared"),
	// not evidence that the snapshot is sparse. Keep sparse recovery for older
	// callers that explicitly send only a partial structured subtree.
	mergedSparseStructured := !isAuthoritativeStructuredSave(req) &&
		shouldRecoverSparseSnapshot(currentParsed, normalizedParsed)
	if mergedSparseStructured {
		normalizedParsed = mergeConfigDocumentValues(currentParsed, normalizedParsed)
	}
	prepareCompactSessionSave(currentParsed, normalizedParsed, isAuthoritativeStructuredSave(req))

	content, err := marshalConfigDocumentValue(normalizedParsed, format)
	if err != nil {
		return nil, false, err
	}
	return normalizeDocumentBytes(content, format), mergedSparseStructured, nil
}

func isAuthoritativeStructuredSave(req runtimeapi.ConfigDocumentSaveRequest) bool {
	return strings.EqualFold(strings.TrimSpace(req.ChangedBy), "workspace_frontend")
}

func detectConfigDocumentFormat(path string) string {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(path))) {
	case ".json":
		return "json"
	default:
		return "yaml"
	}
}

func parseConfigDocumentValue(raw []byte, format string) (interface{}, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]interface{}{}, nil
	}

	var decoded interface{}
	switch format {
	case "json":
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return nil, fmt.Errorf("parse config json: %w", err)
		}
	default:
		if err := yaml.Unmarshal(raw, &decoded); err != nil {
			return nil, fmt.Errorf("parse config yaml: %w", err)
		}
	}

	normalized := normalizeConfigDocumentValue(decoded)
	if normalized == nil {
		return map[string]interface{}{}, nil
	}
	return normalized, nil
}

func marshalConfigDocumentValue(value interface{}, format string) ([]byte, error) {
	normalized := normalizeConfigDocumentValue(value)
	switch format {
	case "json":
		output, err := json.MarshalIndent(normalized, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("encode config json: %w", err)
		}
		return output, nil
	default:
		output, err := yaml.Marshal(normalized)
		if err != nil {
			return nil, fmt.Errorf("encode config yaml: %w", err)
		}
		return output, nil
	}
}

func normalizeDocumentBytes(content []byte, format string) []byte {
	content = bytes.TrimSpace(content)
	if len(content) == 0 {
		return []byte{}
	}
	if format == "json" {
		return append(content, '\n')
	}
	return append(content, '\n')
}

func validateConfigDocument(content []byte, format string) error {
	if _, err := parseConfigDocumentValue(content, format); err != nil {
		return err
	}
	if _, err := decodeConfigDocumentAgentConfig(content, format); err != nil {
		return err
	}
	return nil
}

func decodeConfigDocumentAgentConfig(content []byte, format string) (*agentconfig.Config, error) {
	expanded := []byte(expandConfigDocumentEnvVars(string(content)))
	cfg := &agentconfig.Config{}
	switch format {
	case "json":
		if err := json.Unmarshal(expanded, cfg); err != nil {
			return nil, fmt.Errorf("validate runtime config json: %w", err)
		}
	default:
		if err := yaml.Unmarshal(expanded, cfg); err != nil {
			return nil, fmt.Errorf("validate runtime config yaml: %w", err)
		}
	}
	if err := agentconfig.ValidateConfig(cfg); err != nil {
		return nil, fmt.Errorf("validate runtime config: %w", err)
	}
	return cfg, nil
}

func expandConfigDocumentEnvVars(content string) string {
	return configDocumentEnvPattern.ReplaceAllStringFunc(content, func(match string) string {
		parts := configDocumentEnvPattern.FindStringSubmatch(match)
		if len(parts) < 2 {
			return match
		}
		if value := os.Getenv(parts[1]); value != "" {
			return value
		}
		if len(parts) >= 4 && parts[3] != "" {
			return parts[3]
		}
		return match
	})
}

func normalizeConfigDocumentValue(value interface{}) interface{} {
	switch typed := value.(type) {
	case nil:
		return nil
	case map[string]interface{}:
		normalized := make(map[string]interface{}, len(typed))
		for key, child := range typed {
			normalized[key] = normalizeConfigDocumentValue(child)
		}
		return normalized
	case map[interface{}]interface{}:
		normalized := make(map[string]interface{}, len(typed))
		for key, child := range typed {
			normalized[fmt.Sprint(key)] = normalizeConfigDocumentValue(child)
		}
		return normalized
	case []interface{}:
		normalized := make([]interface{}, 0, len(typed))
		for _, child := range typed {
			normalized = append(normalized, normalizeConfigDocumentValue(child))
		}
		return normalized
	default:
		return typed
	}
}

func summarizeConfigSections(value interface{}) []runtimeapi.ConfigDocumentSection {
	root, ok := value.(map[string]interface{})
	if !ok || len(root) == 0 {
		return nil
	}

	keys := make([]string, 0, len(root))
	for key := range root {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	sections := make([]runtimeapi.ConfigDocumentSection, 0, len(keys))
	for _, key := range keys {
		child := root[key]
		section := runtimeapi.ConfigDocumentSection{
			Key:  key,
			Kind: configDocumentValueKind(child),
		}
		switch typed := child.(type) {
		case map[string]interface{}:
			section.ItemCount = len(typed)
		case []interface{}:
			section.ItemCount = len(typed)
		}
		sections = append(sections, section)
	}
	return sections
}

func configDocumentValueKind(value interface{}) string {
	switch value.(type) {
	case map[string]interface{}:
		return "object"
	case []interface{}:
		return "array"
	case string:
		return "string"
	case bool:
		return "boolean"
	case int, int8, int16, int32, int64, float32, float64, uint, uint8, uint16, uint32, uint64:
		return "number"
	case nil:
		return "null"
	default:
		return "unknown"
	}
}

func resolveAbsolutePath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if absolutePath, err := filepath.Abs(path); err == nil {
		return absolutePath
	}
	return path
}

func sameConfigPath(left, right string) bool {
	left = resolveAbsolutePath(left)
	right = resolveAbsolutePath(right)
	return left != "" && right != "" && strings.EqualFold(left, right)
}

var _ runtimeapi.ConfigDocumentService = (*LocalConfigDocumentService)(nil)
