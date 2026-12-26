import {
  startTransition,
  useEffectEvent,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import type { RuntimeLogEntry } from "@/types/runtime";

// Keep this in sync with the grid's Tailwind lg breakpoint.
const desktopQuery = "(min-width: 64rem)";
type LogsView = "split" | "list" | { cursor: number };

export function useLogsPanes(
  entries: RuntimeLogEntry[],
  selectedCursor: number | null,
  setSelectedCursor: (cursor: number) => void,
) {
  const listRef = useRef<HTMLElement>(null);
  const detailRef = useRef<HTMLElement>(null);
  const backRef = useRef<HTMLButtonElement>(null);
  const [media] = useState(() =>
    typeof window === "undefined" ? undefined : window.matchMedia?.(desktopQuery),
  );
  const [view, setView] = useState<LogsView>(() =>
    media?.matches === false ? "list" : "split",
  );

  // Follow a live cursor change, but don't silently replace an evicted or
  // filtered-out selection with the hook's fallback first row.
  if (typeof view === "object" && view.cursor !== selectedCursor) {
    setView(
      selectedCursor !== null && entries.some((entry) => entry.cursor === view.cursor)
        ? { cursor: selectedCursor }
        : "list",
    );
  }

  const resize = useEffectEvent((event: MediaQueryListEvent) => {
    const active = document.activeElement;
    if (event.matches) {
      if (active === backRef.current) {
        detailRef.current?.focus({ preventScroll: true });
      }
      setView("split");
    } else {
      const inDetail = detailRef.current?.contains(active);
      if (inDetail && selectedCursor === null) {
        listRef.current?.focus({ preventScroll: true });
      }
      setView(inDetail && selectedCursor !== null ? { cursor: selectedCursor } : "list");
    }
  });

  useLayoutEffect(() => {
    media?.addEventListener("change", resize);
    return () => media?.removeEventListener("change", resize);
  }, [media]);

  const pane = typeof view === "object" ? "detail" : view;
  const previousPane = useRef(pane);
  useLayoutEffect(() => {
    const previous = previousPane.current;
    previousPane.current = pane;
    const active = document.activeElement;
    if (previous === "list" && pane === "detail") {
      backRef.current?.focus({ preventScroll: true });
      backRef.current?.scrollIntoView?.({ block: "start", behavior: "instant" });
    } else if (previous === "detail" && pane === "list") {
      // A filter or refresh in the header may still have keyboard focus.
      if (active !== document.body && !detailRef.current?.contains(active)) return;
      const list = listRef.current;
      const target = list?.querySelector<HTMLButtonElement>('[aria-current="true"]') ?? list;
      target?.focus({ preventScroll: true });
      target?.scrollIntoView?.({
        block: target === list ? "start" : "center",
        behavior: "instant",
      });
    } else if (listRef.current?.contains(active) || detailRef.current?.contains(active)) {
      active?.scrollIntoView?.({ block: "nearest", behavior: "instant" });
    }
  }, [pane]);

  function openDetail(cursor: number) {
    // React Router transitions URL updates. Open the pane with the same render.
    startTransition(() => {
      setSelectedCursor(cursor);
      setView({ cursor });
    });
  }

  return {
    pane,
    listRef,
    detailRef,
    backRef,
    selectEntry: pane === "split" ? setSelectedCursor : openDetail,
    showList: () => setView("list"),
  };
}
