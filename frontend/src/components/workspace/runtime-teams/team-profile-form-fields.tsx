import { ChevronDownIcon } from "lucide-react";
import { type ReactNode, useId } from "react";

import { CheckboxInput } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Select, type SelectOption } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import { cn } from "@/lib/utils";

type FieldProps = {
  children: ReactNode;
  description?: string;
  id: string;
  label: string;
  required?: boolean;
};

const fieldLabelClass = "block text-xs font-medium text-foreground";
const fieldDescriptionClass = "mt-1 text-[11px] leading-5 text-muted-foreground";
const fieldGroupClass = "space-y-1.5";

function getDescribedBy(
  id: string,
  description?: string,
  error?: string,
): string | undefined {
  const ids = [
    description ? `${id}-description` : null,
    error ? `${id}-error` : null,
  ].filter((value): value is string => value !== null);
  return ids.length > 0 ? ids.join(" ") : undefined;
}

export function TeamProfileField({
  children,
  description,
  id,
  label,
  required = false,
}: FieldProps) {
  return (
    <div className={fieldGroupClass}>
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
        <span id={`${id}-description`} className={fieldDescriptionClass}>
          {description}
        </span>
      ) : null}
    </div>
  );
}

export function TeamProfileTextField({
  description,
  disabled = false,
  error,
  id,
  label,
  onChange,
  placeholder,
  required = false,
  type = "text",
  value,
}: {
  description?: string;
  disabled?: boolean;
  error?: string;
  id?: string;
  label: string;
  onChange: (value: string) => void;
  placeholder?: string;
  required?: boolean;
  type?: "text" | "number";
  value: string;
}) {
  const generatedId = useId();
  const fieldId = id ?? generatedId;
  const errorId = `${fieldId}-error`;

  return (
    <TeamProfileField
      description={description}
      id={fieldId}
      label={label}
      required={required}
    >
      <Input
        aria-describedby={getDescribedBy(fieldId, description, error)}
        aria-invalid={error ? true : undefined}
        disabled={disabled}
        id={fieldId}
        placeholder={placeholder}
        required={required}
        type={type}
        value={value}
        onChange={(event) => onChange(event.target.value)}
      />
      {error ? (
        <span id={errorId} className="block text-xs leading-5 text-accent-orange">
          {error}
        </span>
      ) : null}
    </TeamProfileField>
  );
}

export function TeamProfileTextAreaField({
  description,
  disabled = false,
  error,
  id,
  label,
  onChange,
  placeholder,
  rows = 4,
  value,
}: {
  description?: string;
  disabled?: boolean;
  error?: string;
  id?: string;
  label: string;
  onChange: (value: string) => void;
  placeholder?: string;
  rows?: number;
  value: string;
}) {
  const generatedId = useId();
  const fieldId = id ?? generatedId;
  const errorId = `${fieldId}-error`;

  return (
    <TeamProfileField description={description} id={fieldId} label={label}>
      <Textarea
        aria-describedby={getDescribedBy(fieldId, description, error)}
        aria-invalid={error ? true : undefined}
        className="font-mono leading-6"
        disabled={disabled}
        id={fieldId}
        placeholder={placeholder}
        rows={rows}
        spellCheck={false}
        value={value}
        onChange={(event) => onChange(event.target.value)}
      />
      {error ? (
        <span id={errorId} className="block text-xs leading-5 text-accent-orange">
          {error}
        </span>
      ) : null}
    </TeamProfileField>
  );
}

export function TeamProfileListField({
  description,
  error,
  id,
  label,
  onChange,
  placeholder,
  rows = 3,
  values,
}: {
  description?: string;
  error?: string;
  id?: string;
  label: string;
  onChange: (values: string[]) => void;
  placeholder?: string;
  rows?: number;
  values: readonly string[];
}) {
  return (
    <TeamProfileTextAreaField
      description={description}
      error={error}
      id={id}
      label={label}
      onChange={(value) =>
        onChange(
          value
            .split(/\r?\n|,/)
            .map((item) => item.trim())
            .filter(Boolean),
        )
      }
      placeholder={placeholder}
      rows={rows}
      value={values.join("\n")}
    />
  );
}

