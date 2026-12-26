package team

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTeamProductStoreNormalizesPolicyPreferencesAndSnapshots(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	config := json.RawMessage(`{
		"strategy":"manual",
		"members":[{"id":"member-1","role":"reviewer"}],
		"policy":{"quality":{"review_severity_levels":["medium","critical","medium"]}},
		"preferences":{"execution":{"mode":" sequential ","max_concurrency":4,"max_writers":2}}
	}`)
	definition, err := store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Name:        "Policy-enabled Team",
		Config:      config,
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"strategy":"manual",
		"members":[{"id":"member-1","role":"reviewer"}],
		"policy":{"quality":{"review_severity_levels":["critical","medium"]}},
		"preferences":{"execution":{"mode":"sequential","max_concurrency":4,"max_writers":2}}
	}`, string(definition.Config))

	_, err = store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Name:        "Invalid Team",
		Config:      json.RawMessage(`{"policy":{"failure_handling":{"max_retries":11}}}`),
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrTeamResourceInvalid))

	_, err = store.UpdateTeamTemplate(ctx, TeamTemplateUpdateRequest{
		ID:              definition.ID,
		OwnerID:         "owner-a",
		ExpectedVersion: definition.Version,
		Name:            definition.Name,
		Config:          json.RawMessage(`{"preferences":{"model":{"reasoning_effort":"extreme"}}}`),
	})
	require.ErrorIs(t, err, ErrTeamResourceInvalid)

	inlineRun, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		Goal:           "run with inline policy",
		Config:         config,
		IdempotencyKey: "policy-inline",
	})
	require.NoError(t, err)
	assertSnapshotHasNormalizedTeamSettings(t, inlineRun.Snapshot)

	// A legacy config may still be saved or submitted inline, but is not
	// a published template revision.
	_, err = store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:                 "owner-a",
		WorkspaceID:             "workspace-a",
		TemplateID:              definition.ID,
		ExpectedTemplateVersion: definition.Version,
		Goal:                    "run from definition",
		IdempotencyKey:          "policy-definition",
	})
	require.ErrorIs(t, err, ErrTeamResourceInvalid)
}

func assertSnapshotHasNormalizedTeamSettings(t *testing.T, snapshotJSON json.RawMessage) {
	t.Helper()
	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(snapshotJSON, &envelope))
	assert.JSONEq(t, `{
		"strategy":"manual",
		"members":[{"id":"member-1","role":"reviewer"}],
		"policy":{"quality":{"review_severity_levels":["critical","medium"]}},
		"preferences":{"execution":{"mode":"sequential","max_concurrency":4,"max_writers":2}}
	}`, string(envelope.Config))
}
