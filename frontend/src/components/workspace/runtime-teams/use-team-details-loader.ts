// 由 components/workspace/runtime-teams.tsx 机械拆分而来（P0-2），仅搬迁不改语义。

import { type Dispatch, type SetStateAction, useEffect, useRef } from "react";

import {
  getRuntimeTeam,
  getRuntimeTeamFinalSummary,
  getRuntimeTeamPreflight,
  getRuntimeTeamTaskGraph,
  listRuntimeTeamEvents,
  listRuntimeTeamMailbox,
  listRuntimeTeamPathClaims,
  listRuntimeTeamSummaries,
  listRuntimeTeamTasks,
  listRuntimeTeamTeammates,
} from "@/lib/runtime-api";

import {
  createEmptyDetails,
  describeTeamDetailsError,
  hasStaleTeamDetailsSegments,
  mergeTeamFinalSummary,
  mergeTeamEvents,
  recordTeamDetailsSegment,
  sortMailbox,
  sortPathClaims,
  sortTasks,
  sortTeammates,
  type ClaimCheckState,
  type TeamDetailsState,
} from "@/components/workspace/runtime-teams/shared";

type UseTeamDetailsLoaderOptions = {
  selectedTeamId: string;
  setClaimCheckError: Dispatch<SetStateAction<string | null>>;
  setClaimCheckState: Dispatch<SetStateAction<ClaimCheckState>>;
  setDetails: Dispatch<SetStateAction<TeamDetailsState>>;
  setDetailsError: Dispatch<SetStateAction<string | null>>;
  setIsDetailsLoading: Dispatch<SetStateAction<boolean>>;
  setMailboxBodyDraft: Dispatch<SetStateAction<string>>;
  setMailboxError: Dispatch<SetStateAction<string | null>>;
  setMailboxFromDraft: Dispatch<SetStateAction<string>>;
  setMailboxKindDraft: Dispatch<SetStateAction<string>>;
  setMailboxTaskDraft: Dispatch<SetStateAction<string>>;
  setMailboxToDraft: Dispatch<SetStateAction<string>>;
  setReadPathDraft: Dispatch<SetStateAction<string>>;
  setWritePathDraft: Dispatch<SetStateAction<string>>;
};

