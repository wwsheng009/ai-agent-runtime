import { act, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { ConnectorSchema, ConnectorView } from "@/types/runtime";

import { ConnectorRow } from "./connector-row";

type RowProps = ComponentProps<typeof ConnectorRow>;

const item: ConnectorView = {
  id: "example",
  name: "Example",
  provider: "sample",
  mode: "polling",
  policy: {},
  enabled: true,
  active_owner: "other-host",
  owned_by_current_host: false,
};

const actions = [
  { key: "start", label: "扫码登录", kind: "qr" },
  { key: "check", label: "查看状态", kind: "button" },
];
const schema: ConnectorSchema = {
  version: "1",
  providers: [{ provider: item.provider, label: "Sample", fields: [], actions }],
};

function callbacks() {
  return {
    onRunAction: vi.fn(),
    onSetLogs: vi.fn(),
    onToggle: vi.fn(),
    onEdit: vi.fn(),
    onSetTest: vi.fn(),
    onTakeover: vi.fn(),
    onReload: vi.fn(),
    onDelete: vi.fn(),
  };
}

describe("ConnectorRow", () => {
  let container: HTMLDivElement;
  let root: Root;
  let handlers: ReturnType<typeof callbacks>;

  beforeEach(() => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    container = document.createElement("div");
    document.body.append(container);
    root = createRoot(container);
    handlers = callbacks();
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  function render(overrides: Partial<RowProps> = {}) {
    const props = { item, schema, bindings: [], busy: false, ...handlers, ...overrides };
    act(() => {
      root.render(
        <ul>
          <ConnectorRow {...props} />
        </ul>,
      );
    });
  }

  function button(label: string) {
    const match = Array.from(container.querySelectorAll("button")).find(
      (node) => node.textContent === label,
    );
    if (!match) throw new Error(`Missing button: ${label}`);
    return match;
  }

  function click(label: string) {
    act(() => button(label).click());
  }

  function panel() {
    const id = button("更多").getAttribute("aria-controls");
    const group = id && document.getElementById(id);
    if (!group) throw new Error("Missing connector actions");
    return group;
  }

  it("keeps the primary controls visible and labels an ordinary button group", () => {
    render();
    const more = button("更多");
    const group = panel();
    expect(more.getAttribute("aria-expanded")).toBe("false");
    expect(group.hidden).toBe(true);
    expect(group.getAttribute("role")).toBe("group");
    expect(group.getAttribute("aria-labelledby")).toBe(more.id);
    expect(more.getAttribute("aria-label")).toContain(item.name);
    const visible = Array.from(container.querySelectorAll("button")).filter(
      (node) => !node.closest("[hidden]"),
    );
    expect(visible.map((node) => node.textContent)).toEqual([
      "停用", "编辑", "测试消息", "更多",
    ]);
    click("停用");
    click("编辑");
    click("测试消息");
    expect(handlers.onToggle).toHaveBeenCalledWith(item);
    expect(handlers.onEdit).toHaveBeenCalledWith(item);
    expect(handlers.onSetTest).toHaveBeenCalledWith(item);

    click("更多");
    expect(more.getAttribute("aria-expanded")).toBe("true");
    expect(group.hidden).toBe(false);
    const labels = Array.from(group.querySelectorAll("button"), (node) => node.textContent);
    expect(labels).toEqual(["日志", "扫码登录", "查看状态", "抢占", "重新加载", "删除"]);
    click("更多");
    expect(group.hidden).toBe(true);
  });

  it("dispatches each secondary action once and leaves confirmations to the page", () => {
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    render();
    for (const [label, handler] of [
      ["日志", handlers.onSetLogs],
      ["抢占", handlers.onTakeover],
      ["重新加载", handlers.onReload],
      ["删除", handlers.onDelete],
    ] as const) {
      click("更多");
      expect(panel().hidden).toBe(false);
      click(label);
      expect(handler).toHaveBeenCalledExactlyOnceWith(item);
      expect(panel().hidden).toBe(true);
    }
    expect(confirm).not.toHaveBeenCalled();
    for (const action of actions) {
      click("更多");
      click(action.label);
      expect(panel().hidden).toBe(true);
    }
    expect(handlers.onRunAction.mock.calls).toEqual(actions.map((action) => [item, action]));
  });

  it("returns focus on Escape and leaves outside activation with its target", () => {
    render();
    click("更多");
    expect(document.activeElement).toBe(button("日志"));
    button("查看状态").focus();
    const escape = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
    act(() => {
      button("查看状态").dispatchEvent(escape);
    });
    expect(escape.defaultPrevented).toBe(true);
    expect(panel().hidden).toBe(true);
    expect(document.activeElement).toBe(button("更多"));

    click("更多");
    button("编辑").focus();
    click("编辑");
    expect(handlers.onEdit).toHaveBeenCalledExactlyOnceWith(item);
    expect(panel().hidden).toBe(true);
    expect(document.activeElement).toBe(button("编辑"));
  });

  it("lets the invoked dialog retain focus when the disclosure closes", () => {
    const dialog = document.createElement("div");
    dialog.setAttribute("role", "dialog");
    dialog.tabIndex = -1;
    const openDialog = () => {
      container.append(dialog);
      dialog.focus();
    };
    render({ onRunAction: openDialog, onSetLogs: openDialog });
    for (const label of ["日志", "扫码登录"]) {
      click("更多");
      button(label).focus();
      click(label);
      expect(panel().hidden).toBe(true);
      expect(document.activeElement).toBe(dialog);
      dialog.remove();
    }
  });

  it("keeps disclosure targets and provider callbacks scoped to their own rows", () => {
    const other = { ...item, id: "other", name: "Other" };
    const props = { schema, bindings: [], busy: false, ...handlers };
    act(() => {
      root.render(
        <ul>
          <ConnectorRow {...props} item={item} />
          <ConnectorRow {...props} item={other} />
        </ul>,
      );
    });
    const [first, second] = container.querySelectorAll<HTMLButtonElement>("button[aria-controls]");
    const [firstGroup, secondGroup] = container.querySelectorAll<HTMLElement>('[role="group"]');
    expect(first.getAttribute("aria-controls")).toBe(firstGroup.id);
    expect(second.getAttribute("aria-controls")).toBe(secondGroup.id);
    expect(firstGroup.id).not.toBe(secondGroup.id);
    act(() => first.click());
    act(() => second.click());
    expect(firstGroup.hidden).toBe(true);
    expect(secondGroup.hidden).toBe(false);
    act(() => secondGroup.querySelectorAll("button")[1].click());
    expect(handlers.onRunAction).toHaveBeenCalledExactlyOnceWith(other, actions[0]);
    expect(secondGroup.hidden).toBe(true);
  });

  it("closes on a busy transition and blocks all buttons until the row is ready", () => {
    render();
    click("更多");
    render({ busy: true });
    expect(panel().hidden).toBe(true);
    for (const node of container.querySelectorAll("button")) {
      expect(node.disabled).toBe(true);
      act(() => node.click());
    }
    for (const handler of Object.values(handlers)) {
      expect(handler).not.toHaveBeenCalled();
    }
    render();
    expect(panel().hidden).toBe(true);
    click("更多");
    expect(panel().hidden).toBe(false);
  });

  it("gates provider actions on enabled and edit on schema availability", () => {
    const disabled = { ...item, enabled: false };
    render({ item: disabled });
    click("启用");
    expect(handlers.onToggle).toHaveBeenCalledWith(disabled);
    click("更多");
    for (const action of actions) {
      expect(button(action.label).disabled).toBe(true);
      click(action.label);
    }
    expect(handlers.onRunAction).not.toHaveBeenCalled();
    expect(panel().hidden).toBe(false);
    expect(panel().textContent).not.toContain("抢占");
    click("日志");
    expect(handlers.onSetLogs).toHaveBeenCalledWith(disabled);

    render({ schema: null });
    expect(button("编辑").disabled).toBe(true);
    click("更多");
    expect(panel().textContent).not.toContain("扫码登录");
    expect(button("重新加载").disabled).toBe(false);
    expect(button("删除").disabled).toBe(false);
  });

  it.each([
    { active_owner: "", owned_by_current_host: false },
    { active_owner: "local", owned_by_current_host: true },
  ])("omits takeover for local or unclaimed connectors ($active_owner)", (owner) => {
    render({ item: { ...item, ...owner } });
    click("更多");
    expect(panel().textContent).not.toContain("抢占");
  });

  it("bounds a long action list and allows unbroken labels to wrap on narrow rows", () => {
    const longLabel = "Example".repeat(40);
    const manyActions = Array.from({ length: 20 }, (_, index) => ({
      key: String(index),
      label: longLabel + index,
      kind: "button",
    }));
    render({
      schema: {
        ...schema,
        providers: [{ ...schema.providers[0], actions: manyActions }],
      },
    });
    click("更多");
    const group = panel();
    // jsdom 没有排版引擎，这里只校验约束和完整文案。
    expect(group.classList).toContain("w-full");
    expect(group.classList).toContain("min-w-0");
    expect(group.classList).toContain("overflow-y-auto");
    expect(group.className).toContain("max-h-");
    const last = manyActions[manyActions.length - 1];
    const action = button(last.label);
    expect(action.classList).toContain("wrap-anywhere");
    expect(action.classList).toContain("whitespace-normal");
    click(last.label);
    expect(handlers.onRunAction).toHaveBeenCalledExactlyOnceWith(item, last);
  });
});
