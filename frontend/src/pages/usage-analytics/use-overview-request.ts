import { useCallback, useLayoutEffect, useRef } from "react";

// 每组请求独立管理。筛选提交时立即使旧请求失效，手动刷新也要取消尚未触发的定时器。
export function useOverviewRequest(load: (signal: AbortSignal) => Promise<void>, delayMs = 0) {
  const request = useRef<AbortController | null>(null);
  const timer = useRef<number | undefined>(undefined);
  const cancel = useCallback(() => {
    window.clearTimeout(timer.current);
    request.current?.abort();
  }, []);

  const refresh = useCallback(() => {
    cancel();
    const controller = new AbortController();
    request.current = controller;
    void load(controller.signal);
  }, [cancel, load]);

  useLayoutEffect(() => {
    if (delayMs) timer.current = window.setTimeout(refresh, delayMs);
    else refresh();
    return cancel;
  }, [cancel, delayMs, refresh]);

  return refresh;
}
