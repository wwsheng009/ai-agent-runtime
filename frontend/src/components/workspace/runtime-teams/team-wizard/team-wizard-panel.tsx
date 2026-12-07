import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  createRuntimeSession,
  createRuntimeTeamRunDraft,
  deleteRuntimeSession,
  isRuntimeTeamProductCapabilitySupported,
  type RuntimeCreateSessionResponse,
  type RuntimeTeamProductCapabilities,
  type RuntimeTeamRun,
} from "@/lib/runtime-api";
import { cn } from "@/lib/utils";

import { TeamFormDialog } from "../team-form-dialog";
import { buildTeamStudioDraftRequest } from "../team-studio/team-studio-draft-request";
import {
  createIdempotencyKey,
  defaultPolicySettings,
  defaultPreferenceSettings,
  type StudioDependency,
  type StudioMember,
  type StudioTask,
} from "../team-studio/team-studio-model";
import { TeamWizardMemberCards } from "./team-wizard-member-cards";
import { TeamWizardTaskCards } from "./team-wizard-task-cards";
import {
  buildSequentialDependencies,
  buildTeamWizardMembers,
  buildTeamWizardTasks,
  defaultTeamWizardTemplateKey,
  findTeamWizardTemplate,
  teamWizardTemplates,
  type TeamWizardTemplateKey,
} from "./team-wizard-templates";

// 三步向导：先选场景 + 写目标 → 再确认队友 → 最后就地调整任务，然后创建。面向「不知道先填什么」的用户；完整字段编辑退到「高级模式」。

export type TeamWizardSeed = {
  goal: string;
  members: StudioMember[];
  tasks: StudioTask[];
  dependencies: StudioDependency[];
};

type TeamWizardPanelProps = {
  capabilities: RuntimeTeamProductCapabilities;
  initialPlanId?: string;
  initialPlanRevision?: number | null;
  onCancel: () => void;
  onCreated: (run: RuntimeTeamRun) => void;
  onAdvanced: (seed: TeamWizardSeed) => void;
};

const stepKeys = ["goal", "members", "tasks"] as const;

// 向导此前只产出成员与任务，队友没有绑定运行时会话，服务端预检必然阻塞启动。
// 创建草稿前按成员补齐会话，让「创建团队运行」直接得到可启动的运行。
async function provisionMemberSessions(
  current: StudioMember[],
  goalText: string,
): Promise<{ members: StudioMember[]; createdSessionIds: string[] }> {
  const missing = current.filter((member) => !member.session_id.trim());
  if (missing.length === 0) {
    return { members: current, createdSessionIds: [] };
  }
  const stamp = Date.now().toString(36);
  const assigned = new Map<string, string>();
  const createdSessionIds: string[] = [];
  for (const [index, member] of missing.entries()) {
    try {
      const response: RuntimeCreateSessionResponse = await createRuntimeSession({
        title: `${goalText.trim().slice(0, 40)} · ${member.name.trim()}`,
        user_id: `team-wizard-${stamp}-${index + 1}`,
      });
      createdSessionIds.push(response.session.id);
      assigned.set(member.id, response.session.id);
    } catch (error) {
      await discardProvisionedSessions(createdSessionIds);
      throw error;
    }
  }
  return {
    members: current.map((member) =>
      assigned.has(member.id)
        ? { ...member, session_id: assigned.get(member.id) ?? "" }
        : member,
    ),
    createdSessionIds,
  };
}

async function discardProvisionedSessions(sessionIds: string[]) {
  if (sessionIds.length === 0) {
    return;
  }
  await Promise.allSettled(
    sessionIds.map((sessionId) => deleteRuntimeSession(sessionId)),
  );
}

