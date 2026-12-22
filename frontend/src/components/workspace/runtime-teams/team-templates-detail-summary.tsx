import { PencilIcon, SparklesIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import type {
  RuntimeTeamTemplate,
  RuntimeTeamTemplateVersion,
} from "@/types/runtime";

import type { TeamTemplateConfig } from "./team-template-editor-state";

type Translate = (key: string) => string;

type TeamTemplateDetailSummaryProps = {
  canEdit: boolean;
  canCompose?: boolean;
  config: TeamTemplateConfig;
  definition: RuntimeTeamTemplate;
  error: string | null;
  isBusy: boolean;
  isLegacy?: boolean;
  isStale: boolean;
  revision: RuntimeTeamTemplateVersion | null;
  translate: Translate;
  onCompose?: () => void;
  onEdit: () => void;
  onReloadLatest: () => void;
};

/**
 * Template 只读概览：列表页只做「看」，任何写操作都通过 onEdit 打开弹层表单。
 * 这一步是「表单弹窗化」改造的关键：右列不再内联整份可编辑表单。
 */
export function TeamTemplateDetailSummary({
  canEdit,
  canCompose = false,
  config,
  definition,
  error,
  isBusy,
  isLegacy = false,
  isStale,
  revision,
  translate,
  onCompose,
  onEdit,
  onReloadLatest,
}: TeamTemplateDetailSummaryProps) {
  const editingDisabled = !canEdit || isBusy;
  const canOpenComposer = Boolean(canCompose && canEdit && onCompose);
  const embeddedWorkflow =
    config.workflow &&
    typeof config.workflow === "object" &&
    !Array.isArray(config.workflow)
      ? (config.workflow as Record<string, unknown>)
      : null;
  const embeddedWorkflowKey =
    typeof embeddedWorkflow?.workflow_key === "string" &&
    embeddedWorkflow.workflow_key.trim()
      ? embeddedWorkflow.workflow_key.trim()
      : config.template_key;

  return (
    <div className="space-y-3">
      <div className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0">
            <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
              {translate("panels.teamsPanels.templates.detailEyebrow")}
            </div>
            <div className="mt-1 flex flex-wrap items-center gap-2">
              <h3 className="text-base font-semibold text-foreground">
                {definition.name}
              </h3>
              <Badge className="normal-case">
                {translate(
                  `panels.teamsPanels.templates.status.${definition.status}`,
                )}
              </Badge>
              <Badge className="normal-case">
                {translate("panels.teamsPanels.templates.version").replace(
                  "{{version}}",
                  String(definition.version),
                )}
              </Badge>
            </div>
            <p className="mt-1 break-all text-xs text-muted-foreground">
              {translate("panels.teamsPanels.templates.definitionId").replace(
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
                {translate("panels.teamsPanels.templates.reloadLatest")}
              </Button>
            ) : null}
            {canOpenComposer ? (
              <Button
                disabled={isBusy}
                size="sm"
                variant="secondary"
                onClick={onCompose}
              >
                <SparklesIcon aria-hidden="true" size={14} />
                {translate("panels.teamsPanels.templates.actions.compose")}
              </Button>
            ) : null}
            <Button
              disabled={editingDisabled}
              size="sm"
              onClick={onEdit}
            >
              <PencilIcon aria-hidden="true" size={14} />
              {translate("panels.teamsPanels.templates.actions.edit")}
            </Button>
          </div>
        </div>
        {!canEdit ? (
          <p
            className="mt-2 text-xs leading-5 text-muted-foreground"
            role="note"
          >
            {translate("panels.teamsPanels.templates.updateUnsupported")}
          </p>
        ) : null}
        {revision ? (
          <p className="mt-2 break-all text-xs text-muted-foreground">
            {translate("panels.teamsPanels.templates.publishedRevision")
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
          label={translate("panels.teamsPanels.templates.summary.goal")}
          value={config.goal_template}
        />
        <SummaryField
          label={translate("panels.teamsPanels.templates.summary.lead")}
          value={
            config.lead.name.trim() ||
            translate("panels.teamsPanels.templates.summary.leadEmpty")
          }
        />
        <SummaryField
          label={translate("panels.teamsPanels.templates.summary.members")}
          value={
            config.members.length === 0
              ? translate("panels.teamsPanels.templates.summary.membersEmpty")
              : config.members
                  .map(
                    (member) =>
                      `${member.display_name || member.member_key}（${member.role.name}）`,
                  )
                  .join("、")
          }
        />
        <SummaryField
          label={translate("panels.teamsPanels.templates.summary.workflow")}
          value={
            embeddedWorkflow
              ? embeddedWorkflowKey
              : translate("panels.teamsPanels.templates.summary.workflowNone")
          }
        />
      </dl>
      {isLegacy ? (
        <p
          className="rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground"
          role="note"
        >
          {translate("panels.teamsPanels.templates.summary.legacyNotice")}
        </p>
      ) : null}
      <p className="text-xs leading-5 text-muted-foreground">
        {translate("panels.teamsPanels.templates.summary.hint")}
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
