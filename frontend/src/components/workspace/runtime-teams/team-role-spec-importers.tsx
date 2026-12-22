import type { RuntimeRolePreset } from "@/types/runtime";
import {
  Field,
  Select,
  type SelectOption,
  type TeamTemplateTranslate,
} from "./team-template-editor-field-primitives";

export function TeamRoleSpecImporters({
  agentDefinitionError,
  agentDefinitionNames,
  disabled,
  idPrefix,
  loadingAgentDefinition,
  presets,
  translate,
  onApplyAgentDefinition,
  onApplyPreset,
}: {
  agentDefinitionError: string | null;
  agentDefinitionNames?: readonly string[];
  disabled: boolean;
  idPrefix: string;
  loadingAgentDefinition: boolean;
  presets?: readonly RuntimeRolePreset[];
  translate: TeamTemplateTranslate;
  onApplyAgentDefinition: (name: string) => void;
  onApplyPreset: (key: string) => void;
}) {
  const presetOptions: SelectOption[] = [
    {
      value: "",
      label: translate(
        "panels.teamsPanels.templates.roles.applyPreset",
        "Apply role preset…",
      ),
    },
    ...(presets ?? []).map((preset) => ({
      value: preset.key,
      label: preset.name ? `${preset.name} · ${preset.key}` : preset.key,
    })),
  ];
  const agentDefinitionOptions: SelectOption[] = [
    {
      value: "",
      label: translate(
        "panels.teamsPanels.templates.roles.applyAgentDefinition",
        "Import Agent Definition…",
      ),
    },
    ...(agentDefinitionNames ?? []).map((name) => ({
      value: name,
      label: name,
    })),
  ];

  return (
    <>
      {presets && presets.length > 0 ? (
        <Field
          description={translate(
            "panels.teamsPanels.templates.roles.presetHint",
            "Copies the preset RoleSpec into this Template member; the preset is not referenced at runtime.",
          )}
          id={`${idPrefix}-apply-preset`}
          label={translate(
            "panels.teamsPanels.templates.roles.preset",
            "Role preset",
          )}
        >
          <Select
            ariaLabel={translate(
              "panels.teamsPanels.templates.roles.preset",
              "Role preset",
            )}
            className="w-full"
            disabled={disabled}
            id={`${idPrefix}-apply-preset`}
            options={presetOptions}
            value=""
            onChange={onApplyPreset}
          />
        </Field>
      ) : null}

      {agentDefinitionNames ? (
        <Field
          description={translate(
            "panels.teamsPanels.templates.roles.agentDefinitionHint",
            "Imports a file Agent Definition as a copy; subagent_spawn.agent_ref remains the only live file reference.",
          )}
          error={agentDefinitionError ?? undefined}
          id={`${idPrefix}-apply-agent-definition`}
          label={translate(
            "panels.teamsPanels.templates.roles.agentDefinition",
            "Agent Definition",
          )}
        >
          <Select
            ariaLabel={translate(
              "panels.teamsPanels.templates.roles.agentDefinition",
              "Agent Definition",
            )}
            className="w-full"
            disabled={disabled || loadingAgentDefinition}
            id={`${idPrefix}-apply-agent-definition`}
            options={agentDefinitionOptions}
            value=""
            onChange={onApplyAgentDefinition}
          />
        </Field>
      ) : null}
    </>
  );
}
