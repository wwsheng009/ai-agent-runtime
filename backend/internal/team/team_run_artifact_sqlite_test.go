package team

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newArtifactDraftRunFixture(t *testing.T) (*SQLiteStore, *TeamRun) {
	t.Helper()
	store, definition, _ := newTeamPlanRunTestFixture(t)
	store.cfg.ArtifactRoot = filepath.Join(t.TempDir(), "artifact-root")
	run, err := store.CreateTeamRunDraft(context.Background(), TeamRunCreateRequest{
		OwnerID:                 "owner-a",
		WorkspaceID:             "workspace-a",
		TemplateID:              definition.ID,
		ExpectedTemplateVersion: definition.Version,
		Goal:                    "Store evidence",
		Config:                  teamRunPlanRuntimeConfig(),
		IdempotencyKey:          "artifact-run-fixture",
	})
	require.NoError(t, err)
	require.NotNil(t, run)
	return store, run
}

func uploadArtifact(t *testing.T, store *SQLiteStore, run *TeamRun, key, name, taskID, retention, content string) (*TeamRunArtifact, bool) {
	t.Helper()
	artifact, created, err := store.CreateTeamRunArtifact(context.Background(), TeamRunArtifactCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		RunID:          run.ID,
		TaskID:         taskID,
		Name:           name,
		MediaType:      "text/plain",
		RetentionClass: retention,
		IdempotencyKey: key,
		CreatedBy:      "owner-a",
	}, strings.NewReader(content))
	require.NoError(t, err)
	require.NotNil(t, artifact)
	return artifact, created
}