export function TeamWizardPanel({
  capabilities,
  initialPlanId,
  initialPlanRevision = null,
  onCancel,
  onCreated,
  onAdvanced,
}: TeamWizardPanelProps) {
  const { t } = useTranslation("workspace");
  // 场景模板的键是运行时拼出来的，类型化的 t 只接受字面量键，这里收敛成宽松签名。
  const tLoose = t as unknown as (
    key: string,
    values?: Record<string, unknown>,
  ) => string;
  const translate = (key: string, values?: Record<string, unknown>) =>
    String(tLoose(key, values));
  const [step, setStep] = useState(0);
  const [templateKey, setTemplateKey] = useState<TeamWizardTemplateKey>(
    defaultTeamWizardTemplateKey,
  );
  const [goal, setGoal] = useState("");
  const [members, setMembers] = useState<StudioMember[]>(() =>
    buildTeamWizardMembers(
      findTeamWizardTemplate(defaultTeamWizardTemplateKey),
      translate,
    ),
  );
  const [tasks, setTasks] = useState<StudioTask[]>(() =>
    buildTeamWizardTasks(
      findTeamWizardTemplate(defaultTeamWizardTemplateKey),
      translate,
      buildTeamWizardMembers(
        findTeamWizardTemplate(defaultTeamWizardTemplateKey),
        translate,
      ),
    ),
  );
  const [error, setError] = useState<string | null>(null);
  const [isCreating, setIsCreating] = useState(false);
  const canCreate = isRuntimeTeamProductCapabilitySupported(
    capabilities,
    "run_draft_create",
  );

  const dependencies = useMemo(
    () => buildSequentialDependencies(tasks),
    [tasks],
  );

  const stepTitle = translate(
    `panels.teamsPanels.studio.wizard.steps.${stepKeys[step]}.title`,
  );
  const stepHint = translate(
    `panels.teamsPanels.studio.wizard.steps.${stepKeys[step]}.hint`,
  );

  function selectTemplate(nextKey: TeamWizardTemplateKey) {
    const nextTemplate = findTeamWizardTemplate(nextKey);
    const nextMembers = buildTeamWizardMembers(nextTemplate, translate);
    setTemplateKey(nextKey);
    setMembers(nextMembers);
    setTasks(buildTeamWizardTasks(nextTemplate, translate, nextMembers));
  }

  function updateMemberName(index: number, name: string) {
    setMembers((current) =>
      current.map((member, memberIndex) =>
        memberIndex === index ? { ...member, name } : member,
      ),
    );
  }

  function removeMember(index: number) {
    const removedId = members[index]?.id;
    setMembers((current) =>
      current.filter((_, memberIndex) => memberIndex !== index),
    );
    if (!removedId) {
      return;
    }
    setTasks((current) =>
      current.map((task) =>
        task.assignee === removedId ? { ...task, assignee: "" } : task,
      ),
    );
  }

  function addMember() {
    const used = new Set(members.map((member) => member.id));
    let index = members.length + 1;
    while (used.has(`member-${index}`)) {
      index += 1;
    }
    const id = `member-${index}`;
    setMembers((current) => [
      ...current,
      {
        id,
        name: translate("panels.teamsPanels.studio.wizard.newMemberName"),
        role: "implementer",
        profile: "implementer",
        capabilities: "",
        session_id: "",
        state: "idle",
      },
    ]);
  }

  function updateTaskTitle(index: number, title: string) {
    setTasks((current) =>
      current.map((task, taskIndex) =>
        taskIndex === index ? { ...task, title, task_subject: title } : task,
      ),
    );
  }

  function updateTaskAssignee(index: number, assignee: string) {
    setTasks((current) =>
      current.map((task, taskIndex) =>
        taskIndex === index ? { ...task, assignee } : task,
      ),
    );
  }

  function removeTask(index: number) {
    setTasks((current) =>
      current.filter((_, taskIndex) => taskIndex !== index),
    );
  }

  function addTask() {
    const used = new Set(tasks.map((task) => task.id));
    let index = tasks.length + 1;
    while (used.has(`task-${index}`)) {
      index += 1;
    }
    setTasks((current) => [
      ...current,
      {
        id: `task-${index}`,
        title: translate("panels.teamsPanels.studio.wizard.newTaskTitle"),
        goal: translate("panels.teamsPanels.studio.wizard.newTaskGoal"),
        assignee: members[0]?.id ?? "",
        priority: "0",
        difficulty: "normal",
        difficulty_rationale: "",
        task_type: "implement",
        task_subject: translate(
          "panels.teamsPanels.studio.wizard.newTaskTitle",
        ),
        inputs: "",
        read_paths: "",
        write_paths: "",
        deliverables: "",
      },
    ]);
  }

  function currentValidationError(): string | null {
    if (!goal.trim()) {
      return translate("panels.teamsPanels.studio.wizard.validation.goal");
    }
    if (members.length === 0) {
      return translate("panels.teamsPanels.studio.wizard.validation.members");
    }
    if (members.some((member) => !member.name.trim())) {
      return translate(
        "panels.teamsPanels.studio.wizard.validation.memberName",
      );
    }
    if (tasks.length === 0) {
      return translate("panels.teamsPanels.studio.wizard.validation.tasks");
    }
    if (tasks.some((task) => !task.title.trim())) {
      return translate("panels.teamsPanels.studio.wizard.validation.taskTitle");
    }
    return null;
  }

  async function handleCreate() {
    if (isCreating) {
      return;
    }
    const validationError = currentValidationError();
    if (validationError) {
      setError(validationError);
      return;
    }
    setError(null);
    setIsCreating(true);
    let readyMembers = members;
    let createdSessionIds: string[] = [];
    try {
      const provisioning = await provisionMemberSessions(members, goal);
      readyMembers = provisioning.members;
      createdSessionIds = provisioning.createdSessionIds;
      if (readyMembers !== members) {
        setMembers(readyMembers);
      }
    } catch (sessionError) {
      setError(
        translate("panels.teamsPanels.studio.wizard.sessionProvisionFailed", {
          error:
            sessionError instanceof Error
              ? sessionError.message
              : String(sessionError),
        }),
      );
      setIsCreating(false);
      return;
    }
    const request = buildTeamStudioDraftRequest({
      goal,
      members: readyMembers,
      tasks,
      dependencies,
      policySettings: defaultPolicySettings,
      preferenceSettings: defaultPreferenceSettings,
      planBinding: {
        planId: initialPlanId ?? "",
        planRevision: initialPlanRevision,
      },
    });
    try {
      const response = await createRuntimeTeamRunDraft(request, {
        idempotencyKey: createIdempotencyKey(),
      });
      onCreated(response.run);
    } catch (createError) {
      await discardProvisionedSessions(createdSessionIds);
      setError(
        createError instanceof Error
          ? createError.message
          : translate("panels.teamsPanels.studio.wizard.createFailed"),
      );
      setIsCreating(false);
    }
  }

  function goNext() {
    const validationError = currentValidationError();
    if (validationError) {
      setError(validationError);
      return;
    }
    setError(null);
    setStep((current) => Math.min(current + 1, stepKeys.length - 1));
  }

  return (
    <TeamFormDialog
      eyebrow={translate("panels.teamsPanels.studio.wizard.eyebrow")}
      hint={translate("panels.teamsPanels.studio.wizard.hint")}
      label={translate("panels.teamsPanels.studio.wizard.title")}
      size="wide"
      title={translate("panels.teamsPanels.studio.wizard.title")}
      titleId="team-wizard-title"
      footer={
        <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
          <button
            className="min-h-11 rounded-control border border-border px-3 py-2 text-left text-xs font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
            type="button"
            onClick={() => onAdvanced({ goal, members, tasks, dependencies })}
          >
            {translate("panels.teamsPanels.studio.wizard.advanced")}
          </button>
          <div className="flex flex-wrap items-center gap-2">
            <button
              className="min-h-11 rounded-control border border-border px-3 py-2 text-sm font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground disabled:opacity-50"
              disabled={step === 0}
              type="button"
              onClick={() => {
                setError(null);
                setStep((current) => Math.max(current - 1, 0));
              }}
            >
              {translate("panels.teamsPanels.studio.wizard.back")}
            </button>
            {step < stepKeys.length - 1 ? (
              <button
                className="min-h-11 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-3 py-2 text-sm font-medium text-foreground transition hover:bg-accent-teal/20"
                type="button"
                onClick={goNext}
              >
                {translate("panels.teamsPanels.studio.wizard.next")}
              </button>
            ) : (
              <button
                className="min-h-11 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-3 py-2 text-sm font-medium text-foreground transition hover:bg-accent-teal/20 disabled:cursor-wait disabled:opacity-60"
                disabled={isCreating || !canCreate}
                type="button"
                onClick={() => void handleCreate()}
              >
                {isCreating
                  ? translate("panels.teamsPanels.studio.wizard.creating")
                  : translate("panels.teamsPanels.studio.wizard.create")}
              </button>
            )}
          </div>
        </div>
      }
      onClose={onCancel}
    >
      <ol
        aria-label={translate("panels.teamsPanels.studio.wizard.stepperLabel")}
        className="mb-4 flex flex-wrap items-center gap-2"
      >
        {stepKeys.map((key, index) => {
          const isCurrent = index === step;
          const isDone = index < step;
          return (
            <li className="flex items-center gap-2" key={key}>
              <span
                aria-current={isCurrent ? "step" : undefined}
                className={cn(
                  "flex min-h-8 items-center gap-2 rounded-control border px-2.5 py-1 text-xs font-medium",
                  isCurrent
                    ? "border-accent-teal/40 bg-accent-teal/10 text-foreground"
                    : isDone
                      ? "border-border bg-surface-soft text-foreground"
                      : "border-border bg-surface-solid text-muted-foreground",
                )}
              >
                <span className="tabular-nums">{index + 1}</span>
                {translate(
                  `panels.teamsPanels.studio.wizard.steps.${key}.label`,
                )}
              </span>
              {index < stepKeys.length - 1 ? (
                <span aria-hidden="true" className="text-muted-foreground">
                  /
                </span>
              ) : null}
            </li>
          );
        })}
      </ol>

      <h3 className="text-sm font-semibold text-foreground">{stepTitle}</h3>
      <p className="mb-3 mt-1 text-xs leading-5 text-muted-foreground">
        {stepHint}
      </p>

      {step === 0 ? (
        <div className="space-y-4">
          <label className="block">
            <span className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
              {translate("panels.teamsPanels.studio.wizard.goalLabel")}
            </span>
            <textarea
              className="mt-1.5 min-h-[5.5rem] w-full rounded-control border border-border bg-surface-solid px-3 py-2 text-sm text-foreground outline-none transition focus:border-accent-teal/60"
              placeholder={translate(
                "panels.teamsPanels.studio.wizard.goalPlaceholder",
              )}
              value={goal}
              onChange={(event) => setGoal(event.target.value)}
            />
          </label>
          <div>
            <div className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
              {translate("panels.teamsPanels.studio.wizard.templateTitle")}
            </div>
            <p className="mb-2 mt-1 text-xs leading-5 text-muted-foreground">
              {translate("panels.teamsPanels.studio.wizard.templateHint")}
            </p>
            <div className="grid gap-2 sm:grid-cols-2">
              {teamWizardTemplates.map((candidate) => {
                const selected = candidate.key === templateKey;
                return (
                  <button
                    aria-pressed={selected}
                    className={cn(
                      "min-h-11 rounded-card border px-3 py-2 text-left transition",
                      selected
                        ? "border-accent-teal/45 bg-accent-teal/10"
                        : "border-border bg-surface-solid hover:border-border-strong hover:bg-surface-soft-hover",
                    )}
                    key={candidate.key}
                    type="button"
                    onClick={() => selectTemplate(candidate.key)}
                  >
                    <span className="block text-sm font-medium text-foreground">
                      {translate(
                        `panels.teamsPanels.studio.wizard.templates.${candidate.key}.name`,
                      )}
                    </span>
                    <span className="mt-0.5 block text-xs leading-5 text-muted-foreground">
                      {translate(
                        `panels.teamsPanels.studio.wizard.templates.${candidate.key}.hint`,
                      )}
                    </span>
                  </button>
                );
              })}
            </div>
          </div>
        </div>
      ) : null}

      {step === 1 ? (
        <TeamWizardMemberCards
          members={members}
          onAdd={addMember}
          onRemove={removeMember}
          onRename={updateMemberName}
        />
      ) : null}

      {step === 2 ? (
        <div className="space-y-3">
          <TeamWizardTaskCards
            members={members}
            tasks={tasks}
            onAdd={addTask}
            onRemove={removeTask}
            onUpdateAssignee={updateTaskAssignee}
            onUpdateTitle={updateTaskTitle}
          />
          <div className="rounded-card border border-border bg-surface-softer p-3">
            <div className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
              {translate("panels.teamsPanels.studio.wizard.summaryGoal")}
            </div>
            <p className="mt-1 text-sm leading-6 text-foreground">{goal}</p>
            <p className="mt-2 text-xs leading-5 text-muted-foreground">
              {translate("panels.teamsPanels.studio.wizard.summaryCounts", {
                members: members.length,
                tasks: tasks.length,
              })}
            </p>
          </div>
          <p className="text-xs leading-5 text-muted-foreground">
            {translate("panels.teamsPanels.studio.wizard.draftNote")}
          </p>
          <p className="text-xs leading-5 text-muted-foreground">
            {translate("panels.teamsPanels.studio.wizard.sessionHint")}
          </p>
        </div>
      ) : null}

      {error ? (
        <p
          className="mt-3 rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
          role="alert"
        >
          {error}
        </p>
      ) : null}
    </TeamFormDialog>
  );
}
