import { describe, expect, it } from "vitest";

import type {
  RuntimeTeamTemplateComposeResponse,
  RuntimeTeamProductConfig,
} from "@/types/runtime";

import {
  buildTeamTemplateComposerRequest,
  canApplyTeamComposerResponse,
  countTeamComposerPromptCharacters,
  teamComposerPromptLimit,
  teamComposerProposalConfig,
  validateTeamTemplateComposerPrompt,
} from "./team-template-composer-state";

const proposalTemplate = {
  schema_version: 1,
  template_key: "backend-review",
  name: "Backend Review",
  description: "Reviews backend changes",
  goal_template: "Review {{user_goal}}",
  planning_mode: "goal_driven",
  lead: {
    schema_version: 1,
    name: "Team Lead",
    role_prompt: "Coordinate the review.",
  },
  members: [
    {
      member_key: "security",
      display_name: "Security Reviewer",
      role: {
        schema_version: 1,
        name: "Security Reviewer",
        role_prompt: "Review security.",
      },
      capacity: 1,
      task_assignment_mode: "pinned-or-role-match",
      enabled: true,
    },
  ],
  limits: { max_teammates: 4, max_tasks: 30, max_replan_cycles: 2 },
  policy: { quality: { require_evidence_for_completion: true } },
} satisfies RuntimeTeamProductConfig;

function composeResponse(
  overrides: Partial<RuntimeTeamTemplateComposeResponse> = {},
): RuntimeTeamTemplateComposeResponse {
  const proposal = {
    schema_version: 1,
    template: proposalTemplate,
    provenance: {
      request_id: "req-1",
      adapter: "llm",
      lead_session_id: "session-1",
      provider: "mdkj",
      model: "gpt-6.3-astra",
      reasoning_effort: "medium",
    },
    content_hash: "hash-1",
  };
  return {
    proposal,
    valid: true,
    findings: [],
    provenance: proposal.provenance,
    ...overrides,
  };
}

describe("team template composer state", () => {
  it("validates required and length-bounded prompts using rune counts", () => {
    expect(validateTeamTemplateComposerPrompt("")).toBe("required");
    expect(validateTeamTemplateComposerPrompt("   \n\t ")).toBe("required");
    expect(validateTeamTemplateComposerPrompt("  design a team  ")).toBeNull();
    expect(
      validateTeamTemplateComposerPrompt("a".repeat(teamComposerPromptLimit)),
    ).toBeNull();
    expect(
      validateTeamTemplateComposerPrompt("😀".repeat(teamComposerPromptLimit)),
    ).toBeNull();
    expect(
      validateTeamTemplateComposerPrompt(
        "a".repeat(teamComposerPromptLimit + 1),
      ),
    ).toBe("too_long");
    expect(countTeamComposerPromptCharacters("  😀ab  ")).toBe(3);
  });

  it("builds a trimmed request and omits blank optional route fields", () => {
    expect(
      buildTeamTemplateComposerRequest({
        prompt: "  Design a backend review team.  ",
        provider: " mdkj ",
        model: " ",
        reasoningEffort: "",
      }),
    ).toEqual({
      prompt: "Design a backend review team.",
      provider: "mdkj",
    });

    expect(
      buildTeamTemplateComposerRequest({
        prompt: "Design a team",
        provider: "mdkj",
        model: "gpt-6.3-astra",
        reasoningEffort: "high",
      }),
    ).toEqual({
      prompt: "Design a team",
      provider: "mdkj",
      model: "gpt-6.3-astra",
      reasoning_effort: "high",
    });
  });

  it("normalizes a proposal template into an editable draft", () => {
    const config = teamComposerProposalConfig(composeResponse());

    expect(config.template_key).toBe("backend-review");
    expect(config.name).toBe("Backend Review");
    expect(config.lead.name).toBe("Team Lead");
    expect(config.members[0]).toMatchObject({
      member_key: "security",
      display_name: "Security Reviewer",
      role: { name: "Security Reviewer", role_prompt: "Review security." },
      capacity: 1,
      enabled: true,
    });
    expect(config.workflow).toBeUndefined();
    expect(config.limits).toEqual({
      max_teammates: 4,
      max_tasks: 30,
      max_replan_cycles: 2,
    });
    expect(config.policy).toEqual({
      quality: { require_evidence_for_completion: true },
    });

    // The returned config must be independent from the response graph.
    (config.policy as { quality: { require_evidence_for_completion: boolean } })
      .quality.require_evidence_for_completion = false;
    expect(proposalTemplate.policy.quality.require_evidence_for_completion).toBe(
      true,
    );
  });

  it("only allows applying a valid proposal without error or blocker findings", () => {
    expect(canApplyTeamComposerResponse(null)).toBe(false);
    expect(canApplyTeamComposerResponse(composeResponse({ valid: false }))).toBe(
      false,
    );
    expect(canApplyTeamComposerResponse(composeResponse())).toBe(true);
    expect(
      canApplyTeamComposerResponse(
        composeResponse({
          findings: [
            {
              path: "template.lead.name",
              code: "invalid_role",
              message: "missing",
              severity: "error",
            },
          ],
        }),
      ),
    ).toBe(false);
    expect(
      canApplyTeamComposerResponse(
        composeResponse({
          findings: [
            {
              path: "template",
              code: "blocked",
              message: "blocked",
              severity: "blocker",
            },
          ],
        }),
      ),
    ).toBe(false);
    expect(
      canApplyTeamComposerResponse(
        composeResponse({
          findings: [
            {
              path: "template",
              code: "note",
              message: "just a warning",
              severity: "warning",
            },
          ],
        }),
      ),
    ).toBe(true);
    expect(
      canApplyTeamComposerResponse(
        composeResponse({
          proposal: {
            ...composeResponse().proposal,
            findings: [
              {
                path: "template.planning_mode",
                code: "invalid_planning_mode",
                message: "invalid planning mode",
                severity: "error",
              },
            ],
          },
        }),
      ),
    ).toBe(false);
  });
});
