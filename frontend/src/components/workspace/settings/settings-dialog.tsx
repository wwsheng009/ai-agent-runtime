import { ArrowLeftIcon, MenuIcon, Settings2Icon, XIcon } from "lucide-react";
import { lazy, Suspense, useContext, useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { useBlocker, useNavigate } from "react-router-dom";

import { PanelErrorBoundary } from "@/components/errors/boundaries";
import { Button } from "@/components/ui/button";
import { DialogOverlay, DialogPanel } from "@/components/ui/dialog-shell";
import { useDialogLifecycle } from "@/components/ui/use-dialog-lifecycle";
import { useAppSettings } from "@/core/settings";
import { useDialogFocus } from "@/hooks/workspace/use-dialog-focus";
import type { RuntimeSessionsSummary } from "@/hooks/workspace/use-runtime-sessions-data";
import type { RuntimeClientIdentity } from "@/lib/runtime-client";
import type { RuntimeTeamRun } from "@/lib/runtime-api";
import { cn } from "@/lib/utils";
import { SettingsRouteContext } from "@/lib/workspace-route";

import { AboutSettingsPage } from "./about-settings-page";
import { AgentMaxStepsPolicyCard } from "./agent-max-steps-policy-card";
import { AppearanceSettingsPage } from "./appearance-settings-page";
import { useConfigEditorCore } from "./backend-config-settings-page/use-config-core";
import { ChatSettingsPage } from "./chat-settings-page";
import { GatewaySettingsPage } from "./gateway-settings-page";
import { HarnessSettingsPage } from "./harness-settings-page";
import { LocalizationSettings } from "./localization-settings";
import { NotificationSettingsPage } from "./notification-settings-page";
import { SettingsNavigation } from "./settings-navigation";
import { isDocumentMode, type SettingsSectionId, useSettingsGroups } from "./settings-sections";
import { WebSearchSettingsPage } from "./web-search-settings-page";
import { WorkspaceSettingsPage } from "./workspace-settings-page";

export type { SettingsSectionId } from "./settings-sections";

const BackendConfigSettingsPage = lazy(() => import("./backend-config-settings-page").then(m => ({ default: m.BackendConfigSettingsPage })));
const ProfilesModeSection = lazy(() => import("./backend-config-settings-page/sections/modes/profiles").then(m => ({ default: m.ProfilesModeSection })));
const McpModeSection = lazy(() => import("./backend-config-settings-page/sections/modes/mcp").then(m => ({ default: m.McpModeSection })));
const AutomationPage = lazy(() => import("@/pages/automation-page").then(m => ({ default: m.AutomationPage })));
const SkillsPage = lazy(() => import("@/pages/skills-page").then(m => ({ default: m.SkillsPage })));
const ConnectorsPage = lazy(() => import("@/pages/connectors-page").then(m => ({ default: m.ConnectorsPage })));

type SettingsDialogProps = {
  defaultSection: SettingsSectionId;
  modelOptions: string[];
  onClose: () => void;
  onModelChange: (value: string) => void;
  onProviderChange: (value: string) => void;
  providerOptions: string[];
  runtimeModelsError: string | null;
  runtimeModelsLoading: boolean;
  runtimeClient: RuntimeClientIdentity;
  runtimeSessionsSummary: RuntimeSessionsSummary;
  runtimeRuns: RuntimeTeamRun[];
  onResetRuntimeClientIdentity: () => void;
  selectedModel: string;
  selectedProvider: string;
};

function SettingsSectionContent({ children }: { children: ReactNode }) {
  const { t } = useTranslation("common");
  return (
    <PanelErrorBoundary>
      <Suspense fallback={<p className="text-sm text-muted-foreground" role="status">{t("loading.page")}</p>}>
        {children}
      </Suspense>
    </PanelErrorBoundary>
  );
}

export function SettingsDialog(props: SettingsDialogProps) {
  const { defaultSection, onClose } = props;
  const { resetSettings } = useAppSettings();
  const { t } = useTranslation("settings");
  const navigate = useNavigate();
  const [section, setSection] = useState(defaultSection);
  // 只有旧任务链接同步地址栏。普通入口的页签与历史筛选随窗口保留，不改会话 URL。
  const route = useContext(SettingsRouteContext);
  const [taskSearch, setTaskSearch] = useState("");
  // 分栏时也记住正在操作的一侧。缩窄时由 CSS 直接保留它，避免先隐藏焦点再补救。
  const [mobileMenu, setMobileMenu] = useState(false);
  const menuToggle = useRef<HTMLButtonElement>(null);
  const [resetDone, setResetDone] = useState(false);
  const titleId = useId();
  const sectionId = useId();
  const content = useRef<HTMLDivElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);

  // 首次打开文件域才读配置。之后草稿归窗口所有，切到偏好或任务也不卸载。
  const [fileOpened, setFileOpened] = useState(() => isDocumentMode(defaultSection));
  const core = useConfigEditorCore(fileOpened);
  const [searchDirty, setSearchDirty] = useState(false);
  const [searchSaving, setSearchSaving] = useState(false);
  const groups = useSettingsGroups(core);
  const editingFile = isDocumentMode(section);
  // 切换源码 / 结构化时必须等预览同步成功，否则仍显示原编辑器和错误。
  const active = editingFile ? core.mode : section;
  const group = groups.find(group => group.items.some(item => item.id === active))!;
  const current = group.items.find(item => item.id === active)!;
  const busy = core.isActionBusy || searchSaving;
  const hasUnsavedChanges = core.hasUnsavedChanges || searchDirty;
  const resumeSection = !editingFile && core.hasUnsavedChanges ? core.mode
    : active !== "webSearch" && searchDirty ? "webSearch" : null;

  useEffect(() => {
    if (!hasUnsavedChanges) return;
    function warnOnUnload(event: BeforeUnloadEvent) {
      event.preventDefault();
      event.returnValue = "";
    }
    window.addEventListener("beforeunload", warnOnUnload);
    return () => window.removeEventListener("beforeunload", warnOnUnload);
  }, [hasUnsavedChanges]);

  // 仅拦截退出；自动化页签会就地更新 query，不应询问是否丢弃草稿。
  const resettingIdentity = useRef(false);
  const blocker = useBlocker(({ currentLocation, nextLocation }) =>
    currentLocation.pathname !== nextLocation.pathname &&
    !resettingIdentity.current && (busy || hasUnsavedChanges),
  );
  useEffect(() => {
    if (blocker.state !== "blocked") return;
    if (!busy && window.confirm(t("dialog.discard"))) blocker.proceed();
    else blocker.reset();
  }, [blocker, busy, t]);

  function close() {
    if (!busy) onClose();
  }

  useDialogLifecycle(true, () => {
    if (mobileMenu && menuToggle.current?.offsetWidth) setMobileMenu(false);
    else close();
  });
  const panelRef = useDialogFocus(true);

  useLayoutEffect(() => {
    if (content.current) content.current.scrollTop = 0;
  }, [active]);

  // 初次打开由 useDialogFocus 记录触发按钮；只在新标题渲染后转移焦点。
  const previous = useRef({ active, mobileMenu });
  useLayoutEffect(() => {
    const returnedFromMenu = previous.current.mobileMenu && !mobileMenu && menuToggle.current?.offsetWidth;
    if (returnedFromMenu || previous.current.active !== active) {
      heading.current?.focus({ preventScroll: true });
    }
    previous.current = { active, mobileMenu };
  }, [active, mobileMenu]);

  function select(id: SettingsSectionId) {
    if (busy) return;
    if (isDocumentMode(id)) {
      setFileOpened(true);
      void core.switchMode(id);
    }
    setSection(id);
    setMobileMenu(false);
    setResetDone(false);
  }

  function openSession(id: string) {
    if (!id.trim() || busy) return;
    void navigate(`/workspace/sessions/${encodeURIComponent(id.trim())}`, { replace: true });
  }

  return (
    <DialogOverlay className="z-[100] p-0 backdrop-blur-sm md:p-[3vmin]" onDismiss={close}>
      <DialogPanel
        ref={panelRef}
        aria-labelledby={titleId}
        aria-modal="true"
        className="h-full max-h-none max-w-[1600px] max-md:rounded-none max-md:border-0 md:rounded-panel-lg"
        elevation="lg"
        role="dialog"
        tabIndex={-1}
      >
        <div className="flex shrink-0 items-center gap-2 border-b border-border px-2 py-1.5 md:gap-4 md:px-4 md:py-2.5">
          <Button
            aria-expanded={mobileMenu}
            aria-label={t("dialog.menu")}
            className="size-11 shrink-0 md:hidden"
            onClick={() => setMobileMenu(!mobileMenu)}
            ref={menuToggle}
            size="icon"
            variant="ghost"
          >
            {mobileMenu ? <ArrowLeftIcon size={20} /> : <MenuIcon size={20} />}
          </Button>
          <h2 className="flex items-center gap-2 text-lg font-semibold max-md:sr-only md:w-[12.5rem] lg:w-[14.5rem]" id={titleId}>
            <Settings2Icon aria-hidden="true" className="text-accent-primary" size={19} />
            {t("dialog.title")}
          </h2>
          <div className="min-w-0 flex-1">
            <div className="truncate text-xs text-muted-foreground">{group.label}</div>
            <h3 className="text-base font-semibold leading-tight [overflow-wrap:anywhere] outline-none" id={sectionId} ref={heading} tabIndex={-1}>
              {mobileMenu ? <span className="md:hidden">{t("dialog.menu")}</span> : null}
              <span className={mobileMenu ? "max-md:hidden" : undefined}>{current.label}</span>
            </h3>
          </div>
          {resumeSection && (
            <Button
              aria-label={t("dialog.resumeDraft")}
              size="sm"
              variant="secondary"
              className="shrink-0 max-md:min-h-11"
              disabled={busy}
              onClick={() => select(resumeSection)}
            >
              <span className="md:hidden">{t("dialog.shortDraft")}</span>
              <span className="max-md:hidden">{t("dialog.resumeDraft")}</span>
            </Button>
          )}
          <Button
            aria-label={t("dialog.close")}
            className="size-11 shrink-0"
            data-dialog-close
            disabled={busy}
            onClick={close}
            size="icon"
            title={t("dialog.close")}
            variant="ghost"
          >
            <XIcon aria-hidden="true" size={19} />
          </Button>
        </div>

        <div className="grid min-h-0 flex-1 grid-cols-1 grid-rows-[minmax(0,1fr)] md:grid-cols-[14rem_minmax(0,1fr)] lg:grid-cols-[16rem_minmax(0,1fr)]">
          <SettingsNavigation
            active={active}
            disabled={busy}
            groups={groups}
            mobileOpen={mobileMenu}
            onFocus={() => setMobileMenu(true)}
            onSelect={select}
          />
          <div
            aria-labelledby={sectionId}
            className={cn(
              "min-h-0 min-w-0 overflow-y-auto overscroll-contain p-3 sm:p-4 lg:p-5",
              mobileMenu && "max-md:hidden",
            )}
            onFocus={() => setMobileMenu(false)}
            onPointerDown={() => setMobileMenu(false)}
            ref={content}
            role="region"
          >
            {/* 只在有未保存输入时保留搜索表单，字段不复制到全局状态或浏览器存储。 */}
            {(active === "webSearch" || searchDirty) && (
              <div hidden={active !== "webSearch"}>
                <SettingsSectionContent>
                  <WebSearchSettingsPage onDirtyChange={setSearchDirty} onSavingChange={setSearchSaving} />
                </SettingsSectionContent>
              </div>
            )}
            <SettingsSectionContent key={active}>
              {editingFile && <BackendConfigSettingsPage core={core} />}
              {active === "automation" && (
                <AutomationPage
                  location={route?.section === "automation" ? route : { search: taskSearch, replaceSearch: setTaskSearch }}
                  onOpenSession={openSession}
                />
              )}
              {active === "skills" && <SkillsPage />}
              {active === "connectors" && <ConnectorsPage embedded />}
              {active === "agentExecution" && <AgentMaxStepsPolicyCard />}
              {active === "mcp" && <McpModeSection />}
              {active === "profiles" && <ProfilesModeSection />}
              {active === "appearance" && (
                <>
                  <LocalizationSettings />
                  <AppearanceSettingsPage />
                  <div className="mt-6 flex flex-wrap items-center gap-2 border-t border-border pt-4">
                    <Button
                      variant="ghost"
                      size="sm"
                      className="text-accent-orange"
                      onClick={() => {
                        if (!window.confirm(t("dialog.resetFrontendDefaultsConfirm"))) return;
                        resetSettings();
                        setResetDone(true);
                      }}
                    >
                      {t("dialog.resetFrontendDefaults")}
                    </Button>
                    {resetDone && <span className="text-xs text-accent-teal" role="status">{t("dialog.resetFrontendDefaultsDone")}</span>}
                  </div>
                </>
              )}
              {active === "workspace" && <WorkspaceSettingsPage />}
              {active === "chat" && (
                <ChatSettingsPage
                  modelOptions={props.modelOptions}
                  onManageProviders={() => select("providers")}
                  onModelChange={props.onModelChange}
                  onProviderChange={props.onProviderChange}
                  providerOptions={props.providerOptions}
                  runtimeModelsError={props.runtimeModelsError}
                  runtimeModelsLoading={props.runtimeModelsLoading}
                  selectedModel={props.selectedModel}
                  selectedProvider={props.selectedProvider}
                />
              )}
              {active === "notifications" && <NotificationSettingsPage />}
              {active === "harness" && <HarnessSettingsPage runtimeClient={props.runtimeClient} />}
              {active === "gateway" && <GatewaySettingsPage />}
              {active === "about" && (
                <AboutSettingsPage
                  providerOptions={props.providerOptions}
                  runtimeClient={props.runtimeClient}
                  runtimeSessionsSummary={props.runtimeSessionsSummary}
                  runtimeRuns={props.runtimeRuns}
                  onResetRuntimeClientIdentity={() => {
                    // 重置会先修改本地身份再跳转，必须在执行前确认。
                    if (busy || (hasUnsavedChanges && !window.confirm(t("dialog.discard")))) return;
                    resettingIdentity.current = true;
                    try {
                      props.onResetRuntimeClientIdentity();
                    } finally {
                      resettingIdentity.current = false;
                    }
                  }}
                  selectedModel={props.selectedModel}
                  selectedProvider={props.selectedProvider}
                />
              )}
            </SettingsSectionContent>
          </div>
        </div>
      </DialogPanel>
    </DialogOverlay>
  );
}
