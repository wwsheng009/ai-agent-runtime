import type { ReactNode } from "react";

import { TeamBlueprintMemberSection } from "./team-blueprint-editor-member-section";
import { TeamDisclosure } from "./team-disclosure";
import type {
  TeamBlueprintConfig,
  TeamBlueprintConfigJsonField,
  TeamBlueprintReferenceOption,
  TeamBlueprintValidationFinding,
} from "./team-blueprint-editor-state";
import {
  JsonField,
  ReferenceKeyField,
  TeamBlueprintSection,
  TextAreaField,
  TextField,
  type TeamBlueprintTranslate,
} from "./team-blueprint-editor-field-primitives";
import { getFindingMessage } from "./team-blueprint-editor-field-utils";
export type { TeamBlueprintTranslate } from "./team-blueprint-editor-field-primitives";

function section(
  title: string,
  description: string,
  children: ReactNode,
  id?: string,
) {
  return (
    <TeamBlueprintSection
      title={title}
      description={description}
      id={id}
    >
      {children}
    </TeamBlueprintSection>
  );
}

export function TeamBlueprintEditorFields({
  config,
  disabled,
  findings,
  jsonDrafts,
  jsonErrors,
  profileOptions,
  memberBindings,
  workflowOptions,
  onChange,
  onJsonChange,
  onCreateProfile,
  onCreateMemberBinding,
  onCreateWorkflow,
  translate,
}: {
  config: TeamBlueprintConfig;
  disabled: boolean;
  findings: readonly TeamBlueprintValidationFinding[];
  jsonDrafts: Record<TeamBlueprintConfigJsonField, string>;
  jsonErrors: Partial<Record<TeamBlueprintConfigJsonField, string>>;
  profileOptions?: readonly TeamBlueprintReferenceOption[];
  memberBindings?: readonly {
    id: string;
    profile_key: string;
    user_id: string;
    display_name?: string;
    capacity: number;
    enabled: boolean;
  }[];
  workflowOptions?: readonly TeamBlueprintReferenceOption[];
  onChange: (config: TeamBlueprintConfig) => void;
  onJsonChange: (field: TeamBlueprintConfigJsonField, value: string) => void;
  /** 下拉旁的「+ 新建角色」入口；缺失时不显示。 */
  onCreateProfile?: () => void;
  onCreateMemberBinding?: () => void | Promise<void>;
  /** 下拉旁的「+ 新建协作流程」入口；缺失时不显示。 */
  onCreateWorkflow?: () => void;
  translate: TeamBlueprintTranslate;
}) {
  const updateConfig = (patch: Partial<TeamBlueprintConfig>) =>
    onChange({ ...config, ...patch });
  const updateLimits = (key: keyof TeamBlueprintConfig["limits"], value: number) =>
    updateConfig({ limits: { ...config.limits, [key]: value } });
  const basics = section(
    translate("panels.teamsPanels.blueprints.sections.basics", "Blueprint identity"),
    translate(
      "panels.teamsPanels.blueprints.sections.basicsDescription",
      "Stable key and human-readable details for this reusable Team Definition.",
    ),
    <>
      <div className="grid gap-3 md:grid-cols-3">
        <TextField
          disabled={disabled}
          error={getFindingMessage(findings, "schema_version")}
          id="team-blueprint-schema-version"
          label={translate(
            "panels.teamsPanels.blueprints.fields.schemaVersion",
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
          error={getFindingMessage(findings, "blueprint_key")}
          id="team-blueprint-key"
          label={translate("panels.teamsPanels.blueprints.fields.blueprintKey", "Blueprint key")}
          onChange={(value) => updateConfig({ blueprint_key: String(value) })}
          required
          value={config.blueprint_key}
        />
        <TextField
          disabled={disabled}
          error={getFindingMessage(findings, "name")}
          id="team-blueprint-name"
          label={translate("panels.teamsPanels.blueprints.fields.name", "Name")}
          onChange={(value) => updateConfig({ name: String(value) })}
          required
          value={config.name}
        />
      </div>
      <div className="mt-3">
        <TextAreaField
          disabled={disabled}
          error={getFindingMessage(findings, "description")}
          id="team-blueprint-description"
          label={translate("panels.teamsPanels.blueprints.fields.description", "Description")}
          onChange={(value) => updateConfig({ description: value })}
          rows={3}
          value={config.description ?? ""}
        />
      </div>
      <div className="mt-3">
        <TextAreaField
          disabled={disabled}
          error={getFindingMessage(findings, "goal_template")}
          id="team-blueprint-goal-template"
          label={translate("panels.teamsPanels.blueprints.fields.goalTemplate", "Goal template")}
          onChange={(value) => updateConfig({ goal_template: value })}
          rows={5}
          value={config.goal_template}
        />
      </div>
    </>,
    "team-blueprint-basics",
  );

  const lead = section(
    translate("panels.teamsPanels.blueprints.sections.lead", "Lead Profile"),
    translate(
      "panels.teamsPanels.blueprints.sections.leadDescription",
      "Pin the Profile key and optional immutable version used by the Team lead.",
    ),
    <div className="grid gap-3 md:grid-cols-2">
      <ReferenceKeyField
        createAction={
          onCreateProfile
            ? {
                disabled,
                label: translate(
                  "panels.teamsPanels.quickCreate.profile.trigger",
                  "+ New role",
                ),
                onClick: onCreateProfile,
              }
            : undefined
        }
        disabled={disabled}
        error={getFindingMessage(findings, "lead_profile_ref.profile_key")}
        id="team-blueprint-lead-profile-key"
        label={translate("panels.teamsPanels.blueprints.fields.profileKey", "Profile key")}
        options={profileOptions}
        placeholder={translate(
          "panels.teamsPanels.blueprints.fields.selectProfile",
          "Select a published Profile",
        )}
        unknownLabel={translate(
          "panels.teamsPanels.blueprints.fields.unresolvedReference",
          "Not in catalog",
        )}
        value={config.lead_profile_ref.profile_key}
        onChange={(profileKey) => {
          const option = profileOptions?.find((entry) => entry.key === profileKey);
          updateConfig({
            lead_profile_ref: {
              profile_key: profileKey,
              version: option?.version ?? config.lead_profile_ref.version,
            },
          });
        }}
      />
      <TextField
        disabled={disabled}
        description={translate(
          "panels.teamsPanels.blueprints.fields.versionZeroHint",
          "Zero leaves the Profile version unpinned.",
        )}
        error={getFindingMessage(findings, "lead_profile_ref.version")}
        id="team-blueprint-lead-profile-version"
        label={translate("panels.teamsPanels.blueprints.fields.version", "Version")}
        min={0}
        onChange={(value) =>
          updateConfig({
            lead_profile_ref: {
              ...config.lead_profile_ref,
              version: typeof value === "number" ? value : Number.NaN,
            },
          })
        }
        step={1}
        type="number"
        value={config.lead_profile_ref.version}
      />
    </div>,
    "team-blueprint-lead",
  );

  const memberSection = (
    <TeamBlueprintMemberSection
      members={config.members}
      disabled={disabled}
      findings={findings}
      memberBindings={memberBindings}
      profileOptions={profileOptions}
      onCreateProfile={onCreateProfile}
      onCreateMemberBinding={onCreateMemberBinding}
      onChange={(members) => updateConfig({ members })}
      translate={translate}
    />
  );

  const workflow = section(
    translate("panels.teamsPanels.blueprints.sections.workflow", "Workflow reference"),
    translate(
      "panels.teamsPanels.blueprints.sections.workflowDescription",
      "Workflow selection is optional. When present, the API requires a positive version.",
    ),
    <div className="grid gap-3 md:grid-cols-2">
      <ReferenceKeyField
        createAction={
          onCreateWorkflow
            ? {
                disabled,
                label: translate(
                  "panels.teamsPanels.quickCreate.workflow.trigger",
                  "+ New collaboration flow",
                ),
                onClick: onCreateWorkflow,
              }
            : undefined
        }
        disabled={disabled}
        error={getFindingMessage(findings, "workflow_ref.workflow_key")}
        id="team-blueprint-workflow-key"
        label={translate("panels.teamsPanels.blueprints.fields.workflowKey", "Workflow key")}
        options={workflowOptions}
        placeholder={translate(
          "panels.teamsPanels.blueprints.fields.selectWorkflow",
          "Select a published Workflow",
        )}
        unknownLabel={translate(
          "panels.teamsPanels.blueprints.fields.unresolvedReference",
          "Not in catalog",
        )}
        value={config.workflow_ref?.workflow_key ?? ""}
        onChange={(workflowKey) => {
          const option = workflowOptions?.find((entry) => entry.key === workflowKey);
          updateConfig({
            workflow_ref: workflowKey
              ? {
                  workflow_key: workflowKey,
                  version: option?.version ?? config.workflow_ref?.version ?? 1,
                }
              : undefined,
          });
        }}
      />
      <TextField
        disabled={disabled || !config.workflow_ref}
        error={getFindingMessage(findings, "workflow_ref.version")}
        id="team-blueprint-workflow-version"
        label={translate("panels.teamsPanels.blueprints.fields.workflowVersion", "Workflow version")}
        min={1}
        onChange={(value) =>
          updateConfig({
            workflow_ref: config.workflow_ref
              ? {
                  ...config.workflow_ref,
                  version: typeof value === "number" ? value : Number.NaN,
                }
              : undefined,
          })
        }
        step={1}
        type="number"
        value={config.workflow_ref?.version ?? ""}
      />
    </div>,
    "team-blueprint-workflow",
  );

  const limits = section(
    translate("panels.teamsPanels.blueprints.sections.limits", "Execution limits"),
    translate(
      "panels.teamsPanels.blueprints.sections.limitsDescription",
      "Limits are checked by the server before a Blueprint can be published.",
    ),
    <div className="grid gap-3 md:grid-cols-3">
      <TextField
        disabled={disabled}
        error={getFindingMessage(findings, "limits.max_teammates")}
        id="team-blueprint-max-teammates"
        label={translate("panels.teamsPanels.blueprints.fields.maxTeammates", "Max teammates")}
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
        id="team-blueprint-max-tasks"
        label={translate("panels.teamsPanels.blueprints.fields.maxTasks", "Max tasks")}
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
        id="team-blueprint-max-replan-cycles"
        label={translate(
          "panels.teamsPanels.blueprints.fields.maxReplanCycles",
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
    "team-blueprint-limits",
  );

  const jsonFields: Array<{ field: TeamBlueprintConfigJsonField; label: string }> = [
    { field: "policy", label: translate("panels.teamsPanels.blueprints.fields.policy", "Policy JSON") },
    {
      field: "preferences",
      label: translate("panels.teamsPanels.blueprints.fields.preferences", "Preferences JSON"),
    },
    {
      field: "skill_policy",
      label: translate("panels.teamsPanels.blueprints.fields.skillPolicy", "Skill policy JSON"),
    },
    {
      field: "tool_policy",
      label: translate("panels.teamsPanels.blueprints.fields.toolPolicy", "Tool policy JSON"),
    },
    {
      field: "output_contract",
      label: translate(
        "panels.teamsPanels.blueprints.fields.outputContract",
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
        "panels.teamsPanels.blueprints.sections.settingsHint",
        "Optional, usually no change needed",
      )}
      id="team-blueprint-settings"
      summary={translate(
        "panels.teamsPanels.blueprints.sections.settings",
        "Advanced policy settings",
      )}
    >
      <p className="mb-3 text-xs leading-5 text-muted-foreground">
        {translate(
          "panels.teamsPanels.blueprints.sections.settingsDescription",
          "Leave these untouched unless you need expert-level control; unchanged values are kept as-is.",
        )}
      </p>
      <div className="grid gap-3 xl:grid-cols-2">
        {jsonFields.map(({ field, label }) => (
          <JsonField
            key={field}
            disabled={disabled}
            error={jsonErrors[field] ?? getFindingMessage(findings, field)}
            id={`team-blueprint-${field.replaceAll("_", "-")}`}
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
      {workflow}
      {limits}
      {settings}
    </fieldset>
  );
}
