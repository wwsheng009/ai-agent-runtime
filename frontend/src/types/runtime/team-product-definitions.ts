import type {
  RuntimeTeamDefinitionCapabilities,
  RuntimeTeamProductConfig,
} from "./team-product-core";
import type {
  RuntimeTeamPlanResolvedProfileReference,
  RuntimeTeamPlanResolvedWorkflowReference,
} from "./team-product-plans";

export type RuntimeTeamDefinition = {
  id: string;
  owner_id: string;
  workspace_id: string;
  name: string;
  description?: string;
  status?: "draft" | "published" | "archived" | string;
  version: number;
  published_version?: number;
  config: RuntimeTeamProductConfig;
  archived_at?: string | null;
  created_at: string;
  updated_at: string;
};

export type RuntimeTeamBlueprintFinding = {
  path: string;
  code: string;
  message: string;
  severity: "error" | "warning" | "info" | string;
};

export type RuntimeTeamBlueprintValidationReport = {
  definition_id: string;
  version: number;
  valid: boolean;
  findings: RuntimeTeamBlueprintFinding[];
};

export type RuntimeTeamDefinitionResolvedProfileReference =
  RuntimeTeamPlanResolvedProfileReference & {
    member_key?: string;
  };

export type RuntimeTeamDefinitionResolvedWorkflowReference =
  RuntimeTeamPlanResolvedWorkflowReference;

export type RuntimeTeamDefinitionVersion = {
  id: string;
  definition_id: string;
  version: number;
  schema_version: number;
  config: RuntimeTeamProductConfig;
  resolved_profiles: RuntimeTeamDefinitionResolvedProfileReference[];
  resolved_workflow?: RuntimeTeamDefinitionResolvedWorkflowReference | null;
  content_hash: string;
  created_by: string;
  created_at: string;
  published: boolean;
};

export type RuntimeTeamMemberBinding = {
  id: string;
  workspace_id: string;
  user_id: string;
  profile_key: string;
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
  profile_key: string;
  display_name?: string;
  capacity: number;
  enabled?: boolean;
};

export type RuntimeUpdateTeamMemberBindingRequest =
  RuntimeCreateTeamMemberBindingRequest & {
    expected_version: number;
  };

export type RuntimeTeamDefinitionValidationResponse = {
  validation: RuntimeTeamBlueprintValidationReport;
  capabilities?: RuntimeTeamDefinitionCapabilities;
  request_id?: string;
};

export type RuntimeTeamDefinitionPublishResponse = {
  definition: RuntimeTeamDefinition;
  version: number;
  revision: RuntimeTeamDefinitionVersion;
  capabilities?: RuntimeTeamDefinitionCapabilities;
  request_id?: string;
};

export type RuntimeTeamDefinitionVersionResponse = {
  revision: RuntimeTeamDefinitionVersion;
  capabilities?: RuntimeTeamDefinitionCapabilities;
  request_id?: string;
};

export type RuntimeValidateTeamDefinitionRequest = {
  expected_version?: number;
};

export type RuntimePublishTeamDefinitionRequest = {
  expected_version: number;
};

export type RuntimeTeamDefinitionArchiveResponse = {
  definition_id: string;
  archived: boolean;
  request_id?: string;
};

export type RuntimeTeamDefinitionResponse = {
  definition: RuntimeTeamDefinition;
  capabilities?: RuntimeTeamDefinitionCapabilities;
  request_id?: string;
};

export type RuntimeTeamDefinitionsResponse = {
  definitions: RuntimeTeamDefinition[];
  count: number;
  limit?: number;
  capabilities?: RuntimeTeamDefinitionCapabilities;
  request_id?: string;
};

export type RuntimeCreateTeamDefinitionRequest = {
  name: string;
  description?: string;
  config: RuntimeTeamProductConfig;
};

export type RuntimeUpdateTeamDefinitionRequest =
  RuntimeCreateTeamDefinitionRequest & {
    expected_version: number;
  };
