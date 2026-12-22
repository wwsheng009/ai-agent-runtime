import { SparklesIcon } from "lucide-react";
import { useCallback, useMemo } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { cn } from "@/lib/utils";
import type { RuntimeTeamTemplateComposeResponse } from "@/types/runtime";

import {
  canApplyTeamComposerResponse,
  teamComposerProposalConfig,
} from "./team-template-composer-state";
import {
  templateFindingMessage,
  templateSeverityLabel,
} from "./team-template-finding-labels";
import type { TeamTemplateValidationFinding } from "./team-template-editor-state";

type ComposerTranslate = (key: string, fallback?: string) => string;

type TeamTemplateComposerResultProps = {
  response: RuntimeTeamTemplateComposeResponse;
};

export function TeamTemplateComposerResult({
  response,
}: TeamTemplateComposerResultProps) {
  const { t } = useTranslation("workspace");
  const translate: ComposerTranslate = useCallback(
    (key, fallback) =>
      String(t(key as never, { defaultValue: fallback } as never)),
    [t],
  );
  const config = useMemo(
    () => teamComposerProposalConfig(response),
    [response],
  );
  const canApply = canApplyTeamComposerResponse(response);
  const proposal = response.proposal;
  const findings = response.findings ?? [];
  const modelFindings = proposal?.findings ?? [];
  const risks = proposal?.risks ?? [];
  const gaps = proposal?.gaps ?? [];
  const suggestions = proposal?.role_suggestions ?? [];
  const hasTemplate = Boolean(
    config.template_key ||
      config.name ||
      config.description ||
      config.goal_template ||
      config.members.length > 0,
  );
  const provider = response.provenance?.provider || proposal?.provenance?.provider;
  const model = response.provenance?.model || proposal?.provenance?.model;
  const modelLabel = [provider, model].filter(Boolean).join(" / ");
  const leadLabel =
    config.lead.name.trim() ||
    translate("panels.teamsPanels.templates.composer.result.leadEmpty");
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
  const workflowLabel = embeddedWorkflow
    ? translate("panels.teamsPanels.templates.composer.result.workflowValue").replace(
        "{{key}}",
        embeddedWorkflowKey,
      )
    : translate("panels.teamsPanels.templates.composer.result.workflowNone");
  const limitsLabel = translate(
    "panels.teamsPanels.templates.composer.result.limitsValue",
  )
    .replace("{{teammates}}", String(config.limits.max_teammates))
    .replace("{{tasks}}", String(config.limits.max_tasks))
    .replace("{{replan}}", String(config.limits.max_replan_cycles));
  const contentHash = proposal?.content_hash ?? "";
  const showAdvisoryNote = suggestions.length > 0 || risks.length > 0 || gaps.length > 0;

  return (
    <section
      aria-label={translate("panels.teamsPanels.templates.composer.result.title")}
      className="space-y-3 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3"
    >
      <header className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <Badge className="normal-case text-accent-teal">
              <SparklesIcon aria-hidden="true" size={12} />
              {translate("panels.teamsPanels.templates.composer.result.aiBadge")}
            </Badge>
            <Badge
              className={cn(
                "normal-case",
                canApply ? "text-accent-teal" : "text-accent-orange",
              )}
            >
              {translate(
                canApply
                  ? "panels.teamsPanels.templates.composer.result.ready"
                  : "panels.teamsPanels.templates.composer.result.needsFix",
              )}
            </Badge>
          </div>
          <h3 className="mt-1.5 break-words text-sm font-semibold text-foreground">
            {config.name ||
              translate("panels.teamsPanels.templates.composer.result.fallbackName")}
          </h3>
          {modelLabel ? (
            <p className="mt-0.5 break-all text-[11px] text-muted-foreground">
              {translate("panels.teamsPanels.templates.composer.result.model")}:{" "}
              {modelLabel}
            </p>
          ) : null}
        </div>
      </header>

      {config.description ? (
        <p className="text-xs leading-5 text-muted-foreground">
          {config.description}
        </p>
      ) : null}

      {!canApply ? (
        <p
          className="rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground"
          role="note"
        >
          {translate(
            "panels.teamsPanels.templates.composer.result.invalidApplyHint",
          )}
        </p>
      ) : null}

      {hasTemplate ? (
        <dl className="grid gap-2 rounded-card border border-border bg-surface-solid px-3 py-2.5 text-xs leading-5 sm:grid-cols-2">
          <SummaryField
            label={translate(
              "panels.teamsPanels.templates.composer.result.templateKey",
            )}
            value={
              config.template_key ||
              translate("panels.teamsPanels.templates.composer.result.templateKeyEmpty")
            }
          />
          <SummaryField
            label={translate("panels.teamsPanels.templates.composer.result.lead")}
            value={leadLabel}
          />
          <SummaryField
            label={translate("panels.teamsPanels.templates.composer.result.workflow")}
            value={workflowLabel}
          />
          <SummaryField
            label={translate("panels.teamsPanels.templates.composer.result.limits")}
            value={limitsLabel}
          />
          <div className="min-w-0 sm:col-span-2">
            <dt className="font-medium text-muted-foreground">
              {translate("panels.teamsPanels.templates.composer.result.members")}
            </dt>
            <dd className="mt-1">
              {config.members.length === 0 ? (
                <span className="text-muted-foreground">
                  {translate(
                    "panels.teamsPanels.templates.composer.result.membersEmpty",
                  )}
                </span>
              ) : (
                <ul className="space-y-1">
                  {config.members.map((member, index) => {
                    const meta = translate(
                      "panels.teamsPanels.templates.composer.result.memberMeta",
                    )
                      .replace("{{memberKey}}", member.member_key)
                      .replace("{{roleName}}", member.role.name)
                      .replace("{{capacity}}", String(member.capacity));
                    return (
                      <li
                        key={`${member.member_key}:${index}`}
                        className="break-words"
                      >
                        <span className="font-medium text-foreground">
                          {member.display_name || member.member_key}
                        </span>
                        <span className="text-muted-foreground"> · {meta}</span>
                      </li>
                    );
                  })}
                </ul>
              )}
            </dd>
          </div>
          {contentHash ? (
            <SummaryField
              className="sm:col-span-2"
              label={translate(
                "panels.teamsPanels.templates.composer.result.contentHash",
              )}
              value={contentHash}
              mono
            />
          ) : null}
        </dl>
      ) : null}

      {suggestions.length > 0 ? (
        <section
          aria-label={translate(
            "panels.teamsPanels.templates.composer.result.suggestions",
          )}
          className="space-y-1.5"
        >
          <h4 className="text-xs font-semibold text-foreground">
            {translate("panels.teamsPanels.templates.composer.result.suggestions")}
          </h4>
          <ul className="space-y-1.5">
            {suggestions.map((suggestion, index) => (
              <li
                key={`${suggestion.member_key}:${index}`}
                className="rounded-card border border-border bg-surface-solid px-2.5 py-2 text-xs leading-5"
              >
                <p className="break-words text-foreground">
                  <span className="font-medium">
                    {suggestion.display_name || suggestion.member_key}
                  </span>
                  <span className="text-muted-foreground">
                    {" "}
                    · {suggestion.member_key} · {suggestion.role}
                  </span>
                </p>
                {suggestion.rationale ? (
                  <p className="mt-0.5 break-words text-muted-foreground">
                    {translate(
                      "panels.teamsPanels.templates.composer.result.suggestionRationale",
                    ).replace("{{rationale}}", suggestion.rationale)}
                  </p>
                ) : null}
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      <ComposerFindingList
        title={translate("panels.teamsPanels.templates.composer.result.findings")}
        findings={[...findings, ...modelFindings]}
        translate={translate}
      />
      <ComposerFindingList
        title={translate("panels.teamsPanels.templates.composer.result.risks")}
        findings={risks}
        translate={translate}
      />
      <ComposerFindingList
        title={translate("panels.teamsPanels.templates.composer.result.gaps")}
        findings={gaps}
        translate={translate}
      />

      {showAdvisoryNote ? (
        <p className="text-[11px] leading-5 text-muted-foreground">
          {translate("panels.teamsPanels.templates.composer.result.advisoryNote")}
        </p>
      ) : null}
    </section>
  );
}

function SummaryField({
  className,
  label,
  mono = false,
  value,
}: {
  className?: string;
  label: string;
  mono?: boolean;
  value: string;
}) {
  return (
    <div className={cn("min-w-0", className)}>
      <dt className="font-medium text-muted-foreground">{label}</dt>
      <dd
        className={cn(
          "mt-0.5 break-words text-foreground",
          mono && "break-all font-mono text-[11px]",
        )}
      >
        {value}
      </dd>
    </div>
  );
}

function ComposerFindingList({
  findings,
  title,
  translate,
}: {
  findings: readonly TeamTemplateValidationFinding[];
  title: string;
  translate: ComposerTranslate;
}) {
  if (findings.length === 0) {
    return null;
  }
  return (
    <section aria-label={title} className="space-y-1.5">
      <h4 className="text-xs font-semibold text-foreground">{title}</h4>
      <ul className="space-y-1.5">
        {findings.map((finding, index) => (
          <li
            key={`${finding.path}:${finding.code}:${finding.severity}:${index}`}
            className="flex flex-wrap items-start gap-x-2 gap-y-1 rounded-card border border-border bg-surface-solid px-2.5 py-2 text-xs leading-5 text-muted-foreground"
          >
            <Badge
              className={cn(
                "normal-case",
                (finding.severity === "error" ||
                  finding.severity === "blocker") &&
                  "text-accent-orange",
              )}
            >
              {templateSeverityLabel(finding.severity, translate)}
            </Badge>
            {finding.path ? (
              <span className="break-all font-mono text-foreground">
                {finding.path}
              </span>
            ) : null}
            {finding.code ? (
              <code className="break-all font-mono">{finding.code}</code>
            ) : null}
            <span className="min-w-0 flex-1 basis-full break-words sm:basis-auto">
              {templateFindingMessage(finding, translate)}
            </span>
          </li>
        ))}
      </ul>
    </section>
  );
}
