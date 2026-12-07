import { useTranslation } from "react-i18next";

import { type RuntimeTeamRunPreflightFinding } from "@/lib/runtime-api";
import { cn } from "@/lib/utils";
import {
  type PreflightTranslate,
  preflightFindingText,
} from "./preflight-findings-text";

export function RunPreflightFindingGroup({
  findings,
  title,
}: {
  findings: RuntimeTeamRunPreflightFinding[];
  title: string;
}) {
  const { t } = useTranslation("workspace");
  // 服务端 finding 只给英文 message / remediation，这里按 code 换成当前语言。
  const translate = t as unknown as PreflightTranslate;

  return (
    <div>
      <h5 className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
        {title}
      </h5>
      <ul className="mt-2 space-y-2">
        {findings.map((finding, index) => {
          const text = preflightFindingText(translate, finding);
          return (
            <li
              key={`${finding.code}-${finding.task_id ?? finding.teammate_id ?? finding.path ?? index}`}
              className={cn(
                "rounded-control border px-3 py-2 text-sm leading-6",
                finding.severity === "blocker"
                  ? "border-accent-red/25 bg-accent-red/8 text-foreground"
                  : finding.severity === "warning"
                    ? "border-accent-gold/25 bg-accent-gold/8 text-foreground"
                    : "border-border bg-surface-solid text-muted-foreground",
              )}
            >
              <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
                <span className="font-mono text-[11px] uppercase tracking-[0.08em] text-muted-foreground">
                  {finding.code}
                </span>
                {finding.task_id ? (
                  <span className="font-mono text-[11px] text-muted-foreground">
                    {t("panels.teamsPanels.runs.findingTask", {
                      id: finding.task_id,
                    })}
                  </span>
                ) : null}
                {finding.teammate_id ? (
                  <span className="font-mono text-[11px] text-muted-foreground">
                    {t("panels.teamsPanels.runs.findingTeammate", {
                      id: finding.teammate_id,
                    })}
                  </span>
                ) : null}
              </div>
              <p className="mt-1 text-foreground">{text.message}</p>
              {text.remediation ? (
                <p className="mt-1 text-xs text-muted-foreground">
                  {text.remediation}
                </p>
              ) : null}
            </li>
          );
        })}
      </ul>
    </div>
  );
}
