package runtimeapi

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

const maxTeamRunArtifactMetadataBytes = 4 << 10

type teamRunArtifactUploadError struct {
	status  int
	code    string
	message string
}

func (e *teamRunArtifactUploadError) Error() string {
	if e == nil {
		return ""
	}
	return e.message
}

type teamRunArtifactUploadForm struct {
	TempPath       string
	FileName       string
	Name           string
	MediaType      string
	TaskID         string
	RetentionClass string
}

func (h *Handler) teamRunArtifactStore(w http.ResponseWriter, r *http.Request, store team.TeamTemplateRunStore) (team.TeamRunArtifactStore, bool) {
	artifactStore, ok := store.(team.TeamRunArtifactStore)
	if !ok || artifactStore == nil || !artifactStore.TeamRunArtifactStorageEnabled() {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_RUN_ARTIFACTS_UNAVAILABLE",
			"Team Run artifact storage is unavailable for this runtime store", "unavailable", true)
		return nil, false
	}
	return artifactStore, true
}

// ListTeamRunArtifacts returns owner/workspace-scoped metadata and the
// effective storage policy. Storage keys are never exposed.
func (h *Handler) ListTeamRunArtifacts(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	artifactStore, ok := h.teamRunArtifactStore(w, r, store)
	if !ok {
		return
	}
	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID", "invalid limit", "validation", false)
		return
	}
	runID := strings.TrimSpace(mux.Vars(r)["id"])
	artifacts, err := artifactStore.ListTeamRunArtifacts(
		r.Context(), identity.OwnerID, identity.WorkspaceID, runID, limit,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run_id":       runID,
		"artifacts":    artifacts,
		"count":        len(artifacts),
		"policy":       artifactStore.TeamRunArtifactPolicy(),
		"capabilities": h.teamRunCapabilitiesWithLLM(store),
		"request_id":   teamProductRequestID(w, r),
	})
}

// UploadTeamRunArtifact accepts one multipart file plus bounded metadata. The
// handler spools the request so fields may appear before or after the file;
// the store recomputes SHA-256 and enforces both the file and Run quotas.
func (h *Handler) UploadTeamRunArtifact(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	artifactStore, ok := h.teamRunArtifactStore(w, r, store)
	if !ok {
		return
	}
	policy := artifactStore.TeamRunArtifactPolicy()
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID",
			"Idempotency-Key header is required", "validation", false)
		return
	}
	form, uploadErr := parseTeamRunArtifactUpload(w, r, policy)
	if uploadErr != nil {
		writeTeamProductError(w, r, uploadErr.status, uploadErr.code, uploadErr.message, "validation", uploadErr.status == http.StatusServiceUnavailable)
		return
	}
	defer func() {
		if form.TempPath != "" {
			_ = os.Remove(form.TempPath)
		}
	}()
	content, err := os.Open(form.TempPath)
	if err != nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_RUN_ARTIFACT_STORAGE_UNAVAILABLE",
			"Team Run artifact upload staging file is unavailable", "unavailable", true)
		return
	}
	defer content.Close()

	runID := strings.TrimSpace(mux.Vars(r)["id"])
	artifact, created, err := artifactStore.CreateTeamRunArtifact(r.Context(), team.TeamRunArtifactCreateRequest{
		OwnerID:        identity.OwnerID,
		WorkspaceID:    identity.WorkspaceID,
		RunID:          runID,
		TaskID:         form.TaskID,
		Name:           form.Name,
		MediaType:      form.MediaType,
		RetentionClass: form.RetentionClass,
		IdempotencyKey: idempotencyKey,
		CreatedBy:      identity.OwnerID,
	}, content)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	status := http.StatusCreated
	if !created {
		status = http.StatusOK
	}
	writeTeamProductJSON(w, status, map[string]interface{}{
		"run_id":       runID,
		"artifact":     artifact,
		"replayed":     !created,
		"policy":       policy,
		"capabilities": h.teamRunCapabilitiesWithLLM(store),
		"request_id":   teamProductRequestID(w, r),
	})
}

