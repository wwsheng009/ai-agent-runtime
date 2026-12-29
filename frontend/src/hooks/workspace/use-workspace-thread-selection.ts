import {
  startTransition,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type Dispatch,
  type SetStateAction,
} from "react";
import { useLocation, useNavigate, useParams } from "react-router-dom";

import { type Artifact, type Thread } from "@/data/mock";
import {
  createWorkspaceThreadStore,
  type ThreadStoreUpdater,
} from "@/lib/thread-state/thread-store";
import {
  getFirstArtifactId,
  mergeRuntimeSessionsIntoThreads,
} from "@/lib/workspace-thread-state";
import type { RuntimeSessionRecord } from "@/types/runtime";
import { normalizeSessionId } from "@/lib/session-id";

type WorkspaceThreadSelectionOptions = {
  initialThreads: Thread[];
  runtimeSessions: RuntimeSessionRecord[];
};

type ArtifactSelection = {
  resolvedSelectedArtifactId: string | null;
  selectedArtifact: Artifact | null;
};

type WorkspaceRouteSelection = {
  routeSessionId?: string;
  routeThreadId?: string;
};

export const NEW_THREAD_ID = "new";

// 工作区「线程面」路由族：/workspace/{chats,sessions,restore}/...
const WORKSPACE_THREAD_PATH_PREFIXES = [
  "/workspace/chats/",
  "/workspace/sessions/",
  "/workspace/restore/",
] as const;

/**
 * 当前地址是否仍停留在工作区线程面。
 *
 * 回写规范线程路径必须以此为前提：离开工作区（/runtime/**、/usage、/logs、/）时
 * 目标路由是 lazy chunk，切换期间本页仍挂载、而 location 已经指向目标地址；
 * 无条件回写会让本 effect 抢在目标路由提交前把地址顶回当前会话，表现为
 * 「点 /runtime/config、/runtime/skills 等无法跳转，被强制回跳会话地址」。
 */
export function isWorkspaceThreadPath(pathname: string): boolean {
  return WORKSPACE_THREAD_PATH_PREFIXES.some((prefix) =>
    pathname.startsWith(prefix),
  );
}

// 左侧会话列表点击是否需要弹「切换确认」对话框：只有当前会话仍在生成回复
// （isCurrentThreadResponding）时才确认——空闲状态下的切换不应打断用户；
// 重复点击当前会话、「新建会话」入口同理。
export function shouldConfirmThreadSwitch(
  currentThreadId: string | undefined,
  nextThreadId: string,
  isCurrentThreadResponding: boolean,
): boolean {
  if (
    !isCurrentThreadResponding ||
    !currentThreadId ||
    nextThreadId === NEW_THREAD_ID
  ) {
    return false;
  }

  return nextThreadId !== currentThreadId;
}

// 当前会话是否正在生成回复：本地 turn（activeTurnId）在跑，且这条 turn 的
// 流式占位消息挂在所选线程上。切到别的会话后 turn 仍在后台继续
// （isResponding 依旧为 true），但当前会话已经空闲——只按全局 isResponding
// 判断会把后台会话的生成算到当前会话头上，重复弹确认框。
export function isThreadResponding(
  thread: Thread | undefined,
  activeTurnId: string | null,
): boolean {
  if (!thread || !activeTurnId) {
    return false;
  }

  return thread.messages.some(
    (message) =>
      message.streaming === true && message.runtimeTurnId === activeTurnId,
  );
}

const NEW_THREAD_PROMPTS = [
  "Summarize the repo state before we change anything.",
  "Review the current page for style regressions against DeerFlow.",
  "Plan the next implementation step and then execute it.",
];

export function createDraftThread(): Thread {
  return {
    id: NEW_THREAD_ID,
    title: "New chat",
    summary: "",
    updatedAt: new Date().toISOString(),
    status: "draft",
    lastError: null,
    prompts: NEW_THREAD_PROMPTS,
    tags: ["new"],
    messages: [],
    artifacts: [],
  };
}

