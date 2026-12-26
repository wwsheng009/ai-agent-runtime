import { useCallback, useEffect, useRef, useState } from "react";

import {
  listRuntimeMcps,
  listRuntimeSessionMcps,
  listRuntimeWorkspaceMcps,
} from "@/api/runtime/mcp";
import type {
  RuntimeSessionMcpEntry,
  RuntimeSessionMcpScope,
  RuntimeWorkspaceMcpListResponse,
} from "@/types/runtime";

export type SessionMcpLoadStatus = "loading" | "ready" | "error";

export function formatMcpError(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function sessionScopeFromWorkspace(
  response: RuntimeWorkspaceMcpListResponse,
): RuntimeSessionMcpScope {
  return {
    workspace: response.workspace_path,
    workspace_scoped: true,
    workspace_fallback: response.workspace_fallback,
    read: response.read,
    write: response.write,
    candidates: response.candidates,
  };
}

type SessionMcpDataOptions = {
  sessionId: string;
  workspacePath?: string;
  lastRuntimeEventType?: string;
  runtimeEventCount?: number;
};

export function useSessionMcpSurfaceData({
  sessionId,
  workspacePath,
  lastRuntimeEventType,
  runtimeEventCount,
}: SessionMcpDataOptions) {
  const [entries, setEntries] = useState<RuntimeSessionMcpEntry[]>([]);
  const [disabledNames, setDisabledNames] = useState<string[]>([]);
  /** 「本会话临时启用」名单（配置停用 + 会话私有内存连接）。 */
  const [tempEnabledNames, setTempEnabledNames] = useState<string[]>([]);
  /** 会话生效的配置面（新后端返回；旧后端缺省 → 隐藏持久化管理入口）。 */
  const [scope, setScope] = useState<RuntimeSessionMcpScope | null>(null);
  const [status, setStatus] = useState<SessionMcpLoadStatus>("loading");
  const [error, setError] = useState("");

  const generation = useRef(0);
  const load = useCallback(() => {
    const request = ++generation.current;
    const normalizedSessionId = sessionId.trim();
    const normalizedWorkspacePath = workspacePath?.trim() ?? "";
    return Promise.all([
      normalizedWorkspacePath ? listRuntimeWorkspaceMcps(normalizedWorkspacePath) : null,
      normalizedSessionId ? listRuntimeSessionMcps(normalizedSessionId) : null,
    ]).then(async ([workspace, scoped]) => {
      if (generation.current !== request) {
        return;
      }
      let nextEntries: RuntimeSessionMcpEntry[] = [];
      if (workspace && scoped) {
        const sessionEntries = scoped.mcps ?? [];
        const sessionEntriesByName = new Map(
          sessionEntries.map((entry) => [
            entry.config?.name?.trim() || entry.status?.name?.trim() || "",
            entry,
          ]),
        );
        const workspaceNames = new Set(
          workspace.mcps
            .map((entry) => entry.config?.name?.trim() ?? "")
            .filter(Boolean),
        );
        const workspaceEntries = workspace.mcps.map((entry) => {
          const name = entry.config?.name?.trim() ?? "";
          const sessionEntry = sessionEntriesByName.get(name);
          return {
            ...entry,
            ...sessionEntry,
            source: "workspace" as const,
          };
        });
        // The session API may expose process-global entries while the workspace
        // has no local file. Keep them visible for session-only controls, but
        // mark them global so workspace persistence actions stay unavailable.
        const globalFallbackEntries = sessionEntries.filter((entry) => {
          const name =
            entry.config?.name?.trim() || entry.status?.name?.trim() || "";
          return entry.source === "global" && !workspaceNames.has(name);
        });
        nextEntries = [...workspaceEntries, ...globalFallbackEntries];
      } else if (workspace) {
        nextEntries = workspace.mcps;
      } else if (scoped) {
        // Older servers only return session overrides.
        nextEntries = scoped.mcps ?? (await listRuntimeMcps()).mcps;
        if (generation.current !== request) {
          return;
        }
      }
      setDisabledNames(scoped?.disabled ?? []);
      setTempEnabledNames(scoped?.enabled ?? []);
      setEntries(nextEntries);
      setScope(workspace ? sessionScopeFromWorkspace(workspace) : scoped?.scope ?? null);
      setError("");
      setStatus("ready");
    }).catch((loadError) => {
      if (generation.current !== request) {
        return;
      }
      setDisabledNames([]);
      setTempEnabledNames([]);
      setError(formatMcpError(loadError));
      setStatus("error");
    });
  }, [sessionId, workspacePath]);

  const [source, setSource] = useState({ sessionId, workspacePath });
  if (source.sessionId !== sessionId || source.workspacePath !== workspacePath) {
    setSource({ sessionId, workspacePath });
    setEntries([]);
    setScope(null);
    setDisabledNames([]);
    setTempEnabledNames([]);
    setStatus("loading");
    setError("");
  }

  const refresh = useCallback(() => {
    setStatus("loading");
    setError("");
    return load();
  }, [load]);

  useEffect(() => {
    void load();
    return () => {
      generation.current += 1;
    };
  }, [load]);

  // `mcp.*` 运行时事件 → 重载；首帧只记录基线，不额外触发一次请求。
  const lastEventRef = useRef<{ count?: number }>({
    count: runtimeEventCount,
  });
  useEffect(() => {
    const previousCount = lastEventRef.current.count;
    lastEventRef.current = { count: runtimeEventCount };
    if (runtimeEventCount === undefined || previousCount === undefined) {
      return;
    }
    if (runtimeEventCount === previousCount) {
      return;
    }
    if (!(lastRuntimeEventType ?? "").startsWith("mcp")) {
      return;
    }
    void load();
  }, [lastRuntimeEventType, load, runtimeEventCount]);

  return {
    entries,
    disabledNames,
    setDisabledNames,
    tempEnabledNames,
    setTempEnabledNames,
    scope,
    status,
    error,
    setError,
    refresh,
  };
}
