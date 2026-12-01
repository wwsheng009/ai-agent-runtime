import { PlusIcon, Trash2Icon } from "lucide-react";
import type { Dispatch, SetStateAction } from "react";
import { useTranslation } from "react-i18next";

import { StudioInput } from "./team-studio-fields";
import {
  memberStates,
  nextId,
  updateAt,
  type StudioMember,
} from "./team-studio-model";

type Props = {
  members: StudioMember[];
  setMembers: Dispatch<SetStateAction<StudioMember[]>>;
};

export function TeamStudioMembersSection({
  members,
  setMembers,
}: Props) {
  const { t } = useTranslation("workspace");
  return (
    <fieldset className="min-w-0 rounded-card border border-border bg-surface-softer p-3">
      <legend className="px-1 text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
        {t("panels.teamsPanels.studio.membersTitle")}
      </legend>
      <p className="mb-3 mt-1 text-xs leading-5 text-muted-foreground">
        {t("panels.teamsPanels.studio.membersHint")}
      </p>
      <div className="space-y-3">
        {members.map((member, index) => (
          <div
            key={`${member.id}-${index}`}
            className="rounded-control border border-border bg-surface-solid p-2.5"
          >
            <div className="mb-2 flex items-center justify-between gap-2">
              <span className="text-xs font-semibold text-foreground">
                {t("panels.teamsPanels.studio.memberLabel", {
                  count: index + 1,
                })}
              </span>
              {members.length > 1 ? (
                <button
                  type="button"
                  onClick={() =>
                    setMembers((current) =>
                      current.filter(
                        (_, itemIndex) => itemIndex !== index,
                      ),
                    )
                  }
                  className="inline-flex min-h-11 items-center gap-1 rounded-control border border-border px-2 py-1 text-xs text-muted-foreground transition hover:border-accent-red/40 hover:text-accent-red"
                  aria-label={t(
                    "panels.teamsPanels.studio.removeMember",
                    { count: index + 1 },
                  )}
                >
                  <Trash2Icon size={13} aria-hidden="true" />
                  {t("panels.teamsPanels.studio.remove")}
                </button>
              ) : null}
            </div>
            <div className="grid gap-2 sm:grid-cols-2">
              <StudioInput
                label={t("panels.teamsPanels.studio.id")}
                value={member.id}
                onChange={(value) =>
                  setMembers((current) =>
                    updateAt(current, index, (item) => ({
                      ...item,
                      id: value,
                    })),
                  )
                }
              />
              <StudioInput
                label={t("panels.teamsPanels.studio.name")}
                value={member.name}
                onChange={(value) =>
                  setMembers((current) =>
                    updateAt(current, index, (item) => ({
                      ...item,
                      name: value,
                    })),
                  )
                }
              />
            </div>
            <div
              className="mt-2 grid min-w-0 grid-cols-2 gap-2"
              data-testid={`team-studio-member-role-profile-${index}`}
            >
              <StudioInput
                label={t("panels.teamsPanels.studio.role")}
                value={member.role}
                onChange={(value) =>
                  setMembers((current) =>
                    updateAt(current, index, (item) => ({
                      ...item,
                      role: value,
                    })),
                  )
                }
              />
              <StudioInput
                label={t("panels.teamsPanels.studio.profile")}
                value={member.profile}
                onChange={(value) =>
                  setMembers((current) =>
                    updateAt(current, index, (item) => ({
                      ...item,
                      profile: value,
                    })),
                  )
                }
              />
            </div>
            <div className="mt-2 grid gap-2 sm:grid-cols-2">
              <StudioInput
                label={t("panels.teamsPanels.studio.capabilities")}
                value={member.capabilities}
                onChange={(value) =>
                  setMembers((current) =>
                    updateAt(current, index, (item) => ({
                      ...item,
                      capabilities: value,
                    })),
                  )
                }
              />
              <StudioInput
                label={t("panels.teamsPanels.studio.sessionId")}
                value={member.session_id}
                onChange={(value) =>
                  setMembers((current) =>
                    updateAt(current, index, (item) => ({
                      ...item,
                      session_id: value,
                    })),
                  )
                }
              />
              <label className="block text-xs text-muted-foreground">
                {t("panels.teamsPanels.studio.state")}
                <select
                  value={member.state}
                  onChange={(event) =>
                    setMembers((current) =>
                      updateAt(current, index, (item) => ({
                        ...item,
                        state: event.target.value,
                      })),
                    )
                  }
                  className="mt-1 block min-h-11 w-full rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm text-foreground outline-none focus:border-accent-teal/60"
                >
                  {memberStates.map((state) => (
                    <option key={state} value={state}>
                      {t(
                        `panels.teamsPanels.studio.stateOptions.${state}`,
                      )}
                    </option>
                  ))}
                </select>
              </label>
            </div>
          </div>
        ))}
      </div>
      <button
        type="button"
        onClick={() =>
          setMembers((current) => [
            ...current,
            {
              id: nextId(
                "member",
                current.map((member) => member.id),
              ),
              name: "",
              role: "",
              profile: "",
              capabilities: "",
              session_id: "",
              state: "idle",
            },
          ])
        }
        className="mt-3 inline-flex min-h-11 items-center gap-1.5 rounded-control border border-border px-3 py-2 text-xs font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
      >
        <PlusIcon size={13} aria-hidden="true" />
        {t("panels.teamsPanels.studio.addMember")}
      </button>
    </fieldset>
  );
}