export function TeamProfileSelectField({
  description,
  disabled = false,
  error,
  id,
  label,
  onChange,
  options,
  placeholder,
  value,
}: {
  description?: string;
  disabled?: boolean;
  error?: string;
  id?: string;
  label: string;
  onChange: (value: string) => void;
  options: readonly SelectOption[];
  placeholder?: string;
  value: string;
}) {
  const generatedId = useId();
  const fieldId = id ?? generatedId;
  const errorId = `${fieldId}-error`;

  return (
    <TeamProfileField description={description} id={fieldId} label={label}>
      <Select
        ariaLabel={label}
        ariaDescribedBy={getDescribedBy(fieldId, description, error)}
        ariaInvalid={Boolean(error)}
        className="w-full"
        disabled={disabled}
        id={fieldId}
        options={options}
        placeholder={placeholder}
        value={value}
        onChange={onChange}
      />
      {error ? (
        <span id={errorId} className="block text-xs leading-5 text-accent-orange">
          {error}
        </span>
      ) : null}
    </TeamProfileField>
  );
}

export function TeamProfileToggleField({
  checked,
  description,
  label,
  onChange,
}: {
  checked: boolean;
  description?: string;
  label: string;
  onChange: (checked: boolean) => void;
}) {
  const id = useId();
  const descriptionId = description ? `${id}-description` : undefined;

  return (
    <div
      className={cn(
        "flex items-start justify-between gap-3 rounded-card border border-border bg-surface-soft px-3 py-2.5",
        "transition hover:border-border-strong",
      )}
    >
      <span className="min-w-0">
        <label className="block text-sm text-foreground" htmlFor={id}>
          {label}
        </label>
        {description ? (
          <span id={descriptionId} className={fieldDescriptionClass}>
            {description}
          </span>
        ) : null}
      </span>
      <CheckboxInput
        aria-describedby={descriptionId}
        checked={checked}
        className="mt-0.5 shrink-0"
        id={id}
        onChange={(event) => onChange(event.target.checked)}
      />
    </div>
  );
}

export function TeamProfileSection({
  children,
  collapsible = false,
  defaultOpen = false,
  description,
  hint,
  title,
}: {
  children: ReactNode;
  /** 渐进披露：把「专家才需要」的分组默认收起（UX 改造 Phase 2）。 */
  collapsible?: boolean;
  defaultOpen?: boolean;
  description?: string;
  hint?: string;
  title: string;
}) {
  if (collapsible) {
    return (
      <details
        className="group rounded-panel-lg border border-border bg-surface-softer px-3.5 py-2.5 sm:px-4"
        {...(defaultOpen ? { open: true } : {})}
      >
        <summary className="flex cursor-pointer list-none items-center gap-1.5 text-sm font-semibold text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">
          <ChevronDownIcon
            aria-hidden="true"
            className="-rotate-90 shrink-0 text-muted-foreground transition-transform duration-200 group-open:rotate-0"
            size={14}
          />
          <span className="min-w-0 break-words">{title}</span>
          {hint ? (
            <span className="ml-1 shrink-0 text-[11px] font-normal text-muted-foreground">
              {hint}
            </span>
          ) : null}
        </summary>
        {description ? (
          <p className="mt-2 text-xs leading-5 text-muted-foreground">
            {description}
          </p>
        ) : null}
        <div className="mt-3">{children}</div>
      </details>
    );
  }

  return (
    <section className="rounded-panel-lg border border-border bg-surface-softer p-3.5 sm:p-4">
      <div className="mb-3">
        <h3 className="text-sm font-semibold text-foreground">
          {title}
          {hint ? (
            <span className="ml-2 text-[11px] font-normal text-muted-foreground">
              {hint}
            </span>
          ) : null}
        </h3>
        {description ? (
          <p className="mt-1 text-xs leading-5 text-muted-foreground">{description}</p>
        ) : null}
      </div>
      {children}
    </section>
  );
}
