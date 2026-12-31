import type { Page } from "@playwright/test";

import { expect, test } from "./fixtures";
import { resetMockState, seedRuntimeEvents, seedSession } from "./support";

// P1-7 e2e：审批 / 提问 / 计划评审共用的「待交互」呈现位（composer 上沿单卡片）。
//
// 链路模拟（与 live-delta.spec.ts 同口径）：
// - `/runtime/stream` 由 route 拦截，脚本事件按 seq 递增投递；用例向数组 push
//   即等价于「后端随后产出该事件」，由前端长轮询循环自然取走；
// - `/runtime/commands` 由 route 拦截并记录请求体：验证决定投递契约，以及
//   只有明确的审批回执才能代替 approval_resolved 事件。

const SESSION_ID = "e2e-session-1";

type ScriptedEvent = {
  type: string;
  payload: Record<string, unknown>;
};

const composer = (page: Page) => page.locator(".app-chat-input");

const pendingBar = (page: Page) => page.getByTestId("pending-interaction");

/** 脚本化 runtime/stream：把已 push 且未投递的事件按 seq 一次性送出。 */
async function installScriptedRuntimeStream(
  page: Page,
  events: ScriptedEvent[],
): Promise<void> {
  let delivered = 0;
  await page.route(
    `**/api/runtime/sessions/${SESSION_ID}/runtime/stream*`,
    async (route) => {
      const frames = events.slice(delivered).map((event, index) => {
        const seq = delivered + index + 1;
        return [
          "event: runtime_event",
          `data: ${JSON.stringify({
            type: event.type,
            session_id: SESSION_ID,
            payload: { ...event.payload, seq },
            timestamp: "2026-09-11T00:00:00Z",
          })}`,
          "",
          "",
        ].join("\n");
      });
      delivered = events.length;
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: frames.join(""),
      });
    },
  );
}

/** 记录 runtime/commands 请求体并返回成功，供「决定投递」断言。 */
async function recordRuntimeCommands(
  page: Page,
  commands: Array<Record<string, unknown>>,
): Promise<void> {
  await page.route(
    `**/api/runtime/sessions/${SESSION_ID}/runtime/commands*`,
    async (route) => {
      commands.push(
        JSON.parse(route.request().postData() ?? "{}") as Record<string, unknown>,
      );
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        json: commands.at(-1)?.type === "approve_tool"
          ? { resolved: true, allowed: false, resolution: "deny", resumed: true }
          : {},
      });
    },
  );
}

test.beforeEach(async ({ page }) => {
  // mock server 跨 spec 共享：清空上一个用例残留的会话历史/事件。
  await resetMockState(page.request);
});

test("P1-7a：审批卡进入统一呈现位，deny 投递 approve_tool 后卡片消失", async ({
  page,
}) => {
  await seedSession(page.request);
  const events: ScriptedEvent[] = [];
  const commands: Array<Record<string, unknown>> = [];
  await installScriptedRuntimeStream(page, events);
  await recordRuntimeCommands(page, commands);

  await page.goto(`/workspace/chats/${SESSION_ID}`);
  await expect(composer(page)).toBeVisible({ timeout: 30_000 });

  events.push({
    type: "approval_requested",
    payload: {
      request_id: "req-e2e-p1-7",
      tool_name: "shell",
      reason: "run rm -rf build",
      risk_level: "high",
      remember_pattern: "shell:build",
    },
  });

  const bar = pendingBar(page);
  await expect(bar).toBeVisible({ timeout: 15_000 });
  await expect(bar).toHaveAttribute("data-kind", "approval");
  await expect(bar).toHaveAttribute("data-status", "pending");
  await expect(bar.getByText("shell", { exact: true })).toBeVisible();
  await expect(bar.getByText("run rm -rf build")).toBeVisible();

  await bar.getByRole("checkbox").check();
  await bar.getByRole("textbox").fill("Keep build artifacts");
  await bar.getByRole("button", { name: "Deny" }).click();

  await expect.poll(() => commands.length).toBe(1);
  expect(commands[0]).toMatchObject({
    type: "approve_tool",
    request_id: "req-e2e-p1-7",
    allow: false,
    feedback: "Keep build artifacts",
  });
  expect(commands[0]).not.toHaveProperty("remember_scope");
  await expect(bar).toHaveCount(0);
});

