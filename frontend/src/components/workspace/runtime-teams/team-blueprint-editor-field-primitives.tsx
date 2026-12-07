import type { ReactNode } from "react";

import { CheckboxInput } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Select, type SelectOption } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";

import type { TeamBlueprintReferenceOption } from "./team-blueprint-editor-state";
import { describedBy } from "./team-blueprint-editor-field-utils";

export type TeamBlueprintTranslate = (key: string, fallback: string) => string;

type FieldProps = {
  children: ReactNode;
  description?: string;
  error?: string;
  id: string;
  label: string;
  required?: boolean;
};

const fieldLabelClass = "block text-xs font-medium text-foreground";
const fieldDescriptionClass = "mt-1 text-[11px] leading-5 text-muted-foreground";

export function Field({
  children,
  description,
  error,
  id,
  label,
  required = false,
}: FieldProps) {
  const descriptionId = description ? `${id}-description` : undefined;
  const errorId = error ? `${id}-error` : undefined;
  return (
    <div className="min-w-0 space-y-1.5">
      <label className={fieldLabelClass} htmlFor={id}>
        {label}
        {required ? (
          <span aria-hidden="true" className="ml-1 text-accent-orange">
            *
          </span>
        ) : null}
      </label>
      {children}
      {description ? (
        <span id={descriptionId} className={fieldDescriptionClass}>
          {description}
        </span>
      ) : null}
      {error ? (
        <span id={errorId} className="block text-xs leading-5 text-accent-orange">
          {error}
        </span>
      ) : null}
    </div>
  );
}

export function TextField({
  description,
  disabled,
  error,
  id,
  label,
  onChange,
  required,
  value,
  type = "text",
  min,
  max,
  step,
}: {
  description?: string;
  disabled: boolean;
  error?: string;
  id: string;
  label: string;
  onChange: (value: string | number) => void;
  required?: boolean;
  value: string | number;
  type?: "text" | "number";
  min?: number;
  max?: number;
  step?: number;
}) {
  const descriptionText = description;
  return (
    <Field
      description={descriptionText}
      error={error}
      id={id}
      label={label}
      required={required}
    >
      <Input
        aria-describedby={describedBy(id, descriptionText, error)}
        aria-invalid={error ? true : undefined}
        disabled={disabled}
        id={id}
        max={max}
        min={min}
        required={required}
        step={step}
        type={type}
        value={
          typeof value === "number" && !Number.isFinite(value) ? "" : value
        }
        onChange={(event) =>
          onChange(
            type === "number"
              ? event.currentTarget.valueAsNumber
              : event.currentTarget.value,
          )
        }
      />
    </Field>
  );
}

export function TextAreaField({
  disabled,
  error,
  id,
  label,
  onChange,
  rows,
  value,
  description,
}: {
  disabled: boolean;
  error?: string;
  id: string;
  label: string;
  onChange: (value: string) => void;
  rows: number;
  value: string;
  description?: string;
}) {
  return (
    <Field
      description={description}
      error={error}
      id={id}
      label={label}
    >
      <Textarea
        aria-describedby={describedBy(id, description, error)}
        aria-invalid={error ? true : undefined}
        className="font-mono leading-6"
        disabled={disabled}
        id={id}
        rows={rows}
        spellCheck={false}
        value={value}
        onChange={(event) => onChange(event.currentTarget.value)}
      />
    </Field>
  );
}

export function JsonField({
  disabled,
  error,
  id,
  label,
  onChange,
  rawValue,
  translate,
}: {
  disabled: boolean;
  error?: string;
  id: string;
  label: string;
  onChange: (value: string) => void;
  rawValue: string;
  translate: TeamBlueprintTranslate;
}) {
  return (
    <TextAreaField
      description={translate(
        "panels.teamsPanels.blueprints.editor.jsonHint",
        "Enter a JSON object or value; the original field is preserved until changed.",
      )}
      disabled={disabled}
      error={error}
      id={id}
      label={label}
      onChange={onChange}
      rows={5}
      value={rawValue}
    />
  );
}

export function ReferenceKeyField({
  createAction,
  disabled,
  error,
  id,
  label,
  onChange,
  options,
  placeholder,
  unknownLabel,
  value,
}: {
  /** 下拉下方的「+ 新建」入口：缺失时表示该引用不支持就地新建。 */
  createAction?: {
    disabled?: boolean;
    label: string;
    onClick: () => void;
  };
  disabled: boolean;
  error?: string;
  id: string;
  label: string;
  onChange: (value: string) => void;
  options?: readonly TeamBlueprintReferenceOption[];
  placeholder: string;
  unknownLabel: string;
  value: string;
}) {
  if (!options) {
    return (
      <TextField
        disabled={disabled}
        error={error}
        id={id}
        label={label}
        onChange={(next) => onChange(String(next))}
        required
        value={value}
      />
    );
  }

  const currentKnown = options.some((option) => option.key === value);
  const selectOptions: SelectOption[] = [
    { value: "", label: placeholder },
    ...options.map((option) => ({
      value: option.key,
      label: option.label,
    })),
  ];
  if (value && !currentKnown) {
    selectOptions.push({
      value,
      label: `${unknownLabel}: ${value}`,
    });
  }

  return (
    <Field error={error} id={id} label={label} required>
      <Select
        ariaDescribedBy={describedBy(id, undefined, error)}
        ariaInvalid={Boolean(error)}
        ariaLabel={label}
        className="w-full"
        disabled={disabled}
        id={id}
        options={selectOptions}
        placeholder={placeholder}
        value={value}
        onChange={onChange}
      />
      {createAction ? (
        <button
          className="mt-1.5 inline-flex min-h-8 items-center gap-1 rounded-control px-2 text-xs text-muted-foreground transition hover:bg-surface-soft hover:text-foreground disabled:pointer-events-none disabled:opacity-50"
          disabled={disabled || createAction.disabled}
          type="button"
          onClick={createAction.onClick}
        >
          {createAction.label}
        </button>
      ) : null}
    </Field>
  );
}

export function TeamBlueprintSection({
  title,
  description,
  children,
  id,
}: {
  title: string;
  description: string;
  children: ReactNode;
  id?: string;
}) {
  return (
    <section
      aria-labelledby={id ? `${id}-title` : undefined}
      className="rounded-panel-lg border border-border bg-surface-softer p-3.5 sm:p-4"
    >
      <div className="mb-3">
        <h3
          id={id ? `${id}-title` : undefined}
          className="text-sm font-semibold text-foreground"
        >
          {title}
        </h3>
        <p className="mt-1 text-xs leading-5 text-muted-foreground">
          {description}
        </p>
      </div>
      {children}
    </section>
  );
}

export { CheckboxInput, Select };
export type { SelectOption };
