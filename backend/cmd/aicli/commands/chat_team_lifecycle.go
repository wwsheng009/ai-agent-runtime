package commands

import (
	"context"
	stderrors "errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/teamsupervisor"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

type teamLifecycleService interface {
	Apply(event runtimeevents.Event)
	PublishStoredTerminalEvents(teamID string)
	WaitForTerminal(ctx context.Context, teamID string) error
	RunSettled(ctx context.Context, teamID string) (bool, error)
	Pending(ctx context.Context, teamID string) bool
	SyncLoops()
	StopLoops()
}

type localTeamLifecycleService struct {
	Host       *localChatRuntimeHost
	supervisor *teamsupervisor.Supervisor
}

const terminalTeammateCleanupWaitTimeout = 10 * time.Second

func newLocalTeamLifecycleService(host *localChatRuntimeHost) *localTeamLifecycleService {
	if host == nil {
		return nil
	}
	ensureLocalTeamOrchestratorOwner(host)
	service := &localTeamLifecycleService{Host: host}
	var supervisorConfig teamsupervisor.Config
	if host.RuntimeConfig != nil {
		supervisorConfig = runtimehost.BuildTeamSupervisorConfig(host.RuntimeConfig)
	}
	service.supervisor = teamsupervisor.New(supervisorConfig, teamsupervisor.Hooks{
		DesiredTeams: service.desiredTeamIDs,
		RunLoop:      service.runTeamLoop,
		OwnerAllowed: service.ownerAllowed,
		OnEvent:      service.publishTeamSupervisorEvent,
		OnSettled:    service.PublishStoredTerminalEvents,
	})
	return service
}

// ensureLocalTeamOrchestratorOwner assigns a stable durable owner identity.
// The lifecycle service can be constructed before the orchestrator is attached
// (notably in tests and the bootstrap wiring), so ownerAllowed must call this
// again rather than relying solely on constructor-time state.
func ensureLocalTeamOrchestratorOwner(host *localChatRuntimeHost) {
	if host == nil {
		return
	}
	if orchestrator := host.Orchestrator; orchestrator != nil {
		if strings.TrimSpace(orchestrator.OwnerID) == "" {
			orchestrator.OwnerID = fmt.Sprintf("orchestrator-%s-%d-%s", localChatHostname(), os.Getpid(), uuid.NewString()[:8])
		}
		if strings.TrimSpace(orchestrator.OwnerInstance) == "" {
			orchestrator.OwnerInstance = fmt.Sprintf("%s:%d", localChatHostname(), os.Getpid())
		}
	}
}

func (c *localTeamLifecycleService) Apply(event runtimeevents.Event) {
	if c == nil || c.Host == nil {
		return
	}
	teamID := strings.TrimSpace(payloadStringValue(event.Payload["team_id"]))
	switch strings.TrimSpace(event.Type) {
	case "team.summary":
		c.Host.mirrorTeamSummaryToBaseSession(teamID, payloadStringValue(event.Payload["summary"]))
	case "team.completed":
		c.closeTerminalTeammatesAsync(teamID)
	}
}

func (h *localChatRuntimeHost) projectTeamRunTerminalState(teamID string) {
	if h == nil || strings.TrimSpace(teamID) == "" {
		return
	}
	projector, ok := h.TeamStore.(team.TeamRunLifecycleSynchronizer)
	if !ok || projector == nil {
		return
	}
	if err := projector.SyncTeamRunTerminalState(context.Background(), teamID); err != nil {
		logpkg.Warnf("team.run.projection.failed team_id=%s: %v", teamID, err)
	}
}

func (c *localTeamLifecycleService) PublishStoredTerminalEvents(teamID string) {
	if c == nil || c.Host == nil || c.Host.TeamStore == nil {
		return
	}
	ctx := context.Background()
	teamID = strings.TrimSpace(teamID)
	record, err := c.Host.TeamStore.GetTeam(ctx, teamID)
	if err != nil || record == nil || record.Status == team.TeamStatusActive {
		return
	}
	// Retry from the durable Team state even if the summary has fallen outside
	// the bounded replay window or this process missed the live notifications.
	if team.IsTerminalTeamStatus(record.Status) {
		c.Host.projectTeamRunTerminalState(teamID)
	}
	events, err := c.Host.TeamStore.ListTeamEvents(ctx, team.TeamEventFilter{
		TeamID: teamID,
		Limit:  16,
	})
	if err != nil {
		return
	}
	for _, event := range events {
		if !isReplayableTeamLifecycleEvent(event.Type) {
			continue
		}
		c.Host.dispatchTeamLifecycleEvent(event.TeamEvent, false)
	}
	// Mirroring a summary writes assistant history. A historical page can
	// contain superseded text or omit the actual outcome entirely.
	if team.IsTerminalTeamStatus(record.Status) {
		summary, err := team.ReadTeamSummary(ctx, c.Host.TeamStore, teamID, record.Status)
		if err == nil && summary.Event != nil && summary.Text != "" {
			c.Host.dispatchTeamLifecycleEvent(summary.Event.TeamEvent, false)
		}
	}
}

func isReplayableTeamLifecycleEvent(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "task.completed", "task.failed", "team.completed":
		return true
	default:
		return false
	}
}

