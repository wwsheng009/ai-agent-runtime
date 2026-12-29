// Package toolmutation binds model-facing file operations to local toolkit
// contracts. The legacy names are independently governed tools, not aliases.
package toolmutation

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/toolargs"
)

// Resolve is called after argument patches. It never changes the model's
// original arguments (also used by checkpoints and approval recovery).
func Resolve(name string, args map[string]any) (string, map[string]any, error) {
	args = toolargs.NormalizeToolkitArgs(name, toolargs.Normalize(args))
	switch name {
	case "write":
		mode := "overwrite"
		if raw, present := args["mode"]; present {
			mode, _ = raw.(string)
		}
		switch mode {
		case "append":
			if _, ok := args["expected_sha256"]; ok {
				return "", nil, fmt.Errorf("append requires expected_offset instead of expected_sha256")
			}
			for _, key := range []string{"create_if_missing", "ensure_trailing_newline", "truncate_first"} {
				if v, present := args[key]; present {
					if b, ok := v.(bool); !ok || key == "truncate_first" && b {
						return "", nil, fmt.Errorf("invalid %s for mode=append, use mode=overwrite to replace a file", key)
					}
				}
			}
			if offset, ok := args["expected_offset"]; ok && !validOffset(offset) {
				return "", nil, fmt.Errorf("expected_offset must be a non-negative integer byte count")
			}
			args = maps.Clone(args)
			delete(args, "mode")
			return "append_write", args, nil
		case "create", "overwrite":
			for _, key := range []string{"expected_offset", "create_if_missing", "ensure_trailing_newline", "truncate_first"} {
				if _, present := args[key]; present {
					return "", nil, fmt.Errorf("%s requires mode=append", key)
				}
			}
			if _, present := args["mode"]; present {
				args = maps.Clone(args)
				delete(args, "mode")
			}
			if mode == "create" {
				if raw, present := args["expected_sha256"]; present {
					if v, ok := raw.(string); !ok || !strings.EqualFold(strings.TrimSpace(v), "absent") {
						return "", nil, fmt.Errorf("mode=create requires expected_sha256=absent or no revision")
					}
				}
				args["expected_sha256"] = "absent"
			}
		default:
			return "", nil, fmt.Errorf("invalid write mode, choose overwrite, create or append")
		}
	case "edit":
		if _, batch := args["edits"]; batch {
			for _, key := range []string{"old_string", "new_string", "replace_all", "replacement_count"} {
				if _, present := args[key]; present {
					return "", nil, fmt.Errorf("edits cannot be combined with top-level %s", key)
				}
			}
			args = toolargs.NormalizeToolkitArgs("multiedit", args)
			if typed, ok := args["edits"].([]map[string]any); ok {
				items := make([]any, len(typed))
				for i := range typed {
					items[i] = typed[i]
				}
				args = maps.Clone(args)
				args["edits"] = items
			}
			items, ok := args["edits"].([]any)
			if !ok || len(items) == 0 {
				return "", nil, fmt.Errorf("edits must be a non-empty array")
			}
			for i, item := range items {
				op, _ := item.(map[string]any)
				old, _ := op["old_string"].(string)
				if _, ok := op["new_string"].(string); !ok || old == "" {
					return "", nil, fmt.Errorf("edits[%d] requires non-empty old_string and a string new_string", i)
				}
				if _, present := op["replacement_count"]; present {
					return "", nil, fmt.Errorf("edits[%d] does not support replacement_count", i)
				}
				if v, present := op["replace_all"]; present {
					if _, ok := v.(bool); !ok {
						return "", nil, fmt.Errorf("edits[%d].replace_all must be boolean", i)
					}
				}
			}
			return "multiedit", args, nil
		}
	}
	return name, args, nil
}

func validOffset(v any) bool {
	switch n := v.(type) {
	case int:
		return n >= 0
	case int32:
		return n >= 0
	case int64:
		return n >= 0
	case float64:
		return n >= 0 && float64(int64(n)) == n
	case float32:
		return n >= 0 && float32(int64(n)) == n
	}
	return false
}

// A local operation checked before an approval must never fall through to
// an external server that acquired the same name during the call.
type localTargetKey struct{}

func BindLocal(ctx context.Context, target string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, localTargetKey{}, target)
}
func BoundLocal(ctx context.Context, name string) bool {
	return ctx != nil && ctx.Value(localTargetKey{}) == name
}
