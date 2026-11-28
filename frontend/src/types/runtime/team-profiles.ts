/**
 * Reusable Team role configuration. This is intentionally separate from the
 * runtime/session Agent Profile types: it contains role composition inputs,
 * not a session identity or a provider authorization grant.
 */
export type RuntimeTeammateProfileWorkingStyle = {
  approach?: string;
  verbosity?: string;
  autonomy?: string;
};

export type RuntimeTeammateProfileOutputContract = {
  required_sections?: string[];
  format?: "markdown" | "json" | "text" | string;
};

export type RuntimeTeammateProfileReviewPolicy = {
  self_review_required?: boolean;
  evidence_required?: boolean;
};

export type RuntimeTeammateProfileToolPolicy = {
  allowlist?: string[];
  denylist?: string[];
  inherit_team_policy?: boolean;
};

export type RuntimeTeammateProfileSkillPolicy = {
  mode?: "auto" | "preferred" | "required" | string;
  preferred?: string[];
  required?: string[];
};

export type RuntimeTeammateProfileModelPreference = {
  provider?: string;
  model?: string;
  reasoning_effort?: string;
};

export type RuntimeTeammateProfileContextPolicy = {
  include_task_context?: boolean;
  include_team_digest?: boolean;
  include_dependency_outcomes?: boolean;
  max_context_budget?: number;
};

export type RuntimeTeammateProfile = {
  schema_version: number;
  profile_key: string;
  name: string;
  description?: string;
  role_prompt?: string;
  responsibilities?: string[];
  expertise?: string[];
  working_style?: RuntimeTeammateProfileWorkingStyle;
  decision_policy?: string[];
  output_contract?: RuntimeTeammateProfileOutputContract;
  review_policy?: RuntimeTeammateProfileReviewPolicy;
  tool_policy?: RuntimeTeammateProfileToolPolicy;
  skill_policy?: RuntimeTeammateProfileSkillPolicy;
  model_preference?: RuntimeTeammateProfileModelPreference;
  context_policy?: RuntimeTeammateProfileContextPolicy;
};

export type RuntimeTeamProfileStatus =
  | "draft"
  | "published"
  | "archived"
  | string;

export type RuntimeTeamProfile = {
  id: string;
  owner_id: string;
  workspace_id: string;
  profile_key: string;
  name: string;
  description?: string;
  status: RuntimeTeamProfileStatus;
  latest_version: number;
  published_version?: number;
  created_at: string;
  updated_at: string;
  archived_at?: string | null;
};

export type RuntimeTeamProfileVersion = {
  id: string;
  profile_id: string;
  version: number;
  schema_version: number;
  config: RuntimeTeammateProfile;
  content_hash: string;
  created_by: string;
  created_at: string;
  published: boolean;
};

export type RuntimeBuiltInTeamProfile = {
  built_in: boolean;
  version: number;
  config: RuntimeTeammateProfile;
};

export type RuntimeTeamProfileResponse = {
  profile: RuntimeTeamProfile;
  version: RuntimeTeamProfileVersion;
  request_id?: string;
  source_profile_key?: string;
  source_profile_version?: number;
};

export type RuntimeTeamProfileVersionResponse = {
  version: RuntimeTeamProfileVersion;
  request_id?: string;
};

export type RuntimeTeamProfilesResponse = {
  profiles: RuntimeTeamProfile[];
  built_in_profiles: RuntimeBuiltInTeamProfile[];
  count: number;
  limit?: number;
  request_id?: string;
};

export type RuntimeTeamProfileVersionsResponse = {
  profile_id: string;
  versions: RuntimeTeamProfileVersion[];
  count: number;
  request_id?: string;
};

export type RuntimeCreateTeamProfileRequest = {
  config: RuntimeTeammateProfile;
};

export type RuntimeUpdateTeamProfileRequest = {
  expected_version: number;
  config: RuntimeTeammateProfile;
};

export type RuntimePublishTeamProfileRequest = {
  expected_version: number;
  version?: number;
};

export type RuntimeCloneTeamProfileRequest = {
  profile_key?: string;
  name?: string;
  description?: string;
  source_version?: number;
};

export type RuntimeCloneBuiltInTeamProfileRequest = {
  profile_key?: string;
  name?: string;
  description?: string;
};

export type RuntimeTeamProfileListQuery = {
  limit?: number;
  status?: RuntimeTeamProfileStatus;
  signal?: AbortSignal;
};
