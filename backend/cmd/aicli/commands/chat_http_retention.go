package commands

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
)

const (
	httpLogRetention  = 7 * 24 * time.Hour
	httpLogRefresh    = 30 * time.Minute
	httpBodyWindow    = 15 * time.Minute
	httpLogBodyBudget = 512 << 20
	httpLogMaxBytes   = 1 << 30
)

var runtimeHTTPLogs = httpLogBudget{debugUntil: time.Now().Add(httpBodyWindow)}
var httpLogName = regexp.MustCompile(`^([0-9]{3,})_(request|response|transport|retry)_([a-zA-Z0-9_.-]+)\.json$`)

type httpLogBudget struct {
	mu         sync.Mutex
	debugUntil time.Time
	roots      map[string]*httpLogUsage
}

type httpLogUsage struct {
	nextScan time.Time
	bytes    int64
	dirs     map[string]httpDirUsage
	warned   bool
}

type httpDirUsage struct {
	files int
	bytes int64
}

// Only the date-partitioned logger layout permits cross-session cleanup.
// A standalone runtime-http directory has no trusted terminal marker.
func httpLogRoot(dir string) string {
	if filepath.Base(dir) != chatLogSessionHTTPDirName {
		return dir
	}
	day := filepath.Dir(filepath.Dir(dir))
	month := filepath.Dir(day)
	year := filepath.Dir(month)
	if _, err := time.Parse("2006/01/02", filepath.Base(year)+"/"+filepath.Base(month)+"/"+filepath.Base(day)); err != nil {
		return dir
	}
	return filepath.Dir(year)
}

