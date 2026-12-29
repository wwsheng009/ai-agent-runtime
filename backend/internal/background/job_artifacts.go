package background

import "github.com/wwsheng009/ai-agent-runtime/internal/background/jobfiles"

func filesForJob(job Job) jobfiles.Files {
	files := jobfiles.Files{ID: job.ID, Log: job.LogPath}
	files.Runner, _ = stringMetadataValue(job.Metadata, backgroundMetaRunnerPath)
	files.Status, _ = stringMetadataValue(job.Metadata, backgroundMetaStatusPath)
	files.Heartbeat, _ = stringMetadataValue(job.Metadata, backgroundMetaHeartbeatPath)
	return files
}

// finishTerminalJob separates the runner's lifetime from that of the output.
// A failed terminal write leaves the durable job recoverable. The next owner
// still needs the exit status, even if the process has already gone away.
func (m *Manager) finishTerminalJob(managed *managedJob) {
	m.settleTerminalTransitionEffects(managed.info.ID)
	committed := m.persistJobStateCAS(managed)
	m.releaseJobTree(managed)
	m.registerTerminalKillWatch(managed)
	if committed {
		managed.mu.RLock()
		files := filesForJob(managed.info)
		managed.mu.RUnlock()
		_ = files.RemoveRunner(m.logDir)
	}
}
