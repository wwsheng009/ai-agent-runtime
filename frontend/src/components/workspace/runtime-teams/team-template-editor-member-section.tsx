import { useState } from "react";

import type { RuntimeRolePreset, RuntimeRoleSpec } from "@/types/runtime";

import { Button } from "@/components/ui/button";
import { CheckboxInput } from "@/components/ui/checkbox";
import { Select, type SelectOption } from "@/components/ui/select";

import {
  createTeamTemplateMemberDraft,
  type TeamTemplateMember,
  type TeamTemplateValidationFinding,
} from "./team-template-editor-state";
import {
  Field,
  TeamTemplateSection,
  TextField,
  type TeamTemplateTranslate,
} from "./team-template-editor-field-primitives";
import {
  describedBy,
  getFindingMessage,
} from "./team-template-editor-field-utils";
import { TeamMemberBindingQuickCreateDialog } from "./team-member-binding-quick-create-dialog";
import { TeamRoleSpecEditor } from "./team-role-spec-editor";

export type TeamTemplateMemberBindingOption = {
  id: string;
  member_key: string;
  user_id: string;
  display_name?: string;
  capacity: number;
  enabled: boolean;
};

export function TeamTemplateMemberSection({
  rolePresets,
  agentDefinitionNames,
  members,
  disabled,
  findings,
  memberBindings,
  onCreateMemberBinding,
  onLoadAgentDefinition,
  onChange,
  translate,
}: {
  rolePresets?: readonly RuntimeRolePreset[];
  agentDefinitionNames?: readonly string[];
  members: readonly TeamTemplateMember[];
  disabled: boolean;
  findings: readonly TeamTemplateValidationFinding[];
  memberBindings?: readonly TeamTemplateMemberBindingOption[];
  onCreateMemberBinding?: () => void | Promise<void>;
  onLoadAgentDefinition?: (name: string) => Promise<RuntimeRoleSpec | null>;
  onChange: (members: TeamTemplateMember[]) => void;
  translate: TeamTemplateTranslate;
}) {
  const [bindingTarget, setBindingTarget] = useState<{
    index: number;
    memberKey: string;
    minimumCapacity: number;
  } | null>(null);
  const assignmentOptions: SelectOption[] = [
    {
      value: "",
      label: translate(
        "panels.teamsPanels.templates.fields.assignmentDefault",
        "Server default",
      ),
    },
    {
      value: "pinned-or-role-match",
      label: translate(
        "panels.teamsPanels.templates.fields.assignmentPinnedOrRoleMatch",
        "Pinned or role match",
      ),
    },
    {
      value: "role-match",
      label: translate(
        "panels.teamsPanels.templates.fields.assignmentRoleMatch",
        "Role match",
      ),
    },
  ];
  const updateMember = (
    index: number,
    patch: Partial<TeamTemplateMember>,
  ) =>
    onChange(
      members.map((member, memberIndex) =>
        memberIndex === index ? { ...member, ...patch } : member,
      ),
    );
  const addMember = () => onChange([...members, createTeamTemplateMemberDraft()]);
  const removeMember = (index: number) =>
    onChange(members.filter((_, memberIndex) => memberIndex !== index));

  const memberCards = members.map((member, index) => {
    const prefix = `members[${index}]`;
    const fieldId = (field: string) =>
      `team-template-member-${index}-${field}`;

    return (
      <article
        key={`${member.member_key}-${index}`}
        aria-label={translate(
          "panels.teamsPanels.templates.fields.memberCard",
          `Member ${index + 1}`,
        )}
        className="rounded-card border border-border bg-surface-soft p-3"
      >
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <h4 className="text-sm font-semibold text-foreground">
            {translate(
              "panels.teamsPanels.templates.fields.memberTitle",
              `Role slot ${index + 1}`,
            )}
          </h4>
          <button
            aria-label={translate(
              "panels.teamsPanels.templates.actions.removeMember",
              `Remove member ${index + 1}`,
            )}
            className="rounded-control border border-border px-2.5 py-1 text-xs text-muted-foreground transition hover:border-border-strong hover:text-foreground disabled:cursor-not-allowed disabled:opacity-60"
            disabled={disabled}
            type="button"
            onClick={() => removeMember(index)}
          >
            {translate(
              "panels.teamsPanels.templates.actions.removeMember",
              "Remove",
            )}
          </button>
        </div>
        <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
          <TextField
            disabled={disabled}
            error={getFindingMessage(findings, `${prefix}.member_key`)}
            id={fieldId("key")}
            label={translate(
              "panels.teamsPanels.templates.fields.memberKey",
              "Member key",
            )}
            onChange={(value) =>
              updateMember(index, { member_key: String(value) })
            }
            required
            value={member.member_key}
          />
          <TextField
            disabled={disabled}
            error={getFindingMessage(findings, `${prefix}.display_name`)}
            id={fieldId("display-name")}
            label={translate(
              "panels.teamsPanels.templates.fields.displayName",
              "Display name",
            )}
            onChange={(value) =>
              updateMember(index, { display_name: String(value) })
            }
            required
            value={member.display_name}
          />
          <Field
            description={translate(
              "panels.teamsPanels.templates.fields.memberBindingHint",
              "Optional: attribute this role to a workspace user. The Run still uses a fresh isolated Session.",
            )}
            error={getFindingMessage(findings, `${prefix}.binding_id`)}
            id={fieldId("binding-id")}
            label={translate(
              "panels.teamsPanels.templates.fields.memberBinding",
              "Assigned workspace member",
            )}
          >
            <div className="space-y-2">
              <Select
                ariaDescribedBy={describedBy(
                  fieldId("binding-id"),
                  translate(
                    "panels.teamsPanels.templates.fields.memberBindingHint",
                    "Optional: attribute this role to a workspace user. The Run still uses a fresh isolated Session.",
                  ),
                  getFindingMessage(findings, `${prefix}.binding_id`),
                )}
                ariaInvalid={Boolean(
                  getFindingMessage(findings, `${prefix}.binding_id`),
                )}
                ariaLabel={translate(
                  "panels.teamsPanels.templates.fields.memberBinding",
                  "Assigned workspace member",
                )}
                className="w-full"
                disabled={disabled}
                id={fieldId("binding-id")}
                options={[
                  {
                    value: "",
                    label: translate(
                      "panels.teamsPanels.templates.fields.unassignedMember",
                      "Unassigned (system-created Session)",
                    ),
                  },
                  ...(memberBindings ?? [])
                    .filter(
                      (binding) =>
                        binding.member_key === member.member_key &&
                        binding.enabled &&
                        binding.capacity >= member.capacity,
                    )
                    .map((binding) => ({
                      value: binding.id,
                      label: `${binding.display_name || binding.user_id} · ${binding.user_id}`,
                    })),
                ]}
                value={member.binding_id ?? ""}
                onChange={(bindingID) =>
                  updateMember(index, { binding_id: bindingID })
                }
              />
              {onCreateMemberBinding && member.member_key ? (
                <Button
                  disabled={disabled}
                  size="sm"
                  type="button"
                  variant="ghost"
                  onClick={() =>
                    setBindingTarget({
                      index,
                      memberKey: member.member_key,
                      minimumCapacity: Math.max(1, member.capacity),
                    })
                  }
                >
                  {translate(
                    "panels.teamsPanels.memberBindings.createForRole",
                    "+ Bind a workspace member",
                  )}
                </Button>
              ) : null}
            </div>
          </Field>
          <TextField
            disabled={disabled}
            description={translate(
              "panels.teamsPanels.templates.fields.capacityHint",
              "Disabled slots may use zero; enabled slots require 1–128.",
            )}
            error={getFindingMessage(findings, `${prefix}.capacity`)}
            id={fieldId("capacity")}
            label={translate(
              "panels.teamsPanels.templates.fields.capacity",
              "Capacity",
            )}
            max={128}
            min={0}
            onChange={(value) =>
              updateMember(index, {
                capacity: typeof value === "number" ? value : Number.NaN,
              })
            }
            step={1}
            type="number"
            value={member.capacity}
          />
          <Field
            description={translate(
              "panels.teamsPanels.templates.fields.assignmentHint",
              "Controls how Plan tasks are matched to this role slot.",
            )}
            error={getFindingMessage(findings, `${prefix}.task_assignment_mode`)}
            id={fieldId("task-assignment-mode")}
            label={translate(
              "panels.teamsPanels.templates.fields.taskAssignmentMode",
              "Task assignment mode",
            )}
          >
            <Select
              ariaDescribedBy={describedBy(
                fieldId("task-assignment-mode"),
                translate(
                  "panels.teamsPanels.templates.fields.assignmentHint",
                  "Controls how Plan tasks are matched to this role slot.",
                ),
                getFindingMessage(findings, `${prefix}.task_assignment_mode`),
              )}
              ariaInvalid={Boolean(
                getFindingMessage(findings, `${prefix}.task_assignment_mode`),
              )}
              ariaLabel={translate(
                "panels.teamsPanels.templates.fields.taskAssignmentMode",
                "Task assignment mode",
              )}
              className="w-full"
              disabled={disabled}
              id={fieldId("task-assignment-mode")}
              options={assignmentOptions}
              value={member.task_assignment_mode}
              onChange={(value) =>
                updateMember(index, { task_assignment_mode: value })
              }
            />
          </Field>
        </div>
        <div className="mt-3 rounded-control border border-border bg-surface-softer p-3">
          <h5 className="mb-2 text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
            {translate(
              "panels.teamsPanels.templates.roles.embeddedTitle",
              "Embedded RoleSpec",
            )}
          </h5>
          <TeamRoleSpecEditor
            agentDefinitionNames={agentDefinitionNames}
            disabled={disabled}
            findings={findings}
            idPrefix={`team-template-member-${index}-role`}
            pathPrefix={`${prefix}.role`}
            presets={rolePresets}
            role={member.role}
            translate={translate}
            onChange={(role) => updateMember(index, { role })}
            onLoadAgentDefinition={onLoadAgentDefinition}
          />
        </div>
        <label className="mt-3 flex items-start gap-2 rounded-control border border-border bg-surface-softer px-3 py-2.5 text-sm text-foreground">
          <CheckboxInput
            checked={member.enabled}
            className="mt-0.5"
            disabled={disabled}
            id={fieldId("enabled")}
            onChange={(event) =>
              updateMember(index, { enabled: event.currentTarget.checked })
            }
          />
          <span>
            {translate("panels.teamsPanels.templates.fields.enabled", "Enabled")}
          </span>
        </label>
      </article>
    );
  });

  return (
    <TeamTemplateSection
      title={translate(
        "panels.teamsPanels.templates.sections.members",
        "Member role slots",
      )}
      description={translate(
        "panels.teamsPanels.templates.sections.membersDescription",
        "Each slot embeds its RoleSpec and declares capacity and task assignment behavior.",
      )}
      id="team-template-members-section"
    >
      <div id="team-template-members" className="space-y-3">
        {memberCards}
        <button
          className="min-h-10 rounded-control border border-border px-3 py-2 text-sm font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground disabled:cursor-not-allowed disabled:opacity-60"
          disabled={disabled || members.length >= 128}
          type="button"
          onClick={addMember}
        >
          {translate(
            "panels.teamsPanels.templates.actions.addMember",
            "Add member",
          )}
        </button>
        {getFindingMessage(findings, "members") ? (
          <p className="text-xs leading-5 text-accent-orange">
            {getFindingMessage(findings, "members")}
          </p>
        ) : null}
      </div>
      {bindingTarget ? (
        <TeamMemberBindingQuickCreateDialog
          memberKey={bindingTarget.memberKey}
          minimumCapacity={bindingTarget.minimumCapacity}
          onClose={() => setBindingTarget(null)}
          onCreated={(bindingId) => {
            updateMember(bindingTarget.index, { binding_id: bindingId });
            setBindingTarget(null);
            void onCreateMemberBinding?.();
          }}
        />
      ) : null}
    </TeamTemplateSection>
  );
}
