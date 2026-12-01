package runtimeapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"path/filepath"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func TestTeamRunArtifactAPIUploadDownloadDeleteAndScope(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{
		Path:                filepath.Join(t.TempDir(), "team-artifact-api.db"),
		ArtifactMaxBytes:    64,
		ArtifactMaxRunBytes: 128,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice-workspace-a": {UserID: "alice", WorkspaceID: "workspace-a"},
			"alice-workspace-b": {UserID: "alice", WorkspaceID: "workspace-b"},
			"bob-workspace-a":   {UserID: "bob", WorkspaceID: "workspace-a"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	doJSON := func(method, path, key, body string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		if key != "" {
			request.Header.Set("X-API-Key", key)
		}
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	created := doJSON(http.MethodPost, "/api/runtime/team-runs", "alice-workspace-a", `{
		"goal":"Publish evidence",
		"config":{
			"strategy":"guided",
			"lead_session_id":"session-lead",
			"members":[{"id":"lead","name":"Lead","session_id":"session-lead","state":"idle"}]
		}
	}`, map[string]string{"Idempotency-Key": "artifact-api-run"})
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var createPayload struct {
		Run          team.TeamRun      `json:"run"`
		Capabilities map[string]string `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createPayload))
	require.Equal(t, "supported", createPayload.Capabilities["artifact_download"])
	require.Equal(t, "supported", createPayload.Capabilities["artifact_retention"])

	content := "downloadable evidence"
	sum := sha256.Sum256([]byte(content))
	wantHash := hex.EncodeToString(sum[:])
	doUpload := func(key, content, retention string) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		require.NoError(t, writer.WriteField("name", "evidence.txt"))
		require.NoError(t, writer.WriteField("media_type", "text/plain"))
		require.NoError(t, writer.WriteField("retention_class", retention))
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", `form-data; name="file"; filename="evidence.txt"`)
		header.Set("Content-Type", "text/plain")
		part, err := writer.CreatePart(header)
		require.NoError(t, err)
		_, err = part.Write([]byte(content))
		require.NoError(t, err)
		require.NoError(t, writer.Close())

		request := httptest.NewRequest(
			http.MethodPost,
			"/api/runtime/team-runs/"+createPayload.Run.ID+"/artifacts",
			&body,
		)
		request.Header.Set("Content-Type", writer.FormDataContentType())
		request.Header.Set("X-API-Key", "alice-workspace-a")
		request.Header.Set("Idempotency-Key", key)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	uploaded := doUpload("artifact-api-upload", content, team.TeamRunArtifactRetentionStandard)
	require.Equal(t, http.StatusCreated, uploaded.Code, uploaded.Body.String())
	var uploadPayload struct {
		RunID        string                     `json:"run_id"`
		Artifact     team.TeamRunArtifact       `json:"artifact"`
		Replayed     bool                       `json:"replayed"`
		Policy       team.TeamRunArtifactPolicy `json:"policy"`
		Capabilities map[string]string          `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(uploaded.Body.Bytes(), &uploadPayload))
	assert.Equal(t, createPayload.Run.ID, uploadPayload.RunID)
	assert.False(t, uploadPayload.Replayed)
	assert.Equal(t, wantHash, uploadPayload.Artifact.SHA256)
	assert.Equal(t, int64(len(content)), uploadPayload.Artifact.Bytes)
	assert.Equal(t, int64(64), uploadPayload.Policy.MaxFileBytes)
	assert.Equal(t, "supported", uploadPayload.Capabilities["artifact_download"])
	assert.NotContains(t, uploaded.Body.String(), "storage_key")

	replayed := doUpload("artifact-api-upload", content, team.TeamRunArtifactRetentionStandard)
	require.Equal(t, http.StatusOK, replayed.Code, replayed.Body.String())
	var replayPayload struct {
		Artifact team.TeamRunArtifact `json:"artifact"`
		Replayed bool                 `json:"replayed"`
	}
	require.NoError(t, json.Unmarshal(replayed.Body.Bytes(), &replayPayload))
	assert.True(t, replayPayload.Replayed)
	assert.Equal(t, uploadPayload.Artifact.ID, replayPayload.Artifact.ID)

	conflict := doUpload("artifact-api-upload", "different content", team.TeamRunArtifactRetentionStandard)
	require.Equal(t, http.StatusConflict, conflict.Code, conflict.Body.String())
	require.Contains(t, conflict.Body.String(), "TEAM_RUN_ARTIFACT_IDEMPOTENCY_CONFLICT")

	listed := doJSON(http.MethodGet,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/artifacts?limit=10",
		"alice-workspace-a", "", nil)
	require.Equal(t, http.StatusOK, listed.Code, listed.Body.String())
	var listPayload struct {
		RunID        string                     `json:"run_id"`
		Artifacts    []team.TeamRunArtifact     `json:"artifacts"`
		Count        int                        `json:"count"`
		Policy       team.TeamRunArtifactPolicy `json:"policy"`
		Capabilities map[string]string          `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(listed.Body.Bytes(), &listPayload))
	assert.Equal(t, createPayload.Run.ID, listPayload.RunID)
	assert.Equal(t, 1, listPayload.Count)
	require.Len(t, listPayload.Artifacts, 1)
	assert.True(t, listPayload.Artifacts[0].Downloadable)
	assert.Equal(t, int64(64), listPayload.Policy.MaxFileBytes)
	assert.Equal(t, "supported", listPayload.Capabilities["artifact_retention"])

	downloadPath := "/api/runtime/team-runs/" + createPayload.Run.ID + "/artifacts/" + uploadPayload.Artifact.ID + "/download"
	download := doJSON(http.MethodGet, downloadPath, "alice-workspace-a", "", nil)
	require.Equal(t, http.StatusOK, download.Code, download.Body.String())
	assert.Equal(t, content, download.Body.String())
	assert.Contains(t, download.Header().Get("Content-Disposition"), "evidence.txt")
	assert.Equal(t, wantHash, download.Header().Get("X-Content-SHA256"))
	assert.Equal(t, "private, no-store", download.Header().Get("Cache-Control"))

	otherWorkspace := doJSON(http.MethodGet, downloadPath, "alice-workspace-b", "", nil)
	require.Equal(t, http.StatusNotFound, otherWorkspace.Code)
	assert.NotContains(t, otherWorkspace.Body.String(), content)
	otherOwner := doJSON(http.MethodGet, downloadPath, "bob-workspace-a", "", nil)
	require.Equal(t, http.StatusNotFound, otherOwner.Code)

	tooLargeContent := string(bytes.Repeat([]byte("x"), 65))
	tooLarge := doUpload("artifact-api-too-large", tooLargeContent, team.TeamRunArtifactRetentionStandard)
	require.Equal(t, http.StatusRequestEntityTooLarge, tooLarge.Code, tooLarge.Body.String())
	require.Contains(t, tooLarge.Body.String(), "TEAM_RUN_ARTIFACT_TOO_LARGE")

	missingKeyRequest := httptest.NewRequest(
		http.MethodPost,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/artifacts",
		nil,
	)
	missingKeyRequest.Header.Set("X-API-Key", "alice-workspace-a")
	missingKeyRecorder := httptest.NewRecorder()
	router.ServeHTTP(missingKeyRecorder, missingKeyRequest)
	require.Equal(t, http.StatusBadRequest, missingKeyRecorder.Code, missingKeyRecorder.Body.String())

	pruned := doJSON(http.MethodPost,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/artifacts/prune",
		"alice-workspace-a", "", nil)
	require.Equal(t, http.StatusOK, pruned.Code, pruned.Body.String())
	var prunePayload struct {
		Prune team.TeamRunArtifactPruneResult `json:"prune"`
	}
	require.NoError(t, json.Unmarshal(pruned.Body.Bytes(), &prunePayload))
	assert.Equal(t, 0, prunePayload.Prune.Pruned, "a non-terminal Run's evidence is preserved")

	deleted := doJSON(http.MethodDelete,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/artifacts/"+uploadPayload.Artifact.ID,
		"alice-workspace-a", "", nil)
	require.Equal(t, http.StatusOK, deleted.Code, deleted.Body.String())
	afterDelete := doJSON(http.MethodGet, downloadPath, "alice-workspace-a", "", nil)
	require.Equal(t, http.StatusGone, afterDelete.Code, afterDelete.Body.String())
	require.Contains(t, afterDelete.Body.String(), "TEAM_RUN_ARTIFACT_DELETED")

	emptyList := doJSON(http.MethodGet,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/artifacts",
		"alice-workspace-a", "", nil)
	require.Equal(t, http.StatusOK, emptyList.Code)
	require.NoError(t, json.Unmarshal(emptyList.Body.Bytes(), &listPayload))
	assert.Zero(t, listPayload.Count)
}
