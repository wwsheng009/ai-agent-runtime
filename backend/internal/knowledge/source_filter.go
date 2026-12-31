package knowledge

import (
	"bytes"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// SourceFileFilter is scoped to one chat query and one root. Unlike an index
// job, a chat must not read arbitrary amounts of ignore data or recompile the
// same rules for every candidate. If rules cannot be checked, skip that path.
type SourceFileFilter struct {
	dirs  map[string]*gitignoreFile
	bytes int64
	lines int
}

// IsIgnoredSourceFile applies the indexer's directory and .gitignore policy
// to a single local path. Never descend through a directory symlink.
func (f *SourceFileFilter) IsIgnoredSourceFile(root *os.Root, rel string) bool {
	if !filepath.IsLocal(rel) {
		return true
	}
	rel = filepath.ToSlash(filepath.Clean(rel))
	var rules gitignoreSet
	dir := ""
	for rest := rel; ; {
		file := f.load(root, dir)
		if file == nil {
			return true
		}
		if len(file.rules) > 0 {
			rules.push(*file)
		}
		name, tail, more := strings.Cut(rest, "/")
		if !more {
			return rules.isIgnored(rel, false)
		}
		dir = path.Join(dir, name)
		if ignoreDirs[strings.ToLower(name)] || strings.HasPrefix(name, ".") || rules.isIgnored(dir, true) {
			return true
		}
		if info, err := root.Lstat(dir); err != nil || !info.IsDir() {
			return true
		}
		rest = tail
	}
}

func (f *SourceFileFilter) load(root *os.Root, dir string) *gitignoreFile {
	if file, ok := f.dirs[dir]; ok {
		return file
	}
	if f.dirs == nil {
		f.dirs = make(map[string]*gitignoreFile)
	}
	f.dirs[dir] = nil
	name := path.Join(dir, gitignoreFileName)
	info, err := root.Lstat(name)
	file := &gitignoreFile{base: dir}
	if os.IsNotExist(err) {
		f.dirs[dir] = file
		return file
	}
	const maxBytes = 32 << 10
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes-f.bytes {
		return nil
	}
	src, err := root.Open(name)
	if err != nil {
		return nil
	}
	defer src.Close()
	data, err := io.ReadAll(io.LimitReader(src, maxBytes-f.bytes+1))
	f.bytes += int64(len(data))
	f.lines += bytes.Count(data, []byte("\n")) + 1
	if err != nil || f.bytes > maxBytes || f.lines > 512 {
		return nil
	}
	file.rules = parseGitignoreRules(data)
	f.dirs[dir] = file
	return file
}