export function useTeamDetailsLoader({
  selectedTeamId,
  setClaimCheckError,
  setClaimCheckState,
  setDetails,
  setDetailsError,
  setIsDetailsLoading,
  setMailboxBodyDraft,
  setMailboxError,
  setMailboxFromDraft,
  setMailboxKindDraft,
  setMailboxTaskDraft,
  setMailboxToDraft,
  setReadPathDraft,
  setWritePathDraft,
}: UseTeamDetailsLoaderOptions) {
  const previousTeamId = useRef("");
  const eventCursor = useRef(0);

  useEffect(() => {
    if (!selectedTeamId) {
      previousTeamId.current = "";
      eventCursor.current = 0;
      setDetails(createEmptyDetails());
      setDetailsError(null);
      setMailboxError(null);
      setClaimCheckError(null);
      setClaimCheckState(null);
      setMailboxBodyDraft("");
      setMailboxFromDraft("lead");
      setMailboxToDraft("*");
      setMailboxKindDraft("info");
      setMailboxTaskDraft("");
      return;
    }

    const isNewTeam = previousTeamId.current !== selectedTeamId;
    previousTeamId.current = selectedTeamId;
    if (isNewTeam) {
      // Never display one Team's last-known-good data under another Team ID.
      setDetails(createEmptyDetails());
      eventCursor.current = 0;
    }

    setMailboxError(null);
    setClaimCheckError(null);
    setClaimCheckState(null);
    setMailboxBodyDraft("");
    setMailboxFromDraft("lead");
    setMailboxToDraft("*");
    setMailboxKindDraft("info");
    setMailboxTaskDraft("");
    setReadPathDraft("");
    setWritePathDraft("");

    let cancelled = false;
    const controller = new AbortController();
    setIsDetailsLoading(true);
    setDetailsError(null);
    void (async () => {
      try {
        const [
          teamResult,
          summaryResult,
          finalSummaryResult,
          teammatesResult,
          tasksResult,
          graphResult,
          eventsResult,
          mailboxResult,
          pathClaimsResult,
          preflightResult,
        ] = await Promise.allSettled([
          getRuntimeTeam(selectedTeamId, {
            signal: controller.signal,
          }),
          listRuntimeTeamSummaries({
            teamIds: [selectedTeamId],
            limit: 1,
            light: true,
            signal: controller.signal,
          }),
          getRuntimeTeamFinalSummary(selectedTeamId, {
            signal: controller.signal,
          }),
          listRuntimeTeamTeammates(selectedTeamId, {
            limit: 8,
            signal: controller.signal,
          }),
          listRuntimeTeamTasks(selectedTeamId, {
            includeDependencies: true,
            includeDependents: true,
            limit: 12,
            signal: controller.signal,
          }),
          getRuntimeTeamTaskGraph(selectedTeamId, {
            limit: 40,
            signal: controller.signal,
          }),
          listRuntimeTeamEvents(selectedTeamId, {
            after: eventCursor.current,
            limit: 12,
            signal: controller.signal,
          }),
          listRuntimeTeamMailbox(selectedTeamId, {
            includeBroadcast: true,
            limit: 10,
            signal: controller.signal,
          }),
          listRuntimeTeamPathClaims(selectedTeamId, {
            activeOnly: true,
            limit: 10,
            signal: controller.signal,
          }),
          getRuntimeTeamPreflight(selectedTeamId, {
            signal: controller.signal,
          }),
        ] as const);

        if (cancelled || controller.signal.aborted) {
          return;
        }

        const partialFailures: string[] = [];
        if (teamResult.status === "rejected")
          partialFailures.push("Team status");
        if (summaryResult.status === "rejected")
          partialFailures.push("summary");
        if (finalSummaryResult.status === "rejected")
          partialFailures.push("final summary");
        if (teammatesResult.status === "rejected")
          partialFailures.push("teammates");
        if (tasksResult.status === "rejected") partialFailures.push("tasks");
        if (graphResult.status === "rejected")
          partialFailures.push("task graph");
        if (eventsResult.status === "rejected") partialFailures.push("events");
        if (mailboxResult.status === "rejected")
          partialFailures.push("mailbox");
        if (pathClaimsResult.status === "rejected")
          partialFailures.push("path claims");
        if (preflightResult.status === "rejected")
          partialFailures.push("preflight");
        const observedAt = new Date().toISOString();

        setDetails((current) => {
          let segments = current.segments;
          const record = (
            key: Parameters<typeof recordTeamDetailsSegment>[1],
            result: PromiseSettledResult<unknown>,
            label: string,
            cursor?: number | null,
          ) => {
            segments = recordTeamDetailsSegment(
              segments,
              key,
              result.status === "fulfilled"
                ? { ok: true, cursor }
                : {
                    ok: false,
                    error: describeTeamDetailsError(
                      result.reason,
                      `failed to load ${label}`,
                    ),
                  },
              observedAt,
            );
          };

          record("team", teamResult, "Team status");
          record("summary", summaryResult, "summary");
          record("finalSummary", finalSummaryResult, "final summary");
          record("teammates", teammatesResult, "teammates");
          record("tasks", tasksResult, "tasks");
          record("graph", graphResult, "task graph");
          record("mailbox", mailboxResult, "mailbox");
          record("pathClaims", pathClaimsResult, "path claims");
          record("preflight", preflightResult, "preflight");

          const summaryResponse =
            finalSummaryResult.status === "fulfilled"
              ? finalSummaryResult.value
              : undefined;
          const summary = mergeTeamFinalSummary(current, summaryResponse);
          let pageCursor = current.eventCursor;
          if (eventsResult.status === "fulfilled") {
            pageCursor =
              eventsResult.value.next_cursor ??
              eventsResult.value.events.reduce(
                (cursor, event) => Math.max(cursor, event.seq),
                pageCursor,
              );
          }
          record("events", eventsResult, "events", pageCursor);

          const nextDetails = {
            ...current,
            isStale: hasStaleTeamDetailsSegments(segments),
            segments,
          };
          if (teamResult.status === "fulfilled") {
            const teamStatus = teamResult.value.team.status?.trim();
            if (teamStatus) {
              nextDetails.liveTeamStatus = teamStatus;
            }
          }
          if (summaryResult.status === "fulfilled") {
            nextDetails.liveSummary = summaryResult.value.teams.find(
              (summary) => summary.team_id === selectedTeamId,
            );
          }
          nextDetails.finalSummary = summary.finalSummary;
          nextDetails.summaryState = summary.summaryState;
          if (teammatesResult.status === "fulfilled") {
            nextDetails.teammates = sortTeammates(
              teammatesResult.value.teammates,
            );
          }
          if (tasksResult.status === "fulfilled") {
            nextDetails.tasks = sortTasks(tasksResult.value.tasks);
          }
          if (graphResult.status === "fulfilled") {
            nextDetails.graph = graphResult.value;
          }
          if (eventsResult.status === "fulfilled") {
            const response = eventsResult.value;
            nextDetails.events = mergeTeamEvents(
              current.events,
              response.events,
            );
            eventCursor.current = Math.max(eventCursor.current, pageCursor);
            nextDetails.eventCursor = Math.max(current.eventCursor, pageCursor);
            nextDetails.latestEventSeq = Math.max(
              current.latestEventSeq,
              response.latest_seq ?? pageCursor,
            );
          }
          if (mailboxResult.status === "fulfilled") {
            nextDetails.mailbox = sortMailbox(mailboxResult.value.messages);
          }
          if (pathClaimsResult.status === "fulfilled") {
            nextDetails.pathClaims = sortPathClaims(
              pathClaimsResult.value.claims,
            );
          }
          if (preflightResult.status === "fulfilled") {
            nextDetails.preflight = preflightResult.value;
          }
          return nextDetails;
        });
        setDetailsError(
          partialFailures.length > 0
            ? `partially loaded team details: ${partialFailures.join(", ")}`
            : null,
        );
      } catch (fetchError) {
        if (cancelled) {
          return;
        }
        const message = describeTeamDetailsError(
          fetchError,
          "failed to load runtime team details",
        );
        setDetails((current) => {
          let segments = current.segments;
          const segmentKeys = [
            "team",
            "summary",
            "finalSummary",
            "teammates",
            "tasks",
            "graph",
            "events",
            "mailbox",
            "pathClaims",
            "preflight",
          ] as const;
          for (const key of segmentKeys) {
            segments = recordTeamDetailsSegment(segments, key, {
              ok: false,
              error: message,
            });
          }
          return {
            ...current,
            isStale: hasStaleTeamDetailsSegments(segments),
            segments,
          };
        });
        setDetailsError(message);
      } finally {
        if (!cancelled) {
          setIsDetailsLoading(false);
        }
      }
    })();

    return () => {
      cancelled = true;
      controller.abort();
    };
    // P0-2 机械搬迁：父组件透传的 setState 引用稳定，依赖数组与原实现保持一致。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selectedTeamId]);
}
