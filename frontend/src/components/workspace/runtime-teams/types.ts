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

export type RuntimeTeamsView = "runs" | "templates";

export function resolveRuntimeTeamsView(
  requestedView: string | null,
): RuntimeTeamsView {
  if (requestedView === "templates") {
    return requestedView;
  }
  return "runs";
}

export function shouldPersistDefaultRuntimeTeamsView(
  requestedView: string | null,
): boolean {
  return requestedView === null;
}
