import { useState } from "react";
import { useTranslation } from "react-i18next";

import { createRuntimeTeamMemberBinding } from "@/api/runtime/teams";
import { Button } from "@/components/ui/button";

import { TextField } from "./team-blueprint-editor-field-primitives";
import { TeamFormDialog } from "./team-form-dialog";

export function TeamMemberBindingQuickCreateDialog({
  profileKey,
  minimumCapacity,
  onClose,
  onCreated,
}: {
  profileKey: string;
  minimumCapacity: number;
  onClose: () => void;
  onCreated: (bindingId: string) => void;
}) {
  const { t } = useTranslation("workspace");
  const translate = (key: string, fallback: string) =>
    String(t(key as never, { defaultValue: fallback } as never));
  const [userID, setUserID] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [capacity, setCapacity] = useState(minimumCapacity);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const validCapacity =
    Number.isFinite(capacity) &&
    capacity >= minimumCapacity &&
    capacity <= 128;

  async function submit() {
    if (!profileKey || !userID.trim() || !validCapacity || busy) return;
    setBusy(true);
    setError(null);
    try {
      const response = await createRuntimeTeamMemberBinding({
        profile_key: profileKey,
        user_id: userID.trim(),
        display_name: displayName.trim() || userID.trim(),
        capacity,
        enabled: true,
      });
      onCreated(response.binding.id);
    } catch (cause) {
      setError(
        cause instanceof Error && cause.message.trim()
          ? cause.message
          : translate(
              "panels.teamsPanels.memberBindings.createFailed",
              "The member binding could not be created.",
            ),
      );
    } finally {
      setBusy(false);
    }
  }

  return (
    <TeamFormDialog
      label={translate(
        "panels.teamsPanels.memberBindings.dialogTitle",
        "Bind a workspace member",
      )}
      size="narrow"
      onClose={onClose}
    >
      <div className="grid gap-3">
        <p className="text-xs leading-5 text-muted-foreground">
          {translate(
            "panels.teamsPanels.memberBindings.dialogHint",
            "A binding attributes a role to a user. Each Team Run still receives a fresh isolated Session.",
          )}
        </p>
        <p className="rounded-control border border-border bg-surface-softer px-3 py-2 text-sm text-foreground">
          {translate(
            "panels.teamsPanels.memberBindings.profile",
            "Role",
          )}: <span className="font-mono">{profileKey}</span>
        </p>
        <TextField
          disabled={busy}
          id="team-member-binding-user"
          label={translate(
            "panels.teamsPanels.memberBindings.userId",
            "User ID",
          )}
          onChange={(value) => setUserID(String(value))}
          required
          value={userID}
        />
        <TextField
          disabled={busy}
          id="team-member-binding-display-name"
          label={translate(
            "panels.teamsPanels.memberBindings.displayName",
            "Display name",
          )}
          onChange={(value) => setDisplayName(String(value))}
          value={displayName}
        />
        <TextField
          disabled={busy}
          id="team-member-binding-capacity"
          label={translate(
            "panels.teamsPanels.memberBindings.capacity",
            "Capacity",
          )}
          min={minimumCapacity}
          max={128}
          onChange={(value) =>
            setCapacity(typeof value === "number" ? value : Number(value))
          }
          step={1}
          type="number"
          value={capacity}
        />
        {error ? (
          <p
            className="rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
            role="alert"
          >
            {error}
          </p>
        ) : null}
        <div className="flex justify-end gap-2">
          <Button onClick={onClose} size="sm" type="button" variant="ghost">
            {translate("panels.teamsPanels.formDialog.cancel", "Cancel")}
          </Button>
          <Button
            disabled={
              busy ||
              !profileKey ||
              !userID.trim() ||
              !validCapacity
            }
            onClick={() => void submit()}
            size="sm"
            type="button"
          >
            {busy
              ? translate(
                  "panels.teamsPanels.memberBindings.creating",
                  "Creating…",
                )
              : translate(
                  "panels.teamsPanels.memberBindings.create",
                  "Create binding",
                )}
          </Button>
        </div>
      </div>
    </TeamFormDialog>
  );
}