test.describe("zh-CN", () => {
  test.use({ locale: "zh-CN", viewport: { width: 390, height: 480 }, hasTouch: true });
  test("短屏审批可触达，拒绝后播报结果且不记忆授权", async ({ page }) => {
    await seedSession(page.request);
    const events: ScriptedEvent[] = [];
    const commands: Array<Record<string, unknown>> = [];
    await installScriptedRuntimeStream(page, events);
    await recordRuntimeCommands(page, commands);
    await page.goto(`/workspace/chats/${SESSION_ID}`);
    await expect(composer(page)).toBeVisible();
    events.push({ type: "approval_requested", payload: {
      request_id: "short-screen", tool_name: "write", remember_pattern: "path:docs/a.md",
    } });
    const bar = pendingBar(page);
    const deny = bar.getByRole("button", { name: "拒绝", exact: true });
    await expect(bar.getByRole("button", { name: "批准", exact: true })).toBeInViewport();
    await expect(deny).toBeInViewport();
    await expect(composer(page)).toBeInViewport();
    await deny.tap();
    const notice = page.getByRole("status").filter({ hasText: "已拒绝。" });
    await expect(notice).toBeVisible();
    await notice.getByRole("button", { name: "关闭提示" }).tap();
    await expect(notice).toHaveCount(0);
    expect(commands).toHaveLength(1);
    expect(commands[0]).toMatchObject({ type: "approve_tool", request_id: "short-screen", allow: false });
    expect(commands[0]).not.toHaveProperty("remember_scope");
  });
});

for (const scope of ["once", "session", "project"] as const) {
  test(`U03: main approval preserves ${scope} scope and waits for confirmation`, async ({ page }) => {
    await seedSession(page.request);
    const events: ScriptedEvent[] = [];
    await installScriptedRuntimeStream(page, events);
    const commands: unknown[] = [];
    const requestId = `req-${scope}`;
    await page.route(`**/api/runtime/sessions/${SESSION_ID}/runtime/commands*`, (route) => {
      commands.push(route.request().postDataJSON());
      if (scope === "project" && commands.length === 1) {
        return route.fulfill({ status: 503, json: { error: "temporarily unavailable" } });
      }
      return route.fulfill({ json: scope === "once" ? { ok: true } : {
        session_id: SESSION_ID, request_id: requestId, resolved: true,
        allowed: true, resolution: "allow", resumed: false,
      } });
    });
    await page.goto(`/workspace/chats/${SESSION_ID}`);
    await expect(composer(page)).toBeVisible();
    events.push({ type: "approval_requested", payload: {
      request_id: requestId, tool_name: "write", remember_pattern: "path:docs/a.md",
    } });
    const bar = pendingBar(page);
    const note = bar.getByRole("textbox");
    const picker = bar.getByRole("button", { name: "Remember scope" });
    const approve = bar.getByRole("button", { name: "Approve", exact: true });
    if (scope !== "once") await bar.getByRole("checkbox").check();
    if (scope === "project") {
      await picker.click();
      await page.getByRole("option", { name: /This project/ }).click();
    }
    await note.fill("  Documentation only  ");
    await approve.click();
    if (scope === "project") {
      await expect(bar.getByRole("alert")).toBeVisible();
      await expect(picker).toContainText("This project");
      await expect(note).toHaveValue("  Documentation only  ");
      await approve.click();
    }
    if (scope === "once") {
      const waiting = page.getByText("Decision sent. Waiting for confirmation.");
      await expect(waiting).toBeVisible();
      await expect(approve).toBeDisabled();
      events.push({ type: "approval_resolved", payload: { request_id: requestId, allow: true } });
      await expect(waiting).toHaveCount(0);
    } else {
      await expect(page.getByText("Approved. Waiting for the task to resume.")).toBeVisible();
    }
    await expect(bar).toHaveCount(0);
    const expected = {
      type: "approve_tool", request_id: requestId, allow: true, feedback: "Documentation only",
      ...(scope === "once" ? {} : { remember_scope: scope }),
    };
    expect(commands).toEqual(scope === "project" ? [expected, expected] : [expected]);
  });
}