function createPendingSessionThread(sessionId: string): Thread {
  return {
    id: sessionId,
    title: `Runtime session ${sessionId.slice(0, 10)}`,
    summary: "Loading the requested runtime session.",
    updatedAt: "1970-01-01T00:00:00.000Z",
    status: "active",
    sessionId,
    transport: "live",
    runtimeSource: "runtime",
    lastError: null,
    prompts: [],
    tags: ["runtime-session", "loading"],
    messages: [],
    artifacts: [],
  };
}

export function resolveSelectedThread(
  threads: Thread[],
  { routeSessionId, routeThreadId }: WorkspaceRouteSelection,
) {
  if (routeThreadId === NEW_THREAD_ID) {
    return createDraftThread();
  }

  const normalizedRouteThreadId = normalizeSessionId(routeThreadId);
  const normalizedRouteSessionId = normalizeSessionId(routeSessionId);

  const directThreadMatch = normalizedRouteThreadId
    ? threads.find(
        (thread) =>
          normalizeSessionId(thread.id) === normalizedRouteThreadId ||
          normalizeSessionId(thread.sessionId) === normalizedRouteThreadId,
      )
    : undefined;

  if (directThreadMatch) {
    return directThreadMatch;
  }

  const directSessionMatch = normalizedRouteSessionId
    ? threads.find(
        (thread) =>
          normalizeSessionId(thread.sessionId) === normalizedRouteSessionId ||
          normalizeSessionId(thread.id) === normalizedRouteSessionId,
      )
    : undefined;

  if (directSessionMatch) {
    return directSessionMatch;
  }
  if (normalizedRouteSessionId) {
    // Keep a deep-linked session selected while the pinned-session request is
    // still in flight. Falling back to threads[0] here would replace the URL
    // before the requested session has a chance to load.
    return createPendingSessionThread(normalizedRouteSessionId);
  }
  return threads[0];
}

export function buildWorkspaceThreadPath(thread: Thread | undefined) {
  if (!thread) {
    return "/workspace/chats/new";
  }

  if (thread.id === NEW_THREAD_ID) {
    return "/workspace/chats/new";
  }

  const sessionId = normalizeSessionId(thread.sessionId);
  if (sessionId) {
    return `/workspace/sessions/${encodeURIComponent(sessionId)}`;
  }

  return `/workspace/chats/${encodeURIComponent(thread.id)}`;
}

export function resolveArtifactSelection(
  selectedThread: Thread | undefined,
  selectedArtifactId: string | null,
): ArtifactSelection {
  if (!selectedThread) {
    return {
      resolvedSelectedArtifactId: null,
      selectedArtifact: null,
    };
  }

  const resolvedSelectedArtifactId = selectedThread.artifacts.some(
    (artifact) => artifact.id === selectedArtifactId,
  )
    ? selectedArtifactId
    : getFirstArtifactId(selectedThread);

  const selectedArtifact =
    selectedThread.artifacts.find(
      (artifact) => artifact.id === resolvedSelectedArtifactId,
    ) ??
    selectedThread.artifacts[0] ??
    null;

  return {
    resolvedSelectedArtifactId,
    selectedArtifact,
  };
}

