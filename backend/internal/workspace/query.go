package workspace

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Chat budgets are independent of the (potentially very large) index settings.
// Cap reads, not just the number of results returned after indexing.
const (
	queryMaxBytes      = 4096
	queryMaxCandidates = 16
	queryMaxRootNames  = 128
	queryMaxFileBytes  = 64 << 10
	queryMaxChunkBytes = 4096
)

var lineSuffix = regexp.MustCompile(`:\d+(?::\d+)?$`)

// ScanForQuery never walks the workspace. Named paths are resolved directly;
// otherwise only a bounded set of matching root names and entry points is tried.
func (s *Scanner) ScanForQuery(dir, query string, ignored func(*os.Root, string) bool) (*ScanResult, error) {
	result := &ScanResult{Path: dir}
	query = queryPrefix(query, queryMaxBytes)
	if strings.TrimSpace(query) == "" {
		return result, nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	files, terms := s.queryCandidates(root, query)
	limits := DefaultContextBuilderConfig()
	reads := 0
	for _, file := range files {
		if reads >= limits.MaxFiles {
			break
		}
		rel := file.name
		if !filepath.IsLocal(rel) || strings.Count(filepath.ToSlash(rel), "/") > 16 ||
			strings.HasPrefix(filepath.Base(rel), ".") || !s.isCodeFile(rel) || s.shouldIgnore(rel) {
			continue
		}
		if ignored != nil && ignored(root, rel) {
			continue
		}
		info, err := root.Lstat(rel)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 ||
			(s.config.MaxFileSize > 0 && info.Size() > s.config.MaxFileSize) {
			continue
		}
		reads++
		data, err := readQueryFile(root, rel, info.Size())
		result.TotalSize += int64(len(data))
		if err != nil || len(data) == 0 || bytes.IndexByte(data, 0) >= 0 {
			continue
		}
		name := filepath.Join(dir, rel)
		chunk := s.queryChunk(name, string(data), terms, file.requireHit, limits.MaxSymbols)
		if chunk.Content != "" {
			result.Files = append(result.Files, name)
			result.CodeChunks = append(result.CodeChunks, chunk)
			result.FileCount++
		}
	}
	return result, nil
}

func readQueryFile(root *os.Root, rel string, size int64) ([]byte, error) {
	file, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data := make([]byte, min(size, queryMaxFileBytes))
	n, err := io.ReadFull(file, data)
	return data[:n], err
}

type queryFile struct {
	name       string
	requireHit bool
}

func (s *Scanner) queryCandidates(root *os.Root, query string) ([]queryFile, []string) {
	var files []queryFile
	var terms []string
	explicit := false
	for word := range strings.FieldsFuncSeq(query, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(`./\_-:`, r)
	}) {
		word = strings.TrimRight(word, ".:")
		name := lineSuffix.ReplaceAllString(strings.ReplaceAll(word, `\`, "/"), "")
		if filepath.Ext(name) != "" && (DetectLanguage(name) != LangUnknown || s.isCodeFile(name)) {
			explicit = true
			name = filepath.Clean(name)
			if filepath.IsAbs(name) {
				rel, err := filepath.Rel(root.Name(), name)
				if err != nil {
					continue
				}
				name = rel
			}
			candidate := queryFile{name: name}
			if len(files) < queryMaxCandidates && !slices.Contains(files, candidate) {
				files = append(files, candidate)
			}
		} else if len(word) >= 3 && len(terms) < 16 && !strings.ContainsAny(word, `./\:`) {
			terms = append(terms, strings.ToLower(word))
		}
	}
	if explicit || len(terms) == 0 {
		return files, terms
	}

	// ReadDir(n), unlike os.ReadDir or WalkDir, does not materialize a wide
	// directory. Prefer name matches over conventional entry points.
	dir, err := root.Open(".")
	if err != nil {
		return nil, terms
	}
	defer dir.Close()
	entries, _ := dir.ReadDir(queryMaxRootNames)
	var fallback []queryFile
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !s.isCodeFile(name) {
			continue
		}
		stem := strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
		if slices.ContainsFunc(terms, func(term string) bool { return strings.Contains(stem, term) }) {
			files = append(files, queryFile{name: name})
		} else if stem == "main" || stem == "index" {
			fallback = append(fallback, queryFile{name: name, requireHit: true})
		}
	}
	files = append(files, fallback...)
	return files[:min(len(files), queryMaxCandidates)], terms
}

func queryPrefix(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

// Keep at most one excerpt per file. Locate a matching line before extracting
// symbols, so neither tiny lines nor large overlap settings multiply the work.
func (s *Scanner) queryChunk(name, text string, terms []string, requireHit bool, maxSymbols int) CodeChunk {
	start := 1
	if len(terms) > 0 {
		lower := strings.ToLower(text)
		hit, longest := -1, 0
		for _, term := range terms {
			if len(term) > longest {
				if pos := strings.Index(lower, term); pos >= 0 {
					hit, longest = pos, len(term)
				}
			}
		}
		if hit < 0 && requireHit {
			return CodeChunk{}
		}
		if hit >= 0 {
			// Lowercasing may change byte offsets, but not line numbers.
			start += strings.Count(lower[:hit], "\n")
			for i := 1; i < start; i++ {
				_, text, _ = strings.Cut(text, "\n")
			}
		}
	}
	limit := queryMaxChunkBytes
	if n := s.config.MaxChunkSize; n > 0 {
		limit = min(limit, n)
	}
	content := strings.Clone(strings.TrimRight(queryPrefix(text, limit), "\r\n"))
	lang := DetectLanguage(name)
	var symbols []Symbol
	if extractor := s.symbolExtractors[lang]; extractor != nil {
		found, _ := extractor.ExtractSymbols(content, name)
		for _, symbol := range found {
			if len(symbol.Name) > 128 {
				continue
			}
			symbol.Line += start - 1
			if symbol.LineEnd > 0 {
				symbol.LineEnd += start - 1
			}
			symbols = append(symbols, symbol)
			if len(symbols) >= maxSymbols {
				break
			}
		}
	}
	return CodeChunk{
		FilePath: name, Language: lang, Content: content, ChunkSize: len(content),
		StartLine: start, EndLine: start + strings.Count(content, "\n"),
		Symbols: symbols, SymbolCount: len(symbols),
	}
}

// BuildQueryContext projects the already-selected excerpts. Chat consumers
// do not use references, so do not construct a SymbolIndex or ReferenceGraph.
func BuildQueryContext(scan *ScanResult, query string) *WorkspaceContext {
	if scan == nil || len(scan.CodeChunks) == 0 {
		return nil
	}
	cfg := DefaultContextBuilderConfig()
	ctx := &WorkspaceContext{Query: strings.Clone(queryPrefix(query, queryMaxBytes))}
	for _, chunk := range scan.CodeChunks[:min(len(scan.CodeChunks), cfg.MaxFiles, cfg.MaxChunks)] {
		ctx.Files = append(ctx.Files, chunk.FilePath)
		ctx.Chunks = append(ctx.Chunks, chunk)
		for _, sym := range chunk.Symbols {
			if len(ctx.Symbols) >= cfg.MaxSymbols {
				break
			}
			ctx.Symbols = append(ctx.Symbols, SymbolInfo{
				Name: sym.Name, Type: sym.Type, Language: sym.Language,
				File: sym.File, Line: sym.Line, LineEnd: sym.LineEnd,
			})
		}
	}
	ctx.Summary = buildWorkspaceSummary(ctx)
	return ctx
}
