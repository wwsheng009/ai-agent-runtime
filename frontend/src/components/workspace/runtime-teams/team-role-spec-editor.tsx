import { useState } from "react";

import type { RuntimeRolePreset, RuntimeRoleSpec } from "@/types/runtime";

import {
  cloneRoleSpec,
  type TeamTemplateValidationFinding,
} from "./team-template-editor-state";
import {
  CheckboxInput,
  Field,
  Select,
  TeamTemplateSection,
  TextAreaField,
  TextField,
  type SelectOption,
  type TeamTemplateTranslate,
} from "./team-template-editor-field-primitives";
import { getFindingMessage } from "./team-template-editor-field-utils";
import { TeamRoleSpecImporters } from "./team-role-spec-importers";

const permissionModeOptions: SelectOption[] = [
  { value: "", label: "Inherit" },
  { value: "default", label: "default" },
  { value: "accept_edits", label: "accept_edits" },
  { value: "plan", label: "plan" },
  { value: "bypass_permissions", label: "bypass_permissions" },
  { value: "dont_ask", label: "dont_ask" },
];

const sandboxOptions: SelectOption[] = [
  { value: "", label: "Inherit" },
  { value: "off", label: "off" },
  { value: "workspace", label: "workspace" },
  { value: "read-only", label: "read-only" },
  { value: "strict", label: "strict" },
];

const completionRequirementOptions: SelectOption[] = [
  { value: "", label: "Inherit" },
  { value: "none", label: "none" },
  { value: "complete_task", label: "complete_task" },
];

function withCurrentOption(
  options: SelectOption[],
  current: string,
): SelectOption[] {
  if (!current || options.some((option) => option.value === current)) {
    return options;
  }
  return [...options, { value: current, label: current }];
}

