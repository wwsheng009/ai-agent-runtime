package team

import "context"

// TeamDefinitionArchiver is the additive deletion contract for Definitions.
// Archiving is a soft delete: Runs keep resolving their definition_id/version.
type TeamDefinitionArchiver interface {
	ArchiveTeamDefinition(ctx context.Context, ownerID, workspaceID, definitionID string) error
}

// TeamRunDraftDeleter is the additive deletion contract for Runs. Only drafts
// that never started may be removed; terminal Runs are the execution record.
type TeamRunDraftDeleter interface {
	DeleteTeamRunDraft(ctx context.Context, ownerID, workspaceID, runID string) error
}
