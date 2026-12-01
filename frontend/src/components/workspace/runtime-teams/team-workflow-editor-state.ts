import type {
  RuntimeTeamWorkflowConfig,
  RuntimeTeamWorkflowGate,
  RuntimeTeamWorkflowPhase,
  RuntimeTeamWorkflowTaskTemplate,
} from "@/types/runtime";

export type WorkflowValidationIssue = {
  code:
    | "dependency"
    | "duplicate"
    | "gate"
    | "key"
    | "limit"
    | "phase_count"
    | "required"
    | "task_count";
  path: string;
};

export const workflowKeyPattern = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;

export function createTeamWorkflowDraft(
  source?: RuntimeTeamWorkflowConfig | null,
): RuntimeTeamWorkflowConfig {
  return {
    schema_version: 1,
    workflow_key: source?.workflow_key ?? "",
    name: source?.name ?? "",
    description: source?.description ?? "",
    phases: source?.phases?.map(clonePhase) ?? [
      {
        phase_key: "build",
        name: "Build",
        task_templates: [
          {
            task_key: "implement",
            role: "lead",
            goal_template: "",
            deliverables: [],
            depends_on: [],
            required: true,
          },
        ],
      },
    ],
    limits: {
      max_fix_cycles: source?.limits?.max_fix_cycles ?? 0,
      max_dynamic_tasks: source?.limits?.max_dynamic_tasks ?? 0,
    },
  };
}

export function normalizeTeamWorkflowConfig(
  source: RuntimeTeamWorkflowConfig,
): RuntimeTeamWorkflowConfig {
  return {
    schema_version: 1,
    workflow_key: source.workflow_key.trim(),
    name: source.name.trim(),
    description: source.description?.trim() ?? "",
    phases: (source.phases ?? []).map((phase) => ({
      phase_key: phase.phase_key.trim(),
      name: phase.name.trim(),
      task_templates: (phase.task_templates ?? []).map((task) => ({
        task_key: task.task_key.trim(),
        role: task.role.trim(),
        goal_template: task.goal_template.trim(),
        deliverables: trimList(task.deliverables),
        depends_on: trimList(task.depends_on),
        required: Boolean(task.required),
      })),
      ...(phase.gate
        ? {
            gate: {
              gate_key: phase.gate.gate_key.trim(),
              condition: phase.gate.condition.trim(),
              on_fail: phase.gate.on_fail.trim(),
              reviewer_role: phase.gate.reviewer_role?.trim() || undefined,
            },
          }
        : {}),
    })),
    limits: {
      max_fix_cycles: Number(source.limits?.max_fix_cycles ?? 0),
      max_dynamic_tasks: Number(source.limits?.max_dynamic_tasks ?? 0),
    },
  };
}

export function parseWorkflowList(value: string): string[] {
  return value
    .split(/\r?\n|,/)
    .map((item) => item.trim())
    .filter(Boolean);
}

export function getUniqueWorkflowGateKey(
  config: RuntimeTeamWorkflowConfig,
  phaseIndex: number,
): string {
  const phaseKey =
    config.phases[phaseIndex]?.phase_key ?? `phase-${phaseIndex + 1}`;
  const slug = phaseKey
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, "-")
    .replace(/-+/g, "-")
    .replace(/^-+|-+$/g, "");
  const root = `review-${slug || `phase-${phaseIndex + 1}`}`.slice(0, 64);
  const existing = new Set(
    config.phases.flatMap((phase) => (phase.gate ? [phase.gate.gate_key] : [])),
  );
  let candidate = root;
  let suffix = 2;
  while (existing.has(candidate)) {
    const suffixText = `-${suffix}`;
    candidate = `${root.slice(0, 64 - suffixText.length)}${suffixText}`;
    suffix += 1;
  }
  return candidate;
}

export function formatWorkflowList(
  values: readonly string[] | undefined,
): string {
  return (values ?? []).join("\n");
}

export function getWorkflowFieldId(path: string): string {
  if (path === "workflow_key") {
    return "team-workflow-key";
  }
  if (path === "name") {
    return "team-workflow-name";
  }
  if (path === "description") {
    return "team-workflow-description";
  }
  if (path === "limits.max_fix_cycles") {
    return "team-workflow-max-fix-cycles";
  }
  if (path === "limits.max_dynamic_tasks") {
    return "team-workflow-max-dynamic-tasks";
  }
  const phaseMatch = path.match(/^phases\[(\d+)\]\.(.*)$/);
  if (!phaseMatch) {
    return "team-workflow-editor";
  }
  const [, phaseIndex, phasePath] = phaseMatch;
  if (phasePath === "phase_key") {
    return `team-workflow-phase-${phaseIndex}-key`;
  }
  if (phasePath === "name") {
    return `team-workflow-phase-${phaseIndex}-name`;
  }
  const taskMatch = phasePath.match(/^task_templates\[(\d+)\]\.(.*)$/);
  if (taskMatch) {
    const [, taskIndex, taskPath] = taskMatch;
    return `team-workflow-phase-${phaseIndex}-task-${taskIndex}-${taskPath.replaceAll("_", "-")}`;
  }
  if (phasePath.startsWith("gate.")) {
    return `team-workflow-phase-${phaseIndex}-gate-${phasePath.slice(5).replaceAll("_", "-")}`;
  }
  return "team-workflow-editor";
}

