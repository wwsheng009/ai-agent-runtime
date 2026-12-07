import { useState } from "react";

import { Button } from "@/components/ui/button";
import { CheckboxInput } from "@/components/ui/checkbox";
import { Select, type SelectOption } from "@/components/ui/select";

import type {
  TeamBlueprintMember,
  TeamBlueprintReferenceOption,
  TeamBlueprintValidationFinding,
} from "./team-blueprint-editor-state";
import {
  Field,
  ReferenceKeyField,
  TeamBlueprintSection,
  TextField,
  type TeamBlueprintTranslate,
} from "./team-blueprint-editor-field-primitives";
import {
  describedBy,
  getFindingMessage,
} from "./team-blueprint-editor-field-utils";
import { TeamMemberBindingQuickCreateDialog } from "./team-member-binding-quick-create-dialog";

export function TeamBlueprintMemberSection({
  members,
  disabled,
  findings,
  profileOptions,
  memberBindings,
  onCreateProfile,
  onCreateMemberBinding,
  onChange,
  translate,
}: {
  members: readonly TeamBlueprintMember[];
  disabled: boolean;
  findings: readonly TeamBlueprintValidationFinding[];
  profileOptions?: readonly TeamBlueprintReferenceOption[];
  memberBindings?: readonly {
    id: string;
    profile_key: string;
    user_id: string;
    display_name?: string;
    capacity: number;
    enabled: boolean;
  }[];
  onCreateProfile?: () => void;
  onCreateMemberBinding?: () => void | Promise<void>;
  onChange: (members: TeamBlueprintMember[]) => void;
  translate: TeamBlueprintTranslate;
}) {
  const [bindingTarget, setBindingTarget] = useState<{
    index: number;
    profileKey: string;
    minimumCapacity: number;
  } | null>(null);
  const assignmentOptions: SelectOption[] = [
    {
      value: "",
      label: translate(
        "panels.teamsPanels.blueprints.fields.assignmentDefault",
        "Server default",
      ),
    },
    {
      value: "pinned-or-role-match",
      label: translate(
        "panels.teamsPanels.blueprints.fields.assignmentPinnedOrRoleMatch",
        "Pinned or role match",
      ),
    },
    {
      value: "role-match",
      label: translate(
        "panels.teamsPanels.blueprints.fields.assignmentRoleMatch",
        "Role match",
      ),
    },
  ];
  const updateMember = (
    index: number,
    patch: Partial<TeamBlueprintMember>,
  ) =>
    onChange(
      members.map((member, memberIndex) =>
        memberIndex === index ? { ...member, ...patch } : member,
      ),
    );
  const addMember = () =>
    onChange([
      ...members,
      {
        member_key: "",
        display_name: "",
        profile_ref: { profile_key: "", version: 0 },
        binding_id: "",
        capacity: 1,
        task_assignment_mode: "pinned-or-role-match",
        enabled: true,
      },
    ]);
  const removeMember = (index: number) =>
    onChange(members.filter((_, memberIndex) => memberIndex !== index));

  const memberCards = members.map((member, index) => {
    const prefix = `members[${index}]`;
    const fieldId = (field: string) => `team-blueprint-member-${index}-${field}`;
    const updateProfileRef = (
      patch: Partial<TeamBlueprintMember["profile_ref"]>,
    ) =>
      updateMember(index, {
        profile_ref: { ...member.profile_ref, ...patch },
      });

    return (
      <article
        key={`${member.member_key}-${index}`}
        aria-label={translate(
          "panels.teamsPanels.blueprints.fields.memberCard",
          `Member ${index + 1}`,
        )}
        className="rounded-card border border-border bg-surface-soft p-3"
      >
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <h4 className="text-sm font-semibold text-foreground">
            {translate(
              "panels.teamsPanels.blueprints.fields.memberTitle",
              `Role slot ${index + 1}`,
            )}
          </h4>
          <button
            aria-label={translate(
              "panels.teamsPanels.blueprints.actions.removeMember",
              `Remove member ${index + 1}`,
            )}
            className="rounded-control border border-border px-2.5 py-1 text-xs text-muted-foreground transition hover:border-border-strong hover:text-foreground disabled:cursor-not-allowed disabled:opacity-60"
            disabled={disabled}
            type="button"
            onClick={() => removeMember(index)}
          >
            {translate("panels.teamsPanels.blueprints.actions.removeMember", "Remove")}
          </button>
        </div>
        <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
          <TextField
            disabled={disabled}
            error={getFindingMessage(findings, `${prefix}.member_key`)}
            id={fieldId("key")}
            label={translate("panels.teamsPanels.blueprints.fields.memberKey", "Member key")}
            onChange={(value) => updateMember(index, { member_key: String(value) })}
            required
            value={member.member_key}
          />
          <TextField
            disabled={disabled}
            error={getFindingMessage(findings, `${prefix}.display_name`)}
            id={fieldId("display-name")}
            label={translate("panels.teamsPanels.blueprints.fields.displayName", "Display name")}
            onChange={(value) => updateMember(index, { display_name: String(value) })}
            required
            value={member.display_name}
          />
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
            error={getFindingMessage(findings, `${prefix}.profile_ref.profile_key`)}
            id={fieldId("profile-key")}
            label={translate("panels.teamsPanels.blueprints.fields.memberProfileKey", "Profile key")}
            options={profileOptions}
            placeholder={translate(
              "panels.teamsPanels.blueprints.fields.selectProfile",
              "Select a published Profile",
            )}
            unknownLabel={translate(
              "panels.teamsPanels.blueprints.fields.unresolvedReference",
              "Not in catalog",
            )}
            value={member.profile_ref.profile_key}
            onChange={(profileKey) => {
              const option = profileOptions?.find((entry) => entry.key === profileKey);
              updateProfileRef({
                profile_key: profileKey,
                version: option?.version ?? member.profile_ref.version,
              });
            }}
          />
          <Field
            description={translate(
              "panels.teamsPanels.blueprints.fields.memberBindingHint",
              "Optional: attribute this role to a workspace user. The Run still uses a fresh isolated Session.",
            )}
            error={getFindingMessage(findings, `${prefix}.binding_id`)}
            id={fieldId("binding-id")}
            label={translate(
              "panels.teamsPanels.blueprints.fields.memberBinding",
              "Assigned workspace member",
            )}
          >
            <div className="space-y-2">
              <Select
                ariaDescribedBy={describedBy(
                  fieldId("binding-id"),
                  translate(
                    "panels.teamsPanels.blueprints.fields.memberBindingHint",
                    "Optional: attribute this role to a workspace user. The Run still uses a fresh isolated Session.",
                  ),
                  getFindingMessage(findings, `${prefix}.binding_id`),
                )}
                ariaInvalid={Boolean(getFindingMessage(findings, `${prefix}.binding_id`))}
                ariaLabel={translate(
                  "panels.teamsPanels.blueprints.fields.memberBinding",
                  "Assigned workspace member",
                )}
                className="w-full"
                disabled={disabled}
                id={fieldId("binding-id")}
                options={[
                  {
                    value: "",
                    label: translate(
                      "panels.teamsPanels.blueprints.fields.unassignedMember",
                      "Unassigned (system-created Session)",
                    ),
                  },
                  ...(memberBindings ?? [])
                    .filter(
                      (binding) =>
                        binding.profile_key === member.profile_ref.profile_key &&
                        binding.enabled &&
                        binding.capacity >= member.capacity,
                    )
                    .map((binding) => ({
                      value: binding.id,
                      label: `${binding.display_name || binding.user_id} · ${binding.user_id}`,
                    })),
                ]}
                value={member.binding_id ?? ""}
                onChange={(bindingID) => updateMember(index, { binding_id: bindingID })}
              />
              {onCreateMemberBinding && member.profile_ref.profile_key ? (
                <Button
                  disabled={disabled}
                  size="sm"
                  type="button"
                  variant="ghost"
                  onClick={() =>
                    setBindingTarget({
                      index,
                      profileKey: member.profile_ref.profile_key,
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
              "panels.teamsPanels.blueprints.fields.versionZeroHint",
              "Zero leaves the Profile version unpinned.",
            )}
            error={getFindingMessage(findings, `${prefix}.profile_ref.version`)}
            id={fieldId("profile-version")}
            label={translate("panels.teamsPanels.blueprints.fields.profileVersion", "Profile version")}
            min={0}
            onChange={(value) =>
              updateProfileRef({ version: typeof value === "number" ? value : Number.NaN })
            }
            step={1}
            type="number"
            value={member.profile_ref.version}
          />
          <TextField
            disabled={disabled}
            description={translate(
              "panels.teamsPanels.blueprints.fields.capacityHint",
              "Disabled slots may use zero; enabled slots require 1–128.",
            )}
            error={getFindingMessage(findings, `${prefix}.capacity`)}
            id={fieldId("capacity")}
            label={translate("panels.teamsPanels.blueprints.fields.capacity", "Capacity")}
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
              "panels.teamsPanels.blueprints.fields.assignmentHint",
              "Controls how Plan tasks are matched to this role slot.",
            )}
            error={getFindingMessage(findings, `${prefix}.task_assignment_mode`)}
            id={fieldId("task-assignment-mode")}
            label={translate(
              "panels.teamsPanels.blueprints.fields.taskAssignmentMode",
              "Task assignment mode",
            )}
          >
            <Select
              ariaDescribedBy={describedBy(
                fieldId("task-assignment-mode"),
                translate(
                  "panels.teamsPanels.blueprints.fields.assignmentHint",
                  "Controls how Plan tasks are matched to this role slot.",
                ),
                getFindingMessage(findings, `${prefix}.task_assignment_mode`),
              )}
              ariaInvalid={Boolean(
                getFindingMessage(findings, `${prefix}.task_assignment_mode`),
              )}
              ariaLabel={translate(
                "panels.teamsPanels.blueprints.fields.taskAssignmentMode",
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
          <span>{translate("panels.teamsPanels.blueprints.fields.enabled", "Enabled")}</span>
        </label>
      </article>
    );
  });

  return (
    <TeamBlueprintSection
      title={translate(
        "panels.teamsPanels.blueprints.sections.members",
        "Member role slots",
      )}
      description={translate(
        "panels.teamsPanels.blueprints.sections.membersDescription",
        "Each slot pins a Profile revision and declares capacity and task assignment behavior.",
      )}
      id="team-blueprint-members-section"
    >
      <div id="team-blueprint-members" className="space-y-3">
        {memberCards}
        <button
          className="min-h-10 rounded-control border border-border px-3 py-2 text-sm font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground disabled:cursor-not-allowed disabled:opacity-60"
          disabled={disabled || members.length >= 128}
          type="button"
          onClick={addMember}
        >
          {translate("panels.teamsPanels.blueprints.actions.addMember", "Add member")}
        </button>
        {getFindingMessage(findings, "members") ? (
          <p className="text-xs leading-5 text-accent-orange">
            {getFindingMessage(findings, "members")}
          </p>
        ) : null}
      </div>
      {bindingTarget ? (
        <TeamMemberBindingQuickCreateDialog
          profileKey={bindingTarget.profileKey}
          minimumCapacity={bindingTarget.minimumCapacity}
          onClose={() => setBindingTarget(null)}
          onCreated={(bindingId) => {
            updateMember(bindingTarget.index, { binding_id: bindingId });
            setBindingTarget(null);
            void onCreateMemberBinding?.();
          }}
        />
      ) : null}
    </TeamBlueprintSection>
  );
}
