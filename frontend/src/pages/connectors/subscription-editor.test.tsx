// S2b（docs/bots/13 §3.4/§6.1）：订阅编辑器组件级门禁——按投递形态分组多选、
// 形态推导（锁定/收敛）、跨形态告警与一键拆分、勾选自动打开总开关、词表外值往返不丢。
// 组件为纯受控（value + onChange），用 useState 外壳驱动并读取模型快照。

import { act, useState } from "react";
import type { ReactElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { ConnectorEventSubscriptionView } from "@/types/runtime";

import { SubscriptionEditor, type SubscriptionEditorValue } from "./subscription-editor";

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

function Harness({ initial }: { initial: SubscriptionEditorValue }) {
  const [value, setValue] = useState(initial);
  return (
    <>
      <SubscriptionEditor value={value} onChange={setValue} />
      <pre data-testid="model">{JSON.stringify(value)}</pre>
    </>
  );
}

function findInput(ariaLabel: string) {
  return document.querySelector<HTMLInputElement>(`input[aria-label="${ariaLabel}"]`);
}

function findSelect(ariaLabel: string) {
  return document.querySelector<HTMLButtonElement>(
    `button[aria-haspopup="listbox"][aria-label="${ariaLabel}"]`,
  );
}

function findButton(label: string) {
  return Array.from(document.querySelectorAll("button")).find((button) =>
    button.textContent?.includes(label),
  );
}

function checkbox(ariaLabel: string) {
  return document.querySelector<HTMLInputElement>(
    `input[type="checkbox"][aria-label="${ariaLabel}"]`,
  );
}

function setInputValue(input: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
  act(() => {
    setter?.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

function openSelect(ariaLabel: string) {
  const trigger = findSelect(ariaLabel);
  expect(trigger).toBeInstanceOf(HTMLButtonElement);
  act(() => trigger?.click());
  return Array.from(
    document.querySelectorAll<HTMLElement>(
      `[role="listbox"][aria-label="${ariaLabel}"] [role="option"]`,
    ),
  );
}

function chooseOption(options: HTMLElement[], label: string) {
  const option = options.find((item) => item.textContent?.trim() === label);
  expect(option).toBeDefined();
  act(() => option?.click());
}

function toggleCheckbox(input: HTMLInputElement) {
  act(() => {
    input.click();
  });
}

function readModel(): SubscriptionEditorValue {
  const node = document.querySelector('[data-testid="model"]');
  return JSON.parse(node?.textContent ?? "{}") as SubscriptionEditorValue;
}

function sub(
  overrides: Partial<ConnectorEventSubscriptionView> = {},
): ConnectorEventSubscriptionView {
  return { id: "ops", sessions: { mode: "bound" }, types: [], deliver: "notice", ...overrides };
}

describe("SubscriptionEditor", () => {
  const originalScrollIntoView = HTMLElement.prototype.scrollIntoView;
  const reactActEnvironment = globalThis as ReactActEnvironmentGlobal;
  let container: HTMLDivElement;
  let root: Root | null;

  beforeEach(() => {
    HTMLElement.prototype.scrollIntoView = vi.fn();
    reactActEnvironment.IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(() => {
    HTMLElement.prototype.scrollIntoView = originalScrollIntoView;
    act(() => {
      root?.unmount();
    });
    root = null;
    container.remove();
    reactActEnvironment.IS_REACT_ACT_ENVIRONMENT = false;
  });

  async function render(element: ReactElement) {
    await act(async () => {
      root?.render(element);
    });
  }

  it("面板按当前投递形态过滤（已勾选跨形态项保留、自定义(既有)组常显）", async () => {
    await render(
      <Harness
        initial={{ enabled: true, subscriptions: [sub({ types: ["turn.*", "my.custom"] })] }}
      />,
    );

    // notice 过滤：notice / notice·digest 组可见；content / stream / 未接线组隐藏。
    expect(checkbox("turn.*")?.checked).toBe(true);
    expect(checkbox("my.custom")?.checked).toBe(true);
    expect(checkbox("assistant_message")).toBeNull();
    expect(checkbox("assistant_delta")).toBeNull();
    expect(checkbox("user_message")).toBeNull();
    expect(document.body.textContent).toContain("已选 2 项:turn.*、my.custom");
    expect(document.body.textContent).toContain("面板按当前投递形态过滤");
    expect(readModel()).toEqual({
      enabled: true,
      subscriptions: [sub({ types: ["turn.*", "my.custom"] })],
    });
  });

  it("切换投递形态后对应分组出现；勾选唯一形态类型锁定形态并自动打开总开关", async () => {
    await render(<Harness initial={{ enabled: false, subscriptions: [sub()] }} />);
    expect((findInput("启用事件订阅（policy.events）") as HTMLInputElement).checked).toBe(false);
    // 默认 notice 过滤：content 组不可见，切换形态后出现。
    expect(checkbox("assistant_message")).toBeNull();
    chooseOption(openSelect("投递形态"), "content（正文副本）");
    const typeBox = checkbox("assistant_message");
    expect(typeBox).not.toBeNull();

    toggleCheckbox(typeBox as HTMLInputElement);

    const deliver = findSelect("投递形态");
    expect(deliver?.textContent).toBe("content（正文副本）");
    expect(deliver?.disabled).toBe(true);
    expect(document.body.textContent).toContain("由所选类型推导");
    expect((findInput("启用事件订阅（policy.events）") as HTMLInputElement).checked).toBe(true);

    expect(readModel()).toEqual({
      enabled: true,
      subscriptions: [sub({ types: ["assistant_message"], deliver: "content" })],
    });
  });

  it("多形态类型收敛选项（completion → notice/digest 可选）", async () => {
    await render(
      <Harness initial={{ enabled: true, subscriptions: [sub({ types: ["completion"] })] }} />,
    );

    expect(findSelect("投递形态")?.disabled).toBe(false);
    const options = openSelect("投递形态");
    expect(options.map((option) => option.textContent)).toEqual([
      "notice（通知）",
      "digest（聚合摘要）",
    ]);
    expect(document.body.textContent).toContain("可选:notice/digest");

    chooseOption(options, "digest（聚合摘要）");
    expect(findSelect("投递形态")?.textContent).toBe("digest（聚合摘要）");
    expect(readModel().subscriptions[0].deliver).toBe("digest");
  });

  it("跨形态冲突：告警可见，一键拆分按形态拆成两条并保留 id 后缀", async () => {
    await render(
      <Harness
        initial={{ enabled: true, subscriptions: [sub({ types: ["assistant_message", "turn.*"] })] }}
      />,
    );

    expect(document.body.textContent).toContain("assistant_message 需要 deliver=content");
    expect(findButton("一键拆分为多条订阅")).not.toBeNull();

    act(() => {
      findButton("一键拆分为多条订阅")?.click();
    });

    expect(readModel()).toEqual({
      enabled: true,
      subscriptions: [
        sub({ types: ["assistant_message"], deliver: "content" }),
        sub({ id: "ops-2", types: ["turn.*"], deliver: "notice" }),
      ],
    });
    expect(findButton("一键拆分为多条订阅")).toBeUndefined();
  });

  it("既有跨形态勾选保留可见并可取消：取消后分组随过滤消失", async () => {
    await render(
      <Harness
        initial={{
          enabled: true,
          subscriptions: [sub({ types: ["assistant_message", "agent.turn.finished"] })],
        }}
      />,
    );

    // deliver=notice 收敛不了（turn 类允许 notice）：冲突项保持可见 + 告警。
    expect(checkbox("assistant_message")?.checked).toBe(true);
    expect(document.body.textContent).toContain("assistant_message 需要 deliver=content");

    toggleCheckbox(checkbox("assistant_message") as HTMLInputElement);

    expect(checkbox("assistant_message")).toBeNull();
    expect(readModel().subscriptions[0].types).toEqual(["agent.turn.finished"]);
  });

  it("未接线类型告警（勾选不会投递），且保留形态自由选择", async () => {
    await render(
      <Harness initial={{ enabled: true, subscriptions: [sub({ types: ["user_message"] })] }} />,
    );

    expect(document.body.textContent).toContain("user_message 暂未接出站映射(不会投递)");
    expect(findButton("一键拆分为多条订阅")).toBeUndefined();
    expect(openSelect("投递形态")).toHaveLength(4);
  });

  it("自定义/别名输入：差分合并进 types，删除即移除", async () => {
    await render(<Harness initial={{ enabled: true, subscriptions: [sub()] }} />);

    const custom = findInput("自定义/别名") as HTMLInputElement;
    setInputValue(custom, "approval");
    expect(readModel().subscriptions[0].types).toEqual(["approval"]);
    expect(document.body.textContent).toContain("已选 1 项:approval");

    setInputValue(custom, "approval, my.custom");
    expect(readModel().subscriptions[0].types).toEqual(["approval", "my.custom"]);

    setInputValue(custom, "my.custom");
    expect(readModel().subscriptions[0].types).toEqual(["my.custom"]);
  });

  it("会话范围联动：非 ids 模式禁用会话列表并提示", async () => {
    await render(
      <Harness
        initial={{
          enabled: true,
          subscriptions: [sub({ sessions: { mode: "bound", ids: ["s1"] } })],
        }}
      />,
    );

    const ids = findInput("会话 ID 列表") as HTMLInputElement;
    expect(ids.disabled).toBe(true);
    expect(ids.placeholder).toBe("(mode=ids 时生效)");

    chooseOption(openSelect("会话范围"), "指定会话");

    const idsAfter = findInput("会话 ID 列表") as HTMLInputElement;
    expect(idsAfter.disabled).toBe(false);
    expect(idsAfter.value).toBe("s1");
    expect(idsAfter.placeholder).toBe("session_a, session_b");
  });
});