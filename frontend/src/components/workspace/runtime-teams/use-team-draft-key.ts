import { useRef } from "react";

import type { RuntimeCreateTeamRunDraftRequest } from "@/types/runtime";
import { createIdempotencyKey } from "./team-studio/team-studio-model";

type TeamDraftKey = {
  (request: RuntimeCreateTeamRunDraftRequest): string;
  clear: () => void;
};

// One key per submitted payload for the lifetime of this creation dialog.
// A network failure may hide a successful commit, including Session bindings.
export function useTeamDraftKey() {
  const keys = useRef(new Map<string, string>());
  const getKey = ((request: RuntimeCreateTeamRunDraftRequest) => {
    const fingerprint = JSON.stringify(request);
    let key = keys.current.get(fingerprint);
    if (!key) {
      key = createIdempotencyKey();
      keys.current.set(fingerprint, key);
    }
    return key;
  }) as TeamDraftKey;
  getKey.clear = () => keys.current.clear();
  return getKey;
}