func TestTeamRunArtifactUploadDownloadIdempotencyAndScope(t *testing.T) {
	ctx := context.Background()
	store, run := newArtifactDraftRunFixture(t)
	content := "verified artifact content\n"
	sum := sha256.Sum256([]byte(content))
	wantHash := hex.EncodeToString(sum[:])

	artifact, created := uploadArtifact(t, store, run, "artifact-key-1", "evidence.txt", "", TeamRunArtifactRetentionStandard, content)
	require.True(t, created)
	assert.Equal(t, run.ID, artifact.RunID)
	assert.Equal(t, int64(len(content)), artifact.Bytes)
	assert.Equal(t, wantHash, artifact.SHA256)
	assert.Equal(t, TeamRunArtifactRetentionStandard, artifact.RetentionClass)
	require.NotNil(t, artifact.RetentionUntil)
	assert.WithinDuration(t, time.Now().UTC().Add(TeamRunArtifactDefaultStandardRetention), *artifact.RetentionUntil, time.Minute)
	assert.True(t, artifact.Downloadable)
	assert.False(t, artifact.Expired)

	path, err := teamRunArtifactFilePath(store.cfg.ArtifactRoot, artifact.RunID, artifact.ID)
	require.NoError(t, err)
	stored, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, content, string(stored))

	metadataJSON, err := json.Marshal(artifact)
	require.NoError(t, err)
	assert.NotContains(t, string(metadataJSON), "storage_key")
	assert.NotContains(t, string(metadataJSON), "idempotency_key_hash")

	_, created = uploadArtifact(t, store, run, "artifact-key-1", "evidence.txt", "", TeamRunArtifactRetentionStandard, content)
	assert.False(t, created, "the same upload key and digest replay the existing artifact")
	_, _, err = store.CreateTeamRunArtifact(ctx, TeamRunArtifactCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", RunID: run.ID,
		Name: "evidence.txt", MediaType: "text/plain", RetentionClass: TeamRunArtifactRetentionStandard,
		IdempotencyKey: "artifact-key-1", CreatedBy: "owner-a",
	}, strings.NewReader("different content"))
	require.ErrorIs(t, err, ErrTeamRunArtifactIdempotencyConflict)

	artifacts, err := store.ListTeamRunArtifacts(ctx, "owner-a", "workspace-a", run.ID, 0)
	require.NoError(t, err)
	require.Len(t, artifacts, 1)
	assert.Equal(t, artifact.ID, artifacts[0].ID)
	assert.True(t, artifacts[0].Downloadable)

	opened, reader, err := store.OpenTeamRunArtifact(ctx, "owner-a", "workspace-a", run.ID, artifact.ID)
	require.NoError(t, err)
	downloaded, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	assert.Equal(t, artifact.ID, opened.ID)
	assert.Equal(t, content, string(downloaded))

	_, err = store.ListTeamRunArtifacts(ctx, "owner-a", "workspace-b", run.ID, 0)
	require.ErrorIs(t, err, ErrTeamRunNotFound)
	_, _, err = store.OpenTeamRunArtifact(ctx, "owner-b", "workspace-a", run.ID, artifact.ID)
	require.ErrorIs(t, err, ErrTeamRunNotFound)
	err = store.DeleteTeamRunDraft(ctx, "owner-a", "workspace-a", run.ID)
	require.ErrorIs(t, err, ErrTeamRunArtifactsPresent)

	deleted, err := store.DeleteTeamRunArtifact(ctx, "owner-a", "workspace-a", run.ID, artifact.ID)
	require.NoError(t, err)
	require.NotNil(t, deleted.DeletedAt)
	assert.False(t, deleted.Downloadable)
	_, _, err = store.OpenTeamRunArtifact(ctx, "owner-a", "workspace-a", run.ID, artifact.ID)
	require.ErrorIs(t, err, ErrTeamRunArtifactDeleted)
	deleted, err = store.DeleteTeamRunArtifact(ctx, "owner-a", "workspace-a", run.ID, artifact.ID)
	require.NoError(t, err)
	assert.NotNil(t, deleted.DeletedAt)
	_, err = os.Stat(path)
	assert.True(t, os.IsNotExist(err))
	require.NoError(t, store.DeleteTeamRunDraft(ctx, "owner-a", "workspace-a", run.ID))
	var artifactRows int
	require.NoError(t, store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM team_run_artifacts WHERE run_id = ?`, run.ID,
	).Scan(&artifactRows))
	assert.Zero(t, artifactRows, "draft deletion purges tombstoned artifact metadata")
	deletedRun, err := store.GetTeamRun(ctx, "owner-a", run.ID)
	require.NoError(t, err)
	assert.Nil(t, deletedRun)
}

func TestTeamRunArtifactRetentionProtectsActiveEvidenceAndSweepsTerminalRuns(t *testing.T) {
	ctx := context.Background()
	store, run := newArtifactDraftRunFixture(t)
	standard, _ := uploadArtifact(t, store, run, "retention-standard", "standard.txt", "", TeamRunArtifactRetentionStandard, "standard")
	ephemeral, _ := uploadArtifact(t, store, run, "retention-ephemeral", "ephemeral.txt", "", TeamRunArtifactRetentionEphemeral, "ephemeral")
	permanent, _ := uploadArtifact(t, store, run, "retention-permanent", "permanent.txt", "", TeamRunArtifactRetentionPermanent, "permanent")
	require.NotNil(t, standard.RetentionUntil)
	require.NotNil(t, ephemeral.RetentionUntil)
	assert.Nil(t, permanent.RetentionUntil)
	assert.True(t, standard.RetentionUntil.After(*ephemeral.RetentionUntil))

	past := time.Now().UTC().Add(-time.Hour)
	_, err := store.db.ExecContext(ctx, `
		UPDATE team_run_artifacts SET retention_until = ? WHERE run_id = ? AND id = ?
	`, formatTime(past), run.ID, standard.ID)
	require.NoError(t, err)

	artifacts, err := store.ListTeamRunArtifacts(ctx, "owner-a", "workspace-a", run.ID, 0)
	require.NoError(t, err)
	require.Len(t, artifacts, 3, "a draft/non-terminal Run keeps expired evidence")
	_, reader, err := store.OpenTeamRunArtifact(ctx, "owner-a", "workspace-a", run.ID, standard.ID)
	require.NoError(t, err)
	require.NoError(t, reader.Close())

	result, err := store.PruneTeamRunArtifacts(ctx, "owner-a", "workspace-a", run.ID, 0)
	require.NoError(t, err)
	assert.Zero(t, result.Pruned)

	_, err = store.db.ExecContext(ctx, `
		UPDATE team_runs SET status = 'done', phase = 'terminal', terminal_at = ? WHERE id = ?
	`, formatTime(time.Now().UTC()), run.ID)
	require.NoError(t, err)

	result, err = store.SweepExpiredTeamRunArtifacts(ctx, "owner-a", "workspace-a", 50)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Pruned)
	assert.Equal(t, int64(len("standard")), result.BytesReclaimed)

	artifacts, err = store.ListTeamRunArtifacts(ctx, "owner-a", "workspace-a", run.ID, 0)
	require.NoError(t, err)
	require.Len(t, artifacts, 2)
	for _, item := range artifacts {
		assert.NotEqual(t, standard.ID, item.ID)
	}
	_, _, err = store.OpenTeamRunArtifact(ctx, "owner-a", "workspace-a", run.ID, standard.ID)
	require.ErrorIs(t, err, ErrTeamRunArtifactDeleted)
	path, pathErr := teamRunArtifactFilePath(store.cfg.ArtifactRoot, standard.RunID, standard.ID)
	require.NoError(t, pathErr)
	_, statErr := os.Stat(path)
	assert.True(t, os.IsNotExist(statErr))
}

func TestTeamRunArtifactLimitsAndPathContainment(t *testing.T) {
	ctx := context.Background()
	store, run := newArtifactDraftRunFixture(t)
	store.cfg.ArtifactMaxBytes = 4
	_, _, err := store.CreateTeamRunArtifact(ctx, TeamRunArtifactCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", RunID: run.ID,
		Name: "too-large.txt", MediaType: "text/plain", IdempotencyKey: "too-large", CreatedBy: "owner-a",
	}, strings.NewReader("12345"))
	require.ErrorIs(t, err, ErrTeamRunArtifactTooLarge)

	store.cfg.ArtifactMaxBytes = 8
	store.cfg.ArtifactMaxRunBytes = 6
	_, created := uploadArtifact(t, store, run, "quota-1", "first.txt", "", TeamRunArtifactRetentionStandard, "1234")
	require.True(t, created)
	_, _, err = store.CreateTeamRunArtifact(ctx, TeamRunArtifactCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", RunID: run.ID,
		Name: "second.txt", MediaType: "text/plain", IdempotencyKey: "quota-2", CreatedBy: "owner-a",
	}, strings.NewReader("123"))
	require.ErrorIs(t, err, ErrTeamRunArtifactQuotaExceeded)

	_, _, err = store.CreateTeamRunArtifact(ctx, TeamRunArtifactCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", RunID: run.ID,
		Name: "../escape.txt", MediaType: "text/plain", IdempotencyKey: "traversal", CreatedBy: "owner-a",
	}, strings.NewReader("x"))
	require.ErrorIs(t, err, ErrTeamRunArtifactInvalid)
	require.False(t, validTeamRunArtifactPathSegment(".."))
	require.False(t, validTeamRunArtifactPathSegment("../outside"))
	require.False(t, validTeamRunArtifactPathSegment("C:\\outside"))
	require.True(t, validTeamRunArtifactPathSegment("trun_safe-id"))
	_, err = teamRunArtifactFilePath(store.cfg.ArtifactRoot, "../outside", "tart_safe")
	require.ErrorIs(t, err, ErrTeamRunArtifactStorageKeyInvalid)
	_, err = teamRunArtifactRunDir(store.cfg.ArtifactRoot, "../outside")
	require.ErrorIs(t, err, ErrTeamRunArtifactStorageKeyInvalid)

	entries, err := os.ReadDir(filepath.Join(store.cfg.ArtifactRoot, "team-runs", run.ID))
	require.NoError(t, err)
	var regularFiles int
	for _, entry := range entries {
		if !entry.IsDir() && !strings.HasPrefix(entry.Name(), ".upload-") {
			regularFiles++
		}
	}
	assert.Equal(t, 1, regularFiles, "failed uploads must not leave final or temporary files")
}

func TestTeamRunArtifactTaskBindingAndResultRef(t *testing.T) {
	ctx := context.Background()
	fixture := newBudgetRunFixture(t, `{}`)
	fixture.store.cfg.ArtifactRoot = filepath.Join(t.TempDir(), "artifact-root")
	require.GreaterOrEqual(t, len(fixture.tasks), 2)
	task := fixture.tasks[0]

	boundOnUpload, _ := uploadArtifact(t, fixture.store, fixture.run, "task-upload", "task.txt", task.ID, TeamRunArtifactRetentionStandard, "task evidence")
	assert.Equal(t, task.ID, boundOnUpload.TaskID)

	_, _, err := fixture.store.CreateTeamRunArtifact(ctx, TeamRunArtifactCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", RunID: fixture.run.ID,
		TaskID: "missing-task", Name: "missing.txt", MediaType: "text/plain",
		IdempotencyKey: "missing-task", CreatedBy: "owner-a",
	}, strings.NewReader("x"))
	require.ErrorIs(t, err, ErrTeamRunArtifactInvalid)

	artifact, _ := uploadArtifact(t, fixture.store, fixture.run, "result-ref", "result.txt", "", TeamRunArtifactRetentionStandard, "bound by outcome")
	assert.Empty(t, artifact.TaskID)
	ref := "artifact://" + fixture.run.ID + "/" + artifact.ID
	bound, err := fixture.store.BindTeamRunArtifactResult(ctx, fixture.teamID, task.ID, ref)
	require.NoError(t, err)
	assert.True(t, bound)
	reloaded, err := fixture.store.GetTeamRunArtifact(ctx, "owner-a", "workspace-a", fixture.run.ID, artifact.ID)
	require.NoError(t, err)
	assert.Equal(t, task.ID, reloaded.TaskID)

	opaque, _ := uploadArtifact(t, fixture.store, fixture.run, "opaque-ref", "opaque.txt", "", TeamRunArtifactRetentionStandard, "opaque")
	bound, err = fixture.store.BindTeamRunArtifactResult(ctx, fixture.teamID, fixture.tasks[1].ID, "artifact:not-registered")
	require.NoError(t, err)
	assert.False(t, bound)
	opaque, err = fixture.store.GetTeamRunArtifact(ctx, "owner-a", "workspace-a", fixture.run.ID, opaque.ID)
	require.NoError(t, err)
	assert.Empty(t, opaque.TaskID)

	outcomeRef := "artifact:" + boundOnUpload.ID
	services := TaskOutcomeApplyServices{Store: fixture.store}
	reported, err := ApplyTerminalTaskOutcome(ctx, services, TerminalTaskOutcomeRequest{
		Task:            task,
		Outcome:         TaskOutcomeContract{Status: TaskOutcomeDone, Summary: "done"},
		ResultRef:       &outcomeRef,
		DefaultStatus:   TaskOutcomeDone,
		SkipStateUpdate: true,
	})
	require.NoError(t, err)
	require.NotNil(t, reported)
	boundOnUpload, err = fixture.store.GetTeamRunArtifact(ctx, "owner-a", "workspace-a", fixture.run.ID, boundOnUpload.ID)
	require.NoError(t, err)
	assert.Equal(t, task.ID, boundOnUpload.TaskID)
}

func TestTeamRunArtifactPersistsAcrossStoreReopen(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	config := StoreConfig{
		Path:         filepath.Join(root, "team.db"),
		ArtifactRoot: filepath.Join(root, "artifacts"),
	}
	store, err := NewSQLiteStore(&config)
	require.NoError(t, err)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		Goal:           "Persist artifact",
		Config:         json.RawMessage(`{"strategy":"guided","members":[{"id":"lead","name":"Lead","session_id":"session-lead","state":"idle"}]}`),
		IdempotencyKey: "artifact-reopen-run",
	})
	require.NoError(t, err)
	artifact, created := uploadArtifact(t, store, run, "artifact-reopen", "reopen.txt", "", TeamRunArtifactRetentionPermanent, "reopen content")
	require.True(t, created)
	require.NoError(t, store.Close())

	reopened, err := NewSQLiteStore(&config)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	artifacts, err := reopened.ListTeamRunArtifacts(ctx, "owner-a", "workspace-a", run.ID, 0)
	require.NoError(t, err)
	require.Len(t, artifacts, 1)
	assert.Equal(t, artifact.ID, artifacts[0].ID)
	_, reader, err := reopened.OpenTeamRunArtifact(ctx, "owner-a", "workspace-a", run.ID, artifact.ID)
	require.NoError(t, err)
	content, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	assert.Equal(t, "reopen content", string(content))
}
