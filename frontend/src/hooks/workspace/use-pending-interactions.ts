import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import {
  applyPendingInteractionEvent,
  convergePendingInteractions,
  emptyPendingInteractionState,
  failPendingInteractionResolve,
  findPendingInteraction,
  hydratePendingInteractions,
  markPendingInteractionResolving,
  pendingPlanReviewFromPlan,
  settlePendingInteraction,
  selectPendingInteraction,
  type PendingInteraction,
  type PendingInteractionConvergeReason,
  type PendingInteractionState,
} from "@/lib/pending-interaction";
import {
  answerSessionQuestion as answerSessionQuestionApi,
  resolveSessionToolApproval,
  type RuntimeSessionPlanMode,
  type RuntimeSessionState,
  type SessionApprovalRememberScope,
  type SessionRuntimeEvent,
} from "@/lib/runtime-api";

/** §4.8：宿主 UI 可随审批决定提交的记忆作用域与说明。 */
export type ResolveApprovalOptions = {
  rememberScope?: SessionApprovalRememberScope;
  feedback?: string;
};
export type ResolveApproval = (requestId: string, allow: boolean, options?: ResolveApprovalOptions) => void;
type ApprovalStatus = "notApplied" | "approved" | "waitingResume" | "denied" | "checking";

type UsePendingInteractionsOptions = {
  /** 当前会话：事件归约全局累积，呈现按会话过滤（切换会话不误杀旧会话条目）。 */
  sessionId?: string;
  /** 计划模式投影（active 即 plan_review 条目，退出即消失）。 */
  plan?: RuntimeSessionPlanMode | null;
  /**
   * P2-1A：运行时状态快照（`GET /sessions/{id}/runtime`）。到达即做幂等重建：
   * 重载 / 重连后恢复未决审批与提问；陈旧快照不回退 `resolving` / 终态条目。
   */
  runtimeState?: RuntimeSessionState | null;
  getErrorMessage?: (error: unknown, fallback: string) => string;
};

function defaultGetErrorMessage(error: unknown, fallback: string): string {
  if (error instanceof Error && error.message.trim()) {
    return error.message;
  }
  if (typeof error === "string" && error.trim()) {
    return error;
  }
  return fallback;
}

/**
 * P1-7：待交互生命周期控制器（审批 / 提问 / 计划评审共用呈现位）。
 *
 * 单一数据源：运行时事件流（`applyRuntimeEvent` 由 `useSessionRuntimeStream`
 * 逐条投递）→ 纯函数归约；用户决定投递后端后由事件回填终态，网络失败回退到
 * `pending` 并保留错误原因（可重试）。取消（signal）与卸载通过 AbortController
 * 收口，避免在途请求在会话切换后污染状态。
 */
