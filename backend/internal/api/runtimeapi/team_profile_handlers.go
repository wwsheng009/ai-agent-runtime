package runtimeapi

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type createTeamProfileAPIRequest struct {
	Config json.RawMessage `json:"config"`
}

type updateTeamProfileAPIRequest struct {
	ExpectedVersion int64           `json:"expected_version"`
	Config          json.RawMessage `json:"config"`
}

type publishTeamProfileAPIRequest struct {
	ExpectedVersion int64 `json:"expected_version"`
	Version         int64 `json:"version,omitempty"`
}

type cloneTeamProfileAPIRequest struct {
	ProfileKey    string `json:"profile_key,omitempty"`
	Name          string `json:"name,omitempty"`
	Description   string `json:"description,omitempty"`
	SourceVersion int64  `json:"source_version,omitempty"`
}

type cloneBuiltInTeamProfileAPIRequest struct {
	ProfileKey  string `json:"profile_key,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// ListTeamProfiles returns owner/workspace-scoped custom Profiles alongside
// immutable built-in templates. The workspace is never accepted from query or
// request JSON.
func (h *Handler) ListTeamProfiles(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamProfileRegistryStore(w, r)
	if !ok {
		return
	}
	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PROFILE_INVALID", "invalid limit", "validation", false)
		return
	}
	profiles, err := registry.ListTeamProfiles(
		r.Context(), identity.OwnerID, identity.WorkspaceID,
		strings.TrimSpace(r.URL.Query().Get("status")), limit,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"profiles":          profiles,
		"built_in_profiles": team.BuiltInTeamProfiles(),
		"count":             len(profiles),
		"limit":             limit,
		"request_id":        teamProductRequestID(w, r),
	})
}

// CreateTeamProfile stores an immutable first revision for the verified
// owner/workspace principal.
func (h *Handler) CreateTeamProfile(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamProfileRegistryStore(w, r)
	if !ok {
		return
	}
	var request createTeamProfileAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	profile, err := registry.CreateTeamProfile(r.Context(), team.TeamProfileCreateRequest{
		OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
		CreatedBy: identity.OwnerID, Config: request.Config,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	version, err := registry.GetTeamProfileVersion(r.Context(), identity.OwnerID, identity.WorkspaceID, profile.ID, profile.LatestVersion)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusCreated, map[string]interface{}{
		"profile":    profile,
		"version":    version,
		"request_id": teamProductRequestID(w, r),
	})
}

// GetTeamProfile returns the registry entry and its immutable latest revision.
func (h *Handler) GetTeamProfile(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamProfileRegistryStore(w, r)
	if !ok {
		return
	}
	profile, ok := h.getScopedTeamProfile(w, r, registry, identity)
	if !ok {
		return
	}
	version, err := registry.GetTeamProfileVersion(r.Context(), identity.OwnerID, identity.WorkspaceID, profile.ID, profile.LatestVersion)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"profile":    profile,
		"version":    version,
		"request_id": teamProductRequestID(w, r),
	})
}

// UpdateTeamProfile appends a revision using latest_version as a compare-and-
// swap fence. A Profile's stable profile_key is enforced by the store.
func (h *Handler) UpdateTeamProfile(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamProfileRegistryStore(w, r)
	if !ok {
		return
	}
	profileID := strings.TrimSpace(mux.Vars(r)["id"])
	var request updateTeamProfileAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	profile, err := registry.UpdateTeamProfile(r.Context(), team.TeamProfileUpdateRequest{
		ID: profileID, OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
		ExpectedVersion: request.ExpectedVersion, CreatedBy: identity.OwnerID,
		Config: request.Config,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	version, err := registry.GetTeamProfileVersion(r.Context(), identity.OwnerID, identity.WorkspaceID, profile.ID, profile.LatestVersion)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"profile":    profile,
		"version":    version,
		"request_id": teamProductRequestID(w, r),
	})
}

// ListTeamProfileVersions returns version history only after confirming that
// the Profile belongs to both authenticated scope dimensions.
func (h *Handler) ListTeamProfileVersions(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamProfileRegistryStore(w, r)
	if !ok {
		return
	}
	if _, ok := h.getScopedTeamProfile(w, r, registry, identity); !ok {
		return
	}
	versions, err := registry.ListTeamProfileVersions(r.Context(), identity.OwnerID, identity.WorkspaceID, mux.Vars(r)["id"])
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"profile_id": mux.Vars(r)["id"],
		"versions":   versions,
		"count":      len(versions),
		"request_id": teamProductRequestID(w, r),
	})
}

func (h *Handler) GetTeamProfileVersion(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamProfileRegistryStore(w, r)
	if !ok {
		return
	}
	rawVersion := strings.TrimSpace(mux.Vars(r)["version"])
	versionNumber, err := strconv.ParseInt(rawVersion, 10, 64)
	if err != nil || versionNumber <= 0 {
		writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PROFILE_INVALID", "invalid profile version", "validation", false)
		return
	}
	version, err := registry.GetTeamProfileVersion(
		r.Context(), identity.OwnerID, identity.WorkspaceID, mux.Vars(r)["id"], versionNumber,
	)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"version":    version,
		"request_id": teamProductRequestID(w, r),
	})
}

func (h *Handler) PublishTeamProfile(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamProfileRegistryStore(w, r)
	if !ok {
		return
	}
	profileID := strings.TrimSpace(mux.Vars(r)["id"])
	var request publishTeamProfileAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	profile, err := registry.PublishTeamProfile(r.Context(), team.TeamProfilePublishRequest{
		ID: profileID, OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
		ExpectedVersion: request.ExpectedVersion, Version: request.Version,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	publishedVersion := request.Version
	if publishedVersion <= 0 {
		publishedVersion = request.ExpectedVersion
	}
	version, err := registry.GetTeamProfileVersion(r.Context(), identity.OwnerID, identity.WorkspaceID, profile.ID, publishedVersion)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"profile":    profile,
		"version":    version,
		"request_id": teamProductRequestID(w, r),
	})
}

func (h *Handler) CloneTeamProfile(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamProfileRegistryStore(w, r)
	if !ok {
		return
	}
	profileID := strings.TrimSpace(mux.Vars(r)["id"])
	var request cloneTeamProfileAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	profile, err := registry.CloneTeamProfile(r.Context(), team.TeamProfileCloneRequest{
		ID: profileID, OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
		CreatedBy: identity.OwnerID, ProfileKey: request.ProfileKey, Name: request.Name,
		Description: request.Description, SourceVersion: request.SourceVersion,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	version, err := registry.GetTeamProfileVersion(r.Context(), identity.OwnerID, identity.WorkspaceID, profile.ID, profile.LatestVersion)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusCreated, map[string]interface{}{
		"profile":    profile,
		"version":    version,
		"request_id": teamProductRequestID(w, r),
	})
}

// CloneBuiltInTeamProfile copies an immutable runtime template into the
// authenticated owner's workspace as a normal draft Profile.
func (h *Handler) CloneBuiltInTeamProfile(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamProfileRegistryStore(w, r)
	if !ok {
		return
	}
	profileKey := strings.TrimSpace(mux.Vars(r)["profile_key"])
	var builtIn *team.TeamBuiltInProfile
	for _, candidate := range team.BuiltInTeamProfiles() {
		if candidate.Config.ProfileKey == profileKey {
			copy := candidate
			builtIn = &copy
			break
		}
	}
	if builtIn == nil {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_PROFILE_BUILTIN_NOT_FOUND",
			"Built-in Team Profile not found", "not_found", false)
		return
	}

	var request cloneBuiltInTeamProfileAPIRequest
	if !decodeTeamProductJSON(w, r, &request) {
		return
	}
	config := builtIn.Config
	if requestedKey := strings.TrimSpace(request.ProfileKey); requestedKey != "" {
		config.ProfileKey = requestedKey
	} else {
		config.ProfileKey += "-custom"
	}
	if requestedName := strings.TrimSpace(request.Name); requestedName != "" {
		config.Name = requestedName
	} else {
		config.Name += " Custom"
	}
	if requestedDescription := strings.TrimSpace(request.Description); requestedDescription != "" {
		config.Description = requestedDescription
	}
	rawConfig, err := json.Marshal(config)
	if err != nil {
		writeTeamProductError(w, r, http.StatusInternalServerError, "TEAM_PRODUCT_INTERNAL",
			"Could not prepare the built-in Team Profile", "internal", false)
		return
	}
	profile, err := registry.CreateTeamProfile(r.Context(), team.TeamProfileCreateRequest{
		OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
		CreatedBy: identity.OwnerID, Config: rawConfig,
	})
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	version, err := registry.GetTeamProfileVersion(r.Context(), identity.OwnerID, identity.WorkspaceID, profile.ID, profile.LatestVersion)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusCreated, map[string]interface{}{
		"profile":                profile,
		"version":                version,
		"source_profile_key":     builtIn.Config.ProfileKey,
		"source_profile_version": builtIn.Version,
		"request_id":             teamProductRequestID(w, r),
	})
}

func (h *Handler) ArchiveTeamProfile(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	registry, ok := h.teamProfileRegistryStore(w, r)
	if !ok {
		return
	}
	profileID := strings.TrimSpace(mux.Vars(r)["id"])
	if err := registry.ArchiveTeamProfile(r.Context(), team.TeamProfileArchiveRequest{
		ID: profileID, OwnerID: identity.OwnerID, WorkspaceID: identity.WorkspaceID,
	}); err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"profile_id": profileID,
		"archived":   true,
		"request_id": teamProductRequestID(w, r),
	})
}

func (h *Handler) teamProfileRegistryStore(w http.ResponseWriter, r *http.Request) (team.TeamProfileRegistry, bool) {
	store := h.getTeamStore()
	registry, ok := store.(team.TeamProfileRegistry)
	if !ok || registry == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_PROFILE_REGISTRY_UNAVAILABLE",
			"Team Profile Registry is unavailable for this runtime store", "unavailable", true)
		return nil, false
	}
	return registry, true
}

func (h *Handler) getScopedTeamProfile(w http.ResponseWriter, r *http.Request, registry team.TeamProfileRegistry, identity teamProductIdentity) (*team.TeamProfile, bool) {
	return h.getScopedTeamProfileByID(w, r, registry, identity, mux.Vars(r)["id"])
}

func (h *Handler) getScopedTeamProfileByID(w http.ResponseWriter, r *http.Request, registry team.TeamProfileRegistry, identity teamProductIdentity, profileID string) (*team.TeamProfile, bool) {
	profile, err := registry.GetTeamProfile(r.Context(), identity.OwnerID, identity.WorkspaceID, profileID)
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return nil, false
	}
	if profile == nil {
		writeTeamProductError(w, r, http.StatusNotFound, "TEAM_PROFILE_NOT_FOUND", "Team Profile not found", "not_found", false)
		return nil, false
	}
	return profile, true
}
