import type {
  RuntimeTeamTemplateCapabilities,
  RuntimeTeamProductConfig,
} from "./team-product-core";

export type RuntimeTeamTemplate = {
  id: string;
  owner_id: string;
  workspace_id: string;
  name: string;
  description?: string;
  status?: "draft" | "published" | "archived" | string;
  version: number;
  published_version?: number;
  config: Record<string, unknown>;
  archived_at?: string | null;
  created_at: string;
  updated_at: string;
};

export type RuntimeTeamTemplateFinding = {
  path: string;
  code: string;
  message: string;
  severity: "error" | "warning" | "info" | string;
};

export type RuntimeTeamTemplateValidationReport = {
  template_id: string;
  version: number;
  valid: boolean;
  findings: RuntimeTeamTemplateFinding[];
};

export type RuntimeTeamTemplateVersion = {
  id: string;
  template_id: string;
  version: number;
  schema_version: number;
  config: Record<string, unknown>;
  content_hash: string;
  created_by: string;
  created_at: string;
  published: boolean;
};

export type RuntimeTeamMemberBinding = {
  id: string;
  workspace_id: string;
  user_id: string;
  member_key: string;
  display_name?: string;
  capacity: number;
  enabled: boolean;
  version: number;
  created_at: string;
  updated_at: string;
};

export type RuntimeTeamMemberBindingsResponse = {
  bindings: RuntimeTeamMemberBinding[];
  count: number;
  limit?: number;
  capabilities?: Record<string, string>;
  request_id?: string;
};

export type RuntimeTeamMemberBindingResponse = {
  binding: RuntimeTeamMemberBinding;
  capabilities?: Record<string, string>;
  request_id?: string;
};

export type RuntimeDeleteTeamMemberBindingResponse = {
  binding_id: string;
  deleted: boolean;
  capabilities?: Record<string, string>;
  request_id?: string;
};

export type RuntimeCreateTeamMemberBindingRequest = {
  user_id: string;
  member_key: string;
  display_name?: string;
  capacity: number;
  enabled?: boolean;
};

export type RuntimeUpdateTeamMemberBindingRequest =
  RuntimeCreateTeamMemberBindingRequest & {
    expected_version: number;
  };

export type RuntimeTeamTemplateValidationResponse = {
  validation: RuntimeTeamTemplateValidationReport;
  capabilities?: RuntimeTeamTemplateCapabilities;
  request_id?: string;
};

export type RuntimeTeamComposerProvenance = {
  request_id: string;
  adapter: string;
  lead_session_id: string;
  provider: string;
  model: string;
  reasoning_effort: string;
  trace_id?: string;
};

export type RuntimeTeamComposerRoleSuggestion = {
  role: string;
  member_key: string;
  display_name: string;
  rationale?: string;
};

export type RuntimeTeamComposerProposal = {
  schema_version: number;
  template: RuntimeTeamProductConfig;
  role_suggestions?: RuntimeTeamComposerRoleSuggestion[];
  risks?: RuntimeTeamTemplateFinding[];
  gaps?: RuntimeTeamTemplateFinding[];
  provenance: RuntimeTeamComposerProvenance;
  content_hash: string;
  findings?: RuntimeTeamTemplateFinding[];
};

export type RuntimeComposeTeamTemplateRequest = {
  prompt: string;
  provider?: string;
  model?: string;
  reasoning_effort?: string;
  lead_session_id?: string;
};

export type RuntimeTeamTemplateComposeResponse = {
  proposal: RuntimeTeamComposerProposal;
  canonical_proposal?: RuntimeTeamComposerProposal;
  valid: boolean;
  findings: RuntimeTeamTemplateFinding[];
  template_id?: string;
  expected_version?: number;
  provenance: RuntimeTeamComposerProvenance;
  capabilities?: RuntimeTeamTemplateCapabilities;
  composer?: {
    adapter: string;
    tools_enabled: boolean;
    skills_enabled: boolean;
    persisted: boolean;
  };
  request_id?: string;
};

export type RuntimeTeamTemplatePublishResponse = {
  template: RuntimeTeamTemplate;
  version: number;
  revision: RuntimeTeamTemplateVersion;
  capabilities?: RuntimeTeamTemplateCapabilities;
  request_id?: string;
};

export type RuntimeTeamTemplateVersionResponse = {
  revision: RuntimeTeamTemplateVersion;
  capabilities?: RuntimeTeamTemplateCapabilities;
  request_id?: string;
};

export type RuntimeValidateTeamTemplateRequest = {
  expected_version?: number;
};

export type RuntimePublishTeamTemplateRequest = {
  expected_version: number;
};

export type RuntimeTeamTemplateArchiveResponse = {
  template_id: string;
  archived: boolean;
  request_id?: string;
};

export type RuntimeTeamTemplateResponse = {
  template: RuntimeTeamTemplate;
  capabilities?: RuntimeTeamTemplateCapabilities;
  request_id?: string;
};

export type RuntimeTeamTemplatesResponse = {
  templates: RuntimeTeamTemplate[];
  count: number;
  limit?: number;
  capabilities?: RuntimeTeamTemplateCapabilities;
  request_id?: string;
};

export type RuntimeCreateTeamTemplateRequest = {
  name: string;
  description?: string;
  config: RuntimeTeamProductConfig;
};

export type RuntimeUpdateTeamTemplateRequest =
  RuntimeCreateTeamTemplateRequest & {
    expected_version: number;
  };
