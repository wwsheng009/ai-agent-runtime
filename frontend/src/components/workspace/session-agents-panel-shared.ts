// P2-1A：子代理控制面面板的纯派生函数（与组件分离，便于单测）。
//
// 纪律：
//   * 展示名只做「昵称 → 类型 → agent_id」的如实回退，不臆造角色名；
//   * 动作可用性只看后端上报的精确状态：`active|stale` 可停，
//     `closed` 可恢复，`unknown` **不提供任何动作**（不知道就别动）；
//   * 分区沿用 jobs 面板口径（运行中 / 已结束），不按数组下标分页。

import type { SubagentSessionTarget } from "@/components/workspace/trajectory/subagent-session-target";
import type { ParkedTurnTaskCounts } from "@/lib/parked-turn";
import type {
  RuntimeAgentDisplayStatus,
  RuntimeAgentRecord,
  RuntimeAgentStatus,
} from "@/types/runtime";

export type SessionAgentSplit = {
  /** 仍在跑（含失联 stale 与等待审批 / 输入——在跑但被人阻塞，需人工处置）。 */
  running: RuntimeAgentRecord[];
  /** 已结束（closed / unknown，以及容器已停但身份行还没关的 ended）。 */
  settled: RuntimeAgentRecord[];
};

/** 展示名：nickname → agentType → agentId。 */
export function agentDisplayName(agent: RuntimeAgentRecord): string {
  return agent.nickname ?? agent.agentType ?? agent.agentId;
}

export function agentStatusLabelKey(status: RuntimeAgentDisplayStatus): string {
  return `panels.agents.status.${status}`;
}

export function agentStatusToneClass(status: RuntimeAgentDisplayStatus): string {
  switch (status) {
    case "active":
      return "text-accent-primary";
    case "stale":
    case "waiting_approval":
    case "waiting_input":
      return "text-analytics-warning";
    case "closed":
    case "ended":
      return "text-muted-foreground";
    default:
      return "text-muted-foreground";
  }
}

/**
 * active / stale 视为「运行中」（stale 是失联但未关闭，须人工干预）。
 *
 * 等待审批 / 等待输入是「在跑但被人阻塞」，同样不能落进「已结束」分区；
 * `ended` / `closed` / `unknown` 才落到已结束分区。
 */
export function isAgentRunning(status: RuntimeAgentDisplayStatus): boolean {
  return (
    status === "active" ||
    status === "stale" ||
    status === "waiting_approval" ||
    status === "waiting_input"
  );
}

/** 根容器行（当前会话自己）：会话在轮次之间本来就是 idle，不能算「已结束」。 */
export function isRootAgentRecord(agent: RuntimeAgentRecord): boolean {
  return agent.agentType === "root";
}

/**
 * 展示状态：身份状态 + 运行态推导出的 `ended`。
 *
 * 收口纪律：
 *   * 身份终态 / 未知优先（`closed` / `stale` / `unknown` 原样透传）：
 *     `ended` 只描述「容器没在跑」，不得覆盖显式关闭与失联；
 *   * 根容器行不做 `ended` 收敛（轮次之间的 idle 不代表主代理结束）；
 *   * 等待审批 / 等待输入原样透出（在跑但被人阻塞），不得收敛成 `running`
 *     或 `ended`；
 *   * 运行态 `unknown`（后端未上报）→ 回退身份状态，**不臆断已结束**。
 *
 * 修复背景：后端身份行只有在显式 close / reclaim 时才变终态，子代理跑完一轮后
 * 会话行仍是 open → 身份行长期 `active`，面板会一直显示「运行中」。
 */
export function agentDisplayStatus(agent: RuntimeAgentRecord): RuntimeAgentDisplayStatus {
  if (agent.status !== "active") {
    return agent.status;
  }
  if (isRootAgentRecord(agent)) {
    return agent.status;
  }
  if (
    agent.runtimeState === "waiting_approval" ||
    agent.runtimeState === "waiting_input"
  ) {
    return agent.runtimeState;
  }
  if (agent.runtimeState === "idle" || agent.runtimeState === "stopped") {
    return "ended";
  }
  return agent.status;
}

/**
 * 身份行 → 子会话下钻目标（G8：会话 agents 面板的第二下钻入口）。
 *
 * 数据边界：只有后端上报了 `sessionId` 的行才给入口——`agentId` / `agentPath`
 * 是身份图的键，不是 `runtime/events` 的会话键，缺失时宁可不显示入口。
 * 标题栏口径与轨迹入口一致：优先稳定身份路径，回退 agentId；role 取身份类型；
 * status 用展示状态（含 `ended` 收敛），仅作标题栏兜底，不参与数据请求。
 */
export function agentTranscriptTarget(agent: RuntimeAgentRecord): SubagentSessionTarget | null {
  const sessionId = agent.sessionId?.trim();
  if (!sessionId) {
    return null;
  }
  return {
    sessionId,
    agentId: agent.agentPath?.trim() || agent.agentId,
    role: agent.agentType?.trim() || undefined,
    status: agentDisplayStatus(agent),
  };
}

