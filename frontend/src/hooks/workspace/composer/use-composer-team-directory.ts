import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { listRuntimeTeamDirectory } from "@/lib/runtime-api";
import type {
  ComposerReferenceGroup,
  ComposerReferenceItem,
} from "@/lib/composer-menu";
import type { RuntimeAvailableTeam } from "@/types/runtime";

type TeamDirectoryState = {
  status: "idle" | "ready" | "error";
  teams: RuntimeAvailableTeam[];
};

const EMPTY_STATE: TeamDirectoryState = { status: "idle", teams: [] };

export function useComposerTeamDirectory(enabled: boolean) {
  const { t } = useTranslation("workspace");
  const [state, setState] = useState<TeamDirectoryState>(EMPTY_STATE);
  const [wasEnabled, setWasEnabled] = useState(enabled);
  if (enabled !== wasEnabled) {
    setWasEnabled(enabled);
    if (enabled) {
      setState(EMPTY_STATE);
    }
  }

  useEffect(() => {
    if (!enabled) {
      return;
    }
    const controller = new AbortController();
    let current = true;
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

  const status = state.status === "idle" ? "loading" : state.status;
  const group = useMemo<ComposerReferenceGroup>(() => {
    const items: ComposerReferenceItem[] = state.teams.map((team) => ({
      id: team.template_id,
      label: team.name,
      insertText: team.template_key,
      description: team.capability,
      keywords: [
        team.template_key,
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
      ? status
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
  }, [enabled, state.teams, status, t]);

  return { group, teams: state.teams, status: enabled ? status : state.status };
}
