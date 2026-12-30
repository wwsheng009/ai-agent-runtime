import {
  BellIcon, CalendarClockIcon, InfoIcon, NetworkIcon, PaletteIcon, SearchIcon,
  Settings2Icon, ShieldIcon, SlidersHorizontalIcon, SparklesIcon, type LucideIcon,
} from "lucide-react";
import { useTranslation } from "react-i18next";

import { modeMenuEntries } from "./backend-config-settings-page/mode-registry";
import type { EditorMode } from "./backend-config-settings-page/types";
import type { ConfigEditorCore } from "./backend-config-settings-page/use-config-core";

export type SettingsSectionId = EditorMode | "appearance" | "workspace" | "chat"
  | "notifications" | "webSearch" | "harness" | "gateway" | "about" | "skills" | "automation";

// 这些模式使用专用 API，不参与文件草稿、校验、预览和重启。
const standalone = ["agentExecution", "connectors", "profiles", "mcp"] as const;
type DocumentMode = Exclude<EditorMode, typeof standalone[number]>;
const documentModes = new Set<string>(modeMenuEntries.map(({ mode }) => mode));
for (const mode of standalone) documentModes.delete(mode);

export function isDocumentMode(id: SettingsSectionId): id is DocumentMode {
  return documentModes.has(id);
}

const groups = {
  general: ["appearance", "workspace", "chat", "notifications"],
  execution: ["automation", "agentExecution", "profiles", "harness", "shell"],
  models: ["providers", "providerGroups", "agentRouting", "routing", "privacy", "transformer"],
  tools: ["webSearch", "skills", "mcp", "connectors", "gateway"],
  performance: ["resourceManager", "providerQueue", "rateLimit", "concurrency", "retry", "circuitBreaker"],
  system: ["auth", "networkProxy", "websocket", "monitor", "source", "about"],
} as const satisfies Record<string, readonly SettingsSectionId[]>;

export type SettingsItem = {
  id: SettingsSectionId;
  icon: LucideIcon;
  label: string;
  description?: string;
  keywords?: string[];
  badge?: string;
};

export function useSettingsGroups(core: ConfigEditorCore) {
  const { t } = useTranslation("settings");
  const { t: workspace } = useTranslation("workspace");
  const { t: skills } = useTranslation("skills");
  const items: SettingsItem[] = [
    {
      id: "appearance", label: t("sections.appearance.label"), icon: PaletteIcon, description: t("localization.title"),
      keywords: [
        t("dialog.keywords.appearance"), t("appearance.theme"),
        t("appearance.themeOptions.light.label"), t("appearance.themeOptions.dark.label"),
      ],
    },
    {
      id: "workspace", label: t("sections.workspace.label"), icon: Settings2Icon,
      keywords: [t("workspace.density"), t("workspace.fileBar"), t("workspace.autoOpenArtifacts")],
    },
    { id: "chat", label: t("sections.chat.label"), icon: SlidersHorizontalIcon, description: t("chat.title") },
    { id: "notifications", label: t("sections.notifications.label"), icon: BellIcon },
    {
      id: "automation", label: workspace("panels.schedule.title"), icon: CalendarClockIcon,
      description: workspace("panels.schedule.description"),
      keywords: [
        t("dialog.keywords.automation"), workspace("panels.schedule.tabs.templates"),
        workspace("panels.schedule.tabs.runs"), "schedule",
      ],
    },
    { id: "harness", label: t("sections.harness.label"), icon: ShieldIcon },
    { id: "webSearch", label: t("webSearch.title"), icon: SearchIcon },
    { id: "skills", label: skills("title"), icon: SparklesIcon },
    { id: "gateway", label: t("sections.gateway.label"), icon: NetworkIcon },
    { id: "about", label: t("sections.about.label"), icon: InfoIcon },
    ...core.translatedModeMenuEntries.map(({ mode, icon, label, description }) => ({
      id: mode, icon, label, description,
      keywords: mode === "providers" ? [workspace("topbar.runtime"), t("dialog.keywords.providers")] : undefined,
      badge: core.configUnavailable ? undefined : core.getModeBadge(mode),
    })),
  ];
  const byId = new Map(items.map(item => [item.id, item]));
  return Object.entries(groups).map(([group, ids]) => ({
    id: group,
    label: t(`dialog.groups.${group as keyof typeof groups}`),
    items: ids.map(id => byId.get(id)!),
  }));
}
