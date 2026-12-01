import { Button } from "@/components/ui/button";
import { CheckboxInput } from "@/components/ui/checkbox";
import type {
  RuntimeTeamWorkflowConfig,
  RuntimeTeamWorkflowGate,
  RuntimeTeamWorkflowPhase,
  RuntimeTeamWorkflowTaskTemplate,
} from "@/types/runtime";

import {
  TextAreaField,
  TextInputField,
} from "./team-workflow-editor-inputs";
import { issueFor } from "./team-workflow-editor-input-utils";
import {
  formatWorkflowList,
  getUniqueWorkflowGateKey,
  parseWorkflowList,
  type WorkflowValidationIssue,
} from "./team-workflow-editor-state";

type Translate = (key: string) => string;

export function TeamWorkflowPhaseFields({
  config,
  disabled,
  issues,
  onChange,
  translate,
  updatePhase,
}: {
  config: RuntimeTeamWorkflowConfig;
  disabled: boolean;
  issues: readonly WorkflowValidationIssue[];
  onChange: (config: RuntimeTeamWorkflowConfig) => void;
  translate: Translate;
  updatePhase: (
    phaseIndex: number,
    update: (phase: RuntimeTeamWorkflowPhase) => RuntimeTeamWorkflowPhase,
  ) => void;
}) {
  const base = "panels.teamsPanels.workflows.editor";

  function updateTask(
    phaseIndex: number,
    taskIndex: number,
    update: (
      task: RuntimeTeamWorkflowTaskTemplate,
    ) => RuntimeTeamWorkflowTaskTemplate,
  ) {
    updatePhase(phaseIndex, (phase) => ({
      ...phase,
      task_templates: phase.task_templates.map((task, index) =>
        index === taskIndex ? update(task) : task,
      ),
    }));
  }

  function addPhase() {
    const count = config.phases.length + 1;
    onChange({
      ...config,
      phases: [
        ...config.phases,
        {
          phase_key: `phase-${count}`,
          name: `${translate(`${base}.phaseLabel`)} ${count}`,
          task_templates: [newTask("task-1")],
        },
      ],
    });
  }

  function addTask(phaseIndex: number) {
    const phase = config.phases[phaseIndex];
    if (!phase) {
      return;
    }
    let taskNumber = 1;
    const keys = new Set(phase.task_templates.map((task) => task.task_key));
    while (keys.has(`task-${taskNumber}`)) {
      taskNumber += 1;
    }
    updatePhase(phaseIndex, (current) => ({
      ...current,
      task_templates: [
        ...current.task_templates,
        newTask(`task-${taskNumber}`),
      ],
    }));
  }

  function setGate(phaseIndex: number, gate: RuntimeTeamWorkflowGate | null) {
    const nextConfig = {
      ...config,
      phases: config.phases.map((phase, index) =>
        index === phaseIndex
          ? { ...phase, ...(gate ? { gate } : { gate: undefined }) }
          : phase,
      ),
    };
    if (gate && nextConfig.limits.max_fix_cycles === 0) {
      nextConfig.limits = { ...nextConfig.limits, max_fix_cycles: 1 };
    }
    onChange(nextConfig);
  }

  return (
    <section
      id="team-workflow-editor"
      tabIndex={-1}
      className="space-y-3"
      aria-label={translate(`${base}.phasesTitle`)}
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-sm font-semibold text-foreground">
          {translate(`${base}.phasesTitle`)}
        </h3>
        <Button
          disabled={disabled || config.phases.length >= 32}
          size="sm"
          variant="secondary"
          onClick={addPhase}
        >
          {translate(`${base}.addPhase`)}
        </Button>
      </div>

      {config.phases.map((phase, phaseIndex) => (
        <fieldset
          key={`phase-${phaseIndex}`}
          className="space-y-3 border-l-2 border-border pl-3"
          disabled={disabled}
        >
          <legend className="sr-only">
            {translate(`${base}.phaseLabel`)} {phaseIndex + 1}
          </legend>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-xs font-semibold text-muted-foreground">
              {translate(`${base}.phaseLabel`)} {phaseIndex + 1}
            </span>
            <Button
              disabled={disabled || config.phases.length <= 1}
              size="sm"
              variant="ghost"
              onClick={() =>
                onChange({
                  ...config,
                  phases: config.phases.filter(
                    (_, index) => index !== phaseIndex,
                  ),
                })
              }
            >
              {translate(`${base}.removePhase`)}
            </Button>
          </div>
          <div className="grid gap-3 sm:grid-cols-2">
            <TextInputField
              error={issueFor(
                issues,
                `phases[${phaseIndex}].phase_key`,
                translate,
                base,
              )}
              id={`team-workflow-phase-${phaseIndex}-key`}
              label={translate(`${base}.phaseKey`)}
              maxLength={64}
              value={phase.phase_key}
              onChange={(value) =>
                updatePhase(phaseIndex, (current) => ({
                  ...current,
                  phase_key: value,
                }))
              }
            />
            <TextInputField
              error={issueFor(
                issues,
                `phases[${phaseIndex}].name`,
                translate,
                base,
              )}
              id={`team-workflow-phase-${phaseIndex}-name`}
              label={translate(`${base}.phaseName`)}
              maxLength={128}
              value={phase.name}
              onChange={(value) =>
                updatePhase(phaseIndex, (current) => ({
                  ...current,
                  name: value,
                }))
              }
            />
          </div>

          {phase.task_templates.map((task, taskIndex) => (
            <div
              key={`task-${taskIndex}`}
              className="space-y-3 border-t border-border pt-3"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <h4 className="text-xs font-semibold text-foreground">
                  {translate(`${base}.taskLabel`)} {taskIndex + 1}
                </h4>
                <Button
                  disabled={disabled || phase.task_templates.length <= 1}
                  size="sm"
                  variant="ghost"
                  onClick={() =>
                    updatePhase(phaseIndex, (current) => ({
                      ...current,
                      task_templates: current.task_templates.filter(
                        (_, index) => index !== taskIndex,
                      ),
                    }))
                  }
                >
                  {translate(`${base}.removeTask`)}
                </Button>
              </div>
              <div className="grid gap-3 sm:grid-cols-2">
                <TextInputField
                  error={issueFor(
                    issues,
                    `phases[${phaseIndex}].task_templates[${taskIndex}].task_key`,
                    translate,
                    base,
                  )}
                  id={`team-workflow-phase-${phaseIndex}-task-${taskIndex}-task-key`}
                  label={translate(`${base}.taskKey`)}
                  maxLength={64}
                  value={task.task_key}
                  onChange={(value) =>
                    updateTask(phaseIndex, taskIndex, (current) => ({
                      ...current,
                      task_key: value,
                    }))
                  }
                />
                <TextInputField
                  error={issueFor(
                    issues,
                    `phases[${phaseIndex}].task_templates[${taskIndex}].role`,
                    translate,
                    base,
                  )}
                  id={`team-workflow-phase-${phaseIndex}-task-${taskIndex}-role`}
                  label={translate(`${base}.role`)}
                  maxLength={64}
                  value={task.role}
                  onChange={(value) =>
                    updateTask(phaseIndex, taskIndex, (current) => ({
                      ...current,
                      role: value,
                    }))
                  }
                />
              </div>
              <TextAreaField
                error={issueFor(
                  issues,
                  `phases[${phaseIndex}].task_templates[${taskIndex}].goal_template`,
                  translate,
                  base,
                )}
                id={`team-workflow-phase-${phaseIndex}-task-${taskIndex}-goal-template`}
                label={translate(`${base}.goalTemplate`)}
                maxLength={16_384}
                value={task.goal_template}
                onChange={(value) =>
                  updateTask(phaseIndex, taskIndex, (current) => ({
                    ...current,
                    goal_template: value,
                  }))
                }
              />
              <div className="grid gap-3 sm:grid-cols-2">
                <TextAreaField
                  error={issueFor(
                    issues,
                    `phases[${phaseIndex}].task_templates[${taskIndex}].deliverables`,
                    translate,
                    base,
                  )}
                  id={`team-workflow-phase-${phaseIndex}-task-${taskIndex}-deliverables`}
                  label={translate(`${base}.deliverables`)}
                  value={formatWorkflowList(task.deliverables)}
                  onChange={(value) =>
                    updateTask(phaseIndex, taskIndex, (current) => ({
                      ...current,
                      deliverables: parseWorkflowList(value),
                    }))
                  }
                />
                <TextAreaField
                  error={issueFor(
                    issues,
                    `phases[${phaseIndex}].task_templates[${taskIndex}].depends_on`,
                    translate,
                    base,
                  )}
                  id={`team-workflow-phase-${phaseIndex}-task-${taskIndex}-depends-on`}
                  label={translate(`${base}.dependencies`)}
                  placeholder={translate(`${base}.dependencyPlaceholder`)}
                  value={formatWorkflowList(task.depends_on)}
                  onChange={(value) =>
                    updateTask(phaseIndex, taskIndex, (current) => ({
                      ...current,
                      depends_on: parseWorkflowList(value),
                    }))
                  }
                />
              </div>
              <label className="inline-flex min-h-11 items-center gap-2 text-xs text-foreground">
                <CheckboxInput
                  checked={task.required}
                  onChange={(event) =>
                    updateTask(phaseIndex, taskIndex, (current) => ({
                      ...current,
                      required: event.target.checked,
                    }))
                  }
                />
                {translate(`${base}.required`)}
              </label>
            </div>
          ))}

          <Button
            disabled={
              disabled ||
              config.phases.reduce(
                (count, item) => count + item.task_templates.length,
                0,
              ) >= 500
            }
            size="sm"
            variant="secondary"
            onClick={() => addTask(phaseIndex)}
          >
            {translate(`${base}.addTask`)}
          </Button>

          <div className="border-t border-border pt-3">
            <label className="inline-flex min-h-11 items-center gap-2 text-xs text-foreground">
              <CheckboxInput
                checked={Boolean(phase.gate)}
                onChange={(event) =>
                  setGate(
                    phaseIndex,
                    event.target.checked
                      ? {
                          gate_key: getUniqueWorkflowGateKey(
                            config,
                            phaseIndex,
                          ),
                          condition: "review_verdict == approved",
                          on_fail: "bounded_fix_cycle",
                          reviewer_role: "lead",
                        }
                      : null,
                  )
                }
              />
              {translate(`${base}.enableGate`)}
            </label>
            {phase.gate ? (
              <GateFields
                gate={phase.gate}
                issues={issues}
                phaseIndex={phaseIndex}
                setGate={(gate) => setGate(phaseIndex, gate)}
                translate={translate}
              />
            ) : null}
          </div>
        </fieldset>
      ))}
    </section>
  );
}

