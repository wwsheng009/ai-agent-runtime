import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string, values?: Record<string, unknown>) =>
      values ? `${key} ${Object.values(values).join(" ")}` : key,
  }),
}));

import {
  createEmptyTeamDetailsSegments,
  type TeamDetailsState,
} from "@/components/workspace/runtime-teams/shared";
import type {
  RuntimeTeamRecord,
  RuntimeTeamSummaryEntry,
} from "@/types/runtime";

import { RuntimeTeamVerdictBanner } from "./verdict-banner";

const team: RuntimeTeamRecord = {
  id: "team-abc",
  status: "active",
  workspace_id: "ws-1",
};

function buildDetails(
  overrides: Partial<TeamDetailsState> = {},
): TeamDetailsState {
  return {
    events: [],
    eventCursor: 0,
    latestEventSeq: 0,
    finalSummary: "",
    summaryState: "unknown",
    graph: null,
    mailbox: [],
    pathClaims: [],
    tasks: [],
    teammates: [],
    preflight: null,
    segments: createEmptyTeamDetailsSegments(),
    isStale: false,
    ...overrides,
  };
}

function buildSummary(
  counts: Record<string, number>,
  total: number,
): RuntimeTeamSummaryEntry {
  return {
    team_id: "team-abc",
    tasks: { total, counts },
    teammates: { total: 0 },
  };
}

function render(
  details: TeamDetailsState,
  summary: RuntimeTeamSummaryEntry | undefined,
  status = "active",
) {
  return renderToStaticMarkup(
    <RuntimeTeamVerdictBanner
      details={details}
      isDetailsLoading={false}
      selectedSummary={summary}
      selectedTeam={{ ...team, status }}
    />,
  );
}

describe("RuntimeTeamVerdictBanner", () => {
  it("reports failure and offers a next step for a failed team", () => {
    const markup = render(
      buildDetails(),
      buildSummary({ failed: 2, done: 0 }, 2),
      "failed",
    );

    expect(markup).toContain("panels.teamsPanels.details.verdict.failed");
    expect(markup).toContain("nextStepNewTeam");
    expect(markup).not.toContain("nextStepWait");
  });

  it("reports the blocker and its remediation when nothing failed yet", () => {
    const details = buildDetails({
      preflight: {
        team_id: "team-abc",
        readiness: false,
        preflight: {
          team_id: "team-abc",
          team_exists: true,
          ready: false,
          blocker_count: 1,
          warning_count: 1,
          info_count: 0,
          findings: [
            {
              severity: "blocker",
              code: "team_not_runnable",
              message: "The Team cannot schedule more work.",
              remediation: "Create a new Team for additional work.",
            },
          ],
        },
      },
    });
    const markup = render(details, buildSummary({ ready: 1 }, 1), "idle");

    expect(markup).toContain("team_not_runnable");
    expect(markup).toContain("Create a new Team for additional work.");
  });

  it("reports running progress without any next-step nudge to act", () => {
    const markup = render(
      buildDetails(),
      buildSummary({ running: 3, ready: 1, done: 2 }, 6),
      "active",
    );

    expect(markup).toContain("panels.teamsPanels.details.verdict.running");
    expect(markup).toContain("nextStepWait");
    expect(markup).toContain("panels.teamsPanels.details.verdict.taskBreakdown");
  });

  it("treats a done team with failed tasks as failed rather than done", () => {
    const markup = render(
      buildDetails(),
      buildSummary({ done: 1, failed: 1 }, 2),
      "done",
    );

    expect(markup).toContain("panels.teamsPanels.details.verdict.failed");
    expect(markup).not.toContain("panels.teamsPanels.details.verdict.done");
  });
});
