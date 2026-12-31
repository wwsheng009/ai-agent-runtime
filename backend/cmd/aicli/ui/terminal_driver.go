package ui

import (
	"os"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/render"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/style"
	"golang.org/x/term"
)

// TerminalCapabilities records the terminal features that are safe to use.
// The values are intentionally conservative; callers must keep a plain-output
// fallback for non-TTY, dumb terminals, and legacy Windows consoles.
type TerminalCapabilities struct {
	Interactive    bool
	ANSI           bool
	ScrollRegion   bool
	BracketedPaste bool
	TerminalTitle  bool
	VTProcessing   bool
	// SynchronizedOutput reports whether the terminal is expected to honor the
	// DEC 2026 synchronized-update mode (\x1b[?2026h / \x1b[?2026l). Codex wraps
	// every frame in this mode so a multi-step repaint applies atomically; we use
	// it the same way to remove tearing/flicker in the fixed-bottom surface.
	SynchronizedOutput bool
	Width              int
	Height             int
	TerminalName       string
	MultiplexerName    string
	// ColorEnabled / ColorDepth mirror style.ColorProfile for surface decisions.
	// Full profile resolution (hyperlinks, background) lives in style.DetectColorProfile.
	ColorEnabled bool
	ColorDepth   int // 0=none, 1=ansi16, 2=ansi256, 3=truecolor
	// Screen reports the console screen-buffer geometry when the host exposes
	// it (classic Windows conhost). Absolute cursor addressing (CUP) targets
	// buffer coordinates there, not the visible window, so the unified inline
	// renderer's row arithmetic is only valid when the window origin is (0,0)
	// and the buffer width equals the window width.
	//
	// On Unix, only the visible dimensions are known (Supported=false).
	// ConPTY normally reports a buffer that matches its visible window.
	Screen ScreenGeometry
}

// ScreenGeometry is the console screen-buffer geometry reported by the host.
type ScreenGeometry struct {
	// Supported is true only when the host answered a screen-buffer query.
	Supported bool
	// WindowOriginRow is the 0-based buffer row at the top of the visible
	// window. Non-zero means the user scrolled the console (or output pushed
	// the view), so absolute row writes land at buffer rows, not screen rows.
	WindowOriginRow int
	// WindowWidth/Height are the visible window dimensions in cells.
	WindowWidth  int
	WindowHeight int
	// BufferWidth/Height are the scrollback buffer dimensions, which can be
	// larger than the visible window.
	BufferWidth  int
	BufferHeight int
}

// AbsoluteRowsReliable reports whether CUP row addressing matches the visible
// window. False means an inline repaint may target a different physical row
// than the layout intended (the classic conhost "content jumps / duplicates
// after resize" failure). Callers should surface a diagnostic and prefer
// relative or alternate-screen output.
func (g ScreenGeometry) AbsoluteRowsReliable() bool {
	if !g.Supported {
		return true
	}
	// CUP with a row-only clamp is safe when the window starts at buffer row 0
	// and the buffer is no wider than the window. A wider buffer means wrapped
	// rows land beyond the visible columns; a scrolled window means row N is
	// not the Nth visible row.
	return g.WindowOriginRow == 0 &&
		g.BufferWidth > 0 && g.WindowWidth > 0 && g.BufferWidth == g.WindowWidth
}

// TerminalDriver owns low-level terminal capability detection for aicli UI.
type TerminalDriver struct {
	stdin  *os.File
	stdout *os.File
	caps   TerminalCapabilities
}

// One raw probe supplies both the visible size and any host buffer metadata.
var driverSizeProbe = platformScreenGeometry

// EnsureConsoleUTF8Output 在任何输出发生前调用一次，确保无 VT 的 Windows
// 控制台（如 Win7 conhost）按 UTF-8 解码程序输出，避免中文显示为乱码。
// 支持 VT 的控制台、管道/文件重定向、非 Windows 平台均为空操作。
// 返回值：仅在确实切换过代码页时非 nil；调用者应 defer 它在进程正常
// 退出时恢复原代码页，避免污染同一 console 上后续命令的显示。
func EnsureConsoleUTF8Output() (restore func()) {
	return platformEnsureConsoleUTF8Output(os.Stdout)
}

func NewTerminalDriver(stdin, stdout *os.File) *TerminalDriver {
	d := &TerminalDriver{
		stdin:  stdin,
		stdout: stdout,
	}
	d.RefreshCapabilities()
	return d
}

