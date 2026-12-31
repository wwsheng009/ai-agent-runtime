// 会话手动压缩区块：模式选择 + 执行 + 结果提示，嵌在上下文面板底部。
//
// 为什么状态机放这里而不是控件里：面板关闭即卸载，压缩结论/错误随之归零，
// 下次打开看到的必然是当前状态而不是上一次的旧结论（控件侧不必再写 reset effect）。

import { useState } from "react";
import { useTranslation } from "react-i18next";

import {
  compactSessionContext,
  resolveSessionCompactMode,
  SESSION_COMPACT_MODES,
  type SessionCompactMode,
  type SessionCompactOutcome,
} from "@/api/runtime";
import { formatContextTokens } from "@/components/workspace/composer-context-usage-shared";
import { Button } from "@/components/ui/button";
import { Select } from "@/components/ui/select";
import { cn } from "@/lib/utils";

const modeKeys = {
  auto: "Auto", summary: "Summary", native: "Native",
  deterministic: "Deterministic", custom: "Custom", handoff: "Handoff",
} as const;

type CompactNotice = {
  tone: "error" | "success" | "muted";
  text: string;
};

function HandoffPreview({ text }: { text: string }) {
  const { t } = useTranslation("workspace");
  const [copy, setCopy] = useState<"idle" | "pending" | "done" | "failed">("idle");

  async function copyHandoff() {
    setCopy("pending");
    try {
      await navigator.clipboard.writeText(text);
      setCopy("done");
    } catch {
      setCopy("failed");
    }
  }

  return (
    <>
      <textarea
        aria-label={t("composer.contextUsage.compact.modeHandoff")}
        readOnly
        rows={5}
        className="mt-2 w-full rounded-md border border-border bg-background p-2 text-xs text-foreground"
        value={text}
        onFocus={(event) => event.currentTarget.select()}
      />
      <div className="mt-1 flex flex-wrap items-center gap-2">
        <Button
          data-testid="composer-context-handoff-copy"
          disabled={copy === "pending"}
          onClick={() => void copyHandoff()}
          size="sm"
          type="button"
          variant="secondary"
        >
          {t("composer.contextUsage.compact.handoffCopy")}
        </Button>
        <span className="text-xs text-muted-foreground" role="status">
          {copy === "done" && t("composer.contextUsage.compact.handoffCopied")}
          {copy === "failed" && t("composer.contextUsage.compact.handoffCopyFailed")}
        </span>
      </div>
    </>
  );
}

export type ComposerContextCompactSectionProps = {
  /** 非 null = 当前不可压缩（会话未落地 / 响应中），文案直接展示给用户。 */
  disabledReason: string | null;
  /** 压缩成功（确实替换了历史）时上报结果：宿主用它立刻覆盖环上的占用显示。 */
  onCompacted: (outcome: SessionCompactOutcome) => void;
  /** 空 = 草稿会话，不发请求。 */
  sessionId: string;
};

