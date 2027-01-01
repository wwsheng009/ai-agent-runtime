import { useState } from "react";
import { emptyProviderModelDraft, type ProviderModelDraft } from "./model-capability-draft";
import { ProviderModelEditor } from "./provider-model-editor";
import { SessionPolicyPanel, type PolicyTarget } from "./session-policy-panel";

// Controlled test host: keep the selected row mounted while editing a separate draft.
export function Harness({
  codex, defaultModel = "", drafts: initialDrafts = {}, models: initialModels,
}: {
  codex?: boolean;
  defaultModel?: string;
  drafts?: Record<string, ProviderModelDraft>;
  models: string[];
}) {
  const [models, setModels] = useState(initialModels);
  const [drafts, setDrafts] = useState(initialDrafts);
  const [target, edit] = useState<PolicyTarget | null>(null);
  return <>
    {target && <SessionPolicyPanel model={target.model} codex={codex}
      draft={drafts[target.model] ?? emptyProviderModelDraft()}
      wildcard={target.model === "*" ? undefined : drafts["*"]}
      onCancel={() => edit(null)}
      onApply={next => { setDrafts({ ...drafts, [target.model]: next }); edit(null); }} />}
    <div hidden={!!target}>
      <ProviderModelEditor
        onEditPolicy={edit}
        codex={codex}
        defaultModel={defaultModel}
        drafts={drafts}
        models={models}
        onChange={(next) => {
          setModels(next.models);
          setDrafts(next.drafts);
        }}
      />
    </div>
  </>;
}
