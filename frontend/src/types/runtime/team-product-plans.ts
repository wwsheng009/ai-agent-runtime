export type RuntimeTeamPlanRoleAssignment = {
  role: string;
  member_key: string;
  capacity: number;
};

export type RuntimeTeamPlanTask = {
  id: string;
  task_key: string;
  phase_key: string;
  phase_name: string;
  kind?: string;
  gate_key?: string;
  role: string;
  assignee: string;
  goal: string;
  depends_on?: string[];
  deliverables?: string[];
  acceptance_condition?: string;
  required: boolean;
  priority: number;
  read_paths?: string[];
  write_paths?: string[];
};

export type RuntimeTeamPlanGate = {
  phase_key: string;
  gate_key: string;
  condition: string;
  on_fail: string;
  task_ids?: string[];
  reviewer_role?: string;
  review_task_id?: string;
};

export type RuntimeTeamPlanLimits = {
  max_tasks: number;
  max_dynamic_tasks: number;
  max_fix_cycles: number;
  max_replan_cycles: number;
};

export type RuntimeTeamPlanConfig = {
  schema_version: number;
  goal: string;
  template_key: string;
  workflow_key: string;
  role_assignments: RuntimeTeamPlanRoleAssignment[];
  tasks: RuntimeTeamPlanTask[];
  gates?: RuntimeTeamPlanGate[];
  limits: RuntimeTeamPlanLimits;
};
