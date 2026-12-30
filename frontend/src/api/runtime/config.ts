import type {
  RuntimeAgentRoutePreviewRequest,
  RuntimeAgentRoutePreviewResponse,
  RuntimeAgentMaxStepsResponse,
  RuntimeAgentMaxStepsSaveRequest,
  RuntimeAgentMaxStepsSaveResponse,
  RuntimeApprovalExplainSettingsResponse,
  RuntimeApprovalExplainSettingsSaveRequest,
  RuntimeConfigDocumentResponse,
  RuntimeConfigDocumentSaveRequest,
  RuntimeConfigDocumentSaveResponse,
  RuntimeMemorySettingsResponse,
  RuntimeMemorySettingsSaveRequest,
  RuntimeServiceRestartResponse,
  RuntimeServiceStatusResponse,
  RuntimeShellSettingsResponse,
  RuntimeShellSettingsSaveRequest,
} from "@/types/runtime";

import { buildRuntimeUrl, fetchRuntimeJson } from "./shared";

const runtimeConfigDocumentUrl = buildRuntimeUrl("/api/runtime/config/document");
const runtimeConfigPreviewUrl = buildRuntimeUrl("/api/runtime/config/document/preview");
const runtimeAgentRoutePreviewUrl = buildRuntimeUrl(
  "/api/runtime/config/document/agent-route-preview",
);
const runtimeSkillsConfigWriteUrl = buildRuntimeUrl("/api/runtime/skills/config/write");
const runtimeAgentMaxStepsUrl = buildRuntimeUrl(
  "/api/runtime/config/agent/max-steps",
);
const runtimeApprovalExplainUrl = buildRuntimeUrl(
  "/api/runtime/config/approval-explain",
);
const runtimeShellUrl = buildRuntimeUrl("/api/runtime/config/shell");
const runtimeShellProbeUrl = buildRuntimeUrl("/api/runtime/config/shell/probe");
const runtimeMemorySettingsUrl = buildRuntimeUrl(
  "/api/runtime/config/memory",
);
const runtimeServiceUrl = buildRuntimeUrl("/api/runtime/service");
const runtimeServiceRestartUrl = buildRuntimeUrl("/api/runtime/service/restart");

export class InvalidConfigDocumentError extends Error {}

// A successful HTTP response alone must never replace a draft with an empty document.
function readConfigDocument(response: RuntimeConfigDocumentResponse) {
  const document = response?.document;
  if (typeof document?.raw !== "string" || document.parsed === undefined) {
    throw new InvalidConfigDocumentError("Incomplete runtime configuration document");
  }
  return document;
}

export async function getRuntimeConfigDocument() {
  const response = await fetchRuntimeJson<RuntimeConfigDocumentResponse>(
    runtimeConfigDocumentUrl,
  );
  return readConfigDocument(response);
}

export async function saveRuntimeConfigDocument(
  request: RuntimeConfigDocumentSaveRequest,
) {
  const response = await fetchRuntimeJson<RuntimeConfigDocumentSaveResponse>(
    runtimeConfigDocumentUrl,
    {
      method: "PUT",
      headers: {
        "Content-Type": "application/json",
      },
      body: JSON.stringify(request),
    },
  );
  return readConfigDocument(response);
}

export async function writeRuntimeConfigDocument(
  request: RuntimeConfigDocumentSaveRequest,
) {
  const response = await fetchRuntimeJson<RuntimeConfigDocumentSaveResponse>(
    runtimeSkillsConfigWriteUrl,
    {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
      },
      body: JSON.stringify(request),
    },
  );
  return readConfigDocument(response);
}

export async function previewRuntimeConfigDocument(
  request: RuntimeConfigDocumentSaveRequest,
) {
  const response = await fetchRuntimeJson<RuntimeConfigDocumentResponse>(
    runtimeConfigPreviewUrl,
    {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
      },
      body: JSON.stringify(request),
    },
  );
  return readConfigDocument(response);
}

/**
 * 保存「最大步骤数」到后端：runtime 内存快照与 runtime 配置文件一起更新。
 *
 * 前端本地设置仍会随每轮 chat 请求带上 max_steps（对下一轮立即生效），
 * 这里负责让后端缺省值（请求未指定 max_steps 时）与配置文件保持一致。
 */
export async function saveRuntimeAgentMaxSteps(
  request: RuntimeAgentMaxStepsSaveRequest,
) {
  return fetchRuntimeJson<RuntimeAgentMaxStepsSaveResponse>(
    runtimeAgentMaxStepsUrl,
    {
      method: "PUT",
      headers: {
        "Content-Type": "application/json",
      },
      body: JSON.stringify(request),
    },
  );
}

/**
 * 读取后端缺省的最大步骤数（runtime 内存快照里的 agent.maxSteps）与来源配置文件路径。
 *
 * 该值只影响「请求未携带 max_steps」时；工作区设置会随每轮请求携带自己的值，
 * 因此这里读到的数字用于显示服务端缺省，而不是本轮生效值。
 */
