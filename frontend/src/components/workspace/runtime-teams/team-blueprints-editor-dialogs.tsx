import type {
  RuntimeTeamDefinition,
  RuntimeTeamDefinitionCapabilities,
  RuntimeTeamDefinitionVersion,
} from "@/types/runtime";

import { TeamBlueprintEditor } from "./team-blueprint-editor";
import type {
  TeamBlueprintConfig,
  TeamBlueprintReferenceOption,
  TeamBlueprintValidationReport,
} from "./team-blueprint-editor-state";
import { TeamFormDialog } from "./team-form-dialog";

export type TeamBlueprintEditorMode = "create" | "edit" | null;

type TeamBlueprintEditorDialogsProps = {
  mode: TeamBlueprintEditorMode;
  definition: RuntimeTeamDefinition | null;
  editorMode: "create" | "edit" | "view";
  config: TeamBlueprintConfig;
  capabilities: RuntimeTeamDefinitionCapabilities;
  error: string | null;
  isBusy: boolean;
  status: string | null;
  validation: TeamBlueprintValidationReport | null;
  revision: RuntimeTeamDefinitionVersion | null;
  publishReady: boolean;
  profileOptions: TeamBlueprintReferenceOption[] | undefined;
  memberBindings: {
    id: string;
    profile_key: string;
    user_id: string;
    display_name?: string;
    capacity: number;
    enabled: boolean;
  }[] | undefined;
  onCreateMemberBinding: () => void | Promise<void>;
  workflowOptions: TeamBlueprintReferenceOption[] | undefined;
  translate: (key: string) => string;
  onChange: (next: TeamBlueprintConfig) => void;
  onSave: (next: TeamBlueprintConfig) => void;
  onValidate: () => void;
  onPublish: () => void;
  onArchive: () => void;
  onCreateClose: () => void;
  onCreateProfile: () => void;
  onCreateWorkflow: () => void;
  onEditClose: () => void;
};

// Blueprint 的两个写操作表单（新建 / 编辑）统一走弹层，
// 面板主体只保留目录 + 只读概览，避免长表单长期占据右侧列。
export function TeamBlueprintEditorDialogs({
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
  profileOptions,
  memberBindings,
  onCreateMemberBinding,
  workflowOptions,
  translate,
  onChange,
  onSave,
  onValidate,
  onPublish,
  onArchive,
  onCreateClose,
  onCreateProfile,
  onCreateWorkflow,
  onEditClose,
}: TeamBlueprintEditorDialogsProps) {
  return (
    <>
      {mode === "create" ? (
        <TeamFormDialog
          label={translate("panels.teamsPanels.blueprints.editor.newTitle")}
          size="wide"
          onClose={onCreateClose}
        >
          <TeamBlueprintEditor
            busy={isBusy}
            capabilities={capabilities}
            config={config}
            definition={null}
            error={error}
            mode="create"
            profileOptions={profileOptions}
            memberBindings={memberBindings}
            onCreateMemberBinding={onCreateMemberBinding}
            status={status}
            validationFindings={[]}
            version={null}
            workflowOptions={workflowOptions}
            onArchive={onArchive}
            onCancel={onCreateClose}
            onChange={onChange}
            onCreateProfile={onCreateProfile}
            onCreateWorkflow={onCreateWorkflow}
            onPublish={onPublish}
            onSave={onSave}
            onValidate={onValidate}
          />
        </TeamFormDialog>
      ) : null}

      {mode === "edit" && definition ? (
        <TeamFormDialog
          label={translate("panels.teamsPanels.blueprints.actions.edit")}
          size="wide"
          onClose={onEditClose}
        >
          <TeamBlueprintEditor
            busy={isBusy}
            capabilities={capabilities}
            config={config}
            definition={definition}
            error={error}
            mode={editorMode}
            profileOptions={profileOptions}
            memberBindings={memberBindings}
            onCreateMemberBinding={onCreateMemberBinding}
            publishReady={publishReady}
            status={status}
            validation={validation}
            validationFindings={validation?.findings ?? []}
            version={revision ?? definition.version}
            workflowOptions={workflowOptions}
            onArchive={onArchive}
            onCancel={onEditClose}
            onChange={onChange}
            onCreateProfile={onCreateProfile}
            onCreateWorkflow={onCreateWorkflow}
            onPublish={onPublish}
            onSave={onSave}
            onValidate={onValidate}
          />
        </TeamFormDialog>
      ) : null}
    </>
  );
}
