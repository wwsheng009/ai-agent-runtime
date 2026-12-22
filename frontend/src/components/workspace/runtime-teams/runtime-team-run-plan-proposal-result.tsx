import { CheckIcon, SparklesIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import type {
  RuntimeTeamRun,
  RuntimeTeamRunPlanProposalResponse,
} from "@/types/runtime";
import { cn } from "@/lib/utils";

import {
  canApplyTeamRunPlanProposal,
  teamRunPlanProposalFindings,
  teamRunPlanProposalStale,
} from "./runtime-team-run-plan-proposal-state";

type RuntimeTeamRunPlanProposalResultProps = {
  applyError: string | null;
  applied: boolean;
  isApplying: boolean;
  onApply: () => void;
  response: RuntimeTeamRunPlanProposalResponse;
  run: RuntimeTeamRun;
};

export function RuntimeTeamRunPlanProposalResult({
  applyError,
  applied,
  isApplying,
  onApply,
  response,
  run,
}: RuntimeTeamRunPlanProposalResultProps) {
  const { t } = useTranslation("workspace");
  const proposal = response.proposal;
  const plan = proposal?.plan_config;
  const provenance = response.provenance ?? proposal?.provenance;
  if (!proposal || !plan || !provenance) {
    return null;
  }
  const findings = teamRunPlanProposalFindings(response);
  const canApply = canApplyTeamRunPlanProposal(response, run);
  const stale = teamRunPlanProposalStale(response, run);
  const modelLabel = [provenance.provider, provenance.model]
    .filter(Boolean)
    .join(" / ");

  return (
    <section
      aria-label={t("panels.teamsPanels.runs.planProposal.resultTitle")}
      className="space-y-2.5 rounded-control border border-border bg-surface-softer px-3 py-2.5"
    >
      <header className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-1.5">
          <Badge className="normal-case text-accent-teal">
            <SparklesIcon aria-hidden="true" size={12} />
            {t("panels.teamsPanels.runs.planProposal.aiBadge")}
          </Badge>
          <Badge
            className={cn(
              "normal-case",
              canApply ? "text-accent-teal" : "text-accent-orange",
            )}
          >
            {t(
              canApply
                ? "panels.teamsPanels.runs.planProposal.ready"
                : stale
                  ? "panels.teamsPanels.runs.planProposal.stale"
                  : "panels.teamsPanels.runs.planProposal.needsFix",
            )}
          </Badge>
        </div>
        {modelLabel ? (
          <span className="break-all text-[11px] text-muted-foreground">
            {modelLabel}
          </span>
        ) : null}
      </header>

      {stale ? (
        <p
          className="rounded-control border border-accent-gold/25 bg-accent-gold/8 px-2.5 py-2 text-xs leading-5 text-muted-foreground"
          role="note"
        >
          {t("panels.teamsPanels.runs.planProposal.staleHint")}
        </p>
      ) : null}
      {!canApply && !stale ? (
        <p
          className="rounded-control border border-accent-orange/25 bg-accent-orange/8 px-2.5 py-2 text-xs leading-5 text-muted-foreground"
          role="note"
        >
          {t("panels.teamsPanels.runs.planProposal.invalidApplyHint")}
        </p>
      ) : null}

      <dl className="grid gap-2 text-xs leading-5 sm:grid-cols-2">
        <ProposalFact
          label={t("panels.teamsPanels.runs.planProposal.providerModel")}
          value={modelLabel || "—"}
        />
        <ProposalFact
          label={t("panels.teamsPanels.runs.planProposal.reasoning")}
          value={provenance.reasoning_effort || "—"}
        />
        <ProposalFact
          label={t("panels.teamsPanels.runs.planProposal.baseVersion")}
          value={String(response.base_run_version)}
        />
        <ProposalFact
          label={t("panels.teamsPanels.runs.planProposal.taskGraph")}
          value={t("panels.teamsPanels.runs.planProposal.taskCounts", {
            tasks: plan.tasks?.length ?? 0,
            gates: plan.gates?.length ?? 0,
            roles: plan.role_assignments?.length ?? 0,
          })}
        />
        <ProposalFact
          label={t("panels.teamsPanels.runs.planProposal.contentHash")}
          value={proposal.content_hash}
        />
      </dl>

      {proposal.rationale && proposal.rationale.length > 0 ? (
        <ProposalList
          items={proposal.rationale}
          title={t("panels.teamsPanels.runs.planProposal.rationale")}
        />
      ) : null}
      {proposal.questions && proposal.questions.length > 0 ? (
        <ProposalList
          items={proposal.questions}
          title={t("panels.teamsPanels.runs.planProposal.questions")}
        />
      ) : null}
      {findings.length > 0 ? (
        <div>
          <h5 className="text-xs font-semibold text-foreground">
            {t("panels.teamsPanels.runs.planProposal.findings")}
          </h5>
          <ul className="mt-1 space-y-1">
            {findings.map((finding, index) => (
              <li
                key={`${finding.path}:${finding.code}:${index}`}
                className="rounded-control border border-border bg-surface-solid px-2.5 py-1.5 text-xs leading-5"
              >
                <div className="flex flex-wrap items-center gap-1.5">
                  <Badge>{finding.severity}</Badge>
                  <span className="font-mono text-[10px] text-muted-foreground">
                    {finding.path} · {finding.code}
                  </span>
                </div>
                <p className="mt-0.5 break-words text-muted-foreground">
                  {finding.message}
                </p>
              </li>
            ))}
          </ul>
        </div>
      ) : null}

      {applyError ? (
        <p
          className="rounded-control border border-accent-red/25 bg-accent-red/8 px-2.5 py-2 text-xs leading-5 text-muted-foreground"
          role="alert"
        >
          {applyError}
        </p>
      ) : null}
      {applied ? (
        <p
          className="rounded-control border border-accent-teal/25 bg-accent-teal/8 px-2.5 py-2 text-xs leading-5 text-muted-foreground"
          role="status"
        >
          {t("panels.teamsPanels.runs.planProposal.appliedNotice")}
        </p>
      ) : null}

      <Button
        disabled={!canApply || isApplying}
        size="sm"
        type="button"
        onClick={onApply}
      >
        <CheckIcon aria-hidden="true" size={14} />
        {t(
          isApplying
            ? "panels.teamsPanels.runs.planProposal.applying"
            : "panels.teamsPanels.runs.planProposal.apply",
        )}
      </Button>
    </section>
  );
}

function ProposalFact({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0">
      <dt className="text-[11px] text-muted-foreground">{label}</dt>
      <dd className="break-all font-mono text-[11px] text-foreground">
        {value}
      </dd>
    </div>
  );
}

function ProposalList({ items, title }: { items: string[]; title: string }) {
  return (
    <div>
      <h5 className="text-xs font-semibold text-foreground">{title}</h5>
      <ul className="mt-1 list-disc space-y-0.5 pl-4 text-xs leading-5 text-muted-foreground">
        {items.map((item, index) => (
          <li key={`${item}:${index}`} className="break-words">
            {item}
          </li>
        ))}
      </ul>
    </div>
  );
}
