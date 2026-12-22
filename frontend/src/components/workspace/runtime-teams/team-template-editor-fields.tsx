import type { ReactNode } from "react";

import type { RuntimeRolePreset, RuntimeRoleSpec } from "@/types/runtime";

import {
  TeamTemplateMemberSection,
  type TeamTemplateMemberBindingOption,
} from "./team-template-editor-member-section";
import { TeamDisclosure } from "./team-disclosure";
import type {
  TeamTemplateConfig,
  TeamTemplateConfigJsonField,
  TeamTemplateValidationFinding,
} from "./team-template-editor-state";
import {
  JsonField,
  TeamTemplateSection,
  TextAreaField,
  TextField,
  type TeamTemplateTranslate,
} from "./team-template-editor-field-primitives";
import { getFindingMessage } from "./team-template-editor-field-utils";
import { TeamRoleSpecEditor } from "./team-role-spec-editor";
export type { TeamTemplateTranslate } from "./team-template-editor-field-primitives";

function section(
  title: string,
  description: string,
  children: ReactNode,
  id?: string,
) {
  return (
    <TeamTemplateSection
      title={title}
      description={description}
      id={id}
    >
      {children}
    </TeamTemplateSection>
  );
}

export function TeamTemplateEditorFields({
  config,
  disabled,
  findings,
  jsonDrafts,
  jsonErrors,
  rolePresets,
  agentDefinitionNames,
  memberBindings,
  onChange,
  onJsonChange,
  onCreateMemberBinding,
  onLoadAgentDefinition,
  translate,
}: {
  config: TeamTemplateConfig;
  disabled: boolean;
  findings: readonly TeamTemplateValidationFinding[];
  jsonDrafts: Record<TeamTemplateConfigJsonField, string>;
  jsonErrors: Partial<Record<TeamTemplateConfigJsonField, string>>;
  rolePresets?: readonly RuntimeRolePreset[];
  agentDefinitionNames?: readonly string[];
  memberBindings?: readonly TeamTemplateMemberBindingOption[];
  onChange: (config: TeamTemplateConfig) => void;
  onJsonChange: (field: TeamTemplateConfigJsonField, value: string) => void;
  onCreateMemberBinding?: () => void | Promise<void>;
  onLoadAgentDefinition?: (name: string) => Promise<RuntimeRoleSpec | null>;
  translate: TeamTemplateTranslate;
}) {
  const updateConfig = (patch: Partial<TeamTemplateConfig>) =>
    onChange({ ...config, ...patch });
  const updateLimits = (key: keyof TeamTemplateConfig["limits"], value: number) =>
    updateConfig({ limits: { ...config.limits, [key]: value } });
  const basics = section(
    translate("panels.teamsPanels.templates.sections.basics", "Team template identity"),
    translate(
      "panels.teamsPanels.templates.sections.basicsDescription",
      "Stable key and human-readable details for this reusable Team Template.",
    ),
    <>
      <div className="grid gap-3 md:grid-cols-3">
        <TextField
          disabled={disabled}
          error={getFindingMessage(findings, "schema_version")}
          id="team-template-schema-version"
          label={translate(
            "panels.teamsPanels.templates.fields.schemaVersion",
            "Schema version",
          )}
          min={1}
          onChange={(value) =>
            updateConfig({
              schema_version:
                typeof value === "number" ? value : Number.NaN,
            })
          }
          required
          step={1}
          type="number"
          value={config.schema_version}
        />
        <TextField
          disabled={disabled}
          error={getFindingMessage(findings, "template_key")}
          id="team-template-key"
          label={translate("panels.teamsPanels.templates.fields.templateKey", "Team template key")}
          onChange={(value) => updateConfig({ template_key: String(value) })}
          required
          value={config.template_key}
        />
        <TextField
          disabled={disabled}
          error={getFindingMessage(findings, "name")}
          id="team-template-name"
          label={translate("panels.teamsPanels.templates.fields.name", "Name")}
          onChange={(value) => updateConfig({ name: String(value) })}
          required
          value={config.name}
        />
      </div>
      <div className="mt-3">
        <TextAreaField
          disabled={disabled}
          error={getFindingMessage(findings, "description")}
          id="team-template-description"
          label={translate("panels.teamsPanels.templates.fields.description", "Description")}
          onChange={(value) => updateConfig({ description: value })}
          rows={3}
          value={config.description ?? ""}
        />
      </div>
      <div className="mt-3">
        <TextAreaField
          disabled={disabled}
          error={getFindingMessage(findings, "goal_template")}
          id="team-template-goal-template"
          label={translate("panels.teamsPanels.templates.fields.goalTemplate", "Goal template")}
          onChange={(value) => updateConfig({ goal_template: value })}
          rows={5}
          value={config.goal_template}
        />
      </div>
    </>,
    "team-template-basics",
  );

  const lead = section(
    translate("panels.teamsPanels.templates.sections.lead", "Lead role"),
    translate(
      "panels.teamsPanels.templates.sections.leadDescription",
      "Embed the RoleSpec used by the Team lead. Presets and Agent Definitions are copied, never referenced.",
    ),
    <TeamRoleSpecEditor
      agentDefinitionNames={agentDefinitionNames}
      disabled={disabled}
      findings={findings}
      idPrefix="team-template-lead-role"
      pathPrefix="lead"
      presets={rolePresets}
      role={config.lead}
      translate={translate}
      onChange={(lead) => updateConfig({ lead })}
      onLoadAgentDefinition={onLoadAgentDefinition}
    />,
    "team-template-lead",
  );

  const memberSection = (
    <TeamTemplateMemberSection
      agentDefinitionNames={agentDefinitionNames}
      rolePresets={rolePresets}
      members={config.members}
      disabled={disabled}
      findings={findings}
      memberBindings={memberBindings}
      onCreateMemberBinding={onCreateMemberBinding}
      onLoadAgentDefinition={onLoadAgentDefinition}
      onChange={(members) => updateConfig({ members })}
      translate={translate}
    />
  );

  const limits = section(
    translate("panels.teamsPanels.templates.sections.limits", "Execution limits"),
    translate(
      "panels.teamsPanels.templates.sections.limitsDescription",
      "Limits are checked by the server before a Team Template can be published.",
    ),
    <div className="grid gap-3 md:grid-cols-3">
      <TextField
        disabled={disabled}
        error={getFindingMessage(findings, "limits.max_teammates")}
        id="team-template-max-teammates"
        label={translate("panels.teamsPanels.templates.fields.maxTeammates", "Max teammates")}
        max={128}
        min={1}
        onChange={(value) => updateLimits("max_teammates", typeof value === "number" ? value : Number.NaN)}
        step={1}
        type="number"
        value={config.limits.max_teammates}
      />
      <TextField
        disabled={disabled}
        error={getFindingMessage(findings, "limits.max_tasks")}
        id="team-template-max-tasks"
        label={translate("panels.teamsPanels.templates.fields.maxTasks", "Max tasks")}
        max={1000}
        min={1}
        onChange={(value) => updateLimits("max_tasks", typeof value === "number" ? value : Number.NaN)}
        step={1}
        type="number"
        value={config.limits.max_tasks}
      />
      <TextField
        disabled={disabled}
        error={getFindingMessage(findings, "limits.max_replan_cycles")}
        id="team-template-max-replan-cycles"
        label={translate(
          "panels.teamsPanels.templates.fields.maxReplanCycles",
          "Max replan cycles",
        )}
        max={10}
        min={0}
        onChange={(value) => updateLimits("max_replan_cycles", typeof value === "number" ? value : Number.NaN)}
        step={1}
        type="number"
        value={config.limits.max_replan_cycles}
      />
    </div>,
    "team-template-limits",
  );

  const jsonFields: Array<{ field: TeamTemplateConfigJsonField; label: string }> = [
    {
      field: "workflow",
      label: translate(
        "panels.teamsPanels.templates.fields.workflowJson",
        "Embedded workflow JSON (optional)",
      ),
    },
    { field: "policy", label: translate("panels.teamsPanels.templates.fields.policy", "Policy JSON") },
    {
      field: "preferences",
      label: translate("panels.teamsPanels.templates.fields.preferences", "Preferences JSON"),
    },
    {
      field: "skill_policy",
      label: translate("panels.teamsPanels.templates.fields.skillPolicy", "Skill policy JSON"),
    },
    {
      field: "tool_policy",
      label: translate("panels.teamsPanels.templates.fields.toolPolicy", "Tool policy JSON"),
    },
    {
      field: "output_contract",
      label: translate(
        "panels.teamsPanels.templates.fields.outputContract",
        "Output contract JSON",
      ),
    },
  ];
  // UX 改造 P0-4：5 个原始 JSON 框默认收进折叠区。第一屏只保留身份、成员、
  // 流程与上限；策略类字段属于专家配置，默认隐藏，展开后仍保留原 textarea
  // 作为「逃生舱」。
  const settings = (
    <TeamDisclosure
      hint={translate(
        "panels.teamsPanels.templates.sections.settingsHint",
        "Optional, usually no change needed",
      )}
      id="team-template-settings"
      summary={translate(
        "panels.teamsPanels.templates.sections.settings",
        "Advanced policy settings",
      )}
    >
      <p className="mb-3 text-xs leading-5 text-muted-foreground">
        {translate(
          "panels.teamsPanels.templates.sections.settingsDescription",
          "Leave these untouched unless you need expert-level control; unchanged values are kept as-is.",
        )}
      </p>
      <div className="grid gap-3 xl:grid-cols-2">
        {jsonFields.map(({ field, label }) => (
          <JsonField
            key={field}
            disabled={disabled}
            error={jsonErrors[field] ?? getFindingMessage(findings, field)}
            id={`team-template-${field.replaceAll("_", "-")}`}
            label={label}
            onChange={(value) => onJsonChange(field, value)}
            rawValue={jsonDrafts[field]}
            translate={translate}
          />
        ))}
      </div>
    </TeamDisclosure>
  );

  return (
    <fieldset disabled={disabled} className="min-w-0 space-y-3">
      {basics}
      {lead}
      {memberSection}
      {limits}
      {settings}
    </fieldset>
  );
}
