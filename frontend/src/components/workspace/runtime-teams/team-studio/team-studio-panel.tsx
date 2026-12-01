import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  createRuntimeTeamRunDraft,
  isRuntimeTeamProductCapabilitySupported,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
} from "@/lib/runtime-api";
import type {
  RuntimeTeamPolicy,
  RuntimeTeamPreferences,
} from "@/types/runtime";

import { TeamStudioDependenciesSection } from "./team-studio-dependencies-section";
import { TeamStudioMembersSection } from "./team-studio-members-section";
import {
  TeamStudioPlanBinding,
  type TeamStudioPlanBindingSelection,
  type TeamStudioPlanBindingStatus,
} from "./team-studio-plan-binding";
import { TeamStudioSettingsSection } from "./team-studio-settings-section";
import { TeamStudioTasksSection } from "./team-studio-tasks-section";
import {
  createIdempotencyKey,
  defaultDependencies,
  defaultMembers,
  defaultPreferenceSettings,
  defaultPolicySettings,
  defaultTasks,
  splitList,
  type StudioDependency,
  type StudioMember,
  type StudioTask,
} from "./team-studio-model";

type TeamStudioPanelProps = {
  capabilities: RuntimeTeamProductCapabilities;
  onCancel: () => void;
  onCreated: (run: RuntimeTeamRun) => void;
};