test("P1-7b：提问卡在同一呈现位收集回答并投递 answer_question", async ({
  page,
}) => {
  await seedSession(page.request);
  const events: ScriptedEvent[] = [];
  const commands: Array<Record<string, unknown>> = [];
  await installScriptedRuntimeStream(page, events);
  await recordRuntimeCommands(page, commands);

  await page.goto(`/workspace/chats/${SESSION_ID}`);
  await expect(composer(page)).toBeVisible({ timeout: 30_000 });

  events.push({
    type: "question_asked",
    payload: {
      question_id: "q-e2e-p1-7",
      prompt: "Which color?",
      required: true,
      suggestions: ["red", "blue"],
    },
  });

  const bar = pendingBar(page);
  await expect(bar).toBeVisible({ timeout: 15_000 });
  await expect(bar).toHaveAttribute("data-kind", "question");
  await expect(bar.getByText("Which color?")).toBeVisible();
  await expect(bar.getByText("Required")).toBeVisible();

  await bar.locator("input").fill("blue");
  await bar.getByRole("button", { name: "Submit answer" }).click();

  await expect.poll(() => commands.length).toBe(1);
  expect(commands[0]).toMatchObject({
    type: "answer_question",
    question_id: "q-e2e-p1-7",
    answer: "blue",
  });
  await expect(bar).toHaveCount(0);
});

test("P1-7c：会话终止事件把未决审批收敛，卡片不悬挂", async ({ page }) => {
  await seedSession(page.request);
  const events: ScriptedEvent[] = [];
  await installScriptedRuntimeStream(page, events);

  await page.goto(`/workspace/chats/${SESSION_ID}`);
  await expect(composer(page)).toBeVisible({ timeout: 30_000 });

  events.push({
    type: "approval_requested",
    payload: {
      request_id: "req-e2e-converge",
      tool_name: "shell",
      reason: "needs approval",
    },
  });

  const bar = pendingBar(page);
  await expect(bar).toBeVisible({ timeout: 15_000 });
  await expect(bar).toHaveAttribute("data-status", "pending");

  // 会话终止（停止/断开）→ 未决条目收敛，无需用户点击。
  events.push({ type: "session_interrupted", payload: { reason: "stopped" } });
  await expect(bar).toHaveCount(0, { timeout: 15_000 });
});

test("P1-7d：页面重载后由运行时状态快照恢复未决审批（事件流为空）", async ({
  page,
}) => {
  await seedSession(page.request);
  // 事件流保持为空：卡片只可能来自 `GET /sessions/{id}/runtime` 的快照水合。
  const events: ScriptedEvent[] = [];
  await installScriptedRuntimeStream(page, events);
  await seedRuntimeEvents(page.request, SESSION_ID, [
    {
      type: "approval_requested",
      payload: {
        request_id: "req-e2e-reload",
        tool_name: "shell",
        reason: "restored from snapshot",
        risk_level: "high",
      },
    },
  ]);

  await page.goto(`/workspace/chats/${SESSION_ID}`);
  await expect(composer(page)).toBeVisible({ timeout: 30_000 });

  const bar = pendingBar(page);
  await expect(bar).toBeVisible({ timeout: 15_000 });
  await expect(bar).toHaveAttribute("data-kind", "approval");
  await expect(bar).toHaveAttribute("data-status", "pending");
  await expect(bar.getByText("restored from snapshot")).toBeVisible();

  // 重载：事件流仍为空，未决审批仍应从快照恢复（P1-7 的断线/重载缺口）。
  await page.reload();
  await expect(composer(page)).toBeVisible({ timeout: 30_000 });
  await expect(bar).toBeVisible({ timeout: 15_000 });
  await expect(bar.getByText("restored from snapshot")).toBeVisible();
});