func parseTeamRunArtifactUpload(w http.ResponseWriter, r *http.Request, policy team.TeamRunArtifactPolicy) (*teamRunArtifactUploadForm, *teamRunArtifactUploadError) {
	if policy.MaxFileBytes <= 0 {
		return nil, &teamRunArtifactUploadError{status: http.StatusServiceUnavailable, code: "TEAM_RUN_ARTIFACT_STORAGE_UNAVAILABLE", message: "Team Run artifact upload limit is unavailable"}
	}
	requestLimit := policy.MaxFileBytes + (2 << 20)
	if requestLimit < 1<<20 {
		requestLimit = 1 << 20
	}
	r.Body = http.MaxBytesReader(w, r.Body, requestLimit)
	multipartReader, err := r.MultipartReader()
	if err != nil {
		return nil, &teamRunArtifactUploadError{status: http.StatusBadRequest, code: "TEAM_RUN_ARTIFACT_INVALID", message: "request must be multipart/form-data with one file"}
	}
	form := &teamRunArtifactUploadForm{RetentionClass: team.TeamRunArtifactRetentionStandard}
	seenFields := make(map[string]struct{})
	fileSeen := false
	tempPath := ""
	cleanup := func() {
		if tempPath != "" {
			_ = os.Remove(tempPath)
		}
	}
	for {
		part, err := multipartReader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			cleanup()
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				return nil, &teamRunArtifactUploadError{status: http.StatusRequestEntityTooLarge, code: "TEAM_RUN_ARTIFACT_TOO_LARGE", message: "Team Run artifact request exceeds the upload limit"}
			}
			return nil, &teamRunArtifactUploadError{status: http.StatusBadRequest, code: "TEAM_RUN_ARTIFACT_INVALID", message: "invalid multipart Team Run artifact request"}
		}
		name := strings.TrimSpace(part.FormName())
		fileName := strings.TrimSpace(part.FileName())
		if name == "" {
			_ = part.Close()
			cleanup()
			return nil, &teamRunArtifactUploadError{status: http.StatusBadRequest, code: "TEAM_RUN_ARTIFACT_INVALID", message: "multipart field name is required"}
		}
		if fileName != "" {
			if name != "file" || fileSeen {
				_ = part.Close()
				cleanup()
				return nil, &teamRunArtifactUploadError{status: http.StatusBadRequest, code: "TEAM_RUN_ARTIFACT_INVALID", message: "exactly one file part named file is required"}
			}
			fileSeen = true
			form.FileName = fileName
			form.MediaType = strings.TrimSpace(part.Header.Get("Content-Type"))
			temp, err := os.CreateTemp("", "team-run-artifact-upload-*")
			if err != nil {
				_ = part.Close()
				return nil, &teamRunArtifactUploadError{status: http.StatusServiceUnavailable, code: "TEAM_RUN_ARTIFACT_STORAGE_UNAVAILABLE", message: "Team Run artifact upload staging is unavailable"}
			}
			tempPath = temp.Name()
			written, copyErr := io.Copy(temp, io.LimitReader(part, policy.MaxFileBytes+1))
			closeErr := temp.Close()
			_ = part.Close()
			if copyErr != nil {
				cleanup()
				var maxBytesErr *http.MaxBytesError
				if errors.As(copyErr, &maxBytesErr) {
					return nil, &teamRunArtifactUploadError{status: http.StatusRequestEntityTooLarge, code: "TEAM_RUN_ARTIFACT_TOO_LARGE", message: "Team Run artifact request exceeds the upload limit"}
				}
				return nil, &teamRunArtifactUploadError{status: http.StatusBadRequest, code: "TEAM_RUN_ARTIFACT_INVALID", message: "failed to read the uploaded artifact"}
			}
			if closeErr != nil {
				cleanup()
				return nil, &teamRunArtifactUploadError{status: http.StatusServiceUnavailable, code: "TEAM_RUN_ARTIFACT_STORAGE_UNAVAILABLE", message: "failed to finalize the uploaded artifact staging file"}
			}
			if written > policy.MaxFileBytes {
				cleanup()
				return nil, &teamRunArtifactUploadError{status: http.StatusRequestEntityTooLarge, code: "TEAM_RUN_ARTIFACT_TOO_LARGE", message: fmt.Sprintf("Team Run artifact exceeds the %d-byte per-file limit", policy.MaxFileBytes)}
			}
			continue
		}
		if _, exists := seenFields[name]; exists {
			_ = part.Close()
			cleanup()
			return nil, &teamRunArtifactUploadError{status: http.StatusBadRequest, code: "TEAM_RUN_ARTIFACT_INVALID", message: "duplicate multipart metadata field"}
		}
		switch name {
		case "name", "media_type", "task_id", "retention_class":
		default:
			_ = part.Close()
			cleanup()
			return nil, &teamRunArtifactUploadError{status: http.StatusBadRequest, code: "TEAM_RUN_ARTIFACT_INVALID", message: "unsupported multipart metadata field"}
		}
		value, readErr := io.ReadAll(io.LimitReader(part, maxTeamRunArtifactMetadataBytes+1))
		_ = part.Close()
		if readErr != nil {
			cleanup()
			return nil, &teamRunArtifactUploadError{status: http.StatusBadRequest, code: "TEAM_RUN_ARTIFACT_INVALID", message: "failed to read multipart metadata"}
		}
		if len(value) > maxTeamRunArtifactMetadataBytes {
			cleanup()
			return nil, &teamRunArtifactUploadError{status: http.StatusBadRequest, code: "TEAM_RUN_ARTIFACT_INVALID", message: "multipart metadata field is too long"}
		}
		seenFields[name] = struct{}{}
		trimmed := strings.TrimSpace(string(value))
		switch name {
		case "name":
			form.Name = trimmed
		case "media_type":
			form.MediaType = trimmed
		case "task_id":
			form.TaskID = trimmed
		case "retention_class":
			form.RetentionClass = trimmed
		}
	}
	if !fileSeen || tempPath == "" {
		return nil, &teamRunArtifactUploadError{status: http.StatusBadRequest, code: "TEAM_RUN_ARTIFACT_INVALID", message: "exactly one file part named file is required"}
	}
	if strings.TrimSpace(form.Name) == "" {
		form.Name = form.FileName
	}
	form.TempPath = tempPath
	return form, nil
}