func (c *localTeamLifecycleService) WaitForTerminal(ctx context.Context, teamID string) error {
	if c == nil || c.Host == nil || c.Host.TeamStore == nil {
		return nil
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return nil
	}
	ticker := time.NewTicker(noInteractiveTeamDrainPollInterval)
	defer ticker.Stop()

	for {
		settled, err := c.RunSettled(ctx, teamID)
		if err == nil && settled {
			c.PublishStoredTerminalEvents(teamID)
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (c *localTeamLifecycleService) Pending(ctx context.Context, teamID string) bool {
	teamID = strings.TrimSpace(teamID)
	if c == nil || c.Host == nil || teamID == "" {
		return false
	}
	if c.Host.TeamStore == nil {
		return c.hasTeamLoop(teamID)
	}
	settled, err := c.RunSettled(ctx, teamID)
	if err == nil {
		return !settled
	}
	return c.hasTeamLoop(teamID)
}

func (c *localTeamLifecycleService) SyncLoops() {
	if c == nil || c.supervisor == nil {
		return
	}
	_ = c.supervisor.Reconcile(context.Background())
}

func (c *localTeamLifecycleService) desiredTeamIDs(ctx context.Context) ([]string, error) {
	if c == nil || c.Host == nil || c.Host.TeamStore == nil {
		return nil, nil
	}
	teams, err := c.Host.TeamStore.ListTeams(ctx, team.TeamFilter{Status: team.TeamStatusActive})
	if err != nil {
		return nil, err
	}
	leadSessionID := c.hostLeadSessionID()
	activeTeamID := c.hostActiveTeamID()
	desired := make([]string, 0, len(teams))
	for _, item := range teams {
		teamID := strings.TrimSpace(item.ID)
		if teamID == "" {
			continue
		}
		if !teamBelongsToHostLead(item, leadSessionID, activeTeamID) {
			continue
		}
		c.ensureRunnableTeam(ctx, item)
		desired = append(desired, teamID)
	}
	return desired, nil
}

// ownerAllowed consults the durable orchestrator lease before starting a loop.
// The authoritative acquire/renew fence remains inside RunWithWake.
func (c *localTeamLifecycleService) ownerAllowed(ctx context.Context, teamID string) bool {
	if c == nil || c.Host == nil {
		return false
	}
	ensureLocalTeamOrchestratorOwner(c.Host)
	ownerID := ""
	if c.Host.Orchestrator != nil {
		ownerID = strings.TrimSpace(c.Host.Orchestrator.OwnerID)
	}
	return runtimehost.TeamOwnerAllowed(ctx, c.Host.TeamStore, teamID, ownerID, time.Now().UTC())
}

func (c *localTeamLifecycleService) StopLoops() {
	if c == nil || c.supervisor == nil {
		return
	}
	c.supervisor.Stop()
}

func (c *localTeamLifecycleService) StopLoop(teamID string) {
	if c == nil || c.supervisor == nil {
		return
	}
	c.supervisor.StopLoop(teamID, "explicit_stop")
}

func (c *localTeamLifecycleService) RunSettled(ctx context.Context, teamID string) (bool, error) {
	if c == nil || c.Host == nil || c.Host.TeamStore == nil {
		return true, nil
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return true, nil
	}
	record, err := c.Host.TeamStore.GetTeam(ctx, teamID)
	if err != nil {
		return false, err
	}
	if record == nil {
		return true, nil
	}
	if record.Status == team.TeamStatusActive {
		// Stale-active 团队（进程异常退出或团队结束时状态未持久化遗留）的
		// 终止判定不在这里做：运行中进程可能正处于中断/暂停窗口（任务已
		// cancelled 而团队尚未 pause），此时误 reconcile 会提前终结团队。
		// stale 探测只发生在启动早期 —— 见 restoreLocalRuntimeHostTeamState
		// 中的 one-shot 探测（新进程必无 live loop）。
		return false, nil
	}
	if record.Status == team.TeamStatusPaused {
		// Paused is a resumable control state, not foreground work. In
		// particular, stale runtime-session rows from the previous process must
		// not keep the composer blocked after startup has paused an orphaned
		// empty team. A still-live loop remains the only reason to wait.
		return !c.hasTeamLoop(teamID), nil
	}
	if c.hasTeamLoop(teamID) {
		return false, nil
	}
	if team.IsTerminalTeamStatus(record.Status) {
		settled, err := c.terminalSummarySettled(ctx, teamID, record.Status)
		if err != nil || !settled {
			return false, err
		}
	}
	if c.Host.RuntimeStore == nil {
		return true, nil
	}

	sessionIDs, err := c.teamSessionIDs(ctx, teamID)
	if err != nil {
		return false, err
	}
	for _, sessionID := range sessionIDs {
		state, stateErr := c.Host.RuntimeStore.LoadState(ctx, sessionID)
		if stateErr != nil || state == nil {
			continue
		}
		if shouldIgnoreAmbientTeamRuntimeState(state, teamID) {
			continue
		}
		switch state.Status {
		case runtimechat.SessionRunning, runtimechat.SessionWaitingApproval, runtimechat.SessionWaitingInput, runtimechat.SessionRewinding:
			return false, nil
		}
	}
	return true, nil
}

func (c *localTeamLifecycleService) terminalSummarySettled(ctx context.Context, teamID string, status team.TeamStatus) (bool, error) {
	if c == nil || c.Host == nil || c.Host.TeamStore == nil {
		return true, nil
	}
	summary, err := team.ReadTeamSummary(ctx, c.Host.TeamStore, teamID, status)
	if err != nil {
		return false, err
	}
	if summary.State != team.TeamRunSummaryPending {
		// A failed attempt or explicit cancellation also ends the summary
		// wait. RunSettled still checks live sessions.
		return true, nil
	}
	if orchestrator := c.Host.Orchestrator; orchestrator != nil && orchestrator.LeadPlanner != nil {
		// A configured lead planner owns summary generation. Treat the short
		// status-to-summary interval as unsettled instead of racing it with a
		// fallback summary from the lifecycle observer.
		return false, nil
	}

	if _, err := team.ReconcileTerminalTeamState(ctx, c.terminalTeamServices(), strings.TrimSpace(teamID)); err != nil {
		return false, err
	}
	summary, err = team.ReadTeamSummary(ctx, c.Host.TeamStore, teamID, status)
	if err != nil {
		return false, err
	}
	return summary.State != team.TeamRunSummaryPending, nil
}

// terminalTeamServices builds the terminal-state reconciliation collaborators
// shared by startup recovery and terminalSummarySettled.
func (c *localTeamLifecycleService) terminalTeamServices() team.TerminalTeamServices {
	services := team.TerminalTeamServices{
		Store:               c.Host.TeamStore,
		IgnoreBusyTeammates: true,
		OnTerminal:          c.Host.reportTerminalTeamMailbox,
	}
	if orchestrator := c.Host.Orchestrator; orchestrator != nil {
		services.Planner = orchestrator.LeadPlanner
		services.Mailbox = orchestrator.Mailbox
		services.Events = orchestrator.Events
	}
	return services
}

func (c *localTeamLifecycleService) closeTerminalTeammatesAsync(teamID string) {
	if c == nil || c.Host == nil || strings.TrimSpace(teamID) == "" {
		return
	}
	go func() {
		waitCtx, cancel := context.WithTimeout(context.Background(), terminalTeammateCleanupWaitTimeout)
		_ = c.waitForTerminalCleanupReady(waitCtx, teamID)
		cancel()
		_ = c.closeTerminalTeammates(context.Background(), teamID)
	}()
}

// reconcileStaleAmbientTeams performs a one-shot stale-active team detection
// during startup (restoreLocalRuntimeHostTeamState, before team loops are
// synced). A team record stuck at TeamStatusActive does not necessarily mean
// the team is still running: an abnormal process exit or a team finishing
// right before persistence leaves an active record behind. Without this
// pass, resume would block the main loop forever on waitForTeamTerminal
// (Pending==true) — the unified renderer shows an execution state and the
// prompt never renders.
//
// It is safe here (unlike in RunSettled) because a fresh process has no live
// team loop yet: ReconcileTerminalTeamState only terminates teams whose tasks
// are all terminal, so genuinely running teams stay active and are resumed by
// the subsequent syncTeamLifecycleLoops.
func reconcileStaleAmbientTeams(session *ChatSession) {
	if session == nil || session.LocalRuntimeHost == nil || session.LocalRuntimeHost.TeamStore == nil {
		return
	}
	lifecycle, ok := session.LocalRuntimeHost.teamLifecycleService().(*localTeamLifecycleService)
	if !ok || lifecycle == nil {
		return
	}
	binding := resolvedInteractiveTeamBinding(session)
	if binding == nil || strings.TrimSpace(binding.TeamID) == "" {
		return
	}
	teamID := strings.TrimSpace(binding.TeamID)
	if lifecycle.hasTeamLoop(teamID) {
		// 本进程已有 live loop：不是 stale，由 loop 正常收尾。
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), chatInterruptCleanupTimeout)
	defer cancel()
	record, err := session.LocalRuntimeHost.TeamStore.GetTeam(ctx, teamID)
	if err != nil || record == nil || record.Status != team.TeamStatusActive {
		return
	}
	tasks, err := session.LocalRuntimeHost.TeamStore.ListTasks(ctx, team.TaskFilter{TeamID: teamID})
	if err != nil {
		return
	}
	if len(tasks) == 0 {
		// ReconcileTerminalTeamState deliberately keeps an empty active team
		// non-terminal because an in-process caller may still add its first
		// task. During fresh-process recovery there is no live loop and no work
		// to resume, so keeping it active creates an unresolvable prompt wait.
		// Pause rather than cancel it: the durable shell remains available for
		// an explicit later resume, while Pending no longer hides the composer.
		_ = session.LocalRuntimeHost.TeamStore.UpdateTeamStatus(ctx, teamID, team.TeamStatusPaused)
		return
	}
	// Best-effort：探测失败不阻断启动，既有等待路径按原逻辑继续。
	_, _ = team.ReconcileTerminalTeamState(ctx, lifecycle.terminalTeamServices(), teamID)
}

// suspendRestoredAmbientTeamForInteractiveResume parks a team that a previous
// process left active so that an interactive resume returns to the
// waiting-for-input state instead of immediately re-driving the old execution.
//
// Resume restores the ambient team binding and then restarts the team
// lifecycle loop (restoreLocalRuntimeHostTeamState -> syncTeamLifecycleLoops).
// With an active team the lifecycle keeps reporting Pending()==true, so
// waitForInteractivePromptReady blocks in waitForTeamTerminal and
// shouldDisplayInteractivePrompt never renders the ">" composer: the UI shows
// an execution state while the user cannot type anything. Parking the restored
// team before the loop sync keeps the session idle until the user sends the
// next prompt, which is the documented contract of `aicli resume`
// ("restore the conversation, then wait for input"). Headless/JSON runs
// deliberately keep the previous behaviour: restored teams keep running to
// terminal and are drained with a timeout by awaitNoInteractiveLocalTeamDrain.
//
// The team is paused, never cancelled: the durable shell, its tasks and its
// lifecycle history remain available for an explicit later resume.
func suspendRestoredAmbientTeamForInteractiveResume(session *ChatSession) (string, bool) {
	if session == nil || session.LocalRuntimeHost == nil || session.LocalRuntimeHost.TeamStore == nil {
		return "", false
	}
	if !chatHostSessionInteractive(session) {
		return "", false
	}
	binding := resolvedInteractiveTeamBinding(session)
	if binding == nil {
		return "", false
	}
	teamID := strings.TrimSpace(binding.TeamID)
	if teamID == "" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), chatInterruptCleanupTimeout)
	defer cancel()
	record, err := session.LocalRuntimeHost.TeamStore.GetTeam(ctx, teamID)
	if err != nil || record == nil || record.Status != team.TeamStatusActive {
		return "", false
	}
	session.LocalRuntimeHost.suspendAmbientTeam(ctx, teamID, "resume_waiting_input",
		"cancelled by interactive resume (session parked in waiting-input state)")
	if active := chatSessionActiveTeam(session); active != nil && strings.EqualFold(strings.TrimSpace(active.TeamID), teamID) {
		setChatActiveTeam(session, nil)
	}
	// The parked team is settled now, so this clears the ambient run metadata
	// that would otherwise re-bind it from the durable runtime state.
	_ = syncAmbientTeamLifecycleState(session)
	// 双保险：只要 AmbientRunMeta 还在，syncAmbientTeamLifecycleState 就可能用旧
	// metadata 把 binding 写回运行上下文（chat_team_drain.go 的 binding 归一路径）。
	// 团队已 paused，这里再清一次，保证恢复后不会残留"仍在执行的团队"。
	if active := chatSessionActiveTeam(session); active != nil && strings.EqualFold(strings.TrimSpace(active.TeamID), teamID) {
		setChatActiveTeam(session, nil)
	}
	logpkg.Infof("AICLI resume parked restored ambient team %s: waiting for user input", teamID)
	return teamID, true
}

