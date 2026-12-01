export type StudioMember = {
  id: string;
  name: string;
  role: string;
  profile: string;
  capabilities: string;
  session_id: string;
  state: string;
};

export type StudioTask = {
  id: string;
  title: string;
  goal: string;
  assignee: string;
  priority: string;
  difficulty: string;
  difficulty_rationale: string;
  task_type: string;
  task_subject: string;
  inputs: string;
  read_paths: string;
  write_paths: string;
  deliverables: string;
};

export type StudioDependency = {
  task_id: string;
  depends_on_id: string;
};

export type PolicySettings = {
  mailboxBroadcastAllowed: boolean;
  requireEvidenceForCompletion: boolean;
  reviewRequiredForCodeChanges: boolean;
  testRequiredWhenApplicable: boolean;
  maxRetries: string;
};

export type PreferenceSettings = {
  executionMode: string;
  maxConcurrency: string;
  maxWriters: string;
  planningDepth: string;
  reasoningEffort: string;
  tokenBudget: string;
  toolCallBudget: string;
  wallTimeSeconds: string;
  outputDetailLevel: string;
};

export const defaultMembers: StudioMember[] = [
  {
    id: "member-1",
    name: "Reviewer",
    role: "reviewer",
    profile: "reviewer",
    capabilities: "",
    session_id: "",
    state: "idle",
  },
  {
    id: "member-2",
    name: "Implementer",
    role: "implementer",
    profile: "implementer",
    capabilities: "",
    session_id: "",
    state: "idle",
  },
];

export const defaultTasks: StudioTask[] = [
  {
    id: "task-1",
    title: "Review the scope",
    goal: "Review the requested change and report constraints.",
    assignee: "member-1",
    priority: "0",
    difficulty: "normal",
    difficulty_rationale: "",
    task_type: "understand",
    task_subject: "scope review",
    inputs: "",
    read_paths: "",
    write_paths: "",
    deliverables: "",
  },
  {
    id: "task-2",
    title: "Implement the change",
    goal: "Implement the change after the review is complete.",
    assignee: "member-2",
    priority: "0",
    difficulty: "normal",
    difficulty_rationale: "",
    task_type: "implement",
    task_subject: "requested change",
    inputs: "",
    read_paths: "",
    write_paths: "",
    deliverables: "",
  },
];

export const defaultDependencies: StudioDependency[] = [
  { task_id: "task-2", depends_on_id: "task-1" },
];

export const defaultPolicySettings: PolicySettings = {
  mailboxBroadcastAllowed: true,
  requireEvidenceForCompletion: true,
  reviewRequiredForCodeChanges: true,
  testRequiredWhenApplicable: true,
  maxRetries: "1",
};

export const defaultPreferenceSettings: PreferenceSettings = {
  executionMode: "dependency_aware_parallel",
  maxConcurrency: "4",
  maxWriters: "2",
  planningDepth: "standard",
  reasoningEffort: "medium",
  tokenBudget: "",
  toolCallBudget: "",
  wallTimeSeconds: "",
  outputDetailLevel: "normal",
};

export const memberStates = ["idle", "busy", "blocked", "offline"] as const;
export const taskDifficulties = ["easy", "normal", "hard", "expert"] as const;
export const taskTypes = [
  "config",
  "explore",
  "generate",
  "implement",
  "integration",
  "migrate",
  "modify",
  "refactor",
  "security",
  "test",
  "understand",
  "verify",
] as const;
export const executionModes = [
  "dependency_aware_parallel",
  "sequential",
  "parallel",
] as const;
export const planningDepths = ["light", "standard", "deep"] as const;
export const reasoningEfforts = ["low", "medium", "high", "max"] as const;
export const outputDetailLevels = ["concise", "normal", "detailed"] as const;

export function createIdempotencyKey(): string {
  const cryptoApi = globalThis.crypto;
  if (cryptoApi && typeof cryptoApi.randomUUID === "function") {
    return `web-team-run-draft-${cryptoApi.randomUUID()}`;
  }
  return `web-team-run-draft-${Date.now()}`;
}

export function splitList(value: string): string[] {
  return value
    .split(/\r?\n|,/)
    .map((path) => path.trim())
    .filter(Boolean);
}

export function updateAt<T>(
  items: T[],
  index: number,
  update: (item: T) => T,
): T[] {
  return items.map((item, itemIndex) =>
    itemIndex === index ? update(item) : item,
  );
}

export function nextId(prefix: string, ids: string[]): string {
  const used = new Set(ids);
  let index = 1;
  while (used.has(`${prefix}-${index}`)) {
    index += 1;
  }
  return `${prefix}-${index}`;
}