// DownloadTeamRunArtifact rechecks owner/workspace, tombstone, retention, and
// content size before streaming the file as an attachment.
func (h *Handler) DownloadTeamRunArtifact(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	artifactStore, ok := h.teamRunArtifactStore(w, r, store)
	if !ok {
		return
	}
	runID := strings.TrimSpace(mux.Vars(r)["id"])
	artifactID := strings.TrimSpace(mux.Vars(r)["artifact_id"])
	artifact, content, err := artifactStore.OpenTeamRunArtifact(
		r.Context(), identity.OwnerID, identity.WorkspaceID, runID, artifactID,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	defer content.Close()
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": artifact.Name})
	if disposition == "" {
		disposition = "attachment"
	}
	headers := w.Header()
	headers.Set("Content-Type", artifact.MediaType)
	headers.Set("Content-Length", strconv.FormatInt(artifact.Bytes, 10))
	headers.Set("Content-Disposition", disposition)
	headers.Set("X-Content-SHA256", artifact.SHA256)
	headers.Set("ETag", `"sha256:`+artifact.SHA256+`"`)
	headers.Set("X-Content-Type-Options", "nosniff")
	headers.Set("Cache-Control", "private, no-store")
	if requestID := teamProductRequestID(w, r); requestID != "" {
		headers.Set("X-Request-ID", requestID)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, content)
}

// DeleteTeamRunArtifact writes a tombstone and denies future downloads. The
// operation is idempotent for an already deleted artifact.
func (h *Handler) DeleteTeamRunArtifact(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	artifactStore, ok := h.teamRunArtifactStore(w, r, store)
	if !ok {
		return
	}
	runID := strings.TrimSpace(mux.Vars(r)["id"])
	artifactID := strings.TrimSpace(mux.Vars(r)["artifact_id"])
	artifact, err := artifactStore.DeleteTeamRunArtifact(
		r.Context(), identity.OwnerID, identity.WorkspaceID, runID, artifactID,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run_id":       runID,
		"artifact":     artifact,
		"deleted":      true,
		"capabilities": h.teamRunCapabilitiesWithLLM(store),
		"request_id":   teamProductRequestID(w, r),
	})
}

// PruneTeamRunArtifacts performs a bounded retention sweep for one Run. Active
// Run evidence is never removed by this operation.
func (h *Handler) PruneTeamRunArtifacts(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	store, ok := h.teamProductStore(w, r)
	if !ok {
		return
	}
	artifactStore, ok := h.teamRunArtifactStore(w, r, store)
	if !ok {
		return
	}
	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID", "invalid limit", "validation", false)
		return
	}
	runID := strings.TrimSpace(mux.Vars(r)["id"])
	result, err := artifactStore.PruneTeamRunArtifacts(
		r.Context(), identity.OwnerID, identity.WorkspaceID, runID, limit,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"run_id":       runID,
		"prune":        result,
		"policy":       artifactStore.TeamRunArtifactPolicy(),
		"capabilities": h.teamRunCapabilitiesWithLLM(store),
		"request_id":   teamProductRequestID(w, r),
	})
}