/** 只有精确的 active / stale 才允许 Stop；unknown 不给动作。 */
export function canStopAgent(status: RuntimeAgentStatus): boolean {
  return status === "active" || status === "stale";
}

/** 只有精确的 closed 才允许 Resume。 */
export function canResumeAgent(status: RuntimeAgentStatus): boolean {
  return status === "closed";
}

export function splitSessionAgents(agents: RuntimeAgentRecord[]): SessionAgentSplit {
  const running: RuntimeAgentRecord[] = [];
  const settled: RuntimeAgentRecord[] = [];
  for (const agent of agents) {
    // 分区看**展示状态**：身份行仍是 active 但容器已结束的子代理属于「已结束」，
    // 否则面板会把跑完的子代理一直挂在「运行中」。
    if (isAgentRunning(agentDisplayStatus(agent))) {
      running.push(agent);
    } else {
      settled.push(agent);
    }
  }
  return { running, settled };
}

/**
 * §6.8 托管挂起：把身份行目录投影成「运行中 / 完成 / 异常」三档计数。
 *
 * 口径（只使用后端真实上报的字段，不猜）：
 *   * 运行中 = 展示状态 `active` / `waiting_approval` / `waiting_input`
 *     （容器仍在跑，含等人处置的等待态）；
 *   * 完成 = 展示状态 `closed` / `ended`（身份已关，或容器已停）；
 *   * 异常 = 展示状态 `stale`（失联但未关闭，需人工处置）；
 *   * `unknown`（后端未上报状态）**不归入任何一档**——三档之和允许小于目录
 *     行数，宁可少算也不把「未知」说成「异常」。
 *
 * 边界：这是身份行目录的投影，不是 obligation 的权威计数——挂起文案里的
 * 义务数仍以 `turn.suspended` 的 `obligation_count` 为准。
 *
 * 也不是 `team_tasks` 账本的权威计数：`running` 计的是「子代理身份行仍活跃」，
 * 与 `team_tasks.running`（真有 worker 在执行的 task）不是一回事。一个
 * `ready=2 / running=0` 的 team 完全可能有 2 个活跃子代理身份行，所以呈现层
 * 只能把它讲成「子代理在跑」，不能讲成「任务运行中」。
 */
export function projectParkedTurnTaskCounts(
  agents: readonly RuntimeAgentRecord[],
): ParkedTurnTaskCounts {
  let running = 0;
  let completed = 0;
  let failed = 0;
  for (const agent of agents) {
    const status = agentDisplayStatus(agent);
    if (
      status === "active" ||
      status === "waiting_approval" ||
      status === "waiting_input"
    ) {
      running += 1;
    } else if (status === "closed" || status === "ended") {
      completed += 1;
    } else if (status === "stale") {
      failed += 1;
    }
  }
  return { running, completed, failed };
}

/** agent_path → 面包屑片段（空段剔除；无路径返回 []）。 */
export function agentPathSegments(agentPath: string | null): string[] {
  if (!agentPath) {
    return [];
  }
  return agentPath
    .split("/")
    .map((segment) => segment.trim())
    .filter((segment) => segment !== "");
}

export type AgentMetaFact = {
  key: "model" | "provider" | "workflow" | "team" | "workspace" | "warnings";
  value: string;
};

/**
 * 行内元数据事实：只上报后端真实带回来的字段，缺啥不显示啥
 * （不写「默认模型」之类推断）。
 */
export function agentMetaFacts(agent: RuntimeAgentRecord): AgentMetaFact[] {
  const facts: AgentMetaFact[] = [];
  if (agent.model) {
    facts.push({ key: "model", value: agent.model });
  }
  if (agent.provider) {
    facts.push({ key: "provider", value: agent.provider });
  }
  if (agent.workflow) {
    facts.push({ key: "workflow", value: agent.workflow });
  }
  if (agent.teamId) {
    facts.push({ key: "team", value: agent.teammateId || agent.teamId });
  }
  // 工作目录：只展示后端上报的绑定目录。空值（会话未绑定目录）不渲染该 chip，
  // 绝不回退成服务进程 cwd —— 那会让人以为子代理在某个谁也没选的目录里工作。
  if (agent.workspacePath) {
    facts.push({ key: "workspace", value: agent.workspacePath });
  }
  if (agent.routeWarnings.length > 0) {
    facts.push({ key: "warnings", value: String(agent.routeWarnings.length) });
  }
  return facts;
}

export {
  agentDurationSpan,
  agentReadOnlyReason,
  buildAgentForest,
  flattenAgentTree,
  formatAgentDuration,
  formatAgentDurationExact,
} from "./session-agents-panel-shared-details";
export type {
  AgentDurationLabel,
  AgentDurationSpan,
  AgentReadOnlyReason,
  AgentTreeNode,
  AgentTreeRow,
} from "./session-agents-panel-shared-details";
