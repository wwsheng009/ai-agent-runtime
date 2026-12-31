export type RuntimeConfigDocumentSection = {
  key: string;
  kind: string;
  item_count?: number;
};

export type RuntimeConfigDocumentRuntimeImpact = {
  changed_paths?: string[];
  hot_reload_paths?: string[];
  restart_required_paths?: string[];
  inactive_paths?: string[];
  applied_paths?: string[];
  /** 每个变更 key 预计写入的层（origin 层或新 key 的默认写层）。 */
  path_layers?: Record<string, string>;
};

export type RuntimeConfigDocumentLayer = {
  kind: string;
  path: string;
  present: boolean;
  read_only?: boolean;
  /** 专用补充文档（当前为 providers.yaml）。 */
  fragment?: boolean;
  /** 补充文档所属 section（providers）。 */
  section?: string;
};

export type RuntimeConfigDocument = {
  privacy_defaults?: { enabled: boolean; rules: { kind: string; pattern: string; replacement?: string; enabled?: boolean }[] };
  path: string;
  format: string;
  raw: string;
  parsed: unknown;
  sections?: RuntimeConfigDocumentSection[];
  size_bytes: number;
  updated_at?: string;
  warnings?: string[];
  restart_required?: boolean;
  supports_structured_save?: boolean;
  runtime_impact?: RuntimeConfigDocumentRuntimeImpact;
  /** 分层配置的候选文件与来源层。 */
  layers?: RuntimeConfigDocumentLayer[];
  origins?: Record<string, string>;
};

export type RuntimeConfigDocumentResponse = {
  document: RuntimeConfigDocument;
};

export type RuntimeConfigDocumentSaveRequest = {
  raw?: string;
  parsed?: unknown;
  mode?: "raw" | "structured";
  changed_by?: string;
};

export type RuntimeConfigDocumentSaveResponse = {
  saved: boolean;
  document: RuntimeConfigDocument;
};

/** 工作区设置「最大步骤数」保存：写后端 runtime 内存快照 + 配置文件。 */
export type RuntimeAgentMaxStepsSaveRequest = {
  max_steps: number;
};

export type RuntimeAgentMaxStepsSaveResponse = {
  updated: boolean;
  max_steps: number;
  config_file: string;
};

/** runtime 配置文件（runtime.yaml）的一层：候选文件、是否存在、是否只读。 */
export type RuntimeConfigLayer = {
  kind: string;
  path: string;
  present: boolean;
  /** 只读层只提供默认值（发行包/仓库自带），写入会落到可写层。 */
  read_only?: boolean;
};

/** 读取后端缺省的「最大步骤数」：runtime 内存快照里的 agent.maxSteps + 来源配置文件路径。 */
export type RuntimeAgentMaxStepsResponse = {
  /** 后端接受的取值上限（0 = 不限制）。 */
  limit: number;
  max_steps: number;
  config_file: string;
  /** runtime.yaml 的层栈（分层）：候选文件、只读层与写入目标。 */
  layers?: RuntimeConfigLayer[];
};

/**
 * 审批解释模式：进程级临时开关，决定审批「解释」按钮是否/何时真的调用模型。
 *
 * - off：只用规则摘要，永不调用模型；
 * - on_demand（默认）：用户点「解释」时才调用一次模型；
 * - pre_generate：审批出现时后台预生成，点击「解释」直接命中缓存。
 */
export type RuntimeApprovalExplainMode = "off" | "on_demand" | "pre_generate";

/**
 * GET/PUT `/api/runtime/config/approval-explain` 的响应。
 *
 * 该开关**不持久化**：runtime 重启后回到环境变量或默认值；PUT 响应带 `updated: true`。
 */
export type RuntimeApprovalExplainSettingsResponse = {
  mode: RuntimeApprovalExplainMode;
  supported_modes: RuntimeApprovalExplainMode[];
  updated?: boolean;
};

export type RuntimeApprovalExplainSettingsSaveRequest = {
  mode: RuntimeApprovalExplainMode;
};

/**
 * `shell:` 段（runtime.yaml）：命令执行使用哪个 shell。
 *
 * 设计见 docs/plan/windows-posix-shell-detection-and-config-plan-20261104.md §4/§9。
 * 候选 ID 是稳定标识（git-bash / msys-bash / busybox / wsl / pwsh / powershell / cmd）。
 */
export type RuntimeShellSettings = {
  auto_detect: boolean;
  /** 生效的候选链（未显式配置时为内置缺省链）。 */
  prefer: string[];
  /** 配置里显式写下的候选链；空数组表示走内置缺省链。 */
  configured_prefer?: string[];
  path: string;
  probe_timeout: string;
  strict_probe: boolean;
  script_delivery: "stdin" | "argv" | string;
  env?: Record<string, string>;
};

export type RuntimeShellCandidateStatus = "pass" | "fail" | "skip";

/** 候选矩阵的一行：探针是否通过、路径与失败原因。 */
export type RuntimeShellCandidate = {
  id: string;
  status: RuntimeShellCandidateStatus;
  path?: string;
  reason?: string;
  version?: string;
  dialect?: string;
  dialect_label?: string;
  probe_ms?: number;
  /** 被已知陷阱规则跳过（WSL 启动器）。 */
  guard?: boolean;
};

