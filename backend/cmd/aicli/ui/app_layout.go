package ui

import (
	"slices"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/render"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/scene"
)

// AppLayout is the pure Phase 2 layout result. It is intentionally terminal
// agnostic: no ANSI bytes, front buffer, terminal cursor, or effect progress
// appear here. Presenter/TerminalSession will later turn it into a frame plan.
type AppLayout struct {
	Revision         uint64
	LayoutGeneration uint64
	Geometry         GeometryState
	Lease            LeaseState
	Transcript       []scene.LayoutRow
	Active           ActiveCellState
	ActiveBand       ActiveBandProjection
	Bottom           BottomPaneLayout
}

// BottomPaneLayout records deterministic row allocation and cursor intent for
// the bottom overlay. State is copied so layout consumers cannot mutate the
// AppState snapshot from which this result was derived.
type BottomPaneLayout struct {
	State BottomPaneState
	// StatusRows 是物理预留口径（G12/D1）：状态行恒预留 1 行（row plan /
	// surface 同式 1+sessionStatus），与 StatusModel 是否空白无关；可见性
	// 由 statusVisibleRowCount（blank/nil 时为 0）单独表达。
	StatusRows           int
	DynamicStatusRows    int
	PromptNoticeRows     int
	ActiveBandRows       int
	PromptRows           int
	PopupRows            int
	VisiblePopupLines    []string
	PromptTotalRows      int
	PromptViewportStart  int
	VisiblePromptLines   []string
	RowPlan              BottomPaneRowPlan
	CursorFocus          BottomFocus
	LegacyBandProjection bool
}

// LayoutAppState derives semantic transcript rows and bottom-pane allocation
// from one immutable AppState snapshot. It must remain free of terminal I/O,
// live surface reads, effects, timers, and mutable global state.
//
// Before the primary-renderer cutover, a legacy ActiveBand facade input wins so
// AppState shadow frames retain existing visual parity. Unified production sets
// SemanticActiveCellProjection, which makes the mutable Scene/AppState cell the
// exclusive band source. In either mode Layout never overlays both bodies.
func LayoutAppState(state AppState) AppLayout {
	parts := layoutAppStateParts(state)
	return appLayoutFromParts(state, parts, state.Transcript.LayoutRows(state.Geometry.Generation))
}

// appLayoutParts 是 AppLayout 中与 transcript 行无关的部分（active band、
// bottom pane、几何/租约经 state 透传）。窗口化帧合成（T8b-3）与全量路径共用
// 它：逐帧画面只需要尾部窗口的 transcript 行，不能为了拿到 bottom 布局而先
// 物化全量 LayoutRows。
type appLayoutParts struct {
	activeBand ActiveBandProjection
	legacyBand bool
	bottom     appBottomPaneLayout
}

func layoutAppStateParts(state AppState) appLayoutParts {
	activeBand := ProjectActiveCellBandWithTheme(state.Active, state.Geometry, state.Theme)
	legacyBand := !state.SemanticActiveCellProjection && hasLegacyActiveBand(state.Bottom)
	bottom := layoutBottomPane(state, activeBand, legacyBand)
	return appLayoutParts{activeBand: activeBand, legacyBand: legacyBand, bottom: bottom}
}

func appLayoutFromParts(state AppState, parts appLayoutParts, transcriptRows []scene.LayoutRow) AppLayout {
	activeBand := parts.activeBand
	legacyBand := parts.legacyBand
	bottom := parts.bottom
	layout := AppLayout{
		Revision:         state.Revision,
		LayoutGeneration: state.Geometry.Generation,
		Geometry:         state.Geometry,
		Lease:            state.Lease,
		Transcript:       transcriptRows,
		Active:           state.Active,
		ActiveBand:       activeBand.Clone(),
		Bottom: BottomPaneLayout{
			State:                bottom.State,
			StatusRows:           bottom.StatusRows,
			DynamicStatusRows:    bottom.DynamicStatusRows,
			PromptNoticeRows:     bottom.PromptNoticeRows,
			ActiveBandRows:       bottom.ActiveBandRows,
			PromptRows:           bottom.PromptRows,
			PopupRows:            bottom.PopupRows,
			VisiblePopupLines:    bottom.VisiblePopupLines,
			PromptTotalRows:      bottom.PromptTotalRows,
			PromptViewportStart:  bottom.PromptViewportStart,
			VisiblePromptLines:   bottom.VisiblePromptLines,
			RowPlan:              bottom.RowPlan,
			CursorFocus:          bottom.CursorFocus,
			LegacyBandProjection: legacyBand,
		},
	}
	return layout
}

