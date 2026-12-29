package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

func TestHandleMemoryCommand_AddListSearch(t *testing.T) {
	root := t.TempDir()
	session := &ChatSession{
		// 2026-10-15：项目根由 WorkspaceAnchor 表达（ProfileRoot 是配置来源，
		// 不再参与工作区解析）。
		WorkspaceAnchor: root,
		RuntimeSession: &runtimechat.Session{
			ID: "memory-cmd-test",
		},
	}

	addOut := captureStdout(t, func() {
		if handleMemoryCommand(session, "/memory add Prefer worktree isolation for parallel agents") {
			t.Fatalf("add should not exit chat")
		}
	})
	if !strings.Contains(addOut, "已写入项目记忆") {
		t.Fatalf("expected add confirmation, got %q", addOut)
	}

	expectedDir := filepath.Join(root, filepath.FromSlash(memorystore.DefaultDirName))
	notesPath := filepath.Join(expectedDir, memorystore.DefaultNotesFile)
	if _, err := os.Stat(notesPath); err != nil {
		t.Fatalf("expected notes file at %s: %v", notesPath, err)
	}

	listOut := captureStdout(t, func() {
		if handleMemoryCommand(session, "/memory list 5") {
			t.Fatalf("list should not exit chat")
		}
	})
	if !strings.Contains(listOut, "worktree isolation") {
		t.Fatalf("expected listed note, got %q", listOut)
	}

	searchOut := captureStdout(t, func() {
		if handleMemoryCommand(session, "/memory search worktree") {
			t.Fatalf("search should not exit chat")
		}
	})
	if !strings.Contains(searchOut, "worktree") {
		t.Fatalf("expected search hit, got %q", searchOut)
	}

	statusOut := captureStdout(t, func() {
		if handleMemoryCommand(session, "/memory status") {
			t.Fatalf("status should not exit chat")
		}
	})
	if !strings.Contains(statusOut, "项目记忆 root=") {
		t.Fatalf("expected status root line, got %q", statusOut)
	}
	if !strings.Contains(statusOut, "total=1") {
		t.Fatalf("expected total=1 in status, got %q", statusOut)
	}
}

func TestHandleMemoryCommand_StatusDiagnostics(t *testing.T) {
	for _, mode := range []string{"on", "off"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			config := filepath.Join(root, "runtime.yaml")
			if err := os.WriteFile(config, []byte("memory:\n  mode: "+mode+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			session := &ChatSession{WorkspaceAnchor: root, RuntimeConfigPath: config}
			out := captureStdout(t, func() { handleMemoryCommand(session, "/memory status") })
			if strings.Count(out, "memory_tools: config=") != 1 || !strings.Contains(out, "last_request=unknown") {
				t.Fatalf("expected one complete tool status block, got %q", out)
			}
			if strings.Contains(out, "回执数据不可用") != (mode == "on") {
				t.Fatalf("unexpected capture diagnostics for mode=%s: %q", mode, out)
			}
		})
	}
}
