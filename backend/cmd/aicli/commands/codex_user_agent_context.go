package commands

import (
	"os"
	"runtime"
	"strings"
)

type codexUserAgentContext struct {
	OS           string `json:"os"`
	OSVersion    string `json:"os_version"`
	Architecture string `json:"architecture"`
	Terminal     string `json:"terminal"`
}

func currentCodexUserAgentContext() codexUserAgentContext {
	terminal := strings.TrimSpace(os.Getenv("TERM_PROGRAM"))
	if terminal != "" {
		if version := strings.TrimSpace(os.Getenv("TERM_PROGRAM_VERSION")); version != "" {
			terminal += "/" + version
		}
	}
	if terminal == "" && os.Getenv("WT_SESSION") != "" {
		terminal = "WindowsTerminal"
	}
	if terminal == "" {
		terminal = strings.TrimSpace(os.Getenv("TERM"))
	}
	if terminal == "" {
		terminal = "unknown"
	}
	return codexUserAgentContext{
		OS: runtime.GOOS, OSVersion: codexHostOSVersion(),
		Architecture: codexUserAgentArchitecture(runtime.GOARCH), Terminal: terminal,
	}
}

func codexUserAgentArchitecture(value string) string {
	switch value {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	default:
		return value
	}
}