export function TeamRoleSpecEditor({
  agentDefinitionNames,
  disabled,
  findings,
  idPrefix,
  pathPrefix,
  presets,
  role,
  translate,
  onChange,
  onLoadAgentDefinition,
}: {
  agentDefinitionNames?: readonly string[];
  disabled: boolean;
  findings: readonly TeamTemplateValidationFinding[];
  idPrefix: string;
  pathPrefix: string;
  presets?: readonly RuntimeRolePreset[];
  role: RuntimeRoleSpec;
  translate: TeamTemplateTranslate;
  onChange: (role: RuntimeRoleSpec) => void;
  onLoadAgentDefinition?: (
    name: string,
  ) => Promise<RuntimeRoleSpec | null>;
}) {
  const [loadingAgentDefinition, setLoadingAgentDefinition] = useState(false);
  const [agentDefinitionError, setAgentDefinitionError] = useState<
    string | null
  >(null);
  const preference = role.model_preference ?? {};
  const updatePreference = (
    key: "provider" | "model" | "reasoning_effort",
    value: string,
  ) => {
    const next: NonNullable<RuntimeRoleSpec["model_preference"]> = {
      ...preference,
    };
    const trimmed = value.trim();
    if (trimmed) {
      next[key] = trimmed;
    } else {
      delete next[key];
    }
    onChange({
      ...role,
      model_preference:
        Object.keys(next).length > 0 ? next : undefined,
    });
  };

  async function applyAgentDefinition(name: string) {
    if (!name || !onLoadAgentDefinition || disabled) return;
    setLoadingAgentDefinition(true);
    setAgentDefinitionError(null);
    try {
      const loaded = await onLoadAgentDefinition(name);
      if (loaded) {
        onChange(cloneRoleSpec(loaded));
      }
    } catch (cause) {
      setAgentDefinitionError(
        cause instanceof Error && cause.message.trim()
          ? cause.message
          : translate(
              "panels.teamsPanels.templates.roles.agentDefinitionLoadFailed",
              "Could not load the Agent Definition.",
            ),
      );
    } finally {
      setLoadingAgentDefinition(false);
    }
  }

  return (
    <div className="space-y-3">
      <TeamRoleSpecImporters
        agentDefinitionError={agentDefinitionError}
        agentDefinitionNames={
          onLoadAgentDefinition ? agentDefinitionNames : undefined
        }
        disabled={disabled}
        idPrefix={idPrefix}
        loadingAgentDefinition={loadingAgentDefinition}
        presets={presets}
        translate={translate}
        onApplyAgentDefinition={(name) => {
          void applyAgentDefinition(name);
        }}
        onApplyPreset={(key) => {
          const preset = presets?.find((entry) => entry.key === key);
          if (preset) {
            onChange(cloneRoleSpec(preset.role));
          }
        }}
      />

      <div className="grid gap-3 md:grid-cols-2">
        <TextField
          disabled={disabled}
          error={getFindingMessage(findings, `${pathPrefix}.name`)}
          id={`${idPrefix}-name`}
          label={translate(
            "panels.teamsPanels.templates.roles.name",
            "Role name",
          )}
          onChange={(value) => onChange({ ...role, name: String(value) })}
          required
          value={role.name}
        />
        <TextField
          disabled={disabled}
          error={getFindingMessage(findings, `${pathPrefix}.description`)}
          id={`${idPrefix}-description`}
          label={translate(
            "panels.teamsPanels.templates.roles.description",
            "Role summary",
          )}
          onChange={(value) =>
            onChange({ ...role, description: String(value) })
          }
          value={role.description ?? ""}
        />
      </div>

      <TextAreaField
        description={translate(
          "panels.teamsPanels.templates.roles.rolePromptHint",
          "Instructions embedded into this member's projected role snapshot.",
        )}
        disabled={disabled}
        error={getFindingMessage(findings, `${pathPrefix}.role_prompt`)}
        id={`${idPrefix}-prompt`}
        label={translate(
          "panels.teamsPanels.templates.roles.rolePrompt",
          "Role prompt",
        )}
        onChange={(value) => onChange({ ...role, role_prompt: value })}
        rows={4}
        value={role.role_prompt ?? ""}
      />

      <div className="grid gap-3 md:grid-cols-3">
        <TextField
          disabled={disabled}
          error={getFindingMessage(
            findings,
            `${pathPrefix}.model_preference.provider`,
          )}
          id={`${idPrefix}-model-provider`}
          label={translate(
            "panels.teamsPanels.templates.roles.provider",
            "Provider preference",
          )}
          onChange={(value) => updatePreference("provider", String(value))}
          value={preference.provider ?? ""}
        />
        <TextField
          disabled={disabled}
          error={getFindingMessage(
            findings,
            `${pathPrefix}.model_preference.model`,
          )}
          id={`${idPrefix}-model`}
          label={translate(
            "panels.teamsPanels.templates.roles.model",
            "Model preference",
          )}
          onChange={(value) => updatePreference("model", String(value))}
          value={preference.model ?? ""}
        />
        <TextField
          disabled={disabled}
          error={getFindingMessage(
            findings,
            `${pathPrefix}.model_preference.reasoning_effort`,
          )}
          id={`${idPrefix}-reasoning-effort`}
          label={translate(
            "panels.teamsPanels.templates.roles.reasoningEffort",
            "Reasoning effort",
          )}
          onChange={(value) =>
            updatePreference("reasoning_effort", String(value))
          }
          value={preference.reasoning_effort ?? ""}
        />
      </div>

      <div className="grid gap-3 md:grid-cols-3">
        <Field
          error={getFindingMessage(findings, `${pathPrefix}.permission_mode`)}
          id={`${idPrefix}-permission-mode`}
          label={translate(
            "panels.teamsPanels.templates.roles.permissionMode",
            "Permission mode",
          )}
        >
          <Select
            ariaLabel={translate(
              "panels.teamsPanels.templates.roles.permissionMode",
              "Permission mode",
            )}
            className="w-full"
            disabled={disabled}
            id={`${idPrefix}-permission-mode`}
            options={withCurrentOption(
              permissionModeOptions,
              role.permission_mode ?? "",
            )}
            value={role.permission_mode ?? ""}
            onChange={(value) =>
              onChange({
                ...role,
                permission_mode: value || undefined,
              })
            }
          />
        </Field>
        <Field
          error={getFindingMessage(findings, `${pathPrefix}.sandbox`)}
          id={`${idPrefix}-sandbox`}
          label={translate(
            "panels.teamsPanels.templates.roles.sandbox",
            "Sandbox",
          )}
        >
          <Select
            ariaLabel={translate(
              "panels.teamsPanels.templates.roles.sandbox",
              "Sandbox",
            )}
            className="w-full"
            disabled={disabled}
            id={`${idPrefix}-sandbox`}
            options={withCurrentOption(sandboxOptions, role.sandbox ?? "")}
            value={role.sandbox ?? ""}
            onChange={(value) =>
              onChange({ ...role, sandbox: value || undefined })
            }
          />
        </Field>
        <Field
          error={getFindingMessage(
            findings,
            `${pathPrefix}.completion_requirement`,
          )}
          id={`${idPrefix}-completion-requirement`}
          label={translate(
            "panels.teamsPanels.templates.roles.completionRequirement",
            "Completion requirement",
          )}
        >
          <Select
            ariaLabel={translate(
              "panels.teamsPanels.templates.roles.completionRequirement",
              "Completion requirement",
            )}
            className="w-full"
            disabled={disabled}
            id={`${idPrefix}-completion-requirement`}
            options={withCurrentOption(
              completionRequirementOptions,
              role.completion_requirement ?? "",
            )}
            value={role.completion_requirement ?? ""}
            onChange={(value) =>
              onChange({
                ...role,
                completion_requirement: value || undefined,
              })
            }
          />
        </Field>
      </div>

      <div className="grid gap-3 md:grid-cols-2">
        <TextField
          disabled={disabled}
          error={getFindingMessage(findings, `${pathPrefix}.max_turns`)}
          id={`${idPrefix}-max-turns`}
          label={translate(
            "panels.teamsPanels.templates.roles.maxTurns",
            "Max turns",
          )}
          min={0}
          max={10000}
          onChange={(value) =>
            onChange({
              ...role,
              max_turns:
                typeof value === "number" && Number.isFinite(value)
                  ? value
                  : undefined,
            })
          }
          step={1}
          type="number"
          value={role.max_turns ?? 0}
        />
        <label className="flex items-start gap-2 self-end rounded-control border border-border bg-surface-softer px-3 py-2.5 text-sm text-foreground">
          <CheckboxInput
            checked={Boolean(role.read_only)}
            className="mt-0.5"
            disabled={disabled}
            id={`${idPrefix}-read-only`}
            onChange={(event) =>
              onChange({
                ...role,
                read_only: event.currentTarget.checked || undefined,
              })
            }
          />
          <span>
            {translate(
              "panels.teamsPanels.templates.roles.readOnly",
              "Read-only role",
            )}
          </span>
        </label>
      </div>
    </div>
  );
}

export function TeamRoleSpecSection({
  description,
  title,
  ...props
}: {
  agentDefinitionNames?: readonly string[];
  description: string;
  disabled: boolean;
  findings: readonly TeamTemplateValidationFinding[];
  idPrefix: string;
  id: string;
  pathPrefix: string;
  presets?: readonly RuntimeRolePreset[];
  role: RuntimeRoleSpec;
  title: string;
  translate: TeamTemplateTranslate;
  onChange: (role: RuntimeRoleSpec) => void;
  onLoadAgentDefinition?: (
    name: string,
  ) => Promise<RuntimeRoleSpec | null>;
}) {
  return (
    <TeamTemplateSection description={description} id={props.id} title={title}>
      <TeamRoleSpecEditor {...props} />
    </TeamTemplateSection>
  );
}
