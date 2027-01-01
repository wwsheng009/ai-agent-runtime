package tools

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolkit"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolmutation"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
)

type fileEdits struct {
	path  string
	edits []EditOperation
}

// Reject invalid arguments, duplicate targets, oversized payloads and sandbox
// denials before writing anything. Content failures remain per-file results.
func (m *MultieditTool) prepareFiles(ctx context.Context, params map[string]any) ([]fileEdits, error) {
	files, err := toolmutation.EditFiles(params)
	if err != nil {
		return nil, err
	}
	batch := make([]fileEdits, len(files))
	seen := make(map[string]int, len(files))
	var segments []inlineMutationSegment
	for i, raw := range files {
		file := raw.(map[string]any)
		path := file["file_path"].(string)
		resolved := m.resolvePathWithContext(ctx, path)
		if err := m.checkPath(executor.OpWrite, resolved); err != nil {
			return nil, fmt.Errorf("files[%d]: %w", i, err)
		}
		key, err := filepath.Abs(resolved)
		if err != nil {
			return nil, fmt.Errorf("files[%d]: %w", i, err)
		}
		if real, err := filepath.EvalSymlinks(key); err == nil {
			key = real
		}
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if prev, ok := seen[key]; ok {
			return nil, fmt.Errorf("files[%d] duplicates files[%d]; combine their edits", i, prev)
		}
		seen[key] = i
		ops, fields := decodeEdits(file["edits"].([]any), fmt.Sprintf("files[%d].", i))
		segments = append(segments, fields...)
		batch[i] = fileEdits{path, ops}
	}
	return batch, validateInlineFileMutationPayload("edit", segments...)
}

func (m *MultieditTool) executeFiles(ctx context.Context, params map[string]any) (*toolkit.ToolResult, error) {
	batch, err := m.prepareFiles(ctx, params)
	if err != nil {
		return &toolkit.ToolResult{OutputKind: toolresult.KindText, Error: err}, nil
	}
	var results []map[string]any
	var failures []map[string]any
	var paths, patches, messages []string
	var requested, succeeded, applied int
	for i, file := range batch {
		requested += len(file.edits)
		res := &toolkit.ToolResult{Error: ctx.Err()}
		if res.Error == nil {
			res, err = m.applyFile(ctx, file.path, file.edits)
			if err != nil {
				res = &toolkit.ToolResult{Error: err}
			}
		}
		row := map[string]any{"index": i, "file_path": file.path, "success": res.Success}
		maps.Copy(row, res.Metadata)
		delete(row, "patch")
		msg := res.Content
		if res.Success {
			paths = append(paths, toolresult.MutatedPaths(res.Metadata)...)
			if patch, _ := res.Metadata["patch"].(string); patch != "" {
				patches = append(patches, patch)
			}
			succeeded += row["succeeded_count"].(int)
			applied += row["edits_applied"].(int)
		} else {
			msg = fmt.Sprint(res.Error)
			row["error"] = msg
			// No write means no successful operations, even if replacements
			// matched but cancelled each other out. Early I/O errors have no
			// counts at all. Keep both cases consistent with the batch totals.
			row["requested_count"] = len(file.edits)
			row["succeeded_count"] = 0
			row["failed_count"] = len(file.edits)
			row["edits_applied"] = 0
			row["edits_failed"] = len(file.edits)
			row["partial_failure"] = false
		}
		results = append(results, row)
		messages = append(messages, fmt.Sprintf("files[%d] %s: %s", i, file.path, msg))
		failures = append(failures, fileEditFailures(i, file.path, res)...)
	}
	meta := map[string]any{
		"file_results": results, "files_requested": len(batch), "files_written": len(paths),
		"requested_count": requested, "succeeded_count": succeeded, "failed_count": requested - succeeded,
		"edits_applied": applied, "edits_failed": requested - succeeded,
		"partial_failure": succeeded > 0 && succeeded < requested,
		"mutated_paths":   paths, "patch": strings.Join(patches, "\n"),
	}
	if len(failures) > 0 {
		meta[toolresult.MetadataFailedItemsKey] = failures
	}
	text := fmt.Sprintf("已写入 %d/%d 个文件，成功 %d/%d 项编辑\n%s",
		len(paths), len(batch), succeeded, requested, strings.Join(messages, "\n"))
	result := &toolkit.ToolResult{Success: succeeded > 0, OutputKind: toolresult.KindText, Content: text, Metadata: meta}
	if !result.Success {
		result.Error = fmt.Errorf("%s", text)
	}
	return result, nil
}

// The generic diagnostic renderer keeps index/path/ref/error. Put both
// coordinates in ref so a failed replacement can be retried independently.
func fileEditFailures(index int, path string, res *toolkit.ToolResult) []map[string]any {
	items, _ := res.Metadata[toolresult.MetadataFailedItemsKey].([]map[string]any)
	if len(items) == 0 && !res.Success {
		return []map[string]any{toolresult.FailedItemMap(&index, path, fmt.Sprintf("files[%d]", index), fmt.Sprint(res.Error))}
	}
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		ref := fmt.Sprintf("files[%d].edits[%v]", index, item["index"])
		row := toolresult.FailedItemMap(&index, path, ref, fmt.Sprint(item["error"]))
		row["edit_index"] = item["index"]
		out = append(out, row)
	}
	return out
}
