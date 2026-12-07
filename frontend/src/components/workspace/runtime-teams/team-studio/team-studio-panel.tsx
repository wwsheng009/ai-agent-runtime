import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  createRuntimeTeamRunDraft,
  isRuntimeTeamProductCapabilitySupported,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
} from "@/lib/runtime-api";
import { TeamFormDialog } from "../team-form-dialog";
import { buildTeamStudioDraftRequest } from "./team-studio-draft-request";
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
  type StudioDependency,
  type StudioMember,
  type StudioTask,
} from "./team-studio-model";

type TeamStudioPanelProps = {
  capabilities: RuntimeTeamProductCapabilities;
  /** 从「执行计划」详情页跳转过来时，预绑定该计划（跨面板导流）。 */
  initialPlanId?: string;
  initialPlanRevision?: number | null;
  /** 三步向导的「高级模式」入口会带上向导已填好的目标与名单。 */
  initialGoal?: string;
  initialMembers?: StudioMember[];
  initialTasks?: StudioTask[];
  initialDependencies?: StudioDependency[];
  onCancel: () => void;
  onCreated: (run: RuntimeTeamRun) => void;
};

export function TeamStudioPanel({
  capabilities,
  initialPlanId,
  initialPlanRevision = null,
  initialGoal = "",
  initialMembers,
  initialTasks,
  initialDependencies,
  onCancel,
  onCreated,
}: TeamStudioPanelProps) {
  const { t } = useTranslation("workspace");
  const [goal, setGoal] = useState(initialGoal);
  const [members, setMembers] = useState<StudioMember[]>(
    initialMembers ?? defaultMembers,
  );
  const [tasks, setTasks] = useState<StudioTask[]>(
    initialTasks ?? defaultTasks,
  );
  const [dependencies, setDependencies] = useState<StudioDependency[]>(
    initialDependencies ?? defaultDependencies,
  );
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

    const request = buildTeamStudioDraftRequest({
      goal,
      members,
      tasks,
      dependencies,
      policySettings,
      preferenceSettings,
      planBinding: {
        planId: planBinding.planId,
        planRevision: planBinding.planRevision,
      },
    });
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
    <TeamFormDialog
      eyebrow={t("panels.teamsPanels.studio.eyebrow")}
      hint={t("panels.teamsPanels.studio.description")}
      label={t("panels.teamsPanels.studio.title")}
      size="full"
      title={t("panels.teamsPanels.studio.title")}
      titleId="team-studio-title"
      onClose={onCancel}
    >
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
            initialPlanId={initialPlanId}
            initialPlanRevision={initialPlanRevision}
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
    </TeamFormDialog>
  );
}
