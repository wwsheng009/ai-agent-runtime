import { CheckboxInput } from "@/components/ui/checkbox";

export function StudioInput({
  label,
  onChange,
  type = "text",
  value,
}: {
  label: string;
  onChange: (value: string) => void;
  type?: "number" | "text";
  value: string;
}) {
  return (
    <label className="block text-xs text-muted-foreground">
      {label}
      <input
        type={type}
        value={value}
        onChange={(event) => onChange(event.target.value)}
        className="mt-1 block min-h-11 w-full rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm text-foreground outline-none focus:border-accent-teal/60"
      />
    </label>
  );
}

export function StudioSelect({
  label,
  onChange,
  options,
  value,
}: {
  label: string;
  onChange: (value: string) => void;
  options: Array<{ label: string; value: string }>;
  value: string;
}) {
  return (
    <label className="block text-xs text-muted-foreground">
      {label}
      <select
        value={value}
        onChange={(event) => onChange(event.target.value)}
        className="mt-1 block min-h-11 w-full rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm text-foreground outline-none focus:border-accent-teal/60"
      >
        {options.map((option) => (
          <option key={option.value} value={option.value}>
            {option.label}
          </option>
        ))}
      </select>
    </label>
  );
}

export function StudioCheckbox({
  checked,
  label,
  onChange,
}: {
  checked: boolean;
  label: string;
  onChange: (checked: boolean) => void;
}) {
  return (
    <label className="flex min-h-11 cursor-pointer items-center gap-2 rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm text-foreground">
      <CheckboxInput
        checked={checked}
        onChange={(event) => onChange(event.target.checked)}
        tone="gold"
        shrink
      />
      <span>{label}</span>
    </label>
  );
}
