import { RuntimeApiError, readErrorEnvelope } from "@/api/runtime/shared";

export const teamTemplateConflictCode = "TEAM_TEMPLATE_VERSION_CONFLICT";

export function getTeamTemplateErrorMessage(
  error: unknown,
  fallback: string,
): string {
  return error instanceof Error && error.message.trim()
    ? error.message
    : fallback;
}

// 发布/校验失败的错误码直接决定用户下一步该做什么，因此先把已知错误码翻成
// 可执行提示，未知错误码再回退到服务端原始消息。
const templateErrorKeys: Record<string, string> = {
  TEAM_TEMPLATE_VERSION_CONFLICT: "panels.teamsPanels.templates.versionConflict",
};

export function localizeTeamTemplateError(
  error: unknown,
  fallback: string,
  translate: (key: string) => string,
): string {
  if (error instanceof RuntimeApiError) {
    const { code } = readErrorEnvelope(error.payload);
    const key = code ? templateErrorKeys[code] : undefined;
    if (key) {
      const localized = translate(key);
      if (localized && localized !== key) return localized;
    }
  }
  return getTeamTemplateErrorMessage(error, fallback);
}
