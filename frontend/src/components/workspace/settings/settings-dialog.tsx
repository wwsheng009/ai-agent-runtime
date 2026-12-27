import {
  BellIcon,
  InfoIcon,
  NetworkIcon,
  PaletteIcon,
  SearchIcon,
  Settings2Icon,
  ShieldIcon,
  SlidersHorizontalIcon,
  XIcon,
  type LucideIcon,
} from "lucide-react";
import { useEffect, useId, useMemo, useState } from "react";
import { Link } from "react-router-dom";

import { Button } from "@/components/ui/button";
import { buttonVariants } from "@/components/ui/button-variants";
import { DialogOverlay, DialogPanel } from "@/components/ui/dialog-shell";
import { useDialogLifecycle } from "@/components/ui/use-dialog-lifecycle";
import { useAppSettings } from "@/core/settings";
import { useDialogFocus } from "@/hooks/workspace/use-dialog-focus";
import { type RuntimeSessionsSummary } from "@/hooks/workspace/use-runtime-sessions-data";
import { type RuntimeClientIdentity } from "@/lib/runtime-client";
import { type RuntimeTeamRun } from "@/lib/runtime-api";
import { cn } from "@/lib/utils";
import { useTranslation } from "react-i18next";

import { AboutSettingsPage } from "./about-settings-page";
import { AppearanceSettingsPage } from "./appearance-settings-page";
import { ChatSettingsPage } from "./chat-settings-page";
import { GatewaySettingsPage } from "./gateway-settings-page";
import { HarnessSettingsPage } from "./harness-settings-page";
import { LocalizationSettings } from "./localization-settings";
import { NotificationSettingsPage } from "./notification-settings-page";
import { WebSearchSettingsPage } from "./web-search-settings-page";
import { WorkspaceSettingsPage } from "./workspace-settings-page";

export type SettingsSectionId =
  | "appearance"
  | "workspace"
  | "chat"
  | "webSearch"
  | "notifications"
  | "harness"
  | "gateway"
  | "about";

