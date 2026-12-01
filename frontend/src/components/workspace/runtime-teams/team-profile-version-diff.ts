import type { RuntimeTeamProfileVersion } from "@/types/runtime";

export type ProfileVersionChange = {
  after?: unknown;
  before?: unknown;
  kind: "added" | "changed" | "removed";
  path: string;
};

export function collectProfileVersionChanges(
  before: RuntimeTeamProfileVersion["config"] | undefined,
  after: RuntimeTeamProfileVersion["config"],
  hasPreviousVersion: boolean,
): ProfileVersionChange[] {
  const beforeValues = flattenProfileVersionConfig(before);
  const afterValues = flattenProfileVersionConfig(after);
  const paths = new Set([...beforeValues.keys(), ...afterValues.keys()]);

  return [...paths]
    .sort()
    .flatMap<ProfileVersionChange>((path) => {
      const beforeValue = beforeValues.get(path);
      const afterValue = afterValues.get(path);
      const hasBefore = beforeValues.has(path);
      const hasAfter = afterValues.has(path);
      if (
        hasBefore &&
        hasAfter &&
        serializeProfileVersionValue(beforeValue) ===
          serializeProfileVersionValue(afterValue)
      ) {
        return [];
      }
      if (!hasBefore && !hasPreviousVersion) {
        return [{ after: afterValue, kind: "added", path }];
      }
      return [
        {
          after: hasAfter ? afterValue : undefined,
          before: hasBefore ? beforeValue : undefined,
          kind: !hasBefore ? "added" : !hasAfter ? "removed" : "changed",
          path,
        },
      ];
    });
}

function flattenProfileVersionConfig(
  value: unknown,
  path = "",
  result = new Map<string, unknown>(),
): Map<string, unknown> {
  if (value === null || typeof value !== "object" || Array.isArray(value)) {
    if (path) result.set(path, value);
    return result;
  }

  const entries = Object.entries(value);
  if (entries.length === 0) {
    if (path) result.set(path, value);
    return result;
  }
  for (const [key, child] of entries) {
    flattenProfileVersionConfig(child, path ? `${path}.${key}` : key, result);
  }
  return result;
}

function serializeProfileVersionValue(value: unknown): string {
  if (value === null || typeof value !== "object") {
    return JSON.stringify(value);
  }
  if (Array.isArray(value)) {
    return `[${value.map(serializeProfileVersionValue).join(",")}]`;
  }
  return `{${Object.entries(value)
    .sort(([left], [right]) => (left < right ? -1 : left > right ? 1 : 0))
    .map(
      ([key, child]) =>
        `${JSON.stringify(key)}:${serializeProfileVersionValue(child)}`,
    )
    .join(",")}}`;
}

export function formatProfileVersionValue(value: unknown): string {
  if (typeof value === "string") return value;
  return JSON.stringify(value, null, 2) ?? String(value);
}
