import { RefreshCcwIcon, SparklesIcon } from "lucide-react";
import { useEffect, useId, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { proposeRuntimeTeamRunPlan } from "@/lib/runtime-api";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import type {
  RuntimeTeamPlanConfig,
  RuntimeTeamRun,
  RuntimeTeamRunPlanProposalResponse,
} from "@/types/runtime";
import { cn } from "@/lib/utils";

import { TeamDisclosure } from "./team-disclosure";
import { TeamFormField } from "./team-form-fields";
import { RuntimeTeamRunPlanProposalResult } from "./runtime-team-run-plan-proposal-result";
import {
  buildTeamRunPlanProposalRequest,
  canApplyTeamRunPlanProposal,
  teamRunPlanProposalConfig,
  teamRunPlanProposalInstructionLimit,
  validateTeamRunPlanProposalInstruction,
} from "./runtime-team-run-plan-proposal-state";

type RuntimeTeamRunPlanProposalProps = {
  applyError: string | null;
  isApplying: boolean;
  onApply: (
    plan: RuntimeTeamPlanConfig,
    proposalHash: string,
  ) => Promise<boolean>;
  run: RuntimeTeamRun;
};

const reasoningOptions = [
  { value: "", key: "default" },
  { value: "low", key: "low" },
  { value: "medium", key: "medium" },
  { value: "high", key: "high" },
  { value: "max", key: "max" },
] as const;

export function RuntimeTeamRunPlanProposal({
  applyError,
  isApplying,
  onApply,
  run,
}: RuntimeTeamRunPlanProposalProps) {
  const { t } = useTranslation("workspace");
  const instructionId = useId();
  const instructionHelpId = `${instructionId}-help`;
  const instructionCounterId = `${instructionId}-counter`;
  const instructionErrorId = `${instructionId}-error`;
  const providerId = useId();
  const modelId = useId();
  const reasoningId = useId();
  const controllerRef = useRef<AbortController | null>(null);
  const sequenceRef = useRef(0);
  const runRef = useRef(run);
  runRef.current = run;

  const [open, setOpen] = useState(false);
  const [instruction, setInstruction] = useState("");
  const [instructionError, setInstructionError] = useState(false);
  const [provider, setProvider] = useState("");
  const [model, setModel] = useState("");
  const [reasoningEffort, setReasoningEffort] = useState("");
  const [isGenerating, setIsGenerating] = useState(false);
  const [response, setResponse] =
    useState<RuntimeTeamRunPlanProposalResponse | null>(null);
  const [requestError, setRequestError] = useState<string | null>(null);
  const [announcement, setAnnouncement] = useState("");
  const [applied, setApplied] = useState(false);

  useEffect(() => {
    return () => {
      sequenceRef.current += 1;
      controllerRef.current?.abort();
      controllerRef.current = null;
    };
  }, []);

  useEffect(() => {
    sequenceRef.current += 1;
    controllerRef.current?.abort();
    controllerRef.current = null;
    setIsGenerating(false);
    setResponse(null);
    setRequestError(null);
    setAnnouncement("");
    setApplied(false);
  }, [run.id]);

  const instructionLength = Array.from(instruction.trim()).length;

  async function generateProposal() {
    if (isGenerating) return;
    if (validateTeamRunPlanProposalInstruction(instruction)) {
      setInstructionError(true);
      return;
    }
    setInstructionError(false);
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    const sequence = sequenceRef.current + 1;
    sequenceRef.current = sequence;
    const requestedRun = runRef.current;
    setIsGenerating(true);
    setRequestError(null);
    setAnnouncement("");
    setApplied(false);
    try {
      const next = await proposeRuntimeTeamRunPlan(
        requestedRun.id,
        buildTeamRunPlanProposalRequest({
          expectedVersion: requestedRun.version,
          instruction,
          provider,
          model,
          reasoningEffort,
        }),
        { signal: controller.signal },
      );
      if (
        controller.signal.aborted ||
        sequenceRef.current !== sequence ||
        runRef.current.id !== requestedRun.id
      ) {
        return;
      }
      setResponse(next);
      setAnnouncement(
        t("panels.teamsPanels.runs.planProposal.generatedAnnouncement"),
      );
    } catch (error) {
      if (
        controller.signal.aborted ||
        sequenceRef.current !== sequence ||
        runRef.current.id !== requestedRun.id
      ) {
        return;
      }
      setRequestError(
        t("panels.teamsPanels.runs.planProposal.generateFailed", {
          error:
            error instanceof Error
              ? error.message
              : t("panels.teamsPanels.runs.controlFailedUnknown"),
        }),
      );
    } finally {
      if (sequenceRef.current === sequence) {
        setIsGenerating(false);
        if (controllerRef.current === controller) {
          controllerRef.current = null;
        }
      }
    }
  }

  async function applyProposal() {
    if (
      !response ||
      !canApplyTeamRunPlanProposal(response, runRef.current) ||
      isApplying
    ) {
      return;
    }
    const config = teamRunPlanProposalConfig(response);
    const proposalHash = response.proposal?.content_hash?.trim() ?? "";
    if (!config || !proposalHash) {
      setRequestError(
        t("panels.teamsPanels.runs.planProposal.missingCanonical"),
      );
      return;
    }
    const appliedOk = await onApply(config, proposalHash);
    if (appliedOk) {
      setApplied(true);
    }
  }

  return (
    <div className="mt-3 rounded-control border border-border bg-surface-solid px-3 py-2.5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-1.5">
            <SparklesIcon
              aria-hidden="true"
              className="text-accent-teal"
              size={14}
            />
            <span className="text-xs font-semibold text-foreground">
              {t("panels.teamsPanels.runs.planProposal.title")}
            </span>
            <Badge className="normal-case text-accent-teal">
              {t("panels.teamsPanels.runs.planProposal.readOnlyBadge")}
            </Badge>
          </div>
          <p className="mt-1 text-[11px] leading-5 text-muted-foreground">
            {t("panels.teamsPanels.runs.planProposal.boundary")}
          </p>
        </div>
        <Button
          disabled={isGenerating}
          size="sm"
          type="button"
          variant="secondary"
          onClick={() => setOpen((current) => !current)}
        >
          {open
            ? t("panels.teamsPanels.runs.planProposal.close")
            : t("panels.teamsPanels.runs.planProposal.open")}
        </Button>
      </div>

      {open ? (
        <div className="mt-3 space-y-3 border-t border-border pt-3">
          <div className="space-y-1.5">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <label
                className="text-xs font-medium text-foreground"
                htmlFor={instructionId}
              >
                {t("panels.teamsPanels.runs.planProposal.instructionLabel")}
              </label>
              <span
                className={cn(
                  "text-[11px] tabular-nums text-muted-foreground",
                  instructionError && "text-accent-orange",
                )}
                id={instructionCounterId}
              >
                {t("panels.teamsPanels.runs.planProposal.instructionCount", {
                  count: instructionLength,
                  limit: teamRunPlanProposalInstructionLimit,
                })}
              </span>
            </div>
            <Textarea
              aria-describedby={[
                instructionHelpId,
                instructionCounterId,
                instructionError ? instructionErrorId : null,
              ]
                .filter(Boolean)
                .join(" ")}
              aria-invalid={instructionError ? true : undefined}
              disabled={isGenerating}
              id={instructionId}
              rows={3}
              value={instruction}
              onChange={(event) => {
                const next = event.target.value;
                setInstruction(next);
                if (instructionError) {
                  setInstructionError(
                    Boolean(validateTeamRunPlanProposalInstruction(next)),
                  );
                }
              }}
            />
            <p
              className="text-[11px] leading-5 text-muted-foreground"
              id={instructionHelpId}
            >
              {t("panels.teamsPanels.runs.planProposal.instructionHelp")}
            </p>
            {instructionError ? (
              <p
                className="text-xs leading-5 text-accent-orange"
                id={instructionErrorId}
                role="alert"
              >
                {t("panels.teamsPanels.runs.planProposal.instructionTooLong", {
                  limit: teamRunPlanProposalInstructionLimit,
                })}
              </p>
            ) : null}
          </div>

          <TeamDisclosure
            hint={t("panels.teamsPanels.runs.planProposal.modelSettingsHint")}
            summary={t("panels.teamsPanels.runs.planProposal.modelSettings")}
          >
            <div className="grid gap-3 md:grid-cols-2">
              <TeamFormField
                description={t(
                  "panels.teamsPanels.runs.planProposal.providerDescription",
                )}
                id={providerId}
                label={t("panels.teamsPanels.runs.planProposal.provider")}
              >
                <Input
                  aria-describedby={`${providerId}-description`}
                  disabled={isGenerating}
                  id={providerId}
                  value={provider}
                  onChange={(event) => setProvider(event.target.value)}
                />
              </TeamFormField>
              <TeamFormField
                description={t(
                  "panels.teamsPanels.runs.planProposal.modelDescription",
                )}
                id={modelId}
                label={t("panels.teamsPanels.runs.planProposal.model")}
              >
                <Input
                  aria-describedby={`${modelId}-description`}
                  disabled={isGenerating}
                  id={modelId}
                  value={model}
                  onChange={(event) => setModel(event.target.value)}
                />
              </TeamFormField>
              <TeamFormField
                description={t(
                  "panels.teamsPanels.runs.planProposal.reasoningDescription",
                )}
                id={reasoningId}
                label={t("panels.teamsPanels.runs.planProposal.reasoning")}
              >
                <select
                  aria-describedby={`${reasoningId}-description`}
                  className="min-h-11 w-full rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm text-foreground outline-none focus:border-accent-teal/60"
                  disabled={isGenerating}
                  id={reasoningId}
                  value={reasoningEffort}
                  onChange={(event) => setReasoningEffort(event.target.value)}
                >
                  {reasoningOptions.map((option) => (
                    <option key={option.key} value={option.value}>
                      {t(
                        `panels.teamsPanels.runs.planProposal.reasoningOptions.${option.key}`,
                      )}
                    </option>
                  ))}
                </select>
              </TeamFormField>
            </div>
          </TeamDisclosure>

          <div className="flex flex-wrap items-center gap-2">
            <Button
              disabled={isGenerating}
              size="sm"
              type="button"
              onClick={() => void generateProposal()}
            >
              {isGenerating ? (
                <RefreshCcwIcon
                  aria-hidden="true"
                  className="animate-spin"
                  size={14}
                />
              ) : (
                <SparklesIcon aria-hidden="true" size={14} />
              )}
              {t(
                isGenerating
                  ? "panels.teamsPanels.runs.planProposal.generating"
                  : response
                    ? "panels.teamsPanels.runs.planProposal.regenerate"
                    : "panels.teamsPanels.runs.planProposal.generate",
              )}
            </Button>
            {requestError ? (
              <p
                className="min-w-0 flex-1 break-words text-xs leading-5 text-accent-orange"
                role="alert"
              >
                {requestError}
              </p>
            ) : null}
          </div>

          {response ? (
            <RuntimeTeamRunPlanProposalResult
              applyError={applyError}
              applied={applied}
              isApplying={isApplying}
              onApply={() => void applyProposal()}
              response={response}
              run={run}
            />
          ) : null}

          {announcement ? (
            <p
              aria-live="polite"
              className="text-xs leading-5 text-muted-foreground"
              role="status"
            >
              {announcement}
            </p>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