type appBottomPaneLayout struct {
	State               BottomPaneState
	StatusRows          int
	DynamicStatusRows   int
	PromptNoticeRows    int
	ActiveBandRows      int
	PromptRows          int
	PopupRows           int
	VisiblePopupLines   []string
	PromptTotalRows     int
	PromptViewportStart int
	VisiblePromptLines  []string
	RowPlan             BottomPaneRowPlan
	CursorFocus         BottomFocus
}

func hasLegacyActiveBand(bottom BottomPaneState) bool {
	return len(bottom.ActiveBandLines) > 0 || len(bottom.ActiveBandStyled) > 0
}

// blockedUserEchoWindow keeps the ordering barrier and only the user cells
// that could fit below it. The primary terminal snapshot can thus leave all
// delivered history behind, including on each subsequent stream delta.
func blockedUserEchoWindow(state AppState) []scene.TranscriptCell {
	if !state.SemanticActiveCellProjection || state.Active.Phase != ActiveCellMutable || state.Active.CellID == 0 {
		return nil
	}
	cells := state.Transcript.Cells
	budget := ActiveBandRows(state.Geometry.Height)
	var window []scene.TranscriptCell
	for i := len(cells) - 1; i >= 0; i-- {
		cell := &cells[i]
		if cell.ID == state.Active.CellID {
			if cell.Phase != scene.CellMutable || len(window) == 0 {
				return nil
			}
			window = append(window, *cell)
			slices.Reverse(window)
			return window
		}
		if cell.Kind == scene.KindUser && cell.Phase == scene.CellCommitted && len(window) < budget {
			window = append(window, *cell)
		}
	}
	return nil
}

// A user message submitted during streaming cannot enter native scrollback
// ahead of the mutable cell. Show its normal rows in the rewritable pane
// until that barrier clears. Never add them to the active source/range.
func appendBlockedUserEchoes(lines []render.Line, state AppState) []render.Line {
	window := blockedUserEchoWindow(state)
	if len(window) == 0 {
		return lines
	}
	users := window[1:]
	// Leave room for the stream even when a large batch is forwarded.
	budget := ActiveBandRows(state.Geometry.Height)
	limit := max(budget/2, budget-len(lines))
	rows := layoutTranscriptTailScreenRowsWindowed(users, nil, state.Geometry.Generation, state.Geometry.Width, limit, 0, state.Theme)
	byID := transcriptWindowCellsByID(users, 0, len(users))
	for _, row := range rows {
		lines = append(lines, appTranscriptRenderLine(row, byID))
	}
	return lines
}

func layoutBottomPane(state AppState, activeBand ActiveBandProjection, legacyBand bool) appBottomPaneLayout {
	bottomSource := state.Bottom
	if state.SemanticActiveCellProjection || (!legacyBand && activeBand.Valid()) {
		bottomSource.ActiveBandLines = nil
		bottomSource.ActiveBandStyled = cloneRenderLines(activeBand.Lines)
		bottomSource.ActiveBandStyled = appendBlockedUserEchoes(bottomSource.ActiveBandStyled, state)
	}
	bottom := DeriveBottomPaneState(bottomSource, state.Geometry)
	policy := BottomPanePolicyForGeometry(bottom, state.Geometry)
	return appBottomPaneLayout{
		State: bottom,
		// 物理预留口径（G12/D1）：恒 1 行 + 会话状态行；与
		// bottomPaneReservedRowCount / fixed_bottom_surface 的 1+sessionStatus 对齐。
		StatusRows:          1 + bottom.sessionStatusVisibleRowCount(),
		DynamicStatusRows:   bottom.dynamicStatusVisibleRowCount(),
		PromptNoticeRows:    bottom.promptNoticeVisibleRowCount(),
		ActiveBandRows:      bottom.activeBandLayoutRowCount(),
		PromptRows:          bottom.promptVisibleRowCount(),
		PopupRows:           bottom.popupVisibleRowCount(state.Geometry.Height),
		VisiblePopupLines:   bottom.VisiblePopupLines(state.Geometry.Height),
		PromptTotalRows:     bottom.PromptTotalRows,
		PromptViewportStart: bottom.PromptViewportStart,
		VisiblePromptLines:  visiblePromptInputLinesFromDerived(bottom, policy),
		RowPlan:             LayoutBottomPaneRows(bottom, state.Geometry),
		CursorFocus:         bottom.Focus,
	}
}
