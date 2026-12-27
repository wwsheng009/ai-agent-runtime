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
      (panel.querySelector<HTMLElement>("[data-dialog-close]") ?? panel).focus();
    }
  }, [open]);

  return panelRef;
}
