import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";

export function TextInputField({
  error,
  id,
  label,
  maxLength,
  readOnly,
  value,
  onChange,
}: {
  error: string | null;
  id: string;
  label: string;
  maxLength: number;
  readOnly?: boolean;
  value: string;
  onChange: (value: string) => void;
}) {
  return (
    <label
      className="grid gap-1.5 text-xs font-medium text-foreground"
      htmlFor={id}
    >
      {label}
      <Input
        id={id}
        aria-invalid={Boolean(error)}
        aria-describedby={error ? `${id}-error` : undefined}
        maxLength={maxLength}
        readOnly={readOnly}
        value={value}
        onChange={(event) => onChange(event.target.value)}
      />
      {error ? (
        <span id={`${id}-error`} className="text-xs text-accent-orange">
          {error}
        </span>
      ) : null}
    </label>
  );
}

export function TextAreaField({
  error,
  id,
  label,
  maxLength,
  placeholder,
  value,
  onChange,
}: {
  error: string | null;
  id: string;
  label: string;
  maxLength?: number;
  placeholder?: string;
  value: string;
  onChange: (value: string) => void;
}) {
  return (
    <label
      className="grid gap-1.5 text-xs font-medium text-foreground"
      htmlFor={id}
    >
      {label}
      <Textarea
        id={id}
        aria-invalid={Boolean(error)}
        aria-describedby={error ? `${id}-error` : undefined}
        maxLength={maxLength}
        placeholder={placeholder}
        rows={3}
        value={value}
        onChange={(event) => onChange(event.target.value)}
      />
      {error ? (
        <span id={`${id}-error`} className="text-xs text-accent-orange">
          {error}
        </span>
      ) : null}
    </label>
  );
}

export function NumberField({
  error,
  id,
  label,
  max,
  min,
  value,
  onChange,
}: {
  error: string | null;
  id: string;
  label: string;
  max: number;
  min: number;
  value: number;
  onChange: (value: number) => void;
}) {
  return (
    <label
      className="grid gap-1.5 text-xs font-medium text-foreground"
      htmlFor={id}
    >
      {label}
      <Input
        id={id}
        aria-invalid={Boolean(error)}
        aria-describedby={error ? `${id}-error` : undefined}
        max={max}
        min={min}
        type="number"
        value={value}
        onChange={(event) => onChange(Number(event.target.value))}
      />
      {error ? (
        <span id={`${id}-error`} className="text-xs text-accent-orange">
          {error}
        </span>
      ) : null}
    </label>
  );
}
