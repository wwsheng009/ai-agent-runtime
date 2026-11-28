package team

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPreviewTeamRunPromptUsesOnlyImmutableSnapshotAndExplainsUnavailableProfile(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-preview",
		WorkspaceID: "workspace-preview",
		Goal:        "Review the prompt composition safely.",
		Config: json.RawMessage(`{
			"instructions":"Use only evidence from the Run snapshot.",
			"members":[{"id":"member-reviewer","name":"Reviewer","profile":"backend-engineer","session_id":"secret-session-id","state":"idle"}],
			"tasks":[{
				"id":"task-review",
				"title":"Review the composition",
				"goal":"Check the visible prompt sections.",
				"task_type":"verify",
				"task_subject":"prompt preview",
				"difficulty":"normal",
				"difficulty_rationale":"The scope is bounded by the immutable Run snapshot.",
				"constraints":["do not expose secrets"],
				"inputs":["snapshot"],
				"read_paths":["backend/internal/team"],
				"write_paths":["backend/internal/api"],
				"deliverables":["review report"],
				"verification":["focused unit test"]
			}],
			"policy":{"quality":{"require_evidence_for_completion":true}},
			"runtime_system_prompt":"system-prompt-secret-marker",
			"api_key":"api-secret-marker",
			"preferences":{"output":{"detail_level":"normal"}}
		}`),
		IdempotencyKey: "preview-run-1",
		RequestID:      "preview-request-1",
	})
	require.NoError(t, err)
	require.NotNil(t, run)

	beforeSnapshot := append([]byte(nil), run.Snapshot...)
	beforeVersion := run.Version
	beforeStatus := run.Status
	beforePhase := run.Phase
	beforeEventSeq := run.EventSeq

	preview, err := PreviewTeamRunPrompt(*run, "member-reviewer", "task-review")
	require.NoError(t, err)
	require.NotNil(t, preview)
	assert.Equal(t, run.ID, preview.RunID)
	assert.Equal(t, run.Version, preview.Version)
	assert.Equal(t, "task-review", preview.TaskID)
	assert.Contains(t, preview.Composition.EffectivePrompt, "Use only evidence from the Run snapshot.")
	assert.Contains(t, preview.Composition.EffectivePrompt, "Task type: verify")
	assert.Contains(t, preview.Composition.EffectivePrompt, "Task subject: prompt preview")
	assert.Contains(t, preview.Composition.EffectivePrompt, "Verification: focused unit test")
	assert.Contains(t, preview.Composition.EffectivePrompt, "Team policy")
	assert.Len(t, preview.Composition.Manifest.UnavailableSections, 1)
	assert.Equal(t, "profile_role", preview.Composition.Manifest.UnavailableSections[0].Key)
	assert.Equal(t, "teammate_profile_not_frozen_in_run_snapshot", preview.Composition.Manifest.UnavailableSections[0].Reason)
	instructionsSection := preview.Composition.Manifest.Sections[1]
	assert.Equal(t, "team_run.snapshot.config.instructions", instructionsSection.Source)

	serialized, err := json.Marshal(preview)
	require.NoError(t, err)
	output := string(serialized)
	assert.NotContains(t, output, "member-reviewer")
	assert.NotContains(t, output, "secret-session-id")
	assert.NotContains(t, output, "backend-engineer")
	assert.NotContains(t, output, "system-prompt-secret-marker")
	assert.NotContains(t, output, "api-secret-marker")

	assert.Equal(t, beforeSnapshot, []byte(run.Snapshot))
	assert.Equal(t, beforeVersion, run.Version)
	assert.Equal(t, beforeStatus, run.Status)
	assert.Equal(t, beforePhase, run.Phase)
	assert.Equal(t, beforeEventSeq, run.EventSeq)
}

func TestPreviewTeamRunPromptRejectsInvalidAndDuplicateSelections(t *testing.T) {
	tests := []struct {
		name   string
		config string
		member string
		task   string
	}{
		{
			name:   "unknown member",
			config: `{"members":[{"id":"member-1"}],"tasks":[{"id":"task-1","goal":"inspect"}]}`,
			member: "missing-member",
			task:   "task-1",
		},
		{
			name:   "unknown task",
			config: `{"members":[{"id":"member-1"}],"tasks":[{"id":"task-1","goal":"inspect"}]}`,
			member: "member-1",
			task:   "missing-task",
		},
		{
			name:   "duplicate member",
			config: `{"members":[{"id":"member-1"},{"id":"member-1"}],"tasks":[{"id":"task-1","goal":"inspect"}]}`,
			member: "member-1",
			task:   "task-1",
		},
		{
			name:   "duplicate task",
			config: `{"members":[{"id":"member-1"}],"tasks":[{"id":"task-1","goal":"inspect"},{"id":"task-1","goal":"inspect again"}]}`,
			member: "member-1",
			task:   "task-1",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := newTestStore(t)
			run, err := store.CreateTeamRunDraft(context.Background(), TeamRunCreateRequest{
				OwnerID:        "owner-preview",
				WorkspaceID:    "workspace-preview",
				Goal:           "Validate selection.",
				Config:         json.RawMessage(test.config),
				IdempotencyKey: "preview-" + strings.ReplaceAll(test.name, " ", "-"),
			})
			require.NoError(t, err)
			_, err = PreviewTeamRunPrompt(*run, test.member, test.task)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrTeamPromptPreviewInvalid)
		})
	}
}

func TestPreviewTeamRunPromptRejectsCorruptAndMismatchedSnapshots(t *testing.T) {
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(context.Background(), TeamRunCreateRequest{
		OwnerID:        "owner-preview",
		WorkspaceID:    "workspace-preview",
		Goal:           "Validate snapshot integrity.",
		Config:         json.RawMessage(`{"members":[{"id":"member-1"}],"tasks":[{"id":"task-1","goal":"inspect"}]}`),
		IdempotencyKey: "preview-integrity",
	})
	require.NoError(t, err)

	corrupt := *run
	corrupt.Snapshot = append(append([]byte(nil), run.Snapshot...), ' ')
	_, err = PreviewTeamRunPrompt(corrupt, "member-1", "task-1")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTeamRunSnapshotCorrupt)

	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(run.Snapshot, &envelope))
	envelope.OwnerID = "different-owner"
	mismatchedSnapshot, err := json.Marshal(envelope)
	require.NoError(t, err)
	mismatched := *run
	mismatched.Snapshot = mismatchedSnapshot
	mismatched.SnapshotChecksum = digestTeamResource(mismatchedSnapshot)
	_, err = PreviewTeamRunPrompt(mismatched, "member-1", "task-1")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTeamRunSnapshotCorrupt)
}

func TestPreviewTeamRunPromptRequiresSelection(t *testing.T) {
	_, err := PreviewTeamRunPrompt(TeamRun{}, "", "")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrTeamPromptPreviewInvalid))
}