export function usePendingInteractions({
  sessionId,
  plan,
  runtimeState,
  getErrorMessage = defaultGetErrorMessage,
}: UsePendingInteractionsOptions = {}) {
  const [state, setState] = useState<PendingInteractionState>(
    emptyPendingInteractionState,
  );
  const controllersRef = useRef<Record<string, AbortController>>({});
  const [receipt, setReceipt] = useState<{
    sessionId: string;
    requestId: string;
    status: ApprovalStatus;
  }>();

  const applyRuntimeEvent = useCallback((event: SessionRuntimeEvent) => {
    setState((current) => applyPendingInteractionEvent(current, event));
  }, []);

  // P2-1A：快照重建（幂等）。事件流仍是主数据源，快照只补齐「不在线期间」的缺口。
  useEffect(() => {
    if (!runtimeState) {
      return;
    }
    setState((current) => hydratePendingInteractions(current, runtimeState));
  }, [runtimeState]);

  const converge = useCallback(
    (reason: PendingInteractionConvergeReason, targetSessionId?: string) => {
      for (const controller of Object.values(controllersRef.current)) {
        controller.abort();
      }
      controllersRef.current = {};
      setState((current) =>
        convergePendingInteractions(current, {
          sessionId: targetSessionId ?? sessionId,
          reason,
        }),
      );
    },
    [sessionId],
  );

  // 卸载：中止在途决定投递（结果回填依赖事件流，页面已不在也不再需要等待）。
  useEffect(
    () => () => {
      for (const controller of Object.values(controllersRef.current)) {
        controller.abort();
      }
      controllersRef.current = {};
    },
    [],
  );

  // Batch 1（去单例）：投递按**条目身份**路由——条目自带 sessionId，因此后台
  // 会话（非选中会话）的审批/回答也能落到发起会话，不再依赖 hook 入参的
  // 「当前会话」。条目缺失 sessionId 时回落入参（旧行为，逐字节等价）。
  const stateRef = useRef(state);
  useEffect(() => {
    stateRef.current = state;
  }, [state]);
  const resolveEntrySessionId = useCallback(
    (entryId: string): string => {
      const entry = findPendingInteraction(stateRef.current, entryId);
      return entry?.sessionId ?? sessionId ?? "";
    },
    [sessionId],
  );

  const resolveApproval = useCallback(
    async (
      requestId: string,
      allow: boolean,
      options?: ResolveApprovalOptions,
    ): Promise<boolean> => {
      const entry = findPendingInteraction(stateRef.current, requestId);
      const targetSessionId = entry?.sessionId ?? sessionId;
      if (!targetSessionId || !requestId || controllersRef.current[requestId] ||
          (entry && (entry.kind !== "approval" || entry.status !== "pending"))) {
        return false;
      }
      const controller = new AbortController();
      controllersRef.current[requestId] = controller;
      setState((current) => markPendingInteractionResolving(current, requestId));
      try {
        const result = await resolveSessionToolApproval(
          targetSessionId,
          {
            requestId,
            allow,
            // 未提供选项时请求体保持逐字节等价（既有契约与测试依赖）。
            ...(allow && options?.rememberScope && options.rememberScope !== "once"
              ? { rememberScope: options.rememberScope }
              : {}),
            ...(options?.feedback?.trim() ? { feedback: options.feedback } : {}),
          },
          { signal: controller.signal },
        );
        if (controller.signal.aborted) return false;
        const resolution = typeof result.resolution === "string" ? result.resolution : "";
        if (result.resolved !== true || typeof result.allowed !== "boolean" ||
            (result.request_id && result.request_id !== requestId) ||
            (result.session_id && result.session_id !== targetSessionId)) {
          // Legacy ok-only replies require an approval_resolved event.
          setReceipt({ sessionId: targetSessionId, requestId, status: result.resolved === false ? "notApplied" : "checking" });
          if (result.resolved === false) {
            setState((current) => failPendingInteractionResolve(current, requestId, ""));
          }
          return false;
        }
        const applied = !["run_terminated", "run_terminal_no_resume", "expired"].includes(resolution)
          && result.allowed === allow;
        setReceipt({ sessionId: targetSessionId, requestId, status: !applied ? "notApplied"
          : !result.allowed ? "denied" : result.resumed ? "approved" : "waitingResume" });
        setState((current) =>
          settlePendingInteraction(current, requestId, {
            status: applied ? "resolved" : "cancelled",
            resolution: resolution || (result.allowed ? "allow" : "deny"),
          }),
        );
        return applied;
      } catch (error) {
        if (controller.signal.aborted) {
          return false;
        }
        setState((current) =>
          failPendingInteractionResolve(
            current,
            requestId,
            getErrorMessage(error, "failed to submit approval"),
          ),
        );
        return false;
      } finally {
        delete controllersRef.current[requestId];
      }
    },
    [getErrorMessage, sessionId],
  );

  const answerQuestion = useCallback(
    async (questionId: string, answer: string): Promise<boolean> => {
      const targetSessionId = resolveEntrySessionId(questionId);
      if (!targetSessionId || !questionId) {
        return false;
      }
      const controller = new AbortController();
      controllersRef.current[questionId] = controller;
      setState((current) =>
        markPendingInteractionResolving(current, questionId),
      );
      try {
        await answerSessionQuestionApi(
          targetSessionId,
          { questionId, answer },
          { signal: controller.signal },
        );
        setState((current) =>
          settlePendingInteraction(current, questionId, {
            status: "resolved",
            resolution: answer ? `answered:${answer}` : "answered",
          }),
        );
        return true;
      } catch (error) {
        if (controller.signal.aborted) {
          return false;
        }
        setState((current) =>
          failPendingInteractionResolve(
            current,
            questionId,
            getErrorMessage(error, "failed to submit answer"),
          ),
        );
        return false;
      } finally {
        delete controllersRef.current[questionId];
      }
    },
    [getErrorMessage, resolveEntrySessionId],
  );

  const planReview = useMemo(
    () => pendingPlanReviewFromPlan(plan ?? null, sessionId),
    [plan, sessionId],
  );

  // 呈现位优先级：真实交互（审批/提问）> 计划评审投影——计划模式激活期间
  // 仍可能有工具审批阻塞，审批不能被恒存的投影长期遮蔽。
  const pending: PendingInteraction | null = useMemo(
    () => selectPendingInteraction(state, sessionId) ?? planReview,
    [planReview, sessionId, state],
  );

  // An event can settle the decision before or after a legacy ok-only reply.
  const showReceipt = receipt && receipt.sessionId === sessionId &&
    (receipt.status !== "checking" || findPendingInteraction(state, receipt.requestId)?.status === "resolving");
  return {
    approvalStatus: showReceipt ? receipt.status : undefined,
    clearApprovalStatus: () => setReceipt(undefined),
    answerQuestion,
    applyRuntimeEvent,
    converge,
    pending,
    planReview,
    resolveApproval,
    state,
  };
}
