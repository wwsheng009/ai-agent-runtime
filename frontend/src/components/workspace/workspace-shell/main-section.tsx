// 由 components/workspace/workspace-shell.tsx 机械拆分而来（P0-2），仅搬迁不改语义。

import { Suspense, useState } from "react";
import { WorkspaceDirectoryAddDialog } from "@/components/workspace/workspace-directory-add-dialog";

import { MessageComposer } from "@/components/workspace/message-composer";
import { ComposerContextUsageControl } from "@/components/workspace/composer-context-usage-control";
import { ComposerPermissionModeControl } from "@/components/workspace/composer-permission-mode-control";
import { ComposerProfileControl } from "@/components/workspace/composer-profile-control";
import { MessageList } from "@/components/workspace/message-list";
import { TodoPanel } from "@/components/workspace/task-panel";
import { JobsPanel } from "@/components/workspace/jobs-panel";
import { SessionAgentsPanel } from "@/components/workspace/session-agents-panel";
import { FilePreviewDialog } from "@/components/workspace/file-preview-dialog";
import { SubagentSessionDialog } from "@/components/workspace/trajectory/subagent-session-dialog";
import {
  TrajectoryView,
  WorkspaceSkillsSurface,
} from "@/components/workspace/workspace-shell/lazy-surfaces";
import { type WorkspaceMainSectionProps } from "@/components/workspace/workspace-shell/main-section-props";
import { WorkspaceMainSectionCommandDialogs } from "@/components/workspace/workspace-shell/main-section-command-dialogs";
import { SessionInteractionDock } from "@/components/workspace/workspace-shell/session-interaction-dock";
import { TurnFeedback } from "./turn-feedback";
import { NewThreadPlaceholder } from "@/components/workspace/workspace-shell/new-thread-placeholder";
import { useWorkspaceMainSectionController } from "@/components/workspace/workspace-shell/use-main-section-controller";
import { WorkspaceViewTabBar } from "@/components/workspace/workspace-shell/view-tab-bar";
import { WorkspaceShellTopbar } from "@/components/workspace/workspace-shell-topbar";
import { cn } from "@/lib/utils";

// 流式正文增长时，Chrome 会在布局中反复为整列解析容器单位。
// 只在主区宽度变化时更新列宽，侧栏拖拽也能生效，无需重渲染工作区。
function observeChatColumn(node: HTMLDivElement | null) {
  if (!node || typeof ResizeObserver === "undefined") {
    return;
  }
  let lastWidth = 0;
  const observer = new ResizeObserver(([entry]) => {
    const width = entry.contentRect.width;
    if (width > 0 && width !== lastWidth) {
      lastWidth = width;
      node.style.setProperty("--app-chat-column-width", `${width}px`);
      node.style.containerType = "normal";
    }
  });
  observer.observe(node);
  return () => observer.disconnect();
}