// resumeTeamSuspendedNotice is the user-visible explanation for a team parked
// by an interactive resume. It is one-shot: /resume renders it through the
// resume confirmation document (or printResumeSuccess in the legacy path).
func resumeTeamSuspendedNotice(teamID string) string {
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return ""
	}
	return fmt.Sprintf("[resume] 检测到上次未完成的团队执行（team %s），已暂停并回到等待输入状态；发送新消息即可继续对话。", teamID)
}

func setChatResumeTeamNotice(session *ChatSession, notice string) {
	if session == nil {
		return
	}
	session.runtimeCtxMu.Lock()
	session.resumeTeamNotice = strings.TrimSpace(notice)
	session.runtimeCtxMu.Unlock()
}

func chatResumeTeamNotice(session *ChatSession) string {
	if session == nil {
		return ""
	}
	session.runtimeCtxMu.Lock()
	defer session.runtimeCtxMu.Unlock()
	return session.resumeTeamNotice
}

func (c *localTeamLifecycleService) waitForTerminalCleanupReady(ctx context.Context, teamID string) error {
	teamID = strings.TrimSpace(teamID)
	if c == nil || c.Host == nil || teamID == "" {
		return nil
	}
	ticker := time.NewTicker(noInteractiveTeamDrainPollInterval)
	defer ticker.Stop()
	for {
		settled, err := c.RunSettled(ctx, teamID)
		if err == nil && settled {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (c *localTeamLifecycleService) closeTerminalTeammates(ctx context.Context, teamID string) error {
	if c == nil || c.Host == nil || c.Host.TeamStore == nil {
		return nil
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return nil
	}
	record, err := c.Host.TeamStore.GetTeam(ctx, teamID)
	if err != nil {
		return err
	}
	if record == nil || record.Status == team.TeamStatusActive {
		return nil
	}
	leadSessionID := strings.TrimSpace(record.LeadSessionID)
	teammates, err := c.Host.TeamStore.ListTeammates(ctx, teamID)
	if err != nil {
		return err
	}
	var closeErr error
	for _, teammate := range teammates {
		sessionID := strings.TrimSpace(teammate.SessionID)
		if sessionID == "" {
			continue
		}
		if leadSessionID != "" && strings.EqualFold(sessionID, leadSessionID) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(teammate.ID), "lead") {
			continue
		}
		if err := c.closeLocalRuntimeSession(ctx, leadSessionID, sessionID); err != nil && closeErr == nil {
			closeErr = err
		}
	}
	return closeErr
}

func (c *localTeamLifecycleService) closeLocalRuntimeSession(ctx context.Context, leadSessionID, sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if c == nil || c.Host == nil || sessionID == "" {
		return nil
	}
	registry := c.Host.ActorRegistry
	if registry == nil {
		registry = newLocalActorRegistry(c.Host)
	}
	// Membership was resolved from the durable terminal Team above. This
	// internal cleanup route must not reuse subagent_close's model caller/scope
	// resolver: Team members need not be ordinary child-session descendants.
	// Still use the same inbox protocol; only the recipient can close itself.
	if _, err := registry.loadLocalAgentSessionMetadata(ctx, sessionID); err != nil {
		if stderrors.Is(err, runtimechat.ErrSessionNotFound) {
			return nil
		}
		return err
	}
	_, err := registry.queueLocalAgentSignal(ctx, leadSessionID, sessionID, toolbroker.AgentMailboxSignalClose, "")
	return err
}

func (c *localTeamLifecycleService) teamSessionIDs(ctx context.Context, teamID string) ([]string, error) {
	if c == nil || c.Host == nil || c.Host.TeamStore == nil {
		return nil, nil
	}
	record, err := c.Host.TeamStore.GetTeam(ctx, teamID)
	if err != nil {
		return nil, err
	}

	sessionIDs := map[string]struct{}{}
	if record != nil && strings.TrimSpace(record.LeadSessionID) != "" {
		sessionIDs[strings.TrimSpace(record.LeadSessionID)] = struct{}{}
	}
	teammates, err := c.Host.TeamStore.ListTeammates(ctx, teamID)
	if err != nil {
		return nil, err
	}
	for _, teammate := range teammates {
		if sessionID := strings.TrimSpace(teammate.SessionID); sessionID != "" {
			sessionIDs[sessionID] = struct{}{}
		}
	}

	resolved := make([]string, 0, len(sessionIDs))
	for sessionID := range sessionIDs {
		resolved = append(resolved, sessionID)
	}
	return resolved, nil
}

func (c *localTeamLifecycleService) hostLeadSessionID() string {
	if c == nil || c.Host == nil || c.Host.BaseSession == nil || c.Host.BaseSession.RuntimeSession == nil {
		return ""
	}
	return strings.TrimSpace(c.Host.BaseSession.RuntimeSession.ID)
}

func (c *localTeamLifecycleService) hostActiveTeamID() string {
	if c == nil || c.Host == nil || c.Host.BaseSession == nil {
		return ""
	}
	activeTeam := chatSessionActiveTeam(c.Host.BaseSession)
	if activeTeam == nil {
		return ""
	}
	return strings.TrimSpace(activeTeam.TeamID)
}

func teamBelongsToHostLead(record team.Team, leadSessionID, activeTeamID string) bool {
	teamID := strings.TrimSpace(record.ID)
	leadSessionID = strings.TrimSpace(leadSessionID)
	activeTeamID = strings.TrimSpace(activeTeamID)
	recordLeadSessionID := strings.TrimSpace(record.LeadSessionID)
	if leadSessionID == "" {
		if activeTeamID == "" {
			return true
		}
		return strings.EqualFold(teamID, activeTeamID)
	}
	if strings.EqualFold(recordLeadSessionID, leadSessionID) {
		return true
	}
	return recordLeadSessionID == "" && activeTeamID != "" && strings.EqualFold(teamID, activeTeamID)
}

func (c *localTeamLifecycleService) ensureRunnableTeam(ctx context.Context, record team.Team) {
	if c == nil || c.Host == nil || c.Host.TeamStore == nil {
		return
	}
	teamID := strings.TrimSpace(record.ID)
	if teamID == "" {
		return
	}
	teammates, err := c.Host.TeamStore.ListTeammates(ctx, teamID)
	if err != nil || len(teammates) > 0 {
		return
	}
	tasks, err := c.Host.TeamStore.ListTasks(ctx, team.TaskFilter{
		TeamID: teamID,
		Status: []team.TaskStatus{team.TaskStatusPending, team.TaskStatusReady, team.TaskStatusRunning},
	})
	if err != nil || len(tasks) == 0 {
		return
	}
	for _, teammate := range synthesizeLocalRunnableTeammates(teamID, tasks, record.MaxTeammates) {
		_, _ = c.Host.TeamStore.UpsertTeammate(ctx, teammate)
	}
}

func synthesizeLocalRunnableTeammates(teamID string, tasks []team.Task, maxTeammates int) []team.Teammate {
	seen := make(map[string]struct{}, len(tasks))
	teammates := make([]team.Teammate, 0, len(tasks))
	for _, task := range tasks {
		if task.Assignee == nil {
			continue
		}
		assignee := strings.TrimSpace(*task.Assignee)
		if assignee == "" {
			continue
		}
		key := strings.ToLower(assignee)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		teammates = append(teammates, buildSyntheticLocalTeammate(teamID, assignee, assignee))
	}
	if len(teammates) > 0 {
		return teammates
	}

	count := len(tasks)
	if maxTeammates > 0 && count > maxTeammates {
		count = maxTeammates
	}
	for index := 0; index < count; index++ {
		id := fmt.Sprintf("mate-%d", index+1)
		teammates = append(teammates, buildSyntheticLocalTeammate(teamID, id, fmt.Sprintf("Teammate %d", index+1)))
	}
	return teammates
}

func buildSyntheticLocalTeammate(teamID, id, name string) team.Teammate {
	segment := normalizeLocalSessionSegment(firstNonEmptyChatValue(id, name))
	if segment == "" {
		segment = "mate"
	}
	return team.Teammate{
		ID:        strings.TrimSpace(id),
		TeamID:    strings.TrimSpace(teamID),
		Name:      strings.TrimSpace(name),
		SessionID: strings.TrimSpace(teamID) + "__" + segment,
		State:     team.TeammateStateIdle,
	}
}

func (c *localTeamLifecycleService) hasTeamLoop(teamID string) bool {
	return c != nil && c.supervisor != nil && c.supervisor.HasLoop(teamID)
}

func (c *localTeamLifecycleService) runTeamLoop(ctx context.Context, teamID string, wake <-chan struct{}) error {
	if c == nil || c.Host == nil || c.Host.Orchestrator == nil {
		return nil
	}
	return c.Host.Orchestrator.RunWithWake(ctx, teamID, wake)
}

func (c *localTeamLifecycleService) publishTeamSupervisorEvent(event teamsupervisor.Event) {
	if c == nil || c.Host == nil {
		return
	}
	payload := map[string]interface{}{
		"team_id":       strings.TrimSpace(event.TeamID),
		"generation":    event.Generation,
		"restart_count": event.RestartCount,
		"reason":        strings.TrimSpace(event.Reason),
		"timestamp":     event.Timestamp.UTC().Format(time.RFC3339Nano),
	}
	switch event.Type {
	case "team.orchestrator.loop.started":
		payload["start_reason"] = event.Reason
	case "team.orchestrator.loop.stopped", "team.orchestrator.loop.error":
		payload["stop_reason"] = event.Reason
	}
	if event.Error != "" {
		payload["error"] = event.Error
	}
	if !event.NextRestartAt.IsZero() {
		payload["next_restart_at"] = event.NextRestartAt.UTC().Format(time.RFC3339Nano)
	}
	c.Host.dispatchTeamLifecycleEvent(team.TeamEvent{
		Type:      strings.TrimSpace(event.Type),
		TeamID:    strings.TrimSpace(event.TeamID),
		Payload:   payload,
		Timestamp: event.Timestamp,
	}, false)
}

func (c *localTeamLifecycleService) supervisorSnapshot() teamsupervisor.Snapshot {
	if c == nil || c.supervisor == nil {
		return teamsupervisor.Snapshot{}
	}
	return c.supervisor.Snapshot()
}
