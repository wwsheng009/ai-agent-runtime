import { useCallback, useState } from "react";

import type { TeamBlueprintConfig } from "./team-blueprint-editor-state";
import {
  TeamReferenceQuickCreateDialog,
  type TeamReferenceQuickCreateKind,
} from "./team-reference-quick-create-dialog";

/**
 * Blueprint 编辑器「引用下拉 + 新建」的编排：
 * 打开弹层 → 创建并发布 → 刷新引用目录 → 自动把新条目填进当前草稿。
 * 逻辑放在 hook 里，面板只挂载 dialog 节点。
 */
export function useTeamBlueprintQuickCreate({
  config,
  loadReferences,
  onConfigChange,
}: {
  config: TeamBlueprintConfig;
  loadReferences: () => Promise<void>;
  onConfigChange: (next: TeamBlueprintConfig) => void;
}) {
  const [kind, setKind] = useState<TeamReferenceQuickCreateKind | null>(null);

  const open = useCallback((next: TeamReferenceQuickCreateKind) => {
    setKind(next);
  }, []);

  const close = useCallback(() => setKind(null), []);

  const handleCreated = useCallback(
    async (reference: { key: string; version: number }) => {
      setKind(null);
      await loadReferences();
      if (kind === "profile") {
        onConfigChange({
          ...config,
          lead_profile_ref: {
            profile_key: config.lead_profile_ref.profile_key || reference.key,
            version:
              config.lead_profile_ref.profile_key ||
              config.lead_profile_ref.version > 0
                ? config.lead_profile_ref.version
                : reference.version,
          },
        });
        return;
      }
      if (!config.workflow_ref) {
        onConfigChange({
          ...config,
          workflow_ref: { workflow_key: reference.key, version: reference.version },
        });
      }
    },
    [config, kind, loadReferences, onConfigChange],
  );

  const dialog = kind ? (
    <TeamReferenceQuickCreateDialog
      kind={kind}
      onClose={close}
      onCreated={(reference) => {
        void handleCreated(reference);
      }}
    />
  ) : null;

  return { dialog, open, pendingKind: kind };
}
