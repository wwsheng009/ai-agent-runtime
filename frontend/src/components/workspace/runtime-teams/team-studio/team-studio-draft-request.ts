import type {
  RuntimeCreateTeamRunDraftRequest,
  RuntimeTeamPolicy,
  RuntimeTeamPreferences,
} from "@/types/runtime";

import {
  splitList,
  type PolicySettings,
  type PreferenceSettings,
  type StudioDependency,
  type StudioMember,
  type StudioTask,
} from "./team-studio-model";

// 运行草稿请求的单一构造入口：Team Studio（高级模式）与三步向导共用，
// 避免两条创建路径各自拼装 config 导致字段漂移。

export type TeamStudioPlanBindingInput = {
  planId: string;
  planRevision: number | null;
};

export type TeamStudioDraftInput = {
  goal: string;
  members: StudioMember[];
  tasks: StudioTask[];
  dependencies: StudioDependency[];
  policySettings: PolicySettings;
  preferenceSettings: PreferenceSettings;
  planBinding: TeamStudioPlanBindingInput;
};

export function buildTeamStudioDraftRequest(
  input: TeamStudioDraftInput,
): RuntimeCreateTeamRunDraftRequest {
  const { goal, members, tasks, dependencies } = input;
  const { policySettings, preferenceSettings, planBinding } = input;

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
      test_required_when_applicable: policySettings.testRequiredWhenApplicable,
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

  return {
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
}
