import { createContext, useContext } from "react";
import type { SettingsSectionId } from "@/components/workspace/settings";

export const defaultWorkspaceRoute = "/workspace/chats/new";
export const WorkspaceReturnContext = createContext(defaultWorkspaceRoute);

// 原独立页是设置窗口的快捷入口，不能让工作台把这些 URL 当作会话地址。
const settingsRoutes = new Map<string, SettingsSectionId>([
  ["/settings", "appearance"],
  ["/settings/workspace", "workspace"],
  ["/runtime/config", "providers"],
  ["/runtime/connectors", "connectors"],
  ["/runtime/skills", "skills"],
  ["/runtime/schedule", "automation"],
  ["/automation", "automation"],
]);

export function settingsEntry(pathname: string) {
  return settingsRoutes.get(pathname.replace(/\/+$/, "").toLowerCase());
}

export const SettingsRouteContext = createContext<{
  section: SettingsSectionId;
  search: string;
  close: () => void;
  replaceSearch: (search: string) => void;
} | null>(null);

export function useWorkspaceReturnPath() {
  return useContext(WorkspaceReturnContext);
}

// 线程地址的判定供路由层和会话规范化共用，不让入口包依赖工作台的 lazy chunk。
const WORKSPACE_THREAD_PATH_PREFIXES = [
  "/workspace/chats/",
  "/workspace/sessions/",
  "/workspace/restore/",
] as const;

export function isWorkspaceThreadPath(pathname: string): boolean {
  return WORKSPACE_THREAD_PATH_PREFIXES.some((prefix) => pathname.startsWith(prefix));
}
