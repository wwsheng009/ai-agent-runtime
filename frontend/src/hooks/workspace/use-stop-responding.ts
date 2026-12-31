import { useCallback } from "react";

import { useEscapeStopResponding } from "@/hooks/workspace/use-escape-stop-responding";

export type UseStopRespondingOptions = {
  /** 本地回合身份；缺席 = 刷新后的页面（没有本地请求可 abort）。 */
  activeTurnId: string | null | undefined;
  /** 选中会话是否在途（本地回合或刷新续传），驱动 Esc 快捷键。 */
  currentSessionResponding: boolean;
  /** 本地回合与续传回合均由回执和终态事件决定收尾。 */
  stopResponding: () => void;
  /** 刷新续传：向服务端显式投递 interrupt。 */
  stopResumedTurn: () => void;
};

/** Stop 和 Esc 共用入口；点击本身不是待办终态。 */
export function useStopResponding({
  activeTurnId,
  currentSessionResponding,
  stopResponding,
  stopResumedTurn,
}: UseStopRespondingOptions) {
  const stop = useCallback(() => {
    if (activeTurnId) stopResponding();
    else void stopResumedTurn();
  }, [activeTurnId, stopResponding, stopResumedTurn]);

  useEscapeStopResponding({ onStop: stop, responding: currentSessionResponding });

  return stop;
}
