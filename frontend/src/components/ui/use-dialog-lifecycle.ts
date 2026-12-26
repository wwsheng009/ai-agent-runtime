import { useEffect, useLayoutEffect, useRef } from "react";

// P0-3：设置域对话框共享生命周期（body 滚动锁定 + Esc 关闭）。
// 原先 settings-dialog 与 config-domain-dialog 各自重复两份同构 effect。
//
// 嵌套弹层（例如团队详情弹窗里再打开的表单弹层）必须只让最上层响应 Esc，
// 否则一次 Esc 会把整叠弹层全部关掉。这里用模块级栈维护打开顺序。
const dialogStack: symbol[] = [];

export function useDialogLifecycle(open: boolean, onClose: () => void) {
  const tokenRef = useRef<symbol | null>(null);
  // onClose 通常是内联箭头函数，每次渲染都是新引用。
  // 若把它放进 effect 依赖，父弹层每次重渲染都会「出栈再入栈」，
  // 把已经打开的子弹层挤下栈顶，Esc 就会误关父弹层。
  // 因此用 ref 持有最新回调，让入栈顺序严格等于真实打开顺序。
  const onCloseRef = useRef(onClose);
  useLayoutEffect(() => {
    onCloseRef.current = onClose;
  }, [onClose]);

  useEffect(() => {
    if (!open || typeof document === "undefined") {
      return;
    }

    const previousOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";

    return () => {
      document.body.style.overflow = previousOverflow;
    };
  }, [open]);

  useEffect(() => {
    if (!open || typeof window === "undefined") {
      return;
    }
    const token = Symbol("dialog");
    tokenRef.current = token;
    dialogStack.push(token);

    return () => {
      const index = dialogStack.lastIndexOf(token);
      if (index >= 0) {
        dialogStack.splice(index, 1);
      }
      tokenRef.current = null;
    };
  }, [open]);

  useEffect(() => {
    if (!open) {
      return;
    }

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape") {
        return;
      }
      const token = tokenRef.current;
      // 只有最上层弹层消费 Esc；下层弹层保持打开。
      if (!token || dialogStack[dialogStack.length - 1] !== token) {
        return;
      }
      event.preventDefault();
      onCloseRef.current();
    };

    window.addEventListener("keydown", handleKeyDown);
    return () => {
      window.removeEventListener("keydown", handleKeyDown);
    };
  }, [open]);
}
