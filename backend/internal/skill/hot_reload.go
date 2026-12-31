package skill

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	runtimeerrors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
)

// hotReloadWatchBufferSize bounds the per-directory ReadDirectoryChangesW
// buffer. fsnotify defaults to 64 KiB for every watch, which is unnecessarily
// expensive for the small manifest-oriented event stream consumed here.
const hotReloadWatchBufferSize = 16 * 1024

// ReloadEvent 重载事件
type ReloadEvent struct {
	Type      ReloadEventType `json:"type"`
	SkillName string          `json:"skillName,omitempty"`
	FilePath  string          `json:"filePath,omitempty"`
	Error     string          `json:"error,omitempty"`
	Timestamp time.Time       `json:"timestamp"`
}

// ReloadEventType 重载事件类型
type ReloadEventType string

const (
	ReloadEventSkillAdded    ReloadEventType = "skill_added"
	ReloadEventSkillUpdated  ReloadEventType = "skill_updated"
	ReloadEventSkillRemoved  ReloadEventType = "skill_removed"
	ReloadEventError         ReloadEventType = "error"
	ReloadEventReloadStarted ReloadEventType = "reload_started"
	ReloadEventReloadDone    ReloadEventType = "reload_done"
)

// ReloadCallback 重载回调函数类型
type ReloadCallback func(event *ReloadEvent)

// HotReload 热加载器
type HotReload struct {
	watcher     *fsnotify.Watcher
	loader      *Loader
	registry    *Registry
	callbacks   []ReloadCallback
	eventBuffer chan *ReloadEvent
	debounceMap map[string]time.Time
	mu          sync.RWMutex
	skillDir    string
	skillDirs   []string

	// 配置
	enabled      bool
	debounceTime time.Duration

	// 上下文
	ctx    context.Context
	cancel context.CancelFunc

	// 扫描器状态
	scanning bool
	scanMu   sync.Mutex

	// watchedDirs 记录已登记监听的目录（含运行中动态创建的子目录），目录被
	// 删除/重命名时据此反注册其中登记过的 skill。
	// scheduledDirScans 合并同一个新目录的补齐扫描，避免一次安装反复重扫。
	watchedDirs       map[string]struct{}
	scheduledDirScans map[string]struct{}
	// pendingRoots 是"候选根目录"（启动时尚不存在，如新工作区的
	// `<cwd>/.agents/skills`）：先监听最近已存在的祖先，目录创建后自动接管。
	pendingRoots map[string]struct{}
	// reloadMu 串行化目录补齐 / 全量重载，防抖回调可能并发触发。
	reloadMu sync.Mutex
}

