package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentEnableStreaming(t *testing.T) {
	t.Run("nil agent safe", func(t *testing.T) {
		var a *Agent
		a.EnableStreaming() // must not panic
	})

	t.Run("nil config safe", func(t *testing.T) {
		a := &Agent{}
		a.EnableStreaming() // must not panic
	})

	t.Run("sets stream option true", func(t *testing.T) {
		a := &Agent{config: &Config{Options: map[string]interface{}{}}}
		a.EnableStreaming()
		v, ok := a.config.Options["stream"]
		if !ok || !boolValue(v) {
			t.Fatalf("stream option not enabled: %#v", a.config.Options)
		}
	})

	t.Run("creates nil options map", func(t *testing.T) {
		a := &Agent{config: &Config{}}
		a.EnableStreaming()
		if a.config.Options == nil {
			t.Fatal("Options map was not created")
		}
		v, ok := a.config.Options["stream"]
		if !ok || !boolValue(v) {
			t.Fatalf("stream option not enabled: %#v", a.config.Options)
		}
	})

	t.Run("idempotent", func(t *testing.T) {
		a := &Agent{config: &Config{Options: map[string]interface{}{"stream": true}}}
		a.EnableStreaming()
		a.EnableStreaming()
		if !boolValue(a.config.Options["stream"]) {
			t.Fatalf("stream option lost: %#v", a.config.Options)
		}
	})
}

func TestAgentDisableStreaming(t *testing.T) {
	t.Run("nil agent safe", func(t *testing.T) {
		var a *Agent
		a.DisableStreaming() // must not panic
	})

	t.Run("nil config safe", func(t *testing.T) {
		a := &Agent{}
		a.DisableStreaming() // must not panic
	})

	t.Run("nil options stays nil", func(t *testing.T) {
		a := &Agent{config: &Config{}}
		a.DisableStreaming()
		if a.config.Options != nil {
			t.Fatalf("expected Options to stay nil, got %#v", a.config.Options)
		}
	})

	t.Run("clears stream option", func(t *testing.T) {
		a := &Agent{config: &Config{Options: map[string]interface{}{"stream": true}}}
		a.DisableStreaming()
		v, ok := a.config.Options["stream"]
		if !ok || boolValue(v) {
			t.Fatalf("stream option not disabled: %#v", a.config.Options)
		}
	})

	t.Run("idempotent", func(t *testing.T) {
		a := &Agent{config: &Config{Options: map[string]interface{}{"stream": false}}}
		a.DisableStreaming()
		a.DisableStreaming()
		if boolValue(a.config.Options["stream"]) {
			t.Fatalf("stream option flapped back on: %#v", a.config.Options)
		}
	})

	t.Run("round trip with enable", func(t *testing.T) {
		a := &Agent{config: &Config{}}
		a.EnableStreaming()
		a.DisableStreaming()
		a.EnableStreaming()
		if !boolValue(a.config.Options["stream"]) {
			t.Fatalf("stream option not re-enabled: %#v", a.config.Options)
		}
	})
}

func TestWorkspacePathAloneDoesNotEnableSourceRecall(t *testing.T) {
	for _, mode := range []string{"", "disabled", "unknown"} {
		options := map[string]interface{}{"workspace_path": t.TempDir(), "context_project_memory": false}
		if mode != "" {
			options["context_workspace_mode"] = mode
		}
		m := newDefaultContextManager(&Config{Options: options}, nil)
		if m.Workspace != nil || m.Strategy.ShouldBuildWorkspace("search docs in main.go") {
			t.Fatalf("mode %q enabled source recall", mode)
		}
	}
}

func TestNewAgentWithLLM_DefersWorkspaceScanUntilBuild(t *testing.T) {
	tmpDir := t.TempDir()
	a := NewAgentWithLLM(&Config{
		Name:  "workspace-lazy-test",
		Model: "test-model",
		Options: map[string]interface{}{
			"workspace_path":         tmpDir,
			"context_workspace_mode": "broad",
		},
	}, nil, nil)
	if a == nil {
		t.Fatal("expected agent")
	}

	ctxMgr := a.GetContextManager()
	if ctxMgr == nil || ctxMgr.Workspace == nil {
		t.Fatal("expected workspace context builder")
	}

	file := filepath.Join(tmpDir, "main.go")
	if err := os.WriteFile(file, []byte("package demo\nfunc SearchDocs() {}\n"), 0644); err != nil {
		t.Fatalf("write file failed: %v", err)
	}

	ctx := ctxMgr.Workspace.Build("SearchDocs")
	if ctx == nil || ctx.Summary == "" {
		t.Fatalf("expected workspace context summary after lazy scan, got %+v", ctx)
	}
	found := false
	for _, gotFile := range ctx.Files {
		if strings.EqualFold(filepath.Clean(gotFile), filepath.Clean(file)) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected lazy scan to include %s, got %v", file, ctx.Files)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if ctx := ctxMgr.Workspace.Build("SearchDocs"); ctx != nil {
		t.Fatalf("agent retained stale scan: %+v", ctx)
	}
}

func TestWorkspaceRecallFollowsSourceFilters(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{
		".gitignore":        "generated/\n*.local.go\n",
		"src/.gitignore":    "!keep.local.go\n",
		"src/keep.local.go": "func Keep() {}",
		"src/drop.local.go": "func Drop() {}",
		".tmp/hidden.go":    "func Hidden() {}",
		"target/lib.go":     "func Target() {}",
		"generated/gen.go":  "func Generated() {}",
		"huge/.gitignore":   strings.Repeat("#", 1<<20),
		"huge/file.go":      "func Unchecked() {}",
	} {
		name = filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	query := ".tmp/hidden.go target/lib.go generated/gen.go huge/file.go src/drop.local.go src/keep.local.go"
	ctx, err := BuildWorkspaceRecall(dir, query, nil)
	if err != nil || ctx == nil || len(ctx.Files) != 1 || ctx.Files[0] != filepath.Join(dir, "src/keep.local.go") {
		t.Fatalf("unexpected recall %+v err=%v", ctx, err)
	}
}

func TestWorkspaceRecallSkipsSymlinks(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "generated")
	if err := os.Mkdir(src, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "file.go"), []byte("func Generated() {}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(src, filepath.Join(dir, "linked")); err != nil {
		t.Skipf("symlinks not available: %v", err)
	}
	if ctx, err := BuildWorkspaceRecall(dir, "linked/file.go", nil); err != nil || ctx != nil {
		t.Fatalf("symlink must not be read: %+v err=%v", ctx, err)
	}
}

func TestNewAgentWithLLM_AttachesProjectMemory(t *testing.T) {
	tmpDir := t.TempDir()
	a := NewAgentWithLLM(&Config{
		Name:  "project-memory-test",
		Model: "test-model",
		Options: map[string]interface{}{
			"workspace_path": tmpDir,
		},
	}, nil, nil)
	if a == nil {
		t.Fatal("expected agent")
	}
	ctxMgr := a.GetContextManager()
	if ctxMgr == nil || ctxMgr.ProjectMemory == nil {
		t.Fatal("expected project memory store attached from workspace_path")
	}

	// Disable path.
	disabled := NewAgentWithLLM(&Config{
		Name:  "project-memory-disabled",
		Model: "test-model",
		Options: map[string]interface{}{
			"workspace_path":         tmpDir,
			"context_project_memory": false,
		},
	}, nil, nil)
	if disabled == nil {
		t.Fatal("expected agent")
	}
	if disabled.GetContextManager() != nil && disabled.GetContextManager().ProjectMemory != nil {
		t.Fatal("expected project memory to be disabled")
	}
}