export function validateTeamWorkflowConfig(source: RuntimeTeamWorkflowConfig): {
  config: RuntimeTeamWorkflowConfig;
  issues: WorkflowValidationIssue[];
} {
  const config = normalizeTeamWorkflowConfig(source);
  const issues: WorkflowValidationIssue[] = [];
  const add = (path: string, code: WorkflowValidationIssue["code"]): void => {
    issues.push({ code, path });
  };
  const validKey = (value: string): boolean =>
    value.length > 0 && value.length <= 64 && workflowKeyPattern.test(value);
  const validText = (value: string, maxLength: number): boolean =>
    value.length <= maxLength && !hasForbiddenControlCharacter(value);

  if (config.schema_version !== 1) {
    add("schema_version", "required");
  }
  if (!validKey(config.workflow_key)) {
    add("workflow_key", "key");
  }
  if (!config.name || !validText(config.name, 128)) {
    add("name", "required");
  }
  if (!validText(config.description ?? "", 2048)) {
    add("description", "required");
  }
  if (config.phases.length < 1 || config.phases.length > 32) {
    add("phases", "phase_count");
  }

  const phaseKeys = new Set<string>();
  const taskIds = new Set<string>();
  const gateKeys = new Set<string>();
  let taskCount = 0;

  config.phases.forEach((phase, phaseIndex) => {
    const phasePath = `phases[${phaseIndex}]`;
    if (!validKey(phase.phase_key)) {
      add(`${phasePath}.phase_key`, "key");
    } else if (phaseKeys.has(phase.phase_key)) {
      add(`${phasePath}.phase_key`, "duplicate");
    } else {
      phaseKeys.add(phase.phase_key);
    }
    if (!phase.name || !validText(phase.name, 128)) {
      add(`${phasePath}.name`, "required");
    }
    if (phase.task_templates.length === 0) {
      add(`${phasePath}.task_templates`, "required");
    }

    phase.task_templates.forEach((task, taskIndex) => {
      taskCount += 1;
      const taskPath = `${phasePath}.task_templates[${taskIndex}]`;
      const taskId = `${phase.phase_key}.${task.task_key}`;
      const deliverables = task.deliverables ?? [];
      const dependsOn = task.depends_on ?? [];
      if (!validKey(task.task_key)) {
        add(`${taskPath}.task_key`, "key");
      } else if (taskIds.has(taskId)) {
        add(`${taskPath}.task_key`, "duplicate");
      } else {
        taskIds.add(taskId);
      }
      if (
        task.role !== "lead" &&
        (!validKey(task.role) || task.role.length > 64)
      ) {
        add(`${taskPath}.role`, "key");
      }
      if (!task.goal_template || !validText(task.goal_template, 16_384)) {
        add(`${taskPath}.goal_template`, "required");
      }
      if (deliverables.length > 64) {
        add(`${taskPath}.deliverables`, "task_count");
      }
      const deliverableSet = new Set<string>();
      deliverables.forEach((deliverable, deliverableIndex) => {
        if (!deliverable || !validText(deliverable, 128)) {
          add(`${taskPath}.deliverables[${deliverableIndex}]`, "required");
        } else if (deliverableSet.has(deliverable)) {
          add(`${taskPath}.deliverables[${deliverableIndex}]`, "duplicate");
        } else {
          deliverableSet.add(deliverable);
        }
      });
      if (dependsOn.length > 500) {
        add(`${taskPath}.depends_on`, "task_count");
      }
      const dependencies = new Set<string>();
      dependsOn.forEach((dependency, dependencyIndex) => {
        const dependencyPath = `${taskPath}.depends_on[${dependencyIndex}]`;
        if (
          !/^[a-z0-9]+(?:-[a-z0-9]+)*\.[a-z0-9]+(?:-[a-z0-9]+)*$/.test(
            dependency,
          )
        ) {
          add(dependencyPath, "dependency");
        }
        if (dependencies.has(dependency)) {
          add(dependencyPath, "duplicate");
        }
        dependencies.add(dependency);
        if (dependency === taskId) {
          add(dependencyPath, "dependency");
        } else if (!taskIds.has(dependency)) {
          // Unknown references are checked again after all task IDs are known.
          // Keeping this pass tolerant avoids depending on declaration order.
        }
      });
    });

    if (phase.gate) {
      const gate = phase.gate;
      const gatePath = `${phasePath}.gate`;
      if (!validKey(gate.gate_key)) {
        add(`${gatePath}.gate_key`, "key");
      } else if (gateKeys.has(gate.gate_key)) {
        add(`${gatePath}.gate_key`, "duplicate");
      } else {
        gateKeys.add(gate.gate_key);
      }
      if (
        gate.condition !== "review_verdict == approved" &&
        gate.condition !== "review_verdict == changes_requested" &&
        gate.condition !== "review_verdict == blocked"
      ) {
        add(`${gatePath}.condition`, "gate");
      }
      if (gate.on_fail !== "bounded_fix_cycle") {
        add(`${gatePath}.on_fail`, "gate");
      }
      if (
        gate.reviewer_role &&
        gate.reviewer_role !== "lead" &&
        !validKey(gate.reviewer_role)
      ) {
        add(`${gatePath}.reviewer_role`, "key");
      }
    }
  });

  if (taskCount > 500) {
    add("phases", "task_count");
  }
  if (
    !Number.isInteger(config.limits.max_fix_cycles) ||
    config.limits.max_fix_cycles < 0 ||
    config.limits.max_fix_cycles > 10
  ) {
    add("limits.max_fix_cycles", "limit");
  }
  if (
    !Number.isInteger(config.limits.max_dynamic_tasks) ||
    config.limits.max_dynamic_tasks < 0 ||
    config.limits.max_dynamic_tasks > 1000
  ) {
    add("limits.max_dynamic_tasks", "limit");
  }
  if (
    config.phases.some(
      (phase) => phase.gate?.on_fail === "bounded_fix_cycle",
    ) &&
    config.limits.max_fix_cycles === 0
  ) {
    add("limits.max_fix_cycles", "gate");
  }

  const graph = new Map<string, string[]>();
  config.phases.forEach((phase) => {
    phase.task_templates.forEach((task) => {
      const id = `${phase.phase_key}.${task.task_key}`;
      const dependsOn = task.depends_on ?? [];
      graph.set(id, dependsOn);
      dependsOn.forEach((dependency, dependencyIndex) => {
        if (!taskIds.has(dependency)) {
          add(
            `phases[${config.phases.indexOf(phase)}].task_templates[${phase.task_templates.indexOf(task)}].depends_on[${dependencyIndex}]`,
            "dependency",
          );
        }
      });
    });
  });
  if (hasDependencyCycle(graph)) {
    add("phases", "dependency");
  }

  return { config, issues };
}

