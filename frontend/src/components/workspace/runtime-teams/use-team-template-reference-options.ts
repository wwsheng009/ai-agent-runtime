import { useCallback, useEffect, useRef, useState } from "react";

import {
  getRuntimeAgentDefinition,
  listRuntimeAgentDefinitionNames,
  listRuntimeTeamMemberBindings,
  listRuntimeTeamRolePresets,
} from "@/api/runtime/teams";
import type { RuntimeRolePreset, RuntimeRoleSpec } from "@/types/runtime";

import type { TeamTemplateMemberBindingOption } from "./team-template-editor-member-section";
import { roleSpecFromAgentDefinition } from "./team-role-spec-agentdef";
import { getTeamTemplateErrorMessage } from "./team-templates-panel-utils";

/**
 * Reference catalogs for Template editing: static role presets, file Agent
 * Definition names that can be imported as RoleSpecs, and workspace member
 * bindings. There is no Team Profile registry to load.
 */
export function useTeamTemplateReferenceOptions(
  translate: (key: string) => string,
) {
  const [rolePresets, setRolePresets] = useState<
    RuntimeRolePreset[] | undefined
  >();
  const [agentDefinitionNames, setAgentDefinitionNames] = useState<
    string[] | undefined
  >();
  const [memberBindings, setMemberBindings] = useState<
    TeamTemplateMemberBindingOption[] | undefined
  >();
  const [referenceError, setReferenceError] = useState<string | null>(null);
  const requestControllerRef = useRef<AbortController | null>(null);

  const loadReferences = useCallback(async () => {
    requestControllerRef.current?.abort();
    const controller = new AbortController();
    requestControllerRef.current = controller;
    try {
      const [presetsResponse, agentDefinitionsResponse, bindingsResponse] =
        await Promise.all([
          listRuntimeTeamRolePresets({ signal: controller.signal }),
          listRuntimeAgentDefinitionNames({ signal: controller.signal }),
          listRuntimeTeamMemberBindings({
            signal: controller.signal,
            limit: 100,
          }),
        ]);
      if (controller.signal.aborted || requestControllerRef.current !== controller) {
        return;
      }
      setRolePresets(presetsResponse.presets ?? []);
      setAgentDefinitionNames(agentDefinitionsResponse.names ?? []);
      setMemberBindings(bindingsResponse.bindings ?? []);
      setReferenceError(null);
    } catch (referenceLoadError) {
      if (
        !controller.signal.aborted &&
        requestControllerRef.current === controller
      ) {
        setReferenceError(
          getTeamTemplateErrorMessage(
            referenceLoadError,
            translate("panels.teamsPanels.templates.referenceCatalogFailed"),
          ),
        );
      }
    }
  }, [translate]);

  const loadAgentDefinition = useCallback(
    async (name: string): Promise<RuntimeRoleSpec | null> => {
      const response = await getRuntimeAgentDefinition(name);
      if (!response?.definition) {
        return null;
      }
      return roleSpecFromAgentDefinition(response.definition);
    },
    [],
  );

  useEffect(() => {
    queueMicrotask(() => {
      void loadReferences();
    });
    return () => {
      requestControllerRef.current?.abort();
      requestControllerRef.current = null;
    };
  }, [loadReferences]);

  return {
    loadReferences,
    agentDefinitionNames,
    loadAgentDefinition,
    referenceError,
    memberBindings,
    rolePresets,
  };
}
