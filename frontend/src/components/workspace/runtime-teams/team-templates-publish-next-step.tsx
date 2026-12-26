import { useState } from "react";
import { useTranslation } from "react-i18next";

import type { RuntimeTeamRun, RuntimeTeamTemplate } from "@/types/runtime";
import { TeamTemplateRunDialog } from "./team-template-run-dialog";

export function TeamTemplatesPublishNextStep({
  template,
  onCreated,
}: {
  template: RuntimeTeamTemplate;
  onCreated: (run: RuntimeTeamRun) => void;
}) {
  const { t } = useTranslation("workspace");
  const [open, setOpen] = useState(false);
  const { name, version } = template;
  if (
    template.status !== "published" ||
    template.published_version !== version ||
    template.archived_at
  ) {
    return null;
  }

  return (
    <>
      <div className="rounded-card border border-accent-teal/30 bg-accent-teal/8 px-3 py-2.5 text-xs leading-5 text-muted-foreground">
        <div className="app-text-10 uppercase tracking-[0.16em]">
          {t("panels.teamsPanels.templates.publishNextEyebrow")}
        </div>
        <p className="mt-1 break-words font-medium text-foreground">
          {t("panels.teamsPanels.templates.publishNextTitle", { name, version })}
        </p>
        <p className="mt-1">{t("panels.teamsPanels.templates.publishNextHint")}</p>
        <button
          className="mt-2 min-h-11 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-3 py-2 text-sm font-medium text-foreground transition hover:bg-accent-teal/20"
          type="button"
          aria-haspopup="dialog"
          onClick={() => setOpen(true)}
        >
          {t("panels.teamsPanels.templates.createRunFromPublished")}
        </button>
      </div>
      {open ? (
        <TeamTemplateRunDialog
          name={name}
          templateId={template.id}
          templateVersion={version}
          onCancel={() => setOpen(false)}
          onCreated={(run) => {
            setOpen(false);
            onCreated(run);
          }}
        />
      ) : null}
    </>
  );
}
