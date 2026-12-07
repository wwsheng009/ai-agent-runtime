import { PencilIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";

import type { ProfileDetails } from "./team-profiles-panel-utils";

type Translate = (key: string) => string;

type TeamProfileDetailSummaryProps = {
  canEdit: boolean;
  details: ProfileDetails;
  isBusy: boolean;
  translate: Translate;
  onEdit: () => void;
};

/**
 * Profile 只读概览：目录选中后先给出「这是什么角色」的摘要，
 * 任何写操作（保存 / 发布 / 归档 / 克隆）都通过 onEdit 打开弹层完成。
 */
export function TeamProfileDetailSummary({
  canEdit,
  details,
  isBusy,
  translate,
  onEdit,
}: TeamProfileDetailSummaryProps) {
  const { profile, version } = details;
  const config = version.config;
  const responsibilities = config.responsibilities ?? [];
  const model = [config.model_preference?.provider, config.model_preference?.model]
    .filter(Boolean)
    .join(" / ");

  return (
    <div className="space-y-3">
      <div className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0">
            <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
              {translate("panels.teamsPanels.profiles.detailEyebrow")}
            </div>
            <div className="mt-1 flex flex-wrap items-center gap-2">
              <h3 className="text-base font-semibold text-foreground">
                {profile.name}
              </h3>
              <Badge className="normal-case">
                {translate(`panels.teamsPanels.profiles.status.${profile.status}`)}
              </Badge>
              <Badge className="normal-case">
                {translate("panels.teamsPanels.profiles.versionBadge").replace(
                  "{{version}}",
                  String(version.version),
                )}
              </Badge>
            </div>
            <p className="mt-1 break-all text-xs text-muted-foreground">
              {profile.profile_key}
            </p>
          </div>
          <Button disabled={!canEdit || isBusy} size="sm" onClick={onEdit}>
            <PencilIcon aria-hidden="true" size={14} />
            {translate("panels.teamsPanels.profiles.actions.edit")}
          </Button>
        </div>
        {profile.description || config.description ? (
          <p className="mt-2 text-xs leading-5 text-muted-foreground">
            {profile.description ?? config.description}
          </p>
        ) : null}
      </div>

      <dl className="grid gap-2 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 text-xs leading-5 sm:grid-cols-2">
        <SummaryField
          label={translate("panels.teamsPanels.profiles.summary.role")}
          value={
            config.role_prompt?.trim() ||
            translate("panels.teamsPanels.profiles.summary.roleEmpty")
          }
        />
        <SummaryField
          label={translate("panels.teamsPanels.profiles.summary.responsibilities")}
          value={
            responsibilities.length > 0
              ? responsibilities.join(translate("panels.teamsPanels.profiles.summary.listSeparator"))
              : translate("panels.teamsPanels.profiles.summary.responsibilitiesEmpty")
          }
        />
        <SummaryField
          label={translate("panels.teamsPanels.profiles.summary.model")}
          value={model || translate("panels.teamsPanels.profiles.summary.modelUnset")}
        />
        <SummaryField
          label={translate("panels.teamsPanels.profiles.summary.toolPolicy")}
          value={
            (config.tool_policy?.allowlist ?? []).length > 0
              ? (config.tool_policy?.allowlist ?? []).join(", ")
              : translate("panels.teamsPanels.profiles.summary.toolPolicyInherit")
          }
        />
      </dl>

      <p className="text-xs leading-5 text-muted-foreground">
        {translate("panels.teamsPanels.profiles.summary.hint")}
      </p>
    </div>
  );
}

function SummaryField({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0">
      <dt className="font-medium text-muted-foreground">{label}</dt>
      <dd className="mt-0.5 break-words text-foreground">{value}</dd>
    </div>
  );
}