// NewHotReload 创建热加载器
func NewHotReload(loader *Loader, registry *Registry) (*HotReload, error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("failed to create watcher: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())

	return &HotReload{
		watcher:           watcher,
		loader:            loader,
		registry:          registry,
		callbacks:         make([]ReloadCallback, 0),
		eventBuffer:       make(chan *ReloadEvent, 100),
		debounceMap:       make(map[string]time.Time),
		watchedDirs:       make(map[string]struct{}),
		scheduledDirScans: make(map[string]struct{}),
		pendingRoots:      make(map[string]struct{}),
		ctx:               ctx,
		cancel:            cancel,
		enabled:           true,
		debounceTime:      500 * time.Millisecond, // 默认防抖时间
	}, nil
}

// Start 启动热加载
func (h *HotReload) Start(skillDir string) error {
	return h.StartMany([]string{skillDir})
}

// StartMany 启动多个目录的热加载
func (h *HotReload) StartMany(skillDirs []string) error {
	// 检查是否已经在扫描
	h.scanMu.Lock()
	if h.scanning {
		h.scanMu.Unlock()
		return fmt.Errorf("hot reload already scanning")
	}
	h.scanMu.Unlock()

	normalized := normalizeSkillDirs(skillDirs)
	if len(normalized) == 0 {
		return fmt.Errorf("skill directory is required")
	}

	h.mu.Lock()
	h.skillDirs = normalized
	h.skillDir = normalized[0]
	h.mu.Unlock()

	for _, dir := range normalized {
		if err := h.watchDir(dir); err != nil {
			return fmt.Errorf("failed to add directory to watcher: %w", err)
		}
		if err := h.addSubdirectories(dir); err != nil {
			return fmt.Errorf("failed to add subdirectories: %w", err)
		}
	}

	h.scanMu.Lock()
	h.scanning = true
	h.scanMu.Unlock()

	// 启动事件处理 goroutine
	go h.processEvents()
	go h.watch()

	// 发送启动事件
	h.emitEvent(&ReloadEvent{
		Type:      ReloadEventReloadStarted,
		Timestamp: time.Now(),
	})

	return nil
}

// StartEmpty 启动事件循环但不监听任何现有根：调用方随后通过 WatchRoots 登记
// 候选安装位（启动时不存在的标准目录），由目录创建事件接管。
//
// 用于“启动时一个技能目录都不存在”的会话/服务：保留热加载能力，第一次安装
// 即可生效，而不是因为空集合直接关闭整条链路。
func (h *HotReload) StartEmpty() error {
	h.scanMu.Lock()
	if h.scanning {
		h.scanMu.Unlock()
		return fmt.Errorf("hot reload already scanning")
	}
	h.scanning = true
	h.scanMu.Unlock()

	go h.processEvents()
	go h.watch()

	h.emitEvent(&ReloadEvent{
		Type:      ReloadEventReloadStarted,
		Timestamp: time.Now(),
	})
	return nil
}

// WatchRoots 登记一组"候选根目录"：目录已存在则直接监听；不存在则监听最近
// 已存在的祖先，待目录被创建（动态安装的第一步）后自动接管并补齐扫描。
//
// 标准安装位（`<cwd>/.agents/skills`、`~/.agents/skills` 等）在启动时可能
// 尚不存在，只有 StartMany 的现有根会让"第一次安装"失去热加载能力。
//
// WatchRoots 不参与加载（loader 的目录集合仍由调用方提供），只扩展监听面。
func (h *HotReload) WatchRoots(dirs []string) {
	if h == nil || h.watcher == nil {
		return
	}
	for _, dir := range normalizeSkillDirs(dirs) {
		dir = canonicalizeSkillTreePath(dir, false)
		if dir == "" {
			continue
		}
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			if err := h.watchDir(dir); err == nil {
				_ = h.addSubdirectories(dir)
				h.mu.Lock()
				h.adoptSkillDirLocked(dir)
				h.mu.Unlock()
			}
			continue
		}
		h.watchPendingRoot(dir)
	}
}

// SkillDirs 返回当前参与全量重载的 skill 根快照：启动时的现有根 + 运行中接管的
// 候选安装位。与 loader 的发现集合不同，这里只描述 Reload() 的扫描面。
func (h *HotReload) SkillDirs() []string {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return append([]string(nil), h.skillDirs...)
}

// adoptSkillDirLocked 把运行中接管/新登记的根并入 skillDirs（调用方持 h.mu）。
func (h *HotReload) adoptSkillDirLocked(dir string) {
	dir = filepath.Clean(strings.TrimSpace(dir))
	if dir == "" {
		return
	}
	for _, existing := range h.skillDirs {
		if skillWatchPathEqual(existing, dir) {
			return
		}
	}
	h.skillDirs = append(h.skillDirs, dir)
	if strings.TrimSpace(h.skillDir) == "" {
		h.skillDir = dir
	}
}

// watchPendingRoot 为尚不存在的目标目录登记 pending 监听：向上找到最近的
// 已存在祖先挂监听，创建事件到达时由 advancePendingRoots 逐级推进接管。
func (h *HotReload) watchPendingRoot(target string) {
	target = filepath.Clean(strings.TrimSpace(target))
	if target == "" {
		return
	}
	for ancestor := filepath.Dir(target); ancestor != "" && ancestor != filepath.Dir(ancestor); ancestor = filepath.Dir(ancestor) {
		info, err := os.Stat(ancestor)
		if err != nil || !info.IsDir() {
			continue
		}
		if err := h.watchDir(ancestor); err != nil {
			return
		}
		h.mu.Lock()
		h.pendingRoots[target] = struct{}{}
		h.mu.Unlock()
		return
	}
}