// Keep reservations and the occasional scan serialized within this process.
// Other writers are accounted for at the next scan. Never rotate young
// files to admit a new one, or overwrite a concurrent writer's sequence.
func (b *httpLogBudget) write(path string, envelope runtimeHTTPArtifactEnvelope, event runtimellm.HTTPDebugEvent, debug bool, now time.Time) (bool, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	root := httpLogRoot(dir)
	// Do not write through a link that the accounting walk would skip.
	for p := dir; ; p = filepath.Dir(p) {
		if info, err := os.Lstat(p); err != nil {
			return false, err
		} else if !info.IsDir() || httpLogReparsePoint(info) {
			return false, fmt.Errorf("HTTP 日志目录不是普通目录: %s", p)
		}
		if p == root {
			break
		}
	}
	if b.roots == nil {
		b.roots = make(map[string]*httpLogUsage)
	}
	u := b.roots[root]
	if u == nil || !now.Before(u.nextScan) {
		u = &httpLogUsage{nextScan: now.Add(httpLogRefresh), dirs: make(map[string]httpDirUsage)}
		if err := u.scan(root, dir, now.Add(-httpLogRetention)); err != nil {
			return false, fmt.Errorf("核对 HTTP 日志预算: %w", err)
		}
		b.roots[root] = u
	} else if _, known := u.dirs[dir]; !known {
		// Another process may have created this session since the last scan.
		if err := u.scanDir(dir, false, now.Add(-httpLogRetention)); err != nil {
			return false, err
		}
	}
	local := u.dirs[dir]
	if local.files >= runtimeHTTPArtifactMaxFiles || local.bytes >= runtimeHTTPArtifactMaxBytes || u.bytes >= httpLogMaxBytes {
		u.warnBudget()
		return false, nil
	}
	metadata := envelope
	if debug && envelope.BodyCapture == "not_captured" {
		switch {
		case !now.Before(b.debugUntil):
			envelope.BodyCapture = "expired"
		case u.bytes >= httpLogBodyBudget:
			envelope.BodyCapture = "budget"
			u.warnBudget()
		default:
			envelope.captureJSON(event)
		}
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		return false, err
	}
	// JSON escaping can make the serialized size larger than the preview.
	if envelope.BodyCapturedBytes > 0 && (u.bytes+int64(len(data)) > httpLogBodyBudget || local.bytes+int64(len(data)) > runtimeHTTPArtifactMaxBytes) {
		metadata.BodyCapture = "budget"
		u.warnBudget()
		data, err = json.Marshal(metadata)
		if err != nil {
			return false, err
		}
	}
	size := int64(len(data))
	if local.bytes+size > runtimeHTTPArtifactMaxBytes || u.bytes+size > httpLogMaxBytes {
		u.warnBudget()
		return false, nil
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return false, err
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	// Even a failed write may have created a partial file. Reserve the
	// full amount until the next scan rather than ignoring it.
	local.files++
	local.bytes += size
	u.dirs[dir] = local
	u.bytes += size
	if writeErr != nil {
		return false, writeErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	return true, nil
}

func (u *httpLogUsage) warnBudget() {
	if !u.warned {
		u.warned = true
		logpkg.Warn("HTTP 日志达到容量限制，暂停正文采集或跳过新文件；保留近 7 天记录")
	}
}

func (u *httpLogUsage) scan(root, active string, cutoff time.Time) error {
	if root == active {
		return u.scanDir(active, false, cutoff)
	}
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !entry.IsDir() || path == root {
			return nil
		}
		info, err := entry.Info()
		if os.IsNotExist(err) {
			return fs.SkipDir
		}
		if err != nil {
			return err
		}
		if httpLogReparsePoint(info) {
			return fs.SkipDir
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		depth := strings.Count(filepath.ToSlash(rel), "/") + 1
		if depth <= 3 {
			if _, err := time.Parse("2006/01/02"[:4+(depth-1)*3], filepath.ToSlash(rel)); err != nil {
				return fs.SkipDir
			}
			return nil
		}
		if depth == 4 {
			return nil
		}
		if entry.Name() == chatLogSessionHTTPDirName {
			if err := u.scanDir(path, !strings.EqualFold(path, active), cutoff); err != nil {
				return err
			}
		}
		return fs.SkipDir
	})
}

func (u *httpLogUsage) scanDir(dir string, allowCleanup bool, cutoff time.Time) error {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var local httpDirUsage
	// A fresh HTTP directory may belong to a resumed session whose old
	// terminal log has not been flushed yet.
	info, err := os.Lstat(dir)
	expired := allowCleanup && err == nil && info.IsDir() && info.ModTime().Before(cutoff) && terminalHTTPLog(dir, cutoff)
	for _, entry := range entries {
		match := httpLogName.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		file, err := entry.Info()
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !file.Mode().IsRegular() || httpLogReparsePoint(file) {
			continue
		}
		if expired && file.ModTime().Before(cutoff) && file.Size() <= 2<<20 {
			path := filepath.Join(dir, entry.Name())
			if oldHTTPEnvelope(path, match[1], match[2], match[3], cutoff) {
				fresh, err := os.Lstat(path)
				if err == nil && fresh.Mode().IsRegular() && !httpLogReparsePoint(fresh) && os.SameFile(file, fresh) &&
					fresh.ModTime().Equal(file.ModTime()) && fresh.Size() == file.Size() && os.Remove(path) == nil {
					continue
				}
			}
		}
		local.files++
		local.bytes += file.Size()
	}
	u.dirs[dir] = local
	u.bytes += local.bytes
	return nil
}

func terminalHTTPLog(dir string, cutoff time.Time) bool {
	chat := filepath.Join(filepath.Dir(dir), chatLogSessionChatDirName)
	if info, err := os.Lstat(chat); err != nil || !info.IsDir() || httpLogReparsePoint(info) {
		return false
	}
	path := filepath.Join(chat, chatLogSessionChatFileName)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || httpLogReparsePoint(info) || !info.ModTime().Before(cutoff) || info.Size() > 64<<20 {
		return false
	}
	var log struct {
		SessionID string    `json:"session_id"`
		End       time.Time `json:"end_time"`
		Last      time.Time `json:"last_observed_at"`
		Status    string    `json:"status"`
	}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &log) != nil || log.SessionID == "" || log.End.IsZero() || log.Last.IsZero() {
		return false
	}
	owner := (&ChatLogger{sessionID: log.SessionID}).sessionDirName()
	return owner == filepath.Base(filepath.Dir(dir)) && log.End.Before(cutoff) && log.Last.Before(cutoff) &&
		(log.Status == "completed" || log.Status == "failed")
}

func oldHTTPEnvelope(path, seq, phase, source string, cutoff time.Time) bool {
	var header struct {
		Sequence int       `json:"sequence"`
		Phase    string    `json:"phase"`
		Source   string    `json:"source"`
		Captured time.Time `json:"captured_at"`
	}
	data, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(data, &header) == nil && header.Phase == phase &&
		sanitizeRuntimeHTTPArtifactToken(header.Source) == source &&
		header.Sequence > 0 && fmt.Sprintf("%03d", header.Sequence) == seq &&
		!header.Captured.IsZero() && header.Captured.Before(cutoff)
}
