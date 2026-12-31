package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeQueryFile(t *testing.T, dir, rel, content string) string {
	t.Helper()
	name := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestScanForQueryTargetsOnlyNamedLocalFiles(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "repo")
	src := strings.Repeat("// filler\n", 900) + "func SearchDocs() {}\n"
	want := writeQueryFile(t, dir, "src/search.go", src)
	writeQueryFile(t, dir, "main.go", src)
	writeQueryFile(t, dir, "src/search.py", "def SearchDocs(): pass")
	writeQueryFile(t, dir, "skip/search.go", src)
	writeQueryFile(t, dir, "src/large.go", src+"extra")
	writeQueryFile(t, parent, "outside.go", src)
	cfg := DefaultWorkspaceConfig()
	cfg.IncludePatterns, cfg.ExcludePatterns = []string{"*.go"}, []string{"skip/**"}
	cfg.MaxFileSize = int64(len(src))
	cfg.MaxChunkSize = 32
	query := "SearchDocs `src/search.go:901` src\\search.go src/search.py skip/search.go src/large.go ../outside.go"
	scan, err := NewScanner(cfg).ScanForQuery(dir, query, nil)
	if err != nil {
		t.Fatal(err)
	}
	if scan.TotalSize != int64(len(src)) || scan.FileCount != 1 || scan.Files[0] != want {
		t.Fatalf("unexpected read set: %v bytes=%d", scan.Files, scan.TotalSize)
	}
	ctx := BuildQueryContext(scan, query)
	if ctx == nil || len(ctx.Symbols) != 1 || ctx.Symbols[0].Line != 901 || ctx.Chunks[0].StartLine != 901 ||
		len(ctx.Chunks[0].Content) > 32 || ctx.References != nil {
		t.Fatalf("unexpected context: %+v", ctx)
	}
}

func TestScanForQueryBoundsReadsBeforeChunking(t *testing.T) {
	dir := t.TempDir()
	var query strings.Builder
	for i := range 20 {
		name := fmt.Sprintf("source%d.go", i)
		writeQueryFile(t, dir, name, strings.Repeat("func F() {}\n", 8000))
		query.WriteString(name + " ")
	}
	cfg := DefaultWorkspaceConfig()
	cfg.MaxChunkSize, cfg.ChunkOverlap = 1<<30, 1<<30
	scan, err := NewScanner(cfg).ScanForQuery(dir, query.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if scan.FileCount != 5 || scan.TotalSize != 5*64*1024 {
		t.Fatalf("unexpected file budget: files=%d bytes=%d", scan.FileCount, scan.TotalSize)
	}
	ctx := BuildQueryContext(scan, query.String())
	if len(ctx.Symbols) != 8 || len(ctx.Chunks) != 5 || ctx.References != nil {
		t.Fatalf("symbols=%d chunks=%d refs=%d", len(ctx.Symbols), len(ctx.Chunks), len(ctx.References))
	}
	for _, chunk := range ctx.Chunks {
		if chunk.ChunkSize > 4096 || len(chunk.Symbols) > 8 {
			t.Fatal("oversized chunk")
		}
	}
}

func TestScanForQueryNoRecursiveFallback(t *testing.T) {
	dir := t.TempDir()
	writeQueryFile(t, dir, "nested/search.go", "func SearchDocs() {}")
	writeQueryFile(t, dir, "other.go", "func SearchDocs() {}")
	scan, err := NewScanner(nil).ScanForQuery(dir, "SearchDocs", nil)
	if err != nil || scan.TotalSize != 0 || BuildQueryContext(scan, "SearchDocs") != nil {
		t.Fatalf("unrelated file read: %+v err=%v", scan, err)
	}
}