// advancePendingRoots 在目录创建/重命名事件后推进候选根：已到位则登记监听、
// 补齐子目录并扫描其中的 skill；中间目录则先挂上，继续等待更深一层。
func (h *HotReload) advancePendingRoots(created string) {
	created = filepath.Clean(strings.TrimSpace(created))
	if created == "" {
		return
	}

	h.mu.RLock()
	targets := make([]string, 0, len(h.pendingRoots))
	for target := range h.pendingRoots {
		if skillWatchPathEqual(created, target) || strings.HasPrefix(target, created+string(os.PathSeparator)) {
			targets = append(targets, target)
		}
	}
	h.mu.RUnlock()
	if len(targets) == 0 {
		return
	}

	for _, target := range targets {
		if info, err := os.Stat(target); err == nil && info.IsDir() {
			if err := h.watchDir(target); err == nil {
				h.mu.Lock()
				delete(h.pendingRoots, target)
				h.adoptSkillDirLocked(target)
				h.mu.Unlock()
				_ = h.addSubdirectories(target)
				h.scheduleDirectoryScan(target)
			}
			continue
		}
		// 中间目录刚出现：挂上监听，目标目录就绪前继续等待下一级创建事件。
		if info, err := os.Stat(created); err == nil && info.IsDir() {
			_ = h.watchDir(created)
		}
	}
}

// Stop 停止热加载
func (h *HotReload) Stop() error {
	h.mu.Lock()
	defer h.mu.Unlock()

	if !h.scanning {
		return nil
	}

	if h.watcher != nil {
		h.watcher.Close()
	}

	h.cancel()

	h.scanMu.Lock()
	h.scanning = false
	h.scanMu.Unlock()

	// 发送停止事件
	h.emitEvent(&ReloadEvent{
		Type:      ReloadEventReloadDone,
		Timestamp: time.Now(),
	})

	return nil
}

// IsEnabled 检查是否启用
func (h *HotReload) IsEnabled() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.enabled
}

// SetEnabled 设置启用状态
func (h *HotReload) SetEnabled(enabled bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.enabled = enabled
}

// SetDebounceTime 设置防抖时间
func (h *HotReload) SetDebounceTime(duration time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.debounceTime = duration
}

// AddCallback 添加回调
func (h *HotReload) AddCallback(callback ReloadCallback) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.callbacks = append(h.callbacks, callback)
}

// Reload 手动触发重载
func (h *HotReload) Reload() error {
	h.mu.Lock()
	enabled := h.enabled
	skillDirs := append([]string(nil), h.skillDirs...)
	h.mu.Unlock()

	if !enabled {
		return fmt.Errorf("hot reload is disabled")
	}

	// 发送重载开始事件
	h.emitEvent(&ReloadEvent{
		Type:      ReloadEventReloadStarted,
		Timestamp: time.Now(),
	})

	// 重新加载所有 skills
	if err := h.reloadAllSkills(skillDirs); err != nil {
		h.emitEvent(&ReloadEvent{
			Type:      ReloadEventError,
			Error:     err.Error(),
			Timestamp: time.Now(),
		})
		return err
	}

	// 发送重载完成事件
	h.emitEvent(&ReloadEvent{
		Type:      ReloadEventReloadDone,
		Timestamp: time.Now(),
	})

	return nil
}

// watch 监听文件变化
func (h *HotReload) watch() {
	defer h.watcher.Close()

	for {
		select {
		case <-h.ctx.Done():
			return
		case event, ok := <-h.watcher.Events:
			if !ok {
				return
			}
			h.handleEvent(event)
		case err, ok := <-h.watcher.Errors:
			if !ok {
				return
			}
			h.emitEvent(&ReloadEvent{
				Type:      ReloadEventError,
				Error:     err.Error(),
				Timestamp: time.Now(),
			})
		}
	}
}

