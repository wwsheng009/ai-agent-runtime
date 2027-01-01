// Matches agentconfig.ConcreteModelName. Patterns are configuration, not model IDs.
export function concreteModelID(value: string | undefined): string {
  return typeof value === "string" && !value.includes("*") ? value.trim() : "";
}
