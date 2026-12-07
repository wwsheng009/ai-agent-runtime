// 角色表单的两种「低负担」控件：
// 1) ComboField —— 既能从建议列表选，也能自由输入（原生 datalist，无需额外状态）；
// 2) TokensField —— 列表字段用标签片增删，替代「在一行里用逗号分隔」的文本域。
import { useId, useState } from "react";
import { XIcon } from "lucide-react";

import { Input } from "@/components/ui/input";

import { TeamProfileField } from "./team-profile-form-fields";

function describedBy(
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

export function TeamProfileComboField({
  description,
  disabled = false,
  error,
  id,
  label,
  onChange,
  placeholder,
  suggestions,
  value,
}: {
  description?: string;
  disabled?: boolean;
  error?: string;
  id?: string;
  label: string;
  onChange: (value: string) => void;
  placeholder?: string;
  suggestions: readonly string[];
  value: string;
}) {
  const generatedId = useId();
  const fieldId = id ?? generatedId;
  const listId = `${fieldId}-options`;
  const errorId = `${fieldId}-error`;

  return (
    <TeamProfileField description={description} id={fieldId} label={label}>
      <Input
        aria-describedby={describedBy(fieldId, description, error)}
        aria-invalid={error ? true : undefined}
        disabled={disabled}
        id={fieldId}
        list={suggestions.length > 0 ? listId : undefined}
        placeholder={placeholder}
        value={value}
        onChange={(event) => onChange(event.target.value)}
      />
      {suggestions.length > 0 ? (
        <datalist id={listId}>
          {suggestions.map((option) => (
            <option key={option} value={option} />
          ))}
        </datalist>
      ) : null}
      {error ? (
        <span id={errorId} className="block text-xs leading-5 text-accent-orange">
          {error}
        </span>
      ) : null}
    </TeamProfileField>
  );
}

const tokenSplitters = /[,，、;；\n]/;

export function TeamProfileTokensField({
  description,
  disabled = false,
  error,
  id,
  label,
  onChange,
  placeholder,
  removeLabel,
  values,
}: {
  description?: string;
  disabled?: boolean;
  error?: string;
  id?: string;
  label: string;
  onChange: (values: string[]) => void;
  placeholder?: string;
  removeLabel: string;
  values: readonly string[];
}) {
  const generatedId = useId();
  const fieldId = id ?? generatedId;
  const errorId = `${fieldId}-error`;
  const [draft, setDraft] = useState("");

  function commit(raw: string) {
    const additions = raw
      .split(tokenSplitters)
      .map((item) => item.trim())
      .filter(Boolean);
    if (additions.length === 0) {
      return;
    }
    const next = [...values];
    for (const addition of additions) {
      if (!next.includes(addition)) {
        next.push(addition);
      }
    }
    onChange(next);
    setDraft("");
  }

  return (
    <TeamProfileField description={description} id={fieldId} label={label}>
      {values.length > 0 ? (
        <ul className="mb-1.5 flex flex-wrap gap-1.5">
          {values.map((token) => (
            <li key={token}>
              <span className="inline-flex items-center gap-1 rounded-full border border-border bg-surface-soft px-2 py-0.5 text-xs text-foreground">
                {token}
                <button
                  aria-label={`${removeLabel}：${token}`}
                  className="text-muted-foreground transition hover:text-accent-orange"
                  disabled={disabled}
                  type="button"
                  onClick={() => onChange(values.filter((item) => item !== token))}
                >
                  <XIcon aria-hidden="true" size={11} />
                </button>
              </span>
            </li>
          ))}
        </ul>
      ) : null}
      <Input
        aria-describedby={describedBy(fieldId, description, error)}
        aria-invalid={error ? true : undefined}
        disabled={disabled}
        id={fieldId}
        placeholder={placeholder}
        value={draft}
        onBlur={() => commit(draft)}
        onChange={(event) => setDraft(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === "Enter") {
            event.preventDefault();
            commit(draft);
            return;
          }
          if (event.key === "Backspace" && draft === "" && values.length > 0) {
            onChange(values.slice(0, -1));
          }
        }}
      />
      {error ? (
        <span id={errorId} className="block text-xs leading-5 text-accent-orange">
          {error}
        </span>
      ) : null}
    </TeamProfileField>
  );
}
