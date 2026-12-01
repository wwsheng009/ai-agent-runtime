import type {
  RuntimeTeamProfile,
  RuntimeTeamProfileVersion,
} from "@/types/runtime";

export type ProfileDetails = {
  profile: RuntimeTeamProfile;
  version: RuntimeTeamProfileVersion;
  versions: RuntimeTeamProfileVersion[];
};

export function getErrorMessage(error: unknown, fallback: string): string {
  return error instanceof Error && error.message.trim()
    ? error.message
    : fallback;
}
