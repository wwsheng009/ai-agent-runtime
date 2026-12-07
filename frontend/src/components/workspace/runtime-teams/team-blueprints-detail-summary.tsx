import { PencilIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import type {
  RuntimeTeamDefinition,
  RuntimeTeamDefinitionVersion,
} from "@/types/runtime";

import type { TeamBlueprintConfig } from "./team-blueprint-editor-state";

type Translate = (key: string) => string;

type TeamBlueprintDetailSummaryProps = {
  canEdit: boolean;
  config: TeamBlueprintConfig;
  definition: RuntimeTeamDefinition;
  error: string | null;
  isBusy: boolean;
  isLegacy?: boolean;
  isStale: boolean;
  revision: RuntimeTeamDefinitionVersion | null;
  translate: Translate;
  onEdit: () => void;
  onReloadLatest: () => void;
};

/**
 * Blueprint 只读概览：列表页只做「看」，任何写操作都通过 onEdit 打开弹层表单。
 * 这一步是「表单弹窗化」改造的关键：右列不再内联整份可编辑表单。
 */
export function TeamBlueprintDetailSummary({
  canEdit,
  config,
  definition,
  error,
  isBusy,
  isLegacy = false,
  isStale,
  revision,
  translate,
  onEdit,
  onReloadLatest,
}: TeamBlueprintDetailSummaryProps) {
  const editingDisabled = !canEdit || isBusy;

  return (
    <div className="space-y-3">
      <div className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0">
            <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
              {translate("panels.teamsPanels.blueprints.detailEyebrow")}
            </div>
            <div className="mt-1 flex flex-wrap items-center gap-2">
              <h3 className="text-base font-semibold text-foreground">
                {definition.name}
              </h3>
              <Badge className="normal-case">
                {translate(
                  `panels.teamsPanels.blueprints.status.${definition.status}`,
                )}
              </Badge>
              <Badge className="normal-case">
                {translate("panels.teamsPanels.blueprints.version").replace(
                  "{{version}}",
                  String(definition.version),
                )}
              </Badge>
            </div>
            <p className="mt-1 break-all text-xs text-muted-foreground">
              {translate("panels.teamsPanels.blueprints.definitionId").replace(
                "{{id}}",
                definition.id,
              )}
            </p>
          </div>
          <div className="flex shrink-0 flex-wrap gap-2">
            {isStale ? (
              <Button
                disabled={isBusy}
                size="sm"
                variant="secondary"
                onClick={onReloadLatest}
              >
                {translate("panels.teamsPanels.blueprints.reloadLatest")}
              </Button>
            ) : null}
            <Button
              disabled={editingDisabled}
              size="sm"
              onClick={onEdit}
            >
              <PencilIcon aria-hidden="true" size={14} />
              {translate("panels.teamsPanels.blueprints.actions.edit")}
            </Button>
          </div>
        </div>
        {!canEdit ? (
          <p
            className="mt-2 text-xs leading-5 text-muted-foreground"
            role="note"
          >
            {translate("panels.teamsPanels.blueprints.updateUnsupported")}
          </p>
        ) : null}
        {revision ? (
          <p className="mt-2 break-all text-xs text-muted-foreground">
            {translate("panels.teamsPanels.blueprints.publishedRevision")
              .replace("{{version}}", String(revision.version))
              .replace("{{hash}}", revision.content_hash ?? "")}
          </p>
        ) : null}
        {error ? (
          <p className="mt-2 text-sm leading-6 text-accent-orange" role="alert">
            {error}
          </p>
        ) : null}
      </div>

      <dl className="grid gap-2 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 text-xs leading-5 sm:grid-cols-2">
        <SummaryField
          label={translate("panels.teamsPanels.blueprints.summary.goal")}
          value={config.goal_template}
        />
        <SummaryField
          label={translate("panels.teamsPanels.blueprints.summary.lead")}
          value={formatProfileRef(config, translate)}
        />
        <SummaryField
          label={translate("panels.teamsPanels.blueprints.summary.members")}
          value={
            config.members.length === 0
              ? translate("panels.teamsPanels.blueprints.summary.membersEmpty")
              : config.members
                  .map(
                    (member) =>
                      `${member.display_name || member.member_key}（${member.profile_ref.profile_key}）`,
                  )
                  .join("、")
          }
        />
        <SummaryField
          label={translate("panels.teamsPanels.blueprints.summary.workflow")}
          value={
            config.workflow_ref?.workflow_key
              ? `${config.workflow_ref.workflow_key} v${config.workflow_ref.version}`
              : translate("panels.teamsPanels.blueprints.summary.workflowNone")
          }
        />
      </dl>
      {isLegacy ? (
        <p
          className="rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground"
          role="note"
        >
          {translate("panels.teamsPanels.blueprints.summary.legacyNotice")}
        </p>
      ) : null}
      <p className="text-xs leading-5 text-muted-foreground">
        {translate("panels.teamsPanels.blueprints.summary.hint")}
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

function formatProfileRef(
  config: TeamBlueprintConfig,
  translate: Translate,
): string {
  const ref = config.lead_profile_ref;
  if (!ref?.profile_key) {
    return translate("panels.teamsPanels.blueprints.summary.leadEmpty");
  }
  return ref.version > 0 ? `${ref.profile_key} v${ref.version}` : ref.profile_key;
}