export async function getRuntimeAgentMaxSteps() {
  return fetchRuntimeJson<RuntimeAgentMaxStepsResponse>(runtimeAgentMaxStepsUrl);
}

/**
 * 读取 `shell:` 段：生效值、候选矩阵与写入目标（GET `/api/runtime/config/shell`）。
 *
 * 只读：后端不会因为这次读取改动任何配置。
 */
export async function getRuntimeShellSettings(workspacePath?: string) {
  const target = workspacePath?.trim();
  const url = target
    ? `${runtimeShellUrl}?workspace_path=${encodeURIComponent(target)}&scope=workspace`
    : runtimeShellUrl;
  return fetchRuntimeJson<RuntimeShellSettingsResponse>(url);
}

/**
 * 保存 `shell:` 段。未提供的字段保持当前值；非法值后端返回 400 且不改内存。
 */
export async function saveRuntimeShellSettings(
  request: RuntimeShellSettingsSaveRequest,
  workspacePath?: string,
) {
  const target = workspacePath?.trim();
  const body = target
    ? { ...request, workspace_path: target, scope: "workspace" }
    : { ...request, scope: "user" };
  return fetchRuntimeJson<RuntimeShellSettingsResponse>(runtimeShellUrl, {
    method: "PUT",
    headers: {
      "Content-Type": "application/json",
    },
    body: JSON.stringify(body),
  });
}

/**
 * 强制重探候选链并返回新矩阵（设置页「检测」按钮）。
 *
 * 可携带草稿配置，用于在保存前预览顺序调整的效果；不修改任何配置。
 */
export async function probeRuntimeShellSettings(
  request: RuntimeShellSettingsSaveRequest = {},
  workspacePath?: string,
) {
  const target = workspacePath?.trim();
  const body = target
    ? { ...request, workspace_path: target, scope: "workspace" }
    : { ...request, scope: "user" };
  return fetchRuntimeJson<RuntimeShellSettingsResponse>(runtimeShellProbeUrl, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
    },
    body: JSON.stringify(body),
  });
}

/** 读取 memory 模式、工具开关与 provider 路由（runtime.yaml 的 mode/tools/generation/consolidation/dreaming）。 */
export async function getRuntimeMemorySettings(workspacePath?: string) {
  const target = workspacePath?.trim();
  const url = target
    ? `${runtimeMemorySettingsUrl}?workspace_path=${encodeURIComponent(target)}&scope=workspace`
    : runtimeMemorySettingsUrl;
  return fetchRuntimeJson<RuntimeMemorySettingsResponse>(url);
}

/**
 * 保存 memory 模式、工具开关与 provider 路由。未提供的字段保持当前值；显式空串
 * 表示恢复自动路由或继承上游阶段。
 */
export async function saveRuntimeMemorySettings(
  request: RuntimeMemorySettingsSaveRequest,
  workspacePath?: string,
) {
  const target = workspacePath?.trim();
  const body = target
    ? { ...request, workspace_path: target, scope: "workspace" as const }
    : { ...request, scope: "user" as const };
  return fetchRuntimeJson<RuntimeMemorySettingsResponse>(
    runtimeMemorySettingsUrl,
    {
      method: "PUT",
      headers: {
        "Content-Type": "application/json",
      },
      body: JSON.stringify(body),
    },
  );
}

/**
 * 读取审批解释模式（进程级开关）：GET `/api/runtime/config/approval-explain`。
 *
 * `supported_modes` 由后端下发，前端只负责渲染，不写死枚举。
 */
export async function getRuntimeApprovalExplainSettings() {
  return fetchRuntimeJson<RuntimeApprovalExplainSettingsResponse>(
    runtimeApprovalExplainUrl,
  );
}

/**
 * 切换审批解释模式：PUT `/api/runtime/config/approval-explain`。
 *
 * 改动对后续解释立即生效，但**不持久化**（runtime 重启后回到环境变量或默认值）；
 * 非法取值由后端返回 400，前端只做失败提示，不自行校验枚举。
 */
export async function saveRuntimeApprovalExplainSettings(
  request: RuntimeApprovalExplainSettingsSaveRequest,
) {
  return fetchRuntimeJson<RuntimeApprovalExplainSettingsResponse>(
    runtimeApprovalExplainUrl,
    {
      method: "PUT",
      headers: {
        "Content-Type": "application/json",
      },
      body: JSON.stringify(request),
    },
  );
}

export async function previewRuntimeAgentRoute(
  request: RuntimeAgentRoutePreviewRequest,
) {
  const response = await fetchRuntimeJson<RuntimeAgentRoutePreviewResponse>(
    runtimeAgentRoutePreviewUrl,
    {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
      },
      body: JSON.stringify(request),
    },
  );
  return response.route;
}

export async function getRuntimeServiceStatus() {
  const response =
    await fetchRuntimeJson<RuntimeServiceStatusResponse>(runtimeServiceUrl);
  return response.service;
}

export async function restartRuntimeService() {
  const response = await fetchRuntimeJson<RuntimeServiceRestartResponse>(
    runtimeServiceRestartUrl,
    {
      method: "POST",
    },
  );
  return response.restart;
}
