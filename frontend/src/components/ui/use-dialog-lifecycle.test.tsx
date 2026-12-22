// @vitest-environment jsdom

import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { useDialogLifecycle } from "./use-dialog-lifecycle";

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

function pressEscape() {
  act(() => {
    window.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, key: "Escape" }),
    );
  });
}

function clickTestId(container: HTMLElement, testId: string) {
  const target = container.querySelector(
    `[data-testid="${testId}"]`,
  ) as HTMLButtonElement | null;
  act(() => {
    target?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  });
}

/**
 * 模拟「团队详情弹窗 → 编辑 Team Template 弹层」的双层结构：
 * 父层始终打开，子层由父层内部状态控制。
 * 两个 onClose 都用内联箭头函数，复现真实场景里引用每次渲染都变化的条件。
 */
function NestedDialogs({
  onChildClose,
  onParentClose,
}: {
  onChildClose: () => void;
  onParentClose: () => void;
}) {
  const [childOpen, setChildOpen] = useState(false);

  useDialogLifecycle(true, () => onParentClose());

  return (
    <div>
      <button
        data-testid="open-child"
        onClick={() => setChildOpen(true)}
        type="button"
      >
        open child
      </button>
      {childOpen ? (
        <ChildDialog
          onClose={() => {
            onChildClose();
            setChildOpen(false);
          }}
        />
      ) : null}
    </div>
  );
}

function ChildDialog({ onClose }: { onClose: () => void }) {
  useDialogLifecycle(true, () => onClose());
  return <div role="dialog" />;
}

describe("useDialogLifecycle", () => {
  let container: HTMLDivElement;
  let root: Root | null;

  beforeEach(() => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
  });

  afterEach(() => {
    if (root) {
      act(() => root?.unmount());
    }
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  it("closes only the topmost dialog on Escape", () => {
    const onParentClose = vi.fn();
    const onChildClose = vi.fn();

    act(() => {
      root?.render(
        <NestedDialogs
          onChildClose={onChildClose}
          onParentClose={onParentClose}
        />,
      );
    });
    clickTestId(container, "open-child");
    expect(container.querySelector('[role="dialog"]')).toBeInstanceOf(HTMLElement);

    pressEscape();

    expect(onChildClose).toHaveBeenCalledTimes(1);
    expect(onParentClose).not.toHaveBeenCalled();
    expect(container.querySelector('[role="dialog"]')).toBeNull();
  });

  it("lets the parent close on Escape once the child is gone", () => {
    const onParentClose = vi.fn();
    const onChildClose = vi.fn();

    act(() => {
      root?.render(
        <NestedDialogs
          onChildClose={onChildClose}
          onParentClose={onParentClose}
        />,
      );
    });
    clickTestId(container, "open-child");

    pressEscape();
    expect(onParentClose).not.toHaveBeenCalled();

    pressEscape();
    expect(onParentClose).toHaveBeenCalledTimes(1);
  });

  it("keeps the child on top when the parent re-renders", () => {
    // 回归：onClose 是内联函数时，父层重渲染曾让入栈 effect 重跑，
    // 把父层重新压到栈顶，结果一次 Esc 关掉整叠弹窗。
    const onParentClose = vi.fn();
    const onChildClose = vi.fn();

    function Harness() {
      const [, setTick] = useState(0);
      return (
        <div>
          <button
            data-testid="rerender"
            onClick={() => setTick((value) => value + 1)}
            type="button"
          >
            rerender
          </button>
          <NestedDialogs
            onChildClose={onChildClose}
            onParentClose={onParentClose}
          />
        </div>
      );
    }

    act(() => {
      root?.render(<Harness />);
    });
    clickTestId(container, "open-child");

    for (let index = 0; index < 3; index += 1) {
      clickTestId(container, "rerender");
    }

    pressEscape();

    expect(onChildClose).toHaveBeenCalledTimes(1);
    expect(onParentClose).not.toHaveBeenCalled();
  });
});
