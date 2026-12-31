package ui

import (
	"strings"
	"testing"

	uidiff "github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/diff"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/render"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/scene"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/style"
)

func TestTranscriptDiffRowsShareOnlyReadOnlySpans(t *testing.T) {
	cell := scene.TranscriptCell{
		Kind:         scene.KindSupplement,
		Presentation: scene.TranscriptPresentation{Kind: scene.PresentationDiffSupplement},
		Source:       "--- a/share.go\n+++ b/share.go\n@@ -1 +1 @@\n-x\n+y\n",
	}
	theme := diffLabelTestTheme(t)
	opts := uidiff.DefaultRenderOptions(100, theme)
	rows := structuredTranscriptScreenRows(cell, 100, theme)
	view := uidiff.RenderTextView(cell.Source, opts)
	owned := uidiff.RenderText(cell.Source, opts)
	if len(rows) < 4 || len(view.Blocks) != 1 || len(view.Blocks[0].Lines) != len(rows) {
		t.Fatalf("unexpected diff layout: %d rows, %d blocks", len(rows), len(view.Blocks))
	}
	for i, row := range rows {
		spans := row.RenderLine.Spans
		if len(spans) == 0 || &spans[0] != &view.Blocks[0].Lines[i].Spans[0] {
			t.Fatalf("row %d: expected to reuse immutable spans", i)
		}
		before := spans[0]
		owned.Blocks[0].Lines[i].Spans[0].Text = "mutated"
		if spans[0] != before {
			t.Fatalf("row %d: mutable diff document corrupted shared row", i)
		}
	}
}

func TestTranscriptDocumentRowsDetached(t *testing.T) {
	for _, width := range []int{5, 80} {
		doc := render.LinesDoc(render.Line{Spans: []render.Span{
			{Text: "hello world", Style: render.Style{Bold: true}, Link: "https://example.org"},
		}})
		cell := scene.TranscriptCell{ID: 1, Presentation: scene.TranscriptPresentation{
			Kind: scene.PresentationDocument, Document: doc,
		}}
		rows := structuredTranscriptScreenRows(cell, width, style.ThemeContext{})
		if len(rows) == 0 || len(rows[0].RenderLine.Spans) == 0 {
			t.Fatalf("width %d: missing rows", width)
		}
		span := &rows[0].RenderLine.Spans[0]
		if !span.Style.Bold || span.Link != "https://example.org" {
			t.Fatalf("width %d: style or link lost: %+v", width, span)
		}
		span.Text = "changed"
		if doc.Blocks[0].Lines[0].Spans[0].Text != "hello world" {
			t.Fatalf("width %d: row aliases scene document", width)
		}
	}
}

// Isolate the physical-row cache miss with a warm document cache. This
// happens when rebuilding transcript layout after the row cache is trimmed.
func BenchmarkTranscriptLayoutProjection(b *testing.B) {
	doc := render.Document{Blocks: []render.Block{{Lines: make([]render.Line, 400)}}}
	for i := range doc.Blocks[0].Lines {
		doc.Blocks[0].Lines[i].Spans = []render.Span{
			{Text: "value", Style: render.Style{Bold: true}}, {Text: " := "}, {Text: "true"},
		}
	}
	cells := []struct {
		name string
		cell scene.TranscriptCell
	}{
		{"document", scene.TranscriptCell{Presentation: scene.TranscriptPresentation{
			Kind: scene.PresentationDocument, Document: doc,
		}}},
		{"diff", scene.TranscriptCell{
			Kind:         scene.KindSupplement,
			Presentation: scene.TranscriptPresentation{Kind: scene.PresentationDiffSupplement},
			Source: "--- a/app.go\n+++ b/app.go\n@@ -1,200 +1,200 @@\n" +
				strings.Repeat("-value := false\n+value := true\n", 200),
		}},
	}
	for _, tc := range cells {
		b.Run(tc.name, func(b *testing.B) {
			theme := style.ThemeContext{}
			if n := len(structuredTranscriptScreenRows(tc.cell, 120, theme)); n < 400 {
				b.Fatalf("expected at least 400 rows, got %d", n)
			}
			b.ReportAllocs()
			for b.Loop() {
				structuredTranscriptScreenRows(tc.cell, 120, theme)
			}
		})
	}
}
