import { InfoIcon } from "lucide-react";
import {
  Children,
  cloneElement,
  isValidElement,
  type ReactElement,
  type ReactNode,
  useId,
} from "react";

type ConfigFormFieldProps = {
  children: ReactNode;
  description?: string;
  error?: string;
  label: string;
};

type LabelableControlElement = ReactElement<{
  "aria-describedby"?: string;
  "aria-invalid"?: boolean;
  id?: string;
}>;

const LABELABLE_CONTROL_TYPES = new Set([
  "button",
  "input",
  "meter",
  "output",
  "progress",
  "select",
  "textarea",
]);

function isLabelableControl(node: ReactNode): node is LabelableControlElement {
  return (
    Children.count(node) === 1 &&
    isValidElement<{ id?: string }>(node) &&
    typeof node.type === "string" &&
    LABELABLE_CONTROL_TYPES.has(node.type)
  );
}

export function ConfigFormField({
  children,
  description,
  error,
  label,
}: ConfigFormFieldProps) {
  const generatedFieldId = useId();
  const labelableChild = isLabelableControl(children) ? children : null;
  const fieldId =
    labelableChild && typeof labelableChild.props.id === "string" && labelableChild.props.id.length > 0
      ? labelableChild.props.id
      : labelableChild
        ? generatedFieldId
        : undefined;
  const errorId = error ? `${fieldId ?? generatedFieldId}-error` : undefined;
  const describedBy = [labelableChild?.props["aria-describedby"], errorId]
    .filter(Boolean)
    .join(" ");
  const renderedChildren =
    labelableChild && fieldId !== labelableChild.props.id
      ? cloneElement(labelableChild, {
          id: fieldId,
          ...(error
            ? {
                "aria-describedby": describedBy,
                "aria-invalid": true,
              }
            : {}),
        })
      : children;

  return (
    <div className="rounded-card border border-border bg-surface-softer p-3">
      <div className="flex items-center gap-2">
        {fieldId ? (
          <label htmlFor={fieldId} className="text-sm font-semibold text-foreground">
            {label}
          </label>
        ) : (
          <div className="text-sm font-semibold text-foreground">{label}</div>
        )}
        {description ? (
          <span
            title={description}
            className="inline-flex size-5 items-center justify-center rounded-[0.6rem] border border-border bg-surface-solid text-muted-foreground"
          >
            <InfoIcon size={12} />
          </span>
        ) : null}
      </div>
      <div className="mt-2">{renderedChildren}</div>
      {error ? (
        <p
          id={errorId}
          role="alert"
          className="mt-1.5 text-xs text-analytics-warning"
        >
          {error}
        </p>
      ) : null}
    </div>
  );
}
