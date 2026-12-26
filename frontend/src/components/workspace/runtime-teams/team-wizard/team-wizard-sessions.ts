import {
  createRuntimeSession,
  deleteRuntimeSession,
  type RuntimeCreateSessionResponse,
} from "@/lib/runtime-api";
import type { StudioMember } from "../team-studio/team-studio-model";

// 向导此前只产出成员与任务，队友没有绑定运行时会话，服务端预检必然阻塞启动。
// 创建草稿前按成员补齐会话，让「创建团队运行」直接得到可启动的运行。
export async function provisionMemberSessions(
  current: StudioMember[],
  goalText: string,
): Promise<{ members: StudioMember[]; createdSessionIds: string[] }> {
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
