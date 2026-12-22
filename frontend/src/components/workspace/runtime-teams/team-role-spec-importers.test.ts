import { describe, expect, it } from "vitest";

import { roleSpecFromAgentDefinition } from "./team-role-spec-agentdef";

describe("roleSpecFromAgentDefinition", () => {
  it("copies a file Agent Definition into an embedded RoleSpec", () => {
    const role = roleSpecFromAgentDefinition({
      name: "backend-engineer",
      description: "Implements backend changes",
      body: "Implement the assigned backend change.",
      tools: ["read_file", "edit_file"],
      disallowedTools: ["delete_file"],
      skills: ["go-tests"],
      permissionMode: "accept_edits",
      sandbox: "workspace",
      provider: "mdkj",
      model: "gpt-6.3-astra",
      reasoning_effort: "high",
      read_only: false,
      max_turns: 12,
      completionRequirement: "complete_task",
    });

    expect(role).toMatchObject({
      schema_version: 1,
      name: "backend-engineer",
      description: "Implements backend changes",
      role_prompt: "Implement the assigned backend change.",
      tool_policy: {
        allowlist: ["read_file", "edit_file"],
        denylist: ["delete_file"],
        inherit_team_policy: true,
      },
      skill_policy: {
        mode: "preferred",
        preferred: ["go-tests"],
      },
      model_preference: {
        provider: "mdkj",
        model: "gpt-6.3-astra",
        reasoning_effort: "high",
      },
      permission_mode: "accept_edits",
      sandbox: "workspace",
      read_only: false,
      max_turns: 12,
      completion_requirement: "complete_task",
    });
    expect("profile_ref" in role).toBe(false);
  });

  it("drops empty optional fields instead of inventing values", () => {
    const role = roleSpecFromAgentDefinition({ name: "reviewer" });
    expect(role).toEqual({ schema_version: 1, name: "reviewer" });
  });
});