export function ComposerContextCompactSection({
  disabledReason,
  onCompacted,
  sessionId,
}: ComposerContextCompactSectionProps) {
  const { t } = useTranslation("workspace");
  const [mode, setMode] = useState<SessionCompactMode>("auto");
  const [pending, setPending] = useState(false);
  const [outcome, setOutcome] = useState<SessionCompactOutcome | null>(null);
  const [error, setError] = useState<string | null>(null);

  const disabled = disabledReason !== null || pending;

  async function runCompact() {
    if (!sessionId || disabled) {
      return;
    }

    setPending(true);
    setError(null);
    setOutcome(null);
    try {
      const next = await compactSessionContext(sessionId, { mode });
      setOutcome(next);
      // 只有真正替换了历史才回传：skipped 时环上应继续显示实时占用。
      if (next.result) {
        onCompacted(next);
      }
    } catch (caught) {
      setError(caught instanceof Error ? caught.message : String(caught));
    } finally {
      setPending(false);
    }
  }

  const result = outcome?.result ?? null;
  const handoff = !result && outcome?.handoffText;
  function skippedMessage(reason: string) {
    if (handoff) {
      return reason
        ? t("composer.contextUsage.compact.handoffAfterRejection")
        : t("composer.contextUsage.compact.handoffReady");
    }
    switch (reason) {
      case "remote_compact_unsupported": return t("composer.contextUsage.compact.nativeUnsupported");
      case "remote_compact_disabled": return t("composer.contextUsage.compact.nativeDisabled");
      case "no_readable_history": return t("composer.contextUsage.compact.noReadableHistory");
      default: return reason
        ? t("composer.contextUsage.compact.skipped", { reason })
        : t("composer.contextUsage.compact.skippedUnknown");
    }
  }
  const notice: CompactNotice | null = error
    ? { tone: "error", text: error }
    : outcome && !result
      ? { tone: "muted", text: skippedMessage(outcome.status.reason) }
      : result
        ? {
            tone: "success",
            text: t("composer.contextUsage.compact.done", {
              // 非 count 的插值位在类型上按字符串收窄，数字先显式转字符串。
              messages: String(result.compactedMessages),
              before: formatContextTokens(result.tokenBefore),
              after: formatContextTokens(result.tokenAfter),
            }),
          }
        : null;

  return (
    <div className="mt-0.5 border-t border-border pt-3">
      <h4 className="text-xs font-semibold text-foreground">
        {t("composer.contextUsage.compact.title")}
      </h4>
      <p className="mt-1 app-text-11 leading-5 text-muted-foreground">
        {t("composer.contextUsage.compact.description")}
      </p>
      <div className="mt-2 flex items-center gap-2">
        <Select
          ariaLabel={t("composer.contextUsage.compact.mode")}
          className="min-w-0 flex-1"
          disabled={disabled}
          onChange={(value) => setMode(resolveSessionCompactMode(value) || "auto")}
          options={SESSION_COMPACT_MODES.map((value) => ({
            description: t(`composer.contextUsage.compact.mode${modeKeys[value]}Description`),
            label: t(`composer.contextUsage.compact.mode${modeKeys[value]}`),
            value,
          }))}
          side="top"
          value={mode}
        />
        <Button
          className="shrink-0"
          disabled={disabled}
          onClick={() => void runCompact()}
          size="sm"
          title={disabledReason ?? undefined}
          type="button"
          variant="secondary"
          data-testid="composer-context-compact-action"
        >
          {pending
            ? t("composer.contextUsage.compact.pending")
            : mode === "handoff"
              ? t("composer.contextUsage.compact.handoffAction")
              : t("composer.contextUsage.compact.action")}
        </Button>
      </div>
      {disabledReason ? (
        <p className="mt-1.5 app-text-11 leading-5 text-muted-foreground">
          {disabledReason}
        </p>
      ) : null}
      {notice ? (
        <p
          className={cn(
            "mt-1.5 app-text-11 leading-5",
            notice.tone === "error"
              ? "text-accent-orange"
              : notice.tone === "success"
                ? "text-accent-teal"
                : "text-muted-foreground",
          )}
          role={notice.tone === "error" ? "alert" : "status"}
        >
          {notice.text}
        </p>
      ) : null}
      {handoff ? <HandoffPreview text={handoff} /> : null}
      {result && (result.nativeFallbackReason || result.usageSource === "deterministic_fallback") ? (
        <p className="mt-1 text-xs leading-5 text-muted-foreground">
          {result.usageSource === "deterministic_fallback"
            ? t("composer.contextUsage.compact.localFallback")
            : t("composer.contextUsage.compact.modelFallback")}
        </p>
      ) : null}
      {result && result.checkpointIds.length > 0 ? (
        <p className="mt-1 app-text-11 leading-5 text-muted-foreground">
          {t("composer.contextUsage.compact.checkpoints", {
            count: result.checkpointIds.length,
          })}
        </p>
      ) : null}
    </div>
  );
}
