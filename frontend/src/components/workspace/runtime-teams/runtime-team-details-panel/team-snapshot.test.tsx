import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string, values?: Record<string, unknown>) =>
      values ? `${key} ${Object.values(values).join(" ")}` : key,
  }),
}));

import { createEmptyDetails } from "@/components/workspace/runtime-teams/shared";

import { RuntimeTeamSnapshot } from "./team-snapshot";

describe("RuntimeTeamSnapshot", () => {
  it("displays each failed detail segment with its own error", () => {
    const details = createEmptyDetails();
    details.segments.tasks.error = "task endpoint unavailable";
    details.segments.tasks.isStale = true;
    details.segments.mailbox.error = "mailbox permission denied";
    details.segments.mailbox.isStale = true;
    details.isStale = true;

    const markup = renderToStaticMarkup(
      <RuntimeTeamSnapshot
        details={details}
        detailsError="failed to refresh tasks, mailbox"
        graphEdgeCount={0}
        graphMissingCount={0}
        isDetailsLoading={false}
        selectedSummary={undefined}
        selectedTeam={{ id: "team-1" }}
      />,
    );

    expect(markup).toContain(
      "panels.teamsPanels.details.snapshot.segmentErrors.labels.tasks",
    );
    expect(markup).toContain("task endpoint unavailable");
    expect(markup).toContain(
      "panels.teamsPanels.details.snapshot.segmentErrors.labels.mailbox",
    );
    expect(markup).toContain("mailbox permission denied");
    expect(markup).not.toContain("failed to refresh tasks, mailbox");
  });
});
