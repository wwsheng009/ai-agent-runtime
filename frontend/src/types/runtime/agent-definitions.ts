export type RuntimePortableAgentDefinition = {
  name: string;
  description?: string;
  tools?: string[];
  disallowedTools?: string[];
  permissionMode?: string;
  skills?: string[];
  model?: string;
  provider?: string;
  reasoning_effort?: string;
  read_only?: boolean;
  sandbox?: string;
  max_turns?: number;
  completionRequirement?: string;
  body?: string;
  source_path?: string;
  source?: string;
  warnings?: string[];
};

export type RuntimeAgentDefinitionListResponse = {
  action: "list";
  source: string;
  count: number;
  names: string[];
  text?: string;
};

export type RuntimeAgentDefinitionShowResponse = {
  action: "show";
  source: string;
  name: string;
  definition: RuntimePortableAgentDefinition;
  text?: string;
};
