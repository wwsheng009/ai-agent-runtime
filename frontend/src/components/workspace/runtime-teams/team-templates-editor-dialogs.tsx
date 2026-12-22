import type {
  RuntimeTeamTemplate,
  RuntimeTeamTemplateCapabilities,
  RuntimeTeamTemplateVersion,
  RuntimeRolePreset,
  RuntimeRoleSpec,
} from "@/types/runtime";

import type { TeamTemplateMemberBindingOption } from "./team-template-editor-member-section";
import { TeamTemplateEditor } from "./team-template-editor";
import type {
  TeamTemplateConfig,
  TeamTemplateValidationReport,
} from "./team-template-editor-state";
import { TeamFormDialog } from "./team-form-dialog";

export type TeamTemplateEditorMode = "create" | "edit" | null;

type TeamTemplateEditorDialogsProps = {
  mode: TeamTemplateEditorMode;
  definition: RuntimeTeamTemplate | null;
  editorMode: "create" | "edit" | "view";
  config: TeamTemplateConfig;
  capabilities: RuntimeTeamTemplateCapabilities;
  error: string | null;
  isBusy: boolean;
  status: string | null;
  validation: TeamTemplateValidationReport | null;
  revision: RuntimeTeamTemplateVersion | null;
  publishReady: boolean;
  rolePresets: RuntimeRolePreset[] | undefined;
  agentDefinitionNames: string[] | undefined;
  memberBindings: TeamTemplateMemberBindingOption[] | undefined;
  onCreateMemberBinding: () => void | Promise<void>;
  onLoadAgentDefinition: (name: string) => Promise<RuntimeRoleSpec | null>;
  translate: (key: string) => string;
  onChange: (next: TeamTemplateConfig) => void;
  onSave: (next: TeamTemplateConfig) => void;
  onValidate: () => void;
  onPublish: () => void;
  onArchive: () => void;
  onCreateClose: () => void;
  onEditClose: () => void;
};

// Template 的两个写操作表单（新建 / 编辑）统一走弹层，
// 面板主体只保留目录 + 只读概览，避免长表单长期占据右侧列。
export function TeamTemplateEditorDialogs({
  mode,
  definition,
  editorMode,
  config,
  capabilities,
  error,
  isBusy,
  status,
  validation,
  revision,
  publishReady,
  rolePresets,
  agentDefinitionNames,
  memberBindings,
  onCreateMemberBinding,
  onLoadAgentDefinition,
  translate,
  onChange,
  onSave,
  onValidate,
  onPublish,
  onArchive,
  onCreateClose,
  onEditClose,
}: TeamTemplateEditorDialogsProps) {
  return (
    <>
      {mode === "create" ? (
        <TeamFormDialog
          label={translate("panels.teamsPanels.templates.editor.newTitle")}
          size="wide"
          onClose={onCreateClose}
        >
          <TeamTemplateEditor
            busy={isBusy}
            capabilities={capabilities}
            config={config}
            definition={null}
            error={error}
            mode="create"
            rolePresets={rolePresets}
            agentDefinitionNames={agentDefinitionNames}
            memberBindings={memberBindings}
            onCreateMemberBinding={onCreateMemberBinding}
            onLoadAgentDefinition={onLoadAgentDefinition}
            status={status}
            validationFindings={[]}
            version={null}
            onArchive={onArchive}
            onCancel={onCreateClose}
            onChange={onChange}
            onPublish={onPublish}
            onSave={onSave}
            onValidate={onValidate}
          />
        </TeamFormDialog>
      ) : null}

      {mode === "edit" && definition ? (
        <TeamFormDialog
          label={translate("panels.teamsPanels.templates.actions.edit")}
          size="wide"
          onClose={onEditClose}
        >
          <TeamTemplateEditor
            busy={isBusy}
            capabilities={capabilities}
            config={config}
            definition={definition}
            error={error}
            mode={editorMode}
            rolePresets={rolePresets}
            agentDefinitionNames={agentDefinitionNames}
            memberBindings={memberBindings}
            onCreateMemberBinding={onCreateMemberBinding}
            onLoadAgentDefinition={onLoadAgentDefinition}
            publishReady={publishReady}
            status={status}
            validation={validation}
            validationFindings={validation?.findings ?? []}
            version={revision ?? definition.version}
            onArchive={onArchive}
            onCancel={onEditClose}
            onChange={onChange}
            onPublish={onPublish}
            onSave={onSave}
            onValidate={onValidate}
          />
        </TeamFormDialog>
      ) : null}
    </>
  );
}
