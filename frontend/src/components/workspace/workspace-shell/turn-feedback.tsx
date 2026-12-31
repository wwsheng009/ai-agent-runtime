import { useContext } from "react";
import { useTranslation } from "react-i18next";
import { TurnFeedbackContext } from "./turn-feedback-context";

export function TurnFeedback() {
  const feedback = useContext(TurnFeedbackContext);
  const { t } = useTranslation("workspace", { keyPrefix: "panels.messages.control" });
  if (!feedback) return null;
  const { notice, stops, recovery, approvalStatus, clearApprovalStatus, missing } = feedback;
  if (!notice && !recovery && !approvalStatus && !missing) return null;
  return (
    <div role="status" className="pointer-events-auto mx-auto mb-1 max-w-[var(--app-chat-content-width-composer)] rounded-field border border-border bg-surface-solid p-2 text-sm [&_button]:ml-2 [&_button]:underline">
      {notice && <div>
        {t(notice.idle ? "idle" : notice.status)}
        {notice.sessionId && <button type="button" disabled={notice.busy}
          onClick={() => void stops.check(notice)}>{t("check")}</button>}
        {notice.status === "unknown" && !notice.idle &&
          <button type="button" disabled={notice.busy}
            onClick={() => void stops.check(notice, true)}>{t("retry")}</button>}
      </div>}
      {recovery ? <div>
        {recovery.volatile && t("volatile")}
        {recovery.state !== "sending" && <>
          {t(recovery.state === "unknown" ? "uncertain" : recovery.state)}
          {recovery.needsImages && <span> {t("reselectImages")}</span>}
          {(recovery.edited || recovery.state === "unknown") &&
            <button type="button" onClick={recovery.restore}>{t("restore")}</button>}
          <button type="button" onClick={() => {
            void navigator.clipboard?.writeText(recovery.text).catch(() => {});
          }}>{t("copy")}</button>
          <button type="button" onClick={recovery.dismiss}>{t("discard")}</button>
        </>}
      </div> : missing && <div>{t("missing")}</div>}
      {approvalStatus && <div>{t(approvalStatus)}
        <button type="button" onClick={clearApprovalStatus}>{t("dismiss")}</button>
      </div>}
    </div>
  );
}