/** 当前实际生效的 shell。 */
export type RuntimeShellEffective = {
  id: string;
  path: string;
  version?: string;
  dialect: string;
  source: string;
  probe_ms: number;
};

export type RuntimeShellSettingsResponse = RuntimeShellSettings & {
  effective?: RuntimeShellEffective;
  candidates?: RuntimeShellCandidate[];
  config_path?: string;
  writable?: boolean;
  supported_ids?: string[];
  updated?: boolean;
  error?: string;
  scope?: string;
  workspace_path?: string;
  directory_id?: string;
};

export type RuntimeShellSettingsScope = {
  workspace_path?: string;
  directory_id?: string;
  scope?: "workspace" | "user" | string;
};

/** PUT 请求：未提供的字段保持当前值。 */
export type RuntimeShellSettingsSaveRequest = Partial<RuntimeShellSettings> & RuntimeShellSettingsScope;

/** memory.mode：关闭 / 只观察 / 抽取并注入。 */
export type RuntimeMemoryMode = "off" | "shadow" | "on";

/** memory.tools.enabled：是否向 LLM 暴露记忆工具（仍需 mode=on）。 */
export type RuntimeMemoryToolsSettings = {
  enabled: boolean;
};

/** memory.generation / consolidation / dreaming 的 provider/model/reasoning 路由。 */
export type RuntimeMemoryProviderRoute = {
  provider: string;
  model: string;
  reasoning_effort: string;
};

export type RuntimeMemoryProviderSettings = {
  mode: RuntimeMemoryMode;
  tools: RuntimeMemoryToolsSettings;
  generation: RuntimeMemoryProviderRoute;
  consolidation: RuntimeMemoryProviderRoute;
  dreaming: RuntimeMemoryProviderRoute;
};

export type RuntimeMemoryProviderRoutePatch = {
  provider?: string;
  model?: string;
  reasoning_effort?: string;
};

export type RuntimeMemoryProviderPatch = {
  mode?: RuntimeMemoryMode;
  tools?: Partial<RuntimeMemoryToolsSettings>;
  generation?: RuntimeMemoryProviderRoutePatch;
  consolidation?: RuntimeMemoryProviderRoutePatch;
  dreaming?: RuntimeMemoryProviderRoutePatch;
};

export type RuntimeMemoryProviderOption = {
  name: string;
  enabled: boolean;
  default_model?: string;
  models: string[];
};

export type RuntimeMemorySettingsResponse = {
  workspace_path?: string;
  config_path?: string;
  scope?: "workspace" | "user" | string;
  settings: RuntimeMemoryProviderSettings;
  providers: RuntimeMemoryProviderOption[];
  reasoning_efforts?: string[];
  updated?: boolean;
  changed?: boolean;
  restart_required?: boolean;
  warnings?: string[];
};

export type RuntimeMemorySettingsSaveRequest = RuntimeMemoryProviderPatch & {
  workspace_path?: string;
  scope?: "workspace" | "user";
};

export type RuntimeAgentRoutePreviewParent = {
  provider?: string;
  model?: string;
  reasoning_effort?: string;
  max_tokens?: number;
  timeout?: string;
};

export type RuntimeAgentRoutePreviewTask = {
  role?: string;
  /** 任务类型（12 类封闭枚举；与 role 并存，task_type 优先命中 task_types 配置）。 */
  task_type?: string;
  /** 任务主体（用于展示与启发式判断的可读描述）。 */
  task_subject?: string;
  goal?: string;
  difficulty?: string;
  difficulty_rationale?: string;
  provider?: string;
  model?: string;
  reasoning_effort?: string;
  budget_tokens?: number;
  timeout?: string;
  read_only?: boolean;
};

export type RuntimeAgentRoutePreviewRequest = {
  document: RuntimeConfigDocumentSaveRequest;
  scope?: "auto" | "subagent" | "team";
  workflow?: string;
  parent?: RuntimeAgentRoutePreviewParent;
  task?: RuntimeAgentRoutePreviewTask;
};

export type RuntimeAgentRoutePreviewDecision = {
  difficulty?: string;
  difficulty_source?: string;
  difficulty_rationale?: string;
  /** 命中的任务类型（回显；未声明时为空）。 */
  task_type?: string;
  task_subject?: string;
  provider?: string;
  model?: string;
  reasoning_effort?: string;
  max_tokens?: number;
  timeout?: string;
  source?: string;
  warnings?: string[];
  fallback_used?: boolean;
  fallback_reason?: string;
};

export type RuntimeAgentRoutePreviewResult = {
  scope: "subagent" | "team";
  routing_source: "subagent" | "team_independent" | "subagent_inherited";
  routing_enabled: boolean;
  parent: RuntimeAgentRoutePreviewParent;
  decision: RuntimeAgentRoutePreviewDecision;
};

export type RuntimeAgentRoutePreviewResponse = {
  route: RuntimeAgentRoutePreviewResult;
};