// handleEvent 处理文件事件
func (h *HotReload) handleEvent(event fsnotify.Event) {
	h.mu.Lock()
	enabled := h.enabled
	debounceTime := h.debounceTime
	h.mu.Unlock()

	if !enabled {
		return
	}

	// 目录级事件必须优先于清单文件过滤处理：
	//   - 新建目录：动态安装 skill 的第一步（mkdir + 写入 SKILL.md/skill.yaml）。
	//     Linux inotify 的目录监听是非递归的，新建的子目录不会被父目录监听覆盖，
	//     这里立即登记监听并安排一次目录补齐扫描，避免“装完不生效”；
	//   - 删除/重命名目录：注销目录内已登记的 skill，避免 registry 残留幽灵技能。
	// 另外先推进候选根：启动时不存在的标准安装位一旦被创建即自动接管。
	if event.Op&(fsnotify.Create|fsnotify.Rename) != 0 {
		if info, err := os.Stat(event.Name); err == nil && info.IsDir() {
			h.advancePendingRoots(event.Name)
		}
	}
	if event.Op&fsnotify.Create == fsnotify.Create {
		if info, err := os.Stat(event.Name); err == nil && info.IsDir() {
			h.handleDirectoryCreate(event.Name)
			h.scheduleDirectoryScan(event.Name)
			return
		}
	}
	if event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 && h.isWatchedDir(event.Name) {
		h.unwatchDir(event.Name)
		h.reloadSkill(event.Name)
		return
	}

	manifestPath, _ := skillManifestPathForWatchedFile(event.Name)
	if manifestPath == "" || event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) == 0 {
		return
	}

	// 防抖处理
	h.mu.Lock()
	lastTime, exists := h.debounceMap[event.Name]
	if exists {
		elapsed := time.Since(lastTime)
		if elapsed < debounceTime {
			h.mu.Unlock()
			return
		}
	}
	scheduledAt := time.Now()
	h.debounceMap[event.Name] = scheduledAt
	h.mu.Unlock()

	// 延迟后处理，确保文件写入完成
	time.AfterFunc(debounceTime, func() {
		h.reloadSkill(manifestPath)
		// Do not retain every path ever touched by the watcher. Keep a newer
		// timestamp if another event was scheduled while this reload ran.
		h.mu.Lock()
		if current, ok := h.debounceMap[event.Name]; ok && current.Equal(scheduledAt) {
			delete(h.debounceMap, event.Name)
		}
		h.mu.Unlock()
	})
}

// handleDirectoryCreate 处理目录创建事件
func (h *HotReload) handleDirectoryCreate(path string) {
	if err := h.watchDir(path); err != nil {
		// 添加失败通常意味着路径不存在或已在监听，忽略错误。
		return
	}
	_ = h.addSubdirectories(path)
}

// watchDir 登记目录监听并记账（幂等）。
func (h *HotReload) watchDir(path string) error {
	path = canonicalizeSkillTreePath(path, false)
	if path == "" {
		return nil
	}
	h.mu.Lock()
	if _, exists := h.watchedDirs[path]; exists {
		h.mu.Unlock()
		return nil
	}
	h.mu.Unlock()

	if err := h.watcher.AddWith(
		path,
		fsnotify.WithBufferSize(hotReloadWatchBufferSize),
	); err != nil {
		return err
	}
	h.mu.Lock()
	h.watchedDirs[path] = struct{}{}
	h.mu.Unlock()
	return nil
}

// unwatchDir 移除目录监听与记账（含此前登记过的子目录）。
func (h *HotReload) unwatchDir(path string) {
	path = filepath.Clean(strings.TrimSpace(path))
	if path == "" {
		return
	}
	prefix := path + string(os.PathSeparator)

	h.mu.Lock()
	removed := make([]string, 0, 1)
	for watched := range h.watchedDirs {
		if skillWatchPathEqual(watched, path) || strings.HasPrefix(filepath.Clean(watched), prefix) {
			removed = append(removed, watched)
			delete(h.watchedDirs, watched)
		}
	}
	h.mu.Unlock()

	for _, watched := range removed {
		_ = h.watcher.Remove(watched)
	}
}