export function TeamStudioPanel({
  capabilities,
  onCancel,
  onCreated,
}: TeamStudioPanelProps) {
  const { t } = useTranslation("workspace");
  const [goal, setGoal] = useState("");
  const [members, setMembers] = useState<StudioMember[]>(defaultMembers);
  const [tasks, setTasks] = useState<StudioTask[]>(defaultTasks);
  const [dependencies, setDependencies] =
    useState<StudioDependency[]>(defaultDependencies);
  const [policySettings, setPolicySettings] = useState(defaultPolicySettings);
  const [preferenceSettings, setPreferenceSettings] = useState(
    defaultPreferenceSettings,
  );
  const [error, setError] = useState<string | null>(null);
  const [isCreating, setIsCreating] = useState(false);
  const [planBinding, setPlanBinding] =
    useState<TeamStudioPlanBindingSelection>({
      planId: "",
      planRevision: null,
    });
  const [planBindingStatus, setPlanBindingStatus] =
    useState<TeamStudioPlanBindingStatus>({
      loading: false,
      error: null,
    });
  const idempotencyKeysRef = useRef(new Map<string, string>());
  const requestControllerRef = useRef<AbortController | null>(null);

  useEffect(() => {
    return () => {
      requestControllerRef.current?.abort();
      requestControllerRef.current = null;
    };
  }, []);

  const canCreate = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "run_draft_create",
  );

  function validate(): string | null {
    if (!goal.trim()) {
      return t("panels.teamsPanels.studio.validation.goal");
    }
    if (planBindingStatus.loading) {
      return t("panels.teamsPanels.studio.validation.planBindingLoading");
    }
    if (planBinding.planId) {
      if (
        planBindingStatus.error ||
        !Number.isInteger(planBinding.planRevision) ||
        (planBinding.planRevision ?? 0) <= 0
      ) {
        return (
          planBindingStatus.error ??
          t("panels.teamsPanels.studio.validation.planBindingRevision")
        );
      }
    }
    const maxRetries = Number(policySettings.maxRetries);
    if (!Number.isInteger(maxRetries) || maxRetries < 0 || maxRetries > 10) {
      return t("panels.teamsPanels.studio.validation.maxRetries");
    }
    const maxConcurrency = Number(preferenceSettings.maxConcurrency);
    if (
      !Number.isInteger(maxConcurrency) ||
      maxConcurrency < 1 ||
      maxConcurrency > 128
    ) {
      return t("panels.teamsPanels.studio.validation.maxConcurrency");
    }
    const maxWriters = Number(preferenceSettings.maxWriters);
    if (
      !Number.isInteger(maxWriters) ||
      maxWriters < 1 ||
      maxWriters > 128 ||
      maxWriters > maxConcurrency
    ) {
      return t("panels.teamsPanels.studio.validation.maxWriters");
    }
    if (preferenceSettings.tokenBudget.trim()) {
      const tokenBudget = Number(preferenceSettings.tokenBudget);
      if (
        !Number.isInteger(tokenBudget) ||
        tokenBudget < 1 ||
        tokenBudget > 1_000_000_000
      ) {
        return t("panels.teamsPanels.studio.validation.tokenBudget");
      }
    }
    if (preferenceSettings.toolCallBudget.trim()) {
      const toolCallBudget = Number(preferenceSettings.toolCallBudget);
      if (
        !Number.isInteger(toolCallBudget) ||
        toolCallBudget < 1 ||
        toolCallBudget > 1_000_000_000
      ) {
        return t("panels.teamsPanels.studio.validation.toolCallBudget");
      }
    }
    if (preferenceSettings.wallTimeSeconds.trim()) {
      const wallTimeSeconds = Number(preferenceSettings.wallTimeSeconds);
      if (
        !Number.isInteger(wallTimeSeconds) ||
        wallTimeSeconds < 1 ||
        wallTimeSeconds > 1_000_000_000
      ) {
        return t("panels.teamsPanels.studio.validation.wallTimeSeconds");
      }
    }
    if (members.length === 0) {
      return t("panels.teamsPanels.studio.validation.members");
    }
    if (tasks.length === 0) {
      return t("panels.teamsPanels.studio.validation.tasks");
    }

    const memberIDs = new Set<string>();
    for (const member of members) {
      const id = member.id.trim();
      if (!id) {
        return t("panels.teamsPanels.studio.validation.memberId");
      }
      if (memberIDs.has(id)) {
        return t("panels.teamsPanels.studio.validation.duplicateMember", {
          id,
        });
      }
      memberIDs.add(id);
    }

    const taskIDs = new Set<string>();
    for (const task of tasks) {
      const id = task.id.trim();
      if (!id) {
        return t("panels.teamsPanels.studio.validation.taskId");
      }
      if (taskIDs.has(id)) {
        return t("panels.teamsPanels.studio.validation.duplicateTask", { id });
      }
      if (!task.title.trim() && !task.goal.trim()) {
        return t("panels.teamsPanels.studio.validation.taskGoal", { id });
      }
      if (!Number.isInteger(Number(task.priority.trim() || "0"))) {
        return t("panels.teamsPanels.studio.validation.taskPriority", { id });
      }
      if (task.assignee.trim() && !memberIDs.has(task.assignee.trim())) {
        return t("panels.teamsPanels.studio.validation.unknownAssignee", {
          id: task.id.trim(),
          assignee: task.assignee.trim(),
        });
      }
      taskIDs.add(id);
    }

    const dependentsByPrerequisite = new Map<string, string[]>();
    const prerequisiteCountByTask = new Map<string, number>();
    for (const taskID of taskIDs) {
      dependentsByPrerequisite.set(taskID, []);
      prerequisiteCountByTask.set(taskID, 0);
    }

    for (const dependency of dependencies) {
      const taskID = dependency.task_id.trim();
      const dependsOnID = dependency.depends_on_id.trim();
      if (!taskID && !dependsOnID) {
        continue;
      }
      if (!taskID || !dependsOnID) {
        return t("panels.teamsPanels.studio.validation.dependencyPair");
      }
      if (taskID === dependsOnID) {
        return t("panels.teamsPanels.studio.validation.selfDependency", {
          id: taskID,
        });
      }
      if (!taskIDs.has(taskID) || !taskIDs.has(dependsOnID)) {
        return t("panels.teamsPanels.studio.validation.unknownDependency");
      }
      dependentsByPrerequisite.get(dependsOnID)?.push(taskID);
      prerequisiteCountByTask.set(
        taskID,
        (prerequisiteCountByTask.get(taskID) ?? 0) + 1,
      );
    }

    const readyTaskIDs = Array.from(taskIDs).filter(
      (taskID) => prerequisiteCountByTask.get(taskID) === 0,
    );
    let visitedTaskCount = 0;
    for (let index = 0; index < readyTaskIDs.length; index += 1) {
      const taskID = readyTaskIDs[index];
      visitedTaskCount += 1;
      for (const dependentID of dependentsByPrerequisite.get(taskID) ?? []) {
        const remainingPrerequisites =
          (prerequisiteCountByTask.get(dependentID) ?? 0) - 1;
        prerequisiteCountByTask.set(dependentID, remainingPrerequisites);
        if (remainingPrerequisites === 0) {
          readyTaskIDs.push(dependentID);
        }
      }
    }
    if (visitedTaskCount !== taskIDs.size) {
      return t("panels.teamsPanels.studio.validation.dependencyCycle");
    }
    return null;
  }

  async function handleCreate() {
    if (!canCreate || isCreating) {
      return;
    }
    const validationError = validate();
    if (validationError) {
      setError(validationError);
      return;
    }

    const normalizedMembers = members.map((member) => ({
      id: member.id.trim(),
      name: member.name.trim(),
      role: member.role.trim(),
      profile: member.profile.trim(),
      capabilities: splitList(member.capabilities),
      session_id: member.session_id.trim(),
      state: member.state.trim() || "idle",
    }));
    const normalizedTasks = tasks.map((task) => ({
      id: task.id.trim(),
      title: task.title.trim(),
      goal: task.goal.trim(),
      assignee: task.assignee.trim(),
      priority: Number(task.priority.trim() || "0"),
      difficulty: task.difficulty.trim(),
      difficulty_rationale: task.difficulty_rationale.trim(),
      task_type: task.task_type.trim(),
      task_subject: task.task_subject.trim(),
      inputs: splitList(task.inputs),
      read_paths: splitList(task.read_paths),
      write_paths: splitList(task.write_paths),
      deliverables: splitList(task.deliverables),
    }));
    const normalizedDependencies = dependencies
      .map((dependency) => ({
        task_id: dependency.task_id.trim(),
        depends_on: dependency.depends_on_id.trim(),
      }))
      .filter((dependency) => dependency.task_id && dependency.depends_on);
    const policy: RuntimeTeamPolicy = {
      collaboration: {
        mailbox_broadcast_allowed: policySettings.mailboxBroadcastAllowed,
      },
      quality: {
        require_evidence_for_completion:
          policySettings.requireEvidenceForCompletion,
        review_required_for_code_changes:
          policySettings.reviewRequiredForCodeChanges,
        test_required_when_applicable:
          policySettings.testRequiredWhenApplicable,
      },
      failure_handling: {
        max_retries: Number(policySettings.maxRetries),
      },
    };
    const budgetPreferences = {
      token_budget: preferenceSettings.tokenBudget.trim()
        ? Number(preferenceSettings.tokenBudget)
        : undefined,
      tool_call_budget: preferenceSettings.toolCallBudget.trim()
        ? Number(preferenceSettings.toolCallBudget)
        : undefined,
      wall_time_seconds: preferenceSettings.wallTimeSeconds.trim()
        ? Number(preferenceSettings.wallTimeSeconds)
        : undefined,
    };
    const hasBudgetPreference = Object.values(budgetPreferences).some(
      (value) => value !== undefined,
    );
    const preferences: RuntimeTeamPreferences = {
      execution: {
        mode: preferenceSettings.executionMode,
        max_concurrency: Number(preferenceSettings.maxConcurrency),
        max_writers: Number(preferenceSettings.maxWriters),
      },
      planning: {
        planning_depth: preferenceSettings.planningDepth,
      },
      model: {
        reasoning_effort: preferenceSettings.reasoningEffort,
      },
      budget: hasBudgetPreference ? budgetPreferences : undefined,
      output: {
        detail_level: preferenceSettings.outputDetailLevel,
      },
    };
    const request = {
      ...(planBinding.planId && planBinding.planRevision
        ? {
            plan_id: planBinding.planId,
            plan_revision: planBinding.planRevision,
          }
        : {}),
      goal: goal.trim(),
      config: {
        strategy: "manual",
        members: normalizedMembers,
        tasks: normalizedTasks,
        dependencies: normalizedDependencies,
        policy,
        preferences,
      },
    };
    const fingerprint = JSON.stringify(request);

    requestControllerRef.current?.abort();
    const controller = new AbortController();
    requestControllerRef.current = controller;
    setIsCreating(true);
    setError(null);
    let idempotencyKey = idempotencyKeysRef.current.get(fingerprint);
    if (!idempotencyKey) {
      idempotencyKey = createIdempotencyKey();
      idempotencyKeysRef.current.set(fingerprint, idempotencyKey);
    }

    try {
      const response = await createRuntimeTeamRunDraft(request, {
        idempotencyKey,
        signal: controller.signal,
      });
      if (
        controller.signal.aborted ||
        requestControllerRef.current !== controller
      ) {
        return;
      }
      idempotencyKeysRef.current.clear();
      onCreated(response.run);
    } catch (createError) {
      if (
        controller.signal.aborted ||
        requestControllerRef.current !== controller
      ) {
        return;
      }
      setError(
        createError instanceof Error
          ? createError.message
          : t("panels.teamsPanels.studio.createFailed"),
      );
    } finally {
      if (
        !controller.signal.aborted &&
        requestControllerRef.current === controller
      ) {
        setIsCreating(false);
      }
    }
  }

  return (
    <section
      aria-labelledby="team-studio-title"
      className="mb-3 rounded-panel-lg border border-accent-teal/25 bg-accent-teal/5 p-3.5"
    >
      <div className="flex flex-col gap-3 border-b border-border pb-3 sm:flex-row sm:items-start sm:justify-between">
        <div>
          <div className="app-text-10 uppercase tracking-[0.16em] text-accent-teal">
            {t("panels.teamsPanels.studio.eyebrow")}
          </div>
          <h3
            id="team-studio-title"
            className="mt-1 text-base font-semibold text-foreground"
          >
            {t("panels.teamsPanels.studio.title")}
          </h3>
          <p className="mt-1 max-w-3xl text-sm leading-6 text-muted-foreground">
            {t("panels.teamsPanels.studio.description")}
          </p>
        </div>
        <button
          type="button"
          onClick={onCancel}
          className="min-h-11 rounded-control border border-border px-3 py-2 text-xs font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
        >
          {t("panels.teamsPanels.studio.close")}
        </button>
      </div>

      {!canCreate ? (
        <p className="mt-3 rounded-control border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground">
          {t("panels.teamsPanels.studio.unsupported")}
        </p>
      ) : (
        <>
          <div className="mt-3">
            <label className="block text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
              {t("panels.teamsPanels.studio.goal")}
              <input
                value={goal}
                onChange={(event) => setGoal(event.target.value)}
                className="mt-1.5 min-h-11 w-full rounded-control border border-border bg-surface-solid px-3 py-2 text-sm font-normal normal-case tracking-normal text-foreground outline-none transition focus:border-accent-teal/60"
                placeholder={t("panels.teamsPanels.studio.goalPlaceholder")}
              />
            </label>
          </div>

          <TeamStudioPlanBinding
            disabled={isCreating}
            onSelectionChange={setPlanBinding}
            onStatusChange={setPlanBindingStatus}
          />

          <div className="mt-4 grid gap-4 xl:grid-cols-2">
            <TeamStudioMembersSection
              members={members}
              setMembers={setMembers}
            />

            <TeamStudioTasksSection tasks={tasks} setTasks={setTasks} />
          </div>

          <TeamStudioDependenciesSection
            dependencies={dependencies}
            setDependencies={setDependencies}
          />

          <TeamStudioSettingsSection
            policySettings={policySettings}
            setPolicySettings={setPolicySettings}
            preferenceSettings={preferenceSettings}
            setPreferenceSettings={setPreferenceSettings}
          />

          <div className="mt-4 flex flex-col gap-2 border-t border-border pt-3 sm:flex-row sm:items-center sm:justify-between">
            <p className="max-w-3xl text-xs leading-5 text-muted-foreground">
              {t("panels.teamsPanels.studio.serverBoundary")}
            </p>
            <div className="flex flex-wrap items-center gap-2">
              <button
                type="button"
                onClick={onCancel}
                className="min-h-11 rounded-control border border-border px-3 py-2 text-sm font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
              >
                {t("panels.teamsPanels.studio.cancel")}
              </button>
              <button
                type="button"
                onClick={() => void handleCreate()}
                disabled={isCreating}
                className="min-h-11 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-3 py-2 text-sm font-medium text-foreground transition hover:bg-accent-teal/20 disabled:cursor-wait disabled:opacity-60"
              >
                {isCreating
                  ? t("panels.teamsPanels.studio.creating")
                  : t("panels.teamsPanels.studio.create")}
              </button>
            </div>
          </div>
          {error ? (
            <p
              role="alert"
              className="mt-3 rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
            >
              {error}
            </p>
          ) : null}
        </>
      )}
    </section>
  );
}
