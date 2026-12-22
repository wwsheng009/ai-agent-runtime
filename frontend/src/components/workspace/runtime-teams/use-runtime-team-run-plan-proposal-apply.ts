import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  RuntimeApiError,
  updateRuntimeTeamRunPlan,
} from "@/lib/runtime-api";
import type {
  RuntimeTeamPlanConfig,
  RuntimeTeamRun,
  RuntimeTeamRunPlanResponse,
} from "@/types/runtime";

type UseRuntimeTeamRunPlanProposalApplyOptions = {
  canApply: boolean;
  disabled: boolean;
  onApplied: (response: RuntimeTeamRunPlanResponse) => void;
  onApplyStarted?: () => void;
  onRefreshRun: () => Promise<RuntimeTeamRun | null> | void;
  run: RuntimeTeamRun;
};

export function useRuntimeTeamRunPlanProposalApply({
  canApply,
  disabled,
  onApplied,
  onApplyStarted,
  onRefreshRun,
  run,
}: UseRuntimeTeamRunPlanProposalApplyOptions) {
  const { t } = useTranslation("workspace");
  const [isApplying, setIsApplying] = useState(false);
  const [applyError, setApplyError] = useState<string | null>(null);
  const controllerRef = useRef<AbortController | null>(null);
  const runRef = useRef(run);
  runRef.current = run;
  const callbacksRef = useRef({ onApplied, onApplyStarted, onRefreshRun });
  callbacksRef.current = { onApplied, onApplyStarted, onRefreshRun };
  const tRef = useRef(t);
  tRef.current = t;

  useEffect(() => {
    setApplyError(null);
  }, [run.id]);

  useEffect(() => {
    return () => {
      controllerRef.current?.abort();
      controllerRef.current = null;
    };
  }, []);

  const applyProposal = useCallback(
    async (
      proposalPlan: RuntimeTeamPlanConfig,
      proposalHash: string,
    ): Promise<boolean> => {
      if (!canApply || disabled || isApplying) {
        return false;
      }
      const requestedRun = runRef.current;
      callbacksRef.current.onApplyStarted?.();
      controllerRef.current?.abort();
      const controller = new AbortController();
      controllerRef.current = controller;
      setIsApplying(true);
      setApplyError(null);
      try {
        const response = await updateRuntimeTeamRunPlan(
          requestedRun.id,
          {
            expected_version: requestedRun.version,
            plan: proposalPlan,
            proposal_hash: proposalHash,
          },
          { signal: controller.signal },
        );
        if (
          controller.signal.aborted ||
          controllerRef.current !== controller ||
          runRef.current.id !== requestedRun.id
        ) {
          return false;
        }
        if (response.run?.id !== requestedRun.id) {
          setApplyError(
            tRef.current("panels.teamsPanels.runs.planInvalidResponse"),
          );
          return false;
        }
        callbacksRef.current.onApplied(response);
        return true;
      } catch (applyFailure) {
        if (
          controller.signal.aborted ||
          controllerRef.current !== controller ||
          runRef.current.id !== requestedRun.id
        ) {
          return false;
        }
        if (
          applyFailure instanceof RuntimeApiError &&
          applyFailure.status === 409
        ) {
          setApplyError(
            tRef.current("panels.teamsPanels.runs.planVersionConflict"),
          );
          await callbacksRef.current.onRefreshRun();
        } else {
          setApplyError(
            tRef.current("panels.teamsPanels.runs.planProposal.applyFailed", {
              error:
                applyFailure instanceof Error
                  ? applyFailure.message
                  : tRef.current(
                      "panels.teamsPanels.runs.controlFailedUnknown",
                    ),
            }),
          );
        }
        return false;
      } finally {
        setIsApplying(false);
        if (controllerRef.current === controller) {
          controllerRef.current = null;
        }
      }
    },
    [canApply, disabled, isApplying],
  );

  return { applyError, applyProposal, isApplying };
}