export function useWorkspaceThreadSelection({
  initialThreads,
  runtimeSessions,
}: WorkspaceThreadSelectionOptions) {
  const location = useLocation();
  const navigate = useNavigate();
  const {
    sessionId: routeSessionId,
    threadId: routeThreadId,
  } = useParams<{ sessionId?: string; threadId?: string }>();
  // P1-1：线程状态收口到 live / 结构双通道 store（见 lib/thread-state/thread-store.ts）。
  // 页面级只订阅**结构快照**：流式内容提交（live）不再重渲染整棵工作区树；消息列
  // 改为按会话订阅 live 分片（`useLiveThread`），段落骨架与页面级提交解耦。
  const [threadStore] = useState(() =>
    createWorkspaceThreadStore(initialThreads),
  );
  const threadState = useSyncExternalStore(
    threadStore.subscribeStructural,
    threadStore.getStructuralSnapshot,
    threadStore.getStructuralSnapshot,
  );
  const threads = useMemo(
    () => mergeRuntimeSessionsIntoThreads(threadState, runtimeSessions),
    [runtimeSessions, threadState],
  );
  const selectedThread = useMemo(
    () => resolveSelectedThread(threads, { routeSessionId, routeThreadId }),
    [routeSessionId, routeThreadId, threads],
  );
  // 深链接的历史和运行时事件可能先于会话目录返回。此时选中的是临时线程，
  // 还不在 threads 中，写入时也要让 updater 找得到它。新建草稿没有 sessionId。
  const pendingThread = selectedThread?.sessionId && !threads.includes(selectedThread)
    ? selectedThread
    : undefined;
  // 目录刷新不应更换写入函数，否则回合收尾时会重新触发一次历史同步。
  // 已在途的流和历史请求也要合并最新已提交的目录，避免用旧闭包覆盖新标题。
  const writeContext = useRef({ runtimeSessions, pendingThread });
  useLayoutEffect(() => {
    writeContext.current = { runtimeSessions, pendingThread };
  }, [runtimeSessions, pendingThread]);
  const writeThreads = useCallback(
    (nextState: SetStateAction<Thread[]>, options?: { live?: boolean }) => {
      threadStore.update((current) => {
        if (typeof nextState !== "function") return nextState;
        const { runtimeSessions: sessions, pendingThread: pending } = writeContext.current;
        const merged = mergeRuntimeSessionsIntoThreads(current, sessions);
        // 同一提交前可能已有一次 live 写入，不能再追加同一会话的空壳。
        if (!pending || merged.some((t) => t.id === pending.id || t.sessionId === pending.sessionId)) {
          return nextState(merged);
        }
        const withPending = [...merged, pending];
        const next = nextState(withPending);
        // 无关写入不应把未加载的临时线程留在会话列表里。
        if (next === withPending) return merged;
        return next.includes(pending) ? next.filter((t) => t !== pending) : next;
      }, options);
    },
    [threadStore],
  );
  const setThreads = useCallback<Dispatch<SetStateAction<Thread[]>>>(
    (nextState) => writeThreads(nextState),
    [writeThreads],
  );
  // 内容提交（流式正文 / 推理副本）：只通知按会话订阅者（消息列），不惊动页面级
  // 结构订阅者。见 thread-store.ts 的通道口径。
  const setThreadsLive = useCallback(
    (updater: ThreadStoreUpdater) => writeThreads(updater, { live: true }),
    [writeThreads],
  );

  const [selectedArtifactId, setSelectedArtifactId] = useState<string | null>(
    getFirstArtifactId(selectedThread),
  );

  useEffect(() => {
    if (!selectedThread) {
      return;
    }

    // 只有当地址仍停在工作区线程面时才回写；否则会把用户主动导航到
    // /runtime/**、/usage 等独立页面的地址顶回当前会话（见 isWorkspaceThreadPath）。
    if (!isWorkspaceThreadPath(location.pathname)) {
      return;
    }

    const canonicalPath = buildWorkspaceThreadPath(selectedThread);
    if (location.pathname !== canonicalPath) {
      navigate(canonicalPath, { replace: true });
    }
  }, [location.pathname, navigate, selectedThread]);

  function handleSelectThread(threadId: string) {
    if (threadId === NEW_THREAD_ID) {
      startTransition(() => {
        setSelectedArtifactId(null);
        navigate("/workspace/chats/new");
      });
      return;
    }

    const nextThread = threads.find((thread) => thread.id === threadId);
    if (!nextThread) {
      return;
    }

    startTransition(() => {
      setSelectedArtifactId(getFirstArtifactId(nextThread));
      navigate(buildWorkspaceThreadPath(nextThread));
    });
  }

  const handleSelectArtifact = useCallback((artifactId: string) => {
    setSelectedArtifactId(artifactId);
  }, []);

  const { resolvedSelectedArtifactId, selectedArtifact } = resolveArtifactSelection(
    selectedThread,
    selectedArtifactId,
  );

  return {
    onSelectArtifact: handleSelectArtifact,
    onSelectThread: handleSelectThread,
    selectedArtifact,
    selectedArtifactId: resolvedSelectedArtifactId,
    selectedThread,
    setSelectedArtifactId,
    setThreads,
    setThreadsLive,
    threadStore,
    threads,
  };
}
