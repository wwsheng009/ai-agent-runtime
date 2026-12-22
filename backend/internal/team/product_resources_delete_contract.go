package team

import "context"

// TeamTemplateArchiver is the additive deletion contract for Definitions.
// Archiving is a soft delete: Runs keep resolving their template_id/version.
type TeamTemplateArchiver interface {
	ArchiveTeamTemplate(ctx context.Context, ownerID, workspaceID, templateID string) error
}

// TeamRunDraftDeleter is the additive deletion contract for Runs. Only drafts
// that never started may be removed; terminal Runs are the execution record.
type TeamRunDraftDeleter interface {
	DeleteTeamRunDraft(ctx context.Context, ownerID, workspaceID, runID string) error
}
