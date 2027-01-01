package toolmutation

import (
	"context"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/toolargs"
)

const maxEditFiles = 16

type editFilesKey struct{}
type editRecorderKey struct{}

// BindDispatch keeps the multi-file entry point exclusive to an authorized
// local edit -> multiedit pair. A raw multiedit registration stays single-file.
func BindDispatch(ctx context.Context, public, target string) context.Context {
	ctx = BindLocal(ctx, target)
	if public == "edit" && target == "multiedit" {
		ctx = context.WithValue(ctx, editFilesKey{}, true)
	}
	return ctx
}

func BoundEditFiles(ctx context.Context) bool {
	return BoundLocal(ctx, "multiedit") && ctx.Value(editFilesKey{}) == true
}

// WithEditRecorder keeps original file bytes out of tool arguments and results.
func WithEditRecorder(ctx context.Context, record func(string, []byte)) context.Context {
	return context.WithValue(ctx, editRecorderKey{}, record)
}

func RecordFileEdit(ctx context.Context, path string, before []byte) {
	if !BoundEditFiles(ctx) {
		return
	}
	if record, _ := ctx.Value(editRecorderKey{}).(func(string, []byte)); record != nil {
		record(path, before)
	}
}

func editList(raw any) []any {
	switch items := raw.(type) {
	case []any:
		return items
	case []map[string]any:
		out := make([]any, len(items))
		for i, item := range items {
			out[i] = item
		}
		return out
	}
	return nil
}

// EditOperations is shared with the raw multiedit implementation. In
// particular, never silently apply an operation's path to a different file.
func EditOperations(args map[string]any) ([]any, error) {
	items := editList(toolargs.NormalizeToolkitArgs("multiedit", args)["edits"])
	if len(items) == 0 {
		return nil, fmt.Errorf("edits must be a non-empty array")
	}
	for i, item := range items {
		op, _ := item.(map[string]any)
		old, _ := op["old_string"].(string)
		if _, ok := op["new_string"].(string); !ok || old == "" {
			return nil, fmt.Errorf("edits[%d] requires non-empty old_string and a string new_string", i)
		}
		for key, value := range op {
			switch key {
			case "old_string", "new_string":
			case "replace_all":
				if _, ok := value.(bool); !ok {
					return nil, fmt.Errorf("edits[%d].replace_all must be boolean", i)
				}
			default:
				return nil, fmt.Errorf("edits[%d] does not support %s; group paths under edit.files", i, key)
			}
		}
	}
	return items, nil
}

// EditFiles validates the complete request before any file can be changed.
// Keep canonical file_path keys visible to policy, approval and checkpoints.
func EditFiles(args map[string]any) ([]any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("files cannot be combined with other top-level arguments")
	}
	items := editList(args["files"])
	if len(items) == 0 || len(items) > maxEditFiles {
		return nil, fmt.Errorf("files must contain 1 to %d entries", maxEditFiles)
	}
	files := make([]any, len(items))
	for i, item := range items {
		file, _ := item.(map[string]any)
		path, _ := file["file_path"].(string)
		if len(file) != 2 || strings.TrimSpace(path) == "" {
			return nil, fmt.Errorf("files[%d] requires only file_path and edits", i)
		}
		ops, err := EditOperations(file)
		if err != nil {
			return nil, fmt.Errorf("files[%d].%w", i, err)
		}
		files[i] = map[string]any{"file_path": path, "edits": ops}
	}
	return files, nil
}
