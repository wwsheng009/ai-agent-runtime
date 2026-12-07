import { useTranslation } from "react-i18next";

import { TeamFormDialog } from "./team-form-dialog";
import {
  TeamProfileEditor,
  type TeamProfileEditorProps,
} from "./team-profile-editor";

type TeamProfilesEditorDialogProps = {
  editorProps: TeamProfileEditorProps;
  isNew: boolean;
  profileKey: string;
  onClose: () => void;
};

// Profile 的写操作表单（新建 / 编辑）统一走弹层；
// 面板主体只保留目录 + 只读概览 + 版本历史，降低长表单的视觉与输入负担。
export function TeamProfilesEditorDialog({
  editorProps,
  isNew,
  profileKey,
  onClose,
}: TeamProfilesEditorDialogProps) {
  const { t } = useTranslation("workspace");

  return (
    <TeamFormDialog
      label={t(
        isNew
          ? "panels.teamsPanels.profiles.editor.newTitle"
          : "panels.teamsPanels.profiles.actions.save",
      )}
      size="wide"
      onClose={onClose}
    >
      <TeamProfileEditor key={isNew ? "new" : profileKey} {...editorProps} />
    </TeamFormDialog>
  );
}