export function WorkspaceMainSection(props: WorkspaceMainSectionProps) {
  const {
    backtrackError,
    backtrackNavigationActive,
    backtrackNotice,
    backtrackPendingMessageId,
    backtrackSelectedMessageId,
    branchError,
    branchPendingMessageId,
    canBacktrack,
    composerAttachments,
    composerOverlayHeight,
    composerOverlayRef,
    connectionStatus,
    density,
    draft,
    earlierLoader,
    handleOpenArtifact,
    isCompact,
    isNewThread,
    isResponding,
    liveTeamCount,
    messageListStyle,
    modelOptions,
    newThreadSuggestions,
    onAnswerPendingQuestion,
    onBacktrackToMessage,
    onBranchFromMessage,
    onDraftChange,
    onModelChange,
    onPendingPermissionModeChange,
    onPendingPermissionModeConfirmChange,
    onPendingProfileChange,
    onPlanDecision,
    onPlanNotesChange,
    onProviderChange,
    onReasoningEffortChange,
    onRefreshSession,
    onResolvePendingApproval,
    onRetryConnection,
    onSelectBacktrackNavigationMessage,
    onSelectWorkspaceDirectory,
    onAddWorkspaceDirectory,
    onStopResponding,
    onToggleRightRail,
    openSettings,
    pendingInteraction,
    pendingPermissionMode,
    pendingProfileRef,
    phase,
    plan,
    planActionPending,
    planNotesDraft,
    planStatusLabel,
    providerOptions,
    reasoningEffortDefault,
    reasoningEffortError,
    reasoningEffortOptions,
    rightRailOpen,
    runtimeModelsError,
    runtimeModelsLoading,
    runtimeSkills,
    runtimeSkillsError,
    runtimeSkillsLoading,
    selectedModel,
    selectedProvider,
    selectedReasoningEffort,
    selectedThread,
    sessionRefreshing,
    setMobileSidebarOpen,
    setViewMode,
    streamStalled,
    t,
    threadStatusLabel,
    threadSubtitle,
    trajectoryEarlier,
    trajectoryStore,
    transportLabel,
    viewMode,
  } = props;
  const {
    agentBreadcrumb,
    agentTranscriptTarget,
    agentsPanelOpen,
    agentsSessionId,
    chatSurfaceVisible,
    composerCommandSurface,
    composerNotice,
    composerReferenceGroups,
    composerSkillGroups,
    dismissComposerNotice,
    filePreview,
    handleComposerMenuStateChange,
    handleSubmit,
    handleProfileSwitch,
    jobs,
    jobsPanelOpen,
    jobsSessionId,
    parkedTurnView,
    runtimeProfileCatalog,
    sessionAgents,
    setAgentTranscriptTarget,
    setAgentsPanelOpen,
    setJobsPanelOpen,
    selectedTeam,
    setSelectedTeam,
    skillsSurfaceVisible,
    workspaceSelection,
  } = useWorkspaceMainSectionController(props);
  const [adding, setAdding] = useState(false);
  const missingDirectory = workspaceSelection?.selectedId &&
    !workspaceSelection.options.some((dir) => dir.id === workspaceSelection.selectedId);

  return (
    <section
      id="workspace-preview"
      className="relative flex h-full min-h-0 flex-col overflow-hidden [background:var(--workspace-main-bg)]"
    >
      <WorkspaceShellTopbar
        agentBreadcrumb={agentBreadcrumb}
        agentDescendantCount={sessionAgents.tree.descendants.length}
        connectionStatus={connectionStatus}
        density={density}
        isNewThread={isNewThread}
        liveJobsCount={jobs.liveCount}
        liveTeamCount={liveTeamCount}
        onOpenAgents={
          agentsSessionId ? () => setAgentsPanelOpen(true) : undefined
        }
        onOpenJobs={jobsSessionId ? () => setJobsPanelOpen(true) : undefined}
        onOpenSidebar={() => setMobileSidebarOpen(true)}
        onOpenSettings={() => openSettings("appearance")}
        onRefreshSession={onRefreshSession}
        onRetryConnection={onRetryConnection}
        onToggleRightRail={onToggleRightRail}
        rightRailOpen={rightRailOpen}
        sessionRefreshing={sessionRefreshing}
        selectedThread={selectedThread}
        threadSubtitle={threadSubtitle}
        threadStatusLabel={threadStatusLabel}
        transportLabel={transportLabel}
      />

      {jobsPanelOpen && jobsSessionId ? (
        <JobsPanel
          controller={jobs}
          onClose={() => setJobsPanelOpen(false)}
          open={jobsPanelOpen}
        />
      ) : null}

      {agentsPanelOpen && agentsSessionId ? (
        <SessionAgentsPanel
          agents={sessionAgents}
          onClose={() => setAgentsPanelOpen(false)}
          onOpenTranscript={(target) => {
            // 下钻时先收起控制面弹层：两个弹层各自持有 Esc 生命周期
            // （useDialogLifecycle），叠加会出现「一次 Esc 关两层」的竞态；
            // 目录数据由 useSessionAgents 缓存，重开面板不会重复拉取。
            setAgentsPanelOpen(false);
            setAgentTranscriptTarget(target);
          }}
          open={agentsPanelOpen}
        />
      ) : null}

      <FilePreviewDialog
        composerInsetPx={composerOverlayHeight}
        preview={filePreview}
      />

      <SubagentSessionDialog
        onClose={() => setAgentTranscriptTarget(null)}
        target={agentTranscriptTarget}
      />

      <div
        className={cn(
          "flex min-h-0 flex-1 justify-center overflow-hidden",
          isNewThread
            ? "items-center pb-4 pt-14"
            : isCompact
              ? "pt-[2.95rem]"
              : "pt-[3.2rem]",
        )}
      >
        <div
          ref={observeChatColumn}
          className="app-chat-column relative flex h-full min-h-0 w-full flex-col [container-type:inline-size]"
        >
          {!isNewThread ? (
            <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
              <WorkspaceViewTabBar
                onSelectViewMode={setViewMode}
                t={t}
                trajectoryAvailable={Boolean(trajectoryStore)}
                viewMode={viewMode}
              />
              {skillsSurfaceVisible ? (
                <Suspense fallback={null}>
                  <WorkspaceSkillsSurface />
                </Suspense>
              ) : viewMode === "chat" || !trajectoryStore ? (
                <MessageList
                  artifacts={selectedThread.artifacts}
                  backtrackError={backtrackError}
                  backtrackNotice={backtrackNotice}
                  backtrackPendingMessageId={backtrackPendingMessageId}
                  backtrackNavigationActive={backtrackNavigationActive}
                  backtrackSelectedMessageId={backtrackSelectedMessageId}
                  branchError={branchError}
                  branchPendingMessageId={branchPendingMessageId}
                  canBacktrack={canBacktrack}
                  className={cn(
                    "h-full px-3 sm:px-4 lg:px-5",
                    isCompact ? "pt-3" : "pt-4",
                  )}
                  connectionStatus={connectionStatus}
                  contentClassName={cn(
                    // 列宽由 message-list 的宽度轴（W）提供，此处只覆盖行间距。
                    isCompact ? "gap-4" : "gap-6",
                  )}
                  earlierLoader={earlierLoader}
                  hasPendingApproval={Boolean(pendingInteraction)}
                  isResponding={isResponding}
                  messages={selectedThread.messages}
                  onBacktrackToMessage={onBacktrackToMessage}
                  onBranchFromMessage={onBranchFromMessage}
                  onPreviewFilePath={filePreview.open}
                  onRetryConnection={onRetryConnection}
                  onSelectBacktrackNavigationMessage={
                    onSelectBacktrackNavigationMessage
                  }
                  onSelectArtifact={handleOpenArtifact}
                  phase={phase}
                  scrollMemoryKey={
                    selectedThread.sessionId ?? selectedThread.id
                  }
                  streamStalled={streamStalled}
                  style={messageListStyle}
                  threadId={selectedThread.id}
                />
              ) : (
                <Suspense fallback={null}>
                  <TrajectoryView
                    className="h-full"
                    hasEarlier={trajectoryEarlier?.hasEarlier ?? false}
                    isLive={isResponding}
                    loadingEarlier={trajectoryEarlier?.loading ?? false}
                    onLoadEarlier={trajectoryEarlier?.onLoad}
                    sessionId={selectedThread.sessionId}
                    store={trajectoryStore}
                  />
                </Suspense>
              )}
            </div>
          ) : (
            <div className="flex min-h-0 flex-1 flex-col overflow-y-auto overscroll-contain px-3 sm:px-4">
              <NewThreadPlaceholder
                draft={draft}
                onDraftChange={onDraftChange}
                suggestions={newThreadSuggestions}
                t={t}
              />
            </div>
          )}

          {!isNewThread ? (
            <div
              aria-hidden="true"
              className="pointer-events-none absolute inset-x-0 bottom-0 z-20 px-3 sm:px-4 lg:px-5"
            >
              <div className="mx-auto h-16 w-full max-w-[var(--app-chat-content-width-composer)] [background:var(--workspace-fade-overlay)] blur-lg" />
            </div>
          ) : null}

          <div
            ref={composerOverlayRef}
            className={cn(
              "pointer-events-none z-30 px-3 sm:px-4 lg:px-5",
              isNewThread
                ? "relative inset-auto mx-auto w-full shrink-0 pb-0 max-h-[calc(100%-4.5rem)] overflow-y-auto has-[[data-composer-menu]]:overflow-visible"
                : "absolute inset-x-0 bottom-0 max-h-full overflow-y-auto pb-3 has-[[data-composer-menu]]:overflow-visible",
            )}
          >
            {chatSurfaceVisible ? (
              <>
                {/* 任务面板（方案 §6.1）：浮在审批条与输入卡之上，不可见时自渲染为 null。 */}
                <TodoPanel
                  sessionId={selectedThread.sessionId}
                  snapshot={selectedThread.todoSnapshot}
                />
                {/* 批次 F2 + §4.6：停靠卡 = W − 32px（plan/托管状态行 + 待交互卡片，同一条宽度轴）。 */}
                <TurnFeedback />
                <SessionInteractionDock
                  interaction={pendingInteraction ?? null}
                  onAnswerQuestion={onAnswerPendingQuestion}
                  onPlanDecision={onPlanDecision}
                  onPlanNotesChange={onPlanNotesChange}
                  onResolveApproval={onResolvePendingApproval}
                  parkedTurn={parkedTurnView}
                  plan={plan ?? null}
                  planActionPending={planActionPending}
                  planNotesDraft={planNotesDraft}
                  planStatusLabel={planStatusLabel}
                  sessionId={selectedThread.sessionId}
                />
                {/* 批次 F2：输入卡 = W + 32px（比转录列宽一档）。 */}
                <div className="pointer-events-auto mx-auto w-full max-w-[var(--app-chat-content-width-composer)]">
                  {workspaceSelection && (
                    <div className="mb-1 flex items-center gap-2 text-xs">
                      <select className="min-w-0 flex-1 truncate bg-surface-solid p-1"
                        aria-label={workspaceSelection.label}
                        aria-invalid={!!missingDirectory}
                        title={workspaceSelection.options.find((dir) => dir.id === workspaceSelection.selectedId)?.path}
                        value={workspaceSelection.selectedId ?? ""}
                        onChange={(e) => onSelectWorkspaceDirectory?.(e.target.value || null)}>
                        <option value="">{t("composer.menu.workspaceDefault")}</option>
                        {missingDirectory && <option value={workspaceSelection.selectedId ?? ""}>{t("composer.menu.workspaceMissing")}</option>}
                        {workspaceSelection.options.map((dir) =>
                          <option key={dir.id} value={dir.id}>{dir.label === dir.path ? dir.path : `${dir.label} — ${dir.path}`}</option>)}
                      </select>
                      <button type="button" className="shrink-0 p-1 underline" onClick={() => setAdding(true)}>
                        {t("composer.menu.workspaceAdd")}
                      </button>
                      <WorkspaceDirectoryAddDialog open={adding} onClose={() => setAdding(false)} onAdd={onAddWorkspaceDirectory} />
                    </div>
                  )}
                  {workspaceSelection?.statusText && <div role="status" className="text-xs">
                    {workspaceSelection.statusText}
                  </div>}
                  <MessageComposer
                    attachments={composerAttachments}
                    commands={composerCommandSurface.commands}
                    commandResultNotice={composerNotice}
                    contextUsageControl={
                      <ComposerContextUsageControl
                        isResponding={isResponding}
                        lastRuntimeEventType={
                          selectedThread.lastRuntimeEventType
                        }
                        runtimeEventCount={selectedThread.runtimeEventCount}
                        sessionId={selectedThread.sessionId}
                      />
                    }
                    density={density}
                    draft={draft}
                    focusKey={selectedThread.sessionId ?? selectedThread.id}
                    hasSession={Boolean(selectedThread.sessionId)}
                    isNewThread={isNewThread}
                    isResponding={isResponding}
                    modelOptions={modelOptions}
                    modelSources={props.runtimeModels?.providers.find((provider) =>
                      provider.name === selectedProvider)?.model_sources}
                    onMenuStateChange={handleComposerMenuStateChange}
                    reasoningEffortDefault={reasoningEffortDefault}
                    reasoningEffortError={reasoningEffortError}
                    reasoningEffortOptions={reasoningEffortOptions}
                    referenceGroups={composerReferenceGroups}
                    skillGroups={composerSkillGroups}
                    workspaceSelection={workspaceSelection && { ...workspaceSelection, options: [
                      { id: ":register", label: t("composer.menu.workspaceAdd"), path: "" },
                      ...workspaceSelection.options,
                    ] }}
                    onWorkspaceSelect={(id) => id === ":register" ? setAdding(true) : onSelectWorkspaceDirectory?.(id)}
                    onModelChange={onModelChange}
                    onProviderChange={onProviderChange}
                    onReasoningEffortChange={onReasoningEffortChange}
                    permissionModeControl={
                      <ComposerPermissionModeControl
                        isNewThread={isNewThread}
                        lastRuntimeEventType={
                          selectedThread.lastRuntimeEventType
                        }
                        onPendingModeChange={onPendingPermissionModeChange}
                        onPendingModeConfirmChange={
                          onPendingPermissionModeConfirmChange
                        }
                        pendingMode={pendingPermissionMode}
                        runtimeEventCount={selectedThread.runtimeEventCount}
                        sessionId={selectedThread.sessionId}
                      />
                    }
                    profileControl={
                      <ComposerProfileControl
                        catalog={runtimeProfileCatalog.catalog}
                        catalogError={runtimeProfileCatalog.error}
                        isNewThread={isNewThread}
                        onSwitch={handleProfileSwitch}
                        onPendingProfileChange={onPendingProfileChange}
                        pendingProfileRef={pendingProfileRef}
                        profileName={selectedThread.profileName}
                        profileRef={selectedThread.profileRef}
                        sessionId={selectedThread.sessionId}
                      />
                    }
                    providerOptions={providerOptions}
                    runtimeModelsError={runtimeModelsError}
                    runtimeModelsLoading={runtimeModelsLoading}
                    selectedModel={selectedModel}
                    selectedProvider={selectedProvider}
                    selectedReasoningEffort={selectedReasoningEffort}
                    transport={selectedThread.transport}
                    onCommand={composerCommandSurface.onCommand}
                    onDismissCommandResult={dismissComposerNotice}
                    onDraftChange={onDraftChange}
                    onStop={onStopResponding}
                    onSubmit={handleSubmit}
                    onTeamSelect={setSelectedTeam}
                    selectedTeam={selectedTeam}
                  />
                </div>
              </>
            ) : null}
          </div>
        </div>
      </div>
      <WorkspaceMainSectionCommandDialogs
        commandSurface={composerCommandSurface}
        onModelChange={onModelChange}
        profileCatalog={runtimeProfileCatalog}
        runtimeModelsError={runtimeModelsError}
        runtimeModelsLoading={runtimeModelsLoading}
        runtimeSkills={runtimeSkills}
        runtimeSkillsError={runtimeSkillsError}
        runtimeSkillsLoading={runtimeSkillsLoading}
        selectedModel={selectedModel}
        selectedProvider={selectedProvider}
      />
    </section>
  );
}
