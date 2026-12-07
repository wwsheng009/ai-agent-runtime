import { useCallback, useEffect, useState } from "react";

import {
  listRuntimeTeamMemberBindings,
  listRuntimeTeamProfiles,
  listRuntimeTeamWorkflows,
} from "@/api/runtime/teams";

import type { TeamBlueprintReferenceOption } from "./team-blueprint-editor-state";
import {
  buildTeamBlueprintProfileOptions,
  buildTeamBlueprintWorkflowOptions,
  getTeamBlueprintErrorMessage,
} from "./team-blueprints-panel-utils";

/**
 * 引用目录（角色 / 协作流程）加载与刷新。
 * 从 TeamBlueprintsPanel 抽出，供「引用下拉 + 新建」在创建成功后局部刷新，
 * 也避免面板本体积压过多行数。
 */
export function useTeamBlueprintReferenceOptions(
  translate: (key: string) => string,
) {
  const [profileOptions, setProfileOptions] = useState<
    TeamBlueprintReferenceOption[] | undefined
  >();
  const [workflowOptions, setWorkflowOptions] = useState<
    TeamBlueprintReferenceOption[] | undefined
  >();
  const [memberBindings, setMemberBindings] = useState<
    {
      id: string;
      profile_key: string;
      user_id: string;
      display_name?: string;
      capacity: number;
      enabled: boolean;
    }[] | undefined
  >();
  const [referenceError, setReferenceError] = useState<string | null>(null);

  const loadReferences = useCallback(
    async (signal?: AbortSignal) => {
      try {
        const [profilesResponse, workflowsResponse, bindingsResponse] = await Promise.all([
          listRuntimeTeamProfiles({ signal }),
          listRuntimeTeamWorkflows({ signal }),
          listRuntimeTeamMemberBindings({ signal, limit: 100 }),
        ]);
        if (signal?.aborted) return;
        setProfileOptions(
          buildTeamBlueprintProfileOptions(
            profilesResponse.profiles ?? [],
            (profilesResponse.built_in_profiles ?? []).map((profile) => ({
              version: profile.version,
              config: {
                profile_key: profile.config.profile_key,
                name: profile.config.name,
              },
            })),
          ),
        );
        setWorkflowOptions(
          buildTeamBlueprintWorkflowOptions(workflowsResponse.workflows ?? []),
        );
        setMemberBindings(bindingsResponse.bindings ?? []);
        setReferenceError(null);
      } catch (referenceLoadError) {
        if (!signal?.aborted) {
          setReferenceError(
            getTeamBlueprintErrorMessage(
              referenceLoadError,
              translate("panels.teamsPanels.blueprints.referenceCatalogFailed"),
            ),
          );
        }
      }
    },
    [translate],
  );

  useEffect(() => {
    const controller = new AbortController();
    void loadReferences(controller.signal);
    return () => controller.abort();
  }, [loadReferences]);

  return {
    loadReferences,
    profileOptions,
    referenceError,
    memberBindings,
    workflowOptions,
  };
}
