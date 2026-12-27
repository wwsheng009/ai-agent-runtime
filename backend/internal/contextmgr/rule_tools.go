package contextmgr

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func (d *ruleDigest) recordCall(call types.ToolCall) {
	d.add(toolRequests, call.Name)
	for _, item := range extractToolCallReferences(call) {
		d.add(references, item)
	}
	if raw, ok := call.Args["files"]; ok {
		var files []struct {
			Path string `json:"file_path"`
		}
		data, _ := json.Marshal(raw)
		if json.Unmarshal(data, &files) == nil {
			for _, file := range files {
				d.add(references, file.Path)
			}
		}
	}
	if call.Name == "apply_patch" {
		for _, path := range patchTargets(call) {
			d.add(references, path)
		}
	}
}

func patchTargets(call types.ToolCall) []string {
	patch := call.RawInput
	if patch == "" {
		patch = firstArg(call.Args, "input", "patch", "_raw")
	}
	var paths []string
	for line := range strings.SplitSeq(patch, "\n") {
		if !strings.HasPrefix(line, "*** ") {
			continue
		}
		for _, prefix := range []string{"*** Add File: ", "*** Update File: ", "*** Delete File: ", "*** Move to: "} {
			if path, ok := strings.CutPrefix(line, prefix); ok {
				paths = append(paths, strings.TrimSpace(path))
			}
		}
	}
	return paths
}

func firstArg(args map[string]any, keys ...string) string {
	for _, key := range keys {
		if text, ok := args[key].(string); ok && strings.TrimSpace(text) != "" {
			return strings.TrimSpace(text)
		}
	}
	return ""
}

func stringItems(raw any) []string {
	switch values := raw.(type) {
	case []string:
		return values
	case []any:
		var out []string
		for _, value := range values {
			if s, ok := value.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// Execution events wrap the tool's fields; transcript rows can also carry
// them directly. Never mutate metadata owned by the original transcript.
func toolResultMetadata(md types.Metadata) types.Metadata {
	switch nested := md["tool_metadata"].(type) {
	case map[string]any:
		return md.Merge(nested)
	case types.Metadata:
		return md.Merge(nested)
	}
	return md
}

// A successful tool invocation can still contain a failed command. Only
// interpret execution fields on the envelope, never inside arbitrary stdout.
func executionStatus(name string, md types.Metadata, body string) (string, string) {
	if msg := firstArg(md, "tool_error"); msg != "" {
		return "FAIL", msg
	}
	status := strings.ToLower(firstArg(md, "job_status", "status", "state"))
	promoted := md.GetBool("promoted", false)
	if status == "timed_out" || (md.GetBool("timed_out", false) && !promoted) {
		return "FAIL", "timed out"
	}
	if code := firstArg(md, "error_code"); code != "" {
		return "FAIL", code
	}
	if status == "failed" || status == "interrupted" || !md.GetBool("success", true) || !md.GetBool("ok", true) {
		return "FAIL", body
	}
	switch status {
	case "cancelled", "canceled", "abandoned":
		return "CANCELLED", ""
	case "running", "pending", "paused", "queued":
		return "PENDING", ""
	}
	// A shell wait timeout can promote the command to a live background job.
	if promoted {
		return "PENDING", ""
	}
	exit := md["exit_code"]
	if ptr, ok := exit.(*int); ok && ptr != nil {
		exit = *ptr
	}
	code, err := strconv.Atoi(fmt.Sprint(exit))
	if err != nil && (name == "shell" || name == "bash" || name == "") {
		first, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
		if raw, ok := strings.CutPrefix(first, "Exit code: "); ok {
			code, err = strconv.Atoi(strings.TrimSpace(raw))
		}
	}
	if err == nil {
		if code != 0 {
			return "FAIL", fmt.Sprintf("exit code %d", code)
		}
		return "PASS", ""
	}
	// A completed job with truncated output may have a non-zero exit code.
	// A successful monitor/read operation isn't evidence of command success.
	if strings.HasPrefix(name, "job_") {
		return "", ""
	}
	switch name {
	case "grep", "glob", "view", "read", "list_dir", "artifact_read":
		return "", ""
	case "shell", "bash", "":
		lower := strings.ToLower(strings.TrimSpace(body))
		if !reportsACleanResult(lower) && (strings.HasPrefix(lower, "error:") || strings.HasPrefix(lower, "failed:") || strings.HasPrefix(lower, "panic:") || strings.HasPrefix(lower, "失败：") || strings.HasPrefix(lower, "错误：")) {
			return "FAIL", body
		}
	default:
		if status == "completed" || status == "success" || md.GetBool("success", false) {
			return "PASS", ""
		}
	}
	return "", ""
}

func (d *ruleDigest) recordResult(call types.ToolCall, m types.Message) {
	name := call.Name
	body := strings.TrimSpace(m.Content)
	md := toolResultMetadata(m.Metadata)
	if strings.HasPrefix(name, "job_") && strings.HasPrefix(body, "{") {
		var payload types.Metadata
		if json.Unmarshal([]byte(body), &payload) == nil {
			md = payload.Merge(md)
		}
	}
	for _, id := range stringItems(md["artifact_refs"]) {
		d.add(references, id)
	}
	for _, key := range []string{"job_id", "artifact_id", "checkpoint_id"} {
		d.add(references, firstArg(md, key))
	}
	status, detail := executionStatus(name, md, body)
	if status != "FAIL" && status != "PENDING" && status != "CANCELLED" {
		paths := stringItems(md["mutated_paths"])
		if len(paths) == 0 && status == "PASS" {
			switch name {
			case "apply_patch":
				paths = patchTargets(call)
			case "edit", "write", "multiedit", "append_write":
				paths = []string{firstArg(call.Args, "file_path", "path")}
			}
		}
		for _, path := range paths {
			d.add(modified, path)
		}
	}
	if name == "todos" && status != "FAIL" {
		if _, ok := md["todos"]; ok {
			return
		}
	}
	label := name
	if name != "" {
		label += ": "
	}
	if body != "" {
		d.add(outcomes, label+summarizeLine(body, 360))
		for _, item := range extractReferenceHints(body) {
			d.add(references, item)
		}
	}
	if status == "" {
		return
	}
	subject := firstArg(call.Args, "command", "cmd", "file_path", "path")
	if strings.HasPrefix(name, "job_") || md.GetBool("promoted", false) {
		id := firstArg(md, "job_id", "job_output_id")
		if id == "" {
			id = firstArg(call.Args, "job_id")
		}
		if id != "" {
			subject = id
			label = "job: "
		}
	}
	if subject == "" {
		subject = m.ToolCallID
	}
	subject = summarizeLine(label+subject, 220)
	if subject != "" {
		for _, key := range []section{verification, failures} {
			d.rows[key] = slices.DeleteFunc(d.rows[key], func(row string) bool {
				_, value, _ := strings.Cut(row, " ")
				return value == subject || strings.HasPrefix(value, subject+" — ")
			})
		}
	}
	if status == "FAIL" {
		item := "FAIL " + subject + " — " + detail
		if firstArg(call.Args, "command", "cmd", "path", "file_path") == "" && md.GetString("tool_error", "") != "" {
			item = "FAIL " + label + detail
		}
		d.add(failures, item)
	} else if name == "shell" || name == "bash" || strings.HasPrefix(name, "job_") {
		d.add(verification, status+" "+subject)
	}
}
