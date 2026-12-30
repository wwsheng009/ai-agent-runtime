// 由 components/workspace/settings/backend-config-settings-page.tsx 机械拆分而来（P0-2），仅搬迁不改语义。

import { Badge } from "@/components/ui/badge";
import { Textarea } from "@/components/ui/textarea";
import { SummaryPill } from "../../primitives";
import { type ConfigEditorCore } from "../../use-config-core";


export function SourceModeSection({ core }: { core: ConfigEditorCore }) {
  const {
    draftLineCount,
    draftRaw,
    setDraftRaw,
    t,
  } = core;

  return (
    <div className="space-y-3 rounded-panel border border-border bg-surface-softer p-3">
      <div className="flex flex-wrap items-center gap-2">
        <SummaryPill label={t("editor.source.lines")} value={`${draftLineCount}`} />
        <SummaryPill label={t("editor.source.chars")} value={`${draftRaw.length}`} />
        <Badge>{t("editor.source.preserveComments")}</Badge>
      </div>
      <Textarea
        aria-label={t("editor.source.title")}
        size="md"
        surface="soft"
        className="h-[clamp(15rem,55dvh,44rem)] font-mono leading-6"
        readOnly={core.isSaving || core.isModeSwitching || core.isRestarting}
        spellCheck={false}
        value={draftRaw}
        onChange={(event) => setDraftRaw(event.target.value)}
      />
    </div>
  );
}