function GateFields({
  gate,
  issues,
  phaseIndex,
  setGate,
  translate,
}: {
  gate: RuntimeTeamWorkflowGate;
  issues: readonly WorkflowValidationIssue[];
  phaseIndex: number;
  setGate: (gate: RuntimeTeamWorkflowGate) => void;
  translate: Translate;
}) {
  const base = "panels.teamsPanels.workflows.editor";
  return (
    <div className="mt-2 grid gap-3 sm:grid-cols-2">
      <TextInputField
        error={issueFor(
          issues,
          `phases[${phaseIndex}].gate.gate_key`,
          translate,
          base,
        )}
        id={`team-workflow-phase-${phaseIndex}-gate-gate-key`}
        label={translate(`${base}.gateKey`)}
        maxLength={64}
        value={gate.gate_key}
        onChange={(value) => setGate({ ...gate, gate_key: value })}
      />
      <label className="grid gap-1.5 text-xs font-medium text-foreground">
        {translate(`${base}.gateCondition`)}
        <select
          id={`team-workflow-phase-${phaseIndex}-gate-condition`}
          aria-invalid={Boolean(
            issueFor(
              issues,
              `phases[${phaseIndex}].gate.condition`,
              translate,
              base,
            ),
          )}
          className="min-h-11 rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
          value={gate.condition}
          onChange={(event) =>
            setGate({ ...gate, condition: event.target.value })
          }
        >
          <option value="review_verdict == approved">
            {translate(`${base}.approved`)}
          </option>
          <option value="review_verdict == changes_requested">
            {translate(`${base}.changesRequested`)}
          </option>
          <option value="review_verdict == blocked">
            {translate(`${base}.blocked`)}
          </option>
        </select>
        {issueFor(
          issues,
          `phases[${phaseIndex}].gate.condition`,
          translate,
          base,
        ) ? (
          <span className="text-xs text-accent-orange" role="alert">
            {issueFor(
              issues,
              `phases[${phaseIndex}].gate.condition`,
              translate,
              base,
            )}
          </span>
        ) : null}
      </label>
      <TextInputField
        error={issueFor(
          issues,
          `phases[${phaseIndex}].gate.reviewer_role`,
          translate,
          base,
        )}
        id={`team-workflow-phase-${phaseIndex}-gate-reviewer-role`}
        label={translate(`${base}.reviewerRole`)}
        maxLength={64}
        value={gate.reviewer_role ?? ""}
        onChange={(value) => setGate({ ...gate, reviewer_role: value })}
      />
      <p className="self-center text-xs leading-5 text-muted-foreground">
        {translate(`${base}.gateFailurePolicy`)}
      </p>
    </div>
  );
}

function newTask(taskKey: string): RuntimeTeamWorkflowTaskTemplate {
  return {
    task_key: taskKey,
    role: "lead",
    goal_template: "",
    deliverables: [],
    depends_on: [],
    required: true,
  };
}
