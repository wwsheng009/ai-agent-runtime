// 由 components/workspace/runtime-teams.tsx 机械拆分而来（P0-2），仅搬迁不改语义。

import { type RuntimeTeamRecord, type RuntimeTeamSummaryEntry } from "@/lib/runtime-api";

export type RuntimeTeamsProps = {
  className?: string;
  error: string | null;
  isLoading: boolean;
  isRefreshing?: boolean;
  onRefresh?: () => void;
  showHeader?: boolean;
  summaries: RuntimeTeamSummaryEntry[];
  teams: RuntimeTeamRecord[];
};

export type RuntimeTeamsView =
  | "teams"
  | "runs"
  | "dispatch"
  | "profiles"
  | "plans"
  | "workflows"
  | "blueprints";

export function resolveRuntimeTeamsView(
  requestedView: string | null,
  hasRunDeepLink: boolean,
  hasTeams: boolean,
  isLoading = false,
): RuntimeTeamsView {
  if (
    requestedView === "teams" ||
    requestedView === "runs" ||
    requestedView === "dispatch" ||
    requestedView === "profiles" ||
    requestedView === "plans" ||
    requestedView === "workflows" ||
    requestedView === "blueprints"
  ) {
    return requestedView;
  }
  if (hasRunDeepLink || (!hasTeams && !isLoading)) {
    return "runs";
  }
  return "teams";
}

export function shouldPersistDefaultRuntimeTeamsView({
  requestedView,
  hasRunDeepLink,
  hasTeams,
  isLoading,
}: {
  requestedView: string | null;
  hasRunDeepLink: boolean;
  hasTeams: boolean;
  isLoading: boolean;
}): boolean {
  return !hasTeams && !isLoading && requestedView === null && !hasRunDeepLink;
}
