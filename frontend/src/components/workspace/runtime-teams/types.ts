// Team 面板的视图与入口类型。对外只有一个运行视图，定义类视图保留为配置入口。

export type RuntimeTeamsProps = {
  className?: string;
  error: string | null;
  isLoading: boolean;
  isRefreshing?: boolean;
  onRefresh?: () => void;
  showHeader?: boolean;
  sourceSessionId?: string;
};

export type RuntimeTeamsView =
  "runs" | "profiles" | "plans" | "workflows" | "blueprints";

export function resolveRuntimeTeamsView(
  requestedView: string | null,
): RuntimeTeamsView {
  if (
    requestedView === "profiles" ||
    requestedView === "plans" ||
    requestedView === "workflows" ||
    requestedView === "blueprints"
  ) {
    return requestedView;
  }
  // 旧链接里的 teams / dispatch 视图参数一律归一为运行视图。
  return "runs";
}

export function shouldPersistDefaultRuntimeTeamsView(
  requestedView: string | null,
): boolean {
  return (
    requestedView === null ||
    requestedView === "teams" ||
    requestedView === "dispatch"
  );
}