function trimList(values: readonly string[] | undefined): string[] {
  return (values ?? []).map((value) => value.trim()).filter(Boolean);
}

function hasForbiddenControlCharacter(value: string): boolean {
  for (const character of value) {
    const code = character.charCodeAt(0);
    if (
      (code >= 0 && code <= 8) ||
      code === 11 ||
      code === 12 ||
      (code >= 14 && code <= 31)
    ) {
      return true;
    }
  }
  return false;
}

function clonePhase(phase: RuntimeTeamWorkflowPhase): RuntimeTeamWorkflowPhase {
  return {
    phase_key: phase.phase_key,
    name: phase.name,
    task_templates: phase.task_templates.map(cloneTask),
    ...(phase.gate ? { gate: cloneGate(phase.gate) } : {}),
  };
}

function cloneTask(
  task: RuntimeTeamWorkflowTaskTemplate,
): RuntimeTeamWorkflowTaskTemplate {
  return {
    task_key: task.task_key,
    role: task.role,
    goal_template: task.goal_template,
    deliverables: [...(task.deliverables ?? [])],
    depends_on: [...(task.depends_on ?? [])],
    required: Boolean(task.required),
  };
}

function cloneGate(gate: RuntimeTeamWorkflowGate): RuntimeTeamWorkflowGate {
  return {
    gate_key: gate.gate_key,
    condition: gate.condition,
    on_fail: gate.on_fail,
    reviewer_role: gate.reviewer_role,
  };
}

function hasDependencyCycle(graph: Map<string, string[]>): boolean {
  const state = new Map<string, number>();
  const visit = (node: string): boolean => {
    const current = state.get(node) ?? 0;
    if (current === 1) {
      return true;
    }
    if (current === 2) {
      return false;
    }
    state.set(node, 1);
    for (const dependency of graph.get(node) ?? []) {
      if (graph.has(dependency) && visit(dependency)) {
        return true;
      }
    }
    state.set(node, 2);
    return false;
  };
  for (const node of graph.keys()) {
    if (visit(node)) {
      return true;
    }
  }
  return false;
}
