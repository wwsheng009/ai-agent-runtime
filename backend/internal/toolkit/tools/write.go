package tools

import (
	"context"
	"fmt"

	"github.com/wwsheng009/ai-agent-runtime/internal/toolcore/mutatecore"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolkit"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolmutation"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// WriteTool 文件写入工具
type WriteTool struct {
	*toolkit.BaseTool
	sandboxPolicy
}

// NewWriteTool 创建 Write 工具
func NewWriteTool() *WriteTool {
	parameters := mutatecore.WriteParameters()
	parameters["properties"].(map[string]any)["mode"] = map[string]any{
		"type": "string", "enum": []string{"overwrite", "create"},
		"description": "默认 overwrite。create 等价于 expected_sha256=absent，仅新建或重放相同内容。",
	}
	return &WriteTool{
		BaseTool: toolkit.NewBaseTool(
			"write",
			"创建或完整覆盖单个文件。连续调用 write 会覆盖前一块。长内容需拆分以避免参数截断时，先写首块，后续块用可用的追加工具。",
			"1.0.0",
			parameters,
			true,
		),
	}
}

func (w *WriteTool) DefinitionMetadata() map[string]interface{} {
	return map[string]interface{}{
		runtimetypes.ToolMetadataKindKey:             runtimetypes.ToolKindEdit,
		runtimetypes.ToolMetadataReadOnlyKey:         false,
		runtimetypes.ToolMetadataMutatesFSKey:        true,
		runtimetypes.ToolMetadataRequiresNetKey:      false,
		runtimetypes.ToolMetadataSupportsParallelKey: false,
		runtimetypes.ToolMetadataRetryClassKey:       runtimetypes.ToolRetryClassIdempotencyKeyRequired,
		// file_path is a local write target: the leaf may legitimately not exist
		// yet, so the existence preflight must never deny it (P1-4 path roles).
		runtimetypes.ToolMetadataPathRolesKey: map[string]interface{}{
			"file_path": runtimetypes.ToolPathRoleOutput,
		},
	}
}

// Execute runs the shared mutatecore handler. The write pipeline - encoding
// preservation, atomic replace, binary refusal, the document-container guard,
// the inline-payload limit and the expected_sha256 precondition - has exactly
// one implementation. Host-scoped state (the read-before-write ledger and the
// change notifier) is fed through toolcore.MutationObserver.
func (w *WriteTool) Execute(ctx context.Context, params map[string]interface{}) (*toolkit.ToolResult, error) {
	if result, truncated := truncatedToolArgsResult(params); truncated {
		return result, nil
	}
	name, args, err := toolmutation.Resolve("write", params)
	if err != nil {
		return &toolkit.ToolResult{Error: err}, nil
	}
	if name != "write" {
		return &toolkit.ToolResult{Error: fmt.Errorf("mode=append requires an authorized append_write tool")}, nil
	}
	return executeCoreSearchTool(ctx, w, args)
}