// isWatchedDir 报告路径是否是已登记的监听目录。
func (h *HotReload) isWatchedDir(path string) bool {
	path = filepath.Clean(strings.TrimSpace(path))
	if path == "" {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for watched := range h.watchedDirs {
		if skillWatchPathEqual(watched, path) {
			return true
		}
	}
	return false
}

// scheduleDirectoryScan 在新目录出现后安排一次防抖补齐扫描：安装动作可能是
// “先建目录再写文件”，目录监听登记存在竞态窗口，直接扫目录可以兜住丢失的事件。
// 同一个目录只保留一次待执行扫描。
func (h *HotReload) scheduleDirectoryScan(dir string) {
	dir = filepath.Clean(strings.TrimSpace(dir))
	if dir == "" {
		return
	}
	h.mu.Lock()
	if _, exists := h.scheduledDirScans[dir]; exists {
		h.mu.Unlock()
		return
	}
	h.scheduledDirScans[dir] = struct{}{}
	debounceTime := h.debounceTime
	h.mu.Unlock()

	time.AfterFunc(debounceTime, func() {
		h.mu.Lock()
		delete(h.scheduledDirScans, dir)
		h.mu.Unlock()
		h.reloadSkillsUnderDir(dir)
	})
}

// reloadSkillsUnderDir 扫描一个目录下的 skill 清单并注册/刷新（动态安装补齐）。
func (h *HotReload) reloadSkillsUnderDir(dir string) {
	if h == nil || h.registry == nil {
		return
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		// 目录已不存在（补齐扫描是异步调度的，执行时目录可能已被删除）。
		return
	}
	// 事件时序兜底：批量 mkdir 时中间目录的创建事件可能在 watcher 生效前
	// 被丢弃，pending 候选根会卡住不被接管。这里按当前磁盘现状补一次接管，
	// 让"第一次安装"不依赖事件时序（2026-10-14 itsm 实例首装竞态）。
	h.advancePendingRoots(dir)
	// A standalone scan after StartEmpty may be the first explicit root.
	h.mu.Lock()
	if len(h.skillDirs) == 0 && len(h.pendingRoots) == 0 {
		h.adoptSkillDirLocked(dir)
	}
	h.mu.Unlock()

	h.reloadSkill(dir)
	// 补齐扫描之后为子树补挂目录监听：目录创建事件与 watcher 注册存在竞态
	//（批量 mkdir 的事件先于监听生效，可能整批丢失），晚到的清单文件写入会
	// 没有事件可依。勾住扫描过的现状子树，让后续写入直接走文件事件路径，
	// 消除"目录在但永远不生效"的死角（2026-10-14 itsm 实例：目录先建、
	// SKILL.md 数分钟后才写）。
	_ = h.addSubdirectories(dir)
}

// skillWatchPathEqual 比较监听记账路径；Windows 文件系统大小写不敏感。
func skillWatchPathEqual(a, b string) bool {
	a = filepath.Clean(strings.TrimSpace(a))
	b = filepath.Clean(strings.TrimSpace(b))
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

type skillManifestKind int

const (
	skillManifestKindUnknown skillManifestKind = iota
	skillManifestKindManifest
	skillManifestKindCompanion
)

func skillManifestPathForWatchedFile(path string) (string, skillManifestKind) {
	path = filepath.Clean(strings.TrimSpace(path))
	if path == "" || path == "." {
		return "", skillManifestKindUnknown
	}

	base := filepath.Base(path)
	switch {
	case strings.EqualFold(base, "prompt.md"):
		if manifest := locateLegacySkillManifest(path); manifest != "" {
			return manifest, skillManifestKindCompanion
		}
		return "", skillManifestKindUnknown
	case strings.EqualFold(base, "openai.yaml") && strings.EqualFold(filepath.Base(filepath.Dir(path)), "agents"):
		return codexSkillPathForMetadataPath(path), skillManifestKindCompanion
	default:
		if shouldParseSkillManifest(path) {
			return path, skillManifestKindManifest
		}
		return "", skillManifestKindUnknown
	}
}

func locateLegacySkillManifest(path string) string {
	dir := filepath.Dir(filepath.Clean(strings.TrimSpace(path)))
	for _, candidate := range []string{
		"skill.yaml",
		"skill.yml",
		"system.yaml",
		"system.yml",
		"extra.yaml",
		"extra.yml",
	} {
		manifest := filepath.Join(dir, candidate)
		if info, err := os.Stat(manifest); err == nil && !info.IsDir() {
			return manifest
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}

	candidates := make([]string, 0)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.EqualFold(name, "prompt.md") || strings.EqualFold(name, "SKILL.md") || strings.EqualFold(name, "openai.yaml") {
			continue
		}
		manifest := filepath.Join(dir, name)
		if !shouldParseSkillManifest(manifest) {
			continue
		}
		candidates = append(candidates, manifest)
	}
	sort.Strings(candidates)
	if len(candidates) > 0 {
		return candidates[0]
	}
	return ""
}

func (h *HotReload) discoverSkillStub(filePath string) (*Skill, error) {
	if h == nil || h.loader == nil {
		return nil, fmt.Errorf("hot reload loader is not configured")
	}

	summary, err := h.loader.DiscoverFile(filePath)
	if err != nil {
		return nil, err
	}
	if summary == nil {
		return nil, fmt.Errorf("skill summary is nil")
	}
	stub := summary.ToSkillStub()
	if stub == nil {
		return nil, fmt.Errorf("skill stub is nil")
	}
	if stub.Source == nil {
		stub.Source = &SkillSource{}
	}
	stub.Source.Path = filePath
	stub.Source.Dir = filepath.Dir(filePath)
	stub.Source.Layer = h.sourceLayerForFile(filePath)
	stub.Source.DiscoveryOnly = true
	return stub, nil
}

// Re-evaluate the ordered roots on disk. Deletion, rename and creation can all
// change the winning path, even if the file event was for a different root.
func (h *HotReload) reloadSkill(path string) {
	if h.registry == nil || !h.IsEnabled() || h.ctx.Err() != nil {
		return
	}
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()
	dirs := h.SkillDirs()
	if len(dirs) == 0 {
		return
	}
	if err := h.rescan(dirs, path); err != nil {
		h.emitEvent(&ReloadEvent{Type: ReloadEventError, FilePath: path, Error: err.Error(), Timestamp: time.Now()})
	}
}

// reportLoadWarning 上报单文件跳过告警：经 loader 的解析告警出口收集
// （chat 会话据此投递动态状态栏），并发出热加载 error 事件让运行中的
// 回调即时可见。非标准 skill 文件只告警，不中断整表重载。
func (h *HotReload) reportLoadWarning(filePath string, cause error) {
	message := fmt.Sprintf("Warning: 跳过非标准 skill 文件 %s: %v", filePath, cause)
	if h != nil && h.loader != nil {
		h.loader.ReportWarning(message)
	}
	h.emitEvent(&ReloadEvent{
		Type:      ReloadEventError,
		FilePath:  filePath,
		Error:     message,
		Timestamp: time.Now(),
	})
}

func (h *HotReload) reloadAllSkills(skillDirs []string) error {
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()
	return h.rescan(skillDirs, "")
}

func (h *HotReload) rescan(skillDirs []string, changed string) error {
	normalized := normalizeSkillDirs(skillDirs)
	if len(normalized) == 0 {
		return fmt.Errorf("skill directory is empty")
	}

	loaded := make([]*Skill, 0)
	for _, skillDir := range normalized {
		if info, err := os.Stat(skillDir); err != nil || !info.IsDir() {
			// 死路径（根目录已被删除，例如动态接管的目录事后被清理）不能中断
			// 整表重载：其余仍存在的根必须照常重扫，否则 /skills reload 直接
			// 失败（2026-10-14 itsm 实例：删除技能根后 reload 报
			// "cannot find the path specified"）。
			continue
		}
		_, err := walkSkillTree(skillDir, !isCodexSystemSkillRoot(skillDir), func(entry skillTreeEntry) error {
			if entry.Info == nil || entry.Info.IsDir() {
				return nil
			}

			if !shouldParseSkillManifest(entry.Path) {
				return nil
			}

			skill, loadErr := h.discoverSkillStub(entry.Path)
			if loadErr != nil {
				if isNonStandardSkillFileError(loadErr) {
					// 非标准 skill 文件（缺 frontmatter / 字段校验失败等）：
					// 跳过该文件并发出告警，不中断整表重载，更不阻断能力面
					// 初始化；告警经 loader 出口收集后由 chat 投递动态状态栏。
					h.reportLoadWarning(entry.Path, loadErr)
					return nil
				}
				return loadErr
			}
			loaded = append(loaded, skill)
			return nil
		})
		if err != nil {
			return err
		}
	}

	if h.registry == nil {
		return fmt.Errorf("registry is not configured")
	}
	return h.applyDiscoveredSkills(effectiveDefinitions(loaded, skillDefinitionOf, nil), changed)
}

// Reconcile only names affected by the event. Check both sides so removing
// an override restores its predecessor, and changing a manifest's name
// invalidates the old name too. Readers see one complete set of indexes.
func (h *HotReload) applyDiscoveredSkills(winners []*Skill, changed string) error {
	r := h.registry
	r.mu.Lock()
	defer r.mu.Unlock()

	affected := make(map[string]bool)
	previous := make(map[string]string)
	if changed == "" {
		InvalidateAllHydratedSkills()
		r.clearLocked()
	} else {
		for _, s := range winners {
			if withinSkillRoot(changed, skillIdentityPath(s)) {
				affected[skillNameKey(s.Name)] = true
			}
		}
		for key, s := range r.skills {
			path := skillIdentityPath(s)
			if affected[key] || withinSkillRoot(changed, path) {
				affected[key] = true
				previous[key] = path
				r.removeSkillLocked(s)
			}
		}
		for key, missing := range r.unavailable {
			if affected[key] || withinSkillRoot(changed, missing.Path) {
				affected[key] = true
				previous[key] = missing.Path
				delete(r.unavailable, key)
			}
		}
	}

	for _, s := range winners {
		key := skillNameKey(s.Name)
		if (changed != "" && !affected[key]) || !h.loader.allowsName(s.Name) {
			continue
		}
		InvalidateHydratedSkill(skillHydrationCacheKey(s))
		if err := r.registerLocked(s); err != nil && !runtimeerrors.Is(err, runtimeerrors.ErrToolNotRegistered) {
			return err
		}
	}
	for key := range affected {
		oldPath := previous[key]
		current := r.skills[key]
		if oldPath != "" && (current == nil || skillIdentityPath(current) != oldPath) {
			h.emitEvent(&ReloadEvent{Type: ReloadEventSkillRemoved, SkillName: key, FilePath: oldPath, Timestamp: time.Now()})
		}
		if current != nil {
			eventType := ReloadEventSkillAdded
			if oldPath == skillIdentityPath(current) {
				eventType = ReloadEventSkillUpdated
			}
			h.emitEvent(&ReloadEvent{Type: eventType, SkillName: current.Name, FilePath: skillIdentityPath(current), Timestamp: time.Now()})
		}
	}
	return nil
}

func (h *HotReload) sourceLayerForFile(path string) string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	normalizedPath := filepath.Clean(path)
	for index, dir := range h.skillDirs {
		normalizedDir := filepath.Clean(dir)
		if normalizedPath == normalizedDir || strings.HasPrefix(normalizedPath, normalizedDir+string(os.PathSeparator)) {
			if isCodexSystemSkillRoot(normalizedDir) {
				return SkillSourceLayerSystem
			}
			if index == 0 {
				return SkillSourceLayerSystem
			}
			return SkillSourceLayerExternal
		}
	}
	return SkillSourceLayerUnknown
}

// processEvents 处理事件
func (h *HotReload) processEvents() {
	for {
		select {
		case <-h.ctx.Done():
			return
		case event := <-h.eventBuffer:
			h.mu.Lock()
			callbacks := make([]ReloadCallback, len(h.callbacks))
			copy(callbacks, h.callbacks)
			h.mu.Unlock()

			for _, callback := range callbacks {
				if callback != nil {
					callback(event)
				}
			}
		}
	}
}

// emitEvent 发送事件
func (h *HotReload) emitEvent(event *ReloadEvent) {
	select {
	case h.eventBuffer <- event:
	default:
		// buffer 已满，丢弃事件
	}
}

// addSubdirectories 递归添加子目录
func (h *HotReload) addSubdirectories(dir string) error {
	_, err := walkSkillTree(dir, !isCodexSystemSkillRoot(dir), func(entry skillTreeEntry) error {
		if entry.Info == nil || !entry.Info.IsDir() {
			return nil
		}
		if err := h.watchDir(entry.Path); err != nil {
			// 忽略错误，可能是权限问题或已监听。
		}
		return nil
	})
	return err
}

// GetStats 获取统计信息
func (h *HotReload) GetStats() map[string]interface{} {
	h.mu.RLock()
	defer h.mu.RUnlock()

	skillCount := 0
	if h.registry != nil {
		// 使用 Count() 获取数量
		skillCount = h.registry.Count()
	}

	return map[string]interface{}{
		"enabled":       h.enabled,
		"skillDir":      h.skillDir,
		"skillDirs":     append([]string(nil), h.skillDirs...),
		"skillCount":    skillCount,
		"watching":      h.scanning,
		"callbackCount": len(h.callbacks),
		"debounceTime":  h.debounceTime.String(),
	}
}

// GetEvents 获取事件通道（用于外部监听）
func (h *HotReload) GetEvents() <-chan *ReloadEvent {
	return h.eventBuffer
}

// GetRegistry 获取 Registry
func (h *HotReload) GetRegistry() *Registry {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.registry
}

// GetLoader 获取 Loader
func (h *HotReload) GetLoader() *Loader {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.loader
}
