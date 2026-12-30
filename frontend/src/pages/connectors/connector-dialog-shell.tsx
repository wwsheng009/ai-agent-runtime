import { useLayoutEffect, useRef, type ReactNode } from "react";

import { DialogOverlay, DialogPanel } from "@/components/ui/dialog-shell";
import { useDialogLifecycle } from "@/components/ui/use-dialog-lifecycle";
import { useDialogFocus } from "@/hooks/workspace/use-dialog-focus";

// 与设置窗口共用弹层栈；取消操作只返回连接器列表，不退出设置。
export function ConnectorDialogShell({ children, className, label, onDismiss, scanning = false }: {
  children: ReactNode;
  className: string;
  label: string;
  onDismiss: () => void;
  scanning?: boolean;
}) {
  useDialogLifecycle(true, onDismiss);
  const ref = useDialogFocus(true);
  // 扫码页替换编辑表单，不另开弹窗；只在切换页时移交焦点。
  const wasScanning = useRef(scanning);
  useLayoutEffect(() => {
    if (wasScanning.current === scanning) return;
    wasScanning.current = scanning;
    const selector = scanning ? "[data-dialog-close]" : "[data-rescan-trigger]";
    ref.current?.querySelector<HTMLElement>(selector)?.focus();
  }, [ref, scanning]);

  return (
    <DialogOverlay className="z-[120]" onDismiss={onDismiss}>
      <DialogPanel
        aria-label={label}
        aria-modal="true"
        className={className}
        ref={ref}
        role="dialog"
        tabIndex={-1}
      >
        {children}
      </DialogPanel>
    </DialogOverlay>
  );
}
