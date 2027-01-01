package agent

import (
	"slices"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/toolmutation"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolsurface"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Only consolidate after policy, host and per-turn filtering. The dispatch
// registry stays intact for narrow profiles and calls from an earlier turn.
type modelToolChoices struct {
	references, jobQuery, childInput    bool
	writeCreate, writeAppend, editBatch bool
}

// A session can predate job_list.query, or have been frozen when only a
// shortcut was granted. Broker changes aren't visible in MCP.ListTools.
// Reconsider these cases only between turns, never on an active continuation.
func (loop *ReActLoop) shouldRefreshModelChoices(cached []types.ToolDefinition) bool {
	policy := loop.agent.GetToolExecutionPolicy()
	broker := loop.agent.GetToolBroker()
	possible := modelToolChoices{
		writeCreate: policy.AllowsDefinition("write"),
		writeAppend: policy.AllowsDefinition("write") && policy.AllowsDefinition("append_write"),
		editBatch:   policy.AllowsDefinition("edit") && policy.AllowsDefinition("multiedit"),
		references:  loop.agent.mcpManager != nil && policy.AllowsDefinition("code_references"),
		jobQuery:    broker != nil && policy.AllowsDefinition("job_list"),
		childInput:  broker != nil && broker.AgentSessions != nil && policy.AllowsDefinition("subagent_input"),
	}
	return possible.improves(cached)
}

func availableModelChoices(candidate []types.ToolDefinition) modelToolChoices {
	var choices modelToolChoices
	for _, def := range candidate {
		if !toolsurface.IsMCPDefinition(def) {
			choices.observe(def)
		}
	}
	return choices
}

func (choices modelToolChoices) improves(current []types.ToolDefinition) bool {
	for _, def := range current {
		if toolsurface.IsMCPDefinition(def) {
			continue
		}
		if choices.redundant(def) {
			return true
		}
		if def.Name == "write" && (choices.writeCreate && !toolmutation.HasMode(def) || choices.writeAppend && !toolmutation.Merged(def)) ||
			def.Name == "edit" && choices.editBatch && !toolmutation.HasEditFiles(def) {
			return true
		}
		if def.Name == "job_list" && choices.jobQuery && toolresult.SourceFromMetadata(def.Metadata) == toolresult.SourceBroker {
			props, _ := def.Parameters["properties"].(map[string]any)
			if props["query"] == nil {
				return true
			}
		}
	}
	return false
}

// A per-run whitelist can omit the selected primary while requesting a
// shortcut (or the complete navigation schema). Reproject without saving it
// as the durable session prefix.
func whitelistNeedsModelChoices(removed, whitelist []string) bool {
	for _, name := range []string{"write", "edit"} {
		if slices.Contains(removed, name) && whitelistAdmits(whitelist, toolmutation.Companion(name)) {
			return true
		}
	}
	if slices.Contains(removed, "code_references") &&
		(whitelistAdmits(whitelist, "code_callers") || whitelistAdmits(whitelist, "code_navigate")) {
		return true
	}
	return (slices.Contains(removed, "job_list") && whitelistAdmits(whitelist, "job_search")) ||
		(slices.Contains(removed, "subagent_input") && whitelistAdmits(whitelist, "subagent_followup"))
}

func (c *modelToolChoices) observe(d types.ToolDefinition) {
	props, _ := d.Parameters["properties"].(map[string]any)
	switch d.Name {
	case "write":
		c.writeCreate = toolmutation.LocalSnapshot(d) && toolmutation.HasMode(d)
		c.writeAppend = toolmutation.Merged(d)
	case "edit":
		c.editBatch = toolmutation.HasEditFiles(d)
	case "code_references":
		kind, _ := props["kind"].(map[string]any)
		c.references = kind != nil && (kind["type"] == nil || kind["type"] == "string")
		// Live registrations use []string, JSON snapshots use []any.
		switch values := kind["enum"].(type) {
		case []string:
			c.references = c.references && slices.Contains(values, "call")
		case []any:
			c.references = c.references && slices.Contains(values, any("call"))
		case nil:
		default:
			c.references = false
		}
	case "job_list":
		query, _ := props["query"].(map[string]any)
		c.jobQuery = query != nil && (query["type"] == nil || query["type"] == "string") && toolresult.SourceFromMetadata(d.Metadata) == toolresult.SourceBroker
	case "subagent_input":
		interrupt, _ := props["interrupt"].(map[string]any)
		c.childInput = interrupt != nil && (interrupt["type"] == nil || interrupt["type"] == "boolean") && toolresult.SourceFromMetadata(d.Metadata) == toolresult.SourceBroker
	}
}

func (c modelToolChoices) redundant(d types.ToolDefinition) bool {
	switch d.Name {
	case "code_callers":
		return c.references
	case "job_search", "subagent_followup":
		return ((d.Name == "job_search" && c.jobQuery) || (d.Name == "subagent_followup" && c.childInput)) &&
			toolresult.SourceFromMetadata(d.Metadata) == toolresult.SourceBroker
	}
	return false
}

func (c modelToolChoices) describe(d *types.ToolDefinition) {
	switch d.Name {
	case "code_navigate":
		if !c.references {
			return
		}
		props, _ := d.Parameters["properties"].(map[string]any)
		if props["direction"] == nil {
			return
		}
		// Change only the advertised schema. The full registry still accepts refs.
		props = cloneInterfaceMap(props)
		delete(props, "path_prefix")
		props["symbol"] = map[string]any{"type": "string", "description": "按名称查定义时使用的符号名。"}
		props["direction"] = map[string]any{"type": "string", "enum": []string{"definition", "members"}}
		d.Parameters["properties"] = props
		d.Description = "按 symbol 或 file_path + line 跳转到定义（definition），按 file_path 列出文件成员（members）。引用和调用点用 code_references。索引不可用时回退到文本检索。"
	case "subagent_spawn", "subagent_spawn_batch", "subagent_input":
		if !c.childInput {
			return
		}
		if d.Name == "subagent_input" {
			d.Description = "Queue a follow-up turn for an existing child using target and message. Omit interrupt for normal follow-up. Set interrupt=true only to interrupt the current run before processing the new prompt. Target a child session, path or materialized task_id, never a batch_id or Team member. This returns a delivery receipt. Use subagent_wait for completion."
		} else {
			d.Description = strings.ReplaceAll(d.Description, "subagent_send/subagent_followup/subagent_input", "subagent_send/subagent_input")
		}
	}
}
