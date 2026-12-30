import { useEffect, useRef } from "react";

import { useFocusTrap } from "@/components/ui/use-focus-trap";
import { useFocusRestore } from "./use-focus-restore";

/** Keep focus on a stable control while the dialog body loads asynchronously. */
export function useDialogFocus(open: boolean) {
  const panelRef = useRef<HTMLDivElement>(null);
  useFocusRestore(open);
  useFocusTrap(panelRef, open);

  useEffect(() => {
    const panel = panelRef.current;
    if (open && panel) {
      // 原生 autoFocus 早于 useFocusRestore 记录入口；表单在记录之后再聚焦首字段。
      const target = panel.querySelector<HTMLElement>("[data-dialog-initial-focus]")
        ?? panel.querySelector<HTMLElement>("[data-dialog-close]")
        ?? panel;
      target.focus();
    }
  }, [open]);

  return panelRef;
}
