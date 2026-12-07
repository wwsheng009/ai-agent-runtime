// 模板面板的「发布后下一步」可以在执行计划面板之外触发一次编译。
// 计划面板常驻挂载（随 team_view 切换显隐，不会重新挂载），
// 所以编译成功后必须显式通知它刷新目录，否则用户切过去看到的是空列表，
// 会误以为编译失败。这里沿用 model catalog 的窗口事件广播模式。
const runtimeTeamPlansChangedEvent = "runtime:team-plans-changed";

export function notifyRuntimeTeamPlansChanged() {
  if (typeof window !== "undefined") {
    window.dispatchEvent(new Event(runtimeTeamPlansChangedEvent));
  }
}

export function subscribeRuntimeTeamPlansChanged(onChange: () => void) {
  if (typeof window === "undefined") {
    return () => {};
  }
  const handleChange = () => {
    onChange();
  };
  window.addEventListener(runtimeTeamPlansChangedEvent, handleChange);
  return () => {
    window.removeEventListener(runtimeTeamPlansChangedEvent, handleChange);
  };
}
