export type RuntimeRoleSpecWorkingStyle = {
  approach?: string;
  verbosity?: string;
  autonomy?: string;
};

export type RuntimeRoleSpecOutputContract = {
  required_sections?: string[];
  format?: "markdown" | "json" | "text" | string;
};

export type RuntimeRoleSpecReviewPolicy = {
  self_review_required?: boolean;
  evidence_required?: boolean;
};

export type RuntimeRoleSpecToolPolicy = {
  allowlist?: string[];
  denylist?: string[];
  inherit_team_policy?: boolean;
};

export type RuntimeRoleSpecSkillPolicy = {
  mode?: "auto" | "preferred" | "required" | string;
  preferred?: string[];
  required?: string[];
};

export type RuntimeRoleSpecModelPreference = {
  provider?: string;
  model?: string;
  reasoning_effort?: string;
};

export type RuntimeRoleSpecContextPolicy = {
  include_task_context?: boolean;
  include_team_digest?: boolean;
  include_dependency_outcomes?: boolean;
  max_context_budget?: number;
};

/**
 * Single embedded role schema for Team Template members. It is copied into a
 * Template member at edit time and frozen with the published revision; it is
 * not a live reference to an external registry.
 */
export type RuntimeRoleSpec = {
  schema_version: number;
  name: string;
  description?: string;
  role_prompt?: string;
  responsibilities?: string[];
  expertise?: string[];
  working_style?: RuntimeRoleSpecWorkingStyle;
  decision_policy?: string[];
  output_contract?: RuntimeRoleSpecOutputContract;
  review_policy?: RuntimeRoleSpecReviewPolicy;
  tool_policy?: RuntimeRoleSpecToolPolicy;
  skill_policy?: RuntimeRoleSpecSkillPolicy;
  model_preference?: RuntimeRoleSpecModelPreference;
  context_policy?: RuntimeRoleSpecContextPolicy;
  read_only?: boolean;
  permission_mode?: string;
  sandbox?: string;
  max_turns?: number;
  completion_requirement?: string;
};

export type RuntimeRolePreset = {
  key: string;
  name?: string;
  version: number;
  role: RuntimeRoleSpec;
};

export type RuntimeTeamRolePresetsResponse = {
  presets: RuntimeRolePreset[];
  count: number;
  request_id?: string;
};
