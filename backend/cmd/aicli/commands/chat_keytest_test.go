package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
)

func TestStructuredKeytestCommandControlsLocalDiagnosticLog(t *testing.T) {
	t.Chdir(t.TempDir())
	_, _ = setChatKeyTest(false, false)
	t.Cleanup(func() {
		_, _ = setChatKeyTest(false, false)
	})

	result := executeStructuredKeytestCommand(nil, "/keytest clear")
	text := ui.RenderDocumentPlain(result.Document())
	if !strings.Contains(text, "按键诊断已清空并开启") {
		t.Fatalf("unexpected enable result: %q", text)
	}
	logPath := filepath.Join(".", "aicli-keytest.log")
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("keytest log was not created: %v", err)
	}

	// The legacy dispatcher must be able to turn off the same diagnostic.
	text = captureStdout(t, func() {
		if handleCommand(&ChatSession{}, "/keytest off", true) {
			t.Fatal("/keytest off should not exit chat")
		}
	})
	if !strings.Contains(text, "按键诊断已关闭") {
		t.Fatalf("unexpected disable result: %q", text)
	}
}
