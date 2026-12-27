package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
)

var chatKeyTestState struct {
	sync.Mutex
	file *os.File
	path string
}

func setChatKeyTest(enabled bool, clear bool) (string, error) {
	chatKeyTestState.Lock()
	defer chatKeyTestState.Unlock()

	if !enabled {
		ui.SetInteractiveInputDebugHook(nil)
		if chatKeyTestState.file != nil {
			_ = chatKeyTestState.file.Close()
			chatKeyTestState.file = nil
		}
		path := chatKeyTestState.path
		chatKeyTestState.path = ""
		return path, nil
	}

	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	path := filepath.Join(cwd, "aicli-keytest.log")
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if clear {
		flags |= os.O_TRUNC
	}
	file, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return "", err
	}
	if chatKeyTestState.file != nil {
		_ = chatKeyTestState.file.Close()
	}
	chatKeyTestState.file = file
	chatKeyTestState.path = path
	ui.SetInteractiveInputDebugHook(func(format string, args ...any) {
		chatKeyTestState.Lock()
		defer chatKeyTestState.Unlock()
		if chatKeyTestState.file != file {
			return
		}
		_, _ = fmt.Fprintf(file, "%s ", time.Now().Format(time.RFC3339Nano))
		_, _ = fmt.Fprintf(file, format, args...)
	})
	return path, nil
}

func executeStructuredKeytestCommand(_ *ChatSession, command string) CommandResult {
	argument := strings.ToLower(strings.TrimSpace(extractCommandArgument(command)))
	switch argument {
	case "", "on":
		path, err := setChatKeyTest(true, argument == "")
		if err != nil {
			return commandTextResult(fmt.Sprintf("按键诊断开启失败：%v", err))
		}
		return commandTextResult(fmt.Sprintf(
			"按键诊断已开启：%s\n按 Ctrl+G 后查看日志中是否出现 Steer。诊断会记录输入字符，请勿输入敏感信息，完成后输入 /keytest off。",
			path,
		))
	case "clear":
		path, err := setChatKeyTest(true, true)
		if err != nil {
			return commandTextResult(fmt.Sprintf("按键诊断清理失败：%v", err))
		}
		return commandTextResult("按键诊断已清空并开启：" + path + "\n诊断会记录输入字符，请勿输入敏感信息，完成后输入 /keytest off。")
	case "off":
		path, _ := setChatKeyTest(false, false)
		if path == "" {
			return commandTextResult("按键诊断当前未开启")
		}
		return commandTextResult("按键诊断已关闭：" + path)
	default:
		return commandTextResult("错误: /keytest 仅支持空参数、on、off 或 clear\n用法: /keytest [on|off|clear]")
	}
}
