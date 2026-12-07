import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { listRuntimeTeamDirectory } from "@/lib/runtime-api";
import type {
  ComposerReferenceGroup,
  ComposerReferenceItem,
} from "@/lib/composer-menu";
import type { RuntimeAvailableTeam } from "@/types/runtime";

type TeamDirectoryState = {
  status: "idle" | "loading" | "ready" | "error";
  teams: RuntimeAvailableTeam[];
};

const EMPTY_STATE: TeamDirectoryState = { status: "idle", teams: [] };

export function useComposerTeamDirectory(enabled: boolean) {
  const { t } = useTranslation("workspace");
  const [state, setState] = useState<TeamDirectoryState>(EMPTY_STATE);

  useEffect(() => {
    if (!enabled) {
      return;
    }
    const controller = new AbortController();
    let current = true;
    setState({ status: "loading", teams: [] });
    void listRuntimeTeamDirectory({ limit: 100, signal: controller.signal })
      .then((response) => {
        if (current) {
          setState({ status: "ready", teams: response.teams ?? [] });
        }
      })
      .catch(() => {
        if (!current || controller.signal.aborted) {
          return;
        }
        setState((previous) => ({ status: "error", teams: previous.teams }));
      });
    return () => {
      current = false;
      controller.abort();
    };
  }, [enabled]);

  const group = useMemo<ComposerReferenceGroup>(() => {
    const items: ComposerReferenceItem[] = state.teams.map((team) => ({
      id: team.definition_id,
      label: team.name,
      insertText: team.blueprint_key,
      description: team.capability,
      keywords: [
        team.blueprint_key,
        team.goal_template ?? "",
        ...(team.members ?? []).flatMap((member) => [
          member.member_key,
          member.display_name ?? "",
        ]),
      ]
        .filter(Boolean)
        .join(" "),
      team,
    }));
    const effectiveStatus = enabled
      ? state.status === "idle"
        ? "loading"
        : state.status
      : state.teams.length > 0
        ? "ready"
        : undefined;
    const statusText =
      effectiveStatus === "loading"
        ? t("composer.references.teamsLoading")
        : effectiveStatus === "error"
          ? t("composer.references.teamsError")
          : undefined;
    return {
      id: "team-directory",
      label: t("composer.references.teams"),
      items,
      ...(effectiveStatus ? { status: effectiveStatus } : {}),
      statusText,
      emptyText:
        enabled && effectiveStatus === "ready" && items.length === 0
          ? t("composer.references.teamsEmpty")
          : undefined,
    };
  }, [enabled, state, t]);

  return { group, teams: state.teams, status: state.status };
}
