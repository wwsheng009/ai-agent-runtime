package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	runtimeerrors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
	runtimeexecutor "github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolcore/mutatecore"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolkit"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolmutation"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// MultieditTool 多处编辑工具
type MultieditTool struct {
	*toolkit.BaseTool
	sandboxPolicy
}

// EditOperation 单个编辑操作
type EditOperation struct {
	OldString  string `json:"old_string"`
	NewString  string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all,omitempty"`
}

// NewMultieditTool 创建多处编辑工具
func NewMultieditTool() *MultieditTool {
	parameters := map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"file_path": map[string]interface{}{
				"type":        "string",
				"description": "要编辑的文件绝对路径。若需要修改多个文件，请拆分为多次 multiedit 调用，每次只聚焦一个文件。",
			},
			"edits": map[string]interface{}{
				"type":        "array",
				"description": "编辑操作数组，每个操作包含 old_string（要替换的文本）、new_string（替换后的文本）、replace_all（是否替换所有匹配，默认 false）。若需要处理大段内容，请拆分为多个更小的 edits 或改用多个 write/edit 调用，每次只聚焦一组局部替换，避免单次参数过大导致截断。",
				"items": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"old_string": map[string]interface{}{
							"type":        "string",
							"description": "要替换的文本（必须精确匹配，包括空格和缩进）。若片段较长，请拆分为更小的定位块，每次只聚焦一个替换目标。",
						},
						"new_string": map[string]interface{}{
							"type":        "string",
							"description": "替换后的文本。若新内容较长，请拆分为多个更小的 edits/write 调用，按块逐步替换或重建。",
						},
						"replace_all": map[string]interface{}{
							"type":        "boolean",
							"description": "是否替换所有匹配项（默认 false）",
						},
					},
					"required": []string{"old_string", "new_string"},
				},
			},
		},
		"required": []string{"file_path", "edits"},
	}

	return &MultieditTool{
		BaseTool: toolkit.NewBaseTool(
			"multiedit",
			"在单个文件中执行多次文本替换操作。按顺序应用每个编辑，后续编辑基于前面编辑的结果。若需要一次性处理很长的内容或多个独立目标，请先拆分为多个更小的 multiedit/write/edit 调用，每次只聚焦一个文件和一组局部编辑，避免单次参数过大导致截断。",
			"1.0.0",
			parameters,
			true,
		),
	}
}

func (m *MultieditTool) DefinitionMetadata() map[string]interface{} {
	return map[string]interface{}{
		runtimetypes.ToolMetadataKindKey:             runtimetypes.ToolKindEdit,
		runtimetypes.ToolMetadataReadOnlyKey:         false,
		runtimetypes.ToolMetadataMutatesFSKey:        true,
		runtimetypes.ToolMetadataRequiresNetKey:      false,
		runtimetypes.ToolMetadataSupportsParallelKey: false,
		runtimetypes.ToolMetadataRetryClassKey:       runtimetypes.ToolRetryClassNever,
		// file_path is read for matching and written on success (P1-4).
		runtimetypes.ToolMetadataPathRolesKey: map[string]interface{}{
			"file_path": runtimetypes.ToolPathRoleInOut,
		},
	}
}

// Execute 实现 Tool 接口
func (m *MultieditTool) Execute(ctx context.Context, params map[string]interface{}) (*toolkit.ToolResult, error) {
	if result, truncated := truncatedToolArgsResult(params); truncated {
		return result, nil
	}
	if _, multi := params["files"]; multi {
		if !toolmutation.BoundEditFiles(ctx) {
			return &toolkit.ToolResult{Error: fmt.Errorf("files requires an authorized edit and multiedit pair")}, nil
		}
		return m.executeFiles(ctx, params)
	}

	// 解析文件路径
	filePath, ok := params["file_path"].(string)
	if !ok || filePath == "" {
		return &toolkit.ToolResult{
			Success:    false,
			OutputKind: toolresult.KindText,
			Error:      fmt.Errorf("file_path 参数缺失或为空"),
		}, nil
	}

	items, err := toolmutation.EditOperations(params)
	if err != nil {
		return &toolkit.ToolResult{OutputKind: toolresult.KindText, Error: err}, nil
	}
	edits, segments := decodeEdits(items, "")
	if err := validateInlineFileMutationPayload("multiedit", segments...); err != nil {
		return &toolkit.ToolResult{OutputKind: toolresult.KindText, Error: err}, nil
	}
	return m.applyFile(ctx, filePath, edits)
}

