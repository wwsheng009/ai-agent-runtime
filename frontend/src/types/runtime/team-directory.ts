export type RuntimeTeamReference = {
  definition_id: string;
  blueprint_key: string;
  version: number;
};

export type RuntimeAvailableTeamMember = {
  member_key: string;
  display_name?: string;
  profile_key?: string;
  lead?: boolean;
};

export type RuntimeAvailableTeam = RuntimeTeamReference & {
  name: string;
  capability?: string;
  members?: RuntimeAvailableTeamMember[];
  goal_template?: string;
  requires_approval: boolean;
};

/** Composer projection adds its local display data to the stable wire identity. */
export type RuntimeSelectedTeam = RuntimeAvailableTeam;

export type RuntimeTeamDirectoryResponse = {
  teams: RuntimeAvailableTeam[];
  count: number;
  limit?: number;
  request_id?: string;
};
