// @vitest-environment jsdom

// 停靠列（§4.6）：plan/托管状态行与待交互卡片是同一条宽度轴上的整体——两组用例守住
// 「常驻」与「同框」两个契约（从 main-section 抽出后最容易回归的两点）。

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { SessionInteractionDock } from "./session-interaction-dock";
import type { ParkedTurnView } from "@/lib/parked-turn";
import type { PendingInteraction } from "@/lib/pending-interaction";
import type { RuntimeSessionPlanMode } from "@/lib/runtime-api";

const { requestSessionTurnInterruptMock } = vi.hoisted(() => ({
  requestSessionTurnInterruptMock: vi.fn(),
}));

vi.mock("@/api/runtime/session-turn-control", () => ({
  requestSessionTurnInterrupt: requestSessionTurnInterruptMock,
}));

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

function plan(overrides: Partial<RuntimeSessionPlanMode> = {}): RuntimeSessionPlanMode {
  return {
    session_id: "session-1",
    active: false,
    status: "inactive",
    permission_mode: "default",
    plan_content: "",
    plan_content_available: false,
    ...overrides,
  };
}

describe("SessionInteractionDock", () => {
  let container: HTMLDivElement;
  let root: Root | null;

  beforeEach(() => {
    requestSessionTurnInterruptMock.mockReset();
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = null;
  });

  afterEach(() => {
    act(() => {
      root?.unmount();
    });
    root = null;
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  function renderDock(props: {
    interaction: PendingInteraction | null;
    onPlanDecision?: (decision: string) => void;
    parkedTurn?: ParkedTurnView | null;
    plan: RuntimeSessionPlanMode;
    planStatusLabel?: string;
    sessionId?: string;
  }) {
    act(() => {
      root = createRoot(container);
      root.render(<SessionInteractionDock {...props} />);
    });
  }

  it("无待交互时仅顶部状态行（plan 上下文），卡片不为空占位", () => {
    renderDock({
      interaction: null,
      plan: plan({ active: true, permission_mode: "plan", plan_content_available: true }),
      planStatusLabel: "待评审",
      sessionId: "session-1",
    });

    expect(container.querySelector('[data-testid="session-mode-banner"]')).not.toBeNull();
    expect(container.querySelector('[data-testid="pending-interaction"]')).toBeNull();
    expect(container.textContent).toContain("待评审");
  });

  it("计划评审待裁决：状态行与裁决条同框，裁决动作仍由卡片回抛", () => {
    const onPlanDecision = vi.fn();
    renderDock({
      interaction: {
        id: "plan-review:session-1",
        kind: "plan_review",
        status: "pending",
      } as PendingInteraction,
      onPlanDecision,
      plan: plan({ active: true, permission_mode: "plan", pending_exit_request: true }),
      planStatusLabel: "待裁决",
      sessionId: "session-1",
    });

    expect(container.querySelector('[data-testid="session-mode-banner"]')).not.toBeNull();
    const bar = container.querySelector('[data-testid="pending-interaction"]');
    expect(bar).not.toBeNull();

    const approve = Array.from(bar?.querySelectorAll("button") ?? []).find((button) =>
      button.textContent?.includes("批准"),
    );
    expect(approve).toBeInstanceOf(HTMLButtonElement);
    act(() => {
      approve?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    expect(onPlanDecision).toHaveBeenCalledWith("approve");
  });

  it("retry-exhausted 挂起态可用目标 turn 显式 abandon", async () => {
    requestSessionTurnInterruptMock.mockResolvedValue({
      ok: true,
      cancelled: false,
      reason: "parked_turn_abandoned",
      channel: "session_actor",
      abandoned_turn_id: "turn-1",
    });
    renderDock({
      interaction: null,
      parkedTurn: {
        turn: {
          sessionId: "session-1",
          turnId: "turn-1",
          batchId: "batch-1",
          obligationCount: 1,
          resumeQueueCount: 0,
          parkedAt: "2026-11-27T08:00:00Z",
          resultsConsumed: false,
          resultsRetryCount: 3,
          resultsRetryLimit: 3,
          resultsRetryExhausted: true,
        },
        taskCounts: null,
        resumedNotice: null,
      },
      plan: plan(),
      sessionId: "session-1",
    });

    await act(async () => {
      (
        container.querySelector(
          '[data-testid="session-parked-abandon"]',
        ) as HTMLButtonElement | null
      )?.click();
      await Promise.resolve();
    });

    expect(requestSessionTurnInterruptMock).toHaveBeenCalledWith("session-1", "turn-1");
    expect(container.querySelector('[data-testid="session-parked-abandon-error"]')).toBeNull();
  });

  it("active run 已取消但 parked cascade 失败：dock 不把动作谎报为成功", async () => {
    requestSessionTurnInterruptMock.mockResolvedValue({
      ok: true,
      cancelled: true,
      reason: "cancelled",
      channel: "session_actor",
      abandon_error: "child still busy",
    });
    renderDock({
      interaction: null,
      parkedTurn: {
        turn: {
          sessionId: "session-1",
          turnId: "turn-1",
          batchId: "batch-1",
          obligationCount: 1,
          resumeQueueCount: 0,
          parkedAt: "2026-11-27T08:00:00Z",
          resultsConsumed: false,
          resultsRetryCount: 3,
          resultsRetryLimit: 3,
          resultsRetryExhausted: true,
        },
        taskCounts: null,
        resumedNotice: null,
      },
      plan: plan(),
      sessionId: "session-1",
    });

    await act(async () => {
      (
        container.querySelector(
          '[data-testid="session-parked-abandon"]',
        ) as HTMLButtonElement | null
      )?.click();
      await Promise.resolve();
    });

    expect(requestSessionTurnInterruptMock).toHaveBeenCalledWith("session-1", "turn-1");
    expect(
      container.querySelector('[data-testid="session-parked-abandon-error"]')
        ?.textContent,
    ).toContain("放弃失败");
  });
});