type SettingsDialogProps = {
  defaultSection?: SettingsSectionId;
  modelOptions: string[];
  onClose: () => void;
  onModelChange: (value: string) => void;
  onProviderChange: (value: string) => void;
  open: boolean;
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

type SettingsNavItem = {
  icon: LucideIcon;
  id: SettingsSectionId;
  label: string;
};

export function SettingsDialog({
  defaultSection = "appearance",
  modelOptions,
  onClose,
  onModelChange,
  onProviderChange,
  open,
  providerOptions,
  runtimeModelsError,
  runtimeModelsLoading,
  runtimeClient,
  runtimeSessionsSummary,
  runtimeRuns,
  onResetRuntimeClientIdentity,
  selectedModel,
  selectedProvider,
}: SettingsDialogProps) {
  const { resetSettings } = useAppSettings();
  const { t } = useTranslation("settings");
  const [activeSection, setActiveSection] =
    useState<SettingsSectionId>(defaultSection);
  const [resetNotice, setResetNotice] = useState<string | null>(null);
  const titleId = useId();

  useEffect(() => {
    if (!open) {
      return;
    }

    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) {
        setActiveSection(defaultSection);
        setResetNotice(null);
      }
    });

    return () => {
      cancelled = true;
    };
  }, [defaultSection, open]);

  useDialogLifecycle(open, onClose);
  const panelRef = useDialogFocus(open);

  function handleResetDefaults() {
    if (!window.confirm(t("dialog.resetFrontendDefaultsConfirm"))) {
      return;
    }
    resetSettings();
    setResetNotice(t("dialog.resetFrontendDefaultsDone"));
  }

  const sections = useMemo<SettingsNavItem[]>(
    () => [
      {
        id: "appearance",
        label: t("sections.appearance.label"),
        icon: PaletteIcon,
      },
      {
        id: "workspace",
        label: t("sections.workspace.label"),
        icon: Settings2Icon,
      },
      {
        id: "chat",
        label: t("sections.chat.label"),
        icon: SlidersHorizontalIcon,
      },
      {
        id: "webSearch",
        label: t("webSearch.title"),
        icon: SearchIcon,
      },
      {
        id: "notifications",
        label: t("sections.notifications.label"),
        icon: BellIcon,
      },
      {
        id: "harness",
        label: t("sections.harness.label"),
        icon: ShieldIcon,
      },
      {
        id: "gateway",
        label: t("sections.gateway.label"),
        icon: NetworkIcon,
      },
      {
        id: "about",
        label: t("sections.about.label"),
        icon: InfoIcon,
      },
    ],
    [t],
  );

  if (!open) {
    return null;
  }

  return (
    <DialogOverlay className="z-[120] backdrop-blur-sm" onDismiss={onClose}>
      <DialogPanel
        ref={panelRef}
        aria-labelledby={titleId}
        aria-modal="true"
        className="max-w-6xl"
        role="dialog"
        tabIndex={-1}
      >
        <div className="flex flex-wrap items-start justify-between gap-3 px-3.5 py-3 sm:px-4">
          <div>
            <h2
              className="text-lg font-semibold tracking-[-0.03em] text-foreground"
              id={titleId}
            >
              {t("dialog.title")}
            </h2>
            {resetNotice ? (
              <p className="mt-1 text-xs text-accent-teal" role="status">
                {resetNotice}
              </p>
            ) : null}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Link
              to="/runtime/config"
              className={cn(buttonVariants({ variant: "secondary", size: "sm" }))}
              onClick={onClose}
            >
              {t("dialog.backendConfig")}
            </Link>
            <Button
              variant="ghost"
              size="sm"
              className="text-accent-orange"
              onClick={handleResetDefaults}
            >
              {t("dialog.resetFrontendDefaults")}
            </Button>
            <Button
              variant="ghost"
              size="icon"
              data-dialog-close
              onClick={onClose}
              aria-label={t("dialog.close")}
              title={t("dialog.close")}
            >
              <XIcon aria-hidden="true" size={16} />
            </Button>
          </div>
        </div>

        <div className="grid min-h-0 flex-1 gap-0 border-t border-border md:grid-cols-[208px_minmax(0,1fr)]">
          <nav className="min-h-0 overflow-y-auto border-b border-border p-2 md:border-b-0 md:border-r">
            <div className="space-y-1">
              {sections.map((section) => {
                const active = activeSection === section.id;
                const Icon = section.icon;

                return (
                  <button
                    key={section.id}
                    type="button"
                    onClick={() => setActiveSection(section.id)}
                    aria-current={active ? "page" : undefined}
                    className={cn(
                      "w-full rounded-card border px-3 py-2.5 text-left transition focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
                      active
                        ? "border-accent-primary-border bg-accent-primary-soft"
                        : "border-transparent bg-transparent hover:border-border hover:bg-surface-softer",
                    )}
                  >
                    <div className="flex items-center gap-3">
                      <span
                        className={cn(
                          "inline-flex size-7 items-center justify-center rounded-control border",
                          active
                            ? "border-accent-primary-border bg-surface-solid text-accent-primary"
                            : "border-border bg-surface-solid text-muted-foreground",
                        )}
                      >
                        <Icon aria-hidden="true" size={15} />
                      </span>
                      <div className="min-w-0 text-sm font-semibold text-foreground">
                        {section.label}
                      </div>
                    </div>
                  </button>
                );
              })}
            </div>
          </nav>

          <div className="min-h-0 overflow-y-auto px-3.5 py-3.5 sm:px-4">
            <LocalizationSettings />
            {activeSection === "appearance" ? <AppearanceSettingsPage /> : null}
            {activeSection === "workspace" ? <WorkspaceSettingsPage /> : null}
            {activeSection === "chat" ? (
              <ChatSettingsPage
                modelOptions={modelOptions}
                onModelChange={onModelChange}
                onProviderChange={onProviderChange}
                providerOptions={providerOptions}
                runtimeModelsError={runtimeModelsError}
                runtimeModelsLoading={runtimeModelsLoading}
                selectedModel={selectedModel}
                selectedProvider={selectedProvider}
              />
            ) : null}
            {activeSection === "notifications" ? <NotificationSettingsPage /> : null}
            {activeSection === "harness" ? (
              <HarnessSettingsPage runtimeClient={runtimeClient} />
            ) : null}
            {activeSection === "gateway" ? <GatewaySettingsPage /> : null}
            {activeSection === "webSearch" ? <WebSearchSettingsPage /> : null}
            {activeSection === "about" ? (
              <AboutSettingsPage
                providerOptions={providerOptions}
                runtimeClient={runtimeClient}
                runtimeSessionsSummary={runtimeSessionsSummary}
                runtimeRuns={runtimeRuns}
                onResetRuntimeClientIdentity={onResetRuntimeClientIdentity}
                selectedModel={selectedModel}
                selectedProvider={selectedProvider}
              />
            ) : null}
          </div>
        </div>

      </DialogPanel>
    </DialogOverlay>
  );
}
