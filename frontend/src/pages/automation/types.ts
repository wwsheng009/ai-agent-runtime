import type {
  RuntimeScheduleStatus,
  RuntimeScheduleTargetKind,
} from "@/types/runtime";

export type AutomationView = "list" | "runs" | "templates";

export type AutomationStatusFilter = "all" | RuntimeScheduleStatus;

export type AutomationTargetFilter = "all" | RuntimeScheduleTargetKind;
