import { useTranslation } from "react-i18next";

import type {
  RuntimeTeamWorkflowConfig,
  RuntimeTeamWorkflowPhase,
} from "@/types/runtime";

import {
  NumberField,
  TextAreaField,
  TextInputField,
} from "./team-workflow-editor-inputs";
import { TeamWorkflowPhaseFields } from "./team-workflow-editor-phase-fields";
import { issueFor } from "./team-workflow-editor-input-utils";
import type { WorkflowValidationIssue } from "./team-workflow-editor-state";

export function TeamWorkflowEditorFields({
  config,
  disabled,
  issues,
  metadataOnly = false,
  onChange,
  workflowKeyReadOnly = false,
}: {
  config: RuntimeTeamWorkflowConfig;
  disabled: boolean;
  issues: readonly WorkflowValidationIssue[];
  metadataOnly?: boolean;
  onChange: (config: RuntimeTeamWorkflowConfig) => void;
  workflowKeyReadOnly?: boolean;
}) {
  const { t } = useTranslation("workspace");
  const translate = (key: string): string => String(t(key as never));
  const base = "panels.teamsPanels.workflows.editor";

  function updatePhase(
    phaseIndex: number,
    update: (phase: RuntimeTeamWorkflowPhase) => RuntimeTeamWorkflowPhase,
  ) {
    onChange({
      ...config,
      phases: config.phases.map((phase, index) =>
        index === phaseIndex ? update(phase) : phase,
      ),
    });
  }

  return (
    <div className="space-y-4">
      <section className="space-y-3">
        <h3 className="text-sm font-semibold text-foreground">
          {translate(`${base}.metadataTitle`)}
        </h3>
        <div className="grid gap-3 sm:grid-cols-2">
          <TextInputField
            error={issueFor(issues, "workflow_key", translate, base)}
            id="team-workflow-key"
            label={translate(`${base}.workflowKey`)}
            maxLength={64}
            readOnly={workflowKeyReadOnly}
            value={config.workflow_key}
            onChange={(value) => onChange({ ...config, workflow_key: value })}
          />
          <TextInputField
            error={issueFor(issues, "name", translate, base)}
            id="team-workflow-name"
            label={translate(`${base}.name`)}
            maxLength={128}
            value={config.name}
            onChange={(value) => onChange({ ...config, name: value })}
          />
        </div>
        <TextAreaField
          error={issueFor(issues, "description", translate, base)}
          id="team-workflow-description"
          label={translate(`${base}.description`)}
          maxLength={2048}
          value={config.description ?? ""}
          onChange={(value) => onChange({ ...config, description: value })}
        />
        {workflowKeyReadOnly ? (
          <p className="text-xs leading-5 text-muted-foreground">
            {translate(`${base}.workflowKeyStable`)}
          </p>
        ) : null}
      </section>

      {metadataOnly ? (
        <p
          className="rounded-card border border-accent-primary-border bg-accent-primary-soft px-3 py-2 text-xs leading-5 text-muted-foreground"
          role="note"
        >
          {translate(`${base}.cloneHint`)}
        </p>
      ) : (
        <>
          <section className="space-y-3">
            <h3 className="text-sm font-semibold text-foreground">
              {translate(`${base}.limitsTitle`)}
            </h3>
            <div className="grid gap-3 sm:grid-cols-2">
              <NumberField
                error={issueFor(
                  issues,
                  "limits.max_fix_cycles",
                  translate,
                  base,
                )}
                id="team-workflow-max-fix-cycles"
                label={translate(`${base}.maxFixCycles`)}
                max={10}
                min={0}
                value={config.limits.max_fix_cycles}
                onChange={(value) =>
                  onChange({
                    ...config,
                    limits: { ...config.limits, max_fix_cycles: value },
                  })
                }
              />
              <NumberField
                error={issueFor(
                  issues,
                  "limits.max_dynamic_tasks",
                  translate,
                  base,
                )}
                id="team-workflow-max-dynamic-tasks"
                label={translate(`${base}.maxDynamicTasks`)}
                max={1000}
                min={0}
                value={config.limits.max_dynamic_tasks}
                onChange={(value) =>
                  onChange({
                    ...config,
                    limits: { ...config.limits, max_dynamic_tasks: value },
                  })
                }
              />
            </div>
          </section>
          <TeamWorkflowPhaseFields
            config={config}
            disabled={disabled}
            issues={issues}
            onChange={onChange}
            updatePhase={updatePhase}
            translate={translate}
          />
        </>
      )}
    </div>
  );
}
