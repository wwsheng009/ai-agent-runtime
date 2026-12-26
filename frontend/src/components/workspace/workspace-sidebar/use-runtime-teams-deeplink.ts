// 团队面板深链：URL 带 team_view / team_run_id 时自动打开团队详情弹层。
// 之前刷新或从通知/分享链接进入时，查询参数会被保留但弹层关闭，
// 用户看到地址栏指向某个运行、界面上却什么都没有，连续性被打断。

import { useEffect, useRef } from "react";
import { useSearchParams } from "react-router-dom";

export function useRuntimeTeamsDeepLink(
  open: boolean,
  setOpen: (next: boolean) => void,
) {
  const [searchParams, setSearchParams] = useSearchParams();
  const wanted =
    searchParams.has("team_view") || searchParams.has("team_run_id");
  /** 本次深链是否已经打开过面板（避免重复触发）。 */
  const appliedRef = useRef(false);
  /** 用于区分首次打开与用户刚刚关闭面板。 */
  const previousOpenRef = useRef(open);

  useEffect(() => {
    const wasOpen = previousOpenRef.current;
    previousOpenRef.current = open;

    if (!wanted) {
      appliedRef.current = false;
      return;
    }
    if (open) {
      return;
    }

    // team_view/team_run_id 既可以来自外部深链，也会在弹层内部切换
    // 视图时写入 URL。后者关闭时不能再次被本 effect 当作深链自动打开。
    if (wasOpen) {
      appliedRef.current = false;
      const next = new URLSearchParams(searchParams);
      next.delete("team_view");
      next.delete("team_run_id");
      next.delete("team_scope");
      setSearchParams(next, { replace: true });
      return;
    }

    if (appliedRef.current) {
      return;
    }
    appliedRef.current = true;
    setOpen(true);
  }, [open, searchParams, setOpen, setSearchParams, wanted]);
}
