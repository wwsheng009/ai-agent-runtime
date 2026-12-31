import { createRuntimeSession, updateSessionPermissionMode } from "@/api/runtime/sessions";
import { setSessionProfile } from "@/api/runtime/profiles/session-switch";
import { RuntimeApiError } from "@/api/runtime/shared";
import { normalizeSessionId } from "@/lib/session-id";
import type { AgentChatRequest } from "@/types/runtime";

export class UnconfirmedSessionCreation extends Error {}

// A completed POST must not be repeated just because a later setup step failed.
// Keep progress in memory only: permission confirmations never enter storage.
export function createImageSessionSetup() {
  let saved: { identity: string; id: string; routed: boolean; profile?: string; mode?: string } | undefined;
  return async (input: AgentChatRequest, signal: AbortSignal) => {
    const { user_id, workspace_path, provider, model, reasoning_effort, profile, permission_mode } = input;
    const request = { user_id, workspace_path, provider, model, reasoning_effort };
    const identity = JSON.stringify(request);
    if (!saved || saved.identity !== identity) {
      // A lost receipt is not a rejection: repeating the POST could create a
      // second session. Do not apply this rule to the later, resumable steps.
      const created = await createRuntimeSession(request).catch((error: unknown) => {
        if (error instanceof RuntimeApiError && error.status >= 400 &&
            error.status < 500 && error.status !== 408) throw error;
        throw new UnconfirmedSessionCreation("create_session", { cause: error });
      });
      const id = normalizeSessionId(created?.session?.id ?? "");
      if (!id) throw new UnconfirmedSessionCreation("session.id");
      saved = { identity, id, routed: !!created.route_initialized || !(provider || model || reasoning_effort) };
    }
    const setup = saved;
    signal.throwIfAborted();
    if (!setup.routed) throw new Error("route_initialized");
    if (profile && profile !== setup.profile) {
      const result = await setSessionProfile(setup.id, profile, { signal });
      if (!result.ok) throw new Error("set_profile");
      setup.profile = profile;
    }
    signal.throwIfAborted();
    if (permission_mode && permission_mode !== setup.mode) {
      const result = await updateSessionPermissionMode(setup.id, {
        mode: permission_mode, ...(input.permission_mode_confirm ? { confirm: true } : {}),
      });
      if (result.mode !== permission_mode) throw new Error("permission_mode");
      setup.mode = permission_mode;
    }
    signal.throwIfAborted();
    // Never reuse a previously initialized profile or mode after deselection.
    if (setup.profile !== profile || setup.mode !== permission_mode) {
      saved = undefined;
      throw new Error("profile / permission_mode");
    }
    saved = undefined;
    return setup.id;
  };
}
