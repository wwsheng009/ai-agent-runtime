import { useCallback, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  createRuntimeTeamProfile,
  createRuntimeTeamWorkflow,
  publishRuntimeTeamProfile,
  publishRuntimeTeamWorkflow,
} from "@/api/runtime/teams";
import { Button } from "@/components/ui/button";
import { TextField } from "./team-blueprint-editor-field-primitives";
import { TeamFormDialog } from "./team-form-dialog";

export type TeamReferenceQuickCreateKind = "profile" | "workflow";

const referenceKeyPattern = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;

/**
 * Blueprint 编辑器引用下拉旁的「+ 新建角色 / + 新建协作流程」。
 * 只收最小三字段（标识 / 名称 / 说明），创建后立即发布 v1，
 * 这样新条目马上出现在下拉里，用户不必跳去另一个面板往复操作。
 */
export function TeamReferenceQuickCreateDialog({
  kind,
  onClose,
  onCreated,
}: {
  kind: TeamReferenceQuickCreateKind;
  onClose: () => void;
  onCreated: (reference: { key: string; version: number }) => void;
}) {
  const { t } = useTranslation("workspace");
  const translate = useCallback((key: string) => String(t(key as never)), [t]);
  const [key, setKey] = useState("");
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [isBusy, setIsBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const isProfile = kind === "profile";
  const prefix = isProfile
    ? "panels.teamsPanels.quickCreate.profile"
    : "panels.teamsPanels.quickCreate.workflow";

  const keyError =
    key && !referenceKeyPattern.test(key)
      ? translate(`${prefix}.keyInvalid`)
      : undefined;

  const submit = async () => {
    if (!key || !name || keyError || isBusy) return;
    setIsBusy(true);
    setError(null);
    try {
      const version = isProfile
        ? await createAndPublishProfile({ key, name, description })
        : await createAndPublishWorkflow({ key, name, description });
      onCreated({ key, version });
    } catch (createError) {
      setError(
        createError instanceof Error && createError.message.trim()
          ? createError.message
          : translate(`${prefix}.failed`),
      );
    } finally {
      setIsBusy(false);
    }
  };

  return (
    <TeamFormDialog
      label={translate(`${prefix}.title`)}
      size="narrow"
      footer={
        <div className="flex justify-end gap-2">
          <Button onClick={onClose} size="sm" type="button" variant="ghost">
            {translate("panels.teamsPanels.formDialog.cancel")}
          </Button>
          <Button
            disabled={isBusy || !key || !name || Boolean(keyError)}
            onClick={() => void submit()}
            size="sm"
            type="button"
          >
            {isBusy
              ? translate(`${prefix}.submitting`)
              : translate(`${prefix}.submit`)}
          </Button>
        </div>
      }
      title={translate(`${prefix}.title`)}
      titleId="team-reference-quick-create-title"
      onClose={onClose}
    >
      <div className="grid gap-3">
        <p className="text-xs leading-5 text-muted-foreground">
          {translate(`${prefix}.hint`)}
        </p>
        <TextField
          disabled={isBusy}
          error={keyError}
          id="team-reference-quick-create-key"
          label={translate(`${prefix}.key`)}
          onChange={(value) => setKey(String(value))}
          required
          value={key}
        />
        <TextField
          disabled={isBusy}
          id="team-reference-quick-create-name"
          label={translate(`${prefix}.name`)}
          onChange={(value) => setName(String(value))}
          required
          value={name}
        />
        <TextField
          disabled={isBusy}
          id="team-reference-quick-create-description"
          label={translate(`${prefix}.description`)}
          onChange={(value) => setDescription(String(value))}
          value={description}
        />
        {error ? (
          <p className="mt-1 rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground" role="alert">
            {error}
          </p>
        ) : null}
      </div>
    </TeamFormDialog>
  );
}

async function createAndPublishProfile(input: {
  key: string;
  name: string;
  description: string;
}): Promise<number> {
  const created = await createRuntimeTeamProfile({
    config: {
      schema_version: 1,
      profile_key: input.key,
      name: input.name,
      description: input.description,
      role_prompt: input.description,
    },
  });
  const createdVersion = created.version.version;
  await publishRuntimeTeamProfile(created.profile.id, {
    expected_version: createdVersion,
    version: createdVersion,
  });
  return createdVersion;
}

async function createAndPublishWorkflow(input: {
  key: string;
  name: string;
  description: string;
}): Promise<number> {
  const created = await createRuntimeTeamWorkflow({
    config: {
      schema_version: 1,
      workflow_key: input.key,
      name: input.name,
      description: input.description,
      phases: [
        {
          phase_key: "main",
          name: input.name,
          task_templates: [],
        },
      ],
      limits: { max_fix_cycles: 1, max_dynamic_tasks: 0 },
    },
  });
  const createdVersion = created.version.version;
  await publishRuntimeTeamWorkflow(created.workflow.id, {
    expected_version: createdVersion,
    version: createdVersion,
  });
  return createdVersion;
}
