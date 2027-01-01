package toolmutation

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/wwsheng009/ai-agent-runtime/internal/toolsurface"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// LocalKey is stamped by the runtime manager only on concrete local tools.
// Neither a familiar name nor the absence of an MCP server proves ownership.
const LocalKey = "local_file_mutation"

// A live registration carries the owning manager's identity. Persist only the
// operation name so fingerprints survive restarts. A snapshot cannot authorize
// a dispatch, and independent local managers cannot be paired by name.
type Host struct{ _ byte }
type registration struct {
	host *Host
	name string
}

func (h *Host) Stamp(metadata map[string]any, name string) {
	metadata[LocalKey] = registration{h, name}
}

func (r registration) MarshalJSON() ([]byte, error) { return json.Marshal(r.name) }

func Local(name string, metadata map[string]any) bool {
	r, ok := metadata[LocalKey].(registration)
	return ok && r.name == name && r.host != nil && !toolsurface.IsMCPDefinition(types.ToolDefinition{Name: name, Metadata: metadata}) &&
		types.FSOwnerFromMetadata(metadata) == types.ToolFSOwnerRuntime
}

func SameHost(a, b map[string]any) bool {
	x, _ := a[LocalKey].(registration)
	y, _ := b[LocalKey].(registration)
	return x.host != nil && x.host == y.host
}

func LocalSnapshot(d types.ToolDefinition) bool {
	return Local(d.Name, d.Metadata) || (d.Metadata[LocalKey] == d.Name && !toolsurface.IsMCPDefinition(d))
}

func Companion(name string) string {
	switch name {
	case "write":
		return "append_write"
	case "edit":
		return "multiedit"
	}
	return ""
}

func Merged(d types.ToolDefinition) bool {
	if !LocalSnapshot(d) {
		return false
	}
	props, _ := d.Parameters["properties"].(map[string]any)
	return d.Name == "write" && props["expected_offset"] != nil || d.Name == "edit" && props["edits"] != nil
}

// Project folds only pairs remaining after host, policy and turn filtering.
// Keep the independently registered schemas intact for direct and narrow calls.
func Project(defs []types.ToolDefinition) []types.ToolDefinition {
	var write, appendWrite, edit, batch *types.ToolDefinition
	for i := range defs {
		d := &defs[i]
		if !Local(d.Name, d.Metadata) {
			continue
		}
		switch d.Name {
		case "write":
			write = d
		case "append_write":
			appendWrite = d
		case "edit":
			edit = d
		case "multiedit":
			batch = d
		}
	}
	if !mergeable(write, appendWrite) {
		write, appendWrite = nil, nil
	}
	if !mergeable(edit, batch) {
		edit, batch = nil, nil
	}
	if write == nil && edit == nil {
		return defs
	}
	out := make([]types.ToolDefinition, 0, len(defs))
	for i := range defs {
		d := &defs[i]
		switch {
		case d == appendWrite && write != nil, d == batch && edit != nil:
			continue
		case d == write && appendWrite != nil:
			out = append(out, merged(*d, *appendWrite))
		case d == edit && batch != nil:
			out = append(out, merged(*d, *batch))
		default:
			out = append(out, *d)
		}
	}
	return out
}

func mergeable(main, other *types.ToolDefinition) bool {
	if main == nil || other == nil || !SameHost(main.Metadata, other.Metadata) {
		return false
	}
	props, _ := main.Parameters["properties"].(map[string]any)
	extra, _ := other.Parameters["properties"].(map[string]any)
	if props["file_path"] == nil || extra["file_path"] == nil {
		return false
	}
	if main.Name == "write" {
		return props["content"] != nil && extra["content"] != nil && extra["expected_offset"] != nil &&
			extra["create_if_missing"] != nil && extra["ensure_trailing_newline"] != nil
	}
	edits, _ := extra["edits"].(map[string]any)
	return edits["items"] != nil && props["old_string"] != nil && props["new_string"] != nil
}

func merged(d, other types.ToolDefinition) types.ToolDefinition {
	d.Parameters = maps.Clone(d.Parameters)
	props := maps.Clone(d.Parameters["properties"].(map[string]any))
	d.Parameters["properties"] = props
	extra := other.Parameters["properties"].(map[string]any)
	if d.Name == "write" {
		d.Description = "写入单个文本文件。默认 overwrite 完整覆盖，create 仅新建（相同内容可重放）。长内容先写首块，后续块显式用 append 追加以免覆盖。"
		props["mode"] = map[string]any{"type": "string", "enum": []string{"overwrite", "create", "append"}}
		props["content"] = map[string]any{"type": "string", "description": "完整内容，或 append 模式下要追加的一块。"}
		props["expected_sha256"] = map[string]any{"type": "string", "description": "覆盖前的 SHA-256 或 absent。追加时改用 expected_offset。"}
		for _, key := range []string{"create_if_missing", "ensure_trailing_newline", "expected_offset"} {
			props[key] = extra[key]
		}
	} else {
		d.Description = "精确替换，三选一：file_path + old_string/new_string（默认唯一命中）；file_path + edits；或仅 files（多文件）。批量按顺序执行，每项默认替换首处，未命中继续，部分成功不回滚，检查 failed_items。"
		delete(d.Parameters, "required")
		props["file_path"] = map[string]any{"type": "string"}
		props["old_string"] = map[string]any{"type": "string", "description": "刚确认存在的非空原文。"}
		props["new_string"] = map[string]any{"type": "string", "description": "替换文本，可为空。"}
		edits := maps.Clone(extra["edits"].(map[string]any))
		edits["minItems"] = 1
		edits["description"] = "同一文件的多处替换，每项基于前项结果。不可在 edits 子项中指定路径。"
		props["edits"] = edits
		props["files"] = editFilesSchema()
	}
	return d
}

func editFilesSchema() map[string]any {
	return map[string]any{
		"type": "array", "minItems": 1, "maxItems": maxEditFiles,
		"description": "每个文件只列一次，路径放在 file_path，按文件分组传 edits。与所有顶层单文件参数互斥。",
		"items": map[string]any{
			"type": "object", "required": []string{"file_path", "edits"},
			"properties": map[string]any{
				"file_path": map[string]any{"type": "string", "minLength": 1},
				"edits": map[string]any{
					"type": "array", "minItems": 1,
					"items": map[string]any{
						"type": "object", "required": []string{"old_string", "new_string"},
						"properties": map[string]any{
							"old_string":  map[string]any{"type": "string", "minLength": 1},
							"new_string":  map[string]any{"type": "string"},
							"replace_all": map[string]any{"type": "boolean"},
						},
					},
				},
			},
		},
	}
}

// EditFilesParameters is only for preflight of the resolved batch. Do not
// relax the required arguments of the registered single-file implementation.
func EditFilesParameters() map[string]any {
	return map[string]any{
		"type": "object", "required": []string{"files"},
		"properties": map[string]any{"files": editFilesSchema()},
	}
}

func HasEditFiles(d types.ToolDefinition) bool {
	props, _ := d.Parameters["properties"].(map[string]any)
	return d.Name == "edit" && Merged(d) && props["files"] != nil
}

// HasMode distinguishes snapshots made before write supported create.
func HasMode(d types.ToolDefinition) bool {
	props, _ := d.Parameters["properties"].(map[string]any)
	mode, _ := props["mode"].(map[string]any)
	switch values := mode["enum"].(type) {
	case []string:
		return slices.Contains(values, "create")
	case []any:
		return slices.Contains(values, any("create"))
	}
	return false
}
