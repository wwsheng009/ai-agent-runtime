import {
  createRuntimeSession,
  deleteRuntimeSession,
  type RuntimeCreateSessionResponse,
} from "@/lib/runtime-api";
import type { StudioMember } from "../team-studio/team-studio-model";

// 会话绑定仅属于这次提交，不回写向导表单；回滚时只删除本次新建的会话。
export type ProvisionedSessions = {
  members: StudioMember[];
  createdSessionIds: string[];
};

export async function provisionMemberSessions(
  current: StudioMember[],
  goalText: string,
): Promise<ProvisionedSessions> {
  const missing = current.filter((member) => !member.session_id.trim());
  if (missing.length === 0) {
    return { members: current, createdSessionIds: [] };
  }
  const stamp = Date.now().toString(36);
  const assigned = new Map<string, string>();
  const createdSessionIds: string[] = [];
  for (const [index, member] of missing.entries()) {
    try {
      const response: RuntimeCreateSessionResponse = await createRuntimeSession({
        title: `${goalText.trim().slice(0, 40)} · ${member.name.trim()}`,
        user_id: `team-wizard-${stamp}-${index + 1}`,
      });
      createdSessionIds.push(response.session.id);
      assigned.set(member.id, response.session.id);
    } catch (error) {
      await discardProvisionedSessions(createdSessionIds);
      throw error;
    }
  }
  return {
    members: current.map((member) =>
      assigned.has(member.id)
        ? { ...member, session_id: assigned.get(member.id) ?? "" }
        : member,
    ),
    createdSessionIds,
  };
}

export async function discardProvisionedSessions(sessionIds: string[]) {
  if (sessionIds.length === 0) {
    return;
  }
  await Promise.allSettled(
    sessionIds.map((sessionId) => deleteRuntimeSession(sessionId)),
  );
}
