import type { RuntimeTeamProductCapabilities } from "@/types/runtime";

export const jsonMutationHeaders = {
  Accept: "application/json",
  "Content-Type": "application/json",
};

export function isRuntimeTeamProductCapabilitySupported(
  capabilities: RuntimeTeamProductCapabilities | undefined,
  capability: string,
): boolean {
  return capabilities?.[capability] === "supported";
}
