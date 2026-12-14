package skill

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// CatalogVisibilityOptions describes the read-only inputs used to decide
// whether a catalog entry can actually be opened in this session. The checks
// are deliberately side-effect free: they never ask for approval and never
// record an admission. A directory that would require an interactive approval
// is treated as unavailable so the model is not told to read something the
// session cannot open yet.
type CatalogVisibilityOptions struct {
	// WorkspaceRoot is the session-bound directory (the path anchor).
	WorkspaceRoot string
	// AllowedRoots are the session's admitted external directories.
	AllowedRoots []string
	// ReadOnlyRoots are directories already exempt from read approvals (skill
	// and plugin roots, worktree main repos). They never grant writes.
	ReadOnlyRoots []string
	// PermissionMode is the session's effective approval mode. The empty value
	// behaves like default (no silent admission).
	PermissionMode string
	// StaticSandboxAllows, when set, reports whether a directory passes every
	// static sandbox layer. It must not prompt.
	StaticSandboxAllows func(path string) bool
	// ToolAllowed, when set, reports whether a tool can run under the session
	// policy. Catalog readability uses the view capability.
	ToolAllowed func(name string) bool
}

// CatalogHiddenEntry records a filtered entry and why it was hidden. Reasons
// are diagnostics only; they are not injected into model context.
type CatalogHiddenEntry struct {
	Name   string
	Reason string
}

// FilterCatalogEntries keeps only entries whose instruction file and directory
// can be read under opts. Entries without a source path are programmatic
// registrations and stay visible. The returned slices are fresh copies.
func FilterCatalogEntries(entries []SkillCatalogEntry, opts CatalogVisibilityOptions) ([]SkillCatalogEntry, []CatalogHiddenEntry) {
	if len(entries) == 0 {
		return nil, nil
	}
	visible := make([]SkillCatalogEntry, 0, len(entries))
	hidden := make([]CatalogHiddenEntry, 0)
	if opts.ToolAllowed != nil && !opts.ToolAllowed("view") {
		for _, entry := range entries {
			hidden = append(hidden, CatalogHiddenEntry{Name: entry.Name, Reason: "view tool unavailable"})
		}
		return visible, hidden
	}
	for _, entry := range entries {
		reason := catalogEntryHiddenReason(entry, opts)
		if reason != "" {
			hidden = append(hidden, CatalogHiddenEntry{Name: entry.Name, Reason: reason})
			continue
		}
		visible = append(visible, entry)
	}
	return visible, hidden
}

func catalogEntryHiddenReason(entry SkillCatalogEntry, opts CatalogVisibilityOptions) string {
	path := strings.TrimSpace(entry.SourcePath)
	dir := strings.TrimSpace(entry.SourceDir)
	if path == "" && dir == "" {
		return ""
	}
	if path != "" {
		info, err := os.Stat(path)
		if err != nil {
			return "instruction file is not readable"
		}
		if info.IsDir() {
			return "instruction locator is a directory"
		}
	}
	if dir == "" {
		dir = filepath.Dir(path)
	}
	if !catalogDirectoryReadable(dir, opts) {
		return "skill directory is outside the readable scope; approve it or spawn in that workspace first"
	}
	return ""
}

func catalogDirectoryReadable(dir string, opts CatalogVisibilityOptions) bool {
	dir = canonicalCatalogPath(dir)
	if dir == "" {
		return false
	}
	// A static sandbox is a must-pass layer, not an extra allowance. A catalog
	// entry must never promise a read the execution-time policy will reject.
	if opts.StaticSandboxAllows != nil && !opts.StaticSandboxAllows(dir) {
		return false
	}
	for _, root := range append([]string{opts.WorkspaceRoot}, opts.AllowedRoots...) {
		if catalogPathInside(root, dir) {
			return true
		}
	}
	for _, root := range opts.ReadOnlyRoots {
		if catalogPathInside(root, dir) {
			return true
		}
	}
	// bypass admits silently at execution time, so the catalog may promise it.
	return strings.EqualFold(strings.TrimSpace(opts.PermissionMode), "bypass_permissions")
}

func canonicalCatalogPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(path)
}

func catalogPathInside(root, target string) bool {
	root = canonicalCatalogPath(root)
	target = canonicalCatalogPath(target)
	if root == "" || target == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		root = strings.ToLower(root)
		target = strings.ToLower(target)
	}
	if root == target {
		return true
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
