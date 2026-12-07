import type {
  StudioDependency,
  StudioMember,
  StudioTask,
} from "../team-studio/team-studio-model";

// 预置场景模板：把「先想清楚要干什么」变成选一个场景，
// 成员与任务由模板生成，用户只需要改名字、补目标，不再面对空白表单。

export type TeamWizardTemplateKey =
  | "feature"
  | "debug"
  | "review"
  | "research"
  | "migration";

type TemplateMemberSpec = {
  id: string;
  role: string;
  nameKey: string;
};

type TemplateTaskSpec = {
  id: string;
  assigneeId: string;
  taskType: string;
  difficulty: string;
  titleKey: string;
  goalKey: string;
};

export type TeamWizardTemplate = {
  key: TeamWizardTemplateKey;
  members: TemplateMemberSpec[];
  tasks: TemplateTaskSpec[];
  dependencies: StudioDependency[];
};

const i18nBase = "panels.teamsPanels.studio.wizard.templates";

export function wizardTemplateTextKey(
  templateKey: TeamWizardTemplateKey,
  suffix: string,
): string {
  return `${i18nBase}.${templateKey}.${suffix}`;
}

export const teamWizardTemplates: TeamWizardTemplate[] = [
  {
    key: "feature",
    members: [
      { id: "member-1", role: "reviewer", nameKey: `${i18nBase}.feature.members.reviewer` },
      { id: "member-2", role: "implementer", nameKey: `${i18nBase}.feature.members.implementer` },
    ],
    tasks: [
      {
        id: "task-1",
        assigneeId: "member-1",
        taskType: "understand",
        difficulty: "normal",
        titleKey: `${i18nBase}.feature.tasks.scope.title`,
        goalKey: `${i18nBase}.feature.tasks.scope.goal`,
      },
      {
        id: "task-2",
        assigneeId: "member-2",
        taskType: "implement",
        difficulty: "normal",
        titleKey: `${i18nBase}.feature.tasks.build.title`,
        goalKey: `${i18nBase}.feature.tasks.build.goal`,
      },
    ],
    dependencies: [{ task_id: "task-2", depends_on_id: "task-1" }],
  },
  {
    key: "debug",
    members: [
      { id: "member-1", role: "investigator", nameKey: `${i18nBase}.debug.members.investigator` },
      { id: "member-2", role: "implementer", nameKey: `${i18nBase}.debug.members.fixer` },
    ],
    tasks: [
      {
        id: "task-1",
        assigneeId: "member-1",
        taskType: "explore",
        difficulty: "normal",
        titleKey: `${i18nBase}.debug.tasks.locate.title`,
        goalKey: `${i18nBase}.debug.tasks.locate.goal`,
      },
      {
        id: "task-2",
        assigneeId: "member-2",
        taskType: "modify",
        difficulty: "normal",
        titleKey: `${i18nBase}.debug.tasks.fix.title`,
        goalKey: `${i18nBase}.debug.tasks.fix.goal`,
      },
    ],
    dependencies: [{ task_id: "task-2", depends_on_id: "task-1" }],
  },
  {
    key: "review",
    members: [
      { id: "member-1", role: "reviewer", nameKey: `${i18nBase}.review.members.reviewer` },
      { id: "member-2", role: "author", nameKey: `${i18nBase}.review.members.author` },
    ],
    tasks: [
      {
        id: "task-1",
        assigneeId: "member-1",
        taskType: "understand",
        difficulty: "normal",
        titleKey: `${i18nBase}.review.tasks.read.title`,
        goalKey: `${i18nBase}.review.tasks.read.goal`,
      },
      {
        id: "task-2",
        assigneeId: "member-2",
        taskType: "verify",
        difficulty: "normal",
        titleKey: `${i18nBase}.review.tasks.confirm.title`,
        goalKey: `${i18nBase}.review.tasks.confirm.goal`,
      },
    ],
    dependencies: [{ task_id: "task-2", depends_on_id: "task-1" }],
  },
  {
    key: "research",
    members: [
      { id: "member-1", role: "researcher", nameKey: `${i18nBase}.research.members.researcher` },
      { id: "member-2", role: "synthesizer", nameKey: `${i18nBase}.research.members.synthesizer` },
    ],
    tasks: [
      {
        id: "task-1",
        assigneeId: "member-1",
        taskType: "explore",
        difficulty: "normal",
        titleKey: `${i18nBase}.research.tasks.collect.title`,
        goalKey: `${i18nBase}.research.tasks.collect.goal`,
      },
      {
        id: "task-2",
        assigneeId: "member-2",
        taskType: "generate",
        difficulty: "normal",
        titleKey: `${i18nBase}.research.tasks.summarize.title`,
        goalKey: `${i18nBase}.research.tasks.summarize.goal`,
      },
    ],
    dependencies: [{ task_id: "task-2", depends_on_id: "task-1" }],
  },
  {
    key: "migration",
    members: [
      { id: "member-1", role: "migrator", nameKey: `${i18nBase}.migration.members.migrator` },
      { id: "member-2", role: "verifier", nameKey: `${i18nBase}.migration.members.verifier` },
    ],
    tasks: [
      {
        id: "task-1",
        assigneeId: "member-1",
        taskType: "migrate",
        difficulty: "normal",
        titleKey: `${i18nBase}.migration.tasks.move.title`,
        goalKey: `${i18nBase}.migration.tasks.move.goal`,
      },
      {
        id: "task-2",
        assigneeId: "member-2",
        taskType: "verify",
        difficulty: "normal",
        titleKey: `${i18nBase}.migration.tasks.check.title`,
        goalKey: `${i18nBase}.migration.tasks.check.goal`,
      },
    ],
    dependencies: [{ task_id: "task-2", depends_on_id: "task-1" }],
  },
];

export const defaultTeamWizardTemplateKey: TeamWizardTemplateKey = "feature";

export function findTeamWizardTemplate(
  key: TeamWizardTemplateKey,
): TeamWizardTemplate {
  return (
    teamWizardTemplates.find((template) => template.key === key) ??
    teamWizardTemplates[0]
  );
}

export function buildTeamWizardMembers(
  template: TeamWizardTemplate,
  translate: (key: string) => string,
): StudioMember[] {
  return template.members.map((member) => ({
    id: member.id,
    name: translate(member.nameKey),
    role: member.role,
    profile: member.role,
    capabilities: "",
    session_id: "",
    state: "idle",
  }));
}

export function buildTeamWizardTasks(
  template: TeamWizardTemplate,
  translate: (key: string) => string,
  members: StudioMember[],
): StudioTask[] {
  const memberIds = new Set(members.map((member) => member.id));
  return template.tasks.map((task) => {
    const title = translate(task.titleKey);
    return {
      id: task.id,
      title,
      goal: translate(task.goalKey),
      assignee: memberIds.has(task.assigneeId) ? task.assigneeId : "",
      priority: "0",
      difficulty: task.difficulty,
      difficulty_rationale: "",
      task_type: task.taskType,
      task_subject: title,
      inputs: "",
      read_paths: "",
      write_paths: "",
      deliverables: "",
    };
  });
}

// 任务顺序即执行顺序：第 N 个任务依赖第 N-1 个，用户增删任务后自动重算。
export function buildSequentialDependencies(
  tasks: { id: string }[],
): StudioDependency[] {
  return tasks.slice(1).map((task, index) => ({
    task_id: task.id,
    depends_on_id: tasks[index].id,
  }));
}
