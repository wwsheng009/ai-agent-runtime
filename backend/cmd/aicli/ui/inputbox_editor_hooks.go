package ui

import "io"

// LineEditorSnapshot captures the current editable line state for hooks.
type LineEditorSnapshot struct {
	Text        string
	Cursor      int
	Prompt      string
	HistoryPos  int
	PasteActive bool
	// Pastes stays in the local draft; UI events only need the visible text.
	Pastes *DraftPastes `json:"-"`
	// DisplayRows is the number of terminal rows currently occupied by the
	// editor viewport. ViewportStart is the first logical display row shown.
	// These fields let a fixed-bottom surface expose multiline state without
	// changing the submitted text contract.
	DisplayRows      int
	CursorDisplayRow int
	ViewportStart    int
	ViewportRows     int
	LogicalLine      int
	LogicalLines     int
}

// LineEditorReplacement describes a text replacement requested by a hook.
type LineEditorReplacement struct {
	Text   string
	Cursor int
}

type LineEditorRenderSnapshot struct {
	LastCursorRow int
	LastCursorCol int
	ViewportStart int
}

// LineEditorActionResult 描述一次动作键处理的结果。
type LineEditorActionResult struct {
	// Claimed 表示宿主认领该键（编辑器吞掉它，不再走原有语义）。
	Claimed bool
	// ExitEditor 表示宿主需要接管屏幕，编辑器以
	// ErrInteractiveInputTranscriptRequested 退出（例如全屏 transcript pager）。
	ExitEditor bool
	// Replacement 非空时改写当前行（例如把 [Image #N] 令牌插到光标处）。
	// 设置后编辑器同样视作已认领该键。
	Replacement *LineEditorReplacement
}

// LineEditorHooks lets the caller observe and intercept editor actions.
type LineEditorHooks struct {
	InitialText   string
	InitialCursor int
	InitialPastes *DraftPastes `json:"-"`
	// RedrawInitialText repaints a cached draft before the editor waits for the
	// next key. Fixed surfaces use this when a restarted composer inherits text
	// that may be present in state but no longer be present on screen.
	RedrawInitialText     bool
	OnChange              func(LineEditorSnapshot)
	OnBeforeRedraw        func(LineEditorSnapshot, LineEditorRenderSnapshot)
	OnBeforeTerminalWrite func(LineEditorSnapshot, LineEditorRenderSnapshot) string
	OnTerminalWrite       func(LineEditorSnapshot, LineEditorRenderSnapshot, io.Writer, string) bool
	// OnTerminalControl offers an editor-owned terminal mode sequence
	// (bracketed paste / focus change / cursor visibility) to the host before
	// the editor falls back to its raw writer. Returning true means the host
	// delivered the sequence through the unified terminal writer; returning
	// false keeps the legacy raw path (load-bearing for non-unified callers).
	OnTerminalControl func(sequence string) bool
	// OnTerminalText offers plain editor-owned text (the secret prompt label
	// and its trailing newline) to the host before the editor falls back to its
	// raw writer. Returning true means the host owns the bytes (the unified
	// presenter paints the prompt row itself); returning false keeps the raw
	// fallback, which stays load-bearing for non-unified callers.
	OnTerminalText func(text string) bool
	// A handled Tab with a zero replacement only displays completion status.
	// It must not clear the draft. OnSubmit may still explicitly clear it.
	OnComplete func(LineEditorSnapshot) (LineEditorReplacement, bool)
	OnNavigate func(LineEditorSnapshot, int) bool
	OnMove     func(LineEditorSnapshot, int) bool
	// OnTranscriptRequested may claim Ctrl+T for a host-level read-only
	// transcript overlay. Returning false preserves the editor's normal
	// transpose-character behavior, so non-chat editors are unchanged.
	OnTranscriptRequested func(LineEditorSnapshot) bool
	// Ctrl+G submits in the main composer and requests live steering in busy
	// capture. Neither option binds modified Enter chords.
	SubmitOnSteer   bool
	SteerOnShortcut bool
	// ActionForChord 把规范化 chord（如 "shift+tab"、"ctrl+t"）解析为已注册的
	// keymap 动作 id；nil 表示不启用动作路由。
	ActionForChord func(chord string) (string, bool)
	// OnActionKey 在按键解析出已注册动作时调用；返回结果见 LineEditorActionResult。
	OnActionKey func(snapshot LineEditorSnapshot, action string) LineEditorActionResult
	// OnClipboardTextEmpty 在 ctrl+v 读不到剪贴板文本时调用（典型场景：剪贴板里只有
	// 图片）。返回 Replacement 时编辑器改写当前行（例如插入 [Image #N] 令牌）；返回
	// 零值表示不处理，保持编辑器原有的静默行为（不打扰"剪贴板为空"的普通按键）。
	OnClipboardTextEmpty func(snapshot LineEditorSnapshot) LineEditorActionResult
	// OnPasteText 在插入任何一段粘贴文本之前调用（唯一粘贴入口：bracketed paste、
	// ctrl+v 文本、粘贴突发）。返回 Replacement 时编辑器**不插入**原文本，改用替换内容
	// ——例如把"整段粘贴就是一个或多个图片文件路径"换成 [Image #N] 令牌；返回零值表示按原样插入。
	OnPasteText func(text string, snapshot LineEditorSnapshot) LineEditorActionResult
	// CollapsePastedText 控制大段粘贴是否折叠为占位符（提交时仍发送全文）。
	// nil 表示使用默认行为（折叠）。
	CollapsePastedText *bool
	OnSubmit           func(LineEditorSnapshot) (LineEditorReplacement, bool)
	OnCancelPopup      func(LineEditorSnapshot) bool
	OnCancel           func(LineEditorSnapshot) bool
	// BusyDraftActive is evaluated at the keypress, since a turn can start or
	// finish during a main composer read. Never enable it for priority answers.
	BusyDraftActive func() bool
	// Busy drafts and interactive answers require explicit submission:
	// stream EOF is neither Ctrl+D nor confirmation of a partial line.
	RequireExplicitSubmit bool
	// MaxVisibleRows bounds the editor viewport. Zero preserves the legacy
	// unbounded rendering behavior used by transient prompts and tests.
	// ResolveMaxVisibleRows, when set, is evaluated for every snapshot and
	// redraw so terminal resize and bottom-surface context changes take effect
	// without restarting the editor.
	MaxVisibleRows        int
	ResolveMaxVisibleRows func() int
	// SuppressSubmitEcho skips the bare \r\n submit echo. Fixed-bottom surfaces
	// already own the prompt rows and repaint status themselves; emitting a raw
	// newline would corrupt the adjacent dynamic status line.
	SuppressSubmitEcho bool
}
