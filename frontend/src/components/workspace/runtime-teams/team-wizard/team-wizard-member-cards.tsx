import { PlusIcon, Trash2Icon } from "lucide-react";
import { useTranslation } from "react-i18next";

import type { StudioMember } from "../team-studio/team-studio-model";

type Props = {
  members: StudioMember[];
  onAdd: () => void;
  onRemove: (index: number) => void;
  onRename: (index: number, name: string) => void;
};

// 向导第 2 步：队友卡片。只暴露显示名，角色与其余配置留在高级模式。
export function TeamWizardMemberCards({
  members,
  onAdd,
  onRemove,
  onRename,
}: Props) {
  const { t } = useTranslation("workspace");

  return (
    <div className="space-y-3">
      <p className="text-xs leading-5 text-muted-foreground">
        {t("panels.teamsPanels.studio.wizard.membersHint")}
      </p>
      {members.map((member, index) => (
        <div
          className="flex flex-col gap-2 rounded-card border border-border bg-surface-solid p-3 sm:flex-row sm:items-end"
          key={member.id}
        >
          <label className="min-w-0 flex-1">
            <span className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
              {t("panels.teamsPanels.studio.wizard.memberName")}
            </span>
            <input
              className="mt-1.5 min-h-11 w-full rounded-control border border-border bg-surface-solid px-3 py-2 text-sm text-foreground outline-none transition focus:border-accent-teal/60"
              placeholder={t(
                "panels.teamsPanels.studio.wizard.memberNamePlaceholder",
              )}
              value={member.name}
              onChange={(event) => onRename(index, event.target.value)}
            />
          </label>
          <button
            aria-label={t("panels.teamsPanels.studio.wizard.removeMember", {
              name: member.name,
            })}
            className="min-h-11 min-w-11 rounded-control border border-border text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
            type="button"
            onClick={() => onRemove(index)}
          >
            <Trash2Icon aria-hidden="true" className="mx-auto" size={15} />
          </button>
        </div>
      ))}
      <button
        className="min-h-11 rounded-control border border-dashed border-border px-3 py-2 text-sm font-medium text-muted-foreground transition hover:border-border-strong hover:text-foreground"
        type="button"
        onClick={onAdd}
      >
        <PlusIcon aria-hidden="true" className="mr-1 inline" size={15} />
        {t("panels.teamsPanels.studio.wizard.addMember")}
      </button>
    </div>
  );
}