// decodeEdits consumes the validated operations from toolmutation.
func decodeEdits(items []any, prefix string) ([]EditOperation, []inlineMutationSegment) {
	edits := make([]EditOperation, len(items))
	segments := make([]inlineMutationSegment, 0, len(items)*2)
	for i, raw := range items {
		op := raw.(map[string]any)
		all, _ := op["replace_all"].(bool)
		edits[i] = EditOperation{
			OldString:  op["old_string"].(string),
			NewString:  op["new_string"].(string),
			ReplaceAll: all,
		}
		segments = append(segments,
			inlineMutationSegment{Name: fmt.Sprintf("%sedits[%d].old_string", prefix, i), Value: edits[i].OldString},
			inlineMutationSegment{Name: fmt.Sprintf("%sedits[%d].new_string", prefix, i), Value: edits[i].NewString},
		)
	}
	return edits, segments
}

func (m *MultieditTool) applyFile(ctx context.Context, filePath string, edits []EditOperation) (*toolkit.ToolResult, error) {
	resolvedPath := m.resolvePathWithContext(ctx, filePath)

	if err := m.checkPath(runtimeexecutor.OpWrite, resolvedPath); err != nil {
		return &toolkit.ToolResult{
			Success:    false,
			OutputKind: toolresult.KindText,
			Error:      err,
		}, nil
	}

	// 读取文件内容
	absPath, err := filepath.Abs(resolvedPath)
	if err != nil {
		return &toolkit.ToolResult{
			Success:    false,
			OutputKind: toolresult.KindText,
			Error:      fmt.Errorf("无法解析文件路径: %w", err),
		}, nil
	}

	fileInfo, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return &toolkit.ToolResult{
				Success:    false,
				OutputKind: toolresult.KindText,
				Error:      m.buildPathNotFoundError(ctx, "读取文件失败", filePath),
			}, nil
		}
		return &toolkit.ToolResult{
			Success:    false,
			OutputKind: toolresult.KindText,
			Error:      fmt.Errorf("无法读取文件: %w", err),
		}, nil
	}
	if fileInfo.IsDir() {
		return &toolkit.ToolResult{
			Success:    false,
			OutputKind: toolresult.KindText,
			Error:      m.buildPathKindMismatchError(ctx, "路径是目录，不是文件", filePath),
		}, nil
	}
	// 与 edit 同一道门：首次读取之前拒绝 FIFO/设备等特殊文件，避免阻塞在 open。
	if reason := unsupportedFileModeReason(fileInfo.Mode()); reason != "" {
		return &toolkit.ToolResult{
			Success:    false,
			OutputKind: toolresult.KindText,
			Error:      fmt.Errorf("路径不是普通文件（%s），multiedit 已拒绝读取以免阻塞或误写", reason),
		}, nil
	}
	if ext := documentExtensionRefusal(absPath); ext != "" {
		return documentRefusalResult("multiedit", "以文本批量编辑", absPath, ext), nil
	}

	content, err := os.ReadFile(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return &toolkit.ToolResult{
				Success:    false,
				OutputKind: toolresult.KindText,
				Error:      m.buildPathNotFoundError(ctx, "读取文件失败", filePath),
			}, nil
		}
		return &toolkit.ToolResult{
			Success:    false,
			OutputKind: toolresult.KindText,
			Error:      fmt.Errorf("无法读取文件: %w", err),
		}, nil
	}

	if looksBinaryFileBytes(content) {
		return &toolkit.ToolResult{
			Success:    false,
			OutputKind: toolresult.KindText,
			Error:      fmt.Errorf("目标文件疑似二进制内容，multiedit 拒绝修改: %s", absPath),
		}, nil
	}
	staleVerdict := evaluateStaleWrite(ctx, absPath, content)
	if shouldRefuseStaleWrite(staleVerdict) {
		return staleWriteFailure(absPath, staleVerdict.CurrentSHA, staleVerdict.LastRecord, false), nil
	}

	originalContent, fileEnc := decodeFileBytes(content)
	result := originalContent
	appliedEdits := 0
	failedEdits := make([]string, 0)
	failedItems := make([]map[string]interface{}, 0)
	// Count of edit ops that succeeded at least once (not string replacement count).
	succeededOps := 0

	// 按顺序应用每个编辑操作
	for i, edit := range edits {
		matchedOld, matchedNew, ok := mutatecore.MatchEditStrings(result, edit.OldString, edit.NewString)
		if !ok {
			errText := mutatecore.BuildEditOldStringNotFoundError(result, edit.OldString)
			failedEdits = append(failedEdits, fmt.Sprintf("编辑 %d: %s", i, errText))
			ref := mutatecore.TruncateDiagnosticText(edit.OldString, 60)
			if row := toolresult.FailedItemMap(toolresult.IntPtr(i), filePath, ref, errText); row != nil {
				failedItems = append(failedItems, row)
			}
			continue
		}

		if edit.ReplaceAll {
			count := strings.Count(result, matchedOld)
			result = strings.ReplaceAll(result, matchedOld, matchedNew)
			appliedEdits += count
		} else {
			result = strings.Replace(result, matchedOld, matchedNew, 1)
			appliedEdits++
		}
		succeededOps++
	}

	// 检查是否有变化
	if result == originalContent {
		detail := "没有任何编辑被应用"
		if len(failedEdits) > 0 {
			// Keep diagnostics actionable; first failure usually has closest snippet.
			detail = fmt.Sprintf("没有任何编辑被应用。%s", failedEdits[0])
			if len(failedEdits) > 1 {
				detail += fmt.Sprintf("（另有 %d 处失败）", len(failedEdits)-1)
			}
		}
		meta := map[string]interface{}{
			"file_path":       absPath,
			"requested_count": len(edits),
			"failed_count":    len(failedEdits),
			"succeeded_count": 0,
			"partial_failure": false,
			"edits_applied":   0,
			"edits_failed":    len(failedEdits),
		}
		if len(failedItems) > 0 {
			meta[toolresult.MetadataFailedItemsKey] = failedItems
		}
		// Total miss of old_string is the same recovery class as edit/apply_patch
		// stale context: re-view and rebuild, never blind-retry the same payload.
		if len(failedEdits) > 0 {
			meta["failure_class"] = "stale_context"
			if closest, startLine := mutatecore.FindClosestEditSnippetWithLine(
				mutatecore.NormalizeLineEndings(originalContent),
				mutatecore.NormalizeLineEndings(edits[0].OldString),
			); closest != "" && startLine > 0 {
				meta["suggested_view_offset"] = startLine - 1
				meta["suggested_view_limit"] = 40
				meta["current_snippet"] = closest
				meta["current_snippet_start_line"] = startLine
			}
			return toolResultFailureWithCode(
				fmt.Errorf("%s", detail),
				string(runtimeerrors.ErrToolStaleContext),
				mutatecore.StaleEditContextNextAction(),
				meta,
			), nil
		}
		return toolResultFailureWithCode(fmt.Errorf("%s", detail), "", "", meta), nil
	}

	// 写回文件：按原编码回写并原子替换。
	encodedResult := encodeFileText(result, fileEnc)
	if err := writeFileAtomicLocal(absPath, encodedResult, writeFileModeDefault); err != nil {
		return &toolkit.ToolResult{
			Success:    false,
			OutputKind: toolresult.KindText,
			Error:      fmt.Errorf("无法写入文件: %w", err),
		}, nil
	}
	toolmutation.RecordFileEdit(ctx, absPath, content)
	recordFileWrite(ctx, absPath, encodedResult, "multiedit")
	// Phase 5 变更源 1（edit hook）：落盘成功后同步标记（非阻塞入队）。
	notifyFileChanges(ctx, absPath)

	// 计算统计信息
	linesBefore := len(strings.Split(originalContent, "\n"))
	linesAfter := len(strings.Split(result, "\n"))

	// 构建结果消息
	message := fmt.Sprintf("成功应用 %d 处编辑", appliedEdits)
	if len(failedEdits) > 0 {
		message += fmt.Sprintf("，%d 处失败: %s", len(failedEdits), strings.Join(failedEdits, "; "))
	}

	meta := map[string]interface{}{
		"file_path":       absPath,
		"edits_applied":   appliedEdits,
		"edits_failed":    len(failedEdits),
		"requested_count": len(edits),
		"failed_count":    len(failedEdits),
		"succeeded_count": succeededOps,
		"partial_failure": len(failedEdits) > 0 && succeededOps > 0,
		"lines_before":    linesBefore,
		"lines_after":     linesAfter,
		"size_before":     len(originalContent),
		"size_after":      len(result),
		"size_difference": len(result) - len(originalContent),
		"patch":           mutatecore.UnifiedDiff(absPath, originalContent, result),
		"mutated_paths":   []string{absPath},
		"encoding":        fileEnc.String(),
	}
	if len(failedItems) > 0 {
		meta[toolresult.MetadataFailedItemsKey] = failedItems
	}
	for key, value := range staleWriteMetadata(staleVerdict) {
		meta[key] = value
	}

	return &toolkit.ToolResult{
		Success:    true,
		OutputKind: toolresult.KindText,
		Content:    message,
		Metadata:   meta,
	}, nil
}
