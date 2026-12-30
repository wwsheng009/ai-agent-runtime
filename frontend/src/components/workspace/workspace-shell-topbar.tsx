import {
  CalendarClockIcon,
  ChartNoAxesCombinedIcon,
  DatabaseIcon,
  EyeIcon,
  FlaskConicalIcon,
  LinkIcon,
  ListChecksIcon,
  MessageSquarePlusIcon,
  MoreHorizontalIcon,
  NetworkIcon,
  PanelLeftOpenIcon,
  PanelRightCloseIcon,
  PanelRightOpenIcon,
  RadioTowerIcon,
  RefreshCwIcon,
  Settings2Icon,
  SquarePenIcon,
  TerminalSquareIcon,
  WifiOffIcon,
  type LucideIcon,
} from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { SessionGoalIndicator } from "@/components/workspace/session-goal-indicator";
import { buttonVariants } from "@/components/ui/button-variants";
import { Button } from "@/components/ui/button";
import { ConnectionStatusBadge } from "@/components/ui/connection-status-badge";
import {
  getThreadStatusKind,
  getThreadTransportKind,
  type WorkspaceThreadStatusKind,
  type WorkspaceThreadTransportKind,
} from "@/components/workspace/workspace-shell-shared";
import { type Thread } from "@/data/mock";
import { useConnectionStatusLabels } from "@/hooks/workspace/use-connection-status-labels";
import { type ConnectionStatus } from "@/lib/connection-status";
import { cn } from "@/lib/utils";
import { useTranslation } from "react-i18next";

/**
 * 传输通道的图标 / 配色：颜色复用 `--connection-*` 语义 token（亮暗主题都保持可读），
 * 文本一律只走 tooltip（`title`）与无障碍标签，顶栏不再为它留一行文字宽度。
 */
const TRANSPORT_ICONS: Record<WorkspaceThreadTransportKind, LucideIcon> = {
  live: RadioTowerIcon,
  error: WifiOffIcon,
  seeded: FlaskConicalIcon,
};

const TRANSPORT_TONE_CLASSNAMES: Record<WorkspaceThreadTransportKind, string> = {
  live: "text-connection-online",
  error: "text-connection-offline",
  seeded: "text-muted-foreground",
};

/**
 * 线程状态（已附着 / 仅有本地预览 / 空白新会话）的图标与配色：
 * 状态名与解释只放 tooltip（`title`）与无障碍标签，正文不占文字宽度。
 * 已附着沿用侧栏「已附着运行时会话」的金色口径，一眼与传输图标区分开。
 */
const THREAD_STATUS_ICONS: Record<WorkspaceThreadStatusKind, LucideIcon> = {
  attached: LinkIcon,
  preview: EyeIcon,
  new: SquarePenIcon,
};

const THREAD_STATUS_TONE_CLASSNAMES: Record<WorkspaceThreadStatusKind, string> = {
  attached: "border-accent-gold/24 bg-accent-gold/10 text-accent-gold",
  preview: "border-border bg-surface-soft text-muted-foreground",
  new: "border-accent-primary/30 bg-accent-primary/10 text-accent-primary",
};

type WorkspaceShellTopbarProps = {
  /** P2-1A：root → 当前会话的 lineage 链（≤1 段时不渲染面包屑）。 */
  agentBreadcrumb?: { label: string; path: string | null }[];
  /** P2-1A：后代目录条数（>0 时在入口按钮上显示计数）。 */
  agentDescendantCount?: number;
  /** P1-8：会话运行时流连接状态（未提供时不渲染状态条）。 */
  connectionStatus?: ConnectionStatus | null;
  density: "comfortable" | "compact";
  isNewThread?: boolean;
  /** P2-9：常驻状态条——当前 live（pending/running）后台任务数（0 时不渲染）。 */
  liveJobsCount?: number;
  liveTeamCount: number;
  onRetryConnection?: () => void;
  /** 刷新当前会话（重新拉取权威历史、运行时状态与列表投影；未提供时不渲染入口）。 */
  onRefreshSession?: () => void;
  /** P2-1A：打开后台任务面板（未提供时不渲染入口）。 */
  onOpenJobs?: () => void;
  /** P2-1A：打开子代理控制面（未提供时不渲染入口）。 */
  onOpenAgents?: () => void;
  onOpenSidebar: () => void;
  onOpenSettings: () => void;
  /** 折叠/展开右侧栏（条目 / 计划 / 还原 / 会话用量 合并为同一面板）。 */
  onToggleRightRail: () => void;
  rightRailOpen: boolean;
  /** 刷新在途：按钮禁用并转圈，避免重复触发。 */
  sessionRefreshing?: boolean;
  selectedThread: Thread;
  threadStatusLabel: string;
  transportLabel: string;
  threadSubtitle: string;
};