func (d *TerminalDriver) RefreshCapabilities() TerminalCapabilities {
	if d == nil {
		return TerminalCapabilities{Width: 80, Height: 24}
	}
	stdinFD, stdoutFD := -1, -1
	if d.stdin != nil {
		stdinFD = int(d.stdin.Fd())
	}
	if d.stdout != nil {
		stdoutFD = int(d.stdout.Fd())
	}

	width, height := 80, 24
	var screen ScreenGeometry
	if w, h, err := d.ProbeSize(); err == nil && w > 0 && h > 0 {
		width, height = w, h
		screen = d.caps.Screen
	}

	interactive := stdinFD >= 0 && stdoutFD >= 0 && term.IsTerminal(stdinFD) && term.IsTerminal(stdoutFD)
	ansi := interactive && platformTerminalSupportsANSI(d.stdout)
	vt := false
	if ansi {
		vt = platformEnableVirtualTerminalProcessing(d.stdout)
		ansi = ansi && vt
	}

	detectOpts := style.DetectOptions{
		Interactive:   interactive,
		ANSICapable:   ansi,
		ColorOverride: "auto",
		DepthOverride: "auto",
	}
	// Capability refresh only needs depth/enabled; live OSC is deferred to
	// ColorProfile() so stdin is not queried on every size refresh.
	profile := style.DetectColorProfile(detectOpts)

	d.caps = TerminalCapabilities{
		Interactive:    interactive,
		ANSI:           ansi,
		ScrollRegion:   ansi,
		BracketedPaste: ansi,
		TerminalTitle:  ansi,
		VTProcessing:   vt,
		// Synchronized output needs both ANSI parsing and VT processing enabled.
		// Unsupported terminals silently ignore the unknown DEC private mode, so
		// this stays safe; a hard opt-out lives in the write-lock env kill switch.
		SynchronizedOutput: ansi && vt,
		Width:              width,
		Height:             height,
		Screen:             screen,
		TerminalName:       firstNonEmptyEnv("WT_SESSION", "TERM_PROGRAM", "TERM"),
		MultiplexerName:    firstNonEmptyEnv("ZELLIJ", "TMUX"),
		ColorEnabled:       profile.Enabled,
		ColorDepth:         int(profile.Depth),
	}
	return d.caps
}

// ColorProfile returns the structured color profile for this driver.
// On interactive ANSI terminals, attaches a process-once bounded OSC 10/11
// probe so DefaultFG/BG and background luminance can be resolved when env
// offline defaults are absent.
func (d *TerminalDriver) ColorProfile() style.ColorProfile {
	caps := d.Capabilities()
	opts := style.DetectOptions{
		Interactive:   caps.Interactive,
		ANSICapable:   caps.ANSI,
		ColorOverride: "auto",
		DepthOverride: "auto",
	}
	if caps.Interactive && caps.ANSI {
		opts.OSCProbe = LiveOSCProbe()
	}
	return style.DetectColorProfile(opts)
}

// ColorDepthName returns a stable label for diagnostics.
func ColorDepthName(depth int) string {
	switch render.ColorDepth(depth) {
	case render.ColorTrueColor:
		return "truecolor"
	case render.ColorANSI256:
		return "ansi256"
	case render.ColorANSI16:
		return "ansi16"
	default:
		return "none"
	}
}

func (d *TerminalDriver) Capabilities() TerminalCapabilities {
	if d == nil {
		return TerminalCapabilities{Width: 80, Height: 24}
	}
	return d.caps
}

// ProbeSize 探测成功后把尺寸写入能力缓存并发布到进程级尺寸备忘；失败返回错误且不改写
// 缓存。调用方：Terminal.updateSize/RefreshSize、surface 尺寸刷新。
func (d *TerminalDriver) ProbeSize() (width, height int, err error) {
	if d == nil || d.stdout == nil {
		return 0, 0, nil
	}
	screen, err := driverSizeProbe(int(d.stdout.Fd()))
	width, height = screen.WindowWidth, screen.WindowHeight
	if err != nil || width <= 0 || height <= 0 {
		return 0, 0, err
	}
	d.caps.Width = width
	d.caps.Height = height
	d.caps.Screen = screen
	publishProcessTerminalSize(width, height)
	return width, height, nil
}

// Size 读取最近一次探测的能力缓存，不再发起 syscall（P1-2b 单探针收敛）。
// 需要最新尺寸的调用方必须显式走 ProbeSize；展示宽度调用点走
// GetTerminalWidth/Height 的进程级缓存转发。
func (d *TerminalDriver) Size() (width, height int, err error) {
	if d == nil {
		return 80, 24, nil
	}
	caps := d.Capabilities()
	if caps.Width <= 0 {
		caps.Width = 80
	}
	if caps.Height <= 0 {
		caps.Height = 24
	}
	return caps.Width, caps.Height, nil
}

func (d *TerminalDriver) IsInteractive() bool {
	return d != nil && d.caps.Interactive
}

func (d *TerminalDriver) SupportsANSI() bool {
	return d != nil && d.caps.ANSI
}

func firstNonEmptyEnv(names ...string) string {
	for _, name := range names {
		if value := os.Getenv(name); value != "" {
			return value
		}
	}
	return ""
}
