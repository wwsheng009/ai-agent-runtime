import { createContext } from "react";
import type { useWorkspacePageTurn } from "@/pages/workspace-page/use-workspace-page-turn";

type Feedback = ReturnType<typeof useWorkspacePageTurn>["turnFeedback"];

export const TurnFeedbackContext = createContext<(Feedback & { missing?: boolean }) | null>(null);
