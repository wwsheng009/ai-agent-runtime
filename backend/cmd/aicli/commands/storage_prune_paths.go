package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/aiclipaths"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/profile"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionpurge"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/usageanalytics"
)

func pruneStorePaths(cfg *runtimecfg.RuntimeConfig, file string, roots []string) (sessionpurge.Paths, error) {
	if cfg != nil {
		for _, dsn := range []string{cfg.SessionRuntime.StoreDSN, cfg.SessionRuntime.LeaseStoreDSN,
			cfg.AgentControl.StoreDSN, cfg.AgentControl.MailboxStoreDSN, cfg.AgentControl.AgentStoreDSN,
			cfg.Team.StoreDSN, cfg.Background.StoreDSN, cfg.Artifact.StoreDSN} {
			if strings.TrimSpace(dsn) != "" {
				return sessionpurge.Paths{}, fmt.Errorf("离线清理只支持 SQLite 文件路径，不支持 DSN")
			}
		}
		if backend := strings.TrimSpace(cfg.Sessions.Backend); backend != "" && !strings.EqualFold(backend, "sqlite") {
			return sessionpurge.Paths{}, fmt.Errorf("离线清理只支持 SQLite 会话库")
		}
	}
	r := sessionruntime.ResolvePaths(sessionruntime.ResolveOptions{
		Config: cfg, ConfigFile: file, Mode: sessionruntime.ModeCLILocal,
	})
	history := aiclipaths.DefaultSessionHistoryFileName
	if cfg != nil && strings.TrimSpace(cfg.Sessions.StorePath) != "" {
		history = strings.TrimSpace(cfg.Sessions.StorePath)
	}
	if !filepath.IsAbs(history) {
		history = filepath.Join(r.SessionDir, history)
	}
	p := sessionpurge.Paths{
		History: history, Cells: filepath.Join(r.SessionDir, "session_cells.sqlite"),
		Runtime: r.SessionRuntimeStorePath, SessionLease: r.SessionLeaseStorePath,
		UsageAnalytics: usageanalytics.DefaultDBPath(), Artifacts: r.ArtifactStorePath,
		AgentControl: r.AgentControlStorePath, AgentRegistry: r.AgentControlAgentStorePath,
		AgentMailbox: r.AgentControlMailboxStorePath,
		Background:   r.BackgroundStorePath, BackgroundLogDir: r.BackgroundLogDir,
		Team: r.TeamStorePath, Schedule: resolvePruneSessionsSchedulePath(cfg, file),
	}
	legacy := filepath.Join(r.RuntimeDir, "agent_control.sqlite")
	if legacy != p.AgentControl {
		p.LegacyAgentControl = legacy
	}
	seen := []os.FileInfo{}
	if info, err := os.Stat(history); err == nil {
		seen = append(seen, info)
	} else if !os.IsNotExist(err) {
		return p, err
	}
	for _, root := range roots {
		agents, err := os.ReadDir(profile.ResolveProfilePaths(root).AgentsDir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return p, err
		}
		for _, agent := range agents {
			if !agent.IsDir() {
				continue
			}
			dir := profile.ResolveAgentPaths(root, agent.Name()).SessionsDir
			path := filepath.Join(dir, aiclipaths.DefaultSessionHistoryFileName)
			info, err := os.Stat(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return p, err
			}
			if slices.ContainsFunc(seen, func(prev os.FileInfo) bool { return os.SameFile(info, prev) }) {
				continue
			}
			seen = append(seen, info)
			p.ProfileHistories = append(p.ProfileHistories, path)
		}
	}
	return p, nil
}

// A zero-share probe is instantaneous. Also reject replaced/disappearing
// files between probes, including a newly created optional store.
func storagePruneProbe(paths []string) func() error {
	var previous map[string]os.FileInfo
	return func() error {
		current := make(map[string]os.FileInfo)
		for _, path := range paths {
			if path == "" {
				continue
			}
			info, err := os.Stat(path)
			if os.IsNotExist(err) && previous[path] == nil {
				continue
			}
			if err != nil {
				return err
			}
			if previous != nil && (previous[path] == nil || !os.SameFile(previous[path], info)) {
				return fmt.Errorf("扫描期间库文件已改变：%s", path)
			}
			duplicate := false
			for _, other := range current {
				if os.SameFile(info, other) {
					duplicate = true
					break
				}
			}
			current[path] = info
			if !duplicate {
				if err := storageExclusiveProbe(path); err != nil {
					return fmt.Errorf("库仍被占用或无法探测：%s：%w", path, err)
				}
			}
		}
		previous = current
		return nil
	}
}
