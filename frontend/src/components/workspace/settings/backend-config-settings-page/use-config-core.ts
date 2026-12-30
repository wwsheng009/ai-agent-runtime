// 由 components/workspace/settings/backend-config-settings-page.tsx 机械拆分而来（P0-2），仅搬迁不改语义。

import { createConfigEditorActions } from "./use-config-actions";
import { useConfigEditorState } from "./use-config-state";


export function useConfigEditorCore(enabled = true) {
  const state = useConfigEditorState(enabled);
  const actions = createConfigEditorActions(state);

  // 顶部工具栏与底部草稿操作必须互斥，避免一次写入期间又触发另一条操作。
  const isActionBusy = state.isSaving || state.isRestarting || state.isModeSwitching || state.isPreviewLoading;
  return { ...state, ...actions, isActionBusy };
}

export type ConfigEditorCore = ReturnType<typeof useConfigEditorCore>;
