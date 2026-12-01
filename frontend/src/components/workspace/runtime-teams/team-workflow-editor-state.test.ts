import { describe, expect, it } from "vitest";

import type { RuntimeTeamWorkflowConfig } from "@/types/runtime";

import {
  createTeamWorkflowDraft,
  getUniqueWorkflowGateKey,
  getWorkflowFieldId,
  normalizeTeamWorkflowConfig,
  parseWorkflowList,
  validateTeamWorkflowConfig,
} from "./team-workflow-editor-state";

const validConfig: RuntimeTeamWorkflowConfig = {
  schema_version: 1,
  workflow_key: "reviewed-delivery",
  name: "Reviewed delivery",
  description: "",
  phases: [
    {
      phase_key: "build",
      name: "Build",
      task_templates: [
        {
          task_key: "implement",
          role: "lead",
          goal_template: "Implement the requested change.",
          deliverables: [],
          depends_on: [],
          required: true,
        },
      ],
    },
  ],
  limits: { max_fix_cycles: 0, max_dynamic_tasks: 0 },
};

describe("team workflow editor state", () => {
  it("creates a schema-v1 draft and copies optional lists defensively", () => {
    const draft = createTeamWorkflowDraft();
    expect(draft).toMatchObject({
      schema_version: 1,
      workflow_key: "",
      name: "",
      limits: { max_fix_cycles: 0, max_dynamic_tasks: 0 },
      phases: [
        {
          phase_key: "build",
          task_templates: [
            {
              task_key: "implement",
              deliverables: [],
              depends_on: [],
            },
          ],
        },
      ],
    });

    const sparseConfig = structuredClone(validConfig);
    delete (
      sparseConfig.phases[0].task_templates[0] as { deliverables?: string[] }
    ).deliverables;
    delete (
      sparseConfig.phases[0].task_templates[0] as { depends_on?: string[] }
    ).depends_on;
    const normalized = normalizeTeamWorkflowConfig(sparseConfig);
    expect(normalized.phases[0].task_templates[0].deliverables).toEqual([]);
    expect(normalized.phases[0].task_templates[0].depends_on).toEqual([]);
  });

  it("validates a canonical workflow and reports field-addressable failures", () => {
    expect(validateTeamWorkflowConfig(validConfig).issues).toEqual([]);

    const invalid = structuredClone(validConfig);
    invalid.workflow_key = "Invalid Key";
    invalid.phases[0].task_templates[0].goal_template = "";
    const result = validateTeamWorkflowConfig(invalid);
    expect(result.issues).toEqual(
      expect.arrayContaining([
        { path: "workflow_key", code: "key" },
        {
          path: "phases[0].task_templates[0].goal_template",
          code: "required",
        },
      ]),
    );
    expect(getWorkflowFieldId(result.issues[1].path)).toContain(
      "team-workflow-phase-0-task-0-goal-template",
    );
  });

  it("rejects forbidden control characters in text fields", () => {
    const invalid = structuredClone(validConfig);
    invalid.phases[0].task_templates[0].goal_template = "unsafe\u0000text";

    expect(validateTeamWorkflowConfig(invalid).issues).toContainEqual({
      path: "phases[0].task_templates[0].goal_template",
      code: "required",
    });
  });

  it("normalizes list fields and generates unique gate keys", () => {
    expect(parseWorkflowList(" first, second \nthird ")).toEqual([
      "first",
      "second",
      "third",
    ]);

    const config = structuredClone(validConfig);
    config.phases.push({
      phase_key: "review--phase",
      name: "Review",
      task_templates: [
        structuredClone(validConfig.phases[0].task_templates[0]),
      ],
      gate: {
        gate_key: "review-review-phase",
        condition: "review_verdict == approved",
        on_fail: "bounded_fix_cycle",
      },
    });
    config.phases.push({
      phase_key: "build",
      name: "Duplicate key example",
      task_templates: [
        structuredClone(validConfig.phases[0].task_templates[0]),
      ],
    });

    expect(getUniqueWorkflowGateKey(config, 0)).toBe("review-build");
    expect(getUniqueWorkflowGateKey(config, 1)).toBe("review-review-phase-2");
    config.phases[0].gate = {
      gate_key: getUniqueWorkflowGateKey(config, 0),
      condition: "review_verdict == approved",
      on_fail: "bounded_fix_cycle",
    };
    expect(getUniqueWorkflowGateKey(config, 2)).toBe("review-build-2");
  });
});