function visibleMenuItems(menu: HTMLElement | null) {
  return Array.from(menu?.querySelectorAll<HTMLElement>('[role="menuitem"]') ?? [])
    .filter((item) => getComputedStyle(item).display !== "none");
}

export function WorkspaceShellTopbar({
  agentBreadcrumb,
  agentDescendantCount = 0,
  connectionStatus,
  density,
  isNewThread = false,
  liveJobsCount = 0,
  liveTeamCount,
  onOpenAgents,
  onOpenJobs,
  onRefreshSession,
  onRetryConnection,
  onOpenSidebar,
  onOpenSettings,
  onToggleRightRail,
  rightRailOpen,
  sessionRefreshing = false,
  selectedThread,
  threadSubtitle,
  threadStatusLabel,
  transportLabel,
}: WorkspaceShellTopbarProps) {
  const isCompact = density === "compact";
  const { t } = useTranslation("workspace");
  const { labels: connectionLabels, retryLabel } = useConnectionStatusLabels();
  const RailIcon = rightRailOpen ? PanelRightCloseIcon : PanelRightOpenIcon;
  const railLabel = rightRailOpen ? t("topbar.hideRail") : t("topbar.showRail");
  const [moreOpen, setMoreOpen] = useState(false);
  const moreTriggerRef = useRef<HTMLButtonElement | null>(null);
  const moreMenuRef = useRef<HTMLDivElement | null>(null);
  const lineage = agentBreadcrumb ?? [];
  const showLineage = !isNewThread && lineage.length > 1;
  const transportKind = getThreadTransportKind(selectedThread);
  const TransportIcon = TRANSPORT_ICONS[transportKind];
  // tooltip = 状态名 + 一句解释（解释按三态分别取值，避免动态 key 绕过资源类型检查）。
  const transportHint =
    transportKind === "live"
      ? t("topbar.threadTransportHint.live")
      : transportKind === "error"
        ? t("topbar.threadTransportHint.error")
        : t("topbar.threadTransportHint.seeded");
  const transportTooltip = `${transportLabel} · ${transportHint}`;
  // 线程状态与传输状态是两件事：前者说「这个聊天和运行时会话的关系」，
  // 后者说「这条会话流现在通不通」；各自用图标 + tooltip 表达，文案不进正文。
  const threadStatusKind = getThreadStatusKind(selectedThread);
  const ThreadStatusIcon = THREAD_STATUS_ICONS[threadStatusKind];
  const threadStatusHint =
    threadStatusKind === "attached"
      ? t("topbar.threadStatusHint.attached")
      : threadStatusKind === "preview"
        ? t("topbar.threadStatusHint.preview")
        : t("topbar.threadStatusHint.new");
  const threadStatusTooltip = `${threadStatusLabel} · ${threadStatusHint}`;
  const refreshSessionLabel = sessionRefreshing
    ? t("topbar.refreshingSession")
    : t("topbar.refreshSession");

  useEffect(() => {
    if (!moreOpen) {
      return;
    }

    visibleMenuItems(moreMenuRef.current)[0]?.focus();

    const handlePointerDown = (event: PointerEvent) => {
      const target = event.target;
      if (!(target instanceof Node)) {
        return;
      }
      if (
        !moreMenuRef.current?.contains(target) &&
        !moreTriggerRef.current?.contains(target)
      ) {
        setMoreOpen(false);
      }
    };
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        setMoreOpen(false);
        moreTriggerRef.current?.focus();
      }
    };

    document.addEventListener("pointerdown", handlePointerDown);
    window.addEventListener("keydown", handleKeyDown);
    return () => {
      document.removeEventListener("pointerdown", handlePointerDown);
      window.removeEventListener("keydown", handleKeyDown);
    };
  }, [moreOpen]);

  // z-40：高于 composer 命令菜单的固定 scrim（z-30）。二者同为固定覆盖层时，
  // 同层后渲染的 scrim 会吞掉顶栏「日志」等导航点击，表现为“点了不跳转”。
  return (
    <header className="absolute inset-x-0 top-0 z-40 flex justify-center px-3 pt-1.5 sm:px-4">
      <div
        className={cn(
          "flex w-full max-w-[72rem] items-center gap-1 rounded-panel border border-border bg-workspace-topbar-bg shadow-[0_8px_24px_rgba(0,0,0,0.14)] backdrop-blur-lg sm:gap-2",
          isCompact ? "h-10 px-3" : "h-11 px-3.5",
        )}
      >
        <Button
          variant="ghost"
          size="icon"
          className="shrink-0 xl:hidden"
          onClick={onOpenSidebar}
          aria-label={t("topbar.openSidebar")}
          title={t("topbar.openSidebar")}
        >
          <PanelLeftOpenIcon aria-hidden="true" size={16} />
        </Button>
        {!isNewThread ? (
          <Link
            to="/workspace/chats/new"
            className={cn(
              buttonVariants({ variant: "ghost", size: "icon" }),
              "shrink-0 xl:hidden",
            )}
            aria-label={t("topbar.newChat")}
            title={t("topbar.newChat")}
          >
            <MessageSquarePlusIcon aria-hidden="true" size={15} />
          </Link>
        ) : null}
        <div
          className="min-w-0 flex-1"
          title={isNewThread ? undefined : threadSubtitle || undefined}
        >
          <div className="truncate app-text-13 font-semibold tracking-[-0.02em]">
            {isNewThread ? t("topbar.newThreadTitle") : selectedThread.title}
          </div>
        </div>
        {showLineage ? (
          <div
            className="hidden shrink-0 items-center gap-1.5 rounded-card border border-border px-2 py-1 text-muted-foreground lg:flex"
            data-testid="topbar-agent-breadcrumb"
            title={t("topbar.agentsBreadcrumb", {
              path: lineage.map((entry) => entry.label).join(" › "),
            })}
          >
            <NetworkIcon size={13} className="shrink-0" />
            <span className="max-w-[18rem] truncate app-text-10">
              {lineage.map((entry) => entry.label).join(" › ")}
            </span>
          </div>
        ) : null}
        {!isNewThread ? (
          <div className="hidden items-center gap-2.5 md:flex">
            {/* P2-9：会话目标四相指示（只读投影；无数据不渲染）。 */}
            <SessionGoalIndicator sessionId={selectedThread.sessionId} />
            {connectionStatus && connectionStatus !== "idle" ? (
              <ConnectionStatusBadge
                status={connectionStatus}
                labels={connectionLabels}
                onRetry={onRetryConnection}
                retryLabel={retryLabel}
              />
            ) : null}
            <span
              role="img"
              aria-label={threadStatusTooltip}
              title={threadStatusTooltip}
              data-testid="topbar-thread-status"
              data-thread-status={threadStatusKind}
              className={cn(
                "inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-card border",
                THREAD_STATUS_TONE_CLASSNAMES[threadStatusKind],
              )}
            >
              <ThreadStatusIcon size={13} aria-hidden="true" />
            </span>
            {liveTeamCount > 0 ? (
              <div className="app-text-10 uppercase tracking-[0.14em] text-muted-foreground">
                {t("sidebar.active", { count: liveTeamCount })}
              </div>
            ) : null}
          </div>
        ) : null}
        {/* 传输状态 + 刷新放在状态簇之外：状态簇（目标 / 连接 / 线程状态）窄屏整块隐藏，
            而这两件事任何宽度都要够得着。状态名与解释只在 tooltip / 无障碍标签里露出。 */}
        {!isNewThread ? (
          <>
            <span
              role="img"
              aria-label={transportTooltip}
              title={transportTooltip}
              data-testid="topbar-transport-status"
              data-transport-kind={transportKind}
              className={cn(
                "inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-card",
                TRANSPORT_TONE_CLASSNAMES[transportKind],
              )}
            >
              <TransportIcon size={14} aria-hidden="true" />
            </span>
            {onRefreshSession ? (
              <Button
                variant="ghost"
                size="icon"
                className="h-6 w-6 shrink-0"
                data-testid="topbar-refresh-session"
                disabled={sessionRefreshing}
                onClick={onRefreshSession}
                aria-label={refreshSessionLabel}
                title={refreshSessionLabel}
              >
                <RefreshCwIcon
                  size={13}
                  aria-hidden="true"
                  className={cn(sessionRefreshing && "animate-spin")}
                />
              </Button>
            ) : null}
          </>
        ) : null}
        <Link
          to="/automation"
          state={{ fromWorkspace: true }}
          aria-haspopup="dialog"
          className={cn(
            buttonVariants({ variant: "ghost", size: "icon" }),
            "shrink-0",
          )}
          aria-label={t("sidebar.automationPage")}
          title={t("sidebar.automationPage")}
          data-testid="topbar-automation"
        >
          <CalendarClockIcon aria-hidden="true" size={16} />
        </Link>
        <Link
          to="/logs"
          className={cn(
            buttonVariants({ variant: "ghost", size: "icon" }),
            "hidden shrink-0 sm:inline-flex",
          )}
          aria-label={t("topbar.logs")}
          title={t("topbar.logs")}
        >
          <TerminalSquareIcon aria-hidden="true" size={16} />
        </Link>
        {onOpenJobs && !isNewThread && liveJobsCount > 0 ? (
          <button
            type="button"
            className="hidden shrink-0 items-center rounded-card border border-border px-2 py-1 text-muted-foreground sm:flex"
            data-testid="topbar-jobs-running"
            onClick={onOpenJobs}
            title={t("topbar.jobsRunning", { count: liveJobsCount })}
          >
            <span className="app-text-10">{t("topbar.jobsRunning", { count: liveJobsCount })}</span>
          </button>
        ) : null}
        <div className="relative shrink-0">
          <button
            ref={moreTriggerRef}
            type="button"
            aria-expanded={moreOpen}
            aria-haspopup="menu"
            aria-label={t("topbar.more")}
            data-testid="topbar-more-trigger"
            title={t("topbar.more")}
            className={cn(buttonVariants({ variant: "ghost", size: "sm" }), "max-md:size-11")}
            onClick={() => setMoreOpen((current) => !current)}
            onKeyDown={(event) => {
              if (event.key === "ArrowDown") {
                event.preventDefault();
                setMoreOpen(true);
              }
            }}
          >
            <MoreHorizontalIcon aria-hidden="true" size={16} />
          </button>
          {moreOpen ? (
            <div
              ref={moreMenuRef}
              role="menu"
              aria-label={t("topbar.more")}
              onKeyDown={(event) => {
                if (event.key === "Escape") {
                  event.preventDefault();
                  setMoreOpen(false);
                  moreTriggerRef.current?.focus();
                  return;
                }
                if (event.key !== "ArrowDown" && event.key !== "ArrowUp") {
                  return;
                }
                event.preventDefault();
                const items = visibleMenuItems(moreMenuRef.current);
                if (!items.length) return;
                const current = items.findIndex((item) => item === document.activeElement);
                const step = event.key === "ArrowDown" ? 1 : -1;
                items[(current + step + items.length) % items.length]?.focus();
              }}
              className="absolute right-0 top-full z-50 mt-1 max-h-[calc(100dvh-4rem)] w-max min-w-[13rem] overflow-y-auto rounded-card-lg border border-border bg-surface-overlay p-1.5 shadow-[0_10px_24px_rgba(0,0,0,0.24)]"
            >
              <button
                type="button"
                role="menuitem"
                className="flex min-h-11 w-full items-center gap-2 rounded-control px-2.5 py-1.5 text-left text-xs text-muted-foreground transition hover:bg-surface-soft hover:text-foreground md:hidden"
                data-testid="topbar-more-toggle-right-rail"
                onClick={() => {
                  // The menu item unmounts; restore to the persistent trigger instead.
                  moreTriggerRef.current?.focus();
                  setMoreOpen(false);
                  onToggleRightRail();
                }}
              >
                <RailIcon aria-hidden="true" size={14} />
                <span className="min-w-0 flex-1">{railLabel}</span>
              </button>
              {onOpenJobs && !isNewThread ? (
                <button
                  type="button"
                  role="menuitem"
                  className="flex w-full items-center gap-2 rounded-control px-2.5 py-1.5 text-left text-xs text-muted-foreground transition hover:bg-surface-soft hover:text-foreground"
                  onClick={() => {
                    setMoreOpen(false);
                    onOpenJobs();
                  }}
                >
                  <ListChecksIcon aria-hidden="true" size={14} />
                  <span className="min-w-0 flex-1">{t("topbar.jobs")}</span>
                  {liveJobsCount > 0 ? (
                    <span className="app-text-10">{liveJobsCount}</span>
                  ) : null}
                </button>
              ) : null}
              {onOpenAgents && !isNewThread ? (
                <button
                  type="button"
                  role="menuitem"
                  data-testid="topbar-agents"
                  className="flex w-full items-center gap-2 rounded-control px-2.5 py-1.5 text-left text-xs text-muted-foreground transition hover:bg-surface-soft hover:text-foreground"
                  onClick={() => {
                    setMoreOpen(false);
                    onOpenAgents();
                  }}
                >
                  <NetworkIcon aria-hidden="true" size={14} />
                  <span className="min-w-0 flex-1">{t("topbar.agents")}</span>
                  {agentDescendantCount > 0 ? (
                    <span className="app-text-10">{agentDescendantCount}</span>
                  ) : null}
                </button>
              ) : null}
              {[
                { to: "/logs", label: t("topbar.logs"), Icon: TerminalSquareIcon, className: "sm:hidden" },
                { to: "/usage", label: t("topbar.usage"), Icon: ChartNoAxesCombinedIcon },
                { to: "/runtime/config", label: t("topbar.runtime"), Icon: DatabaseIcon },
              ].map(({ to, label, Icon, className }) => (
                <Link
                  key={to}
                  to={to}
                  state={to === "/runtime/config" ? { fromWorkspace: true } : undefined}
                  aria-haspopup={to === "/runtime/config" ? "dialog" : undefined}
                  role="menuitem"
                  aria-label={label}
                  className={cn(
                    "flex w-full items-center gap-2 rounded-control px-2.5 py-1.5 text-left text-xs text-muted-foreground transition hover:bg-surface-soft hover:text-foreground max-sm:min-h-11",
                    className,
                  )}
                  onClick={() => {
                    moreTriggerRef.current?.focus();
                    setMoreOpen(false);
                  }}
                >
                  <Icon aria-hidden="true" size={14} />
                  <span className="min-w-0 flex-1">{label}</span>
                </Link>
              ))}
            </div>
          ) : null}
        </div>
        <Button
          variant="ghost"
          size="sm"
          className="shrink-0"
          onClick={onOpenSettings}
          aria-haspopup="dialog"
          aria-label={t("topbar.settings")}
          title={t("topbar.settings")}
        >
          <Settings2Icon aria-hidden="true" size={16} />
        </Button>
        <Button
          variant="ghost"
          size="sm"
          className="hidden shrink-0 md:inline-flex"
          aria-pressed={rightRailOpen}
          data-testid="topbar-toggle-right-rail"
          onClick={onToggleRightRail}
          aria-label={railLabel}
          title={railLabel}
        >
          <RailIcon aria-hidden="true" size={16} />
        </Button>
      </div>
    </header>
  );
}
