package remotetools_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	runtimeexecutor "github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/output"
	"github.com/wwsheng009/ai-agent-runtime/internal/remotetools"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolcore"
	toolcoreoutput "github.com/wwsheng009/ai-agent-runtime/internal/toolcore/output"
)

// TestRemoteShellPartialCaptureKeepsRealTail pins the remote side of the
// partial-capture contract: when the output cap cuts the stream, the captured
// prefix alone cannot show the command's verdict. The response keeps the real
// tail read from the same job, advertises the job, and leaves the omitted
// range readable through job_output.
func TestRemoteShellPartialCaptureKeepsRealTail(t *testing.T) {
	root := newTestWorkspace(t)
	cfg := newJobsConfig(t, root, []string{"echo", "cat", "type"})
	const captureLimit = 4096
	cfg.Limits.MaxOutputBytes = captureLimit
	cfg.Limits.ModelVisibleCap = 32768
	server, err := remotetools.NewServer(cfg, "dev")
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer server.Close()
	session, ctx := startTestSession(t, server)

	full := "BEGIN-MARKER\n" + strings.Repeat("log-line-0123456789\n", 600) + "FINAL-VERDICT-OK\n"
	if err := os.WriteFile(filepath.Join(root, "big.log"), []byte(full), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	command := "cat big.log"
	if cfg.ResolvedShell.Type == runtimeexecutor.ShellTypeCmd {
		command = "type big.log"
	}
	result := callToolResult(t, ctx, session, "remote_dev__shell", map[string]interface{}{
		"command": command,
	})
	if result.IsError {
		t.Fatalf("remote shell failed: %s", textContent(result))
	}
	body := textContent(result)
	if !strings.Contains(body, "BEGIN-MARKER") {
		t.Fatalf("partial output lost the captured head: %s", body)
	}
	if !strings.Contains(body, "FINAL-VERDICT-OK") {
		t.Fatalf("partial output lost the real tail verdict: %s", body)
	}
	if !strings.Contains(body, "job_output job_id=") {
		t.Fatalf("partial output did not point at job_output: %s", body)
	}
	if result.Meta == nil {
		t.Fatal("partial result is missing _meta")
	}
	jobID, _ := result.Meta["job_id"].(string)
	if jobID == "" {
		t.Fatalf("partial capture must retain its job id: %v", result.Meta)
	}
	var total int
	if raw, err := json.Marshal(result.Meta["total_output_bytes"]); err == nil {
		_ = json.Unmarshal(raw, &total)
	}
	if total != len(full) {
		t.Fatalf("total_output_bytes = %v, want %d", result.Meta["total_output_bytes"], len(full))
	}
	head, _, found := strings.Cut(body, "\n[output window:")
	require.True(t, found)
	require.Equal(t, full[:len(head)], head)
	require.Less(t, len(head), captureLimit)
	require.EqualValues(t, len(head), result.Meta["next_offset"])
	require.Equal(t, fmt.Sprintf("job_output job_id=%s offset=%d", jobID, len(head)), result.Meta["next_action"])
	require.True(t, strings.Contains(body, result.Meta["next_action"].(string)))
	require.Equal(t, true, result.Meta["is_truncated"])
	require.Equal(t, true, result.Meta["truncated"])
	archive := callTool(t, ctx, session, "remote_dev__artifact_read", map[string]any{
		"artifact_id": result.Meta["artifact_id"], "offset": captureLimit, "limit": len(full),
	})
	_, archivedTail := artifactPage(t, archive)
	require.Equal(t, full[captureLimit:], archivedTail)

	// The job log still holds the whole stream, not just the captured prefix.
	page := callTool(t, ctx, session, "remote_dev__job_output", map[string]interface{}{
		"job_id": jobID,
		"offset": captureLimit,
	})
	if !strings.Contains(page, "FINAL-VERDICT-OK") {
		t.Fatalf("job_output could not read past the capture limit: %s", page)
	}
}

// Project the same MCP body and metadata that the agent sends through its
// gateway. Testing only the server response misses namespace-based refolding.
func projectRemotePage(t *testing.T, name, body string, meta map[string]any) (string, map[string]any) {
	t.Helper()
	origin := toolcore.ResultOrigin{Scope: "remote", Target: "dev", TrustLevel: "untrusted_remote"}
	projected := toolcoreoutput.SanitizeRemoteResult(origin, body, meta, toolcoreoutput.TrustOptions{Tool: name})
	require.False(t, projected.Folded)
	envelope, err := output.NewGateway(nil).Process(t.Context(), output.RawToolResult{
		ToolName: name, Content: projected.Body, Metadata: map[string]any{"mcp_name": "dev", "tool_metadata": projected.Metadata},
	})
	require.NoError(t, err)
	rendered := output.RenderToolResultContentForModel(projected.Body, "", envelope)
	require.LessOrEqual(t, len(rendered), projected.Budget)
	require.True(t, body == rendered, "remote window changed during rendering: %d -> %d", len(body), len(rendered))
	return rendered, projected.Metadata
}

func TestRemoteShellWindowAfterMCPProjection(t *testing.T) {
	const budget = toolcoreoutput.ShellOutputBudgetBytes
	for _, tc := range []struct {
		name         string
		size         int
		archiveLimit int64
	}{
		{"fits", budget, 1 << 20},
		{"just-over", budget + 1, 1 << 20},
		{"between-shell-and-remote-caps", 40 << 10, 1 << 20},
		{"multi-page-archive", 128 << 10, 1 << 20},
		{"complete-but-not-archivable", 40 << 10, 1024},
		{"partial", 400000, 1 << 20},
		{"partial-over-archive-limit", 400000, 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newTestWorkspace(t)
			cfg := newOpsConfig(t, root, []string{"cat", "type"})
			cfg.Artifacts.MaxBytes = tc.archiveLimit
			server, err := remotetools.NewServer(cfg, "dev")
			require.NoError(t, err)
			defer server.Close()
			session, ctx := startTestSession(t, server)
			command := "cat big.log"
			if cfg.ResolvedShell.Type == runtimeexecutor.ShellTypeCmd {
				command = "type big.log"
			}
			const start, end = "  BEGIN\n", "FINAL\n"
			unit := "中🙂<&\"\\\n"
			n := tc.size - len(start) - len(end)
			full := start + strings.Repeat(unit, n/len(unit)) + strings.Repeat("x", n%len(unit)) + end
			require.NoError(t, os.WriteFile(filepath.Join(root, "big.log"), []byte(full), 0600))
			const shell = "remote_dev__shell"
			result := callToolResult(t, ctx, session, shell, map[string]any{"command": command})
			require.False(t, result.IsError)
			body, meta := projectRemotePage(t, shell, textContent(result), result.Meta)
			require.EqualValues(t, len(full), meta["total_output_bytes"])
			if len(full) <= budget {
				require.True(t, body == full)
				require.NotContains(t, meta, "job_id")
				require.NotContains(t, meta, "artifact_id")
				return
			}
			head, _, found := strings.Cut(body, "\n[output window:")
			require.True(t, found && strings.HasPrefix(full, head) && strings.Contains(body, end))
			require.EqualValues(t, len(head), meta["next_offset"])
			require.Equal(t, true, meta["is_truncated"])
			require.Equal(t, true, meta["truncated"])
			require.True(t, strings.Contains(body, meta["next_action"].(string)))
			archived := int64(len(full)) <= tc.archiveLimit
			require.Equal(t, archived, result.Meta["output_window_archived"])
			if !archived {
				require.NotContains(t, meta, "artifact_id")
				require.False(t, strings.Contains(body, "artifact_read"))
			}
			if archived && len(full) <= cfg.Limits.MaxOutputBytes {
				require.NotContains(t, meta, "job_id")
				id := meta["artifact_id"].(string)
				require.Equal(t, fmt.Sprintf("artifact_read artifact_id=%s offset=%d", id, len(head)), meta["next_action"])
				rebuilt := head
				for len(rebuilt) < len(full) {
					const reader = "remote_dev__artifact_read"
					wire := callToolResult(t, ctx, session, reader, map[string]any{
						"artifact_id": id, "offset": len(rebuilt), "limit": 8191,
					})
					require.False(t, wire.IsError)
					page, _ := projectRemotePage(t, reader, textContent(wire), wire.Meta)
					header, rest := artifactPage(t, page)
					require.NotEmpty(t, rest)
					rebuilt += rest
					next, more := artifactNextOffset(t, header)
					require.Equal(t, len(rebuilt) < len(full), more)
					if more {
						require.Equal(t, len(rebuilt), next)
					}
				}
				require.True(t, full == rebuilt)
				return
			}
			id := meta["job_id"].(string)
			require.Equal(t, fmt.Sprintf("job_output job_id=%s offset=%d", id, len(head)), meta["next_action"])
			const reader = "remote_dev__job_output"
			var rebuilt strings.Builder
			rebuilt.WriteString(head)
			for i := 0; rebuilt.Len() < len(full); i++ {
				args := map[string]any{"job_id": id, "offset": rebuilt.Len(), "tail_bytes": 65536}
				if i == 0 {
					args["limit"] = 1
				}
				wire := callToolResult(t, ctx, session, reader, args)
				require.False(t, wire.IsError)
				raw, receipt := projectRemotePage(t, reader, textContent(wire), wire.Meta)
				var page background.TaskOutputResult
				require.NoError(t, json.Unmarshal([]byte(raw), &page))
				require.NotEmpty(t, page.Output)
				require.Equal(t, id, receipt["job_id"])
				require.EqualValues(t, 0, receipt["output_base_offset"])
				require.EqualValues(t, len(full), receipt["total_output_bytes"])
				require.EqualValues(t, len(full), page.TotalOutputBytes)
				rebuilt.WriteString(page.Output)
				require.EqualValues(t, rebuilt.Len(), page.NextOffset)
				require.EqualValues(t, page.NextOffset, receipt["next_offset"])
			}
			require.True(t, full == rebuilt.String(), "cursor lost or duplicated output")
		})
	}
}
