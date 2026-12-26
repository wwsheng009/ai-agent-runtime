package useragent

import (
	"fmt"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"

	"golang.org/x/net/http/httpguts"
)

var codexVersionPattern = regexp.MustCompile(`^\d+\.\d+\.\d+(?:-[A-Za-z0-9.-]+)?(?:\+[A-Za-z0-9.-]+)?$`)

func ValidCodexVersion(version string) bool {
	return codexVersionPattern.MatchString(strings.TrimSpace(version))
}

// Don't reopen the Windows registry on every model request.
var currentOSVersion = sync.OnceValue(hostOSVersion)

// CodexUserAgentContext contains the host details used by Codex-style
// User-Agent values.
type CodexUserAgentContext struct {
	OS           string `json:"os"`
	OSVersion    string `json:"os_version"`
	Architecture string `json:"architecture"`
	Terminal     string `json:"terminal"`
}

// CurrentCodexUserAgentContext returns the current host details used by the
// Codex User-Agent generator.
func CurrentCodexUserAgentContext() CodexUserAgentContext {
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
	if terminal == "" || !httpguts.ValidHeaderFieldValue(terminal) {
		terminal = "unknown"
	}
	return CodexUserAgentContext{
		OS:           runtime.GOOS,
		OSVersion:    currentOSVersion(),
		Architecture: architecture(runtime.GOARCH),
		Terminal:     terminal,
	}
}

// BuildCodexUserAgent creates the explicit Codex CLI User-Agent form used by
// the model capability contract. An invalid version produces no User-Agent.
func BuildCodexUserAgent(version string, context CodexUserAgentContext) string {
	version = strings.TrimSpace(version)
	if !ValidCodexVersion(version) {
		return ""
	}
	osName := hostField(context.OS)
	switch osName {
	case "windows":
		osName = "Windows"
	case "darwin":
		osName = "macOS"
	case "linux":
		osName = "Linux"
	}
	return fmt.Sprintf("codex_cli_rs/%s (%s %s; %s; %s)", version, osName,
		hostField(context.OSVersion), hostField(context.Architecture), hostField(context.Terminal))
}

func hostField(value string) string {
	if value = strings.TrimSpace(value); value == "" || !httpguts.ValidHeaderFieldValue(value) {
		return "unknown"
	}
	return value
}

func architecture(value string) string {
	switch value {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	default:
		return value
	}
}
