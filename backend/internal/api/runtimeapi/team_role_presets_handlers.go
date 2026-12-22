package runtimeapi

import (
	"net/http"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// ListTeamRolePresets returns the static, read-only RoleSpec presets shipped
// with the runtime. These are copyable editing presets, not a registry: no
// persisted TeamProfile object exists and selecting a preset copies it into
// the Blueprint member's embedded RoleSpec.
func (h *Handler) ListTeamRolePresets(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireTeamProductIdentity(w, r); !ok {
		return
	}
	presets := team.BuiltInRolePresets()
	writeTeamProductJSON(w, http.StatusOK, map[string]interface{}{
		"presets":    presets,
		"count":      len(presets),
		"request_id": teamProductRequestID(w, r),
	})
}
